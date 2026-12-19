package calendar

import (
	"context"
	"fmt"
	"sort"
	"strings"

	gcal "google.golang.org/api/calendar/v3"
	"google.golang.org/api/cloudidentity/v1"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type TeamInput struct {
	EventsInput
	GroupEmail string `json:"group_email"`
	FreeBusy   bool   `json:"freebusy,omitempty"`
	NoDedup    bool   `json:"no_dedup,omitempty"`
}

func (in TeamInput) Validate() error {
	if e := in.EventsInput.Validate(); e != nil {
		return e
	}

	if !strings.Contains(in.GroupEmail, "@") || strings.ContainsAny(in.GroupEmail, " \t\r\n") {
		return invalid("group_email must be a group email address")
	}

	if in.CalendarID != "" || len(in.CalendarIDs) > 0 || in.AllCalendars {
		return invalid("team calendar selection comes from group members")
	}

	return nil
}

type TeamEvent struct {
	Owners []string    `json:"owners"`
	Event  *gcal.Event `json:"event"`
}
type TeamResult struct {
	Group          string                 `json:"group"`
	Members        []string               `json:"members"`
	Items          []TeamEvent            `json:"items"`
	FreeBusy       *gcal.FreeBusyResponse `json:"freebusy,omitempty"`
	Complete       bool                   `json:"complete"`
	NextPageTokens map[string]string      `json:"next_page_tokens,omitempty"`
}

func (s *Service) groupMembers(ctx context.Context, a core.Account, email string) ([]string, error) {
	client, e := s.Accounts.Client(a, cloudidentity.CloudIdentityGroupsReadonlyScope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.GroupsEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.GroupsEndpoint))
	}

	c, e := cloudidentity.NewService(ctx, opts...)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}
	queue := []string{email}
	visited := map[string]bool{}
	members := map[string]bool{}

	for len(queue) > 0 {
		group := queue[0]
		queue = queue[1:]

		key := strings.ToLower(group)
		if visited[key] {
			continue
		}

		visited[key] = true
		if len(visited) > 1000 {
			return nil, core.E("result_too_large", 413, "group expansion exceeds 1000 groups")
		}

		found, e := c.Groups.Lookup().GroupKeyId(group).Context(ctx).Do()
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		if found.Name == "" {
			return nil, core.E("provider_error", 502, "group lookup omitted its resource name")
		}
		token := ""

		seen := map[string]bool{}
		for {
			if seen[token] {
				return nil, core.E("provider_error", 502, "Google repeated a group page token")
			}
			seen[token] = true

			p, e := c.Groups.Memberships.List(found.Name).PageSize(200).PageToken(token).Context(ctx).Do()
			if e != nil {
				return nil, fmt.Errorf("%w", e)
			}

			for _, m := range p.Memberships {
				if m == nil || m.PreferredMemberKey == nil {
					continue
				}

				email := strings.TrimSpace(m.PreferredMemberKey.Id)
				if !strings.Contains(email, "@") {
					continue
				}

				switch m.Type {
				case "GROUP":
					queue = append(queue, email)
				case "USER", "":
					members[strings.ToLower(email)] = true
				}
			}

			if len(members) > 10000 || len(queue) > 10000 {
				return nil, core.E("result_too_large", 413, "group expansion exceeds member limit")
			}

			if p.NextPageToken == "" {
				break
			}
			token = p.NextPageToken
		}
	}

	out := []string{}
	for member := range members {
		out = append(out, member)
	}

	sort.Strings(out)

	return out, nil
}

func (s *Service) Team(ctx context.Context, a core.Access, in TeamInput) (TeamResult, error) {
	if in.Max == 0 {
		in.Max = 100
	}

	out := TeamResult{Group: in.GroupEmail, Items: []TeamEvent{}}
	if e := in.Validate(); e != nil {
		return out, e
	}

	members, e := s.groupMembers(ctx, a.Account, in.GroupEmail)
	if e != nil {
		return out, e
	}

	out.Members = members
	if len(members) == 0 {
		out.Complete = true
		return out, nil
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	loc, e := location(ctx, c, "primary", in.Timezone)
	if e != nil {
		return out, e
	}

	in.Timezone = loc.String()
	if in.From == "" && in.To == "" && !in.Today && !in.Tomorrow && !in.Week && in.Days == 0 {
		in.Today = true
	}

	if in.FreeBusy {
		from, to, windowErr := s.window(in.EventsInput, loc)
		if windowErr != nil {
			return out, windowErr
		}

		if from == "" || to == "" {
			return out, invalid("team freebusy requires a bounded range")
		}
		combined := &gcal.FreeBusyResponse{Calendars: map[string]gcal.FreeBusyCalendar{}, TimeMin: from, TimeMax: to}

		for start := 0; start < len(members); start += 50 {
			ids := members[start:min(start+50, len(members))]

			p, freeBusyErr := s.FreeBusy(ctx, a, FreeBusyInput{AccountInput: in.AccountInput, CalendarIDs: ids, From: from, To: to, Timezone: in.Timezone})
			if freeBusyErr != nil {
				return out, freeBusyErr
			}

			for _, id := range ids {
				value, ok := p.Calendars[id]
				if !ok || len(value.Errors) > 0 {
					return out, core.E("provider_error", 502, "team freebusy response is incomplete")
				}
				combined.Calendars[id] = value
			}
		}
		out.FreeBusy = combined
		out.Complete = true

		return out, nil
	}
	input := in.EventsInput
	input.CalendarIDs = members

	result, e := s.Events(ctx, a, input)
	if e != nil {
		return out, e
	}
	out.Complete = result.Complete
	out.NextPageTokens = result.NextPageTokens
	seen := map[string]int{}

	for _, v := range result.Items {
		if v.Event == nil {
			continue
		}

		key := v.Event.ICalUID
		if key == "" {
			key = v.Event.Id
		}

		if v.Event.Start != nil {
			key += "\x00" + v.Event.Start.Date + "\x00" + v.Event.Start.DateTime
		}

		if index, ok := seen[key]; ok && !in.NoDedup {
			out.Items[index].Owners = append(out.Items[index].Owners, v.CalendarID)
			continue
		}
		seen[key] = len(out.Items)
		out.Items = append(out.Items, TeamEvent{Owners: []string{v.CalendarID}, Event: v.Event})
	}

	return out, nil
}

func (s *Service) registerTeam(r *registry.Registry, d func(string, string, string) registry.Descriptor) error {
	desc := d("calendar.team", "read", "Read calendars for every recursively expanded Google Group user member, with explicit completeness and optional deduplication or freebusy.")
	desc.Preflight = func(ctx context.Context, a core.Access) error {
		_, e := s.Accounts.Client(a.Account, gcal.CalendarReadonlyScope, cloudidentity.CloudIdentityGroupsReadonlyScope)
		return wrapErr(e)
	}

	return wrapErr(registry.Add(r, desc, s.Team))
}
