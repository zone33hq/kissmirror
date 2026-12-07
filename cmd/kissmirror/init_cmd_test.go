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
		if code != 2 || out != "" || !strings.Contains(errs, "formats: pypi, oci, npm, apt, apk, rpm, maven, hf, tunnel;") ||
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

// tunnel alone prints a gateway instance (tunnel spec §13.1): the tunnel
// block, one placeholder tunnel repo, no mirror.
func TestInitTunnelOnly(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "tunnel")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out), DataOptional: true})
	if err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if len(cfg.Repos) != 1 || cfg.Repos[0].Name != "example" || !cfg.Repos[0].Tunnel() || len(cfg.Repos[0].Hosts) != 1 || cfg.Repos[0].Hosts[0] != "api.example.com" {
		t.Errorf("repos: %s", cfg.ReposLine())
	}
	for _, want := range []string{"tunnel:\n  listen: \":3128\"\n", "main listener", "identities of its own", "written by `kissmirror init --formats tunnel`"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "pypi") || strings.Contains(out, "docker") {
		t.Errorf("a mirror in a gateway starter:\n%s", out)
	}
}

// tunnel with other formats adds the block and the placeholder repo to the
// mirror starter.
func TestInitTunnelWithPypi(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "pypi,tunnel")
	if code != 0 || strings.Contains(errs, "tunnel is") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out), DataOptional: true})
	if err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if got := cfg.ReposLine(); !strings.Contains(got, "pypi (builtin)") || cfg.Repo("example") == nil || !cfg.Repo("example").Tunnel() || cfg.Tunnel.Listen != ":3128" {
		t.Errorf("repos: %s, tunnel %+v", got, cfg.Tunnel)
	}
	_, plain, _ := runCLI("init", "--formats", "pypi")
	if !strings.Contains(out, "  # pypi\n") || !strings.Contains(out, "\n  pypi:") || strings.Count(out, "\n") <= strings.Count(plain, "\n") {
		t.Errorf("the pypi starter:\n%s", out)
	}
	// An unknown item still names tunnel among the valid ones.
	if _, _, errs := runCLI("init", "--formats", "nope"); !strings.Contains(errs, "tunnel") {
		t.Errorf("error does not name tunnel: %q", errs)
	}
}
