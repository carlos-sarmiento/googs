package photos

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestUploadBinaryAndProviderOutcomeBinding(t *testing.T) {
	for _, mode := range []string{"success", "rejected", "wrong-token", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			store, err := transfers.Open(t.TempDir(), "https://files.invalid", transfers.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			a := core.Access{Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, Account: core.Account{Subject: "subject"}, ExpiresAt: time.Now().Add(time.Hour)}
			data := []byte{255, 216, 0, 128, 254}
			sum := sha256.Sum256(data)

			m, err := store.PrepareUpload(t.Context(), a, "photos.upload", "photos", "photo.jpg", "image/jpeg", int64(len(data)), hex.EncodeToString(sum[:]))
			if err != nil {
				t.Fatal(err)
			}

			if _, err = store.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); err != nil {
				t.Fatal(err)
			}
			calls := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++

				switch r.URL.Path {
				case "/uploads":
					got, _ := io.ReadAll(r.Body)
					if !bytes.Equal(got, data) || r.Header.Get("X-Goog-Upload-Content-Type") != "image/jpeg" || r.Header.Get("X-Goog-Upload-File-Name") != "photo.jpg" {
						t.Error("binary upload changed")
					}

					w.Write([]byte("token"))
				case "/mediaItems:batchCreate":
					var body struct {
						AlbumID string `json:"albumId"`
						Items   []struct {
							Description string `json:"description"`
							Simple      struct {
								Token string `json:"uploadToken"`
								Name  string `json:"fileName"`
							} `json:"simpleMediaItem"`
						} `json:"newMediaItems"`
					}
					if newDecoderErr := json.NewDecoder(r.Body).Decode(&body); newDecoderErr != nil {
						t.Error(newDecoderErr)
					}

					if body.AlbumID != "album" || len(body.Items) != 1 || body.Items[0].Description != "description" || body.Items[0].Simple.Token != "token" || body.Items[0].Simple.Name != "photo.jpg" {
						t.Errorf("incorrect create payload: %+v", body)
					}

					w.Header().Set("Content-Type", "application/json")

					switch mode {
					case "ambiguous":
						http.Error(w, "unavailable", http.StatusServiceUnavailable)
					case "wrong-token":
						w.Write([]byte(`{"newMediaItemResults":[{"uploadToken":"other","mediaItem":{"id":"photo"}}]}`))
					case "rejected":
						w.Write([]byte(`{"newMediaItemResults":[{"uploadToken":"token","status":{"code":3}}]}`))
					default:
						w.Write([]byte(`{"newMediaItemResults":[{"uploadToken":"token","mediaItem":{"id":"photo","baseUrl":"secret-url"}}]}`))
					}
				default:
					t.Error("unexpected request")
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			svc := Service{Accounts: provider{srv.Client()}, Transfers: store, LibraryOptions: []googleapi.PhotosClientOption{googleapi.WithPhotosBaseURL(srv.URL)}}
			result, err := svc.Upload(context.Background(), a, UploadInput{UploadIDs: []string{m.ID}, AlbumID: "album", Description: "description"})

			if calls != 2 {
				t.Fatalf("unexpected mutation retries: %d", calls)
			}

			if (err != nil) != (mode == "wrong-token" || mode == "ambiguous") {
				t.Fatalf("unexpected result: %+v %v", result, err)
			}

			current, e := store.Status(t.Context(), m.ID, a)
			if e != nil {
				t.Fatal(e)
			}

			want := "claimed"
			if mode == "success" {
				want = "consumed"

				if len(result.Items) != 1 || result.Items[0].MediaItem.BaseURL != "" {
					t.Fatal("unsafe result")
				}
			}

			if mode == "rejected" {
				want = "ready"

				if len(result.Items) != 1 || result.Items[0].Error == "" {
					t.Fatal("missing explicit item rejection")
				}
			}

			if current.Status != want {
				t.Fatalf("status=%s want=%s", current.Status, want)
			}
		})
	}
}
