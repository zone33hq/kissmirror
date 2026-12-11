package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The catalogue is defaults.yaml's catalogue:, in the order the file lists
// it, each entry with its note and its upstreams resolved through the
// presets (defaults first-run spec §2.2). Catalogue panics on invalid
// embedded defaults: this test is what proves they are not.
func TestCatalogue(t *testing.T) {
	cat := Catalogue()
	var names []string
	for _, e := range cat {
		names = append(names, e.Name)
		if e.Note == "" || strings.Contains(e.Note, "\n") {
			t.Errorf("%s: the note must be one line: %q", e.Name, e.Note)
		}
		if len(e.Upstreams) == 0 {
			t.Errorf("%s: no upstream", e.Name)
		}
		for _, u := range e.Upstreams {
			if !strings.HasSuffix(u.URL, "/") || u.Name == "" {
				t.Errorf("%s: upstream not resolved: %+v", e.Name, u)
			}
		}
	}
	want := []string{"pypi", "pytorch-cpu", "pytorch-cu126", "pytorch-cu130", "pytorch-cu132", "nvidia-pypi", "docker", "ghcr", "quay", "gcr", "mcr", "k8s", "ecr-public", "nvcr", "npm",
		"debian", "debian-security", "ubuntu", "ubuntu-security", "ubuntu-ports",
		"docker-ce", "microsoft", "postgresql", "nodesource", "ppa",
		"cuda", "nvidia-container-toolkit", "rocm",
		"alpine", "wolfi", "chainguard",
		"rocky", "almalinux", "centos-stream", "fedora", "epel", "oracle", "ubi", "amazonlinux",
		"docker-ce-rpm", "microsoft-rpm", "postgresql-rpm", "nodesource-rpm", "hashicorp",
		"cuda-rpm", "nvidia-container-toolkit-rpm", "rocm-rpm",
		"maven-central", "google", "gradle-plugins",
		"huggingface"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("catalogue order: %v, want %v", names, want)
	}
	pypi, docker := cat[0], cat[6]
	if pypi.Format != FormatPyPI || pypi.Note != "the Python Package Index" ||
		pypi.Upstreams[0].URL != "https://pypi.org/simple/" || pypi.Upstreams[0].Preset != "pypi.org" {
		t.Errorf("pypi: %+v %+v", pypi, pypi.Upstreams[0])
	}
	if got := pypi.EgressHosts(); !reflect.DeepEqual(got, []string{"pypi.org", "files.pythonhosted.org"}) {
		t.Errorf("pypi egress hosts: %v", got)
	}
	if docker.Format != FormatOCI || docker.Note != "Docker Hub; the default repo for bare /v2/ paths" || !docker.Upstreams[0].LibraryPrefix {
		t.Errorf("docker: %+v %+v", docker, docker.Upstreams[0])
	}
	if got := docker.EgressHosts(); !reflect.DeepEqual(got, []string{"registry-1.docker.io", "production.cloudflare.docker.com", "auth.docker.io"}) {
		t.Errorf("docker egress hosts: %v", got)
	}
}

// The formats are listed once each, in the order of their first entry: the
// order in which `presets` and `init` group the entries, and the list their
// errors give.
func TestCatalogueFormats(t *testing.T) {
	if got := CatalogueFormats(); !reflect.DeepEqual(got, []string{FormatPyPI, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM, FormatMaven, FormatHF}) {
		t.Errorf("formats: %v", got)
	}
	got := CatalogueFormats()
	got[0] = "changed"
	if CatalogueFormats()[0] != FormatPyPI {
		t.Error("a caller changed the formats")
	}
}

// An upstream reaches its URL's host, then its file_hosts, blob_hosts and
// token_realms, each once; an entry reaches what its upstreams reach, each
// once. Docker Hub's realm is in its entry: without it, a firewall built from
// the list refuses every token, and with it every pull (OCI spec §17).
func TestEgressHosts(t *testing.T) {
	a := &Upstream{URL: "https://a.example/simple/", FileHosts: []string{"b.example", "a.example"}, BlobHosts: []string{"c.example", "b.example"},
		TokenRealms: []string{"e.example", "c.example"}}
	if got := a.EgressHosts(); !reflect.DeepEqual(got, []string{"a.example", "b.example", "c.example", "e.example"}) {
		t.Errorf("upstream: %v", got)
	}
	for _, e := range Catalogue() {
		if e.Name == "docker" && !slices.Contains(e.EgressHosts(), "auth.docker.io") {
			t.Errorf("the docker entry reaches %v, without its token realm", e.EgressHosts())
		}
	}
	b := &Upstream{URL: "https://d.example/", BlobHosts: []string{"a.example"}}
	if got := (CatalogueEntry{Upstreams: []*Upstream{a, b}}).EgressHosts(); !reflect.DeepEqual(got, []string{"a.example", "b.example", "c.example", "e.example", "d.example"}) {
		t.Errorf("entry: %v", got)
	}
}

// Each call returns its own slice: a caller that sorts or trims what it got
// does not change what the next caller sees.
func TestCatalogueIsACopy(t *testing.T) {
	first := Catalogue()
	first[0] = CatalogueEntry{Name: "changed"}
	if Catalogue()[0].Name != "pypi" {
		t.Fatal("a caller changed the catalogue")
	}
}

// Every catalogue entry, listed alone by its bare name, loads and resolves to
// exactly the entry, marked built-in. A new entry is covered on the day it is
// added.
func TestEveryCatalogueEntryLoadsWhenListed(t *testing.T) {
	for _, e := range Catalogue() {
		t.Run(e.Name, func(t *testing.T) {
			text := "data: /d\nrepos:\n  " + e.Name + ":\n"
			if e.Format == FormatOCI && e.Name != "docker" {
				text += "oci: { default_repo: " + e.Name + " }\n"
			}
			cfg, err := loadString(t, text, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Repos) != 1 || cfg.Repos[0].Name != e.Name {
				t.Fatalf("repos: %+v", cfg.Repos)
			}
			r := cfg.Repos[0]
			if !r.Builtin || r.Format != e.Format || !reflect.DeepEqual(r.Upstreams, e.Upstreams) {
				t.Errorf("%s: builtin %v, format %q, upstreams %+v, want %+v", e.Name, r.Builtin, r.Format, r.Upstreams, e.Upstreams)
			}
		})
	}
}

// No file, a file without repos: and a file whose repos: is null (every line
// commented out) all give the demo set, pypi and docker (spec §2.1).
func TestDemoSet(t *testing.T) {
	check := func(name string, cfg *Config) {
		t.Helper()
		if got := cfg.ReposLine(); got != "docker (builtin), pypi (builtin)" {
			t.Errorf("%s: %s", name, got)
		}
		if cfg.OCI.DefaultRepo != "docker" {
			t.Errorf("%s: default_repo %q", name, cfg.OCI.DefaultRepo)
		}
	}
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	check("no file", cfg)
	for name, text := range map[string]string{
		"no repos:":   "data: /d\n",
		"null repos:": "data: /d\nrepos:\n  # pypi:\n  # ghcr:\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, cfg)
	}
}

// The user's repos: is the list of repos that exist: it replaces the demo
// set whole, and repos: {} leaves none (spec §2.1).
func TestUserReposReplaceTheDemoSet(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "tools (own)" {
		t.Errorf("repos: %s", got)
	}
	if cfg.OCI.DefaultRepo != "" {
		t.Errorf("default_repo %q with no oci repo", cfg.OCI.DefaultRepo)
	}
	cfg, err = loadString(t, "data: /d\nrepos: {}\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 0 || cfg.ReposLine() != "none" {
		t.Errorf("repos: {}: %+v", cfg.Repos)
	}
}

// A built-in name with fields is the catalogue's definition with those
// fields merged over it, lists replacing whole (spec §2.1).
func TestBuiltinRepoOverride(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  pypi:
  ghcr:
    listen: ":8082"
    upstreams:
      - { name: mirror, url: "https://ghcr-mirror.corp/" }
      - { preset: ghcr.io, ttl: 5m }
  tools:
    format: raw
    upstreams: [ { name: a, url: "https://x/" } ]
oci: { default_repo: ghcr }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "ghcr (builtin), pypi (builtin), tools (own)" {
		t.Errorf("repos: %s", got)
	}
	ghcr := cfg.Repo("ghcr")
	if ghcr.Format != FormatOCI || ghcr.Listen != ":8082" || len(ghcr.Upstreams) != 2 {
		t.Fatalf("ghcr: %+v", ghcr)
	}
	if u := ghcr.Upstreams[1]; u.URL != "https://ghcr.io/" || !reflect.DeepEqual(u.BlobHosts, []string{"pkg-containers.githubusercontent.com"}) {
		t.Errorf("the preset upstream: %+v", u)
	}
}

// enabled: false keeps its meaning, and the names so listed are kept, sorted,
// for the dashboard (spec §5.3).
func TestDisabledRepos(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  quay: { enabled: false }
  pypi:
  tools: { enabled: false, format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
  docker: { enabled: false }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "pypi (builtin)" {
		t.Errorf("repos: %s", got)
	}
	if !reflect.DeepEqual(cfg.Disabled, []string{"docker", "quay", "tools"}) {
		t.Errorf("disabled: %v", cfg.Disabled)
	}
}

// catalogue: and builtin_repos are refused with their own sentences, not with
// the unknown-key error a strict decode would give (spec §2.2, §2.3).
func TestRemovedAndReservedKeys(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\nbuiltin_repos: false\n": "builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)",
		"data: /d\nbuiltin_repos: true\n":  "builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)",
		"data: /d\ncatalogue: { mine: { format: raw, note: x, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n": "catalogue: the built-in repo catalogue cannot be defined in a configuration file",
	} {
		_, err := loadString(t, text, nil)
		if err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}

// note: belongs to a catalogue entry; under the user's repos: it is an
// unknown key (spec §2.2).
func TestNoteIsNotARepoKey(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { pypi: { note: mine } }\n", nil)
	if err == nil || !strings.Contains(err.Error(), "note") {
		t.Fatalf("got %v", err)
	}
}

// A name outside the catalogue is a new repo, which needs a format; within
// two edits of a catalogue name it is most likely that name mistyped, and
// the error says so (spec §2.1). One candidate, the closest, ties going to
// the first in catalogue order. A name the store refuses gets the hint too
// when its lower-case form is near a catalogue name; and a disabled name is
// held to the same rules, so that a typo in a repo one means to switch off
// is not silently accepted.
func TestCatalogueHint(t *testing.T) {
	cases := []struct{ text, want string }{
		{"repos: { dokcer: }", "repos.dokcer: a new repo needs format and upstreams; did you mean the built-in repo docker?"},
		{"repos: { pipy: { upstreams: [ { preset: pypi.org } ] } }", "repos.pipy: a new repo needs format and upstreams; did you mean the built-in repo pypi?"},
		{"repos: { ecr: { enabled: true } }", "repos.ecr: a new repo needs format and upstreams; did you mean the built-in repo gcr?"},
		{"repos: { xcr: { upstreams: [ { preset: gcr.io } ] } }", "; did you mean the built-in repo gcr?"},
		{"repos: { dokcer: { enabled: false } }", "repos.dokcer: a new repo needs format and upstreams; did you mean the built-in repo docker?"},
		{"repos: { Docker: }", `repos.Docker: invalid repo name "Docker" (lower-case letters, digits and '-', not starting with '-'); did you mean the built-in repo docker?`},
		{"repos: { PiPy: { enabled: false } }", "; did you mean the built-in repo pypi?"},
	}
	for _, c := range cases {
		_, err := loadString(t, "data: /d\n"+c.text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), c.want) {
			t.Errorf("%s: %v, want the suffix %q", c.text, err, c.want)
		}
	}
	// Far from every name, or with a format of its own: no hint.
	for text, want := range map[string]string{
		"repos: { tools: }":                                                 "repos.tools: a new repo needs format and upstreams",
		"repos: { tools: { enabled: false } }":                              "repos.tools: a new repo needs format and upstreams",
		"repos: { Tools: { format: raw } }":                                 `repos.Tools: invalid repo name "Tools"`,
		"repos: { dokcer: { format: raw } }":                                "repos.dokcer: at least one upstream is required",
		"repos: { internal-pypi: { upstreams: [ { preset: pypi.org } ] } }": "repos.internal-pypi: a new repo needs format and upstreams",
	} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || strings.Contains(err.Error(), "did you mean") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q without a hint", text, err, want)
		}
	}
}

// A built-in name keeps its format. An entry that changes it is a repo of
// one's own under a name that is taken, and the error says that, rather
// than complaining about the catalogue's upstreams, which the user never
// wrote.
func TestBuiltinRepoKeepsItsFormat(t *testing.T) {
	for text, want := range map[string]string{
		"repos: { pypi: { format: raw } }":                  "repos.pypi: format raw differs from the built-in repo pypi (pypi); give your own repo another name",
		"repos: { quay: { format: pypi, enabled: false } }": "repos.quay: format pypi differs from the built-in repo quay (oci); give your own repo another name",
		// An empty format is not another format: it is the ordinary
		// invalid-format error, without an empty name in the sentence.
		`repos: { pypi: { format: "" } }`: `repos.pypi: format must be "pypi", "raw", "oci", "npm", "apt", "apk", "rpm", "maven", "hf" or "tunnel", not ""`,
	} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
	for _, text := range []string{"repos: { pypi: { format: pypi } }", "repos: { ghcr: { format: oci, enabled: false } }"} {
		if _, err := loadString(t, "data: /d\n"+text+"\n", nil); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// repos: holds the names as keys. A list of names is the likely slip now
// that a bare name is how a built-in repo is listed, and it is told so in
// those words rather than in the decoder's (spec §2.1).
func TestReposMustBeAMapping(t *testing.T) {
	for _, text := range []string{"repos: [pypi, docker]", "repos:\n  - pypi\n  - docker", "repos: pypi"} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), ": repos: list each repo as a key (pypi:, docker:), not as a list") {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestEditDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"docker", "docker", 0}, {"dokcer", "docker", 2}, {"pipy", "pypi", 2},
		{"gcr", "ghcr", 1}, {"", "abc", 3}, {"k8s", "ecr-public", 10},
	} {
		if got := editDistance(c.a, c.b); got != c.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// ReposLine is the start-up line's list (spec §5.4).
func TestReposLine(t *testing.T) {
	cfg := &Config{Repos: []*Repo{{Name: "a", Builtin: true}, {Name: "b"}}}
	if got := cfg.ReposLine(); got != "a (builtin), b (own)" {
		t.Errorf("got %q", got)
	}
	if got := (&Config{}).ReposLine(); got != "none" {
		t.Errorf("no repo: %q", got)
	}
}

// The PyTorch and NVIDIA indexes (AI spec §4): one entry per PyTorch
// variant, each reaching its own host and the three hosts its pages link
// to, and NVIDIA's index, whose links are relative, its own host alone.
func TestAIPythonIndexes(t *testing.T) {
	byName := map[string]CatalogueEntry{}
	for _, e := range Catalogue() {
		byName[e.Name] = e
	}
	// Each note says which torch line the variant carries: PyTorch stops
	// building a CUDA variant a few releases on, and the note is where a
	// user reads that the entry stopped with it (checked on 2026-09-29).
	lines := map[string]string{"cpu": "every torch release", "cu126": "torch 2.6 and later", "cu130": "torch 2.9 and later", "cu132": "torch 2.12 and later"}
	for _, v := range []string{"cpu", "cu126", "cu130", "cu132"} {
		e, ok := byName["pytorch-"+v]
		if !ok {
			t.Fatalf("no pytorch-%s entry", v)
		}
		if !strings.Contains(e.Note, "; "+lines[v]+";") {
			t.Errorf("pytorch-%s: the note does not say %q: %q", v, lines[v], e.Note)
		}
		up := e.Upstreams[0]
		if e.Format != FormatPyPI || up.Preset != "download.pytorch.org-"+v || up.URL != "https://download.pytorch.org/whl/"+v+"/" {
			t.Errorf("pytorch-%s: %+v %+v", v, e, up)
		}
		want := []string{"download.pytorch.org", "download-r2.pytorch.org", "files.pythonhosted.org", "pypi.nvidia.com"}
		if got := e.EgressHosts(); !reflect.DeepEqual(got, want) {
			t.Errorf("pytorch-%s egress hosts: %v", v, got)
		}
	}
	e := byName["nvidia-pypi"]
	if e.Format != FormatPyPI || e.Upstreams[0].URL != "https://pypi.nvidia.com/" {
		t.Errorf("nvidia-pypi: %+v", e)
	}
	if got := e.EgressHosts(); !reflect.DeepEqual(got, []string{"pypi.nvidia.com"}) {
		t.Errorf("nvidia-pypi egress hosts: %v", got)
	}
}

// The GPU and AI entries are extra (defaults spec §11.2): a user adds them by
// name, and a format selection leaves them out, so that `init --formats apt`
// does not open paths to NVIDIA, AMD or PyTorch for a site that asked for
// Debian and Ubuntu. The list is pinned here, so marking an entry is a
// reviewed change.
func TestExtraEntries(t *testing.T) {
	var got []string
	for _, e := range Catalogue() {
		if e.Extra {
			got = append(got, e.Name)
		}
	}
	want := []string{"pytorch-cpu", "pytorch-cu126", "pytorch-cu130", "pytorch-cu132", "nvidia-pypi", "nvcr",
		"cuda", "nvidia-container-toolkit", "rocm", "cuda-rpm", "nvidia-container-toolkit-rpm", "rocm-rpm"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("extra entries %v, want %v", got, want)
	}
}

// extra: describes a catalogue entry, like note:; under the user's repos: it
// is an unknown key, and a listed extra entry loads without it.
func TestExtraIsNotARepoKey(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { cuda: { extra: false } }\n", nil)
	if err == nil || !strings.Contains(err.Error(), "extra") {
		t.Fatalf("got %v", err)
	}
}

// Every format keeps at least one entry a format selection takes: otherwise
// `init --formats <f>` would write a repos: with every line commented out,
// which loads as the demo set (spec §2.1).
func TestEveryFormatHasAnEntryThatIsNotExtra(t *testing.T) {
	defaults := strings.Replace(string(defaultsYAML), "catalogue:\n", "catalogue:\n  mine:\n    format: raw\n    note: x\n    extra: true\n    upstreams: [ { name: a, url: \"https://a.example/\" } ]\n", 1)
	if _, err := parseCatalogue([]byte(defaults)); err == nil || !strings.Contains(err.Error(), "catalogue: every entry of the format raw is extra") {
		t.Fatalf("got %v", err)
	}
}
