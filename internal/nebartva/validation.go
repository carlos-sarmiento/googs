package nebartva

import (
	"context"
	"encoding/json"

	"github.com/carlos-sarmiento/nebartva/go/nebartvaresource"

	"github.com/carlos-sarmiento/googs/internal/core"
)

// Session grant TTL bounds. maxGrantTTLSeconds is well inside Nebartva's
// finite TTL ceiling, so it is always a valid max_ttl_seconds reply.
const (
	minGrantTTLSeconds = 300
	maxGrantTTLSeconds = 259200
)

// ValidationPolicy accepts exact account-bound, finite session grants: a
// known googs.<product>.<effect> type with payload {resource: googs,
// profile, account_id: google:<subject>} for a configured account, for 300
// to 259200 seconds. Standing is checked before scope, because Nebartva only
// sends standing requests at agent scope and standing_unsupported tells the
// agent to retry as a finite session grant.
func ValidationPolicy(profile string, accounts map[string]core.Account, capabilities map[string]bool) nebartvaresource.ValidationPolicy {
	return func(_ context.Context, request nebartvaresource.ValidationRequest) (nebartvaresource.ValidationResult, error) {
		var payload map[string]string
		if !capabilities[request.Type] || json.Unmarshal(request.Payload, &payload) != nil || len(payload) != 3 || payload["resource"] != "googs" || payload["profile"] != profile || !knownAccount(accounts, payload["account_id"]) {
			return nebartvaresource.Reject(nebartvaresource.RejectCapabilityInvalid), nil //nolint:nilerr // an unparseable payload is a policy rejection answered to the authority, not a handler failure.
		}

		requested := request.Requested
		if requested.Standing {
			return nebartvaresource.Reject(nebartvaresource.RejectStandingUnsupported), nil
		}

		if requested.Scope != nebartvaresource.ScopeSession {
			return nebartvaresource.Reject(nebartvaresource.RejectScopeUnsupported), nil
		}

		if ttl := *requested.TTLSeconds; ttl < minGrantTTLSeconds || ttl > maxGrantTTLSeconds {
			return nebartvaresource.RejectTTL(maxGrantTTLSeconds), nil
		}

		return nebartvaresource.Accept(nebartvaresource.Acceptance{
			CanonicalType:    request.Type,
			CanonicalPayload: payload,
			Display:          nebartvaresource.Display{Title: "Google product access", Summary: "Allow the requesting session to use the selected account-bound capability."},
		}), nil
	}
}

func knownAccount(accounts map[string]core.Account, accountID string) bool {
	for _, a := range accounts {
		if "google:"+a.Subject == accountID {
			return true
		}
	}

	return false
}
