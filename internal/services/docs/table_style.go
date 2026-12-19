package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	docs "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsformat"
)

var (
	errCellNoTextRange = errors.New("target cell has no editable text range")
	errCellNoText      = errors.New("target cell has no editable text")
)

const (
	docsTableContentAlignTop    = "TOP"
	docsTableContentAlignMiddle = "MIDDLE"
	docsTableContentAlignBottom = "BOTTOM"
	docsTableBorderDashSolid    = "SOLID"
	docsTableBorderDashDot      = "DOT"
	docsTableBorderDashDash     = "DASH"
)

type CellStyleInput struct {
	PlanMutationInput
	PlanOnly        bool   `json:"plan_only,omitempty"`
	DocumentID      string `json:"document_id"`
	TableIndex      int    `json:"table_index,omitempty"`
	Row             int    `json:"row"`
	Col             int    `json:"col"`
	RowSpan         int64  `json:"row_span,omitempty"`
	ColSpan         int64  `json:"col_span,omitempty"`
	BackgroundColor string `json:"background_color,omitempty"`
	BorderAll       string `json:"border_all,omitempty"`
	BorderTop       string `json:"border_top,omitempty"`
	BorderBottom    string `json:"border_bottom,omitempty"`
	BorderLeft      string `json:"border_left,omitempty"`
	BorderRight     string `json:"border_right,omitempty"`
	PaddingAll      string `json:"padding_all,omitempty"`
	PaddingTop      string `json:"padding_top,omitempty"`
	PaddingBottom   string `json:"padding_bottom,omitempty"`
	PaddingLeft     string `json:"padding_left,omitempty"`
	PaddingRight    string `json:"padding_right,omitempty"`
	ContentAlign    string `json:"content_align,omitempty"`
	TextColor       string `json:"text_color,omitempty"`
	Bold            bool   `json:"bold,omitempty"`
	Italic          bool   `json:"italic,omitempty"`
	Underline       bool   `json:"underline,omitempty"`
	Tab             string `json:"tab,omitempty"`
}

func (c *CellStyleInput) anyStyle() bool {
	return strings.TrimSpace(c.BackgroundColor) != "" ||
		strings.TrimSpace(c.BorderAll) != "" ||
		strings.TrimSpace(c.BorderTop) != "" ||
		strings.TrimSpace(c.BorderBottom) != "" ||
		strings.TrimSpace(c.BorderLeft) != "" ||
		strings.TrimSpace(c.BorderRight) != "" ||
		strings.TrimSpace(c.PaddingAll) != "" ||
		strings.TrimSpace(c.PaddingTop) != "" ||
		strings.TrimSpace(c.PaddingBottom) != "" ||
		strings.TrimSpace(c.PaddingLeft) != "" ||
		strings.TrimSpace(c.PaddingRight) != "" ||
		strings.TrimSpace(c.ContentAlign) != "" ||
		strings.TrimSpace(c.TextColor) != "" ||
		c.Bold || c.Italic || c.Underline
}

func (c *CellStyleInput) buildRequests(tableStart int64, cell *docs.TableCell, tabID string) ([]*docs.Request, error) {
	reqs := make([]*docs.Request, 0, 2)

	cellStyle, fields, err := c.buildCellStyle()
	if err != nil {
		return nil, err
	}

	if len(fields) > 0 {
		reqs = append(reqs, &docs.Request{UpdateTableCellStyle: &docs.UpdateTableCellStyleRequest{
			TableCellStyle: cellStyle,
			Fields:         strings.Join(fields, ","),
			TableRange: &docs.TableRange{
				RowSpan:    c.RowSpan,
				ColumnSpan: c.ColSpan,
				TableCellLocation: &docs.TableCellLocation{
					RowIndex:    int64(c.Row - 1),
					ColumnIndex: int64(c.Col - 1),
					TableStartLocation: &docs.Location{
						Index: tableStart,
						TabId: tabID,
					},
					ForceSendFields: []string{"RowIndex", "ColumnIndex"},
				},
			},
		}})
	}

	textReq, ok, err := c.buildTextStyleRequest(cell, tabID)
	if err != nil {
		return nil, err
	}

	if ok {
		reqs = append(reqs, textReq)
	}

	if len(reqs) == 0 {
		return nil, invalid("no style flags provided")
	}

	return reqs, nil
}

func (c *CellStyleInput) buildCellStyle() (*docs.TableCellStyle, []string, error) {
	style := &docs.TableCellStyle{}
	fields := []string{}

	if bg := strings.TrimSpace(c.BackgroundColor); bg != "" {
		color, err := docsformat.Color(bg, "--background-color")
		if err != nil {
			return nil, nil, wrapErr(err)
		}
		style.BackgroundColor = color

		fields = append(fields, "backgroundColor")
	}

	// Docs resolves shared-border conflicts in this order. Match it so the field
	// mask and request payload make the final edge precedence explicit.
	borderSides := []struct {
		field string
		flag  string
		value string
		set   func(*docs.TableCellBorder)
	}{
		{field: "borderRight", flag: "border-right", value: c.BorderRight, set: func(v *docs.TableCellBorder) { style.BorderRight = v }},
		{field: "borderLeft", flag: "border-left", value: c.BorderLeft, set: func(v *docs.TableCellBorder) { style.BorderLeft = v }},
		{field: "borderBottom", flag: "border-bottom", value: c.BorderBottom, set: func(v *docs.TableCellBorder) { style.BorderBottom = v }},
		{field: "borderTop", flag: "border-top", value: c.BorderTop, set: func(v *docs.TableCellBorder) { style.BorderTop = v }},
	}
	for _, side := range borderSides {
		raw, flag := strings.TrimSpace(side.value), side.flag
		if raw == "" {
			raw, flag = strings.TrimSpace(c.BorderAll), "border-all"
		}

		if raw == "" {
			continue
		}

		border, err := parseDocsTableCellBorder(flag, raw)
		if err != nil {
			return nil, nil, err
		}

		side.set(border)
		fields = append(fields, side.field)
	}

	paddingSides := []struct {
		field string
		flag  string
		value string
		set   func(*docs.Dimension)
	}{
		{field: "paddingTop", flag: "padding-top", value: c.PaddingTop, set: func(v *docs.Dimension) { style.PaddingTop = v }},
		{field: "paddingBottom", flag: "padding-bottom", value: c.PaddingBottom, set: func(v *docs.Dimension) { style.PaddingBottom = v }},
		{field: "paddingLeft", flag: "padding-left", value: c.PaddingLeft, set: func(v *docs.Dimension) { style.PaddingLeft = v }},
		{field: "paddingRight", flag: "padding-right", value: c.PaddingRight, set: func(v *docs.Dimension) { style.PaddingRight = v }},
	}
	for _, side := range paddingSides {
		raw, flag := strings.TrimSpace(side.value), side.flag
		if raw == "" {
			raw, flag = strings.TrimSpace(c.PaddingAll), "padding-all"
		}

		if raw == "" {
			continue
		}

		dimension, _, err := parseDocsDimension(flag, raw, true)
		if err != nil {
			return nil, nil, err
		}

		side.set(dimension)
		fields = append(fields, side.field)
	}

	if align := strings.ToUpper(strings.TrimSpace(c.ContentAlign)); align != "" {
		switch align {
		case docsTableContentAlignTop, docsTableContentAlignMiddle, docsTableContentAlignBottom:
			style.ContentAlignment = align

			fields = append(fields, "contentAlignment")
		default:
			return nil, nil, invalid("--content-align must be top, middle, or bottom")
		}
	}

	return style, fields, nil
}

func parseDocsTableCellBorder(flag, raw string) (*docs.TableCellBorder, error) {
	parts := strings.Split(raw, ",")
	if len(parts) > 3 || strings.TrimSpace(parts[0]) == "" {
		return nil, tableStyleError("invalid --%s %q (expected WIDTH[,COLOR[,SOLID|DOT|DASH]])", flag, raw)
	}

	width, _, err := parseDocsDimension(flag, strings.TrimSpace(parts[0]), true)
	if err != nil {
		return nil, err
	}

	colorRaw := "#000000"
	if len(parts) >= 2 && strings.TrimSpace(parts[1]) != "" {
		colorRaw = strings.TrimSpace(parts[1])
	}

	color, err := docsformat.Color(colorRaw, "--"+flag)
	if err != nil {
		return nil, wrapErr(err)
	}

	dash := docsTableBorderDashSolid
	if len(parts) == 3 && strings.TrimSpace(parts[2]) != "" {
		dash = strings.ToUpper(strings.TrimSpace(parts[2]))
	}

	switch dash {
	case docsTableBorderDashSolid, docsTableBorderDashDot, docsTableBorderDashDash:
	default:
		return nil, tableStyleError("invalid --%s dash style %q (expected SOLID, DOT, or DASH)", flag, strings.TrimSpace(parts[2]))
	}

	return &docs.TableCellBorder{Width: width, Color: color, DashStyle: dash}, nil
}

func (c *CellStyleInput) buildTextStyleRequest(cell *docs.TableCell, tabID string) (*docs.Request, bool, error) {
	style := &docs.TextStyle{}
	fields := []string{}

	if color := strings.TrimSpace(c.TextColor); color != "" {
		optionalColor, err := docsformat.Color(color, "--text-color")
		if err != nil {
			return nil, false, wrapErr(err)
		}
		style.ForegroundColor = optionalColor

		fields = append(fields, "foregroundColor")
	}

	if c.Bold {
		style.Bold = true

		fields = append(fields, "bold")
	}

	if c.Italic {
		style.Italic = true

		fields = append(fields, "italic")
	}

	if c.Underline {
		style.Underline = true

		fields = append(fields, "underline")
	}

	if len(fields) == 0 {
		return nil, false, nil
	}

	cellText, startIdx, endIdx := getCellText(cell)
	if startIdx <= 0 || endIdx <= startIdx {
		return nil, false, errCellNoTextRange
	}

	if strings.HasSuffix(cellText, "\n") {
		endIdx--
	}

	if endIdx <= startIdx {
		return nil, false, errCellNoText
	}

	return &docs.Request{UpdateTextStyle: &docs.UpdateTextStyleRequest{
		Range:     &docs.Range{StartIndex: startIdx, EndIndex: endIdx, TabId: tabID},
		TextStyle: style,
		Fields:    strings.Join(fields, ","),
	}}, true, nil
}

func getCellText(cell *docs.TableCell) (text string, startIdx int64, endIdx int64) {
	var b strings.Builder

	for _, elem := range cell.Content {
		if elem.Paragraph != nil {
			for _, pe := range elem.Paragraph.Elements {
				if pe.TextRun != nil {
					b.WriteString(pe.TextRun.Content)

					if startIdx == 0 && pe.StartIndex > 0 {
						startIdx = pe.StartIndex
					}
					endIdx = pe.EndIndex
				}
			}
		}
	}

	return b.String(), startIdx, endIdx
}

func tableStyleError(f string, a ...any) error { return invalid(fmt.Sprintf(f, a...)) }
func (in CellStyleInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}

	if in.Row < 1 || in.Col < 1 || in.RowSpan < 0 || in.ColSpan < 0 {
		return invalid("invalid cell coordinates")
	}

	if !in.anyStyle() {
		return invalid("no style controls")
	}
	_, _, e := in.buildCellStyle()

	return e
}

type nativeTable struct {
	start int64
	table *docs.Table
}

func selectedNativeTable(tab *docs.DocumentTab, index int) (nativeTable, error) {
	var tables []nativeTable
	var walk func([]*docs.StructuralElement)
	walk = func(elements []*docs.StructuralElement) {
		for _, el := range elements {
			if el != nil && el.Table != nil {
				tables = append(tables, nativeTable{el.StartIndex, el.Table})
				for _, row := range el.Table.TableRows {
					if row != nil {
						for _, cell := range row.TableCells {
							if cell != nil {
								walk(cell.Content)
							}
						}
					}
				}
			}
		}
	}
	walk(tab.Body.Content)

	if index == 0 {
		index = 1
	}

	if index < 0 {
		index = len(tables) + index + 1
	}

	if index < 1 || index > len(tables) {
		return nativeTable{}, invalid("table index out of range")
	}

	return tables[index-1], nil
}

func (s *Service) CellStyle(ctx context.Context, a core.Access, in CellStyleInput) (*PlannedDocBatch, error) {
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

	if in.RowSpan == 0 {
		in.RowSpan = 1
	}

	if in.ColSpan == 0 {
		in.ColSpan = 1
	}

	if in.Row > len(table.table.TableRows) || in.RowSpan > int64(len(table.table.TableRows)-in.Row+1) {
		return nil, core.BeforeEffect(invalid("row span exceeds table"))
	}

	for row := in.Row - 1; row < in.Row-1+int(in.RowSpan); row++ {
		if table.table.TableRows[row] == nil || in.Col > len(table.table.TableRows[row].TableCells) || in.ColSpan > int64(len(table.table.TableRows[row].TableCells)-in.Col+1) {
			return nil, core.BeforeEffect(invalid("column span exceeds table"))
		}
	}

	cell := table.table.TableRows[in.Row-1].TableCells[in.Col-1]
	if cell == nil {
		return nil, core.BeforeEffect(invalid("cell missing"))
	}

	requests, e := in.buildRequests(table.start, cell, id)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), requests, doc.RevisionId, in.PlanOnly)
}
