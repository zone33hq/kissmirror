package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeWorkload makes root/name with a Dockerfile and the given
// workload.yaml; an empty yaml leaves the file out.
func writeWorkload(t *testing.T, root, name, yaml string) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM scratch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if yaml != "" {
		if err := os.WriteFile(filepath.Join(dir, "workload.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const pypiYAML = `format: pypi
title: "numpy pandas scipy pyarrow (pip + uv)"
full:
  args: { REQUIREMENTS: requirements.txt, INDEX: "{{.Mirror}}/pypi/simple/", HOST: "{{.MirrorHost}}" }
quick:
  args: { REQUIREMENTS: requirements-quick.txt, INDEX: "{{.Mirror}}/pypi/simple/", HOST: "{{.MirrorHost}}" }
`

func TestLoadWorkloads(t *testing.T) {
	root := t.TempDir()
	writeWorkload(t, root, "raw", "format: raw\ntitle: the Go toolchain\nfull:\n  args: { BASE: \"{{.Mirror}}/golang/\" }\n")
	writeWorkload(t, root, "pypi", pypiYAML)
	// A file next to the workloads and a hidden directory are not workloads.
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".cache"), 0o755); err != nil {
		t.Fatal(err)
	}

	ws, err := LoadWorkloads(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 2 || ws[0].Name != "pypi" || ws[1].Name != "raw" {
		t.Fatalf("workloads = %+v; want pypi then raw", ws)
	}
	p := ws[0]
	if p.Format != "pypi" || p.Title != "numpy pandas scipy pyarrow (pip + uv)" {
		t.Errorf("pypi = %+v", p)
	}
	if !filepath.IsAbs(p.Dir) || filepath.Base(p.Dir) != "pypi" {
		t.Errorf("Dir = %q, want an absolute path ending in pypi", p.Dir)
	}
	if p.Full["REQUIREMENTS"] != "requirements.txt" || p.Quick["REQUIREMENTS"] != "requirements-quick.txt" {
		t.Errorf("args = %v / %v", p.Full, p.Quick)
	}
	// The templates are kept as written; BuildArgs expands them.
	if p.Full["INDEX"] != "{{.Mirror}}/pypi/simple/" {
		t.Errorf("INDEX = %q, want the template unexpanded", p.Full["INDEX"])
	}
	// A workload without quick: builds the same thing in both modes.
	if !reflect.DeepEqual(ws[1].Quick, ws[1].Full) {
		t.Errorf("raw quick = %v, want full's %v", ws[1].Quick, ws[1].Full)
	}
}

// A relative root still gives absolute directories: the runner hands them to
// buildctl, whose working directory is not the runner's business.
func TestLoadWorkloadsRelativeRoot(t *testing.T) {
	root := t.TempDir()
	writeWorkload(t, root, "raw", "format: raw\n")
	t.Chdir(root)
	ws, err := LoadWorkloads(".")
	if err != nil {
		t.Fatal(err)
	}
	if len(ws) != 1 || !filepath.IsAbs(ws[0].Dir) {
		t.Fatalf("workloads = %+v", ws)
	}
	// A title is optional; the name stands in.
	if ws[0].Title != "raw" || ws[0].Full == nil || ws[0].Quick == nil {
		t.Errorf("raw = %+v; want title raw and empty, non-nil args", ws[0])
	}
}

// Every mistake a workload can hold is found when the workloads are loaded,
// in the preflight, and never half-way through Act 1.
func TestLoadWorkloadsErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, root string)
		want  string
	}{
		{"duplicate format", func(t *testing.T, root string) {
			writeWorkload(t, root, "pypi", "format: pypi\n")
			writeWorkload(t, root, "pypi-uv", "format: pypi\n")
		}, `"pypi-uv" and "pypi" are both format pypi`},
		{"no Dockerfile", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: raw\n")
			if err := os.Remove(filepath.Join(root, "raw", "Dockerfile")); err != nil {
				t.Fatal(err)
			}
		}, "raw: no Dockerfile"},
		{"no workload.yaml", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "")
		}, "raw: no workload.yaml"},
		{"bad yaml", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: [raw\n")
		}, "raw/workload.yaml"},
		// R2: a row's figures are per format, so a list of repos would be a
		// promise the runner cannot keep. It is refused like any unknown key.
		{"unknown key", func(t *testing.T, root string) {
			writeWorkload(t, root, "pypi", "format: pypi\nrepos: [pypi]\n")
		}, "field repos not found"},
		{"unknown key under a mode", func(t *testing.T, root string) {
			writeWorkload(t, root, "pypi", "format: pypi\nfull:\n  arg: { A: b }\n")
		}, "field arg not found"},
		{"no format", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "title: x\n")
		}, "raw/workload.yaml: no format"},
		{"bad template", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: raw\nfull:\n  args: { A: \"{{.Mirror\" }\n")
		}, "raw/workload.yaml: full: A"},
		{"unknown template field", func(t *testing.T, root string) {
			writeWorkload(t, root, "raw", "format: raw\nquick:\n  args: { A: \"{{.Registry}}\" }\n")
		}, "raw/workload.yaml: quick: A"},
		{"no workloads", func(t *testing.T, root string) {}, "no workload"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			c.setup(t, root)
			_, err := LoadWorkloads(root)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want one containing %q", err, c.want)
			}
		})
	}
	if _, err := LoadWorkloads(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("an absent root loaded")
	}
}

func TestBuildArgs(t *testing.T) {
	root := t.TempDir()
	writeWorkload(t, root, "pypi", pypiYAML)
	ws, err := LoadWorkloads(root)
	if err != nil {
		t.Fatal(err)
	}
	m := MirrorRef{URL: "http://kissmirror:8080", Host: "kissmirror:8080"}

	full, err := ws[0].BuildArgs(false, m)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"REQUIREMENTS": "requirements.txt",
		"INDEX":        "http://kissmirror:8080/pypi/simple/",
		"HOST":         "kissmirror:8080",
	}
	if !reflect.DeepEqual(full, want) {
		t.Errorf("full = %v, want %v", full, want)
	}
	quick, err := ws[0].BuildArgs(true, m)
	if err != nil {
		t.Fatal(err)
	}
	if quick["REQUIREMENTS"] != "requirements-quick.txt" || quick["INDEX"] != want["INDEX"] {
		t.Errorf("quick = %v", quick)
	}
	// Expanding must not write into the workload's own maps: the next act
	// expands them again.
	if ws[0].Full["INDEX"] != "{{.Mirror}}/pypi/simple/" {
		t.Errorf("BuildArgs changed the workload: %v", ws[0].Full)
	}

	bad := Workload{Name: "x", Full: map[string]string{"A": "{{.Nope}}"}}
	if _, err := bad.BuildArgs(false, m); err == nil {
		t.Error("an unknown template field expanded")
	}
}

func TestDiscover(t *testing.T) {
	st := decodeStatus(t, readTestdata(t, "status.json")) // oci, pypi, raw
	ws := []Workload{
		{Name: "apt", Format: "apt"},     // planned, its workload written before the format landed
		{Name: "oci", Format: "oci"},     // served
		{Name: "pypi", Format: "pypi"},   // served
		{Name: "zig", Format: "zigpkg"},  // neither planned nor served
		{Name: "cargo", Format: "cargo"}, // idem, and first by name
	}
	run, coming := Discover(st, ws)
	var names []string
	for _, w := range run {
		names = append(names, w.Name)
	}
	if !reflect.DeepEqual(names, []string{"oci", "pypi"}) {
		t.Errorf("run = %v, want [oci pypi]", names)
	}
	// raw is served with no workload, so it is on neither list; the
	// planned formats come first in their order, then the rest by name.
	wantComing := []string{"npm", "apt", "rpm", "apk", "maven", "cargo", "zigpkg"}
	if !reflect.DeepEqual(coming, wantComing) {
		t.Errorf("coming = %v, want %v", coming, wantComing)
	}

	// The day npm is served and has its workload, it leaves the line.
	st.Repos = append(st.Repos, StatusRepo{Name: "npm", Format: "npm", Configured: true})
	run, coming = Discover(st, append(ws, Workload{Name: "npm", Format: "npm"}))
	if len(run) != 3 || run[2].Name != "npm" {
		t.Errorf("run = %+v, want oci, pypi, npm", run)
	}
	if !reflect.DeepEqual(coming, []string{"apt", "rpm", "apk", "maven", "cargo", "zigpkg"}) {
		t.Errorf("coming = %v", coming)
	}
}
