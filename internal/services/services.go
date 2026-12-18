// Package services registers the native product surface for serving and coverage.
package services

import (
	"path/filepath"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services/calendar"
	"github.com/carlos-sarmiento/googs/internal/services/contacts"
	"github.com/carlos-sarmiento/googs/internal/services/docs"
	"github.com/carlos-sarmiento/googs/internal/services/drive"
	"github.com/carlos-sarmiento/googs/internal/services/gmail"
	"github.com/carlos-sarmiento/googs/internal/services/maps"
	"github.com/carlos-sarmiento/googs/internal/services/photos"
	"github.com/carlos-sarmiento/googs/internal/services/sheets"
	"github.com/carlos-sarmiento/googs/internal/services/slides"
	"github.com/carlos-sarmiento/googs/internal/services/youtube"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

// Register must be the only production product registration entrypoint. Nil
// dependencies are allowed for offline schema inspection; never invoke those handlers.
type Options struct {
	ProviderKeys   map[string]string
	StateDirectory string
	GmailTracking  map[string]gmail.TrackingConfig
	CalendarZoom   map[string]calendar.ZoomConfig
}

func Register(r *registry.Registry, a accounts.Provider, t *transfers.Store, options ...Options) error {
	var config Options
	if len(options) > 0 {
		config = options[0]
	}
	gmailService := gmail.Service{Accounts: a, Transfers: t, StateDirectory: filepath.Join(config.StateDirectory, "gmail"), Tracking: config.GmailTracking}
	if err := gmailService.Register(r); err != nil {
		return err
	}
	zoomClients, err := calendar.NewZoomClients(config.CalendarZoom)
	if err != nil {
		return err
	}
	calendarService := calendar.Service{Accounts: a, StateDirectory: filepath.Join(config.StateDirectory, "calendar"), PlacesAPIKey: config.ProviderKeys["maps"], Zoom: zoomClients}
	if err := calendarService.Register(r); err != nil {
		return err
	}
	contactsService := contacts.Service{Accounts: a, Transfers: t}
	if err := contactsService.Register(r); err != nil {
		return err
	}
	docsService := docs.Service{Accounts: a, Transfers: t}
	if err := docsService.Register(r); err != nil {
		return err
	}
	sheetsService := sheets.Service{Accounts: a, Transfers: t}
	if err := sheetsService.Register(r); err != nil {
		return err
	}
	slideService := slides.Service{Accounts: a, Transfers: t}
	if err := slideService.Register(r); err != nil {
		return err
	}
	y := youtube.Service{Accounts: a, Key: config.ProviderKeys["youtube"]}
	if err := y.Register(r); err != nil {
		return err
	}
	m := maps.Service{Key: config.ProviderKeys["maps"]}
	if err := m.Register(r); err != nil {
		return err
	}
	p := photos.Service{Accounts: a, Transfers: t}
	if err := p.Register(r); err != nil {
		return err
	}
	d := drive.Service{Accounts: a, Transfers: t}
	return d.Register(r)
}
