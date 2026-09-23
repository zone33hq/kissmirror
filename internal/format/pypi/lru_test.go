package pypi

import (
	"strconv"
	"sync"
	"testing"
)

func key(project string, fetchedAt int64) pageKey {
	return pageKey{repo: "pypi", upstream: "u", project: project, fetchedAt: fetchedAt}
}

func TestPageCacheKeepsTheMostRecentlyUsed(t *testing.T) {
	c := newPageCache(2)
	a, b, d := key("a", 1), key("b", 1), key("d", 1)
	c.Put(a, &rendered{etag: "a"})
	c.Put(b, &rendered{etag: "b"})
	if _, ok := c.Get(a); !ok { // a is now the most recently used
		t.Fatal("a was evicted too early")
	}
	c.Put(d, &rendered{etag: "d"})
	if _, ok := c.Get(b); ok {
		t.Error("b should have been evicted, not a")
	}
	if _, ok := c.Get(a); !ok {
		t.Error("a was evicted although it was used last")
	}
	if c.len() != 2 {
		t.Errorf("len = %d, want 2", c.len())
	}
}

func TestPageCacheKeysOnEverythingThatChangesABody(t *testing.T) {
	c := newPageCache(8)
	base := key("x", 1)
	c.Put(base, &rendered{etag: "first"})

	other := base
	other.fetchedAt = 2
	if _, ok := c.Get(other); ok {
		t.Error("a new body was answered with the old rendering")
	}
	for _, v := range []pageKey{
		{repo: "other", upstream: "u", project: "x", fetchedAt: 1},
		{repo: "pypi", upstream: "other", project: "x", fetchedAt: 1},
		{repo: "pypi", upstream: "u", project: "other", fetchedAt: 1},
		{repo: "pypi", upstream: "u", project: "x", json: true, fetchedAt: 1},
	} {
		if _, ok := c.Get(v); ok {
			t.Errorf("%+v shares an entry with %+v", v, base)
		}
	}
}

func TestPageCacheReplacesAnEntry(t *testing.T) {
	c := newPageCache(4)
	k := key("x", 1)
	c.Put(k, &rendered{etag: "one"})
	c.Put(k, &rendered{etag: "two"})
	v, ok := c.Get(k)
	if !ok || v.etag != "two" {
		t.Fatalf("got %+v, %v", v, ok)
	}
	if c.len() != 1 {
		t.Errorf("len = %d after replacing one entry", c.len())
	}
}

func TestPageCacheIsConcurrent(t *testing.T) {
	c := newPageCache(16)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			k := key(strconv.Itoa(i%8), int64(i))
			c.Put(k, &rendered{etag: strconv.Itoa(i)})
			c.Get(k)
		}()
	}
	wg.Wait()
	if c.len() > 16 {
		t.Errorf("len = %d, over the maximum", c.len())
	}
}

func TestPageCacheHasAFloor(t *testing.T) {
	c := newPageCache(0)
	c.Put(key("a", 1), &rendered{})
	if c.len() != 1 {
		t.Errorf("len = %d, want 1: a cache of nothing renders every page twice", c.len())
	}
}
