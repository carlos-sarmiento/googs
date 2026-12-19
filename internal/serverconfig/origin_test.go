package serverconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadOrigin(t *testing.T, origin string) error {
	t.Helper()
	data := strings.Replace(validConfig, "public_origin: https://googs.example", "public_origin: \""+origin+"\"", 1)

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)

	return err
}

// public_origin is compared byte for byte with the Origin header, so the real
// loader accepts only spellings a browser sends and refuses every host a
// browser would never put in an Origin, without guessing a replacement.
func TestLoadAcceptsOnlyBrowserOrigins(t *testing.T) {
	for _, origin := range []string{"https://googs.example", "https://googs.example/", "https://googs.example:8443", "https://googs.example.", "https://[2001:db8::1]", "https://192.0.2.1"} {
		if err := loadOrigin(t, origin); err != nil {
			t.Errorf("refused browser origin %q: %v", origin, err)
		}
	}

	for _, tc := range []struct{ origin, want string }{
		{"https://0x7f000001", "https://127.0.0.1"},
		{"https://127.1", "https://127.0.0.1"},
		{"https://googs.example:08443", "https://googs.example:8443"},
	} {
		err := loadOrigin(t, tc.origin)
		if err == nil || !strings.Contains(err.Error(), "use \""+tc.want+"\"") {
			t.Errorf("origin %q: error %v, want it to name %s", tc.origin, err, tc.want)
		}
	}

	for _, origin := range []string{
		"https://site.0xfffffffffffffffffffff",
		"https://site.99999999999999999999999",
		"https://ex.09",
		"https://1_2.1",
		"https://a<b.example",
		"https://a>b.example",
		"https://a^b.example",
		"https://a|b.example",
		"https://a%00b.example",
		"https://a%7fb.example",
		"https://[fe80::1%25eth0]",
	} {
		err := loadOrigin(t, origin)
		if err == nil {
			t.Errorf("accepted origin %q no browser sends", origin)
			continue
		}

		if strings.Contains(err.Error(), "use ") {
			t.Errorf("origin %q: error %v guesses a replacement", origin, err)
		}
	}
}

// Startup errors reach container logs, and a pasted origin can carry a
// credential: the error never repeats the configured value.
func TestLoadNeverEchoesARejectedOrigin(t *testing.T) {
	const sentinel = "s3cr3t-sentinel-7Hq"
	for _, origin := range []string{
		"https://user:" + sentinel + "@googs.example",
		"https://googs.example/?token=" + sentinel,
		"https://googs.example/#" + sentinel,
		"https://googs.example/" + sentinel,
		"https://Googs.example/" + sentinel,
		"https://" + sentinel + "<.example",
		// A Unicode username reaches the Punycode branch; the password must not
		// surface as the "port" of a suggestion.
		"https://usér:" + sentinel + "@googs.example",
		"https://ü:" + sentinel + "@é.example",
		"https://é.example:" + sentinel,
	} {
		err := loadOrigin(t, origin)
		if err == nil {
			t.Errorf("accepted %q", origin)
			continue
		}

		if strings.Contains(err.Error(), sentinel) {
			t.Errorf("error repeats the configured value: %v", err)
		}

		if strings.Contains(origin, "@") && !strings.Contains(err.Error(), "carries no credentials") {
			t.Errorf("origin with userinfo: error %v, want the credentials refusal", err)
		}
	}
}

// TestSuggestedOriginLoads makes "use this origin" a round-trip guarantee:
// every replacement a startup error names must itself load. A Unicode host
// with :443 is suggested without the default port, and one with an
// out-of-range port gets no suggestion at all.
func TestSuggestedOriginLoads(t *testing.T) {
	for _, tc := range []struct{ origin, want string }{
		{"https://café.example", "https://xn--caf-dma.example"},
		{"https://café.example:443", "https://xn--caf-dma.example"},
		{"https://café.example:8443", "https://xn--caf-dma.example:8443"},
		{"https://café.example:08443", "https://xn--caf-dma.example:8443"},
		{"https://CAFÉ.example/", "https://xn--caf-dma.example"},
		// U+0130 must reach IDNA as written: lowercasing first would yield ASCII
		// "i" and the different host istanbul.example.
		{"https://İstanbul.example", "https://xn--istanbul-o0e.example"},
		{"https://%C4%B0stanbul.example", "https://xn--istanbul-o0e.example"},
		{"https://0x7f000001:443", "https://127.0.0.1"},
		{"https://googs.example:443", "https://googs.example"},
	} {
		err := loadOrigin(t, tc.origin)
		if err == nil {
			t.Errorf("accepted %q", tc.origin)
			continue
		}
		_, after, found := strings.Cut(err.Error(), "use \"")

		suggestion, _, closed := strings.Cut(after, "\"")
		if !found || !closed {
			t.Errorf("origin %q: error %v names no replacement", tc.origin, err)
			continue
		}

		if suggestion != tc.want {
			t.Errorf("origin %q: suggests %q, want %q", tc.origin, suggestion, tc.want)
		}

		if err := loadOrigin(t, suggestion); err != nil {
			t.Errorf("origin %q: suggested %q does not load: %v", tc.origin, suggestion, err)
		}
	}

	for _, origin := range []string{"https://café.example:99999", "https://café.example:65536", "https://googs.example:99999"} {
		err := loadOrigin(t, origin)
		if err == nil {
			t.Errorf("accepted %q", origin)
			continue
		}

		if strings.Contains(err.Error(), "use ") {
			t.Errorf("origin %q: error %v suggests an impossible origin", origin, err)
		}
	}
}
