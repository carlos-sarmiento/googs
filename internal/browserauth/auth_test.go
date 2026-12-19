package browserauth

import (
	"context"
	"net/http/httptest"
	"testing"
)

func TestHumanIdentityAndSubjectBoundCSRF(t *testing.T) {
	a, e := New(Config{TrustedProxyIPs: []string{"127.0.0.1"}, AllowedGroups: []string{"admins"}}, "https://googs.example")
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequestWithContext(context.Background(), "PATCH", "https://googs.example/api/admin/tokens/one", nil)

	r.RemoteAddr = "127.0.0.1:1234"
	for k, v := range map[string]string{"Remote-User": "123", "Remote-Groups": "users, admins", "Remote-Name": "Alice Smith", "Origin": "https://googs.example"} {
		r.Header.Set(k, v)
	}

	h, e := a.Verify(r)
	if e != nil {
		t.Fatal(e)
	}

	if h.Subject != "123" || h.Name != "Alice Smith" {
		t.Fatalf("identity %+v", h)
	}
	csrf := a.CSRF(h)
	r.Header.Set("X-CSRF-Token", csrf)

	if e = a.CheckCSRF(r, h); e != nil {
		t.Fatal(e)
	}

	for _, tc := range []struct{ key, value string }{{"Authorization", "Bearer native"}, {"Nebartva-Request", "attestation"}, {"Agent-Session", "s"}, {"Remote-Groups", "admins,admins"}, {"Remote-Groups", "admins,"}, {"Remote-Groups", "users"}, {"Remote-Groups", ""}, {"Remote-User", ""}} {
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

	h.Subject = "456"
	if e = a.CheckCSRF(r, h); e == nil {
		t.Fatal("CSRF crossed users")
	}
}

func TestConfiguredHeaderNames(t *testing.T) {
	cfg := Config{TrustedProxyIPs: []string{"127.0.0.1"}, AllowedGroups: []string{"admins"}, Headers: Headers{User: "X-Authentik-Username", Name: "none", Groups: "X-Authentik-Groups", GroupSeparator: "|"}}

	a, e := New(cfg, "https://googs.example")
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequestWithContext(context.Background(), "GET", "https://googs.example/api/admin/session", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("X-Authentik-Username", "alice")
	r.Header.Set("X-Authentik-Groups", "users|admins")
	r.Header.Set("Remote-Name", "ignored")

	h, e := a.Verify(r)
	if e != nil {
		t.Fatal(e)
	}

	if h.Subject != "alice" || h.Name != "" {
		t.Fatalf("identity %+v", h)
	}

	r.Header.Del("X-Authentik-Username")
	r.Header.Set("Remote-User", "alice")

	if _, e = a.Verify(r); e == nil {
		t.Fatal("read the default user header after it was renamed")
	}

	for _, bad := range []Headers{{GroupSeparator: "/"}, {User: "bad header"}, {Groups: "X:Y"}} {
		if e := (Config{TrustedProxyIPs: []string{"127.0.0.1"}, AllowedGroups: []string{"admins"}, Headers: bad}).Validate(); e == nil {
			t.Errorf("accepted headers %+v", bad)
		}
	}
}

func TestDisplayName(t *testing.T) {
	for raw, want := range map[string]string{"Alice Smith": "Alice Smith", "Alice%20Sm%C3%ADth": "Alice Smíth", "%zz": "", " padded": "", "a\u200bb": ""} {
		r := httptest.NewRequestWithContext(context.Background(), "GET", "/", nil)
		r.Header.Set("Remote-Name", raw)

		if got := displayName(r.Header, "Remote-Name"); got != want {
			t.Errorf("displayName(%q) = %q, want %q", raw, got, want)
		}
	}
}
