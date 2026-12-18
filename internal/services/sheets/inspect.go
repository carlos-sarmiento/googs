package sheets

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	gapi "google.golang.org/api/googleapi"
	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/sheetsa1"
)

type InspectInput struct {
	registry.AccountInput
	SpreadsheetID string `json:"spreadsheet_id"`
	Sheet         string `json:"sheet,omitempty"`
	Range         string `json:"range,omitempty"`
	NameOrID      string `json:"name_or_id,omitempty"`
	ChartID       *int64 `json:"chart_id,omitempty"`
	DataSourceID  string `json:"data_source_id,omitempty"`
	TableID       string `json:"table_id,omitempty"`
	Anchor        string `json:"anchor,omitempty"`
	Effective     bool   `json:"effective,omitempty"`
}

func (in InspectInput) Validate() error { return required(in.SpreadsheetID) }

type Cell struct {
	SheetID int64         `json:"sheet_id"`
	Sheet   string        `json:"sheet"`
	Row     int64         `json:"row"`
	Col     int64         `json:"col"`
	Anchor  string        `json:"anchor"`
	Data    *api.CellData `json:"data"`
}
type Inspection struct {
	SpreadsheetID       string                           `json:"spreadsheet_id"`
	Items               []any                            `json:"items"`
	Sheets              []*api.SheetProperties           `json:"sheets,omitempty"`
	DataSourceSchedules []*api.DataSourceRefreshSchedule `json:"data_source_schedules,omitempty"`
}

func (s *Service) inspect(ctx context.Context, a core.Access, in InspectInput, kind string) (Inspection, error) {
	out := Inspection{SpreadsheetID: in.SpreadsheetID, Items: []any{}}
	extraScopes := []string{}
	if strings.HasPrefix(kind, "datasource.") {
		extraScopes = append(extraScopes, bigQueryReadonlyScope)
	}
	c, e := s.client(ctx, a.Account, false, extraScopes...)
	if e != nil {
		return out, e
	}
	grid := strings.HasPrefix(kind, "datasource.table.") || kind == "notes" || kind == "links.get" || kind == "read-format" || kind == "validation.get"
	fields := "spreadsheetId,namedRanges,dataSources,dataSourceSchedules,sheets(properties,charts,tables,bandedRanges,conditionalFormats)"
	if grid {
		fields = "spreadsheetId,dataSources,sheets(properties,data(startRow,startColumn,rowData(values(note,formattedValue,hyperlink,textFormatRuns,userEnteredFormat,effectiveFormat,dataValidation,dataSourceTable))))"
	}
	if kind == "read-format" {
		format := "userEnteredFormat"
		if in.Effective {
			format = "effectiveFormat"
		}
		fields = "spreadsheetId,sheets(properties,data(startRow,startColumn,rowData(values(" + format + ",formattedValue))))"
	} else if in.Effective {
		return out, invalid("effective is only valid for read-format")
	}
	q := c.Spreadsheets.Get(in.SpreadsheetID).IncludeGridData(grid).Fields(gapi.Field(fields)).Context(ctx)
	if in.Range != "" {
		q = q.Ranges(in.Range)
	} else if in.Anchor != "" {
		q = q.Ranges(in.Anchor)
	}
	book, e := q.Do()
	if e != nil {
		return out, e
	}
	for _, sheet := range book.Sheets {
		if sheet != nil && sheet.Properties != nil {
			out.Sheets = append(out.Sheets, sheet.Properties)
		}
	}
	switch kind {
	case "named-ranges.list", "named-ranges.get":
		for _, v := range book.NamedRanges {
			if v != nil && (kind == "named-ranges.list" || v.Name == in.NameOrID || v.NamedRangeId == in.NameOrID) {
				out.Items = append(out.Items, v)
			}
		}
	case "datasource.list", "datasource.describe":
		out.DataSourceSchedules = book.DataSourceSchedules
		for _, v := range book.DataSources {
			if v != nil && (kind == "datasource.list" || v.DataSourceId == in.DataSourceID) {
				out.Items = append(out.Items, v)
			}
		}
	default:
		for _, sheet := range book.Sheets {
			if sheet == nil || sheet.Properties == nil {
				continue
			}
			props := sheet.Properties
			if in.Sheet != "" && in.Sheet != props.Title && in.Sheet != strconv.FormatInt(props.SheetId, 10) {
				continue
			}
			switch kind {
			case "chart.list", "chart.get":
				for _, v := range sheet.Charts {
					if v != nil && (kind == "chart.list" || in.ChartID != nil && v.ChartId == *in.ChartID) {
						out.Items = append(out.Items, map[string]any{"chart": v, "sheet_id": props.SheetId, "sheet": props.Title})
					}
				}
			case "banding.list":
				for _, v := range sheet.BandedRanges {
					out.Items = append(out.Items, v)
				}
			case "conditional-format.list":
				for index, v := range sheet.ConditionalFormats {
					out.Items = append(out.Items, map[string]any{"sheet_id": props.SheetId, "index": index, "rule": v})
				}
			case "table.list", "table.get":
				for _, v := range sheet.Tables {
					if v != nil && (kind == "table.list" || v.TableId == in.TableID || v.Name == in.TableID) {
						out.Items = append(out.Items, v)
					}
				}
			default:
				for _, block := range sheet.Data {
					if block == nil {
						continue
					}
					for ri, row := range block.RowData {
						if row == nil {
							continue
						}
						for ci, v := range row.Values {
							if v == nil {
								continue
							}
							if kind == "notes" && v.Note == "" {
								continue
							}
							r, col := block.StartRow+int64(ri), block.StartColumn+int64(ci)
							anchor := sheetsa1.FormatCell(props.Title, int(r+1), int(col+1))
							if strings.HasPrefix(kind, "datasource.table.") && (v.DataSourceTable == nil || in.DataSourceID != "" && v.DataSourceTable.DataSourceId != in.DataSourceID) {
								continue
							}
							out.Items = append(out.Items, Cell{SheetID: props.SheetId, Sheet: props.Title, Row: r, Col: col, Anchor: anchor, Data: v})
						}
					}
				}
			}
		}
	}
	if kind == "table.get" && len(out.Items) > 1 {
		return out, invalid("ambiguous table name; use its table ID")
	}
	if (strings.HasSuffix(kind, ".get") && kind != "links.get" && kind != "validation.get" || strings.HasSuffix(kind, ".describe")) && len(out.Items) == 0 {
		return out, core.E("not_found", 404, "spreadsheet object not found")
	}
	return out, nil
}

type ResizeInput struct {
	registry.MutationInput
	SpreadsheetID string              `json:"spreadsheet_id"`
	Range         *api.DimensionRange `json:"range"`
	Auto          bool                `json:"auto,omitempty"`
	Pixels        int64               `json:"pixels,omitempty"`
}

func (in ResizeInput) Validate() error {
	if e := required(in.SpreadsheetID); e != nil {
		return e
	}
	if in.Range == nil || in.Range.StartIndex < 0 || in.Range.EndIndex <= in.Range.StartIndex {
		return invalid("a bounded dimension range is required")
	}
	if !in.Auto && in.Pixels <= 0 || in.Auto && in.Pixels != 0 {
		return invalid("choose auto or a positive pixel size")
	}
	return nil
}

func (s *Service) resize(ctx context.Context, a core.Access, in ResizeInput, dimension string) (*api.BatchUpdateSpreadsheetResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}
	rng := *in.Range
	if rng.Dimension != "" && rng.Dimension != dimension {
		return nil, invalid("range has the wrong dimension")
	}
	rng.Dimension = dimension
	req := &api.Request{}
	if in.Auto {
		req.AutoResizeDimensions = &api.AutoResizeDimensionsRequest{Dimensions: &rng}
	} else {
		req.UpdateDimensionProperties = &api.UpdateDimensionPropertiesRequest{Range: &rng, Properties: &api.DimensionProperties{PixelSize: in.Pixels}, Fields: "pixelSize"}
	}
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, SpreadsheetID: in.SpreadsheetID, Requests: []*api.Request{req}})
}

type TableClearInput struct {
	registry.MutationInput
	SpreadsheetID string `json:"spreadsheet_id"`
	TableID       string `json:"table_id"`
}

func (in TableClearInput) Validate() error { return required(in.SpreadsheetID, in.TableID) }
func (s *Service) clearTable(ctx context.Context, a core.Access, in TableClearInput) (*api.ClearValuesResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties,tables)").Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	table, props, e := findTable(book, in.TableID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	if table.Range == nil {
		return nil, core.BeforeEffect(invalid("table has no bounded range"))
	}
	rng := *table.Range
	rng.StartRowIndex++
	if table.RowsProperties != nil && table.RowsProperties.FooterColorStyle != nil {
		rng.EndRowIndex--
	}
	if rng.EndRowIndex <= rng.StartRowIndex {
		return &api.ClearValuesResponse{SpreadsheetId: in.SpreadsheetID}, nil
	}
	return c.Spreadsheets.Values.Clear(in.SpreadsheetID, sheetsa1.FormatGridRange(props.Title, &rng), &api.ClearValuesRequest{}).Context(ctx).Do()
}

type DataTableReadInput struct {
	registry.AccountInput
	SpreadsheetID string `json:"spreadsheet_id"`
	Anchor        string `json:"anchor"`
	MaxRows       int64  `json:"max_rows,omitempty"`
	Render        string `json:"render,omitempty"`
}

func (in DataTableReadInput) Validate() error {
	if e := required(in.SpreadsheetID, in.Anchor); e != nil {
		return e
	}
	r, e := sheetsa1.Parse(in.Anchor)
	if e != nil || r.SheetName == "" || r.StartRow < 1 || r.StartCol < 1 || r.StartRow != r.EndRow || r.StartCol != r.EndCol {
		return invalid("anchor must be one cell with a sheet name")
	}
	if in.MaxRows < 0 || in.MaxRows > 100000 {
		return invalid("max_rows must be 1 through 100000")
	}
	return (GetInput{SpreadsheetID: in.SpreadsheetID, Range: in.Anchor, Render: in.Render}).Validate()
}

type DataTableResult struct {
	SpreadsheetID string          `json:"spreadsheet_id"`
	Anchor        string          `json:"anchor"`
	DataSourceID  string          `json:"data_source_id"`
	Truncated     bool            `json:"truncated"`
	Values        *api.ValueRange `json:"values"`
}

func (s *Service) readDataTable(ctx context.Context, a core.Access, in DataTableReadInput) (DataTableResult, error) {
	var out DataTableResult
	if e := in.Validate(); e != nil {
		return out, e
	}
	result, e := s.inspect(ctx, a, InspectInput{SpreadsheetID: in.SpreadsheetID, Anchor: in.Anchor}, "datasource.table.describe")
	if e != nil {
		return out, e
	}
	cell := result.Items[0].(Cell)
	table := cell.Data.DataSourceTable
	cols := len(table.Columns)
	if cols == 0 {
		c, e := s.client(ctx, a.Account, false)
		if e != nil {
			return out, e
		}
		book, e := c.Spreadsheets.Get(in.SpreadsheetID).Fields("sheets(properties(dataSourceSheetProperties))").Context(ctx).Do()
		if e != nil {
			return out, e
		}
		for _, sheet := range book.Sheets {
			if sheet != nil && sheet.Properties != nil && sheet.Properties.DataSourceSheetProperties != nil && sheet.Properties.DataSourceSheetProperties.DataSourceId == table.DataSourceId {
				cols = len(sheet.Properties.DataSourceSheetProperties.Columns)
				break
			}
		}
	}
	if cols < 1 {
		return out, core.E("provider_error", 502, "Google did not report data-source table columns")
	}
	rows := in.MaxRows
	if rows == 0 {
		rows = 1000
	}
	truncated := table.RowLimit == 0 || table.RowLimit > rows
	if table.RowLimit > 0 && table.RowLimit < rows {
		rows = table.RowLimit
	}
	endCol, _ := sheetsa1.ColumnLetters(int(cell.Col) + cols)
	startCol, _ := sheetsa1.ColumnLetters(int(cell.Col) + 1)
	rng := fmt.Sprintf("%s%s%d:%s%d", sheetsa1.SheetPrefix(cell.Sheet), startCol, cell.Row+1, endCol, cell.Row+rows+1)
	values, e := s.Get(ctx, a, GetInput{SpreadsheetID: in.SpreadsheetID, Range: rng, Render: in.Render})
	return DataTableResult{SpreadsheetID: in.SpreadsheetID, Anchor: cell.Anchor, DataSourceID: table.DataSourceId, Truncated: truncated, Values: values}, e
}

func (s *Service) registerInspection(r *registry.Registry) error {
	if e := registry.Add(r, s.descriptor("sheets.validation.get", "", "read", "Read explicit cell rules and compact table-managed dropdown ranges; explicit cell rules take precedence."), s.ValidationRead); e != nil {
		return e
	}
	for _, kind := range []string{"banding.list", "chart.get", "chart.list", "conditional-format.list", "datasource.describe", "datasource.list", "datasource.table.describe", "datasource.table.list", "named-ranges.get", "named-ranges.list", "notes", "links.get", "read-format", "table.get", "table.list"} {
		kind := kind
		if e := registry.Add(r, s.descriptor("sheets."+kind, "", "read", "Read native "+kind+" metadata with optional sheet, range or object selection."), func(ctx context.Context, a core.Access, in InspectInput) (Inspection, error) {
			return s.inspect(ctx, a, in, kind)
		}); e != nil {
			return e
		}
	}
	for _, dimension := range []string{"ROWS", "COLUMNS"} {
		dimension := dimension
		id := "sheets.resize-" + strings.ToLower(dimension)
		if e := registry.Add(r, s.descriptor(id, "", "write", "Resize a dimension range automatically or to an explicit pixel size."), func(ctx context.Context, a core.Access, in DimensionInput) (*PlannedBatch, error) {
			return s.dimension(ctx, a, in, dimension)
		}); e != nil {
			return e
		}
	}
	if e := registry.Add(r, s.descriptor("sheets.table.clear", "", "destructive", "Clear table body values while retaining the header and table definition."), s.clearTable); e != nil {
		return e
	}
	if e := registry.Add(r, s.descriptor("sheets.datasource.table.read", "", "read", "Read bounded values from an anchored data-source table."), s.readDataTable); e != nil {
		return e
	}
	if e := registry.Add(r, s.descriptor("sheets.table.append", "", "write", "Append bounded values to a table ID or name with RAW/USER_ENTERED parsing and INSERT_ROWS."), s.TableAppend); e != nil {
		return e
	}
	if e := registry.Add(r, s.descriptor("sheets.links.set", "", "write", "Set one or multiple rich-text links atomically; Unicode run offsets use UTF-16. Supports typed cells, literal JSON, or owned uploads."), s.Links); e != nil {
		return e
	}
	return registry.Add(r, s.descriptor("sheets.validation.clear", "", "write", "Clear ordinary cell validation or fully selected table dropdown columns."), func(ctx context.Context, a core.Access, in ValidationInput) (*api.BatchUpdateSpreadsheetResponse, error) {
		return s.validationMutate(ctx, a, in, true)
	})
}
