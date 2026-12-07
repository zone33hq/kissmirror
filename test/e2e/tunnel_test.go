//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
	tunnelfix "github.com/zone33hq/kissmirror/test/e2e/fixture/tunnel"
)

// The tunnel rows of tunnel spec §10 and §14. They run against two
// instances of their own, one with a plain-HTTP tunnel listener and one with
// a TLS one, since tls is the whole instance's and the matrix's other rows
// talk plain HTTP to theirs. Each has one tunnel repo, payments, which lists
// the fixture origin and a name that resolves to loopback, with
// allow_private: the origin's address is the host's, a private one, and the
// loopback name keeps the address rules under test (Plan W ruling W4).
// KissMirror resolves both through the fixture DNS server named by
// tunnel.resolver (spec ruling 12); the containers never resolve them, since
// a CONNECT carries the name.

const (
	// tunnelRepo is the instances' tunnel repo, tunnelAccount the service
	// account granted it by name (a `*` grant never covers a tunnel repo,
	// tunnel spec §6.3), whose token the rows run with. acmeRepo is their
	// second one, which lists the Pebble directory of the acme rows
	// (tunnel_acme_test.go) when one runs.
	tunnelRepo    = "payments"
	acmeRepo      = "acme"
	tunnelAccount = "tunnel-ci"
)

// tunnels are the tunnel rows' instances and the fixtures they share.
type tunnels struct {
	plain, tls *instance
	// gateway is the instance of tunnel spec §13.1, from the configuration
	// `kissmirror init --formats tunnel` prints; nil when no gateway row
	// runs.
	gateway *instance
	origin  *tunnelfix.Origin
	// originCA issued the origin's certificate and Pebble's, listenerCA the
	// TLS tunnel listener's: a row trusts both through its setup, never
	// through the snippet, which runs as printed.
	originCA, listenerCA *tunnelfix.CA
	dns                  *tunnelfix.DNS
	// pebble is the ACME directory of the acme rows, nil when none runs.
	pebble *pebble
}

// normaliseTunnel checks a tunnel row: it opens its tunnels with
// tunnelAccount's token, and wget, which speaks no TLS to its proxy, runs
// against the plain listener only (tunnel spec §5.2, §10).
func (r *Row) normaliseTunnel() error {
	if r.Auth != "token" {
		return fmt.Errorf("a tunnel row opens its tunnels with the token of %s: it needs auth: token", tunnelAccount)
	}
	if r.TunnelTLS && r.GuideEnv == "wget" {
		return fmt.Errorf("wget speaks no TLS to its proxy: its row runs against the plain-HTTP tunnel listener only")
	}
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	switch r.Repo {
	case "", tunnelRepo, acmeRepo:
	default:
		return fmt.Errorf("repo %q is not a tunnel repo of the tunnel instances (%s, %s)", r.Repo, tunnelRepo, acmeRepo)
	}
	if r.Gateway && (r.TunnelTLS || r.Repo != "" || r.NoRoute) {
		return fmt.Errorf("a gateway row runs against the gateway's plain listener and the one repo init prints")
	}
	for _, res := range r.Assert.TunnelResults {
		if _, ok := resultHosts[res]; !ok {
			return fmt.Errorf("tunnel_results: no host is known for result %q", res)
		}
	}
	return nil
}

// tierRuns reports whether this run's tier (KISSMIRROR_E2E_TIER) takes row
// r, as TestE2E selects rows: the fixtures only some rows need are started
// when one of them runs, so that the quick tier pulls no Pebble.
func tierRuns(r *Row) bool {
	switch os.Getenv("KISSMIRROR_E2E_TIER") {
	case "quick":
		return r.Tier == "quick"
	case "edge":
		return r.Tier == "edge"
	}
	return r.Tier != "edge"
}

// startTunnels starts the origin on the host's address, the resolver that
// names it, the two tunnel instances and, when their rows run, Pebble with
// the acme rows' internal network, and the gateway instance.
func startTunnels(t *testing.T, m *Matrix) *tunnels {
	t.Helper()
	host, err := tunnelfix.HostAddress()
	if err != nil {
		t.Fatalf("the tunnel rows' origin needs an address of this host: %v", err)
	}
	var acme, noRoute, gateway bool
	for _, r := range m.Rows {
		if r.Format == "tunnel" && tierRuns(r) {
			acme = acme || r.Repo == acmeRepo
			noRoute = noRoute || r.NoRoute
			gateway = gateway || r.Gateway
		}
	}
	tu := &tunnels{
		originCA:   tunnelfix.NewCA(t, "KissMirror e2e origin CA"),
		listenerCA: tunnelfix.NewCA(t, "KissMirror e2e tunnel listener CA"),
	}
	tu.origin = tunnelfix.StartOrigin(t, host, tu.originCA)
	tu.dns = tunnelfix.StartDNS(t, tunnelfix.Zone(host))
	t.Logf("tunnel origin %s at %s, resolver %s", tu.origin.HostPort(), tu.origin.Addr(), tu.dns.Addr())
	if acme {
		tu.pebble = startPebble(t, m, host, tu.originCA)
	}
	tu.plain = tu.launch(t, false)
	tu.tls = tu.launch(t, true)
	if noRoute {
		tu.isolate(t, m)
	}
	if gateway {
		tu.gateway = tu.launchGateway(t)
	}
	return tu
}

// forRow is the tunnel instance a row runs against.
func (tu *tunnels) forRow(r *Row) *instance {
	switch {
	case r.Gateway:
		return tu.gateway
	case r.TunnelTLS:
		return tu.tls
	}
	return tu.plain
}

// newTunnelInstance is an instance of the tunnel rows, before it runs.
func (tu *tunnels) newTunnelInstance(t *testing.T) (in *instance, dir string) {
	in = &instance{
		reg: newGuides(), repo: map[string]*config.Repo{}, byName: map[string]*config.Repo{},
		tunnels: tu, tunnelOnly: true,
	}
	dir = t.TempDir()
	in.data = filepath.Join(dir, "data")
	return in, dir
}

// launch runs one tunnel instance and makes tunnelAccount's token on it.
func (tu *tunnels) launch(t *testing.T, withTLS bool) *instance {
	t.Helper()
	in, dir := tu.newTunnelInstance(t)
	scheme, tlsBlock := "http", ""
	if withTLS {
		// The names a container reaches the instance by (instance.reach).
		cert, key := tu.listenerCA.IssueFiles(t, dir, "host.docker.internal", "localhost", "127.0.0.1")
		scheme, tlsBlock, in.tlsPool = "https", fmt.Sprintf("tls: { cert: %q, key: %q }\n", cert, key), tu.listenerCA.Pool()
	}
	acme := ""
	if tu.pebble != nil {
		// Pebble's port is the one its container was published on, as the
		// origin's is the one it took.
		acme = fmt.Sprintf("  %s:\n    format: tunnel\n    allow_private: true\n    hosts: [%q]\n", acmeRepo, tu.pebble.hostPort)
	}
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	body := fmt.Sprintf(`# Generated by test/e2e: a tunnel instance (tunnel spec §10, §14).
listen: "0.0.0.0:0"
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json, requests: all }
%stunnel:
  listen: "0.0.0.0:0"
  resolver: %q
repos:
  %s:
    format: tunnel
    allow_private: true
    hosts: [%q, %q]
`, in.data, tlsBlock, tu.dns.Addr(), tunnelRepo, tu.origin.HostPort(), tunnelfix.LoopbackName) + acme
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	in.runTunnel(t, cfgPath, scheme)
	return in
}

// launchGateway runs the gateway instance of tunnel spec §13.1 from the
// configuration `kissmirror init --formats tunnel` prints, the documented
// starter: only what the harness cannot keep is replaced, each exactly
// once, so that a starter that changes shape fails here rather than being
// worked around.
func (tu *tunnels) launchGateway(t *testing.T) *instance {
	t.Helper()
	initCmd := exec.Command(binary(t), "init", "--formats", "tunnel")
	var initErr bytes.Buffer
	initCmd.Stderr = &initErr
	out, err := initCmd.Output()
	if err != nil {
		t.Fatalf("kissmirror init --formats tunnel: %v\n%s", err, initErr.String())
	}
	in, dir := tu.newTunnelInstance(t)
	body := string(out)
	for _, e := range []struct{ old, new string }{
		// Port 0, like every listener of the suite, and a data directory of
		// its own (§13.1: two instances on one host need distinct ones).
		{`listen: ":8080"`, `listen: "0.0.0.0:0"`},
		{`admin_listen: "127.0.0.1:8081"`, `admin_listen: "127.0.0.1:0"`},
		{"data: /var/lib/kissmirror-gateway", fmt.Sprintf("data: %q", in.data)},
		// The fixture resolver, the one that knows origin.tunnel.test.
		{`  listen: ":3128"`, fmt.Sprintf("  listen: \"0.0.0.0:0\"\n  resolver: %q", tu.dns.Addr())},
		// The placeholder host, by the origin; allow_private because the
		// origin is on a private address of this host (Plan W ruling W4).
		{"      - api.example.com", "      - " + tu.origin.HostPort()},
		{"    format: tunnel\n", "    format: tunnel\n    allow_private: true\n"},
	} {
		if n := strings.Count(body, e.old); n != 1 {
			t.Fatalf("kissmirror init --formats tunnel prints %q %d times, not once:\n%s", e.old, n, out)
		}
		body = strings.Replace(body, e.old, e.new, 1)
	}
	// What the harness reads the instance by: JSON lines, every request
	// line (§9.1), and a stop that does not wait.
	body += "log: { level: info, format: json, requests: all }\nshutdown_drain: 0s\n"
	cfgPath := filepath.Join(dir, "kissmirror-gateway.yaml")
	if err := os.WriteFile(cfgPath, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("gateway configuration, from init --formats tunnel:\n%s", body)
	in.runTunnel(t, cfgPath, "http")
	return in
}

// runTunnel runs a tunnel instance on cfgPath, which serves scheme, and makes
// tunnelAccount's token on it, granted each of its tunnel repos by name.
func (in *instance) runTunnel(t *testing.T, cfgPath, scheme string) {
	t.Helper()
	cfg, err := config.Load(config.Options{Path: cfgPath, Getenv: os.LookupEnv})
	if err != nil {
		t.Fatalf("the generated tunnel configuration is not valid: %v", err)
	}
	in.cfg = cfg
	for _, r := range cfg.Repos {
		in.byName[r.Name] = r
	}
	// The repo a row without `repo:` runs through: payments, or the
	// gateway's one repo.
	switch {
	case in.byName[tunnelRepo] != nil:
		in.repo["tunnel"] = in.byName[tunnelRepo]
	case len(cfg.Repos) == 1:
		in.repo["tunnel"] = cfg.Repos[0]
	default:
		t.Fatalf("%s has no repo %s and more than one repo", cfgPath, tunnelRepo)
	}
	in.serve(t, cfgPath)
	// The guides are rendered for the port the listener took, as a user's
	// own file would name it.
	in.cfg.Tunnel.Listen = net.JoinHostPort("0.0.0.0", in.tunnelPort)
	in.reach(t, scheme)

	cmds := [][]string{{"group", "create", tunnelAccount, "--description", "the tunnel rows"}}
	for _, r := range cfg.Repos {
		cmds = append(cmds, []string{"group", "grant", tunnelAccount, r.Name, "read"})
	}
	cmds = append(cmds,
		[]string{"sa", "create", tunnelAccount, "--description", "the tunnel rows"},
		[]string{"sa", "groups", tunnelAccount, tunnelAccount})
	for _, args := range cmds {
		in.cli(t, args...)
	}
	in.token = in.cli(t, "token", "create", tunnelAccount, "--name", "tunnel rows")
	t.Logf("tunnel listener on port %s (%s), %s granted %d repos by name", in.tunnelPort, scheme, tunnelAccount, len(cfg.Repos))
}

// tunnelVars are a tunnel row's template values.
func (v *vars) tunnelVars(in *instance, host string) {
	tu := in.tunnels
	v.TunnelURL = guides.TunnelURL(host, in.cfg)
	v.OriginHost, v.OriginCA = tu.origin.HostPort(), tu.originCA.PEM
	if in.cfg.TLS.Enabled() {
		v.TunnelCA = tu.listenerCA.PEM
	}
	if tu.pebble != nil {
		v.PebbleHost, v.PebbleAddr = tu.pebble.hostPort, tu.pebble.addr
	}
}

// evilName is the host the curl rows ask for that no tunnel repo lists.
const evilName = "evil.tunnel.test"

// resultHosts is the host whose request line each result is looked for on:
// an opened tunnel's is the first host of the row's repo, a refusal of the
// address rules the loopback name's, one of the host rules the unlisted
// name's (tunnel spec §6.2, §7.3), so that a line of another row on the
// same listener cannot stand in for it.
var resultHosts = map[string]string{
	"tunnel":         "",
	"denied_address": tunnelfix.LoopbackName,
	"denied_host":    evilName,
}

// assertTunnelResults finds a request line of the tunnel listener for each
// result the row expects (tunnel spec §9.1), on the host that result is
// for. A line is written when its tunnel ends or its refusal is sent, which
// may be after the client printed what it got, so each is waited for. The
// instance is shared by the rows of its listener: what is the row's own is
// its client's output.
func (in *instance) assertTunnelResults(t *testing.T, r *Row) {
	t.Helper()
	repo := in.repoFor(t, r, "")
	for _, want := range r.Assert.TunnelResults {
		host := resultHosts[want]
		if want == "tunnel" {
			host = repo.TunnelHosts()[0].Name
		}
		in.waitLog(t, "a tunnel request line with result "+want+" for "+host, func(l map[string]any) bool {
			if l["msg"] != "request" || l["result"] != want || l["host"] != host {
				return false
			}
			// An opened tunnel names the repo it went through.
			return want != "tunnel" || l["repo"] == repo.Name
		})
	}
}

// noCounts is the fixture a tunnel row counts on: none. The origin is
// shared by every tunnel row, so its counters would say nothing of one.
type noCounts struct{}

func (noCounts) Snapshot() fixture.Counts { return fixture.Counts{} }

// referenceTunnel is payments as TestMatrixRunsEverySnippet renders the
// tunnel guides for it.
func referenceTunnel() *config.Repo {
	r := &config.Repo{Name: tunnelRepo, Format: config.FormatTunnel, AllowPrivate: true}
	if err := r.SetTunnel([]string{tunnelfix.OriginName + ":8443", tunnelfix.LoopbackName}, nil); err != nil {
		panic(err)
	}
	return r
}

// referenceData is what TestMatrixRunsEverySnippet renders a guide with: a
// plain-HTTP instance, and for a tunnel repo the tunnel listener of a
// configuration, which DataForHost has none of.
func referenceData(repo *config.Repo) guides.Data {
	d := guides.DataForHost("http://mirror.example:8080", repo, "docker")
	if repo.Format == config.FormatTunnel {
		d.TunnelURL = "http://mirror.example:3128"
	}
	return d
}
