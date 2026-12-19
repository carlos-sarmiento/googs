// Package registry is the single source of MCP schemas, policy, and dispatch.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

var (
	errIncompleteDescriptor = errors.New("incomplete operation descriptor")
	errInvalidEffect        = errors.New("invalid operation effect")
	errDuplicateTool        = errors.New("duplicate tool")
	errDuplicateOperation   = errors.New("duplicate operation")
)

type Descriptor struct {
	// EmbeddedTransferRoles identifies parser-confirmed dependencies in a source
	// body. The validator accepts source-free target projections only.
	EmbeddedTransferRoles    []string                                 `json:"embedded_transfer_roles,omitempty"`
	ValidateEmbeddedTransfer func(json.RawMessage, string) error      `json:"-"`
	Preflight                func(context.Context, core.Access) error `json:"-"`
	ID                       string                                   `json:"id"`
	Name                     string                                   `json:"name"`
	Product                  string                                   `json:"product"`
	Effect                   string                                   `json:"effect"`
	Description              string                                   `json:"description"`
	InputSchema              json.RawMessage                          `json:"input_schema"`
	OutputSchema             json.RawMessage                          `json:"output_schema"`
	Sources                  []string                                 `json:"source_paths"`
	AcceptsUpload            bool                                     `json:"accepts_upload"`
	MutatesProvider          bool                                     `json:"mutates_provider"`
	// Resolve narrows transfer helpers to the underlying product/effect.
	Resolve  func(json.RawMessage) (string, string, error)                    `json:"-"`
	Validate func(json.RawMessage) error                                      `json:"-"`
	Invoke   func(context.Context, core.Access, json.RawMessage) (any, error) `json:"-"`
}
type Registry struct {
	entries map[string]Descriptor
	ids     map[string]string
}

func New() *Registry { return &Registry{entries: map[string]Descriptor{}, ids: map[string]string{}} }

func (r *Registry) Add(d Descriptor) error {
	if d.Name == "" || d.ID == "" || d.Invoke == nil || d.Validate == nil {
		return errIncompleteDescriptor
	}

	switch d.Effect {
	case "read", "write", "send", "destructive", "admin":
	default:
		return errInvalidEffect
	}

	if _, ok := r.entries[d.Name]; ok {
		return fmt.Errorf("%w %s", errDuplicateTool, d.Name)
	}

	if _, ok := r.ids[d.ID]; ok {
		return fmt.Errorf("%w %s", errDuplicateOperation, d.ID)
	}
	r.entries[d.Name] = d
	r.ids[d.ID] = d.Name

	return nil
}
func (r *Registry) Get(name string) (Descriptor, bool) { d, ok := r.entries[name]; return d, ok }
func (r *Registry) Operation(id string) (Descriptor, bool) {
	name, ok := r.ids[id]
	if !ok {
		return Descriptor{}, false
	}

	return r.Get(name)
}

func (r *Registry) List() []Descriptor {
	out := make([]Descriptor, 0, len(r.entries))
	for _, d := range r.entries {
		out = append(out, d)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out
}

func Add[I, O any](r *Registry, d Descriptor, fn func(context.Context, core.Access, I) (O, error)) error {
	input, e := contractFor[I]()
	if e != nil {
		return e
	}

	output, e := contractFor[O]()
	if e != nil {
		return e
	}

	resolved, e := input.validator()
	if e != nil {
		return e
	}

	d.InputSchema = append(json.RawMessage(nil), input.raw...)
	d.OutputSchema = append(json.RawMessage(nil), output.raw...)
	d.Validate = func(b json.RawMessage) error {
		var raw any
		if strictjson.Decode(b, &raw) != nil {
			return core.E("invalid_argument", 400, "invalid operation arguments")
		}

		if resolved.Validate(raw) != nil {
			return core.E("invalid_argument", 400, "arguments do not match the operation schema")
		}

		var input I
		if DecodeProviderJSON(b, &input) != nil {
			return core.E("invalid_argument", 400, "invalid operation arguments")
		}

		if validated, ok := any(input).(interface{ Validate() error }); ok {
			return validated.Validate()
		}

		return nil
	}
	d.Invoke = func(ctx context.Context, a core.Access, b json.RawMessage) (any, error) {
		if e := d.Validate(b); e != nil {
			return nil, e
		}

		var in I
		if DecodeProviderJSON(b, &in) != nil {
			return nil, core.E("invalid_argument", 400, "invalid operation arguments")
		}

		return fn(ctx, a, in)
	}

	return r.Add(d)
}

type AccountInput struct {
	Account string `json:"account" jsonschema:"Configured Google account alias"`
}
type MutationInput struct {
	AccountInput
	RequestID string `json:"request_id" jsonschema:"Canonical UUID; reuse only for the identical mutation"`
}
type Page[T any] struct {
	Items         []T    `json:"items"`
	NextPageToken string `json:"next_page_token,omitempty"`
	Complete      bool   `json:"complete"`
}
