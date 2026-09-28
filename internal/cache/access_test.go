package cache

import (
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Record and Restore share one merge rule: hits add up and the later access
// time wins, whichever of the two put the entry there.
func TestStampsMergeHitsAndKeepTheLatestAccess(t *testing.T) {
	at := time.Date(2026, 9, 18, 11, 30, 0, 0, time.UTC)
	id := store.ID{Repo: "tools", Upstream: "up", Key: "a.txt"}
	s := newStamps()

	s.Record(id, at)
	s.Record(id, at.Add(-time.Hour)) // an older stamp never moves the time back
	s.Record(id, at.Add(time.Minute))
	// What a failed flush puts back: the batch of an earlier drain, merged
	// with everything recorded since.
	s.Restore([]index.Access{{Repo: id.Repo, Upstream: id.Upstream, Key: id.Key,
		At: at.Add(2 * time.Minute), Hits: 4}})

	batch := s.Drain()
	if len(batch) != 1 {
		t.Fatalf("the batch holds one entry per object: %+v", batch)
	}
	if got := batch[0]; got.Hits != 7 || !got.At.Equal(at.Add(2*time.Minute)) {
		t.Fatalf("%+v: three hits plus the four put back, at the latest access", got)
	}
	if rest := s.Drain(); len(rest) != 0 {
		t.Fatalf("a drain empties the batch: %+v", rest)
	}
}

// Peek sees a drained batch until the worker says it is in the index, or
// puts it back (Plan S ruling S87): the blob collection never finds a
// stamp in neither place.
func TestPeekSeesADrainedBatchUntilApplied(t *testing.T) {
	at := time.Date(2026, 9, 18, 11, 30, 0, 0, time.UTC)
	id := store.ID{Repo: "tools", Upstream: "_hosted", Key: "blobs/sha256/ab"}
	s := newStamps()
	s.Record(id, at)
	batch := s.Drain()
	if got := s.Peek(id); !got.Equal(at) {
		t.Fatalf("drained, not applied: %v", got)
	}
	s.Record(id, at.Add(time.Minute))
	if got := s.Peek(id); !got.Equal(at.Add(time.Minute)) {
		t.Fatalf("a newer stamp: %v", got)
	}
	s.Drain()
	s.Applied()
	if got := s.Peek(id); !got.IsZero() {
		t.Fatalf("applied: %v", got)
	}
	s.Restore(batch)
	if got := s.Peek(id); !got.Equal(at) {
		t.Fatalf("put back: %v", got)
	}
}
