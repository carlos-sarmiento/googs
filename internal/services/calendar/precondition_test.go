package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestGuardedCalendarWritesRejectStaleETagWithoutEffect(t *testing.T) {
	for _, tool := range []string{"calendar_update", "calendar_respond", "future_update", "future_delete_first", "future_delete_later"} {
		t.Run(tool, func(t *testing.T) {
			writes := 0
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method != http.MethodGet {
					writes++

					if r.Header.Get("If-Match") != "stale" {
						t.Error("missing guard")
					}

					w.WriteHeader(http.StatusPreconditionFailed)
					fmt.Fprint(w, `{"error":{"code":412,"message":"private-provider-body","errors":[{"reason":"conditionNotMet"}]}}`)

					return
				}

				if strings.HasSuffix(r.URL.Path, "/instances") {
					original := "2026-11-01T10:00:00Z"
					if tool == "future_delete_later" {
						original = "2026-11-03T10:00:00Z"
					}

					fmt.Fprintf(w, `{"items":[{"id":"instance","originalStartTime":{"dateTime":%q}}]}`, original)

					return
				}

				fmt.Fprint(w, `{"id":"event","etag":"stale","recurrence":["RRULE:FREQ=DAILY"],"start":{"dateTime":"2026-11-01T10:00:00Z"},"attendees":[{"email":"me@example.test","self":true}]}`)
			})

			r := registry.New()
			if err := s.Register(r); err != nil {
				t.Fatal(err)
			}

			name, fields := tool, `"event_id":"event"`
			switch tool {
			case "calendar_update":
				fields += `,"summary":"new","if_match":"stale"`
			case "calendar_respond":
				fields += `,"status":"accepted"`
			case "future_update":
				name = "calendar_update"
				fields += `,"summary":"new","scope":"future","original_start":"2026-11-01T10:00:00Z"`
			case "future_delete_first":
				name = "calendar_delete"
				fields += `,"scope":"future","original_start":"2026-11-01T10:00:00Z"`
			case "future_delete_later":
				name = "calendar_delete"
				fields += `,"scope":"future","original_start":"2026-11-03T10:00:00Z"`
			}

			d, ok := r.Get(name)
			if !ok {
				t.Fatal(name)
			}
			args := json.RawMessage(`{"account":"personal","request_id":"10000000-0000-4000-8000-000000000001",` + fields + `}`)
			assertLedgerErrorReplay(t, d.ID, args, "conflict", func(ctx context.Context) (any, error) { return d.Invoke(ctx, core.Access{}, args) })

			if writes != 1 {
				t.Fatalf("guarded write dispatched %d times", writes)
			}
		})
	}
}

func assertLedgerErrorReplay(t *testing.T, op string, args any, want string, fn func(context.Context) (any, error)) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ledger.db")
	a := core.Access{Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}}

	for attempt := 0; attempt < 2; attempt++ {
		store, err := ledger.Open(path, 7*24*time.Hour, 10)
		if err != nil {
			t.Fatal(err)
		}
		_, err = store.Execute(context.Background(), a, op, "10000000-0000-4000-8000-000000000001", args, fn)
		store.Close()

		public := core.PublicError(err)
		if err == nil || public.Code != want || public.Retryable || strings.Contains(public.Message, "private-provider-body") {
			t.Fatalf("attempt %d unexpected error: %+v", attempt, public)
		}
	}
}

func TestCalendarSplitPreconditionFailureRetainsEarlierEffectAndReplay(t *testing.T) {
	inserts, patches := 0, 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodPost:
			inserts++

			fmt.Fprint(w, `{"id":"new-series"}`)
		case r.Method == http.MethodPatch:
			patches++

			w.WriteHeader(http.StatusPreconditionFailed)
			fmt.Fprint(w, `{"error":{"code":412,"message":"private-provider-body"}}`)
		case strings.HasSuffix(r.URL.Path, "/instances"):
			fmt.Fprint(w, `{"items":[{"id":"instance","originalStartTime":{"dateTime":"2026-11-03T10:00:00Z"},"start":{"dateTime":"2026-11-03T10:00:00Z"},"end":{"dateTime":"2026-11-03T11:00:00Z"}}]}`)
		default:
			fmt.Fprint(w, `{"id":"series","etag":"stale","recurrence":["RRULE:FREQ=DAILY"],"start":{"dateTime":"2026-11-01T10:00:00Z"},"end":{"dateTime":"2026-11-01T11:00:00Z"}}`)
		}
	})
	summary := "new"
	in := UpdateInput{CreateInput: CreateInput{MutationInput: registry.MutationInput{RequestID: "10000000-0000-4000-8000-000000000001"}, EventFields: EventFields{Summary: &summary}}, EventID: "series", Scope: "future", OriginalStart: "2026-11-03T10:00:00Z"}
	assertLedgerErrorReplay(t, "calendar.update", in, "outcome_unknown", func(ctx context.Context) (any, error) { return s.Update(ctx, core.Access{}, in) })

	if inserts != 1 || patches != 1 {
		t.Fatalf("repeated partial mutation: inserts=%d patches=%d", inserts, patches)
	}
}

func TestUnguardedCalendarServerFailuresStayUncertain(t *testing.T) {
	for _, tc := range []struct {
		status int
		etag   string
	}{{503, "stale"}, {412, ""}} {
		t.Run(fmt.Sprintf("%d-%s", tc.status, tc.etag), func(t *testing.T) {
			writes := 0
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				writes++

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				fmt.Fprintf(w, `{"error":{"code":%d,"message":"private-provider-body"}}`, tc.status)
			})
			summary := "new"
			in := UpdateInput{CreateInput: CreateInput{EventFields: EventFields{Summary: &summary}}, EventID: "event", IfMatch: tc.etag}
			assertLedgerErrorReplay(t, "calendar.update", in, "outcome_unknown", func(ctx context.Context) (any, error) { return s.Update(ctx, core.Access{}, in) })

			if writes != 1 {
				t.Fatalf("dispatches=%d", writes)
			}
		})
	}
}

func TestCalendarPreconditionAfterZoomCreationRemainsUncertain(t *testing.T) {
	client := &zoomWorkflowFake{}
	writes := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet {
			json.NewEncoder(w).Encode(zoomWorkflowEvent())
			return
		}

		writes++

		w.WriteHeader(http.StatusPreconditionFailed)
		fmt.Fprint(w, `{"error":{"code":412,"message":"private-provider-body"}}`)
	})
	s.Zoom = map[string]ZoomClient{"personal": client}
	in := UpdateInput{CreateInput: CreateInput{EventFields: EventFields{WithZoom: true}}, EventID: "event"}
	assertLedgerErrorReplay(t, "calendar.update", in, "outcome_unknown", func(ctx context.Context) (any, error) { return s.Update(ctx, zoomWorkflowAccess(), in) })

	if writes != 1 || len(client.requests) != 1 || len(client.deleted) != 1 {
		t.Fatalf("effects repeated or rollback missing: writes=%d zoom=%+v", writes, client)
	}
}
