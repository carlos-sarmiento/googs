package sheets

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	api "google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestNoteUploadsAndRichLinksAreAtomicAndClearStaleLinks(t *testing.T) {
	store, e := transfers.Open(t.TempDir(), "https://googs.example", transfers.DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	a := core.Access{Account: core.Account{Subject: "subject"}, Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}
	stage := func(operation, data string) string {
		t.Helper()
		sum := sha256.Sum256([]byte(data))

		m, stageErr := store.PrepareUpload(t.Context(), a, operation, "sheets", "text.txt", "text/plain", int64(len(data)), hex.EncodeToString(sum[:]))
		if stageErr != nil {
			t.Fatal(stageErr)
		}

		if _, stageErr = store.Receive(context.Background(), m.ID, nil, bytes.NewBufferString(data), func([32]byte) (core.Access, error) { return a, nil }); stageErr != nil {
			t.Fatal(stageErr)
		}

		return m.ID
	}
	var writes []api.BatchUpdateSpreadsheetRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			w.Write([]byte(dropdownBook))
			return
		}
		var b api.BatchUpdateSpreadsheetRequest
		json.NewDecoder(r.Body).Decode(&b)
		writes = append(writes, b)

		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	s := Service{Accounts: &provider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/"}
	ctx := context.Background()
	id := stage("sheets.update-note", "uploaded\nnote")

	plan, e := s.Note(ctx, a, NoteInput{SpreadsheetID: "book", Range: "Tab!D2", UploadID: id, PlanOnly: true})
	if e != nil || plan.Applied || len(writes) != 0 {
		t.Fatal(plan, e)
	}

	if _, e = s.Note(ctx, a, NoteInput{SpreadsheetID: "book", Range: "Tab!D2", UploadID: id}); e != nil {
		t.Fatal("planning consumed upload", e)
	}

	if _, _, e = store.OpenUpload(ctx, id, a, "sheets.update-note"); e == nil {
		t.Fatal("applied note reusable")
	}

	empty := ""
	if _, e = s.Note(ctx, a, NoteInput{SpreadsheetID: "book", Range: "Tab!D2", Note: &empty}); e != nil {
		t.Fatal(e)
	}

	if writes[0].Requests[0].RepeatCell.Cell.Note != "uploaded\nnote" || writes[1].Requests[0].RepeatCell.Cell.Note != "" || writes[1].Requests[0].RepeatCell.Fields != "note" {
		t.Fatal(writes)
	}
	cells := `[{"cell":"Tab!D2","runs":[{"text":"😀","uri":"https://first.example"},{"text":"/"},{"text":"end","uri":"https://last.example"}]},{"cell":"Tab!E2","url":"https://single.example"}]`

	upload := stage("sheets.links.set", cells)
	if _, e = s.Links(ctx, a, LinksInput{SpreadsheetID: "book", UploadID: upload}); e != nil {
		t.Fatal(e)
	}

	batch := writes[2]
	if len(batch.Requests) != 2 {
		t.Fatal(batch)
	}

	cell := batch.Requests[0].UpdateCells.Rows[0].Values[0]
	if *cell.UserEnteredValue.StringValue != "😀/end" || cell.TextFormatRuns[1].StartIndex != 2 || cell.TextFormatRuns[2].StartIndex != 3 || !strings.Contains(batch.Requests[0].UpdateCells.Fields, "userEnteredFormat.textFormat.link") {
		t.Fatal(cell, batch)
	}

	if _, e = s.Links(ctx, a, LinksInput{SpreadsheetID: "book", Cell: "Tab!A1:B2", URL: "https://example.org"}); e == nil || len(writes) != 3 {
		t.Fatal("invalid range wrote", e, len(writes))
	}

	if _, e = s.Links(ctx, a, LinksInput{SpreadsheetID: "book", Cell: "Tab!D2", URL: "https://one", RunsJSON: `[{"text":"conflict","uri":"https://two"}]`}); e == nil {
		t.Fatal("conflicting link sources accepted")
	}
}
