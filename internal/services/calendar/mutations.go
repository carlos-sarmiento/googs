package calendar

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	gcal "google.golang.org/api/calendar/v3"
	"google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/timeparse"
)

type EventFields struct {
	ExtendedFields
	WithZoom           bool                  `json:"with_zoom,omitempty"`
	RegenerateZoom     bool                  `json:"regenerate_zoom,omitempty"`
	RemoveZoom         bool                  `json:"remove_zoom,omitempty"`
	IncludePasswords   bool                  `json:"include_passwords,omitempty"`
	Event              *gcal.Event           `json:"event,omitempty"`
	Summary            *string               `json:"summary,omitempty"`
	Description        *string               `json:"description,omitempty"`
	Location           *string               `json:"location,omitempty"`
	Start              string                `json:"start,omitempty"`
	End                string                `json:"end,omitempty"`
	From               string                `json:"from,omitempty"`
	To                 string                `json:"to,omitempty"`
	AllDay             bool                  `json:"all_day,omitempty"`
	Timezone           string                `json:"timezone,omitempty"`
	StartTimezone      string                `json:"start_timezone,omitempty"`
	EndTimezone        string                `json:"end_timezone,omitempty"`
	Attendees          *string               `json:"attendees,omitempty"`
	AddAttendee        string                `json:"add_attendee,omitempty"`
	Recurrence         []string              `json:"recurrence,omitempty"`
	Status             string                `json:"status,omitempty"`
	Transparency       string                `json:"transparency,omitempty"`
	Visibility         string                `json:"visibility,omitempty"`
	EventColor         string                `json:"event_color,omitempty"`
	EventType          string                `json:"event_type,omitempty"`
	NoReminders        bool                  `json:"no_reminders,omitempty"`
	Reminders          []*gcal.EventReminder `json:"reminders,omitempty"`
	WithMeet           bool                  `json:"with_meet,omitempty"`
	RegenerateMeet     bool                  `json:"regenerate_meet,omitempty"`
	GuestsCanModify    *bool                 `json:"guests_can_modify,omitempty"`
	GuestsCanInvite    *bool                 `json:"guests_can_invite,omitempty"`
	GuestsCanSeeOthers *bool                 `json:"guests_can_see_others,omitempty"`
	PrivateProperties  map[string]string     `json:"private_properties,omitempty"`
	SharedProperties   map[string]string     `json:"shared_properties,omitempty"`
}

func (in EventFields) Validate() error {
	zoomChoices := 0

	for _, selected := range []bool{in.WithZoom, in.RegenerateZoom, in.RemoveZoom} {
		if selected {
			zoomChoices++
		}
	}

	if zoomChoices > 1 || zoomChoices > 0 && (in.WithMeet || in.RegenerateMeet) {
		return invalid("Zoom and Meet conference changes are mutually exclusive")
	}

	if in.WithMeet && in.RegenerateMeet {
		return invalid("with_meet conflicts with regenerate_meet")
	}

	if in.AddAttendee != "" && (in.Attendees != nil || in.Event != nil && in.Event.Attendees != nil) {
		return invalid("add_attendee conflicts with replacement attendees")
	}

	if _, e := parseAttendees(in.AddAttendee); e != nil {
		return e
	}

	if in.Attendees != nil {
		if _, e := parseAttendees(*in.Attendees); e != nil {
			return e
		}
	}

	if in.Start != "" && in.From != "" && in.Start != in.From {
		return invalid("start conflicts with from")
	}

	if in.End != "" && in.To != "" && in.End != in.To {
		return invalid("end conflicts with to")
	}

	if in.Status != "" && in.Status != "confirmed" && in.Status != "tentative" && in.Status != "cancelled" {
		return invalid("invalid event status")
	}

	if in.Transparency != "" && in.Transparency != "opaque" && in.Transparency != "transparent" && in.Transparency != "busy" && in.Transparency != "free" {
		return invalid("invalid transparency")
	}

	if in.NoReminders && len(in.Reminders) > 0 {
		return invalid("no_reminders conflicts with reminders")
	}

	for _, zone := range []string{in.Timezone, in.StartTimezone, in.EndTimezone} {
		if zone != "" {
			if _, e := time.LoadLocation(zone); e != nil {
				return invalid("unknown timezone")
			}
		}
	}

	return nil
}

type CreateInput struct {
	registry.MutationInput
	CalendarID string `json:"calendar_id,omitempty"`
	EventFields
	SendUpdates string `json:"send_updates,omitempty"`
}

func (in CreateInput) Validate() error {
	if in.RegenerateZoom || in.RemoveZoom {
		return invalid("create supports with_zoom only")
	}

	if in.AddAttendee != "" {
		return invalid("create uses attendees, not add_attendee")
	}

	if e := in.EventFields.Validate(); e != nil {
		return e
	}

	if e := sendMode(in.SendUpdates); e != nil {
		return e
	}

	if in.Event == nil && (in.Summary == nil || in.From == "" && in.Start == "" || in.To == "" && in.End == "") {
		return invalid("create requires summary, start and end, or a full event")
	}

	event, e := fields(in.EventFields, in.RequestID)
	if e != nil {
		return e
	}

	if event.Start == nil || event.End == nil {
		return invalid("event start and end are required")
	}
	// Google expands timed recurrence in a named time zone; an RFC3339 offset
	// alone is insufficient. Validate before Create can provision a Zoom meeting.
	if len(event.Recurrence) > 0 && (event.Start.DateTime != "" && event.Start.TimeZone == "" || event.End.DateTime != "" && event.End.TimeZone == "") {
		return invalid("recurring timed events require timezone or both start_timezone and end_timezone")
	}

	return nil
}

type UpdateInput struct {
	CreateInput
	EventID       string `json:"event_id"`
	IfMatch       string `json:"if_match,omitempty"`
	Scope         string `json:"scope,omitempty"`
	OriginalStart string `json:"original_start,omitempty"`
}

func (in UpdateInput) Validate() error {
	if e := validateScope(in.Scope, in.OriginalStart); e != nil {
		return e
	}

	if e := nonempty(in.EventID); e != nil {
		return e
	}

	if e := in.EventFields.Validate(); e != nil {
		return e
	}

	if e := sendMode(in.SendUpdates); e != nil {
		return e
	}
	_, e := fields(in.EventFields, in.RequestID)

	return e
}

type DeleteInput struct {
	Scope         string `json:"scope,omitempty"`
	OriginalStart string `json:"original_start,omitempty"`
	registry.MutationInput
	CalendarID  string `json:"calendar_id,omitempty"`
	EventID     string `json:"event_id"`
	SendUpdates string `json:"send_updates,omitempty"`
}

func (in DeleteInput) Validate() error {
	if e := validateScope(in.Scope, in.OriginalStart); e != nil {
		return e
	}

	if e := nonempty(in.EventID); e != nil {
		return e
	}

	return sendMode(in.SendUpdates)
}

type MoveInput struct {
	DeleteInput
	DestinationCalendarID string `json:"destination_calendar_id"`
}

func (in MoveInput) Validate() error {
	if in.Scope != "" || in.OriginalStart != "" {
		return invalid("move requires an exact event ID and does not accept recurrence scope")
	}

	if e := in.DeleteInput.Validate(); e != nil {
		return e
	}

	return nonempty(in.DestinationCalendarID)
}

type RespondInput struct {
	registry.MutationInput
	CalendarID  string `json:"calendar_id,omitempty"`
	EventID     string `json:"event_id"`
	Status      string `json:"status"`
	Comment     string `json:"comment,omitempty"`
	SendUpdates string `json:"send_updates,omitempty"`
}

func (in RespondInput) Validate() error {
	if e := sendMode(in.SendUpdates); e != nil {
		return e
	}

	if e := nonempty(in.EventID); e != nil {
		return e
	}

	switch in.Status {
	case "accepted", "declined", "tentative", "needsAction":
		return nil
	}

	return invalid("invalid response status")
}

type Deleted struct {
	Deleted bool `json:"deleted"`
}

func sendMode(s string) error {
	switch s {
	case "", "all", "externalOnly", "none":
		return nil
	}

	return invalid("send_updates must be all, externalOnly, or none")
}

func eventTime(value, zone string, allDay bool) (*gcal.EventDateTime, error) {
	if allDay {
		if _, e := timeparse.ParseDate(value); e != nil {
			return nil, invalid("all-day times must be YYYY-MM-DD")
		}

		return &gcal.EventDateTime{Date: value}, nil
	}
	loc := time.UTC

	if zone != "" {
		var e error

		loc, e = time.LoadLocation(zone)
		if e != nil {
			return nil, invalid("unknown timezone")
		}
	}

	v, e := timeparse.ParseDateTimeOrDate(value, loc)
	if e != nil || !v.HasTime {
		return nil, invalid("timed events require a valid date and time")
	}

	return &gcal.EventDateTime{DateTime: v.Time.Format(time.RFC3339), TimeZone: zone}, nil
}

func fields(in EventFields, requestID string) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	event := &gcal.Event{}
	if in.Event != nil {
		*event = *in.Event

		event.ForceSendFields = append([]string{}, in.Event.ForceSendFields...)
		if in.Event.ExtendedProperties != nil {
			props := *in.Event.ExtendedProperties
			props.Private = maps.Clone(props.Private)
			props.Shared = maps.Clone(props.Shared)
			event.ExtendedProperties = &props
		}
	}
	set := func(key string, value *string, dst *string) {
		if value != nil {
			*dst = *value
			if *value == "" {
				event.ForceSendFields = append(event.ForceSendFields, key)
			}
		}
	}
	set("Summary", in.Summary, &event.Summary)
	set("Description", in.Description, &event.Description)
	set("Location", in.Location, &event.Location)

	start, end := in.From, in.To
	if in.Start != "" {
		start = in.Start
	}

	if in.End != "" {
		end = in.End
	}

	startZone, endZone := in.StartTimezone, in.EndTimezone
	if startZone == "" {
		startZone = in.Timezone
	}

	if endZone == "" {
		endZone = in.Timezone
	}

	var e error
	if start != "" {
		event.Start, e = eventTime(start, startZone, in.AllDay)
		if e != nil {
			return nil, e
		}
	}

	if end != "" {
		event.End, e = eventTime(end, endZone, in.AllDay)
		if e != nil {
			return nil, e
		}
	}

	if event.Start != nil && event.End != nil {
		if (event.Start.Date != "") != (event.End.Date != "") {
			return nil, invalid("start and end must both be all-day or timed")
		}

		if event.Start.Date != "" {
			if event.Start.Date >= event.End.Date {
				return nil, invalid("all-day end date must be exclusive and after start")
			}
		} else {
			a, parseErr := time.Parse(time.RFC3339, event.Start.DateTime)
			if parseErr != nil {
				return nil, invalid("invalid event start")
			}

			b, parseErr := time.Parse(time.RFC3339, event.End.DateTime)
			if parseErr != nil || !a.Before(b) {
				return nil, invalid("event end must be after start")
			}
		}
	}

	if in.Attendees != nil {
		event.Attendees, e = parseAttendees(*in.Attendees)
		if e != nil {
			return nil, e
		}

		event.ForceSendFields = append(event.ForceSendFields, "Attendees")
	}

	if in.Recurrence != nil {
		event.Recurrence = in.Recurrence
		event.ForceSendFields = append(event.ForceSendFields, "Recurrence")
	}

	if in.Status != "" {
		event.Status = in.Status
	}

	if in.Visibility != "" {
		event.Visibility = in.Visibility
	}

	if in.Transparency != "" {
		event.Transparency = in.Transparency
		if event.Transparency == "busy" {
			event.Transparency = "opaque"
		}

		if event.Transparency == "free" {
			event.Transparency = "transparent"
		}
	}

	if in.EventColor != "" {
		event.ColorId = in.EventColor
	}

	if in.EventType != "" {
		event.EventType = in.EventType
	}

	if in.NoReminders || in.Reminders != nil {
		event.Reminders = &gcal.EventReminders{UseDefault: false, Overrides: in.Reminders, ForceSendFields: []string{"UseDefault", "Overrides"}}
	}

	if in.GuestsCanModify != nil {
		event.GuestsCanModify = *in.GuestsCanModify
		event.ForceSendFields = append(event.ForceSendFields, "GuestsCanModify")
	}

	if in.GuestsCanInvite != nil {
		event.GuestsCanInviteOthers = in.GuestsCanInvite
	}

	if in.GuestsCanSeeOthers != nil {
		event.GuestsCanSeeOtherGuests = in.GuestsCanSeeOthers
	}

	if in.PrivateProperties != nil || in.SharedProperties != nil {
		event.ExtendedProperties = &gcal.EventExtendedProperties{Private: in.PrivateProperties, Shared: in.SharedProperties}
	}

	if in.WithMeet || in.RegenerateMeet {
		event.ConferenceData = &gcal.ConferenceData{CreateRequest: &gcal.CreateConferenceRequest{RequestId: requestID, ConferenceSolutionKey: &gcal.ConferenceSolutionKey{Type: "hangoutsMeet"}}}
	}

	if e := in.extended(event); e != nil {
		return nil, e
	}

	return event, nil
}

func (s *Service) create(ctx context.Context, a core.Access, in CreateInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	event, e := fields(in.EventFields, in.RequestID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if event.Start == nil || event.End == nil {
		return nil, invalid("event start and end are required")
	}

	if enrichPlaceErr := s.enrichPlace(ctx, in.EventFields, event); enrichPlaceErr != nil {
		return nil, enrichPlaceErr
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	call := c.Events.Insert(id, event).SupportsAttachments(true).ConferenceDataVersion(1).Context(ctx)
	if in.SendUpdates != "" {
		call.SendUpdates(in.SendUpdates)
	}

	return wrapResult(call.Do())
}

func (s *Service) update(ctx context.Context, a core.Access, in UpdateInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	event, e := fields(in.EventFields, in.RequestID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if enrichPlaceErr := s.enrichPlace(ctx, in.EventFields, event); enrichPlaceErr != nil {
		return nil, enrichPlaceErr
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	target, e := recurrenceResolve(ctx, c, id, in.EventID, in.Scope, in.OriginalStart)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.WithMeet {
		existing := target.Parent
		if in.Scope != "future" || existing == nil {
			existing, e = c.Events.Get(id, target.ID).Context(ctx).Do()
			if e != nil {
				return nil, core.BeforeEffect(e)
			}
		}

		if existing.Etag == "" {
			return nil, core.BeforeEffect(core.E("provider_error", 502, "event etag missing"))
		}

		if in.IfMatch != "" && in.IfMatch != existing.Etag {
			return nil, core.BeforeEffect(core.E("conflict", 409, "event has changed"))
		}

		in.IfMatch = existing.Etag
		if existing.HangoutLink != "" || existing.ConferenceData != nil && (existing.ConferenceData.ConferenceId != "" || len(existing.ConferenceData.EntryPoints) > 0) {
			event.ConferenceData = nil
		}
	}

	if in.Scope == "future" {
		if in.AddAttendee != "" {
			return nil, core.BeforeEffect(invalid("future attendee additions must use explicit attendees"))
		}

		return s.updateFuture(ctx, c, id, in, event, target)
	}
	in.EventID = target.ID

	etag := in.IfMatch
	if in.AddAttendee != "" {
		old, e := c.Events.Get(id, in.EventID).Context(ctx).Do()
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		if old.AttendeesOmitted {
			return nil, core.BeforeEffect(core.E("provider_error", 502, "cannot merge an incomplete attendee list"))
		}

		if etag != "" && etag != old.Etag {
			return nil, core.BeforeEffect(core.E("conflict", 409, "event has changed"))
		}

		etag = old.Etag
		if etag == "" {
			return nil, core.BeforeEffect(core.E("provider_error", 502, "event etag missing"))
		}

		if in.Attendees == nil {
			event.Attendees = old.Attendees
		}
		seen := map[string]bool{}

		for _, v := range event.Attendees {
			if v != nil {
				seen[strings.ToLower(v.Email)] = true
			}
		}

		additions, e := parseAttendees(in.AddAttendee)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		for _, attendee := range additions {
			key := strings.ToLower(attendee.Email)
			if !seen[key] {
				attendee.ResponseStatus = "needsAction"
				event.Attendees = append(event.Attendees, attendee)
				seen[key] = true
			}
		}
	}

	call := c.Events.Patch(id, in.EventID, event).SupportsAttachments(true).ConferenceDataVersion(1).Context(ctx)
	if in.SendUpdates != "" {
		call.SendUpdates(in.SendUpdates)
	}

	if etag != "" {
		call.Header().Set("If-Match", etag)
	}
	result, err := call.Do()

	return result, firstGuardedWriteError(err, etag != "")
}

func (s *Service) Delete(ctx context.Context, a core.Access, in DeleteInput) (Deleted, error) {
	if in.Scope == "" {
		in.Scope = "all"
	}

	if e := in.Validate(); e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	return s.deleteScoped(ctx, c, id, in)
}

func (s *Service) Move(ctx context.Context, a core.Access, in MoveInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	destination, e := s.resolve(ctx, c, a.Account, in.DestinationCalendarID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if strings.EqualFold(id, destination) {
		return nil, core.BeforeEffect(invalid("destination calendar must differ from source calendar"))
	}

	call := c.Events.Move(id, in.EventID, destination).Context(ctx)
	if in.SendUpdates != "" {
		call.SendUpdates(in.SendUpdates)
	}

	return wrapResult(call.Do())
}

func (s *Service) Respond(ctx context.Context, a core.Access, in RespondInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	old, e := c.Events.Get(id, in.EventID).Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if old.AttendeesOmitted {
		return nil, core.BeforeEffect(core.E("provider_error", 502, "cannot replace an incomplete attendee list"))
	}
	found := false

	for _, attendee := range old.Attendees {
		if attendee != nil && attendee.Self {
			if attendee.Organizer {
				return nil, invalid("organizer cannot RSVP to own event")
			}
			attendee.ResponseStatus = in.Status
			attendee.Comment = in.Comment
			attendee.ForceSendFields = append(attendee.ForceSendFields, "Comment")
			found = true
		}
	}

	if !found {
		return nil, invalid("authenticated account is not an attendee")
	}

	if old.Etag == "" {
		return nil, core.BeforeEffect(core.E("provider_error", 502, "event etag missing"))
	}

	call := c.Events.Patch(id, in.EventID, &gcal.Event{Attendees: old.Attendees}).Context(ctx)
	if in.SendUpdates != "" {
		call.SendUpdates(in.SendUpdates)
	}

	call.Header().Set("If-Match", old.Etag)
	result, err := call.Do()

	return result, firstGuardedWriteError(err, true)
}

// firstGuardedWriteError applies only before this Calendar workflow has made any
// provider changes. A structured 412 rejects the guarded request without effect;
// later failures after series creation or external meeting creation stay uncertain.
func firstGuardedWriteError(err error, guarded bool) error {
	var provider *googleapi.Error
	if guarded && errors.As(err, &provider) && provider.Code == http.StatusPreconditionFailed {
		return core.BeforeEffect(core.E("conflict", 409, "event has changed"))
	}

	return err
}

type CalendarMutationInput struct {
	registry.MutationInput
	CalendarID  string  `json:"calendar_id,omitempty"`
	Summary     *string `json:"summary,omitempty"`
	Description *string `json:"description,omitempty"`
	Location    *string `json:"location,omitempty"`
	Timezone    *string `json:"timezone,omitempty"`
}

func (in CalendarMutationInput) Validate() error {
	if in.Timezone != nil {
		if _, e := time.LoadLocation(*in.Timezone); e != nil {
			return invalid("invalid timezone")
		}
	}

	return nil
}

func calendarBody(in CalendarMutationInput) *gcal.Calendar {
	p := &gcal.Calendar{}
	for _, v := range []struct {
		name   string
		input  *string
		output *string
	}{{"Summary", in.Summary, &p.Summary}, {"Description", in.Description, &p.Description}, {"Location", in.Location, &p.Location}, {"TimeZone", in.Timezone, &p.TimeZone}} {
		if v.input != nil {
			*v.output = *v.input
			p.ForceSendFields = append(p.ForceSendFields, v.name)
		}
	}

	return p
}

func (s *Service) CreateCalendar(ctx context.Context, a core.Access, in CalendarMutationInput) (*gcal.Calendar, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.Summary == nil || strings.TrimSpace(*in.Summary) == "" {
		return nil, invalid("summary is required")
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	return wrapResult(c.Calendars.Insert(calendarBody(in)).Context(ctx).Do())
}

func (s *Service) UpdateCalendar(ctx context.Context, a core.Access, in CalendarMutationInput) (*gcal.Calendar, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	return wrapResult(c.Calendars.Patch(id, calendarBody(in)).Context(ctx).Do())
}

func (s *Service) DeleteCalendar(ctx context.Context, a core.Access, in CalendarMutationInput) (Deleted, error) {
	if e := nonempty(in.CalendarID); e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}
	e = c.Calendars.Delete(id).Context(ctx).Do()

	return Deleted{e == nil}, wrapErr(e)
}

type SubscriptionInput struct {
	registry.MutationInput
	CalendarID string `json:"calendar_id"`
	ColorID    string `json:"color_id,omitempty"`
	Hidden     *bool  `json:"hidden,omitempty"`
	Selected   *bool  `json:"selected,omitempty"`
}

func (in SubscriptionInput) Validate() error { return nonempty(in.CalendarID) }
func (s *Service) Subscribe(ctx context.Context, a core.Access, in SubscriptionInput) (*gcal.CalendarListEntry, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	p := &gcal.CalendarListEntry{Id: in.CalendarID, ColorId: in.ColorID}
	p.Selected = true

	p.ForceSendFields = append(p.ForceSendFields, "Selected")
	if in.Hidden != nil {
		p.Hidden = *in.Hidden
		p.ForceSendFields = append(p.ForceSendFields, "Hidden")
	}

	if in.Selected != nil {
		p.Selected = *in.Selected
		p.ForceSendFields = append(p.ForceSendFields, "Selected")
	}

	return wrapResult(c.CalendarList.Insert(p).Context(ctx).Do())
}

func (s *Service) Unsubscribe(ctx context.Context, a core.Access, in SubscriptionInput) (Deleted, error) {
	if e := in.Validate(); e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}
	e = c.CalendarList.Delete(id).Context(ctx).Do()

	return Deleted{e == nil}, wrapErr(e)
}

func (s *Service) registerMutations(r *registry.Registry, d func(string, string, string) registry.Descriptor) error {
	for _, f := range []func() error{
		func() error {
			return registry.Add(r, d("calendar.create", "write", "Create a timed or all-day event; typed event supports recurrence, attachments, reminders and special event properties."), s.Create)
		},
		func() error {
			return registry.Add(r, d("calendar.update", "write", "Patch one exact event. Empty strings explicitly clear fields; attendee merges use atomic ETag protection."), s.Update)
		},
		func() error {
			return registry.Add(r, d("calendar.delete", "destructive", "Delete one exact event or recurring series ID."), s.Delete)
		},
		func() error {
			return registry.Add(r, d("calendar.move", "write", "Move an event to an exact or uniquely resolved destination calendar."), s.Move)
		},
		func() error {
			return registry.Add(r, d("calendar.respond", "write", "RSVP as the authenticated attendee using an atomic ETag patch."), s.Respond)
		},
		func() error {
			return registry.Add(r, d("calendar.create-calendar", "write", "Create a Google calendar."), s.CreateCalendar)
		},
		func() error {
			return s.registerSettings(r)
		},
		func() error {
			return registry.Add(r, d("calendar.delete-calendar", "destructive", "Delete an exact Google calendar."), s.DeleteCalendar)
		},
		func() error {
			return registry.Add(r, d("calendar.subscribe", "write", "Subscribe to a Google calendar."), s.Subscribe)
		},
		func() error {
			return registry.Add(r, d("calendar.unsubscribe", "destructive", "Remove a calendar subscription."), s.Unsubscribe)
		},
	} {
		if e := f(); e != nil {
			return e
		}
	}

	return nil
}
