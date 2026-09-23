package cache

import (
	"fmt"
	"testing"
	"time"
)

func TestNegative(t *testing.T) {
	n := newNegative(3)
	t0 := time.Unix(1_800_000_000, 0)
	if _, ok := n.Get("pypi", "internal", "requests"); ok {
		t.Fatal("an empty cache knows nothing")
	}
	if !n.Put("pypi", "internal", "requests", t0) {
		t.Error("the first entry for a key is a new one")
	}
	// The answer is refreshed, not duplicated, and it is not new any more:
	// that is what tells a caller to warn once per key.
	if n.Put("pypi", "internal", "requests", t0.Add(time.Hour)) {
		t.Error("the second entry for a key is not a new one")
	}
	if at, ok := n.Get("pypi", "internal", "requests"); !ok || !at.Equal(t0.Add(time.Hour)) || n.Len() != 1 {
		t.Fatalf("got %v, %v, len %d", at, ok, n.Len())
	}
	if _, ok := n.Get("pypi", "pypi.org", "requests"); ok {
		t.Error("entries are per upstream")
	}

	// The least recently used entry goes first.
	n.Put("pypi", "internal", "a", t0)
	n.Put("pypi", "internal", "b", t0)
	n.Get("pypi", "internal", "requests") // used again
	n.Put("pypi", "internal", "c", t0)    // evicts "a"
	if _, ok := n.Get("pypi", "internal", "a"); ok || n.Len() != 3 {
		t.Errorf("a must be evicted; len %d", n.Len())
	}
	if _, ok := n.Get("pypi", "internal", "requests"); !ok {
		t.Error("requests was used recently and must stay")
	}

	n.Forget("pypi", "internal", "requests")
	n.Forget("pypi", "internal", "never-there")
	if _, ok := n.Get("pypi", "internal", "requests"); ok || n.Len() != 2 {
		t.Errorf("Forget: len %d", n.Len())
	}
}

func TestNegativeConcurrent(t *testing.T) {
	n := newNegative(100)
	done := make(chan struct{})
	for g := 0; g < 4; g++ {
		go func(g int) {
			for i := 0; i < 2000; i++ {
				name := fmt.Sprint(i % 150)
				n.Put("pypi", "up", name, time.Now())
				n.Get("pypi", "up", name)
				if i%7 == 0 {
					n.Forget("pypi", "up", name)
				}
			}
			done <- struct{}{}
		}(g)
	}
	for g := 0; g < 4; g++ {
		<-done
	}
	if n.Len() > 100 {
		t.Fatalf("len %d exceeds the limit", n.Len())
	}
}
