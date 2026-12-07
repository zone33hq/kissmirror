package dashboard

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

func render(t *testing.T, d Deps, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	Handler(d).ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	return w
}

func TestPageShowsWhatTheSpecAsksFor(t *testing.T) {
	deps, _ := testDeps(t)
	body := render(t, deps).Body.String()
	for _, want := range []string{
		"KissMirror",              // header: the version follows
		"1h 30m",                  // uptime
		"3.0 GiB",                 // store size
		"100 GiB",                 // max_size
		"40.0 GiB",                // free disk
		"downloads in flight",     //
		"pypi",                    // per repo: name
		"tools",                   // a repo with nothing cached is still listed
		"4 211",                   // files
		"317",                     // packages
		"breaker open",            // the upstream's state
		"numpy",                   // the ten most downloaded packages
		"<svg class=\"spark\"",    // the sparklines, drawn here
		"index-url = http://",     // the default guide's snippet
		`href="/_guides/pypi/uv"`, // a link to every guide
		"the breaker opened",      // the event ring
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
}

// It must work in an air gap: no script at all, and nothing fetched from
// anywhere (spec §11.3).
func TestPageLoadsNothingExternalAndRunsNoScript(t *testing.T) {
	deps, _ := testDeps(t)
	w := render(t, deps)
	body := w.Body.String()
	for _, bad := range []string{"<script", "javascript:", "@import", "url(", "<img", "<iframe", "<link"} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
	// An absolute URL that is not the instance's own is an external resource.
	for _, m := range regexp.MustCompile(`(?:src|href)="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		if strings.HasPrefix(m[1], "http://") || strings.HasPrefix(m[1], "https://") {
			t.Errorf("the page links to %q", m[1])
		}
	}
	csp := w.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("content security policy %q: want %q", csp, want)
		}
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
}

// The refresh is a meta tag, because there is no script to do it (§11.3).
func TestPageRefreshesWithoutScript(t *testing.T) {
	deps, _ := testDeps(t)
	body := render(t, deps).Body.String()
	if !strings.Contains(body, `<meta http-equiv="refresh" content="30">`) {
		t.Error("the page has no 30-second meta refresh")
	}
	if !strings.Contains(body, "prefers-color-scheme: dark") {
		t.Error("the page does not follow the system theme")
	}
}

func TestPageSaysTheIndexIsRebuilding(t *testing.T) {
	deps, _ := testDeps(t)
	deps.IndexReady = func() bool { return false }
	if !strings.Contains(render(t, deps).Body.String(), "index rebuilding") {
		t.Fatal("the page does not say that the index is rebuilding")
	}
}

// Low disk changes what the cache does — what is not held is proxied — so it
// is on the page, and only when it applies (spec §10).
func TestPageSaysWhenTheDiskIsFull(t *testing.T) {
	deps, _ := testDeps(t)
	if strings.Contains(render(t, deps).Body.String(), "low disk") {
		t.Fatal("the page warns about the disk while the engine is caching")
	}
	deps.Engine = fakeEngine{st: cache.Status{LowDisk: true}}
	if !strings.Contains(render(t, deps).Body.String(), "low disk") {
		t.Fatal("the page does not say that the disk is full")
	}
}

// A guide is rendered for the host the client used, exactly as /_guides/
// renders it — through the same trusted-proxy rule.
func TestPageRendersTheGuideForTheForwardedHost(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Trusted = func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	body := render(t, deps, "X-Forwarded-Host", "mirror.corp", "X-Forwarded-Proto", "https").Body.String()
	if !strings.Contains(body, "index-url = https://mirror.corp/pypi/simple/") {
		t.Errorf("the snippet was not rendered for the forwarded host:\n%s", body)
	}
	// And not at all from an untrusted peer.
	deps.Trusted = nil
	body = render(t, deps, "X-Forwarded-Host", "evil.example").Body.String()
	if strings.Contains(body, "evil.example") {
		t.Error("an untrusted peer's forwarded host reached the page")
	}
}

// An instance that has just started renders: this is exactly when an operator
// looks at the page.
func TestPageWithoutASnapshot(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Source = nil
	body := render(t, deps).Body.String()
	if !strings.Contains(body, "not collected yet") {
		t.Error("the page does not say that the figures are not in yet")
	}
	if !strings.Contains(body, "pypi") {
		t.Error("the repos are missing")
	}
}

func TestPageOfAnEmptyInstance(t *testing.T) {
	body := render(t, Deps{Now: func() time.Time { return testTime }}).Body.String()
	if !strings.Contains(body, "No repository is enabled.") {
		t.Errorf("an instance with no repo renders:\n%s", body)
	}
	if !strings.Contains(body, "Nothing notable has happened.") {
		t.Error("the empty event ring is not explained")
	}
}

func TestPageMethods(t *testing.T) {
	deps, _ := testDeps(t)
	h := Handler(deps)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: status %d, %d bytes", w.Code, w.Body.Len())
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE: status %d", w.Code)
	}
}

// A package name is shown, as §11.3 allows, but it is data from an upstream:
// it must be escaped like anything else.
func TestPageEscapesWhatItShows(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos[0].Top[0].Name = `<script>alert(1)</script>`
	body := render(t, deps).Body.String()
	if strings.Contains(body, "<script>") {
		t.Fatalf("a package name was not escaped:\n%s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Error("the escaped name is missing")
	}
}

func TestSparkline(t *testing.T) {
	// A gap (a negative value) breaks the line instead of dropping it to the
	// floor, which would read as an outage that did not happen.
	svg := string(sparkline([]float64{1, -1, 1, 1}, 1, false))
	if n := strings.Count(svg, "<polyline"); n != 1 {
		t.Errorf("%d polylines, want 1 (the run of two points):\n%s", n, svg)
	}
	if !strings.Contains(svg, "<circle") {
		t.Errorf("a lonely point is not drawn:\n%s", svg)
	}
	if empty := string(sparkline(nil, 0, false)); !strings.Contains(empty, "no history") {
		t.Errorf("an empty series: %s", empty)
	}
	// A flat zero series still draws a line, at the bottom.
	if flat := string(sparkline([]float64{0, 0, 0}, 0, false)); !strings.Contains(flat, "<polyline") {
		t.Errorf("a flat series: %s", flat)
	}
}

func TestHumanBytes(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"}, {1023, "1023 B"}, {1024, "1.0 KiB"}, {1536, "1.5 KiB"},
		{100 << 20, "100 MiB"}, {3 << 30, "3.0 GiB"}, {1 << 50, "1.0 PiB"},
	} {
		if got := humanBytes(tc.n); got != tc.want {
			t.Errorf("humanBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestCountAndPercent(t *testing.T) {
	for _, tc := range []struct {
		n    int64
		want string
	}{{0, "0"}, {999, "999"}, {1000, "1 000"}, {1234567, "1 234 567"}, {-4321, "-4 321"}} {
		if got := count(tc.n); got != tc.want {
			t.Errorf("count(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
	if got := percentString(-1); got != "—" {
		t.Errorf("a ratio with nothing to divide: %q", got)
	}
	if got := percentString(0.756); got != "75.6 %" {
		t.Errorf("percentString(0.756) = %q", got)
	}
	if got := percentOf(1, 0); got != -1 {
		t.Errorf("percentOf(1, 0) = %d", got)
	}
}

func TestHumanDuration(t *testing.T) {
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{0, "just started"},
		{45 * time.Second, "45s"},
		{90 * time.Second, "1m 30s"},
		{90 * time.Minute, "1h 30m"},
		{50 * time.Hour, "2d 2h"},
	} {
		if got := humanDuration(tc.d); got != tc.want {
			t.Errorf("humanDuration(%s) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

// TestAnUpstreamThatFailedOnceIsNotCalledRecovered: an upstream that refused
// one connection and has not been asked since has recovered from nothing —
// nobody tried. The badge says what is true (it is up, and there was an error
// at that time) and the message itself stays in the title, where it does not
// push the badges of a repo with several upstreams off the line.
func TestAnUpstreamThatFailedOnceIsNotCalledRecovered(t *testing.T) {
	deps, _ := testDeps(t)
	failed := testTime.Add(-90 * time.Second)
	deps.Engine = fakeEngine{st: cache.Status{Repos: []cache.RepoStatus{
		{Name: "pypi", Upstreams: []cache.UpstreamStatus{
			{Name: "pypi.org", LastError: "dial tcp: connection refused", LastErrorAt: failed},
		}},
		{Name: "tools", Upstreams: []cache.UpstreamStatus{{Name: "up"}}},
	}}}
	body := render(t, deps).Body.String()
	if strings.Contains(body, "recovered") {
		t.Error(`the page says "recovered" for an upstream nobody asked again`)
	}
	for _, want := range []string{
		"pypi.org: up · last error " + failed.UTC().Format(time.RFC3339),
		`title="dial tcp: connection refused`,
		"up: up",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
	// A healthy upstream has no detail to show, and its badge no empty title,
	// in the summary row or on the card.
	if strings.Contains(body, `title=""`) {
		t.Error(`a badge carries an empty title=""`)
	}
	if strings.Count(body, `title="dial tcp: connection refused`) != 2 {
		t.Error("the failed upstream's title is not on both its summary badge and its card badge")
	}
}

// On a phone the whole document would scroll sideways: the events table is
// as wide as its longest message. It scrolls inside its own box, like the
// traffic table, and the message column wraps.
func TestTheEventsTableScrollsInsideItsOwnBox(t *testing.T) {
	deps, _ := testDeps(t)
	body := render(t, deps).Body.String()
	i := strings.Index(body, `<table class="events">`)
	if i < 0 {
		t.Fatal("the events table is missing")
	}
	if !strings.Contains(body[max(0, i-120):i], "overflow-x:auto") {
		t.Error("the events table is not in a box that scrolls")
	}
	if !strings.Contains(body, "overflow-wrap: anywhere") {
		t.Error("a long message does not wrap")
	}
}

// One line per upstream that announced a pull budget (OCI spec §7.3), and
// none for the others.
func TestPageShowsThePullBudget(t *testing.T) {
	deps, _ := testDeps(t)
	seen := testTime.Add(-time.Minute)
	deps.Engine = fakeEngine{st: cache.Status{Repos: []cache.RepoStatus{
		{Name: "pypi", Upstreams: []cache.UpstreamStatus{{Name: "docker.io", RateLimit: 100, RateRemaining: 94, RateLimitAt: seen}}},
		{Name: "tools", Upstreams: []cache.UpstreamStatus{{Name: "up"}}},
	}}}
	body := render(t, deps).Body.String()
	want := "docker.io: pull budget 94 of 100, seen " + seen.UTC().Format(time.RFC3339)
	if strings.Count(body, "pull budget") != 1 || !strings.Contains(body, want) {
		t.Errorf("the page does not say %q once:\n%s", want, body)
	}
}

// hostedOnlyTemplate is a guide scoped to hosted repos, as raw's upload
// guide is (Plan P ruling R18).
type hostedOnlyTemplate struct{ fakeTemplate }

func (hostedOnlyTemplate) ForRepo(r *config.Repo) bool { return r.Hosted() }

// A repo's card offers the guides that apply to it (Plan P ruling R27): a
// proxy raw repo neither links nor renders the upload guide of hosted ones,
// even when the format registers it first.
func TestPageOffersOnlyTheGuidesOfTheRepo(t *testing.T) {
	deps, _ := testDeps(t)
	reg := guides.New()
	reg.Add(config.FormatRaw, hostedOnlyTemplate{fakeTemplate{env: "upload", title: "upload"}})
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl"})
	deps.Guides = reg
	body := render(t, deps).Body.String()
	if strings.Contains(body, "/_guides/tools/upload") {
		t.Error("the proxy repo's card links the upload guide of hosted repos")
	}
	if !strings.Contains(body, "/_guides/tools/curl") || !strings.Contains(body, "Point curl at this instance.") {
		t.Errorf("the proxy repo's card does not show its curl guide:\n%s", body)
	}
}

func TestPageTunnelCard(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos = append(deps.Config.Repos, &config.Repo{Name: "payments", Format: config.FormatTunnel})
	if err := deps.Config.Repos[2].SetTunnel([]string{"api.stripe.com:443"}, nil); err != nil {
		t.Fatal(err)
	}
	deps.Tunnels = func(string) tunnel.Figures {
		return tunnel.Figures{Open: 4, Opened: 3, Refused: 2, In: 1 << 20, Out: 2 << 20}
	}
	body := render(t, deps).Body.String()
	i := strings.Index(body, `id="repo-payments"`)
	if i < 0 {
		t.Fatal("no card for payments")
	}
	card := body[i:]
	for _, want := range []string{"api.stripe.com:443", "open", "opened (24 h)", "refused (24 h)", "1.0 MiB", "2.0 MiB"} {
		if !strings.Contains(card, want) {
			t.Errorf("the tunnel card does not contain %q", want)
		}
	}
	for _, not := range []string{"<h3>store</h3>", "<h3>traffic</h3>", "hit ratio per hour"} {
		if strings.Contains(card, not) {
			t.Errorf("the tunnel card contains %q", not)
		}
	}
}
