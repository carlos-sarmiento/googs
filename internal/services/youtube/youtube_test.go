package youtube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	yt "google.golang.org/api/youtube/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type provider struct {
	client *http.Client
	scopes []string
}

func (p *provider) Client(_ core.Account, scopes ...string) (*http.Client, error) {
	p.scopes = append(p.scopes, scopes...)
	return p.client, nil
}

func TestYouTubeNativeWorkflowAndScope(t *testing.T) {
	calls := 0
	postCount := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/youtube/v3")

		w.Header().Set("Content-Type", "application/json")

		if r.Method == "POST" {
			postCount++

			var body map[string]any
			if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
				t.Error(e)
			}

			if r.URL.Path == "/playlists" {
				if body["status"].(map[string]any)["privacyStatus"] != "private" {
					t.Error("playlist was not private by default")
				}
			}

			if r.URL.Path == "/playlistItems" {
				if body["snippet"].(map[string]any)["position"] != float64(0) {
					t.Error("position zero was omitted")
				}
			}

			w.Write([]byte(`{"id":"created"}`))

			return
		}

		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}

		if r.URL.Path == "/search" {
			w.Write([]byte(`{"items":[{"id":{"kind":"youtube#video","videoId":"video"}}]}`))
			return
		}

		if r.URL.Path == "/subscriptions" && r.URL.Query().Get("forChannelId") != "" {
			w.Write([]byte(`{"items":[{"id":"subscription"}]}`))
			return
		}

		if r.URL.Path == "/playlistItems" && r.URL.Query().Get("videoId") != "" {
			w.Write([]byte(`{"items":[{"id":"item"}]}`))
			return
		}

		if (r.URL.Path == "/playlistItems" || r.URL.Path == "/subscriptions") && r.URL.Query().Get("maxResults") != "50" {
			t.Error("default page size changed")
		}

		if r.URL.Path == "/playlistItems" && r.URL.Query().Get("pageToken") == "" {
			w.Write([]byte(`{"items":[{"id":"first"}],"nextPageToken":"next"}`))
			return
		}

		w.Write([]byte(`{"items":[{"id":"second"}]}`))
	}))
	defer srv.Close()
	p := &provider{client: srv.Client()}
	s := Service{Accounts: p, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}

	if len(reg.List()) != 14 {
		t.Fatal("missing YouTube operations")
	}

	for _, tc := range []struct{ name, args string }{
		{"youtube_search", `"query":"music"`},
		{"youtube_channels_list", `"mine":true`},
		{"youtube_videos_list", `"id":"v","parts":["all"]`},
		{"youtube_activities_list", `"channel_id":"c"`},
		{"youtube_comments_list", `"video_id":"v"`},
		{"youtube_playlists_list", `"mine":true`},
		{"youtube_playlists_items_list", `"playlist_id":"LL","all_pages":true`},
		{"youtube_subscriptions_list", `"all_pages":true`},
		{"youtube_playlists_create", `"request_id":"r","title":"Private playlist"`},
		{"youtube_playlists_add", `"request_id":"r","playlist_id":"p","video_id":"v","position":0`},
		{"youtube_playlists_remove", `"request_id":"r","playlist_id":"p","video_id":"v"`},
		{"youtube_playlists_delete", `"request_id":"r","playlist_id":"p"`},
		{"youtube_subscriptions_subscribe", `"request_id":"r","channel_id":"c"`},
		{"youtube_subscriptions_unsubscribe", `"request_id":"r","channel_id":"c"`},
	} {
		op, ok := reg.Get(tc.name)
		if !ok {
			t.Fatal(tc.name)
		}

		result, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p",`+tc.args+`}`))
		if e != nil {
			t.Fatal(tc.name, e)
		}

		if tc.name == "youtube_playlists_items_list" {
			page := result.(registry.Page[*yt.PlaylistItem])
			if !page.Complete || len(page.Items) != 2 {
				t.Fatal("playlist pagination truncated")
			}
		}

		if tc.name == "youtube_comments_list" && p.scopes[len(p.scopes)-1] != yt.YoutubeForceSslScope {
			t.Fatal("comments used insufficient readonly scope")
		}
	}

	if calls != 17 || postCount != 3 {
		t.Fatal("wrong workflow request counts", calls, postCount)
	}
}

func TestAmbiguousPlaylistRemovalDoesNotDelete(t *testing.T) {
	deleted := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "DELETE" {
			deleted = true
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[{"id":"first"},{"id":"second"}]}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.Remove(context.Background(), core.Access{}, RemoveInput{PlaylistID: "p", VideoID: "v"})
	if e == nil || deleted {
		t.Fatal("ambiguous occurrence was deleted")
	}
}

func TestYouTubeValidationAndReadOnlyRegistration(t *testing.T) {
	s := Service{}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ name, args string }{
		{"youtube_channels_list", `"mine":true,"id":"c"`},
		{"youtube_videos_list", `"id":"v","my_rating":"like"`},
		{"youtube_videos_list", `"chart":"mostPopular"`},
		{"youtube_search", `"query":"x","type":"invalid"`},
		{"youtube_playlists_create", `"request_id":"r","title":"x","privacy":"invalid"`},
	} {
		op, _ := r.Get(tc.name)
		if e := op.Validate(json.RawMessage(`{"account":"p",` + tc.args + `}`)); e == nil {
			t.Fatal("invalid input accepted", tc.name)
		}
	}

	for _, op := range r.List() {
		if strings.HasSuffix(op.ID, ".list") && op.Effect != "read" {
			t.Fatal("read operation has mutation capability", op.ID)
		}
	}
}
