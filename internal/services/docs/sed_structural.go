package docs

import (
	"sort"
	"strconv"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsformat"
	"github.com/carlos-sarmiento/googs/internal/docssed"
	"github.com/carlos-sarmiento/googs/internal/docstable"
)

func sedFormat(formats []string, start, end int64, tab string) ([]*api.Request, error) {
	o := docsformat.Options{}

	for _, f := range formats {
		switch f {
		case "bold":
			o.Bold = true
		case "italic":
			o.Italic = true
		case "underline":
			o.Underline = true
		case "strike", "strikethrough":
			o.Strikethrough = true
		case "code", "codeblock":
			o.Code = true
		case "bullet":
			o.Bullets = true
		case "numbered":
			o.Ordered = true
		case "blockquote":
			v := 36.
			o.IndentStart = &v
		case "hrule":
			return []*api.Request{hrule(start, tab)}, nil
		default:
			switch {
			case strings.HasPrefix(f, "heading"):
				n, e := strconv.Atoi(strings.TrimPrefix(f, "heading"))
				if e != nil {
					return nil, wrapErr(e)
				}
				o.HeadingLevel = &n
			case strings.HasPrefix(f, "link:"):
				o.Link = strings.TrimPrefix(f, "link:")
			default:
				return nil, invalid("unsupported replacement format " + f)
			}
		}
	}

	if !o.Any() || end <= start {
		return nil, nil
	}

	return wrapResult(docsformat.BuildRequests(o, start, end, tab))
}

func sedTextPlan(plan docssed.TextPlan, tab string) ([]*api.Request, error) {
	if len(plan.Images) > 0 || len(plan.Footnotes) > 0 {
		return nil, invalid("image and footnote replacement require composite execution")
	}

	sort.Slice(plan.TextEdits, func(i, j int) bool { return plan.TextEdits[i].StartIndex > plan.TextEdits[j].StartIndex })
	var out []*api.Request

	for _, edit := range plan.TextEdits {
		if edit.EndIndex > edit.StartIndex {
			out = append(out, docsedit.BuildDeleteRequest(docsedit.Range{Start: edit.StartIndex, End: edit.EndIndex}, tab))
		}

		if edit.InsertText != "" {
			out = append(out, docsedit.BuildInsertRequest(edit.InsertText, edit.StartIndex, tab))
		}

		if edit.HorizontalRule {
			out = append(out, hrule(edit.StartIndex, tab))
		}
	}

	for _, f := range plan.Formatting {
		if f.Brace != nil || len(f.BraceSpans) > 0 {
			return nil, invalid("brace replacement requires composite formatting")
		}

		r, e := sedFormat(f.Formats, f.StartIndex, f.EndIndex, tab)
		if e != nil {
			return nil, e
		}

		out = append(out, r...)
	}

	return out, nil
}

func sedCellReference(exp docssed.Expression) *docssed.CellReference {
	if exp.Cell != nil {
		return exp.Cell
	}

	t := exp.Table
	if t == nil || !(t.Row != 0 || t.Col != 0 || t.IsAllCells || t.RowWild || t.ColWild || t.RowOp != "" || t.ColOp != "") {
		return nil
	}
	r := &docssed.CellReference{TableIndex: t.TableIndex, Row: t.Row, Column: t.Col, EndRow: t.EndRow, EndColumn: t.EndCol}

	parse := func(v string) (string, int) {
		v = strings.TrimSpace(v)
		if v == "$+" {
			return "append", 0
		}

		if strings.HasPrefix(v, "+") {
			n, e := strconv.Atoi(v[1:])
			if e == nil {
				return "insert", n
			}
		}

		n, e := strconv.Atoi(v)
		if e == nil {
			return "delete", n
		}

		return "invalid", 0
	}
	if t.RowOp != "" {
		r.RowOperation, r.OperationTarget = parse(t.RowOp)
	}

	if t.ColOp != "" {
		r.ColumnOperation, r.OperationTarget = parse(t.ColOp)
	}

	return r
}

func sedStructuralCell(l loaded, exp docssed.Expression, ref *docssed.CellReference) ([]*api.Request, int, bool, error) {
	t, e := selectedNativeTable(l.tab, ref.TableIndex)
	if e != nil {
		return nil, 0, true, e
	}
	target := docstable.Target{Table: t.table, StartIndex: t.start}

	if ref.RowOperation != "" || ref.ColumnOperation != "" {
		dim, op := docstable.Row, ref.RowOperation
		if op == "" {
			dim, op = docstable.Column, ref.ColumnOperation
		}

		appendEnd := op == "append"
		if appendEnd {
			op = "insert"
		}
		r, _, e := docstable.BuildDimensionRequest(target, dim, docstable.Action(op), ref.OperationTarget, appendEnd, l.id)

		return []*api.Request{r}, 1, true, wrapErr(e)
	}

	repl := strings.ToLower(strings.TrimSpace(exp.Replacement))
	if repl == "merge" || repl == "unmerge" || repl == "split" {
		er, ec := ref.EndRow, ref.EndColumn
		if repl != "merge" {
			er, ec = ref.Row, ref.Column
		}
		r, e := docstable.BuildMergeRequest(target, docstable.Action(repl), ref.Row, ref.Column, er, ec, l.id)

		return []*api.Request{r}, 1, true, wrapErr(e)
	}

	if ref.Row < 0 || ref.Column < 0 || ref.Row > len(t.table.TableRows) {
		return nil, 0, true, invalid("cell coordinate outside table")
	}

	projected := docssed.ProjectDocument(&api.Document{Body: &api.Body{Content: []*api.StructuralElement{{StartIndex: t.start, Table: t.table}}}})
	if projected.Legacy == nil || len(projected.Legacy.Tables) == 0 {
		return nil, 0, true, invalid("table projection unavailable")
	}
	cells := projected.Legacy.Tables[0].Rows
	var requests []*api.Request
	count := 0

	for row := len(cells) - 1; row >= 0; row-- {
		if ref.Row != 0 && row != ref.Row-1 {
			continue
		}

		if ref.Column > len(cells[row].Cells) {
			return nil, 0, true, invalid("column outside table")
		}

		for col := len(cells[row].Cells) - 1; col >= 0; col-- {
			if ref.Column != 0 && col != ref.Column-1 {
				continue
			}
			cell := cells[row].Cells[col]

			plan, e := docssed.PlanCellReplacement(docssed.CellInput{Text: cell.Text, TextStartIndex: cell.TextStartIndex, TextEndIndex: cell.TextEndIndex}, exp)
			if e != nil {
				return nil, 0, true, wrapErr(e)
			}

			r, e := sedTextPlan(plan, l.id)
			if e != nil {
				return nil, 0, true, e
			}

			requests = append(requests, r...)
			count += plan.MatchCount
		}
	}

	return requests, count, true, nil
}

func sedStructural(l loaded, exp docssed.Expression) ([]*api.Request, int, bool, error) {
	ref := sedCellReference(exp)
	if ref != nil {
		return sedStructuralCell(l, exp, ref)
	}

	if exp.Table != nil && !exp.Table.IsCreate {
		if strings.TrimSpace(exp.Replacement) != "" {
			return nil, 0, true, invalid("table replacement must be empty for deletion")
		}
		var tables []docssed.DocumentTable

		for _, b := range l.segment.Blocks {
			if b.Kind == docssed.DocumentBlockTable {
				tables = append(tables, l.segment.Tables[b.ItemIndex])
			}
		}

		if len(tables) == 0 {
			return nil, 0, true, invalid("document has no tables")
		}

		idx := exp.Table.TableIndex
		if idx < 0 {
			idx = len(tables) + idx + 1
		}

		if exp.Table.TableIndex != 0 {
			if idx < 1 || idx > len(tables) {
				return nil, 0, true, invalid("table outside document")
			}
			tables = tables[idx-1 : idx]
		}

		var out []*api.Request
		for i := len(tables) - 1; i >= 0; i-- {
			out = append(out, docsedit.BuildDeleteRequest(docsedit.Range{Start: tables[i].StartIndex, End: tables[i].EndIndex}, l.id))
		}

		return out, len(tables), true, nil
	}

	if exp.Command == docssed.CommandTransliterate {
		source, dest := []rune(exp.Pattern), []rune(exp.Replacement)
		if len(source) != len(dest) {
			return nil, 0, true, invalid("transliteration alphabets must have equal length")
		}
		var out []*api.Request

		for i, r := range source {
			q := &api.ReplaceAllTextRequest{ContainsText: &api.SubstringMatchCriteria{Text: string(r), MatchCase: true}, ReplaceText: string(dest[i])}
			if l.id != "" {
				q.TabsCriteria = &api.TabsCriteria{TabIds: []string{l.id}}
			}

			out = append(out, &api.Request{ReplaceAllText: q})
		}

		return out, len(out), true, nil
	}

	if exp.Address == nil && (exp.Command == docssed.CommandDelete || exp.Command == docssed.CommandAppend || exp.Command == docssed.CommandInsert) {
		p, e := docssed.NewParagraphPlanner(exp)
		if e != nil {
			return nil, 0, true, wrapErr(e)
		}

		var m []docssed.AddressMutation
		if exp.Command == docssed.CommandDelete {
			m = p.PlanDelete(l.segment)
		} else {
			m = p.PlanInsert(l.segment, exp.Replacement, exp.Command == docssed.CommandInsert)
		}

		sort.Slice(m, func(i, j int) bool { return m[i].StartIndex > m[j].StartIndex })
		var out []*api.Request

		for _, x := range m {
			if x.EndIndex >= l.segment.BodyEndIndex {
				x.EndIndex = l.segment.BodyEndIndex - 1
			}

			if x.EndIndex > x.StartIndex {
				out = append(out, docsedit.BuildDeleteRequest(docsedit.Range{Start: x.StartIndex, End: x.EndIndex}, l.id))
			}

			if x.InsertText != "" {
				index := x.StartIndex
				if index >= l.segment.BodyEndIndex {
					index = l.segment.BodyEndIndex - 1
				}
				out = append(out, docsedit.BuildInsertRequest(x.InsertText, index, l.id))
			}
		}

		return out, len(m), true, nil
	}

	return nil, 0, false, nil
}

func sedAddressedSegment(segment docssed.DocumentSegment, address *docssed.Address) (docssed.DocumentSegment, error) {
	var elements []docssed.AddressElement

	for _, b := range segment.Blocks {
		if b.Kind == docssed.DocumentBlockSectionBreak {
			continue
		}

		kind := docssed.AddressElementKind(b.Kind)
		if b.Kind == docssed.DocumentBlockTableOfContents {
			kind = docssed.AddressTOC
		}
		elements = append(elements, docssed.AddressElement{Number: len(elements) + 1, Kind: kind, StartIndex: b.StartIndex, EndIndex: b.EndIndex})
	}

	targets, e := docssed.ResolveAddress(address, elements)
	if e != nil {
		return segment, wrapErr(e)
	}
	out := segment

	out.TextRuns = nil
	for _, run := range segment.TextRuns {
		for _, target := range targets {
			if run.StartIndex >= target.StartIndex && run.EndIndex <= target.EndIndex {
				out.TextRuns = append(out.TextRuns, run)
				break
			}
		}
	}

	return out, nil
}

func sedMatchActions(l loaded, exp docssed.Expression) ([]docssed.MatchAction, error) {
	if exp.Address == nil && (exp.Pattern == "^" || exp.Pattern == "$" || exp.Pattern == "^$") {
		empty := len(l.segment.Tables) == 0
		for _, run := range l.segment.TextRuns {
			if strings.TrimSpace(run.Text) != "" {
				empty = false
			}
		}

		end := l.segment.BodyEndIndex - 1
		if end < 1 {
			end = 1
		}

		if exp.Pattern == "^$" && !empty {
			if exp.Replacement == "" && end > 1 {
				return []docssed.MatchAction{{StartIndex: 1, EndIndex: end}}, nil
			}

			return nil, nil
		}

		index := int64(1)
		if exp.Pattern == "$" {
			index = end
		}
		exp.Pattern = "^"

		return wrapResult(docssed.PlanMatches(docssed.DocumentSegment{TextRuns: []docssed.DocumentTextRun{{Text: "\n", StartIndex: index, EndIndex: index + 1}}}, exp))
	}
	segment := l.segment

	var e error
	if exp.Address != nil {
		segment, e = sedAddressedSegment(segment, exp.Address)
		if e != nil {
			return nil, e
		}
	}

	return wrapResult(docssed.PlanMatches(segment, exp))
}

// Adjacent styled runs share one textual address space. Join runs within a
// paragraph so changing a font does not make a literal/regex match disappear.
func sedCoalesceRuns(runs []docssed.DocumentTextRun) []docssed.DocumentTextRun {
	var out []docssed.DocumentTextRun
	for _, run := range runs {
		if len(out) > 0 {
			last := &out[len(out)-1]
			if last.EndIndex == run.StartIndex && !strings.HasSuffix(last.Text, "\n") {
				last.Text += run.Text
				last.EndIndex = run.EndIndex

				continue
			}
		}
		out = append(out, run)
	}

	return out
}
