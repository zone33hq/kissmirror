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
