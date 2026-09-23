package cache

import (
	"container/list"
	"sync"
	"time"
)

// negativeEntries is the size of the negative cache (spec §6.4).
const negativeEntries = 100_000

// unstorableEntries is the size of the set of paths that cannot be stored
// (spec §4.3). They are rare, and forgetting one only costs one download.
const unstorableEntries = 1024

type negKey struct{ repo, upstream, name string }

type negEntry struct {
	key negKey
	at  time.Time
}

// negative remembers when an upstream last answered "not found" for a name
// (spec §6.4). It lives in memory, as an LRU. An entry is fresh for the
// upstream's not_found_ttl, which the caller checks; after that it is kept,
// because it is still the last known answer when the upstream is down. The
// same structure remembers the paths that cannot be stored.
type negative struct {
	mu    sync.Mutex
	max   int
	order *list.List // front: most recently used
	items map[negKey]*list.Element
}

// newNegative returns an empty cache of at most max entries.
func newNegative(max int) *negative {
	return &negative{max: max, order: list.New(), items: map[negKey]*list.Element{}}
}

// Put records that the upstream answered "not found" at the given time. It
// reports whether the entry is a new one, so that a caller can raise its
// warning once per key.
func (n *negative) Put(repo, upstream, name string, at time.Time) (added bool) {
	k := negKey{repo, upstream, name}
	n.mu.Lock()
	defer n.mu.Unlock()
	if el, ok := n.items[k]; ok {
		el.Value.(*negEntry).at = at
		n.order.MoveToFront(el)
		return false
	}
	n.items[k] = n.order.PushFront(&negEntry{key: k, at: at})
	if n.order.Len() > n.max {
		oldest := n.order.Back()
		n.order.Remove(oldest)
		delete(n.items, oldest.Value.(*negEntry).key)
	}
	return true
}

// Get returns when the upstream last answered "not found", if it is known.
func (n *negative) Get(repo, upstream, name string) (at time.Time, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	el, ok := n.items[negKey{repo, upstream, name}]
	if !ok {
		return time.Time{}, false
	}
	n.order.MoveToFront(el)
	return el.Value.(*negEntry).at, true
}

// Forget drops an entry: the upstream has the name after all.
func (n *negative) Forget(repo, upstream, name string) {
	k := negKey{repo, upstream, name}
	n.mu.Lock()
	defer n.mu.Unlock()
	if el, ok := n.items[k]; ok {
		n.order.Remove(el)
		delete(n.items, k)
	}
}

// Len returns the number of entries.
func (n *negative) Len() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.order.Len()
}
