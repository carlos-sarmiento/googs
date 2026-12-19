package docs

import (
	"context"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
)

func (s *Service) checkWriteOrphans(ctx context.Context, a core.Access, in WriteInput, tab *api.DocumentTab, text string) error {
	comments, err := s.Comments(ctx, a, CommentListInput{DocumentID: in.DocumentID, All: true})
	if err != nil {
		return err
	}

	if !comments.Complete {
		return core.E("provider_error", 502, "cannot verify comment anchors from an incomplete list")
	}
	normalize := func(v string) string { return strings.Join(strings.Fields(v), " ") }
	outgoing := normalize(text)

	for _, c := range comments.Items {
		if c == nil || c.Resolved || c.Deleted || c.QuotedFileContent == nil {
			continue
		}

		quote := c.QuotedFileContent.Value
		if strings.TrimSpace(quote) == "" {
			continue
		}

		current := docsedit.FindTextRanges(&api.Document{Body: tab.Body}, quote, docsedit.SearchOptions{NormalizeWhitespace: true})
		if len(current) > 0 && !strings.Contains(outgoing, normalize(quote)) {
			return core.E("conflict", 409, "replacement would orphan open comment "+c.Id)
		}
	}

	return nil
}
