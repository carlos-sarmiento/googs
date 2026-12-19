package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

type SettingsInput struct {
	registry.AccountInput
	CalendarID  string  `json:"calendar_id,omitempty"`
	RequestID   string  `json:"request_id,omitempty"`
	Check       bool    `json:"check,omitempty"`
	Summary     *string `json:"summary,omitempty"`
	Description *string `json:"description,omitempty"`
	Location    *string `json:"location,omitempty"`
	Timezone    *string `json:"timezone,omitempty"`
}

func (in SettingsInput) mutation() CalendarMutationInput {
	return CalendarMutationInput{MutationInput: registry.MutationInput{AccountInput: in.AccountInput, RequestID: in.RequestID}, CalendarID: in.CalendarID, Summary: in.Summary, Description: in.Description, Location: in.Location, Timezone: in.Timezone}
}

func (in SettingsInput) Validate() error {
	changes := in.Summary != nil || in.Description != nil || in.Location != nil || in.Timezone != nil
	if in.Check && changes {
		return invalid("check cannot be combined with setting changes")
	}

	if !in.Check && !changes {
		return invalid("provide a setting change or check")
	}

	return in.mutation().Validate()
}

type SettingsComparison struct {
	CalendarID           string `json:"calendar_id"`
	CalendarSummary      string `json:"calendar_summary"`
	CalendarTimezone     string `json:"calendar_timezone"`
	CalendarListSummary  string `json:"calendar_list_summary"`
	CalendarListTimezone string `json:"calendar_list_timezone"`
	TimezonesMatch       bool   `json:"timezones_match"`
}
type SettingsResult struct {
	Calendar   *gcal.Calendar      `json:"calendar,omitempty"`
	Comparison *SettingsComparison `json:"comparison,omitempty"`
}

func (s *Service) Settings(ctx context.Context, a core.Access, in SettingsInput) (SettingsResult, error) {
	if err := in.Validate(); err != nil {
		return SettingsResult{}, core.BeforeEffect(err)
	}

	if !in.Check {
		result, err := s.UpdateCalendar(ctx, a, in.mutation())
		return SettingsResult{Calendar: result}, err
	}

	c, err := s.client(ctx, a.Account, false)
	if err != nil {
		return SettingsResult{}, err
	}

	id, err := s.resolve(ctx, c, a.Account, in.CalendarID)
	if err != nil {
		return SettingsResult{}, err
	}

	cal, err := c.Calendars.Get(id).Context(ctx).Do()
	if err != nil {
		return SettingsResult{}, fmt.Errorf("%w", err)
	}

	entry, err := c.CalendarList.Get(id).Context(ctx).Do()
	if err != nil {
		return SettingsResult{}, fmt.Errorf("%w", err)
	}
	tz, listTZ := strings.TrimSpace(cal.TimeZone), strings.TrimSpace(entry.TimeZone)

	return SettingsResult{Comparison: &SettingsComparison{CalendarID: id, CalendarSummary: cal.Summary, CalendarTimezone: tz, CalendarListSummary: entry.Summary, CalendarListTimezone: listTZ, TimezonesMatch: tz == listTZ}}, nil
}

func (s *Service) registerSettings(r *registry.Registry) error {
	d := registry.Descriptor{ID: "calendar.update-calendar", Name: "calendar_update_calendar", Product: "calendar", Effect: "read", Description: "Compare calendar and subscription settings with check, or patch calendar settings. Writes require request_id and write authorization.", Sources: []string{"calendar.update-calendar"}, MutatesProvider: true}
	d.Resolve = func(raw json.RawMessage) (string, string, error) {
		var in SettingsInput
		if err := strictjson.Decode(raw, &in); err != nil {
			return "", "", invalid("invalid calendar settings input")
		}

		if err := in.Validate(); err != nil {
			return "", "", err
		}

		effect := "write"
		if in.Check {
			effect = "read"
		}

		return "calendar", effect, nil
	}
	d.Preflight = func(ctx context.Context, a core.Access) error {
		_, err := s.client(ctx, a.Account, !strings.HasSuffix(a.Capability, ".read"))
		return err
	}

	return wrapErr(registry.Add(r, d, s.Settings))
}
