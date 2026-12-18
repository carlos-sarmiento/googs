package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/nebartva"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type prepareUpload struct {
	registry.AccountInput
	Operation string `json:"operation"`
	Filename  string `json:"filename"`
	MIMEType  string `json:"mime_type"`
	Size      int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}
type transferInput struct {
	registry.AccountInput
	ID string `json:"transfer_id"`
}

func RegisterTransfers(r *registry.Registry, store *transfers.Store) error {
	if store.Shared() != nil {
		return nil
	}
	resolveOperation := func(b json.RawMessage) (string, string, error) {
		var in prepareUpload
		if strictjson.Decode(b, &in) != nil {
			return "", "", core.E("invalid_argument", 400, "invalid upload arguments")
		}
		d, ok := r.Operation(in.Operation)
		if !ok || !d.AcceptsUpload {
			return "", "", core.E("invalid_argument", 400, "operation does not accept uploads; choose an operation ID from the files_prepare_upload schema")
		}
		return d.Product, "write", nil
	}
	if e := registry.Add(r, registry.Descriptor{ID: "files.prepare_upload", Name: "files_prepare_upload", Product: "files", Effect: "write", Description: "Reserve an owned upload for an operation ID from the operation enum. The schema lists the matching consumer tool for each ID; transfers cannot be consumed by a different operation. Send bytes to the returned HTTP URL using Nebartva; never send file bytes through MCP.", Resolve: resolveOperation}, func(ctx context.Context, a core.Access, in prepareUpload) (transfers.Metadata, error) {
		d, ok := r.Operation(in.Operation)
		if !ok || !d.AcceptsUpload {
			return transfers.Metadata{}, core.E("invalid_argument", 400, "operation does not accept uploads; choose an operation ID from the files_prepare_upload schema")
		}
		return store.PrepareUpload(a, in.Operation, d.Product, in.Filename, in.MIMEType, in.Size, in.SHA256)
	}); e != nil {
		return e
	}
	resolveID := func(b json.RawMessage) (string, string, error) {
		var in transferInput
		if strictjson.Decode(b, &in) != nil {
			return "", "", core.E("invalid_argument", 400, "invalid transfer arguments")
		}
		_, p, effect, e := store.Requirement(in.ID)
		return p, effect, e
	}
	if e := registry.Add(r, registry.Descriptor{ID: "files.transfer_status", Name: "files_transfer_status", Product: "files", Effect: "read", Description: "Read the status and verified hash of an owned transfer.", Resolve: resolveID}, func(ctx context.Context, a core.Access, in transferInput) (transfers.Metadata, error) {
		return store.Status(in.ID, a)
	}); e != nil {
		return e
	}
	return registry.Add(r, registry.Descriptor{ID: "files.release_transfer", Name: "files_release_transfer", Product: "files", Effect: "write", Description: "Release an owned staging file. Does not delete Google content.", Resolve: resolveID}, func(ctx context.Context, a core.Access, in transferInput) (map[string]bool, error) {
		e := store.Release(in.ID, a)
		return map[string]bool{"released": e == nil}, e
	})
}

func (s *Server) transfer(w http.ResponseWriter, r *http.Request) {
	// Reject unsigned requests before inspecting transfer existence or lifecycle,
	// and before reading a potentially large upload body. The authority still
	// verifies the exact observed digest below; header presence is not trust.
	tokens := r.Header.Values("Nebartva-Request")
	if len(tokens) != 1 || tokens[0] == "" || len(tokens[0]) > nebartva.MaxAttestationBytes || strings.TrimSpace(tokens[0]) != tokens[0] {
		writeError(w, core.E("unauthenticated", 401, "Nebartva request attestation required"))
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/mcp/transfers/")
	parts := strings.Split(tail, "/")
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	id := parts[0]
	authorize := func(digest [32]byte) (core.Access, error) {
		observed, e := nebartva.Observe(r, digest)
		if e != nil {
			return core.Access{}, e
		}
		// Routing metadata is internal. If it cannot be resolved, authenticate
		// before exposing even a not-found result. Existing transfers require
		// their account-bound product capability, including released records.
		subject, product, effect, lookupErr := s.Transfers.Requirement(id)
		var account core.Account
		for _, candidate := range s.Accounts {
			if candidate.Subject == subject {
				account = candidate
				break
			}
		}
		var cap *nebartva.Capability
		if lookupErr == nil && account.Subject != "" {
			value := nebartva.ProductCapability(s.Profile, account, product, effect)
			cap = &value
		}
		decision, e := s.Authority.Check(r.Context(), r, observed, cap)
		if e != nil {
			return core.Access{}, e
		}
		if lookupErr != nil {
			return core.Access{}, lookupErr
		}
		if cap == nil {
			return core.Access{}, core.E("not_found", 404, "transfer not found")
		}
		return core.Access{Principal: decision.Principal, Account: account, Profile: s.Profile, Capability: cap.Type, ExpiresAt: decision.ExpiresAt}, nil
	}
	if r.Header.Get("Range") != "" {
		writeError(w, core.E("invalid_argument", 400, "use signed offset and length query parameters"))
		return
	}
	if r.Method == http.MethodPut && ((len(parts) == 2 && parts[1] == "content") || (len(parts) == 3 && parts[1] == "chunks")) {
		if r.URL.RawQuery != "" {
			writeError(w, core.E("invalid_argument", 400, "upload query parameters are not supported"))
			return
		}
		var index *int64
		if len(parts) == 3 {
			n, e := strconv.ParseInt(parts[2], 10, 64)
			if e != nil {
				writeError(w, core.E("invalid_argument", 400, "invalid chunk index"))
				return
			}
			index = &n
		}
		// Receive limits both active spools and bytes before authorization. Bytes
		// cannot become claimable until authority and ownership checks complete.
		r.Body = http.MaxBytesReader(w, r.Body, transfers.ChunkBytes+1)
		result, e := s.Transfers.Receive(r.Context(), id, index, r.Body, authorize)
		if e != nil {
			writeError(w, e)
			return
		}
		writeJSON(w, 201, result)
		return
	}
	if !(r.Method == http.MethodGet && len(parts) == 2 && parts[1] == "content") && !(r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "complete") {
		w.Header().Set("Allow", "GET, PUT, POST")
		http.Error(w, "method or transfer route not allowed", 405)
		return
	}
	b, e := io.ReadAll(io.LimitReader(r.Body, 1))
	if e != nil || len(b) != 0 {
		writeError(w, core.E("invalid_argument", 400, "this transfer request must have an empty body"))
		return
	}
	a, e := authorize(sha256.Sum256(nil))
	if e != nil {
		writeError(w, e)
		return
	}
	if parts[1] == "complete" {
		if r.URL.RawQuery != "" {
			writeError(w, core.E("invalid_argument", 400, "completion query parameters are not supported"))
			return
		}
		m, e := s.Transfers.Complete(r.Context(), id, a)
		if e != nil {
			writeError(w, e)
			return
		}
		writeJSON(w, 200, m)
		return
	}
	f, m, e := s.Transfers.OpenDownload(id, a)
	if e != nil {
		w.Header().Set("Retry-After", "2")
		writeError(w, e)
		return
	}
	defer f.Close()
	offset, length := int64(0), m.Size
	query, parseErr := url.ParseQuery(r.URL.RawQuery)
	if parseErr != nil {
		writeError(w, core.E("invalid_argument", 400, "invalid download query encoding"))
		return
	}
	for k, v := range query {
		if (k != "offset" && k != "length") || len(v) != 1 {
			writeError(w, core.E("invalid_argument", 400, "invalid download query"))
			return
		}
	}
	if raw, ok := query["offset"]; ok {
		offset, e = strconv.ParseInt(raw[0], 10, 64)
		if e != nil {
			writeError(w, core.E("invalid_argument", 416, "invalid download offset"))
			return
		}
	}
	length = m.Size - offset
	if raw, ok := query["length"]; ok {
		length, e = strconv.ParseInt(raw[0], 10, 64)
		if e != nil {
			writeError(w, core.E("invalid_argument", 416, "invalid download length"))
			return
		}
	}
	if offset < 0 || offset > m.Size || length < 0 || length > m.Size-offset || length == 0 && m.Size != 0 {
		writeError(w, core.E("invalid_argument", 416, "download range is outside the file"))
		return
	}
	w.Header().Set("Content-Type", m.MIMEType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.Filename}))
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.Header().Set("ETag", `"sha256-`+m.SHA256+`"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if len(query) > 0 {
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(offset, 10)+"-"+strconv.FormatInt(offset+length-1, 10)+"/"+strconv.FormatInt(m.Size, 10))
		w.WriteHeader(206)
	}
	_, _ = io.CopyN(w, io.NewSectionReader(f, offset, length), length)
}

func (s *Server) providerTransfer(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(405)
		return
	}
	if r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, "/mcp/transfers/provider/")
	f, m, err := s.Transfers.OpenProvider(token)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", m.MIMEType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
	w.Header().Set("ETag", `"sha256-`+m.SHA256+`"`)
	http.ServeContent(w, r, m.Filename, time.Time{}, f)
}
