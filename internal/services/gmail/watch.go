package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	api "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/strictjson"
)

type WatchInput struct {
	WatchHookInput
	registry.MutationInput
	Topic   string   `json:"topic"`
	Labels  []string `json:"labels,omitempty"`
	Exclude bool     `json:"exclude,omitempty"`
	TTLMS   int64    `json:"ttl_ms,omitempty"`
}

func (in WatchInput) Validate() error {
	if e := in.WatchHookInput.Validate(); e != nil {
		return e
	}

	parts := strings.Split(in.Topic, "/")
	if len(parts) != 4 || parts[0] != "projects" || parts[1] == "" || parts[2] != "topics" || parts[3] == "" {
		return invalid("topic must be a Google Pub/Sub topic resource")
	}

	if in.TTLMS < 0 || in.TTLMS > 7*24*60*60*1000 {
		return invalid("ttl_ms must be between 0 and seven days")
	}

	return nil
}

type RenewWatchInput struct {
	registry.MutationInput
	TTLMS int64 `json:"ttl_ms,omitempty"`
}

func (in RenewWatchInput) Validate() error {
	if in.TTLMS < 0 || in.TTLMS > 7*24*60*60*1000 {
		return invalid("ttl_ms must be between 0 and seven days")
	}

	return nil
}

type WatchState struct {
	Hook         *WatchHook `json:"hook,omitempty"`
	Active       bool       `json:"active"`
	Topic        string     `json:"topic,omitempty"`
	Labels       []string   `json:"labels,omitempty"`
	Exclude      bool       `json:"exclude,omitempty"`
	HistoryID    uint64     `json:"history_id,omitempty"`
	ExpirationMS int64      `json:"expiration_ms,omitempty"`
	RenewAfterMS int64      `json:"renew_after_ms,omitempty"`
	TTLMS        int64      `json:"ttl_ms,omitempty"`
}

func (s *Service) watchPath(a core.Account) (string, error) {
	if s.StateDirectory == "" || !filepath.IsAbs(s.StateDirectory) {
		return "", core.E("unavailable", 503, "Gmail watch state directory is not configured")
	}

	return filepath.Join(s.StateDirectory, "watch-"+sha256Hex([]byte(a.Subject))+".json"), nil
}

func (s *Service) readWatch(a core.Account) (WatchState, error) {
	path, e := s.watchPath(a)
	if e != nil {
		return WatchState{}, e
	}

	data, e := os.ReadFile(path) //nolint:gosec // path is built by watchPath inside the configured state directory
	if errors.Is(e, os.ErrNotExist) {
		return WatchState{}, nil
	}

	if e != nil {
		return WatchState{}, fmt.Errorf("%w", e)
	}

	var state WatchState
	if len(data) > 1<<20 || strictjson.Decode(data, &state) != nil {
		return WatchState{}, core.E("unavailable", 503, "Gmail watch state is damaged")
	}

	return state, nil
}

func (s *Service) writeWatch(a core.Account, state WatchState) error {
	path, e := s.watchPath(a)
	if e != nil {
		return e
	}

	if e = os.MkdirAll(s.StateDirectory, 0o700); e != nil {
		return fmt.Errorf("%w", e)
	}

	data, e := json.Marshal(state)
	if e != nil {
		return fmt.Errorf("%w", e)
	}

	f, e := os.CreateTemp(s.StateDirectory, ".watch-*")
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	defer os.Remove(f.Name())

	if _, e = f.Write(data); e != nil {
		_ = f.Close()
		return fmt.Errorf("%w", e)
	}

	if e = f.Sync(); e != nil {
		_ = f.Close()
		return fmt.Errorf("%w", e)
	}

	if e = f.Close(); e != nil {
		return fmt.Errorf("%w", e)
	}

	if e = os.Rename(f.Name(), path); e != nil {
		return fmt.Errorf("%w", e)
	}

	dir, e := os.Open(s.StateDirectory)
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	defer dir.Close()

	return wrapErr(dir.Sync())
}

func (s *Service) watch(ctx context.Context, a core.Access, in WatchInput) (WatchState, error) {
	if e := in.Validate(); e != nil {
		return WatchState{}, core.BeforeEffect(e)
	}

	hook, e := resolveWatchHook(nil, in.WatchHookInput, a)
	if e != nil {
		return WatchState{}, core.BeforeEffect(e)
	}

	if _, watchPathErr := s.watchPath(a.Account); watchPathErr != nil {
		return WatchState{}, watchPathErr
	}

	c, e := s.client(ctx, a.Account, api.GmailModifyScope)
	if e != nil {
		return WatchState{}, e
	}

	if len(in.Labels) > 0 {
		in.Labels, e = resolveLabels(ctx, c, in.Labels)
		if e != nil {
			return WatchState{}, core.BeforeEffect(e)
		}
	}

	action := "include"
	if in.Exclude {
		action = "exclude"
	}

	r, e := c.Users.Watch("me", &api.WatchRequest{TopicName: in.Topic, LabelIds: in.Labels, LabelFilterBehavior: action}).Context(ctx).Do()
	if e != nil {
		return WatchState{}, fmt.Errorf("%w", e)
	}
	state := WatchState{Hook: hook, Active: true, Topic: in.Topic, Labels: in.Labels, Exclude: in.Exclude, HistoryID: r.HistoryId, ExpirationMS: r.Expiration, TTLMS: in.TTLMS}

	ttl := in.TTLMS
	if ttl == 0 {
		ttl = 24 * 60 * 60 * 1000
	}

	state.RenewAfterMS = min(time.Now().UnixMilli()+ttl, r.Expiration)
	if e = s.writeWatch(a.Account, state); e != nil {
		return WatchState{}, e
	}

	return redactWatch(state, a, false), nil
}

func (s *Service) StartWatch(ctx context.Context, a core.Access, in WatchInput) (WatchState, error) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	return s.watch(ctx, a, in)
}

func (s *Service) RenewWatch(ctx context.Context, a core.Access, in RenewWatchInput) (WatchState, error) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	state, e := s.readWatch(a.Account)
	if e != nil {
		return state, e
	}

	if state.Topic == "" {
		return state, core.E("not_found", 404, "no watch registration to renew")
	}

	ttl := in.TTLMS
	if ttl == 0 {
		ttl = state.TTLMS
	}
	hook := WatchHookInput{}

	if state.Hook != nil {
		if !watchHookOwner(state.Hook, a) {
			return WatchState{}, core.BeforeEffect(core.E("permission_denied", 403, "watch hook belongs to another principal"))
		}
		hook = state.Hook.WatchHookInput
	}

	return s.watch(ctx, a, WatchInput{WatchHookInput: hook, Topic: state.Topic, Labels: state.Labels, Exclude: state.Exclude, TTLMS: ttl})
}

func (s *Service) WatchStatus(ctx context.Context, a core.Access, in WatchStatusInput) (WatchState, error) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()
	state, e := s.readWatch(a.Account)

	return redactWatch(state, a, in.ShowSecrets), e
}

func (s *Service) StopWatch(ctx context.Context, a core.Access, in registry.MutationInput) (map[string]bool, error) {
	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	if _, e := s.watchPath(a.Account); e != nil {
		return nil, e
	}

	c, e := s.client(ctx, a.Account, api.GmailModifyScope)
	if e != nil {
		return nil, e
	}

	if e = c.Users.Stop("me").Context(ctx).Do(); e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	if e = s.writeWatch(a.Account, WatchState{}); e != nil {
		return nil, e
	}

	return map[string]bool{"stopped": true}, nil
}

// Pull is bounded and returns notifications directly, with optional owned hook
// delivery. Acknowledgement remains a separate receipt-bound operation.
type WatchPullInput struct {
	WatchHookInput
	SaveHook      bool      `json:"save_hook,omitempty"`
	FetchDelayMS  *int64    `json:"fetch_delay_ms,omitempty"`
	HistoryTypes  []string  `json:"history_types,omitempty"`
	ExcludeLabels *[]string `json:"exclude_labels,omitempty"`
	Timezone      string    `json:"timezone,omitempty"`
	Local         bool      `json:"local,omitempty"`
	registry.MutationInput
	Subscription string `json:"subscription"`
	Max          int64  `json:"max,omitempty"`
	TimeoutMS    int64  `json:"timeout_ms,omitempty"`
}

func (in WatchPullInput) Validate() error {
	if e := in.WatchHookInput.Validate(); e != nil {
		return e
	}

	if in.FetchDelayMS != nil && (*in.FetchDelayMS < 0 || *in.FetchDelayMS > 30000) {
		return invalid("fetch_delay_ms must be 0 through 30000")
	}

	if _, e := searchLocation(in.Timezone, in.Local); e != nil {
		return e
	}

	if e := (HistoryInput{Since: "1", Types: in.HistoryTypes}).Validate(); e != nil {
		return e
	}

	parts := strings.Split(in.Subscription, "/")
	if len(parts) != 4 || parts[0] != "projects" || parts[1] == "" || parts[2] != "subscriptions" || parts[3] == "" {
		return invalid("subscription must be projects/PROJECT/subscriptions/NAME")
	}

	if in.Max < 0 || in.Max > 100 {
		return invalid("max must be 1 through 100")
	}

	if in.TimeoutMS < 0 || in.TimeoutMS > 30000 {
		return invalid("timeout_ms must not exceed 30000")
	}

	return nil
}

type WatchNotification struct {
	MessageID string `json:"message_id"`
	HistoryID uint64 `json:"history_id"`
}
type WatchPullResult struct {
	Notifications []WatchNotification `json:"notifications"`
	Acknowledged  bool                `json:"acknowledged"`
	ReceiptID     string              `json:"receipt_id,omitempty"`
	Payloads      []WatchHookPayload  `json:"payloads,omitempty"`
}

func (s *Service) pubsub(ctx context.Context, a core.Account) (*pubsub.Service, error) {
	c, e := s.Accounts.Client(a, pubsub.PubsubScope)
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}

	options := []option.ClientOption{option.WithHTTPClient(c)}
	if s.Endpoint != "" {
		options = append(options, option.WithEndpoint(s.Endpoint))
	}

	return wrapResult(pubsub.NewService(ctx, options...))
}

func (s *Service) PullWatch(ctx context.Context, a core.Access, in WatchPullInput) (WatchPullResult, error) {
	out := WatchPullResult{Notifications: []WatchNotification{}}
	if e := in.Validate(); e != nil {
		return out, core.BeforeEffect(e)
	}

	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	state, e := s.readWatch(a.Account)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	hook, e := resolveWatchHook(state.Hook, in.WatchHookInput, a)
	if e != nil {
		return out, core.BeforeEffect(e)
	}

	if in.SaveHook {
		state.Hook = hook
		if e = s.writeWatch(a.Account, state); e != nil {
			return out, core.BeforeEffect(e)
		}
	}

	if _, watchPathErr := s.watchPath(a.Account); watchPathErr != nil {
		return out, watchPathErr
	}
	ackIDs := []string{}

	c, e := s.pubsub(ctx, a.Account)
	if e != nil {
		return out, e
	}

	limit := in.Max
	if limit == 0 {
		limit = 20
	}

	timeout := in.TimeoutMS
	if timeout == 0 {
		timeout = 10000
	}

	ctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Millisecond)
	defer cancel()

	p, e := c.Projects.Subscriptions.Pull(in.Subscription, &pubsub.PullRequest{MaxMessages: limit}).Context(ctx).Do()
	if e != nil {
		return out, fmt.Errorf("%w", e)
	}

	for _, received := range p.ReceivedMessages {
		if received.Message == nil {
			continue
		}

		data, decodeStringErr := base64.StdEncoding.DecodeString(received.Message.Data)
		if decodeStringErr != nil {
			return out, core.E("provider_error", 502, "invalid Gmail notification encoding")
		}

		var notification struct {
			EmailAddress string `json:"emailAddress"`
			HistoryID    uint64 `json:"historyId"`
		}
		if strictjson.Decode(data, &notification) != nil || notification.HistoryID == 0 || !strings.EqualFold(notification.EmailAddress, a.Account.Selector) {
			return out, core.E("permission_denied", 403, "subscription contains another account's notification")
		}
		out.Notifications = append(out.Notifications, WatchNotification{MessageID: received.Message.MessageId, HistoryID: notification.HistoryID})
		ackIDs = append(ackIDs, received.AckId)
	}

	if hook != nil && len(out.Notifications) > 0 {
		payload, expandWatchErr := s.expandWatch(ctx, a, state, in, hook)
		if expandWatchErr != nil {
			return out, expandWatchErr
		}

		if len(payload.Messages) > 0 || len(payload.DeletedMessageIDs) > 0 {
			if expandWatchErr = s.deliverWatch(ctx, hook, payload); expandWatchErr != nil {
				return out, expandWatchErr
			}
		}
		out.Payloads = append(out.Payloads, payload)

		state.HistoryID = payload.HistoryID
		if expandWatchErr = s.writeWatch(a.Account, state); expandWatchErr != nil {
			return out, expandWatchErr
		}
	}

	if len(ackIDs) > 0 {
		receipt := watchReceipt{ID: uuid.NewString(), Subscription: in.Subscription, AckIDs: ackIDs, Owner: a.Principal, Subject: a.Account.Subject, ExpiresAt: time.Now().Add(10 * time.Minute).Unix()}
		if e = s.saveReceipt(receipt); e != nil {
			return out, e
		}
		out.ReceiptID = receipt.ID
	}

	return out, nil
}

type watchReceipt struct {
	ID           string         `json:"id"`
	Subscription string         `json:"subscription"`
	AckIDs       []string       `json:"ack_ids"`
	Owner        core.Principal `json:"owner"`
	Subject      string         `json:"subject"`
	ExpiresAt    int64          `json:"expires_at"`
	Acknowledged bool           `json:"acknowledged"`
}

func (s *Service) saveReceipt(receipt watchReceipt) error {
	s.receiptMu.Lock()
	defer s.receiptMu.Unlock()

	paths, e := filepath.Glob(filepath.Join(s.StateDirectory, "receipt-*.json"))
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	active := 0
	exists := false

	for _, path := range paths {
		data, err := os.ReadFile(path) //nolint:gosec // path comes from a glob inside the configured state directory
		if err != nil {
			return fmt.Errorf("%w", err)
		}

		var old watchReceipt
		if len(data) > 1<<20 || strictjson.Decode(data, &old) != nil || old.ExpiresAt <= time.Now().Unix() {
			if err = os.Remove(path); err != nil {
				return fmt.Errorf("%w", err)
			}

			continue
		}

		active++

		if old.ID == receipt.ID {
			exists = true
		}
	}

	if !exists && active >= 1000 {
		return core.E("quota_exceeded", 429, "too many unexpired Gmail watch receipts")
	}

	if mkdirAllErr := os.MkdirAll(s.StateDirectory, 0o700); mkdirAllErr != nil {
		return fmt.Errorf("%w", mkdirAllErr)
	}

	data, e := json.Marshal(receipt)
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	path := filepath.Join(s.StateDirectory, "receipt-"+receipt.ID+".json")

	f, e := os.CreateTemp(s.StateDirectory, ".receipt-*")
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	defer os.Remove(f.Name())

	if _, e = f.Write(data); e != nil {
		_ = f.Close()
		return fmt.Errorf("%w", e)
	}

	if e = f.Sync(); e != nil {
		_ = f.Close()
		return fmt.Errorf("%w", e)
	}

	if e = f.Close(); e != nil {
		return fmt.Errorf("%w", e)
	}

	if e = os.Rename(f.Name(), path); e != nil {
		return fmt.Errorf("%w", e)
	}

	dir, e := os.Open(s.StateDirectory)
	if e != nil {
		return fmt.Errorf("%w", e)
	}
	defer dir.Close()

	return wrapErr(dir.Sync())
}

type WatchAckInput struct {
	registry.MutationInput
	ReceiptID string `json:"receipt_id"`
}

func (in WatchAckInput) Validate() error {
	v, e := uuid.Parse(in.ReceiptID)
	if e != nil || v.String() != in.ReceiptID {
		return invalid("receipt_id must be a canonical UUID")
	}

	return nil
}

func (s *Service) AcknowledgeWatch(ctx context.Context, a core.Access, in WatchAckInput) (map[string]bool, error) {
	if e := in.Validate(); e != nil {
		return nil, e
	}

	if _, e := s.watchPath(a.Account); e != nil {
		return nil, e
	}

	s.watchMu.Lock()
	defer s.watchMu.Unlock()

	data, e := os.ReadFile(filepath.Join(s.StateDirectory, "receipt-"+in.ReceiptID+".json"))
	if e != nil {
		return nil, core.E("not_found", 404, "watch receipt not found")
	}

	var receipt watchReceipt
	if len(data) > 1<<20 || strictjson.Decode(data, &receipt) != nil || receipt.Owner.OwnerID() != a.Principal.OwnerID() || receipt.Owner.OwnerScope() != a.Principal.OwnerScope() || receipt.Subject != a.Account.Subject {
		return nil, core.E("not_found", 404, "watch receipt not found")
	}

	if receipt.ExpiresAt <= time.Now().Unix() {
		return nil, core.E("transfer_expired", 410, "watch receipt expired; pull notifications again")
	}

	if receipt.Acknowledged {
		return map[string]bool{"acknowledged": true}, nil
	}

	c, e := s.pubsub(ctx, a.Account)
	if e != nil {
		return nil, e
	}

	_, e = c.Projects.Subscriptions.Acknowledge(receipt.Subscription, &pubsub.AcknowledgeRequest{AckIds: receipt.AckIDs}).Context(ctx).Do()
	if e != nil {
		return nil, fmt.Errorf("%w", e)
	}
	receipt.Acknowledged = true

	receipt.AckIDs = nil
	if e = s.saveReceipt(receipt); e != nil {
		return nil, e
	}

	return map[string]bool{"acknowledged": true}, nil
}
