package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/carlos-sarmiento/googs/internal/app"
)

const (
	defaultRemoteService = "gog"
	maxRemoteStdinBytes  = 1024 * 1024
	defaultRemoteTimeout = 30 * time.Minute
)

var remoteDomains = map[string]struct{}{
	"calendar": {},
	"contacts": {},
	"docs":     {},
	"drive":    {},
	"gmail":    {},
	"maps":     {},
	"photos":   {},
	"sheets":   {},
	"slides":   {},
	"youtube":  {},
}

var remoteLocalCommands = map[string]struct{}{
	"completion": {},
	"open":       {},
	"schema":     {},
	"time":       {},
	"version":    {},
}

type remoteRequest struct {
	Operation string   `json:"operation"`
	Account   string   `json:"account"`
	Argv      []string `json:"argv"`
	StdinB64  string   `json:"stdin_b64,omitempty"`
}

type remoteResponse struct {
	Operation string `json:"operation"`
	Account   string `json:"account"`
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
}

func isRemoteOperation(path string) bool {
	domain, _, _ := strings.Cut(path, ".")
	_, ok := remoteDomains[domain]
	return ok
}

func isRemoteLocalCommand(path string) bool {
	command, _, _ := strings.Cut(path, ".")
	_, ok := remoteLocalCommands[command]
	return ok
}

func runRemoteOperation(args []string, operation string, flags *RootFlags, runtimeIO app.IO) error {
	account := strings.TrimSpace(flags.Account)
	if account == "" || account == "auto" || strings.Contains(account, "@") {
		return usage("gog-remote requires --account to be a configured bridge alias")
	}
	stdin, err := readRemoteStdin(runtimeIO.In)
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	request := remoteRequest{Operation: operation, Account: account, Argv: args}
	if len(stdin) > 0 {
		request.StdinB64 = base64.StdEncoding.EncodeToString(stdin)
	}
	body, err := json.Marshal(request)
	if err != nil {
		return fmt.Errorf("encode remote request: %w", err)
	}
	response, err := callRemoteBridge(body)
	if err != nil {
		return err
	}
	if response.Stdout != "" {
		_, _ = io.WriteString(runtimeIO.Out, response.Stdout)
	}
	if response.Stderr != "" {
		_, _ = io.WriteString(runtimeIO.Err, response.Stderr)
	}
	if response.ExitCode != 0 {
		return &ExitError{Code: response.ExitCode, Err: errors.New("remote GOG command failed")}
	}
	return nil
}

func readRemoteStdin(input io.Reader) ([]byte, error) {
	if file, ok := input.(*os.File); ok {
		info, err := file.Stat()
		if err == nil && info.Mode()&os.ModeCharDevice != 0 {
			return nil, nil
		}
	}
	data, err := io.ReadAll(io.LimitReader(input, maxRemoteStdinBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRemoteStdinBytes {
		return nil, usage("stdin exceeds the 1 MiB remote limit")
	}
	return data, nil
}

func callRemoteBridge(body []byte) (*remoteResponse, error) {
	file, err := os.CreateTemp("", "gog-remote-request-*.json")
	if err != nil {
		return nil, errors.New("create remote request file failed")
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if err = file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, errors.New("secure remote request file failed")
	}
	if _, err = file.Write(body); err != nil {
		_ = file.Close()
		return nil, errors.New("write remote request file failed")
	}
	if err = file.Close(); err != nil {
		return nil, errors.New("close remote request file failed")
	}

	helper := envOrDefault("GOG_NEBARTVA_HTTP", "nebartva-http")
	service := envOrDefault("GOG_REMOTE_SERVICE", defaultRemoteService)
	endpoint := strings.TrimSpace(os.Getenv("GOG_REMOTE_URL"))
	if endpoint == "" {
		return nil, errors.New("set GOG_REMOTE_URL to the Googs CLI endpoint, for example https://googs.example.com/api/v1/cli/execute")
	}
	ctx, cancel := context.WithTimeout(context.Background(), defaultRemoteTimeout)
	defer cancel()
	// #nosec G204 -- the local agent runtime explicitly selects its Nebartva helper.
	command := exec.CommandContext(ctx, helper, //nolint:gosec // G702: the helper path is chosen by the local agent runtime via GOG_NEBARTVA_HTTP, as documented above.
		"--service", service,
		"--method", "POST",
		"--url", endpoint,
		"--body-file", name,
		"--content-type", "application/json",
	)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err = command.Run(); err != nil {
		message := strings.TrimSpace(stderr.String())
		if message == "" {
			message = "the signing helper exited without a diagnostic"
		}
		// The helper is invoked with the request file path; never leak it.
		message = strings.ReplaceAll(message, name, "<request-file>")
		return nil, fmt.Errorf("remote bridge request failed: %s", message)
	}
	var response remoteResponse
	if err = json.Unmarshal(stdout.Bytes(), &response); err != nil {
		return nil, fmt.Errorf("decode remote bridge response: %w", err)
	}
	return &response, nil
}

func envOrDefault(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}
