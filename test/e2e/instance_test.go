//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// internalPassword is the credential of the Nexus-like fixture. It reaches
// the binary through the environment, the way §5.3 says a secret does, so
// that the configuration file the suite writes holds no secret either.
//
// The private registry behind the ghcr repo is reached the same way, with a
// credential of its own.
const (
	internalUser     = "kissmirror"
	internalPassword = "e2e-not-a-real-secret"
	passwordEnv      = "KM_E2E_INTERNAL_PASSWORD"
	registryUser     = "kissmirror"
	registryPassword = "e2e-registry-not-a-real-secret"
	registryEnv      = "KM_E2E_REGISTRY_PASSWORD"
)

// instance is one running KissMirror with its fixture upstreams, and
// everything a row needs to be rendered and executed against it.
type instance struct {
	public   *fixture.Upstream // the JSON index, unpinned
	internal *fixture.Upstream // the HTML-only, basic-auth, relative-link index, pinned to internal-*

	// npmPublic stands for registry.npmjs.org behind the npm repo, and
	// npmInternal for a company registry, behind a token, pinned to
	// @km-internal (npm spec §9.2).
	npmPublic, npmInternal *fixture.NPMRegistry

	// registries are the two fixture registries of the oci rows, by the name
	// a row gives them: "1" behind the docker repo, "2" behind ghcr.
	registries map[string]*fixture.Registry

	// apt is the signed archive of the apt rows, one family per row, and
	// aptRows the rows it serves, each with a repo of its own.
	apt     *fixture.APT
	aptRows []*Row

	// apk is the signed repositories of the apk rows, one family per row,
	// and apkRows the rows it serves, each with a repo of its own.
	apk     *fixture.APK
	apkRows []*Row

	// rpm is the signed repositories of the rpm rows, one family per row,
	// and rpmRows the rows it serves, each with a repo of its own.
	rpm     *fixture.RPM
	rpmRows []*Row

	// maven is the repository tree of the maven rows, which share the
	// catalogue's maven repos, one family per row, and mavenRows the rows it
	// serves.
	maven     *fixture.Maven
	mavenRows []*Row

	// hub is the fixture Hub of the hf rows, one family per row.
	hub *fixture.Hub

	cfg    *config.Config
	reg    *guides.Registry
	repo   map[string]*config.Repo // by format name, for pypi and raw
	byName map[string]*config.Repo // by repo name, for the oci and apt repos

	addr     string // 127.0.0.1:port, as the harness reaches it
	host     string // scheme://host:port, as a container reaches it
	netArgs  []string
	admin    string // the admin listener, 127.0.0.1:port
	data     string // the data directory, where blobs/ is
	repoPort string // the port of the docker repo's own listener (OCI spec §4.4)
	// repoPorts are the ports of every repo's own listener, by repo: the
	// docker repo's and the hosted oci repos' (hosted_oci_test.go).
	repoPorts map[string]string

	stopInternal sync.Once

	// closed is the second instance of auth spec §12.1, nil on itself: the
	// same configuration in a data directory of its own, in front of the
	// same fixtures, with the anonymous group's grants taken away. The rows
	// with `auth:` run against it.
	closed *instance
	// token is the closed instance's matrix service account token, which
	// reads every repo; revoked are the tokens of the rows with a revoked
	// one, by row id, each revoked before its row runs.
	token   string
	revoked map[string]string
	// scoped is the closed instance's token of the matrix service account
	// that reaches scopedRepo alone (hosted spec §7.2); metricsToken the
	// open instance's, of an account granted "*" read, which /_metrics
	// needs once a hosted repo is configured (hosted_test.go).
	scoped, metricsToken string
	// writer is the closed instance's token of e2e-npm-writer, which may
	// write in npm-local alone (hosted_npm_test.go).
	writer string

	// tunnels are the tunnel rows' instances and fixtures (tunnel_test.go),
	// on the open instance and on the tunnel instances themselves.
	tunnels *tunnels
	// tunnelOnly marks a tunnel instance: its configuration has no repo
	// with a listener of its own, and a tunnel listener, whose port
	// tunnelPort is. tlsPool trusts its certificate when it serves TLS.
	tunnelOnly bool
	tunnelPort string
	tlsPool    *x509.CertPool
	// noRoute is the internal network of the no_route rows and this tunnel
	// instance's relay on it (tunnel_acme_test.go), nil when none runs.
	noRoute *noRoute

	logMu sync.Mutex
	log   strings.Builder // the binary's standard error, one JSON line each
}

// registryRepos pairs each fixture registry with the repo it stands behind.
var registryRepos = map[string]string{"1": "docker", "2": "ghcr"}

// start brings the whole instance up for the duration of the test.
func start(t *testing.T, m *Matrix) *instance {
	t.Helper()
	in := &instance{repo: map[string]*config.Repo{}, byName: map[string]*config.Repo{}}

	// Every row owns a project family, so that two rows running at the same
	// time never see each other's downloads in the fixture's counters.
	var public, internalFamilies, images, npmPublic, npmInternal []string
	for _, r := range m.Rows {
		switch {
		case r.Format == "oci":
			images = append(images, r.Family)
		case r.hostedNPM(): // a hosted npm row publishes its own packages
		case r.Format == "npm" && r.Upstream == "internal":
			npmInternal = append(npmInternal, r.Family)
		case r.Format == "npm":
			npmPublic = append(npmPublic, r.Family)
		case r.Format != "pypi": // raw is served by the public fixture, apt below
		case r.hostedPyPI(): // a hosted pypi row publishes its own projects
		case r.Upstream == "internal":
			internalFamilies = append(internalFamilies, r.Family)
		default:
			public = append(public, r.Family)
		}
	}
	in.public = fixture.Start(t, fixture.Options{Mode: fixture.ModeJSON, Families: public, Raw: true})
	in.internal = fixture.Start(t, fixture.Options{
		Mode: fixture.ModeNexus, Families: internalFamilies,
		Username: internalUser, Password: internalPassword,
	})
	in.npmPublic = fixture.StartNPM(t, fixture.NPMOptions{Families: npmPublic})
	in.npmInternal = fixture.StartNPM(t, fixture.NPMOptions{Families: npmInternal, Scope: npmInternalScope, Token: npmToken})
	// Registry 1 is Docker Hub as a mirror meets it: the library/ namespace,
	// the Docker media types, anonymous Bearer tokens from a realm, blobs
	// redirected to a CDN on another host, and the pull budget in headers.
	// Registry 2 is a private registry, the company's Nexus say: OCI media
	// types and Basic credentials on every request. Both serve every family,
	// so that one image can be pulled through two repos (OCI spec §6.1).
	in.registries = map[string]*fixture.Registry{
		"1": fixture.StartRegistry(t, fixture.RegistryOptions{
			Families: images, LibraryPrefix: true, DockerMediaTypes: true,
			Bearer: true, BlobRedirect: true, RateLimit: &fixture.RateLimit{Limit: 100, Remaining: 90},
		}),
		"2": fixture.StartRegistry(t, fixture.RegistryOptions{
			Families: images, Username: registryUser, Password: registryPassword,
		}),
		// Registry 3 is ECR Public: anonymous Bearer tokens, and a 401 to
		// every HEAD of a blob while the GET serves it (auth spec §18).
		"3": fixture.StartRegistry(t, fixture.RegistryOptions{
			Families: images, Bearer: true, RefuseBlobHEAD: true,
		}),
	}

	in.aptRows = aptRows(m)
	in.apt = fixture.StartAPT(t, fixture.APTOptions{Families: aptFamilies(in.aptRows)})
	in.apkRows = apkRows(m)
	in.apk = fixture.StartAPK(t, fixture.APKOptions{Families: apkFamilies(in.apkRows)})
	in.rpmRows = rpmRows(m)
	in.rpm = fixture.StartRPM(t, fixture.RPMOptions{Families: rpmFamilies(in.rpmRows)})
	in.mavenRows = mavenRows(m)
	in.maven = fixture.StartMaven(t, fixture.MavenOptions{
		Families: mavenFamilies(in.mavenRows), Username: mavenUser, Password: mavenPassword,
	})
	in.hub = fixture.StartHub(t, fixture.HubOptions{Families: hfFamilies(m), Token: hfToken})
	in.reg = newGuides()
	in.launch(t, os.Getenv(upgradeEnv) == "1")

	// The closed instance shares every fixture: each row owns its family
	// whichever instance it runs against, so the counters stay the row's.
	in.closed = &instance{
		public: in.public, internal: in.internal, npmPublic: in.npmPublic, npmInternal: in.npmInternal,
		registries: in.registries, apt: in.apt, aptRows: in.aptRows, apk: in.apk, apkRows: in.apkRows, reg: in.reg,
		rpm: in.rpm, rpmRows: in.rpmRows,
		maven: in.maven, mavenRows: in.mavenRows,
		hub:  in.hub,
		repo: map[string]*config.Repo{}, byName: map[string]*config.Repo{},
	}
	in.closed.launch(t, false)
	in.closed.close(t, m)
	in.openMetrics(t)
	in.closed.closeHosted(t)
	in.tunnels = startTunnels(t, m)
	return in
}

// launch writes this instance's configuration, runs the binary on it and
// waits until it answers. With upgrade, the data directory is first made by
// the binary of the step before the auth step (upgrade_test.go).
func (in *instance) launch(t *testing.T, upgrade bool) {
	t.Helper()
	dir := t.TempDir()
	in.data = filepath.Join(dir, "data")
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(cfgPath, []byte(in.configFile(in.data)), 0o644); err != nil {
		t.Fatal(err)
	}
	// The harness reads the same file the binary does, for the repos the
	// guides are rendered with. The credentials are handed over explicitly
	// rather than put in this process's environment: only the child needs
	// them.
	cfg, err := config.Load(config.Options{Path: cfgPath, Getenv: func(name string) (string, bool) {
		switch name {
		case passwordEnv:
			return internalPassword, true
		case registryEnv:
			return registryPassword, true
		case npmTokenEnv:
			return npmToken, true
		case mavenPasswordEnv:
			return mavenPassword, true
		case hfTokenEnv:
			return hfToken, true
		}
		return os.LookupEnv(name)
	}})
	if err != nil {
		t.Fatalf("the generated configuration is not valid: %v", err)
	}
	in.cfg = cfg
	for _, r := range cfg.Repos {
		in.byName[r.Name] = r
		if r.Format != "oci" && r.Format != "apt" && !r.Hosted() {
			in.repo[r.Format] = r
		}
	}

	if upgrade {
		// The format-2 binary predates the apk, rpm and maven formats and
		// hosted repos, and refuses a repo of any: it is given the same file
		// without the apk, rpm, maven and hosted repos, which this build then
		// adds to the upgraded data directory.
		oldPath := filepath.Join(dir, "kissmirror-format2.yaml")
		// Nor does it know hf repos, which come last.
		old := strings.TrimSuffix(in.configFile(in.data), in.hfConfig())
		old = strings.TrimSuffix(strings.TrimSuffix(old, in.hostedConfig()), in.apkConfig()+in.rpmConfig()+in.mavenConfig())
		if err := os.WriteFile(oldPath, []byte(old), 0o644); err != nil {
			t.Fatal(err)
		}
		in.prepareWithOldBinary(t, oldPath)
	}
	in.serve(t, cfgPath)
	if upgrade {
		in.assertUpgraded(t)
	}
	// The docker repo's listener is on port 0, like the main one; the guide
	// is rendered for the port it took, as a user's own file would name it.
	in.byName["docker"].Listen = net.JoinHostPort("0.0.0.0", in.repoPort)
	in.setRepoListeners()

	in.reach(t, "http")
}

// reach is how the containers reach the instance's main listener, which
// serves scheme. Ruling 7: on Linux the containers share the host's network
// stack; on macOS they reach the host by name, and the listener is on
// 0.0.0.0 for exactly that.
func (in *instance) reach(t *testing.T, scheme string) {
	if runtime.GOOS == "linux" {
		in.netArgs = []string{"--network", "host"}
		in.host = scheme + "://" + in.addr
	} else {
		in.netArgs = []string{"--add-host=host.docker.internal:host-gateway"}
		_, port, _ := net.SplitHostPort(in.addr)
		in.host = scheme + "://host.docker.internal:" + port
	}
	t.Logf("KissMirror on %s; containers reach it at %s", in.addr, in.host)
}

// configFile is the instance of spec §13.1: one pypi repo whose pinned,
// Nexus-like upstream comes first and whose public upstream comes second, and
// one raw repo. The file's repos: is the whole list of repos, and each built-in
// name here has its upstreams replaced, so nothing here can reach the real
// pypi.org.
//
// The oci repos of OCI spec §5.1 keep their names and presets, with the
// presets' URLs pointed at the fixture registries: the guides are then
// rendered for docker.io and ghcr.io, as users read them, and a client that
// fell back to the real registry would find none of the fixture's images.
// The docker repo has a listener of its own and the pypi repo an alias, which
// are the two Nexus shapes of §4.4. The npm repo of npm spec §9.2 follows.
//
// Each apt row adds a repo of its own (apt_test.go), with its preset pointed
// at the row's family on the apt fixture.
//
// Each apk row does the same on the apk fixture (apk_test.go), and each rpm
// row on the rpm fixture (rpm_test.go).
//
// The maven repos follow (maven_test.go): the catalogue's three, each
// pointed at its layout on the maven fixture, and a company repo.
//
// The hosted raw repos of hosted spec §8.1 follow (hosted_test.go).
func (in *instance) configFile(data string) string {
	return fmt.Sprintf(`# Generated by test/e2e. Nothing here reaches the internet.
listen: "0.0.0.0:0"
# Port 0, like the public listener: the default 8081 would collide with
# whatever is already running on the machine, and with a second suite.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
oci: { default_repo: docker }
repos:
  pypi:
    format: pypi
    # The URL an existing Nexus client configuration points at.
    aliases: ["/repository/pypi-all"]
    upstreams:
      # The pinned upstream is first, so that a pinned name never reaches the
      # public one (spec §6.1). Its short ttl is what makes the outage row a
      # real stale-serve.
      - name: internal
        url: %q
        names: ["internal-*"]
        ttl: 1s
        auth:
          username: %q
          password_env: %s
      - name: public
        url: %q
        ttl: 10m
  raw:
    format: raw
    upstreams:
      - name: files
        url: %q
        ttl: 10m
  docker:
    format: oci
    # Nexus's connector port for this repo: port 0 here, like the main
    # listener.
    listen: "0.0.0.0:0"
    upstreams:
      # Tags stay fresh for the length of a row, so that a warm pull asks
      # nothing; the tag row invalidates through the admin API instead.
      - preset: docker.io
        url: %q
        ttl: 10m
  ghcr:
    format: oci
    upstreams:
      - preset: ghcr.io
        url: %q
        ttl: 10m
        auth:
          username: %q
          password_env: %s
`, data, in.internal.SimpleURL(), internalUser, passwordEnv, in.public.SimpleURL(), in.public.RawURL(),
		in.registries["1"].URL(), in.registries["2"].URL(), registryUser, registryEnv) + in.ecrConfig() + in.npmRepoConfig() + in.aptConfig() +
		in.apkConfig() + in.rpmConfig() + in.mavenConfig() + in.hostedConfig() + in.hfConfig()
}

// serve runs the real binary and waits for its health endpoint. The port is
// read from the first log line, because `listen` names port 0.
func (in *instance) serve(t *testing.T, cfgPath string) {
	t.Helper()
	bin := binary(t)
	ctx, cancel := context.WithCancel(context.Background())
	// The suite's data directory is a temporary directory on the machine that
	// runs it, which on macOS is case-insensitive. That is a development
	// machine, which is exactly what the flag is for; the store's own tests
	// are what guard the rule.
	cmd := exec.CommandContext(ctx, bin, "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
	cmd.Env = append(os.Environ(), passwordEnv+"="+internalPassword, registryEnv+"="+registryPassword, npmTokenEnv+"="+npmToken)
	cmd.Env = append(cmd.Env, mavenPasswordEnv+"="+mavenPassword)
	cmd.Env = append(cmd.Env, hfTokenEnv+"="+hfToken)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s serve: %v", bin, err)
	}

	// The first `listening` line is the main listener's, with the admin
	// one's address; one more follows per repo with a listener of its own,
	// and one for the tunnel listener when there is one.
	type listening struct{ Msg, Addr, Admin, Repo, Tunnel string }
	own := repoListeners()
	if in.tunnelOnly {
		own = nil
	}
	var (
		done     = make(chan struct{})
		listened = make(chan listening, 1)
		repoLn   = make(chan listening, len(own))
		tunnelLn = make(chan listening, 1)
	)
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			in.logMu.Lock()
			in.log.WriteString(line)
			in.log.WriteByte('\n')
			in.logMu.Unlock()
			var rec listening
			if json.Unmarshal([]byte(line), &rec) != nil || rec.Msg != "listening" {
				continue
			}
			ch := listened
			if rec.Repo != "" {
				ch = repoLn
			}
			if rec.Tunnel != "" {
				ch = tunnelLn
			}
			select {
			case ch <- rec:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = cmd.Wait()
		in.logMu.Lock()
		defer in.logMu.Unlock()
		t.Logf("kissmirror serve log (%s):\n%s", in.data, in.log.String())
	})

	select {
	case rec := <-listened:
		// The wildcard address is where it listens ("[::]:54321" on a
		// dual-stack machine); the harness itself talks to it on loopback.
		_, port, err := net.SplitHostPort(rec.Addr)
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", rec.Addr, err)
		}
		in.addr = "127.0.0.1:" + port
		if _, adminPort, err := net.SplitHostPort(rec.Admin); err == nil {
			in.admin = "127.0.0.1:" + adminPort
		} else {
			t.Fatalf("the listening line names no admin listener (%q): the oci rows read `admin blobs`", rec.Admin)
		}
	case <-done:
		// stderr closed before a listening line: the binary refused to start,
		// and the log the cleanup prints says why.
		t.Fatal("kissmirror serve exited before it listened")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}
	in.repoPorts = map[string]string{}
	for len(in.repoPorts) < len(own) {
		select {
		case rec := <-repoLn:
			_, port, err := net.SplitHostPort(rec.Addr)
			if err != nil || !slices.Contains(own, rec.Repo) {
				t.Fatalf("the repo listener line %+v is not the host:port of a repo of %v", rec, own)
			}
			in.repoPorts[rec.Repo] = port
		case <-done:
			t.Fatalf("kissmirror serve exited before the own listeners of %v were up", own)
		case <-time.After(30 * time.Second):
			t.Fatalf("kissmirror serve never logged the own listeners of %v: %v", own, in.repoPorts)
		}
	}
	in.repoPort = in.repoPorts["docker"]
	if in.cfg.Tunnel.Listen != "" {
		select {
		case rec := <-tunnelLn:
			_, port, err := net.SplitHostPort(rec.Tunnel)
			if err != nil {
				t.Fatalf("the tunnel listener line names %q, not host:port", rec.Tunnel)
			}
			in.tunnelPort = port
		case <-done:
			t.Fatal("kissmirror serve exited before the tunnel listener was up")
		case <-time.After(30 * time.Second):
			t.Fatal("kissmirror serve never logged the tunnel listener")
		}
	}
	in.waitHealthy(t)
}

func (in *instance) waitHealthy(t *testing.T) {
	t.Helper()
	url, client := "http://"+in.addr+"/_health", http.DefaultClient
	if in.tlsPool != nil {
		// A TLS instance's certificate names 127.0.0.1 (tunnel_test.go).
		url = "https://" + in.addr + "/_health"
		client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: in.tlsPool}}}
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// binary is the real binary the matrix runs against: what `make build`
// produced, or KISSMIRROR_BIN.
func binary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	p := filepath.Join(repoRoot(t), "bin", "kissmirror")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s is missing: run `make build` first (or set KISSMIRROR_BIN)", p)
	}
	return p
}

// repoRoot walks up from the package directory to the module root, so that
// the suite finds bin/kissmirror and matrix.yaml wherever it is run from.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// fixtureFor is the upstream a row's family lives on.
func (in *instance) fixtureFor(r *Row) *fixture.Upstream {
	if r.Upstream == "internal" {
		return in.internal
	}
	return in.public
}

// stopInternalUpstream takes the pinned upstream down, once, for the outage
// row of spec §13.1.
func (in *instance) stopInternalUpstream(t *testing.T) {
	in.stopInternal.Do(func() {
		t.Log("stopping the internal fixture: what follows must be answered from the cache")
		in.internal.Stop()
	})
}

// dockerAvailable reports whether this machine can run the matrix. Without
// docker the suite is skipped, unless KISSMIRROR_E2E_REQUIRE says that a
// machine without docker is a failure (spec §13.1).
func dockerAvailable() (bool, string) {
	if _, err := exec.LookPath("docker"); err != nil {
		return false, "docker is not on PATH"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		return false, fmt.Sprintf("docker info failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return true, strings.TrimSpace(string(out))
}
