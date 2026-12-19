package docs

import (
	"context"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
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

	return wrapErr(registry.Add(r, d, func(ctx context.Context, a core.Access, in RequestInput[T]) (*PlannedDocBatch, error) {
		return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), []*api.Request{build(in.Request)}, in.RequiredRevisionID, in.PlanOnly)
	}))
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
			return registry.Add(r, s.plannedDescriptor("docs.delete", "", "destructive", "Resolve native document placement and apply guarded requests."), s.DeleteContent)
		},
		func() error {
			return registry.Add(r, s.formattingDescriptor("format"), s.Format)
		},
		func() error {
			return registry.Add(r, s.formattingDescriptor("page-layout"), s.PageLayout)
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.section-columns", "", "write", "Set section columns at a selected document location."), s.SectionColumns)
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.insert-date-chip", "", "write", "Insert a native date chip at a selected tab location."), s.InsertDateChip)
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.insert-file-chip", "", "write", "Insert a native Drive file chip at a selected tab location."), s.InsertFileChip)
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.insert-person", "", "write", "Resolve native document placement and apply guarded requests."), s.InsertPerson)
		},
		func() error {
			return s.registerCompositeSegment(r, "docs.insert-footnote", "footnote")
		},

		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.insert-page-break", "", "write", "Resolve native document placement and apply guarded requests."), s.InsertPageBreak)
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.insert-section-break", "", "write", "Resolve native document placement and apply guarded requests."), s.InsertSectionBreak)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.insert-table", "", "write", "Insert a native table and populate initial cell values in reverse index order with revision guards."), s.InsertTable)
		},
		func() error {
			return addRequest(r, s, "table-column.insert", "write", nil, func(v *api.InsertTableColumnRequest) *api.Request { return &api.Request{InsertTableColumn: v} })
		},
		func() error {
			return addRequest(r, s, "table-column.delete", "destructive", nil, func(v *api.DeleteTableColumnRequest) *api.Request { return &api.Request{DeleteTableColumn: v} })
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.table-row.insert", "", "write", "Insert native table rows using index, exact text, or wildcard selectors; populate optional values with fresh guarded cell indices."), s.InsertTableRow)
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
			return registry.Add(r, s.plannedDescriptor("docs.table-column-width", "", "write", "Set fixed or evenly distributed widths on selected table columns."), s.ColumnWidth)
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.cell-style", "", "write", "Style a selected table cell and its text with revision protection."), s.CellStyle)
		},
		func() error {
			return s.registerCompositeSegment(r, "docs.header.create", "header")
		},
		func() error {
			return addRequest(r, s, "header.delete", "destructive", nil, func(v *api.DeleteHeaderRequest) *api.Request { return &api.Request{DeleteHeader: v} })
		},
		func() error {
			return s.registerCompositeSegment(r, "docs.footer.create", "footer")
		},
		func() error {
			return addRequest(r, s, "footer.delete", "destructive", nil, func(v *api.DeleteFooterRequest) *api.Request { return &api.Request{DeleteFooter: v} })
		},
		func() error {
			return registry.Add(r, s.plannedDescriptor("docs.named-range.create", "", "write", "Resolve native document placement and apply guarded requests."), s.CreateNamedRange)
		},
		func() error {
			return addRequest(r, s, "named-range.delete", "destructive", nil, func(v *api.DeleteNamedRangeRequest) *api.Request { return &api.Request{DeleteNamedRange: v} })
		},
		func() error {
			d := s.descriptor("docs.named-range.replace", "", "write", "Replace an exact named range with inline or owned staged text.")
			d.AcceptsUpload = true

			return registry.Add(r, d, s.ReplaceNamedRange)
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
