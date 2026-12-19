package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/mailmime"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type testProvider struct {
	client *http.Client
	deny   bool
}

func (p testProvider) Client(core.Account, ...string) (*http.Client, error) {
	if p.deny {
		return nil, core.E("oauth_scope_required", 403, "missing scope")
	}

	return p.client, nil
}

func access() core.Access {
	return core.Access{Account: core.Account{Alias: "personal", Selector: "sender@example.test", Subject: "123"}, Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, Capability: "gog.gmail.write", ExpiresAt: time.Now().Add(time.Hour)}
}

func newStore(t *testing.T) *transfers.Store {
	t.Helper()

	s, e := transfers.Open(t.TempDir(), "https://gog.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() { s.Close() })

	return s
}

func stage(t *testing.T, s *transfers.Store, a core.Access, op string, data []byte) string {
	t.Helper()

	m, e := s.PrepareUpload(t.Context(), a, op, "gmail", "photo.png", "image/png", int64(len(data)), sha256Hex(data))
	if e != nil {
		t.Fatal(e)
	}

	_, e = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil })
	if e != nil {
		t.Fatal(e)
	}

	return m.ID
}

func TestRegistryPoliciesAndStrictInput(t *testing.T) {
	s := Service{Accounts: testProvider{deny: true}}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ name, effect string }{{"gmail_draft_send", "send"}, {"gmail_draft_delete", "destructive"}, {"gmail_draft_upload", "write"}, {"gmail_settings_forwarding_create", "admin"}, {"gmail_get_message", "read"}} {
		d, ok := r.Get(tc.name)
		if !ok || d.Effect != tc.effect {
			t.Fatal(tc, d)
		}

		if e := d.Preflight(context.Background(), access()); e == nil {
			t.Fatal("missing OAuth scope not rejected")
		}
	}

	d, _ := r.Get("gmail_draft_upload")
	for _, body := range []string{`{"account":"p","request_id":"id","draft_id":"d","expected_revision":"wrong"}`, `{"account":"p","request_id":"id","draft_id":"d","body":"changed"}`, `{"account":"p","request_id":"id","to":"a@example.test","subject":"s","body":"x","data_b64":"AA=="}`, `{"account":"p","request_id":"id","to":"a@example.test","subject":"one","subject":"two","body":"x"}`} {
		if e := d.Validate(json.RawMessage(body)); e == nil {
			t.Fatal("accepted", body)
		}
	}

	for _, desc := range r.List() {
		if strings.Contains(string(desc.InputSchema), "data_b64") {
			t.Fatal("binary bytes in MCP input", desc.ID)
		}
	}
}

func TestDraftUploadCreateAppendReplaceClearPreservesMIME(t *testing.T) {
	var mu sync.Mutex
	var raw []byte
	writes := 0
	sends := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		if strings.HasSuffix(r.URL.Path, "/send") {
			sends++

			http.Error(w, "unexpected send", 500)

			return
		}

		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/drafts"), r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/drafts/draft1"):
			var d api.Draft
			if e := json.NewDecoder(r.Body).Decode(&d); e != nil {
				t.Error(e)
				return
			}

			decoded, e := decode(d.Message.Raw)
			if e != nil {
				t.Error(e)
				return
			}

			raw = append([]byte("X-Stored: normalized\r\n"), decoded...)
			writes++

			json.NewEncoder(w).Encode(&api.Draft{Id: "draft1", Message: &api.Message{Id: "message1", ThreadId: d.Message.ThreadId}})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/drafts/draft1"):
			json.NewEncoder(w).Encode(&api.Draft{Id: "draft1", Message: &api.Message{Id: "message1", ThreadId: "thread1", Raw: base64.RawURLEncoding.EncodeToString(raw)}})
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	store := newStore(t)
	a := access()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	to, subject, body := "recipient@example.test", "hello", "body must remain byte-faithful"
	original := []byte{0, 255, 1, 2}
	id := stage(t, store, a, "gmail.drafts.upload", original)

	value, e := s.UploadDraft(context.Background(), a, DraftUploadInput{To: &to, Subject: &subject, Body: &body, UploadIDs: []string{id}})
	if e != nil {
		t.Fatal(e)
	}

	d := value.(Draft)
	if d.Revision != sha256Hex(raw) || len(d.Attachments) != 1 || d.Attachments[0].SHA256 != sha256Hex(original) {
		t.Fatalf("bad stored metadata %+v", d)
	}
	more := []byte{3, 4, 255}
	id2 := stage(t, store, a, "gmail.drafts.upload", more)

	_, e = s.UploadDraft(context.Background(), a, DraftUploadInput{DraftID: d.DraftID, ExpectedRevision: strings.Repeat("0", 64), UploadIDs: []string{id2}})
	if e == nil || writes != 1 {
		t.Fatal("stale revision changed draft")
	}

	value, e = s.UploadDraft(context.Background(), a, DraftUploadInput{DraftID: d.DraftID, ExpectedRevision: d.Revision, UploadIDs: []string{id2}})
	if e != nil {
		t.Fatal(e)
	}

	d = value.(Draft)
	if len(d.Attachments) != 2 || !bytes.Contains(raw, []byte(body)) {
		t.Fatal("append lost original content")
	}
	id3 := stage(t, store, a, "gmail.drafts.upload", []byte{8, 7, 6})

	value, e = s.UploadDraft(context.Background(), a, DraftUploadInput{DraftID: d.DraftID, ExpectedRevision: d.Revision, Mode: "replace", UploadIDs: []string{id3}})
	if e != nil {
		t.Fatal(e)
	}

	d = value.(Draft)
	if len(d.Attachments) != 1 || d.Attachments[0].SHA256 != sha256Hex([]byte{8, 7, 6}) {
		t.Fatal("replace retained old attachments")
	}

	value, e = s.UploadDraft(context.Background(), a, DraftUploadInput{DraftID: d.DraftID, ExpectedRevision: d.Revision, Mode: "clear"})
	if e != nil {
		t.Fatal(e)
	}

	d = value.(Draft)
	if len(d.Attachments) != 0 || !bytes.Contains(raw, []byte(body)) || sends != 0 || writes != 4 {
		t.Fatal("clear damaged body or sent a message")
	}

	if _, _, e = store.OpenUpload(t.Context(), id, a, "gmail.drafts.upload"); e == nil {
		t.Fatal("consumed attachment reused")
	}
}

func TestAttachmentDownloadIsBinaryAndOwnerBound(t *testing.T) {
	data := []byte{0, 255, 254, 1, 2}
	calls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/attachments/wrong") {
			http.Error(w, `{"error":{"code":404,"message":"not bound to message"}}`, 404)
			return
		}

		if strings.Contains(r.URL.Path, "/attachments/") {
			json.NewEncoder(w).Encode(&api.MessagePartBody{AttachmentId: "att", Size: int64(len(data)), Data: base64.RawURLEncoding.EncodeToString(data)})
			return
		}

		json.NewEncoder(w).Encode(&api.Message{Id: "m", Payload: &api.MessagePart{Parts: []*api.MessagePart{{Filename: "photo.png", MimeType: "image/png", Body: &api.MessagePartBody{AttachmentId: "att", Size: int64(len(data))}}}}})
	}))
	defer srv.Close()
	store := newStore(t)
	a := access()

	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	if _, e := s.Attachment(context.Background(), a, AttachmentInput{MessageID: "m", AttachmentID: "wrong"}); e == nil {
		t.Fatal("unrelated attachment accepted")
	}

	m, e := s.Attachment(context.Background(), a, AttachmentInput{MessageID: "m", AttachmentID: "att"})
	if e != nil {
		t.Fatal(e)
	}

	deadline := time.Now().Add(time.Second)
	for m.Status != "ready" {
		if time.Now().After(deadline) || m.Status == "failed" {
			t.Fatal("download failed", m)
		}

		time.Sleep(time.Millisecond)

		m, e = store.Status(t.Context(), m.ID, a)
		if e != nil {
			t.Fatal(e)
		}
	}
	other := a

	other.Principal.SessionFingerprint = "other"
	if _, _, e = store.OpenDownload(t.Context(), m.ID, other); e == nil {
		t.Fatal("cross-session file read allowed")
	}

	f, _, e := store.OpenDownload(t.Context(), m.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	got, e := io.ReadAll(f)
	f.Close()

	if e != nil || !bytes.Equal(data, got) || m.SHA256 != sha256Hex(data) {
		t.Fatal("binary integrity failure", got, e)
	}

	if calls != 4 {
		t.Fatal("unexpected provider call count", calls)
	}
}

func TestSearchFollowsPagesSanitizesAndPreservesAttachments(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/messages") {
			id, next := "m1", "next"
			if r.URL.Query().Get("pageToken") == "next" {
				id, next = "m2", ""
			}

			json.NewEncoder(w).Encode(&api.ListMessagesResponse{Messages: []*api.Message{{Id: id}}, NextPageToken: next})

			return
		}

		json.NewEncoder(w).Encode(&api.Message{Id: "m", Snippet: "https://evil.example", Payload: &api.MessagePart{MimeType: "text/html", Headers: []*api.MessagePartHeader{{Name: "Subject", Value: "hello https://evil.example"}}, Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("<script>danger</script><p>hello https://evil.example</p>"))}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	result, e := s.Search(context.Background(), access(), SearchInput{ListInput: ListInput{All: true}, Query: "in:anywhere", IncludeBody: true})
	if e != nil {
		t.Fatal(e)
	}

	if len(result.Items) != 2 || !result.Complete {
		t.Fatal("partial pagination", result)
	}

	for _, m := range result.Items {
		if !m.Untrusted || strings.Contains(m.Body, "danger") || strings.Contains(m.Body, "https://") || strings.Contains(m.Snippet, "https://") {
			t.Fatal("unsafe output", m)
		}
	}
}

func TestLabelIDsRemainCaseSensitive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(&api.ListLabelsResponse{Labels: []*api.Label{{Id: "Label_A", Name: "Work"}, {Id: "Label_a", Name: "Personal"}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	c, e := s.client(context.Background(), access().Account, api.GmailReadonlyScope)
	if e != nil {
		t.Fatal(e)
	}

	for value, want := range map[string]string{"Label_A": "Label_A", "Label_a": "Label_a", "work": "Label_A"} {
		got, e := labelID(context.Background(), c, value)
		if e != nil || got != want {
			t.Fatal(value, got, e)
		}
	}
}

func TestStaleDraftRevisionIsDurableBeforeEffectFailure(t *testing.T) {
	var reads atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("stale draft attempted a write")
		}

		reads.Add(1)
		json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString([]byte("Subject: existing\r\n\r\nbody"))}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	l, e := ledger.Open(filepath.Join(t.TempDir(), "mutations.db"), 7*24*time.Hour, 10)
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	a := access()

	in := DraftUploadInput{DraftID: "draft", ExpectedRevision: strings.Repeat("0", 64)}
	for i := 0; i < 2; i++ {
		_, e = l.Execute(context.Background(), a, "gmail.drafts.upload", "10000000-0000-4000-8000-000000000001", in, func(ctx context.Context) (any, error) { return s.UploadDraft(ctx, a, in) })
		if e == nil || core.PublicError(e).Code != "conflict" {
			t.Fatalf("stale revision returned %v", e)
		}
	}

	if reads.Load() != 1 {
		t.Fatal("failed-before-effect replay redispatched", reads.Load())
	}
}

func TestUpdateDraftPreservesAttachmentsAndReplyContext(t *testing.T) {
	a := access()
	data := []byte{0, 255, 1, 2}

	old, e := compose(a, ComposeInput{To: "recipient@example.test", Subject: "old", Body: "old body"}, []mailmime.Attachment{{Filename: "photo.png", MIMEType: "image/png", Data: data, DataSet: true}}, "<original@example.test>", "<prior@example.test> <original@example.test>")
	if e != nil {
		t.Fatal(e)
	}
	current := old
	var thread string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		if r.Method == "PUT" {
			var d api.Draft
			if newDecoderErr := json.NewDecoder(r.Body).Decode(&d); newDecoderErr != nil {
				t.Error(newDecoderErr)
			}
			current, _ = decode(d.Message.Raw)
			thread = d.Message.ThreadId

			json.NewEncoder(w).Encode(&api.Draft{Id: "draft"})

			return
		}

		json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: &api.Message{ThreadId: "original-thread", Raw: base64.RawURLEncoding.EncodeToString(current)}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	result, e := s.UpdateDraft(context.Background(), a, DraftUpdateInput{ComposeInput: ComposeInput{Subject: "updated", Body: "new body"}, DraftID: "draft", ExpectedRevision: sha256Hex(old)})
	if e != nil {
		t.Fatal(e)
	}

	d := result.(Draft)
	if len(d.Attachments) != 1 || d.Attachments[0].SHA256 != sha256Hex(data) || thread != "original-thread" || !bytes.Contains(current, []byte("<original@example.test>")) || !bytes.Contains(current, []byte("recipient@example.test")) {
		t.Fatal("draft update discarded attachments or reply context", d, thread)
	}

	_, e = s.UpdateDraft(context.Background(), a, DraftUpdateInput{ComposeInput: ComposeInput{Subject: "cleared", Body: "new body"}, DraftID: "draft", ExpectedRevision: d.Revision, ClearAttachments: true, ClearReplyContext: true})
	if e != nil {
		t.Fatal(e)
	}

	metadata, e := collectUploadAttachmentMetadata(current)
	if e != nil || len(metadata) != 0 || thread != "" || bytes.Contains(current, []byte("In-Reply-To:")) {
		t.Fatal("explicit clear did not clear", metadata, e, thread)
	}
}

func TestComposeVerifiedAliasSignatureAndHTMLFromText(t *testing.T) {
	var raw []byte
	var signatureFor string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/messages/original"):
			json.NewEncoder(w).Encode(&api.Message{Id: "original", ThreadId: "thread", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "To", Value: "alias@example.test"}, {Name: "Message-ID", Value: "<original@example.test>"}}}})
		case strings.HasSuffix(r.URL.Path, "/settings/sendAs"):
			json.NewEncoder(w).Encode(&api.ListSendAsResponse{SendAs: []*api.SendAs{{SendAsEmail: "alias@example.test", DisplayName: "Alias", VerificationStatus: "accepted"}}})
		case strings.Contains(r.URL.Path, "/settings/sendAs/"):
			signatureFor = r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			json.NewEncoder(w).Encode(&api.SendAs{SendAsEmail: signatureFor, Signature: "<b>Alias Signature</b>"})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/drafts"):
			var d api.Draft
			if e := json.NewDecoder(r.Body).Decode(&d); e != nil {
				t.Error(e)
			}
			raw, _ = decode(d.Message.Raw)

			json.NewEncoder(w).Encode(&api.Draft{Id: "draft"})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/drafts/draft"):
			json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString(raw)}})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.CreateDraft(context.Background(), access(), ComposeInput{To: "friend@example.test", Subject: "reply", Body: "Hello <friend>", ReplyToMessageID: "original", ComposeOptions: ComposeOptions{AutoFromAddressedAlias: true, Signature: true, HTMLFromText: true}})
	if e != nil {
		t.Fatal(e)
	}

	if signatureFor != "alias@example.test" || !bytes.Contains(raw, []byte("Alias Signature")) || !bytes.Contains(raw, []byte("alias@example.test")) || !bytes.Contains(raw, []byte("multipart/alternative")) {
		t.Fatal("alias/signature/HTML composition failed", signatureFor, string(raw))
	}
}
