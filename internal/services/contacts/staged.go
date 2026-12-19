package contacts

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"google.golang.org/api/people/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func (s *Service) loadJSON(ctx context.Context, a core.Access, id, operation string, out any) error {
	if s.Transfers == nil {
		return core.BeforeEffect(core.E("provider_unavailable", 503, "file staging is unavailable"))
	}

	f, m, err := s.Transfers.OpenUpload(ctx, id, a, operation)
	if err != nil {
		return core.BeforeEffect(err)
	}
	defer f.Close()

	fail := func(err error) error {
		_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
		return core.BeforeEffect(err)
	}
	if m.Size > 32<<20 {
		return fail(invalid("contact JSON exceeds 32 MiB"))
	}

	data, err := io.ReadAll(io.LimitReader(f, (32<<20)+1))
	if err != nil {
		return fail(err)
	}

	if len(data) > 32<<20 || !utf8.Valid(data) {
		return fail(invalid("contact input must be bounded UTF-8 JSON"))
	}

	if err = registry.DecodeProviderJSON(data, out); err != nil {
		return fail(invalid("invalid contact JSON"))
	}

	return nil
}

func (s *Service) finishJSON(ctx context.Context, a core.Access, id string, complete bool, err error) error {
	if id == "" {
		return err
	}
	var before *core.BeforeEffectError

	known := errors.As(err, &before)
	if e := s.Transfers.FinishUpload(ctx, id, a, err == nil && complete, known); e != nil {
		return errors.Join(err, e)
	}

	return err
}

func (s *Service) BatchCreate(ctx context.Context, a core.Access, in BatchCreateInput) (BatchResult, error) {
	if err := in.Validate(); err != nil {
		return BatchResult{}, core.BeforeEffect(err)
	}

	id := in.UploadID
	if id != "" {
		if err := s.loadJSON(ctx, a, id, "contacts.batch.create", &in.Contacts); err != nil {
			return BatchResult{}, err
		}
		in.UploadID = ""
	}
	out, err := s.batchCreate(ctx, a, in)

	return out, s.finishJSON(ctx, a, id, out.Complete, err)
}

func (s *Service) BatchUpdate(ctx context.Context, a core.Access, in BatchUpdateInput) (BatchResult, error) {
	if err := in.Validate(); err != nil {
		return BatchResult{}, core.BeforeEffect(err)
	}

	id := in.UploadID
	if id != "" {
		if err := s.loadJSON(ctx, a, id, "contacts.batch.update", &in.Contacts); err != nil {
			return BatchResult{}, err
		}
		in.UploadID = ""
	}
	out, err := s.groupedBatchUpdate(ctx, a, in)

	return out, s.finishJSON(ctx, a, id, out.Complete, err)
}

func (s *Service) groupedBatchUpdate(ctx context.Context, a core.Access, in BatchUpdateInput) (BatchResult, error) {
	if err := in.Validate(); err != nil {
		return BatchResult{}, core.BeforeEffect(err)
	}

	if len(in.UpdateFields) > 0 {
		return s.batchUpdate(ctx, a, in)
	}
	// Group by each contact's supplied mutable fields. A union mask would erase
	// fields that another contact omitted from its patch.
	names := make([]string, 0, len(in.Contacts))
	for id := range in.Contacts {
		names = append(names, id)
	}

	sort.Strings(names)
	groups := map[string]map[string]*people.Person{}
	order := []string{}

	for _, id := range names {
		fields, _ := personFields(in.Contacts[id], true)

		key := strings.Join(fields, ",")
		if groups[key] == nil {
			groups[key] = map[string]*people.Person{}
			order = append(order, key)
		}
		groups[key][id] = in.Contacts[id]
	}

	out := BatchResult{Requested: len(in.Contacts), Batches: []BatchOutcome{}}
	for _, key := range order {
		part, err := s.batchUpdate(ctx, a, BatchUpdateInput{MutationInput: in.MutationInput, Contacts: groups[key], UpdateFields: strings.Split(key, ",")})
		if err != nil {
			if len(out.Batches) > 0 {
				return out, core.E("partial_effect", 502, "contact batch stopped after earlier confirmed operations")
			}

			return out, err
		}

		for _, b := range part.Batches {
			b.Index = len(out.Batches)
			out.Batches = append(out.Batches, b)
		}

		out.Completed += part.Completed
		if !part.Complete {
			return out, nil
		}
	}
	out.Complete = out.Completed == out.Requested

	return out, nil
}

func (s *Service) Update(ctx context.Context, a core.Access, in UpdateInput) (*people.Person, error) {
	if err := in.Validate(); err != nil {
		return nil, core.BeforeEffect(err)
	}

	id := in.UploadID
	if id != "" {
		if err := s.loadJSON(ctx, a, id, "contacts.update", &in.Contact); err != nil {
			return nil, err
		}

		in.UploadID = ""
		if len(in.UpdateFields) == 0 {
			fields, err := personFields(in.Contact, true)
			if err != nil {
				return nil, s.finishJSON(ctx, a, id, false, core.BeforeEffect(err))
			}
			in.UpdateFields = fields
		}
	}
	out, err := s.update(ctx, a, in)

	return out, s.finishJSON(ctx, a, id, err == nil, err)
}
