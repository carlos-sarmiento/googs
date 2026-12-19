package docs

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	api "google.golang.org/api/docs/v1"
	gapi "google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type rawTab struct {
	TabProperties *api.TabProperties         `json:"tabProperties"`
	DocumentTab   map[string]json.RawMessage `json:"documentTab"`
	ChildTabs     []*rawTab                  `json:"childTabs"`
}

func (s *Service) RawJSON(ctx context.Context, a core.Access, in GetInput) (map[string]json.RawMessage, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	c, e := s.Accounts.Client(a.Account, api.DocumentsReadonlyScope)
	if e != nil {
		return nil, wrapErr(e)
	}

	base := s.Endpoint
	if base == "" {
		base = "https://docs.googleapis.com/v1/"
	}

	u, e := url.Parse(strings.TrimRight(base, "/") + "/documents/" + url.PathEscape(in.DocumentID))
	if e != nil {
		return nil, wrapErr(e)
	}

	q := url.Values{}
	if in.Tab != "" || in.AllTabs {
		q.Set("includeTabsContent", "true")
	}
	u.RawQuery = q.Encode()

	req, e := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if e != nil {
		return nil, wrapErr(e)
	}

	response, e := c.Do(req)
	if e != nil {
		return nil, wrapErr(e)
	}
	defer response.Body.Close()

	if e = gapi.CheckResponse(response); e != nil {
		return nil, wrapErr(e)
	}

	b, e := io.ReadAll(io.LimitReader(response.Body, (16<<20)+1))
	if e != nil {
		return nil, wrapErr(e)
	}

	if len(b) > 16<<20 {
		return nil, core.E("response_too_large", 413, "raw document exceeds 16 MiB")
	}

	var out map[string]json.RawMessage
	if e = registry.DecodeProviderJSON(b, &out); e != nil {
		return nil, core.E("provider_error", 502, "invalid raw document JSON")
	}

	if in.Tab != "" {
		var roots []*rawTab
		if e = json.Unmarshal(out["tabs"], &roots); e != nil {
			return nil, wrapErr(e)
		}
		var tabs []*rawTab
		var collect func([]*rawTab)
		collect = func(list []*rawTab) {
			for _, tab := range list {
				if tab == nil {
					continue
				}
				tabs = append(tabs, tab)
				collect(tab.ChildTabs)
			}
		}
		collect(roots)
		var found *rawTab

		for _, tab := range tabs {
			if tab.TabProperties != nil && tab.TabProperties.TabId == in.Tab {
				found = tab
				break
			}
		}

		if found == nil {
			for _, tab := range tabs {
				if tab.TabProperties != nil && tab.TabProperties.Title == in.Tab {
					if found != nil {
						return nil, invalid("ambiguous tab title; use its ID")
					}
					found = tab
				}
			}
		}

		if found == nil || found.DocumentTab == nil {
			return nil, core.E("not_found", 404, "document tab not found")
		}

		identity := map[string]json.RawMessage{}
		for _, key := range []string{"documentId", "title", "revisionId", "suggestionsViewMode"} {
			identity[key] = out[key]
		}

		for _, key := range []string{"tabs", "body", "documentStyle", "footers", "footnotes", "headers", "inlineObjects", "lists", "namedRanges", "namedStyles", "positionedObjects", "suggestedDocumentStyleChanges", "suggestedNamedStylesChanges"} {
			delete(out, key)
		}

		for k, v := range found.DocumentTab {
			out[k] = v
		}

		for k, v := range identity {
			if len(v) > 0 {
				out[k] = v
			} else {
				delete(out, k)
			}
		}
	}

	return out, nil
}
