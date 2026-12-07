//go:build e2e

// Package e2e is the offline end-to-end suite of spec §13.1: the real binary,
// a fixture upstream that never reaches the network, and one container per
// row of test/e2e/matrix.yaml running the integration guides' own snippets,
// rendered for this instance exactly as a user reads them (spec §2).
//
// It is skipped when docker is absent, unless KISSMIRROR_E2E_REQUIRE=1 says
// that a machine without docker is a failure. KISSMIRROR_E2E_TIER=quick runs
// the pull-request subset (`make e2e-quick`), KISSMIRROR_E2E_TIER=edge the
// rows of distributions' development releases alone (`make e2e-edge`),
// which the other tiers skip: they are nightly and never blocking.
// KISSMIRROR_E2E_EDGE=1 adds the edge column of npm spec §9.2 (a client's
// nightly build), which is skipped otherwise. KISSMIRROR_E2E_UPGRADE=1 has
// the open instance's data directory made by the binary of the step before
// the auth step first (auth spec acceptance criterion 1): the anonymous rows
// then run against an upgraded instance.
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format/apk"
	"github.com/zone33hq/kissmirror/internal/format/apt"
	"github.com/zone33hq/kissmirror/internal/format/hf"
	"github.com/zone33hq/kissmirror/internal/format/maven"
	"github.com/zone33hq/kissmirror/internal/format/npm"
	"github.com/zone33hq/kissmirror/internal/format/oci"
	"github.com/zone33hq/kissmirror/internal/format/pypi"
	"github.com/zone33hq/kissmirror/internal/format/raw"
	"github.com/zone33hq/kissmirror/internal/format/rpm"
	"github.com/zone33hq/kissmirror/internal/format/tunnel"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

func matrixPath(t *testing.T) string { return filepath.Join(repoRoot(t), "test", "e2e", "matrix.yaml") }

// TestMatrixRunsEverySnippet is the rule of spec §13.1: a guide snippet that
// no row runs is documentation nothing tests, which §2 refuses to ship. It
// needs neither docker nor a running instance, so a machine without docker
// still catches a guide that grew a snippet.
func TestMatrixRunsEverySnippet(t *testing.T) {
	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	run := map[string]bool{}
	for _, r := range m.Rows {
		for _, s := range r.Snippets {
			env, id := r.snippetEnv(s)
			run[r.Format+"/"+env+"/"+id] = true
		}
	}
	reg, repos := referenceRegistry()
	hosted := referenceHosted()
	for format, repo := range repos {
		for _, env := range reg.Envs(format) {
			if awaitingRow[format+"/"+env] {
				continue
			}
			repo := referenceFor(reg, env, repo, hosted)
			g, err := reg.Render(format, env, referenceData(repo))
			if err != nil {
				t.Fatalf("%s/%s: %v", format, env, err)
			}
			if len(g.Snippets) == 0 {
				t.Errorf("%s/%s has no snippet", format, env)
			}
			for _, s := range g.Snippets {
				if !run[format+"/"+env+"/"+s.ID] {
					t.Errorf("no row runs snippet %s of guide %s/%s", s.ID, format, env)
				}
			}
		}
	}
	// And the other way round: a row that names a snippet no guide has.
	for _, r := range m.Rows {
		repo := repos[r.Format]
		if h := hosted[r.Repo]; h != nil && h.Format == r.Format {
			repo = h
		}
		if repo == nil {
			t.Errorf("row %s has format %q", r.ID, r.Format)
			continue
		}
		for _, s := range r.Snippets {
			env, id := r.snippetEnv(s)
			if _, err := reg.Snippet(env, id, referenceData(repo)); err != nil {
				t.Errorf("row %s: %v", r.ID, err)
			}
		}
	}
}

// referenceRegistry is the guides of this build, with a repo shaped like the
// test instance's: plain HTTP and a pinned upstream, so that the variants of
// §11.7 are the ones the matrix runs. The oci repo has a listener of its own,
// so that the connector-port snippet of OCI spec §4.4 is one to run.
func referenceRegistry() (*guides.Registry, map[string]*config.Repo) {
	reg := newGuides()
	pinned := []*config.Upstream{{Name: "internal", Names: []string{"internal-*"}}, {Name: "public"}}
	return reg, map[string]*config.Repo{
		"pypi": {Name: "pypi", Format: "pypi", Upstreams: pinned},
		"raw":  {Name: "raw", Format: "raw", Upstreams: []*config.Upstream{{Name: "files"}}},
		"oci": {Name: "docker", Format: "oci", Listen: ":8082", Upstreams: []*config.Upstream{
			{Name: "docker.io", Preset: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true},
		}},
		"npm": {Name: "npm", Format: "npm", Upstreams: []*config.Upstream{
			{Name: "internal-npm", Names: []string{npmInternalScope + "/*"}},
			{Name: "registry.npmjs.org", Preset: "registry.npmjs.org", URL: "https://registry.npmjs.org/", Services: true},
		}},
		"apt": {Name: "debian", Format: "apt", Upstreams: []*config.Upstream{
			{Name: "deb.debian.org", Preset: "deb.debian.org", URL: "https://deb.debian.org/debian/"},
		}},
		"apk": {Name: "alpine", Format: "apk", Upstreams: []*config.Upstream{
			{Name: "dl-cdn.alpinelinux.org", Preset: "dl-cdn.alpinelinux.org", URL: "https://dl-cdn.alpinelinux.org/alpine/"},
		}},
		"rpm": {Name: "rocky", Format: "rpm", Upstreams: []*config.Upstream{
			{Name: "dl.rockylinux.org", Preset: "dl.rockylinux.org", URL: "https://dl.rockylinux.org/pub/rocky/"},
		}},
		// maven-central as the matrix has it: the company repository
		// pinned first, Central's preset second (maven spec §5.3).
		"maven": {Name: "maven-central", Format: "maven", Upstreams: []*config.Upstream{
			{Name: "company", Names: []string{"com/acme/*"}},
			{Name: "repo1.maven.org", Preset: "repo1.maven.org", URL: "https://repo1.maven.org/maven2/"},
		}},
		// huggingface as the catalogue has it, with the default policy.
		"hf": {Name: hfRepo, Format: "hf", Upstreams: []*config.Upstream{
			{Name: "huggingface.co", Preset: "huggingface.co", URL: "https://huggingface.co/"},
		}},
		// payments as the tunnel instances have it (tunnel_test.go).
		"tunnel": referenceTunnel(),
	}
}

// newGuides is every format's guides, as the binary registers them.
func newGuides() *guides.Registry {
	reg := guides.New()
	for _, tpl := range pypi.Guides() {
		reg.Add("pypi", tpl)
	}
	for _, tpl := range raw.Templates() {
		reg.Add("raw", tpl)
	}
	for _, tpl := range oci.Guides() {
		reg.Add("oci", tpl)
	}
	for _, tpl := range npm.Guides() {
		reg.Add("npm", tpl)
	}
	for _, tpl := range apt.Templates() {
		reg.Add("apt", tpl)
	}
	for _, tpl := range apk.Templates() {
		reg.Add("apk", tpl)
	}
	for _, tpl := range rpm.Templates() {
		reg.Add("rpm", tpl)
	}
	for _, tpl := range maven.Templates() {
		reg.Add("maven", tpl)
	}
	for _, tpl := range hf.Templates() {
		reg.Add("hf", tpl)
	}
	for _, tpl := range tunnel.Templates() {
		reg.Add("tunnel", tpl)
	}
	return reg
}

func TestE2E(t *testing.T) {
	ok, why := dockerAvailable()
	if !ok {
		if os.Getenv("KISSMIRROR_E2E_REQUIRE") == "1" {
			t.Fatalf("KISSMIRROR_E2E_REQUIRE=1 and %s", why)
		}
		t.Skipf("skipping the client matrix: %s", why)
	}
	t.Logf("docker server %s", why)

	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	tier := os.Getenv("KISSMIRROR_E2E_TIER")
	quick, edge := tier == "quick", tier == "edge"
	// The edge column runs where it is asked for, the nightly job, and
	// never blocks anything else (npm spec §9.2). It is not the edge tier,
	// the development releases of apt spec §9.2, which has its own switch.
	edgeColumn := os.Getenv("KISSMIRROR_E2E_EDGE") == "1"
	in := start(t, m)

	// Rows that take a fixture down run last and on their own, and so do the
	// rows with a revoked token: their failures from one address are what
	// the limiter slows (auth spec §6.2), and a queue of them would turn
	// their 401 into a 429. Everything else runs at the same time, which is
	// what makes the matrix bearable. A row with `auth:` runs against the
	// closed instance.
	var last []*Row
	t.Run("rows", func(t *testing.T) {
		for _, r := range m.Rows {
			if quick && r.Tier != "quick" || edge && r.Tier != "edge" {
				continue
			}
			if r.Tier == "edge" && !edge {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is a development release: its row runs with KISSMIRROR_E2E_TIER=edge, nightly and never blocking", r.TagRef())
				})
				continue
			}
			if r.Edge && !edgeColumn {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is the edge column: KISSMIRROR_E2E_EDGE=1 runs it", r.Image)
				})
				continue
			}
			if r.Manual != "" {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("a manual row: %s", r.Manual)
				})
				continue
			}
			if r.Arch != "" && r.Arch != runtime.GOARCH {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is published for linux/%s only, and this host is %s", r.Image, r.Arch, runtime.GOARCH)
				})
				continue
			}
			if r.StopInternal || r.Auth == "revoked" || r.Probe != "" {
				last = append(last, r)
				continue
			}
			t.Run(r.ID, func(t *testing.T) {
				t.Parallel()
				runRow(t, in.forRow(r), r)
			})
		}
	})
	for _, r := range last {
		t.Run(r.ID, func(t *testing.T) {
			if r.Probe == "mixed" {
				in.closed.mixProbe(t)
			}
			runRow(t, in.forRow(r), r)
		})
	}

	assertPinsHeld(t, in)
	assertNPMPinsHeld(t, in)
	assertAPKTamper(t, in)
	assertRPMTamper(t, in)
	assertMavenChecks(t, in)
	in.assertCredentialsKept(t)
}

// assertPinsHeld is acceptance criterion 5: a pinned name never reaches
// another upstream, and the outage row makes sure that holds while its own
// upstream is down.
func assertPinsHeld(t *testing.T, in *instance) {
	t.Helper()
	seen := in.public.Snapshot()
	if n := seen.Containing("internal-"); n != 0 {
		var offending []string
		for _, p := range seen.Paths() {
			if strings.Contains(p, "internal-") {
				offending = append(offending, p)
			}
		}
		t.Errorf("the public upstream was asked for a pinned name %d times: %v", n, offending)
	}
}

// runRow renders the row's snippets for this instance and executes them.
func runRow(t *testing.T, in *instance, r *Row) {
	v := in.varsFor(r)
	snips := in.snippets(t, r)
	bodies := make([]string, 0, len(snips))
	for _, id := range r.Snippets {
		bodies = append(bodies, snips[id].Body)
	}
	checkBases(t, r, bodies)
	pull(t, r.ID, r.Ref())

	switch r.Kind {
	case "run":
		in.runShell(t, r, v, snips, render(t, r.ID+".script", r.Script, v))
	case "ci":
		in.runCI(t, r, v, snips)
	case "build":
		in.runBuild(t, r, v, snips)
	}
	if r.Auth == "revoked" {
		in.assertRevokedRefused(t, r)
	}
}

// runShell is the common row: the snippets are written where the guide says
// they belong, and the row's script uses them.
func (in *instance) runShell(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet, body string) {
	script := in.prelude(t, r, v, snips) + body
	u := in.countsFor(r)
	start := u.Snapshot()
	var otherStart, clientStart fixture.Counts
	switch r.Format {
	case "oci":
		otherStart = in.otherRegistry(r).Snapshot()
	case "npm":
		clientStart = in.npmFor(r).ClientRequests()
	}
	var first, last fixture.Counts
	for i := 0; i < r.Runs; i++ {
		if i > 0 && r.StopInternal {
			in.stopInternalUpstream(t)
		}
		if i == 1 && r.MoveTag != nil {
			in.moveTag(t, r)
		}
		if i == 1 && r.Hold != nil {
			in.hold(t, r, v)
		}
		if i == 1 && len(r.Between) > 0 {
			in.between(t, r, v)
		}
		if i == 1 && r.APTGeneration != "" {
			in.aptPush(t, r)
		}
		if i == 1 && r.APKGeneration != "" {
			in.apkPush(t, r)
		}
		if i == 1 && r.RPMGeneration != "" {
			in.rpmPush(t, r)
		}
		if i == 1 && r.MavenGeneration != "" {
			in.mavenPush(t, r)
		}
		before := u.Snapshot()
		env := append(in.tokenEnv(r), fmt.Sprintf("%s=%d", runEnv, i+1))
		out, code := dockerEnv(t, fmt.Sprintf("%s#%d", r.ID, i+1), script, env, in.runArgs(r)...)
		assertOutput(t, r, v, out, code, i+1)
		if i == r.Runs-1 {
			assertLast(t, r, v, out)
		}
		delta := u.Snapshot().Since(before)
		if i == 0 {
			first = delta
		}
		last = delta
	}
	total := u.Snapshot().Since(start)
	switch r.Format {
	case "oci":
		in.assertRegistry(t, r, first, last, total, in.otherRegistry(r).Snapshot().Since(otherStart))
	case "npm":
		assertNPM(t, r, v, first, last, total, in.npmFor(r).ClientRequests().Since(clientStart))
	case "apt":
		assertAPT(t, r, first, last, total)
	case "apk":
		assertAPK(t, r, first, last, total)
	case "rpm":
		assertRPM(t, r, first, last, total)
	case "maven":
		assertMaven(t, r, first, last, total)
	case "hf":
		in.assertHF(t, r, v, first, last, total)
	case "tunnel":
		in.assertTunnelResults(t, r)
	default:
		assertFixture(t, r, v, first, last, total)
	}
	in.assertMetrics(t, r)
	in.assertAudit(t, r, v)
}

// runCI parses the CI snippet, checks that it says what the instance needs,
// and then runs its own variables and commands in the image it names
// (spec §11.7).
func (in *instance) runCI(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) {
	if len(r.Snippets) != 1 {
		t.Fatalf("a ci row runs exactly one snippet, %s runs %d", r.ID, len(r.Snippets))
	}
	c := parseCI(t, r.CI, v.Token, snips[r.Snippets[0]].Body)
	// A token row's index carries the token as the password of the URL:
	// pip's index-url is the one place a guide puts it there (auth spec
	// §11). Jenkins sets it in the sh step itself, so that Groovy never
	// interpolates the credential.
	want := v.Index
	if v.Token != "" {
		want = strings.Replace(v.Index, "://", "://token:"+v.Token+"@", 1)
	}
	if got := c.indexURL(); got != want {
		t.Errorf("the snippet sets PIP_INDEX_URL=%q, the instance is at %q", redact(got, v.Token), redact(want, v.Token))
	}
	// The instance is plain HTTP, so every pypi guide must carry pip's
	// trusted-host variant (§11.7).
	// pip's trusted-host is a host name, never host:port: pip 9.0.3 refuses
	// the second spelling outright.
	if got := c.Env["PIP_TRUSTED_HOST"]; got != v.Hostname {
		t.Errorf("the snippet sets PIP_TRUSTED_HOST=%q, want %q", got, v.Hostname)
	}
	if r.CI.Image != "" && c.Image != r.CI.Image {
		t.Errorf("the snippet names image %q, the matrix pins %q", c.Image, r.CI.Image)
	}
	in.runShell(t, r, v, snips, ciScript(c)+render(t, r.ID+".script", r.Script, v))
}

// runBuild is a Dockerfile snippet: the snippet is the Dockerfile, the row
// supplies the rest of the build context, and nothing of the instance may
// survive into the image that ships. A row with runs: 2 builds twice with
// --no-cache, the second build's downloads asserted apart (apt spec §10,
// criterion 4).
func (in *instance) runBuild(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) {
	dockerfile, ok := snips[r.Build.Dockerfile]
	if !ok {
		t.Fatalf("row %s builds snippet %q, which it does not run", r.ID, r.Build.Dockerfile)
	}
	args := map[string]string{}
	for name, body := range r.Build.Args {
		args[name] = render(t, r.ID+".arg."+name, body, v)
	}
	checkBuildArgs(t, r, dockerfile.Body, args)
	checkBuildSecrets(t, r, dockerfile.Body)
	secrets := secretArgs(t, r, v, t.TempDir())
	for name, body := range r.Build.OwnArgs {
		if _, ok := args[name]; ok {
			t.Fatalf("row %s passes --build-arg %s in both args and own_args", r.ID, name)
		}
		args[name] = render(t, r.ID+".own_arg."+name, body, v)
	}
	files := map[string]string{}
	for name, body := range r.Build.Context {
		files[name] = render(t, r.ID+".context."+name, body, v)
	}
	if r.Format == "maven" {
		// The row's project is the context, as a team's repository is.
		for name, body := range mavenProjectFiles(t, r, v) {
			files[name] = body
		}
	}
	dir := t.TempDir()
	body := insertAfterFrom(t, dockerfile.Body, render(t, r.ID+".after_from", r.Build.AfterFrom, v))
	writeContext(t, dir, body, files)

	image := "kissmirror-e2e-" + r.ID + ":test"
	t.Cleanup(func() { docker(t, r.ID, "", "image", "rm", "-f", image) })

	u := in.countsFor(r)
	start := u.Snapshot()
	var clientsBefore fixture.Counts
	if r.Format == "npm" {
		clientsBefore = in.npmFor(r).ClientRequests()
	}
	var first, last fixture.Counts
	for i := 0; i < r.Runs; i++ {
		tag := fmt.Sprintf("%s#%d", r.ID, i+1)
		before := u.Snapshot()
		out, code := dockerEnv(t, tag, "", in.tokenEnv(r), buildCommand(r, args, secrets, dir, image)...)
		if code == 0 && v.Token != "" {
			assertNotInImage(t, tag, image, v.Token)
		}
		if r.Build.RunAfter != "" && code == 0 {
			after, rc := docker(t, tag+"#run", "",
				"run", "--rm", "--entrypoint", "/bin/sh", image, "-c", render(t, r.ID+".run_after", r.Build.RunAfter, v))
			out += after
			if rc != 0 {
				code = rc
			}
		}
		assertOutput(t, r, v, out, code, i+1)
		if i == r.Runs-1 {
			assertLast(t, r, v, out)
		}
		delta := u.Snapshot().Since(before)
		if i == 0 {
			first = delta
		}
		last = delta
	}
	total := u.Snapshot().Since(start)
	switch r.Format {
	case "npm":
		assertNPM(t, r, v, first, last, total, in.npmFor(r).ClientRequests().Since(clientsBefore))
		return
	case "apt":
		assertAPT(t, r, first, last, total)
		return
	case "apk":
		assertAPK(t, r, first, last, total)
		return
	case "rpm":
		assertRPM(t, r, first, last, total)
		return
	case "maven":
		assertMaven(t, r, first, last, total)
		return
	case "hf":
		in.assertHF(t, r, v, first, last, total)
		return
	}
	assertFixture(t, r, v, first, last, total)
}
