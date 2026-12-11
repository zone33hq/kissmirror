package cache

import (
	"context"
	"testing"
	"time"
)

// Work a request leaves running belongs to the engine: it runs on the
// engine's context, Close cancels it and waits for it, and none starts once
// the engine is closed.
func TestBackgroundWorkEndsWithTheEngine(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	started, ended := make(chan struct{}), make(chan struct{})
	if !g.eng.Go(func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		time.Sleep(10 * time.Millisecond) // Close must still be waiting
		close(ended)
	}) {
		t.Fatal("an open engine refused background work")
	}
	<-started
	g.eng.Close()
	select {
	case <-ended:
	default:
		t.Fatal("Close returned before the background work ended")
	}
	if g.eng.Go(func(context.Context) { t.Error("ran after Close") }) {
		t.Error("a closed engine took background work")
	}
}
