package slides

import (
	"context"
	"net/url"
	"strings"

	"github.com/google/uuid"
	api "google.golang.org/api/slides/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type ImageInput struct {
	registry.MutationInput
	PresentationID string  `json:"presentation_id"`
	SlideID        string  `json:"slide_id,omitempty"`
	ObjectID       string  `json:"object_id,omitempty"`
	UploadID       string  `json:"upload_id,omitempty"`
	URL            string  `json:"url,omitempty"`
	Width          float64 `json:"width,omitempty"`
	Height         float64 `json:"height,omitempty"`
	X              float64 `json:"x,omitempty"`
	Y              float64 `json:"y,omitempty"`
	Unit           string  `json:"unit,omitempty"`
	Before         string  `json:"before,omitempty"`
	Notes          *string `json:"notes,omitempty"`
	NotesUploadID  string  `json:"notes_upload_id,omitempty"`
}

func (in ImageInput) Validate() error {
	if in.Notes != nil && in.NotesUploadID != "" {
		return invalid("notes and notes_upload_id are mutually exclusive")
	}

	if e := required(in.PresentationID); e != nil {
		return e
	}

	if (in.UploadID == "") == (in.URL == "") {
		return invalid("provide exactly one owned upload_id or HTTPS image url")
	}

	if in.URL != "" {
		u, e := url.Parse(in.URL)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
			return invalid("image url must be HTTPS without credentials")
		}
	}

	if in.Width < 0 || in.Height < 0 {
		return invalid("image dimensions cannot be negative")
	}

	if in.Unit != "" && in.Unit != "PT" && in.Unit != "EMU" {
		return invalid("unit must be PT or EMU")
	}

	return nil
}

func (s *Service) imageURL(ctx context.Context, a core.Access, in ImageInput, operation string) (string, func(), error) {
	if in.UploadID != "" {
		if s.Transfers == nil {
			return "", nil, core.BeforeEffect(core.E("unavailable", 503, "image staging is unavailable"))
		}

		providerURL, done, err := s.Transfers.ProviderURL(ctx, in.UploadID, a, operation)

		return providerURL, done, wrapErr(err)
	}

	return in.URL, func() {}, nil
}

func (s *Service) finishImage(ctx context.Context, a core.Access, id string) error {
	if id == "" {
		return nil
	}

	return wrapErr(s.Transfers.FinishUpload(ctx, id, a, true, false))
}

func (s *Service) InsertImage(ctx context.Context, a core.Access, in ImageInput) (*api.BatchUpdatePresentationResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if e := required(in.SlideID); e != nil {
		return nil, core.BeforeEffect(e)
	}

	uri, revoke, e := s.imageURL(ctx, a, in, "slides.insert-image")
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	defer revoke()

	unit := in.Unit
	if unit == "" {
		unit = "PT"
	}

	props := &api.PageElementProperties{PageObjectId: in.SlideID, Transform: &api.AffineTransform{ScaleX: 1, ScaleY: 1, TranslateX: in.X, TranslateY: in.Y, Unit: unit}}
	if in.Width > 0 && in.Height > 0 {
		props.Size = &api.Size{Width: &api.Dimension{Magnitude: in.Width, Unit: unit}, Height: &api.Dimension{Magnitude: in.Height, Unit: unit}}
	}

	if in.ObjectID == "" {
		in.ObjectID = "googs_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	}

	result, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, Requests: []*api.Request{{CreateImage: &api.CreateImageRequest{ObjectId: in.ObjectID, Url: uri, ElementProperties: props}}}})
	if e != nil {
		return nil, e
	}

	if (in.Width == 0) != (in.Height == 0) {
		c, err := s.client(ctx, a.Account, true)
		if err != nil {
			return nil, err
		}

		page, err := c.Presentations.Pages.Get(in.PresentationID, in.SlideID).Context(ctx).Do()
		if err != nil {
			return nil, wrapErr(err)
		}
		var element *api.PageElement

		for _, el := range page.PageElements {
			if el != nil && el.ObjectId == in.ObjectID {
				element = el
				break
			}
		}

		if element == nil || element.Size == nil || element.Size.Width == nil || element.Size.Height == nil {
			return nil, core.E("provider_error", 502, "image inserted but intrinsic geometry unavailable")
		}
		dimension := func(d *api.Dimension) float64 {
			v := d.Magnitude
			if d.Unit == "EMU" && unit == "PT" {
				v /= 12700
			}

			if d.Unit == "PT" && unit == "EMU" {
				v *= 12700
			}

			return v
		}

		width, height := dimension(element.Size.Width), dimension(element.Size.Height)
		if width <= 0 || height <= 0 {
			return nil, core.E("provider_error", 502, "image inserted but intrinsic dimensions invalid")
		}

		scale := in.Width / width
		if in.Width == 0 {
			scale = in.Height / height
		}

		_, err = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, Requests: []*api.Request{{UpdatePageElementTransform: &api.UpdatePageElementTransformRequest{ObjectId: in.ObjectID, ApplyMode: "ABSOLUTE", Transform: &api.AffineTransform{ScaleX: scale, ScaleY: scale, TranslateX: in.X, TranslateY: in.Y, Unit: unit, ForceSendFields: []string{"TranslateX", "TranslateY"}}}}}})
		if err != nil {
			return nil, err
		}
	}

	if e = s.finishImage(ctx, a, in.UploadID); e != nil {
		return nil, e
	}

	return result, nil
}

func (s *Service) AddSlide(ctx context.Context, a core.Access, in ImageInput) (map[string]string, error) {
	return s.imageSlide(ctx, a, in, false)
}

func (s *Service) ReplaceSlide(ctx context.Context, a core.Access, in ImageInput) (map[string]string, error) {
	return s.imageSlide(ctx, a, in, true)
}

func (s *Service) imageSlide(ctx context.Context, a core.Access, in ImageInput, replace bool) (map[string]string, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.NotesUploadID != "" {
		operation := "slides.add-slide"
		if replace {
			operation = "slides.replace-slide"
		}

		text, finish, e := s.stagedText(ctx, a, operation, in.NotesUploadID, 1<<20)
		if e != nil {
			return nil, e
		}
		in.Notes, in.NotesUploadID = &text, ""
		result, err := s.applyImageSlide(ctx, a, in, replace)

		return result, finish(err)
	}

	return s.applyImageSlide(ctx, a, in, replace)
}

func (s *Service) applyImageSlide(ctx context.Context, a core.Access, in ImageInput, replace bool) (map[string]string, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	presentation, e := c.Presentations.Get(in.PresentationID).Context(ctx).Do()
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if presentation.PageSize == nil || presentation.PageSize.Width == nil || presentation.PageSize.Height == nil || presentation.RevisionId == "" {
		return nil, core.BeforeEffect(core.E("provider_error", 502, "presentation geometry or revision is unavailable"))
	}
	operation := "slides.add-slide"
	slideID := "googs_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	reqs := []*api.Request{}

	if replace {
		operation = "slides.replace-slide"

		if reqErr := required(in.SlideID); reqErr != nil {
			return nil, core.BeforeEffect(reqErr)
		}

		page, _ := findSlidesPageByID(presentation, in.SlideID)
		if page == nil {
			return nil, core.BeforeEffect(core.E("not_found", 404, "slide not found"))
		}
		slideID = in.SlideID

		for _, el := range page.PageElements {
			if el != nil {
				reqs = append(reqs, &api.Request{DeleteObject: &api.DeleteObjectRequest{ObjectId: el.ObjectId}})
			}
		}
	} else {
		create := &api.CreateSlideRequest{ObjectId: slideID, SlideLayoutReference: &api.LayoutReference{PredefinedLayout: "BLANK"}}

		if in.Before != "" {
			_, index := findSlidesPageByID(presentation, in.Before)
			if index < 0 {
				return nil, core.BeforeEffect(core.E("not_found", 404, "before slide not found"))
			}
			create.InsertionIndex = int64(index)
			create.ForceSendFields = []string{"InsertionIndex"}
		}

		reqs = append(reqs, &api.Request{CreateSlide: create})
	}

	uri, revoke, e := s.imageURL(ctx, a, in, operation)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	defer revoke()

	reqs = append(reqs, &api.Request{CreateImage: &api.CreateImageRequest{Url: uri, ElementProperties: &api.PageElementProperties{PageObjectId: slideID, Size: presentation.PageSize, Transform: &api.AffineTransform{ScaleX: 1, ScaleY: 1, Unit: "EMU"}}}})
	if _, e = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, Requests: reqs, RequiredRevisionID: presentation.RevisionId}); e != nil {
		return nil, e
	}

	if e = s.finishImage(ctx, a, in.UploadID); e != nil {
		return nil, e
	}

	if in.Notes != nil {
		if _, e = s.Notes(ctx, a, NotesInput{DeleteInput: DeleteInput{MutationInput: in.MutationInput, PresentationID: in.PresentationID, SlideID: slideID}, Notes: in.Notes}); e != nil {
			return nil, core.E("provider_error", 502, "slide image changed but speaker notes update failed; reconcile the presentation")
		}
	}

	return map[string]string{"presentation_id": in.PresentationID, "slide_id": slideID}, nil
}

func (s *Service) registerImages(r *registry.Registry) error {
	for _, entry := range []struct {
		id string
		fn func(context.Context, core.Access, ImageInput) (map[string]string, error)
	}{{"slides.add-slide", s.AddSlide}, {"slides.replace-slide", s.ReplaceSlide}} {
		effect := "write"
		if entry.id == "slides.replace-slide" {
			effect = "destructive"
		}
		d := s.descriptor(entry.id, "", effect, "Create or replace a full-slide image from an owned staged upload or an explicit HTTPS URL. Optional speaker notes are applied after image creation.")

		d.AcceptsUpload = true
		if e := registry.Add(r, d, entry.fn); e != nil {
			return wrapErr(e)
		}
	}
	d := s.descriptor("slides.insert-image", "", "write", "Insert an owned staged image or explicit HTTPS image into a slide with size and position controls.")
	d.AcceptsUpload = true

	return wrapErr(registry.Add(r, d, s.InsertImage))
}
