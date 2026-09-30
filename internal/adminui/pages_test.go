package adminui

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/dashboard"
)

func TestBlobsPage(t *testing.T) {
	g := newRig(t)
	for i := range 5 {
		g.svc.blobs = append(g.svc.blobs, admin.Blob{Hex: fmt.Sprintf("%064x", i+1), Size: int64(i+1) << 20, References: int64(i + 1)})
	}
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/blobs?limit=2", s), http.StatusOK)
	for _, want := range []string{
		"4 blobs", "40.0 MiB", "50.0 MiB saved", // the dedup figures on top
		fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2), "2.0 MiB",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the blobs page does not contain %q", want)
		}
	}
	if strings.Contains(body, fmt.Sprintf("%064x", 3)) {
		t.Error("the page is not bounded by its limit")
	}
	// A full page links to the next one, after its last digest.
	next := "/_admin/blobs?after=" + fmt.Sprintf("%064x", 2) + "&amp;limit=2"
	if !strings.Contains(body, next) {
		t.Fatalf("no link to the next page %q:\n%s", next, body)
	}
	body = wantPage(t, g.get("/_admin/blobs?after="+fmt.Sprintf("%064x", 4)+"&limit=2", s), http.StatusOK)
	if !strings.Contains(body, fmt.Sprintf("%064x", 5)) || strings.Contains(body, "after="+fmt.Sprintf("%064x", 5)) {
		t.Errorf("the last page:\n%s", body)
	}
	g.svc.ready = false
	body = wantPage(t, g.get("/_admin/blobs", s), http.StatusServiceUnavailable)
	if !strings.Contains(body, "walk=1") {
		t.Errorf("the blobs page offers no walk while the index rebuilds:\n%s", body)
	}
}

func TestEventsPage(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/events", s), http.StatusOK)
	breaker, rebuilt := strings.Index(body, "the breaker opened"), strings.Index(body, "the index was rebuilt")
	if breaker < 0 || rebuilt < 0 || breaker > rebuilt {
		t.Errorf("the events are not all there, newest first:\n%s", body)
	}
	for _, want := range []string{
		"pypi.org", "breaker open", "dial tcp: connection refused",
		testTime.Add(-2 * time.Minute).Format(time.RFC3339), // when the error was
		"mirror", "docker.io", "pull budget 0 of 100",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the events page does not contain %q", want)
		}
	}
}

func TestCleanupPage(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.get("/_admin/cleanup", s), http.StatusOK)
	for _, want := range []string{"100 GiB", "90", "03:30", "pypi", "30", "Run cleanup now", "No cleanup has been run from this page"} {
		if !strings.Contains(body, want) {
			t.Errorf("the cleanup page does not contain %q", want)
		}
	}
	if len(g.svc.cleanups) != 0 {
		t.Fatal("a GET ran a cleanup")
	}
	body = wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusOK)
	if len(g.svc.cleanups) != 1 || g.svc.cleanups[0] != "admin" {
		t.Fatalf("cleanups %v, want one with the API's reason", g.svc.cleanups)
	}
	for _, want := range []string{"<dl", "<dt>deleted</dt>", "<dd>3</dd>", "by_rule.unused.bytes", "4096"} {
		if !strings.Contains(body, want) {
			t.Errorf("the report does not contain %q:\n%s", want, body)
		}
	}
	// The last report stays on the page.
	body = wantPage(t, g.get("/_admin/cleanup", s), http.StatusOK)
	if !strings.Contains(body, "by_rule.unused.bytes") || !strings.Contains(body, testTime.Format(time.RFC3339)) {
		t.Errorf("the last report is not shown:\n%s", body)
	}
}

func TestCleanupRefusals(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	g.svc.ready = false
	body := wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusServiceUnavailable)
	if !strings.Contains(body, "rebuilt") {
		t.Errorf("a cleanup while the index rebuilds:\n%s", body)
	}
	g.svc.cleanupErr = errors.New("admin: a cleanup pass is already running")
	body = wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusInternalServerError)
	if !strings.Contains(body, "already running") {
		t.Errorf("a refused cleanup:\n%s", body)
	}
}

// An instance without a cleanup worker answers the API's 503, not a 500:
// it is a state of the instance, not a failure (the review's M3).
func TestCleanupWithoutAWorkerIsUnavailable(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	g.svc.cleanupErr = fmt.Errorf("%w: this instance runs no cleanup", admin.ErrUnavailable)
	body := wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusServiceUnavailable)
	if !strings.Contains(body, "this instance runs no cleanup") || strings.Contains(body, "admin: unavailable") {
		t.Errorf("the page does not say the sentence alone:\n%s", body)
	}
	if got := statusOf(g.svc.cleanupErr); got != http.StatusServiceUnavailable {
		t.Errorf("statusOf = %d, want 503", got)
	}
}

func TestConfigPage(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/config", s), http.StatusOK)
	if !strings.Contains(body, "<pre>") || !strings.Contains(body, "pypi:") || !strings.Contains(body, "max_size: 100GiB") {
		t.Errorf("the configuration page:\n%s", body)
	}
}

func TestGuidesPage(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/guides", s), http.StatusOK)
	for _, want := range []string{
		`href="/_guides/pypi/pip"`, `href="/_guides/pypi/uv"`, `href="/_guides/tools/curl"`, `href="/_guides/"`,
		`id="repo-pypi"`, "Use pip", "http://mirror.test:8080",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the guides page does not contain %q", want)
		}
	}
}

// A UI without a status document or guides still renders its pages: an
// instance that is starting shows what it has.
func TestPagesWithoutOptionalDeps(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Status, d.Guides = nil, nil })
	s, _ := g.signIn()
	for _, p := range []string{"/_admin/events", "/_admin/blobs", "/_admin/guides", "/_admin/objects"} {
		wantPage(t, g.get(p, s), http.StatusOK)
	}
}

// The signed-in pages use the dashboard's own stylesheet (§5).
func TestPagesUseTheDashboardStyle(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	for _, p := range []string{"/_admin/login", "/_admin/events"} {
		cookie := s
		if p == "/_admin/login" {
			cookie = nil
		}
		body := g.get(p, cookie).Body.String()
		if !strings.Contains(body, strings.TrimSpace(dashboard.CSS)[:80]) {
			t.Errorf("%s does not carry the dashboard's CSS", p)
		}
	}
}
