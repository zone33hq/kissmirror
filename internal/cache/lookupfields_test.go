package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// refRequest is a document the way the hf format asks for a revision of a
// repo (AI spec §6.1): pins and the deny list match the repo id, while the
// key, the URL and the negative cache are the revision's.
func refRequest(g *rig, id, rev string) LookupRequest {
	return LookupRequest{
		Repo: g.repo, Name: id, Negative: id + "@" + rev, Key: "models/" + id + "/-/refs/" + rev, Kind: store.KindTag, Package: id,
		URL: func(up *config.Upstream) string { return up.URL + "api/models/" + id + "/revision/" + rev },
	}
}

// Negative names the negative cache apart from Name: a revision that does
// not exist says nothing about the other revisions of the repo, whose deny
// and pin name is the same (survey U3).
func TestNegativeNamesTheNegativeCacheApartFromName(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/api/models/org/model/revision/main", `{"sha":"a"}`)
	dev := refRequest(g, "org/model", "dev")
	if _, err := g.eng.Page(ctx, dev, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown revision: %v", err)
	}
	if _, ok := g.eng.negative.Get("tools", "up", "org/model@dev"); !ok {
		t.Error("the 404 must be remembered under Negative")
	}
	if _, ok := g.eng.negative.Get("tools", "up", "org/model"); ok {
		t.Error("the 404 of one revision must not be remembered under the repo id")
	}
	p, err := g.eng.Page(ctx, refRequest(g, "org/model", "main"), nil)
	if err != nil || body(t, p) != `{"sha":"a"}` {
		t.Fatalf("another revision of the same repo: %+v, %v", p, err)
	}
	// The negative entry answers the unknown revision again, without asking.
	before := up.hitsOf("/api/models/org/model/revision/dev")
	if _, err := g.eng.Page(ctx, dev, nil); !errors.Is(err, ErrNotFound) || up.hitsOf("/api/models/org/model/revision/dev") != before {
		t.Fatalf("a fresh negative entry: %v, %d requests", err, up.hitsOf("/api/models/org/model/revision/dev")-before)
	}
	// When the revision appears, the 200 forgets the entry it was under.
	up.serve("/api/models/org/model/revision/dev", `{"sha":"b"}`)
	g.advance(time.Hour)
	if p, err := g.eng.Page(ctx, dev, nil); err != nil || body(t, p) != `{"sha":"b"}` {
		t.Fatalf("the revision now exists: %v", err)
	}
	if _, ok := g.eng.negative.Get("tools", "up", "org/model@dev"); ok {
		t.Error("a 200 must forget the negative entry of Negative")
	}
	// The deny list still matches Name.
	g.repo.Deny = []string{"org/*"}
	if _, err := g.eng.Page(ctx, refRequest(g, "org/model", "main"), nil); !errors.Is(err, ErrDenied) {
		t.Fatalf("deny matches the repo id: %v", err)
	}
}

// Without Negative, the negative cache is keyed by Name, as it always was:
// two keys of one name share their "not found".
func TestAnEmptyNegativeIsName(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/api/models/org/model/revision/main", `{"sha":"a"}`)
	dev := refRequest(g, "org/model", "dev")
	dev.Negative = ""
	if _, err := g.eng.Page(ctx, dev, nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, ok := g.eng.negative.Get("tools", "up", "org/model"); !ok {
		t.Fatal("with no Negative, the 404 is remembered under Name")
	}
	main := refRequest(g, "org/model", "main")
	main.Negative = ""
	if _, err := g.eng.Page(ctx, main, nil); !errors.Is(err, ErrNotFound) || up.hitsOf("/api/models/org/model/revision/main") != 0 {
		t.Fatalf("a name remembered as not found answers every key of it: %v", err)
	}
}

// /negraw/<path> is a raw file whose negative name is "the-name@<path>",
// under the one Name "the-name".
func init() {
	testRoutes["/negraw/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		g.eng.ServeRevalidated(w, r, LookupRequest{
			Repo: g.repo, Name: "the-name", Negative: "the-name@" + rest, Key: "neg/" + rest, Kind: store.KindRaw,
			URL: func(up *config.Upstream) string { return up.URL + "neg/" + rest },
		})
	}
}

// Negative applies to a revalidated object too: the lookup of a raw file
// remembers its 404 under the name the format chose.
func TestNegativeOfAServedObject(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	if resp, _ := g.mustGet("/negraw/a"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("got %d", resp.StatusCode)
	}
	if _, ok := g.eng.negative.Get("tools", "up", "the-name@a"); !ok {
		t.Error("the 404 of a fill is remembered under Negative")
	}
	if _, ok := g.eng.negative.Get("tools", "up", "the-name"); ok {
		t.Error("and not under Name")
	}
	resp, _ := g.mustGet("/negraw/a", "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusNotFound || g.ups["up"].hitsOf("/neg/a") != 1 {
		t.Fatalf("a fresh negative entry answers a pass-through too: %d, %d requests", resp.StatusCode, g.ups["up"].hitsOf("/neg/a"))
	}
	g.ups["up"].serve("/neg/b", "bytes")
	if resp, body := g.mustGet("/negraw/b"); resp.StatusCode != http.StatusOK || body != "bytes" {
		t.Fatalf("another negative name of the same Name: %d %q", resp.StatusCode, body)
	}
}

// An Immutable page, once held, is never asked for again: not past the ttl,
// not when the caller asks for a revalidation (survey U3; the info of a
// commit and a tree page under a commit cannot change).
func TestAnImmutablePageIsNeverRevalidated(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/frozen/", "one")
	q := pageRequest(g, "frozen")
	q.Immutable = true
	if p, err := g.eng.Page(ctx, q, nil); err != nil || p.Result != Miss {
		t.Fatalf("%+v, %v", p, err)
	}
	g.advance(48 * time.Hour)
	up.serve("/simple/frozen/", "two")
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || p.Result != Hit || p.Asked || body(t, p) != "one" {
		t.Fatalf("past the ttl: %+v, %v", p, err)
	}
	p, err = g.eng.PageFrom(ctx, q, g.upstream("up"), nil, true)
	if err != nil || p.Result != Hit || p.Asked || body(t, p) != "one" {
		t.Fatalf("a forced revalidation: %+v, %v", p, err)
	}
	if n := up.hitsOf("/simple/frozen/"); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	// Without Immutable the same copy is revalidated: the default is the
	// revalidate rule of every other page.
	q.Immutable = false
	if p, err = g.eng.Page(ctx, q, nil); err != nil || p.Result != Miss || body(t, p) != "two" {
		t.Fatalf("a mutable page past its ttl: %+v, %v", p, err)
	}
}

// Status remaps the upstream's status before the lookup acts on it: the Hub
// answers 401 with no error code for a repo that does not exist, which the
// hf format reads as a 404 (survey U8a). The function sees the headers, so
// that a 401 that says something else stays what it is.
func TestStatusRemapsTheUpstreamAnswer(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.handle("/api/models/org/none/revision/main", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Invalid username or password.", http.StatusUnauthorized)
	})
	up.handle("/api/models/org/gated/revision/main", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Error-Code", "GatedRepo")
		http.Error(w, "restricted", http.StatusUnauthorized)
	})
	var seen atomic.Int32
	status := func(s int, h http.Header) int {
		seen.Add(1)
		if s == http.StatusUnauthorized && h.Get("X-Error-Code") == "" {
			return http.StatusNotFound
		}
		return s
	}

	plain := refRequest(g, "org/none", "main")
	if _, err := g.eng.Page(ctx, plain, nil); !errors.Is(err, ErrUpstream) {
		t.Fatalf("without Status a 401 is an upstream failure: %v", err)
	}
	q := plain
	q.Status = status
	if _, err := g.eng.Page(ctx, q, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a 401 read as a 404: %v", err)
	}
	if _, ok := g.eng.negative.Get("tools", "up", "org/none@main"); !ok {
		t.Error("a remapped 404 is remembered like any 404")
	}
	gated := refRequest(g, "org/gated", "main")
	gated.Status = status
	if _, err := g.eng.Page(ctx, gated, nil); !errors.Is(err, ErrUpstream) {
		t.Fatalf("a 401 the function keeps: %v", err)
	}
	if seen.Load() != 2 {
		t.Errorf("Status was called %d times, want 2", seen.Load())
	}

	// A held copy whose upstream now answers with a status remapped to 404
	// goes, as after any 404.
	up.serve("/api/models/org/gone/revision/main", `{"sha":"a"}`)
	gone := refRequest(g, "org/gone", "main")
	gone.Status = status
	if _, err := g.eng.Page(ctx, gone, nil); err != nil {
		t.Fatal(err)
	}
	up.handle("/api/models/org/gone/revision/main", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "Invalid username or password.", http.StatusUnauthorized)
	})
	g.advance(2 * time.Hour)
	if _, err := g.eng.Page(ctx, gone, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a held copy remapped away: %v", err)
	}
	if g.held(rawID("up", gone.Key)) {
		t.Error("the copy goes with a remapped 404")
	}
}

// envelope is what the Transform of these tests stores: the upstream's body
// and the cursor its Link header carried, which a stored object cannot keep
// otherwise (survey U11).
type envelope struct {
	Entries json.RawMessage `json:"entries"`
	Next    string          `json:"next"`
}

func folding(calls *atomic.Int32) func(*upstream.PageResponse) (*upstream.PageResponse, error) {
	return func(p *upstream.PageResponse) (*upstream.PageResponse, error) {
		calls.Add(1)
		if !json.Valid(p.Body) {
			return nil, fmt.Errorf("not JSON")
		}
		b, err := json.Marshal(envelope{Entries: p.Body, Next: p.Header.Get("Link")})
		if err != nil {
			return nil, err
		}
		return &upstream.PageResponse{Status: p.Status, Header: p.Header, Body: b}, nil
	}
}

// Transform rewrites a 200 before it is committed: what is stored, served
// and revalidated is the transformed document, under the upstream's own
// validators. It is not called on a 304 or a 404.
func TestTransformChangesWhatIsStored(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	etag := `"tree-1"`
	up.handle("/api/models/org/model/tree/abc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Link", `<next>; rel="next"`)
		w.Write([]byte(`[{"path":"a"}]`))
	})
	var calls atomic.Int32
	q := LookupRequest{
		Repo: g.repo, Name: "org/model", Key: "models/org/model/-/tree/abc", Kind: store.KindPage, Package: "org/model",
		URL:       func(up *config.Upstream) string { return up.URL + "api/models/org/model/tree/abc" },
		Transform: folding(&calls),
	}
	want := `{"entries":[{"path":"a"}],"next":"\u003cnext\u003e; rel=\"next\""}`
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || body(t, p) != want || p.Meta.ETag != etag || p.Meta.ContentType != "application/json" {
		t.Fatalf("%+v, %v", p, err)
	}
	if p.Meta.Size != int64(len(want)) || p.Meta.SHA256 != sum(want) {
		t.Errorf("the sidecar describes the transformed bytes: %+v", p.Meta)
	}
	g.advance(2 * time.Hour)
	if p, err = g.eng.Page(ctx, q, nil); err != nil || p.Result != Hit || !p.Asked || body(t, p) != want {
		t.Fatalf("revalidated with the upstream's ETag: %+v, %v", p, err)
	}
	if calls.Load() != 1 {
		t.Errorf("Transform ran %d times: a 304 has no body to transform", calls.Load())
	}
	missing := q
	missing.Key, missing.Name = "models/org/none/-/tree/abc", "org/none"
	missing.URL = func(up *config.Upstream) string { return up.URL + "api/models/org/none/tree/abc" }
	if _, err := g.eng.Page(ctx, missing, nil); !errors.Is(err, ErrNotFound) || calls.Load() != 1 {
		t.Fatalf("a 404 is not transformed: %v, %d calls", err, calls.Load())
	}
}

// A Transform that refuses the body is an upstream failure: nothing is
// stored, and the last known answer wins (spec §6.3 step 5).
func TestATransformErrorIsAnUpstreamFailure(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	up := g.ups["up"]
	up.serve("/simple/doc/", `{"ok":true}`)
	var calls atomic.Int32
	q := pageRequest(g, "doc")
	q.Transform = folding(&calls)
	if _, err := g.eng.Page(ctx, q, nil); err != nil {
		t.Fatal(err)
	}
	up.serve("/simple/doc/", "<html>a login page</html>")
	g.advance(2 * time.Hour)
	p, err := g.eng.Page(ctx, q, nil)
	if err != nil || p.Result != Stale || body(t, p) != `{"entries":{"ok":true},"next":""}` {
		t.Fatalf("a refused body serves the held copy: %+v, %v", p, err)
	}
	fresh := pageRequest(g, "other")
	fresh.Transform = q.Transform
	up.serve("/simple/other/", "not json")
	if _, err := g.eng.Page(ctx, fresh, nil); !errors.Is(err, ErrUpstream) {
		t.Fatalf("nothing held: %v", err)
	}
	if g.held(rawID("up", fresh.Key)) {
		t.Error("a refused body must not be stored")
	}
	// A Transform that returns no page, or another status, is refused the
	// same way: the flight commits only a 200.
	odd := pageRequest(g, "odd")
	up.serve("/simple/odd/", "{}")
	odd.Transform = func(p *upstream.PageResponse) (*upstream.PageResponse, error) {
		return &upstream.PageResponse{Status: http.StatusNotFound, Header: p.Header}, nil
	}
	if _, err := g.eng.Page(ctx, odd, nil); !errors.Is(err, ErrUpstream) {
		t.Fatalf("another status: %v", err)
	}
	odd.Transform = func(*upstream.PageResponse) (*upstream.PageResponse, error) { return nil, nil }
	if _, err := g.eng.Page(ctx, odd, nil); !errors.Is(err, ErrUpstream) {
		t.Fatalf("no page: %v", err)
	}
}
