package workers

import (
	"errors"
	"testing"
	"time"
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
