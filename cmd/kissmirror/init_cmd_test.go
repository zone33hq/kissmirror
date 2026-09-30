package main

import (
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// Without --formats, init prints the demo set's starter on stdout and nothing
// else (defaults first-run spec §4); the file loads as serve would load it.
func TestInit(t *testing.T) {
	code, out, errs := runCLI("init")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	golden(t, "init.golden", out)
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "docker (builtin), pypi (builtin)" {
		t.Errorf("repos: %s", got)
	}
}

// The header names the command that was run, in a form that runs again.
func TestInitHeader(t *testing.T) {
	// However the list was spelt, the header gives it in the one form that
	// can be pasted back: items trimmed, joined by commas, nothing to quote.
	for _, args := range [][]string{{"--formats", "pypi,ghcr"}, {"--formats", "pypi, ghcr"}, {"--formats= pypi ,ghcr "}} {
		code, out, _ := runCLI(append([]string{"init"}, args...)...)
		if code != 0 || !strings.HasPrefix(out, "# KissMirror configuration, written by `kissmirror init --formats pypi,ghcr` (kissmirror dev).\n") {
			t.Fatalf("%q: code %d:\n%s", args, code, out)
		}
		if !strings.Contains(out, "\n  ghcr:") || !strings.Contains(out, "\noci: { default_repo: ghcr }\n") {
			t.Errorf("%q: the selection:\n%s", args, out)
		}
	}
}

// all warns on stderr and in the file.
func TestInitAll(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "all")
	warning := config.StarterAllWarning()
	if code != 0 || errs != "kissmirror: "+warning+"\n" || !strings.Contains(out, "# "+warning+"\nrepos:\n") {
		t.Fatalf("code %d, stderr %q:\n%s", code, errs, out)
	}
}

// An unknown item or an empty list: exit 2, the valid names on stderr,
// nothing on stdout.
func TestInitErrors(t *testing.T) {
	var names []string
	for _, e := range config.Catalogue() {
		names = append(names, e.Name)
	}
	for _, args := range [][]string{
		{"init", "--formats", "npn"}, {"init", "--formats", ""}, {"init", "--formats=pypi,"},
	} {
		code, out, errs := runCLI(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "formats: pypi, oci, npm, apt, apk, rpm, maven, hf;") ||
			!strings.Contains(errs, "repos: "+strings.Join(names, ", ")+";") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
	for _, args := range [][]string{{"init", "extra"}, {"init", "--nope"}} {
		if code, out, _ := runCLI(args...); code != 2 || out != "" {
			t.Errorf("%v: code %d, stdout %q", args, code, out)
		}
	}
}

// A format selection says on stderr which extra repos it left out, so that a
// user who asked for apt learns that cuda exists (defaults spec §11.2); the
// file still loads with the selection alone. Naming the extra repo selects it.
func TestInitExtras(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "apt")
	if code != 0 || errs != "kissmirror: extra repos are selected by name only, left out: cuda, nvidia-container-toolkit, rocm (for example --formats apt,cuda)\n" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if !strings.Contains(out, "\n  # cuda:") || !strings.Contains(out, "\n  debian:") {
		t.Errorf("the selection:\n%s", out)
	}
	code, out, errs = runCLI("init", "--formats", "cuda")
	if code != 0 || errs != "" || !strings.Contains(out, "\n  cuda:") {
		t.Errorf("by name: code %d, stderr %q:\n%s", code, errs, out)
	}
}

// init -h names the extra repos, so that the help is where a user finds them.
func TestInitHelpNamesTheExtras(t *testing.T) {
	_, _, errs := runCLI("init", "-h")
	for _, e := range config.Catalogue() {
		if e.Extra && !strings.Contains(errs, e.Name) {
			t.Errorf("init -h does not name %s:\n%s", e.Name, errs)
		}
	}
	if !strings.Contains(errs, "a format leaves out its extra repos") {
		t.Errorf("init -h:\n%s", errs)
	}
}
