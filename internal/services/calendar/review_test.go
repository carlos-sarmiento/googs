package calendar

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestAttendeeModifiersAndTruncationGuard(t *testing.T) {
	for _, omitted := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "truncated"}[omitted], func(t *testing.T) {
			writes := 0
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					json.NewEncoder(w).Encode(&gcal.Event{Etag: "v1", AttendeesOmitted: omitted, Attendees: []*gcal.EventAttendee{{Email: "existing@example.test", ResponseStatus: "accepted"}}})
					return
				}

				writes++

				var body gcal.Event
				if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
					t.Fatal(e)
				}

				if len(body.Attendees) != 2 || !body.Attendees[1].Optional || !body.Attendees[1].Resource || body.Attendees[1].Comment != "hello" || body.Attendees[1].Email != "new@example.test" || body.Attendees[0].ResponseStatus != "accepted" {
					t.Errorf("wrong merge: %+v", body.Attendees)
				}

				if r.Header.Get("If-Match") != "v1" {
					t.Error("missing etag")
				}

				w.Write([]byte(`{"id":"event"}`))
			})

			_, err := s.Update(context.Background(), core.Access{}, UpdateInput{EventID: "event", CreateInput: CreateInput{EventFields: EventFields{AddAttendee: "new@example.test;optional;resource;comment=hello"}}})
			if omitted && (err == nil || writes != 0) {
				t.Fatal("incomplete attendee list replaced", err, writes)
			}

			if !omitted && (err != nil || writes != 1) {
				t.Fatal(err, writes)
			}
		})
	}
}

func TestWithMeetPreservesExistingConferenceAndRegenerateReplaces(t *testing.T) {
	for _, regenerate := range []bool{false, true} {
		t.Run(map[bool]string{false: "preserve", true: "regenerate"}[regenerate], func(t *testing.T) {
			writes := 0
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					w.Write([]byte(`{"id":"event","etag":"v1","conferenceData":{"conferenceId":"existing"}}`))
					return
				}

				writes++

				var body gcal.Event
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}

				if regenerate != (body.ConferenceData != nil) {
					t.Errorf("conference overwritten or omitted: %+v", body.ConferenceData)
				}

				if !regenerate && r.Header.Get("If-Match") != "v1" {
					t.Error("conference preservation was not protected")
				}

				w.Write([]byte(`{"id":"event"}`))
			})
			summary := "renamed"

			_, err := s.Update(context.Background(), core.Access{}, UpdateInput{EventID: "event", CreateInput: CreateInput{EventFields: EventFields{Summary: &summary, WithMeet: !regenerate, RegenerateMeet: regenerate}}})
			if err != nil || writes != 1 {
				t.Fatal(err, writes)
			}
		})
	}
}

func TestFieldsDoNotMutateTypedInput(t *testing.T) {
	original := &gcal.Event{Summary: "original", ExtendedProperties: &gcal.EventExtendedProperties{Private: map[string]string{"original": "value"}}}
	before, _ := json.Marshal(original)

	summary := "replacement"
	for range 2 {
		result, err := fields(EventFields{Event: original, Summary: &summary, ExtendedFields: ExtendedFields{PrivateProp: []string{"new=value"}}}, "request")
		if err != nil || result.Summary != summary || result.ExtendedProperties.Private["new"] != "value" {
			t.Fatal(result, err)
		}
	}

	after, _ := json.Marshal(original)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("validation mutated input: %s -> %s", before, after)
	}
}

func TestIgnoredMoveScopeRejectedBeforeProvider(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) { t.Error("invalid scope reached Google") })

	_, err := s.Move(context.Background(), core.Access{}, MoveInput{DeleteInput: DeleteInput{EventID: "series", Scope: "future", OriginalStart: "2026-11-03"}, DestinationCalendarID: "other@example.test"})
	if err == nil {
		t.Fatal("ignored recurrence scope accepted")
	}
}

func TestRespondRejectsIncompleteAttendees(t *testing.T) {
	writes := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++
		}

		w.Write([]byte(`{"etag":"v1","attendeesOmitted":true,"attendees":[{"email":"self@example.test","self":true}]}`))
	})

	_, err := s.Respond(context.Background(), core.Access{}, RespondInput{EventID: "event", Status: "accepted"})
	if err == nil || writes != 0 {
		t.Fatal("truncated attendees replaced", err, writes)
	}
}

func TestFutureSplitPreservesNestedExplicitZeroAndClear(t *testing.T) {
	patch, err := fields(EventFields{ExtendedFields: ExtendedFields{Reminder: []string{"popup:0"}, FocusDeclineMessage: new(string)}}, "request")
	if err != nil {
		t.Fatal(err)
	}

	event, err := futureEvent(&gcal.Event{Id: "parent", Recurrence: []string{"RRULE:FREQ=DAILY"}}, &gcal.Event{Start: &gcal.EventDateTime{Date: "2026-11-03"}, End: &gcal.EventDateTime{Date: "2026-11-04"}}, patch, "request", "calendar")
	if err != nil {
		t.Fatal(err)
	}

	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}

	for _, expected := range []string{`"minutes":0`, `"useDefault":false`, `"declineMessage":""`} {
		if !strings.Contains(string(encoded), expected) {
			t.Errorf("split dropped %s: %s", expected, encoded)
		}
	}
}

func TestEventTimezoneAndColorsWorkflow(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/calendars/work@example.test/events/event":
			if r.URL.Query().Get("timeZone") != "America/Chicago" {
				t.Error("timezone dropped")
			}

			w.Write([]byte(`{"id":"event","summary":"meeting","status":"confirmed"}`))
		case "/colors":
			w.Write([]byte(`{"event":{"1":{"background":"#123456","foreground":"#ffffff"}}}`))
		default:
			t.Error("wrong route", r.URL)
			http.NotFound(w, r)
		}
	})

	result, err := s.Event(context.Background(), core.Access{}, EventInput{CalendarInput: CalendarInput{CalendarID: "work@example.test"}, EventID: "event", Timezone: "America/Chicago"})
	if err != nil || result.Id != "event" || result.Status != "confirmed" {
		t.Fatal(result, err)
	}

	colors, err := s.Colors(context.Background(), core.Access{}, registry.AccountInput{})
	if err != nil || colors.Event["1"].Background != "#123456" {
		t.Fatal(colors, err)
	}
}

func TestMoveExactIDsAndNotificationMode(t *testing.T) {
	writes := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		writes++

		if r.Method != "POST" || r.URL.Path != "/calendars/source@example.test/events/event/move" || r.URL.Query().Get("destination") != "target@example.test" || r.URL.Query().Get("sendUpdates") != "externalOnly" {
			t.Error("incorrect move", r.Method, r.URL)
		}

		w.Write([]byte(`{"id":"moved"}`))
	})
	in := MoveInput{DeleteInput: DeleteInput{CalendarID: "source@example.test", EventID: "event", SendUpdates: "externalOnly"}, DestinationCalendarID: "target@example.test"}

	got, err := s.Move(context.Background(), core.Access{}, in)
	if err != nil || got.Id != "moved" || writes != 1 {
		t.Fatal(got, err, writes)
	}

	in.DestinationCalendarID = in.CalendarID
	if _, err = s.Move(context.Background(), core.Access{}, in); err == nil || writes != 1 {
		t.Fatal("same-calendar move dispatched", err, writes)
	}
}

func TestAliasUnsetPersistsAndProtectsOtherAccount(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"id":"calendar@example.test"}`)) })
	s.StateDirectory = t.TempDir()
	a := core.Access{Account: core.Account{Subject: "one"}}

	other := core.Access{Account: core.Account{Subject: "two"}}
	for _, access := range []core.Access{a, other} {
		if _, err := s.SetAlias(context.Background(), access, AliasInput{Alias: "work", CalendarID: "calendar@example.test"}); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := s.UnsetAlias(context.Background(), a, AliasInput{Alias: "work"}); err != nil {
		t.Fatal(err)
	}

	restarted := &Service{StateDirectory: s.StateDirectory}
	for _, access := range []core.Access{a, other} {
		result, err := restarted.Aliases(context.Background(), access, registry.AccountInput{})
		if err != nil {
			t.Fatal(err)
		}

		_, exists := result.Aliases["work"]
		if exists != (access.Account.Subject == "two") {
			t.Fatal("unset leaked or was not persisted", result)
		}
	}
}

func TestReviewedCalendarOperationPolicy(t *testing.T) {
	r := registry.New()
	if err := (&Service{}).Register(r); err != nil {
		t.Fatal(err)
	}

	for _, op := range []struct {
		id, effect string
		mutates    bool
	}{
		{"calendar.team", "read", false},
		{"calendar.acl", "read", false},
		{"calendar.calendars", "read", false},
		{"calendar.users", "read", false},
		{"calendar.events", "read", false},
		{"calendar.search", "read", false},
		{"calendar.conflicts", "read", false},
		{"calendar.time", "read", false},
		{"calendar.create-calendar", "write", true},
		{"calendar.delete-calendar", "destructive", true},
		{"calendar.subscribe", "write", true},
		{"calendar.unsubscribe", "destructive", true},
		{"calendar.delete", "destructive", true},
		{"calendar.propose-time", "read", true},
		{"calendar.event", "read", false},
		{"calendar.colors", "read", false},
		{"calendar.raw", "read", false},
		{"calendar.freebusy", "read", false},
		{"calendar.changed", "read", false},
		{"calendar.move", "write", true},
		{"calendar.respond", "write", true},
		{"calendar.alias.list", "read", false},
		{"calendar.alias.set", "write", false},
		{"calendar.alias.unset", "write", false},
	} {
		found := false

		for _, desc := range r.List() {
			if desc.ID != op.id {
				continue
			}
			found = true

			if desc.Product != "calendar" || desc.Effect != op.effect || desc.MutatesProvider != op.mutates {
				t.Errorf("wrong policy for %s: %+v", op.id, desc)
			}
		}

		if !found {
			t.Error("missing descriptor", op.id)
		}
	}
}
