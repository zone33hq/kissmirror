package npm

import (
	"container/list"
	"sync"
)

// renderKey identifies one rendered copy of a document. fetchedAt is the
// nanosecond stamp of the stored body: it changes exactly when the
// upstream's bytes change, so an entry is never stale. The client's host
// and prefix are not in it: a copy holds a sentinel where they go, and one
// copy serves every client (review 1 C1).
type renderKey struct {
	repo, upstream, name string
	abbrev               bool
	fetchedAt            int64
}

// renderedSize is what a copy weighs against the cache's byte budget: its
// body, and its index of versions at about what a map entry costs.
func renderedSize(r *rendered) int64 {
	n := int64(len(r.body))
	for v := range r.versions {
		n += int64(len(v)) + 64
	}
	return n
}

// lru is a small least-recently-used cache, bounded by the number of its
// entries and, when size is given, by the bytes they hold. An entry larger
// than the whole budget is not kept: it would evict everything else for one
// client.
type lru[K comparable, V any] struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int64
	bytes      int64
	size       func(V) int64
	order      *list.List // front is the most recently used
	items      map[K]*list.Element
}

type lruEntry[K comparable, V any] struct {
	key  K
	val  V
	size int64
}

func newLRU[K comparable, V any](maxEntries int, maxBytes int64, size func(V) int64) *lru[K, V] {
	if maxEntries < 1 {
		maxEntries = 1
	}
	if size == nil {
		size = func(V) int64 { return 0 }
	}
	return &lru[K, V]{maxEntries: maxEntries, maxBytes: maxBytes, size: size, order: list.New(), items: map[K]*list.Element{}}
}

func (c *lru[K, V]) Get(k K) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[k]
	if !ok {
		var zero V
		return zero, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lruEntry[K, V]).val, true
}

func (c *lru[K, V]) Put(k K, v V) {
	n := c.size(v)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.maxBytes > 0 && n > c.maxBytes {
		return
	}
	if el, ok := c.items[k]; ok {
		e := el.Value.(*lruEntry[K, V])
		c.bytes += n - e.size
		e.val, e.size = v, n
		c.order.MoveToFront(el)
	} else {
		c.items[k] = c.order.PushFront(&lruEntry[K, V]{key: k, val: v, size: n})
		c.bytes += n
	}
	for c.order.Len() > c.maxEntries || (c.maxBytes > 0 && c.bytes > c.maxBytes) {
		last := c.order.Back()
		e := last.Value.(*lruEntry[K, V])
		c.order.Remove(last)
		delete(c.items, e.key)
		c.bytes -= e.size
	}
}

func (c *lru[K, V]) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

func (c *lru[K, V]) held() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}
