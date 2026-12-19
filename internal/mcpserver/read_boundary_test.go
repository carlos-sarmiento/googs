package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services/calendar"
	"github.com/carlos-sarmiento/googs/internal/services/contacts"
	"github.com/carlos-sarmiento/googs/internal/services/drive"
)

func TestReadEndpointsRejectRealDualModeMutationsBeforeProviderAccess(t *testing.T) {
	all := registry.New()
	for _, register := range []func(*registry.Registry) error{(&calendar.Service{}).Register, (&contacts.Service{}).Register, (&drive.Service{}).Register} {
		if err := register(all); err != nil {
			t.Fatal(err)
		}
	}

	for _, tc := range []struct{ name, product, fields string }{
		{"calendar_propose_time", "calendar", `"event_id":"test-event","decline":true`},
		{"calendar_update_calendar", "calendar", `"summary":"new title"`},
		{"contacts_dedupe", "contacts", `"apply":true`},
		{"drive_sync_push", "drive", `"apply":true,"parent":"test-folder","entries":[{"kind":"directory","relative_path":"folder"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := all.Get(tc.name)
			if !ok {
				t.Fatal("descriptor missing")
			}

			if d.Effect != "read" || !d.MutatesProvider {
				t.Fatal("descriptor is no longer dual-mode")
			}
			// Preserve actual schema, validation and effect resolution; neither provider
			// preflight nor invocation may be reached by a write on either read route.
			d.Preflight = func(context.Context, core.Access) error { t.Error("provider preflight reached"); return nil }
			d.Invoke = func(context.Context, core.Access, json.RawMessage) (any, error) {
				t.Error("provider invocation reached")
				return map[string]bool{}, nil
			}

			r := registry.New()
			if err := r.Add(d); err != nil {
				t.Fatal(err)
			}
			srv, _ := testServer(t, r)

			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tc.name + `","arguments":{"account":"personal","request_id":"10000000-0000-4000-8000-000000000001",` + tc.fields + `}}}`
			for _, path := range []string{"/mcp/read", "/mcp/products/" + tc.product + "/read"} {
				status, raw := post(t, srv, path, "session", body)
				if status != 403 || !strings.Contains(string(raw), "read-only endpoint") {
					t.Fatalf("%s allowed write or rejected the wrong precondition: HTTP %d %s", path, status, raw)
				}
			}
		})
	}
}
