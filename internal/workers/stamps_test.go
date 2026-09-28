package workers

import (
	"errors"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

func TestFlushStampsWritesTheAccessTimesAndHits(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	w := g.start()

	served := base.Add(30 * time.Minute)
	g.eng.Stamps().Record(id, served)
	g.eng.Stamps().Record(id, served.Add(time.Minute))
	if err := w.FlushStamps(); err != nil {
		t.Fatal(err)
	}
	row, ok := g.row(id)
	if !ok {
		t.Fatal("the row is gone")
	}
	if row.Hits != 2 {
		t.Errorf("hits = %d, want 2", row.Hits)
	}
	if want := served.Add(time.Minute).Truncate(time.Second); !row.LastAccess.Equal(want) {
		t.Errorf("last access = %s, want %s", row.LastAccess, want)
	}
}

func TestFlushStampsWithNothingToDoWritesNothing(t *testing.T) {
	g := newRig(t)
	w := g.start()
	g.ix.setApplyErr(errors.New("no write must happen"))
	if err := w.FlushStamps(); err != nil {
		t.Fatalf("an empty batch must not reach the index: %v", err)
	}
}

func TestAFailedStampsBatchIsRecordedAgain(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	w := g.start()

	broken := errors.New("the index is having a bad day")
	g.ix.setApplyErr(broken)
	g.eng.Stamps().Record(id, base)
	g.eng.Stamps().Record(id, base)
	if err := w.FlushStamps(); !errors.Is(err, broken) {
		t.Fatalf("FlushStamps = %v, want the index's error", err)
	}
	if row, _ := g.row(id); row.Hits != 0 {
		t.Fatalf("hits = %d, want 0: nothing was written", row.Hits)
	}

	// The stamps of the failed batch are back in the engine's batch, where
	// the hits recorded since are added to them.
	g.eng.Stamps().Record(id, base.Add(time.Minute))
	g.ix.setApplyErr(nil)
	if err := w.FlushStamps(); err != nil {
		t.Fatal(err)
	}
	row, _ := g.row(id)
	if row.Hits != 3 {
		t.Errorf("hits = %d, want 3: two from the failed batch and one from after it", row.Hits)
	}
	if want := base.Add(time.Minute); !row.LastAccess.Equal(want) {
		t.Errorf("last access = %s, want %s", row.LastAccess, want)
	}
}

func TestCloseFlushesTheStampsOneLastTime(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	w := g.start()

	g.eng.Stamps().Record(id, base)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if row, _ := g.row(id); row.Hits != 1 {
		t.Errorf("hits = %d, want 1: Close flushes what was batched", row.Hits)
	}
}

// Two flushes never run at once (Plan S final review M1): the loop's and
// that of a retention or cleanup pass. A second Drain while the first
// batch is being written would replace the batch Peek reads, and the first
// flush's Applied then clear the second's: for a moment a stamp would be
// neither in the engine nor in the index, and the blob collection would
// take a layer a client was just told is there for unused (Plan S ruling
// S87).
func TestFlushesOfTheStampsDoNotOverlap(t *testing.T) {
	g := newRig(t)
	first := g.put("tools", "up", "a.txt", 16)
	second := g.put("tools", "up", "b.txt", 16)
	g.index(base.Add(-time.Hour))
	w := g.start()

	entered, release := make(chan struct{}), make(chan struct{})
	g.ix.mu.Lock()
	g.ix.applyEntered, g.ix.applyRelease = entered, release
	g.ix.mu.Unlock()
	g.eng.Stamps().Record(first, base)
	done := make(chan error, 2)
	go func() { done <- w.FlushStamps() }()
	<-entered // the first batch is being written
	g.eng.Stamps().Record(second, base)
	go func() { done <- w.FlushStamps() }()
	time.Sleep(100 * time.Millisecond) // the second flush has had its chance to drain
	if at := g.eng.Stamps().Peek(first); !at.Equal(base) {
		t.Errorf("the stamp being written is out of sight: Peek = %s", at)
	}
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []store.ID{first, second} {
		if row, _ := g.row(id); !row.LastAccess.Equal(base) {
			t.Errorf("%s: last access %s", id.Key, row.LastAccess)
		}
	}
}
