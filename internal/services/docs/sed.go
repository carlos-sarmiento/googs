package docs

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docssed"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type SedInput struct {
	registry.MutationInput
	DocumentID  string   `json:"document_id"`
	Tab         string   `json:"tab,omitempty"`
	UploadID    string   `json:"upload_id,omitempty"`
	Expression  string   `json:"expression,omitempty"`
	Expressions []string `json:"expressions,omitempty"`
}

func (in SedInput) parsed() ([]docssed.Expression, error) {
	raw := append([]string{}, in.Expressions...)
	if in.Expression != "" {
		raw = append([]string{in.Expression}, raw...)
	}

	if len(raw) == 0 && in.UploadID != "" {
		return nil, nil
	}

	if len(raw) < 1 || len(raw) > 100 {
		return nil, invalid("provide 1 through 100 expressions")
	}
	var out []docssed.Expression

	for _, text := range raw {
		p, e := docssed.Parse(text)
		if e != nil {
			return nil, invalid(e.Error())
		}

		p, e = docssed.Enrich(p)
		if e != nil {
			return nil, invalid(e.Error())
		}

		for _, exp := range p.Expressions {
			out = append(out, exp)
			if len(out) > 100 {
				return nil, invalid("provide at most100 parsed expressions")
			}
		}
	}

	return out, nil
}

func (in SedInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	_, e := in.parsed()

	return e
}

type SedResult struct {
	DocumentID   string   `json:"document_id"`
	Expressions  int      `json:"expressions"`
	Replacements int      `json:"replacements"`
	Warnings     []string `json:"warnings,omitempty"`
}

func (s *Service) sedInline(ctx context.Context, a core.Access, in SedInput) (result SedResult, err error) {
	result = SedResult{DocumentID: in.DocumentID}
	attempted := false

	defer func() {
		if err != nil {
			if !attempted {
				err = core.BeforeEffect(err)
			} else {
				var before *core.BeforeEffectError
				if errors.As(err, &before) {
					err = core.E("partial_effect", 502, "sed stopped after earlier edits; reconcile document before retrying")
				}
			}
		}
	}()

	expressions, e := in.parsed()
	if e != nil {
		return result, core.BeforeEffect(e)
	}

	normalized, ids, e := normalizedSed(expressions)
	if e != nil {
		return result, core.BeforeEffect(e)
	}

	a, e = bindEmbedded(a, "sed", normalized, ids)
	if e != nil {
		return result, core.BeforeEffect(e)
	}

	for _, exp := range expressions {
		if exp.Brace != nil && exp.Brace.Comment != "" {
			if _, e = s.drive(ctx, a.Account, true); e != nil {
				return result, e
			}
		}
	}

	for _, exp := range expressions {
		l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
		if e != nil {
			if result.Expressions > 0 {
				return result, core.E("provider_error", 502, "later sed expression failed after prior edits")
			}

			return result, e
		}

		l.segment.TextRuns = sedCoalesceRuns(l.segment.TextRuns)

		count, handled, compositeErr := s.sedComposite(ctx, a, in, l, exp)
		if handled {
			var before *core.BeforeEffectError
			if count > 0 || (compositeErr != nil && !errors.As(compositeErr, &before)) {
				attempted = true
			}

			if compositeErr != nil {
				return result, compositeErr
			}

			result.Expressions++
			result.Replacements += count

			continue
		}

		if compositeErr != nil {
			return result, compositeErr
		}

		requests, count, handled, structuralErr := sedStructural(l, exp)
		if structuralErr != nil {
			return result, structuralErr
		}

		if handled {
			if len(requests) > 0 {
				attempted = true

				if _, e = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: l.document.RevisionId}); e != nil {
					return result, e
				}
			}

			result.Expressions++
			result.Replacements += count

			continue
		}

		if exp.Address != nil && exp.Command != docssed.CommandSubstitute {
			addrRequests, count, err := addressedRequests(l, exp)
			if err != nil {
				return result, err
			}

			if len(addrRequests) > 0 {
				attempted = true

				if _, err = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: addrRequests, RequiredRevisionID: l.document.RevisionId}); err != nil {
					return result, err
				}
			}

			result.Expressions++
			result.Replacements += count

			continue
		}

		actions, e := sedMatchActions(l, exp)
		if e != nil {
			return result, e
		}

		sort.Slice(actions, func(i, j int) bool { return actions[i].StartIndex > actions[j].StartIndex })
		requests = nil

		for _, action := range actions {
			prepared, extra, warnings, actionErr := sedPrepareBrace(action, l)
			if actionErr != nil {
				return result, actionErr
			}

			result.Warnings = append(result.Warnings, warnings...)

			part, actionErr := sedActionRequests(prepared, l.id)
			if actionErr != nil {
				return result, actionErr
			}

			requests = append(requests, part...)
			requests = append(requests, extra...)
		}

		if len(requests) > 0 {
			attempted = true

			if _, e = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: l.document.RevisionId}); e != nil {
				return result, e
			}
		}

		for _, action := range actions {
			if action.Replacement.Brace != nil && action.Replacement.Brace.Comment != "" {
				attempted = true

				if _, e = s.CommentAdd(ctx, a, CommentCreateInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Content: action.Replacement.Brace.Comment, Quoted: action.Replacement.Text}); e != nil {
					return result, core.E("partial_effect", 502, "sed text changed but comment creation failed or is uncertain; reconcile before retrying")
				}
			}
		}

		result.Expressions++
		result.Replacements += len(actions)
	}

	return result, nil
}

func (s *Service) Sed(ctx context.Context, a core.Access, in SedInput) (SedResult, error) {
	if e := in.Validate(); e != nil {
		return SedResult{}, core.BeforeEffect(e)
	}

	if in.UploadID == "" {
		return s.sedInline(ctx, a, in)
	}

	if s.Transfers == nil {
		return SedResult{}, core.BeforeEffect(invalid("script staging unavailable"))
	}

	f, _, e := s.Transfers.OpenUpload(ctx, in.UploadID, a, "docs.sed")
	if e != nil {
		return SedResult{}, core.BeforeEffect(e)
	}
	data, e := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	_ = f.Close()

	if e == nil && (len(data) > 16<<20 || !utf8.Valid(data)) {
		e = invalid("script must be UTF-8 and at most16MiB")
	}

	if e != nil {
		_ = s.Transfers.FinishUpload(ctx, in.UploadID, a, false, true)
		return SedResult{}, core.BeforeEffect(e)
	}
	id := in.UploadID
	in.UploadID = ""

	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			in.Expressions = append(in.Expressions, line)
		}
	}

	out, e := s.sedInline(ctx, a, in)
	if e != nil {
		var before *core.BeforeEffectError
		if errors.As(e, &before) {
			_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
		}

		return out, e
	}

	if e = s.Transfers.FinishUpload(ctx, id, a, true, false); e != nil {
		return out, wrapErr(e)
	}

	return out, nil
}
