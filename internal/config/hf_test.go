package config

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The huggingface.co preset of the AI spec §8.1: the Hub itself, documents
// revalidated every ten minutes, and no file_hosts, since every request of
// the format starts on the Hub's own host (survey U14).
func TestHFPreset(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos:\n  models: { format: hf, upstreams: [ { preset: huggingface.co } ] }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("models")
	if r == nil || r.Format != FormatHF || r.Builtin || len(r.Upstreams) != 1 {
		t.Fatalf("%+v", r)
	}
	up := r.Upstreams[0]
	if up.Name != "huggingface.co" || up.URL != "https://huggingface.co/" || up.TTL != (TTL{D: 10 * time.Minute}) ||
		len(up.FileHosts) != 0 || up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
		t.Errorf("upstream: %+v", up)
	}
	// A hand-written hf repo without the key refuses the default classes
	// (AI spec §8.2); gated and allow are empty.
	if !slices.Equal(r.Refuse, []string{HFClassPickle, HFClassRemoteCode}) || r.Gated != nil || r.Allow != nil {
		t.Errorf("policy: gated %v, refuse %v, allow %v", r.Gated, r.Refuse, r.Allow)
	}
	// An hf upstream of the user's own takes the format's default ttl.
	cfg, err = loadString(t, "data: /d\nrepos:\n  models: { format: hf, upstreams: [ { name: hub, url: \"https://hub.corp\" } ] }\n", nil)
	if err != nil || cfg.Repo("models").Upstreams[0].TTL != (TTL{D: 10 * time.Minute}) {
		t.Fatalf("%v, %+v", err, cfg)
	}
}

// The huggingface catalogue entry exists only when listed, and is not in
// the repos of an instance with no file (AI spec §8.1).
func TestHFBuiltinRepoOnlyWhenListed(t *testing.T) {
	cfg, err := loadString(t, "data: /d\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("huggingface") != nil {
		t.Error("huggingface is not a demo repo")
	}
	var found bool
	for _, e := range Catalogue() {
		if e.Name != "huggingface" {
			continue
		}
		found = true
		if e.Format != FormatHF || e.Note != "Hugging Face Hub models and datasets" {
			t.Errorf("entry: %+v", e)
		}
		if hosts := e.EgressHosts(); !reflect.DeepEqual(hosts, []string{"huggingface.co"}) {
			t.Errorf("egress hosts %v", hosts)
		}
	}
	if !found {
		t.Fatal("no huggingface entry")
	}
	cfg, err = loadString(t, "data: /d\nrepos:\n  huggingface:\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("huggingface")
	if r == nil || !r.Builtin || r.Format != FormatHF || r.Upstreams[0].Preset != "huggingface.co" ||
		!slices.Equal(r.Refuse, []string{HFClassPickle, HFClassRemoteCode}) {
		t.Errorf("listed bare: %+v", r)
	}
}

// Every key of an hf repo (AI spec §8.1): the user's file of the spec, with
// the upstream token, gated globs (a dataset's included), the classes
// refused, an allow entry and the repo-level deny list.
func TestHFKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  huggingface:
    aliases: [/hf]
    upstreams:
      - preset: huggingface.co
        auth: { token_env: HF_UPSTREAM_TOKEN }
    gated:
      - meta-llama/Llama-3.1-8B
      - google/gemma-3-*
      - datasets/some-org/some-set
    refuse: [pickle, keras, remote_code]
    allow:
      - { repo: some-org/legacy-model, classes: [pickle], reason: "SEC-1234, reviewed 2026-09" }
      - { repo: "datasets/some-org/*", classes: [remote_code, pickle], reason: loading scripts reviewed }
    deny: [some-org/*]
`, map[string]string{"HF_UPSTREAM_TOKEN": "hf_x"})
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("huggingface")
	if r == nil || !slices.Equal(r.Gated, []string{"meta-llama/Llama-3.1-8B", "google/gemma-3-*", "datasets/some-org/some-set"}) ||
		!slices.Equal(r.Refuse, []string{HFClassPickle, HFClassKeras, HFClassRemoteCode}) || !slices.Equal(r.Deny, []string{"some-org/*"}) ||
		r.Upstreams[0].Auth == nil || !slices.Equal(r.Aliases, []string{"/hf"}) {
		t.Fatalf("%+v", r)
	}
	want := []HFAllow{
		{Repo: "some-org/legacy-model", Classes: []string{HFClassPickle}, Reason: "SEC-1234, reviewed 2026-09"},
		{Repo: "datasets/some-org/*", Classes: []string{HFClassRemoteCode, HFClassPickle}, Reason: "loading scripts reviewed"},
	}
	if !reflect.DeepEqual(r.Allow, want) {
		t.Errorf("allow: %+v", r.Allow)
	}
}

// refuse: [] turns the policy off, and stays off: it is not the absence of
// the key (AI spec §8.2).
func TestHFRefuseEmptyIsOff(t *testing.T) {
	for _, text := range []string{
		"data: /d\nrepos:\n  models: { format: hf, refuse: [], upstreams: [ { preset: huggingface.co } ] }\n",
		"data: /d\nrepos:\n  huggingface: { refuse: [] }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		r := cfg.Repos[0]
		if r.Refuse == nil || len(r.Refuse) != 0 {
			t.Errorf("%s: refuse %#v, want an empty list that is not nil", text, r.Refuse)
		}
	}
}

// The three keys are an hf repo's alone, and each refusal names its key; the
// classes, the patterns and the reasons are checked.
func TestHFValidation(t *testing.T) {
	hf := func(keys string) string {
		return "data: /d\nrepos:\n  models:\n    format: hf\n    upstreams: [ { preset: huggingface.co } ]\n" + keys
	}
	cases := []struct{ name, yaml, want string }{
		{"gated on pypi", "data: /d\nrepos: { tools: { format: pypi, gated: [a/b], upstreams: [ { preset: pypi.org } ] } }\n", "repos.tools.gated: only an hf repo has gated"},
		{"refuse on raw", "data: /d\nrepos: { tools: { format: raw, refuse: [], upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.tools.refuse: only an hf repo has refuse"},
		{"allow on a hosted repo", "data: /d\nrepos: { tools: { type: hosted, format: raw, allow: [ { repo: a/b, classes: [pickle], reason: r } ] } }\n", "repos.tools.allow: only an hf repo has allow"},
		{"hosted hf", "data: /d\nrepos: { models: { type: hosted, format: hf } }\n", "repos.models.type: hosted repos are raw, pypi, npm or oci"},
		{"unknown class", hf("    refuse: [pickle, safetensors]\n"), `repos.models.refuse: unknown class "safetensors"`},
		{"a class twice", hf("    refuse: [pickle, pickle]\n"), `repos.models.refuse: "pickle" is listed twice`},
		{"an empty gated pattern", hf("    gated: [\"\"]\n"), "repos.models.gated: empty pattern"},
		{"a gated space", hf("    gated: [spaces/org/app]\n"), `repos.models.gated: "spaces/org/app" is not a repo id`},
		{"a gated path", hf("    gated: [org/name/file]\n"), `repos.models.gated: "org/name/file" is not a repo id`},
		{"a gated leading slash", hf("    gated: [/org/name]\n"), `repos.models.gated: "/org/name" is not a repo id`},
		{"a gated space in the name", hf("    gated: [\"org/a b\"]\n"), `repos.models.gated: "org/a b" is not a repo id`},
		{"allow without a reason", hf("    allow: [ { repo: a/b, classes: [pickle] } ]\n"), "repos.models.allow[0].reason: required"},
		{"allow with a blank reason", hf("    allow: [ { repo: a/b, classes: [pickle], reason: \"  \" } ]\n"), "repos.models.allow[0].reason: required"},
		{"allow without classes", hf("    allow: [ { repo: a/b, reason: r } ]\n"), "repos.models.allow[0].classes: at least one class is required"},
		{"allow of an unknown class", hf("    allow: [ { repo: a/b, classes: [gguf], reason: r } ]\n"), `repos.models.allow[0].classes: unknown class "gguf"`},
		{"allow without a repo", hf("    allow: [ { classes: [pickle], reason: r } ]\n"), "repos.models.allow[0].repo: empty pattern"},
		{"allow of a path", hf("    allow: [ { repo: datasets/a/b/c, classes: [pickle], reason: r } ]\n"), `repos.models.allow[0].repo: "datasets/a/b/c" is not a repo id`},
		{"an unknown allow key", hf("    allow: [ { repo: a/b, classes: [pickle], reason: r, until: 2027 } ]\n"), "until"},
		{"file_hosts on hf", "data: /d\nrepos: { models: { format: hf, upstreams: [ { preset: huggingface.co, file_hosts: [us.aws.cdn.hf.co] } ] } }\n", "file_hosts only applies to"},
		{"forever on hf", "data: /d\nrepos: { models: { format: hf, upstreams: [ { preset: huggingface.co, ttl: forever } ] } }\n", `"forever" is only allowed for raw`},
		{"hf preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: huggingface.co } ] } }\n", "is for format"},
		{"huggingface as another format", "data: /d\nrepos: { huggingface: { format: raw } }\n", "differs from the built-in repo huggingface (hf)"},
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
	// Legacy ids, datasets, and globs of either are repo ids.
	for _, ok := range []string{"gpt2", "*", "org/*", "datasets/squad", "datasets/*", "datasets/org/*-v2", "Org.Name/model_1-x"} {
		if _, err := loadString(t, hf("    gated: [\""+ok+"\"]\n"), nil); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}

// config show writes refuse on every hf repo, [] included, so that a reload
// of its output keeps the policy off; no other repo carries the key.
func TestShowWritesHF(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  pypi:
  huggingface:
    gated: [meta-llama/*]
    allow: [ { repo: a/b, classes: [pickle], reason: reviewed } ]
  open: { format: hf, refuse: [], upstreams: [ { preset: huggingface.co } ] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{
		"  huggingface:\n    format: hf\n", "preset: huggingface.co", "url: https://huggingface.co/", "ttl: 10m0s",
		"    gated:\n      - meta-llama/*\n    refuse:\n      - pickle\n      - remote_code\n    allow:\n      - repo: a/b\n        classes:\n          - pickle\n        reason: reviewed\n",
		"  open:\n    format: hf\n", "    refuse: []\n",
	} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q:\n%s", w, out)
		}
	}
	if n := strings.Count(out, "refuse:"); n != 2 {
		t.Errorf("refuse is written %d times, want once per hf repo:\n%s", n, out)
	}
	if strings.Count(out, "gated:") != 1 || strings.Count(out, "allow:") != 1 {
		t.Errorf("gated and allow are written only where set:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if a, b := again.Repo("huggingface"), cfg.Repo("huggingface"); a == nil || !reflect.DeepEqual(a.Gated, b.Gated) ||
		!reflect.DeepEqual(a.Refuse, b.Refuse) || !reflect.DeepEqual(a.Allow, b.Allow) {
		t.Errorf("reloaded: %+v", a)
	}
	if r := again.Repo("open"); r == nil || r.Refuse == nil || len(r.Refuse) != 0 {
		t.Errorf("refuse: [] must survive a reload: %+v", r)
	}
}
