package contacts

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestDedupePreviewHasNoWritesAndDynamicDestructivePolicy(t *testing.T) {
	writes := 0
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			writes++
		}
		w.Write([]byte(`{"connections":[{"resourceName":"people/a","emailAddresses":[{"value":"same@example.test"}]},{"resourceName":"people/b","emailAddresses":[{"value":"same@example.test"}]}]}`))
	})
	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}
	op, _ := reg.Get("contacts_dedupe")
	preview := json.RawMessage(`{"account":"personal"}`)
	if e := op.Validate(preview); e != nil {
		t.Fatal(e)
	}
	_, effect, e := op.Resolve(preview)
	if e != nil || effect != "read" {
		t.Fatal(effect, e)
	}
	result, e := op.Invoke(context.Background(), core.Access{}, preview)
	if e != nil {
		t.Fatal(e)
	}
	got := result.(DedupeResult)
	if len(got.Groups) != 1 || got.Applied || writes != 0 {
		t.Fatal(got, writes)
	}
	apply := json.RawMessage(`{"account":"personal","apply":true,"request_id":"10000000-0000-4000-8000-000000000001"}`)
	_, effect, e = op.Resolve(apply)
	if e != nil || effect != "destructive" {
		t.Fatal(effect, e)
	}
	if e = op.Validate(json.RawMessage(`{"account":"personal","apply":true}`)); e == nil {
		t.Fatal("apply without request identity accepted")
	}
}

func TestDedupeRejectsDataLossBeforeMutation(t *testing.T) {
	a := &people.Person{ResourceName: "people/a", Metadata: &people.PersonMetadata{Sources: []*people.Source{{Type: "CONTACT", Etag: "a"}}}, EmailAddresses: []*people.EmailAddress{{Value: "same@example.test"}}}
	b := &people.Person{ResourceName: "people/b", Metadata: &people.PersonMetadata{Sources: []*people.Source{{Type: "CONTACT", Etag: "b"}}}, Photos: []*people.Photo{{Url: "photo", Default: false}}, EmailAddresses: []*people.EmailAddress{{Value: "same@example.test"}}}
	_, e := buildContactsDedupeApplyPlan(contactsDedupeGroup{Primary: a, Members: []*people.Person{a, b}})
	if e == nil {
		t.Fatal("nonmergeable photo would have been lost")
	}
	b.Photos = nil
	a.Birthdays = []*people.Birthday{{Date: &people.Date{Year: 2000, Month: 1, Day: 1}}}
	b.Birthdays = []*people.Birthday{{Date: &people.Date{Year: 2001, Month: 1, Day: 1}}}
	_, e = buildContactsDedupeApplyPlan(contactsDedupeGroup{Primary: a, Members: []*people.Person{a, b}})
	if e == nil {
		t.Fatal("conflicting singleton silently merged")
	}
}

func TestDedupeApplyMergesThenRechecksBeforeDelete(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "changed-etag"}[changed], func(t *testing.T) {
			writes := []string{}
			person := func(id string) map[string]any {
				return map[string]any{"resourceName": "people/" + id, "emailAddresses": []any{map[string]string{"value": "same@example.test"}}, "metadata": map[string]any{"sources": []any{map[string]string{"type": "CONTACT", "etag": id}}}}
			}
			s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == "/v1/people/me/connections":
					json.NewEncoder(w).Encode(map[string]any{"connections": []any{person("a"), person("b")}})
				case r.URL.Path == "/v1/people/a":
					json.NewEncoder(w).Encode(person("a"))
				case r.URL.Path == "/v1/people/b":
					json.NewEncoder(w).Encode(person("b"))
				case r.URL.Path == "/v1/people/a:updateContact":
					writes = append(writes, "update")
					w.Write([]byte(`{"resourceName":"people/a"}`))
				case r.URL.Path == "/v1/people:batchGet":
					p := person("b")
					if changed {
						p["metadata"] = map[string]any{"sources": []any{map[string]string{"type": "CONTACT", "etag": "new"}}}
					}
					json.NewEncoder(w).Encode(map[string]any{"responses": []any{map[string]any{"requestedResourceName": "people/b", "person": p}}})
				case r.URL.Path == "/v1/people:batchDeleteContacts":
					writes = append(writes, "delete")
					w.Write([]byte(`{}`))
				default:
					t.Error("unexpected dedupe route", r.Method, r.URL)
					http.NotFound(w, r)
				}
			})
			result, e := s.Dedupe(context.Background(), core.Access{}, DedupeInput{Apply: true, RequestID: "10000000-0000-4000-8000-000000000001"})
			if e != nil {
				t.Fatal(e)
			}
			if changed {
				if result.Complete || result.Error == nil || len(writes) != 1 {
					t.Fatal("changed contact deleted", result, writes)
				}
			} else {
				if !result.Complete || result.GroupsMerged != 1 || result.ContactsDeleted != 1 || len(writes) != 2 {
					t.Fatal("merge did not complete", result, writes)
				}
			}
		})
	}
}
