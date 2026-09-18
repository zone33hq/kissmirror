package index

import (
	"reflect"
	"testing"
	"time"
)

func TestHourOf(t *testing.T) {
	if got := HourOf(time.Unix(3600*500+59, 0)); got != 500 {
		t.Fatalf("HourOf = %d", got)
	}
}

func TestCountersAdd(t *testing.T) {
	a := Counters{ClientRequests: 1, Hits: 2, BytesFetched: 3}
	a.Add(Counters{ClientRequests: 10, Misses: 5, BytesFetched: 30})
	want := Counters{ClientRequests: 11, Hits: 2, Misses: 5, BytesFetched: 33}
	if a != want {
		t.Fatalf("got %+v", a)
	}
}

func TestAddStatsAccumulates(t *testing.T) {
	ix := newIndex(t)
	full := Counters{
		ClientRequests: 1, Hits: 2, Misses: 3, Stale: 4, NotFound: 5, Passthrough: 6, Denied: 7,
		Errors: 8, UpstreamRequests: 9, UpstreamErrors: 10, BytesFromCache: 11, BytesFromUpstream: 12, BytesFetched: 13,
	}
	if err := ix.AddStats(500, map[string]Counters{"pypi": full, "tools": {Hits: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := ix.AddStats(500, map[string]Counters{"pypi": full}); err != nil {
		t.Fatal(err)
	}
	if err := ix.AddStats(501, map[string]Counters{"pypi": {Hits: 100}}); err != nil {
		t.Fatal(err)
	}

	double := full
	double.Add(full)
	hourly, err := ix.HourlyStats("pypi", 500, 501)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]Counters{500: double, 501: {Hits: 100}}
	if !reflect.DeepEqual(hourly, want) {
		t.Fatalf("HourlyStats = %+v", hourly)
	}
	if only, _ := ix.HourlyStats("pypi", 501, 600); len(only) != 1 {
		t.Errorf("bounds: %+v", only)
	}

	total := double
	total.Add(Counters{Hits: 100})
	if got, err := ix.Totals("pypi"); err != nil || got != total {
		t.Errorf("Totals = %+v, %v", got, err)
	}
	if got, err := ix.WindowStats("pypi", 500); err != nil || got != total {
		t.Errorf("WindowStats(500) = %+v, %v", got, err)
	}
	if got, _ := ix.WindowStats("pypi", 501); got != (Counters{Hits: 100}) {
		t.Errorf("WindowStats(501) = %+v", got)
	}
	if got, err := ix.Totals("unknown"); err != nil || got != (Counters{}) {
		t.Errorf("Totals of an unknown repo = %+v, %v", got, err)
	}
	if got, err := ix.WindowStats("unknown", 0); err != nil || got != (Counters{}) {
		t.Errorf("WindowStats of an unknown repo = %+v, %v", got, err)
	}
}

func TestAddStatsRefusesHourZero(t *testing.T) {
	ix := newIndex(t)
	if err := ix.AddStats(0, map[string]Counters{"pypi": {Hits: 1}}); err == nil {
		t.Fatal("hour 0 is the all-time row: want an error")
	}
}

func TestPruneStatsKeepsTheAllTimeRow(t *testing.T) {
	ix := newIndex(t)
	ix.AddStats(100, map[string]Counters{"pypi": {Hits: 1}})
	ix.AddStats(200, map[string]Counters{"pypi": {Hits: 2}})
	if err := ix.PruneStats(150); err != nil {
		t.Fatal(err)
	}
	hourly, _ := ix.HourlyStats("pypi", 1, 1000)
	if len(hourly) != 1 || hourly[200].Hits != 2 {
		t.Errorf("after prune: %+v", hourly)
	}
	if total, _ := ix.Totals("pypi"); total.Hits != 3 {
		t.Errorf("the all-time row must keep everything: %+v", total)
	}
}
