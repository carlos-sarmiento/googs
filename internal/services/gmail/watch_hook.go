package gmail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/gmailcontent"
	"github.com/carlos-sarmiento/googs/internal/gmailwatch"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

type WatchHookInput struct {
	HookURL     *string `json:"hook_url,omitempty"`
	HookToken   *string `json:"hook_token,omitempty"`
	IncludeBody *bool   `json:"include_body,omitempty"`
	MaxBytes    *int    `json:"max_bytes,omitempty"`
}

func (in WatchHookInput) Validate() error {
	if in.HookURL != nil && *in.HookURL != "" {
		u, e := url.Parse(*in.HookURL)
		if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return invalid("hook_url must be an HTTPS URL without credentials or fragment")
		}
	}

	if in.HookToken != nil && (len(*in.HookToken) > 8192 || strings.ContainsAny(*in.HookToken, "\r\n")) {
		return invalid("invalid hook token")
	}

	if in.MaxBytes != nil && (*in.MaxBytes < 1 || *in.MaxBytes > 1<<20) {
		return invalid("max_bytes must be 1 through 1048576")
	}

	return nil
}

type WatchHook struct {
	WatchHookInput
	Owner core.Principal `json:"owner"`
}

func (in WatchHookInput) hook(a core.Access) *WatchHook {
	if in.HookURL == nil || *in.HookURL == "" {
		return nil
	}

	return &WatchHook{WatchHookInput: in, Owner: a.Principal}
}

func watchHookOwner(h *WatchHook, a core.Access) bool {
	return h.Owner.OwnerID() == a.Principal.OwnerID() && h.Owner.OwnerScope() == a.Principal.OwnerScope()
}

func resolveWatchHook(old *WatchHook, in WatchHookInput, a core.Access) (*WatchHook, error) {
	if old != nil && !watchHookOwner(old, a) {
		return nil, core.E("permission_denied", 403, "watch hook belongs to another principal")
	}

	merged := WatchHookInput{}
	if old != nil {
		merged = old.WatchHookInput
	}

	if in.HookURL != nil {
		merged.HookURL = in.HookURL
	}

	if in.HookToken != nil {
		merged.HookToken = in.HookToken
	}

	if in.IncludeBody != nil {
		merged.IncludeBody = in.IncludeBody
	}

	if in.MaxBytes != nil {
		merged.MaxBytes = in.MaxBytes
	}

	if e := merged.Validate(); e != nil {
		return nil, e
	}

	if (merged.HookURL == nil || *merged.HookURL == "") && merged.HookToken != nil && *merged.HookToken != "" {
		return nil, invalid("hook_token requires hook_url")
	}

	return merged.hook(a), nil
}

type WatchStatusInput struct {
	registry.AccountInput
	ShowSecrets bool `json:"show_secrets,omitempty"`
}

func redactWatch(state WatchState, a core.Access, secrets bool) WatchState {
	if state.Hook != nil {
		hook := *state.Hook
		if !secrets || !watchHookOwner(&hook, a) {
			hook.HookToken = nil
		}

		if !watchHookOwner(&hook, a) {
			hook.HookURL = nil
		}
		hook.Owner = core.Principal{}
		state.Hook = &hook
	}

	return state
}

type WatchHookPayload struct {
	Source            string               `json:"source"`
	Account           string               `json:"account"`
	HistoryID         uint64               `json:"historyId,string"`
	Messages          []gmailwatch.Message `json:"messages"`
	DeletedMessageIDs []string             `json:"deletedMessageIds,omitempty"`
}

func (s *Service) expandWatch(ctx context.Context, a core.Access, state WatchState, in WatchPullInput, hook *WatchHook) (WatchHookPayload, error) {
	out := WatchHookPayload{Source: "gmail", Account: a.Account.Selector, Messages: []gmailwatch.Message{}}
	if state.HistoryID == 0 {
		return out, invalid("start a watch before delivering history")
	}

	delay := int64(3000)
	if in.FetchDelayMS != nil {
		delay = *in.FetchDelayMS
	}

	if delay > 0 {
		timer := time.NewTimer(time.Duration(delay) * time.Millisecond)
		defer timer.Stop()

		select {
		case <-ctx.Done():
			return out, wrapErr(ctx.Err())
		case <-timer.C:
		}
	}

	types := in.HistoryTypes
	if len(types) == 0 {
		types = []string{"messageAdded"}
	}

	history, e := s.History(ctx, a, HistoryInput{ListInput: ListInput{All: true, Max: 100}, Since: strconv.FormatUint(state.HistoryID, 10), Types: types})
	if e != nil {
		return out, e
	}
	out.HistoryID = history.HistoryID
	records := []gmailwatch.HistoryRecord{}

	for _, h := range history.Items {
		r := gmailwatch.HistoryRecord{}

		for _, v := range h.MessagesAdded {
			if v.Message != nil {
				r.Added = append(r.Added, v.Message.Id)
			}
		}

		for _, v := range h.MessagesDeleted {
			if v.Message != nil {
				r.Deleted = append(r.Deleted, v.Message.Id)
			}
		}

		for _, v := range h.LabelsAdded {
			if v.Message != nil {
				r.LabelsAdded = append(r.LabelsAdded, v.Message.Id)
			}
		}

		for _, v := range h.LabelsRemoved {
			if v.Message != nil {
				r.LabelsRemoved = append(r.LabelsRemoved, v.Message.Id)
			}
		}

		records = append(records, r)
	}
	ids := gmailwatch.CollectHistoryMessageIDs(records)

	out.DeletedMessageIDs = ids.DeletedIDs
	if len(ids.FetchIDs) > 100 {
		return out, core.E("limit_exceeded", 413, "watch history contains more than 100 messages; use history pagination before retrying")
	}

	exclude := []string{"SPAM", "TRASH"}
	if in.ExcludeLabels != nil {
		exclude = *in.ExcludeLabels
	}

	excluded := map[string]bool{}
	for _, id := range exclude {
		excluded[id] = true
	}

	limit := 20000
	if hook.MaxBytes != nil {
		limit = *hook.MaxBytes
	}
	location, _ := searchLocation(in.Timezone, in.Local)

	c, e := s.client(ctx, a.Account, api.GmailReadonlyScope)
	if e != nil {
		return out, e
	}

	for _, id := range ids.FetchIDs {
		m, e := c.Users.Messages.Get("me", id).Format(formatFull).Context(ctx).Do()
		if e != nil {
			return out, fmt.Errorf("%w", e)
		}
		skip := false

		for _, label := range m.LabelIds {
			if excluded[label] {
				skip = true
			}
		}

		if skip {
			continue
		}

		v := gmailwatch.Message{ID: m.Id, ThreadID: m.ThreadId, From: header(m.Payload, "From"), To: header(m.Payload, "To"), Subject: header(m.Payload, "Subject"), Snippet: m.Snippet, Labels: m.LabelIds}
		if m.InternalDate != 0 {
			v.Date = time.UnixMilli(m.InternalDate).In(location).Format(time.RFC3339)
		}

		if hook.IncludeBody != nil && *hook.IncludeBody {
			body := gmailcontent.FindPartBody(m.Payload, "text/plain")
			if len(body) > limit {
				body = body[:limit]
				for !utf8.ValidString(body) {
					body = body[:len(body)-1]
				}
				v.BodyTruncated = true
			}
			v.Body = body
		}

		out.Messages = append(out.Messages, v)
	}

	return out, nil
}

func (s *Service) deliverWatch(ctx context.Context, hook *WatchHook, payload WatchHookPayload) error {
	data, e := json.Marshal(payload)
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	if len(data) > 4<<20 {
		return core.E("limit_exceeded", 413, "watch payload exceeds 4 MiB")
	}

	req, e := http.NewRequestWithContext(ctx, http.MethodPost, *hook.HookURL, bytes.NewReader(data))
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	req.Header.Set("Content-Type", "application/json")

	if hook.HookToken != nil && *hook.HookToken != "" {
		req.Header.Set("Authorization", "Bearer "+*hook.HookToken)
	}

	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if s.HookHTTPClient != nil {
		client.Transport = s.HookHTTPClient.Transport
	}

	response, e := client.Do(req)
	if e != nil {
		return core.E("delivery_uncertain", 502, "hook delivery failed; history and receipt were not advanced")
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return core.E("delivery_uncertain", 502, "hook rejected delivery; history and receipt were not advanced")
	}

	return nil
}
