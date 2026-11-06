package browserauth

import (
	"net/http/httptest"
	"testing"
)

func TestHumanIdentityAndSessionBoundCSRF(t *testing.T) {
	a, e := New(Config{Issuer: "https://id.example", TrustedProxyIPs: []string{"127.0.0.1"}, AllowedGroups: []string{"admins"}}, "https://googs.example")
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("PATCH", "https://googs.example/api/admin/tokens/one", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	for k, v := range map[string]string{"Remote-Kind": "human", "Remote-Issuer": "https://id.example", "Remote-User": "123", "Remote-Session": "session", "Remote-Groups": "admins", "Origin": "https://googs.example"} {
		r.Header.Set(k, v)
	}
	h, e := a.Verify(r)
	if e != nil {
		t.Fatal(e)
	}
	csrf := a.CSRF(h)
	r.Header.Set("X-CSRF-Token", csrf)
	if e = a.CheckCSRF(r, h); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct{ key, value string }{{"Remote-Kind", "agent"}, {"Authorization", "Bearer native"}, {"Nebartva-Request", "attestation"}, {"Remote-Issuer", "https://wrong.example"}, {"Remote-Groups", "admins,admins"}, {"Remote-Groups", "admins,"}, {"Remote-Groups", "users"}, {"Remote-Session", ""}} {
		c := r.Clone(r.Context())
		c.Header.Set(tc.key, tc.value)
		if _, e = a.Verify(c); e == nil {
			t.Fatalf("accepted %s=%s", tc.key, tc.value)
		}
	}
	c := r.Clone(r.Context())
	c.RemoteAddr = "127.0.0.2:1234"
	if _, e = a.Verify(c); e == nil {
		t.Fatal("trusted forged headers from untrusted peer")
	}
	c = r.Clone(r.Context())
	c.Header.Add("Remote-User", "other")
	if _, e = a.Verify(c); e == nil {
		t.Fatal("accepted repeated identity")
	}
	for _, tc := range []struct{ key, value string }{{"Origin", "https://evil.example"}, {"X-CSRF-Token", "invalid"}, {"Sec-Fetch-Site", "cross-site"}} {
		c = r.Clone(r.Context())
		c.Header.Set(tc.key, tc.value)
		if e = a.CheckCSRF(c, h); e == nil {
			t.Fatal("CSRF accepted", tc.key)
		}
	}
	h.Session = "another-session"
	if e = a.CheckCSRF(r, h); e == nil {
		t.Fatal("CSRF crossed sessions")
	}
}
