package gmail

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
	"strings"
	"time"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/gmailcontent"
	"github.com/carlos-sarmiento/googs/internal/mailmime"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

const (
	draftUploadModeAppend  = "append"
	draftUploadModeReplace = "replace"
	draftUploadModeClear   = "clear"
	maxMIME                = 25 << 20
)

type draftUploadAttachmentResult struct {
	Filename string `json:"filename"`
	MIMEType string `json:"mime_type"`
	Size     int    `json:"size_bytes"`
	SHA256   string `json:"sha256"`
}

func sha256Hex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

type DraftInput struct {
	Download                bool `json:"download,omitempty"`
	AttachmentMetadata      bool `json:"attachment_metadata,omitempty"`
	UseIndexedAttachmentIDs bool `json:"use_indexed_attachment_ids,omitempty"`
	registry.AccountInput
	DraftID string `json:"draft_id"`
	Format  string `json:"format,omitempty"`
}

func (in DraftInput) Validate() error {
	if (in.AttachmentMetadata || in.Format == "attachment_metadata") && (in.Download || in.Format == "raw") {
		return invalid("attachment metadata mode cannot be combined with downloads or raw format")
	}

	if e := required(in.DraftID); e != nil {
		return e
	}

	switch in.Format {
	case "", formatFull, "raw", "attachment_metadata":
		return nil
	}

	return invalid("invalid draft format")
}

type DraftMutation struct {
	registry.MutationInput
	DraftID string `json:"draft_id"`
}

func (in DraftMutation) Validate() error { return required(in.DraftID) }

type Draft struct {
	DraftID     string                        `json:"draft_id"`
	Message     *Message                      `json:"message,omitempty"`
	Revision    string                        `json:"revision,omitempty"`
	Attachments []draftUploadAttachmentResult `json:"attachments,omitempty"`
	Transfer    *transfers.Metadata           `json:"transfer,omitempty"`
}
type ComposeInput struct {
	registry.MutationInput
	ComposeOptions
	Track             bool     `json:"track,omitempty"`
	TrackSplit        bool     `json:"track_split,omitempty"`
	To                string   `json:"to,omitempty"`
	CC                string   `json:"cc,omitempty"`
	BCC               string   `json:"bcc,omitempty"`
	From              string   `json:"from,omitempty"`
	ReplyTo           string   `json:"reply_to,omitempty"`
	Subject           string   `json:"subject,omitempty"`
	Body              string   `json:"body,omitempty"`
	BodyHTML          string   `json:"body_html,omitempty"`
	BodyUploadID      string   `json:"body_upload_id,omitempty"`
	BodyHTMLUploadID  string   `json:"body_html_upload_id,omitempty"`
	RawUploadID       string   `json:"raw_upload_id,omitempty"`
	ThreadID          string   `json:"thread_id,omitempty"`
	ReplyToMessageID  string   `json:"reply_to_message_id,omitempty"`
	Quote             bool     `json:"quote,omitempty"`
	ReplyAll          bool     `json:"reply_all,omitempty"`
	UploadIDs         []string `json:"upload_ids,omitempty"`
	prepared          []mailmime.Attachment
	additionalHeaders map[string]string
	clearAttachments  bool
	clearReplyContext bool
	present           map[string]bool
}

func (in ComposeInput) Validate() error {
	if in.TrackSplit && !in.Track {
		return invalid("track_split requires track")
	}

	if in.RawUploadID != "" && (in.Track || in.TrackSplit) {
		return invalid("raw_upload_id cannot be combined with tracking")
	}

	if (in.Quote || in.ReplyAll) && in.ReplyToMessageID == "" && in.ThreadID == "" {
		return invalid("quote and reply_all require reply_to_message_id or thread_id")
	}

	if e := in.validateStagedCompose(); e != nil {
		return e
	}

	if e := in.ComposeOptions.Validate(); e != nil {
		return e
	}

	if strings.ContainsAny(in.Subject+in.From+in.ReplyTo, "\r\n") {
		return invalid("header values cannot contain newlines")
	}

	for _, v := range []string{in.To, in.CC, in.BCC, in.From, in.ReplyTo} {
		if _, e := parseAddresses(v); e != nil {
			return e
		}
	}

	if len(in.Body)+len(in.BodyHTML) > 8<<20 {
		return invalid("message body exceeds 8 MiB")
	}

	if len(in.UploadIDs) > 16 {
		return invalid("at most 16 attachments are accepted")
	}

	seen := map[string]bool{}
	for _, id := range in.UploadIDs {
		if id == "" || seen[id] {
			return invalid("upload IDs must be unique and nonempty")
		}
		seen[id] = true
	}

	return nil
}

type DraftUpdateInput struct {
	ComposeInput
	DraftID           string `json:"draft_id"`
	ExpectedRevision  string `json:"expected_revision"`
	ClearAttachments  bool   `json:"clear_attachments,omitempty"`
	ClearReplyContext bool   `json:"clear_reply_context,omitempty"`
	present           map[string]bool
}

func (in *DraftUpdateInput) UnmarshalJSON(data []byte) error {
	type plain DraftUpdateInput

	var value plain
	if e := json.Unmarshal(data, &value); e != nil {
		return wrapErr(e)
	}
	*in = DraftUpdateInput(value)

	var fields map[string]json.RawMessage
	if e := json.Unmarshal(data, &fields); e != nil {
		return wrapErr(e)
	}

	in.present = map[string]bool{}
	for key := range fields {
		in.present[key] = true
	}

	return nil
}

func (in ComposeInput) omitted(field, value string) bool {
	if in.present != nil {
		return !in.present[field]
	}

	return value == ""
}

func (in DraftUpdateInput) Validate() error {
	if e := in.ComposeInput.Validate(); e != nil {
		return e
	}

	if e := required(in.DraftID); e != nil {
		return e
	}

	return revisionValid(in.ExpectedRevision)
}

func revisionValid(v string) error {
	b, e := hex.DecodeString(v)
	if e != nil || len(b) != 32 || v != strings.ToLower(v) {
		return invalid("expected_revision must be lowercase SHA-256 from the latest draft")
	}

	return nil
}

type DraftUploadInput struct {
	registry.MutationInput
	DraftID          string   `json:"draft_id,omitempty"`
	ExpectedRevision string   `json:"expected_revision,omitempty"`
	Mode             string   `json:"mode,omitempty" jsonschema:"enum=,enum=append,enum=replace,enum=clear,description=Attachment mode; omitted or empty means append"`
	To               *string  `json:"to,omitempty"`
	Subject          *string  `json:"subject,omitempty"`
	Body             *string  `json:"body,omitempty"`
	UploadIDs        []string `json:"upload_ids,omitempty"`
}

func (in DraftUploadInput) Validate() error {
	switch in.Mode {
	case "", "append", "replace", "clear":
	default:
		return invalid("mode must be append, replace, or clear")
	}

	if in.Mode == "clear" && len(in.UploadIDs) != 0 {
		return invalid("clear cannot include uploaded files")
	}

	if in.DraftID == "" {
		if in.To == nil || in.Subject == nil || in.Body == nil {
			return invalid("new draft requires to, subject, and body")
		}

		if in.ExpectedRevision != "" {
			return invalid("new draft cannot include expected_revision")
		}

		return (ComposeInput{To: *in.To, Subject: *in.Subject, Body: *in.Body, UploadIDs: in.UploadIDs}).Validate()
	}

	if in.To != nil || in.Subject != nil || in.Body != nil {
		return invalid("attachment update cannot modify message headers or body")
	}

	if e := revisionValid(in.ExpectedRevision); e != nil {
		return e
	}

	if len(in.UploadIDs) > 16 {
		return invalid("at most 16 attachments")
	}

	seen := map[string]bool{}
	for _, id := range in.UploadIDs {
		if id == "" || seen[id] {
			return invalid("upload IDs must be unique and nonempty")
		}
		seen[id] = true
	}

	return nil
}

func (s *Service) ListDrafts(ctx context.Context, a core.Access, in ListInput) (registry.Page[*api.Draft], error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return registry.Page[*api.Draft]{}, e
	}
	limit, _ := pageSize(in.Max)

	return allPages(ctx, in.Page, in.All, in.FailEmpty, func(token string) ([]*api.Draft, string, error) {
		p, e := c.Users.Drafts.List("me").MaxResults(limit).PageToken(token).Context(ctx).Do()
		if e != nil {
			return nil, "", fmt.Errorf("%w", e)
		}

		return p.Drafts, p.NextPageToken, nil
	})
}

func draftRaw(ctx context.Context, c *api.Service, id string) ([]byte, string, error) {
	d, e := c.Users.Drafts.Get("me", id).Format("raw").Context(ctx).Do()
	if e != nil {
		return nil, "", fmt.Errorf("%w", e)
	}

	if d.Message == nil {
		return nil, "", core.E("provider_error", 502, "Gmail omitted draft content")
	}

	raw, e := decode(d.Message.Raw)
	if len(raw) > maxMIME {
		return nil, "", invalid("draft exceeds supported MIME limit")
	}

	return raw, d.Message.ThreadId, e
}

func draftMetadata(id string, raw []byte) (Draft, error) {
	at, e := collectUploadAttachmentMetadata(raw)
	if e != nil {
		return Draft{}, e
	}

	return Draft{DraftID: id, Revision: sha256Hex(raw), Attachments: at}, nil
}

func (s *Service) GetDraft(ctx context.Context, a core.Access, in DraftInput) (Draft, error) {
	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return Draft{}, e
	}

	if in.Format == "attachment_metadata" || in.AttachmentMetadata {
		raw, _, draftRawErr := draftRaw(ctx, c, in.DraftID)
		if draftRawErr != nil {
			return Draft{}, draftRawErr
		}

		return draftMetadata(in.DraftID, raw)
	}

	if in.Format == "raw" {
		m, prepareErr := s.Transfers.PrepareDownloadBounded(ctx, a, "gmail.drafts.get", "gmail", in.DraftID+".eml", "message/rfc822", transfers.GmailMessageMaxBytes, func(job context.Context) (io.ReadCloser, error) {
			raw, _, draftRawErr := draftRaw(job, c, in.DraftID)
			if draftRawErr != nil {
				return nil, draftRawErr
			}

			return io.NopCloser(strings.NewReader(string(raw))), nil
		})
		if prepareErr != nil || !in.Download {
			return Draft{DraftID: in.DraftID, Transfer: &m}, wrapErr(prepareErr)
		}
		in.Format = formatFull
		result, prepareErr := s.GetDraft(ctx, a, in)
		result.Transfer = &m

		return result, prepareErr
	}

	d, e := c.Users.Drafts.Get("me", in.DraftID).Format(formatFull).Context(ctx).Do()
	if e != nil {
		return Draft{}, fmt.Errorf("%w", e)
	}

	v := view(d.Message, true, true, nil)
	if e = s.prepareMessageFiles(ctx, a, &v, d.Message, in.Download, in.UseIndexedAttachmentIDs); e != nil {
		return Draft{}, e
	}

	return Draft{DraftID: d.Id, Message: &v}, nil
}

func (s *Service) DeleteDraft(ctx context.Context, a core.Access, in DraftMutation) (map[string]bool, error) {
	c, e := s.client(ctx, a.Account, api.GmailComposeScope)
	if e != nil {
		return nil, e
	}
	e = c.Users.Drafts.Delete("me", in.DraftID).Context(ctx).Do()

	return map[string]bool{"deleted": e == nil}, wrapErr(e)
}

func (s *Service) SendDraft(ctx context.Context, a core.Access, in DraftMutation) (Message, error) {
	c, e := s.client(ctx, a.Account, api.GmailComposeScope)
	if e != nil {
		return Message{}, e
	}

	m, e := c.Users.Drafts.Send("me", &api.Draft{Id: in.DraftID}).Context(ctx).Do()
	if e != nil {
		return Message{}, fmt.Errorf("%w", e)
	}

	return view(m, false, true, nil), nil
}

// Claims are retained after dispatch if Gmail's outcome is ambiguous, and only
// released back to ready when construction failed before any provider write.
func (s *Service) claim(ctx context.Context, a core.Access, ids []string, operation string) ([]mailmime.Attachment, func(bool, bool) error, error) {
	var claimed []string
	out := []mailmime.Attachment{}
	total := int64(0)
	finish := func(success, knownNoEffect bool) error {
		var combined error
		for _, id := range claimed {
			combined = errors.Join(combined, s.Transfers.FinishUpload(ctx, id, a, success, knownNoEffect))
		}

		return combined
	}

	for _, id := range ids {
		f, m, e := s.Transfers.OpenUpload(ctx, id, a, operation)
		if e != nil {
			_ = finish(false, true)
			return nil, nil, fmt.Errorf("%w", e)
		}

		claimed = append(claimed, id)

		total += m.Size
		if total > 18<<20 {
			_ = f.Close()
			_ = finish(false, true)

			return nil, nil, invalid("combined attachments exceed 18 MiB")
		}
		b, e := io.ReadAll(io.LimitReader(f, m.Size+1))
		_ = f.Close()

		if e != nil || int64(len(b)) != m.Size || sha256Hex(b) != m.SHA256 {
			_ = finish(false, true)
			return nil, nil, core.E("invalid_argument", 400, "staged attachment verification failed")
		}
		out = append(out, mailmime.Attachment{Filename: m.Filename, MIMEType: m.MIMEType, Data: b, DataSet: true})
	}

	return out, finish, nil
}

func compose(a core.Access, in ComposeInput, attachments []mailmime.Attachment, inReplyTo, references string) ([]byte, error) {
	to, e := parseAddresses(in.To)
	if e != nil {
		return nil, e
	}

	cc, e := parseAddresses(in.CC)
	if e != nil {
		return nil, e
	}

	bcc, e := parseAddresses(in.BCC)
	if e != nil {
		return nil, e
	}

	from := in.From
	if from == "" {
		from = a.Account.Selector
	}

	raw, e := mailmime.BuildRFC822(mailmime.Options{From: from, To: to, Cc: cc, Bcc: bcc, ReplyTo: in.ReplyTo, Subject: in.Subject, Body: in.Body, BodyHTML: in.BodyHTML, InReplyTo: inReplyTo, References: references, Attachments: attachments, AdditionalHeaders: in.additionalHeaders}, mailmime.Config{AllowMissingTo: true, DateLocation: time.UTC, Now: time.Now, Random: rand.Reader})
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if len(raw) > maxMIME {
		return nil, invalid("message exceeds 25 MiB MIME limit")
	}

	return raw, nil
}

func (s *Service) writeMessage(ctx context.Context, a core.Access, in ComposeInput, operation, draftID, expected string, send bool) (value any, retErr error) {
	if (!send || operation != "gmail.send") && (in.Track || in.TrackSplit) {
		return nil, core.BeforeEffect(invalid("tracking is available only for gmail.send"))
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	providerDispatched := false
	defer func() {
		if retErr != nil && !providerDispatched {
			retErr = core.BeforeEffect(retErr)
		}
	}()

	stagedRaw, finishStaged, e := s.readComposeUploads(ctx, a, &in, operation)
	if e != nil {
		return nil, e
	}

	defer func() {
		if finishStagedErr := finishStaged(retErr == nil, !providerDispatched); finishStagedErr != nil {
			retErr = errors.Join(retErr, finishStagedErr)
		}
	}()

	if draftID != "" {
		s.draftMu.Lock()
		defer s.draftMu.Unlock()
	}

	scope := api.GmailComposeScope
	if send {
		scope = api.GmailSendScope
	}

	c, e := s.client(ctx, a.Account, scope)
	if e != nil {
		return nil, e
	}
	inReplyTo, references := "", ""
	var replyOriginal *api.Message

	if draftID != "" {
		if inReplyTo, references, e = applyDraftBase(ctx, c, &in, draftID, expected); e != nil {
			return nil, e
		}
	}

	if in.ReplyToMessageID == "" && in.ThreadID != "" && in.RawUploadID == "" && (draftID == "" || in.Quote || in.ReplyAll) {
		if e = s.resolveThreadReply(ctx, a, c, &in); e != nil {
			return nil, e
		}
	}

	if in.ReplyToMessageID != "" {
		if replyOriginal, inReplyTo, references, e = s.applyReplyTarget(ctx, a, c, &in); e != nil {
			return nil, e
		}
	}

	if e = s.applyComposeOptions(ctx, a, c, &in, replyOriginal); e != nil {
		return nil, e
	}

	if in.Quote && replyOriginal != nil {
		if e = s.applyQuote(ctx, c, &in, replyOriginal); e != nil {
			return nil, e
		}
	}

	if send && strings.TrimSpace(in.To+in.CC+in.BCC) == "" {
		return nil, invalid("sending requires recipients")
	}

	attached, finish, e := s.claim(ctx, a, in.UploadIDs, operation)
	if e != nil {
		return nil, e
	}

	dispatched, success := false, false
	defer func() {
		if err := finish(success, !dispatched); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()

	if in.Track {
		messages, results, err := s.prepareTracked(a, in, append(attached, in.prepared...), inReplyTo, references)
		if err != nil {
			return nil, err
		}

		for i, message := range messages {
			dispatched, providerDispatched = true, true

			sent, err := c.Users.Messages.Send("me", message).Context(ctx).Do()
			if err != nil {
				return results[:i], core.E("partial_effect", 502, fmt.Sprintf("tracked send stopped after %d confirmed sends; next send may have succeeded; do not repeat the full request", i))
			}
			results[i].Message = view(sent, false, true, nil)
		}
		success = true

		return results, nil
	}

	raw := stagedRaw
	if raw == nil {
		raw, e = compose(a, in, append(attached, in.prepared...), inReplyTo, references)
	}

	if e != nil {
		return nil, e
	}
	m := &api.Message{Raw: base64.RawURLEncoding.EncodeToString(raw), ThreadId: in.ThreadID}
	dispatched = true
	providerDispatched = true

	if send {
		result, sendErr := c.Users.Messages.Send("me", m).Context(ctx).Do()

		success = sendErr == nil
		if sendErr != nil {
			return nil, fmt.Errorf("%w", sendErr)
		}

		return view(result, false, true, nil), nil
	}

	var d *api.Draft
	if draftID == "" {
		d, e = c.Users.Drafts.Create("me", &api.Draft{Message: m}).Context(ctx).Do()
	} else {
		d, e = c.Users.Drafts.Update("me", draftID, &api.Draft{Message: m}).Context(ctx).Do()
	}

	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if d.Id == "" {
		return nil, core.E("provider_error", 502, "Gmail omitted the written draft ID")
	}

	stored, _, e := draftRaw(ctx, c, d.Id)
	if e != nil {
		return nil, e
	}
	result, e := draftMetadata(d.Id, stored)
	success = e == nil

	return result, e
}

// applyDraftBase fills omitted compose fields from the draft being replaced and
// returns its reply headers.
func applyDraftBase(ctx context.Context, c *api.Service, in *ComposeInput, draftID, expected string) (inReplyTo, references string, err error) {
	old, oldThread, draftRawErr := draftRaw(ctx, c, draftID)
	if draftRawErr != nil {
		return "", "", draftRawErr
	}

	if sha256Hex(old) != expected {
		return "", "", core.E("conflict", 409, "draft changed since it was read")
	}

	preserved, plain, html, headers, draftRawErr := draftComponents(old, in.clearAttachments)
	if draftRawErr != nil {
		return "", "", draftRawErr
	}

	in.prepared = append(in.prepared, preserved...)
	if in.omitted("body", in.Body) && in.omitted("body_html", in.BodyHTML) {
		in.Body, in.BodyHTML = plain, html
	}

	if in.omitted("subject", in.Subject) {
		in.Subject = uploadHeaderValue(headers, "Subject")
	}

	if in.omitted("to", in.To) {
		in.To = uploadHeaderValue(headers, "To")
	}

	if in.omitted("cc", in.CC) {
		in.CC = uploadHeaderValue(headers, "Cc")
	}

	if in.omitted("bcc", in.BCC) {
		in.BCC = uploadHeaderValue(headers, "Bcc")
	}

	if in.omitted("from", in.From) {
		in.From = uploadHeaderValue(headers, "From")
	}

	if in.omitted("reply_to", in.ReplyTo) {
		in.ReplyTo = uploadHeaderValue(headers, "Reply-To")
	}

	if !in.clearReplyContext {
		if in.omitted("thread_id", in.ThreadID) {
			in.ThreadID = oldThread
		}
		inReplyTo = uploadHeaderValue(headers, "In-Reply-To")
		references = uploadHeaderValue(headers, "References")
	}

	return inReplyTo, references, nil
}

// resolveThreadReply points a thread reply at the thread's latest message.
func (s *Service) resolveThreadReply(ctx context.Context, a core.Access, c *api.Service, in *ComposeInput) error {
	if _, e := s.Accounts.Client(a.Account, api.GmailReadonlyScope); e != nil {
		return fmt.Errorf("%w", e)
	}

	thread, getErr := c.Users.Threads.Get("me", in.ThreadID).Format("metadata").Context(ctx).Do()
	if getErr != nil {
		return fmt.Errorf("%w", getErr)
	}

	var latest *api.Message
	for _, message := range thread.Messages {
		if message != nil && (latest == nil || message.InternalDate >= latest.InternalDate) {
			latest = message
		}
	}

	if latest == nil || latest.Id == "" {
		return invalid("reply thread contains no messages")
	}
	in.ReplyToMessageID = latest.Id

	return nil
}

// applyReplyTarget loads the message being replied to, fills the reply
// recipients and subject, and returns the message and its reply headers.
func (s *Service) applyReplyTarget(ctx context.Context, a core.Access, c *api.Service, in *ComposeInput) (*api.Message, string, string, error) {
	if _, e := s.Accounts.Client(a.Account, api.GmailReadonlyScope); e != nil {
		return nil, "", "", fmt.Errorf("%w", e)
	}

	format := "metadata"
	if in.Quote {
		format = formatFull
	}

	original, getErr := c.Users.Messages.Get("me", in.ReplyToMessageID).Format(format).Context(ctx).Do()
	if getErr != nil {
		return nil, "", "", fmt.Errorf("%w", getErr)
	}
	inReplyTo := header(original.Payload, "Message-ID")

	references := strings.TrimSpace(header(original.Payload, "References") + " " + inReplyTo)
	if in.ThreadID != "" && in.ThreadID != original.ThreadId {
		return nil, "", "", invalid("thread_id conflicts with reply target")
	}

	in.ThreadID = original.ThreadId
	if in.ReplyAll || strings.TrimSpace(in.To+in.CC+in.BCC) == "" {
		sender := header(original.Payload, "Reply-To")
		if sender == "" {
			sender = header(original.Payload, "From")
		}

		to, senderErr := parseAddresses(sender)
		if senderErr != nil {
			return nil, "", "", senderErr
		}
		var cc []string

		if in.ReplyAll {
			more, parseAddressesErr := parseAddresses(header(original.Payload, "To"))
			if parseAddressesErr != nil {
				return nil, "", "", parseAddressesErr
			}

			to = append(to, more...)

			cc, parseAddressesErr = parseAddresses(header(original.Payload, "Cc"))
			if parseAddressesErr != nil {
				return nil, "", "", parseAddressesErr
			}
		}

		self := map[string]bool{strings.ToLower(a.Account.Selector): true}
		if from, parseMailboxErr := parseMailbox(in.From); parseMailboxErr == nil {
			self[strings.ToLower(from)] = true
		}

		lists, senderErr := moveReplyRecipients(to, cc, in.To, in.CC, in.BCC, nil, self)
		if senderErr != nil {
			return nil, "", "", senderErr
		}
		in.To, in.CC, in.BCC = strings.Join(lists[0], ", "), strings.Join(lists[1], ", "), strings.Join(lists[2], ", ")
	}

	if in.Subject == "" {
		in.Subject = header(original.Payload, "Subject")
		if !strings.HasPrefix(strings.ToLower(in.Subject), "re:") {
			in.Subject = "Re: " + in.Subject
		}
	}

	return original, inReplyTo, references, nil
}

// applyQuote appends the quoted original message to the reply body.
func (s *Service) applyQuote(ctx context.Context, c *api.Service, in *ComposeInput, replyOriginal *api.Message) error {
	quoted, isHTML := gmailcontent.BestBodyForDisplay(replyOriginal.Payload)

	plain := quoted
	if isHTML {
		var inline []mailmime.Attachment
		var e error

		quoted, inline, e = s.quoteInlineImages(ctx, c, replyOriginal, quoted, "")
		if e != nil {
			return e
		}

		in.prepared = append(in.prepared, inline...)
		plain = sanitize(quoted, true)

		if in.BodyHTML == "" {
			in.BodyHTML = textHTML(in.Body)
		}
		in.BodyHTML += "<blockquote>" + quoted + "</blockquote>"
	} else if quoted != "" && in.BodyHTML != "" {
		in.BodyHTML += "<blockquote>" + textHTML(quoted) + "</blockquote>"
	}

	if plain != "" {
		in.Body += "\n\n> " + strings.ReplaceAll(plain, "\n", "\n> ")
	}

	return nil
}

func (s *Service) CreateDraft(ctx context.Context, a core.Access, in ComposeInput) (any, error) {
	return s.writeMessage(ctx, a, in, "gmail.drafts.create", "", "", false)
}

func (s *Service) UpdateDraft(ctx context.Context, a core.Access, in DraftUpdateInput) (any, error) {
	in.ComposeInput.present = in.present
	in.clearAttachments = in.ClearAttachments
	in.clearReplyContext = in.ClearReplyContext

	return s.writeMessage(ctx, a, in.ComposeInput, "gmail.drafts.update", in.DraftID, in.ExpectedRevision, false)
}

func (s *Service) Send(ctx context.Context, a core.Access, in ComposeInput) (any, error) {
	if in.RawUploadID == "" && in.ReplyToMessageID == "" && in.ThreadID == "" && strings.TrimSpace(in.To+in.CC+in.BCC) == "" {
		return nil, invalid("sending requires at least one recipient")
	}

	return s.writeMessage(ctx, a, in, "gmail.send", "", "", true)
}

func (s *Service) UploadDraft(ctx context.Context, a core.Access, in DraftUploadInput) (value any, retErr error) {
	if in.DraftID == "" {
		return s.writeMessage(ctx, a, ComposeInput{MutationInput: in.MutationInput, To: *in.To, Subject: *in.Subject, Body: *in.Body, UploadIDs: in.UploadIDs}, "gmail.drafts.upload", "", "", false)
	}

	providerDispatched := false
	defer func() {
		if retErr != nil && !providerDispatched {
			retErr = core.BeforeEffect(retErr)
		}
	}()

	s.draftMu.Lock()
	defer s.draftMu.Unlock()

	c, e := s.client(ctx, a.Account, api.GmailComposeScope)
	if e != nil {
		return nil, e
	}

	raw, threadID, e := draftRaw(ctx, c, in.DraftID)
	if e != nil {
		return nil, e
	}

	if sha256Hex(raw) != in.ExpectedRevision {
		return nil, core.E("conflict", 409, "draft changed since it was read")
	}

	mode := in.Mode
	if mode == "" {
		mode = "append"
	}

	attached, finish, e := s.claim(ctx, a, in.UploadIDs, "gmail.drafts.upload")
	if e != nil {
		return nil, e
	}

	dispatched, success := false, false
	defer func() {
		if err := finish(success, !dispatched); err != nil {
			retErr = errors.Join(retErr, err)
		}
	}()
	parts := [][]byte{}

	eol := "\r\n"
	if !strings.Contains(string(raw[:min(len(raw), 4096)]), "\r\n") {
		eol = "\n"
	}

	for _, att := range attached {
		parts = append(parts, buildUploadAttachmentPart(eol, att.Filename, att.MIMEType, att.Data))
	}

	next, changed, e := transformDraftUploadMIME(raw, mode, parts)
	if e != nil {
		return nil, e
	}

	if len(next) > maxMIME {
		return nil, invalid("resulting MIME exceeds 25 MiB")
	}

	if !changed {
		success = true
		return draftMetadata(in.DraftID, raw)
	}
	dispatched = true
	providerDispatched = true

	_, e = c.Users.Drafts.Update("me", in.DraftID, &api.Draft{Message: &api.Message{Raw: base64.RawURLEncoding.EncodeToString(next), ThreadId: threadID}}).Context(ctx).Do()
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	stored, _, e := draftRaw(ctx, c, in.DraftID)
	if e != nil {
		return nil, e
	}
	result, e := draftMetadata(in.DraftID, stored)
	success = e == nil

	return result, e
}

// Decode existing draft components without ever exposing binary MIME through MCP.
// Clear removes explicit attachments but retains CID resources needed by HTML.
func draftComponents(raw []byte, clearAttachments bool) ([]mailmime.Attachment, string, string, []uploadRawHeader, error) {
	budget := draftUploadMaxParts

	root, e := parseUploadMimeNode(raw, 0, &budget)
	if e != nil {
		return nil, "", "", nil, e
	}
	result := []mailmime.Attachment{}
	plain, html := "", ""
	var visit func(*uploadMimeNode, int, bool) error

	visit = func(node *uploadMimeNode, depth int, inMultipart bool) error {
		if node.multipart {
			for _, part := range node.parts {
				budget--
				if budget < 0 {
					return errUploadMalformed
				}

				child, parseUploadMimeNodeErr := parseUploadMimeNode(part, depth+1, &budget)
				if parseUploadMimeNodeErr != nil {
					return parseUploadMimeNodeErr
				}

				if parseUploadMimeNodeErr = visit(child, depth+1, true); parseUploadMimeNodeErr != nil {
					return parseUploadMimeNodeErr
				}
			}

			return nil
		}

		info, classifyUploadPartErr := classifyUploadPart(node.headers)
		if classifyUploadPartErr != nil {
			return classifyUploadPartErr
		}

		if clearAttachments && info.attachment {
			return nil
		}

		content, classifyUploadPartErr := decodeUploadPartContent(node, inMultipart)
		if classifyUploadPartErr != nil {
			return classifyUploadPartErr
		}

		if info.attachment || info.inlineCID {
			name := info.filename
			if name == "" {
				name = "inline"
			}
			result = append(result, mailmime.Attachment{Filename: name, MIMEType: info.mediaType, Data: content, DataSet: true, Inline: info.inlineCID, ContentID: strings.Trim(uploadHeaderValue(node.headers, "Content-ID"), "<>"), ContentLocation: uploadHeaderValue(node.headers, "Content-Location")})

			return nil
		}

		switch info.mediaType {
		case "", "text/plain":
			if plain == "" {
				plain = string(content)
			}
		case "text/html":
			if html == "" {
				html = string(content)
			}
		}

		return nil
	}
	if e = visit(root, 0, false); e != nil {
		return nil, "", "", nil, e
	}

	return result, plain, html, root.headers, nil
}
