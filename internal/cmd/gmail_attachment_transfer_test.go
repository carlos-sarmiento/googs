package cmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"

	"github.com/carlos-sarmiento/googs/internal/app"
)

// Sizes straddle the old 100 KiB MCP stdout cap (102,400 chars of base64,
// about 75 KiB decoded) and a multi-megabyte attachment.
var attachmentTransferSizes = []int{85_880, 150 * 1024, 5*1024*1024 + 7}

func randomAttachmentBytes(t *testing.T, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	return data
}

func attachmentSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// inlineOnlyOutput runs the real bridge-side command and returns its stdout.
func inlineOnlyOutput(t *testing.T, data []byte, extra ...string) executeTestResult {
	t.Helper()
	svc := newGmailAttachmentTestService(t, data, "Koda_vaccinationrecord.pdf", "application/pdf")
	args := append([]string{"--json", "--wrap-untrusted", "--account", "a@b.com", "gmail", "attachment", "--inline-only"}, extra...)
	args = append(args, "--", "m1", "a1")
	return executeWithGmailTestService(t, args, svc)
}

func TestGmailAttachmentInlineOnlyReturnsCompleteBytesWithoutFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	for _, size := range attachmentTransferSizes {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			data := randomAttachmentBytes(t, size)
			result := inlineOnlyOutput(t, data, "--inline-max-bytes", strconv.Itoa(16*1024*1024))
			if result.err != nil {
				t.Fatalf("err=%v stderr=%s", result.err, result.stderr)
			}
			payload, decoded, err := decodeRemoteAttachment(result.stdout)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(decoded, data) || payload.SHA256 != attachmentSHA256Hex(data) || payload.Bytes != int64(size) {
				t.Fatalf("round trip mismatch: bytes=%d sha=%s", payload.Bytes, payload.SHA256)
			}
			if payload.ReportedBytes != int64(size) || payload.Filename != "Koda_vaccinationrecord.pdf" || payload.MimeType != "application/pdf" {
				t.Fatalf("metadata=%+v", payload)
			}
			if strings.Contains(result.stdout, `"path"`) {
				t.Fatalf("inline-only must not report a saved path")
			}
		})
	}
	var files []string
	_ = filepath.Walk(home, func(path string, info os.FileInfo, _ error) error {
		if info != nil && !info.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	if len(files) != 0 {
		t.Fatalf("inline-only wrote files: %v", files)
	}
}

func TestGmailAttachmentInlineOnlyOversizeFailsWithTruncatedMetadata(t *testing.T) {
	data := randomAttachmentBytes(t, 4096)
	result := inlineOnlyOutput(t, data, "--inline-max-bytes", "4095")
	if result.err == nil || ExitCode(result.err) != 1 {
		t.Fatalf("oversize must fail with exit 1, err=%v", result.err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(result.stdout), &payload); err != nil {
		t.Fatalf("stdout=%q: %v", result.stdout, err)
	}
	if payload["truncated"] != true || payload["bytes"] != float64(4096) || payload["inlineMaxBytes"] != float64(4095) {
		t.Fatalf("payload=%v", payload)
	}
	if _, ok := payload["contentBase64"]; ok {
		t.Fatal("oversize result must not carry partial content")
	}
	if _, _, err := decodeRemoteAttachment(result.stdout); err == nil || !strings.Contains(err.Error(), "exceeds the inline limit") {
		t.Fatalf("client must surface the reason, err=%v", err)
	}
}

func TestGmailAttachmentInlineOnlyRejectsOutputFlags(t *testing.T) {
	for _, extra := range [][]string{{"--out", filepath.Join(t.TempDir(), "x")}, {"--inline"}} {
		result := inlineOnlyOutput(t, []byte("x"), extra...)
		if result.err == nil || !strings.Contains(result.err.Error(), "--inline-only cannot be combined") {
			t.Fatalf("extra=%v err=%v", extra, result.err)
		}
	}
}

// writeFakeGog writes an executable that ignores its argv and prints file.
func writeFakeCat(t *testing.T, file string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "fake-gog")
	body := "#!/bin/sh\ncat '" + file + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestMCPGmailAttachmentReturnsByteExactPayloadAboveServerCap(t *testing.T) {
	tool := findMCPTool(t, "gmail_download_attachment")
	for _, size := range attachmentTransferSizes {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			data := randomAttachmentBytes(t, size)
			out := inlineOnlyOutput(t, data, "--inline-max-bytes", strconv.Itoa(16*1024*1024))
			if out.err != nil {
				t.Fatal(out.err)
			}
			file := filepath.Join(t.TempDir(), "stdout.json")
			if err := os.WriteFile(file, []byte(out.stdout), 0o600); err != nil {
				t.Fatal(err)
			}
			req := mcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"message_id": "m1", "attachment_id": "a1", "max_bytes": float64(16 * 1024 * 1024)}
			args, err := tool.BuildArgs(req)
			if err != nil {
				t.Fatal(err)
			}
			if !containsMCPArg(args, "--inline-only") || containsMCPArg(args, "--inline") {
				t.Fatalf("args=%v", args)
			}
			result := mcpRunGogTool(context.Background(), mcpRunOptions{
				self: writeFakeCat(t, file), tool: tool, commandArgs: args, timeout: 30e9,
				maxOutputBytes: mcpToolOutputLimit(tool, req, 102400),
			})
			if result.IsError {
				t.Fatalf("unexpected error: %+v", result.StructuredContent)
			}
			structured, ok := result.StructuredContent.(mcpCommandResult)
			if !ok || structured.Truncated {
				t.Fatalf("structured=%T truncated", result.StructuredContent)
			}
			stdout, ok := structured.Stdout.(map[string]any)
			if !ok {
				t.Fatalf("stdout is not a JSON object: %T", structured.Stdout)
			}
			decoded, err := base64.StdEncoding.DecodeString(stdout["contentBase64"].(string))
			if err != nil || !bytes.Equal(decoded, data) || stdout["sha256"] != attachmentSHA256Hex(data) {
				t.Fatalf("MCP payload is not byte exact (err=%v len=%d)", err, len(decoded))
			}
		})
	}
}

func TestMCPGmailAttachmentFailsClosedInsteadOfTruncating(t *testing.T) {
	tool := findMCPTool(t, "gmail_download_attachment")
	file := filepath.Join(t.TempDir(), "stdout.json")
	big := `{"contentBase64":"` + strings.Repeat("A", 300*1024) + `"}`
	if err := os.WriteFile(file, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	req := mcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"message_id": "m1", "attachment_id": "a1", "max_bytes": float64(1024)}
	args, _ := tool.BuildArgs(req)
	result := mcpRunGogTool(context.Background(), mcpRunOptions{
		self: writeFakeCat(t, file), tool: tool, commandArgs: args, timeout: 30e9,
		maxOutputBytes: mcpToolOutputLimit(tool, req, 102400),
	})
	structured := result.StructuredContent.(mcpCommandResult)
	if !result.IsError || !structured.Truncated || structured.Stdout != nil || !strings.Contains(structured.Stderr, "discarded") {
		t.Fatalf("must fail closed: isError=%v %+v", result.IsError, structured.Truncated)
	}
}

func TestMCPAttachmentOutputLimitCoversBase64(t *testing.T) {
	for _, n := range []int{1, 2, 3, 85_880, 16 * 1024 * 1024} {
		if got := mcpAttachmentOutputBytes(n); got < base64.StdEncoding.EncodedLen(n)+mcpAttachmentEnvelopeBytes {
			t.Fatalf("n=%d limit=%d", n, got)
		}
	}
}

type fakeRemoteBridge struct {
	capture string
}

// installFakeRemoteBridge points gog-remote at a helper that records the
// request body and replies with a bridge response carrying stdout.
func installFakeRemoteBridge(t *testing.T, exitCode int, stdout, stderr string) fakeRemoteBridge {
	t.Helper()
	dir := t.TempDir()
	response, err := json.Marshal(remoteResponse{Operation: remoteAttachmentOperation, Account: "personal", ExitCode: exitCode, Stdout: stdout, Stderr: stderr})
	if err != nil {
		t.Fatal(err)
	}
	responseFile := filepath.Join(dir, "response.json")
	if err = os.WriteFile(responseFile, response, 0o600); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(dir, "request.json")
	script := filepath.Join(dir, "nebartva-http")
	body := "#!/bin/sh\nwhile [ $# -gt 0 ]; do if [ \"$1\" = --body-file ]; then cp \"$2\" '" + capture + "'; fi; shift; done\ncat '" + responseFile + "'\n"
	if err = os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOG_NEBARTVA_HTTP", script)
	t.Setenv("GOG_REMOTE_URL", "https://googs.example.com/api/v1/cli/execute")
	return fakeRemoteBridge{capture: capture}
}

func (f fakeRemoteBridge) request(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(f.capture)
	if err != nil {
		t.Fatal(err)
	}
	var request map[string]any
	if err = json.Unmarshal(raw, &request); err != nil {
		t.Fatal(err)
	}
	return request
}

func executeRemoteForTest(t *testing.T, args ...string) (executeTestResult, []byte) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	runtime := &app.Runtime{KeyringOptions: testKeyringOptions(), IO: app.IO{In: strings.NewReader(""), Out: &stdout, Err: &stderr}}
	err := executeWithRemoteRuntime(args, runtime)
	return executeTestResult{stdout: stdout.String(), stderr: stderr.String(), err: err}, stdout.Bytes()
}

func TestRemoteGmailAttachmentWritesByteExactLocalFile(t *testing.T) {
	for _, size := range attachmentTransferSizes {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			data := randomAttachmentBytes(t, size)
			bridgeOut := inlineOnlyOutput(t, data, "--inline-max-bytes", strconv.Itoa(32*1024*1024))
			if bridgeOut.err != nil {
				t.Fatal(bridgeOut.err)
			}
			fake := installFakeRemoteBridge(t, 0, bridgeOut.stdout, "")
			dest := filepath.Join(t.TempDir(), "Koda_vaccinationrecord.pdf")
			result, _ := executeRemoteForTest(t, "--account", "personal", "--json", "gmail", "attachment", "1a0e8fa8c81edffb", "0", "--use-indexed-attachment-ids", "--out", dest)
			if result.err != nil {
				t.Fatalf("err=%v stderr=%s", result.err, result.stderr)
			}
			written, err := os.ReadFile(dest)
			if err != nil || !bytes.Equal(written, data) {
				t.Fatalf("local file is not byte exact (err=%v len=%d)", err, len(written))
			}
			var printed map[string]any
			if err = json.Unmarshal([]byte(result.stdout), &printed); err != nil {
				t.Fatal(err)
			}
			if printed["path"] != dest || printed["sha256"] != attachmentSHA256Hex(data) || printed["bytes"] != float64(size) {
				t.Fatalf("printed=%v", printed)
			}
			if _, ok := printed["contentBase64"]; ok {
				t.Fatal("file downloads must not echo content")
			}
			request := fake.request(t)
			argv, _ := json.Marshal(request["argv"])
			if request["operation"] != "gmail.attachment" || string(argv) != `["gmail","attachment","--use-indexed-attachment-ids","--","1a0e8fa8c81edffb","0"]` {
				t.Fatalf("wire request=%v", request)
			}
		})
	}
}

func TestRemoteGmailAttachmentStdoutWritesRawBytes(t *testing.T) {
	data := randomAttachmentBytes(t, 150*1024)
	bridgeOut := inlineOnlyOutput(t, data)
	installFakeRemoteBridge(t, 0, bridgeOut.stdout, "")
	result, raw := executeRemoteForTest(t, "--account", "personal", "gmail", "attachment", "m1", "a1", "--out", "-")
	if result.err != nil {
		t.Fatalf("err=%v stderr=%s", result.err, result.stderr)
	}
	if !bytes.Equal(raw, data) {
		t.Fatalf("stdout is not byte exact: %d bytes", len(raw))
	}
}

func TestRemoteGmailAttachmentRejectsCorruptedPayload(t *testing.T) {
	data := randomAttachmentBytes(t, 150*1024)
	bridgeOut := inlineOnlyOutput(t, data)
	var payload map[string]any
	if err := json.Unmarshal([]byte(bridgeOut.stdout), &payload); err != nil {
		t.Fatal(err)
	}
	content := payload["contentBase64"].(string)
	payload["contentBase64"] = content[:102400]
	tampered, _ := json.Marshal(payload)
	installFakeRemoteBridge(t, 0, string(tampered), "")
	dest := filepath.Join(t.TempDir(), "out.pdf")
	result, _ := executeRemoteForTest(t, "--account", "personal", "gmail", "attachment", "m1", "a1", "--out", dest)
	if result.err == nil || !strings.Contains(result.err.Error(), "integrity check failed") {
		t.Fatalf("err=%v", result.err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("corrupted payload must not create the destination file")
	}
}

func TestRemoteGmailAttachmentPropagatesBridgeFailure(t *testing.T) {
	installFakeRemoteBridge(t, 1, `{"truncated":true,"bytes":40000000}`, "attachment size 40000000 bytes exceeds the inline limit\n")
	dest := filepath.Join(t.TempDir(), "big.zip")
	result, _ := executeRemoteForTest(t, "--account", "personal", "gmail", "attachment", "m1", "a1", "--out", dest)
	if result.err == nil || ExitCode(result.err) != 1 || !strings.Contains(result.stderr, "exceeds the inline limit") {
		t.Fatalf("err=%v stderr=%q", result.err, result.stderr)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("failed download must not create the destination file")
	}
}
