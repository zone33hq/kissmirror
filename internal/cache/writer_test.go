package cache

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// readerFromRecorder is a ResponseWriter with a ReadFrom that records the
// source it was handed.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	source io.Reader
}

func (s *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.source = src
	return io.Copy(s.ResponseRecorder, src)
}

func TestCountingWriter(t *testing.T) {
	rec := httptest.NewRecorder()
	cw := &countingWriter{ResponseWriter: rec}
	cw.WriteHeader(http.StatusPartialContent)
	cw.WriteHeader(http.StatusOK) // the first status is the one that was sent
	io.WriteString(cw, "abc")
	io.WriteString(cw, "de")
	cw.Flush()
	if cw.status != http.StatusPartialContent || cw.n != 5 || !rec.Flushed || rec.Body.String() != "abcde" {
		t.Fatalf("status %d, %d bytes, flushed %v, body %q", cw.status, cw.n, rec.Flushed, rec.Body)
	}
	if cw.Unwrap() != http.ResponseWriter(rec) {
		t.Error("Unwrap must give the underlying writer")
	}

	implicit := &countingWriter{ResponseWriter: httptest.NewRecorder()}
	io.WriteString(implicit, "x")
	if implicit.status != http.StatusOK {
		t.Errorf("a body without WriteHeader is a 200, got %d", implicit.status)
	}
}

// ReadFrom must hand the source to the underlying writer untouched: that is
// what keeps sendfile for a cached file. The bytes are counted from what the
// writer reports.
func TestCountingWriterKeepsTheFastPath(t *testing.T) {
	spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	cw := &countingWriter{ResponseWriter: spy}
	// net/http serves a file with io.CopyN, which hands the writer's ReadFrom
	// a LimitedReader around the file.
	src := &io.LimitedReader{R: strings.NewReader("0123456789"), N: 10}
	n, err := cw.ReadFrom(src)
	if err != nil || n != 10 || cw.n != 10 || cw.status != http.StatusOK {
		t.Fatalf("n %d, counted %d, status %d, %v", n, cw.n, cw.status, err)
	}
	if spy.source != io.Reader(src) {
		t.Fatalf("the underlying writer was given a %T, not the source itself", spy.source)
	}

	// A writer without ReadFrom still gets the bytes.
	plain := httptest.NewRecorder()
	cw = &countingWriter{ResponseWriter: struct{ http.ResponseWriter }{plain}}
	if n, err := cw.ReadFrom(strings.NewReader("abc")); err != nil || n != 3 || cw.n != 3 || plain.Body.String() != "abc" {
		t.Fatalf("n %d, counted %d, body %q, %v", n, cw.n, plain.Body, err)
	}
}
