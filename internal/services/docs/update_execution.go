package docs

import (
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
	"github.com/carlos-sarmiento/googs/internal/docssed"
)

func (s *Service) Update(ctx context.Context, a core.Access, in UpdateInput) (out *PlannedDocBatch, err error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.UploadID == "" {
		if in.Text == "" {
			return nil, core.BeforeEffect(invalid("update text must not be empty"))
		}

		return s.updateInline(ctx, a, in)
	}

	if s.Transfers == nil {
		return nil, core.BeforeEffect(invalid("text staging unavailable"))
	}
	id := in.UploadID

	f, _, e := s.Transfers.OpenUpload(ctx, id, a, "docs.update")
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	data, e := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	_ = f.Close()

	if e != nil || len(data) > 16<<20 || !utf8.Valid(data) {
		_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
		return nil, core.BeforeEffect(invalid("staged text must be bounded UTF-8"))
	}
	in.UploadID = ""
	in.Text = string(data)
	out, err = s.Update(ctx, a, in)

	var before *core.BeforeEffectError
	if err == nil {
		err = s.Transfers.FinishUpload(ctx, id, a, !in.PlanOnly, in.PlanOnly)
	} else if errors.As(err, &before) {
		_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
	}

	return out, wrapErr(err)
}

func (s *Service) updateInline(ctx context.Context, a core.Access, in UpdateInput) (out *PlannedDocBatch, err error) {
	selector, _ := (InsertPlacement{Tab: in.Tab, TabID: in.TabID}).selector()

	doc, tab, id, e := s.insertDocument(ctx, a, in.DocumentID, selector, !in.PlanOnly)
	if e != nil {
		return nil, e
	}

	content, e := insertContent(tab, in.Segment)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	projected := docssed.ProjectDocument(&api.Document{Body: &api.Body{Content: content}})
	if projected.Legacy == nil {
		return nil, core.BeforeEffect(invalid("target content could not be projected"))
	}
	l := loaded{document: doc, tab: &api.DocumentTab{Body: &api.Body{Content: content}}, id: id, segment: *projected.Legacy}

	place, e := resolveUpdate(in, l)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	text := in.Text
	var styles []*api.Request

	var rich richPlan
	if in.Markdown {
		rich, e = prepareRich(docsmarkdown.StripHeadingAnchors(text))
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		a, e = bindRichEmbedded(a, rich)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		styles, text, _ = docsmarkdown.MarkdownToDocsRequests(rich.elements, place.Index, id)
	}
	reqs := docsedit.BuildUpdateRequests(text, place.Index, id, place.Range)

	reqs = append(reqs, styles...)
	for _, q := range reqs {
		if q.InsertText != nil {
			q.InsertText.Location.SegmentId = in.Segment
			q.InsertText.Location.ForceSendFields = []string{"Index"}
		}

		if q.DeleteContentRange != nil {
			q.DeleteContentRange.Range.SegmentId = in.Segment
			q.DeleteContentRange.Range.ForceSendFields = []string{"StartIndex"}
		}
	}

	if in.Pageless {
		layout, layoutErr := buildUpdateDocumentStyleRequest(docsDocumentStyleOptions{Mode: "PAGELESS", TabID: id})
		if layoutErr != nil {
			return nil, core.BeforeEffect(layoutErr)
		}

		reqs = append(reqs, &api.Request{UpdateDocumentStyle: layout})
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}

	if in.PlanOnly {
		return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), reqs, revision, true)
	}
	// Provider fetch grants and upload claims span the entire rich composite.
	attempted := false
	var claimed []string

	var revokes []func()
	defer func() {
		for _, revoke := range revokes {
			revoke()
		}

		for _, upload := range claimed {
			if finishErr := s.Transfers.FinishUpload(ctx, upload, a, err == nil, !attempted); finishErr != nil && err == nil {
				err = finishErr
			}
		}
	}()
	urls := map[string]string{}

	for i := range rich.images {
		upload := rich.images[i].uploadID
		if upload == "" {
			continue
		}

		if s.Transfers == nil {
			return nil, core.BeforeEffect(invalid("image staging unavailable"))
		}

		uri, ok := urls[upload]
		if !ok {
			var revoke func()

			uri, revoke, e = s.Transfers.ProviderURL(ctx, upload, a, "docs.update")
			if e != nil {
				return nil, core.BeforeEffect(e)
			}
			urls[upload] = uri
			claimed = append(claimed, upload)
			revokes = append(revokes, revoke)
		}
		rich.images[i].uri = uri
	}
	attempted = true

	response, e := s.Batch(ctx, a, BatchInput{MutationInput: in.mutation(), DocumentID: in.DocumentID, Requests: reqs, RequiredRevisionID: revision})
	if e != nil {
		return nil, e
	}

	if len(rich.tables) > 0 || len(rich.images) > 0 {
		response, e = s.finishRich(ctx, a, WriteInput{MutationInput: in.mutation(), DocumentID: in.DocumentID, Tab: id, imageOperation: "docs.update"}, rich, response)
		if e != nil {
			return nil, e
		}
	}

	if in.Markdown && strings.Contains(in.Text, "](#") {
		end := place.Index
		if place.Range != nil {
			end = place.Range.End
		}

		response, e = s.finishUpdateHeadingLinks(ctx, a, in, id, place.Index, l.segment.BodyEndIndex-end, response)
		if e != nil {
			return nil, e
		}
	}

	return &PlannedDocBatch{DocumentID: in.DocumentID, Applied: true, Response: response}, nil
}
