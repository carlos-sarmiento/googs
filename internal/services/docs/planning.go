package docs

import (
	"context"
	"encoding/json"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type PlanMutationInput struct {
	registry.AccountInput
	RequestID string `json:"request_id,omitempty"`
}

func (in PlanMutationInput) mutation() registry.MutationInput {
	return registry.MutationInput{AccountInput: in.AccountInput, RequestID: in.RequestID}
}

type PlannedDocBatch struct {
	DocumentID         string                           `json:"document_id"`
	Applied            bool                             `json:"applied"`
	Requests           []*api.Request                   `json:"requests,omitempty"`
	RequiredRevisionID string                           `json:"required_revision_id,omitempty"`
	Response           *api.BatchUpdateDocumentResponse `json:"response,omitempty"`
}

func (s *Service) plannedDescriptor(id, name, effect, description string) registry.Descriptor {
	d := s.descriptor(id, name, effect, description+" plan_only returns native requests without writing Google; retain the plan and submit combined requests through docs_batch_update with its revision guard.")
	d.Resolve = func(raw json.RawMessage) (string, string, error) {
		var in struct {
			PlanOnly bool `json:"plan_only"`
		}
		if e := json.Unmarshal(raw, &in); e != nil {
			return "", "", invalid("invalid planning arguments")
		}

		if in.PlanOnly {
			return "docs", "read", nil
		}

		return "docs", effect, nil
	}
	d.Preflight = func(ctx context.Context, a core.Access) error {
		scope := api.DocumentsScope
		if strings.HasSuffix(a.Capability, ".read") {
			scope = api.DocumentsReadonlyScope
		}
		_, e := s.Accounts.Client(a.Account, scope)

		return wrapErr(e)
	}

	return d
}

func (s *Service) finishRequests(ctx context.Context, a core.Access, id string, mutation registry.MutationInput, requests []*api.Request, revision string, planOnly bool) (*PlannedDocBatch, error) {
	if planOnly {
		return &PlannedDocBatch{DocumentID: id, Requests: requests, RequiredRevisionID: revision}, nil
	}

	if len(requests) == 0 {
		return &PlannedDocBatch{DocumentID: id, Applied: true, Response: &api.BatchUpdateDocumentResponse{DocumentId: id}}, nil
	}

	out, e := s.Batch(ctx, a, BatchInput{MutationInput: mutation, DocumentID: id, Requests: requests, RequiredRevisionID: revision})
	if e != nil {
		return nil, e
	}

	return &PlannedDocBatch{DocumentID: id, Applied: true, Response: out}, nil
}
