package apt

import (
	"cmp"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// suiteKey names a suite as one upstream of one repo publishes it.
type suiteKey struct{ repo, upstream, root, suite string }

// heldSuite is the release file of a suite the format served or read last
// (brief §A.4): the table its index files are resolved through, and the
// Packages and Sources indexes the package lookup reads (apt spec §4.4 step
// 1).
type heldSuite struct {
	key suiteKey
	// sum is the sha256 of the bytes the table was read from: the same bytes
	// served again are not parsed again.
	sum string
	// gen identifies the generation: the digest of the SHA256 section, so
	// that the InRelease and the Release of one push are one generation;
	// the bytes' sum when there is no table.
	gen string
	// release is nil when the file did not parse; err says why.
	release *releaseFile
	err     error
	// table and algo are the release file's table (releaseFile.table), nil
	// and "" when it has none.
	table   map[string]fileHash
	algo    string
	indexes []indexGroup
	// paths maps each hash of the table to its path: what a by-hash name
	// is labelled with (§4.3).
	paths map[string]string
	seq   uint64 // when it was noted, to find the latest of a suite
}

// indexGroup is one Packages or Sources index of a suite, with the variants
// the format can read, in the order it prefers them.
type indexGroup struct {
	dir      string // relative to dists/<suite>/: "main/binary-amd64", "main/source"
	name     string // "Packages" or "Sources"
	kind     indexKind
	variants []indexVariant
}

type indexVariant struct{ ext, hex string }

// rel is the path of a variant relative to dists/<suite>/.
func (g indexGroup) rel(v indexVariant) string {
	if g.dir == "" {
		return g.name + v.ext
	}
	return g.dir + "/" + g.name + v.ext
}

// groupIndexes lists the Packages and Sources indexes of a release file,
// sorted by directory, with the variants the parser can read in the order
// of readableCompressions. An index whose every variant is unreadable is
// left out.
func groupIndexes(rf *releaseFile) []indexGroup {
	byBase := map[string]map[string]string{} // base path → ext → hex
	table, _ := rf.table()
	for p, h := range table {
		base, ext := splitCompression(p)
		name := lastSegment(base)
		if name != "Packages" && name != "Sources" {
			continue
		}
		if byBase[base] == nil {
			byBase[base] = map[string]string{}
		}
		byBase[base][ext] = h.Hex
	}
	var out []indexGroup
	for base, exts := range byBase {
		g := indexGroup{dir: dirOf(base), name: lastSegment(base), kind: packagesIndex}
		if g.name == "Sources" {
			g.kind = sourcesIndex
		}
		for _, ext := range readableCompressions {
			if hx, ok := exts[ext]; ok {
				g.variants = append(g.variants, indexVariant{ext: ext, hex: hx})
			}
		}
		if len(g.variants) > 0 {
			out = append(out, g)
		}
	}
	slices.SortFunc(out, func(a, b indexGroup) int {
		return cmp.Or(cmp.Compare(a.dir, b.dir), cmp.Compare(a.name, b.name))
	})
	return out
}

// maxHeldSuites bounds the registry. The ppa repo lets a client name any
// suite of any PPA; past this many, the suite noted longest ago is
// forgotten, and its next package miss is proxied until the next update.
const maxHeldSuites = 1024

// maxServed bounds the memory of which index files were served: the ones
// the lookup may read, and fetch again by hash once cleanup evicted them
// (§4.4 step 2). Past it, the index served longest ago is forgotten; one
// the store still holds is read all the same.
const maxServed = 4096

// registry is the in-memory table of held suites of brief §A.4. It is empty
// after a start until the clients run apt-get update again; until then a
// package-file miss is proxied uncached (§4.4 step 4), and a hit is served
// as ever.
//
// Each suite keeps its last two generations: the newest, which resolves
// plain index paths and package lookups, and the one before, which by-hash
// names are also resolved through. A client that read its InRelease before
// a push asks for the by-hash names of that generation; a SHA256 name is
// taken as it is, but a SHA512 name can only be found in the table that
// lists it.
//
// Each repo has an epoch, which moves whenever what its lookups could find
// grows: a suite noted for the first time or with another generation, an
// index served for the first time. A file found unlisted is remembered as
// such for the epoch it was looked up in (unlisted).
type registry struct {
	mu     sync.Mutex
	seq    uint64
	suites map[suiteKey]*heldSuite
	older  map[suiteKey]*heldSuite // the generation before suites[k]
	// served is the set of index files served, by sha256, in the order of
	// their last serve: front is the most recent.
	served      map[string]*list.Element
	servedOrder *list.List
	epochs      map[string]uint64 // repo → epoch
}

func newRegistry() *registry {
	return &registry{
		suites: map[suiteKey]*heldSuite{}, older: map[suiteKey]*heldSuite{},
		served: map[string]*list.Element{}, servedOrder: list.New(), epochs: map[string]uint64{},
	}
}

// epoch returns a repo's epoch.
func (g *registry) epoch(repo string) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.epochs[repo]
}

// note records the release file a suite was just served or read with. The
// same bytes as a generation already held are not parsed again; either way
// the entry becomes the latest of its suite, and the one it replaces the
// generation before it.
//
// A generation is its hash table (heldSuite.gen), not its bytes: other bytes
// with the table of a generation held — the Release of an InRelease, a
// refreshed Valid-Until — replace that generation's entry, in its place, and
// push nothing out.
//
// The parse runs unlocked, so concurrent requests for a new generation may
// all parse it; each looks again once it has, and the first recorded wins.
func (g *registry) note(k suiteKey, sum string, parse func() (*releaseFile, error)) *heldSuite {
	g.mu.Lock()
	if hs := g.suites[k]; hs != nil && hs.sum == sum {
		g.seq++
		hs.seq = g.seq
		g.mu.Unlock()
		return hs
	}
	if hs := g.older[k]; hs != nil && hs.sum == sum {
		// Back to the generation before: two upstream mirrors behind one
		// name, or a client asking again with an older copy's validators.
		g.seq++
		hs.seq = g.seq
		g.older[k], g.suites[k] = g.suites[k], hs
		g.epochs[k.repo]++
		g.mu.Unlock()
		return hs
	}
	g.mu.Unlock()

	hs := &heldSuite{key: k, sum: sum, gen: "bytes:" + sum}
	hs.release, hs.err = parse()
	if hs.release != nil {
		hs.indexes = groupIndexes(hs.release)
		hs.table, hs.algo = hs.release.table()
		hs.paths = make(map[string]string, len(hs.table))
		for p, fh := range hs.table {
			hs.paths[fh.Hex] = p
		}
		if hs.table != nil {
			hs.gen = tableDigest(hs.table)
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	g.seq++
	cur, prev := g.suites[k], g.older[k]
	switch {
	case cur != nil && cur.sum == sum:
		// Another request noted the same bytes while this one parsed.
		cur.seq = g.seq
		return cur
	case prev != nil && prev.sum == sum:
		prev.seq = g.seq
		g.older[k], g.suites[k] = cur, prev
		g.epochs[k.repo]++
		return prev
	case cur != nil && cur.gen == hs.gen:
		// The newest generation, from other bytes: replaced in place. The
		// lookups find what they found: the epoch stays.
	case prev != nil && prev.gen == hs.gen:
		// The generation before, from other bytes: it becomes the newest.
		g.older[k] = cur
		g.epochs[k.repo]++
	case cur != nil:
		g.older[k] = cur
		g.epochs[k.repo]++
	default:
		g.epochs[k.repo]++ // a suite noted for the first time
	}
	hs.seq = g.seq
	g.suites[k] = hs
	if len(g.suites) > maxHeldSuites {
		var oldest *heldSuite
		for _, s := range g.suites {
			if oldest == nil || s.seq < oldest.seq {
				oldest = s
			}
		}
		delete(g.suites, oldest.key)
		delete(g.older, oldest.key)
	}
	return hs
}

// tableDigest is the sha256 of a SHA256 section in a canonical form, its
// lines sorted by path: what identifies a generation whatever file it was
// read from.
func tableDigest(t map[string]fileHash) string {
	paths := slices.Sorted(maps.Keys(t))
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "%s %d %s\n", t[p].Hex, t[p].Size, p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// generations returns the release files held for a suite, newest first: at
// most two.
func (g *registry) generations(k suiteKey) []*heldSuite {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []*heldSuite
	for _, hs := range []*heldSuite{g.suites[k], g.older[k]} {
		if hs != nil {
			out = append(out, hs)
		}
	}
	return out
}

// byHashName resolves a by-hash name of a suite (§4.3 step 2) through its
// generations, newest first: the by-hash directory and the hash the file is
// stored under, and the path the release file gives that file, "" when no
// table lists it. A name of the table's own algorithm is taken as it is
// whether or not a table lists it — it can only ever name those bytes, and
// the upstream keeps the objects of the generations before; so is a SHA256
// name whatever the table. A SHA512 name of a SHA256 table is found only
// through the table, which maps it to the sha256 of the same generation,
// under which the file is stored.
func (g *registry) byHashName(k suiteKey, algo, hx string) (storedAlgo, want, path string) {
	switch {
	case algo == "SHA256" && isSHA256Hex(hx):
	case algo == "SHA512" && isSHA512Hex(hx):
	default:
		return "", "", ""
	}
	gens := g.generations(k)
	for _, hs := range gens {
		if hs.table == nil {
			continue
		}
		if hs.algo == algo {
			if p, ok := hs.paths[hx]; ok {
				return algo, hx, p
			}
			continue
		}
		if p := hs.release.SHA512[hx]; algo == "SHA512" && p != "" {
			if fh, ok := hs.table[p]; ok {
				return hs.algo, fh.Hex, p
			}
		}
	}
	if algo == "SHA256" || (len(gens) > 0 && gens[0].algo == algo) {
		return algo, hx, ""
	}
	return "", "", ""
}

// latest returns the suite's release file noted last, whichever upstream it
// came from, or nil.
func (g *registry) latest(repo, root, suite string) *heldSuite {
	g.mu.Lock()
	defer g.mu.Unlock()
	var best *heldSuite
	for k, hs := range g.suites {
		if k.repo == repo && k.root == root && k.suite == suite && (best == nil || hs.seq > best.seq) {
			best = hs
		}
	}
	return best
}

// of returns the suites held for one upstream of a repo, in a stable order.
func (g *registry) of(repo, upstream string) []*heldSuite {
	g.mu.Lock()
	var out []*heldSuite
	for k, hs := range g.suites {
		if k.repo == repo && k.upstream == upstream {
			out = append(out, hs)
		}
	}
	g.mu.Unlock()
	slices.SortFunc(out, func(a, b *heldSuite) int {
		return cmp.Or(cmp.Compare(a.key.root, b.key.root), cmp.Compare(a.key.suite, b.key.suite))
	})
	return out
}

// markServed notes that a repo served an index file: a client uses it, so
// the lookup may read it, and fetch it again by hash once cleanup evicted
// it. An index served for the first time moves the repo's epoch: files
// looked up before it may be listed there. Past maxServed, the index served
// longest ago is forgotten, one at a time.
func (g *registry) markServed(repo, hex string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if el, ok := g.served[hex]; ok {
		g.servedOrder.MoveToFront(el)
		return
	}
	g.served[hex] = g.servedOrder.PushFront(hex)
	g.epochs[repo]++
	if g.servedOrder.Len() > maxServed {
		last := g.servedOrder.Back()
		g.servedOrder.Remove(last)
		delete(g.served, last.Value.(string))
	}
}

func (g *registry) wasServed(hex string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.served[hex]
	return ok
}

// maxUnlisted bounds the memory of unlisted package files.
const maxUnlisted = 4096

// unlisted remembers the package files a lookup found in no index, per repo
// and path, with the repo's epoch then (§4.4 step 4): asked again in the
// same epoch, such a file is proxied with no lookup. Without it, every
// request for a name no index lists — a superseded package, a made-up one —
// would parse every index read for the last. Past maxUnlisted, the entry
// recorded longest ago is forgotten, one at a time.
type unlisted struct {
	mu    sync.Mutex
	order *list.List // values are *unlistedEntry, front is the newest
	items map[string]*list.Element
}

type unlistedEntry struct {
	key   string
	epoch uint64
}

func newUnlisted() *unlisted {
	return &unlisted{order: list.New(), items: map[string]*list.Element{}}
}

// has reports whether a file was found unlisted in that epoch.
func (c *unlisted) has(key string, epoch uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	return ok && el.Value.(*unlistedEntry).epoch == epoch
}

// add records a file found unlisted in an epoch.
func (c *unlisted) add(key string, epoch uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		el.Value.(*unlistedEntry).epoch = epoch
		c.order.MoveToFront(el)
		return
	}
	c.items[key] = c.order.PushFront(&unlistedEntry{key: key, epoch: epoch})
	if c.order.Len() > maxUnlisted {
		last := c.order.Back()
		c.order.Remove(last)
		delete(c.items, last.Value.(*unlistedEntry).key)
	}
}

// lookupTable maps the path of each file an index lists, from the archive
// root, to its sha256.
type lookupTable map[string][32]byte

// lookups is the LRU of §4.4 step 2: the parsed indexes, keyed by the
// sha256 of the variant they were read from, so that an entry never goes
// stale — a new index is a new key. It is bounded by apt.index_cache,
// counted as the bytes of the paths and hashes it holds: the process takes
// two to three times that, for the map's own overhead. An index is read up
// to the bound and no further, its text too (parseTable). Loads of one
// index by concurrent requests are shared: a large index is parsed once.
type lookups struct {
	mu      sync.Mutex
	max     int64
	used    int64
	order   *list.List // front is the most recently used; values are *lookupEntry
	items   map[string]*list.Element
	loading map[string]*loadCall
}

type lookupEntry struct {
	hex   string
	files lookupTable
	cost  int64
}

type loadCall struct {
	done  chan struct{}
	files lookupTable
	err   error
}

func newLookups(max int64) *lookups {
	return &lookups{max: max, order: list.New(), items: map[string]*list.Element{}, loading: map[string]*loadCall{}}
}

// get returns the table of an index, if it is held.
func (c *lookups) get(hex string) (lookupTable, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[hex]
	if !ok {
		return nil, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lookupEntry).files, true
}

// has reports whether the table of an index is held, without making it the
// most recently used.
func (c *lookups) has(hex string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.items[hex]
	return ok
}

// load returns the table of an index, from the LRU or from fn, which runs
// once for every caller that asks while it runs.
func (c *lookups) load(hex string, fn func() (lookupTable, int64, error)) (lookupTable, error) {
	c.mu.Lock()
	if el, ok := c.items[hex]; ok {
		c.order.MoveToFront(el)
		c.mu.Unlock()
		return el.Value.(*lookupEntry).files, nil
	}
	if call := c.loading[hex]; call != nil {
		c.mu.Unlock()
		<-call.done
		return call.files, call.err
	}
	call := &loadCall{done: make(chan struct{})}
	c.loading[hex] = call
	c.mu.Unlock()

	files, cost, err := fn()
	call.files, call.err = files, err

	c.mu.Lock()
	delete(c.loading, hex)
	if err == nil {
		c.put(hex, files, cost)
	}
	c.mu.Unlock()
	close(call.done)
	return files, err
}

// put keeps a table, evicting the least recently used ones past the bound.
// A table larger than the whole bound is used by the requests that loaded it
// and not kept. c.mu is held.
func (c *lookups) put(hex string, files lookupTable, cost int64) {
	if cost > c.max {
		return
	}
	c.items[hex] = c.order.PushFront(&lookupEntry{hex: hex, files: files, cost: cost})
	c.used += cost
	for c.used > c.max {
		last := c.order.Back()
		e := last.Value.(*lookupEntry)
		c.order.Remove(last)
		delete(c.items, e.hex)
		c.used -= e.cost
	}
}

// match is where a package file is found: the upstream whose index listed
// it, the URL to fetch, and the sha256 to verify.
type match struct {
	up  *config.Upstream
	url string
	hex string
}

// lookup is steps 1 to 3 of §4.4: the first candidate index, over the
// upstreams in order, that lists the file. The candidates of an upstream are
// those of every suite held for it that a client uses (readable), ranked
// together by what reading them costs: an "_all" package only
// bookworm-updates lists is found in the bookworm-updates index the clients
// were served, not after every architecture's index of bookworm is fetched
// and parsed (§15 row 4.4). Which suite answers does not matter: a file of
// an archive has one sha256, whichever of its suites lists it.
//
// complete is false when a candidate could not be read: a file not found
// then is not known to be unlisted, only not found this time.
func (h *repoHandler) lookup(ctx context.Context, l location) (m match, found, complete bool) {
	name := lastSegment(l.path)
	complete = true
	for _, up := range h.repo.Upstreams {
		var all []candidate
		for _, hs := range h.f.suites.of(h.repo.Name, up.Name) {
			rest, groups := candidates(hs, l.path, name)
			for _, g := range groups {
				all = append(all, candidate{hs: hs, rest: rest, g: g})
			}
		}
		for _, c := range h.readable(ctx, up, all) {
			hs, g := c.hs, c.g
			files, err := h.indexFiles(ctx, up, c)
			if err != nil {
				complete = false
				if !errors.Is(err, cache.ErrUnavailable) {
					h.f.events.add("index\x00"+h.repo.Name+"\x00"+c.v.hex, "warn", h.repo.Name, up.Name,
						"the index %s could not be read for package lookups (%v): the files it lists are proxied, not cached",
						suiteDir(hs.key.root, hs.key.suite)+g.rel(c.v), err)
				}
				continue
			}
			if sum, ok := files[c.rest]; ok {
				return match{up: up, url: up.URL + escapePath(l.path), hex: hex.EncodeToString(sum[:])}, true, true
			}
		}
	}
	return match{}, false, complete
}

// candidate is one index that could list a package file: the held suite it
// is an index of, the file's path from that suite's archive root, and the
// variant readable chose to read.
type candidate struct {
	hs   *heldSuite
	rest string
	g    indexGroup
	v    indexVariant
}

// candidates is step 1 of §4.4 for one held suite: the indexes that could
// list the file, and the file's path from the suite's archive root, which is
// how those indexes name it. Packages indexes for a binary package,
// restricted to the architecture of its file name (every architecture for
// "_all"), and to the installer's indexes (<component>/debian-installer/)
// for a .udeb and to the others for a .deb or .ddeb: neither lists the
// other's files. Sources indexes for a source file. A path under
// <root>pool/ is restricted to its component; one under
// <root>dists/<suite>/pool/ (Docker's layout) to that suite and its
// component; one elsewhere under <root>dists/<suite>/ (a flat repository's,
// handed over by serveIndex) to that suite and the first segment below it.
//
// The component is the first segment after "pool/", or the second: Debian's
// security archive keeps main's files under pool/updates/main/. A narrowing
// that lets one index too many through costs a parse; one that shuts the
// right index out would proxy every file of it.
func candidates(hs *heldSuite, p, name string) (string, []indexGroup) {
	if hs.release == nil {
		return "", nil
	}
	rest, ok := strings.CutPrefix(p, hs.key.root)
	if !ok {
		return "", nil
	}
	binary := isBinaryPackage(name)
	if hs.key.suite == "" {
		// A flat repository (AI spec §4.1): one Packages index for every
		// architecture, and one Sources index, each naming its files from
		// the directory ("./cuda-keyring_1.1-1_all.deb").
		var out []indexGroup
		for _, g := range hs.indexes {
			if binary == (g.kind == packagesIndex) {
				out = append(out, g)
			}
		}
		return rest, out
	}
	after, ok := strings.CutPrefix(rest, "pool/")
	if !ok {
		if after, ok = strings.CutPrefix(rest, "dists/"+hs.key.suite+"/pool/"); !ok {
			if after, ok = strings.CutPrefix(rest, "dists/"+hs.key.suite+"/"); !ok {
				return "", nil
			}
		}
	}
	segs := strings.Split(after, "/")
	var comps []string
	if len(segs) >= 2 {
		comps = append(comps, segs[0])
	}
	if len(segs) >= 3 {
		comps = append(comps, segs[1])
	}
	arch := packageArch(name)
	udeb := strings.HasSuffix(name, ".udeb")
	var out []indexGroup
	for _, g := range hs.indexes {
		if binary != (g.kind == packagesIndex) {
			continue
		}
		last := lastSegment(g.dir)
		switch {
		case !binary:
			if last != "source" {
				continue
			}
		case udeb != slices.Contains(strings.Split(g.dir, "/"), "debian-installer"):
			continue
		case arch == "" || arch == "all":
			if !strings.HasPrefix(last, "binary-") {
				continue
			}
		default:
			if last != "binary-"+arch {
				continue
			}
		}
		if first, _, _ := strings.Cut(g.dir, "/"); len(comps) > 0 && !slices.Contains(comps, first) {
			continue
		}
		out = append(out, g)
	}
	return rest, out
}

// readable keeps, of the candidates of an upstream over all its suites, the
// ones a client uses, and orders them by what reading them costs (§4.4 step
// 2): an index already in the LRU; then one the store holds, to be parsed
// only; then one a client was served that cleanup has since evicted, to be
// fetched again by hash; each rank in the order given — suite by suite, then
// by directory. An index no client was served and the store does not hold
// is not read: a lookup never fetches what no client asked for, so a name
// no index lists costs the parse of the indexes the clients use and no
// download (§15 row 4.4). It matters most for an "_all" package, which every
// architecture's index of every suite lists: the ones the clients use are
// read, not binary-all or an architecture no client asked for.
//
// Each candidate gets the variant it is read from: the one in the LRU, else
// the first held (xz, gz, plain), else the first served.
func (h *repoHandler) readable(ctx context.Context, up *config.Upstream, cands []candidate) []candidate {
	held := func(c candidate, v indexVariant) bool {
		k := c.hs.key
		return h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: indexKey(k.root, k.suite, c.g.dir, c.hs.algo, v.hex)})
	}
	rank := func(c *candidate) int {
		for _, v := range c.g.variants {
			if h.f.lookups.has(v.hex) {
				c.v = v
				return 0
			}
		}
		for _, v := range c.g.variants {
			if held(*c, v) {
				c.v = v
				return 1
			}
		}
		for _, v := range c.g.variants {
			if h.f.suites.wasServed(v.hex) {
				c.v = v
				return 2
			}
		}
		return -1
	}
	// Ranked once each: the LRU, the store and the served set move under
	// other requests.
	ranks := make([]int, len(cands))
	for i := range cands {
		ranks[i] = rank(&cands[i])
	}
	out := make([]candidate, 0, len(cands))
	for r := range 3 {
		for i, c := range cands {
			if ranks[i] == r {
				out = append(out, c)
			}
		}
	}
	return out
}

// indexFiles returns the table of one index: from the LRU, else parsed from
// the variant readable chose, held or fetched by hash (§4.4 step 2, which is
// also how an index evicted by cleanup is read again).
func (h *repoHandler) indexFiles(ctx context.Context, up *config.Upstream, c candidate) (lookupTable, error) {
	if files, ok := h.f.lookups.get(c.v.hex); ok {
		return files, nil
	}
	// The load is shared by every request that needs this index: one that
	// leaves must not fail the others.
	ctx = context.WithoutCancel(ctx)
	return h.f.lookups.load(c.v.hex, func() (lookupTable, int64, error) {
		return h.readIndex(ctx, up, c.hs, c.g, c.v)
	})
}

// readIndex opens an index through the engine — held, or fetched and
// verified against the hash the release file gives — and parses it.
func (h *repoHandler) readIndex(ctx context.Context, up *config.Upstream, hs *heldSuite, g indexGroup, v indexVariant) (lookupTable, int64, error) {
	k := hs.key
	obj, _, err := h.f.deps.Engine.OpenFile(ctx, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: indexKey(k.root, k.suite, g.dir, hs.algo, v.hex), Kind: store.KindFile,
		ContentType: compressionType(v.ext),
		Resolve: func(context.Context) (string, string, error) {
			return indexURL(up, hs, g.dir, g.rel(v), v.hex), tableHash(hs.algo, v.hex), nil
		},
	})
	if err != nil {
		return nil, 0, err
	}
	defer obj.Close()
	rd, err := decompress(obj, v.ext)
	if err != nil {
		return nil, 0, err
	}
	return parseTable(rd, g.kind, int64(len(v.hex)), h.f.lookups.max)
}

// parseTable reads the table of an index whose text rd is, starting from
// cost, within budget. The parse stops once the table costs more than the
// whole LRU: such a table is used by the requests that loaded it and not
// kept (put), and what it holds is what the lookup answers from. A file the
// index lists past that point is not matched, and proxied as unlisted (§4.4
// step 4), rather than a huge or hostile index being read whole into memory
// at every lookup.
//
// The text is bounded the same way, at indexTextBound(budget) bytes: text
// that lists nothing costs the table nothing, and an index of garbage that
// decompresses at a ratio of a thousand would otherwise be decoded to its
// end. Reaching that bound is the budget reached (§15 row 4.4), not an
// unreadable index: the files read are used and the table is not kept; the
// stanza cut there lists nothing.
func parseTable(rd io.Reader, kind indexKind, cost, budget int64) (lookupTable, int64, error) {
	files := lookupTable{}
	text := &boundedText{r: rd, left: indexTextBound(budget)}
	err := parseIndex(text, kind, func(p string, sum [32]byte) bool {
		if _, dup := files[p]; !dup {
			cost += int64(len(p)) + int64(len(sum))
		}
		files[p] = sum
		return cost <= budget
	})
	if errors.Is(err, errIndexTextBound) {
		return files, max(cost, budget+1), nil
	}
	if err != nil {
		return nil, 0, err
	}
	return files, cost, nil
}

// indexTextBound is how much text of an index is read for a table of budget
// bytes: 16 times it, 1 GiB at the default apt.index_cache, and at least
// 1 MiB, so that a small budget still reads the first stanzas whole. A
// stanza of a Packages or Sources index is about ten times the table cost of
// the files it lists (a Description, Depends, the other hashes), so an index
// that fits the budget is read whole, and one past it is stopped by the
// budget first.
func indexTextBound(budget int64) int64 {
	if budget > math.MaxInt64/16 {
		return math.MaxInt64
	}
	return max(16*budget, 1<<20)
}

var errIndexTextBound = errors.New("apt: index text past its bound")

// boundedText reads an index's text up to left bytes. Once they are read, a
// byte past them fails with errIndexTextBound, which parseIndex returns
// without listing the stanza it was reading; a text that ends exactly at the
// bound ends as it would unbounded.
type boundedText struct {
	r    io.Reader
	left int64
}

func (b *boundedText) Read(p []byte) (int, error) {
	if b.left <= 0 {
		var one [1]byte
		if n, err := io.ReadFull(b.r, one[:]); n == 0 {
			return 0, err
		}
		return 0, errIndexTextBound
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}

// indexURL is where an upstream keeps an index file (§4.3 step 3): its
// by-hash name when the release file says Acquire-By-Hash, which can only
// ever hold the bytes named, and its plain path otherwise.
func indexURL(up *config.Upstream, hs *heldSuite, dir, rel, hex string) string {
	k := hs.key
	if hs.release.AcquireByHash {
		return up.URL + escapePath(indexKey(k.root, k.suite, dir, hs.algo, hex))
	}
	return up.URL + escapePath(suiteDir(k.root, k.suite)+rel)
}
