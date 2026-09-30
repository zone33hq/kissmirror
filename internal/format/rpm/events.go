package rpm

import (
	"fmt"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/metrics"
)

// maxSeenEvents bounds the memory of which events were raised. Their keys
// name a repo and a path or an index generation, which clients multiply:
// past this many the memory is cleared rather than allowed to grow, and the
// next ones are raised again.
const maxSeenEvents = 4096

// onceEvents raises each event of the format once per what its key says
// (rpm spec §4.2, §4.4): "once per repo and generation", "once per repo per
// start". An event is a line for an operator, not a line per request. It is
// apk's, copied (rpm spec §6).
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
