package main

import (
	"reflect"
	"testing"
)

// The before/after pair of testdata/ is one process scraped twice around a
// handful of real requests, so the expected deltas below are what those
// requests did: two pypi pages and a wheel; a raw file fetched, and a 404; an
// image index fetched from Docker Hub and asked for again.
func TestMeasureRealSample(t *testing.T) {
	before := ParseMetrics(readTestdata(t, "metrics-before.txt"))
	after := ParseMetrics(readTestdata(t, "metrics-after.txt"))
	formats := decodeStatus(t, readTestdata(t, "status.json")).Formats()

	cases := []struct {
		format string
		want   Figures
	}{
		// The docker series of upstream bytes only exists in the second
		// scrape: a counter created between the two counts from zero.
		{"oci", Figures{UpstreamBytes: 9693, Requests: 2,
			Results: Results{"hit": 1, "miss": 1, "stale": 0, "notfound": 0, "passthrough": 0, "denied": 0, "error": 0}}},
		{"pypi", Figures{UpstreamBytes: 109244, Requests: 4,
			Results: Results{"hit": 2, "miss": 2, "stale": 0, "notfound": 0, "passthrough": 0, "denied": 0, "error": 0}}},
		{"raw", Figures{UpstreamBytes: 1577 - 64, Requests: 2,
			Results: Results{"hit": 0, "miss": 1, "stale": 0, "notfound": 1, "passthrough": 0, "denied": 0, "error": 0}}},
	}
	for _, c := range cases {
		got := Measure(before, after, formats[c.format])
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: Measure = %+v, want %+v", c.format, got, c.want)
		}
	}
	if got := DockerHubPulls(before, after); got != 1 {
		t.Errorf("DockerHubPulls = %d, want 1 (99 → 98)", got)
	}
}

func TestMeasureSynthetic(t *testing.T) {
	before := ParseMetrics(`kissmirror_upstream_bytes_total{repo="a",upstream="u1"} 100
kissmirror_upstream_bytes_total{repo="a",upstream="u2"} 50
kissmirror_upstream_bytes_total{repo="other",upstream="u1"} 7
kissmirror_client_requests_total{repo="a",format="raw",result="hit"} 10
kissmirror_client_requests_total{repo="a",format="raw",result="stale"} 1
kissmirror_client_requests_total{repo="b",format="raw",result="miss"} 500
`)
	after := ParseMetrics(`kissmirror_upstream_bytes_total{repo="a",upstream="u1"} 1100
kissmirror_upstream_bytes_total{repo="a",upstream="u2"} 50
kissmirror_upstream_bytes_total{repo="other",upstream="u1"} 999
kissmirror_client_requests_total{repo="a",format="raw",result="hit"} 15
kissmirror_client_requests_total{repo="a",format="raw",result="stale"} 4
kissmirror_client_requests_total{repo="a",format="raw",result="error"} 2
kissmirror_client_requests_total{repo="b",format="raw",result="miss"} 3
`)
	got := Measure(before, after, []string{"a", "b"})
	want := Figures{
		UpstreamBytes: 1000,
		// b went from 500 to 3: the counter was reset (a restart), and a
		// reset counter's delta is its new value, as Prometheus reads it.
		Results:  Results{"hit": 5, "miss": 3, "stale": 3, "notfound": 0, "passthrough": 0, "denied": 0, "error": 2},
		Requests: 13,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Measure = %+v, want %+v", got, want)
	}

	// No repos, or nothing moved: every result is present, at zero.
	empty := Measure(before, before, nil)
	if len(empty.Results) != 7 || empty.Requests != 0 || empty.UpstreamBytes != 0 {
		t.Errorf("empty Measure = %+v", empty)
	}
	for _, k := range resultKeys {
		if v, ok := empty.Results[k]; !ok || v != 0 {
			t.Errorf("result %s = %d, %v", k, v, ok)
		}
	}
}

func TestDockerHubPulls(t *testing.T) {
	hub := func(n string) Snapshot {
		return ParseMetrics(`kissmirror_upstream_ratelimit_remaining{repo="docker",upstream="docker.io"} ` + n + `
kissmirror_upstream_ratelimit_remaining{repo="elsewhere",upstream="other.registry"} 5
`)
	}
	cases := []struct {
		name          string
		before, after Snapshot
		want          int64
	}{
		{"a drop", hub("100"), hub("94"), 6},
		{"no pull", hub("94"), hub("94"), 0},
		// The six-hour window reset during the act: the budget rose, and
		// what was used is not knowable. 0, not a negative number.
		{"window reset", hub("3"), hub("100"), 0},
		// Docker Hub has not announced a budget yet; nothing to compare.
		{"absent before", nil, hub("94"), 0},
		{"absent after", hub("94"), nil, 0},
		{"another upstream only", ParseMetrics(`kissmirror_upstream_ratelimit_remaining{repo="x",upstream="other.registry"} 9`),
			ParseMetrics(`kissmirror_upstream_ratelimit_remaining{repo="x",upstream="other.registry"} 1`), 0},
	}
	for _, c := range cases {
		if got := DockerHubPulls(c.before, c.after); got != c.want {
			t.Errorf("%s: DockerHubPulls = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestHitRate(t *testing.T) {
	cases := []struct {
		r    Results
		want float64
	}{
		{Results{"hit": 3, "stale": 1}, 1},
		{Results{"hit": 1, "miss": 3}, 0.25},
		// All means all (spec §7.4): a 404 counts against the rate. The
		// dashboard's own ratio leaves it out; the demo's builds ask for
		// nothing that does not exist, so one showing up is worth seeing.
		{Results{"hit": 1, "notfound": 1}, 0.5},
		{Results{}, 0},
		{nil, 0},
	}
	for _, c := range cases {
		if got := c.r.HitRate(); got != c.want {
			t.Errorf("%v.HitRate() = %v, want %v", c.r, got, c.want)
		}
	}
}
