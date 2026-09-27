package config

import (
	"bytes"
	"strings"
	"testing"
)

func show(t *testing.T, cfg *Config) string {
	t.Helper()
	var b bytes.Buffer
	if err := cfg.Show(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestShowRoundTrips(t *testing.T) {
	env := map[string]string{"NEXUS_PASSWORD": "s3cret", "PROXY": "x"}
	texts := map[string]string{
		"company":  companyFile,
		"defaults": "data: /d\n",
		"nothing":  "data: /d\nrepos: {}\n",
		"disabled": "data: /d\nrepos: { pypi: { enabled: false }, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", ttl: forever } ] } }\n",
		// A built-in repo overridden, one taken as it is, and one of the
		// user's own: each is restated in full, and keeps its kind.
		"override": "data: /d\noci: { default_repo: ghcr }\nrepos: { ghcr: { upstreams: [ { preset: ghcr.io, ttl: 5m, blob_hosts: [] } ] }, quay: , " +
			"tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n",
		// A hosted repo beside a proxy one (hosted spec §4).
		"hosted": "data: /d\nrepos: { pypi: , tools: { type: hosted, format: raw, overwrite: true, retention: [ { match: 'rc/.*', keep_last: 3 } ] } }\n",
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadString(t, text, env)
			if err != nil {
				t.Fatal(err)
			}
			first := show(t, cfg)
			again, err := loadString(t, first, env)
			if err != nil {
				t.Fatalf("the output of Show does not load: %v\n%s", err, first)
			}
			if second := show(t, again); second != first {
				t.Fatalf("Show is not stable:\n%s\n---\n%s", first, second)
			}
			if got, want := again.ReposLine(), cfg.ReposLine(); got != want {
				t.Fatalf("repos: %s, then %s", want, got)
			}
		})
	}
}

// An explicit empty file_hosts narrows a preset. Show must write it, or a
// reload of its own output would widen the upstream back to the preset's
// hosts.
func TestExplicitEmptyFileHostsSurvivesShow(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, file_hosts: [] } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := cfg.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("file_hosts: %v", hosts)
	}
	out := show(t, cfg)
	if !strings.Contains(out, "file_hosts: []") {
		t.Fatalf("Show dropped the empty file_hosts:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := again.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("the preset's hosts came back after a reload: %v", hosts)
	}
}

func TestShowNeverPrintsSecrets(t *testing.T) {
	env := map[string]string{"NEXUS_PASSWORD": "s3cret", "PROXY_PASSWORD": "hunter2"}
	cfg, err := loadString(t, companyFile+
		"egress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { username: svc, password_env: PROXY_PASSWORD } }\n", env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Egress.ProxyAuth == nil || cfg.Egress.ProxyAuth.Password() != "hunter2" {
		t.Fatalf("proxy_auth: %v", cfg.Egress.ProxyAuth)
	}
	out := show(t, cfg)
	// The proxy credentials load back from the output, like every other secret.
	again, err := loadString(t, out, env)
	if err != nil || again.Egress.ProxyAuth == nil || again.Egress.ProxyAuth.Password() != "hunter2" {
		t.Fatalf("proxy_auth did not survive Show: %v, %v", again, err)
	}
	// The key is gone (defaults first-run spec §2.5): writing it would make
	// the output fail to load.
	if strings.Contains(out, "builtin_repos") {
		t.Errorf("Show wrote builtin_repos:\n%s", out)
	}
	for _, secret := range []string{"s3cret", "hunter2"} {
		if strings.Contains(out, secret) {
			t.Fatalf("Show printed the secret %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"password_env: NEXUS_PASSWORD", "password_env: PROXY_PASSWORD", "username: svc", "proxy.corp:3128", "preset: pypi.org", "max_size: 500GiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("Show output lacks %q:\n%s", want, out)
		}
	}
}
