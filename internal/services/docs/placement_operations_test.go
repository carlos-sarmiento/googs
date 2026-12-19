package docs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestNativePlacementPlansAndAtomicWrites(t *testing.T) {
	cases := []struct {
		name, args string
		check      func(*testing.T, []*api.Request)
	}{
		{"docs_delete", `"at":"😀","match_case":true,"tab_id":"t"`, func(t *testing.T, q []*api.Request) {
			t.Helper()

			r := q[0].DeleteContentRange.Range
			if r.StartIndex != 1 || r.EndIndex != 3 || r.TabId != "t" {
				t.Fatal(r)
			}
		}},
		{"docs_insert_page_break", `"at":"abc","occurrence":2,"tab":"Main"`, func(t *testing.T, q []*api.Request) {
			t.Helper()

			if q[0].InsertPageBreak.Location.Index != 7 {
				t.Fatal(q)
			}
		}},
		{"docs_insert_section_break", `"index":1,"type":"continuous"`, func(t *testing.T, q []*api.Request) {
			t.Helper()

			if q[0].InsertSectionBreak.SectionType != "CONTINUOUS" {
				t.Fatal(q)
			}
		}},
		{"docs_insert_person", `"at":"😀","email":"person@example.com"`, func(t *testing.T, q []*api.Request) {
			t.Helper()

			if len(q) != 2 || q[0].DeleteContentRange.Range.EndIndex != 3 || q[1].InsertPerson.Location.Index != 1 || q[1].InsertPerson.PersonProperties.Email != "person@example.com" {
				t.Fatal(q)
			}
		}},
		{"docs_named_range_create", `"name":"target","start":1,"end":3`, func(t *testing.T, q []*api.Request) {
			t.Helper()

			if q[0].CreateNamedRange.Name != "target" || q[0].CreateNamedRange.Range.EndIndex != 3 {
				t.Fatal(q)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			posts := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					w.Write([]byte(compositeDoc))
					return
				}

				posts++

				var b api.BatchUpdateDocumentRequest
				if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
					t.Error(err)
				}

				if b.WriteControl.RequiredRevisionId != "r1" {
					t.Error(b.WriteControl)
				}

				tc.check(t, b.Requests)
				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			reg := registry.New()
			if err := s.Register(reg); err != nil {
				t.Fatal(err)
			}

			op, ok := reg.Get(tc.name)
			if !ok {
				t.Fatal(tc.name)
			}

			raw := json.RawMessage(`{"account":"p","document_id":"doc","plan_only":true,` + tc.args + `}`)
			if err := op.Validate(raw); err != nil {
				t.Fatal(err)
			}

			if _, effect, err := op.Resolve(raw); err != nil || effect != "read" {
				t.Fatal(effect, err)
			}

			result, err := op.Invoke(context.Background(), core.Access{}, raw)
			if err != nil {
				t.Fatal(err)
			}

			plan := result.(*PlannedDocBatch)
			if plan.Applied || posts != 0 || plan.RequiredRevisionID != "r1" {
				t.Fatal(plan, posts)
			}

			tc.check(t, plan.Requests)

			raw = json.RawMessage(`{"account":"p","request_id":"r","document_id":"doc",` + tc.args + `}`)
			if _, err = op.Invoke(context.Background(), core.Access{}, raw); err != nil {
				t.Fatal(err)
			}

			if posts != 1 {
				t.Fatal(posts)
			}
		})
	}
}

func TestNativeRangeSegmentAndPlacementPreflight(t *testing.T) {
	posts := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			posts++
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(compositeDoc))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	zero, one := int64(0), int64(1)
	base := PlacementMutationInput{DocumentID: "doc", PlanOnly: true}

	plan, err := s.DeleteContent(context.Background(), core.Access{}, RangeMutationInput{PlacementMutationInput: base, Start: &zero, End: &one, Segment: "h"})
	if err != nil {
		t.Fatal(err)
	}

	q := plan.Requests[0].DeleteContentRange.Range
	if q.SegmentId != "h" || q.StartIndex != 0 || q.EndIndex != 1 {
		t.Fatal(q)
	}

	base.At = "abc"
	if _, err = s.DeleteContent(context.Background(), core.Access{}, RangeMutationInput{PlacementMutationInput: base}); err == nil {
		t.Fatal("ambiguous anchor accepted")
	}
	base.At = ""

	end := int64(100)
	if _, err = s.DeleteContent(context.Background(), core.Access{}, RangeMutationInput{PlacementMutationInput: base, Start: &one, End: &end}); err == nil {
		t.Fatal("invalid range accepted")
	}

	if _, err = s.InsertSectionBreak(context.Background(), core.Access{}, SectionBreakInput{PlacementMutationInput: base, Type: "bad"}); err == nil {
		t.Fatal("invalid section type accepted")
	}

	if _, err = s.InsertPerson(context.Background(), core.Access{}, PersonInsertInput{PlacementMutationInput: base}); err == nil {
		t.Fatal("empty email accepted")
	}

	if _, err = s.CreateNamedRange(context.Background(), core.Access{}, NamedCreateInput{RangeMutationInput: RangeMutationInput{PlacementMutationInput: base, Start: &one, End: &end}, Name: strings.Repeat("😀", 129)}); err == nil {
		t.Fatal("oversized name accepted")
	}

	if posts != 0 {
		t.Fatal(posts)
	}
}

func TestNativeNamedRangeReplaceExactIDsEmptyAndStaged(t *testing.T) {
	for _, staged := range []bool{false, true} {
		t.Run(map[bool]string{false: "Empty", true: "Staged"}[staged], func(t *testing.T) {
			store, a := transferStore(t)
			posts := 0

			expected := ""
			if staged {
				expected = "replacement"
			}
			fixture := strings.Replace(compositeDoc, `"headers":`, `"namedRanges":{"duplicate":{"namedRanges":[{"name":"duplicate","namedRangeId":"n1"},{"name":"duplicate","namedRangeId":"n2"}]}},"headers":`, 1)

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				if r.Method == "GET" {
					w.Write([]byte(fixture))
					return
				}

				posts++
				var b map[string]json.RawMessage
				json.NewDecoder(r.Body).Decode(&b)
				var reqs []map[string]map[string]json.RawMessage
				json.Unmarshal(b["requests"], &reqs)
				q := reqs[0]["replaceNamedRangeContent"]
				var text string

				if _, ok := q["text"]; !ok {
					t.Error("empty replacement lost")
				}

				json.Unmarshal(q["text"], &text)

				if text != expected || string(q["namedRangeId"]) != `"n2"` || !strings.Contains(string(q["tabsCriteria"]), `"t"`) {
					t.Error(q)
				}

				if !strings.Contains(string(b["writeControl"]), `"r1"`) {
					t.Error(b)
				}

				w.Write([]byte(`{}`))
			}))
			defer srv.Close()
			s := Service{Transfers: store, Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			in := NamedReplaceInput{DocumentID: "doc", NameOrID: "duplicate", Text: &expected}
			if _, err := s.ReplaceNamedRange(context.Background(), a, in); err == nil {
				t.Fatal("ambiguous name accepted")
			}

			if posts != 0 {
				t.Fatal(posts)
			}
			in.NameOrID = "n2"

			if staged {
				sum := sha256.Sum256([]byte(expected))

				m, err := store.PrepareUpload(t.Context(), a, "docs.named-range.replace", "docs", "text.txt", "text/plain", int64(len(expected)), hex.EncodeToString(sum[:]))
				if err != nil {
					t.Fatal(err)
				}

				_, err = store.Receive(context.Background(), m.ID, nil, strings.NewReader(expected), func([32]byte) (core.Access, error) { return a, nil })
				if err != nil {
					t.Fatal(err)
				}
				in.Text = nil
				in.UploadID = m.ID
			}

			if _, err := s.ReplaceNamedRange(context.Background(), a, in); err != nil {
				t.Fatal(err)
			}

			if posts != 1 {
				t.Fatal(posts)
			}

			if staged {
				if f, _, err := store.OpenUpload(t.Context(), in.UploadID, a, "docs.named-range.replace"); err == nil {
					f.Close()
					t.Fatal("successful upload reusable")
				}
			}
		})
	}
}

func TestNativeBreaksRejectTablesAndNamedCreateRejectsDuplicate(t *testing.T) {
	posts := 0
	fixture := `{"documentId":"doc","revisionId":"r1","body":{"content":[{"startIndex":1,"endIndex":10,"table":{"tableRows":[]}},{"startIndex":10,"endIndex":11,"paragraph":{}}]},"namedRanges":{"taken":{"namedRanges":[{"name":"taken","namedRangeId":"n"}]}}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			posts++
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(fixture))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}
	index := int64(2)

	base := PlacementMutationInput{DocumentID: "doc", InsertPlacement: InsertPlacement{Index: &index}}
	if _, err := s.InsertPageBreak(context.Background(), core.Access{}, base); err == nil {
		t.Fatal("page break inside table accepted")
	}

	if _, err := s.InsertSectionBreak(context.Background(), core.Access{}, SectionBreakInput{PlacementMutationInput: base}); err == nil {
		t.Fatal("section break inside table accepted")
	}
	base.Index = nil

	end := int64(3)
	if _, err := s.CreateNamedRange(context.Background(), core.Access{}, NamedCreateInput{RangeMutationInput: RangeMutationInput{PlacementMutationInput: base, Start: &index, End: &end}, Name: "taken"}); err == nil {
		t.Fatal("duplicate name accepted")
	}

	if posts != 0 {
		t.Fatal(posts)
	}
}
