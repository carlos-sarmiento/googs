// gmail_attachment_remote.go implements the credentialless client side of
// gmail attachment. The bridge returns the complete attachment bytes inline
// with their sha256 and never writes them to its own filesystem; this client
// verifies the digest and writes the file on the agent machine.

package cmd

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/app"
)

// remoteAttachmentOperation is the bridge operation for attachment downloads.
const remoteAttachmentOperation = "gmail.attachment"

type remoteAttachmentPayload struct {
	Bytes         int64  `json:"bytes"`
	SHA256        string `json:"sha256"`
	Filename      string `json:"filename,omitempty"`
	MimeType      string `json:"mimeType,omitempty"`
	ReportedBytes int64  `json:"reportedBytes,omitempty"`
	ContentBase64 string `json:"contentBase64"`
	Truncated     bool   `json:"truncated,omitempty"`
	Reason        string `json:"reason,omitempty"`
}

// remoteAttachmentArgv is the exact argv shape the bridge accepts. Output
// flags stay local: the bridge rejects any other shape.
func remoteAttachmentArgv(messageID, attachmentID string, indexed bool) []string {
	argv := []string{"gmail", "attachment"}
	if indexed {
		argv = append(argv, "--use-indexed-attachment-ids")
	}
	return append(argv, "--", messageID, attachmentID)
}

// runRemoteGmailAttachment handles gog-remote gmail attachment. defaultDir
// resolves the local attachment directory used when --out is omitted.
func runRemoteGmailAttachment(cmd *GmailAttachmentCmd, flags *RootFlags, runtimeIO app.IO, defaultDir func() (string, error)) error {
	account := strings.TrimSpace(flags.Account)
	if account == "" || account == "auto" || strings.Contains(account, "@") {
		return usage("gog-remote requires --account to be a configured bridge alias")
	}
	messageID := normalizeGmailMessageID(cmd.MessageID)
	attachmentID := strings.TrimSpace(cmd.AttachmentID)
	if messageID == "" || attachmentID == "" {
		return usage("messageId/attachmentId required")
	}
	if cmd.InlineMaxBytes < 0 {
		return usage("--inline-max-bytes must be non-negative")
	}
	if cmd.UseIndexedAttachmentIDs {
		index, err := strconv.Atoi(attachmentID)
		if err != nil || index < 0 {
			return usagef("with --use-indexed-attachment-ids, the attachment argument must be a 0-based index, got %q", attachmentID)
		}
	}
	outPath := strings.TrimSpace(cmd.Output.Path)
	toStdout := outPath == "-"
	if cmd.InlineOnly && (outPath != "" || cmd.Inline) {
		return usage("--inline-only cannot be combined with --out or --inline")
	}
	if toStdout && cmd.Inline {
		return usage("--out - writes raw bytes to stdout and cannot be combined with --inline")
	}
	// Resolve the local destination before any network call so a bad path
	// fails fast.
	dest := ""
	if !toStdout && !cmd.InlineOnly {
		dir := ""
		if outPath == "" {
			resolved, err := defaultDir()
			if err != nil {
				return err
			}
			dir = resolved
		}
		resolved, err := resolveAttachmentDest(messageID, attachmentID, outPath, cmd.Name, dir)
		if err != nil {
			return err
		}
		dest = resolved
	}

	body, err := json.Marshal(remoteRequest{
		Operation: remoteAttachmentOperation,
		Account:   account,
		Argv:      remoteAttachmentArgv(messageID, attachmentID, cmd.UseIndexedAttachmentIDs),
	})
	if err != nil {
		return errors.New("encode remote request failed")
	}
	response, err := callRemoteBridge(body)
	if err != nil {
		return err
	}
	if response.ExitCode != 0 {
		if response.Stdout != "" {
			_, _ = io.WriteString(runtimeIO.Out, response.Stdout)
		}
		if response.Stderr != "" {
			_, _ = io.WriteString(runtimeIO.Err, response.Stderr)
		}
		return &ExitError{Code: response.ExitCode, Err: errors.New("remote GOG command failed")}
	}
	payload, data, err := decodeRemoteAttachment(response.Stdout)
	if err != nil {
		return err
	}
	if payload.ReportedBytes > 0 && payload.ReportedBytes != payload.Bytes {
		_, _ = fmt.Fprintf(runtimeIO.Err, "warning: Gmail reported %d bytes; received %d bytes (sha256 verified)\n", payload.ReportedBytes, payload.Bytes)
	}

	if toStdout {
		_, err = runtimeIO.Out.Write(data)
		return err
	}
	result := map[string]any{"bytes": payload.Bytes, "sha256": payload.SHA256}
	if payload.Filename != "" {
		result["filename"] = payload.Filename
	}
	if payload.MimeType != "" {
		result["mimeType"] = payload.MimeType
	}
	if cmd.InlineOnly {
		result["contentBase64"] = payload.ContentBase64
	} else {
		if err = writeFileAtomic(dest, data); err != nil {
			return fmt.Errorf("write attachment: %w", err)
		}
		result["path"] = dest
		result["cached"] = false
		if cmd.Inline {
			addInlineContent(result, data, cmd.InlineMaxBytes)
		}
	}
	return writeRemoteAttachmentResult(runtimeIO.Out, flags, result)
}

// decodeRemoteAttachment parses the bridge payload and verifies that the
// decoded bytes match the reported length and sha256 exactly.
func decodeRemoteAttachment(stdout string) (*remoteAttachmentPayload, []byte, error) {
	var payload remoteAttachmentPayload
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		return nil, nil, errors.New("decode remote attachment response: invalid JSON")
	}
	if payload.Truncated {
		return nil, nil, fmt.Errorf("remote attachment was not returned: %s", payload.Reason)
	}
	data, err := base64.StdEncoding.Strict().DecodeString(payload.ContentBase64)
	if err != nil {
		return nil, nil, errors.New("remote attachment content is not valid base64")
	}
	sum := sha256.Sum256(data)
	if int64(len(data)) != payload.Bytes || !strings.EqualFold(hex.EncodeToString(sum[:]), payload.SHA256) {
		return nil, nil, fmt.Errorf("remote attachment integrity check failed: received %d bytes, expected %d bytes with sha256 %s", len(data), payload.Bytes, payload.SHA256)
	}
	return &payload, data, nil
}

func writeRemoteAttachmentResult(out io.Writer, flags *RootFlags, result map[string]any) error {
	if flags != nil && flags.JSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(result)
	}
	for _, key := range []string{"path", "cached", "bytes", "sha256", "filename", "mimeType", "contentBase64", "reason"} {
		if v, ok := result[key]; ok {
			if _, err := fmt.Fprintf(out, "%s\t%s\n", key, tsvSafeValue(v)); err != nil {
				return err
			}
		}
	}
	return nil
}
