package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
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

// A Page describes one version of one copy. If the copy is replaced between
// the lookup and the read — which any lookup that gets a 200 in between does
// — Body says so instead of handing back bytes whose size, digest and
// fetch time its Meta does not describe.
func TestAReplacedCopyIsNotReadUnderTheOldMeta(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "version one")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	first, err := g.eng.Page(ctx, q, nil) // a hit, whose bytes nobody has asked for yet
	if err != nil || first.Result != Hit {
		t.Fatalf("%+v, %v", first, err)
	}
	up.serve("/simple/requests/", "version two")
	g.advance(2 * time.Hour)
	second, err := g.eng.Page(ctx, q, nil)
	if err != nil || second.Result != Miss {
		t.Fatalf("%+v, %v", second, err)
	}
	if _, err := first.Body(); !errors.Is(err, ErrReplaced) {
		t.Errorf("the older page read %v, where the copy it describes is gone", err)
	}
	if first.Meta.Size != int64(len("version one")) {
		t.Error("the older page still describes the version it was looked up at")
	}
	if body(t, second) != "version two" {
		t.Error("the page looked up after the change reads the new bytes")
	}
}

// A 304 only moves CheckedAt, and that is enough: sameCopy is what the engine
// means by "the same version" everywhere else, and a page whose Meta is a
// revalidation behind looks itself up again — one Stat, since the copy is
// held.
func TestAConfirmedCopyAlsoReplacesAnOlderPage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	first, err := g.eng.Page(ctx, q, nil)
	if err != nil || first.Result != Hit {
		t.Fatalf("%+v, %v", first, err)
	}
	g.advance(2 * time.Hour)
	second, err := g.eng.Page(ctx, q, nil) // a 304: the upstream confirms the copy
	if err != nil || second.Result != Hit || !second.Asked {
		t.Fatalf("%+v, %v", second, err)
	}
	if _, err := first.Body(); !errors.Is(err, ErrReplaced) {
		t.Errorf("a copy whose CheckedAt moved is not the copy the older page describes: %v", err)
	}
	if body(t, second) != "the page" {
		t.Error("the page looked up after the 304 reads its body")
	}
}

// Every caller of a flight that ended in a 304 is handed a page it can read:
// the leader's Meta and a follower's are both a revalidation behind the store
// once confirm moved CheckedAt, so the sidecar is read again for all of them.
func TestEveryCallerOfA304ReadsThePage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	g.advance(2 * time.Hour)
	// The upstream holds its 304 until every caller has joined the flight.
	release := make(chan struct{})
	etag := `"` + sum("the page")[:16] + `"`
	up.handle("/simple/requests/", func(w http.ResponseWriter, r *http.Request) {
		<-release
		if r.Header.Get("If-None-Match") != etag {
			t.Errorf("the flight must ask conditionally: %q", r.Header.Get("If-None-Match"))
		}
		w.WriteHeader(http.StatusNotModified)
	})
	const callers = 4
	type answer struct {
		page *Page
		body string
		err  error
	}
	answers := make(chan answer, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Nothing is reported from here: the test goroutine judges.
			p, err := g.eng.Page(ctx, q, nil)
			if err != nil {
				answers <- answer{err: err}
				return
			}
			b, err := p.Body()
			answers <- answer{page: p, body: string(b), err: err}
		}()
	}
	eventually(t, "the followers to join the flight", func() bool { return g.eng.m.coalesced.Value("tools") == callers-1 })
	close(release)
	wg.Wait()
	close(answers)
	for got := range answers {
		if got.err != nil {
			t.Fatalf("a caller of the 304 flight: %v", got.err)
		}
		if got.body != "the page" || got.page.Result != Hit || !got.page.Asked {
			t.Fatalf("%q, %s, asked=%v", got.body, got.page.Result, got.page.Asked)
		}
	}
	if n := up.hitsOf("/simple/requests/"); n != 2 {
		t.Errorf("%d upstream requests: the four callers share one revalidation", n-1)
	}
}

// The page twin of TestAPutMetaThatFailsOnA304StillServes (lookup_test.go): a
// sidecar that cannot be rewritten must not leave a page carrying a Meta the
// store disagrees with, which no later lookup could ever agree with again.
func TestAPutMetaThatFailsOnA304StillReadsThePage(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "the page")
	q := pageRequest(g, "requests")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	g.eng.store = noPutMeta{g.eng.store}
	g.advance(2 * time.Hour)
	for round := 0; round < 2; round++ {
		p, err := g.eng.Page(ctx, q, nil)
		if err != nil || p.Result != Hit || !p.Asked {
			t.Fatalf("round %d: %+v, %v", round, p, err)
		}
		if b, err := p.Body(); err != nil || string(b) != "the page" {
			t.Fatalf("round %d: %q, %v", round, b, err)
		}
		g.settle() // the flight leaves the table a moment after it answered
	}
	// The copy was not confirmed, so the next lookup asks again.
	before := up.hitsOf("/simple/requests/")
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	if up.hitsOf("/simple/requests/") != before+1 {
		t.Error("a sidecar that was not refreshed is asked about again")
	}
}

func TestPageErrors(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.repo.Deny = []string{"evil-*"}
	if _, err := g.eng.Page(ctx, pageRequest(g, "evil-pkg"), nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("got %v", err)
	}
	// PageFrom is an entry point of its own: a format that reaches it by its
	// own path must not be the way around the deny list.
	if _, err := g.eng.PageFrom(ctx, pageRequest(g, "evil-pkg"), g.upstream("up"), nil, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("PageFrom: %v", err)
	}
	if n := g.ups["up"].totalHits(); n != 0 {
		t.Errorf("a denied name reached the upstream %d times", n)
	}
	if _, err := g.eng.Page(ctx, pageRequest(g, "absent"), nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	// The upstream holds the page until the caller has been judged: were the
	// flight's answer ready too, Page's select would pick either at random.
	release := make(chan struct{})
	defer close(release)
	g.ups["up"].handle("/simple/other/", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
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

// PageFrom is an entry point of its own, so the pin rule is checked there as
// well as the deny list: a name pinned to one upstream must not be fetched
// from another because a caller named it (spec §8.4).
func TestPageFromRefusesAnUpstreamThatIsNotACandidate(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "first", names: []string{"internal-*"}}, upstreamSpec{name: "second"})
	g.ups["second"].serve("/simple/internal-tool/", "the wrong page")
	q := pageRequest(g, "internal-tool")
	if _, err := g.eng.PageFrom(ctx, q, g.upstream("second"), nil, false); !errors.Is(err, ErrDenied) {
		t.Fatalf("an upstream that does not serve the name: %v", err)
	}
	if n := g.ups["second"].totalHits(); n != 0 {
		t.Errorf("a pinned name reached the wrong upstream %d times", n)
	}
	// The upstream the name is pinned to still answers.
	g.ups["first"].serve("/simple/internal-tool/", "the right page")
	p, err := g.eng.PageFrom(ctx, q, g.upstream("first"), nil, false)
	if err != nil || body(t, p) != "the right page" {
		t.Fatalf("%+v, %v", p, err)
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
	id := rawID("up", "simple/requests/page")
	p, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil)
	if err != nil || body(t, p) != "page" || g.held(id) {
		t.Fatalf("%+v, %v", p, err)
	}
	if p.Result != Miss || !p.Asked {
		t.Errorf("a page that came from the upstream is a miss that asked: %s, asked=%v", p.Result, p.Asked)
	}
	// Commit is what fills these three in, and it never ran: a caller must
	// still get the Meta shape a stored page has.
	if p.Meta.Repo != id.Repo || p.Meta.Upstream != id.Upstream || p.Meta.Key != id.Key {
		t.Errorf("the Meta of a page that was not stored does not name its object: %+v", p.Meta)
	}
}

// conflictStore is a store whose commits fail the way a path that is both a
// file and a directory does (spec §4.3). It counts the temporary files it was
// asked for, which is how a test sees whether a page was written again.
type conflictStore struct {
	store.Store
	temps atomic.Int32
}

func (c *conflictStore) TempFile() (*os.File, error) {
	c.temps.Add(1)
	return c.Store.TempFile()
}

func (c *conflictStore) Commit(_ context.Context, _ store.ID, tmp *os.File, _ *store.Meta) error {
	store.Discard(tmp)
	return store.ErrConflict
}

// A page whose path cannot be stored is served all the same, and remembered:
// the next lookups do not write it again for nothing, exactly as a download
// that conflicts is not downloaded again (receive, fill.go).
func TestAPageThatCannotBeStoredIsServedAndRemembered(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	st := &conflictStore{Store: g.eng.store}
	g.eng.store = st
	q := pageRequest(g, "requests")
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || body(t, p) != "page" || p.Result != Miss {
		t.Fatalf("%+v, %v", p, err)
	}
	if g.held(rawID("up", "simple/requests/page")) {
		t.Fatal("a commit that conflicts must cache nothing")
	}
	if n := st.temps.Load(); n != 1 {
		t.Fatalf("%d temporary files for one lookup", n)
	}
	g.settle()
	if p, err = g.eng.Page(ctx, q, nil); err != nil || body(t, p) != "page" {
		t.Fatalf("the second lookup: %+v, %v", p, err)
	}
	if n := st.temps.Load(); n != 1 {
		t.Errorf("the page was written again: %d temporary files for two lookups", n)
	}
	var warnings int
	for _, ev := range g.events.Recent() {
		if ev.Level == "warn" && strings.Contains(ev.Message, "cannot be stored") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("%d warnings for one unstorable page: it is raised once per key", warnings)
	}
}

// A page whose write finds no room left switches the engine to pass-through,
// just as a download that fails the same way does (e.local, fill.go).
func TestAPageThatFindsNoRoomSwitchesToPassThrough(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/requests/", "page")
	g.eng.store = fullStore{g.eng.store}
	p, err := g.eng.Page(ctx, pageRequest(g, "requests"), nil)
	if err != nil || body(t, p) != "page" {
		t.Fatalf("%+v, %v", p, err)
	}
	if !g.eng.lowDisk.Load() {
		t.Error("a page that could not be written for want of room must switch the engine to pass-through")
	}
	if g.held(rawID("up", "simple/requests/page")) {
		t.Error("nothing is stored when there is no room")
	}
}

// slowStat is a store whose Stat of one object blocks, from its nth call
// on, until released: a slow disk under one key.
type slowStat struct {
	store.Store
	id      store.ID
	from    int32
	calls   atomic.Int32
	blocked chan struct{} // closed when a Stat blocks
	release chan struct{}
	once    sync.Once
}

func (s *slowStat) Stat(ctx context.Context, id store.ID) (*store.Meta, error) {
	if id == s.id && s.calls.Add(1) >= s.from {
		s.once.Do(func() { close(s.blocked) })
		<-s.release
	}
	return s.Store.Stat(ctx, id)
}

// The look at the store a new flight makes is the object's business, not the
// engine's: a slow read under one key does not hold up the misses of others.
func TestASlowStatDoesNotHoldUpOtherPages(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/simple/slow/", "slow")
	g.ups["up"].serve("/simple/fast/", "fast")
	// The lookup's own Stat is the first; the flight's is the second.
	st := &slowStat{Store: g.eng.store, id: rawID("up", "simple/slow/page"), from: 2,
		blocked: make(chan struct{}), release: make(chan struct{})}
	g.eng.store = st
	slow := make(chan error, 1)
	go func() {
		_, err := g.eng.Page(ctx, pageRequest(g, "slow"), nil)
		slow <- err
	}()
	<-st.blocked
	fast := make(chan error, 1)
	go func() {
		_, err := g.eng.Page(ctx, pageRequest(g, "fast"), nil)
		fast <- err
	}()
	select {
	case err := <-fast:
		if err != nil {
			t.Errorf("the other page: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("a Stat blocked under one key held up the page of another")
		defer func() { <-fast }()
	}
	close(st.release)
	if err := <-slow; err != nil {
		t.Fatalf("the slow page: %v", err)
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

// Open streams a page: a held one from the store, whatever its size, with
// the check Body makes, and one an upstream has just sent from its bytes.
func TestPageOpen(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/requests/", "version one")
	q := pageRequest(g, "requests")
	read := func(p *Page) (string, error) {
		t.Helper()
		rc, err := p.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		return string(b), err
	}
	fresh, err := g.eng.Page(ctx, q, nil)
	if err != nil || fresh.Result != Miss {
		t.Fatalf("%+v, %v", fresh, err)
	}
	if got, err := read(fresh); err != nil || got != "version one" {
		t.Errorf("a page just sent opened as %q, %v", got, err)
	}
	held, err := g.eng.Page(ctx, q, nil)
	if err != nil || held.Result != Hit {
		t.Fatalf("%+v, %v", held, err)
	}
	if got, err := read(held); err != nil || got != "version one" {
		t.Errorf("a held page opened as %q, %v", got, err)
	}
	up.serve("/simple/requests/", "version two")
	g.advance(2 * time.Hour)
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := read(held); !errors.Is(err, ErrReplaced) {
		t.Errorf("an older page opened with %v, where the copy it describes is gone", err)
	}
}

// Page requests for distinct keys are bounded engine-wide: each can buffer
// up to 64 MiB, so a burst of distinct pages must queue rather than hold
// gigabytes. A queued flight waits for a slot, it does not fail; a caller
// that gives up while it waits is answered its own error.
func TestPageFlightsAreBounded(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.eng.pageSlots = make(chan struct{}, 2)
	release := make(chan struct{})
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open) // a failure must not leave the upstream's handlers blocked
	var inFlight, most atomic.Int32
	const pages = 6
	for i := range pages {
		g.ups["up"].handle(fmt.Sprintf("/simple/p%d/", i), func(w http.ResponseWriter, r *http.Request) {
			n := inFlight.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			<-release
			inFlight.Add(-1)
			w.Write([]byte("page"))
		})
	}
	errs := make(chan error, pages)
	for i := range pages {
		go func() {
			p, err := g.eng.Page(ctx, pageRequest(g, fmt.Sprintf("p%d", i)), nil)
			if err == nil {
				_, err = p.Body()
			}
			errs <- err
		}()
	}
	eventually(t, "two pages to reach the upstream", func() bool { return inFlight.Load() >= 2 })
	// A caller that leaves while its flight waits for a slot is not held.
	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := g.eng.Page(cctx, pageRequest(g, "p-late"), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a caller that gave up while queued: %v", err)
	}
	open()
	for range pages {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	if m := most.Load(); m > 2 {
		t.Errorf("%d page requests in flight at once, the bound is 2", m)
	}
}
