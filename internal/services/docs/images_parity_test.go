package docs

import "testing"

func TestDocsImagesFieldReviewsMatchSchemas(t *testing.T) {
	assertParityReviewsQualified(t, "../../../testdata/parity-evidence/docs-images-parity-reviews.json")
}
