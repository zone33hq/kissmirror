package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The cold phase (bench OCI spec §5.2): images the mirror has never seen,
// pulled by many clients at once while the registry is serving. The warm run
// answers "how many runners does a warm node serve"; this one answers "what
// does a pull storm on images nobody has cached do" — how fast the mirror
// fills, whether it fetches each blob from the upstream once however many
// clients ask for it, and what a client waits while fills are in flight.
// Cold is where images differ most from raw files.

// Shapes of the cold phase.
const (
	// shapeStorm: every client pulls the same image at once, image after
	// image. The deduplication path: N clients, one fill per blob.
	shapeStorm = "storm"
	// shapeSpread: the cold set is dealt round-robin to the clients and
	// each pulls its own images, all at once. The fill-throughput path.
	shapeSpread = "spread"
)

// coldFollowed are the mirror's counters the cold phase reports: the
// client-facing ones run follows, and the upstream side, which is where a
// fill shows — requests and bytes to the registry, and the readers that
// joined a download already in flight instead of starting their own.
var coldFollowed = append(append([]string{}, followed...),
	"kissmirror_upstream_requests_total",
	"kissmirror_upstream_bytes_total",
	"kissmirror_download_readers_coalesced_total",
)

// coldResults is what the cold phase measured.
type coldResults struct {
	V        int    `json:"v"`
	Phase    string `json:"phase"`
	Format   string `json:"format"`
	Profile  string `json:"profile"`
	Label    string `json:"label,omitempty"`
	Mirror   string `json:"mirror"`
	Prefix   string `json:"prefix,omitempty"`
	Platform string `json:"platform"`
	Shape    string `json:"shape"`
	Round    int    `json:"round"`
	Copies   int    `json:"copies"`
	Images   int    `json:"images"`
	Clients  int    `json:"clients"` // as asked
	// ActiveClients are the clients that pulled: all of them in a storm,
	// at most one per image when the set is spread.
	ActiveClients int       `json:"active_clients"`
	StartedAt     time.Time `json:"started_at"`
	Seconds       float64   `json:"seconds"` // the wall time of the shape

	Pulls          int     `json:"pulls"`
	Failed         int     `json:"failed"`
	PullP50Seconds float64 `json:"pull_p50_seconds"`
	PullP95Seconds float64 `json:"pull_p95_seconds"`
	PullMaxSeconds float64 `json:"pull_max_seconds"`

	ClientBytes            int64   `json:"client_bytes"`
	RegistryBytes          int64   `json:"registry_bytes"`
	ClientBytesPerSecond   float64 `json:"client_bytes_per_second"`
	RegistryBytesPerSecond float64 `json:"registry_bytes_per_second"`

	// Blobs are the distinct configs and layers the pulls named, and
	// FetchesPerBlob how many of them the registry answered a GET for how
	// many times ("1": every blob once is the only good answer, "0" is a
	// blob the mirror already held, "2" a deduplication bug).
	Blobs          int            `json:"blobs"`
	FetchesPerBlob map[string]int `json:"fetches_per_blob"`
	// OverFetched lists every path of the round the registry answered more
	// than one GET for: blobs, manifests by digest, and tags, which are
	// allowed one GET and any number of HEADs (OCI spec §6.3).
	OverFetched []overFetch `json:"over_fetched,omitempty"`
	// Unfetched counts the paths the pulls named (tags, manifests by
	// digest, blobs) that the registry never answered a GET for: the mirror
	// held them already, so the round was not cold and its figures are warm
	// ones. The phase fails on it.
	Unfetched int `json:"unfetched"`
	// The HEADs the registry answered on the round's paths, by kind: on a
	// tag it is the mirror revalidating it (allowed in any number, OCI spec
	// §6.3); on a manifest by digest or a blob it is something else, reported
	// and not failed.
	TagHeads    int `json:"tag_heads"`
	DigestHeads int `json:"digest_manifest_heads"`
	BlobHeads   int `json:"blob_heads"`

	Warnings []string `json:"warnings"`

	ErrorSamples  []string           `json:"error_samples,omitempty"`
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

type overFetch struct {
	Path string `json:"path"`
	GETs int    `json:"gets"`
}

func coldCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("cold", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		tree     = fs.String("tree", "bench-tree", "directory the images live in; the round is generated into it when missing")
		profile  = fs.String("profile", "profiles/oci.json", "the image (or package) shapes of the cold set (a file, else the copy built into loadgen); a package format's default is profiles/<format>.json")
		seed     = fs.Uint64("seed", 1, "seed of the generator and of the clients' platform choice")
		round    = fs.Int("round", 0, "the cold round: repositories cold<R>/<name>-<c> (packages cold<R>-bench<c>-<name>), digests no other round has; 0 (the default) is one more than the highest round the tree holds")
		copies   = fs.Int("cold-copies", 1, "copies of every image (or package) of the profile in the round")
		listen   = fs.String("listen", ":9080", "address the registry is served on (the mirror's oci repo points here)")
		mirror   = fs.String("mirror", "", "the mirror's base URL, e.g. http://host:8080")
		prefix   = fs.String("prefix", "", "oci: the repo's segment in /v2/<prefix>/<image>, empty for the mirror's default OCI repo; a package format: the repo's path (default: the format's name)")
		platform = fs.String("platform", "linux/amd64", "the platform every pull asks for, or any (one of the image's, at random)")
		shape    = fs.String("shape", shapeStorm, "storm (every client pulls the same image at once, image after image) or spread (the set dealt round-robin, all at once)")
		clients  = fs.Int("clients", 20, "concurrent clients, three connections each")
		timeout  = fs.Duration("request-timeout", 10*time.Minute, "deadline of one request (a cold layer crosses two links)")
		insecure = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it")
		label    = fs.String("label", "", "name of this measurement in the report")
		metrics  = fs.String("metrics", "", "the mirror's metrics endpoint; the default is <mirror>/_metrics")
		noScrape = fs.Bool("no-metrics", false, "do not scrape /_metrics around the phase")
		out      = fs.String("out", "", "write the results as JSON to this file")
		format   = fs.String("format", formatOCI, "oci (images and a registry) "+pkgFormatHelp()+" (packages and their upstream)")
		lockfile = fs.Bool("lockfile", false, "a package format that has lockfiles (npm): install the files only, and leave the metadata for the mirror to fetch")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	switch {
	case *mirror == "":
		return fmt.Errorf("loadgen: --mirror is required")
	case *clients < 1:
		return fmt.Errorf("loadgen: --clients must be at least 1")
	case *round < 0:
		return fmt.Errorf("loadgen: --round must be at least 1 (or 0 for the next round of the tree)")
	case *shape != shapeStorm && *shape != shapeSpread:
		return fmt.Errorf("loadgen: --shape %q is not storm or spread", *shape)
	}
	if *format != formatOCI {
		f, ok := lookupPkgFormat(*format)
		if !ok {
			return unknownFormat(*format, false)
		}
		if flagSet(fs, "platform") {
			return fmt.Errorf("loadgen: --platform does not apply to --format %s", *format)
		}
		o := pkgColdOptions{
			Tree: *tree, Profile: *profile, Listen: *listen, Mirror: *mirror, Prefix: *prefix, Shape: *shape,
			Label: *label, Metrics: *metrics, Out: *out, Seed: *seed, Round: *round, Copies: *copies, Clients: *clients,
			Timeout: *timeout, Insecure: *insecure, Scrape: !*noScrape, Lockfile: *lockfile,
		}
		if !flagSet(fs, "profile") {
			o.Profile = f.defaultProfile()
		}
		if o.Prefix == "" {
			o.Prefix = f.name()
		}
		return coldPkg(f, o, stdout)
	}
	if *lockfile {
		return fmt.Errorf("loadgen: --lockfile does not apply to --format oci")
	}
	if err := checkOCIMirror(*mirror); err != nil {
		return err
	}
	p, err := readProfile(*profile)
	if err != nil {
		return err
	}
	if *round == 0 {
		existing, err := readOCITree(filepath.Join(*tree, "manifest.json"), true)
		if err != nil {
			return err
		}
		*round = nextRound(existing)
	}
	set := coldSet(*round)
	fmt.Fprintf(stdout, "generating round %d (%d cop%s of profile %s) in %s\n", *round, *copies, plural(*copies, "y", "ies"), p.name, *tree)
	t, err := writeSet(*tree, p, *seed, set, *copies, stdout)
	if err != nil {
		return err
	}
	images := withPlatform(t.imagesOf(set), *platform)
	if len(images) == 0 {
		return fmt.Errorf("loadgen: no image of round %d has the platform %s", *round, *platform)
	}
	reg := newSeedRegistry(*tree, t)
	srv, addr, err := serveRegistry(reg, *listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "registry on http://%s/v2/ (the whole tree)\n", addr)

	url := *metrics
	if url == "" {
		url = metricsURL(*mirror)
	}
	res, err := cold(context.Background(), coldOptions{
		Pull: pullOptions{Mirror: *mirror, Prefix: *prefix, Timeout: *timeout, VerifyBlobs: true, Insecure: *insecure,
			MissHint: hintUpstream},
		Registry: reg, Images: images, Platform: *platform, Shape: *shape, Clients: *clients, Seed: *seed,
		MetricsURL: url, Scrape: !*noScrape,
	}, stdout)
	if err != nil {
		return err
	}
	res.Profile, res.Label, res.Round, res.Copies = p.name, *label, *round, *copies
	if res.cached() {
		res.Warnings = append(res.Warnings, fmt.Sprintf("round %d was already cached on this mirror: %d paths never reached "+
			"the registry, so these are warm figures; use a new --round, or omit it (the next round is chosen from the tree)",
			res.Round, res.Unfetched))
	}
	if *out != "" {
		if err := writeJSON(*out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", *out)
	}
	fmt.Fprint(stdout, res.Markdown())
	if res.Failed > 0 || len(res.OverFetched) > 0 {
		return fmt.Errorf("loadgen: cold: %d of %d pulls failed and %d objects were fetched from the registry more than once",
			res.Failed, res.Pulls, len(res.OverFetched))
	}
	if res.cached() {
		return fmt.Errorf("loadgen: cold: round %d was already cached on this mirror (%d paths never reached the registry): "+
			"use a new --round, or omit it", res.Round, res.Unfetched)
	}
	return nil
}

// cached reports whether the round was already on the mirror: paths that
// were answered and never reached the registry. It is only said of a phase in
// which every pull succeeded: when pulls failed, the failure is what happened
// (a routing mistake, a mirror that cannot reach the registry), and a round
// that nobody could pull is not a cached one.
func (r *coldResults) cached() bool { return r.Unfetched > 0 && r.Failed == 0 }

// nextRound is one more than the highest cold round the tree holds, 1 for a
// tree with none. The tree lives with the client, so a second measurement
// gets an unseen round by default; a mirror that already holds the round
// anyway (an old mirror, a fresh tree) is caught by the unfetched check.
func nextRound(t *ociTree) int {
	highest := 0
	for set := range t.Sets {
		if n, err := strconv.Atoi(strings.TrimPrefix(set, "cold")); err == nil && strings.HasPrefix(set, "cold") {
			highest = max(highest, n)
		}
	}
	return highest + 1
}

// withPlatform keeps the images that have the platform, or all of them for
// "any".
func withPlatform(images []ociImage, platform string) []ociImage {
	if platform == "any" {
		return images
	}
	var out []ociImage
	for _, im := range images {
		for _, p := range im.Platforms {
			if p.Platform == platform {
				out = append(out, im)
				break
			}
		}
	}
	return out
}

type coldOptions struct {
	Pull       pullOptions
	Registry   *seedRegistry
	Images     []ociImage
	Platform   string
	Shape      string
	Clients    int
	Seed       uint64
	MetricsURL string
	Scrape     bool
}

// coldTally is what the clients report, under one lock: a cold phase is
// minutes of large transfers, and a lock per whole pull costs nothing.
type coldTally struct {
	mu      sync.Mutex
	times   hist
	pulls   int
	failed  int
	bytes   int64
	samples []string
	pulled  map[string]bool // blob and manifest paths the pulls named, by registry path
}

func (c *coldTally) add(elapsed time.Duration, n int64, err error, paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pulls++
	c.bytes += n
	for _, p := range paths {
		c.pulled[p] = true
	}
	if err != nil {
		c.failed++
		if len(c.samples) < 10 {
			c.samples = append(c.samples, err.Error())
		}
		return
	}
	c.times.add(elapsed)
}

// cold runs one shape and reads what the registry was asked.
func cold(ctx context.Context, o coldOptions, stdout io.Writer) (*coldResults, error) {
	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the phase goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}
	sentBefore := o.Registry.bytesSent()

	// Spread deals the images to the clients: with more clients than images
	// the others would sit idle and the figure would claim them, so only as
	// many clients as images pull, and the report says so.
	active := o.Clients
	var warnings []string
	if o.Shape == shapeSpread && active > len(o.Images) {
		active = len(o.Images)
		warnings = append(warnings, fmt.Sprintf("spread deals one image per client: %d clients were asked for and %d pulled, "+
			"one per image of the round (raise --cold-copies for more)", o.Clients, active))
	}
	pullers := make([]*puller, active)
	rnds := make([]*rand.Rand, active)
	for i := range pullers {
		pullers[i] = newPuller(o.Pull)
		rnds[i] = rand.New(rand.NewPCG(o.Seed, uint64(i)))
	}
	defer func() {
		for _, p := range pullers {
			p.close()
		}
	}()
	tally := &coldTally{pulled: map[string]bool{}}
	one := func(i int, im *ociImage) {
		platform := platformOf(im, o.Platform, rnds[i])
		var n int64
		var paths []string
		t0 := time.Now()
		err := pullers[i].pull(ctx, im, platform, func(f fetch) {
			n += f.N
			if f.Err != nil {
				// Only an answered path says where the mirror got it
				// from: a failed one reached nothing, cached or not.
				return
			}
			switch {
			case f.Class == classBlob:
				paths = append(paths, "/v2/"+im.Repository+"/blobs/"+f.Digest)
			case f.Digest == im.Digest:
				// The tag's document is asked for by tag.
				paths = append(paths, "/v2/"+im.Repository+"/manifests/"+im.Tag)
			default:
				paths = append(paths, "/v2/"+im.Repository+"/manifests/"+f.Digest)
			}
		})
		tally.add(time.Since(t0), n, err, paths)
	}

	fmt.Fprintf(stdout, "cold %s: %d clients, %d images, platform %s, through %s\n",
		o.Shape, active, len(o.Images), o.Platform, o.Pull.Mirror)
	for _, w := range warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	start := time.Now()
	var wg sync.WaitGroup
	switch o.Shape {
	case shapeStorm:
		for k := range o.Images {
			for i := range active {
				wg.Add(1)
				go func() { defer wg.Done(); one(i, &o.Images[k]) }()
			}
			wg.Wait()
			fmt.Fprintf(stdout, "  %s: %d pulls in %.1f s so far\n", o.Images[k].Repository, active, time.Since(start).Seconds())
		}
	case shapeSpread:
		for i := range active {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := i; k < len(o.Images); k += active {
					one(i, &o.Images[k])
				}
			}()
		}
		wg.Wait()
	}
	elapsed := time.Since(start)

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}

	seconds := elapsed.Seconds()
	res := &coldResults{
		V: resultsVersion, Phase: "cold", Format: formatOCI, Mirror: o.Pull.Mirror, Prefix: o.Pull.Prefix,
		Platform: o.Platform, Shape: o.Shape, Images: len(o.Images), Clients: o.Clients, ActiveClients: active,
		Warnings:  append([]string{}, warnings...),
		StartedAt: start.UTC(), Seconds: seconds,
		Pulls: tally.pulls, Failed: tally.failed, ErrorSamples: tally.samples,
		PullP50Seconds: tally.times.quantile(0.50), PullP95Seconds: tally.times.quantile(0.95), PullMaxSeconds: tally.times.max,
		ClientBytes: tally.bytes, RegistryBytes: o.Registry.bytesSent() - sentBefore,
	}
	if seconds > 0 {
		res.ClientBytesPerSecond = float64(res.ClientBytes) / seconds
		res.RegistryBytesPerSecond = float64(res.RegistryBytes) / seconds
	}
	res.fetches(o.Images, tally.pulled, o.Registry.snapshot())
	if len(before) > 0 && len(after) > 0 {
		res.MetricsDelta = delta(before, after, coldFollowed)
		res.MetricsTotals = map[string]float64{}
		for _, f := range coldFollowed {
			res.MetricsTotals[f] = total(res.MetricsDelta, f)
		}
	}
	return res, nil
}

// fetches reads the registry's counts for the round: how many GETs each
// blob the pulls named was answered, and every path of the round's
// repositories that was answered more than one GET. The paths are those the
// registry saw, whatever the mirror asked — a mirror that fetched an index by
// digest after resolving its tag, or a blob that no client asked for, is
// counted too.
func (r *coldResults) fetches(images []ociImage, pulled map[string]bool, counts map[string]int) {
	repos := map[string]bool{}
	for _, im := range images {
		repos[im.Repository] = true
	}
	r.FetchesPerBlob = map[string]int{}
	for path := range pulled {
		gets := counts[countKey("GET", path)]
		if gets == 0 {
			r.Unfetched++
		}
		if !strings.Contains(path, "/blobs/") {
			continue
		}
		r.Blobs++
		r.FetchesPerBlob[strconv.Itoa(gets)]++
	}
	for key, n := range counts {
		method, path, _ := strings.Cut(key, " ")
		name, kind, ref := splitRoute(strings.TrimPrefix(path, "/v2/"))
		if !repos[name] {
			continue
		}
		switch {
		case method == "HEAD" && kind == "blobs":
			r.BlobHeads += n
		case method == "HEAD" && strings.HasPrefix(ref, "sha256:"):
			r.DigestHeads += n
		case method == "HEAD":
			r.TagHeads += n
		case method == "GET":
			if n > 1 {
				r.OverFetched = append(r.OverFetched, overFetch{Path: path, GETs: n})
			}
		}
	}
	sort.Slice(r.OverFetched, func(i, j int) bool { return r.OverFetched[i].Path < r.OverFetched[j].Path })
}

// Markdown is the cold phase's report.
func (r *coldResults) Markdown() string {
	var b strings.Builder
	title := "## KissMirror load generator, oci cold — " + r.Shape
	if r.Label != "" {
		title += ", " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	repo := "the mirror's default OCI repo"
	if r.Prefix != "" {
		repo = "prefix `" + r.Prefix + "`"
	}
	clients := fmt.Sprintf("%d clients", r.Clients)
	if r.ActiveClients != r.Clients {
		clients = fmt.Sprintf("%d clients asked for, %d pulled", r.Clients, r.ActiveClients)
	}
	fmt.Fprintf(&b, "- mirror: `%s` (%s), %s, platform %s\n", r.Mirror, repo, clients, r.Platform)
	cold := ""
	if r.Unfetched == 0 && len(r.OverFetched) == 0 && r.Failed == 0 {
		// Every pull succeeded and every path it named reached the
		// registry exactly once.
		cold = ", never pulled through this mirror before"
	}
	fmt.Fprintf(&b, "- round %d: %d images (%d cop%s of profile `%s`)%s\n",
		r.Round, r.Images, r.Copies, plural(r.Copies, "y", "ies"), r.Profile, cold)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| pulls | failed | pull p50 | pull p95 | pull max | wall | to the clients | from the registry |")
	fmt.Fprintln(&b, "|---:|---:|---:|---:|---:|---:|---:|---:|")
	fmt.Fprintf(&b, "| %d | %d | %s | %s | %s | %.1f s | %s (%.1f MB/s) | %s (%.1f MB/s) |\n\n",
		r.Pulls, r.Failed, ms(r.PullP50Seconds), ms(r.PullP95Seconds), ms(r.PullMaxSeconds), r.Seconds,
		human(float64(r.ClientBytes)), r.ClientBytesPerSecond/1e6, human(float64(r.RegistryBytes)), r.RegistryBytesPerSecond/1e6)

	fmt.Fprintf(&b, "Upstream fetches per blob (%d blobs): %s", r.Blobs, fetchesText(r.FetchesPerBlob))
	switch {
	case len(r.OverFetched) > 0:
		fmt.Fprintf(&b, " — **%d objects were fetched more than once: a deduplication failure**\n\n", len(r.OverFetched))
		fmt.Fprintln(&b, "| path | GETs |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, o := range r.OverFetched {
			fmt.Fprintf(&b, "| `%s` | %d |\n", o.Path, o.GETs)
		}
		fmt.Fprintln(&b)
	case r.Failed > 0:
		fmt.Fprintf(&b, " — **%d of %d pulls failed** (see the errors below)\n\n", r.Failed, r.Pulls)
	case r.cached():
		fmt.Fprintf(&b, " — **%d paths never reached the registry: the round was already cached, and these are not cold figures**\n\n",
			r.Unfetched)
	default:
		fmt.Fprint(&b, " — every blob once, however many clients asked\n\n")
	}
	fmt.Fprintf(&b, "- the registry answered %d HEADs on tags (revalidations, allowed in any number), %d on manifests by digest "+
		"and %d on blobs\n\n", r.TagHeads, r.DigestHeads, r.BlobHeads)
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}

	if len(r.MetricsDelta) > 0 {
		fmt.Fprintln(&b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "| series | delta |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(&b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(&b)
	}
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(&b, "Errors (first few, verbatim):")
		fmt.Fprintln(&b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(&b, "- `%s`\n", s)
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

// fetchesText is "1 GET × 34 blobs", or the distribution when it is not
// that.
func fetchesText(m map[string]int) string {
	keys := make([]int, 0, len(m))
	for k := range m {
		n, _ := strconv.Atoi(k)
		keys = append(keys, n)
	}
	sort.Ints(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d GET%s × %d blobs", k, plural(k, "", "s"), m[strconv.Itoa(k)]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
