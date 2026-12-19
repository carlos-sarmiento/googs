package calendar

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestAliasesPersistAndRemainAccountBound(t *testing.T) {
	writes := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++
		}

		w.Write([]byte(`{"id":"calendar@example.test"}`))
	})
	s.StateDirectory = t.TempDir()

	a := core.Access{Account: core.Account{Subject: "123"}}
	if _, e := s.SetAlias(context.Background(), a, AliasInput{Alias: "work", CalendarID: "calendar@example.test"}); e != nil {
		t.Fatal(e)
	}
	restarted := &Service{Accounts: s.Accounts, Endpoint: s.Endpoint, StateDirectory: s.StateDirectory}

	got, e := restarted.Aliases(context.Background(), a, registry.AccountInput{})
	if e != nil || got.Aliases["work"] != "calendar@example.test" {
		t.Fatal(got, e)
	}
	other := a
	other.Account.Subject = "456"

	got, e = restarted.Aliases(context.Background(), other, registry.AccountInput{})
	if e != nil || len(got.Aliases) != 0 {
		t.Fatal("alias leaked between accounts", got, e)
	}

	if writes != 0 {
		t.Fatal("alias setup mutated Google")
	}
}

func TestSpecialCalendarToolsRequireWrite(t *testing.T) {
	r := registry.New()

	s := &Service{}
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	for _, name := range []string{"calendar_focus_time", "calendar_out_of_office", "calendar_working_location"} {
		d, ok := r.Get(name)
		if !ok || d.Effect != "write" || !d.MutatesProvider {
			t.Fatalf("incorrect policy for %s: %+v", name, d)
		}
	}

	if len(r.List()) != 30 {
		t.Fatal("missing Calendar source paths", len(r.List()))
	}
}

func TestSingleScopeFindsMovedInstanceByOriginalStart(t *testing.T) {
	patched := ""
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/instances"):
			if r.URL.Query().Get("originalStart") != "2026-11-03T10:00:00Z" || r.URL.Query().Get("timeMin") != "" {
				t.Error("instance lookup used current-time window")
			}

			w.Write([]byte(`{"items":[{"id":"moved","originalStartTime":{"dateTime":"2026-11-03T10:00:00Z"},"start":{"dateTime":"2026-11-04T10:00:00Z"}}]}`))
		case r.Method == "PATCH":
			patched = r.URL.Path

			w.Write([]byte(`{"id":"moved"}`))
		default:
			w.Write([]byte(`{"id":"series","recurrence":["RRULE:FREQ=DAILY"]}`))
		}
	})
	summary := "Moved meeting"

	_, e := s.Update(context.Background(), core.Access{}, UpdateInput{CreateInput: CreateInput{EventFields: EventFields{Summary: &summary}}, EventID: "series", Scope: "single", OriginalStart: "2026-11-03T10:00:00Z"})
	if e != nil {
		t.Fatal(e)
	}

	if !strings.HasSuffix(patched, "/events/moved") {
		t.Fatal("patched wrong recurrence target", patched)
	}
}

func TestFutureDeleteOnlyTruncatesParentWithETag(t *testing.T) {
	patches := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			t.Error("future delete removed an instance before truncating series")
		}

		switch {
		case strings.HasSuffix(r.URL.Path, "/instances"):
			w.Write([]byte(`{"items":[{"id":"instance","originalStartTime":{"dateTime":"2026-11-03T10:00:00Z"}}]}`))
		case r.Method == "PATCH":
			patches++

			if !strings.HasSuffix(r.URL.Path, "/series") || r.Header.Get("If-Match") != "etag" {
				t.Error("unprotected/wrong parent patch")
			}
			var p struct {
				Recurrence []string `json:"recurrence"`
			}
			json.NewDecoder(r.Body).Decode(&p)

			if len(p.Recurrence) != 1 || p.Recurrence[0] != "RRULE:FREQ=DAILY;UNTIL=20261103T095959Z" {
				t.Error(p)
			}

			w.Write([]byte(`{"id":"series"}`))
		default:
			w.Write([]byte(`{"id":"series","etag":"etag","recurrence":["RRULE:FREQ=DAILY;COUNT=10"],"start":{"dateTime":"2026-11-01T10:00:00Z"}}`))
		}
	})

	result, e := s.Delete(context.Background(), core.Access{}, DeleteInput{EventID: "series", Scope: "future", OriginalStart: "2026-11-03T10:00:00Z"})
	if e != nil || !result.Deleted || patches != 1 {
		t.Fatal(result, e, patches)
	}
}

func TestFutureSplitCreatesNewSeriesBeforeProtectedTruncation(t *testing.T) {
	methods := []string{}
	newID := ""
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/instances"):
			w.Write([]byte(`{"items":[{"id":"instance","originalStartTime":{"dateTime":"2026-11-03T10:00:00Z"},"start":{"dateTime":"2026-11-03T10:00:00Z"},"end":{"dateTime":"2026-11-03T11:00:00Z"}}]}`))
		case r.Method == "POST":
			methods = append(methods, "insert")
			var p map[string]any
			json.NewDecoder(r.Body).Decode(&p)

			newID, _ = p["id"].(string)
			if len(newID) != 64 || p["recurringEventId"] != nil || p["etag"] != nil || p["summary"] != "new title" {
				t.Error("invalid split event", p)
			}

			w.Write([]byte(`{"id":"new-series"}`))
		case r.Method == "PATCH":
			methods = append(methods, "truncate")

			if r.Header.Get("If-Match") != "etag" {
				t.Error("missing etag")
			}

			w.Write([]byte(`{"id":"series"}`))
		default:
			w.Write([]byte(`{"id":"series","etag":"etag","summary":"old","recurrence":["RRULE:FREQ=DAILY"],"start":{"dateTime":"2026-11-01T10:00:00Z"},"end":{"dateTime":"2026-11-01T11:00:00Z"}}`))
		}
	})
	title := "new title"

	_, e := s.Update(context.Background(), core.Access{}, UpdateInput{CreateInput: CreateInput{MutationInput: registry.MutationInput{RequestID: "10000000-0000-4000-8000-000000000001"}, EventFields: EventFields{Summary: &title}}, EventID: "series", Scope: "future", OriginalStart: "2026-11-03T10:00:00Z"})
	if e != nil {
		t.Fatal(e)
	}

	if strings.Join(methods, ",") != "insert,truncate" || newID == "" {
		t.Fatal(methods, newID)
	}
}

func TestTeamExpandsNestedGroupCyclesAndDeduplicatesEvents(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == "/v1/groups:lookup":
			id := "root"
			if r.URL.Query().Get("groupKey.id") == "nested@example.test" {
				id = "nested"
			}

			json.NewEncoder(w).Encode(map[string]string{"name": "groups/" + id})
		case r.URL.Path == "/v1/groups/root/memberships":
			w.Write([]byte(`{"memberships":[{"type":"USER","preferredMemberKey":{"id":"one@example.test"}},{"type":"GROUP","preferredMemberKey":{"id":"nested@example.test"}}]}`))
		case r.URL.Path == "/v1/groups/nested/memberships":
			w.Write([]byte(`{"memberships":[{"type":"USER","preferredMemberKey":{"id":"two@example.test"}},{"type":"GROUP","preferredMemberKey":{"id":"root@example.test"}}]}`))
		case strings.HasSuffix(r.URL.Path, "/calendars/primary"):
			w.Write([]byte(`{"timeZone":"UTC"}`))
		case r.URL.Path == "/freeBusy":
			var req gcal.FreeBusyRequest
			json.NewDecoder(r.Body).Decode(&req)

			if len(req.Items) != 2 || req.TimeMin != "2026-11-03T00:00:00Z" || req.TimeMax != "2026-11-04T00:00:00Z" {
				t.Error(req)
			}

			w.Write([]byte(`{"calendars":{"one@example.test":{},"two@example.test":{}}}`))
		case strings.HasSuffix(r.URL.Path, "/events"):
			if r.URL.Query().Get("maxResults") != "100" || r.URL.Query().Get("q") != "planning" {
				t.Error("team defaults/query", r.URL)
			}

			w.Write([]byte(`{"items":[{"id":"view","iCalUID":"same-meeting","start":{"dateTime":"2026-11-03T10:00:00Z"}}]}`))
		default:
			t.Error("unexpected team route", r.URL)
			http.NotFound(w, r)
		}
	})
	s.GroupsEndpoint = s.Endpoint

	result, e := s.Team(context.Background(), core.Access{}, TeamInput{GroupEmail: "root@example.test", EventsInput: EventsInput{Query: "planning"}})
	if e != nil {
		t.Fatal(e)
	}

	if !result.Complete || len(result.Members) != 2 || len(result.Items) != 1 || len(result.Items[0].Owners) != 2 {
		t.Fatal("nested members or dedup missing", result)
	}

	result, e = s.Team(context.Background(), core.Access{}, TeamInput{GroupEmail: "root@example.test", NoDedup: true, EventsInput: EventsInput{Query: "planning"}})
	if e != nil || len(result.Items) != 2 {
		t.Fatal("no_dedup lost", result, e)
	}

	result, e = s.Team(context.Background(), core.Access{}, TeamInput{GroupEmail: "root@example.test", FreeBusy: true, EventsInput: EventsInput{From: "2026-11-03", To: "2026-11-04"}})
	if e != nil || result.FreeBusy == nil || len(result.FreeBusy.Calendars) != 2 || !result.Complete {
		t.Fatal("team freebusy incomplete", result, e)
	}
}

func TestExtendedFieldsRetainZeroReminderAndClearAttachments(t *testing.T) {
	event, e := fields(EventFields{ExtendedFields: ExtendedFields{Reminder: []string{"popup:0"}, Attachment: []string{}, RRule: []string{"RRULE:FREQ=DAILY"}, PrivateProp: []string{"key=value"}}}, "request")
	if e != nil {
		t.Fatal(e)
	}

	b, e := json.Marshal(event)
	if e != nil {
		t.Fatal(e)
	}

	text := string(b)
	for _, expected := range []string{`"minutes":0`, `"attachments":[]`, `"useDefault":false`, `"key":"value"`} {
		if !strings.Contains(text, expected) {
			t.Error("missing explicit value", expected, text)
		}
	}

	if _, e = fields(EventFields{ExtendedFields: ExtendedFields{Reminder: []string{"popup:2w"}}, NoReminders: true}, ""); e == nil {
		t.Fatal("conflicting reminder modes accepted")
	}
}
