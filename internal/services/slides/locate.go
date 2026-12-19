// Text location algorithms retained from the fork's pure source helpers.
package slides

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf16"

	"google.golang.org/api/slides/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

type LocateInput struct {
	GetInput
	Text       string `json:"text"`
	Page       string `json:"page,omitempty"`
	MatchCase  bool   `json:"match_case,omitempty"`
	All        bool   `json:"all,omitempty"`
	Occurrence int    `json:"occurrence,omitempty"`
}

func (in LocateInput) Validate() error {
	if e := required(in.PresentationID, in.Text); e != nil {
		return e
	}

	if in.Occurrence < 0 || in.All && in.Occurrence != 0 {
		return invalid("all and occurrence are mutually exclusive; occurrence must be positive")
	}

	return nil
}

type LocateResult struct {
	Matches []slidesTextLocation `json:"matches"`
}

func (s *Service) Locate(ctx context.Context, a core.Access, in LocateInput) (LocateResult, error) {
	out := LocateResult{Matches: []slidesTextLocation{}}

	p, e := s.Get(ctx, a, in.GetInput)
	if e != nil {
		return out, e
	}

	found := in.Page == ""
	for index, page := range p.Slides {
		if page == nil || in.Page != "" && page.ObjectId != in.Page {
			continue
		}
		found = true

		out.Matches = append(out.Matches, locateSlidesTextInElements(page.PageElements, in.Text, in.MatchCase, page.ObjectId, index+1)...)
	}

	if !found {
		return out, core.E("not_found", 404, "slide not found")
	}

	if !in.All {
		n := in.Occurrence
		if n == 0 {
			n = 1
		}

		if n > len(out.Matches) {
			out.Matches = []slidesTextLocation{}
		} else {
			out.Matches = out.Matches[n-1 : n]
		}
	}

	return out, nil
}

type slidesTextLocation struct {
	SlideObjectID string `json:"slideObjectId"`
	SlideNumber   int    `json:"slideNumber"`
	ObjectID      string `json:"objectId"`
	Kind          string `json:"kind"`
	RowIndex      *int64 `json:"rowIndex,omitempty"`
	ColumnIndex   *int64 `json:"columnIndex,omitempty"`
	StartIndex    int64  `json:"startIndex"`
	EndIndex      int64  `json:"endIndex"`
	Text          string `json:"text"`
}

func locateSlidesTextInElements(elements []*slides.PageElement, needle string, matchCase bool, slideID string, slideNumber int) []slidesTextLocation {
	locations := []slidesTextLocation{}

	for _, element := range elements {
		if element == nil {
			continue
		}

		if element.Shape != nil && element.Shape.Text != nil {
			for _, match := range locateSlidesText(element.Shape.Text, needle, matchCase) {
				locations = append(locations, slidesTextLocation{
					SlideObjectID: slideID,
					SlideNumber:   slideNumber,
					ObjectID:      element.ObjectId,
					Kind:          "shape",
					StartIndex:    match.StartIndex,
					EndIndex:      match.EndIndex,
					Text:          match.Text,
				})
			}
		}

		if element.Table != nil {
			for rowIndex, row := range element.Table.TableRows {
				if row == nil {
					continue
				}

				for columnIndex, cell := range row.TableCells {
					if cell == nil || cell.Text == nil {
						continue
					}
					cellRow := int64(rowIndex)
					cellColumn := int64(columnIndex)

					if cell.Location != nil {
						cellRow = cell.Location.RowIndex
						cellColumn = cell.Location.ColumnIndex
					}

					for _, match := range locateSlidesText(cell.Text, needle, matchCase) {
						locations = append(locations, slidesTextLocation{
							SlideObjectID: slideID,
							SlideNumber:   slideNumber,
							ObjectID:      element.ObjectId,
							Kind:          "tableCell",
							RowIndex:      int64Ptr(cellRow),
							ColumnIndex:   int64Ptr(cellColumn),
							StartIndex:    match.StartIndex,
							EndIndex:      match.EndIndex,
							Text:          match.Text,
						})
					}
				}
			}
		}

		if element.ElementGroup != nil {
			locations = append(locations, locateSlidesTextInElements(element.ElementGroup.Children, needle, matchCase, slideID, slideNumber)...)
		}
	}

	return locations
}

type slidesTextMatch struct {
	StartIndex int64
	EndIndex   int64
	Text       string
}

type slidesTextSegment struct {
	Text       string
	Boundaries map[int]int64
}

func locateSlidesText(content *slides.TextContent, needle string, matchCase bool) []slidesTextMatch {
	pattern := regexp.QuoteMeta(needle)
	if !matchCase {
		pattern = "(?i:" + pattern + ")"
	}
	re := regexp.MustCompile(pattern)
	matches := []slidesTextMatch{}

	for _, segment := range slidesTextSegments(content) {
		for _, indexes := range re.FindAllStringIndex(segment.Text, -1) {
			startIndex, startOK := segment.Boundaries[indexes[0]]

			endIndex, endOK := segment.Boundaries[indexes[1]]
			if !startOK || !endOK {
				continue
			}

			matches = append(matches, slidesTextMatch{
				StartIndex: startIndex,
				EndIndex:   endIndex,
				Text:       segment.Text[indexes[0]:indexes[1]],
			})
		}
	}

	return matches
}

func slidesTextSegments(content *slides.TextContent) []slidesTextSegment {
	segments := []slidesTextSegment{}
	if content == nil {
		return segments
	}

	var text strings.Builder
	boundaries := map[int]int64{}
	var lastEnd int64
	hasText := false
	flush := func() {
		if !hasText {
			return
		}

		segments = append(segments, slidesTextSegment{Text: text.String(), Boundaries: boundaries})
		text.Reset()
		boundaries = map[int]int64{}
		hasText = false
	}

	for _, element := range content.TextElements {
		if element == nil {
			continue
		}
		var runContent string

		switch {
		case element.TextRun != nil:
			runContent = element.TextRun.Content
		case element.AutoText != nil:
			runContent = element.AutoText.Content
		default:
			continue
		}

		if runContent == "" {
			continue
		}

		if hasText && element.StartIndex != lastEnd {
			flush()
		}

		byteOffset := text.Len()
		apiIndex := element.StartIndex
		boundaries[byteOffset] = apiIndex

		for _, r := range runContent {
			text.WriteRune(r)

			if r > 0xffff {
				apiIndex += int64(len(utf16.Encode([]rune{r})))
			} else {
				apiIndex++
			}
			boundaries[text.Len()] = apiIndex
		}

		lastEnd = element.EndIndex
		if lastEnd <= element.StartIndex {
			lastEnd = apiIndex
		}
		boundaries[text.Len()] = lastEnd
		hasText = true
	}

	flush()

	return segments
}
