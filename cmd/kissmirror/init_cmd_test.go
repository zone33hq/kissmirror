package main

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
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
	for _, args := range [][]string{
		{"init", "--formats", "npn"}, {"init", "--formats", ""}, {"init", "--formats=pypi,"},
	} {
		code, out, errs := runCLI(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "formats: pypi, oci, npm, apt, apk, rpm, maven, hf;") ||
			!strings.Contains(errs, "repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard, "+
				"rocky, almalinux, centos-stream, fedora, epel, oracle, ubi, amazonlinux, docker-ce-rpm, microsoft-rpm, postgresql-rpm, nodesource-rpm, hashicorp, "+
				"maven-central, google, gradle-plugins, huggingface;") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
	for _, args := range [][]string{{"init", "extra"}, {"init", "--nope"}} {
		if code, out, _ := runCLI(args...); code != 2 || out != "" {
			t.Errorf("%v: code %d, stdout %q", args, code, out)
		}
	}
}
