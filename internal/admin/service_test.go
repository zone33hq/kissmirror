package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// service is the rig's service, built from the same Deps as its API: what
// the admin UI calls (step-3 spec §7).
func (g *rig) service() *Operations { return NewService(g.dep) }

// The service refuses what the API answers with 400, and says so with
// ErrInvalid, so that the UI can tell a mistake from a failure.
func TestServiceRefusesAnInvalidRequest(t *testing.T) {
	g := newRig(t)
	seed(g)
	s := g.service()
	for name, call := range map[string]func() error{
		"objects without a repo": func() error { _, err := s.Objects(ctx, ObjectsQuery{}); return err },
		"objects with a negative limit": func() error {
			_, err := s.Objects(ctx, ObjectsQuery{Repo: "tools", Limit: -1})
			return err
		},
		"search without text":  func() error { _, err := s.Search(ctx, "", 0, false); return err },
		"blobs after garbage":  func() error { _, err := s.Blobs(ctx, "not-hex", 0, false); return err },
		"purge without a repo": func() error { _, err := s.Purge(ctx, PurgeRequest{Glob: "*"}); return err },
		"purge without a glob": func() error { _, err := s.Purge(ctx, PurgeRequest{Repo: "tools"}); return err },
		"purge with keys and a glob": func() error {
			_, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"notes/readme.txt"}, Glob: "dist/*"})
			return err
		},
		"purge with keys and all": func() error {
			_, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"notes/readme.txt"}, All: true})
			return err
		},
		"purge with an empty key": func() error {
			_, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{""}})
			return err
		},
		"invalidate with keys and a glob": func() error {
			_, err := s.Invalidate(ctx, InvalidateRequest{Repo: "tools", Keys: []string{"notes/readme.txt"}, Glob: "dist/*"})
			return err
		},
		"invalidate an unconfigured repo": func() error {
			_, err := s.Invalidate(ctx, InvalidateRequest{Repo: "gone"})
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	for _, id := range []store.ID{
		{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"},
		{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"},
	} {
		if !g.exists(id) {
			t.Errorf("a refused request deleted %s", id)
		}
	}
}

// Every method answers ErrIndexNotReady while the index is rebuilding, and
// the walk while the caller asks for one (ruling 2).
func TestServiceWhileTheIndexIsRebuilding(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Index = notReadyIndex{d.Index}
		d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
	})
	seed(g)
	s := g.service()
	if s.Ready() {
		t.Fatal("Ready while the index is rebuilding")
	}
	for name, call := range map[string]func(walk bool) (string, error){
		"objects": func(walk bool) (string, error) {
			res, err := s.Objects(ctx, ObjectsQuery{Repo: "tools", Walk: walk})
			return res.Source, err
		},
		"search": func(walk bool) (string, error) {
			res, err := s.Search(ctx, "readme", 0, walk)
			return res.Source, err
		},
		"blobs": func(walk bool) (string, error) {
			res, err := s.Blobs(ctx, "", 0, walk)
			return res.Source, err
		},
		"invalidate": func(walk bool) (string, error) {
			res, err := s.Invalidate(ctx, InvalidateRequest{Repo: "tools", Glob: "notes/*", Walk: walk})
			return res.Source, err
		},
		"purge": func(walk bool) (string, error) {
			res, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Glob: "notes/*", Walk: walk})
			return res.Source, err
		},
	} {
		if _, err := call(false); !errors.Is(err, ErrIndexNotReady) {
			t.Errorf("%s: %v, want ErrIndexNotReady", name, err)
		}
		if source, err := call(true); err != nil || source != "store" {
			t.Errorf("%s with a walk: source %q, %v", name, source, err)
		}
	}
	if _, err := s.Cleanup(ctx, "test"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("cleanup: %v, want ErrIndexNotReady", err)
	}
}

// Keys select exact keys: every upstream's copy when no upstream is named,
// one upstream's when one is, and never a key a glob would have matched.
func TestPurgeKeys(t *testing.T) {
	g := newRig(t)
	seed(g)
	s := g.service()
	res, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"dist/a-1.0.tgz", "notes/readme.txt", "absent", "dist/a-1.0.tgz"}})
	if err != nil {
		t.Fatal(err)
	}
	// dist/a-1.0.tgz from both upstreams (4 and 2 bytes) and the readme (1);
	// a key named twice is deleted once, and a key nobody holds is no error.
	if res.Deleted != 3 || res.Bytes != 7 || res.Source != "index" || !res.Configured {
		t.Fatalf("%+v", res)
	}
	for _, id := range []store.ID{
		{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"},
		{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"},
		{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"},
	} {
		if g.exists(id) || g.indexed(id) {
			t.Errorf("%s survived", id)
		}
	}
	if kept := (store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}); !g.exists(kept) || !g.indexed(kept) {
		t.Error("a purge by keys took a key it did not name")
	}
}

func TestPurgeKeysOfOneUpstream(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Purge(ctx, PurgeRequest{Repo: "tools", Upstream: "other", Keys: []string{"dist/a-1.0.tgz"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.Bytes != 2 {
		t.Fatalf("%+v", res)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}) {
		t.Error("the named upstream's copy survived")
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the purge crossed upstreams")
	}
}

// A key is a key, not a pattern: "dist/*" names an object called dist/*,
// which nobody holds, and not the three under dist/.
func TestPurgeKeysAreNotGlobs(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"dist/*", "*"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 {
		t.Fatalf("%+v", res)
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("a key was read as a glob")
	}
}

// Keys work on a repo that is no longer configured, through the store and
// the index, like a glob does (spec §11.2), and through a walk of the store.
func TestPurgeKeysOfAnUnconfiguredRepoAndByWalk(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Purge(ctx, PurgeRequest{Repo: "gone", Keys: []string{"files/pkg/pkg-1.0.whl"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.Configured {
		t.Fatalf("%+v", res)
	}

	g = newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	seed(g)
	res, err = g.service().Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"notes/readme.txt", "dist/*"}, Walk: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.Source != "store" {
		t.Fatalf("%+v", res)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"}) {
		t.Error("the walked purge by keys deleted nothing")
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the walk read a key as a glob")
	}
}

func TestInvalidateKeys(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Invalidate(ctx, InvalidateRequest{Repo: "tools", Keys: []string{"dist/a-1.0.tgz"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Invalidated != 2 || res.Source != "index" {
		t.Fatalf("%+v", res)
	}
	checked := func(id store.ID) bool {
		t.Helper()
		m, err := g.st.Stat(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return !m.CheckedAt.IsZero()
	}
	if checked(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) ||
		checked(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}) {
		t.Error("a named key was not invalidated")
	}
	if !checked(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}) {
		t.Error("an invalidation by keys touched a key it did not name")
	}
}

// Keys arrive through the API's JSON like every other field; the CLI never
// sends them, but the API is the one door the service has on the socket.
func TestPurgeKeysThroughTheAPI(t *testing.T) {
	g := newRig(t)
	seed(g)
	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "keys": []string{"notes/readme.txt"}}), &res)
	if res.Deleted != 1 {
		t.Fatalf("%+v", res)
	}
	msg := g.errorOf(g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "keys": []string{"a"}, "all": true}), http.StatusBadRequest)
	if !strings.Contains(msg, "keys") || strings.HasPrefix(msg, "admin:") {
		t.Errorf("%q", msg)
	}
	// The walk is the query's, as for every POST; a body cannot ask for it.
	msg = g.errorOf(g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "glob": "*", "walk": true}), http.StatusBadRequest)
	if !strings.Contains(msg, "walk") {
		t.Errorf("%q", msg)
	}
}

// fakeService records what the API asked for and answers what the test set.
type fakeService struct {
	err error

	objects    ObjectsQuery
	search     []any
	blobs      []any
	purge      PurgeRequest
	purgeRes   PurgeResult
	invalidate InvalidateRequest
	reason     string
}

func (f *fakeService) Ready() bool { return true }

func (f *fakeService) Objects(_ context.Context, q ObjectsQuery) (ObjectsResult, error) {
	f.objects = q
	return ObjectsResult{Source: "index", Count: 1, Objects: []Object{{Repo: q.Repo, Key: "k"}}}, f.err
}

func (f *fakeService) Search(_ context.Context, text string, limit int, walk bool) (ObjectsResult, error) {
	f.search = []any{text, limit, walk}
	return ObjectsResult{Source: "store", Objects: []Object{}}, f.err
}

func (f *fakeService) Blobs(_ context.Context, after string, limit int, walk bool) (BlobsResult, error) {
	f.blobs = []any{after, limit, walk}
	return BlobsResult{Source: "index", Blobs: []Blob{}}, f.err
}

func (f *fakeService) Purge(_ context.Context, req PurgeRequest) (PurgeResult, error) {
	f.purge = req
	return f.purgeRes, f.err
}

func (f *fakeService) Invalidate(_ context.Context, req InvalidateRequest) (InvalidateResult, error) {
	f.invalidate = req
	return InvalidateResult{Source: "index", Invalidated: 3}, f.err
}

func (f *fakeService) Cleanup(_ context.Context, reason string) (CleanupResult, error) {
	f.reason = reason
	return CleanupResult{Cleanup: json.RawMessage(`{"objects":1}`)}, f.err
}

// callAPI performs one request against the API over a service.
func callAPI(t *testing.T, s Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := request(method, path, strings.NewReader(body))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	APIHandler(s, nil, nil).ServeHTTP(w, r)
	return w
}

// The handlers are wrappers: they turn the query and the body into the
// service's arguments, and its answer into the JSON the API documents.
func TestTheAPIPassesItsArgumentsToTheService(t *testing.T) {
	f := &fakeService{}
	w := callAPI(t, f, http.MethodGet, PathObjects+"?repo=tools&upstream=up&glob=dist/*&limit=5&walk=1", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"key":"k"`) {
		t.Fatalf("objects: %d %s", w.Code, w.Body.String())
	}
	if want := (ObjectsQuery{Repo: "tools", Upstream: "up", Glob: "dist/*", Limit: 5, Walk: true}); f.objects != want {
		t.Errorf("objects: %+v", f.objects)
	}
	callAPI(t, f, http.MethodGet, PathSearch+"?q=readme&limit=2", "")
	if !reflect.DeepEqual(f.search, []any{"readme", 2, false}) {
		t.Errorf("search: %v", f.search)
	}
	callAPI(t, f, http.MethodGet, PathBlobs+"?after=ab&limit=3&walk=yes", "")
	if !reflect.DeepEqual(f.blobs, []any{"ab", 3, true}) {
		t.Errorf("blobs: %v", f.blobs)
	}
	callAPI(t, f, http.MethodPost, PathPurge+"?walk=1", `{"repo":"tools","upstream":"up","keys":["a","b"]}`)
	if want := (PurgeRequest{Repo: "tools", Upstream: "up", Keys: []string{"a", "b"}, Walk: true}); !reflect.DeepEqual(f.purge, want) {
		t.Errorf("purge: %+v", f.purge)
	}
	w = callAPI(t, f, http.MethodPost, PathInvalidate, `{"repo":"tools","glob":"dist/*"}`)
	if want := (InvalidateRequest{Repo: "tools", Glob: "dist/*"}); !reflect.DeepEqual(f.invalidate, want) || !strings.Contains(w.Body.String(), `"invalidated":3`) {
		t.Errorf("invalidate: %+v, %s", f.invalidate, w.Body.String())
	}
	w = callAPI(t, f, http.MethodPost, PathCleanup, "")
	if f.reason != "admin" || !strings.Contains(w.Body.String(), `"cleanup":{"objects":1}`) {
		t.Errorf("cleanup: reason %q, %s", f.reason, w.Body.String())
	}
}

// The status of an answer comes from the service's error, exactly as the API
// answered before the service existed: ErrInvalid is 400 with the sentence
// after its prefix, ErrIndexNotReady 503, anything else 500, and a purge that
// stopped half way carries what it had deleted.
func TestTheAPIMapsTheServicesErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"invalid", fmt.Errorf("%w: glob is not a glob", ErrInvalid), http.StatusBadRequest, "glob is not a glob"},
		{"not ready", ErrIndexNotReady, http.StatusServiceUnavailable, ErrIndexNotReady.Error()},
		{"not ready, wrapped", fmt.Errorf("cleanup: %w", ErrIndexNotReady), http.StatusServiceUnavailable, "cleanup: " + ErrIndexNotReady.Error()},
		{"failure", errors.New("admin: the disk is on fire"), http.StatusInternalServerError, "admin: the disk is on fire"},
	}
	calls := map[string][2]string{
		"objects":    {http.MethodGet, PathObjects + "?repo=tools"},
		"search":     {http.MethodGet, PathSearch + "?q=a"},
		"blobs":      {http.MethodGet, PathBlobs},
		"purge":      {http.MethodPost, PathPurge},
		"invalidate": {http.MethodPost, PathInvalidate},
		"cleanup":    {http.MethodPost, PathCleanup},
	}
	for _, c := range cases {
		for name, call := range calls {
			body := ""
			if call[0] == http.MethodPost && name != "cleanup" {
				body = `{"repo":"tools","all":true}`
				if name == "invalidate" {
					body = `{"repo":"tools"}`
				}
			}
			w := callAPI(t, &fakeService{err: c.err}, call[0], call[1], body)
			var doc errorDoc
			if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
				t.Fatalf("%s, %s: %v", c.name, name, err)
			}
			if w.Code != c.code || doc.Error != c.msg {
				t.Errorf("%s, %s: %d %q, want %d %q", c.name, name, w.Code, doc.Error, c.code, c.msg)
			}
		}
	}

	f := &fakeService{err: errors.New("admin: purge tools/up/b: stuck"), purgeRes: PurgeResult{Source: "index", Deleted: 2, Bytes: 6}}
	w := callAPI(t, f, http.MethodPost, PathPurge, `{"repo":"tools","all":true}`)
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError || doc.Deleted != 2 || doc.Bytes != 6 || doc.Error != "admin: purge tools/up/b: stuck" {
		t.Fatalf("%d %+v", w.Code, doc)
	}
}
