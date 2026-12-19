package sheets

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type provider struct {
	client *http.Client
	scopes []string
}

func (p *provider) Client(_ core.Account, scopes ...string) (*http.Client, error) {
	p.scopes = append(p.scopes, scopes...)
	return p.client, nil
}

func TestNativeReadWriteAndTypedBatch(t *testing.T) {
	var method, path string
	var body map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path

		body = nil
		if r.Body != nil {
			json.NewDecoder(r.Body).Decode(&body)
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"spreadsheetId":"sheet","range":"Tab!A1","values":[["value"]]}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Endpoint: srv.URL + "/"}

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}

	read, _ := reg.Get("sheets_read_range")
	if _, e := read.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","spreadsheet_id":"sheet","range":"Tab!A1","render":"FORMULA"}`)); e != nil {
		t.Fatal(e)
	}

	if method != "GET" || !strings.Contains(path, "/values/") {
		t.Fatal(method, path)
	}

	update, _ := reg.Get("sheets_update_range")
	if _, e := update.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"sheet","range":"Tab!A1","values_json":"[[\"=SUM(A2:A4)\",42,true]]","input":"USER_ENTERED"}`)); e != nil {
		t.Fatal(e)
	}

	if method != "PUT" || len(body["values"].([]any)) != 1 {
		t.Fatal(method, body)
	}

	add, _ := reg.Get("sheets_add_tab")
	if _, e := add.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"id","spreadsheet_id":"sheet","request":{"properties":{"title":"New tab"}}}`)); e != nil {
		t.Fatal(e, string(add.InputSchema))
	}

	if method != "POST" || !strings.HasSuffix(path, ":batchUpdate") {
		t.Fatal(method, path)
	}

	requests := body["requests"].([]any)
	if requests[0].(map[string]any)["addSheet"] == nil {
		t.Fatal(body)
	}

	batch, _ := reg.Get("sheets_batch_request")
	if batch.Effect != "destructive" {
		t.Fatal("arbitrary deletion available under write grant")
	}
}

func TestInvalidValuesRejectedBeforeProvider(t *testing.T) {
	s := Service{}

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}

	op, _ := r.Get("sheets_update_range")
	for _, b := range []string{`{"account":"p","request_id":"x","spreadsheet_id":"id","range":"A1","values_json":"@/etc/passwd"}`, `{"account":"p","request_id":"x","spreadsheet_id":"id","range":"A1","values":[[{"unsafe":"object"}]]}`, `{"account":"p","request_id":"x","spreadsheet_id":"id","range":"A1","values":[[1]],"input":"INVALID"}`} {
		if e := op.Validate(json.RawMessage(b)); e == nil {
			t.Fatal("invalid arguments accepted", b)
		}
	}
}

func TestExportBytesOutsideMCP(t *testing.T) {
	data := []byte{0, 255, 1, 128, 2}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/files/sheet/export" {
			t.Error(r.URL.Path)
		}

		w.Write(data)
	}))
	defer srv.Close()

	store, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Transfers: store, DriveEndpoint: srv.URL + "/"}
	a := core.Access{Account: core.Account{Subject: "123"}, Principal: core.Principal{AgentID: "test", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}

	meta, e := s.Export(context.Background(), a, ExportInput{SpreadsheetID: "sheet", Format: "xlsx"})
	if e != nil {
		t.Fatal(e)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, e := store.Status(t.Context(), meta.ID, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "failed" {
			t.Fatal(m.Error)
		}

		if m.Status == "ready" {
			f, _, e := store.OpenDownload(t.Context(), m.ID, a)
			if e != nil {
				t.Fatal(e)
			}
			got, e := io.ReadAll(f)
			f.Close()

			if e != nil || !bytes.Equal(got, data) {
				t.Fatal(got, e)
			}

			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatal("transfer did not complete")
}

// This catches source-path omissions only. Field and workflow qualification is
// deliberately enforced separately by the root parity review gate.
func TestRegistersCapturedSourcePaths(t *testing.T) {
	data, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	var inventory struct {
		Operations []struct {
			ID string `json:"operation_id"`
		} `json:"operations"`
	}
	if e = json.Unmarshal(data, &inventory); e != nil {
		t.Fatal(e)
	}

	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}
	mapped := map[string]bool{}

	for _, d := range r.List() {
		for _, path := range d.Sources {
			mapped[path] = true
		}
	}

	for _, op := range inventory.Operations {
		if strings.HasPrefix(op.ID, "sheets.") && !mapped[op.ID] {
			t.Errorf("missing captured path %s", op.ID)
		}
	}
}
