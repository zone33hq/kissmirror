package adminui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// operatorPages are the GET pages of §5 that need a session.
var operatorPages = []string{
	"/_admin/objects", "/_admin/objects?repo=pypi", "/_admin/search", "/_admin/search?q=numpy",
	"/_admin/blobs", "/_admin/events", "/_admin/cleanup", "/_admin/config", "/_admin/guides",
}

func TestSignedOutPagesRedirectToTheLogin(t *testing.T) {
	g := newRig(t)
	if w := g.get("/_admin", nil); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/_admin/" {
		t.Errorf("GET /_admin: status %d, location %q", w.Code, w.Header().Get("Location"))
	}
	for _, p := range append(operatorPages, "/_admin/") {
		w := g.get(p, nil)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_admin/login" {
			t.Errorf("GET %s signed out: status %d, location %q", p, w.Code, w.Header().Get("Location"))
		}
		if csp := w.Header().Get("Content-Security-Policy"); csp == "" {
			t.Errorf("GET %s: the redirect carries no CSP", p)
		}
	}
}

// The confirmation and sign-out exist only for a session: signed out they
// are not there at all (§5).
func TestSignedOutConfirmAndLogoutAreNotFound(t *testing.T) {
	g := newRig(t)
	for _, p := range []string{"/_admin/confirm", "/_admin/logout"} {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			w := g.do(request{method: m, target: p, form: url.Values{"do": {"purge-matching"}, "repo": {"pypi"}}})
			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s signed out: status %d", m, p, w.Code)
			}
		}
	}
}

func TestEveryPageSignedIn(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	for _, p := range operatorPages {
		body := wantPage(t, g.get(p, s), http.StatusOK)
		for _, link := range dashboard.OperatorNav() {
			if !strings.Contains(body, `href="`+link.URL+`"`) {
				t.Errorf("GET %s: the top bar has no link to %s", p, link.URL)
			}
		}
		if !strings.Contains(body, `action="`+dashboard.LogoutPath+`"`) {
			t.Errorf("GET %s: no sign-out form", p)
		}
		// Every POST form carries the session's token.
		forms := strings.Count(body, `method="post"`)
		if n := strings.Count(body, `name="csrf" value="`+token+`"`); n != forms || forms == 0 {
			t.Errorf("GET %s: %d POST forms, %d carry the token", p, forms, n)
		}
	}
}

func TestLoginPage(t *testing.T) {
	g := newRig(t)
	body := wantPage(t, g.get("/_admin/login", nil), http.StatusOK)
	if n := strings.Count(body, "<input"); n != 1 || !strings.Contains(body, `type="password"`) {
		t.Errorf("the login form has %d inputs, want the password alone:\n%s", n, body)
	}
	if strings.Contains(body, "username") || strings.Contains(body, dashboard.LogoutPath) {
		t.Error("the login page has a username field or a sign-out form")
	}
	// Signed in, the login page is the dashboard.
	s, _ := g.signIn()
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		w := g.do(request{method: m, target: "/_admin/login", session: s, form: url.Values{}})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
			t.Errorf("%s /_admin/login signed in: status %d, location %q", m, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestWrongPasswordSaysNoMore(t *testing.T) {
	g := newRig(t)
	w := g.post("/_admin/login", nil, url.Values{"password": {"hunter2-wrong"}})
	body := wantPage(t, w, http.StatusForbidden)
	if !strings.Contains(body, "The password was not accepted.") {
		t.Errorf("the refusal line is missing:\n%s", body)
	}
	if strings.Contains(body, "hunter2-wrong") {
		t.Error("the page repeats the submitted password")
	}
	if len(w.Result().Cookies()) != 0 {
		t.Error("a refused sign-in set a cookie")
	}
	logs := g.logs.String()
	if strings.Contains(logs, "hunter2-wrong") || strings.Contains(logs, testPassword) {
		t.Errorf("a password reached the log:\n%s", logs)
	}
	if !strings.Contains(logs, "192.0.2.7") {
		t.Errorf("the refusal is not logged with the address:\n%s", logs)
	}
}

// The cookie is Secure when the request arrived over TLS: the listener's
// own, or a trusted reverse proxy's that says so in X-Forwarded-Proto (§6).
// The same header from anyone else is a stranger's claim and changes nothing.
func TestSessionCookieFlags(t *testing.T) {
	proxy := func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	https := map[string]string{"X-Forwarded-Proto": "https"}
	for _, tc := range []struct {
		name    string
		tls     bool
		from    string
		headers map[string]string
		secure  bool
		signOut bool
	}{
		{name: "plain HTTP"},
		{name: "the listener's TLS", tls: true, secure: true},
		{name: "a trusted proxy forwarding https", from: "192.0.2.1", headers: https, secure: true, signOut: true},
		{name: "an untrusted peer claiming https", from: "198.51.100.9", headers: https},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, func(d *Deps) { d.Trusted = proxy })
			w := g.do(request{method: http.MethodPost, target: "/_admin/login", tls: tc.tls, from: tc.from, headers: tc.headers,
				form: url.Values{"password": {testPassword}}})
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
				t.Fatalf("sign-in: status %d, location %q", w.Code, w.Header().Get("Location"))
			}
			raw := w.Header().Get("Set-Cookie")
			c := w.Result().Cookies()[0]
			if c.Name != "kissmirror_admin" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
				t.Errorf("cookie %q: want kissmirror_admin, HttpOnly, SameSite=Strict, Path=/", raw)
			}
			if c.Secure != tc.secure {
				t.Errorf("cookie %q has Secure %v, want %v", raw, c.Secure, tc.secure)
			}
			// A browser session: no lifetime, so that closing the browser ends it.
			if strings.Contains(raw, "Max-Age") || strings.Contains(raw, "Expires") {
				t.Errorf("cookie %q has a lifetime", raw)
			}
			if strings.Contains(raw, testPassword) {
				t.Error("the cookie carries the password")
			}
			if !tc.signOut {
				return
			}
			// The cookie that clears the session on sign-out follows the
			// same rule, so that the browser replaces the Secure one.
			page := g.do(request{method: http.MethodGet, target: "/_admin/events", session: c, from: tc.from, headers: tc.headers})
			token := tokenOf(page.Body.String())
			if token == "" {
				t.Fatalf("no form token on a signed-in page:\n%s", page.Body.String())
			}
			w = g.do(request{method: http.MethodPost, target: "/_admin/logout", session: c, from: tc.from, headers: tc.headers,
				form: url.Values{"csrf": {token}}})
			cleared := w.Result().Cookies()
			if w.Code != http.StatusSeeOther || len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Secure != tc.secure {
				t.Errorf("sign-out: status %d, cookie %q; want a clearing cookie with Secure %v", w.Code, w.Header().Get("Set-Cookie"), tc.secure)
			}
		})
	}
}

// A sign-in that did not arrive over TLS sent the password in clear: the UI
// logs it and records the event once per instance, not once per attempt,
// whether the password was right or wrong (§4). A sign-in that arrived over
// TLS, the listener's or a trusted proxy's, records nothing.
func TestPlainHTTPSignInIsRecordedOnce(t *testing.T) {
	proxy := func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	warning := `level=WARN msg="` + dashboard.AdminUIPlainHTTP + `"`
	for _, tc := range []struct {
		name    string
		tls     bool
		from    string
		headers map[string]string
		warned  bool
	}{
		{name: "plain HTTP", warned: true},
		{name: "a trusted proxy forwarding https", from: "192.0.2.1", headers: map[string]string{"X-Forwarded-Proto": "https"}},
		{name: "the listener's TLS", tls: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := metrics.NewEvents()
			g := newRig(t, func(d *Deps) { d.Trusted = proxy; d.Events = events })
			for _, pw := range []string{"not the password", testPassword} {
				g.do(request{method: http.MethodPost, target: "/_admin/login", tls: tc.tls, from: tc.from, headers: tc.headers,
					form: url.Values{"password": {pw}}})
			}
			recent := events.Recent()
			logs := g.logs.String()
			warns := strings.Count(logs, dashboard.AdminUIPlainHTTP)
			if !tc.warned {
				if len(recent) != 0 || warns != 0 {
					t.Fatalf("recorded: events %+v, %d warnings in the log:\n%s", recent, warns, logs)
				}
				return
			}
			if len(recent) != 1 || recent[0].Level != "warn" || recent[0].Message != dashboard.AdminUIPlainHTTP {
				t.Fatalf("events: %+v", recent)
			}
			if warns != 1 || !strings.Contains(logs, warning) {
				t.Fatalf("%d warnings in the log, want one at WARN:\n%s", warns, logs)
			}
			if strings.Contains(logs, testPassword) {
				t.Error("the log carries the password")
			}
		})
	}
	// Without an event ring the log line is still written.
	g := newRig(t)
	g.post("/_admin/login", nil, url.Values{"password": {testPassword}})
	if !strings.Contains(g.logs.String(), warning) {
		t.Errorf("no warning in the log without an event ring:\n%s", g.logs.String())
	}
}

func TestSignOut(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	// Sign-out is a POST, and a POST needs the token.
	if w := g.get("/_admin/logout", s); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /_admin/logout signed in: status %d", w.Code)
	}
	if w := g.post("/_admin/logout", s, url.Values{}); w.Code != http.StatusForbidden {
		t.Errorf("sign-out without the token: status %d", w.Code)
	}
	w := g.post("/_admin/logout", s, url.Values{"csrf": {token}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("sign-out: status %d, location %q", w.Code, w.Header().Get("Location"))
	}
	cleared := w.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != cookieName || cleared[0].MaxAge >= 0 {
		t.Errorf("sign-out does not clear the cookie: %v", w.Header().Get("Set-Cookie"))
	}
	// The old cookie is worth nothing now, on the server.
	if w := g.get("/_admin/events", s); w.Code != http.StatusSeeOther {
		t.Errorf("a signed-out cookie still opens a page: status %d", w.Code)
	}
	if g.ui.SignedIn(withCookie(s)) {
		t.Error("SignedIn is true after sign-out")
	}
}

func withCookie(c *http.Cookie) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}

func TestSignedIn(t *testing.T) {
	g := newRig(t)
	if g.ui.SignedIn(withCookie(nil)) {
		t.Error("a request without a cookie is signed in")
	}
	if g.ui.SignedIn(withCookie(&http.Cookie{Name: cookieName, Value: "forged"})) {
		t.Error("a forged cookie is signed in")
	}
	s, token := g.signIn()
	if !g.ui.SignedIn(withCookie(s)) {
		t.Error("a session is not signed in")
	}
	if got := g.ui.FormToken(withCookie(s)); got != token {
		t.Errorf("FormToken = %q, want the session's %q", got, token)
	}
	if got := g.ui.FormToken(withCookie(nil)); got != "" {
		t.Errorf("FormToken without a session = %q", got)
	}
	// The dashboard asks on every refresh; that is not activity (§6).
	for range 5 {
		g.clock.advance(3 * time.Hour)
		g.ui.SignedIn(withCookie(s))
	}
	if g.ui.SignedIn(withCookie(s)) {
		t.Error("dashboard refreshes kept an idle session alive")
	}
}

// session_hours is the idle limit (§4, §6).
func TestSessionHoursIsTheIdleLimit(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Config.AdminUI.SessionHours = 1 })
	s, _ := g.signIn()
	g.clock.advance(50 * time.Minute)
	if w := g.get("/_admin/events", s); w.Code != http.StatusOK {
		t.Fatalf("inside the idle limit: status %d", w.Code)
	}
	g.clock.advance(61 * time.Minute)
	if w := g.get("/_admin/events", s); w.Code != http.StatusSeeOther {
		t.Fatalf("past the idle limit: status %d", w.Code)
	}
}

// failureLimit and maxQueued mirror the internal/limiter package's own
// unexported constants: these tests exercise the rate limit through the
// login endpoint, not the limiter package directly, so they keep their own
// copy of the numbers rather than reach into it.
const (
	failureLimit = 5
	maxQueued    = 5
)

// Five wrong passwords make the sixth attempt wait; the right password after
// that still succeeds, and resets the count (§6, acceptance 3).
func TestSignInRateLimit(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.LimiterWait = 3 * time.Second })
	for i := range failureLimit {
		if w := g.post("/_admin/login", nil, url.Values{"password": {"wrong"}}); w.Code != http.StatusForbidden {
			t.Fatalf("wrong password %d: status %d", i+1, w.Code)
		}
	}
	if w := g.recordedWaits(); len(w) != 0 {
		t.Fatalf("the first five attempts waited: %v", w)
	}
	if w := g.post("/_admin/login", nil, url.Values{"password": {"wrong"}}); w.Code != http.StatusForbidden {
		t.Fatalf("sixth attempt: status %d", w.Code)
	}
	if w := g.recordedWaits(); len(w) != 1 || w[0] != 3*time.Second {
		t.Fatalf("the sixth attempt waited %v, want the configured 3s", w)
	}
	// Another address is not slowed down.
	if w := g.do(request{method: http.MethodPost, target: "/_admin/login", from: "198.51.100.4", form: url.Values{"password": {"wrong"}}}); w.Code != http.StatusForbidden {
		t.Fatalf("another address: status %d", w.Code)
	}
	if w := g.recordedWaits(); len(w) != 1 {
		t.Fatalf("another address waited: %v", w)
	}
	// The right password, after its wait, succeeds and resets the count.
	if w := g.post("/_admin/login", nil, url.Values{"password": {testPassword}}); w.Code != http.StatusSeeOther {
		t.Fatalf("the right password after the limit: status %d", w.Code)
	}
	if w := g.recordedWaits(); len(w) != 2 {
		t.Fatalf("the right password did not wait its turn: %v", w)
	}
	g.post("/_admin/login", nil, url.Values{"password": {"wrong"}})
	if w := g.recordedWaits(); len(w) != 2 {
		t.Fatalf("the count was not reset by the success: %v", w)
	}
}

// Past a handful of attempts queued from one address, the next one is
// answered at once with 429 rather than parked.
func TestSignInQueueIsBounded(t *testing.T) {
	g := newRig(t)
	for range failureLimit {
		g.post("/_admin/login", nil, url.Values{"password": {"wrong"}})
	}
	// The recorded sleep returns at once, so the clock has to stand still
	// for the queue to fill: every attempt below reserves the next slot.
	for range maxQueued {
		g.post("/_admin/login", nil, url.Values{"password": {"wrong"}})
	}
	w := g.post("/_admin/login", nil, url.Values{"password": {testPassword}})
	body := wantPage(t, w, http.StatusTooManyRequests)
	if !strings.Contains(body, "Too many attempts") {
		t.Errorf("the 429 page does not say why:\n%s", body)
	}
}

func TestCrossSiteRequestsAreRefusedWithOrWithoutTheCookie(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	for _, cookie := range []*http.Cookie{nil, s} {
		for _, h := range []map[string]string{
			{"Origin": "http://evil.test"},
			{"Sec-Fetch-Site": "cross-site"},
		} {
			w := g.do(request{method: http.MethodPost, target: "/_admin/confirm", session: cookie, headers: h,
				form: url.Values{"csrf": {token}, "do": {"purge-matching"}, "repo": {"pypi"}, "step": {"perform"}}})
			wantPage(t, w, http.StatusForbidden)
		}
	}
	// A cross-site GET is not refused by its headers: it arrives without the
	// cookie and is sent to the login (TestCrossSiteGetIsSentToTheLogin).
	if len(g.svc.purges) != 0 {
		t.Errorf("a cross-site request reached the service: %v", g.svc.purges)
	}
	// The instance's own form, as a browser sends it, passes.
	w := g.do(request{method: http.MethodPost, target: "/_admin/logout", session: s, form: url.Values{"csrf": {token}},
		headers: map[string]string{"Origin": "http://mirror.test:8080", "Sec-Fetch-Site": "same-origin"}})
	if w.Code != http.StatusSeeOther {
		t.Errorf("a same-origin form was refused: status %d", w.Code)
	}
}

func TestPostWithoutAValidTokenIsRefused(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	_, other := g.signIn() // another session's token is a stale one here
	for _, token := range []string{"", other, "forged"} {
		w := g.post("/_admin/confirm", s, url.Values{"csrf": {token}, "do": {"purge-matching"}, "repo": {"pypi"}, "step": {"perform"}})
		wantPage(t, w, http.StatusForbidden)
		w = g.post("/_admin/cleanup", s, url.Values{"csrf": {token}})
		wantPage(t, w, http.StatusForbidden)
	}
	if len(g.svc.purges) != 0 || len(g.svc.cleanups) != 0 {
		t.Error("a request without the token reached the service")
	}
}

func TestMethods(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead, http.MethodOptions} {
		for _, cookie := range []*http.Cookie{nil, s} {
			w := g.do(request{method: m, target: "/_admin/objects?repo=pypi", session: cookie})
			if w.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s: status %d", m, w.Code)
			}
		}
	}
	// A GET page is not a POST target: nothing changes on a page that
	// only shows.
	for _, p := range []string{"/_admin/objects", "/_admin/events", "/_admin/config"} {
		if w := g.post(p, s, url.Values{}); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: status %d", p, w.Code)
		}
	}
	// And the confirmation takes no GET.
	if w := g.get("/_admin/confirm", s); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /_admin/confirm signed in: status %d", w.Code)
	}
}

func TestUnknownPath(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	for _, cookie := range []*http.Cookie{nil, s} {
		wantPage(t, g.get("/_admin/nothing", cookie), http.StatusNotFound)
	}
}

// Without a password the UI does not exist (§4): every path is 404, and no
// request is signed in.
func TestWithoutAPasswordThereIsNoUI(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Config.AdminUI = config.AdminUI{} })
	for _, p := range []string{"/_admin/login", "/_admin/", "/_admin/objects"} {
		if w := g.get(p, nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s without a password: status %d", p, w.Code)
		}
	}
	if w := g.post("/_admin/login", nil, url.Values{"password": {""}}); w.Code != http.StatusNotFound {
		t.Errorf("an empty password against no password: status %d", w.Code)
	}
	if g.ui.SignedIn(withCookie(&http.Cookie{Name: cookieName, Value: "x"})) {
		t.Error("signed in without a UI")
	}
}

// Deps.Auth replaces the password check: the seam for the later user store.
func TestAnotherAuthenticator(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Auth = PasswordAuthenticator("from-the-user-store") })
	if w := g.post("/_admin/login", nil, url.Values{"password": {testPassword}}); w.Code != http.StatusForbidden {
		t.Errorf("the configured password still works with another authenticator: status %d", w.Code)
	}
	if w := g.post("/_admin/login", nil, url.Values{"password": {"from-the-user-store"}}); w.Code != http.StatusSeeOther {
		t.Errorf("the authenticator's password: status %d", w.Code)
	}
}

// A form larger than any the pages can produce is refused before it is read
// whole; a malformed one is a 400.
func TestFormBounds(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	big := url.Values{"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "sel": {strings.Repeat("x", maxFormBytes)}}
	wantPage(t, g.post("/_admin/confirm", s, big), http.StatusRequestEntityTooLarge)
	r := httptest.NewRequest(http.MethodPost, "/_admin/confirm", strings.NewReader("csrf=%zz"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(s)
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	wantPage(t, w, http.StatusBadRequest)
}

// A reverse proxy that rewrites Host and sends no X-Forwarded-Host makes
// every form of the instance look cross-site: the browser's Origin names the
// proxy's host, the request names the backend's. The rule is right to refuse
// it, and the refusal must say what was compared and what to change, on the
// page and in the log (§6, §8).
func TestCrossSiteRefusalNamesBothHostsAndTheRemedy(t *testing.T) {
	g := newRig(t)
	w := g.do(request{method: http.MethodPost, target: "/_admin/login", host: "kissmirror:8080",
		headers: map[string]string{"Origin": "https://front.example", "Sec-Fetch-Site": "same-origin"},
		form:    url.Values{"password": {testPassword}}})
	body := wantPage(t, w, http.StatusForbidden)
	for _, want := range []string{"front.example", "kissmirror:8080", "X-Forwarded-Host", "trusted_proxies"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal does not name %q:\n%s", want, body)
		}
	}
	logs := g.logs.String()
	for _, want := range []string{"origin=front.example", "host=kissmirror:8080"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log line does not carry %q:\n%s", want, logs)
		}
	}
	// A refusal by Sec-Fetch-Site alone says that no Origin was sent.
	w = g.do(request{method: http.MethodPost, target: "/_admin/login", host: "kissmirror:8080",
		headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, form: url.Values{"password": {testPassword}}})
	body = wantPage(t, w, http.StatusForbidden)
	for _, want := range []string{"cross-site", "no Origin", "kissmirror:8080"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal by Sec-Fetch-Site does not say %q:\n%s", want, body)
		}
	}
}

// A refusal is rendered for a request that may have been forged, so it must
// not carry the session's form token: the cross-site refusal and the method
// refusal have no top bar and no sign-out form.
func TestRefusalsDoNotCarryTheFormToken(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	w := g.do(request{method: http.MethodPost, target: "/_admin/confirm", session: s,
		headers: map[string]string{"Sec-Fetch-Site": "same-site"},
		form:    url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}}})
	body := wantPage(t, w, http.StatusForbidden)
	if strings.Contains(body, `value="`+token+`"`) {
		t.Errorf("the cross-site refusal carries the session's token:\n%s", body)
	}
	for _, m := range []string{http.MethodPut, http.MethodPost} {
		w = g.do(request{method: m, target: "/_admin/events", session: s, form: url.Values{"csrf": {token}}})
		body = wantPage(t, w, http.StatusMethodNotAllowed)
		if strings.Contains(body, `value="`+token+`"`) {
			t.Errorf("%s refused: the page carries the session's token:\n%s", m, body)
		}
	}
}

// A cross-site GET navigation is a link followed from another site (a wiki,
// a ticket). SameSite=Strict keeps the cookie off it, so it reaches the UI
// signed out and is sent to the login like any signed-out visit; a POST is
// refused by its headers (§6), and so is a GET that is not a navigation
// (TestNonNavigationGetFromAnotherSiteIsRefused).
func TestCrossSiteGetIsSentToTheLogin(t *testing.T) {
	g := newRig(t)
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site"},
		{"Origin": "http://wiki.example"},
		{"Sec-Fetch-Site": "cross-site", "Origin": "http://wiki.example"},
	} {
		w := g.do(request{method: http.MethodGet, target: "/_admin/objects", headers: h})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_admin/login" {
			t.Errorf("a cross-site GET %v: status %d, location %q", h, w.Code, w.Header().Get("Location"))
		}
		w = g.do(request{method: http.MethodPost, target: "/_admin/login", headers: h, form: url.Values{"password": {testPassword}}})
		wantPage(t, w, http.StatusForbidden)
	}
	wantPage(t, g.do(request{method: http.MethodGet, target: "/_admin/login",
		headers: map[string]string{"Sec-Fetch-Site": "cross-site"}}), http.StatusOK)
}

// A GET from another site that is not a top-level navigation (an <img>, a
// fetch, a frame) is refused: from a sibling host it carries the
// SameSite=Strict cookie, and a walk costs the instance a read of every
// sidecar whether or not the page can read the answer. Current browsers send
// Sec-Fetch-Mode "navigate" for a frame too, with Sec-Fetch-Dest "iframe" or
// "frame", so the destination is what tells a frame from a followed link. A
// top-level navigation (Sec-Fetch-Dest "document" or absent), or a request
// from a browser that sends no fetch metadata, goes through.
func TestNonNavigationGetFromAnotherSiteIsRefused(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	const target = "/_admin/objects?repo=pypi&walk=1"
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors"},
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "frame"},
	} {
		w := g.do(request{method: http.MethodGet, target: target, session: s, headers: h})
		body := wantPage(t, w, http.StatusForbidden)
		// The refusal names what refused it: the destination of a frame, the
		// mode of anything else.
		named := h["Sec-Fetch-Mode"]
		if d := h["Sec-Fetch-Dest"]; d != "" {
			named = d
		}
		if !strings.Contains(body, named) {
			t.Errorf("%v: the refusal does not name %q:\n%s", h, named, body)
		}
		if strings.Contains(body, `value="`+token+`"`) {
			t.Errorf("%v: the refusal carries the session's token", h)
		}
	}
	if len(g.svc.queries) != 0 {
		t.Fatalf("a subresource or a frame from another site reached the service: %v", g.svc.queries)
	}
	served := []map[string]string{
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate"},
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"},
		{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "no-cors"},
		{},
	}
	for _, h := range served {
		wantPage(t, g.do(request{method: http.MethodGet, target: target, session: s, headers: h}), http.StatusOK)
	}
	if len(g.svc.queries) != len(served) {
		t.Errorf("the navigations reached the service %d times, want %d", len(g.svc.queries), len(served))
	}
}
