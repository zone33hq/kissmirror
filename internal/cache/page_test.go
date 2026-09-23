package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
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

func TestPageErrors(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"evil-*"}
	if _, err := g.eng.Page(ctx, pageRequest(g, "evil-pkg"), nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v", err)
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
	p, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil)
	if err != nil || body(t, p) != "page" || g.held(rawID("up", "simple/requests/page")) {
		t.Fatalf("%+v, %v", p, err)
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
