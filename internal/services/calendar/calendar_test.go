package calendar

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type fixtureProvider struct{ client *http.Client }

func (p fixtureProvider) Client(core.Account, ...string) (*http.Client, error) { return p.client, nil }

func fixture(t *testing.T, h http.HandlerFunc) *Service {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)

	return &Service{Accounts: fixtureProvider{server.Client()}, Endpoint: server.URL + "/"}
}

func TestCompactCreateAndExplicitUpdateClear(t *testing.T) {
	calls := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++

		var body map[string]json.RawMessage
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}

		if r.Method == "POST" {
			if !strings.Contains(string(body["start"]), "2026-11-03T10:00:00-06:00") {
				t.Error("start alias not preserved", string(body["start"]))
			}

			if string(body["status"]) != `"tentative"` {
				t.Error("status lost")
			}
		}

		if r.Method == "PATCH" && string(body["description"]) != `""` {
			t.Error("explicit clear omitted")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"event","status":"tentative"}`))
	})

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}
	create, _ := reg.Get("calendar_create")

	_, e := create.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"10000000-0000-4000-8000-000000000001","summary":"Meet","start":"2026-11-03T10:00:00-06:00","end":"2026-11-03T11:00:00-06:00","status":"tentative"}`))
	if e != nil {
		t.Fatal(e)
	}
	update, _ := reg.Get("calendar_update")

	_, e = update.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"10000000-0000-4000-8000-000000000002","event_id":"event","description":""}`))
	if e != nil {
		t.Fatal(e)
	}

	if calls != 2 {
		t.Fatal(calls)
	}

	if _, ok := reg.Get("calendar_get_event"); !ok {
		t.Fatal("compact get name missing")
	}
}

func TestAmbiguousCalendarCannotReceiveMutation(t *testing.T) {
	writes := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++

			t.Error("ambiguous write reached Google")
		}

		w.Write([]byte(`{"items":[{"id":"one@example.test","summary":"Work"},{"id":"two@example.test","summary":"Work"}]}`))
	})
	title := "Meeting"

	_, e := s.Create(context.Background(), core.Access{}, CreateInput{CalendarID: "Work", EventFields: EventFields{Summary: &title, Start: "2026-11-03T10:00:00Z", End: "2026-11-03T11:00:00Z"}})
	if e == nil || writes != 0 {
		t.Fatal("ambiguous calendar mutation was accepted")
	}
}

func TestEventsPaginationAndTimezoneRange(t *testing.T) {
	pages := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/calendars/primary") {
			w.Write([]byte(`{"timeZone":"America/Chicago"}`))
			return
		}

		if !strings.HasSuffix(r.URL.Path, "/events") {
			t.Error(r.URL.Path)
		}

		pages++

		q := r.URL.Query()
		if q.Get("timeMin") != "2026-03-08T00:00:00-06:00" || q.Get("timeMax") != "2026-03-09T00:00:00-05:00" {
			t.Error("DST day range incorrect", q)
		}

		if q.Get("pageToken") == "" {
			w.Write([]byte(`{"items":[{"id":"first"}],"nextPageToken":"next"}`))
		} else {
			w.Write([]byte(`{"items":[{"id":"second"}]}`))
		}
	})
	s.Now = func() time.Time { return time.Date(2026, 3, 8, 12, 0, 0, 0, time.UTC) }

	result, e := s.Events(context.Background(), core.Access{}, EventsInput{Today: true, AllPages: true})
	if e != nil {
		t.Fatal(e)
	}

	if !result.Complete || len(result.Items) != 2 || pages != 2 {
		t.Fatalf("%+v pages=%d", result, pages)
	}
}

func TestRespondUsesSelfAttendeeAndETag(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Write([]byte(`{"etag":"v1","attendees":[{"email":"other@example.test","responseStatus":"accepted"},{"email":"self@example.test","self":true,"responseStatus":"needsAction"}]}`))
			return
		}

		if r.Header.Get("If-Match") != "v1" {
			t.Error("missing atomic ETag")
		}

		var body gcal.Event
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}

		if len(body.Attendees) != 2 || body.Attendees[0].ResponseStatus != "accepted" || body.Attendees[1].ResponseStatus != "declined" || body.Attendees[1].Comment != "unable to attend" {
			t.Error("wrong attendee changed")
		}

		w.Write([]byte(`{"id":"event"}`))
	})
	if _, e := s.Respond(context.Background(), core.Access{}, RespondInput{EventID: "event", Status: "declined", Comment: "unable to attend"}); e != nil {
		t.Fatal(e)
	}
}

func TestContextCancellationReachesProvider(t *testing.T) {
	started := make(chan struct{})
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) { close(started); <-r.Context().Done() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { _, e := s.Event(ctx, core.Access{}, EventInput{EventID: "event"}); done <- e }()

	<-started
	cancel()

	select {
	case e := <-done:
		if e == nil {
			t.Fatal("cancelled call succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("provider call did not cancel")
	}
}
