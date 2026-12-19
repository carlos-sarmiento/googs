package contacts

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestExportProducesOwnedVCardBytesOutsideMCP(t *testing.T) {
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"connections":[{"resourceName":"people/one","names":[{"givenName":"José","familyName":"Test"}],"emailAddresses":[{"value":"one@example.test"}]}]}`))
	})

	store, e := transfers.Open(t.TempDir(), "https://gog.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	s.Transfers = store
	a := core.Access{Account: core.Account{Subject: "123"}, Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}

	result, e := s.Export(context.Background(), a, ExportInput{All: true})
	if e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(3 * time.Second)

	for {
		m, statusErr := store.Status(t.Context(), result.Transfer.ID, a)
		if statusErr != nil {
			t.Fatal(statusErr)
		}

		if m.Status == "ready" {
			break
		}

		if m.Status == "failed" || time.Now().After(deadline) {
			t.Fatal("export did not finish", m)
		}

		time.Sleep(time.Millisecond)
	}

	f, m, e := store.OpenDownload(t.Context(), result.Transfer.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()

	b, e := io.ReadAll(f)
	if e != nil {
		t.Fatal(e)
	}

	if !strings.Contains(string(b), "José Test") || !strings.Contains(string(b), "END:VCARD\r\n") || int64(len(b)) != m.Size || m.SHA256 == "" {
		t.Fatal("vCard bytes incomplete", string(b), m)
	}
	other := a

	other.Principal.SessionFingerprint = "other"
	if _, _, e = store.OpenDownload(t.Context(), m.ID, other); e == nil {
		t.Fatal("export leaked across owner sessions")
	}
}
