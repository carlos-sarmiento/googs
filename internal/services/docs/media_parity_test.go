package docs

import "testing"

func TestDocsMediaFieldReviewsMatchSchemas(t *testing.T) {
	assertParityReviewsQualified(t, "../../../testdata/parity-evidence/docs-media-parity-reviews.json")
}
