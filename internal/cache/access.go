package cache

import (
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

const stampShards = 64

// The constants of FNV-1a, which shardOf computes inline.
const (
	fnvOffset32 = 2166136261
	fnvPrime32  = 16777619
)

// Stamps batches the access stamps of served objects in memory, until the
// statistics worker drains them into the index (spec §9.2). The map is
// sharded, so that no single mutex limits the hit rate.
type Stamps struct {
	shards [stampShards]struct {
		mu sync.Mutex
		m  map[store.ID]*stamp
	}
}

type stamp struct {
	at   time.Time
	hits int64
}

// newStamps returns an empty batch.
func newStamps() *Stamps {
	s := &Stamps{}
	for i := range s.shards {
		s.shards[i].m = map[store.ID]*stamp{}
	}
	return s
}

// shardOf hashes an id onto a shard with FNV-1a, computed inline: hash/fnv
// allocates a hash on every call, and Record is on the path of every served
// object.
func (s *Stamps) shardOf(id store.ID) uint32 {
	h := uint32(fnvOffset32)
	for _, part := range [3]string{id.Repo, id.Upstream, id.Key} {
		for i := 0; i < len(part); i++ {
			h = (h ^ uint32(part[i])) * fnvPrime32
		}
	}
	return h % stampShards
}

// merge adds hits to an object's entry and keeps the later of the two times.
// It is the one copy of that rule: Record and Restore differ only in how many
// hits they carry, and a change to the merge — a per-object cap, keeping the
// earliest time — must be made once.
func (s *Stamps) merge(id store.ID, at time.Time, hits int64) {
	shard := &s.shards[s.shardOf(id)]
	shard.mu.Lock()
	st := shard.m[id]
	if st == nil {
		st = &stamp{}
		shard.m[id] = st
	}
	st.hits += hits
	if at.After(st.at) {
		st.at = at
	}
	shard.mu.Unlock()
}

// Record notes that an object was served at the given time.
func (s *Stamps) Record(id store.ID, at time.Time) {
	s.merge(id, at, 1)
}

// Restore puts a drained batch back, merging it with what was recorded since
// the drain. It is what the statistics worker calls when the index write
// failed: the stamps are what cleanup evicts by, and a cache that forgets
// them evicts what is in daily use. Putting them back here rather than
// keeping them in the worker bounds the memory: the batch is a map of one
// entry per object, however many flushes failed in a row.
func (s *Stamps) Restore(batch []index.Access) {
	for _, a := range batch {
		s.merge(store.ID{Repo: a.Repo, Upstream: a.Upstream, Key: a.Key}, a.At, a.Hits)
	}
}

// Drain returns the batch, one entry per object, and empties it.
func (s *Stamps) Drain() []index.Access {
	var out []index.Access
	for i := range s.shards {
		shard := &s.shards[i]
		shard.mu.Lock()
		for id, st := range shard.m {
			out = append(out, index.Access{Repo: id.Repo, Upstream: id.Upstream, Key: id.Key, At: st.at, Hits: st.hits})
		}
		shard.m = map[store.ID]*stamp{}
		shard.mu.Unlock()
	}
	return out
}
