package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
)

func sharedTool(name string) bool {
	return name == "files_prepare_upload" || name == "files_transfer_status" || name == "files_release_transfer"
}

// SDK handlers cannot bypass the HTTP authorization boundary. Lifecycle calls
// are dispatched with their full observed request by sharedFilesCall below.
func (s *Server) sharedMCPAuthorize(context.Context, any, *ft.OperationBinding) (ft.Access, error) {
	return ft.Access{}, core.E("unauthenticated", 401, "verified transfer request required")
}

func (s *Server) sharedCapability(binding *ft.OperationBinding, product string, readonly bool) (*nebartva.Capability, error) {
	account, p, e, err := s.Transfers.SharedRequirement(binding)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	if binding == nil {
		return nil, nil //nolint:nilnil // a nil binding needs no capability; callers treat nil as "no grant"
	}

	if product != "" && product != p {
		return nil, core.E("permission_denied", 403, "transfer belongs to another product")
	}

	if readonly && e != "read" {
		return nil, core.E("permission_denied", 403, "read-only endpoint")
	}
	grant := nebartva.ProductCapability(s.Profile, account, p, e)

	return &grant, nil
}

func (s *Server) sharedHTTP(w http.ResponseWriter, r *http.Request) {
	handler := ft.HTTPHandler{Store: s.Transfers.Shared(), Access: "read_write", Authorize: func(ctx context.Context, attestation string, binding ft.RequestBinding, requirement *ft.OperationBinding) (ft.Access, error) {
		grant, capErr := s.sharedCapability(requirement, "", false)
		if capErr != nil {
			grant = nil
		}
		observed := nebartva.Observed{Method: binding.Method, PathQuery: binding.PathQuery, Headers: binding.Headers, BodySHA256: binding.BodySHA256, IdempotencyKey: binding.IdempotencyKey}

		decision, err := s.Authority.Check(ctx, r, observed, grant)
		if err != nil {
			return ft.Access{}, asTransferError(err)
		}

		if capErr != nil {
			return ft.Access{}, asTransferError(capErr)
		}

		return ft.Access{AgentID: decision.Principal.AgentID, Session: decision.Principal.SessionFingerprint, GrantDeadline: decision.ExpiresAt}, nil
	}}
	handler.ServeHTTP(w, r)
}

func asTransferError(err error) error {
	var known *core.Error
	if errors.As(err, &known) {
		return &ft.StoreError{TransferError: ft.TransferError{Code: known.Code, Message: known.Message, Retryable: known.Retryable}}
	}

	return err
}

func (s *Server) sharedFilesCall(w http.ResponseWriter, r *http.Request, id json.RawMessage, name string, args json.RawMessage, observed nebartva.Observed) {
	product := ""
	if strings.HasPrefix(r.URL.Path, "/mcp/products/") {
		product = strings.Split(strings.TrimPrefix(r.URL.Path, "/mcp/products/"), "/")[0]
	}
	readonly := strings.HasSuffix(r.URL.Path, "/read")
	var attempted *nebartva.Capability
	// refused keeps a verifier refusal that the MCP endpoint must answer as an
	// HTTP status rather than as a failed tool result. The package's refusal of
	// a Nebartva service identity is one: a service identity is not allowed to
	// call MCP at all, and an isError result would hide that behind a 200.
	var refused *core.Error
	registration := s.Transfers.SharedRegistration(func(ctx context.Context, _ any, binding *ft.OperationBinding) (ft.Access, error) {
		grant, capErr := s.sharedCapability(binding, product, readonly)
		if capErr != nil {
			grant = nil
		}
		attempted = grant

		decision, err := s.Authority.Check(ctx, r, observed, grant)
		if err != nil {
			if public := core.PublicError(err); public.Code == "service_identity_http_only" {
				refused = public
			}

			return ft.Access{}, asTransferError(err)
		}

		if capErr != nil {
			return ft.Access{}, asTransferError(capErr)
		}

		return ft.Access{AgentID: decision.Principal.AgentID, Session: decision.Principal.SessionFingerprint, GrantDeadline: decision.ExpiresAt}, nil
	}, product, readonly)

	value, err := registration.Call(r.Context(), r, name, args)
	if err != nil {
		if refused != nil {
			writeError(w, refused)
			return
		}

		var failure *ft.StoreError
		if errors.As(err, &failure) && failure.Code == "permission_denied" && attempted != nil {
			writeJSON(w, 403, map[string]any{"error": failure.TransferError, "grant_request": map[string]any{"service": "googs", "type": attempted.Type, "payload": attempted.Payload, "scope": "session", "standing": false, "ttl_seconds": 86400}})
			return
		}
		result := providerResult(ft.ErrorResponse(err))
		result.IsError = true
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})

		return
	}

	writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": id, "result": providerResult(value)})
}

// Replace every legacy Metadata schema wherever native payloads contain it,
// including nested arrays and generic result_transfer envelopes.
func sharedOutputSchema(raw json.RawMessage) (json.RawMessage, error) {
	descriptorRaw, err := ft.DescriptorSchema()
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	var descriptor map[string]any
	if err = json.Unmarshal(descriptorRaw, &descriptor); err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	var root any
	if err = json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	var walk func(any)
	walk = func(node any) {
		switch value := node.(type) {
		case map[string]any:
			props, _ := value["properties"].(map[string]any)
			if props["transfer_id"] != nil && props["filename"] != nil && props["mime_type"] != nil && props["direction"] != nil && props["expires_at"] != nil {
				replacement := descriptor

				for key := range value {
					delete(value, key)
				}

				for key, field := range replacement {
					value[key] = field
				}

				return
			}

			for _, child := range value {
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(root)

	encoded, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	return encoded, nil
}
