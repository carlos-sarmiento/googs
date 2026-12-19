package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"

	"github.com/carlos-sarmiento/googs/internal/apitokens"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

type actionInfo struct {
	Name         string          `json:"name"`
	Product      string          `json:"product"`
	Effect       string          `json:"effect"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"input_schema"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
}

func (s *Server) catalog() ([]actionInfo, error) {
	return s.catalogFor(s.Accounts)
}

func (s *Server) catalogFor(accounts map[string]core.Account) ([]actionInfo, error) {
	out := []actionInfo{}

	for _, d := range s.Registry.List() {
		input, output, err := toolSchemas(d, accounts, s.Registry.List(), "")
		if err != nil {
			return nil, err
		}

		if s.Transfers.Shared() != nil {
			output, err = sharedOutputSchema(output)
			if err != nil {
				return nil, err
			}
		}
		output = bytes.ReplaceAll(output, []byte("/mcp/transfers/"), []byte("/api/transfers/"))

		effect, description := d.Effect, d.Description
		if d.Resolve != nil {
			effect = "dynamic"
			description = "Permission covers every supported mode, including changes to provider data. " + description
		}
		out = append(out, actionInfo{d.Name, d.Product, effect, description, input, output})
	}

	if s.Transfers.Shared() != nil {
		for _, t := range s.Transfers.SharedRegistration(s.sharedMCPAuthorize, "", false).Tools() {
			effect := "read"
			if t.Name == "files_prepare_upload" {
				effect = "write"
			}
			out = append(out, actionInfo{t.Name, "files", effect, "Owned file staging for the token API.", t.InputSchema, nil})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}

func (s *Server) validPermissions(p apitokens.Permissions) error {
	if len(p.Accounts) > 100 || len(p.Actions) > 2000 || len(p.Rules) > 200000 {
		return core.E("invalid_argument", 400, "too many permissions")
	}

	p = p.Canonical()
	for _, account := range p.Accounts {
		if _, ok := s.Accounts[account]; !ok {
			return core.E("invalid_argument", 400, "unknown account alias")
		}
	}

	catalog, err := s.catalog()
	if err != nil {
		return err
	}

	known := map[string]bool{}
	for _, d := range catalog {
		known[d.Name] = true
	}

	for _, name := range p.Actions {
		if !known[name] {
			return core.E("invalid_argument", 400, "unknown action")
		}
	}

	return nil
}

func bearer(r *http.Request) (string, error) {
	deny := core.E("unauthenticated", 401, "a single API bearer token is required")
	if len(r.Header.Values("Nebartva-Request")) > 0 || len(r.Header.Values("Agent-Session")) > 0 || len(r.Header.Values("Proxy-Authorization")) > 0 {
		return "", deny
	}

	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", deny
	}

	v := strings.Split(values[0], " ")
	if len(v) != 2 || !strings.EqualFold(v[0], "Bearer") || v[1] == "" {
		return "", deny
	}

	return v[1], nil
}

func (s *Server) api(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if r.URL.Path == "/api/admin" || strings.HasPrefix(r.URL.Path, "/api/admin/") {
		s.admin(w, r)
		return
	}

	if s.Tokens == nil {
		writeError(w, core.E("unavailable", 503, "API unavailable"))
		return
	}

	secret, err := bearer(r)
	if err != nil {
		writeError(w, err)
		return
	}

	token, err := s.Tokens.Authenticate(r.Context(), secret)
	if err != nil {
		writeError(w, err)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/api/transfers/") {
		s.apiTransfer(w, r, token)
		return
	}

	if r.URL.Path == "/api" || r.URL.Path == "/api/tools" {
		if r.Method != "GET" {
			methodNotAllowed(w, "GET")
			return
		}
		accounts := map[string]core.Account{}

		for _, alias := range token.Accounts {
			if a, ok := s.Accounts[alias]; ok {
				accounts[alias] = a
			}
		}

		all, catalogErr := s.catalogFor(accounts)
		if catalogErr != nil {
			writeError(w, catalogErr)
			return
		}
		out := []actionInfo{}
		scopedCatalogs := map[string][]actionInfo{}

		for _, d := range all {
			if slices.Contains(token.Actions, d.Name) {
				permittedAccounts := map[string]core.Account{}
				aliases := []string{}

				for _, alias := range token.Accounts {
					if token.Allows(alias, d.Name) {
						if account, ok := accounts[alias]; ok {
							permittedAccounts[alias] = account
							aliases = append(aliases, alias)
						}
					}
				}
				key := strings.Join(aliases, "\x00")

				scoped, exists := scopedCatalogs[key]
				if !exists {
					var scopeErr error

					scoped, scopeErr = s.catalogFor(permittedAccounts)
					if scopeErr != nil {
						writeError(w, scopeErr)
						return
					}
					scopedCatalogs[key] = scoped
				}

				for _, candidate := range scoped {
					if candidate.Name == d.Name {
						out = append(out, candidate)
						break
					}
				}
			}
		}

		writeJSON(w, 200, map[string]any{"tools": out, "accounts": token.Accounts, "permissions": token.Pairs()})

		return
	}

	if !strings.HasPrefix(r.URL.Path, "/api/tools/") {
		http.NotFound(w, r)
		return
	}

	if r.Method != "POST" {
		methodNotAllowed(w, "POST")
		return
	}

	name := strings.TrimPrefix(r.URL.Path, "/api/tools/")
	if !slices.Contains(token.Actions, name) {
		writeError(w, core.E("permission_denied", 403, "token does not allow this action"))
		return
	}

	body, err := readAPIJSON(w, r, s.MaxRequest)
	if err != nil {
		writeError(w, err)
		return
	}

	if s.Transfers.Shared() != nil && sharedTool(name) {
		s.apiFilesCall(w, r, token, name, body)
		return
	}

	d, ok := s.Registry.Get(name)
	if !ok {
		http.NotFound(w, r)
		return
	}

	if err = d.Validate(body); err != nil {
		writeError(w, err)
		return
	}
	var args struct {
		Account string `json:"account"`
	}
	_ = json.Unmarshal(body, &args)

	account, ok := s.Accounts[args.Account]
	if !ok {
		writeError(w, core.E("invalid_argument", 400, "unknown account alias"))
		return
	}

	if !token.Allows(args.Account, name) {
		writeError(w, core.E("permission_denied", 403, "token does not allow this account and action"))
		return
	}

	product, effect := d.Product, d.Effect
	if d.Resolve != nil {
		product, effect, err = d.Resolve(body)
		if err != nil {
			writeError(w, err)
			return
		}
	}
	a := core.Access{Principal: token.Principal(), Account: account, Profile: s.Profile, Capability: "googs." + product + "." + effect}
	result := s.execute(core.WithAccess(r.Context(), a), a, d, body)

	status := 200
	if result.IsError {
		status = 502
		if public, ok := result.StructuredContent.(*core.Error); ok {
			status = public.Status
		}

		if status == 0 {
			status = 502
		}
	}

	slog.Info("native API action", "kind", "service", "service", token.Name, "token_id", token.ID, "action", name, "account", args.Account, "status", status)

	if result.IsError {
		writeAPIJSON(w, status, map[string]any{"error": result.StructuredContent})
		return
	}

	writeAPIJSON(w, 200, result.StructuredContent)
}

func readAPIJSON(w http.ResponseWriter, r *http.Request, limit int64) (json.RawMessage, error) {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		return nil, core.E("invalid_argument", 415, "Content-Type must be application/json")
	}

	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return nil, core.E("too_large", 413, "request body exceeds limit")
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()

	if strictjson.Decode(b, new(any)) != nil || decoder.Decode(&value) != nil {
		return nil, core.E("invalid_argument", 400, "invalid JSON body")
	}

	if _, ok := value.(map[string]any); !ok {
		return nil, core.E("invalid_argument", 400, "JSON object required")
	}

	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	return encoded, nil
}

func methodNotAllowed(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	writeError(w, core.E("method_not_allowed", 405, "method not allowed"))
}

// REST descriptors use the native token transport. The underlying staging engine
// remains shared; its original MCP descriptors and agent protocol are unchanged.
func writeAPIJSON(w http.ResponseWriter, status int, value any) {
	b, err := json.Marshal(value)
	if err != nil {
		writeError(w, err)
		return
	}
	var raw any
	decoder := json.NewDecoder(bytes.NewReader(b))
	decoder.UseNumber()

	if err = decoder.Decode(&raw); err != nil {
		writeError(w, err)
		return
	}
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if id, ok := x["transfer_id"].(string); ok && id != "" && x["service_id"] == "googs" && (x["direction"] == "upload" || x["direction"] == "download") && x["status"] != nil {
				if u, ok := x["url"].(string); ok {
					x["url"] = strings.Replace(u, "/mcp/transfers/", "/api/transfers/", 1)
				}
			}

			for _, v := range x {
				walk(v)
			}
		case []any:
			for _, v := range x {
				walk(v)
			}
		}
	}
	walk(raw)
	writeJSON(w, status, raw)
}

func (s *Server) tokenBinding(t apitokens.Token, b *ft.OperationBinding) (ft.Access, error) {
	access := ft.Access{AgentID: t.Principal().OwnerID(), Session: t.Principal().OwnerScope()}
	if b == nil {
		return access, nil
	}

	account, _, _, err := s.Transfers.SharedRequirement(b)
	if err != nil {
		return ft.Access{}, fmt.Errorf("%w", err)
	}
	id := strings.TrimPrefix(strings.TrimPrefix(b.Operation, "googs.upload."), "googs.download.")

	d, ok := s.Registry.Operation(id)
	if !ok || !t.Allows(account.Alias, d.Name) {
		return ft.Access{}, core.E("permission_denied", 403, "token does not allow the transfer's account and action")
	}

	return access, nil
}

func (s *Server) apiFilesCall(w http.ResponseWriter, r *http.Request, t apitokens.Token, name string, args json.RawMessage) {
	registration := s.Transfers.SharedRegistration(func(ctx context.Context, _ any, b *ft.OperationBinding) (ft.Access, error) {
		a, e := s.tokenBinding(t, b)
		if e == nil && b != nil {
			account, _, _, bindingErr := s.Transfers.SharedRequirement(b)
			if bindingErr != nil {
				e = bindingErr
			} else if !t.Allows(account.Alias, name) {
				e = core.E("permission_denied", 403, "token does not allow this file action on this account")
			}
		}

		return a, asTransferError(e)
	}, "", false)

	result, err := registration.Call(r.Context(), r, name, args)
	if err != nil {
		writeError(w, err)
		return
	}

	writeAPIJSON(w, 200, result)
}

func (s *Server) apiTransfer(w http.ResponseWriter, r *http.Request, t apitokens.Token) {
	store := s.Transfers.Shared()
	if store == nil {
		http.NotFound(w, r)
		return
	}

	route, err := ft.ParseRoute(r.Method, strings.Replace(r.URL.RequestURI(), "/api/transfers/", "/mcp/transfers/", 1))
	if err != nil {
		writeError(w, err)
		return
	}
	access := ft.Access{AgentID: t.Principal().OwnerID(), Session: t.Principal().OwnerScope()}

	binding, err := store.RequestBinding(access, route.TransferID)
	if err != nil {
		writeError(w, err)
		return
	}

	access, err = s.tokenBinding(t, &binding)
	if err != nil {
		writeError(w, err)
		return
	}
	// The caller is authorized before any upload bytes are read.
	if r.Method == "GET" {
		if len(r.Header.Values("Range")) > 0 {
			writeError(w, core.E("invalid_argument", 400, "use offset and length query parameters"))
			return
		}

		d, openErr := store.OpenDownload(access, route.TransferID)
		if openErr != nil {
			writeError(w, openErr)
			return
		}
		defer d.Close()
		size := *d.Descriptor.SizeBytes

		offset, length := int64(0), size
		if route.Interval {
			if route.ValidateInterval(size) != nil {
				writeError(w, core.E("invalid_argument", 400, "invalid download interval"))
				return
			}
			offset, length = route.Offset, route.Length
		}

		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		_, _ = io.CopyN(w, io.NewSectionReader(d.File, offset, length), length)

		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	var result ft.Descriptor

	if route.Kind == "complete" {
		body, readErr := io.ReadAll(io.LimitReader(r.Body, 1))
		if readErr != nil || len(body) != 0 {
			writeError(w, core.E("invalid_argument", 400, "completion requires an empty body"))
			return
		}
		result, err = store.Complete(ctx, access, route.TransferID)
	} else {
		digest := r.Header.Values("X-Content-SHA256")
		if len(digest) != 1 || ft.ValidateDigest(digest[0]) != nil {
			writeError(w, core.E("invalid_argument", 400, "X-Content-SHA256 requires canonical base64url SHA-256"))
			return
		}

		var index *int64
		if route.Kind == "chunk" {
			index = &route.ChunkIndex
		}
		result, err = store.Receive(ctx, access, route.TransferID, index, digest[0], r.Body)
	}

	if err != nil {
		writeError(w, err)
		return
	}

	writeAPIJSON(w, 200, result)
}
