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
		"nothing":  "data: /d\nbuiltin_repos: false\n",
		"disabled": "data: /d\nrepos: { pypi: { enabled: false }, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", ttl: forever } ] } }\n",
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
			if len(again.Repos) != len(cfg.Repos) {
				t.Fatalf("repos: %d, then %d", len(cfg.Repos), len(again.Repos))
			}
		})
	}
}

func TestShowNeverPrintsSecrets(t *testing.T) {
	cfg, err := loadString(t, companyFile+"egress: { proxy: \"http://user:hunter2@proxy.corp:3128\" }\n",
		map[string]string{"NEXUS_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, secret := range []string{"s3cret", "hunter2"} {
		if strings.Contains(out, secret) {
			t.Fatalf("Show printed the secret %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"password_env: NEXUS_PASSWORD", "builtin_repos: false", "proxy.corp:3128", "preset: pypi.org", "max_size: 500GiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("Show output lacks %q:\n%s", want, out)
		}
	}
}
