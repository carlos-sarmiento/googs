// Package apitokens owns native service credentials and explicit action permissions.
// Secrets are generated once and only their SHA-256 digests are persisted.
package apitokens

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver used by Open.

	"github.com/carlos-sarmiento/googs/internal/core"
)

// wrap returns err wrapped with %w so its text stays identical; nil stays nil.
func wrap(err error) error {
	if err == nil {
		return nil
	}

	return fmt.Errorf("%w", err)
}

type Permission struct {
	Account string `json:"account"`
	Action  string `json:"action"`
}

type Permissions struct {
	Rules    []Permission `json:"permissions,omitempty"`
	Accounts []string     `json:"accounts"`
	Actions  []string     `json:"actions"`
}
type Token struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
	Permissions
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
	Revision   int64      `json:"revision"`
}

func (t Token) Allows(account, action string) bool {
	if t.RevokedAt != nil {
		return false
	}

	return slices.Contains(t.Pairs(), Permission{Account: account, Action: action})
}

// Pairs preserves the exact existing access of legacy Cartesian allowlists.
// A present rules list is authoritative; summaries never grant access.
func (p Permissions) Pairs() []Permission {
	if p.Rules != nil {
		return p.Rules
	}
	out := []Permission{}

	for _, account := range p.Accounts {
		for _, action := range p.Actions {
			out = append(out, Permission{Account: account, Action: action})
		}
	}

	return out
}

func (p Permissions) Canonical() Permissions {
	out := Permissions{Rules: p.Pairs(), Accounts: []string{}, Actions: []string{}}
	for _, rule := range out.Rules {
		if !slices.Contains(out.Accounts, rule.Account) {
			out.Accounts = append(out.Accounts, rule.Account)
		}

		if !slices.Contains(out.Actions, rule.Action) {
			out.Actions = append(out.Actions, rule.Action)
		}
	}

	slices.Sort(out.Accounts)
	slices.Sort(out.Actions)

	return out
}

func (t Token) Principal() core.Principal {
	return core.Principal{ServiceID: t.ID, ServiceName: t.Name}
}

type Store struct{ db *sql.DB }

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, wrap(err)
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // G304: the token store path comes from operator configuration.
	if err != nil {
		return nil, wrap(err)
	}

	if err = f.Close(); err != nil {
		return nil, wrap(err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, wrap(err)
	}

	db.SetMaxOpenConns(1)

	// Open is a constructor with no caller context; schema setup is bounded by
	// the busy timeout.
	_, err = db.ExecContext(context.Background(), `PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS api_tokens(id TEXT PRIMARY KEY,digest TEXT NOT NULL UNIQUE,record BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS api_token_audit(id INTEGER PRIMARY KEY,at TEXT NOT NULL,actor TEXT NOT NULL,operation TEXT NOT NULL,token_id TEXT NOT NULL);`)
	if err != nil {
		_ = db.Close()
		return nil, wrap(err)
	}

	return &Store{db}, nil
}
func (s *Store) Close() error { return wrap(s.db.Close()) }
func valid(name string, p Permissions) error {
	if strings.TrimSpace(name) != name || name == "" || len(name) > 128 || strings.ContainsFunc(name, unicode.IsControl) {
		return core.E("invalid_argument", 400, "a valid name is required")
	}

	if len(p.Accounts) > 100 || len(p.Actions) > 2000 {
		return core.E("invalid_argument", 400, "too many permissions")
	}

	rules := p.Pairs()
	if len(rules) == 0 || len(rules) > 200000 {
		return core.E("invalid_argument", 400, "account and action permissions are required")
	}

	seen := map[Permission]bool{}
	for _, rule := range rules {
		if rule.Account == "" || rule.Action == "" || seen[rule] {
			return core.E("invalid_argument", 400, "permissions must be unique and nonempty")
		}
		seen[rule] = true
	}

	return nil
}

func (s *Store) List(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT record FROM api_tokens ORDER BY id")
	if err != nil {
		return nil, wrap(err)
	}
	defer rows.Close()
	out := []Token{}

	for rows.Next() {
		var b []byte
		var t Token

		if err = rows.Scan(&b); err != nil {
			return nil, wrap(err)
		}

		if err = json.Unmarshal(b, &t); err != nil {
			return nil, wrap(err)
		}
		t.Permissions = t.Canonical()
		out = append(out, t)
	}

	return out, wrap(rows.Err())
}

func digest(secret string) string {
	d := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(d[:])
}

func (s *Store) Authenticate(ctx context.Context, secret string) (Token, error) {
	denied := core.E("unauthenticated", 401, "a valid API bearer token is required")
	if len(secret) != 47 || !strings.HasPrefix(secret, "ggs_") {
		return Token{}, denied
	}
	var b []byte

	err := s.db.QueryRowContext(ctx, "SELECT record FROM api_tokens WHERE digest=?", digest(secret)).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, denied
	}

	if err != nil {
		return Token{}, wrap(err)
	}

	var t Token
	if err = json.Unmarshal(b, &t); err != nil {
		return Token{}, wrap(err)
	}

	if t.RevokedAt != nil {
		return Token{}, denied
	}
	t.Permissions = t.Canonical()
	// Last use is informational; permission checks always load the current record.
	now := time.Now().UTC()
	if t.LastUsedAt == nil || now.Sub(*t.LastUsedAt) > time.Minute {
		t.LastUsedAt = &now

		data, _ := json.Marshal(t)
		if _, err = s.db.ExecContext(ctx, "UPDATE api_tokens SET record=? WHERE id=? AND record=?", data, t.ID, b); err != nil {
			return Token{}, wrap(err)
		}
	}

	return t, nil
}

func (s *Store) Create(ctx context.Context, name string, p Permissions, actor string) (Token, string, error) {
	if err := valid(name, p); err != nil {
		return Token{}, "", err
	}

	if actor == "" {
		return Token{}, "", core.E("unauthenticated", 401, "operator required")
	}

	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return Token{}, "", wrap(err)
	}
	secret := "ggs_" + base64.RawURLEncoding.EncodeToString(secretBytes)
	now := time.Now().UTC()
	t := Token{ID: uuid.NewString(), Name: name, Prefix: secret[:12], Permissions: p.Canonical(), CreatedAt: now, UpdatedAt: now, Revision: 1}

	b, err := json.Marshal(t)
	if err != nil {
		return Token{}, "", wrap(err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Token{}, "", wrap(err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err = tx.ExecContext(ctx, "INSERT INTO api_tokens VALUES(?,?,?)", t.ID, digest(secret), b); err != nil {
		return Token{}, "", wrap(err)
	}

	if _, err = tx.ExecContext(ctx, "INSERT INTO api_token_audit(at,actor,operation,token_id) VALUES(?,?,?,?)", now.Format(time.RFC3339Nano), actor, "create", t.ID); err != nil {
		return Token{}, "", wrap(err)
	}

	if err = tx.Commit(); err != nil {
		return Token{}, "", wrap(err)
	}

	return t, secret, nil
}

func (s *Store) Change(ctx context.Context, id string, revision int64, name string, p Permissions, revoke bool, actor string) (Token, error) {
	if actor == "" {
		return Token{}, core.E("unauthenticated", 401, "operator required")
	}

	if !revoke {
		if err := valid(name, p); err != nil {
			return Token{}, err
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Token{}, wrap(err)
	}
	defer func() { _ = tx.Rollback() }()

	var old []byte
	if err = tx.QueryRowContext(ctx, "SELECT record FROM api_tokens WHERE id=?", id).Scan(&old); errors.Is(err, sql.ErrNoRows) {
		return Token{}, core.E("not_found", 404, "token not found")
	} else if err != nil {
		return Token{}, wrap(err)
	}

	var t Token
	if err = json.Unmarshal(old, &t); err != nil {
		return Token{}, wrap(err)
	}

	if t.Revision != revision || t.RevokedAt != nil {
		return Token{}, core.E("conflict", 409, "token changed or was revoked; reload before editing")
	}
	now := time.Now().UTC()
	op := "update"

	if revoke {
		t.RevokedAt = &now
		op = "revoke"
	} else {
		t.Name = name
		t.Permissions = p.Canonical()
	}
	t.UpdatedAt = now
	t.Revision++

	b, err := json.Marshal(t)
	if err != nil {
		return Token{}, wrap(err)
	}

	if _, err = tx.ExecContext(ctx, "UPDATE api_tokens SET record=? WHERE id=?", b, id); err != nil {
		return Token{}, wrap(err)
	}

	if _, err = tx.ExecContext(ctx, "INSERT INTO api_token_audit(at,actor,operation,token_id) VALUES(?,?,?,?)", now.Format(time.RFC3339Nano), actor, op, id); err != nil {
		return Token{}, wrap(err)
	}

	return t, wrap(tx.Commit())
}
