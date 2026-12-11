package cache

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// The two count types convert into each other: the statistics worker stores
// the tallies as index rows.
var _ = index.Counters(metrics.Counts{})

// errLookAgain says that the store changed under a caller: what it saw is
// one version old, and it must look again before anything is downloaded.
var errLookAgain = errors.New("cache: look at the store again")

// Indexer is the part of the index that the engine writes to. An index
// write error is logged and counted; it never fails a client request
// (spec §9.2).
type Indexer interface {
	Upsert(row index.Row) error
	Delete(repo, upstream, key string) error
}

// Options are what the engine is built from. Logger, Now and OnRequest can
// be nil.
type Options struct {
	Config   *config.Config
	Store    store.Store
	Index    Indexer
	Registry *metrics.Registry
	Tallies  *metrics.Tallies
	Events   *metrics.Events
	Logger   *slog.Logger
	Now      func() time.Time
	// OnRequest is called once per answered request, with the arguments of
	// Record: it is where a request log hangs.
	OnRequest func(r *http.Request, repo string, o Outcome, took time.Duration)
}

// Engine is the cache engine of spec §6.
type Engine struct {
	cfg       *config.Config
	store     store.Store
	index     Indexer
	tallies   *metrics.Tallies
	events    *metrics.Events
	log       *slog.Logger
	now       func() time.Time
	onRequest func(r *http.Request, repo string, o Outcome, took time.Duration)
	m         engineMetrics

	clients    map[clientKey]*upstream.Client
	slots      map[clientKey]chan struct{} // max_downloads per upstream
	pageSlots  chan struct{}               // maxPageFlights, engine-wide
	negative   *negative
	unstorable *negative // the paths of spec §4.3, which are proxied
	keys       *keyLocks
	pkgs       *lockMap[packageKey] // the package locks of hosted repos (PackageLock)
	stamps     *Stamps
	// writes counts the Published and Deleted results per repo, which the
	// tallies have no column for (they are the proxy's figures, stored as
	// index rows): the map is built once for the configured repos and never
	// grows.
	writes  map[string]*[2]atomic.Int64
	lowDisk atomic.Bool

	ctx    context.Context // the life of the engine: fills hang on it, never on a client
	cancel context.CancelFunc
	wg     sync.WaitGroup // running fills

	mu       sync.Mutex
	closed   bool // no new work is started once Close began
	fills    map[store.ID]*fill
	flights  map[store.ID]*flight
	confirms map[store.ID]*flight // the HEADs of confirmBlob, by blob reference
}

type clientKey struct{ repo, upstream string }

type engineMetrics struct {
	duration     *metrics.Histogram
	inFlight     *metrics.Gauge
	coalesced    *metrics.Counter
	hashMismatch *metrics.Counter
	negativeHits *metrics.Counter
	indexErrors  *metrics.Counter
}

// New builds the engine and one upstream client per upstream of every repo.
func New(o Options) (*Engine, error) {
	if o.Config == nil || o.Store == nil || o.Index == nil || o.Registry == nil || o.Tallies == nil || o.Events == nil {
		return nil, errors.New("cache: Config, Store, Index, Registry, Tallies and Events are required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	e := &Engine{
		cfg: o.Config, store: o.Store, index: o.Index, tallies: o.Tallies, events: o.Events,
		log: o.Logger, now: o.Now, onRequest: o.OnRequest,
		clients: map[clientKey]*upstream.Client{}, slots: map[clientKey]chan struct{}{},
		pageSlots: make(chan struct{}, maxPageFlights),
		negative:  newNegative(negativeEntries), unstorable: newNegative(unstorableEntries),
		keys: newKeyLocks(), pkgs: newLockMap[packageKey](), stamps: newStamps(),
		writes: map[string]*[2]atomic.Int64{},
		fills:  map[store.ID]*fill{}, flights: map[store.ID]*flight{}, confirms: map[store.ID]*flight{},
	}
	e.ctx, e.cancel = context.WithCancel(context.Background())
	for _, repo := range o.Config.Repos {
		e.writes[repo.Name] = new([2]atomic.Int64)
	}
	um := upstream.NewMetrics(o.Registry)
	for _, repo := range o.Config.Repos {
		for _, up := range repo.Upstreams {
			c, err := upstream.New(repo.Name, up, o.Config.Egress, upstream.Options{
				Metrics: um, Tallies: o.Tallies, Events: o.Events, Logger: o.Logger, Now: o.Now,
			})
			if err != nil {
				return nil, err
			}
			k := clientKey{repo.Name, up.Name}
			e.clients[k] = c
			e.slots[k] = make(chan struct{}, up.MaxDownloads)
		}
	}
	e.registerMetrics(o.Registry)
	return e, nil
}

func (e *Engine) registerMetrics(r *metrics.Registry) {
	e.m = engineMetrics{
		duration:     r.Histogram("kissmirror_client_request_duration_seconds", "Time to answer client requests.", metrics.DurationBuckets, "repo", "result"),
		inFlight:     r.Gauge("kissmirror_downloads_in_flight", "Downloads from upstreams in progress.", "repo"),
		coalesced:    r.Counter("kissmirror_download_readers_coalesced_total", "Requests that joined a download, a page request or a blob confirmation already in progress.", "repo"),
		hashMismatch: r.Counter("kissmirror_hash_mismatch_total", "Downloads discarded because their hash was not the expected one.", "repo", "upstream"),
		negativeHits: r.Counter("kissmirror_negative_cache_hits_total", "Lookups answered by the negative cache.", "repo"),
		indexErrors:  r.Counter("kissmirror_index_write_errors_total", "Index writes that failed."),
	}
	r.Func("kissmirror_negative_cache_entries", "Entries of the negative cache.", "gauge", nil, func() []metrics.Sample {
		return []metrics.Sample{{Value: float64(e.negative.Len())}}
	})
	// Every configured repo has its series from the start, so that a
	// dashboard draws it before its first request.
	for _, repo := range e.cfg.Repos {
		e.m.inFlight.Set(0, repo.Name)
	}
	// The client counters are read from the tallies at scrape time: one set
	// of counters feeds the endpoint, the statistics and the dashboard.
	results := []Result{Hit, Miss, Stale, NotFound, Passthrough, Refused, Failed, Published, Deleted}
	r.Func("kissmirror_client_requests_total", "Client requests, by result.", "counter", []string{"repo", "format", "result"}, func() []metrics.Sample {
		counts := e.tallies.Snapshot()
		var out []metrics.Sample
		for _, repo := range e.cfg.Repos {
			c := counts[repo.Name]
			by := map[Result]int64{Hit: c.Hits, Miss: c.Misses, Stale: c.Stale, NotFound: c.NotFound, Passthrough: c.Passthrough, Refused: c.Denied, Failed: c.Errors}
			if w := e.writes[repo.Name]; w != nil {
				by[Published], by[Deleted] = w[0].Load(), w[1].Load()
			}
			for _, result := range results {
				out = append(out, metrics.Sample{Labels: []string{repo.Name, repo.Format, string(result)}, Value: float64(by[result])})
			}
		}
		return out
	})
	r.Func("kissmirror_client_response_bytes_total", "Body bytes sent to clients, by source.", "counter", []string{"repo", "source"}, func() []metrics.Sample {
		counts := e.tallies.Snapshot()
		var out []metrics.Sample
		for _, repo := range e.cfg.Repos {
			c := counts[repo.Name]
			out = append(out,
				metrics.Sample{Labels: []string{repo.Name, "cache"}, Value: float64(c.BytesFromCache)},
				metrics.Sample{Labels: []string{repo.Name, "upstream"}, Value: float64(c.BytesFromUpstream)})
		}
		return out
	})
}

// Close refuses new work, cancels the downloads in progress and waits for
// them to end. The idle connections to the upstreams go with them: nothing
// the engine opened outlives it.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	e.mu.Unlock()
	e.cancel()
	e.wg.Wait()
	for _, c := range e.clients {
		c.CloseIdle()
	}
}

// Go runs fn in the background on the engine's context, and Close cancels
// it and waits for it: work a request starts and does not wait for, such as
// a format's whole-file fill behind a Range, ends with the engine instead of
// outliving it. Once the engine is closed it runs nothing and reports false.
func (e *Engine) Go(fn func(ctx context.Context)) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return false
	}
	e.wg.Add(1)
	go func() {
		defer e.wg.Done()
		fn(e.ctx)
	}()
	return true
}

// Repo returns the enabled repo of that name, or nil.
func (e *Engine) Repo(name string) *config.Repo { return e.cfg.Repo(name) }

// Stamps returns the batch of access stamps, which the statistics worker
// drains into the index.
func (e *Engine) Stamps() *Stamps { return e.stamps }

// SetLowDisk switches the engine to pass-through for what it does not hold:
// a full disk must slow builds down, never break them (spec §10). Each change
// is announced, because it changes what the cache does.
//
// The engine sets the flag itself when a download fails with ENOSPC, before
// any watcher noticed; nothing in the engine ever clears it. Only the disk
// watch does, and it must look at free inodes as well as at free bytes
// (store.Usage reports both), or the flag flaps and every round raises two
// events.
func (e *Engine) SetLowDisk(low bool) {
	if e.lowDisk.Swap(low) == low {
		return
	}
	if low {
		e.event("warn", "", "", "the disk is nearly full: what is not held is proxied, not cached")
	} else {
		e.event("info", "", "", "the disk has room again: downloads are cached once more")
	}
}

func (e *Engine) client(repo string, up *config.Upstream) *upstream.Client {
	return e.clients[clientKey{repo, up.Name}]
}

// Delete removes an object and its index row, under the object's lock. It
// is how cleanup and purge delete, so that they never race a commit.
func (e *Engine) Delete(ctx context.Context, id store.ID) error {
	defer e.keys.Lock(id)()
	if err := e.store.Delete(ctx, id); err != nil {
		return err
	}
	e.indexed("delete", id, e.index.Delete(id.Repo, id.Upstream, id.Key))
	return nil
}

// DeleteRowIfGone removes the index row of an object that is no longer in
// the store, and reports whether it did. It is reconcile's delete: the row is
// a ghost, but the check and the delete must happen under the object's lock,
// or a commit that lands between them loses the row of a live object until
// the next weekly pass.
//
// An object that is there but does not carry its sidecar's stamp keeps its
// row: the file is on disk and takes room, `index restamp` repairs it, and
// the next fill upserts the row anyway.
func (e *Engine) DeleteRowIfGone(ctx context.Context, id store.ID) (bool, error) {
	defer e.keys.Lock(id)()
	switch _, err := e.store.Stat(ctx, id); {
	case err == nil, errors.Is(err, store.ErrNotDescribed):
		return false, nil
	case !errors.Is(err, store.ErrNotFound):
		return false, err
	}
	if err := e.index.Delete(id.Repo, id.Upstream, id.Key); err != nil {
		return false, err
	}
	return true, nil
}

// Invalidate makes the next lookup of an object ask the upstream again, and
// keeps the copy for outages (spec §11.2).
func (e *Engine) Invalidate(ctx context.Context, id store.ID) error {
	defer e.keys.Lock(id)()
	m, err := e.store.Stat(ctx, id)
	if err != nil {
		return err
	}
	m.CheckedAt = time.Time{}
	return e.store.PutMeta(ctx, id, m)
}

// What a registry said about a digest before a link (confirmBlob).
type blobConfirmation int

const (
	blobUnknown   blobConfirmation = iota // nothing held to link, or no clear answer: fill as for any miss
	blobConfirmed                         // held, and this repo's registry has it: link
	blobRefused                           // held, and this repo's registry does not have it for us: not found
)

// confirmBlob asks this repo's registry, with a HEAD, whether it has the
// blob of hex, when the store holds bytes that a link could reuse (auth spec
// §16, amendment C1). The shared tree is filled by every repo: without the
// question, a reader of one repo would get by digest a layer that only a
// closed repo, or another registry, brought in. The bytes are still never
// downloaded twice; only the reference waits for the registry's word.
//
// 200 confirms. 404, 410 and 403 are the registry saying no to this repo,
// whatever it holds elsewhere: not found here. Anything else, the breaker, a
// network failure, a 5xx, a client that left, is no answer, and the request
// goes the ordinary way, whose fill meets the same registry. So is a 401
// (auth spec §18): ECR Public answers 401 to every HEAD on a blob, token or
// not, and serves the GET; the fill's GET carries the same credentials, so a
// registry that does refuse this repo refuses the download too.
//
// Concurrent confirmations of one reference share one HEAD, as concurrent
// misses share one download (step-1 spec §6.6): the HEAD is a flight, like
// a page's (flight.go), that runs on the engine's context, so a client that
// leaves does not fail the others. Nothing is kept once it lands: the next
// request finds the reference linked, or asks again.
func (e *Engine) confirmBlob(ctx context.Context, c *upstream.Client, id store.ID, rawurl, hex string) blobConfirmation {
	held, err := e.store.HasBlob(ctx, hex)
	if err != nil {
		e.log.Warn("blob not looked up", "id", id.String(), "err", err)
		return blobUnknown
	}
	if !held {
		return blobUnknown
	}
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return blobUnknown
	}
	fl := e.confirms[id]
	leader := fl == nil
	if leader {
		// Nobody is asking, and the caller may have looked a moment too
		// early: a reference linked or committed since is there to serve,
		// and a download of it in progress is joined the ordinary way, since
		// it meets the same registry. Neither needs the question.
		if e.fills[id] != nil {
			e.mu.Unlock()
			return blobUnknown
		}
		if _, err := e.store.Stat(e.ctx, id); err == nil {
			e.mu.Unlock()
			return blobConfirmed
		}
		fl = &flight{done: make(chan struct{})}
		e.confirms[id] = fl
		e.wg.Add(1)
	} else {
		e.m.coalesced.Inc(id.Repo)
	}
	e.mu.Unlock()

	if leader {
		go func() {
			defer e.wg.Done()
			e.askBlob(fl, c, id, rawurl)
			e.mu.Lock()
			delete(e.confirms, id)
			e.mu.Unlock()
			close(fl.done)
		}()
	}
	select {
	case <-fl.done:
	case <-ctx.Done():
		return blobUnknown
	}
	switch fl.status {
	case http.StatusOK:
		return blobConfirmed
	case http.StatusNotFound, http.StatusGone, http.StatusForbidden:
		return blobRefused
	}
	return blobUnknown
}

// askBlob sends the HEAD of a confirmation flight and records the status,
// or the failure. It is bounded like a page request.
//
// A registry may redirect the HEAD of a blob, like its GET, to a storage
// back end on another host, whose signed URL can well answer 403 to a HEAD
// it was not signed for. Such a 401, 403, 404 or 410 is not the registry
// saying no, so only the upstream's own host can refuse; another host's
// refusal is recorded as no answer, and the fill's GET decides (auth spec
// §16, C1; task review). A 200 confirms from any host: the registry sent
// the HEAD there because it has the blob.
func (e *Engine) askBlob(fl *flight, c *upstream.Client, id store.ID, rawurl string) {
	ctx, cancel := context.WithTimeout(e.ctx, pageTimeout)
	defer cancel()
	resp, err := c.FetchBlob(ctx, http.MethodHead, rawurl, nil)
	if err != nil {
		fl.err = err
		return
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		e.log.Debug("blob confirmation: the registry answered 401 to the HEAD, the fill decides", "id", id.String())
	case http.StatusNotFound, http.StatusGone, http.StatusForbidden:
		if !c.OwnHost(resp.Request.URL) {
			e.log.Debug("blob confirmation: a redirect target refused the HEAD, the fill decides", "id", id.String(), "status", resp.StatusCode)
			return
		}
		e.log.Debug("reference not linked: the registry does not have it", "id", id.String(), "status", resp.StatusCode)
	}
	fl.status = resp.StatusCode
}

// linkBlob gives id, a blob reference that is not held, a sidecar of its own
// when the store already holds the blob's bytes, whichever repo and upstream
// brought them (OCI spec §6.1): nothing is downloaded. It indexes the new
// reference like a commit, under the object's lock, and reports whether the
// reference is there now. store.ErrNotFound, a blob the store does not have,
// is the ordinary answer and says nothing; any other failure is logged, and
// the caller downloads as if nothing were held.
//
// m is built like the Meta of a commit, with Size 0: the store fills in the
// size of the blob it holds, and the identifier fields.
func (e *Engine) linkBlob(ctx context.Context, id store.ID, m *store.Meta) bool {
	defer e.keys.Lock(id)()
	if _, err := e.store.Stat(ctx, id); err == nil {
		return true // a concurrent request linked it first
	}
	if err := e.store.LinkBlob(ctx, id, m); err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			e.log.Warn("reference not linked", "id", id.String(), "err", err)
		}
		return false
	}
	e.indexed("upsert", id, e.index.Upsert(index.RowFromMeta(m, e.now())))
	e.log.Debug("reference linked", "id", id.String())
	return true
}

// commit stores a finished temporary file and indexes it, under the
// object's lock.
func (e *Engine) commit(ctx context.Context, id store.ID, tmp *os.File, m *store.Meta) error {
	defer e.keys.Lock(id)()
	if err := e.store.Commit(ctx, id, tmp, m); err != nil {
		return err
	}
	e.indexed("upsert", id, e.index.Upsert(index.RowFromMeta(m, e.now())))
	return nil
}

// confirm records that the upstream confirmed a held object (a 304). A
// sidecar that cannot be rewritten is left alone: the object is still good,
// it will only be asked about again sooner.
//
// The caller's Meta is never touched: the stamp is moved on a copy, so that a
// rewrite that failed leaves no sidecar in memory that the store disagrees
// with. What the store holds is read back where it is needed (page.go).
func (e *Engine) confirm(ctx context.Context, id store.ID, m *store.Meta) {
	defer e.keys.Lock(id)()
	c := *m
	c.CheckedAt = e.now()
	if err := e.store.PutMeta(ctx, id, &c); err != nil && !errors.Is(err, store.ErrNotFound) {
		e.log.Warn("sidecar not refreshed", "id", id.String(), "err", err)
	}
}

// indexed logs and counts an index write error.
func (e *Engine) indexed(op string, id store.ID, err error) {
	if err != nil {
		e.m.indexErrors.Inc()
		e.log.Warn("index write failed", "op", op, "id", id.String(), "err", err)
	}
}

func (e *Engine) event(level, repo, up, format string, args ...any) {
	e.events.Add(metrics.Event{Level: level, Repo: repo, Upstream: up, Message: fmt.Sprintf(format, args...)})
}

// The engine's two tables of work in progress hold the types below. Their
// behaviour lives in fill.go and flight.go.

// source says where a fill gets its bytes and how they are described.
type source struct {
	client *upstream.Client
	url    string
	name   string      // what the negative cache is keyed on; empty for immutable files
	want   expected    // the hash the index gives, the zero value for none
	held   *store.Meta // the copy held, for a conditional request; nil for none
	meta   store.Meta  // Kind, Name and the default ContentType of the object

	// verifier is the format's check of the bytes in place of want (apk
	// spec §6); nil for none. A source has one or the other, never both.
	verifier Verifier

	// What the OCI format adds (OCI spec §6.1, §6.2, §7.2).
	blob   bool        // fetched with FetchBlob, whose redirects may go to any https host
	header http.Header // headers of the upstream request: the Accept of a manifest
	// narrow says that header asks for less than the object can be: a
	// manifest asked with the client's own Accept, whose 404 can mean "not in
	// the media types that client lists" (review 1, F7). Such a 404 is not
	// remembered under name; a 200 still clears the entry.
	narrow bool
}

// fill is one download (spec §6.6). It belongs to no client: it runs on the
// engine's context, writes to a temporary file and publishes its progress.
// Every requester, the first included, is a reader of that file.
type fill struct {
	id  store.ID
	src source

	mu   sync.Mutex
	cond *sync.Cond // broadcast on every change below

	// Known once the upstream answered:
	started bool
	status  int // 200, 304, 404 or 410; 0 with err set when the upstream failed
	header  http.Header
	size    int64 // the upstream's Content-Length, -1 when unknown

	// Progress of a 200:
	rd      *os.File // the one descriptor every reader reads through, with ReadAt
	written int64
	done    bool
	err     error
	// verified says that the bytes matched the expected hash, or that the
	// format's verifier accepted them (apk spec §6). Until then a
	// reader is not handed the last byte of a body whose length was declared,
	// so that a body that fails the check is never received whole
	// (servable).
	verified bool

	// refs counts the requests that hold the fill. It is taken with the
	// engine's table locked, so a request that found the fill can always
	// read its bytes: rd stays open until the fill is over and the last
	// holder let go, whether the file was committed, discarded, or could
	// not be stored at all.
	refs int
}

// flight is one request for a page, shared by every caller that wants the
// same page at the same time (spec §6.6, last paragraph), or one HEAD of
// confirmBlob, shared the same way; that one sets only status or err.
type flight struct {
	done   chan struct{}
	status int
	header http.Header // the answer's headers, whatever the status
	page   *Page       // for a 200
	err    error
}
