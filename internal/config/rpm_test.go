package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// rpmPresets are the thirteen rpm presets of the rpm spec §5.1, and the
// three of the AI spec §4, and their URLs.
var rpmPresets = map[string]string{
	"dl.rockylinux.org":                 "https://dl.rockylinux.org/pub/rocky/",
	"repo.almalinux.org":                "https://repo.almalinux.org/almalinux/",
	"mirror.stream.centos.org":          "https://mirror.stream.centos.org/",
	"dl.fedoraproject.org":              "https://dl.fedoraproject.org/pub/fedora/linux/",
	"dl.fedoraproject.org-epel":         "https://dl.fedoraproject.org/pub/epel/",
	"yum.oracle.com":                    "https://yum.oracle.com/repo/OracleLinux/",
	"cdn-ubi.redhat.com":                "https://cdn-ubi.redhat.com/content/public/ubi/dist/",
	"cdn.amazonlinux.com":               "https://cdn.amazonlinux.com/",
	"download.docker.com-rpm":           "https://download.docker.com/linux/",
	"packages.microsoft.com-rpm":        "https://packages.microsoft.com/",
	"download.postgresql.org":           "https://download.postgresql.org/pub/repos/yum/",
	"rpm.nodesource.com":                "https://rpm.nodesource.com/",
	"rpm.releases.hashicorp.com":        "https://rpm.releases.hashicorp.com/",
	"developer.download.nvidia.com-rpm": "https://developer.download.nvidia.com/compute/cuda/repos/",
	"nvidia.github.io-rpm":              "https://nvidia.github.io/libnvidia-container/",
	"repo.radeon.com-rpm":               "https://repo.radeon.com/",
}

// rpmRepos are the thirteen catalogue entries of the rpm spec §5.1, and the
// three of the AI spec §4, and the preset each one proxies.
var rpmRepos = map[string]string{
	"rocky":                        "dl.rockylinux.org",
	"almalinux":                    "repo.almalinux.org",
	"centos-stream":                "mirror.stream.centos.org",
	"fedora":                       "dl.fedoraproject.org",
	"epel":                         "dl.fedoraproject.org-epel",
	"oracle":                       "yum.oracle.com",
	"ubi":                          "cdn-ubi.redhat.com",
	"amazonlinux":                  "cdn.amazonlinux.com",
	"docker-ce-rpm":                "download.docker.com-rpm",
	"microsoft-rpm":                "packages.microsoft.com-rpm",
	"postgresql-rpm":               "download.postgresql.org",
	"nodesource-rpm":               "rpm.nodesource.com",
	"hashicorp":                    "rpm.releases.hashicorp.com",
	"cuda-rpm":                     "developer.download.nvidia.com-rpm",
	"nvidia-container-toolkit-rpm": "nvidia.github.io-rpm",
	"rocm-rpm":                     "repo.radeon.com-rpm",
}

// The rpm presets (rpm spec §5.1, AI spec §4), each one in an rpm repo of
// the user's own: no file_hosts (no host redirects its package downloads),
// repomd.xml revalidated every five minutes; and the default index cache.
func TestRPMPresets(t *testing.T) {
	var text strings.Builder
	text.WriteString("data: /d\nrepos:\n")
	i := 0
	for preset := range rpmPresets {
		i++
		text.WriteString("  r" + strings.Repeat("x", i) + ": { format: rpm, upstreams: [ { preset: " + preset + " } ] }\n")
	}
	cfg, err := loadString(t, text.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(rpmPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatRPM || up.Name != up.Preset || up.URL != rpmPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		if len(up.FileHosts) != 0 || len(up.Names) != 0 || up.TTL != (TTL{D: 5 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
	if cfg.RPM.IndexCache != DefaultRPMIndexCache || DefaultRPMIndexCache != 64<<20 {
		t.Errorf("rpm.index_cache = %v, want 64MiB", cfg.RPM.IndexCache)
	}
}

// The built-in rpm repos (rpm spec §5.1, AI spec §4) are catalogue entries:
// they exist only when listed under repos:, each one listed bare is an rpm
// repo on its preset, and its only egress host is the preset's.
func TestRPMBuiltinReposOnlyWhenListed(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { debian: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for repo := range rpmRepos {
		if cfg.Repo(repo) != nil {
			t.Errorf("%s exists without being listed", repo)
		}
	}
	var names []string
	for _, e := range Catalogue() {
		if e.Format != FormatRPM {
			continue
		}
		names = append(names, e.Name)
		preset := rpmRepos[e.Name]
		host := strings.Split(strings.TrimPrefix(rpmPresets[preset], "https://"), "/")[0]
		if hosts := e.EgressHosts(); !slices.Equal(hosts, []string{host}) {
			t.Errorf("%s: egress hosts %v", e.Name, hosts)
		}
		if e.Note == "" {
			t.Errorf("%s: no note", e.Name)
		}
	}
	if len(names) != len(rpmRepos) {
		t.Errorf("the catalogue has %d rpm entries, want %d: %v", len(names), len(rpmRepos), names)
	}
	for repo, preset := range rpmRepos {
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatRPM ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != preset || r.Upstreams[0].URL != rpmPresets[preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
}

// Every key an rpm repo of the user's own takes (§5.2, §5.3): a company
// repository with auth, several upstreams with a pin on a path, file_hosts,
// aliases, and the rpm block.
func TestRPMKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
rpm: { index_cache: 8MiB }
repos:
  rocky:
  acme-rpm:
    format: rpm
    aliases: ["/repository/rpm-corp"]
    upstreams:
      - name: company
        url: https://rpm.corp
        names: ["9/acme/*"]
        file_hosts: [cdn.corp]
        auth: { username: ci, password_env: RPM_PASSWORD }
      - { preset: dl.rockylinux.org, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"RPM_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RPM.IndexCache != 8<<20 {
		t.Errorf("rpm.index_cache = %v", cfg.RPM.IndexCache)
	}
	corp := cfg.Repo("acme-rpm")
	if corp == nil || corp.Format != FormatRPM || len(corp.Aliases) != 1 || len(corp.Upstreams) != 2 {
		t.Fatalf("acme-rpm: %+v", corp)
	}
	a, b := corp.Upstreams[0], corp.Upstreams[1]
	if a.URL != "https://rpm.corp/" || a.TTL != (TTL{D: 5 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		!slices.Equal(a.Names, []string{"9/acme/*"}) || !slices.Equal(a.FileHosts, []string{"cdn.corp"}) {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}
}

// config check refuses a bad rpm.index_cache with a key-named message
// (acceptance 7), and the keys an rpm repo does not take.
func TestRPMValidation(t *testing.T) {
	rpm := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: rpm\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"index_cache zero", "data: /d\nrpm: { index_cache: 0 }\n", "rpm.index_cache: must be positive"},
		{"index_cache unparsable", "data: /d\nrpm: { index_cache: lots }\n", "rpm.index_cache: invalid size"},
		{"index_cache negative", "data: /d\nrpm: { index_cache: -1MiB }\n", "rpm.index_cache: invalid size"},
		{"index_cache empty", "data: /d\nrpm: { index_cache: \"\" }\n", "rpm.index_cache: invalid size"},
		{"unknown rpm key", "data: /d\nrpm: { index: 1MiB }\n", "index"},
		{"forever on rpm", rpm(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"rpm preset on apt", "data: /d\nrepos: { tools: { format: apt, upstreams: [ { preset: dl.rockylinux.org } ] } }\n", "is for format"},
		{"apt preset on rpm", "data: /d\nrepos: { tools: { format: rpm, upstreams: [ { preset: download.docker.com } ] } }\n", "is for format"},
		{"library_prefix on rpm", rpm(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"rocky as another format", "data: /d\nrepos: { rocky: { format: apt } }\n", "differs from the built-in repo rocky (rpm)"},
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

// config show writes the rpm block always, like apk's, so that a reload of
// its own output keeps this index cache whatever a later default is; and it
// lists the rpm repos like the others.
func TestShowWritesRPM(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\n": "rpm:\n  index_cache: 64MiB\n",
		"data: /d\nrepos: {}\nrpm: { index_cache: 3MiB }\n": "rpm:\n  index_cache: 3MiB\n",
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
		if again.RPM != cfg.RPM || len(again.Repos) != len(cfg.Repos) {
			t.Errorf("rpm %+v, then %+v; %d repos, then %d", cfg.RPM, again.RPM, len(cfg.Repos), len(again.Repos))
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos: { amazonlinux: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  amazonlinux:\n    format: rpm\n", "preset: cdn.amazonlinux.com", "url: https://cdn.amazonlinux.com/", "ttl: 5m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q", w)
		}
	}
}
