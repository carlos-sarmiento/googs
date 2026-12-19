package gmail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	htmlpkg "html"
	"io"
	"net/url"
	"strconv"
	"strings"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/gmailcontent"
	"github.com/carlos-sarmiento/googs/internal/mailmime"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type ExportFiltersInput struct {
	registry.AccountInput
	Format string `json:"format,omitempty"`
}

func (in ExportFiltersInput) Validate() error {
	switch in.Format {
	case "", "json", "xml":
		return nil
	}

	return invalid("filter export format must be json or xml")
}

func (s *Service) ExportFilters(ctx context.Context, a core.Access, in ExportFiltersInput) (transfers.Metadata, error) {
	c, e := s.client(ctx, a.Account, api.GmailSettingsBasicScope)
	if e != nil {
		return transfers.Metadata{}, e
	}

	format := in.Format
	if format == "" {
		format = "xml"
	}

	mime := "application/xml"
	if format == "json" {
		mime = "application/json"
	}

	return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "gmail.settings.filters.export", "gmail", "gmail-filters."+format, mime, transfers.SmallDocumentMaxBytes, func(job context.Context) (io.ReadCloser, error) {
		p, e := c.Users.Settings.Filters.List("me").Context(job).Do()
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		var data []byte
		if format == "json" {
			data, e = json.Marshal(p)
		} else {
			labels, labelsErr := c.Users.Labels.List("me").Context(job).Do()
			if labelsErr != nil {
				return nil, fmt.Errorf("%w", labelsErr)
			}

			names := map[string]string{}
			for _, l := range labels.Labels {
				names[l.Id] = l.Name
			}
			// The XML marshal error has always been ignored here; keep that behaviour.
			data, _ = marshalGmailFiltersXML(a.Account.Selector, p.Filter, names)
		}

		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		return io.NopCloser(bytes.NewReader(data)), nil
	}))
}

type ThreadAttachment struct {
	MessageID  string              `json:"message_id"`
	Attachment Attachment          `json:"attachment"`
	Transfer   *transfers.Metadata `json:"transfer,omitempty"`
}
type ThreadAttachmentsInput struct {
	ThreadInput
}

type ThreadAttachmentsResult struct {
	Items []ThreadAttachment `json:"items"`
}

func (s *Service) ThreadAttachments(ctx context.Context, a core.Access, in ThreadAttachmentsInput) (ThreadAttachmentsResult, error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return ThreadAttachmentsResult{}, e
	}

	thread, e := c.Users.Threads.Get("me", in.ThreadID).Format(formatFull).Context(ctx).Do()
	if e != nil {
		return ThreadAttachmentsResult{}, fmt.Errorf("%w", e)
	}
	out := []ThreadAttachment{}

	for _, m := range thread.Messages {
		for index, att := range attachments(m.Payload) {
			v := ThreadAttachment{MessageID: m.Id, Attachment: att}
			if in.Download {
				meta, e := s.prepareAttachment(ctx, a, c, m, att, "", nil)
				if e != nil {
					return ThreadAttachmentsResult{}, e
				}
				v.Transfer = &meta
			}

			if in.UseIndexedAttachmentIDs {
				v.Attachment.ID = strconv.Itoa(index)
			}

			out = append(out, v)
		}
	}

	return ThreadAttachmentsResult{Items: out}, nil
}

type URLInput struct {
	registry.AccountInput
	ThreadID  string   `json:"thread_id,omitempty"`
	ThreadIDs []string `json:"thread_ids,omitempty"`
}

func (in URLInput) Validate() error {
	if in.ThreadID != "" && len(in.ThreadIDs) > 0 {
		return invalid("provide thread_id or thread_ids")
	}

	ids := in.ThreadIDs
	if in.ThreadID != "" {
		ids = []string{in.ThreadID}
	}

	if len(ids) == 0 || len(ids) > 1000 {
		return invalid("provide 1 through 1000 thread IDs")
	}

	for _, id := range ids {
		if e := required(id); e != nil {
			return e
		}
	}

	return nil
}

type URLResult struct {
	URL  string   `json:"url,omitempty"`
	URLs []string `json:"urls"`
}

func (s *Service) URL(ctx context.Context, a core.Access, in URLInput) (URLResult, error) {
	if e := in.Validate(); e != nil {
		return URLResult{}, e
	}

	ids := in.ThreadIDs
	if in.ThreadID != "" {
		ids = []string{in.ThreadID}
	}

	out := URLResult{URLs: []string{}}
	for _, id := range ids {
		out.URLs = append(out.URLs, "https://mail.google.com/mail/u/?authuser="+url.QueryEscape(a.Account.Selector)+"#all/"+url.PathEscape(id))
	}

	if len(out.URLs) == 1 {
		out.URL = out.URLs[0]
	}

	return out, nil
}

type ForwardInput struct {
	registry.MutationInput
	ComposeOptions
	MessageID        string `json:"message_id"`
	To               string `json:"to"`
	CC               string `json:"cc,omitempty"`
	BCC              string `json:"bcc,omitempty"`
	From             string `json:"from,omitempty"`
	Note             string `json:"note,omitempty"`
	NoteHTML         string `json:"note_html,omitempty"`
	NoteUploadID     string `json:"note_upload_id,omitempty"`
	NoteHTMLUploadID string `json:"note_html_upload_id,omitempty"`
	SkipAttachments  bool   `json:"skip_attachments,omitempty"`
}

func (in ForwardInput) Validate() error {
	if e := required(in.MessageID, in.To); e != nil {
		return e
	}

	return (ComposeInput{ComposeOptions: in.ComposeOptions, To: in.To, CC: in.CC, BCC: in.BCC, From: in.From, Subject: "forward", Body: in.Note, BodyHTML: in.NoteHTML, BodyUploadID: in.NoteUploadID, BodyHTMLUploadID: in.NoteHTMLUploadID}).Validate()
}

func (s *Service) forward(ctx context.Context, a core.Access, in ForwardInput, send bool) (value any, retErr error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	operation := "gmail.drafts.forward"
	if send {
		operation = "gmail.forward"
	}
	content := ComposeInput{ComposeOptions: in.ComposeOptions, Body: in.Note, BodyHTML: in.NoteHTML, BodyUploadID: in.NoteUploadID, BodyHTMLUploadID: in.NoteHTMLUploadID}

	_, finish, e := s.readComposeUploads(ctx, a, &content, operation)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	defer func() {
		var before *core.BeforeEffectError
		retErr = errors.Join(retErr, finish(retErr == nil, errors.As(retErr, &before)))
	}()
	in.Note, in.NoteHTML, in.ComposeOptions = content.Body, content.BodyHTML, content.ComposeOptions

	return s.forwardResolved(ctx, a, in, send)
}

func (s *Service) forwardResolved(ctx context.Context, a core.Access, in ForwardInput, send bool) (value any, retErr error) {
	callingWrite := false
	defer func() {
		if retErr != nil && !callingWrite {
			retErr = core.BeforeEffect(retErr)
		}
	}()

	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return nil, e
	}

	original, e := c.Users.Messages.Get("me", in.MessageID).Format(formatFull).Context(ctx).Do()
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	options := ComposeInput{ComposeOptions: in.ComposeOptions, From: in.From, Body: in.Note, BodyHTML: in.NoteHTML}
	if e = s.applyComposeOptions(ctx, a, c, &options, original); e != nil {
		return nil, e
	}
	in.Note, in.NoteHTML = options.Body, options.BodyHTML
	body, isHTML := gmailcontent.BestBodyForDisplay(original.Payload)

	originalHTML := ""
	if isHTML {
		originalHTML = body
		body = sanitize(body, true)
	}
	prefix := "---------- Forwarded message ----------\nFrom: " + header(original.Payload, "From") + "\nDate: " + header(original.Payload, "Date") + "\nSubject: " + header(original.Payload, "Subject") + "\nTo: " + header(original.Payload, "To") + "\n\n"

	subject := header(original.Payload, "Subject")
	if !strings.HasPrefix(strings.ToLower(subject), "fwd:") {
		subject = "Fwd: " + subject
	}
	prepared := []mailmime.Attachment{}
	var total int64
	var collect func(*api.MessagePart) error

	collect = func(part *api.MessagePart) error {
		if part == nil {
			return nil
		}

		if part.Body != nil && (part.Filename != "" || header(part, "Content-ID") != "") {
			b := part.Body
			if b.AttachmentId != "" {
				var attachmentErr error

				b, attachmentErr = c.Users.Messages.Attachments.Get("me", in.MessageID, b.AttachmentId).Context(ctx).Do()
				if attachmentErr != nil {
					return fmt.Errorf("%w", attachmentErr)
				}
			}

			raw, decodeErr := decode(b.Data)
			if decodeErr != nil {
				return decodeErr
			}

			total += int64(len(raw))
			if total > 18<<20 {
				return invalid("forwarded attachments exceed 18 MiB")
			}

			name := part.Filename
			if name == "" {
				name = "inline"
			}
			cid := strings.Trim(header(part, "Content-ID"), "<>")
			prepared = append(prepared, mailmime.Attachment{Filename: name, MIMEType: part.MimeType, Data: raw, DataSet: true, Inline: cid != "", ContentID: cid})
		}

		for _, child := range part.Parts {
			if collectErr := collect(child); collectErr != nil {
				return collectErr
			}
		}

		return nil
	}
	if !in.SkipAttachments {
		if e = collect(original.Payload); e != nil {
			return nil, e
		}
	}

	htmlBody := ""
	if originalHTML != "" {
		htmlBody = in.NoteHTML + "<pre>" + htmlpkg.EscapeString(in.Note+"\n\n"+prefix) + "</pre>" + originalHTML
	} else if in.NoteHTML != "" {
		htmlBody = in.NoteHTML + "<pre>" + htmlpkg.EscapeString(prefix+body) + "</pre>"
	}

	operation := "gmail.drafts.forward"
	if send {
		operation = "gmail.forward"
	}
	callingWrite = true

	return s.writeMessage(ctx, a, ComposeInput{MutationInput: in.MutationInput, To: in.To, CC: in.CC, BCC: in.BCC, From: in.From, Subject: subject, Body: in.Note + "\n\n" + prefix + body, BodyHTML: htmlBody, prepared: prepared}, operation, "", "", send)
}

type AutoReplyInput struct {
	registry.MutationInput
	Query        string `json:"query"`
	Max          int64  `json:"max,omitempty"`
	Subject      string `json:"subject,omitempty"`
	Body         string `json:"body,omitempty"`
	BodyHTML     string `json:"body_html,omitempty"`
	BodyUploadID string `json:"body_upload_id,omitempty"`
	HTMLFromText bool   `json:"html_from_text,omitempty"`
	From         string `json:"from,omitempty"`
	ReplyTo      string `json:"reply_to,omitempty"`
	Label        string `json:"label,omitempty"`
	Archive      bool   `json:"archive,omitempty"`
	MarkRead     bool   `json:"mark_read,omitempty"`
	SkipBulk     *bool  `json:"skip_bulk,omitempty"`
	AllowSelf    bool   `json:"allow_self,omitempty"`
}

func (in AutoReplyInput) Validate() error {
	if in.BodyUploadID != "" && in.Body != "" {
		return invalid("body and body_upload_id are mutually exclusive")
	}

	if strings.TrimSpace(in.Query) == "" || strings.TrimSpace(in.Body+in.BodyHTML) == "" && in.BodyUploadID == "" {
		return invalid("query and reply body are required")
	}
	_, e := pageSize(in.Max)

	return e
}

type AutoReplyItem struct {
	MessageID string `json:"message_id"`
	ThreadID  string `json:"thread_id"`
	Action    string `json:"action"`
	Reason    string `json:"reason,omitempty"`
}
type AutoReplyResult struct {
	Items         []AutoReplyItem `json:"items"`
	Complete      bool            `json:"complete"`
	NextPageToken string          `json:"next_page_token,omitempty"`
}

func (s *Service) AutoReply(ctx context.Context, a core.Access, in AutoReplyInput) (out AutoReplyResult, retErr error) {
	if e := in.Validate(); e != nil {
		return out, core.BeforeEffect(e)
	}
	content := ComposeInput{Body: in.Body, BodyHTML: in.BodyHTML, BodyUploadID: in.BodyUploadID}

	_, finish, e := s.readComposeUploads(ctx, a, &content, "gmail.autoreply")
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	defer func() {
		var before *core.BeforeEffectError
		retErr = errors.Join(retErr, finish(retErr == nil, errors.As(retErr, &before)))
	}()

	in.Body, in.BodyHTML, in.BodyUploadID = content.Body, content.BodyHTML, ""
	if e = in.Validate(); e != nil {
		return out, core.BeforeEffect(e)
	}

	if in.HTMLFromText && in.BodyHTML == "" {
		in.BodyHTML = textHTML(in.Body)
	}

	return s.autoReplyResolved(ctx, a, in)
}

func (s *Service) autoReplyResolved(ctx context.Context, a core.Access, in AutoReplyInput) (out AutoReplyResult, retErr error) {
	mutated := false

	defer func() {
		if retErr != nil {
			if mutated {
				retErr = core.E("partial_effect", 502, "auto-reply stopped after a possible send or label mutation; inspect completed replies before issuing a new request")
			} else {
				retErr = core.BeforeEffect(retErr)
			}
		}
	}()

	s.autoReplyMu.Lock()
	defer s.autoReplyMu.Unlock()
	out = AutoReplyResult{Items: []AutoReplyItem{}}

	c, e := s.client(ctx, a.Account, api.GmailModifyScope)
	if e != nil {
		return out, core.PublicError(e)
	}

	limit := in.Max
	if limit == 0 {
		limit = 20
	}

	p, e := c.Users.Messages.List("me").Q(in.Query).MaxResults(limit).Context(ctx).Do()
	if e != nil {
		return out, core.PublicError(e)
	}
	out.Complete = p.NextPageToken == ""
	out.NextPageToken = p.NextPageToken

	label := in.Label
	if label == "" {
		label = "AutoReplied"
	}

	labels, e := c.Users.Labels.List("me").Context(ctx).Do()
	if e != nil {
		return out, core.PublicError(e)
	}
	id := ""

	for _, l := range labels.Labels {
		if l.Id == label || strings.EqualFold(l.Name, label) {
			id = l.Id
			break
		}
	}

	if id == "" {
		mutated = true

		l, e := c.Users.Labels.Create("me", &api.Label{Name: label}).Context(ctx).Do()
		if e != nil {
			return out, core.PublicError(e)
		}
		id = l.Id
	}
	seenThreads := map[string]bool{}

	for _, ref := range p.Messages {
		m, e := c.Users.Messages.Get("me", ref.Id).Format("metadata").Context(ctx).Do()
		if e != nil {
			return out, core.PublicError(e)
		}

		item := AutoReplyItem{MessageID: m.Id, ThreadID: m.ThreadId, Action: "skipped"}
		for _, l := range m.LabelIds {
			if l == "SENT" && !in.AllowSelf {
				item.Reason = "self_message"
			}

			if l == id {
				item.Reason = "already_labeled"
			}
		}

		if seenThreads[m.ThreadId] {
			item.Reason = "thread_already_processed"
		}

		if in.SkipBulk == nil || *in.SkipBulk {
			auto := strings.ToLower(header(m.Payload, "Auto-Submitted"))

			prec := strings.ToLower(header(m.Payload, "Precedence"))
			if auto != "" && auto != "no" || prec == "bulk" || prec == "list" || prec == "junk" || header(m.Payload, "List-Id") != "" || header(m.Payload, "List-Unsubscribe") != "" {
				item.Reason = "automated_or_list_mail"
			}
		}

		recipient := header(m.Payload, "Reply-To")
		if recipient == "" {
			recipient = header(m.Payload, "From")
		}

		addr, e := parseMailbox(recipient)
		if e != nil {
			item.Reason = "invalid_reply_address"
		}

		if !in.AllowSelf && (strings.EqualFold(addr, a.Account.Selector) || in.From != "" && strings.EqualFold(addr, in.From)) {
			item.Reason = "self_message"
		}

		if item.Reason != "" {
			out.Items = append(out.Items, item)
			continue
		}

		subject := in.Subject
		if subject == "" {
			subject = header(m.Payload, "Subject")
			if !strings.HasPrefix(strings.ToLower(subject), "re:") {
				subject = "Re: " + subject
			}
		}
		mutated = true

		_, e = s.writeMessage(ctx, a, ComposeInput{MutationInput: in.MutationInput, To: recipient, From: in.From, ReplyTo: in.ReplyTo, Subject: subject, Body: in.Body, BodyHTML: in.BodyHTML, ReplyToMessageID: m.Id, ThreadID: m.ThreadId, additionalHeaders: map[string]string{"Auto-Submitted": "auto-replied", "X-Auto-Response-Suppress": "All"}}, "gmail.autoreply", "", "", true)
		if e != nil {
			return out, core.PublicError(e)
		}

		remove := []string{}
		if in.Archive {
			remove = append(remove, "INBOX")
		}

		if in.MarkRead {
			remove = append(remove, "UNREAD")
		}

		_, e = c.Users.Threads.Modify("me", m.ThreadId, &api.ModifyThreadRequest{AddLabelIds: []string{id}, RemoveLabelIds: remove}).Context(ctx).Do()
		if e != nil {
			return out, core.PublicError(e)
		}
		seenThreads[m.ThreadId] = true
		item.Action = "replied"
		out.Items = append(out.Items, item)
	}

	return out, nil
}
