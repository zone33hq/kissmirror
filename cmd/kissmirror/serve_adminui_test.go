package main

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/config"
)

// uiPassword is the admin UI's secret in these tests. It is distinctive, so
// that finding it anywhere it must not be (a log line, an event, a page) is
// a plain substring test (step-3 spec §9).
const uiPassword = "kiss-mirror-admin-secret-4711"

// plainHTTPSentence is the event of step-3 spec §4, recorded when a sign-in
// arrived over plain HTTP, and plainHTTPStartSentence the start-up log line
// for an instance where no sign-in can arrive protected. They are written out
// here rather than taken from the code, so that a change to a sentence is a
// change to the spec that this test notices.
const (
	plainHTTPSentence      = "the admin UI was signed in to over plain HTTP: the password travelled in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"
	plainHTTPStartSentence = "the listener is plain HTTP: every sign-in to the admin UI and every token a client sends will cross the network in clear; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"
)

// countingUpstream serves fixed files and counts the requests for each path,
// so that a test can tell a purged or invalidated object, which is fetched or
// revalidated again, from one served out of the cache.
type countingUpstream struct {
	mu    sync.Mutex
	files map[string]string
	hits  map[string]int
}

func newCountingUpstream(t *testing.T, files map[string]string) (*countingUpstream, *httptest.Server) {
	t.Helper()
	c := &countingUpstream{files: files, hits: map[string]int{}}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.hits[r.URL.Path]++
		body, ok := c.files[r.URL.Path]
		c.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(up.Close)
	return c, up
}

func (c *countingUpstream) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits[path]
}

// browser is an operator's browser: a cookie jar, and redirects left to the
// test, which asserts where each one points. Every page it reads is kept, so
// that the test can check at the end that none of them held the password.
type browser struct {
	t      *testing.T
	origin string
	c      *http.Client

	mu    sync.Mutex
	pages []string
}

func newBrowser(t *testing.T, in *instance) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, origin: "http://" + in.addr, c: &http.Client{
		Jar:     jar,
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// do sends one request and returns the answer with its body read.
func (b *browser) do(req *http.Request) (*http.Response, string) {
	b.t.Helper()
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	b.mu.Lock()
	b.pages = append(b.pages, string(body))
	b.mu.Unlock()
	return resp, string(body)
}

func (b *browser) get(path string, header ...string) (*http.Response, string) {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodGet, b.origin+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return b.do(req)
}

// post submits a form the way a browser does: with an Origin that names the
// page's own origin, unless the test gives another one.
func (b *browser) post(path string, form url.Values, header ...string) (*http.Response, string) {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.origin+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.origin)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return b.do(req)
}

// signIn posts the login form and returns the answer.
func (b *browser) signIn(password string) *http.Response {
	b.t.Helper()
	resp, _ := b.post("/_admin/login", url.Values{"name": {"root"}, "password": {password}})
	return resp
}

// csrfRE finds the form token of a page; every POST form of the UI carries
// it under this name (dashboard.TokenField).
var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]*)"`)

func csrfOf(t *testing.T, page string) string {
	t.Helper()
	m := csrfRE.FindStringSubmatch(page)
	if m == nil || m[1] == "" {
		t.Fatalf("no form token on the page:\n%s", page)
	}
	return html.UnescapeString(m[1])
}

// inputRE matches the inputs the UI's forms carry: hidden fields and the
// listing's checkboxes. The templates write the three attributes in this
// order.
var inputRE = regexp.MustCompile(`<input type="(hidden|checkbox)" name="([^"]+)" value="([^"]*)"`)

// formOf reads the POST form of a page whose action is the given path: its
// hidden fields, and the values of its checkboxes, by the key each one
// selects. It is what a browser would submit, minus the operator's choice.
func formOf(t *testing.T, page, action string) (url.Values, map[string]string) {
	t.Helper()
	start := strings.Index(page, `<form method="post" action="`+action+`">`)
	if start < 0 {
		t.Fatalf("no form posting to %s on the page:\n%s", action, page)
	}
	end := strings.Index(page[start:], "</form>")
	if end < 0 {
		t.Fatalf("the form posting to %s is not closed", action)
	}
	hidden, boxes := url.Values{}, map[string]string{}
	for _, m := range inputRE.FindAllStringSubmatch(page[start:start+end], -1) {
		name, value := m[2], html.UnescapeString(m[3])
		if m[1] == "hidden" {
			hidden.Add(name, value)
			continue
		}
		sel, err := url.ParseQuery(value)
		if err != nil {
			t.Fatalf("a checkbox value is not a query string: %q", value)
		}
		boxes[sel.Get("key")] = value
	}
	return hidden, boxes
}

// wantRedirect asserts a 303 to the given location.
func wantRedirect(t *testing.T, what string, resp *http.Response, location string) {
	t.Helper()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != location {
		t.Fatalf("%s: status %d, Location %q; want 303 to %s", what, resp.StatusCode, resp.Header.Get("Location"), location)
	}
}

// startServeWithUI runs `serve` with the admin UI on, its password in a
// file, every request logged and the limiter's wait shortened; extraYAML is
// added to the configuration.
func startServeWithUI(t *testing.T, upURL string, extraYAML ...string) *instance {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "admin-password")
	// The trailing newline is what an editor leaves; the loader strips it
	// (§4), so the password is the line without it.
	if err := os.WriteFile(pw, []byte(uiPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The wait is shortened before the server starts and restored after it
	// has stopped (the cleanups run in reverse order), so that only one
	// goroutine touches the variable at a time.
	saved := adminLimiterWait
	t.Cleanup(func() { adminLimiterWait = saved })
	adminLimiterWait = 10 * time.Millisecond
	yaml := fmt.Sprintf("log: { requests: all }\nadmin_ui: { password_file: %q }", pw)
	for _, y := range extraYAML {
		yaml += "\n" + y
	}
	return startServeWith(t, t.TempDir(), upURL, yaml)
}

// The operator's routine against the real binary (step-3 spec §10, the
// integration tier; acceptance criteria 2 to 6): sign in, list, search, purge
// one object through the confirmation page, invalidate a glob, run cleanup,
// read the configuration and the guides, sign out; a browser without the
// session and a cross-site form refused; the rate limit hit and released;
// the plain-HTTP warning; the password nowhere.
func TestServeAdminUI(t *testing.T) {
	origin, up := newCountingUpstream(t, map[string]string{
		"/dist/a.tar.gz": "the a bytes",
		"/dist/b.tar.gz": "the b bytes",
		"/docs/c.txt":    "the c text",
	})
	in := startServeWithUI(t, up.URL)
	for _, p := range []string{"/tools/dist/a.tar.gz", "/tools/dist/b.tar.gz", "/tools/docs/c.txt"} {
		if resp, _ := in.get(p); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", p, resp.StatusCode)
		}
	}
	// A second read of c.txt is served from the cache, which is what the
	// invalidation below changes.
	if resp, _ := in.get("/tools/docs/c.txt"); resp.StatusCode != http.StatusOK || origin.count("/docs/c.txt") != 1 {
		t.Fatalf("the cached c.txt: status %d, upstream asked %d times", resp.StatusCode, origin.count("/docs/c.txt"))
	}

	op := newBrowser(t, in)

	// Signed out, the dashboard offers the sign-in and forbids forms (§5),
	// and carries no hint of the plain-HTTP warning (§4).
	resp, body := op.get("/")
	if !strings.Contains(body, `href="/_admin/login"`) || strings.Contains(body, "sign out") || strings.Contains(body, "plain HTTP") ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'none'") {
		t.Fatalf("the signed-out dashboard: CSP %q\n%s", resp.Header.Get("Content-Security-Policy"), body)
	}
	if resp, _ := op.get("/_admin/objects?repo=tools"); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Fatalf("objects signed out: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Nobody has signed in yet, so no password has crossed the network: the
	// start-up only logs its reminder, and records no event (§4).
	if _, status := in.get("/_status"); strings.Contains(status, "admin UI") {
		t.Fatalf("/_status has an admin UI event before any sign-in:\n%s", status)
	}

	// Sign in over plain HTTP: the cookie of §6, then the dashboard's
	// signed-in variant, whose events include the warning that sign-in
	// recorded.
	resp = op.signIn(uiPassword)
	wantRedirect(t, "sign in", resp, "/")
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "kissmirror_admin" {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.Secure || session.MaxAge != 0 {
		t.Fatalf("the session cookie: %+v", session)
	}
	resp, body = op.get("/")
	if !strings.Contains(body, "sign out") || !strings.Contains(body, `/_admin/objects?repo=tools`) ||
		strings.Contains(body, `href="/_admin/login"`) || !strings.Contains(body, plainHTTPSentence) ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self'") {
		t.Fatalf("the signed-in dashboard: CSP %q\n%s", resp.Header.Get("Content-Security-Policy"), body)
	}

	// List the repo. The index is written behind the requests, so the page
	// is read until it shows all three objects.
	eventually(t, "the three objects on the objects page", func() bool {
		resp, body = op.get("/_admin/objects?repo=tools")
		return resp.StatusCode == http.StatusOK && strings.Contains(body, "dist/a.tar.gz") &&
			strings.Contains(body, "dist/b.tar.gz") && strings.Contains(body, "docs/c.txt")
	})
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self'") {
		t.Errorf("the objects page's CSP: %q", resp.Header.Get("Content-Security-Policy"))
	}
	// Find a package by name (acceptance 2), across repos.
	if resp, body := op.get("/_admin/search?q=b.tar"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "dist/b.tar.gz") || strings.Contains(body, "dist/a.tar.gz") {
		t.Fatalf("search: %d\n%s", resp.StatusCode, body)
	}

	// Purge one object through the confirmation page (§5): the first step
	// shows what will be done and changes nothing, the second does it.
	form, boxes := formOf(t, body, "/_admin/confirm")
	if boxes["dist/a.tar.gz"] == "" {
		t.Fatalf("no checkbox for dist/a.tar.gz: %v", boxes)
	}
	form.Set("do", "purge-selected")
	form.Add("sel", boxes["dist/a.tar.gz"])
	resp, body = op.post("/_admin/confirm", form)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Purge 1 object?") || !strings.Contains(body, "dist/a.tar.gz") {
		t.Fatalf("the purge's confirmation: %d\n%s", resp.StatusCode, body)
	}
	if _, body := op.get("/_admin/objects?repo=tools"); !strings.Contains(body, "dist/a.tar.gz") {
		t.Fatal("the confirmation page purged before Confirm")
	}
	confirm, _ := formOf(t, body, "/_admin/confirm")
	resp, body = op.post("/_admin/confirm", confirm)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Deleted 1 object") {
		t.Fatalf("the purge: %d\n%s", resp.StatusCode, body)
	}
	// Gone: from the UI's listing, from the admin API the CLI reads (one
	// service, two fronts, §7), and from the cache, which fetches it again.
	if _, body := op.get("/_admin/objects?repo=tools"); strings.Contains(body, "dist/a.tar.gz") || !strings.Contains(body, "dist/b.tar.gz") {
		t.Fatalf("the listing after the purge:\n%s", body)
	}
	if keys := apiKeys(t, in, "tools"); strings.Contains(keys, "dist/a.tar.gz") || !strings.Contains(keys, "dist/b.tar.gz") {
		t.Fatalf("the admin API after the purge: %s", keys)
	}
	if resp, got := in.get("/tools/dist/a.tar.gz"); resp.StatusCode != http.StatusOK || got != "the a bytes" || origin.count("/dist/a.tar.gz") != 2 {
		t.Fatalf("the purged object: %d %q, upstream asked %d times", resp.StatusCode, got, origin.count("/dist/a.tar.gz"))
	}

	// Invalidate a glob: the listing filtered by it, "Invalidate everything
	// matching", Confirm; the next read of the object revalidates it.
	_, body = op.get("/_admin/objects?" + url.Values{"repo": {"tools"}, "glob": {"docs/*"}}.Encode())
	form, _ = formOf(t, body, "/_admin/confirm")
	form.Set("do", "invalidate-matching")
	resp, body = op.post("/_admin/confirm", form)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Invalidate 1 object?") || !strings.Contains(body, "docs/*") {
		t.Fatalf("the invalidation's confirmation: %d\n%s", resp.StatusCode, body)
	}
	confirm, _ = formOf(t, body, "/_admin/confirm")
	resp, body = op.post("/_admin/confirm", confirm)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Invalidated 1 object") {
		t.Fatalf("the invalidation: %d\n%s", resp.StatusCode, body)
	}
	if resp, _ := in.get("/tools/docs/c.txt"); resp.StatusCode != http.StatusOK || origin.count("/docs/c.txt") != 2 {
		t.Fatalf("the invalidated object: %d, upstream asked %d times", resp.StatusCode, origin.count("/docs/c.txt"))
	}

	// Refusals before the cleanup runs, so that its page proves none of them
	// ran it. A form without the session's token, a form from another site
	// with the cookie (acceptance 5). A cross-site navigation is not refused
	// by its headers but arrives without the cookie, which SameSite=Strict
	// keeps off it, and is sent to the login (the review's ruling M4).
	_, body = op.get("/_admin/cleanup")
	token := csrfOf(t, body)
	if resp, _ := op.post("/_admin/cleanup", url.Values{"csrf": {"not-the-token"}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a form with a wrong token: %d", resp.StatusCode)
	}
	if resp, _ := op.post("/_admin/cleanup", url.Values{"csrf": {token}}, "Origin", "https://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a cross-site form with the cookie and the token: %d", resp.StatusCode)
	}
	if resp, _ := op.post("/_admin/confirm", confirm, "Origin", "https://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a cross-site confirmation: %d", resp.StatusCode)
	}
	if resp, _ := newBrowser(t, in).get("/_admin/objects?repo=tools", "Sec-Fetch-Site", "cross-site"); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Errorf("a cross-site navigation: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// A second browser, without the session (§10): the pages send it to the
	// login and the actions do not exist for it (§5), even with a valid
	// token lifted from the first browser.
	other := newBrowser(t, in)
	if resp, _ := other.get("/_admin/objects?repo=tools"); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Errorf("objects without the session: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := other.post("/_admin/confirm", confirm); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a confirmation without the session: %d", resp.StatusCode)
	}
	if resp, _ := other.post("/_admin/cleanup", url.Values{"csrf": {token}}); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Errorf("a cleanup without the session: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := op.get("/_admin/cleanup"); !strings.Contains(body, "No cleanup has been run from this page") {
		t.Fatalf("a refused request ran the cleanup:\n%s", body)
	}

	// Run cleanup: the report comes back on the same page.
	resp, body = op.post("/_admin/cleanup", url.Values{"csrf": {token}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Run from this page at") {
		t.Fatalf("the cleanup: %d\n%s", resp.StatusCode, body)
	}

	// The configuration, as `config show` prints it: the password's file,
	// never the password.
	if resp, body := op.get("/_admin/config"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "admin_ui") || !strings.Contains(body, "password_file") {
		t.Fatalf("the configuration page: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := op.get("/_admin/guides"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/_guides/tools/") {
		t.Fatalf("the guides page: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := op.get("/_admin/events"); resp.StatusCode != http.StatusOK || !strings.Contains(body, plainHTTPSentence) {
		t.Fatalf("the events page: %d\n%s", resp.StatusCode, body)
	}

	// Sign out: the session ends on the server, not only in this browser. The
	// cookie it had is refused afterwards.
	_, body = op.get("/_admin/config")
	wantRedirect(t, "sign out", func() *http.Response {
		resp, _ := op.post("/_admin/logout", url.Values{"csrf": {csrfOf(t, body)}})
		return resp
	}(), "/")
	wantRedirect(t, "objects after the sign-out", func() *http.Response {
		resp, _ := op.get("/_admin/objects?repo=tools")
		return resp
	}(), "/_admin/login")
	replay := newBrowser(t, in)
	u, _ := url.Parse(replay.origin)
	replay.c.Jar.SetCookies(u, []*http.Cookie{{Name: session.Name, Value: session.Value, Path: "/"}})
	wantRedirect(t, "the old cookie after the sign-out", func() *http.Response {
		resp, _ := replay.get("/_admin/objects?repo=tools")
		return resp
	}(), "/_admin/login")

	// The rate limit (§6, acceptance 3), from a fresh browser: five wrong
	// passwords are answered at once, the sixth attempt waits the limiter's
	// wait, and the right password after that is still accepted.
	guesser := newBrowser(t, in)
	for i := range 5 {
		if resp := guesser.signIn("wrong " + fmt.Sprint(i)); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("wrong password %d: %d", i+1, resp.StatusCode)
		}
	}
	started := time.Now()
	if resp := guesser.signIn("wrong again"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("the sixth attempt: %d", resp.StatusCode)
	}
	if waited := time.Since(started); waited < adminLimiterWait {
		t.Errorf("the sixth attempt took %v, less than the limiter's wait of %v", waited, adminLimiterWait)
	}
	started = time.Now()
	wantRedirect(t, "the right password after the limit", guesser.signIn(uiPassword), "/")
	if waited := time.Since(started); waited < adminLimiterWait {
		t.Errorf("the right password past the limit took %v, less than the limiter's wait of %v", waited, adminLimiterWait)
	}
	if resp, _ := guesser.get("/_admin/objects?repo=tools"); resp.StatusCode != http.StatusOK {
		t.Errorf("objects after the late sign-in: %d", resp.StatusCode)
	}

	// The plain-HTTP warning (§4, acceptance 6): one event in /_status, for
	// the first sign-in, however many followed it.
	_, status := in.get("/_status")
	if n := strings.Count(status, plainHTTPSentence); n != 1 {
		t.Errorf("/_status has %d plain-HTTP events, want 1:\n%s", n, status)
	}

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
	log := in.log.String()
	if n := strings.Count(log, plainHTTPSentence); n != 1 {
		t.Errorf("the log has %d plain-HTTP sign-in warnings, want 1", n)
	}
	for _, want := range []string{
		plainHTTPStartSentence,
		// §8: the UI's requests are logged like the other non-repo paths.
		`"path":"/_admin/login"`, `"path":"/_admin/confirm"`,
		// §6: failures are logged with the address.
		"the admin UI refused a sign-in",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not contain %q", want)
		}
	}
	// §9: the password is nowhere: not in the log, the status document or
	// any page either browser was given.
	if strings.Contains(log, uiPassword) {
		t.Errorf("the password is in the log")
	}
	if strings.Contains(status, uiPassword) {
		t.Errorf("the password is in /_status")
	}
	for _, b := range []*browser{op, other, replay, guesser} {
		for _, page := range b.pages {
			if strings.Contains(page, uiPassword) {
				t.Fatalf("the password is on a page:\n%s", page)
			}
		}
	}
}

// apiKeys lists a repo's keys through the loopback admin API, which is what
// `kissmirror admin ls` reads.
func apiKeys(t *testing.T, in *instance, repo string) string {
	t.Helper()
	resp, err := harnessClient.Get("http://" + in.adminAddr + admin.PathObjects + "?" + url.Values{"repo": {repo}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var res admin.ObjectsResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("admin objects: %d, %v", resp.StatusCode, err)
	}
	var keys []string
	for _, o := range res.Objects {
		keys = append(keys, o.Key)
	}
	return strings.Join(keys, " ")
}

// Without a password file and with no user yet (auth spec §10), the UI is
// there but nobody can sign in: its sign-in page says to create a user on
// the host, the dashboard offers the link to it, and the start does not warn
// about plain HTTP, since no credential can cross it. Step 3's "no password,
// no UI" became "no root and no user, no sign-in".
func TestServeWithoutRootOrUsers(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	resp, body := in.get("/_admin/login")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "kissmirror user create") || strings.Contains(body, "<input") {
		t.Errorf("GET /_admin/login: %d\n%s", resp.StatusCode, body)
	}
	resp, body = in.get("/")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Sign in") {
		t.Fatalf("the dashboard: %d\n%s", resp.StatusCode, body)
	}
	if _, status := in.get("/_status"); strings.Contains(status, "admin UI") {
		t.Errorf("/_status mentions the admin UI:\n%s", status)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if strings.Contains(in.log.String(), "plain HTTP") {
		t.Errorf("the log warns about plain HTTP:\n%s", in.log.String())
	}
}

// Behind a reverse proxy in trusted_proxies that terminates TLS (step-3 spec
// §4, §6, §13): the start-up does not warn, since a sign-in may well arrive
// protected; a sign-in the proxy forwards as https gets a Secure cookie and
// records nothing; a sign-in that did come over plain HTTP gets a cookie
// without Secure and records the event, once however many follow.
func TestServeAdminUIBehindATrustedProxy(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServeWithUI(t, up.URL, `trusted_proxies: ["127.0.0.1/32"]`)
	sessionCookie := func(resp *http.Response) *http.Cookie {
		t.Helper()
		for _, c := range resp.Cookies() {
			if c.Name == "kissmirror_admin" {
				return c
			}
		}
		t.Fatalf("no session cookie: %v", resp.Header.Values("Set-Cookie"))
		return nil
	}

	proxied := newBrowser(t, in)
	resp, _ := proxied.post("/_admin/login", url.Values{"name": {"root"}, "password": {uiPassword}}, "X-Forwarded-Proto", "https")
	wantRedirect(t, "the sign-in through the proxy", resp, "/")
	if c := sessionCookie(resp); !c.Secure {
		t.Errorf("the cookie of a sign-in forwarded as https is not Secure: %v", resp.Header.Values("Set-Cookie"))
	}
	if _, status := in.get("/_status"); strings.Contains(status, plainHTTPSentence) {
		t.Fatalf("a sign-in forwarded as https recorded the plain-HTTP event:\n%s", status)
	}

	for i := range 2 {
		plain := newBrowser(t, in)
		resp := plain.signIn(uiPassword)
		wantRedirect(t, "a sign-in over plain HTTP", resp, "/")
		if c := sessionCookie(resp); c.Secure {
			t.Errorf("the cookie of a sign-in over plain HTTP is Secure: %v", resp.Header.Values("Set-Cookie"))
		}
		if _, status := in.get("/_status"); strings.Count(status, plainHTTPSentence) != 1 {
			t.Fatalf("after %d sign-ins over plain HTTP, /_status has %d plain-HTTP events, want 1:\n%s",
				i+1, strings.Count(status, plainHTTPSentence), status)
		}
	}

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
	log := in.log.String()
	if strings.Contains(log, plainHTTPStartSentence) {
		t.Errorf("the start-up warned about plain HTTP behind trusted proxies:\n%s", log)
	}
	if n := strings.Count(log, plainHTTPSentence); n != 1 {
		t.Errorf("the log has %d plain-HTTP sign-in warnings, want 1:\n%s", n, log)
	}
	if strings.Contains(log, uiPassword) {
		t.Error("the password is in the log")
	}
}

// The start-up warning of §4 is a log line for the one configuration where
// no credential can arrive protected: no TLS on the listener and no trusted
// proxy that could be terminating it, with the UI on or tokens in the store
// (auth spec §15: the warning covers tokens too). It records no event; the
// event is for a sign-in that did travel in clear. With TLS, with trusted
// proxies, or with neither the UI nor a token, nothing is logged.
func TestWarnPlainHTTP(t *testing.T) {
	for _, tc := range []struct {
		name     string
		password string
		tokens   bool
		users    bool
		tls      config.TLS
		proxies  []string
		warned   bool
	}{
		{"the UI over plain HTTP", uiPassword, false, false, config.TLS{}, nil, true},
		{"tokens over plain HTTP", "", true, false, config.TLS{}, nil, true},
		// Users sign in with passwords, with no root password and no token
		// (final review).
		{"users over plain HTTP", "", false, true, config.TLS{}, nil, true},
		{"users over TLS", "", false, true, config.TLS{Cert: "/c.pem", Key: "/k.pem"}, nil, false},
		{"the UI over TLS", uiPassword, true, false, config.TLS{Cert: "/c.pem", Key: "/k.pem"}, nil, false},
		{"the UI over plain HTTP behind trusted proxies", uiPassword, true, true, config.TLS{}, []string{"10.0.0.0/8"}, false},
		{"no UI, no token and no user", "", false, false, config.TLS{}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{TLS: tc.tls}
			if err := cfg.SetTrustedProxies(tc.proxies); err != nil {
				t.Fatal(err)
			}
			cfg.AdminUI.SetPassword(tc.password)
			var logged syncBuffer
			warnPlainHTTP(cfg, tc.tokens, tc.users, slog.New(slog.NewJSONHandler(&logged, nil)))
			log := logged.String()
			if !tc.warned {
				if log != "" {
					t.Fatalf("warned: %q", log)
				}
				return
			}
			if !strings.Contains(log, `"level":"WARN"`) || !strings.Contains(log, plainHTTPStartSentence) ||
				strings.Contains(log, uiPassword) {
				t.Fatalf("log: %s", log)
			}
		})
	}
}

// A signed-in page's request line names the person, not anonymous (fix wave
// M1): the admin UI notes its session for the front door's line.
func TestServeAdminUIRequestLineNamesTheSession(t *testing.T) {
	_, up := newCountingUpstream(t, nil)
	in := startServeWithUI(t, up.URL)
	op := newBrowser(t, in)
	wantRedirect(t, "sign in", op.signIn(uiPassword), "/")
	if resp, _ := op.get("/_admin/config"); resp.StatusCode != http.StatusOK {
		t.Fatalf("the configuration page: %d", resp.StatusCode)
	}
	eventually(t, "the page's request line naming root", func() bool {
		for _, line := range strings.Split(in.log.String(), "\n") {
			var rec struct{ Msg, Path, Actor string }
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "request" && rec.Path == "/_admin/config" {
				return rec.Actor == "root"
			}
		}
		return false
	})
}
