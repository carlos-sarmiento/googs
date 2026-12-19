package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type transferTestAuthority struct {
	calls     int
	observed  nebartva.Observed
	principal core.Principal
}

func (a *transferTestAuthority) Check(_ context.Context, r *http.Request, observed nebartva.Observed, capability *nebartva.Capability) (nebartva.Decision, error) {
	a.calls++
	a.observed = observed

	if r.Header.Get("Nebartva-Request") != "valid" {
		return nebartva.Decision{}, core.E("unauthenticated", 401, "invalid attestation")
	}

	if capability == nil || capability.Type != "googs.drive.write" || capability.Payload["account_id"] != "google:123" {
		return nebartva.Decision{}, core.E("permission_denied", 403, "missing capability")
	}

	return nebartva.Decision{Principal: a.principal, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

type countedBody struct{ reads int }

func (b *countedBody) Read(p []byte) (int, error) { b.reads++; return 0, io.EOF }
func (*countedBody) Close() error                 { return nil }

func TestTransferRoutesAuthenticateBeforeExistenceAndLifecycle(t *testing.T) {
	dir := t.TempDir()

	store, err := transfers.Open(dir, "https://googs.example", transfers.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	access := core.Access{Principal: core.Principal{AgentID: "agent", SessionFingerprint: "owner"}, Account: core.Account{Alias: "personal", Subject: "123"}}
	auth := &transferTestAuthority{principal: access.Principal}
	// httptest.NewRequest sets the socket peer to the 192.0.2.1:1234 TEST-NET
	// address, so that is the proxy peer this handler actually sees on /mcp/transfers.
	app := &Server{Transfers: store, Authority: auth, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"192.0.2.1"}, Accounts: map[string]core.Account{"personal": access.Account}}
	sum := sha256.Sum256([]byte("abc"))
	create := func() transfers.Metadata {
		t.Helper()

		m, e := store.PrepareUpload(t.Context(), access, "drive.upload", "drive", "test.bin", "application/octet-stream", 3, hex.EncodeToString(sum[:]))
		if e != nil {
			t.Fatal(e)
		}

		return m
	}

	active, released := create(), create()
	if err := store.Release(t.Context(), released.ID, access); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{active.ID, released.ID, "00000000-0000-4000-8000-000000000001"} {
		for _, route := range []struct{ method, path, body string }{{"PUT", "/content", "abc"}, {"PUT", "/chunks/0", "abc"}, {"GET", "/content", ""}, {"POST", "/complete", ""}} {
			for _, token := range []string{"", "invalid"} {
				req := httptest.NewRequestWithContext(t.Context(), route.method, "/mcp/transfers/"+id+route.path, strings.NewReader(route.body))
				if token != "" {
					req.Header.Set("Nebartva-Request", token)
				}
				auth.calls = 0
				out := httptest.NewRecorder()
				app.ServeHTTP(out, req)

				if out.Code != 401 || !strings.Contains(out.Body.String(), "unauthenticated") {
					t.Fatalf("%s %s token=%q leaked state: %d %s", route.method, id, token, out.Code, out.Body.String())
				}

				if token == "invalid" {
					want := sha256.Sum256([]byte(route.body))
					if auth.calls != 1 || auth.observed.BodySHA256 != base64.RawURLEncoding.EncodeToString(want[:]) {
						t.Fatalf("authority did not verify exact body once: %+v", auth)
					}
				} else if auth.calls != 0 {
					t.Fatal("unsigned request reached authority")
				}
			}
		}
	}
	// An unsigned body is rejected without spooling or even reading it.
	body := &countedBody{}
	req := httptest.NewRequestWithContext(t.Context(), "PUT", "/mcp/transfers/"+active.ID+"/content", nil)
	req.Body = body
	app.ServeHTTP(httptest.NewRecorder(), req)

	if body.reads != 0 {
		t.Fatal("unsigned body read")
	}

	if m, err := store.Status(t.Context(), active.ID, access); err != nil || m.Status != "reserved" {
		t.Fatalf("unauthorized request changed upload: %+v %v", m, err)
	}

	if spools, _ := filepath.Glob(filepath.Join(dir, "ingest-*.part")); len(spools) != 0 {
		t.Fatal("private ingress spools leaked", spools)
	}
	// A valid, account-bound authorization still permits the exact bytes.
	req = httptest.NewRequestWithContext(t.Context(), "PUT", "/mcp/transfers/"+active.ID+"/content", strings.NewReader("abc"))
	req.Header.Set("Nebartva-Request", "valid")
	auth.calls = 0
	out := httptest.NewRecorder()
	app.ServeHTTP(out, req)

	if out.Code != 201 || auth.calls != 1 {
		t.Fatalf("authorized upload failed: %d %s", out.Code, out.Body.String())
	}
}
