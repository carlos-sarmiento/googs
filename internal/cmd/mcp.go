package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

type McpCmd struct {
	AllowTool        []string `name:"allow-tool" aliases:"tool" sep:"none" help:"Tool or service allowlist (default: all read-only tools). Examples: gmail.*,docs_get,sheets"`
	AllowWrite       bool     `name:"allow-write" help:"Expose write tools. Write tools must also match --allow-tool when that flag is set."`
	AllowGmailSend   bool     `name:"allow-gmail-send" help:"Allow Gmail sending in addition to write authorization and tool selection"`
	AllowGmailDelete bool     `name:"allow-gmail-delete" help:"Allow permanent Gmail deletion in addition to write authorization and tool selection; execution also requires --force"`
	ListTools        bool     `name:"list-tools" help:"Print enabled MCP tools as JSON and exit"`
	TimeoutSeconds   int      `name:"timeout-seconds" help:"Per-tool subprocess timeout" default:"60"`
	MaxOutputBytes   int      `name:"max-output-bytes" help:"Max stdout/stderr bytes captured per tool call" default:"102400"`
}

type mcpToolRisk string

type mcpToolCapability string

const (
	mcpRiskRead              mcpToolRisk       = "read"
	mcpRiskWrite             mcpToolRisk       = "write"
	mcpCapabilityGmailSend   mcpToolCapability = "gmail_send"
	mcpCapabilityGmailDelete mcpToolCapability = "gmail_delete"
)

type mcpToolSpec struct {
	Name        string
	Service     string
	Risk        mcpToolRisk
	Capability  mcpToolCapability
	Description string
	Options     []mcp.ToolOption
	BuildArgs   func(mcp.CallToolRequest) ([]string, error)
	// Direct, when set, executes the tool in process instead of exec-ing a
	// child gog with argv. Used for tools whose arguments carry bulk bytes.
	Direct func(runCtx context.Context, req mcp.CallToolRequest, flags *RootFlags, timeout time.Duration) (*mcp.CallToolResult, error)
	// OutputBytes, when set, raises the per-call stdout capture limit above the
	// server-wide --max-output-bytes for tools whose typed arguments bound a
	// larger payload (for example an inline attachment's max_bytes).
	OutputBytes func(mcp.CallToolRequest) int
	// FailOnTruncation discards truncated stdout and fails the call instead of
	// returning a partial payload. Binary payloads must never be cut silently.
	FailOnTruncation bool
}

type mcpCommandResult struct {
	Tool       string `json:"tool"`
	Service    string `json:"service"`
	Risk       string `json:"risk"`
	Capability string `json:"capability,omitempty"`
	ExitCode   int    `json:"exit_code"`
	Stdout     any    `json:"stdout,omitempty"`
	Stderr     string `json:"stderr,omitempty"`
	Truncated  bool   `json:"truncated,omitempty"`
}

func (c *McpCmd) Run(ctx context.Context, flags *RootFlags) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	if c.TimeoutSeconds <= 0 {
		return usage("--timeout-seconds must be greater than zero")
	}
	if c.MaxOutputBytes <= 0 {
		return usage("--max-output-bytes must be greater than zero")
	}

	tools, resolvedAccount, err := mcpEnabledToolsForRun(ctx, *c, flags)
	if err != nil {
		return err
	}
	if resolvedAccount != "" && flags != nil {
		flags.Account = resolvedAccount
	}
	if len(tools) == 0 {
		return usage("no MCP tools enabled")
	}
	if c.ListTools {
		return mcpPrintTools(stdoutWriter(ctx), tools)
	}

	baseArgs := mcpParentRootArgs(flags)
	safetySuffix := mcpParentSafetyArgs(flags)
	timeout := time.Duration(c.TimeoutSeconds) * time.Second
	maxOutputBytes := c.MaxOutputBytes

	s := newMCPServer()
	for _, spec := range tools {
		tool := spec
		if tool.Direct != nil {
			s.AddTool(newMCPTool(tool), func(reqCtx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				// Keep server-global values but propagate per-call
				// cancellation: when the client goes away, the mutation
				// must stop instead of finishing after the bridge already
				// recorded an ambiguous outcome.
				callCtx, cancel := context.WithCancel(ctx)
				stop := context.AfterFunc(reqCtx, cancel)
				defer stop()
				defer cancel()
				return tool.Direct(callCtx, req, flags, timeout)
			})
			continue
		}
		s.AddTool(newMCPTool(tool), func(reqCtx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			childCommandArgs, buildErr := tool.BuildArgs(req)
			if buildErr != nil {
				result := mcp.NewToolResultError(buildErr.Error())
				result.IsError = true
				return result, nil
			}
			return mcpRunGogTool(reqCtx, mcpRunOptions{
				self:           self,
				tool:           tool,
				baseArgs:       baseArgs,
				commandArgs:    childCommandArgs,
				safetySuffix:   safetySuffix,
				timeout:        timeout,
				maxOutputBytes: mcpToolOutputLimit(tool, req, maxOutputBytes),
				accessToken:    directAccessToken(flags),
				force:          flags != nil && flags.Force,
			}), nil
		})
	}
	return server.ServeStdio(s)
}

func newMCPServer() *server.MCPServer {
	return server.NewMCPServer(
		"gog",
		VersionString(),
		server.WithToolCapabilities(false),
		server.WithInputSchemaValidation(),
	)
}

func newMCPTool(tool mcpToolSpec) mcp.Tool {
	opts := append([]mcp.ToolOption{
		mcp.WithDescription(tool.Description),
		mcp.WithReadOnlyHintAnnotation(tool.Risk == mcpRiskRead),
		mcp.WithDestructiveHintAnnotation(tool.Risk == mcpRiskWrite),
		mcp.WithIdempotentHintAnnotation(tool.Risk == mcpRiskRead),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithSchemaAdditionalProperties(false),
	}, tool.Options...)
	return mcp.NewTool(tool.Name, opts...)
}

type mcpRunOptions struct {
	self           string
	tool           mcpToolSpec
	baseArgs       []string
	commandArgs    []string
	safetySuffix   []string
	timeout        time.Duration
	maxOutputBytes int
	accessToken    string
	force          bool
}

func mcpRunGogTool(reqCtx context.Context, opts mcpRunOptions) *mcp.CallToolResult {
	ctx, cancel := context.WithTimeout(reqCtx, opts.timeout)
	defer cancel()

	args := make([]string, 0, len(opts.baseArgs)+len(opts.commandArgs)+len(opts.safetySuffix))
	args = append(args, opts.baseArgs...)
	args = append(args, opts.safetySuffix...)
	// Only the server operator can authorize non-interactive deletion.
	if opts.force && opts.tool.Capability == mcpCapabilityGmailDelete {
		args = append(args, "--force")
	}
	args = append(args, opts.commandArgs...)

	//nolint:gosec // argv comes from typed tool schemas, not model-supplied shell text.
	cmd := exec.CommandContext(ctx, opts.self, args...)
	if strings.TrimSpace(opts.accessToken) != "" {
		cmd.Env = append(os.Environ(), "GOG_ACCESS_TOKEN="+opts.accessToken)
	}
	stdoutBuf := newMCPLimitedBuffer(opts.maxOutputBytes)
	stderrBuf := newMCPLimitedBuffer(opts.maxOutputBytes)
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		exitCode = 1
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		exitCode = 124
	}

	result := mcpCommandResult{
		Tool:       opts.tool.Name,
		Service:    opts.tool.Service,
		Risk:       string(opts.tool.Risk),
		Capability: string(opts.tool.Capability),
		ExitCode:   exitCode,
		Stdout:     parseMCPStdout(stdoutBuf.String()),
		Stderr:     stderrBuf.String(),
	}
	if opts.tool.Name == "calendar_events" && containsMCPArg(opts.commandArgs, "--all-pages") && exitCode == 0 {
		if err := validateCompleteCalendarEvents(result.Stdout, opts.commandArgs, stdoutBuf.truncated); err != nil {
			result.Stdout = nil // Never return an incomplete set as successful duplicate-check data.
			result.ExitCode = 1
			result.Stderr = err.Error()
			exitCode = 1
		}
	}
	if stdoutBuf.truncated {
		result.Truncated = true
		if opts.tool.FailOnTruncation {
			result.Stdout = nil // Never return a partial binary payload.
			result.ExitCode = 1
			result.Stderr = fmt.Sprintf("tool output exceeded %d bytes and was discarded; no partial content is returned", opts.maxOutputBytes)
			exitCode = 1
		}
	}
	callResult := mcp.NewToolResultStructuredOnly(result)
	if exitCode != 0 {
		callResult.IsError = true
	}
	return callResult
}

// mcpToolOutputLimit returns the stdout capture limit for one call: the
// server-wide limit, raised to the tool's typed payload bound when larger.
func mcpToolOutputLimit(tool mcpToolSpec, req mcp.CallToolRequest, serverLimit int) int {
	if tool.OutputBytes == nil {
		return serverLimit
	}
	if limit := tool.OutputBytes(req); limit > serverLimit {
		return limit
	}
	return serverLimit
}

func containsMCPArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func validateCompleteCalendarEvents(stdout any, args []string, truncated bool) error {
	if truncated {
		return fmt.Errorf("calendar events output exceeds configured byte limit")
	}
	limit := 10
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--max" {
			limit, _ = strconv.Atoi(args[i+1]) // BuildArgs validates and bounds max.
			break
		}
	}
	data, ok := stdout.(map[string]any)
	if !ok {
		return fmt.Errorf("calendar events returned invalid JSON")
	}
	events, ok := data["events"].([]any)
	if !ok {
		return fmt.Errorf("calendar events response has no event list")
	}
	if len(events) > limit {
		return fmt.Errorf("calendar events exceed max %d; narrow the time window", limit)
	}
	if token, _ := data["nextPageToken"].(string); token != "" {
		return fmt.Errorf("calendar events response has an unread page")
	}
	if tokens, ok := data["nextPageTokens"].([]any); ok && len(tokens) > 0 {
		return fmt.Errorf("calendar events response has unread calendar pages")
	}
	return nil
}

func parseMCPStdout(s string) any {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return nil
	}
	var v any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&v); err == nil {
		return v
	}
	return s
}

func mcpParentRootArgs(flags *RootFlags) []string {
	args := []string{"--json", "--wrap-untrusted", "--no-input", "--color=never"}
	if flags == nil {
		return args
	}
	if s := strings.TrimSpace(flags.Home); s != "" {
		args = append(args, "--home", s)
	}
	if s := strings.TrimSpace(flags.Account); s != "" {
		args = append(args, "--account", s)
	}
	if s := strings.TrimSpace(flags.Client); s != "" {
		args = append(args, "--client", s)
	}
	if s := strings.TrimSpace(flags.QuotaProject); s != "" {
		args = append(args, "--quota-project", s)
	}
	if flags.ResultsOnly {
		args = append(args, "--results-only")
	}
	if s := strings.TrimSpace(flags.Select); s != "" {
		args = append(args, "--select", s)
	}
	if flags.DryRun {
		args = append(args, "--dry-run")
	}
	return args
}

func mcpParentSafetyArgs(flags *RootFlags) []string {
	if flags == nil {
		return nil
	}
	var out []string
	if flags.GmailNoSend {
		out = append(out, "--gmail-no-send")
	}
	if flags.ReadOnly {
		out = append(out, "--readonly")
	}
	if s := strings.TrimSpace(flags.EnableCommands); s != "" {
		out = append(out, "--enable-commands="+s)
	}
	if s := strings.TrimSpace(flags.EnableCommandsExact); s != "" {
		out = append(out, "--enable-commands-exact="+s)
	}
	if s := strings.TrimSpace(flags.DisableCommands); s != "" {
		out = append(out, "--disable-commands="+s)
	}
	return out
}

func splitCommaValues(values []string) []string {
	var out []string
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func mcpToolAllowed(tool mcpToolSpec, allow []string) bool {
	for _, pattern := range allow {
		switch pattern {
		case "*", literalAll, string(tool.Risk), tool.Name, tool.Service:
			return true
		}
		if strings.HasSuffix(pattern, ".*") && strings.TrimSuffix(pattern, ".*") == tool.Service {
			return true
		}
	}
	return false
}

func mcpPrintTools(output io.Writer, tools []mcpToolSpec) error {
	items := make([]map[string]string, 0, len(tools))
	for _, tool := range tools {
		item := map[string]string{
			"name":        tool.Name,
			"service":     tool.Service,
			"risk":        string(tool.Risk),
			"description": tool.Description,
		}
		if tool.Capability != "" {
			item["capability"] = string(tool.Capability)
		}
		items = append(items, item)
	}
	enc := json.NewEncoder(output)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"tools": items})
}

func requireMCPString(req mcp.CallToolRequest, key string) (string, error) {
	value, err := req.RequireString(key)
	if err != nil {
		return "", err
	}
	if value = strings.TrimSpace(value); value == "" {
		return "", fmt.Errorf("empty %s", key)
	}
	return value, nil
}

func clampMCPInt(value, minValue, maxValue int) int {
	if value < minValue {
		return minValue
	}
	if maxValue > 0 && value > maxValue {
		return maxValue
	}
	return value
}

type mcpLimitedBuffer struct {
	buf       bytes.Buffer
	maxBytes  int
	truncated bool
}

func newMCPLimitedBuffer(maxBytes int) mcpLimitedBuffer {
	return mcpLimitedBuffer{maxBytes: maxBytes}
}

func (b *mcpLimitedBuffer) Write(p []byte) (int, error) {
	if b.maxBytes <= 0 {
		b.truncated = true
		return len(p), nil
	}
	remaining := b.maxBytes - b.buf.Len()
	if remaining <= 0 {
		b.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = b.buf.Write(p[:remaining])
		b.truncated = true
		return len(p), nil
	}
	_, _ = b.buf.Write(p)
	return len(p), nil
}

func (b *mcpLimitedBuffer) String() string {
	raw := b.buf.Bytes()
	for len(raw) > 0 && !utf8.Valid(raw) {
		raw = raw[:len(raw)-1]
	}
	out := string(raw)
	if !b.truncated {
		return out
	}
	return out + "\n... [output truncated]"
}
