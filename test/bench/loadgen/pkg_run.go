package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// pkgRunFlags are run's flags for a package format.
type pkgRunFlags struct {
	Mirror, Tree, Manifest, Prefix string
	Clients                        int
	Duration, Timeout              time.Duration
	Seed                           uint64
	Insecure, Scrape, MetadataOnly bool
	Label, Metrics, Out            string
}

// runPkgCmd is `run --format <f>` (bench packages spec §5): no upstream
// runs, and the clients install warm packages for the duration — or, with
// --metadata-only, loop on the installs' metadata requests (review 1 C2:
// the headline, which whole installs bound by the link on the cloud).
func runPkgCmd(f pkgFormat, o pkgRunFlags, stdout io.Writer) error {
	if err := checkPkgMirror(o.Mirror); err != nil {
		return err
	}
	path := o.Manifest
	if path == "" {
		path = filepath.Join(o.Tree, "manifest.json")
	}
	t, err := readPkgTree(path, f.name(), false)
	if err != nil {
		return err
	}
	warm := t.packagesOf(warmSet)
	if len(warm) == 0 {
		return fmt.Errorf("loadgen: the tree holds no warm package — run `loadgen seed --format %s` first", f.name())
	}
	url := o.Metrics
	if url == "" {
		url = metricsURL(o.Mirror)
	}
	res, err := runPkg(context.Background(), f, pkgRunOptions{
		Client: pkgClientOptions{Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, Insecure: o.Insecure,
			MetadataOnly: o.MetadataOnly},
		Packages: warm, Shared: t.Sets[warmSet].Shared, Profile: t.Sets[warmSet].Profile,
		Clients: o.Clients, Duration: o.Duration, Seed: o.Seed, Label: o.Label, MetricsURL: url, Scrape: o.Scrape,
	}, stdout)
	if err != nil {
		return err
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", o.Out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

type pkgRunOptions struct {
	Client     pkgClientOptions
	Packages   []pkgPackage
	Shared     []pkgObject
	Profile    string
	Clients    int
	Duration   time.Duration
	Seed       uint64
	Label      string
	MetricsURL string
	Scrape     bool
}

// pkgRunResults is what only a package format's run reports (bench packages
// spec §5, §6). The headline is metadata requests per second and their p99,
// from a metadata-only run: what these scenarios measure that raw and oci do
// not. A run of whole installs gives installs/s and the file throughput.
type pkgRunResults struct {
	Profile  string `json:"profile"`
	Prefix   string `json:"prefix"`
	Packages int    `json:"packages"` // the warm packages the clients chose from
	// MetadataOnly is a run whose clients asked for no file: its installs
	// are the metadata requests of an install, its file row is empty.
	MetadataOnly bool `json:"metadata_only"`
	// MetadataRow says what the format's metadata row holds.
	MetadataRow string `json:"metadata_row"`

	MetadataRequestsPerSecond float64 `json:"metadata_requests_per_second"`
	MetadataP99Seconds        float64 `json:"metadata_p99_seconds"`
	// Installs are the installs that completed within the window, every
	// request of them answered from the cache, and InstalledBytes their
	// bytes (the cut and failed ones left out): the exact mean size of an
	// install, which report.py divides the link by.
	Installs           int64   `json:"installs"`
	InstalledBytes     int64   `json:"installed_bytes"`
	InstallsPerSecond  float64 `json:"installs_per_second"`
	FileBytesPerSecond float64 `json:"file_bytes_per_second"`
	// CutBytes are the file bytes of the transfers the deadline cut.
	CutBytes   int64           `json:"cut_bytes"`
	PerPackage []packageResult `json:"per_package"`
	// PerProfile folds the copies of each profile entry together, when
	// there are several: the tables print it, and PerPackage stays whole in
	// the JSON (an overflow set is hundreds of packages).
	PerProfile  []packageResult `json:"per_profile,omitempty"`
	RenderCache renderStatement `json:"render_cache"`
	Warnings    []string        `json:"warnings"`
}

// packageResult is one warm package over the run, or every copy of one
// entry of the profile.
type packageResult struct {
	Package     string  `json:"package"`
	Profile     string  `json:"profile,omitempty"`
	Copies      int     `json:"copies,omitempty"` // in PerProfile
	Installs    int64   `json:"installs"`
	MeanSeconds float64 `json:"mean_seconds"`
	P95Seconds  float64 `json:"p95_seconds"`
	Bytes       int64   `json:"bytes"`
}

// pkgClientStats is one client's counters: the classes' (clientStats, the
// raw run's type) and the packages'. Each client owns its own and they are
// folded together once the run is over.
type pkgClientStats struct {
	*clientStats
	packages map[string]*pkgTally
	cutBytes int64
}

type pkgTally struct {
	installs int64
	bytes    int64
	// installed is the bytes of the completed installs alone, from which
	// report.py reads the exact mean size of an install (review 2 M3).
	installed int64
	times     hist
}

func newPkgClientStats() *pkgClientStats {
	return &pkgClientStats{
		clientStats: &clientStats{
			requests: map[string]int64{}, bytes: map[string]int64{},
			errors: map[string]int64{}, cut: map[string]int64{},
			hists: map[string]*hist{classMetadata: {}, classFile: {}},
		},
		packages: map[string]*pkgTally{},
	}
}

// idleWarning is one line for the packages that completed nothing in the
// window (review 2 M1): their number and a few of them, worded for the run.
// An overflow set is hundreds of packages, and a warning each would bury the
// table.
func idleWarning(idle []string, packages int, seconds float64, metadataOnly bool) string {
	examples := strings.Join(idle[:min(len(idle), 5)], ", ")
	if len(idle) > 5 {
		examples += ", …"
	}
	if metadataOnly {
		return fmt.Sprintf("%d of %d packages completed no pass over their metadata in %.0f s (%s): the rate is the "+
			"other packages' documents only; lengthen the duration or lower the clients", len(idle), packages, seconds, examples)
	}
	return fmt.Sprintf("%d of %d packages completed no install in %.0f s (%s): installs/s counts the other packages "+
		"only; lengthen the duration or lower the clients", len(idle), packages, seconds, examples)
}

// deadMirror is how long every client may get nothing but connection
// errors before the run gives up (review 1 M10): a mirror that died or
// restarted must fail the run, not fold an outage into its figures. A
// variable for the tests.
var deadMirror = 5 * time.Second

// failBackoff is how long a client waits after a request that got no
// answer, so that fifty clients do not spin on connection-refused.
const failBackoff = 50 * time.Millisecond

// errDeadMirror is the run's failure when the mirror stopped answering.
var errDeadMirror = errors.New("loadgen: the mirror stopped answering: every client got only connection errors")

func (c *pkgClientStats) tally(name string) *pkgTally {
	t := c.packages[name]
	if t == nil {
		t = &pkgTally{}
		c.packages[name] = t
	}
	return t
}

// runPkg is the measurement: Clients goroutines, each a package client of
// its own, installing a warm package chosen at random until the duration is
// up. Every request must be a hit: nothing else is serving. Each client
// prepares once before the window opens (apt's update), because a mirror
// restarted since the seed needs it before its first package, and it is not
// what the figure measures. The window is exact, as raw's.
func runPkg(ctx context.Context, f pkgFormat, o pkgRunOptions, stdout io.Writer) (*results, error) {
	if len(o.Packages) == 0 {
		return nil, fmt.Errorf("loadgen: no warm package to install")
	}
	// One install first, outside the measurement: a wrong URL or prefix, a
	// mirror that is not up or a cache that was never filled says so now
	// rather than after a minute of errors.
	probe := newPkgClient(o.Client)
	err := installCached(ctx, f, probe, &o.Packages[0], o.Shared, nil)
	probe.close()
	if err != nil {
		if errors.Is(err, errNotHere) {
			return nil, err
		}
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --format %s --mirror …)", err, f.name())
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	clients := make([]*pkgClient, o.Clients)
	var wg sync.WaitGroup
	var prepErr error
	var mu sync.Mutex
	for i := range clients {
		clients[i] = newPkgClient(o.Client)
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fetchesErr(f.prepare(ctx, clients[i], o.Shared)); err != nil {
				mu.Lock()
				prepErr = err
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	defer func() {
		for _, c := range clients {
			c.close()
		}
	}()
	if prepErr != nil {
		return nil, prepErr
	}

	what := "installs"
	if o.Client.MetadataOnly {
		what = "metadata only, no file"
	}
	fmt.Fprintf(stdout, "running %d clients for %s against %s (%d warm %s packages, %s)\n",
		o.Clients, o.Duration, clients[0].repoBase(), len(o.Packages), f.name(), what)
	stats := make([]*pkgClientStats, o.Clients)
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	// failing[i] is when client i's requests started getting no answer at
	// all, 0 while they are answered; the watch stops the run when every
	// client has been failing for deadMirror.
	failing := make([]atomic.Int64, o.Clients)
	var dead atomic.Bool
	watched := make(chan struct{})
	go func() {
		tick := time.NewTicker(deadMirror / 20)
		defer tick.Stop()
		for {
			select {
			case <-watched:
				return
			case now := <-tick.C:
				all := true
				for i := range failing {
					since := failing[i].Load()
					if since == 0 || now.Sub(time.Unix(0, since)) < deadMirror {
						all = false
						break
					}
				}
				if all {
					dead.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	for i := range o.Clients {
		s := newPkgClientStats()
		stats[i] = s
		wg.Add(1)
		go func() {
			defer wg.Done()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			for runCtx.Err() == nil {
				p := &o.Packages[rnd.IntN(len(o.Packages))]
				t := s.tally(p.Name)
				t0 := time.Now()
				whole, answered, unanswered := true, false, false
				var n int64
				for _, x := range f.install(runCtx, clients[i], p) {
					if x.Skipped {
						continue
					}
					t.bytes += x.N
					n += x.N
					answered = answered || x.Status != 0
					unanswered = unanswered || (x.Status == 0 && x.Err != nil && runCtx.Err() == nil)
					switch {
					case x.Err != nil && runCtx.Err() != nil:
						// The deadline: the bytes are part of the
						// measurement, the request is not.
						s.bytes[x.Class] += x.N
						s.cut[x.Class]++
						if x.Class == classFile {
							s.cutBytes += x.N
						}
						whole = false
					case x.Err != nil:
						s.fail(x.Class, x.Err)
						whole = false
					case x.Cache != "hit":
						s.fail(x.Class, fmt.Errorf("loadgen: %s answered %q, not hit", x.Path, x.Cache))
						whole = false
					default:
						s.requests[x.Class]++
						s.bytes[x.Class] += x.N
						s.hists[x.Class].add(x.Elapsed)
					}
				}
				if whole {
					t.installs++
					t.installed += n
					t.times.add(time.Since(t0))
				}
				switch {
				case answered:
					failing[i].Store(0)
				case unanswered:
					failing[i].CompareAndSwap(0, time.Now().UnixNano())
					select {
					case <-time.After(failBackoff):
					case <-runCtx.Done():
					}
				}
			}
		}()
	}
	wg.Wait()
	close(watched)
	elapsed := time.Since(start)
	if dead.Load() {
		return nil, fmt.Errorf("%w for %s, %.0f s into the run: the run is abandoned (is the mirror still up?)", errDeadMirror, deadMirror, elapsed.Seconds())
	}

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}
	res := assemblePkg(f, o, stats, start, elapsed, before, after)
	for _, w := range res.Pkg.Warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	return res, nil
}

// assemblePkg folds the per-client counters into the report. Every client
// asks for both classes, so each row's clients is all of them.
func assemblePkg(f pkgFormat, o pkgRunOptions, stats []*pkgClientStats, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	seconds := elapsed.Seconds()
	res := &results{
		V: resultsVersion, Phase: "run", Format: f.name(), Label: o.Label,
		Mirror: o.Client.Mirror, StartedAt: start.UTC(), Seconds: seconds, Clients: o.Clients,
		Classes: map[string]*classResult{},
		Pkg: &pkgRunResults{
			Profile: o.Profile, Prefix: o.Client.Prefix, Packages: len(o.Packages),
			MetadataOnly: o.Client.MetadataOnly, MetadataRow: f.metadataRow(),
			PerPackage: []packageResult{}, Warnings: []string{}, RenderCache: renderStatementOf(f, o.Packages),
		},
	}
	totals := &hist{}
	overall := &classResult{Clients: o.Clients}
	for _, class := range []string{classMetadata, classFile} {
		h := &hist{}
		c := &classResult{Clients: o.Clients}
		for _, s := range stats {
			h.merge(s.hists[class])
			c.Requests += s.requests[class]
			c.Bytes += s.bytes[class]
			c.Errors += s.errors[class]
			c.Cut += s.cut[class]
		}
		fillRates(c, h, seconds)
		res.Classes[class] = c
		totals.merge(h)
		overall.Requests += c.Requests
		overall.Bytes += c.Bytes
		overall.Errors += c.Errors
		overall.Cut += c.Cut
	}
	fillRates(overall, totals, seconds)
	res.Total = overall

	pk := res.Pkg
	type folded struct {
		r packageResult
		h hist
	}
	var profiles []*folded
	byProfile := map[string]*folded{}
	var idle []string
	for _, p := range o.Packages {
		pr := packageResult{Package: p.Name, Profile: p.Profile}
		h := &hist{}
		for _, s := range stats {
			if t := s.packages[p.Name]; t != nil {
				pr.Installs += t.installs
				pr.Bytes += t.bytes
				pk.InstalledBytes += t.installed
				h.merge(&t.times)
			}
		}
		pr.MeanSeconds, pr.P95Seconds = h.mean(), h.quantile(0.95)
		pk.PerPackage = append(pk.PerPackage, pr)
		fp := byProfile[p.Profile]
		if fp == nil {
			fp = &folded{r: packageResult{Package: p.Profile, Profile: p.Profile}}
			byProfile[p.Profile] = fp
			profiles = append(profiles, fp)
		}
		fp.r.Copies++
		fp.r.Installs += pr.Installs
		fp.r.Bytes += pr.Bytes
		fp.h.merge(h)
		pk.Installs += pr.Installs
		if pr.Installs == 0 {
			idle = append(idle, p.Name)
		}
	}
	if len(idle) > 0 {
		pk.Warnings = append(pk.Warnings, idleWarning(idle, len(o.Packages), seconds, o.Client.MetadataOnly))
	}
	if len(profiles) < len(pk.PerPackage) {
		for _, fp := range profiles {
			fp.r.MeanSeconds, fp.r.P95Seconds = fp.h.mean(), fp.h.quantile(0.95)
			pk.PerProfile = append(pk.PerProfile, fp.r)
		}
	}
	for _, s := range stats {
		pk.CutBytes += s.cutBytes
	}
	file := res.Classes[classFile]
	if file.Bytes > 0 && float64(pk.CutBytes) > cutWarnShare*float64(file.Bytes) {
		pk.Warnings = append(pk.Warnings, fmt.Sprintf("%.0f %% of the file bytes belong to transfers the deadline cut: "+
			"the file latencies and installs/s leave those transfers out; lengthen the duration or lower the clients",
			100*float64(pk.CutBytes)/float64(file.Bytes)))
	}
	meta := res.Classes[classMetadata]
	pk.MetadataRequestsPerSecond, pk.MetadataP99Seconds = meta.RequestsPerSecond, meta.P99Seconds
	pk.FileBytesPerSecond = file.BytesPerSecond
	if seconds > 0 {
		pk.InstallsPerSecond = float64(pk.Installs) / seconds
	}
	for _, s := range stats {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	if w := notOnlyHitsOf(o.Client.Prefix, before, after); w != "" {
		pk.Warnings = append(pk.Warnings, w)
	}
	return res
}
