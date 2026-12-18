package docs

import (
	"context"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

type SectionColumnsInput struct {
	PlanMutationInput
	InsertPlacement
	DocumentID string `json:"document_id"`
	Count      int    `json:"count"`
	Separator  string `json:"separator,omitempty"`
	PlanOnly   bool   `json:"plan_only,omitempty"`
}

func (in SectionColumnsInput) separator() (string, error) {
	switch strings.ToLower(strings.TrimSpace(in.Separator)) {
	case "", "none":
		return "NONE", nil
	case "between", "between-each-column", "between_each_column":
		return "BETWEEN_EACH_COLUMN", nil
	}
	return "", invalid("separator must be none or between")
}

func (in SectionColumnsInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if in.Count < 1 || in.Count > 3 {
		return invalid("count must be between 1 and 3")
	}
	if e := in.InsertPlacement.validate(""); e != nil {
		return e
	}
	_, e := in.separator()
	return e
}

func (s *Service) SectionColumns(ctx context.Context, a core.Access, in SectionColumnsInput) (*PlannedDocBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	selector, _ := in.selector()
	doc, tab, id, e := s.insertDocument(ctx, a, in.DocumentID, selector, !in.PlanOnly)
	if e != nil {
		return nil, e
	}
	location, e := resolveInsertPlacement(in.InsertPlacement, tab.Body.Content, id, "", doc.RevisionId)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	columns := make([]*api.SectionColumnProperties, in.Count)
	for i := range columns {
		columns[i] = &api.SectionColumnProperties{PaddingEnd: &api.Dimension{Magnitude: 36, Unit: "PT"}}
	}
	separator, _ := in.separator()
	r := &api.Request{UpdateSectionStyle: &api.UpdateSectionStyleRequest{Range: &api.Range{StartIndex: location.Index, EndIndex: location.Index + 1, TabId: id}, SectionStyle: &api.SectionStyle{ColumnProperties: columns, ColumnSeparatorStyle: separator}, Fields: "columnProperties,columnSeparatorStyle"}}
	return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), []*api.Request{r}, doc.RevisionId, in.PlanOnly)
}
