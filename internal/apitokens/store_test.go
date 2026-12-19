package apitokens

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashedSecretsLivePermissionsAndRevocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.db")

	s, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	p := Permissions{Accounts: []string{"personal"}, Actions: []string{"gmail_search"}}

	token, secret, e := s.Create(ctx, "Inventory", p, "human:operator")
	if e != nil {
		t.Fatal(e)
	}

	got, e := s.Authenticate(ctx, secret)
	if e != nil || !got.Allows("personal", "gmail_search") || got.Allows("work", "gmail_search") || got.Allows("personal", "gmail_send") {
		t.Fatal(got, e)
	}

	if _, e = s.Authenticate(ctx, secret+"x"); e == nil {
		t.Fatal("accepted incorrect secret")
	}
	p.Actions = []string{"gmail_get_message"}

	token, e = s.Change(ctx, token.ID, token.Revision, "Inventory", p, false, "human:operator")
	if e != nil {
		t.Fatal(e)
	}

	got, e = s.Authenticate(ctx, secret)
	if e != nil || got.Allows("personal", "gmail_search") || !got.Allows("personal", "gmail_get_message") {
		t.Fatal("stale permissions", got, e)
	}

	if _, e = s.Change(ctx, token.ID, 1, "stale", p, false, "human:operator"); e == nil {
		t.Fatal("stale edit accepted")
	}

	if _, e = s.Change(ctx, token.ID, token.Revision, "", Permissions{}, true, "human:operator"); e != nil {
		t.Fatal(e)
	}

	if _, e = s.Authenticate(ctx, secret); e == nil {
		t.Fatal("revoked token accepted")
	}

	s.Close()

	s, e = Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()

	if _, e = s.Authenticate(ctx, secret); e == nil {
		t.Fatal("revocation lost on restart")
	}

	for _, p := range []string{path, path + "-wal"} {
		data, _ := os.ReadFile(p)
		if strings.Contains(string(data), secret) {
			t.Fatal("secret persisted in plaintext")
		}
	}
}

func TestExactPairsSurviveStorageAndLegacyMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pairs.db")

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	permissions := Permissions{Rules: []Permission{{Account: "personal", Action: "gmail_search"}, {Account: "work", Action: "calendar_events"}}, Accounts: []string{"personal", "work"}, Actions: []string{"gmail_search", "calendar_events"}}

	token, secret, err := store.Create(ctx, "paired", permissions, "operator")
	if err != nil {
		t.Fatal(err)
	}

	store.Close()

	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	got, err := store.Authenticate(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}

	if !got.Allows("personal", "gmail_search") || !got.Allows("work", "calendar_events") || got.Allows("work", "gmail_search") || got.Allows("personal", "calendar_events") {
		t.Fatal("pair permissions became a cross product", got)
	}
	// Simulate a record written by the previous release, without a rules field.
	legacy := `{"id":"` + token.ID + `","name":"legacy","accounts":["personal","work"],"actions":["gmail_search","calendar_events"],"revision":1}`
	if _, err = store.db.ExecContext(ctx, "UPDATE api_tokens SET record=? WHERE id=?", []byte(legacy), token.ID); err != nil {
		t.Fatal(err)
	}

	got, err = store.Authenticate(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}

	if len(got.Rules) != 4 || !got.Allows("work", "gmail_search") || !got.Allows("personal", "calendar_events") {
		t.Fatal("legacy access changed", got)
	}
	// Editing the legacy token can narrow just one pair, without rotating its secret.
	narrowed := Permissions{Rules: []Permission{{Account: "personal", Action: "gmail_search"}, {Account: "work", Action: "calendar_events"}}}
	if _, err = store.Change(ctx, token.ID, got.Revision, "legacy", narrowed, false, "operator"); err != nil {
		t.Fatal(err)
	}

	got, err = store.Authenticate(ctx, secret)
	if err != nil || got.Allows("work", "gmail_search") {
		t.Fatal("narrowed access not enforced", err)
	}
}

func TestRejectEmptyAndDuplicatePairs(t *testing.T) {
	for _, p := range []Permissions{
		{Rules: []Permission{}, Accounts: []string{"personal"}, Actions: []string{"gmail_search"}},
		{Rules: []Permission{{Account: "personal", Action: ""}}},
		{Rules: []Permission{{Account: "personal", Action: "gmail_search"}, {Account: "personal", Action: "gmail_search"}}},
	} {
		if err := valid("service", p); err == nil {
			t.Fatal("invalid pair list accepted", p)
		}
	}
}
