package nebartva

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

// RevocationCallback accepts Nebartva grant revocation pushes. Googs keeps no
// local grant cache (every request is checked with the authority), so a
// well-formed, authenticated revocation is acknowledged and otherwise ignored.
func RevocationCallback(token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		value, e := unique(r.Header, "Authorization")
		if len(token) < 32 || e != nil || subtle.ConstantTimeCompare([]byte(value), []byte("Bearer "+token)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
		if e != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if decodeRevocation(b) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// decodeRevocation requires a JSON object with a non-empty string grant_id.
// revoked_at may be absent, null, an RFC3339 string, or integer Unix seconds
// (what Nebartva currently sends); reason is an optional string. Unknown fields
// are tolerated so additive Nebartva changes are still acknowledged.
func decodeRevocation(b []byte) error {
	var in struct {
		GrantID   *string         `json:"grant_id"`
		RevokedAt json.RawMessage `json:"revoked_at"`
		Reason    *string         `json:"reason"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if e := d.Decode(&in); e != nil {
		return e
	}
	if _, e := d.Token(); e != io.EOF {
		return errors.New("trailing JSON content")
	}
	if in.GrantID == nil || *in.GrantID == "" {
		return errors.New("missing grant_id")
	}
	if len(in.RevokedAt) == 0 || string(in.RevokedAt) == "null" {
		return nil
	}
	var seconds int64
	if json.Unmarshal(in.RevokedAt, &seconds) == nil {
		return nil
	}
	var stamp string
	if e := json.Unmarshal(in.RevokedAt, &stamp); e != nil {
		return errors.New("invalid revoked_at")
	}
	_, e := time.Parse(time.RFC3339, stamp)
	return e
}
