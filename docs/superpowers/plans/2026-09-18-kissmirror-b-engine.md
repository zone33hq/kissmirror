# KissMirror Plan B — Metrics, Upstream Client and Cache Engine Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build the engine of KissMirror: what decides which upstream answers, keeps what it fetched, shares one download between every client that wants it, serves what it holds when an upstream is down, and counts all of it. No HTTP server yet: Plan C puts the PyPI and raw formats and the server on top of this API.

**Architecture:** Three new packages. `internal/metrics` holds counters, gauges and histograms with a hand-written Prometheus text format, the per-repo **tallies** (the one set of counters behind the metrics endpoint, the hourly statistics and the dashboard) and a ring of recent events; it depends on nothing. `internal/upstream` is the HTTP client of one upstream: egress proxy and private CA, credentials that only ever go to the upstream's own scheme and host, timeouts, an idle watchdog that times the upstream and never the consumer, retries for pages only, and a circuit breaker. `internal/cache` is the engine of spec §6: candidates, pins and the deny list; an in-memory negative cache; one lock per object for commit, sidecar rewrite and delete; sharded access stamps; **fills** (a download runs on the engine's context, never on a client's, writes to a temporary file, and every requester reads through one shared descriptor while the file grows); immutable files; the revalidated lookup for raw files, with the conditional request made inside the fill; page lookups whose concurrent callers share one flight; serving from the store in a way that keeps `sendfile`; and pass-through for what must not or cannot be cached. `internal/config` gains `egress.proxy_auth`.

**Tech Stack:** Go 1.26, standard library only for the new packages (`net/http`, `net/http/httptest` in tests, `log/slog`, `sync`). No new dependency.

**Spec:** `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` — §6 (the cache engine), §7 (upstream client and circuit breaker), §9.2 (access stamps; an index write error never fails a request), §11.4 (metrics), the engine cases of §13.1, and the decisions of §2. `docs/superpowers/specs/2026-09-18-kissmirror-ha-design.md` §8 and §9 add the performance rules implemented here: readers woken by broadcast, 1 MiB copy buffers, a hit path that reaches `sendfile`, sharded access stamps. The section "Requirements this review places on the later plans" at the end of Plan A lists what Plan A's review asked of this plan; all of it is implemented here.

**How this plan was made:** the code below was written and tested in a scratch copy of the repository before the plan existed, reviewed by the strongest available model, reworked, and reviewed again; each task was then checked on a clean checkout (its tests fail before its code, the package builds, vets and passes after it), and the engine and the client were run dozens of times under the race detector on macOS and on Linux, as root and as a plain user. **The plan is assembled from those files: every code block is the file that was tested.**

**Later plans for the same spec:** Plan C (PyPI and raw formats, server, `serve`, the client matrix), Plan D (workers, admin API and CLI, dashboard, packaging, live and crash suites).

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new dependency**: the standard library, `gopkg.in/yaml.v3` and `modernc.org/sqlite` only; nothing from `golang.org/x`.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`.
- Tests pass on macOS and on Linux, as root and as a plain user. Linux is faster than macOS and showed bugs that macOS never did: a task that touches `internal/cache` or `internal/upstream` is run several times under `-race` (`-count=5` at least) before it is committed.
- **No sleep as synchronisation in tests.** Wait for the effect of another goroutine with the harness helpers: `eventually`, `prime` (the last byte reaches a client a moment before the commit), `counts(n)` (a request is counted when its handler returns, a moment after the client got its last byte), `settle` (a fill or a flight leaves the engine's table a moment after it answered), `advance` (settles before it moves the clock).
- A client must never receive a short body that looks complete, and never bytes that their sidecar does not describe. When a body cannot be delivered whole the connection is dropped (`panic(http.ErrAbortHandler)`, after the request is counted).
- A download belongs to the engine, never to a client: a client that leaves never aborts it. Nothing started by the engine outlives `Engine.Close`.
- The hit path keeps `sendfile`: the object's `*os.File` is handed to `http.ServeContent` as it is, and every `http.ResponseWriter` wrapper implements `io.ReaderFrom` by delegation. Bytes are counted from what the writer reports.
- Credentials go to the upstream's own scheme and host only. Only `GET` and `HEAD` ever reach an upstream. Secrets, `Authorization` headers and query strings are never logged, and never appear in an error or an event.
- Metric names and labels are those of spec §11.4, exactly. Labels never carry a package name or a path.
- Errors are prefixed with the package name (`upstream: …`, `cache: …`).
- Spec amendments made by this plan (already applied to the spec file): a client that leaves before it is answered, and a refused method (405), are counted as a request with **no result**; a failure of the local side (a full disk) is never an upstream failure, and the request is passed through; the idle timeout of §7.1 times the upstream, not the consumer; a HEAD or a Range on a stale copy whose refresh is a 200 is passed through; an HTTP/1.0 client of a download of unknown length is answered from the store once the download is over; a forced page revalidation is skipped when the page was checked less than 10 seconds ago; a fill does not wait for a download slot while the breaker is open; no response header before the first bytes of a download; credentials are attached to the upstream's own scheme and host only and never follow a redirect that leaves `https`; only `GET` and `HEAD`, and only the upstream's host or its `file_hosts`, are ever requested; query strings of upstream URLs never appear in a log, an error, an event or the status; `egress.proxy_auth`.
- Commit after every task with a conventional-commit message. A trailer comes after a blank line (`git commit -m "<subject>" -m "<trailer>"`).
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole.

---

## File Structure

```
internal/metrics/metrics.go        Registry, Counter, Gauge, Histogram, Func families, WriteText
internal/metrics/tallies.go        Counts, Tallies: the per-repo counters behind everything
internal/metrics/events.go         Event, Events: the ring of the 50 most recent events

internal/config/config.go          (replaced) Egress gains ProxyAuth
internal/config/raw.go             (replaced) rawEgress
internal/config/resolve.go         (replaced) proxy credentials refused in the URL, proxy_auth resolved
internal/config/show.go            (replaced) no more masking: the proxy URL cannot hold credentials

internal/upstream/breaker.go       Breaker: five failures, 30 seconds, one probe
internal/upstream/client.go        Client, New, Fetch, Metrics, Options: egress, credentials, timeouts, watchdog, counting
internal/upstream/page.go          Page: retries, size limit, gzip; Drain

internal/cache/candidates.go       Denied, Candidates, Candidate (spec §6.1, §6.5)
internal/cache/negative.go         the negative cache, and the set of paths that cannot be stored
internal/cache/keylock.go          one lock per object
internal/cache/access.go           Stamps: sharded access stamps
internal/cache/writer.go           countingWriter: status and bytes, with ReadFrom kept
internal/cache/result.go           Result, Outcome, Page, the errors, Record
internal/cache/engine.go           Options, Engine, New, Close, Delete, Invalidate, commit, the state of fills and flights
internal/cache/serve.go            serving from the store, Fail
internal/cache/passthrough.go      proxying one request without caching it
internal/cache/fill.go             the fill: one download, many readers
internal/cache/file.go             ServeFile, streamFill, the exit of every request
internal/cache/lookup.go           LookupRequest, the lookup over the candidates, ServeRevalidated, ServePassthrough
internal/cache/page.go             Page, PageFrom
internal/cache/flight.go           one upstream request for a page, shared by its callers
internal/cache/status.go           Engine.Status
internal/cache/harness_test.go     the test rig: scriptable upstreams, a real store and index, a front server
```

---

### Task 1: Metrics: the registry and the Prometheus text format

Counters, gauges and histograms, written by hand in the Prometheus text format (spec §3, §11.4). A family can also be computed at scrape time (`Func`): that is how the client counters will be read from the tallies. The package depends on nothing.

**Files:**
- Create: `internal/metrics/metrics.go`
- Test: `internal/metrics/metrics_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `metrics.NewRegistry() *Registry`; `(*Registry).Counter(name, help string, labels ...string) *Counter` with `Add(n uint64, labelValues ...string)`, `Inc(labelValues ...string)`, `Value(labelValues ...string) uint64`; `(*Registry).Gauge(...) *Gauge` with `Set(v float64, ...)`, `Add(d float64, ...)`, `Value(...) float64`; `(*Registry).Histogram(name, help string, buckets []float64, labels ...string) *Histogram` with `Observe(v float64, ...)`; `(*Registry).Func(name, help, typ string, labels []string, fn func() []Sample)`; `type Sample struct{ Labels []string; Value float64 }`; `(*Registry).WriteText(w io.Writer) error` (sorted, so the output is stable); `var DurationBuckets []float64`. Registering a name twice, a wrong number of label values and unsorted buckets panic: they are programming errors.

- [ ] **Step 1: Write the failing tests**

Create `internal/metrics/metrics_test.go`:

```go
package metrics

import (
	"strings"
	"sync"
	"testing"
)

func text(t *testing.T, r *Registry) string {
	t.Helper()
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestCounterGaugeAndText(t *testing.T) {
	r := NewRegistry()
	requests := r.Counter("km_requests_total", "Requests.", "repo", "result")
	free := r.Gauge("km_disk_free_bytes", "Free bytes.")
	requests.Inc("pypi", "hit")
	requests.Add(2, "pypi", "hit")
	requests.Inc("pypi", "miss")
	free.Set(1.5e9)
	free.Add(-5e8)
	if requests.Value("pypi", "hit") != 3 || free.Value() != 1e9 {
		t.Fatalf("values: %d, %g", requests.Value("pypi", "hit"), free.Value())
	}
	want := `# HELP km_disk_free_bytes Free bytes.
# TYPE km_disk_free_bytes gauge
km_disk_free_bytes 1e+09
# HELP km_requests_total Requests.
# TYPE km_requests_total counter
km_requests_total{repo="pypi",result="hit"} 3
km_requests_total{repo="pypi",result="miss"} 1
`
	if got := text(t, r); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestHistogram(t *testing.T) {
	r := NewRegistry()
	h := r.Histogram("km_seconds", "Durations.", []float64{0.1, 1}, "repo")
	for _, v := range []float64{0.05, 0.1, 0.5, 3} {
		h.Observe(v, "pypi")
	}
	want := `# HELP km_seconds Durations.
# TYPE km_seconds histogram
km_seconds_bucket{repo="pypi",le="0.1"} 2
km_seconds_bucket{repo="pypi",le="1"} 3
km_seconds_bucket{repo="pypi",le="+Inf"} 4
km_seconds_sum{repo="pypi"} 3.65
km_seconds_count{repo="pypi"} 4
`
	if got := text(t, r); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFuncFamilyAndEscaping(t *testing.T) {
	r := NewRegistry()
	r.Func("km_store_bytes", "Bytes.", "gauge", []string{"repo"}, func() []Sample {
		return []Sample{{Labels: []string{"tools"}, Value: 2}, {Labels: []string{"a\"b\\c\nd"}, Value: 1}}
	})
	got := text(t, r)
	if !strings.Contains(got, `km_store_bytes{repo="a\"b\\c\nd"} 1`+"\n"+`km_store_bytes{repo="tools"} 2`) {
		t.Fatalf("got:\n%s", got)
	}
}

func TestMisuse(t *testing.T) {
	r := NewRegistry()
	c := r.Counter("km_x_total", "X.", "repo")
	for name, f := range map[string]func(){
		"wrong number of label values": func() { c.Inc() },
		"registered twice":             func() { r.Gauge("km_x_total", "X.") },
		"unsorted buckets":             func() { r.Histogram("km_h", "H.", []float64{1, 0.1}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: want a panic", name)
				}
			}()
			f()
		}()
	}
}

func TestConcurrentUse(t *testing.T) {
	r := NewRegistry()
	c := r.Counter("km_c_total", "C.", "repo")
	g := r.Gauge("km_g", "G.")
	h := r.Histogram("km_h_seconds", "H.", DurationBuckets)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				c.Inc("pypi")
				g.Add(1)
				h.Observe(0.2)
			}
			text(t, r)
		}()
	}
	wg.Wait()
	if c.Value("pypi") != 8000 || g.Value() != 8000 {
		t.Fatalf("lost updates: %d, %g", c.Value("pypi"), g.Value())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/metrics/`
Expected: FAIL to build with `undefined: NewRegistry` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/metrics/metrics.go`:

```go
// Package metrics holds the process's counters, gauges and histograms, writes
// them in the Prometheus text format, and keeps the per-repo tallies and the
// ring of recent events that the dashboard reads (spec §11.4). It depends on
// nothing, so that every other package can use it.
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// DurationBuckets are the histogram buckets for durations, in seconds.
var DurationBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}

// Registry holds the metric families of the process.
type Registry struct {
	mu       sync.Mutex
	families map[string]*family
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{families: map[string]*family{}}
}

type family struct {
	name, help, typ string
	labels          []string
	buckets         []float64

	mu       sync.RWMutex
	children map[string]*child

	fn func() []Sample // a family computed at scrape time
}

type child struct {
	values []string
	n      atomic.Uint64 // a counter's value, or a gauge's float64 bits

	// histogram
	counts []atomic.Uint64 // one per bucket, not cumulative, plus +Inf
	sum    atomic.Uint64   // float64 bits
}

// Sample is one value of a family that is computed at scrape time.
type Sample struct {
	Labels []string
	Value  float64
}

func (r *Registry) register(f *family) *family {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.families[f.name]; dup {
		panic("metrics: " + f.name + " is registered twice")
	}
	f.children = map[string]*child{}
	r.families[f.name] = f
	return f
}

// child returns the series of the given label values, creating it on first use.
func (f *family) child(values []string) *child {
	if len(values) != len(f.labels) {
		panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", f.name, len(f.labels), len(values)))
	}
	key := strings.Join(values, "\xff")
	f.mu.RLock()
	c := f.children[key]
	f.mu.RUnlock()
	if c != nil {
		return c
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c = f.children[key]; c == nil {
		c = &child{values: append([]string(nil), values...)}
		if f.typ == "histogram" {
			c.counts = make([]atomic.Uint64, len(f.buckets)+1)
		}
		f.children[key] = c
	}
	return c
}

// Counter is a family of counters.
type Counter struct{ f *family }

// Counter registers a counter family. Registering a name twice panics.
func (r *Registry) Counter(name, help string, labels ...string) *Counter {
	return &Counter{r.register(&family{name: name, help: help, typ: "counter", labels: labels})}
}

// Add adds n to the series of the given label values.
func (c *Counter) Add(n uint64, labelValues ...string) { c.f.child(labelValues).n.Add(n) }

// Inc adds one.
func (c *Counter) Inc(labelValues ...string) { c.Add(1, labelValues...) }

// Value returns the current value of a series.
func (c *Counter) Value(labelValues ...string) uint64 { return c.f.child(labelValues).n.Load() }

// Gauge is a family of gauges.
type Gauge struct{ f *family }

// Gauge registers a gauge family.
func (r *Registry) Gauge(name, help string, labels ...string) *Gauge {
	return &Gauge{r.register(&family{name: name, help: help, typ: "gauge", labels: labels})}
}

// Set sets the series of the given label values.
func (g *Gauge) Set(v float64, labelValues ...string) {
	g.f.child(labelValues).n.Store(math.Float64bits(v))
}

// Add adds d, which can be negative.
func (g *Gauge) Add(d float64, labelValues ...string) {
	c := g.f.child(labelValues)
	for {
		old := c.n.Load()
		if c.n.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+d)) {
			return
		}
	}
}

// Value returns the current value of a series.
func (g *Gauge) Value(labelValues ...string) float64 {
	return math.Float64frombits(g.f.child(labelValues).n.Load())
}

// Histogram is a family of histograms.
type Histogram struct{ f *family }

// Histogram registers a histogram family with the given upper bounds, which
// must be sorted.
func (r *Registry) Histogram(name, help string, buckets []float64, labels ...string) *Histogram {
	if !sort.Float64sAreSorted(buckets) {
		panic("metrics: the buckets of " + name + " are not sorted")
	}
	return &Histogram{r.register(&family{name: name, help: help, typ: "histogram", labels: labels, buckets: buckets})}
}

// Observe records one value.
func (h *Histogram) Observe(v float64, labelValues ...string) {
	c := h.f.child(labelValues)
	c.counts[sort.SearchFloat64s(h.f.buckets, v)].Add(1)
	for {
		old := c.sum.Load()
		if c.sum.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+v)) {
			return
		}
	}
}

// Func registers a family whose samples are computed at scrape time. typ is
// "counter" or "gauge".
func (r *Registry) Func(name, help, typ string, labels []string, fn func() []Sample) {
	r.register(&family{name: name, help: help, typ: typ, labels: labels, fn: fn})
}

// WriteText writes every family in the Prometheus text format, sorted by
// name and by label values, so that the output is stable.
func (r *Registry) WriteText(w io.Writer) error {
	r.mu.Lock()
	families := make([]*family, 0, len(r.families))
	for _, f := range r.families {
		families = append(families, f)
	}
	r.mu.Unlock()
	sort.Slice(families, func(i, j int) bool { return families[i].name < families[j].name })

	var b strings.Builder
	for _, f := range families {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", f.name, f.help, f.name, f.typ)
		if f.fn != nil {
			samples := f.fn()
			sort.Slice(samples, func(i, j int) bool {
				return strings.Join(samples[i].Labels, "\xff") < strings.Join(samples[j].Labels, "\xff")
			})
			for _, s := range samples {
				writeSample(&b, f.name, f.labels, s.Labels, "", formatFloat(s.Value))
			}
			continue
		}
		f.mu.RLock()
		keys := make([]string, 0, len(f.children))
		for k := range f.children {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c := f.children[k]
			switch f.typ {
			case "counter":
				writeSample(&b, f.name, f.labels, c.values, "", strconv.FormatUint(c.n.Load(), 10))
			case "gauge":
				writeSample(&b, f.name, f.labels, c.values, "", formatFloat(math.Float64frombits(c.n.Load())))
			case "histogram":
				var cumulative uint64
				for i, bound := range f.buckets {
					cumulative += c.counts[i].Load()
					writeSample(&b, f.name+"_bucket", f.labels, c.values, formatFloat(bound), strconv.FormatUint(cumulative, 10))
				}
				cumulative += c.counts[len(f.buckets)].Load()
				writeSample(&b, f.name+"_bucket", f.labels, c.values, "+Inf", strconv.FormatUint(cumulative, 10))
				writeSample(&b, f.name+"_sum", f.labels, c.values, "", formatFloat(math.Float64frombits(c.sum.Load())))
				writeSample(&b, f.name+"_count", f.labels, c.values, "", strconv.FormatUint(cumulative, 10))
			}
		}
		f.mu.RUnlock()
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// writeSample writes one line. le, when not empty, is the bucket bound of a
// histogram line.
func writeSample(b *strings.Builder, name string, labels, values []string, le, value string) {
	b.WriteString(name)
	if len(labels) > 0 || le != "" {
		b.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				b.WriteByte(',')
			}
			v := ""
			if i < len(values) {
				v = values[i]
			}
			fmt.Fprintf(b, `%s="%s"`, l, escapeLabel(v))
		}
		if le != "" {
			if len(labels) > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(b, `le="%s"`, le)
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(value)
	b.WriteByte('\n')
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapeLabel(v string) string { return labelEscaper.Replace(v) }

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/metrics/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/metrics
git commit -m "feat(metrics): counters, gauges, histograms and the Prometheus text format"
```

---

### Task 2: Metrics: the tallies and the event ring

The tallies are the per-repo counts since the process started: **the one set of counters** behind the metrics endpoint, the hourly statistics and the dashboard (spec §11.4). `Counts` has the fields of `index.Counters`, in the same order, so that one converts to the other. `Add` does not allocate: it runs on the hit path. The event ring keeps the 50 most recent events for the dashboard (spec §11.3).

**Files:**
- Create: `internal/metrics/tallies.go`
- Create: `internal/metrics/events.go`
- Test: `internal/metrics/tallies_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `type Counts struct{ ClientRequests, Hits, Misses, Stale, NotFound, Passthrough, Denied, Errors, UpstreamRequests, UpstreamErrors, BytesFromCache, BytesFromUpstream, BytesFetched int64 }`; `NewTallies() *Tallies`, `(*Tallies).Add(repo string, delta Counts)`, `(*Tallies).Snapshot() map[string]Counts`; `type Event struct{ Time time.Time; Level, Repo, Upstream, Message string }` (`Level` is `"info"` or `"warn"`); `NewEvents() *Events`, `(*Events).Add(Event)` (a zero `Time` is set to now), `(*Events).Recent() []Event` (newest first).

- [ ] **Step 1: Write the failing tests**

Create `internal/metrics/tallies_test.go`:

```go
package metrics

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestTallies(t *testing.T) {
	ta := NewTallies()
	if len(ta.Snapshot()) != 0 {
		t.Fatal("new tallies are not empty")
	}
	full := Counts{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}
	ta.Add("pypi", full)
	ta.Add("pypi", full)
	ta.Add("tools", Counts{Hits: 1})
	want := map[string]Counts{
		"pypi":  {2, 4, 6, 8, 10, 12, 14, 16, 18, 20, 22, 24, 26},
		"tools": {Hits: 1},
	}
	if got := ta.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountsHasThirteenFields(t *testing.T) {
	// fields() must list every field once: index.Counters converts from Counts.
	var c Counts
	if n := reflect.TypeOf(c).NumField(); n != len(c.fields()) || n != 13 {
		t.Fatalf("Counts has %d fields, fields() lists %d", n, len(c.fields()))
	}
	for i, p := range c.fields() {
		*p = int64(i + 1)
	}
	v := reflect.ValueOf(c)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).Int() != int64(i+1) {
			t.Fatalf("fields() is not in the order of the struct at %s", v.Type().Field(i).Name)
		}
	}
}

// Add is on the path of every request and of every megabyte fetched.
func TestAddAllocatesNothing(t *testing.T) {
	ta := NewTallies()
	ta.Add("pypi", Counts{ClientRequests: 1})
	if n := testing.AllocsPerRun(200, func() { ta.Add("pypi", Counts{ClientRequests: 1, BytesFetched: 4096}) }); n != 0 {
		t.Errorf("Add allocates %v times per call", n)
	}
}

func TestTalliesConcurrent(t *testing.T) {
	ta := NewTallies()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				ta.Add(fmt.Sprintf("repo%d", i%2), Counts{ClientRequests: 1, BytesFetched: 10})
			}
		}(i)
	}
	wg.Wait()
	s := ta.Snapshot()
	if s["repo0"].ClientRequests != 4000 || s["repo1"].BytesFetched != 40000 {
		t.Fatalf("lost updates: %+v", s)
	}
}

func TestEvents(t *testing.T) {
	ev := NewEvents()
	if len(ev.Recent()) != 0 {
		t.Fatal("a new ring is not empty")
	}
	for i := 0; i < 60; i++ {
		ev.Add(Event{Level: "warn", Repo: "pypi", Message: fmt.Sprint(i)})
	}
	got := ev.Recent()
	if len(got) != 50 || got[0].Message != "59" || got[49].Message != "10" {
		t.Fatalf("len %d, newest %q, oldest %q", len(got), got[0].Message, got[len(got)-1].Message)
	}
	if got[0].Time.IsZero() || time.Since(got[0].Time) > time.Minute {
		t.Errorf("Add must stamp the event: %v", got[0].Time)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/metrics/`
Expected: FAIL to build with `undefined: NewTallies` and `undefined: NewEvents`.

- [ ] **Step 3: Write the implementation**

Create `internal/metrics/tallies.go`:

```go
package metrics

import (
	"sync"
	"sync/atomic"
)

// Counts is what one repo counted (spec §6.8, §9.1). Its fields have the
// names, types and order of index.Counters, so that one converts to the other.
type Counts struct {
	ClientRequests, Hits, Misses, Stale, NotFound, Passthrough, Denied, Errors int64
	UpstreamRequests, UpstreamErrors                                           int64
	BytesFromCache, BytesFromUpstream, BytesFetched                            int64
}

func (c *Counts) fields() []*int64 {
	return []*int64{
		&c.ClientRequests, &c.Hits, &c.Misses, &c.Stale, &c.NotFound, &c.Passthrough, &c.Denied, &c.Errors,
		&c.UpstreamRequests, &c.UpstreamErrors, &c.BytesFromCache, &c.BytesFromUpstream, &c.BytesFetched,
	}
}

// Tallies are the per-repo counts since the process started. They are the
// one set of counters behind the metrics endpoint, the hourly statistics and
// the dashboard (spec §11.4): the endpoint reads them at scrape time, and the
// statistics worker stores the difference between two snapshots.
type Tallies struct {
	mu    sync.RWMutex
	repos map[string]*[13]atomic.Int64
}

// NewTallies returns empty tallies.
func NewTallies() *Tallies { return &Tallies{repos: map[string]*[13]atomic.Int64{}} }

// Add adds delta to the counts of a repo. It allocates nothing: it is on the
// path of every request and of every megabyte fetched, so it lists the fields
// as an array value instead of taking the slice of pointers that fields()
// builds.
func (t *Tallies) Add(repo string, delta Counts) {
	t.mu.RLock()
	v := t.repos[repo]
	t.mu.RUnlock()
	if v == nil {
		t.mu.Lock()
		if v = t.repos[repo]; v == nil {
			v = new([13]atomic.Int64)
			t.repos[repo] = v
		}
		t.mu.Unlock()
	}
	for i, d := range [13]int64{
		delta.ClientRequests, delta.Hits, delta.Misses, delta.Stale, delta.NotFound, delta.Passthrough, delta.Denied, delta.Errors,
		delta.UpstreamRequests, delta.UpstreamErrors, delta.BytesFromCache, delta.BytesFromUpstream, delta.BytesFetched,
	} {
		if d != 0 {
			v[i].Add(d)
		}
	}
}

// Snapshot returns the counts of every repo since the process started.
func (t *Tallies) Snapshot() map[string]Counts {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]Counts, len(t.repos))
	for repo, v := range t.repos {
		var c Counts
		for i, p := range c.fields() {
			*p = v[i].Load()
		}
		out[repo] = c
	}
	return out
}
```

Create `internal/metrics/events.go`:

```go
package metrics

import (
	"sync"
	"time"
)

// Event is something an operator wants to see on the dashboard: an upstream
// error, a breaker that opens or closes, a hash mismatch (spec §11.3).
type Event struct {
	Time     time.Time
	Level    string // "info" or "warn"
	Repo     string
	Upstream string
	Message  string
}

const eventRing = 50

// Events keeps the most recent events in memory.
type Events struct {
	mu   sync.Mutex
	ring [eventRing]Event
	n    int // events ever added
}

// NewEvents returns an empty ring.
func NewEvents() *Events { return &Events{} }

// Add records an event. A zero Time is set to now.
func (e *Events) Add(ev Event) {
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	e.mu.Lock()
	e.ring[e.n%eventRing] = ev
	e.n++
	e.mu.Unlock()
}

// Recent returns the events, newest first.
func (e *Events) Recent() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	size := min(e.n, eventRing)
	out := make([]Event, 0, size)
	for i := 1; i <= size; i++ {
		out = append(out, e.ring[(e.n-i)%eventRing])
	}
	return out
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/metrics/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/metrics
git commit -m "feat(metrics): per-repo tallies and the ring of recent events"
```

---

### Task 3: Configuration: `egress.proxy_auth`

A proxy URL with a password in it ends up in `config show`, in a shell history, in a unit file. Like every other secret, the proxy's credentials now come from the environment or from a file: `egress: { proxy: "http://proxy.corp:3128", proxy_auth: { username: svc, password_env: PROXY_PASSWORD } }`. Credentials inside `egress.proxy` are refused, as they already are in upstream URLs. Four files of Plan A are replaced whole, with their two test files.

**Files:**
- Replace: `internal/config/config.go`
- Replace: `internal/config/raw.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/show.go`
- Test: `internal/config/resolve_test.go` (replace)
- Test: `internal/config/show_test.go` (replace)

**Interfaces:**
- Consumes: `config.Auth`, `resolveAuth`, `readSecret` (Plan A).
- Produces: `config.Egress` gains `ProxyAuth *Auth` (`yaml:"proxy_auth,omitempty"`), resolved like an upstream's `auth` but basic only (a user name with `password_env` or `password_file`). Validation refuses: credentials in `egress.proxy` ("put them in egress.proxy_auth"), `proxy_auth` without `proxy`, a token in `proxy_auth`, an unset variable or an unreadable file. `Show` prints where the credential comes from, never its value, and its output still loads back to the same configuration.

- [ ] **Step 1: Write the failing tests**

Replace `internal/config/resolve_test.go`:

```go
package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidationFailures(t *testing.T) {
	raw := func(upstream string) string {
		return "data: /d\nrepos:\n  tools:\n    format: raw\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct {
		name, yaml, want string
	}{
		{"unknown key", "data: /d\nlisen: x\n", "lisen"},
		{"presets in a user file", "data: /d\npresets: { x: { format: raw, url: \"https://x/\" } }\n", "presets cannot be defined"},
		{"bad repo name", "data: /d\nrepos: { Bad_Name: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.Bad_Name: invalid repo name"},
		{"empty repo", "data: /d\nrepos: { tools: ~ }\n", "repos.tools: empty definition"},
		{"no format", "data: /d\nrepos: { tools: { upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi" or "raw"`},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi" or "raw"`},
		{"no upstreams", "data: /d\nrepos: { tools: { format: raw } }\n", "at least one upstream"},
		{"empty deny glob", "data: /d\nrepos: { tools: { format: raw, deny: [\"\"], upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "empty pattern"},
		{"unknown preset", raw(`{ preset: nope }`), `unknown preset "nope"`},
		{"preset of another format", raw(`{ preset: pypi.org }`), "is for format"},
		{"no name", raw(`{ url: "https://x/" }`), "name is required"},
		{"bad upstream name", raw(`{ name: "Bad Name", url: "https://x/" }`), "invalid upstream name"},
		{"duplicate upstream", "data: /d\nrepos:\n  tools:\n    format: raw\n    upstreams:\n      - { name: a, url: \"https://x/\" }\n      - { name: a, url: \"https://y/\" }\n", `duplicate upstream name "a"`},
		{"no url", raw(`{ name: a }`), "must be an absolute http or https URL"},
		{"relative url", raw(`{ name: a, url: "nexus/repo" }`), "must be an absolute http or https URL"},
		{"url with credentials", raw(`{ name: a, url: "https://u:p@x/" }`), "must be an absolute http or https URL"},
		{"url with query", raw(`{ name: a, url: "https://x/?a=1" }`), "must be an absolute http or https URL"},
		{"file_hosts on raw", raw(`{ name: a, url: "https://x/", file_hosts: [y] }`), "file_hosts"},
		{"max_downloads zero", raw(`{ name: a, url: "https://x/", max_downloads: 0 }`), "max_downloads"},
		{"empty names glob", raw(`{ name: a, url: "https://x/", names: [""] }`), "empty pattern"},
		{"forever on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, ttl: forever } ] } }\n", `"forever" is only allowed for raw`},
		{"auth with both forms", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: P, token_env: T } }`), "auth needs"},
		{"auth with two passwords", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: P, password_file: /f } }`), "auth needs"},
		{"auth without a secret", raw(`{ name: a, url: "https://x/", auth: { username: u } }`), "auth needs"},
		{"auth env not set", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: NOPE } }`), "environment variable NOPE is not set"},
		{"auth env empty", raw(`{ name: a, url: "https://x/", auth: { token_env: EMPTY } }`), "is empty"},
		{"auth file unreadable", raw(`{ name: a, url: "https://x/", auth: { token_file: /no/such/file } }`), "/no/such/file"},
		{"tls half set", "data: /d\ntls: { cert: /c.pem }\n", "cert and key must be set together"},
		{"bad size", "data: /d\ncleanup: { max_size: 12XB }\n", "invalid size"},
		{"bad min_free", "data: /d\ncleanup: { min_free: 100% }\n", "invalid percentage"},
		{"bad clock", "data: /d\ncleanup: { at: \"25:00\" }\n", "invalid time"},
		{"negative unused_days", "data: /d\ncleanup: { unused_days: -1 }\n", "cleanup.unused_days"},
		{"negative repo unused_days", "data: /d\nrepos: { pypi: { unused_days: -1 } }\n", "repos.pypi.unused_days"},
		{"bad duration", raw(`{ name: a, url: "https://x/", not_found_ttl: soon }`), "invalid duration"},
		{"bad ttl", raw(`{ name: a, url: "https://x/", ttl: soon }`), "invalid ttl"},
		{"bad drain", "data: /d\nshutdown_drain: -5s\n", "invalid duration"},
		{"bad log level", "data: /d\nlog: { level: loud }\n", "log.level"},
		{"bad log format", "data: /d\nlog: { format: xml }\n", "log.format"},
		{"bad proxy", "data: /d\negress: { proxy: \"not a url\" }\n", "egress.proxy"},
		{"missing ca_file", "data: /d\negress: { ca_file: /no/such/ca.pem }\n", "egress.ca_file"},
		{"credentials in the proxy URL", "data: /d\negress: { proxy: \"http://svc:hunter2@proxy.corp:3128\" }\n", "put them in egress.proxy_auth"},
		{"proxy_auth without a proxy", "data: /d\negress: { proxy_auth: { username: svc, password_env: EMPTY } }\n", "egress.proxy_auth: set without egress.proxy"},
		{"proxy_auth with a token", "data: /d\negress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { token_env: EMPTY } }\n", "egress.proxy_auth: needs username"},
		{"proxy_auth env not set", "data: /d\negress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { username: svc, password_env: NOPE } }\n", "egress.proxy_auth: environment variable NOPE is not set"},
		{"empty listen", "data: /d\nlisten: \"\"\n", "listen"},
		{"listen without a port", "data: /d\nlisten: \"0.0.0.0\"\n", "listen"},
		{"listen with an empty port", "data: /d\nlisten: \"0.0.0.0:\"\n", "listen"},
		{"listen with a bad port", "data: /d\nlisten: \"0.0.0.0:http server\"\n", "listen"},
		{"listen with a port out of range", "data: /d\nlisten: \":70000\"\n", "listen"},
		{"bad admin_listen", "data: /d\nadmin_listen: \"127.0.0.1\"\n", "admin_listen"},
		{"top level is a list", "- a\n", "mapping"},
	}
	env := map[string]string{"EMPTY": ""}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, env)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
			if !strings.Contains(err.Error(), "kissmirror.yaml") {
				t.Errorf("error %q does not name the file", err)
			}
		})
	}
}

// The proxy URL can hold a password, so an error about it names the field
// and says what is wrong, never the value.
func TestProxyErrorNeverEchoesTheURL(t *testing.T) {
	_, err := loadString(t, "data: /d\negress: { proxy: \"ci:hunter2@egress.internal:3128\" }\n", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "egress.internal") {
		t.Fatalf("the error echoes the proxy URL: %v", err)
	}
	if !strings.Contains(err.Error(), "egress.proxy") {
		t.Errorf("the error does not name the field: %v", err)
	}
}

// ca_file must be a PEM bundle, not merely a file that exists: a wrong path
// to a text file would otherwise be found only when a fetch fails.
func TestCAFileMustHoldACertificate(t *testing.T) {
	dir := t.TempDir()
	junk := filepath.Join(dir, "junk.pem")
	if err := os.WriteFile(junk, []byte("-----BEGIN CERTIFICATE-----\nnot base64\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadString(t, "data: /d\negress: { ca_file: "+junk+" }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "egress.ca_file") {
		t.Fatalf("a file that is not PEM: %v", err)
	}
	good := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(good, testCertPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadString(t, "data: /d\negress: { ca_file: "+good+" }\n", nil); err != nil {
		t.Fatalf("a real PEM bundle: %v", err)
	}
}

// testCertPEM makes a throw-away self-signed certificate in PEM form.
func testCertPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestListenAddresses(t *testing.T) {
	for _, addr := range []string{":8080", "127.0.0.1:8081", "[::1]:8080", ":0", ":http", "0.0.0.0:65535"} {
		if _, err := loadString(t, "data: /d\nlisten: \""+addr+"\"\n", nil); err != nil {
			t.Errorf("listen %q: %v", addr, err)
		}
	}
}

func TestDisabledRepoIsNotResolved(t *testing.T) {
	// A disabled repo may name a secret that is not available here.
	_, err := loadString(t, `
data: /d
repos:
  tools:
    format: raw
    enabled: false
    upstreams: [ { name: a, url: "https://x/", auth: { token_env: NOT_SET } } ]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
}
```

Replace `internal/config/show_test.go`:

```go
package config

import (
	"bytes"
	"strings"
	"testing"
)

func show(t *testing.T, cfg *Config) string {
	t.Helper()
	var b bytes.Buffer
	if err := cfg.Show(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestShowRoundTrips(t *testing.T) {
	env := map[string]string{"NEXUS_PASSWORD": "s3cret", "PROXY": "x"}
	texts := map[string]string{
		"company":  companyFile,
		"defaults": "data: /d\n",
		"nothing":  "data: /d\nbuiltin_repos: false\n",
		"disabled": "data: /d\nrepos: { pypi: { enabled: false }, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", ttl: forever } ] } }\n",
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadString(t, text, env)
			if err != nil {
				t.Fatal(err)
			}
			first := show(t, cfg)
			again, err := loadString(t, first, env)
			if err != nil {
				t.Fatalf("the output of Show does not load: %v\n%s", err, first)
			}
			if second := show(t, again); second != first {
				t.Fatalf("Show is not stable:\n%s\n---\n%s", first, second)
			}
			if len(again.Repos) != len(cfg.Repos) {
				t.Fatalf("repos: %d, then %d", len(cfg.Repos), len(again.Repos))
			}
		})
	}
}

// An explicit empty file_hosts narrows a preset. Show must write it, or a
// reload of its own output would widen the upstream back to the preset's
// hosts.
func TestExplicitEmptyFileHostsSurvivesShow(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, file_hosts: [] } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := cfg.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("file_hosts: %v", hosts)
	}
	out := show(t, cfg)
	if !strings.Contains(out, "file_hosts: []") {
		t.Fatalf("Show dropped the empty file_hosts:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := again.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("the preset's hosts came back after a reload: %v", hosts)
	}
}

func TestShowNeverPrintsSecrets(t *testing.T) {
	env := map[string]string{"NEXUS_PASSWORD": "s3cret", "PROXY_PASSWORD": "hunter2"}
	cfg, err := loadString(t, companyFile+
		"egress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { username: svc, password_env: PROXY_PASSWORD } }\n", env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Egress.ProxyAuth == nil || cfg.Egress.ProxyAuth.Password() != "hunter2" {
		t.Fatalf("proxy_auth: %v", cfg.Egress.ProxyAuth)
	}
	out := show(t, cfg)
	// The proxy credentials load back from the output, like every other secret.
	again, err := loadString(t, out, env)
	if err != nil || again.Egress.ProxyAuth == nil || again.Egress.ProxyAuth.Password() != "hunter2" {
		t.Fatalf("proxy_auth did not survive Show: %v, %v", again, err)
	}
	for _, secret := range []string{"s3cret", "hunter2"} {
		if strings.Contains(out, secret) {
			t.Fatalf("Show printed the secret %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"password_env: NEXUS_PASSWORD", "password_env: PROXY_PASSWORD", "username: svc", "builtin_repos: false", "proxy.corp:3128", "preset: pypi.org", "max_size: 500GiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("Show output lacks %q:\n%s", want, out)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: FAIL to build with `cfg.Egress.ProxyAuth undefined`.

- [ ] **Step 3: Write the implementation**

Replace `internal/config/config.go`:

```go
package config

import (
	"fmt"
	"log/slog"
)

// Formats of a repo.
const (
	FormatPyPI = "pypi"
	FormatRaw  = "raw"
)

// Config is the resolved configuration: defaults applied, presets expanded,
// secrets read, everything validated. The YAML tags serve Show.
type Config struct {
	Listen        string
	AdminListen   string
	Data          string // absolute
	TLS           TLS
	Dashboard     bool
	ShutdownDrain Duration
	BuiltinRepos  bool
	Log           Log
	Egress        Egress
	Cleanup       Cleanup
	Repos         []*Repo // enabled repos only, sorted by name
}

// Repo returns the enabled repo of that name, or nil.
func (c *Config) Repo(name string) *Repo {
	for _, r := range c.Repos {
		if r.Name == name {
			return r
		}
	}
	return nil
}

type TLS struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// Enabled reports whether the public listener serves HTTPS.
func (t TLS) Enabled() bool { return t.Cert != "" }

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// Egress is how KissMirror reaches its upstreams. The proxy URL never holds
// credentials: they come from ProxyAuth, through the environment or a file,
// like every other secret.
type Egress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *Auth    `yaml:"proxy_auth,omitempty"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type Cleanup struct {
	MaxSize    Size      `yaml:"max_size"`
	UnusedDays int       `yaml:"unused_days"`
	MinFree    MinFree   `yaml:"min_free"`
	At         ClockTime `yaml:"at"`
}

type Repo struct {
	Name   string `yaml:"-"`
	Format string `yaml:"format"`
	// UnusedDays is the repo's own value when it sets one, else
	// cleanup.unused_days; 0 keeps objects forever (cleanup rule 1, §10).
	UnusedDays int         `yaml:"unused_days"`
	Deny       []string    `yaml:"deny,omitempty"`
	Upstreams  []*Upstream `yaml:"upstreams"`
}

// Upstream is one source of a repo. URL always ends in "/".
type Upstream struct {
	Preset      string   `yaml:"preset,omitempty"`
	Name        string   `yaml:"name"`
	URL         string   `yaml:"url"`
	Auth        *Auth    `yaml:"auth,omitempty"`
	Names       []string `yaml:"names,omitempty"`
	TTL         TTL      `yaml:"ttl"`
	NotFoundTTL Duration `yaml:"not_found_ttl"`
	// FileHosts has no omitempty: an explicit `file_hosts: []` narrows a
	// preset, and Show must write it, or a reload of its own output would
	// widen the upstream back to the preset's hosts.
	FileHosts    []string `yaml:"file_hosts"`
	MaxDownloads int      `yaml:"max_downloads"`
}

// Auth holds where a credential comes from and, unexported, its value. YAML
// never sees the secret, because the fields that hold it are unexported; fmt
// and slog never see it either, because of the three methods below. Password
// and Token are the only ways to read it.
type Auth struct {
	Username     string `yaml:"username,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	TokenEnv     string `yaml:"token_env,omitempty"`
	TokenFile    string `yaml:"token_file,omitempty"`

	password, token string
}

// String says where the credential comes from, never what it is. The
// receiver is a value, so that both Auth and *Auth carry the method and fmt
// uses it wherever an Auth is nested, in an Upstream or in a Config.
func (a Auth) String() string {
	switch {
	case a.PasswordEnv != "":
		return fmt.Sprintf("basic(username=%s, password_env=%s)", a.Username, a.PasswordEnv)
	case a.PasswordFile != "":
		return fmt.Sprintf("basic(username=%s, password_file=%s)", a.Username, a.PasswordFile)
	case a.TokenEnv != "":
		return fmt.Sprintf("bearer(token_env=%s)", a.TokenEnv)
	case a.TokenFile != "":
		return fmt.Sprintf("bearer(token_file=%s)", a.TokenFile)
	}
	return "auth(no credential)"
}

// GoString covers %#v, which would otherwise print the unexported fields.
func (a Auth) GoString() string { return "config.Auth(" + a.String() + ")" }

// LogValue covers slog, whose handlers format an unknown value the way fmt
// does.
func (a Auth) LogValue() slog.Value { return slog.StringValue(a.String()) }

// Password returns the basic-auth password, or "" for token auth.
func (a *Auth) Password() string { return a.password }

// Token returns the bearer token, or "" for basic auth.
func (a *Auth) Token() string { return a.token }
```

Replace `internal/config/raw.go`:

```go
package config

// The raw types are what the YAML decodes into. Pointers mean "not set", so
// that presets and defaults can fill the gaps in resolve.go.

type rawConfig struct {
	Listen        string               `yaml:"listen"`
	AdminListen   string               `yaml:"admin_listen"`
	Data          string               `yaml:"data"`
	TLS           TLS                  `yaml:"tls"`
	Dashboard     bool                 `yaml:"dashboard"`
	ShutdownDrain Duration             `yaml:"shutdown_drain"`
	BuiltinRepos  bool                 `yaml:"builtin_repos"`
	Log           Log                  `yaml:"log"`
	Egress        rawEgress            `yaml:"egress"`
	Cleanup       Cleanup              `yaml:"cleanup"`
	Presets       map[string]rawPreset `yaml:"presets"`
	Repos         map[string]*rawRepo  `yaml:"repos"`
}

type rawEgress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *rawAuth `yaml:"proxy_auth"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type rawPreset struct {
	Format       string    `yaml:"format"`
	URL          string    `yaml:"url"`
	FileHosts    []string  `yaml:"file_hosts"`
	TTL          *TTL      `yaml:"ttl"`
	NotFoundTTL  *Duration `yaml:"not_found_ttl"`
	MaxDownloads *int      `yaml:"max_downloads"`
}

type rawRepo struct {
	Format     string        `yaml:"format"`
	Enabled    *bool         `yaml:"enabled"`
	UnusedDays *int          `yaml:"unused_days"`
	Deny       []string      `yaml:"deny"`
	Upstreams  []rawUpstream `yaml:"upstreams"`
}

type rawUpstream struct {
	Preset       string    `yaml:"preset"`
	Name         string    `yaml:"name"`
	URL          string    `yaml:"url"`
	Auth         *rawAuth  `yaml:"auth"`
	Names        []string  `yaml:"names"`
	TTL          *TTL      `yaml:"ttl"`
	NotFoundTTL  *Duration `yaml:"not_found_ttl"`
	FileHosts    []string  `yaml:"file_hosts"`
	MaxDownloads *int      `yaml:"max_downloads"`
}

type rawAuth struct {
	Username     string `yaml:"username"`
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	TokenEnv     string `yaml:"token_env"`
	TokenFile    string `yaml:"token_file"`
}
```

Replace `internal/config/resolve.go`:

```go
package config

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

const (
	defaultNotFoundTTL  = Duration(10 * time.Minute)
	defaultMaxDownloads = 32
)

// defaultTTL is the freshness of pages (pypi) or files (raw) when neither
// the upstream entry nor its preset sets one (spec §5.3).
var defaultTTL = map[string]TTL{
	FormatPyPI: {D: 30 * time.Second},
	FormatRaw:  {D: 24 * time.Hour},
}

// resolve validates the decoded file and builds the Config.
func resolve(raw *rawConfig, opts Options) (*Config, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.LookupEnv
	}
	cfg := &Config{
		Listen: raw.Listen, AdminListen: raw.AdminListen, Data: raw.Data, TLS: raw.TLS,
		Dashboard: raw.Dashboard, ShutdownDrain: raw.ShutdownDrain, BuiltinRepos: raw.BuiltinRepos,
		Log: raw.Log, Cleanup: raw.Cleanup,
		Egress: Egress{Proxy: raw.Egress.Proxy, NoProxy: raw.Egress.NoProxy, CAFile: raw.Egress.CAFile},
	}
	switch {
	case cfg.Data == "":
		return nil, errors.New("data: required (set `data` in the configuration file, or pass --data)")
	case (cfg.TLS.Cert == "") != (cfg.TLS.Key == ""):
		return nil, errors.New("tls: cert and key must be set together")
	case !slices.Contains([]string{"debug", "info", "warn", "error"}, cfg.Log.Level):
		return nil, fmt.Errorf("log.level: %q is not one of debug, info, warn, error", cfg.Log.Level)
	case !slices.Contains([]string{"json", "text"}, cfg.Log.Format):
		return nil, fmt.Errorf("log.format: %q is not one of json, text", cfg.Log.Format)
	case cfg.Cleanup.UnusedDays < 0:
		return nil, errors.New("cleanup.unused_days: must not be negative")
	}
	for _, l := range []struct{ field, addr string }{{"listen", cfg.Listen}, {"admin_listen", cfg.AdminListen}} {
		if err := checkListen(l.field, l.addr); err != nil {
			return nil, err
		}
	}
	abs, err := filepath.Abs(cfg.Data)
	if err != nil {
		return nil, fmt.Errorf("data: %w", err)
	}
	cfg.Data = abs
	if err := checkEgress(cfg.Egress); err != nil {
		return nil, err
	}
	if cfg.Egress.ProxyAuth, err = resolveProxyAuth(cfg.Egress.Proxy, raw.Egress.ProxyAuth, getenv); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(raw.Repos))
	for name := range raw.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rr := raw.Repos[name]
		if err := store.ValidateRepo(name); err != nil {
			return nil, fmt.Errorf("repos.%s: %w", name, err)
		}
		if rr == nil {
			return nil, fmt.Errorf("repos.%s: empty definition", name)
		}
		if rr.Enabled != nil && !*rr.Enabled {
			continue
		}
		repo, err := resolveRepo(name, rr, cfg.Cleanup.UnusedDays, raw.Presets, getenv)
		if err != nil {
			return nil, err
		}
		cfg.Repos = append(cfg.Repos, repo)
	}
	return cfg, nil
}

// serviceRE matches a port given as a service name, as /etc/services spells
// it.
var serviceRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// checkListen accepts a "host:port" listen address. An empty host means
// every interface; the port is a number or a service name.
func checkListen(field, addr string) error {
	bad := fmt.Errorf("%s: %q is not a listen address (want host:port, such as \":8080\" or \"127.0.0.1:8081\")", field, addr)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return bad
	}
	if n, err := strconv.Atoi(port); err == nil {
		if n < 0 || n > 65535 {
			return bad
		}
		return nil
	}
	if !serviceRE.MatchString(port) {
		return bad
	}
	return nil
}

func checkEgress(e Egress) error {
	// The proxy URL can hold a password, so the error names the field and
	// says what is wrong; it never echoes the value.
	if e.Proxy != "" {
		u, err := url.Parse(e.Proxy)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return errors.New("egress.proxy: must be an absolute URL with a scheme and a host, such as http://proxy.corp:3128")
		}
		if u.User != nil {
			return errors.New("egress.proxy: must not contain credentials; put them in egress.proxy_auth")
		}
	}
	// A bundle that holds no certificate would be found only when a fetch
	// fails, so it is read and parsed here.
	if e.CAFile != "" {
		b, err := os.ReadFile(e.CAFile)
		if err != nil {
			return fmt.Errorf("egress.ca_file: %w", err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(b) {
			return fmt.Errorf("egress.ca_file: %s holds no PEM certificate", e.CAFile)
		}
	}
	return nil
}

// resolveProxyAuth reads the proxy's credentials. A proxy takes a user name
// and a password; a bearer token makes no sense there.
func resolveProxyAuth(proxy string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	if proxy == "" {
		return nil, errors.New("egress.proxy_auth: set without egress.proxy")
	}
	if ra.TokenEnv != "" || ra.TokenFile != "" {
		return nil, errors.New("egress.proxy_auth: needs username with one of password_env or password_file")
	}
	return resolveAuth("egress.proxy_auth", ra, getenv)
}

func resolveRepo(name string, rr *rawRepo, unusedDays int, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Repo, error) {
	where := "repos." + name
	if rr.Format != FormatPyPI && rr.Format != FormatRaw {
		return nil, fmt.Errorf("%s: format must be %q or %q, not %q", where, FormatPyPI, FormatRaw, rr.Format)
	}
	if len(rr.Upstreams) == 0 {
		return nil, fmt.Errorf("%s: at least one upstream is required", where)
	}
	if err := checkGlobs(where+".deny", rr.Deny); err != nil {
		return nil, err
	}
	// The repo's own unused_days wins over cleanup.unused_days; 0 keeps
	// its objects forever.
	if rr.UnusedDays != nil {
		if *rr.UnusedDays < 0 {
			return nil, fmt.Errorf("%s.unused_days: must not be negative", where)
		}
		unusedDays = *rr.UnusedDays
	}
	repo := &Repo{Name: name, Format: rr.Format, UnusedDays: unusedDays, Deny: rr.Deny}
	seen := map[string]bool{}
	for i := range rr.Upstreams {
		u, err := resolveUpstream(fmt.Sprintf("%s.upstreams[%d]", where, i), &rr.Upstreams[i], rr.Format, presets, getenv)
		if err != nil {
			return nil, err
		}
		if seen[u.Name] {
			return nil, fmt.Errorf("%s: duplicate upstream name %q", where, u.Name)
		}
		seen[u.Name] = true
		repo.Upstreams = append(repo.Upstreams, u)
	}
	return repo, nil
}

func resolveUpstream(where string, ru *rawUpstream, format string, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Upstream, error) {
	u := &Upstream{Preset: ru.Preset, Name: ru.Name, URL: ru.URL, Names: ru.Names, FileHosts: ru.FileHosts}
	ttl, notFound, maxDownloads := ru.TTL, ru.NotFoundTTL, ru.MaxDownloads
	if ru.Preset != "" {
		p, ok := presets[ru.Preset]
		if !ok {
			return nil, fmt.Errorf("%s: unknown preset %q", where, ru.Preset)
		}
		if p.Format != format {
			return nil, fmt.Errorf("%s: preset %q is for format %q, the repo is %q", where, ru.Preset, p.Format, format)
		}
		if u.Name == "" {
			u.Name = ru.Preset
		}
		if u.URL == "" {
			u.URL = p.URL
		}
		if u.FileHosts == nil {
			u.FileHosts = p.FileHosts
		}
		if ttl == nil {
			ttl = p.TTL
		}
		if notFound == nil {
			notFound = p.NotFoundTTL
		}
		if maxDownloads == nil {
			maxDownloads = p.MaxDownloads
		}
	}
	if u.Name == "" {
		return nil, fmt.Errorf("%s: name is required (or use a preset)", where)
	}
	if err := store.ValidateUpstream(u.Name); err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	normalised, err := normaliseURL(u.URL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	u.URL = normalised

	u.TTL = defaultTTL[format]
	if ttl != nil {
		u.TTL = *ttl
	}
	if u.TTL.Forever && format != FormatRaw {
		return nil, fmt.Errorf("%s: ttl \"forever\" is only allowed for raw repos", where)
	}
	u.NotFoundTTL = defaultNotFoundTTL
	if notFound != nil {
		u.NotFoundTTL = *notFound
	}
	u.MaxDownloads = defaultMaxDownloads
	if maxDownloads != nil {
		u.MaxDownloads = *maxDownloads
	}
	if u.MaxDownloads < 1 {
		return nil, fmt.Errorf("%s: max_downloads must be at least 1", where)
	}
	if len(u.FileHosts) > 0 && format != FormatPyPI {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi repos", where)
	}
	if err := checkGlobs(where+".names", u.Names); err != nil {
		return nil, err
	}
	if u.Auth, err = resolveAuth(where+".auth", ru.Auth, getenv); err != nil {
		return nil, err
	}
	return u, nil
}

// normaliseURL checks an upstream URL and makes it end in "/".
func normaliseURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("url %q must be an absolute http or https URL, without credentials, query or fragment", s)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u.String(), nil
}

func checkGlobs(where string, globs []string) error {
	for _, g := range globs {
		if g == "" {
			return fmt.Errorf("%s: empty pattern", where)
		}
	}
	return nil
}

// resolveAuth checks that exactly one form of credentials is given and reads
// the secret.
func resolveAuth(where string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	a := &Auth{
		Username: ra.Username, PasswordEnv: ra.PasswordEnv, PasswordFile: ra.PasswordFile,
		TokenEnv: ra.TokenEnv, TokenFile: ra.TokenFile,
	}
	passwords := count(a.PasswordEnv, a.PasswordFile)
	tokens := count(a.TokenEnv, a.TokenFile)
	var err error
	switch {
	case a.Username != "" && passwords == 1 && tokens == 0:
		a.password, err = readSecret(a.PasswordEnv, a.PasswordFile, getenv)
	case a.Username == "" && passwords == 0 && tokens == 1:
		a.token, err = readSecret(a.TokenEnv, a.TokenFile, getenv)
	default:
		err = errors.New("auth needs either username with one of password_env or password_file, or one of token_env or token_file")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	return a, nil
}

func count(values ...string) int {
	n := 0
	for _, v := range values {
		if v != "" {
			n++
		}
	}
	return n
}

// readSecret reads a secret from an environment variable or from a file.
// The error never contains the secret.
func readSecret(env, file string, getenv func(string) (string, bool)) (string, error) {
	var secret string
	if env != "" {
		v, ok := getenv(env)
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", env)
		}
		secret = v
	} else {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		secret = strings.TrimRight(string(b), "\r\n")
	}
	if secret == "" {
		return "", fmt.Errorf("the secret from %s%s is empty", env, file)
	}
	return secret, nil
}
```

Replace `internal/config/show.go`:

```go
package config

import (
	"io"

	"gopkg.in/yaml.v3"
)

// showDoc is the shape of the configuration file.
type showDoc struct {
	Listen        string     `yaml:"listen"`
	AdminListen   string     `yaml:"admin_listen"`
	Data          string     `yaml:"data"`
	TLS           TLS        `yaml:"tls"`
	Dashboard     bool       `yaml:"dashboard"`
	ShutdownDrain Duration   `yaml:"shutdown_drain"`
	BuiltinRepos  bool       `yaml:"builtin_repos"`
	Log           Log        `yaml:"log"`
	Egress        Egress     `yaml:"egress"`
	Cleanup       Cleanup    `yaml:"cleanup"`
	Repos         *yaml.Node `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full and builtin_repos is false, so loading it gives this same
// configuration whatever the built-in defaults of a later version. Secrets
// are never written: Auth keeps them in unexported fields, and the proxy URL
// cannot hold credentials.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain, BuiltinRepos: false,
		Log: c.Log, Egress: c.Egress, Cleanup: c.Cleanup, Repos: repos,
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Close()
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config/config.go internal/config/raw.go internal/config/resolve.go internal/config/resolve_test.go internal/config/show.go internal/config/show_test.go
git commit -m "feat(config): egress.proxy_auth; credentials are refused inside egress.proxy"
```

---

### Task 4: Upstream: the circuit breaker

Per upstream (spec §7.2): five consecutive failures (transport error, timeout, 5xx) open the breaker for 30 seconds; after that one probe request is let through, success closes the breaker, failure reopens it. A request that its caller abandoned says nothing about the upstream, and gives the probe slot back. `Blocked` answers "would a request be refused now" without taking the probe: the engine asks it before it waits for a download slot.

**Files:**
- Create: `internal/upstream/breaker.go`
- Test: `internal/upstream/breaker_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `type Outcome int` with `Success`, `Failure`, `Abandoned`; `NewBreaker(now func() time.Time, onChange func(open bool)) *Breaker` (both may be nil; `onChange` is called outside the lock, on each opening and closing); `(*Breaker).Allow() bool` (every allowed request ends with one `Report`), `(*Breaker).Report(Outcome)`, `(*Breaker).Open() bool`, `(*Breaker).Blocked() bool`.

- [ ] **Step 1: Write the failing tests**

Create `internal/upstream/breaker_test.go`:

```go
package upstream

import (
	"testing"
	"time"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

// allowed is Allow where the test does not care whether the request it stands
// for was granted the probe.
func allowed(b *Breaker) bool { a, _ := b.Allow(); return a }

func TestBreaker(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var changes []bool
	b := NewBreaker(clock.now, func(open bool) { changes = append(changes, open) })

	// Four failures, a success, four failures: never five in a row.
	for i := 0; i < 4; i++ {
		b.Allow()
		b.Report(Failure)
	}
	b.Allow()
	b.Report(Success)
	for i := 0; i < 4; i++ {
		b.Allow()
		b.Report(Failure)
	}
	if b.Open() || !allowed(b) {
		t.Fatal("the breaker opened without five consecutive failures")
	}
	b.Report(Failure) // the fifth
	if !b.Open() || allowed(b) {
		t.Fatal("five consecutive failures must open the breaker")
	}

	clock.advance(29 * time.Second)
	if allowed(b) {
		t.Fatal("still open after 29 s")
	}
	clock.advance(2 * time.Second)
	if ok, probe := b.Allow(); !ok || !probe {
		t.Fatalf("after 30 s one probe must be let through, and say so: allowed=%v probe=%v", ok, probe)
	}
	if allowed(b) {
		t.Fatal("only one probe at a time")
	}
	b.Report(Failure) // the probe fails: open for another 30 s
	if !b.Open() || allowed(b) {
		t.Fatal("a failed probe must reopen the breaker")
	}

	clock.advance(31 * time.Second)
	if !allowed(b) {
		t.Fatal("second probe")
	}
	b.Report(Abandoned) // the caller gave up: another probe may go
	if !b.Open() || !allowed(b) {
		t.Fatal("an abandoned probe must free the probe slot and leave the breaker open")
	}
	b.Report(Success)
	if b.Open() || !allowed(b) {
		t.Fatal("a successful probe must close the breaker")
	}
	b.Report(Success)

	if len(changes) != 2 || changes[0] != true || changes[1] != false {
		t.Fatalf("changes: %v, want one opening and one closing", changes)
	}
}

// The probe's headers are what close the breaker: an upstream that answers is
// reachable again, and holding the breaker open until the end of the probe's
// body would refuse every other request for the length of the first download
// after an outage. The failure count is kept, so the report the probe still
// owes decides what comes next.
func TestTheProbesHeadersCloseTheBreaker(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	var changes []bool
	b := NewBreaker(clock.now, func(open bool) { changes = append(changes, open) })
	open := func() {
		t.Helper()
		for i := 0; i < breakerThreshold; i++ {
			b.Allow()
			b.Report(Failure)
		}
		if !b.Open() {
			t.Fatal("five consecutive failures must open the breaker")
		}
	}

	// The probe answers, and the requests behind it go through at once, while
	// its own body is still in flight.
	open()
	clock.advance(31 * time.Second)
	if ok, probe := b.Allow(); !ok || !probe {
		t.Fatalf("the probe: allowed=%v probe=%v", ok, probe)
	}
	b.Probed()
	if b.Open() || b.Blocked() {
		t.Fatal("the probe's headers close the breaker, before its body ends")
	}
	ok, probe := b.Allow()
	if !ok || probe {
		t.Fatalf("a closed breaker allows a request and grants no probe: allowed=%v probe=%v", ok, probe)
	}
	// The probe's body then breaks. The count was kept, so it reopens at once,
	// and the request that went through in the meantime says nothing.
	b.Report(Failure)
	if !b.Open() {
		t.Fatal("a probe whose body fails must reopen the breaker")
	}
	b.Report(Abandoned)
	if !b.Open() {
		t.Fatal("a caller who gave up must not close a reopened breaker")
	}

	// A probe whose body ends well clears the failures: five more are needed.
	clock.advance(31 * time.Second)
	b.Allow()
	b.Probed()
	b.Report(Success)
	for i := 0; i < breakerThreshold-1; i++ {
		b.Allow()
		b.Report(Failure)
	}
	if b.Open() {
		t.Fatal("the probe's success clears the count: four failures are not five")
	}
	b.Allow()
	b.Report(Failure)
	if !b.Open() {
		t.Fatal("the fifth failure must open the breaker again")
	}

	// An abandoned probe whose headers had already closed the breaker leaves
	// it closed: the caller gave up, which says nothing about the upstream.
	clock.advance(31 * time.Second)
	b.Allow()
	b.Probed()
	b.Report(Abandoned)
	if b.Open() || b.Blocked() {
		t.Fatal("an abandoned probe must not reopen a breaker its headers closed")
	}
	b.Probed() // nothing is probing: a no-op

	want := []bool{true, false, true, false, true, false}
	if len(changes) != len(want) {
		t.Fatalf("changes: %v, want %v", changes, want)
	}
	for i, w := range want {
		if changes[i] != w {
			t.Fatalf("changes: %v, want %v", changes, want)
		}
	}
}

func TestBreakerDefaults(t *testing.T) {
	b := NewBreaker(nil, nil)
	for i := 0; i < breakerThreshold; i++ {
		b.Allow()
		b.Report(Failure)
	}
	if !b.Open() {
		t.Fatal("want an open breaker")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/upstream/`
Expected: FAIL to build with `undefined: NewBreaker`.

- [ ] **Step 3: Write the implementation**

Create `internal/upstream/breaker.go`:

```go
// Package upstream is the HTTP client of one upstream: egress settings,
// credentials, timeouts, retries for pages, and a circuit breaker (spec §7).
package upstream

import (
	"sync"
	"time"
)

const (
	breakerThreshold = 5                // consecutive failures that open the breaker
	breakerOpenFor   = 30 * time.Second // how long it stays open before one probe
)

// Outcome is what a request tells the breaker.
type Outcome int

const (
	Success   Outcome = iota // the upstream answered, whatever the status below 500
	Failure                  // transport error, timeout or 5xx
	Abandoned                // the caller gave up: says nothing about the upstream
)

// Breaker is the circuit breaker of one upstream (spec §7.2). Five
// consecutive failures open it for 30 seconds. After that one probe request
// is let through: its headers close the breaker (Probed), so that the other
// requests are not held for the length of its body, and its own report then
// says what it was worth — a failure reopens the breaker, a success clears
// the failures.
type Breaker struct {
	mu        sync.Mutex
	now       func() time.Time
	onChange  func(open bool)
	failures  int
	openUntil time.Time // zero while the breaker is closed
	probing   bool
}

// NewBreaker returns a closed breaker. onChange is called, outside the
// breaker's lock, each time it opens or closes; it can be nil.
func NewBreaker(now func() time.Time, onChange func(open bool)) *Breaker {
	if now == nil {
		now = time.Now
	}
	if onChange == nil {
		onChange = func(bool) {}
	}
	return &Breaker{now: now, onChange: onChange}
}

// Allow reports whether a request may go to the upstream now, and whether it
// is the one probe of an open breaker. Every request that was allowed must
// end with one Report; a probe also tells the breaker when its headers
// arrived, with Probed.
func (b *Breaker) Allow() (allowed, probe bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.openUntil.IsZero():
		return true, false
	case b.now().Before(b.openUntil) || b.probing:
		return false, false
	}
	b.probing = true // the one probe
	return true, true
}

// Probed says that the probe's headers arrived; the breaker closes now rather
// than at the end of its body. The failure count is kept: the probe's own
// report still follows — a Failure reopens the breaker at once, a Success
// resets the count.
func (b *Breaker) Probed() {
	b.mu.Lock()
	closing := b.probing && !b.openUntil.IsZero()
	if b.probing {
		b.probing, b.openUntil = false, time.Time{}
	}
	b.mu.Unlock()
	if closing {
		b.onChange(false)
	}
}

// Report records how an allowed request ended.
func (b *Breaker) Report(o Outcome) {
	b.mu.Lock()
	wasOpen := !b.openUntil.IsZero()
	switch o {
	case Success:
		b.failures, b.openUntil, b.probing = 0, time.Time{}, false
	case Failure:
		b.failures++
		if wasOpen || b.failures >= breakerThreshold {
			b.openUntil, b.probing = b.now().Add(breakerOpenFor), false
		}
	case Abandoned:
		b.probing = false
	}
	isOpen := !b.openUntil.IsZero()
	b.mu.Unlock()
	if wasOpen != isOpen {
		b.onChange(isOpen)
	}
}

// Open reports whether the breaker is open.
func (b *Breaker) Open() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.openUntil.IsZero()
}

// Blocked reports whether a request would be refused right now: the breaker
// is open and it is not time for the probe. Unlike Allow it takes nothing, so
// a caller can ask before it spends a download slot on a request that is
// going to be refused.
func (b *Breaker) Blocked() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.openUntil.IsZero() {
		return false
	}
	return b.now().Before(b.openUntil) || b.probing
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/upstream/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/upstream
git commit -m "feat(upstream): the circuit breaker"
```

---

### Task 5: Upstream: the client

One `http.Client` per upstream (spec §7.1): proxy from `egress.proxy` with its `no_proxy` list and `proxy_auth`, else from the environment; `egress.ca_file` added to the system roots; connect 10 s, TLS 10 s, response headers 30 s, and a body that fails when the **upstream** sends nothing for 60 s (the timer runs only while a read is blocked, so a slow consumer never looks like a slow upstream). Credentials are attached only to the upstream's own scheme and host: a file URL on another host, or an `http` link of an `https` upstream, never sees them; Go drops them when a redirect leaves the host, and the client drops them itself when a redirect leaves `https` for `http` on the same host name. Only `GET` and `HEAD` are sent, only over `http` or `https`, and only to the upstream's host or one of its `file_hosts`. A transport error names the URL without its query string, because that text reaches the log, the events and the dashboard. Every request is counted for the metrics of §11.4, the tallies and the breaker; failures raise a `warn` event, at most one per minute, and are kept for the dashboard.

**Files:**
- Create: `internal/upstream/client.go`
- Test: `internal/upstream/client_test.go`

**Interfaces:**
- Consumes: `config.Upstream`, `config.Egress`, `config.Auth` (Plan A, Task 3); `metrics.Registry`, `metrics.Tallies`, `metrics.Events` (Tasks 1 and 2); `Breaker` (Task 4); `buildinfo.Version`.
- Produces: `upstream.NewMetrics(r *metrics.Registry) *Metrics` (families `kissmirror_upstream_requests_total{repo,upstream,code_class}`, `kissmirror_upstream_request_duration_seconds{repo,upstream}`, `kissmirror_upstream_bytes_total{repo,upstream}`, `kissmirror_upstream_breaker_open{repo,upstream}`; one set per process); `type Options struct{ Metrics *Metrics; Tallies *metrics.Tallies; Events *metrics.Events; Logger *slog.Logger; Now func() time.Time }` (every field may be zero); `New(repo string, up *config.Upstream, egress config.Egress, o Options) (*Client, error)`; `(*Client).Fetch(ctx, method, rawurl string, header http.Header) (*http.Response, error)` (one GET or HEAD, no retry, `Accept-Encoding: identity`, the caller closes the body; `ErrBreakerOpen` without touching the network while the breaker is open); `(*Client).BreakerOpen() bool`, `(*Client).Blocked() bool`, `(*Client).LastError() (msg string, at time.Time)`; `var ErrBreakerOpen`. Package-private, used by Task 6: `(*Client).do`, the `sleep` field, `codeClass`.

- [ ] **Step 1: Write the failing tests**

Create `internal/upstream/client_test.go`:

```go
package upstream

import (
	"bufio"
	"context"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

var ctx = context.Background()

type deps struct {
	reg     *metrics.Registry
	m       *Metrics
	tallies *metrics.Tallies
	events  *metrics.Events
}

func newDeps() *deps {
	reg := metrics.NewRegistry()
	return &deps{reg: reg, m: NewMetrics(reg), tallies: metrics.NewTallies(), events: metrics.NewEvents()}
}

func (d *deps) options() Options {
	return Options{Metrics: d.m, Tallies: d.tallies, Events: d.events}
}

func newClient(t *testing.T, d *deps, baseURL string, auth *config.Auth, egress config.Egress, fileHosts ...string) *Client {
	t.Helper()
	up := &config.Upstream{Name: "up", URL: baseURL + "/", Auth: auth, FileHosts: fileHosts, MaxDownloads: 4}
	c, err := New("pypi", up, egress, d.options())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// loadAuth builds a resolved Auth through the configuration loader, the only
// way to set its secret.
func loadAuth(t *testing.T, yamlAuth string, env map[string]string) *config.Auth {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k.yaml")
	text := "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x.example/\", auth: " + yamlAuth + " } ] } }\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path, Getenv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }})
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Repo("tools").Upstreams[0].Auth
}

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFetchHeadersAndScopedCredentials(t *testing.T) {
	var own, other http.Header
	ownSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		own = r.Header.Clone()
		io.WriteString(w, "own")
	}))
	defer ownSrv.Close()
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other = r.Header.Clone()
		io.WriteString(w, "other")
	}))
	defer otherSrv.Close()

	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), ownSrv.URL, auth, config.Egress{}, "127.0.0.1")

	resp, err := c.Fetch(ctx, http.MethodGet, ownSrv.URL+"/simple/x/", http.Header{"If-None-Match": {`"abc"`}})
	if err != nil || body(t, resp) != "own" {
		t.Fatal(err)
	}
	if user, pass, ok := (&http.Request{Header: own}).BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("the upstream's own host must get the credentials: %v", own)
	}
	if own.Get("Accept-Encoding") != "identity" || !strings.HasPrefix(own.Get("User-Agent"), "kissmirror/") || own.Get("If-None-Match") != `"abc"` {
		t.Errorf("headers: %v", own)
	}

	// A file URL on another host must never see the credentials.
	resp, err = c.Fetch(ctx, http.MethodGet, otherSrv.URL+"/packages/x.whl", nil)
	if err != nil || body(t, resp) != "other" {
		t.Fatal(err)
	}
	if other.Get("Authorization") != "" {
		t.Errorf("credentials leaked to another host: %v", other)
	}

	// Nor may a caller's own Authorization: the rule is the client's, and a
	// header it was handed carries credentials just as far.
	resp, err = c.Fetch(ctx, http.MethodGet, otherSrv.URL+"/packages/y.whl", http.Header{"Authorization": {"Basic Y2FsbGVyOnBhc3M="}})
	if err != nil || body(t, resp) != "other" {
		t.Fatal(err)
	}
	if other.Get("Authorization") != "" {
		t.Errorf("a caller's credentials leaked to another host: %v", other)
	}
}

// A page behind a reverse proxy without X-Forwarded-Proto lists its own
// host over plain http: the credentials must not follow (spec §7.1).
func TestCredentialsAreNotSentOnASchemeDowngrade(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	seen := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		rd, head := bufio.NewReader(conn), strings.Builder{}
		for {
			line, err := rd.ReadString('\n')
			head.WriteString(line)
			if err != nil || line == "\r\n" {
				break
			}
		}
		seen <- head.String()
		io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
	}()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	// The upstream is https on that host and port; the page names http.
	c := newClient(t, newDeps(), "https://"+ln.Addr().String(), auth, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/files/x.whl", nil)
	if err == nil {
		resp.Body.Close()
	}
	if got := <-seen; strings.Contains(got, "Authorization:") {
		t.Errorf("the credentials went out in clear on a scheme downgrade:\n%s", got)
	}
}

// An upstream is read, never written, and only where the configuration says
// it lives (spec §8.4).
func TestFetchRefusesOtherMethodsAndOtherHosts(t *testing.T) {
	var seen atomic.Int32
	count := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen.Add(1) })
	own, other := httptest.NewServer(count), httptest.NewServer(count)
	defer own.Close()
	defer other.Close()
	d := newDeps()
	c := newClient(t, d, own.URL, nil, config.Egress{})
	for _, bad := range []struct {
		what string
		call func() error
	}{
		{"DELETE", func() error { _, err := c.Fetch(ctx, http.MethodDelete, own.URL+"/x", nil); return err }},
		{"POST", func() error { _, err := c.Fetch(ctx, http.MethodPost, own.URL+"/x", nil); return err }},
		{"a file on another host", func() error { _, err := c.Fetch(ctx, http.MethodGet, other.URL+"/x.whl", nil); return err }},
		// A URL that is not http is refused here, so that the transport's
		// "unsupported protocol scheme" never counts as a failure of the
		// upstream and never helps to open the breaker.
		{"an ftp URL", func() error { _, err := c.Fetch(ctx, http.MethodGet, "ftp://nexus.corp.example/x", nil); return err }},
		{"a schemeless URL", func() error { _, err := c.Fetch(ctx, http.MethodGet, "//nexus.corp.example/x", nil); return err }},
		{"a relative URL", func() error { _, err := c.Fetch(ctx, http.MethodGet, "/relative", nil); return err }},
	} {
		if err := bad.call(); err == nil {
			t.Errorf("%s must be refused", bad.what)
		}
	}
	// A refused URL is named without its query, whether it parses or not: the
	// refusal reaches the log and the dashboard, and the URLs that get here
	// come from upstream pages, which sign them.
	for _, secret := range []string{"ftp://nexus.corp.example/x?sig=SECRET", "http://[::1/x?sig=SECRET"} {
		err := func() error { _, err := c.Fetch(ctx, http.MethodGet, secret, nil); return err }()
		if err == nil {
			t.Fatalf("%s must be refused", secret)
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("a refusal carries the query of the URL: %v", err)
		}
	}
	if seen.Load() != 0 {
		t.Errorf("%d requests were sent anyway", seen.Load())
	}
	// None of them said anything about the upstream.
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 {
		t.Error("a refusal must not count as a failure of the upstream")
	}
	// A host of file_hosts is reached, whatever its port.
	u, err := url.Parse(other.URL)
	if err != nil {
		t.Fatal(err)
	}
	withHost := newClient(t, d, own.URL, nil, config.Egress{}, u.Hostname())
	resp, err := withHost.Fetch(ctx, http.MethodGet, other.URL+"/x.whl", nil)
	if err != nil {
		t.Fatalf("a file_host must be reached: %v", err)
	}
	resp.Body.Close()
	if seen.Load() != 1 {
		t.Errorf("%d requests reached the file host", seen.Load())
	}
}

// The watchdog times the upstream, never the consumer: a client of a
// pass-through that stalls must not fail a body, nor open the breaker.
func TestASlowConsumerIsNotAnUpstreamFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "200000")
		w.Write(make([]byte, 200000)) // every byte is available at once
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	c.idle = 50 * time.Millisecond
	var wg sync.WaitGroup
	errs := make(chan error, breakerThreshold+1)
	for i := 0; i < breakerThreshold+1; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/f", nil)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			if _, err := io.ReadFull(resp.Body, make([]byte, 1000)); err != nil {
				errs <- err
				return
			}
			time.Sleep(4 * c.idle) // the client stalls, the upstream does not
			if _, err := io.ReadAll(resp.Body); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("a stalled consumer failed its body: %v", err)
	}
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 {
		t.Errorf("breaker open=%v, %d upstream errors", c.BreakerOpen(), d.tallies.Snapshot()["pypi"].UpstreamErrors)
	}
}

// One request, one failure: a 5xx is reported when it arrives, and its body
// breaking afterwards must not report it again.
func TestA5xxWhoseBodyBreaksIsOneFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "half of an error page")
		w.(http.Flusher).Flush()
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := d.tallies.Snapshot()["pypi"].UpstreamErrors; got != 1 {
		t.Errorf("%d failures for one request", got)
	}
	if got := d.m.Requests.Value("pypi", "up", "5xx"); got != 1 {
		t.Errorf("%d requests counted", got)
	}
}

// A deadline that passed is how a request that took too long shows: it is a
// failure of the upstream, unlike a caller who cancelled.
func TestADeadlineThatPassesIsAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := c.Fetch(cctx, http.MethodGet, srv.URL+"/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if d.m.Requests.Value("pypi", "up", "error") != 1 || d.tallies.Snapshot()["pypi"].UpstreamErrors != 1 {
		t.Error("a deadline that passed must be counted as a failure")
	}
}

// A caller who cancelled is not counted at all.
func TestACancelledCallerIsNotCounted(t *testing.T) {
	arrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-r.Context().Done()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.Fetch(cctx, http.MethodGet, srv.URL+"/x", nil)
		done <- err
	}()
	<-arrived
	cancel()
	if err := <-done; err == nil {
		t.Fatal("want an error")
	}
	if d.m.Requests.Value("pypi", "up", "error") != 0 || d.tallies.Snapshot()["pypi"].UpstreamRequests != 0 {
		t.Error("a caller who cancelled must not be counted at all")
	}
}

// testClock is a time source the test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// The dashboard reads the last error; the event ring gets at most one line
// per upstream per minute, whatever the rate of failures.
func TestFailuresAreRememberedAndAnnouncedOnce(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	d, clk := newDeps(), &testClock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}
	o := d.options()
	o.Now = clk.now
	c, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/", MaxDownloads: 4}, config.Egress{}, o)
	if err != nil {
		t.Fatal(err)
	}
	if msg, at := c.LastError(); msg != "" || !at.IsZero() {
		t.Errorf("a fresh client has no last error: %q %v", msg, at)
	}
	for i := 0; i < 3; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	msg, at := c.LastError()
	if !strings.Contains(msg, "502") || !at.Equal(clk.now()) {
		t.Errorf("last error %q at %v", msg, at)
	}
	if ev := d.events.Recent(); len(ev) != 1 || ev[0].Level != "warn" || ev[0].Upstream != "up" {
		t.Fatalf("three failures in a minute make one event: %+v", ev)
	}
	clk.advance(2 * time.Minute)
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if ev := d.events.Recent(); len(ev) != 2 {
		t.Errorf("a minute later the upstream is announced again: %+v", ev)
	}

	// The dashboard and the event ring are read by anyone: a request that
	// failed on a pre-signed URL must not show its signature. The URL that
	// fails here is the one a redirect led to.
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone := "http://" + dead.Addr().String()
	dead.Close() // nothing listens there any more
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, gone+"/blob/abc?X-Amz-Signature=SECRETSIG#frag", http.StatusFound)
	}))
	defer front.Close()
	d2, clk2 := newDeps(), &testClock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}
	o2 := d2.options()
	o2.Now = clk2.now
	c2, err := New("pypi", &config.Upstream{Name: "up", URL: front.URL + "/", FileHosts: []string{"127.0.0.1"}, MaxDownloads: 4}, config.Egress{}, o2)
	if err != nil {
		t.Fatal(err)
	}
	_, ferr := c2.Fetch(ctx, http.MethodGet, front.URL+"/files/private.whl", nil)
	if ferr == nil {
		t.Fatal("want an error")
	}
	failure, _ := c2.LastError()
	where := []string{"the error", ferr.Error(), "LastError", failure}
	for _, ev := range d2.events.Recent() {
		where = append(where, "an event", ev.Message)
	}
	for i := 0; i+1 < len(where); i += 2 {
		if strings.Contains(where[i+1], "SECRETSIG") || strings.Contains(where[i+1], "frag") {
			t.Errorf("%s carries the query of the failing URL: %s", where[i], where[i+1])
		}
		if !strings.Contains(where[i+1], "/blob/abc") {
			t.Errorf("%s should still say which path failed: %s", where[i], where[i+1])
		}
	}
}

// The series exists before anything happened, so that a dashboard draws the
// upstream from the start.
func TestTheBreakerGaugeExistsFromTheStart(t *testing.T) {
	d := newDeps()
	newClient(t, d, "http://nexus.corp.example", nil, config.Egress{})
	var b strings.Builder
	d.reg.WriteText(&b)
	if !strings.Contains(b.String(), `kissmirror_upstream_breaker_open{repo="pypi",upstream="up"} 0`) {
		t.Errorf("metrics:\n%s", b.String())
	}
}

// One debug line per request, with neither the query nor a header.
func TestTheLoggerSeesOneLinePerRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer srv.Close()
	var log strings.Builder
	o := newDeps().options()
	o.Logger = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/", MaxDownloads: 4}, config.Egress{}, o)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/simple/x/?token=s3cret", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	line := log.String()
	if strings.Count(line, "upstream request") != 1 || !strings.Contains(line, "method=GET") || !strings.Contains(line, "status=200") {
		t.Errorf("log: %s", line)
	}
	if strings.Contains(line, "s3cret") || strings.Contains(line, "kissmirror/") {
		t.Errorf("neither the query nor a header may be logged: %s", line)
	}
}

func TestBearerToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r.Header.Get("Authorization") }))
	defer srv.Close()
	auth := loadAuth(t, "{ token_env: TOK }", map[string]string{"TOK": "tok-123"})
	c := newClient(t, newDeps(), srv.URL, auth, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodHead, srv.URL+"/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got != "Bearer tok-123" {
		t.Fatalf("Authorization = %q", got)
	}
}

// Go keeps the Authorization header on a redirect into a sub-domain of the
// host that was asked, so the upstream's password would reach a storage host
// that merely shares its domain. Both hops go through a proxy, so that no
// name has to resolve; the upstream is plain http, so that only the host rule
// can be what drops the credentials.
func TestCredentialsDoNotFollowARedirectToASubdomain(t *testing.T) {
	var mu sync.Mutex
	var seen []http.Header
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		first := len(seen) == 1
		mu.Unlock()
		if first {
			http.Redirect(w, r, "http://cdn.nexus.corp.example/blob", http.StatusFound)
			return
		}
		io.WriteString(w, "bytes")
	}))
	defer proxy.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), "http://nexus.corp.example", auth, config.Egress{Proxy: proxy.URL})
	resp, err := c.Fetch(ctx, http.MethodGet, "http://nexus.corp.example/simple/x/", nil)
	if err != nil || body(t, resp) != "bytes" {
		t.Fatalf("the redirect must be followed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 {
		t.Fatalf("%d requests went out", len(seen))
	}
	if user, pass, ok := (&http.Request{Header: seen[0]}).BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("the upstream's own host must get the credentials: %v", seen[0])
	}
	if got := seen[1].Get("Authorization"); got != "" {
		t.Errorf("the credentials followed a redirect into a sub-domain: %q", got)
	}
}

func TestRedirectToAnotherHostDropsTheCredentials(t *testing.T) {
	var storage http.Header
	storageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		storage = r.Header.Clone()
		io.WriteString(w, "bytes")
	}))
	defer storageSrv.Close()
	// Same server, reached under another host name: Go compares host names.
	elsewhere := strings.Replace(storageSrv.URL, "127.0.0.1", "localhost", 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere+"/signed", http.StatusFound)
	}))
	defer front.Close()

	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), front.URL, auth, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, front.URL+"/release.tar.gz", nil)
	if err != nil || body(t, resp) != "bytes" {
		t.Fatalf("the redirect must be followed: %v", err)
	}
	if storage.Get("Authorization") != "" {
		t.Fatalf("credentials followed the redirect: %v", storage)
	}
}

func TestCountsAndClasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			io.WriteString(w, "12345")
		case "/304":
			w.WriteHeader(http.StatusNotModified)
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/403":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for _, path := range []string{"/ok", "/304", "/gone", "/403", "/500"} {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		body(t, resp)
	}
	for class, want := range map[string]uint64{"2xx": 1, "304": 1, "404": 1, "4xx": 1, "5xx": 1, "error": 0} {
		if got := d.m.Requests.Value("pypi", "up", class); got != want {
			t.Errorf("code_class %s = %d, want %d", class, got, want)
		}
	}
	if got := d.m.Bytes.Value("pypi", "up"); got != 5 {
		t.Errorf("bytes = %d", got)
	}
	want := metrics.Counts{UpstreamRequests: 5, UpstreamErrors: 1, BytesFetched: 5}
	if got := d.tallies.Snapshot()["pypi"]; got != want {
		t.Errorf("tallies = %+v", got)
	}
}

func TestBreakerShortCircuits(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if _, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("got %v, want ErrBreakerOpen", err)
	}
	if hits.Load() != breakerThreshold {
		t.Errorf("an open breaker must not touch the network: %d hits", hits.Load())
	}
	if !c.BreakerOpen() || d.m.BreakerOpen.Value("pypi", "up") != 1 {
		t.Error("the gauge must say open")
	}
	// One line for the failures, one for the breaker.
	if ev := d.events.Recent(); len(ev) != 2 || ev[0].Level != "warn" || ev[0].Upstream != "up" ||
		!strings.Contains(ev[0].Message, "circuit breaker opened") {
		t.Errorf("events: %+v", ev)
	}
}

// breakerRig is a client on a test clock, over a server that answers 502 on
// /fail and whatever the test scripts on /probe.
func breakerRig(t *testing.T, probe http.HandlerFunc) (*Client, *testClock, string) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	mux.HandleFunc("/probe", probe)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	d, clk := newDeps(), &testClock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}
	o := d.options()
	o.Now = clk.now
	c, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/", MaxDownloads: 4}, config.Egress{}, o)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < breakerThreshold; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/fail", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if !c.BreakerOpen() {
		t.Fatal("five 5xx must open the breaker")
	}
	return c, clk, srv.URL
}

// The probe's headers close the breaker: the requests behind it do not wait
// for the end of what can be a long download. Its body still owes the one
// report of the request, and a body that breaks reopens the breaker.
func TestAProbesHeadersUnblockTheOtherRequests(t *testing.T) {
	release := make(chan struct{})
	c, clk, base := breakerRig(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			panic(http.ErrAbortHandler) // the body breaks halfway
		case <-r.Context().Done(): // the client left: nothing keeps the server
		}
	})
	clk.advance(31 * time.Second)

	probe, err := c.Fetch(ctx, http.MethodGet, base+"/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Body.Close()
	if c.BreakerOpen() || c.Blocked() {
		t.Fatal("the probe answered: the breaker closes at its headers, not at the end of its body")
	}
	// A second request goes through while the probe's body is still in flight.
	// Its own body is left open on purpose: it owes a report too, and that
	// report must not be what the probe's failure below is judged on.
	second, err := c.Fetch(ctx, http.MethodGet, base+"/probe", nil)
	if err != nil {
		t.Fatalf("a request behind an answering probe: %v", err)
	}
	defer second.Body.Close()

	close(release)
	if _, err := io.ReadAll(probe.Body); err == nil {
		t.Fatal("the probe's body must break")
	}
	if !c.BreakerOpen() {
		t.Error("a probe whose body fails must reopen the breaker")
	}
}

// A probe whose body ends well clears the failure count: it takes five fresh
// failures to open the breaker again.
func TestAProbeThatEndsWellClearsTheFailures(t *testing.T) {
	c, clk, base := breakerRig(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "the object")
	})
	clk.advance(31 * time.Second)
	resp, err := c.Fetch(ctx, http.MethodGet, base+"/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	if b := body(t, resp); b != "the object" {
		t.Fatalf("the probe read %q", b)
	}
	if c.BreakerOpen() {
		t.Fatal("a probe that answered and ended must leave the breaker closed")
	}
	for i := 0; i < breakerThreshold-1; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, base+"/fail", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if c.BreakerOpen() {
		t.Error("four failures after a probe that succeeded must not open the breaker")
	}
	resp, err = c.Fetch(ctx, http.MethodGet, base+"/fail", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !c.BreakerOpen() {
		t.Error("the fifth failure must open the breaker again")
	}
}

func TestTransportErrorIsAFailure(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens there any more
	d := newDeps()
	c := newClient(t, d, url, nil, config.Egress{})
	if _, err := c.Fetch(ctx, http.MethodGet, url+"/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if d.m.Requests.Value("pypi", "up", "error") != 1 || d.tallies.Snapshot()["pypi"].UpstreamErrors != 1 {
		t.Error("a transport error must be counted as an error")
	}
}

func TestIdleBodyFails(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "some bytes")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	c.idle = 100 * time.Millisecond
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	if err == nil || !strings.Contains(err.Error(), "no byte for") {
		t.Fatalf("got %v, want an idle timeout", err)
	}
	if d.tallies.Snapshot()["pypi"].UpstreamErrors != 1 {
		t.Error("an idle body must be counted as an upstream error")
	}
}

// stalling answers 200, sends a few bytes and then says nothing: the upstream
// the 60 s watchdog exists for. Its answer is a 2xx, its body a failure.
func stalling(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "some bytes")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	return srv
}

// An upstream that answers 200 and then stalls must open the breaker: the
// answer is only half known at its headers, so nothing is reported there and
// the body reports the one outcome of the request.
func TestIdleBodiesOpenTheBreaker(t *testing.T) {
	srv := stalling(t)
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	c.idle = 50 * time.Millisecond
	for i := 0; i < breakerThreshold; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if _, err := io.ReadAll(resp.Body); err == nil {
			t.Fatalf("request %d: want an idle timeout", i)
		}
		resp.Body.Close()
	}
	if !c.BreakerOpen() {
		t.Fatal("bodies that keep going idle must open the breaker")
	}
	if _, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("got %v, want ErrBreakerOpen", err)
	}
	// The answer was a 200: that is the class it is counted under, and
	// UpstreamErrors is what says the request failed all the same.
	if got := d.m.Requests.Value("pypi", "up", "2xx"); got != breakerThreshold {
		t.Errorf("code_class 2xx = %d, want %d", got, breakerThreshold)
	}
	if got := d.tallies.Snapshot()["pypi"].UpstreamErrors; got != breakerThreshold {
		t.Errorf("UpstreamErrors = %d, want %d", got, breakerThreshold)
	}
}

// A caller that stops reading says nothing against the upstream: closing a
// body before its end is the success of a request that was answered.
func TestABodyClosedBeforeItsEndIsASuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/big" {
			w.Header().Set("Content-Length", "100000")
			w.Write(make([]byte, 100000))
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold-1; i++ {
		resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/502", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// The run of failures was broken, so a fifth one does not open anything.
	resp, err = c.Fetch(ctx, http.MethodGet, srv.URL+"/502", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if c.BreakerOpen() {
		t.Error("a body closed before its end must reset the failure count")
	}
	if got := d.tallies.Snapshot()["pypi"].UpstreamErrors; got != breakerThreshold {
		t.Errorf("UpstreamErrors = %d, want %d", got, breakerThreshold)
	}
}

// handRead is a body whose reads the test releases one at a time, so that a
// Close can be made to land exactly while a Read is doing its bookkeeping.
type handRead struct {
	release chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (h *handRead) Read(p []byte) (int, error) {
	select {
	case <-h.release:
		p[0] = 'x'
		return 1, nil
	case <-h.closed:
		return 0, errors.New("read on a closed body")
	}
}

func (h *handRead) Close() error {
	h.once.Do(func() { close(h.closed) })
	return nil
}

// The wrapper's state is written by Read and by Close, which run at the same
// time whenever a download is aborted from another goroutine. Under -race
// this says that they do not write it at once; it is also what says that
// bytes are not counted twice.
func TestAConcurrentCloseDoesNotRaceWithARead(t *testing.T) {
	d := newDeps()
	c := newClient(t, d, "http://nexus.corp.example", nil, config.Egress{})
	for i := 0; i < 50; i++ {
		h := &handRead{release: make(chan struct{}), closed: make(chan struct{})}
		cctx, cancel := context.WithCancel(ctx)
		b := c.watch(cctx, h, cancel, false)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			close(h.release) // every read from here on returns its byte
			for {
				if _, err := b.Read(make([]byte, 1)); err != nil {
					return
				}
			}
		}()
		go func() {
			defer wg.Done()
			b.Close()
		}()
		wg.Wait()
	}
	// One byte per read, and every read that returned one was counted once.
	if got := d.tallies.Snapshot()["pypi"].BytesFetched; got != int64(d.m.Bytes.Value("pypi", "up")) {
		t.Errorf("the tallies say %d bytes, the metrics %d", got, d.m.Bytes.Value("pypi", "up"))
	}
}

// http.Response.Body promises that Close unblocks a Read waiting in another
// goroutine, which is how a download is aborted.
func TestCloseFromAnotherGoroutineEndsABlockedRead(t *testing.T) {
	srv := stalling(t)
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/big", nil)
	if err != nil {
		t.Fatal(err)
	}
	// The bytes that came; the read that follows waits for a byte that never
	// arrives, well inside the idle timeout, which is the default 60 s here.
	if _, err := io.ReadFull(resp.Body, make([]byte, len("some bytes"))); err != nil {
		t.Fatal(err)
	}
	blocked := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		blocked <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := resp.Body.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	select {
	case err := <-blocked:
		if err == nil {
			t.Error("a read of a closed body must fail")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not unblock the read")
	}
	if got := d.tallies.Snapshot()["pypi"].BytesFetched; got != int64(len("some bytes")) {
		t.Errorf("BytesFetched = %d, want %d", got, len("some bytes"))
	}
}

func TestACallerWhoGivesUpIsNotAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "some bytes")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold+1; i++ {
		cctx, cancel := context.WithCancel(ctx)
		resp, err := c.Fetch(cctx, http.MethodGet, srv.URL+"/big", nil)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 {
		t.Fatal("callers who give up must not open the breaker")
	}
}

func TestProxyAndNoProxy(t *testing.T) {
	var proxied []string
	var proxyAuth string
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = append(proxied, r.URL.String())
		proxyAuth = r.Header.Get("Proxy-Authorization")
		io.WriteString(w, "via proxy")
	}))
	defer proxy.Close()
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "direct") }))
	defer direct.Close()

	path := filepath.Join(t.TempDir(), "k.yaml")
	if err := os.WriteFile(path, []byte("data: /d\negress: { proxy: \""+proxy.URL+"\", proxy_auth: { username: svc, password_env: PP }, no_proxy: [\"127.0.0.1\"] }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path, Getenv: func(string) (string, bool) { return "hunter2", true }})
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, newDeps(), "http://pypi.invalid", nil, cfg.Egress, "127.0.0.1")

	resp, err := c.Fetch(ctx, http.MethodGet, "http://pypi.invalid/simple/x/", nil)
	if err != nil || body(t, resp) != "via proxy" {
		t.Fatalf("the request must go through the proxy: %v", err)
	}
	if len(proxied) != 1 || proxied[0] != "http://pypi.invalid/simple/x/" || !strings.HasPrefix(proxyAuth, "Basic ") {
		t.Errorf("proxied %v, Proxy-Authorization %q", proxied, proxyAuth)
	}
	resp, err = c.Fetch(ctx, http.MethodGet, direct.URL+"/x", nil)
	if err != nil || body(t, resp) != "direct" {
		t.Fatalf("a no_proxy host must be reached directly: %v", err)
	}
}

func TestBypassProxy(t *testing.T) {
	list := []string{"nexus.corp.example", ".internal.example", " Example.ORG "}
	for host, want := range map[string]bool{
		"nexus.corp.example": true, "a.nexus.corp.example": true, "corp.example": false,
		"x.internal.example": true, "internal.example": false,
		"example.org": true, "pypi.org": false,
	} {
		if got := bypassProxy(list, host); got != want {
			t.Errorf("bypassProxy(%q) = %v, want %v", host, got, want)
		}
	}
	if !bypassProxy([]string{"*"}, "anything") || bypassProxy(nil, "anything") {
		t.Error("star and empty list")
	}
}

func TestCAFile(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "tls") }))
	defer srv.Close()

	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	if _, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil); err == nil {
		t.Fatal("an unknown authority must be refused")
	}

	ca := filepath.Join(t.TempDir(), "ca.pem")
	der := srv.Certificate().Raw
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	c = newClient(t, newDeps(), srv.URL, nil, config.Egress{CAFile: ca})
	resp, err := c.Fetch(ctx, http.MethodGet, srv.URL+"/x", nil)
	if err != nil || body(t, resp) != "tls" {
		t.Fatalf("the private authority of ca_file must be trusted: %v", err)
	}

	if _, err := New("pypi", &config.Upstream{Name: "up", URL: srv.URL + "/"}, config.Egress{CAFile: filepath.Join(t.TempDir(), "absent.pem")}, Options{}); err == nil {
		t.Error("a missing ca_file must fail New")
	}
}

// N1, the same leak by another door: the upstream itself redirects to plain
// http on its own host name, which Go would follow with the credentials
// because it compares host names only.
func TestCredentialsDoNotFollowARedirectToPlainHTTP(t *testing.T) {
	var plain http.Header
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		plain = r.Header.Clone()
		io.WriteString(w, "bytes")
	}))
	defer plainSrv.Close()
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plainSrv.URL+"/simple/x/", http.StatusMovedPermanently)
	}))
	defer tlsSrv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), tlsSrv.URL, auth, config.Egress{CAFile: ca}, "127.0.0.1")
	resp, err := c.Fetch(ctx, http.MethodGet, tlsSrv.URL+"/simple/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := body(t, resp); got != "bytes" {
		t.Fatalf("the redirect must still be followed: %q", got)
	}
	if plain.Get("Authorization") != "" {
		t.Errorf("the credentials followed an https -> http redirect: %q", plain.Get("Authorization"))
	}
}

// An upstream configured as plain http that redirects to https keeps its
// credentials: the rule is a downgrade rule, not a scheme rule.
func TestCredentialsFollowAnUpgradeToHTTPS(t *testing.T) {
	var seen http.Header
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Clone()
		io.WriteString(w, "bytes")
	}))
	defer tlsSrv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, tlsSrv.URL+"/simple/x/", http.StatusMovedPermanently)
	}))
	defer front.Close()
	auth := loadAuth(t, "{ username: ci, password_env: PW }", map[string]string{"PW": "s3cret"})
	c := newClient(t, newDeps(), front.URL, auth, config.Egress{CAFile: ca}, "127.0.0.1")
	resp, err := c.Fetch(ctx, http.MethodGet, front.URL+"/simple/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	body(t, resp)
	if user, pass, ok := (&http.Request{Header: seen}).BasicAuth(); !ok || user != "ci" || pass != "s3cret" {
		t.Errorf("an upgrade to https must keep the credentials: %v", seen)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/upstream/`
Expected: FAIL to build with `undefined: New`, `undefined: Options` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/upstream/client.go`:

```go
package upstream

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Timeouts of spec §7.1. There is no overall limit on a body: a body only
// fails when no byte arrives for idleTimeout.
const (
	connectTimeout = 10 * time.Second
	tlsTimeout     = 10 * time.Second
	headerTimeout  = 30 * time.Second
	idleTimeout    = 60 * time.Second
)

// failureEventEvery bounds how often the failures of one upstream reach the
// event ring: an upstream that is down must not push everything else out of
// the dashboard (spec §11.3).
const failureEventEvery = time.Minute

// countBytes is how many bytes a body accumulates before they reach the
// counters. Counting every read of a 32 KiB buffer costs more than it says.
const countBytes = 1 << 20

// ErrBreakerOpen is returned without touching the network while the
// upstream's breaker is open.
var ErrBreakerOpen = errors.New("upstream: the circuit breaker is open")

// Metrics are the metric families of the upstream clients (spec §11.4). One
// set serves every client of the process.
type Metrics struct {
	Requests    *metrics.Counter
	Duration    *metrics.Histogram
	Bytes       *metrics.Counter
	BreakerOpen *metrics.Gauge
}

// NewMetrics registers the families.
func NewMetrics(r *metrics.Registry) *Metrics {
	return &Metrics{
		Requests:    r.Counter("kissmirror_upstream_requests_total", "Requests sent to upstreams, by class of answer.", "repo", "upstream", "code_class"),
		Duration:    r.Histogram("kissmirror_upstream_request_duration_seconds", "Time to the response headers of upstream requests.", metrics.DurationBuckets, "repo", "upstream"),
		Bytes:       r.Counter("kissmirror_upstream_bytes_total", "Body bytes received from upstreams.", "repo", "upstream"),
		BreakerOpen: r.Gauge("kissmirror_upstream_breaker_open", "1 while the circuit breaker of an upstream is open.", "repo", "upstream"),
	}
}

// Options are what a Client shares with the rest of the process. Every
// field can be left zero.
type Options struct {
	Metrics *Metrics
	Tallies *metrics.Tallies
	Events  *metrics.Events
	Logger  *slog.Logger // one debug line per upstream request; nil for none
	Now     func() time.Time
}

// Client talks to one upstream of one repo.
type Client struct {
	Repo     string
	Upstream *config.Upstream

	base    *url.URL
	http    *http.Client
	breaker *Breaker
	o       Options
	idle    time.Duration
	sleep   func(context.Context, time.Duration) error

	errMu     sync.Mutex
	lastErr   string
	lastErrAt time.Time
	lastEvent time.Time // when the last failure was announced
}

// New builds the client of an upstream (spec §7.1).
func New(repo string, up *config.Upstream, egress config.Egress, o Options) (*Client, error) {
	base, err := url.Parse(up.URL)
	if err != nil {
		return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
	}
	proxy, err := proxyFunc(egress)
	if err != nil {
		return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	tr := &http.Transport{
		Proxy:                 proxy,
		DialContext:           (&net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   tlsTimeout,
		ResponseHeaderTimeout: headerTimeout,
		MaxIdleConnsPerHost:   up.MaxDownloads,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	if egress.CAFile != "" {
		pool, err := caPool(egress.CAFile)
		if err != nil {
			return nil, fmt.Errorf("upstream %s/%s: %w", repo, up.Name, err)
		}
		tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	}
	c := &Client{
		Repo: repo, Upstream: up, base: base, o: o, idle: idleTimeout, sleep: sleepCtx,
		// The zero CheckRedirect follows up to 10 redirects, and drops the
		// Authorization header when a redirect leaves the host, so that
		// credentials never reach a storage back end.
		http: &http.Client{Transport: tr},
	}
	c.http.CheckRedirect = c.checkRedirect
	c.breaker = NewBreaker(o.Now, c.breakerChanged)
	if o.Metrics != nil {
		// The series exists from the start, so that a dashboard does not have
		// to wait for the first failure to draw the upstream.
		o.Metrics.BreakerOpen.Set(0, repo, up.Name)
	}
	return c, nil
}

// checkRedirect keeps Go's limit of ten redirects and holds the credentials
// to the upstream's own host name and scheme. Go is not strict enough on
// either count: it keeps the Authorization header for any sub-domain of the
// host that was asked, so a redirect to a storage host under the same domain
// would carry the upstream's password, and it decides from the host name
// alone, so a redirect to plain http on the same name would send it in clear.
// The scheme half is deliberately downgrade-only — an upstream configured as
// http:// that redirects to https keeps working — and the host is compared
// without its port, so a redirect between two ports of one name keeps them.
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	if !strings.EqualFold(req.URL.Hostname(), c.base.Hostname()) ||
		(c.base.Scheme == "https" && req.URL.Scheme != "https") {
		req.Header.Del("Authorization")
	}
	return nil
}

// caPool returns the system roots plus the certificates of the bundle.
func caPool(path string) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("egress.ca_file: %w", err)
	}
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("egress.ca_file: %s holds no PEM certificate", path)
	}
	return pool, nil
}

// proxyFunc returns the proxy selection of spec §7.1: egress.proxy with its
// no_proxy list when set, else the environment.
func proxyFunc(e config.Egress) (func(*http.Request) (*url.URL, error), error) {
	if e.Proxy == "" {
		return http.ProxyFromEnvironment, nil
	}
	u, err := url.Parse(e.Proxy)
	if err != nil {
		return nil, errors.New("egress.proxy: not a URL")
	}
	if e.ProxyAuth != nil {
		u.User = url.UserPassword(e.ProxyAuth.Username, e.ProxyAuth.Password())
	}
	return func(r *http.Request) (*url.URL, error) {
		if bypassProxy(e.NoProxy, r.URL.Hostname()) {
			return nil, nil
		}
		return u, nil
	}, nil
}

// bypassProxy reports whether host matches an entry of no_proxy: "*", the
// host itself, or a domain it belongs to ("corp.example" and ".corp.example"
// both match "nexus.corp.example").
func bypassProxy(noProxy []string, host string) bool {
	host = strings.ToLower(host)
	for _, entry := range noProxy {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "*" || entry == host {
			return true
		}
		if entry != "" && strings.HasSuffix(host, "."+strings.TrimPrefix(entry, ".")) {
			return true
		}
	}
	return false
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) now() time.Time { return c.o.Now() }

func (c *Client) breakerChanged(open bool) {
	v, level, msg := 0.0, "info", "the upstream answers again, circuit breaker closed"
	if open {
		v, level, msg = 1, "warn", "the upstream keeps failing, circuit breaker opened for 30 s"
	}
	if c.o.Metrics != nil {
		c.o.Metrics.BreakerOpen.Set(v, c.Repo, c.Upstream.Name)
	}
	if c.o.Events != nil {
		c.o.Events.Add(metrics.Event{Level: level, Repo: c.Repo, Upstream: c.Upstream.Name, Message: msg})
	}
}

// BreakerOpen reports whether the breaker is open, for the dashboard. The
// engine does not ask first: Fetch and Page return ErrBreakerOpen without
// touching the network, which it treats as any upstream error (spec §6.3
// step 3).
func (c *Client) BreakerOpen() bool { return c.breaker.Open() }

// Blocked reports whether a request would be refused right now, without
// taking the breaker's probe: the engine asks before it queues for a download
// slot, so that an outage is answered from the store at once.
func (c *Client) Blocked() bool { return c.breaker.Blocked() }

// CloseIdle closes the connections this client keeps open for reuse. It is
// called when whatever owns the client shuts down: a request in flight is not
// touched, and a later request opens a connection again.
func (c *Client) CloseIdle() { c.http.CloseIdleConnections() }

// LastError returns the last failure of this upstream and when it happened,
// for the dashboard. It is empty while the upstream has not failed.
func (c *Client) LastError() (msg string, at time.Time) {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.lastErr, c.lastErrAt
}

// Fetch sends one GET or HEAD, without retry, asking for the bytes as they
// are stored upstream (Accept-Encoding: identity): it serves fills and
// pass-through. The caller must close the body, which is what ends the
// request for the breaker (see watch). Cancelling ctx aborts the body.
func (c *Client) Fetch(ctx context.Context, method, rawurl string, header http.Header) (*http.Response, error) {
	// An upstream is read, never written: anything else is a bug of the
	// caller, and nothing is sent.
	if method != http.MethodGet && method != http.MethodHead {
		return nil, fmt.Errorf("upstream %s/%s: %s is not a method an upstream is asked", c.Repo, c.Upstream.Name, method)
	}
	return c.do(ctx, method, rawurl, header, true)
}

// redactURL returns a URL without its query string, its fragment or a
// password in its userinfo, for an error, an event or a log line: the URLs
// that reach the client come from upstream pages and can carry a signature or
// a token. A URL that does not parse is cut before its first "?" or "#",
// which is all that can be said about it safely.
func redactURL(rawurl string) string {
	if u, err := url.Parse(rawurl); err == nil {
		u.RawQuery, u.Fragment = "", ""
		return u.Redacted()
	}
	if i := strings.IndexAny(rawurl, "?#"); i >= 0 {
		return rawurl[:i]
	}
	return rawurl
}

// checkURL refuses a URL whose host is neither the upstream's own nor one of
// its file_hosts: a page that names a host of its choosing must not make
// KissMirror fetch from it (spec §8.4). Redirects are still followed, and
// drop the credentials when they leave the host. A refused URL is named
// without its query, exactly as a transport error is: these errors reach the
// log, the events and the dashboard.
func (c *Client) checkURL(rawurl string) error {
	u, err := url.Parse(rawurl)
	if err != nil {
		// The *url.Error of the parser repeats the raw URL, query and all.
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		return fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
	}
	// A URL that is not http is refused here rather than by the transport,
	// whose "unsupported protocol scheme" would be counted as a failure of the
	// upstream and would end up opening the breaker.
	if u.Scheme != "http" && u.Scheme != "https" {
		clean := *u
		clean.RawQuery, clean.Fragment = "", ""
		return fmt.Errorf("upstream %s/%s: %q is not an http URL", c.Repo, c.Upstream.Name, clean.Redacted())
	}
	if strings.EqualFold(u.Host, c.base.Host) {
		return nil
	}
	for _, h := range c.Upstream.FileHosts {
		if strings.EqualFold(u.Hostname(), h) {
			return nil
		}
	}
	return fmt.Errorf("upstream %s/%s: %s is neither the upstream's host nor one of its file_hosts", c.Repo, c.Upstream.Name, u.Host)
}

// do sends one request through the breaker, counts it, and wraps the body
// so that it is counted and fails when it stays idle.
func (c *Client) do(ctx context.Context, method, rawurl string, header http.Header, identity bool) (*http.Response, error) {
	if err := c.checkURL(rawurl); err != nil {
		return nil, err
	}
	allowed, probe := c.breaker.Allow()
	if !allowed {
		return nil, ErrBreakerOpen
	}
	caller := ctx
	ctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, method, rawurl, nil)
	if err != nil {
		cancel()
		c.breaker.Report(Abandoned)
		return nil, fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
	}
	for k, v := range header {
		req.Header[k] = append([]string(nil), v...)
	}
	req.Header.Set("User-Agent", "kissmirror/"+buildinfo.Version)
	if identity {
		req.Header.Set("Accept-Encoding", "identity")
	}
	// Credentials go to the upstream's own scheme and host only: a file URL
	// on another host (files.pythonhosted.org) must never see them, and
	// neither must the same host over plain http, which a page behind a
	// reverse proxy can well list. The host is compared the way checkURL
	// compares it, so that the two rules agree. Out of scope, a caller's own
	// Authorization goes too: the rule belongs to the client, not to its
	// caller, and a copied header would carry credentials just as far.
	if req.URL.Scheme != c.base.Scheme || !strings.EqualFold(req.URL.Host, c.base.Host) {
		req.Header.Del("Authorization")
	} else if a := c.Upstream.Auth; a != nil {
		if a.Token() != "" {
			req.Header.Set("Authorization", "Bearer "+a.Token())
		} else {
			req.SetBasicAuth(a.Username, a.Password())
		}
	}

	start := time.Now()
	resp, err := c.http.Do(req)
	took := time.Since(start)
	if err != nil {
		cancel()
		// The URL inside a transport error keeps its query, which can be the
		// signature of a pre-signed storage URL a redirect led to: it must
		// reach neither the events, nor the dashboard, nor the logs.
		var ue *url.Error
		if errors.As(err, &ue) {
			ue.URL = redactURL(ue.URL)
		}
		err = fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
		c.trace(method, req.URL, 0, err, took)
		// A caller who gave up says nothing about the upstream and is not
		// counted at all: neither in requests_total, nor in the duration
		// histogram, which his patience would otherwise stretch. A deadline
		// that passed is a failure like any other: it is how a request that
		// took too long shows.
		if errors.Is(caller.Err(), context.Canceled) {
			c.breaker.Report(Abandoned)
			return nil, err
		}
		c.observe(took)
		c.count("error", true, err)
		c.breaker.Report(Failure)
		return nil, err
	}
	c.observe(took)
	c.trace(method, req.URL, resp.StatusCode, nil, took)
	// Exactly one report per allowed request. A 5xx is the upstream's own
	// verdict and is reported here, its body silent afterwards. Every other
	// answer is only half known at its headers — it can still break or go
	// idle — so nothing is reported here and the watched body reports once,
	// when it ends. The counters do not wait: a request whose body then fails
	// stays in requests_total under the class of the answer it gave, and
	// UpstreamErrors is what says it failed.
	//
	// The probe of an open breaker is the exception, and it is not a report:
	// an upstream that answers is reachable again, so the breaker closes at
	// these headers instead of at the end of what can be a long download,
	// during which every other request would be refused. The one report the
	// probe owes still follows, from its body.
	if resp.StatusCode >= 500 {
		c.count("5xx", true, fmt.Errorf("upstream %s/%s: answered %d for %s", c.Repo, c.Upstream.Name, resp.StatusCode, req.URL.Path))
		c.breaker.Report(Failure)
	} else {
		c.count(codeClass(resp.StatusCode), false, nil)
		if probe {
			c.breaker.Probed()
		}
	}
	resp.Body = c.watch(caller, resp.Body, cancel, resp.StatusCode >= 500)
	return resp, nil
}

// observe records the time to the response headers.
func (c *Client) observe(took time.Duration) {
	if c.o.Metrics != nil {
		c.o.Metrics.Duration.Observe(took.Seconds(), c.Repo, c.Upstream.Name)
	}
}

// trace writes one debug line per upstream request. The query is dropped,
// because it can carry a signature or a token, and no header is ever logged.
func (c *Client) trace(method string, u *url.URL, status int, err error, took time.Duration) {
	if c.o.Logger == nil {
		return
	}
	clean := *u
	clean.RawQuery, clean.Fragment = "", ""
	args := []any{"repo", c.Repo, "upstream", c.Upstream.Name, "method", method, "url", clean.Redacted(), "duration", took}
	if err != nil {
		args = append(args, "err", err)
	} else {
		args = append(args, "status", status)
	}
	c.o.Logger.Debug("upstream request", args...)
}

// codeClass is the code_class label of spec §11.4.
func codeClass(status int) string {
	switch {
	case status >= 200 && status < 300:
		return "2xx"
	case status == http.StatusNotModified:
		return "304"
	case status == http.StatusNotFound || status == http.StatusGone:
		return "404"
	case status >= 400 && status < 500:
		return "4xx"
	case status >= 500:
		return "5xx"
	}
	return "error"
}

// count records one request for the metrics and the tallies, and remembers
// and announces err, the failure of the request, or nil. It says nothing to
// the breaker: that report is made once per request, by do for a 5xx or a
// transport error and by the watched body for every other answer.
func (c *Client) count(class string, failed bool, err error) {
	if c.o.Metrics != nil {
		c.o.Metrics.Requests.Inc(c.Repo, c.Upstream.Name, class)
	}
	if c.o.Tallies != nil {
		delta := metrics.Counts{UpstreamRequests: 1}
		if failed {
			delta.UpstreamErrors = 1
		}
		c.o.Tallies.Add(c.Repo, delta)
	}
	if err != nil {
		c.failed(err)
	}
}

// failed remembers the last failure of the upstream for the dashboard and
// announces it, at most once a minute per upstream.
func (c *Client) failed(err error) {
	now := c.now()
	c.errMu.Lock()
	c.lastErr, c.lastErrAt = err.Error(), now
	say := c.lastEvent.IsZero() || now.Sub(c.lastEvent) >= failureEventEvery
	if say {
		c.lastEvent = now
	}
	c.errMu.Unlock()
	if say && c.o.Events != nil {
		c.o.Events.Add(metrics.Event{Level: "warn", Repo: c.Repo, Upstream: c.Upstream.Name, Message: err.Error()})
	}
}

// watch wraps a body: its bytes are counted, it fails when no byte arrives
// for the idle timeout (spec §7.1), and it carries the one report this
// request owes the breaker (spec §7.2, "every request that was allowed must
// end with one Report"). reported says that the report was already made, at
// header time, because the answer was a 5xx: such a body stays silent.
//
// Whichever comes first ends the request for the breaker: the first read
// error is a Failure — Abandoned when it is the caller's cancellation — the
// end of the body is a Success, and so is a Close before the end, because an
// upstream does nothing wrong when the caller stops reading. Nothing is
// reported twice.
//
// The caller must close the body, always, and the sooner the better: until it
// does, the request has not ended. After an outage that no longer holds the
// upstream back: the probe's headers close the breaker (Breaker.Probed), so
// the other requests go through while its body is still in flight, and the
// report that body owes only decides what comes next — a failure reopens the
// breaker, the end of the body clears the failure count.
func (c *Client) watch(caller context.Context, body io.ReadCloser, cancel context.CancelFunc, reported bool) io.ReadCloser {
	b := &watchedBody{rc: body, c: c, caller: caller, cancel: cancel, reported: reported}
	// The watchdog times the upstream, never the consumer: it is armed just
	// before a read blocks and stopped as soon as the read returns. It is
	// created with a delay no read will ever reach, and stopped at once.
	b.timer = time.AfterFunc(time.Hour, func() {
		b.timedOut.Store(true)
		cancel()
	})
	b.timer.Stop()
	return b
}

// watchedBody is safe for the Close from another goroutine that
// http.Response.Body promises, which is how a download is aborted: mu guards
// the counters and the report, and is never held across the blocking read.
type watchedBody struct {
	rc       io.ReadCloser
	c        *Client
	caller   context.Context
	cancel   context.CancelFunc
	timer    *time.Timer
	timedOut atomic.Bool

	mu       sync.Mutex
	pending  int64 // bytes read but not counted yet
	reported bool  // the breaker has had this request's one report
}

func (b *watchedBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.c.idle)
	n, err := b.rc.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF && b.timedOut.Load() {
		err = fmt.Errorf("upstream %s/%s: no byte for %s: %w", b.c.Repo, b.c.Upstream.Name, b.c.idle, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > 0 {
		b.pending += int64(n)
		if b.pending >= countBytes {
			b.flush()
		}
	}
	switch {
	case err == nil:
	case err == io.EOF:
		b.flush()
		b.report(Success, nil)
	default:
		b.flush()
		// A body that breaks is a failure of the upstream, unless it is the
		// caller who cancelled: he says nothing about it.
		if b.timedOut.Load() || !errors.Is(b.caller.Err(), context.Canceled) {
			b.report(Failure, err)
		} else {
			b.report(Abandoned, nil)
		}
	}
	return n, err
}

// report gives the breaker the single report this request owes it, and counts
// the failure it ended in, if any. It does nothing once the report was made.
// b.mu is held.
func (b *watchedBody) report(o Outcome, err error) {
	if b.reported {
		return
	}
	b.reported = true
	if o == Failure {
		if b.c.o.Tallies != nil {
			b.c.o.Tallies.Add(b.c.Repo, metrics.Counts{UpstreamErrors: 1})
		}
		if err != nil {
			b.c.failed(err)
		}
	}
	b.c.breaker.Report(o)
}

// flush moves the bytes read since the last flush to the counters: once per
// megabyte and at the end of the body, not on every read. b.mu is held.
func (b *watchedBody) flush() {
	if b.pending == 0 {
		return
	}
	if b.c.o.Metrics != nil {
		b.c.o.Metrics.Bytes.Add(uint64(b.pending), b.c.Repo, b.c.Upstream.Name)
	}
	if b.c.o.Tallies != nil {
		b.c.o.Tallies.Add(b.c.Repo, metrics.Counts{BytesFetched: b.pending})
	}
	b.pending = 0
}

// Close ends the request. A body closed before its end is a Success for the
// breaker: the upstream did nothing wrong. rc.Close runs outside mu, because
// it is what unblocks a Read that is waiting in another goroutine.
func (b *watchedBody) Close() error {
	b.timer.Stop()
	b.mu.Lock()
	b.flush()
	b.report(Success, nil)
	b.mu.Unlock()
	err := b.rc.Close()
	b.cancel()
	return err
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/upstream/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/upstream
git commit -m "feat(upstream): the client of one upstream: egress, scoped credentials, timeouts, watchdog, counting"
```

---

### Task 6: Upstream: page requests

A page is a small document that is parsed before it is served. It is requested with transparent gzip, read whole into memory (64 MiB at most), and retried twice, after 200 ms and 1 s, on transport errors and on 502, 503 and 504 (spec §7.1). An HTTP answer, whatever its status, is not an error; a transport failure, an open breaker or a caller who left is.

**Files:**
- Create: `internal/upstream/page.go`
- Test: `internal/upstream/page_test.go`

**Interfaces:**
- Consumes: `(*Client).do`, `c.sleep`, `Drain` (Task 5).
- Produces: `const MaxPage = 64 << 20`; `var ErrPageTooLarge`; `type PageResponse struct{ Status int; Header http.Header; Body []byte }` (`Body` for a 200 only); `(*Client).Page(ctx, rawurl string, header http.Header) (*PageResponse, error)`; `const DrainLimit`, `Drain(body io.Reader)` (read and discard up to 64 KiB before closing a body that was not read to its end, so that the connection is reused; the engine uses it in Tasks 12 and 13).

- [ ] **Step 1: Write the failing tests**

Create `internal/upstream/page_test.go`:

```go
package upstream

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
)

// noSleep records the waits between attempts instead of sleeping.
func noSleep(c *Client) *[]time.Duration {
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}
	return &waits
}

func TestPageDecodesGzip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			t.Errorf("pages are asked with transparent gzip: %v", r.Header)
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("ETag", `"v1"`)
		zw := gzip.NewWriter(w)
		io.WriteString(zw, `{"name":"requests"}`)
		zw.Close()
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	page, err := c.Page(ctx, srv.URL+"/simple/requests/", http.Header{"Accept": {"application/vnd.pypi.simple.v1+json"}})
	if err != nil || page.Status != 200 || string(page.Body) != `{"name":"requests"}` || page.Header.Get("ETag") != `"v1"` {
		t.Fatalf("page %+v, %v", page, err)
	}
}

func TestPageRetries(t *testing.T) {
	var hits atomic.Int32
	answers := []int{503, 502, 200}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := answers[min(int(hits.Add(1))-1, len(answers)-1)]
		w.WriteHeader(status)
		if status == 200 {
			io.WriteString(w, "page")
		}
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	waits := noSleep(c)
	page, err := c.Page(ctx, srv.URL+"/x", nil)
	if err != nil || page.Status != 200 || string(page.Body) != "page" {
		t.Fatalf("page %+v, %v", page, err)
	}
	if hits.Load() != 3 || !reflect.DeepEqual(*waits, []time.Duration{200 * time.Millisecond, time.Second}) {
		t.Fatalf("%d attempts, waits %v", hits.Load(), *waits)
	}
}

func TestPageGivesUpAfterThreeAttempts(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	noSleep(c)
	page, err := c.Page(ctx, srv.URL+"/x", nil)
	if err != nil || page.Status != 503 || hits.Load() != 3 {
		t.Fatalf("page %+v, %v, %d attempts; an HTTP answer is not an error", page, err, hits.Load())
	}
}

func TestPageDoesNotRetryAnAnswer(t *testing.T) {
	for _, status := range []int{304, 404, 410, 403, 500} {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(status)
		}))
		c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
		noSleep(c)
		page, err := c.Page(ctx, srv.URL+"/x", nil)
		if err != nil || page.Status != status || page.Body != nil || hits.Load() != 1 {
			t.Errorf("status %d: page %+v, %v, %d attempts", status, page, err, hits.Load())
		}
		srv.Close()
	}
}

func TestPageTransportErrorsAreRetriedThenReturned(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	d := newDeps()
	c := newClient(t, d, url, nil, config.Egress{})
	waits := noSleep(c)
	if _, err := c.Page(ctx, url+"/x", nil); err == nil {
		t.Fatal("want an error")
	}
	if len(*waits) != 2 || d.m.Requests.Value("pypi", "up", "error") != 3 {
		t.Fatalf("waits %v, errors %d", *waits, d.m.Requests.Value("pypi", "up", "error"))
	}
}

func TestPageStopsWhenTheBreakerOpens(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c := newClient(t, newDeps(), url, nil, config.Egress{})
	noSleep(c)
	c.Page(ctx, url+"/x", nil) // three failures
	_, err := c.Page(ctx, url+"/x", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if _, err := c.Page(ctx, url+"/x", nil); !errors.Is(err, ErrBreakerOpen) {
		t.Fatalf("got %v, want ErrBreakerOpen without any retry", err)
	}
}

func TestPageTooLarge(t *testing.T) {
	old := maxPage
	maxPage = 16
	t.Cleanup(func() { maxPage = old })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("x", 17))
	}))
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	if _, err := c.Page(ctx, srv.URL+"/x", nil); !errors.Is(err, ErrPageTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestPageCallerGivesUp(t *testing.T) {
	arrived := make(chan struct{}, breakerThreshold+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	d := newDeps()
	c := newClient(t, d, srv.URL, nil, config.Egress{})
	for i := 0; i < breakerThreshold+1; i++ {
		cctx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			_, err := c.Page(cctx, srv.URL+"/x", nil)
			done <- err
		}()
		<-arrived // the request is on its way before the caller gives up
		cancel()
		if err := <-done; err == nil {
			t.Fatal("want an error")
		}
	}
	if c.BreakerOpen() || d.tallies.Snapshot()["pypi"].UpstreamErrors != 0 || d.m.Requests.Value("pypi", "up", "error") != 0 {
		t.Error("a caller who gives up says nothing about the upstream and is not counted")
	}
}

// A body that is not read to the end must not cost the connection: the error
// pages of a repository manager are a few KiB, and a run of 404s would
// otherwise open one connection per request. Draining to EOF puts the
// connection back in the pool before the reader is handed EOF, so the ten
// answers share one connection.
func TestUnreadBodiesKeepTheConnection(t *testing.T) {
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("not here ", 600), http.StatusNotFound)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	c := newClient(t, newDeps(), srv.URL, nil, config.Egress{})
	for i := 0; i < 10; i++ {
		page, err := c.Page(ctx, srv.URL+"/x", nil)
		if err != nil || page.Status != http.StatusNotFound {
			t.Fatalf("%+v, %v", page, err)
		}
	}
	if conns.Load() > 1 {
		t.Errorf("ten answers that are not read used %d connections", conns.Load())
	}
}

// A page on a host the configuration does not name is refused, like a file.
func TestPageRefusesAnotherHost(t *testing.T) {
	var seen atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen.Add(1) }))
	defer other.Close()
	c := newClient(t, newDeps(), "https://nexus.corp.example", nil, config.Egress{})
	if _, err := c.Page(ctx, other.URL+"/simple/x/", nil); err == nil {
		t.Error("a page on another host must be refused")
	}
	if seen.Load() != 0 {
		t.Error("the request was sent anyway")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/upstream/`
Expected: FAIL to build with `c.Page undefined` and `undefined: maxPage`.

- [ ] **Step 3: Write the implementation**

Create `internal/upstream/page.go`:

```go
package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// MaxPage is the largest page body that is read into memory (spec §6.6).
const MaxPage = 64 << 20

// ErrPageTooLarge is returned for a page body over MaxPage.
var ErrPageTooLarge = errors.New("upstream: the page is larger than 64 MiB")

// maxPage is MaxPage; tests lower it.
var maxPage = MaxPage

// DrainLimit is how much of a body that the caller does not read is read
// anyway before it is closed, so that the connection is reused instead of
// being dropped: the error pages of a repository manager are a few KiB.
const DrainLimit = 64 << 10

// Drain reads and discards up to DrainLimit bytes of a body the caller is
// done with. The caller still closes the body.
func Drain(body io.Reader) { io.CopyN(io.Discard, body, DrainLimit) }

// retryDelays are the waits before the second and third attempts of a page
// request (spec §7.1).
var retryDelays = []time.Duration{200 * time.Millisecond, time.Second}

// PageResponse is the answer to a page request. Body is set for a 200 only.
type PageResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// Page sends a GET for a small document and reads its body. It is retried
// twice on transport errors and on 502, 503 and 504. The body can come
// compressed on the wire; it is returned decoded. An HTTP answer, whatever
// its status, is not an error; a transport failure or an open breaker is.
func (c *Client) Page(ctx context.Context, rawurl string, header http.Header) (*PageResponse, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		page, retry, err := c.pageOnce(ctx, rawurl, header)
		if !retry {
			return page, err
		}
		lastErr = err
		if attempt == len(retryDelays) || ctx.Err() != nil {
			break
		}
		if err := c.sleep(ctx, retryDelays[attempt]); err != nil {
			break
		}
	}
	if page, ok := lastErr.(*statusError); ok {
		return page.page, nil
	}
	return nil, lastErr
}

// statusError carries a 502, 503 or 504 through the retry loop.
type statusError struct{ page *PageResponse }

func (e *statusError) Error() string { return fmt.Sprintf("status %d", e.page.Status) }

func (c *Client) pageOnce(ctx context.Context, rawurl string, header http.Header) (page *PageResponse, retry bool, err error) {
	resp, err := c.do(ctx, http.MethodGet, rawurl, header, false)
	if err != nil {
		// An open breaker and a caller who gave up are final.
		return nil, !errors.Is(err, ErrBreakerOpen) && ctx.Err() == nil, err
	}
	defer func() {
		// What is left of a body that is not read to the end keeps the
		// connection from being reused: a bounded drain gets it back.
		Drain(resp.Body)
		resp.Body.Close()
	}()
	page = &PageResponse{Status: resp.StatusCode, Header: resp.Header}
	switch resp.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return nil, true, &statusError{page}
	case http.StatusOK:
		body, err := io.ReadAll(io.LimitReader(resp.Body, int64(maxPage)+1))
		if err != nil {
			return nil, ctx.Err() == nil, fmt.Errorf("upstream %s/%s: %w", c.Repo, c.Upstream.Name, err)
		}
		if len(body) > maxPage {
			return nil, false, ErrPageTooLarge
		}
		page.Body = body
	}
	return page, false, nil
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/upstream/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/upstream
git commit -m "feat(upstream): page requests with retries, a size limit and transparent gzip"
```

---

### Task 7: Engine: candidates, pins and the deny list

Which upstreams may answer for a name (spec §6.1): if at least one upstream pins the name through `names`, the candidates are those upstreams, in configuration order; otherwise the upstreams without `names`. An upstream with `names` is therefore never asked for anything else, and a pinned name can never reach another upstream. The deny list (§6.5) blocks names and file names outright.

**Files:**
- Create: `internal/cache/candidates.go`
- Test: `internal/cache/candidates_test.go`

**Interfaces:**
- Consumes: `config.Repo`, `config.Upstream`, `glob.MatchAny` (Plan A).
- Produces: `cache.Denied(repo *config.Repo, names ...string) bool`; `cache.Candidates(repo *config.Repo, name string) []*config.Upstream`; `cache.Candidate(repo *config.Repo, upstream, name string) *config.Upstream` (nil when that upstream is not a candidate: a hand-made URL cannot pull a pinned name from the wrong upstream).

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/candidates_test.go`:

```go
package cache

import (
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

func names(ups []*config.Upstream) string {
	s := ""
	for _, u := range ups {
		s += u.Name + " "
	}
	return s
}

func TestCandidates(t *testing.T) {
	repo := &config.Repo{Name: "pypi", Deny: []string{"evil-*", "*.exe"}, Upstreams: []*config.Upstream{
		{Name: "internal", Names: []string{"acme-*", "corp-utils"}},
		{Name: "mirror"},
		{Name: "partner", Names: []string{"acme-partner-*"}},
		{Name: "pypi.org"},
	}}
	for name, want := range map[string]string{
		"requests":         "mirror pypi.org ",  // nobody pins it: the upstreams without names, in order
		"acme-lib":         "internal ",         // pinned: never reaches a public upstream
		"corp-utils":       "internal ",         //
		"acme-partner-sdk": "internal partner ", // pinned twice: both, in configuration order
	} {
		if got := names(Candidates(repo, name)); got != want {
			t.Errorf("Candidates(%q) = %q, want %q", name, got, want)
		}
	}
	if up := Candidate(repo, "pypi.org", "requests"); up == nil || up.Name != "pypi.org" {
		t.Error("pypi.org is a candidate for requests")
	}
	if Candidate(repo, "pypi.org", "acme-lib") != nil {
		t.Error("a pinned name must never be served from another upstream")
	}
	if Candidate(repo, "internal", "requests") != nil || Candidate(repo, "nope", "requests") != nil {
		t.Error("an upstream with names is asked for nothing else")
	}

	onlyPinned := &config.Repo{Upstreams: []*config.Upstream{{Name: "internal", Names: []string{"acme-*"}}}}
	if got := Candidates(onlyPinned, "requests"); len(got) != 0 {
		t.Errorf("no candidate at all: %v", names(got))
	}

	if !Denied(repo, "evil-pkg") || !Denied(repo, "tool", "tool-1.0.exe") || Denied(repo, "requests", "requests-2.0.whl") {
		t.Error("deny list")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `undefined: Candidates`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/candidates.go`:

```go
// Package cache is the engine of spec §6: which upstream answers, freshness,
// the lookup algorithm, the negative cache, one download for many readers,
// and the serving of cached objects.
package cache

import (
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/glob"
)

// Denied reports whether one of the names matches the repo's deny list
// (spec §6.5). A format passes the project name and, for a file, its name.
func Denied(repo *config.Repo, names ...string) bool {
	for _, name := range names {
		if glob.MatchAny(repo.Deny, name) {
			return true
		}
	}
	return false
}

// Candidates returns the upstreams that may answer for name, in the order
// of the configuration (spec §6.1). If at least one upstream pins the name
// through `names`, only those upstreams are candidates; otherwise the
// candidates are the upstreams without `names`. An upstream with `names` is
// therefore never asked for anything else.
func Candidates(repo *config.Repo, name string) []*config.Upstream {
	var pinned, open []*config.Upstream
	for _, up := range repo.Upstreams {
		switch {
		case len(up.Names) == 0:
			open = append(open, up)
		case glob.MatchAny(up.Names, name):
			pinned = append(pinned, up)
		}
	}
	if len(pinned) > 0 {
		return pinned
	}
	return open
}

// Candidate returns the upstream of that name if it is a candidate for
// name, or nil: a hand-made URL cannot pull a pinned name from the wrong
// upstream (spec §8.4).
func Candidate(repo *config.Repo, upstream, name string) *config.Upstream {
	for _, up := range Candidates(repo, name) {
		if up.Name == upstream {
			return up
		}
	}
	return nil
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): candidates, pins and the deny list"
```

---

### Task 8: Engine: the negative cache and the paths that cannot be stored

The negative cache remembers when an upstream last answered "not found" for a name (spec §6.4): an LRU of 100 000 entries in memory. An entry is fresh for the upstream's `not_found_ttl`, which the caller checks; after that it is kept, because it is still the last known answer when the upstream is down. The same type, in a second instance of 1024 entries keyed by an object's repo, upstream and key, remembers the object IDs that could not be stored (a path that is both a file and a directory, spec §4.3), so that they are passed through without a download on every request and warned about once; the engine (Task 12) forgets such an entry after an hour, because the path that was in the way may have been deleted.

**Files:**
- Create: `internal/cache/negative.go`
- Test: `internal/cache/negative_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks (`container/list`, `sync`, `time`).
- Produces (package-private): `newNegative(max int) *negative` with `Put(repo, upstream, name string, at time.Time) bool` (true when the entry is new), `Get(repo, upstream, name string) (at time.Time, ok bool)`, `Forget(repo, upstream, name string)`, `Len() int`; `const negativeEntries = 100_000`; `const unstorableEntries = 1024` — the set of unstorable IDs is a second `negative` of that size, created by the engine in Task 11 (`newNegative(unstorableEntries)`) and given its one-hour expiry (`unstorableFor`) in Task 12.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/negative_test.go`:

```go
package cache

import (
	"fmt"
	"testing"
	"time"
)

func TestNegative(t *testing.T) {
	n := newNegative(3)
	t0 := time.Unix(1_800_000_000, 0)
	if _, ok := n.Get("pypi", "internal", "requests"); ok {
		t.Fatal("an empty cache knows nothing")
	}
	if !n.Put("pypi", "internal", "requests", t0) {
		t.Error("the first entry for a key is a new one")
	}
	// The answer is refreshed, not duplicated, and it is not new any more:
	// that is what tells a caller to warn once per key.
	if n.Put("pypi", "internal", "requests", t0.Add(time.Hour)) {
		t.Error("the second entry for a key is not a new one")
	}
	if at, ok := n.Get("pypi", "internal", "requests"); !ok || !at.Equal(t0.Add(time.Hour)) || n.Len() != 1 {
		t.Fatalf("got %v, %v, len %d", at, ok, n.Len())
	}
	if _, ok := n.Get("pypi", "pypi.org", "requests"); ok {
		t.Error("entries are per upstream")
	}

	// The least recently used entry goes first.
	n.Put("pypi", "internal", "a", t0)
	n.Put("pypi", "internal", "b", t0)
	n.Get("pypi", "internal", "requests") // used again
	n.Put("pypi", "internal", "c", t0)    // evicts "a"
	if _, ok := n.Get("pypi", "internal", "a"); ok || n.Len() != 3 {
		t.Errorf("a must be evicted; len %d", n.Len())
	}
	if _, ok := n.Get("pypi", "internal", "requests"); !ok {
		t.Error("requests was used recently and must stay")
	}

	n.Forget("pypi", "internal", "requests")
	n.Forget("pypi", "internal", "never-there")
	if _, ok := n.Get("pypi", "internal", "requests"); ok || n.Len() != 2 {
		t.Errorf("Forget: len %d", n.Len())
	}
}

func TestNegativeConcurrent(t *testing.T) {
	n := newNegative(100)
	done := make(chan struct{})
	for g := 0; g < 4; g++ {
		go func(g int) {
			for i := 0; i < 2000; i++ {
				name := fmt.Sprint(i % 150)
				n.Put("pypi", "up", name, time.Now())
				n.Get("pypi", "up", name)
				if i%7 == 0 {
					n.Forget("pypi", "up", name)
				}
			}
			done <- struct{}{}
		}(g)
	}
	for g := 0; g < 4; g++ {
		<-done
	}
	if n.Len() > 100 {
		t.Fatalf("len %d exceeds the limit", n.Len())
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `undefined: newNegative`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/negative.go`:

```go
package cache

import (
	"container/list"
	"sync"
	"time"
)

// negativeEntries is the size of the negative cache (spec §6.4).
const negativeEntries = 100_000

// unstorableEntries is the size of the set of paths that cannot be stored
// (spec §4.3). They are rare, and forgetting one only costs one download.
const unstorableEntries = 1024

type negKey struct{ repo, upstream, name string }

type negEntry struct {
	key negKey
	at  time.Time
}

// negative remembers when an upstream last answered "not found" for a name
// (spec §6.4). It lives in memory, as an LRU. An entry is fresh for the
// upstream's not_found_ttl, which the caller checks; after that it is kept,
// because it is still the last known answer when the upstream is down. The
// same structure remembers the paths that cannot be stored.
type negative struct {
	mu    sync.Mutex
	max   int
	order *list.List // front: most recently used
	items map[negKey]*list.Element
}

// newNegative returns an empty cache of at most max entries.
func newNegative(max int) *negative {
	return &negative{max: max, order: list.New(), items: map[negKey]*list.Element{}}
}

// Put records that the upstream answered "not found" at the given time. It
// reports whether the entry is a new one, so that a caller can raise its
// warning once per key.
func (n *negative) Put(repo, upstream, name string, at time.Time) (added bool) {
	k := negKey{repo, upstream, name}
	n.mu.Lock()
	defer n.mu.Unlock()
	if el, ok := n.items[k]; ok {
		el.Value.(*negEntry).at = at
		n.order.MoveToFront(el)
		return false
	}
	n.items[k] = n.order.PushFront(&negEntry{key: k, at: at})
	if n.order.Len() > n.max {
		oldest := n.order.Back()
		n.order.Remove(oldest)
		delete(n.items, oldest.Value.(*negEntry).key)
	}
	return true
}

// Get returns when the upstream last answered "not found", if it is known.
func (n *negative) Get(repo, upstream, name string) (at time.Time, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	el, ok := n.items[negKey{repo, upstream, name}]
	if !ok {
		return time.Time{}, false
	}
	n.order.MoveToFront(el)
	return el.Value.(*negEntry).at, true
}

// Forget drops an entry: the upstream has the name after all.
func (n *negative) Forget(repo, upstream, name string) {
	k := negKey{repo, upstream, name}
	n.mu.Lock()
	defer n.mu.Unlock()
	if el, ok := n.items[k]; ok {
		n.order.Remove(el)
		delete(n.items, k)
	}
}

// Len returns the number of entries.
func (n *negative) Len() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.order.Len()
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): the negative cache and the set of paths that cannot be stored"
```

---

### Task 9: Engine: one lock per object, and the access stamps

The store orders renames against the pruning of directories, not same-key operations against each other, and a commit that fails removes the sidecar it finds (Plan A's review). The engine is where one object is changed by one caller at a time: commit, sidecar rewrite and delete all take the object's lock. The access stamps of served objects are batched in a map of 64 shards, so that no single mutex limits the hit rate (spec §9.2); the statistics worker of Plan D drains them into the index.

**Files:**
- Create: `internal/cache/keylock.go`
- Create: `internal/cache/access.go`
- Test: `internal/cache/keylock_test.go`

**Interfaces:**
- Consumes: `store.ID`, `index.Access` (Plan A).
- Produces: package-private `newKeyLocks() *keyLocks`, `(*keyLocks).Lock(id store.ID) (unlock func())`; exported `type Stamps` with `(*Stamps).Record(id store.ID, at time.Time)` (no allocation) and `(*Stamps).Drain() []index.Access`; package-private `newStamps()`.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/keylock_test.go`:

```go
package cache

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

func TestKeyLocks(t *testing.T) {
	k := newKeyLocks()
	a := store.ID{Repo: "pypi", Upstream: "up", Key: "files/a/a.whl"}
	b := store.ID{Repo: "pypi", Upstream: "up", Key: "files/b/b.whl"}

	unlockA := k.Lock(a)
	k.Lock(b)() // another key is free
	got := make(chan struct{})
	go func() {
		k.Lock(a)()
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("the same key must wait")
	case <-time.After(50 * time.Millisecond):
	}
	unlockA()
	<-got

	// One holder at a time, and the map does not grow.
	var inside, maxInside int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				unlock := k.Lock(a)
				mu.Lock()
				inside++
				maxInside = max(maxInside, inside)
				mu.Unlock()
				mu.Lock()
				inside--
				mu.Unlock()
				unlock()
			}
		}()
	}
	wg.Wait()
	if maxInside != 1 || len(k.m) != 0 {
		t.Fatalf("holders at once %d, locks left %d", maxInside, len(k.m))
	}
}

func TestStamps(t *testing.T) {
	s := newStamps()
	t0 := time.Unix(1_800_000_000, 0)
	a := store.ID{Repo: "pypi", Upstream: "up", Key: "files/a/a.whl"}
	s.Record(a, t0.Add(time.Minute))
	s.Record(a, t0) // an older stamp never moves the time back
	s.Record(a, t0.Add(time.Hour))
	s.Record(store.ID{Repo: "tools", Upstream: "up", Key: "x"}, t0)

	got := map[string]string{}
	for _, acc := range s.Drain() {
		got[acc.Repo+"/"+acc.Key] = fmt.Sprintf("%d@%d", acc.Hits, acc.At.Unix()-t0.Unix())
	}
	if len(got) != 2 || got["pypi/files/a/a.whl"] != "3@3600" || got["tools/x"] != "1@0" {
		t.Fatalf("got %v", got)
	}
	if left := s.Drain(); len(left) != 0 {
		t.Fatalf("Drain must empty the batch: %v", left)
	}
	// Record is on the path of every served object: it hashes the identifier
	// without allocating.
	if n := testing.AllocsPerRun(200, func() { s.Record(a, t0) }); n != 0 {
		t.Errorf("Record allocates %v times per call", n)
	}
	s.Drain()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				s.Record(store.ID{Repo: "pypi", Upstream: "up", Key: fmt.Sprint(i % 50)}, t0)
			}
		}(g)
	}
	wg.Wait()
	var hits int64
	for _, acc := range s.Drain() {
		hits += acc.Hits
	}
	if hits != 8000 {
		t.Fatalf("lost stamps: %d", hits)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `undefined: newKeyLocks` and `undefined: newStamps`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/keylock.go`:

```go
package cache

import (
	"sync"

	"github.com/jonhicks/kissmirror/internal/store"
)

// keyLocks serializes the operations that change one object: commit,
// sidecar rewrite and delete. The store orders renames against the pruning
// of directories, not same-key operations against each other, and a commit
// that fails removes the sidecar it finds; the engine is where one object is
// changed by one caller at a time.
type keyLocks struct {
	mu sync.Mutex
	m  map[store.ID]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

func newKeyLocks() *keyLocks { return &keyLocks{m: map[store.ID]*keyLock{}} }

// Lock waits for the lock of id and returns the function that releases it.
func (k *keyLocks) Lock(id store.ID) (unlock func()) {
	k.mu.Lock()
	l := k.m[id]
	if l == nil {
		l = &keyLock{}
		k.m[id] = l
	}
	l.refs++
	k.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		k.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(k.m, id)
		}
		k.mu.Unlock()
	}
}
```

Create `internal/cache/access.go`:

```go
package cache

import (
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

const stampShards = 64

// The constants of FNV-1a, which Record computes inline: hash/fnv allocates
// a hash on every call, and Record is on the path of every served object.
const (
	fnvOffset32 = 2166136261
	fnvPrime32  = 16777619
)

// Stamps batches the access stamps of served objects in memory, until the
// statistics worker drains them into the index (spec §9.2). The map is
// sharded, so that no single mutex limits the hit rate.
type Stamps struct {
	shards [stampShards]struct {
		mu sync.Mutex
		m  map[store.ID]*stamp
	}
}

type stamp struct {
	at   time.Time
	hits int64
}

// newStamps returns an empty batch.
func newStamps() *Stamps {
	s := &Stamps{}
	for i := range s.shards {
		s.shards[i].m = map[store.ID]*stamp{}
	}
	return s
}

// Record notes that an object was served at the given time.
func (s *Stamps) Record(id store.ID, at time.Time) {
	h := uint32(fnvOffset32)
	for _, part := range [3]string{id.Repo, id.Upstream, id.Key} {
		for i := 0; i < len(part); i++ {
			h = (h ^ uint32(part[i])) * fnvPrime32
		}
	}
	shard := &s.shards[h%stampShards]
	shard.mu.Lock()
	st := shard.m[id]
	if st == nil {
		st = &stamp{}
		shard.m[id] = st
	}
	st.hits++
	if at.After(st.at) {
		st.at = at
	}
	shard.mu.Unlock()
}

// Drain returns the batch, one entry per object, and empties it.
func (s *Stamps) Drain() []index.Access {
	var out []index.Access
	for i := range s.shards {
		shard := &s.shards[i]
		shard.mu.Lock()
		for id, st := range shard.m {
			out = append(out, index.Access{Repo: id.Repo, Upstream: id.Upstream, Key: id.Key, At: st.at, Hits: st.hits})
		}
		shard.m = map[store.ID]*stamp{}
		shard.mu.Unlock()
	}
	return out
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): per-object locks and sharded access stamps"
```

---

### Task 10: Engine: the counting response writer that keeps sendfile

The engine needs the status and the number of body bytes of every response, for the tallies. A wrapper that only has `Write` silently turns `sendfile` into a copy through user space (spec §6.7, HA design §8). `countingWriter` implements `io.ReaderFrom` by handing the source to the underlying writer untouched, and counts what that writer reports.

**Files:**
- Create: `internal/cache/writer.go`
- Test: `internal/cache/writer_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces (package-private): `type countingWriter struct{ http.ResponseWriter; status int; n int64 }` with `WriteHeader`, `Write`, `ReadFrom`, `Flush`, `Unwrap`; the test helper `readerFromRecorder` (a `ResponseWriter` whose `ReadFrom` records what it was given), reused by later tasks.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/writer_test.go`:

```go
package cache

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// readerFromRecorder is a ResponseWriter with a ReadFrom that records the
// source it was handed.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	source io.Reader
}

func (s *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.source = src
	return io.Copy(s.ResponseRecorder, src)
}

func TestCountingWriter(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &countingWriter{ResponseWriter: rec}
	cw.WriteHeader(http.StatusPartialContent)
	cw.WriteHeader(http.StatusOK) // the first status is the one that was sent
	io.WriteString(cw, "abc")
	io.WriteString(cw, "de")
	cw.Flush()
	if cw.status != http.StatusPartialContent || cw.n != 5 || !rec.Flushed || rec.Body.String() != "abcde" {
		t.Fatalf("status %d, %d bytes, flushed %v, body %q", cw.status, cw.n, rec.Flushed, rec.Body)
	}
	if cw.Unwrap() != http.ResponseWriter(rec) {
		t.Error("Unwrap must give the underlying writer")
	}

	implicit := &countingWriter{ResponseWriter: httptest.NewRecorder()}
	io.WriteString(implicit, "x")
	if implicit.status != http.StatusOK {
		t.Errorf("a body without WriteHeader is a 200, got %d", implicit.status)
	}
}

// ReadFrom must hand the source to the underlying writer untouched: that is
// what keeps sendfile for a cached file. The bytes are counted from what the
// writer reports.
func TestCountingWriterKeepsTheFastPath(t *testing.T) {
	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	cw := &countingWriter{ResponseWriter: spy}
	// net/http serves a file with io.CopyN, which hands the writer's ReadFrom
	// a LimitedReader around the file.
	src := &io.LimitedReader{R: strings.NewReader("0123456789"), N: 10}
	n, err := cw.ReadFrom(src)
	if err != nil || n != 10 || cw.n != 10 || cw.status != http.StatusOK {
		t.Fatalf("n %d, counted %d, status %d, %v", n, cw.n, cw.status, err)
	}
	if spy.source != io.Reader(src) {
		t.Fatalf("the underlying writer was given a %T, not the source itself", spy.source)
	}

	// A writer without ReadFrom still gets the bytes.
	plain := httptest.NewRecorder()
	cw = &countingWriter{ResponseWriter: struct{ http.ResponseWriter }{plain}}
	if n, err := cw.ReadFrom(strings.NewReader("abc")); err != nil || n != 3 || cw.n != 3 || plain.Body.String() != "abc" {
		t.Fatalf("n %d, counted %d, body %q, %v", n, cw.n, plain.Body, err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `undefined: countingWriter`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/writer.go`:

```go
package cache

import (
	"io"
	"net/http"
)

// countingWriter records the status and the number of body bytes of a
// response. It implements io.ReaderFrom by handing the source to the
// underlying writer untouched, so that a cached file still reaches sendfile
// (spec §6.7): bytes are counted from what the writer reports, never by
// wrapping the file in a counting reader.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
}

func (w *countingWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *countingWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	return n, err
}

// ReadFrom keeps the fast path: the underlying writer sees the very reader
// it was given (an *os.File behind an *io.LimitedReader for a cached
// object) and can use sendfile.
func (w *countingWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	var n int64
	var err error
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
	}
	w.n += n
	return n, err
}

func (w *countingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): a counting response writer that keeps the sendfile path"
```

---

### Task 11: Engine: the core, serving from the store, pass-through

`Engine` holds the store, the index, one upstream client per upstream, the negative cache, the object locks, the stamps, and the two tables of work in progress (fills and flights, whose behaviour comes in Tasks 12 and 14; their state is declared here so that each task compiles). It registers the engine's metrics: the client counters and bytes are `Func` families read from the tallies at scrape time, which is what makes "one set of counters" true. `Record` is the one exit of every answered request: tallies, duration histogram, and the `OnRequest` hook that Plan C's request log uses. `Delete` and `Invalidate` are how cleanup, purge and invalidate change the store, under the object's lock. `serveObject` answers from the store (spec §6.7); `passthrough` proxies one request without caching it. The test rig of the whole package comes with this task.

**Files:**
- Create: `internal/cache/result.go`
- Create: `internal/cache/engine.go`
- Create: `internal/cache/serve.go`
- Create: `internal/cache/passthrough.go`
- Test: `internal/cache/harness_test.go`
- Test: `internal/cache/serve_test.go`

**Interfaces:**
- Consumes: `config.Config`, `store.Store`, `index.Row`, `index.RowFromMeta` (Plan A); `metrics` (Tasks 1, 2); `upstream` (Tasks 4 to 6); Tasks 7 to 10.
- Produces: `const CacheHeader = "X-KissMirror-Cache"`; `type Result string` with `Hit`, `Miss`, `Stale`, `NotFound`, `Passthrough`, `Refused` (`"denied"`), `Failed` (`"error"`), and `""` for a request with no result; `var ErrDenied, ErrNotFound, ErrUpstream, ErrClosed`; `type Outcome struct{ Result Result; Status int; Upstream string; Bytes int64 }` with `(Outcome).Aborted() bool` (the body could not be delivered whole and the connection was dropped: the request log must not read it as a success); `type Page struct{ Meta *store.Meta; Upstream *config.Upstream; Result Result; Asked bool }` with `(*Page).Body() ([]byte, error)`; `type Indexer interface{ Upsert(index.Row) error; Delete(repo, upstream, key string) error }`; `type Options struct{ Config; Store; Index Indexer; Registry; Tallies; Events; Logger *slog.Logger; Now func() time.Time; OnRequest func(r *http.Request, repo string, o Outcome, took time.Duration) }`; `New(o Options) (*Engine, error)`, `(*Engine).Close()`, `Repo(name) *config.Repo`, `Stamps() *Stamps`, `SetLowDisk(low bool)`, `Delete(ctx, id) error`, `Invalidate(ctx, id) error`, `Record(r *http.Request, repo string, o Outcome, took time.Duration)`; `Fail(w, status int, res Result, upstream, msg string) Outcome`. Package-private, used by later tasks: `e.commit`, `e.confirm`, `e.indexed`, `e.event`, `e.client`, `e.serveObject`, `e.passthrough`, `immutable`, `contentType`, the `fill`, `source` and `flight` types. Test rig: `newRig`, `upstreamSpec`, `fakeUpstream` (`serve`, `handle`, `remove`, `setDown`, `hitsOf`, `lastRequest`), `testRoutes`, `get`, `mustGet`, `do`, `getOnce` (a client without keep-alive, for tests that count upstream requests around a dropped connection: Go's transport retries an idempotent GET on a reused connection), `getHTTP10`, `prime`, `counts`, `settle`, `advance` (settles, then moves the clock: never move the clock while a fill is still in the table), `held`, `tmpIsEmpty`, `rawID`, `eventually`, `sum`, `clock`, `commit`.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/harness_test.go`:

```go
package cache

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var ctx = context.Background()

// fakeUpstream is a scriptable upstream: a handler per path, a count of the
// requests each path received, and a switch that makes everything fail.
type fakeUpstream struct {
	*httptest.Server
	conns    atomic.Int32 // TCP connections accepted
	mu       sync.Mutex
	handlers map[string]http.HandlerFunc
	hits     map[string]int
	seen     []*http.Request
	down     bool
}

func newUpstream(t *testing.T) *fakeUpstream {
	u := &fakeUpstream{handlers: map[string]http.HandlerFunc{}, hits: map[string]int{}}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		u.seen = append(u.seen, r.Clone(context.Background()))
		h, down := u.handlers[r.URL.Path], u.down
		u.mu.Unlock()
		switch {
		case down:
			w.WriteHeader(http.StatusInternalServerError)
		case h == nil:
			http.NotFound(w, r)
		default:
			h(w, r)
		}
	}))
	u.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			u.conns.Add(1)
		}
	}
	u.Start()
	t.Cleanup(u.Close)
	return u
}

// notFoundWithAPage answers a path with the kind of 5 KiB error page a
// repository manager sends, which nothing reads.
func (u *fakeUpstream) notFoundWithAPage(path string) {
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, strings.Repeat("not here ", 600), http.StatusNotFound)
	})
}

func (u *fakeUpstream) handle(path string, h http.HandlerFunc) {
	u.mu.Lock()
	u.handlers[path] = h
	u.mu.Unlock()
}

// serve answers path with body, an ETag and a Last-Modified, and honours
// conditional requests.
func (u *fakeUpstream) serve(path, body string) {
	etag := `"` + sum(body)[:16] + `"`
	u.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", "Wed, 29 May 2024 15:37:47 GMT")
		w.Header().Set("Content-Type", "application/x-test")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	})
}

func (u *fakeUpstream) remove(path string) { u.handle(path, nil) }

func (u *fakeUpstream) setDown(down bool) {
	u.mu.Lock()
	u.down = down
	u.mu.Unlock()
}

func (u *fakeUpstream) hitsOf(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[path]
}

// totalHits is the number of requests the upstream received, all paths
// together.
func (u *fakeUpstream) totalHits() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.seen)
}

func (u *fakeUpstream) lastRequest() *http.Request {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.seen[len(u.seen)-1]
}

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// clock is a time source that tests move by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// rig is an engine over a real store and a real index, behind a front
// server, with its fake upstreams.
type rig struct {
	t       *testing.T
	eng     *Engine
	st      *store.FS
	ix      *index.Index
	reg     *metrics.Registry
	tallies *metrics.Tallies
	events  *metrics.Events
	clock   *clock
	repo    *config.Repo
	ups     map[string]*fakeUpstream
	front   *httptest.Server
}

// upstreamSpec declares one upstream of the rig's repo.
type upstreamSpec struct {
	name  string
	names []string
}

// testRoutes maps a path prefix of the front server to the engine entry
// point that a test file exercises. Each test file registers its own.
var testRoutes = map[string]func(g *rig, w http.ResponseWriter, r *http.Request, rest string){}

// newRig builds a raw repo "tools" with the given upstreams, in order, and a
// front server that dispatches over testRoutes.
func newRig(t *testing.T, specs ...upstreamSpec) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	g := &rig{
		t: t, st: st, ix: ix, reg: metrics.NewRegistry(), tallies: metrics.NewTallies(), events: metrics.NewEvents(),
		clock: &clock{t: time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)}, ups: map[string]*fakeUpstream{},
		repo: &config.Repo{Name: "tools", Format: config.FormatRaw},
	}
	for _, s := range specs {
		u := newUpstream(t)
		g.ups[s.name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: s.name, URL: u.URL + "/", Names: s.names,
			TTL: config.TTL{D: time.Hour}, NotFoundTTL: config.Duration(10 * time.Minute), MaxDownloads: 8,
		})
	}
	g.eng, err = New(Options{
		Config: &config.Config{Repos: []*config.Repo{g.repo}}, Store: st, Index: ix,
		Registry: g.reg, Tallies: g.tallies, Events: g.events, Now: g.clock.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	g.front = httptest.NewServer(http.HandlerFunc(g.route))
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		ix.Close()
		st.Close()
	})
	return g
}

func (g *rig) route(w http.ResponseWriter, r *http.Request) {
	for prefix, serve := range testRoutes {
		if rest, ok := strings.CutPrefix(r.URL.Path, prefix); ok {
			serve(g, w, r, rest)
			return
		}
	}
	http.NotFound(w, r)
}

func (g *rig) upstream(name string) *config.Upstream {
	for _, up := range g.repo.Upstreams {
		if up.Name == name {
			return up
		}
	}
	g.t.Fatalf("no upstream %q", name)
	return nil
}

// get performs a GET on the front server and returns the response and its
// body. A body that breaks halfway gives err.
func (g *rig) get(path string, header ...string) (resp *http.Response, body string, err error) {
	g.t.Helper()
	return g.do(http.MethodGet, path, header...)
}

func (g *rig) do(method, path string, header ...string) (*http.Response, string, error) {
	g.t.Helper()
	req, _ := http.NewRequest(method, g.front.URL+path, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// getHTTP10 speaks HTTP/1.0 to the front server by hand, the way an old
// client does: no chunking, and a body that ends with the connection.
func (g *rig) getHTTP10(path string) (*http.Response, string, error) {
	g.t.Helper()
	u, _ := url.Parse(g.front.URL)
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		g.t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET %s HTTP/1.0\r\nHost: %s\r\n\r\n", path, u.Host)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// fullStore is a store whose disk has no room left.
type fullStore struct{ store.Store }

func (fullStore) TempFile() (*os.File, error) {
	return nil, &os.PathError{Op: "open", Path: "tmp/dl", Err: syscall.ENOSPC}
}

// noReuse never reuses a connection. Go retries an idempotent request whose
// reused connection the server dropped before answering — which is exactly
// what an aborted transfer looks like — and that retry would reach the
// upstream a second time. A test that counts upstream requests around an
// abort asks through this client instead.
var noReuse = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// getOnce performs a GET that is never retried.
func (g *rig) getOnce(path string) (*http.Response, string, error) {
	g.t.Helper()
	resp, err := noReuse.Get(g.front.URL + path)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// mustGet is get for the cases where nothing may go wrong.
func (g *rig) mustGet(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body, err := g.get(path, header...)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

// counts returns the tallies of the repo once n client requests have been
// counted. A request is counted when its handler returns, which can be a
// moment after the client received the last byte.
func (g *rig) counts(n int64) metrics.Counts {
	g.t.Helper()
	eventually(g.t, "the requests to be counted", func() bool { return g.tallies.Snapshot()["tools"].ClientRequests >= n })
	return g.tallies.Snapshot()["tools"]
}

// prime fetches path and waits until the object is committed: the last byte
// reaches the client a moment before the commit, and a request that comes in
// between joins the download instead of hitting the store.
func (g *rig) prime(path string, id store.ID) (*http.Response, string) {
	g.t.Helper()
	resp, body := g.mustGet(path)
	eventually(g.t, "the commit of "+id.String(), func() bool { return g.held(id) })
	g.settle() // the fill is still in the table for a moment after its commit
	return resp, body
}

func (g *rig) held(id store.ID) bool {
	_, err := g.st.Stat(ctx, id)
	return err == nil
}

// settle waits until the engine's tables of work in progress are empty. A
// fill outlives the client it answered — it leaves the table after the
// answer, not before — and a request that arrives in between joins it
// instead of asking the upstream, which would hide what a test is counting.
func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the work in progress to leave the tables", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		return len(g.eng.fills) == 0 && len(g.eng.flights) == 0
	})
}

// advance moves the test clock forward, once nothing is in flight. A fill
// answers under the clock it started with: a request that joined it after the
// jump would be answered as if no time had passed, which no client can ever
// see with a clock that moves by itself.
func (g *rig) advance(d time.Duration) {
	g.t.Helper()
	g.settle()
	g.clock.advance(d)
}

// tmpIsEmpty reports whether no download left a temporary file behind.
func (g *rig) tmpIsEmpty() bool {
	left, _ := os.ReadDir(filepath.Join(g.st.Root(), "tmp"))
	return len(left) == 0
}

func rawID(upstream, key string) store.ID {
	return store.ID{Repo: "tools", Upstream: upstream, Key: key}
}

// eventually waits for a condition that another goroutine brings about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
```

Create `internal/cache/serve_test.go`:

```go
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// /object/<upstream>/<key> serves what the store holds, as a hit;
// /pass/<upstream>/<path> proxies the upstream without caching.
func init() {
	testRoutes["/object/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, key, _ := strings.Cut(rest, "/")
		id := rawID(upName, key)
		obj, m, err := g.st.Open(r.Context(), id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		out := g.eng.serveObject(w, r, id, obj, m, Hit)
		g.eng.Record(r, "tools", out, time.Millisecond)
	}
	testRoutes["/pass/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, path, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		out, status := g.eng.passthrough(w, r, g.eng.client("tools", up), up.URL+path)
		if out.Result == "" {
			http.Error(w, "upstream status", 500+status%100)
			return
		}
		g.eng.Record(r, "tools", out, time.Millisecond)
	}
}

// commit stores an object through the engine, as a fill would.
func (g *rig) commit(id store.ID, kind store.Kind, body string, m store.Meta) {
	g.t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	io.WriteString(tmp, body)
	s := sha256.Sum256([]byte(body))
	m.Kind, m.Size, m.SHA256, m.URL = kind, int64(len(body)), hex.EncodeToString(s[:]), "https://up.example/"+id.Key
	m.FetchedAt, m.CheckedAt = g.clock.now(), g.clock.now()
	if err := g.eng.commit(ctx, id, tmp, &m); err != nil {
		g.t.Fatal(err)
	}
}

func TestNewRequiresItsParts(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("want an error")
	}
}

func TestServeObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.commit(rawID("up", "files/pkg/pkg-1.0.whl"), store.KindFile, "0123456789", store.Meta{Name: "pkg"})
	g.commit(rawID("up", "dist/tool.tar.gz"), store.KindRaw, "raw bytes", store.Meta{ContentType: "application/gzip", LastModified: "Wed, 29 May 2024 15:37:47 GMT"})
	if row, ok, _ := g.ix.Get("tools", "up", "dist/tool.tar.gz"); !ok || row.Size != 9 {
		t.Fatalf("a commit through the engine is indexed: %+v %v", row, ok)
	}

	resp, body := g.mustGet("/object/up/files/pkg/pkg-1.0.whl")
	etag := `"` + sum("0123456789") + `"`
	if body != "0123456789" || resp.Header.Get("ETag") != etag || resp.Header.Get("Cache-Control") != immutableCache ||
		resp.Header.Get("Content-Type") != octetStream || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Last-Modified") != "" {
		t.Fatalf("an immutable file: %q %v", body, resp.Header)
	}
	resp, body = g.mustGet("/object/up/dist/tool.tar.gz")
	if body != "raw bytes" || resp.Header.Get("Content-Type") != "application/gzip" || resp.Header.Get("Cache-Control") != "" ||
		resp.Header.Get("Last-Modified") != "Wed, 29 May 2024 15:37:47 GMT" {
		t.Fatalf("a raw file carries the upstream's Last-Modified and no Cache-Control: %v", resp.Header)
	}

	resp, body = g.mustGet("/object/up/files/pkg/pkg-1.0.whl", "Range", "bytes=2-5")
	if resp.StatusCode != http.StatusPartialContent || body != "2345" {
		t.Fatalf("range: %d %q", resp.StatusCode, body)
	}
	resp, body = g.mustGet("/object/up/files/pkg/pkg-1.0.whl", "If-None-Match", etag)
	if resp.StatusCode != http.StatusNotModified || body != "" {
		t.Fatalf("conditional: %d %q", resp.StatusCode, body)
	}
	resp, _, _ = g.do(http.MethodHead, "/object/up/files/pkg/pkg-1.0.whl")
	if resp.StatusCode != 200 || resp.ContentLength != 10 {
		t.Fatalf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}

	// Bytes are what was sent: 10 + 9 for the two full bodies, 4 for the
	// range, nothing for the 304 and the HEAD.
	want := metrics.Counts{ClientRequests: 5, Hits: 5, BytesFromCache: 23}
	if got := g.counts(5); got != want {
		t.Errorf("tallies %+v, want %+v", got, want)
	}
	stamps := map[string]int64{}
	for _, a := range g.eng.Stamps().Drain() {
		stamps[a.Key] = a.Hits
	}
	if stamps["files/pkg/pkg-1.0.whl"] != 4 || stamps["dist/tool.tar.gz"] != 1 {
		t.Errorf("every served object records an access stamp: %v", stamps)
	}
}

// The hit path must keep sendfile: the response writer is handed the
// *os.File itself (behind the LimitedReader of net/http), never a reader
// wrapped around it.
func TestServeObjectKeepsSendfile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.commit(rawID("up", "big.bin"), store.KindRaw, strings.Repeat("x", 1<<16), store.Meta{})
	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	g.route(spy, httptest.NewRequest(http.MethodGet, "/object/up/big.bin", nil))
	src := spy.source
	if lr, ok := src.(*io.LimitedReader); ok {
		src = lr.R
	}
	if _, ok := src.(*os.File); !ok {
		t.Fatalf("the response writer was given a %T, not the file: sendfile is lost", spy.source)
	}
	if spy.Body.Len() != 1<<16 {
		t.Errorf("body of %d bytes", spy.Body.Len())
	}
}

func TestPassthrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/f.bin", "0123456789")

	resp, body := g.mustGet("/pass/up/f.bin", "Range", "bytes=2-4", "Cookie", "session=secret")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || resp.Header.Get("Content-Range") != "bytes 2-4/10" ||
		resp.Header.Get(CacheHeader) != "passthrough" || resp.Header.Get("ETag") == "" {
		t.Fatalf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	sent := g.ups["up"].lastRequest().Header
	if sent.Get("Range") != "bytes=2-4" || sent.Get("Cookie") != "" {
		t.Errorf("only the range and the validators of the client go upstream: %v", sent)
	}
	resp, _, _ = g.do(http.MethodHead, "/pass/up/f.bin")
	if resp.StatusCode != 200 || resp.ContentLength != 10 || g.ups["up"].lastRequest().Method != http.MethodHead {
		t.Fatalf("HEAD: %d, length %d", resp.StatusCode, resp.ContentLength)
	}
	if g.held(rawID("up", "f.bin")) {
		t.Error("a pass-through caches nothing")
	}
	want := metrics.Counts{ClientRequests: 2, Passthrough: 2, BytesFromUpstream: 3, UpstreamRequests: 2, BytesFetched: 3}
	if got := g.counts(2); got != want {
		t.Errorf("tallies %+v, want %+v", got, want)
	}

	// Without a body to relay, the caller gets the upstream's status and
	// decides: nothing was written.
	if resp, _ := g.mustGet("/pass/up/absent"); resp.StatusCode != 504 {
		t.Errorf("a 404 upstream is handed to the caller: %d", resp.StatusCode)
	}
	g.ups["up"].setDown(true)
	if resp, _ := g.mustGet("/pass/up/f.bin"); resp.StatusCode != 500 {
		t.Errorf("a 5xx upstream is handed to the caller: %d", resp.StatusCode)
	}
}

func TestRecordFeedsTheMetrics(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	g.eng.Record(req, "tools", Outcome{Result: Hit, Status: 200, Bytes: 7}, 20*time.Millisecond)
	g.eng.Record(req, "tools", Outcome{Result: Miss, Status: 200, Bytes: 5}, time.Second)
	g.eng.Record(req, "tools", Outcome{Result: Refused, Status: 403}, time.Millisecond)
	// A request that was not answered at all: only the request is counted,
	// and the histogram gets the "none" label, so the hit ratio is untouched.
	g.eng.Record(req, "tools", Outcome{Status: clientClosedRequest}, time.Millisecond)
	g.eng.Record(req, "absent-repo", Outcome{Result: Hit, Status: 200, Bytes: 99}, time.Millisecond)
	var b strings.Builder
	g.reg.WriteText(&b)
	for _, want := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 1`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="denied"} 1`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 7`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 5`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="miss"} 1`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="none"} 1`,
		"kissmirror_negative_cache_entries 0",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	if strings.Contains(b.String(), "absent-repo") {
		t.Error("a repo that is not configured is ignored")
	}
	if c := g.tallies.Snapshot()["tools"]; c.ClientRequests != 4 || c.Hits != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// Every configured repo and upstream has its series before its first
// request, so that a dashboard draws them from the start.
func TestTheSeriesExistFromTheStart(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	var b strings.Builder
	g.reg.WriteText(&b)
	for _, want := range []string{
		`kissmirror_downloads_in_flight{repo="tools"} 0`,
		`kissmirror_upstream_breaker_open{repo="tools",upstream="first"} 0`,
		`kissmirror_upstream_breaker_open{repo="tools",upstream="second"} 0`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 0`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="error"} 0`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 0`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 0`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the metrics lack %s\n%s", want, b.String())
		}
	}
}

// Every answered request goes through one hook, aborted transfers included:
// it is where Plan C's request log hangs.
func TestOnRequestSeesEveryRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var mu sync.Mutex
	var seen []string
	g.eng.onRequest = func(r *http.Request, repo string, o Outcome, took time.Duration) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s %s %s %d", r.Method, repo, o.Result, o.Status))
		mu.Unlock()
	}
	g.commit(rawID("up", "a.bin"), store.KindRaw, "bytes", store.Meta{})
	g.mustGet("/object/up/a.bin")
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "GET tools hit 200" {
		t.Fatalf("hook saw %v", seen)
	}
}

// Delete and Invalidate are how cleanup, purge and invalidate change the
// store: under the object's lock, with the index kept in step.
func TestDeleteAndInvalidateAnObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	id := rawID("up", "a.tar.gz")
	g.commit(id, store.KindRaw, "bytes", store.Meta{})

	if err := g.eng.Invalidate(ctx, id); err != nil {
		t.Fatal(err)
	}
	if m, err := g.st.Stat(ctx, id); err != nil || !m.CheckedAt.IsZero() {
		t.Fatalf("an invalidated object stays, with a zero checked_at: %+v, %v", m, err)
	}
	if err := g.eng.Delete(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := g.ix.Get("tools", "up", "a.tar.gz"); ok || g.held(id) {
		t.Fatal("Delete removes the object and its row")
	}
	if err := g.eng.Delete(ctx, id); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
	if err := g.eng.Invalidate(ctx, id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Invalidate of nothing: %v", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `undefined: New`, `undefined: Engine` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/result.go`:

```go
package cache

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Result is how a client request ended (spec §6.8). Every request that was
// answered ends with exactly one; a request that was not answered at all — a
// client that left before it was sent anything, a method that is refused —
// has none.
type Result string

const (
	Hit         Result = "hit"         // served from the store, including after a 304
	Miss        Result = "miss"        // downloaded from an upstream and served
	Stale       Result = "stale"       // the upstream failed and a held copy was served
	NotFound    Result = "notfound"    // 404
	Passthrough Result = "passthrough" // proxied without caching
	Refused     Result = "denied"      // 403 from the deny list or the pin check
	Failed      Result = "error"       // 5xx
)

// noResult is the label the duration histogram carries for a request that
// ended with no result.
const noResult = "none"

// Errors of the lookups that return a document instead of writing a response.
var (
	ErrDenied   = errors.New("cache: denied")
	ErrNotFound = errors.New("cache: not found upstream")
	ErrUpstream = errors.New("cache: the upstream failed and nothing is held")
	ErrClosed   = errors.New("cache: the engine is closed")

	// ErrReplaced is what Body gives when the copy was replaced between the
	// lookup that described it and the read: the bytes on disk are no longer
	// the ones this page's Meta describes, and bytes that Meta does not
	// describe are worse than no bytes. A caller that sees it looks the page
	// up again, which costs one Stat: the new copy is held.
	ErrReplaced = errors.New("cache: the copy was replaced since it was looked up")
)

// Outcome describes one answered request, for the logs, the metrics and
// the tallies.
type Outcome struct {
	Result   Result
	Status   int    // HTTP status sent to the client
	Upstream string // the upstream that answered, if one did
	Bytes    int64  // body bytes sent to the client

	// abort asks the entry point to drop the connection once the request is
	// counted: the body could not be delivered whole, and the client must
	// see a broken transfer, never a short file that looks complete.
	abort bool
}

// Aborted reports whether the body could not be delivered whole and the
// connection was dropped. A request log must be able to tell that apart from
// a 200 that was delivered.
func (o Outcome) Aborted() bool { return o.abort }

// Page is a small document that a format parses before it answers: a pypi
// project page, as the upstream sent it.
type Page struct {
	Meta     *store.Meta
	Upstream *config.Upstream
	Result   Result // Hit, Miss or Stale
	Asked    bool   // the upstream was asked during the call that returned this page

	once sync.Once
	read func() ([]byte, error) // nil when the bytes are already here
	body []byte
	err  error
}

// Body returns the bytes of the page. A page that the store holds is read on
// the first call and not before: a format that keeps rendered pages usually
// needs no more than Meta.FetchedAt to know that its own copy is current, and
// a copy that went away between the lookup and this call gives an error.
//
// For a page an upstream has just sent, the slice is the very one every
// follower of the same request receives: it is read-only.
// copy gives one caller of a shared request its own value, so that what it
// does with Result or Asked is nobody else's business. The bytes behind body
// are still shared, and still read-only. It is only used for a page an
// upstream just sent, whose body is already there.
func (p *Page) copy() *Page {
	m := *p.Meta
	return &Page{Meta: &m, Upstream: p.Upstream, Result: p.Result, Asked: p.Asked, body: p.body}
}

func (p *Page) Body() ([]byte, error) {
	p.once.Do(func() {
		if p.read != nil {
			p.body, p.err = p.read()
		}
	})
	return p.body, p.err
}

// counts turns an outcome into the tallies of spec §9.1. Bytes count as
// served from the cache for a hit or a stale answer, and as served from the
// upstream for a miss or a pass-through. A request with no result counts as
// a request and nothing else, so that it leaves the hit ratio alone.
func (o Outcome) counts() metrics.Counts {
	c := metrics.Counts{ClientRequests: 1}
	switch o.Result {
	case Hit:
		c.Hits, c.BytesFromCache = 1, o.Bytes
	case Stale:
		c.Stale, c.BytesFromCache = 1, o.Bytes
	case Miss:
		c.Misses, c.BytesFromUpstream = 1, o.Bytes
	case Passthrough:
		c.Passthrough, c.BytesFromUpstream = 1, o.Bytes
	case NotFound:
		c.NotFound = 1
	case Refused:
		c.Denied = 1
	case Failed:
		c.Errors = 1
	}
	return c
}

// Record counts one answered request of a repo: the tallies, the duration
// histogram, and the hook of Options.OnRequest, which is where a request log
// hangs. The engine calls it for the responses it writes itself; a format
// calls it for the documents it renders (pages), with the result the lookup
// gave it. A repo that is not in the configuration is ignored.
func (e *Engine) Record(r *http.Request, repo string, o Outcome, took time.Duration) {
	if e.cfg.Repo(repo) == nil {
		return
	}
	e.tallies.Add(repo, o.counts())
	result := string(o.Result)
	if result == "" {
		result = noResult
	}
	e.m.duration.Observe(took.Seconds(), repo, result)
	if e.onRequest != nil {
		e.onRequest(r, repo, o, took)
	}
}
```

Create `internal/cache/engine.go`:

```go
package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// The two count types convert into each other: the statistics worker stores
// the tallies as index rows.
var _ = index.Counters(metrics.Counts{})

// errLookAgain says that the store changed under a caller: what it saw is
// one version old, and it must look again before anything is downloaded.
var errLookAgain = errors.New("cache: look at the store again")

// Indexer is the part of the index that the engine writes to. An index
// write error is logged and counted; it never fails a client request
// (spec §9.2).
type Indexer interface {
	Upsert(row index.Row) error
	Delete(repo, upstream, key string) error
}

// Options are what the engine is built from. Logger, Now and OnRequest can
// be nil.
type Options struct {
	Config   *config.Config
	Store    store.Store
	Index    Indexer
	Registry *metrics.Registry
	Tallies  *metrics.Tallies
	Events   *metrics.Events
	Logger   *slog.Logger
	Now      func() time.Time
	// OnRequest is called once per answered request, with the arguments of
	// Record: it is where a request log hangs.
	OnRequest func(r *http.Request, repo string, o Outcome, took time.Duration)
}

// Engine is the cache engine of spec §6.
type Engine struct {
	cfg       *config.Config
	store     store.Store
	index     Indexer
	tallies   *metrics.Tallies
	events    *metrics.Events
	log       *slog.Logger
	now       func() time.Time
	onRequest func(r *http.Request, repo string, o Outcome, took time.Duration)
	m         engineMetrics

	clients    map[clientKey]*upstream.Client
	slots      map[clientKey]chan struct{} // max_downloads per upstream
	negative   *negative
	unstorable *negative // the paths of spec §4.3, which are proxied
	keys       *keyLocks
	stamps     *Stamps
	lowDisk    atomic.Bool

	ctx    context.Context // the life of the engine: fills hang on it, never on a client
	cancel context.CancelFunc
	wg     sync.WaitGroup // running fills

	mu      sync.Mutex
	closed  bool // no new work is started once Close began
	fills   map[store.ID]*fill
	flights map[store.ID]*flight
}

type clientKey struct{ repo, upstream string }

type engineMetrics struct {
	duration     *metrics.Histogram
	inFlight     *metrics.Gauge
	coalesced    *metrics.Counter
	hashMismatch *metrics.Counter
	negativeHits *metrics.Counter
	indexErrors  *metrics.Counter
}

// New builds the engine and one upstream client per upstream of every repo.
func New(o Options) (*Engine, error) {
	if o.Config == nil || o.Store == nil || o.Index == nil || o.Registry == nil || o.Tallies == nil || o.Events == nil {
		return nil, errors.New("cache: Config, Store, Index, Registry, Tallies and Events are required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	e := &Engine{
		cfg: o.Config, store: o.Store, index: o.Index, tallies: o.Tallies, events: o.Events,
		log: o.Logger, now: o.Now, onRequest: o.OnRequest,
		clients: map[clientKey]*upstream.Client{}, slots: map[clientKey]chan struct{}{},
		negative: newNegative(negativeEntries), unstorable: newNegative(unstorableEntries),
		keys: newKeyLocks(), stamps: newStamps(),
		fills: map[store.ID]*fill{}, flights: map[store.ID]*flight{},
	}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	um := upstream.NewMetrics(o.Registry)
	for _, repo := range o.Config.Repos {
		for _, up := range repo.Upstreams {
			c, err := upstream.New(repo.Name, up, o.Config.Egress, upstream.Options{
				Metrics: um, Tallies: o.Tallies, Events: o.Events, Logger: o.Logger, Now: o.Now,
			})
			if err != nil {
				return nil, err
			}
			k := clientKey{repo.Name, up.Name}
			e.clients[k] = c
			e.slots[k] = make(chan struct{}, up.MaxDownloads)
		}
	}
	e.registerMetrics(o.Registry)
	return e, nil
}

func (e *Engine) registerMetrics(r *metrics.Registry) {
	e.m = engineMetrics{
		duration:     r.Histogram("kissmirror_client_request_duration_seconds", "Time to answer client requests.", metrics.DurationBuckets, "repo", "result"),
		inFlight:     r.Gauge("kissmirror_downloads_in_flight", "Downloads from upstreams in progress.", "repo"),
		coalesced:    r.Counter("kissmirror_download_readers_coalesced_total", "Requests that joined a download, or a page request, already in progress.", "repo"),
		hashMismatch: r.Counter("kissmirror_hash_mismatch_total", "Downloads discarded because their hash was not the expected one.", "repo", "upstream"),
		negativeHits: r.Counter("kissmirror_negative_cache_hits_total", "Lookups answered by the negative cache.", "repo"),
		indexErrors:  r.Counter("kissmirror_index_write_errors_total", "Index writes that failed."),
	}
	r.Func("kissmirror_negative_cache_entries", "Entries of the negative cache.", "gauge", nil, func() []metrics.Sample {
		return []metrics.Sample{{Value: float64(e.negative.Len())}}
	})
	// Every configured repo has its series from the start, so that a
	// dashboard draws it before its first request.
	for _, repo := range e.cfg.Repos {
		e.m.inFlight.Set(0, repo.Name)
	}
	// The client counters are read from the tallies at scrape time: one set
	// of counters feeds the endpoint, the statistics and the dashboard.
	results := []Result{Hit, Miss, Stale, NotFound, Passthrough, Refused, Failed}
	r.Func("kissmirror_client_requests_total", "Client requests, by result.", "counter", []string{"repo", "format", "result"}, func() []metrics.Sample {
		counts := e.tallies.Snapshot()
		var out []metrics.Sample
		for _, repo := range e.cfg.Repos {
			c := counts[repo.Name]
			by := map[Result]int64{Hit: c.Hits, Miss: c.Misses, Stale: c.Stale, NotFound: c.NotFound, Passthrough: c.Passthrough, Refused: c.Denied, Failed: c.Errors}
			for _, result := range results {
				out = append(out, metrics.Sample{Labels: []string{repo.Name, repo.Format, string(result)}, Value: float64(by[result])})
			}
		}
		return out
	})
	r.Func("kissmirror_client_response_bytes_total", "Body bytes sent to clients, by source.", "counter", []string{"repo", "source"}, func() []metrics.Sample {
		counts := e.tallies.Snapshot()
		var out []metrics.Sample
		for _, repo := range e.cfg.Repos {
			c := counts[repo.Name]
			out = append(out,
				metrics.Sample{Labels: []string{repo.Name, "cache"}, Value: float64(c.BytesFromCache)},
				metrics.Sample{Labels: []string{repo.Name, "upstream"}, Value: float64(c.BytesFromUpstream)})
		}
		return out
	})
}

// Close refuses new work, cancels the downloads in progress and waits for
// them to end. The idle connections to the upstreams go with them: nothing
// the engine opened outlives it.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.cancel()
	e.wg.Wait()
	for _, c := range e.clients {
		c.CloseIdle()
	}
}

// Repo returns the enabled repo of that name, or nil.
func (e *Engine) Repo(name string) *config.Repo { return e.cfg.Repo(name) }

// Stamps returns the batch of access stamps, which the statistics worker
// drains into the index.
func (e *Engine) Stamps() *Stamps { return e.stamps }

// SetLowDisk switches the engine to pass-through for what it does not hold:
// a full disk must slow builds down, never break them (spec §10). Each change
// is announced, because it changes what the cache does.
//
// The engine sets the flag itself when a download fails with ENOSPC, before
// any watcher noticed; nothing in the engine ever clears it. Only the disk
// watch does, and it must look at free inodes as well as at free bytes
// (store.Usage reports both), or the flag flaps and every round raises two
// events.
func (e *Engine) SetLowDisk(low bool) {
	if e.lowDisk.Swap(low) == low {
		return
	}
	if low {
		e.event("warn", "", "", "the disk is nearly full: what is not held is proxied, not cached")
	} else {
		e.event("info", "", "", "the disk has room again: downloads are cached once more")
	}
}

func (e *Engine) client(repo string, up *config.Upstream) *upstream.Client {
	return e.clients[clientKey{repo, up.Name}]
}

// Delete removes an object and its index row, under the object's lock. It
// is how cleanup and purge delete, so that they never race a commit.
func (e *Engine) Delete(ctx context.Context, id store.ID) error {
	defer e.keys.Lock(id)()
	if err := e.store.Delete(ctx, id); err != nil {
		return err
	}
	e.indexed("delete", id, e.index.Delete(id.Repo, id.Upstream, id.Key))
	return nil
}

// Invalidate makes the next lookup of an object ask the upstream again, and
// keeps the copy for outages (spec §11.2).
func (e *Engine) Invalidate(ctx context.Context, id store.ID) error {
	defer e.keys.Lock(id)()
	m, err := e.store.Stat(ctx, id)
	if err != nil {
		return err
	}
	m.CheckedAt = time.Time{}
	return e.store.PutMeta(ctx, id, m)
}

// commit stores a finished temporary file and indexes it, under the
// object's lock.
func (e *Engine) commit(ctx context.Context, id store.ID, tmp *os.File, m *store.Meta) error {
	defer e.keys.Lock(id)()
	if err := e.store.Commit(ctx, id, tmp, m); err != nil {
		return err
	}
	e.indexed("upsert", id, e.index.Upsert(index.RowFromMeta(m, e.now())))
	return nil
}

// confirm records that the upstream confirmed a held object (a 304). A
// sidecar that cannot be rewritten is left alone: the object is still good,
// it will only be asked about again sooner.
//
// The caller's Meta is never touched: the stamp is moved on a copy, so that a
// rewrite that failed leaves no sidecar in memory that the store disagrees
// with. What the store holds is read back where it is needed (page.go).
func (e *Engine) confirm(ctx context.Context, id store.ID, m *store.Meta) {
	defer e.keys.Lock(id)()
	c := *m
	c.CheckedAt = e.now()
	if err := e.store.PutMeta(ctx, id, &c); err != nil && !errors.Is(err, store.ErrNotFound) {
		e.log.Warn("sidecar not refreshed", "id", id.String(), "err", err)
	}
}

// indexed logs and counts an index write error.
func (e *Engine) indexed(op string, id store.ID, err error) {
	if err != nil {
		e.m.indexErrors.Inc()
		e.log.Warn("index write failed", "op", op, "id", id.String(), "err", err)
	}
}

func (e *Engine) event(level, repo, up, format string, args ...any) {
	e.events.Add(metrics.Event{Level: level, Repo: repo, Upstream: up, Message: fmt.Sprintf(format, args...)})
}

// The engine's two tables of work in progress hold the types below. Their
// behaviour lives in fill.go and flight.go.

// source says where a fill gets its bytes and how they are described.
type source struct {
	client *upstream.Client
	url    string
	name   string      // what the negative cache is keyed on; empty for immutable files
	sha256 string      // the expected hash, "" when the index page gives none
	held   *store.Meta // the copy held, for a conditional request; nil for none
	meta   store.Meta  // Kind, Name and the default ContentType of the object
}

// fill is one download (spec §6.6). It belongs to no client: it runs on the
// engine's context, writes to a temporary file and publishes its progress.
// Every requester, the first included, is a reader of that file.
type fill struct {
	id  store.ID
	src source

	mu   sync.Mutex
	cond *sync.Cond // broadcast on every change below

	// Known once the upstream answered:
	started bool
	status  int // 200, 304, 404 or 410; 0 with err set when the upstream failed
	header  http.Header
	size    int64 // the upstream's Content-Length, -1 when unknown

	// Progress of a 200:
	rd      *os.File // the one descriptor every reader reads through, with ReadAt
	written int64
	done    bool
	err     error

	// refs counts the requests that hold the fill. It is taken with the
	// engine's table locked, so a request that found the fill can always
	// read its bytes: rd stays open until the fill is over and the last
	// holder let go, whether the file was committed, discarded, or could
	// not be stored at all.
	refs int
}

// flight is one request for a page, shared by every caller that wants the
// same page at the same time (spec §6.6, last paragraph).
type flight struct {
	done   chan struct{}
	status int
	page   *Page // for a 200
	err    error
}
```

Create `internal/cache/serve.go`:

```go
package cache

import (
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

const (
	// CacheHeader says how a request was answered; the formats set it on the
	// documents they render themselves.
	CacheHeader    = "X-KissMirror-Cache"
	immutableCache = "public, max-age=31536000, immutable"
	octetStream    = "application/octet-stream"
)

// clientClosedRequest is the status recorded for a client that went away
// before it was answered. Nothing is sent: there is nobody to send it to.
const clientClosedRequest = 499

// immutable reports whether objects of that kind never change once fetched
// (spec §6.2).
func immutable(k store.Kind) bool { return k == store.KindFile || k == store.KindMetadata }

// serveObject answers a request from the store (spec §6.7): Range support,
// the sha256 as ETag, conditional requests honoured. obj is handed to
// http.ServeContent as it is, an *os.File for the filesystem store, so that
// the bytes go out through sendfile.
func (e *Engine) serveObject(w http.ResponseWriter, r *http.Request, id store.ID, obj store.Object, m *store.Meta, res Result) Outcome {
	defer obj.Close()
	h := w.Header()
	h.Set("Content-Type", contentType(m.ContentType))
	h.Set("ETag", `"`+m.SHA256+`"`)
	h.Set(CacheHeader, string(res))
	var modified time.Time
	if immutable(m.Kind) {
		h.Set("Cache-Control", immutableCache)
	} else if t, err := http.ParseTime(m.LastModified); err == nil {
		modified = t // raw objects carry the upstream's Last-Modified and no Cache-Control
	}
	cw := &countingWriter{ResponseWriter: w}
	http.ServeContent(cw, r, "", modified, obj)
	e.stamps.Record(id, e.now())
	return Outcome{Result: res, Status: cw.status, Upstream: id.Upstream, Bytes: cw.n}
}

// serveHeld answers from the store. ok is false when the object is not
// there after all.
func (e *Engine) serveHeld(w http.ResponseWriter, r *http.Request, id store.ID, res Result) (Outcome, bool) {
	obj, m, err := e.store.Open(r.Context(), id)
	if err != nil {
		return Outcome{}, false
	}
	return e.serveObject(w, r, id, obj, m, res), true
}

func contentType(ct string) string {
	if ct == "" {
		return octetStream
	}
	return ct
}

// Fail answers with an error status and a one-line body. The formats use it
// for the answers they write themselves, so that every answer carries the
// cache header and is counted the same way.
func Fail(w http.ResponseWriter, status int, res Result, upstream, msg string) Outcome {
	w.Header().Set(CacheHeader, string(res))
	http.Error(w, msg, status)
	return Outcome{Result: res, Status: status, Upstream: upstream}
}

// refuseMethod answers 405 to anything but a GET or a HEAD, before the
// request reaches the store or an upstream. A refused method has no result:
// it is counted as a request and leaves the hit ratio alone.
func refuseMethod(w http.ResponseWriter, r *http.Request) (Outcome, bool) {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return Outcome{}, true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return Outcome{Status: http.StatusMethodNotAllowed}, false
}

// lastSegment is the file name of a key, what the deny list matches for a
// file (spec §6.5).
func lastSegment(key string) string {
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[i+1:]
	}
	return key
}
```

Create `internal/cache/passthrough.go`:

```go
package cache

import (
	"io"
	"net/http"

	"github.com/jonhicks/kissmirror/internal/upstream"
)

// Headers of the client's request that a pass-through forwards, and headers
// of the upstream's answer that it relays.
var (
	forwardedHeaders = []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since"}
	// Content-Encoding is relayed because a pass-through hands the client the
	// upstream's own bytes: the framing of those bytes goes with them, or the
	// client cannot decode what it is given.
	relayedHeaders = []string{"Content-Type", "Content-Encoding", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"}
)

// passthrough proxies one request to the upstream without caching it: a
// Range or a HEAD for an object that is not cached, an object that cannot be
// stored, or a disk that is nearly full (spec §6.6, §10). It returns the
// upstream's status, 0 when the upstream could not be reached; in that case
// nothing was written.
//
// The status and the headers are relayed before the body is known to be
// whole, which is what a proxy does. A body that then breaks drops the
// connection, so an HTTP/1.1 client sees a truncated answer; a client below
// HTTP/1.1 whose answer carries no length cannot tell, and nothing here can
// change that — the upstream's framing is the client's only evidence.
func (e *Engine) passthrough(w http.ResponseWriter, r *http.Request, c *upstream.Client, rawurl string) (Outcome, int) {
	header := http.Header{}
	for _, k := range forwardedHeaders {
		if v := r.Header.Get(k); v != "" {
			header.Set(k, v)
		}
	}
	resp, err := c.Fetch(r.Context(), r.Method, rawurl, header)
	if err != nil {
		return Outcome{}, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone || resp.StatusCode >= 500 {
		// Nothing relays this body; a bounded drain gives the connection back.
		upstream.Drain(resp.Body)
		return Outcome{}, resp.StatusCode // the caller decides: next candidate, 404 or 502
	}
	h := w.Header()
	for _, k := range relayedHeaders {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set(CacheHeader, string(Passthrough))
	cw := &countingWriter{ResponseWriter: w}
	cw.WriteHeader(resp.StatusCode)
	if r.Method != http.MethodHead {
		if _, err := io.Copy(cw, resp.Body); err != nil {
			// The declared length was not delivered: the connection is
			// dropped, so that the client sees a truncated answer, not a
			// short file.
			return Outcome{Result: Passthrough, Status: resp.StatusCode, Upstream: c.Upstream.Name, Bytes: cw.n, abort: true}, resp.StatusCode
		}
	}
	return Outcome{Result: Passthrough, Status: resp.StatusCode, Upstream: c.Upstream.Name, Bytes: cw.n}, resp.StatusCode
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): the engine core, serving from the store and pass-through"
```

---

### Task 12: Engine: fills and immutable files

The heart of the engine (spec §6.6). A **fill** is one download: keyed by object, started by the first request that needs it, joined by every other (counted as coalesced). It runs on the engine's context, so a client that leaves never aborts it. It waits for one of the upstream's `max_downloads` slots, unless the breaker is open. It publishes the upstream's answer before it touches the disk, then writes to a temporary file and broadcasts its progress; every requester reads the growing file through **one shared descriptor** and is woken by the broadcasts, never by polling. References are taken with the engine's table locked, and the fill leaves the table before it is marked done: a request that found the fill can always read its bytes, whether the file was committed, discarded, or could not be stored. On success the fill verifies the expected hash, commits under the object's lock, and applies the consequences of the answer once (a 404 deletes the held copy and feeds the negative cache). A local failure (a full disk) is not an upstream failure: readers that were sent nothing pass their request through, and `ENOSPC` switches the engine to low-disk mode. `ServeFile` serves an immutable file: from the store, or through a fill; its `Resolve` is called only on a miss, so a hit never reads a page; its errors become answers (`ErrNotFound` 404, `ErrDenied` 403, `ErrClosed` 503, a client that left 499 with no result, anything else 502). HEAD, Range, low disk and paths that cannot be stored are passed through. No response header is written before the first bytes exist, so a failure before that is a clean 502.

**Files:**
- Create: `internal/cache/fill.go`
- Create: `internal/cache/file.go`
- Test: `internal/cache/file_test.go`

**Interfaces:**
- Consumes: Task 11.
- Produces: `type FileRequest struct{ Repo *config.Repo; Upstream *config.Upstream; Key string; Kind store.Kind; Package, ContentType string; Resolve func(ctx context.Context) (url, sha256 string, err error) }`; `(*Engine).ServeFile(w http.ResponseWriter, r *http.Request, q FileRequest) Outcome` (checks the method, the deny list and the pin itself). Package-private, used by Tasks 13 and 14: `e.startFill`, `(*fill).release`, `waitStarted`, `waitDone`, `e.streamFill`, `e.mustPassThrough`, `e.finish`, `clientClosedRequest`.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/file_test.go`:

```go
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var wheelID = store.ID{Repo: "tools", Upstream: "up", Key: "files/pkg/pkg-1.0.whl"}

// /file/<upstream>/<name>?sha256=<hex> is an immutable file of the package
// "pkg". resolves counts the calls to Resolve, which a hit must never make.
var resolves atomic.Int32

func init() {
	testRoutes["/file/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, name, _ := strings.Cut(rest, "/")
		up := g.upstream(upName)
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) {
				resolves.Add(1)
				return up.URL + "files/" + name, r.URL.Query().Get("sha256"), nil
			},
		})
	}
}

func TestFileMissThenHit(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("wheel bytes ", 1000)
	g.ups["up"].serve("/files/pkg-1.0.whl", body)
	path := "/file/up/pkg-1.0.whl?sha256=" + strings.ToUpper(sum(body)) // the hash is compared without case
	before := resolves.Load()

	resp, got := g.prime(path, wheelID)
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("first: %d, %q, %d bytes", resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
	}
	if resp.Header.Get("Cache-Control") != immutableCache || resp.ContentLength != int64(len(body)) {
		t.Errorf("miss headers: %v", resp.Header)
	}
	if g.ups["up"].lastRequest().Header.Get("Accept-Encoding") != "identity" {
		t.Error("a fill must ask for the bytes as they are stored upstream")
	}

	resp, got = g.mustGet(path)
	if got != body || resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("ETag") != `"`+sum(body)+`"` ||
		resp.Header.Get("Cache-Control") != immutableCache || resp.Header.Get("Content-Type") != "application/x-test" {
		t.Fatalf("second: %v", resp.Header)
	}
	if n := g.ups["up"].hitsOf("/files/pkg-1.0.whl"); n != 1 {
		t.Fatalf("the upstream was asked %d times", n)
	}
	if n := resolves.Load() - before; n != 1 {
		t.Errorf("the file was resolved %d times: a hit must never read a page", n)
	}

	m, err := g.st.Stat(ctx, wheelID)
	if err != nil || m.Kind != store.KindFile || m.Name != "pkg" || m.SHA256 != sum(body) || !strings.HasSuffix(m.URL, "/files/pkg-1.0.whl") {
		t.Fatalf("sidecar %+v, %v", m, err)
	}
	if row, ok, _ := g.ix.Get("tools", "up", wheelID.Key); !ok || row.Size != int64(len(body)) {
		t.Errorf("index row %+v, %v", row, ok)
	}
	want := metrics.Counts{
		ClientRequests: 2, Hits: 1, Misses: 1, UpstreamRequests: 1,
		BytesFromCache: int64(len(body)), BytesFromUpstream: int64(len(body)), BytesFetched: int64(len(body)),
	}
	if got := g.counts(2); got != want {
		t.Errorf("tallies %+v\nwant    %+v", got, want)
	}
	if stamps := g.eng.Stamps().Drain(); len(stamps) != 1 || stamps[0].Hits != 2 {
		t.Errorf("every served object records an access stamp, the miss included: %+v", stamps)
	}

	// A conditional request for a held object costs no bytes.
	resp, got = g.mustGet(path, "If-None-Match", `"`+sum(body)+`"`)
	if resp.StatusCode != http.StatusNotModified || got != "" {
		t.Errorf("conditional: %d, %d bytes", resp.StatusCode, len(got))
	}
}

// Fifty requesters for one uncached file: one download, and every one of
// them receives bytes before the download is over.
func TestFiftyRequestersOneDownload(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	half := strings.Repeat("x", 64<<10)
	release := make(chan struct{})
	g.ups["up"].handle("/files/big.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "131072")
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, half)
	})

	const clients = 50
	var gotFirstHalf, done sync.WaitGroup
	var failures atomic.Int32
	for i := 0; i < clients; i++ {
		gotFirstHalf.Add(1)
		done.Add(1)
		go func() {
			defer done.Done()
			resp, err := http.Get(g.front.URL + "/file/up/big.whl")
			if err != nil {
				failures.Add(1)
				gotFirstHalf.Done()
				return
			}
			defer resp.Body.Close()
			buf := make([]byte, len(half))
			_, err = io.ReadFull(resp.Body, buf) // arrives while the upstream is still holding the rest
			gotFirstHalf.Done()
			rest, err2 := io.ReadAll(resp.Body)
			if err != nil || err2 != nil || string(buf)+string(rest) != half+half {
				failures.Add(1)
			}
		}()
	}
	gotFirstHalf.Wait()
	close(release)
	done.Wait()
	if failures.Load() != 0 {
		t.Fatalf("%d clients failed", failures.Load())
	}
	if n := g.ups["up"].hitsOf("/files/big.whl"); n != 1 {
		t.Fatalf("%d upstream downloads, want exactly one", n)
	}
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "files/pkg/big.whl")) })
	if c := g.counts(clients); c.Misses != clients || c.BytesFetched != int64(2*len(half)) {
		t.Errorf("tallies %+v", c)
	}
}

// A client that gives up never aborts the download: the next client finds
// the object in the store.
func TestAClientThatGivesUp(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first part, ")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "second part")
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadFull(resp.Body, make([]byte, 5))
	cancel() // the client goes away in the middle of the body
	resp.Body.Close()
	close(release)

	id := rawID("up", "files/pkg/slow.whl")
	eventually(t, "the download to finish without its client", func() bool { return g.held(id) })
	resp2, body := g.mustGet("/file/up/slow.whl")
	if body != "first part, second part" || resp2.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/files/slow.whl") != 1 {
		t.Fatalf("%q, %s, %d downloads", body, resp2.Header.Get(CacheHeader), g.ups["up"].hitsOf("/files/slow.whl"))
	}
}

// An upstream that breaks in the middle of a body, whether or not it
// declared a length: the client sees a broken transfer, nothing is cached,
// nothing is left in tmp/.
func TestUpstreamBreaksMidBody(t *testing.T) {
	for _, withLength := range []bool{true, false} {
		name := "declared length"
		if !withLength {
			name = "unknown length"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
				if withLength {
					w.Header().Set("Content-Length", "1000")
				}
				io.WriteString(w, "only the beginning")
				w.(http.Flusher).Flush()
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
			})
			// The client sees a broken transfer, or a clean 502 when the
			// download failed before the first byte was sent: never a short
			// body that looks complete.
			resp, body, err := g.getOnce("/file/up/cut.whl")
			if err == nil && resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status %d, body %q", resp.StatusCode, body)
			}
			if g.held(rawID("up", "files/pkg/cut.whl")) {
				t.Fatal("a broken download must not be cached")
			}
			eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
			g.settle() // so that the next request cannot join the fill that failed
			g.getOnce("/file/up/cut.whl")
			if n := g.ups["up"].hitsOf("/files/cut.whl"); n != 2 {
				t.Errorf("a failed download is not remembered: %d requests", n)
			}
		})
	}
}

func TestHashMismatchIsNeverCached(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	sent := "not what the index promised"
	g.ups["up"].serve("/files/evil.whl", sent)
	resp, body, err := g.getOnce("/file/up/evil.whl?sha256=" + sum("what the index promised"))
	// Three answers are right, depending on how far the download had got when
	// this client reached it: a clean 502 if it had been sent nothing, a
	// broken transfer if it had, or the bytes the upstream sent, which do not
	// match the hash that was asked for. It is never handed a body that looks
	// right, and nothing is cached.
	switch {
	case err != nil:
	case resp.StatusCode == http.StatusBadGateway && body != sent:
	case resp.StatusCode == http.StatusOK && body == sent:
	default:
		t.Fatalf("status %d, body %q, err %v", resp.StatusCode, body, err)
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	if g.held(rawID("up", "files/pkg/evil.whl")) {
		t.Fatal("a download with the wrong hash must never enter the cache")
	}
	eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
	ev := g.events.Recent()
	if len(ev) != 1 || ev[0].Level != "warn" || !strings.Contains(ev[0].Message, "hash mismatch") {
		t.Errorf("events: %+v", ev)
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_hash_mismatch_total{repo="tools",upstream="up"} 1`) {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// An upstream is read, never written: anything but a GET or a HEAD is
// refused before the store or the upstream is touched.
func TestFileRefusesOtherMethods(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	for _, method := range []string{http.MethodDelete, http.MethodPost, http.MethodPut} {
		resp, _, _ := g.do(method, "/file/up/pkg-1.0.whl")
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
			t.Fatalf("%s: %d, Allow %q", method, resp.StatusCode, resp.Header.Get("Allow"))
		}
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
	// A refused method is a request with no result: the hit ratio is left
	// alone.
	c := g.counts(3)
	if c.ClientRequests != 3 || c.Hits+c.Misses+c.Stale+c.NotFound+c.Passthrough+c.Denied+c.Errors != 0 {
		t.Errorf("tallies %+v", c)
	}
}

// The deny list and the pins are checked again by the engine: a hand-made
// URL must not get past what the format checked (spec §6.5, §8.4).
func TestFileChecksTheDenyListAndThePins(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"*.exe"}
	g.ups["up"].serve("/files/setup.exe", "binary")
	resp, _ := g.mustGet("/file/up/setup.exe")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" {
		t.Fatalf("the file name is matched against the deny list: %d", resp.StatusCode)
	}
	g.repo.Deny = nil
	g.repo.Upstreams[0].Names = []string{"other-*"} // "pkg" is no longer this upstream's
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	resp, _ = g.mustGet("/file/up/pkg-1.0.whl")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("an upstream that does not serve the package: %d", resp.StatusCode)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
}

// /resolve/<how> is a file whose Resolve fails.
func init() {
	testRoutes["/resolve/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		err := errors.New("the page could not be parsed")
		switch rest {
		case "notfound":
			err = ErrNotFound
		case "denied":
			err = ErrDenied
		}
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return "", "", err },
		})
	}
}

func TestResolveFailures(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	for path, want := range map[string]int{"notfound": 404, "denied": 403, "broken": 502} {
		if resp, _ := g.mustGet("/resolve/" + path); resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// A fill follows a redirect to the storage host the upstream names.
func TestAFillFollowsARedirectToAnotherHost(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "the real bytes")
	}))
	defer storage.Close()
	g.ups["up"].handle("/files/moved.whl", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, storage.URL+"/signed/moved.whl", http.StatusFound)
	})
	id := rawID("up", "files/pkg/moved.whl")
	resp, body := g.prime("/file/up/moved.whl", id)
	if body != "the real bytes" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	if resp, body := g.mustGet("/file/up/moved.whl"); body != "the real bytes" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// A disk with no room left is a failure of this side, never of the upstream:
// the client is served by pass-through, and nothing is blamed on the
// upstream (spec §13.1).
func TestAFullDiskIsNotAnUpstreamFailure(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := "0123456789"
	g.ups["up"].serve("/files/pkg-1.0.whl", body)
	g.eng.store = fullStore{g.eng.store}
	resp, got := g.mustGet("/file/up/pkg-1.0.whl?sha256=" + sum(body))
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, got, resp.Header.Get(CacheHeader))
	}
	if g.held(wheelID) {
		t.Error("nothing can be cached while the disk is full")
	}
	c := g.counts(1)
	if c.Errors != 0 || c.UpstreamErrors != 0 || g.eng.client("tools", g.upstream("up")).BreakerOpen() {
		t.Errorf("a local failure must not be blamed on the upstream: %+v", c)
	}
	if !g.eng.lowDisk.Load() {
		t.Error("a store that reports ENOSPC switches the engine to pass-through")
	}
}

// A client below HTTP/1.1 has neither a length nor chunking to tell a short
// body from a complete one: it waits for the whole object.
func TestHTTP10AndAnUnknownLength(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("b", 5000)) // no length: the flush makes it chunked
		w.(http.Flusher).Flush()
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	resp, body, err := g.getHTTP10("/file/up/cut.whl")
	if err == nil && resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("an HTTP/1.0 client was handed %d with %d bytes and no way to know", resp.StatusCode, len(body))
	}
	g.ups["up"].handle("/files/ok.whl", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "comp")
		w.(http.Flusher).Flush()
		io.WriteString(w, "lete")
	})
	resp, body, err = g.getHTTP10("/file/up/ok.whl")
	if err != nil || resp.StatusCode != 200 || body != "complete" {
		t.Fatalf("a complete object: %d %q %v", resp.StatusCode, body, err)
	}
}

// A client that leaves before it was sent anything is a request with no
// result: it must not count as a miss.
func TestAClientThatLeavesHasNoResult(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release, arrived := make(chan struct{}), make(chan struct{})
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
		io.WriteString(w, "x")
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	c := g.counts(1)
	close(release)
	if c.ClientRequests != 1 || c.Misses != 0 || c.Errors != 0 {
		t.Errorf("tallies %+v", c)
	}
	var b strings.Builder
	g.reg.WriteText(&b)
	if !strings.Contains(b.String(), `kissmirror_client_request_duration_seconds_count{repo="tools",result="none"} 1`) {
		t.Errorf("metrics:\n%s", b.String())
	}
}

func TestFileNotFoundUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	resp, _ := g.mustGet("/file/up/absent.whl")
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(CacheHeader) != "notfound" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	g.ups["up"].setDown(true)
	resp, _ = g.mustGet("/file/up/other.whl")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if c := g.counts(2); c.NotFound != 1 || c.Errors != 1 {
		t.Errorf("tallies %+v", c)
	}
}

// A Range or a HEAD for an object that is not cached goes to the upstream
// unchanged and is not cached; on a cached object it is served locally.
func TestRangeAndHeadOnAMiss(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")

	resp, body := g.mustGet("/file/up/pkg-1.0.whl", "Range", "bytes=2-4")
	if resp.StatusCode != http.StatusPartialContent || body != "234" || resp.Header.Get(CacheHeader) != "passthrough" ||
		resp.Header.Get("Content-Range") != "bytes 2-4/10" {
		t.Fatalf("range on a miss: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	if g.ups["up"].lastRequest().Header.Get("Range") != "bytes=2-4" {
		t.Error("the Range header must reach the upstream unchanged")
	}
	resp, _, _ = g.do(http.MethodHead, "/file/up/pkg-1.0.whl")
	if resp.StatusCode != 200 || resp.Header.Get(CacheHeader) != "passthrough" || resp.ContentLength != 10 {
		t.Fatalf("HEAD on a miss: %d %v", resp.StatusCode, resp.Header)
	}
	if g.ups["up"].lastRequest().Method != http.MethodHead || g.held(wheelID) {
		t.Fatal("a HEAD must not start a download")
	}
	resp, _ = g.mustGet("/file/up/absent.whl", "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("range on something the upstream lacks: %d", resp.StatusCode)
	}

	g.prime("/file/up/pkg-1.0.whl", wheelID) // now it is cached
	before := g.ups["up"].hitsOf("/files/pkg-1.0.whl")
	resp, body = g.mustGet("/file/up/pkg-1.0.whl", "Range", "bytes=7-")
	if resp.StatusCode != http.StatusPartialContent || body != "789" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("range on a hit: %d %q", resp.StatusCode, body)
	}
	resp, _, _ = g.do(http.MethodHead, "/file/up/pkg-1.0.whl")
	if resp.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/files/pkg-1.0.whl") != before {
		t.Error("a cached object answers Range and HEAD locally")
	}
	c := g.counts(6)
	if c.Passthrough != 2 || c.BytesFromCache != 3 || c.BytesFromUpstream != 3+10 {
		t.Errorf("tallies %+v (a range counts the bytes that were sent, not the size of the file)", c)
	}
}

func TestLowDiskPassesThrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", "0123456789")
	g.eng.SetLowDisk(true)
	resp, body := g.mustGet("/file/up/pkg-1.0.whl")
	if body != "0123456789" || resp.Header.Get(CacheHeader) != "passthrough" || g.held(wheelID) {
		t.Fatalf("%q %s held=%v", body, resp.Header.Get(CacheHeader), g.held(wheelID))
	}
	g.eng.SetLowDisk(false)
	if resp, _ := g.mustGet("/file/up/pkg-1.0.whl"); resp.Header.Get(CacheHeader) != "miss" {
		t.Error("caching resumes when the disk has room again")
	}
}

// At most max_downloads fills run per upstream; the others wait. The proof
// that they wait is that all four fills exist while only two of them have
// reached the upstream.
func TestMaxDownloads(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Upstreams[0].MaxDownloads = 2
	g.eng.slots[clientKey{"tools", "up"}] = make(chan struct{}, 2)
	var running, peak atomic.Int32
	release := make(chan struct{})
	names := []string{"a", "b", "c", "d"}
	for _, name := range names {
		g.ups["up"].handle("/files/"+name, func(w http.ResponseWriter, r *http.Request) {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-release
			running.Add(-1)
			io.WriteString(w, "x")
		})
	}
	var wg sync.WaitGroup
	for _, name := range names {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			g.get("/file/up/" + name)
		}(name)
	}
	eventually(t, "four downloads to be queued and two to run", func() bool {
		g.eng.mu.Lock()
		queued := len(g.eng.fills)
		g.eng.mu.Unlock()
		return queued == len(names) && running.Load() == 2
	})
	if n := g.ups["up"].totalHits(); n != 2 {
		t.Fatalf("%d downloads reached the upstream while the two slots were taken", n)
	}
	close(release)
	wg.Wait()
	if peak.Load() != 2 {
		t.Fatalf("%d downloads ran at once, want at most 2", peak.Load())
	}
}

func TestCloseCancelsDownloads(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].handle("/files/never.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "a start")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	errs := make(chan error, 1)
	go func() {
		_, _, err := g.get("/file/up/never.whl")
		errs <- err
	}()
	eventually(t, "the download to start", func() bool { return g.ups["up"].hitsOf("/files/never.whl") == 1 })
	closed := make(chan struct{})
	go func() { g.eng.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close must cancel the downloads in progress")
	}
	if err := <-errs; err == nil {
		t.Error("the reader of a cancelled download must see a broken transfer")
	}
	if !g.tmpIsEmpty() {
		t.Error("a download that Close cancelled leaves nothing in tmp/")
	}
	// Once the engine is closed no new fill starts: the request is refused,
	// it does not hang.
	resp, _ := g.mustGet("/file/up/never.whl")
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("after Close: %d", resp.StatusCode)
	}
}

// The whole hit path keeps sendfile, from the entry point down.
func TestTheHitPathKeepsSendfile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/pkg-1.0.whl", strings.Repeat("x", 1<<16))
	g.prime("/file/up/pkg-1.0.whl", wheelID)

	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	g.route(spy, httptest.NewRequest(http.MethodGet, "/file/up/pkg-1.0.whl", nil))
	src := spy.source
	if lr, ok := src.(*io.LimitedReader); ok {
		src = lr.R
	}
	if _, ok := src.(*os.File); !ok {
		t.Fatalf("the response writer was given a %T, not the file: sendfile is lost", spy.source)
	}
	if spy.Body.Len() != 1<<16 {
		t.Errorf("body of %d bytes", spy.Body.Len())
	}
}

// commitFails is a store whose commits fail for good: a quota, a permission,
// an I/O error under objects/ — anything that ENOSPC's pass-through does not
// heal.
type commitFails struct{ store.Store }

func (c commitFails) Commit(_ context.Context, _ store.ID, tmp *os.File, _ *store.Meta) error {
	store.Discard(tmp)
	return &os.PathError{Op: "rename", Path: "objects/x", Err: syscall.EDQUOT}
}

// A commit that fails must not break the readers: every byte reached the
// temporary file and was verified, and they read through a descriptor that
// follows it. Nothing is cached, so every request downloads again.
func TestACommitThatFailsStillServesTheReaders(t *testing.T) {
	for _, withLength := range []bool{true, false} {
		name := "declared length"
		if !withLength {
			name = "unknown length"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			var mu sync.Mutex
			var aborts int
			g.eng.onRequest = func(_ *http.Request, _ string, o Outcome, _ time.Duration) {
				mu.Lock()
				if o.Aborted() {
					aborts++
				}
				mu.Unlock()
			}
			body := strings.Repeat("z", 9000)
			g.ups["up"].handle("/files/c.whl", func(w http.ResponseWriter, r *http.Request) {
				if withLength {
					w.Header().Set("Content-Length", formatInt(int64(len(body))))
				}
				io.WriteString(w, body[:4000])
				w.(http.Flusher).Flush()
				io.WriteString(w, body[4000:])
			})
			g.eng.store = commitFails{g.eng.store}
			const requests = 3
			for i := 0; i < requests; i++ {
				resp, got, err := g.get("/file/up/c.whl?sha256=" + sum(body))
				if err != nil || resp.StatusCode != 200 || got != body {
					t.Fatalf("request %d: status %d, %d of %d bytes, err %v", i+1, resp.StatusCode, len(got), len(body), err)
				}
				g.settle()
			}
			if g.held(rawID("up", "files/pkg/c.whl")) {
				t.Error("a commit that failed must cache nothing")
			}
			if n := g.ups["up"].hitsOf("/files/c.whl"); n != requests {
				t.Errorf("%d downloads for %d requests", n, requests)
			}
			g.counts(requests)
			mu.Lock()
			defer mu.Unlock()
			if aborts != 0 {
				t.Errorf("%d transfers were aborted although every byte was there", aborts)
			}
		})
	}
}

// Every request reaches the hook, whatever became of it: a transfer that was
// aborted halfway, a method that was refused, a client that left. This is
// what Plan C's request log is built on.
func TestTheHookSeesEveryKindOfRequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var mu sync.Mutex
	var seen []string
	var bytes []int64
	g.eng.onRequest = func(r *http.Request, repo string, o Outcome, took time.Duration) {
		mu.Lock()
		seen = append(seen, fmt.Sprintf("%s repo=%s result=%q status=%d aborted=%v", r.Method, repo, o.Result, o.Status, o.Aborted()))
		bytes = append(bytes, o.Bytes)
		mu.Unlock()
	}
	// 1. a transfer the upstream cut after the client had part of it. The
	// upstream waits for the client to hold those bytes, so that this is the
	// aborted case and not a download that failed before anything was sent.
	const half = 5000
	cut := make(chan struct{})
	g.ups["up"].handle("/files/cut.whl", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(2*half))
		io.WriteString(w, strings.Repeat("b", half))
		w.(http.Flusher).Flush()
		<-cut
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	resp, err := http.Get(g.front.URL + "/file/up/cut.whl")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, half)); err != nil {
		t.Fatalf("the first half must reach the client: %v", err)
	}
	close(cut)
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the client must see a broken transfer")
	}
	resp.Body.Close()
	// 2. a method that is refused.
	g.do(http.MethodPost, "/file/up/cut.whl")
	// 3. a client that leaves before it was sent anything.
	release, arrived := make(chan struct{}), make(chan struct{})
	defer close(release)
	g.ups["up"].handle("/files/slow.whl", func(w http.ResponseWriter, r *http.Request) {
		close(arrived)
		<-release
	})
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/file/up/slow.whl", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	g.counts(3)

	mu.Lock()
	defer mu.Unlock()
	want := []string{
		`GET repo=tools result="miss" status=200 aborted=true`,
		`POST repo=tools result="" status=405 aborted=false`,
		`GET repo=tools result="" status=499 aborted=false`,
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("the hook saw\n%q\nwant\n%q", seen, want)
	}
	if len(bytes) == 3 && (bytes[0] != half || bytes[1] != 0 || bytes[2] != 0) {
		t.Errorf("body bytes %v: the aborted transfer sent what the client received, the others nothing", bytes)
	}
}

// The deny list of a repo covers the metadata of a file it names, even when
// the entry is written for the distribution itself.
func TestMetadataIsDeniedWithItsFile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"evil-*.whl"}
	g.ups["up"].serve("/files/evil-1.0.whl.metadata", "the metadata")
	testRoutes["/meta/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		up := g.upstream("up")
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: up, Key: "files/pkg/" + rest, Kind: store.KindMetadata, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return up.URL + "files/" + rest, "", nil },
		})
	}
	resp, _ := g.mustGet("/meta/evil-1.0.whl.metadata")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d requests reached the upstream", n)
	}
}

// /resolve/late is a file whose Resolve waits for the client to leave.
func TestAClientThatLeavesDuringResolve(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	arrived := make(chan struct{})
	here := sync.OnceFunc(func() { close(arrived) }) // the route outlives the test
	testRoutes["/late/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/late.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(rctx context.Context) (string, string, error) {
				here()
				<-rctx.Done() // the page the format is reading never arrives
				return "", "", errors.New("the page could not be read")
			},
		})
	}
	cctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/late/x", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-arrived
	cancel()
	<-done
	c := g.counts(1)
	if c.ClientRequests != 1 || c.Errors != 0 {
		t.Errorf("a client that left while its file was being located is not an error: %+v", c)
	}
}

// A Resolve that gives up because the engine is closing is a 503, not a 502:
// it says "come back", not "the upstream is broken".
func TestResolveWhileClosingIsATemporaryRefusal(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	testRoutes["/closing/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeFile(w, r, FileRequest{
			Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.whl", Kind: store.KindFile, Package: "pkg",
			Resolve: func(context.Context) (string, string, error) { return "", "", ErrClosed },
		})
	}
	if resp, _ := g.mustGet("/closing/x"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("%d", resp.StatusCode)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `g.eng.ServeFile undefined` and `undefined: FileRequest`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/fill.go`:

```go
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// copyBuffer is the size of the buffers that move a download to the
// temporary file and from there to the readers (spec §6.6).
const copyBuffer = 1 << 20

var buffers = sync.Pool{New: func() any { b := make([]byte, copyBuffer); return &b }}

// errLocal marks a failure of this side of the download — no temporary file,
// no room on disk, a commit that failed — as opposed to a failure of the
// upstream. A reader that has not been sent anything yet goes to the upstream
// itself instead: a full disk must never make the cache serve a stale copy,
// or move a lookup to the next upstream.
var errLocal = errors.New("cache: the download could not be stored")

// startFill returns the fill in progress for id, or starts one, and takes a
// reference on it that the caller gives back with release. It returns no fill
// and no error when the caller must look at the store again: a fill that just
// finished is no longer in the table, and what it left has to be looked at
// before anything is downloaded twice.
func (e *Engine) startFill(id store.ID, src source) (*fill, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, ErrClosed
	}
	if f := e.fills[id]; f != nil {
		e.m.coalesced.Inc(id.Repo)
		f.mu.Lock()
		f.refs++
		f.mu.Unlock()
		return f, nil
	}
	// Nothing is downloading it: what the caller saw in the store can be one
	// version old, because the fill that replaced it has just left the table.
	m, err := e.store.Stat(e.ctx, id)
	switch {
	case src.held == nil && err == nil:
		return nil, nil // it is there now
	case src.held != nil && (err != nil || !sameCopy(m, src.held)):
		return nil, nil // it changed, or it went
	}
	f := &fill{id: id, src: src, size: -1, refs: 1}
	f.cond = sync.NewCond(&f.mu)
	e.fills[id] = f
	e.wg.Add(1)
	go e.runFill(f)
	return f, nil
}

// sameCopy reports whether two sidecars describe the same version of an
// object: a download that replaced it, or a 304 that confirmed it, moves one
// of the two stamps.
func sameCopy(a, b *store.Meta) bool {
	return a.FetchedAt.Equal(b.FetchedAt) && a.CheckedAt.Equal(b.CheckedAt)
}

// release gives back the reference of startFill.
func (f *fill) release() {
	f.mu.Lock()
	f.refs--
	f.closeIfOver()
	f.mu.Unlock()
}

// closeIfOver closes the shared descriptor once nobody can need it. The
// caller holds f.mu.
func (f *fill) closeIfOver() {
	if f.done && f.refs == 0 && f.rd != nil {
		f.rd.Close()
		f.rd = nil
	}
}

// runFill downloads, verifies and commits. It never retries: clients do.
func (e *Engine) runFill(f *fill) {
	defer e.wg.Done()
	e.m.inFlight.Add(1, f.id.Repo)
	defer e.m.inFlight.Add(-1, f.id.Repo)

	err := e.download(f)

	// The fill leaves the table first: from here on nobody can join it, so
	// the count of its holders can only go down.
	e.mu.Lock()
	delete(e.fills, f.id)
	e.mu.Unlock()

	f.mu.Lock()
	f.started, f.done, f.err = true, true, err
	f.closeIfOver()
	f.cond.Broadcast()
	f.mu.Unlock()
}

func (e *Engine) download(f *fill) error {
	// An upstream whose breaker is open is not worth a download slot: the
	// answer is known before the queue.
	if f.src.client.Blocked() {
		return upstream.ErrBreakerOpen
	}
	// At most max_downloads fills run per upstream; the others wait.
	slots := e.slots[clientKey{f.id.Repo, f.id.Upstream}]
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-e.ctx.Done():
		return e.ctx.Err()
	}
	if f.src.client.Blocked() { // it may have opened while this fill waited
		return upstream.ErrBreakerOpen
	}

	header := http.Header{}
	if f.src.held != nil {
		if f.src.held.ETag != "" {
			header.Set("If-None-Match", f.src.held.ETag)
		}
		if f.src.held.LastModified != "" {
			header.Set("If-Modified-Since", f.src.held.LastModified)
		}
	}
	resp, err := f.src.client.Fetch(e.ctx, http.MethodGet, f.src.url, header)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusOK {
		defer resp.Body.Close()
		if f.src.name != "" {
			e.negative.Forget(f.id.Repo, f.id.Upstream, f.src.name)
		}
		return e.receive(f, resp)
	}
	// What is left of an answer nobody reads keeps the connection from being
	// reused; a bounded drain gets it back.
	defer func() {
		upstream.Drain(resp.Body)
		resp.Body.Close()
	}()
	switch {
	case resp.StatusCode == http.StatusNotModified && f.src.held != nil:
		e.confirm(e.ctx, f.id, f.src.held)
		f.answered(resp)
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		// The consequences of a "not found" are drawn once, here, before the
		// fill leaves the table: every reader would otherwise delete the same
		// object and write the same negative entry.
		e.notFound(f.id, f.src.name, f.src.held != nil)
		f.answered(resp)
		return nil
	}
	return fmt.Errorf("cache: %s answered %d for %s", f.id.Upstream, resp.StatusCode, f.id.Key)
}

// notFound records that the upstream does not have the object: a copy that
// is held goes, because an upstream 404 is an answer, not an outage. It runs
// on the engine's context, so a client that leaves cannot abort it.
func (e *Engine) notFound(id store.ID, name string, held bool) {
	if held {
		if err := e.Delete(e.ctx, id); err != nil {
			e.log.Warn("delete after a 404", "id", id.String(), "err", err)
		}
	}
	if name != "" { // immutable files have no negative cache
		e.negative.Put(id.Repo, id.Upstream, name, e.now())
	}
}

// answered publishes an answer that carries no body to download.
func (f *fill) answered(resp *http.Response) {
	f.mu.Lock()
	f.started, f.status, f.header = true, resp.StatusCode, resp.Header
	f.cond.Broadcast()
	f.mu.Unlock()
}

// local marks a failure of this side of the download. A disk with no room
// left switches the engine to pass-through straight away, before the watcher
// notices.
func (e *Engine) local(f *fill, err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		e.SetLowDisk(true)
	}
	return fmt.Errorf("%w: %s: %w", errLocal, f.id.Key, err)
}

// receive copies the body of a 200 to a temporary file, publishing its
// progress, then verifies and commits it.
func (e *Engine) receive(f *fill, resp *http.Response) error {
	// Fetch asked for identity, so nothing decoded this body: an upstream that
	// answered with an encoding all the same (a storage object that carries
	// Content-Encoding metadata, some CDNs) is sending bytes that are not the
	// object. Storing them would put the encoded bytes under a sidecar that
	// describes the object, on disk and on the wire, and there is no field to
	// say otherwise yet. They are refused before anything is published, so that
	// the readers get a clean 502 and nothing is written; a pass-through, which
	// relays the bytes as they came, relays the header with them. It is not an
	// upstream failure — the upstream answered — and not a local one: the body
	// is drained and closed like any other nobody reads.
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		upstream.Drain(resp.Body)
		e.event("warn", f.id.Repo, f.id.Upstream, "%s answered with Content-Encoding %q for %s, which cannot be stored", f.id.Upstream, enc, f.id.Key)
		return fmt.Errorf("cache: %s: the upstream answered with Content-Encoding %q, which cannot be stored", f.id.Key, enc)
	}
	// The upstream's answer is published before anything local is tried, so
	// that a failure of this side is never taken for a failure of the
	// upstream. Nothing is sent to a client before the first bytes exist.
	f.mu.Lock()
	f.started, f.status, f.header, f.size = true, http.StatusOK, resp.Header, resp.ContentLength
	f.cond.Broadcast()
	f.mu.Unlock()

	tmp, err := e.store.TempFile()
	if err != nil {
		return e.local(f, err)
	}
	rd, err := os.Open(tmp.Name())
	if err != nil {
		store.Discard(tmp)
		return e.local(f, err)
	}
	f.mu.Lock()
	f.rd = rd
	f.cond.Broadcast()
	f.mu.Unlock()

	sum := sha256.New()
	bufp := buffers.Get().(*[]byte)
	defer buffers.Put(bufp)
	var written int64
	for {
		n, rerr := resp.Body.Read(*bufp)
		if n > 0 {
			if _, werr := tmp.Write((*bufp)[:n]); werr != nil {
				store.Discard(tmp)
				return e.local(f, werr)
			}
			sum.Write((*bufp)[:n])
			written += int64(n)
			f.mu.Lock()
			f.written = written
			f.cond.Broadcast()
			f.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			store.Discard(tmp)
			return rerr
		}
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		store.Discard(tmp)
		return fmt.Errorf("cache: %s sent %d bytes of %d for %s", f.id.Upstream, written, resp.ContentLength, f.id.Key)
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	if f.src.sha256 != "" && !strings.EqualFold(f.src.sha256, digest) {
		store.Discard(tmp)
		e.m.hashMismatch.Inc(f.id.Repo, f.id.Upstream)
		e.event("warn", f.id.Repo, f.id.Upstream, "hash mismatch on %s, discarded", f.id.Key)
		return fmt.Errorf("cache: hash mismatch on %s: got %s, the index says %s", f.id.Key, digest, f.src.sha256)
	}

	m := f.src.meta
	m.URL, m.Size, m.SHA256 = f.src.url, written, digest
	m.ContentType = contentType(firstNonEmpty(resp.Header.Get("Content-Type"), m.ContentType))
	m.ETag, m.LastModified = resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
	m.FetchedAt = e.now()
	m.CheckedAt = m.FetchedAt

	// The commit moves the temporary file, or removes it when it fails. The
	// readers do not mind: they read through rd, which follows the file.
	err = e.commit(e.ctx, f.id, tmp, &m)
	if errors.Is(err, store.ErrConflict) {
		// The path cannot be stored (spec §4.3). The readers got their
		// bytes; nothing is cached, and the next requests for it are proxied
		// instead of being downloaded again.
		if e.unstorable.Put(f.id.Repo, f.id.Upstream, f.id.Key, e.now()) {
			e.event("warn", f.id.Repo, f.id.Upstream, "%s cannot be stored (a path that is both a file and a directory), served without caching", f.id.Key)
		}
		return nil
	}
	if err != nil {
		// Every byte reached the temporary file and was verified: the readers
		// are served from it whether or not this side managed to keep it, and
		// they read through rd, which follows the file the commit removed. A
		// disk with no room left still switches the engine to pass-through:
		// local decides that, and must run whether or not the line is logged.
		lerr := e.local(f, err)
		e.log.Warn("download not stored", "id", f.id.String(), "err", lerr)
	}
	return nil
}

// unstorableFor is how long a path that could not be stored is remembered.
// After that it is downloaded once more: the object it conflicted with may
// well have been cleaned up since.
const unstorableFor = time.Hour

// cannotStore reports whether that path was recently found impossible to
// store: it is proxied instead of being downloaded for nothing (spec §4.3).
func (e *Engine) cannotStore(id store.ID) bool {
	at, ok := e.unstorable.Get(id.Repo, id.Upstream, id.Key)
	return ok && e.now().Sub(at) < unstorableFor
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// waitStarted blocks until the upstream answered or the fill failed.
func (f *fill) waitStarted(ctx context.Context) (status int, err error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.started && ctx.Err() == nil {
		f.cond.Wait()
	}
	if !f.started {
		return 0, ctx.Err()
	}
	if f.status == 0 {
		return 0, f.err
	}
	return f.status, nil
}

// waitBytes blocks until the fill has bytes for its readers or is over. A
// reader writes nothing before that: until the first bytes exist the fill can
// still turn out to be a local failure, which the reader answers its own way.
func (f *fill) waitBytes(ctx context.Context) (written int64, done bool, err error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.written == 0 && !f.done && ctx.Err() == nil {
		f.cond.Wait()
	}
	return f.written, f.done, f.err
}

// waitDone blocks until the fill is over and returns its error.
func (f *fill) waitDone(ctx context.Context) error {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.done && ctx.Err() == nil {
		f.cond.Wait()
	}
	if !f.done {
		return ctx.Err()
	}
	return f.err
}

func (f *fill) wake() {
	f.mu.Lock()
	f.cond.Broadcast()
	f.mu.Unlock()
}

// stream copies the growing file to a client until the fill is over. It is
// woken by the fill's broadcasts, never by polling.
func (f *fill) stream(ctx context.Context, w io.Writer, flush func()) (int64, error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	bufp := buffers.Get().(*[]byte)
	defer buffers.Put(bufp)
	var off int64
	for {
		f.mu.Lock()
		for off >= f.written && !f.done && ctx.Err() == nil {
			f.cond.Wait()
		}
		written, done, ferr, file := f.written, f.done, f.err, f.rd
		f.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return off, err
		}
		if ferr != nil {
			return off, ferr
		}
		for off < written {
			n, err := file.ReadAt((*bufp)[:min(int64(copyBuffer), written-off)], off)
			if n > 0 {
				if _, werr := w.Write((*bufp)[:n]); werr != nil {
					return off, werr
				}
				off += int64(n)
			}
			if err == io.EOF && n == 0 {
				// The file is shorter than the fill says: it was replaced or
				// truncated under us. Reading again would spin for ever.
				return off, io.ErrUnexpectedEOF
			}
			if err != nil && err != io.EOF {
				return off, err
			}
		}
		if done {
			return off, nil
		}
		flush() // the client gets what there is while the rest is on its way
	}
}
```

Create `internal/cache/file.go`:

```go
package cache

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// FileRequest names an immutable file (spec §6.2): a pypi distribution file
// or its metadata.
type FileRequest struct {
	Repo        *config.Repo
	Upstream    *config.Upstream
	Key         string
	Kind        store.Kind
	Package     string // the package name, for the index and the pin check
	ContentType string // used when the upstream sends none
	// Resolve says where the upstream keeps the file and which hash its index
	// page gives for it ("" for none). It is called only when the file is not
	// held, so that a hit never reads a page. Its errors map to answers:
	// ErrNotFound is a 404, ErrDenied a 403, anything else a 502.
	Resolve func(ctx context.Context) (url, sha256 string, err error)
}

// ServeFile answers a GET or a HEAD for an immutable file: from the store,
// or through a download that every concurrent requester shares.
func (e *Engine) ServeFile(w http.ResponseWriter, r *http.Request, q FileRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if refused, ok := refuseMethod(w, r); !ok {
		return refused
	}
	// Defence in depth: the format has checked these, and a hand-made URL
	// must not get past them either (spec §6.5, §8.4). The metadata of a file
	// is matched under the file's own name too, so that a deny entry written
	// for a distribution covers its sidecar document.
	names := []string{q.Package, lastSegment(q.Key)}
	if q.Kind == store.KindMetadata {
		names = append(names, strings.TrimSuffix(lastSegment(q.Key), ".metadata"))
	}
	if Denied(q.Repo, names...) {
		return Fail(w, http.StatusForbidden, Refused, "", "blocked by the deny list")
	}
	if Candidate(q.Repo, q.Upstream.Name, q.Package) == nil {
		return Fail(w, http.StatusForbidden, Refused, q.Upstream.Name, "that upstream does not serve this package")
	}
	id := store.ID{Repo: q.Repo.Name, Upstream: q.Upstream.Name, Key: q.Key}
	c := e.client(q.Repo.Name, q.Upstream)
	if c == nil {
		return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "unknown upstream")
	}
	var rawurl, want string
	resolved := false
	// A second round only happens when an object appeared, or vanished,
	// between two looks at the store.
	for round := 0; round < 3; round++ {
		obj, m, err := e.store.Open(r.Context(), id)
		if err == nil {
			return e.serveObject(w, r, id, obj, m, Hit)
		}
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Error("store", "id", id.String(), "err", err)
			return Fail(w, http.StatusInternalServerError, Failed, id.Upstream, "the store failed")
		}
		if !resolved {
			if rawurl, want, err = q.Resolve(r.Context()); err != nil {
				// Resolving reads a page, which the client can leave in the
				// middle of: that is a request with no result, not an error.
				if r.Context().Err() != nil {
					return Outcome{Status: clientClosedRequest, Upstream: id.Upstream}
				}
				return e.unresolved(w, err, id.Upstream)
			}
			resolved = true
		}
		if e.mustPassThrough(r) || e.cannotStore(id) {
			out, status := e.passthrough(w, r, c, rawurl)
			return e.afterPassthrough(w, out, status, id.Upstream)
		}
		src := source{client: c, url: rawurl, sha256: want, meta: store.Meta{Kind: q.Kind, Name: q.Package, ContentType: q.ContentType}}
		f, err := e.startFill(id, src)
		switch {
		case err != nil:
			return Fail(w, http.StatusServiceUnavailable, Failed, id.Upstream, "shutting down")
		case f == nil:
			continue // the object is there now
		}
		defer f.release()
		status, err := f.waitStarted(r.Context())
		switch {
		case r.Context().Err() != nil:
			return Outcome{Status: clientClosedRequest, Upstream: id.Upstream}
		case err != nil:
			return Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the upstream failed")
		case status != http.StatusOK:
			return Fail(w, http.StatusNotFound, NotFound, id.Upstream, "not found upstream")
		}
		return e.streamFill(w, r, f, Miss)
	}
	return Fail(w, http.StatusBadGateway, Failed, id.Upstream, "the object could not be fetched")
}

// unresolved maps the error of a Resolve to an answer.
func (e *Engine) unresolved(w http.ResponseWriter, err error, up string) Outcome {
	switch {
	case errors.Is(err, ErrNotFound):
		return Fail(w, http.StatusNotFound, NotFound, up, "not found upstream")
	case errors.Is(err, ErrDenied):
		return Fail(w, http.StatusForbidden, Refused, up, "blocked by the deny list")
	case errors.Is(err, ErrClosed):
		return Fail(w, http.StatusServiceUnavailable, Failed, up, "shutting down")
	}
	return Fail(w, http.StatusBadGateway, Failed, up, "the file could not be located upstream")
}

// mustPassThrough reports whether a request for an object that is not held
// is proxied instead of downloaded: a HEAD, a Range, or a nearly full disk
// (spec §6.6, §10).
func (e *Engine) mustPassThrough(r *http.Request) bool {
	return r.Method == http.MethodHead || r.Header.Get("Range") != "" || e.lowDisk.Load()
}

// afterPassthrough finishes a pass-through whose upstream did not give a
// body to relay.
func (e *Engine) afterPassthrough(w http.ResponseWriter, out Outcome, status int, upstream string) Outcome {
	switch {
	case out.Result != "":
		return out
	case status == http.StatusNotFound || status == http.StatusGone:
		return Fail(w, http.StatusNotFound, NotFound, upstream, "not found upstream")
	}
	return Fail(w, http.StatusBadGateway, Failed, upstream, "the upstream failed")
}

// streamFill sends a download, in progress or just over, to one client that
// holds a reference on it.
func (e *Engine) streamFill(w http.ResponseWriter, r *http.Request, f *fill, res Result) Outcome {
	ctx := r.Context()
	// Nothing is written before the download has bytes: until then it can
	// still fail, and this client can still be answered another way.
	_, done, ferr := f.waitBytes(ctx)
	if ctx.Err() != nil {
		return Outcome{Status: clientClosedRequest, Upstream: f.id.Upstream}
	}
	// Over already, and this client has been sent nothing: it deserves a whole
	// answer, never a 200 that is then cut.
	if done && ferr != nil {
		switch {
		case errors.Is(ferr, errLocal):
			// The upstream answered; it is this side that could not keep the
			// bytes. The client still gets them, from the same upstream.
			out, status := e.passthrough(w, r, f.src.client, f.src.url)
			return e.afterPassthrough(w, out, status, f.id.Upstream)
		default:
			return Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the upstream failed")
		}
	}
	f.mu.Lock()
	upstreamHeader, size := f.header, f.size
	f.mu.Unlock()
	if size < 0 && !r.ProtoAtLeast(1, 1) {
		// Below HTTP/1.1 there is neither a length nor chunking to tell a
		// truncated body from a complete one: the client waits and is served
		// from the store.
		return e.serveWhenStored(w, r, f, res)
	}
	h := w.Header()
	h.Set("Content-Type", contentType(firstNonEmpty(upstreamHeader.Get("Content-Type"), f.src.meta.ContentType)))
	if size >= 0 {
		h.Set("Content-Length", formatInt(size)) // so that the client detects a truncated transfer
	}
	if immutable(f.src.meta.Kind) {
		h.Set("Cache-Control", immutableCache)
	} else if lm := upstreamHeader.Get("Last-Modified"); lm != "" {
		h.Set("Last-Modified", lm)
	}
	h.Set(CacheHeader, string(res))
	cw := &countingWriter{ResponseWriter: w}
	cw.WriteHeader(http.StatusOK)
	_, err := f.stream(ctx, cw, cw.Flush)
	if err == nil {
		e.stamps.Record(f.id, e.now()) // a served object, whichever way it was served (spec §6.7)
	}
	// A download that fails halfway, or a client that leaves, ends with a
	// dropped connection: never with a short body that looks complete.
	return Outcome{Result: res, Status: http.StatusOK, Upstream: f.id.Upstream, Bytes: cw.n, abort: err != nil}
}

// serveWhenStored waits for the end of the download and answers from the
// store: what a client that cannot detect a truncated body needs.
func (e *Engine) serveWhenStored(w http.ResponseWriter, r *http.Request, f *fill, res Result) Outcome {
	err := f.waitDone(r.Context())
	switch {
	case r.Context().Err() != nil:
		return Outcome{Status: clientClosedRequest, Upstream: f.id.Upstream}
	case errors.Is(err, errLocal):
		out, status := e.passthrough(w, r, f.src.client, f.src.url)
		return e.afterPassthrough(w, out, status, f.id.Upstream)
	case err != nil:
		return Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the upstream failed")
	}
	if out, ok := e.serveHeld(w, r, f.id, res); ok {
		return out
	}
	// The download is over and nothing was stored: a path that cannot be
	// stored (spec §4.3), which this client cannot be served from the store.
	return Fail(w, http.StatusBadGateway, Failed, f.id.Upstream, "the object could not be stored")
}

// finish counts an answered request and, when its body could not be
// delivered whole, drops the connection. The counting comes first, so that a
// request log sees aborted transfers too.
func (e *Engine) finish(r *http.Request, repo string, out *Outcome, start time.Time) {
	e.Record(r, repo, *out, time.Since(start))
	if out.abort {
		panic(http.ErrAbortHandler)
	}
}

func formatInt(n int64) string { return strconv.FormatInt(n, 10) }
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. This is the task to run on Linux as well, if Docker is at hand.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): fills (one download, many readers) and immutable files"
```

---

### Task 13: Engine: the lookup over the candidates, for raw files

The lookup of spec §6.3, for objects that are served as they are stored: a fresh copy is a hit; a fresh negative entry moves on; otherwise the upstream is asked, conditionally when a copy is held, **inside the fill**, so that concurrent requests for a stale file cause one upstream request. 200 replaces, 304 confirms, a clean 404 or 410 moves to the next candidate, and anything else is an upstream error: the last known answer wins (a held copy is served stale; a negative entry, even an old one, moves on; nothing known stops with 502, and the next upstream is never asked). `ServePassthrough` is the same loop without caching, for raw paths that end in `/`.

**Files:**
- Create: `internal/cache/lookup.go`
- Test: `internal/cache/lookup_test.go`

**Interfaces:**
- Consumes: Tasks 11 and 12.
- Produces: `type LookupRequest struct{ Repo *config.Repo; Name, Key string; Kind store.Kind; Package string; URL func(*config.Upstream) string; ContentType string }` (`Name` is what pins and the deny list match); `(*Engine).ServeRevalidated(w, r, q LookupRequest) Outcome`; `(*Engine).ServePassthrough(w, r, q LookupRequest) Outcome`. Package-private, used by Task 14: `q.id(up)`, `verdict` (`served`, `next`, `stop`), `e.negativeFresh`, `e.lastKnown`.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/lookup_test.go`:

```go
package cache

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// /raw/<path> is a raw file, looked up over the candidates of the repo;
// /list/<path> is a directory listing, which is only ever proxied.
func init() {
	testRoutes["/raw/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeRevalidated(w, r, rawRequest(g, rest))
	}
	testRoutes["/list/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServePassthrough(w, r, rawRequest(g, rest))
	}
}

func rawRequest(g *rig, path string) LookupRequest {
	return LookupRequest{
		Repo: g.repo, Name: path, Key: path, Kind: store.KindRaw,
		URL: func(up *config.Upstream) string { return up.URL + path },
	}
}

func TestRevalidation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/dist/node.tar.gz", "version one")

	resp, body := g.prime("/raw/dist/node.tar.gz", rawID("up", "dist/node.tar.gz"))
	if body != "version one" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	resp, _ = g.mustGet("/raw/dist/node.tar.gz")
	if resp.Header.Get(CacheHeader) != "hit" || resp.Header.Get("Last-Modified") != "Wed, 29 May 2024 15:37:47 GMT" || resp.Header.Get("Cache-Control") != "" {
		t.Fatalf("a raw hit carries the upstream's Last-Modified and no Cache-Control: %v", resp.Header)
	}
	if up.hitsOf("/dist/node.tar.gz") != 1 {
		t.Fatal("a fresh object is served without asking the upstream")
	}

	// Past the ttl the upstream is asked with the stored validators; a 304
	// confirms the copy.
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/dist/node.tar.gz")
	if body != "version one" || resp.Header.Get(CacheHeader) != "hit" || up.hitsOf("/dist/node.tar.gz") != 2 {
		t.Fatalf("%q %s, %d requests", body, resp.Header.Get(CacheHeader), up.hitsOf("/dist/node.tar.gz"))
	}
	if up.lastRequest().Header.Get("If-None-Match") == "" || up.lastRequest().Header.Get("If-Modified-Since") == "" {
		t.Errorf("the revalidation must be conditional: %v", up.lastRequest().Header)
	}
	if m, _ := g.st.Stat(ctx, rawID("up", "dist/node.tar.gz")); !m.CheckedAt.Equal(g.clock.now()) {
		t.Errorf("a 304 bumps checked_at: %v", m.CheckedAt)
	}
	g.mustGet("/raw/dist/node.tar.gz")
	if up.hitsOf("/dist/node.tar.gz") != 2 {
		t.Error("the confirmed copy is fresh again")
	}

	// The upstream has a new version: a 200 replaces the object.
	up.serve("/dist/node.tar.gz", "version two, longer")
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/dist/node.tar.gz")
	if body != "version two, longer" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the replacement", func() bool {
		m, err := g.st.Stat(ctx, rawID("up", "dist/node.tar.gz"))
		return err == nil && m.Size == int64(len("version two, longer"))
	})
	if resp, body = g.mustGet("/raw/dist/node.tar.gz"); body != "version two, longer" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("after the replacement: %q %s", body, resp.Header.Get(CacheHeader))
	}
}

// An upstream 404 is an answer, not an outage: the copy goes, and the answer
// is remembered for not_found_ttl.
func TestNotFoundIsAnAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/removed.tar.gz", "malware")
	g.prime("/raw/removed.tar.gz", rawID("up", "removed.tar.gz"))

	up.remove("/removed.tar.gz")
	g.advance(2 * time.Hour)
	resp, _ := g.mustGet("/raw/removed.tar.gz")
	if resp.StatusCode != http.StatusNotFound || g.held(rawID("up", "removed.tar.gz")) {
		t.Fatalf("%d, held=%v", resp.StatusCode, g.held(rawID("up", "removed.tar.gz")))
	}
	if _, ok, _ := g.ix.Get("tools", "up", "removed.tar.gz"); ok {
		t.Error("the index row must go with the object")
	}

	g.settle() // so that the next requests cannot join the fill that answered
	before := up.hitsOf("/removed.tar.gz")
	g.mustGet("/raw/removed.tar.gz")
	if up.hitsOf("/removed.tar.gz") != before {
		t.Error("a fresh negative entry answers without asking")
	}
	g.advance(11 * time.Minute)
	g.mustGet("/raw/removed.tar.gz")
	if up.hitsOf("/removed.tar.gz") != before+1 {
		t.Error("after not_found_ttl the upstream is asked again")
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_negative_cache_hits_total{repo="tools"} 1`) ||
		!strings.Contains(text.String(), "kissmirror_negative_cache_entries 1") {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// Only a clean 404 moves to the next upstream; an error never does, unless
// the last known answer of that upstream was "not found".
func TestFallThroughAndLastKnownAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	first, second := g.ups["first"], g.ups["second"]
	second.serve("/tool.tar.gz", "from second")

	resp, body := g.mustGet("/raw/tool.tar.gz")
	if body != "from second" || first.hitsOf("/tool.tar.gz") != 1 {
		t.Fatalf("a 404 of the first upstream moves on: %q %v", body, resp.Header)
	}
	// The last byte reaches the client just before the commit.
	eventually(t, "the commit", func() bool { return g.held(rawID("second", "tool.tar.gz")) })

	// The first upstream goes down and its negative entry expires: its last
	// known answer is still "not found", so the lookup moves on.
	first.setDown(true)
	g.advance(30 * time.Minute)
	if _, body = g.mustGet("/raw/tool.tar.gz"); body != "from second" {
		t.Fatalf("the last known answer of the first upstream was a 404: %q", body)
	}

	// A name nobody asked for while the first upstream was up: no answer is
	// known, the lookup stops, and the second upstream is never asked.
	second.serve("/other.tar.gz", "must not be served")
	resp, _ = g.mustGet("/raw/other.tar.gz")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if second.hitsOf("/other.tar.gz") != 0 {
		t.Fatal("an outage must never change which upstream answers")
	}
}

// A pinned name never reaches another upstream, including while its own
// upstream is down.
func TestPinsUnderOutage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "internal", names: []string{"acme/*"}}, upstreamSpec{name: "public"})
	internal, public := g.ups["internal"], g.ups["public"]
	internal.serve("/acme/tool.tar.gz", "internal build")
	public.serve("/acme/tool.tar.gz", "a squatter's build")
	public.serve("/open/tool.tar.gz", "public build")

	if _, body := g.prime("/raw/acme/tool.tar.gz", rawID("internal", "acme/tool.tar.gz")); body != "internal build" {
		t.Fatalf("%q", body)
	}
	if _, body := g.mustGet("/raw/open/tool.tar.gz"); body != "public build" || internal.hitsOf("/open/tool.tar.gz") != 0 {
		t.Fatalf("an upstream with names is asked for nothing else: %q", body)
	}
	internal.setDown(true)
	resp, _ := g.mustGet("/raw/acme/new.tar.gz")
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("a pinned name with its upstream down: %d", resp.StatusCode)
	}
	g.advance(2 * time.Hour)
	if resp, body := g.mustGet("/raw/acme/tool.tar.gz"); body != "internal build" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy is served stale: %q %s", body, resp.Header.Get(CacheHeader))
	}
	if public.hitsOf("/acme/tool.tar.gz")+public.hitsOf("/acme/new.tar.gz") != 0 {
		t.Fatal("a pinned name reached the public upstream")
	}
}

// With the upstream down, held copies are served stale, and once the breaker
// is open the network is not even tried.
func TestStaleAndBreaker(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/a.tar.gz", "held copy")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	g.advance(2 * time.Hour)
	up.setDown(true)

	for i := 0; i < 5; i++ {
		resp, body := g.mustGet("/raw/a.tar.gz")
		if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" {
			t.Fatalf("request %d: %q %s", i, body, resp.Header.Get(CacheHeader))
		}
	}
	hits := up.hitsOf("/a.tar.gz")
	resp, body := g.mustGet("/raw/a.tar.gz")
	if body != "held copy" || resp.Header.Get(CacheHeader) != "stale" || up.hitsOf("/a.tar.gz") != hits {
		t.Fatalf("with the breaker open the upstream is not asked: %d then %d requests", hits, up.hitsOf("/a.tar.gz"))
	}
	if c := g.counts(7); c.Stale != 6 || c.UpstreamErrors != 5 {
		t.Errorf("tallies %+v", c)
	}

	// 30 seconds later one probe goes through; the upstream is back.
	up.setDown(false)
	g.advance(31 * time.Second)
	if resp, _ := g.mustGet("/raw/a.tar.gz"); resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("after the probe: %s", resp.Header.Get(CacheHeader))
	}
	// The failures are announced once, then the breaker opening, then its
	// closing. Newest first. The breaker closes at the headers of the probe,
	// so that the requests behind it are not held for the length of its body;
	// the fill is settled all the same, so that nothing is still running.
	g.settle()
	ev := g.events.Recent()
	if len(ev) != 3 || ev[0].Level != "info" || ev[1].Level != "warn" || ev[2].Level != "warn" {
		t.Errorf("one run of failures, one opening and one closing: %+v", ev)
	}
}

// An open breaker must not queue for a download slot: the answer is known
// before the queue, and a held copy is served at once even while every slot
// is taken by a long download.
func TestAnOpenBreakerDoesNotWaitForASlot(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.eng.slots[clientKey{"tools", "up"}] = make(chan struct{}, 1)
	up := g.ups["up"]
	up.serve("/held.bin", "held copy")
	g.prime("/raw/held.bin", rawID("up", "held.bin"))
	g.advance(2 * time.Hour)

	release := make(chan struct{})
	defer close(release)
	up.handle("/big.bin", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		io.WriteString(w, "start")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	// The download takes the only slot and keeps it. Its first bytes reaching
	// this client prove that its own request was counted: what follows cannot
	// have its successes and its failures the wrong way round.
	long, err := http.Get(g.front.URL + "/raw/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	defer long.Body.Close()
	if _, err := io.ReadFull(long.Body, make([]byte, len("start"))); err != nil {
		t.Fatalf("the long download must have started: %v", err)
	}

	// Five failures through a path that needs no slot open the breaker.
	up.setDown(true)
	for i := 0; i < 5; i++ {
		g.do(http.MethodHead, "/raw/nothing"+formatInt(int64(i)))
	}
	if !g.eng.client("tools", g.upstream("up")).BreakerOpen() {
		t.Fatal("the breaker must be open")
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, http.MethodGet, g.front.URL+"/raw/held.bin", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("the held copy must be served without waiting for the slot: %v", err)
	}
	defer resp.Body.Close()
	if resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("answered %s", resp.Header.Get(CacheHeader))
	}
}

func TestDenyList(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"*.exe"}
	g.ups["up"].serve("/setup.exe", "binary")
	resp, _ := g.mustGet("/raw/setup.exe")
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get(CacheHeader) != "denied" || g.ups["up"].hitsOf("/setup.exe") != 0 {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	if g.counts(1).Denied != 1 {
		t.Error("a refusal is counted")
	}
}

// A Range on something that is not held passes through; on a stale copy the
// revalidation happens first and the range is answered from the store.
func TestRawRangeAndHead(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/f.bin", "0123456789")

	resp, body := g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "0123" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if g.held(rawID("second", "f.bin")) {
		t.Fatal("a pass-through caches nothing")
	}
	g.prime("/raw/f.bin", rawID("second", "f.bin"))
	g.ups["second"].serve("/f.bin", "abcdefghij")
	g.advance(2 * time.Hour)
	// The refresh runs for everybody else; this request is answered by the
	// upstream itself, at once.
	resp, body = g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "abcd" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("a range on a stale copy sees the new version: %d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the refresh", func() bool {
		m, err := g.st.Stat(ctx, rawID("second", "f.bin"))
		return err == nil && m.SHA256 == sum("abcdefghij")
	})
	// When the upstream cannot be reached, the held copy answers instead.
	g.ups["second"].setDown(true)
	g.advance(2 * time.Hour)
	resp, body = g.mustGet("/raw/f.bin", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || body != "abcd" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("the held copy answers: %d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
}

// A path that is both a file and a directory cannot be stored: it is served
// without caching, with one warning, and the next requests are proxied
// instead of being downloaded again (spec §4.3).
func TestAPathThatCannotBeStored(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a", "file a")
	g.ups["up"].serve("/a/b", "file a/b")
	g.prime("/raw/a", rawID("up", "a"))
	if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	eventually(t, "the warning", func() bool { return len(g.events.Recent()) > 0 })
	for i := 0; i < 3; i++ {
		if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "passthrough" {
			t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
		}
	}
	if g.held(rawID("up", "a/b")) || !g.held(rawID("up", "a")) || !strings.Contains(g.events.Recent()[0].Message, "cannot be stored") {
		t.Fatalf("events %+v", g.events.Recent())
	}
	if n := len(g.events.Recent()); n != 1 {
		t.Errorf("one warning per key, got %d events: %+v", n, g.events.Recent())
	}
	if !g.tmpIsEmpty() {
		t.Error("a commit that conflicts leaves nothing in tmp/")
	}
	// The object it conflicted with may well be cleaned up: after an hour the
	// path is tried once more.
	g.advance(unstorableFor + time.Minute)
	if resp, body := g.mustGet("/raw/a/b"); body != "file a/b" || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// An invalidated object is asked about again on the next request, and is
// kept meanwhile.
func TestInvalidateForcesARevalidation(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.tar.gz", "bytes")
	id := rawID("up", "a.tar.gz")
	g.prime("/raw/a.tar.gz", id)
	if err := g.eng.Invalidate(ctx, id); err != nil {
		t.Fatal(err)
	}
	if resp, _ := g.mustGet("/raw/a.tar.gz"); resp.Header.Get(CacheHeader) != "hit" || g.ups["up"].hitsOf("/a.tar.gz") != 2 {
		t.Fatalf("%s after %d upstream requests", resp.Header.Get(CacheHeader), g.ups["up"].hitsOf("/a.tar.gz"))
	}
}

// failingIndex fails every write.
type failingIndex struct{}

func (failingIndex) Upsert(index.Row) error      { return errors.New("disk I/O error") }
func (failingIndex) Delete(_, _, _ string) error { return errors.New("disk I/O error") }

// An index write error is logged and counted; it never fails a request.
func TestIndexErrorsNeverFailARequest(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.eng.index = failingIndex{}
	g.ups["up"].serve("/a.tar.gz", "bytes")
	if resp, body := g.mustGet("/raw/a.tar.gz"); resp.StatusCode != 200 || body != "bytes" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	eventually(t, "the commit", func() bool { return g.held(rawID("up", "a.tar.gz")) })
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), "kissmirror_index_write_errors_total 1") {
		t.Errorf("metrics:\n%s", text.String())
	}
}

// One set of counters: the metrics endpoint reports what the tallies hold.
func TestMetricsComeFromTheTallies(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.tar.gz", "12345")
	g.prime("/raw/a.tar.gz", rawID("up", "a.tar.gz"))
	g.mustGet("/raw/a.tar.gz")
	g.mustGet("/raw/absent")
	// A page that a format rendered.
	g.eng.Record(httptest.NewRequest(http.MethodGet, "/x", nil), "tools", Outcome{Result: Hit, Status: 200, Bytes: 7}, time.Millisecond)
	g.counts(4)
	eventually(t, "the download to be over", func() bool { return g.eng.m.inFlight.Value("tools") == 0 })

	var b strings.Builder
	g.reg.WriteText(&b)
	text := b.String()
	for _, want := range []string{
		`kissmirror_client_requests_total{repo="tools",format="raw",result="hit"} 2`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="miss"} 1`,
		`kissmirror_client_requests_total{repo="tools",format="raw",result="notfound"} 1`,
		`kissmirror_client_response_bytes_total{repo="tools",source="cache"} 12`,
		`kissmirror_client_response_bytes_total{repo="tools",source="upstream"} 5`,
		`kissmirror_client_request_duration_seconds_count{repo="tools",result="hit"} 2`,
		`kissmirror_upstream_requests_total{repo="tools",upstream="up",code_class="2xx"} 1`,
		`kissmirror_upstream_requests_total{repo="tools",upstream="up",code_class="404"} 1`,
		`kissmirror_downloads_in_flight{repo="tools"} 0`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the metrics lack %s", want)
		}
	}
	c := g.tallies.Snapshot()["tools"]
	if c.ClientRequests != 4 || c.Hits != 2 || c.Misses != 1 || c.NotFound != 1 || c.BytesFromCache != 12 {
		t.Errorf("tallies %+v", c)
	}
}

// A 410 is an answer like a 404: the lookup moves to the next candidate.
func TestGoneMovesToTheNextUpstream(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["first"].handle("/z.bin", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) })
	g.ups["second"].serve("/z.bin", "from second")
	resp, body := g.mustGet("/raw/z.bin")
	if resp.StatusCode != 200 || body != "from second" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	// The 410 is remembered like a 404: the first upstream is not asked again.
	before := g.ups["first"].hitsOf("/z.bin")
	g.mustGet("/raw/z.bin")
	if g.ups["first"].hitsOf("/z.bin") != before {
		t.Error("a 410 fills the negative cache")
	}
}

// Every reader of one shared "not found" gets the same answer, and the
// consequences are drawn once, by the fill.
func TestEveryReaderSharesOne404(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	ci := &countingIndex{Indexer: g.eng.index}
	g.eng.index = ci
	up := g.ups["up"]
	up.serve("/gone.bin", "bytes")
	g.prime("/raw/gone.bin", rawID("up", "gone.bin"))
	g.advance(2 * time.Hour)
	release := make(chan struct{})
	up.handle("/gone.bin", func(w http.ResponseWriter, r *http.Request) {
		<-release
		http.NotFound(w, r)
	})
	const readers = 20
	var wg sync.WaitGroup
	statuses := make(chan int, readers)
	for i := 0; i < readers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _, err := g.get("/raw/gone.bin")
			if err != nil {
				statuses <- 0
				return
			}
			statuses <- resp.StatusCode
		}()
	}
	eventually(t, "the readers to join the fill", func() bool { return g.eng.m.coalesced.Value("tools") == readers-1 })
	close(release)
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusNotFound {
			t.Fatalf("a reader was answered %d", status)
		}
	}
	if n := up.hitsOf("/gone.bin"); n != 2 { // the first fetch, then the shared 404
		t.Errorf("%d upstream requests", n)
	}
	if n := ci.deletes.Load(); n != 1 {
		t.Errorf("the index row was deleted %d times, want once", n)
	}
	if g.held(rawID("up", "gone.bin")) {
		t.Error("an upstream 404 removes the copy")
	}
}

// countingIndex counts the deletes it receives.
type countingIndex struct {
	Indexer
	deletes atomic.Int32
}

func (c *countingIndex) Delete(repo, up, key string) error {
	c.deletes.Add(1)
	return c.Indexer.Delete(repo, up, key)
}

// hookStore parks the return of one Open, so that a caller can be
// descheduled just after it looked at the store.
type hookStore struct {
	store.Store
	mu    sync.Mutex
	armed bool
	gate  chan struct{}
}

func (h *hookStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := h.Store.Open(ctx, id)
	h.mu.Lock()
	block := h.armed
	h.armed = false
	h.mu.Unlock()
	if block {
		<-h.gate
	}
	return obj, m, err
}

func (h *hookStore) arm() {
	h.mu.Lock()
	h.armed = true
	h.mu.Unlock()
}

func (h *hookStore) fired() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return !h.armed
}

// A caller whose copy was replaced while it was descheduled must look at the
// store again instead of downloading the same version twice.
func TestAStaleRequesterDoesNotDownloadTwice(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	hs := &hookStore{Store: g.eng.store, gate: make(chan struct{})}
	g.eng.store = hs
	up := g.ups["up"]
	up.serve("/v.bin", "version one")
	id := rawID("up", "v.bin")
	g.prime("/raw/v.bin", id)
	g.advance(2 * time.Hour)
	up.serve("/v.bin", "version two!")
	var fulls atomic.Int32
	up.handle("/v.bin", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") != `"`+sum("version two!")[:16]+`"` {
			fulls.Add(1)
		}
		w.Header().Set("ETag", `"`+sum("version two!")[:16]+`"`)
		w.Header().Set("Last-Modified", "Wed, 29 May 2024 15:37:47 GMT")
		if r.Header.Get("If-None-Match") == `"`+sum("version two!")[:16]+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		io.WriteString(w, "version two!")
	})

	hs.arm()
	bDone := make(chan string, 1)
	go func() { // B: its Stat sees the stale copy, then it is parked
		resp, _, _ := g.get("/raw/v.bin")
		bDone <- resp.Header.Get(CacheHeader)
	}()
	eventually(t, "B to be parked after its Stat", hs.fired)
	g.mustGet("/raw/v.bin") // A: revalidates, downloads version two, commits
	eventually(t, "A's commit", func() bool { m, err := g.st.Stat(ctx, id); return err == nil && m.Size == 12 })
	eventually(t, "A's fill to leave the table", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		return len(g.eng.fills) == 0
	})
	close(hs.gate)
	if res := <-bDone; res != "hit" {
		t.Errorf("B was answered %q, want the copy A had just stored", res)
	}
	if n := fulls.Load(); n != 1 {
		t.Errorf("version two was downloaded %d times, want once", n)
	}
}

// A sidecar that cannot be rewritten on a 304 does not fail the request: the
// object is still good, it will only be asked about again sooner.
type noPutMeta struct{ store.Store }

func (noPutMeta) PutMeta(context.Context, store.ID, *store.Meta) error {
	return errors.New("read-only file system")
}

func TestAPutMetaThatFailsOnA304StillServes(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.bin", "bytes")
	id := rawID("up", "a.bin")
	g.prime("/raw/a.bin", id)
	g.eng.store = noPutMeta{g.eng.store}
	g.advance(2 * time.Hour)
	resp, body := g.mustGet("/raw/a.bin")
	if resp.StatusCode != 200 || body != "bytes" || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	// The copy was not confirmed, so the next request asks again — once the
	// fill that answered has left the table, or the request would join it.
	g.settle()
	before := g.ups["up"].hitsOf("/a.bin")
	g.mustGet("/raw/a.bin")
	if g.ups["up"].hitsOf("/a.bin") != before+1 {
		t.Error("a sidecar that was not refreshed is asked about again")
	}
}

// A fill asks for identity, so nothing decodes its body: an upstream that
// answers with Content-Encoding all the same is sending bytes that are not
// the object, and the store has no field to say so. They are refused rather
// than cached under a sidecar that describes the object. A pass-through hands
// the client the upstream's own bytes, so it relays the header with them.
func TestAnEncodedBodyIsRefusedAndNeverCached(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	io.WriteString(zw, "the plain text")
	zw.Close()
	g.ups["up"].handle("/notes.txt", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "gzip")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(gz.Bytes()))
	})
	id := rawID("up", "notes.txt")
	resp, body := g.mustGet("/raw/notes.txt")
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != string(Failed) {
		t.Fatalf("%d %s %q", resp.StatusCode, resp.Header.Get(CacheHeader), body)
	}
	g.settle()
	if g.held(id) {
		t.Error("encoded bytes must not be stored as the object")
	}
	if !g.tmpIsEmpty() {
		t.Error("nothing is written: the answer is refused before the first byte")
	}
	var warnings int
	for _, ev := range g.events.Recent() {
		if ev.Level == "warn" && strings.Contains(ev.Message, "Content-Encoding") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("%d warnings about the encoding, want one", warnings)
	}
	// The same object through a pass-through: the bytes are relayed as they
	// came, and so is what the client needs to decode them.
	resp, body = g.mustGet("/raw/notes.txt", "Range", "bytes=0-3")
	if resp.StatusCode != http.StatusPartialContent || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Fatalf("%d, Content-Encoding %q", resp.StatusCode, resp.Header.Get("Content-Encoding"))
	}
	if body != string(gz.Bytes()[:4]) {
		t.Errorf("a pass-through relays the encoded bytes as they were sent: %q", body)
	}
	if g.held(id) {
		t.Error("a pass-through caches nothing")
	}
}

// A full disk is a failure of this side: the lookup must not move to the
// next upstream because of it (spec §13.1).
func TestAFullDiskDoesNotChangeWhichUpstreamAnswers(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/y.bin", "from second")
	g.mustGet("/raw/y.bin") // first says 404, second serves
	eventually(t, "the commit", func() bool { return g.held(rawID("second", "y.bin")) })

	g.ups["first"].serve("/y.bin", "from first")
	g.advance(11 * time.Minute) // first's negative entry expired; second's copy is still fresh
	g.eng.store = fullStore{g.eng.store}
	resp, body := g.mustGet("/raw/y.bin")
	if resp.StatusCode != 200 || body != "from first" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if n := g.ups["second"].hitsOf("/y.bin"); n != 1 {
		t.Errorf("the second upstream was asked %d times: a local failure must not fall through", n)
	}
	// From now on the engine knows the disk is full and proxies straight away.
	if resp, body := g.mustGet("/raw/y.bin"); body != "from first" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
}

// Under low disk a stale copy is not replaced: the request is proxied, and
// the held copy answers when the upstream cannot be reached.
func TestLowDiskDoesNotReplaceAStaleCopy(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/a.bin", "version one")
	id := rawID("up", "a.bin")
	g.prime("/raw/a.bin", id)
	g.advance(2 * time.Hour)
	g.ups["up"].serve("/a.bin", "version two")
	g.eng.SetLowDisk(true)

	resp, body := g.mustGet("/raw/a.bin")
	if body != "version two" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%q %s", body, resp.Header.Get(CacheHeader))
	}
	if m, _ := g.st.Stat(ctx, id); m.Size != int64(len("version one")) {
		t.Error("the stale copy must not be replaced while the disk is full")
	}
	g.ups["up"].setDown(true)
	resp, body = g.mustGet("/raw/a.bin")
	if body != "version one" || resp.Header.Get(CacheHeader) != "stale" {
		t.Fatalf("with the upstream down the held copy answers: %q %s", body, resp.Header.Get(CacheHeader))
	}
}

// Answers nobody reads must not cost a connection each: the body is drained
// to its end before it is closed, and Go's transport puts the connection back
// in the pool before it hands the reader EOF, so one connection serves them
// all. settle() makes sure the drain of each answer is over before the next
// request. Without the drain it is one connection per request.
func TestAnswersThatAreNotReadKeepTheConnection(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	const requests = 10
	for i := 0; i < requests; i++ {
		g.ups["up"].notFoundWithAPage("/absent" + formatInt(int64(i)))
		if resp, _ := g.mustGet("/raw/absent" + formatInt(int64(i))); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%d", resp.StatusCode)
		}
		g.settle()
	}
	if n := g.ups["up"].conns.Load(); n > 1 {
		t.Errorf("%d 404s used %d connections", requests, n)
	}
	// A listing that is proxied and answers 404 relays nothing either.
	for i := 0; i < requests; i++ {
		g.ups["up"].notFoundWithAPage("/listing" + formatInt(int64(i)) + "/")
		if resp, _ := g.mustGet("/list/listing" + formatInt(int64(i)) + "/"); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%d", resp.StatusCode)
		}
	}
	if n := g.ups["up"].conns.Load(); n > 1 {
		t.Errorf("%d more 404s through the pass-through used %d connections in all", requests, n)
	}
}

// Anything but a GET or a HEAD is refused, on both raw entry points.
func TestRawRefusesOtherMethods(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/x.bin", "0123456789")
	g.eng.SetLowDisk(true) // the pass-through path must refuse it too
	for _, path := range []string{"/raw/x.bin", "/list/x.bin"} {
		for _, method := range []string{http.MethodDelete, http.MethodPost} {
			resp, _, _ := g.do(method, path)
			if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" {
				t.Fatalf("%s %s: %d, Allow %q", method, path, resp.StatusCode, resp.Header.Get("Allow"))
			}
		}
	}
	// Not even with a Range, which would otherwise be proxied as it is.
	resp, _, _ := g.do(http.MethodPost, "/raw/x.bin", "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("%d", resp.StatusCode)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("%d refused requests reached the upstream", n)
	}
}

// A directory listing is proxied over the same candidates as a lookup and
// cached nowhere (spec §8.5).
func TestServePassthroughOverTheCandidates(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/dist/", "<html>a listing</html>")

	resp, body := g.mustGet("/list/dist/")
	if resp.StatusCode != 200 || body != "<html>a listing</html>" || resp.Header.Get(CacheHeader) != "passthrough" {
		t.Fatalf("%d %q %s", resp.StatusCode, body, resp.Header.Get(CacheHeader))
	}
	if g.held(rawID("second", "dist/")) || g.held(rawID("first", "dist/")) {
		t.Error("a listing is never cached")
	}
	// The 404 of the first upstream is remembered: it is not asked again.
	before := g.ups["first"].hitsOf("/dist/")
	g.mustGet("/list/dist/")
	if g.ups["first"].hitsOf("/dist/") != before {
		t.Error("a fresh negative entry answers without asking")
	}
	// Nothing anywhere: a 404.
	if resp, _ := g.mustGet("/list/absent/"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("%d", resp.StatusCode)
	}
	// An upstream that cannot be reached, with no answer known: a 502, and
	// the next candidate is never asked.
	g.ups["first"].setDown(true)
	g.ups["second"].serve("/other/", "must not be served")
	resp, _ = g.mustGet("/list/other/")
	if resp.StatusCode != http.StatusBadGateway || g.ups["second"].hitsOf("/other/") != 0 {
		t.Fatalf("%d, second asked %d times", resp.StatusCode, g.ups["second"].hitsOf("/other/"))
	}
	if g.repo.Deny = []string{"secret/*"}; true {
		if resp, _ := g.mustGet("/list/secret/"); resp.StatusCode != http.StatusForbidden {
			t.Errorf("the deny list applies to listings too: %d", resp.StatusCode)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `g.eng.ServeRevalidated undefined` and `undefined: LookupRequest`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/lookup.go`:

```go
package cache

import (
	"errors"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// LookupRequest names an object that follows the revalidate rule (spec
// §6.2): a pypi project page or a raw file.
type LookupRequest struct {
	Repo        *config.Repo
	Name        string // what pins and the deny list match: a project name, a raw path
	Key         string
	Kind        store.Kind
	Package     string                        // the package name, for the index; empty for raw
	URL         func(*config.Upstream) string // where an upstream keeps the object
	ContentType string                        // used when the upstream sends none
}

func (q LookupRequest) id(up *config.Upstream) store.ID {
	return store.ID{Repo: q.Repo.Name, Upstream: up.Name, Key: q.Key}
}

// verdict is how the lookup of one candidate ended (spec §6.3).
type verdict int

const (
	served verdict = iota // the candidate answered: the lookup is over
	next                  // a clean "not found": the next candidate is asked
	stop                  // the upstream failed and nothing is known: 502
)

// negativeFresh reports whether the upstream said "not found" recently
// enough to be believed without asking again.
func (e *Engine) negativeFresh(q LookupRequest, up *config.Upstream) bool {
	at, ok := e.negative.Get(q.Repo.Name, up.Name, q.Name)
	if ok && e.now().Sub(at) < time.Duration(up.NotFoundTTL) {
		e.m.negativeHits.Inc(q.Repo.Name)
		return true
	}
	return false
}

// lastKnown is step 5 of spec §6.3 for a candidate that holds nothing: the
// last known answer wins. "Not found", even long ago, moves on; no answer
// at all stops the lookup.
func (e *Engine) lastKnown(q LookupRequest, up *config.Upstream) verdict {
	if _, ok := e.negative.Get(q.Repo.Name, up.Name, q.Name); ok {
		return next
	}
	return stop
}

// ServeRevalidated answers a GET or a HEAD for an object that is served as
// it is stored and follows the revalidate rule: a raw file. It runs the
// lookup of spec §6.3 over the candidates of §6.1, with the conditional
// request made inside the fill (§6.6).
func (e *Engine) ServeRevalidated(w http.ResponseWriter, r *http.Request, q LookupRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if refused, ok := refuseMethod(w, r); !ok {
		return refused
	}
	if Denied(q.Repo, q.Name) {
		return Fail(w, http.StatusForbidden, Refused, "", "blocked by the deny list")
	}
	for _, up := range Candidates(q.Repo, q.Name) {
		out, v := e.revalidated(w, r, q, up)
		switch v {
		case served:
			return out
		case stop:
			return Fail(w, http.StatusBadGateway, Failed, up.Name, "the upstream failed and nothing is held")
		}
	}
	return Fail(w, http.StatusNotFound, NotFound, "", "not found")
}

// ServePassthrough answers a GET or a HEAD that is never cached, over the
// same candidates as a lookup: a raw path that ends in "/", which is a
// directory listing and not an object (spec §8.5). A fresh negative entry or
// a "not found" moves to the next candidate; an upstream that cannot be
// reached applies the last known answer.
func (e *Engine) ServePassthrough(w http.ResponseWriter, r *http.Request, q LookupRequest) (out Outcome) {
	defer e.finish(r, q.Repo.Name, &out, time.Now())
	if refused, ok := refuseMethod(w, r); !ok {
		return refused
	}
	if Denied(q.Repo, q.Name) {
		return Fail(w, http.StatusForbidden, Refused, "", "blocked by the deny list")
	}
	for _, up := range Candidates(q.Repo, q.Name) {
		if e.negativeFresh(q, up) {
			continue
		}
		c := e.client(q.Repo.Name, up)
		if c == nil {
			return Fail(w, http.StatusInternalServerError, Failed, up.Name, "unknown upstream")
		}
		out, v := e.proxied(w, r, q, up, c, nil)
		switch v {
		case served:
			return out
		case stop:
			return Fail(w, http.StatusBadGateway, Failed, up.Name, "the upstream failed and nothing is known")
		}
	}
	return Fail(w, http.StatusNotFound, NotFound, "", "not found")
}

// revalidated is the lookup of one candidate for a served object.
func (e *Engine) revalidated(w http.ResponseWriter, r *http.Request, q LookupRequest, up *config.Upstream) (Outcome, verdict) {
	ctx, id := r.Context(), q.id(up)
	c := e.client(q.Repo.Name, up)
	if c == nil {
		return Fail(w, http.StatusInternalServerError, Failed, up.Name, "unknown upstream"), served
	}
	for round := 0; round < 3; round++ {
		// One Open, not a Stat and then an Open: a fresh copy is the common
		// case, and it costs one look at the store instead of two.
		obj, held, err := e.store.Open(ctx, id)
		switch {
		case err == nil && up.TTL.Fresh(held.CheckedAt, e.now()):
			return e.serveObject(w, r, id, obj, held, Hit), served
		case err == nil:
			obj.Close() // the copy is stale: the upstream is asked before it is served
		case !errors.Is(err, store.ErrNotFound):
			e.log.Error("store", "id", id.String(), "err", err)
			return Fail(w, http.StatusInternalServerError, Failed, up.Name, "the store failed"), served
		default:
			held = nil
		}
		if held == nil && e.negativeFresh(q, up) {
			return Outcome{}, next
		}
		// Proxied instead of downloaded: nothing held and a HEAD, a Range or
		// no room on disk; a path that cannot be stored; or a stale copy
		// while the disk is nearly full (spec §6.6, §10).
		if (held == nil && (e.mustPassThrough(r) || e.cannotStore(id))) || (held != nil && e.lowDisk.Load()) {
			return e.proxied(w, r, q, up, c, held)
		}

		src := source{
			client: c, url: q.URL(up), name: q.Name, held: held,
			meta: store.Meta{Kind: q.Kind, Name: q.Package, ContentType: q.ContentType},
		}
		f, err := e.startFill(id, src)
		switch {
		case err != nil:
			return Fail(w, http.StatusServiceUnavailable, Failed, up.Name, "shutting down"), served
		case f == nil:
			continue // the store changed under us: look again
		}
		defer f.release()
		status, err := f.waitStarted(ctx)
		switch {
		case ctx.Err() != nil:
			return Outcome{Status: clientClosedRequest, Upstream: up.Name}, served
		case err != nil: // step 5: the last known answer wins
			if held != nil {
				if out, ok := e.serveHeld(w, r, id, Stale); ok {
					return out, served
				}
			}
			return Outcome{}, e.lastKnown(q, up)
		case status == http.StatusNotModified:
			if out, ok := e.serveHeld(w, r, id, Hit); ok {
				return out, served
			}
			continue
		case status != http.StatusOK: // 404 or 410, already acted on by the fill
			return Outcome{}, next
		}
		if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
			// A held copy was stale and the upstream has a new one. This
			// request is answered by the upstream itself, right away; the
			// fill goes on for everybody else.
			return e.proxied(w, r, q, up, c, held)
		}
		return e.streamFill(w, r, f, Miss), served
	}
	return Fail(w, http.StatusBadGateway, Failed, up.Name, "the object could not be fetched"), served
}

// proxied answers one request from the upstream without caching it, and
// falls back to what is known when the upstream gives nothing to relay.
func (e *Engine) proxied(w http.ResponseWriter, r *http.Request, q LookupRequest, up *config.Upstream, c *upstream.Client, held *store.Meta) (Outcome, verdict) {
	id := q.id(up)
	out, status := e.passthrough(w, r, c, q.URL(up))
	switch {
	case out.Result != "":
		if status < 400 {
			e.negative.Forget(q.Repo.Name, up.Name, q.Name)
		}
		return out, served
	case status == http.StatusNotFound || status == http.StatusGone:
		e.notFound(id, q.Name, held != nil)
		return Outcome{}, next
	}
	if held != nil {
		if out, ok := e.serveHeld(w, r, id, Stale); ok {
			return out, served
		}
	}
	return Outcome{}, e.lastKnown(q, up)
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): the revalidated lookup over the candidates, and pass-through listings"
```

---

### Task 14: Engine: pages

A page is fetched whole and parsed by a format before it is served (spec §6.6, last paragraph). `Page` runs the same lookup and returns the document instead of writing a response; its body is read from the store only when the format asks for it, because the rendered-page LRU of Plan C is keyed by `Meta.FetchedAt` and usually does not need the bytes. Concurrent callers for the same page share one **flight**, which runs on the engine's context with a 2-minute bound, so that a caller who leaves does not fail the others. `PageFrom` asks one given upstream, which is what the file path of a format needs (spec §8.4 step 3); with `revalidate` a fresh copy is asked about anyway, unless it was checked less than 10 seconds ago.

**Files:**
- Create: `internal/cache/page.go`
- Create: `internal/cache/flight.go`
- Test: `internal/cache/page_test.go`

**Interfaces:**
- Consumes: Tasks 11 to 13; `(*upstream.Client).Page` (Task 6).
- Produces: `(*Engine).Page(ctx context.Context, q LookupRequest, header http.Header) (*Page, error)` (`header` is what the format asks the upstream with, `Accept`); `(*Engine).PageFrom(ctx, q LookupRequest, up *config.Upstream, header http.Header, revalidate bool) (*Page, error)`. Errors: `ErrDenied`, `ErrNotFound`, `ErrUpstream`, `ErrClosed`, or the caller's context error. Every caller of a flight gets its own `*Page`; the body of a 200 is shared between them: it is read-only.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/page_test.go`:

```go
package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

func pageRequest(g *rig, project string) LookupRequest {
	return LookupRequest{
		Repo: g.repo, Name: project, Key: "simple/" + project + "/page", Kind: store.KindPage, Package: project,
		URL: func(up *config.Upstream) string { return up.URL + "simple/" + project + "/" },
	}
}

var acceptJSON = http.Header{"Accept": {"application/vnd.pypi.simple.v1+json"}}

// body is the page's body, which must be there. It is only called from the
// test's own goroutine; a concurrent caller reads Body itself and hands the
// error back.
func body(t *testing.T, p *Page) string {
	t.Helper()
	b, err := p.Body()
	if err != nil {
		t.Fatalf("the body of the page: %v", err)
	}
	return string(b)
}

func TestPageLifecycle(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", `{"v":1}`)
	q := pageRequest(g, "requests")

	p, err := g.eng.Page(ctx, q, acceptJSON)
	if err != nil || body(t, p) != `{"v":1}` || p.Result != Miss || p.Upstream.Name != "up" || p.Meta.Kind != store.KindPage || !p.Asked {
		t.Fatalf("%+v, %v", p, err)
	}
	if up.lastRequest().Header.Get("Accept") != acceptJSON.Get("Accept") {
		t.Error("the format's Accept header must reach the upstream")
	}
	if !g.held(rawID("up", "simple/requests/page")) {
		t.Fatal("the page must be stored, as the upstream sent it")
	}
	p, _ = g.eng.Page(ctx, q, acceptJSON)
	if p.Result != Hit || p.Asked || up.hitsOf("/simple/requests/") != 1 {
		t.Fatalf("fresh: %s, asked=%v, after %d requests", p.Result, p.Asked, up.hitsOf("/simple/requests/"))
	}
	if body(t, p) != `{"v":1}` {
		t.Fatal("a held page reads its body from the store when it is asked for")
	}

	g.advance(2 * time.Hour)
	if p, _ = g.eng.Page(ctx, q, acceptJSON); p.Result != Hit || body(t, p) != `{"v":1}` || !p.Asked || up.hitsOf("/simple/requests/") != 2 {
		t.Fatalf("a 304 is a hit: %s", p.Result)
	}
	up.serve("/simple/requests/", `{"v":2}`)
	g.advance(2 * time.Hour)
	if p, _ = g.eng.Page(ctx, q, acceptJSON); p.Result != Miss || body(t, p) != `{"v":2}` {
		t.Fatalf("a new version: %s %s", p.Result, body(t, p))
	}

	up.setDown(true)
	g.advance(2 * time.Hour)
	if p, err = g.eng.Page(ctx, q, acceptJSON); err != nil || p.Result != Stale || body(t, p) != `{"v":2}` {
		t.Fatalf("upstream down: %+v, %v", p, err)
	}
	if _, err = g.eng.Page(ctx, pageRequest(g, "never-seen"), acceptJSON); !errors.Is(err, ErrUpstream) {
		t.Fatalf("nothing held, nothing known: %v", err)
	}
}

// A held page is not read until its body is asked for: the rendered-page
// cache of a format is keyed on Meta and usually needs no bytes at all.
func TestAHeldPageIsNotReadUntilItsBodyIsAsked(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || p.Result != Hit {
		t.Fatalf("%+v, %v", p, err)
	}
	// The copy goes before anybody asks for the bytes: Meta is still there,
	// and Body says what happened instead of pretending.
	if err := g.eng.Delete(ctx, rawID("up", "simple/requests/page")); err != nil {
		t.Fatal(err)
	}
	if p.Meta == nil || p.Meta.Size != int64(len("the page")) {
		t.Fatalf("meta %+v", p.Meta)
	}
	if _, err := p.Body(); err == nil {
		t.Error("a copy that went away must not read as an empty page")
	}
}

// A Page describes one version of one copy. If the copy is replaced between
// the lookup and the read — which any lookup that gets a 200 in between does
// — Body says so instead of handing back bytes whose size, digest and
// fetch time its Meta does not describe.
func TestAReplacedCopyIsNotReadUnderTheOldMeta(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "version one")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	first, err := g.eng.Page(ctx, q, nil) // a hit, whose bytes nobody has asked for yet
	if err != nil || first.Result != Hit {
		t.Fatalf("%+v, %v", first, err)
	}
	up.serve("/simple/requests/", "version two")
	g.advance(2 * time.Hour)
	second, err := g.eng.Page(ctx, q, nil)
	if err != nil || second.Result != Miss {
		t.Fatalf("%+v, %v", second, err)
	}
	if _, err := first.Body(); !errors.Is(err, ErrReplaced) {
		t.Errorf("the older page read %v, where the copy it describes is gone", err)
	}
	if first.Meta.Size != int64(len("version one")) {
		t.Error("the older page still describes the version it was looked up at")
	}
	if body(t, second) != "version two" {
		t.Error("the page looked up after the change reads the new bytes")
	}
}

// A 304 only moves CheckedAt, and that is enough: sameCopy is what the engine
// means by "the same version" everywhere else, and a page whose Meta is a
// revalidation behind looks itself up again — one Stat, since the copy is
// held.
func TestAConfirmedCopyAlsoReplacesAnOlderPage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	first, err := g.eng.Page(ctx, q, nil)
	if err != nil || first.Result != Hit {
		t.Fatalf("%+v, %v", first, err)
	}
	g.advance(2 * time.Hour)
	second, err := g.eng.Page(ctx, q, nil) // a 304: the upstream confirms the copy
	if err != nil || second.Result != Hit || !second.Asked {
		t.Fatalf("%+v, %v", second, err)
	}
	if _, err := first.Body(); !errors.Is(err, ErrReplaced) {
		t.Errorf("a copy whose CheckedAt moved is not the copy the older page describes: %v", err)
	}
	if body(t, second) != "the page" {
		t.Error("the page looked up after the 304 reads its body")
	}
}

// Every caller of a flight that ended in a 304 is handed a page it can read:
// the leader's Meta and a follower's are both a revalidation behind the store
// once confirm moved CheckedAt, so the sidecar is read again for all of them.
func TestEveryCallerOfA304ReadsThePage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	g.advance(2 * time.Hour)
	// The upstream holds its 304 until every caller has joined the flight.
	release := make(chan struct{})
	etag := `"` + sum("the page")[:16] + `"`
	up.handle("/simple/requests/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		if r.Header.Get("If-None-Match") != etag {
			t.Errorf("the flight must ask conditionally: %q", r.Header.Get("If-None-Match"))
		}
		w.WriteHeader(http.StatusNotModified)
	})
	const callers = 4
	type answer struct {
		page *Page
		body string
		err  error
	}
	answers := make(chan answer, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Nothing is reported from here: the test goroutine judges.
			p, err := g.eng.Page(ctx, q, nil)
			if err != nil {
				answers <- answer{err: err}
				return
			}
			b, err := p.Body()
			answers <- answer{page: p, body: string(b), err: err}
		}()
	}
	eventually(t, "the followers to join the flight", func() bool { return g.eng.m.coalesced.Value("tools") == callers-1 })
	close(release)
	wg.Wait()
	close(answers)
	for got := range answers {
		if got.err != nil {
			t.Fatalf("a caller of the 304 flight: %v", got.err)
		}
		if got.body != "the page" || got.page.Result != Hit || !got.page.Asked {
			t.Fatalf("%q, %s, asked=%v", got.body, got.page.Result, got.page.Asked)
		}
	}
	if n := up.hitsOf("/simple/requests/"); n != 2 {
		t.Errorf("%d upstream requests: the four callers share one revalidation", n-1)
	}
}

// The page twin of TestAPutMetaThatFailsOnA304StillServes (lookup_test.go): a
// sidecar that cannot be rewritten must not leave a page carrying a Meta the
// store disagrees with, which no later lookup could ever agree with again.
func TestAPutMetaThatFailsOnA304StillReadsThePage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	g.eng.store = noPutMeta{g.eng.store}
	g.advance(2 * time.Hour)
	for round := 0; round < 2; round++ {
		p, err := g.eng.Page(ctx, q, nil)
		if err != nil || p.Result != Hit || !p.Asked {
			t.Fatalf("round %d: %+v, %v", round, p, err)
		}
		if b, err := p.Body(); err != nil || string(b) != "the page" {
			t.Fatalf("round %d: %q, %v", round, b, err)
		}
		g.settle() // the flight leaves the table a moment after it answered
	}
	// The copy was not confirmed, so the next lookup asks again.
	before := up.hitsOf("/simple/requests/")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	if up.hitsOf("/simple/requests/") != before+1 {
		t.Error("a sidecar that was not refreshed is asked about again")
	}
}

func TestPageErrors(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"evil-*"}
	if _, err := g.eng.Page(ctx, pageRequest(g, "evil-pkg"), nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v", err)
	}
	// PageFrom is an entry point of its own: a format that reaches it by its
	// own path must not be the way around the deny list.
	if _, err := g.eng.PageFrom(ctx, pageRequest(g, "evil-pkg"), g.upstream("up"), nil, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("PageFrom: %v", err)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("a denied name reached the upstream %d times", n)
	}
	if _, err := g.eng.Page(ctx, pageRequest(g, "absent"), nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := g.eng.Page(cancelled, pageRequest(g, "other"), nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller who left: %v", err)
	}
}

// Requests for the same page at the same time share one upstream request.
func TestPagesAreCoalesced(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	g.ups["up"].handle("/simple/boto3/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte("page"))
	})
	const callers = 20
	var wg sync.WaitGroup
	type answer struct {
		page *Page
		body string
		err  error
	}
	results := make(chan answer, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Nothing is reported from here: the test goroutine judges.
			p, err := g.eng.Page(ctx, pageRequest(g, "boto3"), nil)
			if err != nil {
				results <- answer{err: err}
				return
			}
			b, err := p.Body()
			results <- answer{page: p, body: string(b), err: err}
		}()
	}
	// Every caller but the leader has joined the flight: they are all
	// waiting for the one request the upstream is holding.
	eventually(t, "the callers to join the flight", func() bool { return g.eng.m.coalesced.Value("tools") == callers-1 })
	close(release)
	wg.Wait()
	close(results)
	pages := map[*Page]bool{}
	for got := range results {
		if got.err != nil || got.body != "page" {
			t.Fatalf("%q, %v", got.body, got.err)
		}
		if pages[got.page] {
			t.Fatal("two callers were handed the same *Page: what one does to it is nobody else's business")
		}
		pages[got.page] = true
	}
	if n := g.ups["up"].hitsOf("/simple/boto3/"); n != 1 {
		t.Fatalf("%d upstream requests for one page", n)
	}
}

// Callers of one flight share the bytes, which are read-only, and nothing
// else: each gets its own value, and its own Meta.
func TestEveryCallerOfAFlightGetsItsOwnPage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	g.ups["up"].handle("/simple/s/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		io.WriteString(w, "the page")
	})
	pages := make(chan *Page, 2)
	for i := 0; i < 2; i++ {
		go func() {
			p, _ := g.eng.Page(ctx, pageRequest(g, "s"), nil)
			pages <- p
		}()
	}
	eventually(t, "the second caller to join", func() bool { return g.eng.m.coalesced.Value("tools") == 1 })
	close(release)
	a, b := <-pages, <-pages
	if a == nil || b == nil {
		t.Fatalf("%+v %+v", a, b)
	}
	if a == b || a.Meta == b.Meta {
		t.Fatal("the callers were handed the same value")
	}
	if body(t, a) != "the page" || body(t, b) != "the page" {
		t.Fatal("both must carry the page")
	}
	// The bytes themselves are shared on purpose, and read-only.
	ab, _ := a.Body()
	bb, _ := b.Body()
	if &ab[0] != &bb[0] {
		t.Error("the body of one answer is not copied per caller")
	}
	a.Result = Stale // what one caller does must not reach the other
	if b.Result != Miss {
		t.Errorf("the second caller saw %s", b.Result)
	}
}

// The flight belongs to nobody: the leader's caller leaving does not fail
// the followers.
func TestAFlightSurvivesItsLeader(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	defer close(release)
	g.ups["up"].handle("/simple/leader/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.Write([]byte("the page"))
	})
	leaderCtx, cancel := context.WithCancel(ctx)
	leaderDone := make(chan error, 1)
	go func() {
		_, err := g.eng.Page(leaderCtx, pageRequest(g, "leader"), nil)
		leaderDone <- err
	}()
	eventually(t, "the leader's request", func() bool { return g.ups["up"].hitsOf("/simple/leader/") == 1 })

	followerDone := make(chan *Page, 1)
	go func() {
		p, _ := g.eng.Page(ctx, pageRequest(g, "leader"), nil)
		followerDone <- p
	}()
	eventually(t, "the follower to join", func() bool { return g.eng.m.coalesced.Value("tools") == 1 })
	cancel()
	if err := <-leaderDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("the leader: %v", err)
	}
	release <- struct{}{} // let the one upstream request answer
	p := <-followerDone
	if p == nil || body(t, p) != "the page" {
		t.Fatalf("the follower must still get its page: %+v", p)
	}
}

// A page that the upstream no longer has: the copy goes, like any object.
func TestAPage404RemovesTheCopy(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/dead/", "the page")
	q := pageRequest(g, "dead")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	id := rawID("up", "simple/dead/page")
	if !g.held(id) {
		t.Fatal("the page must be stored")
	}
	up.remove("/simple/dead/")
	g.advance(2 * time.Hour)
	if _, err := g.eng.Page(ctx, q, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if g.held(id) {
		t.Error("an upstream 404 removes the copy")
	}
	if _, ok, _ := g.ix.Get("tools", "up", id.Key); ok {
		t.Error("the index row must go with the copy")
	}
	// And it is remembered: the upstream is not asked again straight away.
	before := up.hitsOf("/simple/dead/")
	if _, err := g.eng.Page(ctx, q, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if up.hitsOf("/simple/dead/") != before {
		t.Error("a fresh negative entry answers without asking")
	}
}

// PageFrom is an entry point of its own, so the pin rule is checked there as
// well as the deny list: a name pinned to one upstream must not be fetched
// from another because a caller named it (spec §8.4).
func TestPageFromRefusesAnUpstreamThatIsNotACandidate(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first", names: []string{"internal-*"}}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/simple/internal-tool/", "the wrong page")
	q := pageRequest(g, "internal-tool")
	if _, err := g.eng.PageFrom(ctx, q, g.upstream("second"), nil, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("an upstream that does not serve the name: %v", err)
	}
	if n := g.ups["second"].totalHits(); n != 0 {
		t.Errorf("a pinned name reached the wrong upstream %d times", n)
	}
	// The upstream the name is pinned to still answers.
	g.ups["first"].serve("/simple/internal-tool/", "the right page")
	p, err := g.eng.PageFrom(ctx, q, g.upstream("first"), nil, false)
	if err != nil || body(t, p) != "the right page" {
		t.Fatalf("%+v, %v", p, err)
	}
}

// PageFrom asks one given upstream: what the file path of a format needs.
func TestPageFrom(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/simple/requests/", "second's page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.PageFrom(ctx, q, g.upstream("first"), nil, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("first: %v", err)
	}
	p, err := g.eng.PageFrom(ctx, q, g.upstream("second"), nil, false)
	if err != nil || body(t, p) != "second's page" {
		t.Fatalf("second: %+v, %v", p, err)
	}
	g.ups["second"].setDown(true)
	g.advance(2 * time.Hour)
	if p, err = g.eng.PageFrom(ctx, q, g.upstream("second"), nil, false); err != nil || p.Result != Stale {
		t.Fatalf("stale: %+v, %v", p, err)
	}
	g.ups["first"].setDown(true)
	g.advance(2 * time.Hour)
	if _, err = g.eng.PageFrom(ctx, pageRequest(g, "unknown"), g.upstream("first"), nil, false); !errors.Is(err, ErrUpstream) {
		t.Fatalf("down and unknown: %v", err)
	}
}

// A file that is not on the page can mean the page is out of date: the
// format asks for it again, but not more often than revalidateFloor.
func TestPageFromWithRevalidate(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "version one")
	q := pageRequest(g, "requests")
	p, err := g.eng.PageFrom(ctx, q, g.upstream("up"), nil, false)
	if err != nil || p.Result != Miss {
		t.Fatalf("%+v, %v", p, err)
	}
	// The copy is fresh and was just checked: asking again would be a way to
	// hammer the upstream.
	g.advance(revalidateFloor - time.Second)
	if p, _ = g.eng.PageFrom(ctx, q, g.upstream("up"), nil, true); p.Result != Hit || p.Asked || up.hitsOf("/simple/requests/") != 1 {
		t.Fatalf("%s, asked=%v, %d requests", p.Result, p.Asked, up.hitsOf("/simple/requests/"))
	}
	// Past the floor, and still well inside the ttl, the upstream is asked.
	g.advance(2 * time.Second)
	up.serve("/simple/requests/", "version two")
	p, err = g.eng.PageFrom(ctx, q, g.upstream("up"), nil, true)
	if err != nil || p.Result != Miss || body(t, p) != "version two" || !p.Asked {
		t.Fatalf("%+v, %v", p, err)
	}
	// Without revalidate the fresh copy answers again.
	if p, _ = g.eng.PageFrom(ctx, q, g.upstream("up"), nil, false); p.Result != Hit || p.Asked {
		t.Fatalf("%s, asked=%v", p.Result, p.Asked)
	}
}

func TestLowDiskPagesAreServedButNotStored(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	g.eng.SetLowDisk(true)
	id := rawID("up", "simple/requests/page")
	p, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil)
	if err != nil || body(t, p) != "page" || g.held(id) {
		t.Fatalf("%+v, %v", p, err)
	}
	if p.Result != Miss || !p.Asked {
		t.Errorf("a page that came from the upstream is a miss that asked: %s, asked=%v", p.Result, p.Asked)
	}
	// Commit is what fills these three in, and it never ran: a caller must
	// still get the Meta shape a stored page has.
	if p.Meta.Repo != id.Repo || p.Meta.Upstream != id.Upstream || p.Meta.Key != id.Key {
		t.Errorf("the Meta of a page that was not stored does not name its object: %+v", p.Meta)
	}
}

// conflictStore is a store whose commits fail the way a path that is both a
// file and a directory does (spec §4.3). It counts the temporary files it was
// asked for, which is how a test sees whether a page was written again.
type conflictStore struct {
	store.Store
	temps atomic.Int32
}

func (c *conflictStore) TempFile() (*os.File, error) {
	c.temps.Add(1)
	return c.Store.TempFile()
}

func (c *conflictStore) Commit(_ context.Context, _ store.ID, tmp *os.File, _ *store.Meta) error {
	store.Discard(tmp)
	return store.ErrConflict
}

// A page whose path cannot be stored is served all the same, and remembered:
// the next lookups do not write it again for nothing, exactly as a download
// that conflicts is not downloaded again (receive, fill.go).
func TestAPageThatCannotBeStoredIsServedAndRemembered(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	st := &conflictStore{Store: g.eng.store}
	g.eng.store = st
	q := pageRequest(g, "requests")
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || body(t, p) != "page" || p.Result != Miss {
		t.Fatalf("%+v, %v", p, err)
	}
	if g.held(rawID("up", "simple/requests/page")) {
		t.Fatal("a commit that conflicts must cache nothing")
	}
	if n := st.temps.Load(); n != 1 {
		t.Fatalf("%d temporary files for one lookup", n)
	}
	g.settle()
	if p, err = g.eng.Page(ctx, q, nil); err != nil || body(t, p) != "page" {
		t.Fatalf("the second lookup: %+v, %v", p, err)
	}
	if n := st.temps.Load(); n != 1 {
		t.Errorf("the page was written again: %d temporary files for two lookups", n)
	}
	var warnings int
	for _, ev := range g.events.Recent() {
		if ev.Level == "warn" && strings.Contains(ev.Message, "cannot be stored") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("%d warnings for one unstorable page: it is raised once per key", warnings)
	}
}

// A page whose write finds no room left switches the engine to pass-through,
// just as a download that fails the same way does (e.local, fill.go).
func TestAPageThatFindsNoRoomSwitchesToPassThrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	g.eng.store = fullStore{g.eng.store}
	p, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil)
	if err != nil || body(t, p) != "page" {
		t.Fatalf("%+v, %v", p, err)
	}
	if !g.eng.lowDisk.Load() {
		t.Error("a page that could not be written for want of room must switch the engine to pass-through")
	}
	if g.held(rawID("up", "simple/requests/page")) {
		t.Error("nothing is stored when there is no room")
	}
}

// Once the engine is closed no new flight starts.
func TestPageAfterClose(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	g.eng.Close()
	if _, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("got %v", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `g.eng.Page undefined`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/page.go`:

```go
package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/upstream"
)

// revalidateFloor is how recently a page must have been checked for a forced
// revalidation to be skipped: an anonymous request for a file name that is
// not on the page must not become a way to hammer an upstream (spec §8.4).
const revalidateFloor = 10 * time.Second

// Page runs the lookup of spec §6.3 for a small document. The errors are
// ErrDenied, ErrNotFound, ErrUpstream, ErrClosed and the caller's own.
func (e *Engine) Page(ctx context.Context, q LookupRequest, header http.Header) (*Page, error) {
	if Denied(q.Repo, q.Name) {
		return nil, ErrDenied
	}
	for _, up := range Candidates(q.Repo, q.Name) {
		page, v, err := e.page(ctx, q, up, header, false)
		if err != nil {
			return nil, err
		}
		switch v {
		case served:
			return page, nil
		case stop:
			return nil, ErrUpstream
		}
	}
	return nil, ErrNotFound
}

// PageFrom is the lookup of one given upstream: a fresh copy, else a
// revalidation, else the stale copy (spec §8.4 step 3). With revalidate the
// upstream is asked even about a fresh copy, unless it was checked less than
// revalidateFloor ago.
func (e *Engine) PageFrom(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, revalidate bool) (*Page, error) {
	// A format reaches this entry point by its own path, so the deny list and
	// the pin rule are checked here too: an entry point that trusts its caller
	// to have checked is an entry point around them both.
	if Denied(q.Repo, q.Name) {
		return nil, ErrDenied
	}
	if Candidate(q.Repo, up.Name, q.Name) == nil {
		return nil, ErrDenied
	}
	page, v, err := e.page(ctx, q, up, header, revalidate)
	if err != nil {
		return nil, err
	}
	switch v {
	case served:
		return page, nil
	case next:
		return nil, ErrNotFound
	}
	return nil, ErrUpstream
}

// page is the lookup of one candidate for a document.
func (e *Engine) page(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, revalidate bool) (*Page, verdict, error) {
	id := q.id(up)
	if e.client(q.Repo.Name, up) == nil {
		// A caller built a request for an upstream the engine does not have:
		// a bug of the caller, which must not read as an outage.
		e.log.Error("unknown upstream", "repo", q.Repo.Name, "upstream", up.Name)
		return nil, stop, ErrUpstream
	}
	for round := 0; round < 3; round++ {
		held := e.heldMeta(ctx, id)
		if held != nil && e.pageFresh(up, held, revalidate) {
			return e.heldPage(id, up, held, Hit, false), served, nil
		}
		if held == nil && e.negativeFresh(q, up) {
			return nil, next, nil
		}

		fl, err := e.fetchPage(ctx, q, up, header, held)
		switch {
		case errors.Is(err, errLookAgain):
			continue // the store changed under us
		case err != nil:
			return nil, stop, err
		}
		switch {
		case fl.err != nil || fl.status >= 500 || (fl.status != http.StatusOK && fl.status != http.StatusNotModified && fl.status != http.StatusNotFound && fl.status != http.StatusGone):
			// Step 5: the last known answer wins.
			if held != nil {
				return e.heldPage(id, up, held, Stale, true), served, nil
			}
			return nil, e.lastKnown(q, up), nil
		case fl.status == http.StatusOK:
			return fl.page.copy(), served, nil
		case fl.status == http.StatusNotModified:
			// The sidecar is read again, for the leader as much as for a
			// follower: the flight's confirm moved CheckedAt, so the Meta this
			// caller came in with — the leader's included — no longer describes
			// what the store holds, and heldPage's reader compares the two. One
			// Stat, since the copy is held; and when the rewrite failed, or the
			// copy went in between, what the store says is still the truth.
			held = e.heldMeta(ctx, id)
			if held == nil {
				return nil, e.lastKnown(q, up), nil
			}
			return e.heldPage(id, up, held, Hit, true), served, nil
		}
		return nil, next, nil // 404 or 410, acted on by the flight
	}
	return nil, stop, ErrUpstream
}

// pageFresh reports whether the copy can answer without asking the upstream.
func (e *Engine) pageFresh(up *config.Upstream, m *store.Meta, revalidate bool) bool {
	if !up.TTL.Fresh(m.CheckedAt, e.now()) {
		return false
	}
	return !revalidate || e.now().Sub(m.CheckedAt) < revalidateFloor
}

// heldMeta returns the sidecar of the copy the store holds, or nil.
func (e *Engine) heldMeta(ctx context.Context, id store.ID) *store.Meta {
	m, err := e.store.Stat(ctx, id)
	if err != nil {
		return nil
	}
	return m
}

// heldPage describes the copy the store holds. Its bytes are read only if
// the caller asks for them, on the engine's context: a format that keeps
// rendered pages usually needs no more than Meta.FetchedAt.
func (e *Engine) heldPage(id store.ID, up *config.Upstream, m *store.Meta, res Result, asked bool) *Page {
	e.stamps.Record(id, e.now()) // a served object, whichever way it is served (spec §6.7)
	return &Page{Meta: m, Upstream: up, Result: res, Asked: asked, read: func() ([]byte, error) {
		obj, cur, err := e.store.Open(e.ctx, id)
		if err != nil {
			return nil, err
		}
		// Open checks the file against the sidecar of the moment, not against
		// the one this page carries, so the sidecar it returns is what says
		// whether the bytes are still the ones Meta describes. Two routes lead
		// here: any lookup that got a 200 in between replaced the copy, and a
		// follower of a flight is never re-checked after it, so its Meta can
		// already be a version behind. Either way the caller gets ErrReplaced
		// and looks the page up again, rather than bytes under the wrong Meta.
		if !sameCopy(cur, m) {
			obj.Close()
			return nil, ErrReplaced
		}
		defer obj.Close()
		return io.ReadAll(io.LimitReader(obj, upstream.MaxPage))
	}}
}
```

Create `internal/cache/flight.go`:

```go
package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// pageTimeout bounds one page request with its retries. It belongs to the
// flight, not to a client: a client that leaves does not fail the others.
const pageTimeout = 2 * time.Minute

// fetchPage asks the upstream for a page, conditionally when a copy is
// held, or joins the request already in progress for it. It returns
// errLookAgain when the store changed under the caller, and the caller's
// error when ctx ends first.
func (e *Engine) fetchPage(ctx context.Context, q LookupRequest, up *config.Upstream, header http.Header, held *store.Meta) (*flight, error) {
	id := q.id(up)
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil, ErrClosed
	}
	fl := e.flights[id]
	leader := fl == nil
	if leader {
		// Nobody is asking: what the caller saw can be one version old,
		// because the flight that replaced it has just left the table.
		if m, err := e.store.Stat(e.ctx, id); (err == nil) != (held != nil) || (err == nil && held != nil && !sameCopy(m, held)) {
			e.mu.Unlock()
			return nil, errLookAgain
		}
		fl = &flight{done: make(chan struct{})}
		e.flights[id] = fl
		e.wg.Add(1)
	} else {
		e.m.coalesced.Inc(id.Repo)
	}
	e.mu.Unlock()

	if leader {
		go func() {
			defer e.wg.Done()
			e.flyPage(fl, q, up, header, held)
			e.mu.Lock()
			delete(e.flights, id)
			e.mu.Unlock()
			close(fl.done)
		}()
	}
	select {
	case <-fl.done:
		return fl, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// flyPage performs the request of a flight and acts on the answer.
func (e *Engine) flyPage(fl *flight, q LookupRequest, up *config.Upstream, header http.Header, held *store.Meta) {
	ctx, cancel := context.WithTimeout(e.ctx, pageTimeout)
	defer cancel()
	id := q.id(up)
	h := header.Clone()
	if h == nil {
		h = http.Header{}
	}
	if held != nil {
		if held.ETag != "" {
			h.Set("If-None-Match", held.ETag)
		}
		if held.LastModified != "" {
			h.Set("If-Modified-Since", held.LastModified)
		}
	}
	resp, err := e.client(q.Repo.Name, up).Page(ctx, q.URL(up), h)
	if err != nil {
		fl.err = err
		return
	}
	fl.status = resp.Status
	switch resp.Status {
	case http.StatusOK:
		now := e.now()
		sum := sha256.Sum256(resp.Body)
		// Repo, Upstream and Key are what Commit would fill in; they are set
		// here so that a page served without being stored — under low disk, or
		// after a storage failure — still names its object, exactly like the
		// Meta a Stat of the same page gives.
		m := &store.Meta{
			Repo: id.Repo, Upstream: id.Upstream, Key: id.Key,
			Kind: q.Kind, Name: q.Package, URL: q.URL(up), Size: int64(len(resp.Body)), SHA256: hex.EncodeToString(sum[:]),
			ContentType: contentType(firstNonEmpty(resp.Header.Get("Content-Type"), q.ContentType)),
			ETag:        resp.Header.Get("ETag"), LastModified: resp.Header.Get("Last-Modified"),
			FetchedAt: now, CheckedAt: now,
		}
		e.negative.Forget(q.Repo.Name, up.Name, q.Name)
		e.keepPage(ctx, id, resp.Body, m)
		// The body is shared by every follower of this flight: read-only.
		fl.page = &Page{Meta: m, Upstream: up, Result: Miss, Asked: true, body: resp.Body}
	case http.StatusNotModified:
		if held != nil {
			e.confirm(ctx, id, held)
		}
	case http.StatusNotFound, http.StatusGone:
		// Drawn once, by the flight, before it leaves the table.
		e.notFound(id, q.Name, held != nil)
	}
}

// keepPage stores a page. A page that cannot be stored is still served, and
// the failure has the same consequences as a download's (receive, fill.go):
// a path that is both a file and a directory is remembered, so that the next
// lookups do not try to store it again, and a disk with no room left switches
// the engine to pass-through straight away.
func (e *Engine) keepPage(ctx context.Context, id store.ID, body []byte, m *store.Meta) {
	if e.lowDisk.Load() || e.cannotStore(id) {
		return
	}
	tmp, err := e.store.TempFile()
	if err != nil {
		e.notStored(id, err)
		return
	}
	if _, err := tmp.Write(body); err != nil {
		store.Discard(tmp)
		e.notStored(id, err)
		return
	}
	if err := e.commit(ctx, id, tmp, m); err != nil {
		e.notStored(id, err)
	}
}

// notStored draws the consequences of a page that could not be stored, the
// way receive draws them for a download (fill.go).
func (e *Engine) notStored(id store.ID, err error) {
	switch {
	case errors.Is(err, store.ErrConflict):
		// The path cannot be stored (spec §4.3): it is remembered, so that the
		// next lookups serve the page without writing for nothing. The warning
		// is raised once per key, not once per request.
		if e.unstorable.Put(id.Repo, id.Upstream, id.Key, e.now()) {
			e.event("warn", id.Repo, id.Upstream, "%s cannot be stored (a path that is both a file and a directory), served without caching", id.Key)
		}
	case errors.Is(err, syscall.ENOSPC):
		e.SetLowDisk(true)
	}
	e.log.Warn("page not stored", "id", id.String(), "err", err)
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=5 ./internal/cache/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): page lookups with shared flights"
```

---

### Task 15: Engine: status for the dashboard

What the dashboard of Plan D shows next to the figures (spec §11.3): whether the engine is in low-disk mode, per repo the downloads in flight, per upstream whether the breaker is open and the last error with its time (never with a query string). The engine sets the low-disk flag itself on `ENOSPC`; only the disk watch of Plan D clears it, and it must look at inodes as well as bytes.

**Files:**
- Create: `internal/cache/status.go`
- Test: `internal/cache/status_test.go`

**Interfaces:**
- Consumes: Task 11; `(*upstream.Client).BreakerOpen`, `LastError` (Task 5).
- Produces: `type Status struct{ LowDisk bool; Repos []RepoStatus }`, `type RepoStatus struct{ Name, Format string; DownloadsInFlight int; Upstreams []UpstreamStatus }`, `type UpstreamStatus struct{ Name string; BreakerOpen bool; LastError string; LastErrorAt time.Time }`; `(*Engine).Status() Status`.

- [ ] **Step 1: Write the failing tests**

Create `internal/cache/status_test.go`:

```go
package cache

import (
	"io"
	"net/http"
	"testing"
)

// Status is what the dashboard of Plan D reads: one line per repo, one per
// upstream, and nothing that has to be computed twice.
func TestStatusOfAFreshEngine(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	st := g.eng.Status()
	if len(st.Repos) != 1 || st.Repos[0].Name != "tools" || st.Repos[0].Format != "raw" ||
		st.Repos[0].DownloadsInFlight != 0 || len(st.Repos[0].Upstreams) != 2 {
		t.Fatalf("%+v", st)
	}
	for i, want := range []string{"first", "second"} {
		us := st.Repos[0].Upstreams[i]
		if us.Name != want || us.BreakerOpen || us.LastError != "" || !us.LastErrorAt.IsZero() {
			t.Errorf("a fresh upstream: %+v", us)
		}
	}
	if st.LowDisk {
		t.Error("a fresh engine has room")
	}
	g.eng.SetLowDisk(true)
	if !g.eng.Status().LowDisk {
		t.Error("the dashboard must be able to say why nothing is being cached")
	}
}

func TestStatusShowsBreakersAndLastErrors(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first"}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/a.bin", "from second")
	g.ups["first"].setDown(true)
	for i := 0; i < 5; i++ {
		g.mustGet("/raw/x" + formatInt(int64(i)))
	}
	up := g.eng.Status().Repos[0].Upstreams[0]
	if !up.BreakerOpen || up.LastError == "" || !up.LastErrorAt.Equal(g.clock.now()) {
		t.Fatalf("after five failures: %+v", up)
	}
	if g.eng.Status().Repos[0].Upstreams[1].BreakerOpen {
		t.Error("the second upstream is fine")
	}
	// An upstream that keeps failing says so once a minute, and no more.
	warnings := 0
	for _, ev := range g.events.Recent() {
		if ev.Level == "warn" && ev.Upstream == "first" && ev.Message != "" {
			warnings++
		}
	}
	if warnings != 2 { // the failures, once, and the breaker opening
		t.Errorf("events: %+v", g.events.Recent())
	}
}

// Downloads in flight are what an operator watches during a build.
func TestStatusCountsDownloadsInFlight(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release := make(chan struct{})
	defer close(release)
	started := make(chan struct{})
	g.ups["up"].handle("/slow.bin", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "a start")
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	go g.get("/raw/slow.bin")
	<-started
	eventually(t, "the download to be counted", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/cache/`
Expected: FAIL to build with `g.eng.Status undefined`.

- [ ] **Step 3: Write the implementation**

Create `internal/cache/status.go`:

```go
package cache

import "time"

// Status is what the engine can tell an operator about itself: what is
// downloading and how every upstream is doing (spec §11.3). It is a snapshot,
// safe to render as it is.
type Status struct {
	LowDisk bool // what is not held is proxied, not cached
	Repos   []RepoStatus
}

// RepoStatus is one configured repo, in the order of the configuration.
type RepoStatus struct {
	Name              string
	Format            string
	DownloadsInFlight int
	Upstreams         []UpstreamStatus
}

// UpstreamStatus is one upstream of a repo.
type UpstreamStatus struct {
	Name        string
	BreakerOpen bool
	LastError   string    // the last failure, "" while the upstream has not failed
	LastErrorAt time.Time // when it happened
}

// Status reports the state of every configured repo and upstream.
func (e *Engine) Status() Status {
	st := Status{LowDisk: e.lowDisk.Load(), Repos: make([]RepoStatus, 0, len(e.cfg.Repos))}
	for _, repo := range e.cfg.Repos {
		rs := RepoStatus{
			Name: repo.Name, Format: repo.Format,
			DownloadsInFlight: int(e.m.inFlight.Value(repo.Name)),
			Upstreams:         make([]UpstreamStatus, 0, len(repo.Upstreams)),
		}
		for _, up := range repo.Upstreams {
			us := UpstreamStatus{Name: up.Name}
			if c := e.clients[clientKey{repo.Name, up.Name}]; c != nil {
				us.BreakerOpen = c.BreakerOpen()
				us.LastError, us.LastErrorAt = c.LastError()
			}
			rs.Upstreams = append(rs.Upstreams, us)
		}
		st.Repos = append(st.Repos, rs)
	}
	return st
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=20 ./internal/cache/ ./internal/upstream/ ./internal/metrics/ && make vet && make test && make build`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The twenty runs are the plan's stability gate.

- [ ] **Step 5: Commit**

```bash
git add internal/cache
git commit -m "feat(cache): engine status for the dashboard"
```

---

## Done criteria for Plan B

- `make vet`, `make test` and `make build` pass. `CGO_ENABLED=1 go test -race -count=20 ./internal/cache/ ./internal/upstream/` passes on macOS and on Linux.
- Every engine case of spec §13.1 has a test: slow bodies, a disconnect in the middle of a body (with and without a declared length), 304, 404, 410, 5xx, a wrong hash, a redirect across hosts, 50 concurrent requesters for one key, a client that gives up, Range and HEAD on a miss, a store that reports a full disk, the breaker opening and closing (also with every download slot taken), the last known answer, pins under outage.
- One download serves every concurrent requester, each of whom receives bytes before the download is over; a client that leaves does not abort it; nothing is left in `tmp/` after a failure.
- A pinned name never reaches another upstream, including while its own upstream is down; only a clean 404 or 410 moves to the next candidate.
- The metrics endpoint's client counters are read from the tallies: the two cannot disagree.

## What the later plans build on

| Plan | Uses from Plan B |
|---|---|
| C (formats, server) | `cache.Engine`: `Page` and `PageFrom` (a project page, with `Meta.FetchedAt` as the key of the rendered-page LRU and `Body()` only when it must render; `revalidate` for the file that a page does not list), `ServeFile` with a lazy `Resolve`, `ServeRevalidated` and `ServePassthrough` for raw, `Record` for the pages it renders itself; `Page.Body()` may return `ErrReplaced` (the copy changed since the lookup) or `store.ErrNotFound`: look the page up again, once, then answer 502 — never loop unbounded; `Options.OnRequest` for the request log, `Fail` and `CacheHeader` for its own 403, 404 and 406, `Denied`, `Candidates`, `Candidate`. Its `ResponseWriter` wrappers must implement `io.ReaderFrom`, its recover middleware must re-panic `http.ErrAbortHandler`, and its server sets rolling write deadlines so that a stalled client cannot hold a descriptor for ever. `metrics.Registry.WriteText` for `/_metrics`. |
| D (workers, admin, dashboard) | `Engine.Stamps().Drain()` into `index.ApplyAccess` (a batch whose write failed must be recorded again, not lost), `metrics.Tallies.Snapshot()` differences into `index.AddStats` (`index.Counters(counts)` converts), `Engine.Delete` and `Engine.Invalidate` for cleanup, purge and invalidate, so that they never race a commit, `Engine.SetLowDisk` from the disk watch, `Engine.Status` and `metrics.Events.Recent` for the dashboard. |
| The S3 step | The fill's table, references, shared descriptor, broadcast and commit do not care where the bytes come from; what is HTTP-specific sits in `download` and `receive`. Making S3 a second source of fills is a modest refactor of those two functions, not a rewrite. |

## Amendments after the reviews (already in the code above)

The plan was executed task by task with a review after each and a whole-branch review at the end; the code blocks above are the repository after every fix. What the reviews changed, so that a reader of the spec knows why the code reads as it does:

- **One breaker report per request** (Task 5). A body-bearing answer reports nothing at header time; the watched body reports once — `Failure` on its first read error (`Abandoned` when it is the caller who cancelled), `Success` on `io.EOF` or on `Close`. A 5xx reports `Failure` at header time and its body is silent. The probe's headers close the breaker (`Breaker.Probed`) without touching the failure count, so the first download after an outage does not hold the other requests off; the probe's own body then reopens (a failure) or resets (a success). `Allow()` returns `(allowed, probe bool)`.
- **Credentials never leave the upstream's host** (Task 5): `checkRedirect` drops `Authorization` unless the target's hostname equals the upstream's (Go alone would keep it for sub-domains), and always when https is left; a caller-supplied `Authorization` is dropped off-host too; a refused URL is named without its query.
- **`ErrReplaced`** (Task 14, final review): `Page.Body()` compares the sidecar `store.Open` returns with the `Meta` of the lookup (`sameCopy`) and never returns bytes the `Meta` does not describe. A page confirmed by a 304 is handed back under the sidecar re-read from the store (leader and follower alike), and `confirm` stamps a copy, so a failed `PutMeta` leaves no lie in memory.
- **Page storage failures act like a fill's** (Task 14): `ENOSPC` switches the engine to low disk from `keepPage` as from `receive`; `store.ErrConflict` feeds the unstorable set and raises its warning once; a 200's `Meta` names its object whether or not it is stored; `PageFrom` checks the deny list and the pin rule like `Page`.
- **An encoded body is refused, not cached** (final review): a fill whose 200 carries a `Content-Encoding` other than `identity` ends with an upstream-style error before anything is written (readers get a clean 502, or a held copy as stale; not a breaker failure, not a local failure) and one warning event; pass-through relays `Content-Encoding`. Storing the encoding in the sidecar is a later step (see below).
- The low-disk switch on a failed commit is a statement of its own, not a side effect of a log argument (Task 12). `Engine.Close` closes the clients' idle connections. Two engine tests settle before they count.

## Spec decisions left to Plans C and D

- **A non-404 4xx from an upstream** (401, 403): through a fill it is an upstream error (the last known answer wins); through pass-through it is relayed as `passthrough` and stops the candidate loop. §6.3 says "anything else is an upstream error"; the formats of Plan C decide what a 403 from an upstream means for a raw file and the spec is amended then.
- **`Content-Encoding` in the sidecar**: today such a body is refused. If an upstream that ignores `Accept-Encoding: identity` matters (object stores with encoding metadata), the sidecar gains the encoding and the hit path serves it back.
- **Page bodies** are fetched with transparent gzip (`upstream.Client.Page`); an encoding Go does not undo (br) would be stored as it came. Same decision as above.

## Deferred minors (the reviews' polish list, none blocking)

`metrics`: `Func` does not validate a sample's label count; the 13-field order of `Counts` is maintained by hand in three places (guarded by a round-trip test); no concurrent test for `Events`. `upstream`: a 50 ms sleep widens a window in one client test; `watchedBody.report` publishes the failure while `b.mu` is held; bytes read after a concurrent `Close` flushed are lost (< 1 MiB, aborted downloads only); `pageOnce` shadows its named return. `cache`: `keylock_test` uses a 50 ms `time.After` as a negative window; the ETag is `""` for a sidecar without a hash (every commit of this plan writes one); a 416 counts as a hit; `New` registers metric families before it builds the clients; `streamFill` assumes a 200 (both callers guarantee it); `store.Stat` runs under `e.mu` in `startFill`/`fetchPage` (Plan D's benchmark); `downloads_in_flight` counts fills queued for a slot; one 1 MiB buffer per streaming reader; the two 403s of `ServeFile` disagree about `Outcome.Upstream`; `negativeFresh` counts a negative-cache hit per candidate; `defer f.release()` inside the round loop (bounded at three); a page miss records no access stamp (the index row carries it); `heldMeta` hides store errors; three tests write `testRoutes` at test time; an HTTP/1.0 client of an unknown-length download whose commit failed gets a 502 rather than a pass-through; the refusal of an encoded body raises its event on every fill, not once per key. Test coverage gaps named by the reviews: `errLookAgain`, a 304 with no held copy, a 5xx page answer, `PageFrom` with `revalidate` on a stale copy, concurrent callers on a 404, a 404 from the first of two upstreams with a held copy, a retried 5xx with a large body being drained.
