package pypi

import (
	"container/list"
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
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
	// gen is a hosted page's generation (Plan Q ruling Q21), read before
	// the rows it was rendered from: a change of the project moves it, so
	// that an entry is never stale either. 0 for a proxy page.
	gen uint64
}

// rendered is one page as it goes out: the body and its validator, computed
// once. A status other than 0 is a failure cached as the page is, under its
// generation: a hosted project of more than 10,000 files, whose page is
// never served with files missing (Plan Q ruling Q35); body is its text.
type rendered struct {
	body   []byte
	etag   string
	status int
}

// flights are the hosted page renders in progress, one per page key (Plan Q
// ruling Q35): the requests for a page that is not cached wait for the one
// render of it rather than each reading the index. An entry lives while
// its render runs, so the map holds no more than the requests in flight.
type flights struct {
	mu sync.Mutex
	m  map[pageKey]*flight
}

type flight struct {
	done chan struct{}
	doc  *rendered
	err  error
}

// do runs render once for k while it runs, and gives its result to every
// request for k meanwhile; a request whose context is done stops waiting.
// render must not depend on the context of the request that runs it. A
// panic in render is recovered, and is a *renderPanic for the request that
// ran it and every one that waited (Plan Q ruling Q39): without it they
// would be told the page does not exist.
func (f *flights) do(ctx context.Context, k pageKey, render func() (*rendered, error)) (doc *rendered, err error) {
	f.mu.Lock()
	if f.m == nil {
		f.m = map[pageKey]*flight{}
	}
	if fl, ok := f.m[k]; ok {
		f.mu.Unlock()
		select {
		case <-fl.done:
			return fl.doc, fl.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	fl := &flight{done: make(chan struct{})}
	f.m[k] = fl
	f.mu.Unlock()
	defer func() {
		if v := recover(); v != nil {
			fl.doc, fl.err = nil, &renderPanic{value: v, stack: debug.Stack()}
			doc, err = fl.doc, fl.err
		}
		f.mu.Lock()
		delete(f.m, k)
		f.mu.Unlock()
		close(fl.done)
	}()
	fl.doc, fl.err = render()
	return fl.doc, fl.err
}

// renderPanic is a render that panicked: the one error that the request
// that ran it and every one that waited for it get, logged once.
type renderPanic struct {
	value  any
	stack  []byte
	logged sync.Once
}

func (p *renderPanic) Error() string {
	return fmt.Sprintf("pypi: the page render panicked: %v", p.value)
}

// log logs the panic and its stack, the first time only.
func (p *renderPanic) log(l *slog.Logger, args ...any) {
	p.logged.Do(func() {
		l.Error("pypi: hosted page render panicked", append(args, "panic", fmt.Sprint(p.value), "stack", string(p.stack))...)
	})
}

func (f *flights) len() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.m)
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
