package main

import (
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestHTTPServerAcceptsRelayedAttestationHeaders(t *testing.T) {
	attestation := strings.Repeat("a", 32<<10)
	padding := strings.Repeat("p", 30<<10)
	srv := newHTTPServer("", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Nebartva-Request") != attestation || r.Header.Get("X-Padding") != padding {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(listener)
	t.Cleanup(func() { srv.Close() })
	for _, tc := range []struct {
		name  string
		extra int
		code  int
	}{{"64 KiB head", 0, http.StatusOK}, {"oversized head", 64 << 10, http.StatusRequestHeaderFieldsTooLarge}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+listener.Addr().String()+"/mcp", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Nebartva-Request", attestation)
		req.Header.Set("X-Padding", padding)
		if tc.extra > 0 {
			req.Header.Set("X-Extra", strings.Repeat("x", tc.extra))
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(tc.name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Fatalf("%s: HTTP %d, want %d", tc.name, resp.StatusCode, tc.code)
		}
	}
}
