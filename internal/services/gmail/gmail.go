// Package gmail provides native Gmail operations with file bytes outside MCP.
package gmail

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
	api "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/gmailcontent"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type Service struct {
	Accounts       accounts.Provider
	Transfers      *transfers.Store
	Endpoint       string
	PeopleEndpoint string
	HookHTTPClient *http.Client
	StateDirectory string
	Tracking       map[string]TrackingConfig
	draftMu        sync.Mutex
	watchMu        sync.Mutex
	receiptMu      sync.Mutex
	autoReplyMu    sync.Mutex
}

func (s *Service) client(ctx context.Context, a core.Account, scope string) (*api.Service, error) {
	c, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(c)}
	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(api.NewService(ctx, opts...))
}
func invalid(message string) error { return core.E("invalid_argument", 400, message) }
func required(values ...string) error {
	for _, v := range values {
		if strings.TrimSpace(v) == "" || len(v) > 2048 || strings.ContainsAny(v, "\r\n") {
			return invalid("identifier is missing or invalid")
		}
	}

	return nil
}

func decode(raw string) ([]byte, error) {
	b, e := base64.RawURLEncoding.DecodeString(raw)
	if e != nil {
		b, e = base64.URLEncoding.DecodeString(raw)
	}

	return b, wrapErr(e)
}

func pageSize(n int64) (int64, error) {
	if n == 0 {
		return 100, nil
	}

	if n < 1 || n > 500 {
		return 0, invalid("max must be 1 through 500")
	}

	return n, nil
}

func allPages[T any](ctx context.Context, start string, all bool, failEmpty bool, fetch func(string) ([]T, string, error)) (registry.Page[T], error) {
	out := registry.Page[T]{Items: []T{}}
	seen := map[string]bool{}
	token := start

	for {
		if err := ctx.Err(); err != nil {
			return out, fmt.Errorf("%w", err)
		}

		if seen[token] {
			return out, core.E("provider_error", 502, "Gmail repeated a page token")
		}
		seen[token] = true

		items, next, err := fetch(token)
		if err != nil {
			return out, err
		}

		out.Items = append(out.Items, items...)
		out.NextPageToken = next

		out.Complete = next == ""
		if !all || out.Complete {
			if failEmpty && len(out.Items) == 0 {
				return out, core.E("not_found", 404, "Gmail query returned no results")
			}

			return out, nil
		}

		if len(out.Items) > 100000 {
			return out, core.E("result_too_large", 413, "use paginated Gmail queries")
		}
		token = next
	}
}

type ListInput struct {
	registry.AccountInput
	Max       int64  `json:"max,omitempty"`
	Page      string `json:"page,omitempty"`
	All       bool   `json:"all,omitempty"`
	FailEmpty bool   `json:"fail_empty,omitempty"`
}

func (in ListInput) Validate() error { _, e := pageSize(in.Max); return e }

type SearchInput struct {
	Count                   bool   `json:"count,omitempty"`
	Full                    bool   `json:"full,omitempty"`
	BodyFormat              string `json:"body_format,omitempty" jsonschema:"Body to return with include_body: text (default, prefers text/plain), html (prefers text/html) or markdown (the HTML body converted to compact Markdown for reading, with layout and tracking markup removed)"`
	Timezone                string `json:"timezone,omitempty"`
	Local                   bool   `json:"local,omitempty"`
	UseIndexedAttachmentIDs bool   `json:"use_indexed_attachment_ids,omitempty"`
	ListInput
	Query              string   `json:"query"`
	IncludeBody        bool     `json:"include_body,omitempty"`
	IncludeRecipients  bool     `json:"include_recipients,omitempty"`
	IncludeAttachments bool     `json:"include_attachments,omitempty"`
	Headers            []string `json:"headers,omitempty"`
	SanitizeContent    *bool    `json:"sanitize_content,omitempty"`
	IncludeSpamTrash   bool     `json:"include_spam_trash,omitempty"`
}

func (in SearchInput) Validate() error {
	if _, e := searchLocation(in.Timezone, in.Local); e != nil {
		return e
	}

	if e := validBodyFormat(in.BodyFormat); e != nil {
		return e
	}

	if e := in.ListInput.Validate(); e != nil {
		return e
	}

	if strings.TrimSpace(in.Query) == "" {
		return invalid("query is required")
	}

	if len(in.Headers) > 50 {
		return invalid("at most 50 headers may be requested")
	}

	for _, h := range in.Headers {
		if h == "" || len(h) > 256 || strings.ContainsAny(h, "\r\n:") {
			return invalid("invalid header name")
		}
	}

	return nil
}

type MessageInput struct {
	UseIndexedAttachmentIDs bool `json:"use_indexed_attachment_ids,omitempty"`
	registry.AccountInput
	MessageID       string   `json:"message_id"`
	Format          string   `json:"format,omitempty"`
	BodyFormat      string   `json:"body_format,omitempty" jsonschema:"Body to return with format full: text (default, prefers text/plain), html (prefers text/html) or markdown (the HTML body converted to compact Markdown for reading, with layout and tracking markup removed; link targets are kept only when sanitize_content is false)"`
	Headers         []string `json:"headers,omitempty"`
	SanitizeContent *bool    `json:"sanitize_content,omitempty"`
}

func (in MessageInput) Validate() error {
	if e := required(in.MessageID); e != nil {
		return e
	}

	if e := validBodyFormat(in.BodyFormat); e != nil {
		return e
	}

	if in.BodyFormat != "" && in.Format != "" && in.Format != formatFull {
		return invalid("body_format requires format full")
	}

	switch in.Format {
	case "", formatFull, "metadata", "minimal", "raw":
		return nil
	}

	return invalid("invalid message format")
}

type ThreadInput struct {
	Download                bool `json:"download,omitempty"`
	UseIndexedAttachmentIDs bool `json:"use_indexed_attachment_ids,omitempty"`
	registry.AccountInput
	ThreadID        string `json:"thread_id"`
	Full            bool   `json:"full,omitempty"`
	SanitizeContent *bool  `json:"sanitize_content,omitempty"`
}

func (in ThreadInput) Validate() error { return required(in.ThreadID) }

type AttachmentInput struct {
	Name                    string `json:"name,omitempty"`
	UseIndexedAttachmentIDs bool   `json:"use_indexed_attachment_ids,omitempty"`
	registry.AccountInput
	MessageID    string `json:"message_id"`
	AttachmentID string `json:"attachment_id" jsonschema:"Provider attachment ID or part:<part_id> from message metadata; use a numeric index only with use_indexed_attachment_ids. Rotated provider IDs use a generic filename and MIME type unless name is supplied; part selectors retain current metadata."`
}

func (in AttachmentInput) Validate() error {
	if strings.ContainsAny(in.Name, "/\\\r\n") {
		return invalid("attachment name must be a filename")
	}

	if in.UseIndexedAttachmentIDs {
		n, e := strconv.Atoi(in.AttachmentID)
		if e != nil || n < 0 {
			return invalid("indexed attachment ID must be a nonnegative integer")
		}
	}

	return required(in.MessageID, in.AttachmentID)
}

type Attachment struct {
	Transfer *transfers.Metadata `json:"transfer,omitempty"`
	ID       string              `json:"attachment_id"`
	PartID   string              `json:"part_id,omitempty"`
	Filename string              `json:"filename"`
	MIMEType string              `json:"mime_type"`
	Size     int64               `json:"size_bytes"`
}
type Message struct {
	InternalDateMS int64             `json:"internal_date_ms,omitempty"`
	Date           string            `json:"date,omitempty"`
	ID             string            `json:"id"`
	ThreadID       string            `json:"thread_id"`
	LabelIDs       []string          `json:"label_ids,omitempty"`
	Snippet        string            `json:"snippet,omitempty"`
	Headers        map[string]string `json:"headers"`
	Body           string            `json:"body,omitempty"`
	BodyMIMEType   string            `json:"body_mime_type,omitempty"`
	Attachments    []Attachment      `json:"attachments,omitempty"`
	Untrusted      bool              `json:"untrusted_content"`
}
type MessageResult struct {
	Message  *Message            `json:"message,omitempty"`
	Transfer *transfers.Metadata `json:"transfer,omitempty"`
}
type Thread struct {
	ID        string    `json:"id"`
	Messages  []Message `json:"messages"`
	Untrusted bool      `json:"untrusted_content"`
}

var errAttachmentSizeMismatch = errors.New("attachment size mismatch")

var urlPattern = regexp.MustCompile(`https?://[^\s<>"']+`)

func sanitize(value string, isHTML bool) string {
	if isHTML {
		var b strings.Builder
		t := html.NewTokenizer(strings.NewReader(value))
		skip := 0

		for {
			typ := t.Next()
			if typ == html.ErrorToken {
				break
			}

			switch typ {
			case html.StartTagToken:
				tag, _ := t.TagName()
				if string(tag) == "script" || string(tag) == "style" {
					skip++
				}

				b.WriteByte(' ')
			case html.EndTagToken:
				tag, _ := t.TagName()
				if (string(tag) == "script" || string(tag) == "style") && skip > 0 {
					skip--
				}

				b.WriteByte(' ')
			case html.TextToken:
				if skip == 0 {
					b.Write(t.Text())
				}
			}
		}
		value = b.String()
	}

	return strings.Join(strings.Fields(urlPattern.ReplaceAllString(value, "[url removed]")), " ")
}

func header(p *api.MessagePart, name string) string {
	if p != nil {
		for _, h := range p.Headers {
			if h != nil && strings.EqualFold(h.Name, name) {
				return h.Value
			}
		}
	}

	return ""
}

func attachments(p *api.MessagePart) []Attachment {
	out := []Attachment{}
	if p == nil {
		return out
	}

	if p.Body != nil && p.Body.AttachmentId == "" && p.Body.Data != "" && p.Filename != "" && p.PartId != "" {
		out = append(out, Attachment{ID: "part:" + p.PartId, PartID: p.PartId, Filename: p.Filename, MIMEType: p.MimeType, Size: p.Body.Size})
	}

	if p.Body != nil && p.Body.AttachmentId != "" {
		out = append(out, Attachment{ID: p.Body.AttachmentId, PartID: p.PartId, Filename: p.Filename, MIMEType: p.MimeType, Size: p.Body.Size})
	}

	for _, part := range p.Parts {
		out = append(out, attachments(part)...)
	}

	return out
}

func view(m *api.Message, body, clean bool, headers []string) Message {
	out := Message{Headers: map[string]string{}, Untrusted: true}
	if m == nil {
		return out
	}
	out.ID, out.ThreadID, out.LabelIDs, out.Snippet = m.Id, m.ThreadId, m.LabelIds, m.Snippet

	names := append([]string{"From", "To", "Cc", "Bcc", "Subject", "Date", "Message-ID", "Reply-To", "In-Reply-To", "References"}, headers...)
	for _, name := range names {
		v := header(m.Payload, name)
		if clean {
			v = sanitize(v, false)
		}
		out.Headers[http.CanonicalHeaderKey(name)] = v
	}

	if body {
		b, isHTML := gmailcontent.BestBodyForDisplay(m.Payload)
		if clean {
			b = sanitize(b, isHTML)
		}
		out.Body = b

		out.BodyMIMEType = "text/plain"
		if isHTML && !clean {
			out.BodyMIMEType = "text/html"
		}
	}

	if clean {
		out.Snippet = sanitize(out.Snippet, false)
	}
	out.Attachments = attachments(m.Payload)

	return out
}
func cleanEnabled(v *bool) bool { return v == nil || *v }

func validBodyFormat(v string) error {
	switch v {
	case "", "text", "html", "markdown":
		return nil
	}

	return invalid("body_format must be text, html or markdown")
}

// preferBody replaces the default display body with the requested MIME
// alternative ("html" or "text"), falling back to the other one when the
// message lacks it. Without a preference, view keeps text/plain first, which
// loses content when a sender's plain part is only a stub of its HTML part.
// "markdown" converts the HTML alternative; see markdownBody.
func preferBody(v *Message, payload *api.MessagePart, bodyFormat string, clean bool) {
	if bodyFormat == "markdown" {
		markdownBody(v, payload, clean)
		return
	}
	isHTML := false

	if bodyFormat == "html" {
		v.Body = gmailcontent.FindPartBody(payload, "text/html")

		isHTML = v.Body != ""
		if v.Body == "" {
			v.Body = gmailcontent.FindPartBody(payload, "text/plain")
		}
	} else {
		v.Body = gmailcontent.FindPartBody(payload, "text/plain")
		if v.Body == "" {
			v.Body = gmailcontent.FindPartBody(payload, "text/html")
			isHTML = v.Body != ""
		}
	}

	if clean {
		v.Body = sanitize(v.Body, isHTML)
	}

	v.BodyMIMEType = "text/plain"
	if isHTML && !clean {
		v.BodyMIMEType = "text/html"
	}
}

// markdownBody sets the body to the HTML alternative converted to Markdown.
// With clean, link targets are dropped and URLs in text are masked, matching
// sanitize_content elsewhere, but line structure is kept. A message without
// HTML, or whose HTML cannot be converted, gets its plain text instead,
// labelled text/plain.
func markdownBody(v *Message, payload *api.MessagePart, clean bool) {
	htmlBody := gmailcontent.FindPartBody(payload, "text/html")
	if htmlBody != "" {
		if md, ok := gmailcontent.HTMLToMarkdown(htmlBody, !clean); ok {
			if clean {
				md = urlPattern.ReplaceAllString(md, "[url removed]")
			}
			v.Body, v.BodyMIMEType = md, "text/markdown"

			return
		}
	}

	plain := gmailcontent.FindPartBody(payload, "text/plain")
	switch {
	case plain != "":
		plain = gmailcontent.TidyPlainText(plain)
		if clean {
			plain = urlPattern.ReplaceAllString(plain, "[url removed]")
		}
		v.Body = plain
	default:
		v.Body = sanitize(htmlBody, true)
	}
	v.BodyMIMEType = "text/plain"
}

func (s *Service) Get(ctx context.Context, a core.Access, in MessageInput) (MessageResult, error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return MessageResult{}, e
	}

	format := in.Format
	if format == "" {
		format = formatFull
	}

	m, e := c.Users.Messages.Get("me", in.MessageID).Format(format).MetadataHeaders(in.Headers...).Context(ctx).Do()
	if e != nil {
		return MessageResult{}, fmt.Errorf("%w", e)
	}

	if format == "raw" {
		meta, e := s.Transfers.PrepareDownloadBounded(ctx, a, "gmail.get", "gmail", in.MessageID+".eml", "message/rfc822", transfers.GmailMessageMaxBytes, func(job context.Context) (io.ReadCloser, error) {
			fresh, e := c.Users.Messages.Get("me", in.MessageID).Format("raw").Context(job).Do()
			if e != nil {
				return nil, fmt.Errorf("%w", e)
			}

			b, e := decode(fresh.Raw)
			if e != nil {
				return nil, e
			}

			return io.NopCloser(strings.NewReader(string(b))), nil
		})

		return MessageResult{Transfer: &meta}, wrapErr(e)
	}

	result := view(m, format == formatFull, cleanEnabled(in.SanitizeContent), in.Headers)
	if format == formatFull && in.BodyFormat != "" {
		preferBody(&result, m.Payload, in.BodyFormat, cleanEnabled(in.SanitizeContent))
	}

	if in.UseIndexedAttachmentIDs {
		for i := range result.Attachments {
			result.Attachments[i].ID = strconv.Itoa(i)
		}
	}

	return MessageResult{Message: &result}, nil
}

func (s *Service) Search(ctx context.Context, a core.Access, in SearchInput) (SearchResult[Message], error) {
	location, e := searchLocation(in.Timezone, in.Local)
	if e != nil {
		return SearchResult[Message]{}, e
	}

	if in.Full {
		in.IncludeBody = true
	}

	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return SearchResult[Message]{}, e
	}

	limit, e := pageSize(in.Max)
	if e != nil {
		return SearchResult[Message]{}, e
	}
	page, e := allPages(ctx, in.Page, in.All, in.FailEmpty, func(token string) ([]Message, string, error) {
		p, listErr := c.Users.Messages.List("me").Q(in.Query).MaxResults(limit).PageToken(token).IncludeSpamTrash(in.IncludeSpamTrash).Context(ctx).Do()
		if listErr != nil {
			return nil, "", fmt.Errorf("%w", listErr)
		}
		out := []Message{}

		for _, ref := range p.Messages {
			format := "metadata"
			if in.IncludeBody || in.IncludeAttachments {
				format = formatFull
			}

			m, getErr := c.Users.Messages.Get("me", ref.Id).Format(format).Context(ctx).Do()
			if getErr != nil {
				return nil, "", fmt.Errorf("%w", getErr)
			}
			v := view(m, in.IncludeBody, cleanEnabled(in.SanitizeContent), in.Headers)

			v.InternalDateMS = m.InternalDate
			if m.InternalDate != 0 {
				v.Date = time.UnixMilli(m.InternalDate).In(location).Format(time.RFC3339)
			}

			if in.IncludeBody && in.BodyFormat != "" {
				preferBody(&v, m.Payload, in.BodyFormat, cleanEnabled(in.SanitizeContent))
			}

			if in.UseIndexedAttachmentIDs {
				for i := range v.Attachments {
					v.Attachments[i].ID = strconv.Itoa(i)
				}
			}

			if !in.IncludeRecipients {
				for _, name := range []string{"To", "Cc", "Bcc"} {
					explicit := false

					for _, requested := range in.Headers {
						if strings.EqualFold(name, requested) {
							explicit = true
						}
					}

					if !explicit {
						delete(v.Headers, name)
					}
				}
			}

			out = append(out, v)
		}

		return out, p.NextPageToken, nil
	})

	out := SearchResult[Message]{Page: page}
	if e != nil {
		return out, e
	}

	if in.Count {
		count := int64(len(page.Items))

		exact := true
		if !in.All || in.Page != "" {
			count, exact, e = countQuery(ctx, c, in.Query, false, in.IncludeSpamTrash)
			if e != nil {
				return out, e
			}
		}

		if exact {
			out.TotalMatches = &count
		} else {
			out.TotalMatchesAtLeast = &count
		}
	}

	return out, nil
}

func (s *Service) GetThread(ctx context.Context, a core.Access, in ThreadInput) (Thread, error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return Thread{}, e
	}

	format := "metadata"
	if in.Full || in.Download {
		format = formatFull
	}

	t, e := c.Users.Threads.Get("me", in.ThreadID).Format(format).Context(ctx).Do()
	if e != nil {
		return Thread{}, fmt.Errorf("%w", e)
	}

	out := Thread{ID: t.Id, Messages: []Message{}, Untrusted: true}
	for _, m := range t.Messages {
		v := view(m, in.Full, cleanEnabled(in.SanitizeContent), nil)
		if e = s.prepareMessageFiles(ctx, a, &v, m, in.Download, in.UseIndexedAttachmentIDs); e != nil {
			return Thread{}, e
		}
		out.Messages = append(out.Messages, v)
	}

	return out, nil
}

func (s *Service) Attachment(ctx context.Context, a core.Access, in AttachmentInput) (transfers.Metadata, error) {
	if e := in.Validate(); e != nil {
		return transfers.Metadata{}, e
	}

	if s.Transfers == nil {
		return transfers.Metadata{}, invalid("file transfer storage unavailable")
	}

	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return transfers.Metadata{}, e
	}

	m, e := c.Users.Messages.Get("me", in.MessageID).Format(formatFull).Context(ctx).Do()
	if e != nil {
		return transfers.Metadata{}, fmt.Errorf("%w", e)
	}
	all := attachments(m.Payload)

	if in.UseIndexedAttachmentIDs {
		n, _ := strconv.Atoi(in.AttachmentID)
		if n >= len(all) {
			return transfers.Metadata{}, core.E("not_found", 404, "attachment index is out of range")
		}
		in.AttachmentID = all[n].ID
	}
	var item *Attachment

	for _, v := range all {
		if v.ID == in.AttachmentID || (v.PartID != "" && "part:"+v.PartID == in.AttachmentID) {
			attachment := v
			item = &attachment

			break
		}
	}
	var body *api.MessagePartBody

	if item == nil {
		if strings.HasPrefix(in.AttachmentID, "part:") {
			return transfers.Metadata{}, core.E("not_found", 404, "attachment part does not belong to this message")
		}
		// Gmail may rotate attachment IDs between message reads. The account-
		// and message-scoped provider endpoint validates the original opaque ID;
		// comparing it with a fresh message snapshot is not an ownership check.
		body, e = c.Users.Messages.Attachments.Get("me", in.MessageID, in.AttachmentID).Context(ctx).Do()
		if e != nil {
			return transfers.Metadata{}, fmt.Errorf("%w", e)
		}
		item = &Attachment{ID: in.AttachmentID, Size: body.Size}
	}

	return s.prepareAttachment(ctx, a, c, m, *item, in.Name, body)
}

// prepareAttachment keeps metadata and provider IDs from the same snapshot.
// A previously fetched body is used only for an opaque ID absent from that
// snapshot, where Gmail has already validated the message/attachment binding.
func (s *Service) prepareAttachment(ctx context.Context, a core.Access, c *api.Service, m *api.Message, item Attachment, name string, body *api.MessagePartBody) (transfers.Metadata, error) {
	if s.Transfers == nil {
		return transfers.Metadata{}, invalid("file transfer storage unavailable")
	}

	if name == "" {
		name = item.Filename
	}

	if name == "" || strings.ContainsAny(name, "/\\\r\n") {
		name = "attachment"
	}

	typ := item.MIMEType
	if typ == "" {
		typ = "application/octet-stream"
	}

	return wrapResult(s.Transfers.PrepareDownloadSized(ctx, a, "gmail.attachment", "gmail", name, typ, item.Size, func(job context.Context) (io.ReadCloser, error) {
		b := body
		var e error

		if b == nil {
			if strings.HasPrefix(item.ID, "part:") {
				b = inlineAttachmentBody(m.Payload, item.PartID)
			} else {
				b, e = c.Users.Messages.Attachments.Get("me", m.Id, item.ID).Context(job).Do()
			}
		}

		if e == nil && b == nil {
			e = core.E("not_found", 404, "inline attachment body missing")
		}

		if e != nil {
			return nil, e
		}

		raw, e := decode(b.Data)
		if e != nil {
			return nil, e
		}

		if int64(len(raw)) != b.Size || item.Size > 0 && int64(len(raw)) != item.Size {
			return nil, errAttachmentSizeMismatch
		}

		return io.NopCloser(strings.NewReader(string(raw))), nil
	}))
}

type HistoryInput struct {
	ListInput
	Since   string   `json:"since"`
	Types   []string `json:"history_types,omitempty"`
	LabelID string   `json:"label_id,omitempty"`
}

func (in HistoryInput) Validate() error {
	if e := in.ListInput.Validate(); e != nil {
		return e
	}

	n, e := strconv.ParseUint(in.Since, 10, 64)
	if e != nil || n == 0 {
		return invalid("since must be a positive history ID")
	}

	for _, v := range in.Types {
		switch v {
		case "messageAdded", "messageDeleted", "labelAdded", "labelRemoved":
		default:
			return invalid("invalid history type")
		}
	}

	return nil
}

type HistoryResult struct {
	registry.Page[*api.History]
	HistoryID uint64 `json:"history_id"`
}

func (s *Service) History(ctx context.Context, a core.Access, in HistoryInput) (HistoryResult, error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return HistoryResult{}, e
	}
	n, _ := strconv.ParseUint(in.Since, 10, 64)
	limit, _ := pageSize(in.Max)
	var latest uint64
	p, e := allPages(ctx, in.Page, in.All, in.FailEmpty, func(token string) ([]*api.History, string, error) {
		r, listErr := c.Users.History.List("me").StartHistoryId(n).MaxResults(limit).PageToken(token).HistoryTypes(in.Types...).LabelId(in.LabelID).Context(ctx).Do()
		if listErr != nil {
			return nil, "", fmt.Errorf("%w", listErr)
		}
		latest = r.HistoryId

		return r.History, r.NextPageToken, nil
	})

	return HistoryResult{p, latest}, e
}

func parseAddresses(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}

	addresses, e := mail.ParseAddressList(value)
	if e != nil {
		return nil, invalid("invalid recipient address list")
	}

	out := make([]string, len(addresses))
	for i, a := range addresses {
		out[i] = a.String()
	}

	return out, nil
}

func parseMailbox(value string) (string, error) {
	a, e := mail.ParseAddress(value)
	if e != nil {
		return "", fmt.Errorf("%w", e)
	}

	return a.Address, nil
}

func inlineAttachmentBody(p *api.MessagePart, id string) *api.MessagePartBody {
	if p == nil {
		return nil
	}

	if p.PartId == id {
		return p.Body
	}

	for _, child := range p.Parts {
		if body := inlineAttachmentBody(child, id); body != nil {
			return body
		}
	}

	return nil
}

func (s *Service) prepareMessageFiles(ctx context.Context, a core.Access, message *Message, source *api.Message, download, indexed bool) error {
	var c *api.Service

	if download {
		var err error

		c, err = s.client(ctx, a.Account, api.GmailReadonlyScope)
		if err != nil {
			return err
		}
	}

	for i := range message.Attachments {
		if download {
			m, e := s.prepareAttachment(ctx, a, c, source, message.Attachments[i], "", nil)
			if e != nil {
				return e
			}
			message.Attachments[i].Transfer = &m
		}

		if indexed {
			message.Attachments[i].ID = strconv.Itoa(i)
		}
	}

	return nil
}
