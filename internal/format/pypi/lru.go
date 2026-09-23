package pypi

import (
	"container/list"
	"sync"
)

// renderedPages is how many rendered pages are kept in memory (spec §8.3).
// A page is a few kilobytes and rendering one costs a parse: 256 covers the
// projects a build touches over and over without giving the cache a size
// worth configuring.
const renderedPages = 256

// pageKey identifies a rendered page. fetchedAt is the nanosecond stamp of
// the stored body: it changes exactly when the upstream's bytes change, so an
// entry can never be stale — a new body is a new key, and the old one falls
// out of the list on its own (spec §4.5, the stamp check).
type pageKey struct {
	repo      string
	upstream  string
	project   string
	json      bool // the two HTML outputs share one body
	fetchedAt int64
}

// rendered is one page as it goes out: the body and its validator, computed
// once.
type rendered struct {
	body []byte
	etag string
}

// pageCache is a small LRU of rendered pages, safe for concurrent use.
type pageCache struct {
	mu    sync.Mutex
	max   int
	order *list.List // front is the most recently used; values are pageKey
	items map[pageKey]*list.Element
	vals  map[pageKey]*rendered
}

func newPageCache(max int) *pageCache {
	if max < 1 {
		max = 1
	}
	return &pageCache{max: max, order: list.New(), items: map[pageKey]*list.Element{}, vals: map[pageKey]*rendered{}}
}

func (c *pageCache) Get(k pageKey) (*rendered, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[k]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return c.vals[k], true
}

// Put stores a rendered page. The value is treated as read-only from here on:
// every request for the same body shares the one slice.
func (c *pageCache) Put(k pageKey, v *rendered) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[k]; ok {
		c.order.MoveToFront(el)
		c.vals[k] = v
		return
	}
	c.items[k] = c.order.PushFront(k)
	c.vals[k] = v
	for c.order.Len() > c.max {
		last := c.order.Back()
		old := last.Value.(pageKey)
		c.order.Remove(last)
		delete(c.items, old)
		delete(c.vals, old)
	}
}

func (c *pageCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}
