package adminui

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// crossSite is what sameOrigin compared when it refused a request. The rule
// is right to refuse a form whose Origin does not name this instance, but a
// bare "another site" leaves the operator of a misconfigured reverse proxy
// with nothing to go on: every form of the instance, the login's included, is
// refused. So the refusal names both sides of the comparison, on the page and
// in the log line (§6, §8).
type crossSite struct {
	// Site is Sec-Fetch-Site when the browser itself marked the request as
	// sent by another site; "" when Origin is what refused it.
	Site string
	// Mode is Sec-Fetch-Mode when a GET was refused for not being a
	// navigation; "" for a POST.
	Mode string
	// Origin is the host the Origin header names; the header as it was sent
	// when it names none ("null", or something unparsable); "" without one.
	Origin string
	// Opaque says that Origin names no host.
	Opaque bool
	// Host is the Host header: the host this instance is reached as.
	Host string
	// Forwarded is the host a trusted reverse proxy says the browser used,
	// "" when no trusted proxy forwards one.
	Forwarded string
}

// String is the refusal in sentences, for the page after "This request came
// from another site: " and for the log line.
func (c crossSite) String() string {
	reached := fmt.Sprintf("this instance is reached as %q", c.Host)
	if c.Forwarded != "" && !strings.EqualFold(c.Forwarded, c.Host) {
		reached += fmt.Sprintf(" and a trusted proxy forwards %q", c.Forwarded)
	}
	switch {
	case c.Site != "":
		// The browser decided this from the page's address and the form's
		// target, which a proxy does not change: the remedy is to use the
		// instance's own pages.
		origin := "no Origin was sent"
		if c.Origin != "" {
			origin = fmt.Sprintf("Origin names %q", c.Origin)
		}
		mode := ""
		if c.Mode != "" {
			mode = fmt.Sprintf(" with Sec-Fetch-Mode %q, which is not a navigation,", c.Mode)
		}
		return fmt.Sprintf("the browser marked it Sec-Fetch-Site %q%s and %s, while %s. Open the admin UI at its own address and use its own pages.",
			c.Site, mode, origin, reached)
	case c.Opaque:
		return fmt.Sprintf("Origin is %q, which names no site, while %s.", c.Origin, reached)
	default:
		return fmt.Sprintf("Origin names %q while %s. Behind a reverse proxy, pass Host through, or send X-Forwarded-Host and list the proxy in trusted_proxies.",
			c.Origin, reached)
	}
}

// sameOrigin reports whether a POST may reach the UI, and what it compared
// when it may not. It is the admin API's rule (internal/admin's fromATool),
// adapted to a browser being the expected client (§6):
//
//   - Sec-Fetch-Site must be absent, "none" (typed in the address bar, a
//     bookmark) or "same-origin". "same-site" is refused too: a sibling host
//     under the same domain is another origin, and the API refuses it.
//   - Origin, when present, must name this instance. The API refuses any
//     Origin because its callers are tools; a browser sends one on every
//     form POST, its own included, so here it is compared with the host the
//     request was sent to, or with the host a trusted reverse proxy says the
//     browser used (the rule the guides and the request log follow). A proxy
//     that rewrites Host must therefore pass the original on, as
//     X-Forwarded-Host from an address in trusted_proxies.
//
// The UI applies it whole to POSTs. A GET is refused only when it is not a
// navigation (see fromAPage): a navigation changes nothing and is let
// through, so that a link followed from another site (a wiki, a ticket),
// which SameSite=Strict sends without the cookie, lands signed out and goes
// to the login like any other visit (the review's ruling M4). The form token
// and SameSite=Strict are the other two layers.
func sameOrigin(r *http.Request, trusted guides.Trusted) (crossSite, bool) {
	c := crossSite{Host: r.Host}
	if _, forwarded, ok := strings.Cut(guides.HostFrom(r, trusted), "://"); ok && forwarded != r.Host {
		c.Forwarded = forwarded
	}
	origin := r.Header.Get("Origin")
	u, err := url.Parse(origin)
	switch {
	case origin == "":
	case err != nil || u.Host == "":
		c.Origin, c.Opaque = origin, true
	default:
		c.Origin = u.Host
	}
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "none", "same-origin":
	default:
		c.Site = site
		return c, false
	}
	switch {
	case origin == "":
		return c, true
	case c.Opaque:
		return c, false
	case strings.EqualFold(c.Origin, c.Host), c.Forwarded != "" && strings.EqualFold(c.Origin, c.Forwarded):
		return c, true
	}
	return c, false
}

// fromAPage reports whether a GET may reach the UI, and what was compared
// when it may not. A GET whose Sec-Fetch-Site is "cross-site" or "same-site"
// and whose Sec-Fetch-Mode is present and not "navigate" is refused: an
// <img>, a fetch or an iframe's subresource sent by another site's page. From
// a sibling host such a request carries the SameSite=Strict cookie, and a
// listing with walk=1 reads every sidecar in the store whether or not the
// page can read the answer. A navigation (Sec-Fetch-Mode "navigate"), or a
// request from a browser that sends no Sec-Fetch-* headers at all, goes
// through, and reaches the login or the operator's page as any visit does.
// Origin is not compared on a GET: that is the POST rule of sameOrigin.
func fromAPage(r *http.Request, trusted guides.Trusted) (crossSite, bool) {
	mode := r.Header.Get("Sec-Fetch-Mode")
	if mode == "" || mode == "navigate" {
		return crossSite{}, true
	}
	c, _ := sameOrigin(r, trusted)
	if c.Site == "" {
		return c, true
	}
	c.Mode = mode
	return c, false
}

// validToken reports whether a submitted form token is the session's. The
// comparison is constant-time, and an empty session token accepts nothing:
// a request that has no session can never pass by submitting no token.
func validToken(session, submitted string) bool {
	return session != "" && subtle.ConstantTimeCompare([]byte(session), []byte(submitted)) == 1
}
