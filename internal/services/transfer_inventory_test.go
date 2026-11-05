package services_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services"
)

type transferOperationInventory struct {
	Operation          string   `json:"operation"`
	Tool               string   `json:"tool"`
	Product            string   `json:"product"`
	Effect             string   `json:"effect"`
	Upload             bool     `json:"upload"`
	GenericResult      bool     `json:"generic_result"`
	SourceSchemaSHA256 string   `json:"source_schema_sha256"`
	DomainInputFields  []string `json:"domain_input_fields"`
	UploadSlots        []string `json:"upload_slots"`
	EmbeddedRoles      []string `json:"embedded_roles"`
}

// inventorySlots follows schema-local references and retains concrete selector
// containers. A '*' is an inventory array marker, not an accepted runtime slot.
func inventorySlots(schema map[string]any, root map[string]any, prefix string, stack map[string]bool) []string {
	if ref, ok := schema["$ref"].(string); ok && strings.HasPrefix(ref, "#/$defs/") {
		if stack[ref] {
			return nil
		}
		next := make(map[string]bool, len(stack)+1)
		for k, v := range stack {
			next[k] = v
		}
		next[ref] = true
		defs, _ := root["$defs"].(map[string]any)
		target, _ := defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
		return inventorySlots(target, root, prefix, next)
	}
	var out []string
	props, _ := schema["properties"].(map[string]any)
	for field, raw := range props {
		path := prefix + "/" + field
		if field == "upload_id" || strings.HasSuffix(field, "_upload_id") {
			out = append(out, path)
			continue
		}
		if field == "upload_ids" || strings.HasSuffix(field, "_upload_ids") {
			out = append(out, path+"/*")
			continue
		}
		nested, _ := raw.(map[string]any)
		out = append(out, inventorySlots(nested, root, path, stack)...)
	}
	if items, ok := schema["items"].(map[string]any); ok {
		out = append(out, inventorySlots(items, root, prefix+"/*", stack)...)
	}
	for _, branch := range []string{"anyOf", "oneOf", "allOf"} {
		if variants, ok := schema[branch].([]any); ok {
			for _, variant := range variants {
				nested, _ := variant.(map[string]any)
				out = append(out, inventorySlots(nested, root, prefix, stack)...)
			}
		}
	}
	sort.Strings(out)
	return out
}

// This is an offline source-coverage gate, not a functioning-system test.
func TestTransferMigrationSourceInventory(t *testing.T) {
	r := registry.New()
	if err := services.Register(r, nil, nil); err != nil {
		t.Fatal(err)
	}
	entries := []transferOperationInventory{}
	uploads := 0
	for _, d := range r.List() {
		var schema map[string]any
		if err := json.Unmarshal(d.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}
		props, _ := schema["properties"].(map[string]any)
		fields := []string{}
		for name := range props {
			fields = append(fields, name)
		}
		sort.Strings(fields)
		sum := sha256.Sum256(d.InputSchema)
		slots := inventorySlots(schema, schema, "", map[string]bool{})
		if slots == nil {
			slots = []string{}
		}
		if d.AcceptsUpload {
			uploads++
			if len(slots) == 0 {
				t.Errorf("upload consumer %s has no mapped slot", d.ID)
			}
		}
		if !d.AcceptsUpload && len(slots) > 0 {
			t.Errorf("%s contains unclassified upload slots", d.ID)
		}
		roles := append([]string{}, d.EmbeddedTransferRoles...)
		sort.Strings(roles)
		if len(roles) > 0 && (!d.AcceptsUpload || d.ValidateEmbeddedTransfer == nil) {
			t.Errorf("embedded consumer %s lacks validation/upload classification", d.ID)
		}
		entries = append(entries, transferOperationInventory{d.ID, d.Name, d.Product, d.Effect, d.AcceptsUpload, true, hex.EncodeToString(sum[:]), fields, slots, roles})
	}
	if len(entries) != 379 || uploads != 44 {
		t.Fatalf("review migration scope change: got %d operations and %d upload consumers; baseline is 379/44", len(entries), uploads)
	}
	data, err := json.MarshalIndent(struct {
		SchemaVersion int                          `json:"schema_version"`
		Operations    []transferOperationInventory `json:"operations"`
	}{1, entries}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	path := filepath.Join("..", "..", "docs", "plans", "evidence", "file-transfer-source-map.json")
	if os.Getenv("GOOGS_UPDATE_TRANSFER_MAP") == "1" {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(actual) != string(data) {
		t.Fatal("source transfer map drift: review selectors/slots, then regenerate with GOOGS_UPDATE_TRANSFER_MAP=1 go test ./internal/services -run TestTransferMigrationSourceInventory")
	}
}
