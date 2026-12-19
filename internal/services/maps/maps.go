// Package maps implements the Maps, Routes, and Places product without CLI dispatch.
package maps

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type Service struct {
	Key           string
	MapsOptions   []googleapi.MapsClientOption
	RoutesOptions []googleapi.RoutesClientOption
	PlacesOptions []googleapi.PlacesClientOption
}
type Locale struct {
	Language string `json:"language,omitempty"`
	Region   string `json:"region,omitempty"`
}

func (l Locale) Validate() error {
	if len(l.Language) > 35 || len(l.Region) > 8 || strings.ContainsAny(l.Language+l.Region, "\x00\r\n") {
		return invalid("invalid language or region")
	}

	return nil
}
func invalid(s string) error { return core.E("invalid_argument", 400, s) }
func bounded(s string, limit int) bool {
	return strings.TrimSpace(s) != "" && len([]rune(s)) <= limit && !strings.ContainsAny(s, "\x00\r\n")
}

func mode(s string) error {
	switch s {
	case "", "driving", "walking", "bicycling", "transit":
		return nil
	}

	return invalid("mode must be driving, walking, bicycling, or transit")
}

type DirectionsInput struct {
	registry.AccountInput
	Locale
	Origin      string `json:"origin"`
	Destination string `json:"destination"`
	Mode        string `json:"mode,omitempty"`
}

func (in DirectionsInput) Validate() error {
	if !bounded(in.Origin, 2048) || !bounded(in.Destination, 2048) {
		return invalid("origin and destination are required")
	}

	if e := mode(in.Mode); e != nil {
		return e
	}

	return in.Locale.Validate()
}

type DistanceInput struct {
	registry.AccountInput
	Locale
	Origins      []string `json:"origins"`
	Destinations []string `json:"destinations"`
	Mode         string   `json:"mode,omitempty"`
	Units        string   `json:"units,omitempty"`
}

func (in DistanceInput) Validate() error {
	if len(in.Origins) == 0 || len(in.Destinations) == 0 || len(in.Origins) > 25 || len(in.Destinations) > 25 || len(in.Origins)*len(in.Destinations) > 100 {
		return invalid("distance matrix requires 1-25 origins and destinations and at most 100 elements")
	}

	for _, s := range append(append([]string{}, in.Origins...), in.Destinations...) {
		if !bounded(s, 2048) {
			return invalid("invalid matrix location")
		}
	}

	if in.Units != "" && in.Units != "metric" && in.Units != "imperial" {
		return invalid("units must be metric or imperial")
	}

	if e := mode(in.Mode); e != nil {
		return e
	}

	return in.Locale.Validate()
}

type GeocodeInput struct {
	registry.AccountInput
	Locale
	Address string `json:"address"`
}

func (in GeocodeInput) Validate() error {
	if !bounded(in.Address, 2048) {
		return invalid("address is required")
	}

	return in.Locale.Validate()
}

type ReverseInput struct {
	registry.AccountInput
	Locale
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}

func coordinates(lat, lng float64) error {
	if math.IsNaN(lat) || math.IsInf(lat, 0) || math.IsNaN(lng) || math.IsInf(lng, 0) || lat < -90 || lat > 90 || lng < -180 || lng > 180 {
		return invalid("coordinates are out of bounds")
	}

	return nil
}

func (in ReverseInput) Validate() error {
	if e := coordinates(in.Latitude, in.Longitude); e != nil {
		return e
	}

	return in.Locale.Validate()
}

type Circle struct {
	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`
	Radius    *float64 `json:"radius_meters,omitempty"`
}

func (in Circle) circle(required bool) (*googleapi.PlaceCircle, error) {
	if in.Latitude == nil && in.Longitude == nil && in.Radius == nil && !required {
		return nil, nil //nolint:nilnil // nil circle means no location restriction
	}

	if in.Latitude == nil || in.Longitude == nil || in.Radius == nil {
		return nil, invalid("latitude, longitude, and radius_meters must be supplied together")
	}

	c := &googleapi.PlaceCircle{Latitude: *in.Latitude, Longitude: *in.Longitude, RadiusM: *in.Radius}
	if e := googleapi.ValidatePlaceCircle(*c); e != nil {
		return nil, invalid("invalid circle coordinates or radius")
	}

	return c, nil
}

type SearchInput struct {
	registry.AccountInput
	Locale
	Circle
	Query        string `json:"query"`
	Limit        int    `json:"limit,omitempty"`
	IncludedType string `json:"included_type,omitempty"`
	OpenNow      bool   `json:"open_now,omitempty"`
}

func (in SearchInput) Validate() error {
	if !bounded(in.Query, 300) {
		return invalid("query must contain 1-300 characters")
	}

	if in.Limit < 0 || in.Limit > 20 {
		return invalid("limit must be 1-20")
	}

	if _, e := in.circle(false); e != nil {
		return e
	}

	if in.IncludedType != "" {
		if e := googleapi.ValidatePlaceType(in.IncludedType); e != nil {
			return invalid("invalid included_type")
		}
	}

	return in.Locale.Validate()
}

type NearbyInput struct {
	registry.AccountInput
	Locale
	Circle
	Limit         int      `json:"limit,omitempty"`
	IncludedTypes []string `json:"included_types,omitempty"`
	Rank          string   `json:"rank,omitempty"`
}

func (in NearbyInput) Validate() error {
	if _, e := in.circle(true); e != nil {
		return e
	}

	if in.Limit < 0 || in.Limit > 20 || len(in.IncludedTypes) > 50 {
		return invalid("invalid limit or too many included_types")
	}

	for _, typ := range in.IncludedTypes {
		if e := googleapi.ValidatePlaceType(typ); e != nil {
			return invalid("invalid included type")
		}
	}

	if in.Rank != "" && in.Rank != "distance" && in.Rank != "popularity" {
		return invalid("rank must be distance or popularity")
	}

	return in.Locale.Validate()
}

type DetailsInput struct {
	registry.AccountInput
	Locale
	PlaceID        string `json:"place_id"`
	IncludeReviews bool   `json:"include_reviews,omitempty"`
}

func (in DetailsInput) Validate() error {
	if !bounded(in.PlaceID, 1024) {
		return invalid("place_id is required")
	}

	return in.Locale.Validate()
}

type PlacesResult struct {
	Places []googleapi.PlaceResult `json:"places"`
}

func (s *Service) Directions(ctx context.Context, _ core.Access, in DirectionsInput) (*googleapi.MapsDirectionsResponse, error) {
	return wrapResult(googleapi.NewRoutesClient(s.Key, s.RoutesOptions...).Directions(ctx, in.Origin, in.Destination, googleapi.MapsDirectionsOptions{Mode: in.Mode, Language: in.Language, Region: in.Region}))
}

func (s *Service) Distance(ctx context.Context, _ core.Access, in DistanceInput) (*googleapi.MapsDistanceMatrixResponse, error) {
	return wrapResult(googleapi.NewMapsClient(s.Key, s.MapsOptions...).DistanceMatrix(ctx, in.Origins, in.Destinations, googleapi.MapsDistanceMatrixOptions{Mode: in.Mode, Units: in.Units, Language: in.Language, Region: in.Region}))
}

func (s *Service) Geocode(ctx context.Context, _ core.Access, in GeocodeInput) (*googleapi.MapsGeocodeResponse, error) {
	return wrapResult(googleapi.NewMapsClient(s.Key, s.MapsOptions...).Geocode(ctx, in.Address, googleapi.MapsGeocodeOptions{Language: in.Language, Region: in.Region}))
}

func (s *Service) Reverse(ctx context.Context, _ core.Access, in ReverseInput) (*googleapi.MapsGeocodeResponse, error) {
	return wrapResult(googleapi.NewMapsClient(s.Key, s.MapsOptions...).ReverseGeocode(ctx, fmt.Sprintf("%g,%g", in.Latitude, in.Longitude), googleapi.MapsGeocodeOptions{Language: in.Language, Region: in.Region}))
}

func (s *Service) Search(ctx context.Context, _ core.Access, in SearchInput) (PlacesResult, error) {
	circle, e := in.circle(false)
	if e != nil {
		return PlacesResult{}, e
	}

	limit := in.Limit
	if limit == 0 {
		limit = 5
	}

	places, e := googleapi.NewPlacesClient(s.Key, s.PlacesOptions...).SearchPlaces(ctx, in.Query, googleapi.PlacesSearchOptions{PlacesLookupOptions: googleapi.PlacesLookupOptions{LanguageCode: in.Language, RegionCode: in.Region}, Limit: limit, Bias: circle, IncludedType: in.IncludedType, OpenNow: in.OpenNow}, time.Now())
	if places == nil {
		places = []googleapi.PlaceResult{}
	}

	return PlacesResult{Places: places}, wrapErr(e)
}

func (s *Service) Nearby(ctx context.Context, _ core.Access, in NearbyInput) (PlacesResult, error) {
	circle, e := in.circle(true)
	if e != nil {
		return PlacesResult{}, e
	}

	limit := in.Limit
	if limit == 0 {
		limit = 10
	}

	places, e := googleapi.NewPlacesClient(s.Key, s.PlacesOptions...).NearbyPlaces(ctx, googleapi.PlacesNearbyOptions{PlacesLookupOptions: googleapi.PlacesLookupOptions{LanguageCode: in.Language, RegionCode: in.Region}, Center: *circle, IncludedTypes: in.IncludedTypes, Limit: limit, Rank: in.Rank}, time.Now())
	if places == nil {
		places = []googleapi.PlaceResult{}
	}

	return PlacesResult{Places: places}, wrapErr(e)
}

func (s *Service) Details(ctx context.Context, _ core.Access, in DetailsInput) (*googleapi.PlaceResult, error) {
	return wrapResult(googleapi.NewPlacesClient(s.Key, s.PlacesOptions...).PlaceDetails(ctx, in.PlaceID, googleapi.PlaceDetailOptions{PlacesLookupOptions: googleapi.PlacesLookupOptions{LanguageCode: in.Language, RegionCode: in.Region}, IncludeReviews: in.IncludeReviews}, time.Now()))
}

func (s *Service) Register(r *registry.Registry) error {
	descriptor := func(id, name, description string) registry.Descriptor {
		return registry.Descriptor{ID: id, Name: name, Product: "maps", Effect: "read", Description: description, Sources: []string{id}, Preflight: func(context.Context, core.Access) error {
			if strings.TrimSpace(s.Key) == "" {
				return core.E("provider_unavailable", 503, "Maps API key is not configured")
			}

			return nil
		}}
	}

	calls := []func() error{
		func() error {
			return registry.Add(r, descriptor("maps.directions", "maps_directions", "Compute directions using Google Routes."), s.Directions)
		},
		func() error {
			return registry.Add(r, descriptor("maps.distance", "maps_distance", "Compute distance and travel time for a bounded matrix."), s.Distance)
		},
		func() error {
			return registry.Add(r, descriptor("maps.geocode", "maps_geocode", "Resolve an address to geographic coordinates."), s.Geocode)
		},
		func() error {
			return registry.Add(r, descriptor("maps.reverse-geocode", "maps_reverse_geocode", "Resolve geographic coordinates to addresses."), s.Reverse)
		},
		func() error {
			return registry.Add(r, descriptor("maps.places.search", "maps_places_search", "Search Places with location bias, type, and opening-hours filters."), s.Search)
		},
		func() error {
			return registry.Add(r, descriptor("maps.places.nearby", "maps_places_nearby", "Search Places inside a radius."), s.Nearby)
		},
		func() error {
			return registry.Add(r, descriptor("maps.places.details", "maps_place_details", "Read place details and optional reviews."), s.Details)
		},
	}
	for _, call := range calls {
		if e := call(); e != nil {
			return e
		}
	}

	return nil
}
