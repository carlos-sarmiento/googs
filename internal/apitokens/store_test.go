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
	p := Permissions{[]string{"personal"}, []string{"gmail_search"}}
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
