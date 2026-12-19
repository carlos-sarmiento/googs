package contacts

import (
	"context"
	"sort"
	"strings"

	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type BatchGetInput struct {
	registry.AccountInput
	ResourceNames []string `json:"resource_names"`
}
type BatchDeleteInput struct {
	registry.MutationInput
	ResourceNames []string `json:"resource_names"`
}
type BatchCreateInput struct {
	registry.MutationInput
	Contacts []*people.Person `json:"contacts,omitempty"`
	UploadID string           `json:"upload_id,omitempty"`
}
type BatchUpdateInput struct {
	registry.MutationInput
	Contacts     map[string]*people.Person `json:"contacts,omitempty"`
	UploadID     string                    `json:"upload_id,omitempty"`
	UpdateFields []string                  `json:"update_fields,omitempty"`
}

func namesValid(names []string) error {
	if len(names) == 0 || len(names) > 10000 {
		return invalid("provide 1 through 10000 resources")
	}
	seen := map[string]bool{}

	for _, n := range names {
		if e := resource(n); e != nil {
			return e
		}

		if seen[n] {
			return invalid("duplicate resource")
		}
		seen[n] = true
	}

	return nil
}
func (in BatchGetInput) Validate() error    { return namesValid(in.ResourceNames) }
func (in BatchDeleteInput) Validate() error { return namesValid(in.ResourceNames) }
func (in BatchCreateInput) Validate() error {
	if in.UploadID != "" {
		if len(in.Contacts) > 0 {
			return invalid("upload_id conflicts with contacts")
		}

		return nil
	}

	if len(in.Contacts) == 0 || len(in.Contacts) > 10000 {
		return invalid("provide 1 through 10000 contacts")
	}

	for _, p := range in.Contacts {
		if _, e := personFields(p, false); e != nil {
			return e
		}
	}

	return nil
}

func (in BatchUpdateInput) Validate() error {
	if in.UploadID != "" {
		if len(in.Contacts) > 0 {
			return invalid("upload_id conflicts with contacts")
		}

		return nil
	}

	if len(in.Contacts) == 0 || len(in.Contacts) > 10000 {
		return invalid("provide 1 through 10000 contacts")
	}

	for id, p := range in.Contacts {
		fields := in.UpdateFields
		if len(fields) == 0 {
			var err error

			fields, err = personFields(p, true)
			if err != nil {
				return err
			}
		}

		if e := (UpdateInput{ResourceName: id, Contact: p, UpdateFields: fields}).Validate(); e != nil {
			return e
		}
	}

	return nil
}

type BatchOutcome struct {
	Index         int                      `json:"index"`
	Count         int                      `json:"count"`
	ResourceNames []string                 `json:"resource_names,omitempty"`
	InputIndexes  []int                    `json:"input_indexes,omitempty"`
	Confirmed     int                      `json:"confirmed"`
	State         string                   `json:"state"`
	People        []*people.PersonResponse `json:"people,omitempty"`
	Error         *core.Error              `json:"error,omitempty"`
}
type BatchResult struct {
	Requested int            `json:"requested"`
	Completed int            `json:"completed"`
	Complete  bool           `json:"complete"`
	Batches   []BatchOutcome `json:"batches"`
}

func batchPlans(n, limit int) BatchResult {
	r := BatchResult{Requested: n, Batches: []BatchOutcome{}}
	for i := 0; i < n; i += limit {
		r.Batches = append(r.Batches, BatchOutcome{Index: i / limit, Count: min(n-i, limit), State: "not_attempted"})
	}

	return r
}

func finishBatch(r *BatchResult, index int, persons []*people.PersonResponse, err error, expectPeople ...bool) bool {
	o := &r.Batches[index]

	o.People = persons
	if err != nil {
		o.State = "outcome_unknown"
		o.Error = core.PublicError(err)

		return false
	}

	expects := len(expectPeople) == 0 || expectPeople[0]
	if !expects {
		o.Confirmed = o.Count
		r.Completed += o.Count
		o.State = "completed"
		r.Complete = r.Completed == r.Requested

		return true
	}

	expected := map[string]bool{}
	for _, name := range o.ResourceNames {
		expected[name] = true
	}
	seen := map[string]bool{}
	malformed := len(persons) != o.Count
	failed := false

	for _, p := range persons {
		if p == nil || p.Status != nil && p.Status.Code != 0 || p.HttpStatusCode >= 400 {
			failed = true
			continue
		}

		if p.Person == nil || p.Person.ResourceName == "" {
			malformed = true
			continue
		}

		name := p.Person.ResourceName
		if seen[name] || len(expected) > 0 && !expected[name] || p.RequestedResourceName != "" && p.RequestedResourceName != name {
			malformed = true
			continue
		}
		seen[name] = true
		o.Confirmed++
	}

	r.Completed += o.Confirmed
	if malformed {
		o.State = "incomplete_response"
		o.Error = core.E("provider_error", 502, "Google returned incomplete or inconsistent batch outcomes; inspect confirmed resources before retrying")

		return false
	}

	if failed {
		o.State = "partial_failure"
		o.Error = core.E("provider_error", 502, "Google rejected one or more batch items; inspect per-item status")

		return false
	}
	o.State = "completed"
	r.Complete = r.Completed == r.Requested

	return true
}

func (s *Service) BatchGet(ctx context.Context, a core.Access, in BatchGetInput) (BatchResult, error) {
	if e := in.Validate(); e != nil {
		return BatchResult{}, core.BeforeEffect(e)
	}
	r := batchPlans(len(in.ResourceNames), 200)

	c, e := s.client(ctx, a.Account, people.ContactsReadonlyScope)
	if e != nil {
		return r, core.BeforeEffect(e)
	}

	for i := range r.Batches {
		start := i * 200
		r.Batches[i].ResourceNames = append([]string{}, in.ResourceNames[start:start+r.Batches[i].Count]...)

		p, e := c.People.GetBatchGet().ResourceNames(in.ResourceNames[start : start+r.Batches[i].Count]...).PersonFields(readMask).Sources("READ_SOURCE_TYPE_CONTACT").Context(ctx).Do()
		if e != nil {
			return r, wrapErr(e)
		}

		if !finishBatch(&r, i, p.Responses, nil) {
			break
		}
	}

	return r, nil
}

func (s *Service) batchCreate(ctx context.Context, a core.Access, in BatchCreateInput) (BatchResult, error) {
	if e := in.Validate(); e != nil {
		return BatchResult{}, core.BeforeEffect(e)
	}
	r := batchPlans(len(in.Contacts), 200)

	c, e := s.client(ctx, a.Account, people.ContactsScope)
	if e != nil {
		return r, core.BeforeEffect(e)
	}

	for i := range r.Batches {
		start := i * 200
		for index := start; index < start+r.Batches[i].Count; index++ {
			r.Batches[i].InputIndexes = append(r.Batches[i].InputIndexes, index)
		}

		contacts := []*people.ContactToCreate{}
		for _, p := range in.Contacts[start : start+r.Batches[i].Count] {
			contacts = append(contacts, &people.ContactToCreate{ContactPerson: p})
		}
		p, e := c.People.BatchCreateContacts(&people.BatchCreateContactsRequest{Contacts: contacts, ReadMask: readMask, Sources: []string{"READ_SOURCE_TYPE_CONTACT"}}).Context(ctx).Do()

		var persons []*people.PersonResponse
		if p != nil {
			persons = p.CreatedPeople
		}

		if !finishBatch(&r, i, persons, e) {
			break
		}
	}

	return r, nil
}

func (s *Service) BatchDelete(ctx context.Context, a core.Access, in BatchDeleteInput) (BatchResult, error) {
	if e := in.Validate(); e != nil {
		return BatchResult{}, core.BeforeEffect(e)
	}
	r := batchPlans(len(in.ResourceNames), 500)

	c, e := s.client(ctx, a.Account, people.ContactsScope)
	if e != nil {
		return r, core.BeforeEffect(e)
	}

	for i := range r.Batches {
		start := i * 500
		r.Batches[i].ResourceNames = append([]string{}, in.ResourceNames[start:start+r.Batches[i].Count]...)

		_, e := c.People.BatchDeleteContacts(&people.BatchDeleteContactsRequest{ResourceNames: in.ResourceNames[start : start+r.Batches[i].Count]}).Context(ctx).Do()
		if !finishBatch(&r, i, nil, e, false) {
			break
		}
	}

	return r, nil
}

func (s *Service) batchUpdate(ctx context.Context, a core.Access, in BatchUpdateInput) (BatchResult, error) {
	if e := in.Validate(); e != nil {
		return BatchResult{}, core.BeforeEffect(e)
	}
	r := batchPlans(len(in.Contacts), 200)

	c, e := s.client(ctx, a.Account, people.ContactsScope)
	if e != nil {
		return r, core.BeforeEffect(e)
	}

	names := []string{}
	for name := range in.Contacts {
		names = append(names, name)
	}

	sort.Strings(names)

	for i := range r.Batches {
		start := i * 200
		r.Batches[i].ResourceNames = append([]string{}, names[start:start+r.Batches[i].Count]...)
		contacts := map[string]people.Person{}

		for _, name := range names[start : start+r.Batches[i].Count] {
			p := in.Contacts[name]
			forceEmpty(p, in.UpdateFields)
			contacts[name] = *p
		}
		p, e := c.People.BatchUpdateContacts(&people.BatchUpdateContactsRequest{Contacts: contacts, UpdateMask: strings.Join(in.UpdateFields, ","), ReadMask: readMask, Sources: []string{"READ_SOURCE_TYPE_CONTACT"}}).Context(ctx).Do()
		persons := []*people.PersonResponse{}

		if p != nil {
			keys := []string{}
			for k := range p.UpdateResult {
				keys = append(keys, k)
			}

			sort.Strings(keys)

			for _, k := range keys {
				value := p.UpdateResult[k]
				if value.RequestedResourceName == "" {
					value.RequestedResourceName = k
				}
				persons = append(persons, &value)
			}
		}

		if !finishBatch(&r, i, persons, e) {
			break
		}
	}

	return r, nil
}

func (s *Service) registerBatch(r *registry.Registry, d func(string, string, string) registry.Descriptor) error {
	for _, f := range []func() error{
		func() error {
			return registry.Add(r, d("contacts.batch.get", "read", "Read exact contact resources in provider-sized batches."), s.BatchGet)
		},
		func() error {
			return registry.Add(r, d("contacts.batch.create", "write", "Create contacts in batches; incomplete results explicitly identify unknown and unattempted batches."), s.BatchCreate)
		},
		func() error {
			return registry.Add(r, d("contacts.batch.update", "write", "Update etag-bound contacts in batches, preserving explicit field clears."), s.BatchUpdate)
		},
		func() error {
			return registry.Add(r, d("contacts.batch.delete", "destructive", "Delete exact contact resources in batches with explicit outcome reporting."), s.BatchDelete)
		},
	} {
		if e := f(); e != nil {
			return e
		}
	}

	return nil
}
