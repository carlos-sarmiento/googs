package gmailcontent

import (
	"strings"
	"testing"
)

// storeShipping is shaped like a real store notification: nested layout
// tables, a hidden preheader padded with zero-width characters, a logo, a
// tracking pixel, a line-item table without header cells and a tracking link.
const storeShipping = `<!DOCTYPE html><html><head><title>Shipped</title>
<style>.x{color:red}</style><!--[if mso]><xml>o</xml><![endif]--></head>
<body>
<div style="display:none;font-size:1px;max-height:0;overflow:hidden;mso-hide:all">Your order is on the way &zwnj;&nbsp;&zwnj;&nbsp;&#847;&zwnj;</div>
<table role="presentation" width="100%"><tr><td align="center">
 <table width="600" cellpadding="0" cellspacing="0" border="0"><tr>
  <td width="200"><a href="https://shop.example/?utm=logo"><img src="https://cdn.example/logo.png" alt="AthomTech" width="180"></a></td>
  <td width="400" align="right"><a href="https://shop.example/view">View in browser</a></td>
 </tr><tr><td colspan="2">
  <h1>Your order has shipped</h1>
  <p>Hi Alex, order <b>#10456</b> is on its way.</p>
  <table width="100%">
   <tr><td>Smart Plug x2</td><td align="right">$24.00</td></tr>
   <tr><td>Shipping</td><td align="right">$0.00</td></tr>
   <tr><td><strong>Total</strong></td><td align="right"><strong>$24.00</strong></td></tr>
  </table>
  <p>Tracking #: <a href="https://t.4px.com/track?id=4PX0000000000CN">4PX0000000000CN</a></p>
  <table role="presentation"><tr><td style="border-radius:4px" bgcolor="#000"><a href="https://shop.example/orders/10456" style="color:#fff">View your order</a></td></tr></table>
 </td></tr></table>
</td></tr></table>
<img src="https://open.example/pixel.gif" width="1" height="1" alt="">
<img src="https://open.example/p2.gif" style="width:1px;height:1px" alt="o">
<script>alert(1)</script>
<p style="font-size:11px">You received this because you ordered. <a href="https://shop.example/unsub?u=1">Unsubscribe</a></p>
</body></html>`

func TestHTMLToMarkdownCleansEmailLayout(t *testing.T) {
	md, ok := HTMLToMarkdown(storeShipping, true)
	if !ok {
		t.Fatal("conversion failed")
	}

	for _, want := range []string{
		"# Your order has shipped",
		"order **#10456** is on its way",
		"| Smart Plug x2 | $24.00     |",
		"| **Total**     | **$24.00** |",
		"[4PX0000000000CN](https://t.4px.com/track?id=4PX0000000000CN)",
		"[View your order](https://shop.example/orders/10456)",
		"[AthomTech](https://shop.example/?utm=logo)",
		"[Unsubscribe](https://shop.example/unsub?u=1)",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}

	for _, bad := range []string{
		"Your order is on the way", "\u200c", "\u034f", "pixel.gif", "p2.gif", "logo.png",
		"alert(1)", "color:red", "Shipped\n", "<", "&#124;", "mso",
	} {
		if strings.Contains(md, bad) {
			t.Errorf("unexpected %q in:\n%s", bad, md)
		}
	}
	// Layout tables are flattened: the only Markdown table is the line items.
	if n := countTableSeparators(md); n != 1 {
		t.Errorf("want exactly one Markdown table, got %d:\n%s", n, md)
	}

	if strings.Contains(md, "\n\n\n") {
		t.Errorf("blank-line runs not collapsed:\n%s", md)
	}
}

func countTableSeparators(md string) int {
	n := 0

	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "|") && strings.Trim(line, "|-: ") == "" && strings.Contains(line, "-") {
			n++
		}
	}

	return n
}

func TestHTMLToMarkdownWithoutLinksKeepsText(t *testing.T) {
	md, ok := HTMLToMarkdown(storeShipping, false)
	if !ok {
		t.Fatal("conversion failed")
	}

	if strings.Contains(md, "http") || strings.Contains(md, "](") {
		t.Fatalf("link targets must be dropped:\n%s", md)
	}

	if !strings.Contains(md, "4PX0000000000CN") || !strings.Contains(md, "View your order") {
		t.Fatalf("link text must remain:\n%s", md)
	}
}

func TestHTMLToMarkdownKeepsHeaderedDataTableAndDropsUnsafeLinks(t *testing.T) {
	md, ok := HTMLToMarkdown(`<table role="presentation"><tr><td>
<table><thead><tr><th>Item</th><th>Qty</th></tr></thead><tbody><tr><td>A_1</td><td>3</td></tr></tbody></table>
<a href="javascript:steal()">Click</a> <a href="data:text/html,x">Data</a>
<p hidden>secret</p><p style="visibility: hidden !important">gone</p>
<div style="max-height:0px;overflow:hidden">pxpreview</div>
</td></tr></table>`, true)
	if !ok {
		t.Fatal("conversion failed")
	}

	for _, want := range []string{"| Item | Qty |", "| A_1  | 3   |", "Click", "Data"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}

	for _, bad := range []string{"javascript", "data:", "secret", "gone", "pxpreview", "A\\_1"} {
		if strings.Contains(md, bad) {
			t.Errorf("unexpected %q in:\n%s", bad, md)
		}
	}
}

func TestHTMLToMarkdownFlattensUnevenAndLongCellTables(t *testing.T) {
	long := strings.Repeat("word ", 30)

	md, ok := HTMLToMarkdown(`<table><tr><td>Left</td><td>`+long+`</td></tr><tr><td>A</td><td>B</td></tr></table>
<table><tr><td>One</td></tr><tr><td>Two</td><td>Three</td></tr></table>`, true)
	if !ok {
		t.Fatal("conversion failed")
	}

	if strings.Contains(md, "|") {
		t.Fatalf("layout-like tables must be flattened:\n%s", md)
	}

	for _, want := range []string{"Left", "word word", "One", "Three"} { //nolint:dupword // "word word" is the intended fixture text from the source table cell.
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}
}

func TestHTMLToMarkdownRejectsOversizedAndDeepHTML(t *testing.T) {
	if _, ok := HTMLToMarkdown(strings.Repeat("a", maxMarkdownHTMLBytes+1), true); ok {
		t.Fatal("oversized HTML accepted")
	}

	deep := strings.Repeat("<div>", maxMarkdownDepth+10) + "x"
	if _, ok := HTMLToMarkdown(deep, true); ok {
		t.Fatal("deeply nested HTML accepted")
	}

	if md, ok := HTMLToMarkdown(strings.Repeat("<div>", 100)+"fine", true); !ok || md != "fine" {
		t.Fatalf("moderate nesting rejected: %q %v", md, ok)
	}
}

func TestHTMLToMarkdownDropsZeroFontSizeTextOnly(t *testing.T) {
	md, ok := HTMLToMarkdown(`<span style="font-size:0px;color:#fff">Hidden preview text</span>
<div style="font:0/0 a">Shorthand hidden</div>
<table role="presentation"><tr><td style="font-size:0; padding:10px">gap
 <div style="display:inline-block"><p style="font-size: 15px">Visible column</p></div>
 <div class="stack-column"><p>Class-sized column</p></div>
 <img src="https://cdn.example/hero.png" alt="Holiday sale" width="300">
 <span>still hidden</span>
</td></tr></table>`, true)
	if !ok {
		t.Fatal("conversion failed")
	}

	for _, want := range []string{"Visible column", "Class-sized column", "Holiday sale"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q in:\n%s", want, md)
		}
	}

	for _, bad := range []string{"Hidden preview", "Shorthand hidden", "still hidden", "gap"} {
		if strings.Contains(md, bad) {
			t.Errorf("unexpected %q in:\n%s", bad, md)
		}
	}
}

func TestIsZeroLength(t *testing.T) {
	for v, want := range map[string]bool{"0": true, "0px": true, "0pt": true, "0.0em": true, "0 !important": true, "1px": false, "0.5px": false, "": false, "auto": false} {
		if got := isZeroLength(v); got != want {
			t.Errorf("isZeroLength(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestTidyPlainTextKeepsLines(t *testing.T) {
	got := TidyPlainText("Hello\u200c  \r\n\r\n\r\n\r\nTracking: 1Z999\nThanks   ")
	if got != "Hello\n\nTracking: 1Z999\nThanks" {
		t.Fatalf("%q", got)
	}
}
