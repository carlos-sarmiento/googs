package docs

import "testing"

func TestDocsPlacementFieldReviewsMatchSchemas(t *testing.T) {
	assertParityReviewsQualified(t, "../../../testdata/parity-evidence/docs-placement-parity-reviews.json")
}
