package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// An apt repo is served by the binary (apt spec §4): a file beside the
// archive comes through it, a write is refused as on a read-only mirror, and
// the apt guides are listed and rendered with the others.
func TestServeAPT(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/linux/ubuntu/gpg": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n"})
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
apt: { index_cache: 1MiB }
repos:
  docker-ce:
    format: apt
    upstreams:
      - preset: download.docker.com
        url: %q
`, data, up.URL+"/linux/")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	in := &instance{
		t: t, data: data, configPath: cfg, signal: make(chan os.Signal, 2), code: make(chan int, 1),
		out: &syncBuffer{}, log: &syncBuffer{},
	}
	ready := make(chan string, 1)
	go func() {
		in.code <- serveWith([]string{"--config", cfg, "--allow-case-insensitive-fs"}, in.out, in.log, serveHooks{
			signals: in.signal,
			ready:   func(addr, _ string) { ready <- addr },
		})
	}()
	select {
	case in.addr = <-ready:
	case code := <-in.code:
		t.Fatalf("serve exited with %d before listening: %s", code, in.log.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve never reported an address")
	}
	t.Cleanup(func() { in.stop() })

	if resp, body := in.get("/docker-ce/ubuntu/gpg"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "-----BEGIN PGP") {
		t.Errorf("the key through the mirror: %d %q", resp.StatusCode, body)
	}
	req, _ := http.NewRequest(http.MethodPut, "http://"+in.addr+"/docker-ce/ubuntu/gpg", strings.NewReader("x"))
	if resp, err := harnessClient.Do(req); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("a write: %v, %v", resp, err)
	} else {
		resp.Body.Close()
	}
	if resp, body := in.get("/_guides/"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/_guides/docker-ce/docker-ce") {
		t.Errorf("the guides index: %d", resp.StatusCode)
	}
	if resp, body := in.get("/_guides/docker-ce/docker-ce"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "http://"+in.addr+"/docker-ce/") {
		t.Errorf("the docker-ce guide: %d", resp.StatusCode)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}

// client-config prints the apt guides like any other format's, for the
// configuration it reads: listed alone, debian's guide leaves the security
// line on Debian's servers and says which repo to list to mirror it; listed
// with debian-security, the guide sends that line to the mirror too.
func TestClientConfigAPT(t *testing.T) {
	for _, c := range []struct {
		name, repos string
		want, never []string
	}{
		{"debian alone", "  debian:\n",
			[]string{"http://127.0.0.1:8080/debian", "/etc/apt/sources.list.d/debian.sources",
				"# Security updates stay on Debian's own servers: add debian-security: under repos: to mirror them."},
			[]string{"http://127.0.0.1:8080/debian-security"}},
		{"debian with its security", "  debian:\n  debian-security:\n",
			[]string{"http://127.0.0.1:8080/debian", "http://127.0.0.1:8080/debian-security", "/etc/apt/sources.list.d/debian.sources"},
			[]string{"under repos: to mirror"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "kissmirror.yaml")
			body := fmt.Sprintf("listen: \"127.0.0.1:8080\"\ndata: %q\nrepos:\n%s", t.TempDir(), c.repos)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			code, out, errs := runCLI("client-config", "debian", "--env", "debian", "--config", path)
			if code != 0 {
				t.Fatalf("code %d, stderr %q", code, errs)
			}
			for _, want := range c.want {
				if !strings.Contains(out, want) {
					t.Errorf("the guide does not contain %q:\n%s", want, out)
				}
			}
			for _, never := range c.never {
				if strings.Contains(out, never) {
					t.Errorf("the guide contains %q:\n%s", never, out)
				}
			}
		})
	}
}

// A distribution's archive listed without a companion starts, with one
// warning line and one event per missing companion (apt spec §9.1): its
// guide leaves that line on the upstream, which the operator should learn
// at start rather than from a machine that never took a security update
// from the mirror. Listed with them, or a third party's repo, says nothing.
func TestWarnAPTWithoutCompanions(t *testing.T) {
	apt := func(name, preset string) *config.Repo {
		return &config.Repo{Name: name, Format: config.FormatAPT, Upstreams: []*config.Upstream{{Name: preset, Preset: preset}}}
	}
	deb, debSec := apt("debian", "deb.debian.org"), apt("debian-security", "deb.debian.org-security")
	ubu, ubuSec, ubuPorts := apt("ubuntu", "archive.ubuntu.com"), apt("ubuntu-security", "security.ubuntu.com"), apt("ubuntu-ports", "ports.ubuntu.com")
	for _, tc := range []struct {
		name   string
		repos  []*config.Repo
		warned [][2]string // repo and sentence, in order
	}{
		{"debian alone", []*config.Repo{deb}, [][2]string{
			{"debian", "the debian repo is listed without debian-security: its guide sends security updates straight to the upstream"}}},
		{"debian with its security", []*config.Repo{deb, debSec}, nil},
		{"ubuntu alone", []*config.Repo{ubu}, [][2]string{
			{"ubuntu", "the ubuntu repo is listed without ubuntu-security: its guide sends security updates straight to the upstream"},
			{"ubuntu", "the ubuntu repo is listed without ubuntu-ports: its guide sends arm64 and the other ports straight to the upstream"}}},
		{"ubuntu with both", []*config.Repo{ubu, ubuSec, ubuPorts}, nil},
		{"a third party", []*config.Repo{apt("docker-ce", "download.docker.com")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged syncBuffer
			events := metrics.NewEvents()
			warnAPTWithoutCompanions(&config.Config{Repos: tc.repos}, slog.New(slog.NewJSONHandler(&logged, nil)), events)
			if len(tc.warned) == 0 {
				if logged.String() != "" || len(events.Recent()) != 0 {
					t.Fatalf("warned: log %q, events %+v", logged.String(), events.Recent())
				}
				return
			}
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			got := events.Recent()
			if len(lines) != len(tc.warned) || len(got) != len(tc.warned) {
				t.Fatalf("%d log lines and %d events, want %d: %s", len(lines), len(got), len(tc.warned), logged.String())
			}
			for i, w := range tc.warned {
				if !strings.Contains(lines[i], `"level":"WARN"`) || !strings.Contains(lines[i], w[1]) ||
					!strings.Contains(lines[i], `"repo":"`+w[0]+`"`) {
					t.Errorf("log line %d: %s", i, lines[i])
				}
				// Recent is newest first.
				if ev := got[len(got)-1-i]; ev.Level != "warn" || ev.Repo != w[0] || ev.Message != w[1] {
					t.Errorf("event %d: %+v", i, ev)
				}
			}
		})
	}
}
