//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The matrix is data (spec §13.1): a row names an image pinned by digest, the
// guide snippets it runs, the shell that runs them and what must be true
// afterwards. Nothing about a client lives in Go; adding a distribution
// release is a row.

// Matrix is test/e2e/matrix.yaml.
type Matrix struct {
	// Fixtures are the images the harness runs itself, by name: Pebble and
	// the relay of the tunnel-acme rows (tunnel_acme_test.go).
	Fixtures map[string]*Base `yaml:"fixtures"`
	Rows     []*Row           `yaml:"rows"`
}

// Row is one client.
type Row struct {
	ID    string `yaml:"id"`
	Title string `yaml:"title"`
	// Kind is how the row is executed: "run" (docker run, the common case),
	// "build" (docker build, for the Dockerfile snippets) or "ci" (a CI
	// snippet: parsed, then its variables and commands run in the image).
	Kind  string `yaml:"kind"`
	Tier  string `yaml:"tier"` // "quick", "full" or "edge" (development releases: nightly, never blocking)
	Image string `yaml:"image"`
	Tag   string `yaml:"tag"`
	// Digest pins the image. It is the manifest-list digest, so that the row
	// is the same image on every architecture. The tag and the date it was
	// taken are in the comment next to it.
	Digest string `yaml:"digest"`
	// Network, when not empty, says why this row needs the network at run
	// time (a package installed from a distribution repository). Such a row
	// never belongs to the quick tier.
	Network string `yaml:"network"`

	Entrypoint string   `yaml:"entrypoint"` // the shell, overriding the image's entrypoint
	User       string   `yaml:"user"`       // docker run --user
	Env        []string `yaml:"env"`        // docker run -e

	// Auth is how the row authenticates (auth spec §12.1): "" is the
	// anonymous row of the open instance, as every row was before the auth
	// step; "token" runs against the closed instance, where anonymous reads
	// nothing, with the matrix service account's token; "revoked" runs
	// there with a token of its own, revoked before the row starts, and
	// must fail clearly: its script asserts the client's failure, and the
	// harness the 401 and the auth.failed record the mirror wrote for it.
	// The row's snippets are rendered with the token, as the token creation
	// page renders them, and its container has it in KISSMIRROR_TOKEN, as a
	// CI job has its masked variable.
	// "scoped" runs there with a token of the matrix service account
	// scoped to one hosted repo, scopedRepo (hosted spec §7.2).
	Auth string `yaml:"auth"`
	// Probe "mixed" is the listener of auth spec §6.3 that serves some oci
	// repos open and others closed: for the row's run, anonymous may read
	// the ghcr repo while the docker repo stays closed, so the main
	// listener's probe answers 200 without credentials. The row pulls the
	// open repo with no login first, then the closed one with its login,
	// and records what the client does with each. Such a row runs last, on
	// its own.
	Probe string `yaml:"probe"`

	// Privileged is docker run --privileged: the rows that start a daemon of
	// their own inside the container (dockerd, containerd, podman, BuildKit).
	Privileged bool `yaml:"privileged"`
	// Edge marks the edge column (npm spec §9.2): a client's nightly build,
	// which runs only when KISSMIRROR_E2E_EDGE=1 says so and never blocks
	// anything else. It is never quick, and it is not the tier "edge" of
	// the distributions' development releases (apt spec §9.2).
	Edge bool `yaml:"edge"`
	// Arch, when set, is the only architecture the row runs on ("amd64" or
	// "arm64"): a client published for one architecture only. Elsewhere the
	// harness skips it and says why, rather than the row being deleted.
	Arch string `yaml:"arch"`
	// Manual, when set, says why the row cannot run here and how it is run
	// by hand: a client that needs a GPU (vLLM, AI spec §9.2). The harness
	// skips it with that text; its snippets still count as run by a row,
	// since a person runs them before a release.
	Manual string `yaml:"manual"`

	Format   string `yaml:"format"` // "pypi", "raw", "oci", "npm" or "apt"
	GuideEnv string `yaml:"guide"`  // the guide environment
	// Snippets are the snippet identifiers this row runs, from the row's
	// guide, or "<env>/<id>" for a snippet of another guide of the same
	// format: a Dockerfile built by BuildKit needs BuildKit's configuration
	// as well as the Dockerfile.
	Snippets []string          `yaml:"snippets"`
	Place    map[string]string `yaml:"place"` // snippet -> where its body belongs in the container
	Check    bool              `yaml:"check"` // also run the guide's "how to check" block

	// Repo is the oci repo the row's snippets are rendered for (default
	// docker); SnippetRepos names another for one snippet, since a row may
	// configure Docker Hub through one repo and pull through another.
	// For an apt row it is the row's own repo (default the family); for a
	// raw row, a hosted raw repo of the instance (hosted_test.go), the
	// proxy raw repo when it is empty.
	Repo         string            `yaml:"repo"`
	SnippetRepos map[string]string `yaml:"snippet_repos"`
	// Registry is which fixture registry of an oci row the assertions read:
	// "1" (the default), the Docker-Hub-like one behind the docker repo, or
	// "2", the private one behind the ghcr repo. Both serve every family.
	Registry string `yaml:"registry"`
	// OtherRegistry is the registry other_registry_* assertions read; by
	// default the other of 1 and 2.
	OtherRegistry string `yaml:"other_registry"`
	// MoveTag moves a tag of the row's family on its registry after the first
	// run, and invalidates the mirror's copy of it through the admin API:
	// the tag-freshness row of OCI spec §6.3.
	MoveTag *MoveTag `yaml:"move_tag"`
	// Hold is what an admin holds in the row's hosted raw repo between its
	// first and second runs (hosted spec §9.5, Plan P ruling R28), through
	// the CLI as an operator would (hosted_test.go).
	Hold *Hold `yaml:"hold"`
	// Between are kissmirror commands, templated like the script, that the
	// harness runs as an admin between the first and second runs, through
	// the CLI on the admin listener (hosted_pypi_test.go): a yank of a
	// release, a release's delete, a retention pass that leaves a tombstone.
	Between [][]string `yaml:"between"`

	// APTPreset is the preset of an apt row's repo: the harness gives each
	// apt row a repo of its own, Repo, with that preset and its URL pointed
	// at the row's family on the apt fixture, so that the guides name the
	// real host (apt spec §9.3) and the counters stay the row's own.
	APTPreset string `yaml:"apt_preset"`
	// APTTTL is that repo's ttl, 10m by default: fresh for the length of a
	// row. The push row sets 0s, so that the next update sees the push.
	APTTTL string `yaml:"apt_ttl"`
	// APTGeneration moves the row's family on the apt fixture to that
	// generation after the first run: an archive push (apt spec §9.3).
	APTGeneration string `yaml:"apt_generation"`

	// APKPreset, APKTTL and APKGeneration are the apk rows' counterparts
	// (apk spec §8.2): the preset of the row's own repo, pointed at the
	// row's family on the apk fixture (fixture.APKPrivate for a company
	// repository, which has none), its ttl (10m by default, 0s for the push
	// row), and the generation the family moves to after the first run.
	APKPreset     string `yaml:"apk_preset"`
	APKTTL        string `yaml:"apk_ttl"`
	APKGeneration string `yaml:"apk_generation"`

	// RPMPreset, RPMTTL and RPMGeneration are the rpm rows' counterparts
	// (rpm spec §8.2): the preset of the row's own repo, pointed at the
	// row's family on the rpm fixture (fixture.RPMPrivate for a company
	// repository, which has none), its ttl (10m by default, 0s for the push
	// row), and the generation the family moves to after the first run.
	RPMPreset     string `yaml:"rpm_preset"`
	RPMTTL        string `yaml:"rpm_ttl"`
	RPMGeneration string `yaml:"rpm_generation"`
	// RPMRepos are more repos of an rpm row, by name, each with the preset
	// it names, pointed at the row's family like the row's own: a row whose
	// guide installs from a distribution's repositories as well (the EPEL
	// row, whose epel-release comes from Rocky Linux's extras). snippet_repos
	// names the one a snippet is rendered for.
	RPMRepos map[string]string `yaml:"rpm_repos"`
	// MavenGeneration moves the row's family on the maven fixture to that
	// generation after the first run: a new version published (maven spec
	// §8.2, the maven-push row). MavenProject is what the row's project
	// resolves and prints (maven_test.go); a maven row's Repo is the repo
	// its snippets are rendered for, maven-central by default.
	MavenGeneration string        `yaml:"maven_generation"`
	MavenProject    *MavenProject `yaml:"maven_project"`

	// TunnelTLS runs a tunnel row against the TLS tunnel listener rather
	// than the plain-HTTP one (tunnel spec §5.2, §10): the TLS twin of a
	// client that speaks TLS to its proxy.
	TunnelTLS bool `yaml:"tunnel_tls"`
	// NoRoute puts a tunnel row's container on an internal Docker network
	// whose only other member relays the tunnel listener: the client has
	// no route but the proxy (tunnel spec §14, criterion 6).
	NoRoute bool `yaml:"no_route"`
	// Gateway runs a tunnel row against the gateway instance, the one
	// `kissmirror init --formats tunnel` prints (tunnel spec §13.1).
	Gateway bool `yaml:"gateway"`

	// Family is the fixture project family this row installs; it defaults to
	// the row's id, so that rows can run in parallel and still assert what
	// their own client made the fixture serve.
	Family string `yaml:"family"`
	// Upstream is which fixture holds the family: "public" (the default) or
	// "internal" (the pinned, Nexus-like one; for npm, the registry pinned to
	// the @km-internal scope).
	Upstream string `yaml:"upstream"`
	// Lockfile (npm) writes the family's package-lock.json beside its
	// package.json, with every resolved URL on registry.npmjs.org: the
	// lockfile a developer outside the network commits (npm spec §4.3).
	Lockfile bool `yaml:"lockfile"`
	// StopInternal stops the internal fixture after the first run: the
	// pinning test of spec §13.1 asserts that a warm install still succeeds
	// and that the public fixture is never asked for a pinned name.
	StopInternal bool `yaml:"stop_internal"`

	Runs   int     `yaml:"runs"` // how many times the script runs; default 1; $KM_E2E_RUN numbers them from 1
	Setup  string  `yaml:"setup"`
	Script string  `yaml:"script"`
	Bases  []*Base `yaml:"bases"` // images a snippet names itself (FROM, a CI image)

	Build  Build  `yaml:"build"`
	CI     CI     `yaml:"ci"`
	Assert Assert `yaml:"assert"`
}

// Base is an image a snippet names in its own text. The matrix records its
// digest so that the bot that bumps digests sees it, and the harness checks
// that the snippet still names it: a guide whose image tag drifts away from
// the matrix is exactly what spec §2 refuses.
type Base struct {
	Ref    string `yaml:"ref"`
	Digest string `yaml:"digest"`
}

// MoveTag points <image>:<tag> of the row's family at what <to>, another tag
// of the same image, points at.
type MoveTag struct {
	Image string `yaml:"image"` // "app" or "base"
	Tag   string `yaml:"tag"`
	To    string `yaml:"to"`
}

// Build describes a "docker build" row.
type Build struct {
	Dockerfile string            `yaml:"dockerfile"` // the snippet id whose body is the Dockerfile
	Args       map[string]string `yaml:"args"`       // --build-arg, templated
	Context    map[string]string `yaml:"context"`    // extra files in the build context, templated
	RunAfter   string            `yaml:"run_after"`  // a command run in the built image
	// Secrets are the BuildKit secrets a token row's build is given, by id,
	// as the snippet's build command names them: "env" is the token itself,
	// --secret id=<id>,env=KISSMIRROR_TOKEN; anything else is a file's body,
	// templated, which the harness writes outside the context and passes as
	// --secret id=<id>,src=<file>.
	Secrets map[string]string `yaml:"secrets"`
	// OwnArgs are --build-arg values, templated, that the row passes for its
	// own fixture and the snippet does not publish, so checkBuildArgs leaves
	// them alone: the packages an apt row installs, which only the fixture
	// has.
	OwnArgs map[string]string `yaml:"own_args"`
	// AfterFrom are Dockerfile lines, templated, that the harness inserts
	// after the snippet's first FROM line and nowhere else: what an apt row
	// needs in the image before the snippet's own RUN, its sources file
	// naming the real host and the fixture's key. The snippet is otherwise
	// the Dockerfile as users read it.
	AfterFrom string `yaml:"after_from"`
}

// CI describes a CI snippet row.
type CI struct {
	Flavour string `yaml:"flavour"` // gitlab, github, jenkins
	Image   string `yaml:"image"`   // the image the snippet itself names
	// Secrets are the names under which the CI system holds the row's
	// token: a masked variable of GitLab, a secret of GitHub Actions, a
	// Secret text credential's id in Jenkins. The harness expands them
	// where the CI system would.
	Secrets []string `yaml:"secrets"`
}

// Assert is what must hold after the row ran.
type Assert struct {
	Exit           int      `yaml:"exit"`
	StdoutContains []string `yaml:"stdout_contains"`
	StdoutAbsent   []string `yaml:"stdout_absent"`
	// LastContains is what the last run alone must print: after a tag moved,
	// the new digest.
	LastContains []string       `yaml:"last_stdout_contains"`
	Fixture      Fixture        `yaml:"fixture"`
	Registry     RegistryAssert `yaml:"registry"`
	// Metrics are series of /_metrics that must hold a value once the row
	// ran: the rate-limit gauges of OCI spec §7.3.
	Metrics []MetricAssert `yaml:"metrics"`
	// Audit are records the row's writes must have left in the audit log
	// (hosted spec §7.3).
	Audit []AuditAssert `yaml:"audit"`
	// TunnelResults are the results of tunnel spec §9.1 the row's tunnel
	// listener must have logged a request line with once the row ran.
	TunnelResults []string `yaml:"tunnel_results"`
}

// RegistryAssert is what an oci row made the fixture registries serve,
// counted over the row's own family only (its app, base and one-segment
// images), so that rows do not see each other's traffic.
type RegistryAssert struct {
	// RequestsFirstMin is the least number of requests the first run made the
	// row's registry answer: a cold pull really went upstream.
	RequestsFirstMin int `yaml:"requests_first_min"`
	// RequestsLast is how many the last run may make it answer, HEADs
	// included. Zero is the warm pull of acceptance criterion 1.
	RequestsLast *int `yaml:"requests_last"`
	// BlobRequestsPerLayer is how many times every blob the row's registry
	// served was downloaded from it, over the whole row: 1 is "one upstream
	// download per blob" (criteria 1 and 3).
	BlobRequestsPerLayer int `yaml:"blob_requests_per_layer"`
	// Platforms are the platform manifests the registry served, exactly:
	// "native" is the host's own. The mirror never picks a platform
	// (OCI spec §8), so no other one may have been asked for.
	Platforms []string `yaml:"platforms"`
	// IndexRequests is how many times an index of the family was downloaded,
	// by tag or by digest (criterion 5: once).
	IndexRequests *int `yaml:"index_requests"`
	// HeadRevalidations is how many HEADs of a tag the registry answered
	// (criterion 6: one per moved tag).
	HeadRevalidations *int `yaml:"head_revalidations"`
	// TokenRequests is how many tokens were issued per scope the row used
	// (OCI spec §7.1: one, then the cache).
	TokenRequests *int `yaml:"token_requests"`
	// CDNSawAuth is whether the blob CDN of registry 1 was ever sent an
	// Authorization header (OCI spec §7.2: never).
	CDNSawAuth *bool `yaml:"cdn_saw_auth"`
	// References is how many references `admin blobs` must report for every
	// blob the row's registry served, each stored once under blobs/
	// (criterion 4: two, through two repos).
	References int `yaml:"references"`
	// OtherRegistryBlobs is how many blobs of the family the other registry
	// served: zero when the store already held them (dedup, OCI spec §6.1).
	OtherRegistryBlobs *int `yaml:"other_registry_blobs"`
	// OtherRegistryBlobsLikeFirst: the other registry served each blob the
	// row's registry served, once: a download, not a link (auth spec §18).
	OtherRegistryBlobsLikeFirst bool `yaml:"other_registry_blobs_like_first"`
}

// MetricAssert is one series of /_metrics: the family and label fragments
// it must carry, and its value.
type MetricAssert struct {
	Name   string   `yaml:"name"`
	Labels []string `yaml:"labels"`
	Value  float64  `yaml:"value"`
}

// Fixture is what the upstream must have been asked, counted over the row's
// own projects only, so that rows do not see each other's traffic.
type Fixture struct {
	// WheelsFirstMin is the least number of distribution files the first run
	// must have made the fixture serve: a cold install really downloaded.
	WheelsFirstMin int `yaml:"wheels_first_min"`
	// WheelsLast is how many the last run may make it serve. Zero is the warm
	// install of acceptance criterion 1.
	WheelsLast *int `yaml:"wheels_last"`
	// MetadataMin is the least number of PEP 658 .metadata documents the
	// fixture must have served: the client used them.
	MetadataMin int `yaml:"metadata_min"`
	PagesMin    int `yaml:"pages_min"`

	// The npm rows' counterparts, over the row's own packages (npm spec
	// §9.2): the tarballs the first run made the registry serve, the
	// tarballs the last run may make it serve (zero is "hits only"), the
	// documents it served in all, and the documents the last run may make
	// it serve (zero is criterion 4: npm view and dist-tag ls answered from
	// the cache).
	TarballsFirstMin int  `yaml:"tarballs_first_min"`
	TarballsLast     *int `yaml:"tarballs_last"`
	DocumentsMin     int  `yaml:"documents_min"`
	DocumentsLast    *int `yaml:"documents_last"`

	// The apt rows' keys, counted over the row's family on the apt fixture:
	// apt_packages_min, apt_packages_last, apt_package_repeats_max and
	// apt_indexes_min.
	fixture.APTExpect `yaml:",inline"`

	// The apk rows' keys, counted over the row's family on the apk fixture:
	// apk_packages_min, apk_packages_last, apk_package_repeats_max,
	// apk_indexes_min and apk_indexes_last.
	fixture.APKExpect `yaml:",inline"`

	// The rpm rows' keys, counted over the row's family on the rpm fixture:
	// rpm_packages_min, rpm_packages_last, rpm_package_repeats_max,
	// rpm_repomd_min, rpm_repomd_last, rpm_index_repeats_max,
	// rpm_signatures_min and rpm_others_min.
	fixture.RPMExpect `yaml:",inline"`

	// The maven rows' keys, counted over the row's family on the maven
	// fixture: maven_artifacts_min, maven_artifacts_last,
	// maven_artifact_repeats_max and maven_metadata_min.
	fixture.MavenExpect `yaml:",inline"`

	// The hf rows' keys, counted over the row's family on the fixture Hub
	// (hf_test.go): hf_files_first_min, hf_requests_last,
	// hf_file_repeats_max and hf_refused.
	HFExpect `yaml:",inline"`
}

func loadMatrix(path string) (*Matrix, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	var m Matrix
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, r := range m.Rows {
		if err := r.normalise(); err != nil {
			return nil, fmt.Errorf("%s: row %q: %w", path, r.ID, err)
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("%s: duplicate row id %q", path, r.ID)
		}
		seen[r.ID] = true
	}
	for name, f := range m.Fixtures {
		if f == nil || f.Ref == "" || !strings.HasPrefix(f.Digest, "sha256:") {
			return nil, fmt.Errorf("%s: fixture %q needs a ref and a sha256 digest", path, name)
		}
	}
	return &m, nil
}

func (r *Row) normalise() error {
	if r.ID == "" || r.Image == "" || r.Digest == "" {
		return fmt.Errorf("id, image and digest are required")
	}
	if !strings.HasPrefix(r.Digest, "sha256:") {
		return fmt.Errorf("digest %q is not a sha256 digest", r.Digest)
	}
	if r.Kind == "" {
		r.Kind = "run"
	}
	if r.Tier == "" {
		r.Tier = "full"
	}
	if r.Runs == 0 {
		r.Runs = 1
	}
	if r.Family == "" {
		r.Family = r.ID
	}
	if r.Upstream == "" {
		r.Upstream = "public"
	}
	if r.Entrypoint == "" {
		r.Entrypoint = "/bin/sh"
	}
	switch r.Kind {
	case "run", "build", "ci":
	default:
		return fmt.Errorf("kind %q is not run, build or ci", r.Kind)
	}
	switch r.Auth {
	case "", "token", "revoked", "scoped":
	default:
		return fmt.Errorf("auth %q is not token, revoked or scoped", r.Auth)
	}
	if r.Auth == "" && (len(r.Build.Secrets) > 0 || len(r.CI.Secrets) > 0) {
		return fmt.Errorf("build.secrets and ci.secrets hold a token: the row needs auth")
	}
	if r.Auth == "revoked" && (r.Runs > 1 || r.StopInternal) {
		return fmt.Errorf("a row with a revoked token runs once, on its own")
	}
	switch {
	case r.Probe == "":
	case r.Probe != "mixed":
		return fmt.Errorf("probe %q is not mixed", r.Probe)
	case r.Auth != "token" || r.Format != "oci":
		return fmt.Errorf("probe: mixed is for oci rows with auth: token")
	}
	switch r.Tier {
	case "quick", "full", "edge":
	default:
		return fmt.Errorf("tier %q is not quick, full or edge", r.Tier)
	}
	if r.Tier == "quick" && r.Network != "" {
		return fmt.Errorf("a row that needs the network at run time cannot be quick")
	}
	if r.Tier == "quick" && r.Edge {
		return fmt.Errorf("the edge column cannot be quick")
	}
	if r.Tier == "quick" && r.Manual != "" {
		return fmt.Errorf("a manual row cannot be quick")
	}
	if r.Lockfile && r.Format != "npm" {
		return fmt.Errorf("lockfile is for npm rows")
	}
	switch r.Upstream {
	case "public", "internal":
	default:
		return fmt.Errorf("upstream %q is not public or internal", r.Upstream)
	}
	switch r.Arch {
	case "", "amd64", "arm64":
	default:
		return fmt.Errorf("arch %q is not amd64 or arm64", r.Arch)
	}
	if r.Format != "apt" && (r.APTPreset != "" || r.APTTTL != "" || r.APTGeneration != "") {
		return fmt.Errorf("apt_preset, apt_ttl and apt_generation are for apt rows")
	}
	if r.Format == "apt" {
		return r.normaliseAPT()
	}
	if r.Format != "apk" && (r.APKPreset != "" || r.APKTTL != "" || r.APKGeneration != "") {
		return fmt.Errorf("apk_preset, apk_ttl and apk_generation are for apk rows")
	}
	if r.Format == "apk" {
		return r.normaliseAPK()
	}
	if r.Hold != nil && (r.Format != "raw" || r.Repo == "" || r.Auth != "token" || r.Runs < 2 || r.Hold.Key == "" || r.Hold.Reason == "") {
		return fmt.Errorf("hold is for rows of a hosted raw repo with auth: token and two runs, and needs a key and a reason")
	}
	if r.Format != "rpm" && (r.RPMPreset != "" || r.RPMTTL != "" || r.RPMGeneration != "") {
		return fmt.Errorf("rpm_preset, rpm_ttl and rpm_generation are for rpm rows")
	}
	if r.Format != "rpm" && len(r.RPMRepos) > 0 {
		return fmt.Errorf("rpm_repos is for rpm rows")
	}
	if r.Format == "rpm" {
		return r.normaliseRPM()
	}
	if r.Format != "maven" && (r.MavenGeneration != "" || r.MavenProject != nil) {
		return fmt.Errorf("maven_generation and maven_project are for maven rows")
	}
	if r.Format == "maven" {
		return r.normaliseMaven()
	}
	if r.Format != "hf" && len(r.Assert.Fixture.HFExpect.Refused) > 0 {
		return fmt.Errorf("hf_refused is for hf rows")
	}
	if r.Format == "hf" {
		return r.normaliseHF()
	}
	if r.Format != "tunnel" && (r.TunnelTLS || r.NoRoute || r.Gateway || len(r.Assert.TunnelResults) > 0) {
		return fmt.Errorf("tunnel_tls, no_route, gateway and tunnel_results are for tunnel rows")
	}
	if r.Format == "tunnel" {
		return r.normaliseTunnel()
	}
	if r.Format == "raw" && r.Repo != "" && r.Registry == "" && len(r.SnippetRepos) == 0 && r.MoveTag == nil {
		return nil // a row of a hosted raw repo names it (hosted_test.go)
	}
	if len(r.Between) > 0 && r.Runs < 2 {
		return fmt.Errorf("between runs between the first and second runs: the row needs two")
	}
	if r.hostedPyPI() && r.Registry == "" && len(r.SnippetRepos) == 0 && r.MoveTag == nil {
		return nil // a row of a hosted pypi repo names it (hosted_pypi_test.go)
	}
	if r.hostedNPM() && r.Registry == "" && len(r.SnippetRepos) == 0 && r.MoveTag == nil && !r.Lockfile {
		return nil // a row of a hosted npm repo names it (hosted_npm_test.go)
	}
	if r.Format != "oci" {
		if r.Repo != "" || r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
			return fmt.Errorf("repo, registry, snippet_repos and move_tag are for oci rows")
		}
		return nil
	}
	// The family is an image name's first segment on both registries.
	if !familyRE.MatchString(r.Family) {
		return fmt.Errorf("family %q is not an image name segment", r.Family)
	}
	if r.Repo == "" {
		r.Repo = "docker"
	}
	if r.Registry == "" {
		r.Registry = "1"
	}
	if r.Registry != "1" && r.Registry != "2" {
		return fmt.Errorf("registry %q is not 1 or 2", r.Registry)
	}
	for s := range r.SnippetRepos {
		if !slices.Contains(r.Snippets, s) {
			return fmt.Errorf("snippet_repos names %q, which the row does not run", s)
		}
	}
	return nil
}

// familyRE is one segment of an image name (OCI spec §4.2).
var familyRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// snippetEnv splits a snippet of the row into its guide environment and its
// identifier: "<env>/<id>" names another guide, a bare id the row's own.
func (r *Row) snippetEnv(s string) (env, id string) {
	if env, id, ok := strings.Cut(s, "/"); ok {
		return env, id
	}
	return r.GuideEnv, s
}

// snippetRepo is the repo a snippet of an oci row is rendered for.
func (r *Row) snippetRepo(s string) string {
	if repo := r.SnippetRepos[s]; repo != "" {
		return repo
	}
	return r.Repo
}

// Ref is the image as docker must be asked for it: pinned by digest, with the
// tag kept in the matrix's comment for the humans and the bot.
func (r *Row) Ref() string { return r.Image + "@" + r.Digest }

// TagRef is the image as its tag names it, which is what a snippet writes in
// a FROM line.
func (r *Row) TagRef() string { return r.Image + ":" + r.Tag }
