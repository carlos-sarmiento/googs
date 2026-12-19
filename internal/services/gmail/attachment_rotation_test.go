package gmail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func rotatingAttachments(t *testing.T) (*Service, func() int) {
	t.Helper()
	var mu sync.Mutex
	reads, serial := 0, 0
	issued := map[string]string{}
	data := []byte{0, 255, 1, 254}
	snapshot := func(id string) *api.Message {
		serial++
		token := fmt.Sprintf("rotating-%d", serial)
		issued[token] = id

		return &api.Message{Id: id, Payload: &api.MessagePart{Parts: []*api.MessagePart{
			{PartId: "1", Filename: "binary.dat", MimeType: "application/x-test", Body: &api.MessagePartBody{AttachmentId: token, Size: int64(len(data))}},
			{PartId: "2", Filename: "inline.dat", MimeType: "application/x-test", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString(data), Size: int64(len(data))}},
		}}}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/gmail/v1/users/me/")
		// Custom API endpoints can omit the Gmail service prefix.
		path = strings.TrimPrefix(path, "/users/me/")
		switch {
		case strings.Contains(path, "/attachments/"):
			parts := strings.Split(path, "/")
			if len(parts) != 4 || issued[parts[3]] != parts[1] || issued[parts[3]] == "" {
				http.Error(w, `{"error":{"code":404,"message":"foreign attachment"}}`, 404)
				return
			}

			json.NewEncoder(w).Encode(&api.MessagePartBody{Size: int64(len(data)), Data: base64.RawURLEncoding.EncodeToString(data)})
		case path == "messages/m" || path == "messages/other":
			reads++

			json.NewEncoder(w).Encode(snapshot(strings.TrimPrefix(path, "messages/")))
		case path == "drafts/d":
			json.NewEncoder(w).Encode(&api.Draft{Id: "d", Message: snapshot("m")})
		case path == "threads/t":
			json.NewEncoder(w).Encode(&api.Thread{Id: "t", Messages: []*api.Message{snapshot("m")}})
		default:
			t.Errorf("unexpected provider request %s", r.URL.Path)
			http.Error(w, "unexpected", 500)
		}
	}))
	t.Cleanup(srv.Close)

	return &Service{Accounts: testProvider{client: srv.Client()}, Transfers: newStore(t), Endpoint: srv.URL + "/"}, func() int { mu.Lock(); defer mu.Unlock(); return reads }
}

func assertAttachmentBytes(t *testing.T, s *Service, m transfers.Metadata) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for m.Status != "ready" {
		if m.Status == "failed" || time.Now().After(deadline) {
			t.Fatalf("transfer not ready: %+v", m)
		}

		time.Sleep(time.Millisecond)
		var err error

		m, err = s.Transfers.Status(t.Context(), m.ID, access())
		if err != nil {
			t.Fatal(err)
		}
	}

	f, _, err := s.Transfers.OpenDownload(t.Context(), m.ID, access())
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	f.Close()

	want := []byte{0, 255, 1, 254}
	if err != nil || !bytes.Equal(got, want) || m.Size != int64(len(want)) || m.SHA256 != sha256Hex(want) {
		t.Fatalf("bytes/hash mismatch: %x %+v %v", got, m, err)
	}

	if err := s.Transfers.Release(t.Context(), m.ID, access()); err != nil {
		t.Fatal(err)
	}
}

func TestRotatingProviderAttachmentIDsRemainDownloadableAndMessageBound(t *testing.T) {
	s, _ := rotatingAttachments(t)

	result, err := s.Get(context.Background(), access(), MessageInput{MessageID: "m", Format: "full"})
	if err != nil {
		t.Fatal(err)
	}
	id := result.Message.Attachments[0].ID

	second, err := s.Get(context.Background(), access(), MessageInput{MessageID: "m", Format: "full"})
	if err != nil {
		t.Fatal(err)
	}

	if id == second.Message.Attachments[0].ID {
		t.Fatal("fixture did not rotate IDs")
	}

	m, err := s.Attachment(context.Background(), access(), AttachmentInput{MessageID: "m", AttachmentID: id, Name: "saved.dat"})
	if err != nil {
		t.Fatal(err)
	}

	if m.Filename != "saved.dat" || m.MIMEType != "application/octet-stream" {
		t.Fatalf("unknown metadata must not be guessed: %+v", m)
	}

	assertAttachmentBytes(t, s, m)

	for _, in := range []AttachmentInput{{MessageID: "other", AttachmentID: id}, {MessageID: "m", AttachmentID: "unknown"}, {MessageID: "m", AttachmentID: "part:missing"}} {
		if _, err := s.Attachment(context.Background(), access(), in); err == nil || core.PublicError(err).Code != "not_found" {
			t.Fatalf("foreign/unknown attachment accepted: %v", err)
		}
	}

	for _, id := range []string{"part:1", "part:2"} {
		m, err := s.Attachment(context.Background(), access(), AttachmentInput{MessageID: "m", AttachmentID: id})
		if err != nil {
			t.Fatal(err)
		}

		if m.MIMEType != "application/x-test" || m.Filename == "attachment" {
			t.Fatalf("stable part lost metadata: %+v", m)
		}

		assertAttachmentBytes(t, s, m)
	}
}

func TestGroupedAttachmentDownloadsUseOriginalSnapshot(t *testing.T) {
	for _, kind := range []string{"draft", "thread", "thread_attachments"} {
		for _, indexed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/indexed=%v", kind, indexed), func(t *testing.T) {
				s, reads := rotatingAttachments(t)
				var items []Attachment

				switch kind {
				case "draft":
					out, err := s.GetDraft(context.Background(), access(), DraftInput{DraftID: "d", Download: true, UseIndexedAttachmentIDs: indexed})
					if err != nil {
						t.Fatal(err)
					}
					items = out.Message.Attachments
				case "thread":
					out, err := s.GetThread(context.Background(), access(), ThreadInput{ThreadID: "t", Download: true, UseIndexedAttachmentIDs: indexed})
					if err != nil {
						t.Fatal(err)
					}
					items = out.Messages[0].Attachments
				case "thread_attachments":
					out, err := s.ThreadAttachments(context.Background(), access(), ThreadAttachmentsInput{ThreadInput: ThreadInput{ThreadID: "t", Download: true, UseIndexedAttachmentIDs: indexed}})
					if err != nil {
						t.Fatal(err)
					}

					for _, item := range out.Items {
						a := item.Attachment
						a.Transfer = item.Transfer
						items = append(items, a)
					}
				}

				if len(items) != 2 {
					t.Fatalf("attachments: %+v", items)
				}

				for i, item := range items {
					if item.Transfer == nil || item.Transfer.Filename != item.Filename || item.Transfer.MIMEType != item.MIMEType {
						t.Fatalf("lost attachment metadata: %+v", item)
					}

					if indexed && item.ID != fmt.Sprint(i) {
						t.Fatalf("indexed output changed: %+v", item)
					}

					assertAttachmentBytes(t, s, *item.Transfer)
				}

				if reads() != 0 {
					t.Fatalf("grouped download refetched messages %d times", reads())
				}
			})
		}
	}
}

func TestDraftUploadModeSchemaEnumeratesAcceptedModes(t *testing.T) {
	r := registry.New()

	s := Service{}
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}
	d, _ := r.Get("gmail_draft_upload")

	var schema struct {
		Properties map[string]struct {
			Enum        []string `json:"enum"`
			Description string   `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(d.InputSchema, &schema); err != nil {
		t.Fatal(err)
	}

	mode := schema.Properties["mode"]
	if strings.Join(mode.Enum, "|") != "|append|replace|clear" || !strings.Contains(mode.Description, "append") {
		t.Fatalf("missing mode contract: %+v", mode)
	}
}
