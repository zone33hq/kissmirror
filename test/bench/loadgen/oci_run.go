package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// ociRunFlags are run's flags for the oci format.
type ociRunFlags struct {
	Mirror, Tree, Manifest, Prefix, Platform string
	Clients                                  int
	Duration, Timeout                        time.Duration
	Seed                                     uint64
	Insecure, Scrape                         bool
	Label, Metrics, Out                      string
}

// runOCICmd is `run --format oci` (bench OCI spec §5.3): no upstream runs,
// and the clients pull warm images for the duration.
func runOCICmd(f ociRunFlags, stdout io.Writer) error {
	if err := checkOCIMirror(f.Mirror); err != nil {
		return err
	}
	path := f.Manifest
	if path == "" {
		path = filepath.Join(f.Tree, "manifest.json")
	}
	t, err := readOCITree(path, false)
	if err != nil {
		return err
	}
	images, err := runnable(t.imagesOf(warmSet), f.Platform)
	if err != nil {
		return err
	}
	url := f.Metrics
	if url == "" {
		url = metricsURL(f.Mirror)
	}
	res, err := runOCI(context.Background(), ociRunOptions{
		Pull:    pullOptions{Mirror: f.Mirror, Prefix: f.Prefix, Timeout: f.Timeout, Insecure: f.Insecure},
		Images:  images,
		Profile: t.Sets[warmSet].Profile, Platform: f.Platform, Clients: f.Clients, Duration: f.Duration,
		Seed: f.Seed, Label: f.Label, MetricsURL: url, Scrape: f.Scrape,
	}, stdout)
	if err != nil {
		return err
	}
	if f.Out != "" {
		if err := writeJSON(f.Out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", f.Out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

// runnable keeps the images that have the platform, or all of them for
// "any", and refuses a set where none does.
func runnable(images []ociImage, platform string) ([]ociImage, error) {
	if len(images) == 0 {
		return nil, errNoWarm
	}
	out := withPlatform(images, platform)
	if len(out) == 0 {
		return nil, fmt.Errorf("loadgen: no warm image has the platform %s (--platform any takes each image's own)", platform)
	}
	return out, nil
}

type ociRunOptions struct {
	Pull       pullOptions
	Images     []ociImage
	Profile    string
	Platform   string
	Clients    int
	Duration   time.Duration
	Seed       uint64
	Label      string
	MetricsURL string
	Scrape     bool
}

// platformOf is the platform a pull asks for: the fixed one, or one of the
// image's at random.
func platformOf(im *ociImage, platform string, rnd *rand.Rand) string {
	if platform == "any" {
		return im.Platforms[rnd.IntN(len(im.Platforms))].Platform
	}
	return platform
}

// ociRunResults is what only an oci run reports (bench OCI spec §5.3).
//
// PullEquivalentsPerSecond is the headline: the blob bytes per second
// divided by the mean bytes of one pull of the set on the platform(s) the run
// asked for. Unlike Pulls, it does not depend on the duration: on a profile
// whose heaviest pull takes minutes at a client's share of the link, a short
// window completes the small images only, and pulls/s then counts alpine
// while the link carried cuda. PerImage and Warnings say when that happened.
type ociRunResults struct {
	Profile  string `json:"profile"`
	Prefix   string `json:"prefix"`
	Platform string `json:"platform"`
	Images   int    `json:"images"` // the warm images the clients chose from

	PullEquivalentsPerSecond float64 `json:"pull_equivalents_per_second"`
	MeanPullBytes            float64 `json:"mean_pull_bytes"`
	// Pulls are the pulls that completed within the window, every request
	// of them answered. Zero is a result, and is kept.
	Pulls          int64   `json:"pulls"`
	PullsPerSecond float64 `json:"pulls_per_second"`
	// CutBytes are the blob bytes of the transfers the deadline cut.
	CutBytes int64         `json:"cut_bytes"`
	PerImage []imageResult `json:"per_image"`
	Warnings []string      `json:"warnings"`
}

// imageResult is one warm image over the run: its whole pulls, their mean
// and p95 time, and every byte read for it, cut transfers included.
type imageResult struct {
	Image       string  `json:"image"`
	Pulls       int64   `json:"pulls"`
	MeanSeconds float64 `json:"mean_seconds"`
	P95Seconds  float64 `json:"p95_seconds"`
	Bytes       int64   `json:"bytes"`
}

// cutWarnShare is the share of the blob bytes above which the transfers the
// deadline cut make pulls/s and the blob latencies unrepresentative.
const cutWarnShare = 0.10

// ociClient is one client's counters: the classes' (clientStats, the raw
// run's type) and the images'. Each client owns its own and they are folded
// together once the run is over.
type ociClient struct {
	*clientStats
	images   map[string]*imageTally
	cutBytes int64
}

type imageTally struct {
	pulls int64
	bytes int64
	times hist
}

func newOCIClient() *ociClient {
	return &ociClient{
		clientStats: &clientStats{
			requests: map[string]int64{}, bytes: map[string]int64{},
			errors: map[string]int64{}, cut: map[string]int64{},
			hists: map[string]*hist{classManifest: {}, classBlob: {}},
		},
		images: map[string]*imageTally{},
	}
}

func (c *ociClient) image(repo string) *imageTally {
	t := c.images[repo]
	if t == nil {
		t = &imageTally{}
		c.images[repo] = t
	}
	return t
}

// meanPullBytes is the mean bytes of one pull (config and layers) over the
// images, each weighted equally, on the platform or, for "any", averaged
// over the image's platforms, as the clients choose them.
func meanPullBytes(images []ociImage, platform string) float64 {
	var sum float64
	for _, im := range images {
		var n, k float64
		for _, p := range im.Platforms {
			if platform == "any" || p.Platform == platform {
				n += float64(p.bytes())
				k++
			}
		}
		if k > 0 {
			sum += n / k
		}
	}
	if len(images) == 0 {
		return 0
	}
	return sum / float64(len(images))
}

// runOCI is the measurement: Clients goroutines, each a puller of its own
// (three connections, as a runtime has), pulling a warm image chosen at
// random until the duration is up. Every request must be a hit — nothing
// else is serving, so anything else is a cache that was not filled or that
// lost what it held. The window is exact, as raw's: the deadline cuts the
// transfers in flight and the bytes they had read are counted.
func runOCI(ctx context.Context, o ociRunOptions, stdout io.Writer) (*results, error) {
	if len(o.Images) == 0 {
		return nil, errNoWarm
	}
	// One pull first, outside the measurement: a wrong URL or prefix, a
	// mirror that is not up or a cache that was never filled says so now
	// rather than after a minute of errors.
	probe := newPuller(o.Pull)
	im := &o.Images[0]
	err := pullCached(ctx, probe, im, platformOf(im, o.Platform, rand.New(rand.NewPCG(o.Seed, 0))), nil)
	probe.close()
	if err != nil {
		if errors.Is(err, errRouting) {
			return nil, err
		}
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --format oci --mirror …)", err)
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	fmt.Fprintf(stdout, "running %d clients for %s against %s (%d warm images, platform %s)\n",
		o.Clients, o.Duration, o.Pull.Mirror, len(o.Images), o.Platform)
	clients := make([]*ociClient, o.Clients)
	var wg sync.WaitGroup
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	for i := range o.Clients {
		c := newOCIClient()
		clients[i] = c
		wg.Add(1)
		go func(i int, c *ociClient) {
			defer wg.Done()
			p := newPuller(o.Pull)
			defer p.close()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			for runCtx.Err() == nil {
				im := &o.Images[rnd.IntN(len(o.Images))]
				tally := c.image(im.Repository)
				whole := true
				t0 := time.Now()
				err := p.pull(runCtx, im, platformOf(im, o.Platform, rnd), func(f fetch) {
					tally.bytes += f.N
					switch {
					case f.Err != nil && runCtx.Err() != nil:
						// The deadline: the bytes are part of the
						// measurement, the request is not.
						c.bytes[f.Class] += f.N
						c.cut[f.Class]++
						if f.Class == classBlob {
							c.cutBytes += f.N
						}
						whole = false
					case f.Err != nil:
						c.fail(f.Class, f.Err)
						whole = false
					case f.Cache != "hit":
						c.fail(f.Class, fmt.Errorf("loadgen: %s %s answered %q, not hit", im.Repository, f.Digest, f.Cache))
						whole = false
					default:
						c.requests[f.Class]++
						c.bytes[f.Class] += f.N
						c.hists[f.Class].add(f.Elapsed)
					}
				})
				if err == nil && whole {
					tally.pulls++
					tally.times.add(time.Since(t0))
				}
			}
		}(i, c)
	}
	wg.Wait()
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
	res := assembleOCI(o, clients, start, elapsed, before, after)
	for _, w := range res.OCI.Warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	return res, nil
}

// assembleOCI folds the per-client counters into the report. Every client
// asks for both classes, so each row's clients is all of them.
func assembleOCI(o ociRunOptions, clients []*ociClient, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	seconds := elapsed.Seconds()
	res := &results{
		V: resultsVersion, Phase: "run", Format: formatOCI, Label: o.Label,
		Mirror: o.Pull.Mirror, StartedAt: start.UTC(), Seconds: seconds, Clients: o.Clients,
		Classes: map[string]*classResult{},
		OCI: &ociRunResults{
			Profile: o.Profile, Prefix: o.Pull.Prefix, Platform: o.Platform, Images: len(o.Images),
			MeanPullBytes: meanPullBytes(o.Images, o.Platform), PerImage: []imageResult{}, Warnings: []string{},
		},
	}
	totals := &hist{}
	overall := &classResult{Clients: o.Clients}
	for _, class := range []string{classManifest, classBlob} {
		h := &hist{}
		c := &classResult{Clients: o.Clients}
		for _, s := range clients {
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

	oci := res.OCI
	for _, im := range o.Images {
		ir := imageResult{Image: im.Repository}
		h := &hist{}
		for _, c := range clients {
			if t := c.images[im.Repository]; t != nil {
				ir.Pulls += t.pulls
				ir.Bytes += t.bytes
				h.merge(&t.times)
			}
		}
		ir.MeanSeconds, ir.P95Seconds = h.mean(), h.quantile(0.95)
		oci.PerImage = append(oci.PerImage, ir)
		oci.Pulls += ir.Pulls
		if ir.Pulls == 0 {
			oci.Warnings = append(oci.Warnings, fmt.Sprintf("%s completed no pull in %.0f s: pulls/s counts the "+
				"other images only; read pull-equivalents/s, or lengthen the duration or lower the clients", im.Repository, seconds))
		}
	}
	for _, c := range clients {
		oci.CutBytes += c.cutBytes
	}
	blob := res.Classes[classBlob]
	if blob.Bytes > 0 && float64(oci.CutBytes) > cutWarnShare*float64(blob.Bytes) {
		oci.Warnings = append(oci.Warnings, fmt.Sprintf("%.0f %% of the blob bytes belong to transfers the deadline cut: "+
			"the blob latencies and pulls/s leave those transfers out; lengthen the duration or lower the clients",
			100*float64(oci.CutBytes)/float64(blob.Bytes)))
	}
	if seconds > 0 {
		oci.PullsPerSecond = float64(oci.Pulls) / seconds
	}
	if oci.MeanPullBytes > 0 {
		oci.PullEquivalentsPerSecond = blob.BytesPerSecond / oci.MeanPullBytes
	}
	for _, s := range clients {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	if w := notOnlyHits(before, after); w != "" {
		oci.Warnings = append(oci.Warnings, w)
	}
	return res
}

// notOnlyHits reads the mirror's own counters over the window: a warm run
// should see nothing but hits. The clients cannot tell, because the mirror
// answers a tag it served stale with X-KissMirror-Cache: hit; its counters
// say stale. Only oci series count, so that other traffic on a shared mirror
// does not raise the warning. Empty when both scrapes did not answer.
func notOnlyHits(before, after snapshot) string {
	if len(before) == 0 || len(after) == 0 {
		return ""
	}
	var all float64
	others := map[string]float64{}
	for _, s := range delta(before, after, []string{"kissmirror_client_requests_total"}) {
		if !strings.Contains(s.Series, `format="oci"`) {
			continue
		}
		all += s.Value
		if m := resultLabel.FindStringSubmatch(s.Series); m != nil && m[1] != "hit" {
			others[m[1]] += s.Value
		}
	}
	if len(others) == 0 {
		return ""
	}
	var n float64
	var parts []string
	for _, r := range slices.Sorted(maps.Keys(others)) {
		n += others[r]
		parts = append(parts, fmt.Sprintf("%s %.0f", r, others[r]))
	}
	return fmt.Sprintf("the mirror's counters show not only hits: %.0f of %.0f oci requests in the window were %s; "+
		"the clients were told hit, but this is not a pure-hit figure; give the bench repo a tag ttl longer than the run "+
		"(ttl: 8760h) and seed again", n, all, strings.Join(parts, ", "))
}

// resultLabel finds a series' result label.
var resultLabel = regexp.MustCompile(`result="([^"]*)"`)

// ociMarkdown is the oci run's table: the same columns as raw's, with rows
// named for what they are; the pull-equivalents per second a node sustains,
// then the whole pulls and each image's, and what makes them unrepresentative.
func (r *results) ociMarkdown() string {
	var b strings.Builder
	o := r.OCI
	title := "## KissMirror load generator, oci"
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	repo := "the mirror's default OCI repo"
	if o.Prefix != "" {
		repo = "prefix `" + o.Prefix + "`"
	}
	fmt.Fprintf(&b, "- mirror: `%s` (%s), %d clients, %.1f s, platform %s\n", r.Mirror, repo, r.Clients, r.Seconds, o.Platform)
	fmt.Fprintf(&b, "- images: %d warm images of profile `%s`, each pull a whole image as a runtime pulls it (layers three at a time)\n",
		o.Images, o.Profile)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, class := range []string{classManifest, classBlob} {
		ociRow(&b, class, r.Classes[class])
	}
	ociRow(&b, "**total**", r.Total)
	fmt.Fprintf(&b, "\n**%.1f pull-equivalents/s** (blob bytes per second over the mean pull of the set, %s)\n\n",
		o.PullEquivalentsPerSecond, human(o.MeanPullBytes))
	fmt.Fprintf(&b, "- whole pulls: %.1f pulls/s (%d in %.1f s)\n\n", o.PullsPerSecond, o.Pulls, r.Seconds)
	fmt.Fprintln(&b, "| image | pulls | mean | p95 | bytes |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|")
	for _, im := range o.PerImage {
		fmt.Fprintf(&b, "| `%s` | %d | %s | %s | %s |\n", im.Image, im.Pulls, ms(im.MeanSeconds), ms(im.P95Seconds), human(float64(im.Bytes)))
	}
	fmt.Fprintln(&b)
	for _, w := range o.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}
	fmt.Fprint(&b, ociFigureMeaning)
	if r.Total != nil && r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}
	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

const ociFigureMeaning = "" +
	"- **manifest**: every request for a tag, an index or a platform's manifest — the metadata of a pull, " +
	"and what a runner waits on before the first layer.\n" +
	"- **blob**: every config and layer; its throughput is what the link carried to the runners, and its " +
	"latency is the time of one whole blob, from a few hundred bytes to the heavy image's layers.\n" +
	"- **pull-equivalents/s**: the blob throughput in pulls of the set's mean size — the figure that does not depend " +
	"on the duration; **pulls/s** counts whole pulls, every request answered from the cache, and favours the small " +
	"images when the heavy ones cannot finish in the window.\n\n"

func ociRow(b *strings.Builder, name string, c *classResult) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "| %s | %d | %.0f | %s | %.1f MB/s (%s) | %s | %s | %s | %s | %d |\n",
		name, c.Requests, c.RequestsPerSecond, human(float64(c.Bytes)), c.BytesPerSecond/1e6, bits(c.BytesPerSecond),
		ms(c.P50Seconds), ms(c.P95Seconds), ms(c.P99Seconds), ms(c.MaxSeconds), c.Errors)
}

// errNoWarm is what run says about a tree nobody seeded.
var errNoWarm = errors.New("loadgen: the tree holds no warm image — run `loadgen seed --format oci` first")
