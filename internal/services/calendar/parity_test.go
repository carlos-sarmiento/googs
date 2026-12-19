package calendar

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestCalendarListSelectorsPaginationAndEmpty(t *testing.T) {
	for _, name := range []string{"calendar_calendars", "calendar_acl", "calendar_users"} {
		for _, empty := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "pages", true: "empty"}[empty], func(t *testing.T) {
				calls := 0
				s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
					calls++
					q := r.URL.Query()

					size := q.Get("maxResults")
					if name == "calendar_users" {
						size = q.Get("pageSize")
					}

					if size != "7" {
						t.Error("page size", q)
					}

					if calls == 1 && q.Get("pageToken") != "first" || calls == 2 && q.Get("pageToken") != "second" {
						t.Error("page token", q)
					}

					if name == "calendar_calendars" && q.Get("showHidden") != "false" {
						t.Error("hidden default", q)
					}

					if name == "calendar_acl" && r.URL.Path != "/calendars/primary/acl" {
						t.Error(r.URL)
					}

					if name == "calendar_users" && (q.Get("readMask") != "names,emailAddresses" || q.Get("sources") != "DIRECTORY_SOURCE_TYPE_DOMAIN_PROFILE") {
						t.Error(q)
					}

					w.Header().Set("Content-Type", "application/json")

					if empty {
						w.Write([]byte(`{"items":[],"people":[]}`))
						return
					}

					if calls == 1 {
						w.Write([]byte(`{"items":[{"id":"one"}],"people":[{"resourceName":"people/one"}],"nextPageToken":"second"}`))
					} else {
						w.Write([]byte(`{"items":[{"id":"two"}],"people":[{"resourceName":"people/two"}]}`))
					}
				})
				s.PeopleEndpoint = s.Endpoint

				reg := registry.New()
				if err := s.Register(reg); err != nil {
					t.Fatal(err)
				}
				op, _ := reg.Get(name)

				result, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","max":7,"page":"first","all_pages":true,"fail_empty":true}`))
				if empty {
					if err == nil {
						t.Fatal("empty result accepted")
					}

					return
				}

				if err != nil || calls != 2 {
					t.Fatal(err, calls)
				}

				b, _ := json.Marshal(result)
				if !strings.Contains(string(b), `"complete":true`) {
					t.Fatal(string(b))
				}
			})
		}
	}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("showHidden") != "true" {
			t.Error(r.URL)
		}

		w.Write([]byte(`{"items":[]}`))
	})

	yes := true
	if _, err := s.Calendars(context.Background(), core.Access{}, ListInput{IncludeHidden: &yes}); err != nil {
		t.Fatal(err)
	}
}

func TestCalendarContainerAndSubscriptionFields(t *testing.T) {
	for _, tc := range []struct{ name, args, path, method, body string }{
		{"calendar_create_calendar", `"summary":"New","description":"D","location":"L","timezone":"UTC"`, "/calendars", "POST", `{"summary":"New","description":"D","location":"L","timeZone":"UTC"}`},
		{"calendar_delete_calendar", `"calendar_id":"c@example.test"`, "/calendars/c@example.test", "DELETE", ""},
		{"calendar_subscribe", `"calendar_id":"c@example.test","color_id":"4","hidden":false,"selected":false`, "/users/me/calendarList", "POST", `{"id":"c@example.test","colorId":"4","hidden":false,"selected":false}`},
		{"calendar_subscribe", `"calendar_id":"c@example.test"`, "/users/me/calendarList", "POST", `{"id":"c@example.test","selected":true}`},
		{"calendar_unsubscribe", `"calendar_id":"c@example.test"`, "/users/me/calendarList/c@example.test", "DELETE", ""},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.path || r.Method != tc.method {
					t.Error(r.Method, r.URL)
				}

				if tc.body != "" {
					var got, want any
					json.NewDecoder(r.Body).Decode(&got)
					json.Unmarshal([]byte(tc.body), &want)

					if !reflect.DeepEqual(got, want) {
						t.Error(got, want)
					}
				}

				w.Header().Set("Content-Type", "application/json")

				if tc.method == "DELETE" {
					w.WriteHeader(204)
				} else {
					w.Write([]byte(`{"id":"created"}`))
				}
			})

			reg := registry.New()
			if err := s.Register(reg); err != nil {
				t.Fatal(err)
			}

			op, _ := reg.Get(tc.name)
			if _, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"r",`+tc.args+`}`)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCalendarSpecialFieldsAndProviderRestrictions(t *testing.T) {
	for _, tc := range []struct{ name, args, eventType, summary, props string }{
		{"calendar_focus_time", `"summary":"Focus","timezone":"America/Chicago","auto_decline":"new","decline_message":"Busy","chat_status":"available","recurrence":["RRULE:FREQ=DAILY"]`, "focusTime", "Focus", `{"autoDeclineMode":"declineOnlyNewConflictingInvitations","declineMessage":"Busy","chatStatus":"available"}`},
		{"calendar_out_of_office", `"summary":"Away","auto_decline":"none","decline_message":"Away message"`, "outOfOffice", "Away", `{"autoDeclineMode":"declineNone","declineMessage":"Away message"}`},
		{"calendar_out_of_office", `"auto_decline":"all"`, "outOfOffice", "Out of office", `{"autoDeclineMode":"declineAllConflictingInvitations","declineMessage":"I am out of office and will respond when I return."}`},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/calendars/c@example.test/events" {
					t.Error(r.Method, r.URL)
				}
				var body map[string]json.RawMessage
				json.NewDecoder(r.Body).Decode(&body)
				var props, want any
				json.Unmarshal(body[tc.eventType+"Properties"], &props)
				json.Unmarshal([]byte(tc.props), &want)

				if !reflect.DeepEqual(props, want) || string(body["eventType"]) != `"`+tc.eventType+`"` || string(body["summary"]) != `"`+tc.summary+`"` {
					t.Error(string(body[tc.eventType+"Properties"]), string(body["summary"]))
				}

				if !strings.Contains(string(body["start"]), "2026-11-03T10:00:00Z") || !strings.Contains(string(body["end"]), "2026-11-03T11:00:00Z") {
					t.Error("dates lost")
				}

				if tc.eventType == "focusTime" && string(body["recurrence"]) != `["RRULE:FREQ=DAILY"]` {
					t.Error("recurrence lost")
				}

				w.Write([]byte(`{"id":"event"}`))
			})

			reg := registry.New()
			if err := s.Register(reg); err != nil {
				t.Fatal(err)
			}

			op, _ := reg.Get(tc.name)
			if _, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"r","calendar_id":"c@example.test","from":"2026-11-03T10:00:00Z","to":"2026-11-03T11:00:00Z",`+tc.args+`}`)); err != nil {
				t.Fatal(err)
			}
		})
	}

	s := Service{}
	if _, err := s.OutOfOffice(context.Background(), core.Access{}, SpecialInput{From: "2026-11-03", To: "2026-11-04", AllDay: true}); err == nil {
		t.Fatal("unsupported all-day OOO accepted")
	}

	for _, typ := range []string{"home", "office", "custom"} {
		s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			var event gcal.Event
			json.NewDecoder(r.Body).Decode(&event)

			if event.Start.Date != "2026-11-03" || event.End.Date != "2026-11-04" || event.EventType != "workingLocation" || event.Visibility != "public" || event.Transparency != "transparent" {
				t.Error(event)
			}
			p := event.WorkingLocationProperties

			switch typ {
			case "home":
				if p.Type != "homeOffice" {
					t.Error(p)
				}
			case "custom":
				if p.CustomLocation.Label != "Cafe" {
					t.Error(p)
				}
			case "office":
				if p.OfficeLocation.Label != "HQ" || p.OfficeLocation.BuildingId != "b" || p.OfficeLocation.FloorId != "f" || p.OfficeLocation.DeskId != "d" {
					t.Error(p)
				}
			}

			w.Write([]byte(`{"id":"event"}`))
		})
		if _, err := s.WorkingLocation(context.Background(), core.Access{}, WorkingLocationInput{From: "2026-11-03", To: "2026-11-04", Type: typ, OfficeLabel: "HQ", BuildingID: "b", FloorID: "f", DeskID: "d", CustomLabel: "Cafe"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCalendarProposalDynamicReadAndDecline(t *testing.T) {
	writes := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Write([]byte(`{"id":"e","etag":"v1","attendees":[{"self":true,"email":"me@example.test"}]}`))
			return
		}

		writes++

		if r.Method != "PATCH" || r.URL.Query().Get("sendUpdates") != "all" || r.Header.Get("If-Match") != "v1" {
			t.Error(r.Method, r.URL, r.Header)
		}
		var event gcal.Event
		json.NewDecoder(r.Body).Decode(&event)

		if len(event.Attendees) != 1 || event.Attendees[0].ResponseStatus != "declined" || event.Attendees[0].Comment != "Later please" {
			t.Error(event.Attendees)
		}

		w.Write([]byte(`{"id":"e"}`))
	})

	reg := registry.New()
	if err := s.Register(reg); err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Get("calendar_propose_time")

	raw := json.RawMessage(`{"account":"p","calendar_id":"c@example.test","event_id":"e"}`)
	if err := op.Validate(raw); err != nil {
		t.Fatal("read proposal requires mutation UUID", err)
	}

	if _, effect, err := op.Resolve(raw); err != nil || effect != "read" {
		t.Fatal(effect, err)
	}
	result, err := op.Invoke(context.Background(), core.Access{}, raw)

	want := "https://calendar.google.com/calendar/u/0/r/proposetime/" + base64.StdEncoding.EncodeToString([]byte("e c@example.test"))
	if err != nil || result.(ProposeResult).ProposeURL != want || writes != 0 {
		t.Fatal(result, err, writes)
	}

	raw = json.RawMessage(`{"account":"p","request_id":"r","calendar_id":"c@example.test","event_id":"e","comment":"Later please"}`)
	if _, effect, resolveErr := op.Resolve(raw); resolveErr != nil || effect != "write" {
		t.Fatal(effect, resolveErr)
	}

	if _, err = op.Invoke(context.Background(), core.Access{}, raw); err != nil || writes != 1 {
		t.Fatal(err, writes)
	}
}

func TestCalendarTimeSearchAndConflictWindows(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/calendars/primary":
			w.Write([]byte(`{"timeZone":"America/Chicago"}`))
		case strings.HasSuffix(r.URL.Path, "/events"):
			q := r.URL.Query()
			if q.Get("q") != "planning" || q.Get("maxResults") != "25" || q.Get("timeMin") != "2026-11-03T00:00:00-06:00" || q.Get("timeMax") != "2026-11-04T00:00:00-06:00" {
				t.Error(q)
			}

			w.Write([]byte(`{"items":[]}`))
		case r.URL.Path == "/freeBusy":
			var req gcal.FreeBusyRequest
			json.NewDecoder(r.Body).Decode(&req)

			if req.TimeMin != "2026-11-03T00:00:00-06:00" || req.TimeMax != "2026-11-04T00:00:00-06:00" || len(req.Items) != 2 {
				t.Error(req)
			}

			w.Write([]byte(`{"calendars":{"a@example.test":{"busy":[{"start":"2026-11-03T10:00:00Z","end":"2026-11-03T12:00:00Z"}]},"b@example.test":{"busy":[{"start":"2026-11-03T11:00:00Z","end":"2026-11-03T13:00:00Z"}]}}}`))
		default:
			t.Error(r.URL)
			http.NotFound(w, r)
		}
	})
	s.Now = func() time.Time { return time.Date(2026, 11, 3, 18, 0, 0, 0, time.UTC) }

	got, err := s.Time(context.Background(), core.Access{}, TimeInput{})
	if err != nil || got.Timezone != "America/Chicago" || got.CurrentTime != "2026-11-03T12:00:00-06:00" {
		t.Fatal(got, err)
	}

	got, err = s.Time(context.Background(), core.Access{}, TimeInput{Timezone: "UTC"})
	if err != nil || got.CurrentTime != "2026-11-03T18:00:00Z" {
		t.Fatal(got, err)
	}

	if _, searchErr := s.Search(context.Background(), core.Access{}, EventsInput{Query: "planning", Today: true}); searchErr != nil {
		t.Fatal(searchErr)
	}

	c, err := s.Conflicts(context.Background(), core.Access{}, EventsInput{CalendarIDs: []string{"a@example.test", "b@example.test"}, Today: true})
	if err != nil || !c.Complete || len(c.Conflicts) != 1 || c.Conflicts[0].Start != "2026-11-03T11:00:00Z" || c.Conflicts[0].End != "2026-11-03T12:00:00Z" {
		t.Fatal(c, err)
	}
	// Every shortcut is resolved in the calendar timezone, including DST and week starts.
	loc, _ := time.LoadLocation("America/Chicago")
	for _, tc := range []struct {
		in       EventsInput
		from, to string
	}{
		{EventsInput{Tomorrow: true}, "2026-11-04T00:00:00-06:00", "2026-11-05T00:00:00-06:00"},
		{EventsInput{Week: true, WeekStart: "Monday"}, "2026-11-02T00:00:00-06:00", "2026-11-09T00:00:00-06:00"},
		{EventsInput{From: "2026-11-03", Days: 2}, "2026-11-03T00:00:00-06:00", "2026-11-05T00:00:00-06:00"},
	} {
		from, to, err := s.window(tc.in, loc)
		if err != nil || from != tc.from || to != tc.to {
			t.Fatal(from, to, err)
		}
	}
}

func TestCalendarFieldReviewsMatchSchemas(t *testing.T) {
	root := filepath.Join("..", "..", "..")

	b, err := os.ReadFile(filepath.Join(root, "testdata/parity-evidence/operation-inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inv parity.Inventory
	json.Unmarshal(b, &inv)

	b, err = os.ReadFile(filepath.Join(root, "testdata/parity-evidence/calendar-parity-reviews.json"))
	if err != nil {
		t.Fatal(err)
	}

	var reviews map[string]parity.Review
	if err = json.Unmarshal(b, &reviews); err != nil {
		t.Fatal(err)
	}

	if err = parity.ValidateEvidence(root, reviews); err != nil {
		t.Fatal(err)
	}

	reg := registry.New()
	if err = (&Service{}).Register(reg); err != nil {
		t.Fatal(err)
	}

	report, err := parity.Analyze(inv, reg, reviews)
	if err != nil {
		t.Fatal(err)
	}

	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" {
			t.Fatal(row.ID, row.Gaps)
		}
	}
}

func TestCalendarDeleteDefaultsToSeriesAndHonorsNotifications(t *testing.T) {
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/instance"):
			w.Write([]byte(`{"id":"instance","recurringEventId":"parent"}`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/parent"):
			w.Write([]byte(`{"id":"parent","recurrence":["RRULE:FREQ=DAILY"]}`))
		case r.Method == "DELETE" && strings.HasSuffix(r.URL.Path, "/parent"):
			if r.URL.Query().Get("sendUpdates") != "externalOnly" {
				t.Error(r.URL)
			}

			w.WriteHeader(204)
		default:
			t.Error(r.Method, r.URL)
			http.NotFound(w, r)
		}
	})

	result, err := s.Delete(context.Background(), core.Access{}, DeleteInput{CalendarID: "c@example.test", EventID: "instance", SendUpdates: "externalOnly"})
	if err != nil || !result.Deleted {
		t.Fatal(result, err)
	}
}
