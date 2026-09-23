//go:build e2e

package e2e

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// workDir is where a row's snippets, its requirements files and its downloads
// live inside the container. It is under /tmp because several of the images
// run as a user who owns nothing else.
const workDir = "/tmp/km"

// vars is what a row's script and build arguments are rendered with: the
// instance as the container sees it, and the row's own projects.
type vars struct {
	Host     string // scheme://host:port
	HostPort string // host:port
	Hostname string // host, without the port: what pip trusts
	Index    string // the pypi index-url
	RawBase  string // scheme://host:port/raw
	Example  string // the path every raw guide downloads
	Large    string // the raw path with a few megabytes behind it
	LargeLen int

	Family                  string
	App, Lib, Core          string
	AppMod, LibMod, CoreMod string
	AppVersion              string
	Work                    string
}

func (in *instance) varsFor(r *Row) vars {
	hostPort := strings.TrimPrefix(in.host, "http://")
	app, lib, core := r.Family+"-app", r.Family+"-lib", r.Family+"-core"
	hostname, _, _ := net.SplitHostPort(hostPort)
	v := vars{
		Host: in.host, HostPort: hostPort, Hostname: hostname,
		Index:    in.host + "/pypi/simple/",
		RawBase:  in.host + "/raw",
		Example:  fixture.RawExamplePath,
		Large:    fixture.RawLargePath,
		LargeLen: len(in.public.Blob(fixture.RawLargePath)),
		Family:   r.Family,
		App:      app, Lib: lib, Core: core,
		AppMod: mod(app), LibMod: mod(lib), CoreMod: mod(core),
		Work: workDir,
	}
	if p := in.fixtureFor(r).Project(app); p != nil {
		v.AppVersion = p.Dists[len(p.Dists)-1].Version
	}
	return v
}

func mod(project string) string { return strings.ReplaceAll(project, "-", "_") }

// render is how a row's own text reaches the container: the same templating
// the guides use, with the instance's values.
func render(t *testing.T, what, body string, v vars) string {
	t.Helper()
	tmpl, err := template.New(what).Option("missingkey=error").Parse(body)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, v); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return b.String()
}

// snippets renders the row's snippets exactly as the instance publishes them
// (spec §2: what is documented is what is tested).
func (in *instance) snippets(t *testing.T, r *Row) map[string]guides.Snippet {
	t.Helper()
	repo := in.repo[r.Format]
	if repo == nil {
		t.Fatalf("no repo of format %q in the configuration", r.Format)
	}
	d := guides.DataForHost(in.host, repo)
	out := map[string]guides.Snippet{}
	for _, id := range r.Snippets {
		s, err := in.reg.Snippet(r.GuideEnv, id, d)
		if err != nil {
			t.Fatalf("snippet %s/%s: %v", r.GuideEnv, id, err)
		}
		out[id] = s
	}
	return out
}

// checkBlock is the guide's "how to check that traffic goes through
// KissMirror" (§11.7). The raw guides write it as shell, so a row can run it.
func (in *instance) checkBlock(t *testing.T, r *Row) string {
	t.Helper()
	g, err := in.reg.Render(r.Format, r.GuideEnv, guides.DataForHost(in.host, in.repo[r.Format]))
	if err != nil {
		t.Fatalf("guide %s/%s: %v", r.Format, r.GuideEnv, err)
	}
	return g.Check
}

// prelude writes into the container everything the row's script expects: the
// snippet bodies under their identifiers, a requirements file, and the
// hash-pinned requirements of the --require-hashes case. Snippets go in
// through a quoted here-document, so the shell never expands a $ that belongs
// to the snippet.
func (in *instance) prelude(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "mkdir -p %s/snippets\ncd %s\n", workDir, workDir)
	for _, id := range r.Snippets {
		heredoc(&b, workDir+"/snippets/"+id, snips[id].Body+"\n")
	}
	if r.Check {
		heredoc(&b, workDir+"/snippets/check.sh", in.checkBlock(t, r)+"\n")
	}
	if r.Format == "pypi" {
		heredoc(&b, workDir+"/requirements.txt", v.App+"\n")
		heredoc(&b, workDir+"/requirements-hashes.txt", in.hashedRequirements(t, r, v))
	}
	for id, where := range r.Place {
		if _, ok := snips[id]; !ok {
			t.Fatalf("row %s places snippet %q, which it does not run", r.ID, id)
		}
		fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\"\ncp %s/snippets/%s %s\n", where, workDir, id, where)
	}
	if r.Setup != "" {
		b.WriteString(render(t, r.ID+".setup", r.Setup, v) + "\n")
	}
	return b.String()
}

// hashedRequirements pins every project of the row's family to a version and
// a sha256, which is what `pip install --require-hashes` demands: the whole
// graph, transitively, or it refuses to install anything.
func (in *instance) hashedRequirements(t *testing.T, r *Row, v vars) string {
	t.Helper()
	u := in.fixtureFor(r)
	var b strings.Builder
	for _, name := range []string{v.App, v.Lib, v.Core} {
		p := u.Project(name)
		if p == nil {
			t.Fatalf("the fixture has no project %q", name)
		}
		d := p.Dists[len(p.Dists)-1]
		fmt.Fprintf(&b, "%s==%s \\\n    --hash=sha256:%s\n", d.Project, d.Version, d.SHA256)
	}
	return b.String()
}

// heredoc writes a file whose content is taken literally.
func heredoc(b *strings.Builder, path, body string) {
	fmt.Fprintf(b, "cat > %s <<'KM_EOF_%d'\n%sKM_EOF_%d\n", path, len(body), body, len(body))
}

// projects are the fixture paths a row's assertions are counted over: its own
// three projects and nothing else, so that rows can run in parallel.
func (v vars) pagePaths() []string {
	return []string{fixture.PagePath(v.App), fixture.PagePath(v.Lib), fixture.PagePath(v.Core)}
}

func (v vars) packagePrefixes() []string {
	return []string{fixture.PackagePrefix(v.App), fixture.PackagePrefix(v.Lib), fixture.PackagePrefix(v.Core)}
}

func (v vars) wheels(c fixture.Counts) int {
	return c.Matching(func(p string) bool {
		return v.underPackages(p) && !strings.HasSuffix(p, ".metadata")
	})
}

func (v vars) metadata(c fixture.Counts) int {
	return c.Matching(func(p string) bool {
		return v.underPackages(p) && strings.HasSuffix(p, ".metadata")
	})
}

func (v vars) pages(c fixture.Counts) int {
	n := 0
	for _, p := range v.pagePaths() {
		n += c[p]
	}
	return n
}

func (v vars) underPackages(p string) bool {
	for _, prefix := range v.packagePrefixes() {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// assertFixture checks what the client made KissMirror ask the upstream: a
// cold install downloads, a warm one does not (acceptance criterion 1), and
// PEP 658 metadata is used where it is advertised.
func assertFixture(t *testing.T, r *Row, v vars, first, last, total fixture.Counts) {
	t.Helper()
	f := r.Assert.Fixture
	if n := v.wheels(first); n < f.WheelsFirstMin {
		t.Errorf("the first run made the fixture serve %d distribution files, want at least %d (%v)",
			n, f.WheelsFirstMin, first.Paths())
	}
	if f.WheelsLast != nil {
		if n := v.wheels(last); n != *f.WheelsLast {
			t.Errorf("the last run made the fixture serve %d distribution files, want %d (%v)",
				n, *f.WheelsLast, last.Paths())
		}
	}
	if n := v.metadata(total); n < f.MetadataMin {
		t.Errorf("the fixture served %d PEP 658 .metadata documents, want at least %d (%v)",
			n, f.MetadataMin, total.Paths())
	}
	if n := v.pages(total); n < f.PagesMin {
		t.Errorf("the fixture served %d project pages, want at least %d (%v)", n, f.PagesMin, total.Paths())
	}
}
