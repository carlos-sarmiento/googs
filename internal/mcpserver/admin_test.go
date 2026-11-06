package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/apitokens"
	"github.com/carlos-sarmiento/googs/internal/browserauth"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestAdminTokenLifecycleRequiresHumanAndCSRF(t *testing.T) {
	reg := registry.New()
	if err := registry.Add(reg, registry.Descriptor{ID: "drive.list", Name: "drive_list", Product: "drive", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]string, error) {
		return map[string]string{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	app, srv, _ := sharedApp(t, reg, sharedStore(t))
	auth, err := browserauth.New(browserauth.Config{Issuer: "https://id.example", TrustedProxyIPs: []string{"127.0.0.1"}, AllowedGroups: []string{"admins"}}, "https://googs.example")
	if err != nil {
		t.Fatal(err)
	}
	app.Browser = auth
	store, err := apitokens.Open(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app.Tokens = store
	call := func(method, path, body, csrf, credential string) (int, []byte) {
		t.Helper()
		r, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		r.Host = "googs.example"
		for k, v := range map[string]string{"Remote-Kind": "human", "Remote-Issuer": "https://id.example", "Remote-User": "operator", "Remote-Session": "login", "Remote-Groups": "admins", "Origin": "https://googs.example", "Content-Type": "application/json"} {
			r.Header.Set(k, v)
		}
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		if credential != "" {
			r.Header.Set("Authorization", "Bearer "+credential)
		}
		res, e := srv.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}
	status, b := call("GET", "/api/admin/session", "", "", "")
	if status != 200 {
		t.Fatalf("session %d %s", status, b)
	}
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	_ = json.Unmarshal(b, &session)
	input := `{"name":"Inventory","permissions":[{"account":"personal","action":"drive_list"}]}`
	if status, _ = call("POST", "/api/admin/tokens", input, "", ""); status != 403 {
		t.Fatalf("write without CSRF: %d", status)
	}
	status, b = call("POST", "/api/admin/tokens", input, session.CSRF, "")
	if status != 201 {
		t.Fatalf("create %d %s", status, b)
	}
	var created struct {
		Token  apitokens.Token `json:"token"`
		Secret string          `json:"secret"`
	}
	_ = json.Unmarshal(b, &created)
	if created.Secret == "" {
		t.Fatal("missing once-only secret")
	}
	status, b = call("GET", "/api/admin/tokens", "", "", "")
	if status != 200 || strings.Contains(string(b), created.Secret) {
		t.Fatalf("list leaked secret: %d", status)
	}
	if status, _ = call("GET", "/api/admin/tokens", "", "", created.Secret); status != 401 {
		t.Fatalf("native token became administrator: %d", status)
	}
	if status, _ = call("POST", "/api/tools/drive_list", `{"account":"personal"}`, "", ""); status != 401 {
		t.Fatalf("browser identity became service token: %d", status)
	}
	status, _ = call("PATCH", "/api/admin/tokens/"+created.Token.ID, `{"name":"Inventory","permissions":[{"account":"personal","action":"unknown"}],"revision":1}`, session.CSRF, "")
	if status != 400 {
		t.Fatalf("unknown action saved: %d", status)
	}
	status, _ = call("DELETE", "/api/admin/tokens/"+created.Token.ID, `{"revision":1}`, session.CSRF, "")
	if status != 200 {
		t.Fatalf("revoke: %d", status)
	}
	if _, err = store.Authenticate(context.Background(), created.Secret); err == nil {
		t.Fatal("revoked token still works")
	}
}
