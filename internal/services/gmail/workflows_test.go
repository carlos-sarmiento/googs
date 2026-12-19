package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	api "google.golang.org/api/gmail/v1"
	"google.golang.org/api/pubsub/v1"

	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestOperatorAndExternalWorkerPathsAreNotMCPTools(t *testing.T) {
	s := Service{}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	excluded := map[string]bool{"gmail.watch.serve": true, "gmail.settings.watch.serve": true, "gmail.track.setup": true, "gmail.track.key.rotate": true, "gmail.track.opens": true, "gmail.track.status": true}
	for _, d := range r.List() {
		if excluded[d.ID] {
			t.Fatal("operator or excluded worker action registered", d.ID)
		}

		for _, source := range d.Sources {
			if excluded[source] {
				t.Fatal("operator action masquerades as supported", source)
			}
		}
	}
}

func TestWatchStateSurvivesRestartAndReceiptsAreOwnerBound(t *testing.T) {
	var watches, acks atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.HasSuffix(r.URL.Path, "/labels"):
			json.NewEncoder(w).Encode(&api.ListLabelsResponse{Labels: []*api.Label{{Id: "INBOX", Name: "INBOX"}}})

		case strings.HasSuffix(r.URL.Path, "/watch"):
			watches.Add(1)

			var request api.WatchRequest
			if e := json.NewDecoder(r.Body).Decode(&request); e != nil {
				t.Error(e)
			}

			if request.TopicName != "projects/project/topics/gmail" || request.LabelFilterBehavior != "include" {
				t.Error(request)
			}

			json.NewEncoder(w).Encode(&api.WatchResponse{HistoryId: 123, Expiration: time.Now().Add(7 * 24 * time.Hour).UnixMilli()})
		case strings.HasSuffix(r.URL.Path, ":pull"):
			data, _ := json.Marshal(map[string]any{"emailAddress": "sender@example.test", "historyId": 456})
			json.NewEncoder(w).Encode(&pubsub.PullResponse{ReceivedMessages: []*pubsub.ReceivedMessage{{AckId: "provider-secret-receipt", Message: &pubsub.PubsubMessage{MessageId: "notification", Data: base64.StdEncoding.EncodeToString(data)}}}})
		case strings.HasSuffix(r.URL.Path, ":acknowledge"):
			acks.Add(1)

			var request pubsub.AcknowledgeRequest
			if e := json.NewDecoder(r.Body).Decode(&request); e != nil {
				t.Error(e)
			}

			if len(request.AckIds) != 1 || request.AckIds[0] != "provider-secret-receipt" {
				t.Error(request)
			}

			w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/stop"):
			w.WriteHeader(204)
		default:
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	a := access()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/", StateDirectory: dir}

	state, e := s.StartWatch(context.Background(), a, WatchInput{Topic: "projects/project/topics/gmail", Labels: []string{"INBOX"}, TTLMS: 3600000})
	if e != nil || !state.Active || state.HistoryID != 123 {
		t.Fatal(state, e)
	}
	restarted := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/", StateDirectory: dir}

	got, e := restarted.WatchStatus(context.Background(), a, WatchStatusInput{})
	if e != nil || got.Topic != state.Topic || got.TTLMS != 3600000 {
		t.Fatal("watch state lost", got, e)
	}

	if _, e = restarted.RenewWatch(context.Background(), a, RenewWatchInput{}); e != nil || watches.Load() != 2 {
		t.Fatal(e, watches.Load())
	}

	pulled, e := restarted.PullWatch(context.Background(), a, WatchPullInput{Subscription: "projects/project/subscriptions/gmail"})
	if e != nil || len(pulled.Notifications) != 1 || pulled.ReceiptID == "" || acks.Load() != 0 {
		t.Fatal(pulled, e)
	}

	payload, _ := json.Marshal(pulled)
	if bytes.Contains(payload, []byte("provider-secret-receipt")) {
		t.Fatal("provider acknowledgement credential exposed")
	}
	other := a

	other.Principal.SessionFingerprint = "other"
	if _, e = restarted.AcknowledgeWatch(context.Background(), other, WatchAckInput{ReceiptID: pulled.ReceiptID}); e == nil || acks.Load() != 0 {
		t.Fatal("cross-session acknowledgement")
	}

	for i := 0; i < 2; i++ {
		if _, e = restarted.AcknowledgeWatch(context.Background(), a, WatchAckInput{ReceiptID: pulled.ReceiptID}); e != nil {
			t.Fatal(e)
		}
	}

	if acks.Load() != 1 {
		t.Fatal("acknowledgement replay contacted provider", acks.Load())
	}

	if _, e = restarted.StopWatch(context.Background(), a, registry.MutationInput{}); e != nil {
		t.Fatal(e)
	}

	got, e = restarted.WatchStatus(context.Background(), a, WatchStatusInput{})
	if e != nil || got.Active {
		t.Fatal("stop retained active registration", got, e)
	}
}

func TestDraftForwardRetainsBodyAndBinaryAttachment(t *testing.T) {
	data := []byte{0, 255, 1, 254}
	var raw []byte
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		switch {
		case strings.Contains(r.URL.Path, "/attachments/"):
			json.NewEncoder(w).Encode(&api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString(data), Size: int64(len(data))})
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/messages/"):
			json.NewEncoder(w).Encode(&api.Message{Id: "original", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "author@example.test"}, {Name: "Subject", Value: "original subject"}}, Parts: []*api.MessagePart{{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("original body"))}}, {MimeType: "image/png", Filename: "image.png", Body: &api.MessagePartBody{AttachmentId: "attachment", Size: int64(len(data))}}}}})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/drafts"):
			var d api.Draft
			if e := json.NewDecoder(r.Body).Decode(&d); e != nil {
				t.Error(e)
			}
			raw, _ = decode(d.Message.Raw)

			json.NewEncoder(w).Encode(&api.Draft{Id: "forwarded"})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/drafts/forwarded"):
			json.NewEncoder(w).Encode(&api.Draft{Id: "forwarded", Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString(raw)}})
		default:
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: newStore(t), Endpoint: srv.URL + "/"}

	value, e := s.forward(context.Background(), access(), ForwardInput{MessageID: "original", To: "recipient@example.test", Note: "please see below"}, false)
	if e != nil {
		t.Fatal(e)
	}

	d := value.(Draft)
	if len(d.Attachments) != 1 || d.Attachments[0].SHA256 != sha256Hex(data) || !bytes.Contains(raw, []byte("original body")) || !bytes.Contains(raw, []byte("please see below")) {
		t.Fatal("forward lost original content", d)
	}
}

func TestFilterExportUsesHTTPTransferAndPreservesLabels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if strings.HasSuffix(r.URL.Path, "/filters") {
			json.NewEncoder(w).Encode(&api.ListFiltersResponse{Filter: []*api.Filter{{Id: "f", Criteria: &api.FilterCriteria{From: "author@example.test"}, Action: &api.FilterAction{AddLabelIds: []string{"Label_A"}, RemoveLabelIds: []string{"INBOX"}}}}})
			return
		}

		json.NewEncoder(w).Encode(&api.ListLabelsResponse{Labels: []*api.Label{{Id: "Label_A", Name: "Important Work"}}})
	}))
	defer srv.Close()
	store := newStore(t)
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	a := access()

	m, e := s.ExportFilters(context.Background(), a, ExportFiltersInput{Format: "xml"})
	if e != nil {
		t.Fatal(e)
	}

	deadline := time.Now().Add(time.Second)
	for m.Status != "ready" {
		if time.Now().After(deadline) || m.Status == "failed" {
			t.Fatal(m)
		}

		time.Sleep(time.Millisecond)

		m, e = store.Status(t.Context(), m.ID, a)
		if e != nil {
			t.Fatal(e)
		}
	}

	f, _, e := store.OpenDownload(t.Context(), m.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	data, e := io.ReadAll(f)
	f.Close()

	if e != nil || !bytes.Contains(data, []byte(`name="label" value="Important Work"`)) || !bytes.Contains(data, []byte(`name="shouldArchive" value="true"`)) {
		t.Fatal(string(data), e)
	}
}

func TestAutoReplyIsOneShotAndSkipsAutomatedAndSelfMail(t *testing.T) {
	var sends, modifies atomic.Int32
	messages := map[string]*api.Message{
		"bulk":   {Id: "bulk", ThreadId: "t1", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "list@example.test"}, {Name: "List-Id", Value: "list"}}}},
		"self":   {Id: "self", ThreadId: "t2", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "sender@example.test"}}}},
		"normal": {Id: "normal", ThreadId: "t3", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "friend@example.test"}, {Name: "Subject", Value: "hello"}, {Name: "Message-ID", Value: "<original@example.test>"}}}},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.HasSuffix(r.URL.Path, "/labels"):
			json.NewEncoder(w).Encode(&api.ListLabelsResponse{Labels: []*api.Label{{Id: "label", Name: "AutoReplied"}}})
		case strings.HasSuffix(r.URL.Path, "/messages"):
			json.NewEncoder(w).Encode(&api.ListMessagesResponse{Messages: []*api.Message{{Id: "bulk"}, {Id: "self"}, {Id: "normal"}}})
		case strings.HasSuffix(r.URL.Path, "/messages/send"):
			sends.Add(1)

			var m api.Message
			if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
				t.Error(e)
			}

			raw, e := decode(m.Raw)
			if e != nil || !bytes.Contains(raw, []byte("Auto-Submitted: auto-replied")) || !bytes.Contains(raw, []byte("<original@example.test>")) {
				t.Error("missing loop prevention/reply headers", e)
			}

			json.NewEncoder(w).Encode(&api.Message{Id: "sent", ThreadId: "t3"})
		case strings.HasSuffix(r.URL.Path, "/threads/t3/modify"):
			modifies.Add(1)
			json.NewEncoder(w).Encode(&api.Thread{Id: "t3"})
		case strings.Contains(r.URL.Path, "/messages/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			json.NewEncoder(w).Encode(messages[id])
		default:
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: newStore(t), Endpoint: srv.URL + "/"}

	out, e := s.AutoReply(context.Background(), access(), AutoReplyInput{Query: "is:unread", Body: "Thanks"})
	if e != nil {
		t.Fatal(e)
	}

	if len(out.Items) != 3 || out.Items[0].Reason != "automated_or_list_mail" || out.Items[1].Reason != "self_message" || out.Items[2].Action != "replied" || sends.Load() != 1 || modifies.Load() != 1 {
		t.Fatal(out, sends.Load(), modifies.Load())
	}
}

func TestAutoReplyStagedBodyHTMLAndPostSendLabelOptions(t *testing.T) {
	var sends, modifies atomic.Int32
	messages := map[string]*api.Message{
		"bulk":   {Id: "bulk", ThreadId: "t1", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "list@example.test"}, {Name: "List-Id", Value: "list"}}}},
		"self":   {Id: "self", ThreadId: "t2", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "sender@example.test"}}}},
		"normal": {Id: "normal", ThreadId: "t3", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "friend@example.test"}, {Name: "Subject", Value: "hello"}, {Name: "Message-ID", Value: "<original@example.test>"}}}},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.HasSuffix(r.URL.Path, "/labels"):
			json.NewEncoder(w).Encode(&api.ListLabelsResponse{Labels: []*api.Label{{Id: "label", Name: "Handled"}}})
		case strings.HasSuffix(r.URL.Path, "/messages"):
			json.NewEncoder(w).Encode(&api.ListMessagesResponse{Messages: []*api.Message{{Id: "bulk"}, {Id: "self"}, {Id: "normal"}}})
		case strings.HasSuffix(r.URL.Path, "/messages/send"):
			sends.Add(1)

			var m api.Message
			if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
				t.Error(e)
			}

			raw, e := decode(m.Raw)
			if e != nil || !bytes.Contains(raw, []byte("Auto-Submitted: auto-replied")) || !bytes.Contains(raw, []byte("<original@example.test>")) {
				t.Error("missing loop prevention/reply headers", e)
			}

			if !bytes.Contains(raw, []byte("text/html")) || !bytes.Contains(raw, []byte("Thanks from staged body")) || !bytes.Contains(raw, []byte("Reply-To: replies@example.test")) || !bytes.Contains(raw, []byte("Subject: Custom reply")) {
				t.Errorf("staged content/options missing in MIME: %s", raw)
			}

			json.NewEncoder(w).Encode(&api.Message{Id: "sent", ThreadId: "t3"})
		case strings.HasSuffix(r.URL.Path, "/threads/t3/modify"):
			modifies.Add(1)

			var req api.ModifyThreadRequest
			if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
				t.Error(e)
			}

			if strings.Join(req.AddLabelIds, ",") != "label" || strings.Join(req.RemoveLabelIds, ",") != "INBOX,UNREAD" {
				t.Errorf("post-send labels: %+v", req)
			}

			json.NewEncoder(w).Encode(&api.Thread{Id: "t3"})
		case strings.Contains(r.URL.Path, "/messages/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			json.NewEncoder(w).Encode(messages[id])
		default:
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: newStore(t), Endpoint: srv.URL + "/"}
	id := stage(t, s.Transfers, access(), "gmail.autoreply", []byte("Thanks from staged body"))
	out, e := s.AutoReply(context.Background(), access(), AutoReplyInput{Query: "is:unread", BodyUploadID: id, HTMLFromText: true, Subject: "Custom reply", ReplyTo: "replies@example.test", Label: "Handled", Archive: true, MarkRead: true})

	status, statusErr := s.Transfers.Status(t.Context(), id, access())
	if statusErr != nil || status.Status != "consumed" {
		t.Fatalf("staged body lifecycle: %+v %v", status, statusErr)
	}

	if e != nil {
		t.Fatal(e)
	}

	if len(out.Items) != 3 || out.Items[0].Reason != "automated_or_list_mail" || out.Items[1].Reason != "self_message" || out.Items[2].Action != "replied" || sends.Load() != 1 || modifies.Load() != 1 {
		t.Fatal(out, sends.Load(), modifies.Load())
	}
}
