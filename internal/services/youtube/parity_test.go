package youtube

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	yt "google.golang.org/api/youtube/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestYouTubeReadFieldMapping(t *testing.T) {
	for _, tc := range []struct {
		name, args, path string
		query            map[string]string
	}{
		{"youtube_search", `"query":"music","channel_id":"c","type":"video, channel,playlist","order":"date","max":7,"page":"p"`, "search", map[string]string{"q": "music", "channelId": "c", "type": "video,channel,playlist", "order": "date", "maxResults": "7", "pageToken": "p"}},
		{"youtube_channels_list", `"id":"c1,c2","max":7,"page":"p"`, "channels", map[string]string{"id": "c1,c2", "maxResults": "7", "pageToken": "p"}},
		{"youtube_channels_list", `"mine":true`, "channels", map[string]string{"mine": "true", "maxResults": "25"}},
		{"youtube_videos_list", `"id":"v1,v2","parts":["snippet","status"],"max":7,"page":"p"`, "videos", map[string]string{"id": "v1,v2", "part": "snippet,status", "maxResults": "7", "pageToken": "p"}},
		{"youtube_videos_list", `"chart":"mostPopular","region":"US"`, "videos", map[string]string{"chart": "mostPopular", "regionCode": "US"}},
		{"youtube_videos_list", `"my_rating":"like","parts":["all"]`, "videos", map[string]string{"myRating": "like", "part": strings.Join(allParts, ",")}},
		{"youtube_activities_list", `"channel_id":"c","max":7,"page":"p"`, "activities", map[string]string{"channelId": "c", "maxResults": "7", "pageToken": "p"}},
		{"youtube_activities_list", `"mine":true`, "activities", map[string]string{"mine": "true"}},
		{"youtube_comments_list", `"video_id":"v","max":7,"page":"p"`, "commentThreads", map[string]string{"videoId": "v", "maxResults": "7", "pageToken": "p", "textFormat": "plainText"}},
		{"youtube_comments_list", `"channel_id":"c"`, "commentThreads", map[string]string{"allThreadsRelatedToChannelId": "c"}},
		{"youtube_playlists_list", `"channel_id":"c","max":7,"page":"p"`, "playlists", map[string]string{"channelId": "c", "maxResults": "7", "pageToken": "p"}},
		{"youtube_playlists_list", `"mine":true`, "playlists", map[string]string{"mine": "true"}},
		{"youtube_playlists_items_list", `"playlist_id":"PL","max":7,"page":"p"`, "playlistItems", map[string]string{"playlistId": "PL", "maxResults": "7", "pageToken": "p"}},
		{"youtube_subscriptions_list", `"max":7,"page":"p"`, "subscriptions", map[string]string{"mine": "true", "maxResults": "7", "pageToken": "p"}},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			calls := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++

				if r.Method != "GET" || strings.TrimPrefix(r.URL.Path, "/youtube/v3") != "/"+tc.path {
					t.Error(r.Method, r.URL)
				}

				for k, v := range tc.query {
					if got := strings.Join(r.URL.Query()[k], ","); got != v {
						t.Errorf("%s got %q want %q", k, got, v)
					}
				}

				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"items":[],"nextPageToken":"next"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

			reg := registry.New()
			if err := s.Register(reg); err != nil {
				t.Fatal(err)
			}
			op, _ := reg.Get(tc.name)

			out, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p",`+tc.args+`}`))
			if err != nil || calls != 1 {
				t.Fatal(err, calls)
			}

			b, _ := json.Marshal(out)
			if !strings.Contains(string(b), `"next_page_token":"next"`) || !strings.Contains(string(b), `"complete":false`) {
				t.Fatal("lost pagination", string(b))
			}
		})
	}
}

func TestYouTubeMutationFieldMapping(t *testing.T) {
	for _, tc := range []struct{ name, args, path, method, body, id string }{
		{"youtube_playlists_create", `"title":"Title","description":"Description","privacy":"unlisted"`, "playlists", "POST", `{"snippet":{"title":"Title","description":"Description"},"status":{"privacyStatus":"unlisted"}}`, ""},
		{"youtube_playlists_add", `"playlist_id":"PL","video_id":"V","position":-1`, "playlistItems", "POST", `{"snippet":{"playlistId":"PL","resourceId":{"kind":"youtube#video","videoId":"V"}}}`, ""},
		{"youtube_playlists_add", `"playlist_id":"PL","video_id":"V","position":5`, "playlistItems", "POST", `{"snippet":{"playlistId":"PL","position":5,"resourceId":{"kind":"youtube#video","videoId":"V"}}}`, ""},
		{"youtube_subscriptions_subscribe", `"channel_id":"CH"`, "subscriptions", "POST", `{"snippet":{"resourceId":{"kind":"youtube#channel","channelId":"CH"}}}`, ""},
		{"youtube_playlists_remove", `"item_id":"ITEM"`, "playlistItems", "DELETE", "", "ITEM"},
		{"youtube_playlists_delete", `"playlist_id":"PL"`, "playlists", "DELETE", "", "PL"},
		{"youtube_subscriptions_unsubscribe", `"id":"SUB"`, "subscriptions", "DELETE", "", "SUB"},
	} {
		t.Run(tc.name+tc.args, func(t *testing.T) {
			calls := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++

				if r.Method != tc.method || strings.TrimPrefix(r.URL.Path, "/youtube/v3") != "/"+tc.path {
					t.Error(r.Method, r.URL)
				}

				if tc.body != "" {
					var got, want any
					if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
						t.Error(err)
					}

					json.Unmarshal([]byte(tc.body), &want)

					if !reflect.DeepEqual(got, want) {
						t.Errorf("body=%#v want=%#v", got, want)
					}
				}

				if tc.id != "" && r.URL.Query().Get("id") != tc.id {
					t.Error("delete target", r.URL)
				}

				w.Header().Set("Content-Type", "application/json")

				if tc.method == "DELETE" {
					w.WriteHeader(204)
				} else {
					w.Write([]byte(`{"id":"created"}`))
				}
			}))
			defer srv.Close()
			p := &provider{client: srv.Client()}
			s := Service{Accounts: p, Key: "public-key", Endpoint: srv.URL + "/"}

			reg := registry.New()
			if err := s.Register(reg); err != nil {
				t.Fatal(err)
			}

			op, _ := reg.Get(tc.name)
			if _, err := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"r",`+tc.args+`}`)); err != nil {
				t.Fatal(err)
			}

			if calls != 1 || len(p.scopes) != 1 || p.scopes[0] != yt.YoutubeForceSslScope {
				t.Fatal("mutation bypassed OAuth", calls, p.scopes)
			}
		})
	}
}

func TestYouTubeLookupRejectsMissingIDsAndPersonalReadsUseOAuth(t *testing.T) {
	for _, response := range []string{`{"items":[null]}`, `{"items":[{}]}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				t.Error("malformed lookup attempted deletion")
			}

			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(response))
		}))

		s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}
		if _, err := s.Remove(context.Background(), core.Access{}, RemoveInput{PlaylistID: "p", VideoID: "v"}); err == nil {
			t.Fatal("missing item accepted")
		}

		if _, err := s.Unsubscribe(context.Background(), core.Access{}, UnsubscribeInput{ChannelID: "c"}); err == nil {
			t.Fatal("missing subscription accepted")
		}

		srv.Close()
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != "" {
			t.Error("personal read used API key")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()
	p := &provider{client: srv.Client()}

	s := Service{Accounts: p, Key: "public-key", Endpoint: srv.URL + "/"}
	if _, err := s.Videos(context.Background(), core.Access{}, VideosInput{MyRating: "like"}); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Subscriptions(context.Background(), core.Access{}, PageInput{}); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(p.scopes, []string{yt.YoutubeReadonlyScope, yt.YoutubeReadonlyScope}) {
		t.Fatal(p.scopes)
	}

	if (UnsubscribeInput{ID: " "}).Validate() == nil {
		t.Fatal("blank ID accepted")
	}
}

func TestYouTubeFieldReviewsMatchNativeSchemas(t *testing.T) {
	root := filepath.Join("..", "..", "..")

	b, err := os.ReadFile(filepath.Join(root, "testdata/parity-evidence/operation-inventory.json"))
	if err != nil {
		t.Fatal(err)
	}

	var inv parity.Inventory
	if err = json.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}

	b, err = os.ReadFile(filepath.Join(root, "testdata/parity-evidence/youtube-parity-reviews.json"))
	if err != nil {
		t.Fatal(err)
	}

	var reviews map[string]parity.Review
	if err = json.Unmarshal(b, &reviews); err != nil {
		t.Fatal(err)
	}

	if len(reviews) != 14 {
		t.Fatal("YouTube surface incomplete", len(reviews))
	}

	if err = parity.ValidateEvidence(root, reviews); err != nil {
		t.Fatal(err)
	}

	reg := registry.New()
	if err = (&Service{}).Register(reg); err != nil {
		t.Fatal(err)
	}

	report, err := parity.Analyze(inv, reg, reviews)
	if err != nil {
		t.Fatal(err)
	}

	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" {
			t.Fatal(row.ID, row.Gaps)
		}
	}
}
