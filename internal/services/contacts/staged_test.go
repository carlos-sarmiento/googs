package contacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func stagedContactInput(t *testing.T, s *Service, a core.Access, op, data string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(data))

	m, err := s.Transfers.PrepareUpload(t.Context(), a, op, "contacts", "contacts.json", "application/json", int64(len(data)), hex.EncodeToString(sum[:]))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = s.Transfers.Receive(context.Background(), m.ID, nil, bytes.NewBufferString(data), func([32]byte) (core.Access, error) { return a, nil }); err != nil {
		t.Fatal(err)
	}

	return m.ID
}

func TestStagedContactUpdatesGroupMasksWithoutErasingOmittedFields(t *testing.T) {
	for _, mode := range []string{"success", "invalid", "partial"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			masks := []string{}
			s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++

				if r.Method != "POST" || r.URL.Path != "/v1/people:batchUpdateContacts" {
					t.Error("incorrect update route", r.URL)
				}
				var body struct {
					Contacts map[string]json.RawMessage `json:"contacts"`
					Mask     string                     `json:"updateMask"`
				}
				json.NewDecoder(r.Body).Decode(&body)
				masks = append(masks, body.Mask)
				want := "urls"
				id := "people/a"

				if calls == 2 {
					want = "emailAddresses"
					id = "people/b"
				}

				if body.Mask != want || len(body.Contacts) != 1 || body.Contacts[id] == nil {
					t.Error("unsafe union update", body)
				}

				if calls == 1 && !bytes.Contains(body.Contacts[id], []byte(`"urls":[]`)) {
					t.Error("explicit clear lost")
				}

				if mode == "partial" && calls == 2 {
					http.Error(w, "unknown", http.StatusServiceUnavailable)
					return
				}

				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"updateResult": map[string]any{id: map[string]any{"person": map[string]any{"resourceName": id}}}})
			})

			store, err := transfers.Open(t.TempDir(), "https://files.invalid", transfers.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			s.Transfers = store
			a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "subject"}, ExpiresAt: time.Now().Add(time.Hour)}

			data := `{"people/a":{"urls":[],"metadata":{"sources":[{"type":"CONTACT","etag":"a"}]}},"people/b":{"emailAddresses":[{"value":"new@example.com"}],"metadata":{"sources":[{"type":"CONTACT","etag":"b"}]}}}`
			if mode == "invalid" {
				data = `{"people/a":{"urls":[],"metadata":{"sources":[{"type":"CONTACT","etag":"a"}]}},"people/b":{"emailAddresses":[{"value":"new@example.com"}]}}`
			}
			id := stagedContactInput(t, s, a, "contacts.batch.update", data)

			r := registry.New()
			if err = s.Register(r); err != nil {
				t.Fatal(err)
			}

			d, _ := r.Get("contacts_batch_update")
			if !d.AcceptsUpload {
				t.Fatal("upload reservation unavailable")
			}
			args, _ := json.Marshal(map[string]any{"account": "p", "request_id": "request", "upload_id": id})
			value, err := d.Invoke(context.Background(), a, args)

			m, e := store.Status(t.Context(), id, a)
			if e != nil {
				t.Fatal(e)
			}

			if mode == "invalid" {
				if err == nil || calls != 0 || m.Status != "ready" {
					t.Fatal("invalid later contact caused writes or consumed staging", err, calls, m.Status)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}
			out := value.(BatchResult)

			if calls != 2 || len(masks) != 2 {
				t.Fatal("missing grouped requests", calls)
			}

			if mode == "success" {
				if !out.Complete || out.Completed != 2 || m.Status != "consumed" {
					t.Fatal(out, m.Status)
				}
			} else {
				if out.Complete || out.Completed != 1 || m.Status != "claimed" {
					t.Fatal("ambiguous outcome lost", out, m.Status)
				}
			}
		})
	}
}

func TestStagedContactCreateAndSingleUpdate(t *testing.T) {
	for _, op := range []string{"contacts.batch.create", "contacts.update"} {
		t.Run(op, func(t *testing.T) {
			calls := 0
			s, _ := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls++

				w.Header().Set("Content-Type", "application/json")
				var body map[string]json.RawMessage
				json.NewDecoder(r.Body).Decode(&body)

				if op == "contacts.update" {
					if r.Method != "PATCH" || r.URL.Path != "/v1/people/a:updateContact" || r.URL.Query().Get("updatePersonFields") != "urls" || string(body["urls"]) != "[]" {
						t.Error("staged update lost exact field mask/clear", r.URL, string(body["urls"]))
					}

					w.Write([]byte(`{"resourceName":"people/a"}`))
				} else {
					if r.Method != "POST" || r.URL.Path != "/v1/people:batchCreateContacts" || !bytes.Contains(body["contacts"], []byte(`"givenName":"Ada"`)) {
						t.Error("staged create lost input", r.URL, string(body["contacts"]))
					}

					w.Write([]byte(`{"createdPeople":[{"person":{"resourceName":"people/new"}}]}`))
				}
			})

			store, err := transfers.Open(t.TempDir(), "https://files.invalid", transfers.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			s.Transfers = store
			a := core.Access{Principal: core.Principal{AgentID: "a", SessionFingerprint: "s"}, Account: core.Account{Subject: "subject"}, ExpiresAt: time.Now().Add(time.Hour)}

			data := `[{"names":[{"givenName":"Ada"}]}]`
			if op == "contacts.update" {
				data = `{"urls":[],"metadata":{"sources":[{"type":"CONTACT","etag":"version"}]}}`
			}

			id := stagedContactInput(t, s, a, op, data)
			if op == "contacts.update" {
				_, err = s.Update(context.Background(), a, UpdateInput{ResourceName: "people/a", UploadID: id})
			} else {
				_, err = s.BatchCreate(context.Background(), a, BatchCreateInput{UploadID: id})
			}

			if err != nil {
				t.Fatal(err)
			}

			m, err := store.Status(t.Context(), id, a)
			if err != nil || m.Status != "consumed" || calls != 1 {
				t.Fatal(m, err, calls)
			}
		})
	}
}
