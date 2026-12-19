package docs

import (
	"strconv"
	"strings"
	"unicode"

	api "google.golang.org/api/docs/v1"
)

func formatInternalLink(body *api.Body, tabID, target string) *api.Link {
	counts := map[string]int{}
	found := ""
	var visit func([]*api.StructuralElement)

	visit = func(content []*api.StructuralElement) {
		for _, el := range content {
			if el == nil {
				continue
			}

			if p := el.Paragraph; p != nil && p.ParagraphStyle != nil && strings.HasPrefix(p.ParagraphStyle.NamedStyleType, "HEADING_") && p.ParagraphStyle.HeadingId != "" {
				var text strings.Builder

				for _, e := range p.Elements {
					if e != nil && e.TextRun != nil {
						text.WriteString(e.TextRun.Content)
					}
				}
				var slug strings.Builder
				lastHyphen := false

				for _, r := range strings.ToLower(strings.TrimSpace(text.String())) {
					switch {
					case unicode.IsLetter(r) || unicode.IsNumber(r):
						slug.WriteRune(r)
						lastHyphen = false
					case unicode.IsSpace(r) || r == '-':
						if slug.Len() > 0 && !lastHyphen {
							slug.WriteByte('-')
							lastHyphen = true
						}
					}
				}
				key := strings.Trim(slug.String(), "-")
				n := counts[key]

				counts[key]++
				if n > 0 {
					key += "-" + strconv.Itoa(n)
				}

				if key == target {
					found = p.ParagraphStyle.HeadingId
				}
			}

			if el.Table != nil {
				for _, row := range el.Table.TableRows {
					if row != nil {
						for _, cell := range row.TableCells {
							if cell != nil {
								visit(cell.Content)
							}
						}
					}
				}
			}
		}
	}
	if body != nil {
		visit(body.Content)
	}

	if found == "" && strings.HasPrefix(target, "h.") {
		found = target
	}

	if found != "" {
		if tabID != "" {
			return &api.Link{Heading: &api.HeadingLink{Id: found, TabId: tabID}}
		}

		return &api.Link{HeadingId: found}
	}

	return &api.Link{BookmarkId: target}
}
