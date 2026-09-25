package npm

import (
	"strconv"
	"sync"
	"testing"
)

func sized(n int) *rendered { return &rendered{body: make([]byte, n)} }

func TestLRUKeepsTheMostRecentlyUsed(t *testing.T) {
	c := newLRU[string, *rendered](2, 1<<20, renderedSize)
	c.Put("a", sized(1))
	c.Put("b", sized(1))
	if _, ok := c.Get("a"); !ok {
		t.Fatal("a was evicted too early")
	}
	c.Put("d", sized(1))
	if _, ok := c.Get("b"); ok {
		t.Error("b should have been evicted, not a")
	}
	if _, ok := c.Get("a"); !ok {
		t.Error("a was evicted although it was used last")
	}
	if c.len() != 2 {
		t.Errorf("len = %d, want 2", c.len())
	}
}

// An npm document can weigh megabytes, so the rendered documents are bounded
// by their bytes as well as by their number (npm spec §4.2).
func TestLRUIsBoundedByBytes(t *testing.T) {
	c := newLRU[string, *rendered](100, 100, renderedSize)
	c.Put("a", sized(40))
	c.Put("b", sized(40))
	c.Put("d", sized(40))
	if _, ok := c.Get("a"); ok {
		t.Error("a is still held: the budget is 100 bytes")
	}
	if c.held() != 80 || c.len() != 2 {
		t.Errorf("held %d bytes in %d entries, want 80 in 2", c.held(), c.len())
	}
	// One larger than the whole budget is not kept, and evicts nothing.
	c.Put("huge", sized(101))
	if _, ok := c.Get("huge"); ok {
		t.Error("an entry over the budget was kept")
	}
	if c.len() != 2 {
		t.Errorf("an entry over the budget evicted the others: len = %d", c.len())
	}
}

func TestLRUReplacesAnEntry(t *testing.T) {
	c := newLRU[string, *rendered](4, 100, renderedSize)
	c.Put("x", sized(10))
	c.Put("x", sized(30))
	v, ok := c.Get("x")
	if !ok || len(v.body) != 30 {
		t.Fatalf("got %v, %v", v, ok)
	}
	if c.len() != 1 || c.held() != 30 {
		t.Errorf("len %d, held %d after replacing one entry", c.len(), c.held())
	}
}

func TestLRUHasAFloor(t *testing.T) {
	c := newLRU[string, string](0, 0, nil)
	c.Put("a", "x")
	if _, ok := c.Get("a"); !ok || c.len() != 1 {
		t.Errorf("a cache of nothing renders every document twice: len = %d", c.len())
	}
}

func TestLRUIsConcurrent(t *testing.T) {
	c := newLRU[string, *rendered](16, 1<<20, renderedSize)
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k := strconv.Itoa(i % 24)
			c.Put(k, sized(i))
			c.Get(k)
		}()
	}
	wg.Wait()
	if c.len() > 16 {
		t.Errorf("len = %d, over the maximum", c.len())
	}
}

// TestRenderKeysDifferOnEverythingThatChangesABody: the upstream's bytes
// and the variant. The host and the prefix are not in the key: they are put
// into the one rendered copy as it goes out (review 1 C1).
func TestRenderKeysDifferOnEverythingThatChangesABody(t *testing.T) {
	c := newLRU[renderKey, *rendered](16, 1<<20, renderedSize)
	k := renderKey{repo: "npm", upstream: "u", name: "x", abbrev: true, fetchedAt: 1}
	c.Put(k, sized(1))
	for _, other := range []renderKey{
		{repo: "other", upstream: "u", name: "x", abbrev: true, fetchedAt: 1},
		{repo: "npm", upstream: "other", name: "x", abbrev: true, fetchedAt: 1},
		{repo: "npm", upstream: "u", name: "y", abbrev: true, fetchedAt: 1},
		{repo: "npm", upstream: "u", name: "x", abbrev: false, fetchedAt: 1},
		{repo: "npm", upstream: "u", name: "x", abbrev: true, fetchedAt: 2},
	} {
		if _, ok := c.Get(other); ok {
			t.Errorf("%+v shares an entry with %+v", other, k)
		}
	}
}

// TestARenderedCopyWeighsItsIndexToo: the byte budget counts what a copy
// holds besides its body, the index of its versions.
func TestARenderedCopyWeighsItsIndexToo(t *testing.T) {
	d := &rendered{body: make([]byte, 100), versions: map[string]span{"1.0.0": {}, "1.0.1": {}}}
	if n := renderedSize(d); n <= 100+2*int64(len("1.0.0")) {
		t.Errorf("a copy of 100 bytes with two versions weighs %d", n)
	}
}
