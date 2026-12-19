package gmail

import (
	"context"
	"fmt"
	"strings"
	"time"

	api "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
	people "google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type SearchResult[T any] struct {
	registry.Page[T]
	TotalMatches        *int64 `json:"total_matches,omitempty"`
	TotalMatchesAtLeast *int64 `json:"total_matches_at_least,omitempty"`
}

func searchLocation(zone string, local bool) (*time.Location, error) {
	if local || zone == "" {
		return time.Local, nil
	}

	location, e := time.LoadLocation(zone)
	if e != nil {
		return nil, invalid("timezone must be a valid IANA name")
	}

	return location, nil
}

func countQuery(ctx context.Context, c *api.Service, query string, threads, spam bool) (int64, bool, error) {
	var count int64
	token := ""

	seen := map[string]bool{}
	for {
		if seen[token] {
			return 0, false, core.E("provider_error", 502, "Gmail repeated a count page token")
		}
		seen[token] = true
		var next string

		if threads {
			p, e := c.Users.Threads.List("me").Q(query).MaxResults(500).PageToken(token).IncludeSpamTrash(spam).Context(ctx).Do()
			if e != nil {
				return 0, false, fmt.Errorf("%w", e)
			}
			count += int64(len(p.Threads))
			next = p.NextPageToken
		} else {
			p, e := c.Users.Messages.List("me").Q(query).MaxResults(500).PageToken(token).IncludeSpamTrash(spam).Context(ctx).Do()
			if e != nil {
				return 0, false, fmt.Errorf("%w", e)
			}
			count += int64(len(p.Messages))
			next = p.NextPageToken
		}

		if next == "" {
			return count, true, nil
		}

		if count >= 100000 {
			return count, false, nil
		}
		token = next
	}
}

type ThreadSearchInput struct {
	ListInput
	Query       string `json:"query,omitempty"`
	FromContact string `json:"from_contact,omitempty"`
	Count       bool   `json:"count,omitempty"`
	Oldest      bool   `json:"oldest,omitempty"`
	Timezone    string `json:"timezone,omitempty"`
	Local       bool   `json:"local,omitempty"`
}

func (in ThreadSearchInput) Validate() error {
	if e := in.ListInput.Validate(); e != nil {
		return e
	}

	if strings.TrimSpace(in.Query) == "" && strings.TrimSpace(in.FromContact) == "" {
		return invalid("query or from_contact is required")
	}
	_, e := searchLocation(in.Timezone, in.Local)

	return e
}

type ThreadSearchItem struct {
	ID             string    `json:"id"`
	Snippet        string    `json:"snippet"`
	Date           string    `json:"date,omitempty"`
	InternalDateMS int64     `json:"internal_date_ms,omitempty"`
	MessageCount   int       `json:"message_count"`
	Messages       []Message `json:"messages"`
	Untrusted      bool      `json:"untrusted_content"`
}

func (s *Service) SearchThreads(ctx context.Context, a core.Access, in ThreadSearchInput) (SearchResult[ThreadSearchItem], error) {
	var out SearchResult[ThreadSearchItem]
	if e := in.Validate(); e != nil {
		return out, e
	}
	location, _ := searchLocation(in.Timezone, in.Local)

	query := strings.TrimSpace(in.Query)
	if in.FromContact != "" {
		expanded, e := s.fromContact(ctx, a, in.FromContact)
		if e != nil {
			return out, e
		}
		query = strings.TrimSpace(query + " " + expanded)
	}

	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return out, e
	}
	limit, _ := pageSize(in.Max)

	out.Page, e = allPages(ctx, in.Page, in.All, in.FailEmpty, func(token string) ([]ThreadSearchItem, string, error) {
		page, listErr := c.Users.Threads.List("me").Q(query).MaxResults(limit).PageToken(token).Context(ctx).Do()
		if listErr != nil {
			return nil, "", fmt.Errorf("%w", listErr)
		}
		items := []ThreadSearchItem{}

		for _, ref := range page.Threads {
			thread, getErr := c.Users.Threads.Get("me", ref.Id).Format("metadata").Context(ctx).Do()
			if getErr != nil {
				return nil, "", fmt.Errorf("%w", getErr)
			}

			item := ThreadSearchItem{ID: thread.Id, Snippet: sanitize(thread.Snippet, false), MessageCount: len(thread.Messages), Messages: []Message{}, Untrusted: true}
			for _, message := range thread.Messages {
				if message == nil {
					continue
				}

				item.Messages = append(item.Messages, view(message, false, true, nil))
				if item.InternalDateMS == 0 || in.Oldest && message.InternalDate < item.InternalDateMS || !in.Oldest && message.InternalDate > item.InternalDateMS {
					item.InternalDateMS = message.InternalDate
				}
			}

			if item.InternalDateMS != 0 {
				item.Date = time.UnixMilli(item.InternalDateMS).In(location).Format(time.RFC3339)
			}
			items = append(items, item)
		}

		return items, page.NextPageToken, nil
	})
	if e != nil {
		return out, e
	}

	if in.Count {
		count := int64(len(out.Items))

		exact := true
		if !in.All || in.Page != "" {
			count, exact, e = countQuery(ctx, c, query, true, false)
			if e != nil {
				return out, e
			}
		}

		if exact {
			out.TotalMatches = &count
		} else {
			out.TotalMatchesAtLeast = &count
		}
	}

	return out, nil
}

func (s *Service) fromContact(ctx context.Context, a core.Access, selector string) (string, error) {
	client, e := s.Accounts.Client(a.Account, people.ContactsReadonlyScope)
	if e != nil {
		return "", fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.PeopleEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.PeopleEndpoint))
	}

	service, e := people.NewService(ctx, opts...)
	if e != nil {
		return "", fmt.Errorf("%w", e)
	}

	// Google recommends an empty query before contact search to refresh its cache.

	if _, e = service.People.SearchContacts().Query("").ReadMask("names,emailAddresses").PageSize(1).Context(ctx).Do(); e != nil {
		return "", fmt.Errorf("%w", e)
	}

	response, e := service.People.SearchContacts().Query(selector).ReadMask("names,emailAddresses").PageSize(10).Context(ctx).Do()
	if e != nil {
		return "", fmt.Errorf("%w", e)
	}
	exact := func(p *people.Person) bool {
		for _, name := range p.Names {
			if name != nil && strings.EqualFold(strings.TrimSpace(name.DisplayName), strings.TrimSpace(selector)) {
				return true
			}
		}

		for _, email := range p.EmailAddresses {
			if email != nil && strings.EqualFold(strings.TrimSpace(email.Value), strings.TrimSpace(selector)) {
				return true
			}
		}

		return false
	}
	var matches, precise []*people.Person

	for _, result := range response.Results {
		if result != nil && result.Person != nil {
			matches = append(matches, result.Person)
			if exact(result.Person) {
				precise = append(precise, result.Person)
			}
		}
	}

	if len(precise) > 0 {
		matches = precise
	}

	if len(matches) == 0 {
		token := ""

		seen := map[string]bool{}
		for {
			if seen[token] {
				return "", core.E("provider_error", 502, "People repeated contact page token")
			}
			seen[token] = true

			page, e := service.People.Connections.List("people/me").PersonFields("names,emailAddresses").PageSize(200).PageToken(token).Context(ctx).Do()
			if e != nil {
				return "", fmt.Errorf("%w", e)
			}

			for _, person := range page.Connections {
				if person != nil && exact(person) {
					matches = append(matches, person)
				}
			}

			if page.NextPageToken == "" {
				break
			}
			token = page.NextPageToken
		}
	}

	if len(matches) != 1 {
		return "", invalid("contact is missing or ambiguous; use an exact name or email")
	}
	emails := []string{}
	seen := map[string]bool{}

	for _, email := range matches[0].EmailAddresses {
		if email == nil {
			continue
		}

		address, e := parseMailbox(strings.TrimSpace(email.Value))
		if e != nil {
			return "", invalid("contact contains an invalid email address")
		}

		if strings.ContainsAny(address, " \t\r\n(){}\"\\") {
			return "", invalid("contact email cannot be represented safely in a Gmail query")
		}

		key := strings.ToLower(address)
		if !seen[key] {
			seen[key] = true

			emails = append(emails, address)
		}
	}

	if len(emails) == 0 {
		return "", invalid("contact has no email addresses")
	}

	if len(emails) == 1 {
		return "from:" + emails[0], nil
	}

	return "from:(" + strings.Join(emails, " OR ") + ")", nil
}
