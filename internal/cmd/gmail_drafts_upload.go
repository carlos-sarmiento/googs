// gmail_drafts_upload.go implements the draft attachment upload contract shared
// by the MCP gmail_draft_upload tool and the credentialless CLI bridge
// operation gmail.drafts.upload. All draft content stays raw RFC822 end to end;
// no temporary files, no server paths, and no send endpoints are ever used.

package cmd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/googleapi"
	"github.com/carlos-sarmiento/googs/internal/mailmime"
)

const (
	draftUploadModeAppend  = "append"
	draftUploadModeReplace = "replace"
	draftUploadModeClear   = "clear"

	draftUploadMaxFileBytes      = 5 << 20
	draftUploadMaxAggregateBytes = 10 << 20
	draftUploadMaxFiles          = 16
	draftUploadMaxMIMEBytes      = 16 << 20
	draftUploadMaxFilenameBytes  = 255
)

var draftUploadRequestIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

var errUploadRevisionMismatch = errors.New("draft revision mismatch: the draft changed since it was read; fetch it again and retry")

// draftUploadAttachmentInput is one uploaded attachment in the request payload.
type draftUploadAttachmentInput struct {
	Filename string `json:"filename"`
	MIMEType string `json:"mime_type"`
	DataB64  string `json:"data_b64"`
}

// draftUploadRequest is the shared create/update attachment upload contract.
type draftUploadRequest struct {
	RequestID        string                       `json:"request_id"`
	DraftID          string                       `json:"draft_id,omitempty"`
	Mode             string                       `json:"mode,omitempty"`
	ExpectedRevision string                       `json:"expected_revision,omitempty"`
	To               string                       `json:"to,omitempty"`
	Subject          string                       `json:"subject,omitempty"`
	Body             string                       `json:"body,omitempty"`
	Attachments      []draftUploadAttachmentInput `json:"attachments,omitempty"`
}

// draftUploadAttachmentResult describes one stored attachment without content.
type draftUploadAttachmentResult struct {
	Filename string `json:"filename"`
	MIMEType string `json:"mime_type"`
	Size     int    `json:"size"`
	SHA256   string `json:"sha256"`
}

// draftUploadResult is the success payload. Revision is always the SHA256 of
// the actual stored raw RFC822 bytes as returned by Gmail after the write.
type draftUploadResult struct {
	DraftID         string                        `json:"draft_id"`
	Revision        string                        `json:"revision"`
	Mode            string                        `json:"mode"`
	AttachmentCount int                           `json:"attachment_count"`
	TotalBytes      int                           `json:"total_bytes"`
	Attachments     []draftUploadAttachmentResult `json:"attachments"`
}

// MarshalJSON enforces the bridge wire contract: a create request always
// includes the to/subject/body keys (subject and body may be empty strings),
// while an update request omits them entirely. Attachments is always an array.
func (r *draftUploadRequest) MarshalJSON() ([]byte, error) {
	payload := map[string]any{
		"request_id": r.RequestID,
		"mode":       r.Mode,
	}
	if strings.TrimSpace(r.DraftID) == "" {
		payload["to"] = r.To
		payload["subject"] = r.Subject
		payload["body"] = r.Body
	} else {
		payload["draft_id"] = r.DraftID
		payload["expected_revision"] = r.ExpectedRevision
	}
	if r.Attachments == nil {
		payload["attachments"] = []draftUploadAttachmentInput{}
	} else {
		payload["attachments"] = r.Attachments
	}
	return json.Marshal(payload)
}

type preparedUploadAttachment struct {
	filename string
	mimeType string
	data     []byte
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// validUploadFilename accepts safe UTF-8 basenames (for example café.png) and
// rejects control characters, path separators, and dot-traversal. The 255
// limit counts characters, matching the bridge validator.
func validUploadFilename(name string) bool {
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > draftUploadMaxFilenameBytes {
		return false
	}
	if name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return false
		}
	}
	return true
}

// RFC 2045 token characters, type/subtype, no parameters; the bridge
// applies the same set plus {} and a 255-character bound.
var draftUploadMIMETypePattern = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_\x60|~{}-]+/[A-Za-z0-9!#$%&'*+.^_\x60|~{}-]+$")

func validUploadMIMEType(value string) bool {
	return len(value) <= 255 && draftUploadMIMETypePattern.MatchString(value)
}

func decodeUploadBase64(value string) ([]byte, error) {
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil {
		return nil, errors.New("attachment data is not valid base64")
	}
	// Canonical padded RFC4648 only: re-encoding must round-trip exactly.
	if base64.StdEncoding.EncodeToString(decoded) != value {
		return nil, errors.New("attachment data must be canonical padded base64")
	}
	return decoded, nil
}

// validateDraftUploadRequest validates the contract and decodes attachments.
// Error messages are deliberately generic and never echo content or paths.
func validateDraftUploadRequest(req *draftUploadRequest) (string, []preparedUploadAttachment, error) {
	if req == nil {
		return "", nil, errors.New("request is required")
	}
	if !draftUploadRequestIDPattern.MatchString(strings.TrimSpace(req.RequestID)) {
		return "", nil, errors.New("request_id must be a UUID")
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = draftUploadModeAppend
	}
	switch mode {
	case draftUploadModeAppend, draftUploadModeReplace, draftUploadModeClear:
	default:
		return "", nil, errors.New("mode must be append, replace, or clear")
	}
	create := strings.TrimSpace(req.DraftID) == ""
	if create {
		if strings.TrimSpace(req.ExpectedRevision) != "" {
			return "", nil, errors.New("expected_revision is only valid when updating an existing draft")
		}
		// The bridge requires to/subject/body to be present but permits
		// subject and body to be empty strings; only to must name someone.
		if strings.TrimSpace(req.To) == "" {
			return "", nil, errors.New("to is required when creating a draft")
		}
		if err := validateComposeHeaderInputs(req.To, "", "", "", req.Subject, ""); err != nil {
			return "", nil, errors.New("to or subject contains invalid header content")
		}
	} else {
		if strings.TrimSpace(req.To) != "" || strings.TrimSpace(req.Subject) != "" || req.Body != "" {
			return "", nil, errors.New("to, subject, and body cannot be changed by the attachment upload; use the draft update command instead")
		}
		if !validUploadRevision(req.ExpectedRevision) {
			return "", nil, errors.New("expected_revision must be the 64-character lowercase SHA256 of the current stored draft")
		}
	}
	if len(req.Attachments) > draftUploadMaxFiles {
		return "", nil, fmt.Errorf("at most %d attachments per request", draftUploadMaxFiles)
	}
	seen := make(map[string]struct{}, len(req.Attachments))
	prepared := make([]preparedUploadAttachment, 0, len(req.Attachments))
	total := 0
	for i := range req.Attachments {
		att := req.Attachments[i]
		if !validUploadFilename(att.Filename) {
			return "", nil, fmt.Errorf("attachment %d has an unsafe filename", i+1)
		}
		if _, dup := seen[att.Filename]; dup {
			return "", nil, fmt.Errorf("attachment %d repeats a filename already present in this request", i+1)
		}
		seen[att.Filename] = struct{}{}
		if !validUploadMIMEType(att.MIMEType) {
			return "", nil, fmt.Errorf("attachment %d has an invalid MIME type", i+1)
		}
		data, err := decodeUploadBase64(att.DataB64)
		if err != nil {
			return "", nil, fmt.Errorf("attachment %d: %s", i+1, err.Error())
		}
		if len(data) > draftUploadMaxFileBytes {
			return "", nil, fmt.Errorf("attachment %d exceeds the 5 MiB per-file limit", i+1)
		}
		total += len(data)
		if total > draftUploadMaxAggregateBytes {
			return "", nil, errors.New("attachments exceed the 10 MiB aggregate limit")
		}
		prepared = append(prepared, preparedUploadAttachment{
			filename: att.Filename,
			mimeType: strings.ToLower(att.MIMEType),
			data:     data,
		})
	}
	return mode, prepared, nil
}

func validUploadRevision(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// enforceUploadAttachmentLimits checks the FINAL combined attachment set of a
// fully assembled message (existing + new) against the bridge limits. It runs
// before any write so an oversized existing attachment can never be mutated
// and then reported as an ambiguous failure.
func enforceUploadAttachmentLimits(raw []byte) error {
	metadata, err := collectUploadAttachmentMetadata(raw)
	if err != nil {
		return errors.New("the resulting message could not be verified")
	}
	if len(metadata) > draftUploadMaxFiles {
		return errors.New("the resulting draft would exceed the 16 attachment limit")
	}
	total := 0
	for _, att := range metadata {
		if att.Size > draftUploadMaxFileBytes {
			return errors.New("the resulting draft contains an attachment over the 5 MiB per-file limit")
		}
		total += att.Size
		if total > draftUploadMaxAggregateBytes {
			return errors.New("the resulting draft attachments exceed the 10 MiB aggregate limit")
		}
	}
	return nil
}

// decodeDraftUploadRaw accepts Gmail's raw draft encoding, which is base64url
// in either unpadded or padded form. Standard-alphabet input, misplaced or
// broken padding, nonzero trailing pad bits, embedded CR/LF or other
// whitespace, and truncated data are all rejected: Go's decoder skips CR/LF
// and ignores pad bits by default, so both are guarded explicitly.
func decodeDraftUploadRaw(encoded string) ([]byte, error) {
	if strings.ContainsAny(encoded, "\r\n") {
		return nil, errors.New("invalid raw encoding")
	}
	if strings.Contains(encoded, "=") {
		return base64.URLEncoding.Strict().DecodeString(encoded)
	}
	return base64.RawURLEncoding.Strict().DecodeString(encoded)
}

// fetchDraftUploadRaw returns the decoded stored raw RFC822 bytes and thread ID
// for a draft. Content bytes never appear in errors.
func fetchDraftUploadRaw(ctx context.Context, svc *gmail.Service, draftID string) ([]byte, string, error) {
	draft, err := svc.Users.Drafts.Get("me", draftID).Format("raw").Context(ctx).Do()
	if err != nil {
		return nil, "", errors.New("unable to read the current draft")
	}
	if draft == nil || draft.Message == nil || draft.Message.Raw == "" {
		return nil, "", errors.New("the current draft has no raw content")
	}
	raw, err := decodeDraftUploadRaw(draft.Message.Raw)
	if err != nil {
		return nil, "", errors.New("the current draft content is not decodable")
	}
	return raw, draft.Message.ThreadId, nil
}

// verifyStoredUploadDraft hashes and parses the stored message, returning the
// revision and attachment metadata derived from the actual stored bytes.
func verifyStoredUploadDraft(raw []byte) (string, []draftUploadAttachmentResult, error) {
	revision := sha256Hex(raw)
	metadata, err := collectUploadAttachmentMetadata(raw)
	if err != nil {
		return "", nil, errors.New("the stored draft could not be verified")
	}
	if metadata == nil {
		metadata = []draftUploadAttachmentResult{}
	}
	return revision, metadata, nil
}

func buildUploadResult(draftID, mode, revision string, metadata []draftUploadAttachmentResult) *draftUploadResult {
	total := 0
	for _, att := range metadata {
		total += att.Size
	}
	return &draftUploadResult{
		DraftID:         draftID,
		Revision:        revision,
		Mode:            mode,
		AttachmentCount: len(metadata),
		TotalBytes:      total,
		Attachments:     metadata,
	}
}

// resolveUploadFrom picks the From address for a newly created draft using the
// account's default send-as identity, mirroring compose behavior.
func resolveUploadFrom(ctx context.Context, svc *gmail.Service, account string) (string, error) {
	account = strings.TrimSpace(account)
	if account == "" {
		return "", errors.New("unable to resolve the draft sender")
	}
	sendAs, err := svc.Users.Settings.SendAs.List("me").Context(ctx).Do()
	if err != nil {
		// The settings list needs a scope the caller may not hold (for
		// example gmail.settings.basic). Fall back to the authenticated
		// account itself, matching the compose path; no caller-supplied
		// alias is ever accepted here.
		return account, nil //nolint:nilerr // intentional fallback to the authenticated account when send-as listing is not permitted.
	}
	for _, identity := range sendAs.SendAs {
		if identity != nil && identity.IsDefault && strings.TrimSpace(identity.SendAsEmail) != "" {
			return strings.TrimSpace(identity.SendAsEmail), nil
		}
	}
	return account, nil
}

// runGmailDraftUpload executes the validated upload against the Gmail drafts
// API. It never calls send endpoints and never writes temporary files.
func runGmailDraftUpload(ctx context.Context, svc *gmail.Service, account string, req *draftUploadRequest) (*draftUploadResult, error) {
	mode, prepared, err := validateDraftUploadRequest(req)
	if err != nil {
		return nil, err
	}
	if googleapi.ReadOnly(ctx) {
		return nil, fmt.Errorf("%w: Gmail draft mutations are disabled", googleapi.ErrReadOnly)
	}
	if strings.TrimSpace(req.DraftID) == "" {
		return createGmailDraftUpload(ctx, svc, account, mode, prepared, req)
	}
	return updateGmailDraftUpload(ctx, svc, strings.TrimSpace(req.DraftID), mode, prepared, req)
}

func createGmailDraftUpload(ctx context.Context, svc *gmail.Service, account, mode string, prepared []preparedUploadAttachment, req *draftUploadRequest) (*draftUploadResult, error) {
	from, err := resolveUploadFrom(ctx, svc, account)
	if err != nil {
		return nil, err
	}
	attachments := make([]mailmime.Attachment, 0, len(prepared))
	for _, att := range prepared {
		attachments = append(attachments, mailmime.Attachment{
			Filename: att.filename,
			MIMEType: att.mimeType,
			Data:     att.data,
			DataSet:  true,
		})
	}
	location, locErr := mailDateLocation(ctx, io.Discard)
	if locErr != nil || location == nil {
		location = time.Local
	}
	raw, err := mailmime.BuildRFC822(mailmime.Options{
		From:        from,
		To:          splitCSV(req.To),
		Subject:     strings.TrimSpace(req.Subject),
		Body:        req.Body,
		Attachments: attachments,
	}, mailmime.Config{
		Now:          time.Now,
		DateLocation: location,
		Random:       rand.Reader,
	})
	if err != nil {
		return nil, errors.New("unable to compose the draft message")
	}
	if len(raw) > draftUploadMaxMIMEBytes {
		return nil, errors.New("the resulting message exceeds the 16 MiB limit")
	}
	if err = enforceUploadAttachmentLimits(raw); err != nil {
		return nil, err
	}
	draft, err := svc.Users.Drafts.Create("me", &gmail.Draft{
		Message: &gmail.Message{Raw: base64.RawURLEncoding.EncodeToString(raw)},
	}).Context(ctx).Do()
	if err != nil {
		return nil, errors.New("unable to create the draft")
	}
	if draft == nil || strings.TrimSpace(draft.Id) == "" {
		return nil, errors.New("the draft create response was incomplete")
	}
	// Hash the actual stored bytes, not the outgoing payload: Gmail may
	// normalize the message while storing it.
	storedRaw, _, err := fetchDraftUploadRaw(ctx, svc, draft.Id)
	if err != nil {
		return nil, errors.New("the draft was created but could not be verified; fetch it before retrying")
	}
	revision, metadata, err := verifyStoredUploadDraft(storedRaw)
	if err != nil {
		return nil, err
	}
	return buildUploadResult(draft.Id, mode, revision, metadata), nil
}

func updateGmailDraftUpload(ctx context.Context, svc *gmail.Service, draftID, mode string, prepared []preparedUploadAttachment, req *draftUploadRequest) (*draftUploadResult, error) {
	currentRaw, threadID, err := fetchDraftUploadRaw(ctx, svc, draftID)
	if err != nil {
		return nil, err
	}
	if sha256Hex(currentRaw) != strings.ToLower(strings.TrimSpace(req.ExpectedRevision)) {
		return nil, errUploadRevisionMismatch
	}
	eol := "\r\n"
	if !strings.Contains(string(currentRaw[:min(len(currentRaw), 4096)]), "\r\n") {
		eol = "\n"
	}
	newParts := make([][]byte, 0, len(prepared))
	for _, att := range prepared {
		newParts = append(newParts, buildUploadAttachmentPart(eol, att.filename, att.mimeType, att.data))
	}
	newRaw, changed, err := transformDraftUploadMIME(currentRaw, mode, newParts)
	if err != nil {
		return nil, err
	}
	if !changed {
		// Nothing to do (for example clear on a draft without attachments);
		// report the current stored state without a write.
		revision, metadata, verifyErr := verifyStoredUploadDraft(currentRaw)
		if verifyErr != nil {
			return nil, verifyErr
		}
		return buildUploadResult(draftID, mode, revision, metadata), nil
	}
	// Enforce the final combined attachment limits before the write: an
	// oversized existing attachment must be rejected, never mutated first.
	if err = enforceUploadAttachmentLimits(newRaw); err != nil {
		return nil, err
	}
	if len(newRaw) > draftUploadMaxMIMEBytes {
		return nil, errors.New("the resulting message exceeds the 16 MiB limit")
	}
	// Self-check the transformed message before sending it anywhere.
	budget := draftUploadMaxParts
	if _, err = parseUploadMimeNode(newRaw, 0, &budget); err != nil {
		return nil, errors.New("internal error: transformed message failed verification")
	}
	message := &gmail.Message{Raw: base64.RawURLEncoding.EncodeToString(newRaw)}
	if strings.TrimSpace(threadID) != "" {
		message.ThreadId = threadID
	}
	if _, err = svc.Users.Drafts.Update("me", draftID, &gmail.Draft{Message: message}).Context(ctx).Do(); err != nil {
		return nil, errors.New("unable to update the draft")
	}
	// The revision must describe the actual stored bytes because Gmail can
	// normalize the message. A failed read here leaves the retry decision to
	// the caller's idempotency layer.
	storedRaw, _, err := fetchDraftUploadRaw(ctx, svc, draftID)
	if err != nil {
		return nil, errors.New("the draft was updated but could not be verified; fetch it before retrying")
	}
	revision, metadata, err := verifyStoredUploadDraft(storedRaw)
	if err != nil {
		return nil, err
	}
	return buildUploadResult(draftID, mode, revision, metadata), nil
}

// draftUploadMetadataReport is the read-only gmail drafts get
// --attachment-metadata payload.
type draftUploadMetadataReport struct {
	DraftID         string                        `json:"draft_id"`
	Revision        string                        `json:"revision"`
	AttachmentCount int                           `json:"attachment_count"`
	TotalBytes      int                           `json:"total_bytes"`
	Attachments     []draftUploadAttachmentResult `json:"attachments"`
}

func fetchDraftUploadMetadataReport(ctx context.Context, svc *gmail.Service, draftID string) (*draftUploadMetadataReport, error) {
	raw, _, err := fetchDraftUploadRaw(ctx, svc, draftID)
	if err != nil {
		return nil, err
	}
	revision, metadata, err := verifyStoredUploadDraft(raw)
	if err != nil {
		return nil, err
	}
	result := buildUploadResult(draftID, "", revision, metadata)
	return &draftUploadMetadataReport{
		DraftID:         result.DraftID,
		Revision:        result.Revision,
		AttachmentCount: result.AttachmentCount,
		TotalBytes:      result.TotalBytes,
		Attachments:     result.Attachments,
	}, nil
}
