package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An apt repo is served by the binary (apt spec §4): a file beside the
// archive comes through it, a write is refused as on a read-only mirror, and
// the apt guides are listed and rendered with the others.
func TestServeAPT(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/linux/ubuntu/gpg": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n"})
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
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

// client-config prints the apt guides like any other format's.
func TestClientConfigAPT(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:8080"
data: %q
repos:
  debian:
    format: apt
    upstreams: [{preset: deb.debian.org}]
`, t.TempDir())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("client-config", "debian", "--env", "debian", "--config", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"http://127.0.0.1:8080/debian", "http://127.0.0.1:8080/debian-security", "/etc/apt/sources.list.d/debian.sources"} {
		if !strings.Contains(out, want) {
			t.Errorf("the guide does not contain %q:\n%s", want, out)
		}
	}
}
