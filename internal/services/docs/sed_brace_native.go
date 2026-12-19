package docs

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/docssed"
)

func sedPrepareBrace(action docssed.MatchAction, l loaded) (docssed.MatchAction, []*api.Request, []string, error) {
	b := action.Replacement.Brace
	if b == nil {
		return action, nil, nil, nil
	}
	braceCopy := *b
	action.Replacement.Brace = &braceCopy
	b = &braceCopy
	var extra []*api.Request
	var warnings []string

	if b.HasTOC {
		var content strings.Builder
		type heading struct {
			start, end int64
			id         string
		}
		var headings []heading

		for _, el := range l.tab.Body.Content {
			if el == nil || el.Paragraph == nil || el.Paragraph.ParagraphStyle == nil {
				continue
			}
			p := el.Paragraph

			style := p.ParagraphStyle
			if !strings.HasPrefix(style.NamedStyleType, "HEADING_") || style.HeadingId == "" {
				continue
			}

			level, _ := strconv.Atoi(strings.TrimPrefix(style.NamedStyleType, "HEADING_"))
			if b.TOC > 0 && level > b.TOC {
				continue
			}
			text := ""

			for _, v := range p.Elements {
				if v != nil && v.TextRun != nil {
					text += v.TextRun.Content
				}
			}
			text = strings.TrimSpace(text)
			start := action.StartIndex + int64(len(utf16.Encode([]rune(content.String()))))
			content.WriteString(text)
			end := action.StartIndex + int64(len(utf16.Encode([]rune(content.String()))))
			content.WriteByte('\n')

			if end > start {
				headings = append(headings, heading{start, end, style.HeadingId})
			}
		}
		action.Replacement.Text = content.String()
		action.Replacement.BraceSpans = nil
		b.HasTOC = false

		for _, h := range headings {
			link := &api.Link{HeadingId: h.id}
			if l.id != "" {
				link = &api.Link{Heading: &api.HeadingLink{Id: h.id, TabId: l.id}}
			}
			extra = append(extra, &api.Request{UpdateTextStyle: &api.UpdateTextStyleRequest{Range: &api.Range{StartIndex: h.start, EndIndex: h.end, TabId: l.id}, TextStyle: &api.TextStyle{Link: link}, Fields: "link"}})
		}

		warnings = append(warnings, "Table of contents is a snapshot of heading links; rerun after headings change.")
	}

	if strings.HasPrefix(b.URL, "chip://") {
		chip := parseChipURI(b.URL)
		if chip == nil || chip.Value == "" {
			return action, nil, nil, invalid("invalid chip URI")
		}
		loc := &api.Location{Index: action.StartIndex, TabId: l.id}
		var q *api.Request

		switch chip.Type {
		case ChipTypePerson:
			q = &api.Request{InsertPerson: &api.InsertPersonRequest{Location: loc, PersonProperties: &api.PersonProperties{Email: chip.Value}}}
		case ChipTypeDate:
			y, m, d, ok := parseDate(chip.Value)
			if !ok {
				return action, nil, nil, invalid("invalid date chip")
			}
			q = &api.Request{InsertDate: &api.InsertDateRequest{Location: loc, DateElementProperties: &api.DateElementProperties{Timestamp: time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC).Format(time.RFC3339), DateFormat: "DATE_FORMAT_ISO8601"}}}
		case ChipTypeFile:
			q = &api.Request{InsertRichLink: &api.InsertRichLinkRequest{Location: loc, RichLinkProperties: &api.RichLinkProperties{Uri: "https://drive.google.com/file/d/" + url.PathEscape(chip.Value) + "/view"}}}
		case ChipTypeBookmark:
			b.URL = "#" + chip.Value
		case ChipTypePlace:
			b.URL = "https://maps.google.com/?q=" + url.QueryEscape(chip.Value)
			action.Replacement.Text = chip.Value

			warnings = append(warnings, "Place chips use a Google Maps link because Docs has no native place insertion request.")
		case ChipTypeDropdown:
			b.URL = ""
			action.Replacement.Text = strings.Join(chip.Options, " / ")

			warnings = append(warnings, "Dropdown options are inserted as text because Docs has no native dropdown insertion request.")
		case ChipTypeChart:
			parts := strings.SplitN(chip.Value, "/", 2)

			b.URL = "https://docs.google.com/spreadsheets/d/" + url.PathEscape(parts[0]) + "/edit"
			if len(parts) > 1 {
				b.URL += "#chart=" + url.QueryEscape(parts[1])
			}

			warnings = append(warnings, "Chart chips use a Sheets link because the Docs API does not insert embedded chart chips.")
		}

		if q != nil {
			action.Replacement.Text = ""
			action.Replacement.Formats = nil
			action.Replacement.BraceSpans = nil
			action.Replacement.Brace = nil

			extra = append(extra, q)
		}
	}

	if b.Check != nil && *b.Check {
		warnings = append(warnings, "Google Docs creates an unchecked checklist; its API cannot set checked state.")
	}

	if b.Opacity != 0 || b.Kerning != 0 || b.Effect != "" {
		warnings = append(warnings, fmt.Sprintf("Docs has no text opacity, kerning, or effect controls; requested opacity=%d kerning=%g effect=%q were not applied.", b.Opacity, b.Kerning, b.Effect))
	}

	return action, extra, warnings, nil
}
