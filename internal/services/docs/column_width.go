package docs

import (
	"context"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

type ColumnWidthInput struct {
	PlanMutationInput
	DocumentID        string  `json:"document_id"`
	Tab               string  `json:"tab,omitempty"`
	TableIndex        int     `json:"table_index,omitempty"`
	Col               int     `json:"col,omitempty"`
	Width             float64 `json:"width,omitempty"`
	EvenlyDistributed bool    `json:"evenly_distributed,omitempty"`
	PlanOnly          bool    `json:"plan_only,omitempty"`
}

func (in ColumnWidthInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	if in.Col < 0 {
		return invalid("col must be positive")
	}

	if in.EvenlyDistributed {
		if in.Width != 0 {
			return invalid("width conflicts with evenly_distributed")
		}
	} else if in.Width < 5 || in.Col < 1 {
		return invalid("fixed width requires col and at least 5 points")
	}

	return nil
}

func (s *Service) ColumnWidth(ctx context.Context, a core.Access, in ColumnWidthInput) (*PlannedDocBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	doc, tab, id, e := s.insertDocument(ctx, a, in.DocumentID, in.Tab, !in.PlanOnly)
	if e != nil {
		return nil, e
	}

	table, e := selectedNativeTable(tab, in.TableIndex)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	count := int(table.table.Columns)
	if count == 0 && len(table.table.TableRows) > 0 && table.table.TableRows[0] != nil {
		count = len(table.table.TableRows[0].TableCells)
	}

	if count < 1 || in.Col > count {
		return nil, core.BeforeEffect(invalid("column outside table"))
	}
	props := &api.TableColumnProperties{WidthType: "EVENLY_DISTRIBUTED"}
	fields := "widthType"

	if !in.EvenlyDistributed {
		props.WidthType = "FIXED_WIDTH"
		props.Width = &api.Dimension{Magnitude: in.Width, Unit: "PT"}
		fields = "width,widthType"
	}

	request := &api.UpdateTableColumnPropertiesRequest{TableStartLocation: &api.Location{Index: table.start, TabId: id}, TableColumnProperties: props, Fields: fields}
	if in.Col > 0 {
		request.ColumnIndices = []int64{int64(in.Col - 1)}
	}

	return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), []*api.Request{{UpdateTableColumnProperties: request}}, doc.RevisionId, in.PlanOnly)
}
