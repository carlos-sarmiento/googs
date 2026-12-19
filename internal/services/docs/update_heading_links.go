package docs

import (
	"context"
	"strconv"
	"strings"
	"unicode"

	docs "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
)

type markdownHeadingTarget struct {
	headingID string
	tabID     string
}

type markdownHeadingMatchKey struct {
	text       string
	occurrence int
}

type markdownParagraphRef struct {
	paragraph  *docs.Paragraph
	startIndex int64
	endIndex   int64
}

// finishUpdateHeadingLinks resolves fragment links only inside the freshly
// inserted range. Tail length survives structural tables/images and prevents
// rewriting unrelated existing links following the update.
func (s *Service) finishUpdateHeadingLinks(ctx context.Context, a core.Access, in UpdateInput, tabID string, start, tail int64, out *docs.BatchUpdateDocumentResponse) (*docs.BatchUpdateDocumentResponse, error) {
	revision := richRevision(out)

	l, e := s.richLoad(ctx, a, WriteInput{MutationInput: in.mutation(), DocumentID: in.DocumentID, Tab: tabID}, revision)
	if e != nil {
		return out, e
	}
	limit := l.segment.BodyEndIndex - tail
	paragraphs, auto, explicit := markdownHeadingLinkTargets(l.tab.Body.Content, tabID, docsmarkdown.ExplicitHeadingAnchors(in.Text), start, limit)
	var requests []*docs.Request

	for _, ref := range paragraphs {
		if ref.paragraph == nil {
			continue
		}

		for _, pe := range ref.paragraph.Elements {
			if pe == nil || pe.TextRun == nil || pe.TextRun.TextStyle == nil || pe.TextRun.TextStyle.Link == nil || pe.StartIndex < start || pe.StartIndex >= limit {
				continue
			}

			link := pe.TextRun.TextStyle.Link
			if strings.HasPrefix(link.Url, "#heading=") {
				continue
			}

			slug, ok := strings.CutPrefix(link.Url, "#")
			if !ok {
				continue
			}
			slug = strings.TrimSpace(slug)

			target, ok := explicit[slug]
			if !ok {
				target, ok = auto[slug]
			}

			if !ok || target.headingID == "" {
				continue
			}

			destination := &docs.Link{HeadingId: target.headingID}
			if target.tabID != "" {
				destination = &docs.Link{Heading: &docs.HeadingLink{Id: target.headingID, TabId: target.tabID}}
			}
			requests = append(requests, &docs.Request{UpdateTextStyle: &docs.UpdateTextStyleRequest{Range: &docs.Range{StartIndex: pe.StartIndex, EndIndex: pe.EndIndex, TabId: tabID}, TextStyle: &docs.TextStyle{Link: destination}, Fields: "link"}})
		}
	}

	if len(requests) == 0 {
		return out, nil
	}

	result, e := s.Batch(ctx, a, BatchInput{MutationInput: in.mutation(), DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: revision})
	if e != nil {
		return out, richFailure("heading link resolution")
	}

	return result, nil
}

func markdownHeadingLinkTargets(content []*docs.StructuralElement, resolvedTabID string, explicitAnchors []docsmarkdown.ExplicitHeadingAnchor, minIndex int64, maxIndex int64) ([]markdownParagraphRef, map[string]markdownHeadingTarget, map[string]markdownHeadingTarget) {
	paragraphs := markdownParagraphsInContent(content, minIndex)
	autoHeadingBySlug := map[string]markdownHeadingTarget{}
	explicitHeadingBySlug := map[string]markdownHeadingTarget{}
	explicitHeadingByKey := map[markdownHeadingMatchKey]string{}

	for _, explicit := range explicitAnchors {
		anchor := strings.TrimSpace(explicit.Anchor)

		text := docsmarkdown.HeadingNormalizedText(explicit.Text)
		if anchor == "" || text == "" || explicit.Occurrence <= 0 {
			continue
		}
		explicitHeadingByKey[markdownHeadingMatchKey{
			text:       text,
			occurrence: explicit.Occurrence,
		}] = anchor
	}
	slugCounts := map[string]int{}
	usedHeadingSlugs := map[string]bool{}
	headingTextCounts := map[string]int{}

	for _, ref := range paragraphs {
		if ref.paragraph == nil || ref.paragraph.ParagraphStyle == nil {
			continue
		}

		if minIndex > 0 && ref.startIndex < minIndex {
			continue
		}

		if maxIndex > 0 && ref.startIndex >= maxIndex {
			continue
		}

		style := ref.paragraph.ParagraphStyle
		if !strings.HasPrefix(style.NamedStyleType, "HEADING_") || strings.TrimSpace(style.HeadingId) == "" {
			continue
		}
		text := markdownHeadingParagraphText(ref.paragraph)
		target := markdownHeadingTarget{headingID: style.HeadingId, tabID: resolvedTabID}
		matchText := docsmarkdown.HeadingNormalizedText(text)
		headingTextCounts[matchText]++

		explicit := explicitHeadingByKey[markdownHeadingMatchKey{
			text:       matchText,
			occurrence: headingTextCounts[matchText],
		}]
		if explicit != "" {
			explicitHeadingBySlug[explicit] = target
			usedHeadingSlugs[explicit] = true
		} else if slug := markdownHeadingSlug(text, slugCounts, usedHeadingSlugs); slug != "" {
			autoHeadingBySlug[slug] = target
		}
	}

	return paragraphs, autoHeadingBySlug, explicitHeadingBySlug
}

func markdownParagraphsInContent(content []*docs.StructuralElement, minIndex int64) []markdownParagraphRef {
	var paragraphs []markdownParagraphRef
	appendMarkdownParagraphs(&paragraphs, content, minIndex)

	return paragraphs
}

func appendMarkdownParagraphs(paragraphs *[]markdownParagraphRef, content []*docs.StructuralElement, minIndex int64) {
	for _, el := range content {
		if el == nil {
			continue
		}

		if el.Paragraph != nil {
			if minIndex == 0 || el.EndIndex > minIndex {
				*paragraphs = append(*paragraphs, markdownParagraphRef{
					paragraph:  el.Paragraph,
					startIndex: el.StartIndex,
					endIndex:   el.EndIndex,
				})
			}
		}

		if el.Table == nil {
			continue
		}

		for _, row := range el.Table.TableRows {
			if row == nil {
				continue
			}

			for _, cell := range row.TableCells {
				if cell != nil {
					appendMarkdownParagraphs(paragraphs, cell.Content, minIndex)
				}
			}
		}
	}
}

func markdownHeadingParagraphText(p *docs.Paragraph) string {
	var b strings.Builder

	for _, el := range p.Elements {
		if el != nil && el.TextRun != nil {
			b.WriteString(el.TextRun.Content)
		}
	}

	return strings.TrimSpace(b.String())
}

func markdownHeadingSlug(text string, seen map[string]int, used map[string]bool) string {
	text = strings.ToLower(strings.TrimSpace(text))
	var b strings.Builder
	lastHyphen := false

	for _, r := range text {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			b.WriteRune(r)
			lastHyphen = false
		case unicode.IsSpace(r) || r == '-':
			if b.Len() > 0 && !lastHyphen {
				b.WriteByte('-')
				lastHyphen = true
			}
		}
	}

	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return ""
	}

	n := seen[slug]
	for {
		candidate := slug
		if n > 0 {
			candidate = slug + "-" + strconv.Itoa(n)
		}
		seen[slug] = n + 1
		n++

		if !used[candidate] {
			used[candidate] = true
			return candidate
		}
	}
}
