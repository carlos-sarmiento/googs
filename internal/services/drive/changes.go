package drive

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/google/uuid"

	"google.golang.org/api/drive/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type StartTokenInput struct {
	registry.AccountInput
	DriveID string `json:"drive_id,omitempty"`
}
type ChangesInput struct {
	StartTokenInput
	Token          string `json:"token,omitempty"`
	Page           string `json:"page,omitempty"`
	Max            int64  `json:"max,omitempty"`
	All            bool   `json:"all_pages,omitempty"`
	IncludeRemoved *bool  `json:"include_removed,omitempty"`
}

func (in ChangesInput) Validate() error {
	if in.Token == "" && in.Page == "" {
		return invalid("token or page is required")
	}

	if in.Token != "" && in.Page != "" && in.Token != in.Page {
		return invalid("token and page conflict")
	}

	if in.Max < 0 || in.Max > 1000 {
		return invalid("max must be 1-1000")
	}

	return nil
}

type ChangesResult struct {
	Items             []*drive.Change `json:"items"`
	NextPageToken     string          `json:"next_page_token,omitempty"`
	NewStartPageToken string          `json:"new_start_page_token,omitempty"`
	Complete          bool            `json:"complete"`
}
type PollInput struct {
	ChangesInput
	FilterFile      string `json:"filter_file,omitempty"`
	IntervalSeconds int    `json:"interval_seconds,omitempty"`
	MaxIterations   int    `json:"max_iterations,omitempty"`
}

func (in PollInput) Validate() error {
	if e := in.ChangesInput.Validate(); e != nil {
		return e
	}

	if in.IntervalSeconds < 0 || in.IntervalSeconds > 60 || in.MaxIterations < 0 || in.MaxIterations > 60 {
		return invalid("polling interval and iterations must be 1-60")
	}

	return nil
}

type WatchInput struct {
	registry.MutationInput
	DriveID      string `json:"drive_id,omitempty"`
	Token        string `json:"token"`
	ChannelID    string `json:"channel_id,omitempty"`
	WebhookURL   string `json:"webhook_url"`
	ChannelToken string `json:"channel_token,omitempty"`
	ExpirationMS int64  `json:"expiration_ms,omitempty"`
}

func (in WatchInput) Validate() error {
	if e := required(in.Token); e != nil {
		return e
	}

	u, e := url.Parse(in.WebhookURL)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		return invalid("webhook_url must be an HTTPS URL")
	}

	if in.ExpirationMS < 0 {
		return invalid("expiration_ms cannot be negative")
	}

	return nil
}

type StopInput struct {
	registry.MutationInput
	ChannelID  string `json:"channel_id"`
	ResourceID string `json:"resource_id"`
}

func (in StopInput) Validate() error { return required(in.ChannelID, in.ResourceID) }
func (s *Service) StartToken(ctx context.Context, a core.Access, in StartTokenInput) (*drive.StartPageToken, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	call := c.Changes.GetStartPageToken().SupportsAllDrives(true).Context(ctx)
	if in.DriveID != "" {
		call = call.DriveId(in.DriveID)
	}

	return wrapResult(call.Do())
}

func (s *Service) Changes(ctx context.Context, a core.Access, in ChangesInput) (ChangesResult, error) {
	out := ChangesResult{Items: []*drive.Change{}}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return out, e
	}

	token := in.Token
	if in.Page != "" {
		token = in.Page
	}

	n := in.Max
	if n == 0 {
		n = 100
	}
	removed := in.IncludeRemoved == nil || *in.IncludeRemoved

	seen := map[string]bool{}
	for {
		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a change cursor")
		}
		seen[token] = true

		call := c.Changes.List(token).PageSize(n).IncludeRemoved(removed).SupportsAllDrives(true).IncludeItemsFromAllDrives(true).Fields("*").Context(ctx)
		if in.DriveID != "" {
			call = call.DriveId(in.DriveID)
		}

		p, e := call.Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}

		for _, change := range p.Changes {
			if change != nil {
				clean(change.File)
			}
		}
		out.Items = append(out.Items, p.Changes...)
		out.NextPageToken = p.NextPageToken
		out.NewStartPageToken = p.NewStartPageToken

		out.Complete = p.NextPageToken == ""
		if !in.All || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated change reads")
		}
		token = p.NextPageToken
	}
}

func (s *Service) Poll(ctx context.Context, a core.Access, in PollInput) (ChangesResult, error) {
	iterations := in.MaxIterations
	if iterations == 0 {
		iterations = 1
	}

	interval := in.IntervalSeconds
	if interval == 0 {
		interval = 60
	}
	input := in.ChangesInput
	input.All = true
	var out ChangesResult

	for i := 0; i < iterations; i++ {
		var e error

		out, e = s.Changes(ctx, a, input)
		if e != nil {
			return out, e
		}

		if in.FilterFile != "" {
			filtered := []*drive.Change{}

			for _, change := range out.Items {
				if change != nil && change.FileId == in.FilterFile {
					filtered = append(filtered, change)
				}
			}
			out.Items = filtered
		}

		if len(out.Items) > 0 || i+1 == iterations {
			return out, nil
		}

		if out.NewStartPageToken != "" {
			input.Token = out.NewStartPageToken
			input.Page = ""
		}

		timer := time.NewTimer(time.Duration(interval) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return out, wrapErr(ctx.Err())
		case <-timer.C:
		}
	}

	return out, nil
}

func (s *Service) WatchChanges(ctx context.Context, a core.Access, in WatchInput) (*drive.Channel, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.ChannelID == "" {
		in.ChannelID = uuid.NewString()
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	call := c.Changes.Watch(in.Token, &drive.Channel{Id: in.ChannelID, Type: "web_hook", Address: in.WebhookURL, Token: in.ChannelToken, Expiration: in.ExpirationMS}).SupportsAllDrives(true).IncludeItemsFromAllDrives(true).Context(ctx)
	if in.DriveID != "" {
		call = call.DriveId(in.DriveID)
	}

	result, e := call.Do()
	if result != nil {
		result.Token = ""
	}

	return result, wrapErr(e)
}

func (s *Service) StopChanges(ctx context.Context, a core.Access, in StopInput) (Result, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return Result{}, e
	}
	e = c.Channels.Stop(&drive.Channel{Id: in.ChannelID, ResourceId: in.ResourceID}).Context(ctx).Do()

	return Result{Success: e == nil}, wrapErr(e)
}

func (s *Service) registerChanges(r *registry.Registry) error {
	d := s.descriptor

	calls := []func() error{
		func() error {
			return registry.Add(r, d("drive.changes.start-token", "read", "Read a Drive changes cursor."), s.StartToken)
		},
		func() error {
			return registry.Add(r, d("drive.changes.list", "read", "Read Drive changes with both continuation and new start cursors."), s.Changes)
		},
		func() error {
			return registry.Add(r, d("drive.changes.poll", "read", "Bounded change polling. Pass the returned new_start_page_token on the next call; no shell hooks or server paths."), s.Poll)
		},
		func() error {
			return registry.Add(r, d("drive.changes.watch", "admin", "Register an existing HTTPS webhook for Drive change notifications."), s.WatchChanges)
		},
		func() error {
			return registry.Add(r, d("drive.changes.stop", "admin", "Stop an existing Drive change notification channel."), s.StopChanges)
		},
	}
	for _, call := range calls {
		if e := call(); e != nil {
			return e
		}
	}

	return nil
}
