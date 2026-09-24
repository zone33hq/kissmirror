package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Classes of request. The mix is expressed over these two, by client.
const (
	classSmall = "small"
	classLarge = "large"
)

// mix is the share of each class among the CLIENTS (spec §13.1: "a mix of
// small metadata files and large files"; plan D fixes the default at 90/10).
//
// By client and not by request: 4 KiB against 512 MiB is a ratio of 131 072,
// so a large transfer takes about a thousand times as long as a small one. A
// client that picked its class per request would spend ~99 % of the run inside
// a large transfer — on the reference node all 200 clients are inside their
// first 512 MiB file within a second of the start, the "small" figure is a
// handful of requests made before that, and the "large" p50 is the whole run.
// With the class fixed per client, `--mix 90:10` means 180 clients looping on
// small files and 20 on large ones, both classes are exercised from the first
// second to the last, and each figure means something on its own: the small
// clients measure metadata service (requests/s and latency under load), the
// large clients measure the link.
type mix struct {
	Small int `json:"small"`
	Large int `json:"large"`
}

// parseMix accepts "90:10" and "small:large=90:10" — the second is the form
// the design brief wrote, the first is what anyone types. Both weights must be
// non-negative and at least one positive; they are weights, not percentages,
// so "9:1" is the same mix as "90:10".
func parseMix(s string) (mix, error) {
	v := strings.TrimSpace(s)
	if _, rest, ok := strings.Cut(v, "="); ok {
		v = strings.TrimSpace(rest)
	}
	small, large, ok := strings.Cut(v, ":")
	if !ok {
		return mix{}, fmt.Errorf("loadgen: mix %q is not small:large", s)
	}
	a, err := strconv.Atoi(strings.TrimSpace(small))
	if err != nil {
		return mix{}, fmt.Errorf("loadgen: mix %q: small share: %w", s, err)
	}
	b, err := strconv.Atoi(strings.TrimSpace(large))
	if err != nil {
		return mix{}, fmt.Errorf("loadgen: mix %q: large share: %w", s, err)
	}
	if a < 0 || b < 0 || a+b == 0 {
		return mix{}, fmt.Errorf("loadgen: mix %q: the shares must be non-negative and not both zero", s)
	}
	return mix{Small: a, Large: b}, nil
}

func (m mix) String() string { return fmt.Sprintf("%d:%d", m.Small, m.Large) }

// counts is how many of n clients loop on each class. The share is rounded to
// the nearest client, and a class whose weight is positive always gets at
// least one client when there are two to give: a mix that asks for both
// classes must exercise both, and "99:1 with 50 clients" is one large client,
// not none. With a single client the larger weight takes it.
func (m mix) counts(n int) (small, large int) {
	if n < 1 {
		return 0, 0
	}
	switch {
	case m.Large == 0:
		return n, 0
	case m.Small == 0:
		return 0, n
	}
	total := m.Small + m.Large
	small = (n*m.Small + total/2) / total
	if n >= 2 {
		small = min(max(small, 1), n-1)
	}
	return small, n - small
}

// split assigns a class to every client: the first counts(n) clients loop on
// small files and the rest on large ones.
func (m mix) split(n int) []string {
	small, _ := m.counts(n)
	out := make([]string, max(n, 0))
	for i := range out {
		if i < small {
			out[i] = classSmall
		} else {
			out[i] = classLarge
		}
	}
	return out
}

// Latency histogram.
//
// Percentiles are read from exponential buckets rather than from a slice of
// every sample: a minute at a few hundred thousand requests a second is tens
// of millions of samples, and growing a slice during the measurement is the
// one allocation that would show up in the figure. The bucket ratio below
// bounds the error of a reported percentile; min, max, sum and count are
// exact.
const (
	histBase    = 20 * time.Microsecond // lower bound of the first bucket
	histPerDec  = 20                    // buckets per decade: a ratio of 10^(1/20) = 1.122
	histDecades = 7                     // 20 µs to 200 s
	histBuckets = histPerDec*histDecades + 2
)

var histRatio = math.Pow(10, 1.0/histPerDec)

// hist is a latency histogram in seconds.
type hist struct {
	counts [histBuckets]uint64
	n      uint64
	sum    float64
	min    float64
	max    float64
}

// bucket is the index d falls in. Everything below histBase lands in bucket 0
// and everything above the last bound in the last bucket, which is why max is
// kept exactly.
func bucket(d time.Duration) int {
	if d <= histBase {
		return 0
	}
	i := int(math.Log(float64(d)/float64(histBase))/math.Log(histRatio)) + 1
	if i >= histBuckets {
		return histBuckets - 1
	}
	return i
}

// bound is the upper bound of bucket i, in seconds.
func bound(i int) float64 {
	if i == 0 {
		return histBase.Seconds()
	}
	return histBase.Seconds() * math.Pow(histRatio, float64(i))
}

func (h *hist) add(d time.Duration) {
	s := d.Seconds()
	h.counts[bucket(d)]++
	h.n++
	h.sum += s
	if h.n == 1 || s < h.min {
		h.min = s
	}
	if s > h.max {
		h.max = s
	}
}

// merge folds another histogram in, which is how the per-client histograms
// become the per-class one without a lock during the run.
func (h *hist) merge(o *hist) {
	if o.n == 0 {
		return
	}
	for i := range o.counts {
		h.counts[i] += o.counts[i]
	}
	if h.n == 0 || o.min < h.min {
		h.min = o.min
	}
	if o.max > h.max {
		h.max = o.max
	}
	h.n += o.n
	h.sum += o.sum
}

// quantile is the q-th quantile in seconds, interpolated inside the bucket
// that holds it, and clamped to the exact min and max. q is in [0, 1].
func (h *hist) quantile(q float64) float64 {
	if h.n == 0 {
		return 0
	}
	target := q * float64(h.n)
	var cumulative float64
	lower := 0.0
	for i := range h.counts {
		c := float64(h.counts[i])
		if cumulative+c >= target && c > 0 {
			upper := bound(i)
			v := lower + (upper-lower)*(target-cumulative)/c
			return math.Min(math.Max(v, h.min), h.max)
		}
		cumulative += c
		lower = bound(i)
	}
	return h.max
}

func (h *hist) mean() float64 {
	if h.n == 0 {
		return 0
	}
	return h.sum / float64(h.n)
}

// parseSize reads "4KiB", "512MiB", "1GB", "4096". Powers of two carry the
// "i"; the decimal forms are accepted because people type them.
func parseSize(s string) (int64, error) {
	v := strings.TrimSpace(s)
	if v == "" {
		return 0, fmt.Errorf("loadgen: empty size")
	}
	units := []struct {
		suffix string
		mul    int64
	}{
		{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40},
		{"KB", 1000}, {"MB", 1000 * 1000}, {"GB", 1000 * 1000 * 1000}, {"TB", 1000 * 1000 * 1000 * 1000},
		{"K", 1 << 10}, {"M", 1 << 20}, {"G", 1 << 30}, {"B", 1},
	}
	for _, u := range units {
		if rest, ok := cutSuffixFold(v, u.suffix); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
			if err != nil {
				return 0, fmt.Errorf("loadgen: size %q: %w", s, err)
			}
			if n < 0 {
				return 0, fmt.Errorf("loadgen: size %q is negative", s)
			}
			return n * u.mul, nil
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("loadgen: size %q is not a size (4KiB, 512MiB, 1GB, 4096): %w", s, err)
	}
	if n < 0 {
		return 0, fmt.Errorf("loadgen: size %q is negative", s)
	}
	return n, nil
}

func cutSuffixFold(s, suffix string) (string, bool) {
	if len(s) >= len(suffix) && strings.EqualFold(s[len(s)-len(suffix):], suffix) {
		return s[:len(s)-len(suffix)], true
	}
	return "", false
}

// human is a byte count in the unit a reader expects in a report.
func human(n float64) string {
	abs := math.Abs(n)
	switch {
	case abs >= 1<<40:
		return fmt.Sprintf("%.2f TiB", n/(1<<40))
	case abs >= 1<<30:
		return fmt.Sprintf("%.2f GiB", n/(1<<30))
	case abs >= 1<<20:
		return fmt.Sprintf("%.2f MiB", n/(1<<20))
	case abs >= 1<<10:
		return fmt.Sprintf("%.2f KiB", n/(1<<10))
	}
	return fmt.Sprintf("%.0f B", n)
}

// bits is a bit rate, the unit a network link is sold in: what the 10 GbE
// acceptance of HA design §8 is read against.
func bits(bytesPerSecond float64) string {
	b := bytesPerSecond * 8
	switch {
	case b >= 1e9:
		return fmt.Sprintf("%.2f Gbit/s", b/1e9)
	case b >= 1e6:
		return fmt.Sprintf("%.1f Mbit/s", b/1e6)
	}
	return fmt.Sprintf("%.0f kbit/s", b/1e3)
}

// ms formats a latency in the unit the report uses.
func ms(seconds float64) string { return fmt.Sprintf("%.2f ms", seconds*1000) }
