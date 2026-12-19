package gmail

import (
	"context"
	"errors"
	"fmt"
	"html"
	"strings"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/gmailcontent"
	"github.com/carlos-sarmiento/googs/internal/mailmime"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type ReplyInput struct {
	registry.MutationInput
	ComposeOptions
	MessageID           string   `json:"message_id"`
	To                  string   `json:"to,omitempty"`
	CC                  string   `json:"cc,omitempty"`
	BCC                 string   `json:"bcc,omitempty"`
	From                string   `json:"from,omitempty"`
	Subject             string   `json:"subject,omitempty"`
	Body                string   `json:"body,omitempty"`
	BodyHTML            string   `json:"body_html,omitempty"`
	BodyUploadID        string   `json:"body_upload_id,omitempty"`
	BodyHTMLUploadID    string   `json:"body_html_upload_id,omitempty"`
	MissingInlineImages string   `json:"missing_inline_images,omitempty"`
	NoQuote             bool     `json:"no_quote,omitempty"`
	Remove              []string `json:"remove,omitempty"`
	UploadIDs           []string `json:"upload_ids,omitempty"`
}

func (in ReplyInput) Validate() error {
	if in.NoQuote && in.MissingInlineImages == "placeholder" {
		return invalid("missing image placeholders require quoted content")
	}

	if in.MissingInlineImages != "" && in.MissingInlineImages != "error" && in.MissingInlineImages != "placeholder" {
		return invalid("missing_inline_images must be error or placeholder")
	}

	if e := required(in.MessageID); e != nil {
		return e
	}

	subject := in.Subject
	if subject == "" {
		subject = "reply"
	}

	return (ComposeInput{ComposeOptions: in.ComposeOptions, To: in.To, CC: in.CC, BCC: in.BCC, From: in.From, Subject: subject, Body: in.Body, BodyHTML: in.BodyHTML, BodyUploadID: in.BodyUploadID, BodyHTMLUploadID: in.BodyHTMLUploadID, UploadIDs: in.UploadIDs}).Validate()
}

func (s *Service) reply(ctx context.Context, a core.Access, in ReplyInput, all, send bool) (value any, retErr error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if send && in.MissingInlineImages == "placeholder" {
		return nil, core.BeforeEffect(invalid("missing image placeholders are available only for drafts"))
	}
	operation := replyOperation(all, send)
	content := ComposeInput{ComposeOptions: in.ComposeOptions, Body: in.Body, BodyHTML: in.BodyHTML, BodyUploadID: in.BodyUploadID, BodyHTMLUploadID: in.BodyHTMLUploadID}

	_, finish, e := s.readComposeUploads(ctx, a, &content, operation)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	defer func() {
		var before *core.BeforeEffectError
		retErr = errors.Join(retErr, finish(retErr == nil, errors.As(retErr, &before)))
	}()
	in.Body, in.BodyHTML, in.ComposeOptions = content.Body, content.BodyHTML, content.ComposeOptions

	return s.replyResolved(ctx, a, in, all, send)
}

func replyOperation(all, send bool) string {
	operation := "gmail.drafts.reply"
	if send {
		operation = "gmail.reply"
	}

	if all {
		operation += "-all"
	}

	return operation
}

func (s *Service) replyResolved(ctx context.Context, a core.Access, in ReplyInput, all, send bool) (value any, retErr error) {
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

	if in.AutoFromAddressedAlias && in.From == "" {
		in.From, e = s.selectAddressedAlias(ctx, a, c, original)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
	}

	from := header(original.Payload, "Reply-To")
	if from == "" {
		from = header(original.Payload, "From")
	}

	to, e := parseAddresses(from)
	if e != nil {
		return nil, e
	}
	cc := []string{}

	if all {
		oldTo, parseAddressesErr := parseAddresses(header(original.Payload, "To"))
		if parseAddressesErr != nil {
			return nil, parseAddressesErr
		}

		to = append(to, oldTo...)

		cc, parseAddressesErr = parseAddresses(header(original.Payload, "Cc"))
		if parseAddressesErr != nil {
			return nil, parseAddressesErr
		}
	}
	self := map[string]bool{strings.ToLower(a.Account.Selector): true}

	if in.From != "" {
		if address, parseMailboxErr := parseMailbox(in.From); parseMailboxErr == nil {
			self[strings.ToLower(address)] = true
		}
	}
	// A reply to one's own sent message targets the original recipients.
	if sender, parseMailboxErr := parseMailbox(from); parseMailboxErr == nil && self[strings.ToLower(sender)] && !all {
		to, parseMailboxErr = parseAddresses(header(original.Payload, "To"))
		if parseMailboxErr != nil {
			return nil, parseMailboxErr
		}

		cc, parseMailboxErr = parseAddresses(header(original.Payload, "Cc"))
		if parseMailboxErr != nil {
			return nil, parseMailboxErr
		}
	}

	recipients, e := moveReplyRecipients(to, cc, in.To, in.CC, in.BCC, in.Remove, self)
	if e != nil {
		return nil, e
	}
	to, cc = recipients[0], recipients[1]
	bcc := strings.Join(recipients[2], ", ")

	subject := in.Subject
	if subject == "" {
		subject = header(original.Payload, "Subject")
		if !strings.HasPrefix(strings.ToLower(subject), "re:") {
			subject = "Re: " + subject
		}
	}

	options := ComposeInput{ComposeOptions: in.ComposeOptions, From: in.From, Body: in.Body, BodyHTML: in.BodyHTML}
	if e = s.applyComposeOptions(ctx, a, c, &options, original); e != nil {
		return nil, e
	}
	body, bodyHTML := options.Body, options.BodyHTML
	var prepared []mailmime.Attachment

	if !in.NoQuote {
		quoted, isHTML := gmailcontent.BestBodyForDisplay(original.Payload)

		plain := quoted
		if isHTML {
			quoted, prepared, e = s.quoteInlineImages(ctx, c, original, quoted, in.MissingInlineImages)
			if e != nil {
				return nil, e
			}
			plain = sanitize(quoted, true)

			if bodyHTML == "" {
				bodyHTML = textHTML(body)
			}
			bodyHTML += "<blockquote>" + quoted + "</blockquote>"
		} else if quoted != "" && bodyHTML != "" {
			bodyHTML += "<blockquote><pre>" + html.EscapeString(quoted) + "</pre></blockquote>"
		}

		if plain != "" {
			body += "\n\n> " + strings.ReplaceAll(plain, "\n", "\n> ")
		}
	}

	operation := "gmail.drafts.reply"
	if all {
		operation += "-all"
	}

	if send {
		operation = "gmail.reply"
		if all {
			operation += "-all"
		}
	}
	callingWrite = true

	return s.writeMessage(ctx, a, ComposeInput{prepared: prepared, MutationInput: in.MutationInput, To: strings.Join(to, ", "), CC: strings.Join(cc, ", "), BCC: bcc, From: in.From, Subject: subject, Body: body, BodyHTML: bodyHTML, ThreadID: original.ThreadId, ReplyToMessageID: in.MessageID, UploadIDs: in.UploadIDs}, operation, "", "", send)
}

func moveReplyRecipients(to, cc []string, addTo, addCC, addBCC string, remove []string, self map[string]bool) ([3][]string, error) {
	lists := [3][]string{to, cc, {}}
	key := func(value string) string {
		address, e := parseMailbox(value)
		if e != nil {
			return ""
		}

		return strings.ToLower(address)
	}
	drop := func(address string) {
		for i := range lists {
			out := lists[i][:0]
			for _, v := range lists[i] {
				if key(v) != address {
					out = append(out, v)
				}
			}
			lists[i] = out
		}
	}

	for destination, values := range []string{addTo, addCC, addBCC} {
		parsed, e := parseAddresses(values)
		if e != nil {
			return lists, e
		}

		for _, v := range parsed {
			drop(key(v))
			lists[destination] = append(lists[destination], v)
		}
	}

	for _, value := range remove {
		parsed, e := parseAddresses(value)
		if e != nil {
			return lists, e
		}

		for _, v := range parsed {
			drop(key(v))
		}
	}
	seen := map[string]bool{}

	for i := range lists {
		out := lists[i][:0]
		for _, v := range lists[i] {
			address := key(v)
			if address != "" && !self[address] && !seen[address] {
				out = append(out, v)
				seen[address] = true
			}
		}
		lists[i] = out
	}

	return lists, nil
}
