package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// aptPresets are the ten apt presets of the apt spec §5.1, and the three of
// the AI spec §4, and their URLs.
var aptPresets = map[string]string{
	"deb.debian.org":           "https://deb.debian.org/debian/",
	"deb.debian.org-security":  "https://deb.debian.org/debian-security/",
	"archive.ubuntu.com":       "http://archive.ubuntu.com/ubuntu/",
	"security.ubuntu.com":      "http://security.ubuntu.com/ubuntu/",
	"ports.ubuntu.com":         "http://ports.ubuntu.com/ubuntu-ports/",
	"download.docker.com":      "https://download.docker.com/linux/",
	"packages.microsoft.com":   "https://packages.microsoft.com/",
	"apt.postgresql.org":       "https://apt.postgresql.org/pub/repos/apt/",
	"deb.nodesource.com":       "https://deb.nodesource.com/",
	"ppa.launchpadcontent.net": "https://ppa.launchpadcontent.net/",
	// NVIDIA's CUDA and container toolkit repositories are flat (AI spec
	// §4.1); AMD's ROCm keeps its archives under one host.
	"developer.download.nvidia.com": "https://developer.download.nvidia.com/compute/cuda/repos/",
	"nvidia.github.io":              "https://nvidia.github.io/libnvidia-container/",
	"repo.radeon.com":               "https://repo.radeon.com/",
}

// aptRepos are the ten built-in apt repos of the apt spec §5.1, and the
// three of the AI spec §4, and the preset each one proxies.
var aptRepos = map[string]string{
	"debian":                   "deb.debian.org",
	"debian-security":          "deb.debian.org-security",
	"ubuntu":                   "archive.ubuntu.com",
	"ubuntu-security":          "security.ubuntu.com",
	"ubuntu-ports":             "ports.ubuntu.com",
	"docker-ce":                "download.docker.com",
	"microsoft":                "packages.microsoft.com",
	"postgresql":               "apt.postgresql.org",
	"nodesource":               "deb.nodesource.com",
	"ppa":                      "ppa.launchpadcontent.net",
	"cuda":                     "developer.download.nvidia.com",
	"nvidia-container-toolkit": "nvidia.github.io",
	"rocm":                     "repo.radeon.com",
}

// The apt presets (apt spec §5.1, AI spec §4), each one in an apt repo of the
// user's own (the only repos the file lists), and the default index cache.
func TestAPTPresets(t *testing.T) {
	var text strings.Builder
	text.WriteString("data: /d\nrepos:\n")
	i := 0
	for preset := range aptPresets {
		fmt.Fprintf(&text, "  r%d: { format: apt, upstreams: [ { preset: %s } ] }\n", i, preset)
		i++
	}
	cfg, err := loadString(t, text.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(aptPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatAPT || up.Name != up.Preset || up.URL != aptPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		// No preset host redirects its package downloads (§5.1), and release
		// files are revalidated every five minutes (§5.2).
		if len(up.FileHosts) != 0 || len(up.Names) != 0 || up.TTL != (TTL{D: 5 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
	if cfg.APT.IndexCache != DefaultAPTIndexCache || DefaultAPTIndexCache != 64<<20 {
		t.Errorf("apt.index_cache = %v, want 64MiB", cfg.APT.IndexCache)
	}
}

// The built-in apt repos (apt spec §5.1, AI spec §4) are catalogue entries: they
// exist only when listed under repos: (apt spec §10, as amended by the
// defaults first-run spec §8), and each one listed bare is an apt repo on
// its preset. Neither the demo set nor repos: {} has any of them.
func TestAPTBuiltinReposOnlyWhenListed(t *testing.T) {
	for name, text := range map[string]string{
		"no repos:": "data: /d\n",
		"repos: {}": "data: /d\nrepos: {}\n",
		"npm alone": "data: /d\nrepos: { npm: }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for repo := range aptRepos {
			if cfg.Repo(repo) != nil {
				t.Errorf("%s: %s exists without being listed", name, repo)
			}
		}
	}

	notes := map[string]string{}
	for _, e := range Catalogue() {
		if e.Format == FormatAPT {
			notes[e.Name] = e.Note
		}
	}
	if len(notes) != len(aptRepos) {
		t.Errorf("the catalogue has %d apt entries, want %d: %v", len(notes), len(aptRepos), notes)
	}

	var all strings.Builder
	all.WriteString("data: /d\nrepos:\n")
	for repo, preset := range aptRepos {
		if notes[repo] == "" {
			t.Errorf("%s: not in the catalogue, or no note", repo)
		}
		fmt.Fprintf(&all, "  %s:\n", repo)
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatAPT ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != preset || r.Upstreams[0].URL != aptPresets[preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
	cfg, err := loadString(t, all.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(aptRepos) {
		t.Errorf("all listed: %s", cfg.ReposLine())
	}
}

// Every key an apt repo of the user's own takes (§5.2), the ones it refuses,
// and the apt block.
func TestAPTKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
apt: { index_cache: 8MiB }
repos:
  corp:
    format: apt
    aliases: ["/repository/apt-corp"]
    upstreams:
      - name: company
        url: https://apt.corp/ubuntu
        auth: { username: ci, password_env: APT_PASSWORD }
        file_hosts: [cdn.corp]
      - { preset: archive.ubuntu.com, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"APT_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APT.IndexCache != 8<<20 {
		t.Errorf("apt.index_cache = %v", cfg.APT.IndexCache)
	}
	corp := cfg.Repo("corp")
	if corp == nil || corp.Format != FormatAPT || len(corp.Aliases) != 1 || len(corp.Upstreams) != 2 {
		t.Fatalf("corp: %+v", corp)
	}
	a, b := corp.Upstreams[0], corp.Upstreams[1]
	if a.URL != "https://apt.corp/ubuntu/" || a.TTL != (TTL{D: 5 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		len(a.FileHosts) != 1 || a.FileHosts[0] != "cdn.corp" {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}

	// A number of bytes is a size too.
	cfg, err = loadString(t, "data: /d\napt: { index_cache: 1048576 }\n", nil)
	if err != nil || cfg.APT.IndexCache != 1<<20 {
		t.Fatalf("%v, %v", cfg, err)
	}
}

func TestAPTValidation(t *testing.T) {
	apt := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: apt\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"index_cache zero", "data: /d\napt: { index_cache: 0 }\n", "apt.index_cache: must be positive"},
		{"index_cache unparsable", "data: /d\napt: { index_cache: lots }\n", "apt.index_cache: invalid size"},
		{"index_cache negative", "data: /d\napt: { index_cache: -1MiB }\n", "apt.index_cache: invalid size"},
		{"index_cache empty", "data: /d\napt: { index_cache: \"\" }\n", "apt.index_cache: invalid size"},
		{"unknown apt key", "data: /d\napt: { index: 1MiB }\n", "index"},
		// §5.3 as amended: one repo per archive, no pins.
		{"names on apt", apt(`{ name: a, url: "https://x/", names: ["acme-*"] }`), "repos.corp.upstreams[0].names: apt repos take no names; give a private archive a repo of its own"},
		{"names on a preset", apt(`{ preset: archive.ubuntu.com, names: [noble] }`), "repos.corp.upstreams[0].names: apt repos take no names"},
		{"forever on apt", apt(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"apt preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: deb.debian.org } ] } }\n", "is for format"},
		{"library_prefix on apt", apt(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"listen on apt", "data: /d\nrepos: { corp: { format: apt, listen: \":8082\", upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.corp.listen: only an oci repo"},
		{"file_hosts on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", file_hosts: [y] } ] } }\n", "file_hosts only applies to pypi, npm, apt, apk, rpm and maven repos"},
		{"unknown format", "data: /d\nrepos: { tools: { format: ivy, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm", "apt", "apk", "rpm", "maven", "hf" or "tunnel", not "ivy"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// config show writes the apt block always, like oci and admin_ui, so that a
// reload of its own output keeps this index cache whatever a later default
// is; and it lists the apt repos like the others.
func TestShowWritesAPT(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\n": "apt:\n  index_cache: 64MiB\n",
		"data: /d\nrepos: {}\napt: { index_cache: 3MiB }\n": "apt:\n  index_cache: 3MiB\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := show(t, cfg)
		if !strings.Contains(out, want) {
			t.Fatalf("Show does not write %q:\n%s", want, out)
		}
		again, err := loadString(t, out, nil)
		if err != nil {
			t.Fatal(err)
		}
		if again.APT != cfg.APT || len(again.Repos) != len(cfg.Repos) {
			t.Errorf("apt %+v, then %+v; %d repos, then %d", cfg.APT, again.APT, len(cfg.Repos), len(again.Repos))
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos: { ubuntu: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  ubuntu:\n    format: apt\n", "preset: archive.ubuntu.com", "url: http://archive.ubuntu.com/ubuntu/", "ttl: 5m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q", w)
		}
	}
}
