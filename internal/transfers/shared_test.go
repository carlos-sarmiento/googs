package transfers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"
)

func sharedUploadFixture(t *testing.T) (*Store, core.Access, string, []byte) {
	t.Helper()
	s := openStore(t)
	r := registry.New()
	type input struct {
		registry.MutationInput
		DocumentID string `json:"document_id"`
		UploadID   string `json:"upload_id"`
	}
	if err := registry.Add(r, registry.Descriptor{ID: "docs.insert-image", Name: "docs_insert_image", Product: "docs", Effect: "write", AcceptsUpload: true}, func(context.Context, core.Access, input) (map[string]bool, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	a := owner()
	a.Account.Alias = "personal"
	a.Profile = "validation"
	a.TransferContext = context.Background()
	a.TransferOperation = "docs.insert-image"
	if err := s.EnableShared(r, map[string]core.Account{"personal": a.Account}, a.Profile, "gog"); err != nil {
		t.Fatal(err)
	}
	data := []byte("synthetic image bytes")
	raw := json.RawMessage(`{"arguments":{"account":"personal","request_id":"00112233-4455-4677-8899-aabbccddeeff","document_id":"doc-a","upload_id":null},"slot":"/upload_id"}`)
	op := s.shared.operations["googs.upload.docs.insert-image"]
	binding, err := op.Resolve(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	var preparedContext map[string]json.RawMessage
	if err := json.Unmarshal(raw, &preparedContext); err != nil {
		t.Fatal(err)
	}
	d, err := s.shared.store.ReserveUpload(sharedAccess(a), binding, ft.PrepareUpload{Operation: op.ID, Context: preparedContext, Filename: "image.png", MIMEType: "image/png", SizeBytes: int64(len(data)), SHA256: ft.Digest(data)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.shared.store.Receive(context.Background(), sharedAccess(a), d.TransferID, nil, ft.Digest(data), bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	a.TransferArguments = json.RawMessage(strings.Replace(string(raw[len(`{"arguments":`):strings.Index(string(raw), `,"slot":`)]), `"upload_id":null`, `"upload_id":"`+d.TransferID+`"`, 1))
	return s, a, d.TransferID, data
}
func TestSharedProviderDelegationUsesIndependentLiveScopedReaders(t *testing.T) {
	s, a, id, data := sharedUploadFixture(t)
	target, revoke, err := s.ProviderURL(id, a, a.TransferOperation)
	if err != nil {
		t.Fatal(err)
	}
	defer revoke()
	u, _ := url.Parse(target)
	token := strings.TrimPrefix(u.Path, "/mcp/transfers/provider/")
	first, _, err := s.OpenProvider(token)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, _, err := s.OpenProvider(token)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	one, err := io.ReadAll(first)
	if err != nil {
		t.Fatal(err)
	}
	two, err := io.ReadAll(second)
	if err != nil || !bytes.Equal(one, data) || !bytes.Equal(two, data) {
		t.Fatal("provider readers did not have independent offsets")
	}
	if err := s.FinishUpload(id, a, true, false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.OpenProvider(token); err == nil {
		t.Fatal("provider delegation survived claim completion")
	}
}
func TestSharedUncertainClaimRequiresExplicitProvenOutcome(t *testing.T) {
	s, a, id, _ := sharedUploadFixture(t)
	reader, _, err := s.OpenUpload(id, a, a.TransferOperation)
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	if err := s.FinishUpload(id, a, false, false); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Status(id, a); err != nil || m.Status != "claimed" {
		t.Fatalf("uncertain claim: %s %v", m.Status, err)
	}
	if _, _, err := s.OpenUpload(id, a, a.TransferOperation); err == nil {
		t.Fatal("uncertain upload was automatically reclaimed")
	}
	if err := s.FinishUpload(id, a, false, true); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Status(id, a); err != nil || m.Status != "ready" {
		t.Fatalf("proven pre-effect outcome: %s %v", m.Status, err)
	}
	reader, _, err = s.OpenUpload(id, a, a.TransferOperation)
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	if err := s.FinishUpload(id, a, true, false); err != nil {
		t.Fatal(err)
	}
}
func TestSharedCutoverRejectsUnexpiredLegacyState(t *testing.T) {
	s := openStore(t)
	data := []byte("legacy")
	if _, err := s.PrepareUpload(owner(), "docs.insert-image", "docs", "old.png", "image/png", int64(len(data)), hash(data)); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableShared(registry.New(), map[string]core.Account{}, "validation", "gog"); err == nil {
		t.Fatal("weak legacy binding silently promoted")
	}
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	if err := s.EnableShared(registry.New(), map[string]core.Account{}, "validation", "gog"); err != nil {
		t.Fatal(err)
	}
}

func TestSharedPreflightRetainsMissingLegacyClaimOutcome(t *testing.T) {
	directory := t.TempDir()
	store, err := Open(directory, "https://files.example.test", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("legacy ambiguous")
	a := owner()
	metadata, err := store.PrepareUpload(a, "docs.insert-image", "docs", "image.png", "image/png", int64(len(data)), hash(data))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Receive(context.Background(), metadata.ID, nil, bytes.NewReader(data), verify(a)); err != nil {
		t.Fatal(err)
	}
	reader, _, err := store.OpenUpload(metadata.ID, a, "docs.insert-image")
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(directory, metadata.ID+".bin")); err != nil {
		t.Fatal(err)
	}
	if reopened, err := OpenForShared(directory, "https://files.example.test", DefaultLimits()); err == nil {
		reopened.Close()
		t.Fatal("missing source file erased ambiguous provider outcome during recovery")
	}
}

func TestSharedFinishRechecksBindingAndBroadcastsToConcurrentCallers(t *testing.T) {
	s, a, id, _ := sharedUploadFixture(t)
	reader, _, err := s.OpenUpload(id, a, a.TransferOperation)
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	changed := a
	changed.TransferArguments = json.RawMessage(strings.Replace(string(a.TransferArguments), "doc-a", "doc-b", 1))
	if err := s.FinishUpload(id, changed, true, false); err == nil {
		t.Fatal("changed destination finalized an active claim")
	}
	if metadata, err := s.Status(id, a); err != nil || metadata.Status != "claimed" {
		t.Fatalf("changed binding altered state: %s %v", metadata.Status, err)
	}
	start := make(chan struct{})
	results := make(chan error, 16)
	for i := 0; i < cap(results); i++ {
		go func() { <-start; results <- s.FinishUpload(id, a, true, false) }()
	}
	close(start)
	for i := 0; i < cap(results); i++ {
		select {
		case <-results:
		case <-time.After(2 * time.Second):
			t.Fatal("concurrent finish caller did not receive completion")
		}
	}
	if metadata, err := s.Status(id, a); err != nil || metadata.Status != "consumed" {
		t.Fatalf("concurrent outcome: %s %v", metadata.Status, err)
	}
}
