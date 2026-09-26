package cache

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

// Settle waits for a download in progress, until it committed, and starts
// nothing when there is none; a caller that leaves stops waiting.
func TestSettleWaitsForAFillInProgress(t *testing.T) {
	g := newRig(t, upstreamSpec{name: "up"})
	body := patterned(200 << 10)
	release, free := gate(t)
	g.ups["up"].handle("/files/slow.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", formatInt(int64(len(body))))
		io.WriteString(w, body[:100<<10])
		w.(http.Flusher).Flush()
		<-release
		io.WriteString(w, body[100<<10:])
	})
	useVerifier(t, "slow.apk", newFakeVerifier())
	id := rawID("up", "files/pkg/slow.apk")

	if waited, err := g.eng.Settle(ctx, id); waited || err != nil {
		t.Fatalf("with no download: %v, %v", waited, err)
	}
	rd := openReader(t, g, "/verified/up/slow.apk")
	eventually(t, "the fill", func() bool {
		g.eng.mu.Lock()
		defer g.eng.mu.Unlock()
		return g.eng.fills[id] != nil
	})

	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if waited, err := g.eng.Settle(short, id); waited || err == nil {
		t.Fatalf("a caller that leaves: %v, %v", waited, err)
	}

	done := make(chan bool, 1)
	go func() {
		waited, _ := g.eng.Settle(ctx, id)
		done <- waited
	}()
	select {
	case <-done:
		t.Fatal("Settle returned while the download was still going")
	case <-time.After(50 * time.Millisecond):
	}
	free()
	if _, err := io.ReadAll(rd); err != nil {
		t.Fatal(err)
	}
	if !<-done {
		t.Fatal("Settle did not report the download it waited for")
	}
	if !g.held(id) {
		t.Fatal("Settle returned before the commit")
	}
	if waited, err := g.eng.Settle(ctx, id); waited || err != nil {
		t.Fatalf("after the download: %v, %v", waited, err)
	}
}
