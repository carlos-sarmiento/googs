package contacts

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type fixtureProvider struct {
	client *http.Client
	mu     sync.Mutex
	scopes []string
}

func (p *fixtureProvider) Client(_ core.Account, scopes ...string) (*http.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scopes = append(p.scopes, scopes...)

	return p.client, nil
}

func fixture(t *testing.T, handler http.HandlerFunc) (*Service, *fixtureProvider) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	provider := &fixtureProvider{client: server.Client()}
	delay := time.Duration(0)

	return &Service{Accounts: provider, Endpoint: server.URL + "/", SearchWarmupDelay: &delay}, provider
}

func TestNativeRegistryAndScopedDirectoryPagination(t *testing.T) {
	calls := 0
	s, p := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++

		if r.URL.Path != "/v1/people:listDirectoryPeople" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}

		if r.URL.Query().Get("pageToken") == "" {
			w.Write([]byte(`{"people":[{"resourceName":"people/first"}],"nextPageToken":"second"}`))
		} else {
			w.Write([]byte(`{"people":[{"resourceName":"people/second"}]}`))
		}
	})

	reg := registry.New()
	if e := s.Register(reg); e != nil {
		t.Fatal(e)
	}
	op, _ := reg.Get("contacts_directory_list")

	value, e := op.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","all_pages":true}`))
	if e != nil {
		t.Fatal(e)
	}

	got := value.(registry.Page[*people.Person])
	if len(got.Items) != 2 || !got.Complete || calls != 2 {
		t.Fatalf("%+v calls=%d", got, calls)
	}

	if len(p.scopes) == 0 || p.scopes[0] != people.DirectoryReadonlyScope {
		t.Fatal("directory did not request its own OAuth scope")
	}

	if len(reg.List()) != 17 {
		t.Fatal("unexpected registered contacts count", len(reg.List()))
	}
}

func TestUpdatePreservesETagAndExplicitClears(t *testing.T) {
	sent := false
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		sent = true

		if r.Method != "PATCH" || r.URL.Path != "/v1/people/123:updateContact" || r.URL.Query().Get("updatePersonFields") != "emailAddresses" {
			t.Error("wrong update route", r.URL)
		}

		var body map[string]json.RawMessage
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}

		if string(body["emailAddresses"]) != "[]" {
			t.Errorf("clear omitted: %s", body["emailAddresses"])
		}

		if !bytes.Contains(body["metadata"], []byte(`"etag":"original"`)) {
			t.Error("source etag lost")
		}

		w.Write([]byte(`{"resourceName":"people/123"}`))
	})
	p := &people.Person{Metadata: &people.PersonMetadata{Sources: []*people.Source{{Type: "CONTACT", Etag: "original"}}}}

	_, e := s.Update(context.Background(), core.Access{}, UpdateInput{ResourceName: "people/123", Contact: p, UpdateFields: []string{"emailAddresses"}})
	if e != nil || !sent {
		t.Fatal(e, sent)
	}
	p.Metadata.Sources[0].Etag = ""
	sent = false

	_, e = s.Update(context.Background(), core.Access{}, UpdateInput{ResourceName: "people/123", Contact: p, UpdateFields: []string{"emailAddresses"}})
	if e == nil || sent {
		t.Fatal("missing etag reached provider")
	}
}

func TestCompactGetEmailDoesNotSelectFuzzyFirstHit(t *testing.T) {
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") == "" {
			w.Write([]byte(`{}`))
			return
		}

		w.Write([]byte(`{"results":[{"person":{"resourceName":"people/wrong","emailAddresses":[{"value":"wrong@example.test"}]}},{"person":{"resourceName":"people/right","emailAddresses":[{"value":"wanted@example.test"}]}}]}`))
	})

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}
	d, _ := r.Get("contacts_get")

	result, e := d.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","resource_name":"wanted@example.test"}`))
	if e != nil {
		t.Fatal(e)
	}

	if result.(*people.Person).ResourceName != "people/right" {
		t.Fatal("fuzzy first result selected")
	}
}

func TestBatchMutationStopsAfterUnknownOutcome(t *testing.T) {
	calls := 0
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++

		http.Error(w, "synthetic failure", http.StatusServiceUnavailable)
	})

	names := []string{}
	for i := 0; i < 501; i++ {
		names = append(names, "people/"+strings.Repeat("a", i+1))
	}

	result, e := s.BatchDelete(context.Background(), core.Access{}, BatchDeleteInput{ResourceNames: names})
	if e != nil {
		t.Fatal(e)
	}

	if calls != 1 || result.Complete || result.Completed != 0 || len(result.Batches) != 2 || result.Batches[0].State != "outcome_unknown" || result.Batches[1].State != "not_attempted" {
		t.Fatalf("%+v calls=%d", result, calls)
	}
}

func TestVCardEscapingAndFolding(t *testing.T) {
	p := &people.Person{ResourceName: "people/123", Names: []*people.Name{{GivenName: "Alice;Bob", FamilyName: "Test"}}, Biographies: []*people.Biography{{Value: strings.Repeat("é", 80) + "\nsecond"}}, EmailAddresses: []*people.EmailAddress{{Value: "test@example.test", Type: "work"}}}

	var buf bytes.Buffer
	if e := writeContactsVCard(&buf, []*people.Person{p}, nil); e != nil {
		t.Fatal(e)
	}

	output := buf.String()
	if !strings.Contains(output, "Alice\\;Bob") || !strings.Contains(output, "\\nsecond") || !strings.HasSuffix(output, "END:VCARD\r\n") {
		t.Fatal(output)
	}

	for _, line := range strings.Split(output, "\r\n") {
		if len(line) > 75 {
			t.Fatalf("vCard line exceeds byte limit: %d", len(line))
		}
	}
}

func TestRepeatedPageTokenFails(t *testing.T) {
	_, e := pages(context.Background(), ListInput{AllPages: true}, func(string) ([]*people.Person, string, error) { return nil, "same", nil })
	if e == nil {
		t.Fatal("repeated page accepted")
	}
}

func TestFlattenedUpdatePreservesUnchangedNameAndAllowsExplicitClear(t *testing.T) {
	s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			w.Write([]byte(`{"resourceName":"people/123","names":[{"givenName":"Old","familyName":"Keep"}],"emailAddresses":[{"value":"old@example.test"}],"metadata":{"sources":[{"type":"CONTACT","etag":"snapshot"}]}}`))
			return
		}

		var p people.Person
		if e := json.NewDecoder(r.Body).Decode(&p); e != nil {
			t.Error(e)
		}

		if len(p.Names) != 1 || p.Names[0].GivenName != "New" || p.Names[0].FamilyName != "Keep" {
			t.Error("unchanged family lost", p.Names)
		}

		if p.EmailAddresses == nil || len(p.EmailAddresses) != 0 {
			t.Error("explicit email clear lost")
		}

		if contactsBatchContactSource(&p).Etag != "snapshot" {
			t.Error("fresh source etag missing")
		}

		w.Write([]byte(`{"resourceName":"people/123"}`))
	})

	r := registry.New()
	if e := s.Register(r); e != nil {
		t.Fatal(e)
	}
	d, _ := r.Get("contacts_update")

	_, e := d.Invoke(context.Background(), core.Access{}, json.RawMessage(`{"account":"personal","request_id":"10000000-0000-4000-8000-000000000001","resource_name":"people/123","given":"New","email":""}`))
	if e != nil {
		t.Fatal(e)
	}

	if e = d.Validate(json.RawMessage(`{"account":"personal","request_id":"10000000-0000-4000-8000-000000000001","resource_name":"people/123","given":"New","contact":{"names":[{"givenName":"Other"}]}}`)); e == nil {
		t.Fatal("conflicting typed/flattened input accepted")
	}
}

func TestBatchItemFailureNeverCountsAsComplete(t *testing.T) {
	r := batchPlans(2, 200)

	ok := finishBatch(&r, 0, []*people.PersonResponse{{Person: &people.Person{ResourceName: "people/a"}}, {Status: &people.Status{Code: 3}}}, nil)
	if ok || r.Complete || r.Completed != 1 || r.Batches[0].State != "partial_failure" {
		t.Fatal("item-level rejection counted as successful batch", r)
	}
}
