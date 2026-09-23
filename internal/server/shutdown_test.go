package server

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// Shutdown of spec §11.1: /_health answers 503 for the drain while requests
// are still served, so that a load balancer takes this node out; then the
// listener closes and the requests in flight finish. A second signal — here a
// cancelled context — skips the drain.
func TestShutdownDrainsThenStops(t *testing.T) {
	g := newRig(t)
	g.serveFile("/a.txt", "still served")

	// One request that is in flight when the shutdown begins.
	release := make(chan struct{})
	inFlight := make(chan struct{})
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
		io.WriteString(w, "finished\n")
	})
	slow := make(chan string, 1)
	go func() {
		_, body := g.get("/stubs/slow")
		slow <- body
	}()
	<-inFlight

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	// A drain long enough that nothing below can race it; the cancel below is
	// what ends it.
	go func() { done <- g.srv.Shutdown(ctx, time.Minute, 5*time.Second) }()

	eventually(t, "the drain to begin", g.srv.Draining)
	if resp, body := g.get("/_health"); resp.StatusCode != http.StatusServiceUnavailable || body != "draining\n" {
		t.Fatalf("during the drain: status %d, body %q", resp.StatusCode, body)
	}
	// Requests are still served during the drain: that is the whole point.
	if resp, body := g.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "still served" {
		t.Fatalf("during the drain: status %d, body %q", resp.StatusCode, body)
	}

	cancel() // the second signal
	// A negative assertion: the shutdown must NOT return while a request is in
	// flight. There is nothing to wait for — the property is that nothing
	// happens — so this is the one place a duration stands in for a condition.
	// 50 ms is far longer than the shutdown would take if it were wrong, and
	// the test fails on the fast side, not the slow one: a loaded machine
	// makes it more patient, never flaky.
	select {
	case err := <-done:
		t.Fatalf("the shutdown ended before the request in flight did: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if body := <-slow; body != "finished\n" {
		t.Errorf("the request in flight did not finish: %q", body)
	}
	if err := <-done; err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	// Nothing is accepted any more.
	if _, _, err := g.try(http.MethodGet, "/_health"); err == nil {
		t.Error("the listener is still accepting after the shutdown")
	}
	if err := <-g.served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
	g.served <- nil // the rig's cleanup waits on it too
}

// A drain that is not interrupted simply elapses.
func TestShutdownWithoutASecondSignal(t *testing.T) {
	g := newRig(t)
	if err := g.srv.Shutdown(context.Background(), time.Millisecond, 5*time.Second); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if !g.srv.Draining() {
		t.Error("the server must stay marked as draining")
	}
	if err := <-g.served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
	g.served <- nil
}

// A request that outlasts the grace period is dropped, so that the process
// can exit and give the data directory's lock back.
func TestShutdownGraceIsBounded(t *testing.T) {
	g := newRig(t)
	release := make(chan struct{})
	defer close(release)
	inFlight := make(chan struct{})
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		close(inFlight)
		<-release
	})
	go g.try(http.MethodGet, "/stubs/forever")
	<-inFlight

	err := g.srv.Shutdown(context.Background(), 0, 20*time.Millisecond)
	if err == nil {
		t.Fatal("a request that outlasts the grace period must be reported")
	}
	if err := <-g.served; err != nil {
		t.Errorf("Serve returned %v", err)
	}
	g.served <- nil
}
