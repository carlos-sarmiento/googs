package docs

import (
	"context"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"net/url"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	api "google.golang.org/api/docs/v1"
)

type ImageInput struct {
	registry.MutationInput
	DocumentID string  `json:"document_id"`
	Tab        string  `json:"tab,omitempty"`
	UploadID   string  `json:"upload_id,omitempty"`
	URL        string  `json:"url,omitempty"`
	Index      *int64  `json:"index,omitempty"`
	Before     string  `json:"before,omitempty"`
	After      string  `json:"after,omitempty"`
	At         string  `json:"at,omitempty"`
	Occurrence *int    `json:"occurrence,omitempty"`
	MatchCase  bool    `json:"match_case,omitempty"`
	Width      float64 `json:"width,omitempty"`
	Height     float64 `json:"height,omitempty"`
	ObjectID   string  `json:"object_id,omitempty"`
	MatchAlt   string  `json:"match_alt,omitempty"`
}

func (in ImageInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if (in.UploadID == "") == (in.URL == "") {
		return invalid("provide exactly one owned upload_id or HTTPS image url")
	}
	if in.URL != "" {
		u, e := url.Parse(in.URL)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
			return invalid("image url must use HTTPS without embedded credentials")
		}
	}
	if in.Width < 0 || in.Height < 0 {
		return invalid("image dimensions cannot be negative")
	}
	choices := 0
	for _, v := range []string{in.Before, in.After, in.At} {
		if v != "" {
			choices++
		}
	}
	if in.Index != nil {
		choices++
	}
	if choices > 1 {
		return invalid("index, at, before and after are mutually exclusive")
	}
	if in.ObjectID != "" && in.MatchAlt != "" {
		return invalid("object_id and match_alt are mutually exclusive")
	}
	return (UpdateInput{DocumentID: in.DocumentID, Index: in.Index, At: in.At, Occurrence: in.Occurrence, MatchCase: in.MatchCase}).Validate()
}
func (s *Service) imageURL(a core.Access, in ImageInput, operation string) (string, func(), error) {
	if in.UploadID != "" {
		if s.Transfers == nil {
			return "", nil, core.BeforeEffect(invalid("image staging unavailable"))
		}
		return s.Transfers.ProviderURL(in.UploadID, a, operation)
	}
	return in.URL, func() {}, nil
}
func (s *Service) InsertImage(ctx context.Context, a core.Access, in ImageInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	if in.ObjectID != "" || in.MatchAlt != "" {
		return nil, core.BeforeEffect(invalid("object_id and match_alt apply only to image replacement"))
	}
	l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if e != nil {
		return nil, e
	}
	anchor := in.At
	if anchor == "end" {
		anchor = ""
	}
	if in.Before != "" {
		anchor = in.Before
	}
	if in.After != "" {
		anchor = in.After
	}
	occurrence := in.Occurrence
	if occurrence == nil && anchor != "" {
		first := 1
		occurrence = &first
	}
	place, e := resolveUpdate(UpdateInput{DocumentID: in.DocumentID, Index: in.Index, At: anchor, Occurrence: occurrence, MatchCase: in.MatchCase}, l)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	requests := []*api.Request{}
	if anchor != "" {
		matches := docsedit.FindTextRanges(&api.Document{Body: l.tab.Body}, anchor, docsedit.SearchOptions{MatchCase: in.MatchCase, TabID: l.id})
		n := 1
		if occurrence != nil {
			n = *occurrence
		}
		match := matches[n-1]
		if in.After != "" {
			place.Index = match.EndIndex
			if place.Index >= l.segment.BodyEndIndex {
				return nil, core.BeforeEffect(invalid("after anchor resolves outside document body"))
			}
		}
		if in.At != "" && in.At != "end" {
			requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: match.StartIndex, End: match.EndIndex}, l.id))
		}
	}
	uri, revoke, e := s.imageURL(a, in, "docs.insert-image")
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	defer revoke()
	insert := &api.InsertInlineImageRequest{Uri: uri, Location: &api.Location{Index: place.Index, TabId: l.id}}
	width := in.Width
	if width == 0 {
		width = 468
	}
	insert.ObjectSize = &api.Size{Width: &api.Dimension{Magnitude: width, Unit: "PT"}}
	if in.Height > 0 {
		insert.ObjectSize.Height = &api.Dimension{Magnitude: in.Height, Unit: "PT"}
	}
	requests = append(requests, &api.Request{InsertInlineImage: insert})
	result, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: l.document.RevisionId, Requests: requests})
	if e != nil {
		return nil, e
	}
	if in.UploadID != "" {
		if e = s.Transfers.FinishUpload(in.UploadID, a, true, false); e != nil {
			return nil, e
		}
	}
	return result, nil
}
func (s *Service) ReplaceImage(ctx context.Context, a core.Access, in ImageInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	if in.ObjectID == "" && in.MatchAlt == "" {
		return nil, core.BeforeEffect(invalid("object_id or match_alt is required"))
	}
	if in.Before != "" || in.After != "" || in.Index != nil || in.At != "" || in.Occurrence != nil || in.MatchCase || in.Width != 0 || in.Height != 0 {
		return nil, core.BeforeEffect(invalid("image replacement does not accept insertion placement or dimensions"))
	}
	l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if e != nil {
		return nil, e
	}
	id := in.ObjectID
	if id == "" {
		for candidate, obj := range l.tab.InlineObjects {
			if obj.InlineObjectProperties == nil || obj.InlineObjectProperties.EmbeddedObject == nil {
				continue
			}
			embed := obj.InlineObjectProperties.EmbeddedObject
			if strings.Contains(strings.ToLower(embed.Title), strings.ToLower(in.MatchAlt)) || strings.Contains(strings.ToLower(embed.Description), strings.ToLower(in.MatchAlt)) {
				if id != "" {
					return nil, core.BeforeEffect(invalid("alt text is ambiguous; use object_id"))
				}
				id = candidate
			}
		}
		if id == "" {
			return nil, core.BeforeEffect(core.E("not_found", 404, "image alt text not found"))
		}
	}
	uri, revoke, e := s.imageURL(a, in, "docs.replace-image")
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	defer revoke()
	result, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: l.document.RevisionId, Requests: []*api.Request{{ReplaceImage: &api.ReplaceImageRequest{ImageObjectId: id, Uri: uri, ImageReplaceMethod: "CENTER_CROP", TabId: l.id}}}})
	if e != nil {
		return nil, e
	}
	if in.UploadID != "" {
		if e = s.Transfers.FinishUpload(in.UploadID, a, true, false); e != nil {
			return nil, e
		}
	}
	return result, nil
}
func (s *Service) registerImages(r *registry.Registry) error {
	for _, entry := range []struct {
		id string
		fn func(context.Context, core.Access, ImageInput) (*api.BatchUpdateDocumentResponse, error)
	}{{"docs.insert-image", s.InsertImage}, {"docs.replace-image", s.ReplaceImage}} {
		d := s.descriptor(entry.id, "", "write", "Insert or replace a document image using an owned staged upload or an explicit HTTPS URL; image bytes never pass through MCP.")
		d.AcceptsUpload = true
		if e := registry.Add(r, d, entry.fn); e != nil {
			return e
		}
	}
	return nil
}
