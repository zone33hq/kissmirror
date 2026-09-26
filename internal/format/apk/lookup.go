package apk

import (
	"container/list"
	"context"
	"errors"
	"io"
	"sync"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// genKey names the index of one directory as one upstream of one repo
// serves it: dir is the path before APKINDEX.tar.gz, "" or a path without
// its trailing "/".
type genKey struct{ repo, upstream, dir string }

// maxGenerations is how many generations of one index a repo keeps as
// candidates (apk spec §4.2): the ones served since start, newest first.
const maxGenerations = 8

// maxDirs bounds the registry. Alpine's layout is a directory per branch,
// section and architecture, a few hundred a busy instance serves; past this
// many the directory noted longest ago is forgotten, and its next package
// miss is proxied until a client runs apk update again.
const maxDirs = 4096

// registry is the generations of each index the format served (apk spec
// §4.2), by the sha256 of its stored bytes. It is empty after a start until
// the clients run apk update again; until then a package-file miss is
// proxied uncached (§4.4 step 5), and a hit is served as ever.
type registry struct {
	mu   sync.Mutex
	seq  uint64
	dirs map[genKey]*genList
	// byDir holds the same entries by directory, for inDir, which every
	// package request asks.
	byDir map[string]map[genKey]*genList
}

type genList struct {
	sums []string // newest first
	seq  uint64   // when it was noted last, to find the oldest past maxDirs
	// marks counts the index requests whose mark (serveIndex) holds an
	// entry that no serve from its upstream confirmed yet: the last mark
	// taken back removes it, whatever a lookup noted meanwhile. 0 is an
	// entry confirmed, or noted without a mark.
	marks int
}

func newRegistry() *registry {
	return &registry{dirs: map[genKey]*genList{}, byDir: map[string]map[genKey]*genList{}}
}

// served records that an index was served, whatever its bytes: the
// directory's lookups then read the generation the store holds (lookup).
// It confirms a mark.
func (g *registry) served(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.list(k).marks = 0
}

// mark is called before the serve (serveIndex): it reports whether this
// request marked the index, not confirmed until now, so that the caller can
// take the mark back. Concurrent requests for an index not confirmed yet
// each mark it: a serve that failed does not take the entry from under one
// still streaming.
//
// A mark never evicts a directory the registry knows: any request for an
// index marks, whether the index exists or not, so evicting for one would
// let requests for made-up paths empty a full registry. A full registry
// marks nothing; the index is noted after its serve (noteServed), which
// evicts as a serve always did.
func (g *registry) mark(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		if l.marks == 0 {
			return false
		}
		l.marks++
		return true
	}
	if len(g.dirs) >= maxDirs {
		return false
	}
	g.list(k).marks = 1
	return true
}

// unmark takes back a mark whose serve did not come from that upstream: the
// index is forgotten with its last mark, unless a serve from that upstream
// confirmed it meanwhile. A generation a lookup noted under the mark does
// not keep it: that is a copy the store held from before, which the client
// was not served.
func (g *registry) unmark(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil && l.marks > 0 {
		if l.marks--; l.marks == 0 {
			g.remove(k)
		}
	}
}

// known reports whether an index was served since start.
func (g *registry) known(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.dirs[k] != nil
}

// entry returns the registry entry for a key, or nil if not known. It captures
// the identity for use with noteIf and dropIf, which prevent re-creation races
// with serveIndex's unmark.
func (g *registry) entry(k genKey) (*genList, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		return l, true
	}
	return nil, false
}

// list returns the entry of an index, made and marked as used now. Past
// maxDirs the entry used longest ago is forgotten. g.mu is held.
func (g *registry) list(k genKey) *genList {
	g.seq++
	l := g.dirs[k]
	if l == nil {
		l = &genList{}
		g.dirs[k] = l
		if g.byDir[k.dir] == nil {
			g.byDir[k.dir] = map[genKey]*genList{}
		}
		g.byDir[k.dir][k] = l
		if len(g.dirs) > maxDirs {
			var oldest genKey
			var at uint64
			for dk, dl := range g.dirs {
				if dk != k && (at == 0 || dl.seq < at) {
					oldest, at = dk, dl.seq
				}
			}
			g.remove(oldest)
		}
	}
	l.seq = g.seq
	return l
}

// remove forgets an entry. g.mu is held.
func (g *registry) remove(k genKey) {
	delete(g.dirs, k)
	if m := g.byDir[k.dir]; m != nil {
		delete(m, k)
		if len(m) == 0 {
			delete(g.byDir, k.dir)
		}
	}
}

// note records a generation of an index the mirror served: it becomes the
// newest of its directory, and one past maxGenerations is forgotten.
func (g *registry) note(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.list(k)
	for i, s := range l.sums {
		if s == sum {
			copy(l.sums[1:i+1], l.sums[:i])
			l.sums[0] = sum
			return
		}
	}
	l.sums = append([]string{sum}, l.sums...)
	if len(l.sums) > maxGenerations {
		l.sums = l.sums[:maxGenerations]
	}
}

// noteIf records a generation only if the entry is still the same identity a
// lookup captured: prevents re-creation after serveIndex's unmark. Returns
// whether the note was recorded.
func (g *registry) noteIf(k genKey, l *genList, sum string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dirs[k] != l {
		return false
	}
	for i, s := range l.sums {
		if s == sum {
			copy(l.sums[1:i+1], l.sums[:i])
			l.sums[0] = sum
			return true
		}
	}
	l.sums = append([]string{sum}, l.sums...)
	if len(l.sums) > maxGenerations {
		l.sums = l.sums[:maxGenerations]
	}
	return true
}

// of returns the generations of an index, newest first.
func (g *registry) of(k genKey) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		return append([]string(nil), l.sums...)
	}
	return nil
}

// drop forgets an index: the store no longer holds it (§4.4 step 2).
func (g *registry) drop(k genKey) {
	g.mu.Lock()
	g.remove(k)
	g.mu.Unlock()
}

// dropIf forgets an index only if the entry is still the same identity a
// lookup captured: prevents dropping an entry noteServed re-created.
func (g *registry) dropIf(k genKey, l *genList) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dirs[k] == l {
		g.remove(k)
	}
}

// forget drops one generation of an index: the store holds other bytes now,
// and the table of these was never read.
func (g *registry) forget(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.dirs[k]; l != nil {
		for i, s := range l.sums {
			if s == sum {
				l.sums = append(l.sums[:i:i], l.sums[i+1:]...)
				return
			}
		}
	}
}

// inDir returns the generations of every index of a directory, whichever
// repo and upstream served it: what PackageName looks a key up in.
func (g *registry) inDir(dir string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, l := range g.byDir[dir] {
		out = append(out, l.sums...)
	}
	return out
}

// lookups is the LRU of apk spec §4.4 step 2: the tables of the indexes
// read, keyed by the sha256 of the index's bytes, so that an entry never
// goes stale (a new generation is a new key). It is bounded by
// apk.index_cache, counted as the bytes of the file names, names,
// architectures, sizes and checksums it holds: the process takes two to
// three times that, for the maps' own overhead. Loads of one index by
// concurrent requests are shared: a large index is parsed once.
//
// An index whose bytes do not parse is remembered too, by the same key, so
// that each package miss of its directory does not inflate it again only to
// fail the same way: at most maxUnreadable of them, forgotten all at once
// past that. An index larger than the cache is also remembered, so a later
// miss does not re-inflate it.
type lookups struct {
	mu         sync.Mutex
	max        int64
	used       int64
	order      *list.List // front is the most recently used; values are *lookupEntry
	items      map[string]*list.Element
	loading    map[string]*loadCall
	unreadable map[string]error
	oversize   map[string]error
}

// maxUnreadable bounds the indexes remembered as unreadable: a few per
// directory the registry holds.
const maxUnreadable = 1024

// unreadable is an index whose bytes do not parse (apk spec §4.3): the same
// bytes fail the same way, so the failure is kept by their sha256.
type unreadable struct{ err error }

func (u unreadable) Error() string { return u.err.Error() }
func (u unreadable) Unwrap() error { return u.err }

// errOversize is an index larger than apk.index_cache: the lookup that
// parsed it answers from that table once, but the table itself is kept
// nowhere, in the LRU or otherwise, so every package of that index is
// proxied as unlisted from the next miss on. It is remembered alongside
// unreadable, by the index's sha256, so a miss after the first does not
// re-inflate it only to find the same result.
var errOversize = unreadable{errors.New("apk: the index is larger than apk.index_cache and cannot be kept in memory")}

type lookupEntry struct {
	sum  string
	t    table
	cost int64
}

type loadCall struct {
	done chan struct{}
	t    table
	err  error
}

func newLookups(max int64) *lookups {
	return &lookups{max: max, order: list.New(), items: map[string]*list.Element{}, loading: map[string]*loadCall{}, unreadable: map[string]error{}, oversize: map[string]error{}}
}

// get returns the table of an index, if it is held.
func (c *lookups) get(sum string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[sum]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lookupEntry).t, true
}

// peek is get without making the table the most recently used: what
// PackageName asks, which must not keep a table in memory by itself.
func (c *lookups) peek(sum string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[sum]; ok {
		return el.Value.(*lookupEntry).t, true
	}
	return nil, false
}

// load returns the table of an index, from the LRU or from fn, which runs
// once for every caller that asks while it runs. An index fn found
// unreadable or oversize gives that error again without running fn. A waiter
// that leaves via context cancellation returns the context error.
func (c *lookups) load(ctx context.Context, sum string, fn func() (table, int64, error)) (table, error) {
	c.mu.Lock()
	if el, ok := c.items[sum]; ok {
		c.order.MoveToFront(el)
		c.mu.Unlock()
		return el.Value.(*lookupEntry).t, nil
	}
	if err := c.unreadable[sum]; err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if err := c.oversize[sum]; err != nil {
		c.mu.Unlock()
		return nil, err
	}
	if call := c.loading[sum]; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.t, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &loadCall{done: make(chan struct{})}
	c.loading[sum] = call
	c.mu.Unlock()

	t, cost, err := fn()
	call.t, call.err = t, err

	c.mu.Lock()
	delete(c.loading, sum)
	if err == nil {
		c.put(sum, t, cost)
	}
	if errors.As(err, new(unreadable)) {
		if len(c.unreadable) >= maxUnreadable {
			clear(c.unreadable)
		}
		c.unreadable[sum] = err
	}
	c.mu.Unlock()
	close(call.done)
	return t, err
}

// put keeps a table, evicting the least recently used ones past the bound.
// A table larger than the whole bound is used once, by the requests that
// loaded it, and not kept: it is remembered as oversize instead, so every
// later miss of that index is proxied too, not parsed again. c.mu is held.
func (c *lookups) put(sum string, t table, cost int64) {
	if cost > c.max {
		// Remember this index as oversize so later lookups do not re-inflate it.
		if len(c.oversize) >= maxUnreadable {
			clear(c.oversize)
		}
		c.oversize[sum] = errOversize
		return
	}
	c.items[sum] = c.order.PushFront(&lookupEntry{sum: sum, t: t, cost: cost})
	c.used += cost
	for c.used > c.max {
		last := c.order.Back()
		e := last.Value.(*lookupEntry)
		c.order.Remove(last)
		delete(c.items, e.sum)
		c.used -= e.cost
	}
}

// match is where a package file is found (§4.4 step 3): the upstream whose
// index listed it, the URL to fetch, and the entry to verify it against.
type match struct {
	up  *config.Upstream
	url string
	e   entry
}

// errGone is a generation whose bytes the store no longer holds: the index
// was revalidated to newer bytes since, and the table of these was never
// read, or has left the LRU. An older generation is a lookup source only
// while its table is held (§4.4): parsing each generation as it is served
// would cost a parse per index change. It is not a failure, and raises no
// event.
var errGone = errors.New("apk: that generation of the index is no longer held")

// lookup is steps 1 to 3 of §4.4: over the repo's upstreams in order, the
// generations served of the index of the file's directory, newest first;
// the first table that lists the file's name gives the match.
//
// The newest generation is the one the store holds: only a serve writes an
// index to the store, so for an index served since start the stored copy
// is the last one served. It is noted here, and not only when served,
// because a fill commits after its client was answered: a lookup that
// follows the apk update at once must find the bytes that update got.
//
// An upstream whose index the store no longer holds (cleanup evicted it,
// or an operator purged it) is dropped as a candidate: the generations
// noted for it are forgotten, and its clients run apk update again, which
// notes the index anew. Only a missing copy drops it: a client that left
// while its lookup waited, or a store that failed to open the copy, skips
// the upstream for this request and keeps what was noted.
func (h *repoHandler) lookup(ctx context.Context, l location) (match, bool) {
	for _, up := range h.repo.Upstreams {
		k := genKey{repo: h.repo.Name, upstream: up.Name, dir: l.dir}
		genl, ok := h.f.gens.entry(k)
		if !ok {
			continue
		}
		obj, m, err := h.storedIndex(ctx, up, l.dir)
		if errors.Is(err, cache.ErrNotFound) {
			h.f.gens.dropIf(k, genl)
			continue
		}
		if err != nil {
			continue
		}
		obj.Close()
		if !h.f.gens.noteIf(k, genl, m.SHA256) {
			continue
		}
		for _, sum := range h.f.gens.of(k) {
			t, err := h.table(ctx, up, l.dir, sum)
			if errors.Is(err, errGone) {
				h.f.gens.forget(k, sum)
				continue
			}
			if err != nil {
				if !errors.Is(err, context.Canceled) {
					h.f.events.add("index\x00"+h.repo.Name+"\x00"+sum, "warn", h.repo.Name, up.Name,
						"the index %s (sha256 %.12s) could not be read for package lookups (%v): the files it lists are proxied, not cached",
						indexPath(l.dir), sum, err)
				}
				continue
			}
			if e, ok := t[l.name]; ok {
				return match{up: up, url: up.URL + escapePath(l.path), e: e}, true
			}
		}
	}
	return match{}, false
}

// table returns the table of one generation of an index: from the LRU, else
// parsed from the store's copy when it is still that generation (§4.4 step
// 2). A lookup never fetches an index: the store's copy is what the last
// client was served.
func (h *repoHandler) table(ctx context.Context, up *config.Upstream, dir, sum string) (table, error) {
	if t, ok := h.f.lookups.get(sum); ok {
		return t, nil
	}
	// The load is shared by every request that needs this index: one that
	// leaves must not fail the others.
	ctxNoCancel := context.WithoutCancel(ctx)
	return h.f.lookups.load(ctx, sum, func() (table, int64, error) {
		return h.readIndex(ctxNoCancel, up, dir, sum)
	})
}

// readIndex parses the store's copy of an index, if it holds that
// generation. The copy is opened through the engine, whose Resolve here
// refuses to fetch: a copy that went is a candidate dropped, not a download.
func (h *repoHandler) readIndex(ctx context.Context, up *config.Upstream, dir, sum string) (table, int64, error) {
	obj, m, err := h.storedIndex(ctx, up, dir)
	switch {
	case errors.Is(err, cache.ErrNotFound):
		return nil, 0, errGone
	case err != nil:
		return nil, 0, err
	}
	defer obj.Close()
	if m.SHA256 != sum {
		return nil, 0, errGone
	}
	p := indexPath(dir)
	rd := &readFailure{r: obj}
	t, cost, unusable, err := parseIndex(rd, int64(len(sum)), h.f.lookups.max)
	switch {
	case err != nil && rd.err != nil:
		// The store failed to read the copy: the bytes may parse next time.
		return nil, 0, err
	case err != nil:
		return nil, 0, unreadable{err}
	}
	if unusable > 0 {
		h.f.events.add("unusable\x00"+h.repo.Name+"\x00"+sum, "info", h.repo.Name, up.Name,
			"the index %s (sha256 %.12s) lists %d packages with no size or no Q1 checksum: their files are proxied, not cached",
			p, sum, unusable)
	}
	return t, cost, nil
}

// storedIndex opens the copy of a directory's index the store holds for an
// upstream, through the engine, whose Resolve here refuses to fetch: a
// lookup never downloads an index, and a copy that went is
// cache.ErrNotFound.
//
// The fill of an index commits after its last byte went to the client, and
// apk asks for the packages right after reading it: a copy not in the store
// while a download of it is in progress is waited for (cache.Settle), and
// looked for again, so that those packages are verified through it and not
// proxied. It is looked for again whether Settle waited or not: a fill that
// committed between the first look and Settle is no longer in progress, and
// its copy is in the store. A caller that leaves while it waits gets its
// context's error, which is not a missing copy.
func (h *repoHandler) storedIndex(ctx context.Context, up *config.Upstream, dir string) (store.Object, *store.Meta, error) {
	p := indexPath(dir)
	q := cache.FileRequest{
		// Package is the path: the pin check matches it, as it matched the
		// path when the index was served (§5.3).
		Repo: h.repo, Upstream: up, Key: p, Kind: store.KindPage, Package: p,
		Resolve: func(context.Context) (string, string, error) { return "", "", cache.ErrNotFound },
	}
	obj, m, err := h.f.deps.Engine.OpenFile(ctx, q)
	if errors.Is(err, cache.ErrNotFound) {
		if _, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: p}); err != nil {
			return nil, nil, err
		}
		return h.f.deps.Engine.OpenFile(ctx, q)
	}
	return obj, m, err
}

// readFailure is a reader that remembers its first error other than io.EOF:
// what tells a store that failed from bytes that do not parse.
type readFailure struct {
	r   io.Reader
	err error
}

func (r *readFailure) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF && r.err == nil {
		r.err = err
	}
	return n, err
}
