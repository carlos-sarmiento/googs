package ledger

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestProviderNotFoundDoesNotMakeDispatchedMutationSafeToRepeat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.db")
	access := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "123"}}
	calls := 0

	for attempt := 0; attempt < 2; attempt++ {
		s, err := Open(path, 7*24*time.Hour, 10)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.Execute(context.Background(), access, "write", "10000000-0000-4000-8000-000000000001", "same", func(context.Context) (any, error) {
			calls++
			// An earlier step may have mutated before a later step returned 404.
			return nil, &googleapi.Error{Code: 404, Message: "private-provider-details"}
		})
		s.Close()

		public := core.PublicError(err)
		if public.Code != "outcome_unknown" || public.Status != 409 || public.Retryable {
			t.Fatalf("dispatched mutation lost uncertainty: %+v", public)
		}

		if strings.Contains(public.Message, "private-provider-details") {
			t.Fatal("provider details leaked")
		}
	}

	if calls != 1 {
		t.Fatalf("provider dispatched %d times", calls)
	}
}
