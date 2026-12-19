package gmail

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "google.golang.org/api/gmail/v1"
	"google.golang.org/api/pubsub/v1"
)

func TestWatchHookPersistenceHistoryFilteringSecretsAndFailure(t *testing.T) {
	var deliveries atomic.Int32
	var reject atomic.Bool
	var payload WatchHookPayload

	hook := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deliveries.Add(1)

		if r.Header.Get("Authorization") != "Bearer hook-secret" {
			t.Error("wrong hook authorization")
		}

		payload = WatchHookPayload{}
		if e := json.NewDecoder(r.Body).Decode(&payload); e != nil {
			t.Error(e)
		}

		if reject.Load() {
			w.WriteHeader(503)
			return
		}

		w.WriteHeader(204)
	}))
	defer hook.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case strings.HasSuffix(r.URL.Path, "/labels"):
			json.NewEncoder(w).Encode(&api.ListLabelsResponse{Labels: []*api.Label{{Id: "Label_1", Name: "Inbox Projects"}}})
		case strings.HasSuffix(r.URL.Path, "/watch"):
			var req api.WatchRequest
			json.NewDecoder(r.Body).Decode(&req)

			if len(req.LabelIds) != 1 || req.LabelIds[0] != "Label_1" {
				t.Error(req)
			}

			json.NewEncoder(w).Encode(&api.WatchResponse{HistoryId: 123, Expiration: time.Now().Add(time.Hour).UnixMilli()})
		case strings.HasSuffix(r.URL.Path, ":pull"):
			data := base64.StdEncoding.EncodeToString([]byte(`{"emailAddress":"sender@example.test","historyId":456}`))
			json.NewEncoder(w).Encode(&pubsub.PullResponse{ReceivedMessages: []*pubsub.ReceivedMessage{{AckId: "ack", Message: &pubsub.PubsubMessage{MessageId: "notice", Data: data}}}})
		case strings.HasSuffix(r.URL.Path, "/history"):
			if r.URL.Query().Get("startHistoryId") != "123" || strings.Join(r.URL.Query()["historyTypes"], ",") != "messageAdded,messageDeleted" {
				t.Error(r.URL)
			}

			json.NewEncoder(w).Encode(&api.ListHistoryResponse{HistoryId: 456, History: []*api.History{{MessagesAdded: []*api.HistoryMessageAdded{{Message: &api.Message{Id: "normal"}}, {Message: &api.Message{Id: "spam"}}}, MessagesDeleted: []*api.HistoryMessageDeleted{{Message: &api.Message{Id: "gone"}}}}}})
		case strings.Contains(r.URL.Path, "/messages/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]

			labels := []string{"INBOX"}
			if id == "spam" {
				labels = []string{"SPAM"}
			}

			json.NewEncoder(w).Encode(&api.Message{Id: id, InternalDate: 1700000000000, LabelIds: labels, Payload: &api.MessagePart{MimeType: "text/plain", Body: &api.MessagePartBody{Data: base64.RawURLEncoding.EncodeToString([]byte("Hello world"))}}})
		default:
			t.Errorf("unexpected request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	a := access()
	dir := t.TempDir()
	url, token, include, limit := hook.URL, "hook-secret", true, 5
	s := Service{Accounts: testProvider{client: srv.Client()}, Endpoint: srv.URL + "/", StateDirectory: dir, HookHTTPClient: hook.Client()}

	state, e := s.StartWatch(context.Background(), a, WatchInput{Topic: "projects/p/topics/t", Labels: []string{"Inbox Projects"}, WatchHookInput: WatchHookInput{HookURL: &url, HookToken: &token, IncludeBody: &include, MaxBytes: &limit}})
	if e != nil || state.Hook == nil || state.Hook.HookToken != nil {
		t.Fatal(state, e)
	}
	restarted := Service{Accounts: s.Accounts, Endpoint: s.Endpoint, StateDirectory: dir, HookHTTPClient: hook.Client()}

	state, e = restarted.WatchStatus(context.Background(), a, WatchStatusInput{ShowSecrets: true})
	if e != nil || state.Hook.HookToken == nil || *state.Hook.HookToken != token {
		t.Fatal(state, e)
	}
	other := a
	other.Principal.AgentID = "other"

	state, e = restarted.WatchStatus(context.Background(), other, WatchStatusInput{ShowSecrets: true})
	if e != nil || state.Hook.HookToken != nil || state.Hook.HookURL != nil {
		t.Fatal("cross-owner secret", state, e)
	}
	delay := int64(1)

	input := WatchPullInput{Subscription: "projects/p/subscriptions/s", HistoryTypes: []string{"messageAdded", "messageDeleted"}, Timezone: "UTC", FetchDelayMS: &delay}
	if _, e = restarted.PullWatch(context.Background(), other, input); e == nil || deliveries.Load() != 0 {
		t.Fatal("cross-owner delivery", e)
	}

	reject.Store(true)

	out, e := restarted.PullWatch(context.Background(), a, input)
	if e == nil || out.ReceiptID != "" {
		t.Fatal("failed hook received receipt", out, e)
	}

	state, _ = restarted.readWatch(a.Account)
	if state.HistoryID != 123 {
		t.Fatal("failed delivery advanced history", state)
	}

	reject.Store(false)

	out, e = restarted.PullWatch(context.Background(), a, input)
	if e != nil || out.ReceiptID == "" || len(out.Payloads) != 1 || len(payload.Messages) != 1 || payload.Messages[0].Body != "Hello" || !payload.Messages[0].BodyTruncated || !strings.HasSuffix(payload.Messages[0].Date, "Z") || strings.Join(payload.DeletedMessageIDs, ",") != "gone" {
		t.Fatal(out, payload, e)
	}

	state, _ = restarted.readWatch(a.Account)
	if state.HistoryID != 456 {
		t.Fatal(state)
	}
	// Renewal retains the owned hook configuration and resets to the provider's new watch cursor.
	if _, e = restarted.RenewWatch(context.Background(), a, RenewWatchInput{}); e != nil {
		t.Fatal(e)
	}
	empty := []string{}
	noBody := false
	input.ExcludeLabels = &empty
	input.IncludeBody = &noBody
	input.SaveHook = true
	input.Local = true

	out, e = restarted.PullWatch(context.Background(), a, input)
	if e != nil || len(payload.Messages) != 2 || payload.Messages[0].Body != "" {
		t.Fatal(out, payload, e)
	}

	state, _ = restarted.readWatch(a.Account)
	if state.Hook.IncludeBody == nil || *state.Hook.IncludeBody {
		t.Fatal("explicit false not persisted")
	}
}

func TestWatchHookValidationAndRedirectSafety(t *testing.T) {
	bad := "http://example.test/hook"
	if e := (WatchInput{Topic: "projects/p/topics/t", WatchHookInput: WatchHookInput{HookURL: &bad}}).Validate(); e == nil {
		t.Fatal("accepted insecure hook")
	}
	var destination atomic.Int32

	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { destination.Add(1) }))
	defer target.Close()

	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()
	s := Service{HookHTTPClient: source.Client()}

	url := source.URL
	if e := s.deliverWatch(context.Background(), &WatchHook{WatchHookInput: WatchHookInput{HookURL: &url}}, WatchHookPayload{}); e == nil || destination.Load() != 0 {
		t.Fatal("redirect followed", e)
	}
}
