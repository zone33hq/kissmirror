//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/config"
)

// The rpm case of the live suite (rpm spec §9): a real dnf install of a
// small package through each of the rpm catalogue entries (rpm spec §5.1,
// AI spec §4), with the
// real keys, and no package download redirected to a host outside the
// preset's file_hosts (§5.1: no preset has any, and this is where a host
// that starts redirecting shows).
//
// The repos are catalogue entries that exist only when a configuration lists
// them, so this case runs the binary with a configuration of its own, the
// repos listed by their bare names, on ports of its own. The images are
// the matrix's rows, run as they are published: the guide's snippets, as the
// instance serves them at /_guides/<repo>/<env>, are what point dnf at the
// mirror, so an image whose repository files the guide does not rewrite
// fails here, with the repo holding nothing. A distribution case keeps the
// image's own sections and installs a package from its base repository; the
// EPEL case rewrites Rocky Linux's too, since epel-release comes from Rocky
// Linux's extras through the mirror, and an EPEL package may need one of the
// base repository's; a third-party case downloads the smallest
// package its repository lists, with dnf, through the mirror, and verifies
// it with the key the guide names.

// rpmLiveRepos are the repos of rpm spec §5.1, each with its preset.
var rpmLiveRepos = []struct{ repo, preset string }{
	{"rocky", "dl.rockylinux.org"},
	{"almalinux", "repo.almalinux.org"},
	{"centos-stream", "mirror.stream.centos.org"},
	{"fedora", "dl.fedoraproject.org"},
	{"epel", "dl.fedoraproject.org-epel"},
	{"oracle", "yum.oracle.com"},
	{"ubi", "cdn-ubi.redhat.com"},
	{"amazonlinux", "cdn.amazonlinux.com"},
	{"docker-ce-rpm", "download.docker.com-rpm"},
	{"microsoft-rpm", "packages.microsoft.com-rpm"},
	{"postgresql-rpm", "download.postgresql.org"},
	{"nodesource-rpm", "rpm.nodesource.com"},
	{"hashicorp", "rpm.releases.hashicorp.com"},
	// The GPU software stacks (AI spec §4).
	{"cuda-rpm", "developer.download.nvidia.com-rpm"},
	{"nvidia-container-toolkit-rpm", "nvidia.github.io-rpm"},
	{"rocm-rpm", "repo.radeon.com-rpm"},
}

// rpmCase is one container: the matrix row whose image it runs, the guide
// snippets it runs (each rendered for its own repo, as <repo>/<env>/<id>),
// what runs before and after them, and the repos it reaches, with whether
// each must hold a package file afterwards.
type rpmCase struct {
	name, row string
	snippets  []string
	before    string
	after     string
	repos     map[string]bool
}

// rpmInstall is the end of a distribution case: a small package from the
// base repository, installed and run.
func rpmInstall(pkg, run string) string {
	return "dnf -y install " + pkg + "\n" + run + "\n"
}

// rpmSmallest is the end of a third-party case: the smallest package the
// repository file the guide added lists, downloaded by dnf through the
// mirror (its dependencies from the image's own sections, which the case
// keeps) and verified by rpm against the keys the file names, fetched
// through the mirror as dnf fetched them. The package is one of the
// machine's architecture or noarch: Microsoft's repository lists every
// architecture in one. The case's image is dnf 4, whose
// repoquery knows %{size}; rpmBefore, run before the snippet, is how the
// file is told from the image's.
const (
	rpmBefore   = "ls /etc/yum.repos.d > /tmp/km-before\n"
	rpmSmallest = `new=$(ls /etc/yum.repos.d | grep -vxFf /tmp/km-before | head -1)
id=$(sed -n 's/^\[\(.*\)\]$/\1/p' "/etc/yum.repos.d/$new" | head -1)
echo "KM-REPO=$id"
dnf -y makecache
pkg=$(dnf -q repoquery --repo "$id" --arch "$(uname -m),noarch" --latest-limit 1 --qf '%{size} %{name}-%{version}-%{release}.%{arch}' | sort -n | head -1 | cut -d' ' -f2)
echo "KM-PACKAGE=$pkg"
mkdir -p /tmp/dl
dnf -y install --downloadonly --downloaddir /tmp/dl "$pkg"
for k in $(sed -n 's/^gpgkey *= *//p' "/etc/yum.repos.d/$new" | tr ',' ' '); do
  curl -fsS -o /tmp/km.key "$k" && rpm --import /tmp/km.key
done
rpm -K "/tmp/dl/$pkg.rpm"
`
	// rpmSmallestAlone is rpmSmallest for the GPU repositories (AI spec
	// §4), whose smallest packages are metapackages that pull gigabytes of
	// dependencies: the package alone is fetched through the mirror with
	// curl, at the location dnf gives it, and verified by rpm. KM_ARCH, set
	// by the case, is the architecture it is chosen from, whatever the
	// machine's: ROCm publishes x86_64 alone, and repoquery reads
	// metadata, which needs no emulation.
	rpmSmallestAlone = `new=$(ls /etc/yum.repos.d | grep -vxFf /tmp/km-before | head -1)
id=$(sed -n 's/^\[\(.*\)\]$/\1/p' "/etc/yum.repos.d/$new" | head -1)
echo "KM-REPO=$id"
dnf -y makecache
arch="${KM_ARCH:-$(uname -m)}"
loc=$(dnf -q repoquery --repo "$id" --forcearch "$arch" --arch "$arch,noarch" --latest-limit 1 --qf '%{size} %{name}' | sort -n | head -1 | cut -d' ' -f2)
url=$(dnf -q repoquery --repo "$id" --forcearch "$arch" --arch "$arch,noarch" --latest-limit 1 --location "$loc" | head -1)
echo "KM-PACKAGE=$url"
mkdir -p /tmp/dl
curl -fsS -o /tmp/dl/pkg.rpm "$url"
for k in $(sed -n 's/^gpgkey *= *//p' "/etc/yum.repos.d/$new" | tr ',' ' '); do
  curl -fsS -o /tmp/km.key "$k" && rpm --import /tmp/km.key
done
rpm -K /tmp/dl/pkg.rpm
`
)

func rpmCases() []rpmCase {
	distro := func(name, row, env, pkg, run string) rpmCase {
		return rpmCase{
			name: name, row: row, snippets: []string{name + "/" + env + "/repos." + env},
			after: rpmInstall(pkg, run), repos: map[string]bool{name: true},
		}
	}
	third := func(name string) rpmCase {
		return rpmCase{
			name: name, row: "rpm-hashicorp", snippets: []string{name + "/" + name + "/" + name + ".repo"},
			before: rpmBefore, after: rpmSmallest, repos: map[string]bool{name: true},
		}
	}
	gpu := func(name, arch string) rpmCase {
		c := third(name)
		c.after = rpmSmallestAlone
		if arch != "" {
			c.before += "KM_ARCH=" + arch + "\n"
		}
		return c
	}
	return []rpmCase{
		distro("rocky", "rpm-rocky9", "rocky", "tree", "tree --version"),
		distro("almalinux", "rpm-almalinux9", "almalinux", "tree", "tree --version"),
		distro("centos-stream", "rpm-centos-stream9", "centos-stream", "tree", "tree --version"),
		distro("fedora", "rpm-fedora44", "fedora", "tree", "tree --version"),
		distro("oracle", "rpm-oracle9", "oracle", "tree", "tree --version"),
		// UBI's repositories are a subset of RHEL's: jq is in them, tree
		// is not.
		distro("ubi", "rpm-ubi9", "ubi", "jq", "jq --version"),
		distro("amazonlinux", "rpm-amazonlinux2023", "amazonlinux", "tree", "tree --version"),
		{
			// htop is in EPEL 9, and needs nothing from Rocky Linux's
			// AppStream that its BaseOS lacks. epel-release is stored under
			// rocky: the guide installs it from Rocky Linux's extras.
			name: "epel", row: "rpm-epel",
			snippets: []string{"rocky/rocky/repos.rocky", "epel/epel/repos.epel"},
			after:    rpmInstall("htop", "htop --version"),
			repos:    map[string]bool{"epel": true, "rocky": true},
		},
		third("docker-ce-rpm"),
		third("microsoft-rpm"),
		third("postgresql-rpm"),
		third("nodesource-rpm"),
		third("hashicorp"),
		gpu("cuda-rpm", ""),
		{
			// rhel10 has a key of its own (CDF6BA43.pub), which the
			// guide reads from NVIDIA's cuda-rhel10.repo: this case
			// imports it and checks a package with it.
			name: "cuda-rpm-rhel10", row: "rpm-cuda-rhel10",
			snippets: []string{"cuda-rpm/cuda-rpm/cuda-rpm.repo"},
			before:   rpmBefore, after: rpmSmallestAlone, repos: map[string]bool{"cuda-rpm": true},
		},
		gpu("nvidia-container-toolkit-rpm", ""),
		gpu("rocm-rpm", "x86_64"),
	}
}

func TestLiveRPM(t *testing.T) {
	requireDocker(t)
	requireRPMHosts(t)
	cfgPath, cfg := rpmConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}
	for _, c := range rpmCases() {
		t.Run(c.name, func(t *testing.T) {
			var script strings.Builder
			script.WriteString("set -e\n" + c.before)
			for i, s := range c.snippets {
				parts := strings.SplitN(s, "/", 3)
				body := in.servedSnippet(t, parts[0], parts[1], parts[2])
				fmt.Fprintf(&script, "cat > /tmp/km-snippet-%d <<'KM_SNIPPET'\n%s\nKM_SNIPPET\nsh -e /tmp/km-snippet-%d\n", i, body, i)
			}
			script.WriteString(c.after + "echo KM-OK\n")
			ref := matrixImage(t, c.row)
			pull(t, c.name, ref)
			out := in.rpmRun(t, ref, script.String())
			t.Logf("%s", tail(out, 15))
			for repo, needPackage := range c.repos {
				in.assertRPMRepo(t, cfg.Repo(repo), needPackage)
			}
		})
	}
	t.Run("cuda-rpm-keys", func(t *testing.T) { in.checkCUDAKeys(t) })
}

// mirrorGet is the body of a GET through the mirror, or nil after an error
// when it does not answer 200.
func mirrorGet(t *testing.T, u string) []byte {
	t.Helper()
	c := &http.Client{Timeout: 60 * time.Second}
	resp, err := c.Get(u)
	if err != nil {
		t.Errorf("GET %s: %v", u, err)
		return nil
	}
	defer resp.Body.Close()
	var b bytes.Buffer
	if _, err := b.ReadFrom(resp.Body); err != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("GET %s: %d %v", u, resp.StatusCode, err)
		return nil
	}
	return b.Bytes()
}

// cudaRPMDirs are the directories of NVIDIA's CUDA repository the cuda-rpm
// guide and its note name (AI spec §4).
var cudaRPMDirs = []string{"rhel8", "rhel9", "rhel10", "amzn2023"}

// checkCUDAKeys fetches, through the mirror, NVIDIA's cuda-<distro>.repo of
// every directory the guide names, on both architectures, and the key it
// names, as the guide's snippet does: a directory whose file names no key,
// or a key that is not there, fails here before it fails a dnf install.
func (in *instance) checkCUDAKeys(t *testing.T) {
	get := func(u string) []byte { return mirrorGet(t, u) }
	for _, d := range cudaRPMDirs {
		for _, a := range []string{"x86_64", "sbsa"} {
			dir := "http://" + in.addr + "/cuda-rpm/" + d + "/" + a + "/"
			var key string
			for _, l := range strings.Split(string(get(dir+"cuda-"+d+".repo")), "\n") {
				if v, ok := strings.CutPrefix(strings.TrimSpace(l), "gpgkey="); ok {
					key = v[strings.LastIndexByte(v, '/')+1:]
					break
				}
			}
			if key == "" {
				t.Errorf("%scuda-%s.repo names no key", dir, d)
				continue
			}
			if b := get(dir + key); b != nil && !bytes.Contains(b, []byte("BEGIN PGP PUBLIC KEY BLOCK")) {
				t.Errorf("%s%s is not an armored key", dir, key)
			}
			t.Logf("%s/%s: %s", d, a, key)
		}
	}
}

// rpmConfig writes the configuration of the rpm case: the built-in
// repos listed by their bare names, which is how a user turns them on
// (defaults first-run spec §2.1), so that the catalogue's definitions are
// what the live suite runs against, and nothing else.
func rpmConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range rpmLiveRepos {
		fmt.Fprintf(&b, "  %s:\n", r.repo)
	}
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("the rpm case's configuration: %v", err)
	}
	// The catalogue is what is under test: each repo must still be the one
	// on the preset this suite was written for.
	for _, r := range rpmLiveRepos {
		if repo := cfg.Repo(r.repo); repo == nil || repo.Format != config.FormatRPM || repo.Upstreams[0].Preset != r.preset {
			t.Fatalf("%s is not the built-in rpm repo on %s: %+v", r.repo, r.preset, repo)
		}
	}
	return path, cfg
}

// rpmRun runs one case's script in a fresh container of the image.
func (in *instance) rpmRun(t *testing.T, ref, script string) string {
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
	for _, bad := range []string{"GPG check FAILED", "NOT OK", "Curl error", "does not match"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("dnf said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertRPMRepo checks what the mirror holds for a repo after its case: a
// repomd.xml at least, a package file at least where the case installed from
// the repo, and for every package file it stored, the upstream's own answer
// to that file, asked with redirects not followed. A redirect must go to
// one of the preset's file_hosts (spec §5.1: none), which `kissmirror
// presets` prints for the egress firewall: a host that starts redirecting
// fails here with its name, not in an egress refusal in production.
func (in *instance) assertRPMRepo(t *testing.T, repo *config.Repo, needPackage bool) {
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
	var anchors, packages, redirected int
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	fileHosts := repo.Upstreams[0].FileHosts
	for _, o := range res.Objects {
		switch {
		case strings.HasSuffix(o.Key, "/repodata/repomd.xml"):
			anchors++
		case strings.HasSuffix(o.Key, ".rpm"):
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
				if err != nil || !slices.Contains(fileHosts, loc.Hostname()) {
					t.Errorf("%s redirects its package downloads (%d to %s), to a host not in the preset's file_hosts %v",
						u, resp.StatusCode, redactQuery(resp.Header.Get("Location")), fileHosts)
				} else {
					redirected++
				}
			}
		}
	}
	if anchors == 0 {
		t.Errorf("%s holds no repomd.xml: dnf did not go through it (%d objects)", repo.Name, len(res.Objects))
	}
	if needPackage && packages == 0 {
		t.Errorf("%s holds no package file: the case installed nothing through it", repo.Name)
	}
	t.Logf("%s: %d objects, %d repomd.xml, %d package files, %d redirected to its file_hosts",
		repo.Name, len(res.Objects), anchors, packages, redirected)
}

// requireRPMHosts skips the case when the repositories cannot be reached.
func requireRPMHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{
		"https://dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os/repodata/repomd.xml",
		"https://dl.fedoraproject.org/pub/fedora/linux/releases/44/Everything/x86_64/os/repodata/repomd.xml",
		"https://cdn.amazonlinux.com/al2023/core/mirrors/latest/x86_64/mirror.list",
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
