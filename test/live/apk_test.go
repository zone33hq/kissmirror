//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/config"
)

// The apk case of the live suite (apk spec §9): a real apk update, and a real
// package installed, through the alpine repo on Alpine 3.24 and edge,
// through the wolfi repo on wolfi-base pointed at packages.wolfi.dev/os, and
// through the chainguard repo on wolfi-base as it ships, with the images' own
// keys; and no package download redirected to a host its preset does not
// list in file_hosts (§5.1: dl-cdn.alpinelinux.org and packages.wolfi.dev
// redirect nothing, apk.cgr.dev redirects to Cloudflare R2, and this is where
// a host that starts redirecting elsewhere shows).
//
// The repos are catalogue entries that exist only when a configuration lists
// them, so this case runs the binary with a configuration of its own, all
// listed by their bare names, on ports of its own. The images are run as they
// are published, their repositories file untouched but for the wolfi case,
// which writes the file of a Wolfi image built with apko or melange (a
// setup line): the guide's snippet, as the instance serves it at
// /_guides/<repo>/<env>, is what points apk at the mirror, so an image whose
// file names a host the guide does not rewrite fails here, with the repo
// holding nothing.

// apkLiveRepos are the repos of apk spec §5.1, each with its preset.
var apkLiveRepos = []struct{ repo, preset string }{
	{"alpine", "dl-cdn.alpinelinux.org"},
	{"wolfi", "packages.wolfi.dev"},
	{"chainguard", "apk.cgr.dev"},
}

// apkLivePackage is what every case installs: small, in Alpine's main and in
// Wolfi, with a dependency of its own, and a command that says it runs.
const apkLivePackage = "jq"

// apkCase is one container: the guide snippet it runs, rendered for its repo,
// the matrix row whose image it runs, and what it runs before the snippet.
type apkCase struct {
	name, row, repo, env, snippet, setup string
}

var apkCases = []apkCase{
	{"alpine-3.24", "apk-alpine324", "alpine", "alpine", "repositories.alpine", ""},
	// alpine:edge names https://cdn.alpinelinux.org/edge/, which the
	// guide's sed rewrites as it does dl-cdn's.
	{"alpine-edge", "apk-edge", "alpine", "alpine", "repositories.alpine", ""},
	{"wolfi", "apk-wolfi", "wolfi", "wolfi", "repositories.wolfi", "echo https://packages.wolfi.dev/os > /etc/apk/repositories\n"},
	{"chainguard", "apk-chainguard", "chainguard", "chainguard", "repositories.chainguard", ""},
}

func TestLiveAPK(t *testing.T) {
	requireDocker(t)
	requireAPKHosts(t)
	cfgPath, cfg := apkConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}
	for _, c := range apkCases {
		t.Run(c.name, func(t *testing.T) {
			snippet := in.servedSnippet(t, c.repo, c.env, c.snippet)
			ref := matrixImage(t, c.row)
			pull(t, c.name, ref)
			script := "set -e\n" + c.setup +
				"cat > /tmp/km-snippet <<'KM_SNIPPET'\n" + snippet + "\nKM_SNIPPET\n" +
				"sh -e /tmp/km-snippet\n" +
				"apk update\n" +
				"apk add " + apkLivePackage + "\n" +
				apkLivePackage + " --version\n" +
				"echo KM-OK\n"
			out := in.apkRun(t, ref, script)
			t.Logf("%s", tail(out, 15))
			in.assertAPKRepo(t, cfg.Repo(c.repo))
		})
	}
}

// apkConfig writes the configuration of the apk case: the two built-in repos
// listed by their bare names, which is how a user turns them on (defaults
// first-run spec §2.1), so that the catalogue's definitions are what the live
// suite runs against, and nothing else.
func apkConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range apkLiveRepos {
		fmt.Fprintf(&b, "  %s:\n", r.repo)
	}
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("the apk case's configuration: %v", err)
	}
	// The catalogue is what is under test: each repo must still be the one
	// on the preset this suite was written for.
	for _, r := range apkLiveRepos {
		if repo := cfg.Repo(r.repo); repo == nil || repo.Format != config.FormatAPK || repo.Upstreams[0].Preset != r.preset {
			t.Fatalf("%s is not the built-in apk repo on %s: %+v", r.repo, r.preset, repo)
		}
	}
	return path, cfg
}

// snippetRE finds one snippet on a guide page (internal/guides/pages.tmpl):
// its identifier, then the next <pre>'s code, HTML-escaped.
func snippetRE(id string) *regexp.Regexp {
	return regexp.MustCompile(`(?s)<span class="id">` + regexp.QuoteMeta(id) + `</span>.*?<pre id="snippet-[0-9]+"><code>(.*?)</code></pre>`)
}

// servedSnippet is a snippet as the instance serves it on its guide page,
// asked for with the Host a container uses, so that the guide names the
// instance the way the container reaches it.
func (in *instance) servedSnippet(t *testing.T, repo, env, id string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+in.addr+"/_guides/"+repo+"/"+env, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = strings.TrimPrefix(in.host, "http://")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/_guides/%s/%s answered %d", repo, env, resp.StatusCode)
	}
	m := snippetRE(id).FindSubmatch(page)
	if m == nil {
		t.Fatalf("/_guides/%s/%s has no snippet %s", repo, env, id)
	}
	return html.UnescapeString(string(m[1]))
}

// apkRun runs one case's script in a fresh container of the image.
func (in *instance) apkRun(t *testing.T, ref, script string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", ref, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("%v:\n%s", err, tail(out.String(), 60))
	}
	for _, bad := range []string{"UNTRUSTED", "BAD signature", "ERROR:"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("apk said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertAPKRepo checks what the mirror holds for a repo after its case: an
// index at least, a package file at least, and for every package file it
// stored, the upstream's own answer to that file, asked with redirects not
// followed. A redirect must go to one of the preset's file_hosts (spec
// §5.1), which `kissmirror presets` prints for the egress firewall: a host
// that starts redirecting, or redirects somewhere new, fails here with its
// name, not in an egress refusal in production.
func (in *instance) assertAPKRepo(t *testing.T, repo *config.Repo) {
	t.Helper()
	if repo == nil {
		t.Fatal("no such repo in the configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := admin.New(in.admin).Objects(ctx, admin.ObjectsQuery{Repo: repo.Name, Walk: true})
	if err != nil {
		t.Fatalf("admin objects of %s: %v", repo.Name, err)
	}
	var indexes, packages, redirected int
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, o := range res.Objects {
		switch {
		case strings.HasSuffix(o.Key, "/APKINDEX.tar.gz"):
			indexes++
		case strings.HasSuffix(o.Key, ".apk"):
			packages++
			u := repo.Upstreams[0].URL + o.Key
			resp, err := noRedirect.Head(u)
			if err != nil {
				t.Errorf("HEAD %s: %v", u, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				loc, err := url.Parse(resp.Header.Get("Location"))
				if err != nil || !slices.Contains(repo.Upstreams[0].FileHosts, loc.Hostname()) {
					t.Errorf("%s redirects its package downloads (%d to %s), to a host not in the preset's file_hosts %v",
						u, resp.StatusCode, redactQuery(resp.Header.Get("Location")), repo.Upstreams[0].FileHosts)
				} else {
					redirected++
				}
			} else if len(repo.Upstreams[0].FileHosts) > 0 {
				t.Errorf("%s answered %d, not the redirect to %v its preset lists", u, resp.StatusCode, repo.Upstreams[0].FileHosts)
			}
		}
	}
	if indexes == 0 {
		t.Errorf("%s holds no APKINDEX.tar.gz: apk update did not go through it (%d objects)", repo.Name, len(res.Objects))
	}
	if packages == 0 {
		t.Errorf("%s holds no package file: the case installed nothing through it", repo.Name)
	}
	t.Logf("%s: %d objects, %d indexes, %d package files, %d redirected to its file_hosts", repo.Name, len(res.Objects), indexes, packages, redirected)
}

// redactQuery drops the query of a URL, a pre-signed one's signature among
// it, from what the test prints.
func redactQuery(u string) string {
	base, _, _ := strings.Cut(u, "?")
	return base
}

// requireAPKHosts skips the case when the repositories cannot be reached.
func requireAPKHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{
		"https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/APKINDEX.tar.gz",
		"https://packages.wolfi.dev/os/x86_64/APKINDEX.tar.gz",
		"https://apk.cgr.dev/chainguard/x86_64/APKINDEX.tar.gz",
	} {
		req, err := http.NewRequest(http.MethodHead, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not reachable: %v", u, err))
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			skipOrFail(t, fmt.Sprintf("%s answered %d", u, resp.StatusCode))
			return
		}
	}
}
