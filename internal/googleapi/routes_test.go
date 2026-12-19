package googleapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutesDirectionsMapsComputeRoutesOntoDirectionsEnvelope(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/directions/v2:computeRoutes" {
			http.NotFound(w, r)
			return
		}

		if r.Header.Get("X-Goog-Api-Key") != "k" || r.URL.RawQuery != "" {
			t.Errorf("key must travel only in the header: query=%q", r.URL.RawQuery)
		}

		mask := r.Header.Get("X-Goog-FieldMask")
		for _, f := range []string{"routes.legs.distanceMeters", "routes.legs.duration", "routes.description"} {
			if !strings.Contains(mask, f) {
				t.Errorf("field mask %q lacks %s", mask, f)
			}
		}
		var body map[string]any

		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["origin"].(map[string]any)["address"] != "1 Example St, Springfield" ||
			body["travelMode"] != "DRIVE" || body["routingPreference"] != "TRAFFIC_UNAWARE" || body["regionCode"] != "us" {
			t.Errorf("unexpected body: %v", body)
		}
		_, _ = w.Write([]byte(`{"routes":[{"description":"US-290 E","distanceMeters":32187,"duration":"1310s",
			"legs":[{"distanceMeters":32187,"duration":"1310s","localizedValues":{"distance":{"text":"20.0 mi"},"duration":{"text":"22 mins"}}}]}]}`))
	}))
	defer srv.Close()

	c := NewRoutesClient("k", WithRoutesBaseURL(srv.URL))

	resp, err := c.Directions(context.Background(), "1 Example St, Springfield", "2 Sample Ave, Springfield",
		MapsDirectionsOptions{Mode: "driving", Region: "us"})
	if err != nil {
		t.Fatal(err)
	}

	if resp.Status != "OK" || len(resp.Routes) != 1 || len(resp.Routes[0].Legs) != 1 {
		t.Fatalf("shape: %+v", resp)
	}

	leg := resp.Routes[0].Legs[0]
	if resp.Routes[0].Summary != "US-290 E" || leg.Distance.Value != 32187 || leg.Distance.Text != "20.0 mi" ||
		leg.Duration.Value != 1310 || leg.Duration.Text != "22 mins" || leg.EndAddress != "2 Sample Ave, Springfield" {
		t.Fatalf("leg: %+v route: %+v", leg, resp.Routes[0])
	}
}

func TestRoutesDirectionsSendsPlaceIDAndLatLngAsStructuredWaypoints(t *testing.T) {
	var body map[string]map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"routes":[{"distanceMeters":1,"duration":"1s"}]}`))
	}))
	defer srv.Close()

	if _, err := NewRoutesClient("k", WithRoutesBaseURL(srv.URL)).Directions(context.Background(), "place_id:ChIJsynthetic", " 40.5, -73.25 ", MapsDirectionsOptions{}); err != nil {
		t.Fatal(err)
	}

	if body["origin"]["placeId"] != "ChIJsynthetic" || body["origin"]["address"] != nil {
		t.Errorf("origin: %v", body["origin"])
	}

	ll, _ := body["destination"]["location"].(map[string]any)["latLng"].(map[string]any)
	if ll["latitude"] != 40.5 || ll["longitude"] != -73.25 || body["destination"]["address"] != nil {
		t.Errorf("destination: %v", body["destination"])
	}
}

func TestRoutesWaypointKeepsNonCoordinateTextAsAddress(t *testing.T) {
	for _, raw := range []string{"Springfield, IL", "91.0,10.0", "1,2,3", "place_id:", "12 Main St, 5"} {
		if wp := newRoutesWaypoint(raw); wp.Address != raw || wp.PlaceID != "" || wp.Location != nil {
			t.Errorf("%q -> %+v", raw, wp)
		}
	}
}

func TestRoutesDirectionsFallbacksWithoutLocalizedValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"routes":[{"distanceMeters":5000,"duration":"4000.4s"}]}`))
	}))
	defer srv.Close()

	resp, err := NewRoutesClient("k", WithRoutesBaseURL(srv.URL)).Directions(context.Background(), "a", "b", MapsDirectionsOptions{Mode: "walking"})
	if err != nil {
		t.Fatal(err)
	}

	leg := resp.Routes[0].Legs[0]
	if leg.Duration.Value != 4000 || leg.Duration.Text != "1 hours 7 mins" || leg.Distance.Text != "5.0 km" {
		t.Fatalf("fallback leg: %+v", leg)
	}
}

func TestRoutesDirectionsZeroResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) }))
	defer srv.Close()

	resp, err := NewRoutesClient("k", WithRoutesBaseURL(srv.URL)).Directions(context.Background(), "a", "b", MapsDirectionsOptions{})
	if err != nil || resp.Status != "ZERO_RESULTS" || len(resp.Routes) != 0 {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestRoutesDirectionsErrorNeverEchoesKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"status":"PERMISSION_DENIED","message":"Requests to this API routes.googleapis.com method google.maps.routing.v2.Routes.ComputeRoutes are blocked."}}`))
	}))
	defer srv.Close()

	_, err := NewRoutesClient("secret-key-value", WithRoutesBaseURL(srv.URL)).Directions(context.Background(), "a", "b", MapsDirectionsOptions{})
	if !errors.Is(err, errMapsAPI) || !strings.Contains(err.Error(), "PERMISSION_DENIED") || strings.Contains(err.Error(), "secret-key-value") {
		t.Fatalf("err=%v", err)
	}
}

func TestRoutesDirectionsRequiresKeyAndKnownMode(t *testing.T) {
	if _, err := NewRoutesClient("").Directions(context.Background(), "a", "b", MapsDirectionsOptions{}); !errors.Is(err, errMissingMapsAPIKey) {
		t.Fatalf("missing key err=%v", err)
	}

	if _, err := NewRoutesClient("k").Directions(context.Background(), "a", "b", MapsDirectionsOptions{Mode: "hoverboard"}); err == nil {
		t.Fatal("expected mode error")
	}
}
