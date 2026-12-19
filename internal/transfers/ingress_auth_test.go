package transfers

import (
	"context"
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestReceiveAuthenticatesBeforeAllRecordChecks(t *testing.T) {
	s := openStore(t)
	a := owner()

	m, err := s.PrepareUpload(t.Context(), a, "drive.upload", "drive", "x", "application/octet-stream", 3, hash([]byte("abc")))
	if err != nil {
		t.Fatal(err)
	}

	for _, state := range []string{"reserved", "ready", "claimed", "expired", "missing"} {
		id := m.ID

		s.mu.Lock()

		r, err := s.get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}

		r.Status = state
		if innerErr := s.put(t.Context(), r); innerErr != nil {
			t.Fatal(innerErr)
		}
		s.mu.Unlock()

		if state == "missing" {
			id = "00000000-0000-4000-8000-000000000001"
		}
		calls := 0

		_, err = s.Receive(context.Background(), id, nil, strings.NewReader("incorrect-size"), func(sum [32]byte) (core.Access, error) {
			calls++

			if sum != sha256.Sum256([]byte("incorrect-size")) {
				t.Fatal("wrong digest")
			}

			return core.Access{}, core.E("unauthenticated", 401, "denied")
		})
		if calls != 1 || core.PublicError(err).Code != "unauthenticated" {
			t.Fatalf("%s exposed state: %v calls=%d", state, err, calls)
		}
	}
}

func TestRecoverRemovesAbandonedIngressSpools(t *testing.T) {
	dir := t.TempDir()

	path := filepath.Join(dir, "ingest-abandoned.part")
	if err := os.WriteFile(path, []byte("private incomplete upload"), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Open(dir, "https://googs.example", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("orphan ingress spool survived restart", err)
	}
}

func TestUnauthenticatedIngressHasConfiguredByteBound(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxFile, limits.MaxOwner, limits.MaxTotal = 4, 8, 16

	s, err := Open(t.TempDir(), "https://googs.example", limits)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	body := strings.NewReader(strings.Repeat("x", 100))

	_, err = s.Receive(context.Background(), "00000000-0000-4000-8000-000000000001", nil, body, func([32]byte) (core.Access, error) {
		t.Fatal("oversized body reached authority")
		return core.Access{}, nil
	})
	if err == nil || body.Len() != 95 {
		t.Fatalf("ingress exceeded configured bound: unread=%d error=%v", body.Len(), err)
	}
}
