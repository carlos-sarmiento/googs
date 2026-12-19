package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// Validate the actual SDK query serialization, including every write in a
// recurring-series split. An omitted option must not become sendUpdates=.
func TestCalendarNotificationQuerySerialization(t *testing.T) {
	cases := []struct {
		name, tool, fields string
		writes             int
	}{
		{"create", "calendar_create", `"summary":"test","start":"2026-11-01T10:00:00Z","end":"2026-11-01T11:00:00Z"`, 1},
		{"update", "calendar_update", `"event_id":"event","summary":"test"`, 1},
		{"delete", "calendar_delete", `"event_id":"event"`, 1},
		{"move", "calendar_move", `"calendar_id":"primary","event_id":"event","destination_calendar_id":"other@example.test"`, 1},
		{"respond", "calendar_respond", `"event_id":"event","status":"accepted"`, 1},
		{"future_update_first", "calendar_update", `"event_id":"event","summary":"test","scope":"future","original_start":"2026-11-01T10:00:00Z"`, 1},
		{"future_split", "calendar_update", `"event_id":"event","summary":"test","scope":"future","original_start":"2026-11-03T10:00:00Z"`, 2},
		{"future_delete_first", "calendar_delete", `"event_id":"event","scope":"future","original_start":"2026-11-01T10:00:00Z"`, 1},
		{"future_delete_later", "calendar_delete", `"event_id":"event","scope":"future","original_start":"2026-11-03T10:00:00Z"`, 1},
	}
	for _, tc := range cases {
		for _, mode := range []string{"", "none", "all", "externalOnly", "invalid"} {
			t.Run(tc.name+"/"+mode, func(t *testing.T) {
				writes, requests := 0, 0
				s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
					requests++

					w.Header().Set("Content-Type", "application/json")

					if r.Method != http.MethodGet {
						writes++

						values, present := r.URL.Query()["sendUpdates"]
						if mode == "" && present || mode != "" && (!present || len(values) != 1 || values[0] != mode) {
							t.Errorf("%s %s: sendUpdates=%q present=%v, want %q", r.Method, r.URL.Path, values, present, mode)
						}

						if r.Method == http.MethodDelete {
							w.WriteHeader(http.StatusNoContent)
						} else {
							fmt.Fprint(w, `{"id":"event"}`)
						}

						return
					}

					if strings.HasSuffix(r.URL.Path, "/instances") {
						original := "2026-11-01T10:00:00Z"
						if tc.name == "future_split" || tc.name == "future_delete_later" {
							original = "2026-11-03T10:00:00Z"
						}

						fmt.Fprintf(w, `{"items":[{"id":"instance","originalStartTime":{"dateTime":%q},"start":{"dateTime":%q},"end":{"dateTime":"2026-11-03T11:00:00Z"}}]}`, original, original)

						return
					}

					fmt.Fprint(w, `{"id":"event","etag":"etag","recurrence":["RRULE:FREQ=DAILY"],"start":{"dateTime":"2026-11-01T10:00:00Z"},"end":{"dateTime":"2026-11-01T11:00:00Z"},"attendees":[{"email":"me@example.test","self":true}]}`)
				})

				r := registry.New()
				if err := s.Register(r); err != nil {
					t.Fatal(err)
				}

				d, ok := r.Get(tc.tool)
				if !ok {
					t.Fatal(tc.tool)
				}

				fields := tc.fields
				if mode != "" {
					fields += fmt.Sprintf(`,"send_updates":%q`, mode)
				}
				args := json.RawMessage(`{"account":"personal","request_id":"10000000-0000-4000-8000-000000000001",` + fields + `}`)

				_, err := d.Invoke(context.Background(), core.Access{}, args)
				if mode == "invalid" {
					if err == nil || core.PublicError(err).Code != "invalid_argument" || requests != 0 {
						t.Fatalf("invalid notification mode: error=%v, requests=%d", err, requests)
					}

					return
				}

				if err != nil {
					t.Fatal(err)
				}

				if writes != tc.writes {
					t.Fatalf("writes=%d, want %d", writes, tc.writes)
				}
			})
		}
	}
}
