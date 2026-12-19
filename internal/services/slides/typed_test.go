package slides

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

var typedCases = []struct{ id, operation, request string }{
	{"slides.new-slide", "createSlide", `{"objectId":"slide_new","insertionIndex":0,"slideLayoutReference":{"predefinedLayout":"BLANK"}}`},
	{"slides.element.create-line", "createLine", `{"objectId":"line_new","category":"STRAIGHT","elementProperties":{"pageObjectId":"slide","size":{"width":{"magnitude":100,"unit":"PT"},"height":{"magnitude":20,"unit":"PT"}},"transform":{"scaleX":1,"scaleY":1,"translateX":0,"translateY":20,"unit":"PT"}}}`},
	{"slides.element.create-shape", "createShape", `{"objectId":"shape_new","shapeType":"RECTANGLE","elementProperties":{"pageObjectId":"slide","size":{"width":{"magnitude":100,"unit":"PT"},"height":{"magnitude":20,"unit":"PT"}},"transform":{"scaleX":1,"scaleY":1,"translateX":0,"translateY":20,"unit":"PT"}}}`},
	{"slides.element.alt-text", "updatePageElementAltText", `{"objectId":"shape","title":"","description":"Accessible"}`},
	{"slides.element.group", "groupObjects", `{"groupObjectId":"group_new","childrenObjectIds":["shape1","shape2"]}`},
	{"slides.element.ungroup", "ungroupObjects", `{"objectIds":["group1","group2"]}`},
	{"slides.element.transform", "updatePageElementTransform", `{"objectId":"shape","applyMode":"ABSOLUTE","transform":{"scaleX":0,"scaleY":1,"shearX":0,"shearY":0,"translateX":0,"translateY":10,"unit":"PT"}}`},
	{"slides.element.z-order", "updatePageElementsZOrder", `{"pageElementObjectIds":["shape1","shape2"],"operation":"BRING_TO_FRONT"}`},
	{"slides.style-text", "updateTextStyle", `{"objectId":"shape","style":{"bold":false,"italic":true,"underline":false,"fontFamily":"Arial","fontSize":{"magnitude":12,"unit":"PT"},"foregroundColor":{"opaqueColor":{"rgbColor":{"red":1,"green":0,"blue":0}}}},"fields":"bold,italic,underline,fontFamily,fontSize,foregroundColor","textRange":{"type":"FIXED_RANGE","startIndex":0,"endIndex":5}}`},
	{"slides.paragraph-style", "updateParagraphStyle", `{"objectId":"table","cellLocation":{"rowIndex":0,"columnIndex":0},"style":{"alignment":"CENTER","direction":"LEFT_TO_RIGHT","indentStart":{"magnitude":0,"unit":"PT"},"indentEnd":{"magnitude":0,"unit":"PT"},"indentFirstLine":{"magnitude":0,"unit":"PT"},"spaceAbove":{"magnitude":0,"unit":"PT"},"spaceBelow":{"magnitude":0,"unit":"PT"},"lineSpacing":100},"fields":"alignment,direction,indentStart,indentEnd,indentFirstLine,spaceAbove,spaceBelow,lineSpacing","textRange":{"type":"ALL"}}`},
	{"slides.link", "updateTextStyle", `{"objectId":"shape","style":{"link":null},"fields":"link","textRange":{"type":"ALL"}}`},
	{"slides.table.create", "createTable", `{"objectId":"table_new","rows":3,"columns":2,"elementProperties":{"pageObjectId":"slide"}}`},
	{"slides.table.merge", "mergeTableCells", `{"objectId":"table","tableRange":{"location":{"rowIndex":0,"columnIndex":0},"rowSpan":2,"columnSpan":2}}`},
	{"slides.table.unmerge", "unmergeTableCells", `{"objectId":"table","tableRange":{"location":{"rowIndex":0,"columnIndex":0},"rowSpan":2,"columnSpan":2}}`},
	{"slides.table.border.style", "updateTableBorderProperties", `{"objectId":"table","tableRange":{"location":{"rowIndex":0,"columnIndex":0},"rowSpan":2,"columnSpan":2},"borderPosition":"ALL","tableBorderProperties":{"dashStyle":"SOLID","weight":{"magnitude":1,"unit":"PT"},"tableBorderFill":{"solidFill":{"alpha":0,"color":{"rgbColor":{"red":1,"green":0,"blue":0}}}}},"fields":"dashStyle,weight,tableBorderFill"}`},
	{"slides.table.column.insert", "insertTableColumns", `{"tableObjectId":"table","cellLocation":{"rowIndex":0,"columnIndex":0},"number":2,"insertRight":false}`},
	{"slides.table.column.delete", "deleteTableColumn", `{"tableObjectId":"table","cellLocation":{"rowIndex":0,"columnIndex":0}}`},
	{"slides.table.column.size", "updateTableColumnProperties", `{"objectId":"table","columnIndices":[0],"tableColumnProperties":{"columnWidth":{"magnitude":32,"unit":"PT"}},"fields":"columnWidth"}`},
	{"slides.table.row.insert", "insertTableRows", `{"tableObjectId":"table","cellLocation":{"rowIndex":0,"columnIndex":0},"number":2,"insertBelow":false}`},
	{"slides.table.row.delete", "deleteTableRow", `{"tableObjectId":"table","cellLocation":{"rowIndex":0,"columnIndex":0}}`},
	{"slides.table.row.size", "updateTableRowProperties", `{"objectId":"table","rowIndices":[0],"tableRowProperties":{"minRowHeight":{"magnitude":0,"unit":"PT"}},"fields":"minRowHeight"}`},
}

func TestTypedOperationPlansAndProviderRequests(t *testing.T) {
	for _, tc := range typedCases {
		t.Run(tc.id, func(t *testing.T) {
			calls := 0
			var body struct {
				Requests     []map[string]json.RawMessage `json:"requests"`
				WriteControl map[string]string            `json:"writeControl"`
			}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++

				if r.Method != "POST" || r.URL.Path != "/v1/presentations/deck:batchUpdate" {
					t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
				}

				if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
					t.Error(e)
				}

				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"presentationId":"deck"}`)
			}))
			defer srv.Close()
			s := Service{Accounts: provider{srv.Client()}, Endpoint: srv.URL + "/"}

			r := registry.New()
			if e := s.Register(r); e != nil {
				t.Fatal(e)
			}

			d, ok := r.Operation(tc.id)
			if !ok {
				t.Fatal("unregistered")
			}
			args := map[string]any{"account": "p", "presentation_id": "deck", "plan_only": true, "request": json.RawMessage(tc.request), "required_revision_id": "rev"}

			raw, _ := json.Marshal(args)
			if e := d.Validate(raw); e != nil {
				t.Fatal(e)
			}

			_, effect, e := d.Resolve(raw)
			if e != nil || effect != "read" {
				t.Fatal("plan must resolve read")
			}

			result, e := d.Invoke(context.Background(), core.Access{}, raw)
			if e != nil {
				t.Fatal(e)
			}

			plan := result.(PreparedBatch)
			if plan.Applied || calls != 0 || len(plan.Requests) != 1 {
				t.Fatal("plan wrote provider")
			}
			args["plan_only"] = false
			args["request_id"] = "a65b60dd-7b21-4b6a-8727-a1b74925bb0b"

			raw, _ = json.Marshal(args)
			if validateErr := d.Validate(raw); validateErr != nil {
				t.Fatal(validateErr)
			}

			_, effect, e = d.Resolve(raw)
			if e != nil || effect != d.Effect || effect == "read" {
				t.Fatal("apply must require effect policy")
			}

			if _, e = d.Invoke(context.Background(), core.Access{}, raw); e != nil {
				t.Fatal(e)
			}

			if calls != 1 || len(body.Requests) != 1 || body.WriteControl["requiredRevisionId"] != "rev" {
				t.Fatal("request not one guarded batch")
			}

			var want, got any
			if e = json.Unmarshal([]byte(tc.request), &want); e != nil {
				t.Fatal(e)
			}

			if e = json.Unmarshal(body.Requests[0][tc.operation], &got); e != nil {
				t.Fatal(e)
			}

			if !reflect.DeepEqual(want, got) {
				t.Fatalf("provider request lost fields: want %s got %s", tc.request, body.Requests[0][tc.operation])
			}
		})
	}
}
