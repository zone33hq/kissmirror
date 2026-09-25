package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The built-in oci repos are served by the binary as it ships (OCI spec
// §5.1) once listed by name: the configuration starts, /v2/ answers as a
// registry does on the main listener, and a repo's own listener (§4.4) is
// bound, logged and served.
func TestServeOCI(t *testing.T) {
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  pypi:
  docker:
    listen: "127.0.0.1:0"
  ghcr:
  k8s:
`, data)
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

	for _, path := range []string{"/v2/", "/v2/ghcr/", "/v2/k8s/"} {
		resp, body := in.get(path)
		if resp.StatusCode != 200 || body != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
			t.Errorf("GET %s: %d %q", path, resp.StatusCode, body)
		}
	}
	// The pypi guides still come with the oci ones.
	if resp, body := in.get("/_guides/"); resp.StatusCode != 200 || !strings.Contains(body, "/_guides/docker/dockerd") ||
		!strings.Contains(body, "/_guides/pypi/pip") {
		t.Errorf("the guides index: %d", resp.StatusCode)
	}

	// The repo listener's address is in the log, one line per listener.
	repoAddr := ""
	scanner := bufio.NewScanner(strings.NewReader(in.log.String()))
	for scanner.Scan() {
		var line struct{ Msg, Repo, Addr string }
		if json.Unmarshal(scanner.Bytes(), &line) == nil && line.Msg == "listening" && line.Repo == "docker" {
			repoAddr = line.Addr
		}
	}
	if repoAddr == "" {
		t.Fatalf("no listening line for the docker repo:\n%s", in.log.String())
	}
	resp, err := harnessClient.Get("http://" + repoAddr + "/v2/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "{}" {
		t.Errorf("the repo listener's probe: %d %q", resp.StatusCode, b)
	}
	if resp, err := harnessClient.Get("http://" + repoAddr + "/_health"); err != nil || resp.StatusCode != 404 {
		t.Errorf("the repo listener serves /_health: %v, %v", resp, err)
	} else {
		resp.Body.Close()
	}

	in.signal <- syscall.SIGTERM
	in.stopped = true
	select {
	case code := <-in.code:
		if code != 0 {
			t.Fatalf("exit code %d: %s", code, in.log.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("serve did not stop")
	}
}
