package cache

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/zone33hq/kissmirror/internal/store"
)

// indexID is the object the OpenFile tests open: an apt index, which the
// format parses before it answers (apt spec §4.4).
var indexID = store.ID{Repo: "tools", Upstream: "up", Key: "files/pkg/Packages.xz"}

// openRequest is the FileRequest of an apt index held at /files/Packages.xz
// upstream, verified against want, written as Resolve writes it
// ("sha256:<hex>", or "" for no check; npm spec §4.4). resolved counts the
// calls to Resolve.
func openRequest(g *rig, want string, resolved *atomic.Int32) FileRequest {
	up := g.upstream("up")
	return FileRequest{
		Repo: g.repo, Upstream: up, Key: indexID.Key, Kind: store.KindFile, Package: "pkg",
		Resolve: func(context.Context) (string, string, error) {
			resolved.Add(1)
			return up.URL + "files/Packages.xz", want, nil
		},
	}
}

// readAll reads and closes an object that OpenFile returned.
func readAll(t *testing.T, obj store.Object) string {
	t.Helper()
	defer obj.Close()
	b, err := io.ReadAll(obj)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// gate returns a channel an upstream handler waits on and the function that
// opens it. A test that fails before it opens the gate must not leave the
// handler waiting: the upstream's Close would wait for it for ever.
func gate(t *testing.T) (<-chan struct{}, func()) {
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	return release, free
}

// A miss runs the verified fill and returns the stored object; the next call
// is a hit that never resolves.
func TestOpenFileMissThenHit(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := strings.Repeat("Package: km-hello\n", 5000)
	g.ups["up"].serve("/files/Packages.xz", body)
	var resolved atomic.Int32

	obj, m, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), &resolved))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, obj); got != body {
		t.Fatalf("the object reads %d bytes, want %d", len(got), len(body))
	}
	if m.SHA256 != sum(body) || m.Verified != "sha256" || m.Size != int64(len(body)) || m.Kind != store.KindFile || m.Name != "pkg" {
		t.Errorf("meta %+v", m)
	}
	if !g.held(indexID) {
		t.Fatal("the fill must be committed")
	}

	obj, _, err = g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), &resolved))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, obj); got != body {
		t.Fatal("the hit reads other bytes")
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if n := resolved.Load(); n != 1 {
		t.Errorf("resolved %d times: a hit must never resolve", n)
	}
	if stamps := g.eng.Stamps().Drain(); len(stamps) != 1 || stamps[0].Hits != 2 {
		t.Errorf("an opened file is a used file, for cleanup: %+v", stamps)
	}
}

// A client of ServeFile and a caller of OpenFile asking at once share one
// download.
func TestOpenFileJoinsAServeFile(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	half := strings.Repeat("x", 64<<10)
	release, free := gate(t)
	g.ups["up"].handle("/files/Packages.xz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "131072")
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, half)
	})
	served := make(chan string, 1)
	go func() {
		_, body, _ := g.get("/file/up/Packages.xz")
		served <- body
	}()
	eventually(t, "the fill to start", func() bool { return g.ups["up"].hitsOf("/files/Packages.xz") == 1 })

	type opened struct {
		body string
		err  error
	}
	done := make(chan opened, 1)
	go func() {
		obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "", new(atomic.Int32)))
		if err != nil {
			done <- opened{err: err}
			return
		}
		b, err := io.ReadAll(obj)
		obj.Close()
		done <- opened{string(b), err}
	}()
	eventually(t, "OpenFile to join the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		f := g.eng.fills[indexID]
		if f == nil {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refs == 2
	})
	free()
	if got := <-done; got.err != nil || got.body != half+half {
		t.Fatalf("OpenFile: %d bytes, %v", len(got.body), got.err)
	}
	if body := <-served; body != half+half {
		t.Fatalf("ServeFile: %d bytes", len(body))
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 1 {
		t.Errorf("%d downloads, want one", n)
	}
}

// Bytes that do not match the hash are an error, and nothing is stored.
func TestOpenFileHashMismatch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/Packages.xz", "not what InRelease named")
	obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum("what InRelease named"), new(atomic.Int32)))
	if err == nil {
		obj.Close()
		t.Fatal("a hash mismatch must fail the open")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), "hash mismatch") {
		t.Errorf("err %v: a mismatch is an upstream failure", err)
	}
	if g.held(indexID) {
		t.Error("a mismatch must never enter the store")
	}
	if n := g.eng.m.hashMismatch.Value("tools", "up"); n != 1 {
		t.Errorf("a mismatch is counted: %v", n)
	}
}

// A hash that does not read, such as a bare hex with no algorithm, fetches
// nothing, as in serveFile: bytes nothing could check are never stored
// (npm spec §4.4).
func TestOpenFileUnreadableHash(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := "Package: km-hello\n"
	g.ups["up"].serve("/files/Packages.xz", body)
	obj, _, err := g.eng.OpenFile(ctx, openRequest(g, sum(body), new(atomic.Int32)))
	if err == nil {
		obj.Close()
		t.Fatal("a hash that does not read must fail the open")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrDenied) || errors.Is(err, ErrUnavailable) {
		t.Errorf("err %v: an unreadable hash is a failure", err)
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 0 {
		t.Errorf("%d downloads, want none", n)
	}
	if g.held(indexID) {
		t.Error("nothing may enter the store")
	}
}

// The answers that are not bytes: a 404 or a 410 upstream, a Resolve that
// says not found, the deny list, a pin, an upstream that fails.
func TestOpenFileErrors(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	var resolved atomic.Int32

	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrNotFound) {
		t.Errorf("404 upstream: %v", err)
	}
	g.ups["up"].handle("/files/Packages.xz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) })
	g.settle()
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrNotFound) {
		t.Errorf("410 upstream: %v", err)
	}

	q := openRequest(g, "", &resolved)
	q.Resolve = func(context.Context) (string, string, error) { return "", "", ErrNotFound }
	if _, _, err := g.eng.OpenFile(ctx, q); !errors.Is(err, ErrNotFound) {
		t.Errorf("Resolve said not found: %v", err)
	}

	g.repo.Deny = []string{"Packages.xz"}
	before := resolved.Load()
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrDenied) {
		t.Errorf("the file name is denied: %v", err)
	}
	g.repo.Deny = []string{"pkg"}
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrDenied) {
		t.Errorf("the package is denied: %v", err)
	}
	g.repo.Deny = nil
	g.upstream("up").Names = []string{"other-*"}
	if _, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved)); !errors.Is(err, ErrDenied) {
		t.Errorf("an upstream pinned to other names: %v", err)
	}
	g.upstream("up").Names = nil
	if resolved.Load() != before {
		t.Error("a refused open must not resolve")
	}

	g.ups["up"].setDown(true)
	g.settle()
	_, _, err := g.eng.OpenFile(ctx, openRequest(g, "", &resolved))
	if err == nil || errors.Is(err, ErrNotFound) || errors.Is(err, ErrDenied) || errors.Is(err, ErrUnavailable) {
		t.Errorf("an upstream that fails: %v", err)
	}
	if g.held(indexID) {
		t.Error("nothing is stored")
	}
}

// When the engine cannot keep the file — a nearly full disk, a path found
// impossible to store, a store that fails — the open says so with
// ErrUnavailable, and the format proxies instead.
func TestOpenFileCannotHold(t *testing.T) {
	body := "Package: km-hello\n"
	for name, setup := range map[string]func(g *rig){
		"low disk":       func(g *rig) { g.eng.SetLowDisk(true) },
		"unstorable":     func(g *rig) { g.eng.unstorable.Put("tools", "up", indexID.Key, g.clock.now()) },
		"the disk fills": func(g *rig) { g.eng.store = fullStore{g.eng.store} },
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, upstreamSpec{name: "up"})
			g.ups["up"].serve("/files/Packages.xz", body)
			setup(g)
			obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), new(atomic.Int32)))
			if !errors.Is(err, ErrUnavailable) {
				if obj != nil {
					obj.Close()
				}
				t.Fatalf("err %v, want ErrUnavailable", err)
			}
			if g.held(indexID) {
				t.Error("nothing is stored")
			}
		})
	}
}

// A caller that leaves stops waiting; the fill goes on for the others.
func TestOpenFileCallerLeaves(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	release, free := gate(t)
	g.ups["up"].handle("/files/Packages.xz", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "first, ")
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, "second")
	})
	cctx, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	go func() {
		_, _, err := g.eng.OpenFile(cctx, openRequest(g, "", new(atomic.Int32)))
		errc <- err
	}()
	eventually(t, "the fill to start", func() bool { return g.ups["up"].hitsOf("/files/Packages.xz") == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	free()
	eventually(t, "the fill to finish without its caller", func() bool { return g.held(indexID) })
}

// Held says whether the store holds a file, and does nothing else: no
// upstream is asked, no access stamp is recorded (the serve that follows
// records the one of a hit), and a file that is not there stays absent.
func TestHeld(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := "Package: km-hello\n"
	g.ups["up"].serve("/files/Packages.xz", body)

	if g.eng.Held(ctx, indexID) {
		t.Fatal("nothing is held yet")
	}
	if n := g.ups["up"].hitsOf("/files/Packages.xz"); n != 0 {
		t.Errorf("Held asked the upstream %d times", n)
	}
	obj, _, err := g.eng.OpenFile(ctx, openRequest(g, "sha256:"+sum(body), new(atomic.Int32)))
	if err != nil {
		t.Fatal(err)
	}
	obj.Close()
	g.eng.Stamps().Drain()

	if !g.eng.Held(ctx, indexID) {
		t.Fatal("a stored file is held")
	}
	if stamps := g.eng.Stamps().Drain(); len(stamps) != 0 {
		t.Errorf("Held records no access stamp: %+v", stamps)
	}
	other := store.ID{Repo: indexID.Repo, Upstream: "other", Key: indexID.Key}
	if g.eng.Held(ctx, other) {
		t.Error("a file is held under its own upstream only")
	}
}
