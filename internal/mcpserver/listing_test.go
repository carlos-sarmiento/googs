package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

// ungrantedAuthority verifies every caller and holds no grants, like
// Nebartva for relay.gateway and for an agent that has not asked yet. The
// attestation names the verified agent.
type ungrantedAuthority struct {
	mu      sync.Mutex
	checked []string
}

func (a *ungrantedAuthority) Check(_ context.Context, r *http.Request, _ nebartva.Observed, capability *nebartva.Capability) (nebartva.Decision, error) {
	agent := r.Header.Get("Nebartva-Request")

	a.mu.Lock()
	if capability != nil {
		a.checked = append(a.checked, capability.Type)
	}
	a.mu.Unlock()

	if capability != nil {
		return nebartva.Decision{}, core.E("permission_denied", 403, "Nebartva denied this request")
	}

	return nebartva.Decision{Principal: core.Principal{AgentID: agent, RuntimeID: "ilekun", SessionFingerprint: "session-" + agent}, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (a *ungrantedAuthority) capabilities() []string {
	a.mu.Lock()
	defer a.mu.Unlock()

	return slices.Clone(a.checked)
}

// listingServer registers more tools than one tools/list page holds.
func listingServer(t *testing.T) (*httptest.Server, *ungrantedAuthority, int, int) {
	t.Helper()
	type input struct{ registry.AccountInput }
	type mutation struct{ registry.MutationInput }
	r := registry.New()

	reads, writes := 130, 40
	for i := range reads {
		if err := registry.Add(r, registry.Descriptor{ID: fmt.Sprintf("gmail.read%03d", i), Name: fmt.Sprintf("gmail_read_%03d", i), Product: "gmail", Effect: "read"}, func(context.Context, core.Access, input) (map[string]bool, error) {
			t.Error("ungranted call reached the provider")
			return map[string]bool{}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}

	for i := range writes {
		if err := registry.Add(r, registry.Descriptor{ID: fmt.Sprintf("gmail.write%03d", i), Name: fmt.Sprintf("gmail_write_%03d", i), Product: "gmail", Effect: "write", MutatesProvider: true}, func(context.Context, core.Access, mutation) (map[string]bool, error) {
			t.Error("ungranted call reached the provider")
			return map[string]bool{}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()

	store, err := transfers.Open(filepath.Join(dir, "files"), "https://googs.example", transfers.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { store.Close() })

	mutations, err := ledger.Open(filepath.Join(dir, "ledger.db"), 7*24*time.Hour, 100)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { mutations.Close() })
	auth := &ungrantedAuthority{}

	app := &Server{Registry: r, Accounts: map[string]core.Account{"personal": {Alias: "personal", Subject: "123"}}, Authority: auth, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"127.0.0.1"}, Transfers: store, Ledger: mutations}
	if err = app.Init(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)

	return srv, auth, reads + writes, reads
}

const modernVersion = "2026-07-28"

// eraClient speaks to googs the way Ilekun's upstream client does: modern
// requests carry the protocol version, client capabilities and client info
// in _meta and the Mcp-Method header; legacy requests follow initialize.
type eraClient struct {
	t                *testing.T
	srv              *httptest.Server
	path, agent, era string
	next             int
}

func (c *eraClient) send(method string, params map[string]any, notification bool) (int, map[string]json.RawMessage) {
	c.t.Helper()

	version := "2025-11-25"
	if c.era == modernVersion {
		version = modernVersion

		if params == nil {
			params = map[string]any{}
		}
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    modernVersion,
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "ilekun", "version": "test"},
		}
	}

	message := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		message["params"] = params
	}

	if !notification {
		c.next++
		message["id"] = c.next
	}
	body, _ := json.Marshal(message)

	req, err := http.NewRequestWithContext(c.t.Context(), http.MethodPost, c.srv.URL+c.path, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Nebartva-Request", c.agent)

	if method != "initialize" && (c.era == modernVersion || method != "server/discover") {
		req.Header.Set("MCP-Protocol-Version", version)
	}

	if c.era == modernVersion {
		req.Header.Set("Mcp-Method", method)
	}

	resp, err := c.srv.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(resp.Body)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		scanner := bufio.NewScanner(bytes.NewReader(raw))
		scanner.Buffer(nil, len(raw)+1)

		for scanner.Scan() {
			if data, ok := strings.CutPrefix(scanner.Text(), "data: "); ok {
				raw = []byte(data)
			}
		}
	}

	var reply map[string]json.RawMessage
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &reply); err != nil {
			c.t.Fatalf("%s %s: %d %s", c.path, method, resp.StatusCode, raw)
		}
	}

	return resp.StatusCode, reply
}

func (c *eraClient) result(method string, params map[string]any) map[string]json.RawMessage {
	c.t.Helper()
	status, reply := c.send(method, params, false)

	var result map[string]json.RawMessage
	if status != 200 || reply["error"] != nil || json.Unmarshal(reply["result"], &result) != nil {
		c.t.Fatalf("%s %s as %s (%s): HTTP %d %v", c.path, method, c.agent, c.era, status, reply)
	}

	return result
}

// connect performs Ilekun's discovery for the era and returns the server
// capabilities.
func (c *eraClient) connect() map[string]json.RawMessage {
	c.t.Helper()

	var result map[string]json.RawMessage
	if c.era == modernVersion {
		result = c.result("server/discover", nil)

		var versions []string
		if json.Unmarshal(result["supportedVersions"], &versions) != nil || !slices.Contains(versions, modernVersion) {
			c.t.Fatalf("server/discover versions %s", result["supportedVersions"])
		}
	} else {
		result = c.result("initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "ilekun", "version": "test"}})
		if status, _ := c.send("notifications/initialized", nil, true); status != http.StatusAccepted {
			c.t.Fatalf("notifications/initialized: HTTP %d", status)
		}
	}

	var caps map[string]json.RawMessage
	if json.Unmarshal(result["capabilities"], &caps) != nil {
		c.t.Fatalf("no capabilities in %v", result)
	}

	return caps
}

func TestVerifiedCallerListsWithoutGrantInBothEras(t *testing.T) {
	srv, auth, all, reads := listingServer(t)

	for _, agent := range []string{"relay.gateway", "relay.laptop", "agent-1", strings.Repeat("a", 63) + "." + strings.Repeat("b", 64)} {
		for _, era := range []string{modernVersion, "2025-11-25"} {
			for path, want := range map[string]int{"/mcp": all, "/mcp/read": reads, "/mcp/products/gmail": all, "/mcp/products/gmail/read": reads} {
				c := &eraClient{t: t, srv: srv, path: path, agent: agent, era: era}
				caps := c.connect()
				var extensions map[string]json.RawMessage

				_ = json.Unmarshal(caps["extensions"], &extensions)
				if caps["tools"] == nil || caps["resources"] == nil || extensions[skillsExtension] == nil {
					t.Fatalf("%s %s: capabilities %v", path, era, caps)
				}

				if era != modernVersion {
					c.result("ping", nil) // 2026-07-28 removed ping
				}
				names, pages, cursor := map[string]bool{}, 0, ""

				for {
					params := map[string]any{}
					if cursor != "" {
						params["cursor"] = cursor
					}
					result := c.result("tools/list", params)

					var tools []struct {
						Name        string `json:"name"`
						Annotations struct {
							ReadOnly bool `json:"readOnlyHint"`
						} `json:"annotations"`
					}
					if err := json.Unmarshal(result["tools"], &tools); err != nil {
						t.Fatal(err)
					}

					for _, tool := range tools {
						if strings.HasSuffix(path, "/read") && !tool.Annotations.ReadOnly {
							t.Errorf("%s lists %s", path, tool.Name)
						}
						names[tool.Name] = true
					}

					pages++
					cursor = ""

					_ = json.Unmarshal(result["nextCursor"], &cursor)
					if cursor == "" {
						break
					}
				}

				if len(names) != want || pages < 2 {
					t.Fatalf("%s as %s (%s): %d tools in %d pages, want %d", path, agent, era, len(names), pages, want)
				}

				for method, field := range map[string]string{"prompts/list": "prompts", "resources/list": "resources", "resources/templates/list": "resourceTemplates", "skills/list": "skills"} {
					if result := c.result(method, nil); result[field] == nil {
						t.Errorf("%s %s: no %s in %v", path, method, field, result)
					}
				}

				skill := c.result("resources/read", map[string]any{"uri": "skill://googs/SKILL.md"})
				if !bytes.Contains(skill["contents"], []byte("Googs")) {
					t.Errorf("%s resources/read: %s", path, skill["contents"])
				}

				if got := c.result("skills/get", map[string]any{"uri": "skill://googs/SKILL.md"}); !bytes.Contains(got["skill"], []byte("skill://googs/SKILL.md")) {
					t.Errorf("%s skills/get: %v", path, got)
				}

				checkSkillsList(t, path, c.result("skills/list", nil)["skills"], skill["contents"])
			}
		}
	}

	if checked := auth.capabilities(); len(checked) != 0 {
		t.Fatalf("listing asked Nebartva for capabilities %v", checked)
	}
}

// checkSkillsList asserts the SEP-2640 entry clients copy from: every
// resource has a digest and size matching what resources/read returns, and
// SKILL.md's front matter equals the advertised one (the client rejects the whole
// list over a single entry without resources).
func checkSkillsList(t *testing.T, path string, rawSkills, rawContents json.RawMessage) {
	t.Helper()
	var skills []struct {
		URI         string            `json:"uri"`
		Frontmatter map[string]string `json:"frontmatter"`
		Resources   []struct {
			URI    string `json:"uri"`
			Digest string `json:"digest"`
			Size   int    `json:"size"`
		} `json:"resources"`
	}
	var contents []struct {
		Text string `json:"text"`
	}

	if err := json.Unmarshal(rawSkills, &skills); err != nil || len(skills) != 1 {
		t.Fatalf("%s skills/list: %s (%v)", path, rawSkills, err)
	}

	if err := json.Unmarshal(rawContents, &contents); err != nil || len(contents) != 1 {
		t.Fatalf("%s resources/read: %s (%v)", path, rawContents, err)
	}

	s, text := skills[0], contents[0].Text
	if len(s.Resources) != 1 || s.Resources[0].URI != s.URI {
		t.Fatalf("%s skills/list resources = %+v", path, s.Resources)
	}

	sum := sha256.Sum256([]byte(text))
	if r := s.Resources[0]; r.Digest != "sha256:"+hex.EncodeToString(sum[:]) || r.Size != len(text) {
		t.Fatalf("%s resource %+v does not match the %d bytes served", path, r, len(text))
	}

	want := "---\nname: " + s.Frontmatter["name"] + "\ndescription: " + s.Frontmatter["description"] + "\n---\n"
	if !strings.HasPrefix(text, want) {
		t.Fatalf("%s SKILL.md front matter differs from skills/list: %q", path, text[:min(len(text), 120)])
	}
}

func TestUngrantedToolCallIsDeniedInBothEras(t *testing.T) {
	srv, auth, _, _ := listingServer(t)

	for _, era := range []string{modernVersion, "2025-11-25"} {
		for _, call := range []struct{ path, tool, capability string }{
			{"/mcp/read", "gmail_read_000", "googs.gmail.read"},
			{"/mcp", "gmail_write_000", "googs.gmail.write"},
		} {
			c := &eraClient{t: t, srv: srv, path: call.path, agent: "relay.gateway", era: era}
			c.connect()
			before := len(auth.capabilities())

			args := map[string]any{"account": "personal"}
			if strings.Contains(call.tool, "write") {
				args["request_id"] = "10000000-0000-4000-8000-000000000001"
			}
			status, reply := c.send("tools/call", map[string]any{"name": call.tool, "arguments": args}, false)

			var grant struct {
				Service string `json:"service"`
				Type    string `json:"type"`
			}
			if status != http.StatusForbidden || json.Unmarshal(reply["grant_request"], &grant) != nil || grant.Service != "googs" || grant.Type != call.capability {
				t.Fatalf("%s %s (%s): HTTP %d %v", call.path, call.tool, era, status, reply)
			}

			if checked := auth.capabilities(); len(checked) != before+1 || checked[before] != call.capability {
				t.Fatalf("capabilities checked %v", checked)
			}
		}
	}
}
