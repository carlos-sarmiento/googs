package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	ft "github.com/carlos-sarmiento/nebartva/pkg/filetransfers"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/transferbinding"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func TestRichEmbeddedNormalizationUsesParserMatchesAndStableSlots(t *testing.T) {
	one, err := prepareRich(`literal upload:leave ![a](upload:before){width=20} and ![a](upload:before) ![b](https://example.test/image)`)
	if err != nil {
		t.Fatal(err)
	}

	two, err := prepareRich(`literal upload:leave ![a](upload:a-long-allocated-id){width=20} and ![a](upload:a-long-allocated-id) ![b](https://example.test/image)`)
	if err != nil {
		t.Fatal(err)
	}

	if one.normalizedSource != two.normalizedSource || len(one.uploadIDs) != 1 {
		t.Fatalf("circular or repeated source binding: %q %q %v", one.normalizedSource, two.normalizedSource, one.uploadIDs)
	}

	if !bytes.Contains([]byte(one.normalizedSource), []byte("literal upload:leave")) {
		t.Fatal("literal treated as dependency")
	}
}

func TestSedEmbeddedNormalizationFollowsParsedCompositeSemantics(t *testing.T) {
	parse := func(source string) ([]byte, []string) {
		t.Helper()

		expressions, err := (SedInput{DocumentID: "doc", Expression: source}).parsed()
		if err != nil {
			t.Fatal(err)
		}

		normalized, ids, err := normalizedSed(expressions)
		if err != nil {
			t.Fatal(err)
		}

		return normalized, ids
	}
	one, ids := parse(`s@photo@![alt](upload:before){width=100 height=50}@`)

	two, _ := parse(`s@photo@![alt](upload:a-long-allocated-id){width=100 height=50}@`)
	if !bytes.Equal(one, two) || len(ids) != 1 {
		t.Fatalf("source normalization circular: %s\n%s", one, two)
	}

	for _, source := range []string{`s@upload:literal@ordinary upload:literal@`, `s@x@literal ![alt](upload:literal)@`, `s@x@| col |\n| --- |\n| upload:literal |@`} {
		_, literalIDs := parse(source)
		if len(literalIDs) != 0 {
			t.Fatalf("literal interpreted as image dependency: %s", source)
		}
	}

	_, ids = parse(`s@!(-1)@!(upload:owned)@`)
	if len(ids) != 1 {
		t.Fatal("short image replacement dependency missed")
	}
}

func TestEmbeddedPreparationBindsCompleteTargetsWithoutSourceContents(t *testing.T) {
	r := registry.New()

	service := &Service{}
	if err := service.Register(r); err != nil {
		t.Fatal(err)
	}

	d, ok := r.Operation("docs.write")
	if !ok {
		t.Fatal("missing descriptor")
	}
	source := `![a](upload:one)`

	plan, err := prepareRich(source)
	if err != nil {
		t.Fatal(err)
	}
	raw := json.RawMessage(`{"account":"account","request_id":"00000000-0000-4000-8000-000000000001","document_id":"doc","markdown":true,"text":"![a](upload:one)","required_revision_id":"revision","tab":"tab","replace":true}`)

	a, err := bindRichEmbedded(core.Access{TransferOperation: "docs.write", TransferArguments: raw}, plan)
	if err != nil {
		t.Fatal(err)
	}

	bound := a.TransferEmbedded["one"]
	if validateErr := transferbinding.ValidatePreparationContext(d, bound); validateErr != nil {
		t.Fatalf("embedded context rejected: %s %v", bound, validateErr)
	}

	if bytes.Contains(bound, []byte("![a]")) || bytes.Contains(bound, []byte("upload:one")) {
		t.Fatalf("source content leaked: %s", bound)
	}

	var contextValue transferbinding.Context
	if decodeErr := json.Unmarshal(bound, &contextValue); decodeErr != nil {
		t.Fatal(decodeErr)
	}

	for _, key := range []string{"account", "request_id", "document_id", "required_revision_id", "tab", "replace"} {
		if _, ok := contextValue.Arguments[key]; !ok {
			t.Fatalf("target %s omitted", key)
		}
	}
	old := contextValue.Embedded.Ordinal
	contextValue.Embedded.Ordinal = old + 1

	bad, _ := json.Marshal(contextValue)
	if transferbinding.ValidatePreparationContext(d, bad) == nil {
		t.Fatal("ordinal/slot mismatch admitted")
	}
	contextValue.Embedded.Ordinal = old
	contextValue.Arguments["text"] = "script contents"

	bad, _ = json.Marshal(contextValue)
	if transferbinding.ValidatePreparationContext(d, bad) == nil {
		t.Fatal("source contents accepted in metadata")
	}
	// Altered provider target produces a different full binding.
	changed := bytes.Replace(raw, []byte(`"doc"`), []byte(`"different"`), 1)

	second, err := bindRichEmbedded(core.Access{TransferOperation: "docs.write", TransferArguments: changed}, plan)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Equal(bound, second.TransferEmbedded["one"]) {
		t.Fatal("target did not affect binding")
	}
}

func TestLocalEmbeddedContextHelperMatchesFinalAllocatedSources(t *testing.T) {
	for _, test := range []struct{ operation, arguments, symbolic, allocated string }{
		{"docs.write", `{"account":"account","request_id":"00000000-0000-4000-8000-000000000001","document_id":"doc","markdown":true,"text":"","replace":true}`, `![photo](upload:slot:0){width=20}`, `![photo](upload:allocated-image){width=20}`},
		{"docs.update", `{"account":"account","request_id":"00000000-0000-4000-8000-000000000001","document_id":"doc","markdown":true,"upload_id":"pending-source","index":1}`, `![photo](upload:slot:0){width=20}`, `![photo](upload:allocated-image){width=20}`},
		{"docs.create", `{"account":"account","request_id":"00000000-0000-4000-8000-000000000001","title":"created","parent":"folder","upload_id":"pending-source"}`, `![photo](upload:slot:0)`, `![photo](upload:allocated-image)`},
		{"docs.sed", `{"account":"account","request_id":"00000000-0000-4000-8000-000000000001","document_id":"doc","expression":""}`, `s@photo@![photo](upload:slot:0){width=20}@`, `s@photo@![photo](upload:allocated-image){width=20}@`},
		{"docs.sed", `{"account":"account","request_id":"00000000-0000-4000-8000-000000000001","document_id":"doc","upload_id":"pending-source"}`, "# comment\ns@photo@![photo](upload:slot:0){width=20}@\n", "# comment\ns@photo@![photo](upload:allocated-image){width=20}@\n"},
	} {
		t.Run(test.operation+test.arguments, func(t *testing.T) {
			initial, err := EmbeddedUploadContexts(test.operation, json.RawMessage(test.arguments), []byte(test.symbolic))
			if err != nil {
				t.Fatal(err)
			}

			final, err := EmbeddedUploadContexts(test.operation, json.RawMessage(test.arguments), []byte(test.allocated))
			if err != nil {
				t.Fatal(err)
			}

			if len(initial) != 1 || !bytes.Equal(initial["slot:0"], final["allocated-image"]) {
				t.Fatalf("allocation changed context:\n%s\n%s", initial["slot:0"], final["allocated-image"])
			}
		})
	}
}

// Real local shared staging + synthetic provider transport validation. Invalid
// locally checkable image bindings must cause zero provider create requests.
func TestCreatePreflightsEmbeddedBindingsBeforeProviderMutation(t *testing.T) {
	for _, mismatch := range []string{"source_digest", "role", "ordinal", "target", "mime"} {
		t.Run(mismatch, func(t *testing.T) {
			store, err := transfers.Open(filepath.Join(t.TempDir(), "files"), "https://files.example.test", transfers.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			var providerCalls atomic.Int64

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				providerCalls.Add(1)
				http.Error(w, "unexpected provider request", 500)
			}))
			defer server.Close()
			service := &Service{Transfers: store, Accounts: provider{server.Client()}, Endpoint: server.URL + "/"}

			catalog := registry.New()
			if registerErr := service.Register(catalog); registerErr != nil {
				t.Fatal(registerErr)
			}

			account := core.Account{Alias: "account", Subject: "subject"}
			if enableErr := store.EnableShared(catalog, map[string]core.Account{"account": account}, "validation", "googs"); enableErr != nil {
				t.Fatal(enableErr)
			}
			a := core.Access{TransferOperation: "docs.create", Account: account, Profile: "validation", Principal: core.Principal{AgentID: "agent", SessionFingerprint: "session"}, ExpiresAt: time.Now().Add(time.Hour)}
			access := ft.Access{AgentID: "agent", Session: "session", GrantDeadline: a.ExpiresAt}
			args := json.RawMessage(`{"account":"account","request_id":"00000000-0000-4000-8000-000000000001","title":"created","parent":"folder","upload_id":"pending-source"}`)
			symbolic := []byte(`![photo](upload:slot:0)`)

			contexts, err := EmbeddedUploadContexts("docs.create", args, symbolic)
			if err != nil {
				t.Fatal(err)
			}
			op := store.SharedRegistration(nil, "docs", false).Operations["googs.upload.docs.create"]
			stage := func(raw json.RawMessage, data []byte, mime string, corrupt bool) ft.Descriptor {
				t.Helper()

				binding, e := op.Resolve(context.Background(), raw)
				if e != nil {
					t.Fatal(e)
				}

				if corrupt {
					var value transferbinding.Context
					if e = json.Unmarshal(binding.Context, &value); e != nil {
						t.Fatal(e)
					}

					switch mismatch {
					case "source_digest":
						value.Embedded.NormalizedSourceSHA256 = ft.Digest([]byte("different source"))
					case "role":
						value.Embedded.SourceRole = "sed"
					case "ordinal":
						value.Embedded.Ordinal++
					case "target":
						value.Arguments["parent"] = "different"
					}
					binding.Context, _ = json.Marshal(value)
				}

				var fields map[string]json.RawMessage
				if e = json.Unmarshal(binding.Context, &fields); e != nil {
					t.Fatal(e)
				}

				d, e := store.Shared().ReserveUpload(access, binding, ft.PrepareUpload{Operation: op.ID, Context: fields, Filename: "source.bin", MIMEType: mime, SizeBytes: int64(len(data)), SHA256: ft.Digest(data)})
				if e != nil {
					t.Fatal(e)
				}

				if _, e = store.Shared().Receive(context.Background(), access, d.TransferID, nil, ft.Digest(data), bytes.NewReader(data)); e != nil {
					t.Fatal(e)
				}

				return d
			}

			mime := "image/png"
			if mismatch == "mime" {
				mime = "text/plain"
			}
			image := stage(contexts["slot:0"], []byte("image fixture"), mime, true)
			actual := []byte(`![photo](upload:` + image.TransferID + `)`)
			descriptor, _ := catalog.Operation("docs.create")

			sourceContext, err := transferbinding.UploadContext(descriptor, args, "/upload_id")
			if err != nil {
				t.Fatal(err)
			}
			source := stage(sourceContext, actual, "text/markdown", false)
			a.TransferArguments = bytes.Replace(args, []byte("pending-source"), []byte(source.TransferID), 1)

			var input CreateInput
			if decodeErr := json.Unmarshal(a.TransferArguments, &input); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			_, err = service.Create(context.Background(), a, input)

			var before *core.BeforeEffectError
			if err == nil || !errors.As(err, &before) {
				t.Fatalf("expected before-effect rejection: %v", err)
			}

			if got := providerCalls.Load(); got != 0 {
				t.Fatalf("invalid image caused %d provider requests", got)
			}

			ready, e := store.Shared().Status(access, source.TransferID)
			if e != nil || ready.Status != "ready" {
				t.Fatalf("source not restored after preflight: %v %v", ready, e)
			}
		})
	}
}
