package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// The working sets of bench packages spec §6: fit, well inside the
// format's render cache, and overflow, at least twice it.
const (
	workingSetFit      = "fit"
	workingSetOverflow = "overflow"
)

// overflowFactor is how many times the render cache an overflow working
// set holds, in documents or in bytes, whichever it reaches first.
const overflowFactor = 2

// copiesFor is the number of copies of the profile a working set takes:
// one for fit, the fewest whose rendered documents are at least twice the
// render cache, by count or by bytes, for overflow. It is computed from the
// profile rather than written in the scripts, so that a profile recorded
// again, or another format's, overflows its cache by the same rule.
func copiesFor(f renderCacher, p pkgProfile, workingSet string) (int, error) {
	switch workingSet {
	case workingSetFit:
		return 1, nil
	case workingSetOverflow:
	default:
		return 0, fmt.Errorf("loadgen: --working-set %q is not fit or overflow", workingSet)
	}
	rc := f.renderCache()
	if rc.Documents == 0 {
		return 0, fmt.Errorf("loadgen: --working-set overflow: the %s format has no render cache to overflow", f.name())
	}
	docs, bytes := p.rendered()
	if docs == 0 {
		return 0, fmt.Errorf("loadgen: --working-set overflow: the profile renders no document")
	}
	copies := (overflowFactor*rc.Documents + docs - 1) / docs
	if rc.Bytes > 0 && bytes > 0 {
		copies = min(copies, int((overflowFactor*rc.Bytes+bytes-1)/bytes))
	}
	return max(copies, 1), nil
}

// renderCacher is the part of a format copiesFor reads.
type renderCacher interface {
	name() string
	renderCache() renderCache
}

// pkgSeedOptions are seed's flags for a package format.
type pkgSeedOptions struct {
	Tree, Listen, Mirror, Prefix string
	Profile, WorkingSet          string
	Seed                         uint64
	Copies, Concurrency, Sample  int
	Timeout                      time.Duration
	Insecure, Keep               bool
	Out                          string
}

// seedPkg is `seed --format <f>` (bench packages spec §5): generate the warm
// set, serve the whole tree as the upstream the bench repo points at,
// install every warm package once through the mirror, prove on a sample
// that the mirror now answers every request of an install from its cache,
// and stop the upstream.
func seedPkg(f pkgFormat, o pkgSeedOptions, stdout io.Writer) error {
	if o.Mirror != "" {
		if err := checkPkgMirror(o.Mirror); err != nil {
			return err
		}
	}
	p, err := f.readProfile(o.Profile)
	if err != nil {
		return err
	}
	profileName := profileNameOf(o.Profile)
	copies := o.Copies
	if o.WorkingSet != "" {
		if copies, err = copiesFor(f, p, o.WorkingSet); err != nil {
			return err
		}
	}
	start := time.Now()
	fmt.Fprintf(stdout, "generating %d cop%s of the %d %s packages of profile %s in %s\n",
		copies, plural(copies, "y", "ies"), p.packages(), f.name(), profileName, o.Tree)
	t, err := writePkgSet(o.Tree, f, p, profileName, o.Seed, warmSet, copies, stdout)
	if err != nil {
		return err
	}
	generated := time.Since(start)
	warm := t.packagesOf(warmSet)

	up := newPkgUpstream(f.handler(o.Tree, t))
	srv, addr, err := serveRegistry(up, o.Listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "%s upstream on http://%s/ (%d warm packages, %s in the whole tree)\n",
		f.name(), addr, len(warm), human(float64(t.bytes())))

	report := map[string]any{
		"v": seedReportVersion, "phase": "seed", "format": f.name(), "profile": profileName, "profile_path": o.Profile, "copies": copies,
		"working_set": o.WorkingSet, "tree": o.Tree, "upstream": "http://" + addr + "/", "packages": len(warm),
		"bytes": t.bytes(), "generate_seconds": generated.Seconds(),
		"render_cache": renderStatementOf(f, warm),
	}
	if o.Mirror != "" {
		fill, err := fillPkg(context.Background(), f, pkgClientOptions{
			Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, VerifyFiles: true, Insecure: o.Insecure,
		}, warm, t.Sets[warmSet].Shared, o.Concurrency, o.Sample, stdout)
		if err != nil {
			return err
		}
		report["fill"] = fill
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, report); err != nil {
			return err
		}
	}
	if o.Keep {
		fmt.Fprintln(stdout, "serving the upstream until SIGINT (--keep)")
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
	}
	return nil
}

// pkgFillReport is what seed says about filling the cache with packages.
type pkgFillReport struct {
	Installs int     `json:"installs"`
	Requests int     `json:"requests"`
	Files    int     `json:"files"`
	Misses   int     `json:"misses"` // files the mirror fetched
	Hits     int     `json:"hits"`   // files it already held (a second seed)
	Bytes    int64   `json:"bytes"`
	Seconds  float64 `json:"seconds"`
	Verified int     `json:"verified"` // installs done again with every request a hit
}

// fillPkg installs every package once through the mirror, concurrency at a
// time, with every file's digest checked; each worker prepares once first.
// A file answered as anything but miss or hit is a failure: a mirror that
// proxied every byte would otherwise produce a good-looking benchmark of the
// seed. Then a sample is installed again and every request of it, metadata
// included, must be a hit.
func fillPkg(ctx context.Context, f pkgFormat, o pkgClientOptions, packages []pkgPackage, shared []pkgObject,
	concurrency, sampleN int, stdout io.Writer) (*pkgFillReport, error) {
	if len(packages) == 0 {
		return nil, fmt.Errorf("loadgen: the warm set holds no package")
	}
	start := time.Now()
	var (
		requests, files, misses, hits atomic.Int64
		bytes, done                   atomic.Int64
		failed                        atomic.Pointer[error]
		wg                            sync.WaitGroup
		work                          = make(chan *pkgPackage)
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := func(err error) {
		if failed.CompareAndSwap(nil, &err) {
			cancel()
		}
	}
	account := func(fs []pkgFetch) error {
		for _, x := range fs {
			requests.Add(1)
			bytes.Add(x.N)
			if x.Err != nil || x.Class != classFile {
				continue
			}
			files.Add(1)
			switch x.Cache {
			case "miss":
				misses.Add(1)
			case "hit":
				hits.Add(1)
			default:
				return fmt.Errorf("loadgen: %s: the mirror answered %q, not a cached copy: a fill must end cached", x.Path, x.Cache)
			}
		}
		return fetchesErr(fs)
	}
	progress := max(len(packages)/10, 1)
	for range min(max(concurrency, 1), len(packages)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := newPkgClient(o)
			defer c.close()
			if err := account(f.prepare(ctx, c, shared)); err != nil {
				fail(err)
				return
			}
			for p := range work {
				if err := account(f.install(ctx, c, p)); err != nil {
					fail(err)
					return
				}
				if n := done.Add(1); n%int64(progress) == 0 {
					fmt.Fprintf(stdout, "  installed %d/%d\n", n, len(packages))
				}
			}
		}()
	}
	for i := range packages {
		select {
		case work <- &packages[i]:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if p := failed.Load(); p != nil {
		return nil, *p
	}
	rep := &pkgFillReport{
		Installs: len(packages), Requests: int(requests.Load()), Files: int(files.Load()),
		Misses: int(misses.Load()), Hits: int(hits.Load()), Bytes: bytes.Load(), Seconds: time.Since(start).Seconds(),
	}
	c := newPkgClient(o)
	defer c.close()
	for _, p := range spreadSample(packages, sampleN) {
		if err := installCached(ctx, f, c, &p, shared, nil); err != nil {
			return nil, err
		}
		rep.Verified++
	}
	fmt.Fprintf(stdout, "filled %d installs (%d requests; %d files: %d miss, %d already cached), %s in %.1f s; %d installed again and served from the cache\n",
		rep.Installs, rep.Requests, rep.Files, rep.Misses, rep.Hits, human(float64(rep.Bytes)), rep.Seconds, rep.Verified)
	return rep, nil
}

// installCached installs a package that has just been filled, after the
// client's prepare, and insists that every request of both is a hit. It
// retries for cacheSettle, as pullCached does: the mirror sends a file's
// last byte before it commits the file, so an install right behind the fill
// may find it not yet held and be proxied, which is correct behaviour and
// would be a false alarm here. obs, when not nil, sees the requests of the
// last attempt only.
func installCached(ctx context.Context, f pkgFormat, c *pkgClient, p *pkgPackage, shared []pkgObject, obs func(pkgFetch)) error {
	deadline := time.Now().Add(cacheSettle)
	for attempt := 1; ; attempt++ {
		fs := append(f.prepare(ctx, c, shared), f.install(ctx, c, p)...)
		if err := fetchesErr(fs); err != nil {
			return err
		}
		notHit := ""
		for _, x := range fs {
			if !x.Skipped && x.Cache != "hit" {
				notHit = fmt.Sprintf("%s said %q", x.Path, x.Cache)
				break
			}
		}
		if notHit == "" {
			if obs != nil {
				for _, x := range fs {
					obs(x)
				}
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("loadgen: %s was filled and installed again %d times over %s, and %s, not hit",
				p.Name, attempt, cacheSettle, notHit)
		}
		select {
		case <-time.After(cacheInterval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
