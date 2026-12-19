package calendar

import (
	"context"
	"testing"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestRecurringCreateRequiresTimezonesBeforeAnyProviderEffect(t *testing.T) {
	summary := "test"
	in := CreateInput{EventFields: EventFields{Summary: &summary, Start: "2026-11-23T10:00:00-06:00", End: "2026-11-23T11:00:00-06:00", Recurrence: []string{"RRULE:FREQ=DAILY;COUNT=3"}}}
	// No provider or Zoom client: validation must reject before either is accessed.
	s := &Service{}

	for _, zoom := range []bool{false, true} {
		in.WithZoom = zoom
		assertLedgerErrorReplay(t, "calendar.create", in, "invalid_argument", func(ctx context.Context) (any, error) { return s.Create(ctx, core.Access{}, in) })
	}

	in.WithZoom = false
	for _, zone := range []string{"America/Chicago", "UTC"} {
		in.Timezone = zone
		if err := in.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	in.Timezone = ""

	in.StartTimezone = "America/Chicago"
	if err := in.Validate(); err == nil {
		t.Fatal("missing end timezone accepted")
	}

	in.EndTimezone = "America/Chicago"
	if err := in.Validate(); err != nil {
		t.Fatal(err)
	}

	in = CreateInput{EventFields: EventFields{Event: &gcal.Event{Start: &gcal.EventDateTime{Date: "2026-11-23"}, End: &gcal.EventDateTime{Date: "2026-11-24"}, Recurrence: []string{"RRULE:FREQ=DAILY;COUNT=3"}}}}
	if err := in.Validate(); err != nil {
		t.Fatal("all-day recurrence rejected", err)
	}
}
