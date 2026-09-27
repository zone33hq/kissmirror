package rpm

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The LRU's keys: a repomd.xml's table by the sha256 of its bytes, a
// primary index's by the checksum its repomd.xml gives it (§4.4 step 3)
// and the root it is read against, since its table holds the paths its
// locations resolve to below that root: Rocky's 9/ and 9.6/ serve the same
// primary.xml, whose packages are two sets of paths.
func repomdKey(sum string) string { return "repomd\x00" + sum }
func primaryKey(root string, c checksum) string {
	return "primary\x00" + root + "\x00" + c.String()
}

// repomdPath is the path of a root's repomd.xml.
func repomdPath(root string) string { return root + repomdRel }
func isCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
func eventKey(what, repo, k string) string { return what + "\x00" + repo + "\x00" + k }

// testHookSettleWait is called when storedRepomd enters Settle: for testing
// only, nil in production.
var testHookSettleWait func(string)

// match is where a package file is found (§4.4 step 5): the upstream whose
// primary index listed it, the URL to fetch, and the entry to verify it
// against.
type match struct {
	up  *config.Upstream
	url string
	e   pkgEntry
}

// errGone is a generation whose bytes the store no longer holds: the
// repomd.xml was revalidated to newer bytes since, and the table of these
// has left the LRU. An older generation is a lookup source only while its
// table is held (§4.4 step 4). It is not a failure, and raises no event.
var errGone = errors.New("rpm: that generation of repomd.xml is no longer held")

// generations are the noted generations of a root's repomd.xml for an
// upstream, newest first, as a lookup sees them (§4.2, §4.4 step 4).
//
// The newest generation is the one the store holds: only a serve writes a
// repomd.xml to the store, so for a root served since start the stored copy
// is the last one served. It is noted here, and not only when served,
// because a fill commits after its client was answered: a lookup that
// follows dnf's fetch of repomd.xml at once must find the bytes that fetch
// got. The lookup notes and drops only the registry entry it saw (noteIf,
// dropIf), and only a root whose repomd.xml the store no longer holds is
// dropped: a client that left while its lookup waited, or a store that
// failed to open the copy, skips the root for this request.
func (h *repoHandler) generations(ctx context.Context, up *config.Upstream, root string) []string {
	k := genKey{repo: h.repo.Name, upstream: up.Name, root: root}
	genl, ok := h.f.gens.entry(k)
	if !ok {
		return nil
	}
	obj, m, err := h.storedRepomd(ctx, up, root)
	if errors.Is(err, cache.ErrNotFound) {
		h.f.gens.dropIf(k, genl)
		return nil
	}
	if err != nil {
		return nil
	}
	obj.Close()
	if !h.f.gens.noteIf(k, genl, m.SHA256) {
		return nil
	}
	return h.f.gens.of(k)
}

// indexEntry is the lookup of an index file (§4.3): the path, relative to
// its root, in the tables of the root's noted generations of repomd.xml,
// newest first, per upstream in order.
//
// After a push, the revalidation of repomd.xml fills the new generation over
// the copy the store holds, and commits after its last byte went to dnf,
// which asks for the new index files at once: the copy the lookup reads
// then is the old generation, which lists none of them. A path no noted
// generation lists is therefore looked up once more after the downloads of
// the root's repomd.xml in progress, if any, ended (cache.Settle), rather
// than proxied.
func (h *repoHandler) indexEntry(ctx context.Context, l location) (*config.Upstream, dataEntry, bool) {
	find := func() (*config.Upstream, dataEntry, bool) {
		for _, up := range h.repo.Upstreams {
			for _, sum := range h.generations(ctx, up, l.root) {
				t, err := h.repomdTable(ctx, up, l.root, sum)
				if err != nil {
					continue
				}
				if e, ok := t.data[l.rel]; ok {
					return up, e, true
				}
			}
		}
		return nil, dataEntry{}, false
	}
	if up, e, ok := find(); ok {
		return up, e, true
	}
	waited := false
	for _, up := range h.repo.Upstreams {
		if !h.f.gens.known(genKey{repo: h.repo.Name, upstream: up.Name, root: l.root}) {
			continue
		}
		w, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: repomdPath(l.root)})
		if err != nil {
			return nil, dataEntry{}, false
		}
		waited = waited || w
	}
	if !waited {
		return nil, dataEntry{}, false
	}
	return find()
}

// lookup is steps 1 to 5 of §4.4: the first primary table that lists the
// file gives the match.
//
// The candidates are first the roots with noted generations that are a
// prefix of the path, longest first; within a root, its generations newest
// first, across the repo's upstreams in order. An older generation is a
// candidate only through the tables the LRU holds, or remembers (step 4):
// its primary index is never parsed or fetched again, so that a made-up
// path costs at most one read per root, that of its newest generation,
// however many generations the root has. Amazon Linux's packages are
// not below their root (../../../../blobstore/<sha>/), so a root also
// qualifies when its table lists the path: the other roots of the repo are
// then scanned in the order of their last serve (outOfRoot).
func (h *repoHandler) lookup(ctx context.Context, l location) (match, bool) {
	below := map[string]bool{}
	for _, root := range prefixes(l.path) {
		if !h.f.gens.hasRoot(h.repo.Name, root) {
			continue
		}
		below[root] = true
		for _, up := range h.repo.Upstreams {
			k := genKey{repo: h.repo.Name, upstream: up.Name, root: root}
			for i, sum := range h.generations(ctx, up, root) {
				if i > 0 && h.gone(k, sum) {
					continue
				}
				if m, ok := h.find(ctx, k, up, sum, l.path, olderLoads(i, nil)); ok {
					return m, true
				}
			}
		}
	}
	return h.outOfRoot(ctx, l, below)
}

// outOfRoot is the scan of §4.4 step 1 for a package no root above it
// lists: the repo's other roots, the one served last first. It is bounded
// by what the LRU holds, so that a stream of made-up paths does not parse
// every primary index of the repo for each: the tables it holds are looked
// in, at most one root whose tables it does not hold is read per request,
// and a root whose last table read lists nothing outside it (every preset
// but Amazon Linux) is not looked in at all. An older generation is read
// only from the tables held, as in lookup.
func (h *repoHandler) outOfRoot(ctx context.Context, l location, below map[string]bool) (match, bool) {
	loads := 1
	for _, k := range h.f.gens.byLastServe(h.repo.Name) {
		if below[k.root] || h.f.gens.inside(k) {
			continue
		}
		up := h.upstream(k.upstream)
		if up == nil {
			continue
		}
		for i, sum := range h.f.gens.of(k) {
			if i > 0 && h.gone(k, sum) {
				continue
			}
			if m, ok := h.find(ctx, k, up, sum, l.path, olderLoads(i, &loads)); ok {
				return m, true
			}
		}
	}
	return match{}, false
}

// olderLoads is the load budget of the i-th generation of a root, newest
// first: loads for the newest, none for an older one, whose tables are
// looked in only while the LRU holds them (rpm spec §4.4 step 4).
func olderLoads(i int, loads *int) *int {
	if i > 0 {
		return new(int)
	}
	return loads
}

// gone reports whether an older generation of a root is no lookup source
// any more, and forgets it then: the LRU neither holds nor remembers its
// repomd.xml table, which could only be read again from the store's copy,
// a newer generation's now (rpm spec §4.4 step 4).
func (h *repoHandler) gone(k genKey, sum string) bool {
	if _, ok := h.f.lookups.peek(repomdKey(sum)); ok || h.f.lookups.remembered(repomdKey(sum)) {
		return false
	}
	h.f.gens.forget(k, sum)
	return true
}

// find looks a path up in the primary table of one generation of a root.
// With loads set, a generation whose tables the LRU does not hold, or does
// not remember as unreadable, is read only while *loads is positive, and
// counts against it.
func (h *repoHandler) find(ctx context.Context, k genKey, up *config.Upstream, sum, p string, loads *int) (match, bool) {
	root := k.root
	if loads != nil && !h.tablesKnown(root, sum) {
		if *loads <= 0 {
			return match{}, false
		}
		*loads--
	}
	rt, err := h.repomdTable(ctx, up, root, sum)
	if err != nil || rt.primary == nil {
		return match{}, false
	}
	pt, err := h.primaryTable(ctx, up, root, *rt.primary)
	if err != nil {
		return match{}, false
	}
	h.f.gens.setInside(k, sum, !pt.outside)
	if e, ok := pt.pkgs[p]; ok {
		return match{up: up, url: up.URL + escapePath(p), e: e}, true
	}
	return match{}, false
}

// tablesKnown reports whether the tables of a generation are held, or
// remembered as unreadable or oversize, so that reading them costs no parse.
func (h *repoHandler) tablesKnown(root, sum string) bool {
	rt, ok := h.f.lookups.peek(repomdKey(sum))
	if !ok {
		return h.f.lookups.remembered(repomdKey(sum))
	}
	if rt.primary == nil {
		return true
	}
	k := primaryKey(root, rt.primary.sum)
	_, ok = h.f.lookups.peek(k)
	return ok || h.f.lookups.remembered(k)
}

// repomdTable returns the table of one generation of a root's repomd.xml:
// from the LRU, else parsed from the store's copy when it is still that
// generation. A generation no longer held is forgotten.
func (h *repoHandler) repomdTable(ctx context.Context, up *config.Upstream, root, sum string) (table, error) {
	key := repomdKey(sum)
	if t, ok := h.f.lookups.get(key); ok {
		return t, nil
	}
	// The load is shared by every request that needs this repomd.xml: one
	// that leaves must not fail the others.
	ctxNoCancel := context.WithoutCancel(ctx)
	t, err := h.f.lookups.load(ctx, key, func() (table, int64, error) {
		return h.readRepomd(ctxNoCancel, up, root, sum)
	})
	switch {
	case errors.Is(err, errGone):
		h.f.gens.forget(genKey{repo: h.repo.Name, upstream: up.Name, root: root}, sum)
	case err != nil && !isCanceled(err):
		h.f.events.add(eventKey("repomd", h.repo.Name, sum), "warn", h.repo.Name, up.Name,
			"the repomd.xml of %s (sha256 %.12s) could not be read for lookups (%v): it is served as the upstream wrote it, and the index and package files it names are proxied, not cached",
			rootName(root), sum, err)
	}
	return t, err
}

// readRepomd parses the store's copy of a root's repomd.xml, if it holds
// that generation (§4.2). The copy is opened through the engine, whose
// Resolve here refuses to fetch.
func (h *repoHandler) readRepomd(ctx context.Context, up *config.Upstream, root, sum string) (table, int64, error) {
	obj, m, err := h.storedRepomd(ctx, up, root)
	switch {
	case errors.Is(err, cache.ErrNotFound):
		return table{}, 0, errGone
	case err != nil:
		return table{}, 0, err
	}
	defer obj.Close()
	if m.SHA256 != sum {
		return table{}, 0, errGone
	}
	rd := &readFailure{r: obj}
	t, cost, skipped, err := parseRepomd(rd)
	switch {
	case err != nil && rd.err != nil:
		// The store failed to read the copy: the bytes may parse next time.
		return table{}, 0, err
	case err != nil:
		return table{}, 0, unreadable{err}
	}
	if skipped > 0 {
		h.f.events.add(eventKey("repomd-skipped", h.repo.Name, sum), "info", h.repo.Name, up.Name,
			"the repomd.xml of %s (sha256 %.12s) names %d index files with a checksum other than sha256, sha512 or sha1, or a location the mirror does not resolve: they are proxied, not cached",
			rootName(root), sum, skipped)
	}
	return t, cost + int64(len(root)), nil
}

// primaryTable returns the table of a primary index: from the LRU, else read
// from the store, or fetched and verified through the engine when the store
// does not hold it (§4.4 step 2).
func (h *repoHandler) primaryTable(ctx context.Context, up *config.Upstream, root string, e dataEntry) (table, error) {
	k := primaryKey(root, e.sum)
	if t, ok := h.f.lookups.get(k); ok {
		return t, nil
	}
	ctxNoCancel := context.WithoutCancel(ctx)
	t, err := h.f.lookups.load(ctx, k, func() (table, int64, error) {
		return h.readPrimary(ctxNoCancel, ctx, up, root, e)
	})
	switch {
	case errors.Is(err, errPrimaryHref):
		h.f.events.add(eventKey("primary-href", h.repo.Name, ""), "warn", h.repo.Name, up.Name,
			"the repomd.xml of %s names %s as its primary index, which is not an index file under that root: its packages are proxied, not cached; so are those of any other such repomd.xml of this repo",
			rootName(root), e.href)
	case err == nil && h.f.lookups.isOversize(k):
		// The table was read, and is used for this request only (lookups.put).
		h.primaryFailed(up, root, e, errOversize)
	case err != nil && !isCanceled(err) && !errors.Is(err, errParseBusy):
		h.primaryFailed(up, root, e, err)
	}
	return t, err
}

// primaryFailed raises the warning of a primary index that is no lookup
// source, once per repo and index (§4.4 step 3).
func (h *repoHandler) primaryFailed(up *config.Upstream, root string, e dataEntry, err error) {
	h.f.events.add(eventKey("primary", h.repo.Name, primaryKey(root, e.sum)), "warn", h.repo.Name, up.Name,
		"the primary index %s%s (%s %.12s) could not be read for package lookups (%v): the files it lists are proxied, not cached",
		root, e.href, e.sum.algo, e.sum.hex, err)
}

// readPrimary parses a primary index. The engine opens it from the store,
// or fetches it verified against the checksum its repomd.xml gives, as dnf
// would: a client whose metadata cache is still fresh asks for packages
// without asking for the index again. A fetch that fails is a
// fetchFailure, which the LRU remembers for fetchRetry.
//
// The index is fetched and verified outside a parse slot, then closed, and
// opened again once a slot is taken: a lookup waiting for a slot holds no
// open file. The slot is waited for at most lookups.wait, and as long as
// waitCtx, the context of the request that started the load, is not done:
// every request that joined the load shares its outcome, so all of them
// proxy their file when it got no slot or its request left.
func (h *repoHandler) readPrimary(ctx, waitCtx context.Context, up *config.Upstream, root string, e dataEntry) (table, int64, error) {
	p := root + e.href
	if err := store.ValidateKey(p); err != nil {
		return table{}, 0, unreadable{fmt.Errorf("rpm: the primary index's location cannot be a key: %w", err)}
	}
	if l := classify(p); l.class != classIndex || l.root != root {
		// Opened as the primary index, the root's repomd.xml would fail its
		// checksum and be deleted, and a package would be fetched as an
		// index: nothing is opened under such a path.
		return table{}, 0, unreadable{errPrimaryHref}
	}
	obj, err := h.openPrimary(ctx, up, p, e.sum)
	if err != nil {
		return table{}, 0, err
	}
	obj.Close()
	release, err := h.f.lookups.parseSlot(waitCtx)
	if err != nil {
		return table{}, 0, err
	}
	defer release()
	// The store's copy was verified a moment ago; one that went meanwhile
	// is fetched and verified again.
	obj, err = h.openPrimary(ctx, up, p, e.sum)
	if err != nil {
		return table{}, 0, err
	}
	defer obj.Close()
	rd := &readFailure{r: obj}
	t, cost, leftOut, err := parsePrimary(rd, root, int64(len(p)), h.f.lookups.max)
	switch {
	case err != nil && rd.err != nil:
		return table{}, 0, err
	case err != nil:
		return table{}, 0, unreadable{err}
	}
	if leftOut > 0 {
		h.f.events.add(eventKey("left-out", h.repo.Name, primaryKey(root, e.sum)), "info", h.repo.Name, up.Name,
			"the primary index %s (%s %.12s) lists %d packages with no checksum the mirror verifies with, or a location it does not resolve (xml:base, or above the repository): their files are proxied, not cached",
			p, e.sum.algo, e.sum.hex, leftOut)
	}
	return t, cost, nil
}

// openPrimary opens the primary index at p through the engine: the store's
// copy when it holds the bytes sum names, else fetched and verified. A
// failure to fetch is a fetchFailure; a store that failed to read the copy
// and a context that is done are not. A sha512 or sha1 held copy is
// hashed outside the parse slot (holdsSum).
func (h *repoHandler) openPrimary(ctx context.Context, up *config.Upstream, p string, sum checksum) (store.Object, error) {
	q := cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: p, Kind: store.KindFile, Package: p, ContentType: contentType(p),
		Resolve: func(context.Context) (string, string, error) { return up.URL + escapePath(p), sum.String(), nil },
	}
	obj, m, err := h.f.deps.Engine.OpenFile(ctx, q)
	if err == nil {
		same, herr := h.f.holdsSum(obj, m, sum)
		if herr != nil {
			// The store failed to read the copy: not remembered.
			obj.Close()
			return nil, herr
		}
		if !same {
			// The copy held is another generation's, under a name the
			// upstream reuses (§11), whatever the checksum type: it gives
			// way to the one this repomd.xml names, which the engine then
			// fetches and verifies.
			obj.Close()
			if err := h.f.deps.Engine.Delete(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: p}); err != nil {
				return nil, err
			}
			obj, _, err = h.f.deps.Engine.OpenFile(ctx, q)
		}
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, fetchFailure{err}
	}
	return obj, nil
}

// storedRepomd opens the copy of a root's repomd.xml the store holds for an
// upstream, through the engine, whose Resolve here refuses to fetch: a
// lookup never downloads a repomd.xml, and a copy that went is
// cache.ErrNotFound.
//
// The fill of a repomd.xml commits after its last byte went to the client,
// and dnf asks for the index files right after reading it: a copy not in
// the store while a download of it is in progress is waited for
// (cache.Settle), and looked for again, whether Settle waited or not (apk
// spec §12). A caller that leaves while it waits gets its context's error,
// which is not a missing copy.
func (h *repoHandler) storedRepomd(ctx context.Context, up *config.Upstream, root string) (store.Object, *store.Meta, error) {
	p := repomdPath(root)
	q := cache.FileRequest{
		// Package is the path: the pin check matches it, as it matched the
		// path when repomd.xml was served (§5.3).
		Repo: h.repo, Upstream: up, Key: p, Kind: store.KindPage, Package: p,
		Resolve: func(context.Context) (string, string, error) { return "", "", cache.ErrNotFound },
	}
	obj, m, err := h.f.deps.Engine.OpenFile(ctx, q)
	if errors.Is(err, cache.ErrNotFound) {
		if testHookSettleWait != nil {
			testHookSettleWait(root)
		}
		if _, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: p}); err != nil {
			return nil, nil, err
		}
		return h.f.deps.Engine.OpenFile(ctx, q)
	}
	return obj, m, err
}

// rootName is how an event names a root.
func rootName(root string) string {
	if root == "" {
		return "the repo's root"
	}
	return root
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

// genKey names the repomd.xml of one root as one upstream of one repo
// serves it: root is the path before repodata/, "" or a path ending in "/".
type genKey struct{ repo, upstream, root string }

// maxGenerations is how many generations of one repomd.xml a repo keeps as
// candidates (rpm spec §4.2): the ones served since start, newest first.
const maxGenerations = 8

// maxRoots bounds the roots the registry holds for one repo (rpm spec §4.2):
// a distribution's layout is a root per release, repository and
// architecture, a few hundred a busy instance serves. Past this many the
// root noted longest ago is forgotten, and its next package miss is
// proxied until a client runs dnf makecache again.
const maxRoots = 4096

// registry is the generations of each repomd.xml the format served (rpm
// spec §4.2), by the sha256 of its stored bytes. It is empty after a start
// until the clients fetch their repomd.xml again; until then an index or
// package-file miss is proxied uncached (§4.3, §4.4 step 6), and a hit is
// served as ever. It is apk's registry (apk spec §4.2, §12), copied, with
// roots for directories, a bound per repo, and the order of the last serve
// that Amazon Linux's out-of-root packages are looked up in.
type registry struct {
	mu    sync.Mutex
	seq   uint64
	roots map[genKey]*genList
	// byRoot holds the same entries by root, for the candidates of a path
	// and for PackageName, which every package request asks.
	byRoot map[string]map[genKey]*genList
	// perRepo counts the entries of each repo, for maxRoots.
	perRepo map[string]int
}

type genList struct {
	sums []string // newest first
	seq  uint64   // when it was noted or served last
	// inside says that the table last read for the newest generation, that
	// of sums[0], lists no package outside the root: the out-of-root scan
	// skips the root (outOfRoot). A new generation clears it.
	inside bool
	// marks counts the repomd.xml requests whose mark (serveAnchor) holds
	// an entry that no serve from its upstream confirmed yet: the last mark
	// taken back removes it, whatever a lookup noted meanwhile. 0 is an
	// entry confirmed, or noted without a mark.
	marks int
}

func newRegistry() *registry {
	return &registry{roots: map[genKey]*genList{}, byRoot: map[string]map[genKey]*genList{}, perRepo: map[string]int{}}
}

// served records that a repomd.xml was served, whatever its bytes: the
// root's lookups then read the generation the store holds. It confirms a
// mark.
func (g *registry) served(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.list(k).marks = 0
}

// mark is called before the serve (serveAnchor): it reports whether this
// request marked the root, not confirmed until now, so that the caller can
// take the mark back. A mark never evicts a root the registry knows: any
// request for a repomd.xml marks, whether it exists or not, so evicting for
// one would let requests for made-up paths empty a full registry. A repo
// whose roots are all taken marks nothing; the repomd.xml is noted after
// its serve (noteServed), which evicts as a serve always did (apk spec §12).
func (g *registry) mark(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil {
		if l.marks == 0 {
			return false
		}
		l.marks++
		return true
	}
	if g.perRepo[k.repo] >= maxRoots {
		return false
	}
	g.list(k).marks = 1
	return true
}

// unmark takes back a mark whose serve did not come from that upstream: the
// root is forgotten with its last mark, unless a serve from that upstream
// confirmed it meanwhile.
func (g *registry) unmark(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil && l.marks > 0 {
		if l.marks--; l.marks == 0 {
			g.remove(k)
		}
	}
}

// known reports whether a repomd.xml was served since start.
func (g *registry) known(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.roots[k] != nil
}

// entry returns the registry entry of a key, or false. A lookup captures it
// for noteIf and dropIf, which then act only on that same entry (apk spec
// §12).
func (g *registry) entry(k genKey) (*genList, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.roots[k]
	return l, l != nil
}

// list returns the entry of a root, made and marked as used now. Past
// maxRoots for its repo the entry of that repo used longest ago is
// forgotten. g.mu is held.
func (g *registry) list(k genKey) *genList {
	g.seq++
	l := g.roots[k]
	if l == nil {
		l = &genList{}
		g.roots[k] = l
		if g.byRoot[k.root] == nil {
			g.byRoot[k.root] = map[genKey]*genList{}
		}
		g.byRoot[k.root][k] = l
		if g.perRepo[k.repo]++; g.perRepo[k.repo] > maxRoots {
			var oldest genKey
			var at uint64
			for rk, rl := range g.roots {
				if rk.repo == k.repo && rk != k && (at == 0 || rl.seq < at) {
					oldest, at = rk, rl.seq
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
	if g.roots[k] == nil {
		return
	}
	delete(g.roots, k)
	if m := g.byRoot[k.root]; m != nil {
		delete(m, k)
		if len(m) == 0 {
			delete(g.byRoot, k.root)
		}
	}
	if g.perRepo[k.repo]--; g.perRepo[k.repo] <= 0 {
		delete(g.perRepo, k.repo)
	}
}

// note records a generation of a repomd.xml the mirror served: it becomes
// the newest of its root, and one past maxGenerations is forgotten.
func (g *registry) note(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	push(g.list(k), sum)
}

// noteIf records a generation only if the entry is still the one a lookup
// captured: a lookup never re-creates an entry a serve took back (apk spec
// §12). It reports whether it noted.
func (g *registry) noteIf(k genKey, l *genList, sum string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.roots[k] != l {
		return false
	}
	push(l, sum)
	return true
}

// push makes sum the newest generation of l.
func push(l *genList, sum string) {
	if len(l.sums) == 0 || l.sums[0] != sum {
		l.inside = false
	}
	if i := slices.Index(l.sums, sum); i >= 0 {
		copy(l.sums[1:i+1], l.sums[:i])
		l.sums[0] = sum
		return
	}
	l.sums = append([]string{sum}, l.sums...)
	if len(l.sums) > maxGenerations {
		l.sums = l.sums[:maxGenerations]
	}
}

// of returns the generations of a root's repomd.xml, newest first.
func (g *registry) of(k genKey) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil {
		return slices.Clone(l.sums)
	}
	return nil
}

// dropIf forgets a root only if the entry is still the one a lookup
// captured: a lookup never drops an entry a serve just confirmed.
func (g *registry) dropIf(k genKey, l *genList) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.roots[k] == l {
		g.remove(k)
	}
}

// forget drops one generation of a root: the store holds other bytes now,
// and the table of these is no longer held.
func (g *registry) forget(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil {
		if i := slices.Index(l.sums, sum); i >= 0 {
			l.sums = slices.Delete(l.sums, i, i+1)
		}
	}
}

// inRoot returns the generations of every repomd.xml of a root, whichever
// repo and upstream served it: what PackageName looks a key up in.
func (g *registry) inRoot(root string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, l := range g.byRoot[root] {
		out = append(out, l.sums...)
	}
	return out
}

// hasRoot reports whether any upstream of the repo has the root noted.
func (g *registry) hasRoot(repo, root string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.byRoot[root] {
		if k.repo == repo {
			return true
		}
	}
	return false
}

// byLastServe returns the keys of a repo's roots, the one served last
// first: the order Amazon Linux's out-of-root packages are looked up in
// (rpm spec §4.4 step 1).
func (g *registry) byLastServe(repo string) []genKey {
	g.mu.Lock()
	defer g.mu.Unlock()
	type kl struct {
		k   genKey
		seq uint64
	}
	var all []kl
	for k, l := range g.roots {
		if k.repo == repo {
			all = append(all, kl{k, l.seq})
		}
	}
	slices.SortFunc(all, func(a, b kl) int { return cmp.Compare(b.seq, a.seq) })
	out := make([]genKey, len(all))
	for i, e := range all {
		out[i] = e.k
	}
	return out
}

// lookups is the LRU of rpm spec §4.4 step 3: the tables of the repomd.xml
// and primary indexes read, keyed by what names their bytes (a repomd.xml's
// sha256, a primary index's checksum), so that an entry never goes stale.
// It is bounded by rpm.index_cache, counted as the bytes of the paths,
// names and checksums it holds: the process takes two to three times that.
// Loads of one index by concurrent requests are shared: a large index is
// parsed once. It is apk's (apk spec §4.4, §12), copied.
//
// An index whose bytes do not parse is remembered too, by the same key, so
// that each miss does not inflate it again only to fail the same way; and
// so is one larger than the whole LRU: at most maxUnreadable of each,
// forgotten all at once past that.
type lookups struct {
	mu         sync.Mutex
	max        int64
	used       int64
	order      *list.List // front is the most recently used; values are *lookupEntry
	items      map[string]*list.Element
	loading    map[string]*loadCall
	unreadable map[string]error
	oversize   map[string]error
	// failed are the indexes whose fetch failed (fetchFailure), with when,
	// at most maxUnreadable, forgotten all at once past that.
	failed map[string]failedLoad
	now    func() time.Time
	// parses holds a token for each primary index being parsed (parseSlot).
	parses chan struct{}
	// wait bounds the wait for a parse slot: parseWait, which tests
	// shorten or lengthen.
	wait time.Duration
}

// maxParses bounds the primary indexes parsed at once, format-wide (rpm
// spec §4.4 step 3): a parse takes a core and two to three times its
// table's memory, about a second for Fedora's, and an anonymous client can
// ask for misses on as many roots as the upstreams have. It is a constant:
// two parses keep up with the misses of real clients, which read each
// table once per generation.
const maxParses = 2

// parseWait bounds the wait for a parse slot (rpm spec §4.4 step 3): the
// server bounds no handler, so a client that stays connected would
// otherwise wait behind every miss queued before it, past dnf's own
// timeout of about 30 s.
const parseWait = 2 * time.Second

// errParseBusy is a lookup that got no parse slot within lookups.wait: the
// file is proxied (§4.4 step 6), and nothing is remembered.
var errParseBusy = errors.New("rpm: every primary index parse slot stayed taken")

// parseSlot waits for one of the maxParses slots, at most c.wait and as
// long as ctx is not done: it then gives errParseBusy or ctx's error,
// neither of which is remembered, and the lookup proxies the file (§4.4
// step 6). release gives the slot back.
func (c *lookups) parseSlot(ctx context.Context) (release func(), err error) {
	release = func() { <-c.parses }
	select {
	case c.parses <- struct{}{}:
		return release, nil
	default:
	}
	timer := time.NewTimer(c.wait)
	defer timer.Stop()
	select {
	case c.parses <- struct{}{}:
		return release, nil
	case <-timer.C:
		return nil, errParseBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// failedLoad is a fetch that failed, and when.
type failedLoad struct {
	err error
	at  time.Time
}

// maxUnreadable bounds the indexes remembered as unreadable, those
// remembered as oversize, and those whose fetch failed.
const maxUnreadable = 1024

// unreadable is an index whose bytes do not parse: the same bytes fail the
// same way, so the failure is kept by what names them.
type unreadable struct{ err error }

func (u unreadable) Error() string { return u.err.Error() }
func (u unreadable) Unwrap() error { return u.err }

// errPrimaryHref is a primary index whose location is not an index file
// under its root (rpm spec §4.4 step 2): the repomd.xml itself, a package,
// the index of another root.
var errPrimaryHref = errors.New("rpm: the primary index's location is not an index file under its root")

// errLoadPanic is what the requests that shared a load whose fn panicked
// are answered: they proxy their file, and nothing is remembered.
var errLoadPanic = errors.New("rpm: the load of an index panicked")

// fetchFailure is a primary index the engine could neither open from the
// store nor fetch and verify (rpm spec §4.4 step 3): an upstream that
// failed or answered 404, a hash mismatch, a store that failed to open it.
// It is remembered by the index's key for fetchRetry, so that a stream of
// package misses does not ask the upstream for it once each; it may be
// transient, so it is tried again after.
type fetchFailure struct{ err error }

func (f fetchFailure) Error() string { return f.err.Error() }
func (f fetchFailure) Unwrap() error { return f.err }

// fetchRetry is how long a primary index whose fetch failed is not asked
// for again.
const fetchRetry = time.Minute

// errOversize is an index whose table is larger than rpm.index_cache: the
// lookup that parsed it answers from that table once, and the table is kept
// nowhere, so every package of that index is proxied as unlisted from the
// next miss on, without the index being parsed again.
var errOversize = unreadable{errors.New("rpm: the index is larger than rpm.index_cache and cannot be kept in memory")}

type lookupEntry struct {
	key  string
	t    table
	cost int64
}

type loadCall struct {
	done chan struct{}
	t    table
	err  error
}

func newLookups(max int64) *lookups {
	return &lookups{max: max, order: list.New(), items: map[string]*list.Element{}, loading: map[string]*loadCall{},
		unreadable: map[string]error{}, oversize: map[string]error{}, failed: map[string]failedLoad{}, now: time.Now, parses: make(chan struct{}, maxParses), wait: parseWait}
}

// get returns a table, if it is held, and makes it the most recently used.
func (c *lookups) get(key string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return table{}, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lookupEntry).t, true
}

// peek is get without making the table the most recently used: what
// PackageName asks, which must not keep a table in memory by itself.
func (c *lookups) peek(key string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		return el.Value.(*lookupEntry).t, true
	}
	return table{}, false
}

// isOversize reports whether an index is remembered as larger than the LRU.
func (c *lookups) isOversize(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.oversize[key] != nil
}

// load returns a table, from the LRU or from fn, which runs once for every
// caller that asks while it runs. An index fn found unreadable or oversize
// gives that error again without running fn, and so does one whose fetch
// failed, for fetchRetry. A waiter that leaves returns its context's
// error, and the load goes on for the others. A load whose fn panics is
// forgotten before the panic goes on up.
func (c *lookups) load(ctx context.Context, key string, fn func() (table, int64, error)) (table, error) {
	c.mu.Lock()
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		c.mu.Unlock()
		return el.Value.(*lookupEntry).t, nil
	}
	if err := c.unreadable[key]; err != nil {
		c.mu.Unlock()
		return table{}, err
	}
	if err := c.oversize[key]; err != nil {
		c.mu.Unlock()
		return table{}, err
	}
	if err := c.failedErr(key); err != nil {
		c.mu.Unlock()
		return table{}, err
	}
	if call := c.loading[key]; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.t, call.err
		case <-ctx.Done():
			return table{}, ctx.Err()
		}
	}
	call := &loadCall{done: make(chan struct{})}
	c.loading[key] = call
	c.mu.Unlock()

	finished := false
	defer func() {
		if finished {
			return
		}
		// fn panicked: the load is forgotten, the requests that shared it
		// are answered with errLoadPanic, and the panic goes on up.
		c.mu.Lock()
		delete(c.loading, key)
		c.mu.Unlock()
		call.err = errLoadPanic
		close(call.done)
	}()
	t, cost, err := fn()
	finished = true
	call.t, call.err = t, err

	c.mu.Lock()
	delete(c.loading, key)
	if err == nil {
		c.put(key, t, cost)
	}
	if errors.As(err, new(unreadable)) {
		if len(c.unreadable) >= maxUnreadable {
			clear(c.unreadable)
		}
		c.unreadable[key] = err
	}
	if errors.As(err, new(fetchFailure)) {
		if len(c.failed) >= maxUnreadable {
			clear(c.failed)
		}
		c.failed[key] = failedLoad{err: err, at: c.now()}
	}
	c.mu.Unlock()
	close(call.done)
	return t, err
}

// put keeps a table, evicting the least recently used ones past the bound.
// A table larger than the whole bound is used once, by the requests that
// loaded it, and not kept: it is remembered as oversize instead. c.mu is
// held.
func (c *lookups) put(key string, t table, cost int64) {
	if cost > c.max {
		if len(c.oversize) >= maxUnreadable {
			clear(c.oversize)
		}
		c.oversize[key] = errOversize
		return
	}
	c.items[key] = c.order.PushFront(&lookupEntry{key: key, t: t, cost: cost})
	c.used += cost
	for c.used > c.max {
		last := c.order.Back()
		e := last.Value.(*lookupEntry)
		c.order.Remove(last)
		delete(c.items, e.key)
		c.used -= e.cost
	}
}

// remembered reports whether an index is remembered as unreadable or
// oversize, or its fetch as failed less than fetchRetry ago: a load of it
// answers at once, with no parse.
func (c *lookups) remembered(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unreadable[key] != nil || c.oversize[key] != nil || c.failedErr(key) != nil
}

// failedErr is the error of a fetch of an index that failed less than
// fetchRetry ago, or nil; an older one is forgotten. c.mu is held.
func (c *lookups) failedErr(key string) error {
	f, ok := c.failed[key]
	if !ok {
		return nil
	}
	if c.now().Sub(f.at) >= fetchRetry {
		delete(c.failed, key)
		return nil
	}
	return f.err
}

// setInside records what a table read for a generation of a root says of
// its packages' paths, when that generation is the root's newest.
func (g *registry) setInside(k genKey, sum string, inside bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil && len(l.sums) > 0 && l.sums[0] == sum {
		l.inside = inside
	}
}

// inside reports whether the newest table read for a root lists no package
// outside it.
func (g *registry) inside(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.roots[k]
	return l != nil && l.inside
}
