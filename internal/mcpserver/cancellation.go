package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/carlos-sarmiento/googs/internal/core"
)

var (
	errRequestIDRequired = errors.New("request ID required")
	errInvalidRequestID  = errors.New("invalid request ID")
)

func requestIdentity(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", errRequestIDRequired
	}

	var s string
	if raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return "s:" + s, nil
	}
	// MCP numeric request IDs are integers. Preserve exact precision and reject
	// null, booleans, aggregates, fractions, and exponent aliases.
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return "", errInvalidRequestID
	}

	return "n:" + strconv.FormatInt(n, 10), nil
}

func pendingKey(a core.Access, path, id string) string {
	encoded, _ := json.Marshal([]string{a.Principal.AgentID, a.Principal.RuntimeID, a.Principal.SessionFingerprint, path, id})
	return string(encoded)
}

func (s *Server) begin(ctx context.Context, a core.Access, path, id string) (context.Context, func(), error) {
	key := pendingKey(a, path, id)

	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()

	if _, exists := s.pending[key]; exists {
		return nil, nil, core.E("conflict", 409, "request ID is already active in this session")
	}
	ctx, cancel := context.WithCancel(ctx)
	s.pending[key] = cancel

	return ctx, func() { s.pendingMu.Lock(); delete(s.pending, key); s.pendingMu.Unlock(); cancel() }, nil
}

func (s *Server) cancelRequest(a core.Access, path, id string) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()

	if cancel := s.pending[pendingKey(a, path, id)]; cancel != nil {
		cancel()
	}
}
func notification(method string) bool { return strings.HasPrefix(method, "notifications/") }
