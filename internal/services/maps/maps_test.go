package maps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestNativeMapsAllOperations(t *testing.T) {
	var calls atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/directions/v2:computeRoutes":
			if r.Method != "POST" || r.Header.Get("X-Goog-Api-Key") != "synthetic" {
				t.Error("Routes did not use expected credentials")
			}
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)

			if body["languageCode"] != "fr" || body["regionCode"] != "FR" || body["origin"].(map[string]any)["address"] != "A" || body["destination"].(map[string]any)["address"] != "B" {
				t.Error("directions fields lost", body)
			}

			if body["travelMode"] != "WALK" {
				t.Error("travel mode lost")
			}

			w.Write([]byte(`{"routes":[{"description":"Walk","distanceMeters":123,"duration":"60s"}]}`))
		case "/geocode/json":
			if r.URL.Query().Get("language") != "fr" || r.URL.Query().Get("region") != "FR" {
				t.Error("geocode locale lost")
			}

			if r.URL.Query().Get("key") != "synthetic" {
				t.Error("geocode key missing")
			}

			if r.URL.Query().Get("address") == "" && r.URL.Query().Get("latlng") != "0,0" {
				t.Error("geocode input lost")
			}

			w.Write([]byte(`{"status":"OK","results":[{"place_id":"p","formatted_address":"Somewhere"}]}`))
		case "/distancematrix/json":
			if r.URL.Query().Get("language") != "fr" || r.URL.Query().Get("region") != "FR" || r.URL.Query().Get("destinations") != "C" || r.URL.Query().Get("mode") != "walking" {
				t.Error("distance fields lost", r.URL.RawQuery)
			}

			if r.URL.Query().Get("origins") != "A|B" || r.URL.Query().Get("units") != "imperial" {
				t.Error("distance inputs lost")
			}

			w.Write([]byte(`{"status":"OK","rows":[{"elements":[{"status":"OK"}]}]}`))
		case "/places:searchText", "/places:searchNearby":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}

			if body["languageCode"] != "fr" || body["regionCode"] != "FR" {
				t.Error("Places locale lost", body)
			}

			circleKey := "locationRestriction"
			if r.URL.Path == "/places:searchText" {
				circleKey = "locationBias"

				if body["textQuery"] != "coffee" || body["pageSize"] != float64(5) || body["includedType"] != "restaurant" || body["openNow"] != true {
					t.Error("search fields lost", body)
				}
			} else if body["maxResultCount"] != float64(10) || body["rankPreference"] != "DISTANCE" || body["includedTypes"].([]any)[0] != "restaurant" {
				t.Error("nearby fields lost", body)
			}
			circle := body[circleKey].(map[string]any)["circle"].(map[string]any)

			center := circle["center"].(map[string]any)
			if circle["radius"] != float64(100) || center["latitude"] != float64(0) || center["longitude"] != float64(0) {
				t.Error("circle lost", circle)
			}

			if r.Header.Get("X-Goog-FieldMask") == "" {
				t.Error("missing explicit Places field mask")
			}

			w.Write([]byte(`{"places":[{"id":"p","displayName":{"text":"Place"},"formattedAddress":"Address"}]}`))
		case "/places/p":
			if r.URL.Query().Get("languageCode") != "fr" || r.URL.Query().Get("regionCode") != "FR" || !strings.Contains(r.Header.Get("X-Goog-FieldMask"), "reviews") {
				t.Error("details options lost")
			}

			w.Write([]byte(`{"id":"p","displayName":{"text":"Place"}}`))
		default:
			t.Error("unexpected provider path", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := Service{Key: "synthetic", MapsOptions: []googleapi.MapsClientOption{googleapi.WithMapsBaseURL(srv.URL)}, RoutesOptions: []googleapi.RoutesClientOption{googleapi.WithRoutesBaseURL(srv.URL)}, PlacesOptions: []googleapi.PlacesClientOption{googleapi.WithPlacesBaseURL(srv.URL)}}

	reg := registry.New()
	if err := s.Register(reg); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, args string }{
		{"maps_directions", `"origin":"A","destination":"B","mode":"walking"`},
		{"maps_distance", `"origins":["A","B"],"destinations":["C"],"units":"imperial","mode":"walking"`},
		{"maps_geocode", `"address":"A"`},
		{"maps_reverse_geocode", `"latitude":0,"longitude":0`},
		{"maps_places_search", `"query":"coffee","limit":5,"latitude":0,"longitude":0,"radius_meters":100,"included_type":"restaurant","open_now":true`},
		{"maps_places_nearby", `"latitude":0,"longitude":0,"radius_meters":100,"included_types":["restaurant"],"rank":"distance"`},
		{"maps_place_details", `"place_id":"p","include_reviews":true`},
	} {
		op, ok := reg.Get(tc.name)
		if !ok {
			t.Fatal(tc.name)
		}

		if op.Effect != "read" || op.MutatesProvider {
			t.Fatal("bad effect", tc.name)
		}

		result, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","language":"fr","region":"FR",`+tc.args+`}`))
		if err != nil {
			t.Fatal(tc.name, err)
		}

		b, err := json.Marshal(result)
		if err != nil || strings.Contains(string(b), "synthetic") {
			t.Fatal("key leaked", err)
		}
	}

	if calls.Load() != 7 {
		t.Fatal("missing provider requests", calls.Load())
	}
}

func TestMapsInvalidInputsDoNotReachProvider(t *testing.T) {
	s := Service{}

	reg := registry.New()
	if err := s.Register(reg); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, args string }{
		{"maps_directions", `"origin":"A","destination":"B","mode":"flying"`},
		{"maps_places_search", `"query":"coffee","latitude":1`},
		{"maps_places_search", `"query":"coffee","limit":21`},
		{"maps_places_nearby", `"latitude":91,"longitude":0,"radius_meters":100`},
		{"maps_distance", `"origins":[],"destinations":["C"]`},
		{"maps_place_details", `"place_id":""`},
	} {
		op, _ := reg.Get(tc.name)
		if _, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p",`+tc.args+`}`)); err == nil {
			t.Fatal("accepted invalid input", tc.name)
		}
	}

	op, _ := reg.Get("maps_directions")
	if err := op.Preflight(context.Background(), core.Access{}); err == nil {
		t.Fatal("missing Maps key accepted")
	}
}
