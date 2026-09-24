//go:build crash

package crash

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"
)

// /_status is plan D's ruling 3: one versioned JSON document ("v": 1) carrying
// what the dashboard draws — the store, the repos, their counters, and whether
// the index is ready. This file is the suite's view of it: only the fields two
// tests read, so that a field added to the document does not touch this file.
//
// Two things about that document shape the tests below.
//
// Its **counters are live**. The store figures come from a snapshot the
// aggregates worker refreshes every 30 seconds (§10) and `figures_at` says
// when, but the per-repo counters are the index's stats rows plus the tallies
// this process has not flushed yet, so /_status reports the same hits, misses
// and bytes as /_metrics at every instant of this process's life. There is
// therefore nothing to wait for except the first aggregates pass, which is
// what brings a repo into the document at all.
//
// "Index rebuilding" is the false state of `index_ready`.
//
// The endpoint is not optional: a /_status that 404s is a failure of this
// suite, not a binary it makes allowances for.

type statusDoc struct {
	V          int       `json:"v"`
	Version    string    `json:"version"`
	IndexReady bool      `json:"index_ready"`
	FiguresAt  time.Time `json:"figures_at"`
	Store      struct {
		Bytes         int64 `json:"bytes"`
		MaxBytes      int64 `json:"max_bytes"`
		DiskFreeBytes int64 `json:"disk_free_bytes"`
	} `json:"store"`
	Repos []statusRepo `json:"repos"`
}

// statusRepo is one repo of that document: its identity, and its counters over
// the last 24 hours and over all time.
type statusRepo struct {
	Name   string         `json:"name"`
	Format string         `json:"format"`
	Bytes  int64          `json:"bytes"`
	Day    statusCounters `json:"day"`
	Total  statusCounters `json:"total"`
}

type statusCounters struct {
	ClientRequests    int64 `json:"client_requests"`
	Hits              int64 `json:"hits"`
	Misses            int64 `json:"misses"`
	BytesFromCache    int64 `json:"bytes_from_cache"`
	BytesFromUpstream int64 `json:"bytes_from_upstream"`
}

func (c statusCounters) bytes() int64 { return c.BytesFromCache + c.BytesFromUpstream }

func (d statusDoc) rebuilding() bool { return !d.IndexReady }

func (d statusDoc) repo(name string) (statusRepo, bool) {
	for _, r := range d.Repos {
		if r.Name == name {
			return r, true
		}
	}
	return statusRepo{}, false
}

// fetchStatus reads /_status. Anything but a 200 carrying the document this
// suite knows is a failure: both the endpoint and the counters in it are
// features that have landed (plan D ruling 3), and a test that skipped when
// they were missing would hide the day one of them goes away.
func fetchStatus(t *testing.T, in *instance) statusDoc {
	t.Helper()
	resp, err := http.Get(in.url("/_status"))
	if err != nil {
		t.Fatalf("GET /_status: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET /_status: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /_status: status %d: %s", resp.StatusCode, body)
	}
	var doc statusDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("GET /_status: the body is not the document this suite expects: %v\n%s", err, body)
	}
	if doc.V != 1 {
		t.Fatalf("GET /_status: document version %d, want 1 (plan D ruling 3)", doc.V)
	}
	return doc
}

// waitIndexReady blocks until /_status stops saying that the index is being
// rebuilt.
func waitIndexReady(t *testing.T, in *instance) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		if !fetchStatus(t, in).rebuilding() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("/_status still says the index is rebuilding after a minute")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// statusFigureLag is how long /_status is given to show a repo's traffic. The
// counters themselves are live — the document adds the tallies this process has
// not flushed yet to the rows it has — so what is waited for is the first
// aggregates pass that puts the repo in the document at all: one snapshot
// period (30 s), plus margin for a pass that fell just before the traffic.
const statusFigureLag = 45 * time.Second

// waitStatusFigures polls until the document covers the traffic the test made,
// and returns that repo's entry.
func waitStatusFigures(t *testing.T, in *instance, repo string, wantRequests int64) statusRepo {
	t.Helper()
	deadline := time.Now().Add(statusFigureLag)
	var last statusRepo
	for {
		doc := fetchStatus(t, in)
		r, found := doc.repo(repo)
		if !found {
			if time.Now().After(deadline) {
				t.Fatalf("/_status names no repo %q after %s: %+v", repo, statusFigureLag, doc.Repos)
			}
			time.Sleep(250 * time.Millisecond)
			continue
		}
		last = r
		if r.Total.ClientRequests >= wantRequests {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_status still reports %d client requests for %q after %s, and the run made %d "+
				"(the document adds the unflushed tallies to the stats rows, so it is not allowed to lag "+
				"/_metrics at all): %+v",
				last.Total.ClientRequests, repo, statusFigureLag, wantRequests, last)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
