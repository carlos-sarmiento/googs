package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services/calendar"
)

type calendarProvider struct{ client *http.Client }

func (p calendarProvider) Client(core.Account, ...string) (*http.Client, error) { return p.client, nil }

func TestCalendarSettingsCheckUsesReadPolicyAndWritesUseLedger(t *testing.T) {
	var reads, writes atomic.Int64

	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.Method {
		case "GET":
			reads.Add(1)
		case "PATCH":
			writes.Add(1)
		default:
			t.Errorf("unexpected method %s", r.Method)
		}

		w.Write([]byte(`{"id":"primary","summary":"Calendar","timeZone":"UTC"}`))
	}))
	defer google.Close()
	service := calendar.Service{Accounts: calendarProvider{google.Client()}, Endpoint: google.URL + "/"}

	all := registry.New()
	if err := service.Register(all); err != nil {
		t.Fatal(err)
	}

	d, ok := all.Get("calendar_update_calendar")
	if !ok {
		t.Fatal("settings missing")
	}
	invoke := d.Invoke
	d.Invoke = func(ctx context.Context, a core.Access, b json.RawMessage) (any, error) {
		var input struct {
			Check bool `json:"check"`
		}
		json.Unmarshal(b, &input)

		expected := "googs.calendar.write"
		if input.Check {
			expected = "googs.calendar.read"
		}

		if a.Capability != expected {
			t.Errorf("capability=%s want=%s", a.Capability, expected)
		}

		return invoke(ctx, a, b)
	}

	r := registry.New()
	if err := r.Add(d); err != nil {
		t.Fatal(err)
	}
	srv, auth := testServer(t, r)
	check := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"calendar_update_calendar","arguments":{"account":"personal","calendar_id":"primary","check":true}}}`

	code, b := post(t, srv, "/mcp/read", "session", check)
	if code != 200 || bytes.Contains(b, []byte(`"isError":true`)) || !bytes.Contains(b, []byte(`timezones_match`)) {
		t.Fatal(code, string(b))
	}

	if reads.Load() != 2 || writes.Load() != 0 {
		t.Fatal("check did not compare using reads only", reads.Load(), writes.Load())
	}

	mutation := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"calendar_update_calendar","arguments":{"account":"personal","calendar_id":"primary","summary":"Changed","request_id":"10000000-0000-4000-8000-000000000001"}}}`
	if code, _ := post(t, srv, "/mcp/read", "session", mutation); code != 403 {
		t.Fatal("write reached read route", code)
	}

	for i := 0; i < 2; i++ {
		code, b := post(t, srv, "/mcp", "session", mutation)
		if code != 200 || bytes.Contains(b, []byte(`"isError":true`)) {
			t.Fatal(code, string(b))
		}
	}

	if writes.Load() != 1 {
		t.Fatal("mutation was replayed", writes.Load())
	}

	auth.denied.Store(true)

	if code, _ := post(t, srv, "/mcp", "session", mutation); code != 403 {
		t.Fatal("replay bypassed fresh permission", code)
	}

	if writes.Load() != 1 {
		t.Fatal("denied replay reached provider")
	}
}
