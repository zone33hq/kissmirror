//go:build e2e

package e2e

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"text/template"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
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

	// The oci rows' images, as their registry names them: <family>/app,
	// <family>/base, the one-segment <family> and docker/<family>, with
	// the latter's index digest; the digest app:latest has when the row
	// starts and the one a moved tag points at; the host's own platform and
	// the other one of the two every image carries.
	Image, BaseImage, SingleImage   string
	NamespaceImage, NamespaceDigest string
	IndexDigest, MovedDigest        string
	Platform, OtherPlatform         string
	// PortHostPort is the docker repo's own listener (OCI spec §4.4) as
	// the container reaches it, host:port.
	PortHostPort string
	// Push is where a row of a hosted oci repo names its images, as the
	// repo's guides write it (hosted_oci_test.go).
	Push string

	// The npm rows' registry, the repo's URL with its slash as the guides
	// write it, and the row's packages (npm spec §9.2): the app, the
	// library it depends on, the core and the scoped util below that, the
	// app's newest version, and the project a row installs them into.
	Registry                         string
	NPMApp, NPMLib, NPMCore, NPMUtil string
	NPMAppVersion                    string
	PackageJSON, Lockfile            string

	// The apt rows': the fixture archive's public key, ASCII-armored (a
	// build row puts it in its context), where the prelude of a run row
	// puts it, and the row's repo as a client names it.
	APTKey, APTKeyFile, Mirror string

	// The apk rows': the fixture's public key, PEM (a build row puts it in
	// its context), and where the prelude of a run row puts it; Mirror is
	// the row's repo as for an apt row.
	APKKey, APKKeyFile string

	// The rpm rows': the fixture's public key, ASCII-armored (a build row
	// puts it in its context), and where the prelude of a run row puts it;
	// Mirror is the row's repo as for an apt row.
	RPMKey, RPMKeyFile string

	// The maven rows': the groups of the row's family on the maven fixture
	// (fixture.MavenGroup and its Google and company counterparts), and
	// the project's directory in a run row's container; Mirror is the row's
	// repo, as for an apt row.
	MavenGroup, MavenGoogleGroup, MavenCompanyGroup string
	MavenProject                                    string

	// The hf rows': the repositories of the row's family on the fixture
	// Hub (fixture.HFFamily), and the row's repo as a client names it in
	// HF_ENDPOINT, as Mirror.
	HF fixture.HFNames

	// The tunnel rows' (tunnel_test.go): the proxy URL the guides name, the
	// fixture origin as the repo lists it, the PEM of the origin's test CA,
	// and that of the TLS tunnel listener's CA, "" on the plain listener.
	TunnelURL, OriginHost, OriginCA, TunnelCA string
	// PebbleHost is the acme rows' directory as the acme repo lists it,
	// pebble.tunnel.test and its port; PebbleAddr the address and port it
	// is really on, which a no_route row proves it cannot reach.
	PebbleHost, PebbleAddr string

	// Token is the secret of a row with `auth:` (auth spec §12.1), "" for
	// the others: what a build row's secret file holds.
	Token string
}

func (in *instance) varsFor(r *Row) vars {
	host, _ := in.hostFor(r)
	hostPort := strings.TrimPrefix(strings.TrimPrefix(host, "http://"), "https://")
	app, lib, core := r.Family+"-app", r.Family+"-lib", r.Family+"-core"
	hostname, _, _ := net.SplitHostPort(hostPort)
	if r.Format == "tunnel" {
		// A tunnel instance has none of the mirror fixtures.
		v := vars{Host: host, HostPort: hostPort, Hostname: hostname, Family: r.Family, Work: workDir, Token: in.secretFor(r)}
		v.tunnelVars(in, host)
		return v
	}
	v := vars{
		Host: host, HostPort: hostPort, Hostname: hostname,
		Index:    in.host + "/pypi/simple/",
		RawBase:  in.host + "/raw",
		Example:  fixture.RawExamplePath,
		Large:    fixture.RawLargePath,
		LargeLen: len(in.public.Blob(fixture.RawLargePath)),
		Family:   r.Family,
		App:      app, Lib: lib, Core: core,
		AppMod: mod(app), LibMod: mod(lib), CoreMod: mod(core),
		Work:  workDir,
		Token: in.secretFor(r),
	}
	if r.hostedNPM() {
		v.hostedNPMVars(r, host)
		return v
	}
	if r.Format == "npm" {
		reg, n := in.npmFor(r), npmNames(r)
		v.Registry = host + "/npm/"
		v.NPMApp, v.NPMLib, v.NPMCore, v.NPMUtil = n.App, n.Lib, n.Core, n.Util
		v.NPMAppVersion = reg.Package(n.App).Latest().Version
		v.PackageJSON, v.Lockfile = reg.PackageJSON(r.Family), reg.Lockfile(r.Family)
		return v
	}
	if r.Format == "apt" {
		v.APTKey, v.APTKeyFile, v.Mirror = string(fixture.APTKey()), aptKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "apk" {
		v.APKKey, v.APKKeyFile, v.Mirror = string(fixture.APKKey()), apkKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "rpm" {
		v.RPMKey, v.RPMKeyFile, v.Mirror = string(fixture.RPMKey()), rpmKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "maven" {
		v.MavenGroup, v.MavenGoogleGroup = fixture.MavenGroup(r.Family), fixture.MavenGoogleGroup(r.Family)
		v.MavenCompanyGroup, v.MavenProject, v.Mirror = fixture.MavenCompanyGroup(r.Family), mavenProjectDir, host+"/"+r.Repo
		return v
	}
	if r.Format == "hf" {
		v.HF, v.Mirror = fixture.HFFamily(r.Family), host+"/"+r.Repo
		return v
	}
	if r.Format == "oci" {
		reg := in.registries[r.Registry]
		v.Image, v.BaseImage, v.SingleImage = fixture.AppName(r.Family), fixture.BaseName(r.Family), r.Family
		v.NamespaceImage = fixture.DockerNamespaceName(r.Family)
		v.NamespaceDigest = reg.Image(v.NamespaceImage, "latest").Index.Digest
		v.IndexDigest = reg.Image(v.Image, "latest").Index.Digest
		if r.MoveTag != nil {
			v.MovedDigest = reg.Image(r.Family+"/"+r.MoveTag.Image, r.MoveTag.To).Index.Digest
		}
		v.Platform, v.OtherPlatform = nativePlatform(), otherPlatform()
		v.PortHostPort = net.JoinHostPort(hostname, in.repoPort)
		v.hostedOCIVars(in, r)
		return v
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
	host, _ := in.hostFor(r)
	out := map[string]guides.Snippet{}
	for _, s := range r.Snippets {
		env, id := r.snippetEnv(s)
		snip, err := in.reg.Snippet(env, id, in.dataFor(r, host, in.repoFor(t, r, s)))
		if err != nil {
			t.Fatalf("snippet %s/%s: %v", env, id, err)
		}
		out[s] = snip
	}
	return out
}

// dataFor is what a row's guides are rendered with: the instance as the
// container reaches it and, for a row with `auth:`, its token, as the token
// creation page renders the "with a token" snippets (auth spec §11). The
// anonymous snippets never read it.
func (in *instance) dataFor(r *Row, host string, repo *config.Repo) guides.Data {
	d := guides.DataForHost(host, repo, "docker")
	d.Token = in.secretFor(r)
	if repo.Format == config.FormatTunnel {
		// What DataForConfig adds, which the tunnel guides need alone.
		d.TunnelURL = guides.TunnelURL(host, in.cfg)
	}
	return d
}

// repoFor is the repo a snippet of a row is rendered for: the one of its
// format, for an oci row the one it names, for an apt row its own, for a raw
// row the hosted repo it names.
func (in *instance) repoFor(t *testing.T, r *Row, snippet string) *config.Repo {
	t.Helper()
	repo := in.repo[r.Format]
	switch r.Format {
	case "oci":
		repo = in.byName[r.snippetRepo(snippet)]
	case "apt":
		repo = in.byName[r.Repo]
	case "apk":
		repo = in.byName[r.Repo]
	case "rpm":
		repo = in.byName[r.snippetRepo(snippet)]
	case "maven":
		repo = in.byName[r.Repo]
	case "hf":
		repo = in.byName[r.Repo]
	case "tunnel":
		if r.Repo != "" {
			repo = in.byName[r.Repo]
		}
	case "raw":
		if r.Repo != "" {
			repo = in.byName[r.Repo]
		}
	case "pypi":
		if r.hostedPyPI() {
			repo = in.byName[r.Repo]
		}
	case "npm":
		if r.hostedNPM() {
			repo = in.byName[r.Repo]
		}
	}
	if repo == nil {
		t.Fatalf("row %s: no repo for snippet %q in the configuration", r.ID, snippet)
	}
	return repo
}

// checkBlock is the guide's "how to check that traffic goes through
// KissMirror" (§11.7). The raw guides write it as shell, so a row can run it.
func (in *instance) checkBlock(t *testing.T, r *Row) string {
	t.Helper()
	host, _ := in.hostFor(r)
	g, err := in.reg.Render(r.Format, r.GuideEnv, in.dataFor(r, host, in.repoFor(t, r, "")))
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
	for _, s := range r.Snippets {
		heredoc(&b, workDir+"/snippets/"+snippetFile(r, s), snips[s].Body+"\n")
	}
	if r.Check {
		heredoc(&b, workDir+"/snippets/check.sh", in.checkBlock(t, r)+"\n")
	}
	if r.hostedPyPI() {
		hostedPyPIPrelude(&b)
	} else if r.Format == "pypi" {
		heredoc(&b, workDir+"/requirements.txt", v.App+"\n")
		heredoc(&b, workDir+"/requirements-hashes.txt", in.hashedRequirements(t, r, v))
	}
	if r.Format == "npm" && !r.hostedNPM() {
		heredoc(&b, workDir+"/package.json", v.PackageJSON)
		if r.Lockfile {
			heredoc(&b, workDir+"/package-lock.json", v.Lockfile)
		}
	}
	if r.Format == "apt" {
		aptPrelude(&b)
	}
	if r.Format == "apk" {
		apkPrelude(&b)
	}
	if r.Format == "rpm" {
		rpmPrelude(&b)
	}
	if r.Format == "maven" {
		mavenPrelude(t, &b, r, v)
	}
	for s, where := range r.Place {
		if _, ok := snips[s]; !ok {
			t.Fatalf("row %s places snippet %q, which it does not run", r.ID, s)
		}
		fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\"\ncp %s/snippets/%s %s\n", where, workDir, snippetFile(r, s), where)
	}
	if r.Setup != "" {
		b.WriteString(render(t, r.ID+".setup", r.Setup, v) + "\n")
	}
	return b.String()
}

// snippetFile is the name a snippet's body is written under in the
// container: its identifier, without the environment a row may prefix it
// with.
func snippetFile(r *Row, s string) string {
	_, id := r.snippetEnv(s)
	return id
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
