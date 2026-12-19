package youtube

import (
	"context"
	"fmt"
	"strings"

	yt "google.golang.org/api/youtube/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type CreateInput struct {
	registry.MutationInput
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	Privacy     string `json:"privacy,omitempty"`
}

func (in CreateInput) Validate() error {
	if e := required(in.Title); e != nil {
		return e
	}

	switch in.Privacy {
	case "", "private", "public", "unlisted":
		return nil
	}

	return invalid("privacy must be private, public, or unlisted")
}

type AddInput struct {
	registry.MutationInput
	PlaylistID string `json:"playlist_id"`
	VideoID    string `json:"video_id"`
	Position   *int64 `json:"position,omitempty"`
}

func (in AddInput) Validate() error {
	if in.Position != nil && *in.Position < -1 {
		return invalid("position must be nonnegative or -1 to append")
	}

	return required(in.PlaylistID, in.VideoID)
}

type RemoveInput struct {
	registry.MutationInput
	PlaylistID string `json:"playlist_id,omitempty"`
	VideoID    string `json:"video_id,omitempty"`
	ItemID     string `json:"item_id,omitempty"`
}

func (in RemoveInput) Validate() error {
	if (in.VideoID == "") == (in.ItemID == "") {
		return invalid("select exactly one of video_id or item_id")
	}

	if in.VideoID != "" {
		return required(in.PlaylistID, in.VideoID)
	}

	return required(in.ItemID)
}

type DeleteInput struct {
	registry.MutationInput
	PlaylistID string `json:"playlist_id"`
}

func (in DeleteInput) Validate() error { return required(in.PlaylistID) }

type SubscribeInput struct {
	registry.MutationInput
	ChannelID string `json:"channel_id"`
}

func (in SubscribeInput) Validate() error { return required(in.ChannelID) }

type UnsubscribeInput struct {
	registry.MutationInput
	ID        string `json:"id,omitempty"`
	ChannelID string `json:"channel_id,omitempty"`
}

func (in UnsubscribeInput) Validate() error {
	if (in.ID == "") == (in.ChannelID == "") {
		return invalid("select exactly one of id or channel_id")
	}

	if in.ID != "" {
		return required(in.ID)
	}

	return required(in.ChannelID)
}

type Deleted struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"id"`
}

func (s *Service) Create(ctx context.Context, a core.Access, in CreateInput) (*yt.Playlist, error) {
	c, e := s.client(ctx, a.Account, true, true)
	if e != nil {
		return nil, e
	}

	privacy := in.Privacy
	if privacy == "" {
		privacy = "private"
	}

	return wrapResult(c.Playlists.Insert([]string{partSnippet, "status"}, &yt.Playlist{Snippet: &yt.PlaylistSnippet{Title: in.Title, Description: in.Description}, Status: &yt.PlaylistStatus{PrivacyStatus: privacy}}).Context(ctx).Do())
}

func (s *Service) Add(ctx context.Context, a core.Access, in AddInput) (*yt.PlaylistItem, error) {
	c, e := s.client(ctx, a.Account, true, true)
	if e != nil {
		return nil, e
	}

	snippet := &yt.PlaylistItemSnippet{PlaylistId: in.PlaylistID, ResourceId: &yt.ResourceId{Kind: "youtube#video", VideoId: in.VideoID}}
	if in.Position != nil && *in.Position >= 0 {
		snippet.Position = *in.Position
		snippet.ForceSendFields = []string{"Position"}
	}

	return wrapResult(c.PlaylistItems.Insert([]string{partSnippet, "contentDetails"}, &yt.PlaylistItem{Snippet: snippet}).Context(ctx).Do())
}

func (s *Service) Remove(ctx context.Context, a core.Access, in RemoveInput) (Deleted, error) {
	c, e := s.client(ctx, a.Account, true, true)
	if e != nil {
		return Deleted{}, e
	}

	id := in.ItemID
	if id == "" {
		p, listErr := c.PlaylistItems.List([]string{"id"}).PlaylistId(in.PlaylistID).VideoId(in.VideoID).MaxResults(2).Context(ctx).Do()
		if listErr != nil {
			return Deleted{}, fmt.Errorf("%w", listErr)
		}

		if len(p.Items) == 0 {
			return Deleted{}, core.E("not_found", 404, "video is not in this playlist")
		}
		// Multiple occurrences require the exact item ID to avoid removing an
		// arbitrary instance when a playlist contains the same video twice.
		if len(p.Items) != 1 || p.NextPageToken != "" {
			return Deleted{}, core.E("conflict", 409, "video appears multiple times; specify item_id")
		}

		if p.Items[0] == nil || required(p.Items[0].Id) != nil {
			return Deleted{}, core.E("provider_error", 502, "playlist lookup returned no item identifier")
		}
		id = p.Items[0].Id
	}
	e = c.PlaylistItems.Delete(id).Context(ctx).Do()

	return Deleted{Deleted: e == nil, ID: id}, wrapErr(e)
}

func (s *Service) Delete(ctx context.Context, a core.Access, in DeleteInput) (Deleted, error) {
	c, e := s.client(ctx, a.Account, true, true)
	if e != nil {
		return Deleted{}, e
	}
	e = c.Playlists.Delete(in.PlaylistID).Context(ctx).Do()

	return Deleted{Deleted: e == nil, ID: in.PlaylistID}, wrapErr(e)
}

func (s *Service) Subscribe(ctx context.Context, a core.Access, in SubscribeInput) (*yt.Subscription, error) {
	c, e := s.client(ctx, a.Account, true, true)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Subscriptions.Insert([]string{partSnippet}, &yt.Subscription{Snippet: &yt.SubscriptionSnippet{ResourceId: &yt.ResourceId{Kind: "youtube#channel", ChannelId: in.ChannelID}}}).Context(ctx).Do())
}

func (s *Service) Unsubscribe(ctx context.Context, a core.Access, in UnsubscribeInput) (Deleted, error) {
	c, e := s.client(ctx, a.Account, true, true)
	if e != nil {
		return Deleted{}, e
	}

	id := in.ID
	if id == "" {
		p, listErr := c.Subscriptions.List([]string{"id"}).Mine(true).ForChannelId(in.ChannelID).MaxResults(2).Context(ctx).Do()
		if listErr != nil {
			return Deleted{}, fmt.Errorf("%w", listErr)
		}

		if len(p.Items) == 0 {
			return Deleted{}, core.E("not_found", 404, "channel is not subscribed")
		}

		if len(p.Items) != 1 || p.NextPageToken != "" {
			return Deleted{}, core.E("conflict", 409, "specify the exact subscription id")
		}

		if p.Items[0] == nil || required(p.Items[0].Id) != nil {
			return Deleted{}, core.E("provider_error", 502, "subscription lookup returned no identifier")
		}
		id = p.Items[0].Id
	}
	e = c.Subscriptions.Delete(id).Context(ctx).Do()

	return Deleted{Deleted: e == nil, ID: id}, wrapErr(e)
}

func (s *Service) Register(r *registry.Registry) error {
	d := func(id, effect, description string) registry.Descriptor {
		name := strings.ReplaceAll(id, ".", "_")
		if id == "youtube.search.list" {
			name = "youtube_search"
		}

		return registry.Descriptor{ID: id, Name: name, Product: "youtube", Effect: effect, Description: description, Sources: []string{id}, MutatesProvider: effect != "read", Preflight: func(ctx context.Context, a core.Access) error {
			// Public reads may use a configured key. Personal reads still check OAuth
			// inside their handler before any provider request.
			if effect == "read" && s.Key != "" {
				return nil
			}
			_, e := s.client(ctx, a.Account, effect != "read" || id == "youtube.comments.list", true)

			return e
		}}
	}

	calls := []func() error{
		func() error {
			return registry.Add(r, d("youtube.search.list", "read", "Search videos, channels, or playlists."), s.Search)
		},
		func() error {
			return registry.Add(r, d("youtube.channels.list", "read", "Read channels by IDs or the selected account."), s.Channels)
		},
		func() error {
			return registry.Add(r, d("youtube.videos.list", "read", "Read videos by IDs, chart, or the account's ratings."), s.Videos)
		},
		func() error {
			return registry.Add(r, d("youtube.activities.list", "read", "Read channel activities."), s.Activities)
		},
		func() error {
			return registry.Add(r, d("youtube.comments.list", "read", "Read video or channel comment threads."), s.Comments)
		},
		func() error {
			return registry.Add(r, d("youtube.playlists.list", "read", "List public or account-owned playlists."), s.Playlists)
		},
		func() error {
			return registry.Add(r, d("youtube.playlists.items.list", "read", "Read playlist items including liked videos, with complete pagination."), s.Items)
		},
		func() error {
			return registry.Add(r, d("youtube.subscriptions.list", "read", "Read the account's subscriptions with pagination."), s.Subscriptions)
		},
		func() error {
			return registry.Add(r, d("youtube.playlists.create", "write", "Create a playlist; defaults to private."), s.Create)
		},
		func() error {
			return registry.Add(r, d("youtube.playlists.add", "write", "Add a video at an optional playlist position."), s.Add)
		},
		func() error {
			return registry.Add(r, d("youtube.playlists.remove", "destructive", "Remove one exact playlist item or unambiguous video occurrence."), s.Remove)
		},
		func() error {
			return registry.Add(r, d("youtube.playlists.delete", "destructive", "Delete an account-owned playlist."), s.Delete)
		},
		func() error {
			return registry.Add(r, d("youtube.subscriptions.subscribe", "write", "Subscribe to a YouTube channel."), s.Subscribe)
		},
		func() error {
			return registry.Add(r, d("youtube.subscriptions.unsubscribe", "destructive", "Unsubscribe by exact subscription ID or channel."), s.Unsubscribe)
		},
	}
	for _, call := range calls {
		if e := call(); e != nil {
			return e
		}
	}

	return nil
}
