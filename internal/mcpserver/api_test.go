package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/apitokens"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// This validates HTTP/security with a synthetic provider, separately from
// real Google and deployed gateway system checks.
func TestAPIServicePermissionsAndIdempotency(t *testing.T) {
	reg := registry.New()
	var calls atomic.Int64
	err := registry.Add(reg, registry.Descriptor{ID: "drive.create", Name: "drive_create", Product: "drive", Effect: "write", MutatesProvider: true}, func(_ context.Context, a core.Access, _ registry.MutationInput) (map[string]string, error) {
		calls.Add(1)
		if a.Principal.AgentID != "" || a.Principal.ServiceID == "" {
			t.Error("native service became an agent")
		}
		return map[string]string{"id": "created"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	app, srv, authority := sharedApp(t, reg, sharedStore(t))
	app.MaxResult = 1 << 20
	tokens, err := apitokens.Open(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer tokens.Close()
	app.Tokens = tokens
	p := apitokens.Permissions{Accounts: []string{"personal"}, Actions: []string{"drive_create"}}
	token, secret, err := tokens.Create(context.Background(), "service", p, "operator")
	if err != nil {
		t.Fatal(err)
	}
	call := func(path, body, auth, attestation string) (int, string) {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		if attestation != "" {
			req.Header.Set("Nebartva-Request", attestation)
		}
		res, e := srv.Client().Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	body := `{"account":"personal","request_id":"00112233-4455-4677-8899-aabbccddeeff"}`
	for _, auth := range []string{"", "bad"} {
		if status, _ := call("/api/tools/drive_create", body, auth, ""); status != 401 {
			t.Fatalf("bad credential: %d", status)
		}
	}
	if status, _ := call("/api/tools/drive_create", body, secret, "mixed"); status != 401 {
		t.Fatalf("mixed credentials: %d", status)
	}
	for i := 0; i < 2; i++ {
		if status, b := call("/api/tools/drive_create", body, secret, ""); status != 200 {
			t.Fatalf("create %d %s", status, b)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("idempotency: %d effects", calls.Load())
	}
	if status, _ := call("/api/tools/drive_delete", body, secret, ""); status != 403 {
		t.Fatalf("unlisted action: %d", status)
	}
	if status, _ := call("/api/tools/drive_create", strings.Replace(body, "personal", "work", 1), secret, ""); status == 200 {
		t.Fatal("wrong account accepted")
	}
	status, b := call("/api/tools", "", secret, "")
	var catalog struct {
		Tools []actionInfo `json:"tools"`
	}
	if status != 200 || json.Unmarshal([]byte(b), &catalog) != nil || len(catalog.Tools) != 1 {
		t.Fatalf("catalog %d %s", status, b)
	}
	token, err = tokens.Change(context.Background(), token.ID, token.Revision, "service", apitokens.Permissions{Accounts: []string{"personal"}, Actions: []string{"different"}}, false, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := call("/api/tools/drive_create", body, secret, ""); status != 403 {
		t.Fatalf("permission edit not immediate: %d", status)
	}
	_, err = tokens.Change(context.Background(), token.ID, token.Revision, "", apitokens.Permissions{}, true, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if status, _ := call("/api/tools", "", secret, ""); status != 401 {
		t.Fatalf("revocation not immediate: %d", status)
	}
	if authority.checks.Load() != 0 {
		t.Fatal("REST requested Nebartva grants")
	}
}

func TestAPITransfersStayWithTheirTokenAndCurrentPermissions(t *testing.T) {
	reg := registry.New()
	payload := strings.Repeat("large native result", 100)
	if err := registry.Add(reg, registry.Descriptor{ID: "drive.list", Name: "drive_list", Product: "drive", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]string, error) {
		return map[string]string{"value": payload}, nil
	}); err != nil {
		t.Fatal(err)
	}
	app, srv, authority := sharedApp(t, reg, sharedStore(t))
	store, err := apitokens.Open(filepath.Join(t.TempDir(), "tokens.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app.Tokens = store
	p := apitokens.Permissions{Accounts: []string{"personal"}, Actions: []string{"drive_list", "files_transfer_status", "files_release_transfer"}}
	token, secret, err := store.Create(context.Background(), "first", p, "operator")
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := store.Create(context.Background(), "second", p, "operator")
	if err != nil {
		t.Fatal(err)
	}
	request := func(path, body, key string) (int, []byte) {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		r, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		res, e := srv.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}
	status, b := request("/api/tools/drive_list", `{"account":"personal"}`, secret)
	if status != 200 {
		t.Fatalf("result %d %s", status, b)
	}
	var result struct {
		Transfer struct {
			ID  string `json:"transfer_id"`
			URL string `json:"url"`
		} `json:"result_transfer"`
	}
	if json.Unmarshal(b, &result) != nil || !strings.Contains(result.Transfer.URL, "/api/transfers/") {
		t.Fatalf("API descriptor %s", b)
	}
	path := "/api/transfers/" + result.Transfer.ID + "/content"
	args := `{"transfer_id":"` + result.Transfer.ID + `"}`
	for i := 0; i < 100; i++ {
		status, b = request("/api/tools/files_transfer_status", args, secret)
		if status != 200 {
			t.Fatalf("status %d %s", status, b)
		}
		var d struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(b, &d)
		if d.Status == "ready" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status, _ = request(path, "", other); status == 200 {
		t.Fatal("different token downloaded owned result")
	}
	if status, b = request(path, "", secret); status != 200 || !strings.Contains(string(b), payload) {
		t.Fatalf("download %d %s", status, b)
	}
	p.Actions = []string{"files_transfer_status", "files_release_transfer"}
	_, err = store.Change(context.Background(), token.ID, token.Revision, token.Name, p, false, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if status, _ = request(path, "", secret); status != 403 {
		t.Fatalf("removed underlying action still downloaded: %d", status)
	}
	if status, _ = request("/api/tools/files_transfer_status", args, secret); status != 403 {
		t.Fatalf("status bypassed removed action: %d", status)
	}
	if authority.checks.Load() != 0 {
		t.Fatal("native transfer requested Nebartva grant")
	}
}
