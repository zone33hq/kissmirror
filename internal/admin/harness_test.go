package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

var ctx = context.Background()

// rig is a whole instance's administrative half: a real store on a temporary
// directory, a real index over it, and the real engine — so that a purge
// here takes the same locks and writes the same rows as one in production.
type rig struct {
	t   *testing.T
	st  *store.FS
	ix  *index.Index
	eng *cache.Engine
	h   http.Handler
	dep Deps
}

func newRig(t *testing.T, build ...func(*Deps)) *rig {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	// A fresh index does not describe the store until it has been filled
	// once; over an empty store that is what marks it ready, and it is what a
	// running instance has done long before an operator reaches the API.
	if _, err := ix.Rebuild(ctx, st, time.Now()); err != nil {
		t.Fatal(err)
	}

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "upstream")
	}))
	t.Cleanup(up.Close)

	cfg := &config.Config{Repos: []*config.Repo{{
		Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{
			Name: "up", URL: up.URL + "/", TTL: config.TTL{D: time.Hour},
			NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 4,
		}},
	}}}
	eng, err := cache.New(cache.Options{
		Config: cfg, Store: st, Index: ix, Registry: metrics.NewRegistry(),
		Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
		Logger: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)

	g := &rig{t: t, st: st, ix: ix, eng: eng}
	g.dep = Deps{Config: cfg, Store: st, Index: ix, Engine: eng}
	for _, fn := range build {
		fn(&g.dep)
	}
	g.h = Handler(g.dep)
	return g
}

// put commits an object and indexes it, the way a fill does.
func (g *rig) put(id store.ID, kind store.Kind, name, body string) {
	g.t.Helper()
	tmp, err := g.st.TempFile()
	if err != nil {
		g.t.Fatal(err)
	}
	tmp.WriteString(body)
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: kind, Name: name, URL: "https://up.example/" + id.Key, Size: int64(len(body)),
		SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream",
		FetchedAt: time.Now(), CheckedAt: time.Now(),
	}
	if err := g.st.Commit(ctx, id, tmp, m); err != nil {
		g.t.Fatal(err)
	}
	if err := g.ix.Upsert(index.RowFromMeta(m, time.Now())); err != nil {
		g.t.Fatal(err)
	}
}

// exists reports whether the object is still in the store.
func (g *rig) exists(id store.ID) bool {
	_, err := g.st.Stat(ctx, id)
	return err == nil
}

// indexed reports whether the index still has the row.
func (g *rig) indexed(id store.ID) bool {
	_, ok, err := g.ix.Get(id.Repo, id.Upstream, id.Key)
	if err != nil {
		g.t.Fatal(err)
	}
	return ok
}

// adminHost is the Host `curl` and admin.Client send: the listener's own
// loopback address. httptest.NewRequest says "example.com", which the API
// refuses — a page whose name was re-resolved to 127.0.0.1 would otherwise
// pass every other check.
const adminHost = "127.0.0.1:8081"

// request builds a request the way a program makes one.
func request(method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.Host = adminHost
	return r
}

// call performs one request against the API and returns the recorder.
func (g *rig) call(method, path string, body any) *httptest.ResponseRecorder {
	g.t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			g.t.Fatal(err)
		}
		reader = bytes.NewReader(b)
	}
	r := request(method, path, reader)
	if method == http.MethodPost {
		// What the client sends on every POST, body or no body: the API
		// refuses anything else, because a type a browser may send without a
		// preflight is a type a page in the operator's tab could have sent.
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	return w
}

// decode reads a successful answer, failing the test on any other status.
func (g *rig) decode(w *httptest.ResponseRecorder, out any) {
	g.t.Helper()
	if w.Code != http.StatusOK {
		g.t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
		g.t.Fatalf("the answer is not JSON: %v\n%s", err, w.Body.String())
	}
}

// errorOf reads the message of a failed answer, failing the test when the
// status is not the expected one.
func (g *rig) errorOf(w *httptest.ResponseRecorder, want int) string {
	g.t.Helper()
	if w.Code != want {
		g.t.Fatalf("status %d, want %d: %s", w.Code, want, w.Body.String())
	}
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		g.t.Fatalf("the failure is not JSON: %v\n%s", err, w.Body.String())
	}
	return doc.Error
}

// notReadyIndex is an index that is open but does not describe the store: a
// rebuild in progress (spec §11.1).
type notReadyIndex struct{ Index }

func (notReadyIndex) Ready() bool { return false }
