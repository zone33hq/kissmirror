package cache

import (
	"sync"

	"github.com/jonhicks/kissmirror/internal/store"
)

// keyLocks serializes the operations that change one object: commit,
// sidecar rewrite and delete. The store orders renames against the pruning
// of directories, not same-key operations against each other, and a commit
// that fails removes the sidecar it finds; the engine is where one object is
// changed by one caller at a time.
type keyLocks struct {
	mu sync.Mutex
	m  map[store.ID]*keyLock
}

type keyLock struct {
	mu   sync.Mutex
	refs int
}

func newKeyLocks() *keyLocks { return &keyLocks{m: map[store.ID]*keyLock{}} }

// Lock waits for the lock of id and returns the function that releases it.
func (k *keyLocks) Lock(id store.ID) (unlock func()) {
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
