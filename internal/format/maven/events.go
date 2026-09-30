package maven

import (
	"fmt"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/metrics"
)

// maxSeenEvents bounds the memory of which events were raised. The keys
// name a repo today, but a key that named a path would be multiplied by
// clients: past this many the memory is cleared rather than allowed to
// grow, and the next ones are raised again.
const maxSeenEvents = 4096

// onceEvents raises each event of the format once per what its key says:
// "once per repo per start" (maven spec §4.3). An event is a line for an
// operator, not a line per request, and the dashboard's ring holds 50: a
// stream of artifacts without a checksum must not flush the hash mismatch
// warnings out of it (apk's rule, apk spec §4.4).
type onceEvents struct {
	to   *metrics.Events // nil: nothing is raised
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]bool
}

func newOnceEvents(to *metrics.Events, now func() time.Time) *onceEvents {
	return &onceEvents{to: to, now: now, seen: map[string]bool{}}
}

// add raises the event unless one with the same key was raised already,
// and reports whether it did.
func (o *onceEvents) add(key, level, repo, upstream, format string, args ...any) bool {
	if o.to == nil {
		return false
	}
	o.mu.Lock()
	if o.seen[key] {
		o.mu.Unlock()
		return false
	}
	if len(o.seen) >= maxSeenEvents {
		clear(o.seen)
	}
	o.seen[key] = true
	o.mu.Unlock()
	o.to.Add(metrics.Event{
		Time: o.now(), Level: level, Repo: repo, Upstream: upstream,
		Message: fmt.Sprintf(format, args...),
	})
	return true
}
