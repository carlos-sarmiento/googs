package docs

import "testing"

func TestDocsCompositeFieldReviewsMatchSchemas(t *testing.T) {
	assertParityReviewsQualified(t, "../../../testdata/parity-evidence/docs-insert-parity-reviews.json")
}
