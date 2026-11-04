package docs

import (
	"context"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsformat"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
	"github.com/carlos-sarmiento/googs/internal/docssed"
	"github.com/carlos-sarmiento/googs/internal/registry"
	api "google.golang.org/api/docs/v1"
)

type UpdateInput struct {
	registry.MutationInput
	DocumentID         string `json:"document_id"`
	Text               string `json:"text,omitempty"`
	UploadID           string `json:"upload_id,omitempty"`
	Tab                string `json:"tab,omitempty"`
	Index              *int64 `json:"index,omitempty"`
	At                 string `json:"at,omitempty"`
	Occurrence         *int   `json:"occurrence,omitempty"`
	MatchCase          bool   `json:"match_case,omitempty"`
	ReplaceRange       string `json:"replace_range,omitempty"`
	Markdown           bool   `json:"markdown,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in UpdateInput) placement() (docsedit.Placement, error) {
	n := int64(0)
	if in.Index != nil {
		n = *in.Index
	}
	return docsedit.PlanUpdatePlacement(docsedit.UpdatePlacementOptions{Index: n, IndexProvided: in.Index != nil, ReplaceRange: in.ReplaceRange, Anchor: docsedit.AnchorOptions{Text: in.At, Provided: in.At != "", Occurrence: in.Occurrence, MatchCase: in.MatchCase}})
}
func (in UpdateInput) Validate() error {
	if in.Text != "" && in.UploadID != "" {
		return invalid("text and upload_id are mutually exclusive")
	}
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if _, e := in.placement(); e != nil {
		return invalid(e.Error())
	}
	return validateSimpleMarkdown(in.Text, in.Markdown)
}

type loaded struct {
	document *api.Document
	tab      *api.DocumentTab
	id       string
	segment  docssed.DocumentSegment
}

func (s *Service) loadEdit(ctx context.Context, a core.Access, id, selector string) (loaded, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return loaded{}, core.BeforeEffect(e)
	}
	doc, e := c.Documents.Get(id).IncludeTabsContent(true).Context(ctx).Do()
	if e != nil {
		return loaded{}, core.BeforeEffect(e)
	}
	tab, props, e := selectTab(doc, selector)
	if e != nil {
		return loaded{}, core.BeforeEffect(e)
	}
	if tab == nil || tab.Body == nil || doc.RevisionId == "" {
		return loaded{}, core.BeforeEffect(core.E("provider_error", 502, "document body or revision is unavailable"))
	}
	projected := docssed.ProjectDocument(&api.Document{Body: tab.Body})
	if projected.Legacy == nil {
		return loaded{}, core.BeforeEffect(invalid("document body could not be projected"))
	}
	return loaded{document: doc, tab: tab, id: info(props).ID, segment: *projected.Legacy}, nil
}
func resolveUpdate(in UpdateInput, l loaded) (docsedit.ResolvedPlacement, error) {
	placement, e := in.placement()
	if e != nil {
		return docsedit.ResolvedPlacement{}, e
	}
	facts := docsedit.PlacementFacts{EndIndex: l.segment.BodyEndIndex, TabID: l.id, RequiredRevisionID: l.document.RevisionId}
	if in.At != "" {
		matches := docsedit.FindTextRanges(&api.Document{Body: l.tab.Body}, in.At, docsedit.SearchOptions{MatchCase: in.MatchCase, TabID: l.id})
		n := 1
		if in.Occurrence != nil {
			n = *in.Occurrence
		}
		if in.Occurrence == nil && len(matches) > 1 {
			return docsedit.ResolvedPlacement{}, invalid("anchor is ambiguous; specify occurrence")
		}
		if n < 1 || n > len(matches) {
			return docsedit.ResolvedPlacement{}, core.E("not_found", 404, "anchor occurrence not found")
		}
		facts.Anchor = &matches[n-1]
	}
	resolved, e := docsedit.ResolvePlacement(placement, facts)
	if e == nil && (resolved.Index < 1 || resolved.Index >= l.segment.BodyEndIndex || resolved.Range != nil && resolved.Range.End >= l.segment.BodyEndIndex) {
		return resolved, invalid("edit range is outside the document body")
	}
	return resolved, e
}
func (s *Service) updateInline(ctx context.Context, a core.Access, in UpdateInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if e != nil {
		return nil, e
	}
	place, e := resolveUpdate(in, l)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	text := in.Text
	var styles []*api.Request
	if in.Markdown {
		styles, text, _ = docsmarkdown.MarkdownToDocsRequests(docsmarkdown.ParseMarkdown(text), place.Index, l.id)
	}
	reqs := docsedit.BuildUpdateRequests(text, place.Index, l.id, place.Range)
	reqs = append(reqs, styles...)
	revision := in.RequiredRevisionID
	if revision == "" {
		revision = l.document.RevisionId
	}
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: reqs, RequiredRevisionID: revision})
}

type CellInput struct {
	registry.MutationInput
	DocumentID string `json:"document_id"`
	Tab        string `json:"tab,omitempty"`
	TableIndex int    `json:"table_index,omitempty"`
	Row        int    `json:"row"`
	Col        int    `json:"col"`
	Content    string `json:"content,omitempty"`
	UploadID   string `json:"upload_id,omitempty"`
	Format     string `json:"format,omitempty"`
	Append     bool   `json:"append,omitempty"`
}

func (in CellInput) Validate() error {
	if in.Content != "" && in.UploadID != "" {
		return invalid("content and upload_id are mutually exclusive")
	}
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if in.Row < 1 || in.Col < 1 {
		return invalid("row and col are one-based positive indices")
	}
	if in.Format != "" && in.Format != "plain" && in.Format != "markdown" {
		return invalid("format must be plain or markdown")
	}
	return validateSimpleMarkdown(in.Content, in.Format != "plain")
}
func (s *Service) cellInline(ctx context.Context, a core.Access, in CellInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if e != nil {
		return nil, e
	}
	index := in.TableIndex
	if index == 0 {
		index = 1
	}
	if index < 0 {
		index = len(l.segment.Tables) + index + 1
	}
	if index < 1 || index > len(l.segment.Tables) {
		return nil, core.BeforeEffect(invalid("table index is outside the document"))
	}
	table := l.segment.Tables[index-1]
	if in.Row > len(table.Rows) || in.Col > len(table.Rows[in.Row-1].Cells) {
		return nil, core.BeforeEffect(invalid("cell is outside the table"))
	}
	cell := table.Rows[in.Row-1].Cells[in.Col-1]
	start, end := cell.TextStartIndex, cell.TextEndIndex
	if strings.HasSuffix(cell.Text, "\n") {
		end--
	}
	if start < 1 || end < start {
		return nil, core.BeforeEffect(invalid("cell has no editable text range"))
	}
	if in.Append {
		start = end
	}
	text := in.Content
	var styles []*api.Request
	if in.Format != "plain" {
		styleStart := start
		separate := in.Append && strings.TrimSpace(cell.Text) != ""
		if separate {
			styleStart++
		}
		styles, text, _ = docsmarkdown.MarkdownToDocsRequests(docsmarkdown.ParseMarkdown(text), styleStart, l.id)
		text = strings.TrimSuffix(text, "\n")
		if separate && text != "" {
			text = "\n" + text
		}
		styles = clampCellStyles(styles, start+int64(len(utf16.Encode([]rune(text)))))
	}
	var reqs []*api.Request
	if !in.Append && end > start {
		reqs = append(reqs, docsedit.BuildDeleteRequest(docsedit.Range{Start: start, End: end}, l.id))
	}
	if text != "" {
		reqs = append(reqs, docsedit.BuildInsertRequest(text, start, l.id))
		reqs = append(reqs, styles...)
	}
	if len(reqs) == 0 {
		return &api.BatchUpdateDocumentResponse{DocumentId: in.DocumentID}, nil
	}
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: reqs, RequiredRevisionID: l.document.RevisionId})
}
func hrule(start int64, tab string) *api.Request {
	return &api.Request{UpdateParagraphStyle: &api.UpdateParagraphStyleRequest{Range: &api.Range{StartIndex: start, EndIndex: start + 1, TabId: tab}, ParagraphStyle: &api.ParagraphStyle{BorderBottom: &api.ParagraphBorder{Color: &api.OptionalColor{Color: &api.Color{RgbColor: &api.RgbColor{}}}, Width: &api.Dimension{Magnitude: 1, Unit: "PT"}, Padding: &api.Dimension{Magnitude: 1, Unit: "PT"}, DashStyle: "SOLID"}}, Fields: "borderBottom"}}
}
func (s *Service) HorizontalRule(ctx context.Context, a core.Access, in UpdateInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	if in.Text != "" || in.UploadID != "" || in.Markdown || in.ReplaceRange != "" {
		return nil, core.BeforeEffect(invalid("horizontal rules do not accept text, markdown or replace_range"))
	}
	l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if e != nil {
		return nil, e
	}
	place, e := resolveUpdate(in, l)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	reqs := []*api.Request{docsedit.BuildInsertRequest("\n", place.Index, l.id), hrule(place.Index, l.id)}
	revision := in.RequiredRevisionID
	if revision == "" {
		revision = l.document.RevisionId
	}
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: reqs, RequiredRevisionID: revision})
}

type SedInput struct {
	registry.MutationInput
	DocumentID  string   `json:"document_id"`
	Tab         string   `json:"tab,omitempty"`
	Expression  string   `json:"expression,omitempty"`
	Expressions []string `json:"expressions,omitempty"`
}

func (in SedInput) parsed() ([]docssed.Expression, error) {
	raw := append([]string{}, in.Expressions...)
	if in.Expression != "" {
		raw = append([]string{in.Expression}, raw...)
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
			if exp.Cell != nil || exp.Table != nil || exp.Image != nil || exp.TableCreate != nil || exp.Brace != nil || len(exp.BraceSpans) > 0 || !supportedSedCommand(exp) {
				return nil, invalid("this native sed surface supports text substitutions; use typed table, image, range or formatting operations for structural programs")
			}
			out = append(out, exp)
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
	DocumentID   string `json:"document_id"`
	Expressions  int    `json:"expressions"`
	Replacements int    `json:"replacements"`
}

func (s *Service) Sed(ctx context.Context, a core.Access, in SedInput) (SedResult, error) {
	result := SedResult{DocumentID: in.DocumentID}
	expressions, e := in.parsed()
	if e != nil {
		return result, core.BeforeEffect(e)
	}
	for _, exp := range expressions {
		l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
		if e != nil {
			if result.Expressions > 0 {
				return result, core.E("provider_error", 502, "later sed expression failed after prior edits")
			}
			return result, e
		}

		if exp.Address != nil {
			requests, count, err := addressedRequests(l, exp)
			if err != nil {
				return result, err
			}
			if len(requests) > 0 {
				if _, err = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: l.document.RevisionId}); err != nil {
					return result, err
				}
			}
			result.Expressions++
			result.Replacements += count
			continue
		}
		actions, e := docssed.PlanMatches(l.segment, exp)
		if e != nil {
			return result, e
		}
		sort.Slice(actions, func(i, j int) bool { return actions[i].StartIndex > actions[j].StartIndex })
		var requests []*api.Request
		for _, action := range actions {
			if action.Replacement.Image != nil || action.Replacement.Brace != nil || len(action.Replacement.BraceSpans) > 0 {
				return result, invalid("structural replacement requires explicit native operations")
			}
			text := action.Replacement.Text
			requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: action.StartIndex, End: action.EndIndex}, l.id))
			if text != "" {
				requests = append(requests, docsedit.BuildInsertRequest(text, action.StartIndex, l.id))
			}
			options := docsformat.Options{}
			for _, format := range action.Replacement.Formats {
				switch format {
				case "bold":
					options.Bold = true
				case "italic":
					options.Italic = true
				case "underline":
					options.Underline = true
				case "strike", "strikethrough":
					options.Strikethrough = true
				case "code":
					options.Code = true
				default:
					return result, invalid("unsupported replacement format; use explicit native formatting")
				}
			}
			if options.Any() {
				styles, e := docsformat.BuildRequests(options, action.StartIndex, action.StartIndex+int64(len(utf16.Encode([]rune(text)))), l.id)
				if e != nil {
					return result, e
				}
				requests = append(requests, styles...)
			}
		}
		if len(requests) > 0 {
			if _, e = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: l.document.RevisionId}); e != nil {
				return result, e
			}
		}
		result.Expressions++
		result.Replacements += len(actions)
	}
	return result, nil
}
func (s *Service) registerEditing(r *registry.Registry) error {
	adds := []func() error{
		func() error {
			d := s.descriptor("docs.update", "", "write", "Insert or replace inline or staged text at an index, exact anchor or UTF-16 range, with revision protection.")
			d.AcceptsUpload = true
			return registry.Add(r, d, s.Update)
		},
		func() error {
			d := s.descriptor("docs.cell-update", "", "write", "Replace or append inline or staged text and supported Markdown inside a selected table cell.")
			d.AcceptsUpload = true
			return registry.Add(r, d, s.Cell)
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.insert-horizontal-rule", "", "write", "Insert a paragraph border rule at an explicit index, anchor or body end."), s.InsertRule)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.sed", "", "destructive", "Apply regex substitutions and addressed delete/insert/append commands with native indices and revision guards. Table, image and brace programs require explicit editing tools."), s.Sed)
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}
	return nil
}
