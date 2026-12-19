package gmail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type RawInput struct {
	MessageInput
	Pretty bool `json:"pretty,omitempty"`
}

// Validate rejects body_format: the raw export is Gmail's native JSON with
// every MIME part, so there is no single body to choose.
func (in RawInput) Validate() error {
	if in.BodyFormat != "" {
		return invalid("body_format is not supported by the raw message export")
	}

	return in.MessageInput.Validate()
}

// Raw preserves Gmail's native API response as an owned JSON download. Embedded
// RFC822/attachment fields never travel as base64 bytes in the MCP response.
func (s *Service) Raw(ctx context.Context, a core.Access, in RawInput) (transfers.Metadata, error) {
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

	format := in.Format
	if format == "" {
		format = formatFull
	}

	return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "gmail.raw", "gmail", "message.json", "application/json", transfers.GmailJSONMaxBytes, func(job context.Context) (io.ReadCloser, error) {
		m, e := c.Users.Messages.Get("me", in.MessageID).Format(format).MetadataHeaders(in.Headers...).Context(job).Do()
		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		var data []byte
		if in.Pretty {
			data, e = json.MarshalIndent(m, "", "  ")
		} else {
			data, e = json.Marshal(m)
		}

		if e != nil {
			return nil, fmt.Errorf("%w", e)
		}

		return io.NopCloser(bytes.NewReader(data)), nil
	}))
}
