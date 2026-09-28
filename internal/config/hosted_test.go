package config

import (
	"reflect"
	"strings"
	"testing"
)

// A hosted raw repo with nothing but its type and format gets the defaults of
// hosted spec §4: max_upload 10 GiB, the safety valve at one half, no
// upstreams, and unused_days zero whatever cleanup.unused_days says, so that
// cleanup rule 1 never evicts what was published.
func TestHostedRawRepoDefaults(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ncleanup: { unused_days: 30 }\nrepos: { tools: { type: hosted, format: raw } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &Repo{Name: "tools", Type: TypeHosted, Format: FormatRaw, MaxUpload: 10 << 30, RetentionMaxFraction: 0.5}
	got := cfg.Repo("tools")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tools:\n got %+v\nwant %+v", got, want)
	}
	if !got.Hosted() || got.UnusedDays != 0 || len(got.Upstreams) != 0 || got.Builtin {
		t.Fatalf("tools: hosted %v, unused_days %d, upstreams %d, builtin %v", got.Hosted(), got.UnusedDays, len(got.Upstreams), got.Builtin)
	}
}

// Every field of a hosted raw repo, as the file writes it.
func TestHostedRawRepoFields(t *testing.T) {
	text := `data: /d
repos:
  tools:
    type: hosted
    format: raw
    read_only: true
    max_upload: 512MiB
    overwrite: true
    aliases: [/repository/tools]
    retention_max_fraction: 0.25
    retention:
      - match: 'releases/.*'
        keep_days: 730
      - match: 'rc/.*'
        keep_last: 10
      - keep_days: 15
        keep_if_used_days: 7
`
	cfg, err := loadString(t, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("tools")
	if !r.ReadOnly || r.MaxUpload != 512<<20 || !r.Overwrite || r.RetentionMaxFraction != 0.25 ||
		!reflect.DeepEqual(r.Aliases, []string{"/repository/tools"}) {
		t.Fatalf("tools: %+v", r)
	}
	if len(r.Retention) != 3 {
		t.Fatalf("retention: %+v", r.Retention)
	}
	first, second, third := r.Retention[0], r.Retention[1], r.Retention[2]
	if first.Match.Source != "releases/.*" || first.KeepDays != 730 || second.KeepLast != 10 ||
		third.Match != nil || third.KeepDays != 15 || third.KeepIfUsedDays != 7 {
		t.Fatalf("retention: %+v %+v %+v", first, second, third)
	}
	// Anchored on the whole string (hosted spec §4).
	for s, want := range map[string]bool{"releases/v1.tgz": true, "old/releases/v1.tgz": false, "releases": false} {
		if got := first.Match.MatchString(s); got != want {
			t.Errorf("match %q: %v, want %v", s, got, want)
		}
	}
}

// A hosted pypi repo is accepted since Plan Q (ruling Q15), with the
// defaults of hosted spec §4: max_upload 1 GiB, the safety valve at one half.
func TestHostedPyPIRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { libs: { type: hosted, format: pypi } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &Repo{Name: "libs", Type: TypeHosted, Format: FormatPyPI, MaxUpload: 1 << 30, RetentionMaxFraction: 0.5}
	if got := cfg.Repo("libs"); !reflect.DeepEqual(got, want) {
		t.Fatalf("libs:\n got %+v\nwant %+v", got, want)
	}
	text := `data: /d
repos:
  libs:
    type: hosted
    format: pypi
    read_only: true
    max_upload: 100MiB
    overwrite: false
    retention:
      - match: '.*(a|b|rc|\.dev)\d+'
        keep_last: 5
      - keep_days: 730
`
	cfg, err = loadString(t, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("libs")
	if !r.ReadOnly || r.MaxUpload != 100<<20 || r.Overwrite || len(r.Retention) != 2 ||
		!r.Retention[0].Match.MatchString("1.0rc1") || r.Retention[0].Match.MatchString("1.0") {
		t.Fatalf("libs: %+v", r)
	}
}

// A hosted npm repo is accepted since Plan R (ruling R19), with the defaults
// of hosted spec §4: max_upload 256 MiB, the safety valve at one half. The
// npm upstream's keys (services, file_hosts) have no place on it: a hosted
// repo has no upstreams at all.
func TestHostedNPMRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { js: { type: hosted, format: npm } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &Repo{Name: "js", Type: TypeHosted, Format: FormatNPM, MaxUpload: 256 << 20, RetentionMaxFraction: 0.5}
	if got := cfg.Repo("js"); !reflect.DeepEqual(got, want) {
		t.Fatalf("js:\n got %+v\nwant %+v", got, want)
	}
	text := `data: /d
repos:
  js:
    type: hosted
    format: npm
    max_upload: 10MiB
    retention:
      - match: '.*-(alpha|beta|rc)\..*'
        keep_last: 3
`
	cfg, err = loadString(t, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("js")
	if r.MaxUpload != 10<<20 || len(r.Retention) != 1 || !r.Retention[0].Match.MatchString("2.0.0-rc.1") || r.Retention[0].Match.MatchString("2.0.0") {
		t.Fatalf("js: %+v", r)
	}
	for yaml, want := range map[string]string{
		"data: /d\nrepos: { js: { type: hosted, format: npm, upstreams: [ { name: a, url: \"https://x/\", services: true } ] } }\n": "repos.js.upstreams: a hosted repo has no upstreams",
		"data: /d\nrepos: { js: { type: hosted, format: npm, overwrite: true } }\n":                                                 "repos.js.overwrite: only a raw repo can allow overwriting",
		"data: /d\nrepos: { js: { type: hosted, format: npm, immutable_tags: true } }\n":                                            "repos.js.immutable_tags: only an oci repo has tags",
	} {
		if _, err := loadString(t, yaml, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", yaml, err, want)
		}
	}
}

// A hosted oci repo is accepted now that its plan has landed (Plan S): with
// the defaults of hosted spec §4, and as oci.default_repo (Plan S ruling
// S22), which an oci repo needs as a proxy one does.
func TestHostedOCIRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\noci: { default_repo: apps }\nrepos: { apps: { type: hosted, format: oci } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := &Repo{Name: "apps", Type: TypeHosted, Format: FormatOCI, MaxUpload: 10 << 30, RetentionMaxFraction: 0.5}
	if got := cfg.Repo("apps"); !reflect.DeepEqual(got, want) {
		t.Fatalf("apps:\n got %+v\nwant %+v", got, want)
	}
	if cfg.OCI.DefaultRepo != "apps" {
		t.Fatalf("default_repo %q", cfg.OCI.DefaultRepo)
	}
	text := `data: /d
oci: { default_repo: apps }
repos:
  apps:
    type: hosted
    format: oci
    immutable_tags: 'v\d+\.\d+\.\d+'
    retention:
      - untagged_days: 1
      - keep_days: 14
        keep_if_used_days: 7
  cache:
    type: hosted
    format: oci
    listen: ":5001"
`
	cfg, err = loadString(t, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("apps")
	if !r.ImmutableTags.MatchString("v1.2.3") || r.ImmutableTags.MatchString("latest") || len(r.Retention) != 2 || r.Retention[0].UntaggedDays != 1 {
		t.Fatalf("apps: %+v", r)
	}
	if c := cfg.Repo("cache"); c == nil || c.Listen != ":5001" || !c.Hosted() {
		t.Fatalf("cache: %+v", c)
	}
}

// Each refusal of Plan P ruling R2 has its own message, which names the key.
func TestHostedRefusals(t *testing.T) {
	hosted := func(fields string) string {
		return "data: /d\nrepos:\n  tools:\n    type: hosted\n    format: raw\n" + fields
	}
	proxy := func(fields string) string {
		return "data: /d\nrepos:\n  tools:\n    format: raw\n    upstreams: [ { name: a, url: \"https://x/\" } ]\n" + fields
	}
	cases := []struct{ name, yaml, want string }{
		{"upstreams", hosted("    upstreams: [ { name: a, url: \"https://x/\" } ]\n"), "repos.tools.upstreams: a hosted repo has no upstreams"},
		{"empty upstreams", hosted("    upstreams: []\n"), "repos.tools.upstreams: a hosted repo has no upstreams"},
		{"unused_days", hosted("    unused_days: 30\n"), "repos.tools.unused_days: a hosted repo is never cleaned up by age"},
		{"unused_days zero", hosted("    unused_days: 0\n"), "repos.tools.unused_days: a hosted repo is never cleaned up by age"},
		{"deny", hosted("    deny: [\"*.exe\"]\n"), "repos.tools.deny: a hosted repo has no deny list"},
		{"listen", hosted("    listen: \":5001\"\n"), "repos.tools.listen: only an oci repo can have a listener of its own"},
		{"overwrite on pypi", "data: /d\nrepos: { libs: { type: hosted, format: pypi, overwrite: true } }\n", "repos.libs.overwrite: only a raw repo can allow overwriting"},
		{"untagged_days on pypi", "data: /d\nrepos: { libs: { type: hosted, format: pypi, retention: [ { untagged_days: 1 } ] } }\n", "repos.libs.retention[0].untagged_days: only an oci repo has untagged manifests"},
		{"immutable_tags on raw", hosted("    immutable_tags: true\n"), "repos.tools.immutable_tags: only an oci repo has tags"},
		{"max_upload zero", hosted("    max_upload: 0\n"), "repos.tools.max_upload: must be more than zero"},
		{"max_upload bad", hosted("    max_upload: lots\n"), "invalid size"},
		{"fraction zero", hosted("    retention_max_fraction: 0\n"), "repos.tools.retention_max_fraction: must be more than 0 and at most 1"},
		{"fraction above one", hosted("    retention_max_fraction: 1.5\n"), "repos.tools.retention_max_fraction: must be more than 0 and at most 1"},
		{"fraction negative", hosted("    retention_max_fraction: -0.1\n"), "repos.tools.retention_max_fraction: must be more than 0 and at most 1"},
		{"fraction nan", hosted("    retention_max_fraction: .nan\n"), "repos.tools.retention_max_fraction: must be more than 0 and at most 1"},
		{"keep_days negative", hosted("    retention: [ { keep_days: -1 } ]\n"), "repos.tools.retention[0].keep_days: must not be negative"},
		{"keep_last negative", hosted("    retention: [ { keep_last: -1 } ]\n"), "repos.tools.retention[0].keep_last: must not be negative"},
		{"keep_if_used_days negative", hosted("    retention: [ { keep_if_used_days: -1 } ]\n"), "repos.tools.retention[0].keep_if_used_days: must not be negative"},
		{"untagged_days negative", hosted("    retention: [ { untagged_days: -1 } ]\n"), "repos.tools.retention[0].untagged_days: must not be negative"},
		{"untagged_days on raw", hosted("    retention: [ { untagged_days: 1 } ]\n"), "repos.tools.retention[0].untagged_days: only an oci repo has untagged manifests"},
		{"rule keeps nothing", hosted("    retention: [ { keep_days: 30 }, { match: 'tmp/.*' } ]\n"), "repos.tools.retention[1]: the rule keeps nothing"},
		{"rule of zeroes", hosted("    retention: [ { keep_days: 0, keep_last: 0 } ]\n"), "repos.tools.retention[0]: the rule keeps nothing"},
		{"bad pattern", hosted("    retention: [ { match: 'a(', keep_days: 1 } ]\n"), "repos.tools.retention[0].match: \"a(\" is not an RE2 pattern"},
		{"empty pattern", hosted("    retention: [ { match: '', keep_days: 1 } ]\n"), "repos.tools.retention[0].match: empty pattern"},
		{"unknown rule key", hosted("    retention: [ { keep_weeks: 1 } ]\n"), "keep_weeks"},
		{"group", "data: /d\nrepos: { all: { type: group } }\n", "repos.all.type: group repos are a later step"},
		{"group with a format", "data: /d\nrepos: { all: { type: group, format: pypi } }\n", "repos.all.type: group repos are a later step"},
		{"unknown type", "data: /d\nrepos: { tools: { type: mirror, format: raw } }\n", `repos.tools.type: must be "proxy" or "hosted", not "mirror"`},
		{"hosted without a format", "data: /d\nrepos: { tools: { type: hosted } }\n", "repos.tools: a hosted repo needs format (raw, pypi, npm or oci)"},
		{"hosted apt", "data: /d\nrepos: { debs: { type: hosted, format: apt } }\n", "repos.debs.type: hosted repos are raw, pypi, npm or oci"},
		{"hosted apk", "data: /d\nrepos: { apks: { type: hosted, format: apk } }\n", "repos.apks.type: hosted repos are raw, pypi, npm or oci"},
		{"hosted rpm", "data: /d\nrepos: { rpms: { type: hosted, format: rpm } }\n", "repos.rpms.type: hosted repos are raw, pypi, npm or oci"},
		{"hosted maven", "data: /d\nrepos: { jars: { type: hosted, format: maven } }\n", "repos.jars.type: hosted repos are raw, pypi, npm or oci"},
		{"hosted unknown format", "data: /d\nrepos: { tools: { type: hosted, format: conda } }\n", "format must be"},
		{"hosted oci without default_repo beside a proxy one", "data: /d\nrepos: { apps: { type: hosted, format: oci }, ghcr: }\n", "oci.default_repo: required while a proxy oci repo is enabled; name the repo that serves bare /v2/<name>, such as ghcr"},
		{"read_only on proxy", proxy("    read_only: true\n"), "repos.tools.read_only: only a hosted repo (type: hosted) has read_only"},
		{"max_upload on proxy", proxy("    max_upload: 1GiB\n"), "repos.tools.max_upload: only a hosted repo (type: hosted) has max_upload"},
		{"overwrite on proxy", proxy("    overwrite: false\n"), "repos.tools.overwrite: only a hosted repo (type: hosted) has overwrite"},
		{"immutable_tags on proxy", proxy("    immutable_tags: 'v.*'\n"), "repos.tools.immutable_tags: only a hosted repo (type: hosted) has immutable_tags"},
		{"retention on proxy", proxy("    retention: [ { keep_days: 1 } ]\n"), "repos.tools.retention: only a hosted repo (type: hosted) has retention"},
		{"fraction on proxy", proxy("    retention_max_fraction: 0.5\n"), "repos.tools.retention_max_fraction: only a hosted repo (type: hosted) has retention_max_fraction"},
		{"hosted key on a built-in repo", "data: /d\nrepos: { pypi: { read_only: true } }\n", "repos.pypi.read_only: only a hosted repo (type: hosted) has read_only"},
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

// `type: proxy` is the default written out: the repo resolves exactly as one
// without the key.
func TestExplicitProxyType(t *testing.T) {
	with, err := loadString(t, "data: /d\nrepos: { pypi: { type: proxy }, tools: { type: proxy, format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	without, err := loadString(t, "data: /d\nrepos: { pypi: ~, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(with.Repos, without.Repos) {
		t.Fatalf("type: proxy changed the repos:\n%+v\n%+v", with.Repos, without.Repos)
	}
	if with.Repo("pypi").Hosted() || !with.Repo("pypi").Builtin {
		t.Fatalf("pypi: %+v", with.Repo("pypi"))
	}
}

// A hosted repo named like a catalogue entry is the operator's own (hosted
// spec §4): the entry's upstreams are not merged in, its format is not
// compared, and the repo is not built-in.
func TestHostedRepoNamedLikeACatalogueEntry(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { type: hosted, format: raw }, docker: ~ }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("pypi")
	if !r.Hosted() || r.Builtin || r.Format != FormatRaw || len(r.Upstreams) != 0 || r.UnusedDays != 0 {
		t.Fatalf("pypi: %+v", r)
	}
	if got, want := cfg.ReposLine(), "docker (builtin), pypi (own)"; got != want {
		t.Fatalf("repos line %q, want %q", got, want)
	}
	// A catalogue key the hosted repo cannot have is still refused as its
	// own: nothing of the entry is there to blame.
	if _, err := loadString(t, "data: /d\nrepos: { npm: { type: hosted, format: raw, upstreams: [ { preset: registry.npmjs.org } ] } }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "repos.npm.upstreams: a hosted repo has no upstreams") {
		t.Fatalf("got %v", err)
	}
	// A disabled one is listed as disabled, like any repo.
	cfg, err = loadString(t, "data: /d\nrepos: { pypi: { type: hosted, format: raw, enabled: false } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("pypi") != nil || !reflect.DeepEqual(cfg.Disabled, []string{"pypi"}) {
		t.Fatalf("repos %+v, disabled %v", cfg.Repos, cfg.Disabled)
	}
}

// A catalogue entry is a proxy repo: the embedded defaults may not give one a
// type (Plan P ruling R2).
func TestCatalogueEntryHasNoType(t *testing.T) {
	defaults := strings.Replace(string(defaultsYAML), "catalogue:\n", "catalogue:\n  mine:\n    type: hosted\n    format: raw\n    note: x\n", 1)
	if _, err := parseCatalogue([]byte(defaults)); err == nil || !strings.Contains(err.Error(), "catalogue.mine.type: a catalogue entry is a proxy repo and has no type") {
		t.Fatalf("got %v", err)
	}
}

// The rules of the formats whose hosted plans come later are in place now,
// behind laterHosted: each plan only removes its format from that list.
func TestHostedFieldsOfLaterFormats(t *testing.T) {
	for format, want := range map[string]Size{FormatPyPI: 1 << 30, FormatNPM: 256 << 20, FormatOCI: 10 << 30} {
		r, err := resolveHostedFields("repos.x", "x", &rawRepo{Type: TypeHosted, Format: format})
		if err != nil {
			t.Fatal(err)
		}
		if r.MaxUpload != want || !r.Hosted() {
			t.Errorf("%s: max_upload %v, want %v", format, r.MaxUpload, want)
		}
	}
	oci := func(text string) (*Repo, error) {
		t.Helper()
		root, err := parseRoot([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		var rr rawRepo
		if err := root.Decode(&rr); err != nil {
			t.Fatal(err)
		}
		return resolveHostedFields("repos.apps", "apps", &rr)
	}
	r, err := oci("type: hosted\nformat: oci\nimmutable_tags: true\nretention: [ { untagged_days: 1 }, { match: 'v\\d+', keep_days: 14, keep_if_used_days: 7 } ]\nlisten: \":5001\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if r.ImmutableTags == nil || !r.ImmutableTags.MatchString("anything") || r.Retention[0].UntaggedDays != 1 ||
		!r.Retention[1].Match.MatchString("v12") || r.Retention[1].Match.MatchString("xv12") || r.Listen != ":5001" {
		t.Fatalf("apps: %+v", r)
	}
	if r, err := oci("type: hosted\nformat: oci\nimmutable_tags: false\n"); err != nil || r.ImmutableTags != nil {
		t.Fatalf("immutable_tags false: %+v, %v", r, err)
	}
	if r, err := oci("type: hosted\nformat: oci\nimmutable_tags: 'v\\d+\\.\\d+\\.\\d+'\n"); err != nil ||
		!r.ImmutableTags.MatchString("v1.2.3") || r.ImmutableTags.MatchString("v1.2.3-rc1") {
		t.Fatalf("immutable_tags pattern: %+v, %v", r, err)
	}
	for text, want := range map[string]string{
		"type: hosted\nformat: oci\nimmutable_tags: [a]\n":                                "repos.apps.immutable_tags: a pattern, or true for every tag",
		"type: hosted\nformat: oci\nimmutable_tags: '('\n":                                "repos.apps.immutable_tags: \"(\" is not an RE2 pattern",
		"type: hosted\nformat: oci\noverwrite: true\n":                                    "repos.apps.overwrite: only a raw repo can allow overwriting",
		"type: hosted\nformat: oci\nretention: [ { untagged_days: 0 } ]\n":                "repos.apps.retention[0].untagged_days: must be at least 1",
		"type: hosted\nformat: oci\nretention: [ { untagged_days: 1, keep_days: 3 } ]\n":  "repos.apps.retention[0]: an untagged_days rule stands alone",
		"type: hosted\nformat: oci\nretention: [ { untagged_days: 1, match: 'x' } ]\n":    "repos.apps.retention[0]: an untagged_days rule stands alone",
		"type: hosted\nformat: oci\naliases: [/v2x]\n":                                    "an oci repo takes no alias",
		"type: hosted\nformat: pypi\noverwrite: true\n":                                   "repos.apps.overwrite: only a raw repo can allow overwriting",
		"type: hosted\nformat: npm\nretention: [ { untagged_days: 2 } ]\n":                "repos.apps.retention[0].untagged_days: only an oci repo has untagged manifests",
		"type: hosted\nformat: oci\nretention: [ { keep_last: 3 }, { keep_days: -2 } ]\n": "repos.apps.retention[1].keep_days: must not be negative",
	} {
		if _, err := oci(text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
	// An explicit false overwrite is accepted on any format, as Show never
	// writes it.
	if _, err := oci("type: hosted\nformat: oci\noverwrite: false\n"); err != nil {
		t.Fatal(err)
	}
}

// Show writes a hosted repo with its type and its own fields, never the
// upstreams and unused_days it cannot have, and its output loads back to the
// same repo (hosted spec §4, defaults spec §2.5).
func TestShowHostedRepo(t *testing.T) {
	text := "data: /d\nrepos:\n  tools:\n    type: hosted\n    format: raw\n    read_only: true\n    overwrite: true\n" +
		"    max_upload: 1GiB\n    retention_max_fraction: 0.2\n" +
		"    retention: [ { match: 'rc/.*', keep_last: 3 }, { keep_days: 30, keep_if_used_days: 7 } ]\n" +
		"  pypi: ~\n"
	cfg, err := loadString(t, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	tools := out[strings.Index(out, "  tools:"):]
	for _, want := range []string{"type: hosted", "format: raw", "read_only: true", "overwrite: true", "max_upload: 1GiB",
		"retention_max_fraction: 0.2", "match: rc/.*", "keep_last: 3", "keep_days: 30", "keep_if_used_days: 7"} {
		if !strings.Contains(tools, want) {
			t.Errorf("Show does not write %q:\n%s", want, tools)
		}
	}
	for _, absent := range []string{"upstreams", "unused_days"} {
		if strings.Contains(tools, absent) {
			t.Errorf("Show writes %s for a hosted repo:\n%s", absent, tools)
		}
	}
	if pypi := out[strings.Index(out, "  pypi:"):strings.Index(out, "  tools:")]; strings.Contains(pypi, "type:") {
		t.Errorf("Show writes a type for a proxy repo:\n%s", pypi)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(again.Repos, cfg.Repos) {
		t.Fatalf("the reload differs:\n%+v\n%+v", again.Repos, cfg.Repos)
	}
	if second := show(t, again); second != out {
		t.Fatalf("Show is not stable:\n%s\n---\n%s", out, second)
	}
}

// FuzzRetentionRules loads a hosted repo with an arbitrary retention list:
// it never panics, a rule it accepts keeps something or is untagged-only,
// and what Show writes loads back to the same rules.
func FuzzRetentionRules(f *testing.F) {
	f.Add("[ { match: 'v\\d+', keep_days: 730 }, { keep_last: 10 } ]", "raw")
	f.Add("[ { untagged_days: 1 }, { keep_days: 14, keep_if_used_days: 7 } ]", "oci")
	f.Add("[ { match: '(', keep_days: 1 } ]", "raw")
	f.Add("[ { keep_days: -1 } ]", "raw")
	f.Add("{ a: b }", "raw")
	f.Fuzz(func(t *testing.T, rules, format string) {
		if format != FormatRaw && format != FormatOCI {
			t.Skip()
		}
		root, err := parseRoot([]byte("type: hosted\nformat: " + format + "\nretention: " + rules + "\n"))
		if err != nil || root == nil {
			t.Skip()
		}
		var rr rawRepo
		if err := root.Decode(&rr); err != nil {
			t.Skip()
		}
		r, err := resolveHostedFields("repos.x", "x", &rr)
		if err != nil {
			return
		}
		for _, rule := range r.Retention {
			untagged := rule.UntaggedDays > 0
			keeps := rule.KeepDays > 0 || rule.KeepLast > 0 || rule.KeepIfUsedDays > 0
			if untagged == keeps || rule.KeepDays < 0 || rule.KeepLast < 0 || rule.KeepIfUsedDays < 0 {
				t.Fatalf("an accepted rule %+v", rule)
			}
			if untagged && (format != FormatOCI || rule.Match != nil) {
				t.Fatalf("an accepted untagged rule %+v on %s", rule, format)
			}
		}
		// The round trip of Show, for this repo alone.
		cfg := &Config{Repos: []*Repo{r}}
		out := show(t, cfg)
		back, err := parseRoot([]byte(out))
		if err != nil {
			t.Fatal(err)
		}
		var again rawRepo
		if err := mapGet(mapGet(back, "repos"), "x").Decode(&again); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		r2, err := resolveHostedFields("repos.x", "x", &again)
		if err != nil {
			t.Fatalf("the output of Show does not resolve: %v\n%s", err, out)
		}
		if !reflect.DeepEqual(r2.Retention, r.Retention) {
			t.Fatalf("the rules changed through Show:\n%+v\n%+v\n%s", r.Retention, r2.Retention, out)
		}
	})
}

// Hosted oci repos alone need no oci.default_repo (Plan S ruling S32): the
// clients that push name the repo, and only dockerd's registry-mirrors,
// which pulls through a proxy repo, needs bare /v2/<name>. A proxy oci repo
// beside them still asks for it.
func TestHostedOCIReposAloneNeedNoDefaultRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { apps: { type: hosted, format: oci }, cache: { type: hosted, format: oci } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OCI.DefaultRepo != "" {
		t.Fatalf("default_repo %q", cfg.OCI.DefaultRepo)
	}
	if _, err := loadString(t, "data: /d\noci: { default_repo: nope }\nrepos: { apps: { type: hosted, format: oci } }\n", nil); err == nil ||
		!strings.Contains(err.Error(), `oci.default_repo: "nope" is not an enabled oci repo`) {
		t.Fatalf("a default that names nothing: %v", err)
	}
}
