// Command containersmoke validates real server startup and file staging without
// production credentials. It is present only in the Docker validation target.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/carlos-sarmiento/googs/internal/config"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/oauthclient"
	"github.com/carlos-sarmiento/googs/internal/secrets"
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var (
	errNonzeroIDs         = errors.New("smoke test requires a nonzero UID and GID")
	errSecretLeaked       = errors.New("smoke credentials leaked plaintext client secret")
	errNotReady           = errors.New("server did not become ready")
	errKalipNotFetched    = errors.New("entrypoint did not fetch configuration from Kalip")
	errKalipConfigMode    = errors.New("Kalip config must be installed privately as mode0600") //nolint:staticcheck // ST1005: existing message text is preserved byte-for-byte; "Kalip" is a proper noun.
	errPrepareUploadHTTP  = errors.New("prepare upload HTTP")
	errPrepareUploadReply = errors.New("invalid prepare upload response")
	errUploadHTTP         = errors.New("upload HTTP")
	errNotPersisted       = errors.New("binary staged bytes were not persisted intact")
)

// wrap returns err wrapped with %w so the text printed to stderr stays
// identical; nil stays nil.
func wrap(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w", err)
}

func run(ctx context.Context) error {
	if os.Getuid() == 0 || os.Getgid() == 0 {
		return errNonzeroIDs
	}

	fmt.Printf("uid=%d gid=%d\n", os.Getuid(), os.Getgid())
	home := "/config/google"
	resolver := config.NewResolver(config.Env{HomeOverride: home}, config.UserDirs{GOOS: runtime.GOOS, HomeDir: func() (string, error) { return home, nil }})

	layout, err := resolver.Resolve(config.PathKindConfig, config.PathKindData, config.PathKindState, config.PathKindCache)
	if err != nil {
		return wrap(err)
	}

	store, err := secrets.Open(secrets.OpenOptions{Layout: layout, Config: config.NewConfigStore(layout), Backend: "file", Password: "synthetic-keyring-password", PasswordSet: true, GOOS: runtime.GOOS, IsTTY: false, OpenTimeout: time.Second, LockTimeout: time.Second})
	if err != nil {
		return wrap(err)
	}

	credentials, err := oauthclient.NewCredentialsStore(config.NewClientCredentialsStore(layout), store)
	if err != nil {
		return wrap(err)
	}

	if err = credentials.Write("default", config.ClientCredentials{ClientID: "synthetic-client", ClientSecret: "synthetic-secret"}, false); err != nil {
		return wrap(err)
	}

	metadata, err := config.NewClientCredentialsStore(layout).ReadMetadata("default")
	if err != nil {
		return wrap(err)
	}

	if metadata.ClientSecret != "" {
		return errSecretLeaked
	}

	if err = store.SetToken("default", "synthetic@example.invalid", secrets.Token{Subject: "123", Email: "synthetic@example.invalid", RefreshToken: "synthetic-refresh", AccessToken: "synthetic-access", AccessTokenExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		return wrap(err)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return wrap(err)
	}
	// Nebartva authorities are HTTPS only, so the synthetic authority serves
	// TLS with a throwaway certificate the server trusts through nebartva.ca_file
	// (the resource package ignores SSL_CERT_FILE and the system store).
	certificate, caFile, err := syntheticCertificate()
	if err != nil {
		return wrap(err)
	}

	authority := &http.Server{ReadHeaderTimeout: time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{certificate}}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal := core.Principal{AgentID: "smoke", RuntimeID: "smoke", SessionFingerprint: "smoke-session"}

		result := map[string]any{"version": nebartva.AuthorizeVersion, "allowed": true, "retry": false, "grant_id": "synthetic", "scope": "session", "expires_at": time.Now().Add(time.Hour).Unix(), "principal": principal}
		if r.URL.Path == "/v1/request-authenticate" {
			result = map[string]any{"version": nebartva.AuthenticateVersion, "authenticated": true, "retry": false, "agent_id": "smoke", "expires_at": time.Now().Add(time.Hour).Unix(), "principal": principal}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})}

	go func() { _ = authority.ServeTLS(listener, "", "") }()

	defer authority.Close()
	configuration := fmt.Sprintf(`listen: :8080
public_origin: https://synthetic.invalid
profile: smoke
nebartva:
  authority_url: https://%s
  service_token: synthetic-service-token-at-least-32-chars
  validation_token: synthetic-callback-token-at-least-32-chars
  ca_file: %s
accounts:
  smoke:
    client: default
    selector: synthetic@example.invalid
    subject: "123"
credentials:
  directory: /config/google
  backend: file
  keyring_password: synthetic-keyring-password
state:
  directory: /var/lib/googs
browser:
  # The MCP surface admits only a configured proxy socket peer. This smoke
  # calls the listener over loopback, so loopback stands in for the reverse proxy.
  trusted_proxy_ips: ["127.0.0.1"]
  allowed_groups: ["admins"]
`, listener.Addr().String(), caFile)
	// Exercise the published image entrypoint, including its real Kalip helper.
	fetched := make(chan struct{}, 1)

	kalipListener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return wrap(err)
	}

	kalip := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/config.yaml" || r.Header.Get("Authorization") != "Bearer synthetic-kalip-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		select {
		case fetched <- struct{}{}:
		default:
		}

		w.Header().Set("Content-Type", "application/yaml")
		_, _ = io.WriteString(w, configuration)
	})}

	go func() { _ = kalip.Serve(kalipListener) }()

	defer kalip.Close()

	if err = os.WriteFile("/config/kalip-token", []byte("synthetic-kalip-token"), 0o600); err != nil {
		return wrap(err)
	}
	// Non-server commands must remain available even if deployment bootstrap
	// variables are incomplete (e.g. an operator checking the image version).
	version := exec.CommandContext(ctx, "/app/container-entrypoint", "version")

	version.Env = append(os.Environ(), "KALIP_INIT_URL=invalid")
	if output, e := version.CombinedOutput(); e != nil {
		return fmt.Errorf("non-server entrypoint: %w: %s", e, output)
	}

	serverCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(serverCtx, "/app/container-entrypoint", "serve", "--config", "/config/config.yaml")

	cmd.Env = append(os.Environ(), "KALIP_INIT_URL=http://"+kalipListener.Addr().String()+"/config.yaml", "KALIP_INIT_DESTINATION=/config/config.yaml", "KALIP_INIT_TOKEN_FILE=/config/kalip-token")
	cmd.Stdout = os.Stdout

	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		return wrap(err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	defer func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)

		select {
		case waitErr := <-done:
			_ = waitErr // the server is being stopped; its exit status is irrelevant here.
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
		}
	}()
	client := &http.Client{Timeout: 5 * time.Second}
	ready := false

	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); {
		resp, e := getReady(ctx, client)
		if e == nil {
			_ = resp.Body.Close()

			if resp.StatusCode == 200 {
				ready = true
				break
			}
		}

		select {
		case e := <-done:
			return fmt.Errorf("server exited before readiness: %w", e)
		default:
		}

		time.Sleep(100 * time.Millisecond)
	}

	if !ready {
		return errNotReady
	}

	select {
	case <-fetched:
	default:
		return errKalipNotFetched
	}

	installed, e := os.Stat("/config/config.yaml")
	if e != nil || installed.Mode().Perm() != 0o600 {
		return errKalipConfigMode
	}
	content := []byte{0, 255, 1, 2, 3}
	hash := sha256.Sum256(content)
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "files_prepare_upload", "arguments": map[string]any{"operation": "googs.upload.photos.upload", "context": map[string]any{"arguments": map[string]any{"account": "smoke", "request_id": "00112233-4455-4677-8899-aabbccddeeff", "upload_ids": []any{nil}}, "slot": "/upload_ids/0"}, "filename": "synthetic.png", "mime_type": "image/png", "size_bytes": len(content), "sha256": base64.RawURLEncoding.EncodeToString(hash[:])}}})
	req, _ := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:8080/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	req.Header.Set("Nebartva-Request", "synthetic")

	response, err := client.Do(req)
	if err != nil {
		return wrap(err)
	}
	data, err := io.ReadAll(response.Body)
	_ = response.Body.Close()

	if err != nil {
		return wrap(err)
	}

	if response.StatusCode != 200 {
		return fmt.Errorf("%w %d: %s", errPrepareUploadHTTP, response.StatusCode, data)
	}

	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "data: ") {
			data = []byte(strings.TrimPrefix(line, "data: "))
			break
		}
	}

	var reply struct {
		Result struct {
			IsError bool `json:"isError"`
			Content struct {
				ID string `json:"transfer_id"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err = json.Unmarshal(data, &reply); err != nil || reply.Result.IsError || reply.Result.Content.ID == "" {
		return fmt.Errorf("%w: %s", errPrepareUploadReply, data)
	}
	id := reply.Result.Content.ID
	req, _ = http.NewRequestWithContext(ctx, "PUT", "http://127.0.0.1:8080/mcp/transfers/"+id+"/content", bytes.NewReader(content))
	req.Header.Set("Content-Type", "application/octet-stream")
	claimed, _ := json.Marshal(map[string]any{"request": map[string]any{"body_sha256": base64.RawURLEncoding.EncodeToString(hash[:])}})
	req.Header.Set("Nebartva-Request", "e30."+base64.RawURLEncoding.EncodeToString(claimed)+".signature")

	response, err = client.Do(req)
	if err != nil {
		return wrap(err)
	}
	data, err = io.ReadAll(response.Body)
	_ = response.Body.Close()

	if err != nil {
		return wrap(err)
	}

	if response.StatusCode != 200 {
		return fmt.Errorf("%w %d: %s", errUploadHTTP, response.StatusCode, data)
	}

	persisted, err := os.ReadFile(filepath.Join("/var/lib/googs/transfers/shared-v1", id+".content")) //nolint:gosec // G304: fixed staging directory; id is the transfer ID issued by the server under test.
	if err != nil || !bytes.Equal(content, persisted) {
		return errNotPersisted
	}

	fmt.Println("PASS validation: arbitrary UID, Kalip mode0600, encrypted fixture credentials, SQLite, native MCP and shared staging; authority/provider dependencies are synthetic")

	return nil
}

// getReady issues one readiness probe; it is client.Get with the caller's context.
func getReady(ctx context.Context, client *http.Client) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:8080/readyz", nil)
	if err != nil {
		return nil, wrap(err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, wrap(err)
	}

	return resp, nil
}

// syntheticCertificate creates a self-signed certificate for 127.0.0.1 and
// writes it as the CA bundle the server under test trusts.
func syntheticCertificate() (tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, "", wrap(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "synthetic-nebartva"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, "", wrap(err)
	}

	path := "/config/synthetic-nebartva-ca.pem"
	if err = os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		return tls.Certificate{}, "", wrap(err)
	}

	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, path, nil
}
