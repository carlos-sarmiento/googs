package cmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/app"
)

func TestRemoteDraftUploadReadOnlyRefusesBeforeFileAccess(t *testing.T) {
	cmd := &GmailDraftsUploadCmd{Attach: []string{"/must-not-be-read/synthetic-fixture"}}
	err := runRemoteGmailDraftUpload(cmd, &RootFlags{Account: "personal", ReadOnly: true}, app.IO{})
	if err == nil || !strings.Contains(err.Error(), "--readonly") {
		t.Fatalf("expected readonly refusal before file validation, got %v", err)
	}
}

func remoteUploadStrings(values ...string) []*string {
	out := make([]*string, len(values))
	for i := range values {
		out[i] = &values[i]
	}
	return out
}

func TestRemoteDraftUploadRequestBuild(t *testing.T) {
	files := map[string][]byte{
		"/tmp/report.pdf": []byte("%PDF-1.7 fake"),
		"/tmp/notes.bin":  {0x00, 0x01, 0x02},
	}
	readFile := func(path string) ([]byte, error) {
		data, ok := files[path]
		if !ok {
			return nil, errors.New("not found")
		}
		return data, nil
	}
	create := &GmailDraftsUploadCmd{
		Attach:    []string{"/tmp/report.pdf", "/tmp/notes.bin"},
		Mode:      "append",
		RequestID: draftUploadRequestIDA,
		To:        remoteUploadStrings("alice@example.com")[0],
		Subject:   remoteUploadStrings("Report")[0],
		Body:      remoteUploadStrings("See attached.")[0],
	}
	request, err := buildRemoteDraftUploadRequest(create, readFile)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if request.RequestID != draftUploadRequestIDA || request.DraftID != "" || request.Mode != "append" {
		t.Fatalf("request identity: %+v", request)
	}
	if len(request.Attachments) != 2 {
		t.Fatalf("attachments: %+v", request.Attachments)
	}
	if request.Attachments[0].Filename != "report.pdf" || request.Attachments[0].MIMEType != "application/pdf" {
		t.Fatalf("first attachment: %+v", request.Attachments[0])
	}
	if decoded, _ := base64.StdEncoding.DecodeString(request.Attachments[0].DataB64); string(decoded) != "%PDF-1.7 fake" {
		t.Fatalf("attachment bytes mismatch")
	}
	if request.Attachments[1].MIMEType != "application/octet-stream" {
		t.Fatalf("unknown extension must default to octet-stream, got %q", request.Attachments[1].MIMEType)
	}

	// The wire payload always carries to/subject/body on create.
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"request_id", "mode", "to", "subject", "body", "attachments"} {
		if _, present := wire[key]; !present {
			t.Fatalf("create payload missing key %q: %s", key, payload)
		}
	}
	if _, present := wire["draft_id"]; present {
		t.Fatalf("create payload must not contain draft_id")
	}
	if _, present := wire["expected_revision"]; present {
		t.Fatalf("create payload must not contain expected_revision")
	}
}

func TestRemoteDraftUploadWireCreateEmptySubjectBody(t *testing.T) {
	readFile := func(string) ([]byte, error) { return nil, errors.New("no files") }
	cmd := &GmailDraftsUploadCmd{
		RequestID: draftUploadRequestIDA,
		To:        remoteUploadStrings("a@example.com")[0],
		Subject:   remoteUploadStrings("")[0],
		Body:      remoteUploadStrings("")[0],
	}
	request, err := buildRemoteDraftUploadRequest(cmd, readFile)
	if err != nil {
		t.Fatalf("explicit empty subject/body on create must be accepted: %v", err)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	subject, present := wire["subject"]
	if !present || subject != "" {
		t.Fatalf("empty subject key must be present on create: %s", payload)
	}
	body, present := wire["body"]
	if !present || body != "" {
		t.Fatalf("empty body key must be present on create: %s", payload)
	}
}

func TestRemoteDraftUploadWireUpdateOmitsComposeKeys(t *testing.T) {
	readFile := func(string) ([]byte, error) { return nil, errors.New("no files") }
	cmd := &GmailDraftsUploadCmd{
		DraftID:          "r-draft-1",
		Mode:             "clear",
		RequestID:        draftUploadRequestIDA,
		ExpectedRevision: sha256Hex([]byte("current")),
	}
	request, err := buildRemoteDraftUploadRequest(cmd, readFile)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var wire map[string]any
	if err = json.Unmarshal(payload, &wire); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"to", "subject", "body"} {
		if _, present := wire[key]; present {
			t.Fatalf("update payload must not contain %q: %s", key, payload)
		}
	}
	for _, key := range []string{"request_id", "mode", "draft_id", "expected_revision", "attachments"} {
		if _, present := wire[key]; !present {
			t.Fatalf("update payload missing key %q: %s", key, payload)
		}
	}
}

func TestRemoteDraftUploadRejectsComposeFlagsOnUpdate(t *testing.T) {
	readFile := func(string) ([]byte, error) { return nil, errors.New("no files") }
	cmd := &GmailDraftsUploadCmd{
		DraftID:          "r-draft-1",
		RequestID:        draftUploadRequestIDA,
		ExpectedRevision: sha256Hex([]byte("current")),
		Subject:          remoteUploadStrings("")[0], // explicitly passed but empty
	}
	if _, err := buildRemoteDraftUploadRequest(cmd, readFile); err == nil || !strings.Contains(err.Error(), "cannot be used when updating") {
		t.Fatalf("explicit empty --subject on update must be rejected, got %v", err)
	}
}

func TestRemoteDraftUploadCreateRequiresComposeFlags(t *testing.T) {
	readFile := func(string) ([]byte, error) { return nil, errors.New("no files") }
	cmd := &GmailDraftsUploadCmd{RequestID: draftUploadRequestIDA, To: remoteUploadStrings("a@b")[0]}
	if _, err := buildRemoteDraftUploadRequest(cmd, readFile); err == nil || !strings.Contains(err.Error(), "requires --to, --subject, and --body") {
		t.Fatalf("missing compose flags on create must be rejected, got %v", err)
	}
}

func TestRemoteDraftUploadDuplicateBasename(t *testing.T) {
	readFile := func(string) ([]byte, error) { return []byte("x"), nil }
	cmd := &GmailDraftsUploadCmd{
		Attach:    []string{"/tmp/a/report.pdf", "/var/b/report.pdf"},
		RequestID: draftUploadRequestIDA,
		To:        remoteUploadStrings("a@b")[0],
		Subject:   remoteUploadStrings("s")[0],
		Body:      remoteUploadStrings("b")[0],
	}
	if _, err := buildRemoteDraftUploadRequest(cmd, readFile); err == nil || !strings.Contains(err.Error(), "repeats a filename") {
		t.Fatalf("duplicate basenames must be rejected, got %v", err)
	}
}

func TestRemoteDraftUploadOversizeLocalFile(t *testing.T) {
	readFile := func(string) ([]byte, error) { return make([]byte, draftUploadMaxFileBytes+1), nil }
	cmd := &GmailDraftsUploadCmd{
		Attach:    []string{"/tmp/big.bin"},
		RequestID: draftUploadRequestIDA,
		To:        remoteUploadStrings("a@b")[0],
		Subject:   remoteUploadStrings("s")[0],
		Body:      remoteUploadStrings("b")[0],
	}
	if _, err := buildRemoteDraftUploadRequest(cmd, readFile); err == nil || !strings.Contains(err.Error(), "5 MiB") {
		t.Fatalf("oversize file must be rejected, got %v", err)
	}
}

func TestRemoteDraftUploadTooManyFiles(t *testing.T) {
	readFile := func(string) ([]byte, error) { return []byte("x"), nil }
	cmd := &GmailDraftsUploadCmd{
		RequestID: draftUploadRequestIDA,
		To:        remoteUploadStrings("a@b")[0],
		Subject:   remoteUploadStrings("s")[0],
		Body:      remoteUploadStrings("b")[0],
	}
	for i := 0; i < draftUploadMaxFiles+1; i++ {
		cmd.Attach = append(cmd.Attach, "/tmp/"+strings.Repeat("a", i+1)+".bin")
	}
	if _, err := buildRemoteDraftUploadRequest(cmd, readFile); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("17 files must be rejected, got %v", err)
	}
}

func TestRemoteDraftUploadMissingRequestID(t *testing.T) {
	readFile := func(string) ([]byte, error) { return []byte("x"), nil }
	cmd := &GmailDraftsUploadCmd{
		To:      remoteUploadStrings("a@b")[0],
		Subject: remoteUploadStrings("s")[0],
		Body:    remoteUploadStrings("b")[0],
	}
	if _, err := buildRemoteDraftUploadRequest(cmd, readFile); err == nil || !strings.Contains(err.Error(), "request_id") {
		t.Fatalf("missing request id must be rejected, got %v", err)
	}
}

func TestRemoteDraftUploadAccountValidation(t *testing.T) {
	cmd := &GmailDraftsUploadCmd{RequestID: draftUploadRequestIDA}
	for _, account := range []string{"", "auto", "someone@gmail.com"} {
		flags := &RootFlags{Account: account}
		runtimeIO := app.IO{Out: io.Discard, Err: io.Discard}
		if err := runRemoteGmailDraftUpload(cmd, flags, runtimeIO); err == nil || !strings.Contains(err.Error(), "bridge alias") {
			t.Fatalf("account %q must be rejected, got %v", account, err)
		}
	}
}

func TestRemoteDraftUploadNormalGogRunFails(t *testing.T) {
	cmd := &GmailDraftsUploadCmd{RequestID: draftUploadRequestIDA}
	err := cmd.Run(context.Background(), &RootFlags{})
	if err == nil || !strings.Contains(err.Error(), "gog-remote") {
		t.Fatalf("plain gog must direct to gog-remote, got %v", err)
	}
}

func TestRemoteDraftUploadLocalReadBounds(t *testing.T) {
	dir := t.TempDir()

	regular := filepath.Join(dir, "ok.txt")
	if err := os.WriteFile(regular, []byte("hello"), 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	data, err := readUploadLocalFileBounded(regular)
	if err != nil || string(data) != "hello" {
		t.Fatalf("regular read: %v %q", err, data)
	}

	if _, err = readUploadLocalFileBounded(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("directory must be rejected fast, got %v", err)
	}

	missing := filepath.Join(dir, "missing.txt")
	if _, err = readUploadLocalFileBounded(missing); err == nil || !strings.Contains(err.Error(), "not readable") {
		t.Fatalf("missing file must be rejected, got %v", err)
	}

	if runtime.GOOS != "windows" {
		fifo := filepath.Join(dir, "pipe.fifo")
		if err = syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		done := make(chan error, 1)
		go func() {
			_, readErr := readUploadLocalFileBounded(fifo)
			done <- readErr
		}()
		select {
		case readErr := <-done:
			if readErr == nil || !strings.Contains(readErr.Error(), "not a regular file") {
				t.Fatalf("fifo must be rejected, got %v", readErr)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("fifo read blocked; stat-before-open failed")
		}
	}
}
