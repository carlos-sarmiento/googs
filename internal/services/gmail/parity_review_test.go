package gmail

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/parity"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func TestGmailParityReviewsAnalyze(t *testing.T) {
	var inv parity.Inventory

	data, e := os.ReadFile("../../../testdata/parity-evidence/operation-inventory.json")
	if e != nil {
		t.Fatal(e)
	}

	if e = json.Unmarshal(data, &inv); e != nil {
		t.Fatal(e)
	}
	var reviews map[string]parity.Review

	data, e = os.ReadFile("../../../testdata/parity-evidence/gmail-parity-reviews.json")
	if e != nil {
		t.Fatal(e)
	}

	if e = json.Unmarshal(data, &reviews); e != nil {
		t.Fatal(e)
	}

	r := registry.New()
	if registerErr := (&Service{}).Register(r); registerErr != nil {
		t.Fatal(registerErr)
	}

	report, e := parity.Analyze(inv, r, reviews)
	if e != nil {
		t.Fatal(e)
	}

	for _, row := range report.Operations {
		if _, ok := reviews[row.ID]; ok && row.State != "qualified" {
			t.Errorf("%s: %v", row.ID, row.Gaps)
		}
	}

	if report.Qualified != len(reviews) {
		t.Fatalf("qualified %d/%d", report.Qualified, len(reviews))
	}
}
