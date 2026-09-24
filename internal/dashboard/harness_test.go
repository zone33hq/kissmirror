package dashboard

import (
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

// fakeSource is the aggregates worker: it publishes one snapshot and counts
// how often the dashboard reads it, which is how the tests prove that a
// request costs one read and no query.
type fakeSource struct {
	snap  *Snapshot
	reads int
}

func (f *fakeSource) Snapshot() *Snapshot {
	f.reads++
	return f.snap
}

// fakeEngine is cache.Engine.Status.
type fakeEngine struct{ st cache.Status }

func (f fakeEngine) Status() cache.Status { return f.st }

// fakeTemplate is a guide written by hand: this package cannot import a
// format (a format imports guides, which imports nothing of this).
type fakeTemplate struct{ env, title string }

func (f fakeTemplate) Env() string   { return f.env }
func (f fakeTemplate) Title() string { return f.title }

func (f fakeTemplate) Render(d guides.Data) (guides.Guide, error) {
	return guides.Guide{
		Purpose:  "Point " + f.env + " at this instance.",
		Snippets: []guides.Snippet{{ID: f.env + ".conf", Title: "Configuration", Lang: "ini", Body: "index-url = " + d.Host + "/" + d.Repo.Name + "/simple/"}},
	}, nil
}

// testTime is a fixed clock: the page prints times, and a test that asserts
// on them must not race the wall clock.
var testTime = time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)

// testDeps is a whole instance's worth of dashboard input: two repos, one
// with a day of history, an upstream whose breaker is open, a few events.
func testDeps(t *testing.T) (Deps, *fakeSource) {
	t.Helper()
	cfg := &config.Config{
		Cleanup: config.Cleanup{MaxSize: config.Size(100 << 30)},
		Repos: []*config.Repo{
			{Name: "pypi", Format: config.FormatPyPI, Upstreams: []*config.Upstream{{Name: "pypi.org", URL: "https://pypi.org/simple/"}}},
			{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up", URL: "https://up.example/"}}},
		},
	}
	hour := index.HourOf(testTime)
	var hourly []HourPoint
	for i := HourlyWindow - 1; i >= 0; i-- {
		c := index.Counters{}
		if i%2 == 0 { // every other hour is quiet, so a gap is exercised
			c = index.Counters{ClientRequests: int64(10 + i), Hits: int64(6 + i/2), Misses: 4}
		}
		hourly = append(hourly, HourPoint{Hour: hour - int64(i), Counters: c})
	}
	src := &fakeSource{snap: &Snapshot{
		At:         testTime.Add(-20 * time.Second),
		IndexReady: true,
		Bytes:      3 << 30,
		MaxBytes:   100 << 30,
		Disk:       store.Usage{FreeBytes: 40 << 30, TotalBytes: 200 << 30, FreeInodes: 1000, TotalInodes: 5000},
		Repos: []RepoFigures{{
			Repo: "pypi", Configured: true, Bytes: 3 << 30, Objects: 4211, Packages: 317,
			Window: index.Counters{ClientRequests: 400, Hits: 300, Misses: 80, Stale: 20, BytesFromCache: 1 << 30, BytesFetched: 1 << 28},
			Totals: index.Counters{ClientRequests: 9000, Hits: 8000, Misses: 900, Stale: 100, BytesFromCache: 9 << 30, BytesFetched: 2 << 30},
			Hourly: hourly,
			Top:    []index.NameHits{{Name: "numpy", Hits: 812}, {Name: "requests", Hits: 401}},
		}},
	}}

	events := metrics.NewEvents()
	// In the order they happened: Recent returns the newest first, so the
	// breaker is what the page shows at the top.
	events.Add(metrics.Event{Time: testTime.Add(-2 * time.Minute), Level: "info", Message: "the index was rebuilt from the store"})
	events.Add(metrics.Event{Time: testTime.Add(-time.Minute), Level: "warn", Repo: "pypi", Upstream: "pypi.org", Message: "the breaker opened"})

	reg := guides.New()
	reg.Add(config.FormatPyPI, fakeTemplate{env: "pip", title: "pip"})
	reg.Add(config.FormatPyPI, fakeTemplate{env: "uv", title: "uv"})
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl", title: "curl"})

	deps := Deps{
		Config: cfg, Source: src, Events: events, Guides: reg,
		Engine: fakeEngine{st: cache.Status{
			Repos: []cache.RepoStatus{
				{Name: "pypi", Format: config.FormatPyPI, DownloadsInFlight: 2, Upstreams: []cache.UpstreamStatus{
					{Name: "pypi.org", BreakerOpen: true, LastError: "dial tcp: connection refused", LastErrorAt: testTime.Add(-90 * time.Second)},
				}},
				{Name: "tools", Format: config.FormatRaw, DownloadsInFlight: 0, Upstreams: []cache.UpstreamStatus{{Name: "up"}}},
			},
		}},
		IndexReady: func() bool { return true },
		Started:    testTime.Add(-90 * time.Minute),
		Now:        func() time.Time { return testTime },
	}
	return deps, src
}
