package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// withOCI adds two oci repos, docker (the default) and ghcr, and lets the
// test change the configuration further.
func withOCI(more func(*config.Config)) func(*rigOptions) {
	return func(o *rigOptions) {
		o.Configure = func(c *config.Config) {
			c.Repos = append(c.Repos,
				&config.Repo{Name: "docker", Format: config.FormatOCI, Upstreams: []*config.Upstream{{
					Name: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true, MaxDownloads: 4,
				}}},
				&config.Repo{Name: "ghcr", Format: config.FormatOCI, Upstreams: []*config.Upstream{{
					Name: "ghcr.io", URL: "https://ghcr.io/", MaxDownloads: 4,
				}}},
			)
			c.OCI.DefaultRepo = "docker"
			if more != nil {
				more(c)
			}
		}
	}
}

// The two rules of OCI spec §4.1: a first segment that names an enabled oci
// repo picks that repo, and its format sees /v2/ and the rest; anything else
// is the default repo's, with the path as it came.
func TestOCIRouting(t *testing.T) {
	g := newRig(t, withOCI(nil))
	for path, want := range map[string]string{
		"/v2/":                             "repo=docker path=/v2/",
		"/v2":                              "repo=docker path=/v2/",
		"/v2/library/nginx/manifests/1.27": "repo=docker path=/v2/library/nginx/manifests/1.27",
		"/v2/nginx/blobs/sha256:abc":       "repo=docker path=/v2/nginx/blobs/sha256:abc",
		"/v2/ghcr/owner/app/manifests/v1":  "repo=ghcr path=/v2/owner/app/manifests/v1",
		"/v2/ghcr/":                        "repo=ghcr path=/v2/",
		"/v2/ghcr":                         "repo=ghcr path=/v2/",
		// The default repo is exempt from rule 1 (§4.1): its name as the
		// first segment is a Docker Hub namespace, as in docker/dockerfile.
		"/v2/docker/ghcr/app/manifests/v1": "repo=docker path=/v2/docker/ghcr/app/manifests/v1",
		// A repo of another format is not an oci repo: rule 2.
		"/v2/tools/x/manifests/v1": "repo=docker path=/v2/tools/x/manifests/v1",
		"/v2/ghcrx/manifests/v1":   "repo=docker path=/v2/ghcrx/manifests/v1",
		"/v2/_catalog":             "repo=docker path=/v2/_catalog",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	// The format is told the prefix a rule-1 request came with, so that a
	// URL it writes for the client, such as a tags/list Link, keeps it.
	for path, want := range map[string]string{
		"/v2/ghcr/owner/app/tags/list": "/v2/ghcr",
		"/v2/ghcr":                     "/v2/ghcr",
		"/v2/library/nginx/tags/list":  "none",
	} {
		if resp, _ := g.get(path); resp.Header.Get("X-Test-Prefix") != want {
			t.Errorf("GET %s: prefix %q, want %q", path, resp.Header.Get("X-Test-Prefix"), want)
		}
	}
	// An oci repo is reached under /v2/ only: its name at the root is not a
	// route, and neither are the paths around /v2.
	for _, path := range []string{"/docker", "/docker/", "/docker/v2/", "/ghcr/owner/app", "/v2x/", "/v3/"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
}

// The default repo is exempt from rule 1 (OCI spec §4.1): Docker Hub keeps
// images of its own under the docker/ namespace, such as docker/dockerfile,
// the BuildKit frontend every `# syntax=` line pulls, and the built-in repo
// is called docker too. Were rule 1 applied to it, docker/dockerfile would
// reach the docker repo as the image dockerfile, which Docker Hub reads as
// library/dockerfile, and a dockerd that uses the mirror would fall back to
// Docker Hub without a word. The other repos keep rule 1.
func TestDefaultRepoIsExemptFromRule1(t *testing.T) {
	g := newRig(t, withOCI(nil))
	for path, want := range map[string]string{
		"/v2/docker/dockerfile/manifests/1":  "repo=docker path=/v2/docker/dockerfile/manifests/1",
		"/v2/docker/buildx-bin/blobs/sha256": "repo=docker path=/v2/docker/buildx-bin/blobs/sha256",
		"/v2/docker/":                        "repo=docker path=/v2/docker/",
		"/v2/ghcr/x/manifests/1":             "repo=ghcr path=/v2/x/manifests/1",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	// No prefix was taken off, so none is handed to the format.
	if resp, _ := g.get("/v2/docker/dockerfile/tags/list"); resp.Header.Get("X-Test-Prefix") != "none" {
		t.Errorf("prefix %q for an image of the default repo", resp.Header.Get("X-Test-Prefix"))
	}
	// With ghcr as the default, docker is an ordinary repo again and ghcr's
	// name is an image namespace of ghcr.
	g = newRig(t, withOCI(func(c *config.Config) { c.OCI.DefaultRepo = "ghcr" }))
	for path, want := range map[string]string{
		"/v2/docker/dockerfile/manifests/1": "repo=docker path=/v2/dockerfile/manifests/1",
		"/v2/ghcr/x/manifests/1":            "repo=ghcr path=/v2/ghcr/x/manifests/1",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("default ghcr, GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
}

// With no default repo, bare /v2/<name> has no owner (OCI spec §5.2), and
// the named repos still answer. The probe is the listener's, answered by
// the server itself (Plan S ruling S32).
func TestOCIWithoutADefaultRepo(t *testing.T) {
	g := newRig(t, withOCI(func(c *config.Config) { c.OCI.DefaultRepo = "" }))
	for _, path := range []string{"/v2/library/nginx/manifests/latest", "/v2/_catalog"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
	for _, path := range []string{"/v2/", "/v2"} {
		if resp, body := g.get(path); resp.StatusCode != http.StatusOK || body != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
			t.Errorf("GET %s: %d %q", path, resp.StatusCode, body)
		}
	}
	if resp, body := g.get("/v2/ghcr/owner/app/manifests/v1"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "repo=ghcr ") {
		t.Errorf("GET /v2/ghcr/...: %d %q", resp.StatusCode, body)
	}
}

// A request routed to an oci repo is logged and counted like any repo's:
// with its repo, the path the client asked for, and the repo's metrics.
func TestOCIRequestsAreLoggedWithTheirRepo(t *testing.T) {
	g := newRig(t, withOCI(nil))
	g.get("/v2/ghcr/owner/app/manifests/v1")
	eventually(t, "the request line", func() bool { return g.requestLines() == 1 })
	attrs, _ := g.logs.find("request")
	if attrs["repo"] != "ghcr" || attrs["path"] != "/v2/ghcr/owner/app/manifests/v1" || attrs["status"] != int64(200) {
		t.Errorf("request line %v", attrs)
	}
	_, metrics := g.get("/_metrics")
	if !strings.Contains(metrics, `kissmirror_client_requests_total{repo="ghcr",format="oci",result="hit"} 1`) {
		t.Errorf("the request was not counted for ghcr:\n%s", metrics)
	}
}

// Aliases route a prefix to a repo exactly as if it were /<repo> (OCI spec
// §4.4), and the log keeps the path the client used.
func TestAliases(t *testing.T) {
	g := newRig(t, withOCI(func(c *config.Config) {
		c.Repo("tools").Aliases = []string{"/repository/tools-all", "/nexus"}
		c.Repo("ghcr").Aliases = []string{"/repository/ghcr"}
	}))
	g.serveFile("/dist/a.txt", "through the alias")
	g.serveFile("/", "the listing")
	for path, want := range map[string]string{
		"/repository/tools-all/dist/a.txt": "through the alias",
		"/nexus/dist/a.txt":                "through the alias",
		"/repository/tools-all":            "the listing",
		"/repository/tools-all/":           "the listing",
	} {
		resp, body := g.get(path)
		if resp.StatusCode != http.StatusOK || body != want {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	for _, path := range []string{"/repository/tools-allx/dist/a.txt", "/repository", "/nexusx/a.txt", "/repository/ghcr/v2/"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
	for _, attrs := range g.logs.all("request") {
		if attrs["path"] == "/nexus/dist/a.txt" {
			if attrs["repo"] != "tools" {
				t.Errorf("the alias was logged as %v", attrs)
			}
			return
		}
	}
	t.Error("no request line names the path the client used")
}

// An alias's prefix goes with the request (format.WithPrefix), so that a
// format that writes absolute URLs for the client, as npm's tarball URLs
// are (npm spec §4.3), keeps it on the route it chose. Through /<repo>
// nothing is set, and the format's default is the repo's own prefix.
func TestAnAliasPassesItsPrefixToTheFormat(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Configure = func(c *config.Config) { c.Repo("stubs").Aliases = []string{"/repository/npm-group"} }
	})
	g.setStub(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, format.Prefix(r, "none")+" "+r.URL.Path)
	})
	for path, want := range map[string]string{
		"/repository/npm-group/lodash":        "/repository/npm-group /lodash",
		"/repository/npm-group/@types%2fnode": "/repository/npm-group /@types/node",
		"/stubs/lodash":                       "none /lodash",
	} {
		if resp, body := g.get(path); resp.StatusCode != http.StatusOK || body != want {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
}

// withRepoListener gives the docker repo a listener of its own.
func withRepoListener(o *rigOptions) {
	withOCI(func(c *config.Config) {
		c.Repo("docker").Listen = "127.0.0.1:0"
		c.Repo("tools").Aliases = []string{"/repository/tools-all"}
	})(o)
}

// repoGet sends a GET to a repo's own listener.
func (g *rig) repoGet(repo, path string) (*http.Response, string) {
	g.t.Helper()
	addr := g.srv.RepoAddr(repo)
	if addr == "" {
		g.t.Fatalf("%s has no listener", repo)
	}
	scheme := "http://"
	if g.cfg.TLS.Enabled() {
		scheme = "https://"
	}
	resp, err := g.client.Get(scheme + addr + path)
	if err != nil {
		g.t.Fatalf("GET %s on %s's listener: %v", path, repo, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// On a repo's own listener the whole of /v2/ is that repo: rule 2 with the
// repo as the default, and never rule 1 (OCI spec §4.4). Nothing else is
// served there.
func TestRepoListener(t *testing.T) {
	g := newRig(t, withRepoListener)
	if g.srv.RepoAddr("docker") == "" || g.srv.RepoAddr("ghcr") != "" || g.srv.RepoAddr("tools") != "" {
		t.Fatalf("listeners: docker %q, ghcr %q", g.srv.RepoAddr("docker"), g.srv.RepoAddr("ghcr"))
	}
	for path, want := range map[string]string{
		"/v2/":                            "repo=docker path=/v2/",
		"/v2":                             "repo=docker path=/v2/",
		"/v2/library/nginx/manifests/1":   "repo=docker path=/v2/library/nginx/manifests/1",
		"/v2/ghcr/owner/app/manifests/v1": "repo=docker path=/v2/ghcr/owner/app/manifests/v1",
	} {
		resp, body := g.repoGet("docker", path)
		if resp.StatusCode != http.StatusOK || body != want+"\n" {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	for _, path := range []string{"/", "/_health", "/_metrics", "/_status", "/_guides/", "/tools/a.txt",
		"/repository/tools-all/a.txt", "/docker/v2/", "/ghcr/"} {
		if resp, _ := g.repoGet("docker", path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s on the repo listener: %d, want 404", path, resp.StatusCode)
		}
	}
	// The main listener keeps both rules.
	if _, body := g.get("/v2/ghcr/owner/app/manifests/v1"); !strings.HasPrefix(body, "repo=ghcr ") {
		t.Errorf("the main listener lost rule 1: %q", body)
	}
	// The repo listener logs like the main one, with the repo.
	g.repoGet("docker", "/v2/library/alpine/manifests/3")
	found := false
	for _, attrs := range g.logs.all("request") {
		if attrs["path"] == "/v2/library/alpine/manifests/3" && attrs["repo"] == "docker" {
			found = true
		}
	}
	if !found {
		t.Error("no request line for the repo listener's request")
	}
}

// The repo listener shares the main one's TLS (OCI spec §4.4).
func TestRepoListenerSharesTLS(t *testing.T) {
	g := newRig(t, withRepoListener, func(o *rigOptions) { o.TLS = true })
	resp, body := g.repoGet("docker", "/v2/")
	if resp.StatusCode != http.StatusOK || resp.TLS == nil || body != "repo=docker path=/v2/\n" {
		t.Fatalf("status %d, tls %v, body %q", resp.StatusCode, resp.TLS != nil, body)
	}
	// Plain HTTP on the TLS port is not an answer.
	plain := &http.Client{Timeout: 5 * time.Second}
	if resp, err := plain.Get("http://" + g.srv.RepoAddr("docker") + "/v2/"); err == nil && resp.StatusCode == http.StatusOK {
		resp.Body.Close()
		t.Error("the repo listener answered plain HTTP while TLS is set")
	}
}

// Shutdown stops the repo listeners with the main one, with the same grace:
// a request in flight there finishes, and then nothing is accepted.
func TestShutdownStopsRepoListeners(t *testing.T) {
	g := newRig(t, withRepoListener)
	addr := g.srv.RepoAddr("docker")
	release := make(chan struct{})
	inFlight := make(chan struct{})
	g.setOCIStub(func(w http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
		io.WriteString(w, "finished\n")
	})
	slow := make(chan string, 1)
	go func() {
		_, body := g.repoGet("docker", "/v2/slow/manifests/1")
		slow <- body
	}()
	<-inFlight
	done := make(chan error, 1)
	go func() { done <- g.srv.Shutdown(context.Background(), 0, 5*time.Second) }()
	// The listener closes as the shutdown begins; the request in flight is
	// still being served.
	eventually(t, "the repo listener to close", func() bool {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			conn.Close()
		}
		return err != nil
	})
	close(release)
	if body := <-slow; body != "finished\n" {
		t.Errorf("the request in flight got %q", body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The real oci format behind a repo listener answers the probe of §4.1.
func TestRepoListenerProbe(t *testing.T) {
	g := newRig(t, withRepoListener, func(o *rigOptions) { o.RealOCI = true })
	resp, body := g.repoGet("docker", "/v2/")
	if resp.StatusCode != http.StatusOK || body != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("the probe through the real format: %d %q", resp.StatusCode, body)
	}
}

// A listener that cannot be bound stops the start, like the main one, and
// names the repo.
func TestRepoListenerBindFailure(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	cfg := &config.Config{Listen: "127.0.0.1:0", OCI: config.OCI{DefaultRepo: "docker"}, Repos: []*config.Repo{{
		Name: "docker", Format: config.FormatOCI, Listen: busy.Addr().String(),
	}}}
	srv, err := New(Options{Config: cfg, Registry: metrics.NewRegistry(),
		Formats: map[string]format.Format{config.FormatOCI: oci.New(format.Deps{})}})
	if err != nil {
		t.Fatal(err)
	}
	err = srv.Listen()
	if err == nil || !strings.Contains(err.Error(), `repo "docker"`) {
		t.Fatalf("err %v", err)
	}
	srv.Shutdown(context.Background(), 0, time.Second)
}

// The whole stack, real format included: the probe of §4.1 through the main
// listener, counted against the default repo with no cache result.
func TestProbeThroughTheStack(t *testing.T) {
	g := newRig(t, withOCI(nil), func(o *rigOptions) { o.RealOCI = true })
	resp, body := g.get("/v2/")
	if resp.StatusCode != http.StatusOK || body != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("status %d, body %q, headers %v", resp.StatusCode, body, resp.Header)
	}
	eventually(t, "the request line", func() bool { return g.requestLines() == 1 })
	if attrs, _ := g.logs.find("request"); attrs["repo"] != "docker" || attrs["result"] != "none" {
		t.Errorf("request line %v", attrs)
	}
	if out := g.lastOutcome(); out.Result != "" || out.Status != http.StatusOK {
		t.Errorf("outcome %+v", out)
	}
	resp, body = g.get("/v2/ghcr/owner/app/blobs/uploads/")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(cache.CacheHeader) != string(cache.NotFound) {
		t.Errorf("an unknown route: %d %q", resp.StatusCode, body)
	}
}
