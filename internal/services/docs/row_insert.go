package docs

import (
	"context"
	"sort"
	"strconv"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docstable"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type RowInsertInput struct {
	registry.MutationInput
	DocumentID string   `json:"document_id"`
	Table      string   `json:"table,omitempty"`
	At         string   `json:"at,omitempty"`
	Values     []string `json:"values,omitempty"`
	Tab        string   `json:"tab,omitempty"`
}

func (in RowInsertInput) position() (int, bool, error) {
	value := strings.TrimSpace(in.At)
	if value == "" || strings.EqualFold(value, "end") {
		return 0, true, nil
	}

	n, e := strconv.Atoi(value)
	if e != nil || n == 0 {
		return 0, false, invalid("at must be a nonzero row index or end")
	}

	return n, false, nil
}

func (in RowInsertInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	_, _, e := in.position()

	return e
}

func allNativeTables(tab *api.DocumentTab) []nativeTable {
	var out []nativeTable
	var walk func([]*api.StructuralElement)

	walk = func(content []*api.StructuralElement) {
		for _, el := range content {
			if el == nil || el.Table == nil {
				continue
			}

			out = append(out, nativeTable{el.StartIndex, el.Table})
			for _, row := range el.Table.TableRows {
				if row == nil {
					continue
				}

				for _, cell := range row.TableCells {
					if cell != nil {
						walk(cell.Content)
					}
				}
			}
		}
	}
	if tab != nil && tab.Body != nil {
		walk(tab.Body.Content)
	}

	return out
}

func rowFirstCellText(table *api.Table) string {
	if table == nil || len(table.TableRows) == 0 || table.TableRows[0] == nil || len(table.TableRows[0].TableCells) == 0 || table.TableRows[0].TableCells[0] == nil {
		return ""
	}
	var b strings.Builder

	for _, el := range table.TableRows[0].TableCells[0].Content {
		if el != nil && el.Paragraph != nil {
			for _, run := range el.Paragraph.Elements {
				if run != nil && run.TextRun != nil {
					b.WriteString(run.TextRun.Content)
				}
			}
		}
	}

	return strings.TrimSuffix(b.String(), "\n")
}

func selectRowTables(tab *api.DocumentTab, raw string) ([]nativeTable, error) {
	tables := allNativeTables(tab)
	if len(tables) == 0 {
		return nil, invalid("document has no tables")
	}

	if raw == "" {
		raw = "1"
	}

	if !strings.HasPrefix(raw, "text:") {
		syntax := strings.TrimSpace(raw)
		if syntax == "*" {
			sort.Slice(tables, func(i, j int) bool { return tables[i].start > tables[j].start })
			return tables, nil
		}

		if n, e := strconv.Atoi(syntax); e == nil {
			if n < 0 {
				n = len(tables) + n + 1
			}

			if n < 1 || n > len(tables) {
				return nil, invalid("table index out of range")
			}

			return tables[n-1 : n], nil
		}

		numeric := syntax
		if strings.HasPrefix(numeric, "+") || strings.HasPrefix(numeric, "-") {
			numeric = numeric[1:]
		}

		allDigits := numeric != ""
		for _, r := range numeric {
			if r < '0' || r > '9' {
				allDigits = false
			}
		}

		if allDigits {
			return nil, invalid("invalid table index")
		}
	} else {
		raw = strings.TrimPrefix(raw, "text:")
	}
	var matched []nativeTable

	for _, table := range tables {
		if rowFirstCellText(table.table) == raw {
			matched = append(matched, table)
		}
	}

	if len(matched) != 1 {
		return nil, invalid("table text absent or ambiguous; use numeric index")
	}

	return matched, nil
}

func (s *Service) InsertTableRow(ctx context.Context, a core.Access, in RowInsertInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	doc, tab, id, e := s.insertDocument(ctx, a, in.DocumentID, in.Tab, true)
	if e != nil {
		return nil, e
	}

	selected, e := selectRowTables(tab, in.Table)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.Values != nil && len(selected) != 1 {
		return nil, core.BeforeEffect(invalid("values requires exactly one selected table"))
	}
	at, appendAtEnd, _ := in.position()
	reqs := []*api.Request{}
	resolved := 0

	for _, target := range selected {
		q, row, dimErr := docstable.BuildDimensionRequest(docstable.Target{Table: target.table, StartIndex: target.start}, docstable.Row, docstable.Insert, at, appendAtEnd, id)
		if dimErr != nil {
			return nil, core.BeforeEffect(invalid(dimErr.Error()))
		}

		if in.Values != nil && (docstable.RowBoundaryCrossesMerge(target.table, row) || len(in.Values) != docstable.ColumnCount(target.table)) {
			return nil, core.BeforeEffect(invalid("values must match columns and insertion boundary must not cross merged cells"))
		}

		reqs = append(reqs, q)
		resolved = row
	}
	// Validate the complete multi-table batch before any effect; reverse starts
	// ensure structural insertions do not shift a later request's target.
	out, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: reqs, RequiredRevisionID: doc.RevisionId})
	if e != nil || in.Values == nil {
		return out, e
	}

	revision := richRevision(out)
	if revision == "" {
		return out, core.E("partial_effect", 502, "row inserted but revision omitted; reconcile before populating")
	}

	fresh, tab, _, e := s.insertDocument(ctx, a, in.DocumentID, id, true)
	if e != nil || fresh.RevisionId != revision {
		return out, core.E("partial_effect", 409, "row inserted but document revision changed or could not be read; do not repeat")
	}
	var target *api.Table

	for _, candidate := range allNativeTables(tab) {
		if candidate.start == selected[0].start {
			target = candidate.table
			break
		}
	}

	if target == nil || len(target.TableRows) != len(selected[0].table.TableRows)+1 || resolved < 1 || resolved > len(target.TableRows) {
		return out, core.E("partial_effect", 502, "inserted row could not be identified exactly")
	}

	row := target.TableRows[resolved-1]
	if row == nil || len(row.TableCells) != len(in.Values) {
		return out, core.E("partial_effect", 502, "inserted row dimensions differ")
	}
	reqs = nil

	for col := len(in.Values) - 1; col >= 0; col-- {
		if in.Values[col] == "" {
			continue
		}

		cell := row.TableCells[col]
		if cell == nil || len(cell.Content) == 0 || cell.Content[0] == nil {
			return out, core.E("partial_effect", 502, "inserted cell location unavailable")
		}
		reqs = append(reqs, &api.Request{InsertText: &api.InsertTextRequest{Text: in.Values[col], Location: &api.Location{Index: cell.Content[0].StartIndex, TabId: id}}})
	}

	if len(reqs) == 0 {
		return out, nil
	}

	filled, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: reqs, RequiredRevisionID: revision})
	if e != nil {
		return out, core.E("partial_effect", 502, "row inserted but population failed or is uncertain; do not repeat")
	}

	return filled, nil
}
