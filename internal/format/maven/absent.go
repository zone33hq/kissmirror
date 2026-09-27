package maven

import (
	"container/list"
	"sync"
	"time"
)

// maxAbsent bounds the memory of the files an upstream said it does not
// have. Its keys are paths a client names, made up ones included: past this
// many the least recently used is forgotten, which costs one more upstream
// request for it.
const maxAbsent = 16384

type absentKey struct{ repo, upstream, path string }

type absentEntry struct {
	key absentKey
	at  time.Time
}

// absent remembers when an upstream last answered 404 for an artifact or a
// checksum file, for the upstream's not_found_ttl (step-1 spec §6.4), as
// the engine remembers it for pages. The engine's fill of an immutable file
// remembers nothing, and Maven and Gradle ask for files that do not exist
// on every build: Gradle a plugin marker's .jar with a HEAD, both a .module
// or a classifier that was never published. Each such question costs the
// .sha256, the .sha1 and the file itself (§4.3), and a second build must
// ask the upstream nothing (§8.2).
type absent struct {
	mu    sync.Mutex
	order *list.List // front: most recently used
	items map[absentKey]*list.Element
}

func newAbsent() *absent {
	return &absent{order: list.New(), items: map[absentKey]*list.Element{}}
}

// put records a 404 of the upstream at the given time.
func (a *absent) put(k absentKey, at time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if el, ok := a.items[k]; ok {
		el.Value.(*absentEntry).at = at
		a.order.MoveToFront(el)
		return
	}
	a.items[k] = a.order.PushFront(&absentEntry{key: k, at: at})
	if a.order.Len() > maxAbsent {
		oldest := a.order.Back()
		a.order.Remove(oldest)
		delete(a.items, oldest.Value.(*absentEntry).key)
	}
}

// fresh reports whether the upstream answered 404 less than ttl before now.
// An entry past its ttl is dropped: the next request asks again.
func (a *absent) fresh(k absentKey, ttl time.Duration, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	el, ok := a.items[k]
	if !ok {
		return false
	}
	if now.Sub(el.Value.(*absentEntry).at) < ttl {
		a.order.MoveToFront(el)
		return true
	}
	a.order.Remove(el)
	delete(a.items, k)
	return false
}

// len is the number of entries.
func (a *absent) len() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.order.Len()
}
