package transferbinding

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
)

var (
	errEmbeddedAccount      = errors.New("embedded context requires account")
	errEmbeddedUploadID     = errors.New("embedded upload ID required")
	errEmbeddedUploadReused = errors.New("embedded upload reused at multiple ordinals")
)

// EmbeddedSource binds a parser-confirmed dependency without sending source
// file contents through MCP. Digest bytes are SHA-256, canonical base64url.
type EmbeddedSource struct {
	SourceRole             string `json:"source_role"`
	Ordinal                int    `json:"ordinal"`
	NormalizedSourceSHA256 string `json:"normalized_source_sha256"`
}

// EmbeddedContexts projects the original complete operation arguments, masking
// source bodies and transfer IDs. The parser supplies normalized source bytes
// with only confirmed dependency IDs replaced by stable ordinal symbols.
func EmbeddedContexts(input json.RawMessage, role string, normalized []byte, ids []string) (map[string]json.RawMessage, error) {
	var args map[string]any
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()

	if err := decoder.Decode(&args); err != nil {
		return nil, wrap(err)
	}

	if account, ok := args["account"].(string); !ok || account == "" {
		return nil, errEmbeddedAccount
	}

	for _, key := range []string{"text", "expression"} {
		if _, ok := args[key]; ok {
			args[key] = ""
		}
	}

	if values, ok := args["expressions"].([]any); ok {
		for i := range values {
			values[i] = ""
		}
	}
	// Docs source uploads are root fields; no provider selector is generalized.
	if value, ok := args["upload_id"]; ok && value != "" {
		args["upload_id"] = nil
	}
	hash := sha256.Sum256(normalized)
	digest := base64.RawURLEncoding.EncodeToString(hash[:])
	out := map[string]json.RawMessage{}

	for ordinal, id := range ids {
		if id == "" {
			return nil, errEmbeddedUploadID
		}

		if _, duplicate := out[id]; duplicate {
			return nil, errEmbeddedUploadReused
		}

		value, err := json.Marshal(Context{Arguments: args, Slot: fmt.Sprintf("/embedded/%s/%d", role, ordinal), Embedded: &EmbeddedSource{SourceRole: role, Ordinal: ordinal, NormalizedSourceSHA256: digest}})
		if err != nil {
			return nil, wrap(err)
		}
		out[id] = value
	}

	return out, nil
}
