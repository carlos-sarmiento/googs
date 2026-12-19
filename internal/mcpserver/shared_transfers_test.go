package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"
	"github.com/google/jsonschema-go/jsonschema"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type sharedValidationAuthority struct {
	checks        atomic.Int64
	shortDeadline time.Time
	shortSeen     chan struct{}
}

func (a *sharedValidationAuthority) Check(_ context.Context, r *http.Request, _ nebartva.Observed, _ *nebartva.Capability) (nebartva.Decision, error) {
	a.checks.Add(1)

	if r.Header.Get("Nebartva-Request") == "expiring" {
		if a.shortSeen != nil {
			close(a.shortSeen)
		}

		return nebartva.Decision{Principal: core.Principal{AgentID: "synthetic", RuntimeID: "validation", SessionFingerprint: "synthetic-session"}, ExpiresAt: a.shortDeadline}, nil
	}

	return nebartva.Decision{Principal: core.Principal{AgentID: "synthetic", RuntimeID: "validation", SessionFingerprint: "synthetic-session"}, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func sharedApp(t *testing.T, r *registry.Registry, store *transfers.Store) (*Server, *httptest.Server, *sharedValidationAuthority) {
	t.Helper()
	authority := &sharedValidationAuthority{}
	app, srv := sharedAppWithAuthority(t, r, store, authority)

	return app, srv, authority
}

// sharedAppWithAuthority builds the same server as sharedApp and installs
// authority, so a test can play the verifier itself, including as the real
// resource package client.
func sharedAppWithAuthority(t *testing.T, r *registry.Registry, store *transfers.Store, authority nebartva.Authority) (*Server, *httptest.Server) {
	t.Helper()

	accounts := map[string]core.Account{"personal": {Alias: "personal", Subject: "123"}}
	if err := store.EnableShared(r, accounts, "validation", "googs"); err != nil {
		t.Fatal(err)
	}

	l, err := ledger.Open(filepath.Join(t.TempDir(), "ledger.db"), 7*24*time.Hour, 100)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { l.Close() })

	app := &Server{Registry: r, Accounts: accounts, Authority: authority, Profile: "validation", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"127.0.0.1"}, Transfers: store, Ledger: l, MaxResult: 64, Concurrency: 1, PerAccount: 1}
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)

	return app, srv
}

func sharedStore(t *testing.T) *transfers.Store {
	t.Helper()

	s, err := transfers.Open(filepath.Join(t.TempDir(), "files"), "https://files.example.test", transfers.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { s.Close() })

	return s
}

func signedDigest(digest string) string {
	payload, _ := json.Marshal(map[string]any{"request": map[string]any{"body_sha256": digest}})
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func sharedResult(t *testing.T, raw []byte) json.RawMessage {
	t.Helper()

	var envelope struct {
		Result struct {
			Structured json.RawMessage `json:"structuredContent"`
			IsError    bool            `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("invalid response: %s: %v", raw, err)
	}

	if envelope.Result.IsError {
		t.Fatalf("MCP error: %s", raw)
	}

	return envelope.Result.Structured
}

func TestSharedTransferNativeUploadAndGenericResultValidation(t *testing.T) {
	store := sharedStore(t)
	r := registry.New()
	var effects atomic.Int64
	type input struct {
		registry.MutationInput
		Target   string `json:"target"`
		UploadID string `json:"upload_id"`
	}

	if err := registry.Add(r, registry.Descriptor{ID: "drive.upload", Name: "drive_upload", Product: "drive", Effect: "write", AcceptsUpload: true}, func(ctx context.Context, a core.Access, in input) (map[string]int, error) {
		reader, _, err := store.OpenUpload(ctx, in.UploadID, a, "drive.upload")
		if err != nil {
			return nil, core.BeforeEffect(err)
		}
		defer reader.Close()

		body, err := io.ReadAll(reader)
		if err != nil {
			return nil, fmt.Errorf("%w", err)
		}

		effects.Add(1)

		if err := store.FinishUpload(ctx, in.UploadID, a, true, false); err != nil {
			return nil, fmt.Errorf("%w", err)
		}

		return map[string]int{"size": len(body)}, nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := registry.Add(r, registry.Descriptor{ID: "drive.list", Name: "drive_list", Product: "drive", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]string, error) {
		return map[string]string{"value": strings.Repeat("synthetic", 128)}, nil
	}); err != nil {
		t.Fatal(err)
	}
	_, srv, authority := sharedApp(t, r, store)
	payload := []byte("real staged validation bytes")
	prepare := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"files_prepare_upload","arguments":{"operation":"googs.upload.drive.upload","context":{"arguments":{"account":"personal","request_id":"00112233-4455-4677-8899-aabbccddeeff","target":"folder-a","upload_id":null},"slot":"/upload_id"},"filename":"file.bin","mime_type":"application/octet-stream","size_bytes":%d,"sha256":%q}}}`, len(payload), ft.Digest(payload))

	status, body := post(t, srv, "/mcp", "synthetic-attestation", prepare)
	if status != 200 {
		t.Fatalf("prepare %d: %s", status, body)
	}

	descriptor, err := ft.ParseDescriptor(sharedResult(t, body), "https://files.example.test")
	if err != nil {
		t.Fatal(err)
	}

	if descriptor.ServiceID != "googs" {
		t.Fatalf("descriptor audience = %q, want deployed googs authority audience", descriptor.ServiceID)
	}
	before := authority.checks.Load()

	request, err := http.NewRequestWithContext(t.Context(), "PUT", srv.URL+"/mcp/transfers/"+descriptor.TransferID+"/content", strings.NewReader(string(payload)))
	if err != nil {
		t.Fatal(err)
	}

	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("Nebartva-Request", signedDigest(ft.Digest(payload)))

	response, err := srv.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	content, _ := io.ReadAll(response.Body)
	response.Body.Close()

	if response.StatusCode != 200 {
		t.Fatalf("upload %d: %s", response.StatusCode, content)
	}

	if authority.checks.Load() != before+1 {
		t.Fatal("HTTP upload did not perform exactly one authority check")
	}
	consume := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"drive_upload","arguments":{"account":"personal","request_id":"00112233-4455-4677-8899-aabbccddeeff","target":"folder-a","upload_id":%q}}}`, descriptor.TransferID)

	status, body = post(t, srv, "/mcp", "synthetic-attestation", strings.Replace(consume, "folder-a", "folder-b", 1))
	if status != 200 {
		t.Fatalf("bad-target call %d: %s", status, body)
	}

	if effects.Load() != 0 {
		t.Fatal("wrong destination reached consumer")
	}

	status, body = post(t, srv, "/mcp", "synthetic-attestation", consume)
	if status != 200 {
		t.Fatalf("consume %d: %s", status, body)
	}

	sharedResult(t, body)

	if effects.Load() != 1 {
		t.Fatalf("effects %d, response %s", effects.Load(), body)
	}
	// Generic outputs use the same shared descriptor and canonical digest contract.
	status, body = post(t, srv, "/mcp", "synthetic-attestation", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"drive_list","arguments":{"account":"personal"}}}`)
	if status != 200 {
		t.Fatalf("list %d: %s", status, body)
	}

	var spilled struct {
		Transfer json.RawMessage `json:"result_transfer"`
	}
	if err = json.Unmarshal(sharedResult(t, body), &spilled); err != nil {
		t.Fatal(err)
	}

	download, err := ft.ParseDescriptor(spilled.Transfer, "https://files.example.test")
	if err != nil {
		t.Fatalf("generic spill: %s: %v", body, err)
	}

	access := ft.Access{AgentID: "synthetic", Session: "synthetic-session", GrantDeadline: time.Now().Add(time.Hour)}
	for index := 0; index < 100; index++ {
		download, err = store.Shared().Status(access, download.TransferID)
		if err != nil {
			t.Fatal(err)
		}

		if download.Status == "ready" {
			break
		}

		time.Sleep(time.Millisecond)
	}

	if download.Status != "ready" {
		t.Fatal("generic result did not finalize")
	}
	request, _ = http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/mcp/transfers/"+download.TransferID+"/content", nil)
	request.Header.Set("Content-Type", "application/octet-stream")
	request.Header.Set("Nebartva-Request", signedDigest(ft.Digest(nil)))

	response, err = srv.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	content, _ = io.ReadAll(response.Body)
	response.Body.Close()

	if response.StatusCode != 200 || ft.Digest(content) != *download.SHA256 {
		t.Fatalf("download %d hash mismatch: %s", response.StatusCode, content)
	}

	status, body = post(t, srv, "/mcp/read", "synthetic-attestation", prepare)
	if status != 200 {
		t.Fatalf("read-only prepare %d: %s", status, body)
	}

	if !strings.Contains(string(body), `"isError":true`) {
		t.Fatal("read-only alias exposed upload preparation")
	}
}

func TestSharedTransferFullNativeDiscoverySchemasValidation(t *testing.T) {
	r := registry.New()

	store := sharedStore(t)
	if err := services.Register(r, nil, store); err != nil {
		t.Fatal(err)
	}

	_, srv, _ := sharedApp(t, r, store)
	for _, era := range []string{"2025-03-26", "2025-06-18", "2026-07-28"} {
		status, body := post(t, srv, "/mcp", "synthetic-attestation", fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"validation","version":"1"}}}`, era))
		if status != 200 || !bytes.Contains(body, []byte(ft.ExtensionID)) {
			t.Fatalf("missing capability %s: %s", era, body)
		}
	}

	registration := store.SharedRegistration(func(context.Context, any, *ft.OperationBinding) (ft.Access, error) { return ft.Access{}, nil }, "", false)
	for _, tool := range registration.Tools() {
		var schema jsonschema.Schema
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}

		if _, err := schema.Resolve(nil); err != nil {
			t.Fatalf("%s schema does not resolve: %v", tool.Name, err)
		}
	}
}

func TestSharedNativeGrantExpiresWhileQueuedBeforeProviderValidation(t *testing.T) {
	store := sharedStore(t)
	r := registry.New()
	running := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	type args struct {
		registry.AccountInput
		Block bool `json:"block"`
	}

	if err := registry.Add(r, registry.Descriptor{ID: "drive.probe", Name: "drive_probe", Product: "drive", Effect: "read"}, func(ctx context.Context, _ core.Access, in args) (map[string]bool, error) {
		calls.Add(1)

		if in.Block {
			close(running)

			select {
			case <-release:
			case <-ctx.Done():
			}
		}

		return map[string]bool{"ok": true}, nil
	}); err != nil {
		t.Fatal(err)
	}
	_, srv, authority := sharedApp(t, r, store)
	authority.shortDeadline = time.Now().Add(100 * time.Millisecond)
	authority.shortSeen = make(chan struct{})

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)

		post(t, srv, "/mcp", "synthetic-attestation", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"drive_probe","arguments":{"account":"personal","block":true}}}`)
	}()

	<-running

	released := false
	defer func() {
		if !released {
			close(release)
		}

		<-firstDone
	}()
	secondDone := make(chan []byte, 1)

	go func() {
		_, body := post(t, srv, "/mcp", "expiring", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"drive_probe","arguments":{"account":"personal","block":false}}}`)
		secondDone <- body
	}()

	<-authority.shortSeen

	select {
	case body := <-secondDone:
		if !bytes.Contains(body, []byte(`"isError":true`)) {
			t.Fatalf("expired queue call accepted: %s", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("queued operation ignored verified grant deadline")
	}

	if calls.Load() != 1 {
		t.Fatalf("expired operation reached provider: %d calls", calls.Load())
	}

	close(release)
	released = true
}
