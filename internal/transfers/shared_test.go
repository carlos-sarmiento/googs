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

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func sharedUploadFixture(t *testing.T) (*Store, core.Access, string, []byte) {
	t.Helper()
	return sharedUploadFixtureAt(t, t.TempDir())
}

func sharedUploadFixtureAt(t *testing.T, directory string) (*Store, core.Access, string, []byte) {
	t.Helper()
	s, err := OpenForShared(directory, "https://files.example.test", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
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
	if err := s.EnableShared(r, map[string]core.Account{"personal": a.Account}, a.Profile, "googs"); err != nil {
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

func TestSharedCutoverPreservesAndIsolatesLegacyEvidence(t *testing.T) {
	directory := t.TempDir()
	legacy, err := Open(directory, "https://files.example.test", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	a := owner()
	data := []byte("legacy ambiguous")
	var ids []string
	for _, status := range []string{"reserved", "ready", "claimed", "claimed-missing", "expired"} {
		m, err := legacy.PrepareUpload(a, "docs.insert-image", "docs", "image.png", "image/png", int64(len(data)), hash(data))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
		if status != "reserved" && status != "expired" {
			if _, err := legacy.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(a)); err != nil {
				t.Fatal(err)
			}
		}
		if strings.HasPrefix(status, "claimed") {
			reader, _, err := legacy.OpenUpload(m.ID, a, "docs.insert-image")
			if err != nil {
				t.Fatal(err)
			}
			reader.Close()
		}
		if status == "claimed-missing" {
			if err := os.Remove(filepath.Join(directory, m.ID+".bin")); err != nil {
				t.Fatal(err)
			}
		}
		if status == "expired" {
			r, err := legacy.get(m.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.ExpiresAt = time.Now().Add(-time.Hour).Unix()
			if err := legacy.put(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Old callback credentials and incomplete ingest are also forensic evidence.
	token := strings.Repeat("a", 43)
	if _, err := legacy.db.Exec("INSERT INTO provider_tokens VALUES(?,?,?)", hash([]byte(token)), ids[2], time.Now().Add(-time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "ingest-preserve.part"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	evidence := map[string][]byte{}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			content, err := os.ReadFile(filepath.Join(directory, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			evidence[entry.Name()] = content
		}
	}
	assertPreserved := func() {
		t.Helper()
		for name, want := range evidence {
			got, err := os.ReadFile(filepath.Join(directory, name))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("legacy evidence changed: %s: %v", name, err)
			}
		}
	}
	s, access, id, freshData := sharedUploadFixtureAt(t, directory)
	for _, oldID := range ids {
		if _, err := s.Status(oldID, a); err == nil {
			t.Fatal("legacy status exposed")
		}
		if _, _, err := s.OpenUpload(oldID, a, "docs.insert-image"); err == nil {
			t.Fatal("legacy upload consumed")
		}
		if err := s.FinishUpload(oldID, a, true, false); err == nil {
			t.Fatal("legacy outcome rewritten")
		}
		if _, _, err := s.ProviderURL(oldID, a, "docs.insert-image"); err == nil {
			t.Fatal("legacy callback reissued")
		}
	}
	if _, _, err := s.OpenProvider(token); err == nil {
		t.Fatal("legacy callback accepted")
	}
	if err := s.Sweep(); err != nil {
		t.Fatal(err)
	}
	assertPreserved()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// A fresh shared upload remains usable across restart while old claims stay isolated.
	s, err = OpenForShared(directory, "https://files.example.test", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reg := registry.New()
	type input struct {
		registry.MutationInput
		DocumentID string `json:"document_id"`
		UploadID   string `json:"upload_id"`
	}
	if err := registry.Add(reg, registry.Descriptor{ID: "docs.insert-image", Name: "docs_insert_image", Product: "docs", Effect: "write", AcceptsUpload: true}, func(context.Context, core.Access, input) (map[string]bool, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableShared(reg, map[string]core.Account{"personal": access.Account}, access.Profile, "googs"); err != nil {
		t.Fatal(err)
	}
	reader, _, err := s.OpenUpload(id, access, access.TransferOperation)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(reader)
	reader.Close()
	if err != nil || !bytes.Equal(got, freshData) {
		t.Fatalf("new shared content after restart: %q %v", got, err)
	}
	if err := s.FinishUpload(id, access, true, false); err != nil {
		t.Fatal(err)
	}
	if m, err := s.Status(id, access); err != nil || m.Status != "consumed" {
		t.Fatalf("new shared lifecycle: %s %v", m.Status, err)
	}
	for _, oldID := range ids {
		if _, err := s.Status(oldID, a); err == nil {
			t.Fatal("legacy ID became visible after shared restart")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	assertPreserved()
}

func TestLegacyRecordJSONPreservesAuthorization(t *testing.T) {
	size := int64(123)
	want := record{Metadata: Metadata{ID: "legacy", Status: "claimed", ExpiresAt: 1234}, Owner: owner().Principal, Subject: "subject", Operation: "docs.insert-image", Product: "docs", Effect: "write", Reserved: 123, ExpectedSize: &size}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got record
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != want.ID || got.Status != want.Status || got.Owner != want.Owner || got.Subject != want.Subject || got.Operation != want.Operation || got.Product != want.Product || got.Effect != want.Effect || got.Reserved != want.Reserved || got.ExpectedSize == nil || *got.ExpectedSize != size {
		t.Fatalf("legacy authorization lost during round trip: %#v", got)
	}
}

func TestSharedExpiredProviderURLIsDenied(t *testing.T) {
	s, a, id, _ := sharedUploadFixture(t)
	target, revoke, err := s.ProviderURL(id, a, a.TransferOperation)
	if err != nil {
		t.Fatal(err)
	}
	defer revoke()
	u, _ := url.Parse(target)
	token := strings.TrimPrefix(u.Path, "/mcp/transfers/provider/")
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	if _, _, err := s.OpenProvider(token); err == nil {
		t.Fatal("expired provider URL accepted")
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
