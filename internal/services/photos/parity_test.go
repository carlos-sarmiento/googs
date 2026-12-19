package photos

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestPhotosSessionAndLibraryFieldMapping(t *testing.T) {
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == "/sessions" && r.Method == "POST":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)

			config, _ := body["pickingConfig"].(map[string]any)
			if config["maxItemCount"] != "7" {
				t.Errorf("max items lost: %#v", body)
			}

			w.Write([]byte(`{"id":"s","pickerUri":"https://photos.google.com/picker/s"}`))
		case r.URL.Path == "/sessions/s" && r.Method == "DELETE":
			w.Write([]byte(`{}`))
		case r.URL.Path == "/sessions/s":
			w.Write([]byte(`{"id":"s","mediaItemsSet":true}`))
		case r.URL.Path == "/mediaItems/photo":
			w.Write([]byte(`{"id":"photo","baseUrl":"secret","filename":"photo.jpg"}`))
		case r.URL.Path == "/mediaItems":
			if r.URL.Query().Get("pageSize") != "25" || r.URL.Query().Get("pageToken") != "previous" {
				t.Error("library pagination lost", r.URL.RawQuery)
			}

			w.Write([]byte(`{"mediaItems":[{"id":"photo","baseUrl":"secret"}],"nextPageToken":"next"}`))
		case r.URL.Path == "/albums" && r.Method == "POST":
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)

			album, _ := body["album"].(map[string]any)
			if album["title"] != "Album title" {
				t.Error("title lost", body)
			}

			w.Write([]byte(`{"id":"album","coverPhotoBaseUrl":"secret"}`))
		case r.URL.Path == "/albums":
			if r.URL.Query().Get("pageSize") != "25" || r.URL.Query().Get("pageToken") != "previous" {
				t.Error("album pagination lost", r.URL.RawQuery)
			}

			w.Write([]byte(`{"albums":[{"id":"album","coverPhotoBaseUrl":"secret"}],"nextPageToken":"next"}`))
		default:
			t.Errorf("unexpected provider request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	svc := Service{Accounts: provider{srv.Client()}, PickerOptions: []googleapi.PhotosPickerClientOption{googleapi.WithPhotosPickerBaseURL(srv.URL)}, LibraryOptions: []googleapi.PhotosClientOption{googleapi.WithPhotosBaseURL(srv.URL)}}

	r := registry.New()
	if err := svc.Register(r); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, args, effect string }{
		{"photos_picker_create", `"max_items":7,"request_id":"r"`, "write"},
		{"photos_picker_get", `"session_id":"s"`, "read"},
		{"photos_picker_wait", `"session_id":"s","timeout_ms":1000`, "read"},
		{"photos_picker_delete", `"session_id":"s","request_id":"r"`, "destructive"},
		{"photos_get", `"media_item_id":"photo"`, "read"},
		{"photos_list", `"page":"previous"`, "read"},
		{"photos_albums_list", `"page":"previous"`, "read"},
		{"photos_albums_create", `"title":"Album title","request_id":"r"`, "write"},
	} {
		d, ok := r.Get(tc.name)
		if !ok {
			t.Fatal(tc.name)
		}

		if d.Effect != tc.effect || d.MutatesProvider != (tc.effect != "read") {
			t.Fatal("incorrect policy", tc.name)
		}

		result, err := d.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p",`+tc.args+`}`))
		if err != nil {
			t.Fatal(tc.name, err)
		}

		encoded, _ := json.Marshal(result)
		if strings.Contains(string(encoded), "secret") {
			t.Fatal("provider byte capability leaked", tc.name)
		}
	}

	if calls != 8 {
		t.Fatal("missing provider requests", calls)
	}
}

func TestPhotosOperationPolicyAndScopes(t *testing.T) {
	p := &scopeProvider{}
	svc := Service{Accounts: p}

	r := registry.New()
	if err := svc.Register(r); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{"photos.picker.create": "write", "photos.picker.delete": "destructive", "photos.albums.create": "write", "photos.upload": "write"}

	if len(r.List()) != 13 {
		t.Fatal("source surface changed")
	}

	for _, d := range r.List() {
		effect := expected[d.ID]
		if effect == "" {
			effect = "read"
		}

		if d.Effect != effect || d.MutatesProvider != (effect != "read") {
			t.Fatal("incorrect policy", d.ID)
		}

		if err := d.Preflight(context.Background(), core.Access{Account: core.Account{Subject: "subject"}}); err != nil {
			t.Fatal(err)
		}

		scope := ReadScope
		if strings.HasPrefix(d.ID, "photos.picker.") {
			scope = PickerScope
		} else if effect != "read" {
			scope = WriteScope
		}

		if p.subject != "subject" || p.scope != scope {
			t.Fatal("incorrect account/scope", d.ID, p.subject, p.scope)
		}
	}
}

type scopeProvider struct{ subject, scope string }

func (p *scopeProvider) Client(a core.Account, scopes ...string) (*http.Client, error) {
	p.subject = a.Subject
	p.scope = strings.Join(scopes, ",")

	return http.DefaultClient, nil
}
