package drive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type fixtureProvider struct{ client *http.Client }

func (p fixtureProvider) Client(core.Account, ...string) (*http.Client, error) { return p.client, nil }

func fixtureStore(t *testing.T) (*transfers.Store, core.Access) {
	t.Helper()

	s, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() { s.Close() })

	return s, core.Access{Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}, ExpiresAt: time.Now().Add(time.Hour)}
}

func staged(t *testing.T, s *transfers.Store, a core.Access, op, name, typ string, b []byte) string {
	t.Helper()
	sum := sha256.Sum256(b)

	m, e := s.PrepareUpload(t.Context(), a, op, "drive", name, typ, int64(len(b)), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}

	_, e = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(b), func([32]byte) (core.Access, error) { return a, nil })
	if e != nil {
		t.Fatal(e)
	}

	return m.ID
}

func multipartParts(t *testing.T, r *http.Request) (map[string]any, []byte) {
	t.Helper()

	_, params, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil {
		t.Fatal(e)
	}
	reader := multipart.NewReader(r.Body, params["boundary"])

	p, e := reader.NextPart()
	if e != nil {
		t.Fatal(e)
	}

	var meta map[string]any
	if e = json.NewDecoder(p).Decode(&meta); e != nil {
		t.Fatal(e)
	}

	p, e = reader.NextPart()
	if e != nil {
		t.Fatal(e)
	}

	b, e := io.ReadAll(p)
	if e != nil {
		t.Fatal(e)
	}

	return meta, b
}

func TestAtomicReplacementVersionETagAndClaim(t *testing.T) {
	for _, tc := range []struct {
		name       string
		version    int64
		status     int
		wantWrites int
		claim      string
	}{{"success", 7, 200, 1, "consumed"}, {"stale", 8, 200, 0, "ready"}, {"raced", 7, 412, 1, "ready"}, {"unknown", 7, 503, 1, "claimed"}} {
		t.Run(tc.name, func(t *testing.T) {
			store, a := fixtureStore(t)
			payload := []byte{0, 255, 12, 0, 8}
			id := staged(t, store, a, "drive.upload", "original.bin", "application/octet-stream", payload)
			writes := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					io.WriteString(w, `{"id":"file","mimeType":"application/octet-stream","version":"7","etag":"exact-etag"}`)
					return
				}

				writes++

				if r.Header.Get("If-Match") != "exact-etag" {
					t.Error("missing exact ETag")
				}

				meta, b := multipartParts(t, r)
				if _, ok := meta["title"]; ok {
					t.Error("replacement renamed file")
				}

				if !bytes.Equal(b, payload) {
					t.Error("binary bytes changed")
				}

				w.WriteHeader(tc.status)

				if tc.status == 200 {
					io.WriteString(w, `{"id":"file","title":"original.bin"}`)
				} else {
					json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": tc.status, "message": "failure"}})
				}
			}))
			defer srv.Close()
			s := Service{Accounts: fixtureProvider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/", V2Endpoint: srv.URL + "/"}

			_, err := s.Upload(context.Background(), a, UploadInput{UploadID: id, ReplaceFileID: "file", IfVersion: &tc.version})
			if (err == nil) != (tc.name == "success") {
				t.Fatalf("unexpected error: %v", err)
			}

			if writes != tc.wantWrites {
				t.Fatalf("writes=%d want=%d", writes, tc.wantWrites)
			}

			m, e := store.Status(t.Context(), id, a)
			if e != nil {
				t.Fatal(e)
			}

			if m.Status != tc.claim {
				t.Fatalf("claim=%s want=%s", m.Status, tc.claim)
			}
		})
	}
}

func TestMarkdownConversionFrontmatter(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(map[bool]string{false: "strip", true: "keep"}[keep], func(t *testing.T) {
			store, a := fixtureStore(t)
			payload := []byte("---\ntitle: private\n---\n# Body\n")
			id := staged(t, store, a, "drive.upload", "note.md", "text/markdown", payload)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				meta, b := multipartParts(t, r)
				if meta["name"] != "note" || meta["mimeType"] != "application/vnd.google-apps.document" {
					t.Errorf("metadata: %+v", meta)
				}

				if bytes.Contains(b, []byte("private")) != keep {
					t.Errorf("frontmatter keep=%v bytes=%q", keep, b)
				}

				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"doc"}`)
			}))
			defer srv.Close()
			s := Service{Accounts: fixtureProvider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

			_, e := s.Upload(context.Background(), a, UploadInput{UploadID: id, Convert: true, KeepFrontmatter: keep})
			if e != nil {
				t.Fatal(e)
			}
		})
	}
}

func TestTabResolutionAndHTTPTransfer(t *testing.T) {
	store, a := fixtureStore(t)
	var exports atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/documents/doc" {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"title":"Document","tabs":[{"tabProperties":{"tabId":"parent","title":"same"},"childTabs":[{"tabProperties":{"tabId":"child","title":"same"}}]}]}`)

			return
		}

		exports.Add(1)

		if r.URL.Query().Get("tab") != "child" || r.URL.Query().Get("format") != "markdown" {
			t.Error("wrong export selection")
		}

		io.WriteString(w, "# child\n")
	}))
	defer srv.Close()

	s := Service{Accounts: fixtureProvider{srv.Client()}, Transfers: store, DocsEndpoint: srv.URL + "/", TabExportBaseURL: srv.URL}
	if _, e := s.Download(context.Background(), a, DownloadInput{GetInput: GetInput{FileID: "doc"}, Tab: "same"}); e == nil {
		t.Fatal("ambiguous tab accepted")
	}

	if exports.Load() != 0 {
		t.Fatal("ambiguous selection exported")
	}

	m, e := s.Download(context.Background(), a, DownloadInput{GetInput: GetInput{FileID: "doc"}, Tab: "child", Format: "md"})
	if e != nil {
		t.Fatal(e)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, e = store.Status(t.Context(), m.ID, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "ready" {
			if m.Size != 8 {
				t.Fatalf("size %d", m.Size)
			}

			return
		}

		if m.Status == "failed" {
			t.Fatal("export failed")
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatal("export timed out")
}

func TestManifestRejectsInvalidPathsAndHandles(t *testing.T) {
	for _, entries := range [][]ManifestEntry{
		{{RelativePath: "../escape", Kind: "file", UploadID: "1"}}, {{RelativePath: "/absolute", Kind: "directory"}}, {{RelativePath: "symlink", Kind: "symlink"}}, {{RelativePath: "a/b", Kind: "file", UploadID: "1"}}, {{RelativePath: "a", Kind: "file", UploadID: "1"}, {RelativePath: "b", Kind: "file", UploadID: "1"}}, {{RelativePath: "a", Kind: "directory"}, {RelativePath: "a", Kind: "directory"}},
	} {
		if e := (SyncInput{Parent: "root", Entries: entries}).Validate(); e == nil {
			t.Errorf("accepted %+v", entries)
		}
	}
}

func TestSyncPreviewAndPartialApply(t *testing.T) {
	store, a := fixtureStore(t)
	id := staged(t, store, a, "drive.sync.push", "file.bin", "application/octet-stream", []byte{0, 255, 1})
	var writes atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if r.URL.Path == "/files/root" {
				io.WriteString(w, `{"id":"root","mimeType":"application/vnd.google-apps.folder"}`)
			} else {
				io.WriteString(w, `{"files":[]}`)
			}

			return
		}

		n := writes.Add(1)
		if n == 1 {
			var m map[string]any
			json.NewDecoder(r.Body).Decode(&m)

			if m["name"] != "nested" {
				t.Errorf("folder metadata: %+v", m)
			}

			io.WriteString(w, `{"id":"folder"}`)

			return
		}

		meta, b := multipartParts(t, r)
		if meta["parents"].([]any)[0] != "folder" || !bytes.Equal(b, []byte{0, 255, 1}) {
			t.Error("nested file parent or content wrong")
		}

		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"code":503,"message":"unknown"}}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	in := SyncInput{Parent: "root", Entries: []ManifestEntry{{RelativePath: "nested/file.bin", Kind: "file", UploadID: id}, {RelativePath: "nested", Kind: "directory"}}}

	out, e := s.Sync(context.Background(), a, in)
	if e != nil {
		t.Fatal(e)
	}

	if !out.Complete || out.Applied || writes.Load() != 0 || out.Actions[0].Action != "create_directory" {
		t.Fatalf("bad preview %+v", out)
	}

	m, _ := store.Status(t.Context(), id, a)
	if m.Status != "ready" {
		t.Fatalf("preview claimed upload: %s", m.Status)
	}
	in.Apply = true
	in.RequestID = "a65b60dd-7b21-4b6a-8727-a1b74925bb0b"

	out, e = s.Sync(context.Background(), a, in)
	if e != nil {
		t.Fatal(e)
	}

	if out.Complete || !out.Applied || writes.Load() != 2 || out.Actions[0].State != "completed" || out.Actions[1].State != "outcome_unknown" {
		t.Fatalf("bad partial result %+v writes %d", out, writes.Load())
	}

	m, _ = store.Status(t.Context(), id, a)
	if m.Status != "claimed" {
		t.Fatalf("ambiguous upload released: %s", m.Status)
	}
}

func TestSharedDrivesPaginationAndShortcutName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.URL.Path == "/drives":
			if r.URL.Query().Get("q") != "name contains 'Team'" {
				t.Error("shared drive query missing")
			}

			if r.URL.Query().Get("pageToken") == "next" {
				io.WriteString(w, `{"drives":[{"id":"second"}]}`)
			} else {
				io.WriteString(w, `{"drives":[{"id":"first"}],"nextPageToken":"next"}`)
			}
		case r.Method == "GET":
			io.WriteString(w, `{"name":"Target name"}`)
		default:
			var m map[string]any
			json.NewDecoder(r.Body).Decode(&m)

			if m["name"] != "Target name" {
				t.Errorf("name not inferred: %+v", m)
			}

			io.WriteString(w, `{"id":"shortcut"}`)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}

	page, e := s.Drives(context.Background(), core.Access{}, ListInput{AllPages: true, Query: "name contains 'Team'"})
	if e != nil || !page.Complete || len(page.Items) != 2 {
		t.Fatalf("pagination: %+v %v", page, e)
	}

	if _, e = s.Shortcut(context.Background(), core.Access{}, ShortcutInput{TargetID: "target"}); e != nil {
		t.Fatal(e)
	}
}

func TestPermissionPaginationRejectsRepeatedToken(t *testing.T) {
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"permissions":[{"id":"p","type":"anyone"}],"nextPageToken":"repeated"}`)
	}))
	defer srv.Close()

	s := Service{Accounts: fixtureProvider{srv.Client()}, Endpoint: srv.URL + "/"}
	if _, e := s.permissionsAll(context.Background(), core.Access{}, "file"); e == nil {
		t.Fatal("permission scan silently accepted incomplete repeated page")
	}

	if calls != 2 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestDriveRegistrationExcludesOperatorDaemon(t *testing.T) {
	r := registry.New()
	if err := (&Service{}).Register(r); err != nil {
		t.Fatal(err)
	}

	if len(r.List()) != 46 {
		t.Fatalf("registered %d operations, expected 46", len(r.List()))
	}

	if _, ok := r.Operation("drive.changes.serve"); ok {
		t.Fatal("operator daemon exposed as MCP")
	}

	for _, id := range []string{"drive.download", "drive.upload", "drive.sync.push", "drive.activity.query", "drive.audit.sharing", "drive.bulk.remove-public"} {
		if _, ok := r.Operation(id); !ok {
			t.Errorf("missing workflow operation %s", id)
		}
	}
}

func readyBytes(t *testing.T, store *transfers.Store, a core.Access, id string) []byte {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, e := store.Status(t.Context(), id, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "ready" {
			f, _, e := store.OpenDownload(t.Context(), id, a)
			if e != nil {
				t.Fatal(e)
			}
			defer f.Close()

			b, e := io.ReadAll(f)
			if e != nil {
				t.Fatal(e)
			}

			return b
		}

		if m.Status == "failed" {
			t.Fatal("download failed")
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatal("download timed out")

	return nil
}

func TestDownloadBinaryAndInferredWorkspaceFormats(t *testing.T) {
	for _, tc := range []struct{ typ, export string }{{"application/octet-stream", ""}, {"application/vnd.google-apps.document", "application/pdf"}, {"application/vnd.google-apps.spreadsheet", "text/csv"}, {"application/vnd.google-apps.presentation", "application/pdf"}, {"application/vnd.google-apps.drawing", "image/png"}} {
		t.Run(tc.typ, func(t *testing.T) {
			store, a := fixtureStore(t)
			payload := []byte{0, 255, 1, 13, 10}
			var downloads atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("alt") == "media" || strings.HasSuffix(r.URL.Path, "/export") {
					downloads.Add(1)

					if tc.export != "" && r.URL.Query().Get("mimeType") != tc.export {
						t.Errorf("wrong inferred format %s", r.URL.RawQuery)
					}

					w.Write(payload)

					return
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"id": "file", "name": "File", "mimeType": tc.typ})
			}))
			defer srv.Close()
			s := Service{Accounts: fixtureProvider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

			m, e := s.Download(context.Background(), a, DownloadInput{GetInput: GetInput{FileID: "file"}})
			if e != nil {
				t.Fatal(e)
			}

			if !bytes.Equal(readyBytes(t, store, a, m.ID), payload) || downloads.Load() != 1 {
				t.Fatal("download corrupted or repeated")
			}
			other := a

			other.Account.Subject = "other"
			if f, _, openDownloadErr := store.OpenDownload(t.Context(), m.ID, other); openDownloadErr == nil {
				f.Close()
				t.Fatal("cross-account bytes exposed")
			}

			if tc.typ == "application/vnd.google-apps.document" {
				if _, e = s.Download(context.Background(), a, DownloadInput{GetInput: GetInput{FileID: "file"}, Format: "csv"}); e == nil {
					t.Fatal("invalid document format accepted")
				}
			}
		})
	}
}

func TestUploadCreateOverridesAndUnconditionalReplacement(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "replace"}[replace], func(t *testing.T) {
			store, a := fixtureStore(t)
			payload := []byte("content")
			id := staged(t, store, a, "drive.upload", "source.txt", "text/plain", payload)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					io.WriteString(w, `{"id":"file","mimeType":"text/plain"}`)
					return
				}

				meta, b := multipartParts(t, r)
				if !bytes.Equal(b, payload) || meta["name"] != "renamed.txt" || r.URL.Query().Get("keepRevisionForever") != "true" {
					t.Errorf("upload options lost %+v %s", meta, r.URL.RawQuery)
				}

				if !replace && meta["parents"].([]any)[0] != "folder" {
					t.Error("create parent lost")
				}

				io.WriteString(w, `{"id":"file"}`)
			}))
			defer srv.Close()
			s := Service{Accounts: fixtureProvider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

			in := UploadInput{UploadID: id, Name: "renamed.txt", MIMEType: "application/octet-stream", KeepRevisionForever: true}
			if replace {
				in.ReplaceFileID = "file"
			} else {
				in.Parent = "folder"
			}

			if _, e := s.Upload(context.Background(), a, in); e != nil {
				t.Fatal(e)
			}

			m, _ := store.Status(t.Context(), id, a)
			if m.Status != "consumed" {
				t.Fatal("upload was not consumed")
			}
		})
	}
}

func TestSyncSkipsIdenticalAndUpdatesChangedBytes(t *testing.T) {
	store, a := fixtureStore(t)
	same := staged(t, store, a, "drive.sync.push", "same", "text/plain", []byte("same"))
	changed := staged(t, store, a, "drive.sync.push", "changed", "text/plain", []byte("new"))
	writes := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if r.URL.Path == "/files/root" {
				io.WriteString(w, `{"id":"root","mimeType":"application/vnd.google-apps.folder"}`)
			} else {
				io.WriteString(w, `{"files":[{"id":"s","name":"same","mimeType":"text/plain","md5Checksum":"51037a4a37730f52c8732586d3aaa316"},{"id":"c","name":"changed","mimeType":"text/plain","md5Checksum":"old"},{"id":"untouched","name":"remote-only","mimeType":"text/plain"}]}`)
			}

			return
		}

		writes++

		if r.Method != "PATCH" || !strings.HasSuffix(r.URL.Path, "/files/c") {
			t.Errorf("unexpected sync mutation %s %s", r.Method, r.URL.Path)
		}

		_, b := multipartParts(t, r)
		if string(b) != "new" {
			t.Error("wrong replacement content")
		}

		io.WriteString(w, `{"id":"c"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: fixtureProvider{srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

	out, e := s.Sync(context.Background(), a, SyncInput{Parent: "root", Apply: true, RequestID: "a65b60dd-7b21-4b6a-8727-a1b74925bb0b", Entries: []ManifestEntry{{RelativePath: "same", Kind: "file", UploadID: same}, {RelativePath: "changed", Kind: "file", UploadID: changed}}})
	if e != nil || !out.Complete || writes != 1 {
		t.Fatalf("sync result %+v %v writes %d", out, e, writes)
	}

	m, _ := store.Status(t.Context(), same, a)
	if m.Status != "ready" {
		t.Fatal("skipped input consumed")
	}

	m, _ = store.Status(t.Context(), changed, a)
	if m.Status != "consumed" {
		t.Fatal("updated input not consumed")
	}
}
