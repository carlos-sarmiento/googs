package calendar

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"

	gcal "google.golang.org/api/calendar/v3"
	"google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/zoom"
)

var (
	errReadValidationFailed = errors.New("read validation failed")
	errDeleteUncertain      = errors.New("delete uncertain")
	errCleanupUnavailable   = errors.New("cleanup unavailable")
)

type zoomWorkflowFake struct {
	requests    []zoom.CreateMeetingRequest
	deleted     []string
	deleteError error
	order       *[]string
}

func (z *zoomWorkflowFake) CreateMeeting(_ context.Context, user string, in zoom.CreateMeetingRequest) (*zoom.Meeting, error) {
	z.requests = append(z.requests, in)
	if z.order != nil {
		*z.order = append(*z.order, "zoom-create")
	}

	return &zoom.Meeting{ID: 222, JoinURL: "https://example.zoom.us/j/222?pwd=encrypted-join-token", Password: "human-passcode"}, nil
}

func (z *zoomWorkflowFake) DeleteMeeting(_ context.Context, id string) error {
	z.deleted = append(z.deleted, id)
	if z.order != nil {
		*z.order = append(*z.order, "zoom-delete:"+id)
	}

	return z.deleteError
}

func zoomWorkflowEvent() *gcal.Event {
	return &gcal.Event{Id: "event", Etag: "rev", Summary: "Meeting", Description: "User agenda", Start: &gcal.EventDateTime{DateTime: "2026-11-04T10:00:00Z", TimeZone: "UTC"}, End: &gcal.EventDateTime{DateTime: "2026-11-04T11:00:00Z", TimeZone: "UTC"}}
}

func zoomWorkflowAccess() core.Access { return core.Access{Account: core.Account{Alias: "personal"}} }

func TestZoomCreateCalendarOrderingRedactionAndExplicitSecrets(t *testing.T) {
	for _, include := range []bool{false, true} {
		t.Run(map[bool]string{false: "redacted", true: "explicit"}[include], func(t *testing.T) {
			order := []string{}
			client := &zoomWorkflowFake{order: &order}
			var sent gcal.Event
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" {
					t.Errorf("unexpected method %s", r.Method)
				}

				order = append(order, "calendar-create")

				if e := json.NewDecoder(r.Body).Decode(&sent); e != nil {
					t.Error(e)
				}

				if !strings.Contains(sent.Description, "User agenda") || !strings.Contains(sent.Description, "encrypted-join-token") || !strings.Contains(sent.Description, "Passcode: human-passcode") {
					t.Error("provider stored wrong Zoom block", sent.Description)
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(sent)
			})
			s.Zoom = map[string]ZoomClient{"personal": client}

			out, e := s.Create(context.Background(), zoomWorkflowAccess(), CreateInput{EventFields: EventFields{Event: zoomWorkflowEvent(), WithZoom: true, IncludePasswords: include}})
			if e != nil {
				t.Fatal(e)
			}

			if strings.Join(order, ",") != "zoom-create,calendar-create" || len(client.requests) != 1 || client.requests[0].Duration != 60 || client.requests[0].Timezone != "UTC" {
				t.Fatal(order, client.requests)
			}

			if include {
				if !strings.Contains(out.Description, "encrypted-join-token") || !strings.Contains(out.Description, "human-passcode") {
					t.Fatal(out.Description)
				}
			} else {
				if strings.Contains(out.Description, "encrypted-join-token") || strings.Contains(out.Description, "human-passcode") {
					t.Fatal("default response leaked secrets", out.Description)
				}
			}
		})
	}
}

func TestZoomUpdateRegenerateRemovePreservesDescriptionAndETag(t *testing.T) {
	for _, action := range []string{"regenerate", "remove", "preserve", "instance"} {
		t.Run(action, func(t *testing.T) {
			order := []string{}
			client := &zoomWorkflowFake{order: &order}
			old := zoomWorkflowEvent()

			old.Description = applyZoomDescriptionBlock("User agenda", buildZoomDescriptionBlock(&zoom.Meeting{ID: 111, JoinURL: "https://example.zoom.us/j/111?pwd=old-token", Password: "old-password"}))
			if action == "instance" {
				old.RecurringEventId = "series"
			}
			var sent gcal.Event
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(old)
					return
				}

				if r.Method != "PATCH" {
					t.Error(r.Method)
				}

				if r.Header.Get("If-Match") != "rev" {
					t.Error("missing etag", r.Header)
				}

				order = append(order, "calendar-patch")

				json.NewDecoder(r.Body).Decode(&sent)
				json.NewEncoder(w).Encode(sent)
			})
			s.Zoom = map[string]ZoomClient{"personal": client}
			in := UpdateInput{CreateInput: CreateInput{EventFields: EventFields{}}, EventID: "event", IfMatch: "rev"}

			switch action {
			case "regenerate", "instance":
				in.RegenerateZoom = true
			case "remove":
				in.RemoveZoom = true
			case "preserve":
				in.WithZoom = true
				newDescription := "Updated agenda"
				in.Description = &newDescription
			}

			_, e := s.Update(context.Background(), zoomWorkflowAccess(), in)
			if e != nil {
				t.Fatal(e)
			}

			if action == "preserve" {
				if len(client.requests) != 0 || len(client.deleted) != 0 {
					t.Fatal("with_zoom replaced existing conference")
				}

				if !strings.Contains(sent.Description, "Updated agenda") || !strings.Contains(sent.Description, "gog-zoom-meeting:111") {
					t.Fatal("with_zoom lost existing meeting on description update", sent.Description)
				}

				return
			}

			if !strings.Contains(sent.Description, "User agenda") {
				t.Fatal("user description lost", sent.Description)
			}

			if action == "remove" {
				if descriptionHasZoomBlock(sent.Description) || len(client.requests) != 0 {
					t.Fatal("remove recreated a meeting", sent)
				}
			} else {
				if !strings.Contains(sent.Description, "gog-zoom-meeting:222") || strings.Contains(sent.Description, "gog-zoom-meeting:111") {
					t.Fatal("regeneration did not replace block", sent.Description)
				}
			}

			if action == "instance" {
				if len(client.deleted) != 0 {
					t.Fatal("instance update deleted shared series meeting", client.deleted)
				}
			} else {
				if len(client.deleted) != 1 || client.deleted[0] != "111" || order[len(order)-1] != "zoom-delete:111" {
					t.Fatal("old meeting deletion order", order, client.deleted)
				}
			}
		})
	}
}

func TestZoomETagDenialAndMissingBindingHaveNoSideEffects(t *testing.T) {
	writes := 0
	client := &zoomWorkflowFake{}
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(zoomWorkflowEvent())
	})
	s.Zoom = map[string]ZoomClient{"personal": client}
	_, e := s.Update(context.Background(), zoomWorkflowAccess(), UpdateInput{CreateInput: CreateInput{EventFields: EventFields{RegenerateZoom: true}}, EventID: "event", IfMatch: "stale"})

	var before *core.BeforeEffectError
	if e == nil || !errors.As(e, &before) || writes != 0 || len(client.requests) != 0 || len(client.deleted) != 0 {
		t.Fatal(e, writes, client)
	}
	s.Zoom = nil

	_, e = s.Create(context.Background(), zoomWorkflowAccess(), CreateInput{EventFields: EventFields{Event: zoomWorkflowEvent(), WithZoom: true}})
	if e == nil || !errors.As(e, &before) || writes != 0 {
		t.Fatal(e, writes)
	}
}

func TestZoomRollbackOnlyWhenCalendarRejectionIsDefinitive(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cause  error
		delete bool
	}{
		{"bad request", &googleapi.Error{Code: 400}, true},
		{"etag conflict", &googleapi.Error{Code: 412}, true},
		{"server uncertainty", &googleapi.Error{Code: 503}, false},
		{"timeout", context.DeadlineExceeded, false},
		{"rate limit", &googleapi.Error{Code: 429}, false},
		{"before calendar effect", core.BeforeEffect(errReadValidationFailed), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &zoomWorkflowFake{}

			e := rollbackZoom(context.Background(), client, "222", tc.cause)
			if e == nil || (len(client.deleted) == 1) != tc.delete {
				t.Fatal(e, client.deleted)
			}

			var before *core.BeforeEffectError
			if errors.As(e, &before) {
				t.Fatal("Zoom already had effects", e)
			}
		})
	}

	client := &zoomWorkflowFake{deleteError: errDeleteUncertain}
	if e := rollbackZoom(context.Background(), client, "222", &googleapi.Error{Code: 400}); e == nil || !strings.Contains(e.Error(), "rollback failed") {
		t.Fatal(e)
	}
}

func TestZoomConferenceSecretsRedactByDefault(t *testing.T) {
	event := &gcal.Event{ConferenceData: &gcal.ConferenceData{EntryPoints: []*gcal.EntryPoint{{Uri: "https://example.zoom.us/j/111?pwd=secret", Password: "password", Passcode: "passcode", Pin: "pin"}}}}
	redactEventZoomURLs(event, false)

	encoded, _ := json.Marshal(event)
	for _, secret := range []string{"pwd=secret", `"password":"password"`, `"passcode":"passcode"`, `"pin":"pin"`} {
		if strings.Contains(string(encoded), secret) {
			t.Error("conference secret leaked", string(encoded))
		}
	}
	event = &gcal.Event{ConferenceData: &gcal.ConferenceData{EntryPoints: []*gcal.EntryPoint{{Uri: "https://example.zoom.us/j/111?pwd=secret", Password: "password", Passcode: "passcode", Pin: "pin"}}}}
	redactEventZoomURLs(event, true)

	if event.ConferenceData.EntryPoints[0].Password != "password" {
		t.Fatal("explicit include discarded password")
	}
}

func TestZoomRecurringSingleAndFutureRetainSharedMeeting(t *testing.T) {
	for _, scope := range []string{"single", "future"} {
		t.Run(scope, func(t *testing.T) {
			client := &zoomWorkflowFake{}
			parent := zoomWorkflowEvent()
			parent.Recurrence = []string{"RRULE:FREQ=WEEKLY"}
			parent.Description = applyZoomDescriptionBlock("User agenda", buildZoomDescriptionBlock(&zoom.Meeting{ID: 111, JoinURL: "https://example.zoom.us/j/111?pwd=old"}))
			instance := *parent
			instance.Id = "instance"
			instance.RecurringEventId = "event"
			instance.Etag = "instance-rev"
			instance.Recurrence = nil
			instance.OriginalStartTime = &gcal.EventDateTime{DateTime: "2026-11-11T10:00:00Z"}
			instance.Start = &gcal.EventDateTime{DateTime: "2026-11-12T12:00:00Z", TimeZone: "UTC"}
			instance.End = &gcal.EventDateTime{DateTime: "2026-11-12T13:00:00Z", TimeZone: "UTC"}
			inserts, patches := 0, 0
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					switch {
					case strings.HasSuffix(r.URL.Path, "/instances"):
						json.NewEncoder(w).Encode(&gcal.Events{Items: []*gcal.Event{&instance}})
					case strings.HasSuffix(r.URL.Path, "/instance"):
						json.NewEncoder(w).Encode(instance)
					default:
						json.NewEncoder(w).Encode(parent)
					}

					return
				}
				var event gcal.Event
				json.NewDecoder(r.Body).Decode(&event)

				if r.Method == "POST" {
					inserts++

					if !strings.Contains(event.Description, "gog-zoom-meeting:222") {
						t.Error("new series lost replacement meeting")
					}

					if event.Start.DateTime != instance.Start.DateTime {
						t.Error("moved instance start lost", event.Start)
					}
				} else {
					patches++

					if scope == "future" {
						if r.Header.Get("If-Match") != "rev" || len(event.Recurrence) != 1 || !strings.Contains(event.Recurrence[0], "UNTIL=") {
							t.Error("series trim not guarded", event)
						}
					} else {
						if r.Header.Get("If-Match") != "instance-rev" || !strings.HasSuffix(r.URL.Path, "/instance") || !strings.Contains(event.Description, "gog-zoom-meeting:222") {
							t.Error("wrong recurring instance mutation", event)
						}
					}
				}

				json.NewEncoder(w).Encode(event)
			})
			s.Zoom = map[string]ZoomClient{"personal": client}

			in := UpdateInput{CreateInput: CreateInput{EventFields: EventFields{RegenerateZoom: true}}, EventID: "event", Scope: scope, OriginalStart: "2026-11-11T10:00:00Z"}
			if _, e := s.Update(context.Background(), zoomWorkflowAccess(), in); e != nil {
				t.Fatal(e)
			}

			if len(client.requests) != 1 || len(client.deleted) != 0 || patches != 1 || (scope == "future" && inserts != 1) || (scope == "single" && inserts != 0) {
				t.Fatal(client, inserts, patches)
			}

			if client.requests[0].StartTime.Format("2006-01-02T15:04:05Z07:00") != instance.Start.DateTime {
				t.Fatal("Zoom ignored moved occurrence start", client.requests[0])
			}
		})
	}
}

func TestZoomDefaultRedactionCoversUnmanagedJoinURLs(t *testing.T) {
	desc := "Legacy link https://example.zoom.us/j/111?pwd=outside-secret and unrelated https://example.test/path?pwd=unchanged"
	event := &gcal.Event{Description: desc}
	redactEventZoomURLs(event, false)

	if strings.Contains(event.Description, "outside-secret") || !strings.Contains(event.Description, "pwd=unchanged") {
		t.Fatal("unexpected unmanaged URL redaction", event.Description)
	}
	event = &gcal.Event{Description: desc}
	redactEventZoomURLs(event, true)

	if event.Description != desc {
		t.Fatal("explicit include changed description")
	}
}

func TestZoomConflictingPatchConferenceFailsBeforeCreation(t *testing.T) {
	client := &zoomWorkflowFake{}
	mutations := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			mutations++
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(zoomWorkflowEvent())
	})
	s.Zoom = map[string]ZoomClient{"personal": client}
	in := UpdateInput{CreateInput: CreateInput{EventFields: EventFields{WithZoom: true, Event: &gcal.Event{ConferenceData: &gcal.ConferenceData{ConferenceId: "meet", EntryPoints: []*gcal.EntryPoint{{Uri: "https://meet.google.com/abc-defg-hij"}}}}}}, EventID: "event"}
	_, e := s.Update(context.Background(), zoomWorkflowAccess(), in)

	var before *core.BeforeEffectError
	if e == nil || !errors.As(e, &before) || len(client.requests) > 0 || mutations > 0 {
		t.Fatal("conflicting conference created effects", e, client.requests, mutations)
	}
}

func TestZoomCreateRollbackFollowsCalendarRejection(t *testing.T) {
	for _, status := range []int{400, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			order := []string{}
			client := &zoomWorkflowFake{order: &order}
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				order = append(order, "calendar-reject")

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				w.Write([]byte(`{"error":{"message":"rejected"}}`))
			})
			s.Zoom = map[string]ZoomClient{"personal": client}

			_, e := s.Create(context.Background(), zoomWorkflowAccess(), CreateInput{EventFields: EventFields{Event: zoomWorkflowEvent(), WithZoom: true}})
			if e == nil || len(client.requests) != 1 {
				t.Fatal(e, client.requests)
			}

			want := "zoom-create,calendar-reject"
			if status == 400 {
				want += ",zoom-delete:222"
			}

			if strings.Join(order, ",") != want {
				t.Fatal("unsafe compensation order", order)
			}
		})
	}
}

func TestZoomLegacyConferenceRemovalAndCleanupFailureAccounting(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "removed", true: "cleanup failure"}[failure], func(t *testing.T) {
			order := []string{}

			client := &zoomWorkflowFake{order: &order}
			if failure {
				client.deleteError = errCleanupUnavailable
			}
			old := zoomWorkflowEvent()
			old.ConferenceData = &gcal.ConferenceData{ConferenceSolution: &gcal.ConferenceSolution{Name: "Zoom Meeting"}, EntryPoints: []*gcal.EntryPoint{{Uri: "https://example.zoom.us/j/111?pwd=legacy-secret"}}}
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(old)
					return
				}

				order = append(order, "calendar-patch")
				var raw map[string]json.RawMessage
				json.NewDecoder(r.Body).Decode(&raw)

				if string(raw["conferenceData"]) != "null" || string(raw["description"]) != `"User agenda"` || r.Header.Get("If-Match") != "rev" {
					t.Error("legacy conference clear lost user data or guard", raw, r.Header)
				}

				w.Write([]byte(`{"id":"confirmed-calendar-update","description":"User agenda"}`))
			})
			s.Zoom = map[string]ZoomClient{"personal": client}
			out, e := s.Update(context.Background(), zoomWorkflowAccess(), UpdateInput{CreateInput: CreateInput{EventFields: EventFields{RemoveZoom: true}}, EventID: "event"})

			if strings.Join(order, ",") != "calendar-patch,zoom-delete:111" || len(client.requests) != 0 {
				t.Fatal("unsafe old meeting cleanup order", order)
			}

			if failure {
				var before *core.BeforeEffectError
				if e == nil || errors.As(e, &before) || core.PublicError(e).Code != "partial_effect" {
					t.Fatal("cleanup failure became retryable", e)
				}

				if out == nil || out.Id != "confirmed-calendar-update" {
					t.Fatal("cleanup failure lost confirmed Calendar receipt", out)
				}
			} else if e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestCalendarMutationEvidenceMatchesNativeSchemas(t *testing.T) {
	b, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	var inventory parity.Inventory
	if e = json.Unmarshal(b, &inventory); e != nil {
		t.Fatal(e)
	}

	b, e = os.ReadFile("../../../testdata/parity-evidence/calendar-mutations-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}

	var reviews map[string]parity.Review
	if e = json.Unmarshal(b, &reviews); e != nil {
		t.Fatal(e)
	}

	reg := registry.New()
	if e = (&Service{}).Register(reg); e != nil {
		t.Fatal(e)
	}

	report, e := parity.Analyze(inventory, reg, reviews)
	if e != nil {
		t.Fatal(e)
	}

	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" {
			t.Error(row.ID, row.Gaps)
		}
	}

	if report.Qualified != len(reviews) {
		t.Fatal("mutation qualification count", report.Qualified, len(reviews))
	}
}
