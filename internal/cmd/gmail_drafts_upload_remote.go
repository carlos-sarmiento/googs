// gmail_drafts_upload_remote.go implements the credentialless client side of
// gmail drafts upload. It reads local attachment files (bounded), builds the
// signed bridge payload, and never touches Google credentials: the bridge
// executes the upload through the account-pinned MCP child.

package cmd

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/app"
)

// remoteDraftUploadRequest is the POST body for operation gmail.drafts.upload.
// It intentionally has no stdin_b64: attachment bytes ride attachment_request.
type remoteDraftUploadRequest struct {
	Operation         string              `json:"operation"`
	Account           string              `json:"account"`
	Argv              []string            `json:"argv"`
	AttachmentRequest *draftUploadRequest `json:"attachment_request"`
}

// runRemoteGmailDraftUpload handles gog-remote gmail drafts upload.
func runRemoteGmailDraftUpload(cmd *GmailDraftsUploadCmd, flags *RootFlags, runtimeIO app.IO) error {
	if flags != nil && flags.ReadOnly {
		return usage("gmail draft uploads are disabled by --readonly")
	}
	account := strings.TrimSpace(flags.Account)
	if account == "" || account == "auto" || strings.Contains(account, "@") {
		return usage("gog-remote requires --account to be a configured bridge alias")
	}
	request, err := buildRemoteDraftUploadRequest(cmd, readUploadLocalFileBounded)
	if err != nil {
		return err
	}
	payload := remoteDraftUploadRequest{
		Operation:         "gmail.drafts.upload",
		Account:           account,
		Argv:              []string{"gmail", "drafts", "upload"},
		AttachmentRequest: request,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("encode remote request failed")
	}
	response, err := callRemoteBridge(body)
	if err != nil {
		return err
	}
	if response.Stdout != "" {
		_, _ = io.WriteString(runtimeIO.Out, response.Stdout)
	}
	if response.Stderr != "" {
		_, _ = io.WriteString(runtimeIO.Err, response.Stderr)
	}
	if response.ExitCode != 0 {
		return &ExitError{Code: response.ExitCode, Err: errors.New("remote GOG command failed")}
	}
	return nil
}

// buildRemoteDraftUploadRequest reads local attachment files and validates the
// full contract client-side so malformed requests fail before any network
// call. Local file contents never appear in error messages.
func buildRemoteDraftUploadRequest(cmd *GmailDraftsUploadCmd, readFile func(string) ([]byte, error)) (*draftUploadRequest, error) {
	request := &draftUploadRequest{
		RequestID:        strings.TrimSpace(cmd.RequestID),
		DraftID:          strings.TrimSpace(cmd.DraftID),
		Mode:             strings.TrimSpace(cmd.Mode),
		ExpectedRevision: strings.TrimSpace(cmd.ExpectedRevision),
	}
	if request.DraftID == "" {
		// Create: all three compose flags must be present (subject/body may
		// be explicitly empty).
		if cmd.To == nil || cmd.Subject == nil || cmd.Body == nil {
			return nil, usage("creating a draft requires --to, --subject, and --body")
		}
		request.To = *cmd.To
		request.Subject = *cmd.Subject
		request.Body = *cmd.Body
	} else if cmd.To != nil || cmd.Subject != nil || cmd.Body != nil {
		return nil, usage("--to, --subject, and --body cannot be used when updating an existing draft")
	}
	paths, err := expandComposeAttachmentPaths(cmd.Attach)
	if err != nil {
		return nil, errors.New("unable to resolve an attachment path")
	}
	if len(paths) > draftUploadMaxFiles {
		return nil, fmt.Errorf("at most %d attachments per request", draftUploadMaxFiles)
	}
	total := 0
	for i, path := range paths {
		data, readErr := readFile(path)
		if readErr != nil {
			return nil, fmt.Errorf("attachment %d: %s", i+1, readErr.Error())
		}
		total += len(data)
		if total > draftUploadMaxAggregateBytes {
			return nil, errors.New("attachments exceed the 10 MiB aggregate limit")
		}
		filename := filepath.Base(path)
		mimeType := uploadLocalMIMEType(path)
		request.Attachments = append(request.Attachments, draftUploadAttachmentInput{
			Filename: filename,
			MIMEType: mimeType,
			DataB64:  base64.StdEncoding.EncodeToString(data),
		})
	}
	if _, _, err = validateDraftUploadRequest(request); err != nil {
		return nil, err
	}
	return request, nil
}

// readUploadLocalFileBounded reads one regular file with a hard size cap via
// a bounded reader. Error messages carry only the basename, never the full
// local path.
func readUploadLocalFileBounded(path string) ([]byte, error) {
	base := filepath.Base(path)
	// Stat before opening: opening a FIFO or device would block before the
	// regular-file check had a chance to reject it.
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("attachment %q is not readable", base)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("attachment %q is not a regular file", base)
	}
	file, err := os.Open(path) //nolint:gosec // user-selected local attachment
	if err != nil {
		return nil, fmt.Errorf("attachment %q is not readable", base)
	}
	defer func() { _ = file.Close() }()
	// Re-check after open so a swap between stat and open cannot slip through.
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return nil, fmt.Errorf("attachment %q is not a regular file", base)
	}
	data, err := io.ReadAll(io.LimitReader(file, draftUploadMaxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("attachment %q is not readable", base)
	}
	if len(data) > draftUploadMaxFileBytes {
		return nil, fmt.Errorf("attachment %q exceeds the 5 MiB per-file limit", base)
	}
	return data, nil
}

func uploadLocalMIMEType(path string) string {
	if detected := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); detected != "" {
		if mediaType, _, err := mime.ParseMediaType(detected); err == nil && validUploadMIMEType(mediaType) {
			return strings.ToLower(mediaType)
		}
	}
	return "application/octet-stream"
}
