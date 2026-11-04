package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/api/gmail/v1"
)

// draftUploadFakeState backs the fake Gmail HTTP API used by these tests.
type draftUploadFakeState struct {
	raw       []byte
	threadID  string
	creates   int
	updates   int
	getCalls  int
	sendCalls int
}

func draftUploadBodyRaw(r *http.Request) []byte {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	message, _ := body["message"].(map[string]any)
	encoded, _ := message["raw"].(string)
	raw, _ := base64.RawURLEncoding.DecodeString(encoded)
	return raw
}

func draftUploadFakeHandler(state *draftUploadFakeState) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case strings.Contains(path, "/settings/sendAs"):
			// Must come first: this path also contains "/send".
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sendAs": []map[string]any{{"sendAsEmail": "sender@example.com", "isDefault": true}},
			})
		case strings.Contains(path, "/send"):
			state.sendCalls++
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("{\"error\":{\"message\":\"send is forbidden in tests\"}}"))
		case r.Method == http.MethodPost && strings.HasSuffix(path, "/drafts"):
			state.creates++
			state.raw = draftUploadBodyRaw(r)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "r-draft-1",
				"message": map[string]any{"id": "m-1", "threadId": state.threadID},
			})
		case r.Method == http.MethodPut && strings.Contains(path, "/drafts/"):
			state.updates++
			state.raw = draftUploadBodyRaw(r)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "r-draft-1",
				"message": map[string]any{"id": "m-1", "threadId": state.threadID},
			})
		case r.Method == http.MethodGet && strings.Contains(path, "/drafts/"):
			state.getCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "r-draft-1",
				"message": map[string]any{
					"id":       "m-1",
					"threadId": state.threadID,
					"raw":      base64.RawURLEncoding.EncodeToString(state.raw),
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("{\"error\":{\"message\":\"unexpected request\"}}"))
		}
	}
}

func newDraftUploadSvc(t *testing.T, state *draftUploadFakeState) (*gmail.Service, func()) {
	t.Helper()
	return newGmailServiceForTest(t, draftUploadFakeHandler(state))
}

const draftUploadRequestIDA = "11111111-2222-3333-4444-555555555555"
const draftUploadRequestIDB = "66666666-7777-4888-8999-000000000000"

func draftUploadB64(data []byte) string { return base64.StdEncoding.EncodeToString(data) }

func draftUploadBodyPart() []byte {
	return []byte("Content-Type: text/plain; charset=\"utf-8\"\r\nContent-Transfer-Encoding: 7bit\r\n\r\nbody text\r\n")
}

func draftUploadMixedFixture(boundary string, parts ...[]byte) []byte {
	var out bytes.Buffer
	out.WriteString("From: sender@example.com\r\nTo: rcpt@example.com\r\nCc: carbon@example.com\r\nBcc: blind@example.com\r\n")
	out.WriteString("Subject: fixture\r\nDate: Mon, 29 Sep 2026 10:00:00 -0500\r\nMessage-ID: <fixture@example.com>\r\n")
	out.WriteString("In-Reply-To: <parent@example.com>\r\nReferences: <parent@example.com>\r\nMIME-Version: 1.0\r\n")
	out.WriteString("Content-Type: multipart/mixed; boundary=\"" + boundary + "\"\r\n\r\n")
	for _, part := range parts {
		out.WriteString("--" + boundary + "\r\n")
		out.Write(part)
	}
	out.WriteString("--" + boundary + "--\r\n")
	return out.Bytes()
}

func draftUploadFirstPartContent(t *testing.T, raw []byte) []byte {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read message: %v", err)
	}
	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") {
		t.Fatalf("expected multipart content, got %q (%v)", mediaType, err)
	}
	reader := multipart.NewReader(msg.Body, params["boundary"])
	part, err := reader.NextPart()
	if err != nil {
		t.Fatalf("first part: %v", err)
	}
	content, err := io.ReadAll(part)
	if err != nil {
		t.Fatalf("read first part: %v", err)
	}
	return content
}

func draftUploadMetadataByName(t *testing.T, raw []byte) map[string]draftUploadAttachmentResult {
	t.Helper()
	metadata, err := collectUploadAttachmentMetadata(raw)
	if err != nil {
		t.Fatalf("collect metadata: %v", err)
	}
	out := make(map[string]draftUploadAttachmentResult, len(metadata))
	for _, att := range metadata {
		out[att.Filename] = att
	}
	return out
}

func TestDraftUploadCreateAppendPreserves(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()

	png := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	created, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID: draftUploadRequestIDA,
		To:        "alice@example.com, bob@example.com",
		Subject:   "Quarterly report",
		Body:      "See attached.\r\nSecond line.",
		Attachments: []draftUploadAttachmentInput{
			{Filename: "chart.png", MIMEType: "image/png", DataB64: draftUploadB64(png)},
		},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if state.creates != 1 || state.sendCalls != 0 {
		t.Fatalf("creates=%d send=%d", state.creates, state.sendCalls)
	}
	if created.DraftID != "r-draft-1" {
		t.Fatalf("draft id %q", created.DraftID)
	}
	if created.Revision != sha256Hex(state.raw) {
		t.Fatalf("create revision must hash the stored bytes")
	}
	createdRaw := append([]byte(nil), state.raw...)
	meta := draftUploadMetadataByName(t, createdRaw)
	if att, ok := meta["chart.png"]; !ok || att.Size != len(png) || att.SHA256 != sha256Hex(png) || att.MIMEType != "image/png" {
		t.Fatalf("chart.png metadata: %+v", meta)
	}

	updated, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID:        draftUploadRequestIDB,
		DraftID:          created.DraftID,
		ExpectedRevision: created.Revision,
		Mode:             "append",
		Attachments: []draftUploadAttachmentInput{
			{Filename: "notes.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("plain notes"))},
		},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if state.updates != 1 || state.sendCalls != 0 {
		t.Fatalf("updates=%d send=%d", state.updates, state.sendCalls)
	}
	if updated.Revision == created.Revision || updated.Revision != sha256Hex(state.raw) {
		t.Fatalf("revision must change and hash the stored bytes")
	}

	before, err := mail.ReadMessage(bytes.NewReader(createdRaw))
	if err != nil {
		t.Fatalf("parse created: %v", err)
	}
	after, err := mail.ReadMessage(bytes.NewReader(state.raw))
	if err != nil {
		t.Fatalf("parse updated: %v", err)
	}
	for _, header := range []string{"To", "Subject", "From", "Date", "Message-ID"} {
		if before.Header.Get(header) == "" || before.Header.Get(header) != after.Header.Get(header) {
			t.Fatalf("header %s changed: %q -> %q", header, before.Header.Get(header), after.Header.Get(header))
		}
	}
	meta = draftUploadMetadataByName(t, state.raw)
	if att, ok := meta["chart.png"]; !ok || att.SHA256 != sha256Hex(png) {
		t.Fatalf("chart.png not preserved byte-exact: %+v", meta)
	}
	if att, ok := meta["notes.txt"]; !ok || att.SHA256 != sha256Hex([]byte("plain notes")) {
		t.Fatalf("notes.txt missing: %+v", meta)
	}
	body := draftUploadFirstPartContent(t, state.raw)
	if !bytes.Contains(body, []byte("See attached.")) {
		t.Fatalf("body part lost content: %q", body)
	}
	if updated.AttachmentCount != 2 || updated.TotalBytes != len(png)+len("plain notes") {
		t.Fatalf("result totals: %+v", updated)
	}
}

func TestDraftUploadReplaceClear(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-9"}
	state.raw = draftUploadMixedFixture("mix42",
		draftUploadBodyPart(),
		buildUploadAttachmentPart("\r\n", "old.pdf", "application/pdf", []byte("%PDF-1.4 fake")),
		buildUploadAttachmentPart("\r\n", "old.csv", "text/csv", []byte("a,b\n1,2\n")),
	)
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()

	revision := sha256Hex(state.raw)
	replaced, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID:        draftUploadRequestIDA,
		DraftID:          "r-draft-1",
		ExpectedRevision: revision,
		Mode:             "replace",
		Attachments: []draftUploadAttachmentInput{
			{Filename: "new.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("brand new"))},
		},
	})
	if err != nil {
		t.Fatalf("replace: %v", err)
	}
	meta := draftUploadMetadataByName(t, state.raw)
	if len(meta) != 1 || meta["new.txt"].SHA256 != sha256Hex([]byte("brand new")) {
		t.Fatalf("replace metadata: %+v", meta)
	}
	if body := draftUploadFirstPartContent(t, state.raw); !bytes.Contains(body, []byte("body text")) {
		t.Fatalf("replace dropped the body: %q", body)
	}
	if headers, _, _, _ := splitUploadRawMessage(state.raw); !bytes.Contains(headers, []byte("References: <parent@example.com>")) {
		t.Fatalf("replace lost reply lineage headers")
	}

	cleared, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID:        draftUploadRequestIDB,
		DraftID:          "r-draft-1",
		ExpectedRevision: replaced.Revision,
		Mode:             "clear",
	})
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	meta = draftUploadMetadataByName(t, state.raw)
	if len(meta) != 0 || cleared.AttachmentCount != 0 || cleared.TotalBytes != 0 {
		t.Fatalf("clear left attachments: %+v", meta)
	}
	if body := draftUploadFirstPartContent(t, state.raw); !bytes.Contains(body, []byte("body text")) {
		t.Fatalf("clear dropped the body: %q", body)
	}
	if state.sendCalls != 0 {
		t.Fatalf("send endpoint was called")
	}
}

func TestDraftUploadValidationTable(t *testing.T) {
	validAttachment := draftUploadAttachmentInput{Filename: "a.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("x"))}
	base := func() *draftUploadRequest {
		return &draftUploadRequest{
			RequestID:   draftUploadRequestIDA,
			To:          "a@example.com",
			Subject:     "s",
			Body:        "b",
			Attachments: []draftUploadAttachmentInput{validAttachment},
		}
	}
	cases := []struct {
		name   string
		mutate func(*draftUploadRequest)
		want   string
	}{
		{"request id missing", func(r *draftUploadRequest) { r.RequestID = "" }, "request_id"},
		{"request id not uuid", func(r *draftUploadRequest) { r.RequestID = "not-a-uuid" }, "request_id"},
		{"mode invalid", func(r *draftUploadRequest) { r.Mode = "sideways" }, "mode"},
		{"create with expected revision", func(r *draftUploadRequest) { r.ExpectedRevision = strings.Repeat("a", 64) }, "expected_revision"},
		{"create without to", func(r *draftUploadRequest) { r.To = "" }, "to"},
		{"update with to", func(r *draftUploadRequest) { r.DraftID = "r-1"; r.ExpectedRevision = strings.Repeat("a", 64) }, "cannot be changed"},
		{"update revision short", func(r *draftUploadRequest) {
			r.DraftID = "r-1"
			r.To = ""
			r.Subject = ""
			r.Body = ""
			r.ExpectedRevision = "abcd"
		}, "expected_revision"},
		{"update revision uppercase", func(r *draftUploadRequest) {
			r.DraftID = "r-1"
			r.To = ""
			r.Subject = ""
			r.Body = ""
			r.ExpectedRevision = strings.Repeat("A", 64)
		}, "expected_revision"},
		{"unsafe filename slash", func(r *draftUploadRequest) { r.Attachments[0].Filename = "a/b.png" }, "unsafe filename"},
		{"unsafe filename traversal", func(r *draftUploadRequest) { r.Attachments[0].Filename = ".." }, "unsafe filename"},
		{"unsafe filename control", func(r *draftUploadRequest) { r.Attachments[0].Filename = "a\rb.png" }, "unsafe filename"},
		{"mime without slash", func(r *draftUploadRequest) { r.Attachments[0].MIMEType = "text" }, "MIME type"},
		{"mime with parameters", func(r *draftUploadRequest) { r.Attachments[0].MIMEType = "text/plain; charset=utf-8" }, "MIME type"},
		{"base64 invalid", func(r *draftUploadRequest) { r.Attachments[0].DataB64 = "!!!" }, "base64"},
		{"base64 non canonical", func(r *draftUploadRequest) { r.Attachments[0].DataB64 = "eA==" + "\n" }, "base64"},
		{"duplicate filename", func(r *draftUploadRequest) { r.Attachments = append(r.Attachments, validAttachment) }, "repeats a filename"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := base()
			tc.mutate(req)
			if _, _, err := validateDraftUploadRequest(req); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %v", tc.want, err)
			}
		})
	}

	t.Run("utf8 filename allowed", func(t *testing.T) {
		req := base()
		req.Attachments[0].Filename = "café.png"
		if _, _, err := validateDraftUploadRequest(req); err != nil {
			t.Fatalf("safe UTF-8 filename rejected: %v", err)
		}
	})
	t.Run("empty subject and body allowed on create", func(t *testing.T) {
		req := base()
		req.Subject = ""
		req.Body = ""
		if _, _, err := validateDraftUploadRequest(req); err != nil {
			t.Fatalf("empty subject/body rejected: %v", err)
		}
	})
	t.Run("rfc2045 mime tokens allowed", func(t *testing.T) {
		if !validUploadMIMEType("application/vnd.acme+json") || !validUploadMIMEType("text/x-{special}") {
			t.Fatalf("valid RFC 2045 tokens rejected")
		}
	})
	t.Run("too many files", func(t *testing.T) {
		req := base()
		req.Attachments = nil
		for i := 0; i < draftUploadMaxFiles+1; i++ {
			req.Attachments = append(req.Attachments, draftUploadAttachmentInput{
				Filename: strings.Repeat("a", i+1) + ".bin", MIMEType: "application/octet-stream", DataB64: draftUploadB64([]byte("x")),
			})
		}
		if _, _, err := validateDraftUploadRequest(req); err == nil || !strings.Contains(err.Error(), "at most") {
			t.Fatalf("expected file-count error, got %v", err)
		}
	})
	t.Run("file over 5 MiB", func(t *testing.T) {
		req := base()
		req.Attachments[0].DataB64 = draftUploadB64(make([]byte, draftUploadMaxFileBytes+1))
		if _, _, err := validateDraftUploadRequest(req); err == nil || !strings.Contains(err.Error(), "5 MiB") {
			t.Fatalf("expected per-file limit error, got %v", err)
		}
	})
	t.Run("aggregate over 10 MiB", func(t *testing.T) {
		req := base()
		req.Attachments = nil
		for i := 0; i < 3; i++ {
			req.Attachments = append(req.Attachments, draftUploadAttachmentInput{
				Filename: string(rune('a'+i)) + ".bin", MIMEType: "application/octet-stream",
				DataB64: draftUploadB64(make([]byte, 4<<20)),
			})
		}
		if _, _, err := validateDraftUploadRequest(req); err == nil || !strings.Contains(err.Error(), "10 MiB") {
			t.Fatalf("expected aggregate limit error, got %v", err)
		}
	})
}

func TestDraftUploadStaleRevisionLeavesUntouched(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	state.raw = draftUploadMixedFixture("mix7", draftUploadBodyPart(),
		buildUploadAttachmentPart("\r\n", "keep.bin", "application/octet-stream", []byte("keep me")))
	before := append([]byte(nil), state.raw...)
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()

	_, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID:        draftUploadRequestIDA,
		DraftID:          "r-draft-1",
		ExpectedRevision: sha256Hex([]byte("something else entirely")),
		Mode:             "append",
		Attachments:      []draftUploadAttachmentInput{{Filename: "n.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("n"))}},
	})
	if !errors.Is(err, errUploadRevisionMismatch) {
		t.Fatalf("expected revision mismatch, got %v", err)
	}
	if state.updates != 0 || !bytes.Equal(state.raw, before) {
		t.Fatalf("draft mutated despite stale revision")
	}
}

func TestDraftUploadMalformedExistingRejected(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	state.raw = []byte("garbage without any header and body separator")
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()
	_, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID:        draftUploadRequestIDA,
		DraftID:          "r-draft-1",
		ExpectedRevision: sha256Hex(state.raw),
		Mode:             "append",
		Attachments:      []draftUploadAttachmentInput{{Filename: "n.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("n"))}},
	})
	if !errors.Is(err, errUploadMalformed) {
		t.Fatalf("expected malformed error, got %v", err)
	}
	if state.updates != 0 {
		t.Fatalf("malformed draft was mutated")
	}
}

func TestDraftUploadEncodedMultipartRejected(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	state.raw = []byte("From: a@b\r\n\r\n")
	encoded := []byte("From: a@b\r\nContent-Type: multipart/mixed; boundary=\"x9\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString([]byte("--x9\r\n\r\nbody\r\n--x9--\r\n")))
	state.raw = encoded
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()
	_, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID:        draftUploadRequestIDA,
		DraftID:          "r-draft-1",
		ExpectedRevision: sha256Hex(encoded),
		Mode:             "append",
		Attachments:      []draftUploadAttachmentInput{{Filename: "n.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("n"))}},
	})
	if !errors.Is(err, errUploadMalformed) {
		t.Fatalf("expected malformed error for encoded multipart, got %v", err)
	}
	if state.updates != 0 {
		t.Fatalf("unsupported draft was mutated")
	}
}

func TestDraftUploadFinalLimitsPrewrite(t *testing.T) {
	newSvcWithRaw := func(t *testing.T, raw []byte) (*gmail.Service, func(), *draftUploadFakeState) {
		t.Helper()
		state := &draftUploadFakeState{threadID: "thread-1", raw: raw}
		svc, closeFn := newDraftUploadSvc(t, state)
		return svc, closeFn, state
	}

	t.Run("existing attachment over 5 MiB", func(t *testing.T) {
		raw := draftUploadMixedFixture("big1", draftUploadBodyPart(),
			buildUploadAttachmentPart("\r\n", "huge.bin", "application/octet-stream", make([]byte, (5<<20)+1)))
		svc, closeFn, state := newSvcWithRaw(t, raw)
		defer closeFn()
		_, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
			RequestID: draftUploadRequestIDA, DraftID: "r-draft-1", ExpectedRevision: sha256Hex(raw), Mode: "append",
			Attachments: []draftUploadAttachmentInput{{Filename: "n.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("n"))}},
		})
		if err == nil || !strings.Contains(err.Error(), "5 MiB") {
			t.Fatalf("expected per-file limit error, got %v", err)
		}
		if state.updates != 0 {
			t.Fatalf("oversized existing attachment was mutated")
		}
	})

	t.Run("existing 16 attachments plus one", func(t *testing.T) {
		parts := [][]byte{draftUploadBodyPart()}
		for i := 0; i < draftUploadMaxFiles; i++ {
			parts = append(parts, buildUploadAttachmentPart("\r\n", strings.Repeat("a", i+1)+".bin", "application/octet-stream", []byte("x")))
		}
		raw := draftUploadMixedFixture("many1", parts...)
		svc, closeFn, state := newSvcWithRaw(t, raw)
		defer closeFn()
		_, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
			RequestID: draftUploadRequestIDA, DraftID: "r-draft-1", ExpectedRevision: sha256Hex(raw), Mode: "append",
			Attachments: []draftUploadAttachmentInput{{Filename: "seventeen.bin", MIMEType: "application/octet-stream", DataB64: draftUploadB64([]byte("y"))}},
		})
		if err == nil || !strings.Contains(err.Error(), "16 attachment") {
			t.Fatalf("expected attachment-count error, got %v", err)
		}
		if state.updates != 0 {
			t.Fatalf("over-limit attachment set was mutated")
		}
	})

	t.Run("combined existing and new over 10 MiB", func(t *testing.T) {
		// Every file is under the 5 MiB per-file cap; only the final combined
		// total (4 + 4 + 4 MiB) crosses the 10 MiB aggregate limit.
		raw := draftUploadMixedFixture("agg1", draftUploadBodyPart(),
			buildUploadAttachmentPart("\r\n", "existing.bin", "application/octet-stream", make([]byte, 4<<20)))
		svc, closeFn, state := newSvcWithRaw(t, raw)
		defer closeFn()
		_, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
			RequestID: draftUploadRequestIDA, DraftID: "r-draft-1", ExpectedRevision: sha256Hex(raw), Mode: "append",
			Attachments: []draftUploadAttachmentInput{
				{Filename: "new-a.bin", MIMEType: "application/octet-stream", DataB64: draftUploadB64(make([]byte, 4<<20))},
				{Filename: "new-b.bin", MIMEType: "application/octet-stream", DataB64: draftUploadB64(make([]byte, 4<<20))},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "10 MiB") {
			t.Fatalf("expected aggregate error, got %v", err)
		}
		if state.updates != 0 {
			t.Fatalf("over-aggregate draft was mutated")
		}
	})
}

func TestDraftUploadSerializedLimit(t *testing.T) {
	// A large existing body (not an attachment, so the per-file and combined
	// attachment limits pass) plus one appended attachment crosses the 16 MiB
	// serialized message limit. The write must still be rejected prewrite.
	state := &draftUploadFakeState{threadID: "thread-1"}
	bigBody := make([]byte, 15<<20)
	for i := range bigBody {
		bigBody[i] = 'x'
	}
	state.raw = []byte("From: sender@example.com\r\nTo: rcpt@example.com\r\nSubject: huge\r\n" +
		"Content-Type: text/plain; charset=\"utf-8\"\r\nContent-Transfer-Encoding: 7bit\r\n\r\n" + string(bigBody))
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()
	_, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID: draftUploadRequestIDA, DraftID: "r-draft-1", ExpectedRevision: sha256Hex(state.raw), Mode: "append",
		Attachments: []draftUploadAttachmentInput{{Filename: "new.bin", MIMEType: "application/octet-stream", DataB64: draftUploadB64(make([]byte, 1<<20))}},
	})
	if err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("expected serialized limit error, got %v", err)
	}
	if state.updates != 0 {
		t.Fatalf("over-limit draft was mutated")
	}
}

func TestDraftUploadRevisionFromStored(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	handler := draftUploadFakeHandler(state)
	normalizing := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || (r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/drafts")) {
			handler(w, r)
			// Simulate Gmail normalizing line endings while storing.
			state.raw = bytes.ReplaceAll(state.raw, []byte("\r\n"), []byte("\n"))
			return
		}
		handler(w, r)
	}
	svc, closeFn := newGmailServiceForTest(t, normalizing)
	defer closeFn()

	result, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID: draftUploadRequestIDA,
		To:        "a@example.com", Subject: "s", Body: "b",
		Attachments: []draftUploadAttachmentInput{{Filename: "a.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("x"))}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if bytes.Contains(state.raw, []byte("\r\n")) {
		t.Fatalf("fixture did not normalize")
	}
	if result.Revision != sha256Hex(state.raw) {
		t.Fatalf("revision must hash the normalized stored bytes")
	}
}

func TestDraftUploadAttachmentMetadata(t *testing.T) {
	content := []byte("report bytes\r\n") // trailing CRLF is content, not a delimiter
	state := &draftUploadFakeState{threadID: "thread-1"}
	state.raw = draftUploadMixedFixture("meta1", draftUploadBodyPart(),
		buildUploadAttachmentPart("\r\n", "report.txt", "text/plain", content))
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()

	report, err := fetchDraftUploadMetadataReport(context.Background(), svc, "r-draft-1")
	if err != nil {
		t.Fatalf("metadata: %v", err)
	}
	if report.DraftID != "r-draft-1" || report.Revision != sha256Hex(state.raw) {
		t.Fatalf("report identity: %+v", report)
	}
	if report.AttachmentCount != 1 || report.TotalBytes != len(content) {
		t.Fatalf("report totals: %+v", report)
	}
	att := report.Attachments[0]
	if att.Filename != "report.txt" || att.MIMEType != "text/plain" || att.Size != len(content) || att.SHA256 != sha256Hex(content) {
		t.Fatalf("attachment metadata: %+v", att)
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{"draft_id", "revision", "attachment_count", "total_bytes", "filename", "mime_type", "size", "sha256"} {
		if !bytes.Contains(encoded, []byte("\""+key+"\"")) {
			t.Fatalf("missing snake_case key %s in %s", key, encoded)
		}
	}
}

func TestDraftUploadWrapPreservesBodyEOL(t *testing.T) {
	bodies := []struct {
		name string
		eol  string
		body string
	}{
		{"crlf no trailing", "\r\n", "text"},
		{"crlf one trailing", "\r\n", "text\r\n"},
		{"crlf two trailing", "\r\n", "text\r\n\r\n"},
		{"lf no trailing", "\n", "text"},
		{"lf one trailing", "\n", "text\n"},
		{"lf two trailing", "\n", "text\n\n"},
		{"empty", "\r\n", ""},
	}
	for _, tc := range bodies {
		t.Run(tc.name, func(t *testing.T) {
			raw := "From: a@b" + tc.eol + "To: c@d" + tc.eol + "Subject: s" + tc.eol +
				"Content-Type: text/plain; charset=\"utf-8\"" + tc.eol +
				"Content-Transfer-Encoding: 7bit" + tc.eol + tc.eol + tc.body
			newPart := buildUploadAttachmentPart(tc.eol, "a.txt", "text/plain", []byte("data"))
			out, changed, err := transformDraftUploadMIME([]byte(raw), draftUploadModeAppend, [][]byte{newPart})
			if err != nil || !changed {
				t.Fatalf("transform: changed=%v err=%v", changed, err)
			}
			if got := draftUploadFirstPartContent(t, out); !bytes.Equal(got, []byte(tc.body)) {
				t.Fatalf("body not byte-exact: got %q want %q", got, tc.body)
			}
		})
	}
}

func TestDraftUploadMetadataTrimsOnlyDelimiterPrefix(t *testing.T) {
	sevenBitContent := []byte("plain attachment\r\n")
	binaryContent := []byte{0x00, 0x01, 0x02, 0x0d, 0x0a}

	t.Run("7bit part in multipart trims delimiter prefix", func(t *testing.T) {
		part := []byte("Content-Type: application/octet-stream; name=\"seven.bin\"\r\n" +
			"Content-Transfer-Encoding: 7bit\r\nContent-Disposition: attachment; filename=\"seven.bin\"\r\n\r\n" +
			string(sevenBitContent) + "\r\n") // delimiter-prefix CRLF follows the content
		raw := draftUploadMixedFixture("trim1", draftUploadBodyPart(), part)
		meta := draftUploadMetadataByName(t, raw)
		if att, ok := meta["seven.bin"]; !ok || att.SHA256 != sha256Hex(sevenBitContent) || att.Size != len(sevenBitContent) {
			t.Fatalf("7bit metadata wrong: %+v", meta)
		}
	})

	t.Run("root single attachment keeps terminal CRLF", func(t *testing.T) {
		raw := append([]byte("Content-Type: application/octet-stream; name=\"root.bin\"\r\n"+
			"Content-Transfer-Encoding: binary\r\nContent-Disposition: attachment; filename=\"root.bin\"\r\n\r\n"), binaryContent...)
		meta := draftUploadMetadataByName(t, raw)
		if att, ok := meta["root.bin"]; !ok || att.SHA256 != sha256Hex(binaryContent) || att.Size != len(binaryContent) {
			t.Fatalf("root attachment must keep its terminal CRLF: %+v", meta)
		}
	})

	t.Run("quoted printable attachment decodes exactly", func(t *testing.T) {
		qpBody := "line one=0D=0Aline two=3Dok\r\n"
		want := []byte("line one\r\nline two=ok")
		part := []byte("Content-Type: text/plain; name=\"qp.txt\"\r\n" +
			"Content-Transfer-Encoding: quoted-printable\r\nContent-Disposition: attachment; filename=\"qp.txt\"\r\n\r\n" + qpBody)
		raw := draftUploadMixedFixture("trim2", draftUploadBodyPart(), part)
		meta := draftUploadMetadataByName(t, raw)
		if att, ok := meta["qp.txt"]; !ok || att.SHA256 != sha256Hex(want) {
			t.Fatalf("qp metadata wrong: %+v", meta)
		}
	})

	t.Run("base64 attachment ending CRLF decodes exactly", func(t *testing.T) {
		content := []byte("some bytes\r\n")
		part := buildUploadAttachmentPart("\r\n", "b64.bin", "application/octet-stream", content)
		raw := draftUploadMixedFixture("trim3", draftUploadBodyPart(), part)
		meta := draftUploadMetadataByName(t, raw)
		if att, ok := meta["b64.bin"]; !ok || att.SHA256 != sha256Hex(content) {
			t.Fatalf("base64 metadata wrong: %+v", meta)
		}
	})
}

func TestDraftUploadSendAsForbiddenFallsBackToAccount(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	base := draftUploadFakeHandler(state)
	forbidden := func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/settings/sendAs") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("{\"error\":{\"code\":403,\"message\":\"insufficient scopes\"}}"))
			return
		}
		base(w, r)
	}
	svc, closeFn := newGmailServiceForTest(t, forbidden)
	defer closeFn()

	result, err := runGmailDraftUpload(context.Background(), svc, "pinned@example.com", &draftUploadRequest{
		RequestID: draftUploadRequestIDA,
		To:        "a@example.com", Subject: "s", Body: "b",
		Attachments: []draftUploadAttachmentInput{{Filename: "a.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("x"))}},
	})
	if err != nil {
		t.Fatalf("create must succeed without the settings read scope: %v", err)
	}
	msg, readErr := mail.ReadMessage(bytes.NewReader(state.raw))
	if readErr != nil {
		t.Fatalf("parse stored draft: %v", readErr)
	}
	if from := msg.Header.Get("From"); from != "pinned@example.com" {
		t.Fatalf("From must be pinned to the authenticated account, got %q", from)
	}
	if result.Revision != sha256Hex(state.raw) || state.sendCalls != 0 {
		t.Fatalf("unexpected state: %+v send=%d", result, state.sendCalls)
	}
}

// draftUploadNestedFixture builds three nesting levels: a root multipart/mixed
// holding a body and a multipart/related subtree (html + inline CID resource)
// that itself holds a deeper multipart/mixed with a note body and an explicit
// attachment. Filtering must propagate replacements out of both levels.
func draftUploadNestedFixture(eol string) []byte {
	var out bytes.Buffer
	write := func(parts ...string) {
		for _, part := range parts {
			out.WriteString(part)
		}
	}
	write("From: sender@example.com", eol, "To: rcpt@example.com", eol, "Subject: nested", eol,
		"Message-ID: <nested@example.com>", eol, "MIME-Version: 1.0", eol,
		"Content-Type: multipart/mixed; boundary=\"OUT\"", eol, eol)
	write("--OUT", eol)
	write("Content-Type: text/plain; charset=\"utf-8\"", eol, "Content-Transfer-Encoding: 7bit", eol, eol, "outer body", eol)
	write("--OUT", eol)
	write("Content-Type: multipart/related; boundary=\"IN\"", eol, eol)
	write("--IN", eol)
	write("Content-Type: text/html; charset=\"utf-8\"", eol, eol, "<p><img src=\"cid:logo1\"></p>", eol)
	write("--IN", eol)
	write("Content-Type: image/png; name=\"logo.png\"", eol,
		"Content-Transfer-Encoding: base64", eol,
		"Content-Disposition: inline; filename=\"logo.png\"", eol,
		"Content-ID: <logo1>", eol, eol, "aW1hZ2U=", eol)
	write("--IN", eol)
	write("Content-Type: multipart/mixed; boundary=\"DEEP\"", eol, eol)
	write("--DEEP", eol)
	write("Content-Type: text/plain; charset=\"utf-8\"", eol, eol, "deep note", eol)
	write("--DEEP", eol)
	write("Content-Type: text/plain; name=\"old.txt\"", eol,
		"Content-Transfer-Encoding: base64", eol,
		"Content-Disposition: attachment; filename=\"old.txt\"", eol, eol, "b2xk", eol)
	write("--DEEP--", eol)
	write("--IN--", eol)
	write("--OUT--", eol)
	return out.Bytes()
}

func TestDraftUploadNestedFilterPreservesContainer(t *testing.T) {
	for _, tc := range []struct{ name, eol string }{{"crlf", "\r\n"}, {"lf", "\n"}} {
		for _, mode := range []string{draftUploadModeClear, draftUploadModeReplace} {
			t.Run(tc.name+" "+mode, func(t *testing.T) {
				raw := draftUploadNestedFixture(tc.eol)
				var newParts [][]byte
				if mode == draftUploadModeReplace {
					newParts = [][]byte{buildUploadAttachmentPart(tc.eol, "fresh.txt", "text/plain", []byte("fresh"))}
				}
				out, changed, err := transformDraftUploadMIME(raw, mode, newParts)
				if err != nil {
					t.Fatalf("%s: %v", mode, err)
				}
				if !changed {
					t.Fatalf("%s: nested attachment was not removed (changed=false)", mode)
				}
				meta := draftUploadMetadataByName(t, out)
				if _, present := meta["old.txt"]; present {
					t.Fatalf("%s: old.txt must be removed from the nested container", mode)
				}
				if bytes.Contains(out, []byte("old.txt")) || bytes.Contains(out, []byte("b2xk")) {
					t.Fatalf("%s: old.txt part bytes survived the filter", mode)
				}
				// Inline CID resources are not explicit attachments and must be
				// neither removed nor reported in the attachment metadata.
				if _, present := meta["logo.png"]; present {
					t.Fatalf("%s: inline CID resource must not appear as an attachment", mode)
				}
				for _, kept := range []string{"cid:logo1", "aW1hZ2U=", "deep note", "outer body"} {
					if !bytes.Contains(out, []byte(kept)) {
						t.Fatalf("%s: kept content %q lost", mode, kept)
					}
				}
				headers, _, _, splitErr := splitUploadRawMessage(out)
				if splitErr != nil || !bytes.Contains(headers, []byte("Message-ID: <nested@example.com>")) {
					t.Fatalf("%s: headers lost: %v", mode, splitErr)
				}
				// Retained leaf parts must be byte-identical to the original
				// fixture across both reassembly levels.
				leafAt := func(raw []byte, path ...int) []byte {
					budget := draftUploadMaxParts
					node, nodeErr := parseUploadMimeNode(raw, 0, &budget)
					if nodeErr != nil {
						t.Fatalf("%s: leaf path parse: %v", mode, nodeErr)
					}
					for _, idx := range path {
						if !node.multipart || idx >= len(node.parts) {
							t.Fatalf("%s: leaf path %v missing", mode, path)
						}
						childBudget := draftUploadMaxParts
						node, nodeErr = parseUploadMimeNode(node.parts[idx], 1, &childBudget)
						if nodeErr != nil {
							t.Fatalf("%s: leaf path parse: %v", mode, nodeErr)
						}
					}
					return node.raw
				}
				for name, path := range map[string][]int{
					"outer body": {0}, "html body": {1, 0}, "inline CID": {1, 1}, "deep note": {1, 2, 0},
				} {
					if !bytes.Equal(leafAt(raw, path...), leafAt(out, path...)) {
						t.Fatalf("%s: retained part %q is not byte-exact", mode, name)
					}
				}
				// Three nesting levels must survive with the note body kept.
				budget := draftUploadMaxParts
				root, parseErr := parseUploadMimeNode(out, 0, &budget)
				if parseErr != nil || !root.multipart {
					t.Fatalf("%s: root reparse: %v", mode, parseErr)
				}
				wantRootParts := 2
				var innerContainer []byte
				for _, part := range root.parts {
					probe := draftUploadMaxParts
					child, childErr := parseUploadMimeNode(part, 1, &probe)
					if childErr == nil && child.multipart {
						innerContainer = part
					}
				}
				if mode == draftUploadModeReplace {
					wantRootParts = 3
					if _, present := meta["fresh.txt"]; !present {
						t.Fatalf("replace: new attachment missing from metadata")
					}
				}
				if len(root.parts) != wantRootParts {
					t.Fatalf("%s: root parts=%d want %d", mode, len(root.parts), wantRootParts)
				}
				if innerContainer == nil {
					t.Fatalf("%s: related subtree lost", mode)
				}
				innerBudget := draftUploadMaxParts
				inner, parseErr := parseUploadMimeNode(innerContainer, 1, &innerBudget)
				if parseErr != nil || !inner.multipart || len(inner.parts) != 3 {
					t.Fatalf("%s: inner subtree: parts=%d err=%v", mode, len(inner.parts), parseErr)
				}
				deepBudget := draftUploadMaxParts
				deep, parseErr := parseUploadMimeNode(inner.parts[2], 2, &deepBudget)
				if parseErr != nil || !deep.multipart || len(deep.parts) != 1 {
					t.Fatalf("%s: deep subtree: parts=%d err=%v", mode, len(deep.parts), parseErr)
				}
			})
		}
	}
}

func TestDraftUploadEpiloguePreserved(t *testing.T) {
	for _, tc := range []struct{ name, eol string }{{"crlf", "\r\n"}, {"lf", "\n"}} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			out.WriteString("From: sender@example.com" + tc.eol + "To: rcpt@example.com" + tc.eol + "Subject: epilogue" + tc.eol)
			out.WriteString("Content-Type: multipart/mixed; boundary=\"EPI\"" + tc.eol + tc.eol)
			out.WriteString("--EPI" + tc.eol)
			out.WriteString("Content-Type: text/plain" + tc.eol + tc.eol + "body" + tc.eol)
			out.WriteString("--EPI" + tc.eol)
			out.WriteString("Content-Type: application/octet-stream; name=\"old.bin\"" + tc.eol)
			out.WriteString("Content-Disposition: attachment; filename=\"old.bin\"" + tc.eol + tc.eol + "old" + tc.eol)
			out.WriteString("--EPI--" + tc.eol)
			out.WriteString("Epilogue content must survive" + tc.eol)
			raw := out.Bytes()

			for _, mode := range []string{draftUploadModeAppend, draftUploadModeReplace, draftUploadModeClear} {
				var newParts [][]byte
				if mode != draftUploadModeClear {
					newParts = [][]byte{buildUploadAttachmentPart(tc.eol, "n.txt", "text/plain", []byte("n"))}
				}
				transformed, changed, err := transformDraftUploadMIME(raw, mode, newParts)
				if err != nil || !changed {
					t.Fatalf("mode %s: changed=%v err=%v", mode, changed, err)
				}
				// Byte-exact: the closer line, its terminator, and every
				// epilogue byte must survive unmodified.
				wantTail := []byte("--EPI--" + tc.eol + "Epilogue content must survive" + tc.eol)
				if !bytes.HasSuffix(transformed, wantTail) {
					t.Fatalf("mode %s: epilogue not byte-exact", mode)
				}
				if tc.name == "crlf" {
					// Independent parser: stdlib mime/multipart must accept the
					// reassembled message and see exactly the expected parts.
					msg, msgErr := mail.ReadMessage(bytes.NewReader(transformed))
					if msgErr != nil {
						t.Fatalf("mode %s stdlib header parse: %v", mode, msgErr)
					}
					_, params, mtErr := mime.ParseMediaType(msg.Header.Get("Content-Type"))
					if mtErr != nil {
						t.Fatalf("mode %s stdlib media type: %v", mode, mtErr)
					}
					reader := multipart.NewReader(msg.Body, params["boundary"])
					parts := 0
					for {
						part, nextErr := reader.NextPart()
						if errors.Is(nextErr, io.EOF) {
							break
						}
						if nextErr != nil {
							t.Fatalf("mode %s stdlib reparse: %v", mode, nextErr)
						}
						if _, readErr := io.ReadAll(part); readErr != nil {
							t.Fatalf("mode %s stdlib part read: %v", mode, readErr)
						}
						parts++
					}
					wantParts := map[string]int{draftUploadModeAppend: 3, draftUploadModeReplace: 2, draftUploadModeClear: 1}[mode]
					if parts != wantParts {
						t.Fatalf("mode %s: stdlib saw %d parts, want %d", mode, parts, wantParts)
					}
				}
			}

			// An epilogue without a trailing end-of-line must also survive
			// byte-exact.
			truncated := raw[:len(raw)-len(tc.eol)]
			for _, mode := range []string{draftUploadModeAppend, draftUploadModeClear} {
				var newParts [][]byte
				if mode != draftUploadModeClear {
					newParts = [][]byte{buildUploadAttachmentPart(tc.eol, "n.txt", "text/plain", []byte("n"))}
				}
				transformed, changed, err := transformDraftUploadMIME(truncated, mode, newParts)
				if err != nil || !changed {
					t.Fatalf("unterminated mode %s: changed=%v err=%v", mode, changed, err)
				}
				wantTail := []byte("--EPI--" + tc.eol + "Epilogue content must survive")
				if !bytes.HasSuffix(transformed, wantTail) {
					t.Fatalf("unterminated mode %s: epilogue not byte-exact", mode)
				}
			}
		})
	}
}

// draftUploadPaddedRawHandler wraps the fake so draft GET readbacks use PADDED
// base64url, matching live Gmail responses.
func draftUploadPaddedRawHandler(state *draftUploadFakeState) http.HandlerFunc {
	base := draftUploadFakeHandler(state)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/drafts/") {
			state.getCalls++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "r-draft-1",
				"message": map[string]any{
					"id":       "m-1",
					"threadId": state.threadID,
					"raw":      base64.URLEncoding.EncodeToString(state.raw),
				},
			})
			return
		}
		base(w, r)
	}
}

// draftUploadForcePadding appends inert epilogue bytes until the padded
// base64url form of raw ends with '=' so tests genuinely exercise padding.
func draftUploadForcePadding(t *testing.T, raw []byte) []byte {
	t.Helper()
	for i := 0; i < 3; i++ {
		if strings.HasSuffix(base64.URLEncoding.EncodeToString(raw), "=") {
			return raw
		}
		raw = append(raw, 'x')
	}
	t.Fatal("could not force a padded base64url fixture")
	return nil
}

func TestDraftUploadCreatePaddedReadback(t *testing.T) {
	for pad := 0; pad < 4; pad++ {
		state := &draftUploadFakeState{threadID: "thread-1"}
		svc, closeFn := newGmailServiceForTest(t, draftUploadPaddedRawHandler(state))
		result, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
			RequestID: draftUploadRequestIDA,
			To:        "a@example.com", Subject: "s", Body: strings.Repeat("b", pad),
			Attachments: []draftUploadAttachmentInput{{Filename: "a.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("x"))}},
		})
		closeFn()
		if state.creates == 0 {
			t.Fatalf("draft was not created")
		}
		if !strings.HasSuffix(base64.URLEncoding.EncodeToString(state.raw), "=") {
			continue // try a body length whose readback needs padding
		}
		if err != nil {
			t.Fatalf("padded create readback failed while the draft exists: %v", err)
		}
		if result.Revision != sha256Hex(state.raw) {
			t.Fatalf("revision mismatch after padded readback")
		}
		return
	}
	t.Fatal("could not force a padded create readback")
}

func TestDraftUploadUpdatePaddedReadback(t *testing.T) {
	raw := draftUploadForcePadding(t, draftUploadMixedFixture("pad1", draftUploadBodyPart(),
		buildUploadAttachmentPart("\r\n", "existing.bin", "application/octet-stream", []byte("existing"))))
	state := &draftUploadFakeState{raw: raw, threadID: "thread-1"}
	svc, closeFn := newGmailServiceForTest(t, draftUploadPaddedRawHandler(state))
	defer closeFn()
	result, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID: draftUploadRequestIDA, DraftID: "r-draft-1", ExpectedRevision: sha256Hex(raw), Mode: "append",
		Attachments: []draftUploadAttachmentInput{{Filename: "n.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("n"))}},
	})
	if err != nil {
		t.Fatalf("padded update readback failed: %v", err)
	}
	if state.updates != 1 || result.Revision != sha256Hex(state.raw) {
		t.Fatalf("update state wrong: updates=%d result=%+v", state.updates, result)
	}
	meta := draftUploadMetadataByName(t, state.raw)
	if _, ok := meta["existing.bin"]; !ok {
		t.Fatalf("existing attachment lost")
	}
	if _, ok := meta["n.txt"]; !ok {
		t.Fatalf("appended attachment missing")
	}
}

func TestDraftUploadAttachmentMetadataPaddedReadback(t *testing.T) {
	raw := draftUploadForcePadding(t, draftUploadMixedFixture("pad2", draftUploadBodyPart(),
		buildUploadAttachmentPart("\r\n", "m.txt", "text/plain", []byte("m"))))
	state := &draftUploadFakeState{raw: raw, threadID: "thread-1"}
	svc, closeFn := newGmailServiceForTest(t, draftUploadPaddedRawHandler(state))
	defer closeFn()
	report, err := fetchDraftUploadMetadataReport(context.Background(), svc, "r-draft-1")
	if err != nil {
		t.Fatalf("padded metadata readback failed: %v", err)
	}
	if report.Revision != sha256Hex(raw) || len(report.Attachments) != 1 || report.Attachments[0].Filename != "m.txt" {
		t.Fatalf("metadata wrong: %+v", report)
	}
}

func TestDraftUploadRawDecodeStrict(t *testing.T) {
	payload := []byte("draft payload bytes")
	rawForm := base64.RawURLEncoding.EncodeToString(payload)
	paddedForm := base64.URLEncoding.EncodeToString(payload)
	for name, encoded := range map[string]string{"unpadded": rawForm, "padded": paddedForm} {
		decoded, err := decodeDraftUploadRaw(encoded)
		if err != nil || !bytes.Equal(decoded, payload) {
			t.Fatalf("%s form rejected: %v", name, err)
		}
	}
	for name, encoded := range map[string]string{
		"standard alphabet":       base64.StdEncoding.EncodeToString([]byte{0xfb, 0xff, 0xfe, 0xfb}), // contains '+' and '/'
		"url-unsafe chars":        "+/+v+w==",
		"interior padding":        "QUJD=REVG",
		"truncated":               "A",
		"misplaced trailing":      "QUJ=RA==",
		"whitespace":              rawForm[:4] + " " + rawForm[4:],
		"carriage return":         rawForm[:4] + "\r" + rawForm[4:],
		"line feed":               rawForm[:4] + "\n" + rawForm[4:],
		"crlf pair":               rawForm[:4] + "\r\n" + rawForm[4:],
		"nonzero pad bits padded": "QR==", // canonical form is "QQ=="
		"nonzero pad bits raw":    "QR",   // canonical form is "QQ"
		"overpadded":              "QQ====",
	} {
		if decoded, err := decodeDraftUploadRaw(encoded); err == nil {
			t.Fatalf("%s must be rejected, decoded %q", name, decoded)
		}
	}
}

func TestDraftUploadNeverSends(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()
	if _, err := runGmailDraftUpload(context.Background(), svc, "sender@example.com", &draftUploadRequest{
		RequestID: draftUploadRequestIDA,
		To:        "a@example.com", Subject: "s", Body: "b",
		Attachments: []draftUploadAttachmentInput{{Filename: "a.txt", MIMEType: "text/plain", DataB64: draftUploadB64([]byte("x"))}},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if state.sendCalls != 0 {
		t.Fatalf("send endpoint was called %d times", state.sendCalls)
	}
}

func draftUploadMCPTextMetadata(t *testing.T, result *mcp.CallToolResult) map[string]any {
	t.Helper()
	if len(result.Content) != 1 {
		t.Fatalf("expected exactly one content block, got %d", len(result.Content))
	}
	text, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("content block type %T", result.Content[0])
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(text.Text), &metadata); err != nil {
		t.Fatalf("content text is not JSON: %v", err)
	}
	for _, forbidden := range []string{"stdout", "stderr", "exit_code", "tool", "service", "risk"} {
		if _, present := metadata[forbidden]; present {
			t.Fatalf("metadata contains envelope key %q", forbidden)
		}
	}
	return metadata
}

func TestDraftUploadMCPDirectContract(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()
	original := newDraftUploadGmailService
	newDraftUploadGmailService = func(context.Context, *RootFlags) (string, *gmail.Service, error) {
		return "sender@example.com", svc, nil
	}
	defer func() { newDraftUploadGmailService = original }()

	call := func(args map[string]any) *mcp.CallToolResult {
		req := mcp.CallToolRequest{}
		req.Params.Arguments = args
		result, err := runMCPGmailDraftUpload(context.Background(), req, &RootFlags{}, 30*time.Second)
		if err != nil {
			t.Fatalf("handler error: %v", err)
		}
		return result
	}

	t.Run("unknown field rejected", func(t *testing.T) {
		if result := call(map[string]any{"request_id": draftUploadRequestIDA, "unexpected": 1}); !result.IsError {
			t.Fatalf("unknown field must be rejected")
		}
	})
	t.Run("create missing body key rejected", func(t *testing.T) {
		if result := call(map[string]any{"request_id": draftUploadRequestIDA, "to": "a@b", "subject": "s"}); !result.IsError {
			t.Fatalf("missing body key must be rejected on create")
		}
	})
	t.Run("create with expected_revision rejected", func(t *testing.T) {
		if result := call(map[string]any{
			"request_id": draftUploadRequestIDA, "to": "a@b", "subject": "s", "body": "b", "expected_revision": "",
		}); !result.IsError {
			t.Fatalf("expected_revision on create must be rejected")
		}
	})
	t.Run("update with empty to key rejected", func(t *testing.T) {
		if result := call(map[string]any{
			"request_id": draftUploadRequestIDA, "draft_id": "r-draft-1", "expected_revision": sha256Hex([]byte("x")), "to": "",
		}); !result.IsError {
			t.Fatalf("explicit empty to on update must be rejected")
		}
	})

	t.Run("create success shape", func(t *testing.T) {
		result := call(map[string]any{
			"request_id": draftUploadRequestIDA,
			"to":         "a@example.com", "subject": "s", "body": "b",
			"attachments": []any{map[string]any{"filename": "a.txt", "mime_type": "text/plain", "data_b64": draftUploadB64([]byte("x"))}},
		})
		if result.IsError {
			t.Fatalf("create via MCP failed: %+v", result.Content)
		}
		metadata := draftUploadMCPTextMetadata(t, result)
		if metadata["draft_id"] != "r-draft-1" || metadata["revision"] != sha256Hex(state.raw) || metadata["mode"] != "append" {
			t.Fatalf("metadata: %+v", metadata)
		}
		attachments, ok := metadata["attachments"].([]any)
		if !ok || len(attachments) != 1 {
			t.Fatalf("attachments: %+v", metadata["attachments"])
		}
		first, _ := attachments[0].(map[string]any)
		if first["filename"] != "a.txt" || first["mime_type"] != "text/plain" || first["sha256"] != sha256Hex([]byte("x")) {
			t.Fatalf("attachment entry: %+v", first)
		}
		if structured, ok := result.StructuredContent.(map[string]any); !ok || structured["draft_id"] != "r-draft-1" {
			t.Fatalf("structured content must be the raw metadata: %+v", result.StructuredContent)
		}
		if state.sendCalls != 0 {
			t.Fatalf("send endpoint called")
		}
	})

	t.Run("error shape is generic", func(t *testing.T) {
		result := call(map[string]any{
			"request_id": draftUploadRequestIDA, "draft_id": "r-draft-1",
			"expected_revision": sha256Hex([]byte("stale")),
			"mode":              "append",
			"attachments":       []any{map[string]any{"filename": "n.txt", "mime_type": "text/plain", "data_b64": draftUploadB64([]byte("n"))}},
		})
		if !result.IsError {
			t.Fatalf("stale revision must fail")
		}
		if len(result.Content) != 1 {
			t.Fatalf("error result must carry exactly one text block")
		}
		text, _ := result.Content[0].(mcp.TextContent)
		if !strings.Contains(text.Text, "revision mismatch") {
			t.Fatalf("error text: %q", text.Text)
		}
	})
}

func TestDraftUploadMCPStdioTransport(t *testing.T) {
	state := &draftUploadFakeState{threadID: "thread-1"}
	svc, closeFn := newDraftUploadSvc(t, state)
	defer closeFn()
	original := newDraftUploadGmailService
	newDraftUploadGmailService = func(context.Context, *RootFlags) (string, *gmail.Service, error) {
		return "sender@example.com", svc, nil
	}
	defer func() { newDraftUploadGmailService = original }()

	mcpServer := server.NewMCPServer("gog-test", "0.0.1", server.WithToolCapabilities(false))
	tool := mcpGmailDraftUploadTool()
	mcpServer.AddTool(newMCPTool(tool), func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return tool.Direct(ctx, req, &RootFlags{}, 60*time.Second)
	})
	stdio := server.NewStdioServer(mcpServer)

	serverReader, clientWriter := io.Pipe()
	clientReader, serverWriter := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	go func() { _ = stdio.Listen(ctx, serverReader, serverWriter) }()

	writeRPC := func(v any) {
		t.Helper()
		payload, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal rpc: %v", err)
		}
		if _, err = clientWriter.Write(append(payload, '\n')); err != nil {
			t.Fatalf("write rpc: %v", err)
		}
	}
	reader := bufio.NewReader(clientReader)
	readRPC := func() map[string]any {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read rpc: %v", err)
		}
		var out map[string]any
		if err = json.Unmarshal(bytes.TrimSpace(line), &out); err != nil {
			t.Fatalf("response not json: %v (%d bytes)", err, len(line))
		}
		return out
	}

	writeRPC(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "transport-test", "version": "0"},
		},
	})
	if resp := readRPC(); resp["result"] == nil {
		t.Fatalf("initialize failed: %v", resp["error"])
	}
	writeRPC(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})

	// 2 x 4.5 MiB respects the 5 MiB per-file cap and still puts ~12 MiB of
	// base64 onto a single JSON-RPC line.
	largeA := make([]byte, 4608<<10)
	largeB := make([]byte, 4608<<10)
	for i := range largeA {
		largeA[i] = byte(i % 251)
		largeB[i] = byte((i * 7) % 253)
	}
	writeRPC(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{
			"name": "gmail_draft_upload",
			"arguments": map[string]any{
				"request_id": draftUploadRequestIDA,
				"to":         "a@example.com", "subject": "big", "body": "payload",
				"attachments": []any{
					map[string]any{"filename": "big-a.bin", "mime_type": "application/octet-stream", "data_b64": draftUploadB64(largeA)},
					map[string]any{"filename": "big-b.bin", "mime_type": "application/octet-stream", "data_b64": draftUploadB64(largeB)},
				},
			},
		},
	})
	resp := readRPC()
	if resp["error"] != nil {
		t.Fatalf("tools/call error: %v", resp["error"])
	}
	result, _ := resp["result"].(map[string]any)
	if isError, _ := result["isError"].(bool); isError {
		t.Fatalf("tool reported error: %v", result)
	}
	// The bridge consumes exactly one TextContent block whose JSON is the
	// top-level upload metadata; no command envelope is allowed.
	content, ok := result["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("expected exactly one content block: %v", result["content"])
	}
	block, _ := content[0].(map[string]any)
	if block["type"] != "text" {
		t.Fatalf("content block type: %v", block)
	}
	var metadata map[string]any
	if err := json.Unmarshal([]byte(block["text"].(string)), &metadata); err != nil {
		t.Fatalf("content text is not JSON: %v", err)
	}
	if metadata["draft_id"] != "r-draft-1" || metadata["revision"] != sha256Hex(state.raw) {
		t.Fatalf("wire metadata: %+v", metadata)
	}
	if _, present := metadata["attachments"].([]any); !present {
		t.Fatalf("wire metadata missing attachments: %+v", metadata)
	}
	for _, forbidden := range []string{"stdout", "stderr", "exit_code", "tool", "service", "risk"} {
		if _, present := metadata[forbidden]; present {
			t.Fatalf("wire metadata contains envelope key %q", forbidden)
		}
	}
	if state.creates != 1 || state.sendCalls != 0 {
		t.Fatalf("creates=%d send=%d", state.creates, state.sendCalls)
	}
	meta := draftUploadMetadataByName(t, state.raw)
	if att, ok := meta["big-a.bin"]; !ok || att.Size != len(largeA) || att.SHA256 != sha256Hex(largeA) {
		t.Fatalf("large attachment A not preserved through transport: %+v", meta)
	}
	if att, ok := meta["big-b.bin"]; !ok || att.Size != len(largeB) || att.SHA256 != sha256Hex(largeB) {
		t.Fatalf("large attachment B not preserved through transport: %+v", meta)
	}
}
