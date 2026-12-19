package gmail

import (
	"context"
	"fmt"
	htmlpkg "html"
	"net/mail"
	"strings"

	"golang.org/x/net/html"
	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

type ComposeOptions struct {
	HTMLFromText           bool   `json:"html_from_text,omitempty"`
	Signature              bool   `json:"signature,omitempty"`
	SignatureFrom          string `json:"signature_from,omitempty"`
	SignatureText          string `json:"signature_text,omitempty"`
	SignatureHTML          string `json:"signature_html,omitempty"`
	SignatureUploadID      string `json:"signature_upload_id,omitempty"`
	AutoFromAddressedAlias bool   `json:"auto_from_addressed_alias,omitempty"`
}

func (in ComposeOptions) Validate() error {
	if (in.SignatureText != "" || in.SignatureHTML != "" || in.SignatureUploadID != "") && (in.Signature || in.SignatureFrom != "") {
		return invalid("inline signature cannot be combined with signature or signature_from")
	}

	if len(in.SignatureText)+len(in.SignatureHTML) > 1<<20 {
		return invalid("signature exceeds 1 MiB")
	}

	if in.SignatureFrom != "" {
		if _, e := mail.ParseAddress(in.SignatureFrom); e != nil {
			return invalid("invalid signature_from address")
		}
	}

	return nil
}

func textHTML(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, line := range lines {
		lines[i] = `<div dir="auto">` + htmlpkg.EscapeString(line) + `</div>`
	}

	return strings.Join(lines, "\n")
}

func signaturePlain(value string) string {
	token := html.NewTokenizer(strings.NewReader(value))
	var out strings.Builder
	skip := 0

	for {
		switch token.Next() {
		case html.ErrorToken:
			return strings.Join(strings.Fields(out.String()), " ")
		case html.StartTagToken:
			name, _ := token.TagName()
			if string(name) == "script" || string(name) == "style" {
				skip++
			}

			out.WriteByte(' ')
		case html.EndTagToken:
			name, _ := token.TagName()
			if (string(name) == "script" || string(name) == "style") && skip > 0 {
				skip--
			}

			out.WriteByte(' ')
		case html.TextToken:
			if skip == 0 {
				out.Write(token.Text())
			}
		}
	}
}

func allowedFrom(alias *api.SendAs) bool {
	return alias != nil && (alias.IsPrimary || alias.VerificationStatus == "accepted" || alias.VerificationStatus == "")
}

func (s *Service) applyComposeOptions(ctx context.Context, a core.Access, c *api.Service, in *ComposeInput, original *api.Message) error {
	if e := in.ComposeOptions.Validate(); e != nil {
		return e
	}

	if in.AutoFromAddressedAlias && in.From == "" && original != nil {
		selected, e := s.selectAddressedAlias(ctx, a, c, original)
		if e != nil {
			return e
		}
		in.From = selected
	}

	if in.HTMLFromText && in.BodyHTML == "" && in.Body != "" {
		in.BodyHTML = textHTML(in.Body)
	}

	plain, rich := in.SignatureText, in.SignatureHTML
	if in.Signature || in.SignatureFrom != "" {
		if _, e := s.Accounts.Client(a.Account, api.GmailSettingsBasicScope); e != nil {
			return fmt.Errorf("%w", e)
		}

		email := in.SignatureFrom
		if email == "" {
			email = in.From
		}

		if email == "" {
			email = a.Account.Selector
		}

		addr, e := parseMailbox(email)
		if e != nil {
			return invalid("signature address is invalid")
		}

		alias, e := c.Users.Settings.SendAs.Get("me", addr).Context(ctx).Do()
		if e != nil {
			return fmt.Errorf("%w", e)
		}
		rich = alias.Signature
		plain = signaturePlain(rich)
	}

	if plain == "" && rich != "" {
		plain = signaturePlain(rich)
	}

	if rich == "" && plain != "" {
		rich = textHTML(plain)
	}

	if plain != "" {
		in.Body = strings.TrimRight(in.Body, "\r\n") + "\n\n--\n" + plain
	}

	if rich != "" && (in.BodyHTML != "" || strings.TrimSpace(in.Body) == "") {
		in.BodyHTML += "<div dir=\"auto\" class=\"gmail_signature\">" + rich + "</div>"
	}

	return nil
}

func (s *Service) selectAddressedAlias(ctx context.Context, a core.Access, c *api.Service, original *api.Message) (string, error) {
	if _, e := s.Accounts.Client(a.Account, api.GmailSettingsBasicScope); e != nil {
		return "", fmt.Errorf("%w", e)
	}

	aliases, e := c.Users.Settings.SendAs.List("me").Context(ctx).Do()
	if e != nil {
		return "", fmt.Errorf("%w", e)
	}

	to, e := parseAddresses(header(original.Payload, "To"))
	if e != nil {
		return "", e
	}

	cc, e := parseAddresses(header(original.Payload, "Cc"))
	if e != nil {
		return "", e
	}

	for _, recipient := range append(to, cc...) {
		addr, e := parseMailbox(recipient)
		if e != nil {
			continue
		}

		for _, alias := range aliases.SendAs {
			if allowedFrom(alias) && strings.EqualFold(addr, alias.SendAsEmail) {
				return (&mail.Address{Name: alias.DisplayName, Address: alias.SendAsEmail}).String(), nil
			}
		}
	}

	return "", nil
}
