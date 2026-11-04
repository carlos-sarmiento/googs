// Package ledger persists mutation identities before provider effects.
package ledger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

type Store struct {
	db    *sql.DB
	mu    sync.Mutex
	now   func() time.Time
	ttl   time.Duration
	limit int
}

func Open(path string, ttl time.Duration, limit int) (*Store, error) {
	if ttl < 7*24*time.Hour || limit < 1 {
		return nil, errors.New("invalid ledger limits")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now, ttl: ttl, limit: limit}
	_, err = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL; PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS mutations (key TEXT PRIMARY KEY,digest TEXT NOT NULL,status TEXT NOT NULL,result BLOB,expires INTEGER NOT NULL);
 UPDATE mutations SET status='outcome_unknown' WHERE status='pending';`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }
func identity(a core.Access, op, id string) string {
	b, _ := json.Marshal([]string{a.Principal.AgentID, a.Principal.SessionFingerprint, a.Account.Subject, op, id})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
func (s *Store) reserve(ctx context.Context, key, digest string) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "DELETE FROM mutations WHERE expires<=? AND status!='pending'", s.now().Unix()); err != nil {
		return nil, err
	}
	var old, status string
	var result []byte
	err = tx.QueryRowContext(ctx, "SELECT digest,status,result FROM mutations WHERE key=?", key).Scan(&old, &status, &result)
	if err == nil {
		if old != digest {
			return nil, core.E("conflict", 409, "request ID was used with different inputs")
		}
		if status == "succeeded" {
			return json.RawMessage(result), tx.Commit()
		}
		if status == "failed_before_effect" || status == "outcome_unknown" && len(result) > 0 {
			var failure struct {
				Error  core.Error `json:"error"`
				Status int        `json:"status"`
			}
			if err = json.Unmarshal(result, &failure); err != nil {
				return nil, err
			}
			failure.Error.Status = failure.Status
			if err = tx.Commit(); err != nil {
				return nil, err
			}
			return nil, &failure.Error
		}
		if status == "pending" {
			return nil, core.E("conflict", 409, "mutation is already in progress")
		}
		return nil, core.E("outcome_unknown", 409, "previous mutation may have completed; reconcile before retrying")
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM mutations").Scan(&count); err != nil {
		return nil, err
	}
	if count >= s.limit {
		return nil, core.E("quota_exceeded", 429, "mutation ledger is full")
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO mutations(key,digest,status,expires) VALUES(?,?,'pending',?)", key, digest, s.now().Add(s.ttl).Unix())
	if err != nil {
		return nil, err
	}
	return nil, tx.Commit()
}

// Execute must be called only after fresh authorization and complete validation.
// Any failure after dispatch is ambiguous: the provider may already have acted.
func (s *Store) Execute(ctx context.Context, a core.Access, op, id string, input any, fn func(context.Context) (any, error)) (json.RawMessage, error) {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.String() != id {
		return nil, core.E("invalid_argument", 400, "request_id must be a canonical UUID")
	}
	if a.Principal.AgentID == "" || a.Principal.SessionFingerprint == "" || a.Account.Subject == "" {
		return nil, core.E("unauthenticated", 401, "verified request identity required")
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(encoded)
	key := identity(a, op, id)
	replay, err := s.reserve(ctx, key, hex.EncodeToString(sum[:]))
	if err != nil || replay != nil {
		return replay, err
	}
	value, callErr := fn(ctx)
	status := "outcome_unknown"
	var result []byte
	var failure *core.Error
	var before *core.BeforeEffectError
	if callErr == nil {
		result, callErr = json.Marshal(value)
		if callErr == nil {
			status = "succeeded"
		}
	}
	if callErr != nil {
		public := *core.PublicError(callErr)
		// Uncertain mutations never authorize an automatic retry, even if a
		// provider classified the underlying HTTP error as retryable.
		public.Retryable = false
		if errors.As(callErr, &before) {
			status = "failed_before_effect"
		} else {
			if public.Code != "partial_effect" && public.Code != "outcome_unknown" {
				public.Code, public.Status = "outcome_unknown", 409
				public.Message += "; mutation outcome requires reconciliation; do not repeat automatically"
			}
			if value != nil {
				if partial, e := json.Marshal(value); e == nil && string(partial) != "null" {
					public.PartialResult = partial
				}
			}
		}
		failure = &public
		result, _ = json.Marshal(struct {
			Error  *core.Error `json:"error"`
			Status int         `json:"status"`
		}{failure, failure.Status})
	}
	// Persist an outcome even when the caller disconnected. The database deadline
	// is bounded independently; a failed persistence leaves pending fail-closed.
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err = s.db.ExecContext(persist, "UPDATE mutations SET status=?,result=? WHERE key=?", status, result, key)
	if err != nil {
		return nil, core.E("outcome_unknown", 409, "mutation outcome could not be persisted; reconcile before retrying")
	}
	if failure != nil {
		return nil, failure
	}
	return json.RawMessage(result), nil
}
