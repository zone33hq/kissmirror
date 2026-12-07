package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin/authapi"
	"github.com/zone33hq/kissmirror/internal/auth"
)

// socketAnswering is an admin socket whose /tunnels says res.
func socketAnswering(t *testing.T, res authapi.TunnelsResult) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != authapi.PathTunnels || r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// `tunnel ls` prints one line per open tunnel (tunnel spec §9.4): the columns
// an operator looks at when a token has been revoked, ages as 1h2m and bytes
// as `admin ls` writes them, the target as host:port like the admin UI's
// page. A tunnel of anonymous with no byte moved is a line like the others.
func TestTunnelLs(t *testing.T) {
	url := socketAnswering(t, authapi.TunnelsResult{Listener: true, Tunnels: []authapi.TunnelDoc{
		{ID: 3, Repo: "egress", Host: "github.com", Port: 443, Actor: "ci", Token: "t_abc", Client: "10.0.0.2",
			AgeSeconds: 3720, BytesIn: 1 << 20, BytesOut: 3 << 19},
		{ID: 8, Repo: "egress", Host: "acme.test", Port: 14000, Actor: "anonymous", Client: "10.0.0.7", AgeSeconds: 5},
	}})
	code, out, errs := runCLI("tunnel", "ls", "--admin", url)
	if code != 0 {
		t.Fatalf("code %d: %s", code, errs)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("output:\n%s", out)
	}
	if got := strings.Fields(lines[0]); strings.Join(got, " ") != "REPO HOST ACTOR CLIENT AGE IN OUT" {
		t.Errorf("header: %q", lines[0])
	}
	if got := strings.Join(strings.Fields(lines[1]), " "); got != "egress github.com:443 ci 10.0.0.2 1h2m 1.0 MiB 1.5 MiB" {
		t.Errorf("first line: %q", got)
	}
	if got := strings.Join(strings.Fields(lines[2]), " "); got != "egress acme.test:14000 anonymous 10.0.0.7 5s 0 B 0 B" {
		t.Errorf("anonymous line: %q", got)
	}
}

func TestTunnelLsEmpty(t *testing.T) {
	url := socketAnswering(t, authapi.TunnelsResult{Listener: true})
	code, out, errs := runCLI("tunnel", "ls", "--admin", url)
	if code != 0 || strings.TrimSpace(out) != "no open tunnel" {
		t.Fatalf("code %d, out %q, err %q", code, out, errs)
	}
}

func TestTunnelLsWithoutListener(t *testing.T) {
	url := socketAnswering(t, authapi.TunnelsResult{})
	code, out, errs := runCLI("tunnel", "ls", "--admin", url)
	if code != 0 || strings.TrimSpace(out) != "no tunnel listener is configured" {
		t.Fatalf("code %d, out %q, err %q", code, out, errs)
	}
}

func TestTunnelUsage(t *testing.T) {
	if code, _, errs := runCLI("tunnel"); code != 2 || !strings.Contains(errs, "kissmirror tunnel <command>") {
		t.Errorf("no subcommand: %d %q", code, errs)
	}
	if code, _, _ := runCLI("tunnel", "ls", "extra", "--admin", "http://127.0.0.1:1"); code != 2 {
		t.Errorf("extra argument: %d", code)
	}
}

// Against the real serve path: no tunnel listener says so, with exit 0; with
// one, an open tunnel of anonymous that has moved no byte is listed, and gone
// from the list once it closes (tunnel spec §8.4, §9.4).
func TestServeTunnelLs(t *testing.T) {
	up := upstreamServing(t, nil)
	plain := startServe(t, t.TempDir(), up.URL)
	if code, out, errs := authRun(plain, "tunnel", "ls"); code != 0 || strings.TrimSpace(out) != "no tunnel listener is configured" {
		t.Errorf("no listener: %d %q %q", code, out, errs)
	}

	rig := newTunnelRig(t)
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, "", `  office:
    format: tunnel
    hosts: [office.test]
    clients: [127.0.0.1]
`), rig)
	mustRun(t, in.instance, "group", "grant", "anonymous", "office", "read")
	if out := mustRun(t, in.instance, "tunnel", "ls"); out != "no open tunnel" {
		t.Errorf("empty: %q", out)
	}
	a := rawConnect(t, in.tunnelAddr, "office.test:443", "", nil)
	if a.status != http.StatusOK {
		t.Fatalf("CONNECT: %d %s", a.status, a.body)
	}
	out := mustRun(t, in.instance, "tunnel", "ls")
	lines := strings.Split(out, "\n")
	if len(lines) != 2 || strings.Join(strings.Fields(lines[1])[:4], " ") != "office office.test:443 anonymous 127.0.0.1" ||
		!strings.HasSuffix(strings.Join(strings.Fields(lines[1]), " "), "0 B 0 B") {
		t.Errorf("one tunnel:\n%s", out)
	}
	a.conn.Close()
	deadline := time.Now().Add(5 * time.Second)
	for mustRun(t, in.instance, "tunnel", "ls") != "no open tunnel" {
		if time.Now().After(deadline) {
			t.Fatal("the closed tunnel is still listed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// `tunnel check` against the real serve path (tunnel spec §9.4): the line of
// a candidate names the rule that refused, the verdict names the repo that
// allows, and an --as that names no account, a token id among them, is a
// one-line error with exit 2.
func TestServeTunnelCheck(t *testing.T) {
	data := t.TempDir()
	in := startTunnel(t, data, tunnelYAML(data, "", paymentsRepo+`  object-storage:
    format: tunnel
    hosts: [s3.test]
    clients: [10.1.0.0/16]
`), nil)
	ci := serviceToken(t, in.instance, "ci", "readers", "*", "read")
	serviceToken(t, in.instance, "billing", "pay", "payments", "read", "object-storage", "read")

	code, out, errs := authRun(in.instance, "tunnel", "check", "api.test", "--as", "ci")
	if code != 0 || !strings.Contains(out, "payments: a '*' grant never covers a tunnel repo; grant payments by name") ||
		!strings.Contains(out, "refused (denied_actor): ci may not open tunnels to api.test:443") {
		t.Errorf("'*' grant: %d\n%s%s", code, out, errs)
	}
	code, out, errs = authRun(in.instance, "tunnel", "check", "api.test:443", "--as", "billing", "--from", "192.0.2.1")
	if code != 0 || !strings.Contains(out, "allowed, through payments") {
		t.Errorf("granted: %d\n%s%s", code, out, errs)
	}
	code, out, errs = authRun(in.instance, "tunnel", "check", "s3.test", "--as", "billing", "--from", "10.9.9.9")
	if code != 0 || !strings.Contains(out, "10.9.9.9 is not in its clients (10.1.0.0/16)") {
		t.Errorf("clients: %d\n%s%s", code, out, errs)
	}
	code, out, errs = authRun(in.instance, "tunnel", "check", "evil.test")
	if code != 0 || !strings.Contains(out, "refused (denied_host): evil.test:443 is not in any tunnel repo") {
		t.Errorf("no candidate: %d\n%s%s", code, out, errs)
	}

	for _, as := range []string{"nobody", auth.TokenID(ci), "two\nlines"} {
		code, out, errs = authRun(in.instance, "tunnel", "check", "api.test", "--as", as)
		if code != 2 || out != "" || strings.Count(errs, "\n") != 1 || !strings.HasPrefix(errs, "kissmirror: ") {
			t.Errorf("--as %s: %d %q %q", as, code, out, errs)
		}
	}
	if _, _, errs := authRun(in.instance, "tunnel", "check", "api.test", "--as", "nobody"); !strings.Contains(errs, `no user or service account named "nobody"`) {
		t.Errorf("unknown: %q", errs)
	}
	if _, _, errs := authRun(in.instance, "tunnel", "check", "api.test", "--as", auth.TokenID(ci)); !strings.Contains(errs, "is a token id") {
		t.Errorf("token id: %q", errs)
	}
	if code, _, errs := authRun(in.instance, "tunnel", "check", "api.test", "--from", "nope"); code != 2 || strings.Count(errs, "\n") != 1 {
		t.Errorf("--from: %d %q", code, errs)
	}
	if code, _, _ := authRun(in.instance, "tunnel", "check"); code != 2 {
		t.Errorf("no host: %d", code)
	}
}

// With the admin socket unreachable, `tunnel check` reads the configuration
// alone and says that grants were not consulted (§9.4).
func TestTunnelCheckOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	y := `admin_listen: "127.0.0.1:1"
data: ` + filepath.Join(dir, "data") + `
tunnel: { listen: "127.0.0.1:3128" }
repos:
  object-storage: { format: tunnel, hosts: [s3.test], clients: [10.1.0.0/16] }
`
	if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("tunnel", "check", "s3.test", "--as", "ci", "--from", "10.9.9.9", "--config", path)
	if code != 0 || !strings.Contains(out, "object-storage: 10.9.9.9 is not in its clients (10.1.0.0/16); grants not consulted") ||
		!strings.Contains(out, "the admin socket is unreachable: grants were not consulted") {
		t.Errorf("%d\n%s%s", code, out, errs)
	}
}

// The offline fallback needs the configuration: when it cannot be read
// either, both failures are said, not the socket's alone.
func TestTunnelCheckOfflineNoConfig(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.yaml")
	code, out, errs := runCLI("tunnel", "check", "s3.test", "--admin", "http://127.0.0.1:1", "--config", missing)
	if code != 1 || out != "" || !strings.Contains(errs, "127.0.0.1:1") || !strings.Contains(errs, "absent.yaml") ||
		strings.Count(errs, "\n") != 1 {
		t.Errorf("%d %q %q", code, out, errs)
	}
}

// An --as with a newline is one line of error, offline too.
func TestTunnelCheckOfflineBadName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	y := `admin_listen: "127.0.0.1:1"
data: ` + filepath.Join(dir, "data") + `
tunnel: { listen: "127.0.0.1:3128" }
repos:
  object-storage: { format: tunnel, hosts: [s3.test] }
`
	if err := os.WriteFile(path, []byte(y), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("tunnel", "check", "s3.test", "--as", "x\ny", "--config", path)
	if code != 2 || out != "" || errs != "kissmirror: no user or service account named \"x\\ny\"\n" {
		t.Errorf("%d %q %q", code, out, errs)
	}
}
