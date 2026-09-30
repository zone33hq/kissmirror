package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

// With no configuration file, serve is the demo set, pypi and docker, and
// nothing else, and its start-up line says so (defaults first-run spec §10,
// criterion 1). Every request here is answered by the instance itself:
// the pypi root index comes from the local index and /v2/ is the registry's
// probe, so nothing reaches the internet.
func TestServeWithoutAConfigurationFile(t *testing.T) {
	data := t.TempDir()
	// What `serve --data <dir>` loads. The defaults listen on :8080 and
	// 127.0.0.1:8081 and drain for 10 s; the test moves both listeners to
	// ports of the kernel's choosing, drops the drain, and changes nothing
	// else.
	cfg, err := config.Load(config.Options{Data: data})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listen, cfg.AdminListen, cfg.ShutdownDrain = "127.0.0.1:0", "127.0.0.1:0", 0
	logs := &syncBuffer{}
	log, err := newLogger(cfg.Log, logs)
	if err != nil {
		t.Fatal(err)
	}
	in := &instance{t: t, data: data, signal: make(chan os.Signal, 2), code: make(chan int, 1), out: &syncBuffer{}, log: logs}
	ready := make(chan string, 1)
	go func() {
		code := 0
		if err := serve(cfg, log, true, serveHooks{signals: in.signal, ready: func(a, _ string) { ready <- a }}); err != nil {
			code = 1
		}
		in.code <- code
	}()
	select {
	case in.addr = <-ready:
	case <-in.code:
		t.Fatalf("serve stopped before listening: %s", logs.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve never reported an address")
	}
	t.Cleanup(func() { in.stop() })

	if resp, body := in.get("/pypi/simple/"); resp.StatusCode != 200 {
		t.Errorf("/pypi/simple/: %d %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/v2/"); resp.StatusCode != 200 || body != "{}" {
		t.Errorf("/v2/: %d %q", resp.StatusCode, body)
	}
	for _, path := range []string{"/ghcr/", "/ghcr/v2/", "/_guides/ghcr/dockerd"} {
		if resp, _ := in.get(path); resp.StatusCode != 404 {
			t.Errorf("%s: %d, want 404: ghcr is not listed", path, resp.StatusCode)
		}
	}

	// serve hands the catalogue to the dashboard: the page offers the
	// built-in repos not listed, and /_status carries each repo's last use
	// and idle flag (spec §5). The dashboard's own tests build their Deps by
	// hand, so this is the one place that sees serve wire them.
	resp, body := in.get("/")
	more := fmt.Sprintf("<summary>%d more built-in repos available</summary>", len(config.Catalogue())-2)
	if resp.StatusCode != 200 || !strings.Contains(body, `<table class="overview">`) || !strings.Contains(body, more) ||
		!strings.Contains(body, "<code>  ghcr:</code>") {
		t.Errorf("/: %d, want the summary table and %q offering ghcr:\n%s", resp.StatusCode, more, body)
	}
	resp, body = in.get("/_status")
	var status struct {
		Repos []map[string]any `json:"repos"`
	}
	if err := json.Unmarshal([]byte(body), &status); resp.StatusCode != 200 || err != nil || len(status.Repos) != 2 {
		t.Fatalf("/_status: %d %v:\n%s", resp.StatusCode, err, body)
	}
	for _, r := range status.Repos {
		idle, isBool := r["idle"].(bool)
		lastUsed, present := r["last_used"]
		if !isBool || idle || !present || lastUsed != nil {
			t.Errorf("/_status: %v: want idle false and last_used null", r)
		}
	}

	in.signal <- syscall.SIGTERM
	in.stopped = true
	if code := <-in.code; code != 0 {
		t.Fatalf("exit %d: %s", code, logs.String())
	}
	// The start-up line names the active repos, each built-in or own (spec
	// §5.4): after an upgrade, it is what shows nothing new was switched on.
	var found bool
	for _, l := range strings.Split(logs.String(), "\n") {
		var line struct{ Msg, Active string }
		if json.Unmarshal([]byte(l), &line) == nil && line.Msg == "repos" {
			found = true
			if line.Active != "docker (builtin), pypi (builtin)" {
				t.Errorf("the repos line: %q", line.Active)
			}
		}
	}
	if !found {
		t.Errorf("no repos line:\n%s", logs.String())
	}
}
