package acceptance

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"
	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/mcpserver"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func peakRSS(t *testing.T) int64 {
	t.Helper()

	b, e := os.ReadFile("/proc/self/status")
	if e != nil {
		t.Fatal(e)
	}

	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 3 && f[0] == "VmHWM:" {
			n, e := strconv.ParseInt(f[1], 10, 64)
			if e != nil {
				t.Fatal(e)
			}

			return n * 1024
		}
	}

	t.Fatal("Linux peak RSS counter missing")

	return 0
}

// This is an unconditional Linux CI acceptance gate, not an opt-in benchmark.
// It drives provider HTTP -> staging -> authenticated HTTPS -> shared Nebartva transfer client.
func TestOneGiBTransferStreamsWithinMemoryBudget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("RSS contract is validated on the Linux deployment platform")
	}
	const size int64 = 1 << 30
	const value byte = 0xa7
	before := peakRSS(t)
	expected := hashRepeat(value, size)

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))

		if _, e := io.CopyN(w, repeatReader{value}, size); e != nil {
			t.Error(e)
		}
	}))
	defer provider.Close()
	principal := core.Principal{AgentID: "large-test", RuntimeID: "runtime", SessionFingerprint: "session"}

	authority := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthorizeVersion, "allowed": true, "retry": false, "grant_id": "grant", "scope": "session", "expires_at": time.Now().Add(time.Hour).Unix(), "principal": principal})
	}))
	defer authority.Close()

	authConfig, e := nebartvaresource.LoadConfig(map[string]any{"authority_url": authority.URL, "service_id": "googs", "service_token": "synthetic-service-token-0123456789abcdef", "validation_token": "synthetic-validation-token-0123456789ab"})
	if e != nil {
		t.Fatal(e)
	}
	auth := nebartva.New(authConfig, nebartvaresource.WithTransport(authority.Client().Transport))
	dir := t.TempDir()

	store, e := transfers.Open(filepath.Join(dir, "staging"), "https://placeholder", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()

	led, e := ledger.Open(filepath.Join(dir, "ledger.db"), 7*24*time.Hour, 10)
	if e != nil {
		t.Fatal(e)
	}
	defer led.Close()
	account := core.Account{Alias: "personal", Subject: "123", Selector: "synthetic@example.invalid"}

	reg := registry.New()
	if e = mcpserver.RegisterTransfers(reg, store); e != nil {
		t.Fatal(e)
	}

	if e = registry.Add(reg, registry.Descriptor{ID: "drive.download", Name: "drive_download", Product: "drive", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]string, error) { return nil, nil }); e != nil { //nolint:nilnil // stub handler: only the descriptor registration matters to this test.
		t.Fatal(e)
	}

	if e = store.EnableShared(reg, map[string]core.Account{"personal": account}, "test", "googs"); e != nil {
		t.Fatal(e)
	}

	app := &mcpserver.Server{Registry: reg, Accounts: map[string]core.Account{"personal": account}, Authority: auth, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"127.0.0.1"}, Transfers: store, Ledger: led}
	if e = app.Init(); e != nil {
		t.Fatal(e)
	}

	server := httptest.NewTLSServer(app)
	defer server.Close()
	access := core.Access{Principal: principal, Account: account, Profile: "test", ExpiresAt: time.Now().Add(time.Hour), TransferOperation: "drive.download", TransferArguments: json.RawMessage(`{"account":"personal"}`)}

	m, e := store.PrepareDownloadSized(t.Context(), access, "drive.download", "drive", "large.bin", "application/octet-stream", size, func(ctx context.Context) (io.ReadCloser, error) {
		r, reqErr := http.NewRequestWithContext(ctx, "GET", provider.URL, nil)
		if reqErr != nil {
			return nil, fmt.Errorf("%w", reqErr)
		}

		resp, doErr := provider.Client().Do(r)
		if doErr != nil {
			return nil, fmt.Errorf("%w", doErr)
		}

		return resp.Body, nil
	})
	if e != nil {
		t.Fatal(e)
	}

	deadline := time.Now().Add(2 * time.Minute)
	for m.Status != "ready" {
		if m.Status == "failed" || time.Now().After(deadline) {
			t.Fatalf("transfer failed: %+v", m)
		}

		time.Sleep(10 * time.Millisecond)

		m, e = store.Status(t.Context(), m.ID, access)
		if e != nil {
			t.Fatal(e)
		}
	}

	expectedBytes, _ := hex.DecodeString(expected)
	if m.Size != size || m.SHA256 != base64.RawURLEncoding.EncodeToString(expectedBytes) {
		t.Fatal("staging size/digest mismatch")
	}

	raw, e := json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}

	descriptor, e := ft.ParseDescriptor(raw, "https://placeholder")
	if e != nil {
		t.Fatal(e)
	}
	descriptor.URL = server.URL + "/mcp/transfers/" + m.ID + "/content"
	destination := filepath.Join(dir, "download.bin")

	client := ft.Transport{Origin: server.URL, Server: "googs", HTTP: server.Client(), Sign: func(_ context.Context, request ft.SignRequest) (ft.SignResponse, error) {
		return ft.SignResponse{URL: server.URL + request.PathQuery, HeaderName: "Nebartva-Request", Attestation: "e30." + base64.RawURLEncoding.EncodeToString([]byte(`{"request":{"body_sha256":"`+request.BodySHA256+`"}}`)) + ".signature", ExpiresAt: time.Now().Add(20 * time.Second).Unix()}, nil
	}}
	if e = client.Download(context.Background(), descriptor, destination, ft.DownloadOptions{}); e != nil {
		t.Fatal(e)
	}

	f, e := os.Open(destination)
	if e != nil {
		t.Fatal(e)
	}
	h := sha256.New()
	n, e := io.Copy(h, f)
	f.Close()

	if e != nil || n != size || hex.EncodeToString(h.Sum(nil)) != expected {
		t.Fatalf("local file verification: bytes=%d err=%v", n, e)
	}
	growth := peakRSS(t) - before
	// The race detector's shadow-memory allocations are not production RSS.
	// Normal CI tests always enforce the budget; race CI repeats the full
	// 1 GiB byte/digest/local-file workflow to check concurrent correctness.
	if !raceInstrumented && growth > 128<<20 {
		t.Fatalf("1 GiB transfer grew peak RSS by %d bytes; limit 128 MiB", growth)
	}

	t.Logf("1 GiB provider-to-local transfer verified; peak RSS growth %d bytes (race instrumentation: %v)", growth, raceInstrumented)
}
