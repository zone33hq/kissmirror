package cache

import (
	"sync"

	"github.com/zone33hq/kissmirror/internal/store"
)

// keyLocks serializes the operations that change one object: commit,
// sidecar rewrite and delete. The store orders renames against the pruning
// of directories, not same-key operations against each other, and a commit
// that fails removes the sidecar it finds; the engine is where one object is
// changed by one caller at a time.
type keyLocks = lockMap[store.ID]

// lockMap is a map of mutexes by key, each one there only while somebody
// holds or waits for it: the object locks (store.ID) and the package locks
// of hosted repos (hosted spec §6.1) are two of them.
type lockMap[K comparable] struct {
	mu sync.Mutex
	m  map[K]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

func newKeyLocks() *keyLocks { return newLockMap[store.ID]() }

func newLockMap[K comparable]() *lockMap[K] { return &lockMap[K]{m: map[K]*keyLock{}} }

// Lock waits for the lock of id and returns the function that releases it.
func (k *lockMap[K]) Lock(id K) (unlock func()) {
	k.mu.Lock()
	l := k.m[id]
	if l == nil {
		l = &keyLock{}
		k.m[id] = l
	}
	l.refs++
	k.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		k.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(k.m, id)
		}
		k.mu.Unlock()
	}
}
