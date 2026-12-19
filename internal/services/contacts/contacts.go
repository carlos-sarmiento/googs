// Package contacts implements native, account-bound Google People operations.
package contacts

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"time"

	"google.golang.org/api/option"
	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

const (
	readMask  = "names,emailAddresses,phoneNumbers,birthdays,organizations,urls,biographies,addresses,genders,userDefined,relations,metadata,nicknames,memberships,events,externalIds,imClients,interests,locales,locations,occupations,sipAddresses,clientData,calendarUrls,miscKeywords"
	otherMask = "names,emailAddresses,phoneNumbers,metadata"
)

var mutable = map[string]bool{}

func init() {
	for _, s := range strings.Split(readMask, ",") {
		if s != "metadata" {
			mutable[s] = true
		}
	}
}

type Service struct {
	Accounts          accounts.Provider
	Transfers         *transfers.Store
	Endpoint          string
	SearchWarmupDelay *time.Duration
}

func (s *Service) client(ctx context.Context, a core.Account, scope string) (*people.Service, error) {
	c, err := s.Accounts.Client(a, scope)
	if err != nil {
		return nil, wrapErr(err)
	}

	opts := []option.ClientOption{option.WithHTTPClient(c)}
	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(people.NewService(ctx, opts...))
}
func invalid(s string) error { return core.E("invalid_argument", 400, s) }
func resource(s string) error {
	if !strings.HasPrefix(s, "people/") || len(s) <= 7 || strings.ContainsAny(strings.TrimPrefix(s, "people/"), "/ \t\r\n?#") {
		return invalid("expected an exact people/... resource name")
	}

	return nil
}

func size(n int64, maxSize int64) (int64, error) {
	if n == 0 {
		return min(int64(100), maxSize), nil
	}

	if n < 1 || n > maxSize {
		return 0, invalid("page size is outside provider limits")
	}

	return n, nil
}

type GetInput struct {
	registry.AccountInput
	ResourceName string `json:"resource_name,omitempty"`
	Identifier   string `json:"identifier,omitempty"`
	PersonFields string `json:"person_fields,omitempty"`
}

func (in GetInput) Validate() error {
	if in.ResourceName != "" && in.Identifier != "" && in.ResourceName != in.Identifier {
		return invalid("resource_name conflicts with identifier")
	}

	if in.ResourceName == "" && in.Identifier == "" {
		return invalid("resource_name or identifier is required")
	}

	if in.ResourceName != "" && !strings.Contains(in.ResourceName, "@") {
		return resource(in.ResourceName)
	}

	return nil
}

type ListInput struct {
	registry.AccountInput
	Max       int64  `json:"max,omitempty"`
	Page      string `json:"page,omitempty"`
	AllPages  bool   `json:"all_pages,omitempty"`
	FailEmpty bool   `json:"fail_empty,omitempty"`
}

func (in ListInput) Validate() error { _, e := size(in.Max, 1000); return e }

type SearchInput struct {
	ListInput
	Query string `json:"query"`
}

func (in SearchInput) Validate() error {
	if strings.TrimSpace(in.Query) == "" {
		return invalid("query is required")
	}

	return in.ListInput.Validate()
}

type CreateInput struct {
	registry.MutationInput
	ContactFields
	Contact *people.Person `json:"contact,omitempty"`
}

func (in CreateInput) Validate() error {
	if in.any() {
		if in.Contact != nil {
			return invalid("contact cannot be combined with flattened contact fields")
		}

		if in.Given == nil || strings.TrimSpace(*in.Given) == "" {
			return invalid("given is required when creating from flattened fields")
		}

		return in.validate()
	}
	_, e := personFields(in.Contact, false)

	return e
}

type UpdateInput struct {
	registry.MutationInput
	ContactFields
	UploadID     string         `json:"upload_id,omitempty"`
	IgnoreETag   bool           `json:"ignore_etag,omitempty"`
	ResourceName string         `json:"resource_name"`
	Contact      *people.Person `json:"contact,omitempty"`
	UpdateFields []string       `json:"update_fields,omitempty"`
}

func (in UpdateInput) Validate() error {
	if in.UploadID != "" {
		if in.Contact != nil || in.any() {
			return invalid("upload_id conflicts with inline contact fields")
		}

		return resource(in.ResourceName)
	}

	if e := resource(in.ResourceName); e != nil {
		return e
	}

	if in.any() {
		if in.Contact != nil || len(in.UpdateFields) > 0 {
			return invalid("flattened fields cannot be combined with contact or update_fields")
		}

		return in.validate()
	}

	if _, e := personFields(in.Contact, true); e != nil {
		return e
	}

	if in.Contact.ResourceName != "" && in.Contact.ResourceName != in.ResourceName {
		return invalid("contact resource does not match resource_name")
	}

	if len(in.UpdateFields) == 0 {
		return invalid("update_fields is required, including fields being cleared")
	}

	for _, f := range in.UpdateFields {
		if !mutable[f] {
			return invalid("unsupported mutable contact field")
		}
	}

	if in.IgnoreETag {
		return nil
	}

	return requireETag(in.Contact)
}

type DeleteInput struct {
	registry.MutationInput
	ResourceName string `json:"resource_name"`
}

func (in DeleteInput) Validate() error { return resource(in.ResourceName) }

type Deleted struct {
	Deleted bool `json:"deleted"`
}

func personFields(p *people.Person, update bool) ([]string, error) {
	if p == nil {
		return nil, invalid("contact is required")
	}

	b, err := json.Marshal(p)
	if err != nil {
		return nil, wrapErr(err)
	}

	var keys map[string]json.RawMessage
	if err = json.Unmarshal(b, &keys); err != nil {
		return nil, wrapErr(err)
	}
	fields := []string{}

	for k := range keys {
		if mutable[k] {
			fields = append(fields, k)
		} else if !update || (k != "resourceName" && k != "metadata" && k != "etag") {
			return nil, invalid("contact contains a non-mutable field: " + k)
		}
	}

	if len(fields) == 0 && !update {
		return nil, invalid("contact has no mutable fields")
	}

	sort.Strings(fields)

	return fields, nil
}

func requireETag(p *people.Person) error {
	if p != nil && p.Metadata != nil {
		for _, source := range p.Metadata.Sources {
			if source != nil && source.Type == "CONTACT" && source.Etag != "" {
				return nil
			}
		}
	}

	return invalid("update requires CONTACT source metadata and etag from a prior read")
}

func forceEmpty(p *people.Person, fields []string) {
	v := reflect.ValueOf(p).Elem()

	typ := v.Type()
	for _, field := range fields {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if strings.Split(f.Tag.Get("json"), ",")[0] == field && v.Field(i).Kind() == reflect.Slice && v.Field(i).Len() == 0 {
				v.Field(i).Set(reflect.MakeSlice(v.Field(i).Type(), 0, 0))

				p.ForceSendFields = append(p.ForceSendFields, f.Name)
			}
		}
	}
}

func (s *Service) Get(ctx context.Context, a core.Access, in GetInput) (*people.Person, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, people.ContactsReadonlyScope)
	if e != nil {
		return nil, e
	}

	id := in.ResourceName
	if id == "" {
		id = in.Identifier
	}

	fields := in.PersonFields
	if fields == "" {
		fields = readMask
	}

	if strings.HasPrefix(id, "people/") {
		return wrapResult(c.People.Get(id).PersonFields(fields).Context(ctx).Do())
	}

	if e = s.warm(ctx, c, false); e != nil {
		return nil, e
	}

	found, e := c.People.SearchContacts().Query(id).ReadMask(fields).PageSize(30).Context(ctx).Do()
	if e != nil {
		return nil, wrapErr(e)
	}
	var match *people.Person

	for _, r := range found.Results {
		if r == nil || r.Person == nil {
			continue
		}

		for _, email := range r.Person.EmailAddresses {
			if email != nil && strings.EqualFold(email.Value, id) {
				if match != nil && match.ResourceName != r.Person.ResourceName {
					return nil, core.E("conflict", 409, "identifier matches multiple contacts; use an exact resource name")
				}
				match = r.Person

				break
			}
		}
	}

	if match == nil {
		return nil, core.E("not_found", 404, "no exact contact email match")
	}

	return match, nil
}

func (s *Service) warm(ctx context.Context, c *people.Service, other bool) error {
	var e error
	if other {
		_, e = c.OtherContacts.Search().Query("").ReadMask(otherMask).PageSize(1).Context(ctx).Do()
	} else {
		_, e = c.People.SearchContacts().Query("").ReadMask("names").PageSize(1).Context(ctx).Do()
	}

	if e != nil {
		return wrapErr(e)
	}

	delay := 5 * time.Second
	if s.SearchWarmupDelay != nil {
		delay = *s.SearchWarmupDelay
	}

	if delay <= 0 {
		return nil
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return wrapErr(ctx.Err())
	case <-timer.C:
		return nil
	}
}

func pages(ctx context.Context, in ListInput, fetch func(string) ([]*people.Person, string, error)) (registry.Page[*people.Person], error) {
	out := registry.Page[*people.Person]{Items: []*people.Person{}}
	token := in.Page
	seen := map[string]bool{}

	for {
		if e := ctx.Err(); e != nil {
			return out, wrapErr(e)
		}

		if seen[token] {
			return out, core.E("provider_error", 502, "Google repeated a page token")
		}
		seen[token] = true

		items, next, e := fetch(token)
		if e != nil {
			return out, e
		}

		out.Items = append(out.Items, items...)
		out.NextPageToken = next

		out.Complete = next == ""
		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated contact reads")
		}

		if !in.AllPages || out.Complete {
			if in.FailEmpty && len(out.Items) == 0 {
				return out, core.E("not_found", 404, "no contacts found")
			}

			return out, nil
		}
		token = next
	}
}

func (s *Service) List(ctx context.Context, a core.Access, in ListInput) (registry.Page[*people.Person], error) {
	c, e := s.client(ctx, a.Account, people.ContactsReadonlyScope)
	if e != nil {
		return registry.Page[*people.Person]{}, e
	}

	n, e := size(in.Max, 1000)
	if e != nil {
		return registry.Page[*people.Person]{}, e
	}

	return pages(ctx, in, func(token string) ([]*people.Person, string, error) {
		p, e := c.People.Connections.List("people/me").PersonFields(readMask).PageSize(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return nil, "", wrapErr(e)
		}

		return p.Connections, p.NextPageToken, nil
	})
}

func (s *Service) Search(ctx context.Context, a core.Access, in SearchInput) (registry.Page[*people.Person], error) {
	return s.search(ctx, a, in, false)
}

func (s *Service) SearchOther(ctx context.Context, a core.Access, in SearchInput) (registry.Page[*people.Person], error) {
	return s.search(ctx, a, in, true)
}

func (s *Service) search(ctx context.Context, a core.Access, in SearchInput, other bool) (registry.Page[*people.Person], error) {
	out := registry.Page[*people.Person]{Items: []*people.Person{}, Complete: true}
	if e := in.Validate(); e != nil {
		return out, e
	}

	if in.Page != "" || in.AllPages {
		return out, invalid("Google contact search has no pagination; use list for exhaustive enumeration")
	}
	scope := people.ContactsReadonlyScope
	mask := readMask

	if other {
		scope = people.ContactsOtherReadonlyScope
		mask = otherMask
	}

	c, e := s.client(ctx, a.Account, scope)
	if e != nil {
		return out, e
	}

	requested := in.Max
	if requested == 0 {
		requested = 50
	}

	n, e := size(min(requested, int64(30)), 30)
	if e != nil {
		return out, e
	}

	if e = s.warm(ctx, c, other); e != nil {
		return out, e
	}
	var results []*people.SearchResult

	if other {
		p, e := c.OtherContacts.Search().Query(in.Query).ReadMask(mask).PageSize(n).Context(ctx).Do()
		if e != nil {
			return out, wrapErr(e)
		}
		results = p.Results
	} else {
		p, e := c.People.SearchContacts().Query(in.Query).ReadMask(mask).PageSize(n).Context(ctx).Do()
		if e != nil {
			return out, wrapErr(e)
		}
		results = p.Results
	}

	for _, r := range results {
		if r != nil && r.Person != nil {
			out.Items = append(out.Items, r.Person)
		}
	}
	// Search exposes a provider-limited relevance window, not a full collection.
	out.Complete = int64(len(results)) < n
	if in.FailEmpty && len(out.Items) == 0 {
		return out, core.E("not_found", 404, "no contacts found")
	}

	return out, nil
}

func (s *Service) ListOther(ctx context.Context, a core.Access, in ListInput) (registry.Page[*people.Person], error) {
	c, e := s.client(ctx, a.Account, people.ContactsOtherReadonlyScope)
	if e != nil {
		return registry.Page[*people.Person]{}, e
	}

	n, e := size(in.Max, 1000)
	if e != nil {
		return registry.Page[*people.Person]{}, e
	}

	return pages(ctx, in, func(token string) ([]*people.Person, string, error) {
		p, e := c.OtherContacts.List().ReadMask(otherMask).PageSize(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return nil, "", wrapErr(e)
		}

		return p.OtherContacts, p.NextPageToken, nil
	})
}

func (s *Service) ListDirectory(ctx context.Context, a core.Access, in ListInput) (registry.Page[*people.Person], error) {
	return s.directory(ctx, a, SearchInput{ListInput: in}, false)
}

func (s *Service) SearchDirectory(ctx context.Context, a core.Access, in SearchInput) (registry.Page[*people.Person], error) {
	return s.directory(ctx, a, in, true)
}

func (s *Service) directory(ctx context.Context, a core.Access, in SearchInput, search bool) (registry.Page[*people.Person], error) {
	c, e := s.client(ctx, a.Account, people.DirectoryReadonlyScope)
	if e != nil {
		return registry.Page[*people.Person]{}, e
	}

	if in.Max == 0 {
		in.Max = 50
	}

	n, e := size(in.Max, 1000)
	if e != nil {
		return registry.Page[*people.Person]{}, e
	}

	return pages(ctx, in.ListInput, func(token string) ([]*people.Person, string, error) {
		if search {
			p, e := c.People.SearchDirectoryPeople().Query(in.Query).Sources("DIRECTORY_SOURCE_TYPE_DOMAIN_PROFILE").ReadMask("names,emailAddresses,metadata").PageSize(n).PageToken(token).Context(ctx).Do()
			if e != nil {
				return nil, "", wrapErr(e)
			}

			return p.People, p.NextPageToken, nil
		}

		p, e := c.People.ListDirectoryPeople().Sources("DIRECTORY_SOURCE_TYPE_DOMAIN_PROFILE").ReadMask("names,emailAddresses,metadata").PageSize(n).PageToken(token).Context(ctx).Do()
		if e != nil {
			return nil, "", wrapErr(e)
		}

		return p.People, p.NextPageToken, nil
	})
}

func (s *Service) Create(ctx context.Context, a core.Access, in CreateInput) (*people.Person, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.Contact == nil {
		in.Contact = &people.Person{}
		in.apply(in.Contact)
	}

	c, e := s.client(ctx, a.Account, people.ContactsScope)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	return wrapResult(c.People.CreateContact(in.Contact).PersonFields(readMask).Context(ctx).Do())
}

func (s *Service) update(ctx context.Context, a core.Access, in UpdateInput) (*people.Person, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, people.ContactsScope)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.any() || in.IgnoreETag {
		fresh, e := c.People.Get(in.ResourceName).PersonFields(readMask).Sources("READ_SOURCE_TYPE_CONTACT").Context(ctx).Do()
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		if in.any() {
			in.Contact = fresh
			in.UpdateFields = in.apply(in.Contact)
		} else {
			in.Contact.Metadata = fresh.Metadata
			in.Contact.Etag = fresh.Etag
		}
	}

	if e := requireETag(in.Contact); e != nil {
		return nil, core.BeforeEffect(e)
	}

	forceEmpty(in.Contact, in.UpdateFields)

	return wrapResult(c.People.UpdateContact(in.ResourceName, in.Contact).UpdatePersonFields(strings.Join(in.UpdateFields, ",")).PersonFields(readMask).Context(ctx).Do())
}

func (s *Service) Delete(ctx context.Context, a core.Access, in DeleteInput) (Deleted, error) {
	if e := in.Validate(); e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, people.ContactsScope)
	if e != nil {
		return Deleted{}, core.BeforeEffect(e)
	}
	_, e = c.People.DeleteContact(in.ResourceName).Context(ctx).Do()

	return Deleted{e == nil}, wrapErr(e)
}

func (s *Service) Register(r *registry.Registry) error {
	d := func(id, effect, description string) registry.Descriptor {
		scope := people.ContactsReadonlyScope
		if effect != "read" {
			scope = people.ContactsScope
		}

		if strings.HasPrefix(id, "contacts.other.") {
			scope = people.ContactsOtherReadonlyScope
		}

		if strings.HasPrefix(id, "contacts.directory.") {
			scope = people.DirectoryReadonlyScope
		}

		return registry.Descriptor{ID: id, Name: strings.ReplaceAll(id, ".", "_"), Product: "contacts", Effect: effect, Description: description, Sources: []string{id}, MutatesProvider: effect != "read", AcceptsUpload: id == "contacts.update" || id == "contacts.batch.create" || id == "contacts.batch.update", Preflight: func(ctx context.Context, a core.Access) error {
			_, e := s.Accounts.Client(a.Account, scope)
			return wrapErr(e)
		}}
	}

	registrations := []func() error{
		func() error {
			return registry.Add(r, d("contacts.get", "read", "Get an exact contact resource or unambiguous exact email match."), s.Get)
		},
		func() error {
			return registry.Add(r, d("contacts.raw", "read", "Read lossless contact JSON, resolving email against all contact pages; optional People field mask."), s.Raw)
		},
		func() error {
			return registry.Add(r, d("contacts.list", "read", "List contacts with explicit page completion."), s.List)
		},
		func() error {
			return registry.Add(r, d("contacts.search", "read", "Search contacts by name, email or phone; Google limits each relevance window to 30 results."), s.Search)
		},
		func() error {
			return registry.Add(r, d("contacts.other.list", "read", "List Other Contacts with their separate OAuth scope."), s.ListOther)
		},
		func() error {
			return registry.Add(r, d("contacts.other.search", "read", "Search Other Contacts with their separate OAuth scope."), s.SearchOther)
		},
		func() error {
			return registry.Add(r, d("contacts.directory.list", "read", "List Workspace directory profiles."), s.ListDirectory)
		},
		func() error {
			return registry.Add(r, d("contacts.directory.search", "read", "Search Workspace directory profiles."), s.SearchDirectory)
		},
		func() error {
			return registry.Add(r, d("contacts.create", "write", "Create a contact from a typed People Person."), s.Create)
		},
		func() error {
			return registry.Add(r, d("contacts.update", "write", "Update selected fields using a previously read CONTACT source etag; empty arrays clear fields."), s.Update)
		},
		func() error {
			return registry.Add(r, d("contacts.delete", "destructive", "Delete an exact contact resource."), s.Delete)
		},
	}
	for _, register := range registrations {
		if e := register(); e != nil {
			return e
		}
	}

	if e := registry.Add(r, d("contacts.export", "read", "Export contacts as vCard through an owned HTTP file transfer; includes category names."), s.Export); e != nil {
		return wrapErr(e)
	}

	if e := s.registerBatch(r, d); e != nil {
		return e
	}

	return s.registerDedupe(r)
}
