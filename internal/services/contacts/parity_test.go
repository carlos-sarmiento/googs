package contacts

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestRawContactResolvesEveryPageAndRetainsProviderJSON(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(map[bool]string{false: "unique", true: "ambiguous"}[duplicate], func(t *testing.T) {
			reads, gets := 0, 0
			s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")

				switch r.URL.Path {
				case "/v1/people/me/connections":
					reads++

					if r.URL.Query().Get("pageSize") != "1000" {
						t.Error("raw lookup page size")
					}

					if r.URL.Query().Get("pageToken") == "" {
						if duplicate {
							w.Write([]byte(`{"connections":[{"resourceName":"people/other","emailAddresses":[{"value":"ada@example.com"}]}],"nextPageToken":"second"}`))
						} else {
							w.Write([]byte(`{"connections":[],"nextPageToken":"second"}`))
						}
					} else {
						w.Write([]byte(`{"connections":[{"resourceName":"people/c1","emailAddresses":[{"value":"ada@example.com"}]}]}`))
					}
				case "/v1/people/c1":
					gets++

					if r.URL.Query().Get("personFields") != "names,emailAddresses" {
						t.Error("raw mask lost")
					}

					w.Write([]byte(`{"resourceName":"people/c1","futureField":9007199254740993,"metadata":{"deleted":false}}`))
				default:
					t.Error("unexpected request", r.URL)
					http.NotFound(w, r)
				}
			})

			r := registry.New()
			if err := s.Register(r); err != nil {
				t.Fatal(err)
			}
			d, _ := r.Get("contacts_raw")

			got, err := d.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","identifier":"ada@example.com","person_fields":"names,emailAddresses"}`))
			if duplicate {
				if err == nil || gets != 0 || reads != 2 {
					t.Fatal("ambiguous contact selected", err, reads, gets)
				}

				return
			}

			if err != nil || reads != 2 || gets != 1 {
				t.Fatal(err, reads, gets)
			}

			raw := got.(map[string]json.RawMessage)
			if string(raw["futureField"]) != "9007199254740993" || string(raw["metadata"]) != `{"deleted":false}` {
				t.Fatal("lossy raw person", raw)
			}
		})
	}
}

func TestContactsReadLimitsAndEmptyResults(t *testing.T) {
	requests := 0

	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		requests++

		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/v1/people:searchContacts":
			want := "30"
			if r.URL.Query().Get("query") == "" {
				want = "1"
			}

			if r.URL.Query().Get("pageSize") != want {
				t.Error("wrong search limit", r.URL.RawQuery)
			}

			w.Write([]byte(`{"results":[]}`))
		case "/v1/people:listDirectoryPeople":
			if r.URL.Query().Get("pageSize") != "50" {
				t.Error("directory default changed", r.URL.RawQuery)
			}

			w.Write([]byte(`{"people":[]}`))
		default:
			t.Error("unexpected route", r.URL)
			http.NotFound(w, r)
		}
	})
	if _, err := s.Search(context.Background(), core.Access{}, SearchInput{ListInput: ListInput{Max: 50}, Query: "Ada"}); err != nil {
		t.Fatal("source search max=50 rejected", err)
	}

	if _, err := s.ListDirectory(context.Background(), core.Access{}, ListInput{FailEmpty: true}); err == nil {
		t.Fatal("empty directory not reported")
	}

	if requests != 3 {
		t.Fatal("search warmup missing", requests)
	}
}

func TestCreateAllFlattenedFieldsReachGoogle(t *testing.T) {
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var p map[string]json.RawMessage
		json.NewDecoder(r.Body).Decode(&p)

		expected := map[string]string{"names": `[{"familyName":"Lovelace","givenName":"Ada"}]`, "emailAddresses": `[{"value":"ada@example.com"}]`, "phoneNumbers": `[{"value":"+12025550123"}]`, "organizations": `[{"name":"Org","title":"Engineer"}]`, "urls": `[{"value":"https://example.com"}]`, "biographies": `[{"contentType":"TEXT_PLAIN","value":"Note"}]`, "addresses": `[{"streetAddress":"Street"}]`, "genders": `[{"value":"female"}]`, "userDefined": `[{"key":"key","value":"value"}]`, "relations": `[{"person":"Charles","type":"friend"}]`}
		for field, want := range expected {
			var a, b any
			json.Unmarshal(p[field], &a)
			json.Unmarshal([]byte(want), &b)

			if !reflect.DeepEqual(a, b) {
				t.Errorf("field %s got %s want %s", field, p[field], want)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"resourceName":"people/new"}`))
	})

	r := registry.New()
	if err := s.Register(r); err != nil {
		t.Fatal(err)
	}
	d, _ := r.Get("contacts_create")

	_, err := d.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p","request_id":"r","given":"Ada","family":"Lovelace","email":"ada@example.com","phone":"+12025550123","org":"Org","title":"Engineer","url":["https://example.com"],"note":"Note","address":["Street"],"gender":"female","custom":["key=value"],"relation":["friend=Charles"]}`))
	if err != nil {
		t.Fatal(err)
	}
}

func TestContactsRemainingReadAndDeleteWireContracts(t *testing.T) {
	for _, tc := range []struct {
		name, path, collection, scope, args string
		search, mutation                    bool
	}{
		{"contacts_list", "/v1/people/me/connections", "connections", people.ContactsReadonlyScope, `"max":7,"page":"start","all_pages":true`, false, false},
		{"contacts_other_list", "/v1/otherContacts", "otherContacts", people.ContactsOtherReadonlyScope, `"max":7,"page":"start","all_pages":true,"fail_empty":true`, false, false},
		{"contacts_directory_search", "/v1/people:searchDirectoryPeople", "people", people.DirectoryReadonlyScope, `"query":"Ada","max":7,"page":"start","all_pages":true,"fail_empty":true`, false, false},
		{"contacts_other_search", "/v1/otherContacts:search", "results", people.ContactsOtherReadonlyScope, `"query":"Ada","max":7`, true, false},
		{"contacts_delete", "/v1/people/x:deleteContact", "", people.ContactsScope, `"resource_name":"people/x","request_id":"r"`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++

				w.Header().Set("Content-Type", "application/json")

				if r.URL.Path != tc.path {
					t.Error("wrong endpoint", r.URL.Path, tc.path)
				}

				if tc.mutation {
					if r.Method != "DELETE" {
						t.Error("wrong mutation method")
					}

					w.Write([]byte(`{}`))

					return
				}

				if r.Method != "GET" {
					t.Error("read used mutation method")
				}

				want := "7"
				if tc.search && calls == 1 {
					want = "1"
				}

				if r.URL.Query().Get("pageSize") != want {
					t.Error("page size lost", r.URL.RawQuery)
				}

				if tc.search {
					if calls == 1 {
						if r.URL.Query().Get("query") != "" {
							t.Error("warmup missing")
						}

						w.Write([]byte(`{"results":[]}`))

						return
					}

					if r.URL.Query().Get("query") != "Ada" {
						t.Error("query lost")
					}

					w.Write([]byte(`{"results":[{"person":{"resourceName":"people/x"}}]}`))

					return
				}

				if tc.name == "contacts_directory_search" && r.URL.Query().Get("query") != "Ada" {
					t.Error("directory query lost")
				}

				token := "start"
				if calls == 2 {
					token = "next"
				}

				if r.URL.Query().Get("pageToken") != token {
					t.Error("page token lost", r.URL.RawQuery)
				}

				response := map[string]any{tc.collection: []any{map[string]any{"resourceName": "people/x"}}}
				if calls == 1 {
					response["nextPageToken"] = "next"
				}

				json.NewEncoder(w).Encode(response)
			})

			r := registry.New()
			if err := s.Register(r); err != nil {
				t.Fatal(err)
			}
			d, _ := r.Get(tc.name)

			effect := "read"
			if tc.mutation {
				effect = "destructive"
			}

			if d.Effect != effect || d.MutatesProvider != tc.mutation {
				t.Fatal("wrong operation policy", d)
			}

			result, err := d.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"p",`+tc.args+`}`))
			if err != nil {
				t.Fatal(err)
			}

			if tc.mutation {
				if calls != 1 {
					t.Fatal(calls)
				}
			} else {
				page := result.(registry.Page[*people.Person])

				want := 2
				if tc.search {
					want = 1
				}

				if !page.Complete || len(page.Items) != want || calls != 2 {
					t.Fatal(page, calls)
				}
			}

			for _, scope := range p.scopes {
				if scope != tc.scope {
					t.Fatal("wrong OAuth scope", scope, tc.scope)
				}
			}
		})
	}
}

func TestContactsFieldReviewsMatchNativeSchemas(t *testing.T) {
	root := filepath.Join("..", "..", "..")

	b, err := os.ReadFile(filepath.Join(root, "testdata/parity-evidence/operation-inventory.json"))
	if err != nil {
		t.Fatal(err)
	}

	var inv parity.Inventory
	if err = json.Unmarshal(b, &inv); err != nil {
		t.Fatal(err)
	}

	b, err = os.ReadFile(filepath.Join(root, "testdata/parity-evidence/contacts-parity-reviews.json"))
	if err != nil {
		t.Fatal(err)
	}

	var reviews map[string]parity.Review
	if err = json.Unmarshal(b, &reviews); err != nil {
		t.Fatal(err)
	}

	if len(reviews) != 17 {
		t.Fatal("Contacts surface not fully reviewed", len(reviews))
	}

	if err = parity.ValidateEvidence(root, reviews); err != nil {
		t.Fatal(err)
	}

	r := registry.New()
	if err = (&Service{}).Register(r); err != nil {
		t.Fatal(err)
	}

	report, err := parity.Analyze(inv, r, reviews)
	if err != nil {
		t.Fatal(err)
	}

	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" {
			t.Fatalf("%s: %v", row.ID, row.Gaps)
		}
	}
}
