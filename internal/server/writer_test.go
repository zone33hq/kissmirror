package server

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
)

// readerFromRecorder is a ResponseWriter with a ReadFrom that records the
// source it was handed: what the kernel would be given for sendfile.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	source io.Reader
}

func (s *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.source = src
	return io.Copy(s.ResponseRecorder, src)
}

func TestWriterCountsAndKeepsTheFirstStatus(t *testing.T) {
	rec := httptest.NewRecorder()
	w := newWriter(rec, time.Minute, 1<<16, defaultWriteChunk)
	w.WriteHeader(http.StatusPartialContent)
	w.WriteHeader(http.StatusOK) // the first status is the one that was sent
	io.WriteString(w, "abc")
	io.WriteString(w, "de")
	w.Flush()
	if w.status != http.StatusPartialContent || w.n != 5 || rec.Body.String() != "abcde" {
		t.Fatalf("status %d, %d bytes, body %q", w.status, w.n, rec.Body)
	}
	if w.Unwrap() != http.ResponseWriter(rec) {
		t.Error("Unwrap must give the underlying writer")
	}
	implicit := newWriter(httptest.NewRecorder(), time.Minute, 1<<16, defaultWriteChunk)
	io.WriteString(implicit, "x")
	if implicit.status != http.StatusOK {
		t.Errorf("a body without WriteHeader is a 200, got %d", implicit.status)
	}
}

func TestWriterReadFromPassesTheSourceOn(t *testing.T) {
	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := newWriter(spy, time.Minute, 1<<16, defaultWriteChunk)
	src := &io.LimitedReader{R: strings.NewReader("0123456789"), N: 10}
	n, err := w.ReadFrom(src)
	if err != nil || n != 10 || w.n != 10 {
		t.Fatalf("n %d, counted %d, %v", n, w.n, err)
	}
	if spy.source != io.Reader(src) {
		t.Fatalf("the underlying writer was given a %T, not the source itself", spy.source)
	}
	// A writer without ReadFrom still gets the bytes.
	plain := httptest.NewRecorder()
	w = newWriter(struct{ http.ResponseWriter }{plain}, time.Minute, 1<<16, defaultWriteChunk)
	if n, err := w.ReadFrom(strings.NewReader("abc")); err != nil || n != 3 || plain.Body.String() != "abc" {
		t.Fatalf("n %d, body %q, %v", n, plain.Body, err)
	}
}

// The whole point of the wrappers: a cache hit that goes through the server's
// front door still hands the underlying writer the file itself, which is what
// lets net/http use sendfile (spec §6.7, HA design §8).
func TestHitFromTheFrontDoorKeepsSendfile(t *testing.T) {
	g := newRig(t)
	g.serveFile("/dist/big.bin", strings.Repeat("kissmirror", 4096))
	g.prime("/tools/dist/big.bin", "dist/big.bin")

	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	r := httptest.NewRequest(http.MethodGet, "/tools/dist/big.bin", nil)
	g.srv.Handler().ServeHTTP(spy, r)

	if spy.Code != http.StatusOK {
		t.Fatalf("status %d", spy.Code)
	}
	lr, ok := spy.source.(*io.LimitedReader)
	if !ok {
		t.Fatalf("the underlying writer was given a %T, want an *io.LimitedReader around the file", spy.source)
	}
	if _, ok := lr.R.(*os.File); !ok {
		t.Fatalf("the limited reader wraps a %T, want the *os.File of the store", lr.R)
	}
}

// A client that stops reading is dropped about a grace period after its last
// progress, instead of holding a goroutine for ever (ruling 3).
func TestStalledClientIsDropped(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.WriteGrace = 50 * time.Millisecond
		o.WriteRate = 1 << 30 // the size adds nothing worth waiting for
	})
	failed := make(chan error, 1)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 64<<10)
		for range 1024 { // 64 MiB is far more than any socket buffer holds
			if _, err := w.Write(chunk); err != nil {
				failed <- err
				return
			}
		}
		failed <- nil
	})

	// A client that sends its request and never reads the answer.
	conn, err := net.Dial("tcp", g.srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /stubs/stall HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	err = <-failed
	if err == nil {
		t.Fatal("the whole body was written to a client that read nothing")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the write failed with %v, want a write deadline", err)
	}
}

// The same promise on the hit path, which is where it is hardest to keep: a
// hit is served with one ReadFrom over the whole file, so a deadline armed
// once would cover the entire transfer — with the defaults, an hour and a half
// for a 1 GiB file that the client stopped reading after a megabyte. The copy
// is made in chunks with a deadline each, so the client is dropped about one
// chunk's budget after its last progress, not one file's.
func TestStalledClientOnTheHitPathIsDroppedWithinAChunk(t *testing.T) {
	const (
		grace = 100 * time.Millisecond
		rate  = 1 << 20 // bytes per second
		chunk = 256 << 10
		// Sixty-four chunks, and more than a Linux send buffer autotunes to:
		// a 4 MiB body can be swallowed whole by the kernel, and then nothing
		// ever blocks and the coverage assertion below has nothing to see.
		// The pass-through twin above writes 64 MiB for the same reason.
		size = 16 << 20
	)
	g := newRig(t, func(o *rigOptions) {
		o.WriteGrace, o.WriteRate, o.WriteChunk = grace, rate, chunk
	})
	g.serveFile("/big.bin", strings.Repeat("0123456789abcdef", size/16))
	g.prime("/tools/big.bin", "big.bin")
	before := g.requestLines()

	// A client that asks for the file, reads a little and then stops.
	conn, err := net.Dial("tcp", g.srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	if _, err := io.WriteString(conn, "GET /tools/big.bin HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}

	eventually(t, "the stalled request to end", func() bool { return g.requestLines() > before })
	// One chunk's budget is grace + chunk/rate = 350 ms; the whole file's is
	// grace + size/rate = 16.1 s. The bound here is half of the file's, 8.1 s:
	// well above one chunk even on a loaded machine, and far below the one
	// deadline an unchunked copy would have armed.
	wantUnder := grace + size/rate*time.Second/2
	if took := time.Since(start); took > wantUnder {
		t.Fatalf("the stalled client was held for %v; one chunk's budget is %v, the whole file's %v",
			took, grace+chunk*time.Second/rate, grace+size*time.Second/rate)
	}
	// The verdict above is stable, the coverage is not: if the kernel swallows
	// the whole file into the send buffer, nothing ever blocks and the request
	// ends in milliseconds without a deadline firing. What was recorded says
	// which of the two happened, and only a transfer that was really cut short
	// exercises what this test is about.
	if out := g.lastOutcome(); !out.Aborted() && out.Bytes >= size {
		t.Fatalf("the whole file (%d bytes) reached a client that stopped reading: the chunked deadline never fired", out.Bytes)
	}
}

// Chunking must not cost the fast path: every chunk is still an
// *io.LimitedReader around the *os.File, which is what net.TCPConn.ReadFrom
// unwraps into a sendfile.
func TestChunkedReadFromStillHandsOverTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(path, []byte(strings.Repeat("kissmirror", 1000)), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	spy := &sourceRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := newWriter(spy, time.Minute, 1<<20, 1024) // 1 KiB chunks, ten thousand bytes
	n, err := w.ReadFrom(&io.LimitedReader{R: f, N: 10000})
	if err != nil || n != 10000 || w.n != 10000 {
		t.Fatalf("n %d, counted %d, %v", n, w.n, err)
	}
	if spy.body.Len() != 10000 || !strings.HasPrefix(spy.body.String(), "kissmirror") {
		t.Fatalf("the body is %d bytes: %q…", spy.body.Len(), spy.body.String()[:min(20, spy.body.Len())])
	}
	if len(spy.sources) != 10 {
		t.Fatalf("%d chunks, want ten of 1 KiB", len(spy.sources))
	}
	for i, src := range spy.sources {
		lr, ok := src.(*io.LimitedReader)
		if !ok {
			t.Fatalf("chunk %d is a %T, want an *io.LimitedReader", i, src)
		}
		if _, ok := lr.R.(*os.File); !ok {
			t.Fatalf("chunk %d wraps a %T, want the *os.File", i, lr.R)
		}
	}
}

// The pass-through path of the engine (internal/cache/passthrough.go) copies
// the upstream's body into this writer with io.Copy, which reaches ReadFrom
// with a source of unknown length. It must be chunked like a file: a single
// deadline armed on the grace alone would drop a client that is keeping up,
// a grace period into the transfer, because nothing underneath ever re-arms
// it (ruling 3: a client at the rate is never dropped).
func TestReadFromOfAnUnknownLengthIsChunkedToo(t *testing.T) {
	const chunk = 1024
	body := strings.Repeat("kissmirror", 317) // 3170 bytes: three chunks and a tail
	spy := &sourceRecorder{ResponseRecorder: httptest.NewRecorder()}
	w := newWriter(spy, time.Minute, 1<<20, chunk)

	// A plain reader, the shape of an upstream's body: not an *io.LimitedReader.
	n, err := w.ReadFrom(bytes.NewReader([]byte(body)))
	if err != nil || n != int64(len(body)) || w.n != int64(len(body)) {
		t.Fatalf("n %d, counted %d, %v", n, w.n, err)
	}
	if spy.body.String() != body {
		t.Fatalf("the body is %d bytes, want %d", spy.body.Len(), len(body))
	}
	if len(spy.sources) != 4 {
		t.Fatalf("%d copies, want four: three full chunks and the tail", len(spy.sources))
	}
	// One deadline per chunk is the whole point: the client is given a chunk's
	// budget again for every chunk, not once for the entire stream.
	if len(spy.deadlines) != len(spy.sources) {
		t.Fatalf("%d deadlines for %d chunks", len(spy.deadlines), len(spy.sources))
	}
}

// A source that ends before the length it promised is a body the client will
// not get whole. Reporting it is what makes the request log say so, instead
// of recording a cut transfer as a clean 200.
func TestAShortChunkIsAnUnexpectedEOF(t *testing.T) {
	body := strings.Repeat("x", 1500)
	for _, tc := range []struct {
		name           string
		chunk, promise int64
	}{
		{"chunked", 1024, 10000}, // more than one chunk: the loop
		{"in one", 4096, 2000},   // one chunk, delegated whole
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy := &sourceRecorder{ResponseRecorder: httptest.NewRecorder()}
			w := newWriter(spy, time.Minute, 1<<20, tc.chunk)
			n, err := w.ReadFrom(&io.LimitedReader{R: strings.NewReader(body), N: tc.promise})
			if !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("err %v, want io.ErrUnexpectedEOF", err)
			}
			if n != int64(len(body)) || w.n != int64(len(body)) {
				t.Fatalf("n %d, counted %d, want %d", n, w.n, len(body))
			}
		})
	}
}

// A stalled client on the pass-through path — the one that carries the
// objects too large to cache — is dropped within a chunk's budget, like one
// on the hit path. A Range on an object that is not cached is a pass-through
// (internal/cache/file.go, mustPassThrough).
func TestStalledClientOnAPassthroughIsDroppedWithinAChunk(t *testing.T) {
	const (
		grace = 100 * time.Millisecond
		rate  = 4 << 20 // bytes per second
		chunk = 1 << 20
		size  = 16 << 20 // far more than a socket buffer holds
	)
	g := newRig(t, func(o *rigOptions) {
		o.WriteGrace, o.WriteRate, o.WriteChunk = grace, rate, chunk
	})
	g.serveFile("/huge.bin", strings.Repeat("0123456789abcdef", size/16))
	before := g.requestLines()

	conn, err := net.Dial("tcp", g.srv.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	// The Range makes this a pass-through: nothing is cached, and the body is
	// relayed from the upstream instead of being stored.
	if _, err := io.WriteString(conn, "GET /tools/huge.bin HTTP/1.1\r\nHost: x\r\nRange: bytes=0-\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}

	eventually(t, "the stalled pass-through to end", func() bool { return g.requestLines() > before })
	// A chunk's budget is grace + chunk/rate = 350 ms; the bound is a quarter
	// of the whole body's 4.1 s.
	if took, wantUnder := time.Since(start), grace+size/rate*time.Second/4; took > wantUnder {
		t.Fatalf("the stalled client was held for %v, want less than %v (one chunk's budget is %v)",
			took, wantUnder, grace+chunk*time.Second/rate)
	}
	out := g.lastOutcome()
	if out.Result != cache.Passthrough {
		t.Fatalf("result %q, want a pass-through", out.Result)
	}
	if !out.Aborted() && out.Bytes >= size {
		t.Fatalf("the whole body (%d bytes) reached a client that stopped reading", out.Bytes)
	}
}

// sourceRecorder records every source its ReadFrom was handed, and every
// deadline the writer armed: SetWriteDeadline is what http.ResponseController
// finds on it, where a bare recorder supports none.
type sourceRecorder struct {
	*httptest.ResponseRecorder
	sources   []io.Reader
	deadlines []time.Time
	body      strings.Builder
}

func (s *sourceRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.sources = append(s.sources, src)
	return io.Copy(&s.body, src)
}

func (s *sourceRecorder) SetWriteDeadline(t time.Time) error {
	s.deadlines = append(s.deadlines, t)
	return nil
}
