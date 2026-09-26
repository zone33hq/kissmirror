package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"time"
)

func runCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		mirror   = fs.String("mirror", "", "base URL of the mirror's raw repo, e.g. http://host:8080/bench/; with --format oci the mirror itself, e.g. http://host:8080")
		tree     = fs.String("tree", "bench-tree", "directory the seed phase generated (where its manifest is)")
		manifest = fs.String("manifest", "", "manifest to replay; the default is <tree>/manifest.json")
		clients  = fs.Int("clients", 200, "concurrent clients, one keep-alive connection each (HA design §8: at least 200)")
		duration = fs.Duration("duration", 60*time.Second, "how long the clients request")
		mixFlag  = fs.String("mix", "90:10", "small:large share of the clients (90:10 with 200 clients: 180 loop on small files, 20 on large)")
		seed     = fs.Uint64("seed", 1, "seed of the request stream; the same seed asks for the same files")
		timeout  = fs.Duration("request-timeout", 10*time.Minute, "deadline of one request")
		insecure = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it (the self-signed HTTPS leg)")
		label    = fs.String("label", "", "name of this run in the report (the cloud bench uses http and https)")
		metrics  = fs.String("metrics", "", "the mirror's metrics endpoint; the default is <mirror host>/_metrics")
		noScrape = fs.Bool("no-metrics", false, "do not scrape /_metrics around the run")
		out      = fs.String("out", "", "write the results as JSON to this file")
		format   = fs.String("format", formatRaw, "raw (files), oci (image pulls of the warm set) "+pkgFormatHelp()+" (installs of the warm set)")
		prefix   = fs.String("prefix", "", "oci: the repo's segment in /v2/<prefix>/<image>, empty for the mirror's default OCI repo; a package format: the repo's path (default: the format's name)")
		platform = fs.String("platform", "linux/amd64", "oci: the platform every pull asks for, or any (one of the image's, at random)")
		metaOnly = fs.Bool("metadata-only", false, "a package format: each client loops the installs' metadata requests only, no file: the metadata figure, which whole installs bound by the link")
	)
	if err := fs.Parse(args); err != nil {
		// -h prints the flags and is not a failure; anything else has already
		// been reported by the flag package, usage included.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	if _, pkg := lookupPkgFormat(*format); *metaOnly && !pkg {
		return fmt.Errorf("loadgen: --metadata-only applies to the package formats only")
	}
	if *mirror == "" {
		return fmt.Errorf("loadgen: --mirror is required")
	}
	if *clients < 1 {
		return fmt.Errorf("loadgen: --clients must be at least 1")
	}
	switch *format {
	case formatRaw:
	case formatOCI:
		mixSet := false
		fs.Visit(func(f *flag.Flag) { mixSet = mixSet || f.Name == "mix" })
		if mixSet {
			return fmt.Errorf("loadgen: --mix does not apply to --format oci: a pull is its own mix of manifests and blobs")
		}
		return runOCICmd(ociRunFlags{
			Mirror: *mirror, Tree: *tree, Manifest: *manifest, Prefix: *prefix, Platform: *platform,
			Clients: *clients, Duration: *duration, Seed: *seed, Timeout: *timeout, Insecure: *insecure,
			Label: *label, Metrics: *metrics, Scrape: !*noScrape, Out: *out,
		}, stdout)
	default:
		f, ok := lookupPkgFormat(*format)
		if !ok {
			return unknownFormat(*format, true)
		}
		for _, name := range []string{"mix", "platform"} {
			if flagSet(fs, name) {
				return fmt.Errorf("loadgen: --%s does not apply to --format %s: an install is its own mix of metadata and files", name, *format)
			}
		}
		o := pkgRunFlags{
			Mirror: *mirror, Tree: *tree, Manifest: *manifest, Prefix: *prefix,
			Clients: *clients, Duration: *duration, Seed: *seed, Timeout: *timeout, Insecure: *insecure,
			Label: *label, Metrics: *metrics, Scrape: !*noScrape, Out: *out, MetadataOnly: *metaOnly,
		}
		if o.Prefix == "" {
			o.Prefix = f.name()
		}
		return runPkgCmd(f, o, stdout)
	}
	m, err := parseMix(*mixFlag)
	if err != nil {
		return err
	}
	path := *manifest
	if path == "" {
		path = filepath.Join(*tree, "manifest.json")
	}
	man, err := readManifest(path)
	if err != nil {
		return err
	}
	pools := man.byClass()
	small, large := m.counts(*clients)
	if small > 0 && len(pools[classSmall]) == 0 {
		return fmt.Errorf("loadgen: the mix puts %d clients on small files and the manifest holds none", small)
	}
	if large > 0 && len(pools[classLarge]) == 0 {
		return fmt.Errorf("loadgen: the mix puts %d clients on large files and the manifest holds none", large)
	}

	url := *metrics
	if url == "" {
		url = metricsURL(*mirror)
	}

	res, err := load(context.Background(), loadOptions{
		Mirror: *mirror, Manifest: man, Pools: pools, Clients: *clients, Duration: *duration,
		Mix: m, Seed: *seed, Timeout: *timeout, Insecure: *insecure, Label: *label,
		MetricsURL: url, Scrape: !*noScrape,
	}, stdout)
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeJSON(*out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", *out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

type loadOptions struct {
	Mirror     string
	Manifest   *manifest
	Pools      map[string][]seedie
	Clients    int
	Duration   time.Duration
	Mix        mix
	Seed       uint64
	Timeout    time.Duration
	Insecure   bool
	Label      string
	MetricsURL string
	Scrape     bool
}

// clientStats is what one client counted. Each client owns its own, so that
// the measurement never touches a shared cache line; they are folded together
// once the run is over.
type clientStats struct {
	class    string // the class this client loops on for the whole run
	requests map[string]int64
	bytes    map[string]int64
	errors   map[string]int64
	cut      map[string]int64 // requests the deadline cut, whose bytes are still counted
	hists    map[string]*hist
	samples  []string // the first few error messages, verbatim
}

func newClientStats(class string) *clientStats {
	s := &clientStats{
		class:    class,
		requests: map[string]int64{}, bytes: map[string]int64{},
		errors: map[string]int64{}, cut: map[string]int64{}, hists: map[string]*hist{},
	}
	for _, c := range []string{classSmall, classLarge} {
		s.hists[c] = &hist{}
	}
	return s
}

func (s *clientStats) fail(class string, err error) {
	s.errors[class]++
	if len(s.samples) < 3 {
		s.samples = append(s.samples, err.Error())
	}
}

// load is the measurement: Clients goroutines, each with its own connection
// and its own class for the whole run (see mix), asking for a file of that
// class until the duration is up, checking every answer's length and that it
// came from the cache.
//
// The window is exact: the run's context carries the deadline, so a transfer
// still in flight when the duration is up is cut there and the bytes it had
// read are counted. Waiting for it instead would add a drain during which
// fewer and fewer clients are active, and bytes/elapsed would under-report the
// link by whatever that drain cost.
func load(ctx context.Context, o loadOptions, stdout io.Writer) (*results, error) {
	// One request first, outside the measurement: a wrong URL, a mirror that
	// is not up or a cache that was never filled must say so now rather than
	// after a minute of errors.
	probe := newClient(o.Insecure, 1)
	buf := make([]byte, 1<<20)
	pool := o.Pools[classSmall]
	if len(pool) == 0 {
		pool = o.Pools[classLarge]
	}
	if len(pool) == 0 {
		return nil, errors.New("loadgen: the manifest holds no small or large file")
	}
	err := waitCached(ctx, probe, o.Mirror, pool[0], buf, o.Timeout)
	probe.CloseIdleConnections()
	if err != nil {
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --mirror …)", err)
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	classes := o.Mix.split(o.Clients)
	small, large := o.Mix.counts(o.Clients)
	fmt.Fprintf(stdout, "running %d clients for %s against %s (mix %s: %d small, %d large)\n",
		o.Clients, o.Duration, o.Mirror, o.Mix, small, large)
	stats := make([]*clientStats, o.Clients)
	var wg sync.WaitGroup
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	for i := range o.Clients {
		s := newClientStats(classes[i])
		stats[i] = s
		wg.Add(1)
		go func(i int, s *clientStats) {
			defer wg.Done()
			// One connection per client: what "200 concurrent clients" means
			// in the acceptance criterion is 200 sockets, not 200 goroutines
			// sharing a pool.
			c := newClient(o.Insecure, 1)
			defer c.CloseIdleConnections()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			buf := make([]byte, 1<<20)
			class := s.class
			files := o.Pools[class]
			if len(files) == 0 {
				return
			}
			for runCtx.Err() == nil {
				f := files[rnd.IntN(len(files))]
				t0 := time.Now()
				res, err := get(runCtx, c, o.Mirror, f, buf, o.Timeout)
				elapsed := time.Since(t0)
				if err != nil {
					// The deadline: what this request had read is part of the
					// measurement, the request itself is not (it has no
					// latency to report, only a truncated one).
					if runCtx.Err() != nil {
						s.bytes[class] += res.n
						s.cut[class]++
						return
					}
					s.fail(class, err)
					continue
				}
				if res.cache != "hit" {
					s.fail(class, fmt.Errorf("loadgen: %s answered %q, not hit", f.Path, res.cache))
					continue
				}
				s.requests[class]++
				s.bytes[class] += res.n
				s.hists[class].add(elapsed)
			}
		}(i, s)
	}
	wg.Wait()
	elapsed := time.Since(start)

	// The scrape is taken at the deadline: the mirror records a request when
	// its handler finishes, so the last responses of the run (and the ones
	// the deadline cut) may not be in it yet. A few requests out of a run's
	// total; the integration test polls for them rather than tolerating.
	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}

	return assemble(o, stats, start, elapsed, before, after), nil
}
