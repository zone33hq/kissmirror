package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/template"

	"go.yaml.in/yaml/v3"
)

// Workload is one directory of demo/workloads: a Dockerfile, what it copies,
// and a workload.yaml that says which format it exercises and with which
// build arguments. It is how a format joins the demo: a new format adds a
// directory, and nothing in the runner changes.
type Workload struct {
	Name   string            // the directory's name
	Dir    string            // absolute path: the build context
	Format string            // matched against the formats /_status reports
	Title  string            // what the build does, in a few words
	Full   map[string]string // build arguments of a full run, templates unexpanded
	Quick  map[string]string // of a quick run; full's when the file has no quick:
}

// MirrorRef is how a build reaches KissMirror from the builders' network: the
// base URL for tools that take one (pip, curl) and the bare host for tools
// that want a host (pip's trusted-host, an image reference).
type MirrorRef struct {
	URL  string // "http://kissmirror:8080"
	Host string // "kissmirror:8080"
}

// workloadFile is workload.yaml. There is deliberately no list of repos
// (ruling R2): the builds run in parallel and every one of them pulls its base
// image through the docker repo, so a row's figures are the sums over every
// repo of its format, and a file that named repos would promise an
// attribution the runner cannot make. An unknown key is an error, so that a
// file written against an older idea of the shape says so.
type workloadFile struct {
	Format string        `yaml:"format"`
	Title  string        `yaml:"title"`
	Full   *workloadMode `yaml:"full"`
	Quick  *workloadMode `yaml:"quick"`
}

type workloadMode struct {
	Args map[string]string `yaml:"args"`
}

// LoadWorkloads reads every workload under root, sorted by name. A file next
// to the workloads and a directory whose name starts with a dot are ignored;
// any other directory must be a complete workload. Everything that can be
// wrong with one — no Dockerfile, a key the runner does not know, a template
// that does not expand, two workloads of one format — is found here, in the
// preflight, and not half-way through Act 1.
func LoadWorkloads(root string) ([]Workload, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("workloads: %w", err)
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("workloads: %w", err)
	}
	var out []Workload
	byFormat := map[string]string{}
	for _, e := range entries { // ReadDir sorts by name
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		w, err := loadWorkload(abs, e.Name())
		if err != nil {
			return nil, err
		}
		// One row per format, and a row is the sum over the format's repos:
		// two workloads of one format would share every figure.
		if other, dup := byFormat[w.Format]; dup {
			return nil, fmt.Errorf("workloads: %q and %q are both format %s; a format has one workload", w.Name, other, w.Format)
		}
		byFormat[w.Format] = w.Name
		out = append(out, w)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("workloads: no workload under %s", abs)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func loadWorkload(root, name string) (Workload, error) {
	dir := filepath.Join(root, name)
	if _, err := os.Stat(filepath.Join(dir, "Dockerfile")); err != nil {
		return Workload{}, fmt.Errorf("workload %s: no Dockerfile: %w", name, err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "workload.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return Workload{}, fmt.Errorf("workload %s: no workload.yaml", name)
	}
	if err != nil {
		return Workload{}, fmt.Errorf("workload %s: %w", name, err)
	}
	where := name + "/workload.yaml"

	var f workloadFile
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return Workload{}, fmt.Errorf("%s: %w", where, err)
	}
	if f.Format == "" {
		return Workload{}, fmt.Errorf("%s: no format", where)
	}
	w := Workload{Name: name, Dir: dir, Format: f.Format, Title: f.Title, Full: map[string]string{}}
	if w.Title == "" {
		w.Title = name
	}
	if f.Full != nil && f.Full.Args != nil {
		w.Full = f.Full.Args
	}
	w.Quick = w.Full
	if f.Quick != nil && f.Quick.Args != nil {
		w.Quick = f.Quick.Args
	}

	// Expand every template once against a placeholder mirror, so that a
	// typo is a load error.
	probe := MirrorRef{URL: "http://mirror:8080", Host: "mirror:8080"}
	for _, m := range []struct {
		name string
		args map[string]string
	}{{"full", w.Full}, {"quick", w.Quick}} {
		if _, err := expand(m.args, probe); err != nil {
			return Workload{}, fmt.Errorf("%s: %s: %w", where, m.name, err)
		}
	}
	return w, nil
}

// BuildArgs returns the build arguments of one mode with {{.Mirror}} and
// {{.MirrorHost}} expanded, in a new map.
func (w Workload) BuildArgs(quick bool, m MirrorRef) (map[string]string, error) {
	args := w.Full
	if quick {
		args = w.Quick
	}
	out, err := expand(args, m)
	if err != nil {
		return nil, fmt.Errorf("workload %s: %w", w.Name, err)
	}
	return out, nil
}

// expand runs each value through text/template with the mirror's two names.
// A field other than those two is an error (a template reading a missing
// field of a struct fails at execution), and so is a template that does not
// parse.
func expand(args map[string]string, m MirrorRef) (map[string]string, error) {
	data := struct{ Mirror, MirrorHost string }{m.URL, m.Host}
	out := make(map[string]string, len(args))
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys) // the first error is the same one every time
	for _, k := range keys {
		t, err := template.New(k).Option("missingkey=error").Parse(args[k])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		var b strings.Builder
		if err := t.Execute(&b, data); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = b.String()
	}
	return out, nil
}

// PlannedFormats are the formats the step-1 spec §14 plans after raw, pypi
// and oci, in the order the scoreboard's "coming next" line names them.
var PlannedFormats = []string{"npm", "apt", "rpm", "apk", "maven"}

// Discover matches the workloads against what KissMirror serves. run is the
// workloads whose format is served, in the order given. coming is the line
// under the scoreboard: the planned formats and the formats of workloads
// that are written but not served, less every format that is both served and
// built — planned ones first in their order, then the rest by name. A format
// served with no workload is on neither list: it works, and there is nothing
// to show for it yet.
func Discover(st Status, ws []Workload) (run []Workload, coming []string) {
	served := st.Formats()
	shown := map[string]bool{}
	var extra []string
	for _, w := range ws {
		if _, ok := served[w.Format]; ok {
			run = append(run, w)
			shown[w.Format] = true
			continue
		}
		extra = append(extra, w.Format)
	}
	planned := map[string]bool{}
	for _, f := range PlannedFormats {
		planned[f] = true
		if !shown[f] {
			coming = append(coming, f)
		}
	}
	sort.Strings(extra)
	for i, f := range extra {
		if !planned[f] && (i == 0 || extra[i-1] != f) {
			coming = append(coming, f)
		}
	}
	return run, coming
}
