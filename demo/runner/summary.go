package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Summary is demo/out/summary.json (spec §9): what the run did, act by act,
// written at the end of every run, complete or not. The live acceptance test
// asserts on it, so its field names are a contract (testdata/summary.golden.json
// pins them); Version changes if a field's meaning does.
type Summary struct {
	Version           int       `json:"version"` // 1
	Mode              string    `json:"mode"`    // "full" | "quick"
	KissMirrorVersion string    `json:"kissmirror_version"`
	StartedAt         time.Time `json:"started_at"`
	// Complete is false when the run stopped early (a preflight failure, a
	// signal, a failed act); the acts that ran are recorded all the same.
	Complete bool         `json:"complete"`
	Failure  string       `json:"failure,omitempty"` // why the run stopped early
	Acts     []ActSummary `json:"acts"`
	Coming   []string     `json:"coming"`
}

// ActSummary is one act: a row per workload, and the figures that are not
// per row.
type ActSummary struct {
	Name string `json:"name"` // "cold" | "warm" | "cut"
	// Seconds is the act's wall time: from the first build's start to the
	// last one's end. The builds run side by side, so it is not the sum of
	// the rows' times; and it leaves out the wait for KissMirror's figures
	// after Act 1, which is the demo measuring, not the mirror serving.
	Seconds        float64      `json:"seconds"`
	Rows           []RowSummary `json:"rows"`
	DockerHubPulls int64        `json:"dockerhub_pulls"`
	// DedupSavedBytes is kissmirror_blob_dedup_saved_bytes at the end of the
	// act: a gauge of the store, not a delta.
	DedupSavedBytes int64 `json:"dedup_saved_bytes"`
}

// RowSummary is one workload in one act. Its byte and request figures are
// those of every repo of its format, so the base images every
// build pulls through the docker repo count in the oci row.
type RowSummary struct {
	Workload      string  `json:"workload"`
	Format        string  `json:"format"`
	OK            bool    `json:"ok"`
	Retried       bool    `json:"retried"`
	Seconds       float64 `json:"seconds"`
	UpstreamBytes int64   `json:"upstream_bytes"`
	Requests      int64   `json:"requests"`
	Results       Results `json:"results"`
}

// Write saves the summary as indented JSON at path, creating its directory.
// It writes a temporary file beside it and renames it over the old one, so
// that a reader — the live test, a person with `cat` — sees the previous
// document or the new one, never half of one, even when the runner is killed
// while writing.
func (s Summary) Write(path string) error {
	// A document a program reads should not have to tell null from empty.
	if s.Acts == nil {
		s.Acts = []ActSummary{}
	}
	if s.Coming == nil {
		s.Coming = []string{}
	}
	acts := make([]ActSummary, len(s.Acts))
	for i, a := range s.Acts {
		if a.Rows == nil {
			a.Rows = []RowSummary{}
		}
		rows := make([]RowSummary, len(a.Rows))
		for j, r := range a.Rows {
			full := Results{}
			for _, k := range resultKeys {
				full[k] = r.Results[k]
			}
			for k, v := range r.Results { // a result a later release adds
				full[k] = v
			}
			r.Results = full
			rows[j] = r
		}
		a.Rows = rows
		acts[i] = a
	}
	s.Acts = acts

	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	b = append(b, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	f, err := os.CreateTemp(dir, ".summary-*.json")
	if err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) // after the rename it names nothing; before, it is litter
	if _, err := f.Write(b); err != nil {
		f.Close()
		return fmt.Errorf("summary: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	// CreateTemp makes the file 0600; the document is not a secret, and the
	// person who ran the demo in a container may read it as another user.
	if err := os.Chmod(tmp, 0o644); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("summary: %w", err)
	}
	return nil
}

// act returns the act of that name, or nil.
func (s Summary) act(name string) *ActSummary {
	for i := range s.Acts {
		if s.Acts[i].Name == name {
			return &s.Acts[i]
		}
	}
	return nil
}

// Honest checks that the warm act fetched no less than the cold one, and
// returns what violates it, one sentence per row; empty means the run is
// honest.
//
// Every act starts BuildKit with an empty state and builds with --no-cache,
// so the warm act must ask KissMirror for at least everything the cold act
// had to fetch: each of those misses comes back as a hit. If the warm act
// asked for less, something between the builds and the mirror remembered
// what it had downloaded — BuildKit's state survived, or a layer came from
// a local store — and the warm figures measure that cache, not KissMirror's.
//
// A row that failed in either act is not judged: a failed build stops asking
// early, and its failure is reported on its own.
func (s Summary) Honest() []string {
	cold, warm := s.act("cold"), s.act("warm")
	if cold == nil || warm == nil {
		return nil
	}
	var out []string
	for _, w := range warm.Rows {
		for _, c := range cold.Rows {
			if c.Workload != w.Workload || !c.OK || !w.OK {
				continue
			}
			if w.Results["hit"] < c.Results["miss"] {
				out = append(out, fmt.Sprintf(
					"%s: act 2 was answered %d times from the store, fewer than the %d objects act 1 fetched; something kept a cache between the builds and KissMirror, so act 2's figures are not KissMirror's",
					w.Workload, w.Results["hit"], c.Results["miss"]))
			}
		}
	}
	return out
}
