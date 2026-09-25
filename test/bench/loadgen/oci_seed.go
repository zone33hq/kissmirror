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

// seedReportVersion is the version of the oci seed report (--out), which
// bench/scaleway/report.py reads; it is the report's own, not the tree's.
const seedReportVersion = 1

// ociSeedOptions are seed's flags for the oci format.
type ociSeedOptions struct {
	Tree, Listen, Mirror, Prefix string
	Profile, Platform            string
	Seed                         uint64
	Copies, Concurrency, Sample  int
	Timeout                      time.Duration
	Insecure, Keep               bool
	Out                          string
}

// seedOCI is `seed --format oci` (bench OCI spec §5.1): generate the warm
// set, serve the whole tree as the registry the mirror's oci repo points at,
// pull every warm image through the mirror, prove on a sample that the
// mirror now answers every blob from its cache, and stop the registry.
func seedOCI(o ociSeedOptions, stdout io.Writer) error {
	if o.Mirror != "" {
		if err := checkOCIMirror(o.Mirror); err != nil {
			return err
		}
	}
	p, err := readProfile(o.Profile)
	if err != nil {
		return err
	}
	start := time.Now()
	fmt.Fprintf(stdout, "generating %d cop%s of the %d images of profile %s in %s\n",
		o.Copies, plural(o.Copies, "y", "ies"), len(p.Images), p.name, o.Tree)
	t, err := writeSet(o.Tree, p, o.Seed, warmSet, o.Copies, stdout)
	if err != nil {
		return err
	}
	generated := time.Since(start)
	warm := t.imagesOf(warmSet)

	srv, addr, err := serveRegistry(newSeedRegistry(o.Tree, t), o.Listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "registry on http://%s/v2/ (%d warm images, %s in the whole tree)\n", addr, len(warm), human(float64(t.bytes())))

	report := map[string]any{
		"v": seedReportVersion, "phase": "seed", "format": formatOCI, "profile": p.name, "copies": o.Copies,
		"tree": o.Tree, "upstream": "http://" + addr + "/", "images": len(warm),
		"bytes": t.bytes(), "generate_seconds": generated.Seconds(),
	}
	if o.Mirror != "" {
		f, err := fillOCI(context.Background(), pullOptions{
			Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, VerifyBlobs: true, Insecure: o.Insecure,
			MissHint: hintUpstream,
		}, warm, o.Platform, o.Concurrency, o.Sample, stdout)
		if err != nil {
			return err
		}
		report["fill"] = f
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, report); err != nil {
			return err
		}
	}
	if o.Keep {
		fmt.Fprintln(stdout, "serving the registry until SIGINT (--keep)")
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ociJob is one pull of the fill: an image and one of its platforms.
type ociJob struct {
	image    *ociImage
	platform string
}

// ociJobs lists the pulls that cover images on platform, or on every
// platform of each image for "all" (the fill's default, so that a run with
// `--platform any` finds every platform warm).
func ociJobs(images []ociImage, platform string) ([]ociJob, error) {
	var jobs []ociJob
	for i := range images {
		for _, p := range images[i].Platforms {
			if platform == "all" || platform == p.Platform {
				jobs = append(jobs, ociJob{&images[i], p.Platform})
			}
		}
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("loadgen: no image of the tree has the platform %s", platform)
	}
	return jobs, nil
}

// ociFillReport is what seed says about filling the cache with images.
type ociFillReport struct {
	Pulls    int     `json:"pulls"`
	Blobs    int     `json:"blobs"`
	Misses   int     `json:"misses"` // blobs the mirror fetched
	Hits     int     `json:"hits"`   // blobs it already held (a second seed)
	Bytes    int64   `json:"bytes"`
	Seconds  float64 `json:"seconds"`
	Verified int     `json:"verified"` // pulls done again with every blob a hit
}

// fillOCI pulls every job once through the mirror, concurrency pulls at a
// time, with every blob's digest checked, then pulls a sample again and
// insists that every blob is a hit: without that check a mirror that
// proxied every byte would produce a good-looking benchmark of the seed
// registry. A blob answered as anything but miss or hit during the fill is a
// failure for the same reason.
func fillOCI(ctx context.Context, o pullOptions, images []ociImage, platform string, concurrency, sampleN int, stdout io.Writer) (*ociFillReport, error) {
	jobs, err := ociJobs(images, platform)
	if err != nil {
		return nil, err
	}
	concurrency = max(concurrency, 1)
	start := time.Now()
	var (
		misses, hits, blobs atomic.Int64
		bytes, done         atomic.Int64
		failed              atomic.Pointer[error]
		wg                  sync.WaitGroup
		work                = make(chan ociJob)
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := func(err error) {
		if failed.CompareAndSwap(nil, &err) {
			cancel()
		}
	}
	progress := max(len(jobs)/10, 1)
	for range min(concurrency, len(jobs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := newPuller(o)
			defer p.close()
			for j := range work {
				err := p.pull(ctx, j.image, j.platform, func(f fetch) {
					bytes.Add(f.N)
					if f.Err != nil || f.Class != classBlob {
						return
					}
					blobs.Add(1)
					switch f.Cache {
					case "miss":
						misses.Add(1)
					case "hit":
						hits.Add(1)
					default:
						fail(fmt.Errorf("loadgen: %s:%s blob %s: the mirror answered %q, not a cached copy: a fill must end cached",
							j.image.Repository, j.image.Tag, f.Digest, f.Cache))
					}
				})
				if err != nil {
					fail(err)
					return
				}
				if n := done.Add(1); n%int64(progress) == 0 {
					fmt.Fprintf(stdout, "  pulled %d/%d\n", n, len(jobs))
				}
			}
		}()
	}
	for _, j := range jobs {
		select {
		case work <- j:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if p := failed.Load(); p != nil {
		return nil, *p
	}
	rep := &ociFillReport{
		Pulls: len(jobs), Blobs: int(blobs.Load()), Misses: int(misses.Load()), Hits: int(hits.Load()),
		Bytes: bytes.Load(), Seconds: time.Since(start).Seconds(),
	}

	p := newPuller(o)
	defer p.close()
	for _, j := range spreadSample(jobs, sampleN) {
		if err := pullCached(ctx, p, j.image, j.platform, nil); err != nil {
			return nil, err
		}
		rep.Verified++
	}
	fmt.Fprintf(stdout, "filled %d pulls (%d blobs: %d miss, %d already cached), %s in %.1f s; %d pulled again and served from the cache\n",
		rep.Pulls, rep.Blobs, rep.Misses, rep.Hits, human(float64(rep.Bytes)), rep.Seconds, rep.Verified)
	return rep, nil
}

// pullCached pulls an image that has just been filled and insists that every
// blob is a hit. It retries for cacheSettle, as waitCached does for a file:
// the mirror sends a blob's last byte before it commits the blob (spec §4.5,
// OCI spec §6.1), so a pull right behind the fill may find it not yet held
// and be proxied, which is correct behaviour and would be a false alarm
// here. obs, when not nil, sees the requests of the last attempt only.
func pullCached(ctx context.Context, p *puller, im *ociImage, platform string, obs func(fetch)) error {
	deadline := time.Now().Add(cacheSettle)
	for attempt := 1; ; attempt++ {
		var seen []fetch
		var notHit string
		err := p.pull(ctx, im, platform, func(f fetch) {
			seen = append(seen, f)
			if f.Class == classBlob && f.Err == nil && f.Cache != "hit" && notHit == "" {
				notHit = fmt.Sprintf("blob %s said %q", f.Digest, f.Cache)
			}
		})
		if err != nil {
			return err
		}
		if notHit == "" {
			if obs != nil {
				for _, f := range seen {
					obs(f)
				}
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("loadgen: %s:%s (%s) was filled and pulled again %d times over %s, and its %s, not hit",
				im.Repository, im.Tag, platform, attempt, cacheSettle, notHit)
		}
		select {
		case <-time.After(cacheInterval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// spreadSample takes up to n entries spread across the slice, as sampleOf
// does for files: the first images are the ones a bug is least likely to
// hide in.
func spreadSample[T any](items []T, n int) []T {
	if n <= 0 || len(items) == 0 {
		return nil
	}
	if n >= len(items) {
		return items
	}
	out := make([]T, 0, n)
	step := len(items) / n
	for i := 0; i < len(items) && len(out) < n; i += step {
		out = append(out, items[i])
	}
	return out
}
