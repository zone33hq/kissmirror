package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// apkPresets are the three apk presets of the apk spec §5.1 and their URLs.
var apkPresets = map[string]string{
	"dl-cdn.alpinelinux.org": "https://dl-cdn.alpinelinux.org/alpine/",
	"packages.wolfi.dev":     "https://packages.wolfi.dev/os/",
	"apk.cgr.dev":            "https://apk.cgr.dev/chainguard/",
}

// apkFileHosts are where each apk preset's package downloads are redirected
// to: apk.cgr.dev answers them with a 303 to Cloudflare R2 (apk spec §5.1).
var apkFileHosts = map[string][]string{
	"apk.cgr.dev": {"9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com"},
}

// apkRepos are the three built-in apk repos of the apk spec §5.1, the preset
// each one proxies, and its note.
var apkRepos = map[string]struct{ preset, note string }{
	"alpine":     {"dl-cdn.alpinelinux.org", "Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)"},
	"wolfi":      {"packages.wolfi.dev", "Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi"},
	"chainguard": {"apk.cgr.dev", "Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard"},
}

// The three apk presets of the apk spec §5.1, each one in an apk repo of the
// user's own, and the default index cache.
func TestAPKPresets(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  a: { format: apk, upstreams: [ { preset: dl-cdn.alpinelinux.org } ] }
  w: { format: apk, upstreams: [ { preset: packages.wolfi.dev } ] }
  c: { format: apk, upstreams: [ { preset: apk.cgr.dev } ] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(apkPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatAPK || up.Name != up.Preset || up.URL != apkPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		// Only apk.cgr.dev redirects its package downloads (§5.1), and
		// indexes are revalidated every five minutes (§5.2).
		if !slices.Equal(up.FileHosts, apkFileHosts[up.Preset]) || len(up.Names) != 0 || up.TTL != (TTL{D: 5 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
	if cfg.APK.IndexCache != DefaultAPKIndexCache || DefaultAPKIndexCache != 64<<20 {
		t.Errorf("apk.index_cache = %v, want 64MiB", cfg.APK.IndexCache)
	}
}

// The three built-in apk repos (apk spec §5.1) are catalogue entries: they
// exist only when listed under repos:, and each one listed bare is an apk
// repo on its preset.
func TestAPKBuiltinReposOnlyWhenListed(t *testing.T) {
	for name, text := range map[string]string{
		"no repos:":    "data: /d\n",
		"repos: {}":    "data: /d\nrepos: {}\n",
		"debian alone": "data: /d\nrepos: { debian: }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for repo := range apkRepos {
			if cfg.Repo(repo) != nil {
				t.Errorf("%s: %s exists without being listed", name, repo)
			}
		}
	}
	notes := map[string]string{}
	for _, e := range Catalogue() {
		if e.Format == FormatAPK {
			notes[e.Name] = e.Note
			preset := apkRepos[e.Name].preset
			want := append([]string{strings.Split(strings.TrimPrefix(apkPresets[preset], "https://"), "/")[0]}, apkFileHosts[preset]...)
			if hosts := e.EgressHosts(); !slices.Equal(hosts, want) {
				t.Errorf("%s: egress hosts %v", e.Name, hosts)
			}
		}
	}
	if len(notes) != len(apkRepos) {
		t.Errorf("the catalogue has %d apk entries, want %d: %v", len(notes), len(apkRepos), notes)
	}
	for repo, want := range apkRepos {
		if notes[repo] != want.note {
			t.Errorf("%s: note %q, want %q", repo, notes[repo], want.note)
		}
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatAPK ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != want.preset || r.Upstreams[0].URL != apkPresets[want.preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos:\n  alpine:\n  wolfi:\n  chainguard:\n", nil)
	if err != nil || len(cfg.Repos) != 3 {
		t.Fatalf("all three listed: %v, %v", cfg, err)
	}
}

// Every key an apk repo of the user's own takes (§5.2, §5.3): a company
// repository with auth, several upstreams with pins on paths, and the apk
// block.
func TestAPKKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
apk: { index_cache: 8MiB }
repos:
  alpine:
  acme-apk:
    format: apk
    aliases: ["/repository/apk-corp"]
    upstreams:
      - name: company
        url: https://apk.corp
        names: ["v3.24/acme/*"]
        auth: { username: ci, password_env: APK_PASSWORD }
      - { preset: dl-cdn.alpinelinux.org, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"APK_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APK.IndexCache != 8<<20 {
		t.Errorf("apk.index_cache = %v", cfg.APK.IndexCache)
	}
	corp := cfg.Repo("acme-apk")
	if corp == nil || corp.Format != FormatAPK || len(corp.Aliases) != 1 || len(corp.Upstreams) != 2 {
		t.Fatalf("acme-apk: %+v", corp)
	}
	a, b := corp.Upstreams[0], corp.Upstreams[1]
	if a.URL != "https://apk.corp/" || a.TTL != (TTL{D: 5 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		len(a.Names) != 1 || a.Names[0] != "v3.24/acme/*" {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}
	// file_hosts: a company repository may send its package files from
	// another host, as apk.cgr.dev does (§5.1).
	cfg, err = loadString(t, "data: /d\nrepos: { corp: { format: apk, upstreams: [ { name: a, url: \"https://x/\", file_hosts: [y] } ] } }\n", nil)
	if err != nil || !slices.Equal(cfg.Repo("corp").Upstreams[0].FileHosts, []string{"y"}) {
		t.Fatalf("file_hosts on apk: %v, %v", cfg, err)
	}
	cfg, err = loadString(t, "data: /d\napk: { index_cache: 1048576 }\n", nil)
	if err != nil || cfg.APK.IndexCache != 1<<20 {
		t.Fatalf("%v, %v", cfg, err)
	}
}

// config check refuses a bad apk.index_cache with a key-named message
// (acceptance 7), and the keys an apk repo does not take.
func TestAPKValidation(t *testing.T) {
	apk := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: apk\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"index_cache zero", "data: /d\napk: { index_cache: 0 }\n", "apk.index_cache: must be positive"},
		{"index_cache unparsable", "data: /d\napk: { index_cache: lots }\n", "apk.index_cache: invalid size"},
		{"index_cache negative", "data: /d\napk: { index_cache: -1MiB }\n", "apk.index_cache: invalid size"},
		{"index_cache empty", "data: /d\napk: { index_cache: \"\" }\n", "apk.index_cache: invalid size"},
		{"unknown apk key", "data: /d\napk: { index: 1MiB }\n", "index"},
		{"forever on apk", apk(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"apk preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: packages.wolfi.dev } ] } }\n", "is for format"},
		{"apk preset on apt", "data: /d\nrepos: { tools: { format: apt, upstreams: [ { preset: dl-cdn.alpinelinux.org } ] } }\n", "is for format"},
		{"library_prefix on apk", apk(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"alpine as another format", "data: /d\nrepos: { alpine: { format: apt } }\n", "differs from the built-in repo alpine (apk)"},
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

// config show writes the apk block always, like apt's, so that a reload of
// its own output keeps this index cache whatever a later default is; and it
// lists the apk repos like the others.
func TestShowWritesAPK(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\n": "apk:\n  index_cache: 64MiB\n",
		"data: /d\nrepos: {}\napk: { index_cache: 3MiB }\n": "apk:\n  index_cache: 3MiB\n",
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
		if again.APK != cfg.APK || len(again.Repos) != len(cfg.Repos) {
			t.Errorf("apk %+v, then %+v; %d repos, then %d", cfg.APK, again.APK, len(cfg.Repos), len(again.Repos))
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos: { wolfi: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  wolfi:\n    format: apk\n", "preset: packages.wolfi.dev", "url: https://packages.wolfi.dev/os/", "ttl: 5m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q", w)
		}
	}
}
