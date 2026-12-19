package services_test

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services"
)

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

// This is an offline source-coverage gate, not a functioning-system test. It
// checks that every upload slot in the catalog is classified and that the
// migration scope has not changed.
func TestTransferMigrationSourceInventory(t *testing.T) {
	r := registry.New()
	if err := services.Register(r, nil, nil); err != nil {
		t.Fatal(err)
	}
	operations, uploads := 0, 0

	for _, d := range r.List() {
		var schema map[string]any
		if err := json.Unmarshal(d.InputSchema, &schema); err != nil {
			t.Fatal(err)
		}

		operations++
		slots := inventorySlots(schema, schema, "", map[string]bool{})

		if d.AcceptsUpload {
			uploads++

			if len(slots) == 0 {
				t.Errorf("upload consumer %s has no mapped slot", d.ID)
			}
		}

		if !d.AcceptsUpload && len(slots) > 0 {
			t.Errorf("%s contains unclassified upload slots", d.ID)
		}

		if len(d.EmbeddedTransferRoles) > 0 && (!d.AcceptsUpload || d.ValidateEmbeddedTransfer == nil) {
			t.Errorf("embedded consumer %s lacks validation/upload classification", d.ID)
		}
	}

	if operations != 379 || uploads != 44 {
		t.Fatalf("review migration scope change: got %d operations and %d upload consumers; baseline is 379/44", operations, uploads)
	}
}
