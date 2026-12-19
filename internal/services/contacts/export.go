package contacts

import (
	"context"
	"io"
	"strings"

	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type ExportInput struct {
	registry.AccountInput
	Selector string `json:"selector,omitempty"`
	Query    string `json:"query,omitempty"`
	All      bool   `json:"all,omitempty"`
	Max      int64  `json:"max,omitempty"`
	PageSize int64  `json:"page_size,omitempty"`
	Page     string `json:"page,omitempty"`
}

func (in ExportInput) Validate() error {
	count := 0
	if in.Selector != "" {
		count++
	}

	if in.Query != "" {
		count++
	}

	if in.All {
		count++
	}

	if count != 1 {
		return invalid("provide exactly one of selector, query, or all")
	}

	if in.Page != "" && !in.All {
		return invalid("page requires all")
	}

	if _, e := size(in.Max, 30); e != nil {
		return e
	}
	_, e := size(in.PageSize, 1000)

	return e
}

type ExportResult struct {
	Transfer transfers.Metadata `json:"transfer"`
	Contacts int                `json:"contacts"`
	Complete bool               `json:"complete"`
}

func (s *Service) Export(ctx context.Context, a core.Access, in ExportInput) (ExportResult, error) {
	out := ExportResult{}
	if e := in.Validate(); e != nil {
		return out, e
	}
	var contacts []*people.Person
	complete := true

	switch {
	case in.All:
		if in.PageSize == 0 {
			in.PageSize = 1000
		}

		p, e := s.List(ctx, a, ListInput{AccountInput: in.AccountInput, Max: in.PageSize, Page: in.Page, AllPages: true})
		if e != nil {
			return out, e
		}
		contacts = p.Items
		complete = p.Complete
	case in.Query != "":
		p, e := s.Search(ctx, a, SearchInput{ListInput: ListInput{AccountInput: in.AccountInput, Max: in.Max}, Query: in.Query})
		if e != nil {
			return out, e
		}
		contacts = p.Items
		complete = p.Complete
	default:
		p, e := s.exportSelection(ctx, a, in)
		if e != nil {
			return out, e
		}
		contacts = []*people.Person{p}
	}

	if len(contacts) == 0 {
		return out, core.E("not_found", 404, "no contacts to export")
	}
	groups := map[string]string{}
	needed := false

	for _, p := range contacts {
		if p != nil && len(p.Memberships) > 0 {
			needed = true
		}
	}

	if needed {
		c, e := s.client(ctx, a.Account, people.ContactsReadonlyScope)
		if e != nil {
			return out, e
		}
		token := ""

		seen := map[string]bool{}
		for {
			if seen[token] {
				return out, core.E("provider_error", 502, "Google repeated a contact group page token")
			}
			seen[token] = true

			p, e := c.ContactGroups.List().PageSize(1000).PageToken(token).Context(ctx).Do()
			if e != nil {
				return out, wrapErr(e)
			}

			for _, g := range p.ContactGroups {
				if g != nil {
					groups[g.ResourceName] = g.Name
				}
			}

			if p.NextPageToken == "" {
				break
			}
			token = p.NextPageToken
		}
	}

	if s.Transfers == nil {
		return out, core.E("unavailable", 503, "file transfers are unavailable")
	}
	m, e := s.Transfers.PrepareDownload(ctx, a, "contacts.export", "contacts", "contacts.vcf", "text/vcard", func(job context.Context) (io.ReadCloser, error) {
		r, w := io.Pipe()
		go func() { e := writeContactsVCard(w, contacts, groups); w.CloseWithError(e) }()

		return r, nil
	})
	out.Transfer, out.Contacts, out.Complete = m, len(contacts), complete

	return out, wrapErr(e)
}

// exportSelection preserves upstream name selection without weakening exact Get.
func (s *Service) exportSelection(ctx context.Context, a core.Access, in ExportInput) (*people.Person, error) {
	if strings.HasPrefix(in.Selector, "people/") || strings.Contains(in.Selector, "@") {
		return s.Get(ctx, a, GetInput{AccountInput: in.AccountInput, Identifier: in.Selector})
	}

	found, err := s.Search(ctx, a, SearchInput{ListInput: ListInput{AccountInput: in.AccountInput, Max: 30}, Query: in.Selector})
	if err != nil {
		return nil, err
	}

	if len(found.Items) == 0 {
		return nil, core.E("not_found", 404, "no contact matches selector")
	}

	if len(found.Items) != 1 || !found.Complete {
		return nil, core.E("conflict", 409, "ambiguous contact selector; use an exact resource name or query")
	}

	return found.Items[0], nil
}
