package calendar

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	gcal "google.golang.org/api/calendar/v3"
	"google.golang.org/api/option"
	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

type SpecialInput struct {
	registry.MutationInput
	CalendarID     string   `json:"calendar_id,omitempty"`
	From           string   `json:"from"`
	To             string   `json:"to"`
	Timezone       string   `json:"timezone,omitempty"`
	Summary        string   `json:"summary,omitempty"`
	AllDay         bool     `json:"all_day,omitempty"`
	AutoDecline    string   `json:"auto_decline,omitempty"`
	DeclineMessage *string  `json:"decline_message,omitempty"`
	ChatStatus     string   `json:"chat_status,omitempty"`
	Recurrence     []string `json:"recurrence,omitempty"`
}

func (in SpecialInput) Validate() error {
	if e := nonempty(in.From, in.To); e != nil {
		return e
	}

	if _, e := declineMode(in.AutoDecline); e != nil {
		return e
	}

	if in.ChatStatus != "" && in.ChatStatus != "available" && in.ChatStatus != "doNotDisturb" {
		return invalid("chat_status must be available or doNotDisturb")
	}
	_, e := fields(EventFields{From: in.From, To: in.To, AllDay: in.AllDay, Timezone: in.Timezone}, in.RequestID)

	return e
}

func declineMode(mode string) (string, error) {
	switch mode {
	case "", "all":
		return "declineAllConflictingInvitations", nil
	case "new":
		return "declineOnlyNewConflictingInvitations", nil
	case "none":
		return "declineNone", nil
	}

	return "", invalid("auto_decline must be all, new, or none")
}

func (s *Service) FocusTime(ctx context.Context, a core.Access, in SpecialInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	if in.AllDay {
		return nil, invalid("focus time must be timed")
	}
	mode, _ := declineMode(in.AutoDecline)

	chat := in.ChatStatus
	if chat == "" {
		chat = "doNotDisturb"
	}

	summary := in.Summary
	if summary == "" {
		summary = "Focus Time"
	}

	message := ""
	if in.DeclineMessage != nil {
		message = *in.DeclineMessage
	}
	event := &gcal.Event{EventType: "focusTime", Transparency: "opaque", FocusTimeProperties: &gcal.EventFocusTimeProperties{AutoDeclineMode: mode, DeclineMessage: message, ChatStatus: chat}}

	return s.Create(ctx, a, CreateInput{MutationInput: in.MutationInput, CalendarID: in.CalendarID, EventFields: EventFields{Event: event, Summary: &summary, From: in.From, To: in.To, Timezone: in.Timezone, Recurrence: in.Recurrence}})
}

func (s *Service) OutOfOffice(ctx context.Context, a core.Access, in SpecialInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	if in.AllDay || !strings.Contains(in.From, "T") || !strings.Contains(in.To, "T") {
		return nil, invalid("out-of-office requires timed RFC3339 dates; Google does not support all-day out-of-office events")
	}
	mode, _ := declineMode(in.AutoDecline)

	summary := in.Summary
	if summary == "" {
		summary = "Out of office"
	}

	message := "I am out of office and will respond when I return."
	if in.DeclineMessage != nil {
		message = *in.DeclineMessage
	}
	event := &gcal.Event{EventType: "outOfOffice", Transparency: "opaque", OutOfOfficeProperties: &gcal.EventOutOfOfficeProperties{AutoDeclineMode: mode, DeclineMessage: message}}

	return s.Create(ctx, a, CreateInput{MutationInput: in.MutationInput, CalendarID: in.CalendarID, EventFields: EventFields{Event: event, Summary: &summary, From: in.From, To: in.To, AllDay: in.AllDay, Timezone: in.Timezone}})
}

type WorkingLocationInput struct {
	registry.MutationInput
	CalendarID  string `json:"calendar_id,omitempty"`
	From        string `json:"from"`
	To          string `json:"to"`
	Type        string `json:"type"`
	OfficeLabel string `json:"office_label,omitempty"`
	BuildingID  string `json:"building_id,omitempty"`
	FloorID     string `json:"floor_id,omitempty"`
	DeskID      string `json:"desk_id,omitempty"`
	CustomLabel string `json:"custom_label,omitempty"`
}

func (in WorkingLocationInput) Validate() error {
	if e := nonempty(in.From, in.To); e != nil {
		return e
	}

	if in.Type != "home" && in.Type != "office" && in.Type != "custom" {
		return invalid("working location type must be home, office, or custom")
	}

	if in.Type == "custom" && strings.TrimSpace(in.CustomLabel) == "" {
		return invalid("custom_label is required")
	}
	_, e := fields(EventFields{From: in.From, To: in.To, AllDay: true}, in.RequestID)

	return e
}

func (s *Service) WorkingLocation(ctx context.Context, a core.Access, in WorkingLocationInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}
	props := &gcal.EventWorkingLocationProperties{}
	summary := "Working from home"

	switch in.Type {
	case "home":
		props.Type = "homeOffice"
		props.HomeOffice = map[string]any{}
	case "office":
		props.Type = "officeLocation"
		props.OfficeLocation = &gcal.EventWorkingLocationPropertiesOfficeLocation{Label: in.OfficeLabel, BuildingId: in.BuildingID, FloorId: in.FloorID, DeskId: in.DeskID}

		summary = "Working from office"
		if in.OfficeLabel != "" {
			summary = in.OfficeLabel
		}
	case "custom":
		props.Type = "customLocation"
		props.CustomLocation = &gcal.EventWorkingLocationPropertiesCustomLocation{Label: in.CustomLabel}
		summary = in.CustomLabel
	}
	event := &gcal.Event{EventType: "workingLocation", WorkingLocationProperties: props, Visibility: "public", Transparency: "transparent"}

	return s.Create(ctx, a, CreateInput{MutationInput: in.MutationInput, CalendarID: in.CalendarID, EventFields: EventFields{Event: event, Summary: &summary, From: in.From, To: in.To, AllDay: true}})
}

type ProposeInput struct {
	registry.AccountInput
	RequestID  string `json:"request_id,omitempty"`
	CalendarID string `json:"calendar_id,omitempty"`
	EventID    string `json:"event_id"`
	Comment    string `json:"comment,omitempty"`
	Decline    bool   `json:"decline,omitempty"`
}

func (in ProposeInput) Validate() error { return nonempty(in.EventID) }

type ProposeResult struct {
	Event           *gcal.Event `json:"event"`
	ProposeURL      string      `json:"propose_url"`
	Declined        bool        `json:"declined"`
	RequiresBrowser bool        `json:"requires_browser"`
}

func (s *Service) ProposeTime(ctx context.Context, a core.Access, in ProposeInput) (ProposeResult, error) {
	out := ProposeResult{RequiresBrowser: true}
	if e := in.Validate(); e != nil {
		return out, e
	}

	c, e := s.client(ctx, a.Account, in.Decline || strings.TrimSpace(in.Comment) != "")
	if e != nil {
		return out, e
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return out, e
	}

	if id == "primary" {
		cal, getErr := c.Calendars.Get("primary").Context(ctx).Do()
		if getErr != nil {
			return out, fmt.Errorf("%w", getErr)
		}

		id = cal.Id
		if id == "" {
			return out, core.E("provider_error", 502, "primary calendar ID is missing")
		}
	}

	if in.Decline || strings.TrimSpace(in.Comment) != "" {
		input := RespondInput{MutationInput: registry.MutationInput{AccountInput: in.AccountInput, RequestID: in.RequestID}, CalendarID: id, EventID: in.EventID, Comment: in.Comment, Status: "declined", SendUpdates: "all"}
		out.Event, e = s.Respond(ctx, a, input)
		out.Declined = e == nil
	} else {
		out.Event, e = c.Events.Get(id, in.EventID).Context(ctx).Do()
	}

	if e != nil {
		return out, fmt.Errorf("%w", e)
	}
	out.ProposeURL = "https://calendar.google.com/calendar/u/0/r/proposetime/" + base64.StdEncoding.EncodeToString([]byte(in.EventID+" "+id))

	return out, nil
}

type Conflict struct {
	Start     string   `json:"start"`
	End       string   `json:"end"`
	Calendars []string `json:"calendars"`
}
type ConflictsResult struct {
	Conflicts []Conflict `json:"conflicts"`
	Complete  bool       `json:"complete"`
}

func (s *Service) Conflicts(ctx context.Context, a core.Access, in EventsInput) (ConflictsResult, error) {
	out := ConflictsResult{Conflicts: []Conflict{}}
	if e := in.Validate(); e != nil {
		return out, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	ids := in.CalendarIDs
	if in.CalendarID != "" {
		ids = []string{in.CalendarID}
	}

	if in.AllCalendars || len(ids) == 0 {
		p, calendarPagesErr := calendarPages(ctx, c, ListInput{AllPages: true})
		if calendarPagesErr != nil {
			return out, calendarPagesErr
		}
		ids = nil

		for _, v := range p.Items {
			if v != nil {
				ids = append(ids, v.Id)
			}
		}
	}

	if len(ids) < 2 {
		return out, invalid("conflicts requires at least two calendars")
	}

	if len(ids) > 50 {
		return out, invalid("query at most 50 calendars per conflict request")
	}

	loc, e := location(ctx, c, "primary", in.Timezone)
	if e != nil {
		return out, e
	}

	if in.From == "" && in.To == "" && !in.Today && !in.Tomorrow && !in.Week && in.Days == 0 {
		in.Today = true
	}

	from, to, e := s.window(in, loc)
	if e != nil {
		return out, e
	}

	if from == "" || to == "" {
		return out, invalid("conflicts requires a bounded time range")
	}

	response, e := s.FreeBusy(ctx, a, FreeBusyInput{AccountInput: in.AccountInput, CalendarIDs: ids, From: from, To: to, Timezone: loc.String()})
	if e != nil {
		return out, e
	}
	type interval struct {
		id         string
		start, end time.Time
	}
	intervals := []interval{}

	for id, cal := range response.Calendars {
		if len(cal.Errors) > 0 {
			return out, core.E("provider_error", 502, "Google could not return free/busy for every calendar")
		}

		for _, busy := range cal.Busy {
			if busy == nil {
				continue
			}

			start, e := time.Parse(time.RFC3339, busy.Start)
			if e != nil {
				return out, core.E("provider_error", 502, "invalid busy interval")
			}

			end, e := time.Parse(time.RFC3339, busy.End)
			if e != nil || !start.Before(end) {
				return out, core.E("provider_error", 502, "invalid busy interval")
			}
			intervals = append(intervals, interval{id, start, end})
		}
	}

	if len(response.Calendars) != len(ids) {
		return out, core.E("provider_error", 502, "incomplete free/busy response")
	}

	sort.Slice(intervals, func(i, j int) bool { return intervals[i].start.Before(intervals[j].start) })

	for i, a := range intervals {
		for _, b := range intervals[i+1:] {
			if !b.start.Before(a.end) {
				break
			}

			if a.id == b.id {
				continue
			}

			start, end := b.start, a.end
			if b.end.Before(end) {
				end = b.end
			}
			ids := []string{a.id, b.id}
			sort.Strings(ids)

			out.Conflicts = append(out.Conflicts, Conflict{Start: start.Format(time.RFC3339), End: end.Format(time.RFC3339), Calendars: ids})
			if len(out.Conflicts) > 100000 {
				return out, core.E("result_too_large", 413, "narrow the conflict time range")
			}
		}
	}
	out.Complete = true

	return out, nil
}

func (s *Service) Users(ctx context.Context, a core.Access, in ListInput) (registry.Page[*people.Person], error) {
	out := registry.Page[*people.Person]{Items: []*people.Person{}}

	client, e := s.Accounts.Client(a.Account, people.DirectoryReadonlyScope)
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(client)}
	if s.PeopleEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.PeopleEndpoint))
	}

	c, e := people.NewService(ctx, opts...)
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}

	n, e := bounded(in.Max, 100, 1000)
	if e != nil {
		return out, e
	}
	token := in.Page

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a directory page token")
		}
		seen[token] = true

		p, e := c.People.ListDirectoryPeople().Sources("DIRECTORY_SOURCE_TYPE_DOMAIN_PROFILE").ReadMask("names,emailAddresses").PageSize(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		out.Items = append(out.Items, p.People...)
		out.NextPageToken = p.NextPageToken

		out.Complete = p.NextPageToken == ""
		if !in.AllPages || out.Complete {
			if in.FailEmpty && len(out.Items) == 0 {
				return out, core.E("not_found", 404, "no directory users found")
			}

			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated directory queries")
		}
		token = p.NextPageToken
	}
}

func (s *Service) registerExtras(r *registry.Registry, d func(string, string, string) registry.Descriptor) error {
	proposal := d("calendar.propose-time", "read", "Return a browser proposal URL; declining or adding a comment requires write permission and request_id.")
	proposal.MutatesProvider = true
	proposal.Resolve = func(raw json.RawMessage) (string, string, error) {
		var in ProposeInput
		if err := strictjson.Decode(raw, &in); err != nil {
			return "", "", invalid("invalid proposal input")
		}

		if err := in.Validate(); err != nil {
			return "", "", err
		}

		effect := "read"
		if in.Decline || strings.TrimSpace(in.Comment) != "" {
			effect = "write"
		}

		return "calendar", effect, nil
	}
	proposal.Preflight = func(ctx context.Context, a core.Access) error {
		_, err := s.client(ctx, a.Account, !strings.HasSuffix(a.Capability, ".read"))
		return err
	}
	users := d("calendar.users", "read", "Read Workspace directory names and email addresses.")
	users.Preflight = func(ctx context.Context, a core.Access) error {
		_, e := s.Accounts.Client(a.Account, people.DirectoryReadonlyScope)
		return wrapErr(e)
	}

	for _, f := range []func() error{
		func() error {
			return registry.Add(r, d("calendar.focus-time", "write", "Create focus time with explicit invitation-decline and chat settings."), s.FocusTime)
		},
		func() error {
			return registry.Add(r, d("calendar.out-of-office", "write", "Create out-of-office time with explicit invitation-decline settings."), s.OutOfOffice)
		},
		func() error {
			return registry.Add(r, d("calendar.working-location", "write", "Create all-day working-location entries with an exclusive end date."), s.WorkingLocation)
		},
		func() error {
			return registry.Add(r, proposal, s.ProposeTime)
		},
		func() error {
			return registry.Add(r, d("calendar.conflicts", "read", "Find cross-calendar busy overlaps; fail if any calendar is unavailable."), s.Conflicts)
		},
		func() error { return registry.Add(r, users, s.Users) },
	} {
		if e := f(); e != nil {
			return e
		}
	}

	return nil
}
