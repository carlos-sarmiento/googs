package transfers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

// sharedDownloadFixture enables the shared store with one read operation and
// returns an access for it under the default limits.
func sharedDownloadFixture(t *testing.T) (*Store, core.Access) {
	t.Helper()

	s, err := OpenForShared(t.TempDir(), "https://files.example.test", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { s.Close() })
	r := registry.New()
	type input struct {
		registry.AccountInput
		MessageID string `json:"message_id"`
	}

	if err := registry.Add(r, registry.Descriptor{ID: "gmail.get", Name: "gmail_get", Product: "gmail", Effect: "read"}, func(context.Context, core.Access, input) (map[string]bool, error) { return map[string]bool{}, nil }); err != nil {
		t.Fatal(err)
	}
	a := owner()
	a.Account.Alias = "personal"
	a.Profile = "validation"
	a.TransferOperation = "gmail.get"

	a.TransferArguments = json.RawMessage(`{"account":"personal","message_id":"m1"}`)
	if err := s.EnableShared(r, map[string]core.Account{"personal": a.Account}, a.Profile, "googs"); err != nil {
		t.Fatal(err)
	}

	return s, a
}

// The shared store reserves a preparing download's maximum against the
// session's 8 GiB and runs preparations concurrently. A burst of raw Gmail
// messages fetched in parallel reserves the Gmail bound each, not the 2 GiB
// file limit, so it is not refused while the first ones are still running.
func TestSharedConcurrentBoundedDownloadsFitTheSession(t *testing.T) {
	s, a := sharedDownloadFixture(t)

	release := make(chan struct{})
	defer close(release)

	blocked := func(ctx context.Context) (io.ReadCloser, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}

		return io.NopCloser(strings.NewReader("message")), nil
	}
	for i := range 8 {
		m, err := s.PrepareDownloadBounded(t.Context(), a, "raw", "gmail", fmt.Sprintf("m%d.eml", i), "message/rfc822", GmailMessageMaxBytes, blocked)
		if err != nil {
			t.Fatalf("parallel download %d refused: %v", i, err)
		}

		if m.Status != "preparing" {
			t.Fatalf("download %d: status %q", i, m.Status)
		}
	}
	// Reserving the 2 GiB file limit instead, the fourth such download already
	// exceeds the session's 8 GiB (8 x 64 MiB + 4 x 2 GiB).
	for i := range 3 {
		if _, err := s.PrepareDownload(t.Context(), a, "raw", "gmail", fmt.Sprintf("u%d.eml", i), "message/rfc822", blocked); err != nil {
			t.Fatalf("unbounded download %d refused: %v", i, err)
		}
	}

	if _, err := s.PrepareDownload(t.Context(), a, "raw", "gmail", "u3.eml", "message/rfc822", blocked); !isQuota(err) {
		t.Fatalf("a fourth unbounded download should exhaust the session bytes, got %v", err)
	}
}

func isQuota(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "quota")
}

// Ready downloads hold a handle until released or expired (30 minutes), and
// clients rarely release them, so a session that fetches results in a row
// needs more than a handful of handles.
func TestSharedSessionKeepsSixtyFourReadyDownloads(t *testing.T) {
	s, a := sharedDownloadFixture(t)
	data := []byte("result")

	produce := func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
	for i := range DefaultLimits().MaxOwnerActive {
		if _, err := s.PrepareDownloadSized(t.Context(), a, "raw", "gmail", fmt.Sprintf("r%d.json", i), "application/json", int64(len(data)), produce); err != nil {
			t.Fatalf("download %d refused: %v", i, err)
		}
	}

	if DefaultLimits().MaxOwnerActive < 64 {
		t.Fatalf("per-session handles %d are too few for a burst of results", DefaultLimits().MaxOwnerActive)
	}

	if _, err := s.PrepareDownloadSized(t.Context(), a, "raw", "gmail", "over.json", "application/json", int64(len(data)), produce); !isQuota(err) {
		t.Fatalf("the per-session handle limit was not enforced: %v", err)
	}
}
