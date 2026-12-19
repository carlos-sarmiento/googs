package mcpserver

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services/gmail"
)

func TestUploadDiscoveryNamesConsumersAndFiltersProducts(t *testing.T) {
	all := registry.New()
	if err := (&gmail.Service{}).Register(all); err != nil {
		t.Fatal(err)
	}
	r := registry.New()

	for _, name := range []string{"gmail_draft_create", "gmail_draft_upload", "gmail_get_message"} {
		d, ok := all.Get(name)
		if !ok {
			t.Fatal(name)
		}

		if err := r.Add(d); err != nil {
			t.Fatal(err)
		}
	}

	if err := registry.Add(r, registry.Descriptor{ID: "drive.upload", Name: "drive_upload", Product: "drive", Effect: "write", AcceptsUpload: true}, func(context.Context, core.Access, registry.AccountInput) (map[string]bool, error) {
		return map[string]bool{}, nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := registry.Add(r, registry.Descriptor{ID: "maps.search", Name: "maps_search", Product: "maps", Effect: "read"}, func(context.Context, core.Access, registry.AccountInput) (map[string]bool, error) {
		return map[string]bool{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// No store is needed for discovery or rejection before staging.
	if err := RegisterTransfers(r, nil); err != nil {
		t.Fatal(err)
	}

	srv, _ := testServer(t, r)
	for _, tc := range []struct {
		path string
		ids  []string
	}{
		{"/mcp", []string{"drive.upload", "gmail.drafts.create", "gmail.drafts.upload"}},
		{"/mcp/products/gmail", []string{"gmail.drafts.create", "gmail.drafts.upload"}},
		{"/mcp/products/drive", []string{"drive.upload"}},
		{"/mcp/products/maps", []string{}},
		{"/mcp/products/maps/read", nil},
		{"/mcp/read", nil},
		{"/mcp/products/gmail/read", nil},
	} {
		t.Run(tc.path, func(t *testing.T) {
			status, body := post(t, srv, tc.path, "session", `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
			if status != 200 {
				t.Fatalf("%d: %s", status, body)
			}

			var response struct {
				Result struct {
					Tools []struct {
						Name  string `json:"name"`
						Input struct {
							Properties map[string]struct {
								Enum        []string       `json:"enum"`
								Description string         `json:"description"`
								Not         map[string]any `json:"not"`
							} `json:"properties"`
						} `json:"inputSchema"`
					} `json:"tools"`
				} `json:"result"`
			}
			if err := json.Unmarshal(body, &response); err != nil {
				t.Fatalf("%v: %s", err, body)
			}
			found := false

			for _, tool := range response.Result.Tools {
				if tool.Name != "files_prepare_upload" {
					continue
				}
				found = true

				op := tool.Input.Properties["operation"]
				if len(tc.ids) == 0 && tc.ids != nil {
					if op.Enum != nil || op.Not == nil {
						t.Fatalf("empty upload schema must reject all values: %+v", op)
					}
				} else if !reflect.DeepEqual(op.Enum, tc.ids) {
					t.Fatalf("enum=%v want=%v", op.Enum, tc.ids)
				}

				for _, id := range tc.ids {
					d, _ := r.Operation(id)
					if !strings.Contains(op.Description, id+" -> "+d.Name) {
						t.Fatalf("missing consumer %s: %s", d.Name, op.Description)
					}
				}

				if strings.Contains(op.Description, "gmail_get_message") {
					t.Fatal("non-upload consumer advertised")
				}
			}

			if found != (tc.ids != nil) {
				t.Fatalf("prepare upload present=%v", found)
			}
		})
	}
	d, _ := r.Get("files_prepare_upload")

	for _, operation := range []string{"gmail_draft_upload", "gmail.get", "gmail.nonexistent"} {
		args, _ := json.Marshal(map[string]any{"account": "personal", "operation": operation, "filename": "a.txt", "mime_type": "text/plain", "size_bytes": 1, "sha256": strings.Repeat("0", 64)})
		if _, _, err := d.Resolve(args); err == nil || core.PublicError(err).Code != "invalid_argument" {
			t.Fatalf("resolve accepted %s: %v", operation, err)
		}

		if _, err := d.Invoke(context.Background(), core.Access{}, args); err == nil || core.PublicError(err).Code != "invalid_argument" {
			t.Fatalf("invoke accepted %s: %v", operation, err)
		}
	}
}
