package serverconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const validConfig = `public_origin: https://googs.example
profile: home
nebartva:
  authority_url: https://nebartva.example
  service_token: synthetic-service-token-32-characters
  validation_token: synthetic-callback-token-32-characters
accounts:
  personal:
    subject: "123"
    selector: synthetic@example.invalid
credentials:
  directory: /config/google
  keyring_password: synthetic
`

func TestStrictConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		valid      bool
	}{
		{"valid", validConfig, true},
		{"unknown field", validConfig + "unknown_setting: true\n", false},
		{"multiple documents", validConfig + "---\n{}\n", false},
		{"duplicate field", validConfig + "profile: different\n", false},
		{"unsafe public URL", strings.Replace(validConfig, "https://googs.example", "http://googs.example", 1), false},
		{"path in origin", strings.Replace(validConfig, "https://googs.example", "https://googs.example/path", 1), false},
		{"relative state", validConfig + "state:\n  directory: relative\n", false},
		{"overlarge", validConfig + strings.Repeat("# padding\n", 120000), false},
		{"unsafe limits", validConfig + "operations:\n  max_concurrency: -1\n", false},
		{"optional integrations", validConfig + "gmail_tracking:\n  personal:\n    worker_url: https://track.example.test\n    key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n    key_version: 7\ncalendar_zoom:\n  personal:\n    account_id: synthetic\n    client_id: synthetic\n    client_secret: synthetic\n", true},
		{"unknown tracking account", validConfig + "gmail_tracking:\n  missing:\n    worker_url: https://track.example.test\n    key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n", false},
		{"invalid tracking key", validConfig + "gmail_tracking:\n  personal:\n    worker_url: https://track.example.test\n    key: short\n", false},
		{"non HTTPS tracking", validConfig + "gmail_tracking:\n  personal:\n    worker_url: http://track.example.test\n    key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n", false},
		{"unknown Zoom account", validConfig + "calendar_zoom:\n  missing:\n    account_id: synthetic\n    client_id: synthetic\n    client_secret: synthetic\n", false},
		{"incomplete Zoom credentials", validConfig + "calendar_zoom:\n  personal:\n    account_id: synthetic\n    client_id: synthetic\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.data), 0o600); err != nil {
				t.Fatal(err)
			}

			c, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}

			if tc.valid && c.Transfers.MaxFileBytes != 2<<30 {
				t.Fatal("defaults lost")
			}
		})
	}
}

func TestServiceAudienceConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, field, want string
		valid             bool
	}{
		{"native default", "", "googs", true},
		{"configured audience", "service_id: custom-googs-v2", "custom-googs-v2", true},
		{"dotted audience", "service_id: custom-googs.v2", "", false},
		{"explicit empty", "service_id: ''", "", false},
		{"invalid characters", "service_id: invalid/audience", "", false},
		{"uppercase", "service_id: Googs", "", false},
		{"too long", "service_id: " + strings.Repeat("a", 65), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := strings.Replace(validConfig, "nebartva:\n", "nebartva:\n  "+tc.field+"\n", 1)

			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}

			c, err := Load(path)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}

			if tc.valid && c.Nebartva.ServiceID != tc.want {
				t.Fatalf("audience=%q want %q", c.Nebartva.ServiceID, tc.want)
			}
		})
	}
}

func TestParseDuration(t *testing.T) {
	for value, want := range map[string]time.Duration{
		"0s": 0, "0ms": 0, "500ms": 500 * time.Millisecond, "30s": 30 * time.Second,
		"5m": 5 * time.Minute, "48h": 48 * time.Hour, "14d": 14 * 24 * time.Hour,
	} {
		got, err := ParseDuration(value)
		if err != nil || got != want {
			t.Fatalf("ParseDuration(%q) = %v, %v; want %v", value, got, err, want)
		}
	}

	for _, value := range []string{"", "5", "05s", "1.5s", "1h30m", "5S", "5 s", " 5s", "5s ", "5s\n", "-5s", "+5s", "5w", "5sec", "ms", "1e3ms", "٥s", "1d1h", "99999999999999999999d", "106752d"} {
		if _, err := ParseDuration(value); err == nil {
			t.Fatalf("ParseDuration(%q) accepted", value)
		}
	}
}

func TestDurationKeys(t *testing.T) {
	load := func(extra string) (Config, error) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte(validConfig+extra), 0o600); err != nil {
			t.Fatal(err)
		}

		return Load(path)
	}

	c, err := load("")
	if err != nil {
		t.Fatal(err)
	}

	if c.Nebartva.Timeout != 5*time.Second || c.Operations.Timeout.D() != 5*time.Minute || c.Ledger.Retention.D() != 7*24*time.Hour || c.TransferLimits().TTL <= 0 || c.TransferLimits().Timeout <= 0 {
		t.Fatalf("unexpected defaults: %+v", c)
	}

	c, err = load("operations:\n  timeout: 10m\ntransfers:\n  ttl: 2h\n  timeout: 20m\nledger:\n  retention: 30d\n")
	if err != nil {
		t.Fatal(err)
	}

	if c.Operations.Timeout.D() != 10*time.Minute || c.TransferLimits().TTL != 2*time.Hour || c.TransferLimits().Timeout != 20*time.Minute || c.Ledger.Retention.D() != 30*24*time.Hour {
		t.Fatalf("durations not parsed: %+v", c)
	}
	nested := strings.Replace(validConfig, "  validation_token:", "  timeout: 10s\n  validation_token:", 1)

	path := filepath.Join(t.TempDir(), "config.yaml")
	if writeErr := os.WriteFile(path, []byte(nested), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	if c, err = Load(path); err != nil || c.Nebartva.Timeout != 10*time.Second {
		t.Fatalf("nebartva.timeout: %v %v", c.Nebartva.Timeout, err)
	}

	for _, extra := range []string{
		"operations:\n  timeout: 300\n",
		"operations:\n  timeout: \"300\"\n",
		"operations:\n  timeout: 4m30s\n",
		"operations:\n  timeout: 31m\n",
		"operations:\n  timeout_seconds: 300\n",
		"transfers:\n  ttl_seconds: 3600\n",
		"transfers:\n  timeout_seconds: 1800\n",
		"transfers:\n  ttl: 4m\n",
		"ledger:\n  retention_seconds: 604800\n",
		"ledger:\n  retention: 6d\n",
		"ledger:\n  retention: [7d]\n",
	} {
		if _, err := load(extra); err == nil {
			t.Fatalf("accepted %q", extra)
		}
	}

	for _, timeout := range []string{"0s", "31s", "5", "timeout_seconds"} {
		data := strings.Replace(validConfig, "  validation_token:", "  timeout: "+timeout+"\n  validation_token:", 1)
		if timeout == "timeout_seconds" {
			data = strings.Replace(validConfig, "  validation_token:", "  timeout_seconds: 5\n  validation_token:", 1)
		}

		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := Load(path); err == nil {
			t.Fatalf("accepted nebartva timeout %q", timeout)
		}
	}
}
