package cmd

import (
	"math"
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

// Places research tools. Every argument is validated here before argv is
// built, so model input can never become a flag or an unbounded request.

var mcpPlacesLocaleKeys = []struct {
	key, flag string
	max       int
}{{"language", "--language", 35}, {"region", "--region", 8}}

func mcpPlacesLocaleOptions() []mcp.ToolOption {
	return []mcp.ToolOption{
		mcp.WithString("language", mcp.Description("Optional BCP-47 language code, e.g. en"), mcp.MaxLength(35)),
		mcp.WithString("region", mcp.Description("Optional CLDR region code, e.g. US"), mcp.MaxLength(8)),
	}
}

func mcpPlacesCheckKeys(values map[string]any, allowed ...string) error {
	for key := range values {
		ok := false
		for _, a := range allowed {
			if key == a {
				ok = true
				break
			}
		}
		if !ok {
			return usage("unknown places argument: " + key)
		}
	}
	return nil
}

func mcpPlacesString(values map[string]any, key string, maxLen int, required bool) (string, error) {
	raw, present := values[key]
	if !present || raw == nil {
		if required {
			return "", usage(key + " is required")
		}
		return "", nil
	}
	s, ok := raw.(string)
	if !ok {
		return "", usage(key + " must be a string")
	}
	s = strings.TrimSpace(s)
	if (required && s == "") || len([]rune(s)) > maxLen || strings.ContainsAny(s, "\x00\r\n") {
		return "", usage(key + " must be a bounded single-line string")
	}
	return s, nil
}

func mcpPlacesNumber(values map[string]any, key string) (float64, bool, error) {
	raw, present := values[key]
	if !present || raw == nil {
		return 0, false, nil
	}
	var v float64
	switch n := raw.(type) {
	case float64:
		v = n
	case int:
		v = float64(n)
	case int64:
		v = float64(n)
	default:
		return 0, false, usage(key + " must be a number")
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false, usage(key + " must be finite")
	}
	return v, true, nil
}

func mcpPlacesBool(values map[string]any, key string) (bool, error) {
	raw, present := values[key]
	if !present || raw == nil {
		return false, nil
	}
	b, ok := raw.(bool)
	if !ok {
		return false, usage(key + " must be a boolean")
	}
	return b, nil
}

func mcpPlacesLimit(values map[string]any, fallback int) (int, error) {
	v, present, err := mcpPlacesNumber(values, "limit")
	if err != nil {
		return 0, err
	}
	if !present {
		return fallback, nil
	}
	if v != math.Trunc(v) || v < 1 || v > 20 {
		return 0, usage("limit must be an integer 1 through 20")
	}
	return int(v), nil
}

func mcpPlacesCircle(values map[string]any, required bool) ([]string, error) {
	lat, hasLat, err := mcpPlacesNumber(values, "latitude")
	if err != nil {
		return nil, err
	}
	lng, hasLng, err := mcpPlacesNumber(values, "longitude")
	if err != nil {
		return nil, err
	}
	radius, hasRadius, err := mcpPlacesNumber(values, "radius_meters")
	if err != nil {
		return nil, err
	}
	if !hasLat && !hasLng && !hasRadius && !required {
		return nil, nil
	}
	if !hasLat || !hasLng || !hasRadius {
		return nil, usage("latitude, longitude, and radius_meters must be given together")
	}
	if lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return nil, usage("latitude must be -90..90 and longitude -180..180")
	}
	if radius <= 0 || radius > 50000 {
		return nil, usage("radius_meters must be greater than 0 and at most 50000")
	}
	f := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	return []string{"--lat=" + f(lat), "--lng=" + f(lng), "--radius=" + f(radius)}, nil
}

func mcpPlacesType(value string) error {
	if value == "" || len(value) > 64 {
		return usage("place type must be a lowercase Google place type")
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return usage("place type must be a lowercase Google place type")
		}
	}
	return nil
}

func mcpPlacesLocaleArgs(values map[string]any) ([]string, error) {
	var args []string
	for _, item := range mcpPlacesLocaleKeys {
		v, err := mcpPlacesString(values, item.key, item.max, false)
		if err != nil {
			return nil, err
		}
		if v != "" {
			args = append(args, item.flag+"="+v)
		}
	}
	return args, nil
}

func mcpMapsPlacesSearchTool() mcpToolSpec {
	options := append([]mcp.ToolOption{
		mcp.WithString("query", mcp.Description("Text query, e.g. 'Mercato 352 W 39th St New York' or 'ramen near Bryant Park'"), mcp.Required(), mcp.MinLength(1), mcp.MaxLength(300)),
		mcp.WithNumber("limit", mcp.Description("Maximum results, 1-20"), mcp.DefaultNumber(5), mcp.Min(1), mcp.Max(20)),
		mcp.WithNumber("latitude", mcp.Description("Optional bias center latitude; requires longitude and radius_meters"), mcp.Min(-90), mcp.Max(90)),
		mcp.WithNumber("longitude", mcp.Description("Optional bias center longitude; requires latitude and radius_meters"), mcp.Min(-180), mcp.Max(180)),
		mcp.WithNumber("radius_meters", mcp.Description("Optional bias radius in meters, at most 50000"), mcp.Min(1), mcp.Max(50000)),
		mcp.WithString("included_type", mcp.Description("Optional single Google place type, e.g. restaurant"), mcp.MaxLength(64)),
		mcp.WithBoolean("open_now", mcp.Description("Only places open now"), mcp.DefaultBool(false)),
	}, mcpPlacesLocaleOptions()...)
	return mcpToolSpec{
		Name: "maps_places_search", Service: "maps", Risk: mcpRiskRead,
		Description: "Search Google Maps Places by text. Returns up to limit places with address, location, rating, price level, business status, phone, website, open_now, today's place-local hours, and weekly hours.",
		Options:     options,
		BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
			values := req.GetArguments()
			if err := mcpPlacesCheckKeys(values, "query", "limit", "latitude", "longitude", "radius_meters", "included_type", "open_now", "language", "region"); err != nil {
				return nil, err
			}
			query, err := mcpPlacesString(values, "query", 300, true)
			if err != nil {
				return nil, err
			}
			limit, err := mcpPlacesLimit(values, 5)
			if err != nil {
				return nil, err
			}
			args := []string{"maps", "places", "search", "--limit=" + strconv.Itoa(limit)}
			circle, err := mcpPlacesCircle(values, false)
			if err != nil {
				return nil, err
			}
			args = append(args, circle...)
			placeType, err := mcpPlacesString(values, "included_type", 64, false)
			if err != nil {
				return nil, err
			}
			if placeType != "" {
				if typeErr := mcpPlacesType(placeType); typeErr != nil {
					return nil, typeErr
				}
				args = append(args, "--type="+placeType)
			}
			openNow, err := mcpPlacesBool(values, "open_now")
			if err != nil {
				return nil, err
			}
			if openNow {
				args = append(args, "--open-now")
			}
			locale, err := mcpPlacesLocaleArgs(values)
			if err != nil {
				return nil, err
			}
			args = append(args, locale...)
			return append(args, "--", query), nil
		},
	}
}

func mcpMapsPlacesNearbyTool() mcpToolSpec {
	options := append([]mcp.ToolOption{
		mcp.WithNumber("latitude", mcp.Description("Center latitude"), mcp.Required(), mcp.Min(-90), mcp.Max(90)),
		mcp.WithNumber("longitude", mcp.Description("Center longitude"), mcp.Required(), mcp.Min(-180), mcp.Max(180)),
		mcp.WithNumber("radius_meters", mcp.Description("Search radius in meters, at most 50000; results are restricted to this circle"), mcp.Required(), mcp.Min(1), mcp.Max(50000)),
		mcp.WithArray("included_types", mcp.Description("Optional Google place types, e.g. [\"restaurant\"]"), mcp.WithStringItems(mcp.MaxLength(64)), mcp.MaxItems(10)),
		mcp.WithNumber("limit", mcp.Description("Maximum results, 1-20"), mcp.DefaultNumber(10), mcp.Min(1), mcp.Max(20)),
		mcp.WithString("rank", mcp.Description("popularity (default) or distance"), mcp.Enum("popularity", "distance"), mcp.DefaultString("popularity")),
	}, mcpPlacesLocaleOptions()...)
	return mcpToolSpec{
		Name: "maps_places_nearby", Service: "maps", Risk: mcpRiskRead,
		Description: "Find Google Maps Places within a radius of a coordinate (Places Nearby Search). Returns the same fields as maps_places_search plus distance_m from the center.",
		Options:     options,
		BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
			values := req.GetArguments()
			if err := mcpPlacesCheckKeys(values, "latitude", "longitude", "radius_meters", "included_types", "limit", "rank", "language", "region"); err != nil {
				return nil, err
			}
			circle, err := mcpPlacesCircle(values, true)
			if err != nil {
				return nil, err
			}
			limit, err := mcpPlacesLimit(values, 10)
			if err != nil {
				return nil, err
			}
			args := append([]string{"maps", "places", "nearby"}, circle...)
			args = append(args, "--limit="+strconv.Itoa(limit))
			if raw, present := values["included_types"]; present && raw != nil {
				items, ok := raw.([]any)
				if !ok || len(items) > 10 {
					return nil, usage("included_types must be an array of at most 10 place types")
				}
				for _, item := range items {
					s, ok := item.(string)
					if !ok {
						return nil, usage("included_types must contain strings")
					}
					s = strings.TrimSpace(s)
					if typeErr := mcpPlacesType(s); typeErr != nil {
						return nil, typeErr
					}
					args = append(args, "--type="+s)
				}
			}
			if raw, present := values["rank"]; present && raw != nil {
				rank, ok := raw.(string)
				if !ok || (rank != "popularity" && rank != "distance") {
					return nil, usage("rank must be popularity or distance")
				}
				args = append(args, "--rank="+rank)
			}
			locale, err := mcpPlacesLocaleArgs(values)
			if err != nil {
				return nil, err
			}
			return append(args, locale...), nil
		},
	}
}

func mcpMapsPlaceDetailsTool() mcpToolSpec {
	options := append([]mcp.ToolOption{
		mcp.WithString("place_id", mcp.Description("Place ID from a search result (places/{id} accepted)"), mcp.Required(), mcp.MinLength(1), mcp.MaxLength(300)),
		mcp.WithBoolean("include_reviews", mcp.Description("Include up to five Google reviews"), mcp.DefaultBool(false)),
	}, mcpPlacesLocaleOptions()...)
	return mcpToolSpec{
		Name: "maps_place_details", Service: "maps", Risk: mcpRiskRead,
		Description: "Get Google Maps place details by place ID: address, location, rating, price level, business status, phone, website, open_now, today's place-local hours, weekly hours, editorial summary, and optionally reviews.",
		Options:     options,
		BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
			values := req.GetArguments()
			if err := mcpPlacesCheckKeys(values, "place_id", "include_reviews", "language", "region"); err != nil {
				return nil, err
			}
			id, err := mcpPlacesString(values, "place_id", 300, true)
			if err != nil {
				return nil, err
			}
			args := []string{"maps", "places", "details"}
			reviews, err := mcpPlacesBool(values, "include_reviews")
			if err != nil {
				return nil, err
			}
			if reviews {
				args = append(args, "--reviews")
			}
			locale, err := mcpPlacesLocaleArgs(values)
			if err != nil {
				return nil, err
			}
			args = append(args, locale...)
			return append(args, "--", id), nil
		},
	}
}
