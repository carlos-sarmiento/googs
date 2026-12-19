package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docssed"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type InspectInput struct {
	GetInput
	Style string `json:"style,omitempty"`
	Level int    `json:"level,omitempty"`
	Name  string `json:"name,omitempty"`
}

func (in InspectInput) Validate() error {
	if e := in.GetInput.Validate(); e != nil {
		return e
	}

	if in.Level < 0 || in.Level > 6 {
		return invalid("level must be 1 through 6")
	}

	return nil
}

type Inspection struct {
	DocumentID string `json:"document_id"`
	Items      []any  `json:"items"`
}

func (s *Service) Structure(ctx context.Context, a core.Access, in GetInput) (docssed.DocumentProjection, error) {
	doc, e := s.Raw(ctx, a, in)
	if e != nil {
		return docssed.DocumentProjection{}, e
	}

	return docssed.ProjectDocument(doc), nil
}

func (s *Service) inspect(ctx context.Context, a core.Access, in InspectInput, kind string) (Inspection, error) {
	out := Inspection{DocumentID: in.DocumentID, Items: []any{}}

	doc, e := s.Raw(ctx, a, in.GetInput)
	if e != nil {
		return out, e
	}

	tabs := flatten(doc.Tabs)
	if !in.AllTabs || len(tabs) == 0 {
		tab, p, e := selectTab(doc, in.Tab)
		if e != nil {
			return out, e
		}
		tabs = []*api.Tab{{DocumentTab: tab, TabProperties: p}}
	}

	for _, t := range tabs {
		if t.DocumentTab == nil {
			continue
		}
		id := info(t.TabProperties).ID

		switch kind {
		case "header.list":
			for key, value := range t.DocumentTab.Headers {
				out.Items = append(out.Items, map[string]any{"tab_id": id, "header_id": key, "header": value})
			}
		case "footer.list":
			for key, value := range t.DocumentTab.Footers {
				out.Items = append(out.Items, map[string]any{"tab_id": id, "footer_id": key, "footer": value})
			}
		case "named-range.list":
			for name, value := range t.DocumentTab.NamedRanges {
				if in.Name == "" || name == in.Name {
					out.Items = append(out.Items, map[string]any{"tab_id": id, "name": name, "ranges": value})
				}
			}
		case "suggestions.list":
			b, e := json.Marshal(t.DocumentTab)
			if e != nil {
				return out, wrapErr(e)
			}

			var raw any
			if e = json.Unmarshal(b, &raw); e != nil {
				return out, wrapErr(e)
			}

			collectSuggestions(raw, "", id, &out)
		default:
			// flatten already visits children; project only this tab once.
			projection := docssed.ProjectDocument(&api.Document{Tabs: []*api.Tab{{TabProperties: t.TabProperties, DocumentTab: t.DocumentTab}}})
			for _, segment := range projection.Tabs {
				switch kind {
				case "tables.list":
					for _, v := range segment.Tables {
						out.Items = append(out.Items, map[string]any{"tab_id": segment.TabID, "table": v})
					}
				case "images.list":
					for _, v := range segment.Images {
						out.Items = append(out.Items, map[string]any{"tab_id": segment.TabID, "image": v})
					}
				case "paragraphs.list", "headings.list":
					for _, v := range segment.Paragraphs {
						if kind == "headings.list" && !strings.HasPrefix(v.NamedStyle, "HEADING_") {
							continue
						}

						if in.Level > 0 && v.NamedStyle != "HEADING_"+strconv.Itoa(in.Level) {
							continue
						}

						if in.Style != "" && in.Style != v.NamedStyle {
							continue
						}
						out.Items = append(out.Items, map[string]any{"tab_id": segment.TabID, "paragraph": v})
					}
				}
			}
		}
	}

	return out, nil
}

func collectSuggestions(value any, path, tab string, out *Inspection) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			next := path + "/" + strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
			if strings.HasPrefix(key, "suggested") && child != nil {
				out.Items = append(out.Items, map[string]any{"tab_id": tab, "path": next, "suggestion": child})
			}

			collectSuggestions(child, next, tab, out)
		}
	case []any:
		for i, child := range v {
			collectSuggestions(child, fmt.Sprintf("%s/%d", path, i), tab, out)
		}
	}
}

func (s *Service) registerInspection(r *registry.Registry) error {
	for _, kind := range []string{"header.list", "footer.list", "named-range.list", "paragraphs.list", "headings.list", "tables.list", "images.list", "suggestions.list"} {
		kind := kind
		if e := registry.Add(r, s.descriptor("docs."+kind, "", "read", "Inspect "+kind+" in selected document tabs without losing native indices or metadata."), func(ctx context.Context, a core.Access, in InspectInput) (Inspection, error) {
			return s.inspect(ctx, a, in, kind)
		}); e != nil {
			return wrapErr(e)
		}
	}

	return wrapErr(registry.Add(r, s.descriptor("docs.structure", "", "read", "Read the native document projection with indexed paragraphs, tables, images and tab relationships."), s.Structure))
}
