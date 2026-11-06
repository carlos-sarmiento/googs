// Package transferclient implements the credentialless local file companion.
// It is never imported by the MCP server; only this client invokes nebartva-http.
package transferclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/transfers"
	"github.com/google/uuid"
)

type Sender interface {
	Send(context.Context, string, string, string, io.Writer) error
}
type Helper struct {
	Path   string
	Stderr io.Writer
}

func (h Helper) Send(ctx context.Context, method, target, body string, out io.Writer) error {
	path := h.Path
	if path == "" {
		path = "nebartva-http"
	}
	cmd := exec.CommandContext(ctx, path, "--service", "googs", "--url", target, "--method", method, "--body-file", body, "--content-type", "application/octet-stream")
	cmd.Stdout, cmd.Stderr = out, h.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Nebartva file request failed: %w", err)
	}
	return nil
}

type Client struct {
	Sender Sender
	// Overwrite permits atomic replacement only after a verified download.
	Overwrite bool
}

func validate(m transfers.Metadata, direction string) error {
	u, err := url.Parse(m.URL)
	id, idErr := uuid.Parse(m.ID)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" || idErr != nil || id.String() != m.ID || u.Path != "/mcp/transfers/"+m.ID+"/content" {
		return errors.New("invalid transfer URL or identifier")
	}
	digest, err := hex.DecodeString(m.SHA256)
	if err != nil || len(digest) != sha256.Size || strings.ToLower(m.SHA256) != m.SHA256 || m.Size < 0 || m.ExpiresAt <= time.Now().Unix() || m.Direction != direction {
		return errors.New("invalid or expired transfer metadata")
	}
	if direction == "download" && m.Status != "ready" {
		return errors.New("download is not ready; poll files_transfer_status first")
	}
	if direction == "upload" && (m.Size == 0 || m.Status != "reserved" && m.Status != "ready") {
		return errors.New("upload is not available")
	}
	return nil
}
func regular(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("input must be a regular file")
	}
	return f, nil
}

type boundedWriter struct {
	dst       io.Writer
	remaining int64
}

func (w *boundedWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > w.remaining {
		return 0, errors.New("download exceeds advertised size")
	}
	n, err := w.dst.Write(b)
	w.remaining -= int64(n)
	return n, err
}

// Download refuses existing destinations unless Overwrite is explicit. A failed request retains a
// private partial file, whose path can be passed as resumeFrom on the next call.
func (c Client) Download(ctx context.Context, m transfers.Metadata, destination, resumeFrom string) error {
	if err := validate(m, "download"); err != nil {
		return err
	}
	if c.Sender == nil {
		return errors.New("HTTP signer is required")
	}
	if _, err := os.Lstat(destination); err == nil && !c.Overwrite {
		return errors.New("destination already exists")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(destination), ".googs-download-*")
	if err != nil {
		return err
	}
	defer out.Close()
	keep := false
	defer func() {
		if !keep {
			os.Remove(out.Name())
		}
	}()
	hash := sha256.New()
	sink := &boundedWriter{dst: io.MultiWriter(out, hash), remaining: m.Size}
	if resumeFrom != "" {
		prefix, err := regular(resumeFrom)
		if err != nil {
			return err
		}
		_, err = io.Copy(sink, prefix)
		prefix.Close()
		if err != nil {
			return err
		}
	}
	offset := m.Size - sink.remaining
	body, err := os.CreateTemp("", "googs-empty-*")
	if err != nil {
		return err
	}
	body.Close()
	defer os.Remove(body.Name())
	target := m.URL
	if offset > 0 {
		target += "?offset=" + strconv.FormatInt(offset, 10)
	}
	if sink.remaining > 0 || m.Size == 0 {
		if err = c.Sender.Send(ctx, "GET", target, body.Name(), sink); err != nil {
			if syncErr := out.Sync(); syncErr != nil {
				return syncErr
			}
			keep = true
			return fmt.Errorf("%w; partial file retained at %s (use --resume-from)", err, out.Name())
		}
	}
	if sink.remaining != 0 || hex.EncodeToString(hash.Sum(nil)) != m.SHA256 {
		return errors.New("download size or SHA-256 mismatch; destination was not created")
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	// A hard link atomically creates the destination without replacing an existing
	// file, even if another process created it during the transfer.
	if c.Overwrite {
		err = os.Rename(out.Name(), destination)
	} else {
		err = os.Link(out.Name(), destination)
	}
	if err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// Upload snapshots and hashes the source before sending any bytes, then uses
// repeatable numbered chunks. Re-running safely replays identical chunks.
func (c Client) Upload(ctx context.Context, m transfers.Metadata, source string) error {
	if err := validate(m, "upload"); err != nil {
		return err
	}
	if c.Sender == nil {
		return errors.New("HTTP signer is required")
	}
	in, err := regular(source)
	if err != nil {
		return err
	}
	defer in.Close()
	snapshot, err := os.CreateTemp("", "googs-upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(snapshot.Name())
	defer snapshot.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(snapshot, hash), io.LimitReader(in, m.Size+1))
	if err != nil {
		return err
	}
	if n != m.Size || hex.EncodeToString(hash.Sum(nil)) != m.SHA256 {
		return errors.New("upload size or SHA-256 does not match reservation")
	}
	if _, err = snapshot.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if m.Size <= transfers.ChunkBytes {
		return c.Sender.Send(ctx, "PUT", m.URL, snapshot.Name(), io.Discard)
	}
	base := strings.TrimSuffix(m.URL, "/content")
	for index, remaining := int64(0), m.Size; remaining > 0; index++ {
		chunk, err := os.CreateTemp("", "googs-chunk-*")
		if err != nil {
			return err
		}
		size := min(remaining, transfers.ChunkBytes)
		_, copyErr := io.CopyN(chunk, snapshot, size)
		closeErr := chunk.Close()
		if copyErr == nil && closeErr == nil {
			err = c.Sender.Send(ctx, "PUT", base+"/chunks/"+strconv.FormatInt(index, 10), chunk.Name(), io.Discard)
		} else {
			err = errors.Join(copyErr, closeErr)
		}
		os.Remove(chunk.Name())
		if err != nil {
			return err
		}
		remaining -= size
	}
	empty, err := os.CreateTemp("", "googs-empty-*")
	if err != nil {
		return err
	}
	empty.Close()
	defer os.Remove(empty.Name())
	return c.Sender.Send(ctx, "POST", base+"/complete", empty.Name(), io.Discard)
}
