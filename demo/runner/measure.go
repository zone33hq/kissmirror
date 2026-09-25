package main

import (
	"sort"
	"strings"
)

// The metric families an act is measured with (spec §7.4), by their names in
// the product: internal/upstream/client.go and internal/cache/engine.go.
const (
	// Body bytes received from upstreams. A tag revalidated by HEAD, and a
	// page revalidated with a 304, add nothing: this is what came over the
	// internet, not how often the internet was asked.
	metricUpstreamBytes = "kissmirror_upstream_bytes_total"
	// Client requests by result (internal/cache/result.go).
	metricClientRequests = "kissmirror_client_requests_total"
	// The pulls an upstream last said were left (Docker Hub's
	// ratelimit-remaining header); a gauge.
	metricRateRemaining = "kissmirror_upstream_ratelimit_remaining"
)

// dockerHubUpstream is the name of the Docker Hub upstream in the metrics'
// upstream label: an upstream that takes a preset and no name of its own is
// named after the preset (internal/config/resolve.go), and the built-in
// docker repo's is docker.io (internal/config/defaults.yaml).
const dockerHubUpstream = "docker.io"

// resultKeys are the results a client request can end with, as the product
// labels them (internal/cache/result.go).
var resultKeys = []string{"hit", "miss", "stale", "notfound", "passthrough", "denied", "error"}

// Results counts client requests by result. Every key of resultKeys is
// present, zero or not, so that summary.json always has the same shape.
type Results map[string]int64

// HitRate is the share of requests answered from the store: (hit + stale)
// over every request (spec §7.4). A stale answer is a hit that the upstream
// could not confirm, which is Act 3's whole point. 0 when there were none.
func (r Results) HitRate() float64 {
	var all int64
	for _, n := range r {
		all += n
	}
	if all == 0 {
		return 0
	}
	return float64(r["hit"]+r["stale"]) / float64(all)
}

// Figures are what one act did to one row's repos.
type Figures struct {
	UpstreamBytes int64
	Results       Results
	Requests      int64 // every client request, whatever its result
}

// Measure returns the deltas between two snapshots over the given repos:
// the bytes received from upstreams and the client requests by result.
func Measure(before, after Snapshot, repos []string) Figures {
	in := map[string]bool{}
	for _, r := range repos {
		in[r] = true
	}
	ofRepos := func(l map[string]string) bool { return in[l["repo"]] }

	f := Figures{Results: Results{}}
	f.UpstreamBytes = int64(counterDelta(before, after, metricUpstreamBytes, ofRepos))
	for _, k := range resultKeys {
		f.Results[k] = int64(counterDelta(before, after, metricClientRequests, func(l map[string]string) bool {
			return ofRepos(l) && l["result"] == k
		}))
	}
	// Counted over the family rather than as the sum of the seven results,
	// so that a result a later release adds is still a request.
	f.Requests = int64(counterDelta(before, after, metricClientRequests, ofRepos))
	return f
}

// counterDelta sums, over the series of name that where accepts, how much
// each one grew between the snapshots. A series only in after grew from 0
// (it was created during the act). A series that went down was reset — the
// process restarted — and its delta is its new value, which is how
// Prometheus reads a counter; the demo never restarts KissMirror in an act,
// but a figure that went negative would be a worse answer than an
// undercount.
func counterDelta(before, after Snapshot, name string, where func(map[string]string) bool) float64 {
	prev := map[string]float64{}
	for _, s := range before {
		if s.Name == name && where(s.Labels) {
			prev[seriesKey(s.Labels)] = s.Value
		}
	}
	var sum float64
	for _, s := range after {
		if s.Name != name || !where(s.Labels) {
			continue
		}
		d := s.Value - prev[seriesKey(s.Labels)]
		if d < 0 {
			d = s.Value
		}
		sum += d
	}
	return sum
}

// seriesKey identifies a series among those of one name: its labels, sorted.
func seriesKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		b.WriteByte(0) // a byte no label of the product holds
	}
	return b.String()
}

// DockerHubPulls is how much Docker Hub's announced pull budget dropped
// between the snapshots, over every repo that uses the docker.io upstream.
// It is 0 when either snapshot has no figure (Docker Hub announces one on
// manifest requests only, so an instance that has not asked yet has none)
// and when the budget rose: the window reset during the act, and what was
// used is not knowable from two readings.
func DockerHubPulls(before, after Snapshot) int64 {
	hub := func(l map[string]string) bool { return l["upstream"] == dockerHubUpstream }
	b, bok := gauge(before, metricRateRemaining, hub)
	a, aok := gauge(after, metricRateRemaining, hub)
	if !bok || !aok || a >= b {
		return 0
	}
	return int64(b - a)
}

// gauge sums a gauge's series that where accepts, and says whether there
// were any.
func gauge(s Snapshot, name string, where func(map[string]string) bool) (float64, bool) {
	var sum float64
	found := false
	for _, x := range s {
		if x.Name == name && where(x.Labels) {
			sum += x.Value
			found = true
		}
	}
	return sum, found
}
