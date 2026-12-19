package slides

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	api "google.golang.org/api/slides/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type provider struct{ client *http.Client }

func (p provider) Client(core.Account, ...string) (*http.Client, error) { return p.client, nil }

const presentationFixture = `{"presentationId":"deck","title":"Example","revisionId":"r1","slides":[{"objectId":"slide1","pageElements":[{"objectId":"shape1","shape":{"text":{"textElements":[{"textRun":{"content":"Hello\n"}}]}}},{"objectId":"image1","image":{"sourceUrl":"https://example/image.png","contentUrl":"ephemeral"}},{"objectId":"table1","table":{"tableRows":[{"tableCells":[{"text":{"textElements":[{"textRun":{"content":"Cell"}}]}}]}]}}],"slideProperties":{"isSkipped":true,"notesPage":{"notesProperties":{"speakerNotesObjectId":"notes1"},"pageElements":[{"objectId":"notes1","shape":{"text":{"textElements":[{"textRun":{"content":"Speaker notes"}}]}}}]}}}]}`

func TestReadAndRevisionGuardedNotes(t *testing.T) {
	var batch api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(presentationFixture))
			return
		}

		if e := json.NewDecoder(r.Body).Decode(&batch); e != nil {
			t.Error(e)
		}

		w.Write([]byte(`{"presentationId":"deck"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}
	read, _ := reg.Get("slides_read_slide")

	value, e := read.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","presentation_id":"deck","slide_id":"slide1"}`))
	if e != nil {
		t.Fatal(e)
	}

	out := value.(ReadResult)
	if !out.Skipped || out.Notes != "Speaker notes" || len(out.Images) != 1 || len(out.Tables) != 1 || out.Tables[0].Rows[0][0] != "Cell" {
		t.Fatalf("incomplete slide: %+v", out)
	}

	notes, _ := reg.Get("slides_update_notes")
	if _, e := notes.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"id","presentation_id":"deck","slide_id":"slide1","notes":"new notes"}`)); e != nil {
		t.Fatal(e)
	}

	if batch.WriteControl == nil || batch.WriteControl.RequiredRevisionId != "r1" || len(batch.Requests) != 2 || batch.Requests[0].DeleteText.ObjectId != "notes1" || batch.Requests[1].InsertText.Text != "new notes" {
		t.Fatal("unsafe notes replacement", batch)
	}

	unskip, _ := reg.Get("slides_unskip_slide")
	if _, e := unskip.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"id","presentation_id":"deck","slide_id":"slide1"}`)); e != nil {
		t.Fatal(e)
	}

	if batch.Requests[0].UpdateSlideProperties.SlideProperties.IsSkipped || batch.Requests[0].UpdateSlideProperties.Fields != "isSkipped" {
		t.Fatal("unskip did not clear state")
	}
}

func TestThumbnailNeverReturnsProviderURL(t *testing.T) {
	bytesExpected := []byte{0, 255, 128, 1}
	var base string
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		if strings.HasSuffix(r.URL.Path, "/thumbnail") {
			json.NewEncoder(w).Encode(map[string]any{"contentUrl": base + "/image", "width": 800, "height": 600})
			return
		}

		if r.URL.Path == "/image" {
			w.Write(bytesExpected)
			return
		}

		http.NotFound(w, r)
	}))
	defer srv.Close()
	base = srv.URL

	store, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", Transfers: store}
	a := core.Access{Account: core.Account{Subject: "123"}, Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}

	m, e := s.Thumbnail(context.Background(), a, ThumbnailInput{PageInput: PageInput{GetInput: GetInput{PresentationID: "deck"}, SlideID: "slide1"}, Size: "LARGE"})
	if e != nil {
		t.Fatal(e)
	}

	if strings.Contains(m.URL, base) {
		t.Fatal("provider URL leaked")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, e = store.Status(t.Context(), m.ID, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "failed" {
			t.Fatal(m.Error)
		}

		if m.Status == "ready" {
			f, _, e := store.OpenDownload(t.Context(), m.ID, a)
			if e != nil {
				t.Fatal(e)
			}
			got, e := io.ReadAll(f)
			f.Close()

			if e != nil || !bytes.Equal(got, bytesExpected) || calls != 2 {
				t.Fatal(got, e, calls)
			}

			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatal("thumbnail did not complete")
}

func TestBatchAndTextValidation(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}

	batch, _ := r.Get("slides_batch_update")
	if batch.Effect != "destructive" {
		t.Fatal("unrestricted batch lacks destructive classification")
	}

	if e := batch.Validate(json.RawMessage(`{"account":"p","request_id":"id","presentation_id":"deck","requests":[{"deleteObject":{"objectId":"x"},"createSlide":{}}]}`)); e == nil {
		t.Fatal("multi-operation request accepted")
	}

	text, _ := r.Get("slides_insert_text")
	if e := text.Validate(json.RawMessage(`{"account":"p","request_id":"id","presentation_id":"deck","object_id":"table","text":"hi","row":0}`)); e == nil {
		t.Fatal("partial table cell accepted")
	}
}

func TestRegistersCapturedSourcePaths(t *testing.T) {
	data, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	var inventory struct {
		Operations []struct {
			ID string `json:"operation_id"`
		} `json:"operations"`
	}
	if e = json.Unmarshal(data, &inventory); e != nil {
		t.Fatal(e)
	}

	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}
	mapped := map[string]bool{}

	for _, d := range r.List() {
		for _, path := range d.Sources {
			mapped[path] = true
		}
	}

	for _, op := range inventory.Operations {
		if strings.HasPrefix(op.ID, "slides.") && !mapped[op.ID] {
			t.Errorf("missing source path %s", op.ID)
		}
	}
}

func TestMarkdownRendererUsesNativeRequests(t *testing.T) {
	var batches []api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "POST" && !strings.HasSuffix(r.URL.Path, ":batchUpdate") {
			w.Write([]byte(`{"presentationId":"new","pageSize":{"width":{"magnitude":720,"unit":"PT"},"height":{"magnitude":405,"unit":"PT"}}}`))
			return
		}

		var b api.BatchUpdatePresentationRequest
		if e := json.NewDecoder(r.Body).Decode(&b); e != nil {
			t.Error(e)
		}
		batches = append(batches, b)

		w.Write([]byte(`{"presentationId":"new"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	p, e := s.FromMarkdown(context.Background(), core.Access{}, MarkdownInput{Title: "Native deck", Content: "# Slide one\n\nHello\n\n---\n\n# Slide two\n\n- Item", NoNotes: true})
	if e != nil {
		t.Fatal(e)
	}

	if p.PresentationId != "new" || len(batches) != 1 {
		t.Fatal(p, len(batches))
	}
	created, text := 0, 0

	for _, r := range batches[0].Requests {
		if r.CreateSlide != nil {
			created++
		}

		if r.InsertText != nil {
			text++
		}
	}

	if created != 2 || text < 2 {
		t.Fatal("missing native slide/text requests", created, text)
	}

	if e := (MarkdownInput{Title: "test", Content: "# Diagram\n\n```mermaid\ngraph TD\n A-->B\n```"}).Validate(); e == nil {
		t.Fatal("unprepared diagram would be silently omitted")
	}
}

func TestOwnedImageClaimFetchAndRevoke(t *testing.T) {
	store, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	a := core.Access{Account: core.Account{Subject: "123"}, Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}
	data := []byte{0x89, 'P', 'N', 'G', 13, 10, 26, 10, 0, 255, 128}
	sum := sha256.Sum256(data)

	m, e := store.PrepareUpload(t.Context(), a, "slides.insert-image", "slides", "image.png", "image/png", int64(len(data)), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}

	if _, e = store.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); e != nil {
		t.Fatal(e)
	}
	var token string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body api.BatchUpdatePresentationRequest
		if decodeErr := json.NewDecoder(r.Body).Decode(&body); decodeErr != nil {
			t.Error(decodeErr)
		}
		uri := body.Requests[0].CreateImage.Url
		token = strings.TrimPrefix(uri, "https://googs.example/mcp/transfers/provider/")

		f, _, openErr := store.OpenProvider(r.Context(), token)
		if openErr != nil {
			t.Error(openErr)
			w.WriteHeader(500)

			return
		}
		got, readErr := io.ReadAll(f)
		f.Close()

		if readErr != nil || !bytes.Equal(got, data) {
			t.Error("provider read changed image bytes", readErr)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"presentationId":"deck"}`))
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", Transfers: store}
	if _, e = s.InsertImage(context.Background(), a, ImageInput{PresentationID: "deck", SlideID: "slide", UploadID: m.ID}); e != nil {
		t.Fatal(e)
	}

	if _, _, e = store.OpenProvider(t.Context(), token); e == nil {
		t.Fatal("provider URL survived successful insertion")
	}

	if _, _, e = store.OpenUpload(t.Context(), m.ID, a, "slides.insert-image"); e == nil {
		t.Fatal("consumed image could be reused")
	}
}

func TestNotesOnEmptySpeakerShapeDoesNotDelete(t *testing.T) {
	var batch api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(strings.Replace(presentationFixture, "Speaker notes", "", 1)))
			return
		}

		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
		}

		w.Write([]byte(`{"presentationId":"deck"}`))
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	if _, err := s.Notes(context.Background(), core.Access{}, NotesInput{DeleteInput: DeleteInput{PresentationID: "deck", SlideID: "slide1"}, Notes: stringPointer("first notes")}); err != nil {
		t.Fatal(err)
	}

	if len(batch.Requests) != 1 || batch.Requests[0].InsertText == nil {
		t.Fatalf("empty notes must only insert: %+v", batch.Requests)
	}
}

func stringPointer(s string) *string { return &s }
