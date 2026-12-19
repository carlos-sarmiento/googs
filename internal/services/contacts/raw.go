package contacts

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	gapi "google.golang.org/api/googleapi"
	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

const rawMask = "names,emailAddresses,phoneNumbers,organizations,urls,addresses,biographies,birthdays,photos,metadata,relations,userDefined,memberships,events,imClients,interests,locales,nicknames,occupations,skills"

func (s *Service) Raw(ctx context.Context, a core.Access, in GetInput) (map[string]json.RawMessage, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}

	id := in.ResourceName
	if id == "" {
		id = in.Identifier
	}

	if strings.Contains(id, "@") {
		c, err := s.client(ctx, a.Account, people.ContactsReadonlyScope)
		if err != nil {
			return nil, err
		}
		matches := map[string]bool{}
		token := ""

		seen := map[string]bool{}
		for {
			if seen[token] {
				return nil, core.E("provider_error", 502, "Google repeated a page token")
			}
			seen[token] = true

			page, err := c.People.Connections.List("people/me").PersonFields("emailAddresses").PageSize(1000).PageToken(token).Context(ctx).Do()
			if err != nil {
				return nil, wrapErr(err)
			}

			for _, p := range page.Connections {
				if p == nil {
					continue
				}

				for _, email := range p.EmailAddresses {
					if email != nil && strings.EqualFold(email.Value, id) && p.ResourceName != "" {
						matches[p.ResourceName] = true
					}
				}
			}

			token = page.NextPageToken
			if token == "" {
				break
			}
		}

		if len(matches) == 0 {
			return nil, core.E("not_found", 404, "no exact contact email match")
		}

		if len(matches) != 1 {
			return nil, core.E("conflict", 409, "email matches multiple contacts; use an exact resource name")
		}

		for name := range matches {
			id = name
		}
	}

	if !strings.HasPrefix(id, "people/") {
		id = "people/" + id
	}

	if err := resource(id); err != nil {
		return nil, err
	}

	client, err := s.Accounts.Client(a.Account, people.ContactsReadonlyScope)
	if err != nil {
		return nil, wrapErr(err)
	}

	base := s.Endpoint
	if base == "" {
		base = "https://people.googleapis.com/"
	}

	fields := in.PersonFields
	if fields == "" {
		fields = rawMask
	}
	endpoint := strings.TrimRight(base, "/") + "/v1/people/" + url.PathEscape(strings.TrimPrefix(id, "people/")) + "?" + url.Values{"personFields": {fields}}.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, wrapErr(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, wrapErr(err)
	}
	defer resp.Body.Close()

	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, (32<<20)+1), resp.Body}
	if err = gapi.CheckResponse(resp); err != nil {
		return nil, wrapErr(err)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, wrapErr(err)
	}

	if len(body) > 32<<20 {
		return nil, core.E("result_too_large", 413, "raw person exceeds response limit")
	}

	var result map[string]json.RawMessage
	if strictjson.Decode(body, &result) != nil || result == nil {
		return nil, core.E("provider_error", 502, "invalid raw person response")
	}

	return result, nil
}
