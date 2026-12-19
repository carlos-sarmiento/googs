package docs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	api "google.golang.org/api/docs/v1"
	driveapi "google.golang.org/api/drive/v3"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/transfers"
)

func stageDocsImage(t *testing.T, store *transfers.Store, a core.Access, operation string, data []byte) string {
	t.Helper()
	sum := sha256.Sum256(data)

	m, e := store.PrepareUpload(t.Context(), a, operation, "docs", "original.png", "image/png", int64(len(data)), hex.EncodeToString(sum[:]))
	if e != nil {
		t.Fatal(e)
	}

	if _, e = store.Receive(context.Background(), m.ID, nil, bytes.NewReader(data), func([32]byte) (core.Access, error) { return a, nil }); e != nil {
		t.Fatal(e)
	}

	return m.ID
}

func docsImageBytes(t *testing.T) []byte {
	t.Helper()

	var b bytes.Buffer
	if e := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 3))); e != nil {
		t.Fatal(e)
	}

	return b.Bytes()
}

func TestImagePrivateDrivePersistenceAndProviderFetchLifecycle(t *testing.T) {
	for _, operation := range []string{"docs.insert-image", "docs.replace-image"} {
		for _, failure := range []string{"", "restricted-error", "drive", "docs"} {
			t.Run(operation+"/"+failure, func(t *testing.T) {
				store, a := transferStore(t)
				data := docsImageBytes(t)
				id := stageDocsImage(t, store, a, operation, data)
				driveCalls, docCalls := 0, 0
				token := ""

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")

					if r.Method == "GET" {
						w.Write([]byte(inspectedDocument()))
						return
					}

					if strings.Contains(r.URL.Path, "permissions") {
						t.Error("image persistence must never change Drive ACLs")
						w.WriteHeader(500)

						return
					}

					if strings.HasSuffix(r.URL.Path, "/files") {
						driveCalls++

						if r.URL.Query().Get("supportsAllDrives") != "true" {
							t.Error("shared-drive support lost")
						}

						_, params, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
						if e != nil {
							t.Error(e)
							return
						}
						parts := multipart.NewReader(r.Body, params["boundary"])

						metaPart, e := parts.NextPart()
						if e != nil {
							t.Error(e)
							return
						}
						var file driveapi.File
						json.NewDecoder(metaPart).Decode(&file)

						if file.Name != "kept-image.png" || file.MimeType != "image/png" || len(file.Parents) != 1 || file.Parents[0] != "folder" {
							t.Errorf("metadata lost: %+v", file)
						}

						bodyPart, e := parts.NextPart()
						if e != nil {
							t.Error(e)
							return
						}

						got, _ := io.ReadAll(bodyPart)
						if !bytes.Equal(got, data) {
							t.Error("Drive bytes changed")
						}

						if failure == "drive" {
							w.WriteHeader(503)
							w.Write([]byte(`{"error":{"message":"unknown upload outcome"}}`))

							return
						}

						w.Write([]byte(`{"id":"drive-copy","name":"kept-image.png","webViewLink":"https://drive.google.com/file/d/drive-copy/view"}`))

						return
					}

					if !strings.HasSuffix(r.URL.Path, ":batchUpdate") {
						t.Error("unexpected mutation", r.URL)
						w.WriteHeader(500)

						return
					}

					docCalls++
					var batch api.BatchUpdateDocumentRequest
					json.NewDecoder(r.Body).Decode(&batch)

					if batch.WriteControl.RequiredRevisionId != "revision-1" {
						t.Error("missing revision guard")
					}

					var uri string
					if operation == "docs.insert-image" {
						uri = batch.Requests[0].InsertInlineImage.Uri
					} else {
						replace := batch.Requests[0].ReplaceImage

						uri = replace.Uri
						if replace.ImageObjectId != "image" || replace.ImageReplaceMethod != "CENTER_CROP" {
							t.Error(replace)
						}
					}

					if !strings.Contains(uri, "/mcp/transfers/provider/") {
						t.Error("Docs must fetch bounded native provider URL", uri)
					}
					token = uri[strings.LastIndex(uri, "/")+1:]

					f, m, e := store.OpenProvider(r.Context(), token)
					if e != nil {
						t.Error(e)
						return
					}
					got, _ := io.ReadAll(f)
					f.Close()

					if m.ID != id || !bytes.Equal(got, data) {
						t.Error("provider received different staged image")
					}

					if failure == "docs" {
						w.WriteHeader(503)
						w.Write([]byte(`{"error":{"message":"unknown doc outcome"}}`))

						return
					}

					w.Write([]byte(`{"documentId":"doc"}`))
				}))
				defer srv.Close()
				s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/", Transfers: store}
				in := ImageInput{DocumentID: "doc", Tab: "First", UploadID: id, Name: "kept-image.png", Parent: "folder"}
				var result *ImageResult
				var e error

				if operation == "docs.insert-image" {
					in.OnRestricted = "link"
					if failure == "restricted-error" {
						in.OnRestricted = "error"
					}
					result, e = s.InsertImage(context.Background(), a, in)
				} else {
					result, e = s.ReplaceImage(context.Background(), a, in)
				}

				if driveCalls != 1 {
					t.Fatal("wrong Drive writes", driveCalls, e)
				}

				m, statusErr := store.Status(t.Context(), id, a)
				if statusErr != nil {
					t.Fatal(statusErr)
				}

				if failure == "" || failure == "restricted-error" {
					if e != nil || docCalls != 1 || m.Status != "consumed" || result.UploadedFileID != "drive-copy" || result.UploadedFileName != "kept-image.png" || result.PublicSharingRequested {
						t.Fatal(result, m, e)
					}

					encoded, _ := json.Marshal(result)
					if !bytes.Contains(encoded, []byte(`"uploaded_file_id":"drive-copy"`)) || bytes.Contains(encoded, []byte("/provider/")) {
						t.Fatal("MCP output loses durable metadata or leaks token", string(encoded))
					}
				} else {
					var before *core.BeforeEffectError
					if e == nil || errors.As(e, &before) || m.Status != "claimed" {
						t.Fatal("partial mutation must remain uncertain", m, e)
					}

					if failure == "drive" && docCalls != 0 {
						t.Fatal("Docs mutated after failed upload")
					}

					if failure == "docs" && (result == nil || result.UploadedFileID != "drive-copy") {
						t.Fatal("partial result lost copy identifier", result)
					}
				}

				if token != "" {
					if f, _, e := store.OpenProvider(t.Context(), token); e == nil {
						f.Close()
						t.Fatal("provider URL survived operation")
					}
				}
			})
		}
	}
}

type imageScopeProvider struct {
	client    *http.Client
	denyDrive bool
}

func (p imageScopeProvider) Client(_ core.Account, scopes ...string) (*http.Client, error) {
	for _, scope := range scopes {
		if p.denyDrive && scope == driveapi.DriveScope {
			return nil, core.E("permission_denied", 403, "Drive write scope denied")
		}
	}

	return p.client, nil
}

func TestImagePreflightOwnershipAndInvalidBytesNeverWriteDrive(t *testing.T) {
	for _, mode := range []string{"scope", "owner", "operation", "bytes"} {
		t.Run(mode, func(t *testing.T) {
			store, a := transferStore(t)

			data := docsImageBytes(t)
			if mode == "bytes" {
				data = []byte("not an image")
			}

			operation := "docs.insert-image"
			if mode == "operation" {
				operation = "docs.replace-image"
			}
			id := stageDocsImage(t, store, a, operation, data)

			caller := a
			if mode == "owner" {
				caller.Principal.AgentID = "another"
			}
			mutations := 0

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					mutations++

					w.WriteHeader(500)

					return
				}

				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(documentFixture))
			}))
			defer srv.Close()
			s := Service{Accounts: imageScopeProvider{srv.Client(), mode == "scope"}, Endpoint: srv.URL + "/", DriveEndpoint: srv.URL + "/", Transfers: store}
			_, e := s.InsertImage(context.Background(), caller, ImageInput{DocumentID: "doc", Tab: "First", UploadID: id})

			var before *core.BeforeEffectError
			if e == nil || !errors.As(e, &before) || mutations != 0 {
				t.Fatal("unsafe preflight", e, mutations)
			}

			m, _ := store.Status(t.Context(), id, a)
			if m.Status != "ready" {
				t.Fatal("pre-effect input was not released", m)
			}
		})
	}
}

func TestImageNaturalSizeLiteralAnchorsAndPositionedSelection(t *testing.T) {
	var batch api.BatchUpdateDocumentRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == "GET" {
			var doc api.Document
			json.Unmarshal([]byte(documentFixture), &doc)
			doc.Tabs[0].DocumentTab.PositionedObjects = map[string]api.PositionedObject{"positioned": {ObjectId: "positioned", PositionedObjectProperties: &api.PositionedObjectProperties{EmbeddedObject: &api.EmbeddedObject{Title: "Positioned Sunset"}}}}
			json.NewEncoder(w).Encode(doc)

			return
		}

		json.NewDecoder(r.Body).Decode(&batch)
		w.Write([]byte(`{"documentId":"doc"}`))
	}))
	defer srv.Close()
	s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

	var in ImageInput
	if e := json.Unmarshal([]byte(`{"document_id":"doc","tab":"First","url":"https://image.example/i.png","width":0,"height":42,"before":"First"}`), &in); e != nil {
		t.Fatal(e)
	}

	if _, e := s.InsertImage(context.Background(), core.Access{}, in); e != nil {
		t.Fatal(e)
	}

	size := batch.Requests[0].InsertInlineImage.ObjectSize
	if size.Width != nil || size.Height == nil || size.Height.Magnitude != 42 {
		t.Fatal("explicit natural width lost", size)
	}

	in.Before = "first"
	if _, e := s.InsertImage(context.Background(), core.Access{}, in); e == nil {
		t.Fatal("literal image anchor unexpectedly ignored case")
	}

	in = ImageInput{DocumentID: "doc", Tab: "First", URL: "https://image.example/i.png"}
	if _, e := s.ReplaceImage(context.Background(), core.Access{}, in); e != nil {
		t.Fatal(e)
	}

	if batch.Requests[0].ReplaceImage.ImageObjectId != "positioned" {
		t.Fatal("sole positioned object not selected")
	}

	in.ObjectID = "absent"
	if _, e := s.ReplaceImage(context.Background(), core.Access{}, in); e == nil {
		t.Fatal("unknown object accepted")
	}

	if e := json.Unmarshal([]byte(`{"document_id":"doc","bogus":true}`), &in); e == nil {
		t.Fatal("unknown input bypassed strict decode")
	}
}
