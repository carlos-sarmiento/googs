package registry

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/sheets/v4"

	"github.com/carlos-sarmiento/googs/internal/core"
)

func TestSDKExplicitZeroFalseEmptyAndNullSurviveInvocation(t *testing.T) {
	type input struct {
		AccountInput
		Requests []*sheets.Request `json:"requests"`
	}

	r := New()
	if err := Add(r, Descriptor{ID: "sheets.batch", Name: "batch", Effect: "write"}, func(_ context.Context, _ core.Access, in input) (json.RawMessage, error) {
		return json.Marshal(in.Requests)
	}); err != nil {
		t.Fatal(err)
	}
	d, _ := r.Get("batch")
	raw := json.RawMessage(`{"account":"p","requests":[{"addSheet":{"properties":{"title":"","index":0,"hidden":false,"gridProperties":{"frozenRowCount":0}}}},{"repeatCell":{"range":{"sheetId":0},"cell":{"userEnteredValue":null,"textFormatRuns":[],"userEnteredFormat":{"textFormat":{"bold":false}}},"fields":"userEnteredValue,textFormatRuns,userEnteredFormat.textFormat.bold"}}]}`)

	value, err := d.Invoke(context.Background(), core.Access{}, raw)
	if err != nil {
		t.Fatal(err)
	}
	var expected struct {
		Requests any `json:"requests"`
	}
	json.Unmarshal(raw, &expected)

	var got any
	if err = json.Unmarshal(value.(json.RawMessage), &got); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, expected.Requests) {
		t.Fatalf("presence lost:\ngot %s\nwant %s", value, raw)
	}

	for _, bad := range []string{`{"account":null,"requests":[]}`, `{"account":"p","requests":[{"addSheet":{"properties":{"ForceSendFields":["Index"]}}}]}`} {
		if err := d.Validate(json.RawMessage(bad)); err == nil {
			t.Fatal("control/schema validation bypassed", bad)
		}
	}
}

func TestSDKPresenceThroughMapAndEmbeddedInput(t *testing.T) {
	type Embedded struct {
		Items map[string]sheets.SheetProperties `json:"items"`
	}
	type input struct{ Embedded }
	var in input

	raw := json.RawMessage(`{"items":{"zero":{"sheetId":0,"hidden":false}}}`)
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}

	preserveSDKPresence(reflect.ValueOf(&in), raw)

	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	json.Unmarshal(b, &got)
	json.Unmarshal(raw, &want)

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("map/embedded presence lost: %s", b)
	}
}

func TestDecodeProviderJSONRejectsSDKCaseAliases(t *testing.T) {
	for _, raw := range []string{
		`{"autoREcalc":""}`,
		`{"autoRecalc":"","AUTORecalc":""}`,
		`{"autoRecalc":"","unknown":false}`,
	} {
		var in sheets.SpreadsheetProperties
		if err := DecodeProviderJSON([]byte(raw), &in); err == nil {
			t.Fatal("SDK alias accepted", raw)
		}
	}

	for _, raw := range []string{
		`{"repeatCell":{"cell":{"userEnteredFormat":{"textFormat":{"bold":false,"BOLD":true}}}}}`,
		`{"repeatCell":{"cell":{"userEnteredFormat":{"textFormat":{"BOLD":false}}}}}`,
	} {
		var in sheets.Request
		if err := DecodeProviderJSON([]byte(raw), &in); err == nil {
			t.Fatal("nested SDK alias accepted", raw)
		}
	}

	var valid sheets.SpreadsheetProperties
	if err := DecodeProviderJSON([]byte(`{"autoRecalc":""}`), &valid); err != nil {
		t.Fatal(err)
	}

	b, err := json.Marshal(valid)
	if err != nil || string(b) != `{"autoRecalc":""}` {
		t.Fatal(string(b), err)
	}
}

func TestDecodeProviderJSONValidatesSDKValuesInsideAppContainers(t *testing.T) {
	type Embedded struct {
		Items  map[string]sheets.SpreadsheetProperties `json:"items"`
		Raw    json.RawMessage                         `json:"raw"`
		Values map[string]string                       `json:"values"`
	}
	type input struct{ Embedded }
	var in input

	raw := []byte(`{"items":{"AUTORecalc":{"autoRecalc":""}},"raw":{"BOLD":false},"values":{"BOLD":"","bold":"ok"}}`)
	if err := DecodeProviderJSON(raw, &in); err != nil {
		t.Fatal(err)
	}

	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	json.Unmarshal(b, &got)
	json.Unmarshal(raw, &want)

	if !reflect.DeepEqual(got, want) {
		t.Fatal(string(b))
	}

	if err := DecodeProviderJSON([]byte(`{"items":{"safe":{"AUTORecalc":""}}}`), &in); err == nil {
		t.Fatal("map SDK child alias accepted")
	}
	// Non-SDK embedded application fields retain encoding/json case folding.
	if err := DecodeProviderJSON([]byte(`{"VALUES":{"Upper":"fine"}}`), &in); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeProviderJSONPreservesCustomSDKWireValues(t *testing.T) {
	var in struct {
		Values googleapi.Int64s `json:"values"`
	}
	if err := DecodeProviderJSON([]byte(`{"values":["0","9223372036854775807"]}`), &in); err != nil {
		t.Fatal(err)
	}

	b, err := json.Marshal(in)
	if err != nil || string(b) != `{"values":["0","9223372036854775807"]}` {
		t.Fatal(string(b), err)
	}
}
