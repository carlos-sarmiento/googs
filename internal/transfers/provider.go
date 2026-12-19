package transfers

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
)

// ProviderURL delegates read access to precisely one staged image for at most
// five minutes so Google can fetch it during a document/slide mutation. It is
// sent to Google, never returned as an MCP artifact or used to change Drive ACLs.
// The handle is claimed. The caller revokes the URL and finishes the upload only
// on confirmed success (or resets it on a proven no-effect failure).
func (s *Store) ProviderURL(ctx context.Context, id string, a core.Access, operation string) (string, func(), error) {
	if s.shared != nil {
		return s.sharedProviderURL(ctx, id, a, operation)
	}

	m, err := s.Status(ctx, id, a)
	if err != nil {
		return "", nil, err
	}

	if !strings.HasPrefix(m.MIMEType, "image/") {
		return "", nil, core.E("invalid_argument", 400, "provider fetch requires a staged image")
	}

	expiry := s.now().Add(5 * time.Minute)
	if time.Unix(m.ExpiresAt, 0).Before(expiry) {
		expiry = time.Unix(m.ExpiresAt, 0)
	}

	if !a.ExpiresAt.IsZero() && a.ExpiresAt.Before(expiry) {
		expiry = a.ExpiresAt
	}

	if !expiry.After(s.now()) {
		return "", nil, core.E("permission_denied", 403, "provider fetch authorization expired")
	}

	f, _, err := s.OpenUpload(ctx, id, a, operation)
	if err != nil {
		return "", nil, err
	}

	_ = f.Close()

	var random [32]byte
	if _, err = rand.Read(random[:]); err != nil {
		_ = s.FinishUpload(ctx, id, a, false, true)
		return "", nil, fmt.Errorf("%w", err)
	}
	token := hex.EncodeToString(random[:])
	digest := sha256.Sum256([]byte(token))
	key := hex.EncodeToString(digest[:])

	s.mu.Lock()
	_, err = s.db.ExecContext(context.WithoutCancel(ctx), "INSERT INTO provider_tokens(digest,transfer_id,expires) VALUES(?,?,?)", key, id, expiry.Unix())
	s.mu.Unlock()

	if err != nil {
		_ = s.FinishUpload(ctx, id, a, false, true)
		return "", nil, fmt.Errorf("%w", err)
	}
	revoke := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		_, _ = s.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM provider_tokens WHERE digest=?", key)
	}

	return s.publicURL + "/mcp/transfers/provider/" + token, revoke, nil
}

// OpenProvider is the sole intentional unauthenticated transfer exception. The
// unguessable token authorizes only GET/HEAD of its exact image until expiry;
// ordinary content/chunk/status routes still require fresh Nebartva authority.
func (s *Store) OpenProvider(ctx context.Context, token string) (io.ReadSeekCloser, Metadata, error) {
	if s.shared != nil {
		return s.sharedOpenProvider(token)
	}

	if len(token) != 64 || !digestPattern.MatchString(token) {
		return nil, Metadata{}, notFound()
	}
	digest := sha256.Sum256([]byte(token))
	key := hex.EncodeToString(digest[:])

	s.mu.Lock()
	defer s.mu.Unlock()
	var id string

	var expires int64
	if err := s.db.QueryRowContext(context.WithoutCancel(ctx), "SELECT transfer_id,expires FROM provider_tokens WHERE digest=?", key).Scan(&id, &expires); err != nil || expires <= s.now().Unix() {
		return nil, Metadata{}, notFound()
	}

	r, err := s.get(ctx, id)
	if err != nil || r.Direction != "upload" || r.Status != "claimed" || r.ExpiresAt <= s.now().Unix() || !strings.HasPrefix(r.MIMEType, "image/") {
		return nil, Metadata{}, notFound()
	}

	f, err := os.Open(s.path(id, ".bin"))
	if err != nil {
		return nil, Metadata{}, notFound()
	}

	return f, r.Metadata, nil
}
