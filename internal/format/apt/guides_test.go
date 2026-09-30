package apt

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of apt spec §9.1: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"debian":     {"debian.sources", "sources.list.debian", "apt.check", "apt.auth"},
	"ubuntu":     {"ubuntu.sources", "sources.list.ubuntu", "apt.check", "apt.auth"},
	"dockerfile": {"dockerfile.debian", "dockerfile.ubuntu", "dockerfile.debian.token", "dockerfile.ubuntu.token"},
	"docker-ce":  {"docker-ce.sources", "docker-ce.sources.token"},
	"microsoft":  {"microsoft.sources", "microsoft.sources.token"},
	"postgresql": {"postgresql.sources", "postgresql.sources.token"},
	"nodesource": {"nodesource.sources", "nodesource.sources.token"},
	"ppa":        {"ppa.sources", "ppa.sources.token"},
	// AI spec §4, §9.1.
	"cuda":                     {"cuda.sources", "cuda.sources.token"},
	"nvidia-container-toolkit": {"nvidia-container-toolkit.sources", "nvidia-container-toolkit.sources.token"},
	"rocm":                     {"rocm.sources", "rocm.sources.token"},
}

// tokenSecrets is how many times each "with a token" snippet holds the
// secret (auth spec §11): once in a command root runs, which writes it to
// apt's auth.conf.d, never in a Dockerfile, which takes it as a BuildKit
// secret. A snippet not named here holds it nowhere.
var tokenSecrets = map[string]int{
	"apt.auth": 1, "docker-ce.sources.token": 1, "microsoft.sources.token": 1, "postgresql.sources.token": 1,
	"nodesource.sources.token": 1, "ppa.sources.token": 1,
	"cuda.sources.token": 1, "nvidia-container-toolkit.sources.token": 1, "rocm.sources.token": 1,
}

func aptRepo(name, preset, url string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatAPT, Upstreams: []*config.Upstream{
		{Preset: preset, Name: preset, URL: url},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: a
// distribution's, its security and ports companions, and a third party's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/"),
		aptRepo("ubuntu-ports", "ports.ubuntu.com", "http://ports.ubuntu.com/ubuntu-ports/"),
		aptRepo("docker-ce", "download.docker.com", "https://download.docker.com/linux/"),
	}
}

// renderAll renders every guide into env -> snippet id -> body.
func renderAll(t *testing.T, d guides.Data) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tpl := range Templates() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = map[string]string{}
		for _, s := range g.Snippets {
			out[tpl.Env()][s.ID] = s.Body
		}
	}
	return out
}

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatAPT, tpl)
	}
	envs := reg.Envs(config.FormatAPT)
	if strings.Join(envs, ",") != "debian,ubuntu,dockerfile,docker-ce,microsoft,postgresql,nodesource,ppa,cuda,nvidia-container-toolkit,rocm" {
		t.Fatalf("environments: %v", envs)
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	for _, repo := range guideRepos() {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			for _, tpl := range Templates() {
				g, err := tpl.Render(guides.DataForHost(host, repo, ""))
				if err != nil {
					t.Fatalf("%s/%s: %v", repo.Name, tpl.Env(), err)
				}
				if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || (s.Lang != "bash" && s.Lang != "dockerfile") {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					for _, bad := range []string{"&amp;", "&#", "&lt;", "<no value>"} {
						if strings.Contains(s.Body+g.Check+g.Purpose, bad) {
							t.Errorf("%s/%s/%s: the text is escaped or incomplete (%q)", repo.Name, tpl.Env(), s.ID, bad)
						}
					}
					ids = append(ids, s.ID)
				}
				if want := wantGuideSnippets[tpl.Env()]; strings.Join(ids, ",") != strings.Join(want, ",") {
					t.Errorf("%s/%s: snippets %v, want %v", repo.Name, tpl.Env(), ids, want)
				}
			}
		}
	}
}

// sedExprRE finds the expressions of a rendered sed command: -e 's#…#…#' in
// a command, -e "s#…#…#" in a Dockerfile.
var sedExprRE = regexp.MustCompile(`-e (?:'s#([^#]*)#([^#]*)#'|"s#([^#]*)#([^#]*)#")`)

// applySed applies the sed -E expressions of a snippet to a file, line by
// line and first match per line, as sed does. The expressions use nothing
// that POSIX extended expressions and Go's syntax spell differently but
// the back-references, and, in a Dockerfile, the shell's quoting.
func applySed(t *testing.T, snippet, file string) string {
	t.Helper()
	type expr struct {
		re   *regexp.Regexp
		repl string
	}
	var exprs []expr
	for _, m := range sedExprRE.FindAllStringSubmatch(snippet, -1) {
		from, to := m[1], m[2]
		if m[3] != "" {
			from = strings.ReplaceAll(m[3], `\$`, "$")
			to = strings.ReplaceAll(m[4], "${APT_MIRROR}", "http://mirror.example:8080")
		}
		to = regexp.MustCompile(`\\([0-9])`).ReplaceAllString(to, "$${$1}")
		exprs = append(exprs, expr{regexp.MustCompile(from), to})
	}
	if len(exprs) == 0 {
		t.Fatalf("no sed expression in:\n%s", snippet)
	}
	lines := strings.Split(file, "\n")
	for i, l := range lines {
		for _, e := range exprs {
			if loc := e.re.FindStringSubmatchIndex(l); loc != nil {
				var dst []byte
				dst = e.re.ExpandString(dst, e.repl, l, loc)
				l = l[:loc[0]] + string(dst) + l[loc[1]:]
			}
		}
		lines[i] = l
	}
	return strings.Join(lines, "\n")
}

// The sed of the Debian and Ubuntu guides, run over the files the images
// and the installers write, rewrites the host and the path and nothing
// else: the security archive is not taken for the main one, whose URL is a
// prefix of it, and a trailing slash does not matter (§5.1).
func TestSedRewritesTheDistributionFiles(t *testing.T) {
	const m = "http://mirror.example:8080"
	for _, c := range []struct {
		env, id, in, want string
	}{
		{"debian", "debian.sources",
			"Types: deb\nURIs: http://deb.debian.org/debian\nSuites: bookworm bookworm-updates\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n\n" +
				"Types: deb\nURIs: http://deb.debian.org/debian-security\nSuites: bookworm-security\n",
			"Types: deb\nURIs: " + m + "/debian\nSuites: bookworm bookworm-updates\nComponents: main\nSigned-By: /usr/share/keyrings/debian-archive-keyring.gpg\n\n" +
				"Types: deb\nURIs: " + m + "/debian-security\nSuites: bookworm-security\n"},
		{"debian", "sources.list.debian",
			"deb http://deb.debian.org/debian bullseye main\ndeb https://security.debian.org/debian-security/ bullseye-security main\ndeb-src http://deb.debian.org/debian/ bullseye main\n# deb http://deb.debian.org/debian-debug bullseye main\n",
			"deb " + m + "/debian bullseye main\ndeb " + m + "/debian-security bullseye-security main\ndeb-src " + m + "/debian bullseye main\n# deb http://deb.debian.org/debian-debug bullseye main\n"},
		{"ubuntu", "ubuntu.sources",
			"Types: deb\nURIs: http://archive.ubuntu.com/ubuntu/\nSuites: noble noble-updates\n\nTypes: deb\nURIs: http://security.ubuntu.com/ubuntu/\nSuites: noble-security\n\nTypes: deb\nURIs: http://ports.ubuntu.com/ubuntu-ports/\nSuites: noble noble-security\n",
			"Types: deb\nURIs: " + m + "/ubuntu\nSuites: noble noble-updates\n\nTypes: deb\nURIs: " + m + "/ubuntu-security\nSuites: noble-security\n\nTypes: deb\nURIs: " + m + "/ubuntu-ports\nSuites: noble noble-security\n"},
		{"ubuntu", "sources.list.ubuntu",
			"deb http://fr.archive.ubuntu.com/ubuntu/ jammy main restricted\ndeb http://security.ubuntu.com/ubuntu/ jammy-security main\ndeb http://ports.ubuntu.com/ubuntu-ports/ jammy main\n",
			"deb " + m + "/ubuntu jammy main restricted\ndeb " + m + "/ubuntu-security jammy-security main\ndeb " + m + "/ubuntu-ports jammy main\n"},
	} {
		// The guide of any repo of the family names the same three.
		for _, name := range []string{c.env, c.env + "-security", c.env + "-ports"} {
			snips := renderAll(t, guides.DataForHost(m, aptRepo(name, "", "http://x/"), ""))
			if got := applySed(t, snips[c.env][c.id], c.in); got != c.want {
				t.Errorf("%s/%s for %s:\n%s\nwant\n%s", c.env, c.id, name, got, c.want)
			}
			// The Dockerfile's sed is the same, with the mirror a variable.
			build := snips["dockerfile"]["dockerfile."+c.env]
			if got := applySed(t, build, c.in); got != c.want {
				t.Errorf("dockerfile.%s for %s:\n%s\nwant\n%s", c.env, name, got, c.want)
			}
		}
	}
}

// The Dockerfile snippets (§9.1): the mirror is a build argument whose
// default is this instance, one sed covers both file forms, and the restore
// line is the last of the one RUN, after the lists are removed.
func TestDockerfileSnippets(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://mirror.example:8080", aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/"), ""))
	for id, c := range map[string]struct{ from, file string }{
		"dockerfile.debian": {"FROM debian:13", "/etc/apt/sources.list.d/debian.sources /etc/apt/sources.list"},
		"dockerfile.ubuntu": {"FROM ubuntu:24.04", "/etc/apt/sources.list.d/ubuntu.sources /etc/apt/sources.list"},
	} {
		body := snips["dockerfile"][id]
		for _, want := range []string{c.from, "ARG APT_MIRROR=http://mirror.example:8080\n", "--build-arg APT_MIRROR= .", c.file,
			"sed -i.kissmirror.bak -E", `"s#`, "${APT_MIRROR}/", "apt-get update", "apt-get install -y --no-install-recommends $PACKAGES",
			"rm -rf /var/lib/apt/lists/*"} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", id, want, body)
			}
		}
		lines := strings.Split(body, "\n")
		if last := lines[len(lines)-1]; !strings.Contains(last, `mv "$f.kissmirror.bak" "$f"`) || strings.HasSuffix(last, `\`) {
			t.Errorf("%s: the restore is not the last line: %q", id, last)
		}
		if n := strings.Count(body, "\nRUN "); n != 1 {
			t.Errorf("%s: %d RUN instructions, want the one", id, n)
		}
		if strings.Contains(body, "'s#") {
			t.Errorf("%s: a single-quoted expression cannot read $APT_MIRROR:\n%s", id, body)
		}
	}
}

// The third-party guides fetch the key through the mirror, write a deb822
// file naming the mirror with Signed-By, and take the suite from
// /etc/os-release (§9.1).
func TestThirdPartyGuides(t *testing.T) {
	const m = "http://mirror.example:8080"
	for _, c := range []struct {
		repo, env, id string
		want          []string
	}{
		{"docker-ce", "docker-ce", "docker-ce.sources", []string{
			`curl -fsSL "` + m + `/docker-ce/$(. /etc/os-release; echo "$ID")/gpg" -o /etc/apt/keyrings/docker.asc`,
			`URIs: ` + m + `/docker-ce/$(. /etc/os-release; echo "$ID")`, "Components: stable", "Signed-By: /etc/apt/keyrings/docker.asc",
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)\n"}},
		{"microsoft", "microsoft", "microsoft.sources", []string{
			`curl -fsSL "` + m + `/microsoft/keys/microsoft.asc"`,
			`URIs: ` + m + `/microsoft/$(. /etc/os-release; echo "$ID/$VERSION_ID")/prod`, "Components: main",
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)\n"}},
		{"postgresql", "postgresql", "postgresql.sources", []string{
			`curl -fsSL "` + m + `/postgresql/ACCC4CF8.asc"`, "URIs: " + m + "/postgresql\n",
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)-pgdg\n"}},
		{"nodesource", "nodesource", "nodesource.sources", []string{
			`curl -fsSL "` + m + `/nodesource/gpgkey/nodesource-repo.gpg.key"`, "URIs: " + m + "/nodesource/node_$NODE_MAJOR.x\n",
			"Suites: nodistro\n", `NODE_MAJOR="${NODE_MAJOR:-22}"`}},
		{"ppa", "ppa", "ppa.sources", []string{
			"URIs: " + m + "/ppa/$PPA/ubuntu\n", "https://keyserver.ubuntu.com/pks/lookup", `[ -s "$KEY" ] ||`,
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)\n"}},
		// The flat repositories (AI spec §4.1): suite "/", no component.
		{"cuda", "cuda", "cuda.sources", []string{
			"# ubuntu2204, ubuntu2404, debian12 or debian13,",
			`DISTRO="${DISTRO:-$(. /etc/os-release; echo "$ID$VERSION_ID" | tr -d .)}"`,
			`ARCH="${ARCH:-$(uname -m | sed 's/^aarch64$/sbsa/')}"`,
			`DEB="$(mktemp)"`,
			`curl -fsSL "` + m + `/cuda/$DISTRO/$ARCH/cuda-keyring_1.1-1_all.deb" -o "$DEB"`,
			`dpkg-deb --fsys-tarfile "$DEB" | tar -xO ./usr/share/keyrings/cuda-archive-keyring.gpg > /etc/apt/keyrings/cuda-archive-keyring.gpg` + "\nrm -f \"$DEB\"\n" +
				`[ -s /etc/apt/keyrings/cuda-archive-keyring.gpg ] ||`,
			"URIs: " + m + "/cuda/$DISTRO/$ARCH/\nSuites: /\nSigned-By: /etc/apt/keyrings/cuda-archive-keyring.gpg\nEOF",
			// NVIDIA's pin, as cuda-keyring installs it on Ubuntu: by the
			// Release label, which comes through the mirror unchanged, and
			// Ubuntu's nsight packages by origin, not by host.
			"case \"$DISTRO\" in\nubuntu*)\n  cat > /etc/apt/preferences.d/cuda-repository-pin-600 <<EOF\n" +
				"Package: nsight-compute\nPin: release o=Ubuntu\nPin-Priority: -1\n\n" +
				"Package: nsight-systems\nPin: release o=Ubuntu\nPin-Priority: -1\n\n" +
				"Package: *\nPin: release l=NVIDIA CUDA\nPin-Priority: 600\nEOF\n  ;;\nesac\n"}},
		{"nvidia-container-toolkit", "nvidia-container-toolkit", "nvidia-container-toolkit.sources", []string{
			`curl -fsSL "` + m + `/nvidia-container-toolkit/gpgkey" -o /etc/apt/keyrings/nvidia-container-toolkit.asc`,
			"URIs: " + m + "/nvidia-container-toolkit/stable/deb/$(dpkg --print-architecture)/\nSuites: /\nSigned-By:"}},
		{"rocm", "rocm", "rocm.sources", []string{
			`ROCM_VERSION="${ROCM_VERSION:-latest}"`,
			`curl -fsSL "` + m + `/rocm/rocm/rocm.gpg.key" -o /etc/apt/keyrings/rocm.asc`,
			"URIs: " + m + "/rocm/rocm/apt/$ROCM_VERSION\n", "Components: main\nArchitectures: amd64\n",
			"Suites: $(. /etc/os-release; echo $VERSION_CODENAME)\n"}},
	} {
		body := renderAll(t, guides.DataForHost(m, aptRepo(c.repo, "", "http://x/"), ""))[c.env][c.id]
		for _, want := range c.want {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q:\n%s", c.id, want, body)
			}
		}
		// The here-document is unquoted, so that the shell fills the suite in
		// when the file is written, not apt when it reads it. The snippet
		// ends there: apt-get update and the install are the user's own.
		if !strings.Contains(body, "<<EOF\nTypes: deb\n") || !strings.HasSuffix(body, "\nEOF") {
			t.Errorf("%s: the sources file is not written as a here-document:\n%s", c.id, body)
		}
	}
}

// The pitfalls of §9.1 are in every guide, and the plain-http one follows
// the instance's scheme.
func TestPitfallsCoverSpec91(t *testing.T) {
	for _, host := range []string{"http://mirror.example:8080", "https://mirror.example"} {
		for _, tpl := range Templates() {
			g, err := tpl.Render(guides.DataForHost(host, aptRepo("debian", "", "http://x/"), ""))
			if err != nil {
				t.Fatal(err)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, want := range []string{"ca-certificates", "`apt-get update` must go through the mirror", "image layer",
				"Valid-Until", "`Release.gpg`"} {
				if !strings.Contains(p, want) {
					t.Errorf("%s over %s: the pitfalls never say %q", tpl.Env(), host, want)
				}
			}
			if insecure := strings.HasPrefix(host, "http://"); insecure != strings.Contains(p, "addressed over plain http") {
				t.Errorf("%s over %s: the plain-http pitfall:\n%s", tpl.Env(), host, p)
			}
			for _, s := range g.Snippets {
				if strings.Contains(s.Body, "http://") && !strings.HasPrefix(host, "http://") && !strings.Contains(s.Body, "https://keyserver") {
					t.Errorf("%s/%s names plain http over TLS:\n%s", tpl.Env(), s.ID, s.Body)
				}
			}
		}
	}
}

// A distribution guide rendered for one of that distribution's repos names
// the repos after it; rendered for any other repo, it names the catalogue's.
func TestDistributionRepoNames(t *testing.T) {
	for _, c := range []struct {
		repo     *config.Repo
		deb, ubu distro
	}{
		{aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"ubuntu", "ubuntu-security", "ubuntu-ports"}},
		{aptRepo("km-deb-security", "deb.debian.org-security", "http://x/"),
			distro{"km-deb", "km-deb-security", "km-deb-ports"}, distro{"ubuntu", "ubuntu-security", "ubuntu-ports"}},
		{aptRepo("km-ubuntu-ports", "ports.ubuntu.com", "http://x/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"km-ubuntu", "km-ubuntu-security", "km-ubuntu-ports"}},
		{aptRepo("apt-u22", "archive.ubuntu.com", "http://x/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"apt-u22", "apt-u22-security", "apt-u22-ports"}},
		{aptRepo("docker-ce", "download.docker.com", "http://x/"),
			distro{"debian", "debian-security", "debian-ports"}, distro{"ubuntu", "ubuntu-security", "ubuntu-ports"}},
	} {
		v, err := newView(guides.DataForHost("http://m:8080", c.repo, ""))
		if err != nil {
			t.Fatal(err)
		}
		if v.Debian != c.deb || v.Ubuntu != c.ubu {
			t.Errorf("%s: %+v %+v", c.repo.Name, v.Debian, v.Ubuntu)
		}
	}
	body := renderAll(t, guides.DataForHost("http://m:8080", aptRepo("apt-u22", "archive.ubuntu.com", "http://x/"), ""))["ubuntu"]["sources.list.ubuntu"]
	if !strings.Contains(body, "#http://m:8080/apt-u22\\2#") || !strings.Contains(body, "#http://m:8080/apt-u22-security\\1#") {
		t.Errorf("the sed does not name the guide's repos:\n%s", body)
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	for _, tpl := range Templates() {
		if _, err := tpl.Render(guides.Data{Host: "https://m.example"}); err == nil {
			t.Errorf("%s: rendered without a repo", tpl.Env())
		}
	}
}

// Debian testing and unstable have no VERSION_ID in /etc/os-release, so the
// microsoft sources line names debian//prod there: the guide says so, and
// what to write instead.
func TestMicrosoftPitfallReleasesWithoutAVersion(t *testing.T) {
	for _, tpl := range Templates() {
		if tpl.Env() != "microsoft" {
			continue
		}
		g, err := tpl.Render(guides.DataForHost("http://mirror.example", aptRepo("microsoft", "", "http://x/"), ""))
		if err != nil {
			t.Fatal(err)
		}
		p := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{"VERSION_ID", "testing", "debian/13/prod"} {
			if !strings.Contains(p, want) {
				t.Errorf("the microsoft pitfalls never say %q:\n%s", want, p)
			}
		}
	}
}

// apt.check's first grep fails when no source names the mirror: under
// `sh -e` that stops the script, which is the check failing. The snippet
// says so, so that nobody appends `|| true` to it.
func TestAptCheckSaysWhatItsExitStatusMeans(t *testing.T) {
	all := renderAll(t, guides.DataForHost("http://mirror.example", aptRepo("debian", "", "http://x/"), ""))
	for _, env := range []string{"debian", "ubuntu"} {
		if body := all[env]["apt.check"]; !strings.Contains(body, "# grep exits 1") {
			t.Errorf("%s apt.check does not say what its exit status means:\n%s", env, body)
		}
	}
}

// The third-party guides fetch their key with curl. From the mirror over
// plain http it needs no ca-certificates, and the pitfall does not send the
// reader to install it; over https, or from keyserver.ubuntu.com (ppa), it
// does. They also say what a republished file costs: a "Hash Sum mismatch"
// until the stored copy is purged, and the command that purges it.
func TestThirdPartyPitfalls(t *testing.T) {
	for _, host := range []string{"http://mirror.example:8080", "https://mirror.example"} {
		for _, tpl := range Templates() {
			env := tpl.Env()
			if !slices.Contains([]string{"docker-ce", "microsoft", "postgresql", "nodesource", "ppa", "cuda", "nvidia-container-toolkit", "rocm"}, env) {
				continue
			}
			g, err := tpl.Render(guides.DataForHost(host, aptRepo(env, "", "http://x/"), ""))
			if err != nil {
				t.Fatal(err)
			}
			var curl string
			for _, p := range g.Pitfalls {
				if strings.Contains(p, "fetched with curl") {
					curl = p
				}
			}
			needsCA := env == "ppa" || strings.HasPrefix(host, "https://")
			if strings.Contains(curl, "install `curl` and `ca-certificates`") != needsCA || curl == "" {
				t.Errorf("%s over %s: the curl pitfall, ca-certificates needed %v:\n%s", env, host, needsCA, curl)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, want := range []string{"Hash Sum mismatch", "kissmirror admin purge " + env + " '"} {
				if !strings.Contains(p, want) {
					t.Errorf("%s over %s: the pitfalls never say %q:\n%s", env, host, want, p)
				}
			}
		}
	}
}

// The CUDA guide says what NVIDIA's apt pin does: it matches the Release
// label, which the mirror passes on, so it is kept; the sources file
// cuda-keyring writes is what sends apt around the mirror.
func TestCUDAPinPitfall(t *testing.T) {
	g, err := templateFor(t, "cuda").Render(guides.DataForHost("http://mirror.example:8080", aptRepo("cuda", "", "http://x/"), ""))
	if err != nil {
		t.Fatal(err)
	}
	p := strings.Join(g.Pitfalls, "\n")
	for _, want := range []string{"cuda-repository-pin-600", "l=NVIDIA CUDA", "o=Ubuntu", "/etc/apt/sources.list.d/cuda-*.list"} {
		if !strings.Contains(p, want) {
			t.Errorf("the pitfalls never say %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "a pin that prefers NVIDIA's packages: installed, it sends apt to NVIDIA directly") {
		t.Errorf("the pitfalls still say the pin sends apt around the mirror:\n%s", p)
	}
}

// The CUDA guide's keyring package is apt's trust root, so it goes to a
// private temporary file, never to a fixed path in /tmp that another user
// could have planted, and the snippet stops when nothing came out of it.
func TestCUDAGuideKeyringIsPrivateAndNonEmpty(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, tok := range []string{"", "tok"} {
		body := renderAll(t, guides.DataForHost("http://m:8080", aptRepo("cuda", "", "http://x/"), tok))["cuda"]["cuda.sources"]
		if tok != "" {
			body = renderAll(t, guides.DataForHost("http://m:8080", aptRepo("cuda", "", "http://x/"), tok))["cuda"]["cuda.sources.token"]
		}
		if strings.Contains(body, "/tmp/") {
			t.Errorf("token %q: the snippet names a fixed /tmp path:\n%s", tok, body)
		}
		for key, wantOK := range map[string]bool{"": false, "KEY": true} {
			root, tmp, bin := t.TempDir(), t.TempDir(), t.TempDir()
			for _, d := range []string{"preferences.d", "sources.list.d"} {
				if err := os.MkdirAll(filepath.Join(root, "etc/apt", d), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, script := range map[string]string{
				"curl": "exit 0", "dpkg-deb": "exit 0", "tar": "cat >/dev/null; printf '" + key + "'"} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			b := regexp.MustCompile(`(^|[ "'>])/etc/`).ReplaceAllString(body, "${1}"+root+"/etc/")
			cmd := exec.Command(sh, "-ec", b)
			cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "TMPDIR=" + tmp, "DISTRO=ubuntu2404", "ARCH=x86_64"}
			out, err := cmd.CombinedOutput()
			if (err == nil) != wantOK {
				t.Errorf("token %q key %q: the snippet's success is %v, want %v:\n%s", tok, key, err == nil, wantOK, out)
			}
			if _, err := os.Stat(root + "/etc/apt/sources.list.d/cuda.sources"); (err == nil) != wantOK {
				t.Errorf("token %q key %q: cuda.sources written is %v, want %v", tok, key, err == nil, wantOK)
			}
			if left, _ := os.ReadDir(tmp); len(left) != 0 {
				t.Errorf("token %q key %q: the keyring package was left in TMPDIR", tok, key)
			}
		}
	}
}

func templateFor(t *testing.T, env string) guides.Template {
	t.Helper()
	for _, tpl := range Templates() {
		if tpl.Env() == env {
			return tpl
		}
	}
	t.Fatalf("no guide %s", env)
	return nil
}

// Over https, the plain-http pitfall says what serving http as well takes:
// the main listener speaks one or the other.
func TestHTTPSPitfallNamesASecondListener(t *testing.T) {
	g, err := Templates()[0].Render(guides.DataForHost("https://mirror.example", aptRepo("debian", "", "http://x/"), ""))
	if err != nil {
		t.Fatal(err)
	}
	if p := strings.Join(g.Pitfalls, "\n"); !strings.Contains(p, "second instance") {
		t.Errorf("the https pitfall does not say what serving http as well takes:\n%s", p)
	}
}

// listing is the Lookup of a configuration that lists the named apt repos.
func listing(names ...string) func(string) *config.Repo {
	return func(name string) *config.Repo {
		if slices.Contains(names, name) {
			return aptRepo(name, "", "http://x/")
		}
		return nil
	}
}

// The companions of a distribution's archive exist only when listed
// (defaults spec §8): a guide rewrites a system's security and ports lines
// to them only then. Otherwise the line stays on its upstream, so that
// security updates and the other architectures still arrive, and a comment
// above the command says which repo to list to mirror them (apt spec §9.1).
// Listed, the guide is as it always was.
func TestGuidesOnlyNameListedCompanions(t *testing.T) {
	const m = "http://mirror.example:8080"
	const debianFile = "deb http://deb.debian.org/debian trixie main\ndeb http://security.debian.org/debian-security trixie-security main\n"
	const ubuntuFile = "deb http://archive.ubuntu.com/ubuntu/ noble main\ndeb http://security.ubuntu.com/ubuntu/ noble-security main\ndeb http://ports.ubuntu.com/ubuntu-ports/ noble main\n"
	debSec := "deb http://security.debian.org/debian-security trixie-security main"
	ubuSec := "deb http://security.ubuntu.com/ubuntu/ noble-security main"
	ubuPorts := "deb http://ports.ubuntu.com/ubuntu-ports/ noble main"
	ubuMain := "deb http://archive.ubuntu.com/ubuntu/ noble main"
	for _, c := range []struct {
		name       string
		repo       string   // the repo the guide is rendered for
		listed     []string // the configuration's repos
		env        string
		file, want string
		notes      []string // the repos each comment says to list
	}{
		{"debian alone", "debian", []string{"debian"}, "debian", debianFile,
			"deb " + m + "/debian trixie main\n" + debSec + "\n", []string{"debian-security"}},
		{"debian with its security", "debian", []string{"debian", "debian-security"}, "debian", debianFile,
			"deb " + m + "/debian trixie main\ndeb " + m + "/debian-security trixie-security main\n", nil},
		{"ubuntu alone", "ubuntu", []string{"ubuntu"}, "ubuntu", ubuntuFile,
			"deb " + m + "/ubuntu noble main\n" + ubuSec + "\n" + ubuPorts + "\n", []string{"ubuntu-security", "ubuntu-ports"}},
		{"ubuntu with its security", "ubuntu", []string{"ubuntu", "ubuntu-security"}, "ubuntu", ubuntuFile,
			"deb " + m + "/ubuntu noble main\ndeb " + m + "/ubuntu-security noble-security main\n" + ubuPorts + "\n", []string{"ubuntu-ports"}},
		{"ubuntu with its ports", "ubuntu", []string{"ubuntu", "ubuntu-ports"}, "ubuntu", ubuntuFile,
			"deb " + m + "/ubuntu noble main\n" + ubuSec + "\ndeb " + m + "/ubuntu-ports noble main\n", []string{"ubuntu-security"}},
		{"ubuntu with both", "ubuntu", []string{"ubuntu", "ubuntu-security", "ubuntu-ports"}, "ubuntu", ubuntuFile,
			"deb " + m + "/ubuntu noble main\ndeb " + m + "/ubuntu-security noble-security main\ndeb " + m + "/ubuntu-ports noble main\n", nil},
		{"the ports repo's own guide", "ubuntu-ports", []string{"ubuntu-ports"}, "ubuntu", ubuntuFile,
			ubuMain + "\n" + ubuSec + "\ndeb " + m + "/ubuntu-ports noble main\n", []string{"ubuntu", "ubuntu-security"}},
		// A third party's repo listed alone: its Debian and Ubuntu guides,
		// which the dashboard shows by default, rewrite nothing, and run no
		// sed at all rather than one with no expression.
		{"a third party alone, Debian", "docker-ce", []string{"docker-ce"}, "debian", debianFile,
			debianFile, []string{"debian", "debian-security"}},
		{"a third party alone, Ubuntu", "docker-ce", []string{"docker-ce"}, "ubuntu", ubuntuFile,
			ubuntuFile, []string{"ubuntu", "ubuntu-security", "ubuntu-ports"}},
		{"a third party with debian", "docker-ce", []string{"docker-ce", "debian"}, "debian", debianFile,
			"deb " + m + "/debian trixie main\n" + debSec + "\n", []string{"debian-security"}},
		{"a third party with ubuntu", "docker-ce", []string{"docker-ce", "ubuntu"}, "ubuntu", ubuntuFile,
			"deb " + m + "/ubuntu noble main\n" + ubuSec + "\n" + ubuPorts + "\n", []string{"ubuntu-security", "ubuntu-ports"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := guides.DataForHost(m, aptRepo(c.repo, "", "http://x/"), "")
			d.Lookup = listing(c.listed...)
			snips := renderAll(t, d)
			for _, id := range []string{c.env + ".sources", "sources.list." + c.env, "dockerfile." + c.env} {
				env := c.env
				if strings.HasPrefix(id, "dockerfile.") {
					env = "dockerfile"
				}
				body := snips[env][id]
				got := c.file
				if strings.Contains(body, "sed -i") {
					got = applySed(t, body, c.file)
				}
				if got != c.want {
					t.Errorf("%s:\n%s\nwant\n%s", id, got, c.want)
				}
				// A sed with no expression would read the file's name as its
				// script.
				if strings.Contains(body, "sed -i") != (c.want != c.file) {
					t.Errorf("%s: a sed with nothing to rewrite, or none with something:\n%s", id, body)
				}
				for _, repo := range []string{c.env, c.env + "-security", c.env + "-ports"} {
					note := "add " + repo + ": under repos: to mirror"
					want := slices.Contains(c.notes, repo)
					var line string
					for _, l := range strings.Split(body, "\n") {
						if strings.Contains(l, note) {
							line = l
						}
					}
					if (line != "") != want {
						t.Errorf("%s: a comment naming %s: %v, want %v:\n%s", id, repo, line != "", want, body)
					}
					if line != "" && !strings.HasPrefix(line, "# ") {
						t.Errorf("%s: the note is not a comment line: %q", id, line)
					}
				}
			}
			// The prose promises the mirror only for what the sed rewrites.
			g, err := guideFor(c.env).Render(d)
			if err != nil {
				t.Fatal(err)
			}
			prose := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
			for _, repo := range []string{c.env, c.env + "-security", c.env + "-ports"} {
				word := regexp.MustCompile(`(through |` + regexp.QuoteMeta(m) + `/)` + regexp.QuoteMeta(repo) + `([^-\w]|$)`)
				if slices.Contains(c.notes, repo) && word.MatchString(prose) {
					t.Errorf("the prose sends traffic through %s, which is not listed:\n%s", repo, prose)
				}
			}
		})
	}
}

// guideFor is the template of one environment.
func guideFor(env string) guides.Template {
	for _, tpl := range Templates() {
		if tpl.Env() == env {
			return tpl
		}
	}
	panic("no guide " + env)
}

// A configuration that lists every companion renders the guides exactly as
// one rendered without a configuration: listing them is the guide of old.
func TestGuidesWithEveryCompanionListed(t *testing.T) {
	for _, name := range []string{"debian", "ubuntu", "docker-ce"} {
		d := guides.DataForHost("http://m:8080", aptRepo(name, "", "http://x/"), "")
		want := renderAll(t, d)
		d.Lookup = listing("debian", "debian-security", "ubuntu", "ubuntu-security", "ubuntu-ports", "docker-ce")
		for env, snips := range renderAll(t, d) {
			for id, body := range snips {
				if body != want[env][id] {
					t.Errorf("%s/%s for %s differs:\n%s\nwant\n%s", env, id, name, body, want[env][id])
				}
			}
		}
		// And the prose around them.
		for _, tpl := range Templates() {
			with, err := tpl.Render(d)
			if err != nil {
				t.Fatal(err)
			}
			without, err := tpl.Render(guides.DataForHost("http://m:8080", aptRepo(name, "", "http://x/"), ""))
			if err != nil {
				t.Fatal(err)
			}
			if guides.Text(with) != guides.Text(without) {
				t.Errorf("%s for %s differs:\n%s\nwant\n%s", tpl.Env(), name, guides.Text(with), guides.Text(without))
			}
		}
	}
}

// A companion is missing for the repo on a distribution's archive when the
// configuration does not list it (defaults spec §8): serve warns about each
// (apt spec §9.1). The companions' names follow the archive repo's, and a
// companion listed alone, or a third party's repo, has none to miss.
func TestUnlistedCompanions(t *testing.T) {
	cfg := func(repos ...*config.Repo) *config.Config { return &config.Config{Repos: repos} }
	deb := aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/")
	debSec := aptRepo("debian-security", "deb.debian.org-security", "https://deb.debian.org/debian-security/")
	ubu := aptRepo("ubuntu", "archive.ubuntu.com", "http://archive.ubuntu.com/ubuntu/")
	ubuSec := aptRepo("ubuntu-security", "security.ubuntu.com", "http://security.ubuntu.com/ubuntu/")
	ubuPorts := aptRepo("ubuntu-ports", "ports.ubuntu.com", "http://ports.ubuntu.com/ubuntu-ports/")
	mine := aptRepo("corp-debian", "deb.debian.org", "https://deb.debian.org/debian/")
	docker := aptRepo("docker-ce", "download.docker.com", "https://download.docker.com/linux/")
	for _, c := range []struct {
		name string
		cfg  *config.Config
		want []string // repo>companion
	}{
		{"debian alone", cfg(deb), []string{"debian>debian-security"}},
		{"debian with its security", cfg(deb, debSec), nil},
		{"ubuntu alone", cfg(ubu), []string{"ubuntu>ubuntu-security", "ubuntu>ubuntu-ports"}},
		{"ubuntu with its security", cfg(ubu, ubuSec), []string{"ubuntu>ubuntu-ports"}},
		{"ubuntu with both", cfg(ubu, ubuSec, ubuPorts), nil},
		{"a companion alone", cfg(debSec, ubuPorts), nil},
		{"a repo named otherwise", cfg(mine, debSec), []string{"corp-debian>corp-debian-security"}},
		{"a third party", cfg(docker), nil},
		{"none", cfg(), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got []string
			for _, u := range UnlistedCompanions(c.cfg) {
				got = append(got, u.Repo+">"+u.Companion)
				if u.Carries == "" {
					t.Errorf("%+v says nothing of what the companion carries", u)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

const secret = "km_ci-build_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// Every snippet renders with and without a token, the secret or the
// placeholder exactly where tokenSecrets says; a token variant is its
// snippet with the credential added, and nothing else changed.
func TestTokenVariants(t *testing.T) {
	for _, repo := range guideRepos() {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			anon := renderAll(t, guides.DataForHost(host, repo, ""))
			d := guides.DataForHost(host, repo, "")
			d.Token = secret
			for env, snippets := range renderAll(t, d) {
				for id, body := range snippets {
					if got, want := strings.Count(body, secret), tokenSecrets[id]; got != want {
						t.Errorf("%s/%s holds the secret %d times, want %d:\n%s", repo.Name, id, got, want, body)
					}
					if strings.ReplaceAll(body, secret, guides.Placeholder) != anon[env][id] {
						t.Errorf("%s/%s differs by more than the secret", repo.Name, id)
					}
					token := id == "apt.auth" || strings.HasSuffix(id, ".token")
					if named := strings.Contains(body, "KISSMIRROR_TOKEN") || strings.Contains(body, "kissmirror_token"); named != token {
						t.Errorf("%s/%s carries a token: %v, is a token variant: %v", repo.Name, id, named, token)
					}
					// A token variant keeps every line of the snippet it
					// adds the token to.
					if base, ok := strings.CutSuffix(id, ".token"); ok {
						for _, line := range strings.Split(anon[env][base], "\n") {
							if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "curl ") || strings.HasPrefix(line, "RUN ") {
								continue
							}
							if !strings.Contains(anon[env][id], line) {
								t.Errorf("%s/%s lost the line %q of %s", repo.Name, id, line, base)
							}
						}
					}
				}
			}
		}
	}
}

// apt reads the token from /etc/apt/auth.conf.d for the machine the
// sources name, scheme included: apt sends auth.conf credentials over
// plain http only to a machine written with http://. The file is root's
// alone. The third parties' keys come through the mirror, and curl sends
// the token for them too; the PPA's comes from the keyserver, and never
// gets it.
func TestTokenSnippetsSayWhatAptReads(t *testing.T) {
	for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
		d := guides.DataForHost(host, aptRepo("debian", "deb.debian.org", "https://deb.debian.org/debian/"), "")
		d.Token = secret
		all := renderAll(t, d)
		auth := all["debian"]["apt.auth"]
		for _, want := range []string{
			`KISSMIRROR_TOKEN="${KISSMIRROR_TOKEN:-` + secret + `}"`,
			`(umask 077 && printf 'machine %s\nlogin token\npassword %s\n' '` + host + `' "$KISSMIRROR_TOKEN" > /etc/apt/auth.conf.d/kissmirror.conf)`,
		} {
			if !strings.Contains(auth, want) {
				t.Errorf("apt.auth lacks %q:\n%s", want, auth)
			}
		}
		if all["ubuntu"]["apt.auth"] != auth {
			t.Error("the Debian and Ubuntu guides write different auth files")
		}
		for _, env := range []string{"docker-ce", "microsoft", "postgresql", "nodesource", "cuda", "nvidia-container-toolkit", "rocm"} {
			body := all[env][env+".sources.token"]
			if !strings.Contains(body, "/etc/apt/auth.conf.d/kissmirror.conf") || !strings.Contains(body, `curl -fsSL -u "token:$KISSMIRROR_TOKEN" "`+host+"/debian/") {
				t.Errorf("%s.sources.token:\n%s", env, body)
			}
		}
		if ppa := all["ppa"]["ppa.sources.token"]; strings.Contains(ppa, "-u \"token") || !strings.Contains(ppa, "/etc/apt/auth.conf.d/kissmirror.conf") {
			t.Errorf("ppa.sources.token:\n%s", ppa)
		}
		for _, id := range []string{"dockerfile.debian.token", "dockerfile.ubuntu.token"} {
			body := all["dockerfile"][id]
			for _, want := range []string{
				"--secret id=kissmirror_token,env=KISSMIRROR_TOKEN",
				"RUN --mount=type=secret,id=kissmirror_token,required=true set -e;",
				`"$APT_MIRROR" "$(cat /run/secrets/kissmirror_token)" > /etc/apt/auth.conf.d/kissmirror.conf`,
				"rm -f /etc/apt/auth.conf.d/kissmirror.conf;",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("%s lacks %q:\n%s", id, want, body)
				}
			}
			if n := strings.Count(body, "\nRUN "); n != 1 || strings.Contains(body, "ARG KISSMIRROR_TOKEN") {
				t.Errorf("%s: %d RUN, or the token is a build argument:\n%s", id, n, body)
			}
			// The auth file goes in the same RUN as the lists, before the
			// restore that ends it.
			if strings.Index(body, "rm -f /etc/apt/auth.conf.d") > strings.Index(body, "kissmirror.bak\" \"$f\"") {
				t.Errorf("%s removes the auth file after the restore", id)
			}
		}
	}
}
