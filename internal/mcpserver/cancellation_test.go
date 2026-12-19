package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestCancellationOwnerAndEndpointIsolation(t *testing.T) {
	s := Server{pending: map[string]context.CancelFunc{}}
	a := core.Access{Principal: core.Principal{AgentID: "agent", RuntimeID: "runtime", SessionFingerprint: "session"}}

	ctx, done, err := s.begin(context.Background(), a, "/mcp", "n:1")
	if err != nil {
		t.Fatal(err)
	}
	defer done()

	if _, _, err = s.begin(context.Background(), a, "/mcp", "n:1"); err == nil {
		t.Fatal("duplicate active request accepted")
	}
	other := a
	other.Principal.SessionFingerprint = "other"
	s.cancelRequest(other, "/mcp", "n:1")
	s.cancelRequest(a, "/mcp/read", "n:1")

	if ctx.Err() != nil {
		t.Fatal("another session or endpoint cancelled request")
	}

	s.cancelRequest(a, "/mcp", "n:1")

	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatal("owner cancellation did not cancel")
	}

	done()

	_, again, err := s.begin(context.Background(), a, "/mcp", "n:1")
	if err != nil {
		t.Fatal(err)
	}

	again()
}

func TestRequestIDValidation(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{{`1`, true}, {`"one"`, true}, {`9007199254740993`, true}, {`null`, false}, {`true`, false}, {`{}`, false}, {`[]`, false}, {`1.1`, false}, {`1e1`, false}, {``, false}} {
		_, err := requestIdentity(json.RawMessage(tc.raw))
		if (err == nil) != tc.valid {
			t.Fatalf("%s: %v", tc.raw, err)
		}
	}
	a, _ := requestIdentity(json.RawMessage(`1`))

	b, _ := requestIdentity(json.RawMessage(`"1"`))
	if a == b {
		t.Fatal("string and numeric IDs collided")
	}
}
