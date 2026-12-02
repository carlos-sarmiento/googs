package browserauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testOrigin = "https://googs.example"

func testAuth(t *testing.T, origin string) *Auth {
	t.Helper()
	a, e := New(Config{Issuer: "https://id.example", TrustedProxyIPs: []string{"127.0.0.1", "192.0.2.10"}, AllowedGroups: []string{"admins"}}, origin)
	if e != nil {
		t.Fatal(e)
	}
	return a
}

// humanRequest builds a gateway-authenticated console request from the given
// socket peer and Host, with the exact single-valued identity headers the
// contract requires.
func humanRequest(peer, host string) *http.Request {
	r := httptest.NewRequest("GET", "/api/admin/session", nil)
	r.RemoteAddr = peer
	r.Host = host
	for k, v := range map[string]string{"Remote-Kind": "human", "Remote-Issuer": "https://id.example", "Remote-User": "123", "Remote-Session": "login", "Remote-Groups": "admins"} {
		r.Header.Set(k, v)
	}
	return r
}

// TestProxyPeerIsTheTrustBoundary: with the Host comparison gone, any Host the
// proxy forwards is admitted, and trust comes only from the real socket peer,
// never from X-Forwarded-For.
func TestProxyPeerIsTheTrustBoundary(t *testing.T) {
	a := testAuth(t, testOrigin)
	for _, host := range []string{"googs.example", "other.example", "googs.internal:8080", "10.0.0.5:9000", "127.0.0.1:8080", "googs.example.", ""} {
		for _, peer := range []string{"127.0.0.1:1234", "192.0.2.10:443"} {
			if _, e := a.Verify(humanRequest(peer, host)); e != nil {
				t.Errorf("trusted peer %q with Host %q rejected: %v", peer, host, e)
			}
		}
	}
	// A client behind the proxy may name any peer in X-Forwarded-For: the proxy
	// peer still decides, so the request is accepted.
	for _, forwarded := range []string{"203.0.113.9", "203.0.113.9, 198.51.100.7", "127.0.0.1"} {
		r := humanRequest("127.0.0.1:1234", "googs.example")
		r.Header.Set("X-Forwarded-For", forwarded)
		if _, e := a.Verify(r); e != nil {
			t.Errorf("trusted peer with X-Forwarded-For %q rejected: %v", forwarded, e)
		}
	}
	// An untrusted peer cannot claim the proxy address in X-Forwarded-For or
	// Forwarded: only the socket peer is trusted.
	for _, header := range [][2]string{{"X-Forwarded-For", "127.0.0.1"}, {"X-Forwarded-For", "203.0.113.9, 192.0.2.10"}, {"Forwarded", "for=192.0.2.10"}, {"X-Real-IP", "127.0.0.1"}} {
		for _, peer := range []string{"127.0.0.2:1234", "198.51.100.7:44333"} {
			r := humanRequest(peer, "googs.example")
			r.Header.Set(header[0], header[1])
			if _, e := a.Verify(r); e == nil {
				t.Errorf("untrusted peer %q accepted with %s: %s", peer, header[0], header[1])
			}
		}
	}
}

// TestPublicOriginIsOneSpelling: startup accepts only the serialization a
// browser sends, apart from one optional trailing slash, and refuses everything
// else with the exact spelling to configure. The comparator uses that value
// byte-for-byte; the incoming Origin header is never normalised.
func TestPublicOriginIsOneSpelling(t *testing.T) {
	for _, config := range []string{"https://googs.example", "https://googs.example/"} {
		a := testAuth(t, config)
		if a.Origin != testOrigin {
			t.Errorf("config %q stored as %q, want %q", config, a.Origin, testOrigin)
		}
	}
	for _, tc := range []struct{ config, want string }{
		{"https://%63ases.example", "use \"https://cases.example\""},
		{"https://Googs.example", "use \"https://googs.example\""},
		{"HTTPS://googs.example", "use \"https://googs.example\""},
		{"https://googs.example:443", "use \"https://googs.example\""},
		{"https://googs.example//", "use \"https://googs.example\""},
	} {
		_, e := New(Config{Issuer: "https://id.example", TrustedProxyIPs: []string{"127.0.0.1"}, AllowedGroups: []string{"admins"}}, tc.config)
		if e == nil || !strings.Contains(e.Error(), tc.want) {
			t.Errorf("config %q error %v, want it to name %s", tc.config, e, tc.want)
		}
	}
	for _, config := range []string{"", "http://googs.example", "https://", "https://user@googs.example", "https://googs.example/admin", "https://googs.example?x=1", "https://googs.example#f", "https://googs.example:0", "https://googs.example:abc", "https://ca%20s.example", "https://%zz.example", "//googs.example"} {
		if _, e := New(Config{Issuer: "https://id.example", TrustedProxyIPs: []string{"127.0.0.1"}, AllowedGroups: []string{"admins"}}, config); e == nil {
			t.Errorf("accepted public origin %q", config)
		}
	}

	// The Origin a browser actually sends is accepted for a write, while every
	// near-miss is refused: the header is compared, never repaired.
	a := testAuth(t, "https://googs.example/")
	r := humanRequest("127.0.0.1:1234", "googs.internal:8080")
	h, e := a.Verify(r)
	if e != nil {
		t.Fatal(e)
	}
	r.Method = "POST"
	r.Header.Set("Origin", testOrigin)
	r.Header.Set("X-CSRF-Token", a.CSRF(h))
	if e = a.CheckCSRF(r, h); e != nil {
		t.Errorf("exact Origin from an alias Host rejected: %v", e)
	}
	for _, tc := range []struct {
		name    string
		origins []string
	}{
		{"slash-suffixed", []string{"https://googs.example/"}},
		{"duplicate", []string{testOrigin, testOrigin}},
		{"null", []string{"null"}},
		{"absent", nil},
		{"foreign", []string{"https://evil.example"}},
	} {
		c := r.Clone(r.Context())
		c.Header.Del("Origin")
		for _, o := range tc.origins {
			c.Header.Add("Origin", o)
		}
		if e = a.CheckCSRF(c, h); e == nil {
			t.Errorf("CSRF accepted %s Origin", tc.name)
		}
	}
}
