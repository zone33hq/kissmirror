package main

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// update rewrites the golden files of testdata/ from what the code produces:
//
//	go test ./demo/runner/ -update
//
// then read the diff. A golden file is the reviewable form of an output
// whose exact bytes matter to a reader: the scoreboard, the plain UI's
// lines, summary.json.
var update = flag.Bool("update", false, "rewrite the golden files of testdata/")

// golden compares got with testdata/name, or writes it there under -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from the golden file (run with -update, then read the diff)\n--- got:\n%s\n--- want:\n%s", name, got, want)
	}
}
