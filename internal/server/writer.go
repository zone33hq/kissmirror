package server

import (
	"io"
	"net/http"
	"time"
)

// The rolling write deadline of Plan C ruling 3. Before every write the
// connection is given `grace` plus the time the bytes need at `rate`: a
// client that keeps up is never dropped, and one that stopped reading is
// dropped about a minute after its last progress, instead of holding a
// goroutine, a file descriptor and a download slot for ever.
const (
	defaultWriteGrace = 60 * time.Second
	defaultWriteRate  = 64 << 10 // bytes per second
	maxWriteDeadline  = 24 * time.Hour

	// defaultWriteChunk is how much of a file is covered by one deadline. A hit is
	// served with a single ReadFrom over the whole file, so a deadline armed
	// once would be grace + size/rate for the entire transfer: 4.6 hours for a
	// 1 GiB file, during which a client that stopped reading after the first
	// megabyte still holds a goroutine, a descriptor and the connection. The
	// copy is therefore made in chunks, each with its own deadline, which
	// brings the promise of ruling 3 — "dropped about a minute after its last
	// progress" — back to the hit path: a chunk is 8 MiB, so the budget is a
	// minute plus about two more, and a client keeping up at the rate never
	// sees it. net.TCPConn.ReadFrom unwraps an *io.LimitedReader around an
	// *os.File, so each chunk is still one sendfile.
	defaultWriteChunk = 8 << 20
)

// writer is the front door's ResponseWriter: it records the status and the
// body bytes that the request log and the tallies report, and it moves the
// connection's write deadline forward before every write.
//
// It hands every byte to the underlying writer as it was given: ReadFrom
// passes the source through, so a cached file still goes out through
// sendfile (spec §6.7, HA design §8). Bytes are counted from what the writer
// reports, never by wrapping the file in a counting reader.
type writer struct {
	http.ResponseWriter
	rc     *http.ResponseController
	grace  time.Duration
	rate   int64
	chunk  int64
	status int
	n      int64
}

func newWriter(w http.ResponseWriter, grace time.Duration, rate, chunk int64) *writer {
	if chunk <= 0 {
		// A chunk of zero would make the copy loop below spin without ever
		// moving a byte. New resolves it too; the clamp belongs here as well,
		// so that no caller of this constructor can build that writer.
		chunk = defaultWriteChunk
	}
	return &writer{ResponseWriter: w, rc: http.NewResponseController(w), grace: grace, rate: rate, chunk: chunk}
}

// deadline gives the connection enough time to send size bytes at rate. A
// size that is not known yet (a header, a chunk of an unknown body) gets the
// grace alone, which is renewed by the next write.
func (w *writer) deadline(size int64) {
	d := w.grace
	if size > 0 && w.rate > 0 {
		d += time.Duration(float64(size) / float64(w.rate) * float64(time.Second))
	}
	if d <= 0 || d > maxWriteDeadline {
		d = maxWriteDeadline // an overflow must never shorten a deadline
	}
	// A ResponseWriter that has no deadline to set says so; nothing here
	// depends on it, and a test recorder is one of them.
	_ = w.rc.SetWriteDeadline(time.Now().Add(d))
}

func (w *writer) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.deadline(0)
	w.ResponseWriter.WriteHeader(status)
}

func (w *writer) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.deadline(int64(len(p)))
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	return n, err
}

// ReadFrom keeps the fast path. net/http serves a file with io.CopyN, which
// hands this an *io.LimitedReader around the *os.File: its N is what is about
// to be written, and the reader itself is passed on untouched.
//
// A file larger than writeChunk is copied in chunks, each wrapped in a
// LimitedReader of its own so that the deadline is armed again before every
// one of them; the source is the same reader throughout, so the copy is
// continuous and no byte is read twice. A source whose length is not known
// is chunked the same way, for the same reason: see readFromUnknown.
func (w *writer) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	lr, ok := src.(*io.LimitedReader)
	if !ok {
		return w.readFromUnknown(src)
	}
	if lr.N <= w.chunk {
		want := lr.N
		w.deadline(want)
		n, err := w.readFrom(src)
		w.n += n
		if err == nil && n < want {
			return n, io.ErrUnexpectedEOF
		}
		return n, err
	}
	var total int64
	for lr.N > 0 {
		part := &io.LimitedReader{R: lr.R, N: min(lr.N, w.chunk)}
		want := part.N
		w.deadline(want)
		n, err := w.readFrom(part)
		total += n
		w.n += n
		lr.N -= n
		if err != nil {
			return total, err
		}
		if n < want {
			// The source ended before the length it promised: the client is
			// getting a cut body. io.CopyN, which net/http serves a file with,
			// turns this into io.EOF and http.ServeContent then discards it,
			// so a silent (total, nil) is recorded as a clean 200 for a
			// transfer that was cut. Naming it is what makes the request log
			// say what the client actually got; net/http's own Content-Length
			// accounting drops the connection either way.
			return total, io.ErrUnexpectedEOF
		}
	}
	return total, nil
}

// readFromUnknown copies a source whose length is not known — the pass-through
// path, where cache.countingWriter hands this the upstream's body — one chunk
// at a time.
//
// Arming the grace once and handing the whole stream to the writer underneath
// would drop a client that is keeping up perfectly, a grace period into any
// transfer longer than that: nothing below re-arms the deadline, because
// net/http's own ReadFrom copies straight to the connection and never comes
// back through Write. Chunking costs nothing here — sendfile applies to a
// file, not to an upstream's body — and it brings this path back to the
// promise of ruling 3: dropped about a chunk's budget after the last
// progress, never while making any.
func (w *writer) readFromUnknown(src io.Reader) (int64, error) {
	var total int64
	for {
		w.deadline(w.chunk)
		n, err := w.readFrom(&io.LimitedReader{R: src, N: w.chunk})
		total += n
		w.n += n
		if err != nil {
			return total, err
		}
		if n < w.chunk {
			// The source is exhausted: an unknown length promised nothing, so
			// this is the end of the body and not a short one.
			return total, nil
		}
	}
}

// readFrom hands the source to the writer underneath, unchanged.
func (w *writer) readFrom(src io.Reader) (int64, error) {
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	// struct{io.Writer} hides this ReadFrom from io.Copy, which would
	// otherwise call it back.
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
}

func (w *writer) Flush() {
	if w.status == 0 {
		// A flush commits the header, body or no body: from here on the
		// answer is on its way, and a panic after it must break the transfer
		// rather than write a 500 behind a header the client already has
		// (middleware.go, recoverer).
		w.status = http.StatusOK
	}
	_ = w.rc.Flush()
}

// Unwrap lets http.ResponseController, in this package and in the engine,
// reach the connection underneath.
func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// wrote says that the header is already gone, which is what the recoverer
// asks before deciding whether it can still send a 500. The admin listener's
// own writer answers the same question.
func (w *writer) wrote() bool { return w.status != 0 }
