package contacts

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

const (
	contactsReadMask       = readMask
	peopleMeResource       = "people/me"
	contactsBatchReadLimit = 200
)

func usage(s string) error                       { return invalid(s) }
func usagef(s string, args ...any) error         { return invalid(fmt.Sprintf(s, args...)) }
func wrapPeopleAPIError(err error) error         { return err }
func contactsBatchMutationError(err error) error { return err }

type pageTokenGuard struct{ seen map[string]bool }

func (g *pageTokenGuard) check(token string) error {
	if g.seen == nil {
		g.seen = map[string]bool{}
	}

	if g.seen[token] {
		return core.E("provider_error", 502, "Google repeated a page token")
	}

	g.seen[token] = true
	if len(g.seen) > 200 {
		return core.E("result_too_large", 413, "contact scan exceeds 100000 contacts")
	}

	return nil
}

func contactsBatchContactSource(p *people.Person) *people.Source {
	if p != nil && p.Metadata != nil {
		for _, s := range p.Metadata.Sources {
			if s != nil && s.Type == "CONTACT" && s.Etag != "" {
				return s
			}
		}
	}

	return nil
}

func validateContactsBatchGet(names []string, p *people.GetPeopleResponse) (map[string]*people.Person, error) {
	out := map[string]*people.Person{}

	expected := map[string]bool{}
	for _, name := range names {
		expected[name] = true
	}

	if p == nil {
		return nil, core.E("provider_error", 502, "missing batch response")
	}

	for _, r := range p.Responses {
		if r == nil || r.Person == nil || r.Status != nil && r.Status.Code != 0 || r.HttpStatusCode >= 400 {
			return nil, core.E("provider_error", 502, "contact batch read failed")
		}

		name := r.RequestedResourceName
		if name == "" {
			name = r.Person.ResourceName
		}

		if !expected[name] || r.Person.ResourceName != name {
			return nil, core.E("provider_error", 502, "contact batch response identity does not match the requested resource")
		}

		if _, ok := out[name]; ok {
			return nil, core.E("provider_error", 502, "duplicate batch response")
		}
		out[name] = r.Person
	}

	for _, name := range names {
		if out[name] == nil {
			return nil, core.E("provider_error", 502, "incomplete batch response")
		}
	}

	return out, nil
}

type DedupeInput struct {
	registry.AccountInput
	RequestID string   `json:"request_id,omitempty"`
	Match     string   `json:"match,omitempty"`
	Max       int64    `json:"max,omitempty"`
	Resources []string `json:"resources,omitempty"`
	Apply     bool     `json:"apply,omitempty"`
	FailEmpty bool     `json:"fail_empty,omitempty"`
}

func (in DedupeInput) Validate() error {
	if in.Max < 0 || in.Max > 100000 {
		return invalid("max must be 0 through 100000")
	}

	if len(in.Resources) > 0 {
		if in.Max != 0 {
			return invalid("resources cannot be combined with max")
		}

		if e := namesValid(in.Resources); e != nil {
			return e
		}
	}

	match := in.Match
	if match == "" {
		match = "email,phone"
	}

	_, e := parseContactsDedupeMatch(match)
	if e != nil {
		return e
	}

	if in.Apply {
		id, e := uuid.Parse(in.RequestID)
		if e != nil || id.String() != in.RequestID {
			return invalid("apply requires canonical UUID request_id")
		}
	}

	return nil
}

type DedupeResult struct {
	Scanned              int              `json:"scanned"`
	Groups               []map[string]any `json:"groups"`
	Applied              bool             `json:"applied"`
	Complete             bool             `json:"complete"`
	GroupsMerged         int              `json:"groups_merged"`
	ContactsDeleted      int              `json:"contacts_deleted"`
	UnconfirmedDeletions []string         `json:"unconfirmed_deletions,omitempty"`
	Error                *core.Error      `json:"error,omitempty"`
}

func (s *Service) Dedupe(ctx context.Context, a core.Access, in DedupeInput) (DedupeResult, error) {
	out := DedupeResult{Groups: []map[string]any{}}
	if e := in.Validate(); e != nil {
		return out, core.BeforeEffect(e)
	}

	scope := people.ContactsReadonlyScope
	if in.Apply {
		scope = people.ContactsScope
	}

	c, e := s.client(ctx, a.Account, scope)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	matchRaw := in.Match
	if matchRaw == "" {
		matchRaw = "email,phone"
	}
	match, _ := parseContactsDedupeMatch(matchRaw)

	var contacts []*people.Person
	if len(in.Resources) > 0 {
		contacts, e = contactsDedupeGetResources(ctx, c, in.Resources)
	} else {
		contacts, e = contactsDedupeList(ctx, c, in.Max)
	}

	if e != nil {
		return out, core.BeforeEffect(e)
	}
	groups := buildContactsDedupeGroups(contacts, match)
	out.Scanned = len(contacts)
	out.Groups = contactsDedupeGroupsJSON(groups)

	out.Complete = in.Max == 0 || int64(len(contacts)) < in.Max
	if len(groups) == 0 && in.FailEmpty {
		return out, core.BeforeEffect(core.E("not_found", 404, "no duplicate contacts found"))
	}

	if !in.Apply || len(groups) == 0 {
		return out, nil
	}

	plans, e := prepareContactsDedupeApply(ctx, c, groups, match)
	if e != nil {
		return out, core.BeforeEffect(e)
	}
	result, e := applyContactsDedupePlans(ctx, c, len(contacts), plans)
	out.Applied = true
	out.GroupsMerged = result.GroupsMerged
	out.ContactsDeleted = result.ContactsDeleted

	out.UnconfirmedDeletions = result.UnconfirmedDeletions
	if e != nil {
		out.Complete = false
		out.Error = core.E("outcome_unknown", 409, "dedupe stopped; inspect merged groups and deletions before retrying")
	}

	return out, nil
}

func (s *Service) registerDedupe(r *registry.Registry) error {
	d := registry.Descriptor{ID: "contacts.dedupe", Name: "contacts_dedupe", Product: "contacts", Effect: "read", Description: "Preview duplicate groups or explicitly apply an etag-checked merge. Apply requires destructive access and request_id; unsafe photo/singleton conflicts are rejected.", Sources: []string{"contacts.dedupe"}, MutatesProvider: true}
	d.Resolve = func(raw json.RawMessage) (string, string, error) {
		var in DedupeInput
		if e := strictjson.Decode(raw, &in); e != nil {
			return "", "", invalid("invalid dedupe input")
		}

		effect := "read"
		if in.Apply {
			effect = "destructive"
		}

		return "contacts", effect, nil
	}
	d.Preflight = func(ctx context.Context, a core.Access) error {
		scope := people.ContactsReadonlyScope
		if strings.HasSuffix(a.Capability, ".destructive") {
			scope = people.ContactsScope
		}
		_, e := s.Accounts.Client(a.Account, scope)

		return wrapErr(e)
	}

	return wrapErr(registry.Add(r, d, s.Dedupe))
}

func contactsPersonFieldToGoField(s string) string {
	if s == "" {
		return ""
	}

	return strings.ToUpper(s[:1]) + s[1:]
}
