package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
)

var errSensitiveUpstream = errors.New("sensitive upstream URL token=secret")

func TestPartialOutcomePersistsErrorReceiptAndNeverReexecutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.sqlite")
	a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "123"}}
	id := "10000000-0000-4000-8000-000000000001"
	calls := 0
	partial := json.RawMessage(`{"confirmed":[{"id":"sent","sequence":9007199254740993}],"uncertain_recipient":"next@example.test"}`)
	var initial []byte

	for attempt := 0; attempt < 2; attempt++ {
		store, e := Open(path, 7*24*time.Hour, 100)
		if e != nil {
			t.Fatal(e)
		}

		_, e = store.Execute(context.Background(), a, "gmail.send", id, "same", func(context.Context) (any, error) {
			calls++
			return partial, &core.Error{Code: "partial_effect", Message: "one send confirmed; next send uncertain", Status: 502, Retryable: true}
		})
		if e == nil {
			t.Fatal("uncertain operation became success")
		}

		public := core.PublicError(e)
		if public.Retryable || public.Code != "partial_effect" || public.Status != 502 || string(public.PartialResult) != string(partial) {
			t.Fatal(public, string(public.PartialResult))
		}

		encoded, _ := json.Marshal(public)
		if attempt == 0 {
			initial = encoded
		} else if string(encoded) != string(initial) {
			t.Fatal("restart changed exact error/receipt", string(encoded), string(initial))
		}

		var status string
		if e = store.db.QueryRowContext(context.Background(), "SELECT status FROM mutations WHERE key=?", identity(a, "gmail.send", id)).Scan(&status); e != nil || status != "outcome_unknown" {
			t.Fatal("unknown status lost", status, e)
		}

		_, e = store.Execute(context.Background(), a, "gmail.send", id, "changed", func(context.Context) (any, error) { t.Fatal("input conflict replayed"); return nil, nil }) //nolint:nilnil // unreachable stub: t.Fatal stops the test before the return.
		if core.PublicError(e).Code != "conflict" || len(core.PublicError(e).PartialResult) != 0 {
			t.Fatal(e)
		}

		store.Close()
	}

	if calls != 1 {
		t.Fatal("partial mutation repeated", calls)
	}
}

func TestPartialReceiptsAreBoundToFullMutationIdentity(t *testing.T) {
	store, e := Open(filepath.Join(t.TempDir(), "ledger.sqlite"), 7*24*time.Hour, 100)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "123"}}
	id := "10000000-0000-4000-8000-000000000001"

	_, e = store.Execute(context.Background(), a, "gmail.send", id, "same", func(context.Context) (any, error) {
		return map[string]string{"id": "original-private-message"}, core.E("partial_effect", 502, "uncertain")
	})
	if e == nil {
		t.Fatal("unexpected success")
	}

	for _, dimension := range []string{"agent", "session", "account", "operation"} {
		other := a
		op := "gmail.send"

		switch dimension {
		case "agent":
			other.Principal.AgentID = "b"
		case "session":
			other.Principal.SessionFingerprint = "different"
		case "account":
			other.Account.Subject = "456"
		case "operation":
			op = "gmail.drafts.send"
		}
		invoked := false

		value, execErr := store.Execute(context.Background(), other, op, id, "same", func(context.Context) (any, error) {
			invoked = true
			return map[string]string{"id": "new-identity"}, nil
		})
		if execErr != nil || !invoked || strings.Contains(string(value), "original-private-message") {
			t.Fatal("receipt crossed identity", dimension, execErr, string(value))
		}
	}
	_, e = store.Execute(context.Background(), a, "other", id, "same", func(context.Context) (any, error) {
		return map[string]string{"id": "safe"}, errSensitiveUpstream
	})

	encoded, _ := json.Marshal(core.PublicError(e))
	if core.PublicError(e).Code != "outcome_unknown" || core.PublicError(e).Retryable {
		t.Fatal("ambiguous provider failure lost explicit reconciliation semantics", e)
	}

	if strings.Contains(string(encoded), "secret") || !strings.Contains(string(encoded), "safe") {
		t.Fatal("unsafe error exposure or receipt loss", string(encoded))
	}
}
