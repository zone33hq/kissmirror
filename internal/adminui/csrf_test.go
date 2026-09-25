package adminui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	proxy := func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	for _, tc := range []struct {
		name    string
		headers map[string]string
		remote  string
		ok      bool
	}{
		{name: "a tool sends neither header", ok: true},
		{name: "typed in the address bar", headers: map[string]string{"Sec-Fetch-Site": "none"}, ok: true},
		{name: "a form of this instance", headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://mirror.test:8080"}, ok: true},
		{name: "another site", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}},
		// A sibling host is another origin: the admin API refuses it, and so
		// does the UI.
		{name: "a sibling host", headers: map[string]string{"Sec-Fetch-Site": "same-site"}},
		{name: "another origin, no fetch metadata", headers: map[string]string{"Origin": "http://evil.test"}},
		{name: "another port", headers: map[string]string{"Origin": "http://mirror.test:9090"}},
		{name: "an opaque origin", headers: map[string]string{"Origin": "null"}},
		{name: "a malformed origin", headers: map[string]string{"Origin": "::::"}},
		// Behind a trusted reverse proxy the browser's origin is the host the
		// proxy forwards, not the one it connects to.
		{
			name:    "the host a trusted proxy forwards",
			headers: map[string]string{"Origin": "https://mirror.corp", "X-Forwarded-Host": "mirror.corp"},
			remote:  "192.0.2.1:4000", ok: true,
		},
		{
			name:    "the host an untrusted peer forwards",
			headers: map[string]string{"Origin": "https://mirror.corp", "X-Forwarded-Host": "mirror.corp"},
			remote:  "198.51.100.9:4000",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://mirror.test:8080/_admin/confirm", nil)
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			reason, ok := sameOrigin(r, proxy)
			if ok != tc.ok {
				t.Fatalf("sameOrigin = %v (%q), want %v", ok, reason, tc.ok)
			}
			// A refusal names what it compared: the host this instance is
			// reached as, and the Origin's host when there is one.
			if !ok && (reason.Host != r.Host || !strings.Contains(reason.String(), r.Host)) {
				t.Errorf("the refusal %q does not name the host %q", reason, r.Host)
			}
			if o := tc.headers["Origin"]; !ok && o != "" && !strings.Contains(reason.String(), strings.TrimPrefix(strings.TrimPrefix(o, "http://"), "https://")) {
				t.Errorf("the refusal %q does not name the origin %q", reason, o)
			}
		})
	}
}

// A GET from another site passes only as a top-level navigation:
// Sec-Fetch-Mode "navigate" with Sec-Fetch-Dest "document" or absent. Current
// browsers send "navigate" for a frame too, with Sec-Fetch-Dest "iframe" or
// "frame"; such a frame on a sibling host carries the SameSite=Strict cookie,
// so it is refused like any other subresource.
func TestFromAPageLetsThroughOnlyATopLevelNavigation(t *testing.T) {
	for _, tc := range []struct {
		name             string
		site, mode, dest string
		ok               bool
	}{
		{name: "no fetch metadata", ok: true},
		{name: "typed in the address bar", site: "none", mode: "navigate", dest: "document", ok: true},
		{name: "this instance's own frame", site: "same-origin", mode: "navigate", dest: "iframe", ok: true},
		{name: "this instance's own fetch", site: "same-origin", mode: "cors", dest: "empty", ok: true},
		{name: "a link from another site", site: "cross-site", mode: "navigate", dest: "document", ok: true},
		{name: "a link from a sibling host", site: "same-site", mode: "navigate", dest: "document", ok: true},
		{name: "a navigation without a destination", site: "same-site", mode: "navigate", ok: true},
		{name: "a site alone", site: "cross-site", ok: true},
		{name: "an iframe on a sibling host", site: "same-site", mode: "navigate", dest: "iframe"},
		{name: "a frame on another site", site: "cross-site", mode: "navigate", dest: "frame"},
		{name: "an embed on a sibling host", site: "same-site", mode: "navigate", dest: "embed"},
		{name: "an object on a sibling host", site: "same-site", mode: "navigate", dest: "object"},
		{name: "an iframe without a mode", site: "same-site", dest: "iframe"},
		{name: "an image on a sibling host", site: "same-site", mode: "no-cors", dest: "image"},
		{name: "a fetch from another site", site: "cross-site", mode: "cors", dest: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://mirror.test:8080/_admin/objects?repo=pypi&walk=1", nil)
			for k, v := range map[string]string{"Sec-Fetch-Site": tc.site, "Sec-Fetch-Mode": tc.mode, "Sec-Fetch-Dest": tc.dest} {
				if v != "" {
					r.Header.Set(k, v)
				}
			}
			reason, ok := fromAPage(r, func(string) bool { return false })
			if ok != tc.ok {
				t.Fatalf("fromAPage = %v (%q), want %v", ok, reason, tc.ok)
			}
			if ok {
				return
			}
			// The refusal names the site, and the destination when that is
			// the reason, the mode otherwise.
			named := tc.mode
			if tc.mode == "" || tc.mode == "navigate" {
				named = tc.dest
			}
			if s := reason.String(); !strings.Contains(s, tc.site) || !strings.Contains(s, named) {
				t.Errorf("the refusal %q does not name %q and %q", s, tc.site, named)
			}
		})
	}
}

func TestFormTokenCheck(t *testing.T) {
	const token = "Zm9ybS10b2tlbi1vZi10aGlzLXNlc3Npb24tMzJieXQ"
	for _, tc := range []struct {
		name, session, submitted string
		ok                       bool
	}{
		{"the session's token", token, token, true},
		{"missing", token, "", false},
		{"another session's (stale) token", token, "c3RhbGUtdG9rZW4tb2YtYW4tb2xkLXNlc3Npb24tMzI", false},
		{"a prefix", token, token[:20], false},
		{"no session token at all", "", "", false},
	} {
		if got := validToken(tc.session, tc.submitted); got != tc.ok {
			t.Errorf("%s: validToken = %v, want %v", tc.name, got, tc.ok)
		}
	}
}
