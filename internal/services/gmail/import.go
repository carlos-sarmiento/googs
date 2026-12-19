package gmail

import (
	"context"
	"fmt"
	"net/mail"

	api "google.golang.org/api/gmail/v1"
	gapi "google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type ImportInput struct {
	registry.MutationInput
	UploadID           string   `json:"upload_id"`
	Labels             []string `json:"labels,omitempty"`
	InternalDateSource string   `json:"internal_date_source,omitempty"`
	NeverMarkSpam      bool     `json:"never_mark_spam,omitempty"`
	ProcessForCalendar bool     `json:"process_for_calendar,omitempty"`
}

func (in ImportInput) Validate() error {
	if e := required(in.UploadID); e != nil {
		return e
	}

	switch in.InternalDateSource {
	case "", "dateHeader", "receivedTime":
		return nil
	}

	return invalid("internal_date_source must be dateHeader or receivedTime")
}

func (s *Service) Import(ctx context.Context, a core.Access, in ImportInput) (out Message, retErr error) {
	dispatched := false
	defer func() {
		if retErr != nil && !dispatched {
			retErr = core.BeforeEffect(retErr)
		}
	}()

	if e := in.Validate(); e != nil {
		return Message{}, e
	}

	if s.Transfers == nil {
		return Message{}, invalid("staged input storage unavailable")
	}

	c, e := s.client(ctx, a.Account, api.GmailInsertScope)
	if e != nil {
		return Message{}, e
	}

	labels := in.Labels
	if len(labels) > 0 {
		labelClient, clientErr := s.client(ctx, a.Account, api.GmailLabelsScope)
		if clientErr != nil {
			return Message{}, clientErr
		}

		labels, clientErr = resolveLabels(ctx, labelClient, labels)
		if clientErr != nil {
			return Message{}, clientErr
		}
	}

	f, m, e := s.Transfers.OpenUpload(ctx, in.UploadID, a, "gmail.import")
	if e != nil {
		return Message{}, fmt.Errorf("%w", e)
	}
	defer f.Close()
	defer func() {
		if retErr != nil && !dispatched {
			_ = s.Transfers.FinishUpload(ctx, in.UploadID, a, false, true)
		}
	}()

	if m.Size > maxMIME {
		return Message{}, invalid("raw message exceeds 25 MiB")
	}

	if _, readMessageErr := mail.ReadMessage(f); readMessageErr != nil {
		return Message{}, invalid("raw upload is not a valid RFC822 message")
	}

	if _, seekErr := f.Seek(0, 0); seekErr != nil {
		return Message{}, fmt.Errorf("%w", seekErr)
	}

	dateSource := in.InternalDateSource
	if dateSource == "" {
		dateSource = "dateHeader"
	}
	dispatched = true

	msg, e := c.Users.Messages.Import("me", &api.Message{LabelIds: labels}).InternalDateSource(dateSource).NeverMarkSpam(in.NeverMarkSpam).ProcessForCalendar(in.ProcessForCalendar).Media(f, gapi.ContentType("message/rfc822"), gapi.ChunkSize(0)).Context(ctx).Do()
	if e != nil {
		return Message{}, fmt.Errorf("%w", e)
	}

	if e = s.Transfers.FinishUpload(ctx, in.UploadID, a, true, false); e != nil {
		return Message{}, fmt.Errorf("%w", e)
	}

	return view(msg, false, true, nil), nil
}
