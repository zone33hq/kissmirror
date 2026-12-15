package server

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

func TestRootIsOneLine(t *testing.T) {
	g := newRig(t)
	resp, body := g.get("/")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content type %q", ct)
	}
	if !strings.HasPrefix(body, "KissMirror ") || !strings.Contains(body, guides.Path) || strings.Count(body, "\n") != 1 {
		t.Errorf("body %q", body)
	}
}

// An unknown or disabled repo answers 404 (spec §8.1), and it never reaches
// a format.
func TestUnknownRepoIsNotFound(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/nope", "/nope/", "/nope/a/b", "/toolsx/a"} {
		resp, _ := g.get(path)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, resp.StatusCode)
		}
	}
}

// A repo without its trailing slash is the repo's root, not a missing page:
// the format answers it.
func TestRepoWithoutTrailingSlash(t *testing.T) {
	g := newRig(t)
	g.serveFile("/", "the listing")
	resp, body := g.get("/tools")
	if resp.StatusCode != http.StatusOK || body != "the listing" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// The reserved paths of §8.1: /_status and the dashboard are a later step.
func TestReservedPaths(t *testing.T) {
	g := newRig(t)
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/_health", http.StatusOK},
		{"/_metrics", http.StatusOK},
		{guides.Path, http.StatusOK},
		{"/_status", http.StatusNotFound},
		{"/_", http.StatusNotFound},
		{"/_anything/else", http.StatusNotFound},
	} {
		if resp, _ := g.get(tc.path); resp.StatusCode != tc.want {
			t.Errorf("GET %s: status %d, want %d", tc.path, resp.StatusCode, tc.want)
		}
	}
}

func TestFixedEndpointsRefuseOtherMethods(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/", "/_health", "/_metrics", guides.Path} {
		resp, _, err := g.try(http.MethodPost, path)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("POST %s: status %d, allow %q", path, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
}

func TestHealth(t *testing.T) {
	writable := true
	g := newRig(t, func(o *rigOptions) { o.Health = func() bool { return writable } })
	resp, body := g.get("/_health")
	if resp.StatusCode != http.StatusOK || body != "ok\n" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("a health answer must never be cached: %q", cc)
	}
	writable = false
	if resp, body := g.get("/_health"); resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(body, "not writable") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
}

// A mirror has nothing for a search index, and crawlers that reach a public
// instance otherwise probe its repos, /_status and /_mcp and collect 401s
// (spec §8.1).
func TestRobotsTxtDisallowsEverything(t *testing.T) {
	g := newRig(t)
	resp, body := g.get("/robots.txt")
	if resp.StatusCode != http.StatusOK || body != "User-agent: *\nDisallow: /\n" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type %q, want text/plain", ct)
	}
}

func TestMetricsAreTheTextFormat(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.get("/tools/a.txt")
	resp, body := g.get("/_metrics")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("content type %q", ct)
	}
	for _, want := range []string{
		"# TYPE kissmirror_client_requests_total counter",
		`kissmirror_client_requests_total{repo="tools",format="raw",result="miss"}`,
		"# TYPE kissmirror_client_request_duration_seconds histogram",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the metrics do not contain %q:\n%s", want, body)
		}
	}
}

// The guides are served from the front door, rendered for the host the
// client used.
func TestGuidesAreServed(t *testing.T) {
	g := newRig(t)
	if resp, body := g.get(guides.Path); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/_guides/tools/curl") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	resp, body := g.get(guides.Path + "tools/curl")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, g.srv.URL()+"/tools/") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	// A repo whose format ships no guide has none.
	if resp, _ := g.get(guides.Path + "stubs/curl"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d, want 404", resp.StatusCode)
	}
}

// A repo whose format this build does not serve is a wiring mistake: it must
// be seen at start.
func TestMissingFormatIsAStartupError(t *testing.T) {
	_, err := New(Options{
		Config:   &config.Config{Listen: "127.0.0.1:0", Repos: []*config.Repo{{Name: "pypi", Format: "pypi"}}},
		Registry: metrics.NewRegistry(),
		Formats:  map[string]format.Format{},
	})
	if err == nil || !strings.Contains(err.Error(), `format "pypi"`) {
		t.Fatalf("err %v", err)
	}
}

func TestNewRequiresConfigAndRegistry(t *testing.T) {
	if _, err := New(Options{Registry: metrics.NewRegistry()}); err == nil {
		t.Error("a server without a configuration must be refused")
	}
	if _, err := New(Options{Config: &config.Config{}}); err == nil {
		t.Error("a server without a registry must be refused")
	}
}

// The engine and the formats answer through the same front door: what a repo
// serves carries the cache header and is counted once.
func TestRepoIsServedThroughTheFrontDoor(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/tool.tar.gz", "the bytes")
	resp, body := g.get("/tools/dist/tool.tar.gz")
	if resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if got := resp.Header.Get(cache.CacheHeader); got != string(cache.Miss) {
		t.Errorf("%s: %q", cache.CacheHeader, got)
	}
}

// The metric families /_metrics exposes are those of spec §11.4 and no
// others: a label or a name invented here would be a contract change nobody
// asked for, and a duplicate registration would be a panic at start.
// kissmirror_build_info and kissmirror_index_rebuilds_total are registered by
// the command and by the index, not by this rig.
func TestMetricsExposesTheFamiliesOfTheSpec(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "x")
	g.prime("/tools/a.txt", "a.txt")
	g.get("/tools/a.txt")
	g.get("/tools/missing.txt")

	_, body := g.get("/_metrics")
	var got []string
	for _, line := range strings.Split(body, "\n") {
		if name, ok := strings.CutPrefix(line, "# TYPE "); ok {
			got = append(got, strings.Fields(name)[0])
		}
	}
	want := []string{
		"kissmirror_client_request_duration_seconds",
		"kissmirror_client_requests_total",
		"kissmirror_client_response_bytes_total",
		"kissmirror_download_readers_coalesced_total",
		"kissmirror_downloads_in_flight",
		"kissmirror_hash_mismatch_total",
		"kissmirror_index_write_errors_total",
		"kissmirror_negative_cache_entries",
		"kissmirror_negative_cache_hits_total",
		"kissmirror_upstream_breaker_open",
		"kissmirror_upstream_bytes_total",
		"kissmirror_upstream_ratelimit_limit",
		"kissmirror_upstream_ratelimit_remaining",
		"kissmirror_upstream_request_duration_seconds",
		"kissmirror_upstream_requests_total",
	}
	// The rate-limit gauges of OCI spec §7.3 are registered by the upstream
	// package, with its other families. They are expected exactly when it
	// registers them, so that this list is the contract of the tree it is
	// built with, not of a tree where one package is a step behind.
	want = slices.DeleteFunc(want, func(name string) bool {
		return strings.HasPrefix(name, "kissmirror_upstream_ratelimit_") && !registeredByUpstream(t, name)
	})
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("families:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// A repo's requests are labelled by repo, format and result, and nothing
	// carries a package name or a path (spec §11.4).
	if !strings.Contains(body, `kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 1`) {
		t.Errorf("the hit was not counted for the repo:\n%s", body)
	}
}

// registeredByUpstream reports whether upstream.NewMetrics registers the
// family: the families it owns are read from a registry of its own.
func registeredByUpstream(t *testing.T, name string) bool {
	t.Helper()
	reg := metrics.NewRegistry()
	upstream.NewMetrics(reg)
	var b bytes.Buffer
	if err := reg.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	return strings.Contains(b.String(), "# TYPE "+name+" ")
}
