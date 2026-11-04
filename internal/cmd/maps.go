package cmd

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/outfmt"
	"github.com/carlos-sarmiento/googs/internal/ui"
)

type MapsCmd struct {
	Places         MapsPlacesCmd         `cmd:"" name:"places" aliases:"place" help:"Google Maps Places API"`
	Directions     MapsDirectionsCmd     `cmd:"" name:"directions" aliases:"route" help:"Get directions between two locations"`
	Distance       MapsDistanceCmd       `cmd:"" name:"distance" aliases:"distance-matrix,matrix" help:"Get travel distance and duration matrix"`
	Geocode        MapsGeocodeCmd        `cmd:"" name:"geocode" help:"Convert an address to coordinates"`
	ReverseGeocode MapsReverseGeocodeCmd `cmd:"" name:"reverse-geocode" aliases:"reverse" help:"Convert coordinates to an address"`
}

type MapsPlacesCmd struct {
	Search  MapsPlacesSearchCmd  `cmd:"" name:"search" aliases:"find" help:"Search Places by text"`
	Details MapsPlacesDetailsCmd `cmd:"" name:"details" aliases:"get,info,show" help:"Get Place details"`
	Nearby  MapsPlacesNearbyCmd  `cmd:"" name:"nearby" help:"Search Places within a radius of a coordinate"`
}

type MapsDirectionsCmd struct {
	Origin      string `name:"origin" help:"Origin address, place ID, or lat,lng" required:""`
	Destination string `name:"destination" help:"Destination address, place ID, or lat,lng" required:""`
	Mode        string `name:"mode" help:"Travel mode: driving|walking|bicycling|transit"`
	Language    string `name:"language" help:"BCP-47 language code"`
	Region      string `name:"region" help:"Region bias"`
}

func (c *MapsDirectionsCmd) Run(ctx context.Context, flags *RootFlags) error {
	if strings.TrimSpace(c.Origin) == "" || strings.TrimSpace(c.Destination) == "" {
		return usage("--origin and --destination are required")
	}
	mode, err := normalizeMapsMode(c.Mode)
	if err != nil {
		return err
	}
	client, err := newRoutesClient(ctx)
	if err != nil {
		return err
	}
	resp, err := client.Directions(ctx, c.Origin, c.Destination, googleapi.MapsDirectionsOptions{
		Mode:     mode,
		Language: strings.TrimSpace(c.Language),
		Region:   strings.TrimSpace(c.Region),
	})
	if err != nil {
		return err
	}
	return writeMapsDirections(ctx, resp)
}

type MapsDistanceCmd struct {
	Origins      string `name:"origins" help:"Comma-separated origins" required:""`
	Destinations string `name:"destinations" help:"Comma-separated destinations" required:""`
	Mode         string `name:"mode" help:"Travel mode: driving|walking|bicycling|transit"`
	Units        string `name:"units" help:"Units: metric|imperial"`
	Language     string `name:"language" help:"BCP-47 language code"`
	Region       string `name:"region" help:"Region bias"`
}

func (c *MapsDistanceCmd) Run(ctx context.Context, flags *RootFlags) error {
	origins := splitCSV(c.Origins)
	destinations := splitCSV(c.Destinations)
	if len(origins) == 0 || len(destinations) == 0 {
		return usage("--origins and --destinations are required")
	}
	mode, err := normalizeMapsMode(c.Mode)
	if err != nil {
		return err
	}
	units, err := normalizeMapsUnits(c.Units)
	if err != nil {
		return err
	}
	client, err := newMapsClient(ctx)
	if err != nil {
		return err
	}
	resp, err := client.DistanceMatrix(ctx, origins, destinations, googleapi.MapsDistanceMatrixOptions{
		Mode:     mode,
		Units:    units,
		Language: strings.TrimSpace(c.Language),
		Region:   strings.TrimSpace(c.Region),
	})
	if err != nil {
		return err
	}
	return writeMapsDistance(ctx, resp)
}

type MapsGeocodeCmd struct {
	Address  []string `arg:"" name:"address" help:"Address to geocode"`
	Language string   `name:"language" help:"BCP-47 language code"`
	Region   string   `name:"region" help:"Region bias"`
}

func (c *MapsGeocodeCmd) Run(ctx context.Context, flags *RootFlags) error {
	address := strings.TrimSpace(strings.Join(c.Address, " "))
	if address == "" {
		return usage("missing address")
	}
	client, err := newMapsClient(ctx)
	if err != nil {
		return err
	}
	resp, err := client.Geocode(ctx, address, googleapi.MapsGeocodeOptions{
		Language: strings.TrimSpace(c.Language),
		Region:   strings.TrimSpace(c.Region),
	})
	if err != nil {
		return err
	}
	return writeMapsGeocode(ctx, resp)
}

type MapsReverseGeocodeCmd struct {
	Lat      string `name:"lat" help:"Latitude" required:""`
	Lng      string `name:"lng" help:"Longitude" required:""`
	Language string `name:"language" help:"BCP-47 language code"`
	Region   string `name:"region" help:"Region bias"`
}

func (c *MapsReverseGeocodeCmd) Run(ctx context.Context, flags *RootFlags) error {
	if strings.TrimSpace(c.Lat) == "" || strings.TrimSpace(c.Lng) == "" {
		return usage("--lat and --lng are required")
	}
	lat, lng, err := normalizeMapsLatLng(c.Lat, c.Lng)
	if err != nil {
		return err
	}
	client, err := newMapsClient(ctx)
	if err != nil {
		return err
	}
	resp, err := client.ReverseGeocode(ctx, lat+","+lng, googleapi.MapsGeocodeOptions{
		Language: strings.TrimSpace(c.Language),
		Region:   strings.TrimSpace(c.Region),
	})
	if err != nil {
		return err
	}
	return writeMapsGeocode(ctx, resp)
}

type MapsPlacesSearchCmd struct {
	Query    []string `arg:"" name:"query" help:"Text search query"`
	Language string   `name:"language" help:"BCP-47 language code"`
	Region   string   `name:"region" help:"CLDR region code"`
	Limit    int      `name:"limit" aliases:"max" help:"Maximum results (1-20)" default:"5"`
	Lat      *float64 `name:"lat" help:"Latitude to bias results toward (requires --lng and --radius)"`
	Lng      *float64 `name:"lng" help:"Longitude to bias results toward (requires --lat and --radius)"`
	Radius   float64  `name:"radius" help:"Bias radius in meters, at most 50000"`
	Type     string   `name:"type" help:"Restrict to one Google place type, e.g. restaurant"`
	OpenNow  bool     `name:"open-now" help:"Return only places open now"`
}

func (c *MapsPlacesSearchCmd) Run(ctx context.Context, flags *RootFlags) error {
	query := strings.TrimSpace(strings.Join(c.Query, " "))
	if query == "" {
		return usage("missing query")
	}
	opts := googleapi.PlacesSearchOptions{
		PlacesLookupOptions: googleapi.PlacesLookupOptions{
			LanguageCode: strings.TrimSpace(c.Language),
			RegionCode:   strings.TrimSpace(c.Region),
		},
		Limit:        c.Limit,
		IncludedType: strings.TrimSpace(c.Type),
		OpenNow:      c.OpenNow,
	}
	if opts.Limit == 0 {
		opts.Limit = 5
	}
	if opts.Limit < 1 || opts.Limit > googleapi.PlacesMaxResults {
		return usage("--limit must be 1 through 20")
	}
	if c.Lat != nil || c.Lng != nil || c.Radius != 0 {
		if c.Lat == nil || c.Lng == nil || c.Radius == 0 {
			return usage("--lat, --lng, and --radius must be used together")
		}
		bias := googleapi.PlaceCircle{Latitude: *c.Lat, Longitude: *c.Lng, RadiusM: c.Radius}
		if err := googleapi.ValidatePlaceCircle(bias); err != nil {
			return usage(err.Error())
		}
		opts.Bias = &bias
	}
	if opts.IncludedType != "" {
		if err := googleapi.ValidatePlaceType(opts.IncludedType); err != nil {
			return usage(err.Error())
		}
	}
	client, err := newMapsPlacesClient(ctx)
	if err != nil {
		return err
	}
	places, err := client.SearchPlaces(ctx, query, opts, time.Now())
	if err != nil {
		return err
	}
	return writeMapsPlaces(ctx, places)
}

type MapsPlacesNearbyCmd struct {
	Lat      float64  `name:"lat" help:"Center latitude" required:""`
	Lng      float64  `name:"lng" help:"Center longitude" required:""`
	Radius   float64  `name:"radius" help:"Search radius in meters, at most 50000" required:""`
	Type     []string `name:"type" sep:"," help:"Google place types to include, e.g. restaurant (repeatable or comma-separated)"`
	Limit    int      `name:"limit" aliases:"max" help:"Maximum results (1-20)" default:"10"`
	Rank     string   `name:"rank" help:"Ranking: popularity or distance" enum:"popularity,distance" default:"popularity"`
	Language string   `name:"language" help:"BCP-47 language code"`
	Region   string   `name:"region" help:"CLDR region code"`
}

func (c *MapsPlacesNearbyCmd) Run(ctx context.Context, flags *RootFlags) error {
	if c.Limit == 0 {
		c.Limit = 10
	}
	center := googleapi.PlaceCircle{Latitude: c.Lat, Longitude: c.Lng, RadiusM: c.Radius}
	if err := googleapi.ValidatePlaceCircle(center); err != nil {
		return usage(err.Error())
	}
	if c.Limit < 1 || c.Limit > googleapi.PlacesMaxResults {
		return usage("--limit must be 1 through 20")
	}
	types := make([]string, 0, len(c.Type))
	for _, raw := range c.Type {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if err := googleapi.ValidatePlaceType(t); err != nil {
			return usage(err.Error())
		}
		types = append(types, t)
	}
	client, err := newMapsPlacesClient(ctx)
	if err != nil {
		return err
	}
	places, err := client.NearbyPlaces(ctx, googleapi.PlacesNearbyOptions{
		PlacesLookupOptions: googleapi.PlacesLookupOptions{
			LanguageCode: strings.TrimSpace(c.Language),
			RegionCode:   strings.TrimSpace(c.Region),
		},
		Center:        center,
		IncludedTypes: types,
		Limit:         c.Limit,
		Rank:          c.Rank,
	}, time.Now())
	if err != nil {
		return err
	}
	return writeMapsPlaces(ctx, places)
}

type MapsPlacesDetailsCmd struct {
	PlaceID  string `arg:"" name:"placeId" help:"Place ID (places/{id} accepted)"`
	Language string `name:"language" help:"BCP-47 language code"`
	Region   string `name:"region" help:"CLDR region code"`
	Reviews  bool   `name:"reviews" help:"Include up to five Google reviews"`
}

func (c *MapsPlacesDetailsCmd) Run(ctx context.Context, flags *RootFlags) error {
	placeID := strings.TrimSpace(c.PlaceID)
	if placeID == "" {
		return usage("empty placeId")
	}
	client, err := newMapsPlacesClient(ctx)
	if err != nil {
		return err
	}
	place, err := client.PlaceDetails(ctx, placeID, googleapi.PlaceDetailOptions{
		PlacesLookupOptions: googleapi.PlacesLookupOptions{
			LanguageCode: strings.TrimSpace(c.Language),
			RegionCode:   strings.TrimSpace(c.Region),
		},
		IncludeReviews: c.Reviews,
	}, time.Now())
	if err != nil {
		return err
	}
	return writeMapsPlaceResult(ctx, place)
}

func newMapsPlacesClient(ctx context.Context) (*googleapi.PlacesClient, error) {
	apiKey, err := placesAPIKey(ctx)
	if err != nil {
		return nil, err
	}
	return googleapi.NewPlacesClient(apiKey, googleapi.WithPlacesBaseURL(os.Getenv("GOG_PLACES_BASE_URL"))), nil
}

// newRoutesClient serves directions through the Routes API; the legacy
// Directions API is refused for keys restricted to current Maps APIs.
func newRoutesClient(ctx context.Context) (*googleapi.RoutesClient, error) {
	apiKey, err := placesAPIKey(ctx)
	if err != nil {
		return nil, err
	}
	return googleapi.NewRoutesClient(apiKey, googleapi.WithRoutesBaseURL(os.Getenv("GOG_ROUTES_BASE_URL"))), nil
}

func newMapsClient(ctx context.Context) (*googleapi.MapsClient, error) {
	apiKey, err := placesAPIKey(ctx)
	if err != nil {
		return nil, err
	}
	return googleapi.NewMapsClient(apiKey, googleapi.WithMapsBaseURL(os.Getenv("GOG_MAPS_BASE_URL"))), nil
}

func normalizeMapsMode(raw string) (string, error) {
	v := strings.TrimSpace(strings.ToLower(raw))
	switch v {
	case "":
		return "", nil
	case "driving", "walking", "bicycling", "transit":
		return v, nil
	default:
		return "", usagef("invalid --mode %q (expected driving, walking, bicycling, or transit)", raw)
	}
}

func normalizeMapsUnits(raw string) (string, error) {
	v := strings.TrimSpace(strings.ToLower(raw))
	switch v {
	case "":
		return "", nil
	case "metric", "imperial":
		return v, nil
	default:
		return "", usagef("invalid --units %q (expected metric or imperial)", raw)
	}
}

func normalizeMapsLatLng(rawLat string, rawLng string) (string, string, error) {
	latRaw := strings.TrimSpace(rawLat)
	lngRaw := strings.TrimSpace(rawLng)
	lat, err := strconv.ParseFloat(latRaw, 64)
	if err != nil {
		return "", "", usagef("invalid --lat %q (expected decimal degrees)", rawLat)
	}
	lng, err := strconv.ParseFloat(lngRaw, 64)
	if err != nil {
		return "", "", usagef("invalid --lng %q (expected decimal degrees)", rawLng)
	}
	if math.IsNaN(lat) || math.IsInf(lat, 0) {
		return "", "", usagef("invalid --lat %q (expected finite decimal degrees)", rawLat)
	}
	if math.IsNaN(lng) || math.IsInf(lng, 0) {
		return "", "", usagef("invalid --lng %q (expected finite decimal degrees)", rawLng)
	}
	if lat < -90 || lat > 90 {
		return "", "", usagef("invalid --lat %q (expected -90 through 90)", rawLat)
	}
	if lng < -180 || lng > 180 {
		return "", "", usagef("invalid --lng %q (expected -180 through 180)", rawLng)
	}
	return latRaw, lngRaw, nil
}

// placeUntrustedKeys marks review and summary fields as external content in
// addition to the default name/address/text keys.
var placeUntrustedKeys = []string{"author", "summary", "today_hours", "weekly_hours", "relative_time"}

func writeMapsPlaces(ctx context.Context, places []googleapi.PlaceResult) error {
	u := ui.FromContext(ctx)
	if outfmt.IsJSON(ctx) {
		ctx = outfmt.WithUntrustedContentKeys(ctx, placeUntrustedKeys...)
		if places == nil {
			places = []googleapi.PlaceResult{}
		}
		return outfmt.WriteJSON(ctx, stdoutWriter(ctx), map[string]any{"places": places, "count": len(places)})
	}
	if len(places) == 0 {
		u.Err().Println("No places")
		return nil
	}
	for i := range places {
		if i > 0 {
			u.Out().Println("")
		}
		writeMapsPlaceLines(u, &places[i])
	}
	return nil
}

func writeMapsPlaceResult(ctx context.Context, place *googleapi.PlaceResult) error {
	u := ui.FromContext(ctx)
	if outfmt.IsJSON(ctx) {
		ctx = outfmt.WithUntrustedContentKeys(ctx, placeUntrustedKeys...)
		return outfmt.WriteJSON(ctx, stdoutWriter(ctx), map[string]any{"place": place})
	}
	if place == nil {
		u.Err().Println("No place")
		return nil
	}
	writeMapsPlaceLines(u, place)
	return nil
}

func writeMapsPlaceLines(u *ui.UI, place *googleapi.PlaceResult) {
	u.Out().Linef("id\t%s", place.ID)
	if strings.TrimSpace(place.Name) != "" {
		u.Out().Linef("name\t%s", place.Name)
	}
	if strings.TrimSpace(place.FormattedAddress) != "" {
		u.Out().Linef("address\t%s", place.FormattedAddress)
	}
	if place.DistanceM != nil {
		u.Out().Linef("distance_m\t%d", *place.DistanceM)
	}
	if place.Rating != nil {
		count := 0
		if place.RatingCount != nil {
			count = *place.RatingCount
		}
		u.Out().Linef("rating\t%.1f (%d)", *place.Rating, count)
	}
	if place.OpenNow != nil {
		u.Out().Linef("open_now\t%t", *place.OpenNow)
	}
	if place.TodayHours != "" {
		u.Out().Linef("today\t%s", place.TodayHours)
	}
	if strings.TrimSpace(place.GoogleMapsURI) != "" {
		u.Out().Linef("maps_uri\t%s", place.GoogleMapsURI)
	}
	for _, review := range place.Reviews {
		u.Out().Linef("review\t%.0f\t%s", review.Rating, review.Text)
	}
}

func writeMapsDirections(ctx context.Context, resp *googleapi.MapsDirectionsResponse) error {
	u := ui.FromContext(ctx)
	if outfmt.IsJSON(ctx) {
		return outfmt.WriteJSON(ctx, stdoutWriter(ctx), map[string]any{"directions": resp})
	}
	if resp == nil || len(resp.Routes) == 0 {
		u.Err().Println("No routes")
		return nil
	}
	w, flush := tableWriter(ctx)
	defer flush()
	fmt.Fprintln(w, "SUMMARY\tSTART\tEND\tDISTANCE\tDURATION")
	for _, route := range resp.Routes {
		for _, leg := range route.Legs {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", route.Summary, leg.StartAddress, leg.EndAddress, leg.Distance.Text, leg.Duration.Text)
		}
	}
	return nil
}

func writeMapsDistance(ctx context.Context, resp *googleapi.MapsDistanceMatrixResponse) error {
	u := ui.FromContext(ctx)
	if outfmt.IsJSON(ctx) {
		return outfmt.WriteJSON(ctx, stdoutWriter(ctx), map[string]any{"distanceMatrix": resp})
	}
	if resp == nil || len(resp.Rows) == 0 {
		u.Err().Println("No distances")
		return nil
	}
	w, flush := tableWriter(ctx)
	defer flush()
	fmt.Fprintln(w, "ORIGIN\tDESTINATION\tSTATUS\tDISTANCE\tDURATION")
	for i, row := range resp.Rows {
		origin := indexString(resp.OriginAddresses, i)
		for j, element := range row.Elements {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", origin, indexString(resp.DestAddresses, j), element.Status, element.Distance.Text, element.Duration.Text)
		}
	}
	return nil
}

func writeMapsGeocode(ctx context.Context, resp *googleapi.MapsGeocodeResponse) error {
	u := ui.FromContext(ctx)
	if outfmt.IsJSON(ctx) {
		return outfmt.WriteJSON(ctx, stdoutWriter(ctx), map[string]any{"geocode": resp})
	}
	if resp == nil || len(resp.Results) == 0 {
		u.Err().Println("No geocode results")
		return nil
	}
	w, flush := tableWriter(ctx)
	defer flush()
	fmt.Fprintln(w, "ADDRESS\tPLACE_ID\tLAT\tLNG\tLOCATION_TYPE")
	for _, result := range resp.Results {
		fmt.Fprintf(w, "%s\t%s\t%g\t%g\t%s\n",
			result.FormattedAddress,
			result.PlaceID,
			result.Geometry.Location.Lat,
			result.Geometry.Location.Lng,
			result.Geometry.LocationType,
		)
	}
	return nil
}

func indexString(values []string, index int) string {
	if index < 0 || index >= len(values) {
		return ""
	}
	return values[index]
}
