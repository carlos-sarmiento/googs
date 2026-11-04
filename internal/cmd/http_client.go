package cmd

import (
	"github.com/carlos-sarmiento/googs/internal/googleapi"
)

// outboundHTTPClient bounds response-header wait for unauthenticated
// fetches (tracking queries, media downloads, slide thumbnails).
var outboundHTTPClient = googleapi.NewBoundedHTTPClient()
