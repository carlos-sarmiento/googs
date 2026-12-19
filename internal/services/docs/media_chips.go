package docs

import (
	"context"
	"net/url"
	"time"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docssed"
)

type MediaChipInput struct {
	PlanMutationInput
	DocumentID         string `json:"document_id"`
	Tab                string `json:"tab,omitempty"`
	Index              *int64 `json:"index,omitempty"`
	AtEnd              bool   `json:"at_end,omitempty"`
	At                 string `json:"at,omitempty"`
	Occurrence         *int   `json:"occurrence,omitempty"`
	MatchCase          bool   `json:"match_case,omitempty"`
	Date               string `json:"date,omitempty"`
	Format             string `json:"format,omitempty"`
	FileID             string `json:"file_id,omitempty"`
	PlanOnly           bool   `json:"plan_only,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in MediaChipInput) Validate() error {
	if in.AtEnd && (in.Index != nil || in.At != "") {
		return invalid("at_end conflicts with index or at")
	}

	return (UpdateInput{DocumentID: in.DocumentID, Index: in.Index, At: in.At, Occurrence: in.Occurrence, MatchCase: in.MatchCase}).Validate()
}

func (s *Service) mediaChip(ctx context.Context, a core.Access, in MediaChipInput, kind string) (*PlannedDocBatch, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	var request *api.Request

	switch kind {
	case "date":
		if in.FileID != "" || in.At != "" || in.Occurrence != nil || in.MatchCase {
			return nil, core.BeforeEffect(invalid("date chip does not accept file or anchor controls"))
		}

		date, e := time.Parse("2006-01-02", in.Date)
		if e != nil {
			return nil, core.BeforeEffect(invalid("date must be YYYY-MM-DD"))
		}

		format := map[string]string{"": "DATE_FORMAT_MONTH_DAY_YEAR_ABBREVIATED", "abbreviated": "DATE_FORMAT_MONTH_DAY_YEAR_ABBREVIATED", "full": "DATE_FORMAT_MONTH_DAY_FULL", "iso": "DATE_FORMAT_ISO8601"}[in.Format]
		if format == "" {
			return nil, core.BeforeEffect(invalid("format must be abbreviated, full or iso"))
		}
		request = &api.Request{InsertDate: &api.InsertDateRequest{DateElementProperties: &api.DateElementProperties{Timestamp: date.UTC().Format(time.RFC3339), DateFormat: format, TimeFormat: "TIME_FORMAT_DISABLED"}}}
	case "file":
		if e := required(in.FileID); e != nil {
			return nil, core.BeforeEffect(e)
		}

		if in.Date != "" || in.Format != "" || in.At != "" || in.Occurrence != nil || in.MatchCase {
			return nil, core.BeforeEffect(invalid("file chip does not accept date or anchor controls"))
		}

		drive, e := s.drive(ctx, a.Account, false)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		file, e := drive.Files.Get(in.FileID).SupportsAllDrives(true).Fields("id,name,mimeType,webViewLink").Context(ctx).Do()
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		uri := file.WebViewLink
		if uri == "" {
			uri = "https://drive.google.com/file/d/" + url.PathEscape(in.FileID) + "/view"
		}
		request = &api.Request{InsertRichLink: &api.InsertRichLinkRequest{RichLinkProperties: &api.RichLinkProperties{Uri: uri}}}
	case "rule":
		if in.Date != "" || in.Format != "" || in.FileID != "" {
			return nil, core.BeforeEffect(invalid("horizontal rule does not accept date or file controls"))
		}
	}

	doc, tab, tabID, e := s.insertDocument(ctx, a, in.DocumentID, in.Tab, !in.PlanOnly)
	if e != nil {
		return nil, e
	}

	projected := docssed.ProjectDocument(&api.Document{Body: tab.Body})
	if projected.Legacy == nil {
		return nil, core.BeforeEffect(invalid("document body could not be projected"))
	}
	l := loaded{document: doc, tab: tab, id: tabID, segment: *projected.Legacy}

	place, e := resolveUpdate(UpdateInput{DocumentID: in.DocumentID, Index: in.Index, At: in.At, Occurrence: in.Occurrence, MatchCase: in.MatchCase}, l)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	location := &api.Location{Index: place.Index, TabId: l.id}
	requests := []*api.Request{}

	switch kind {
	case "date":
		request.InsertDate.Location = location
		requests = append(requests, request)
	case "file":
		request.InsertRichLink.Location = location
		requests = append(requests, request)
	case "rule":
		requests = append(requests, docsedit.BuildInsertRequest("\n", place.Index, l.id), hrule(place.Index, l.id))
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = l.document.RevisionId
	}

	return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), requests, revision, in.PlanOnly)
}

func (s *Service) InsertDateChip(ctx context.Context, a core.Access, in MediaChipInput) (*PlannedDocBatch, error) {
	return s.mediaChip(ctx, a, in, "date")
}

func (s *Service) InsertFileChip(ctx context.Context, a core.Access, in MediaChipInput) (*PlannedDocBatch, error) {
	return s.mediaChip(ctx, a, in, "file")
}

func (s *Service) InsertRule(ctx context.Context, a core.Access, in MediaChipInput) (*PlannedDocBatch, error) {
	return s.mediaChip(ctx, a, in, "rule")
}
