package acceptance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/ledger"
	"github.com/carlos-sarmiento/googs/internal/mcpserver"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services/photos"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type provider struct{ client *http.Client }

func (p provider) Client(core.Account, ...string) (*http.Client, error) { return p.client, nil }
func TestPhotosPickerEndToEnd(t *testing.T) {
	image := bytes.Repeat([]byte{0xff, 0xd8, 0, 0x81, 0x82, 0x83}, 1024)
	videoSize := int64(33 << 20)
	var googleCalls atomic.Int64
	var base string

	google := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		googleCalls.Add(1)

		switch {
		case r.Method == "POST" && r.URL.Path == "/sessions":
			json.NewEncoder(w).Encode(map[string]any{"id": "selection", "pickerUri": "https://photos.google.com/picker/synthetic", "mediaItemsSet": false, "pollingConfig": map[string]string{"pollInterval": "0.001s", "timeoutIn": "60s"}})
		case r.URL.Path == "/sessions/selection":
			json.NewEncoder(w).Encode(map[string]any{"id": "selection", "mediaItemsSet": true})
		case r.URL.Path == "/mediaItems":
			if r.URL.Query().Get("sessionId") != "selection" {
				t.Error("missing picker session binding")
			}
			start, end, next := 0, 100, "second"

			switch r.URL.Query().Get("pageToken") {
			case "second":
				start, end, next = 100, 200, "third"
			case "third":
				start, end, next = 200, 201, ""
			}
			items := []map[string]any{}

			for i := start; i < end; i++ {
				id := fmt.Sprintf("photo-%d", i)

				kind, typ, name, url := "PHOTO", "image/jpeg", id+".jpg", base+"/image"
				if i == 199 {
					kind, typ, name, url = "VIDEO", "video/mp4", "video.mp4", base+"/video"
				}

				items = append(items, map[string]any{"id": id, "type": kind, "mediaFile": map[string]any{"baseUrl": url, "mimeType": typ, "filename": name}})
			}

			json.NewEncoder(w).Encode(map[string]any{"mediaItems": items, "nextPageToken": next})
		case r.URL.Path == "/image=d":
			w.Write(image)
		case r.URL.Path == "/video=dv":
			_, _ = io.CopyN(w, repeatReader{0x91}, videoSize)
		default:
			http.NotFound(w, r)
		}
	}))
	defer google.Close()
	base = google.URL
	var deny atomic.Bool

	authority := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input map[string]json.RawMessage
		if e := json.NewDecoder(r.Body).Decode(&input); e != nil {
			t.Fatal(e)
		}
		var attestation string
		json.Unmarshal(input["request_attestation"], &attestation)

		if len(input["observed_request"]) == 0 {
			t.Error("missing request binding")
		}

		principal := core.Principal{AgentID: "test", RuntimeID: "test", SessionFingerprint: "session"}
		if attestation == "other-session" {
			principal.SessionFingerprint = "other"
		}

		if r.URL.Path == "/v1/request-authenticate" {
			json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthenticateVersion, "authenticated": true, "retry": false, "agent_id": "test", "expires_at": time.Now().Add(time.Hour).Unix(), "principal": principal})
			return
		}

		if deny.Load() {
			json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthorizeVersion, "allowed": false, "reason": "grant_revoked", "retry": false, "expires_at": nil})
			return
		}

		json.NewEncoder(w).Encode(map[string]any{"version": nebartva.AuthorizeVersion, "allowed": true, "retry": false, "grant_id": "grant", "scope": "session", "expires_at": time.Now().Add(time.Hour).Unix(), "principal": principal})
	}))
	defer authority.Close()

	authConfig, e := nebartvaresource.LoadConfig(map[string]any{"authority_url": authority.URL, "service_id": "googs", "service_token": "synthetic-service-token-0123456789abcdef", "validation_token": "synthetic-validation-token-0123456789ab"})
	if e != nil {
		t.Fatal(e)
	}
	auth := nebartva.New(authConfig, nebartvaresource.WithTransport(authority.Client().Transport))
	dir := t.TempDir()

	store, e := transfers.Open(filepath.Join(dir, "files"), "http://placeholder", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()

	led, e := ledger.Open(filepath.Join(dir, "ledger.db"), 7*24*time.Hour, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer led.Close()
	reg := registry.New()

	service := photos.Service{Accounts: provider{google.Client()}, Transfers: store, PickerOptions: []googleapi.PhotosPickerClientOption{googleapi.WithPhotosPickerBaseURL(google.URL)}}
	if e = service.Register(reg); e != nil {
		t.Fatal(e)
	}

	if e = mcpserver.RegisterTransfers(reg, store); e != nil {
		t.Fatal(e)
	}

	app := &mcpserver.Server{Registry: reg, Accounts: map[string]core.Account{"personal": {Alias: "personal", Selector: "synthetic@example.invalid", Subject: "123"}}, Authority: auth, Profile: "test", PublicOrigin: "https://googs.example", TrustedProxyIPs: []string{"127.0.0.1"}, Transfers: store, Ledger: led}
	if e = app.Init(); e != nil {
		t.Fatal(e)
	}

	srv := httptest.NewServer(app)
	defer srv.Close()
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		args["account"] = "personal"
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
		request, _ := http.NewRequestWithContext(t.Context(), "POST", srv.URL+"/mcp", bytes.NewReader(data))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		request.Header.Set("MCP-Protocol-Version", "2025-06-18")
		request.Header.Set("Nebartva-Request", "session")

		response, doErr := srv.Client().Do(request)
		if doErr != nil {
			t.Fatal(doErr)
		}
		defer response.Body.Close()

		b, _ := io.ReadAll(response.Body)
		if response.StatusCode != 200 {
			t.Fatalf("%s HTTP %d: %s", name, response.StatusCode, b)
		}

		if strings.HasPrefix(string(b), "event:") || strings.HasPrefix(string(b), "data:") {
			for _, line := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(line, "data: ") {
					b = []byte(strings.TrimPrefix(line, "data: "))
					break
				}
			}
		}

		var rpc map[string]any
		if e = json.Unmarshal(b, &rpc); e != nil {
			t.Fatalf("%s response %s: %v", name, b, e)
		}

		result, ok := rpc["result"].(map[string]any)
		if !ok || result["isError"] == true {
			t.Fatalf("%s failed: %s", name, b)
		}

		content, ok := result["structuredContent"].(map[string]any)
		if !ok {
			t.Fatalf("missing structured result: %s", b)
		}

		return content
	}

	created := call("photos_picker_create", map[string]any{"request_id": "10000000-0000-4000-8000-000000000001", "max_items": 201})
	if created["pickerUri"] == nil {
		t.Fatal("missing user handoff URI")
	}

	call("photos_picker_wait", map[string]any{"session_id": "selection", "timeout_ms": 1000})
	listed := call("photos_picker_list", map[string]any{"session_id": "selection", "all_pages": true, "page_size": 100})

	items := listed["items"].([]any)
	if len(items) != 201 || listed["complete"] != true {
		t.Fatalf("incomplete selection: %d", len(items))
	}

	for _, item := range items {
		if item.(map[string]any)["mediaFile"].(map[string]any)["baseUrl"] != nil {
			t.Fatal("credential-bearing media URL exposed")
		}
	}

	for _, tc := range []struct {
		id     string
		size   int64
		digest string
	}{{"photo-200", int64(len(image)), hashBytes(image)}, {"photo-199", videoSize, hashRepeat(0x91, videoSize)}} {
		prepared := call("photos_picker_download", map[string]any{"session_id": "selection", "media_item_id": tc.id})
		id := prepared["transfer_id"].(string)
		deadline := time.Now().Add(10 * time.Second)

		var status map[string]any
		for {
			status = call("files_transfer_status", map[string]any{"transfer_id": id})
			if status["status"] == "ready" {
				break
			}

			if status["status"] == "failed" || time.Now().After(deadline) {
				t.Fatalf("transfer failed: %+v", status)
			}

			time.Sleep(time.Millisecond)
		}

		if status["sha256"] != tc.digest || int64(status["size_bytes"].(float64)) != tc.size {
			t.Fatal("incorrect transfer metadata")
		}
		get := func(token, query string) (int, []byte) {
			request, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/mcp/transfers/"+id+"/content"+query, nil)
			request.Header.Set("Nebartva-Request", token)

			response, doErr := srv.Client().Do(request)
			if doErr != nil {
				t.Fatal(doErr)
			}
			defer response.Body.Close()

			b, readErr := io.ReadAll(response.Body)
			if readErr != nil {
				t.Fatal(readErr)
			}

			return response.StatusCode, b
		}

		code, b := get("session", "")
		if code != 200 || int64(len(b)) != tc.size || hashBytes(b) != tc.digest {
			t.Fatalf("download integrity failed: %d %d", code, len(b))
		}

		if code, _ = get("other-session", ""); code != 404 {
			t.Fatalf("cross-session access: %d", code)
		}

		if code, b = get("session", "?offset=1&length=3"); code != 206 || len(b) != 3 {
			t.Fatal("signed resume failed")
		}

		deny.Store(true)

		if code, _ = get("session", ""); code != 403 {
			t.Fatalf("revoked grant served cached bytes: %d", code)
		}

		deny.Store(false)
	}
	before := googleCalls.Load()

	deny.Store(true)
	data := []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"photos_picker_get","arguments":{"account":"personal","session_id":"selection"}}}`)
	request, _ := http.NewRequestWithContext(t.Context(), "POST", srv.URL+"/mcp", bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Nebartva-Request", "session")

	response, e := srv.Client().Do(request)
	if e != nil {
		t.Fatal(e)
	}

	response.Body.Close()

	if response.StatusCode != 403 || googleCalls.Load() != before {
		t.Fatal("denied request reached Google")
	}
}

type repeatReader struct{ b byte }

func (r repeatReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = r.b
	}

	return len(p), nil
}
func hashBytes(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func hashRepeat(b byte, n int64) string {
	h := sha256.New()
	io.CopyN(h, repeatReader{b}, n)

	return hex.EncodeToString(h.Sum(nil))
}
