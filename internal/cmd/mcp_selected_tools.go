package cmd

import (
	"strconv"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
)

func mcpGmailAttachmentTool() mcpToolSpec {
	return mcpToolSpec{
		Name: "gmail_download_attachment", Service: "gmail", Risk: mcpRiskRead,
		Description: "Return one Gmail attachment's complete bytes base64-encoded inline (contentBase64) with bytes and sha256. Nothing is saved on the server. Attachments larger than max_bytes fail with truncated=true and size metadata instead of partial content; use gog-remote gmail attachment --out <local path> for large files.",
		Options: []mcp.ToolOption{
			mcp.WithString("message_id", mcp.Description("Gmail message ID"), mcp.Required()),
			mcp.WithString("attachment_id", mcp.Description("Attachment ID"), mcp.Required()),
			mcp.WithInteger("max_bytes", mcp.Description("Maximum decoded attachment bytes to inline"), mcp.DefaultNumber(mcpAttachmentDefaultBytes), mcp.Min(1), mcp.Max(mcpAttachmentMaxBytes)),
		},
		OutputBytes: func(req mcp.CallToolRequest) int {
			return mcpAttachmentOutputBytes(mcpAttachmentLimit(req))
		},
		FailOnTruncation: true,
		BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
			messageID, err := requireMCPString(req, "message_id")
			if err != nil {
				return nil, err
			}
			attachmentID, err := requireMCPString(req, "attachment_id")
			if err != nil {
				return nil, err
			}
			return []string{"gmail", "attachment", "--inline-only", "--inline-max-bytes", strconv.Itoa(mcpAttachmentLimit(req)), "--", messageID, attachmentID}, nil
		},
	}
}

const (
	mcpAttachmentDefaultBytes = 3 * 1024 * 1024
	mcpAttachmentMaxBytes     = 16 * 1024 * 1024
	// mcpAttachmentEnvelopeBytes covers the JSON keys, metadata, and
	// untrusted-content wrapping around contentBase64.
	mcpAttachmentEnvelopeBytes = 64 * 1024
)

func mcpAttachmentLimit(req mcp.CallToolRequest) int {
	return clampMCPInt(req.GetInt("max_bytes", mcpAttachmentDefaultBytes), 1, mcpAttachmentMaxBytes)
}

// mcpAttachmentOutputBytes is the stdout needed to return maxBytes decoded
// bytes as standard base64 inside the JSON envelope.
func mcpAttachmentOutputBytes(maxBytes int) int {
	return 4*((maxBytes+2)/3) + mcpAttachmentEnvelopeBytes
}

func mcpGmailDraftCreateTool() mcpToolSpec {
	return mcpToolSpec{
		Name: "gmail_draft_create", Service: "gmail", Risk: mcpRiskWrite,
		Description: "Create a Gmail draft from typed recipients, subject, and body fields.",
		Options: []mcp.ToolOption{
			mcp.WithString("to", mcp.Description("Recipients, comma-separated")),
			mcp.WithString("cc", mcp.Description("CC recipients, comma-separated")),
			mcp.WithString("bcc", mcp.Description("BCC recipients, comma-separated")),
			mcp.WithString("subject", mcp.Description("Message subject"), mcp.Required()),
			mcp.WithString("body", mcp.Description("Plain-text body")),
			mcp.WithString("body_html", mcp.Description("HTML body")),
			mcp.WithString("reply_to", mcp.Description("Reply-To header address")),
			mcp.WithString("reply_to_message_id", mcp.Description("Original Gmail message ID")),
			mcp.WithString("thread_id", mcp.Description("Gmail thread ID")),
		},
		BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
			subject, err := requireMCPString(req, "subject")
			if err != nil {
				return nil, err
			}
			args := []string{"gmail", "drafts", "create", "--subject", subject}
			args = appendMCPStringFlags(req, args, map[string]string{"to": "--to", "cc": "--cc", "bcc": "--bcc", "body": "--body", "body_html": "--body-html", "reply_to": "--reply-to", "reply_to_message_id": "--reply-to-message-id", "thread_id": "--thread-id"})
			if strings.TrimSpace(req.GetString("body", "")) == "" && strings.TrimSpace(req.GetString("body_html", "")) == "" {
				return nil, usage("body or body_html is required")
			}
			return args, nil
		},
	}
}

func mcpGmailDraftDeleteTool() mcpToolSpec {
	return mcpRequiredIDTool("gmail_draft_delete", "gmail", mcpRiskWrite, "Permanently delete one Gmail draft.", []string{"gmail", "drafts", "delete"}, "draft_id", "Draft ID")
}

func mcpGmailDraftSendTool() mcpToolSpec {
	return mcpRequiredIDTool("gmail_draft_send", "gmail", mcpRiskWrite, "Send one existing Gmail draft.", []string{"gmail", "drafts", "send"}, "draft_id", "Draft ID")
}

func mcpContactsGetTool() mcpToolSpec {
	return mcpRequiredIDTool("contacts_get", "contacts", mcpRiskRead, "Get one Google contact by resource name or email.", []string{"contacts", "get"}, "resource_name", "Resource name (people/...) or email")
}

func mcpGmailDraftGetTool() mcpToolSpec {
	return mcpToolSpec{Name: "gmail_draft_get", Service: "gmail", Risk: mcpRiskRead, Description: "Get one Gmail draft by ID.", Options: []mcp.ToolOption{mcp.WithString("draft_id", mcp.Required(), mcp.Description("Draft ID")), mcp.WithString("format", mcp.Description("Draft format; attachment_metadata returns the content revision and attachment metadata only"), mcp.Enum("full", "raw", "attachment_metadata"), mcp.DefaultString("full"))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		id, err := requireMCPString(req, "draft_id")
		if err != nil {
			return nil, err
		}
		if req.GetString("format", "full") == "attachment_metadata" {
			return []string{"gmail", "drafts", "get", "--attachment-metadata", "--", id}, nil
		}
		return []string{"gmail", "drafts", "get", "--format", req.GetString("format", "full"), "--", id}, nil
	}}
}

func mcpGmailDraftListTool() mcpToolSpec {
	return mcpToolSpec{Name: "gmail_draft_list", Service: "gmail", Risk: mcpRiskRead, Description: "List Gmail drafts.", Options: []mcp.ToolOption{mcp.WithInteger("max", mcp.Description("Maximum results"), mcp.DefaultNumber(20), mcp.Min(1), mcp.Max(500)), mcp.WithString("page", mcp.Description("Page token")), mcp.WithBoolean("all", mcp.Description("Fetch all pages"), mcp.DefaultBool(false))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		args := []string{"gmail", "drafts", "list", "--max", strconv.Itoa(clampMCPInt(req.GetInt("max", 20), 1, 500))}
		if page := strings.TrimSpace(req.GetString("page", "")); page != "" {
			args = append(args, "--page", page)
		}
		if req.GetBool("all", false) {
			args = append(args, "--all")
		}
		return args, nil
	}}
}

func mcpGmailDraftReplyTool() mcpToolSpec {
	return mcpToolSpec{Name: "gmail_draft_reply", Service: "gmail", Risk: mcpRiskWrite, Description: "Create a reply draft for a Gmail message.", Options: []mcp.ToolOption{mcp.WithString("message_id", mcp.Required(), mcp.Description("Gmail message ID")), mcp.WithString("body", mcp.Description("Plain-text body")), mcp.WithString("body_html", mcp.Description("HTML body")), mcp.WithString("to", mcp.Description("Additional To recipients, comma-separated")), mcp.WithString("cc", mcp.Description("Additional CC recipients, comma-separated")), mcp.WithString("bcc", mcp.Description("Additional BCC recipients, comma-separated")), mcp.WithString("subject", mcp.Description("Override subject")), mcp.WithBoolean("no_quote", mcp.Description("Omit quoted original"), mcp.DefaultBool(false))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		id, err := requireMCPString(req, "message_id")
		if err != nil {
			return nil, err
		}
		args := []string{"gmail", "drafts", "reply"}
		args = appendMCPStringFlags(req, args, map[string]string{"body": "--body", "body_html": "--body-html", "to": "--to", "cc": "--cc", "bcc": "--bcc", "subject": "--subject"})
		if req.GetBool("no_quote", false) {
			args = append(args, "--no-quote")
		}
		if strings.TrimSpace(req.GetString("body", "")) == "" && strings.TrimSpace(req.GetString("body_html", "")) == "" {
			return nil, usage("body or body_html is required")
		}
		return append(args, "--", id), nil
	}}
}

func mcpGmailHistoryTool() mcpToolSpec {
	return mcpToolSpec{Name: "gmail_history", Service: "gmail", Risk: mcpRiskRead, Description: "List Gmail mailbox history changes from a history ID.", Options: []mcp.ToolOption{mcp.WithString("since", mcp.Description("Start history ID"), mcp.Required()), mcp.WithInteger("max", mcp.Description("Maximum results"), mcp.DefaultNumber(100), mcp.Min(1), mcp.Max(500)), mcp.WithString("page", mcp.Description("Page token")), mcp.WithBoolean("all", mcp.Description("Fetch all pages"), mcp.DefaultBool(false))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		since, err := requireMCPString(req, "since")
		if err != nil {
			return nil, err
		}
		args := []string{"gmail", "history", "--since", since, "--max", strconv.Itoa(clampMCPInt(req.GetInt("max", 100), 1, 500))}
		if page := strings.TrimSpace(req.GetString("page", "")); page != "" {
			args = append(args, "--page", page)
		}
		if req.GetBool("all", false) {
			args = append(args, "--all")
		}
		return args, nil
	}}
}

func mcpCalendarChangedTool() mcpToolSpec {
	return mcpToolSpec{Name: "calendar_changed", Service: "calendar", Risk: mcpRiskRead, Description: "List calendar events changed since a time bound.", Options: []mcp.ToolOption{mcp.WithString("calendar_id", mcp.Description("Calendar ID"), mcp.DefaultString("primary")), mcp.WithString("since", mcp.Description("RFC3339, date, or Go duration")), mcp.WithInteger("max", mcp.Description("Maximum results"), mcp.DefaultNumber(10), mcp.Min(1), mcp.Max(500)), mcp.WithBoolean("all_calendars", mcp.Description("Fetch all calendars"), mcp.DefaultBool(false))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		args := []string{"calendar", "changed", "--max", strconv.Itoa(clampMCPInt(req.GetInt("max", 10), 1, 500))}
		if since := strings.TrimSpace(req.GetString("since", "")); since != "" {
			args = append(args, "--since", since)
		}
		if req.GetBool("all_calendars", false) {
			args = append(args, "--all")
			return args, nil
		}
		return append(args, "--", req.GetString("calendar_id", "primary")), nil
	}}
}

func mcpCalendarGetEventTool() mcpToolSpec {
	return mcpTwoIDTool("calendar_get_event", "calendar", mcpRiskRead, "Get one Google Calendar event.", []string{"calendar", "event"}, "calendar_id", "Calendar ID", "event_id", "Event ID")
}

func mcpCalendarSearchTool() mcpToolSpec {
	return mcpToolSpec{Name: "calendar_search", Service: "calendar", Risk: mcpRiskRead, Description: "Search Google Calendar events.", Options: []mcp.ToolOption{mcp.WithString("query", mcp.Required(), mcp.Description("Search query")), mcp.WithString("calendar_id", mcp.Description("Calendar ID"), mcp.DefaultString("primary")), mcp.WithString("from", mcp.Description("Start time")), mcp.WithString("to", mcp.Description("End time")), mcp.WithInteger("days", mcp.Description("Window length in days"), mcp.DefaultNumber(0), mcp.Min(0), mcp.Max(3660)), mcp.WithInteger("max", mcp.Description("Maximum results"), mcp.DefaultNumber(25), mcp.Min(1), mcp.Max(500))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		q, err := requireMCPString(req, "query")
		if err != nil {
			return nil, err
		}
		args := []string{"calendar", "search", "--calendar", req.GetString("calendar_id", "primary"), "--max", strconv.Itoa(clampMCPInt(req.GetInt("max", 25), 1, 500))}
		args = appendMCPStringFlags(req, args, map[string]string{"from": "--from", "to": "--to"})
		if days := req.GetInt("days", 0); days > 0 {
			args = append(args, "--days", strconv.Itoa(days))
		}
		return append(args, "--", q), nil
	}}
}

func mcpCalendarUpdateTool() mcpToolSpec {
	return mcpToolSpec{Name: "calendar_update", Service: "calendar", Risk: mcpRiskWrite, Description: "Update common fields on one Google Calendar event.", Options: []mcp.ToolOption{mcp.WithString("calendar_id", mcp.Required(), mcp.Description("Calendar ID")), mcp.WithString("event_id", mcp.Required(), mcp.Description("Event ID")), mcp.WithString("summary", mcp.Description("New title")), mcp.WithString("description", mcp.Description("New description")), mcp.WithString("location", mcp.Description("New location")), mcp.WithString("from", mcp.Description("New start time")), mcp.WithString("to", mcp.Description("New end time")), mcp.WithString("attendees", mcp.Description("Replacement attendee emails, comma-separated")), mcp.WithString("add_attendee", mcp.Description("Attendee emails to add, comma-separated")), mcp.WithString("send_updates", mcp.Description("Notification mode"), mcp.Enum("all", "externalOnly", "none")), mcp.WithString("visibility", mcp.Description("Visibility"), mcp.Enum("default", "public", "private", "confidential")), mcp.WithString("transparency", mcp.Description("Busy/free state"), mcp.Enum("opaque", "transparent", "busy", "free")), mcp.WithString("status", mcp.Description("Native event status"), mcp.Enum("confirmed", "tentative")), mcp.WithBoolean("all_day", mcp.Description("Use date-only all-day times"), mcp.DefaultBool(false)), mcp.WithBoolean("with_meet", mcp.Description("Create Google Meet conference"), mcp.DefaultBool(false)), mcp.WithBoolean("regenerate_meet", mcp.Description("Replace Google Meet conference"), mcp.DefaultBool(false)), mcp.WithBoolean("remove_zoom", mcp.Description("Remove Zoom conference"), mcp.DefaultBool(false))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		cal, err := requireMCPString(req, "calendar_id")
		if err != nil {
			return nil, err
		}
		event, err := requireMCPString(req, "event_id")
		if err != nil {
			return nil, err
		}
		args := []string{"calendar", "update"}
		args = appendMCPStringFlags(req, args, map[string]string{"summary": "--summary", "description": "--description", "location": "--location", "from": "--from", "to": "--to", "attendees": "--attendees", "add_attendee": "--add-attendee", "send_updates": "--send-updates", "visibility": "--visibility", "transparency": "--transparency", "status": "--status"})
		for key, flag := range map[string]string{"all_day": "--all-day", "with_meet": "--with-meet", "regenerate_meet": "--regenerate-meet", "remove_zoom": "--remove-zoom"} {
			if req.GetBool(key, false) {
				args = append(args, flag)
			}
		}
		return append(args, "--", cal, event), nil
	}}
}

func mcpRequiredIDTool(name, service string, risk mcpToolRisk, description string, command []string, key, help string) mcpToolSpec {
	return mcpToolSpec{Name: name, Service: service, Risk: risk, Description: description, Options: []mcp.ToolOption{mcp.WithString(key, mcp.Required(), mcp.Description(help))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		value, err := requireMCPString(req, key)
		if err != nil {
			return nil, err
		}
		return append(append([]string{}, command...), "--", value), nil
	}}
}

func mcpTwoIDTool(name, service string, risk mcpToolRisk, description string, command []string, key1, help1, key2, help2 string) mcpToolSpec {
	return mcpToolSpec{Name: name, Service: service, Risk: risk, Description: description, Options: []mcp.ToolOption{mcp.WithString(key1, mcp.Required(), mcp.Description(help1)), mcp.WithString(key2, mcp.Required(), mcp.Description(help2))}, BuildArgs: func(req mcp.CallToolRequest) ([]string, error) {
		value1, err := requireMCPString(req, key1)
		if err != nil {
			return nil, err
		}
		value2, err := requireMCPString(req, key2)
		if err != nil {
			return nil, err
		}
		return append(append([]string{}, command...), "--", value1, value2), nil
	}}
}

func appendMCPStringFlags(req mcp.CallToolRequest, args []string, flags map[string]string) []string {
	for key, flag := range flags {
		if value := strings.TrimSpace(req.GetString(key, "")); value != "" {
			args = append(args, flag, value)
		}
	}
	return args
}
