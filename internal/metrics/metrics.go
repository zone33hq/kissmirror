// Package metrics holds the process's counters, gauges and histograms, writes
// them in the Prometheus text format, and keeps the per-repo tallies and the
// ring of recent events that the dashboard reads (spec §11.4). It depends on
// nothing, so that every other package can use it.
package metrics

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// DurationBuckets are the histogram buckets for durations, in seconds.
var DurationBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}

// Registry holds the metric families of the process.
type Registry struct {
	mu       sync.Mutex
	families map[string]*family
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{families: map[string]*family{}}
}

type family struct {
	name, help, typ string
	labels          []string
	buckets         []float64

	mu       sync.RWMutex
	children map[string]*child

	fn func() []Sample // a family computed at scrape time
}

type child struct {
	values []string
	n      atomic.Uint64 // a counter's value, or a gauge's float64 bits

	// histogram
	counts []atomic.Uint64 // one per bucket, not cumulative, plus +Inf
	sum    atomic.Uint64   // float64 bits
}

// Sample is one value of a family that is computed at scrape time.
type Sample struct {
	Labels []string
	Value  float64
}

func (r *Registry) register(f *family) *family {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.families[f.name]; dup {
		panic("metrics: " + f.name + " is registered twice")
	}
	f.children = map[string]*child{}
	r.families[f.name] = f
	return f
}

// child returns the series of the given label values, creating it on first use.
func (f *family) child(values []string) *child {
	if len(values) != len(f.labels) {
		panic(fmt.Sprintf("metrics: %s takes %d label values, got %d", f.name, len(f.labels), len(values)))
	}
	key := strings.Join(values, "\xff")
	f.mu.RLock()
	c := f.children[key]
	f.mu.RUnlock()
	if c != nil {
		return c
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if c = f.children[key]; c == nil {
		c = &child{values: append([]string(nil), values...)}
		if f.typ == "histogram" {
			c.counts = make([]atomic.Uint64, len(f.buckets)+1)
		}
		f.children[key] = c
	}
	return c
}

// Counter is a family of counters.
type Counter struct{ f *family }

// Counter registers a counter family. Registering a name twice panics.
func (r *Registry) Counter(name, help string, labels ...string) *Counter {
	return &Counter{r.register(&family{name: name, help: help, typ: "counter", labels: labels})}
}

// Add adds n to the series of the given label values.
func (c *Counter) Add(n uint64, labelValues ...string) { c.f.child(labelValues).n.Add(n) }

// Inc adds one.
func (c *Counter) Inc(labelValues ...string) { c.Add(1, labelValues...) }

// Value returns the current value of a series.
func (c *Counter) Value(labelValues ...string) uint64 { return c.f.child(labelValues).n.Load() }

// Gauge is a family of gauges.
type Gauge struct{ f *family }

// Gauge registers a gauge family.
func (r *Registry) Gauge(name, help string, labels ...string) *Gauge {
	return &Gauge{r.register(&family{name: name, help: help, typ: "gauge", labels: labels})}
}

// Set sets the series of the given label values.
func (g *Gauge) Set(v float64, labelValues ...string) {
	g.f.child(labelValues).n.Store(math.Float64bits(v))
}

// Add adds d, which can be negative.
func (g *Gauge) Add(d float64, labelValues ...string) {
	c := g.f.child(labelValues)
	for {
		old := c.n.Load()
		if c.n.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+d)) {
			return
		}
	}
}

// Value returns the current value of a series.
func (g *Gauge) Value(labelValues ...string) float64 {
	return math.Float64frombits(g.f.child(labelValues).n.Load())
}

// Histogram is a family of histograms.
type Histogram struct{ f *family }

// Histogram registers a histogram family with the given upper bounds, which
// must be sorted.
func (r *Registry) Histogram(name, help string, buckets []float64, labels ...string) *Histogram {
	if !sort.Float64sAreSorted(buckets) {
		panic("metrics: the buckets of " + name + " are not sorted")
	}
	return &Histogram{r.register(&family{name: name, help: help, typ: "histogram", labels: labels, buckets: buckets})}
}

// Observe records one value.
func (h *Histogram) Observe(v float64, labelValues ...string) {
	c := h.f.child(labelValues)
	c.counts[sort.SearchFloat64s(h.f.buckets, v)].Add(1)
	for {
		old := c.sum.Load()
		if c.sum.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+v)) {
			return
		}
	}
}

// Func registers a family whose samples are computed at scrape time. typ is
// "counter" or "gauge".
func (r *Registry) Func(name, help, typ string, labels []string, fn func() []Sample) {
	r.register(&family{name: name, help: help, typ: typ, labels: labels, fn: fn})
}

// WriteText writes every family in the Prometheus text format, sorted by
// name and by label values, so that the output is stable.
func (r *Registry) WriteText(w io.Writer) error {
	r.mu.Lock()
	families := make([]*family, 0, len(r.families))
	for _, f := range r.families {
		families = append(families, f)
	}
	r.mu.Unlock()
	sort.Slice(families, func(i, j int) bool { return families[i].name < families[j].name })

	var b strings.Builder
	for _, f := range families {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", f.name, f.help, f.name, f.typ)
		if f.fn != nil {
			samples := f.fn()
			sort.Slice(samples, func(i, j int) bool {
				return strings.Join(samples[i].Labels, "\xff") < strings.Join(samples[j].Labels, "\xff")
			})
			for _, s := range samples {
				writeSample(&b, f.name, f.labels, s.Labels, "", formatFloat(s.Value))
			}
			continue
		}
		f.mu.RLock()
		keys := make([]string, 0, len(f.children))
		for k := range f.children {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c := f.children[k]
			switch f.typ {
			case "counter":
				writeSample(&b, f.name, f.labels, c.values, "", strconv.FormatUint(c.n.Load(), 10))
			case "gauge":
				writeSample(&b, f.name, f.labels, c.values, "", formatFloat(math.Float64frombits(c.n.Load())))
			case "histogram":
				var cumulative uint64
				for i, bound := range f.buckets {
					cumulative += c.counts[i].Load()
					writeSample(&b, f.name+"_bucket", f.labels, c.values, formatFloat(bound), strconv.FormatUint(cumulative, 10))
				}
				cumulative += c.counts[len(f.buckets)].Load()
				writeSample(&b, f.name+"_bucket", f.labels, c.values, "+Inf", strconv.FormatUint(cumulative, 10))
				writeSample(&b, f.name+"_sum", f.labels, c.values, "", formatFloat(math.Float64frombits(c.sum.Load())))
				writeSample(&b, f.name+"_count", f.labels, c.values, "", strconv.FormatUint(cumulative, 10))
			}
		}
		f.mu.RUnlock()
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// writeSample writes one line. le, when not empty, is the bucket bound of a
// histogram line.
func writeSample(b *strings.Builder, name string, labels, values []string, le, value string) {
	b.WriteString(name)
	if len(labels) > 0 || le != "" {
		b.WriteByte('{')
		for i, l := range labels {
			if i > 0 {
				b.WriteByte(',')
			}
			v := ""
			if i < len(values) {
				v = values[i]
			}
			fmt.Fprintf(b, `%s="%s"`, l, escapeLabel(v))
		}
		if le != "" {
			if len(labels) > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(b, `le="%s"`, le)
		}
		b.WriteByte('}')
	}
	b.WriteByte(' ')
	b.WriteString(value)
	b.WriteByte('\n')
}

var labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func escapeLabel(v string) string { return labelEscaper.Replace(v) }

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }
