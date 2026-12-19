// Package calendar implements native Calendar requests without command parsing.
package calendar

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	gapi "google.golang.org/api/googleapi"

	gcal "google.golang.org/api/calendar/v3"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/timeparse"
)

type Service struct {
	Accounts       accounts.Provider
	Zoom           map[string]ZoomClient
	Endpoint       string
	PeopleEndpoint string
	GroupsEndpoint string
	StateDirectory string
	PlacesAPIKey   string
	PlacesOptions  []googleapi.PlacesClientOption
	aliasMu        sync.Mutex
	Now            func() time.Time
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}

	return time.Now()
}

func (s *Service) client(ctx context.Context, a core.Account, write bool) (*gcal.Service, error) {
	scope := gcal.CalendarReadonlyScope
	if write {
		scope = gcal.CalendarScope
	}

	client, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(gcal.NewService(ctx, opts...))
}
func invalid(message string) error { return core.E("invalid_argument", 400, message) }
func bounded(n, def, limit int64) (int64, error) {
	if n == 0 {
		return def, nil
	}

	if n < 1 || n > limit {
		return 0, invalid("max is outside provider limits")
	}

	return n, nil
}

func nonempty(values ...string) error {
	for _, s := range values {
		if strings.TrimSpace(s) == "" || len(s) > 4096 || strings.ContainsAny(s, "\x00\r\n") {
			return invalid("required identifier is empty or invalid")
		}
	}

	return nil
}

type ListInput struct {
	registry.AccountInput
	Max           int64  `json:"max,omitempty"`
	Page          string `json:"page,omitempty"`
	AllPages      bool   `json:"all_pages,omitempty"`
	IncludeHidden *bool  `json:"include_hidden,omitempty"`
	FailEmpty     bool   `json:"fail_empty,omitempty"`
}

func (in ListInput) Validate() error { _, e := bounded(in.Max, 100, 250); return e }

type CalendarInput struct {
	registry.AccountInput
	CalendarID string `json:"calendar_id,omitempty"`
}
type EventInput struct {
	CalendarInput
	EventID  string `json:"event_id"`
	Timezone string `json:"timezone,omitempty"`
}

func (in EventInput) Validate() error {
	if e := nonempty(in.EventID); e != nil {
		return e
	}

	if in.Timezone != "" {
		if _, e := time.LoadLocation(in.Timezone); e != nil {
			return invalid("unknown timezone")
		}
	}

	return nil
}

type ACLInput struct {
	ListInput
	CalendarID string `json:"calendar_id,omitempty"`
}
type EventsInput struct {
	CalendarInput
	CalendarIDs           []string `json:"calendar_ids,omitempty"`
	AllCalendars          bool     `json:"all_calendars,omitempty"`
	AllPages              bool     `json:"all_pages,omitempty"`
	Max                   int64    `json:"max,omitempty"`
	Page                  string   `json:"page,omitempty"`
	From                  string   `json:"from,omitempty"`
	To                    string   `json:"to,omitempty"`
	Today                 bool     `json:"today,omitempty"`
	Tomorrow              bool     `json:"tomorrow,omitempty"`
	Week                  bool     `json:"week,omitempty"`
	WeekStart             string   `json:"week_start,omitempty"`
	Days                  int      `json:"days,omitempty"`
	Query                 string   `json:"query,omitempty"`
	Since                 string   `json:"since,omitempty"`
	Timezone              string   `json:"timezone,omitempty"`
	Order                 string   `json:"order,omitempty"`
	Sort                  string   `json:"sort,omitempty"`
	Fields                string   `json:"fields,omitempty"`
	FailEmpty             bool     `json:"fail_empty,omitempty"`
	EventTypes            []string `json:"event_types,omitempty"`
	PrivatePropertyFilter []string `json:"private_property_filter,omitempty"`
	SharedPropertyFilter  []string `json:"shared_property_filter,omitempty"`
	ShowDeleted           bool     `json:"show_deleted,omitempty"`
	SingleEvents          *bool    `json:"single_events,omitempty"`
}

func (in EventsInput) Validate() error {
	if _, e := bounded(in.Max, 10, 2500); e != nil {
		return e
	}

	if _, err := normalizeFilterTypes(in.EventTypes); err != nil {
		return err
	}

	if in.Days < 0 || in.Days > 3660 {
		return invalid("days must be 0 through 3660")
	}

	if in.AllCalendars && (in.CalendarID != "" || len(in.CalendarIDs) > 0) {
		return invalid("all_calendars cannot be combined with calendar selectors")
	}

	if in.CalendarID != "" && len(in.CalendarIDs) > 0 {
		return invalid("calendar_id and calendar_ids are mutually exclusive")
	}
	selectors := 0

	for _, v := range []bool{in.Today, in.Tomorrow, in.Week} {
		if v {
			selectors++
		}
	}

	if selectors > 1 || selectors > 0 && (in.From != "" || in.To != "" || in.Days > 0) {
		return invalid("relative range shortcuts cannot be combined")
	}

	if in.Order != "" && in.Order != "startTime" && in.Order != "updated" && in.Order != "asc" && in.Order != "desc" {
		return invalid("order must be asc, desc, startTime, or updated")
	}

	switch in.Sort {
	case "", "start", "end", "summary", "calendar", "updated":
	default:
		return invalid("invalid sort field")
	}

	if in.Sort != "" && (in.Order == "startTime" || in.Order == "updated") {
		return invalid("sort requires asc or desc order")
	}

	if in.Fields != "" && in.Sort != "" {
		return invalid("fields projection cannot be combined with sorting; request complete events to sort")
	}

	if in.Order == "startTime" && in.SingleEvents != nil && !*in.SingleEvents {
		return invalid("startTime ordering requires single_events")
	}

	if in.WeekStart != "" {
		if _, ok := timeparse.ParseWeekdayName(in.WeekStart); !ok {
			return invalid("invalid week_start")
		}
	}

	if in.Timezone != "" {
		if _, e := time.LoadLocation(in.Timezone); e != nil {
			return invalid("invalid timezone")
		}
	}

	if in.Page != "" && (in.AllCalendars || len(in.CalendarIDs) > 1) {
		return invalid("page tokens apply to one calendar; request calendars separately")
	}

	return nil
}

type ListedEvent struct {
	CalendarID   string      `json:"calendar_id"`
	Event        *gcal.Event `json:"event"`
	Timezone     string      `json:"timezone,omitempty"`
	StartLocal   string      `json:"start_local,omitempty"`
	EndLocal     string      `json:"end_local,omitempty"`
	StartWeekday string      `json:"start_weekday,omitempty"`
	EndWeekday   string      `json:"end_weekday,omitempty"`
}
type EventsResult struct {
	Items          []ListedEvent     `json:"items"`
	NextPageTokens map[string]string `json:"next_page_tokens"`
	Complete       bool              `json:"complete"`
}

func (s *Service) Calendars(ctx context.Context, a core.Access, in ListInput) (registry.Page[*gcal.CalendarListEntry], error) {
	if in.IncludeHidden == nil {
		hidden := false
		in.IncludeHidden = &hidden
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return registry.Page[*gcal.CalendarListEntry]{}, e
	}

	return calendarPages(ctx, c, in)
}

func calendarPages(ctx context.Context, c *gcal.Service, in ListInput) (registry.Page[*gcal.CalendarListEntry], error) {
	out := registry.Page[*gcal.CalendarListEntry]{Items: []*gcal.CalendarListEntry{}}

	n, e := bounded(in.Max, 100, 250)
	if e != nil {
		return out, e
	}

	hidden := true
	if in.IncludeHidden != nil {
		hidden = *in.IncludeHidden
	}
	seen := map[string]bool{}

	token := in.Page
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a calendar page token")
		}
		seen[token] = true

		p, e := c.CalendarList.List().ShowHidden(hidden).MaxResults(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		out.Items = append(out.Items, p.Items...)
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if len(out.Items) > 10000 {
			return out, core.E("result_too_large", 413, "calendar list exceeds limit")
		}

		if !in.AllPages || out.Complete {
			if in.FailEmpty && len(out.Items) == 0 {
				return out, core.E("not_found", 404, "no calendars found")
			}

			return out, nil
		}
		token = p.NextPageToken
	}
}

// Titles resolve only when unique; an ambiguous selector never silently routes a write.
func resolve(ctx context.Context, c *gcal.Service, id string) (string, error) {
	if id == "" || id == "primary" {
		return "primary", nil
	}

	if strings.Contains(id, "@") {
		return id, nil
	}

	all, e := calendarPages(ctx, c, ListInput{AllPages: true})
	if e != nil {
		return "", e
	}
	match := ""

	for _, cal := range all.Items {
		if cal == nil {
			continue
		}

		if cal.Id == id {
			return id, nil
		}

		if cal.Summary == id || cal.SummaryOverride == id {
			if match != "" && match != cal.Id {
				return "", core.E("conflict", 409, "calendar title is ambiguous; use the exact ID")
			}
			match = cal.Id
		}
	}

	if match == "" {
		return "", core.E("not_found", 404, "calendar selector not found")
	}

	return match, nil
}

func (s *Service) Event(ctx context.Context, a core.Access, in EventInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return nil, e
	}

	call := c.Events.Get(id, in.EventID).Context(ctx)
	if in.Timezone != "" {
		call = call.TimeZone(in.Timezone)
	}

	return wrapResult(call.Do())
}

func location(ctx context.Context, c *gcal.Service, id, tz string) (*time.Location, error) {
	if tz == "" {
		cal, e := c.Calendars.Get(id).Context(ctx).Do()
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}
		tz = cal.TimeZone
	}

	if tz == "" {
		return nil, core.E("provider_error", 502, "calendar timezone is missing")
	}

	loc, e := time.LoadLocation(tz)
	if e != nil {
		return nil, invalid("unknown calendar timezone")
	}

	return loc, nil
}

func (s *Service) window(in EventsInput, loc *time.Location) (string, string, error) {
	now := s.now().In(loc)
	mid := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	var start, end time.Time
	var e error

	switch {
	case in.Today:
		start = mid
		end = mid.AddDate(0, 0, 1)
	case in.Tomorrow:
		start = mid.AddDate(0, 0, 1)
		end = start.AddDate(0, 0, 1)
	case in.Week:
		day := time.Monday
		if in.WeekStart != "" {
			day, _ = timeparse.ParseWeekdayName(in.WeekStart)
		}
		delta := (int(mid.Weekday()) - int(day) + 7) % 7
		start = mid.AddDate(0, 0, -delta)
		end = start.AddDate(0, 0, 7)
	}

	if in.From != "" {
		start, e = timeparse.ParseRangeExpr(in.From, now, loc)
		if e != nil {
			return "", "", invalid("invalid from time")
		}
	}

	if in.To != "" {
		end, e = timeparse.ParseRangeExpr(in.To, now, loc)
		if e != nil {
			return "", "", invalid("invalid to time")
		}
	}

	if in.Days > 0 {
		if start.IsZero() {
			start = mid
		}

		if end.IsZero() {
			end = start.AddDate(0, 0, in.Days)
		}
	}

	if in.Since == "" {
		if start.IsZero() {
			start = now
		}

		if end.IsZero() {
			end = start.Add(7 * 24 * time.Hour)
		}
	}

	if !start.IsZero() && !end.IsZero() && !start.Before(end) {
		return "", "", invalid("from must precede to")
	}

	from, to := "", ""
	if !start.IsZero() {
		from = start.Format(time.RFC3339)
	}

	if !end.IsZero() {
		to = end.Format(time.RFC3339)
	}

	return from, to, nil
}

func (s *Service) Events(ctx context.Context, a core.Access, in EventsInput) (EventsResult, error) {
	out := EventsResult{Items: []ListedEvent{}, NextPageTokens: map[string]string{}, Complete: true}
	if e := in.Validate(); e != nil {
		return out, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	ids := in.CalendarIDs
	if in.AllCalendars {
		all, e := calendarPages(ctx, c, ListInput{AllPages: true})
		if e != nil {
			return out, e
		}

		for _, v := range all.Items {
			if v != nil {
				ids = append(ids, v.Id)
			}
		}
	} else if len(ids) == 0 {
		ids = []string{in.CalendarID}
	}
	n, _ := bounded(in.Max, 10, 2500)

	single := true
	if in.SingleEvents != nil {
		single = *in.SingleEvents
	}

	order := in.Order
	if order == "asc" || order == "desc" {
		order = ""
	}

	if order == "" && single {
		order = "startTime"
	}

	if in.Since != "" {
		order = "updated"
	}
	visited := map[string]bool{}

	for _, selector := range ids {
		id, e := s.resolve(ctx, c, a.Account, selector)
		if e != nil {
			return out, e
		}

		if visited[id] {
			continue
		}
		visited[id] = true

		loc, e := location(ctx, c, id, in.Timezone)
		if e != nil {
			return out, e
		}

		from, to, e := s.window(in, loc)
		if e != nil {
			return out, e
		}
		since := ""

		if in.Since != "" {
			parsed, e := timeparse.ParseSince(in.Since, s.now(), loc)
			if e != nil {
				return out, invalid("invalid since time")
			}
			since = parsed.Time.Format(time.RFC3339Nano)
		}
		token := in.Page

		seen := map[string]bool{}
		for {
			if seen[token] {
				return out, core.E("provider_error", 502, "Google repeated an event page token")
			}
			seen[token] = true

			call := c.Events.List(id).MaxResults(n).PageToken(token).SingleEvents(single).ShowDeleted(in.ShowDeleted || in.Since != "").Context(ctx)
			if from != "" {
				call = call.TimeMin(from)
			}

			if to != "" {
				call = call.TimeMax(to)
			}

			if in.Query != "" {
				call = call.Q(in.Query)
			}

			if order != "" {
				call = call.OrderBy(order)
			}

			if since != "" {
				call = call.UpdatedMin(since)
			}

			if in.Timezone != "" {
				call = call.TimeZone(in.Timezone)
			}

			if len(in.EventTypes) > 0 {
				types, _ := normalizeFilterTypes(in.EventTypes)
				call = call.EventTypes(types...)
			}

			if len(in.PrivatePropertyFilter) > 0 {
				call = call.PrivateExtendedProperty(in.PrivatePropertyFilter...)
			}

			if len(in.SharedPropertyFilter) > 0 {
				call = call.SharedExtendedProperty(in.SharedPropertyFilter...)
			}

			if in.Fields != "" {
				call = call.Fields(gapi.Field(in.Fields), gapi.Field("nextPageToken"))
			}

			p, e := call.Do()
			if e != nil {
				return out, fmt.Errorf("%w", e)
			}

			for _, event := range p.Items {
				displayLoc := loc

				if in.Timezone == "" && event != nil && event.Start != nil && event.Start.TimeZone != "" {
					if eventLoc, err := time.LoadLocation(event.Start.TimeZone); err == nil {
						displayLoc = eventLoc
					}
				}

				row := ListedEvent{CalendarID: id, Event: event, Timezone: displayLoc.String()}
				if event != nil {
					row.StartLocal, row.StartWeekday = localEventTime(event.Start, displayLoc)
					row.EndLocal, row.EndWeekday = localEventTime(event.End, displayLoc)
				}

				out.Items = append(out.Items, row)
			}

			if len(out.Items) > 100000 {
				return out, core.E("result_too_large", 413, "use narrower or paginated event queries")
			}

			if p.NextPageToken == "" {
				break
			}

			if !in.AllPages && !in.AllCalendars {
				out.NextPageTokens[id] = p.NextPageToken
				out.Complete = false

				break
			}
			token = p.NextPageToken
		}
	}

	sortListedEvents(out.Items, in.Sort, in.Order)

	if in.FailEmpty && len(out.Items) == 0 {
		return out, core.E("not_found", 404, "no events matched")
	}

	return out, nil
}

func (s *Service) Search(ctx context.Context, a core.Access, in EventsInput) (EventsResult, error) {
	if strings.TrimSpace(in.Query) == "" {
		return EventsResult{}, invalid("query is required")
	}

	if in.Max == 0 {
		in.Max = 25
	}

	if !in.Today && !in.Tomorrow && !in.Week && in.Days == 0 {
		if in.From == "" {
			in.From = s.now().Add(-30 * 24 * time.Hour).Format(time.RFC3339Nano)
		}

		if in.To == "" {
			in.To = s.now().Add(90 * 24 * time.Hour).Format(time.RFC3339Nano)
		}
	}

	return s.Events(ctx, a, in)
}

func (s *Service) Changed(ctx context.Context, a core.Access, in EventsInput) (EventsResult, error) {
	if in.Since == "" {
		in.Since = "720h"
	}

	limit := in.Max
	if limit == 0 {
		limit = 10
	}

	if limit < 1 || limit > 100000 {
		return EventsResult{}, invalid("max must be between 1 and 100000")
	}
	in.Max = 2500
	in.AllPages = true
	single := false
	in.SingleEvents = &single
	in.Sort = "updated"
	in.Order = "desc"

	result, err := s.Events(ctx, a, in)
	if err != nil {
		return result, err
	}

	if int64(len(result.Items)) > limit {
		result.Items = result.Items[:limit]
	}

	return result, nil
}

func (s *Service) ACL(ctx context.Context, a core.Access, in ACLInput) (registry.Page[*gcal.AclRule], error) {
	out := registry.Page[*gcal.AclRule]{Items: []*gcal.AclRule{}}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return out, e
	}

	n, e := bounded(in.Max, 100, 250)
	if e != nil {
		return out, e
	}
	token := in.Page

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated an ACL page token")
		}
		seen[token] = true

		p, e := c.Acl.List(id).MaxResults(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		out.Items = append(out.Items, p.Items...)
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if !in.AllPages || out.Complete {
			if in.FailEmpty && len(out.Items) == 0 {
				return out, core.E("not_found", 404, "no ACL rules found")
			}

			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated ACL queries")
		}
		token = p.NextPageToken
	}
}

func (s *Service) Colors(ctx context.Context, a core.Access, _ registry.AccountInput) (*gcal.Colors, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Colors.Get().Context(ctx).Do())
}

type FreeBusyInput struct {
	registry.AccountInput
	CalendarIDs  []string `json:"calendar_ids,omitempty"`
	Cal          []string `json:"cal,omitempty"`
	AllCalendars bool     `json:"all_calendars,omitempty"`
	From         string   `json:"from"`
	To           string   `json:"to"`
	Timezone     string   `json:"timezone,omitempty"`
}

func (in FreeBusyInput) Validate() error {
	if strings.TrimSpace(in.From) == "" || strings.TrimSpace(in.To) == "" {
		return invalid("from and to are required")
	}

	if in.AllCalendars && (len(in.CalendarIDs) > 0 || len(in.Cal) > 0) {
		return invalid("all_calendars conflicts with explicit selectors")
	}

	if in.Timezone != "" {
		if _, err := time.LoadLocation(in.Timezone); err != nil {
			return invalid("invalid timezone")
		}
	}

	return nil
}

func (s *Service) FreeBusy(ctx context.Context, a core.Access, in FreeBusyInput) (*gcal.FreeBusyResponse, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}

	c, err := s.client(ctx, a.Account, false)
	if err != nil {
		return nil, err
	}

	selectors := append(append([]string{}, in.CalendarIDs...), in.Cal...)
	if in.AllCalendars {
		all, err := calendarPages(ctx, c, ListInput{AllPages: true})
		if err != nil {
			return nil, err
		}

		for _, entry := range all.Items {
			if entry != nil {
				selectors = append(selectors, entry.Id)
			}
		}
	} else if len(selectors) == 0 {
		selectors = []string{"primary"}
	}
	items := []*gcal.FreeBusyRequestItem{}
	seen := map[string]bool{}

	for _, selector := range selectors {
		id, err := s.resolve(ctx, c, a.Account, selector)
		if err != nil {
			return nil, err
		}

		if !seen[id] {
			items = append(items, &gcal.FreeBusyRequestItem{Id: id})
			seen[id] = true
		}
	}

	if len(items) == 0 {
		return nil, core.E("not_found", 404, "no calendars matched")
	}
	from, to := in.From, in.To
	start, startErr := time.Parse(time.RFC3339Nano, from)

	end, endErr := time.Parse(time.RFC3339Nano, to)
	if startErr != nil || endErr != nil {
		loc, err := location(ctx, c, "primary", in.Timezone)
		if err != nil {
			return nil, err
		}

		from, to, err = s.window(EventsInput{From: in.From, To: in.To}, loc)
		if err != nil {
			return nil, err
		}
	} else if !start.Before(end) {
		return nil, invalid("from must precede to")
	}
	result := &gcal.FreeBusyResponse{TimeMin: from, TimeMax: to, Calendars: map[string]gcal.FreeBusyCalendar{}}
	// Google accepts at most 50 calendars per request; retain all selected
	// calendars by issuing bounded read-only batches rather than truncating.
	for offset := 0; offset < len(items); offset += 50 {
		finish := min(offset+50, len(items))

		page, err := c.Freebusy.Query(&gcal.FreeBusyRequest{TimeMin: from, TimeMax: to, TimeZone: in.Timezone, Items: items[offset:finish]}).Context(ctx).Do()
		if err != nil {
			return nil, fmt.Errorf("%w", err)
		}

		for _, item := range items[offset:finish] {
			value, ok := page.Calendars[item.Id]
			if !ok {
				return nil, core.E("provider_error", 502, "Google omitted a requested freebusy calendar")
			}
			result.Calendars[item.Id] = value
		}
	}

	return result, nil
}

type TimeInput struct {
	CalendarInput
	Timezone string `json:"timezone,omitempty"`
}
type TimeResult struct {
	Timezone    string `json:"timezone"`
	CurrentTime string `json:"current_time"`
}

func (s *Service) Time(ctx context.Context, a core.Access, in TimeInput) (TimeResult, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return TimeResult{}, e
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return TimeResult{}, e
	}

	loc, e := location(ctx, c, id, in.Timezone)
	if e != nil {
		return TimeResult{}, e
	}

	return TimeResult{Timezone: loc.String(), CurrentTime: s.now().In(loc).Format(time.RFC3339)}, nil
}

func (s *Service) Register(r *registry.Registry) error {
	d := func(id, effect, description string) registry.Descriptor {
		name := strings.NewReplacer(".", "_", "-", "_").Replace(id)
		if id == "calendar.event" {
			name = "calendar_get_event"
		}

		return registry.Descriptor{ID: id, Name: name, Product: "calendar", Effect: effect, Description: description, Sources: []string{id}, MutatesProvider: effect != "read", Preflight: func(ctx context.Context, a core.Access) error {
			_, e := s.client(ctx, a.Account, effect != "read")
			return e
		}}
	}

	for _, f := range []func() error{
		func() error {
			return registry.Add(r, d("calendar.calendars", "read", "List subscribed calendars with optional hidden calendars and explicit pagination."), s.Calendars)
		},
		func() error {
			return registry.Add(r, d("calendar.event", "read", "Read one event from an exact or uniquely resolved calendar."), s.Event)
		},
		func() error {
			return registry.Add(r, d("calendar.raw", "read", "Read the lossless provider event JSON, including fields newer than the SDK."), s.Raw)
		},
		func() error {
			return registry.Add(r, d("calendar.events", "read", "List events across selected calendars without silently dropping pages."), s.Events)
		},
		func() error {
			return registry.Add(r, d("calendar.search", "read", "Search events with timezone-aware time ranges."), s.Search)
		},
		func() error {
			return registry.Add(r, d("calendar.changed", "read", "List changed events including cancellations since a time bound."), s.Changed)
		},
		func() error {
			return registry.Add(r, d("calendar.acl", "read", "Read calendar access-control rules."), s.ACL)
		},
		func() error {
			return registry.Add(r, d("calendar.colors", "read", "Read Google Calendar color definitions."), s.Colors)
		},
		func() error {
			return registry.Add(r, d("calendar.freebusy", "read", "Read busy intervals for up to 50 exact calendars."), s.FreeBusy)
		},
		func() error {
			return registry.Add(r, d("calendar.time", "read", "Read the current time in a calendar or explicit timezone."), s.Time)
		},
	} {
		if e := f(); e != nil {
			return e
		}
	}

	if e := s.registerMutations(r, d); e != nil {
		return e
	}

	if e := s.registerExtras(r, d); e != nil {
		return e
	}

	if e := s.registerAliases(r, d); e != nil {
		return e
	}

	return s.registerTeam(r, d)
}

func localEventTime(value *gcal.EventDateTime, loc *time.Location) (string, string) {
	if value == nil {
		return "", ""
	}

	if value.Date != "" {
		parsed, err := time.ParseInLocation("2006-01-02", value.Date, loc)
		if err != nil {
			return "", ""
		}

		return value.Date, parsed.Weekday().String()
	}

	parsed, err := time.Parse(time.RFC3339Nano, value.DateTime)
	if err != nil {
		return "", ""
	}
	parsed = parsed.In(loc)

	return parsed.Format(time.RFC3339Nano), parsed.Weekday().String()
}

func sortListedEvents(items []ListedEvent, key, order string) {
	if key == "" {
		return
	}
	instant := func(event *gcal.Event, field string) time.Time {
		if event == nil {
			return time.Time{}
		}

		if field == "updated" {
			t, _ := time.Parse(time.RFC3339Nano, event.Updated)
			return t
		}

		value := event.Start
		if field == "end" {
			value = event.End
		}

		if value == nil {
			return time.Time{}
		}

		if value.Date != "" {
			t, _ := time.Parse("2006-01-02", value.Date)
			return t
		}
		t, _ := time.Parse(time.RFC3339Nano, value.DateTime)

		return t
	}

	sort.SliceStable(items, func(i, j int) bool {
		if order == "desc" {
			i, j = j, i
		}

		switch key {
		case "calendar":
			return items[i].CalendarID < items[j].CalendarID
		case "summary":
			a, b := "", ""
			if items[i].Event != nil {
				a = strings.ToLower(items[i].Event.Summary)
			}

			if items[j].Event != nil {
				b = strings.ToLower(items[j].Event.Summary)
			}

			return a < b
		default:
			return instant(items[i].Event, key).Before(instant(items[j].Event, key))
		}
	})
}

func normalizeFilterTypes(values []string) ([]string, error) {
	aliases := map[string]string{"default": "default", "birthday": "birthday", "focustime": "focusTime", "focus-time": "focusTime", "focus": "focusTime", "fromgmail": "fromGmail", "from-gmail": "fromGmail", "outofoffice": "outOfOffice", "out-of-office": "outOfOffice", "ooo": "outOfOffice", "workinglocation": "workingLocation", "working-location": "workingLocation", "working": "workingLocation"}
	out := []string{}
	seen := map[string]bool{}

	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			canonical, ok := aliases[strings.ToLower(strings.TrimSpace(part))]
			if !ok {
				return nil, invalid("invalid event type filter")
			}

			if !seen[canonical] {
				out = append(out, canonical)
				seen[canonical] = true
			}
		}
	}

	return out, nil
}
