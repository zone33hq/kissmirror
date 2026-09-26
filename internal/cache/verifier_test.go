package cache

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// fakeVerifier is a format's verifier (apk spec §6) that keeps every byte it
// was fed, in the order it came, and answers what its test tells it to.
type fakeVerifier struct {
	mu       sync.Mutex
	got      bytes.Buffer
	writes   int
	failAt   int64           // Write fails once this many bytes were fed; 0 for never
	verr     error           // what Verify returns
	hold     <-chan struct{} // Verify waits for it when set
	verifies atomic.Int32
	entered  chan struct{} // closed when Verify is called
	once     sync.Once
}

func newFakeVerifier() *fakeVerifier { return &fakeVerifier{entered: make(chan struct{})} }

func (v *fakeVerifier) Write(p []byte) (int, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.writes++
	if v.failAt > 0 && int64(v.got.Len()+len(p)) >= v.failAt {
		return 0, errors.New("fake: a fourth member")
	}
	return v.got.Write(p)
}

func (v *fakeVerifier) Verify() error {
	v.verifies.Add(1)
	v.once.Do(func() { close(v.entered) })
	if v.hold != nil {
		<-v.hold
	}
	return v.verr
}

func (v *fakeVerifier) Name() string { return "fake" }

func (v *fakeVerifier) fed() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.got.String()
}

// verifiers holds the verifier each /verified/ file is resolved with, by
// file name. A name with none resolves to no verifier at all.
var verifiers sync.Map

// /verified/<upstream>/<name> is an immutable file of the package "pkg" that
// ResolveVerifier hands to the fill with verifiers[name] (apk spec §6).
// verifierResolves counts the calls, which a hit must never make.
var verifierResolves atomic.Int32

func init() {
	testRoutes["/verified/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
		upName, name, _ := strings.Cut(rest, "/")
		g.eng.ServeFile(w, r, verifiedRequest(g, upName, name))
	}
}

// verifiedRequest is the FileRequest of /verified/.
func verifiedRequest(g *rig, upName, name string) FileRequest {
	up := g.upstream(upName)
	return FileRequest{
		Repo: g.repo, Upstream: up, Key: "files/pkg/" + name, Kind: store.KindFile, Package: "pkg",
		ResolveVerifier: func(context.Context) (string, Verifier, error) {
			verifierResolves.Add(1)
			var v Verifier
			if fv, ok := verifiers.Load(name); ok {
				v = fv.(*fakeVerifier)
			}
			return up.URL + "files/" + name, v, nil
		},
	}
}

// useVerifier registers v for the file name until the end of the test.
func useVerifier(t *testing.T, name string, v *fakeVerifier) {
	verifiers.Store(name, v)
	t.Cleanup(func() { verifiers.Delete(name) })
}

// patterned is a body of n bytes that no reordering or loss leaves
// unchanged.
func patterned(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return string(b)
}

// Every byte of the body reaches the verifier, in order and once, over more
// than one copy buffer; Verify runs once; the sidecar records the verifier's
// name and the store's own sha256; a hit neither resolves nor verifies.
func TestAVerifierIsFedEveryByteInOrder(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(3*copyBuffer + 12345)
	g.ups["up"].serve("/files/pkg-1.0-r0.apk", body)
	v := newFakeVerifier()
	useVerifier(t, "pkg-1.0-r0.apk", v)
	id := rawID("up", "files/pkg/pkg-1.0-r0.apk")
	before := verifierResolves.Load()

	resp, got := g.prime("/verified/up/pkg-1.0-r0.apk", id)
	if resp.StatusCode != 200 || got != body || resp.Header.Get(CacheHeader) != "miss" {
		t.Fatalf("miss: %d, %s, %d bytes", resp.StatusCode, resp.Header.Get(CacheHeader), len(got))
	}
	if fed := v.fed(); fed != body {
		t.Fatalf("the verifier was fed %d bytes that differ from the body's %d", len(fed), len(body))
	}
	if n := v.verifies.Load(); n != 1 {
		t.Errorf("Verify called %d times", n)
	}
	m, err := g.st.Stat(ctx, id)
	if err != nil || m.Verified != "fake" || m.SHA256 != sum(body) || m.Size != int64(len(body)) {
		t.Fatalf("sidecar %+v, %v", m, err)
	}

	resp, got = g.mustGet("/verified/up/pkg-1.0-r0.apk")
	if got != body || resp.Header.Get(CacheHeader) != "hit" {
		t.Fatalf("hit: %s, %d bytes", resp.Header.Get(CacheHeader), len(got))
	}
	if n := verifierResolves.Load() - before; n != 1 {
		t.Errorf("resolved %d times: a hit must never read an index", n)
	}
	if n := v.verifies.Load(); n != 1 {
		t.Errorf("Verify called %d times: a hit verifies nothing", n)
	}
	if ev := g.events.Recent(); len(ev) != 0 {
		t.Errorf("events: %+v", ev)
	}
}

// openReader starts a GET whose body the test reads by hand, as far as it
// chooses.
func openReader(t *testing.T, g *rig, path string) io.Reader {
	t.Helper()
	resp, err := noReuse.Get(g.front.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		t.Fatalf("%s: %d", path, resp.StatusCode)
	}
	return resp.Body
}

// While Verify has not returned, no reader of a body whose length was
// declared is handed its last byte, however many readers there are; once it
// returns nil they all get it, and the end of the body.
func TestAVerifierHoldsTheLastByteFromEveryReader(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(200 << 10)
	half := body[:100<<10]
	release, free := gate(t)
	g.ups["up"].handle("/files/slow.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(body))))
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, body[len(half):])
	})
	v := newFakeVerifier()
	hold, open := gate(t)
	v.hold = hold
	useVerifier(t, "slow.apk", v)
	id := rawID("up", "files/pkg/slow.apk")

	a := openReader(t, g, "/verified/up/slow.apk")
	b := openReader(t, g, "/verified/up/slow.apk")
	eventually(t, "both readers to join the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		f := g.eng.fills[id]
		if f == nil {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refs == 2
	})
	free()
	<-v.entered
	for i, rd := range []io.Reader{a, b} {
		buf := make([]byte, len(body)-1)
		if _, err := io.ReadFull(rd, buf); err != nil || string(buf) != body[:len(body)-1] {
			t.Fatalf("reader %d: all but the last byte: %v", i, err)
		}
	}
	g.eng.mu.Lock()
	f := g.eng.fills[id]
	g.eng.mu.Unlock()
	f.mu.Lock()
	servable, complete, written := f.servable(), f.complete(int64(len(body)-1)), f.written
	f.mu.Unlock()
	if written != int64(len(body)) || servable != written-1 || complete {
		t.Fatalf("while Verify runs: written %d, servable %d, complete %v", written, servable, complete)
	}
	open()
	for i, rd := range []io.Reader{a, b} {
		rest, err := io.ReadAll(rd)
		if err != nil || string(rest) != body[len(body)-1:] {
			t.Fatalf("reader %d: the last byte: %q, %v", i, rest, err)
		}
	}
	eventually(t, "the commit", func() bool { return g.held(id) })
}

// A Verify that fails is a hash mismatch (apk spec §4.4 step 4): the bytes
// are discarded, nothing is stored, the metric counts it, a warn event names
// the key and the verifier's reason, and neither the requester nor a waiter
// that joined its download is handed a body that looks whole: a client that
// cannot tell a truncated body gets a clean 502.
func TestAFailingVerifierIsAHashMismatch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(200 << 10)
	half := body[:100<<10]
	release, free := gate(t)
	// No Content-Length: the HTTP/1.0 waiter is then answered from the store
	// once the fill is over (serveWhenStored), which is where a 502 shows.
	g.ups["up"].handle("/files/bad.apk", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, half)
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, body[len(half):])
	})
	v := newFakeVerifier()
	v.verr = errors.New("fake: the control part does not match the index")
	useVerifier(t, "bad.apk", v)
	id := rawID("up", "files/pkg/bad.apk")

	type answer struct {
		resp *http.Response
		body string
		err  error
	}
	first, waiter := make(chan answer, 1), make(chan answer, 1)
	go func() {
		resp, body, err := g.getOnce("/verified/up/bad.apk")
		first <- answer{resp, body, err}
	}()
	eventually(t, "the fill to start", func() bool { return g.ups["up"].hitsOf("/files/bad.apk") == 1 })
	go func() {
		resp, body, err := g.getHTTP10("/verified/up/bad.apk")
		waiter <- answer{resp, body, err}
	}()
	eventually(t, "the waiter to join the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		f := g.eng.fills[id]
		if f == nil {
			return false
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refs == 2
	})
	free()

	switch a := <-first; {
	case a.err != nil: // a broken transfer
	case a.resp.StatusCode == http.StatusBadGateway && a.body != body:
	default:
		t.Fatalf("requester: status %d, %d bytes", a.resp.StatusCode, len(a.body))
	}
	if a := <-waiter; a.err != nil || a.resp.StatusCode != http.StatusBadGateway || a.body == body {
		t.Fatalf("waiter: %+v", a)
	}
	g.settle()
	if g.held(id) {
		t.Fatal("a file its verifier refused must never enter the cache")
	}
	eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
	ev := g.events.Recent()
	if len(ev) != 1 || ev[0].Level != "warn" ||
		ev[0].Message != "hash mismatch on files/pkg/bad.apk, discarded: fake: the control part does not match the index" {
		t.Errorf("events: %+v", ev)
	}
	var text strings.Builder
	g.reg.WriteText(&text)
	if !strings.Contains(text.String(), `kissmirror_hash_mismatch_total{repo="tools",upstream="up"} 1`) {
		t.Errorf("metrics:\n%s", text.String())
	}
	if n := v.verifies.Load(); n != 1 {
		t.Errorf("Verify called %d times", n)
	}
}

// The error of a fill its verifier refused names the key and the verifier,
// and wraps the verifier's error.
func TestAVerifierMismatchError(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/bad.apk", "sent")
	v := newFakeVerifier()
	v.verr = errors.New("fake: wrong size")
	f, err := g.eng.startFill(rawID("up", "files/pkg/bad.apk"), source{
		client: g.eng.client("tools", g.upstream("up")), url: g.upstream("up").URL + "files/bad.apk", verifier: v,
		meta: store.Meta{Kind: store.KindFile, Name: "pkg"},
	})
	if err != nil || f == nil {
		t.Fatalf("startFill: %v, %v", f, err)
	}
	defer f.release()
	got := f.waitDone(ctx)
	if got == nil || got.Error() != "cache: hash mismatch on files/pkg/bad.apk: the fake verifier refused it: fake: wrong size" ||
		!errors.Is(got, v.verr) {
		t.Errorf("error %v", got)
	}
}

// A verifier whose Write fails has refused the bytes already: the fill stops
// reading, never calls Verify, and ends as a mismatch does.
func TestAVerifierWriteErrorIsAHashMismatch(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(3 * copyBuffer)
	g.ups["up"].serve("/files/long.apk", body)
	v := newFakeVerifier()
	v.failAt = copyBuffer / 2
	useVerifier(t, "long.apk", v)
	id := rawID("up", "files/pkg/long.apk")

	resp, got, err := g.getOnce("/verified/up/long.apk")
	switch {
	case err != nil:
	case resp.StatusCode == http.StatusBadGateway && got != body:
	default:
		t.Fatalf("status %d, %d bytes", resp.StatusCode, len(got))
	}
	eventually(t, "the fill to end", func() bool { return len(g.events.Recent()) > 0 })
	g.settle()
	if g.held(id) {
		t.Fatal("nothing may be stored")
	}
	eventually(t, "tmp/ to be empty", func() bool { return g.tmpIsEmpty() })
	if n := v.verifies.Load(); n != 0 {
		t.Errorf("Verify called %d times after a Write that failed", n)
	}
	if len(v.fed()) >= len(body) {
		t.Error("the fill must stop at the failed Write")
	}
	ev := g.events.Recent()
	if len(ev) != 1 || ev[0].Level != "warn" || ev[0].Message != "hash mismatch on files/pkg/long.apk, discarded: fake: a fourth member" {
		t.Errorf("events: %+v", ev)
	}
	if n := g.eng.m.hashMismatch.Value("tools", "up"); n != 1 {
		t.Errorf("the mismatch is counted: %v", n)
	}
}

// A request that sets Resolve and ResolveVerifier both is a bug of its
// format: it is answered 500, a hit included, and nothing is resolved or
// fetched. OpenFile refuses it with an error.
func TestResolveAndResolveVerifierAtOnce(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/both.apk", "bytes")
	var resolved atomic.Int32
	up := g.upstream("up")
	q := FileRequest{
		Repo: g.repo, Upstream: up, Key: "files/pkg/both.apk", Kind: store.KindFile, Package: "pkg",
		Resolve: func(context.Context) (string, string, error) {
			resolved.Add(1)
			return up.URL + "files/both.apk", "", nil
		},
		ResolveVerifier: func(context.Context) (string, Verifier, error) {
			resolved.Add(1)
			return up.URL + "files/both.apk", newFakeVerifier(), nil
		},
	}
	testRoutes["/both/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) { g.eng.ServeFile(w, r, q) }
	for _, held := range []bool{false, true} {
		if held {
			// Held now: the misuse is refused before the store is read.
			g.prime("/file/up/both.apk", rawID("up", q.Key))
		}
		resp, body := g.mustGet("/both/x")
		if resp.StatusCode != http.StatusInternalServerError || resp.Header.Get(CacheHeader) != "error" ||
			!strings.Contains(body, "Resolve and ResolveVerifier") {
			t.Errorf("held %v: %d %s %q", held, resp.StatusCode, resp.Header.Get(CacheHeader), body)
		}
		obj, _, err := g.eng.OpenFile(ctx, q)
		if err == nil {
			obj.Close()
			t.Errorf("held %v: OpenFile must refuse the request", held)
		} else if !strings.Contains(err.Error(), "Resolve and ResolveVerifier") {
			t.Errorf("held %v: OpenFile: %v", held, err)
		}
	}
	if n := g.ups["up"].hitsOf("/files/both.apk"); n != 1 {
		t.Errorf("the upstream was asked %d times, only by the prime", n)
	}
	if n := resolved.Load(); n != 0 {
		t.Errorf("resolved %d times", n)
	}
}

// A ResolveVerifier that gives no verifier and no error fetches nothing:
// bytes nothing could check are never stored, as with a hash that does not
// read. Its errors map to answers as Resolve's do.
func TestResolveVerifierAnswers(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	g.ups["up"].serve("/files/unchecked.apk", "bytes")
	resp, _ := g.mustGet("/verified/up/unchecked.apk") // no verifier registered
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get(CacheHeader) != "error" {
		t.Errorf("no verifier: %d %s", resp.StatusCode, resp.Header.Get(CacheHeader))
	}
	obj, _, err := g.eng.OpenFile(ctx, verifiedRequest(g, "up", "unchecked.apk"))
	if err == nil {
		obj.Close()
		t.Error("OpenFile with no verifier must fail")
	}
	if n := g.ups["up"].hitsOf("/files/unchecked.apk"); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if g.held(rawID("up", "files/pkg/unchecked.apk")) {
		t.Error("nothing may be stored")
	}

	for _, tc := range []struct {
		err    error
		status int
	}{
		{ErrNotFound, http.StatusNotFound},
		{ErrDenied, http.StatusForbidden},
		{ErrClosed, http.StatusServiceUnavailable},
		{errors.New("the index could not be read"), http.StatusBadGateway},
	} {
		testRoutes["/verr/"] = func(g *rig, w http.ResponseWriter, r *http.Request, rest string) {
			g.eng.ServeFile(w, r, FileRequest{
				Repo: g.repo, Upstream: g.upstream("up"), Key: "files/pkg/x.apk", Kind: store.KindFile, Package: "pkg",
				ResolveVerifier: func(context.Context) (string, Verifier, error) { return "", nil, tc.err },
			})
		}
		if resp, _ := g.mustGet("/verr/x"); resp.StatusCode != tc.status {
			t.Errorf("%v: %d, want %d", tc.err, resp.StatusCode, tc.status)
		}
	}
}

// OpenFile runs the same verified fill: a verifier that passes gives the
// stored object with its name in Verified, one that fails an error that is
// neither ErrNotFound nor ErrUnavailable, counted, with nothing stored.
func TestOpenFileWithAVerifier(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(copyBuffer + 7)
	g.ups["up"].serve("/files/good.apk", body)
	g.ups["up"].serve("/files/bad.apk", body)
	good := newFakeVerifier()
	useVerifier(t, "good.apk", good)
	bad := newFakeVerifier()
	bad.verr = errors.New("fake: bad datahash")
	useVerifier(t, "bad.apk", bad)

	obj, m, err := g.eng.OpenFile(ctx, verifiedRequest(g, "up", "good.apk"))
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, obj); got != body || good.fed() != body {
		t.Fatalf("read %d bytes, the verifier was fed %d, want %d", len(got), len(good.fed()), len(body))
	}
	if m.Verified != "fake" || m.SHA256 != sum(body) {
		t.Errorf("meta %+v", m)
	}

	obj, _, err = g.eng.OpenFile(ctx, verifiedRequest(g, "up", "bad.apk"))
	if err == nil {
		obj.Close()
		t.Fatal("a verifier that fails must fail the open")
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrUnavailable) || !errors.Is(err, bad.verr) ||
		!strings.Contains(err.Error(), "hash mismatch") {
		t.Errorf("err %v", err)
	}
	if g.held(rawID("up", "files/pkg/bad.apk")) {
		t.Error("nothing may be stored")
	}
	if n := g.eng.m.hashMismatch.Value("tools", "up"); n != 1 {
		t.Errorf("the mismatch is counted: %v", n)
	}
}
