package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The counters the report follows across a run. They are the client-facing
// families of spec §11.4; a run that served hits must show the same request
// count and the same byte count as the clients measured, and a difference is
// the interesting part of the figure (a request the mirror answered but the
// client never counted, or the other way round).
var followed = []string{
	"kissmirror_client_requests_total",
	"kissmirror_client_response_bytes_total",
}

// sample is one Prometheus series: the name with its labels exactly as
// exposed, and its value.
type sample struct {
	Series string  `json:"series"` // name{label="value",…}, labels sorted
	Value  float64 `json:"value"`
}

// snapshot is a parsed /_metrics document, by series.
type snapshot map[string]float64

// parsePrometheus reads the text exposition format: comments are skipped, and
// a line is "<name>[{labels}] <value>[ timestamp]". Anything that does not
// parse as a float is skipped rather than fatal: a scrape is context for the
// figure, not the figure.
func parsePrometheus(text string) snapshot {
	out := snapshot{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// The series ends at the closing brace when there are labels (a label
		// value may hold spaces, so splitting on whitespace from the left
		// would cut one in half), and at the first space otherwise. What
		// follows is the value and, optionally, a timestamp.
		var series, rest string
		if i := strings.IndexByte(line, '{'); i >= 0 {
			j := strings.LastIndexByte(line, '}')
			if j < i {
				continue
			}
			series, rest = line[:j+1], line[j+1:]
		} else {
			i := strings.IndexAny(line, " \t")
			if i < 0 {
				continue
			}
			series, rest = line[:i], line[i:]
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		out[series] = v
	}
	return out
}

// name is the metric name of a series, without its labels.
func metricName(series string) string {
	if i := strings.IndexByte(series, '{'); i >= 0 {
		return series[:i]
	}
	return series
}

// delta reports after − before for every series of the followed families,
// dropping the ones that did not move. A series that appears only in the
// second snapshot counts from zero, which is what a counter that was created
// during the run means.
func delta(before, after snapshot, families []string) []sample {
	keep := map[string]bool{}
	for _, f := range families {
		keep[f] = true
	}
	var out []sample
	for series, v := range after {
		if !keep[metricName(series)] {
			continue
		}
		if d := v - before[series]; d != 0 {
			out = append(out, sample{Series: series, Value: d})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Series < out[j].Series })
	return out
}

// total sums the deltas of one family, which is the number a report compares
// with what the clients counted.
func total(deltas []sample, family string) float64 {
	var sum float64
	for _, s := range deltas {
		if metricName(s.Series) == family {
			sum += s.Value
		}
	}
	return sum
}

// scrape fetches a /_metrics document. It is deliberately forgiving: the
// mirror may be behind a certificate the bench does not trust (--insecure),
// and a bench whose scrape failed still has its client-side figures.
func scrape(url string, insecure bool) (snapshot, error) {
	c := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec // the bench certificate is self-signed on purpose
			DisableKeepAlives: true,
		},
	}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("loadgen: scrape %s: %w", url, err)
	}
	// A closed instance's metrics need a token that reads `*` (auth spec
	// §6.5): the benchmark's service account has one.
	authorize(req)
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("loadgen: scrape %s: %w", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("loadgen: scrape %s: %w", url, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("loadgen: scrape %s: status %d", url, resp.StatusCode)
	}
	return parsePrometheus(string(body)), nil
}

// metricsURL derives the mirror's metrics endpoint from the repo base URL the
// bench drives: /_metrics is on the same listener (spec §11.1).
func metricsURL(mirror string) string {
	base := strings.TrimSuffix(mirror, "/")
	// Strip the repo (and anything under it): the endpoint is at the root.
	if i := strings.Index(base, "://"); i >= 0 {
		host := base[i+3:]
		if j := strings.IndexByte(host, '/'); j >= 0 {
			base = base[:i+3+j]
		}
	}
	return base + "/_metrics"
}
