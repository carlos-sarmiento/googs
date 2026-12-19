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
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestLibraryDownloadRefreshesExpiredURLAndStagesOriginalBytes(t *testing.T) {
	for _, video := range []bool{false, true} {
		t.Run(map[bool]string{false: "image", true: "video"}[video], func(t *testing.T) {
			data := []byte{255, 0, 128, 27, 254}
			var reads, downloads atomic.Int64
			var base string

			suffix := "=d"
			if video {
				suffix = "=dv"
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/mediaItems/item":
					n := reads.Add(1)

					path := "/old"
					if n >= 3 {
						path = "/fresh"
					}

					w.Header().Set("Content-Type", "application/json")
					json.NewEncoder(w).Encode(map[string]any{"id": "item", "filename": "original", "baseUrl": base + path})
				case "/old" + suffix:
					downloads.Add(1)
					http.Error(w, "expired", http.StatusUnauthorized)
				case "/fresh" + suffix:
					downloads.Add(1)
					w.Write(data)
				default:
					t.Error("incorrect URL", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			base = srv.URL

			store, err := transfers.Open(t.TempDir(), "https://files.invalid", transfers.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "subject"}, ExpiresAt: time.Now().Add(time.Hour)}
			svc := Service{Accounts: provider{srv.Client()}, Transfers: store, LibraryOptions: []googleapi.PhotosClientOption{googleapi.WithPhotosBaseURL(base)}}

			m, err := svc.LibraryDownload(context.Background(), a, LibraryDownloadInput{GetInput: GetInput{MediaItemID: "item"}, Video: video})
			if err != nil {
				t.Fatal(err)
			}

			deadline := time.Now().Add(3 * time.Second)
			for m.Status != "ready" && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)

				m, err = store.Status(t.Context(), m.ID, a)
				if err != nil || m.Status == "failed" {
					t.Fatal(m, err)
				}
			}

			sum := sha256.Sum256(data)
			if m.Status != "ready" || m.SHA256 != hex.EncodeToString(sum[:]) || m.Size != int64(len(data)) {
				t.Fatalf("bad transfer: %+v", m)
			}

			f, _, err := store.OpenDownload(t.Context(), m.ID, a)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(f)
			f.Close()

			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("corrupt staged bytes", err)
			}

			if reads.Load() != 3 || downloads.Load() != 2 {
				t.Fatal("incorrect refresh attempts", reads.Load(), downloads.Load())
			}
		})
	}
}
