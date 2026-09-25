package main

import (
	"math"
	"os"
	"testing"
)

// readTestdata returns a file of testdata/ as a string, or stops the test.
func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The samples of testdata/ were scraped from a real KissMirror on 2026-09-25
// (`serve` with the built-in repos and a raw repo `golang` on
// https://dl.google.com/go/; a few pypi pages and wheels, two image indexes
// from Docker Hub, the same alpine blobs through the docker and ecr-public
// repos so that dedup has something to report, two raw files and a 404),
// then trimmed to the families the runner reads plus one histogram as noise.
// metrics-before.txt was taken, then the requests of the second batch were
// made, then metrics-after.txt, from the same process. status.json is
// /_status at the second scrape, with its hourly series cut to one point.
//
// So this is the parser against what the product really writes: HELP and
// TYPE lines, a histogram, gauges in exponent notation.
func TestParseMetricsRealSample(t *testing.T) {
	s := ParseMetrics(readTestdata(t, "metrics-after.txt"))

	if got := s.Sum("kissmirror_blob_dedup_saved_bytes", nil); got != 4092947 {
		t.Errorf("dedup gauge = %v, want 4092947 (written as 4.092947e+06)", got)
	}
	if got := s.Sum("kissmirror_disk_free_bytes", nil); got != 519757791232 {
		t.Errorf("disk free = %v, want 519757791232", got)
	}
	pypi := func(l map[string]string) bool { return l["repo"] == "pypi" }
	if got := s.Sum("kissmirror_upstream_bytes_total", pypi); got != 109244 {
		t.Errorf("pypi upstream bytes = %v, want 109244", got)
	}
	// Seven results for each of the nine repos of the sample.
	n := 0
	for _, x := range s {
		if x.Name == "kissmirror_client_requests_total" {
			n++
			if x.Labels["repo"] == "" || x.Labels["format"] == "" || x.Labels["result"] == "" {
				t.Errorf("a requests series lost a label: %+v", x)
			}
		}
	}
	if n != 63 {
		t.Errorf("%d requests series, want 63", n)
	}
	// A histogram's series keep their suffixes: they are other names, and
	// nothing the runner sums can pick them up by accident.
	if got := s.Sum("kissmirror_client_request_duration_seconds", nil); got != 0 {
		t.Errorf("the bare histogram name matched %v", got)
	}
	if got := s.Sum("kissmirror_client_request_duration_seconds_count", nil); got != 2 {
		t.Errorf("histogram count = %v, want 2", got)
	}
	for _, x := range s {
		if x.Name == "" || x.Name[0] == '#' {
			t.Errorf("a comment became a series: %+v", x)
		}
	}
}

// The corners of the text format that a naive split gets wrong. The product
// writes none of them today; a later label value (a repo name, an upstream
// error) could, and the runner must not misread its figures because of it.
func TestParseMetricsCorners(t *testing.T) {
	text := `# HELP odd_total A help text with {braces} and "quotes" and a value 12.
# TYPE odd_total counter
odd_total{a="x\"y",b="1,2",c="}{",d="back\\slash",e="new\nline"} 7
spaced_total { a = "1" , b="2", } 3
nan_gauge NaN
inf_gauge +Inf
neg_inf_gauge -Inf
stamped_total{a="b"} 5 1700000000000
bare 1e3
   indented 2
no_value{a="b"}
unterminated{a="b 4
bad_float{a="b"} twelve
missing_quote{a=b} 1
{a="b"} 9
`
	s := ParseMetrics(text)
	byName := map[string]Series{}
	for _, x := range s {
		byName[x.Name] = x
	}
	if len(s) != 8 {
		t.Errorf("%d series, want 8: %+v", len(s), s)
	}

	odd, ok := byName["odd_total"]
	if !ok {
		t.Fatal("odd_total was not parsed")
	}
	want := map[string]string{"a": `x"y`, "b": "1,2", "c": "}{", "d": `back\slash`, "e": "new\nline"}
	for k, v := range want {
		if odd.Labels[k] != v {
			t.Errorf("label %s = %q, want %q", k, odd.Labels[k], v)
		}
	}
	if odd.Value != 7 {
		t.Errorf("odd_total = %v, want 7", odd.Value)
	}
	if sp := byName["spaced_total"]; sp.Value != 3 || sp.Labels["a"] != "1" || sp.Labels["b"] != "2" {
		t.Errorf("spaced_total = %+v", sp)
	}
	if !math.IsNaN(byName["nan_gauge"].Value) {
		t.Errorf("NaN = %v", byName["nan_gauge"].Value)
	}
	if !math.IsInf(byName["inf_gauge"].Value, 1) || !math.IsInf(byName["neg_inf_gauge"].Value, -1) {
		t.Errorf("Inf = %v, %v", byName["inf_gauge"].Value, byName["neg_inf_gauge"].Value)
	}
	if st := byName["stamped_total"]; st.Value != 5 {
		t.Errorf("a timestamp was read as the value: %v", st.Value)
	}
	if byName["bare"].Value != 1000 || byName["bare"].Labels == nil {
		t.Errorf("bare = %+v; want 1000 and an empty, non-nil label map", byName["bare"])
	}
	if byName["indented"].Value != 2 {
		t.Errorf("indented = %v", byName["indented"].Value)
	}
	for _, name := range []string{"no_value", "unterminated", "bad_float", "missing_quote", ""} {
		if _, ok := byName[name]; ok {
			t.Errorf("the unparsable line of %q became a series", name)
		}
	}
}

func TestSnapshotSum(t *testing.T) {
	s := ParseMetrics(`x_total{repo="a",result="hit"} 1
x_total{repo="a",result="miss"} 2
x_total{repo="b",result="hit"} 4
y_total{repo="a"} 100
`)
	if got := s.Sum("x_total", nil); got != 7 {
		t.Errorf("Sum(nil) = %v, want 7", got)
	}
	if got := s.Sum("x_total", func(l map[string]string) bool { return l["result"] == "hit" }); got != 5 {
		t.Errorf("Sum(hit) = %v, want 5", got)
	}
	if got := s.Sum("absent_total", nil); got != 0 {
		t.Errorf("Sum of an absent name = %v, want 0", got)
	}
	if got := Snapshot(nil).Sum("x_total", nil); got != 0 {
		t.Errorf("Sum over a nil snapshot = %v", got)
	}
}
