package slides

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "google.golang.org/api/slides/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func stagedStore(t *testing.T) (*transfers.Store, core.Access) {
	t.Helper()

	s, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() { s.Close() })

	return s, core.Access{Account: core.Account{Subject: "123"}, Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}
}

func stageText(t *testing.T, s *transfers.Store, a core.Access, op, content string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(content))

	m, e := s.PrepareUpload(t.Context(), a, op, "slides", "content.md", "text/markdown", int64(len(content)), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}

	if _, e = s.Receive(context.Background(), m.ID, nil, strings.NewReader(content), func([32]byte) (core.Access, error) { return a, nil }); e != nil {
		t.Fatal(e)
	}

	return m.ID
}

func TestCreateParentAndTemplateWorkflows(t *testing.T) {
	for _, template := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "template"}[template], func(t *testing.T) {
			var paths []string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.Method+" "+r.URL.Path)

				w.Header().Set("Content-Type", "application/json")

				switch {
				case r.Method == "GET" && r.URL.Path == "/files/template":
					io.WriteString(w, `{"mimeType":"application/vnd.google-apps.presentation"}`)
				case strings.HasSuffix(r.URL.Path, "/copy"):
					var b map[string]any
					json.NewDecoder(r.Body).Decode(&b)

					if b["name"] != "Title" || b["parents"].([]any)[0] != "folder" {
						t.Error("copy lost title or parent")
					}

					io.WriteString(w, `{"id":"new"}`)
				case r.Method == "PATCH":
					if r.URL.Query().Get("addParents") != "folder" {
						t.Error("parent missing")
					}

					io.WriteString(w, `{"id":"new"}`)
				default:
					io.WriteString(w, `{"presentationId":"new","title":"Title"}`)
				}
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

			in := CreateInput{Title: "Title", Parent: "folder"}
			if template {
				in.Template = "template"
			}

			p, e := s.Create(context.Background(), core.Access{}, in)
			if e != nil || p.PresentationId != "new" {
				t.Fatal(p, e)
			}

			expected := 2
			if template {
				expected = 3
			}

			if len(paths) != expected {
				t.Fatal(paths)
			}
		})
	}
}

func TestStagedMarkdownNativeSlidesAndNotes(t *testing.T) {
	store, a := stagedStore(t)
	id := stageText(t, store, a, "slides.create-from-markdown", "# Title\n\nBody\n\n## Notes\n\nSpeaker notes")
	var batches []api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			io.WriteString(w, `{"presentationId":"deck","slides":[{"objectId":"slide_1","slideProperties":{"notesPage":{"notesProperties":{"speakerNotesObjectId":"notes"}}}}]}`)
			return
		}

		if !strings.HasSuffix(r.URL.Path, ":batchUpdate") {
			io.WriteString(w, `{"presentationId":"deck"}`)
			return
		}
		var b api.BatchUpdatePresentationRequest
		json.NewDecoder(r.Body).Decode(&b)
		batches = append(batches, b)

		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", Transfers: store}
	if _, e := s.FromMarkdown(context.Background(), a, MarkdownInput{Title: "Deck", ContentUploadID: id}); e != nil {
		t.Fatal(e)
	}

	if len(batches) != 2 || batches[0].Requests[0].CreateSlide == nil || batches[1].Requests[0].InsertText.ObjectId != "notes" || !strings.Contains(batches[1].Requests[0].InsertText.Text, "Speaker notes") {
		t.Fatalf("missing native slide or notes %+v", batches)
	}

	m, _ := store.Status(t.Context(), id, a)
	if m.Status != "consumed" {
		t.Fatal("Markdown upload not consumed")
	}

	bad := stageText(t, store, a, "slides.create-from-markdown", "# Diagram\n\n```mermaid\ngraph TD\n A-->B\n```")
	if _, e := s.FromMarkdown(context.Background(), a, MarkdownInput{Title: "Bad", ContentUploadID: bad}); e == nil {
		t.Fatal("missing diagram image silently accepted")
	}

	m, _ = store.Status(t.Context(), bad, a)
	if m.Status != "ready" {
		t.Fatal("pre-mutation Markdown failure retained claim")
	}
}

func TestStagedNotesAndExplicitClear(t *testing.T) {
	store, a := stagedStore(t)
	id := stageText(t, store, a, "slides.update-notes", "File notes")
	var b api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			io.WriteString(w, presentationFixture)
			return
		}
		b = api.BatchUpdatePresentationRequest{}
		json.NewDecoder(r.Body).Decode(&b)
		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", Transfers: store}

	in := NotesInput{DeleteInput: DeleteInput{PresentationID: "deck", SlideID: "slide1"}, NotesUploadID: id}
	if _, e := s.Notes(context.Background(), a, in); e != nil {
		t.Fatal(e)
	}

	if len(b.Requests) != 2 || b.Requests[1].InsertText.Text != "File notes" || b.WriteControl.RequiredRevisionId != "r1" {
		t.Fatal("staged notes lost or unguarded")
	}
	in.NotesUploadID = ""

	in.Notes = stringPointer("")
	if _, e := s.Notes(context.Background(), a, in); e != nil {
		t.Fatal(e)
	}

	if len(b.Requests) != 1 || b.Requests[0].DeleteText == nil {
		t.Fatal("empty notes failed to clear")
	}
}

func TestTemplateReplacementsAndPartialFailure(t *testing.T) {
	var calls int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			io.WriteString(w, `{"mimeType":"application/vnd.google-apps.presentation"}`)
			return
		}

		if strings.HasSuffix(r.URL.Path, "/copy") {
			io.WriteString(w, `{"id":"copy"}`)
			return
		}
		var b api.BatchUpdatePresentationRequest
		json.NewDecoder(r.Body).Decode(&b)

		if len(b.Requests) != 2 || b.Requests[0].ReplaceAllText.ContainsText.Text != "{{a}}" || b.Requests[1].ReplaceAllText.ReplaceText != "B" {
			t.Error("template replacements missing or nondeterministic")
		}

		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"code":503,"message":"unknown"}}`)
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/"}

	out, e := s.FromTemplate(context.Background(), core.Access{}, TemplateInput{TemplateID: "original", Title: "Copy", Replacements: map[string]string{"b": "B", "a": "A"}})
	if e == nil || out.PresentationID != "copy" || calls != 3 {
		t.Fatal("partial template copy lost identity or retried", out, e, calls)
	}
}

func TestReplacementTextInheritsLeadingStyleWithRevision(t *testing.T) {
	var b api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			io.WriteString(w, presentationFixture)
			return
		}
		b = api.BatchUpdatePresentationRequest{}
		json.NewDecoder(r.Body).Decode(&b)
		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	if _, e := s.Text(context.Background(), core.Access{}, TextInput{PlanMutationInput: PlanMutationInput{RequestID: "a65b60dd-7b21-4b6a-8727-a1b74925bb0b"}, PresentationID: "deck", ObjectID: "shape1", Text: "🙂\x01new", Replace: true}); e != nil {
		t.Fatal(e)
	}

	if b.WriteControl.RequiredRevisionId != "r1" || len(b.Requests) != 2 || b.Requests[0].InsertText.Text != "🙂new" || *b.Requests[1].DeleteText.TextRange.StartIndex != 5 {
		t.Fatalf("unsafe replacement %+v", b)
	}
}

func TestTypedPlanAndAtomicBatchPreservesZeroValues(t *testing.T) {
	calls := 0
	var raw []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ = io.ReadAll(r.Body)

		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	r := registry.New()
	s.Register(r)
	style, _ := r.Operation("slides.style-text")

	args := json.RawMessage(`{"account":"p","presentation_id":"deck","plan_only":true,"required_revision_id":"r1","request":{"objectId":"shape","style":{"bold":false,"fontSize":{"magnitude":0,"unit":"PT"}},"fields":"bold,fontSize","textRange":{"type":"ALL"}}}`)
	if e := style.Validate(args); e != nil {
		t.Fatal(e)
	}

	_, effect, e := style.Resolve(args)
	if e != nil || effect != "read" {
		t.Fatal("plan effect", effect, e)
	}

	out, e := style.Invoke(context.Background(), core.Access{}, args)
	if e != nil {
		t.Fatal(e)
	}

	plan := out.(PreparedBatch)
	if calls != 0 || plan.Applied || plan.RequiredRevisionID != "r1" {
		t.Fatal("planning had effects")
	}

	plan.Requests = append(plan.Requests, &api.Request{InsertText: &api.InsertTextRequest{ObjectId: "shape", Text: "new"}})
	if _, e = s.Batch(context.Background(), core.Access{}, BatchInput{PresentationID: "deck", Requests: plan.Requests, RequiredRevisionID: plan.RequiredRevisionID}); e != nil {
		t.Fatal(e)
	}

	if calls != 1 || !bytes.Contains(raw, []byte(`"bold":false`)) || !bytes.Contains(raw, []byte(`"magnitude":0`)) || !bytes.Contains(raw, []byte(`"requiredRevisionId":"r1"`)) {
		t.Fatalf("typed batch lost explicit zero/false or atomicity: %s calls %d", raw, calls)
	}
}

func TestImageSlidesPreserveOmittedNotesAndClearExplicitNotes(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(map[bool]string{false: "add", true: "replace"}[replace], func(t *testing.T) {
			var batches []api.BatchUpdatePresentationRequest

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					var p map[string]any
					json.Unmarshal([]byte(presentationFixture), &p)
					p["pageSize"] = map[string]any{"width": map[string]any{"magnitude": 720, "unit": "PT"}, "height": map[string]any{"magnitude": 405, "unit": "PT"}}
					json.NewEncoder(w).Encode(p)

					return
				}
				var b api.BatchUpdatePresentationRequest
				json.NewDecoder(r.Body).Decode(&b)
				batches = append(batches, b)

				io.WriteString(w, `{"presentationId":"deck"}`)
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			in := ImageInput{PresentationID: "deck", SlideID: "slide1", URL: "https://example.com/image.png", Before: "slide1"}
			if replace {
				in.Notes = stringPointer("")
			}

			var e error
			if replace {
				_, e = s.ReplaceSlide(context.Background(), core.Access{}, in)
			} else {
				_, e = s.AddSlide(context.Background(), core.Access{}, in)
			}

			if e != nil {
				t.Fatal(e)
			}

			first := batches[0]
			if first.WriteControl.RequiredRevisionId != "r1" {
				t.Fatal("image edit not revision guarded")
			}

			image := first.Requests[len(first.Requests)-1].CreateImage
			if image == nil || image.ElementProperties.Size.Width.Magnitude != 720 {
				t.Fatal("full slide image lost geometry")
			}

			if replace {
				if first.Requests[0].DeleteObject == nil || len(batches) != 2 || len(batches[1].Requests) != 1 || batches[1].Requests[0].DeleteText == nil {
					t.Fatal("replace failed to clear explicit notes")
				}
			} else {
				if first.Requests[0].CreateSlide == nil || first.Requests[0].CreateSlide.InsertionIndex != 0 || len(batches) != 1 {
					t.Fatal("add failed insertion or touched omitted notes")
				}
			}
		})
	}
}

func TestSlideMetadataOrderingAndUTF16Locate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, strings.Replace(presentationFixture, "Hello\\n", "🙂 Hello Hello\\n", 1))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	p, e := s.Get(context.Background(), core.Access{}, GetInput{PresentationID: "deck"})
	if e != nil || p.RevisionId != "r1" {
		t.Fatal("metadata incomplete")
	}

	list, e := s.List(context.Background(), core.Access{}, GetInput{PresentationID: "deck"})
	if e != nil || len(list.Slides) != 1 || list.Slides[0].Index != 0 || list.Title != "Example" {
		t.Fatal("list lost ordering")
	}

	loc, e := s.Locate(context.Background(), core.Access{}, LocateInput{GetInput: GetInput{PresentationID: "deck"}, Text: "hello", All: true, Page: "slide1"})
	if e != nil || len(loc.Matches) != 2 || loc.Matches[0].StartIndex != 3 || loc.Matches[1].StartIndex != 9 {
		t.Fatalf("UTF16 matches %+v %v", loc, e)
	}

	loc, e = s.Locate(context.Background(), core.Access{}, LocateInput{GetInput: GetInput{PresentationID: "deck"}, Text: "Hello", Occurrence: 2, MatchCase: true})
	if e != nil || len(loc.Matches) != 1 || loc.Matches[0].StartIndex != 9 {
		t.Fatal("occurrence selection failed")
	}

	read, e := s.Read(context.Background(), core.Access{}, PageInput{GetInput: GetInput{PresentationID: "deck"}, SlideID: "slide1", Detail: true})
	if e != nil || read.Page == nil || len(read.Images) != 1 || len(read.Tables) != 1 {
		t.Fatal("detail incomplete")
	}
}

func TestSimpleSlidesMutationsAndPolicy(t *testing.T) {
	var b api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}

	in := DeleteInput{PresentationID: "deck", SlideID: "slide"}
	if _, e := s.Delete(ctx, a, in); e != nil || b.Requests[0].DeleteObject.ObjectId != "slide" {
		t.Fatal("delete", e)
	}

	if _, e := s.Move(ctx, a, MoveInput{DeleteInput: in, ToIndex: 0}); e != nil || b.Requests[0].UpdateSlidesPosition.InsertionIndex != 0 {
		t.Fatal("move", e)
	}

	if _, e := s.Skip(ctx, a, in); e != nil || !b.Requests[0].UpdateSlideProperties.SlideProperties.IsSkipped {
		t.Fatal("skip", e)
	}

	if _, e := s.Unskip(ctx, a, in); e != nil || b.Requests[0].UpdateSlideProperties.SlideProperties.IsSkipped {
		t.Fatal("unskip", e)
	}
	r := registry.New()
	s.Register(r)

	for _, id := range []string{"slides.info", "slides.list-slides", "slides.read-slide", "slides.locate", "slides.export", "slides.thumbnail"} {
		d, _ := r.Operation(id)
		if d.Effect != "read" || d.MutatesProvider {
			t.Error("unsafe read policy", id)
		}
	}

	for _, id := range []string{"slides.delete-slide", "slides.replace-slide", "slides.batch-update"} {
		d, _ := r.Operation(id)
		if d.Effect != "destructive" {
			t.Error("unsafe destructive policy", id)
		}
	}

	for _, id := range []string{"slides.create", "slides.copy", "slides.update-notes", "slides.add-slide", "slides.create-from-markdown", "slides.create-from-template", "slides.move-slide", "slides.skip-slide", "slides.unskip-slide"} {
		d, _ := r.Operation(id)
		if d.Effect != "write" || !d.MutatesProvider {
			t.Error("unsafe mutation policy", id)
		}
	}

	if (NotesInput{DeleteInput: in}).Validate() == nil {
		t.Fatal("omitted notes accidentally clears")
	}
}

func awaitDownload(t *testing.T, s *transfers.Store, a core.Access, id string) []byte {
	t.Helper()

	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) {
		m, e := s.Status(t.Context(), id, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "failed" {
			t.Fatal(m.Error)
		}

		if m.Status == "ready" {
			f, _, e := s.OpenDownload(t.Context(), id, a)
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

		time.Sleep(time.Millisecond)
	}

	t.Fatal("download timeout")

	return nil
}

func TestExportAndJPEGThumbnailOutsideMCP(t *testing.T) {
	store, a := stagedStore(t)
	var pngBytes bytes.Buffer
	im := image.NewRGBA(image.Rect(0, 0, 2, 1))
	im.Set(0, 0, color.RGBA{R: 255, A: 255})
	png.Encode(&pngBytes, im)
	var base string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/export") {
			if r.URL.Query().Get("mimeType") != "application/vnd.openxmlformats-officedocument.presentationml.presentation" {
				t.Error("wrong export MIME")
			}

			w.Write([]byte{0, 255, 1})

			return
		}

		if strings.HasSuffix(r.URL.Path, "/thumbnail") {
			if r.URL.Query().Get("thumbnailProperties.thumbnailSize") != "SMALL" {
				t.Error("lowercase size not normalized")
			}

			json.NewEncoder(w).Encode(map[string]any{"contentUrl": base + "/image"})

			return
		}

		w.Write(pngBytes.Bytes())
	}))
	defer srv.Close()
	base = srv.URL
	s := Service{Accounts: provider{srv.Client()}, Endpoint: base + "/", DriveEndpoint: base + "/", Transfers: store}

	m, e := s.Export(context.Background(), a, ExportInput{GetInput: GetInput{PresentationID: "deck"}, Format: "pptx"})
	if e != nil {
		t.Fatal(e)
	}

	if !bytes.Equal(awaitDownload(t, store, a, m.ID), []byte{0, 255, 1}) {
		t.Fatal("export bytes corrupted")
	}

	m, e = s.Thumbnail(context.Background(), a, ThumbnailInput{PageInput: PageInput{GetInput: GetInput{PresentationID: "deck"}, SlideID: "slide"}, Size: "small", Format: "jpeg"})
	if e != nil {
		t.Fatal(e)
	}
	b := awaitDownload(t, store, a, m.ID)

	_, format, e := image.Decode(bytes.NewReader(b))
	if e != nil || format != "jpeg" || m.MIMEType != "image/jpeg" || strings.Contains(m.URL, base) {
		t.Fatal("thumbnail format or transport wrong", format, e)
	}
	other := a

	other.Account.Subject = "other"
	if f, _, e := store.OpenDownload(t.Context(), m.ID, other); e == nil {
		f.Close()
		t.Fatal("cross-account download accepted")
	}
}

func TestCompositeTypedEditsAndConveniencePlans(t *testing.T) {
	cases := []struct {
		id, request string
		want        int
	}{
		{"slides.duplicate-slide", `{"objectId":"slide","objectIds":{"slide":"copy_slide"},"toIndex":0}`, 2},
		{"slides.element.delete", `{"objectIds":["one","two"]}`, 2},
		{"slides.table.cell.style", `{"properties":{"objectId":"table","tableRange":{"location":{"rowIndex":0,"columnIndex":0},"rowSpan":1,"columnSpan":1},"tableCellProperties":{"contentAlignment":"MIDDLE","tableCellBackgroundFill":{"solidFill":{"color":{"rgbColor":{"red":1}}}}},"fields":"contentAlignment,tableCellBackgroundFill"},"text":{"objectId":"table","cellLocation":{"rowIndex":0,"columnIndex":0},"style":{"bold":false,"fontFamily":"Arial"},"fields":"bold,fontFamily","textRange":{"type":"ALL"}}}`, 2},
	}
	var bodies []api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			io.WriteString(w, presentationFixture)
			return
		}
		var b api.BatchUpdatePresentationRequest
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)

		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	reg := registry.New()
	s.Register(reg)

	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			d, _ := reg.Operation(tc.id)

			raw := json.RawMessage(`{"account":"p","presentation_id":"deck","plan_only":true,"request":` + tc.request + `}`)
			if e := d.Validate(raw); e != nil {
				t.Fatal(e)
			}

			out, e := d.Invoke(context.Background(), core.Access{}, raw)
			if e != nil {
				t.Fatal(e)
			}

			p := out.(PreparedBatch)
			if len(p.Requests) != tc.want || len(bodies) != 0 {
				t.Fatal("plan lost composite requests or wrote")
			}

			if tc.id == "slides.duplicate-slide" {
				if p.Requests[1].UpdateSlidesPosition.SlideObjectIds[0] != "copy_slide" || p.Requests[1].UpdateSlidesPosition.InsertionIndex != 0 {
					t.Fatal("duplicate target/index lost")
				}
			}

			apply := json.RawMessage(strings.Replace(string(raw), `"plan_only":true`, `"plan_only":false,"request_id":"a65b60dd-7b21-4b6a-8727-a1b74925bb0b"`, 1))
			if _, e = d.Invoke(context.Background(), core.Access{}, apply); e != nil {
				t.Fatal(e)
			}

			if len(bodies) != 1 || len(bodies[0].Requests) != tc.want {
				t.Fatal("composite edits were not sent atomically")
			}

			if tc.id == "slides.element.delete" && d.Effect != "destructive" {
				t.Fatal("multi-delete policy too weak")
			}
			bodies = nil
		})
	}

	for _, tc := range []struct {
		id, extra string
		want      int
	}{{"slides.bullets", `"object_id":"shape","off":true`, 1}, {"slides.element.style", `"object_id":"shape","fields":"shapeBackgroundFill","shape":{"shapeBackgroundFill":{"propertyState":"NOT_RENDERED"}}`, 1}, {"slides.insert-text", `"object_id":"shape1","text":"replacement","replace":true`, 2}} {
		d, _ := reg.Operation(tc.id)

		raw := json.RawMessage(`{"account":"p","presentation_id":"deck","plan_only":true,` + tc.extra + `}`)
		if e := d.Validate(raw); e != nil {
			t.Fatal(tc.id, e)
		}

		_, effect, e := d.Resolve(raw)
		if e != nil || effect != "read" {
			t.Fatal("plan policy", tc.id)
		}

		out, e := d.Invoke(context.Background(), core.Access{}, raw)
		if e != nil {
			t.Fatal(tc.id, e)
		}

		p := out.(PreparedBatch)
		if len(p.Requests) != tc.want || len(bodies) != 0 {
			t.Fatal("convenience plan writes or dropped requests", tc.id)
		}
	}
}

func TestReplaceTextExplicitScopesAndReverseUTF16Edits(t *testing.T) {
	var b api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			io.WriteString(w, strings.Replace(presentationFixture, "Hello\\n", "🙂 Hello Hello\\n", 1))
			return
		}
		b = api.BatchUpdatePresentationRequest{}
		json.NewDecoder(r.Body).Decode(&b)
		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	a := core.Access{}

	in := ReplaceInput{PresentationID: "deck", Find: "Hello", Replacement: "New"}
	if in.Validate() == nil {
		t.Fatal("unscoped replace accidentally applies globally")
	}

	in.ObjectID = "shape1"
	if _, e := s.Replace(ctx, a, in); e != nil {
		t.Fatal(e)
	}

	if b.WriteControl.RequiredRevisionId != "r1" || len(b.Requests) != 4 || *b.Requests[0].DeleteText.TextRange.StartIndex != 9 || *b.Requests[2].DeleteText.TextRange.StartIndex != 3 {
		t.Fatal("object replacement offsets or revision wrong")
	}
	in.ObjectID = ""

	in.Pages = []string{"one", "two"}
	if _, e := s.Replace(ctx, a, in); e != nil {
		t.Fatal(e)
	}

	if len(b.Requests[0].ReplaceAllText.PageObjectIds) != 2 {
		t.Fatal("multi-page scope lost")
	}
	in.Pages = nil

	in.All = true
	if _, e := s.Replace(ctx, a, in); e != nil {
		t.Fatal(e)
	}

	if len(b.Requests[0].ReplaceAllText.PageObjectIds) != 0 {
		t.Fatal("all scope lost")
	}
}

func TestImageSingleDimensionUsesProviderAspectAndRawIsLossless(t *testing.T) {
	var objectID string
	var batches []api.BatchUpdatePresentationRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if strings.Contains(r.URL.Path, "/pages/") {
				json.NewEncoder(w).Encode(map[string]any{"pageElements": []any{map[string]any{"objectId": objectID, "size": map[string]any{"width": map[string]any{"magnitude": 200, "unit": "PT"}, "height": map[string]any{"magnitude": 100, "unit": "PT"}}}}})
			} else {
				io.WriteString(w, `{"presentationId":"deck","unknown":{"zero":0,"false":false,"huge":9007199254740993,"nothing":null}}`)
			}

			return
		}
		var b api.BatchUpdatePresentationRequest
		json.NewDecoder(r.Body).Decode(&b)

		batches = append(batches, b)
		if b.Requests[0].CreateImage != nil {
			objectID = b.Requests[0].CreateImage.ObjectId
		}

		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	if _, e := s.InsertImage(context.Background(), core.Access{}, ImageInput{PresentationID: "deck", SlideID: "slide", URL: "https://example.com/image.png", Width: 400, X: 0, Y: 10}); e != nil {
		t.Fatal(e)
	}

	if len(batches) != 2 || batches[0].Requests[0].CreateImage.ElementProperties.Size != nil || batches[1].Requests[0].UpdatePageElementTransform.Transform.ScaleX != 2 || batches[1].Requests[0].UpdatePageElementTransform.Transform.ScaleY != 2 {
		t.Fatal("aspect inference wrong")
	}

	raw, e := s.Raw(context.Background(), core.Access{}, GetInput{PresentationID: "deck"})
	if e != nil || !bytes.Contains(raw["unknown"], []byte(`9007199254740993`)) || !bytes.Contains(raw["unknown"], []byte(`"false":false`)) {
		t.Fatal("raw metadata lost unknown/precise values", e)
	}
}

func TestCopyPresentationParent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)

		if r.URL.Path != "/files/source/copy" || b["name"] != "Copy" || b["parents"].([]any)[0] != "folder" {
			t.Error("copy options lost")
		}

		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"copy","name":"Copy"}`)
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, DriveEndpoint: srv.URL + "/"}

	out, e := s.Copy(context.Background(), core.Access{}, CopyInput{PresentationID: "source", Title: "Copy", Parent: "folder"})
	if e != nil || out.Id != "copy" {
		t.Fatal(out, e)
	}
}

func TestMarkdownPreparedDiagramProviderFetch(t *testing.T) {
	store, a := stagedStore(t)
	data := []byte{137, 80, 78, 71, 13, 10, 26, 10}
	sum := sha256.Sum256(data)

	m, e := store.PrepareUpload(t.Context(), a, "slides.create-from-markdown", "slides", "diagram.png", "image/png", int64(len(data)), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}

	if _, e = store.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); e != nil {
		t.Fatal(e)
	}
	var token string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if !strings.HasSuffix(r.URL.Path, ":batchUpdate") {
			io.WriteString(w, `{"presentationId":"deck"}`)
			return
		}
		var b api.BatchUpdatePresentationRequest
		json.NewDecoder(r.Body).Decode(&b)

		for _, req := range b.Requests {
			if req.CreateImage == nil {
				continue
			}
			token = strings.TrimPrefix(req.CreateImage.Url, "https://googs.example/mcp/transfers/provider/")

			f, _, openErr := store.OpenProvider(r.Context(), token)
			if openErr != nil {
				t.Error(openErr)
				continue
			}
			got, _ := io.ReadAll(f)
			f.Close()

			if !bytes.Equal(got, data) {
				t.Error("diagram bytes corrupted")
			}
		}

		io.WriteString(w, `{"presentationId":"deck"}`)
	}))
	defer srv.Close()

	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", Transfers: store}
	if _, e = s.FromMarkdown(context.Background(), a, MarkdownInput{Title: "Diagram", Content: "# Diagram\n\n```mermaid\ngraph TD\n A-->B\n```", NoNotes: true, Assets: []MarkdownAsset{{Kind: "diagram", Name: "block-1", UploadID: m.ID}}}); e != nil {
		t.Fatal(e)
	}

	if token == "" {
		t.Fatal("prepared diagram omitted")
	}

	if f, _, e := store.OpenProvider(t.Context(), token); e == nil {
		f.Close()
		t.Fatal("provider token survived")
	}

	state, _ := store.Status(t.Context(), m.ID, a)
	if state.Status != "consumed" {
		t.Fatal("diagram upload not consumed")
	}
}
