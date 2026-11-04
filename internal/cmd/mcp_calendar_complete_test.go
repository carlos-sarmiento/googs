package cmd

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func TestMCPCalendarCreateTentativeTransparentContract(t *testing.T) {
	tool := mcpCalendarCreateTool()
	schema, err := json.Marshal(newMCPTool(tool).InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"status", "transparency"} {
		if !strings.Contains(string(schema), "\""+field+"\"") {
			t.Fatalf("schema missing %s: %s", field, schema)
		}
	}
	args, err := tool.BuildArgs(mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: map[string]any{
		"calendar_id": "personal", "summary": "Possible visit", "start": "2025-01-01T10:00:00Z", "end": "2025-01-01T11:00:00Z",
		"status": "tentative", "transparency": "transparent",
	}}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"calendar", "create", "--summary", "Possible visit", "--from", "2025-01-01T10:00:00Z", "--to", "2025-01-01T11:00:00Z", "--status", "tentative", "--transparency", "transparent", "--", "personal"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("create args = %q, want %q", args, want)
	}
}

func TestMCPCalendarAllCalendarsContract(t *testing.T) {
	tool := mcpCalendarEventsTool()
	schema, err := json.Marshal(newMCPTool(tool).InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(schema), "all_calendars") || !strings.Contains(string(schema), "all_pages") {
		t.Fatalf("schema missing opt-in flags: %s", schema)
	}
	build := func(input map[string]any) ([]string, error) {
		return tool.BuildArgs(mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: input}})
	}
	defaultArgs, err := build(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(defaultArgs, []string{"calendar", "events", "--max", "10"}) {
		t.Fatalf("default args = %q", defaultArgs)
	}
	args, err := build(map[string]any{"all_calendars": true, "today": true, "max": 250})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(args, []string{"calendar", "events", "--today", "--max", "250", "--all", "--all-pages"}) {
		t.Fatalf("all args = %q", args)
	}
	args, err = build(map[string]any{"calendar_id": "personal", "all_pages": true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(args, []string{"calendar", "events", "--max", "10", "--all-pages", "--", "personal"}) {
		t.Fatalf("single args = %q", args)
	}
	_, err = build(map[string]any{"calendar_id": "primary", "all_calendars": true})
	if err == nil {
		t.Fatal("all_calendars must reject calendar_id")
	}
}

func TestMCPCalendarAllPagesAcrossCalendarListPages(t *testing.T) {
	for _, failSecondCalendar := range []bool{false, true} {
		t.Run(map[bool]string{false: "complete", true: "upstream error"}[failSecondCalendar], func(t *testing.T) {
			svc, closeSvc := newCalendarServiceForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case strings.Contains(r.URL.Path, "/calendarList") && r.URL.Query().Get("pageToken") == "":
					_, _ = w.Write([]byte(`{"items":[{"id":"cal1"}],"nextPageToken":"next"}`))
				case strings.Contains(r.URL.Path, "/calendarList"):
					_, _ = w.Write([]byte(`{"items":[{"id":"cal2"}]}`))
				case strings.Contains(r.URL.Path, "/calendars/cal1/events") && r.URL.Query().Get("pageToken") == "":
					_, _ = w.Write([]byte(`{"items":[{"id":"e1","start":{"dateTime":"2025-01-01T01:00:00Z"}}],"nextPageToken":"next"}`))
				case strings.Contains(r.URL.Path, "/calendars/cal1/events"):
					_, _ = w.Write([]byte(`{"items":[{"id":"e2","start":{"dateTime":"2025-01-01T02:00:00Z"}}]}`))
				case strings.Contains(r.URL.Path, "/calendars/cal2/events"):
					if failSecondCalendar {
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
						return
					}
					_, _ = w.Write([]byte(`{"items":[{"id":"e3","start":{"dateTime":"2025-01-01T03:00:00Z"}}]}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer closeSvc()
			ctx := newCmdJSONContext(t)
			var runErr error
			jsonOut := captureStdout(t, func() {
				runErr = listAllCalendarsEvents(ctx, svc, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z", 1, "", true, false, "", "", "", "", nil, false, false, "", "", nil)
			})
			if failSecondCalendar {
				if runErr == nil || jsonOut != "" {
					t.Fatalf("partial result %q error %v", jsonOut, runErr)
				}
				return
			}
			if runErr != nil {
				t.Fatal(runErr)
			}
			var out struct {
				Events []map[string]any `json:"events"`
			}
			if err := json.Unmarshal([]byte(jsonOut), &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Events) != 3 {
				t.Fatalf("events: %q", jsonOut)
			}
		})
	}
}

func TestMCPCalendarAllCalendarsIncludesHidden(t *testing.T) {
	var normalCalls, allCalls, hiddenEvents int
	svc, closeSvc := newCalendarServiceForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/calendarList"):
			if r.URL.Query().Get("showHidden") == "true" {
				allCalls++
				_, _ = w.Write([]byte(`{"items":[{"id":"visible"},{"id":"hidden","hidden":true}]}`))
			} else {
				normalCalls++
				_, _ = w.Write([]byte(`{"items":[{"id":"visible"}]}`))
			}
		case strings.Contains(r.URL.Path, "/calendars/visible/events"):
			_, _ = w.Write([]byte(`{"items":[{"id":"visible-event","start":{"dateTime":"2025-01-01T01:00:00Z"}}]}`))
		case strings.Contains(r.URL.Path, "/calendars/hidden/events"):
			hiddenEvents++
			_, _ = w.Write([]byte(`{"items":[{"id":"hidden-event","start":{"dateTime":"2025-01-01T02:00:00Z"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer closeSvc()
	ctx := newCmdJSONContext(t)
	ordinary, err := listCalendarList(ctx, svc)
	if err != nil || len(ordinary) != 1 || ordinary[0].Id != "visible" {
		t.Fatalf("normal listing: %#v %v", ordinary, err)
	}
	jsonOut := captureStdout(t, func() {
		if err := listAllCalendarsEvents(ctx, svc, "2025-01-01T00:00:00Z", "2025-01-02T00:00:00Z", 10, "", true, false, "", "", "", "", nil, false, false, "", "", nil); err != nil {
			t.Fatal(err)
		}
	})
	var out struct {
		Events []map[string]any `json:"events"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &out); err != nil {
		t.Fatal(err)
	}
	if normalCalls != 1 || allCalls != 1 || hiddenEvents != 1 || len(out.Events) != 2 {
		t.Fatalf("normal=%d all=%d hiddenEvents=%d output=%s", normalCalls, allCalls, hiddenEvents, jsonOut)
	}
}

func TestMCPCompleteCalendarEventsOutputBound(t *testing.T) {
	args := []string{"calendar", "events", "--max", "2", "--all", "--all-pages"}
	cases := []struct {
		name      string
		data      any
		truncated bool
		wantError bool
	}{
		{"complete", map[string]any{"events": []any{map[string]any{"calendarId": "a"}, map[string]any{"calendarId": "b"}}, "nextPageTokens": []any{}}, false, false},
		{"too many calendars", map[string]any{"events": []any{1, 2, 3}}, false, true},
		{"truncated bytes", "partial JSON", true, true},
		{"unread pages", map[string]any{"events": []any{}, "nextPageTokens": []any{map[string]any{"calendarId": "x"}}}, false, true},
		{"invalid", "partial JSON", false, true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			err := validateCompleteCalendarEvents(tt.data, args, tt.truncated)
			if (err != nil) != tt.wantError {
				t.Fatalf("error=%v wantError=%v", err, tt.wantError)
			}
		})
	}
}
