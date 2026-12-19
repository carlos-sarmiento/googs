package docs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"

	api "google.golang.org/api/docs/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/docsedit"
	"github.com/carlos-sarmiento/googs/internal/docsmarkdown"
)

type richTable struct {
	token string
	cells [][]string
}
type richImage struct {
	token, uri, uploadID string
	width, height        float64
}
type richPlan struct {
	normalizedSource string
	uploadIDs        []string
	elements         []docsmarkdown.MarkdownElement
	tables           []richTable
	images           []richImage
}

var imagePattern = regexp.MustCompile(`!\[([^\]]*)\]\((?:<([^>]+)>|([^)\s]+))(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?\)(?:\{([^}]*)\})?`)

func prepareRich(text string) (richPlan, error) {
	var p richPlan

	nonce := make([]byte, 16)
	if _, e := rand.Read(nonce); e != nil {
		return p, wrapErr(e)
	}
	prefix := "GOOGS" + hex.EncodeToString(nonce)
	var parseErr error
	normalizedMatches := []string{}
	ordinals := map[string]int{}
	cleaned := imagePattern.ReplaceAllStringFunc(text, func(match string) string {
		normalizedMatch := match
		defer func() { normalizedMatches = append(normalizedMatches, normalizedMatch) }()
		parts := imagePattern.FindStringSubmatch(match)

		uri := parts[2]
		if uri == "" {
			uri = parts[3]
		}

		u, e := url.Parse(uri)
		if !strings.HasPrefix(uri, "upload:") && (e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "") {
			parseErr = invalid("Markdown images require HTTPS URLs without credentials or fragments")
			return match
		}

		img := richImage{token: fmt.Sprintf("%sIMAGE%d", prefix, len(p.images)), uri: uri}
		if strings.HasPrefix(uri, "upload:") {
			img.uploadID = strings.TrimPrefix(uri, "upload:")

			ordinal, exists := ordinals[img.uploadID]
			if !exists {
				ordinal = len(p.uploadIDs)
				ordinals[img.uploadID] = ordinal
				p.uploadIDs = append(p.uploadIDs, img.uploadID)
			}
			indices := imagePattern.FindStringSubmatchIndex(match)

			start, end := indices[4], indices[5]
			if start < 0 {
				start, end = indices[6], indices[7]
			}
			normalizedMatch = match[:start] + fmt.Sprintf("upload:slot:%d", ordinal) + match[end:]

			if img.uploadID == "" {
				parseErr = invalid("upload image ID is empty")
			}
		}

		for _, attr := range strings.Fields(parts[4]) {
			pair := strings.SplitN(attr, "=", 2)
			if len(pair) != 2 {
				parseErr = invalid("image dimensions must use width=N height=N")
				continue
			}

			n, e := strconv.ParseFloat(pair[1], 64)
			if e != nil || math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || n > 10000 {
				parseErr = invalid("image dimensions must be positive points at most 10000")
				continue
			}

			switch pair[0] {
			case "width", "w":
				img.width = n
			case "height", "h":
				img.height = n
			default:
				parseErr = invalid("unsupported image dimension attribute")
			}
		}

		p.images = append(p.images, img)

		return img.token
	})

	if parseErr != nil {
		return p, parseErr
	}
	normalizedIndex := 0
	p.normalizedSource = imagePattern.ReplaceAllStringFunc(text, func(string) string { value := normalizedMatches[normalizedIndex]; normalizedIndex++; return value })

	p.elements = docsmarkdown.ParseMarkdown(cleaned)
	for i, el := range p.elements {
		if el.Type != docsmarkdown.MDTable {
			continue
		}

		if len(el.TableCells) == 0 || len(el.TableCells[0]) == 0 {
			return p, invalid("empty Markdown table")
		}
		count := 0

		for row, cells := range el.TableCells {
			if len(cells) != len(el.TableCells[0]) {
				return p, invalid("Markdown table rows must have equal column counts")
			}

			for _, cell := range cells {
				requests, e := richCellRequests(cell, 1, "", row == 0)
				if e != nil {
					return p, e
				}
				count += len(requests)
			}
		}

		if count > 1000 {
			return p, invalid("Markdown table requires more than 1000 cell requests; split the table")
		}
		token := fmt.Sprintf("%sTABLE%d", prefix, len(p.tables))
		p.tables = append(p.tables, richTable{token, el.TableCells})
		p.elements[i] = docsmarkdown.MarkdownElement{Type: docsmarkdown.MDParagraph, Content: token}
	}

	return p, nil
}

func richCellRequests(content string, index int64, tab string, header bool) ([]*api.Request, error) {
	elements := docsmarkdown.ParseMarkdown(content)

	styles, text, tables := docsmarkdown.MarkdownToDocsRequests(elements, index, tab)
	if docsmarkdown.IsTableSeparator("|" + strings.TrimSpace(content) + "|") {
		text = strings.TrimSpace(content)
		styles = nil
		tables = nil
	}

	if len(tables) > 0 {
		return nil, invalid("nested Markdown tables in cells are unsupported")
	}

	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil, nil
	}
	end := index + int64(len(utf16.Encode([]rune(text))))
	requests := []*api.Request{docsedit.BuildInsertRequest(text, index, tab)}
	requests = append(requests, clampCellStyles(styles, end)...)
	growth := end - index

	for _, el := range elements {
		if (el.Type == docsmarkdown.MDListItem || el.Type == docsmarkdown.MDNumberedList) && el.Level > 0 {
			growth -= int64(el.Level)
		}
	}

	if header && growth > 0 {
		requests = append(requests, &api.Request{UpdateTextStyle: &api.UpdateTextStyleRequest{Range: &api.Range{StartIndex: index, EndIndex: index + growth, TabId: tab}, TextStyle: &api.TextStyle{Bold: true}, Fields: "bold"}})
	}

	return requests, nil
}

func richRevision(out *api.BatchUpdateDocumentResponse) string {
	if out != nil && out.WriteControl != nil {
		return out.WriteControl.RequiredRevisionId
	}

	return ""
}

func richFailure(stage string) error {
	return core.E("partial_effect", 502, "document text was written; "+stage+" failed or is uncertain; do not repeat the whole write")
}

func (s *Service) richLoad(ctx context.Context, a core.Access, in WriteInput, revision string) (loaded, error) {
	if revision == "" {
		return loaded{}, richFailure("provider revision acknowledgement")
	}

	l, e := s.loadEdit(ctx, a, in.DocumentID, in.Tab)
	if e != nil {
		return loaded{}, richFailure("document refresh")
	}

	if l.document.RevisionId != revision {
		return loaded{}, richFailure("concurrent revision check")
	}

	return l, nil
}

func richToken(l loaded, token string) (docsedit.TextRange, error) {
	matches := docsedit.FindTextRanges(&api.Document{Body: l.tab.Body}, token, docsedit.SearchOptions{MatchCase: true, TabID: l.id})
	if len(matches) != 1 {
		return docsedit.TextRange{}, richFailure("unique placeholder resolution")
	}

	return matches[0], nil
}

func (s *Service) finishRich(ctx context.Context, a core.Access, in WriteInput, p richPlan, out *api.BatchUpdateDocumentResponse) (*api.BatchUpdateDocumentResponse, error) {
	revision := richRevision(out)

	for i := len(p.tables) - 1; i >= 0; i-- {
		table := p.tables[i]

		l, e := s.richLoad(ctx, a, in, revision)
		if e != nil {
			return out, e
		}

		r, e := richToken(l, table.token)
		if e != nil {
			return out, e
		}
		requests := []*api.Request{docsedit.BuildDeleteRequest(docsedit.Range{Start: r.StartIndex, End: r.EndIndex}, l.id), {InsertTable: &api.InsertTableRequest{Rows: int64(len(table.cells)), Columns: int64(len(table.cells[0])), Location: &api.Location{Index: r.StartIndex, TabId: l.id}}}}

		out, e = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: revision})
		if e != nil {
			return out, richFailure("table insertion")
		}
		revision = richRevision(out)

		l, e = s.richLoad(ctx, a, in, revision)
		if e != nil {
			return out, e
		}
		// InsertTable inserts a newline before the table; exact location avoids
		// accidentally filling an existing adjacent table of identical dimensions.
		var found *api.Table

		for _, el := range l.tab.Body.Content {
			if el != nil && el.Table != nil && el.StartIndex == r.StartIndex+1 {
				found = el.Table
				break
			}
		}

		if found == nil || len(found.TableRows) != len(table.cells) {
			return out, richFailure("inserted table identification")
		}
		requests = nil

		for row := len(table.cells) - 1; row >= 0; row-- {
			if len(found.TableRows[row].TableCells) != len(table.cells[row]) {
				return out, richFailure("table dimensions")
			}

			for col := len(table.cells[row]) - 1; col >= 0; col-- {
				cell := found.TableRows[row].TableCells[col]
				if cell == nil || len(cell.Content) == 0 || cell.Content[0] == nil {
					return out, richFailure("cell indices")
				}

				group, cellErr := richCellRequests(table.cells[row][col], cell.Content[0].StartIndex, l.id, row == 0)
				if cellErr != nil {
					return out, richFailure("cell formatting")
				}

				requests = append(requests, group...)
			}
		}

		if len(requests) > 0 {
			out, e = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, Requests: requests, RequiredRevisionID: revision})
			if e != nil {
				return out, richFailure("table population")
			}
			revision = richRevision(out)
		}
	}

	for _, img := range p.images {
		l, e := s.richLoad(ctx, a, in, revision)
		if e != nil {
			return out, e
		}

		r, e := richToken(l, img.token)
		if e != nil {
			return out, e
		}

		insert := &api.InsertInlineImageRequest{Uri: img.uri, Location: &api.Location{Index: r.StartIndex, TabId: l.id}}
		if img.width > 0 || img.height > 0 {
			insert.ObjectSize = &api.Size{}
			if img.width > 0 {
				insert.ObjectSize.Width = &api.Dimension{Magnitude: img.width, Unit: "PT"}
			}

			if img.height > 0 {
				insert.ObjectSize.Height = &api.Dimension{Magnitude: img.height, Unit: "PT"}
			}
		}

		out, e = s.Batch(ctx, a, BatchInput{MutationInput: in.MutationInput, DocumentID: in.DocumentID, RequiredRevisionID: revision, Requests: []*api.Request{docsedit.BuildDeleteRequest(docsedit.Range{Start: r.StartIndex, End: r.EndIndex}, l.id), {InsertInlineImage: insert}}})
		if e != nil {
			return out, richFailure("image insertion")
		}
		revision = richRevision(out)
	}

	return out, nil
}
