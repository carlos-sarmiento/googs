package googleapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Bounds shared by the research-oriented Places commands and MCP tools.
const (
	PlacesMaxResults     = 20
	PlacesMaxRadiusM     = 50000.0
	PlacesMaxReviews     = 5
	placesSearchFieldTag = "places."
)

var (
	errInvalidPlacesLimit  = errors.New("places result limit must be 1 through 20")
	errInvalidPlacesCenter = errors.New("places center must be finite latitude -90..90 and longitude -180..180")
	errInvalidPlacesRadius = errors.New("places radius must be greater than 0 and at most 50000 meters")
	errInvalidPlacesRank   = errors.New("places rank must be distance or popularity")
	errInvalidPlacesType   = errors.New("places type must be a lowercase Google place type")
)

// placeResearchFields is shared by search, nearby, and details. Reviews are
// requested only by details, and only when explicitly asked for.
var placeResearchFields = []string{
	"id",
	"displayName",
	"formattedAddress",
	"googleMapsUri",
	"location",
	"rating",
	"userRatingCount",
	"priceLevel",
	"businessStatus",
	"primaryType",
	"types",
	"nationalPhoneNumber",
	"websiteUri",
	"utcOffsetMinutes",
	"currentOpeningHours",
	"regularOpeningHours",
}

// PlaceCircle is a center point and radius in meters.
type PlaceCircle struct {
	Latitude  float64
	Longitude float64
	RadiusM   float64
}

// PlacesSearchOptions controls a multi-result text search.
type PlacesSearchOptions struct {
	PlacesLookupOptions
	Limit        int
	Bias         *PlaceCircle
	IncludedType string
	OpenNow      bool
}

// PlacesNearbyOptions controls a radius-restricted nearby search.
type PlacesNearbyOptions struct {
	PlacesLookupOptions
	Center        PlaceCircle
	IncludedTypes []string
	Limit         int
	Rank          string
}

// PlaceDetailOptions controls a rich details lookup.
type PlaceDetailOptions struct {
	PlacesLookupOptions
	IncludeReviews bool
}

// PlaceLocation is a WGS84 coordinate.
type PlaceLocation struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

// PlaceReview is one Google review in the order Google returns it.
type PlaceReview struct {
	Rating        float64 `json:"rating,omitempty"`
	Text          string  `json:"text,omitempty"`
	Author        string  `json:"author,omitempty"`
	RelativeTime  string  `json:"relative_time,omitempty"`
	PublishedTime string  `json:"publish_time,omitempty"`
}

// PlaceResult is the research view of one place.
type PlaceResult struct {
	ID               string         `json:"id"`
	Name             string         `json:"name,omitempty"`
	FormattedAddress string         `json:"formatted_address,omitempty"`
	GoogleMapsURI    string         `json:"google_maps_uri,omitempty"`
	Location         *PlaceLocation `json:"location,omitempty"`
	DistanceM        *int           `json:"distance_m,omitempty"`
	Rating           *float64       `json:"rating,omitempty"`
	RatingCount      *int           `json:"user_rating_count,omitempty"`
	PriceLevel       string         `json:"price_level,omitempty"`
	BusinessStatus   string         `json:"business_status,omitempty"`
	PrimaryType      string         `json:"primary_type,omitempty"`
	Types            []string       `json:"types,omitempty"`
	Phone            string         `json:"phone,omitempty"`
	Website          string         `json:"website,omitempty"`
	OpenNow          *bool          `json:"open_now,omitempty"`
	TodayHours       string         `json:"today_hours,omitempty"`
	WeeklyHours      []string       `json:"weekly_hours,omitempty"`
	Summary          string         `json:"summary,omitempty"`
	Reviews          []PlaceReview  `json:"reviews,omitempty"`
}

//nolint:tagliatelle // Google Places API uses lowerCamelCase JSON fields.
type placeResearchResponse struct {
	ID          string `json:"id"`
	DisplayName struct {
		Text string `json:"text"`
	} `json:"displayName"`
	FormattedAddress string `json:"formattedAddress"`
	GoogleMapsURI    string `json:"googleMapsUri"`
	Location         *struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
	} `json:"location"`
	Rating              *float64            `json:"rating"`
	UserRatingCount     *int                `json:"userRatingCount"`
	PriceLevel          string              `json:"priceLevel"`
	BusinessStatus      string              `json:"businessStatus"`
	PrimaryType         string              `json:"primaryType"`
	Types               []string            `json:"types"`
	NationalPhoneNumber string              `json:"nationalPhoneNumber"`
	WebsiteURI          string              `json:"websiteUri"`
	UTCOffsetMinutes    *int                `json:"utcOffsetMinutes"`
	CurrentOpeningHours *placeOpeningHours  `json:"currentOpeningHours"`
	RegularOpeningHours *placeOpeningHours  `json:"regularOpeningHours"`
	EditorialSummary    *placeLocalizedText `json:"editorialSummary"`
	Reviews             []struct {
		Rating                         float64             `json:"rating"`
		Text                           *placeLocalizedText `json:"text"`
		OriginalText                   *placeLocalizedText `json:"originalText"`
		RelativePublishTimeDescription string              `json:"relativePublishTimeDescription"`
		PublishTime                    string              `json:"publishTime"`
		AuthorAttribution              struct {
			DisplayName string `json:"displayName"`
		} `json:"authorAttribution"`
	} `json:"reviews"`
}

//nolint:tagliatelle // Google Places API uses lowerCamelCase JSON fields.
type placeOpeningHours struct {
	OpenNow             *bool         `json:"openNow"`
	WeekdayDescriptions []string      `json:"weekdayDescriptions"`
	Periods             []placePeriod `json:"periods"`
}

type placePeriod struct {
	Open  *placePoint `json:"open"`
	Close *placePoint `json:"close"`
}

type placePoint struct {
	Day    int `json:"day"`
	Hour   int `json:"hour"`
	Minute int `json:"minute"`
}

type placeLocalizedText struct {
	Text string `json:"text"`
}

// SearchPlaces runs a Places Text Search and returns up to Limit results.
func (c *PlacesClient) SearchPlaces(ctx context.Context, query string, opts PlacesSearchOptions, now time.Time) ([]PlaceResult, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errEmptyPlacesTextSearch
	}

	if err := validatePlacesLimit(opts.Limit); err != nil {
		return nil, err
	}
	body := map[string]any{"textQuery": query, "pageSize": opts.Limit}
	addPlacesLocale(body, opts.PlacesLookupOptions)

	if opts.Bias != nil {
		if err := validatePlaceCircle(*opts.Bias); err != nil {
			return nil, err
		}
		body["locationBias"] = placeCircleBody(*opts.Bias)
	}

	if t := strings.TrimSpace(opts.IncludedType); t != "" {
		if err := validatePlaceType(t); err != nil {
			return nil, err
		}
		body["includedType"] = t
	}

	if opts.OpenNow {
		body["openNow"] = true
	}

	var resp struct {
		Places []placeResearchResponse `json:"places"`
	}
	if err := c.doJSON(ctx, http.MethodPost, c.baseURL+"/places:searchText", body, placesFieldMask(true, false), &resp); err != nil {
		return nil, err
	}

	return placeResults(resp.Places, opts.Bias, opts.Limit, now), nil
}

// NearbyPlaces runs a Places Nearby Search restricted to a circle.
func (c *PlacesClient) NearbyPlaces(ctx context.Context, opts PlacesNearbyOptions, now time.Time) ([]PlaceResult, error) {
	if err := validatePlaceCircle(opts.Center); err != nil {
		return nil, err
	}

	if err := validatePlacesLimit(opts.Limit); err != nil {
		return nil, err
	}
	body := map[string]any{
		"maxResultCount":      opts.Limit,
		"locationRestriction": placeCircleBody(opts.Center),
	}
	addPlacesLocale(body, opts.PlacesLookupOptions)

	if len(opts.IncludedTypes) > 0 {
		types := make([]string, 0, len(opts.IncludedTypes))
		for _, raw := range opts.IncludedTypes {
			t := strings.TrimSpace(raw)
			if err := validatePlaceType(t); err != nil {
				return nil, err
			}
			types = append(types, t)
		}
		body["includedTypes"] = types
	}

	switch strings.ToLower(strings.TrimSpace(opts.Rank)) {
	case "", "popularity":
		body["rankPreference"] = "POPULARITY"
	case "distance":
		body["rankPreference"] = "DISTANCE"
	default:
		return nil, errInvalidPlacesRank
	}

	var resp struct {
		Places []placeResearchResponse `json:"places"`
	}
	if err := c.doJSON(ctx, http.MethodPost, c.baseURL+"/places:searchNearby", body, placesFieldMask(true, false), &resp); err != nil {
		return nil, err
	}
	center := opts.Center

	return placeResults(resp.Places, &center, opts.Limit, now), nil
}

// PlaceDetails returns the research view of one place.
func (c *PlacesClient) PlaceDetails(ctx context.Context, placeID string, opts PlaceDetailOptions, now time.Time) (*PlaceResult, error) {
	placeID = normalizePlaceID(placeID)
	if placeID == "" {
		return nil, errEmptyPlaceID
	}

	u, err := url.Parse(c.baseURL + "/places/" + url.PathEscape(placeID))
	if err != nil {
		return nil, fmt.Errorf("build Places details URL: %w", err)
	}

	q := u.Query()
	if opts.LanguageCode != "" {
		q.Set("languageCode", opts.LanguageCode)
	}

	if opts.RegionCode != "" {
		q.Set("regionCode", opts.RegionCode)
	}
	u.RawQuery = q.Encode()

	var resp placeResearchResponse
	if err := c.doJSON(ctx, http.MethodGet, u.String(), nil, placesFieldMask(false, opts.IncludeReviews), &resp); err != nil {
		return nil, err
	}

	result := resp.result(nil, now)
	if result.ID == "" {
		result.ID = placeID
	}

	return &result, nil
}

func placesFieldMask(list bool, reviews bool) string {
	fields := append([]string{}, placeResearchFields...)
	if !list {
		// editorialSummary moves a request to the Places Pro/Enterprise
		// SKU tier, so only single-place details request it.
		fields = append(fields, "editorialSummary")
	}

	if reviews {
		fields = append(fields, "reviews")
	}

	if list {
		for i, field := range fields {
			fields[i] = placesSearchFieldTag + field
		}
	}

	return strings.Join(fields, ",")
}

func addPlacesLocale(body map[string]any, opts PlacesLookupOptions) {
	if v := strings.TrimSpace(opts.LanguageCode); v != "" {
		body["languageCode"] = v
	}

	if v := strings.TrimSpace(opts.RegionCode); v != "" {
		body["regionCode"] = v
	}
}

func placeCircleBody(c PlaceCircle) map[string]any {
	return map[string]any{"circle": map[string]any{
		"center": map[string]any{"latitude": c.Latitude, "longitude": c.Longitude},
		"radius": c.RadiusM,
	}}
}

func validatePlacesLimit(limit int) error {
	if limit < 1 || limit > PlacesMaxResults {
		return errInvalidPlacesLimit
	}

	return nil
}

// ValidatePlaceCircle reports whether a center and radius are usable.
func ValidatePlaceCircle(c PlaceCircle) error { return validatePlaceCircle(c) }

func validatePlaceCircle(c PlaceCircle) error {
	if math.IsNaN(c.Latitude) || math.IsNaN(c.Longitude) || math.IsInf(c.Latitude, 0) || math.IsInf(c.Longitude, 0) ||
		c.Latitude < -90 || c.Latitude > 90 || c.Longitude < -180 || c.Longitude > 180 {
		return errInvalidPlacesCenter
	}

	if math.IsNaN(c.RadiusM) || c.RadiusM <= 0 || c.RadiusM > PlacesMaxRadiusM {
		return errInvalidPlacesRadius
	}

	return nil
}

// ValidatePlaceType reports whether a value looks like a Google place type.
func ValidatePlaceType(t string) error { return validatePlaceType(t) }

func validatePlaceType(t string) error {
	if t == "" || len(t) > 64 {
		return errInvalidPlacesType
	}

	for _, r := range t {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return errInvalidPlacesType
		}
	}

	return nil
}

func placeResults(items []placeResearchResponse, origin *PlaceCircle, limit int, now time.Time) []PlaceResult {
	out := make([]PlaceResult, 0, len(items))
	for _, item := range items {
		if len(out) >= limit {
			break
		}
		out = append(out, item.result(origin, now))
	}

	return out
}

func (p placeResearchResponse) result(origin *PlaceCircle, now time.Time) PlaceResult {
	r := PlaceResult{
		ID:               strings.TrimSpace(p.ID),
		Name:             strings.TrimSpace(p.DisplayName.Text),
		FormattedAddress: strings.TrimSpace(p.FormattedAddress),
		GoogleMapsURI:    strings.TrimSpace(p.GoogleMapsURI),
		Rating:           p.Rating,
		RatingCount:      p.UserRatingCount,
		PriceLevel:       strings.TrimSpace(p.PriceLevel),
		BusinessStatus:   strings.TrimSpace(p.BusinessStatus),
		PrimaryType:      strings.TrimSpace(p.PrimaryType),
		Types:            p.Types,
		Phone:            strings.TrimSpace(p.NationalPhoneNumber),
		Website:          strings.TrimSpace(p.WebsiteURI),
	}
	if p.Location != nil {
		r.Location = &PlaceLocation{Latitude: p.Location.Latitude, Longitude: p.Location.Longitude}
		if origin != nil {
			d := int(math.Round(haversineMeters(origin.Latitude, origin.Longitude, p.Location.Latitude, p.Location.Longitude)))
			r.DistanceM = &d
		}
	}

	if p.CurrentOpeningHours != nil && p.CurrentOpeningHours.OpenNow != nil {
		r.OpenNow = p.CurrentOpeningHours.OpenNow
	} else if p.RegularOpeningHours != nil {
		r.OpenNow = p.RegularOpeningHours.OpenNow
	}

	hours := p.CurrentOpeningHours
	if hours == nil || (len(hours.WeekdayDescriptions) == 0 && len(hours.Periods) == 0) {
		hours = p.RegularOpeningHours
	}

	if hours != nil {
		if len(hours.WeekdayDescriptions) > 0 {
			r.WeeklyHours = hours.WeekdayDescriptions
		}
		r.TodayHours = todayHours(hours.Periods, p.UTCOffsetMinutes, now)
	}

	if p.EditorialSummary != nil {
		r.Summary = strings.TrimSpace(p.EditorialSummary.Text)
	}

	for _, review := range p.Reviews {
		if len(r.Reviews) >= PlacesMaxReviews {
			break
		}

		text := ""
		if review.Text != nil {
			text = review.Text.Text
		} else if review.OriginalText != nil {
			text = review.OriginalText.Text
		}
		r.Reviews = append(r.Reviews, PlaceReview{
			Rating:        review.Rating,
			Text:          strings.TrimSpace(text),
			Author:        strings.TrimSpace(review.AuthorAttribution.DisplayName),
			RelativeTime:  strings.TrimSpace(review.RelativePublishTimeDescription),
			PublishedTime: strings.TrimSpace(review.PublishTime),
		})
	}

	return r
}

// todayHours builds the place-local line for today from structured periods.
// weekdayDescriptions are not used: their order and week start depend on the
// request locale. Period days are fixed (0 = Sunday). Without a UTC offset or
// any periods the line is omitted rather than guessed.
func todayHours(periods []placePeriod, utcOffsetMinutes *int, now time.Time) string {
	if utcOffsetMinutes == nil || len(periods) == 0 {
		return ""
	}
	local := now.UTC().Add(time.Duration(*utcOffsetMinutes) * time.Minute)
	day := int(local.Weekday())
	label := local.Weekday().String() + ": "
	ranges := make([]string, 0, 2)

	for _, period := range periods {
		if period.Open == nil {
			continue
		}

		if period.Close == nil {
			// Google represents always-open places as one open-only period.
			return label + "open 24 hours"
		}

		if period.Open.Day != day {
			continue
		}
		ranges = append(ranges, fmt.Sprintf("%02d:%02d–%02d:%02d",
			period.Open.Hour, period.Open.Minute, period.Close.Hour, period.Close.Minute))
	}

	if len(ranges) == 0 {
		return label + "closed"
	}

	return label + strings.Join(ranges, ", ")
}

func haversineMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const earthRadiusM = 6371008.8
	rad := math.Pi / 180
	dLat := (lat2 - lat1) * rad
	dLng := (lng2 - lng1) * rad
	a := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)

	return 2 * earthRadiusM * math.Asin(math.Min(1, math.Sqrt(a)))
}
