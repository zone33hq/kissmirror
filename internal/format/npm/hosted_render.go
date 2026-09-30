package npm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/semver"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The packuments of a hosted npm repo (hosted spec §8.3, Plan R rulings R5,
// R6, R8, R9): built from the index rows of a package's tarballs, whose
// summaries hold each version's render slice, its dist-tag pointers, and one
// sidecar read for the latest version's readme, into the proxy's rendered
// type, so that derive, send, etag, the rendered-document cache and
// writeExpanded serve them as they serve a proxied document. A copy is
// cached under the package's generation, read before the rows: it is never
// stale, and a client revalidates it every time (no-cache).

// timeFormat is how a packument's time object writes an instant, as the
// public registry does.
const timeFormat = "2006-01-02T15:04:05.000Z"

// hostedPackage is what a package's packument and _rev are made of: its live
// versions in SemVer order, each an index row, and the dist-tags a client is
// shown.
type hostedPackage struct {
	name     string
	versions []index.Row
	tags     map[string]string
}

// packageOf reads a package from its rows and pointers. A row that is not
// the tarball of the version it records (<name>/-/<unscoped>-<version>.tgz)
// is nothing the npm format wrote, and is left out, as a tag that names no
// live version is: a client told of either would fail on it. A row whose
// summary is not a JSON object cannot be rendered: it is left out too, and
// reported through skipped (nil for none). A package with
// versions and no latest gets the one latest falls back to (ruling R9): a
// crash between a publish and its tags leaves exactly that.
func packageOf(name string, rows []index.Row, ptrs []index.Pointer, skipped func(version string)) *hostedPackage {
	p := &hostedPackage{name: name, tags: map[string]string{}}
	parsed := make(map[string]semver.Version, len(rows))
	for _, row := range rows {
		v, err := semver.Parse(row.Version)
		if err != nil || v.String() != row.Version || row.Key != hosted.NPMKey(name, row.Version) {
			continue
		}
		if i := skipSpace([]byte(row.Summary), 0); !json.Valid([]byte(row.Summary)) || row.Summary[i] != '{' {
			// Not the render slice BuildVersion wrote: the version cannot
			// be shown, and a tag must not name it.
			if skipped != nil {
				skipped(row.Version)
			}
			continue
		}
		if _, dup := parsed[row.Version]; dup {
			continue
		}
		parsed[row.Version] = v
		p.versions = append(p.versions, row)
	}
	slices.SortFunc(p.versions, func(a, b index.Row) int { return semver.Compare(parsed[a.Version], parsed[b.Version]) })
	for _, ptr := range ptrs {
		if _, ok := parsed[ptr.Target]; ok {
			p.tags[ptr.Name] = ptr.Target
		}
	}
	if _, ok := p.tags[npmLatest]; !ok && len(p.versions) > 0 {
		names := make([]string, len(p.versions))
		for i, row := range p.versions {
			names[i] = row.Version
		}
		p.tags[npmLatest] = semver.Latest(names)
	}
	return p
}

// npmLatest is the dist-tag a bare name installs.
const npmLatest = "latest"

// rev is the package's _rev (ruling R8), from what a client is shown: its
// versions with their sha256, state and reason, and its dist-tags.
func (p *hostedPackage) rev() string {
	vs := make([]RevVersion, len(p.versions))
	for i, row := range p.versions {
		vs[i] = RevVersion{Version: row.Version, SHA256: row.SHA256, State: row.State, Reason: row.StateReason}
	}
	return Rev(vs, p.tags)
}

// deprecations maps each live version to its deprecation message, "" for
// none: what a metadata PUT is compared with (ruling R10).
func (p *hostedPackage) deprecations() map[string]string {
	out := make(map[string]string, len(p.versions))
	for _, row := range p.versions {
		msg := ""
		if row.State == store.StateDeprecated {
			msg = row.StateReason
		}
		out[row.Version] = msg
	}
	return out
}

// latestRow is the row of the version latest names; false for none.
func (p *hostedPackage) latestRow() (index.Row, bool) {
	for _, row := range p.versions {
		if row.Version == p.tags[npmLatest] {
			return row, true
		}
	}
	return index.Row{}, false
}

// modified is when the package last changed as far as its packument tells:
// its latest publish or tag change.
func (p *hostedPackage) modified(ptrs []index.Pointer) time.Time {
	var at time.Time
	for _, row := range p.versions {
		if row.PublishedAt.After(at) {
			at = row.PublishedAt
		}
	}
	for _, ptr := range ptrs {
		if ptr.SetAt.After(at) {
			at = ptr.SetAt
		}
	}
	return at
}

// buildPackument renders a package's packument (ruling R6): abbreviated,
// name, modified, dist-tags and versions of the corgi fields; or full, with
// _id, _rev, the whole render slice of each version, time (created,
// modified, each version's publish) and the latest version's readme. Each
// tarball URL is the sentinel then /<name>/-/<unscoped>-<version>.tgz,
// counted in bases; the versions and the dist-tags are indexed for derive.
// A copy larger than maxDocument is errTooLarge.
//
// Its work is bounded by what it serves (Plan R ruling R34): a first pass
// counts the packument's size a version at a time, in a buffer of one
// version, and stops at the first version past maxDocument; the second
// builds the body once, in a buffer of that size, which it never grows.
func buildPackument(p *hostedPackage, abbrev bool, modified time.Time, readme []byte) (*rendered, error) {
	count := &packumentWriter{counting: true}
	if err := count.write(p, abbrev, modified, readme, nil); err != nil {
		return nil, err
	}
	d := &rendered{versions: make(map[string]span, len(p.versions))}
	w := &packumentWriter{b: make([]byte, 0, count.n), summary: count.summary}
	if err := w.write(p, abbrev, modified, readme, d); err != nil {
		return nil, err
	}
	d.body = w.b
	d.sum = sha256.Sum256(d.body)
	return d, nil
}

// packumentWriter writes a packument, or only counts its bytes (counting):
// n is how many were written either way. summary holds one version's
// summary, and object its object when counting, each reused.
type packumentWriter struct {
	counting bool
	b        []byte
	n        int
	summary  []byte
	object   []byte
}

func (w *packumentWriter) str(s string) {
	w.n += len(s)
	if !w.counting {
		w.b = append(w.b, s...)
	}
}

func (w *packumentWriter) bytes(p []byte) {
	w.n += len(p)
	if !w.counting {
		w.b = append(w.b, p...)
	}
}

// version writes one version's object, from its summary.
func (w *packumentWriter) version(row index.Row, abbrev bool, name, deprecated string) error {
	// The summary is copied into the reused buffer, not converted: a
	// conversion would allocate each version's summary, twice a render.
	w.summary = append(w.summary[:0], row.Summary...)
	file := unscoped(name) + "-" + row.Version + ".tgz"
	var err error
	if !w.counting {
		w.b, err = appendVersion(w.b, w.summary, abbrev, name, file, deprecated)
		w.n = len(w.b)
		return err
	}
	w.object, err = appendVersion(w.object[:0], w.summary, abbrev, name, file, deprecated)
	w.n += len(w.object)
	return err
}

// write writes the packument (buildPackument), recording its spans in d
// when d is not nil. It stops with errTooLarge as soon as what it wrote is
// larger than maxDocument.
func (w *packumentWriter) write(p *hostedPackage, abbrev bool, modified time.Time, readme []byte, d *rendered) error {
	name := jsonString(p.name)
	w.str("{")
	if !abbrev {
		w.str(`"_id":`)
		w.bytes(name)
		w.str(`,"_rev":`)
		w.bytes(jsonString(p.rev()))
		w.str(",")
	}
	w.str(`"name":`)
	w.bytes(name)
	if abbrev && !modified.IsZero() {
		w.str(`,"modified":"` + modified.UTC().Format(timeFormat) + `"`)
	}
	w.str(`,"dist-tags":`)
	start := w.n
	w.str("{")
	for i, tag := range slices.Sorted(maps.Keys(p.tags)) {
		if i > 0 {
			w.str(",")
		}
		w.bytes(jsonString(tag))
		w.str(":")
		w.bytes(jsonString(p.tags[tag]))
	}
	w.str("}")
	if d != nil {
		d.tags = span{start, w.n}
	}
	w.str(`,"versions":{`)
	first := true
	var shown []index.Row
	for _, row := range p.versions {
		if !first {
			w.str(",")
		}
		w.bytes(jsonString(row.Version))
		w.str(":")
		at := w.n
		deprecated := ""
		if row.State == store.StateDeprecated {
			deprecated = row.StateReason
		}
		if err := w.version(row, abbrev, p.name, deprecated); err != nil {
			return fmt.Errorf("%w: version %s", err, row.Version)
		}
		if w.n > maxDocument {
			return errTooLarge
		}
		first = false
		if d != nil {
			d.bases++
			d.versions[row.Version] = span{at, w.n}
		}
		shown = append(shown, row)
	}
	w.str("}")
	if !abbrev {
		w.str(`,"time":{`)
		var created time.Time
		for _, row := range shown {
			if !row.PublishedAt.IsZero() && (created.IsZero() || row.PublishedAt.Before(created)) {
				created = row.PublishedAt
			}
		}
		sep := ""
		if !created.IsZero() {
			w.str(`"created":"` + created.UTC().Format(timeFormat) + `"`)
			sep = ","
		}
		if !modified.IsZero() {
			w.str(sep + `"modified":"` + modified.UTC().Format(timeFormat) + `"`)
			sep = ","
		}
		for _, row := range shown {
			if row.PublishedAt.IsZero() {
				continue
			}
			w.str(sep)
			w.bytes(jsonString(row.Version))
			w.str(`:"` + row.PublishedAt.UTC().Format(timeFormat) + `"`)
			sep = ","
		}
		w.str("}")
		if len(readme) > 0 {
			w.str(`,"readme":`)
			w.bytes(readme)
		}
	}
	w.str("}")
	if w.n > maxDocument {
		return errTooLarge
	}
	return nil
}

// readmeOf is the readme a version's record format keeps (ruling R5), as
// the JSON string it is written as there; nil for none, or for a record
// that does not hold one.
func readmeOf(format []byte) []byte {
	i := skipSpace(format, 0)
	if !json.Valid(format) || format[i] != '{' {
		return nil
	}
	var out []byte
	eachMember(format, i, func(m member) {
		if keyIs(m.key, "readme") && format[m.start] == '"' {
			out = format[m.start:m.end]
		}
	})
	return out
}

// hostedRenderPanic is a packument render that panicked: the error the
// request that ran it and every one that waited for it get, logged once
// (Plan Q ruling Q39).
type hostedRenderPanic struct {
	value  any
	stack  []byte
	logged sync.Once
}

func (p *hostedRenderPanic) Error() string {
	return fmt.Sprintf("npm: the packument render panicked: %v", p.value)
}

func (p *hostedRenderPanic) log(l *slog.Logger, args ...any) {
	p.logged.Do(func() {
		l.Error("npm: hosted packument render panicked", append(args, "panic", fmt.Sprint(p.value), "stack", string(p.stack))...)
	})
}

// packument returns the rendered packument of a hosted package, abbreviated
// or full: from the rendered-document cache under the package's generation,
// from the render in progress for it, or rendered here, once however many
// requests wait for it (Plan Q ruling Q35); the render goes on if the
// request that runs it leaves. nil for a package with no version. A package
// of more than 10,000 versions, or whose packument is larger than
// maxDocument, is a failure cached as a copy is, under its generation, and
// logged once for it: a packument that misses versions is never served, and
// retention is the remedy.
func (h *hostedHandler) packument(ctx context.Context, name string, abbrev bool) (doc *rendered, err error) {
	f := h.f
	gen := f.deps.Hosted.Generation(h.repo.Name, name)
	k := renderKey{repo: h.repo.Name, upstream: store.HostedUpstream, name: name, abbrev: abbrev, fetchedAt: int64(gen)}
	if v, ok := f.docs.Get(k); ok {
		return v, nil
	}
	f.mu.Lock()
	if v, ok := f.docs.Get(k); ok {
		f.mu.Unlock()
		return v, nil
	}
	if fl := f.flights[k]; fl != nil {
		fl.waiters++
		f.mu.Unlock()
		select {
		case <-fl.done:
			return fl.v, fl.err
		case <-ctx.Done():
			f.mu.Lock()
			fl.waiters--
			f.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	fl := &renderFlight{done: make(chan struct{}), err: errors.New("npm: the render failed")}
	f.flights[k] = fl
	f.mu.Unlock()
	defer func() {
		if v := recover(); v != nil {
			fl.v, fl.err = nil, &hostedRenderPanic{value: v, stack: debug.Stack()}
			doc, err = fl.v, fl.err
		}
		if fl.err == nil && fl.v != nil {
			f.docs.Put(k, fl.v)
		}
		f.mu.Lock()
		delete(f.flights, k)
		f.mu.Unlock()
		close(fl.done)
	}()
	fl.v, fl.err = h.renderPackument(context.WithoutCancel(ctx), name, abbrev)
	return fl.v, fl.err
}

// renderPackument reads a package from the index and renders its
// packument (packument's render).
func (h *hostedHandler) renderPackument(ctx context.Context, name string, abbrev bool) (*rendered, error) {
	hs := h.f.deps.Hosted
	log := h.f.deps.Logger
	failed := func(msg string, err error) *rendered {
		log.Error("npm: hosted packument not served: "+msg, "repo", h.repo.Name, "package", name, "err", err)
		body, _ := encode(map[string]string{"error": "the packument of " + name + " cannot be served: " + msg})
		return &rendered{status: 500, body: body, sum: sha256.Sum256(body)}
	}
	rows, err := hs.Rows(ctx, h.repo.Name, name)
	switch {
	case errors.Is(err, hosted.ErrTooManyFiles):
		return failed("the package has more than 10,000 versions, and an admin's retention is the remedy", err), nil
	case errors.Is(err, hosted.ErrIndexNotReady):
		return nil, err
	case err != nil:
		log.Error("npm: hosted packument not read", "repo", h.repo.Name, "package", name, "err", err)
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	ptrs, err := hs.Pointers(ctx, h.repo.Name, name)
	switch {
	case errors.Is(err, hosted.ErrIndexNotReady):
		return nil, err
	case err != nil:
		log.Error("npm: hosted dist-tags not read", "repo", h.repo.Name, "package", name, "err", err)
		return nil, err
	}
	p := packageOf(name, rows, ptrs, func(version string) {
		log.Error("npm: a hosted version left out of its packument: its summary does not render",
			"repo", h.repo.Name, "package", name, "version", version)
	})
	if len(p.versions) == 0 {
		return nil, nil
	}
	var readme []byte
	if latest, ok := p.latestRow(); ok && !abbrev {
		// The one sidecar a render reads (ruling R5): the readme of latest.
		// A record that cannot be read costs the packument its readme only.
		switch m, err := hs.Record(ctx, h.repo.Name, latest.Key); {
		case err != nil:
			log.Warn("npm: the readme of a hosted package not read", "repo", h.repo.Name, "key", latest.Key, "err", err)
		case m.Record != nil:
			readme = readmeOf(m.Record.Format)
		}
	}
	d, err := buildPackument(p, abbrev, p.modified(ptrs), readme)
	if errors.Is(err, errTooLarge) {
		return failed(fmt.Sprintf("it is larger than %d MiB, and an admin's retention is the remedy", maxDocument>>20), err), nil
	}
	return d, err
}
