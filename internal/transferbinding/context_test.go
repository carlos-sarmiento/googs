package transferbinding_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/carlos-sarmiento/googs/internal/registry"
	"github.com/carlos-sarmiento/googs/internal/services"
	"github.com/carlos-sarmiento/googs/internal/transferbinding"
)

func descriptor(t *testing.T, id string) registry.Descriptor {
	t.Helper()

	r := registry.New()
	if err := services.Register(r, nil, nil); err != nil {
		t.Fatal(err)
	}

	d, ok := r.Operation(id)
	if !ok {
		t.Fatal(id)
	}

	return d
}

func TestUploadContextBindsPhotoAlbumAndInputSlot(t *testing.T) {
	d := descriptor(t, "photos.upload")
	input := json.RawMessage(`{"account":"primary","request_id":"00112233-4455-4677-8899-aabbccddeeff","album_id":"album-a","description":"caption","upload_ids":["first","second"]}`)

	a, err := transferbinding.UploadContext(d, input, "/upload_ids/0")
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(a), "first") || strings.Contains(string(a), "second") {
		t.Fatal("transport handles leaked into context")
	}

	if !strings.Contains(string(a), `"upload_ids":[null,null]`) || !strings.Contains(string(a), `"album_id":"album-a"`) {
		t.Fatal(string(a))
	}

	for _, change := range []struct{ from, to string }{{"album-a", "album-b"}, {"primary", "secondary"}, {"caption", "other caption"}, {"00112233-4455-4677-8899-aabbccddeeff", "00112233-4455-4677-8899-aabbccddeefa"}} {
		changed, changeErr := transferbinding.UploadContext(d, json.RawMessage(strings.Replace(string(input), change.from, change.to, 1)), "/upload_ids/0")
		if changeErr != nil {
			t.Fatal(changeErr)
		}

		if string(a) == string(changed) {
			t.Fatalf("context ignored %s", change.from)
		}
	}

	b, err := transferbinding.UploadContext(d, input, "/upload_ids/1")
	if err != nil {
		t.Fatal(err)
	}

	if string(a) == string(b) {
		t.Fatal("context ignored batch slot")
	}

	for _, slot := range []string{"/upload_ids/*", "/upload_ids/00", "/upload_ids/2", "/album_id"} {
		if _, err := transferbinding.UploadContext(d, input, slot); err == nil {
			t.Fatalf("accepted invalid slot %s", slot)
		}
	}
}

func TestUploadContextPreservesDriveSyncDestinationPerEntry(t *testing.T) {
	d := descriptor(t, "drive.sync.push")
	input := json.RawMessage(`{"account":"primary","request_id":"00112233-4455-4677-8899-aabbccddeeff","parent":"folder-a","entries":[{"upload_id":"first","relative_path":"one.txt","kind":"file"},{"upload_id":"second","relative_path":"two.txt","kind":"file"}]}`)

	a, err := transferbinding.UploadContext(d, input, "/entries/0/upload_id")
	if err != nil {
		t.Fatal(err)
	}

	if err = transferbinding.ValidatePreparationContext(d, a); err != nil {
		t.Fatal(err)
	}

	if err = transferbinding.ValidatePreparationContext(d, json.RawMessage(strings.Replace(string(a), `"kind":"file"`, `"kind":"symlink"`, 1))); err == nil {
		t.Fatal("preparation bypassed native manifest semantic validation")
	}

	if !strings.Contains(string(a), `"relative_path":"one.txt"`) || !strings.Contains(string(a), `"parent":"folder-a"`) {
		t.Fatal(string(a))
	}

	b, err := transferbinding.UploadContext(d, json.RawMessage(strings.Replace(string(input), "one.txt", "other.txt", 1)), "/entries/0/upload_id")
	if err != nil {
		t.Fatal(err)
	}

	if string(a) == string(b) {
		t.Fatal("entry destination not bound")
	}
}

func TestUploadContextRejectsDuplicateFieldsAndPreservesLargeNumbers(t *testing.T) {
	d := registry.Descriptor{AcceptsUpload: true, InputSchema: json.RawMessage(`{"type":"object","properties":{"upload_id":{"type":"string"}}}`), Validate: func(json.RawMessage) error { return nil }}
	input := json.RawMessage(`{"account":"primary","version":9007199254740993,"upload_id":"one"}`)

	context, err := transferbinding.UploadContext(d, input, "/upload_id")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(context), "9007199254740993") {
		t.Fatal("integer precision lost")
	}

	if _, err := transferbinding.UploadContext(d, json.RawMessage(`{"account":"primary","upload_id":"one","upload_id":"two"}`), "/upload_id"); err == nil {
		t.Fatal("accepted duplicate selector")
	}
}

func TestPreparationContextSchemaUsesFullNativeContract(t *testing.T) {
	d := descriptor(t, "photos.upload")

	raw := json.RawMessage(`{"arguments":{"account":"primary","request_id":"00112233-4455-4677-8899-aabbccddeeff","album_id":"album-a","upload_ids":[null,null]},"slot":"/upload_ids/1"}`)
	if err := transferbinding.ValidatePreparationContext(d, raw); err != nil {
		t.Fatal(err)
	}

	for _, change := range []struct{ from, to string }{{`"/upload_ids/1"`, `"/upload_ids/2"`}, {`"/upload_ids/1"`, `"/upload_ids/01"`}, {`[null,null]`, `["legacy-handle",null]`}, {`"album_id":"album-a"`, `"unexpected":"album-a"`}} {
		if err := transferbinding.ValidatePreparationContext(d, json.RawMessage(strings.Replace(string(raw), change.from, change.to, 1))); err == nil {
			t.Errorf("accepted invalid preparation change %s", change.to)
		}
	}

	r := registry.New()
	if err := services.Register(r, nil, nil); err != nil {
		t.Fatal(err)
	}

	for _, entry := range r.List() {
		if entry.AcceptsUpload {
			schema, err := transferbinding.PreparationSchema(entry)
			if err != nil {
				t.Fatalf("%s: %v", entry.ID, err)
			}

			var generated jsonschema.Schema
			if err := json.Unmarshal(schema, &generated); err != nil {
				t.Fatalf("%s: %v", entry.ID, err)
			}

			if _, err := generated.Resolve(nil); err != nil {
				t.Fatalf("%s: unresolved context schema: %v", entry.ID, err)
			}

			if !strings.Contains(string(schema), `"additionalProperties":false`) {
				t.Fatalf("%s lacks strict context", entry.ID)
			}
		}
	}
}

// Every upload operation's preparation schema is self-contained: the shared
// transfer library refuses references and identifiers, so local definitions
// are inlined.
func TestPreparationSchemasAreSelfContained(t *testing.T) {
	r := registry.New()
	if err := services.Register(r, nil, nil); err != nil {
		t.Fatal(err)
	}
	inlined := 0

	for _, d := range r.List() {
		if !d.AcceptsUpload {
			continue
		}

		schema, err := transferbinding.PreparationSchema(d)
		if err != nil {
			t.Fatalf("%s: %v", d.ID, err)
		}

		for _, keyword := range []string{`"$ref"`, `"$defs"`, `"$id"`, `"$anchor"`, `"$dynamicRef"`, `"$dynamicAnchor"`} {
			if strings.Contains(string(schema), keyword) {
				t.Fatalf("%s: preparation schema keeps %s", d.ID, keyword)
			}
		}

		if strings.Contains(string(d.InputSchema), `"$ref"`) {
			inlined++
		}
	}

	if inlined == 0 {
		t.Fatal("no upload operation uses a definition reference; the inlining is untested")
	}
}

// A reference beside other keywords keeps them and applies the definition
// through allOf; a recursive or non-local reference is refused.
func TestPreparationSchemaInlinesDefinitions(t *testing.T) {
	build := func(schema string) registry.Descriptor {
		return registry.Descriptor{ID: "test.upload", AcceptsUpload: true, InputSchema: json.RawMessage(schema)}
	}

	schema, err := transferbinding.PreparationSchema(build(`{"type":"object","properties":{"account":{"type":"string"},"upload_id":{"type":"string"},"name":{"$ref":"#/$defs/name","description":"file name"}},"$defs":{"name":{"type":"string","maxLength":8}}}`))
	if err != nil {
		t.Fatal(err)
	}

	var out struct {
		Properties struct {
			Arguments struct {
				Properties map[string]map[string]any `json:"properties"`
			} `json:"arguments"`
		} `json:"properties"`
	}
	if err = json.Unmarshal(schema, &out); err != nil {
		t.Fatal(err)
	}

	name := out.Properties.Arguments.Properties["name"]
	if name["description"] != "file name" || len(name["allOf"].([]any)) != 1 || name["$ref"] != nil {
		t.Fatalf("reference with siblings not inlined through allOf: %v", name)
	}

	var resolved jsonschema.Schema
	if err = json.Unmarshal(schema, &resolved); err != nil {
		t.Fatal(err)
	}

	checked, err := resolved.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}

	if checked.Validate(map[string]any{"arguments": map[string]any{"account": "a", "upload_id": nil, "name": "much-too-long"}, "slot": "/upload_id"}) == nil {
		t.Fatal("inlined definition lost its constraint")
	}

	for _, bad := range []string{
		`{"type":"object","properties":{"upload_id":{"type":"string"},"node":{"$ref":"#/$defs/node"}},"$defs":{"node":{"type":"object","properties":{"child":{"$ref":"#/$defs/node"}}}}}`,
		`{"type":"object","properties":{"upload_id":{"type":"string"},"name":{"$ref":"https://example.com/name.json"}}}`,
		`{"type":"object","properties":{"upload_id":{"type":"string"},"name":{"$anchor":"name","type":"string"}}}`,
	} {
		if _, err := transferbinding.PreparationSchema(build(bad)); err == nil {
			t.Fatalf("accepted a schema that cannot be self-contained: %s", bad)
		}
	}
}
