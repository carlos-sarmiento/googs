package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	gcal "google.golang.org/api/calendar/v3"
	"google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/zoom"
)

type ZoomClient interface {
	CreateMeeting(context.Context, string, zoom.CreateMeetingRequest) (*zoom.Meeting, error)
	DeleteMeeting(context.Context, string) error
}

func (s *Service) zoomClient(a core.Access) (ZoomClient, error) {
	c := s.Zoom[a.Account.Alias]
	if c == nil {
		return nil, core.E("configuration_required", 503, "Zoom is not configured for this Google account")
	}

	return c, nil
}

func finishZoomResult(event *gcal.Event, err error, include bool) (*gcal.Event, error) {
	redactEventZoomURLs(event, include)
	return event, err
}

// A rejected Calendar write can be compensated; an ambiguous transport/server
// failure may have committed, so retain its meeting and report reconciliation.
func rollbackZoom(ctx context.Context, c ZoomClient, id string, cause error) error {
	var provider *googleapi.Error
	var before *core.BeforeEffectError

	provenBefore := errors.As(cause, &before)
	if !provenBefore && (!errors.As(cause, &provider) || provider.Code >= 500 || provider.Code == 408 || provider.Code == 429) {
		return core.E("outcome_unknown", 502, "Calendar write outcome is unknown; Zoom meeting "+id+" retained for reconciliation")
	}

	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	if err := c.DeleteMeeting(cleanup, id); err != nil {
		return core.E("partial_effect", 502, "Calendar write rejected and Zoom rollback failed; reconcile meeting "+id)
	}

	status := 502
	if provider != nil {
		status = provider.Code
	}

	return core.E("provider_error", status, "Calendar write rejected; new Zoom meeting removed")
}

func (s *Service) Create(ctx context.Context, a core.Access, in CreateInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if !in.WithZoom {
		v, e := s.create(ctx, a, in)
		return finishZoomResult(v, e, in.IncludePasswords)
	}

	client, e := s.zoomClient(a)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	event, e := fields(in.EventFields, in.RequestID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if eventHasConferenceLink(event) || event.ConferenceData != nil {
		return nil, core.BeforeEffect(invalid("with_zoom conflicts with existing conference data"))
	}
	// Resolve the Google account and calendar before creating an external meeting.
	google, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if _, e = s.resolve(ctx, google, a.Account, in.CalendarID); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if e = s.enrichPlace(ctx, in.EventFields, event); e != nil {
		return nil, core.BeforeEffect(e)
	}

	meeting, e := client.CreateMeeting(ctx, "me", zoomMeetingRequestFromEvent(event))
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	id := zoomMeetingID(meeting)
	if id == "" || meeting.JoinURL == "" {
		return nil, core.E("outcome_unknown", 502, "Zoom creation returned incomplete meeting metadata")
	}
	desc := applyZoomDescriptionBlock(event.Description, buildZoomDescriptionBlock(meeting))
	in.WithZoom = false
	in.Description = &desc

	v, e := s.create(ctx, a, in)
	if e != nil {
		return nil, rollbackZoom(ctx, client, id, e)
	}

	return finishZoomResult(v, nil, in.IncludePasswords)
}

func (s *Service) Update(ctx context.Context, a core.Access, in UpdateInput) (*gcal.Event, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if !in.WithZoom && !in.RegenerateZoom && !in.RemoveZoom {
		v, e := s.update(ctx, a, in)
		return finishZoomResult(v, e, in.IncludePasswords)
	}

	target, existing, e := s.zoomUpdateTarget(ctx, a, in)
	if e != nil {
		return nil, e
	}
	in.IfMatch = existing.Etag

	patch, e := fields(in.EventFields, in.RequestID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if (in.WithZoom || in.RegenerateZoom) && (patch.ConferenceData != nil || patch.HangoutLink != "") {
		return nil, core.BeforeEffect(invalid("Zoom creation conflicts with supplied conference data"))
	}

	if e = s.enrichPlace(ctx, in.EventFields, patch); e != nil {
		return nil, core.BeforeEffect(e)
	}

	provider := eventConferenceProvider(existing)
	if in.WithZoom && provider != "" && provider != conferenceProviderZoom {
		return nil, core.BeforeEffect(invalid("event already has a different conference; remove it before with_zoom"))
	}
	oldID, _ := extractZoomMeetingID(existing)
	var client ZoomClient
	var createdID string

	if in.WithZoom && provider == conferenceProviderZoom {
		if in.Description != nil || patch.Description != "" || forceSendsField(patch, "Description") {
			desc := applyZoomDescriptionBlock(descriptionForPatch(existing, patch), zoomDescriptionBlockRE.FindString(existing.Description))
			in.Description = &desc
			patch.Description = desc
		}

		encoded, err := json.Marshal(patch)
		if err != nil {
			return nil, core.BeforeEffect(err)
		}

		if string(encoded) == "{}" && in.AddAttendee == "" {
			return finishZoomResult(existing, nil, in.IncludePasswords)
		}
		// Existing conference is preserved; regular fields still follow ETag rules.
		in.WithZoom = false
		v, updateErr := s.update(ctx, a, in)

		return finishZoomResult(v, updateErr, in.IncludePasswords)
	}

	if !in.RemoveZoom || oldID != "" {
		client, e = s.zoomClient(a)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
	}

	desc := descriptionForPatch(existing, patch)
	if in.RemoveZoom {
		desc = applyZoomDescriptionBlock(desc, "")

		if isZoomConferenceData(existing.ConferenceData) {
			patch.ConferenceData = nil
			patch.NullFields = append(patch.NullFields, "ConferenceData")
		}
	} else {
		merged := *existing
		if target.Instance != nil && in.Scope == "future" {
			merged.Start, merged.End = target.Instance.Start, target.Instance.End
		}

		if patch.Start != nil {
			merged.Start = patch.Start
		}

		if patch.End != nil {
			merged.End = patch.End
		}

		if in.Summary != nil || patch.Summary != "" {
			merged.Summary = patch.Summary
		}
		merged.Description = removeZoomDescriptionBlock(desc)

		meeting, err := client.CreateMeeting(ctx, "me", zoomMeetingRequestFromEvent(&merged))
		if err != nil {
			return nil, fmt.Errorf("%w", err)
		}

		createdID = zoomMeetingID(meeting)
		if createdID == "" || meeting.JoinURL == "" {
			return nil, core.E("outcome_unknown", 502, "Zoom creation returned incomplete meeting metadata")
		}
		desc = applyZoomDescriptionBlock(desc, buildZoomDescriptionBlock(meeting))

		if existing.ConferenceData != nil {
			patch.ConferenceData = nil
			patch.NullFields = append(patch.NullFields, "ConferenceData")
		}
	}
	in.WithZoom, in.RegenerateZoom, in.RemoveZoom = false, false, false
	in.Event = patch
	in.Description = &desc

	v, e := s.update(ctx, a, in)
	if e != nil {
		if createdID != "" {
			return nil, rollbackZoom(ctx, client, createdID, e)
		}

		return nil, e
	}
	// Other instances/earlier recurrence history still reference the old meeting.
	if oldID != "" && oldID != createdID && (in.Scope == "all" || in.Scope == "" && existing.RecurringEventId == "") {
		if e = client.DeleteMeeting(ctx, oldID); e != nil {
			return finishZoomResult(v, core.E("partial_effect", 502, "Calendar updated but old Zoom meeting "+oldID+" could not be removed"), in.IncludePasswords)
		}
	}

	return finishZoomResult(v, nil, in.IncludePasswords)
}

// zoomUpdateTarget loads the event a Zoom-aware update applies to and checks
// its ETag before any change is made.
func (s *Service) zoomUpdateTarget(ctx context.Context, a core.Access, in UpdateInput) (target recurrenceTarget, existing *gcal.Event, e error) {
	google, e := s.client(ctx, a.Account, true)
	if e != nil {
		return recurrenceTarget{}, nil, core.BeforeEffect(e)
	}

	calendarID, e := s.resolve(ctx, google, a.Account, in.CalendarID)
	if e != nil {
		return recurrenceTarget{}, nil, core.BeforeEffect(e)
	}

	target, e = recurrenceResolve(ctx, google, calendarID, in.EventID, in.Scope, in.OriginalStart)
	if e != nil {
		return recurrenceTarget{}, nil, core.BeforeEffect(e)
	}

	existing = target.Parent
	if in.Scope != "future" || existing == nil {
		existing, e = google.Events.Get(calendarID, target.ID).Context(ctx).Do()
		if e != nil {
			return recurrenceTarget{}, nil, core.BeforeEffect(e)
		}
	}

	if existing.Etag == "" {
		return recurrenceTarget{}, nil, core.BeforeEffect(core.E("provider_error", 502, "event etag missing"))
	}

	if in.IfMatch != "" && in.IfMatch != existing.Etag {
		return recurrenceTarget{}, nil, core.BeforeEffect(core.E("conflict", 409, "event has changed"))
	}

	return target, existing, nil
}
