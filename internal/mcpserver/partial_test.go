package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func decodePartialMCP(t *testing.T, data []byte) (core.Error, map[string]any) {
	t.Helper()

	raw := bytes.TrimSpace(data)
	if !bytes.HasPrefix(raw, []byte("{")) {
		for _, line := range bytes.Split(data, []byte("\n")) {
			if bytes.HasPrefix(line, []byte("data: ")) {
				raw = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("data: ")))
				break
			}
		}
	}

	var envelope struct {
		Result struct {
			IsError bool           `json:"isError"`
			Content core.Error     `json:"structuredContent"`
			Meta    map[string]any `json:"_meta"`
		} `json:"result"`
	}
	if e := json.Unmarshal(raw, &envelope); e != nil {
		t.Fatalf("invalid MCP response %s: %v", raw, e)
	}

	if !envelope.Result.IsError || envelope.Result.Content.Code != "partial_effect" {
		t.Fatalf("partial send became success or lost error: %s", raw)
	}

	if envelope.Result.Meta["googs/untrusted_content"] != true {
		t.Fatal("partial provider data lacks untrusted metadata", string(raw))
	}

	return envelope.Result.Content, envelope.Result.Meta
}

func TestMCPPartialSendReceiptRequiresFreshAuthAndUsesOwnedDownload(t *testing.T) {
	for _, large := range []bool{false, true} {
		t.Run(map[bool]string{false: "inline", true: "http receipt"}[large], func(t *testing.T) {
			dir := t.TempDir()

			files, e := transfers.Open(filepath.Join(dir, "files"), "https://googs.example", transfers.DefaultLimits())
			if e != nil {
				t.Fatal(e)
			}
			defer files.Close()
			path := filepath.Join(dir, "ledger.sqlite")

			mutations, e := ledger.Open(path, 7*24*time.Hour, 100)
			if e != nil {
				t.Fatal(e)
			}
			reg := registry.New()
			var calls atomic.Int32

			snippet := "message text"
			if large {
				snippet = strings.Repeat("provider text ", 3000)
			}

			desc := registry.Descriptor{ID: "gmail.send", Name: "gmail_send", Product: "gmail", Effect: "send", MutatesProvider: true}
			if e = registry.Add(reg, desc, func(context.Context, core.Access, registry.MutationInput) (map[string]any, error) {
				calls.Add(1)
				return map[string]any{"confirmed": []map[string]string{{"id": "confirmed-send", "to": "alice@example.test", "tracking_id": "tracking-receipt"}}, "provider_content": snippet}, core.E("partial_effect", 502, "one send confirmed; next send uncertain; do not repeat")
			}); e != nil {
				t.Fatal(e)
			}
			auth := &testAuthority{}
			start := func() *httptest.Server {
				app := &Server{Registry: reg, Accounts: map[string]core.Account{"personal": {Alias: "personal", Subject: "123"}}, Authority: auth, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"127.0.0.1"}, Transfers: files, Ledger: mutations, MaxResult: 1024}
				if initErr := app.Init(); initErr != nil {
					t.Fatal(initErr)
				}

				return httptest.NewServer(app)
			}

			srv := start()
			defer func() { srv.Close(); mutations.Close() }()

			body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"gmail_send","arguments":{"account":"personal","request_id":"10000000-0000-4000-8000-000000000001"}}}`
			for attempt := 0; attempt < 2; attempt++ {
				status, data := post(t, srv, "/mcp/products/gmail", "session", body)
				if status != 200 {
					t.Fatal(status, string(data))
				}

				receipt, _ := decodePartialMCP(t, data)
				if receipt.Retryable {
					t.Fatal("uncertain send advertised retryable")
				}

				if large {
					if bytes.Contains(data, []byte(snippet)) {
						t.Fatal("oversized provider content crossed MCP")
					}

					var ref struct {
						Transfer transfers.Metadata `json:"result_transfer"`
					}
					if e = json.Unmarshal(receipt.PartialResult, &ref); e != nil || ref.Transfer.ID == "" {
						t.Fatal("missing receipt transfer", e, string(receipt.PartialResult))
					}

					owner := core.Access{Principal: core.Principal{AgentID: "test", RuntimeID: "runtime", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}}
					for wait := 0; wait < 100; wait++ {
						meta, statusErr := files.Status(t.Context(), ref.Transfer.ID, owner)
						if statusErr != nil {
							t.Fatal(statusErr)
						}

						if meta.Status == "ready" {
							break
						}

						if meta.Status == "failed" {
							t.Fatal(meta)
						}

						time.Sleep(5 * time.Millisecond)
					}

					parsed, parseErr := url.Parse(ref.Transfer.URL)
					if parseErr != nil {
						t.Fatal(parseErr)
					}
					download := func(session string) (int, []byte) {
						req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+parsed.RequestURI(), nil)
						req.Header.Set("Nebartva-Request", session)

						resp, doErr := srv.Client().Do(req)
						if doErr != nil {
							t.Fatal(doErr)
						}
						defer resp.Body.Close()
						content, _ := io.ReadAll(resp.Body)

						return resp.StatusCode, content
					}

					code, downloaded := download("other-session")
					if code == 200 || bytes.Contains(downloaded, []byte("confirmed-send")) {
						t.Fatal("receipt crossed owner boundary", code, string(downloaded))
					}

					code, downloaded = download("session")
					if code != 200 || !bytes.Contains(downloaded, []byte("confirmed-send")) || !bytes.Contains(downloaded, []byte(snippet)) {
						t.Fatal("HTTP receipt lost confirmed outcomes", code, string(downloaded))
					}
				} else if !bytes.Contains(receipt.PartialResult, []byte("confirmed-send")) || !bytes.Contains(receipt.PartialResult, []byte("tracking-receipt")) {
					t.Fatal("inline receipt lost outcomes", string(data))
				}

				if calls.Load() != 1 {
					t.Fatal("uncertain send replayed", calls.Load())
				}

				auth.denied.Store(true)

				status, data = post(t, srv, "/mcp/products/gmail", "session", body)
				if status != 403 || bytes.Contains(data, []byte("confirmed-send")) {
					t.Fatal("receipt replay bypassed current authorization", status, string(data))
				}

				auth.denied.Store(false)

				if attempt == 0 {
					srv.Close()

					if e = mutations.Close(); e != nil {
						t.Fatal(e)
					}

					mutations, e = ledger.Open(path, 7*24*time.Hour, 100)
					if e != nil {
						t.Fatal(e)
					}
					srv = start()
				}
			}
		})
	}
}
