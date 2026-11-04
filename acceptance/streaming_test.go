package acceptance

import (
	"context"
	"crypto/sha256"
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

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/mcpserver"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transferclient"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type streamingSender struct{ client *http.Client }

func (s streamingSender) Send(ctx context.Context, method, target, body string, out io.Writer) error {
	if body != "" {
		info, err := os.Stat(body)
		if err != nil {
			return err
		}
		if info.Size() != 0 {
			return fmt.Errorf("unexpected upload body")
		}
	}
	r, e := http.NewRequestWithContext(ctx, method, target, nil)
	if e != nil {
		return e
	}
	r.Header.Set("Nebartva-Request", "synthetic")
	resp, e := s.client.Do(r)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 && resp.StatusCode != 206 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	_, e = io.Copy(out, resp.Body)
	return e
}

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
// It drives provider HTTP -> staging -> authenticated HTTPS -> local companion.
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
	authority := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthorizeVersion, "allowed": true, "retry": false, "grant_id": "grant", "expires_at": time.Now().Add(time.Hour).Unix(), "principal": principal})
	}))
	defer authority.Close()
	auth, e := nebartva.New(authority.URL, "synthetic", time.Second)
	if e != nil {
		t.Fatal(e)
	}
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
	app := &mcpserver.Server{Registry: reg, Accounts: map[string]core.Account{"personal": account}, Authority: auth, Profile: "test", Transfers: store, Ledger: led}
	if e = app.Init(); e != nil {
		t.Fatal(e)
	}
	server := httptest.NewTLSServer(app)
	defer server.Close()
	access := core.Access{Principal: principal, Account: account, Profile: "test", ExpiresAt: time.Now().Add(time.Hour)}
	m, e := store.PrepareDownloadSized(access, "drive.download", "drive", "large.bin", "application/octet-stream", size, func(ctx context.Context) (io.ReadCloser, error) {
		r, e := http.NewRequestWithContext(ctx, "GET", provider.URL, nil)
		if e != nil {
			return nil, e
		}
		resp, e := provider.Client().Do(r)
		if e != nil {
			return nil, e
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
		m, e = store.Status(m.ID, access)
		if e != nil {
			t.Fatal(e)
		}
	}
	if m.Size != size || m.SHA256 != expected {
		t.Fatal("staging size/digest mismatch")
	}
	m.URL = server.URL + "/mcp/transfers/" + m.ID + "/content"
	destination := filepath.Join(dir, "download.bin")
	client := transferclient.Client{Sender: streamingSender{server.Client()}}
	if e = client.Download(context.Background(), m, destination, ""); e != nil {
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
