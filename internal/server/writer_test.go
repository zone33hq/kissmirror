package server

import (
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
		size  = 4 << 20 // sixteen chunks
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

	// One chunk's budget is grace + chunk/rate = 350 ms; the whole file's
	// would be grace + size/rate = 4.1 s. Anything under a second can only be
	// the chunked deadline.
	wantUnder := grace + size/rate*time.Second/2
	deadline := time.Now().Add(20 * time.Second)
	for g.requestLines() == before {
		if time.Now().After(deadline) {
			t.Fatal("the stalled request never ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if took := time.Since(start); took > wantUnder {
		t.Fatalf("the stalled client was held for %v; one chunk's budget is %v, the whole file's %v",
			took, grace+chunk*time.Second/rate, grace+size*time.Second/rate)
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

// sourceRecorder records every source its ReadFrom was handed.
type sourceRecorder struct {
	*httptest.ResponseRecorder
	sources []io.Reader
	body    strings.Builder
}

func (s *sourceRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.sources = append(s.sources, src)
	return io.Copy(&s.body, src)
}
