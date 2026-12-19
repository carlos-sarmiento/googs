package googleapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Directions are served by the Routes API (computeRoutes). The legacy
// Directions API cannot be enabled on new Google Cloud projects, and an API
// key restricted to the current Maps APIs is refused by it with
// REQUEST_DENIED. Routes uses the same header-key authentication as Places
// API (New); the result is mapped onto the legacy directions envelope so the
// CLI and MCP output contract stays unchanged.
const defaultRoutesBaseURL = "https://routes.googleapis.com"

const routesFieldMask = "routes.description,routes.distanceMeters,routes.duration," +
	"routes.localizedValues,routes.polyline.encodedPolyline," +
	"routes.legs.distanceMeters,routes.legs.duration,routes.legs.localizedValues"

type RoutesClient struct {
	apiKey  string
	baseURL string
	client  *http.Client
}

type RoutesClientOption func(*RoutesClient)

func WithRoutesBaseURL(baseURL string) RoutesClientOption {
	return func(c *RoutesClient) {
		if strings.TrimSpace(baseURL) != "" {
			c.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		}
	}
}

func NewRoutesClient(apiKey string, opts ...RoutesClientOption) *RoutesClient {
	c := &RoutesClient{
		apiKey:  strings.TrimSpace(apiKey),
		baseURL: defaultRoutesBaseURL,
		client:  &http.Client{Timeout: 15 * time.Second},
	}
	for _, opt := range opts {
		opt(c)
	}

	return c
}

type routesLatLng struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

type routesLocation struct {
	LatLng routesLatLng `json:"latLng"`
}

type routesWaypoint struct {
	Address  string          `json:"address,omitempty"`
	PlaceID  string          `json:"placeId,omitempty"`
	Location *routesLocation `json:"location,omitempty"`
}

// newRoutesWaypoint keeps the legacy Directions input forms: a
// "place_id:" prefix becomes a placeId waypoint, a strict numeric
// "lat,lng" pair becomes a location waypoint, and anything else is sent
// as a free-text address.
func newRoutesWaypoint(raw string) routesWaypoint {
	raw = strings.TrimSpace(raw)
	if rest, ok := strings.CutPrefix(raw, "place_id:"); ok && strings.TrimSpace(rest) != "" {
		return routesWaypoint{PlaceID: strings.TrimSpace(rest)}
	}

	if lat, lng, ok := parseRoutesLatLng(raw); ok {
		return routesWaypoint{Location: &routesLocation{LatLng: routesLatLng{Latitude: lat, Longitude: lng}}}
	}

	return routesWaypoint{Address: raw}
}

func parseRoutesLatLng(raw string) (float64, float64, bool) {
	parts := strings.Split(raw, ",")
	if len(parts) != 2 {
		return 0, 0, false
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)

	lng, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	if err1 != nil || err2 != nil || math.IsNaN(lat) || math.IsNaN(lng) || math.IsInf(lat, 0) || math.IsInf(lng, 0) ||
		lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return 0, 0, false
	}

	return lat, lng, true
}

type routesRequest struct {
	Origin            routesWaypoint `json:"origin"`
	Destination       routesWaypoint `json:"destination"`
	TravelMode        string         `json:"travelMode"`
	RoutingPreference string         `json:"routingPreference,omitempty"`
	LanguageCode      string         `json:"languageCode,omitempty"`
	RegionCode        string         `json:"regionCode,omitempty"`
}

type routesLocalizedValues struct {
	Distance struct {
		Text string `json:"text"`
	} `json:"distance"`
	Duration struct {
		Text string `json:"text"`
	} `json:"duration"`
}

type routesLeg struct {
	DistanceMeters  int64                 `json:"distanceMeters"`
	Duration        string                `json:"duration"`
	LocalizedValues routesLocalizedValues `json:"localizedValues"`
}

type routesRoute struct {
	Description     string                `json:"description"`
	DistanceMeters  int64                 `json:"distanceMeters"`
	Duration        string                `json:"duration"`
	LocalizedValues routesLocalizedValues `json:"localizedValues"`
	Polyline        struct {
		EncodedPolyline string `json:"encodedPolyline"`
	} `json:"polyline"`
	Legs []routesLeg `json:"legs"`
}

type routesResponse struct {
	Routes []routesRoute `json:"routes"`
}

// routesTravelMode maps the legacy mode names accepted by the CLI onto
// Routes API travel modes. Empty means driving, as in the legacy API.
func routesTravelMode(mode string) (string, error) {
	switch strings.TrimSpace(strings.ToLower(mode)) {
	case "", "driving":
		return "DRIVE", nil
	case "walking":
		return "WALK", nil
	case "bicycling":
		return "BICYCLE", nil
	case "transit":
		return "TRANSIT", nil
	default:
		return "", fmt.Errorf("%w: unsupported travel mode %q", errMapsAPI, mode)
	}
}

// Directions returns a nominal route between two locations. Driving routes
// are TRAFFIC_UNAWARE, matching the legacy default of no traffic prediction.
func (c *RoutesClient) Directions(ctx context.Context, origin, destination string, opts MapsDirectionsOptions) (*MapsDirectionsResponse, error) {
	if strings.TrimSpace(c.apiKey) == "" {
		return nil, errMissingMapsAPIKey
	}

	travelMode, err := routesTravelMode(opts.Mode)
	if err != nil {
		return nil, err
	}
	origin = strings.TrimSpace(origin)
	destination = strings.TrimSpace(destination)

	reqBody := routesRequest{
		Origin:       newRoutesWaypoint(origin),
		Destination:  newRoutesWaypoint(destination),
		TravelMode:   travelMode,
		LanguageCode: strings.TrimSpace(opts.Language),
		RegionCode:   strings.TrimSpace(opts.Region),
	}
	if travelMode == "DRIVE" {
		reqBody.RoutingPreference = "TRAFFIC_UNAWARE"
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("encode Routes API request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/directions/v2:computeRoutes", bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("build Routes API request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", c.apiKey)
	req.Header.Set("X-Goog-FieldMask", routesFieldMask)

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send Routes API request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("read Routes API response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, routesAPIError(resp.StatusCode, body)
	}

	var out routesResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode Routes API response: %w", err)
	}

	return out.directions(origin, destination), nil
}

func (r routesResponse) directions(origin, destination string) *MapsDirectionsResponse {
	out := &MapsDirectionsResponse{Status: "OK"}
	if len(r.Routes) == 0 {
		out.Status = "ZERO_RESULTS"
		return out
	}

	for _, route := range r.Routes {
		mapped := MapsRoute{
			Summary:          route.Description,
			OverviewPolyline: MapsOverviewPolyline{Points: route.Polyline.EncodedPolyline},
		}

		legs := route.Legs
		if len(legs) == 0 {
			legs = []routesLeg{{DistanceMeters: route.DistanceMeters, Duration: route.Duration, LocalizedValues: route.LocalizedValues}}
		}

		for _, leg := range legs {
			seconds := routesDurationSeconds(leg.Duration)
			mapped.Legs = append(mapped.Legs, MapsRouteLeg{
				Distance:     MapsTextValue{Text: firstNonEmpty(leg.LocalizedValues.Distance.Text, formatMeters(leg.DistanceMeters)), Value: leg.DistanceMeters},
				Duration:     MapsTextValue{Text: firstNonEmpty(leg.LocalizedValues.Duration.Text, formatSeconds(seconds)), Value: seconds},
				StartAddress: origin,
				EndAddress:   destination,
			})
		}

		out.Routes = append(out.Routes, mapped)
	}

	return out
}

// routesDurationSeconds parses protobuf Duration JSON such as "1234s" or
// "12.5s". Malformed values yield zero rather than failing the whole route.
func routesDurationSeconds(raw string) int64 {
	raw = strings.TrimSuffix(strings.TrimSpace(raw), "s")
	if raw == "" {
		return 0
	}

	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}

	return int64(math.Round(v))
}

func formatMeters(m int64) string {
	if m <= 0 {
		return ""
	}

	return fmt.Sprintf("%.1f km", float64(m)/1000)
}

func formatSeconds(s int64) string {
	if s <= 0 {
		return ""
	}

	if s < 3600 {
		return fmt.Sprintf("%d mins", (s+30)/60)
	}

	return fmt.Sprintf("%d hours %d mins", s/3600, (s%3600+30)/60)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}

	return ""
}

// routesAPIError reports Google's status and message without echoing request
// headers, so the API key never reaches error output.
func routesAPIError(statusCode int, body []byte) error {
	var envelope struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err == nil && (envelope.Error.Status != "" || envelope.Error.Message != "") {
		status := firstNonEmpty(envelope.Error.Status, strconv.Itoa(statusCode))
		return fmt.Errorf("%w %s: %s", errMapsAPI, status, strings.TrimSpace(envelope.Error.Message))
	}

	return fmt.Errorf("%w %d", errMapsAPI, statusCode)
}
