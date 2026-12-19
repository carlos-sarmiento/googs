package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/gmail/v1"
)

func TestReplyMovesRecipientsQuotesInlineImagesAndPlacesSignature(t *testing.T) {
	for _, draft := range []bool{false, true} {
		t.Run(map[bool]string{false: "send", true: "draft"}[draft], func(t *testing.T) {
			a := access()
			store := newStore(t)

			operation := "gmail.reply-all"
			if draft {
				operation = "gmail.drafts.reply-all"
			}
			bodyID := stage(t, store, a, operation, []byte("Answer 😀"))
			sigID := stage(t, store, a, operation, []byte("<b>Signature</b>"))
			image := []byte{0, 255, 3}
			var written []byte
			original := &api.Message{Id: "original", ThreadId: "thread", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "Author <author@example.test>"}, {Name: "To", Value: "sender@example.test, Move <move@example.test>"}, {Name: "Cc", Value: "remove@example.test"}, {Name: "Subject", Value: "Question"}, {Name: "Message-ID", Value: "<original@example.test>"}}, Parts: []*api.MessagePart{{MimeType: "text/html", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte(`<p>Original</p><img src="cid:photo@example.test">`))}}, {MimeType: "image/png", Filename: "photo.png", Headers: []*api.MessagePartHeader{{Name: "Content-ID", Value: "<photo@example.test>"}}, Body: &api.MessagePartBody{AttachmentId: "image", Size: 3}}}}}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					if strings.Contains(r.URL.Path, "/attachments/") {
						json.NewEncoder(w).Encode(&api.MessagePartBody{Size: 3, Data: base64.RawURLEncoding.EncodeToString(image)})
						return
					}

					if strings.Contains(r.URL.Path, "/drafts/") {
						json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString(written)}})
						return
					}

					json.NewEncoder(w).Encode(original)

					return
				}

				if draft {
					var value api.Draft
					json.NewDecoder(r.Body).Decode(&value)
					written, _ = decode(value.Message.Raw)

					w.Write([]byte(`{"id":"draft"}`))
				} else {
					var value api.Message
					json.NewDecoder(r.Body).Decode(&value)
					written, _ = decode(value.Raw)

					w.Write([]byte(`{"id":"sent"}`))
				}
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

			_, e := s.reply(context.Background(), a, ReplyInput{MessageID: "original", BodyUploadID: bodyID, ComposeOptions: ComposeOptions{SignatureUploadID: sigID, HTMLFromText: true}, CC: "move@example.test", BCC: "Author <author@example.test>", Remove: []string{"Remove <remove@example.test>"}}, true, !draft)
			if e != nil {
				t.Fatal(e)
			}

			attachments, plain, rich, headers, e := draftComponents(written, false)
			if e != nil {
				t.Fatal(e)
			}

			if uploadHeaderValue(headers, "To") != "" || !strings.Contains(uploadHeaderValue(headers, "Cc"), "move@example.test") || !strings.Contains(uploadHeaderValue(headers, "Bcc"), "author@example.test") {
				t.Fatalf("recipients=%+v", headers)
			}

			if strings.Contains(string(written), "remove@example.test") || strings.Index(plain, "Signature") > strings.Index(plain, "Original") || !strings.Contains(rich, "cid:photo@example.test") {
				t.Fatalf("body=%q html=%q", plain, rich)
			}

			if len(attachments) != 1 || !attachments[0].Inline || attachments[0].ContentID != "photo@example.test" || !bytes.Equal(attachments[0].Data, image) {
				t.Fatal(attachments)
			}

			for _, id := range []string{bodyID, sigID} {
				m, _ := store.Status(t.Context(), id, a)
				if m.Status != "consumed" {
					t.Fatal(m)
				}
			}
		})
	}
}

func TestMissingQuotedInlineImagesRequireExplicitDraftPlaceholder(t *testing.T) {
	for _, policy := range []string{"error", "placeholder"} {
		t.Run(policy, func(t *testing.T) {
			writes := 0
			var raw []byte
			original := &api.Message{Id: "original", Payload: &api.MessagePart{MimeType: "text/html", Headers: []*api.MessagePartHeader{{Name: "From", Value: "author@example.test"}, {Name: "Subject", Value: "Question"}}, Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte(`<img src="cid:missing">`))}}}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					if strings.Contains(r.URL.Path, "/drafts/") {
						json.NewEncoder(w).Encode(&api.Draft{Id: "draft", Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString(raw)}})
					} else {
						json.NewEncoder(w).Encode(original)
					}

					return
				}

				writes++
				var d api.Draft
				json.NewDecoder(r.Body).Decode(&d)
				raw, _ = decode(d.Message.Raw)

				w.Write([]byte(`{"id":"draft"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

			_, e := s.reply(context.Background(), access(), ReplyInput{MessageID: "original", Body: "Answer", MissingInlineImages: policy}, false, false)
			if policy == "error" {
				if e == nil || writes != 0 {
					t.Fatal("missing image sent", e, writes)
				}
			} else {
				if e != nil {
					t.Fatal(e)
				}

				_, _, rich, _, e := draftComponents(raw, false)
				if e != nil || !strings.Contains(rich, "Missing inline image: missing") || strings.Contains(rich, "src=\"cid:") {
					t.Fatal(rich, e)
				}
			}
		})
	}
}

func TestReplyToOwnSentMessageUsesOriginalRecipients(t *testing.T) {
	lists, e := moveReplyRecipients([]string{"To <to@example.test>"}, []string{"Cc <cc@example.test>"}, "", "", "to@example.test", []string{"Cc <cc@example.test>"}, map[string]bool{"sender@example.test": true})
	if e != nil || len(lists[0]) != 0 || len(lists[1]) != 0 || len(lists[2]) != 1 {
		t.Fatal(lists, e)
	}
}

func TestComposeReplyAllAndQuoteContext(t *testing.T) {
	var written []byte
	original := &api.Message{Id: "original", ThreadId: "thread", Payload: &api.MessagePart{MimeType: "text/plain", Headers: []*api.MessagePartHeader{{Name: "From", Value: "author@example.test"}, {Name: "To", Value: "sender@example.test, peer@example.test"}, {Name: "Subject", Value: "Question"}, {Name: "Message-ID", Value: "<original@example.test>"}}, Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Original quoted body"))}}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			if r.URL.Query().Get("format") != "full" {
				t.Error("quote requires full source")
			}

			json.NewEncoder(w).Encode(original)

			return
		}
		var value api.Message
		json.NewDecoder(r.Body).Decode(&value)

		written, _ = decode(value.Raw)
		if value.ThreadId != "thread" {
			t.Error("thread lost")
		}

		w.Write([]byte(`{"id":"sent"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.Send(context.Background(), access(), ComposeInput{ReplyToMessageID: "original", ReplyAll: true, Quote: true, Body: "Answer", ComposeOptions: ComposeOptions{SignatureText: "Signature"}})
	if e != nil {
		t.Fatal(e)
	}

	_, plain, _, headers, e := draftComponents(written, false)
	if e != nil {
		t.Fatal(e)
	}

	if !strings.Contains(uploadHeaderValue(headers, "To"), "author@example.test") || !strings.Contains(uploadHeaderValue(headers, "To"), "peer@example.test") || strings.Contains(uploadHeaderValue(headers, "To"), "sender@example.test") || uploadHeaderValue(headers, "Subject") != "Re: Question" || uploadHeaderValue(headers, "In-Reply-To") != "<original@example.test>" {
		t.Fatal(headers)
	}

	if !strings.Contains(plain, "> Original quoted body") || strings.Index(plain, "Signature") > strings.Index(plain, "Original quoted body") {
		t.Fatal(plain)
	}
}

func TestForwardStagedNoteSignatureBeforeOriginalAndSkipAttachments(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(map[bool]string{false: "preserve", true: "skip"}[skip], func(t *testing.T) {
			a := access()
			store := newStore(t)
			note := stage(t, store, a, "gmail.forward", []byte("Note"))
			signature := stage(t, store, a, "gmail.forward", []byte("<b>Signature</b>"))
			var written []byte
			original := &api.Message{Id: "original", Payload: &api.MessagePart{Headers: []*api.MessagePartHeader{{Name: "From", Value: "author@example.test"}, {Name: "Subject", Value: "Original subject"}}, Parts: []*api.MessagePart{{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Original body"))}}, {Filename: "file.bin", MimeType: "application/octet-stream", Body: &api.MessagePartBody{Size: 3, Data: base64.RawURLEncoding.EncodeToString([]byte{0, 255, 3})}}}}}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					json.NewEncoder(w).Encode(original)
					return
				}
				var value api.Message
				json.NewDecoder(r.Body).Decode(&value)
				written, _ = decode(value.Raw)

				w.Write([]byte(`{"id":"sent"}`))
			}))
			defer srv.Close()
			s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}

			_, e := s.forward(context.Background(), a, ForwardInput{MessageID: "original", To: "to@example.test", NoteUploadID: note, ComposeOptions: ComposeOptions{SignatureUploadID: signature}, SkipAttachments: skip}, true)
			if e != nil {
				t.Fatal(e)
			}

			attachments, plain, _, headers, e := draftComponents(written, false)
			if e != nil {
				t.Fatal(e)
			}

			if !strings.Contains(plain, "Note") || !strings.Contains(plain, "Signature") || strings.Index(plain, "Signature") > strings.Index(plain, "Forwarded message") || uploadHeaderValue(headers, "Subject") != "Fwd: Original subject" {
				t.Fatal(plain, headers)
			}

			want := 1
			if skip {
				want = 0
			}

			if len(attachments) != want {
				t.Fatal(attachments)
			}

			for _, id := range []string{note, signature} {
				m, _ := store.Status(t.Context(), id, a)
				if m.Status != "consumed" {
					t.Fatal(m)
				}
			}
		})
	}
}

func TestComposeThreadReplyChoosesLatestMessage(t *testing.T) {
	var written []byte
	original := &api.Message{Id: "original", ThreadId: "thread", Payload: &api.MessagePart{MimeType: "text/plain", Headers: []*api.MessagePartHeader{{Name: "From", Value: "author@example.test"}, {Name: "To", Value: "sender@example.test, peer@example.test"}, {Name: "Subject", Value: "Question"}, {Name: "Message-ID", Value: "<original@example.test>"}}, Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Original quoted body"))}}}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" && strings.Contains(r.URL.Path, "/threads/") {
			json.NewEncoder(w).Encode(&api.Thread{Id: "thread", Messages: []*api.Message{{Id: "older", InternalDate: 1}, {Id: "original", InternalDate: 2}}})
			return
		}

		if r.Method == "GET" {
			if !strings.HasSuffix(r.URL.Path, "/messages/original") {
				t.Errorf("wrong latest message: %s", r.URL.Path)
			}

			if r.URL.Query().Get("format") != "full" {
				t.Error("quote requires full source")
			}

			json.NewEncoder(w).Encode(original)

			return
		}
		var value api.Message
		json.NewDecoder(r.Body).Decode(&value)

		written, _ = decode(value.Raw)
		if value.ThreadId != "thread" {
			t.Error("thread lost")
		}

		w.Write([]byte(`{"id":"sent"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	_, e := s.Send(context.Background(), access(), ComposeInput{ThreadID: "thread", ReplyAll: true, Quote: true, Body: "Answer", ComposeOptions: ComposeOptions{SignatureText: "Signature"}})
	if e != nil {
		t.Fatal(e)
	}

	_, plain, _, headers, e := draftComponents(written, false)
	if e != nil {
		t.Fatal(e)
	}

	if !strings.Contains(uploadHeaderValue(headers, "To"), "author@example.test") || !strings.Contains(uploadHeaderValue(headers, "To"), "peer@example.test") || strings.Contains(uploadHeaderValue(headers, "To"), "sender@example.test") || uploadHeaderValue(headers, "Subject") != "Re: Question" || uploadHeaderValue(headers, "In-Reply-To") != "<original@example.test>" {
		t.Fatal(headers)
	}

	if !strings.Contains(plain, "> Original quoted body") || strings.Index(plain, "Signature") > strings.Index(plain, "Original quoted body") {
		t.Fatal(plain)
	}
}
