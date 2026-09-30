package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// rpmEntries are the thirteen rpm catalogue entries of the rpm spec §5.1 and
// the three of the AI spec §4, in the catalogue's order, and the host each
// one proxies. The last three are extra (defaults spec §11.2).
var rpmEntries = [][2]string{
	{"rocky", "dl.rockylinux.org"}, {"almalinux", "repo.almalinux.org"}, {"centos-stream", "mirror.stream.centos.org"},
	{"fedora", "dl.fedoraproject.org"}, {"epel", "dl.fedoraproject.org"}, {"oracle", "yum.oracle.com"},
	{"ubi", "cdn-ubi.redhat.com"}, {"amazonlinux", "cdn.amazonlinux.com"}, {"docker-ce-rpm", "download.docker.com"},
	{"microsoft-rpm", "packages.microsoft.com"}, {"postgresql-rpm", "download.postgresql.org"},
	{"nodesource-rpm", "rpm.nodesource.com"}, {"hashicorp", "rpm.releases.hashicorp.com"},
	{"cuda-rpm", "developer.download.nvidia.com"}, {"nvidia-container-toolkit-rpm", "nvidia.github.io"},
	{"rocm-rpm", "repo.radeon.com"},
}

// `init --formats rpm` selects the rpm catalogue entries, with no
// code of their own (rpm spec §5.1), but the three extra ones, which it
// names on stderr (defaults spec §11.2); and the file loads as serve would
// load it.
func TestInitFormatsRPM(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "rpm")
	if code != 0 || errs != "kissmirror: extra repos are selected by name only, left out: cuda-rpm, nvidia-container-toolkit-rpm, rocm-rpm (for example --formats rpm,cuda-rpm)\n" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	var want []string
	for _, e := range rpmEntries[:13] {
		if !strings.Contains(out, "\n  "+e[0]+":") {
			t.Errorf("init --formats rpm does not select %q:\n%s", e[0], out)
		}
		want = append(want, e[0]+" (builtin)")
	}
	for _, e := range rpmEntries[13:] {
		if !strings.Contains(out, "\n  # "+e[0]+":") {
			t.Errorf("init --formats rpm selects the extra %q:\n%s", e[0], out)
		}
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(cfg.ReposLine(), ", "); len(got) != len(want) {
		t.Errorf("repos: %v", got)
	}
}

// `presets --format rpm` lists the entries, each with the one
// egress host of its preset: none redirects its package downloads (rpm
// spec §5.1). The extra ones carry the mark the last line explains.
func TestPresetsFormatRPM(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "rpm")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(rpmEntries)+2 || lines[len(lines)-1] != presetsExtraLine {
		t.Fatalf("--format rpm:\n%s", out)
	}
	for i, e := range rpmEntries {
		f := strings.Fields(lines[i+1])
		if i >= 13 && len(f) > 2 && f[2] == "*" {
			f = append(f[:2], f[3:]...)
		} else if i >= 13 {
			t.Errorf("line %d: %q, want the extra mark", i+1, lines[i+1])
		}
		if len(f) < 4 || f[0] != "rpm" || f[1] != e[0] || f[3] != e[1] || !strings.Contains(f[2], e[1]) {
			t.Errorf("line %d: %q, want %s on %s", i+1, lines[i+1], e[0], e[1])
		}
	}
}

// `client-config` prints each rpm guide for a repo, the format being
// registered with the binary.
func TestClientConfigRPM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("data: "+dir+"\nrepos:\n  rocky:\n  epel:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for env, ids := range map[string][]string{
		"rocky":          {"repos.rocky", "dnf.check"},
		"amazonlinux":    {"repos.amazonlinux", "dnf.check"},
		"epel":           {"repos.epel"},
		"dockerfile":     {"dockerfile.rocky", "dockerfile.almalinux", "dockerfile.fedora", "dockerfile.ubi", "dockerfile.amazonlinux"},
		"postgresql-rpm": {"postgresql-rpm.repo"},
		"private":        {"repos.private"},
	} {
		code, out, errs := runCLI("client-config", "rocky", "--env", env, "--config", path, "--host", "http://mirror.example:8080")
		if code != 0 {
			t.Fatalf("%s: code %d, stderr %q", env, code, errs)
		}
		for _, id := range ids {
			if !strings.Contains(out, "["+id+"]") {
				t.Errorf("%s: no snippet %s:\n%s", env, id, out)
			}
		}
	}
	// amazonlinux is not listed: its snippet says which line to add, and
	// rewrites nothing.
	_, out, _ := runCLI("client-config", "rocky", "--env", "amazonlinux", "--config", path, "--host", "http://mirror.example:8080")
	if !strings.Contains(out, "add amazonlinux: under repos:") || strings.Contains(out, "point '") {
		t.Errorf("an unlisted entry:\n%s", out)
	}
}
