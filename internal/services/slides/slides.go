// Package slides implements native Google Slides editing and file transfers.
package slides

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/jpeg"
	_ "image/png" // Registers the PNG decoder used to re-encode thumbnails.
	"io"
	"net/http"
	"net/url"
	"strings"

	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"
	api "google.golang.org/api/slides/v1"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type Service struct {
	Accounts                accounts.Provider
	Transfers               *transfers.Store
	Endpoint, DriveEndpoint string
}

func (s *Service) client(ctx context.Context, a core.Account, write bool) (*api.Service, error) {
	scope := api.PresentationsReadonlyScope
	if write {
		scope = api.PresentationsScope
	}

	h, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, wrapErr(e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(h)}
	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(api.NewService(ctx, opts...))
}

func (s *Service) drive(ctx context.Context, a core.Account, write bool) (*drive.Service, error) {
	scope := drive.DriveReadonlyScope
	if write {
		scope = drive.DriveScope
	}

	h, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, wrapErr(e)
	}

	opts := []option.ClientOption{option.WithHTTPClient(h)}
	if s.DriveEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.DriveEndpoint))
	}

	return wrapResult(drive.NewService(ctx, opts...))
}
func invalid(message string) error { return core.E("invalid_argument", 400, message) }
func required(values ...string) error {
	for _, v := range values {
		if strings.TrimSpace(v) == "" {
			return invalid("required value is empty")
		}
	}

	return nil
}

type GetInput struct {
	registry.AccountInput
	PresentationID string `json:"presentation_id"`
}

func (in GetInput) Validate() error { return required(in.PresentationID) }

type PageInput struct {
	GetInput
	SlideID string `json:"slide_id"`
	Detail  bool   `json:"detail,omitempty"`
}

func (in PageInput) Validate() error { return required(in.PresentationID, in.SlideID) }

type SlideSummary struct {
	ID      string `json:"id"`
	Index   int    `json:"index"`
	Skipped bool   `json:"skipped"`
	Text    string `json:"text"`
	Notes   string `json:"notes,omitempty"`
}
type SlideList struct {
	PresentationID string         `json:"presentation_id"`
	Title          string         `json:"title"`
	Slides         []SlideSummary `json:"slides"`
}
type ImageInfo struct {
	ObjectID    string `json:"object_id"`
	SourceURL   string `json:"source_url,omitempty"`
	Description string `json:"description,omitempty"`
}
type TableInfo struct {
	ObjectID string     `json:"object_id"`
	Rows     [][]string `json:"rows"`
}
type ReadResult struct {
	SlideSummary
	Images []ImageInfo `json:"images"`
	Tables []TableInfo `json:"tables"`
	Page   *api.Page   `json:"page,omitempty"`
}
type BatchInput struct {
	registry.MutationInput
	PresentationID     string         `json:"presentation_id"`
	Requests           []*api.Request `json:"requests"`
	RequiredRevisionID string         `json:"required_revision_id,omitempty"`
}

func (in BatchInput) Validate() error {
	if e := required(in.PresentationID); e != nil {
		return e
	}

	if len(in.Requests) < 1 || len(in.Requests) > 1000 {
		return invalid("requests must contain 1 through 1000 entries")
	}

	for _, r := range in.Requests {
		if r == nil {
			return invalid("null batch request")
		}

		b, e := json.Marshal(r)
		if e != nil {
			return wrapErr(e)
		}

		var fields map[string]any
		if json.Unmarshal(b, &fields) != nil || len(fields) != 1 {
			return invalid("each batch entry must contain exactly one operation")
		}
	}

	return nil
}

type CreateInput struct {
	registry.MutationInput
	Title    string `json:"title"`
	Parent   string `json:"parent,omitempty"`
	Template string `json:"template,omitempty"`
}

func (in CreateInput) Validate() error { return required(in.Title) }

type CopyInput struct {
	registry.MutationInput
	PresentationID string `json:"presentation_id"`
	Title          string `json:"title"`
	Parent         string `json:"parent,omitempty"`
}

func (in CopyInput) Validate() error { return required(in.PresentationID, in.Title) }

type DeleteInput struct {
	registry.MutationInput
	PresentationID string `json:"presentation_id"`
	SlideID        string `json:"slide_id"`
}

func (in DeleteInput) Validate() error { return required(in.PresentationID, in.SlideID) }

type MoveInput struct {
	DeleteInput
	ToIndex int64 `json:"to_index"`
}

func (in MoveInput) Validate() error {
	if e := in.DeleteInput.Validate(); e != nil {
		return e
	}

	if in.ToIndex < 0 {
		return invalid("to_index must be nonnegative")
	}

	return nil
}

type NotesInput struct {
	DeleteInput
	Notes              *string `json:"notes,omitempty"`
	NotesUploadID      string  `json:"notes_upload_id,omitempty"`
	RequiredRevisionID string  `json:"required_revision_id,omitempty"`
}
type TextInput struct {
	PlanMutationInput
	PresentationID     string `json:"presentation_id"`
	ObjectID           string `json:"object_id"`
	Text               string `json:"text"`
	InsertionIndex     int64  `json:"insertion_index,omitempty"`
	Replace            bool   `json:"replace,omitempty"`
	Row                *int64 `json:"row,omitempty"`
	Col                *int64 `json:"col,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in TextInput) Validate() error {
	if e := in.validatePlan(); e != nil {
		return e
	}

	if e := required(in.PresentationID, in.ObjectID); e != nil {
		return e
	}

	if in.InsertionIndex < 0 || in.Row != nil && *in.Row < 0 || in.Col != nil && *in.Col < 0 || (in.Row == nil) != (in.Col == nil) {
		return invalid("invalid text or table cell index")
	}

	if in.Replace && in.InsertionIndex != 0 {
		return invalid("replacement insertion_index must be zero")
	}

	return nil
}

type ReplaceInput struct {
	registry.MutationInput
	PresentationID     string   `json:"presentation_id"`
	Find               string   `json:"find"`
	Replacement        string   `json:"replacement"`
	MatchCase          bool     `json:"match_case,omitempty"`
	Page               string   `json:"page,omitempty"`
	Pages              []string `json:"pages,omitempty"`
	ObjectID           string   `json:"object_id,omitempty"`
	All                bool     `json:"all,omitempty"`
	RequiredRevisionID string   `json:"required_revision_id,omitempty"`
}

func (in ReplaceInput) Validate() error {
	if e := required(in.PresentationID); e != nil {
		return e
	}

	if in.Find == "" {
		return invalid("find is required")
	}

	if in.Page != "" && len(in.Pages) > 0 {
		return invalid("page and pages are aliases; provide only one")
	}

	scopes := 0
	if in.Page != "" || len(in.Pages) > 0 {
		scopes++

		if e := required(in.Pages...); e != nil {
			return e
		}
	}

	if in.ObjectID != "" {
		scopes++
	}

	if in.All {
		scopes++
	}

	if scopes != 1 {
		return invalid("choose exactly one explicit object_id, page/pages, or all scope")
	}

	return nil
}

type ExportInput struct {
	GetInput
	Format string `json:"format,omitempty"`
}

var exportTypes = map[string]string{"pdf": "application/pdf", "pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation", "odp": "application/vnd.oasis.opendocument.presentation", "txt": "text/plain"}

func (in ExportInput) Validate() error {
	if e := in.GetInput.Validate(); e != nil {
		return e
	}

	if in.Format != "" && exportTypes[in.Format] == "" {
		return invalid("unsupported presentation export format")
	}

	return nil
}

type ThumbnailInput struct {
	PageInput
	Size   string `json:"size,omitempty"`
	Format string `json:"format,omitempty"`
}

func (in ThumbnailInput) Validate() error {
	if e := in.PageInput.Validate(); e != nil {
		return e
	}

	if in.Format != "" && !strings.EqualFold(in.Format, "png") && !strings.EqualFold(in.Format, "jpeg") {
		return invalid("thumbnail format must be png or jpeg")
	}

	switch strings.ToUpper(in.Size) {
	case "", "SMALL", "MEDIUM", "LARGE":
	default:
		return invalid("thumbnail size must be SMALL, MEDIUM, or LARGE")
	}

	return nil
}

func textElements(elements []*api.TextElement) string {
	var b strings.Builder

	for _, el := range elements {
		if el != nil && el.TextRun != nil {
			b.WriteString(el.TextRun.Content)
		} else if el != nil && el.AutoText != nil {
			b.WriteString(el.AutoText.Content)
		}
	}

	return b.String()
}

func pageText(elements []*api.PageElement) string {
	var b strings.Builder

	for _, el := range elements {
		if el == nil {
			continue
		}

		if el.Shape != nil && el.Shape.Text != nil {
			b.WriteString(textElements(el.Shape.Text.TextElements))
		}

		if el.Table != nil {
			for _, row := range el.Table.TableRows {
				for i, cell := range row.TableCells {
					if i > 0 {
						b.WriteByte('\t')
					}

					if cell.Text != nil {
						b.WriteString(textElements(cell.Text.TextElements))
					}
				}

				b.WriteByte('\n')
			}
		}

		if el.ElementGroup != nil {
			b.WriteString(pageText(el.ElementGroup.Children))
		}
	}

	return b.String()
}

func summarize(p *api.Page, index int) SlideSummary {
	r := SlideSummary{ID: p.ObjectId, Index: index, Text: pageText(p.PageElements)}
	if p.SlideProperties != nil {
		r.Skipped = p.SlideProperties.IsSkipped
		if p.SlideProperties.NotesPage != nil {
			r.Notes = pageText(p.SlideProperties.NotesPage.PageElements)
		}
	}

	return r
}

func (s *Service) Get(ctx context.Context, a core.Access, in GetInput) (*api.Presentation, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}

	return wrapResult(c.Presentations.Get(in.PresentationID).Context(ctx).Do())
}

func (s *Service) List(ctx context.Context, a core.Access, in GetInput) (SlideList, error) {
	out := SlideList{PresentationID: in.PresentationID, Slides: []SlideSummary{}}

	p, e := s.Get(ctx, a, in)
	if e != nil {
		return out, e
	}

	out.Title = p.Title
	for i, slide := range p.Slides {
		if slide != nil {
			out.Slides = append(out.Slides, summarize(slide, i))
		}
	}

	return out, nil
}

func (s *Service) Read(ctx context.Context, a core.Access, in PageInput) (ReadResult, error) {
	p, e := s.Get(ctx, a, in.GetInput)
	if e != nil {
		return ReadResult{}, e
	}

	for i, slide := range p.Slides {
		if slide != nil && slide.ObjectId == in.SlideID {
			out := ReadResult{SlideSummary: summarize(slide, i), Images: []ImageInfo{}, Tables: []TableInfo{}}
			readElements(slide.PageElements, &out)

			if in.Detail {
				out.Page = slide
			}

			return out, nil
		}
	}

	return ReadResult{}, core.E("not_found", 404, "slide not found in presentation")
}

func (s *Service) Batch(ctx context.Context, a core.Access, in BatchInput) (*api.BatchUpdatePresentationResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	body := &api.BatchUpdatePresentationRequest{Requests: in.Requests}
	if in.RequiredRevisionID != "" {
		body.WriteControl = &api.WriteControl{RequiredRevisionId: in.RequiredRevisionID}
	}

	return wrapResult(c.Presentations.BatchUpdate(in.PresentationID, body).Context(ctx).Do())
}

func (s *Service) Create(ctx context.Context, a core.Access, in CreateInput) (*api.Presentation, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	var d *drive.Service
	if in.Parent != "" || in.Template != "" {
		d, e = s.drive(ctx, a.Account, true)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
	}

	if in.Template != "" {
		meta, templateErr := d.Files.Get(in.Template).SupportsAllDrives(true).Fields("mimeType").Context(ctx).Do()
		if templateErr != nil {
			return nil, core.BeforeEffect(templateErr)
		}

		if meta.MimeType != "application/vnd.google-apps.presentation" {
			return nil, core.BeforeEffect(invalid("template is not a Google presentation"))
		}

		f := &drive.File{Name: in.Title}
		if in.Parent != "" {
			f.Parents = []string{in.Parent}
		}

		copied, templateErr := d.Files.Copy(in.Template, f).SupportsAllDrives(true).Fields("id").Context(ctx).Do()
		if templateErr != nil {
			return nil, wrapErr(templateErr)
		}

		return wrapResult(c.Presentations.Get(copied.Id).Context(ctx).Do())
	}

	created, e := c.Presentations.Create(&api.Presentation{Title: in.Title}).Context(ctx).Do()
	if e != nil {
		return nil, wrapErr(e)
	}

	if d != nil {
		if _, e = d.Files.Update(created.PresentationId, &drive.File{}).AddParents(in.Parent).SupportsAllDrives(true).Context(ctx).Do(); e != nil {
			return nil, wrapErr(e)
		}
	}

	return created, nil
}

func (s *Service) Copy(ctx context.Context, a core.Access, in CopyInput) (*drive.File, error) {
	c, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	f := &drive.File{Name: in.Title}
	if in.Parent != "" {
		f.Parents = []string{in.Parent}
	}

	return wrapResult(c.Files.Copy(in.PresentationID, f).SupportsAllDrives(true).Fields("id,name,mimeType,webViewLink").Context(ctx).Do())
}

func (s *Service) Delete(ctx context.Context, a core.Access, in DeleteInput) (*api.BatchUpdatePresentationResponse, error) {
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, Requests: []*api.Request{{DeleteObject: &api.DeleteObjectRequest{ObjectId: in.SlideID}}}})
}

func (s *Service) Move(ctx context.Context, a core.Access, in MoveInput) (*api.BatchUpdatePresentationResponse, error) {
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, Requests: []*api.Request{{UpdateSlidesPosition: &api.UpdateSlidesPositionRequest{SlideObjectIds: []string{in.SlideID}, InsertionIndex: in.ToIndex}}}})
}

func (s *Service) Skip(ctx context.Context, a core.Access, in DeleteInput) (*api.BatchUpdatePresentationResponse, error) {
	return s.skip(ctx, a, in, true)
}

func (s *Service) Unskip(ctx context.Context, a core.Access, in DeleteInput) (*api.BatchUpdatePresentationResponse, error) {
	return s.skip(ctx, a, in, false)
}

func (s *Service) skip(ctx context.Context, a core.Access, in DeleteInput, value bool) (*api.BatchUpdatePresentationResponse, error) {
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, Requests: []*api.Request{{UpdateSlideProperties: &api.UpdateSlidePropertiesRequest{ObjectId: in.SlideID, SlideProperties: &api.SlideProperties{IsSkipped: value, ForceSendFields: []string{"IsSkipped"}}, Fields: "isSkipped"}}}})
}

func (s *Service) Text(ctx context.Context, a core.Access, in TextInput) (any, error) {
	var cell *api.TableCellLocation
	if in.Row != nil {
		cell = &api.TableCellLocation{RowIndex: *in.Row, ColumnIndex: *in.Col}
	}

	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	var reqs []*api.Request

	if in.Replace {
		p, e := s.Get(ctx, a, GetInput{PresentationID: in.PresentationID})
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		found, existing := presentationText(p, in.ObjectID, in.Row, in.Col)
		if !found {
			return nil, core.BeforeEffect(core.E("not_found", 404, "text object or cell not found"))
		}

		if in.RequiredRevisionID == "" {
			in.RequiredRevisionID = p.RevisionId
		}

		if in.RequiredRevisionID == "" {
			return nil, core.BeforeEffect(core.E("provider_error", 502, "presentation revision unavailable"))
		}

		text := strings.Map(func(r rune) rune {
			if r <= 0x08 || (r >= 0x0c && r <= 0x1f) || (r >= 0xe000 && r <= 0xf8ff) {
				return -1
			}

			return r
		}, in.Text)
		if text != "" {
			reqs = append(reqs, &api.Request{InsertText: &api.InsertTextRequest{ObjectId: in.ObjectID, CellLocation: cell, Text: text}})
		}

		if existing != "" {
			rng := &api.Range{Type: "ALL"}

			if text != "" {
				start := utf16CodeUnits(text)
				rng = &api.Range{Type: "FROM_START_INDEX", StartIndex: &start}
			}

			reqs = append(reqs, &api.Request{DeleteText: &api.DeleteTextRequest{ObjectId: in.ObjectID, CellLocation: cell, TextRange: rng}})
		}

		if len(reqs) == 0 {
			if in.PlanOnly {
				return PreparedBatch{PresentationID: in.PresentationID, Requests: reqs, RequiredRevisionID: in.RequiredRevisionID}, nil
			}

			return &api.BatchUpdatePresentationResponse{PresentationId: in.PresentationID}, nil
		}
	} else if in.Text != "" {
		reqs = append(reqs, &api.Request{InsertText: &api.InsertTextRequest{ObjectId: in.ObjectID, Text: in.Text, InsertionIndex: in.InsertionIndex, CellLocation: cell}})
	}

	if len(reqs) == 0 {
		return nil, invalid("text is empty and replace is false")
	}

	if in.PlanOnly {
		return PreparedBatch{PresentationID: in.PresentationID, Requests: reqs, RequiredRevisionID: in.RequiredRevisionID}, nil
	}

	return s.Batch(ctx, a, BatchInput{MutationInput: in.mutation(), PresentationID: in.PresentationID, Requests: reqs, RequiredRevisionID: in.RequiredRevisionID})
}

func (in NotesInput) Validate() error {
	if e := in.DeleteInput.Validate(); e != nil {
		return e
	}

	if (in.NotesUploadID != "") == (in.Notes != nil) {
		return invalid("provide exactly one notes value (empty clears) or notes_upload_id")
	}

	return nil
}

func (s *Service) Notes(ctx context.Context, a core.Access, in NotesInput) (*api.BatchUpdatePresentationResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.NotesUploadID != "" {
		text, finish, e := s.stagedText(ctx, a, "slides.update-notes", in.NotesUploadID, 1<<20)
		if e != nil {
			return nil, e
		}
		in.Notes, in.NotesUploadID = &text, ""
		result, err := s.notes(ctx, a, in)

		return result, finish(err)
	}

	return s.notes(ctx, a, in)
}

func (s *Service) notes(ctx context.Context, a core.Access, in NotesInput) (*api.BatchUpdatePresentationResponse, error) {
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}

	p, e := c.Presentations.Get(in.PresentationID).Context(ctx).Do()
	if e != nil {
		return nil, wrapErr(e)
	}

	for _, page := range p.Slides {
		if page == nil || page.ObjectId != in.SlideID {
			continue
		}

		if page.SlideProperties == nil || page.SlideProperties.NotesPage == nil || page.SlideProperties.NotesPage.NotesProperties == nil {
			return nil, core.E("provider_error", 502, "speaker notes object is unavailable")
		}

		objectID := page.SlideProperties.NotesPage.NotesProperties.SpeakerNotesObjectId
		if objectID == "" {
			return nil, core.E("provider_error", 502, "speaker notes object is unavailable")
		}

		revision := in.RequiredRevisionID
		if revision == "" {
			revision = p.RevisionId
		}

		if revision == "" {
			return nil, core.E("provider_error", 502, "presentation revision is unavailable")
		}
		hasText := false

		for _, element := range page.SlideProperties.NotesPage.PageElements {
			if element != nil && element.ObjectId == objectID && element.Shape != nil && element.Shape.Text != nil {
				hasText = textElements(element.Shape.Text.TextElements) != ""
			}
		}

		if !hasText && *in.Notes == "" {
			return &api.BatchUpdatePresentationResponse{PresentationId: in.PresentationID}, nil
		}

		reqs := []*api.Request{}
		if hasText {
			reqs = append(reqs, &api.Request{DeleteText: &api.DeleteTextRequest{ObjectId: objectID, TextRange: &api.Range{Type: "ALL"}}})
		}

		if *in.Notes != "" {
			reqs = append(reqs, &api.Request{InsertText: &api.InsertTextRequest{ObjectId: objectID, Text: *in.Notes}})
		}

		return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, Requests: reqs, RequiredRevisionID: revision})
	}

	return nil, core.E("not_found", 404, "slide not found")
}

func (s *Service) Replace(ctx context.Context, a core.Access, in ReplaceInput) (*api.BatchUpdatePresentationResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	reqs := []*api.Request{}

	if in.ObjectID != "" {
		p, e := s.Get(ctx, a, GetInput{PresentationID: in.PresentationID})
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		text, found, shape := slidesShapeTextContentByObjectID(p, in.ObjectID)
		if !found || !shape {
			return nil, core.BeforeEffect(invalid("object scope requires an existing shape text object"))
		}

		matches := locateSlidesText(text, in.Find, in.MatchCase)
		if len(matches) == 0 {
			return nil, core.BeforeEffect(invalid("no matching text found in object"))
		}

		if len(matches) > 500 {
			return nil, core.BeforeEffect(invalid("object replacement exceeds 1000 native requests"))
		}

		for i := len(matches) - 1; i >= 0; i-- {
			m := matches[i]
			start, end := m.StartIndex, m.EndIndex

			reqs = append(reqs, &api.Request{DeleteText: &api.DeleteTextRequest{ObjectId: in.ObjectID, TextRange: &api.Range{Type: "FIXED_RANGE", StartIndex: &start, EndIndex: &end}}})
			if in.Replacement != "" {
				reqs = append(reqs, &api.Request{InsertText: &api.InsertTextRequest{ObjectId: in.ObjectID, InsertionIndex: start, Text: in.Replacement}})
			}
		}

		if in.RequiredRevisionID == "" {
			in.RequiredRevisionID = p.RevisionId
		}

		if in.RequiredRevisionID == "" {
			return nil, core.BeforeEffect(core.E("provider_error", 502, "presentation revision unavailable"))
		}
	} else {
		req := &api.ReplaceAllTextRequest{ContainsText: &api.SubstringMatchCriteria{Text: in.Find, MatchCase: in.MatchCase}, ReplaceText: in.Replacement, PageObjectIds: in.Pages}
		if in.Page != "" {
			req.PageObjectIds = []string{in.Page}
		}

		reqs = append(reqs, &api.Request{ReplaceAllText: req})
	}

	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, RequiredRevisionID: in.RequiredRevisionID, Requests: reqs})
}

func (s *Service) Export(ctx context.Context, a core.Access, in ExportInput) (transfers.Metadata, error) {
	if e := in.Validate(); e != nil {
		return transfers.Metadata{}, e
	}

	format := in.Format
	if format == "" {
		format = "pdf"
	}

	c, e := s.drive(ctx, a.Account, false)
	if e != nil {
		return transfers.Metadata{}, e
	}

	return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "slides.export", "slides", "presentation."+format, exportTypes[format], transfers.ExportMaxBytes, func(job context.Context) (io.ReadCloser, error) {
		resp, e := c.Files.Export(in.PresentationID, exportTypes[format]).Context(job).Download()
		if e != nil {
			return nil, wrapErr(e)
		}

		return resp.Body, nil
	}))
}

func (s *Service) Thumbnail(ctx context.Context, a core.Access, in ThumbnailInput) (transfers.Metadata, error) {
	if e := in.Validate(); e != nil {
		return transfers.Metadata{}, e
	}

	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return transfers.Metadata{}, e
	}

	h, e := s.Accounts.Client(a.Account, api.PresentationsReadonlyScope)
	if e != nil {
		return transfers.Metadata{}, wrapErr(e)
	}

	filename, mimeType := "thumbnail.png", "image/png"
	if strings.EqualFold(in.Format, "jpeg") {
		filename, mimeType = "thumbnail.jpeg", "image/jpeg"
	}

	return wrapResult(s.Transfers.PrepareDownloadBounded(ctx, a, "slides.thumbnail", "slides", filename, mimeType, transfers.SmallDocumentMaxBytes, func(job context.Context) (io.ReadCloser, error) {
		q := c.Presentations.Pages.GetThumbnail(in.PresentationID, in.SlideID).ThumbnailPropertiesMimeType("PNG").Context(job)
		if in.Size != "" {
			q = q.ThumbnailPropertiesThumbnailSize(strings.ToUpper(in.Size))
		}

		thumbnail, e := q.Do()
		if e != nil {
			return nil, wrapErr(e)
		}

		req, e := http.NewRequestWithContext(job, "GET", thumbnail.ContentUrl, nil)
		if e != nil {
			return nil, wrapErr(e)
		}

		resp, e := h.Do(req)
		if e != nil {
			return nil, wrapErr(e)
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			_ = resp.Body.Close()

			return nil, core.E("provider_error", 502, "thumbnail download failed")
		}

		if strings.EqualFold(in.Format, "jpeg") {
			defer resp.Body.Close()

			data, e := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
			if e != nil {
				return nil, wrapErr(e)
			}

			config, _, e := image.DecodeConfig(bytes.NewReader(data))
			if e != nil {
				return nil, wrapErr(e)
			}

			if config.Width < 1 || config.Height < 1 || int64(config.Width)*int64(config.Height) > 40000000 {
				return nil, invalid("thumbnail dimensions exceed limit")
			}

			decoded, _, e := image.Decode(bytes.NewReader(data))
			if e != nil {
				return nil, wrapErr(e)
			}

			var out bytes.Buffer
			if e = jpeg.Encode(&out, decoded, &jpeg.Options{Quality: 90}); e != nil {
				return nil, wrapErr(e)
			}

			return io.NopCloser(bytes.NewReader(out.Bytes())), nil
		}

		return resp.Body, nil
	}))
}

func (s *Service) descriptor(id, name, effect, description string) registry.Descriptor {
	if name == "" {
		name = strings.NewReplacer(".", "_", "-", "_").Replace(id)
	}

	scope := api.PresentationsReadonlyScope
	if effect != "read" {
		scope = api.PresentationsScope
	}

	if id == "slides.export" {
		scope = drive.DriveReadonlyScope
	}

	if id == "slides.copy" {
		scope = drive.DriveScope
	}

	sources := []string{id}
	if id == "slides.batch-update" {
		sources = nil
	}

	return registry.Descriptor{ID: id, Name: name, Product: "slides", Effect: effect, Description: description, Sources: sources, MutatesProvider: effect != "read", AcceptsUpload: id == "slides.update-notes", Preflight: func(ctx context.Context, a core.Access) error {
		_, e := s.Accounts.Client(a.Account, scope)
		return wrapErr(e)
	}}
}

func (s *Service) Register(r *registry.Registry) error {
	adds := []func() error{
		func() error {
			return registry.Add(r, s.descriptor("slides.info", "", "read", "Read the native presentation including page, layout and theme metadata."), s.Get)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.raw", "", "read", "Read the full native presentation without truncation."), s.Raw)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.list-slides", "slides_list_slides", "read", "List slide IDs, skipped status, text and speaker notes."), s.List)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.read-slide", "slides_read_slide", "read", "Read one slide's text and notes; detail includes native images, tables and elements."), s.Read)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.create", "", "write", "Create a presentation."), s.Create)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.copy", "", "write", "Copy a presentation into an optional Drive folder."), s.Copy)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.delete-slide", "", "destructive", "Delete a slide by object ID."), s.Delete)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.move-slide", "", "write", "Move a slide to a zero-based insertion index."), s.Move)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.skip-slide", "", "write", "Skip a slide during presentation."), s.Skip)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.unskip-slide", "", "write", "Include a previously skipped slide during presentation."), s.Unskip)
		},
		func() error {
			return registry.Add(r, s.planDescriptor("slides.insert-text", "write", "Insert or replace text in a shape or table cell."), s.Text)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.update-notes", "", "write", "Replace speaker notes using the current presentation revision."), s.Notes)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.replace-text", "", "write", "Replace matching text in a presentation or one page."), s.Replace)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.export", "", "read", "Export presentation bytes through an owned HTTP transfer."), s.Export)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.thumbnail", "", "read", "Download a fresh slide thumbnail through an owned HTTP transfer."), s.Thumbnail)
		},
		func() error {
			return registry.Add(r, s.descriptor("slides.batch-update", "", "destructive", "Apply typed native Slides requests; arbitrary batches require destructive authorization."), s.Batch)
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}

	return s.registerOperations(r)
}

func readElements(elements []*api.PageElement, out *ReadResult) {
	for _, el := range elements {
		if el == nil {
			continue
		}

		if el.Image != nil {
			out.Images = append(out.Images, ImageInfo{ObjectID: el.ObjectId, SourceURL: el.Image.SourceUrl, Description: el.Description})
		}

		if el.Table != nil {
			table := TableInfo{ObjectID: el.ObjectId, Rows: [][]string{}}
			for _, row := range el.Table.TableRows {
				cells := make([]string, 0, len(row.TableCells))

				for _, cell := range row.TableCells {
					value := ""
					if cell.Text != nil {
						value = textElements(cell.Text.TextElements)
					}

					cells = append(cells, value)
				}

				table.Rows = append(table.Rows, cells)
			}

			out.Tables = append(out.Tables, table)
		}

		if el.ElementGroup != nil {
			readElements(el.ElementGroup.Children, out)
		}
	}
}

func presentationText(p *api.Presentation, id string, row, col *int64) (bool, string) {
	var find func([]*api.PageElement) (bool, string)

	find = func(elements []*api.PageElement) (bool, string) {
		for _, el := range elements {
			if el == nil {
				continue
			}

			if el.ObjectId == id {
				if row != nil {
					if el.Table == nil || *row >= int64(len(el.Table.TableRows)) {
						return false, ""
					}

					cells := el.Table.TableRows[*row].TableCells
					if *col >= int64(len(cells)) {
						return false, ""
					}

					if cells[*col].Text == nil {
						return true, ""
					}

					return true, textElements(cells[*col].Text.TextElements)
				}

				if el.Shape == nil {
					return false, ""
				}

				if el.Shape.Text == nil {
					return true, ""
				}

				return true, textElements(el.Shape.Text.TextElements)
			}

			if el.ElementGroup != nil {
				if ok, text := find(el.ElementGroup.Children); ok {
					return ok, text
				}
			}
		}

		return false, ""
	}
	for _, page := range p.Slides {
		if ok, text := find(page.PageElements); ok {
			return ok, text
		}

		if page.SlideProperties != nil && page.SlideProperties.NotesPage != nil {
			if ok, text := find(page.SlideProperties.NotesPage.PageElements); ok {
				return ok, text
			}
		}
	}

	return false, ""
}

func (s *Service) Raw(ctx context.Context, a core.Access, in GetInput) (map[string]json.RawMessage, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	client, e := s.Accounts.Client(a.Account, api.PresentationsReadonlyScope)
	if e != nil {
		return nil, wrapErr(e)
	}

	base := s.Endpoint
	if base == "" {
		base = "https://slides.googleapis.com/"
	}
	target := strings.TrimRight(base, "/") + "/v1/presentations/" + url.PathEscape(in.PresentationID)

	req, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if e != nil {
		return nil, wrapErr(e)
	}

	resp, e := client.Do(req)
	if e != nil {
		return nil, wrapErr(e)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, core.E("provider_error", 502, "Google presentation read failed")
	}

	data, e := io.ReadAll(io.LimitReader(resp.Body, (32<<20)+1))
	if e != nil {
		return nil, wrapErr(e)
	}

	if len(data) > 32<<20 {
		return nil, core.E("result_too_large", 413, "presentation metadata exceeds 32 MiB")
	}

	var out map[string]json.RawMessage
	if e = json.Unmarshal(data, &out); e != nil {
		return nil, wrapErr(e)
	}

	return out, nil
}
