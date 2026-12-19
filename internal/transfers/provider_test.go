package transfers

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestProviderImageExactHandleExpiryAndRevocation(t *testing.T) {
	s := openStore(t)
	a := owner()
	data := []byte{0x89, 'P', 'N', 'G', 0, 255}

	m, err := s.PrepareUpload(t.Context(), a, "slides.add-slide", "slides", "photo.png", "image/png", int64(len(data)), hash(data))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(a)); err != nil {
		t.Fatal(err)
	}
	other := a

	other.Principal.SessionFingerprint = "other"
	if _, _, err = s.ProviderURL(t.Context(), m.ID, other, "slides.add-slide"); err == nil {
		t.Fatal("cross-session delegation accepted")
	}

	if _, _, err = s.ProviderURL(t.Context(), m.ID, a, "docs.insert-image"); err == nil {
		t.Fatal("wrong operation delegated image")
	}

	target, revoke, err := s.ProviderURL(t.Context(), m.ID, a, "slides.add-slide")
	if err != nil {
		t.Fatal(err)
	}

	token := target[strings.LastIndex(target, "/")+1:]
	if len(token) != 64 {
		t.Fatal("wrong token entropy")
	}

	if _, _, err = s.OpenProvider(t.Context(), strings.Repeat("0", 64)); err == nil {
		t.Fatal("wrong token served image")
	}

	f, got, err := s.OpenProvider(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(f)
	f.Close()

	if err != nil || !bytes.Equal(content, data) || got.ID != m.ID {
		t.Fatal("provider image changed", err)
	}
	originalNow := s.now

	s.now = func() time.Time { return originalNow().Add(5*time.Minute + time.Second) }
	if _, _, err = s.OpenProvider(t.Context(), token); err == nil {
		t.Fatal("expired provider token accepted")
	}
	s.now = originalNow

	revoke()

	if _, _, err = s.OpenProvider(t.Context(), token); err == nil {
		t.Fatal("revoked provider token accepted")
	}

	if err = s.FinishUpload(t.Context(), m.ID, a, true, false); err != nil {
		t.Fatal(err)
	}
}

func TestProviderCannotExposeNonImage(t *testing.T) {
	s := openStore(t)
	a := owner()
	data := []byte("document")

	m, err := s.PrepareUpload(t.Context(), a, "docs.write", "docs", "doc.txt", "text/plain", int64(len(data)), hash(data))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(a)); err != nil {
		t.Fatal(err)
	}

	if _, _, err = s.ProviderURL(t.Context(), m.ID, a, "docs.write"); err == nil {
		t.Fatal("non-image exposed")
	}

	got, err := s.Status(t.Context(), m.ID, a)
	if err != nil || got.Status != "ready" {
		t.Fatal("rejected image was claimed", got, err)
	}
}
