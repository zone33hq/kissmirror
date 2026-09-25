package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// results makes a full Results from the non-zero ones.
func results(kv ...any) Results {
	r := Results{}
	for _, k := range resultKeys {
		r[k] = 0
	}
	for i := 0; i < len(kv); i += 2 {
		r[kv[i].(string)] = int64(kv[i+1].(int))
	}
	return r
}

// sampleSummary is a complete full run of the three initial workloads, with
// figures of the size the spec's example shows.
func sampleSummary() Summary {
	row := func(w string, ok, retried bool, secs float64, bytes int64, r Results) RowSummary {
		var n int64
		for _, v := range r {
			n += v
		}
		return RowSummary{Workload: w, Format: w, OK: ok, Retried: retried, Seconds: secs, UpstreamBytes: bytes, Requests: n, Results: r}
	}
	return Summary{
		Version: 1, Mode: "full", KissMirrorVersion: "v0.3.0",
		StartedAt: time.Date(2026, 9, 25, 14, 3, 11, 0, time.UTC),
		Complete:  true,
		Acts: []ActSummary{
			{Name: "cold", Seconds: 104.1, DockerHubPulls: 6, DedupSavedBytes: 48_000_000, Rows: []RowSummary{
				row("oci", true, false, 102.4, 612_000_000, results("miss", 60, "hit", 4)),
				row("pypi", true, true, 58.2, 187_000_000, results("miss", 212)),
				row("raw", true, false, 21.0, 71_000_000, results("miss", 1)),
			}},
			{Name: "warm", Seconds: 9.4, DedupSavedBytes: 48_000_000, Rows: []RowSummary{
				row("oci", true, false, 9.1, 0, results("hit", 64)),
				row("pypi", true, false, 6.4, 0, results("hit", 212)),
				row("raw", true, false, 1.6, 0, results("hit", 1)),
			}},
			{Name: "cut", Seconds: 9.6, DedupSavedBytes: 48_000_000, Rows: []RowSummary{
				row("oci", true, false, 9.3, 0, results("hit", 58, "stale", 6)),
				row("pypi", true, false, 6.2, 0, results("hit", 207, "stale", 5)),
				row("raw", true, false, 2.4, 0, results("stale", 1)),
			}},
		},
		Coming: []string{"npm", "apt", "rpm", "apk", "maven"},
	}
}

// The document's field names are a contract with the live test and with
// whoever reads summary.json by hand; the golden file pins them.
func TestSummaryWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out", "summary.json")
	s := sampleSummary()
	if err := s.Write(path); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "summary.golden.json", string(got))

	var back Summary
	if err := json.Unmarshal(got, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, s) {
		t.Errorf("the document does not read back as written:\n%+v\n%+v", back, s)
	}

	// Written again over itself (the runner writes at every exit), with no
	// temporary file left next to it.
	s.Complete, s.Failure = false, "interrupted (SIGINT)"
	if err := s.Write(path); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "summary.json" {
		t.Errorf("the directory holds %v, want summary.json alone", entries)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), `"failure": "interrupted (SIGINT)"`) || !strings.Contains(string(b), `"complete": false`) {
		t.Errorf("rewritten document:\n%s", b)
	}
}

// A run that stopped before its first act still writes "acts": [], never
// null, and "coming": [] likewise: a reader of the document indexes them.
func TestSummaryWriteEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "summary.json")
	s := Summary{Version: 1, Mode: "quick", Failure: "preflight: /_health did not answer"}
	if err := s.Write(path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	for _, want := range []string{`"acts": []`, `"coming": []`, `"complete": false`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("document lacks %s:\n%s", want, b)
		}
	}
}

func TestSummaryWriteFails(t *testing.T) {
	// The parent is a file: nothing can be created under it.
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sampleSummary().Write(filepath.Join(parent, "summary.json")); err == nil {
		t.Error("Write under a file succeeded")
	}
}

// R4: a warm act that asks the mirror for fewer things than the cold act
// fetched means something between the builds and KissMirror kept a cache,
// and the warm figures measure that instead.
func TestSummaryHonest(t *testing.T) {
	if v := sampleSummary().Honest(); len(v) != 0 {
		t.Errorf("an honest run was flagged: %v", v)
	}

	s := sampleSummary()
	s.Acts[1].Rows[1].Results = results("hit", 150)
	v := s.Honest()
	if len(v) != 1 || !strings.Contains(v[0], "pypi") || !strings.Contains(v[0], "150") || !strings.Contains(v[0], "212") {
		t.Errorf("Honest() = %v, want one violation naming pypi, 150 and 212", v)
	}

	// A row that failed in either act proves nothing either way: a failed
	// build stops asking early. The failure is reported on its own.
	s.Acts[1].Rows[1].OK = false
	if v := s.Honest(); len(v) != 0 {
		t.Errorf("a failed row was judged: %v", v)
	}

	// A run that stopped before Act 2 has nothing to compare.
	s = sampleSummary()
	s.Acts = s.Acts[:1]
	if v := s.Honest(); len(v) != 0 {
		t.Errorf("a one-act run was judged: %v", v)
	}
}
