package contacts

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestBatchCreateTruncatedResponseNeverCompletes(t *testing.T) {
	calls := 0
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++

		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"createdPeople":[{"person":{"resourceName":"people/created"}}]}`))
	})

	contacts := make([]*people.Person, 201)
	for i := range contacts {
		contacts[i] = &people.Person{Names: []*people.Name{{GivenName: "Person"}}}
	}

	result, err := s.BatchCreate(context.Background(), core.Access{}, BatchCreateInput{Contacts: contacts})
	if err != nil {
		t.Fatal(err)
	}

	if result.Complete || result.Completed != 1 || calls != 1 || result.Batches[0].State != "incomplete_response" || result.Batches[1].State != "not_attempted" {
		t.Fatalf("truncated response counted as success: %+v calls=%d", result, calls)
	}

	if len(result.Batches[0].InputIndexes) != 200 {
		t.Fatal("input positions missing for reconciliation")
	}
}

func TestBatchGetRejectsEmptyDuplicateAndWrongResourceResponses(t *testing.T) {
	for _, body := range []string{`{}`, `{"responses":[{"person":{"resourceName":"people/a"}},{"person":{"resourceName":"people/a"}}]}`, `{"responses":[{"requestedResourceName":"people/a","person":{"resourceName":"people/wrong"}},{"person":{"resourceName":"people/b"}}]}`} {
		t.Run(body, func(t *testing.T) {
			s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) })

			result, err := s.BatchGet(context.Background(), core.Access{}, BatchGetInput{ResourceNames: []string{"people/a", "people/b"}})
			if err != nil {
				t.Fatal(err)
			}

			if result.Complete || result.Batches[0].State != "incomplete_response" {
				t.Fatalf("inconsistent response accepted: %+v", result)
			}
		})
	}
}

func TestDedupeDeleteRecheckBindsReturnedPersonIdentity(t *testing.T) {
	_, err := validateContactsBatchGet([]string{"people/a"}, &people.GetPeopleResponse{Responses: []*people.PersonResponse{{RequestedResourceName: "people/a", Person: &people.Person{ResourceName: "people/b"}}}})
	if err == nil {
		t.Fatal("different resource accepted under requested name")
	}
}

func TestFlattenedEditPreservesUnmodifiedNameAndOrganizations(t *testing.T) {
	var submitted people.Person
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{"resourceName":"people/a","metadata":{"sources":[{"type":"CONTACT","etag":"e"}]},"names":[{"givenName":"Old","familyName":"Family","middleName":"Middle","honorificPrefix":"Dr."}],"organizations":[{"name":"Company","title":"Old title","department":"Research"},{"name":"Second company","title":"Advisor"}]}`))
			return
		}

		if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil {
			t.Error(err)
		}

		w.Write([]byte(`{"resourceName":"people/a"}`))
	})
	given, title := "New", "New title"

	_, err := s.Update(context.Background(), core.Access{}, UpdateInput{ResourceName: "people/a", ContactFields: ContactFields{Given: &given, Title: &title}})
	if err != nil {
		t.Fatal(err)
	}

	if len(submitted.Names) != 1 || submitted.Names[0].MiddleName != "Middle" || submitted.Names[0].HonorificPrefix != "Dr." || submitted.Names[0].GivenName != "New" {
		t.Fatal("unmodified name data lost", submitted.Names)
	}

	if len(submitted.Organizations) != 2 || submitted.Organizations[0].Department != "Research" || submitted.Organizations[1].Name != "Second company" {
		t.Fatal("unmodified organization data lost", submitted.Organizations)
	}
}

func TestGetRejectsConflictingSelectors(t *testing.T) {
	if err := (GetInput{ResourceName: "people/a", Identifier: "b@example.test"}).Validate(); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatal("ambiguous selectors accepted", err)
	}
}

func TestClearingSimplifiedOrganizationFieldsPreservesOtherDetails(t *testing.T) {
	empty := ""
	p := &people.Person{Organizations: []*people.Organization{{Name: "Company", Title: "Role", Department: "Research"}, {Name: "Other"}}}
	(ContactFields{Organization: &empty, Title: &empty}).apply(p)

	if len(p.Organizations) != 2 || p.Organizations[0].Department != "Research" || p.Organizations[0].Name != "" || p.Organizations[0].Title != "" || p.Organizations[1].Name != "Other" {
		t.Fatal("organization details lost", p.Organizations)
	}
}

func TestExportNameSelectionAndAmbiguity(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantErr    bool
	}{
		{"unique", `{"results":[{"person":{"resourceName":"people/a","names":[{"givenName":"Ada"}]}}]}`, false},
		{"ambiguous", `{"results":[{"person":{"resourceName":"people/a"}},{"person":{"resourceName":"people/b"}}]}`, true},
		{"missing", `{}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tc.body)) })

			p, err := s.exportSelection(context.Background(), core.Access{}, ExportInput{Selector: "Ada"})
			if (err != nil) != tc.wantErr {
				t.Fatalf("person=%v error=%v", p, err)
			}

			if !tc.wantErr && p.ResourceName != "people/a" {
				t.Fatal(p)
			}
		})
	}
}

func TestExportPageRequiresAll(t *testing.T) {
	for _, in := range []ExportInput{{Selector: "Ada", Page: "token"}, {Query: "Ada", Page: "token"}} {
		if in.Validate() == nil {
			t.Fatal("ignored page accepted")
		}
	}
}

func TestDedupeCloneDoesNotReemitRemovedReadOnlyFields(t *testing.T) {
	source := &people.Person{ResourceName: "people/x", Photos: []*people.Photo{{Default: true}}, Skills: []*people.Skill{{Value: "legacy"}}, Names: []*people.Name{{GivenName: "A"}}}

	clone, err := cloneContactPerson(source)
	if err != nil {
		t.Fatal(err)
	}

	clearNonMutableContactFields(clone)

	b, err := json.Marshal(clone)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	json.Unmarshal(b, &fields)

	if _, ok := fields["photos"]; ok {
		t.Fatal("read-only photos re-emitted", string(b))
	}

	if _, ok := fields["skills"]; ok {
		t.Fatal("read-only skills re-emitted", string(b))
	}

	if _, ok := fields["names"]; !ok {
		t.Fatal("writable names lost")
	}
}
