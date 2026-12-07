package tunnel

import (
	"net/netip"
	"sort"
	"sync"
	"time"
)

// Open is a tunnel that is relaying, as `tunnel ls` and the dashboard show it
// (spec §9.4). Counters is shared with the relay, so a copy of an Open taken by
// List still reads live byte counts.
type Open struct {
	ID       uint64
	Repo     string
	Host     string
	Port     int
	Addr     netip.AddrPort // the address connected to (§7)
	Actor    string
	Token    string
	Client   netip.Addr
	Since    time.Time
	Counters *Counters
}

// Bounds holds the admission counts of §8.2 and the registry of open tunnels.
// One mutex: the operations are a few map writes, far cheaper than the
// connection they guard.
type Bounds struct {
	max, perClient int

	mu      sync.Mutex
	total   int
	perAddr map[netip.Addr]int
	nextID  uint64
	open    map[uint64]*Open
	perRepo map[string]int
}

// NewBounds returns bounds of max open tunnels on the instance and perClient
// per client address.
func NewBounds(max, perClient int) *Bounds {
	return &Bounds{
		max: max, perClient: perClient,
		perAddr: map[netip.Addr]int{},
		open:    map[uint64]*Open{},
		perRepo: map[string]int{},
	}
}

// Admit takes a slot for client, or reports that the instance or the client is
// at its bound. It is called when the request is admitted, before the
// destination is dialled (§8.2), so that a flood of CONNECTs to a black hole
// cannot pile up dials. release gives the slot back; calling it twice is safe.
func (b *Bounds) Admit(client netip.Addr) (release func(), ok bool) {
	release, bound := b.admit(client)
	return release, bound == ""
}

// admit is Admit that also names the bound that refused, "max_tunnels" or
// "max_tunnels_per_client", for the server's event (§8.2): read under the
// same lock as the decision, so that it is the bound that really refused.
func (b *Bounds) admit(client netip.Addr) (release func(), bound string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.total >= b.max:
		return nil, "max_tunnels"
	case b.perAddr[client] >= b.perClient:
		return nil, "max_tunnels_per_client"
	}
	b.total++
	b.perAddr[client]++
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.total--
			if b.perAddr[client]--; b.perAddr[client] <= 0 {
				delete(b.perAddr, client)
			}
		})
	}, ""
}

// Track registers an open tunnel, gives it its ID, and returns the func that
// removes it (idempotent). A nil Counters is replaced so that List never hands
// out a nil. The *Open must not be modified after Track: List reads it under
// the lock, and a later write would race with it.
func (b *Bounds) Track(o *Open) (untrack func()) {
	b.mu.Lock()
	b.nextID++
	o.ID = b.nextID
	if o.Counters == nil {
		o.Counters = &Counters{}
	}
	b.open[o.ID] = o
	b.perRepo[o.Repo]++
	id, repo := o.ID, o.Repo
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			delete(b.open, id)
			if b.perRepo[repo]--; b.perRepo[repo] <= 0 {
				delete(b.perRepo, repo)
			}
		})
	}
}

// List is a snapshot of the open tunnels, oldest first. The Open values are
// copies; their Counters pointers are the live ones.
func (b *Bounds) List() []Open {
	b.mu.Lock()
	out := make([]Open, 0, len(b.open))
	for _, o := range b.open {
		out = append(out, *o)
	}
	b.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Since.Equal(out[j].Since) {
			return out[i].Since.Before(out[j].Since)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Count is the number of open tunnels attributed to repo.
func (b *Bounds) Count(repo string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.perRepo[repo]
}
