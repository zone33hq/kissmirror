package workers

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
)

func TestFlushStatsWritesTheDeltaIntoTheHourOfTheFlush(t *testing.T) {
	g := newRig(t)
	w := g.start()

	// base is 11:30, so the first flush lands in the hour of 11:00 and the
	// second, after the clock has crossed noon, in the hour of 12:00.
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 3, Hits: 2, BytesFromCache: 100})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	firstHour := index.HourOf(base)

	g.clock.advance(31 * time.Minute)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 1, Misses: 1, BytesFromUpstream: 50})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	secondHour := index.HourOf(g.clock.Now())
	if firstHour == secondHour {
		t.Fatal("the test did not cross an hour boundary")
	}

	hourly, err := g.ix.HourlyStats("tools", firstHour, secondHour)
	if err != nil {
		t.Fatal(err)
	}
	if c := hourly[firstHour]; c.ClientRequests != 3 || c.Hits != 2 || c.BytesFromCache != 100 {
		t.Errorf("the first hour holds %+v", c)
	}
	// The second row holds only what was counted since the first flush: the
	// tallies grow for ever, the rows hold periods.
	if c := hourly[secondHour]; c.ClientRequests != 1 || c.Misses != 1 || c.Hits != 0 || c.BytesFromUpstream != 50 {
		t.Errorf("the second hour holds %+v", c)
	}
	totals, err := g.ix.Totals("tools")
	if err != nil {
		t.Fatal(err)
	}
	if totals.ClientRequests != 4 || totals.Hits != 2 || totals.Misses != 1 {
		t.Errorf("the all-time row holds %+v", totals)
	}
}

func TestFlushStatsWithoutTrafficWritesNothing(t *testing.T) {
	g := newRig(t)
	w := g.start()
	g.ix.setAddStatsErr(errors.New("no write must happen"))
	if err := w.FlushStats(); err != nil {
		t.Fatalf("an empty delta must not reach the index: %v", err)
	}
	g.ix.setAddStatsErr(nil)

	g.tallies.Add("tools", metrics.Counts{ClientRequests: 1})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	g.ix.setAddStatsErr(errors.New("no write must happen"))
	if err := w.FlushStats(); err != nil {
		t.Fatalf("a second flush with nothing new must not reach the index: %v", err)
	}
}

func TestAFailedStatsFlushKeepsTheDeltaForTheNextOne(t *testing.T) {
	g := newRig(t)
	w := g.start()

	broken := errors.New("the index is having a bad day")
	g.ix.setAddStatsErr(broken)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 5})
	if err := w.FlushStats(); !errors.Is(err, broken) {
		t.Fatalf("FlushStats = %v, want the index's error", err)
	}
	g.ix.setAddStatsErr(nil)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 2})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	totals, _ := g.ix.Totals("tools")
	if totals.ClientRequests != 7 {
		t.Errorf("client requests = %d, want 7: the failed period is written by the next flush", totals.ClientRequests)
	}
}

func TestPruneStatsKeepsNinetyDaysAndTheAllTimeRow(t *testing.T) {
	g := newRig(t)
	w := g.start()

	old := index.HourOf(base.Add(-100 * 24 * time.Hour))
	recent := index.HourOf(base.Add(-time.Hour))
	for _, hour := range []int64{old, recent} {
		if err := g.ix.AddStats(hour, map[string]index.Counters{"tools": {ClientRequests: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.PruneStats(); err != nil {
		t.Fatal(err)
	}
	hourly, err := g.ix.HourlyStats("tools", old, recent)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := hourly[old]; ok {
		t.Error("a row older than ninety days survived the prune")
	}
	if _, ok := hourly[recent]; !ok {
		t.Error("a row of the last hour was pruned")
	}
	if totals, _ := g.ix.Totals("tools"); totals.ClientRequests != 2 {
		t.Errorf("the all-time row holds %+v: the prune must not touch it", totals)
	}
}

// absentIndex is an index that is open for reading but has nowhere to write
// the two figures that exist nowhere else, which is what index.Late answers
// between a failed open at start and the open that succeeds.
type absentIndex struct {
	Index
	mu     sync.Mutex
	absent bool
}

func (a *absentIndex) setAbsent(v bool) {
	a.mu.Lock()
	a.absent = v
	a.mu.Unlock()
}

func (a *absentIndex) gone() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.absent
}

func (a *absentIndex) AddStats(hour int64, deltas map[string]index.Counters) error {
	if a.gone() {
		return index.ErrNoIndex
	}
	return a.Index.AddStats(hour, deltas)
}

func (a *absentIndex) ApplyAccess(batch []index.Access) error {
	if a.gone() {
		return index.ErrNoIndex
	}
	return a.Index.ApplyAccess(batch)
}

// The counters of a period exist nowhere but in the delta the flush computes:
// dropping them because the index is not open yet loses that minute of
// traffic from the history for ever. The mark does not move, so the next
// flush after the late open writes the whole period.
func TestStatisticsWaitForAnIndexThatIsNotOpenYet(t *testing.T) {
	g := newRig(t)
	absent := &absentIndex{Index: g.ix, absent: true}
	g.deps.Index = absent
	w := g.start()

	g.tallies.Add("tools", metrics.Counts{ClientRequests: 3, Hits: 2})
	if err := w.FlushStats(); !errors.Is(err, index.ErrNoIndex) {
		t.Fatalf("FlushStats = %v, want index.ErrNoIndex", err)
	}
	absent.setAbsent(false)
	g.tallies.Add("tools", metrics.Counts{ClientRequests: 1, Misses: 1})
	if err := w.FlushStats(); err != nil {
		t.Fatal(err)
	}
	totals, err := g.ix.Totals("tools")
	if err != nil {
		t.Fatal(err)
	}
	if totals.ClientRequests != 4 || totals.Hits != 2 || totals.Misses != 1 {
		t.Errorf("all-time row = %+v: the period before the index opened was lost", totals)
	}
}

// The same for the access stamps: they are what cleanup evicts by, and a
// cache that forgets them throws away what is in daily use. The batch goes
// back to the engine, where the hits recorded since are added to it.
func TestTheStampsWaitForAnIndexThatIsNotOpenYet(t *testing.T) {
	g := newRig(t)
	id := g.put("tools", "up", "a.txt", 16)
	g.index(base.Add(-time.Hour))
	absent := &absentIndex{Index: g.ix, absent: true}
	g.deps.Index = absent
	w := g.start()

	g.eng.Stamps().Record(id, base)
	g.eng.Stamps().Record(id, base)
	if err := w.FlushStamps(); !errors.Is(err, index.ErrNoIndex) {
		t.Fatalf("FlushStamps = %v, want index.ErrNoIndex", err)
	}
	absent.setAbsent(false)
	g.eng.Stamps().Record(id, base.Add(time.Minute))
	if err := w.FlushStamps(); err != nil {
		t.Fatal(err)
	}
	if row, _ := g.row(id); row.Hits != 3 {
		t.Errorf("hits = %d, want 3: the two recorded before the index opened and the one after", row.Hits)
	}
}
