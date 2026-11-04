// gmail_drafts_upload_mcp.go wires the gmail_draft_upload MCP tool. Unlike
// argv-wrapping tools it executes in process: attachment bytes travel as
// structured tool arguments and never appear on a command line.

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"google.golang.org/api/gmail/v1"
)

// newDraftUploadGmailService resolves the Gmail service for the upload tool.
// It is a variable so tests can substitute a fake transport.
var newDraftUploadGmailService = func(ctx context.Context, flags *RootFlags) (string, *gmail.Service, error) {
	return requireGmailService(ctx, flags)
}

var draftUploadAttachmentItemSchema = map[string]any{
	"type":                 "object",
	"additionalProperties": false,
	"required":             []string{"filename", "mime_type", "data_b64"},
	"properties": map[string]any{
		"filename":  map[string]any{"type": "string", "description": "Safe attachment filename (no path separators)"},
		"mime_type": map[string]any{"type": "string", "description": "MIME type as type/subtype without parameters"},
		"data_b64":  map[string]any{"type": "string", "description": "Canonical padded base64 (RFC4648) attachment bytes"},
	},
}

func mcpGmailDraftUploadTool() mcpToolSpec {
	return mcpToolSpec{
		Name:        "gmail_draft_upload",
		Service:     "gmail",
		Risk:        mcpRiskWrite,
		Description: "Create a draft or upload attachments into an existing draft, preserving raw MIME. Update requires expected_revision = sha256 of the current stored raw draft (see gmail_draft_get format=attachment_metadata). Modes: append (default), replace, clear. Never sends.",
		Options: []mcp.ToolOption{
			mcp.WithString("request_id", mcp.Description("UUIDv4 idempotency key for this upload request"), mcp.Required()),
			mcp.WithString("draft_id", mcp.Description("Existing draft ID. Omit to create a new draft")),
			mcp.WithString("mode", mcp.Description("Attachment mode"), mcp.Enum("append", "replace", "clear")),
			mcp.WithString("expected_revision", mcp.Description("Required for update: 64-char lowercase sha256 of the current stored raw RFC822 draft")),
			mcp.WithString("to", mcp.Description("Create only: To recipients (comma-separated); required on create, forbidden on update")),
			mcp.WithString("subject", mcp.Description("Create only: draft subject (may be empty); required on create, forbidden on update")),
			mcp.WithString("body", mcp.Description("Create only: plain text body (may be empty); required on create, forbidden on update")),
			mcp.WithArray("attachments",
				mcp.Description("Attachments to add (mode append/replace); omit with clear"),
				mcp.MaxItems(draftUploadMaxFiles),
				mcp.Items(draftUploadAttachmentItemSchema),
			),
		},
		BuildArgs: nil,
		Direct:    runMCPGmailDraftUpload,
	}
}

// runMCPGmailDraftUpload is the direct in-process handler for
// gmail_draft_upload. The bridge reads exactly one TextContent block whose
// JSON is the top-level upload metadata, so success results carry no command
// envelope and no nested stdout object.
func runMCPGmailDraftUpload(runCtx context.Context, req mcp.CallToolRequest, flags *RootFlags, timeout time.Duration) (*mcp.CallToolResult, error) {
	var uploadReq draftUploadRequest
	if err := decodeDraftUploadArgs(req, &uploadReq); err != nil {
		return mcp.NewToolResultError("invalid gmail_draft_upload arguments"), nil
	}
	ctx, cancel := context.WithTimeout(runCtx, timeout)
	defer cancel()
	account, svc, err := newDraftUploadGmailService(ctx, flags)
	if err != nil {
		return mcp.NewToolResultError("gmail service unavailable"), nil
	}
	result, err := runGmailDraftUpload(ctx, svc, account, &uploadReq)
	if err != nil {
		return mcp.NewToolResultError(genericDraftUploadError(err)), nil
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return mcp.NewToolResultError("draft upload result encoding failed"), nil
	}
	var metadata any
	if err = json.Unmarshal(payload, &metadata); err != nil {
		return mcp.NewToolResultError("draft upload result encoding failed"), nil
	}
	return mcp.NewToolResultStructured(metadata, string(payload)), nil
}

// decodeDraftUploadArgs converts MCP tool arguments into the typed request
// without ever materializing argv. Unknown fields are rejected, and the
// create/update key-presence contract mirrors the bridge: create requires
// to/subject/body to be present (empty strings allowed) and forbids
// expected_revision; update forbids to/subject/body entirely.
func decodeDraftUploadArgs(req mcp.CallToolRequest, out *draftUploadRequest) error {
	args := req.GetArguments()
	if args == nil {
		return errors.New("missing arguments")
	}
	draftID, _ := args["draft_id"].(string)
	if strings.TrimSpace(draftID) == "" {
		for _, key := range []string{"to", "subject", "body"} {
			if _, present := args[key]; !present {
				return fmt.Errorf("%s is required when creating a draft", key)
			}
		}
		if _, present := args["expected_revision"]; present {
			return errors.New("expected_revision is only valid when updating an existing draft")
		}
	} else {
		for _, key := range []string{"to", "subject", "body"} {
			if _, present := args[key]; present {
				return fmt.Errorf("%s cannot be changed by the attachment upload", key)
			}
		}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(out); err != nil {
		return err
	}
	return nil
}

// genericDraftUploadError maps internal failures to safe messages. All errors
// produced by runGmailDraftUpload are already generic (no MIME bytes, paths,
// or API details); the switch only guarantees that contract for the known
// sentinel errors.
func genericDraftUploadError(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errUploadRevisionMismatch),
		errors.Is(err, errUploadMalformed),
		errors.Is(err, errUploadEmptyResult):
		return err.Error()
	}
	message := err.Error()
	if message == "" {
		return "draft upload failed"
	}
	return message
}
