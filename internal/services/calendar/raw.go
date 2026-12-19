package calendar

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	gcal "google.golang.org/api/calendar/v3"
	gapi "google.golang.org/api/googleapi"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

// Raw retains future provider fields and exact JSON numbers without decoding
// through the versioned Calendar SDK event struct. Formatting is a client concern.
func (s *Service) Raw(ctx context.Context, a core.Access, in EventInput) (map[string]json.RawMessage, error) {
	if err := in.Validate(); err != nil {
		return nil, err
	}

	c, err := s.client(ctx, a.Account, false)
	if err != nil {
		return nil, err
	}

	id, err := s.resolve(ctx, c, a.Account, in.CalendarID)
	if err != nil {
		return nil, err
	}

	client, err := s.Accounts.Client(a.Account, gcal.CalendarReadonlyScope)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	base := s.Endpoint
	if base == "" {
		base = "https://www.googleapis.com/calendar/v3/"
	}

	endpoint := strings.TrimRight(base, "/") + "/calendars/" + url.PathEscape(id) + "/events/" + url.PathEscape(in.EventID)
	if in.Timezone != "" {
		endpoint += "?" + url.Values{"timeZone": {in.Timezone}}.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}
	defer resp.Body.Close()
	// Bound provider error bodies as well as successful responses.
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, 32<<20+1), resp.Body}
	if err = gapi.CheckResponse(resp); err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	if len(body) > 32<<20 {
		return nil, core.E("result_too_large", 413, "raw event exceeds response limit")
	}

	var result map[string]json.RawMessage
	if err = strictjson.Decode(body, &result); err != nil || result == nil {
		return nil, core.E("provider_error", 502, "invalid raw event response")
	}

	return result, nil
}
