package sheets

import (
	"encoding/json"
	"testing"

	schema "github.com/google/jsonschema-go/jsonschema"

	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestRawOutputSchemaAcceptsArbitraryJSON(t *testing.T) {
	r := registry.New()
	if e := (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}
	op, _ := r.Get("sheets_raw")

	var s schema.Schema
	if e := json.Unmarshal(op.OutputSchema, &s); e != nil {
		t.Fatal(e)
	}

	v, e := s.Resolve(nil)
	if e != nil {
		t.Fatal(e)
	}

	if e = v.Validate(map[string]any{"unknown": map[string]any{"enabled": false, "zero": float64(0), "empty": []any{}}}); e != nil {
		t.Fatal(e, string(op.OutputSchema))
	}
}
