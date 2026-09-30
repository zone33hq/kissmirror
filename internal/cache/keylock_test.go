package cache

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

func TestKeyLocks(t *testing.T) {
	k := newKeyLocks()
	a := store.ID{Repo: "pypi", Upstream: "up", Key: "files/a/a.whl"}
	b := store.ID{Repo: "pypi", Upstream: "up", Key: "files/b/b.whl"}

	unlockA := k.Lock(a)
	k.Lock(b)() // another key is free
	got := make(chan struct{})
	go func() {
		k.Lock(a)()
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("the same key must wait")
	case <-time.After(50 * time.Millisecond):
	}
	unlockA()
	<-got

	// One holder at a time, and the map does not grow.
	var inside, maxInside int
	var mu sync.Mutex
	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				unlock := k.Lock(a)
				mu.Lock()
				inside++
				maxInside = max(maxInside, inside)
				mu.Unlock()
				mu.Lock()
				inside--
				mu.Unlock()
				unlock()
			}
		}()
	}
	wg.Wait()
	if maxInside != 1 || len(k.m) != 0 {
		t.Fatalf("holders at once %d, locks left %d", maxInside, len(k.m))
	}
}

func TestStamps(t *testing.T) {
	s := newStamps()
	t0 := time.Unix(1_800_000_000, 0)
	a := store.ID{Repo: "pypi", Upstream: "up", Key: "files/a/a.whl"}
	s.Record(a, t0.Add(time.Minute))
	s.Record(a, t0) // an older stamp never moves the time back
	s.Record(a, t0.Add(time.Hour))
	s.Record(store.ID{Repo: "tools", Upstream: "up", Key: "x"}, t0)

	got := map[string]string{}
	for _, acc := range s.Drain() {
		got[acc.Repo+"/"+acc.Key] = fmt.Sprintf("%d@%d", acc.Hits, acc.At.Unix()-t0.Unix())
	}
	if len(got) != 2 || got["pypi/files/a/a.whl"] != "3@3600" || got["tools/x"] != "1@0" {
		t.Fatalf("got %v", got)
	}
	if left := s.Drain(); len(left) != 0 {
		t.Fatalf("Drain must empty the batch: %v", left)
	}
	// Record is on the path of every served object: it hashes the identifier
	// without allocating.
	if n := testing.AllocsPerRun(200, func() { s.Record(a, t0) }); n != 0 {
		t.Errorf("Record allocates %v times per call", n)
	}
	s.Drain()

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 1000; i++ {
				s.Record(store.ID{Repo: "pypi", Upstream: "up", Key: fmt.Sprint(i % 50)}, t0)
			}
		}(g)
	}
	wg.Wait()
	var hits int64
	for _, acc := range s.Drain() {
		hits += acc.Hits
	}
	if hits != 8000 {
		t.Fatalf("lost stamps: %d", hits)
	}
}
