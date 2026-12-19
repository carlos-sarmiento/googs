package docs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"unicode/utf8"

	api "google.golang.org/api/docs/v1"
	"google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type InsertPlacement struct {
	Tab        string `json:"tab,omitempty"`
	TabID      string `json:"tab_id,omitempty"`
	Index      *int64 `json:"index,omitempty"`
	At         string `json:"at,omitempty"`
	AtEnd      bool   `json:"at_end,omitempty"`
	Occurrence *int   `json:"occurrence,omitempty"`
	MatchCase  bool   `json:"match_case,omitempty"`
}

func (in InsertPlacement) selector() (string, error) {
	if in.Tab != "" && in.TabID != "" && in.Tab != in.TabID {
		return "", invalid("tab and tab_id conflict")
	}

	if in.Tab != "" {
		return in.Tab, nil
	}

	return in.TabID, nil
}

func (in InsertPlacement) plan(segment string) (docsedit.Placement, error) {
	return wrapResult(docsedit.PlanEndInsertPlacement(docsedit.EndInsertPlacementOptions{Index: in.Index, AtEnd: in.AtEnd, AllowZero: segment != "", Anchor: docsedit.AnchorOptions{Text: in.At, Provided: in.At != "", Occurrence: in.Occurrence, MatchCase: in.MatchCase}}))
}

func (in InsertPlacement) validate(segment string) error {
	if _, e := in.selector(); e != nil {
		return e
	}

	if _, e := in.plan(segment); e != nil {
		return invalid(e.Error())
	}

	return nil
}

func (s *Service) insertDocument(ctx context.Context, a core.Access, id, selector string, write bool) (*api.Document, *api.DocumentTab, string, error) {
	c, e := s.client(ctx, a.Account, write)
	if e != nil {
		return nil, nil, "", core.BeforeEffect(e)
	}

	doc, e := c.Documents.Get(id).IncludeTabsContent(true).Context(ctx).Do()
	if e != nil {
		return nil, nil, "", core.BeforeEffect(e)
	}

	tab, props, e := selectTab(doc, selector)
	if e != nil {
		return nil, nil, "", core.BeforeEffect(e)
	}

	if tab == nil || tab.Body == nil || doc.RevisionId == "" {
		return nil, nil, "", core.BeforeEffect(core.E("provider_error", 502, "document body or revision unavailable"))
	}

	return doc, tab, info(props).ID, nil
}

func insertContent(tab *api.DocumentTab, segment string) ([]*api.StructuralElement, error) {
	if segment == "" {
		return tab.Body.Content, nil
	}

	if x, ok := tab.Headers[segment]; ok {
		return x.Content, nil
	}

	if x, ok := tab.Footers[segment]; ok {
		return x.Content, nil
	}

	if x, ok := tab.Footnotes[segment]; ok {
		return x.Content, nil
	}

	return nil, core.E("not_found", 404, "segment not found in selected tab")
}

func resolveInsertPlacement(in InsertPlacement, content []*api.StructuralElement, tab, segment, revision string) (docsedit.ResolvedPlacement, error) {
	plan, e := in.plan(segment)
	if e != nil {
		return docsedit.ResolvedPlacement{}, invalid(e.Error())
	}

	end := int64(0)
	for _, el := range content {
		if el != nil && el.EndIndex > end {
			end = el.EndIndex
		}
	}

	facts := docsedit.PlacementFacts{EndIndex: end, TabID: tab, SegmentID: segment, RequiredRevisionID: revision}
	if in.At != "" {
		matches := docsedit.FindTextRanges(&api.Document{Body: &api.Body{Content: content}}, in.At, docsedit.SearchOptions{MatchCase: in.MatchCase, TabID: tab, RequireTextSegment: true})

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

	out, e := docsedit.ResolvePlacement(plan, facts)
	if e != nil {
		return out, invalid(e.Error())
	}

	minimum := int64(1)
	if segment != "" {
		minimum = 0
	}

	if out.Index < minimum || out.Index >= end {
		return out, invalid("insertion index outside target content")
	}

	return out, nil
}

type SegmentCreateInput struct {
	registry.MutationInput
	DocumentID string `json:"document_id"`
	InsertPlacement
	Text               string `json:"text,omitempty"`
	UploadID           string `json:"upload_id,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in SegmentCreateInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	if in.Text != "" && in.UploadID != "" {
		return invalid("text and upload_id are mutually exclusive")
	}

	return in.validate("")
}

func (s *Service) CreateHeader(ctx context.Context, a core.Access, in SegmentCreateInput) (*api.BatchUpdateDocumentResponse, error) {
	return s.createSegment(ctx, a, in, "header")
}

func (s *Service) CreateFooter(ctx context.Context, a core.Access, in SegmentCreateInput) (*api.BatchUpdateDocumentResponse, error) {
	return s.createSegment(ctx, a, in, "footer")
}

func (s *Service) CreateFootnote(ctx context.Context, a core.Access, in SegmentCreateInput) (*api.BatchUpdateDocumentResponse, error) {
	return s.createSegment(ctx, a, in, "footnote")
}

func (s *Service) createSegment(ctx context.Context, a core.Access, in SegmentCreateInput, kind string) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.UploadID != "" {
		op := "docs." + kind + ".create"
		if kind == "footnote" {
			op = "docs.insert-footnote"
		}

		return s.withStagedText(ctx, a, in.UploadID, op, func(text string) (*api.BatchUpdateDocumentResponse, error) {
			in.UploadID = ""
			in.Text = text

			return s.createSegment(ctx, a, in, kind)
		})
	}
	selector, _ := in.selector()

	doc, tab, tabID, e := s.insertDocument(ctx, a, in.DocumentID, selector, true)
	if e != nil {
		return nil, e
	}
	request := &api.Request{}
	var location *api.Location

	if kind == "footnote" || in.Index != nil || in.At != "" || in.AtEnd {
		place, placeErr := resolveInsertPlacement(in.InsertPlacement, tab.Body.Content, tabID, "", doc.RevisionId)
		if placeErr != nil {
			return nil, core.BeforeEffect(placeErr)
		}
		location = &api.Location{Index: place.Index, TabId: tabID}

		if kind != "footnote" {
			for _, el := range tab.Body.Content {
				if el != nil && el.Table != nil && el.StartIndex <= place.Index && place.Index < el.EndIndex {
					return nil, core.BeforeEffect(invalid("header/footer section cannot be selected inside a table"))
				}
			}

			location = &api.Location{TabId: tabID, ForceSendFields: []string{"Index"}}
			for _, el := range tab.Body.Content {
				if el != nil && el.SectionBreak != nil && el.StartIndex <= place.Index && el.StartIndex >= location.Index {
					location.Index = el.StartIndex
				}
			}
		}
	} else if tabID != "" {
		location = &api.Location{TabId: tabID, ForceSendFields: []string{"Index"}}
	}

	switch kind {
	case "header":
		request.CreateHeader = &api.CreateHeaderRequest{Type: "DEFAULT", SectionBreakLocation: location}
	case "footer":
		request.CreateFooter = &api.CreateFooterRequest{Type: "DEFAULT", SectionBreakLocation: location}
	case "footnote":
		request.CreateFootnote = &api.CreateFootnoteRequest{Location: location}
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}

	out, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: []*api.Request{request}, RequiredRevisionID: revision})
	if e != nil {
		return out, e
	}
	segmentID := ""

	for _, reply := range out.Replies {
		if reply == nil {
			continue
		}

		if reply.CreateHeader != nil {
			segmentID = reply.CreateHeader.HeaderId
		}

		if reply.CreateFooter != nil {
			segmentID = reply.CreateFooter.FooterId
		}

		if reply.CreateFootnote != nil {
			segmentID = reply.CreateFootnote.FootnoteId
		}
	}

	if segmentID == "" {
		return out, core.E("partial_effect", 502, "segment creation may have succeeded but Google omitted its ID; reconcile the document")
	}

	if in.Text == "" {
		return out, nil
	}

	fillRevision := richRevision(out)
	if fillRevision == "" {
		fresh, _, _, err := s.insertDocument(ctx, a, in.DocumentID, tabID, true)
		if err != nil {
			return out, core.E("partial_effect", 502, "segment created but fresh revision unavailable; do not recreate")
		}
		fillRevision = fresh.RevisionId
	}

	filled, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: []*api.Request{{InsertText: &api.InsertTextRequest{Text: in.Text, EndOfSegmentLocation: &api.EndOfSegmentLocation{SegmentId: segmentID, TabId: tabID}}}}, RequiredRevisionID: fillRevision})
	if e != nil {
		return out, core.E("partial_effect", 502, kind+" "+segmentID+" was created but initial text failed or is uncertain; do not recreate")
	}

	out.Replies = append(out.Replies, filled.Replies...)
	out.WriteControl = filled.WriteControl

	return out, nil
}

type TableCreateInput struct {
	registry.MutationInput
	DocumentID string `json:"document_id"`
	InsertPlacement
	Rows               int64      `json:"rows"`
	Cols               int64      `json:"cols"`
	Values             [][]string `json:"values,omitempty"`
	RequiredRevisionID string     `json:"required_revision_id,omitempty"`
}

func (in TableCreateInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	if e := in.validate(""); e != nil {
		return e
	}

	if in.At != "" {
		return invalid("table insertion supports index or at_end")
	}

	if in.Rows < 1 || in.Cols < 1 || in.Rows > 1000 || in.Cols > 1000 || in.Rows*in.Cols > 1000 {
		return invalid("table requires 1-1000 cells")
	}

	if in.Values == nil {
		return nil
	}

	if int64(len(in.Values)) != in.Rows {
		return invalid("values row count differs from rows")
	}
	count := 0

	for row, cells := range in.Values {
		if int64(len(cells)) != in.Cols {
			return invalid("values column count differs from cols")
		}

		for _, value := range cells {
			reqs, e := richCellRequests(value, 1, "", row == 0)
			if e != nil {
				return e
			}
			count += len(reqs)
		}
	}

	if count > 1000 {
		return invalid("table cell formatting exceeds 1000 requests; split the table")
	}

	return nil
}

func (s *Service) InsertTable(ctx context.Context, a core.Access, in TableCreateInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	selector, _ := in.selector()

	doc, tab, tabID, e := s.insertDocument(ctx, a, in.DocumentID, selector, true)
	if e != nil {
		return nil, e
	}

	place, e := resolveInsertPlacement(in.InsertPlacement, tab.Body.Content, tabID, "", doc.RevisionId)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}

	out, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: revision, Requests: []*api.Request{{InsertTable: &api.InsertTableRequest{Rows: in.Rows, Columns: in.Cols, Location: &api.Location{Index: place.Index, TabId: tabID}}}}})
	if e != nil || in.Values == nil {
		return out, e
	}

	next, tab, _, e := s.insertDocument(ctx, a, in.DocumentID, tabID, true)
	if e != nil {
		return out, core.E("partial_effect", 502, "table inserted but fresh cell indices unavailable; do not recreate")
	}

	if rev := richRevision(out); rev != "" && next.RevisionId != rev {
		return out, core.E("partial_effect", 409, "table inserted but document changed before population; reconcile")
	}
	var table *api.Table

	for _, el := range tab.Body.Content {
		if el != nil && el.Table != nil && el.StartIndex == place.Index+1 {
			table = el.Table
			break
		}
	}

	if table == nil || int64(len(table.TableRows)) != in.Rows {
		return out, core.E("partial_effect", 502, "inserted table could not be identified exactly")
	}
	requests := []*api.Request{}

	for row := int(in.Rows) - 1; row >= 0; row-- {
		if table.TableRows[row] == nil || int64(len(table.TableRows[row].TableCells)) != in.Cols {
			return out, core.E("partial_effect", 502, "inserted table dimensions differ")
		}

		for col := int(in.Cols) - 1; col >= 0; col-- {
			cell := table.TableRows[row].TableCells[col]
			if cell == nil || len(cell.Content) == 0 || cell.Content[0] == nil {
				return out, core.E("partial_effect", 502, "inserted table cell index unavailable")
			}

			group, cellErr := richCellRequests(in.Values[row][col], cell.Content[0].StartIndex, tabID, row == 0)
			if cellErr != nil {
				return out, core.E("partial_effect", 502, "table cell rendering failed")
			}

			requests = append(requests, group...)
		}
	}

	if len(requests) == 0 {
		return out, nil
	}

	filled, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: next.RevisionId, Requests: requests})
	if e != nil {
		return out, core.E("partial_effect", 502, "table inserted but initial values failed or are uncertain; do not recreate")
	}

	return filled, nil
}

type InsertInput struct {
	PlanMutationInput
	DocumentID string `json:"document_id"`
	InsertPlacement
	Content            string `json:"content,omitempty"`
	UploadID           string `json:"upload_id,omitempty"`
	Segment            string `json:"segment,omitempty"`
	Markdown           bool   `json:"markdown,omitempty"`
	PlanOnly           bool   `json:"plan_only,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in InsertInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	if in.Content != "" && in.UploadID != "" {
		return invalid("content and upload_id are mutually exclusive")
	}

	if e := in.validate(in.Segment); e != nil {
		return e
	}

	return validateSimpleMarkdown(in.Content, in.Markdown)
}

func (s *Service) Insert(ctx context.Context, a core.Access, in InsertInput) (*PlannedDocBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.UploadID != "" {
		if s.Transfers == nil {
			return nil, core.BeforeEffect(invalid("text staging unavailable"))
		}
		id := in.UploadID

		f, _, e := s.Transfers.OpenUpload(ctx, id, a, "docs.insert")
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
		in.Content = string(data)
		out, e := s.Insert(ctx, a, in)

		var before *core.BeforeEffectError
		if e == nil {
			finish := s.Transfers.FinishUpload(ctx, id, a, !in.PlanOnly, in.PlanOnly)
			if finish != nil {
				return out, wrapErr(finish)
			}
		} else if errors.As(e, &before) {
			_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
		}

		return out, e
	}
	selector, _ := in.selector()

	doc, tab, tabID, e := s.insertDocument(ctx, a, in.DocumentID, selector, !in.PlanOnly)
	if e != nil {
		return nil, e
	}

	if in.RequiredRevisionID != "" && in.RequiredRevisionID != doc.RevisionId {
		return nil, core.BeforeEffect(core.E("conflict", 409, "document has changed; read its current revision before editing"))
	}

	content, e := insertContent(tab, in.Segment)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	place, e := resolveInsertPlacement(in.InsertPlacement, content, tabID, in.Segment, doc.RevisionId)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	text := in.Content

	var styles []*api.Request
	if in.Markdown {
		styles, text, _ = docsmarkdown.MarkdownToDocsRequests(docsmarkdown.ParseMarkdown(text), place.Index, tabID)
	}

	requests := []*api.Request{}
	if text != "" {
		requests = append(requests, &api.Request{InsertText: &api.InsertTextRequest{Text: text, Location: &api.Location{Index: place.Index, TabId: tabID, SegmentId: in.Segment, ForceSendFields: []string{"Index"}}}})
	}

	for _, r := range styles {
		if in.Segment != "" {
			if r.UpdateTextStyle != nil && r.UpdateTextStyle.Range != nil {
				r.UpdateTextStyle.Range.SegmentId = in.Segment
			}

			if r.UpdateParagraphStyle != nil && r.UpdateParagraphStyle.Range != nil {
				r.UpdateParagraphStyle.Range.SegmentId = in.Segment
			}

			if r.CreateParagraphBullets != nil && r.CreateParagraphBullets.Range != nil {
				r.CreateParagraphBullets.Range.SegmentId = in.Segment
			}

			if r.DeleteParagraphBullets != nil && r.DeleteParagraphBullets.Range != nil {
				r.DeleteParagraphBullets.Range.SegmentId = in.Segment
			}
		}

		requests = append(requests, r)
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}
	out, e := s.finishRequests(ctx, a, in.DocumentID, in.mutation(), requests, revision, in.PlanOnly)
	// This operation has only one atomic Docs batch and no earlier provider
	// writes. Google validates the entire batch before applying any request.
	var rejected *googleapi.Error
	if errors.As(e, &rejected) && rejected.Code == http.StatusBadRequest {
		return nil, core.BeforeEffect(invalid("document insert rejected; check the request and current revision"))
	}

	return out, e
}

func (s *Service) registerCompositeSegment(r *registry.Registry, id, kind string) error {
	d := s.descriptor(id, "", "write", "Create a native "+kind+" at a resolved section/location, then populate optional inline or owned staged text; partial outcomes are never recreated automatically.")
	d.AcceptsUpload = true
	var handler func(context.Context, core.Access, SegmentCreateInput) (*api.BatchUpdateDocumentResponse, error)

	switch kind {
	case "header":
		handler = s.CreateHeader
	case "footer":
		handler = s.CreateFooter
	default:
		handler = s.CreateFootnote
	}

	return wrapErr(registry.Add(r, d, handler))
}

func (s *Service) registerCompositeInsert(r *registry.Registry) error {
	d := s.plannedDescriptor("docs.insert", "", "write", "Insert text or Markdown at an exact index, literal anchor, or body/segment end.")
	d.AcceptsUpload = true

	return wrapErr(registry.Add(r, d, s.Insert))
}
