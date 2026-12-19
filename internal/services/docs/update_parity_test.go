package docs

import "testing"

func TestDocsUpdateFieldReviewsMatchSchemas(t *testing.T) {
	assertParityReviewsQualified(t, "../../../testdata/parity-evidence/docs-update-parity-reviews.json")
}
