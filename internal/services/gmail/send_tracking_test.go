package gmail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/gmail/v1"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/tracking"
)

func TestTrackedSplitStagedSendRecipientIdentityAndFailure(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			a := access()
			store := newStore(t)
			body := stage(t, store, a, "gmail.send", []byte("<html><body>Hello</body></html>"))
			attachment := stage(t, store, a, "gmail.send", []byte{0, 255, 7})
			var raws [][]byte

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/messages/send") {
					t.Errorf("unexpected %s %s", r.Method, r.URL)
					w.WriteHeader(400)

					return
				}

				var m api.Message
				if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
					t.Error(e)
				}
				raw, _ := decode(m.Raw)

				raws = append(raws, raw)
				if fail && len(raws) == 2 {
					w.WriteHeader(503)
					return
				}

				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"sent-%d","threadId":"thread"}`, len(raws))
			}))
			defer srv.Close()
			key, _ := tracking.GenerateKey()
			s := Service{Accounts: testProvider{client: srv.Client()}, Transfers: store, Endpoint: srv.URL + "/", Tracking: map[string]TrackingConfig{a.Account.Alias: {WorkerURL: "https://tracking.example.test", Key: key, KeyVersion: 7}}}

			out, e := s.Send(context.Background(), a, ComposeInput{Track: true, TrackSplit: true, To: `Alice <alice@example.test>, ALICE@example.test`, CC: "Bob <bob@example.test>", BCC: "carol@example.test", Subject: "Tracked", BodyHTMLUploadID: body, UploadIDs: []string{attachment}})
			if fail {
				var before *core.BeforeEffectError
				if e == nil || errors.As(e, &before) || core.PublicError(e).Code != "partial_effect" || len(raws) != 2 {
					t.Fatalf("out=%v err=%v sends=%d", out, e, len(raws))
				}
			} else if e != nil || len(raws) != 3 {
				t.Fatalf("err=%v sends=%d", e, len(raws))
			}

			results, ok := out.([]TrackedSend)
			if !ok {
				t.Fatalf("%T", out)
			}

			for i, result := range results {
				payload, err := tracking.DecryptWithKeys(result.TrackingID, map[int]string{7: key})
				if err != nil {
					t.Fatal(err)
				}

				want := []string{"alice@example.test", "bob@example.test", "carol@example.test"}[i]
				if payload.Recipient != want || result.Message.ID == "" {
					t.Fatalf("%+v %+v", payload, result)
				}
			}

			for _, raw := range raws {
				atts, _, rich, headers, e := draftComponents(raw, false)
				if e != nil {
					t.Fatal(e)
				}

				if len(atts) != 1 || len(atts[0].Data) != 3 || atts[0].Data[1] != 255 || uploadHeaderValue(headers, "Cc") != "" || uploadHeaderValue(headers, "Bcc") != "" {
					t.Fatalf("headers=%v atts=%v", headers, atts)
				}

				if !strings.Contains(rich, "https://tracking.example.test/p/") || strings.Index(rich, "<img") > strings.Index(rich, "</body>") {
					t.Fatal(rich)
				}
			}

			for _, id := range []string{body, attachment} {
				m, _ := store.Status(t.Context(), id, a)
				if !fail && m.Status != "consumed" {
					t.Fatal(m)
				}

				if fail && m.Status == "ready" {
					t.Fatal("ambiguous upload released", m)
				}
			}
		})
	}
}

func TestTrackingValidationBeforeAnySend(t *testing.T) {
	key, _ := tracking.GenerateKey()
	a := access()
	s := Service{Tracking: map[string]TrackingConfig{a.Account.Alias: {WorkerURL: "https://track.example.test", Key: key}}}

	for _, in := range []ComposeInput{{TrackSplit: true}, {Track: true, RawUploadID: "raw"}} {
		if in.Validate() == nil {
			t.Fatal(in)
		}
	}

	for _, in := range []ComposeInput{{Track: true, To: "a@example.test", Body: "no HTML"}, {Track: true, To: "a@example.test,b@example.test", BodyHTML: "html"}} {
		if _, _, e := s.prepareTracked(a, in, nil, "", ""); e == nil {
			t.Fatal(in)
		}
	}
	in := ComposeInput{Subject: "Dedup", Track: true, TrackSplit: true, To: "A <a@example.test>", CC: "a@example.test", BodyHTML: "html"}

	m, _, e := s.prepareTracked(a, in, nil, "", "")
	if e != nil || len(m) != 1 {
		t.Fatalf("%v %v", m, e)
	}
	raw, _ := decode(m[0].Raw)

	_, _, _, headers, e := draftComponents(raw, false)
	if e != nil || uploadHeaderValue(headers, "Cc") != "" {
		t.Fatalf("%v %v", headers, e)
	}

	a.Account.Alias = "unconfigured"
	if _, _, e = s.prepareTracked(a, in, nil, "", ""); core.PublicError(e).Code != "configuration_required" {
		t.Fatal(e)
	}
}
