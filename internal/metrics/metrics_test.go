package metrics

import (
	"strings"
	"sync"
	"testing"
)

func text(t *testing.T, r *Registry) string {
	t.Helper()
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestCounterGaugeAndText(t *testing.T) {
	r := NewRegistry()
	requests := r.Counter("km_requests_total", "Requests.", "repo", "result")
	free := r.Gauge("km_disk_free_bytes", "Free bytes.")
	requests.Inc("pypi", "hit")
	requests.Add(2, "pypi", "hit")
	requests.Inc("pypi", "miss")
	free.Set(1.5e9)
	free.Add(-5e8)
	if requests.Value("pypi", "hit") != 3 || free.Value() != 1e9 {
		t.Fatalf("values: %d, %g", requests.Value("pypi", "hit"), free.Value())
	}
	want := `# HELP km_disk_free_bytes Free bytes.
# TYPE km_disk_free_bytes gauge
km_disk_free_bytes 1e+09
# HELP km_requests_total Requests.
# TYPE km_requests_total counter
km_requests_total{repo="pypi",result="hit"} 3
km_requests_total{repo="pypi",result="miss"} 1
`
	if got := text(t, r); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestHistogram(t *testing.T) {
	r := NewRegistry()
	h := r.Histogram("km_seconds", "Durations.", []float64{0.1, 1}, "repo")
	for _, v := range []float64{0.05, 0.1, 0.5, 3} {
		h.Observe(v, "pypi")
	}
	want := `# HELP km_seconds Durations.
# TYPE km_seconds histogram
km_seconds_bucket{repo="pypi",le="0.1"} 2
km_seconds_bucket{repo="pypi",le="1"} 3
km_seconds_bucket{repo="pypi",le="+Inf"} 4
km_seconds_sum{repo="pypi"} 3.65
km_seconds_count{repo="pypi"} 4
`
	if got := text(t, r); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestFuncFamilyAndEscaping(t *testing.T) {
	r := NewRegistry()
	r.Func("km_store_bytes", "Bytes.", "gauge", []string{"repo"}, func() []Sample {
		return []Sample{{Labels: []string{"tools"}, Value: 2}, {Labels: []string{"a\"b\\c\nd"}, Value: 1}}
	})
	got := text(t, r)
	if !strings.Contains(got, `km_store_bytes{repo="a\"b\\c\nd"} 1`+"\n"+`km_store_bytes{repo="tools"} 2`) {
		t.Fatalf("got:\n%s", got)
	}
}

func TestMisuse(t *testing.T) {
	r := NewRegistry()
	c := r.Counter("km_x_total", "X.", "repo")
	for name, f := range map[string]func(){
		"wrong number of label values": func() { c.Inc() },
		"registered twice":             func() { r.Gauge("km_x_total", "X.") },
		"unsorted buckets":             func() { r.Histogram("km_h", "H.", []float64{1, 0.1}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: want a panic", name)
				}
			}()
			f()
		}()
	}
}

func TestConcurrentUse(t *testing.T) {
	r := NewRegistry()
	c := r.Counter("km_c_total", "C.", "repo")
	g := r.Gauge("km_g", "G.")
	h := r.Histogram("km_h_seconds", "H.", DurationBuckets)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				c.Inc("pypi")
				g.Add(1)
				h.Observe(0.2)
			}
			text(t, r)
		}()
	}
	wg.Wait()
	if c.Value("pypi") != 8000 || g.Value() != 8000 {
		t.Fatalf("lost updates: %d, %g", c.Value("pypi"), g.Value())
	}
}
