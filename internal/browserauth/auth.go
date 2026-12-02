// Package browserauth validates the forward-auth proxy contract.
// It implements no login, cookies, OIDC client or browser session store.
package browserauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlos-sarmiento/googs/internal/core"
)

type Config struct {
	Issuer          string   `yaml:"issuer"`
	TrustedProxyIPs []string `yaml:"trusted_proxy_ips"`
	AllowedGroups   []string `yaml:"allowed_groups"`
	Directory       string   `yaml:"directory"`
}

// LoginEnabled reports whether human console login is configured. A
// proxy-only configuration (trusted_proxy_ips without issuer and groups) serves
// MCP from the proxy peer and denies every console request.
func (c Config) LoginEnabled() bool {
	return c.Issuer != "" && len(c.TrustedProxyIPs) > 0 && len(c.AllowedGroups) > 0
}

var groupName = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)

func (c Config) Validate() error {
	// trusted_proxy_ips alone is a valid proxy-only configuration: it admits the
	// reverse proxy peer on MCP while human login stays off. Login needs all three of
	// issuer, trusted_proxy_ips and allowed_groups.
	if c.Issuer != "" || len(c.AllowedGroups) > 0 {
		u, e := url.Parse(c.Issuer)
		if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("browser.issuer must be an HTTPS issuer")
		}
		if len(c.TrustedProxyIPs) == 0 || len(c.AllowedGroups) == 0 {
			return errors.New("browser login requires trusted_proxy_ips and allowed_groups")
		}
	}
	for _, v := range c.TrustedProxyIPs {
		// Reject an IPv6 zone ID before parsing: netip.ParseAddr keeps the zone
		// and the Unmap used for comparison would hide it, so a configured
		// fe80::1%eth0 could silently stop ever matching a peer. A zone is
		// meaningless for a socket peer the service reaches across a network.
		if strings.Contains(v, "%") {
			return errors.New("browser proxy must be an IP address without an IPv6 zone ID")
		}
		if _, e := netip.ParseAddr(v); e != nil {
			return errors.New("browser proxy must be an IP address")
		}
	}
	for _, v := range c.AllowedGroups {
		if !groupName.MatchString(v) {
			return errors.New("invalid browser allowed group")
		}
	}
	return nil
}

// Auth validates the gateway identity contract. Trust is the exact proxy
// socket peer in Config.TrustedProxyIPs, compared against the real connection
// address in RemoteAddr: nothing here reads X-Forwarded-For or Forwarded, and
// the listener must not rewrite the client address from them either. The
// request Host is never compared, because the service is reachable only through
// the proxy and a Host check adds aliases, internal names and ports as failure
// modes without adding trust.
type Auth struct {
	Config Config
	// Origin is the canonical public origin (see CanonicalOrigin) that browser
	// write requests must present for CSRF.
	Origin string
	key    [32]byte
}
type Human struct {
	Subject string `json:"subject"`
	Name    string `json:"name"`
	Session string `json:"-"`
}

// New fails closed on a malformed browser configuration or a public origin
// that has no canonical HTTPS serialization, so no request can ever be judged
// against an Origin string that no browser could send.
func New(c Config, origin string) (*Auth, error) {
	if e := c.Validate(); e != nil {
		return nil, e
	}
	canonical, e := CanonicalOrigin(origin)
	if e != nil {
		return nil, e
	}
	a := &Auth{Config: c, Origin: canonical}
	_, e = rand.Read(a.key[:])
	return a, e
}

func Single(h http.Header, name string) string {
	v := h.Values(name)
	if len(v) != 1 || v[0] == "" || len(v[0]) > 8192 || strings.ContainsFunc(v[0], func(r rune) bool { return r < 33 || r > 126 }) {
		return ""
	}
	return v[0]
}

// Verify admits a gateway-authenticated human only when the real socket peer is
// a configured proxy. r.RemoteAddr is the connection address as the listener
// saw it; X-Forwarded-For and Forwarded are deliberately ignored, so a client
// cannot claim a trusted peer by setting them.
func (a *Auth) Verify(r *http.Request) (Human, error) {
	deny := core.E("authentication_required", 401, "sign in through the authentication gateway")
	if !a.Config.LoginEnabled() {
		return Human{}, deny
	}
	if len(r.Header.Values("Proxy-Authorization")) > 0 || len(r.Header.Values("Authorization")) > 0 || len(r.Header.Values("Nebartva-Request")) > 0 || len(r.Header.Values("Agent-Session")) > 0 {
		return Human{}, deny
	}
	peer, e := netip.ParseAddrPort(r.RemoteAddr)
	if e != nil {
		return Human{}, deny
	}
	trusted := false
	for _, raw := range a.Config.TrustedProxyIPs {
		ip, _ := netip.ParseAddr(raw)
		trusted = trusted || ip.Unmap() == peer.Addr().Unmap()
	}
	if !trusted || Single(r.Header, "Remote-Kind") != "human" || Single(r.Header, "Remote-Issuer") != a.Config.Issuer {
		return Human{}, deny
	}
	h := Human{Subject: Single(r.Header, "Remote-User"), Session: Single(r.Header, "Remote-Session")}
	if h.Subject == "" || h.Session == "" {
		return Human{}, deny
	}
	values := r.Header.Values("Remote-Groups")
	if len(values) != 1 || len(values[0]) > 8192 {
		return Human{}, deny
	}
	groups := []string{}
	if values[0] != "" {
		groups = strings.Split(values[0], ",")
	}
	if len(groups) > 32 {
		return Human{}, deny
	}
	allowed := false
	seen := map[string]bool{}
	for _, g := range groups {
		if !groupName.MatchString(g) || seen[g] {
			return Human{}, deny
		}
		seen[g] = true
		allowed = allowed || slices.Contains(a.Config.AllowedGroups, g)
	}
	if !allowed {
		return Human{}, core.E("group_not_allowed", 403, "membership in an allowed admin group is required")
	}
	if names := r.Header.Values("Remote-Name"); len(names) == 1 && len(names[0]) <= 256 {
		n, e := url.PathUnescape(names[0])
		if e == nil && utf8.ValidString(n) && !strings.ContainsFunc(n, unicode.IsControl) {
			h.Name = n
		}
	}
	return h, nil
}

func (a *Auth) csrf(h Human, expiry string) string {
	mac := hmac.New(sha256.New, a.key[:])
	b, _ := json.Marshal([]string{a.Origin, a.Config.Issuer, h.Subject, h.Session, expiry})
	mac.Write(b)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *Auth) CSRF(h Human) string {
	expiry := strconv.FormatInt(time.Now().Add(30*time.Minute).Unix(), 10)
	return expiry + "." + a.csrf(h, expiry)
}

func (a *Auth) CheckCSRF(r *http.Request, h Human) error {
	deny := core.E("csrf_rejected", 403, "refresh the page and submit this change again")
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != a.Origin {
		return deny
	}
	if sites := r.Header.Values("Sec-Fetch-Site"); len(sites) > 0 && (len(sites) != 1 || sites[0] != "same-origin") {
		return deny
	}
	token := Single(r.Header, "X-CSRF-Token")
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return deny
	}
	expiry, e := strconv.ParseInt(parts[0], 10, 64)
	if e != nil || expiry < time.Now().Unix() || expiry > time.Now().Add(31*time.Minute).Unix() || !hmac.Equal([]byte(parts[1]), []byte(a.csrf(h, parts[0]))) {
		return deny
	}
	return nil
}
