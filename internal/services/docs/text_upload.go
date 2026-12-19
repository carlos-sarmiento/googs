package docs

import (
	"context"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
)

// Write claims staged text for this operation only. Ambiguous provider errors keep
// the input claimed so replay cannot duplicate a possibly successful write.
func (s *Service) Write(ctx context.Context, a core.Access, in WriteInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.UploadID == "" {
		return s.writeInline(ctx, a, in)
	}

	return s.withStagedText(ctx, a, in.UploadID, "docs.write", func(text string) (*api.BatchUpdateDocumentResponse, error) {
		in.UploadID = ""
		in.Text = text

		return s.writeInline(ctx, a, in)
	})
}

func (s *Service) withStagedText(ctx context.Context, a core.Access, uploadID, operation string, apply func(string) (*api.BatchUpdateDocumentResponse, error)) (*api.BatchUpdateDocumentResponse, error) {
	if s.Transfers == nil {
		return nil, core.BeforeEffect(invalid("text staging unavailable"))
	}

	f, _, e := s.Transfers.OpenUpload(ctx, uploadID, a, operation)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	const limit = 16 << 20
	data, e := io.ReadAll(io.LimitReader(f, limit+1))
	_ = f.Close()

	if e == nil && (len(data) > limit || !utf8.Valid(data)) {
		e = invalid("staged text must be valid UTF-8 and at most 16 MiB")
	}

	if e != nil {
		_ = s.Transfers.FinishUpload(ctx, uploadID, a, false, true)
		return nil, core.BeforeEffect(e)
	}

	out, e := apply(string(data))
	if e != nil {
		var before *core.BeforeEffectError
		if errors.As(e, &before) {
			_ = s.Transfers.FinishUpload(ctx, uploadID, a, false, true)
		}

		return out, e
	}

	if e = s.Transfers.FinishUpload(ctx, uploadID, a, true, false); e != nil {
		return out, wrapErr(e)
	}

	return out, nil
}

func (s *Service) Cell(ctx context.Context, a core.Access, in CellInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.UploadID == "" {
		return s.cellInline(ctx, a, in)
	}

	return s.withStagedText(ctx, a, in.UploadID, "docs.cell-update", func(text string) (*api.BatchUpdateDocumentResponse, error) {
		in.UploadID = ""
		in.Content = text

		return s.cellInline(ctx, a, in)
	})
}

// Create imports staged Markdown through the same native Docs rendering path.
// A created document is never recreated automatically after a later-stage error.
func (s *Service) Create(ctx context.Context, a core.Access, in CreateInput) (*api.Document, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}

	if in.UploadID == "" {
		return s.createEmpty(ctx, a, in)
	}
	var doc *api.Document
	_, err := s.withStagedText(ctx, a, in.UploadID, "docs.create", func(text string) (*api.BatchUpdateDocumentResponse, error) {
		plan, e := prepareRich(text)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}

		a, e = bindRichEmbedded(a, plan)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		// Validate locally knowable image ownership, binding, state and type
		// before creating a provider document. Release these no-effect claims;
		// the rich write takes its normal claims under the original create args.
		for _, id := range plan.uploadIDs {
			reader, metadata, err := s.Transfers.OpenUpload(ctx, id, a, "docs.create")
			if err != nil {
				return nil, core.BeforeEffect(err)
			}

			_ = reader.Close()

			if err = s.Transfers.FinishUpload(ctx, id, a, false, true); err != nil {
				return nil, core.BeforeEffect(err)
			}

			if !strings.HasPrefix(metadata.MIMEType, "image/") {
				return nil, core.BeforeEffect(invalid("owned Markdown image requires image MIME type"))
			}
		}

		doc, e = s.createEmpty(ctx, a, in)
		if e != nil {
			return nil, e
		}

		out, e := s.Write(ctx, a, WriteInput{MutationInput: in.MutationInput, DocumentID: doc.DocumentId, Text: text, Markdown: true, Replace: true, imageOperation: "docs.create"})
		if e != nil {
			return out, core.E("partial_effect", 502, "document "+doc.DocumentId+" was created but Markdown import failed or is uncertain; do not repeat creation")
		}

		return out, nil
	})

	return doc, err
}
