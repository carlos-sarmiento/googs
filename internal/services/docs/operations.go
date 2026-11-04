package docs

import (
	"context"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	api "google.golang.org/api/docs/v1"
)

type RequestInput[T any] struct {
	PlanMutationInput
	DocumentID         string `json:"document_id"`
	Request            *T     `json:"request"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
	PlanOnly           bool   `json:"plan_only,omitempty"`
}

func (in RequestInput[T]) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if in.Request == nil {
		return invalid("request is required")
	}
	return nil
}
func addRequest[T any](r *registry.Registry, s *Service, id, effect string, aliases []string, build func(*T) *api.Request) error {
	d := s.plannedDescriptor("docs."+id, "", effect, "Apply a typed native "+id+" request with explicit document locations and an optional revision guard.")
	d.Sources = append(d.Sources, aliases...)
	return registry.Add(r, d, func(ctx context.Context, a core.Access, in RequestInput[T]) (*PlannedDocBatch, error) {
		return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), []*api.Request{build(in.Request)}, in.RequiredRevisionID, in.PlanOnly)
	})
}
func (s *Service) registerOperations(r *registry.Registry) error {
	adds := []func() error{
		func() error {
			return addRequest(r, s, "tabs.add", "write", []string{"docs.add-tab"}, func(v *api.AddDocumentTabRequest) *api.Request { return &api.Request{AddDocumentTab: v} })
		},
		func() error {
			return addRequest(r, s, "tabs.delete", "destructive", []string{"docs.delete-tab"}, func(v *api.DeleteTabRequest) *api.Request { return &api.Request{DeleteTab: v} })
		},
		func() error {
			return addRequest(r, s, "tabs.rename", "write", []string{"docs.rename-tab"}, func(v *api.UpdateDocumentTabPropertiesRequest) *api.Request {
				return &api.Request{UpdateDocumentTabProperties: v}
			})
		},
		func() error {
			return s.registerCompositeInsert(r)
		},
		func() error {
			return addRequest(r, s, "delete", "destructive", nil, func(v *api.DeleteContentRangeRequest) *api.Request { return &api.Request{DeleteContentRange: v} })
		},
		func() error {
			return registry.Add(r, s.formattingDescriptor("format"), s.Format)
		},
		func() error {
			return registry.Add(r, s.formattingDescriptor("page-layout"), s.PageLayout)
		},
		func() error {
			return addRequest(r, s, "section-columns", "write", nil, func(v *api.UpdateSectionStyleRequest) *api.Request { return &api.Request{UpdateSectionStyle: v} })
		},
		func() error {
			return addRequest(r, s, "insert-date-chip", "write", nil, func(v *api.InsertDateRequest) *api.Request { return &api.Request{InsertDate: v} })
		},
		func() error {
			return addRequest(r, s, "insert-file-chip", "write", nil, func(v *api.InsertRichLinkRequest) *api.Request { return &api.Request{InsertRichLink: v} })
		},
		func() error {
			return addRequest(r, s, "insert-person", "write", nil, func(v *api.InsertPersonRequest) *api.Request { return &api.Request{InsertPerson: v} })
		},
		func() error {
			return s.registerCompositeSegment(r,"docs.insert-footnote","footnote")
		},

		func() error {
			return addRequest(r, s, "insert-page-break", "write", nil, func(v *api.InsertPageBreakRequest) *api.Request { return &api.Request{InsertPageBreak: v} })
		},
		func() error {
			return addRequest(r, s, "insert-section-break", "write", nil, func(v *api.InsertSectionBreakRequest) *api.Request { return &api.Request{InsertSectionBreak: v} })
		},
		func() error {
			return registry.Add(r,s.descriptor("docs.insert-table","","write","Insert a native table and populate initial cell values in reverse index order with revision guards."),s.InsertTable)
		},
		func() error {
			return addRequest(r, s, "table-column.insert", "write", nil, func(v *api.InsertTableColumnRequest) *api.Request { return &api.Request{InsertTableColumn: v} })
		},
		func() error {
			return addRequest(r, s, "table-column.delete", "destructive", nil, func(v *api.DeleteTableColumnRequest) *api.Request { return &api.Request{DeleteTableColumn: v} })
		},
		func() error {
			return addRequest(r, s, "table-row.insert", "write", nil, func(v *api.InsertTableRowRequest) *api.Request { return &api.Request{InsertTableRow: v} })
		},
		func() error {
			return addRequest(r, s, "table-row.delete", "destructive", nil, func(v *api.DeleteTableRowRequest) *api.Request { return &api.Request{DeleteTableRow: v} })
		},
		func() error {
			return addRequest(r, s, "table-row.pin-header", "write", nil, func(v *api.PinTableHeaderRowsRequest) *api.Request { return &api.Request{PinTableHeaderRows: v} })
		},
		func() error {
			return addRequest(r, s, "table-row.style", "write", nil, func(v *api.UpdateTableRowStyleRequest) *api.Request { return &api.Request{UpdateTableRowStyle: v} })
		},
		func() error {
			return addRequest(r, s, "table-merge", "write", nil, func(v *api.MergeTableCellsRequest) *api.Request { return &api.Request{MergeTableCells: v} })
		},
		func() error {
			return addRequest(r, s, "table-unmerge", "write", nil, func(v *api.UnmergeTableCellsRequest) *api.Request { return &api.Request{UnmergeTableCells: v} })
		},
		func() error {
			return addRequest(r, s, "table-column-width", "write", nil, func(v *api.UpdateTableColumnPropertiesRequest) *api.Request {
				return &api.Request{UpdateTableColumnProperties: v}
			})
		},
		func() error {
			return addRequest(r, s, "cell-style", "write", nil, func(v *api.UpdateTableCellStyleRequest) *api.Request { return &api.Request{UpdateTableCellStyle: v} })
		},
		func() error {
			return s.registerCompositeSegment(r,"docs.header.create","header")
		},
		func() error {
			return addRequest(r, s, "header.delete", "destructive", nil, func(v *api.DeleteHeaderRequest) *api.Request { return &api.Request{DeleteHeader: v} })
		},
		func() error {
			return s.registerCompositeSegment(r,"docs.footer.create","footer")
		},
		func() error {
			return addRequest(r, s, "footer.delete", "destructive", nil, func(v *api.DeleteFooterRequest) *api.Request { return &api.Request{DeleteFooter: v} })
		},
		func() error {
			return addRequest(r, s, "named-range.create", "write", nil, func(v *api.CreateNamedRangeRequest) *api.Request { return &api.Request{CreateNamedRange: v} })
		},
		func() error {
			return addRequest(r, s, "named-range.delete", "destructive", nil, func(v *api.DeleteNamedRangeRequest) *api.Request { return &api.Request{DeleteNamedRange: v} })
		},
		func() error {
			return addRequest(r, s, "named-range.replace", "write", nil, func(v *api.ReplaceNamedRangeContentRequest) *api.Request {
				return &api.Request{ReplaceNamedRangeContent: v}
			})
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}
	if e := s.registerImages(r); e != nil {
		return e
	}

	if e := s.registerInspection(r); e != nil {
		return e
	}
	return s.registerComments(r)
}
