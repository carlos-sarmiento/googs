package docs

import (
	"unicode/utf16"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docssed"
)

func sedActionRequests(action docssed.MatchAction, tab string) ([]*api.Request, error) {
	r := action.Replacement
	if r.Image != nil {
		return nil, invalid("image replacement requires composite execution")
	}

	var out []*api.Request
	if action.EndIndex > action.StartIndex {
		out = append(out, docsedit.BuildDeleteRequest(docsedit.Range{Start: action.StartIndex, End: action.EndIndex}, tab))
	}

	if r.Text != "" {
		out = append(out, docsedit.BuildInsertRequest(r.Text, action.StartIndex, tab))
	}
	end := action.StartIndex + int64(len(utf16.Encode([]rune(r.Text))))

	basic, e := sedFormat(r.Formats, action.StartIndex, end, tab)
	if e != nil {
		return nil, e
	}

	out = append(out, basic...)

	if end > action.StartIndex {
		if r.Brace != nil {
			out = append(out, buildBraceTextStyleRequests(r.Brace, action.StartIndex, end)...)
			out = append(out, buildBraceParagraphStyleRequests(r.Brace, action.StartIndex, end)...)
			cols, bullets, anchors, chips := buildStructuralRequests(r.Brace, action.StartIndex, end, action.StartIndex, end)
			out = append(out, cols...)
			out = append(out, bullets...)
			out = append(out, anchors...)
			out = append(out, chips...)
		}

		for _, span := range r.BraceSpans {
			if span == nil || span.IsGlobal || span.Expr == nil {
				continue
			}

			if span.Start < 0 || span.End < span.Start || span.End > len(r.Text) {
				return nil, invalid("brace span outside replacement")
			}
			start := action.StartIndex + int64(len(utf16.Encode([]rune(r.Text[:span.Start]))))
			stop := action.StartIndex + int64(len(utf16.Encode([]rune(r.Text[:span.End]))))
			out = append(out, buildBraceTextStyleRequests(span.Expr, start, stop)...)
		}
	}

	if r.Brace != nil {
		out = append(out, buildBraceBreakRequests(r.Brace, end)...)
	}

	for _, q := range out {
		if q.UpdateTextStyle != nil {
			q.UpdateTextStyle.Range.TabId = tab
		}

		if q.UpdateParagraphStyle != nil {
			q.UpdateParagraphStyle.Range.TabId = tab
		}

		if q.CreateParagraphBullets != nil {
			q.CreateParagraphBullets.Range.TabId = tab
		}

		if q.DeleteParagraphBullets != nil {
			q.DeleteParagraphBullets.Range.TabId = tab
		}

		if q.UpdateSectionStyle != nil {
			q.UpdateSectionStyle.Range.TabId = tab
		}

		if q.CreateNamedRange != nil {
			q.CreateNamedRange.Range.TabId = tab
		}

		if q.InsertText != nil {
			q.InsertText.Location.TabId = tab
		}

		if q.InsertPageBreak != nil {
			q.InsertPageBreak.Location.TabId = tab
		}

		if q.InsertSectionBreak != nil {
			q.InsertSectionBreak.Location.TabId = tab
		}
	}

	return out, nil
}
