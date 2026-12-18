package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
)

func calendarRoutingRequest(args map[string]any) mcp.CallToolRequest {
	return mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}}
}

func TestCalendarRoutingRegistrationAndArguments(t *testing.T) {
	found := map[string]bool{}
	for _, spec := range mcpAllTools() {
		if spec.Name != "calendar_calendars" && spec.Name != "maps_directions" {
			continue
		}
		found[spec.Name] = true
		if spec.Risk != mcpRiskRead {
			t.Fatalf("write classification: %s", spec.Name)
		}
		data, err := json.Marshal(newMCPTool(spec))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "\"readOnlyHint\":true") || !strings.Contains(string(data), "\"additionalProperties\":false") {
			t.Fatalf("unsafe schema: %s", data)
		}
	}
	if len(found) != 2 {
		t.Fatalf("missing actual registered tools: %v", found)
	}
	args, err := mcpCalendarCalendarsTool().BuildArgs(calendarRoutingRequest(map[string]any{"all_pages": true}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(args, []string{"calendar", "calendars", "--include-hidden", "--all-pages"}) {
		t.Fatalf("calendar args: %q", args)
	}
	args, err = mcpMapsDirectionsTool().BuildArgs(calendarRoutingRequest(map[string]any{"origin": "--unsafe", "destination": "Clinic"}))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(args, []string{"maps", "directions", "--origin=--unsafe", "--destination=Clinic", "--mode=driving"}) {
		t.Fatalf("unsafe route args: %q", args)
	}
}

func TestCalendarRoutingInvalidInputs(t *testing.T) {
	for _, args := range []map[string]any{{"all_pages": "true"}, {"all_pages": nil}, {"argv": []string{"--unsafe"}}} {
		if _, err := mcpCalendarCalendarsTool().BuildArgs(calendarRoutingRequest(args)); err == nil {
			t.Fatalf("accepted calendar inputs: %v", args)
		}
	}
	for _, args := range []map[string]any{
		{"origin": "home"},
		{"origin": " ", "destination": "clinic"},
		{"origin": 123, "destination": "clinic"},
		{"origin": "home", "destination": "clinic", "mode": "transit"},
		{"origin": "home", "destination": "clinic", "argv": []string{}},
		{"origin": "home\n--unsafe", "destination": "clinic"},
		{"origin": strings.Repeat("x", 601), "destination": "clinic"},
	} {
		if _, err := mcpMapsDirectionsTool().BuildArgs(calendarRoutingRequest(args)); err == nil {
			t.Fatalf("accepted route inputs: %v", args)
		}
	}
}

func TestCalendarRoutingCompleteListOrFail(t *testing.T) {
	for _, scenario := range []string{"complete", "error", "loop"} {
		t.Run(scenario, func(t *testing.T) {
			pages := 0
			svc, closeSvc := newCalendarServiceForTest(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				pages++
				requireQuery(t, r, "showHidden", "true")
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Query().Get("pageToken") == "" {
					_, _ = w.Write([]byte(`{"items":[{"id":"personal","summary":"Personal"}],"nextPageToken":"next"}`))
					return
				}
				if scenario == "error" {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"code":400,"message":"fixture failure"}}`))
					return
				}
				if scenario == "loop" {
					_, _ = w.Write([]byte(`{"items":[],"nextPageToken":"next"}`))
					return
				}
				_, _ = w.Write([]byte(`{"items":[{"id":"hidden","summary":"Hidden","hidden":true},{"id":"fb","summary":"FB"}]}`))
			}))
			defer closeSvc()
			args, err := mcpCalendarCalendarsTool().BuildArgs(calendarRoutingRequest(map[string]any{"all_pages": true}))
			if err != nil {
				t.Fatal(err)
			}
			result := executeWithCalendarTestService(t, append([]string{"--json", "--account", "synthetic"}, args...), svc)
			if scenario != "complete" {
				if result.err == nil {
					t.Fatalf("partial success: %+v", result)
				}
				requireOnlyErrorEnvelope(t, result.stdout)
				return
			}
			if result.err != nil {
				t.Fatal(result.err)
			}
			var out struct {
				Calendars     []map[string]any `json:"calendars"`
				NextPageToken string           `json:"nextPageToken"`
			}
			if err := json.Unmarshal([]byte(result.stdout), &out); err != nil {
				t.Fatal(err)
			}
			if pages != 2 || len(out.Calendars) != 3 || out.NextPageToken != "" {
				t.Fatalf("incomplete list: %s", result.stdout)
			}
		})
	}
}

func TestCalendarRoutingDirectionsCLIEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/directions/v2:computeRoutes" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Origin      struct{ Address string } `json:"origin"`
			Destination struct{ Address string } `json:"destination"`
			TravelMode  string                   `json:"travelMode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		if body.Origin.Address != "home" || body.Destination.Address != "clinic" || body.TravelMode != "DRIVE" {
			t.Errorf("unexpected routes request: %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"routes":[{"legs":[{"distanceMeters":8000,"duration":"600s"}]}]}`))
	}))
	defer srv.Close()
	t.Setenv("GOG_PLACES_API_KEY", "synthetic-test-key")
	t.Setenv("GOG_ROUTES_BASE_URL", srv.URL)
	args, err := mcpMapsDirectionsTool().BuildArgs(calendarRoutingRequest(map[string]any{"origin": "home", "destination": "clinic"}))
	if err != nil {
		t.Fatal(err)
	}
	result := executeWithTestRuntime(t, append([]string{"--json"}, args...), nil)
	if result.err != nil {
		t.Fatal(result.err)
	}
	var out struct {
		Directions struct {
			Routes []struct {
				Legs []struct {
					Duration struct {
						Value int `json:"value"`
					} `json:"duration"`
				} `json:"legs"`
			} `json:"routes"`
		} `json:"directions"`
	}
	if err := json.Unmarshal([]byte(result.stdout), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Directions.Routes) != 1 || len(out.Directions.Routes[0].Legs) != 1 || out.Directions.Routes[0].Legs[0].Duration.Value != 600 {
		t.Fatalf("duration envelope drift: %s", result.stdout)
	}
}

// requireOnlyErrorEnvelope accepts empty stdout or a single gog JSON error
// envelope, so a failed listing never leaks partial calendar data.
func requireOnlyErrorEnvelope(t *testing.T, stdout string) {
	t.Helper()
	if strings.TrimSpace(stdout) == "" {
		return
	}
	var envelope map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(stdout))
	if err := dec.Decode(&envelope); err != nil || len(envelope) != 1 || envelope["error"] == nil || dec.More() {
		t.Fatalf("partial success: stdout is not a single error envelope: %q", stdout)
	}
}
