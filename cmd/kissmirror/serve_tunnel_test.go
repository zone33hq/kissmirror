package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/server"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

// The acceptance tests of tunnel spec §14 against the real serve path: the
// configuration, the identities and the audit log are serve's own; only the
// dialler is the test's (hooks.tunnelDialer), so that fixture names resolve
// to the addresses each test needs while every connection lands on a
// fixture on loopback.

// fixtureNames are the names the fixture's certificate is valid for, with
// 127.0.0.1, which is also the tunnel listener's name under TLS.
var fixtureNames = []string{"api.test", "other.test", "office.test", "priv.test"}

// The addresses the rig's resolver answers. Public ones are TEST-NET
// addresses, which no rule of §7.2 refuses; echo.test's is the one the
// dial maps to the echo fixture rather than the HTTPS one.
var tunnelDNS = map[string][]netip.Addr{
	"api.test":    {netip.MustParseAddr("198.51.100.7")},
	"other.test":  {netip.MustParseAddr("198.51.100.8")},
	"office.test": {netip.MustParseAddr("198.51.100.9")},
	"echo.test":   {netip.MustParseAddr("198.51.100.50")},
	"loop.test":   {netip.MustParseAddr("127.0.0.1")},
	"meta.test":   {netip.MustParseAddr("169.254.169.254")},
	"priv.test":   {netip.MustParseAddr("10.0.0.1")},
}

type mapDNS map[string][]netip.Addr

func (m mapDNS) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if a, ok := m[host]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

// tunnelRig is the destination side: an HTTPS fixture that names the host
// it was asked for, a TCP echo fixture, the certificate both the HTTPS
// fixture and a TLS instance serve, and the dialler serve is given.
type tunnelRig struct {
	cert, key string
	pool      *x509.CertPool
	fixture   *httptest.Server
	echo      net.Listener
	dialer    *tunnel.Dialer

	mu     sync.Mutex
	dialed []string
}

func newTunnelRig(t *testing.T) *tunnelRig {
	t.Helper()
	r := &tunnelRig{}
	var pair tls.Certificate
	r.cert, r.key, pair, r.pool = writeTunnelCert(t)
	r.fixture = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		fmt.Fprintf(w, "fixture %s", req.Host)
	}))
	r.fixture.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	// A client that leaves after its CONNECT was refused is not a fixture
	// failure worth a line on standard error.
	r.fixture.Config.ErrorLog = log.New(io.Discard, "", 0)
	r.fixture.StartTLS()
	t.Cleanup(r.fixture.Close)
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r.echo = echo
	t.Cleanup(func() { echo.Close() })
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	r.dialer = &tunnel.Dialer{
		Resolver: mapDNS(tunnelDNS),
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			r.mu.Lock()
			r.dialed = append(r.dialed, addr)
			r.mu.Unlock()
			to := r.fixture.Listener.Addr().String()
			if strings.HasPrefix(addr, "198.51.100.50:") {
				to = r.echo.Addr().String()
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", to)
		},
	}
	return r
}

func (r *tunnelRig) dialledTo() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.dialed)
}

// writeTunnelCert writes a self-signed certificate for fixtureNames and
// 127.0.0.1, and returns its files, the pair and a pool that trusts it.
func writeTunnelCert(t *testing.T) (certFile, keyFile string, pair tls.Certificate, pool *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "kissmirror tunnel test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		DNSNames:              fixtureNames,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if pair, err = tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	pool.AppendCertsFromPEM(certPEM)
	return certFile, keyFile, pair, pool
}

// tunnelInstance is a running serve with its tunnel listener's address and
// the server itself, for the addresses of its other listeners.
type tunnelInstance struct {
	*instance
	tunnelAddr string
	srv        *server.Server
	events     *metrics.Events
}

// startTunnel runs serve on body with the rig's dialler.
func startTunnel(t *testing.T, data, body string, rig *tunnelRig) *tunnelInstance {
	t.Helper()
	ti := &tunnelInstance{}
	hooks := serveHooks{
		server: func(s *server.Server) { ti.srv, ti.tunnelAddr = s, s.TunnelAddr() },
		events: func(e *metrics.Events) { ti.events = e },
	}
	if rig != nil {
		hooks.tunnelDialer = rig.dialer
	}
	ti.instance = startServeHooks(t, data, body, hooks)
	return ti
}

// tunnelYAML is an instance with a tunnel listener; repos is the repos:
// block's body, indented by two spaces.
func tunnelYAML(data, extra, repos string) string {
	return fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
log: { requests: all }
tunnel:
  listen: "127.0.0.1:0"
%s
repos:
%s`, data, extra, repos)
}

const paymentsRepo = `  payments:
    format: tunnel
    hosts: [api.test, echo.test]
`

// mustRun runs an identity command and fails the test when it fails.
func mustRun(t *testing.T, in *instance, args ...string) string {
	t.Helper()
	code, out, errs := authRun(in, args...)
	if code != 0 {
		t.Fatalf("%v: %d\n%s%s", args, code, out, errs)
	}
	return strings.TrimSpace(out)
}

// serviceToken creates a service account in a new group with the grants
// given as repo, level pairs, and returns a token of it.
func serviceToken(t *testing.T, in *instance, sa, group string, grants ...string) string {
	t.Helper()
	mustRun(t, in, "group", "create", group)
	for i := 0; i+1 < len(grants); i += 2 {
		mustRun(t, in, "group", "grant", group, grants[i], grants[i+1])
	}
	mustRun(t, in, "sa", "create", sa)
	mustRun(t, in, "sa", "groups", sa, group)
	return mustRun(t, in, "token", "create", sa, "--name", "tunnel", "--expires", "30d")
}

// connectAnswer is what a proxy answered a CONNECT.
type connectAnswer struct {
	status int
	header http.Header
	body   string
	conn   net.Conn // open after a 200, closed otherwise
	br     *bufio.Reader
}

// rawConnect sends one CONNECT, with a Basic Proxy-Authorization when token
// is not empty, and reads the answer: what a client sees of a refusal,
// which Go's transport turns into a bare error.
func rawConnect(t *testing.T, addr, target, token string, tlsCfg *tls.Config) connectAnswer {
	t.Helper()
	var c net.Conn
	var err error
	if tlsCfg != nil {
		c, err = tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, tlsCfg)
	} else {
		c, err = net.DialTimeout("tcp", addr, 5*time.Second)
	}
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if token != "" {
		req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x:"+token)) + "\r\n"
	}
	if _, err := io.WriteString(c, req+"\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		c.Close()
		t.Fatalf("CONNECT %s: %v", target, err)
	}
	a := connectAnswer{status: resp.StatusCode, header: resp.Header}
	if resp.StatusCode == http.StatusOK {
		c.SetDeadline(time.Time{})
		a.conn, a.br = c, br
		t.Cleanup(func() { c.Close() })
		return a
	}
	b, _ := io.ReadAll(resp.Body)
	a.body = strings.TrimSpace(string(b))
	c.Close()
	return a
}

// proxyClient fetches through the tunnel listener as curl --proxy does;
// proxyURL may carry the token as its password.
func proxyClient(rig *tunnelRig, proxyURL string) *http.Client {
	u, _ := url.Parse(proxyURL)
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Proxy:             http.ProxyURL(u),
		TLSClientConfig:   &tls.Config{RootCAs: rig.pool},
		DisableKeepAlives: true,
	}}
}

func fetch(t *testing.T, c *http.Client, target string) (int, string) {
	t.Helper()
	resp, err := c.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// logLines are the JSON lines of the log with msg and every field given
// (key, value pairs) equal.
func logLines(log, msg string, fields ...any) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(log, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil || m["msg"] != msg {
			continue
		}
		ok := true
		for i := 0; i+1 < len(fields); i += 2 {
			if fmt.Sprint(m[fields[i].(string)]) != fmt.Sprint(fields[i+1]) {
				ok = false
			}
		}
		if ok {
			out = append(out, m)
		}
	}
	return out
}

// Acceptance 1: with no tunnel block, no port is added, and CONNECT on the
// main listener and on an oci repo's listener is answered as it always was:
// a 404, logged with its method.
func TestServeNoTunnelUnchanged(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	in := startTunnel(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
log: { requests: all }
repos:
  tools:
    format: raw
    upstreams: [{name: up, url: %q}]
  images:
    type: hosted
    format: oci
    listen: "127.0.0.1:0"
`, data, up.URL+"/"), nil)
	if in.tunnelAddr != "" {
		t.Errorf("TunnelAddr %q without a tunnel block", in.tunnelAddr)
	}
	if lines := logLines(in.log.String(), "listening", "tunnel", ""); len(logLines(in.log.String(), "listening")) == 0 || len(lines) != 0 {
		t.Errorf("listening lines name a tunnel listener:\n%s", in.log.String())
	}
	for _, addr := range []string{in.addr, in.srv.RepoAddr("images")} {
		a := rawConnect(t, addr, "api.test:443", "", nil)
		if a.status != http.StatusNotFound {
			t.Errorf("CONNECT on %s: %d %q", addr, a.status, a.body)
		}
	}
	eventually(t, "two CONNECT lines", func() bool {
		return len(logLines(in.log.String(), "request", "method", "CONNECT", "status", 404)) == 2
	})
}

// Acceptance 2, curl-like: a service account granted payments by name
// fetches the fixture through the tunnel listener; the same account is
// refused, with the reason, for a host in no tunnel repo. Run on a mirror
// with a tunnel repo, and on a gateway instance that has only the tunnel
// repo (§13.1).
func TestServeTunnelCurlLike(t *testing.T) {
	up := upstreamServing(t, nil)
	for name, repos := range map[string]string{
		"mirror":  paymentsRepo + fmt.Sprintf("  tools:\n    format: raw\n    upstreams: [{name: up, url: %q}]\n", up.URL+"/"),
		"gateway": paymentsRepo,
	} {
		t.Run(name, func(t *testing.T) {
			rig := newTunnelRig(t)
			data := t.TempDir()
			in := startTunnel(t, data, tunnelYAML(data, "", repos), rig)
			if in.tunnelAddr == "" {
				t.Fatal("no tunnel listener")
			}
			if len(logLines(in.log.String(), "listening", "tunnel", in.tunnelAddr)) != 1 {
				t.Errorf("no listening line for the tunnel listener:\n%s", in.log.String())
			}
			secret := serviceToken(t, in.instance, "ci", "payers", "payments", "read")
			c := proxyClient(rig, "http://x:"+secret+"@"+in.tunnelAddr)
			if st, body := fetch(t, c, "https://api.test/"); st != 200 || body != "fixture api.test" {
				t.Errorf("through the tunnel: %d %q", st, body)
			}
			a := rawConnect(t, in.tunnelAddr, "other.test:443", secret, nil)
			if a.status != http.StatusForbidden || a.body != "other.test:443 is not in any tunnel repo of this instance" {
				t.Errorf("other.test: %d %q", a.status, a.body)
			}
			// /_health still answers on the main listener of a gateway.
			if resp, _ := in.get("/_health"); resp.StatusCode != 200 {
				t.Errorf("/_health: %d", resp.StatusCode)
			}
		})
	}
}

// Acceptance 3: '*: read' never covers a tunnel repo; a grant by name,
// given while the instance runs, opens it at the next CONNECT.
func TestServeStarGrantDoesNotTunnel(t *testing.T) {
	rig := newTunnelRig(t)
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, "", paymentsRepo), rig)
	secret := serviceToken(t, in.instance, "ci", "readers", "*", "read")
	a := rawConnect(t, in.tunnelAddr, "api.test:443", secret, nil)
	if a.status != http.StatusForbidden || a.body != "ci may not open tunnels to api.test:443" {
		t.Errorf("with '*: read': %d %q", a.status, a.body)
	}
	mustRun(t, in.instance, "group", "grant", "readers", "payments", "read")
	if a := rawConnect(t, in.tunnelAddr, "api.test:443", secret, nil); a.status != http.StatusOK {
		t.Errorf("after the grant by name: %d %q", a.status, a.body)
	}
}

// Acceptance 4: a tokenless CONNECT needs a repo with clients, whatever
// anonymous is granted.
func TestServeAnonymousNeedsClients(t *testing.T) {
	rig := newTunnelRig(t)
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, "", paymentsRepo+`  office:
    format: tunnel
    hosts: [office.test]
    clients: [127.0.0.1]
`), rig)
	mustRun(t, in.instance, "group", "grant", "anonymous", "payments", "read")
	mustRun(t, in.instance, "group", "grant", "anonymous", "office", "read")
	a := rawConnect(t, in.tunnelAddr, "api.test:443", "", nil)
	if a.status != http.StatusProxyAuthRequired || a.header.Get("Proxy-Authenticate") != `Basic realm="KissMirror"` {
		t.Errorf("anonymous on payments: %d %v", a.status, a.header)
	}
	c := proxyClient(rig, "http://"+in.tunnelAddr)
	if st, body := fetch(t, c, "https://office.test/"); st != 200 || body != "fixture office.test" {
		t.Errorf("anonymous on office: %d %q", st, body)
	}
}

// Acceptance 5: names that resolve to loopback, link-local and private
// addresses are refused; the private one is served once the repo sets
// allow_private.
func TestServeAddressRules(t *testing.T) {
	repos := func(allow bool) string {
		return fmt.Sprintf(`  payments:
    format: tunnel
    allow_private: %t
    hosts: [loop.test, meta.test, priv.test]
`, allow)
	}
	rig := newTunnelRig(t)
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, "", repos(false)), rig)
	secret := serviceToken(t, in.instance, "ci", "payers", "payments", "read")
	for target, want := range map[string]string{
		"loop.test:443": "loop.test resolves to 127.0.0.1, a loopback address",
		"meta.test:443": "meta.test resolves to 169.254.169.254, a link-local address",
		"priv.test:443": "priv.test resolves to 10.0.0.1, a private address",
	} {
		if a := rawConnect(t, in.tunnelAddr, target, secret, nil); a.status != http.StatusForbidden || a.body != want {
			t.Errorf("%s: %d %q", target, a.status, a.body)
		}
	}
	if d := rig.dialledTo(); len(d) != 0 {
		t.Errorf("refused addresses were dialled: %v", d)
	}
	in.stop()

	data = t.TempDir()
	in = startTunnel(t, data, tunnelYAML(data, "", repos(true)), rig)
	secret = serviceToken(t, in.instance, "ci", "payers", "payments", "read")
	c := proxyClient(rig, "http://x:"+secret+"@"+in.tunnelAddr)
	if st, body := fetch(t, c, "https://priv.test/"); st != 200 || body != "fixture priv.test" {
		t.Errorf("priv.test with allow_private: %d %q", st, body)
	}
	if a := rawConnect(t, in.tunnelAddr, "loop.test:443", secret, nil); a.status != http.StatusForbidden {
		t.Errorf("loop.test with allow_private: %d %q", a.status, a.body)
	}
	if d := rig.dialledTo(); !slices.Equal(d, []string{"10.0.0.1:443"}) {
		t.Errorf("dialled %v, want only 10.0.0.1:443", d)
	}
}

// Acceptance 7: one request line per tunnel, with actor, host, address,
// duration and both byte counts; one line and one tunnel.refused record
// per refusal, with the same result.
func TestServeTunnelLogAndAudit(t *testing.T) {
	rig := newTunnelRig(t)
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, "", paymentsRepo), rig)
	secret := serviceToken(t, in.instance, "ci", "payers", "payments", "read")
	c := proxyClient(rig, "http://x:"+secret+"@"+in.tunnelAddr)
	if st, _ := fetch(t, c, "https://api.test/"); st != 200 {
		t.Fatalf("through the tunnel: %d", st)
	}
	eventually(t, "the tunnel's line", func() bool {
		return len(logLines(in.log.String(), "request", "result", "tunnel")) == 1
	})
	l := logLines(in.log.String(), "request", "result", "tunnel")[0]
	if l["actor"] != "ci" || l["host"] != "api.test" || l["address"] != "198.51.100.7:443" || l["repo"] != "payments" ||
		l["status"] != float64(200) || l["duration_ms"] == nil || l["bytes_in"].(float64) <= 0 || l["bytes_out"].(float64) <= 0 {
		t.Errorf("tunnel line %v", l)
	}

	if a := rawConnect(t, in.tunnelAddr, "other.test:443", secret, nil); a.status != http.StatusForbidden {
		t.Fatalf("other.test: %d", a.status)
	}
	stranger := serviceToken(t, in.instance, "stranger", "nobody")
	if a := rawConnect(t, in.tunnelAddr, "api.test:443", stranger, nil); a.status != http.StatusForbidden {
		t.Fatalf("stranger: %d", a.status)
	}
	for _, result := range []string{"denied_host", "denied_actor"} {
		eventually(t, "the "+result+" line", func() bool {
			return len(logLines(in.log.String(), "request", "result", result)) == 1
		})
	}
	_, out, errs := authRun(in.instance, "audit", "--action", "tunnel.refused", "--json")
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var r struct {
			Actor, Target string
			Detail        map[string]any
		}
		if json.Unmarshal([]byte(line), &r) != nil {
			continue
		}
		got = append(got, fmt.Sprintf("%s %s %v %v", r.Actor, r.Target, r.Detail["result"], r.Detail["host"]))
	}
	slices.Sort(got)
	// The host is checked before the credentials (§6.2, ruling 11): a
	// denied_host is refused before anyone is authenticated, so its record
	// names no account. Its target is "tunnel:" alone, the host the
	// client chose in the detail; a listed host's is the matching entry
	// (tunnel spec §18.7).
	want := []string{"anonymous tunnel: denied_host other.test:443", "stranger tunnel:api.test:443 denied_actor api.test:443"}
	if !slices.Equal(got, want) {
		t.Errorf("audit %q, want %q\n%s%s", got, want, out, errs)
	}
}

// Acceptance 8 and the other start-up warnings, in the log and as events:
// a tunnel host an enabled upstream also reaches, the plain-HTTP listener,
// and anonymous granted a tunnel repo that sets no clients.
func TestServeTunnelWarnings(t *testing.T) {
	data := t.TempDir()
	body := tunnelYAML(data, "", `  payments:
    format: tunnel
    hosts: [pypi.test]
  pypi:
    format: pypi
    upstreams: [{name: up, url: "https://pypi.test/simple/"}]
`)
	in := startTunnel(t, data, body, nil)
	mustRun(t, in.instance, "group", "grant", "anonymous", "payments", "read")
	in.stop()
	in = startTunnel(t, data, body, nil)
	for _, msg := range []string{
		"clients allowed to tunnel to pypi.test bypass the cache and the firewall of repo pypi",
		"the tunnel listener is plain HTTP: every token sent to it crosses the network in clear; set tls, or restrict tunnel repos with clients and grant them to anonymous",
		"anonymous is granted tunnel repo payments, which sets no clients: requests without credentials are refused (tunnel spec §6.3)",
	} {
		if len(logLines(in.log.String(), msg, "level", "WARN", "repo", "payments")) != 1 {
			t.Errorf("no warning %q:\n%s", msg, in.log.String())
		}
		if !slices.ContainsFunc(in.events.Recent(), func(e metrics.Event) bool {
			return e.Level == "warn" && e.Repo == "payments" && e.Message == msg
		}) {
			t.Errorf("no event %q: %v", msg, in.events.Recent())
		}
	}
}

// §5.2: with tls set, the tunnel listener speaks TLS, ALPN http/1.1 only,
// and a client with an https:// proxy URL tunnels through it.
func TestServeTunnelTLS(t *testing.T) {
	rig := newTunnelRig(t)
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, fmt.Sprintf("tls: { cert: %q, key: %q }", rig.cert, rig.key), paymentsRepo), rig)
	secret := serviceToken(t, in.instance, "ci", "payers", "payments", "read")
	c := proxyClient(rig, "https://x:"+secret+"@"+in.tunnelAddr)
	if st, body := fetch(t, c, "https://api.test/"); st != 200 || body != "fixture api.test" {
		t.Errorf("through the TLS listener: %d %q", st, body)
	}
	conn, err := tls.Dial("tcp", in.tunnelAddr, &tls.Config{RootCAs: rig.pool, NextProtos: []string{"h2", "http/1.1"}})
	if err != nil {
		t.Fatal(err)
	}
	if p := conn.ConnectionState().NegotiatedProtocol; p != "http/1.1" {
		t.Errorf("ALPN %q", p)
	}
	conn.Close()
	if conn, err := tls.Dial("tcp", in.tunnelAddr, &tls.Config{RootCAs: rig.pool, NextProtos: []string{"h2"}}); err == nil {
		conn.Close()
		t.Error("an h2-only client completed the handshake")
	}
	if strings.Contains(in.log.String(), "the tunnel listener is plain HTTP") {
		t.Error("the plain-HTTP warning with tls set")
	}
}

// echoes reports whether an open tunnel to the echo fixture still carries
// bytes both ways.
func echoes(a connectAnswer) bool {
	a.conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer a.conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(a.conn, "ping\n"); err != nil {
		return false
	}
	line, err := a.br.ReadString('\n')
	return err == nil && line == "ping\n"
}

// closedWithin reports whether the tunnel's conn is closed by the far end
// within d.
func closedWithin(a connectAnswer, d time.Duration) bool {
	a.conn.SetReadDeadline(time.Now().Add(d))
	_, err := a.br.ReadByte()
	var ne net.Error
	return err != nil && !(errors.As(err, &ne) && ne.Timeout())
}

// §8.3: a signal stops the tunnel listener at once; an open tunnel keeps
// relaying for shutdown_drain plus the grace, then is closed; a second
// signal closes it at once.
func TestServeTunnelDrain(t *testing.T) {
	saved := shutdownGrace
	t.Cleanup(func() { shutdownGrace = saved })
	shutdownGrace = time.Second

	wait := func(t *testing.T, in *tunnelInstance) {
		t.Helper()
		select {
		case code := <-in.code:
			in.stopped, in.exit = true, code
			if code != 0 {
				t.Errorf("exit %d: %s", code, in.log.String())
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("serve did not stop: %s", in.log.String())
		}
	}

	t.Run("drain", func(t *testing.T) {
		rig := newTunnelRig(t)
		data := t.TempDir()
		in := startTunnel(t, data, strings.Replace(tunnelYAML(data, "", paymentsRepo), "shutdown_drain: 0s", "shutdown_drain: 1s", 1), rig)
		secret := serviceToken(t, in.instance, "ci", "payers", "payments", "read")
		open := rawConnect(t, in.tunnelAddr, "echo.test:443", secret, nil)
		if open.status != 200 || !echoes(open) {
			t.Fatalf("the tunnel before the signal: %d", open.status)
		}
		start := time.Now()
		in.signal <- syscall.SIGTERM
		eventually(t, "the tunnel listener to stop accepting", func() bool {
			c, err := net.DialTimeout("tcp", in.tunnelAddr, time.Second)
			if err != nil {
				return true
			}
			c.Close()
			return false
		})
		if !echoes(open) {
			t.Error("the open tunnel stopped relaying during the drain")
		}
		if !closedWithin(open, 15*time.Second) {
			t.Fatal("the open tunnel was not closed after the drain and the grace")
		}
		if took := time.Since(start); took < 2*time.Second-100*time.Millisecond {
			t.Errorf("closed after %v, before shutdown_drain + grace", took)
		}
		wait(t, in)
		if len(logLines(in.log.String(), "request", "result", "tunnel", "repo", "payments")) != 1 {
			t.Errorf("no line for the tunnel cut at shutdown:\n%s", in.log.String())
		}
	})

	t.Run("second signal", func(t *testing.T) {
		shutdownGrace = time.Minute
		rig := newTunnelRig(t)
		data := t.TempDir()
		in := startTunnel(t, data, strings.Replace(tunnelYAML(data, "", paymentsRepo), "shutdown_drain: 0s", "shutdown_drain: 10m", 1), rig)
		secret := serviceToken(t, in.instance, "ci", "payers", "payments", "read")
		open := rawConnect(t, in.tunnelAddr, "echo.test:443", secret, nil)
		if open.status != 200 {
			t.Fatalf("CONNECT: %d", open.status)
		}
		in.signal <- syscall.SIGTERM
		if !echoes(open) {
			t.Fatal("the open tunnel stopped relaying during the drain")
		}
		in.signal <- syscall.SIGTERM
		if !closedWithin(open, 5*time.Second) {
			t.Fatal("the second signal did not close the open tunnel")
		}
		wait(t, in)
	})
}

// A tunnel repo is inert in the cache machinery: cleanup runs, status lists
// it, purge and invalidate refuse it with RefuseTunnel's sentence, nothing
// is created for it in the store, and the admin UI's objects page offers it
// to no one, while the dashboard and /_status show it to admins.
func TestServeTunnelRepoInert(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "a"})
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte(uiPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, fmt.Sprintf("admin_ui: { password_file: %q }", pw),
		paymentsRepo+fmt.Sprintf("  tools:\n    format: raw\n    upstreams: [{name: up, url: %q}]\n", up.URL+"/")), newTunnelRig(t))
	if resp, _ := in.get("/tools/a.txt"); resp.StatusCode != 200 {
		t.Fatalf("a mirror beside the tunnel repo: %d", resp.StatusCode)
	}
	if resp, body := in.get("/payments/x"); resp.StatusCode == http.StatusOK {
		t.Errorf("/payments/x on the main listener: %d %q", resp.StatusCode, body)
	}
	// The index of a fresh data directory is built after the start: cleanup
	// answers "being rebuilt" until it is ready, whatever the repos.
	var code int
	var out, errs string
	eventually(t, "admin cleanup to run", func() bool {
		code, out, errs = runCLI("admin", "cleanup", "--admin", "http://"+in.adminAddr)
		return code == 0 || !strings.Contains(errs, "being rebuilt")
	})
	if code != 0 {
		t.Errorf("admin cleanup: %d\n%s%s", code, out, errs)
	}
	// The admin socket acts as root: visibility is not egress (tunnel
	// spec §18.4), so its status lists the tunnel repo, which root still
	// cannot open a tunnel through.
	if code, out, errs := runCLI("admin", "status", "--admin", "http://"+in.adminAddr); code != 0 ||
		!strings.Contains(out, `"name": "tools"`) || !strings.Contains(out, `"name": "payments"`) {
		t.Errorf("admin status: %d\n%s%s", code, out, errs)
	}
	for op, args := range map[string][]string{
		"purge":      {"admin", "purge", "--all", "payments"},
		"invalidate": {"admin", "invalidate", "payments"},
	} {
		code, out, errs := runCLI(append(args, "--admin", "http://"+in.adminAddr)...)
		if want := op + " does not apply to tunnel repo payments: it holds no object"; code != 1 || !strings.Contains(errs, want) {
			t.Errorf("admin %s: %d\n%s%s", op, code, out, errs)
		}
	}

	b := newBrowser(t, in.instance)
	wantRedirect(t, "sign-in", b.signIn(uiPassword), "/")
	if resp, body := b.get("/_admin/objects"); resp.StatusCode != 200 || strings.Contains(body, "payments") {
		t.Errorf("objects page: %d, lists payments: %v", resp.StatusCode, strings.Contains(body, "payments"))
	}
	// Root, signed in, sees the tunnel repo on the dashboard and in
	// /_status; anonymous, reading every mirror through '*', does not.
	for _, path := range []string{"/", "/_status"} {
		if resp, body := b.get(path); resp.StatusCode != 200 || !strings.Contains(body, "payments") {
			t.Errorf("%s signed in: %d, shows payments: %v", path, resp.StatusCode, strings.Contains(body, "payments"))
		}
		if resp, body := in.get(path); resp.StatusCode != 200 || strings.Contains(body, "payments") {
			t.Errorf("%s signed out: %d, shows payments: %v", path, resp.StatusCode, strings.Contains(body, "payments"))
		}
	}

	// An admin who is granted the tunnel repo by name reads it, but it holds
	// no object: the objects page offers it to no one.
	mustRun(t, in.instance, "group", "create", "payers")
	mustRun(t, in.instance, "group", "grant", "payers", "payments", "read")
	withStdin(t, "a-long-password-for-ops\n", false, func() {
		mustRun(t, in.instance, "user", "create", "ops", "--password-stdin")
	})
	mustRun(t, in.instance, "user", "groups", "ops", "admins", "payers")
	ops := newBrowser(t, in.instance)
	if resp, _ := ops.post("/_admin/login", url.Values{"name": {"ops"}, "password": {"a-long-password-for-ops"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ops sign-in: %d", resp.StatusCode)
	}
	// The password an admin set is a one-time one (auth spec §7.1).
	_, page := ops.get("/_admin/account")
	if resp, _ := ops.post("/_admin/account", url.Values{"csrf": {csrfOf(t, page)}, "do": {"password"},
		"old": {"a-long-password-for-ops"}, "new": {"another-long-password"}, "repeat": {"another-long-password"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ops password change: %d", resp.StatusCode)
	}
	if resp, body := ops.get("/_admin/objects"); resp.StatusCode != 200 || !strings.Contains(body, "tools") || strings.Contains(body, "payments") {
		t.Errorf("objects page for ops: %d, lists payments: %v", resp.StatusCode, strings.Contains(body, "payments"))
	}
	if resp, _ := ops.get("/"); resp.StatusCode != 200 {
		t.Errorf("/ for ops: %d", resp.StatusCode)
	}
	in.stop()

	filepath.WalkDir(data, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "payments" {
			t.Errorf("the store holds %s for the tunnel repo", p)
		}
		return nil
	})
}

// The card's figures are wired through serve (tunnel spec §9.4, §19.2): once
// one CONNECT went through the tunnel listener, an admin's /_status shows
// the tunnel open and opened while it relays, and opened still once it has
// ended, with its bytes.
func TestServeTunnelStatusFigures(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte(uiPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rig := newTunnelRig(t)
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, fmt.Sprintf("admin_ui: { password_file: %q }", pw), paymentsRepo), rig)
	secret := serviceToken(t, in.instance, "ci", "payers", "payments", "read")
	b := newBrowser(t, in.instance)
	wantRedirect(t, "sign-in", b.signIn(uiPassword), "/")
	figures := func() *dashboard.TunnelDoc {
		t.Helper()
		resp, body := b.get("/_status")
		var doc dashboard.StatusDoc
		if resp.StatusCode != 200 || json.Unmarshal([]byte(body), &doc) != nil {
			t.Fatalf("/_status: %d %s", resp.StatusCode, body)
		}
		for _, r := range doc.Repos {
			if r.Name == "payments" {
				if r.Type != "tunnel" || r.Tunnel == nil {
					t.Fatalf("payments in /_status: %+v", r)
				}
				return r.Tunnel
			}
		}
		t.Fatalf("no payments in /_status:\n%s", body)
		return nil
	}

	a := rawConnect(t, in.tunnelAddr, "echo.test:443", secret, nil)
	if a.status != http.StatusOK || !echoes(a) {
		t.Fatalf("CONNECT echo.test: %d %q", a.status, a.body)
	}
	if f := figures(); f.Open != 1 || f.Opened24h != 1 {
		t.Errorf("while the tunnel is open: %+v", f)
	}
	a.conn.Close()
	// The tunnel leaves the open list a moment before its record, which
	// carries the bytes, is observed: wait for both.
	var f *dashboard.TunnelDoc
	eventually(t, "the tunnel to end", func() bool { f = figures(); return f.Open == 0 && f.BytesIn24h > 0 })
	if f.Opened24h != 1 || f.BytesIn24h == 0 || f.BytesOut24h == 0 {
		t.Errorf("after the tunnel ended: %+v", f)
	}
}
