package slides

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type PlanMutationInput struct {
	registry.AccountInput
	RequestID string `json:"request_id,omitempty"`
	PlanOnly  bool   `json:"plan_only,omitempty"`
}

func (in PlanMutationInput) validatePlan() error {
	if !in.PlanOnly {
		v, e := uuid.Parse(in.RequestID)
		if e != nil || v.String() != in.RequestID {
			return invalid("apply requires canonical request_id UUID")
		}
	}

	return nil
}

func (in PlanMutationInput) mutation() registry.MutationInput {
	return registry.MutationInput{AccountInput: in.AccountInput, RequestID: in.RequestID}
}

func (s *Service) planDescriptor(id, effect, description string) registry.Descriptor {
	d := s.descriptor(id, "", effect, description)
	d.Resolve = func(raw json.RawMessage) (string, string, error) {
		var in struct {
			PlanOnly bool `json:"plan_only"`
		}
		if e := json.Unmarshal(raw, &in); e != nil {
			return "", "", wrapErr(e)
		}

		if in.PlanOnly {
			return "slides", "read", nil
		}

		return "slides", effect, nil
	}
	d.Preflight = func(ctx context.Context, a core.Access) error {
		_, e := s.client(ctx, a.Account, !strings.HasSuffix(a.Capability, ".read"))
		return e
	}

	return d
}
