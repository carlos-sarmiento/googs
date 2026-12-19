package calendar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	gcal "google.golang.org/api/calendar/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

type AliasInput struct {
	registry.MutationInput
	Alias      string `json:"alias"`
	CalendarID string `json:"calendar_id,omitempty"`
}

func (in AliasInput) Validate() error {
	if e := nonempty(in.Alias); e != nil {
		return e
	}

	if in.Alias == "primary" || strings.ContainsAny(in.Alias, "@/\\") || strings.TrimSpace(in.Alias) != in.Alias {
		return invalid("alias must not be primary, an email, or a path")
	}

	if _, e := strconv.Atoi(in.Alias); e == nil {
		return invalid("alias must not be a calendar index")
	}

	return nil
}

type AliasesResult struct {
	Aliases map[string]string `json:"aliases"`
}

func (s *Service) aliasPath(a core.Account) (string, error) {
	if s.StateDirectory == "" {
		return "", core.E("unavailable", 503, "calendar alias persistence is not configured")
	}

	if a.Subject == "" {
		return "", core.E("unauthenticated", 401, "Google account subject required")
	}
	sum := sha256.Sum256([]byte(a.Subject))

	return filepath.Join(s.StateDirectory, "aliases-"+hex.EncodeToString(sum[:])+".json"), nil
}

func (s *Service) readAliases(a core.Account) (map[string]string, error) {
	if s.StateDirectory == "" {
		return map[string]string{}, nil
	}

	path, e := s.aliasPath(a)
	if e != nil {
		return nil, e
	}

	b, e := os.ReadFile(path) //nolint:gosec // path is built by aliasPath inside the configured state directory
	if errors.Is(e, os.ErrNotExist) {
		return map[string]string{}, nil
	}

	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if len(b) > 1<<20 {
		return nil, core.E("invalid_state", 503, "calendar alias store exceeds size limit")
	}

	out := map[string]string{}
	if e = strictjson.Decode(b, &out); e != nil || out == nil {
		return nil, core.E("invalid_state", 503, "calendar alias store is invalid")
	}

	return out, nil
}

func (s *Service) saveAliases(a core.Account, aliases map[string]string) error {
	path, e := s.aliasPath(a)
	if e != nil {
		return e
	}

	if len(aliases) > 1000 {
		return core.E("quota_exceeded", 429, "calendar alias limit reached")
	}

	b, e := json.Marshal(aliases)
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	if len(b) > 1<<20 {
		return core.E("quota_exceeded", 429, "calendar alias store exceeds size limit")
	}

	if e = os.MkdirAll(s.StateDirectory, 0o700); e != nil {
		return fmt.Errorf("%w", e)
	}

	f, e := os.CreateTemp(s.StateDirectory, ".aliases-*")
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	defer os.Remove(f.Name())
	defer f.Close()

	if _, e = f.Write(b); e != nil {
		return fmt.Errorf("%w", e)
	}

	if e = f.Sync(); e != nil {
		return fmt.Errorf("%w", e)
	}

	if e = f.Close(); e != nil {
		return fmt.Errorf("%w", e)
	}

	if e = os.Rename(f.Name(), path); e != nil {
		return fmt.Errorf("%w", e)
	}

	dir, e := os.Open(s.StateDirectory)
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	defer dir.Close()

	return wrapErr(dir.Sync())
}

func (s *Service) Aliases(ctx context.Context, a core.Access, _ registry.AccountInput) (AliasesResult, error) {
	s.aliasMu.Lock()
	defer s.aliasMu.Unlock()
	m, e := s.readAliases(a.Account)

	return AliasesResult{Aliases: m}, e
}

func (s *Service) SetAlias(ctx context.Context, a core.Access, in AliasInput) (AliasesResult, error) {
	if e := in.Validate(); e != nil {
		return AliasesResult{}, e
	}

	if e := nonempty(in.CalendarID); e != nil {
		return AliasesResult{}, e
	}

	if _, e := s.aliasPath(a.Account); e != nil {
		return AliasesResult{}, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return AliasesResult{}, e
	}

	id, e := s.resolve(ctx, c, a.Account, in.CalendarID)
	if e != nil {
		return AliasesResult{}, e
	}
	// Verify a resolved ID exists before making the alias persistent.
	cal, e := c.Calendars.Get(id).Context(ctx).Do()
	if e != nil {
		return AliasesResult{}, fmt.Errorf("%w", e)
	}

	if cal.Id != "" {
		id = cal.Id
	}

	s.aliasMu.Lock()
	defer s.aliasMu.Unlock()

	m, e := s.readAliases(a.Account)
	if e != nil {
		return AliasesResult{}, e
	}
	m[in.Alias] = id
	e = s.saveAliases(a.Account, m)

	return AliasesResult{Aliases: m}, e
}

func (s *Service) UnsetAlias(ctx context.Context, a core.Access, in AliasInput) (AliasesResult, error) {
	if e := in.Validate(); e != nil {
		return AliasesResult{}, e
	}

	s.aliasMu.Lock()
	defer s.aliasMu.Unlock()

	m, e := s.readAliases(a.Account)
	if e != nil {
		return AliasesResult{}, e
	}

	delete(m, in.Alias)
	e = s.saveAliases(a.Account, m)

	return AliasesResult{Aliases: m}, e
}

func (s *Service) resolve(ctx context.Context, c *gcal.Service, a core.Account, id string) (string, error) {
	s.aliasMu.Lock()
	aliases, e := s.readAliases(a)
	s.aliasMu.Unlock()

	if e != nil {
		return "", e
	}

	if mapped, ok := aliases[id]; ok {
		return mapped, nil
	}

	if index, e := strconv.Atoi(id); e == nil {
		if index < 1 {
			return "", invalid("calendar indices start at 1")
		}

		list, e := calendarPages(ctx, c, ListInput{AllPages: true})
		if e != nil {
			return "", e
		}

		if index > len(list.Items) || list.Items[index-1] == nil {
			return "", invalid("calendar index is out of range")
		}

		return list.Items[index-1].Id, nil
	}

	return resolve(ctx, c, id)
}

func (s *Service) registerAliases(r *registry.Registry, d func(string, string, string) registry.Descriptor) error {
	list := d("calendar.alias.list", "read", "List persisted aliases for the selected Google account.")
	list.Preflight = nil
	set := d("calendar.alias.set", "write", "Persist an account-bound calendar alias after resolving and verifying its target.")
	set.MutatesProvider = false
	set.Preflight = func(ctx context.Context, a core.Access) error { _, e := s.client(ctx, a.Account, false); return e }
	unset := d("calendar.alias.unset", "write", "Remove a persisted alias for the selected Google account.")
	unset.MutatesProvider = false
	unset.Preflight = nil

	if e := registry.Add(r, list, s.Aliases); e != nil {
		return fmt.Errorf("%w", e)
	}

	if e := registry.Add(r, set, s.SetAlias); e != nil {
		return fmt.Errorf("%w", e)
	}

	return wrapErr(registry.Add(r, unset, s.UnsetAlias))
}
