package npm

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
)

// cutWriter accepts limit bytes of body, then fails every write with err:
// a connection that broke partway through a document.
type cutWriter struct {
	header http.Header
	limit  int
	err    error
	n      int
}

func (c *cutWriter) Header() http.Header { return c.header }
func (c *cutWriter) WriteHeader(int)     {}
func (c *cutWriter) Write(p []byte) (int, error) {
	if c.n+len(p) <= c.limit {
		c.n += len(p)
		return len(p), nil
	}
	room := c.limit - c.n
	c.n = c.limit
	return room, c.err
}

// A document whose transfer breaks partway is logged: a client that
// received a cut body leaves no other trace, since the status and the
// Content-Length were sent before the break. A client that went away is
// routine and logged at debug; anything else, such as the kernel refusing
// to buffer (ENOBUFS), is a warning, because it is the mirror's host
// failing its clients (found with the package bench, 2026-09-26).
func TestACutDocumentIsLogged(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		level string
	}{
		{"no buffer space", syscall.ENOBUFS, "WARN"},
		{"client gone", syscall.EPIPE, "DEBUG"},
		{"client reset", syscall.ECONNRESET, "DEBUG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			f := New(format.Deps{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
			h := &repoHandler{f: f, repo: &config.Repo{Name: "npm", Format: config.FormatNPM}}
			body := []byte(`{"name":"left-pad","description":"` + strings.Repeat("x", 4096) + `"}`)
			w := &cutWriter{header: http.Header{}, limit: 1000, err: &netOpError{tc.err}}
			r := httptest.NewRequest(http.MethodGet, "/left-pad", nil)
			out := h.send(w, r, reply{body: body}, "http://mirror.test", "max-age=60", true, cache.Hit, "npmjs")
			if out.Bytes != 1000 {
				t.Errorf("recorded %d bytes, want the 1000 sent", out.Bytes)
			}
			got := logs.String()
			if !strings.Contains(got, "npm: document cut") || !strings.Contains(got, "level="+tc.level) {
				t.Fatalf("log = %q, want a %s line naming the cut document", got, tc.level)
			}
			for _, want := range []string{"repo=npm", "path=/left-pad", "sent=1000", "length=", "err="} {
				if !strings.Contains(got, want) {
					t.Errorf("log = %q, want it to say %s", got, want)
				}
			}
		})
	}
}

// netOpError wraps an errno the way net.OpError does, so that the test
// exercises errors.Is through a wrapper, as the real write error is.
type netOpError struct{ err error }

func (e *netOpError) Error() string { return "write tcp: " + e.err.Error() }
func (e *netOpError) Unwrap() error { return e.err }
