package docs

import (
	"context"
	"io"
	"unicode/utf8"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
)

// WriteToolInput separates optional preview UUIDs from the internal mutation API.
type WriteToolInput struct {
	PlanMutationInput
	FormatOptions
	LayoutOptions
	DocumentID         string `json:"document_id"`
	Text               string `json:"text,omitempty"`
	UploadID           string `json:"upload_id,omitempty"`
	Tab                string `json:"tab,omitempty"`
	Append             *bool  `json:"append,omitempty"`
	Replace            bool   `json:"replace,omitempty"`
	Markdown           bool   `json:"markdown,omitempty"`
	Pageless           bool   `json:"pageless,omitempty"`
	CheckOrphans       bool   `json:"check_orphans,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
	PlanOnly           bool   `json:"plan_only,omitempty"`
}

func (in WriteToolInput) input() WriteInput {
	return WriteInput{MutationInput: in.mutation(), FormatOptions: in.FormatOptions, LayoutOptions: in.LayoutOptions, DocumentID: in.DocumentID, Text: in.Text, UploadID: in.UploadID, Tab: in.Tab, Append: in.Append, Replace: in.Replace, Markdown: in.Markdown, Pageless: in.Pageless, CheckOrphans: in.CheckOrphans, RequiredRevisionID: in.RequiredRevisionID}
}

func (in WriteToolInput) Validate() error {
	if in.PlanOnly && (in.Markdown || in.Pageless || in.any()) {
		return invalid("write plans support plain text without page layout; plan layout separately")
	}

	return in.input().Validate()
}

func (s *Service) WriteTool(ctx context.Context, a core.Access, in WriteToolInput) (*PlannedDocBatch, error) {
	if err := in.Validate(); err != nil {
		return nil, core.BeforeEffect(err)
	}

	if !in.PlanOnly {
		out, err := s.Write(ctx, a, in.input())
		if err != nil {
			return nil, err
		}

		return &PlannedDocBatch{DocumentID: in.DocumentID, Applied: true, Response: out}, nil
	}

	text := in.Text
	if in.UploadID != "" {
		if s.Transfers == nil {
			return nil, core.BeforeEffect(invalid("text staging unavailable"))
		}

		f, _, err := s.Transfers.OpenUpload(ctx, in.UploadID, a, "docs.write")
		if err != nil {
			return nil, core.BeforeEffect(err)
		}
		data, err := io.ReadAll(io.LimitReader(f, (16<<20)+1))
		_ = f.Close()
		restore := s.Transfers.FinishUpload(ctx, in.UploadID, a, false, true)

		if err != nil {
			return nil, core.BeforeEffect(err)
		}

		if restore != nil {
			return nil, core.BeforeEffect(restore)
		}

		if len(data) > 16<<20 || !utf8.Valid(data) {
			return nil, core.BeforeEffect(invalid("staged text must be UTF-8 and at most 16 MiB"))
		}
		text = string(data)
	}

	c, err := s.client(ctx, a.Account, false)
	if err != nil {
		return nil, err
	}

	doc, err := c.Documents.Get(in.DocumentID).IncludeTabsContent(true).Context(ctx).Do()
	if err != nil {
		return nil, wrapErr(err)
	}

	tab, p, err := selectTab(doc, in.Tab)
	if err != nil {
		return nil, err
	}

	if tab == nil || tab.Body == nil {
		return nil, invalid("document has no editable body")
	}

	end := int64(2)
	for _, e := range tab.Body.Content {
		if e != nil && e.EndIndex > end {
			end = e.EndIndex
		}
	}

	index := int64(1)
	if !in.Replace {
		index = docsedit.AppendIndex(end)
	}

	requests, err := docsedit.BuildWriteRequests(docsedit.WriteOptions{EndIndex: end, InsertIndex: index, Text: text, TabID: info(p).ID, Append: !in.Replace, Format: in.options()})
	if err != nil {
		return nil, wrapErr(err)
	}

	if text == "" {
		requests = nil
		if in.Replace && end > 2 {
			requests = []*api.Request{docsedit.BuildDeleteRequest(docsedit.Range{Start: 1, End: end - 1}, info(p).ID)}
		}
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}

	if revision == "" {
		return nil, core.E("provider_error", 502, "revision required for safe write plan")
	}

	return s.finishRequests(ctx, a, in.DocumentID, in.mutation(), requests, revision, true)
}
