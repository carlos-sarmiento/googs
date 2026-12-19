package calendar

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
)

type ExtendedFields struct {
	RRule               []string `json:"rrule,omitempty"`
	Reminder            []string `json:"reminder,omitempty"`
	Attachment          []string `json:"attachment,omitempty"`
	PrivateProp         []string `json:"private_prop,omitempty"`
	SharedProp          []string `json:"shared_prop,omitempty"`
	SourceURL           string   `json:"source_url,omitempty"`
	SourceTitle         string   `json:"source_title,omitempty"`
	FocusAutoDecline    string   `json:"focus_auto_decline,omitempty"`
	FocusDeclineMessage *string  `json:"focus_decline_message,omitempty"`
	FocusChatStatus     string   `json:"focus_chat_status,omitempty"`
	OOOAutoDecline      string   `json:"ooo_auto_decline,omitempty"`
	OOODeclineMessage   *string  `json:"ooo_decline_message,omitempty"`
	WorkingLocationType string   `json:"working_location_type,omitempty"`
	WorkingOfficeLabel  string   `json:"working_office_label,omitempty"`
	WorkingBuildingID   string   `json:"working_building_id,omitempty"`
	WorkingFloorID      string   `json:"working_floor_id,omitempty"`
	WorkingDeskID       string   `json:"working_desk_id,omitempty"`
	WorkingCustomLabel  string   `json:"working_custom_label,omitempty"`
	LocationSearch      string   `json:"location_search,omitempty"`
	PlaceID             string   `json:"place_id,omitempty"`
	PlaceLanguage       string   `json:"place_language,omitempty"`
	PlaceRegion         string   `json:"place_region,omitempty"`
}

func parseReminder(value string) (*gcal.EventReminder, error) {
	method, duration, ok := strings.Cut(value, ":")
	if !ok || (method != "email" && method != "popup") {
		return nil, invalid("reminder must be email:duration or popup:duration")
	}
	duration = strings.TrimSpace(duration)
	multiplier := int64(1)

	if len(duration) > 0 {
		switch duration[len(duration)-1] {
		case 'w':
			multiplier = 10080
			duration = duration[:len(duration)-1]
		case 'd':
			multiplier = 1440
			duration = duration[:len(duration)-1]
		case 'h':
			multiplier = 60
			duration = duration[:len(duration)-1]
		case 'm':
			duration = duration[:len(duration)-1]
		}
	}

	n, e := strconv.ParseInt(duration, 10, 64)
	if e != nil || n < 0 || n > 40320/multiplier {
		return nil, invalid("reminder duration must be 0 through 40320 minutes")
	}

	return &gcal.EventReminder{Method: method, Minutes: n * multiplier, ForceSendFields: []string{"Minutes"}}, nil
}

func parseProps(values []string) (map[string]string, error) {
	if values == nil {
		return nil, nil //nolint:nilnil // nil map means no properties were given
	}
	out := map[string]string{}

	for _, v := range values {
		k, value, ok := strings.Cut(v, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, invalid("extended properties must be key=value")
		}

		k = strings.TrimSpace(k)
		if old, exists := out[k]; exists && old != value {
			return nil, invalid("conflicting duplicate extended property")
		}
		out[k] = value
	}

	return out, nil
}

func (in EventFields) extended(event *gcal.Event) error {
	if in.RRule != nil {
		if in.Recurrence != nil && !reflect.DeepEqual(in.RRule, in.Recurrence) {
			return invalid("rrule conflicts with recurrence")
		}
		event.Recurrence = in.RRule
		event.ForceSendFields = append(event.ForceSendFields, "Recurrence")
	}

	if in.Reminder != nil {
		if in.Reminders != nil || in.NoReminders {
			return invalid("reminder conflicts with reminders or no_reminders")
		}

		if len(in.Reminder) > 5 {
			return invalid("at most five reminders are allowed")
		}
		items := []*gcal.EventReminder{}

		for _, raw := range in.Reminder {
			if strings.TrimSpace(raw) == "" {
				continue
			}

			r, e := parseReminder(raw)
			if e != nil {
				return e
			}

			items = append(items, r)
		}
		event.Reminders = &gcal.EventReminders{UseDefault: false, Overrides: items, ForceSendFields: []string{"UseDefault", "Overrides"}}
	}

	if in.Attachment != nil {
		event.Attachments = []*gcal.EventAttachment{}

		for _, raw := range in.Attachment {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}

			u, e := url.Parse(raw)
			if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				return invalid("attachment must be an HTTPS file URL")
			}

			event.Attachments = append(event.Attachments, &gcal.EventAttachment{FileUrl: raw})
		}

		event.ForceSendFields = append(event.ForceSendFields, "Attachments")
	}

	if e := in.extendedProps(event); e != nil {
		return e
	}

	if e := in.extendedStatus(event); e != nil {
		return e
	}

	if in.LocationSearch != "" && in.PlaceID != "" {
		return invalid("location_search and place_id are mutually exclusive")
	}

	if in.Location != nil && (in.LocationSearch != "" || in.PlaceID != "") {
		return invalid("location cannot be combined with place lookup")
	}

	return nil
}

// extendedProps applies the private and shared extended properties.
func (in EventFields) extendedProps(event *gcal.Event) error {
	private, e := parseProps(in.PrivateProp)
	if e != nil {
		return e
	}

	shared, e := parseProps(in.SharedProp)
	if e != nil {
		return e
	}

	if private != nil || shared != nil {
		if event.ExtendedProperties == nil {
			event.ExtendedProperties = &gcal.EventExtendedProperties{}
		}

		merge := func(dst *map[string]string, src map[string]string) error {
			if *dst == nil {
				*dst = map[string]string{}
			}

			for k, v := range src {
				if old, exists := (*dst)[k]; exists && old != v {
					return invalid("conflicting typed and flattened extended properties")
				}
				(*dst)[k] = v
			}

			return nil
		}
		if e = merge(&event.ExtendedProperties.Private, private); e != nil {
			return e
		}

		if e = merge(&event.ExtendedProperties.Shared, shared); e != nil {
			return e
		}
	}

	return nil
}

// extendedStatus applies the source, focus time, out-of-office and working
// location fields.
func (in EventFields) extendedStatus(event *gcal.Event) error {
	if in.SourceURL != "" || in.SourceTitle != "" {
		u, e := url.Parse(in.SourceURL)
		if e != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
			return invalid("source_url must be an HTTP URL")
		}
		event.Source = &gcal.EventSource{Url: in.SourceURL, Title: in.SourceTitle}
	}

	if in.FocusAutoDecline != "" || in.FocusDeclineMessage != nil || in.FocusChatStatus != "" {
		mode, e := declineMode(in.FocusAutoDecline)
		if e != nil {
			return e
		}

		chat := in.FocusChatStatus
		if chat == "" {
			chat = "doNotDisturb"
		}

		if chat != "available" && chat != "doNotDisturb" {
			return invalid("invalid focus_chat_status")
		}

		message := ""
		if in.FocusDeclineMessage != nil {
			message = *in.FocusDeclineMessage
		}

		event.FocusTimeProperties = &gcal.EventFocusTimeProperties{AutoDeclineMode: mode, ChatStatus: chat, DeclineMessage: message}
		if in.FocusDeclineMessage != nil {
			event.FocusTimeProperties.ForceSendFields = append(event.FocusTimeProperties.ForceSendFields, "DeclineMessage")
		}
	}

	if in.OOOAutoDecline != "" || in.OOODeclineMessage != nil {
		mode, e := declineMode(in.OOOAutoDecline)
		if e != nil {
			return e
		}

		message := ""
		if in.OOODeclineMessage != nil {
			message = *in.OOODeclineMessage
		}

		event.OutOfOfficeProperties = &gcal.EventOutOfOfficeProperties{AutoDeclineMode: mode, DeclineMessage: message}
		if in.OOODeclineMessage != nil {
			event.OutOfOfficeProperties.ForceSendFields = append(event.OutOfOfficeProperties.ForceSendFields, "DeclineMessage")
		}
	}

	if in.WorkingLocationType != "" {
		props := &gcal.EventWorkingLocationProperties{}

		switch in.WorkingLocationType {
		case "home":
			props.Type = "homeOffice"
			props.HomeOffice = map[string]any{}
		case "office":
			props.Type = "officeLocation"
			props.OfficeLocation = &gcal.EventWorkingLocationPropertiesOfficeLocation{Label: in.WorkingOfficeLabel, BuildingId: in.WorkingBuildingID, FloorId: in.WorkingFloorID, DeskId: in.WorkingDeskID}
		case "custom":
			if in.WorkingCustomLabel == "" {
				return invalid("working_custom_label is required")
			}
			props.Type = "customLocation"
			props.CustomLocation = &gcal.EventWorkingLocationPropertiesCustomLocation{Label: in.WorkingCustomLabel}
		default:
			return invalid("invalid working_location_type")
		}
		event.WorkingLocationProperties = props
	}

	return nil
}

func (s *Service) enrichPlace(ctx context.Context, in EventFields, event *gcal.Event) error {
	if in.LocationSearch == "" && in.PlaceID == "" {
		return nil
	}

	if s.PlacesAPIKey == "" {
		return core.BeforeEffect(core.E("provider_unavailable", 503, "Google Places API key is not configured"))
	}
	options := make([]googleapi.PlacesClientOption, 0, 1+len(s.PlacesOptions))
	options = append(options, googleapi.WithPlacesHTTPClient(&http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}))
	options = append(options, s.PlacesOptions...)
	c := googleapi.NewPlacesClient(s.PlacesAPIKey, options...)
	opts := googleapi.PlacesLookupOptions{LanguageCode: in.PlaceLanguage, RegionCode: in.PlaceRegion}
	var place *googleapi.Place

	var e error
	if in.LocationSearch != "" {
		place, e = c.TextSearch(ctx, in.LocationSearch, opts)
	} else {
		place, e = c.Details(ctx, strings.TrimPrefix(in.PlaceID, "places/"), opts)
	}

	if e != nil {
		return core.BeforeEffect(e)
	}

	if place == nil {
		return core.BeforeEffect(core.E("provider_error", 502, "Places lookup returned no place"))
	}

	event.Location = strings.Trim(strings.TrimSpace(place.Name)+", "+strings.TrimSpace(place.FormattedAddress), ", ")
	if event.Location == "" {
		event.Location = place.ID
	}

	if event.ExtendedProperties == nil {
		event.ExtendedProperties = &gcal.EventExtendedProperties{}
	}

	if event.ExtendedProperties.Private == nil {
		event.ExtendedProperties.Private = map[string]string{}
	}

	if place.ID != "" {
		event.ExtendedProperties.Private["gog.place_id"] = place.ID
	}

	if place.GoogleMapsURI != "" {
		event.ExtendedProperties.Private["gog.place_maps_uri"] = place.GoogleMapsURI
	}

	return nil
}

// parseAttendees preserves the CLI's optional/resource/comment modifiers while
// rejecting unknown modifiers instead of sending them as part of an address.
func parseAttendees(value string) ([]*gcal.EventAttendee, error) {
	out := []*gcal.EventAttendee{}

	for _, raw := range strings.Split(value, ",") {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		parts := strings.Split(raw, ";")

		email := strings.TrimSpace(parts[0])
		if email == "" {
			return nil, invalid("attendee email is required")
		}
		attendee := &gcal.EventAttendee{Email: email}

		for _, modifier := range parts[1:] {
			modifier = strings.TrimSpace(modifier)
			switch {
			case strings.EqualFold(modifier, "optional"):
				attendee.Optional = true
			case strings.EqualFold(modifier, "resource"):
				attendee.Resource = true
			case strings.HasPrefix(strings.ToLower(modifier), "comment="):
				attendee.Comment = strings.TrimSpace(modifier[len("comment="):])
			default:
				return nil, invalid("unknown attendee modifier")
			}
		}

		out = append(out, attendee)
	}

	return out, nil
}
