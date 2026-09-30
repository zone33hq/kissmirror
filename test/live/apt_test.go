//go:build live

package live

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format/apt"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// The apt case of the live suite (apt spec §10, acceptance criterion 3): a
// real apt-get update, and a real package fetched, through each of the ten
// apt repos and the three of the AI spec §4, with the real keys, and no package download redirected to
// another host (§5.1: the presets have no file_hosts, and this is where a
// host that starts redirecting shows).
//
// The apt repos are catalogue entries that exist only when a configuration
// lists them, so this case runs the binary with a configuration of its own,
// the repos listed with their presets, on ports of its own. The
// clients run the guides' own snippets (internal/format/apt/guides),
// rendered for this instance as a user reads them.
//
// What the security archives serve changes with every advisory, so their
// repos are asserted through apt-get update (InRelease and the indexes, by
// hash) rather than through a package; every other repo gives a package.
// The Ubuntu case adds the architecture the host is not, so that one
// container reaches the archive (amd64) and the ports archive (arm64)
// whatever the host is: `apt-get download` of a foreign package needs no
// emulation.

// aptRepoNames are the ten repos of apt spec §5.1 and the three of the AI
// spec §4, each with its preset.
var aptRepoNames = []struct{ repo, preset string }{
	{"debian", "deb.debian.org"},
	{"debian-security", "deb.debian.org-security"},
	{"ubuntu", "archive.ubuntu.com"},
	{"ubuntu-security", "security.ubuntu.com"},
	{"ubuntu-ports", "ports.ubuntu.com"},
	{"docker-ce", "download.docker.com"},
	{"microsoft", "packages.microsoft.com"},
	{"postgresql", "apt.postgresql.org"},
	{"nodesource", "deb.nodesource.com"},
	{"ppa", "ppa.launchpadcontent.net"},
	// The GPU software stacks (AI spec §4): NVIDIA's CUDA and container
	// toolkit repositories are flat (AI spec §4.1).
	{"cuda", "developer.download.nvidia.com"},
	{"nvidia-container-toolkit", "nvidia.github.io"},
	{"rocm", "repo.radeon.com"},
}

// aptPPA is the Launchpad PPA of the ppa repo's case: long-lived, busy, and
// built for amd64 and arm64.
const aptPPA = "deadsnakes/ppa"

// aptCase is one container: the guide snippet it runs, rendered for its
// repo, and the script around it.
type aptCase struct {
	name    string
	row     string // the matrix row whose image the case runs
	repo    string // the repo whose guide it runs
	env     string
	snippet string
	extra   []string // docker run -e, besides DEBIAN_FRONTEND
	before  string   // what runs before the snippet
	after   string   // what runs after it
	// repos are the repos the case reaches: each must hold what it fetched.
	repos []string
}

// fetchSmallest is the end of a third-party case: every architecture the
// repo's lists name, the smallest package of them downloaded, verified by
// apt against the index it came from.
const fetchSmallest = `apt-get update
mkdir -p /tmp/dl && chmod 777 /tmp/dl && cd /tmp/dl
# The lists may be kept compressed (the images' docker-gzip-indexes):
# apt-helper reads them either way.
pkg=$(/usr/lib/apt/apt-helper cat-file /var/lib/apt/lists/*_{{REPO}}_*_Packages* | awk '
  /^Package:/ {p=$2} /^Architecture:/ {a=$2}
  /^Size:/ {if (min == "" || $2+0 < min) {min=$2+0; best=(a == "all" ? p : p ":" a)}}
  END {print best}')
echo "KM-PACKAGE=$pkg"
apt-get download "$pkg"
ls ./*.deb
`

func aptCases() []aptCase {
	other := "amd64"
	if runtime.GOARCH == "amd64" {
		other = "arm64"
	}
	third := func(name, env, extraSetup string, extra ...string) aptCase {
		return aptCase{
			name: name, row: "apt-microsoft", repo: name, env: env, snippet: env + ".sources", extra: extra,
			before: "rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*\ndpkg --add-architecture " + other + "\n" + extraSetup,
			after:  strings.ReplaceAll(fetchSmallest, "{{REPO}}", name),
			repos:  []string{name},
		}
	}
	// gpu is a third party's case in a row's own image, named for it.
	gpu := func(repo, row, name string) aptCase {
		c := third(repo, repo, "")
		c.name, c.row = name, row
		return c
	}
	return []aptCase{
		{
			name: "debian", row: "apt-debian13", repo: "debian", env: "debian", snippet: "debian.sources",
			after: "apt-get install -y --no-install-recommends hello\nhello\n",
			repos: []string{"debian", "debian-security"},
		},
		{
			// The image's own sources name the archive of its architecture
			// only; this file names both, each for its own.
			name: "ubuntu", row: "apt-ubuntu2404", repo: "ubuntu", env: "ubuntu", snippet: "ubuntu.sources",
			before: `dpkg --add-architecture ` + other + `
cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_EOF'
Types: deb
URIs: http://archive.ubuntu.com/ubuntu/
Suites: noble noble-updates
Components: main
Architectures: amd64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://security.ubuntu.com/ubuntu/
Suites: noble-security
Components: main
Architectures: amd64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://ports.ubuntu.com/ubuntu-ports/
Suites: noble noble-updates noble-security
Components: main
Architectures: arm64
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
KM_EOF
`,
			after: "apt-get install -y --no-install-recommends hello\nhello\n" +
				"mkdir -p /tmp/dl && chmod 777 /tmp/dl && cd /tmp/dl\napt-get download hello:" + other + "\nls ./*.deb\n",
			repos: []string{"ubuntu", "ubuntu-security", "ubuntu-ports"},
		},
		third("docker-ce", "docker-ce", ""),
		third("microsoft", "microsoft", ""),
		third("postgresql", "postgresql", ""),
		third("nodesource", "nodesource", ""),
		third("ppa", "ppa", "", "PPA="+aptPPA),
		// CUDA once per distribution the guide names, each in the matrix
		// row's image: the flat directory is the guide's, from
		// /etc/os-release and the machine's architecture.
		cudaPinned(gpu("cuda", "apt-cuda-ubuntu2404", "cuda-ubuntu2404")),
		cudaPinned(gpu("cuda", "apt-cuda-ubuntu2204", "cuda-ubuntu2204")),
		gpu("cuda", "apt-cuda-debian12", "cuda-debian12"),
		gpu("cuda", "apt-cuda-debian13", "cuda-debian13"),
		gpu("nvidia-container-toolkit", "apt-nvidia-container-toolkit", "nvidia-container-toolkit"),
		gpu("rocm", "apt-rocm", "rocm"),
	}
}

// cudaPinned is an Ubuntu CUDA case that also checks the guide's pin: apt
// gives NVIDIA's own cuda-keyring priority 600, since the label of NVIDIA's
// Release, which the pin matches, comes through the mirror.
func cudaPinned(c aptCase) aptCase {
	c.after = "apt-get update\napt-cache policy cuda-keyring\napt-cache policy cuda-keyring | grep '^ *600 .*/cuda/ubuntu'\n" + c.after
	return c
}

// cudaAPTDirs are the directories of NVIDIA's CUDA repository the cuda guide
// and its note name (AI spec §4).
var cudaAPTDirs = []string{"ubuntu2204", "ubuntu2404", "debian12", "debian13"}

// checkCUDAKeyrings fetches, through the mirror, the InRelease and the
// cuda-keyring the guide pins (1.1-1) of every directory it names, on both
// architectures: a directory NVIDIA drops, or a keyring it renames, fails
// here for every pair, not only the machine's.
func (in *instance) checkCUDAKeyrings(t *testing.T) {
	for _, d := range cudaAPTDirs {
		for _, a := range []string{"x86_64", "sbsa"} {
			dir := "http://" + in.addr + "/cuda/" + d + "/" + a + "/"
			if b := mirrorGet(t, dir+"InRelease"); b != nil && !bytes.Contains(b, []byte("\nLabel: NVIDIA CUDA\n")) {
				t.Errorf("%sInRelease is not labelled NVIDIA CUDA, which the guide's pin matches", dir)
			}
			if b := mirrorGet(t, dir+"cuda-keyring_1.1-1_all.deb"); b != nil && !bytes.HasPrefix(b, []byte("!<arch>\n")) {
				t.Errorf("%scuda-keyring_1.1-1_all.deb is not a .deb", dir)
			}
		}
	}
}

func TestLiveAPT(t *testing.T) {
	requireDocker(t)
	requireAPTHosts(t)
	cfgPath, cfg := aptConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}
	reg := guides.New()
	for _, tpl := range apt.Templates() {
		reg.Add(config.FormatAPT, tpl)
	}
	fingerprint := ppaFingerprint(t, aptPPA)

	for _, c := range aptCases() {
		t.Run(c.name, func(t *testing.T) {
			snip, err := reg.Snippet(c.env, c.snippet, guides.DataForConfig(in.host, cfg.Repo(c.repo), cfg))
			if err != nil {
				t.Fatal(err)
			}
			extra := c.extra
			if c.name == "ppa" {
				extra = append(extra, "FINGERPRINT="+fingerprint)
			}
			ref := matrixImage(t, c.row)
			pull(t, c.name, ref)
			script := "set -e\n" + c.before +
				"cat > /tmp/km-snippet <<'KM_SNIPPET'\n" + snip.Body + "\nKM_SNIPPET\n" +
				"sh -e /tmp/km-snippet\n" + c.after + "echo KM-OK\n"
			out := in.aptRun(t, ref, script, extra)
			t.Logf("%s", tail(out, 15))
			for _, repo := range c.repos {
				in.assertAPTRepo(t, cfg.Repo(repo))
			}
		})
	}
	t.Run("cuda-keyrings", func(t *testing.T) { in.checkCUDAKeyrings(t) })
}

// aptConfig writes the configuration of the apt case: the built-in
// repos listed by their bare names, which is how a user turns them on
// (defaults first-run spec §2.1), so that the catalogue's definitions are
// what the live suite runs against (apt spec §10), and nothing else.
func aptConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range aptRepoNames {
		fmt.Fprintf(&b, "  %s:\n", r.repo)
	}
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("the apt case's configuration: %v", err)
	}
	// The catalogue is what is under test: each repo must still be the one
	// on the preset this suite was written for.
	for _, r := range aptRepoNames {
		if repo := cfg.Repo(r.repo); repo == nil || repo.Upstreams[0].Preset != r.preset {
			t.Fatalf("%s is not the built-in repo on %s: %+v", r.repo, r.preset, repo)
		}
	}
	return path, cfg
}

// aptRun runs one case's script in a fresh container of the image.
func (in *instance) aptRun(t *testing.T, ref, script string, env []string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	for _, e := range append([]string{"DEBIAN_FRONTEND=noninteractive"}, env...) {
		args = append(args, "-e", e)
	}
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
	for _, bad := range []string{"Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("apt said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertAPTRepo checks what the mirror holds for a repo after its case: an
// InRelease at least, and for every package file it stored, the upstream's
// own answer to that file, asked with redirects not followed. A redirect
// is what the presets were chosen without file_hosts for (§5.1): the mirror
// would refuse the other host, so a host that starts redirecting fails
// here with its name, not in production.
func (in *instance) assertAPTRepo(t *testing.T, repo *config.Repo) {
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
	var releases, packages int
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	for _, o := range res.Objects {
		switch {
		case strings.HasSuffix(o.Key, "/InRelease"):
			releases++
		case strings.HasSuffix(o.Key, ".deb"):
			packages++
			u := repo.Upstreams[0].URL + o.Key
			resp, err := noRedirect.Head(u)
			if err != nil {
				t.Errorf("HEAD %s: %v", u, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				t.Errorf("%s redirects its package downloads (%d to %s): the preset needs file_hosts",
					u, resp.StatusCode, resp.Header.Get("Location"))
			}
		}
	}
	if releases == 0 {
		t.Errorf("%s holds no InRelease: apt-get update did not go through it (%d objects)", repo.Name, len(res.Objects))
	}
	if !strings.HasSuffix(repo.Name, "-security") && packages == 0 {
		t.Errorf("%s holds no package file: the case fetched nothing through it", repo.Name)
	}
	t.Logf("%s: %d objects, %d InRelease, %d package files, none redirected", repo.Name, len(res.Objects), releases, packages)
}

// ppaFingerprint asks Launchpad for a PPA's signing key fingerprint, which
// the ppa guide takes as FINGERPRINT.
func ppaFingerprint(t *testing.T, ppa string) string {
	t.Helper()
	owner, name, _ := strings.Cut(ppa, "/")
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get("https://api.launchpad.net/devel/~" + owner + "/+archive/ubuntu/" + name)
	if err != nil {
		t.Fatalf("Launchpad: %v", err)
	}
	defer resp.Body.Close()
	var archive struct {
		Fingerprint string `json:"signing_key_fingerprint"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&archive); err != nil || archive.Fingerprint == "" {
		t.Fatalf("Launchpad gave no fingerprint for %s (%d): %v", ppa, resp.StatusCode, err)
	}
	return archive.Fingerprint
}

// requireAPTHosts skips the case when the archives cannot be reached.
func requireAPTHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{"https://deb.debian.org/debian/dists/stable/InRelease", "http://archive.ubuntu.com/ubuntu/dists/noble/InRelease"} {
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
