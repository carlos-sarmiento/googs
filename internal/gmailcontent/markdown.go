package gmailcontent

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/base"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/commonmark"
	"github.com/JohannesKaufmann/html-to-markdown/v2/plugin/table"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	// maxMarkdownHTMLBytes bounds the HTML converted to Markdown. Gmail clips
	// message display at about 102 KB, so real bodies sit far below this.
	maxMarkdownHTMLBytes = 4 << 20
	// maxMarkdownDepth bounds element nesting. Email layouts nest tables a few
	// dozen levels deep; anything near this limit is not a real message.
	maxMarkdownDepth = 512
	// maxDataCellRunes is the longest cell text an unmarked table may hold and
	// still count as a data table rather than layout.
	maxDataCellRunes = 80
)

// invisibleChars are zero-width and filler characters that email templates
// repeat to pad the inbox preview. They carry no content.
var invisibleChars = strings.NewReplacer(
	"\u200b", "", "\u200c", "", "\u200d", "", "\u2060", "", "\ufeff", "",
	"\u00ad", "", "\u034f", "", "\u00a0", " ",
)

// HTMLToMarkdown converts an HTML email body to compact Markdown for an agent
// to read. Before conversion it removes what an email client never shows
// (scripts, styles, comments, inline-hidden preheaders, tracking pixels and
// zero-width padding), replaces images with their alt text, and flattens
// layout tables, which HTML email uses for positioning, into plain blocks.
// Tables that hold data, such as a receipt's line items, stay Markdown
// tables. With keepLinks false, link targets are dropped and only link text
// remains. ok is false when the HTML is too large or too deeply nested, or
// conversion fails; the caller then falls back to another body.
func HTMLToMarkdown(src string, keepLinks bool) (md string, ok bool) {
	if len(src) > maxMarkdownHTMLBytes {
		return "", false
	}

	defer func() {
		if recover() != nil {
			md, ok = "", false
		}
	}()

	doc, err := html.Parse(strings.NewReader(src))
	if err != nil || tooDeep(doc, 0) {
		return "", false
	}

	cleanEmailTree(doc, keepLinks, false)
	classifyTables(doc)
	conv := converter.NewConverter(
		converter.WithEscapeMode(converter.EscapeModeDisabled),
		converter.WithPlugins(
			base.NewBasePlugin(),
			commonmark.NewCommonmarkPlugin(
				commonmark.WithLinkEmptyHrefBehavior(commonmark.LinkBehaviorSkip),
				commonmark.WithLinkEmptyContentBehavior(commonmark.LinkBehaviorSkip),
			),
			table.NewTablePlugin(table.WithSkipEmptyRows(true)),
		),
	)

	out, err := conv.ConvertNode(doc)
	if err != nil {
		return "", false
	}

	return tidyMarkdown(string(out)), true
}

func tooDeep(n *html.Node, depth int) bool {
	if depth > maxMarkdownDepth {
		return true
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if tooDeep(c, depth+1) {
			return true
		}
	}

	return false
}

// cleanEmailTree removes non-content nodes and rewrites images and links in
// place. It walks children before deciding on siblings so removal is safe.
// zeroFont is true inside an element whose inline font size is zero, a common
// way to hide preheader text. Templates also set font-size:0 on wrappers to
// close gaps between inline-block columns and restore the size on the content,
// so text is dropped only while no descendant sets a non-zero size inline or
// carries a class a stylesheet could size.
func cleanEmailTree(n *html.Node, keepLinks, zeroFont bool) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch {
		case c.Type == html.CommentNode, c.Type == html.DoctypeNode:
			n.RemoveChild(c)
		case c.Type == html.TextNode && zeroFont:
			n.RemoveChild(c)
		case c.Type == html.TextNode:
			c.Data = invisibleChars.Replace(c.Data)
		case c.Type == html.ElementNode && dropElement(c):
			n.RemoveChild(c)
		case c.Type == html.ElementNode && c.DataAtom == atom.Img:
			if alt := strings.TrimSpace(invisibleChars.Replace(attr(c, "alt"))); alt != "" && !isPixel(c) {
				n.InsertBefore(&html.Node{Type: html.TextNode, Data: alt}, c)
			}

			n.RemoveChild(c)
		default:
			if c.Type == html.ElementNode && c.DataAtom == atom.A {
				href := strings.ToLower(strings.TrimSpace(attr(c, "href")))
				if !keepLinks || strings.HasPrefix(href, "javascript:") || strings.HasPrefix(href, "data:") {
					removeAttr(c, "href")
				}
			}

			cleanEmailTree(c, keepLinks, childZeroFont(c, zeroFont))
		}
		c = next
	}
}

func childZeroFont(n *html.Node, inherited bool) bool {
	if n.Type != html.ElementNode {
		return inherited
	}
	zero := inherited && strings.TrimSpace(attr(n, "class")) == ""

	s := parseStyle(attr(n, "style"))
	if size := s["font-size"]; size != "" {
		zero = isZeroLength(size)
	} else if font := strings.Fields(strings.ReplaceAll(s["font"], "/", " ")); len(font) > 0 && !strings.Contains(s["font"], ",") || len(font) > 1 {
		// The font shorthand puts the size before an optional /line-height
		// and the family, after optional style, variant and weight keywords.
		for _, part := range font {
			if part[0] >= '0' && part[0] <= '9' || part[0] == '.' {
				zero = isZeroLength(part)
				break
			}
		}
	}

	return zero
}

func dropElement(n *html.Node) bool {
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Head, atom.Title, atom.Meta, atom.Link,
		atom.Noscript, atom.Template, atom.Svg, atom.Math, atom.Iframe,
		atom.Object, atom.Embed, atom.Audio, atom.Video, atom.Canvas, atom.Map:
		return true
	}

	if hasAttr(n, "hidden") {
		return true
	}

	return hiddenByStyle(parseStyle(attr(n, "style")))
}

// hiddenByStyle reports inline styles that hide an element in Gmail. Gmail
// ignores mso-hide, which only hides content from Outlook, so it is not
// treated as hidden here.
func hiddenByStyle(s map[string]string) bool {
	if s["display"] == "none" || s["visibility"] == "hidden" {
		return true
	}

	if s["overflow"] == "hidden" && (isZeroLength(s["max-height"]) || isZeroLength(s["height"])) {
		return true
	}

	return false
}

// isPixel reports a tracking pixel or spacer image: at most 1px wide or high,
// by attribute or inline style.
func isPixel(n *html.Node) bool {
	s := parseStyle(attr(n, "style"))
	for _, v := range []string{attr(n, "width"), attr(n, "height"), s["width"], s["height"]} {
		if isAtMostOnePixel(v) {
			return true
		}
	}

	return false
}

// classifyTables flattens layout tables into plain blocks and keeps data
// tables for the table plugin. Inner tables are classified first, so a data
// table nested in a layout table survives the outer table's flattening.
func classifyTables(n *html.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		classifyTables(c)
	}

	if n.Type != html.ElementNode || n.DataAtom != atom.Table {
		return
	}

	if isDataTable(n) {
		removeAttr(n, "role")
		return
	}

	flattenTable(n, n)
}

func isDataTable(t *html.Node) bool {
	if strings.EqualFold(attr(t, "role"), "presentation") || strings.EqualFold(attr(t, "role"), "none") {
		return false
	}

	if findElement(t, func(n *html.Node) bool { return n.DataAtom == atom.Table }) {
		return false
	}

	if findElement(t, func(n *html.Node) bool {
		return n.DataAtom == atom.Th || n.DataAtom == atom.Thead || n.DataAtom == atom.Caption
	}) {
		return true
	}
	// An unmarked table counts as data when it is a grid of short text: at
	// least two rows with the same column count of two or more.
	columns, rows := -1, 0
	short := true

	walkRows(t, func(tr *html.Node) {
		count := 0

		for td := tr.FirstChild; td != nil; td = td.NextSibling {
			if td.Type != html.ElementNode || td.DataAtom != atom.Td {
				continue
			}

			span, err := strconv.Atoi(attr(td, "colspan"))
			if err != nil || span < 1 {
				span = 1
			}
			count += span

			if utf8.RuneCountInString(strings.TrimSpace(textContent(td))) > maxDataCellRunes || hasBlockChild(td) {
				short = false
			}
		}

		if columns == -1 {
			columns = count
		} else if columns != count {
			columns = 0
		}

		rows++
	})

	return short && rows >= 2 && columns >= 2
}

func walkRows(t *html.Node, fn func(*html.Node)) {
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}

			if c.DataAtom == atom.Tr {
				fn(c)
				continue
			}

			walk(c)
		}
	}
	walk(t)
}

func hasBlockChild(n *html.Node) bool {
	return findElement(n, func(c *html.Node) bool {
		switch c.DataAtom {
		case atom.P, atom.Div, atom.Ul, atom.Ol, atom.Blockquote, atom.Hr, atom.Br,
			atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
			return true
		}

		return false
	})
}

// flattenTable turns a layout table's structure into divs so each cell
// becomes its own block. Nested tables were already classified and keep
// their own element names.
func flattenTable(n, root *html.Node) {
	if n != root && n.DataAtom == atom.Table {
		return
	}

	switch n.DataAtom {
	case atom.Table, atom.Thead, atom.Tbody, atom.Tfoot, atom.Tr, atom.Td, atom.Th, atom.Caption:
		n.Data, n.DataAtom, n.Attr = "div", atom.Div, nil
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			flattenTable(c, root)
		}
	}
}

// tidyMarkdown trims trailing space, drops blank padding lines and keeps at
// most one empty line between blocks.
func tidyMarkdown(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	blank := false

	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		if strings.TrimSpace(line) == "" {
			if len(out) > 0 && !blank {
				out = append(out, "")
			}
			blank = true

			continue
		}
		blank = false

		out = append(out, line)
	}

	return strings.TrimSpace(strings.Join(out, "\n"))
}

// TidyPlainText normalizes a plain-text body without joining its lines, for
// Markdown output when a message has no HTML alternative.
func TidyPlainText(s string) string {
	return tidyMarkdown(invisibleChars.Replace(s))
}

func parseStyle(style string) map[string]string {
	out := map[string]string{}

	for _, decl := range strings.Split(style, ";") {
		name, value, found := strings.Cut(decl, ":")
		if !found {
			continue
		}
		value = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.ToLower(value)), "!important"))
		out[strings.TrimSpace(strings.ToLower(name))] = strings.TrimSpace(value)
	}

	return out
}

func isZeroLength(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}

	end := strings.IndexFunc(v, func(r rune) bool { return (r < '0' || r > '9') && r != '.' && r != '-' && r != '+' })
	if end == -1 {
		end = len(v)
	}
	n, err := strconv.ParseFloat(v[:end], 64)

	return err == nil && n == 0
}

func isAtMostOnePixel(v string) bool {
	v = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(v)), "px")
	if v == "" {
		return false
	}
	n, err := strconv.ParseFloat(v, 64)

	return err == nil && n <= 1
}

func findElement(n *html.Node, match func(*html.Node) bool) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && (match(c) || findElement(c, match)) {
			return true
		}
	}

	return false
}

func textContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}

		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)

	return b.String()
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Namespace == "" && strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}

	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Namespace == "" && strings.EqualFold(a.Key, key) {
			return true
		}
	}

	return false
}

func removeAttr(n *html.Node, key string) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		if !strings.EqualFold(a.Key, key) {
			kept = append(kept, a)
		}
	}
	n.Attr = kept
}
