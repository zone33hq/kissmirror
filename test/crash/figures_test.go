//go:build crash

package crash

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
)

// TestFiguresAgree is the figures test of spec §13.1 and acceptance criterion
// §13.2 item 9: after a scripted run with known traffic, /_status, /_metrics
// and the stats table report the same hits, misses and bytes.
//
// The traffic is scripted rather than sampled: every file of the fixture's raw
// tree is fetched once (a miss each) and then warmRuns more times (a hit
// each), so the expected figures are arithmetic, not a measurement. Three
// places must agree with them:
//
//	/_metrics      the in-memory counters of §11.4, read while the instance runs
//	/_status       the same counters as the dashboard draws them (ruling 3)
//	the stats table the hourly rows the stats worker writes, read from the
//	                index after an orderly shutdown, which is when the last
//	                flush happens (§10)
//
// A disagreement between any two of them is the bug this test exists for: one
// set of counters feeds all three (§11.4), so a difference means something is
// counted twice or not at all.
func TestFiguresAgree(t *testing.T) {
	const warmRuns = 4
	u := startUpstream(t, 1<<20, 0)
	in := newInstance(t, u.url())
	in.start()

	paths := cachedPaths()
	// Every request the script makes is counted here, from the answer the
	// mirror gave it. The traffic is scripted — one cold pass and warmRuns warm
	// ones — but the classification is what came back rather than what was
	// expected: a fill commits just after its last byte reaches the client
	// (spec §4.5), so a second request can legitimately be one more miss, and
	// a test that assumed otherwise would be asserting a race instead of the
	// figures.
	var hits, misses, bytesFromCache, bytesFromUpstream int64
	ask := func(p string) string {
		body, cache, status := in.get("/raw/" + p)
		if status != http.StatusOK {
			t.Fatalf("GET %s: status %d", p, status)
		}
		switch cache {
		case "hit":
			hits++
			bytesFromCache += int64(len(body))
		case "miss":
			misses++
			bytesFromUpstream += int64(len(body))
		default:
			t.Fatalf("GET %s answered %q: this suite's traffic is only hits and misses", p, cache)
		}
		return cache
	}

	for _, p := range paths {
		if ask(p) != "miss" {
			t.Fatalf("the first GET of %s was not a miss: the store was not empty", p)
		}
		// Ask again until it is a hit, so that the warm pass below really is
		// one. Each of those requests is counted by ask.
		for deadline := time.Now().Add(10 * time.Second); ask(p) != "hit"; {
			if time.Now().After(deadline) {
				t.Fatalf("GET %s never became a hit", p)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	for range warmRuns {
		for _, p := range paths {
			if ask(p) != "hit" {
				t.Fatalf("a warm GET of %s was not a hit", p)
			}
		}
	}
	wantHits, wantMisses := hits, misses
	wantBytesCache, wantBytesUpstream := bytesFromCache, bytesFromUpstream
	if wantMisses != int64(len(paths)) {
		t.Logf("note: %d misses for %d files (a fill that committed after its reader left)", wantMisses, len(paths))
	}
	t.Logf("scripted traffic: %d misses, %d hits, %d bytes from the upstream, %d from the cache",
		wantMisses, wantHits, wantBytesUpstream, wantBytesCache)

	// 1. /_metrics.
	m := in.metrics()
	gotHits := metric(m, "kissmirror_client_requests_total", `repo="raw"`, `result="hit"`)
	gotMisses := metric(m, "kissmirror_client_requests_total", `repo="raw"`, `result="miss"`)
	gotCache := metric(m, "kissmirror_client_response_bytes_total", `repo="raw"`, `source="cache"`)
	gotUpstream := metric(m, "kissmirror_client_response_bytes_total", `repo="raw"`, `source="upstream"`)
	if int64(gotHits) != wantHits || int64(gotMisses) != wantMisses {
		t.Errorf("/_metrics: %.0f hits and %.0f misses, want %d and %d", gotHits, gotMisses, wantHits, wantMisses)
	}
	if int64(gotCache) != wantBytesCache || int64(gotUpstream) != wantBytesUpstream {
		t.Errorf("/_metrics: %.0f bytes from the cache and %.0f from the upstream, want %d and %d",
			gotCache, gotUpstream, wantBytesCache, wantBytesUpstream)
	}

	// 2. /_status — the same counters as the dashboard draws them. The document
	// adds the tallies this process has not flushed yet to the rows it has, so
	// it equals /_metrics at every instant; the only wait is for the first
	// aggregates pass to put the repo in the document at all (status_test.go).
	r := waitStatusFigures(t, in, "raw", wantHits+wantMisses)
	if r.Total.Hits != wantHits || r.Total.Misses != wantMisses {
		t.Errorf("/_status: %d hits and %d misses, want %d and %d (and /_metrics says %.0f and %.0f)",
			r.Total.Hits, r.Total.Misses, wantHits, wantMisses, gotHits, gotMisses)
	}
	if got := r.Total.bytes(); got != wantBytesCache+wantBytesUpstream {
		t.Errorf("/_status: %d bytes served, want %d", got, wantBytesCache+wantBytesUpstream)
	}
	if r.Total.BytesFromCache != wantBytesCache || r.Total.BytesFromUpstream != wantBytesUpstream {
		t.Errorf("/_status: %d bytes from the cache and %d from the upstream, want %d and %d",
			r.Total.BytesFromCache, r.Total.BytesFromUpstream, wantBytesCache, wantBytesUpstream)
	}
	// The 24-hour window holds this run too: it just happened.
	if r.Day.Hits != wantHits || r.Day.Misses != wantMisses {
		t.Errorf("/_status: the day window says %d hits and %d misses, want %d and %d",
			r.Day.Hits, r.Day.Misses, wantHits, wantMisses)
	}

	// And it agrees with /_metrics read a second time, after the document: the
	// two are the same counters, so a difference here is one of them drifting
	// (this suite makes no traffic of its own between the two reads besides
	// the /_status and /_metrics requests, which are not repo requests).
	again := in.metrics()
	if h := metric(again, "kissmirror_client_requests_total", `repo="raw"`, `result="hit"`); int64(h) != r.Total.Hits {
		t.Errorf("/_metrics says %.0f hits and /_status %d for the same instant", h, r.Total.Hits)
	}

	// 3. The stats table. The stats worker flushes every 60 s and at shutdown
	// (§10), so the orderly stop below is what puts the run in the table; then
	// the index is read from outside the process, the way an operator would.
	in.stop()
	ix, err := index.Open(filepath.Join(in.data, index.FileName))
	if err != nil {
		t.Fatalf("opening the index after the shutdown: %v", err)
	}
	defer ix.Close()
	totals, err := ix.Totals("raw")
	if err != nil {
		t.Fatal(err)
	}
	if totals == (index.Counters{}) {
		// The stats worker flushes every 60 s and at shutdown (§10). An empty
		// table after an orderly stop means that last flush did not happen,
		// which is the traffic of a whole minute lost on every restart.
		t.Fatalf("the stats table is empty after an orderly shutdown: the run made %d requests, "+
			"and the stats worker's flush at shutdown is what puts them there", wantHits+wantMisses)
	}
	if totals.Hits != wantHits || totals.Misses != wantMisses {
		t.Errorf("the stats table: %d hits and %d misses, want %d and %d", totals.Hits, totals.Misses, wantHits, wantMisses)
	}
	if totals.BytesFromCache != wantBytesCache || totals.BytesFromUpstream != wantBytesUpstream {
		t.Errorf("the stats table: %d bytes from the cache and %d from the upstream, want %d and %d",
			totals.BytesFromCache, totals.BytesFromUpstream, wantBytesCache, wantBytesUpstream)
	}
	if totals.ClientRequests != wantHits+wantMisses {
		t.Errorf("the stats table: %d client requests, want %d", totals.ClientRequests, wantHits+wantMisses)
	}
}
