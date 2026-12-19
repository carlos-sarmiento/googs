package gmail

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/mail"
	"unicode/utf8"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func (in ComposeInput) validateStagedCompose() error {
	if in.BodyUploadID != "" && in.Body != "" || in.BodyHTMLUploadID != "" && in.BodyHTML != "" {
		return invalid("inline body and matching staged body input are mutually exclusive")
	}

	if in.SignatureUploadID != "" && (in.SignatureText != "" || in.SignatureHTML != "") {
		return invalid("signature upload and inline signature are mutually exclusive")
	}

	if in.RawUploadID != "" && (in.To != "" || in.CC != "" || in.BCC != "" || in.From != "" || in.ReplyTo != "" || in.Subject != "" || in.Body != "" || in.BodyHTML != "" || in.BodyUploadID != "" || in.BodyHTMLUploadID != "" || in.SignatureUploadID != "" || in.Signature || in.SignatureFrom != "" || in.SignatureText != "" || in.SignatureHTML != "" || in.HTMLFromText || in.AutoFromAddressedAlias || in.ReplyToMessageID != "" || in.Quote || in.ReplyAll || len(in.UploadIDs) > 0) {
		return invalid("raw_upload_id cannot be combined with composed headers, body, signature or attachments")
	}
	seen := map[string]bool{}

	for _, id := range append(append([]string{}, in.UploadIDs...), in.RawUploadID, in.BodyUploadID, in.BodyHTMLUploadID, in.SignatureUploadID) {
		if id == "" {
			continue
		}

		if seen[id] {
			return invalid("staged inputs must use distinct upload IDs")
		}
		seen[id] = true
	}

	return nil
}

func (s *Service) readComposeUploads(ctx context.Context, a core.Access, in *ComposeInput, operation string) (raw []byte, finish func(bool, bool) error, err error) {
	var claimed []string
	finish = func(success, noEffect bool) error {
		var joinErr error
		for _, id := range claimed {
			joinErr = errors.Join(joinErr, s.Transfers.FinishUpload(ctx, id, a, success, noEffect))
		}

		return joinErr
	}

	defer func() {
		if err != nil {
			err = errors.Join(err, finish(false, true))
		}
	}()

	if err = in.validateStagedCompose(); err != nil {
		return
	}

	for _, field := range []struct {
		id       string
		limit    int64
		target   *string
		presence string
		raw      bool
	}{
		{in.BodyUploadID, 8 << 20, &in.Body, "body", false}, {in.BodyHTMLUploadID, 8 << 20, &in.BodyHTML, "body_html", false}, {in.SignatureUploadID, 1 << 20, &in.SignatureHTML, "", false}, {in.RawUploadID, maxMIME, nil, "", true},
	} {
		if field.id == "" {
			continue
		}

		if s.Transfers == nil {
			err = invalid("staged input storage unavailable")
			return
		}

		f, _, e := s.Transfers.OpenUpload(ctx, field.id, a, operation)
		if e != nil {
			err = e
			return
		}

		claimed = append(claimed, field.id)
		data, e := io.ReadAll(io.LimitReader(f, field.limit+1))
		_ = f.Close()

		if e != nil {
			err = e
			return
		}

		if int64(len(data)) > field.limit {
			err = invalid("staged input exceeds size limit")
			return
		}

		if field.raw {
			message, e := mail.ReadMessage(bytes.NewReader(data))
			if e != nil {
				err = invalid("raw upload is not a valid RFC822 message")
				return
			}

			in.To, in.CC, in.BCC = message.Header.Get("To"), message.Header.Get("Cc"), message.Header.Get("Bcc")
			for _, header := range []string{in.To, in.CC, in.BCC} {
				if _, e = parseAddresses(header); e != nil {
					err = e
					return
				}
			}
			raw = data
		} else {
			if !utf8.Valid(data) {
				err = invalid("staged text must be valid UTF-8")
				return
			}

			*field.target = string(data)
			if in.present != nil && field.presence != "" {
				in.present[field.presence] = true
			}
		}
	}

	if len(in.Body)+len(in.BodyHTML) > 8<<20 {
		err = invalid("combined staged body exceeds 8 MiB")
		return
	}
	// The signature has been resolved, so normal option validation sees inline HTML.
	in.SignatureUploadID = ""

	return
}
