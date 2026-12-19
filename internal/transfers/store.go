// Package transfers keeps file bytes outside MCP and binds them to an owner,
// immutable Google account, and destination operation.
package transfers

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"
	"github.com/google/uuid"
	_ "modernc.org/sqlite" // Registers the "sqlite" database/sql driver.

	"github.com/carlos-sarmiento/googs/internal/core"
)

const ChunkBytes int64 = 64 << 20

const statusReady = "ready"

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type Limits struct {
	MaxFile, MaxTotal, MaxOwner            int64
	MaxActive, MaxOwnerActive, Concurrency int
	TTL, Timeout                           time.Duration
}

// DefaultLimits follows the shared file-transfer defaults: 2 GiB per file,
// 64 handles and 8 GiB per session, 256 handles and 32 GiB overall. A ready
// download keeps its handle for 30 minutes unless the client releases it, and
// a session often reads many results in a row.
func DefaultLimits() Limits {
	shared := ft.DefaultStoreLimits()
	return Limits{shared.MaxFileBytes, shared.MaxReservedBytes, shared.MaxSessionBytes, shared.MaxHandles, shared.MaxSessionHandles, 2, 30 * time.Minute, 30 * time.Minute}
}

type Metadata struct {
	canonical *sharedDescriptor
	ID        string `json:"transfer_id"`
	Direction string `json:"direction"`
	Status    string `json:"status"`
	Filename  string `json:"filename"`
	MIMEType  string `json:"mime_type"`
	Size      int64  `json:"size_bytes"`
	SHA256    string `json:"sha256,omitempty"`
	ExpiresAt int64  `json:"expires_at"`
	URL       string `json:"url"`
	Error     string `json:"error,omitempty"`
}
type record struct {
	Metadata
	Owner                               core.Principal
	Subject, Operation, Product, Effect string
	Reserved                            int64
	ExpectedSize                        *int64 `json:",omitempty"`
}
type Store struct {
	shared          *sharedState
	db              *sql.DB
	dir, publicURL  string
	limits          Limits
	mu              sync.Mutex
	now             func() time.Time
	ctx             context.Context //nolint:containedctx // store lifetime: cancelled by Close to stop background fetches and the sweeper.
	cancel          context.CancelFunc
	wg              sync.WaitGroup
	workers, ingest chan struct{}
	closed          bool
	closeOnce       sync.Once
	closeErr        error
}

func Open(dir, publicURL string, limits Limits) (*Store, error) {
	if limits.MaxFile < 1 || limits.MaxTotal < limits.MaxFile || limits.MaxOwner < limits.MaxFile || limits.MaxOwner > limits.MaxTotal || limits.MaxActive < 1 || limits.MaxOwnerActive < 1 || limits.MaxOwnerActive > limits.MaxActive || limits.Concurrency < 1 || limits.TTL <= 0 || limits.Timeout <= 0 {
		return nil, errInvalidTransferLimits
	}

	dir, err := realDirectory(dir)
	if err != nil {
		return nil, err
	}

	if err = os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs the search bit; 0700 is owner-only.
		return nil, fmt.Errorf("%w", err)
	}
	path := filepath.Join(dir, "transfers.db")

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: path is inside the operator-configured staging directory.
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	_ = f.Close()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	db.SetMaxOpenConns(1)

	_, err = db.ExecContext(context.Background(), `PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS transfers(id TEXT PRIMARY KEY,record BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS provider_tokens(digest TEXT PRIMARY KEY,transfer_id TEXT NOT NULL,expires INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS chunks(id TEXT NOT NULL,idx INTEGER NOT NULL,size INTEGER NOT NULL,digest TEXT NOT NULL,PRIMARY KEY(id,idx));`)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())

	s := &Store{db: db, dir: dir, publicURL: strings.TrimRight(publicURL, "/"), limits: limits, now: time.Now, ctx: ctx, cancel: cancel, workers: make(chan struct{}, limits.Concurrency), ingest: make(chan struct{}, 2)}
	if err = s.recover(ctx); err != nil {
		cancel()
		_ = db.Close()

		return nil, err
	}

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()

		tick := time.NewTicker(time.Minute)
		defer tick.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				// A failed periodic sweep is retried on the next tick.
				_ = s.Sweep(ctx)
			}
		}
	}()

	return s, nil
}

// realDirectory creates dir and returns its absolute path with every symlink
// resolved. The shared file-transfer engine refuses directories reached
// through a symlinked parent, and common locations are such paths: on macOS
// /var and /tmp are symlinks into /private.
func realDirectory(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("%w", err)
	}

	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("%w", err)
	}

	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w", err)
	}

	return resolved, nil
}

func (s *Store) Close() error {
	if s.shared != nil {
		if err := s.shared.store.Close(); err != nil {
			return fmt.Errorf("%w", err)
		}
	}

	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.cancel()
		s.mu.Unlock()
		s.wg.Wait()
		s.closeErr = s.db.Close()
	})

	return s.closeErr
}
func (s *Store) path(id, suffix string) string { return filepath.Join(s.dir, id+suffix) }
func (s *Store) get(ctx context.Context, id string) (record, error) {
	var r record

	u, err := uuid.Parse(id)
	if err != nil || u.String() != id {
		return r, notFound()
	}

	var data []byte
	if err = s.db.QueryRowContext(context.WithoutCancel(ctx), "SELECT record FROM transfers WHERE id=?", id).Scan(&data); err != nil {
		return r, notFound()
	}

	if json.Unmarshal(data, &r) != nil {
		return r, errInvalidTransferRecord
	}

	return r, nil
}

func (s *Store) put(ctx context.Context, r record) error {
	b, e := json.Marshal(r)
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	_, e = s.db.ExecContext(context.WithoutCancel(ctx), "INSERT INTO transfers(id,record) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET record=excluded.record", r.ID, b)
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	return nil
}

func (s *Store) all(ctx context.Context) ([]record, error) {
	rows, e := s.db.QueryContext(context.WithoutCancel(ctx), "SELECT record FROM transfers")
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}
	defer rows.Close()
	var list []record

	for rows.Next() {
		var b []byte
		if e = rows.Scan(&b); e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		var r record
		if e = json.Unmarshal(b, &r); e != nil {
			return nil, fmt.Errorf("%w", e)
		}
		list = append(list, r)
	}

	if e = rows.Err(); e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	return list, nil
}

func owns(r record, a core.Access) bool {
	return r.Owner.OwnerID() == a.Principal.OwnerID() && r.Owner.OwnerScope() == a.Principal.OwnerScope() && r.Subject == a.Account.Subject && a.Account.Subject != ""
}

func (s *Store) owned(ctx context.Context, id string, a core.Access) (record, error) {
	r, e := s.get(ctx, id)
	if e != nil || !owns(r, a) {
		return record{}, notFound()
	}

	if r.ExpiresAt <= s.now().Unix() || r.Status == "expired" {
		return record{}, core.E("transfer_expired", 410, "transfer expired")
	}

	return r, nil
}

// Ready downloads retain their staging reservation so HTTP resume remains possible.
func stagingQuota(reason string) *core.Error {
	return core.E("quota_exceeded", 429, reason+"; after verifying downloads, call files_release_transfer for transfers no longer needed, then retry; otherwise wait for capacity or expiry")
}
func notFound() *core.Error { return core.E("not_found", 404, "transfer not found") }
func validFile(name, typ string) bool {
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 255 || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return false
	}

	for _, c := range name {
		if c < 32 || c == 127 {
			return false
		}
	}
	m, _, e := mime.ParseMediaType(typ)

	return e == nil && m == typ
}

func (s *Store) newRecord(ctx context.Context, a core.Access, op, product, effect, direction, name, typ string, size int64, digest string) (record, error) {
	if s.closed {
		return record{}, core.E("unavailable", 503, "transfer store is shutting down")
	}

	if a.Principal.OwnerID() == "" || a.Principal.OwnerScope() == "" || a.Account.Subject == "" {
		return record{}, core.E("unauthenticated", 401, "verified identity required")
	}

	if !validFile(name, typ) || size < 0 || size > s.limits.MaxFile {
		return record{}, core.E("invalid_argument", 400, "invalid file metadata")
	}

	list, err := s.all(ctx)
	if err != nil {
		return record{}, err
	}
	var total, owner int64
	var count, ownCount int

	for _, r := range list {
		total += r.Reserved

		owned := r.Owner.OwnerID() == a.Principal.OwnerID() && r.Owner.OwnerScope() == a.Principal.OwnerScope()
		if owned {
			owner += r.Reserved
		}
		// Empty downloads still hold live records and workers. Count their
		// capacity independently of the number of reserved bytes.
		if r.Status != "consumed" && r.Status != "expired" && r.Status != "failed" {
			count++

			if owned {
				ownCount++
			}
		}
	}

	if ownCount >= s.limits.MaxOwnerActive {
		return record{}, stagingQuota("session active-transfer limit reached")
	}

	if count >= s.limits.MaxActive {
		return record{}, stagingQuota("server active-transfer limit reached")
	}

	if size > s.limits.MaxOwner-owner {
		return record{}, stagingQuota("session staging-byte limit reached")
	}

	if size > s.limits.MaxTotal-total {
		return record{}, stagingQuota("server staging-byte limit reached")
	}
	id := uuid.NewString()
	r := record{Metadata: Metadata{ID: id, Direction: direction, Status: "reserved", Filename: name, MIMEType: typ, Size: size, SHA256: digest, ExpiresAt: s.now().Add(s.limits.TTL).Unix(), URL: s.publicURL + "/mcp/transfers/" + id + "/content"}, Owner: a.Principal, Subject: a.Account.Subject, Operation: op, Product: product, Effect: effect, Reserved: size}

	return r, s.put(ctx, r)
}

func (s *Store) PrepareUpload(ctx context.Context, a core.Access, op, product, name, typ string, size int64, digest string) (Metadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if size < 1 || !digestPattern.MatchString(digest) {
		return Metadata{}, core.E("invalid_argument", 400, "upload requires positive size and lowercase SHA-256")
	}
	r, e := s.newRecord(ctx, a, op, product, "write", "upload", name, typ, size, digest)

	return r.Metadata, e
}

// Requirement is internal routing metadata. It must never be returned before authorization.
func (s *Store) Requirement(ctx context.Context, id string) (subject, product, effect string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r, e := s.get(ctx, id)
	if e != nil {
		return "", "", "", e
	}

	return r.Subject, r.Product, r.Effect, nil
}

func (s *Store) Status(ctx context.Context, id string, a core.Access) (Metadata, error) {
	if s.shared != nil {
		if err := s.checkSharedAccount(id, a); err != nil {
			return Metadata{}, err
		}
		d, err := s.shared.store.Status(sharedAccess(a), id)

		return sharedMetadata(d), err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	r, e := s.owned(ctx, id, a)

	return r.Metadata, e
}

// Verify authenticates the observed digest after a bounded private spool, before
// bytes become claimable. Its returned principal must own the reservation.
type Verify func([32]byte) (core.Access, error)

func (s *Store) Receive(ctx context.Context, id string, index *int64, body io.Reader, verify Verify) (Metadata, error) {
	select {
	case s.ingest <- struct{}{}:
		defer func() { <-s.ingest }()
	case <-ctx.Done():
		return Metadata{}, fmt.Errorf("%w", ctx.Err())
	}
	// Spool independently of the target record: an invalid attestation must not
	// reveal its state or transiently mark another owner's upload receiving.
	f, err := os.CreateTemp(s.dir, "ingest-*.part")
	if err != nil {
		return Metadata{}, fmt.Errorf("%w", err)
	}

	part := f.Name()
	defer os.Remove(part)
	h := sha256.New()
	limit := min(ChunkBytes, s.limits.MaxFile)
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(&contextReader{ctx, body}, limit+1))
	syncErr := f.Sync()
	closeErr := f.Close()

	if copyErr != nil {
		return Metadata{}, fmt.Errorf("%w", copyErr)
	}

	if syncErr != nil {
		return Metadata{}, fmt.Errorf("%w", syncErr)
	}

	if closeErr != nil {
		return Metadata{}, fmt.Errorf("%w", closeErr)
	}

	if n > limit {
		return Metadata{}, core.E("invalid_argument", 400, "upload body exceeds ingress byte limit")
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))

	a, err := verify(sum)
	if err != nil {
		return Metadata{}, err
	}

	s.mu.Lock()

	r, err := s.owned(ctx, id, a)
	if err != nil {
		s.mu.Unlock()
		return Metadata{}, err
	}

	if r.Direction != "upload" {
		s.mu.Unlock()
		return Metadata{}, notFound()
	}

	if r.Status != "reserved" && r.Status != statusReady {
		s.mu.Unlock()
		return Metadata{}, core.E("conflict", 409, "upload is not accepting content")
	}
	want := r.Size
	suffix := ".bin"

	if index != nil {
		if *index < 0 || *index > (r.Size-1)/ChunkBytes {
			s.mu.Unlock()
			return Metadata{}, core.E("invalid_argument", 400, "invalid chunk index")
		}
		want = min(ChunkBytes, r.Size-*index*ChunkBytes)
		suffix = fmt.Sprintf(".chunk-%d", *index)
	} else if want > ChunkBytes {
		s.mu.Unlock()
		return Metadata{}, core.E("invalid_argument", 400, "use chunked upload for files over 64 MiB")
	}

	if n != want {
		s.mu.Unlock()
		return Metadata{}, core.E("invalid_argument", 400, "upload size mismatch")
	}

	if r.Status == statusReady {
		s.mu.Unlock()

		staged, openErr := os.Open(part) //nolint:gosec // G304: part is a spool path inside the staging directory.
		if openErr != nil {
			return Metadata{}, fmt.Errorf("%w", openErr)
		}
		defer staged.Close()

		return s.replay(ctx, r, index, want, staged, func(observed [32]byte) (core.Access, error) {
			if observed != sum {
				return core.Access{}, core.E("invalid_argument", 400, "upload digest changed")
			}

			return a, nil
		})
	}
	r.Status = "receiving"
	err = s.put(ctx, r)
	s.mu.Unlock()

	if err != nil {
		return Metadata{}, err
	}

	rollback := func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		current, e := s.get(ctx, id)
		if e == nil && current.Status == "receiving" {
			current.Status = "reserved"
			_ = s.put(ctx, current)
		}
	}
	defer rollback()

	s.mu.Lock()
	defer s.mu.Unlock()

	current, err := s.owned(ctx, id, a)
	if err != nil {
		return Metadata{}, err
	}

	if current.Status != "receiving" {
		return Metadata{}, core.E("conflict", 409, "upload changed during reception")
	}

	digest := hex.EncodeToString(sum[:])
	if index == nil && digest != r.SHA256 {
		return Metadata{}, core.E("invalid_argument", 400, "upload digest mismatch")
	}

	if index != nil {
		var old string

		err = s.db.QueryRowContext(context.WithoutCancel(ctx), "SELECT digest FROM chunks WHERE id=? AND idx=?", id, *index).Scan(&old)
		if err == nil {
			if old != digest {
				return Metadata{}, core.E("conflict", 409, "chunk replay has different content")
			}
			current.Status = "reserved"

			return current.Metadata, s.put(ctx, current)
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return Metadata{}, fmt.Errorf("%w", err)
		}
	}

	if err = s.durableRename(part, s.path(id, suffix)); err != nil {
		return Metadata{}, err
	}

	if index != nil {
		_, err = s.db.ExecContext(context.WithoutCancel(ctx), "INSERT INTO chunks(id,idx,size,digest) VALUES(?,?,?,?)", id, *index, n, digest)
		current.Status = "reserved"
	} else {
		current.Status = statusReady
	}

	if err != nil {
		return Metadata{}, fmt.Errorf("%w", err)
	}

	return current.Metadata, s.put(ctx, current)
}

// contextReader stops a copy loop when its context ends. Each value wraps a
// single io.Copy call, so it holds the context only for that call.
type contextReader struct {
	ctx context.Context //nolint:containedctx // scoped to one io.Copy; io.Reader has no context parameter.
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, fmt.Errorf("%w", e)
	}

	return r.r.Read(p) //nolint:wrapcheck // io.Reader contract: io.EOF must be returned unwrapped.
}

func (s *Store) Complete(ctx context.Context, id string, a core.Access) (Metadata, error) {
	s.mu.Lock()

	r, err := s.owned(ctx, id, a)
	if err != nil {
		s.mu.Unlock()
		return Metadata{}, err
	}

	if r.Direction == "upload" && r.Status == statusReady {
		s.mu.Unlock()
		return r.Metadata, nil
	}

	if r.Direction != "upload" || r.Status != "reserved" {
		s.mu.Unlock()
		return Metadata{}, core.E("conflict", 409, "upload is not ready to complete")
	}
	var count int
	var size int64

	err = s.db.QueryRowContext(context.WithoutCancel(ctx), "SELECT count(*),COALESCE(sum(size),0) FROM chunks WHERE id=?", id).Scan(&count, &size)
	if err != nil {
		s.mu.Unlock()
		return Metadata{}, fmt.Errorf("%w", err)
	}

	if int64(count) != (r.Size+ChunkBytes-1)/ChunkBytes || size != r.Size {
		s.mu.Unlock()
		return Metadata{}, core.E("conflict", 409, "upload chunks are incomplete")
	}

	list, err := s.all(ctx)
	if err != nil {
		s.mu.Unlock()
		return Metadata{}, err
	}

	var total, owner int64
	for _, v := range list {
		total += v.Reserved
		if v.Owner.OwnerID() == a.Principal.OwnerID() && v.Owner.OwnerScope() == a.Principal.OwnerScope() {
			owner += v.Reserved
		}
	}

	if r.Size > s.limits.MaxOwner-owner {
		s.mu.Unlock()
		return Metadata{}, stagingQuota("upload completion needs temporary bytes beyond the session staging-byte limit")
	}

	if r.Size > s.limits.MaxTotal-total {
		s.mu.Unlock()
		return Metadata{}, stagingQuota("upload completion needs temporary bytes beyond the server staging-byte limit")
	}
	r.Status = "receiving"
	r.Reserved = 2 * r.Size
	err = s.put(ctx, r)
	s.mu.Unlock()

	if err != nil {
		return Metadata{}, err
	}

	part := s.path(id, ".part")
	defer os.Remove(part)
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		v, e := s.get(ctx, id)
		if e == nil && v.Status == "receiving" {
			v.Status = "reserved"
			v.Reserved = v.Size
			_ = s.put(ctx, v)
		}
	}()

	out, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: spool path inside the staging directory.
	if err != nil {
		return Metadata{}, fmt.Errorf("%w", err)
	}
	h := sha256.New()
	var n int64

	for i := 0; i < count; i++ {
		in, e := os.Open(s.path(id, fmt.Sprintf(".chunk-%d", i)))
		if e != nil {
			_ = out.Close()
			return Metadata{}, fmt.Errorf("%w", e)
		}
		written, e := io.Copy(io.MultiWriter(out, h), &contextReader{ctx, in})
		_ = in.Close()
		n += written

		if e != nil {
			_ = out.Close()
			return Metadata{}, fmt.Errorf("%w", e)
		}
	}
	syncErr := out.Sync()
	closeErr := out.Close()

	if syncErr != nil {
		return Metadata{}, fmt.Errorf("%w", syncErr)
	}

	if closeErr != nil {
		return Metadata{}, fmt.Errorf("%w", closeErr)
	}

	if n != r.Size || hex.EncodeToString(h.Sum(nil)) != r.SHA256 {
		return Metadata{}, core.E("invalid_argument", 400, "completed upload digest mismatch")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	current, err := s.owned(ctx, id, a)
	if err != nil {
		return Metadata{}, err
	}

	if err = s.durableRename(part, s.path(id, ".bin")); err != nil {
		return Metadata{}, err
	}
	current.Status = statusReady

	current.Reserved = current.Size
	if err = s.put(ctx, current); err != nil {
		return Metadata{}, err
	}

	for i := 0; i < count; i++ {
		_ = os.Remove(s.path(id, fmt.Sprintf(".chunk-%d", i)))
	}
	// Keep chunk digests until release/expiry so a lost completion reply can
	// be retried without retransmitting bytes to Google or rewriting staging.
	return current.Metadata, nil
}

// OpenUpload claims the immutable input for its exact destination operation.
// FinishUpload consumes it only after a confirmed provider success.
func (s *Store) OpenUpload(ctx context.Context, id string, a core.Access, operation string) (io.ReadSeekCloser, Metadata, error) {
	if s.shared != nil {
		return s.sharedOpenUpload(ctx, id, a, operation)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	r, e := s.owned(ctx, id, a)
	if e != nil {
		return nil, Metadata{}, e
	}

	if r.Direction != "upload" || r.Status != statusReady || r.Operation != operation {
		return nil, Metadata{}, core.E("conflict", 409, "upload cannot be claimed for this operation")
	}

	f, e := os.Open(s.path(id, ".bin"))
	if e != nil {
		return nil, Metadata{}, fmt.Errorf("%w", e)
	}

	r.Status = "claimed"
	if e = s.put(ctx, r); e != nil {
		_ = f.Close()
		return nil, Metadata{}, e
	}

	return f, r.Metadata, nil
}

func (s *Store) FinishUpload(ctx context.Context, id string, a core.Access, success, knownNoEffect bool) error {
	if s.shared != nil {
		return s.sharedFinishUpload(ctx, id, a, success, knownNoEffect)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	r, e := s.get(ctx, id)
	if e != nil || !owns(r, a) {
		return notFound()
	}

	if r.Status != "claimed" {
		return core.E("conflict", 409, "upload is not claimed")
	}

	if success {
		r.Status = "consumed"

		r.Reserved = 0
		if e = s.put(ctx, r); e != nil {
			return e
		}

		return s.removeFiles(ctx, id)
	}

	if knownNoEffect {
		r.Status = statusReady
		return s.put(ctx, r)
	}

	return nil
}

func (s *Store) OpenDownload(ctx context.Context, id string, a core.Access) (*os.File, Metadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r, e := s.owned(ctx, id, a)
	if e != nil {
		return nil, Metadata{}, e
	}

	if r.Direction != "download" || r.Status != statusReady {
		return nil, r.Metadata, core.E("transfer_not_ready", 409, "download is not ready")
	}

	f, e := os.Open(s.path(id, ".bin"))
	if e != nil {
		return nil, r.Metadata, fmt.Errorf("%w", e)
	}

	return f, r.Metadata, nil
}

func (s *Store) PrepareDownload(ctx context.Context, a core.Access, op, product, name, typ string, fetch func(context.Context) (io.ReadCloser, error)) (Metadata, error) {
	if s.shared != nil {
		return s.sharedDownload(ctx, a, op, product, name, typ, nil, nil, fetch)
	}

	return s.prepareDownload(ctx, a, op, product, name, typ, nil, fetch)
}

// PrepareDownloadSized reserves the provider's known byte count, then verifies
// that count before making the file available. A zero size is known, not absent.
func (s *Store) PrepareDownloadSized(ctx context.Context, a core.Access, op, product, name, typ string, expectedSize int64, fetch func(context.Context) (io.ReadCloser, error)) (Metadata, error) {
	if s.shared != nil {
		return s.sharedDownload(ctx, a, op, product, name, typ, &expectedSize, nil, fetch)
	}

	return s.prepareDownload(ctx, a, op, product, name, typ, &expectedSize, fetch)
}

// PrepareDownloadBounded is PrepareDownload for an operation whose provider
// caps the result below the store's file limit (for example Drive exports at
// 10 MB). The shared store reserves only that bound while the producer runs
// and refuses a larger result as too_large.
func (s *Store) PrepareDownloadBounded(ctx context.Context, a core.Access, op, product, name, typ string, bound int64, fetch func(context.Context) (io.ReadCloser, error)) (Metadata, error) {
	if s.shared != nil {
		return s.sharedDownload(ctx, a, op, product, name, typ, nil, &bound, fetch)
	}

	return s.prepareDownload(ctx, a, op, product, name, typ, nil, fetch)
}

// Provider bounds for downloads whose size is not known in advance.
const (
	// ExportMaxBytes is Drive's limit on exported Workspace content (10 MB).
	ExportMaxBytes int64 = 10 << 20
	// GmailMessageMaxBytes covers Gmail's largest message (50 MB including
	// encoding), raw or decoded.
	GmailMessageMaxBytes int64 = 64 << 20
	// GmailJSONMaxBytes covers a message rendered as API JSON, whose raw
	// format is base64url and pretty output adds indentation.
	GmailJSONMaxBytes int64 = 128 << 20
	// SmallDocumentMaxBytes covers generated settings files and slide
	// thumbnails.
	SmallDocumentMaxBytes int64 = 16 << 20
	// PhotoMaxBytes covers Google Photos' largest still image (200 MB).
	PhotoMaxBytes int64 = 256 << 20
)

//nolint:contextcheck // the background fetch is deliberately detached from the request context.
func (s *Store) prepareDownload(ctx context.Context, a core.Access, op, product, name, typ string, expectedSize *int64, fetch func(context.Context) (io.ReadCloser, error)) (Metadata, error) {
	reserved := s.limits.MaxFile
	if expectedSize != nil {
		reserved = *expectedSize
	}

	s.mu.Lock()

	r, e := s.newRecord(ctx, a, op, product, "read", "download", name, typ, reserved, "")
	if e != nil {
		s.mu.Unlock()
		return Metadata{}, e
	}
	r.Status = "preparing"
	r.Size = 0
	r.ExpectedSize = expectedSize

	e = s.put(ctx, r)
	if e == nil {
		s.wg.Add(1)
	}
	s.mu.Unlock()

	if e != nil {
		return Metadata{}, e
	}

	deadline := s.now().Add(s.limits.Timeout)
	if !a.ExpiresAt.IsZero() && a.ExpiresAt.Before(deadline) {
		deadline = a.ExpiresAt
	}

	// The fetch outlives the request that prepared it, so it derives from the
	// store lifetime (cancelled by Close), not from the caller's context.
	workerCtx, cancel := context.WithDeadline(core.WithAccess(s.ctx, a), deadline)
	go func() {
		defer s.wg.Done()
		defer cancel()

		select {
		case s.workers <- struct{}{}:
			defer func() { <-s.workers }()
		case <-workerCtx.Done():
			s.fail(workerCtx, r.ID)
			return
		}

		if workerCtx.Err() != nil {
			s.fail(workerCtx, r.ID)
			return
		}

		if err := s.fetch(workerCtx, r, fetch); err != nil {
			s.fail(workerCtx, r.ID)
		}
	}()

	return r.Metadata, nil
}

func (s *Store) fetch(ctx context.Context, r record, fetch func(context.Context) (io.ReadCloser, error)) error {
	in, err := fetch(ctx)
	if err != nil {
		return err
	}
	defer in.Close()

	part := s.path(r.ID, ".part")
	defer os.Remove(part)

	out, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec // G304: spool path inside the staging directory.
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	h := sha256.New()

	limit := s.limits.MaxFile
	if r.ExpectedSize != nil {
		limit = *r.ExpectedSize
	}
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(&contextReader{ctx, in}, limit+1))
	syncErr := out.Sync()
	closeErr := out.Close()

	if err != nil {
		return fmt.Errorf("%w", err)
	}

	if syncErr != nil {
		return fmt.Errorf("%w", syncErr)
	}

	if closeErr != nil {
		return fmt.Errorf("%w", closeErr)
	}

	if n > s.limits.MaxFile {
		return core.E("quota_exceeded", 413, "download exceeds file limit")
	}

	if r.ExpectedSize != nil && n != *r.ExpectedSize {
		return core.E("provider_error", 502, "download size differs from provider metadata")
	}

	if err = ctx.Err(); err != nil {
		return fmt.Errorf("%w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	current, err := s.get(ctx, r.ID)
	if err != nil {
		return err
	}

	if current.Status != "preparing" || current.ExpiresAt <= s.now().Unix() {
		return core.E("transfer_expired", 410, "transfer expired")
	}

	if err = s.durableRename(part, s.path(r.ID, ".bin")); err != nil {
		return err
	}
	current.Status = statusReady
	current.Size = n
	current.Reserved = n
	current.SHA256 = hex.EncodeToString(h.Sum(nil))

	return s.put(ctx, current)
}

func (s *Store) fail(ctx context.Context, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r, e := s.get(ctx, id)
	if e == nil && r.Status == "preparing" {
		r.Status = "failed"
		r.Error = "provider download failed"
		r.Reserved = 0
		_ = s.put(ctx, r)
		_ = s.removeFiles(ctx, id)
	}
}

func (s *Store) removeFiles(ctx context.Context, id string) error {
	matches, e := filepath.Glob(s.path(id, ".*"))
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	for _, p := range matches {
		if e = os.Remove(p); e != nil && !errors.Is(e, os.ErrNotExist) {
			return fmt.Errorf("%w", e)
		}
	}

	_, e = s.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM chunks WHERE id=?", id)
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	return nil
}

func (s *Store) Release(ctx context.Context, id string, a core.Access) error {
	if s.shared != nil {
		if _, err := s.shared.store.Release(sharedAccess(a), id); err != nil {
			return fmt.Errorf("%w", err)
		}

		return nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	r, e := s.owned(ctx, id, a)
	if e != nil {
		return e
	}

	if r.Status == "claimed" || r.Status == "receiving" || r.Status == "preparing" {
		return core.E("conflict", 409, "transfer is in use")
	}
	r.Status = "expired"

	r.Reserved = 0
	if e = s.put(ctx, r); e != nil {
		return e
	}

	return s.removeFiles(ctx, id)
}

func (s *Store) Sweep(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	_, e := s.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM provider_tokens WHERE expires<=?", s.now().Unix())
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	list, e := s.all(ctx)
	if e != nil {
		return e
	}

	for _, r := range list {
		if r.Status == "claimed" || r.Status == "receiving" || r.Status == "preparing" {
			continue
		}

		if r.ExpiresAt <= s.now().Unix() {
			r.Status = "expired"

			r.Reserved = 0
			if e = s.put(ctx, r); e != nil {
				return e
			}

			if e = s.removeFiles(ctx, r.ID); e != nil {
				return e
			}

			if r.ExpiresAt < s.now().Add(-24*time.Hour).Unix() {
				if _, e = s.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM transfers WHERE id=?", r.ID); e != nil {
					return fmt.Errorf("%w", e)
				}
			}
		}
	}

	return nil
}

func (s *Store) recover(ctx context.Context) error {
	spools, err := filepath.Glob(filepath.Join(s.dir, "ingest-*.part"))
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	for _, spool := range spools {
		if err := os.Remove(spool); err != nil {
			return fmt.Errorf("%w", err)
		}
	}

	if _, err := s.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM provider_tokens"); err != nil {
		return fmt.Errorf("%w", err)
	}

	list, e := s.all(ctx)
	if e != nil {
		return e
	}

	for _, r := range list {
		if r.Status == statusReady || r.Status == "claimed" {
			info, err := os.Stat(s.path(r.ID, ".bin"))
			if err != nil || !info.Mode().IsRegular() || info.Size() != r.Size {
				r.Status = "failed"
				r.Error = "staged file missing or damaged after restart"

				r.Reserved = 0
				if e = s.removeFiles(ctx, r.ID); e != nil {
					return e
				}
			}
		}

		switch r.Status {
		case "preparing":
			r.Status = "failed"
			r.Error = "download interrupted by restart"

			r.Reserved = 0
			if e = s.removeFiles(ctx, r.ID); e != nil {
				return e
			}
		case "receiving":
			r.Status = "reserved"
			r.Reserved = r.Size
			_ = os.Remove(s.path(r.ID, ".part"))
			_ = os.Remove(s.path(r.ID, ".bin"))
		}

		if e = s.put(ctx, r); e != nil {
			return e
		}
	}

	return s.Sweep(ctx)
}

// Persist directory entries before publishing metadata that promises ready bytes.
func (s *Store) durableRename(old, next string) error {
	if err := os.Rename(old, next); err != nil {
		return fmt.Errorf("%w", err)
	}

	dir, err := os.Open(s.dir)
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	defer dir.Close()

	if err = dir.Sync(); err != nil {
		return fmt.Errorf("%w", err)
	}

	return nil
}

func (s *Store) replay(ctx context.Context, r record, index *int64, size int64, body io.Reader, verify Verify) (Metadata, error) {
	h := sha256.New()

	n, err := io.Copy(h, io.LimitReader(&contextReader{ctx, body}, size+1))
	if err != nil {
		return Metadata{}, fmt.Errorf("%w", err)
	}

	if n != size {
		return Metadata{}, core.E("invalid_argument", 400, "upload size mismatch")
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))

	a, err := verify(sum)
	if err != nil {
		return Metadata{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	current, err := s.owned(ctx, r.ID, a)
	if err != nil {
		return Metadata{}, err
	}

	if current.Status != statusReady {
		return Metadata{}, core.E("conflict", 409, "upload is no longer ready")
	}

	expected := current.SHA256
	if index != nil {
		if err = s.db.QueryRowContext(context.WithoutCancel(ctx), "SELECT digest FROM chunks WHERE id=? AND idx=?", r.ID, *index).Scan(&expected); err != nil {
			return Metadata{}, core.E("conflict", 409, "chunk was not part of this upload")
		}
	}

	if hex.EncodeToString(sum[:]) != expected {
		return Metadata{}, core.E("conflict", 409, "upload replay has different content")
	}

	return current.Metadata, nil
}
