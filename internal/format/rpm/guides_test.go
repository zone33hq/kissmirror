package rpm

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

// wantGuideSnippets is the fixed vocabulary of rpm spec §7: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"rocky":          {"repos.rocky", "dnf.check"},
	"almalinux":      {"repos.almalinux", "dnf.check"},
	"centos-stream":  {"repos.centos-stream", "dnf.check"},
	"fedora":         {"repos.fedora", "dnf.check"},
	"oracle":         {"repos.oracle", "dnf.check"},
	"ubi":            {"repos.ubi", "dnf.check"},
	"amazonlinux":    {"repos.amazonlinux", "dnf.check"},
	"epel":           {"repos.epel"},
	"dockerfile":     {"dockerfile.rocky", "dockerfile.almalinux", "dockerfile.fedora", "dockerfile.ubi", "dockerfile.amazonlinux"},
	"docker-ce-rpm":  {"docker-ce-rpm.repo"},
	"microsoft-rpm":  {"microsoft-rpm.repo"},
	"postgresql-rpm": {"postgresql-rpm.repo"},
	"nodesource-rpm": {"nodesource-rpm.repo"},
	"hashicorp":      {"hashicorp.repo"},
	"private":        {"repos.private"},
	// AI spec §4, §9.1.
	"cuda-rpm":                     {"cuda-rpm.repo"},
	"nvidia-container-toolkit-rpm": {"nvidia-container-toolkit-rpm.repo"},
	"rocm-rpm":                     {"rocm-rpm.repo"},
}

func rpmRepo(name, preset, url string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatRPM, Upstreams: []*config.Upstream{
		{Preset: preset, Name: name, URL: url},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: two
// catalogue entries and a company's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		rpmRepo("rocky", "dl.rockylinux.org", "https://dl.rockylinux.org/pub/rocky/"),
		rpmRepo("amazonlinux", "cdn.amazonlinux.com", "https://cdn.amazonlinux.com/"),
		rpmRepo("acme-rpm", "", "https://rpm.corp/"),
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

// guideFor is the template of one environment.
func guideFor(env string) guides.Template {
	for _, tpl := range Templates() {
		if tpl.Env() == env {
			return tpl
		}
	}
	panic("no guide " + env)
}

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatRPM, tpl)
	}
	want := "rocky,almalinux,centos-stream,fedora,oracle,ubi,amazonlinux,epel,dockerfile,docker-ce-rpm,microsoft-rpm,postgresql-rpm,nodesource-rpm,hashicorp,cuda-rpm,nvidia-container-toolkit-rpm,rocm-rpm,private"
	if envs := reg.Envs(config.FormatRPM); strings.Join(envs, ",") != want {
		t.Fatalf("environments: %v", envs)
	}
	// Every catalogue entry of §5.1 has a view the guides can name.
	for _, e := range config.Catalogue() {
		if e.Format != config.FormatRPM {
			continue
		}
		if u, ok := upstreamRepos[e.Name]; !ok || u.name != e.Name || u.preset != e.Upstreams[0].Preset {
			t.Errorf("%s: %+v", e.Name, u)
		}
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
				if g.Format != config.FormatRPM || g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: format %q, purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Format, g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || (s.Lang != "bash" && s.Lang != "dockerfile") {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					if !strings.Contains(s.Body, host) {
						t.Errorf("%s/%s/%s does not name the instance:\n%s", repo.Name, tpl.Env(), s.ID, s.Body)
					}
					for _, bad := range []string{"&amp;", "&#", "&lt;", "<no value>", "\x00"} {
						if strings.Contains(s.Body+g.Check+g.Purpose+strings.Join(g.Pitfalls, ""), bad) {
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

func TestGuideNeedsARepo(t *testing.T) {
	if _, err := guideFor("rocky").Render(guides.Data{Host: "http://m"}); err == nil {
		t.Error("a guide rendered with no repo")
	}
}

// ---- The rewrites, applied to the repository files the images ship ----

// sedCommand is one sed -i -E command of a snippet: its expressions, and
// the files it names (a shell glob, or "$f" in a loop).
type sedCommand struct {
	exprs []string
	files string
}

var (
	sedLineRE = regexp.MustCompile(`sed -i -E ((?:-e '[^']*' ?)+)(.*)$`)
	sedArgRE  = regexp.MustCompile(`-e '([^']*)'`)
)

// sedCommands finds the sed -i -E commands of a snippet run as a command,
// whose expressions are single-quoted.
func sedCommands(snippet string) []sedCommand {
	var out []sedCommand
	for _, line := range strings.Split(snippet, "\n") {
		m := sedLineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		var c sedCommand
		for _, a := range sedArgRE.FindAllStringSubmatch(m[1], -1) {
			c.exprs = append(c.exprs, a[1])
		}
		c.files = strings.TrimSpace(m[2])
		out = append(out, c)
	}
	return out
}

// sedExprRE is the one form of expression the guides write: an optional
// /address/, then s|from|to| with optional flags.
var sedExprRE = regexp.MustCompile(`^(?:/([^/]*)/)?s\|([^|]*)\|([^|]*)\|(g?)$`)

// applySed applies sed -E expressions to a file, line by line, as GNU sed
// does. Extended regular expressions and Go's agree on everything the
// guides write but the replacement's back-references, which are rewritten,
// and a "$" in a replacement, which is literal in sed.
func applySed(t *testing.T, exprs []string, file string) string {
	t.Helper()
	type rule struct {
		addr, from *regexp.Regexp
		to         string
		all        bool
	}
	var rules []rule
	for _, e := range exprs {
		m := sedExprRE.FindStringSubmatch(e)
		if m == nil {
			t.Fatalf("an expression the test cannot read: %q", e)
		}
		r := rule{from: regexp.MustCompile(m[2]), all: m[4] == "g"}
		if m[1] != "" {
			r.addr = regexp.MustCompile(m[1])
		}
		r.to = regexp.MustCompile(`\\(\d)`).ReplaceAllString(strings.ReplaceAll(m[3], "$", "$$"), "$${$1}")
		rules = append(rules, r)
	}
	lines := strings.Split(file, "\n")
	for i, line := range lines {
		for _, r := range rules {
			if r.addr != nil && !r.addr.MatchString(line) {
				continue
			}
			if r.all {
				line = r.from.ReplaceAllString(line, r.to)
			} else if loc := r.from.FindStringSubmatchIndex(line); loc != nil {
				line = line[:loc[0]] + string(r.from.ExpandString(nil, r.to, line, loc)) + line[loc[1]:]
			}
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// section is one [section] of a repository file after the rewrite.
type section struct {
	id, file              string
	enabled               bool
	baseurl, mirror, meta string // the active baseurl, mirrorlist and metalink
}

func sections(file, body string) []section {
	var out []section
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			out = append(out, section{id: line[1 : len(line)-1], file: file})
			continue
		}
		if len(out) == 0 || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		s := &out[len(out)-1]
		switch k, v = strings.TrimSpace(k), strings.TrimSpace(v); k {
		case "enabled":
			s.enabled = v == "1"
		case "baseurl":
			s.baseurl = v
		case "mirrorlist":
			s.mirror = v
		case "metalink":
			s.meta = v
		}
	}
	return out
}

// The rewrites of §7 turn the repository files each image ships (checked
// out of the images on 2026-09-26, testdata/repos) into files whose every
// repository is on the mirror, with no mirrorlist or metalink left
// active: the enabled ones, which dnf reads, and the disabled ones, which a
// user may enable. The exceptions are the ones the guides name: Cisco's
// OpenH264 repositories, AlmaLinux's vault, and CentOS Stream's debuginfo
// and source repositories.
func TestRewritesTheRepositoryFiles(t *testing.T) {
	const m = "http://mirror.example:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	for _, c := range []struct {
		env, id string
		images  []string
		files   string // the files the snippet edits, as a glob
		enabled map[string]string
	}{
		{"rocky", "repos.rocky", []string{"rocky9", "rocky10"}, "rocky*.repo", map[string]string{
			"baseos": m + "/rocky/$releasever/BaseOS/$basearch/os/", "appstream": m + "/rocky/$releasever/AppStream/$basearch/os/", "extras": m + "/rocky/$releasever/extras/$basearch/os/"}},
		{"almalinux", "repos.almalinux", []string{"almalinux9", "almalinux10"}, "almalinux*.repo", map[string]string{
			"baseos": m + "/almalinux/$releasever/BaseOS/$basearch/os/", "appstream": m + "/almalinux/$releasever/AppStream/$basearch/os/"}},
		{"centos-stream", "repos.centos-stream", []string{"stream9", "stream10"}, "centos*.repo", map[string]string{
			"baseos": m + "/centos-stream/$stream/BaseOS/$basearch/os/", "appstream": m + "/centos-stream/$stream/AppStream/$basearch/os/",
			"extras-common": m + "/centos-stream/SIGs/$stream/extras/$basearch/extras-common/"}},
		{"fedora", "repos.fedora", []string{"fedora43", "fedora44"}, "fedora*.repo", map[string]string{
			"fedora": m + "/fedora/releases/$releasever/Everything/$basearch/os/", "updates": m + "/fedora/updates/$releasever/Everything/$basearch/"}},
		{"oracle", "repos.oracle", []string{"oracle9"}, "*.repo", map[string]string{
			"ol9_baseos_latest": m + "/oracle/OL9/baseos/latest/$basearch/", "ol9_appstream": m + "/oracle/OL9/appstream/$basearch/"}},
		{"ubi", "repos.ubi", []string{"ubi9", "ubi10"}, "ubi.repo", map[string]string{
			"ubi-9-baseos-rpms": m + "/ubi/ubi9/9/$basearch/baseos/os", "ubi-10-for-$basearch-baseos-rpms": m + "/ubi/ubi10/10/$basearch/baseos/os"}},
		{"epel", "repos.epel", []string{"epel9", "epel10"}, "epel*.repo", map[string]string{
			"epel": m + "/epel/"}},
	} {
		cmds := sedCommands(snips[c.env][c.id])
		if len(cmds) != 1 {
			t.Fatalf("%s: %d sed commands", c.id, len(cmds))
		}
		for _, img := range c.images {
			files, _ := filepath.Glob(filepath.Join("testdata/repos", img, c.files))
			if len(files) == 0 {
				t.Fatalf("%s: no files", img)
			}
			var all []section
			for _, f := range files {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				body := string(b)
				// The loops of the snippets leave Cisco's files alone, and
				// the EPEL sed names epel.repo and epel-testing.repo only.
				if !strings.Contains(f, "cisco") {
					body = applySed(t, cmds[0].exprs, body)
				}
				all = append(all, sections(filepath.Base(f), body)...)
			}
			for _, s := range all {
				switch {
				case strings.Contains(s.id, "cisco-openh264"):
					if s.meta == "" || s.baseurl != "" {
						t.Errorf("%s %s: Cisco's repository was changed: %+v", img, s.id, s)
					}
					continue
				case s.mirror != "" || s.meta != "":
					t.Errorf("%s %s (%s): a mirrorlist or metalink is left: %+v", img, s.id, s.file, s)
				case c.env == "centos-stream" && (strings.HasSuffix(s.id, "-debuginfo") || strings.HasSuffix(s.id, "-source")):
					if s.baseurl != "" || s.enabled {
						t.Errorf("%s %s: %+v", img, s.id, s)
					}
					continue
				case c.env == "almalinux" && strings.HasPrefix(s.baseurl, "https://vault.almalinux.org/"):
					continue
				case !strings.HasPrefix(s.baseurl, m+"/"+c.env+"/"):
					t.Errorf("%s %s (%s): baseurl %q is not on the mirror", img, s.id, s.file, s.baseurl)
				case strings.Contains(strings.TrimPrefix(s.baseurl, "http://"), "//"):
					t.Errorf("%s %s: a double slash in %q", img, s.id, s.baseurl)
				}
			}
			for id, want := range c.enabled {
				i := slices.IndexFunc(all, func(s section) bool { return s.id == id })
				if i < 0 {
					if !strings.Contains(id, "ubi-") {
						t.Errorf("%s: no section %s", img, id)
					}
					continue
				}
				if s := all[i]; !strings.HasPrefix(s.baseurl, want) {
					t.Errorf("%s %s: baseurl %q, want %q", img, id, s.baseurl, want)
				}
			}
		}
	}
	// Rawhide's baseurl has a double slash (development/rawhide//Everything),
	// which the Fedora rewrite folds.
	rawhide := "[rawhide]\n#baseurl=http://download.example/pub/fedora/linux/development/rawhide//Everything/$basearch/os/\nmetalink=https://mirrors.fedoraproject.org/metalink?repo=rawhide&arch=$basearch\n"
	got := applySed(t, sedCommands(snips["fedora"]["repos.fedora"])[0].exprs, rawhide)
	if s := sections("r", got)[0]; s.baseurl != m+"/fedora/development/rawhide/Everything/$basearch/os/" || s.meta != "" {
		t.Errorf("rawhide: %+v", s)
	}
}

// unquoteDouble is what sh makes of a double-quoted word with DNF_MIRROR
// set: "\" escapes "$", "`", "\"" and "\\" only, and ${DNF_MIRROR} expands.
func unquoteDouble(s, mirror string) string {
	s = strings.ReplaceAll(s, "${DNF_MIRROR}", "\x00")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.ContainsRune("$`\"\\", rune(s[i+1])) {
			i++
		}
		b.WriteByte(s[i])
	}
	return strings.ReplaceAll(b.String(), "\x00", mirror)
}

// The Dockerfile snippets hand sed the same expressions as the commands,
// once the shell has read their double quotes with DNF_MIRROR set to the
// mirror (rpm spec §7).
func TestDockerfileRewritesAreTheCommands(t *testing.T) {
	const m = "http://m:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	for env, id := range map[string]string{"rocky": "dockerfile.rocky", "almalinux": "dockerfile.almalinux", "fedora": "dockerfile.fedora", "ubi": "dockerfile.ubi"} {
		cmd := sedCommands(snips[env]["repos."+env])[0].exprs
		var sedLine string
		for _, l := range strings.Split(snips["dockerfile"][id], "\n") {
			if strings.Contains(l, "sed -i -E") {
				sedLine = l
			}
		}
		var build []string
		for _, a := range regexp.MustCompile(`-e "((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(sedLine, -1) {
			build = append(build, unquoteDouble(a[1], m))
		}
		if !slices.Equal(build, cmd) {
			t.Errorf("%s:\n%q\nwant\n%q", id, build, cmd)
		}
	}
}

// The Dockerfile snippets take the mirror and the packages as build
// arguments, and copy, rewrite, install and restore in one RUN (rpm spec
// §7), from the images the matrix builds.
func TestDockerfileSnippets(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[0], ""))
	for id, from := range map[string]string{
		"dockerfile.rocky": "FROM rockylinux/rockylinux:9", "dockerfile.almalinux": "FROM almalinux:9", "dockerfile.fedora": "FROM fedora:44",
		"dockerfile.ubi": "FROM registry.access.redhat.com/ubi9/ubi:latest", "dockerfile.amazonlinux": "FROM amazonlinux:2023",
	} {
		body := snips["dockerfile"][id]
		for _, w := range []string{from + "\n", "ARG DNF_MIRROR=http://m:8080\n", `ARG PACKAGES="`, `if [ -n "$DNF_MIRROR" ]; then`,
			"dnf install -y $PACKAGES;", "dnf clean all;", `mv "$f" "${f%.kissmirror.bak}"`} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", id, w, body)
			}
		}
		if n := strings.Count(body, "RUN "); n != 1 {
			t.Errorf("%s: %d RUN steps", id, n)
		}
	}
}

// listing is the Lookup of a configuration that lists the named rpm repos.
func listing(names ...string) func(string) *config.Repo {
	return func(name string) *config.Repo {
		if slices.Contains(names, name) {
			return rpmRepo(name, "", "http://x/")
		}
		return nil
	}
}

// A catalogue entry exists only when listed (defaults spec §8): a snippet
// rewrites a client to it only then, and otherwise carries a comment naming
// the repo to list and rewrites nothing; the prose promises the mirror only
// for what is listed (rpm spec §7).
func TestGuidesOnlyNameListedRepos(t *testing.T) {
	const m = "http://mirror.example:8080"
	snippetOf := map[string][]string{
		"rocky": {"repos.rocky", "dockerfile.rocky"}, "almalinux": {"repos.almalinux", "dockerfile.almalinux"},
		"centos-stream": {"repos.centos-stream"}, "fedora": {"repos.fedora", "dockerfile.fedora"}, "oracle": {"repos.oracle"},
		"ubi": {"repos.ubi", "dockerfile.ubi"}, "amazonlinux": {"repos.amazonlinux", "dockerfile.amazonlinux"}, "epel": {"repos.epel"},
		"docker-ce-rpm": {"docker-ce-rpm.repo"}, "microsoft-rpm": {"microsoft-rpm.repo"}, "postgresql-rpm": {"postgresql-rpm.repo"},
		"nodesource-rpm": {"nodesource-rpm.repo"}, "hashicorp": {"hashicorp.repo"},
		"cuda-rpm": {"cuda-rpm.repo"}, "nvidia-container-toolkit-rpm": {"nvidia-container-toolkit-rpm.repo"}, "rocm-rpm": {"rocm-rpm.repo"},
	}
	envOf := func(id string) string {
		if strings.HasPrefix(id, "dockerfile.") {
			return "dockerfile"
		}
		if e, ok := strings.CutSuffix(id, ".repo"); ok {
			return e
		}
		return strings.TrimPrefix(id, "repos.")
	}
	for _, listed := range [][]string{{"rocky"}, {"acme-rpm"}, {"rocky", "epel", "hashicorp"}} {
		d := guides.DataForHost(m, guideRepos()[2], "")
		d.Lookup = listing(listed...)
		snips := renderAll(t, d)
		for entry, ids := range snippetOf {
			missing := !slices.Contains(listed, entry)
			for _, id := range ids {
				body := snips[envOf(id)][id]
				hasNote := strings.Contains(body, "add "+entry+": under repos:")
				writes := strings.Contains(body, "sed -i") || strings.Contains(body, "cat > ") || strings.Contains(body, "dnf install -y http")
				if hasNote != missing || writes == missing {
					t.Errorf("%v listed, %s: note %v, rewrites %v:\n%s", listed, id, hasNote, writes, body)
				}
				if missing && strings.Contains(body, m+"/"+entry) {
					t.Errorf("%s names %s, which is not listed:\n%s", id, entry, body)
				}
			}
			if env := entry; env != "docker-ce-rpm" || true {
				g, err := guideFor(env).Render(d)
				if err != nil {
					t.Fatal(err)
				}
				prose := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
				through := regexp.MustCompile(`(through |` + regexp.QuoteMeta(m) + `/)` + regexp.QuoteMeta(entry) + `([^-\w]|$)`)
				if missing && through.MatchString(prose) {
					t.Errorf("the %s guide sends traffic through %s, which is not listed:\n%s", env, entry, prose)
				}
			}
		}
	}
}

// A configuration that lists every catalogue entry renders the guides
// exactly as one rendered without a configuration.
func TestGuidesWithEveryRepoListed(t *testing.T) {
	var all []string
	for name := range upstreamRepos {
		all = append(all, name)
	}
	for _, repo := range guideRepos() {
		d := guides.DataForHost("http://m:8080", repo, "")
		without := renderAll(t, d)
		d.Lookup = listing(append(all, repo.Name)...)
		for env, snips := range renderAll(t, d) {
			for id, body := range snips {
				if body != without[env][id] {
					t.Errorf("%s/%s for %s differs:\n%s\nwant\n%s", env, id, repo.Name, body, without[env][id])
				}
			}
		}
	}
}

// A repo on a catalogue entry's preset under another name is the one its
// guides rewrite to; the other entries keep the catalogue's names.
func TestCatalogueRepoNames(t *testing.T) {
	d := guides.DataForHost("http://m:8080", rpmRepo("mirror-rocky", "dl.rockylinux.org", "https://dl.rockylinux.org/pub/rocky/"), "")
	snips := renderAll(t, d)
	if !strings.Contains(snips["rocky"]["repos.rocky"], "baseurl=http://m:8080/mirror-rocky/") ||
		!strings.Contains(snips["dockerfile"]["dockerfile.rocky"], "${DNF_MIRROR}/mirror-rocky/") ||
		!strings.Contains(snips["fedora"]["repos.fedora"], "http://m:8080/fedora/") {
		t.Errorf("names:\n%s\n%s", snips["rocky"]["repos.rocky"], snips["dockerfile"]["dockerfile.rocky"])
	}
	if g, _ := guideFor("private").Render(d); strings.Contains(g.Purpose, "mirror-rocky") {
		t.Errorf("a catalogue entry's repo is taken for a company's: %s", g.Purpose)
	}
}

// Every guide's pitfalls say what §7 lists: http works, since gpgcheck
// verifies every package; dnf's metadata_expire adds to the ttl;
// repo_gpgcheck may fail once during a push; metadata fetched elsewhere
// gets the packages proxied; the mirror's URL stays in a layer unless the
// restore runs.
func TestPitfallsCoverSpec7(t *testing.T) {
	for _, host := range []string{"http://m:8080", "https://m"} {
		for _, tpl := range Templates() {
			g, err := tpl.Render(guides.DataForHost(host, guideRepos()[0], ""))
			if err != nil {
				t.Fatal(err)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, w := range []string{"Plain http", "gpgcheck verifies every package", "metadata_expire", "repo_gpgcheck=1", "proxied, not cached", "into that image layer"} {
				if host == "http://m:8080" && w == "Plain http" {
					w = "plain http"
				}
				if !strings.Contains(p, w) {
					t.Errorf("%s (%s): the pitfalls lack %q:\n%s", tpl.Env(), host, w, p)
				}
			}
		}
	}
}

// fakeTools writes executables that stand for the image's tools: each
// prints what the map gives it, or runs it as a shell body.
func fakeTools(t *testing.T, tools map[string]string) string {
	t.Helper()
	bin := t.TempDir()
	for name, body := range tools {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// runSnippet runs a snippet with sh -e, its absolute paths moved under a
// temporary root and the tools given in front of PATH.
func runSnippet(t *testing.T, body, root, bin string, env ...string) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	// Only paths the shell opens: a file:// URL in a repository file names
	// the path the image will have.
	body = regexp.MustCompile(`(^|[ "'])/(etc|usr/share/dnf5)/`).ReplaceAllString(body, "${1}"+root+"/${2}/")
	cmd := exec.Command(sh, "-ec", body)
	cmd.Env = append([]string{"PATH=" + bin + ":" + os.Getenv("PATH")}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v:\n%s\n---\n%s", err, out, body)
	}
	return string(out)
}

// The repository files the third-party guides write name the mirror for
// their packages and their keys, check every package, the repository's
// metadata too for PGDG, with its aarch64 key on aarch64, and leave dnf's
// variables to dnf (rpm spec §7).
func TestThirdPartyRepositoryFiles(t *testing.T) {
	const m = "http://m:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	for _, c := range []struct {
		id, file, arch string
		env            []string
		want           []string
	}{
		{"docker-ce-rpm.repo", "docker-ce.repo", "x86_64", nil, []string{"baseurl=" + m + "/docker-ce-rpm/centos/$releasever/$basearch/stable", "gpgkey=" + m + "/docker-ce-rpm/centos/gpg"}},
		{"docker-ce-rpm.repo", "docker-ce.repo", "x86_64", []string{"DISTRO=fedora"}, []string{"baseurl=" + m + "/docker-ce-rpm/fedora/$releasever/$basearch/stable"}},
		{"microsoft-rpm.repo", "microsoft-prod.repo", "x86_64", nil, []string{"baseurl=" + m + "/microsoft-rpm/rhel/9/prod/", "gpgkey=" + m + "/microsoft-rpm/keys/microsoft.asc"}},
		{"postgresql-rpm.repo", "pgdg.repo", "x86_64", nil, []string{"[pgdg17]", "baseurl=" + m + "/postgresql-rpm/17/redhat/rhel-$releasever-$basearch", "baseurl=" + m + "/postgresql-rpm/common/redhat/rhel-$releasever-$basearch", "repo_gpgcheck=1", "gpgkey=" + m + "/postgresql-rpm/keys/PGDG-RPM-GPG-KEY-RHEL\n"}},
		{"postgresql-rpm.repo", "pgdg.repo", "aarch64", []string{"PG_MAJOR=16"}, []string{"[pgdg16]", "gpgkey=" + m + "/postgresql-rpm/keys/PGDG-RPM-GPG-KEY-AARCH64-RHEL\n"}},
		{"nodesource-rpm.repo", "nodesource-nodejs.repo", "x86_64", nil, []string{"baseurl=" + m + "/nodesource-rpm/pub_22.x/nodistro/nodejs/$basearch", "gpgkey=" + m + "/nodesource-rpm/gpgkey/ns-operations-public.key"}},
		{"hashicorp.repo", "hashicorp.repo", "x86_64", nil, []string{"baseurl=" + m + "/hashicorp/RHEL/$releasever/$basearch/stable", "gpgkey=" + m + "/hashicorp/gpg"}},
		// NVIDIA names its directories by distribution and architecture,
		// sbsa for aarch64 (AI spec §4).
		// The key's name is the one NVIDIA's own repository file for the
		// directory gives: rhel10's is not rhel9's.
		{"cuda-rpm.repo", "cuda.repo", "x86_64", nil, []string{"[cuda-rhel9-x86_64]", "baseurl=" + m + "/cuda-rpm/rhel9/x86_64\n", "gpgkey=" + m + "/cuda-rpm/rhel9/x86_64/D42D0685.pub\n"}},
		{"cuda-rpm.repo", "cuda.repo", "aarch64", nil, []string{"baseurl=" + m + "/cuda-rpm/rhel9/sbsa\n", "gpgkey=" + m + "/cuda-rpm/rhel9/sbsa/D42D0685.pub\n"}},
		{"cuda-rpm.repo", "cuda.repo", "x86_64", []string{"DISTRO=amzn2023"}, []string{"baseurl=" + m + "/cuda-rpm/amzn2023/x86_64\n", "gpgkey=" + m + "/cuda-rpm/amzn2023/x86_64/D42D0685.pub\n"}},
		{"cuda-rpm.repo", "cuda.repo", "aarch64", []string{"DISTRO=rhel10"}, []string{"[cuda-rhel10-sbsa]", "baseurl=" + m + "/cuda-rpm/rhel10/sbsa\n", "gpgkey=" + m + "/cuda-rpm/rhel10/sbsa/CDF6BA43.pub\n"}},
		{"nvidia-container-toolkit-rpm.repo", "nvidia-container-toolkit.repo", "x86_64", nil, []string{"baseurl=" + m + "/nvidia-container-toolkit-rpm/stable/rpm/$basearch\n", "repo_gpgcheck=1\ngpgcheck=0\n", "gpgkey=" + m + "/nvidia-container-toolkit-rpm/gpgkey\n"}},
		{"rocm-rpm.repo", "rocm.repo", "x86_64", nil, []string{"baseurl=" + m + "/rocm-rpm/rocm/el9/latest/main\n", "gpgkey=" + m + "/rocm-rpm/rocm/rocm.gpg.key\n"}},
		{"rocm-rpm.repo", "rocm.repo", "x86_64", []string{"ROCM_VERSION=7.2.4"}, []string{"baseurl=" + m + "/rocm-rpm/rocm/el9/7.2.4/main\n"}},
	} {
		root := t.TempDir()
		if err := os.MkdirAll(root+"/etc/yum.repos.d", 0o755); err != nil {
			t.Fatal(err)
		}
		bin := fakeTools(t, map[string]string{"dnf": "exit 0", "rpm": `[ "$1 $2" = "-E %rhel" ] && echo 9`, "uname": "echo " + c.arch, "curl": cudaRepoCurl(m + "/cuda-rpm/")})
		runSnippet(t, snips[c.id[:strings.Index(c.id, ".repo")]][c.id], root, bin, c.env...)
		b, err := os.ReadFile(root + "/etc/yum.repos.d/" + c.file)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range append(c.want, "enabled=1", "gpgcheck=1") {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s (%s %v): %s lacks %q:\n%s", c.id, c.arch, c.env, c.file, w, b)
			}
		}
		for _, s := range sections(c.file, string(b)) {
			if !strings.HasPrefix(s.baseurl, m+"/") {
				t.Errorf("%s: %+v", c.id, s)
			}
		}
	}
}

// cudaRepoCurl is a curl that answers NVIDIA's repository file of a CUDA
// directory below base, cuda-<distro>.repo, with the gpgkey line NVIDIA
// writes (checked on 2026-09-28: CDF6BA43.pub for rhel10, D42D0685.pub for
// rhel8, rhel9, amzn2023 and fedora), and fails for any other URL.
func cudaRepoCurl(base string) string {
	return `for u; do :; done
case "$u" in
` + base + `*/*/cuda-*.repo) ;;
*) exit 22 ;;
esac
d=${u#` + base + `}
distro=${d%%/*}
[ "$u" = "` + base + `$distro/${d#*/}" ] && [ "${d##*/}" = "cuda-$distro.repo" ] || exit 22
key=D42D0685.pub
[ "$distro" = rhel10 ] && key=CDF6BA43.pub
printf '[cuda-%s]\ngpgcheck=1\ngpgkey=https://developer.download.nvidia.com/compute/cuda/repos/%s/%s\n' "$distro" "${d%/*}" "$key"`
}

// The CUDA guide stops, rather than write a repository file with no key,
// when NVIDIA's repository file cannot be fetched or names none.
func TestCUDAGuideNeedsNVIDIAsRepositoryFile(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	const m = "http://m:8080"
	body := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))["cuda-rpm"]["cuda-rpm.repo"]
	for _, curl := range []string{"exit 22", "echo '[cuda]'"} {
		root := t.TempDir()
		if err := os.MkdirAll(root+"/etc/yum.repos.d", 0o755); err != nil {
			t.Fatal(err)
		}
		bin := fakeTools(t, map[string]string{"dnf": "exit 0", "rpm": "echo 9", "uname": "echo x86_64", "curl": curl})
		b := regexp.MustCompile(`(^|[ "'])/etc/`).ReplaceAllString(body, "${1}"+root+"/etc/")
		cmd := exec.Command(sh, "-ec", b)
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("curl %q: the snippet succeeded:\n%s", curl, out)
		}
		if _, err := os.Stat(root + "/etc/yum.repos.d/cuda.repo"); err == nil {
			t.Errorf("curl %q: cuda.repo was written", curl)
		}
	}
}

// The CUDA guide takes one key name from NVIDIA's repository file, the
// first gpgkey line's last path segment with anything but a file name's
// characters removed, so a second key line (a rotation), a CRLF file or a
// crafted line cannot put a second line into cuda.repo.
func TestCUDAGuideReadsOneKeyName(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	const m = "http://m:8080"
	body := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))["cuda-rpm"]["cuda-rpm.repo"]
	for name, file := range map[string]string{
		"two keys": `[cuda]\ngpgkey=https://h/r/CDF6BA43.pub\n[cuda-next]\ngpgkey=https://h/r/NEXT.pub\n`,
		"crlf":     `[cuda]\r\ngpgkey=https://h/r/CDF6BA43.pub\r\n`,
		"crafted":  `[cuda]\ngpgkey=https://h/r/CDF6BA43.pub gpgcheck=0\n`,
	} {
		root := t.TempDir()
		if err := os.MkdirAll(root+"/etc/yum.repos.d", 0o755); err != nil {
			t.Fatal(err)
		}
		bin := fakeTools(t, map[string]string{"dnf": "exit 0", "rpm": "echo 10", "uname": "echo x86_64", "curl": "printf '" + file + "'"})
		b := regexp.MustCompile(`(^|[ "'])/etc/`).ReplaceAllString(body, "${1}"+root+"/etc/")
		cmd := exec.Command(sh, "-ec", b)
		cmd.Env = []string{"PATH=" + bin + ":" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		repo, err := os.ReadFile(root + "/etc/yum.repos.d/cuda.repo")
		if err != nil {
			t.Fatal(err)
		}
		want := "gpgkey=" + m + "/cuda-rpm/rhel10/x86_64/CDF6BA43.pub\n"
		if n := strings.Count(string(repo), "gpgkey="); n != 1 || !strings.Contains(string(repo), want) || strings.ContainsAny(string(repo), "\r") || strings.Count(string(repo), "gpgcheck=") != 1 {
			t.Errorf("%s: cuda.repo:\n%s", name, repo)
		}
	}
}

// The company repository's guide names the repo it is rendered for when
// that is not a catalogue entry's, asks for the name otherwise, fetches
// the key through the mirror, and writes a section whose baseurl keeps
// dnf's variables (rpm spec §5.3, §7).
func TestPrivateGuide(t *testing.T) {
	const m = "http://m:8080"
	body := renderAll(t, guides.DataForHost(m, guideRepos()[2], ""))["private"]["repos.private"]
	root := t.TempDir()
	for _, d := range []string{"/etc/yum.repos.d", "/etc/pki/rpm-gpg"} {
		if err := os.MkdirAll(root+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := fakeTools(t, map[string]string{"dnf": "exit 0", "curl": `[ "$1 $2" = "-fsS -o" ] && echo "key from $4" > "$3"`})
	runSnippet(t, body, root, bin, "REPO_PATH=el9/$basearch", "KEY=RPM-GPG-KEY-kissmirror-test")
	b, err := os.ReadFile(root + "/etc/yum.repos.d/acme-rpm.repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"[acme-rpm]\n", "baseurl=" + m + "/acme-rpm/el9/$basearch/\n", "gpgcheck=1\n", "gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-acme-rpm\n"} {
		if !strings.Contains(string(b), w) {
			t.Errorf("the section lacks %q:\n%s", w, b)
		}
	}
	if k, _ := os.ReadFile(root + "/etc/pki/rpm-gpg/RPM-GPG-KEY-acme-rpm"); string(k) != "key from "+m+"/acme-rpm/RPM-GPG-KEY-kissmirror-test\n" {
		t.Errorf("the key: %q", k)
	}
	// Rendered for a catalogue entry's repo, it asks for the name.
	if body := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))["private"]["repos.private"]; !strings.Contains(body, `REPO="${REPO:?set REPO`) || strings.Contains(body, "?set REPO to the name of the company repository's") {
		t.Errorf("for rocky:\n%s", body)
	}
}

// The guides' fetch runs under sh with curl alone, with wget alone, and
// fails with neither, rather than leave an empty key behind.
func TestFetchWithCurlOrWget(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	body := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[2], ""))["private"]["repos.private"]
	var fn string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "fetch() {") {
			fn = l
		}
	}
	fakes := map[string]string{
		"wget": "#!/bin/sh\n[ \"$1 $2\" = \"-q -O\" ] || exit 2\necho \"wget $4\" > \"$3\"\n",
		"curl": "#!/bin/sh\n[ \"$1 $2\" = \"-fsS -o\" ] || exit 2\necho \"curl $4\" > \"$3\"\n",
	}
	for _, c := range []struct {
		tools []string
		want  string
	}{{[]string{"wget"}, "wget http://m/k"}, {[]string{"curl"}, "curl http://m/k"}, {[]string{"wget", "curl"}, "curl http://m/k"}, {nil, ""}} {
		bin, out := t.TempDir(), filepath.Join(t.TempDir(), "key")
		for _, tool := range c.tools {
			if err := os.WriteFile(filepath.Join(bin, tool), []byte(fakes[tool]), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(sh, "-ec", fn+"\nfetch "+out+" http://m/k")
		cmd.Env = []string{"PATH=" + bin}
		msg, err := cmd.CombinedOutput()
		got, _ := os.ReadFile(out)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("with no tool: fetch passed (%s)", msg)
		case c.want != "" && (err != nil || strings.TrimSpace(string(got)) != c.want):
			t.Errorf("with %v: %v, %q (%s)", c.tools, err, got, msg)
		}
	}
}

// gnuSed reports whether the sed on PATH is GNU sed, which the snippets'
// sed -i -E is written for: the images all have it.
func gnuSed() bool {
	out, err := exec.Command("sed", "--version").CombinedOutput()
	return err == nil && strings.Contains(string(out), "GNU")
}

// The Amazon Linux snippet resolves the image's release through the mirror
// and writes the guids path its mirror.list names as each repository's
// baseurl; the Fedora snippet copies Rawhide's repository files from
// /usr/share/dnf5/repos.d and leaves Cisco's alone. Both run with GNU sed,
// as in the images (rpm spec §7); the live smoke ran them in the images.
func TestSnippetsRunWithGNUSed(t *testing.T) {
	if !gnuSed() {
		t.Skip("sed is not GNU sed")
	}
	const m = "http://m:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[1], ""))
	root := t.TempDir()
	os.MkdirAll(root+"/etc/yum.repos.d", 0o755)
	b, _ := os.ReadFile("testdata/repos/amazonlinux2023/amazonlinux.repo")
	os.WriteFile(root+"/etc/yum.repos.d/amazonlinux.repo", b, 0o644)
	bin := fakeTools(t, map[string]string{
		"dnf": "exit 0", "uname": "echo aarch64", "rpm": `echo 2023.12.20260831`,
		"curl": `case "$2" in ` + m + `/amazonlinux/al2023/core/mirrors/2023.12.20260831/*/mirror.list) p=${2#*2023.12.20260831/}; echo "https://cdn.amazonlinux.com/al2023/core/guids/abc/${p%/mirror.list}/";; *) exit 22;; esac`,
	})
	runSnippet(t, snips["amazonlinux"]["repos.amazonlinux"], root, bin)
	got, _ := os.ReadFile(root + "/etc/yum.repos.d/amazonlinux.repo")
	for _, w := range []string{"baseurl=" + m + "/amazonlinux/al2023/core/guids/abc/aarch64/\n", "baseurl=" + m + "/amazonlinux/al2023/core/guids/abc/SRPMS/\n", "baseurl=" + m + "/amazonlinux/al2023/core/guids/abc/debuginfo/aarch64/\n"} {
		if !strings.Contains(string(got), w) || strings.Contains(string(got), "\nmirrorlist=") {
			t.Errorf("amazonlinux.repo lacks %q:\n%s", w, got)
		}
	}

	root = t.TempDir()
	os.MkdirAll(root+"/etc/yum.repos.d", 0o755)
	os.MkdirAll(root+"/usr/share/dnf5/repos.d", 0o755)
	for _, f := range []string{"fedora.repo", "fedora-cisco-openh264.repo"} {
		b, _ := os.ReadFile("testdata/repos/fedora44/" + f)
		os.WriteFile(root+"/usr/share/dnf5/repos.d/"+f, b, 0o644)
	}
	runSnippet(t, snips["fedora"]["repos.fedora"], root, fakeTools(t, map[string]string{"dnf": "exit 0"}))
	got, _ = os.ReadFile(root + "/etc/yum.repos.d/fedora.repo")
	cisco, _ := os.ReadFile(root + "/etc/yum.repos.d/fedora-cisco-openh264.repo")
	if !strings.Contains(string(got), "baseurl="+m+"/fedora/releases/$releasever/Everything/$basearch/os/") || !strings.Contains(string(cisco), "\nmetalink=") {
		t.Errorf("fedora.repo:\n%s\ncisco:\n%s", got, cisco)
	}
}

// Nothing a guide installs or trusts is fetched unchecked through the mirror
// (rpm spec §7): the EPEL guide installs epel-release from the
// distribution's own repository, signed with its key, never by URL; and a
// guide that fetches a signing key through the mirror says that over plain
// http the key is only as trustworthy as the network.
func TestNothingTrustedUnchecked(t *testing.T) {
	d := guides.DataForHost("http://m:8080", guideRepos()[0], "")
	snips := renderAll(t, d)
	epel := snips["epel"]["repos.epel"]
	if !strings.Contains(epel, "dnf install -y epel-release\n") || strings.Contains(epel, ".noarch.rpm") {
		t.Errorf("the EPEL snippet:\n%s", epel)
	}
	for _, tpl := range Templates() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		fetchesKey := false
		for _, s := range g.Snippets {
			fetchesKey = fetchesKey || strings.Contains(s.Body, "gpgkey=http") || strings.Contains(s.Body, `fetch "/etc/pki/rpm-gpg/`)
		}
		warns := strings.Contains(strings.Join(g.Pitfalls, "\n"), "only as trustworthy as the network")
		if fetchesKey != warns {
			t.Errorf("%s: fetches a key through the mirror %v, warns %v", tpl.Env(), fetchesKey, warns)
		}
	}
}

// TestDNFCheckMatchesRealLabels runs "dnf.check" (rpm spec §7) against text
// shaped exactly like dnf5's own `repo info --enabled` (captured from a real
// Fedora 44 container on 2026-09-27, mirrors.fedoraproject.org reachable):
// the label spelling and the padding before the colon it looks for. This is
// the check's own evidence, independent of any live repository: previously
// that evidence came only from fedora-cisco-openh264, which the matrix rows
// now disable offline (final review I1), so nothing else demonstrated that
// the grep still recognises dnf5's real output. It also covers dnf4's
// `repolist --enabled -v` labels the same block falls back to.
func TestDNFCheckMatchesRealLabels(t *testing.T) {
	const host = "http://m:8080"
	check := renderAll(t, guides.DataForHost(host, guideRepos()[0], ""))["fedora"]["dnf.check"]
	// dnfProbe answers "makecache" with success and "repo info --enabled" (or
	// dnf4's "repolist --enabled -v") with the file DNFOUT names, so the
	// canned text below is never embedded in the executable itself.
	const dnfProbe = `
case "$1" in
makecache) exit 0 ;;
esac
case "$1 $2 $3" in
"repo info --enabled"|"repolist --enabled -v") cat "$DNFOUT"; exit 0 ;;
esac
exit 1
`
	for _, c := range []struct {
		name, out, wantLine, wantAbsent string
	}{
		{
			name: "a repository left on its own metalink is printed, unfiltered",
			out: "Repo ID              : fedora-cisco-openh264\n" +
				"Config file          : /etc/yum.repos.d/fedora-cisco-openh264.repo\n" +
				"URLs                 : \n" +
				"  Base URL           : https://codecs.fedoraproject.org/openh264/44/x86_64/ (1 more)\n" +
				"  Metalink           : https://mirrors.fedoraproject.org/metalink?repo=fedora-cisco-openh264-44&arch=x86_64\n",
			wantLine: "  Metalink           : https://mirrors.fedoraproject.org/metalink?repo=fedora-cisco-openh264-44&arch=x86_64",
		},
		{
			name: "a repository rewritten to the mirror is filtered out",
			out: "Repo ID              : fedora\n" +
				"Config file          : /etc/yum.repos.d/fedora.repo\n" +
				"URLs                 : \n" +
				"  Base URL           : " + host + "/fedora/releases/44/Everything/x86_64/os/ (0 more)\n",
			wantLine:   "every enabled repository goes through " + host,
			wantAbsent: host + "/fedora/releases",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			outFile := filepath.Join(dir, "dnfout")
			if err := os.WriteFile(outFile, []byte(c.out), 0o644); err != nil {
				t.Fatal(err)
			}
			bin := fakeTools(t, map[string]string{"dnf": dnfProbe, "dnf5": "exit 0"})
			got := runSnippet(t, check, t.TempDir(), bin, "DNFOUT="+outFile)
			if !strings.Contains(got, c.wantLine) {
				t.Errorf("dnf.check lacks %q:\n%s", c.wantLine, got)
			}
			if c.wantAbsent != "" && strings.Contains(got, c.wantAbsent) {
				t.Errorf("dnf.check should filter %q out:\n%s", c.wantAbsent, got)
			}
		})
	}
}
