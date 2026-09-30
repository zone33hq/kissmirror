package cache

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

// Result is how a client request ended (spec §6.8). Every request that was
// answered ends with exactly one; a request that was not answered at all — a
// client that left before it was sent anything, a method that is refused —
// has none.
type Result string

const (
	Hit         Result = "hit"         // served from the store, including after a 304
	Miss        Result = "miss"        // downloaded from an upstream and served
	Stale       Result = "stale"       // the upstream failed and a held copy was served
	NotFound    Result = "notfound"    // 404
	Passthrough Result = "passthrough" // proxied without caching
	Refused     Result = "denied"      // 403 from the deny list or the pin check
	Failed      Result = "error"       // 5xx
)

// The results of the writes to a hosted repo (hosted spec §6.1, §9): an
// upload that was stored, and a delete that removed an object and left its
// tombstone. An upload that is refused ends with Refused or Failed like any
// other request.
const (
	Published Result = "published"
	Deleted   Result = "deleted"
)

// noResult is the label the duration histogram carries for a request that
// ended with no result.
const noResult = "none"

// Errors of the lookups that return a document instead of writing a response.
var (
	ErrDenied   = errors.New("cache: denied")
	ErrNotFound = errors.New("cache: not found upstream")
	ErrUpstream = errors.New("cache: the upstream failed and nothing is held")
	ErrClosed   = errors.New("cache: the engine is closed")

	// ErrReplaced is what Body gives when the copy was replaced between the
	// lookup that described it and the read: the bytes on disk are no longer
	// the ones this page's Meta describes, and bytes that Meta does not
	// describe are worse than no bytes. A caller that sees it looks the page
	// up again, which costs one Stat: the new copy is held.
	ErrReplaced = errors.New("cache: the copy was replaced since it was looked up")
)

// UpstreamStatusError is an upstream that answered a fill or a page with a
// status the engine does not act on: neither a 200, a 304, a 404 nor a 410.
// It is the cause a failed lookup wraps with ErrUpstream, and the Err of a
// failed fill's Outcome, so that a format that must tell a refusal from an
// outage can: the hf format answers a gated repo's 401 as GatedRepo and an
// unreachable Hub as a 502 (AI spec §8.1; the review of Plan U, U-I2). A
// page's status is the one the format's Status function gave.
type UpstreamStatusError struct {
	Upstream string
	Key      string
	Status   int
	Header   http.Header // the answer's headers, read-only
}

func (e *UpstreamStatusError) Error() string {
	return fmt.Sprintf("cache: %s answered %d for %s", e.Upstream, e.Status, e.Key)
}

// upstreamFailed is the error of a lookup that stops with nothing held:
// ErrUpstream, wrapping what failed when it is known, so that errors.Is
// finds both (the review of Plan U, U-I3).
func upstreamFailed(cause error) error {
	if cause == nil {
		return ErrUpstream
	}
	return fmt.Errorf("%w: %w", ErrUpstream, cause)
}

// Outcome describes one answered request, for the logs, the metrics and
// the tallies.
type Outcome struct {
	Result   Result
	Status   int    // HTTP status sent to the client
	Upstream string // the upstream that answered, if one did
	Bytes    int64  // body bytes sent to the client
	// Err is why the engine failed a fill it had started, when it failed on
	// the upstream's side: the fill's error, which wraps an
	// *UpstreamStatusError when the upstream answered with a status. Only a
	// format that decides its own answer reads it; the counting does not.
	Err error

	// abort asks the entry point to drop the connection once the request is
	// counted: the body could not be delivered whole, and the client must
	// see a broken transfer, never a short file that looks complete.
	abort bool
}

// Aborted reports whether the body could not be delivered whole and the
// connection was dropped. A request log must be able to tell that apart from
// a 200 that was delivered.
func (o Outcome) Aborted() bool { return o.abort }

// Page is a small document that a format parses before it answers: a pypi
// project page, as the upstream sent it.
type Page struct {
	Meta     *store.Meta
	Upstream *config.Upstream
	Result   Result // Hit, Miss or Stale
	Asked    bool   // the upstream was asked during the call that returned this page

	once sync.Once
	read func() ([]byte, error) // nil when the bytes are already here
	body []byte
	err  error

	// open streams a page the store holds (Open); nil when the bytes are
	// already here.
	open func() (io.ReadCloser, error)
}

// Body returns the bytes of the page. A page that the store holds is read on
// the first call and not before: a format that keeps rendered pages usually
// needs no more than Meta.FetchedAt to know that its own copy is current, and
// a copy that went away between the lookup and this call gives an error.
//
// For a page an upstream has just sent, the slice is the very one every
// follower of the same request receives: it is read-only.
// copy gives one caller of a shared request its own value, so that what it
// does with Result or Asked is nobody else's business. The bytes behind body
// are still shared, and still read-only. It is only used for a page an
// upstream just sent, whose body is already there.
func (p *Page) copy() *Page {
	m := *p.Meta
	return &Page{Meta: &m, Upstream: p.Upstream, Result: p.Result, Asked: p.Asked, body: p.body}
}

func (p *Page) Body() ([]byte, error) {
	p.once.Do(func() {
		if p.read != nil {
			p.body, p.err = p.read()
		}
	})
	return p.body, p.err
}

// Open returns the bytes of the page as a stream, for a caller that reads
// them once and keeps nothing (maven spec §4.2, a checksum computed over the
// page): a page the store holds is read from the store as it is there,
// whatever its size, rather than into memory up to upstream.MaxPage, and a
// page an upstream has just sent is read from the bytes already here. The
// caller closes it. A copy that went away since the lookup gives
// ErrReplaced, as Body does. On a held page, Open reopens the store on
// every call and may return ErrReplaced even when Body already returned the
// older bytes.
func (p *Page) Open() (io.ReadCloser, error) {
	if p.open != nil {
		return p.open()
	}
	b, err := p.Body()
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

// counts turns an outcome into the tallies of spec §9.1. Bytes count as
// served from the cache for a hit or a stale answer, and as served from the
// upstream for a miss or a pass-through. A request with no result counts as
// a request and nothing else, so that it leaves the hit ratio alone.
func (o Outcome) counts() metrics.Counts {
	c := metrics.Counts{ClientRequests: 1}
	switch o.Result {
	case Hit:
		c.Hits, c.BytesFromCache = 1, o.Bytes
	case Stale:
		c.Stale, c.BytesFromCache = 1, o.Bytes
	case Miss:
		c.Misses, c.BytesFromUpstream = 1, o.Bytes
	case Passthrough:
		c.Passthrough, c.BytesFromUpstream = 1, o.Bytes
	case NotFound:
		c.NotFound = 1
	case Refused:
		c.Denied = 1
	case Failed:
		c.Errors = 1
	}
	return c
}

// Record counts one answered request of a repo: the tallies, the duration
// histogram, and the hook of Options.OnRequest, which is where a request log
// hangs. The engine calls it for the responses it writes itself; a format
// calls it for the documents it renders (pages), with the result the lookup
// gave it. A repo that is not in the configuration is ignored.
func (e *Engine) Record(r *http.Request, repo string, o Outcome, took time.Duration) {
	if e.cfg.Repo(repo) == nil {
		return
	}
	e.tallies.Add(repo, o.counts())
	if w := e.writes[repo]; w != nil {
		switch o.Result {
		case Published:
			w[0].Add(1)
		case Deleted:
			w[1].Add(1)
		}
	}
	result := string(o.Result)
	if result == "" {
		result = noResult
	}
	e.m.duration.Observe(took.Seconds(), repo, result)
	if e.onRequest != nil {
		e.onRequest(r, repo, o, took)
	}
}
