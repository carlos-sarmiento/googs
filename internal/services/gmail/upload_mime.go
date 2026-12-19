// Retained from the MIT-licensed gogcli bridge patch; pure MIME algorithms only.
// gmail_drafts_upload_mime.go implements byte-faithful RFC822/MIME editing for
// draft attachment uploads. Kept message content (headers, body parts, existing
// attachment parts, inline CID resources) is carried byte-for-byte; only
// multipart structure lines are regenerated when parts are added or removed.

package gmail

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"strings"
)

const (
	draftUploadMaxDepth       = 25
	draftUploadMaxParts       = 512
	draftUploadMaxHeaderBytes = 1 << 20
)

var (
	errUploadMalformed   = errors.New("draft message MIME is malformed or unsupported")
	errUploadEmptyResult = errors.New("attachment operation would leave the message without content")
)

type uploadRawHeader struct {
	name  string // original header name (case preserved)
	value string // unfolded value, trimmed
	raw   []byte // original header lines including terminators
}

type uploadMimeNode struct {
	raw       []byte // complete original bytes of this node (headers + body)
	headers   []uploadRawHeader
	body      []byte
	eol       string
	mediaType string // lower-cased media type from Content-Type, "" when absent
	boundary  string
	cte       string // lower-cased Content-Transfer-Encoding, "" when absent
	multipart bool
	preamble  []byte
	parts     [][]byte
	epilogue  []byte
}

// splitUploadRawMessage splits a message or part into header block and body.
func splitUploadRawMessage(raw []byte) (header, body []byte, eol string, err error) {
	if idx := bytes.Index(raw, []byte("\r\n\r\n")); idx >= 0 {
		return raw[:idx], raw[idx+4:], "\r\n", nil
	}

	if idx := bytes.Index(raw, []byte("\n\n")); idx >= 0 {
		return raw[:idx], raw[idx+2:], "\n", nil
	}

	return nil, nil, "", errUploadMalformed
}

// parseUploadHeaders parses a header block, preserving raw lines for re-emission.
func parseUploadHeaders(block []byte) ([]uploadRawHeader, error) {
	if len(block) == 0 {
		return nil, nil
	}

	if len(block) > draftUploadMaxHeaderBytes {
		return nil, errUploadMalformed
	}
	lines := bytes.SplitAfter(block, []byte("\n"))
	var headers []uploadRawHeader

	for _, line := range lines {
		trimmed := bytes.TrimRight(line, "\r\n")
		if len(trimmed) == 0 {
			continue
		}

		if trimmed[0] == ' ' || trimmed[0] == '\t' {
			if len(headers) == 0 {
				return nil, errUploadMalformed
			}
			last := &headers[len(headers)-1]
			last.value += " " + strings.TrimSpace(string(trimmed))
			last.raw = append(last.raw, line...)

			continue
		}

		name, value, found := strings.Cut(string(trimmed), ":")
		if !found || !validUploadHeaderName(name) {
			return nil, errUploadMalformed
		}
		headers = append(headers, uploadRawHeader{
			name:  name,
			value: strings.TrimSpace(value),
			raw:   append([]byte(nil), line...),
		})
	}

	return headers, nil
}

func validUploadHeaderName(name string) bool {
	if name == "" {
		return false
	}

	for i := 0; i < len(name); i++ {
		c := name[i]

		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '!' || c == '#' || c == '$' || c == '%' || c == '&' || c == '\'' ||
			c == '*' || c == '+' || c == '-' || c == '.' || c == '^' || c == '_' ||
			c == 0x60 || c == '|' || c == '~'
		if !ok {
			return false
		}
	}

	return true
}

func uploadHeaderValue(headers []uploadRawHeader, name string) string {
	for _, h := range headers {
		if strings.EqualFold(h.name, name) {
			return h.value
		}
	}

	return ""
}

// parseUploadMimeNode parses one message or part. Multipart containers recurse;
// leaf parts keep their original bytes untouched.
func parseUploadMimeNode(raw []byte, depth int, partBudget *int) (*uploadMimeNode, error) {
	if depth > draftUploadMaxDepth {
		return nil, errUploadMalformed
	}

	*partBudget--
	if *partBudget <= 0 {
		return nil, errUploadMalformed
	}

	headerBlock, body, eol, err := splitUploadRawMessage(raw)
	if err != nil {
		return nil, err
	}

	headers, err := parseUploadHeaders(headerBlock)
	if err != nil {
		return nil, err
	}

	node := &uploadMimeNode{raw: raw, headers: headers, body: body, eol: eol}
	if value := uploadHeaderValue(headers, "Content-Type"); value != "" {
		mediaType, params, parseErr := mime.ParseMediaType(value)
		if parseErr != nil {
			return nil, errUploadMalformed
		}
		node.mediaType = strings.ToLower(mediaType)
		node.boundary = params["boundary"]
	}

	if value := uploadHeaderValue(headers, "Content-Transfer-Encoding"); value != "" {
		cte := strings.ToLower(strings.TrimSpace(value))
		switch cte {
		case "7bit", "8bit", "binary", "base64", "quoted-printable":
			node.cte = cte
		default:
			return nil, errUploadMalformed
		}
	}

	if !strings.HasPrefix(node.mediaType, "multipart/") {
		return node, nil
	}

	if node.boundary == "" {
		return nil, errUploadMalformed
	}

	if node.cte == "base64" || node.cte == "quoted-printable" {
		// Encoded multipart bodies cannot be edited byte-faithfully.
		return nil, errUploadMalformed
	}
	node.multipart = true

	preamble, parts, epilogue, err := splitUploadMultipartBody(node.body, node.boundary)
	if err != nil {
		return nil, err
	}

	node.preamble, node.parts, node.epilogue = preamble, parts, epilogue
	for _, part := range parts {
		if _, err = parseUploadMimeNode(part, depth+1, partBudget); err != nil {
			return nil, err
		}
	}

	return node, nil
}

// splitUploadMultipartBody splits a multipart body on exact boundary lines,
// keeping every byte of the preamble, parts, and epilogue.
func splitUploadMultipartBody(body []byte, boundary string) ([]byte, [][]byte, []byte, error) {
	delimiter := "--" + boundary
	closer := delimiter + "--"

	pos := 0
	// Locate the first delimiter line; everything before it is the preamble.
	var preamble []byte

	for {
		line, next := uploadNextLine(body, pos)
		switch uploadBoundaryLineKind(line, delimiter, closer) {
		case 1:
			preamble = body[:pos]
			pos = next

			goto parts
		case 2:
			return nil, nil, nil, errUploadMalformed // closer before any part
		}

		if next >= len(body) {
			return nil, nil, nil, errUploadMalformed // no delimiter at all
		}
		pos = next
	}

parts:
	// Collect parts between delimiter lines.
	var parts [][]byte
	var epilogue []byte

	partStart := pos
	for {
		if pos >= len(body) {
			return nil, nil, nil, errUploadMalformed // missing closer
		}

		line, next := uploadNextLine(body, pos)
		switch uploadBoundaryLineKind(line, delimiter, closer) {
		case 1:
			parts = append(parts, body[partStart:pos])
			partStart = next
		case 2:
			parts = append(parts, body[partStart:pos])
			epilogue = body[next:]

			return preamble, parts, epilogue, nil
		}
		pos = next
	}
}

// uploadNextLine returns the line starting at pos (including its terminator)
// and the offset of the following line. The final line may have no terminator,
// in which case the returned next offset equals len(data): offsets are always
// valid slice bounds.
func uploadNextLine(data []byte, pos int) ([]byte, int) {
	if pos >= len(data) {
		return nil, len(data)
	}

	idx := bytes.IndexByte(data[pos:], '\n')
	if idx < 0 {
		return data[pos:], len(data)
	}
	end := pos + idx + 1

	return data[pos:end], end
}

// uploadBoundaryLineKind reports 1 for a delimiter line, 2 for a closer line,
// 0 otherwise. Trailing transport padding (spaces/tabs) is ignored per RFC 2046.
func uploadBoundaryLineKind(line []byte, delimiter, closer string) int {
	trimmed := strings.TrimRight(string(line), "\r\n")

	trimmed = strings.TrimRight(trimmed, " \t")
	switch trimmed {
	case delimiter:
		return 1
	case closer:
		return 2
	}

	return 0
}

// uploadPartInfo holds classification details for one leaf part.
type uploadPartInfo struct {
	attachment  bool
	inlineCID   bool
	filename    string
	mediaType   string
	contentID   bool
	disposition string
}

func classifyUploadPart(headers []uploadRawHeader) (uploadPartInfo, error) {
	info := uploadPartInfo{}

	if value := uploadHeaderValue(headers, "Content-Type"); value != "" {
		mediaType, params, err := mime.ParseMediaType(value)
		if err != nil {
			return info, errUploadMalformed
		}

		info.mediaType = strings.ToLower(mediaType)
		if name := params["name"]; name != "" {
			info.filename = name
		}
	}

	if value := uploadHeaderValue(headers, "Content-Disposition"); value != "" {
		disposition, params, err := mime.ParseMediaType(value)
		if err != nil {
			return info, errUploadMalformed
		}

		info.disposition = strings.ToLower(disposition)
		if name := params["filename"]; name != "" {
			info.filename = name
		}
	}

	info.contentID = uploadHeaderValue(headers, "Content-ID") != ""
	switch {
	case info.disposition == "attachment":
		info.attachment = true
	case info.filename != "" && info.disposition != "inline":
		info.attachment = true
	case info.filename != "" && info.disposition == "inline" && !info.contentID:
		info.attachment = true
	}
	info.inlineCID = info.contentID && !info.attachment

	return info, nil
}

// filterUploadAttachments recursively removes explicit attachment parts. Kept
// subtrees remain byte-identical. It returns the replacement bytes for the
// node, or nil when the node itself must be dropped by its parent.
func filterUploadAttachments(raw []byte, depth int, partBudget *int, removed *int) ([]byte, error) {
	node, err := parseUploadMimeNode(raw, depth, partBudget)
	if err != nil {
		return nil, err
	}

	if !node.multipart {
		info, classErr := classifyUploadPart(node.headers)
		if classErr != nil {
			return nil, classErr
		}

		if info.attachment {
			*removed++
			return nil, nil
		}

		return raw, nil
	}
	kept := make([][]byte, 0, len(node.parts))
	changed := false

	for _, part := range node.parts {
		replacement, filterErr := filterUploadAttachments(part, depth+1, partBudget, removed)
		if filterErr != nil {
			return nil, filterErr
		}

		if replacement == nil {
			changed = true
			continue
		}

		if !bytes.Equal(replacement, part) {
			// A nested container was reassembled below this level; its
			// replacement must propagate to the caller.
			changed = true
		}
		kept = append(kept, replacement)
	}

	if len(kept) == 0 {
		return nil, nil // empty container; the parent drops it
	}

	if !changed {
		return raw, nil
	}

	return assembleUploadMultipart(node, kept), nil
}

// assembleUploadMultipart rebuilds a multipart message with the original
// headers, boundary, preamble, and epilogue. Part bytes must end with an
// end-of-line so delimiters stay on their own lines.
func assembleUploadMultipart(node *uploadMimeNode, parts [][]byte) []byte {
	headerBlock, _, _, _ := splitUploadRawMessage(node.raw)
	var out bytes.Buffer
	out.Write(headerBlock)
	out.WriteString(node.eol)
	out.WriteString(node.eol)
	out.Write(node.preamble)

	for _, part := range parts {
		out.WriteString("--" + node.boundary)
		out.WriteString(node.eol)
		out.Write(ensureUploadTrailingEOL(part, node.eol))
	}

	out.WriteString("--" + node.boundary + "--")
	out.WriteString(node.eol)
	out.Write(node.epilogue)

	return out.Bytes()
}

func ensureUploadTrailingEOL(data []byte, eol string) []byte {
	if len(data) == 0 || bytes.HasSuffix(data, []byte("\n")) {
		return data
	}
	out := append([]byte(nil), data...)
	out = append(out, eol...)

	return out
}

// writeUploadHeaderRaw emits one stored header line, restoring the trailing
// end-of-line that the header-block split removes from the final header.
func writeUploadHeaderRaw(out *bytes.Buffer, h uploadRawHeader, eol string) {
	out.Write(h.raw)

	if eol != "" && !bytes.HasSuffix(h.raw, []byte(eol)) {
		out.WriteString(eol)
	}
}

var errUploadBoundaryGen = errors.New("unable to allocate a MIME boundary")

func newUploadBoundary(avoid []byte) (string, error) {
	for range 16 {
		var buf [12]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return "", errUploadBoundaryGen
		}

		boundary := "----gog-upload-" + hex.EncodeToString(buf[:])
		if !bytes.Contains(avoid, []byte("--"+boundary)) {
			return boundary, nil
		}
	}

	return "", errUploadBoundaryGen
}

// wrapUploadIntoMixed wraps a message into a new top-level multipart/mixed.
// Non-content headers stay at the top level byte-for-byte; the original
// Content-* headers move into the first part with the original body untouched.
func wrapUploadIntoMixed(node *uploadMimeNode, extraParts [][]byte) ([]byte, error) {
	boundary, err := newUploadBoundary(node.raw)
	if err != nil {
		return nil, err
	}
	var top bytes.Buffer

	for _, h := range node.headers {
		if strings.HasPrefix(strings.ToLower(h.name), "content-") {
			continue
		}

		writeUploadHeaderRaw(&top, h, node.eol)
	}

	top.WriteString("Content-Type: multipart/mixed; boundary=\"" + boundary + "\"")
	top.WriteString(node.eol)

	var first bytes.Buffer

	for _, h := range node.headers {
		if strings.HasPrefix(strings.ToLower(h.name), "content-") {
			writeUploadHeaderRaw(&first, h, node.eol)
		}
	}

	first.WriteString(node.eol)
	first.Write(node.body)

	var out bytes.Buffer
	out.Write(top.Bytes())
	out.WriteString(node.eol)
	// Always append exactly one end-of-line after the original body: a
	// multipart parser consumes the end-of-line immediately before a
	// delimiter as part of the delimiter, so the original trailing newline
	// would otherwise be silently lost.
	firstPart := append(first.Bytes(), node.eol...)

	parts := append([][]byte{firstPart}, extraParts...)
	for _, part := range parts {
		out.WriteString("--" + boundary)
		out.WriteString(node.eol)
		out.Write(ensureUploadTrailingEOL(part, node.eol))
	}

	out.WriteString("--" + boundary + "--")
	out.WriteString(node.eol)

	return out.Bytes(), nil
}

// wrapUploadAttachmentOnly replaces the whole message content with the given
// attachment parts, keeping the original non-content headers.
func wrapUploadAttachmentOnly(node *uploadMimeNode, newParts [][]byte) ([]byte, error) {
	boundary, err := newUploadBoundary(node.raw)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer

	for _, h := range node.headers {
		if strings.HasPrefix(strings.ToLower(h.name), "content-") {
			continue
		}

		writeUploadHeaderRaw(&out, h, node.eol)
	}

	out.WriteString("Content-Type: multipart/mixed; boundary=\"" + boundary + "\"")
	out.WriteString(node.eol)
	out.WriteString(node.eol)

	for _, part := range newParts {
		out.WriteString("--" + boundary)
		out.WriteString(node.eol)
		out.Write(ensureUploadTrailingEOL(part, node.eol))
	}

	out.WriteString("--" + boundary + "--")
	out.WriteString(node.eol)

	return out.Bytes(), nil
}

// quoteUploadParam renders a MIME parameter as a quoted string. Filenames are
// pre-validated to printable ASCII, so only quote and backslash need escaping.
func quoteUploadParam(value string) string {
	value = strings.ReplaceAll(value, "\\", "\\\\")
	value = strings.ReplaceAll(value, "\"", "\\\"")

	return "\"" + value + "\""
}

// buildUploadAttachmentPart renders one attachment part with base64 content.
// The returned bytes end with an end-of-line so they can be spliced directly.
func buildUploadAttachmentPart(eol, filename, mimeType string, data []byte) []byte {
	var out bytes.Buffer
	out.WriteString("Content-Type: " + mimeType + "; name=" + quoteUploadParam(filename))
	out.WriteString(eol)
	out.WriteString("Content-Transfer-Encoding: base64")
	out.WriteString(eol)
	out.WriteString("Content-Disposition: attachment; filename=" + quoteUploadParam(filename))
	out.WriteString(eol)
	out.WriteString(eol)

	encoded := base64.StdEncoding.EncodeToString(data)
	for len(encoded) > 76 {
		out.WriteString(encoded[:76])
		out.WriteString(eol)
		encoded = encoded[76:]
	}

	out.WriteString(encoded)
	out.WriteString(eol)

	return out.Bytes()
}

// decodeUploadPartContent decodes a leaf part body for metadata purposes.
// inMultipart must be true when the node is a part of a multipart container:
// only then does the captured body include the delimiter-prefix end-of-line
// that belongs to the boundary rather than to the content. The root message
// has no parent boundary, so its real terminal end-of-line is content.
func decodeUploadPartContent(node *uploadMimeNode, inMultipart bool) ([]byte, error) {
	body := node.body
	if inMultipart && node.eol != "" {
		body = bytes.TrimSuffix(body, []byte(node.eol))
	}

	switch node.cte {
	case "", "7bit", "8bit", "binary":
		return body, nil
	case "base64":
		compact := make([]byte, 0, len(body))
		for _, b := range body {
			switch b {
			case ' ', '\t', '\r', '\n':
				continue
			}
			compact = append(compact, b)
		}

		decoded, err := base64.StdEncoding.DecodeString(string(compact))
		if err != nil {
			return nil, errUploadMalformed
		}

		return decoded, nil
	case "quoted-printable":
		decoded, err := readAllUploadQP(body)
		if err != nil {
			return nil, errUploadMalformed
		}

		return decoded, nil
	}

	return nil, errUploadMalformed
}

func readAllUploadQP(body []byte) ([]byte, error) {
	reader := quotedprintable.NewReader(bytes.NewReader(body))

	var out bytes.Buffer
	if _, err := out.ReadFrom(reader); err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	return out.Bytes(), nil
}

// transformDraftUploadMIME applies the requested attachment mode to a raw
// RFC822 message and returns the new message bytes.
func transformDraftUploadMIME(raw []byte, mode string, newParts [][]byte) ([]byte, bool, error) {
	budget := draftUploadMaxParts

	node, err := parseUploadMimeNode(raw, 0, &budget)
	if err != nil {
		return nil, false, err
	}

	if !node.multipart {
		info, classErr := classifyUploadPart(node.headers)
		if classErr != nil {
			return nil, false, classErr
		}

		if info.attachment {
			// The entire message is a single attachment.
			switch mode {
			case draftUploadModeClear:
				return nil, false, errUploadEmptyResult
			case draftUploadModeReplace:
				if len(newParts) == 0 {
					return nil, false, errUploadEmptyResult
				}
				out, wrapErr := wrapUploadAttachmentOnly(node, newParts)

				return out, true, wrapErr
			default: // append
				if len(newParts) == 0 {
					return raw, false, nil
				}
				out, wrapErr := wrapUploadIntoMixed(node, newParts)

				return out, true, wrapErr
			}
		}
		// Single body part, no attachments.
		if len(newParts) == 0 || mode == draftUploadModeClear {
			return raw, false, nil
		}
		out, wrapErr := wrapUploadIntoMixed(node, newParts)

		return out, true, wrapErr
	}

	if mode == draftUploadModeAppend {
		if len(newParts) == 0 {
			return raw, false, nil
		}

		if node.mediaType == "multipart/mixed" {
			parts := append(append([][]byte{}, node.parts...), newParts...)
			return assembleUploadMultipart(node, parts), true, nil
		}
		out, wrapErr := wrapUploadIntoMixed(node, newParts)

		return out, true, wrapErr
	}

	// replace or clear: filter existing attachments recursively.
	budget = draftUploadMaxParts
	removed := 0

	filtered, filterErr := filterUploadAttachments(raw, 0, &budget, &removed)
	if filterErr != nil {
		return nil, false, filterErr
	}

	if filtered == nil {
		// Every part was an attachment.
		if len(newParts) == 0 {
			return nil, false, errUploadEmptyResult
		}
		out, wrapErr := wrapUploadAttachmentOnly(node, newParts)

		return out, true, wrapErr
	}

	if mode == draftUploadModeClear {
		if removed == 0 {
			return raw, false, nil
		}

		return filtered, true, nil
	}
	// replace
	if removed == 0 && len(newParts) == 0 {
		return raw, false, nil
	}

	if len(newParts) == 0 {
		return filtered, true, nil
	}
	budget = draftUploadMaxParts

	filteredNode, parseErr := parseUploadMimeNode(filtered, 0, &budget)
	if parseErr != nil {
		return nil, false, parseErr
	}

	if filteredNode.multipart && filteredNode.mediaType == "multipart/mixed" {
		parts := append(append([][]byte{}, filteredNode.parts...), newParts...)
		return assembleUploadMultipart(filteredNode, parts), true, nil
	}
	out, wrapErr := wrapUploadIntoMixed(filteredNode, newParts)

	return out, true, wrapErr
}

// collectUploadAttachmentMetadata collects metadata for every explicit
// attachment part in a raw message, without exposing any content bytes.
func collectUploadAttachmentMetadata(raw []byte) ([]draftUploadAttachmentResult, error) {
	budget := draftUploadMaxParts

	node, err := parseUploadMimeNode(raw, 0, &budget)
	if err != nil {
		return nil, err
	}

	var results []draftUploadAttachmentResult
	if err = walkUploadAttachmentMetadata(node, 1, &results, &budget, false); err != nil {
		return nil, err
	}

	return results, nil
}

func walkUploadAttachmentMetadata(node *uploadMimeNode, depth int, results *[]draftUploadAttachmentResult, budget *int, inMultipart bool) error {
	if !node.multipart {
		info, err := classifyUploadPart(node.headers)
		if err != nil {
			return err
		}

		if !info.attachment {
			return nil
		}

		content, err := decodeUploadPartContent(node, inMultipart)
		if err != nil {
			return err
		}

		filename := info.filename
		if filename == "" {
			filename = "attachment"
		}

		mediaType := info.mediaType
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		*results = append(*results, draftUploadAttachmentResult{
			Filename: filename,
			MIMEType: mediaType,
			Size:     len(content),
			SHA256:   sha256Hex(content),
		})

		return nil
	}

	for _, part := range node.parts {
		*budget--
		if *budget <= 0 {
			return errUploadMalformed
		}

		child, err := parseUploadMimeNode(part, depth+1, budget)
		if err != nil {
			return err
		}

		if err = walkUploadAttachmentMetadata(child, depth+1, results, budget, true); err != nil {
			return err
		}
	}

	return nil
}
