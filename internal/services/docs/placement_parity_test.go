package docs

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestDocsPlacementFieldReviewsMatchSchemas(t *testing.T) {
	b, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}
	var inv parity.Inventory
	if e = json.Unmarshal(b, &inv); e != nil {
		t.Fatal(e)
	}
	b, e = os.ReadFile("../../../testdata/parity-evidence/docs-placement-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}
	var reviews map[string]parity.Review
	if e = json.Unmarshal(b, &reviews); e != nil {
		t.Fatal(e)
	}
	r := registry.New()
	if e = (&Service{}).Register(r); e != nil {
		t.Fatal(e)
	}
	report, e := parity.Analyze(inv, r, reviews)
	if e != nil {
		t.Fatal(e)
	}
	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" {
			t.Error(row.ID, row.Gaps)
		}
	}
	if report.Qualified != len(reviews) {
		t.Fatal("qualification count", report.Qualified, len(reviews))
	}
}
