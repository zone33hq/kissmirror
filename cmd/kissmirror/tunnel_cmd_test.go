package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin/authapi"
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
// as `admin ls` writes them. A tunnel of anonymous with no byte moved is a
// line like the others.
func TestTunnelLs(t *testing.T) {
	url := socketAnswering(t, authapi.TunnelsResult{Listener: true, Tunnels: []authapi.TunnelDoc{
		{ID: 3, Repo: "egress", Host: "github.com", Port: 443, Actor: "ci", Token: "t_abc", Client: "10.0.0.2",
			AgeSeconds: 3720, BytesIn: 1 << 20, BytesOut: 3 << 19},
		{ID: 8, Repo: "egress", Host: "acme.test", Port: 443, Actor: "anonymous", Client: "10.0.0.7", AgeSeconds: 5},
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
	if got := strings.Join(strings.Fields(lines[1]), " "); got != "egress github.com ci 10.0.0.2 1h2m 1.0 MiB 1.5 MiB" {
		t.Errorf("first line: %q", got)
	}
	if got := strings.Join(strings.Fields(lines[2]), " "); got != "egress acme.test anonymous 10.0.0.7 5s 0 B 0 B" {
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
	if len(lines) != 2 || strings.Join(strings.Fields(lines[1])[:4], " ") != "office office.test anonymous 127.0.0.1" ||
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
