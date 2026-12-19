package parity

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlos-sarmiento/googs/internal/core"
	"github.com/carlos-sarmiento/googs/internal/registry"
)

func fixture(t *testing.T) (Inventory, *registry.Registry) {
	t.Helper()
	r := registry.New()

	err := registry.Add(r, registry.Descriptor{ID: "photos.get", Name: "photos_get", Product: "photos", Effect: "read", Sources: []string{"photos.get"}}, func(context.Context, core.Access, struct {
		ID string `json:"media_item_id"`
	},
	) (struct{}, error) {
		return struct{}{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return Inventory{Count: 1, Operations: []Operation{{ID: "photos.get", Positionals: []Field{{Name: "mediaItemId"}}}}}, r
}

func TestRegistrationCannotQualifyParity(t *testing.T) {
	inv, r := fixture(t)

	got, err := Analyze(inv, r, nil)
	if err != nil {
		t.Fatal(err)
	}

	if got.Registered != 1 || got.Qualified != 0 || got.ReleaseReady {
		t.Fatalf("registration incorrectly qualified: %+v", got)
	}
}

func TestCompleteReviewAndRegression(t *testing.T) {
	inv, r := fixture(t)
	reviews := map[string]Review{"photos.get": {Fields: map[string]FieldReview{"argument:mediaItemId": {Target: "media_item_id", Rationale: "same opaque identifier"}}, WorkflowTests: []string{"photos_test.go#TestGet"}, PolicyTests: []string{"photos_test.go#TestDenied"}}}

	report, err := Analyze(inv, r, reviews)
	if err != nil || !report.ReleaseReady {
		t.Fatalf("%+v %v", report, err)
	}

	inv.Operations[0].Flags = append(inv.Operations[0].Flags, Field{Name: "new-provider-option"})

	report, err = Analyze(inv, r, reviews)
	if err != nil || report.ReleaseReady {
		t.Fatalf("new field did not fail gate: %+v %v", report, err)
	}
}

func TestRejectInvalidSourceMappings(t *testing.T) {
	inv, r := fixture(t)

	inv.Operations[0].ID = "photos.unknown"
	if _, err := Analyze(inv, r, nil); err == nil {
		t.Fatal("accepted unknown source mapping")
	}
	inv, r = fixture(t)
	inv.Operations = append(inv.Operations, inv.Operations[0])

	inv.Count++
	if _, err := Analyze(inv, r, nil); err == nil {
		t.Fatal("accepted duplicate source")
	}
}

func TestRejectStaleFieldAndMissingEvidence(t *testing.T) {
	inv, r := fixture(t)
	review := Review{Fields: map[string]FieldReview{"argument:mediaItemId": {Target: "missing", Rationale: "renamed"}, "flag:stale": {Rationale: "removed"}}}

	report, err := Analyze(inv, r, map[string]Review{"photos.get": review})
	if err != nil {
		t.Fatal(err)
	}

	if report.ReleaseReady || len(report.Operations[0].Gaps) != 4 {
		t.Fatalf("%+v", report)
	}
}

func TestEvidenceMustExist(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sample_test.go"), []byte("package sample\nimport \"testing\"\nfunc TestWorks(t *testing.T) { t.Log(\"works\") }\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, ref := range []string{"sample_test.go#TestWorks", "sample_test.go#TestMissing", "../sample_test.go#TestWorks", "sample_test.go", "missing_test.go#TestWorks"} {
		err := ValidateEvidence(dir, map[string]Review{"sample": {WorkflowTests: []string{ref}}})
		if (err == nil) != (ref == "sample_test.go#TestWorks") {
			t.Fatalf("%s: %v", ref, err)
		}
	}
}

func TestOperatorDispositionCannotWaiveBusinessOperations(t *testing.T) {
	inv, r := fixture(t)

	review := Review{Disposition: "operator_only", Rationale: "local daemon", PolicyTests: []string{"policy_test.go#TestExcluded"}}
	if _, err := Analyze(inv, r, map[string]Review{"photos.get": review}); err == nil {
		t.Fatal("business operation waived")
	}
	inv.Operations[0].ID = "drive.changes.serve"

	report, err := Analyze(inv, registry.New(), map[string]Review{"drive.changes.serve": review})
	if err != nil || !report.ReleaseReady || report.Qualified != 0 || report.OperatorOnly != 1 {
		t.Fatalf("%+v %v", report, err)
	}

	review.PolicyTests = nil
	if _, err := Analyze(inv, registry.New(), map[string]Review{"drive.changes.serve": review}); err == nil {
		t.Fatal("operator boundary without evidence accepted")
	}
}

func TestNonGoogleDispositionCannotHideBridgeOrProviderOperations(t *testing.T) {
	review := Review{Disposition: "out_of_scope_non_google", Rationale: "separate external tracking worker", PolicyTests: []string{"policy_test.go#TestExcluded"}}

	for _, tc := range []struct {
		id            string
		bridge, valid bool
	}{{"gmail.track.opens", false, true}, {"gmail.track.status", false, true}, {"gmail.track.opens", true, false}, {"photos.get", false, false}} {
		inv := Inventory{Count: 1, Operations: []Operation{{ID: tc.id, Bridge: tc.bridge}}}

		report, err := Analyze(inv, registry.New(), map[string]Review{tc.id: review})
		if (err == nil) != tc.valid {
			t.Fatalf("%+v: %v", tc, err)
		}

		if tc.valid && (!report.ReleaseReady || report.Qualified != 0 || report.OutOfScope != 1) {
			t.Fatalf("incorrect exclusion counts: %+v", report)
		}
	}
}
