package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/mailmime"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestReviewedSettingsOperationsAndExplicitClears(t *testing.T) {
	cases := []struct{ name, method, path, input, want, effect string }{
		{"sendas.list", "GET", "sendAs", ``, ``, "read"},
		{"sendas.get", "GET", "sendAs/a@example.test", `,"email":"a@example.test"`, ``, "read"},
		{"sendas.create", "POST", "sendAs", `,"email":"a@example.test","display_name":"Name","reply_to":"r@example.test","signature":"<b>Hi</b>","treat_as_alias":true`, `{"sendAsEmail":"a@example.test","displayName":"Name","replyToAddress":"r@example.test","signature":"<b>Hi</b>","treatAsAlias":true}`, "admin"},
		{"sendas.update", "PATCH", "sendAs/a@example.test", `,"email":"a@example.test","display_name":"","reply_to":"","signature":"","treat_as_alias":false,"make_default":false`, `{"sendAsEmail":"a@example.test","displayName":"","replyToAddress":"","signature":"","treatAsAlias":false,"isDefault":false}`, "admin"},
		{"sendas.delete", "DELETE", "sendAs/a@example.test", `,"email":"a@example.test"`, ``, "admin"},
		{"sendas.verify", "POST", "sendAs/a@example.test/verify", `,"email":"a@example.test"`, ``, "admin"},
		{"forwarding.list", "GET", "forwardingAddresses", ``, ``, "read"},
		{"forwarding.get", "GET", "forwardingAddresses/a@example.test", `,"email":"a@example.test"`, ``, "read"},
		{"forwarding.create", "POST", "forwardingAddresses", `,"email":"a@example.test"`, `{"forwardingEmail":"a@example.test"}`, "admin"},
		{"forwarding.delete", "DELETE", "forwardingAddresses/a@example.test", `,"email":"a@example.test"`, ``, "admin"},
		{"delegates.list", "GET", "delegates", ``, ``, "admin"},
		{"delegates.get", "GET", "delegates/a@example.test", `,"email":"a@example.test"`, ``, "admin"},
		{"delegates.add", "POST", "delegates", `,"email":"a@example.test"`, `{"delegateEmail":"a@example.test"}`, "admin"},
		{"delegates.remove", "DELETE", "delegates/a@example.test", `,"email":"a@example.test"`, ``, "admin"},
		{"filters.list", "GET", "filters", ``, ``, "read"},
		{"filters.get", "GET", "filters/f1", `,"filter_id":"f1"`, ``, "read"},
		{"filters.delete", "DELETE", "filters/f1", `,"filter_id":"f1"`, ``, "destructive"},
		{"autoforward.get", "GET", "autoForwarding", ``, ``, "read"},
		{"autoforward.update", "PUT", "autoForwarding", `,"enable":true,"email":"a@example.test","disposition":"archive"`, `{"enabled":true,"emailAddress":"a@example.test","disposition":"archive"}`, "admin"},
		{"autoforward.update", "PUT", "autoForwarding", `,"disable":true`, `{"enabled":false,"disposition":"leaveInInbox"}`, "admin"},
		{"vacation.get", "GET", "vacation", ``, ``, "read"},
	}
	for _, tc := range cases {
		t.Run(tc.name+tc.method, func(t *testing.T) {
			calls := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++

				if r.Method != tc.method || !strings.HasSuffix(r.URL.Path, "/users/me/settings/"+tc.path) {
					t.Errorf("%s %s", r.Method, r.URL)
				}

				if tc.want != "" {
					var got, want any
					json.NewDecoder(r.Body).Decode(&got)
					json.Unmarshal([]byte(tc.want), &want)

					if !reflect.DeepEqual(got, want) {
						t.Errorf("got=%#v want=%#v", got, want)
					}
				}

				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

			reg := registry.New()
			if e := s.Register(reg); e != nil {
				t.Fatal(e)
			}

			op, ok := reg.Get("gmail_settings_" + strings.ReplaceAll(tc.name, ".", "_"))
			if !ok || op.Effect != tc.effect {
				t.Fatal("missing or unsafe descriptor", tc.name)
			}

			input := `{"account":"p"` + tc.input
			if op.MutatesProvider {
				input += `,"request_id":"id"`
			}

			input += "}"
			if _, e := op.Invoke(context.Background(), access(), json.RawMessage(input)); e != nil {
				t.Fatal(e)
			}

			if calls != 1 {
				t.Fatal("incorrect provider calls", calls)
			}
		})
	}
}

func TestVacationPartialUpdatePreservesHTMLAndExplicitFalse(t *testing.T) {
	var got api.VacationSettings

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(`{"enableAutoReply":true,"responseSubject":"old","responseBodyHtml":"old HTML","restrictToContacts":true,"restrictToDomain":true,"startTime":"100","endTime":"200"}`))
			return
		}

		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}
	body := "<b>new HTML</b>"
	no := false

	_, e := s.UpdateVacation(context.Background(), access(), VacationInput{Body: &body, ContactsOnly: &no, Disable: true})
	if e != nil {
		t.Fatal(e)
	}

	if got.ResponseBodyHtml != body || got.ResponseBodyPlainText != "" || got.ResponseSubject != "old" || got.RestrictToContacts || !got.RestrictToDomain || got.EnableAutoReply || got.StartTime != 100 || got.EndTime != 200 {
		t.Fatalf("settings lost: %+v", got)
	}
}

func TestFilterCreationResolvesNamesAndAllActions(t *testing.T) {
	var got api.Filter

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(`{"labels":[{"id":"Label_1","name":"Work"},{"id":"Label_2","name":"Old"}]}`))
			return
		}

		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"id":"filter"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.CreateFilter(context.Background(), access(), FilterCreateInput{From: "from@example.test", To: "to@example.test", Subject: "Subject", Query: "has:attachment", HasAttachment: true, AddLabel: []string{"Work"}, RemoveLabel: []string{"Old"}, Archive: true, MarkRead: true, Star: true, Important: true, NeverSpam: true, Trash: true, Forward: "f@example.test"})
	if e != nil {
		t.Fatal(e)
	}

	if got.Criteria.From != "from@example.test" || got.Criteria.To != "to@example.test" || got.Criteria.Subject != "Subject" || got.Criteria.Query != "has:attachment" || !got.Criteria.HasAttachment {
		t.Fatal(got.Criteria)
	}

	if !reflect.DeepEqual(got.Action.AddLabelIds, []string{"Label_1", "STARRED", "IMPORTANT", "TRASH"}) || !reflect.DeepEqual(got.Action.RemoveLabelIds, []string{"Label_2", "INBOX", "UNREAD", "SPAM"}) || got.Action.Forward != "f@example.test" {
		t.Fatal(got.Action)
	}
}

func TestDraftUpdateOmittedAndExplicitEmptyFields(t *testing.T) {
	old, e := compose(access(), ComposeInput{To: "to@example.test", CC: "cc@example.test", Subject: "old subject", Body: "old body"}, nil, "", "")
	if e != nil {
		t.Fatal(e)
	}
	current := old

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "PUT" {
			var d api.Draft
			json.NewDecoder(r.Body).Decode(&d)
			current, _ = decode(d.Message.Raw)

			w.Write([]byte(`{"id":"draft"}`))

			return
		}

		json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString(current)}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if registerErr := s.Register(reg); registerErr != nil {
		t.Fatal(registerErr)
	}
	op, _ := reg.Get("gmail_draft_update")

	_, e = op.Invoke(context.Background(), access(), json.RawMessage(`{"account":"p","request_id":"id","draft_id":"draft","expected_revision":"`+sha256Hex(old)+`","cc":"","body":""}`))
	if e != nil {
		t.Fatal(e)
	}

	_, plain, rich, headers, e := draftComponents(current, false)
	if e != nil {
		t.Fatal(e)
	}

	if uploadHeaderValue(headers, "Subject") != "old subject" || uploadHeaderValue(headers, "To") != "to@example.test" || uploadHeaderValue(headers, "Cc") != "" || plain != "" || rich != "" {
		t.Fatalf("partial update failed headers=%+v plain=%q html=%q", headers, plain, rich)
	}
}

func TestStagedComposeRawBodySignatureAndAmbiguousFailure(t *testing.T) {
	for _, mode := range []string{"body", "raw", "failure"} {
		t.Run(mode, func(t *testing.T) {
			store := newStore(t)
			a := access()
			var received []byte

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var msg api.Message
				json.NewDecoder(r.Body).Decode(&msg)
				received, _ = decode(msg.Raw)

				w.Header().Set("Content-Type", "application/json")

				if mode == "failure" {
					w.WriteHeader(503)
					w.Write([]byte(`{"error":{"message":"uncertain"}}`))

					return
				}

				w.Write([]byte(`{"id":"sent"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
			in := ComposeInput{To: "to@example.test", Subject: "Subject"}
			ids := []string{}

			if mode == "raw" {
				raw := []byte("From: sender@example.test\r\nTo: to@example.test\r\nSubject: raw\r\n\r\nraw bytes\r\n") //nolint:dupword // "raw bytes" is the fixture text under test.
				id := stage(t, store, a, "gmail.send", raw)
				in = ComposeInput{RawUploadID: id}
				ids = append(ids, id)
			} else {
				body := stage(t, store, a, "gmail.send", []byte("staged 😀 body"))
				sig := stage(t, store, a, "gmail.send", []byte("<b>Signature</b>"))
				in.BodyUploadID = body
				in.SignatureUploadID = sig
				ids = append(ids, body, sig)
			}

			_, e := s.Send(context.Background(), a, in)
			if (e != nil) != (mode == "failure") {
				t.Fatal(e)
			}

			if len(received) == 0 {
				t.Fatal("message not sent")
			}

			if mode == "raw" && !strings.Contains(string(received), "raw bytes") {
				t.Fatal("raw message altered")
			}

			if mode == "body" {
				_, plain, _, _, e := draftComponents(received, false)
				if e != nil || !strings.Contains(plain, "staged 😀 body") || !strings.Contains(plain, "Signature") {
					t.Fatalf("body=%q error=%v", plain, e)
				}
			}

			for _, id := range ids {
				m, e := store.Status(t.Context(), id, a)

				want := "consumed"
				if mode == "failure" {
					want = "claimed"
				}

				if e != nil || m.Status != want {
					t.Fatal(m, e)
				}
			}
		})
	}
}

func TestReviewedLabelWorkflowResolvesNamesAndPreservesStyle(t *testing.T) {
	cases := []struct{ name, method, path, input, want string }{
		{"list", "GET", "/labels", "", ""},
		{"get", "GET", "/labels/Label_1", `,"label":"Work"`, ""},
		{"create", "POST", "/labels", `,"name":"New"`, `{"name":"New"}`},
		{"rename", "PATCH", "/labels/Label_1", `,"label":"Work","name":"Renamed"`, `{"name":"Renamed"}`},
		{"style", "PATCH", "/labels/Label_1", `,"label":"Work","background_color":"#ffffff","text_color":"#000000","label_list_visibility":"labelHide","message_list_visibility":"hide"`, `{"color":{"backgroundColor":"#ffffff","textColor":"#000000"},"labelListVisibility":"labelHide","messageListVisibility":"hide"}`},
		{"delete", "DELETE", "/labels/Label_1", `,"label":"Work"`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/labels") {
					if tc.name == "list" {
						called = true
					}

					w.Write([]byte(`{"labels":[{"id":"Label_1","name":"Work"}]}`))

					return
				}
				called = true

				if r.Method != tc.method || !strings.HasSuffix(r.URL.Path, tc.path) {
					t.Error(r.Method, r.URL)
				}

				if tc.want != "" {
					var got, want any
					json.NewDecoder(r.Body).Decode(&got)
					json.Unmarshal([]byte(tc.want), &want)

					if !reflect.DeepEqual(got, want) {
						t.Fatal(got, want)
					}
				}

				w.Write([]byte(`{"id":"Label_1"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

			reg := registry.New()
			if e := s.Register(reg); e != nil {
				t.Fatal(e)
			}
			op, _ := reg.Get("gmail_labels_" + tc.name)

			input := `{"account":"p"` + tc.input
			if op.MutatesProvider {
				input += `,"request_id":"id"`
			}

			input += "}"
			if _, e := op.Invoke(context.Background(), access(), json.RawMessage(input)); e != nil {
				t.Fatal(e)
			}

			if !called {
				t.Fatal("provider operation absent")
			}

			if (tc.name == "delete") != (op.Effect == "destructive") {
				t.Fatal("wrong destructive policy")
			}
		})
	}
}

func TestHistoryAndDraftListPaginationAndEmptyPolicy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Query().Get("maxResults") != "2" {
			t.Error("page size lost")
		}

		if r.URL.Query().Get("pageToken") == "empty" {
			w.Write([]byte(`{}`))
			return
		}

		next := ""
		if r.URL.Query().Get("pageToken") == "" {
			next = "p2"
		}

		if strings.HasSuffix(r.URL.Path, "/history") {
			if r.URL.Query().Get("startHistoryId") != "42" {
				t.Error("history cursor lost")
			}

			json.NewEncoder(w).Encode(&api.ListHistoryResponse{HistoryId: 44, NextPageToken: next, History: []*api.History{{Id: 43}}})
		} else {
			json.NewEncoder(w).Encode(&api.ListDraftsResponse{NextPageToken: next, Drafts: []*api.Draft{{Id: "draft"}}})
		}
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	drafts, e := s.ListDrafts(context.Background(), access(), ListInput{Max: 2, All: true})
	if e != nil || len(drafts.Items) != 2 || !drafts.Complete {
		t.Fatal(drafts, e)
	}

	history, e := s.History(context.Background(), access(), HistoryInput{ListInput: ListInput{Max: 2, All: true}, Since: "42"})
	if e != nil || len(history.Items) != 2 || history.HistoryID != 44 {
		t.Fatal(history, e)
	}

	if _, e = s.ListDrafts(context.Background(), access(), ListInput{Max: 2, Page: "empty", FailEmpty: true}); e == nil {
		t.Fatal("empty drafts accepted")
	}

	if _, e = s.History(context.Background(), access(), HistoryInput{ListInput: ListInput{Max: 2, Page: "empty", FailEmpty: true}, Since: "42"}); e == nil {
		t.Fatal("empty history accepted")
	}
}

func TestRawExportsRequestedAPIFormatWithoutMCPBytes(t *testing.T) {
	store := newStore(t)
	a := access()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("format") != "metadata" {
			t.Error("requested format overridden")
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"message","threadId":"thread","labelIds":["INBOX"],"payload":{"headers":[{"name":"Subject","value":"Exact"}]}}`))
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

	m, e := s.Raw(context.Background(), a, RawInput{MessageInput: MessageInput{MessageID: "message", Format: "metadata"}, Pretty: true})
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
			break
		}

		time.Sleep(time.Millisecond)
	}

	f, _, e := store.OpenDownload(t.Context(), m.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()

	data, e := io.ReadAll(f)
	if e != nil || !strings.Contains(string(data), "\n  ") {
		t.Fatal(string(data), e)
	}

	var out api.Message
	if e = json.Unmarshal(data, &out); e != nil || out.Id != "message" || out.LabelIds[0] != "INBOX" || out.Payload.Headers[0].Value != "Exact" {
		t.Fatal(out, e)
	}
}

func TestIndexedInlineAttachmentAndMessageControls(t *testing.T) {
	store := newStore(t)
	a := access()
	data := []byte{0, 255, 17}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/attachments/") {
			t.Fatal("inline attachment incorrectly fetched by attachment ID")
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(&api.Message{Id: "m", ThreadId: "t", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "X-Custom", Value: "custom"}, {Name: "Subject", Value: "Subject"}}, Parts: []*api.MessagePart{{PartId: "1", Filename: "inline.bin", MimeType: "application/octet-stream", Body: &api.MessagePartBody{Size: 3, Data: base64.RawURLEncoding.EncodeToString(data)}}}}})
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	no := false

	result, e := s.Get(context.Background(), a, MessageInput{MessageID: "m", Format: "full", Headers: []string{"X-Custom"}, SanitizeContent: &no, UseIndexedAttachmentIDs: true})
	if e != nil {
		t.Fatal(e)
	}

	if result.Message == nil || result.Message.Headers["X-Custom"] != "custom" || len(result.Message.Attachments) != 1 || result.Message.Attachments[0].ID != "0" {
		t.Fatal(result)
	}

	m, e := s.Attachment(context.Background(), a, AttachmentInput{MessageID: "m", AttachmentID: "0", UseIndexedAttachmentIDs: true, Name: "chosen.bin"})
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
			break
		}

		time.Sleep(time.Millisecond)
	}

	f, _, e := store.OpenDownload(t.Context(), m.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()

	got, e := io.ReadAll(f)
	if e != nil || !bytes.Equal(got, data) || m.Filename != "chosen.bin" {
		t.Fatal(got, m, e)
	}
}

func TestEmptySettingsUpdatesFailBeforeProvider(t *testing.T) {
	s := Service{}
	if _, e := s.UpdateSendAs(context.Background(), access(), SendAsInput{EmailMutation: EmailMutation{Email: "a@example.test"}}); e == nil {
		t.Fatal("empty alias update accepted")
	}

	if e := (VacationInput{}).Validate(); e == nil {
		t.Fatal("empty vacation update accepted")
	}

	if e := (FilterCreateInput{Query: "x", Forward: "a@example.test,b@example.test"}).Validate(); e == nil {
		t.Fatal("multiple forwarding recipients accepted")
	}
}

func TestThreadAndDraftDownloadsAreOwnedTransfers(t *testing.T) {
	store := newStore(t)
	a := access()
	data := []byte{0, 255, 7}
	message := &api.Message{Id: "message", ThreadId: "thread", Payload: &api.MessagePart{Parts: []*api.MessagePart{{PartId: "1", Filename: "photo.png", MimeType: "image/png", Body: &api.MessagePartBody{AttachmentId: "att", Size: 3}}}}}

	raw, e := compose(a, ComposeInput{To: "to@example.test", Subject: "Draft", Body: "Body"}, []mailmime.Attachment{{Filename: "photo.png", MIMEType: "image/png", Data: data, DataSet: true}}, "", "")
	if e != nil {
		t.Fatal(e)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.Contains(r.URL.Path, "/attachments/"):
			json.NewEncoder(w).Encode(&api.MessagePartBody{Size: 3, Data: base64.RawURLEncoding.EncodeToString(data)})
		case strings.Contains(r.URL.Path, "/threads/"):
			json.NewEncoder(w).Encode(&api.Thread{Id: "thread", Messages: []*api.Message{message}})
		case strings.Contains(r.URL.Path, "/drafts/"):
			if r.URL.Query().Get("format") == "raw" {
				json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString(raw)}})
			} else {
				json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: message})
			}
		default:
			json.NewEncoder(w).Encode(message)
		}
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

	thread, e := s.GetThread(context.Background(), a, ThreadInput{ThreadID: "thread", Full: true, Download: true, UseIndexedAttachmentIDs: true})
	if e != nil {
		t.Fatal(e)
	}

	draft, e := s.GetDraft(context.Background(), a, DraftInput{DraftID: "draft", Download: true, UseIndexedAttachmentIDs: true})
	if e != nil {
		t.Fatal(e)
	}

	list, e := s.ThreadAttachments(context.Background(), a, ThreadAttachmentsInput{ThreadInput: ThreadInput{ThreadID: "thread", Download: true, UseIndexedAttachmentIDs: true}})
	if e != nil {
		t.Fatal(e)
	}

	for _, attachment := range []Attachment{thread.Messages[0].Attachments[0], draft.Message.Attachments[0], list.Items[0].Attachment} {
		if attachment.ID != "0" {
			t.Fatal("index missing", attachment)
		}
	}

	downloads := []*transfers.Metadata{thread.Messages[0].Attachments[0].Transfer, draft.Message.Attachments[0].Transfer, list.Items[0].Transfer}
	for _, m := range downloads {
		if m == nil {
			t.Fatal("missing download")
		}

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			status, statusErr := store.Status(t.Context(), m.ID, a)
			if statusErr != nil {
				t.Fatal(statusErr)
			}

			if status.Status == "ready" {
				break
			}

			time.Sleep(time.Millisecond)
		}

		f, _, openDownloadErr := store.OpenDownload(t.Context(), m.ID, a)
		if openDownloadErr != nil {
			t.Fatal(openDownloadErr)
		}
		got, openDownloadErr := io.ReadAll(f)
		f.Close()

		if openDownloadErr != nil || !bytes.Equal(got, data) {
			t.Fatal(got, openDownloadErr)
		}
	}

	metadata, e := s.GetDraft(context.Background(), a, DraftInput{DraftID: "draft", AttachmentMetadata: true})
	if e != nil || metadata.Revision != sha256Hex(raw) || len(metadata.Attachments) != 1 || metadata.Attachments[0].SHA256 != sha256Hex(data) {
		t.Fatal(metadata, e)
	}
}

func TestReviewedMessageThreadAndDraftMutationRoutes(t *testing.T) {
	cases := []struct{ name, method, path, input, want, effect string }{
		{"gmail_batch_modify", "POST", "/messages/batchModify", `"message_ids":["m1","m2"],"add":["Work"],"remove":["Old"]`, `{"ids":["m1","m2"],"addLabelIds":["Label_1"],"removeLabelIds":["Label_2"]}`, "write"},
		{"gmail_messages_modify", "POST", "/messages/batchModify", `"message_ids":["m1"],"add":["Work"],"remove":["Old"]`, `{"ids":["m1"],"addLabelIds":["Label_1"],"removeLabelIds":["Label_2"]}`, "write"},
		{"gmail_thread_modify", "POST", "/threads/thread/modify", `"thread_id":"thread","add":["Work"],"remove":["Old"]`, `{"addLabelIds":["Label_1"],"removeLabelIds":["Label_2"]}`, "write"},
		{"gmail_batch_delete", "POST", "/messages/batchDelete", `"message_ids":["m1","m2"]`, `{"ids":["m1","m2"]}`, "destructive"},
		{"gmail_draft_delete", "DELETE", "/drafts/draft", `"draft_id":"draft"`, "", "destructive"},
		{"gmail_draft_send", "POST", "/drafts/send", `"draft_id":"draft"`, `{"id":"draft"}`, "send"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/labels") {
					w.Write([]byte(`{"labels":[{"id":"Label_1","name":"Work"},{"id":"Label_2","name":"Old"}]}`))
					return
				}

				calls++

				if r.Method != tc.method || !strings.HasSuffix(r.URL.Path, tc.path) {
					t.Error(r.Method, r.URL)
				}

				if tc.want != "" {
					var got, want any
					json.NewDecoder(r.Body).Decode(&got)
					json.Unmarshal([]byte(tc.want), &want)

					if !reflect.DeepEqual(got, want) {
						t.Fatal(got, want)
					}
				}

				w.Write([]byte(`{"id":"result"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

			reg := registry.New()
			if e := s.Register(reg); e != nil {
				t.Fatal(e)
			}

			op, _ := reg.Get(tc.name)
			if op.Effect != tc.effect {
				t.Fatal("effect mismatch")
			}

			_, e := op.Invoke(context.Background(), access(), json.RawMessage(`{"account":"p","request_id":"id",`+tc.input+`}`))
			if e != nil || calls != 1 {
				t.Fatal(calls, e)
			}
		})
	}
}

func TestMultipleThreadURLsPreserveAccountAndEscapeIDs(t *testing.T) {
	result, e := (&Service{}).URL(context.Background(), access(), URLInput{ThreadIDs: []string{"a", "b/c"}})
	if e != nil || len(result.URLs) != 2 || !strings.Contains(result.URLs[0], "authuser=sender%40example.test") || !strings.HasSuffix(result.URLs[1], "b%2Fc") {
		t.Fatal(result, e)
	}
}

func TestMultiThreadLabelsPreservePluralInputAndPartialOutcome(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "partial"}[fail], func(t *testing.T) {
			var paths []string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					w.Write([]byte(`{"labels":[{"id":"Label_1","name":"Work"}]}`))
					return
				}

				paths = append(paths, r.URL.Path)
				if fail && len(paths) == 2 {
					w.WriteHeader(503)
					w.Write([]byte(`{"error":{"message":"uncertain"}}`))

					return
				}

				w.Write([]byte(`{"id":"thread"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}
			out, e := s.ModifyThreads(context.Background(), access(), ThreadsModifyInput{ThreadIDs: []string{"first", "second"}, Add: []string{"Work"}})

			if len(paths) != 2 || !strings.HasSuffix(paths[0], "/first/modify") || !strings.HasSuffix(paths[1], "/second/modify") {
				t.Fatal(paths)
			}

			if fail {
				var before *core.BeforeEffectError
				if e == nil || out.Complete || len(out.Threads) != 1 || errors.As(e, &before) {
					t.Fatal(out, e)
				}
			} else if e != nil || !out.Complete || len(out.Threads) != 2 {
				t.Fatal(out, e)
			}
		})
	}
}

func TestImportStagedRFC822PreservesBytesLabelsAndOptions(t *testing.T) {
	store := newStore(t)
	a := access()
	raw := []byte("From: author@example.test\r\nTo: sender@example.test\r\nSubject: Imported\r\n\r\nOriginal body\r\n")
	id := stage(t, store, a, "gmail.import", raw)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(`{"labels":[{"id":"Label_1","name":"Work"}]}`))
			return
		}

		if !strings.HasSuffix(r.URL.Path, "/messages/import") || r.URL.Query().Get("internalDateSource") != "receivedTime" || r.URL.Query().Get("neverMarkSpam") != "true" || r.URL.Query().Get("processForCalendar") != "true" {
			t.Error(r.URL)
		}

		_, params, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if e != nil {
			t.Fatal(e)
		}
		reader := multipart.NewReader(r.Body, params["boundary"])

		metadata, e := reader.NextPart()
		if e != nil {
			t.Fatal(e)
		}
		var msg api.Message
		json.NewDecoder(metadata).Decode(&msg)

		if !reflect.DeepEqual(msg.LabelIds, []string{"Label_1"}) {
			t.Fatal(msg.LabelIds)
		}

		content, e := reader.NextPart()
		if e != nil {
			t.Fatal(e)
		}

		data, e := io.ReadAll(content)
		if e != nil || !bytes.Equal(data, raw) {
			t.Fatal(string(data), e)
		}

		w.Write([]byte(`{"id":"imported","labelIds":["Label_1"]}`))
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

	out, e := s.Import(context.Background(), a, ImportInput{UploadID: id, Labels: []string{"Work"}, InternalDateSource: "receivedTime", NeverMarkSpam: true, ProcessForCalendar: true})
	if e != nil || out.ID != "imported" {
		t.Fatal(out, e)
	}

	status, _ := store.Status(t.Context(), id, a)
	if status.Status != "consumed" {
		t.Fatal(status)
	}
}

func TestBulkMutationBoundsAndThreadArchive(t *testing.T) {
	for _, tc := range []struct {
		name, label string
		add, thread bool
	}{{"gmail_archive", "INBOX", false, false}, {"gmail_archive", "INBOX", false, true}, {"gmail_mark_read", "UNREAD", false, false}, {"gmail_unread", "UNREAD", true, false}, {"gmail_trash", "TRASH", true, false}} {
		t.Run(tc.name+map[bool]string{false: "messages", true: "threads"}[tc.thread], func(t *testing.T) {
			mutations := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					if r.URL.Query().Get("q") != "in:inbox" || r.URL.Query().Get("maxResults") != "1" {
						t.Error(r.URL)
					}

					if tc.thread {
						w.Write([]byte(`{"threads":[{"id":"thread"}],"nextPageToken":"next"}`))
					} else {
						w.Write([]byte(`{"messages":[{"id":"message"}],"nextPageToken":"next"}`))
					}

					return
				}

				mutations++
				var body api.BatchModifyMessagesRequest
				json.NewDecoder(r.Body).Decode(&body)

				if tc.add {
					if !reflect.DeepEqual(body.AddLabelIds, []string{tc.label}) {
						t.Fatal(body)
					}
				} else {
					if !reflect.DeepEqual(body.RemoveLabelIds, []string{tc.label}) {
						t.Fatal(body)
					}
				}

				if tc.thread && !strings.HasSuffix(r.URL.Path, "/threads/thread/modify") {
					t.Error(r.URL)
				}

				w.Write([]byte(`{"id":"thread"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

			reg := registry.New()
			if e := s.Register(reg); e != nil {
				t.Fatal(e)
			}
			op, _ := reg.Get(tc.name)

			input := `{"account":"p","request_id":"id","query":"in:inbox","max":1`
			if tc.thread {
				input += `,"thread":true`
			}
			input += "}"

			value, e := op.Invoke(context.Background(), access(), json.RawMessage(input))
			if e != nil || mutations != 1 {
				t.Fatal(e, mutations)
			}

			out := value.(map[string]any)
			if out["complete"] != false || out["next_page_token"] != "next" || out["modified"] != 1 {
				t.Fatal(out)
			}

			if (tc.name == "gmail_trash") != (op.Effect == "destructive") {
				t.Fatal("destructive policy mismatch")
			}
		})
	}
}

func TestAllStagedComposeOperationsAdvertiseUploadSupport(t *testing.T) {
	reg := registry.New()
	if e := (&Service{}).Register(reg); e != nil {
		t.Fatal(e)
	}

	for _, name := range []string{"gmail_send", "gmail_draft_create", "gmail_draft_update", "gmail_reply", "gmail_reply_all", "gmail_draft_reply", "gmail_drafts_reply_all", "gmail_forward", "gmail_drafts_forward", "gmail_autoreply"} {
		op, ok := reg.Get(name)
		if !ok || !op.AcceptsUpload {
			t.Errorf("staging unavailable for %s", name)
		}
	}
}
