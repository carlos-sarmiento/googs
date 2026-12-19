package calendar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func validateScope(scope, original string) error {
	switch scope {
	case "", "all":
		if original != "" {
			return invalid("original_start requires single or future scope")
		}

		return nil
	case "single", "future":
		if original == "" {
			return invalid("original_start is required for single or future scope")
		}

		if strings.Contains(original, "T") {
			if _, e := time.Parse(time.RFC3339Nano, original); e != nil {
				return invalid("original_start must be RFC3339 or YYYY-MM-DD")
			}
		} else {
			if _, e := time.Parse("2006-01-02", original); e != nil {
				return invalid("original_start must be RFC3339 or YYYY-MM-DD")
			}
		}

		return nil
	}

	return invalid("scope must be all, single, or future")
}

func sameStart(v *gcal.EventDateTime, original string) bool {
	if v == nil {
		return false
	}

	if v.Date != "" {
		return v.Date == original
	}

	a, e := time.Parse(time.RFC3339Nano, v.DateTime)
	if e != nil {
		return false
	}
	b, e := time.Parse(time.RFC3339Nano, original)

	return e == nil && a.Equal(b)
}

type recurrenceTarget struct {
	Parent   *gcal.Event
	Instance *gcal.Event
	ID       string
}

func recurrenceResolve(ctx context.Context, c *gcal.Service, calendarID, eventID, scope, original string) (recurrenceTarget, error) {
	out := recurrenceTarget{ID: eventID}
	if scope == "" {
		return out, nil
	}

	event, e := c.Events.Get(calendarID, eventID).Context(ctx).Do()
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}

	parent := event
	if event.RecurringEventId != "" {
		parent, e = c.Events.Get(calendarID, event.RecurringEventId).Context(ctx).Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}
	}

	if scope == "all" {
		out.ID = parent.Id
		if out.ID == "" {
			return out, core.E("provider_error", 502, "event ID missing")
		}
		out.Parent = parent

		return out, nil
	}

	if len(parent.Recurrence) == 0 {
		return out, invalid("event is not a recurring series")
	}

	if parent.Id == "" {
		return out, core.E("provider_error", 502, "series ID missing")
	}
	out.Parent = parent
	// OriginalStart finds moved exceptions too; filtering only by current start
	// time would miss an instance moved outside its original one-minute window.
	token := ""

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated an instance page token")
		}
		seen[token] = true

		p, e := c.Events.Instances(calendarID, parent.Id).OriginalStart(original).ShowDeleted(false).MaxResults(2500).PageToken(token).Context(ctx).Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		for _, v := range p.Items {
			if v != nil && sameStart(v.OriginalStartTime, original) {
				if out.Instance != nil && out.Instance.Id != v.Id {
					return out, core.E("conflict", 409, "multiple instances share the original start")
				}
				out.Instance = v
				out.ID = v.Id
			}
		}

		if p.NextPageToken == "" {
			break
		}
		token = p.NextPageToken
	}

	if out.Instance == nil || out.ID == "" {
		return out, core.E("not_found", 404, "recurring instance not found")
	}

	return out, nil
}

func truncatedRule(parent *gcal.Event, original string) ([]string, error) {
	// Mixed RDATE/EXDATE rules require independent date-set splitting. Refuse to
	// silently leave future RDATE occurrences in the supposedly truncated series.
	if len(parent.Recurrence) != 1 || !strings.HasPrefix(strings.ToUpper(parent.Recurrence[0]), "RRULE:") {
		return nil, invalid("future edits currently require one RRULE without RDATE/EXDATE; use explicit instance edits for mixed recurrence")
	}
	var until string

	if strings.Contains(original, "T") {
		start, e := time.Parse(time.RFC3339Nano, original)
		if e != nil {
			return nil, invalid("invalid original_start")
		}
		until = start.Add(-time.Second).UTC().Format("20060102T150405Z")
	} else {
		start, e := time.Parse("2006-01-02", original)
		if e != nil {
			return nil, invalid("invalid original_start")
		}
		until = start.AddDate(0, 0, -1).Format("20060102")
	}
	body := strings.SplitN(parent.Recurrence[0], ":", 2)[1]
	parts := []string{}

	for _, part := range strings.Split(body, ";") {
		upper := strings.ToUpper(part)
		if strings.HasPrefix(upper, "UNTIL=") || strings.HasPrefix(upper, "COUNT=") {
			continue
		}

		parts = append(parts, part)
	}

	parts = append(parts, "UNTIL="+until)

	return []string{"RRULE:" + strings.Join(parts, ";")}, nil
}

var eventWritableFields = map[string]bool{"summary": true, "description": true, "location": true, "start": true, "end": true, "recurrence": true, "attendees": true, "attachments": true, "colorId": true, "conferenceData": true, "extendedProperties": true, "guestsCanInviteOthers": true, "guestsCanModify": true, "guestsCanSeeOtherGuests": true, "reminders": true, "source": true, "status": true, "transparency": true, "visibility": true, "eventType": true, "focusTimeProperties": true, "outOfOfficeProperties": true, "workingLocationProperties": true}

func futureEvent(parent, instance, patch *gcal.Event, requestID, calendarID string) (*gcal.Event, error) {
	encode := func(v *gcal.Event) (map[string]json.RawMessage, error) {
		b, e := json.Marshal(v)
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}
		var out map[string]json.RawMessage
		e = json.Unmarshal(b, &out)

		return out, wrapErr(e)
	}

	base, e := encode(parent)
	if e != nil {
		return nil, e
	}

	for k := range base {
		if !eventWritableFields[k] {
			delete(base, k)
		}
	}

	for key, v := range map[string]*gcal.EventDateTime{"start": instance.Start, "end": instance.End} {
		b, marshalErr := json.Marshal(v)
		if marshalErr != nil {
			return nil, fmt.Errorf("%w", marshalErr)
		}
		base[key] = b
	}

	changes, e := encode(patch)
	if e != nil {
		return nil, e
	}

	for k, v := range changes {
		if eventWritableFields[k] {
			base[k] = v
		}
	}

	b, e := json.Marshal(base)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	out := &gcal.Event{}
	if e = registry.DecodeProviderJSON(b, out); e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	// Restore patched values directly after combining the serialized fields.
	// JSON round trips discard SDK ForceSendFields/NullFields inside nested
	// values (for example a zero-minute reminder or an empty decline message).

	patchValue, outValue := reflect.ValueOf(patch).Elem(), reflect.ValueOf(out).Elem()

	typ := patchValue.Type()
	for i := 0; i < typ.NumField(); i++ {
		key := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if _, supplied := changes[key]; supplied && eventWritableFields[key] {
			outValue.Field(i).Set(patchValue.Field(i))
		}
	}
	// Keep explicit clears from the patch when the SDK serializes the new series.
	out.ForceSendFields = append(out.ForceSendFields, patch.ForceSendFields...)
	out.NullFields = append(out.NullFields, patch.NullFields...)
	sum := sha256.Sum256([]byte(calendarID + "\x00" + parent.Id + "\x00" + requestID))
	out.Id = hex.EncodeToString(sum[:])

	return out, nil
}

func (s *Service) updateFuture(ctx context.Context, c *gcal.Service, calendarID string, in UpdateInput, patch *gcal.Event, target recurrenceTarget) (*gcal.Event, error) {
	if target.Parent.Etag == "" {
		return nil, core.BeforeEffect(core.E("provider_error", 502, "series etag is missing"))
	}

	if in.IfMatch != "" && in.IfMatch != target.Parent.Etag {
		return nil, core.BeforeEffect(core.E("conflict", 409, "series has changed"))
	}

	if sameStart(target.Parent.Start, in.OriginalStart) {
		call := c.Events.Patch(calendarID, target.Parent.Id, patch).SupportsAttachments(true).ConferenceDataVersion(1).Context(ctx)
		if in.SendUpdates != "" {
			call.SendUpdates(in.SendUpdates)
		}

		call.Header().Set("If-Match", target.Parent.Etag)
		result, err := call.Do()

		return result, firstGuardedWriteError(err, true)
	}

	trunc, e := truncatedRule(target.Parent, in.OriginalStart)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if patch.Recurrence == nil {
		for _, r := range target.Parent.Recurrence {
			if strings.Contains(strings.ToUpper(r), "COUNT=") {
				return nil, core.BeforeEffect(invalid("future edits of COUNT-limited series require an explicit replacement recurrence count"))
			}
		}
	}

	next, e := futureEvent(target.Parent, target.Instance, patch, in.RequestID, calendarID)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	insert := c.Events.Insert(calendarID, next).SupportsAttachments(true).ConferenceDataVersion(1).Context(ctx)
	if in.SendUpdates != "" {
		insert.SendUpdates(in.SendUpdates)
	}

	created, e := insert.Do()
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	trim := c.Events.Patch(calendarID, target.Parent.Id, &gcal.Event{Recurrence: trunc}).Context(ctx)
	if in.SendUpdates != "" {
		trim.SendUpdates(in.SendUpdates)
	}

	trim.Header().Set("If-Match", target.Parent.Etag)

	if _, e = trim.Do(); e != nil {
		return nil, core.E("outcome_unknown", 409, "new recurring series "+next.Id+" was created but the original series was not confirmed truncated; reconcile both series")
	}

	return created, nil
}

func (s *Service) deleteScoped(ctx context.Context, c *gcal.Service, calendarID string, in DeleteInput) (Deleted, error) {
	target, e := recurrenceResolve(ctx, c, calendarID, in.EventID, in.Scope, in.OriginalStart)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	if in.Scope != "future" {
		call := c.Events.Delete(calendarID, target.ID).Context(ctx)
		if in.SendUpdates != "" {
			call.SendUpdates(in.SendUpdates)
		}
		e = call.Do()

		return Deleted{e == nil}, wrapErr(e)
	}

	if target.Parent.Etag == "" {
		return Deleted{}, core.BeforeEffect(core.E("provider_error", 502, "series etag is missing"))
	}

	if sameStart(target.Parent.Start, in.OriginalStart) {
		call := c.Events.Delete(calendarID, target.Parent.Id).Context(ctx)
		if in.SendUpdates != "" {
			call.SendUpdates(in.SendUpdates)
		}

		call.Header().Set("If-Match", target.Parent.Etag)
		e = call.Do()

		return Deleted{e == nil}, firstGuardedWriteError(e, true)
	}

	rules, e := truncatedRule(target.Parent, in.OriginalStart)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	call := c.Events.Patch(calendarID, target.Parent.Id, &gcal.Event{Recurrence: rules}).Context(ctx)
	if in.SendUpdates != "" {
		call.SendUpdates(in.SendUpdates)
	}

	call.Header().Set("If-Match", target.Parent.Etag)
	_, e = call.Do()

	return Deleted{e == nil}, firstGuardedWriteError(e, true)
}
