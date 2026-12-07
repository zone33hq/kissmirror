package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigCheck(t *testing.T) {
	// No repos: of its own: the demo set.
	code, out, _ := runCLI("config", "check", writeConfig(t, "data: /d\n"))
	if code != 0 || out != "ok: 2 repos enabled: docker, pypi\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", "--data", "/d")
	if code != 0 || !strings.HasPrefix(out, "ok: ") {
		t.Fatalf("defaults only: code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nrepos: {}\n"))
	if code != 0 || out != "ok: no repo enabled\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	// Two or more repos: the count and the names, in order.
	// One repo: the singular. The file's repos: is the whole list.
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n"))
	if code != 0 || out != "ok: 1 repo enabled: tools\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, `
data: /d
repos:
  tools: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
  alpha: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
`))
	if code != 0 || out != "ok: 2 repos enabled: alpha, tools\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestConfigCheckReportsErrors(t *testing.T) {
	path := writeConfig(t, "data: /d\nlisen: x\n")
	code, _, errs := runCLI("config", "check", path)
	if code != 1 || !strings.Contains(errs, path) || !strings.Contains(errs, "lisen") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

// An admin listener off loopback is a configuration error (auth spec §6.6,
// N2): `config check` refuses it with serve's reason, before any start.
func TestConfigCheckRefusesANonLoopbackAdminListener(t *testing.T) {
	path := writeConfig(t, "data: /d\nadmin_listen: \"0.0.0.0:8081\"\n")
	code, out, errs := runCLI("config", "check", path)
	if code != 1 || out != "" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !strings.Contains(errs, path) || !strings.Contains(errs, `admin_listen "0.0.0.0:8081" is not a loopback address`) {
		t.Fatalf("stderr %q", errs)
	}
}

// services is an npm key: `config check` refuses it on a pypi upstream, and
// the message names the file, the upstream and the key (npm spec §5.2, §10
// criterion 8).
func TestConfigCheckRefusesServicesOutsideNPM(t *testing.T) {
	path := writeConfig(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, services: true } ] } }\n")
	code, out, errs := runCLI("config", "check", path)
	if code != 1 || out != "" {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if !strings.Contains(errs, path) || !strings.Contains(errs, "repos.pypi.upstreams[0]: services only applies to npm repos") {
		t.Fatalf("stderr %q", errs)
	}
}

// The tunnel warnings of the start (tunnel spec §4.3, §5.2) are printed by
// `config check` too, and leave the check passing.
func TestConfigCheckWarnsAboutTunnels(t *testing.T) {
	code, out, errs := runCLI("config", "check", writeConfig(t, `
data: /d
tunnel: { listen: ":3128" }
repos:
  payments: { format: tunnel, hosts: [pypi.test] }
  pypi: { format: pypi, upstreams: [ { name: a, url: "https://pypi.test/simple/" } ] }
`))
	want := "kissmirror: warning: clients allowed to tunnel to pypi.test bypass the cache and the firewall of repo pypi\n" +
		"kissmirror: warning: the tunnel listener is plain HTTP: every token sent to it crosses the network in clear; set tls, or restrict tunnel repos with clients and grant them to anonymous\n"
	if code != 0 || out != "ok: 2 repos enabled: payments, pypi\n" || errs != want {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
}

func TestConfigShow(t *testing.T) {
	t.Setenv("NEXUS_PASSWORD", "s3cret")
	path := writeConfig(t, `
data: /d
repos:
  pypi:
    upstreams:
      - { name: internal, url: "https://nexus.corp/simple/", auth: { username: ci, password_env: NEXUS_PASSWORD } }
      - { preset: pypi.org }
  npm:
`)
	code, out, errs := runCLI("config", "show", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "https://pypi.org/simple/") {
		t.Fatalf("out:\n%s", out)
	}
	// The built-in npm repo, listed by its bare name, is written in full,
	// services included, so that the output stands on its own (npm spec
	// §5.1, defaults first-run spec §2.5).
	if !strings.Contains(out, "  npm:\n    format: npm\n") || !strings.Contains(out, "url: https://registry.npmjs.org/") ||
		!strings.Contains(out, "services: true") {
		t.Fatalf("out:\n%s", out)
	}
}

// The admin UI's password is a secret like an upstream's: `config show`
// names where it comes from and never prints it (step-3 spec §4).
func TestConfigShowNeverPrintsTheAdminPassword(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte("s3cret-admin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, "data: /d\nadmin_ui: { password_file: "+pw+" }\n")
	code, out, errs := runCLI("config", "show", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(out, "s3cret-admin") || !strings.Contains(out, "password_file: "+pw) {
		t.Fatalf("out:\n%s", out)
	}
}

func TestConfigUsage(t *testing.T) {
	for _, args := range [][]string{{"config"}, {"config", "frob"}, {"config", "show", "a", "b"}, {"config", "show", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
