package ledger

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
)

var errConnectionLost = errors.New("connection lost after write")

func TestReplayConflictAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")

	s, err := Open(path, 7*24*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "123"}}
	id := "10000000-0000-4000-8000-000000000001"
	calls := 0

	run := func(context.Context) (any, error) { calls++; return map[string]string{"id": "draft"}, nil }
	if _, err = s.Execute(context.Background(), a, "gmail.drafts.create", id, "same", run); err != nil {
		t.Fatal(err)
	}

	s.Close()

	s, err = Open(path, 7*24*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err = s.Execute(context.Background(), a, "gmail.drafts.create", id, "same", run); err != nil {
		t.Fatal(err)
	}

	if calls != 1 {
		t.Fatalf("replayed provider write %d", calls)
	}

	if _, err = s.Execute(context.Background(), a, "gmail.drafts.create", id, "different", run); err == nil {
		t.Fatal("accepted changed input")
	}

	a.Account.Subject = "456"
	if _, err = s.Execute(context.Background(), a, "gmail.drafts.create", id, "same", run); err != nil {
		t.Fatal(err)
	}

	if calls != 2 {
		t.Fatal("account identity was not isolated")
	}
}

func TestAmbiguousWriteNeverRepeats(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "l.db"), 7*24*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "123"}}
	calls := 0

	run := func(context.Context) (any, error) { calls++; return nil, errConnectionLost }
	for i := 0; i < 2; i++ {
		if _, err = s.Execute(context.Background(), a, "write", "10000000-0000-4000-8000-000000000001", "x", run); err == nil {
			t.Fatal("ambiguous outcome accepted")
		}
	}

	if calls != 1 {
		t.Fatal("ambiguous write repeated")
	}
}

func TestCrashPendingBecomesUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "l.db")

	s, err := Open(path, 7*24*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = s.reserve(context.Background(), "key", "digest"); err != nil {
		t.Fatal(err)
	}

	s.Close()

	s, err = Open(path, 7*24*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if _, err = s.reserve(context.Background(), "key", "digest"); err == nil {
		t.Fatal("crashed pending write allowed")
	}
}

func TestBeforeEffectFailureReplaysAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "123"}}
	calls := 0
	fn := func(context.Context) (any, error) {
		calls++
		return nil, core.BeforeEffect(core.E("conflict", 409, "draft revision changed"))
	}

	for attempt := 0; attempt < 2; attempt++ {
		s, err := Open(path, 7*24*time.Hour, 10)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Execute(context.Background(), a, "gmail.drafts.update", "10000000-0000-4000-8000-000000000001", map[string]string{"revision": "old"}, fn)
		s.Close()

		public := core.PublicError(err)
		if public.Code != "conflict" || public.Status != 409 || public.Message != "draft revision changed" {
			t.Fatalf("failure was not preserved: %+v", public)
		}
	}

	if calls != 1 {
		t.Fatal("failed operation dispatched again", calls)
	}
}
