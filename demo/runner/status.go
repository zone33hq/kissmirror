package main

import (
	"sort"
	"time"
)

// Status is the part of KissMirror's /_status document the runner reads. The
// full shape is internal/dashboard/status.go's StatusDoc; the runner copies
// the few fields it needs, with the same JSON names, rather than importing
// the product: the demo shows the product from the outside, as any other
// client of the document would, and a field the product renamed would fail
// here, in a unit test against a captured document, not silently.
type Status struct {
	Version string       `json:"version"`
	Store   StatusStore  `json:"store"`
	Repos   []StatusRepo `json:"repos"`
}

// StatusStore is the store line of the document.
type StatusStore struct {
	DiskFreeBytes  uint64 `json:"disk_free_bytes"`
	BlobSavedBytes int64  `json:"blob_saved_bytes"`
}

// StatusRepo is one repo. Configured is false for a repo that has left the
// configuration but whose files are still in the store.
type StatusRepo struct {
	Name       string           `json:"name"`
	Format     string           `json:"format"`
	Configured bool             `json:"configured"`
	Upstreams  []StatusUpstream `json:"upstreams"`
}

// StatusUpstream is one upstream's state. RateLimitRemaining is nil until the
// upstream has announced a pull budget (Docker Hub does, on manifest
// requests), and a pointer so that a spent budget reads 0. LastError stays
// until the next error replaces it, so LastErrorAt says whether it is news.
type StatusUpstream struct {
	Name               string     `json:"name"`
	BreakerOpen        bool       `json:"breaker_open"`
	LastError          string     `json:"last_error"`
	LastErrorAt        *time.Time `json:"last_error_at"`
	RateLimitRemaining *int64     `json:"ratelimit_remaining"`
}

// Formats maps each format KissMirror serves to the names of its configured
// repos, sorted. It is what makes the scoreboard's rows: a row is a format,
// and its figures are the sums over these repos (every build pulls its base
// image through the docker repo at the same time as the others run, so a
// finer attribution does not exist).
func (s Status) Formats() map[string][]string {
	out := map[string][]string{}
	for _, r := range s.Repos {
		if r.Configured {
			out[r.Format] = append(out[r.Format], r.Name)
		}
	}
	for _, names := range out {
		sort.Strings(names)
	}
	return out
}
