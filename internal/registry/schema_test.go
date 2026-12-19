package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/api/docs/v1"
	"google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestSDKSchemaSkipsTransportFieldsAndSupportsRecursion(t *testing.T) {
	r := New()
	type input struct {
		AccountInput
		Request sheets.AddSheetRequest `json:"request"`
	}

	if err := Add(r, Descriptor{ID: "sheets.tabs.add", Name: "sheets_tabs_add", Product: "sheets", Effect: "write"}, func(context.Context, core.Access, input) (*docs.Document, error) { return &docs.Document{}, nil }); err != nil {
		t.Fatal(err)
	}

	op, _ := r.Get("sheets_tabs_add")
	if err := op.Validate(json.RawMessage(`{"account":"p","request":{"properties":{"title":"Tab"}}}`)); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(op.InputSchema), "HTTPStatusCode") || strings.Contains(string(op.OutputSchema), "HTTPStatusCode") {
		t.Fatal("transport internals exposed in schema")
	}

	for _, body := range []string{
		`{"account":"p","request":{"properties":{"unknown":"Tab"}}}`,
		`{"account":"p","request":{"properties":{"title":1}}}`,
	} {
		if err := op.Validate(json.RawMessage(body)); err == nil {
			t.Fatal("invalid nested provider field accepted", body)
		}
	}
}

func TestRecursiveInputSchema(t *testing.T) {
	type node struct {
		Value    string  `json:"value"`
		Children []*node `json:"children,omitempty"`
	}

	r := New()
	if err := Add(r, Descriptor{ID: "test", Name: "test", Effect: "read"}, func(context.Context, core.Access, node) (node, error) { return node{}, nil }); err != nil {
		t.Fatal(err)
	}

	op, _ := r.Get("test")
	if err := op.Validate(json.RawMessage(`{"value":"a","children":[{"value":"b"}]}`)); err != nil {
		t.Fatal(err)
	}

	if err := op.Validate(json.RawMessage(`{"value":"a","children":[{"value":1}]}`)); err == nil {
		t.Fatal("recursive child schema was erased")
	}
}

func TestCachedContractsConcurrentValidationAndIsolation(t *testing.T) {
	t.Parallel()

	type input struct {
		Value string `json:"value"`
	}

	for i := 0; i < 24; i++ {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()

			r := New()
			if err := Add(r, Descriptor{ID: "cached", Name: "cached", Effect: "read"}, func(context.Context, core.Access, input) (input, error) { return input{}, nil }); err != nil {
				t.Fatal(err)
			}

			d, _ := r.Get("cached")
			if !json.Valid(d.InputSchema) || !json.Valid(d.OutputSchema) {
				t.Fatal("cached schema mutated")
			}
			d.InputSchema[0] = '!'

			d.OutputSchema[0] = '!'
			if err := d.Validate(json.RawMessage(`{"value":"ok"}`)); err != nil {
				t.Fatal(err)
			}

			if err := d.Validate(json.RawMessage(`{"value":42}`)); err == nil {
				t.Fatal("invalid value accepted")
			}
		})
	}
}
