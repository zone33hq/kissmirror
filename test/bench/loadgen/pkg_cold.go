package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The cold phase of the package formats (bench packages spec §5): a round
// of packages the mirror has never seen, installed by many clients at once
// while the upstream is serving. The rules are oci's (bench OCI spec §5.2,
// as amended): every upstream path the round names must be fetched exactly
// once however many clients ask — more is a deduplication failure, none is
// a round that was already cached, unless installs failed, in which case
// the failure is what happened.

// pkgColdOptions are cold's flags for a package format.
type pkgColdOptions struct {
	Tree, Profile, Listen, Mirror, Prefix string
	Shape, Label, Metrics, Out            string
	Seed                                  uint64
	Round, Copies, Clients                int
	Timeout                               time.Duration
	Insecure, Scrape, Lockfile            bool
}

// pkgColdResults is what the cold phase of a package format measured.
type pkgColdResults struct {
	V        int    `json:"v"`
	Phase    string `json:"phase"`
	Format   string `json:"format"`
	Profile  string `json:"profile"`
	Label    string `json:"label,omitempty"`
	Mirror   string `json:"mirror"`
	Prefix   string `json:"prefix"`
	Shape    string `json:"shape"`
	Lockfile bool   `json:"lockfile"`
	Round    int    `json:"round"`
	Copies   int    `json:"copies"`
	Packages int    `json:"packages"`
	Clients  int    `json:"clients"` // as asked
	// ActiveClients installed: all of them in a storm, at most one per
	// package when the round is spread.
	ActiveClients int       `json:"active_clients"`
	StartedAt     time.Time `json:"started_at"`
	Seconds       float64   `json:"seconds"`

	Installs int `json:"installs"`
	Failed   int `json:"failed"` // installs
	// PrepareFailed counts the clients whose update (prepare) failed,
	// apart from the installs (review 1 M4).
	PrepareFailed     int     `json:"prepare_failed"`
	InstallP50Seconds float64 `json:"install_p50_seconds"`
	InstallP95Seconds float64 `json:"install_p95_seconds"`
	InstallMaxSeconds float64 `json:"install_max_seconds"`

	ClientBytes            int64   `json:"client_bytes"`
	UpstreamBytes          int64   `json:"upstream_bytes"`
	ClientBytesPerSecond   float64 `json:"client_bytes_per_second"`
	UpstreamBytesPerSecond float64 `json:"upstream_bytes_per_second"`

	// Paths are the upstream paths the round names (every metadata document
	// and file an install makes the mirror fetch, and what the set shares),
	// and FetchesPerPath how many of them the upstream answered a GET for
	// how many times: "1" for every one is the only good answer.
	Paths          int            `json:"paths"`
	FetchesPerPath map[string]int `json:"fetches_per_path"`
	OverFetched    []overFetch    `json:"over_fetched,omitempty"`
	Unfetched      int            `json:"unfetched"`
	// Missing lists the round's paths never fetched, and Unexpected the
	// paths the upstream answered that the round does not name: with some
	// round paths fetched and others not, they are what the mirror asked
	// for instead (review 1 I4).
	Missing    []string    `json:"missing,omitempty"`
	Unexpected []overFetch `json:"unexpected,omitempty"`
	// Heads are the HEADs the upstream answered on the round's paths:
	// reported, not failed.
	Heads int `json:"heads"`

	Warnings      []string           `json:"warnings"`
	ErrorSamples  []string           `json:"error_samples,omitempty"`
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

// cached reports whether the round was already on the mirror: every install
// and update succeeded and not one path of the round, nor any other, reached
// the upstream. Some fetched and some not is not a cached round (mismatched).
func (r *pkgColdResults) cached() bool {
	return r.Paths > 0 && r.Unfetched == r.Paths && len(r.Unexpected) == 0 && r.succeeded()
}

// mismatched reports a round the mirror fetched otherwise than the manifest
// says: some of its paths never asked while others were, or paths asked
// that the round does not name. Only said when everything succeeded: a
// failure is what happened otherwise.
func (r *pkgColdResults) mismatched() bool {
	return r.succeeded() && !r.cached() && (r.Unfetched > 0 || len(r.Unexpected) > 0)
}

func (r *pkgColdResults) succeeded() bool { return r.Failed == 0 && r.PrepareFailed == 0 }

// coldPkg is `cold --format <f>`.
func coldPkg(f pkgFormat, o pkgColdOptions, stdout io.Writer) error {
	if err := checkPkgMirror(o.Mirror); err != nil {
		return err
	}
	if o.Lockfile && !f.lockfile() {
		return fmt.Errorf("loadgen: --lockfile does not apply to --format %s", f.name())
	}
	p, err := f.readProfile(o.Profile)
	if err != nil {
		return err
	}
	if o.Round == 0 {
		existing, err := readPkgTree(filepath.Join(o.Tree, "manifest.json"), f.name(), true)
		if err != nil {
			return err
		}
		o.Round = existing.nextRound()
	}
	set := coldSet(o.Round)
	name := profileNameOf(o.Profile)
	fmt.Fprintf(stdout, "generating round %d (%d cop%s of profile %s) in %s\n", o.Round, o.Copies, plural(o.Copies, "y", "ies"), name, o.Tree)
	t, err := writePkgSet(o.Tree, f, p, name, o.Seed, set, o.Copies, stdout)
	if err != nil {
		return err
	}
	up := newPkgUpstream(f.handler(o.Tree, t))
	srv, addr, err := serveRegistry(up, o.Listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "%s upstream on http://%s/ (the whole tree)\n", f.name(), addr)

	url := o.Metrics
	if url == "" {
		url = metricsURL(o.Mirror)
	}
	res, err := coldPkgRound(context.Background(), f, pkgColdRun{
		Client: pkgClientOptions{Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, VerifyFiles: true,
			Insecure: o.Insecure, FilesOnly: o.Lockfile},
		Upstream: up, Packages: t.packagesOf(set), Shared: t.Sets[set].Shared,
		Shape: o.Shape, Clients: o.Clients, MetricsURL: url, Scrape: o.Scrape,
	}, stdout)
	if err != nil {
		return err
	}
	res.Profile, res.Label, res.Round, res.Copies = name, o.Label, o.Round, o.Copies
	if res.cached() {
		res.Warnings = append(res.Warnings, fmt.Sprintf("round %d was already cached on this mirror: %d paths never reached "+
			"the upstream, so these are warm figures; use a new --round, or omit it (the next round is chosen from the tree)",
			res.Round, res.Unfetched))
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", o.Out)
	}
	fmt.Fprint(stdout, res.Markdown())
	if !res.succeeded() || len(res.OverFetched) > 0 {
		return fmt.Errorf("loadgen: cold: %d of %d installs and %d updates failed, and %d paths were fetched from the upstream more than once",
			res.Failed, res.Installs, res.PrepareFailed, len(res.OverFetched))
	}
	if res.cached() {
		return fmt.Errorf("loadgen: cold: round %d was already cached on this mirror (%d paths never reached the upstream): "+
			"use a new --round, or omit it", res.Round, res.Unfetched)
	}
	if res.mismatched() {
		return fmt.Errorf("loadgen: cold: %d of %d round paths never reached the upstream while the others did, and the upstream "+
			"answered %d paths outside the round: the mirror asked for other paths than the manifest's (listed in the report)",
			res.Unfetched, res.Paths, len(res.Unexpected))
	}
	return nil
}

// pkgColdRun is one shape over one round.
type pkgColdRun struct {
	Client     pkgClientOptions
	Upstream   *pkgUpstream
	Packages   []pkgPackage
	Shared     []pkgObject
	Shape      string
	Clients    int
	MetricsURL string
	Scrape     bool
}

// pkgColdTally is what the clients report, under one lock: a lock per whole
// install costs nothing next to a cold fill.
type pkgColdTally struct {
	mu       sync.Mutex
	times    hist
	installs int
	failed   int
	prepares int // failed
	bytes    int64
	samples  []string
}

// add records one install, or a prepare when install is false: its bytes
// always, and a failure as a failure of the phase either way.
func (c *pkgColdTally) add(elapsed time.Duration, fs []pkgFetch, install bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range fs {
		c.bytes += x.N
	}
	if install {
		c.installs++
	}
	if err := fetchesErr(fs); err != nil {
		if install {
			c.failed++
		} else {
			c.prepares++
		}
		if len(c.samples) < 10 {
			c.samples = append(c.samples, err.Error())
		}
		return
	}
	if install {
		c.times.add(elapsed)
	}
}

// coldPkgRound runs one shape and reads what the upstream was asked. Every
// client prepares first, all at once — for apt, the update the round's
// suite needs, whose InRelease and index the mirror must fetch once for the
// whole storm.
func coldPkgRound(ctx context.Context, f pkgFormat, o pkgColdRun, stdout io.Writer) (*pkgColdResults, error) {
	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the phase goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}
	sentBefore := o.Upstream.bytesSent()

	active := o.Clients
	var warnings []string
	if o.Shape == shapeSpread && active > len(o.Packages) {
		active = len(o.Packages)
		warnings = append(warnings, fmt.Sprintf("spread deals one package per client: %d clients were asked for and %d installed, "+
			"one per package of the round (raise --cold-copies for more)", o.Clients, active))
	}
	clients := make([]*pkgClient, active)
	for i := range clients {
		clients[i] = newPkgClient(o.Client)
	}
	defer func() {
		for _, c := range clients {
			c.close()
		}
	}()
	tally := &pkgColdTally{}
	one := func(i int, p *pkgPackage) {
		t0 := time.Now()
		fs := f.install(ctx, clients[i], p)
		tally.add(time.Since(t0), fs, true)
	}

	fmt.Fprintf(stdout, "cold %s: %d clients, %d packages, through %s\n", o.Shape, active, len(o.Packages), clients[0].repoBase())
	for _, w := range warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	start := time.Now()
	var wg sync.WaitGroup
	for i := range active {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A prepare that fails is a failure of the phase, not an
			// install: it is counted with the failures and sampled.
			tally.add(0, f.prepare(ctx, clients[i], o.Shared), false)
		}()
	}
	wg.Wait()
	switch o.Shape {
	case shapeStorm:
		for k := range o.Packages {
			for i := range active {
				wg.Add(1)
				go func() { defer wg.Done(); one(i, &o.Packages[k]) }()
			}
			wg.Wait()
		}
		fmt.Fprintf(stdout, "  %d packages, %d installs each, in %.1f s\n", len(o.Packages), active, time.Since(start).Seconds())
	case shapeSpread:
		for i := range active {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := i; k < len(o.Packages); k += active {
					one(i, &o.Packages[k])
				}
			}()
		}
		wg.Wait()
	}
	elapsed := time.Since(start)

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Client.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}
	seconds := elapsed.Seconds()
	res := &pkgColdResults{
		V: resultsVersion, Phase: "cold", Format: f.name(), Mirror: o.Client.Mirror, Prefix: o.Client.Prefix,
		Shape: o.Shape, Lockfile: o.Client.FilesOnly, Packages: len(o.Packages), Clients: o.Clients, ActiveClients: active,
		Warnings: append([]string{}, warnings...), StartedAt: start.UTC(), Seconds: seconds,
		Installs: tally.installs, Failed: tally.failed, PrepareFailed: tally.prepares, ErrorSamples: tally.samples,
		InstallP50Seconds: tally.times.quantile(0.50), InstallP95Seconds: tally.times.quantile(0.95), InstallMaxSeconds: tally.times.max,
		ClientBytes: tally.bytes, UpstreamBytes: o.Upstream.bytesSent() - sentBefore,
	}
	if seconds > 0 {
		res.ClientBytesPerSecond = float64(res.ClientBytes) / seconds
		res.UpstreamBytesPerSecond = float64(res.UpstreamBytes) / seconds
	}
	res.fetches(roundPaths(o.Packages, o.Shared), o.Upstream.snapshot())
	if len(before) > 0 && len(after) > 0 {
		res.MetricsDelta = delta(before, after, coldFollowed)
		res.MetricsTotals = map[string]float64{}
		for _, fam := range coldFollowed {
			res.MetricsTotals[fam] = total(res.MetricsDelta, fam)
		}
	}
	return res, nil
}

// roundPaths are the upstream paths a round names, once each: every
// object's Upstream, the shared ones included.
func roundPaths(packages []pkgPackage, shared []pkgObject) []string {
	seen := map[string]bool{}
	var out []string
	add := func(o pkgObject) {
		if o.Upstream != "" && !seen[o.Upstream] {
			seen[o.Upstream] = true
			out = append(out, o.Upstream)
		}
	}
	for _, o := range shared {
		add(o)
	}
	for _, p := range packages {
		for _, o := range p.objects() {
			add(o)
		}
	}
	sort.Strings(out)
	return out
}

// fetches reads the upstream's counts: for the round's paths, and every
// other path it answered, which during cold (the upstream serves nothing
// else) is a path the mirror asked for that the manifest does not predict.
func (r *pkgColdResults) fetches(paths []string, counts map[string]int) {
	r.Paths = len(paths)
	r.FetchesPerPath = map[string]int{}
	round := map[string]bool{}
	for _, p := range paths {
		round[p] = true
		gets := counts[countKey("GET", p)]
		r.FetchesPerPath[strconv.Itoa(gets)]++
		r.Heads += counts[countKey("HEAD", p)]
		switch {
		case gets == 0:
			r.Unfetched++
			r.Missing = append(r.Missing, p)
		case gets > 1:
			r.OverFetched = append(r.OverFetched, overFetch{Path: p, GETs: gets})
		}
	}
	for key, n := range counts {
		method, path, _ := strings.Cut(key, " ")
		if !round[path] && method != "HEAD" {
			r.Unexpected = append(r.Unexpected, overFetch{Path: key, GETs: n})
		}
	}
	sort.Slice(r.Unexpected, func(i, j int) bool { return r.Unexpected[i].Path < r.Unexpected[j].Path })
}
