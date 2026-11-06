package transferclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type senderFunc func(context.Context, string, string, string, io.Writer) error

func (f senderFunc) Send(ctx context.Context, method, target, body string, out io.Writer) error {
	return f(ctx, method, target, body, out)
}
func metadata(data []byte, direction string) transfers.Metadata {
	hash := sha256.Sum256(data)
	id := "37e2d322-2fd6-467c-96c7-dc873f92ece4"
	status := "ready"
	if direction == "upload" {
		status = "reserved"
	}
	return transfers.Metadata{ID: id, URL: "https://googs.example/mcp/transfers/" + id + "/content", Size: int64(len(data)), SHA256: hex.EncodeToString(hash[:]), Direction: direction, Status: status, ExpiresAt: time.Now().Add(time.Hour).Unix()}
}
func TestDownloadBinaryAtomicAndResume(t *testing.T) {
	data := []byte{0, 255, 254, 1, 2, 3}
	dir := t.TempDir()
	destination := filepath.Join(dir, "photo.png")
	prefix := filepath.Join(dir, "partial")
	if err := os.WriteFile(prefix, data[:2], 0600); err != nil {
		t.Fatal(err)
	}
	client := Client{Sender: senderFunc(func(_ context.Context, method, target, body string, out io.Writer) error {
		if method != "GET" || !strings.HasSuffix(target, "?offset=2") {
			t.Fatalf("unexpected request %s %s", method, target)
		}
		info, err := os.Stat(body)
		if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
			t.Fatal("GET body was not an empty regular file")
		}
		if _, err = os.Stat(destination); !os.IsNotExist(err) {
			t.Fatal("destination visible before verification")
		}
		_, err = out.Write(data[2:])
		return err
	})}
	if err := client.Download(context.Background(), metadata(data, "download"), destination, prefix); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(destination)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("bytes=%v err=%v", got, err)
	}
	if err = client.Download(context.Background(), metadata(data, "download"), destination, ""); err == nil {
		t.Fatal("existing output overwritten")
	}
}
func TestDownloadRejectsWrongSizeAndHash(t *testing.T) {
	for _, data := range [][]byte{{1, 2}, {9, 9, 9}, {1, 2, 3, 4}} {
		t.Run(string(rune(len(data)+'0')), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "output")
			c := Client{Sender: senderFunc(func(_ context.Context, _, _, _ string, w io.Writer) error { _, err := w.Write(data); return err })}
			if err := c.Download(context.Background(), metadata([]byte{1, 2, 3}, "download"), path, ""); err == nil {
				t.Fatal("corruption accepted")
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("corrupt output published")
			}
		})
	}
}
func TestInterruptedDownloadRetainsResumablePrefix(t *testing.T) {
	dir := t.TempDir()
	data := []byte{1, 2, 3}
	c := Client{Sender: senderFunc(func(_ context.Context, _, _, _ string, w io.Writer) error {
		w.Write(data[:1])
		return errors.New("connection lost")
	})}
	err := c.Download(context.Background(), metadata(data, "download"), filepath.Join(dir, "output"), "")
	if err == nil || !strings.Contains(err.Error(), "--resume-from") {
		t.Fatal(err)
	}
	partials, err := filepath.Glob(filepath.Join(dir, ".googs-download-*"))
	if err != nil || len(partials) != 1 {
		t.Fatal(partials, err)
	}
	got, err := os.ReadFile(partials[0])
	if err != nil || !bytes.Equal(got, data[:1]) {
		t.Fatal(got, err)
	}
}
func TestUploadHashesBeforeSending(t *testing.T) {
	data := []byte{0, 255, 1}
	path := filepath.Join(t.TempDir(), "photo.png")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	called := 0
	c := Client{Sender: senderFunc(func(_ context.Context, method, target, body string, _ io.Writer) error {
		called++
		got, err := os.ReadFile(body)
		if err != nil || !bytes.Equal(got, data) || method != "PUT" || !strings.HasSuffix(target, "/content") {
			t.Fatal("invalid upload", err)
		}
		return nil
	})}
	if err := c.Upload(context.Background(), metadata([]byte{1, 2, 3}, "upload"), path); err == nil || called != 0 {
		t.Fatal("mismatched reservation sent bytes")
	}
	if err := c.Upload(context.Background(), metadata(data, "upload"), path); err != nil || called != 1 {
		t.Fatal(err, called)
	}
}
func TestLargeUploadChunksAndCompletion(t *testing.T) {
	data := bytes.Repeat([]byte{0, 255, 1}, int(transfers.ChunkBytes/3)+7)
	path := filepath.Join(t.TempDir(), "video.mp4")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	c := Client{Sender: senderFunc(func(_ context.Context, method, target, body string, _ io.Writer) error {
		b, err := os.ReadFile(body)
		if err != nil {
			return err
		}
		switch calls {
		case 0:
			if method != "PUT" || !strings.HasSuffix(target, "/chunks/0") || !bytes.Equal(b, data[:transfers.ChunkBytes]) {
				t.Fatal("bad first chunk")
			}
		case 1:
			if method != "PUT" || !strings.HasSuffix(target, "/chunks/1") || !bytes.Equal(b, data[transfers.ChunkBytes:]) {
				t.Fatal("bad final chunk")
			}
		case 2:
			if method != "POST" || !strings.HasSuffix(target, "/complete") || len(b) != 0 {
				t.Fatal("bad completion")
			}
		default:
			t.Fatal("extra request")
		}
		calls++
		return nil
	})}
	if err := c.Upload(context.Background(), metadata(data, "upload"), path); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("got %d requests", calls)
	}
}
func TestRejectInvalidMetadataBeforeHTTP(t *testing.T) {
	for _, mutate := range []func(*transfers.Metadata){
		func(m *transfers.Metadata) { m.URL = "http://googs.example/mcp/transfers/" + m.ID + "/content" },
		func(m *transfers.Metadata) { m.URL += "?offset=3" },
		func(m *transfers.Metadata) { m.ExpiresAt = 1 },
		func(m *transfers.Metadata) { m.Status = "preparing" },
		func(m *transfers.Metadata) { m.SHA256 = "bad" },
	} {
		m := metadata([]byte{1}, "download")
		mutate(&m)
		c := Client{Sender: senderFunc(func(context.Context, string, string, string, io.Writer) error {
			t.Fatal("invalid metadata reached signer")
			return nil
		})}
		if err := c.Download(context.Background(), m, filepath.Join(t.TempDir(), "out"), ""); err == nil {
			t.Fatal("invalid metadata accepted")
		}
	}
}

func TestExplicitOverwritePreservesOldFileUntilVerified(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "verified", true: "corrupt"}[corrupt], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "existing")
			old := []byte("old")
			data := []byte{255, 0, 128}
			if err := os.WriteFile(path, old, 0600); err != nil {
				t.Fatal(err)
			}
			c := Client{Overwrite: true, Sender: senderFunc(func(_ context.Context, _, _, _ string, w io.Writer) error {
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, old) {
					t.Fatal("old file altered before verification")
				}
				b := data
				if corrupt {
					b = []byte{1, 2, 3}
				}
				_, err = w.Write(b)
				return err
			})}
			err := c.Download(context.Background(), metadata(data, "download"), path, "")
			if (err != nil) != corrupt {
				t.Fatal("incorrect outcome", err)
			}
			got, e := os.ReadFile(path)
			want := data
			if corrupt {
				want = old
			}
			if e != nil || !bytes.Equal(got, want) {
				t.Fatalf("output=%v want=%v err=%v", got, want, e)
			}
		})
	}
}
