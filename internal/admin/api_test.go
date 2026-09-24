package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// seed fills the rig with two repos: one configured, one that was removed
// from the configuration and whose objects are still on disk.
func seed(g *rig) {
	g.put(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}, store.KindRaw, "", "aaaa")
	g.put(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}, store.KindRaw, "", "bbbbb")
	g.put(store.ID{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"}, store.KindRaw, "", "c")
	g.put(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}, store.KindRaw, "", "dd")
	g.put(store.ID{Repo: "gone", Upstream: "old", Key: "files/pkg/pkg-1.0.whl"}, store.KindFile, "pkg", "eeeeee")
}

func TestObjects(t *testing.T) {
	g := newRig(t)
	seed(g)

	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools", nil), &res)
	if res.Source != "index" || res.Count != 4 {
		t.Fatalf("%+v", res)
	}
	// A glob narrows by key, an upstream by upstream.
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&glob=dist/*", nil), &res)
	if res.Count != 3 {
		t.Errorf("glob: %d objects", res.Count)
	}
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&glob=dist/*&upstream=up", nil), &res)
	if res.Count != 2 {
		t.Errorf("glob and upstream: %d objects", res.Count)
	}
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&limit=1", nil), &res)
	if res.Count != 1 {
		t.Errorf("limit: %d objects", res.Count)
	}
	// The rows carry what `admin ls` prints.
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=gone", nil), &res)
	o := res.Objects[0]
	if o.Key != "files/pkg/pkg-1.0.whl" || o.Name != "pkg" || o.Size != 6 || len(o.SHA256) != 64 || o.LastAccess == nil {
		t.Errorf("%+v", o)
	}
}

func TestObjectsWantsARepo(t *testing.T) {
	g := newRig(t)
	if msg := g.errorOf(g.call(http.MethodGet, PathObjects, nil), http.StatusBadRequest); !strings.Contains(msg, "repo") {
		t.Fatalf("%q", msg)
	}
	if msg := g.errorOf(g.call(http.MethodGet, PathObjects+"?repo=tools&limit=-2", nil), http.StatusBadRequest); !strings.Contains(msg, "limit") {
		t.Fatalf("%q", msg)
	}
}

func TestSearch(t *testing.T) {
	g := newRig(t)
	seed(g)
	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathSearch+"?q=readme", nil), &res)
	if res.Count != 1 || res.Objects[0].Key != "notes/readme.txt" {
		t.Fatalf("%+v", res)
	}
	// A package name is searched as well as a key.
	g.decode(g.call(http.MethodGet, PathSearch+"?q=PKG", nil), &res)
	if res.Count != 1 || res.Objects[0].Repo != "gone" {
		t.Fatalf("%+v", res)
	}
	if msg := g.errorOf(g.call(http.MethodGet, PathSearch, nil), http.StatusBadRequest); !strings.Contains(msg, "q") {
		t.Fatalf("%q", msg)
	}
}

// Purge deletes the object, its sidecar and its row (spec §11.2).
func TestPurgeGlob(t *testing.T) {
	g := newRig(t)
	seed(g)
	kept := store.ID{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"}
	gone := store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}

	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", Glob: "dist/*", Upstream: "up"}), &res)
	if res.Deleted != 2 || res.Bytes != 9 || !res.Configured || res.Source != "index" {
		t.Fatalf("%+v", res)
	}
	if g.exists(gone) || g.indexed(gone) {
		t.Error("the object or its row survived the purge")
	}
	if !g.exists(kept) || !g.indexed(kept) {
		t.Error("the purge took an object the glob did not name")
	}
	// The other upstream's copy of the same key is untouched.
	if !g.exists(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}) {
		t.Error("the purge crossed upstreams")
	}
}

func TestPurgeAll(t *testing.T) {
	g := newRig(t)
	seed(g)
	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", All: true}), &res)
	if res.Deleted != 4 {
		t.Fatalf("%+v", res)
	}
	var left ObjectsResult
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools", nil), &left)
	if left.Count != 0 {
		t.Errorf("%d objects left", left.Count)
	}
}

// "Everything" is spelled out: a purge with neither a glob nor `all` must
// fail rather than empty a repo.
func TestPurgeRefusesAnAmbiguousRequest(t *testing.T) {
	g := newRig(t)
	seed(g)
	for _, tc := range []struct {
		req  PurgeRequest
		want string
	}{
		{PurgeRequest{}, "repo"},
		{PurgeRequest{Repo: "tools"}, "glob"},
		{PurgeRequest{Repo: "tools", All: true, Glob: "x"}, "not both"},
	} {
		if msg := g.errorOf(g.call(http.MethodPost, PathPurge, tc.req), http.StatusBadRequest); !strings.Contains(msg, tc.want) {
			t.Errorf("%+v: %q", tc.req, msg)
		}
	}
	// A body whose field was misspelled must fail, not purge the whole repo.
	w := g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "pattern": "dist/*"})
	if msg := g.errorOf(w, http.StatusBadRequest); !strings.Contains(msg, "pattern") {
		t.Errorf("%q", msg)
	}
}

// A repo that is no longer configured has no engine: its objects go through
// the store and the index directly (spec §11.2).
func TestPurgeOfARepoThatIsNoLongerConfigured(t *testing.T) {
	g := newRig(t)
	seed(g)
	id := store.ID{Repo: "gone", Upstream: "old", Key: "files/pkg/pkg-1.0.whl"}

	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "gone", All: true}), &res)
	if res.Deleted != 1 || res.Configured {
		t.Fatalf("%+v", res)
	}
	if g.exists(id) || g.indexed(id) {
		t.Error("the object of an unconfigured repo survived")
	}
}

// Invalidate keeps the bytes and zeroes checked_at, so that the next request
// revalidates and an outage still serves the stale copy (spec §11.2).
func TestInvalidate(t *testing.T) {
	g := newRig(t)
	seed(g)
	id := store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}

	var res InvalidateResult
	g.decode(g.call(http.MethodPost, PathInvalidate, InvalidateRequest{Repo: "tools", Glob: "dist/*"}), &res)
	if res.Invalidated != 3 {
		t.Fatalf("%+v", res)
	}
	m, err := g.st.Stat(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if !m.CheckedAt.IsZero() {
		t.Errorf("checked_at is %v, want the zero time", m.CheckedAt)
	}
	if m.Size != 4 || !g.exists(id) {
		t.Error("invalidate lost the bytes")
	}
}

// Only the engine can invalidate, and it knows configured repos alone.
func TestInvalidateRefusesAnUnconfiguredRepo(t *testing.T) {
	g := newRig(t)
	seed(g)
	msg := g.errorOf(g.call(http.MethodPost, PathInvalidate, InvalidateRequest{Repo: "gone"}), http.StatusBadRequest)
	if !strings.Contains(msg, "not configured") || !strings.Contains(msg, "purge") {
		t.Fatalf("%q", msg)
	}
}

// While the index is being rebuilt it does not describe the store: a purge
// run against it would delete a fraction of what was asked for and report
// success (ruling 2).
func TestPurgeRefusesWhileTheIndexIsRebuilding(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	seed(g)
	for _, path := range []string{PathObjects + "?repo=tools", PathSearch + "?q=a"} {
		msg := g.errorOf(g.call(http.MethodGet, path, nil), http.StatusServiceUnavailable)
		if !strings.Contains(msg, "walk=1") {
			t.Errorf("%s: %q", path, msg)
		}
	}
	msg := g.errorOf(g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", All: true}), http.StatusServiceUnavailable)
	if !strings.Contains(msg, "rebuilt") {
		t.Errorf("%q", msg)
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("a refused purge deleted something")
	}
}

// ?walk=1 is the honest, slow answer for an operator who cannot wait: the
// store itself, which is the truth the index is a cache of.
func TestWalkFallback(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	seed(g)

	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathObjects+"?repo=tools&walk=1", nil), &res)
	if res.Source != "store" || res.Count != 4 {
		t.Fatalf("%+v", res)
	}
	// A walk knows nothing about accesses: the field is absent rather than
	// wrong.
	if res.Objects[0].LastAccess != nil {
		t.Errorf("a walk reported a last access: %+v", res.Objects[0])
	}
	g.decode(g.call(http.MethodGet, PathSearch+"?q=readme&walk=1", nil), &res)
	if res.Source != "store" || res.Count != 1 {
		t.Errorf("search: %+v", res)
	}
	var purge PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge+"?walk=1", PurgeRequest{Repo: "tools", Glob: "dist/*"}), &purge)
	if purge.Source != "store" || purge.Deleted != 3 {
		t.Fatalf("%+v", purge)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the walked purge deleted nothing")
	}
}

func TestCleanup(t *testing.T) {
	type report struct {
		Objects int    `json:"objects"`
		Reason  string `json:"reason"`
	}
	var asked string
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(_ context.Context, reason string) (any, error) {
			asked = reason
			return report{Objects: 3, Reason: reason}, nil
		}
	})
	var res CleanupResult
	g.decode(g.call(http.MethodPost, PathCleanup, nil), &res)
	var got report
	if err := json.Unmarshal(res.Cleanup, &got); err != nil {
		t.Fatal(err)
	}
	if got.Objects != 3 || asked != "admin" {
		t.Fatalf("report %+v, reason %q", got, asked)
	}
}

func TestCleanupFailure(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(context.Context, string) (any, error) { return nil, errors.New("the store is read-only") }
	})
	if msg := g.errorOf(g.call(http.MethodPost, PathCleanup, nil), http.StatusInternalServerError); !strings.Contains(msg, "read-only") {
		t.Fatalf("%q", msg)
	}
}

// An instance that runs no cleanup — a test rig, a half-started process —
// says so rather than pretending it ran one.
func TestCleanupWithoutAWorker(t *testing.T) {
	g := newRig(t)
	if msg := g.errorOf(g.call(http.MethodPost, PathCleanup, nil), http.StatusServiceUnavailable); !strings.Contains(msg, "cleanup") {
		t.Fatalf("%q", msg)
	}
}

// /status is the dashboard's own handler, so that the two documents can never
// drift apart.
func TestStatusIsTheDashboardsDocument(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Status = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"v":1,"version":"test"}`))
		})
	})
	w := g.call(http.MethodGet, PathStatus, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"v":1`) {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

func TestStatusWithoutADashboard(t *testing.T) {
	g := newRig(t)
	if msg := g.errorOf(g.call(http.MethodGet, PathStatus, nil), http.StatusServiceUnavailable); msg == "" {
		t.Fatal("no message")
	}
}

// Every answer is JSON, an unknown path and a wrong method included: the
// client parses whatever comes back.
func TestEveryFailureIsJSON(t *testing.T) {
	g := newRig(t)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/nope", http.StatusNotFound},
		{http.MethodPost, PathObjects, http.StatusMethodNotAllowed},
		{http.MethodGet, PathPurge, http.StatusMethodNotAllowed},
	} {
		w := g.call(tc.method, tc.path, nil)
		if msg := g.errorOf(w, tc.want); msg == "" {
			t.Errorf("%s %s: no message", tc.method, tc.path)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s %s: content type %q", tc.method, tc.path, ct)
		}
	}
}

// A cleanup pass run against an index that does not describe the store would
// evict by whatever it happens to hold. The operator must see the 503 that
// says "retry", and the same sentence as every other endpoint, not a 500.
func TestCleanupRefusesWhileTheIndexIsRebuilding(t *testing.T) {
	ran := false
	g := newRig(t, func(d *Deps) {
		d.Index = notReadyIndex{d.Index}
		d.Cleanup = func(context.Context, string) (any, error) {
			ran = true
			return nil, nil
		}
	})
	msg := g.errorOf(g.call(http.MethodPost, PathCleanup, nil), http.StatusServiceUnavailable)
	if !strings.Contains(msg, "rebuilt") {
		t.Errorf("%q", msg)
	}
	if ran {
		t.Error("the pass ran against an index that does not describe the store")
	}
}

// TestAPostFromAPageIsRefused: loopback is the credential against the
// network, not against a page the operator has open. A cross-origin fetch to
// 127.0.0.1 with a simple content type is sent without a preflight and would
// otherwise be executed.
func TestAPostFromAPageIsRefused(t *testing.T) {
	for _, path := range []string{PathPurge, PathInvalidate, PathCleanup} {
		g := newRig(t, func(d *Deps) {
			d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
		})
		seed(g)
		body := bytes.NewReader([]byte(`{"repo":"tools","all":true}`))

		// text/plain is what a fetch() with no headers sends.
		r := request(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s with text/plain: status %d, want 415: %s", path, w.Code, w.Body.String())
		}

		// A browser also says where the page came from.
		r = request(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s from a cross-site page: status %d, want 403: %s", path, w.Code, w.Body.String())
		}

		r = request(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://example.invalid")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s with an Origin: status %d, want 403: %s", path, w.Code, w.Body.String())
		}

		if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
			t.Fatalf("%s: a refused request deleted something", path)
		}
	}
}

// A charset on the content type is still JSON: the client sends the bare
// type, but a script in front of it may not.
func TestAPostWithACharsetIsAccepted(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
	})
	r := request(http.MethodPost, PathCleanup, nil)
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

// TestAGetFromAPageIsRefused: /objects?walk=1 and /search?walk=1 change
// nothing and read every sidecar in the store, so the guard covers the GETs
// too. A page cannot read the answer; it does not have to in order to cost
// the instance the walk.
func TestAGetFromAPageIsRefused(t *testing.T) {
	g := newRig(t)
	seed(g)
	for _, path := range []string{PathObjects + "?repo=tools&walk=1", PathSearch + "?q=a&walk=1", PathStatus} {
		r := request(http.MethodGet, path, nil)
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s from a cross-site page: status %d, want 403: %s", path, w.Code, w.Body.String())
		}

		r = request(http.MethodGet, path, nil)
		r.Header.Set("Origin", "https://example.invalid")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s with an Origin: status %d, want 403: %s", path, w.Code, w.Body.String())
		}
	}
}

// TestARebindingHostIsRefused: a page at http://evil.example:8081/ whose name
// has been re-resolved to 127.0.0.1 is same-origin to the browser — it sends
// "same-origin", no Origin, and application/json needs no preflight there. Its
// Host header is the one thing that still names the attacker.
func TestARebindingHostIsRefused(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
	})
	seed(g)

	refused := func(host string) {
		t.Helper()
		r := request(http.MethodGet, PathObjects+"?repo=tools&walk=1", nil)
		r.Host = host
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("GET with Host %q: status %d, want 403: %s", host, w.Code, w.Body.String())
		}
		r = request(http.MethodPost, PathInvalidate, bytes.NewReader([]byte(`{"repo":"tools"}`)))
		r.Host = host
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("POST with Host %q: status %d, want 403: %s", host, w.Code, w.Body.String())
		}
	}
	refused("evil.example:8081")
	refused("evil.example")
	refused("")

	// What the client and curl send, and the name the listener was configured
	// with, all pass.
	g.dep.Config.AdminListen = "admin.internal:8081"
	g.h = Handler(g.dep)
	for _, host := range []string{"127.0.0.1:8081", "localhost:8081", "[::1]:8081", "127.0.0.1", "admin.internal:8081"} {
		r := request(http.MethodGet, PathObjects+"?repo=tools", nil)
		r.Host = host
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Errorf("Host %q: status %d, want 200: %s", host, w.Code, w.Body.String())
		}
	}
}

// countingWalk counts the objects a walk looked at, which is what "the limit
// bounds the walk" means: a filter applied after the walk would still read
// every sidecar in the store.
type countingWalk struct {
	store.Store
	seen int
}

func (c *countingWalk) Walk(ctx context.Context, fn func(*store.Meta) error) error {
	return c.Store.Walk(ctx, func(m *store.Meta) error {
		c.seen++
		return fn(m)
	})
}

// A search walk stops at the limit, as /objects already did: without it
// `limit` bounded the answer and nothing else, and every ?walk=1 search read
// the whole store.
func TestASearchWalkStopsAtTheLimit(t *testing.T) {
	var counting *countingWalk
	g := newRig(t, func(d *Deps) {
		counting = &countingWalk{Store: d.Store}
		d.Store = counting
	})
	for _, key := range []string{"a-1", "a-2", "a-3", "a-4", "a-5", "a-6"} {
		g.put(store.ID{Repo: "tools", Upstream: "up", Key: "dist/" + key + ".tgz"}, store.KindRaw, "", key)
	}

	var res ObjectsResult
	g.decode(g.call(http.MethodGet, PathSearch+"?q=a-&limit=2&walk=1", nil), &res)
	if res.Source != "store" || res.Count != 2 {
		t.Fatalf("%+v: the limit must be the number of rows", res)
	}
	if counting.seen != 2 {
		t.Errorf("the walk looked at %d objects of 6: the limit must stop the walk, not filter its answer", counting.seen)
	}
}

// A purge that stops half way says how much is already gone: the operator is
// told an object could not be deleted, and purging is idempotent, so what
// they need next is the count.
func TestAPurgeThatFailsReportsWhatItAlreadyDeleted(t *testing.T) {
	g := newRig(t)
	seed(g)
	// The second object of the repo cannot be deleted.
	stuck := store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}
	g.dep.Engine = &refusingEngine{Engine: g.dep.Engine, stuck: stuck.String()}
	g.h = Handler(g.dep)

	w := g.call(http.MethodPost, PathPurge, PurgeRequest{Repo: "tools", All: true})
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	// Two of the repo's four objects come before the stuck one: 4 and 2 bytes.
	if doc.Error == "" || doc.Deleted != 2 || doc.Bytes != 6 {
		t.Fatalf("%+v: the failure must carry what was already deleted", doc)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the objects the purge did delete are still there")
	}
}

// refusingEngine is the real engine with one object that cannot be deleted.
type refusingEngine struct {
	Engine
	stuck string
}

func (e *refusingEngine) Delete(ctx context.Context, id store.ID) error {
	if id.String() == e.stuck {
		return errors.New("test: this object cannot be deleted")
	}
	return e.Engine.Delete(ctx, id)
}

// cancellingEngine cancels the request after its first delete: what SIGTERM
// does to a purge in flight, since the admin socket closes first.
type cancellingEngine struct {
	Engine
	cancel context.CancelFunc
}

func (e *cancellingEngine) Delete(ctx context.Context, id store.ID) error {
	err := e.Engine.Delete(ctx, id)
	e.cancel()
	return err
}

// A purge whose request is gone must stop deleting: the index and the store
// close behind the admin socket at a shutdown, and every further delete would
// remove a file after the data directory's lock was released.
func TestAPurgeStopsWhenTheRequestIsCancelled(t *testing.T) {
	g := newRig(t)
	seed(g)
	stop, cancel := context.WithCancel(context.Background())
	defer cancel()
	g.dep.Engine = &cancellingEngine{Engine: g.dep.Engine, cancel: cancel}
	g.h = Handler(g.dep)

	body, err := json.Marshal(PurgeRequest{Repo: "tools", All: true})
	if err != nil {
		t.Fatal(err)
	}
	r := request(http.MethodPost, PathPurge, bytes.NewReader(body)).WithContext(stop)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)

	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Deleted != 1 {
		t.Errorf("%+v: the purge went on after the request was cancelled", doc)
	}
}
