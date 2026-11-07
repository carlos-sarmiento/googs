package serverconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validConfig = `public_origin: https://googs.example
profile: home
nebartva:
  authority_url: https://nebartva.example
  service_token: synthetic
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
			if err := os.WriteFile(path, []byte(tc.data), 0600); err != nil {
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
		{"configured audience", "service_id: custom-googs.v2", "custom-googs.v2", true},
		{"explicit empty", "service_id: ''", "", false},
		{"invalid characters", "service_id: invalid/audience", "", false},
		{"uppercase", "service_id: Googs", "", false},
		{"too long", "service_id: " + strings.Repeat("a", 129), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := strings.Replace(validConfig, "nebartva:\n", "nebartva:\n  "+tc.field+"\n", 1)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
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
