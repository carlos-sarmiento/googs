// Package browserauth reads the identity a forward-auth reverse proxy puts in
// request headers (Authelia, Authentik, oauth2-proxy and similar). It
// implements no login, cookies, OIDC client or browser session store.
package browserauth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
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
	TrustedProxyIPs []string `yaml:"trusted_proxy_ips"`
	AllowedGroups   []string `yaml:"allowed_groups"`
	Directory       string   `yaml:"directory"`
	// Headers is optional; each unset name takes its default.
	Headers Headers `yaml:"headers"`
}

// Headers names the identity headers the proxy sets. User and Groups must be
// on every console request; Name is read when present, and "none" turns it
// off. GroupSeparator splits the groups header.
type Headers struct {
	User           string `yaml:"user"`            // default Remote-User
	Name           string `yaml:"name"`            // default Remote-Name
	Groups         string `yaml:"groups"`          // default Remote-Groups
	GroupSeparator string `yaml:"group_separator"` // default ","
}

// DefaultHeaders are the names Authelia sends.
var DefaultHeaders = Headers{User: "Remote-User", Name: "Remote-Name", Groups: "Remote-Groups", GroupSeparator: ","}

// resolved fills unset header names with their defaults. A Name of "none"
// becomes empty, which turns the display name off.
func (h Headers) resolved() Headers {
	out := h
	if out.User == "" {
		out.User = DefaultHeaders.User
	}

	switch out.Name {
	case "":
		out.Name = DefaultHeaders.Name
	case "none":
		out.Name = ""
	}

	if out.Groups == "" {
		out.Groups = DefaultHeaders.Groups
	}

	if out.GroupSeparator == "" {
		out.GroupSeparator = DefaultHeaders.GroupSeparator
	}

	return out
}

// LoginEnabled reports whether human console login is configured. A
// proxy-only configuration (trusted_proxy_ips without allowed_groups) serves
// MCP from the proxy peer and denies every console request.
func (c Config) LoginEnabled() bool {
	return len(c.TrustedProxyIPs) > 0 && len(c.AllowedGroups) > 0
}

var (
	errLoginNeedsProxyAndGroups = errors.New("browser login requires trusted_proxy_ips and allowed_groups")
	errInvalidHeaderName        = errors.New("browser.headers: invalid header name")
	errInvalidNameHeader        = errors.New("browser.headers.name: invalid header name")
	errInvalidGroupSeparator    = errors.New("browser.headers.group_separator must be one of , | ; or a space")
	errProxyZoneID              = errors.New("browser proxy must be an IP address without an IPv6 zone ID")
	errProxyNotIP               = errors.New("browser proxy must be an IP address")
	errInvalidAllowedGroup      = errors.New("invalid browser allowed group")
)

var (
	groupName  = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

func (c Config) Validate() error {
	// trusted_proxy_ips alone is a valid proxy-only configuration: it admits the
	// reverse proxy peer on MCP while human login stays off. Login needs both
	// trusted_proxy_ips and allowed_groups.
	if len(c.AllowedGroups) > 0 && len(c.TrustedProxyIPs) == 0 {
		return errLoginNeedsProxyAndGroups
	}

	h := c.Headers.resolved()
	for _, n := range []string{h.User, h.Groups} {
		if !headerName.MatchString(n) {
			return errInvalidHeaderName
		}
	}

	if h.Name != "" && !headerName.MatchString(h.Name) {
		return errInvalidNameHeader
	}

	switch h.GroupSeparator {
	case ",", "|", ";", " ":
	default:
		return errInvalidGroupSeparator
	}

	for _, v := range c.TrustedProxyIPs {
		// Reject an IPv6 zone ID before parsing: netip.ParseAddr keeps the zone
		// and the Unmap used for comparison would hide it, so a configured
		// fe80::1%eth0 could silently stop ever matching a peer. A zone is
		// meaningless for a socket peer the service reaches across a network.
		if strings.Contains(v, "%") {
			return errProxyZoneID
		}

		if _, e := netip.ParseAddr(v); e != nil {
			return errProxyNotIP
		}
	}

	for _, v := range c.AllowedGroups {
		if !groupName.MatchString(v) {
			return errInvalidAllowedGroup
		}
	}

	return nil
}

// Auth reads the proxy's identity headers. Trust is the exact proxy
// socket peer in Config.TrustedProxyIPs, compared against the real connection
// address in RemoteAddr: nothing here reads X-Forwarded-For or Forwarded, and
// the listener must not rewrite the client address from them either. The
// request Host is never compared, because the service is reachable only through
// the proxy and a Host check adds aliases, internal names and ports as failure
// modes without adding trust. The proxy must remove any copies of the identity
// headers that clients send.
type Auth struct {
	Config  Config
	headers Headers
	// Origin is the canonical public origin (see CanonicalOrigin) that browser
	// write requests must present for CSRF.
	Origin string
	key    [32]byte
}
type Human struct {
	Subject string `json:"subject"`
	Name    string `json:"name"`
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
	a := &Auth{Config: c, Origin: canonical, headers: c.Headers.resolved()}

	if _, e = rand.Read(a.key[:]); e != nil {
		return a, fmt.Errorf("%w", e)
	}

	return a, nil
}

func Single(h http.Header, name string) string {
	v := h.Values(name)
	if len(v) != 1 || v[0] == "" || len(v[0]) > 8192 || strings.ContainsFunc(v[0], func(r rune) bool { return r < 33 || r > 126 }) {
		return ""
	}

	return v[0]
}

// Verify admits a proxy-authenticated human only when the real socket peer is
// a configured proxy. r.RemoteAddr is the connection address as the listener
// saw it; X-Forwarded-For and Forwarded are deliberately ignored, so a client
// cannot claim a trusted peer by setting them.
func (a *Auth) Verify(r *http.Request) (Human, error) {
	deny := core.E("authentication_required", 401, "sign in through the reverse proxy")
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

	if !trusted {
		return Human{}, deny
	}

	h := Human{Subject: Single(r.Header, a.headers.User)}
	if h.Subject == "" {
		return Human{}, deny
	}

	values := r.Header.Values(a.headers.Groups)
	if len(values) != 1 || len(values[0]) > 8192 {
		return Human{}, deny
	}

	groups := []string{}
	if strings.TrimSpace(values[0]) != "" {
		groups = strings.Split(values[0], a.headers.GroupSeparator)
	}

	if len(groups) > 32 {
		return Human{}, deny
	}
	allowed := false
	seen := map[string]bool{}

	for _, g := range groups {
		g = strings.TrimSpace(g)
		if !groupName.MatchString(g) || seen[g] {
			return Human{}, deny
		}
		seen[g] = true
		allowed = allowed || slices.Contains(a.Config.AllowedGroups, g)
	}

	if !allowed {
		return Human{}, core.E("group_not_allowed", 403, "membership in an allowed admin group is required")
	}

	if a.headers.Name != "" {
		h.Name = displayName(r.Header, a.headers.Name)
	}

	return h, nil
}

// displayName accepts plain UTF-8 ("Alice Smith") or a percent-encoded value,
// as proxies differ. It is display text only.
func displayName(h http.Header, name string) string {
	v := h.Values(name)
	if len(v) != 1 || len(v[0]) > 256 {
		return ""
	}

	n := v[0]
	if strings.Contains(n, "%") {
		u, e := url.PathUnescape(n)
		if e != nil {
			return ""
		}
		n = u
	}

	if n == "" || !utf8.ValidString(n) || n != strings.TrimSpace(n) {
		return ""
	}

	if strings.ContainsFunc(n, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return ""
	}

	return n
}

func (a *Auth) csrf(h Human, expiry string) string {
	mac := hmac.New(sha256.New, a.key[:])
	b, _ := json.Marshal([]string{"googs-csrf/v2", a.Origin, h.Subject, expiry})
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
