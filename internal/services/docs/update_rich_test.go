package docs

import (
	"context"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestUpdateMarkdownTableAndImageMultiPassRevisions(t *testing.T) {
	runMarkdownTableImageMultiPass(t, func(s Service) error {
		_, err := s.Update(context.Background(), core.Access{}, UpdateInput{DocumentID: "doc", Tab: "tab", Text: "| H😀 | ![photo](https://example.com/photo.png){width=120} |\n|---|---|", Markdown: true, ReplaceRange: "1:4"})

		return err
	})
}

func TestUpdateStagedMarkdownImageLifecycleAndSplitRuns(t *testing.T) {
	runStagedMarkdownImageLifecycle(t, "docs.update", func(s Service, a core.Access, uploadID string) error {
		_, e := s.Update(context.Background(), a, UpdateInput{DocumentID: "doc", Markdown: true, Text: "😀 ![photo](upload:" + uploadID + ")"})

		return e
	})
}
