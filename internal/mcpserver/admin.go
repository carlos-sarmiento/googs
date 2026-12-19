package mcpserver

import (
	"net/http"
	"sort"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/apitokens"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

func (s *Server) ui(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")

	if s.Browser == nil || s.UI == nil {
		http.NotFound(w, r)
		return
	}

	if _, err := s.Browser.Verify(r); err != nil {
		writeError(w, err)
		return
	}

	if r.Method != "GET" && r.Method != "HEAD" {
		methodNotAllowed(w, "GET, HEAD")
		return
	}

	s.UI.ServeHTTP(w, r)
}

func (s *Server) admin(w http.ResponseWriter, r *http.Request) {
	if s.Browser == nil || s.Tokens == nil {
		writeError(w, core.E("authentication_required", 401, "admin console unavailable"))
		return
	}

	human, err := s.Browser.Verify(r)
	if err != nil {
		writeError(w, err)
		return
	}

	if r.Method != "GET" && r.Method != "HEAD" {
		if err = s.Browser.CheckCSRF(r, human); err != nil {
			writeError(w, err)
			return
		}
	}

	switch r.URL.Path {
	case "/api/admin/session":
		if r.Method != "GET" {
			methodNotAllowed(w, "GET")
			return
		}

		writeJSON(w, 200, map[string]any{"human": human, "csrf_token": s.Browser.CSRF(human)})

		return
	case "/api/admin/catalog":
		if r.Method != "GET" {
			methodNotAllowed(w, "GET")
			return
		}

		catalog, catalogErr := s.catalog()
		if catalogErr != nil {
			writeError(w, catalogErr)
			return
		}

		accounts := []string{}
		for alias := range s.Accounts {
			accounts = append(accounts, alias)
		}

		sort.Strings(accounts)
		writeJSON(w, 200, map[string]any{"actions": catalog, "accounts": accounts})

		return
	case "/api/admin/tokens":
		if r.Method == "GET" {
			tokens, listErr := s.Tokens.List(r.Context())
			if listErr != nil {
				writeError(w, listErr)
				return
			}

			writeJSON(w, 200, map[string]any{"tokens": tokens})

			return
		}

		if r.Method != "POST" {
			methodNotAllowed(w, "GET, POST")
			return
		}
		var input struct {
			Name string `json:"name"`
			apitokens.Permissions
		}

		b, readErr := readAPIJSON(w, r, 2<<20)
		if readErr != nil {
			writeError(w, readErr)
			return
		}

		if strictjson.Decode(b, &input) != nil {
			writeError(w, core.E("invalid_argument", 400, "invalid token configuration"))
			return
		}

		if err = s.validPermissions(input.Permissions); err != nil {
			writeError(w, err)
			return
		}

		token, secret, createErr := s.Tokens.Create(r.Context(), input.Name, input.Permissions, "human:"+human.Subject)
		if createErr != nil {
			writeError(w, createErr)
			return
		}

		writeJSON(w, 201, map[string]any{"token": token, "secret": secret})

		return
	}

	if !strings.HasPrefix(r.URL.Path, "/api/admin/tokens/") {
		http.NotFound(w, r)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/admin/tokens/")
	if strings.Contains(id, "/") || id == "" {
		http.NotFound(w, r)
		return
	}

	if r.Method != "PATCH" && r.Method != "DELETE" {
		methodNotAllowed(w, "PATCH, DELETE")
		return
	}

	b, err := readAPIJSON(w, r, 2<<20)
	if err != nil {
		writeError(w, err)
		return
	}

	var input struct {
		Name     string `json:"name,omitempty"`
		Revision int64  `json:"revision"`
		apitokens.Permissions
	}
	if strictjson.Decode(b, &input) != nil {
		writeError(w, core.E("invalid_argument", 400, "invalid token configuration"))
		return
	}

	if r.Method == "PATCH" {
		if err = s.validPermissions(input.Permissions); err != nil {
			writeError(w, err)
			return
		}
	}

	token, err := s.Tokens.Change(r.Context(), id, input.Revision, input.Name, input.Permissions, r.Method == "DELETE", "human:"+human.Subject)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, 200, map[string]any{"token": token})
}
