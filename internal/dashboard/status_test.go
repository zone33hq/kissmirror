package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/tunnel"
)

func TestBuildHeader(t *testing.T) {
	deps, _ := testDeps(t)
	doc := Build(deps)

	if doc.V != StatusVersion {
		t.Errorf("v = %d, want %d", doc.V, StatusVersion)
	}
	if doc.UptimeSeconds != 90*60 {
		t.Errorf("uptime %v", doc.UptimeSeconds)
	}
	if !doc.IndexReady || doc.LowDisk {
		t.Errorf("index_ready %v, low_disk %v", doc.IndexReady, doc.LowDisk)
	}
	if doc.DownloadsInFlight != 2 {
		t.Errorf("downloads_in_flight %d", doc.DownloadsInFlight)
	}
	if doc.Store.Bytes != 3<<30 || doc.Store.MaxBytes != 100<<30 || doc.Store.DiskFreeBytes != 40<<30 {
		t.Errorf("store %+v", doc.Store)
	}
	if doc.FiguresAt == nil || !doc.FiguresAt.Equal(testTime.Add(-20*time.Second)) {
		t.Errorf("figures_at %v", doc.FiguresAt)
	}
	if len(doc.Events) != 2 || doc.Events[0].Message != "the breaker opened" {
		t.Errorf("events %+v", doc.Events)
	}
}

// The configuration is the list of repos, so a repo that has never held an
// object still appears — with zeroes, which is the answer to "why is nothing
// being cached?".
func TestBuildListsEveryConfiguredRepo(t *testing.T) {
	deps, _ := testDeps(t)
	doc := Build(deps)
	if len(doc.Repos) != 2 || doc.Repos[0].Name != "pypi" || doc.Repos[1].Name != "tools" {
		t.Fatalf("repos %+v", doc.Repos)
	}
	tools := doc.Repos[1]
	if tools.Bytes != 0 || tools.Objects != 0 || len(tools.Upstreams) != 1 || tools.Upstreams[0].Name != "up" {
		t.Errorf("tools %+v", tools)
	}
	if tools.Day.HitRatio != -1 {
		t.Errorf("a repo with no traffic has a hit ratio: %v", tools.Day.HitRatio)
	}
	pypi := doc.Repos[0]
	if pypi.Objects != 4211 || pypi.Packages != 317 || len(pypi.TopPackages) != 2 {
		t.Errorf("pypi %+v", pypi)
	}
	if !pypi.Upstreams[0].BreakerOpen || pypi.Upstreams[0].LastError == "" || pypi.Upstreams[0].LastErrorAt == nil {
		t.Errorf("upstream %+v", pypi.Upstreams[0])
	}
}

// The two periods are the stored rows plus the traffic since the last flush,
// and this fixture has no tallies at all — so what it pins is the stored half
// on its own: the figures the workers published, unchanged. The rule for the
// other half is at TestTheDocumentAddsTheTrafficSinceTheLastFlush.
func TestBuildReportsTheFiguresAsPublished(t *testing.T) {
	deps, _ := testDeps(t)
	doc := Build(deps)
	if day := doc.Repos[0].Day; day.ClientRequests != 400 || day.Hits != 300 {
		t.Errorf("day %+v", day)
	}
	if total := doc.Repos[0].Total; total.ClientRequests != 9000 || total.Hits != 8000 {
		t.Errorf("total %+v", total)
	}
	if doc.FiguresAt == nil {
		t.Error("the document does not say how old the figures are")
	}
}

// A repo that has left the configuration still holds objects, and the room
// they take has to be visible before an operator wonders where the disk went.
func TestBuildShowsARepoThatIsNoLongerConfigured(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: "gone", Bytes: 7 << 20, Objects: 12})
	doc := Build(deps)
	last := doc.Repos[len(doc.Repos)-1]
	if last.Name != "gone" || last.Configured || last.Bytes != 7<<20 {
		t.Fatalf("%+v", last)
	}
	for _, rd := range doc.Repos[:len(doc.Repos)-1] {
		if !rd.Configured {
			t.Errorf("%s is reported as unconfigured", rd.Name)
		}
	}
}

// Every request reads the published snapshot once. Nothing here may reach the
// index: /_status and / are anonymous (spec §11.3).
func TestBuildReadsTheSnapshotOncePerCall(t *testing.T) {
	deps, src := testDeps(t)
	Build(deps)
	Build(deps)
	if src.reads != 2 {
		t.Fatalf("%d reads for 2 documents", src.reads)
	}
}

// An instance that has just started has no snapshot: the live half must still
// render, because that is when an operator is looking.
func TestBuildWithoutASnapshot(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Source = nil
	doc := Build(deps)
	if doc.FiguresAt != nil {
		t.Errorf("figures_at %v", doc.FiguresAt)
	}
	if len(doc.Repos) != 2 || doc.Repos[0].DownloadsInFlight != 2 {
		t.Errorf("repos %+v", doc.Repos)
	}
	if doc.Store.MaxBytes != 100<<30 {
		t.Errorf("max_bytes %d: it comes from the configuration, not the snapshot", doc.Store.MaxBytes)
	}
}

// Everything may be missing at once: Build is what an operator reads when the
// instance is half up, so it must not panic on a nil anything.
func TestBuildWithNothing(t *testing.T) {
	doc := Build(Deps{})
	if doc.V != StatusVersion || !doc.IndexReady || len(doc.Repos) != 0 {
		t.Fatalf("%+v", doc)
	}
}

func TestBuildSaysTheIndexIsRebuilding(t *testing.T) {
	deps, _ := testDeps(t)
	deps.IndexReady = func() bool { return false }
	if Build(deps).IndexReady {
		t.Fatal("index_ready is true while the index is rebuilding")
	}
}

func TestBuildReportsLowDisk(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Engine = fakeEngine{st: cache.Status{LowDisk: true}}
	if !Build(deps).LowDisk {
		t.Fatal("low_disk is false while the engine is passing through")
	}
}

// Hits over what could have been a hit; a 404 is not a cache failure.
func TestHitRatio(t *testing.T) {
	for _, tc := range []struct {
		c    index.Counters
		want float64
	}{
		{index.Counters{}, -1},
		{index.Counters{NotFound: 10}, -1},
		{index.Counters{Hits: 3, Misses: 1}, 0.75},
		{index.Counters{Hits: 3, Misses: 1, Stale: 2, NotFound: 100}, 0.5},
	} {
		if got := ratio(tc.c); got != tc.want {
			t.Errorf("ratio(%+v) = %v, want %v", tc.c, got, tc.want)
		}
	}
}

// Bytes saved is what was served from the cache instead of crossing the
// egress link (spec §11.3).
func TestBytesSaved(t *testing.T) {
	doc := counters(index.Counters{BytesFromCache: 7, BytesFromUpstream: 3, BytesFetched: 3})
	if doc.BytesSaved != 7 {
		t.Fatalf("bytes_saved %d", doc.BytesSaved)
	}
}

func TestStatusHandler(t *testing.T) {
	deps, _ := testDeps(t)
	h := StatusHandler(deps)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/_status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("content type %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache-control %q: a cached status is a lie by one interval", cc)
	}
	var doc StatusDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("the document is not JSON: %v\n%s", err, w.Body.String())
	}
	if doc.V != 1 {
		t.Errorf(`"v" = %d, want 1`, doc.V)
	}
	// The document is what `admin status` prints: the field names are part of
	// the contract of v1.
	for _, want := range []string{`"v":1`, `"index_ready"`, `"downloads_in_flight"`, `"hit_ratio"`, `"bytes_saved"`, `"top_packages"`, `"hourly"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("the document has no %s:\n%s", want, w.Body.String())
		}
	}
}

func TestStatusHandlerHeadAndMethods(t *testing.T) {
	deps, _ := testDeps(t)
	h := StatusHandler(deps)

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/_status", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 {
		t.Errorf("HEAD: status %d, %d bytes", w.Code, w.Body.Len())
	}
	// Read-only: every change of state goes through the admin listener.
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/_status", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST: status %d, allow %q", w.Code, w.Header().Get("Allow"))
	}
}

// An upstream's last error is a message the client kept; the document must
// carry nothing that could hold a credential (spec §11.5).
func TestStatusNeverCarriesASecret(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos[0].Upstreams[0].Auth = &config.Auth{Username: "bot", PasswordEnv: "SECRET_ENV"}
	b, err := json.Marshal(Build(deps))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"SECRET_ENV", "password", "Authorization", "bot"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("the document carries %q:\n%s", bad, b)
		}
	}
}

// TestTheDocumentAddsTheTrafficSinceTheLastFlush is §13.2 item 9: /_status
// and /_metrics must agree at every instant for this process. The stored rows
// are behind the tallies by however long ago the last flush was; the snapshot
// carries the mark of that flush, and the difference goes on top of the
// all-time row, the 24-hour row and the hour in progress.
func TestTheDocumentAddsTheTrafficSinceTheLastFlush(t *testing.T) {
	deps, src := testDeps(t)
	// The flush that the snapshot's rows were read with saw 9000 requests;
	// 25 more have been answered since, and 5 of those are in no row yet
	// because they were counted after it.
	src.snap.Flushed = map[string]metrics.Counts{"pypi": {ClientRequests: 9000, Hits: 8000}}
	tallies := metrics.NewTallies()
	tallies.Add("pypi", metrics.Counts{ClientRequests: 9025, Hits: 8020, BytesFromCache: 9 << 30})
	deps.Tallies = tallies

	doc := Build(deps)
	pypi := doc.Repos[0]
	if pypi.Total.ClientRequests != 9025 || pypi.Total.Hits != 8020 {
		t.Errorf("all time = %d requests, %d hits, want 9025 and 8020", pypi.Total.ClientRequests, pypi.Total.Hits)
	}
	if pypi.Day.ClientRequests != 425 || pypi.Day.Hits != 320 {
		t.Errorf("24 hours = %d requests, %d hits, want 425 and 320", pypi.Day.ClientRequests, pypi.Day.Hits)
	}
	// The last point held 10 requests and 6 hits; the 25 and 20 since the
	// flush go on top of it.
	last := pypi.Hourly[len(pypi.Hourly)-1]
	if last.ClientRequests != 35 || last.Hits != 26 {
		t.Errorf("the hour in progress = %+v, want 35 requests and 26 hits", last)
	}
	// The snapshot is shared by every reader and must not have been touched.
	if got := src.snap.Repos[0].Hourly[HourlyWindow-1].Counters.ClientRequests; got != 10 {
		t.Errorf("the snapshot's own last hour was changed: %d", got)
	}
	// A repo whose tallies the snapshot has never seen: everything is new.
	tools := doc.Repos[1]
	if tools.Total.ClientRequests != 0 {
		t.Errorf("tools = %d requests, want 0", tools.Total.ClientRequests)
	}
}

// A flush that lands between the two reads makes the difference negative.
// A dashboard showing -3 requests is worse than one that is a second stale.
func TestATallyBehindTheFlushedMarkIsNotNegative(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Flushed = map[string]metrics.Counts{"pypi": {ClientRequests: 9100, Hits: 8100}}
	tallies := metrics.NewTallies()
	tallies.Add("pypi", metrics.Counts{ClientRequests: 9000, Hits: 8000})
	deps.Tallies = tallies

	pypi := Build(deps).Repos[0]
	if pypi.Total.ClientRequests != 9000 || pypi.Day.ClientRequests != 400 {
		t.Errorf("all time %d, 24 hours %d: the stored rows must stand unchanged",
			pypi.Total.ClientRequests, pypi.Day.ClientRequests)
	}
}

// Without tallies — an instance that is still starting, a test — the document
// is exactly the stored rows.
func TestTheDocumentWithoutTalliesIsTheStoredRows(t *testing.T) {
	deps, _ := testDeps(t)
	pypi := Build(deps).Repos[0]
	if pypi.Total.ClientRequests != 9000 || pypi.Day.ClientRequests != 400 {
		t.Errorf("all time %d, 24 hours %d", pypi.Total.ClientRequests, pypi.Day.ClientRequests)
	}
}

// Docker Hub's pull budget reaches /_status per upstream (OCI spec §7.3):
// the limit, what remains and when it was seen, and nothing at all for an
// upstream that never sent one. What remains is there even at zero, since an
// exhausted budget is the one an operator needs to see.
func TestStatusCarriesTheRateLimit(t *testing.T) {
	deps, _ := testDeps(t)
	seen := testTime.Add(-time.Minute)
	deps.Engine = fakeEngine{st: cache.Status{Repos: []cache.RepoStatus{
		{Name: "pypi", Upstreams: []cache.UpstreamStatus{
			{Name: "hub", RateLimit: 100, RateRemaining: 94, RateLimitAt: seen},
			{Name: "empty", RateLimit: 100, RateRemaining: 0, RateLimitAt: seen},
		}},
		{Name: "tools", Upstreams: []cache.UpstreamStatus{{Name: "up"}}},
	}}}
	doc := Build(deps)
	hub := doc.Repos[0].Upstreams[0]
	if hub.RateLimitLimit != 100 || hub.RateLimitRemaining == nil || *hub.RateLimitRemaining != 94 ||
		hub.RateLimitAt == nil || !hub.RateLimitAt.Equal(seen) {
		t.Errorf("the budget of hub: %+v", hub)
	}
	b, err := json.Marshal(doc.Repos[0].Upstreams)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ratelimit_limit":100`, `"ratelimit_remaining":94`, `"ratelimit_remaining":0`, `"ratelimit_at":"` + seen.UTC().Format(time.RFC3339)} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the upstreams lack %s:\n%s", want, b)
		}
	}
	b, _ = json.Marshal(doc.Repos[1].Upstreams)
	if strings.Contains(string(b), "ratelimit") {
		t.Errorf("an upstream that sent no budget has one:\n%s", b)
	}
}

// A repo is idle when nobody has read from it for a week (defaults first-run
// spec §5.2): its last use is the latest read of its objects, and a repo that
// holds none counts from the start of the process, so that a fresh install
// folds nothing for its first week. Nothing is idle while the index
// rebuilds, since the last use is then unknown, and a repo gone from the
// configuration is never idle: it is an alert, not a repo to tuck away.
func TestStatusSaysWhichReposAreIdle(t *testing.T) {
	day := 24 * time.Hour
	for _, tc := range []struct {
		name       string
		pypiUsed   time.Time // the pypi repo's last use; tools holds nothing
		uptime     time.Duration
		ready      bool
		pypi, tool bool // the idle flags wanted
	}{
		{"used yesterday", testTime.Add(-day), 90 * time.Minute, true, false, false},
		{"unused for 8 days", testTime.Add(-8 * day), 90 * time.Minute, true, true, false},
		{"exactly 7 days is not yet idle", testTime.Add(-IdleAfter), 90 * time.Minute, true, false, false},
		{"an empty repo after 8 days of uptime", testTime.Add(-day), 8 * day, true, false, true},
		{"an empty repo after 6 days of uptime", testTime.Add(-day), 6 * day, true, false, false},
		{"the index is rebuilding", testTime.Add(-8 * day), 8 * day, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, src := testDeps(t)
			src.snap.Repos[0].LastUsed = tc.pypiUsed
			deps.Started = testTime.Add(-tc.uptime)
			deps.IndexReady = func() bool { return tc.ready }
			doc := Build(deps)
			pypi, tools := doc.Repos[0], doc.Repos[1]
			if pypi.Idle != tc.pypi || tools.Idle != tc.tool {
				t.Errorf("idle: pypi %v, tools %v; want %v, %v", pypi.Idle, tools.Idle, tc.pypi, tc.tool)
			}
			// While the index rebuilds the last use is unknown, and the
			// document says null, as the page says "unknown".
			if !tc.ready && pypi.LastUsed != nil {
				t.Errorf("pypi last_used = %v, want null while the index rebuilds", pypi.LastUsed)
			}
			if tc.ready && (pypi.LastUsed == nil || !pypi.LastUsed.Equal(tc.pypiUsed)) {
				t.Errorf("pypi last_used = %v, want %v", pypi.LastUsed, tc.pypiUsed)
			}
			if tools.LastUsed != nil {
				t.Errorf("tools last_used = %v, want null: it holds nothing", tools.LastUsed)
			}
		})
	}
}

// Before the first pass there are no figures, so no last use: nothing is
// folded, however long the process has run.
func TestNothingIsIdleWithoutASnapshot(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Source = nil
	deps.Started = testTime.Add(-30 * 24 * time.Hour)
	for _, rd := range Build(deps).Repos {
		if rd.Idle {
			t.Errorf("%s is idle before the first snapshot", rd.Name)
		}
	}
}

func TestARepoNoLongerConfiguredIsNeverIdle(t *testing.T) {
	deps, src := testDeps(t)
	src.snap.Repos = append(src.snap.Repos, RepoFigures{Repo: "gone", Bytes: 7 << 20, Objects: 12, LastUsed: testTime.Add(-30 * 24 * time.Hour)})
	gone := Build(deps).Repos[2]
	if gone.Name != "gone" || gone.Idle || gone.LastUsed == nil {
		t.Fatalf("%+v: an unconfigured repo is an alert, never folded", gone)
	}
	// Its last use is unknown while the index rebuilds, like any other's.
	deps.IndexReady = func() bool { return false }
	if gone := Build(deps).Repos[2]; gone.LastUsed != nil {
		t.Errorf("gone last_used = %v, want null while the index rebuilds", gone.LastUsed)
	}
}

// last_used is RFC 3339, or null for a repo that holds nothing (or while the
// last uses are unknown); idle is always there. Both are additions under version 1.
func TestStatusCarriesLastUsedAndIdle(t *testing.T) {
	deps, src := testDeps(t)
	used := testTime.Add(-8 * 24 * time.Hour)
	src.snap.Repos[0].LastUsed = used
	b, err := json.Marshal(Build(deps).Repos)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"last_used":"` + used.Format(time.RFC3339) + `"`, `"idle":true`, `"last_used":null`, `"idle":false`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the repos lack %s:\n%s", want, b)
		}
	}
}

// A tunnel repo's entry holds tunnel figures only (tunnel spec §9.4, §19.2):
// no store, no upstreams, no cleanup, and none of the request tallies the
// stub format's 404s feed.
func TestStatusTunnelRepo(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos = append(deps.Config.Repos, &config.Repo{Name: "payments", Format: config.FormatTunnel})
	if err := deps.Config.Repos[2].SetTunnel([]string{"api.stripe.com:443"}, nil); err != nil {
		t.Fatal(err)
	}
	deps.Tunnels = func(repo string) tunnel.Figures {
		if repo != "payments" {
			t.Errorf("figures asked for %q", repo)
		}
		return tunnel.Figures{Open: 1, Opened: 3, Refused: 2, In: 100, Out: 200}
	}
	var got RepoDoc
	for _, rd := range Build(deps).Repos {
		if rd.Name == "payments" {
			got = rd
		}
	}
	want := RepoDoc{
		Name: "payments", Format: config.FormatTunnel, Type: "tunnel", Configured: true,
		Tunnel: &TunnelDoc{Hosts: []string{"api.stripe.com:443"}, Open: 1, Opened24h: 3, Refused24h: 2, BytesIn24h: 100, BytesOut24h: 200},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}
