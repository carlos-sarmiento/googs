package slides

import (
	"context"
	"sort"
	"strings"

	"google.golang.org/api/drive/v3"
	api "google.golang.org/api/slides/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/slidesmarkdown"
)

type TemplateInput struct {
	registry.MutationInput
	TemplateID   string            `json:"template_id"`
	Title        string            `json:"title"`
	Parent       string            `json:"parent,omitempty"`
	Replacements map[string]string `json:"replacements"`
	Exact        bool              `json:"exact,omitempty"`
}

func (in TemplateInput) Validate() error {
	if e := required(in.TemplateID, in.Title); e != nil {
		return e
	}

	if len(in.Replacements) == 0 || len(in.Replacements) > 1000 {
		return invalid("provide 1 through 1000 replacements")
	}

	for key := range in.Replacements {
		if key == "" {
			return invalid("replacement keys cannot be empty")
		}
	}

	return nil
}

type TemplateResult struct {
	PresentationID string                               `json:"presentation_id"`
	Title          string                               `json:"title"`
	Replacements   *api.BatchUpdatePresentationResponse `json:"replacements"`
}

func (s *Service) FromTemplate(ctx context.Context, a core.Access, in TemplateInput) (TemplateResult, error) {
	out := TemplateResult{Title: in.Title}
	if e := in.Validate(); e != nil {
		return out, core.BeforeEffect(e)
	}

	d, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	original, e := d.Files.Get(in.TemplateID).SupportsAllDrives(true).Fields("id,mimeType").Context(ctx).Do()
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	if original.MimeType != "application/vnd.google-apps.presentation" {
		return out, core.BeforeEffect(invalid("template is not a Google presentation"))
	}

	file := &drive.File{Name: in.Title}
	if in.Parent != "" {
		file.Parents = []string{in.Parent}
	}

	copied, e := d.Files.Copy(in.TemplateID, file).SupportsAllDrives(true).Fields("id,name").Context(ctx).Do()
	if e != nil {
		return out, wrapErr(e)
	}
	out.PresentationID = copied.Id

	keys := make([]string, 0, len(in.Replacements))
	for key := range in.Replacements {
		keys = append(keys, key)
	}

	sort.Strings(keys)
	requests := []*api.Request{}

	for _, key := range keys {
		needle := key
		if !in.Exact {
			needle = "{{" + key + "}}"
		}
		requests = append(requests, &api.Request{ReplaceAllText: &api.ReplaceAllTextRequest{ContainsText: &api.SubstringMatchCriteria{Text: needle, MatchCase: true}, ReplaceText: in.Replacements[key]}})
	}
	out.Replacements, e = c.Presentations.BatchUpdate(copied.Id, &api.BatchUpdatePresentationRequest{Requests: requests}).Context(ctx).Do()

	return out, wrapErr(e)
}

type MarkdownAsset struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Style    string `json:"style,omitempty"`
	UploadID string `json:"upload_id,omitempty"`
	URL      string `json:"url,omitempty"`
}
type MarkdownInput struct {
	registry.MutationInput
	Title           string          `json:"title"`
	Content         string          `json:"content,omitempty"`
	ContentUploadID string          `json:"content_upload_id,omitempty"`
	Parent          string          `json:"parent,omitempty"`
	NoNotes         bool            `json:"no_notes,omitempty"`
	FAStyle         string          `json:"fa_style,omitempty"`
	Assets          []MarkdownAsset `json:"assets,omitempty"`
}

func (in MarkdownInput) parsed() ([]slidesmarkdown.Slide, error) {
	if e := required(in.Title, in.Content); e != nil {
		return nil, e
	}

	if in.FAStyle != "" && in.FAStyle != "solid" && in.FAStyle != "regular" && in.FAStyle != "brands" {
		return nil, invalid("fa_style must be solid, regular, or brands")
	}

	slides, e := slidesmarkdown.Parse(in.Content, slidesmarkdown.ParseOptions{DefaultFAStyle: in.FAStyle})
	if e != nil {
		return nil, invalid(e.Error())
	}

	if len(slides) < 1 || len(slides) > 200 {
		return nil, invalid("Markdown must produce 1 through 200 slides")
	}

	return slides, nil
}

func (in MarkdownInput) Validate() error {
	if in.ContentUploadID != "" {
		if in.Content != "" {
			return invalid("content and content_upload_id are mutually exclusive")
		}

		if e := required(in.Title); e != nil {
			return e
		}

		return nil // Full Markdown and asset validation follows the bounded staged read.
	}

	slides, e := in.parsed()
	if e != nil {
		return e
	}
	icons := collectIconRefs(slides)
	diagrams := collectDiagrams(slides)
	seen := map[string]bool{}

	for _, asset := range in.Assets {
		if asset.Kind != "icon" && asset.Kind != "diagram" {
			return invalid("asset kind must be icon or diagram")
		}

		if asset.Name == "" {
			return invalid("asset name is required")
		}

		if e := (ImageInput{PresentationID: "validation", UploadID: asset.UploadID, URL: asset.URL}).Validate(); e != nil {
			return e
		}

		key := asset.Kind + "/" + asset.Style + "/" + asset.Name
		if seen[key] {
			return invalid("duplicate Markdown asset")
		}
		seen[key] = true

		if asset.Kind == "icon" {
			style := asset.Style
			if style == "" {
				style = in.FAStyle
			}

			if style == "" {
				style = "solid"
			}

			delete(icons, slidesmarkdown.IconRef{Style: style, Name: asset.Name})
		} else {
			delete(diagrams, asset.Name)
		}
	}

	if len(icons) > 0 || len(diagrams) > 0 {
		return invalid("Markdown icons and diagrams require explicit prepared image assets; provide their names/IDs and owned upload handles or HTTPS URLs")
	}

	return nil
}

func (s *Service) FromMarkdown(ctx context.Context, a core.Access, in MarkdownInput) (*api.Presentation, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.ContentUploadID != "" {
		text, finish, e := s.stagedText(ctx, a, "slides.create-from-markdown", in.ContentUploadID, 4<<20)
		if e != nil {
			return nil, e
		}
		in.Content, in.ContentUploadID = text, ""
		result, err := s.fromMarkdown(ctx, a, in)

		return result, finish(err)
	}

	return s.fromMarkdown(ctx, a, in)
}

func (s *Service) fromMarkdown(ctx context.Context, a core.Access, in MarkdownInput) (*api.Presentation, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	parsed, _ := in.parsed()

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	var d *drive.Service
	if in.Parent != "" {
		d, e = s.drive(ctx, a.Account, true)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
	}
	assets := NewAssetMap()
	claimed := []string{}
	var revokes []func()
	started := false

	defer func() {
		for _, revoke := range revokes {
			revoke()
		}

		if !started {
			for _, id := range claimed {
				_ = s.Transfers.FinishUpload(ctx, id, a, false, true)
			}
		}
	}()

	for _, asset := range in.Assets {
		uri := asset.URL
		if asset.UploadID != "" {
			if s.Transfers == nil {
				return nil, core.BeforeEffect(invalid("asset staging is unavailable"))
			}
			var revoke func()

			uri, revoke, e = s.Transfers.ProviderURL(ctx, asset.UploadID, a, "slides.create-from-markdown")
			if e != nil {
				return nil, core.BeforeEffect(e)
			}

			claimed = append(claimed, asset.UploadID)
			revokes = append(revokes, revoke)
		}

		if asset.Kind == "icon" {
			style := asset.Style
			if style == "" {
				style = in.FAStyle
			}

			if style == "" {
				style = "solid"
			}
			assets.Icons[slidesmarkdown.IconRef{Style: style, Name: asset.Name}] = ImageRef{PublicURL: uri}
		} else {
			assets.Diagrams[asset.Name] = ImageRef{PublicURL: uri}
		}
	}
	// Bound all native requests before the first provider mutation.
	planned, _ := RenderSlides(parsed, assets, defaultPageGeometry())
	if len(planned) > 1000 {
		return nil, core.BeforeEffect(invalid("rendered deck exceeds 1000 native requests"))
	}
	started = true

	created, e := c.Presentations.Create(&api.Presentation{Title: in.Title}).Context(ctx).Do()
	if e != nil {
		return nil, wrapErr(e)
	}

	if d != nil {
		if _, e = d.Files.Update(created.PresentationId, &drive.File{}).AddParents(in.Parent).SupportsAllDrives(true).Context(ctx).Do(); e != nil {
			return nil, wrapErr(e)
		}
	}

	requests, notes := buildPopulateRequests(created, parsed, assets, geometryFromPresentation(created))
	if _, e = c.Presentations.BatchUpdate(created.PresentationId, &api.BatchUpdatePresentationRequest{Requests: requests}).Context(ctx).Do(); e != nil {
		return nil, wrapErr(e)
	}

	for _, id := range claimed {
		if e = s.Transfers.FinishUpload(ctx, id, a, true, false); e != nil {
			return nil, wrapErr(e)
		}
	}

	if !in.NoNotes && len(notes) > 0 {
		populated, e := c.Presentations.Get(created.PresentationId).Context(ctx).Do()
		if e != nil {
			return nil, wrapErr(e)
		}
		reqs := buildNotesRequests(populated, notes)
		needed := 0

		for _, note := range notes {
			if strings.TrimSpace(note.Text) != "" {
				needed++
			}
		}

		if len(reqs) != needed {
			return nil, core.E("provider_error", 502, "presentation created but Google omitted required speaker-note targets")
		}

		if len(reqs) > 0 {
			if _, e = c.Presentations.BatchUpdate(created.PresentationId, &api.BatchUpdatePresentationRequest{Requests: reqs}).Context(ctx).Do(); e != nil {
				return nil, wrapErr(e)
			}
		}
	}

	return created, nil
}

func (s *Service) registerCreation(r *registry.Registry) error {
	template := s.descriptor("slides.create-from-template", "", "write", "Copy a presentation template and replace exact text or {{key}} placeholders.")

	template.Preflight = func(ctx context.Context, a core.Access) error {
		_, e := s.Accounts.Client(a.Account, drive.DriveScope, api.PresentationsScope)
		return wrapErr(e)
	}
	if e := registry.Add(r, template, s.FromTemplate); e != nil {
		return wrapErr(e)
	}
	markdown := s.descriptor("slides.create-from-markdown", "", "write", "Render Markdown with native Google Slides layouts, columns and speaker notes. Icons/diagrams consume prepared owned images; no local renderer subprocess runs.")

	markdown.AcceptsUpload = true
	if e := registry.Add(r, markdown, s.FromMarkdown); e != nil {
		return wrapErr(e)
	}

	return wrapErr(registry.Add(r, s.descriptor("slides.locate", "", "read", "Locate literal text in shapes, groups and table cells using Google UTF-16 positions."), s.Locate))
}
