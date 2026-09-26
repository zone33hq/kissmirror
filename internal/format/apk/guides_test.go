package apk

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of apk spec §7: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"alpine":     {"repositories.alpine", "apk.check"},
	"dockerfile": {"dockerfile.alpine"},
	"wolfi":      {"repositories.wolfi"},
	"chainguard": {"repositories.chainguard", "dockerfile.chainguard"},
	"private":    {"repositories.private"},
}

func apkRepo(name, preset, url string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatAPK, Upstreams: []*config.Upstream{
		{Preset: preset, Name: name, URL: url},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: the
// three distributions' and a company's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		apkRepo("alpine", alpinePreset, "https://dl-cdn.alpinelinux.org/alpine/"),
		apkRepo("wolfi", wolfiPreset, "https://packages.wolfi.dev/os/"),
		apkRepo("acme-apk", "", "https://apk.corp/"),
		apkRepo("chainguard", chainguardPreset, "https://apk.cgr.dev/chainguard/"),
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
		reg.Add(config.FormatAPK, tpl)
	}
	if envs := reg.Envs(config.FormatAPK); strings.Join(envs, ",") != "alpine,dockerfile,wolfi,chainguard,private" {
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
				if g.Format != config.FormatAPK || g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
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
					for _, bad := range []string{"&amp;", "&#", "&lt;", "<no value>"} {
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
	if _, err := guideFor("alpine").Render(guides.Data{Host: "http://m"}); err == nil {
		t.Error("a guide rendered with no repo")
	}
}

// sedExprRE finds the expression of a rendered sed command: 's#…#…#' in a
// command, "s#…#…#" in a Dockerfile.
var sedExprRE = regexp.MustCompile(`sed [^'"]*(?:'s#([^#]*)#([^#]*)#'|"s#([^#]*)#([^#]*)#")`)

// applySed applies the sed -E expressions of a snippet to a file, line by
// line and first match per line, as busybox sed does. The expressions use
// nothing that POSIX extended expressions and Go's syntax spell
// differently but the back-references, and, in a Dockerfile, the shell's
// quoting, with $APK_MIRROR set to mirror.
func applySed(t *testing.T, snippet, file, mirror string) string {
	t.Helper()
	ms := sedExprRE.FindAllStringSubmatch(snippet, -1)
	if len(ms) == 0 {
		return file
	}
	var out []string
	for _, line := range strings.Split(file, "\n") {
		for _, m := range ms {
			from, to := m[1], m[2]
			if m[3] != "" {
				from = strings.ReplaceAll(m[3], `\$`, "$")
				to = strings.ReplaceAll(m[4], "${APK_MIRROR}", mirror)
			}
			re, err := regexp.Compile(from)
			if err != nil {
				t.Fatalf("%q: %v", from, err)
			}
			to = regexp.MustCompile(`\\(\d)`).ReplaceAllString(to, "$${$1}")
			if loc := re.FindStringIndex(line); loc != nil {
				line = line[:loc[0]] + re.ReplaceAllString(line[loc[0]:loc[1]], to) + line[loc[1]:]
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// The rewrites turn the repositories file each image ships into the mirror's
// URLs, and leave any other line alone (apk spec §7): Alpine's, whatever
// the branch and whether it names dl-cdn.alpinelinux.org or, as alpine:edge
// does, cdn.alpinelinux.org; Wolfi's packages.wolfi.dev; and Chainguard's
// apk.cgr.dev/chainguard, which wolfi-base names and the Wolfi rewrite
// leaves alone.
func TestSedRewritesTheRepositoriesFile(t *testing.T) {
	const m = "http://mirror.example:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	alpine := "https://dl-cdn.alpinelinux.org/alpine/v3.22/main\nhttps://dl-cdn.alpinelinux.org/alpine/v3.22/community\n" +
		"http://dl-cdn.alpinelinux.org/alpine/edge/testing\n@corp https://apk.corp/v3.22/acme\nhttps://dl-cdn.alpinelinux.org/alpine-extra/x\n" +
		"https://cdn.alpinelinux.org/edge/main\nhttps://cdn.alpinelinux.org/alpine/edge/community\n"
	alpineWant := m + "/alpine/v3.22/main\n" + m + "/alpine/v3.22/community\n" + m + "/alpine/edge/testing\n@corp https://apk.corp/v3.22/acme\nhttps://dl-cdn.alpinelinux.org/alpine-extra/x\n" +
		m + "/alpine/edge/main\n" + m + "/alpine/edge/community\n"
	wolfi := "https://apk.cgr.dev/chainguard\nhttps://packages.wolfi.dev/os\n@x https://packages.wolfi.dev/os/ \nhttps://packages.wolfi.dev/osx\n"
	wolfiWant := "https://apk.cgr.dev/chainguard\n" + m + "/wolfi\n@x " + m + "/wolfi \nhttps://packages.wolfi.dev/osx\n"
	cgWant := m + "/chainguard\nhttps://packages.wolfi.dev/os\n@x https://packages.wolfi.dev/os/ \nhttps://packages.wolfi.dev/osx\n"
	cg := "https://apk.cgr.dev/chainguard/\nhttps://apk.cgr.dev/chainguard-private\n"
	cgWant2 := m + "/chainguard\nhttps://apk.cgr.dev/chainguard-private\n"
	for _, c := range []struct{ env, id, file, want string }{
		{"alpine", "repositories.alpine", alpine, alpineWant},
		{"dockerfile", "dockerfile.alpine", alpine, alpineWant},
		{"wolfi", "repositories.wolfi", wolfi, wolfiWant},
		{"chainguard", "repositories.chainguard", wolfi, cgWant},
		{"chainguard", "dockerfile.chainguard", wolfi, cgWant},
		{"chainguard", "repositories.chainguard", cg, cgWant2},
	} {
		body := snips[c.env][c.id]
		if got := applySed(t, body, c.file, m); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.id, got, c.want)
		}
		if !strings.Contains(body, "/etc/apk/repositories") {
			t.Errorf("%s does not edit /etc/apk/repositories:\n%s", c.id, body)
		}
	}
	// The spec's rewrite, word for word: the Dockerfile's sed turns
	// https://dl-cdn.alpinelinux.org/alpine into ${APK_MIRROR}/alpine.
	if got := applySed(t, snips["dockerfile"]["dockerfile.alpine"], "https://dl-cdn.alpinelinux.org/alpine", m); got != m+"/alpine" {
		t.Errorf("the bare URL: %s", got)
	}
}

// The Dockerfile snippets take the mirror as a build argument that defaults
// to it, run the sed, the install and the restore in one RUN, and put the
// original repositories file back (apk spec §7).
func TestDockerfileSnippets(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[0], ""))
	for _, c := range []struct{ env, id, from string }{
		{"dockerfile", "dockerfile.alpine", "FROM alpine:"},
		{"chainguard", "dockerfile.chainguard", "FROM cgr.dev/chainguard/wolfi-base"},
	} {
		id, from, body := c.id, c.from, snips[c.env][c.id]
		for _, w := range []string{from, "ARG APK_MIRROR=http://m:8080", `[ -z "$APK_MIRROR" ] || sed -i.kissmirror.bak -E`,
			"apk add --no-cache $PACKAGES", "mv /etc/apk/repositories.kissmirror.bak /etc/apk/repositories"} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", id, w, body)
			}
		}
		if n := strings.Count(body, "RUN "); n != 1 {
			t.Errorf("%s: %d RUN steps", id, n)
		}
	}
}

// listing is the Lookup of a configuration that lists the named apk repos.
func listing(names ...string) func(string) *config.Repo {
	return func(name string) *config.Repo {
		if slices.Contains(names, name) {
			return apkRepo(name, "", "http://x/")
		}
		return nil
	}
}

// A distribution's repo exists only when listed (defaults spec §8): a guide
// rewrites a repositories file to it only then, and otherwise carries a
// comment naming the repo to list, and runs no sed at all rather than one
// with nothing to rewrite. The prose promises the mirror only for what is
// listed.
func TestGuidesOnlyNameListedRepos(t *testing.T) {
	const m = "http://mirror.example:8080"
	for _, c := range []struct {
		name   string
		repo   *config.Repo
		listed []string
		// unlisted are the distributions whose snippets must carry the
		// note and no sed.
		unlisted []string
	}{
		{"alpine alone", guideRepos()[0], []string{"alpine"}, []string{"wolfi", "chainguard"}},
		{"wolfi alone", guideRepos()[1], []string{"wolfi"}, []string{"alpine", "chainguard"}},
		{"chainguard alone", guideRepos()[3], []string{"chainguard"}, []string{"alpine", "wolfi"}},
		{"a company's alone", guideRepos()[2], []string{"acme-apk"}, []string{"alpine", "wolfi", "chainguard"}},
		{"all", guideRepos()[2], []string{"acme-apk", "alpine", "wolfi", "chainguard"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := guides.DataForHost(m, c.repo, "")
			d.Lookup = listing(c.listed...)
			snips := renderAll(t, d)
			for distro, ids := range map[string][][2]string{
				"alpine":     {{"alpine", "repositories.alpine"}, {"dockerfile", "dockerfile.alpine"}},
				"wolfi":      {{"wolfi", "repositories.wolfi"}},
				"chainguard": {{"chainguard", "repositories.chainguard"}, {"chainguard", "dockerfile.chainguard"}},
			} {
				missing := slices.Contains(c.unlisted, distro)
				for _, id := range ids {
					body := snips[id[0]][id[1]]
					note := "# " + strings.ToUpper(distro[:1]) + distro[1:]
					hasNote := strings.Contains(body, note) && strings.Contains(body, "add "+distro+": under repos:")
					if hasNote != missing || strings.Contains(body, "sed -i") == missing {
						t.Errorf("%s: note %v, sed %v, want the note %v:\n%s", id[1], hasNote, strings.Contains(body, "sed -i"), missing, body)
					}
					if missing && strings.Contains(body, m+"/"+distro) {
						t.Errorf("%s names %s, which is not listed:\n%s", id[1], distro, body)
					}
				}
				for _, env := range []string{distro} {
					g, err := guideFor(env).Render(d)
					if err != nil {
						t.Fatal(err)
					}
					prose := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
					through := regexp.MustCompile(`(through |` + regexp.QuoteMeta(m) + `/)` + distro + `([^-\w]|$)`)
					if missing && through.MatchString(prose) {
						t.Errorf("the %s guide sends traffic through %s, which is not listed:\n%s", env, distro, prose)
					}
				}
			}
		})
	}
}

// A configuration that lists every distribution renders the guides exactly
// as one rendered without a configuration.
func TestGuidesWithEveryRepoListed(t *testing.T) {
	for _, repo := range guideRepos() {
		d := guides.DataForHost("http://m:8080", repo, "")
		without := renderAll(t, d)
		d.Lookup = listing("alpine", "wolfi", "chainguard", "acme-apk")
		for env, snips := range renderAll(t, d) {
			for id, body := range snips {
				if body != without[env][id] {
					t.Errorf("%s/%s for %s differs:\n%s\nwant\n%s", env, id, repo.Name, body, without[env][id])
				}
			}
		}
	}
}

// A repo of a distribution's preset under another name is the one its
// guides rewrite to; the other distribution keeps the catalogue's name.
func TestDistributionRepoNames(t *testing.T) {
	d := guides.DataForHost("http://m:8080", apkRepo("mirror-alpine", alpinePreset, "https://dl-cdn.alpinelinux.org/alpine/"), "")
	snips := renderAll(t, d)
	if !strings.Contains(snips["alpine"]["repositories.alpine"], "http://m:8080/mirror-alpine") ||
		!strings.Contains(snips["dockerfile"]["dockerfile.alpine"], "${APK_MIRROR}/mirror-alpine") ||
		!strings.Contains(snips["wolfi"]["repositories.wolfi"], "http://m:8080/wolfi") {
		t.Errorf("names:\n%s\n%s\n%s", snips["alpine"]["repositories.alpine"], snips["dockerfile"]["dockerfile.alpine"], snips["wolfi"]["repositories.wolfi"])
	}
}

// The company repository's guide names the repo it is rendered for when
// that is not a distribution's, and asks for the name otherwise, rather
// than make one up (apk spec §5.3).
func TestPrivateGuide(t *testing.T) {
	for _, c := range []struct {
		repo *config.Repo
		want string
	}{
		{guideRepos()[2], `REPO="${REPO:-acme-apk}"`},
		{guideRepos()[0], `REPO="${REPO:?set REPO to the name`},
	} {
		body := renderAll(t, guides.DataForHost("http://m:8080", c.repo, ""))["private"]["repositories.private"]
		// REPO_PATH may be empty: melange writes <arch>/ at the root.
		if !strings.Contains(body, c.want) || !strings.Contains(body, "/etc/apk/keys/") || !strings.Contains(body, ">> /etc/apk/repositories") ||
			!strings.Contains(body, `REPO_PATH="${REPO_PATH-}"`) || !strings.Contains(body, `LINE="http://m:8080/$REPO${REPO_PATH:+/$REPO_PATH}"`) {
			t.Errorf("%s:\n%s", c.repo.Name, body)
		}
	}
}

// Every guide's pitfalls say what §7 lists: apk add --no-cache still
// fetches the index through the mirror; an index fetched elsewhere gets the
// packages proxied; http works; the mirror's URL stays in a layer unless
// the restore runs.
func TestPitfallsCoverSpec7(t *testing.T) {
	for _, host := range []string{"http://m:8080", "https://m"} {
		for _, tpl := range Templates() {
			g, err := tpl.Render(guides.DataForHost(host, guideRepos()[0], ""))
			if err != nil {
				t.Fatal(err)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, w := range []string{"`apk add --no-cache` still fetches the index through the mirror", "proxied, not cached", "http", "into that image layer"} {
				if !strings.Contains(p, w) {
					t.Errorf("%s (%s): the pitfalls lack %q:\n%s", tpl.Env(), host, w, p)
				}
			}
		}
	}
}

// wolfi-base carries Chainguard's keys and no wget or curl, so the
// chainguard guide fetches no key; the Wolfi guide still fetches Wolfi's,
// through the mirror, for an image that lacks it (apk spec §7), and the
// company repository's guide fetches its key: both with wget or curl,
// whichever the image has, and their pitfalls say how a Dockerfile fetches
// it on an image with neither.
func TestKeyFetch(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[2], ""))
	for _, c := range []struct{ env, id, fetch, add string }{
		{"wolfi", "repositories.wolfi", "[ -s /etc/apk/keys/wolfi-signing.rsa.pub ] || fetch /etc/apk/keys/wolfi-signing.rsa.pub http://m:8080/wolfi/wolfi-signing.rsa.pub", "`ADD http://m:8080/wolfi/wolfi-signing.rsa.pub /etc/apk/keys/`"},
		{"private", "repositories.private", `fetch "/etc/apk/keys/$(basename "$KEY")" "http://m:8080/$REPO/$KEY"`, "`ADD http://m:8080/acme-apk/<key> /etc/apk/keys/`"},
	} {
		body := snips[c.env][c.id]
		if !strings.Contains(body, c.fetch) || strings.Count(body, "\nfetch() {") != 1 || strings.Contains(body, "wget -q -O /etc") {
			t.Errorf("%s does not fetch the key with wget or curl:\n%s", c.id, body)
		}
		g, err := guideFor(c.env).Render(guides.DataForHost("http://m:8080", guideRepos()[2], ""))
		if err != nil {
			t.Fatal(err)
		}
		if p := strings.Join(g.Pitfalls, "\n"); !strings.Contains(p, c.add) || !strings.Contains(p, "wget or curl") {
			t.Errorf("%s: the pitfalls do not say how to fetch the key with neither:\n%s", c.env, p)
		}
	}
	for _, id := range []string{"repositories.chainguard", "dockerfile.chainguard"} {
		if body := snips["chainguard"][id]; strings.Contains(body, "wget") || strings.Contains(body, "curl -") || strings.Contains(body, "/etc/apk/keys/") {
			t.Errorf("%s fetches a key:\n%s", id, body)
		}
	}
}

// The guides' fetch runs under sh with wget alone, as Alpine's busybox has
// it, with curl alone, and fails with neither, as on wolfi-base, rather
// than leave an empty key behind.
func TestFetchWithWgetOrCurl(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	body := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[0], ""))["wolfi"]["repositories.wolfi"]
	var fn string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "fetch() {") {
			fn = l
		}
	}
	if fn == "" {
		t.Fatalf("no fetch function:\n%s", body)
	}
	// Fake tools that write what they were asked for.
	fakes := map[string]string{
		"wget": "#!/bin/sh\n[ \"$1 $2\" = \"-q -O\" ] || exit 2\necho \"wget $4\" > \"$3\"\n",
		"curl": "#!/bin/sh\n[ \"$1 $2\" = \"-fsS -o\" ] || exit 2\necho \"curl $4\" > \"$3\"\n",
	}
	for _, c := range []struct {
		tools []string
		want  string
	}{{[]string{"wget"}, "wget http://m/k"}, {[]string{"curl"}, "curl http://m/k"}, {[]string{"wget", "curl"}, "wget http://m/k"}, {nil, ""}} {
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
