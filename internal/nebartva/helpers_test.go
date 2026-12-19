package nebartva

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"
)

// testClient builds a client for a synthetic TLS authority.
func testClient(t *testing.T, authority *httptest.Server) *Client {
	t.Helper()

	config, err := nebartvaresource.LoadConfig(map[string]any{
		"authority_url": authority.URL, "service_id": "googs",
		"service_token": "secret-" + strings.Repeat("s", 32), "validation_token": strings.Repeat("v", 32),
	})
	if err != nil {
		t.Fatal(err)
	}

	return New(config, nebartvaresource.WithTransport(authority.Client().Transport))
}
