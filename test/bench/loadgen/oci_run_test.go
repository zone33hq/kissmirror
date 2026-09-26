package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readResults(t *testing.T, path string) *results {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r results
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

// TestRunOCIMeasuresPulls: after a seed, `run --format oci` pulls warm images
// through the mirror's prefix for the duration with no upstream running, and
// reports manifest and blob rows, whole pulls, the format and the profile.
func TestRunOCIMeasuresPulls(t *testing.T) {
	f := newOCIFixture(t, "bench-oci", false)
	if _, err := f.seed(t, "--prefix", "bench-oci"); err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"linux/amd64", "any"} {
		out := filepath.Join(f.dir, "results.json")
		var log strings.Builder
		err := runCmd([]string{"--format", "oci", "--tree", f.tree, "--mirror", f.mirror.URL, "--prefix", "bench-oci",
			"--clients", "3", "--duration", "300ms", "--platform", platform, "--no-metrics", "--label", "unit", "--out", out},
			&log, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", platform, err)
		}
		r := readResults(t, out)
		o := r.OCI
		if r.Format != formatOCI || o == nil || o.Profile != "tiny" || o.Platform != platform || o.Prefix != "bench-oci" {
			t.Fatalf("%s: results say format %q, oci %+v", platform, r.Format, o)
		}
		m, b := r.Classes[classManifest], r.Classes[classBlob]
		if m == nil || b == nil || m.Requests == 0 || b.Requests == 0 || r.Total.Errors != 0 {
			t.Fatalf("%s: rows %+v %+v, errors %v", platform, m, b, r.ErrorSamples)
		}
		if o.Pulls == 0 || o.PullsPerSecond <= 0 || b.Bytes == 0 || o.PullEquivalentsPerSecond <= 0 || o.MeanPullBytes <= 0 {
			t.Errorf("%s: %d pulls, %.1f pulls/s, %.1f pull-equivalents/s of %.0f B, %d blob bytes",
				platform, o.Pulls, o.PullsPerSecond, o.PullEquivalentsPerSecond, o.MeanPullBytes, b.Bytes)
		}
		// Every pull asks the tag, so there are at least as many manifest
		// requests as pulls.
		if m.Requests < o.Pulls {
			t.Errorf("%s: %d manifest requests for %d pulls", platform, m.Requests, o.Pulls)
		}
		var perImage int64
		for _, im := range o.PerImage {
			perImage += im.Pulls
			if im.Pulls > 0 && (im.MeanSeconds <= 0 || im.P95Seconds <= 0 || im.Bytes <= 0) {
				t.Errorf("%s: per image %+v", platform, im)
			}
		}
		if len(o.PerImage) != 2 || perImage != o.Pulls || o.Warnings == nil {
			t.Errorf("%s: per image %+v (sum %d, pulls %d), warnings %v", platform, o.PerImage, perImage, o.Pulls, o.Warnings)
		}
		body := mustRead(t, out)
		if !strings.Contains(body, `"warnings": [`) || !strings.Contains(body, `"pulls":`) {
			t.Errorf("%s: warnings and pulls are always in an oci result", platform)
		}
		if strings.Contains(mustRead(t, out), `"mix"`) {
			t.Errorf("%s: an oci result carries raw's mix", platform)
		}
		for _, want := range []string{"| manifest |", "| blob |", "pull-equivalents/s", "pulls/s", "| image | pulls |",
			"| `warm/solo-1` |", "profile `tiny`", "prefix `bench-oci`"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("%s: the table does not hold %q:\n%s", platform, want, log.String())
			}
		}
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestRunOCIRefuses: --mix has no meaning for pulls, a format is raw or oci,
// a tree must be an oci tree with a warm set, and a cache that was never
// filled is caught by the probe before the measurement.
func TestRunOCIRefuses(t *testing.T) {
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	f := newOCIFixture(t, "", false)
	base := []string{"--tree", f.tree, "--mirror", f.mirror.URL, "--clients", "1", "--duration", "100ms", "--no-metrics"}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"mix":    {append([]string{"--format", "oci", "--mix", "50:50"}, base...), "--mix does not apply"},
		"format": {append([]string{"--format", "deb"}, base...), "raw or oci"},
		"tree":   {append([]string{"--format", "oci"}, base...), "manifest.json"},
		"repo":   {append([]string{"--format", "oci"}, append(append([]string{}, base...), "--mirror", f.mirror.URL+"/bench/")...), "has a path"},
	} {
		if err := runCmd(c.args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	// A tree generated and never pulled: the probe finds the cache empty (the
	// proxy's upstream is not running, so the pull fails outright).
	if _, err := writeSet(f.tree, mustProfile(t, f.profile), 1, warmSet, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(append([]string{"--format", "oci"}, base...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "seed the cache first") {
		t.Errorf("an unfilled cache: %v", err)
	}
	if err := runCmd(append([]string{"--format", "oci", "--platform", "linux/s390x"}, base...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "no warm image has") {
		t.Errorf("a platform no image has: %v", err)
	}
}

func TestOCIResultsMarkdown(t *testing.T) {
	r := &results{
		V: resultsVersion, Phase: "run", Format: formatOCI, Label: "http", Mirror: "http://host:8080",
		StartedAt: time.Unix(0, 0).UTC(), Seconds: 10, Clients: 50,
		Classes: map[string]*classResult{
			classManifest: {Clients: 50, Requests: 840, RequestsPerSecond: 84, P50Seconds: 0.001},
			classBlob:     {Clients: 50, Requests: 2100, RequestsPerSecond: 210, Bytes: 10 << 30, BytesPerSecond: 1 << 30, P50Seconds: 0.1, Cut: 3},
		},
		Total: &classResult{Clients: 50, Requests: 2940, Bytes: 10 << 30, Cut: 3},
		OCI: &ociRunResults{
			Profile: "oci-small", Platform: "linux/amd64", Images: 3, Pulls: 420, PullsPerSecond: 42,
			PullEquivalentsPerSecond: 25.6, MeanPullBytes: 40 << 20,
			PerImage: []imageResult{{Image: "warm/alpine-1", Pulls: 420, MeanSeconds: 0.01, P95Seconds: 0.02, Bytes: 1 << 30},
				{Image: "warm/cuda-runtime-1", Pulls: 0, Bytes: 9 << 30}},
			Warnings: []string{"warm/cuda-runtime-1 completed no pull in 10 s"},
		},
	}
	md := r.Markdown()
	for _, want := range []string{
		"KissMirror load generator, oci — http", "the mirror's default OCI repo", "profile `oci-small`",
		"| manifest | 840 | 84 |", "| blob | 2100 | 210 |", "MB/s", "**25.6 pull-equivalents/s**", "40.00 MiB",
		"42.0 pulls/s (420 in", "| `warm/cuda-runtime-1` | 0 |", "**Warning**: warm/cuda-runtime-1 completed no pull", "cut there",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the oci table does not hold %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "| small |") {
		t.Error("the oci table has raw's rows")
	}
}

// TestTheRunSaysWhenTheFigureIsBiased: an image that completed no pull and
// cut transfers above a tenth of the blob bytes are warnings; the headline
// pull-equivalents/s is the blob throughput over the mean pull of the set.
func TestTheRunSaysWhenTheFigureIsBiased(t *testing.T) {
	small := ociImage{Repository: "warm/small-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 100}, Layers: []ociBlob{{Size: 900}}},
		{Platform: "linux/arm64", Config: ociBlob{Size: 100}, Layers: []ociBlob{{Size: 1900}}}}}
	large := ociImage{Repository: "warm/large-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 1000}, Layers: []ociBlob{{Size: 8000}, {Size: 1000}}}}}
	images := []ociImage{small, large}
	if got := meanPullBytes(images, "linux/amd64"); got != (1000+10000)/2.0 {
		t.Errorf("mean pull on amd64 = %v", got)
	}
	if got := meanPullBytes(images, "any"); got != (1500+10000)/2.0 {
		t.Errorf("mean pull on any = %v", got)
	}

	c := newOCIClient()
	c.bytes[classBlob] = 20000
	c.requests[classBlob] = 10
	c.image("warm/small-1").pulls = 5
	c.image("warm/small-1").times.add(time.Millisecond)
	c.image("warm/large-1").bytes = 9000
	c.cutBytes = 9000
	res := assembleOCI(ociRunOptions{Images: images, Platform: "linux/amd64", Clients: 1, Profile: "p"},
		[]*ociClient{c}, time.Now(), 2*time.Second, nil, nil)
	o := res.OCI
	if o.Pulls != 5 || len(o.Warnings) != 2 || !strings.Contains(o.Warnings[0], "warm/large-1 completed no pull") ||
		!strings.Contains(o.Warnings[1], "45 % of the blob bytes") {
		t.Errorf("pulls %d, warnings %q", o.Pulls, o.Warnings)
	}
	if want := 10000.0 / 5500; o.PullEquivalentsPerSecond < want-1e-9 || o.PullEquivalentsPerSecond > want+1e-9 {
		t.Errorf("pull-equivalents/s = %v, want %v", o.PullEquivalentsPerSecond, want)
	}
}

// The mirror answers a tag it served stale with X-KissMirror-Cache: hit, so
// the clients cannot see it; its own counters can. A warm run whose window
// holds any oci result other than hit is not the pure-hit figure it claims to
// be (final review I1: a bench repo with the default 30 s tag ttl).
func TestTheRunWarnsWhenTheMirrorDidNotOnlyHit(t *testing.T) {
	images := []ociImage{{Repository: "warm/a-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 10}, Layers: []ociBlob{{Size: 90}}}}}}
	c := newOCIClient()
	c.image("warm/a-1").pulls = 1
	c.image("warm/a-1").times.add(time.Millisecond)
	series := func(result string) string {
		return `kissmirror_client_requests_total{format="oci",repo="bench",result="` + result + `"}`
	}
	before := snapshot{series("hit"): 10, series("stale"): 1, `kissmirror_client_requests_total{format="raw",repo="files",result="miss"}`: 0}
	after := snapshot{series("hit"): 110, series("stale"): 8, series("revalidated"): 2,
		`kissmirror_client_requests_total{format="raw",repo="files",result="miss"}`: 5}
	res := assembleOCI(ociRunOptions{Images: images, Platform: "linux/amd64", Clients: 1, Profile: "p"},
		[]*ociClient{c}, time.Now(), time.Second, before, after)
	var got string
	for _, w := range res.OCI.Warnings {
		if strings.Contains(w, "not only hits") {
			got = w
		}
	}
	if !strings.Contains(got, "9 of 109") || !strings.Contains(got, "stale 7") || !strings.Contains(got, "revalidated 2") ||
		!strings.Contains(got, "ttl") {
		t.Errorf("warning = %q, in %q", got, res.OCI.Warnings)
	}

	hitsOnly := snapshot{series("hit"): 50}
	res = assembleOCI(ociRunOptions{Images: images, Platform: "linux/amd64", Clients: 1, Profile: "p"},
		[]*ociClient{c}, time.Now(), time.Second, snapshot{series("hit"): 1}, hitsOnly)
	for _, w := range res.OCI.Warnings {
		if strings.Contains(w, "not only hits") {
			t.Errorf("hits only, yet warned: %q", w)
		}
	}
}
