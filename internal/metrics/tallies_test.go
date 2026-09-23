package metrics

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestTallies(t *testing.T) {
	ta := NewTallies()
	if len(ta.Snapshot()) != 0 {
		t.Fatal("new tallies are not empty")
	}
	full := Counts{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13}
	ta.Add("pypi", full)
	ta.Add("pypi", full)
	ta.Add("tools", Counts{Hits: 1})
	want := map[string]Counts{
		"pypi":  {2, 4, 6, 8, 10, 12, 14, 16, 18, 20, 22, 24, 26},
		"tools": {Hits: 1},
	}
	if got := ta.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestCountsHasThirteenFields(t *testing.T) {
	// fields() must list every field once: index.Counters converts from Counts.
	var c Counts
	if n := reflect.TypeOf(c).NumField(); n != len(c.fields()) || n != 13 {
		t.Fatalf("Counts has %d fields, fields() lists %d", n, len(c.fields()))
	}
	for i, p := range c.fields() {
		*p = int64(i + 1)
	}
	v := reflect.ValueOf(c)
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).Int() != int64(i+1) {
			t.Fatalf("fields() is not in the order of the struct at %s", v.Type().Field(i).Name)
		}
	}
}

// Add is on the path of every request and of every megabyte fetched.
func TestAddAllocatesNothing(t *testing.T) {
	ta := NewTallies()
	ta.Add("pypi", Counts{ClientRequests: 1})
	if n := testing.AllocsPerRun(200, func() { ta.Add("pypi", Counts{ClientRequests: 1, BytesFetched: 4096}) }); n != 0 {
		t.Errorf("Add allocates %v times per call", n)
	}
}

func TestTalliesConcurrent(t *testing.T) {
	ta := NewTallies()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				ta.Add(fmt.Sprintf("repo%d", i%2), Counts{ClientRequests: 1, BytesFetched: 10})
			}
		}(i)
	}
	wg.Wait()
	s := ta.Snapshot()
	if s["repo0"].ClientRequests != 4000 || s["repo1"].BytesFetched != 40000 {
		t.Fatalf("lost updates: %+v", s)
	}
}

func TestEvents(t *testing.T) {
	ev := NewEvents()
	if len(ev.Recent()) != 0 {
		t.Fatal("a new ring is not empty")
	}
	for i := 0; i < 60; i++ {
		ev.Add(Event{Level: "warn", Repo: "pypi", Message: fmt.Sprint(i)})
	}
	got := ev.Recent()
	if len(got) != 50 || got[0].Message != "59" || got[49].Message != "10" {
		t.Fatalf("len %d, newest %q, oldest %q", len(got), got[0].Message, got[len(got)-1].Message)
	}
	if got[0].Time.IsZero() || time.Since(got[0].Time) > time.Minute {
		t.Errorf("Add must stamp the event: %v", got[0].Time)
	}
}
