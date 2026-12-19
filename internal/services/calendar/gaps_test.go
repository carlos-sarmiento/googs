package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestRawPreservesUnknownFieldsAndExactNumbers(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/calendars/work@example.test/events/event" {
			t.Error(r.Method, r.URL)
		}

		w.Write([]byte(`{"id":"event","futureProviderField":{"integer":9007199254740993,"explicitNull":null,"zero":0},"attendees":[]}`))
	})

	got, err := s.Raw(context.Background(), core.Access{}, EventInput{CalendarInput: CalendarInput{CalendarID: "work@example.test"}, EventID: "event"})
	if err != nil {
		t.Fatal(err)
	}

	if string(got["futureProviderField"]) != `{"integer":9007199254740993,"explicitNull":null,"zero":0}` || string(got["attendees"]) != "[]" {
		t.Fatal(got)
	}
}

func TestSettingsCheckDynamicPolicyAndNoMutation(t *testing.T) {
	writes := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++

			t.Error("check mutated provider")
		}

		switch r.URL.Path {
		case "/calendars/work@example.test":
			w.Write([]byte(`{"summary":"Work","timeZone":"America/Chicago"}`))
		case "/users/me/calendarList/work@example.test":
			w.Write([]byte(`{"summary":"Stale","timeZone":"UTC"}`))
		default:
			t.Error("wrong settings route", r.URL)
			http.NotFound(w, r)
		}
	})

	r := registry.New()
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}
	d, _ := r.Get("calendar_update_calendar")
	read := json.RawMessage(`{"account":"personal","calendar_id":"work@example.test","check":true}`)

	product, effect, err := d.Resolve(read)
	if err != nil || product != "calendar" || effect != "read" || !d.MutatesProvider {
		t.Fatal(product, effect, err)
	}

	if err = d.Validate(read); err != nil {
		t.Fatal("check requires request_id", err)
	}

	got, err := s.Settings(context.Background(), core.Access{Capability: "gog.calendar.read"}, SettingsInput{CalendarID: "work@example.test", Check: true})
	if err != nil || got.Comparison == nil || got.Comparison.TimezonesMatch || got.Comparison.CalendarTimezone != "America/Chicago" || got.Comparison.CalendarListTimezone != "UTC" || writes != 0 {
		t.Fatal(got, err, writes)
	}

	_, effect, err = d.Resolve(json.RawMessage(`{"account":"personal","calendar_id":"work@example.test","summary":"New"}`))
	if err != nil || effect != "write" {
		t.Fatal(effect, err)
	}

	_, _, err = d.Resolve(json.RawMessage(`{"account":"personal","check":true,"summary":"New"}`))
	if err == nil {
		t.Fatal("mixed read and write accepted")
	}
}

func TestSettingsPatchPreservesExplicitClears(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PATCH" || r.URL.Path != "/calendars/work@example.test" {
			t.Error(r.Method, r.URL)
		}

		var got map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}

		for _, field := range []string{"summary", "description", "location"} {
			if string(got[field]) != `""` {
				t.Error("clear omitted", field, got)
			}
		}

		if string(got["timeZone"]) != `"America/Chicago"` {
			t.Error("timezone omitted", got)
		}

		w.Write([]byte(`{"id":"work@example.test","timeZone":"America/Chicago"}`))
	})
	empty, tz := "", "America/Chicago"

	got, err := s.Settings(context.Background(), core.Access{}, SettingsInput{CalendarID: "work@example.test", Summary: &empty, Description: &empty, Location: &empty, Timezone: &tz})
	if err != nil || got.Calendar == nil || got.Calendar.TimeZone != tz {
		t.Fatal(got, err)
	}
}

func TestFreeBusyAllPagesBatchesAndRelativeRange(t *testing.T) {
	batches := []int{}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/users/me/calendarList":
			if r.URL.Query().Get("pageToken") == "" {
				entries := []map[string]string{}
				for n := 0; n < 50; n++ {
					entries = append(entries, map[string]string{"id": fmt.Sprintf("%d@example.test", n)})
				}

				json.NewEncoder(w).Encode(map[string]any{"items": entries, "nextPageToken": "next"})
			} else {
				w.Write([]byte(`{"items":[{"id":"last@example.test"}]}`))
			}
		case "/calendars/primary":
			w.Write([]byte(`{"timeZone":"America/Chicago"}`))
		case "/freeBusy":
			var request gcal.FreeBusyRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Fatal(err)
			}

			batches = append(batches, len(request.Items))
			if request.TimeMin != "2026-03-08T00:00:00-06:00" || request.TimeMax != "2026-03-09T00:00:00-05:00" {
				t.Error("incorrect DST range", request.TimeMin, request.TimeMax)
			}

			calendars := map[string]gcal.FreeBusyCalendar{}
			for _, item := range request.Items {
				calendars[item.Id] = gcal.FreeBusyCalendar{Busy: []*gcal.TimePeriod{{Start: "2026-03-08T10:00:00Z", End: "2026-03-08T11:00:00Z"}}}
			}

			json.NewEncoder(w).Encode(&gcal.FreeBusyResponse{Calendars: calendars})
		default:
			t.Error("unexpected path", r.URL)
			http.NotFound(w, r)
		}
	})

	result, err := s.FreeBusy(context.Background(), core.Access{}, FreeBusyInput{AllCalendars: true, From: "2026-03-08", To: "2026-03-09"})
	if err != nil || len(result.Calendars) != 51 || fmt.Sprint(batches) != "[50 1]" {
		t.Fatal(result, err, batches)
	}
}

func TestFreeBusyExplicitSelectorsAndMissingCalendar(t *testing.T) {
	missing := false
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var request gcal.FreeBusyRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}

		if len(request.Items) != 2 || request.Items[0].Id != "one@example.test" || request.Items[1].Id != "two@example.test" {
			t.Error("selectors not deduplicated", request.Items)
		}

		result := map[string]gcal.FreeBusyCalendar{"one@example.test": {}}
		if !missing {
			result["two@example.test"] = gcal.FreeBusyCalendar{}
		}

		json.NewEncoder(w).Encode(&gcal.FreeBusyResponse{Calendars: result})
	})

	input := FreeBusyInput{CalendarIDs: []string{"one@example.test"}, Cal: []string{"one@example.test", "two@example.test"}, From: "2026-11-03T10:00:00Z", To: "2026-11-03T11:00:00Z"}
	if _, err := s.FreeBusy(context.Background(), core.Access{}, input); err != nil {
		t.Fatal(err)
	}
	missing = true

	if _, err := s.FreeBusy(context.Background(), core.Access{}, input); err == nil {
		t.Fatal("omitted calendar was silently accepted")
	}
}

func TestEventSortingTimezoneMetadataAndFailEmpty(t *testing.T) {
	empty := false
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/calendars/primary") {
			w.Write([]byte(`{"timeZone":"America/Chicago"}`))
			return
		}

		if r.URL.Query().Get("orderBy") != "startTime" {
			t.Error("client order sent as Google orderBy", r.URL)
		}

		if empty {
			w.Write([]byte(`{"items":[]}`))
			return
		}

		w.Write([]byte(`{"items":[{"id":"early","summary":"Alpha","location":"Office","start":{"dateTime":"2026-11-03T00:30:00Z"}},{"id":"late","summary":"Zulu","start":{"dateTime":"2026-11-03T01:30:00Z"}}]}`))
	})

	got, err := s.Events(context.Background(), core.Access{}, EventsInput{Sort: "summary", Order: "desc"})
	if err != nil || len(got.Items) != 2 || got.Items[0].Event.Id != "late" || got.Items[1].StartWeekday != "Monday" || got.Items[1].StartLocal != "2026-11-02T18:30:00-06:00" || got.Items[1].Event.Location != "Office" {
		t.Fatal(got, err)
	}
	empty = true

	if _, err = s.Events(context.Background(), core.Access{}, EventsInput{FailEmpty: true}); err == nil {
		t.Fatal("empty result accepted")
	}
}

func TestChangedReturnsLatestAcrossAllPages(t *testing.T) {
	pages := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/calendars/primary") {
			w.Write([]byte(`{"timeZone":"UTC"}`))
			return
		}

		pages++

		q := r.URL.Query()
		if q.Get("updatedMin") != "2026-10-04T12:00:00Z" || q.Get("showDeleted") != "true" {
			t.Error("default since/deletions lost", q)
		}

		if q.Get("pageToken") == "" {
			w.Write([]byte(`{"items":[{"id":"old","updated":"2026-11-01T12:00:00Z"}],"nextPageToken":"next"}`))
		} else {
			w.Write([]byte(`{"items":[{"id":"new","status":"cancelled","updated":"2026-11-03T12:00:00Z"}]}`))
		}
	})
	s.Now = func() time.Time { return time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC) }

	got, err := s.Changed(context.Background(), core.Access{}, EventsInput{Max: 1})
	if err != nil || pages != 2 || len(got.Items) != 1 || got.Items[0].Event.Id != "new" || got.Items[0].Event.Status != "cancelled" {
		t.Fatal(got, err, pages)
	}
}

func TestEventProviderFiltersRetainPageTokenWithProjection(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/calendars/primary") {
			w.Write([]byte(`{"timeZone":"UTC"}`))
			return
		}

		q := r.URL.Query()
		if q.Get("fields") != "items(id,summary),nextPageToken" || q.Get("q") != "meet" || q.Get("privateExtendedProperty") != "private=value" || q.Get("sharedExtendedProperty") != "shared=value" || strings.Join(q["eventTypes"], ",") != "focusTime,birthday" || q.Get("maxResults") != "10" {
			t.Error("filter lost", q)
		}

		w.Write([]byte(`{"items":[{"id":"one","summary":"meeting"}],"nextPageToken":"more"}`))
	})

	got, err := s.Events(context.Background(), core.Access{}, EventsInput{Query: "meet", Fields: "items(id,summary)", EventTypes: []string{"focus-time,birthday", "focusTime"}, PrivatePropertyFilter: []string{"private=value"}, SharedPropertyFilter: []string{"shared=value"}})
	if err != nil || got.Complete || got.NextPageTokens["primary"] != "more" {
		t.Fatal(got, err)
	}
}

func TestChangedMergesSelectedCalendarsAndFailEmpty(t *testing.T) {
	empty := false
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/users/me/calendarList" {
			w.Write([]byte(`{"items":[{"id":"first@example.test"},{"id":"second@example.test"}]}`))
			return
		}

		if strings.HasSuffix(r.URL.Path, "/events") {
			if r.URL.Query().Get("singleEvents") != "false" {
				t.Error("changed expanded recurring instances")
			}

			if empty {
				w.Write([]byte(`{"items":[]}`))
				return
			}

			stamp := "2026-11-01T12:00:00Z"
			if strings.Contains(r.URL.Path, "second@example.test") {
				stamp = "2026-11-02T12:00:00Z"
			}

			json.NewEncoder(w).Encode(&gcal.Events{Items: []*gcal.Event{{Id: "event", Updated: stamp}}})
		} else {
			w.Write([]byte(`{"timeZone":"UTC"}`))
		}
	})
	in := EventsInput{CalendarIDs: []string{"first@example.test", "second@example.test"}, Max: 1, FailEmpty: true}

	result, err := s.Changed(context.Background(), core.Access{}, in)
	if err != nil || len(result.Items) != 1 || result.Items[0].CalendarID != "second@example.test" {
		t.Fatal(result, err)
	}
	all := in
	all.CalendarIDs = nil
	all.AllCalendars = true

	allResult, allErr := s.Changed(context.Background(), core.Access{}, all)
	if allErr != nil || len(allResult.Items) != 1 || allResult.Items[0].CalendarID != "second@example.test" {
		t.Fatal(allResult, allErr)
	}
	empty = true

	if _, err = s.Changed(context.Background(), core.Access{}, in); err == nil {
		t.Fatal("fail_empty ignored")
	}
}
