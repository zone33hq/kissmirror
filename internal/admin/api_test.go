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
		r := httptest.NewRequest(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "text/plain;charset=UTF-8")
		w := httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s with text/plain: status %d, want 415: %s", path, w.Code, w.Body.String())
		}

		// A browser also says where the page came from.
		r = httptest.NewRequest(http.MethodPost, path, body)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w = httptest.NewRecorder()
		g.h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s from a cross-site page: status %d, want 403: %s", path, w.Code, w.Body.String())
		}

		r = httptest.NewRequest(http.MethodPost, path, body)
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
	r := httptest.NewRequest(http.MethodPost, PathCleanup, nil)
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}
