// Package youtube implements native YouTube browsing and playlist/subscription mutations.
package youtube

import (
	"context"
	"fmt"
	"strings"

	"google.golang.org/api/option"
	yt "google.golang.org/api/youtube/v3"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type Service struct {
	Accounts      accounts.Provider
	Key, Endpoint string
}

func (s *Service) client(ctx context.Context, a core.Account, write, personal bool) (*yt.Service, error) {
	opts := []option.ClientOption{}
	if s.Key != "" && !write && !personal {
		opts = append(opts, option.WithAPIKey(s.Key))
	} else {
		scope := yt.YoutubeReadonlyScope
		if write {
			scope = yt.YoutubeForceSslScope
		}

		client, e := s.Accounts.Client(a, scope)
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		opts = append(opts, option.WithHTTPClient(client))
	}

	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(yt.NewService(ctx, opts...))
}
func invalid(s string) error { return core.E("invalid_argument", 400, s) }
func required(values ...string) error {
	for _, v := range values {
		if strings.TrimSpace(v) == "" || len(v) > 2048 || strings.ContainsAny(v, "\r\n\x00") {
			return invalid("a required identifier is empty or invalid")
		}
	}

	return nil
}

type PageInput struct {
	registry.AccountInput
	Max  int64  `json:"max,omitempty"`
	Page string `json:"page,omitempty"`
	All  bool   `json:"all_pages,omitempty"`
}

func (in PageInput) Validate() error {
	if in.Max < 0 || in.Max > 50 {
		return invalid("max must be 1-50")
	}

	return nil
}

func (in PageInput) size() int64 {
	if in.Max == 0 {
		return 25
	}

	return in.Max
}

type ChannelInput struct {
	PageInput
	ChannelID string `json:"channel_id,omitempty"`
	Mine      bool   `json:"mine,omitempty"`
}

func (in ChannelInput) Validate() error {
	if (in.ChannelID == "") == !in.Mine {
		return invalid("select exactly one of channel_id or mine")
	}

	return in.PageInput.Validate()
}

type ChannelsInput struct {
	PageInput
	ID   string `json:"id,omitempty"`
	Mine bool   `json:"mine,omitempty"`
}

func (in ChannelsInput) Validate() error {
	if (strings.TrimSpace(in.ID) == "") == !in.Mine {
		return invalid("select exactly one of id or mine")
	}

	return in.PageInput.Validate()
}

type ItemsInput struct {
	PageInput
	PlaylistID string `json:"playlist_id"`
}

func (in ItemsInput) Validate() error {
	if e := required(in.PlaylistID); e != nil {
		return e
	}

	return in.PageInput.Validate()
}

type CommentsInput struct {
	PageInput
	ChannelID string `json:"channel_id,omitempty"`
	VideoID   string `json:"video_id,omitempty"`
}

func (in CommentsInput) Validate() error {
	if (in.ChannelID == "") == (in.VideoID == "") {
		return invalid("select exactly one of channel_id or video_id")
	}

	return in.PageInput.Validate()
}

type SearchInput struct {
	PageInput
	Query     string `json:"query"`
	ChannelID string `json:"channel_id,omitempty"`
	Type      string `json:"type,omitempty"`
	Order     string `json:"order,omitempty"`
}

func (in SearchInput) Validate() error {
	if e := required(in.Query); e != nil {
		return e
	}

	if in.Type != "" {
		for _, typ := range strings.Split(in.Type, ",") {
			switch strings.TrimSpace(typ) {
			case "video", "channel", "playlist":
			default:
				return invalid("type must contain video, channel, or playlist")
			}
		}
	}

	switch in.Order {
	case "", "date", "rating", "relevance", "title", "videoCount", "viewCount":
	default:
		return invalid("invalid search order")
	}

	return in.PageInput.Validate()
}

type VideosInput struct {
	PageInput
	ID       string   `json:"id,omitempty"`
	Chart    string   `json:"chart,omitempty"`
	Region   string   `json:"region,omitempty"`
	MyRating string   `json:"my_rating,omitempty"`
	Parts    []string `json:"parts,omitempty"`
}

var (
	defaultParts = []string{partSnippet, "contentDetails", "statistics"}
	allParts     = []string{"contentDetails", "id", "liveStreamingDetails", "localizations", "paidProductPlacementDetails", "player", "recordingDetails", partSnippet, "statistics", "status", "topicDetails"}
)

func (in VideosInput) Validate() error {
	count := 0

	for _, v := range []string{in.ID, in.Chart, in.MyRating} {
		if strings.TrimSpace(v) != "" {
			count++
		}
	}

	if count != 1 {
		return invalid("select exactly one of id, chart, or my_rating")
	}

	if in.Chart != "" && (in.Chart != "mostPopular" || in.Region == "") {
		return invalid("chart must be mostPopular with region")
	}

	if in.MyRating != "" && in.MyRating != "like" && in.MyRating != "dislike" {
		return invalid("my_rating must be like or dislike")
	}

	for _, part := range in.Parts {
		if part == "all" && len(in.Parts) != 1 {
			return invalid("all cannot be combined with explicit parts")
		}
	}

	return in.PageInput.Validate()
}

func pages[T any](ctx context.Context, in PageInput, fetch func(string, int64) ([]T, string, error)) (registry.Page[T], error) {
	out := registry.Page[T]{Items: []T{}}
	token := in.Page
	seen := map[string]bool{}

	for {
		if e := ctx.Err(); e != nil {
			return out, fmt.Errorf("%w", e)
		}

		if seen[token] {
			return out, core.E("provider_error", 502, "YouTube repeated a page token")
		}
		seen[token] = true

		items, next, e := fetch(token, in.size())
		if e != nil {
			return out, e
		}

		out.Items = append(out.Items, items...)
		out.NextPageToken = next

		out.Complete = next == ""
		if !in.All || out.Complete {
			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated YouTube reads")
		}
		token = next
	}
}

func (s *Service) Search(ctx context.Context, a core.Access, in SearchInput) (registry.Page[*yt.SearchResult], error) {
	c, e := s.client(ctx, a.Account, false, false)
	if e != nil {
		return registry.Page[*yt.SearchResult]{}, e
	}

	typ := in.Type
	if typ == "" {
		typ = "video"
	}

	types := strings.Split(typ, ",")
	for i := range types {
		types[i] = strings.TrimSpace(types[i])
	}

	return pages(ctx, in.PageInput, func(token string, n int64) ([]*yt.SearchResult, string, error) {
		call := c.Search.List([]string{partSnippet}).Q(in.Query).Type(types...).MaxResults(n).PageToken(token).Context(ctx)
		if in.ChannelID != "" {
			call = call.ChannelId(in.ChannelID)
		}

		if in.Order != "" {
			call = call.Order(in.Order)
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}

func (s *Service) Channels(ctx context.Context, a core.Access, in ChannelsInput) (registry.Page[*yt.Channel], error) {
	c, e := s.client(ctx, a.Account, false, in.Mine)
	if e != nil {
		return registry.Page[*yt.Channel]{}, e
	}

	return pages(ctx, in.PageInput, func(token string, n int64) ([]*yt.Channel, string, error) {
		call := c.Channels.List([]string{partSnippet, "contentDetails", "statistics"}).MaxResults(n).PageToken(token).Context(ctx)
		if in.Mine {
			call = call.Mine(true)
		} else {
			call = call.Id(strings.Split(in.ID, ",")...)
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}

func (s *Service) Playlists(ctx context.Context, a core.Access, in ChannelInput) (registry.Page[*yt.Playlist], error) {
	c, e := s.client(ctx, a.Account, false, in.Mine)
	if e != nil {
		return registry.Page[*yt.Playlist]{}, e
	}

	return pages(ctx, in.PageInput, func(token string, n int64) ([]*yt.Playlist, string, error) {
		call := c.Playlists.List([]string{partSnippet, "contentDetails", "status"}).MaxResults(n).PageToken(token).Context(ctx)
		if in.Mine {
			call = call.Mine(true)
		} else {
			call = call.ChannelId(in.ChannelID)
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}

func (s *Service) Activities(ctx context.Context, a core.Access, in ChannelInput) (registry.Page[*yt.Activity], error) {
	c, e := s.client(ctx, a.Account, false, in.Mine)
	if e != nil {
		return registry.Page[*yt.Activity]{}, e
	}

	return pages(ctx, in.PageInput, func(token string, n int64) ([]*yt.Activity, string, error) {
		call := c.Activities.List([]string{partSnippet, "contentDetails"}).MaxResults(n).PageToken(token).Context(ctx)
		if in.Mine {
			call = call.Mine(true)
		} else {
			call = call.ChannelId(in.ChannelID)
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}

func (s *Service) Items(ctx context.Context, a core.Access, in ItemsInput) (registry.Page[*yt.PlaylistItem], error) {
	if in.Max == 0 {
		in.Max = 50
	}
	// All playlist item reads use OAuth, including private/liked playlists.
	c, e := s.client(ctx, a.Account, false, true)
	if e != nil {
		return registry.Page[*yt.PlaylistItem]{}, e
	}

	return pages(ctx, in.PageInput, func(token string, n int64) ([]*yt.PlaylistItem, string, error) {
		p, e := c.PlaylistItems.List([]string{partSnippet, "contentDetails"}).PlaylistId(in.PlaylistID).MaxResults(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}

func (s *Service) Subscriptions(ctx context.Context, a core.Access, in PageInput) (registry.Page[*yt.Subscription], error) {
	if in.Max == 0 {
		in.Max = 50
	}

	c, e := s.client(ctx, a.Account, false, true)
	if e != nil {
		return registry.Page[*yt.Subscription]{}, e
	}

	return pages(ctx, in, func(token string, n int64) ([]*yt.Subscription, string, error) {
		p, e := c.Subscriptions.List([]string{partSnippet, "contentDetails"}).Mine(true).MaxResults(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}

func (s *Service) Comments(ctx context.Context, a core.Access, in CommentsInput) (registry.Page[*yt.CommentThread], error) {
	c, e := s.client(ctx, a.Account, s.Key == "", s.Key == "")
	if e != nil {
		return registry.Page[*yt.CommentThread]{}, e
	}

	return pages(ctx, in.PageInput, func(token string, n int64) ([]*yt.CommentThread, string, error) {
		call := c.CommentThreads.List([]string{partSnippet, "replies"}).MaxResults(n).PageToken(token).TextFormat("plainText").Context(ctx)
		if in.VideoID != "" {
			call = call.VideoId(in.VideoID)
		} else {
			call = call.AllThreadsRelatedToChannelId(in.ChannelID)
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}

func (s *Service) Videos(ctx context.Context, a core.Access, in VideosInput) (registry.Page[*yt.Video], error) {
	c, e := s.client(ctx, a.Account, false, in.MyRating != "")
	if e != nil {
		return registry.Page[*yt.Video]{}, e
	}

	parts := in.Parts
	if len(parts) == 0 {
		parts = defaultParts
	}

	if len(parts) == 1 && parts[0] == "all" {
		parts = allParts
	}

	return pages(ctx, in.PageInput, func(token string, n int64) ([]*yt.Video, string, error) {
		call := c.Videos.List(parts).MaxResults(n).PageToken(token).Context(ctx)

		switch {
		case in.ID != "":
			call = call.Id(strings.Split(in.ID, ",")...)
		case in.Chart != "":
			call = call.Chart(in.Chart).RegionCode(in.Region)
		default:
			call = call.MyRating(in.MyRating)
		}

		p, e := call.Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Items, p.NextPageToken, nil
	})
}
