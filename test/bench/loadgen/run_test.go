package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// heldMirror answers the small files whole and holds the large ones open after
// their first chunk: a client that asks for one is still reading when the run's
// duration is up, which is the case the measurement has to get right.
type heldMirror struct {
	chunk  []byte
	size   int64
	closed chan struct{}
}

func (h *heldMirror) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(cacheHeader, "hit")
	if !strings.Contains(r.URL.Path, "large/") {
		w.Header().Set("Content-Length", "16")
		w.WriteHeader(http.StatusOK)
		w.Write(make([]byte, 16))
		return
	}
	w.Header().Set("Content-Length", "1073741824") // never delivered whole
	w.WriteHeader(http.StatusOK)
	w.Write(h.chunk)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	select {
	case <-h.closed:
	case <-r.Context().Done():
	}
}

// TestTheDeadlineCutsTheTransfersAndKeepsTheirBytes: the run's window is the
// duration and nothing else. A transfer still in flight when the duration is up
// is cancelled through the context, the bytes it had read are part of the
// throughput, and it is not an error — waiting for it instead would stretch the
// run into a drain during which fewer and fewer clients are active, and
// bytes/elapsed would then under-report the link.
func TestTheDeadlineCutsTheTransfersAndKeepsTheirBytes(t *testing.T) {
	const chunk = 64 << 10
	h := &heldMirror{chunk: make([]byte, chunk), closed: make(chan struct{})}
	srv := httptest.NewServer(h)
	t.Cleanup(func() { close(h.closed); srv.Close() })

	m := &manifest{V: manifestVersion, Seed: 1,
		Small: classSpec{Count: 1, Size: 16}, Large: classSpec{Count: 1, Size: 1 << 30},
		Files: []seedie{
			{Path: "small/000000.bin", Size: 16, Class: classSmall},
			{Path: "large/0000.bin", Size: 1 << 30, Class: classLarge},
		}}

	const clients = 3
	const duration = 300 * time.Millisecond
	start := time.Now()
	res, err := load(context.Background(), loadOptions{
		Mirror: srv.URL + "/", Manifest: m, Pools: m.byClass(), Clients: clients,
		Duration: duration, Mix: mix{Small: 0, Large: 100}, Seed: 1,
		Timeout: time.Minute, Label: "held", Scrape: false,
	}, testLog{t})
	if err != nil {
		t.Fatal(err)
	}
	large := res.Classes[classLarge]
	if large.Clients != clients {
		t.Errorf("a 0:100 mix put %d of %d clients on the large class", large.Clients, clients)
	}
	if large.Cut != clients {
		t.Errorf("%d transfers were cut at the deadline, want %d (one per client)", large.Cut, clients)
	}
	if res.Total.Errors != 0 {
		t.Errorf("a transfer the deadline cut was counted as an error: %v", res.ErrorSamples)
	}
	if want := int64(clients * chunk); large.Bytes != want {
		t.Errorf("the run counted %d bytes, and %d had been read before the deadline", large.Bytes, want)
	}
	// The window is the duration, not the duration plus a drain.
	if elapsed := time.Since(start); elapsed > duration+5*time.Second {
		t.Errorf("the run took %s for a %s duration: the deadline did not cut what was in flight", elapsed, duration)
	}
	if res.Seconds < duration.Seconds() {
		t.Errorf("the reported window is %.3f s, shorter than the duration %s", res.Seconds, duration)
	}
}

// TestTheProbeSaysWhenTheManifestIsEmpty: load's first request is a probe
// against one file of the manifest, and a manifest with neither a small nor a
// large file has none to probe. `run` refuses that combination before it gets
// here, so this is the last line of defence — and the difference between a
// sentence and an index-out-of-range panic in the middle of a paid run.
func TestTheProbeSaysWhenTheManifestIsEmpty(t *testing.T) {
	m := &manifest{V: manifestVersion, Seed: 1}
	_, err := load(context.Background(), loadOptions{
		Mirror: "http://127.0.0.1:1/", Manifest: m, Pools: m.byClass(), Clients: 1,
		Duration: time.Second, Mix: mix{Small: 90, Large: 10}, Seed: 1,
		Timeout: time.Second, Label: "empty", Scrape: false,
	}, testLog{t})
	if err == nil {
		t.Fatal("load returned no error for a manifest that holds no file at all")
	}
	if want := "loadgen: the manifest holds no small or large file"; !strings.Contains(err.Error(), want) {
		t.Errorf("load said %q, want it to name the empty manifest: %q", err, want)
	}
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Logf("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
