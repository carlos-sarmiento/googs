package docs

import (
	"context"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
)

func (s *Service) Replace(ctx context.Context, a core.Access, in ReplaceInput) (*api.BatchUpdateDocumentResponse, error) {
	if err := in.Validate(); err != nil {
		return nil, core.BeforeEffect(err)
	}

	if in.UploadID != "" {
		return s.withStagedText(ctx, a, in.UploadID, "docs.find-replace", func(text string) (*api.BatchUpdateDocumentResponse, error) {
			in.UploadID = ""
			in.Replace = text

			return s.Replace(ctx, a, in)
		})
	}

	if !in.First && in.Format != "markdown" {
		return s.replaceAll(ctx, a, in)
	}

	return s.replaceMatches(ctx, a, in)
}

func (s *Service) replaceMatches(ctx context.Context, a core.Access, in ReplaceInput) (out *api.BatchUpdateDocumentResponse, err error) {
	attempted := false
	defer func() {
		if err != nil && !attempted {
			err = core.BeforeEffect(err)
		}
	}()

	l, err := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if err != nil {
		return nil, err
	}

	matches := docsedit.FindTextRanges(&api.Document{Body: l.tab.Body}, in.Find, docsedit.SearchOptions{MatchCase: in.MatchCase, PreserveHTMLEntities: true, RequireTextSegment: true, TabID: l.id})
	if len(matches) == 0 {
		return &api.BatchUpdateDocumentResponse{DocumentId: in.DocumentID}, nil
	}

	if in.First {
		matches = matches[:1]
	}
	var requests []*api.Request
	var combined richPlan

	for i := len(matches) - 1; i >= 0; i-- {
		match := matches[i]
		requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: match.StartIndex, End: match.EndIndex}, l.id))
		text := in.Replace
		var style []*api.Request

		if in.Format == "markdown" {
			rich, e := prepareRich(text)
			if e != nil {
				return nil, e
			}

			for _, img := range rich.images {
				if img.uploadID != "" {
					return nil, invalid("replacement Markdown images require public HTTPS URLs")
				}
			}
			style, text, _ = docsmarkdown.MarkdownToDocsRequests(rich.elements, match.StartIndex, l.id)
			combined.tables = append(combined.tables, rich.tables...)
			combined.images = append(combined.images, rich.images...)
		}

		if text != "" {
			requests = append(requests, docsedit.BuildInsertRequest(text, match.StartIndex, l.id))
			requests = append(requests, style...)
		}
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = l.document.RevisionId
	}
	attempted = true

	out, err = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: revision})
	if err != nil {
		return out, err
	}

	if len(combined.tables) > 0 || len(combined.images) > 0 {
		return s.finishRich(ctx, a, WriteInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Tab: l.id}, combined, out)
	}

	return out, nil
}
