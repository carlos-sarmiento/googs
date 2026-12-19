package docs

import (
	"context"
	"strings"
	"unicode/utf16"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type PlacementMutationInput struct {
	PlanMutationInput
	DocumentID string `json:"document_id"`
	InsertPlacement
	PlanOnly           bool   `json:"plan_only,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in PlacementMutationInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	return in.validate("")
}

func (s *Service) placementSnapshot(ctx context.Context, a core.Access, in PlacementMutationInput) (*api.Document, *api.DocumentTab, string, docsedit.ResolvedPlacement, error) {
	if e := in.Validate(); e != nil {
		return nil, nil, "", docsedit.ResolvedPlacement{}, core.BeforeEffect(e)
	}
	selector, _ := in.selector()

	doc, tab, id, e := s.insertDocument(ctx, a, in.DocumentID, selector, !in.PlanOnly)
	if e != nil {
		return nil, nil, "", docsedit.ResolvedPlacement{}, e
	}

	place, e := resolveInsertPlacement(in.InsertPlacement, tab.Body.Content, id, "", doc.RevisionId)
	if e != nil {
		return nil, nil, "", place, core.BeforeEffect(e)
	}

	return doc, tab, id, place, nil
}

func (s *Service) finishPlacement(ctx context.Context, a core.Access, in PlacementMutationInput, doc *api.Document, reqs []*api.Request) (*PlannedDocBatch, error) {
	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}

	return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), reqs, revision, in.PlanOnly)
}

func locationInTable(tab *api.DocumentTab, index int64) bool {
	for _, el := range tab.Body.Content {
		if el != nil && el.Table != nil && el.StartIndex <= index && index < el.EndIndex {
			return true
		}
	}

	return false
}

func (s *Service) InsertPageBreak(ctx context.Context, a core.Access, in PlacementMutationInput) (*PlannedDocBatch, error) {
	doc, tab, id, p, e := s.placementSnapshot(ctx, a, in)
	if e != nil {
		return nil, e
	}

	if p.InTable || locationInTable(tab, p.Index) {
		return nil, core.BeforeEffect(invalid("page breaks cannot be inserted inside tables"))
	}

	return s.finishPlacement(ctx, a, in, doc, []*api.Request{{InsertPageBreak: &api.InsertPageBreakRequest{Location: &api.Location{Index: p.Index, TabId: id}}}})
}

type SectionBreakInput struct {
	PlacementMutationInput
	Type string `json:"type,omitempty"`
}

func (in SectionBreakInput) Validate() error {
	if e := in.PlacementMutationInput.Validate(); e != nil {
		return e
	}

	switch strings.ToLower(in.Type) {
	case "", "next-page", "continuous":
		return nil
	}

	return invalid("type must be next-page or continuous")
}

func (s *Service) InsertSectionBreak(ctx context.Context, a core.Access, in SectionBreakInput) (*PlannedDocBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	doc, tab, id, p, e := s.placementSnapshot(ctx, a, in.PlacementMutationInput)
	if e != nil {
		return nil, e
	}

	if p.InTable || locationInTable(tab, p.Index) {
		return nil, core.BeforeEffect(invalid("section breaks cannot be inserted inside tables"))
	}

	kind := "NEXT_PAGE"
	if strings.EqualFold(in.Type, "continuous") {
		kind = "CONTINUOUS"
	}

	return s.finishPlacement(ctx, a, in.PlacementMutationInput, doc, []*api.Request{{InsertSectionBreak: &api.InsertSectionBreakRequest{SectionType: kind, Location: &api.Location{Index: p.Index, TabId: id}}}})
}

type PersonInsertInput struct {
	PlacementMutationInput
	Email string `json:"email"`
}

func (in PersonInsertInput) Validate() error {
	if strings.TrimSpace(in.Email) == "" {
		return invalid("email is required")
	}

	return in.PlacementMutationInput.Validate()
}

func (s *Service) InsertPerson(ctx context.Context, a core.Access, in PersonInsertInput) (*PlannedDocBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	doc, _, id, p, e := s.placementSnapshot(ctx, a, in.PlacementMutationInput)
	if e != nil {
		return nil, e
	}

	reqs := []*api.Request{}
	if p.Anchored {
		reqs = append(reqs, &api.Request{DeleteContentRange: &api.DeleteContentRangeRequest{Range: &api.Range{StartIndex: p.Range.Start, EndIndex: p.Range.End, TabId: id}}})
	}
	reqs = append(reqs, &api.Request{InsertPerson: &api.InsertPersonRequest{PersonProperties: &api.PersonProperties{Email: strings.TrimSpace(in.Email)}, Location: &api.Location{Index: p.Index, TabId: id}}})

	return s.finishPlacement(ctx, a, in.PlacementMutationInput, doc, reqs)
}

type RangeMutationInput struct {
	PlacementMutationInput
	Start   *int64 `json:"start,omitempty"`
	End     *int64 `json:"end,omitempty"`
	Segment string `json:"segment,omitempty"`
}

func (in RangeMutationInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	if _, e := in.selector(); e != nil {
		return e
	}

	if in.Index != nil || in.AtEnd {
		return invalid("range operations require start/end or at")
	}

	_, e := docsedit.PlanRangePlacement(docsedit.RangePlacementOptions{Start: in.Start, End: in.End, AllowZero: in.Segment != "", Anchor: docsedit.AnchorOptions{Text: in.At, Provided: in.At != "", Occurrence: in.Occurrence, MatchCase: in.MatchCase}})
	if e != nil {
		return invalid(e.Error())
	}

	return nil
}

func (s *Service) resolveRange(ctx context.Context, a core.Access, in RangeMutationInput) (*api.Document, *api.DocumentTab, *api.Range, error) {
	if e := in.Validate(); e != nil {
		return nil, nil, nil, core.BeforeEffect(e)
	}
	selector, _ := in.selector()

	doc, tab, id, e := s.insertDocument(ctx, a, in.DocumentID, selector, !in.PlanOnly)
	if e != nil {
		return nil, nil, nil, e
	}

	content, e := insertContent(tab, in.Segment)
	if e != nil {
		return nil, nil, nil, core.BeforeEffect(e)
	}
	var start, end int64

	if in.At != "" {
		p, e := resolveInsertPlacement(in.InsertPlacement, content, id, in.Segment, doc.RevisionId)
		if e != nil {
			return nil, nil, nil, core.BeforeEffect(e)
		}
		start, end = p.Range.Start, p.Range.End
	} else {
		start, end = *in.Start, *in.End
	}

	limit := int64(0)
	for _, el := range content {
		if el != nil && el.EndIndex > limit {
			limit = el.EndIndex
		}
	}

	if end >= limit {
		return nil, nil, nil, core.BeforeEffect(invalid("range reaches beyond editable content"))
	}

	return doc, tab, &api.Range{StartIndex: start, EndIndex: end, TabId: id, SegmentId: in.Segment, ForceSendFields: []string{"StartIndex"}}, nil
}

func (s *Service) DeleteContent(ctx context.Context, a core.Access, in RangeMutationInput) (*PlannedDocBatch, error) {
	doc, _, span, e := s.resolveRange(ctx, a, in)
	if e != nil {
		return nil, e
	}

	return s.finishPlacement(ctx, a, in.PlacementMutationInput, doc, []*api.Request{{DeleteContentRange: &api.DeleteContentRangeRequest{Range: span}}})
}

type NamedCreateInput struct {
	RangeMutationInput
	Name string `json:"name"`
}

func (in NamedCreateInput) Validate() error {
	if strings.TrimSpace(in.Name) == "" || len(utf16.Encode([]rune(in.Name))) > 256 {
		return invalid("name requires 1-256 UTF-16 units")
	}

	if in.Segment != "" {
		return invalid("named ranges require body content")
	}

	return in.RangeMutationInput.Validate()
}

func (s *Service) CreateNamedRange(ctx context.Context, a core.Access, in NamedCreateInput) (*PlannedDocBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	doc, tab, span, e := s.resolveRange(ctx, a, in.RangeMutationInput)
	if e != nil {
		return nil, e
	}

	name := strings.TrimSpace(in.Name)
	for key, group := range tab.NamedRanges {
		if key == name {
			return nil, core.BeforeEffect(invalid("named range name already exists"))
		}

		for _, item := range group.NamedRanges {
			if item != nil && item.Name == name {
				return nil, core.BeforeEffect(invalid("named range name already exists"))
			}
		}
	}

	return s.finishPlacement(ctx, a, in.PlacementMutationInput, doc, []*api.Request{{CreateNamedRange: &api.CreateNamedRangeRequest{Name: name, Range: span}}})
}

type NamedReplaceInput struct {
	registry.MutationInput
	DocumentID string  `json:"document_id"`
	NameOrID   string  `json:"name_or_id"`
	Text       *string `json:"text,omitempty"`
	UploadID   string  `json:"upload_id,omitempty"`
	Tab        string  `json:"tab,omitempty"`
	TabID      string  `json:"tab_id,omitempty"`
}

func (in NamedReplaceInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	if strings.TrimSpace(in.NameOrID) == "" {
		return invalid("name_or_id is required")
	}

	if (in.Text == nil) == (in.UploadID == "") {
		return invalid("provide exactly one of text or upload_id")
	}
	_, e := (InsertPlacement{Tab: in.Tab, TabID: in.TabID}).selector()

	return e
}

func (s *Service) ReplaceNamedRange(ctx context.Context, a core.Access, in NamedReplaceInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.UploadID != "" {
		return s.withStagedText(ctx, a, in.UploadID, "docs.named-range.replace", func(text string) (*api.BatchUpdateDocumentResponse, error) {
			in.UploadID = ""
			in.Text = &text

			return s.ReplaceNamedRange(ctx, a, in)
		})
	}
	selector, _ := (InsertPlacement{Tab: in.Tab, TabID: in.TabID}).selector()

	doc, tab, id, e := s.insertDocument(ctx, a, in.DocumentID, selector, true)
	if e != nil {
		return nil, e
	}
	matches := map[string]bool{}
	exact := ""

	for _, group := range tab.NamedRanges {
		for _, item := range group.NamedRanges {
			if item == nil {
				continue
			}

			if item.NamedRangeId == in.NameOrID {
				exact = item.NamedRangeId
			}

			if item.Name == in.NameOrID {
				matches[item.NamedRangeId] = true
			}
		}
	}

	if exact == "" {
		if len(matches) != 1 {
			return nil, core.BeforeEffect(invalid("named range absent or ambiguous; use an exact ID"))
		}

		for key := range matches {
			exact = key
		}
	}

	q := &api.ReplaceNamedRangeContentRequest{NamedRangeId: exact, Text: *in.Text, ForceSendFields: []string{"Text"}}
	if id != "" {
		q.TabsCriteria = &api.TabsCriteria{TabIds: []string{id}}
	}

	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: doc.RevisionId, Requests: []*api.Request{{ReplaceNamedRangeContent: q}}})
}
