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
