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
