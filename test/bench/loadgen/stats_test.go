package main

import (
	"math"
	"testing"
	"time"
)

func TestParseMix(t *testing.T) {
	for _, tc := range []struct {
		in    string
		small int
		large int
	}{
		{"90:10", 90, 10},
		{" 9 : 1 ", 9, 1},
		{"small:large=90:10", 90, 10},
		{"100:0", 100, 0},
	} {
		got, err := parseMix(tc.in)
		if err != nil {
			t.Fatalf("parseMix(%q): %v", tc.in, err)
		}
		if got.Small != tc.small || got.Large != tc.large {
			t.Errorf("parseMix(%q) = %v, want %d:%d", tc.in, got, tc.small, tc.large)
		}
	}
	for _, bad := range []string{"", "90", "a:b", "-1:1", "0:0", "90:"} {
		if _, err := parseMix(bad); err == nil {
			t.Errorf("parseMix(%q) was accepted", bad)
		}
	}
}

// TestMixSplitsTheClients is the property the benchmark rests on: the mix is a
// share of the clients, so both classes are exercised for the whole run
// whatever the ratio of the file sizes is. 200 clients at 90:10 are 180 and 20.
func TestMixSplitsTheClients(t *testing.T) {
	for _, tc := range []struct {
		mix                  string
		clients              int
		wantSmall, wantLarge int
	}{
		{"90:10", 200, 180, 20},
		{"90:10", 50, 45, 5},
		{"90:10", 4, 3, 1},
		{"90:10", 1, 1, 0},  // one client: the larger weight takes it
		{"99:1", 50, 49, 1}, // rounding would give 50; a class asked for gets one
		{"1:99", 50, 1, 49},
		{"100:0", 200, 200, 0},
		{"0:100", 200, 0, 200},
		{"1:1", 7, 4, 3},
	} {
		m, err := parseMix(tc.mix)
		if err != nil {
			t.Fatal(err)
		}
		small, large := m.counts(tc.clients)
		if small != tc.wantSmall || large != tc.wantLarge {
			t.Errorf("mix %s over %d clients = %d small, %d large; want %d and %d",
				tc.mix, tc.clients, small, large, tc.wantSmall, tc.wantLarge)
		}
		if small+large != tc.clients {
			t.Errorf("mix %s over %d clients assigned %d", tc.mix, tc.clients, small+large)
		}
		classes := m.split(tc.clients)
		if len(classes) != tc.clients {
			t.Fatalf("split(%d) gave %d classes", tc.clients, len(classes))
		}
		got := 0
		for _, c := range classes {
			if c == classSmall {
				got++
			}
		}
		if got != small {
			t.Errorf("split(%d) of mix %s gave %d small clients, counts says %d", tc.clients, tc.mix, got, small)
		}
	}
}

func TestMixDegenerate(t *testing.T) {
	m := mix{Small: 0, Large: 1}
	for _, c := range m.split(1000) {
		if c != classLarge {
			t.Fatalf("a 0:1 mix assigned a client to %q", c)
		}
	}
	if small, large := m.counts(0); small != 0 || large != 0 {
		t.Errorf("counts(0) = %d, %d; want 0, 0", small, large)
	}
}

// A client never lands on a class the tree cannot serve: the deadline
// cancellation and the per-class pools both assume the assignment is stable
// for the whole run.
func TestMixSplitIsStable(t *testing.T) {
	m := mix{Small: 90, Large: 10}
	a, b := m.split(37), m.split(37)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("split is not deterministic at client %d: %q then %q", i, a[i], b[i])
		}
	}
}

// TestHistQuantiles checks the percentiles against a distribution whose exact
// quantiles are known. The buckets are exponential with a ratio of 10^(1/20),
// so a reported quantile is within about 12 % of the true one; the test holds
// it to that, and to the exact min and max.
func TestHistQuantiles(t *testing.T) {
	var h hist
	// 1..10000 milliseconds, one sample each: the exact q-th quantile is
	// q*10000 ms.
	for i := 1; i <= 10000; i++ {
		h.add(time.Duration(i) * time.Millisecond)
	}
	if h.n != 10000 {
		t.Fatalf("n = %d, want 10000", h.n)
	}
	for _, tc := range []struct {
		q    float64
		want float64 // seconds
	}{{0.5, 5.0}, {0.95, 9.5}, {0.99, 9.9}} {
		got := h.quantile(tc.q)
		if rel := math.Abs(got-tc.want) / tc.want; rel > 0.12 {
			t.Errorf("quantile(%.2f) = %.4f s, want %.4f s (off by %.1f %%)", tc.q, got, tc.want, rel*100)
		}
	}
	if math.Abs(h.max-10.0) > 1e-9 {
		t.Errorf("max = %.6f, want 10", h.max)
	}
	if math.Abs(h.min-0.001) > 1e-9 {
		t.Errorf("min = %.6f, want 0.001", h.min)
	}
	if mean := h.mean(); math.Abs(mean-5.0005) > 1e-6 {
		t.Errorf("mean = %.6f, want 5.0005", mean)
	}
}

// TestHistExtremes: a quantile is never outside what was really seen, which
// is what makes a reported p99 usable.
func TestHistExtremes(t *testing.T) {
	var h hist
	h.add(2 * time.Microsecond) // below the first bound
	h.add(500 * time.Second)    // above the last bound
	if q := h.quantile(0.5); q < h.min || q > h.max {
		t.Errorf("quantile(0.5) = %v, outside [%v, %v]", q, h.min, h.max)
	}
	if h.quantile(0.99) > h.max {
		t.Errorf("quantile(0.99) = %v > max %v", h.quantile(0.99), h.max)
	}
	var empty hist
	if empty.quantile(0.5) != 0 || empty.mean() != 0 {
		t.Error("an empty histogram must report zero, not a bound")
	}
}

func TestHistMerge(t *testing.T) {
	var a, b, want hist
	for i := 1; i <= 100; i++ {
		a.add(time.Duration(i) * time.Millisecond)
		want.add(time.Duration(i) * time.Millisecond)
	}
	for i := 101; i <= 200; i++ {
		b.add(time.Duration(i) * time.Millisecond)
		want.add(time.Duration(i) * time.Millisecond)
	}
	a.merge(&b)
	if a.n != want.n || math.Abs(a.sum-want.sum) > 1e-9 || a.min != want.min || a.max != want.max {
		t.Fatalf("merged = {n:%d sum:%f min:%f max:%f}, want {n:%d sum:%f min:%f max:%f}",
			a.n, a.sum, a.min, a.max, want.n, want.sum, want.min, want.max)
	}
	if a.counts != want.counts {
		t.Error("merged buckets differ from the buckets of the whole")
	}
}

func TestParseSize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{"4096", 4096}, {"4KiB", 4096}, {"4kib", 4096}, {"512MiB", 512 << 20},
		{"1GiB", 1 << 30}, {"1GB", 1000 * 1000 * 1000}, {"8M", 8 << 20}, {"512B", 512},
	} {
		got, err := parseSize(tc.in)
		if err != nil {
			t.Fatalf("parseSize(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("parseSize(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"", "-1", "4 KiBs", "KiB", "1.5MiB"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) was accepted", bad)
		}
	}
}

func TestHumanAndBits(t *testing.T) {
	if got := human(1536); got != "1.50 KiB" {
		t.Errorf("human(1536) = %q", got)
	}
	// 1.25 GB/s is the 10 GbE target of HA design §8.
	if got := bits(1.25e9); got != "10.00 Gbit/s" {
		t.Errorf("bits(1.25e9) = %q, want 10.00 Gbit/s", got)
	}
}
