package docs

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	_ "image/gif"  // register the GIF decoder for image.DecodeConfig
	_ "image/jpeg" // register the JPEG decoder for image.DecodeConfig
	_ "image/png"  // register the PNG decoder for image.DecodeConfig
	"io"
	"math"
	"net/url"
	"strings"

	driveapi "google.golang.org/api/drive/v3"
	googleapi "google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/strictjson"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type ImageInput struct {
	widthProvided bool
	registry.MutationInput
	DocumentID   string  `json:"document_id"`
	Tab          string  `json:"tab,omitempty"`
	Name         string  `json:"name,omitempty"`
	Parent       string  `json:"parent,omitempty"`
	OnRestricted string  `json:"on_restricted,omitempty"`
	UploadID     string  `json:"upload_id,omitempty"`
	URL          string  `json:"url,omitempty"`
	Index        *int64  `json:"index,omitempty"`
	Before       string  `json:"before,omitempty"`
	After        string  `json:"after,omitempty"`
	At           string  `json:"at,omitempty"`
	Occurrence   *int    `json:"occurrence,omitempty"`
	MatchCase    bool    `json:"match_case,omitempty"`
	Width        float64 `json:"width,omitempty"`
	Height       float64 `json:"height,omitempty"`
	ObjectID     string  `json:"object_id,omitempty"`
	MatchAlt     string  `json:"match_alt,omitempty"`
}

func (in *ImageInput) UnmarshalJSON(data []byte) error {
	type wire ImageInput

	var decoded wire
	if e := strictjson.Decode(data, &decoded); e != nil {
		return wrapErr(e)
	}

	var fields map[string]json.RawMessage
	if e := json.Unmarshal(data, &fields); e != nil {
		return wrapErr(e)
	}
	*in = ImageInput(decoded)
	_, in.widthProvided = fields["width"]

	return nil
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

	if in.OnRestricted != "" && in.OnRestricted != "error" && in.OnRestricted != "link" {
		return invalid("on_restricted must be error or link")
	}

	if in.URL != "" && (in.Name != "" || in.Parent != "" || in.OnRestricted == "link") {
		return invalid("name, parent and on_restricted=link require upload_id")
	}

	if len(in.Name) > 1024 || strings.ContainsAny(in.Name, "\r\n\x00") {
		return invalid("invalid Drive filename")
	}

	if in.Parent != "" {
		if e := required(in.Parent); e != nil {
			return e
		}
	}

	if math.IsNaN(in.Width) || math.IsNaN(in.Height) || math.IsInf(in.Width, 0) || math.IsInf(in.Height, 0) || in.Width < 0 || in.Height < 0 {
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

	anchor := in.At
	if in.Before != "" {
		anchor = in.Before
	}

	if in.After != "" {
		anchor = in.After
	}

	return (UpdateInput{DocumentID: in.DocumentID, Index: in.Index, At: anchor, Occurrence: in.Occurrence, MatchCase: in.MatchCase}).Validate()
}

// ImageResult reports the durable Drive copy without new public permissions separately from the Docs write.
// Provider fetch URLs are deliberately excluded from MCP output.
type ImageResult struct {
	DocumentID             string                           `json:"document_id"`
	Response               *api.BatchUpdateDocumentResponse `json:"response,omitempty"`
	UploadedFileID         string                           `json:"uploaded_file_id,omitempty"`
	UploadedFileName       string                           `json:"uploaded_file_name,omitempty"`
	UploadedFileURL        string                           `json:"uploaded_file_url,omitempty"`
	PublicSharingRequested bool                             `json:"public_sharing_requested"`
}
type imageSource struct {
	uri        string
	revoke     func()
	claimed    bool
	dispatched bool
	result     *ImageResult
}

func (s *Service) prepareImageSource(ctx context.Context, a core.Access, in ImageInput, operation string) (source *imageSource, retErr error) {
	source = &imageSource{uri: in.URL, revoke: func() {}, result: &ImageResult{DocumentID: in.DocumentID}}
	if in.UploadID == "" {
		return source, nil
	}

	if s.Transfers == nil {
		return nil, core.BeforeEffect(invalid("image staging unavailable"))
	}
	// Complete Google scope preflight before claiming or creating any file.
	drive, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	metadata, e := s.Transfers.Status(ctx, in.UploadID, a)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}

	if metadata.MIMEType != "image/png" && metadata.MIMEType != "image/jpeg" && metadata.MIMEType != "image/gif" {
		return nil, core.BeforeEffect(invalid("staged image must be PNG, JPEG or GIF"))
	}

	if metadata.Size > 50<<20 {
		return nil, core.BeforeEffect(invalid("image exceeds Google Docs 50 MiB limit"))
	}

	source.uri, source.revoke, e = s.Transfers.ProviderURL(ctx, in.UploadID, a, operation)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	source.claimed = true

	defer func() {
		if retErr != nil {
			source.revoke()

			retErr = errors.Join(retErr, s.Transfers.FinishUpload(ctx, in.UploadID, a, false, !source.dispatched))
			if !source.dispatched {
				retErr = core.BeforeEffect(retErr)
			}
		}
	}()
	token := source.uri[strings.LastIndex(source.uri, "/")+1:]

	f, _, e := s.Transfers.OpenProvider(ctx, token)
	if e != nil {
		return source, wrapErr(e)
	}
	defer f.Close()

	config, format, e := image.DecodeConfig(io.LimitReader(f, metadata.Size))
	if e != nil {
		return source, invalid("staged bytes are not a valid PNG, JPEG or GIF")
	}

	expected := map[string]string{"png": "image/png", "jpeg": "image/jpeg", "gif": "image/gif"}[format]
	if expected != metadata.MIMEType || config.Width < 1 || config.Height < 1 || config.Width > 25000000 || config.Height > 25000000 || int64(config.Width)*int64(config.Height) > 25000000 {
		return source, invalid("image format or pixel dimensions are unsupported")
	}

	if _, e = f.Seek(0, io.SeekStart); e != nil {
		return source, wrapErr(e)
	}

	name := in.Name
	if name == "" {
		name = metadata.Filename
	}

	file := &driveapi.File{Name: name, MimeType: metadata.MIMEType}
	if in.Parent != "" {
		file.Parents = []string{in.Parent}
	}
	source.dispatched = true

	uploaded, e := drive.Files.Create(file).Media(f, googleapi.ContentType(metadata.MIMEType)).SupportsAllDrives(true).Fields("id,name,mimeType,webViewLink").Context(ctx).Do()
	if e != nil {
		return source, core.E("partial_effect", 502, "Drive image upload failed or is uncertain; inspect Drive before issuing a new request")
	}

	if uploaded.Id == "" {
		return source, core.E("partial_effect", 502, "Drive image upload omitted its identifier; inspect Drive before retrying")
	}
	source.result.UploadedFileID = uploaded.Id
	source.result.UploadedFileName = uploaded.Name
	source.result.UploadedFileURL = uploaded.WebViewLink
	source.result.PublicSharingRequested = false

	return source, nil
}

func (s *Service) finishImage(ctx context.Context, a core.Access, in ImageInput, source *imageSource, response *api.BatchUpdateDocumentResponse, err error) (*ImageResult, error) {
	source.revoke()

	if err != nil {
		if source.dispatched {
			return source.result, core.E("partial_effect", 502, "Drive image "+source.result.UploadedFileID+" was created, but Docs update failed or is uncertain; inspect the document and Drive copy before retrying")
		}

		return nil, err
	}

	source.result.Response = response
	if source.claimed {
		if e := s.Transfers.FinishUpload(ctx, in.UploadID, a, true, false); e != nil {
			return source.result, wrapErr(e)
		}
	}

	return source.result, nil
}

func (s *Service) InsertImage(ctx context.Context, a core.Access, in ImageInput) (*ImageResult, error) {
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
	if strings.EqualFold(anchor, "end") {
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

	place, e := resolveUpdate(UpdateInput{DocumentID: in.DocumentID, Index: in.Index}, l)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	requests := []*api.Request{}

	if anchor != "" {
		matches := docsedit.FindTextRanges(&api.Document{Body: l.tab.Body}, anchor, docsedit.SearchOptions{MatchCase: true, PreserveHTMLEntities: true, RequireTextSegment: true, TabID: l.id})

		n := 1
		if occurrence != nil {
			n = *occurrence
		}

		if n < 1 || n > len(matches) {
			return nil, core.BeforeEffect(core.E("not_found", 404, "image anchor occurrence not found"))
		}
		match := matches[n-1]

		place.Index = match.StartIndex
		if in.After != "" {
			place.Index = match.EndIndex
			if place.Index >= l.segment.BodyEndIndex {
				return nil, core.BeforeEffect(invalid("after anchor resolves outside document body"))
			}
		}

		if in.At != "" && !strings.EqualFold(in.At, "end") {
			requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: match.StartIndex, End: match.EndIndex}, l.id))
		}
	}

	source, e := s.prepareImageSource(ctx, a, in, "docs.insert-image")
	if e != nil {
		return nil, e
	}
	defer source.revoke()
	insert := &api.InsertInlineImageRequest{Uri: source.uri, Location: &api.Location{Index: place.Index, TabId: l.id}}

	width := in.Width
	if width == 0 && !in.widthProvided {
		width = 468
	}

	insert.ObjectSize = &api.Size{}
	if width > 0 {
		insert.ObjectSize.Width = &api.Dimension{Magnitude: width, Unit: "PT"}
	}

	if in.Height > 0 {
		insert.ObjectSize.Height = &api.Dimension{Magnitude: in.Height, Unit: "PT"}
	}

	requests = append(requests, &api.Request{InsertInlineImage: insert})
	result, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: l.document.RevisionId, Requests: requests})

	return s.finishImage(ctx, a, in, source, result, e)
}

func (s *Service) ReplaceImage(ctx context.Context, a core.Access, in ImageInput) (*ImageResult, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.Before != "" || in.After != "" || in.Index != nil || in.At != "" || in.Occurrence != nil || in.MatchCase || in.Width != 0 || in.Height != 0 {
		return nil, core.BeforeEffect(invalid("image replacement does not accept insertion placement or dimensions"))
	}

	l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if e != nil {
		return nil, e
	}
	objects := map[string]*api.EmbeddedObject{}

	for candidate, obj := range l.tab.InlineObjects {
		if obj.InlineObjectProperties != nil && obj.InlineObjectProperties.EmbeddedObject != nil {
			objects[candidate] = obj.InlineObjectProperties.EmbeddedObject
		}
	}

	for candidate, obj := range l.tab.PositionedObjects {
		if obj.PositionedObjectProperties != nil && obj.PositionedObjectProperties.EmbeddedObject != nil {
			objects[candidate] = obj.PositionedObjectProperties.EmbeddedObject
		}
	}

	id := in.ObjectID
	if id != "" {
		if objects[id] == nil {
			return nil, core.BeforeEffect(core.E("not_found", 404, "image object not found in selected tab"))
		}
	} else {
		for candidate, embed := range objects {
			if in.MatchAlt == "" || strings.Contains(strings.ToLower(embed.Title), strings.ToLower(in.MatchAlt)) || strings.Contains(strings.ToLower(embed.Description), strings.ToLower(in.MatchAlt)) {
				if id != "" {
					return nil, core.BeforeEffect(invalid("image selection is ambiguous; use object_id"))
				}
				id = candidate
			}
		}

		if id == "" {
			return nil, core.BeforeEffect(core.E("not_found", 404, "image not found in selected tab"))
		}
	}

	source, e := s.prepareImageSource(ctx, a, in, "docs.replace-image")
	if e != nil {
		return nil, e
	}
	defer source.revoke()
	result, e := s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: l.document.RevisionId, Requests: []*api.Request{{ReplaceImage: &api.ReplaceImageRequest{ImageObjectId: id, Uri: source.uri, ImageReplaceMethod: "CENTER_CROP", TabId: l.id}}}})

	return s.finishImage(ctx, a, in, source, result, e)
}

func (s *Service) registerImages(r *registry.Registry) error {
	for _, entry := range []struct {
		id string
		fn func(context.Context, core.Access, ImageInput) (*ImageResult, error)
	}{{"docs.insert-image", s.InsertImage}, {"docs.replace-image", s.ReplaceImage}} {
		d := s.descriptor(entry.id, "", "write", "Insert or replace a document image using an owned staged upload or an explicit HTTPS URL; image bytes never pass through MCP. Staged images persist in Drive with optional name and parent, inheriting folder permissions without creating public ACLs; on_restricted accepts error/link for compatibility, but public-sharing restrictions do not apply because Google fetches a temporary provider URL without Drive ACL changes.")

		d.AcceptsUpload = true
		if e := registry.Add(r, d, entry.fn); e != nil {
			return wrapErr(e)
		}
	}

	return nil
}
