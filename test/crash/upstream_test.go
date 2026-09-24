//go:build crash

package crash

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The upstream of the crash suite is the offline e2e fixture (its raw tree:
// an example tarball, a multi-megabyte blob and a text file, all of known
// size) with one addition: a family of large bodies under slow/ that stop
// after their first chunk and stay open until the test lets them go.
//
// That is what a `kill -9` "during fills" needs. Timing a kill against a fast
// body would be a race dressed up as a test; here every client is known to be
// mid-download, because the upstream itself says so — it signals once it has
// flushed the first chunk and then blocks. No sleep synchronises anything.
type upstream struct {
	*fixture.Upstream
	srv *httptest.Server

	slowSize int64

	mu      sync.Mutex
	started map[string]chan struct{} // per path, closed once the first chunk is out
	release chan struct{}            // closed to let the held bodies finish
	fast    bool                     // after the restart: no holding, full bodies

	// The mutable file is what a revalidation finds changed: its bytes are
	// whatever the test last set, and one fill of it can be held open the way
	// the slow paths are, so that a kill lands in the middle of a replace.
	mutable     []byte
	mutableHold chan struct{}
	mutableAt   chan struct{}
}

// mutablePath is the key whose content the test changes under the mirror.
const mutablePath = "mutable/000.bin"

// slowPath is the key of the nth held body, under the repo and under the
// upstream's raw tree alike.
func slowPath(n int) string { return fmt.Sprintf("slow/%03d.bin", n) }

func startUpstream(t *testing.T, slowSize int64, paths int) *upstream {
	t.Helper()
	u := &upstream{
		Upstream: fixture.New(fixture.Options{Raw: true, LargeMiB: 8}),
		slowSize: slowSize,
		started:  map[string]chan struct{}{},
		release:  make(chan struct{}),
	}
	for i := range paths {
		u.started[slowPath(i)] = make(chan struct{})
	}
	mux := http.NewServeMux()
	mux.Handle("/raw/slow/", http.HandlerFunc(u.serveSlow))
	mux.Handle("/raw/"+mutablePath, http.HandlerFunc(u.serveMutable))
	mux.Handle("/", u.Upstream.Handler())
	u.srv = httptest.NewServer(mux)
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) url() string { return u.srv.URL + "/raw/" }

// started returns the channel that closes when that path's body has begun.
func (u *upstream) begun(path string) chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.started[path]
}

// goFast lets every held body finish and serves whole bodies from then on,
// which is what the restarted instance needs to fill the objects properly.
func (u *upstream) goFast() {
	u.mu.Lock()
	if !u.fast {
		u.fast = true
		close(u.release)
	}
	u.mu.Unlock()
}

// body is the deterministic content of a slow path: the same bytes whatever
// the mode, so that what the mirror stored after the restart can be compared
// with what the upstream holds.
func (u *upstream) body(path string) []byte {
	out := make([]byte, u.slowSize)
	seed := byte(len(path))
	for i := range out {
		out[i] = byte(i%251) ^ seed
	}
	return out
}

// setMutable changes what the mutable path answers from now on: the upstream
// file a revalidation will find different. It answers no conditional request,
// so a revalidation is always a 200 with a body — a replace, which is the
// window spec §4.5 protects with the stamp.
func (u *upstream) setMutable(b []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.mutable = b
}

func (u *upstream) mutableBytes() []byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.mutable
}

// holdMutable arms one held answer and returns the channel that closes once
// its first chunk is out: at that point a fill is certainly in flight, with
// bytes in tmp/ and the old pair still whole on disk. No sleep is involved —
// the upstream itself says when the test may kill.
func (u *upstream) holdMutable() <-chan struct{} {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.mutableHold = make(chan struct{})
	u.mutableAt = make(chan struct{})
	return u.mutableAt
}

// releaseMutable lets a held answer finish and stops holding new ones.
func (u *upstream) releaseMutable() {
	u.mu.Lock()
	hold := u.mutableHold
	u.mutableHold, u.mutableAt = nil, nil
	u.mu.Unlock()
	if hold != nil {
		close(hold)
	}
}

func (u *upstream) serveMutable(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	body, hold, at := u.mutable, u.mutableHold, u.mutableAt
	u.mutableAt = nil // only the first held answer signals; a second is not held
	if at == nil {
		hold = nil
	}
	u.mu.Unlock()
	if body == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if hold == nil || len(body) <= firstChunk {
		w.Write(body)
		return
	}
	w.Write(body[:firstChunk])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	close(at)
	select {
	case <-hold:
		w.Write(body[firstChunk:])
	case <-r.Context().Done():
	}
}

const firstChunk = 64 << 10

func (u *upstream) serveSlow(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Path[len("/raw/"):]
	u.mu.Lock()
	ch, known := u.started[key]
	fast := u.fast
	u.mu.Unlock()
	if !known {
		http.NotFound(w, r)
		return
	}
	body := u.body(key)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if fast {
		w.Write(body)
		return
	}
	// One chunk, flushed, then the body hangs: every reader is now certainly
	// mid-download, with bytes in the mirror's tmp/ and nothing committed.
	w.Write(body[:firstChunk])
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	u.mu.Lock()
	select {
	case <-ch:
	default:
		close(ch)
	}
	u.mu.Unlock()
	select {
	case <-u.release:
		w.Write(body[firstChunk:])
	case <-r.Context().Done():
	}
}
