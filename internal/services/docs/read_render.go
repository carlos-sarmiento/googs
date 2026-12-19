package docs

import (
	"fmt"
	"net/url"
	"strings"

	api "google.golang.org/api/docs/v1"
)

func renderedText(docID string, content []*api.StructuralElement, chips, numbered bool) string {
	var out strings.Builder
	n := 0
	var walk func([]*api.StructuralElement)
	walk = func(elements []*api.StructuralElement) {
		for _, el := range elements {
			if el == nil {
				continue
			}

			switch {
			case el.Paragraph != nil:
				n++
				if numbered {
					fmt.Fprintf(&out, "[%d] ", n)
				}

				for _, v := range el.Paragraph.Elements {
					if v == nil {
						continue
					}
					text := ""

					switch {
					case v.TextRun != nil:
						text = v.TextRun.Content
						if chips && v.TextRun.TextStyle != nil && v.TextRun.TextStyle.Link != nil {
							link := v.TextRun.TextStyle.Link

							uri := link.Url
							if uri == "" {
								base := "https://docs.google.com/document/d/" + url.PathEscape(docID) + "/edit"

								switch {
								case link.BookmarkId != "":
									uri = base + "#bookmark=" + url.QueryEscape(link.BookmarkId)
								case link.HeadingId != "":
									uri = base + "#heading=" + url.QueryEscape(link.HeadingId)
								case link.TabId != "":
									uri = base + "?tab=" + url.QueryEscape(link.TabId)
								}
							}

							if uri != "" {
								suffix := ""
								if strings.HasSuffix(text, "\n") {
									suffix = "\n"
									text = strings.TrimSuffix(text, "\n")
								}
								text = "[" + strings.ReplaceAll(text, "]", "\\]") + "](" + uri + ")" + suffix
							}
						}
					case chips && v.Person != nil && v.Person.PersonProperties != nil:
						p := v.Person.PersonProperties

						text = "@" + p.Name
						if p.Name == "" {
							text = "@" + p.Email
						} else if p.Email != "" {
							text += " <" + p.Email + ">"
						}
					case chips && v.DateElement != nil && v.DateElement.DateElementProperties != nil:
						p := v.DateElement.DateElementProperties

						text = p.DisplayText
						if text == "" {
							text = p.Timestamp
						}
					case chips && v.RichLink != nil && v.RichLink.RichLinkProperties != nil:
						p := v.RichLink.RichLinkProperties

						text = p.Title
						if text == "" {
							text = p.Uri
						} else if p.Uri != "" {
							text = "[" + strings.ReplaceAll(text, "]", "\\]") + "](" + p.Uri + ")"
						}
					}

					out.WriteString(text)
				}
			case el.Table != nil:
				if numbered {
					n++
					fmt.Fprintf(&out, "[%d] [table %dx%d] ", n, el.Table.Rows, el.Table.Columns)
				}

				for _, row := range el.Table.TableRows {
					if row == nil {
						continue
					}

					for i, cell := range row.TableCells {
						if cell == nil {
							continue
						}

						if i > 0 {
							out.WriteString("\t")
						}

						out.WriteString(strings.TrimSuffix(renderedText(docID, cell.Content, chips, false), "\n"))
					}

					out.WriteString("\n")
				}
			case el.TableOfContents != nil:
				walk(el.TableOfContents.Content)
			}
		}
	}
	walk(content)

	return out.String()
}
