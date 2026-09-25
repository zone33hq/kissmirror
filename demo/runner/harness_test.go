package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The harness of the runner's orchestration tests: the fake docker and
// buildctl of testdata/bin first on PATH, logging every call to one file, and
// a fake KissMirror whose /_metrics is computed from that log — each build
// logged so far adds to its repo's counters, as a miss in Act 1, a hit in
// Act 2 and a stale answer in Act 3 — so that the figures the runner records
// can be checked against the builds it ran.
//
// The fake also has an aggregates pass, as KissMirror does: the dedup gauge
// and /_status's figures_at are what the last pass saw. By default a pass
// runs on every request, so the gauge is always current; figuresEvery makes
// the passes as sparse as the product's (every 30 s), which is what the
// runner's wait after Act 1 is for.
//
// The real workload directories (demo/workloads) are the workloads: the tests
// also prove that they load.

// fakeRepoOf is the repo each real workload's builds are counted in.
var fakeRepoOf = map[string]string{"oci": "docker", "pypi": "pypi", "raw": "golang"}

type harness struct {
	t   *testing.T
	dir string
	log string
	ui  bytes.Buffer

	mu          sync.Mutex
	health      int    // /_health's code
	probeCode   int    // the preflight probes' code
	status      Status // /_status
	diskFree    int64
	hubLeft     int64 // -1: no ratelimit series at all
	warmHitsPer int64 // hits a warm build adds (10 unless a test lowers it)

	figuresEvery time.Duration // 0: a pass on every request
	passAt       time.Time     // when the last pass ran: figures_at
	passBuilds   int           // how many builds the last pass had seen
	// metricsDownAt: /_metrics answers 500 once this many builds are logged
	// (0: never).
	metricsDownAt int

	srv *httptest.Server
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	bin, err := filepath.Abs(filepath.Join("testdata", "bin"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	h := &harness{
		t:           t,
		dir:         t.TempDir(),
		health:      http.StatusOK,
		probeCode:   http.StatusOK,
		diskFree:    50_000_000_000,
		hubLeft:     100,
		warmHitsPer: 10,
		passAt:      time.Now().UTC(),
		status: Status{
			Version: "v-test",
			Repos: []StatusRepo{
				{Name: "docker", Format: "oci", Configured: true, Upstreams: []StatusUpstream{{Name: "docker.io"}}},
				{Name: "ghcr", Format: "oci", Configured: true, Upstreams: []StatusUpstream{{Name: "ghcr.io"}}},
				{Name: "golang", Format: "raw", Configured: true, Upstreams: []StatusUpstream{{Name: "dl.google.com"}}},
				{Name: "gone", Format: "raw", Configured: false},
				{Name: "pypi", Format: "pypi", Configured: true, Upstreams: []StatusUpstream{{Name: "pypi.org"}}},
			},
		},
	}
	h.log = filepath.Join(h.dir, "calls.log")
	if err := os.WriteFile(h.log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_LOG", h.log)
	for _, v := range []string{"FAKE_FAIL", "FAKE_NOT_RUNNING", "FAKE_BUILD_FAIL", "FAKE_BUILD_FAIL_ONCE",
		"FAKE_BUILD_FAIL_MSG", "FAKE_BUILD_SLEEP", "FAKE_STOP_SLEEP"} {
		t.Setenv(v, "")
	}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *harness) set(f func(h *harness)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func (h *harness) serve(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	builds := len(h.builds())
	// The aggregates pass, run lazily: on the first request once it is due.
	if h.figuresEvery == 0 || time.Since(h.passAt) >= h.figuresEvery {
		h.passAt, h.passBuilds = time.Now().UTC(), builds
	}
	switch r.URL.Path {
	case "/_health":
		w.WriteHeader(h.health)
	case "/_status":
		b, _ := json.Marshal(h.status)
		var doc map[string]any
		_ = json.Unmarshal(b, &doc)
		doc["figures_at"] = h.passAt
		_ = json.NewEncoder(w).Encode(doc)
	case "/_metrics":
		if h.metricsDownAt > 0 && builds >= h.metricsDownAt {
			http.Error(w, "fake: down", http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, h.metrics())
	case probePyPI, probeHub:
		w.WriteHeader(h.probeCode)
	default:
		http.NotFound(w, r)
	}
}

// metrics renders the counters the builds logged so far have earned.
func (h *harness) metrics() string {
	type counts struct{ hit, miss, stale, bytes int64 }
	c := map[string]*counts{}
	for _, repo := range fakeRepoOf {
		c[repo] = &counts{}
	}
	act := 0
	for _, line := range h.readLog() {
		if strings.HasPrefix(line, "docker start") {
			act++
			continue
		}
		if !strings.HasPrefix(line, "buildctl") || !strings.Contains(line, " build ") {
			continue
		}
		name := ""
		for _, f := range strings.Fields(line) {
			if strings.HasPrefix(f, "context=") {
				name = filepath.Base(strings.TrimPrefix(f, "context="))
			}
		}
		k := c[fakeRepoOf[name]]
		switch act {
		case 1:
			k.miss += 10
			k.bytes += 1000
		case 2:
			k.hit += h.warmHitsPer
		case 3:
			k.stale += 10
		}
	}
	var b strings.Builder
	repos := make([]string, 0, len(c))
	for repo := range c {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	for _, repo := range repos {
		k := c[repo]
		for _, r := range []struct {
			name string
			n    int64
		}{{"hit", k.hit}, {"miss", k.miss}, {"stale", k.stale}, {"error", 0}} {
			fmt.Fprintf(&b, "kissmirror_client_requests_total{repo=%q,format=\"x\",result=%q} %d\n", repo, r.name, r.n)
		}
		fmt.Fprintf(&b, "kissmirror_upstream_bytes_total{repo=%q,upstream=\"u\"} %d\n", repo, k.bytes)
	}
	fmt.Fprintf(&b, "kissmirror_disk_free_bytes %d\n", h.diskFree)
	if h.hubLeft >= 0 {
		fmt.Fprintf(&b, "kissmirror_upstream_ratelimit_remaining{repo=\"docker\",upstream=\"docker.io\"} %d\n", h.hubLeft)
	}
	// What the store saves once the cold builds have filled it, as the last
	// pass computed it.
	dedup := 0
	if h.passBuilds > 0 {
		dedup = 4096
	}
	fmt.Fprintf(&b, "kissmirror_blob_dedup_saved_bytes %d\n", dedup)
	return b.String()
}

// builds is the logged build calls.
func (h *harness) builds() []string {
	var out []string
	for _, line := range h.readLog() {
		if strings.HasPrefix(line, "buildctl") && strings.Contains(line, " build ") {
			out = append(out, line)
		}
	}
	return out
}

func (h *harness) readLog() []string {
	f, err := os.Open(h.log)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

// runner returns a runner wired to the fakes, writing into the harness's
// directory, with short waits.
func (h *harness) runner(quick bool) *runner {
	h.t.Helper()
	workloads, err := filepath.Abs(filepath.Join("..", "workloads"))
	if err != nil {
		h.t.Fatal(err)
	}
	r := newRunner(options{
		quick:     quick,
		workloads: workloads,
		out:       filepath.Join(h.dir, "out"),
		shownOut:  "demo/out",
		mirror:    h.srv.URL,
		buildkit:  "tcp://fake:1234",
		dashboard: "http://localhost:8080/",
	}, NewUI(&h.ui, false))
	r.healthWait = 300 * time.Millisecond
	// A buildkitd that answers returns at once, so a generous budget costs
	// the passing tests nothing, and it has to cover a process start, which a
	// busy machine can stretch past a second. The test in which BuildKit
	// never answers sets its own short budget.
	r.buildkitWait = 30 * time.Second
	r.figuresWait = 3 * time.Second
	return r
}

func (h *harness) summary() Summary {
	h.t.Helper()
	b, err := os.ReadFile(filepath.Join(h.dir, "out", "summary.json"))
	if err != nil {
		h.t.Fatal(err)
	}
	var s Summary
	if err := json.Unmarshal(b, &s); err != nil {
		h.t.Fatal(err)
	}
	return s
}

// calls returns the logged calls that start with one of the prefixes, in
// order.
func (h *harness) calls(prefixes ...string) []string {
	var out []string
	for _, line := range h.readLog() {
		for _, p := range prefixes {
			if strings.HasPrefix(line, p) {
				out = append(out, line)
				break
			}
		}
	}
	return out
}

// networkCalls is the disconnects and connects, in order.
func (h *harness) networkCalls() []string {
	return h.calls("docker network")
}

// assertReconnected fails unless every disconnect was followed by a connect
// and the last network call is a connect.
func (h *harness) assertReconnected() {
	h.t.Helper()
	n := h.networkCalls()
	want := []string{
		"docker network disconnect kissmirror-demo-egress kissmirror-demo",
		"docker network connect kissmirror-demo-egress kissmirror-demo",
	}
	if strings.Join(n, "\n") != strings.Join(want, "\n") {
		h.t.Errorf("network calls:\n%s\nwant:\n%s", strings.Join(n, "\n"), strings.Join(want, "\n"))
	}
}

func rowOf(t *testing.T, s Summary, act, workload string) RowSummary {
	t.Helper()
	for _, a := range s.Acts {
		if a.Name != act {
			continue
		}
		for _, r := range a.Rows {
			if r.Workload == workload {
				return r
			}
		}
	}
	t.Fatalf("summary has no row %s in act %s", workload, act)
	return RowSummary{}
}
