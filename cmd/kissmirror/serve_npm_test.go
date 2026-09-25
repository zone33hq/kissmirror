package main

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// An npm repo with no upstream that has services starts, with one warning
// line and one event each (npm spec §5.2): its audit and search requests
// have nowhere to go and answer 404, which the operator should learn at
// start rather than from a developer's failed `npm audit`. A repo with such
// an upstream, in any position, and a repo of another format say nothing.
func TestWarnNPMWithoutServices(t *testing.T) {
	npm := func(name string, services ...bool) *config.Repo {
		r := &config.Repo{Name: name, Format: config.FormatNPM}
		for i, s := range services {
			r.Upstreams = append(r.Upstreams, &config.Upstream{Name: string(rune('a' + i)), Services: s})
		}
		return r
	}
	pypi := &config.Repo{Name: "pypi", Format: config.FormatPyPI, Upstreams: []*config.Upstream{{Name: "pypi.org"}}}
	for _, tc := range []struct {
		name   string
		repos  []*config.Repo
		warned []string // the repos named, in order
	}{
		{"services on the only upstream", []*config.Repo{npm("npm", true)}, nil},
		{"services on the second upstream", []*config.Repo{npm("npm", false, true)}, nil},
		{"no upstream with services", []*config.Repo{npm("npm", false, false)}, []string{"npm"}},
		{"one repo of two", []*config.Repo{npm("js", false), npm("npm", true), pypi}, []string{"js"}},
		{"two repos", []*config.Repo{npm("js", false), npm("npm", false)}, []string{"js", "npm"}},
		{"no npm repo", []*config.Repo{pypi}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged syncBuffer
			events := metrics.NewEvents()
			warnNPMWithoutServices(&config.Config{Repos: tc.repos}, slog.New(slog.NewJSONHandler(&logged, nil)), events)
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			if len(tc.warned) == 0 {
				if logged.String() != "" || len(events.Recent()) != 0 {
					t.Fatalf("warned: log %q, events %+v", logged.String(), events.Recent())
				}
				return
			}
			if len(lines) != len(tc.warned) {
				t.Fatalf("%d log lines, want %d: %s", len(lines), len(tc.warned), logged.String())
			}
			got := events.Recent()
			if len(got) != len(tc.warned) {
				t.Fatalf("%d events, want %d: %+v", len(got), len(tc.warned), got)
			}
			for i, name := range tc.warned {
				sentence := "the npm repo " + name + " has no upstream with services: audit and search will answer 404"
				if !strings.Contains(lines[i], `"level":"WARN"`) || !strings.Contains(lines[i], sentence) ||
					!strings.Contains(lines[i], `"repo":"`+name+`"`) {
					t.Errorf("log line %d: %s", i, lines[i])
				}
				// Recent is newest first.
				ev := got[len(got)-1-i]
				if ev.Level != "warn" || ev.Repo != name || ev.Message != sentence {
					t.Errorf("event %d: %+v", i, ev)
				}
			}
		})
	}
}

// npmServicesSentence is the warning of npm spec §5.2 for the repo named npm,
// written out here so that a change to the sentence is a change to the spec
// that this test notices.
const npmServicesSentence = "the npm repo npm has no upstream with services: audit and search will answer 404"

// A served npm repo whose only upstream turns services off (npm spec §5.2):
// the explicit false overrides the preset's true, the start logs the warning
// once and /_status carries it once, the audit endpoint answers 404 without
// a request to the upstream, and the ping, which the mirror answers itself,
// still works.
func TestServeNPMWithoutServices(t *testing.T) {
	var asked atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(up.Close)
	data := t.TempDir()
	in := startServeConfig(t, data, fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  npm:
    format: npm
    upstreams:
      - preset: registry.npmjs.org
        url: %q
        services: false
`, data, up.URL+"/"))

	if n := strings.Count(in.log.String(), npmServicesSentence); n != 1 {
		t.Errorf("the log has %d services warnings, want 1:\n%s", n, in.log.String())
	}
	if _, status := in.get("/_status"); strings.Count(status, npmServicesSentence) != 1 {
		t.Errorf("/_status does not carry the services warning once:\n%s", status)
	}
	resp, err := harnessClient.Post("http://"+in.addr+"/npm/-/npm/v1/security/advisories/bulk",
		"application/json", strings.NewReader(`{"lodash":["4.17.20"]}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// The body tells this 404 from a path the format does not route.
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(b), "has services") {
		t.Errorf("the audit without a services upstream: %d %q, want 404", resp.StatusCode, b)
	}
	if resp, body := in.get("/npm/-/ping"); resp.StatusCode != http.StatusOK || body != "{}" {
		t.Errorf("the ping: %d %q", resp.StatusCode, body)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}

// The default configuration's built-in npm repo is on the npmjs preset,
// which has services (npm spec §5.1), so the start says nothing about them.
// Nothing here reaches the public registry: the ping is the mirror's own.
func TestServeBuiltinNPMHasServices(t *testing.T) {
	data := t.TempDir()
	in := startServeConfig(t, data, fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
`, data))
	if resp, body := in.get("/npm/-/ping"); resp.StatusCode != http.StatusOK || body != "{}" {
		t.Errorf("the ping: %d %q", resp.StatusCode, body)
	}
	if _, status := in.get("/_status"); strings.Contains(status, "has no upstream with services") {
		t.Errorf("/_status carries a services warning:\n%s", status)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
	if log := in.log.String(); strings.Contains(log, "has no upstream with services") {
		t.Errorf("the log carries a services warning:\n%s", log)
	}
}
