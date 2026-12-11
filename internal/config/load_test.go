package config

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// loadString writes text to a temporary file and loads it with a fake
// environment.
func loadString(t *testing.T, text string, env map[string]string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(Options{Path: path, Getenv: func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}})
}

// The embedded defaults are a configuration file plus the catalogue, and
// hold no key either does not know.
func TestEmbeddedDefaultsAreStrict(t *testing.T) {
	dec := yaml.NewDecoder(bytes.NewReader(defaultsYAML))
	dec.KnownFields(true)
	var raw rawDefaults
	if err := dec.Decode(&raw); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultsOnly(t *testing.T) {
	cfg, err := Load(Options{Data: "/srv/kissmirror"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.AdminListen != "127.0.0.1:8081" || cfg.Data != "/srv/kissmirror" {
		t.Errorf("listeners or data: %+v", cfg)
	}
	if cfg.Dashboard != DashboardOn || cfg.TLS.Enabled() || cfg.ShutdownDrain != Duration(10*time.Second) {
		t.Errorf("flags: %+v", cfg)
	}
	if cfg.Log != (Log{Level: "info", Format: "json", Requests: LogRequestsAll}) {
		t.Errorf("log: %+v", cfg.Log)
	}
	wantCleanup := Cleanup{UnusedDays: 90, MinFree: MinFree{Percent: 5}, At: ClockTime{Hour: 3}}
	if cfg.Cleanup != wantCleanup {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	// The demo set, pypi and docker (defaults first-run spec §2.1); the
	// catalogue's oci entries are checked in oci_test.go.
	if len(cfg.Repos) != 2 || cfg.Repo("pypi") == nil || cfg.Repo("docker") == nil {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	want := &Repo{Name: "pypi", Builtin: true, Format: FormatPyPI, UnusedDays: 90, Upstreams: []*Upstream{{
		Preset: "pypi.org", Name: "pypi.org", URL: "https://pypi.org/simple/",
		TTL: TTL{D: 10 * time.Minute}, NotFoundTTL: Duration(10 * time.Minute),
		FileHosts: []string{"files.pythonhosted.org"}, MaxDownloads: 32,
	}}}
	if got := cfg.Repo("pypi"); !reflect.DeepEqual(got, want) {
		t.Errorf("pypi repo:\n got %+v\nwant %+v", got.Upstreams[0], want.Upstreams[0])
	}
	if cfg.Repo("nope") != nil {
		t.Error("Repo lookup is wrong")
	}
}

// A repo takes cleanup.unused_days unless it sets its own; 0 keeps forever
// (spec §5.3 and §10, cleanup rule 1).
func TestUnusedDaysPerRepo(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
cleanup: { unused_days: 30 }
repos:
  pypi:
  tools:
    format: raw
    unused_days: 0
    upstreams: [ { name: a, url: "https://x/" } ]
  keep:
    format: raw
    unused_days: 7
    upstreams: [ { name: a, url: "https://x/" } ]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"pypi": 30, "tools": 0, "keep": 7} {
		if got := cfg.Repo(name).UnusedDays; got != want {
			t.Errorf("%s: unused_days = %d, want %d", name, got, want)
		}
	}
}

func TestDataIsRequired(t *testing.T) {
	if _, err := Load(Options{}); err == nil {
		t.Fatal("want an error")
	}
}

const companyFile = `
data: /srv/kissmirror
cleanup: { max_size: 500GiB, unused_days: 90 }
repos:
  pypi:
    upstreams:
      - name: internal
        url: https://nexus.corp/repository/pypi-hosted/simple
        auth: { username: ci, password_env: NEXUS_PASSWORD }
        names: ["acme-*", "corp-utils"]
      - preset: pypi.org
`

func TestCompanyFile(t *testing.T) {
	cfg, err := loadString(t, companyFile, map[string]string{"NEXUS_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	wantCleanup := Cleanup{MaxSize: 500 << 30, UnusedDays: 90, MinFree: MinFree{Percent: 5}, At: ClockTime{Hour: 3}}
	if cfg.Cleanup != wantCleanup {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	ups := cfg.Repo("pypi").Upstreams
	if len(ups) != 2 || ups[0].Name != "internal" || ups[1].Name != "pypi.org" {
		t.Fatalf("upstreams: %+v", ups)
	}
	in := ups[0]
	if in.URL != "https://nexus.corp/repository/pypi-hosted/simple/" {
		t.Errorf("url: %q (a trailing slash must be added)", in.URL)
	}
	if in.TTL != (TTL{D: 30 * time.Second}) || in.NotFoundTTL != Duration(10*time.Minute) || in.MaxDownloads != 32 {
		t.Errorf("defaults of a custom pypi upstream: %+v", in)
	}
	if !reflect.DeepEqual(in.Names, []string{"acme-*", "corp-utils"}) || in.FileHosts != nil {
		t.Errorf("names or file hosts: %+v", in)
	}
	if in.Auth == nil || in.Auth.Username != "ci" || in.Auth.Password() != "s3cret" || in.Auth.Token() != "" {
		t.Errorf("auth: %+v", in.Auth)
	}
	if ups[1].Auth != nil || ups[1].TTL != (TTL{D: 10 * time.Minute}) {
		t.Errorf("preset upstream: %+v", ups[1])
	}
}

func TestDisableBuiltinRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { enabled: false }, docker: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("pypi") != nil || len(cfg.Repos) != 1 || !reflect.DeepEqual(cfg.Disabled, []string{"pypi"}) {
		t.Fatalf("repos: %+v, disabled %v", cfg.Repos, cfg.Disabled)
	}
}

func TestRawRepoAndOrder(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
dashboard: false
shutdown_drain: 0s
repos:
  tools:
    format: raw
    deny: ["*.exe"]
    upstreams:
      - { name: nodejs, url: "https://nodejs.org/dist" }
      - { name: archive, url: "http://archive.example/pub/", ttl: forever, not_found_ttl: 1m, max_downloads: 4 }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dashboard != DashboardOff || cfg.ShutdownDrain != 0 {
		t.Errorf("dashboard %v, drain %v", cfg.Dashboard, cfg.ShutdownDrain)
	}
	names := make([]string, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	if !slices.IsSorted(names) || !slices.Contains(names, "tools") {
		t.Fatalf("repos must be sorted by name: %v", names)
	}
	tools := cfg.Repo("tools")
	if tools.Format != FormatRaw || !reflect.DeepEqual(tools.Deny, []string{"*.exe"}) {
		t.Errorf("tools: %+v", tools)
	}
	a, b := tools.Upstreams[0], tools.Upstreams[1]
	if a.URL != "https://nodejs.org/dist/" || a.TTL != (TTL{D: 24 * time.Hour}) {
		t.Errorf("first upstream: %+v", a)
	}
	if !b.TTL.Forever || b.NotFoundTTL != Duration(time.Minute) || b.MaxDownloads != 4 {
		t.Errorf("second upstream: %+v", b)
	}
}

func TestPresetOverrides(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  pypi:
    upstreams:
      - { preset: pypi.org, name: mirror, ttl: 1m, max_downloads: 4, file_hosts: [files.example] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := cfg.Repo("pypi").Upstreams[0]
	if u.Name != "mirror" || u.Preset != "pypi.org" || u.URL != "https://pypi.org/simple/" ||
		u.TTL != (TTL{D: time.Minute}) || u.MaxDownloads != 4 || !reflect.DeepEqual(u.FileHosts, []string{"files.example"}) {
		t.Fatalf("got %+v", u)
	}
}

func TestDataFlagOverridesFileAndBecomesAbsolute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.yaml")
	if err := os.WriteFile(path, []byte("data: /from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Options{Path: path, Data: "relative/dir"})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cfg.Data) || filepath.Base(cfg.Data) != "dir" {
		t.Fatalf("data = %q", cfg.Data)
	}
}

func TestSecretsFromFiles(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	tok := filepath.Join(dir, "tok")
	os.WriteFile(pw, []byte("from-file\n"), 0o600)
	os.WriteFile(tok, []byte("tok-123\r\n"), 0o600)
	cfg, err := loadString(t, `
data: /d
repos:
  tools:
    format: raw
    upstreams:
      - { name: a, url: "https://a.example/", auth: { username: u, password_file: `+pw+` } }
      - { name: b, url: "https://b.example/", auth: { token_file: `+tok+` } }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	ups := cfg.Repo("tools").Upstreams
	if ups[0].Auth.Password() != "from-file" || ups[1].Auth.Token() != "tok-123" {
		t.Fatalf("secrets: %q, %q", ups[0].Auth.Password(), ups[1].Auth.Token())
	}
}

func TestMissingFile(t *testing.T) {
	if _, err := Load(Options{Path: filepath.Join(t.TempDir(), "absent.yaml")}); err == nil {
		t.Fatal("want an error")
	}
}

// A command that never opens the store — `client-config` — loads the
// configuration with DataOptional, so that the guides can be printed on a
// deployment that has no configuration file at all (spec §11.2: the command
// has no --data flag).
func TestDataOptional(t *testing.T) {
	cfg, err := Load(Options{DataOptional: true})
	if err != nil {
		t.Fatalf("with no data: %v", err)
	}
	if cfg.Data != "" {
		t.Errorf("data = %q, want it left empty", cfg.Data)
	}
	if cfg.Repo("pypi") == nil || cfg.Repo("docker") == nil {
		t.Errorf("the demo set is still resolved: %+v", cfg.Repos)
	}
	// `data` is still honoured when something does set it.
	cfg, err = Load(Options{DataOptional: true, Data: "relative/dir"})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cfg.Data) || filepath.Base(cfg.Data) != "dir" {
		t.Errorf("data = %q, want the absolute path", cfg.Data)
	}
	// Nothing else is relaxed: every other error is still an error.
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("log: { level: loud }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(Options{Path: path, DataOptional: true}); err == nil {
		t.Error("a bad log level must still fail")
	}
	// Without the option, `data` is required as before.
	if _, err := Load(Options{}); err == nil || !strings.Contains(err.Error(), "data: required") {
		t.Errorf("without the option: %v", err)
	}
}
