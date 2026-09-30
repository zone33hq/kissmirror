package hf

import (
	"errors"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// maxUnreadable bounds the answers remembered as unreadable: a map an
// anonymous request can grow, which is cleared rather than grown when it
// fills with entries still fresh.
const maxUnreadable = 1024

// errUnreadable is a lookup answered from the memo of unreadable answers:
// the upstream is not asked again before its not_found_ttl.
var errUnreadable = errors.New("hf: the upstream's last answer could not be read")

// unreadable is why an answer of the Hub cannot be read by the mirror,
// "" when the failure is of another kind (survey U17; the review of Plan U,
// U-I3): an answer over 64 MiB, the engine's page bound, or a document of
// another shape than the one the mirror reads, which the format's
// Transform refused. An info that names another repo is neither: it is the
// Hub's redirect of a legacy id or a variant (U7), asked again once a ref
// names the canonical id.
func unreadable(err error) string {
	switch {
	case errors.Is(err, upstream.ErrPageTooLarge):
		return "is larger than 64 MiB, the most the mirror reads: the repo's files cannot be served through this mirror"
	case errors.Is(err, errOtherID):
		return ""
	case errors.Is(err, errJSON):
		return "is not what the mirror reads: the Hub may have changed the shape of its answers"
	}
	return ""
}

// unreadables remembers the lookups whose answer could not be read, until
// the upstream's not_found_ttl: an answer that is too large or of another
// shape is the same answer the next time, and asking again would download
// up to 64 MiB for each request of a client that cannot be served anyway.
type unreadables struct {
	mu   sync.Mutex
	seen map[store.ID]time.Time
}

func newUnreadables() *unreadables { return &unreadables{seen: map[store.ID]time.Time{}} }

// fresh reports whether id's answer was found unreadable less than ttl ago.
func (u *unreadables) fresh(id store.ID, now time.Time, ttl time.Duration) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	at, ok := u.seen[id]
	return ok && now.Sub(at) < ttl
}

// put remembers id's answer as unreadable at now.
func (u *unreadables) put(id store.ID, now time.Time, ttl time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.seen) >= maxUnreadable {
		for k, at := range u.seen {
			if now.Sub(at) >= ttl {
				delete(u.seen, k)
			}
		}
		if len(u.seen) >= maxUnreadable {
			clear(u.seen)
		}
	}
	u.seen[id] = now
}
