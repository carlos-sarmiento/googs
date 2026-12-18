// Package docs implements native Google Docs editing and HTTP file export.
package docs

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"unicode/utf16"

	api "google.golang.org/api/docs/v1"
	"google.golang.org/api/drive/v3"
	"google.golang.org/api/option"

	"github.com/carlos-sarmiento/googs/internal/accounts"
	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsformat"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

type Service struct {
	Accounts                accounts.Provider
	Transfers               *transfers.Store
	Endpoint, DriveEndpoint string
	TabExportBaseURL        string
}

func (s *Service) client(ctx context.Context, a core.Account, write bool) (*api.Service, error) {
	scope := api.DocumentsReadonlyScope
	if write {
		scope = api.DocumentsScope
	}
	h, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, e
	}
	opts := []option.ClientOption{option.WithHTTPClient(h)}
	if s.Endpoint != "" {
		opts = append(opts, option.WithEndpoint(s.Endpoint))
	}
	return api.NewService(ctx, opts...)
}

func (s *Service) drive(ctx context.Context, a core.Account, write bool) (*drive.Service, error) {
	scope := drive.DriveReadonlyScope
	if write {
		scope = drive.DriveScope
	}
	h, e := s.Accounts.Client(a, scope)
	if e != nil {
		return nil, e
	}
	opts := []option.ClientOption{option.WithHTTPClient(h)}
	if s.DriveEndpoint != "" {
		opts = append(opts, option.WithEndpoint(s.DriveEndpoint))
	}
	return drive.NewService(ctx, opts...)
}
func invalid(message string) error { return core.E("invalid_argument", 400, message) }
func required(v ...string) error {
	for _, s := range v {
		if strings.TrimSpace(s) == "" {
			return invalid("required value is empty")
		}
	}
	return nil
}

type GetInput struct {
	registry.AccountInput
	DocumentID string `json:"document_id"`
	Tab        string `json:"tab,omitempty"`
	AllTabs    bool   `json:"all_tabs,omitempty"`
	MaxBytes   int64  `json:"max_bytes,omitempty"`
}

func (in GetInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if in.Tab != "" && in.AllTabs {
		return invalid("tab and all_tabs are mutually exclusive")
	}
	if in.MaxBytes < 0 {
		return invalid("max_bytes must not be negative")
	}
	return nil
}

type TabInfo struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	ParentID string `json:"parent_id,omitempty"`
	Index    int64  `json:"index"`
}
type ReadTab struct {
	TabInfo
	Text string `json:"text,omitempty"`
}
type ReadResult struct {
	DocumentID   string                     `json:"document_id"`
	Title        string                     `json:"title"`
	RevisionID   string                     `json:"revision_id"`
	Tabs         []ReadTab                  `json:"tabs"`
	Complete     bool                       `json:"complete"`
	TextTransfer *transfers.Metadata        `json:"text_transfer,omitempty"`
	Raw          map[string]json.RawMessage `json:"raw,omitempty"`
}
type BatchInput struct {
	registry.MutationInput
	DocumentID         string         `json:"document_id"`
	Requests           []*api.Request `json:"requests"`
	RequiredRevisionID string         `json:"required_revision_id,omitempty"`
}

func (in BatchInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if len(in.Requests) < 1 || len(in.Requests) > 1000 {
		return invalid("requests must contain 1 through 1000 entries")
	}
	for _, r := range in.Requests {
		if r == nil {
			return invalid("null batch request")
		}
		b, e := json.Marshal(r)
		if e != nil {
			return e
		}
		var v map[string]any
		if json.Unmarshal(b, &v) != nil || len(v) != 1 {
			return invalid("each batch request must contain exactly one operation")
		}
	}
	return nil
}

type WriteInput struct {
	FormatOptions
	LayoutOptions
	Pageless       bool `json:"pageless,omitempty"`
	CheckOrphans   bool `json:"check_orphans,omitempty"`
	imageOperation string
	registry.MutationInput
	DocumentID         string `json:"document_id"`
	Text               string `json:"text,omitempty"`
	UploadID           string `json:"upload_id,omitempty"`
	Tab                string `json:"tab,omitempty"`
	Append             *bool  `json:"append,omitempty"`
	Replace            bool   `json:"replace,omitempty"`
	Markdown           bool   `json:"markdown,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in WriteInput) Validate() error {
	if in.Markdown && in.FormatOptions.options().Any() {
		return invalid("Markdown uses its own formatting; apply docs.format after writing")
	}
	if in.CheckOrphans && (!in.Replace || !in.Markdown) {
		return invalid("check_orphans requires replace and markdown")
	}
	if in.FormatOptions.options().Any() {
		if _, err := docsformat.BuildRequests(in.FormatOptions.options(), 1, 2, ""); err != nil {
			return err
		}
	}
	if in.LayoutOptions.any() || in.Pageless {
		mode := ""
		if in.Pageless {
			mode = "PAGELESS"
		}
		if _, err := buildUpdateDocumentStyleRequest(docsDocumentStyleOptions{Mode: mode, LayoutOptions: in.LayoutOptions}); err != nil {
			return err
		}
	}

	if in.UploadID != "" && in.Text != "" {
		return invalid("text and upload_id are mutually exclusive")
	}
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if in.Replace && in.Append != nil && *in.Append {
		return invalid("append and replace are mutually exclusive")
	}
	if !in.Replace && in.Append != nil && !*in.Append {
		return invalid("append=false requires replace=true")
	}
	if in.Markdown {
		_, e := prepareRich(in.Text)
		return e
	}
	return nil
}

func validateSimpleMarkdown(text string, markdown bool) error {
	if markdown {
		if strings.Contains(text, "![") {
			return invalid("Markdown images require docs.write or explicit image insertion")
		}
		for _, el := range docsmarkdown.ParseMarkdown(text) {
			if el.Type == docsmarkdown.MDTable {
				return invalid("Markdown tables require docs.write or explicit table insertion")
			}
		}
	}
	return nil
}

type ClearInput struct {
	registry.MutationInput
	DocumentID         string `json:"document_id"`
	Tab                string `json:"tab,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in ClearInput) Validate() error { return required(in.DocumentID) }

type CreateInput struct {
	registry.MutationInput
	Title    string `json:"title"`
	Parent   string `json:"parent,omitempty"`
	Pageless bool   `json:"pageless,omitempty"`
	UploadID string `json:"upload_id,omitempty"`
}

func (in CreateInput) Validate() error { return required(in.Title) }

type CopyInput struct {
	registry.MutationInput
	DocumentID string `json:"document_id"`
	Title      string `json:"title"`
	Parent     string `json:"parent,omitempty"`
}

func (in CopyInput) Validate() error { return required(in.DocumentID, in.Title) }

type ReplaceInput struct {
	registry.MutationInput
	DocumentID         string `json:"document_id"`
	Find               string `json:"find"`
	Replace            string `json:"replace,omitempty"`
	UploadID           string `json:"upload_id,omitempty"`
	First              bool   `json:"first,omitempty"`
	Format             string `json:"format,omitempty"`
	MatchCase          bool   `json:"match_case,omitempty"`
	Tab                string `json:"tab,omitempty"`
	RequiredRevisionID string `json:"required_revision_id,omitempty"`
}

func (in ReplaceInput) Validate() error {
	if in.UploadID != "" && in.Replace != "" {
		return invalid("replace and upload_id are mutually exclusive")
	}
	if in.Format != "" && in.Format != "plain" && in.Format != "markdown" {
		return invalid("format must be plain or markdown")
	}
	if in.Format == "markdown" {
		if _, err := prepareRich(in.Replace); err != nil {
			return err
		}
	}
	return required(in.DocumentID, in.Find)
}

type FindInput struct {
	GetInput
	Text                string `json:"text"`
	MatchCase           bool   `json:"match_case,omitempty"`
	NormalizeWhitespace bool   `json:"normalize_whitespace,omitempty"`
	Occurrence          int    `json:"occurrence,omitempty"`
	All                 bool   `json:"all,omitempty"`
	FailEmpty           bool   `json:"fail_empty,omitempty"`
	Segment             string `json:"segment,omitempty"`
}

func (in FindInput) Validate() error {
	if e := in.GetInput.Validate(); e != nil {
		return e
	}
	if e := required(in.Text); e != nil {
		return e
	}
	if in.Occurrence < 0 || in.All && in.Occurrence > 0 {
		return invalid("invalid occurrence/all combination")
	}
	return nil
}

type ExportInput struct {
	registry.AccountInput
	DocumentID string `json:"document_id"`
	Format     string `json:"format,omitempty"`
	Tab        string `json:"tab,omitempty"`
}

var exportTypes = map[string]string{"pdf": "application/pdf", "docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "txt": "text/plain", "html": "text/html", "md": "text/markdown", "odt": "application/vnd.oasis.opendocument.text", "epub": "application/epub+zip", "rtf": "application/rtf"}

func (in ExportInput) Validate() error {
	if e := required(in.DocumentID); e != nil {
		return e
	}
	if in.Format != "" && exportTypes[in.Format] == "" {
		return invalid("unsupported document export format")
	}
	return nil
}

func flatten(tabs []*api.Tab) []*api.Tab {
	var result []*api.Tab
	for _, t := range tabs {
		if t != nil {
			result = append(result, t)
			result = append(result, flatten(t.ChildTabs)...)
		}
	}
	return result
}

func selectTab(doc *api.Document, selector string) (*api.DocumentTab, *api.TabProperties, error) {
	tabs := flatten(doc.Tabs)
	if len(tabs) == 0 {
		if selector != "" {
			return nil, nil, invalid("document has no matching tab")
		}
		return &api.DocumentTab{Body: doc.Body, Headers: doc.Headers, Footers: doc.Footers, Footnotes: doc.Footnotes, InlineObjects: doc.InlineObjects, PositionedObjects: doc.PositionedObjects, NamedRanges: doc.NamedRanges}, &api.TabProperties{}, nil
	}
	if selector == "" {
		return tabs[0].DocumentTab, tabs[0].TabProperties, nil
	}
	var matched *api.Tab
	for _, t := range tabs {
		if t.TabProperties != nil && t.TabProperties.TabId == selector {
			return t.DocumentTab, t.TabProperties, nil
		}
	}
	for _, t := range tabs {
		if t.TabProperties != nil && t.TabProperties.Title == selector {
			if matched != nil {
				return nil, nil, invalid("tab title is ambiguous; use its ID")
			}
			matched = t
		}
	}
	if matched == nil {
		return nil, nil, core.E("not_found", 404, "document tab not found")
	}
	return matched.DocumentTab, matched.TabProperties, nil
}

func bodyText(content []*api.StructuralElement) string {
	var b strings.Builder
	for _, el := range content {
		if el == nil {
			continue
		}
		if el.Paragraph != nil {
			for _, run := range el.Paragraph.Elements {
				if run != nil && run.TextRun != nil {
					b.WriteString(run.TextRun.Content)
				}
			}
		}
		if el.Table != nil {
			for _, row := range el.Table.TableRows {
				for i, cell := range row.TableCells {
					if i > 0 {
						b.WriteByte('\t')
					}
					b.WriteString(bodyText(cell.Content))
				}
				b.WriteByte('\n')
			}
		}
		if el.TableOfContents != nil {
			b.WriteString(bodyText(el.TableOfContents.Content))
		}
	}
	return b.String()
}

func info(p *api.TabProperties) TabInfo {
	if p == nil {
		return TabInfo{}
	}
	return TabInfo{ID: p.TabId, Title: p.Title, ParentID: p.ParentTabId, Index: p.Index}
}

func (s *Service) Raw(ctx context.Context, a core.Access, in GetInput) (*api.Document, error) {
	c, e := s.client(ctx, a.Account, false)
	if e != nil {
		return nil, e
	}
	doc, e := c.Documents.Get(in.DocumentID).IncludeTabsContent(true).Context(ctx).Do()
	if e != nil {
		return nil, e
	}
	if in.Tab != "" {
		tab, p, e := selectTab(doc, in.Tab)
		if e != nil {
			return nil, e
		}
		doc.Tabs = []*api.Tab{{DocumentTab: tab, TabProperties: p}}
		doc.Body = nil
	}
	return doc, nil
}

type CatInput struct {
	GetInput
	Raw      bool `json:"raw,omitempty"`
	Numbered bool `json:"numbered,omitempty"`
	Chips    bool `json:"chips,omitempty"`
}

func (s *Service) Get(ctx context.Context, a core.Access, in GetInput) (ReadResult, error) {
	return s.Cat(ctx, a, CatInput{GetInput: in})
}

func (s *Service) Cat(ctx context.Context, a core.Access, in CatInput) (ReadResult, error) {
	out := ReadResult{DocumentID: in.DocumentID, Complete: true, Tabs: []ReadTab{}}
	if in.Raw {
		data, e := s.RawJSON(ctx, a, in.GetInput)
		out.Raw = data
		return out, e
	}
	doc, e := s.Raw(ctx, a, in.GetInput)
	if e != nil {
		return out, e
	}
	out.Title, out.RevisionID = doc.Title, doc.RevisionId
	var tabs []*api.Tab
	if in.AllTabs {
		tabs = flatten(doc.Tabs)
	} else {
		tab, p, e := selectTab(doc, in.Tab)
		if e != nil {
			return out, e
		}
		tabs = []*api.Tab{{DocumentTab: tab, TabProperties: p}}
	}
	if len(tabs) == 0 {
		tabs = []*api.Tab{{DocumentTab: &api.DocumentTab{Body: doc.Body}}}
	}
	var all strings.Builder
	for _, t := range tabs {
		var text string
		if t.DocumentTab != nil && t.DocumentTab.Body != nil {
			text = renderedText(in.DocumentID, t.DocumentTab.Body.Content, in.Chips, in.Numbered)
		}
		out.Tabs = append(out.Tabs, ReadTab{TabInfo: info(t.TabProperties), Text: text})
		if len(tabs) > 1 {
			all.WriteString("# " + info(t.TabProperties).Title + "\n")
		}
		all.WriteString(text)
	}
	if in.MaxBytes > 0 && int64(all.Len()) > in.MaxBytes {
		content := all.String()
		if s.Transfers == nil {
			return out, core.E("transfer_unavailable", 503, "large document text requires the HTTP transfer service")
		}
		m, e := s.Transfers.PrepareDownloadSized(a, "docs.cat", "docs", "document.txt", "text/plain", int64(len(content)), func(context.Context) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil })
		if e != nil {
			return out, e
		}
		out.TextTransfer = &m
		for i := range out.Tabs {
			out.Tabs[i].Text = ""
		}
	}
	return out, nil
}

type TabList struct {
	Tabs []TabInfo `json:"tabs"`
}

func (s *Service) Tabs(ctx context.Context, a core.Access, in GetInput) (TabList, error) {
	doc, e := s.Raw(ctx, a, in)
	if e != nil {
		return TabList{}, e
	}
	out := []TabInfo{}
	for _, t := range flatten(doc.Tabs) {
		out = append(out, info(t.TabProperties))
	}
	return TabList{Tabs: out}, nil
}

func (s *Service) Batch(ctx context.Context, a core.Access, in BatchInput) (*api.BatchUpdateDocumentResponse, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}
	request := &api.BatchUpdateDocumentRequest{Requests: in.Requests}
	if in.RequiredRevisionID != "" {
		request.WriteControl = &api.WriteControl{RequiredRevisionId: in.RequiredRevisionID}
	}
	return c.Documents.BatchUpdate(in.DocumentID, request).Context(ctx).Do()
}

func (s *Service) writeInline(ctx context.Context, a core.Access, in WriteInput) (out *api.BatchUpdateDocumentResponse, err error) {
	attempted := false
	defer func() {
		if err != nil && !attempted {
			err = core.BeforeEffect(err)
		}
	}()
	if e := in.Validate(); e != nil {
		return nil, e
	}
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}
	doc, e := c.Documents.Get(in.DocumentID).IncludeTabsContent(true).Context(ctx).Do()
	if e != nil {
		return nil, e
	}
	tab, props, e := selectTab(doc, in.Tab)
	if e != nil {
		return nil, e
	}
	if tab == nil || tab.Body == nil {
		return nil, invalid("document has no editable body")
	}
	end := int64(2)
	for _, el := range tab.Body.Content {
		if el != nil && el.EndIndex > end {
			end = el.EndIndex
		}
	}
	index := int64(1)
	if !in.Replace {
		index = docsedit.AppendIndex(end)
	}
	var requests []*api.Request
	if in.Replace && end > 2 {
		requests = append(requests, docsedit.BuildDeleteRequest(docsedit.Range{Start: 1, End: end - 1}, info(props).ID))
	}
	text := in.Text
	var format []*api.Request
	var rich richPlan
	if in.Markdown {
		rich, e = prepareRich(in.Text)
		if e != nil {
			return nil, e
		}
		a, e = bindRichEmbedded(a, rich)
		if e != nil {
			return nil, e
		}
		format, text, _ = docsmarkdown.MarkdownToDocsRequests(rich.elements, index, info(props).ID)
	}
	if text != "" {
		requests = append(requests, docsedit.BuildInsertRequest(text, index, info(props).ID))
		requests = append(requests, format...)
	}

	if in.CheckOrphans {
		orphanText := text
		for _, table := range rich.tables {
			for _, row := range table.cells {
				orphanText += "\n" + strings.Join(row, " ")
			}
		}
		if e = s.checkWriteOrphans(ctx, a, in, tab, orphanText); e != nil {
			return nil, e
		}
	}
	if text != "" && in.FormatOptions.options().Any() {
		if !in.Markdown {
			requests, e = docsedit.BuildWriteRequests(docsedit.WriteOptions{EndIndex: end, InsertIndex: index, Text: text, TabID: info(props).ID, Append: !in.Replace, Format: in.FormatOptions.options()})
		} else {
			var styles []*api.Request
			styles, e = docsformat.BuildRequests(in.FormatOptions.options(), index, index+int64(len(utf16.Encode([]rune(text)))), info(props).ID)
			requests = append(requests, styles...)
		}
		if e != nil {
			return nil, e
		}
	}
	if in.LayoutOptions.any() || in.Pageless {
		mode := ""
		if in.Pageless {
			mode = "PAGELESS"
		}
		layout, err := buildUpdateDocumentStyleRequest(docsDocumentStyleOptions{Mode: mode, TabID: info(props).ID, LayoutOptions: in.LayoutOptions})
		if err != nil {
			return nil, err
		}
		requests = append(requests, &api.Request{UpdateDocumentStyle: layout})
	}
	if len(requests) == 0 {
		return &api.BatchUpdateDocumentResponse{DocumentId: in.DocumentID}, nil
	}
	revision := in.RequiredRevisionID
	if revision == "" {
		revision = doc.RevisionId
	}
	if revision == "" {
		return nil, core.E("provider_error", 502, "Google omitted the revision required for safe editing")
	}
	var claimed []string
	var revokes []func()
	defer func() {
		for _, revoke := range revokes {
			revoke()
		}
		for _, id := range claimed {
			if finishErr := s.Transfers.FinishUpload(id, a, err == nil, !attempted); finishErr != nil && err == nil {
				err = finishErr
			}
		}
	}()
	urls := map[string]string{}
	for i := range rich.images {
		id := rich.images[i].uploadID
		if id == "" {
			continue
		}
		if s.Transfers == nil {
			return nil, invalid("image staging unavailable")
		}
		uri, ok := urls[id]
		if !ok {
			var revoke func()
			uri, revoke, e = s.Transfers.ProviderURL(id, a, imageOperation(in))
			if e != nil {
				return nil, e
			}
			urls[id] = uri
			claimed = append(claimed, id)
			revokes = append(revokes, revoke)
		}
		rich.images[i].uri = uri
	}
	attempted = true
	out, err = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: revision})
	if err != nil {
		return out, err
	}
	if len(rich.tables) > 0 || len(rich.images) > 0 {
		return s.finishRich(ctx, a, in, rich, out)
	}
	return out, nil
}

func (s *Service) Clear(ctx context.Context, a core.Access, in ClearInput) (*api.BatchUpdateDocumentResponse, error) {
	return s.Write(ctx, a, WriteInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Tab: in.Tab, Replace: true, RequiredRevisionID: in.RequiredRevisionID})
}

func (s *Service) createEmpty(ctx context.Context, a core.Access, in CreateInput) (*api.Document, error) {
	if e := in.Validate(); e != nil {
		return nil, core.BeforeEffect(e)
	}
	c, e := s.client(ctx, a.Account, true)
	if e != nil {
		return nil, core.BeforeEffect(e)
	}
	var doc *api.Document
	if in.Parent != "" {
		d, e := s.drive(ctx, a.Account, true)
		if e != nil {
			return nil, core.BeforeEffect(e)
		}
		f, e := d.Files.Create(&drive.File{Name: in.Title, MimeType: "application/vnd.google-apps.document", Parents: []string{in.Parent}}).SupportsAllDrives(true).Fields("id,name").Context(ctx).Do()
		if e != nil {
			return nil, e
		}
		doc = &api.Document{DocumentId: f.Id, Title: f.Name}
	} else {
		doc, e = c.Documents.Create(&api.Document{Title: in.Title}).Context(ctx).Do()
		if e != nil {
			return nil, e
		}
	}
	if in.Pageless {
		_, e = c.Documents.BatchUpdate(doc.DocumentId, &api.BatchUpdateDocumentRequest{Requests: []*api.Request{{UpdateDocumentStyle: &api.UpdateDocumentStyleRequest{DocumentStyle: &api.DocumentStyle{DocumentFormat: &api.DocumentFormat{DocumentMode: "PAGELESS"}}, Fields: "documentFormat"}}}}).Context(ctx).Do()
		if e != nil {
			return doc, core.E("provider_error", 502, "document "+doc.DocumentId+" was created but setting pageless mode failed; do not repeat creation")
		}
	}
	return doc, nil
}

func (s *Service) Copy(ctx context.Context, a core.Access, in CopyInput) (*drive.File, error) {
	c, e := s.drive(ctx, a.Account, true)
	if e != nil {
		return nil, e
	}
	f := &drive.File{Name: in.Title}
	if in.Parent != "" {
		f.Parents = []string{in.Parent}
	}
	return c.Files.Copy(in.DocumentID, f).SupportsAllDrives(true).Fields("id,name,mimeType,webViewLink").Context(ctx).Do()
}

func (s *Service) replaceAll(ctx context.Context, a core.Access, in ReplaceInput) (*api.BatchUpdateDocumentResponse, error) {
	request := &api.ReplaceAllTextRequest{ContainsText: &api.SubstringMatchCriteria{Text: in.Find, MatchCase: in.MatchCase}, ReplaceText: in.Replace}
	if in.Tab != "" {
		c, e := s.client(ctx, a.Account, true)
		if e != nil {
			return nil, e
		}
		doc, e := c.Documents.Get(in.DocumentID).IncludeTabsContent(true).Context(ctx).Do()
		if e != nil {
			return nil, e
		}
		_, props, e := selectTab(doc, in.Tab)
		if e != nil {
			return nil, e
		}
		request.TabsCriteria = &api.TabsCriteria{TabIds: []string{info(props).ID}}
	}
	return s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: in.RequiredRevisionID, Requests: []*api.Request{{ReplaceAllText: request}}})
}

type FindResult struct {
	RevisionID string               `json:"revision_id,omitempty"`
	Segment    string               `json:"segment,omitempty"`
	Matches    []docsedit.TextRange `json:"matches"`
}

func (s *Service) Find(ctx context.Context, a core.Access, in FindInput) (FindResult, error) {
	doc, e := s.Raw(ctx, a, in.GetInput)
	if e != nil {
		return FindResult{}, e
	}
	var result []docsedit.TextRange
	tabs := flatten(doc.Tabs)
	if len(tabs) == 0 {
		tabs = []*api.Tab{{DocumentTab: &api.DocumentTab{Body: doc.Body, Headers: doc.Headers, Footers: doc.Footers, Footnotes: doc.Footnotes}, TabProperties: &api.TabProperties{}}}
	}
	if !in.AllTabs {
		tab, p, e := selectTab(doc, in.Tab)
		if e != nil {
			return FindResult{}, e
		}
		tabs = []*api.Tab{{DocumentTab: tab, TabProperties: p}}
	}
	for _, t := range tabs {
		if t.DocumentTab == nil {
			continue
		}
		body := t.DocumentTab.Body
		if in.Segment != "" {
			var content []*api.StructuralElement
			if v, ok := t.DocumentTab.Headers[in.Segment]; ok {
				content = v.Content
			}
			if v, ok := t.DocumentTab.Footers[in.Segment]; ok {
				content = v.Content
			}
			if v, ok := t.DocumentTab.Footnotes[in.Segment]; ok {
				content = v.Content
			}
			if content == nil {
				continue
			}
			body = &api.Body{Content: content}
		}
		result = append(result, docsedit.FindTextRanges(&api.Document{Body: body}, in.Text, docsedit.SearchOptions{MatchCase: in.MatchCase, NormalizeWhitespace: in.NormalizeWhitespace, TabID: info(t.TabProperties).ID})...)
	}
	if !in.All && len(result) > 0 {
		n := in.Occurrence
		if n == 0 {
			n = 1
		}
		if n > len(result) {
			if in.FailEmpty {
				return FindResult{}, core.E("not_found", 404, "requested text occurrence was not found")
			}
			return FindResult{Matches: []docsedit.TextRange{}, Segment: in.Segment, RevisionID: doc.RevisionId}, nil
		}
		return FindResult{Matches: result[n-1 : n], Segment: in.Segment, RevisionID: doc.RevisionId}, nil
	}
	if in.FailEmpty && len(result) == 0 {
		return FindResult{}, core.E("not_found", 404, "text was not found")
	}
	return FindResult{Matches: result, Segment: in.Segment, RevisionID: doc.RevisionId}, nil
}

func (s *Service) Export(ctx context.Context, a core.Access, in ExportInput) (transfers.Metadata, error) {
	if e := in.Validate(); e != nil {
		return transfers.Metadata{}, e
	}
	if s.Transfers == nil {
		return transfers.Metadata{}, invalid("file transfers unavailable")
	}
	if in.Tab != "" {
		return s.exportTab(ctx, a, in)
	}
	format := in.Format
	if format == "" {
		format = "pdf"
	}
	c, e := s.drive(ctx, a.Account, false)
	if e != nil {
		return transfers.Metadata{}, e
	}
	return s.Transfers.PrepareDownloadBounded(a, "docs.export", "docs", "document."+format, exportTypes[format], transfers.ExportMaxBytes, func(job context.Context) (io.ReadCloser, error) {
		resp, e := c.Files.Export(in.DocumentID, exportTypes[format]).Context(job).Download()
		if e != nil {
			return nil, e
		}
		return resp.Body, nil
	})
}

func (s *Service) descriptor(id, name, effect, description string) registry.Descriptor {
	if name == "" {
		name = strings.NewReplacer(".", "_", "-", "_").Replace(id)
	}
	scope := api.DocumentsReadonlyScope
	if effect != "read" {
		scope = api.DocumentsScope
	}
	if id == "docs.export" {
		scope = drive.DriveReadonlyScope
	}
	if id == "docs.copy" {
		scope = drive.DriveScope
	}
	sources := []string{id}
	if id == "docs.batch-update" {
		sources = nil
	}
	return embeddedDescriptor(registry.Descriptor{ID: id, Name: name, Product: "docs", Effect: effect, Description: description, Sources: sources, MutatesProvider: effect != "read", Preflight: func(ctx context.Context, a core.Access) error { _, e := s.Accounts.Client(a.Account, scope); return e }})
}

func (s *Service) Register(r *registry.Registry) error {
	adds := []func() error{
		func() error {
			return registry.Add(r, s.descriptor("docs.cat", "docs_get", "read", "Read one or all document tabs with optional numbered paragraphs, smart chips, or raw JSON. Large text uses an owned HTTP transfer."), s.Cat)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.raw", "", "read", "Read lossless raw document JSON, with exact tab projection or all-tab content."), s.RawJSON)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.info", "", "read", "Read document metadata and structure."), s.Raw)
		},
		func() error {
			d := s.descriptor("docs.tabs.list", "docs_list_tabs", "read", "List document tabs including nested tab IDs, titles and parent relationships.")
			d.Sources = append(d.Sources, "docs.list-tabs")
			return registry.Add(r, d, s.Tabs)
		},
		func() error {
			d := s.plannedDescriptor("docs.write", "docs_write", "write", "Append or replace inline or owned staged UTF-8 text with a revision guard. Supports Markdown tables and HTTPS images; upload:ID image references use owned staging with HTTP provider delivery.")
			d.AcceptsUpload = true
			return registry.Add(r, d, s.WriteTool)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.clear", "", "destructive", "Clear a document tab body with a revision guard."), s.Clear)
		},
		func() error {
			d := s.descriptor("docs.create", "", "write", "Create a document in an optional parent folder, optionally importing owned staged Markdown and setting pageless layout.")
			d.AcceptsUpload = true
			return registry.Add(r, d, s.Create)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.copy", "", "write", "Copy a document to an optional Drive folder."), s.Copy)
		},
		func() error {
			d := s.descriptor("docs.find-replace", "", "write", "Replace matching text with optional tab and case controls.")
			d.Sources = append(d.Sources, "docs.edit")
			d.AcceptsUpload = true
			return registry.Add(r, d, s.Replace)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.find-range", "", "read", "Find UTF-16 text ranges, including table content, in selected document tabs."), s.Find)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.export", "", "read", "Export document bytes through an owned HTTP transfer."), s.Export)
		},
		func() error {
			return registry.Add(r, s.descriptor("docs.batch-update", "", "destructive", "Apply typed native Docs requests with an optional revision guard. Destructive grant is required for arbitrary batch requests."), s.Batch)
		},
	}
	for _, add := range adds {
		if e := add(); e != nil {
			return e
		}
	}
	return s.registerOperations(r)
}

func imageOperation(in WriteInput) string {
	if in.imageOperation != "" {
		return in.imageOperation
	}
	return "docs.write"
}
