package cache

import (
	"io"
	"net/http"
)

// countingWriter records the status and the number of body bytes of a
// response. It implements io.ReaderFrom by handing the source to the
// underlying writer untouched, so that a cached file still reaches sendfile
// (spec §6.7): bytes are counted from what the writer reports, never by
// wrapping the file in a counting reader.
type countingWriter struct {
	http.ResponseWriter
	status int
	n      int64
	// err is the first failure the underlying writer reported. http.ServeContent
	// returns nothing, so this is the only way to know that a body did not
	// reach the client whole.
	err error
}

func (w *countingWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *countingWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	w.fail(err)
	return n, err
}

// ReadFrom keeps the fast path: the underlying writer sees the very reader
// it was given (an *os.File behind an *io.LimitedReader for a cached
// object) and can use sendfile.
func (w *countingWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	var n int64
	var err error
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(struct{ io.Writer }{w.ResponseWriter}, src)
	}
	w.n += n
	w.fail(err)
	return n, err
}

// fail remembers the first write that did not go through.
func (w *countingWriter) fail(err error) {
	if err != nil && w.err == nil {
		w.err = err
	}
}

func (w *countingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
