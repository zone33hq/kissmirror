package main

import (
	"fmt"
	"strings"
	"time"
)

// resultsVersion is the version of results.json. bench/scaleway/report.py
// reads it, and a change that report.py would misread bumps it.
//
// 2: the mix is a share of the clients, not of the requests (each class's
// `clients` says how many looped on it), and `cut` counts the transfers the
// deadline cut, whose bytes are in `bytes`. A v1 file's per-class figures mean
// something else and must not be compared with a v2 one.
const resultsVersion = 2

// classResult is one class of the mix, or the total.
type classResult struct {
	Clients           int     `json:"clients"`
	Requests          int64   `json:"requests"`
	Bytes             int64   `json:"bytes"`
	Errors            int64   `json:"errors"`
	Cut               int64   `json:"cut"`
	RequestsPerSecond float64 `json:"requests_per_second"`
	BytesPerSecond    float64 `json:"bytes_per_second"`
	MeanSeconds       float64 `json:"mean_seconds"`
	P50Seconds        float64 `json:"p50_seconds"`
	P95Seconds        float64 `json:"p95_seconds"`
	P99Seconds        float64 `json:"p99_seconds"`
	MaxSeconds        float64 `json:"max_seconds"`
}

// results is what one run phase produced: the client's own measurement, and
// the mirror's counters over the same window.
type results struct {
	V         int       `json:"v"`
	Phase     string    `json:"phase"`
	Label     string    `json:"label,omitempty"`
	Mirror    string    `json:"mirror"`
	StartedAt time.Time `json:"started_at"`
	Seconds   float64   `json:"seconds"`
	Clients   int       `json:"clients"`
	Mix       mix       `json:"mix,omitzero"`
	Small     classSpec `json:"small,omitzero"`
	Large     classSpec `json:"large,omitzero"`

	// Format is raw, oci or a package format, so that results of two
	// scenarios are never compared by mistake: raw's classes are small and
	// large, oci's manifest and blob, a package format's metadata and file.
	// OCI holds what only an oci run has, the profile's name among it, and
	// Pkg what only a package format's has; a raw result has neither.
	Format string         `json:"format"`
	OCI    *ociRunResults `json:"oci,omitempty"`
	Pkg    *pkgRunResults `json:"pkg,omitempty"`

	Classes map[string]*classResult `json:"classes"`
	Total   *classResult            `json:"total"`

	ErrorSamples []string `json:"error_samples,omitempty"`

	// MetricsDelta is what the mirror counted over the same window, series by
	// series, and MetricsTotals the sums a reader compares with the client
	// figures above. Empty when /_metrics could not be scraped.
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

// assemble folds the per-client counters into the report.
func assemble(o loadOptions, stats []*clientStats, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	res := &results{
		V: resultsVersion, Phase: "run", Format: formatRaw, Label: o.Label, Mirror: o.Mirror,
		StartedAt: start.UTC(), Seconds: elapsed.Seconds(), Clients: o.Clients, Mix: o.Mix,
		Small: o.Manifest.Small, Large: o.Manifest.Large,
		Classes: map[string]*classResult{},
	}
	seconds := elapsed.Seconds()
	totals := &hist{}
	overall := &classResult{}
	for _, class := range []string{classSmall, classLarge} {
		h := &hist{}
		c := &classResult{}
		for _, s := range stats {
			if s.class == class {
				c.Clients++
			}
			h.merge(s.hists[class])
			c.Requests += s.requests[class]
			c.Bytes += s.bytes[class]
			c.Errors += s.errors[class]
			c.Cut += s.cut[class]
		}
		fillRates(c, h, seconds)
		res.Classes[class] = c
		totals.merge(h)
		overall.Clients += c.Clients
		overall.Requests += c.Requests
		overall.Bytes += c.Bytes
		overall.Errors += c.Errors
		overall.Cut += c.Cut
	}
	fillRates(overall, totals, seconds)
	res.Total = overall
	for _, s := range stats {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	return res
}

// addMetrics records the mirror's counters over the window, when both
// scrapes answered.
func (r *results) addMetrics(before, after snapshot) {
	if len(before) > 0 && len(after) > 0 {
		r.MetricsDelta = delta(before, after, followed)
		r.MetricsTotals = map[string]float64{}
		for _, f := range followed {
			r.MetricsTotals[f] = total(r.MetricsDelta, f)
		}
	}
}

func fillRates(c *classResult, h *hist, seconds float64) {
	if seconds > 0 {
		c.RequestsPerSecond = float64(c.Requests) / seconds
		c.BytesPerSecond = float64(c.Bytes) / seconds
	}
	c.MeanSeconds = h.mean()
	c.P50Seconds = h.quantile(0.50)
	c.P95Seconds = h.quantile(0.95)
	c.P99Seconds = h.quantile(0.99)
	c.MaxSeconds = h.max
}

// Markdown is the table the bench prints on stdout and the cloud report
// embeds. It is Markdown rather than a table drawn with box characters
// because it is pasted into bench/results/<version>-<date>.md as it is.
func (r *results) Markdown() string {
	if r.Format == formatOCI {
		return r.ociMarkdown()
	}
	if r.Pkg != nil {
		return r.pkgMarkdown()
	}
	var b strings.Builder
	title := "## KissMirror load generator"
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	fmt.Fprintf(&b, "- mirror: `%s`, %d clients, %.1f s, mix %s (small:large **by client**: %d loop on small files, %d on large)\n",
		r.Mirror, r.Clients, r.Seconds, r.Mix, r.classClients(classSmall), r.classClients(classLarge))
	fmt.Fprintf(&b, "- tree: %d small of %s, %d large of %s\n",
		r.Small.Count, human(float64(r.Small.Size)), r.Large.Count, human(float64(r.Large.Size)))
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | clients | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, class := range []string{classSmall, classLarge} {
		row(&b, class, r.Classes[class])
	}
	row(&b, "**total**", r.Total)
	fmt.Fprintln(&b)
	fmt.Fprint(&b, figureMeaning)
	if r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}

	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

// mirrorCounters is the part of the report that sets the mirror's counters
// beside the clients' figures.
func (r *results) mirrorCounters(b *strings.Builder) {
	if len(r.MetricsTotals) > 0 {
		fmt.Fprintln(b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(b)
		fmt.Fprintln(b, "| series | delta |")
		fmt.Fprintln(b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(b)
		req := r.MetricsTotals["kissmirror_client_requests_total"]
		bytes := r.MetricsTotals["kissmirror_client_response_bytes_total"]
		note := ""
		if r.Total.Cut > 0 {
			note = fmt.Sprintf(" — the mirror counts a request when it answers, so the %d transfers "+
				"the deadline cut are its and not the clients'", r.Total.Cut)
		}
		fmt.Fprintf(b, "- mirror requests %.0f vs client requests %d (%+.0f)%s\n",
			req, r.Total.Requests, req-float64(r.Total.Requests), note)
		fmt.Fprintf(b, "- mirror bytes %s vs client bytes %s (%+.0f B)\n\n", human(bytes), human(float64(r.Total.Bytes)), bytes-float64(r.Total.Bytes))
	}
}

// errorSamples lists the first errors verbatim.
func (r *results) errorSamples(b *strings.Builder) {
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(b, "Errors (first few, verbatim):")
		fmt.Fprintln(b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(b, "- `%s`\n", s)
		}
		fmt.Fprintln(b)
	}
}

// figureMeaning is what a reader of the table must know to read it: each class
// is a fixed set of clients, so each row is a measurement of its own and the
// total row is their sum, not an average of one workload.
const figureMeaning = "" +
	"- **small**: the metadata figure — how many small files the mirror serves per second, and the latency of one, " +
	"while the large clients hold the link busy. This is what a build farm's `simple/` traffic feels.\n" +
	"- **large**: the link figure — the throughput column is what the large clients pulled through the cache; " +
	"that is the number HA design §8 reads against the 10 GbE target. Its latency is the time of a whole file.\n" +
	"- **total**: the two added together. Its throughput is dominated by the large clients and its p50 by the " +
	"small ones; neither class is diluted by the other, because the classes never share a client.\n\n"

func (r *results) classClients(class string) int {
	if c := r.Classes[class]; c != nil {
		return c.Clients
	}
	return 0
}

func row(b *strings.Builder, name string, c *classResult) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "| %s | %d | %d | %.0f | %s | %s | %s | %s | %s | %s | %d |\n",
		name, c.Clients, c.Requests, c.RequestsPerSecond, human(float64(c.Bytes)), bits(c.BytesPerSecond),
		ms(c.P50Seconds), ms(c.P95Seconds), ms(c.P99Seconds), ms(c.MaxSeconds), c.Errors)
}
