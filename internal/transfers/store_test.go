package transfers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func owner() core.Access {
	return core.Access{Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, Account: core.Account{Subject: "123"}, ExpiresAt: time.Now().Add(time.Hour)}
}

func openStore(t *testing.T) *Store {
	t.Helper()

	s, e := Open(t.TempDir(), "https://googs.example", DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}

	t.Cleanup(func() { s.Close() })

	return s
}
func hash(b []byte) string        { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }
func verify(a core.Access) Verify { return func([32]byte) (core.Access, error) { return a, nil } }
func TestUploadOwnershipDigestAndClaim(t *testing.T) {
	s := openStore(t)
	a := owner()
	data := []byte{0, 255, 1, 2, 3}

	m, e := s.PrepareUpload(t.Context(), a, "photos.upload", "photos", "photo.png", "image/png", int64(len(data)), hash(data))
	if e != nil {
		t.Fatal(e)
	}
	bad := a

	bad.Account.Subject = "other"
	if _, e = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(bad)); e == nil {
		t.Fatal("cross-account upload accepted")
	}

	if got, _ := s.Status(t.Context(), m.ID, a); got.Status != "reserved" {
		t.Fatalf("denial left claimed state: %s", got.Status)
	}

	corrupt := []byte{0, 255, 1, 2, 4}
	if _, e = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(corrupt), verify(a)); e == nil {
		t.Fatal("corrupt upload accepted")
	}

	if _, e = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(a)); e != nil {
		t.Fatal(e)
	}

	if _, _, e = s.OpenUpload(t.Context(), m.ID, a, "drive.upload"); e == nil {
		t.Fatal("wrong destination claimed")
	}

	f, got, e := s.OpenUpload(t.Context(), m.ID, a, "photos.upload")
	if e != nil {
		t.Fatal(e)
	}
	b, e := io.ReadAll(f)
	f.Close()

	if e != nil || !bytes.Equal(b, data) || got.SHA256 != hash(data) {
		t.Fatal("bytes changed")
	}

	if e = s.FinishUpload(t.Context(), m.ID, a, false, false); e != nil {
		t.Fatal(e)
	}

	if _, _, e = s.OpenUpload(t.Context(), m.ID, a, "photos.upload"); e == nil {
		t.Fatal("ambiguous input reclaimed")
	}

	if e = s.FinishUpload(t.Context(), m.ID, a, true, false); e != nil {
		t.Fatal(e)
	}
}

func waitReady(t *testing.T, s *Store, id string, a core.Access) Metadata {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		m, e := s.Status(t.Context(), id, a)
		if e != nil {
			t.Fatal(e)
		}

		if m.Status == "ready" {
			return m
		}

		if m.Status == "failed" {
			t.Fatalf("failed download: %+v", m)
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatal("download did not complete")

	return Metadata{}
}

func TestDownloadBinaryRestartAndIsolation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transfers")

	s, e := Open(dir, "https://googs.example", DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	a := owner()
	data := []byte{255, 0, 128, 1, 2}

	m, e := s.PrepareDownload(t.Context(), a, "photos.picker.download", "photos", "image.png", "image/png", func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil })
	if e != nil {
		t.Fatal(e)
	}

	m = waitReady(t, s, m.ID, a)
	if m.Size != int64(len(data)) || m.SHA256 != hash(data) {
		t.Fatal("incorrect digest")
	}

	s.Close()

	s, e = Open(dir, "https://googs.example", DefaultLimits())
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	bad := a

	bad.Principal.SessionFingerprint = "new-session"
	if _, _, e = s.OpenDownload(t.Context(), m.ID, bad); e == nil {
		t.Fatal("cross-session read allowed")
	}

	f, _, e := s.OpenDownload(t.Context(), m.ID, a)
	if e != nil {
		t.Fatal(e)
	}
	got, _ := io.ReadAll(f)
	f.Close()

	if !bytes.Equal(data, got) {
		t.Fatal("binary changed across restart")
	}
}

func TestDownloadLimitAndExpiry(t *testing.T) {
	l := DefaultLimits()
	l.MaxFile = 4
	l.MaxTotal = 8
	l.MaxOwner = 8

	s, e := Open(t.TempDir(), "https://googs.example", l)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	a := owner()

	m, e := s.PrepareDownload(t.Context(), a, "download", "photos", "x", "image/png", func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte("12345"))), nil
	})
	if e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(time.Second)

	for {
		got, _ := s.Status(t.Context(), m.ID, a)
		if got.Status == "failed" {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("oversized download not failed")
		}

		time.Sleep(time.Millisecond)
	}

	if _, _, e = s.OpenDownload(t.Context(), m.ID, a); e == nil {
		t.Fatal("partial download available")
	}
}

func TestUploadChunksAndReplay(t *testing.T) {
	s := openStore(t)
	a := owner()
	data := bytes.Repeat([]byte{0x81}, int(ChunkBytes)+17)

	m, e := s.PrepareUpload(t.Context(), a, "photos.upload", "photos", "video.mp4", "video/mp4", int64(len(data)), hash(data))
	if e != nil {
		t.Fatal(e)
	}

	if _, e = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(a)); e == nil {
		t.Fatal("oversized unchunked input allowed")
	}

	for _, i := range []int64{1, 0, 0} {
		start := i * ChunkBytes

		end := min(start+ChunkBytes, int64(len(data)))
		if _, e = s.Receive(context.Background(), m.ID, &i, bytes.NewReader(data[start:end]), verify(a)); e != nil {
			t.Fatal(e)
		}
	}

	if _, e = s.Complete(context.Background(), m.ID, a); e != nil {
		t.Fatal(e)
	}
	// Lost completion replies must allow replay after chunks have been assembled.
	for _, i := range []int64{0, 1} {
		start := i * ChunkBytes

		end := min(start+ChunkBytes, int64(len(data)))
		if _, e = s.Receive(context.Background(), m.ID, &i, bytes.NewReader(data[start:end]), verify(a)); e != nil {
			t.Fatal(e)
		}
	}

	if _, e = s.Complete(context.Background(), m.ID, a); e != nil {
		t.Fatal(e)
	}

	f, got, e := s.OpenUpload(t.Context(), m.ID, a, "photos.upload")
	if e != nil {
		t.Fatal(e)
	}
	h := sha256.New()
	n, e := io.Copy(h, f)
	f.Close()

	if e != nil || n != int64(len(data)) || hex.EncodeToString(h.Sum(nil)) != got.SHA256 {
		t.Fatal("chunk assembly corrupted")
	}
}

func TestRecoveryRejectsMissingReadyFile(t *testing.T) {
	dir := t.TempDir()

	s, err := Open(dir, "https://googs.example", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	a := owner()

	m, err := s.PrepareDownload(t.Context(), a, "photos.download", "photos", "photo.png", "image/png", func(context.Context) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte{1, 2, 3})), nil
	})
	if err != nil {
		t.Fatal(err)
	}

	waitReady(t, s, m.ID, a)

	if err = s.Close(); err != nil {
		t.Fatal(err)
	}

	if err = os.Remove(filepath.Join(dir, m.ID+".bin")); err != nil {
		t.Fatal(err)
	}

	s, err = Open(dir, "https://googs.example", DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	got, err := s.Status(t.Context(), m.ID, a)
	if err != nil {
		t.Fatal(err)
	}

	if got.Status != "failed" {
		t.Fatalf("missing bytes advertised as %s", got.Status)
	}
}

func TestCloseRacesDownloadAdmission(t *testing.T) {
	s := openStore(t)

	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.PrepareDownload(t.Context(), owner(), "photos.download", "photos", "x.png", "image/png", func(ctx context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader([]byte{1})), nil })
		}()
	}

	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	wg.Wait()

	if _, err := s.PrepareDownload(t.Context(), owner(), "photos.download", "photos", "x.png", "image/png", nil); err == nil {
		t.Fatal("admitted work after close")
	}
}

func TestCompletedUploadReplayRequiresSameBytesAndOwner(t *testing.T) {
	s := openStore(t)
	a := owner()
	data := []byte{0, 255, 1}

	m, err := s.PrepareUpload(t.Context(), a, "photos.upload", "photos", "photo.png", "image/png", int64(len(data)), hash(data))
	if err != nil {
		t.Fatal(err)
	}

	for attempt := 0; attempt < 2; attempt++ {
		got, innerErr := s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(a))
		if innerErr != nil || got.Status != "ready" {
			t.Fatal(got, innerErr)
		}
	}

	if _, err = s.Receive(context.Background(), m.ID, nil, bytes.NewReader([]byte{1, 2, 3}), verify(a)); err == nil {
		t.Fatal("different replay bytes accepted")
	}
	other := a

	other.Principal.SessionFingerprint = "other"
	if _, err = s.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), verify(other)); err == nil {
		t.Fatal("cross-session replay accepted")
	}

	if _, err = s.Complete(context.Background(), m.ID, a); err != nil {
		t.Fatal("completion replay failed", err)
	}
}

func TestSizedDownloadsReserveActualBytes(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxFile, limits.MaxOwner, limits.MaxTotal = 100, 100, 200
	limits.Concurrency = 4

	s, err := Open(t.TempDir(), "https://googs.example", limits)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := owner()
	ready := make(chan struct{})
	var ids []string

	for i := 0; i < 4; i++ {
		m, err := s.PrepareDownloadSized(t.Context(), a, "gmail.attachment", "gmail", "small.bin", "application/octet-stream", 4, func(ctx context.Context) (io.ReadCloser, error) {
			select {
			case <-ready:
			case <-ctx.Done():
				return nil, ctx.Err()
			}

			return io.NopCloser(bytes.NewReader([]byte{0, 255, 1, 2})), nil
		})
		if err != nil {
			close(ready)
			t.Fatal("small concurrent downloads exceeded quota", err)
		}

		ids = append(ids, m.ID)
	}

	close(ready)

	for _, id := range ids {
		m := waitReady(t, s, id, a)
		if m.Size != 4 || m.SHA256 != hash([]byte{0, 255, 1, 2}) {
			t.Fatal(m)
		}
	}
}

func TestSizedDownloadMismatchAndKnownZero(t *testing.T) {
	for _, tc := range []struct {
		name  string
		size  int64
		data  string
		valid bool
	}{
		{"short", 4, "123", false},
		{"overlong", 2, "123", false},
		{"known-empty", 0, "", true},
		{"false-empty", 0, "x", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openStore(t)
			a := owner()

			m, err := s.PrepareDownloadSized(t.Context(), a, "download", "gmail", "x", "application/octet-stream", tc.size, func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewBufferString(tc.data)), nil })
			if err != nil {
				t.Fatal(err)
			}

			if tc.valid {
				waitReady(t, s, m.ID, a)
				return
			}
			deadline := time.Now().Add(3 * time.Second)

			for {
				got, innerErr := s.Status(t.Context(), m.ID, a)
				if innerErr != nil {
					t.Fatal(innerErr)
				}

				if got.Status == "failed" {
					break
				}

				if got.Status == "ready" || time.Now().After(deadline) {
					t.Fatal("mismatch did not fail", got)
				}

				time.Sleep(time.Millisecond)
			}

			if _, _, innerErr := s.OpenDownload(t.Context(), m.ID, a); innerErr == nil {
				t.Fatal("mismatched bytes exposed")
			}

			s.mu.Lock()
			r, err := s.get(t.Context(), m.ID)
			s.mu.Unlock()

			if err != nil || r.Reserved != 0 {
				t.Fatal("failed reservation retained", err, r.Reserved)
			}
		})
	}

	s := openStore(t)
	for _, size := range []int64{-1, s.limits.MaxFile + 1} {
		if _, err := s.PrepareDownloadSized(t.Context(), owner(), "download", "gmail", "x", "application/octet-stream", size, nil); err == nil {
			t.Fatal("invalid size accepted", size)
		}
	}
}

func TestKnownEmptyDownloadsStillConsumeActiveCapacity(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxOwnerActive = 2
	limits.MaxActive = 3

	s, err := Open(t.TempDir(), "https://googs.example", limits)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	fetch := func(context.Context) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(nil)), nil }
	a := owner()
	var first string

	for i := 0; i < 2; i++ {
		m, innerErr := s.PrepareDownloadSized(t.Context(), a, "download", "gmail", "x", "application/octet-stream", 0, fetch)
		if innerErr != nil {
			t.Fatal(innerErr)
		}

		waitReady(t, s, m.ID, a)
		first = m.ID
	}

	if _, innerErr := s.PrepareDownloadSized(t.Context(), a, "download", "gmail", "x", "application/octet-stream", 0, fetch); innerErr == nil {
		t.Fatal("zero-byte owner limit bypass")
	}
	other := a
	other.Principal.AgentID = "other"

	m, err := s.PrepareDownloadSized(t.Context(), other, "download", "gmail", "x", "application/octet-stream", 0, fetch)
	if err != nil {
		t.Fatal(err)
	}

	waitReady(t, s, m.ID, other)
	third := a

	third.Principal.AgentID = "third"
	if _, err := s.PrepareDownloadSized(t.Context(), third, "download", "gmail", "x", "application/octet-stream", 0, fetch); err == nil {
		t.Fatal("zero-byte global limit bypass")
	}

	if err := s.Release(t.Context(), first, a); err != nil {
		t.Fatal(err)
	}

	if _, err := s.PrepareDownloadSized(t.Context(), a, "download", "gmail", "x", "application/octet-stream", 0, fetch); err != nil {
		t.Fatal("released capacity unavailable", err)
	}
}

func TestStagingQuotaExplainsLimitAndReleaseRestoresCapacity(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		sizes         []int64
		owners        []string
		target        string
		size          int64
		countLimit    bool
	}{
		{"session count", "session active-transfer limit", []int64{1, 1}, []string{"a", "a"}, "a", 1, true},
		{"server count", "server active-transfer limit", []int64{1, 1, 1}, []string{"a", "b", "c"}, "d", 1, true},
		{"session bytes", "session staging-byte limit", []int64{10, 10}, []string{"a", "a"}, "a", 1, false},
		{"server bytes", "server staging-byte limit", []int64{10, 10, 10}, []string{"a", "b", "c"}, "d", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := DefaultLimits()

			limits.MaxFile, limits.MaxOwner, limits.MaxTotal = 10, 20, 30
			if tc.countLimit {
				limits.MaxOwnerActive, limits.MaxActive = 2, 3
			}

			s, err := Open(t.TempDir(), "https://googs.example", limits)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var first Metadata

			for i, size := range tc.sizes {
				a := owner()
				a.Principal.AgentID = tc.owners[i]

				m, innerErr := s.PrepareUpload(t.Context(), a, "drive.upload", "drive", "x", "application/octet-stream", size, hash(nil))
				if innerErr != nil {
					t.Fatal(innerErr)
				}

				if i == 0 {
					first = m
				}
			}
			a := owner()
			a.Principal.AgentID = tc.target
			_, err = s.PrepareUpload(t.Context(), a, "drive.upload", "drive", "x", "application/octet-stream", tc.size, hash(nil))

			public := core.PublicError(err)
			if err == nil || public.Code != "quota_exceeded" || !strings.Contains(public.Error(), tc.message) || !strings.Contains(public.Error(), "files_release_transfer") {
				t.Fatalf("unexpected quota error: %v", err)
			}
			firstOwner := owner()

			firstOwner.Principal.AgentID = tc.owners[0]
			if err := s.Release(t.Context(), first.ID, firstOwner); err != nil {
				t.Fatal(err)
			}

			if _, err := s.PrepareUpload(t.Context(), a, "drive.upload", "drive", "x", "application/octet-stream", tc.size, hash(nil)); err != nil {
				t.Fatalf("release did not restore capacity: %v", err)
			}
		})
	}
}

func TestUploadCompletionQuotaPreservesChunksForRetry(t *testing.T) {
	for _, scope := range []string{"session", "server"} {
		t.Run(scope, func(t *testing.T) {
			limits := DefaultLimits()
			limits.MaxFile, limits.MaxOwner, limits.MaxTotal = 10, 20, 30

			s, err := Open(t.TempDir(), "https://googs.example", limits)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			a := owner()
			data := []byte("0123456789")

			m, err := s.PrepareUpload(t.Context(), a, "drive.upload", "drive", "x", "application/octet-stream", 10, hash(data))
			if err != nil {
				t.Fatal(err)
			}

			index := int64(0)
			if _, innerErr := s.Receive(context.Background(), m.ID, &index, bytes.NewReader(data), verify(a)); innerErr != nil {
				t.Fatal(innerErr)
			}

			other := a
			if scope == "server" {
				other.Principal.AgentID = "other"
				if _, innerErr := s.PrepareUpload(t.Context(), other, "drive.upload", "drive", "x", "application/octet-stream", 10, hash(data)); innerErr != nil {
					t.Fatal(innerErr)
				}
			}

			extra, err := s.PrepareUpload(t.Context(), other, "drive.upload", "drive", "x", "application/octet-stream", 1, hash(nil))
			if err != nil {
				t.Fatal(err)
			}

			if _, innerErr := s.Complete(context.Background(), m.ID, a); innerErr == nil || !strings.Contains(innerErr.Error(), scope+" staging-byte limit") || !strings.Contains(innerErr.Error(), "files_release_transfer") {
				t.Fatalf("unexpected completion error: %v", innerErr)
			}

			if innerErr := s.Release(t.Context(), extra.ID, other); innerErr != nil {
				t.Fatal(innerErr)
			}

			completed, err := s.Complete(context.Background(), m.ID, a)
			if err != nil || completed.SHA256 != hash(data) || completed.Status != "ready" {
				t.Fatalf("completion retry lost upload: %+v, %v", completed, err)
			}
		})
	}
}
