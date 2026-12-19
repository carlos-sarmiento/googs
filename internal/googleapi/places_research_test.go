package googleapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func placesResearchFixture() map[string]any {
	return map[string]any{
		"id":               "ChIJmercato",
		"displayName":      map[string]any{"text": "Mercato"},
		"formattedAddress": "352 W 39th St, New York, NY 10018, USA",
		"googleMapsUri":    "https://maps.google.com/?cid=1",
		"location":         map[string]any{"latitude": 40.7562, "longitude": -73.9936},
		"rating":           4.5,
		"userRatingCount":  1234,
		"priceLevel":       "PRICE_LEVEL_MODERATE",
		"businessStatus":   "OPERATIONAL",
		"primaryType":      "italian_restaurant",
		"utcOffsetMinutes": -240,
		"currentOpeningHours": map[string]any{
			"openNow": true,
			"weekdayDescriptions": []string{
				"Monday: 12:00 – 10:00 PM", "Tuesday: 12:00 – 10:00 PM", "Wednesday: 12:00 – 10:30 PM",
				"Thursday: 12:00 – 10:30 PM", "Friday: 12:00 – 11:00 PM", "Saturday: 12:00 – 11:00 PM", "Sunday: 12:00 – 10:00 PM",
			},
			"periods": []map[string]any{
				{"open": map[string]any{"day": 1, "hour": 12, "minute": 0}, "close": map[string]any{"day": 1, "hour": 22, "minute": 0}},
				{"open": map[string]any{"day": 2, "hour": 12, "minute": 0}, "close": map[string]any{"day": 2, "hour": 22, "minute": 0}},
			},
		},
		"editorialSummary": map[string]any{"text": "Rustic Italian"},
		"reviews": []map[string]any{{
			"rating": 5, "text": map[string]any{"text": "Great pasta"},
			"relativePublishTimeDescription": "a week ago", "authorAttribution": map[string]any{"displayName": "A. Diner"},
		}},
	}
}

func TestSearchPlacesSendsBoundedRequestAndParsesResearchFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/places:searchText" {
			http.NotFound(w, r)
			return
		}

		mask := r.Header.Get("X-Goog-FieldMask")
		if !strings.Contains(mask, "places.currentOpeningHours") || !strings.Contains(mask, "places.rating") || strings.Contains(mask, "reviews") {
			t.Errorf("field mask = %q", mask)
		}
		var body map[string]any

		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["textQuery"] != "Mercato" || body["pageSize"] != float64(3) || body["includedType"] != "restaurant" || body["openNow"] != true {
			t.Errorf("body = %v", body)
		}

		circle := body["locationBias"].(map[string]any)["circle"].(map[string]any)
		if circle["radius"] != float64(700) {
			t.Errorf("bias = %v", circle)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"places": []any{placesResearchFixture(), placesResearchFixture(), placesResearchFixture(), placesResearchFixture()}})
	}))
	defer srv.Close()
	c := NewPlacesClient("k", WithPlacesBaseURL(srv.URL))
	// 2026-10-21 03:00 UTC is Tuesday 23:00 in UTC-4.
	now := time.Date(2026, 10, 21, 3, 0, 0, 0, time.UTC)

	got, err := c.SearchPlaces(context.Background(), "Mercato", PlacesSearchOptions{
		Limit: 3, Bias: &PlaceCircle{Latitude: 40.7566, Longitude: -73.9929, RadiusM: 700}, IncludedType: "restaurant", OpenNow: true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 3 {
		t.Fatalf("limit not enforced: %d", len(got))
	}

	p := got[0]
	if p.TodayHours != "Tuesday: 12:00–22:00" || p.OpenNow == nil || !*p.OpenNow || *p.Rating != 4.5 || *p.RatingCount != 1234 {
		t.Fatalf("place = %+v", p)
	}

	if p.DistanceM == nil || *p.DistanceM < 50 || *p.DistanceM > 100 {
		t.Fatalf("distance = %v", p.DistanceM)
	}
}

func TestNearbyPlacesRestrictsToCircle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/places:searchNearby" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any

		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["maxResultCount"] != float64(10) || body["rankPreference"] != "DISTANCE" {
			t.Errorf("body = %v", body)
		}

		if types, _ := body["includedTypes"].([]any); len(types) != 1 || types[0] != "restaurant" {
			t.Errorf("types = %v", body["includedTypes"])
		}

		if _, ok := body["locationRestriction"].(map[string]any)["circle"]; !ok {
			t.Errorf("restriction = %v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"places": []any{placesResearchFixture()}})
	}))
	defer srv.Close()
	c := NewPlacesClient("k", WithPlacesBaseURL(srv.URL))

	got, err := c.NearbyPlaces(context.Background(), PlacesNearbyOptions{
		Center: PlaceCircle{Latitude: 40.7566, Longitude: -73.9929, RadiusM: 700}, IncludedTypes: []string{"restaurant"}, Limit: 10, Rank: "distance",
	}, time.Now())
	if err != nil || len(got) != 1 || got[0].DistanceM == nil {
		t.Fatalf("got %+v err %v", got, err)
	}
}

func TestPlaceDetailsRequestsReviewsOnlyWhenAsked(t *testing.T) {
	var masks []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/places/ChIJmercato" {
			http.NotFound(w, r)
			return
		}
		masks = append(masks, r.Header.Get("X-Goog-FieldMask"))
		_ = json.NewEncoder(w).Encode(placesResearchFixture())
	}))
	defer srv.Close()
	c := NewPlacesClient("k", WithPlacesBaseURL(srv.URL))

	got, err := c.PlaceDetails(context.Background(), "places/ChIJmercato", PlaceDetailOptions{IncludeReviews: true}, time.Now())
	if err != nil || len(got.Reviews) != 1 || got.Reviews[0].Author != "A. Diner" || got.Summary != "Rustic Italian" {
		t.Fatalf("got %+v err %v", got, err)
	}

	if _, err := c.PlaceDetails(context.Background(), "ChIJmercato", PlaceDetailOptions{}, time.Now()); err != nil {
		t.Fatal(err)
	}

	if !strings.HasSuffix(masks[0], ",reviews") || strings.Contains(masks[1], "reviews") || strings.Contains(masks[0], "places.") {
		t.Fatalf("masks = %q", masks)
	}
}

func TestPlacesResearchValidation(t *testing.T) {
	c := NewPlacesClient("k", WithPlacesBaseURL("http://127.0.0.1:9"))

	ctx := context.Background()
	if _, err := c.SearchPlaces(ctx, "x", PlacesSearchOptions{Limit: 21}, time.Now()); err == nil {
		t.Fatal("accepted limit 21")
	}

	if _, err := c.SearchPlaces(ctx, "x", PlacesSearchOptions{Limit: 1, IncludedType: "Restaurant;"}, time.Now()); err == nil {
		t.Fatal("accepted bad type")
	}

	for _, circle := range []PlaceCircle{{91, 0, 10}, {0, 181, 10}, {0, 0, 0}, {0, 0, 50001}} {
		if _, err := c.NearbyPlaces(ctx, PlacesNearbyOptions{Center: circle, Limit: 1}, time.Now()); err == nil {
			t.Fatalf("accepted circle %+v", circle)
		}
	}

	if _, err := c.NearbyPlaces(ctx, PlacesNearbyOptions{Center: PlaceCircle{0, 0, 10}, Limit: 1, Rank: "best"}, time.Now()); err == nil {
		t.Fatal("accepted bad rank")
	}
}

func TestTodayHoursUsesStructuredPeriodsInPlaceTime(t *testing.T) {
	period := func(day, oh, om, ch, cm int) placePeriod {
		return placePeriod{Open: &placePoint{day, oh, om}, Close: &placePoint{day, ch, cm}}
	}
	// Wednesday is day 3; split lunch and dinner service.
	periods := []placePeriod{period(2, 9, 0, 17, 0), period(3, 11, 30, 14, 0), period(3, 17, 0, 23, 30)}
	if got := todayHours(periods, nil, time.Now()); got != "" {
		t.Fatalf("guessed without offset: %q", got)
	}
	offset := 540 // Tokyo: 2026-10-20 20:00 UTC is Wednesday 05:00 local.

	at := time.Date(2026, 10, 20, 20, 0, 0, 0, time.UTC)
	if got := todayHours(periods, &offset, at); got != "Wednesday: 11:30–14:00, 17:00–23:30" {
		t.Fatalf("got %q", got)
	}

	if got := todayHours(periods[:1], &offset, at); got != "Wednesday: closed" {
		t.Fatalf("got %q", got)
	}

	always := []placePeriod{{Open: &placePoint{0, 0, 0}}}
	if got := todayHours(always, &offset, at); got != "Wednesday: open 24 hours" {
		t.Fatalf("got %q", got)
	}

	if got := todayHours(nil, &offset, at); got != "" {
		t.Fatalf("invented hours: %q", got)
	}
}

func TestListFieldMaskOmitsEditorialSummary(t *testing.T) {
	if mask := placesFieldMask(true, false); strings.Contains(mask, "editorialSummary") || strings.Contains(mask, "reviews") {
		t.Fatalf("list mask = %s", mask)
	}

	if mask := placesFieldMask(false, true); !strings.Contains(mask, "editorialSummary") || !strings.Contains(mask, "reviews") {
		t.Fatalf("details mask = %s", mask)
	}
}
