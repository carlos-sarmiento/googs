package docs

import (
	"context"
	"strings"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsformat"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type FormatOptions struct {
	FontFamily        string    `json:"font_family,omitempty"`
	FontSize          float64   `json:"font_size,omitempty"`
	TextColor         string    `json:"text_color,omitempty"`
	Background        string    `json:"bg_color,omitempty"`
	Link              string    `json:"link,omitempty"`
	ClearLink         bool      `json:"no_link,omitempty"`
	Code              bool      `json:"code,omitempty"`
	Bold              bool      `json:"bold,omitempty"`
	ClearBold         bool      `json:"no_bold,omitempty"`
	Italic            bool      `json:"italic,omitempty"`
	ClearItalic       bool      `json:"no_italic,omitempty"`
	Underline         bool      `json:"underline,omitempty"`
	ClearUnderline    bool      `json:"no_underline,omitempty"`
	Strikethrough     bool      `json:"strikethrough,omitempty"`
	ClearStrike       bool      `json:"no_strikethrough,omitempty"`
	Alignment         string    `json:"alignment,omitempty"`
	LineSpacing       float64   `json:"line_spacing,omitempty"`
	SpacingMode       string    `json:"spacing_mode,omitempty"`
	HeadingLevel      *int      `json:"heading_level,omitempty"`
	NamedStyle        string    `json:"named_style,omitempty"`
	Bullets           bool      `json:"bullets,omitempty"`
	Ordered           bool      `json:"ordered,omitempty"`
	BulletPreset      string    `json:"bullet_preset,omitempty"`
	ClearBullets      bool      `json:"no_bullets,omitempty"`
	IndentStart       *float64  `json:"indent_start,omitempty"`
	IndentFirstLine   *float64  `json:"indent_first_line,omitempty"`
	IndentEnd         *float64  `json:"indent_end,omitempty"`
	SpaceAbove        *float64  `json:"space_above,omitempty"`
	SpaceBelow        *float64  `json:"space_below,omitempty"`
	KeepWithNext      *bool     `json:"keep_with_next,omitempty"`
	KeepLinesTogether *bool     `json:"keep_lines_together,omitempty"`
	LinkTarget        *api.Link `json:"link_target,omitempty"`
}

func (in FormatOptions) options() docsformat.Options {
	return docsformat.Options{
		FontFamily:        in.FontFamily,
		FontSize:          in.FontSize,
		TextColor:         in.TextColor,
		Background:        in.Background,
		Link:              in.Link,
		ClearLink:         in.ClearLink,
		Code:              in.Code,
		Bold:              in.Bold,
		ClearBold:         in.ClearBold,
		Italic:            in.Italic,
		ClearItalic:       in.ClearItalic,
		Underline:         in.Underline,
		ClearUnderline:    in.ClearUnderline,
		Strikethrough:     in.Strikethrough,
		ClearStrike:       in.ClearStrike,
		Alignment:         in.Alignment,
		LineSpacing:       in.LineSpacing,
		SpacingMode:       in.SpacingMode,
		HeadingLevel:      in.HeadingLevel,
		NamedStyle:        in.NamedStyle,
		Bullets:           in.Bullets,
		Ordered:           in.Ordered,
		BulletPreset:      in.BulletPreset,
		ClearBullets:      in.ClearBullets,
		IndentStart:       in.IndentStart,
		IndentFirstLine:   in.IndentFirstLine,
		IndentEnd:         in.IndentEnd,
		SpaceAbove:        in.SpaceAbove,
		SpaceBelow:        in.SpaceBelow,
		KeepWithNext:      in.KeepWithNext,
		KeepLinesTogether: in.KeepLinesTogether,
		ResolvedLink:      in.LinkTarget,
	}
}

type FormatInput struct {
	registry.AccountInput
	RequestID          string `json:"request_id,omitempty"`
	DocumentID         string `json:"document_id"`
	Tab                string `json:"tab,omitempty"`
	Segment            string `json:"segment,omitempty"`
	Match              string `json:"match,omitempty"`
	MatchAll           bool   `json:"match_all,omitempty"`
	MatchCase          bool   `json:"match_case,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
	PlanOnly           bool   `json:"plan_only,omitempty"`
	FormatOptions
}

func (in FormatInput) Validate() error {
	if err := required(in.DocumentID); err != nil {
		return err
	}

	if in.MatchAll && in.Match == "" {
		return invalid("match_all requires match")
	}
	_, err := docsformat.BuildRequests(in.options(), 1, 2, "")

	return wrapErr(err)
}

type LayoutInput struct {
	registry.AccountInput
	RequestID          string `json:"request_id,omitempty"`
	DocumentID         string `json:"document_id"`
	Tab                string `json:"tab,omitempty"`
	Layout             string `json:"layout,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
	PlanOnly           bool   `json:"plan_only,omitempty"`
	LayoutOptions
}

func (in LayoutInput) mode() (string, error) {
	if in.Layout == "" && in.any() {
		return "", nil
	}

	switch strings.ToLower(strings.TrimSpace(in.Layout)) {
	case "", "pageless":
		return "PAGELESS", nil
	case "pages", "paged":
		return "PAGES", nil
	}

	return "", invalid("layout must be pageless, pages, or paged")
}

func (in LayoutInput) Validate() error {
	if err := required(in.DocumentID); err != nil {
		return err
	}

	mode, err := in.mode()
	if err != nil {
		return err
	}
	_, err = buildUpdateDocumentStyleRequest(docsDocumentStyleOptions{Mode: mode, LayoutOptions: in.LayoutOptions})

	return err
}

func formatBody(tab *api.DocumentTab, segment string) (*api.Body, error) {
	if segment == "" {
		return tab.Body, nil
	}

	if v, ok := tab.Headers[segment]; ok {
		return &api.Body{Content: v.Content}, nil
	}

	if v, ok := tab.Footers[segment]; ok {
		return &api.Body{Content: v.Content}, nil
	}

	if v, ok := tab.Footnotes[segment]; ok {
		return &api.Body{Content: v.Content}, nil
	}

	return nil, core.E("not_found", 404, "document segment not found")
}

func styleSegment(requests []*api.Request, segment string) {
	for _, r := range requests {
		if r.UpdateTextStyle != nil {
			r.UpdateTextStyle.Range.SegmentId = segment
		}

		if r.UpdateParagraphStyle != nil {
			r.UpdateParagraphStyle.Range.SegmentId = segment
		}

		if r.CreateParagraphBullets != nil {
			r.CreateParagraphBullets.Range.SegmentId = segment
		}

		if r.DeleteParagraphBullets != nil {
			r.DeleteParagraphBullets.Range.SegmentId = segment
		}
	}
}

func (s *Service) Format(ctx context.Context, a core.Access, in FormatInput) (*PlannedDocBatch, error) {
	if err := in.Validate(); err != nil {
		return nil, core.BeforeEffect(err)
	}
	// Plan-only uses readonly credentials; it cannot submit the returned requests.
	c, err := s.client(ctx, a.Account, !in.PlanOnly)
	if err != nil {
		return nil, core.BeforeEffect(err)
	}

	doc, err := c.Documents.Get(in.DocumentID).IncludeTabsContent(true).Context(ctx).Do()
	if err != nil {
		return nil, core.BeforeEffect(err)
	}

	tab, p, err := selectTab(doc, in.Tab)
	if err != nil {
		return nil, core.BeforeEffect(err)
	}

	if tab == nil {
		return nil, core.BeforeEffect(invalid("document tab is missing"))
	}

	body, err := formatBody(tab, in.Segment)
	if err != nil {
		return nil, core.BeforeEffect(err)
	}

	if body == nil {
		return nil, core.BeforeEffect(invalid("document segment has no body"))
	}

	start, end := int64(1), int64(0)
	if in.Segment != "" {
		start = 0
	}

	for _, e := range body.Content {
		if e != nil && e.EndIndex > end {
			end = e.EndIndex
		}
	}

	end--

	ranges := []docsedit.TextRange{{StartIndex: start, EndIndex: end}}
	if in.Match != "" {
		ranges = docsedit.FindTextRanges(&api.Document{Body: body}, in.Match, docsedit.SearchOptions{MatchCase: in.MatchCase, TabID: info(p).ID})
		if len(ranges) == 0 {
			return nil, core.BeforeEffect(core.E("not_found", 404, "format match not found"))
		}

		if !in.MatchAll {
			ranges = ranges[:1]
		}
	}

	options := in.options()
	if options.ResolvedLink == nil && strings.HasPrefix(strings.TrimSpace(options.Link), "#") {
		options.ResolvedLink = formatInternalLink(body, info(p).ID, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(options.Link), "#")))
	}
	var requests []*api.Request
	// Reverse ranges so bullet operations that remove tabs do not shift later matches.
	for i := len(ranges) - 1; i >= 0; i-- {
		span := ranges[i]

		part, err := docsformat.BuildRequests(options, span.StartIndex, span.EndIndex, info(p).ID)
		if err != nil {
			return nil, core.BeforeEffect(err)
		}

		styleSegment(part, in.Segment)
		requests = append(requests, part...)
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}

	return s.finishFormat(ctx, a, in.AccountInput, in.RequestID, in.DocumentID, revision, in.PlanOnly, requests)
}

func (s *Service) PageLayout(ctx context.Context, a core.Access, in LayoutInput) (*PlannedDocBatch, error) {
	if err := in.Validate(); err != nil {
		return nil, core.BeforeEffect(err)
	}

	c, err := s.client(ctx, a.Account, !in.PlanOnly)
	if err != nil {
		return nil, core.BeforeEffect(err)
	}

	doc, err := c.Documents.Get(in.DocumentID).IncludeTabsContent(true).Context(ctx).Do()
	if err != nil {
		return nil, core.BeforeEffect(err)
	}

	_, p, err := selectTab(doc, in.Tab)
	if err != nil {
		return nil, core.BeforeEffect(err)
	}
	mode, _ := in.mode()

	request, err := buildUpdateDocumentStyleRequest(docsDocumentStyleOptions{Mode: mode, TabID: info(p).ID, LayoutOptions: in.LayoutOptions})
	if err != nil {
		return nil, core.BeforeEffect(err)
	}

	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}

	return s.finishFormat(ctx, a, in.AccountInput, in.RequestID, in.DocumentID, revision, in.PlanOnly, []*api.Request{{UpdateDocumentStyle: request}})
}

func (s *Service) finishFormat(ctx context.Context, a core.Access, account registry.AccountInput, requestID, id, revision string, plan bool, requests []*api.Request) (*PlannedDocBatch, error) {
	if revision == "" {
		return nil, core.BeforeEffect(core.E("provider_error", 502, "revision required for safe formatting"))
	}

	return s.finishRequests(ctx, a, id, registry.MutationInput{AccountInput: account, RequestID: requestID}, requests, revision, plan)
}

func (s *Service) formattingDescriptor(id string) registry.Descriptor {
	return s.plannedDescriptor("docs."+id, "", "write", "Apply native text, paragraph, bullet, or page formatting with revision protection.")
}
