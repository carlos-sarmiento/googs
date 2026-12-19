package mcpserver

import (
	_ "embed"
	"net/http"
)

// OpenAPIPath serves the OpenAPI document publicly, without credentials, at
// this exact path only.
const OpenAPIPath = "/.well-known/openapi.json"

//go:embed openapi.json
var openAPIDocument []byte

func serveOpenAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if r.Method == http.MethodGet {
		_, _ = w.Write(openAPIDocument)
	}
}
