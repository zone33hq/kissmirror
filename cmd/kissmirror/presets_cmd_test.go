package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// The whole table, from the embedded catalogue alone: no configuration file,
// no data directory (defaults first-run spec §3).
func TestPresets(t *testing.T) {
	code, out, errs := runCLI("presets")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	golden(t, "presets.golden", out)
	// One row per catalogue entry, each with its egress hosts; an extra
	// entry's name carries the mark the last line explains (spec §11.2).
	for _, e := range config.Catalogue() {
		name := " " + e.Name + " "
		if e.Extra {
			name = " " + e.Name + " *"
		}
		if !strings.Contains(out, name) || !strings.Contains(out, strings.Join(e.EgressHosts(), " ")) {
			t.Errorf("%s: missing, unmarked or without its hosts:\n%s", e.Name, out)
		}
	}
	if !strings.HasSuffix(out, "\n"+presetsExtraLine+"\n") {
		t.Errorf("no line explaining the mark:\n%s", out)
	}
	// A selection without an extra entry has no mark to explain.
	if _, out, _ := runCLI("presets", "--format", "npm"); strings.Contains(out, presetsExtraLine) {
		t.Errorf("--format npm:\n%s", out)
	}
}

// --format keeps one format's rows; an unknown one names the formats.
func TestPresetsFormat(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "pypi")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	pypi := 0
	for _, e := range config.Catalogue() {
		if e.Format == config.FormatPyPI {
			pypi++
		}
	}
	// The rows, then the line explaining the mark of the extra entries.
	if len(lines) != 2+pypi || lines[len(lines)-1] != presetsExtraLine || !strings.HasPrefix(lines[0], "FORMAT") || !strings.HasPrefix(lines[1], "pypi    pypi ") {
		t.Errorf("--format pypi:\n%s", out)
	}
	code, out, errs := runCLI("presets", "--format", "npn")
	if code != 2 || out != "" || !strings.Contains(errs, `"npn"`) || !strings.Contains(errs, "pypi, oci") {
		t.Errorf("unknown format: code %d, stdout %q, stderr %q", code, out, errs)
	}
}

// --config adds ON: yes for the repos active in the file, off for those
// listed with enabled: false, nothing otherwise. The file need not name a
// data directory.
func TestPresetsConfig(t *testing.T) {
	path := writeConfig(t, "repos: { pypi: , ghcr: { enabled: false }, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n")
	code, out, errs := runCLI("presets", "--config", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	on := map[string]string{}
	for _, l := range strings.Split(out, "\n")[1:] {
		f := strings.Fields(l)
		switch {
		case len(f) == 0 || l == presetsExtraLine:
		case f[0] == "yes" || f[0] == "off":
			on[f[2]] = f[0]
		default:
			on[f[1]] = ""
		}
	}
	if !strings.HasPrefix(out, "ON ") || on["pypi"] != "yes" || on["ghcr"] != "off" || on["docker"] != "" || len(on) != len(config.Catalogue()) {
		t.Errorf("ON column: %v\n%s", on, out)
	}
	// The file names no data directory. serve and config check need one;
	// presets opens no store, so it reads the file all the same.
	if code, _, errs := runCLI("config", "check", path); code == 0 || !strings.Contains(errs, "data: required") {
		t.Errorf("config check without data: code %d, stderr %q", code, errs)
	}
	// An invalid file is config check's error, with its exit code.
	bad := writeConfig(t, "lisen: x\n")
	code, out, errs = runCLI("presets", "--config", bad)
	_, _, checkErrs := runCLI("config", "check", "--data", "/d", bad)
	if code != 1 || out != "" || errs != checkErrs {
		t.Errorf("bad file: code %d, stdout %q, stderr %q, config check %q", code, out, errs, checkErrs)
	}
}

// An entry with several upstreams takes one line each; the later lines leave
// the entry's own cells empty.
func TestPresetsSeveralUpstreams(t *testing.T) {
	var b bytes.Buffer
	writePresets(&b, []config.CatalogueEntry{{
		Name: "multi", Format: "raw", Note: "two sources",
		Upstreams: []*config.Upstream{{URL: "https://a.example/"}, {URL: "https://b.example/"}},
	}}, nil)
	want := "FORMAT  REPO   UPSTREAM            EGRESS HOSTS  NOTE\n" +
		"raw     multi  https://a.example/  a.example     two sources\n" +
		"               https://b.example/  b.example\n"
	if b.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestPresetsUsage(t *testing.T) {
	for _, args := range [][]string{{"presets", "extra"}, {"presets", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// A configuration with tunnel repos adds, after the upstream table, the hosts
// their tunnels may reach: the other half of what an operator hands to the
// firewall (tunnel spec §4.3).
func TestPresetsTunnelHosts(t *testing.T) {
	path := writeConfig(t, "tunnel: { listen: \":3128\" }\nrepos:\n  pypi:\n  payments: { format: tunnel, hosts: [ api.stripe.com, \"*.stripe.com:8443\" ] }\n")
	code, out, errs := runCLI("presets", "--config", path)
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	_, tail, ok := strings.Cut(out, "\n\n")
	if !ok {
		t.Fatalf("no second table:\n%s", out)
	}
	lines := strings.Split(strings.TrimSuffix(tail, "\n"), "\n")
	if len(lines) != 3 || strings.Join(strings.Fields(lines[0]), " ") != "TUNNEL REPO HOSTS" ||
		strings.Join(strings.Fields(lines[1]), " ") != "payments api.stripe.com:443" ||
		strings.Join(strings.Fields(lines[2]), " ") != "*.stripe.com:8443" {
		t.Errorf("tunnel table:\n%s", tail)
	}
	// Without tunnel repos, or without a file, the output has no such table.
	if _, out, _ := runCLI("presets", "--config", writeConfig(t, "repos: { pypi: }\n")); strings.Contains(out, "TUNNEL REPO") {
		t.Errorf("no tunnel repo:\n%s", out)
	}
}
