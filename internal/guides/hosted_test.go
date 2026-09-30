package guides

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// The Hosted guide (hosted spec §10, Plan P ruling R23): scoped tokens, the
// lifecycle layout, retention's dry run, backups and restores, and the
// metrics token, rendered for this instance.
func TestHostedGuide(t *testing.T) {
	g, err := HostedGuide(Data{Host: "http://mirror.example:8080"})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	var order []string
	for _, s := range g.Snippets {
		if s.Title == "" || s.Lang == "" || s.Body == "" {
			t.Errorf("incomplete snippet %+v", s)
		}
		ids[s.ID] = s.Body
		order = append(order, s.ID)
	}
	if got := strings.Join(order, ","); got != "hosted.token,hosted.layout,hosted.retention,hosted.pypi,hosted.npm,hosted.oci,hosted.backup,hosted.restore" {
		t.Errorf("snippets %s", got)
	}
	for id, want := range map[string]string{
		"hosted.token":     "--repos tools",
		"hosted.retention": "kissmirror retention plan tools-ci",
		"hosted.backup":    "rsync -a",
		"hosted.restore":   "kissmirror index restamp",
		"hosted.pypi":      "kissmirror pypi yank libs demo-pkg 1.2.0 --reason",
		"hosted.layout":    "match is against\n  # the release key",
		"hosted.npm":       "kissmirror hold js @corp/lib@1.2.0 --reason",
		"hosted.oci":       "kissmirror oci delete apps team/app:v1.2.0",
	} {
		if !strings.Contains(ids[id], want) {
			t.Errorf("%s lacks %q:\n%s", id, want, ids[id])
		}
	}
	text := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
	for _, want := range []string{"/_metrics", "--repos never opens /_metrics", "http://mirror.example:8080/tools/", "plain HTTP", "restamp", "507",
		"An oci repo keeps no tombstone", "a day after their upload at the earliest", "a port of the repo's own (listen)", "The dashboard warns"} {
		if !strings.Contains(text, want) {
			t.Errorf("the guide does not say %q:\n%s", want, text)
		}
	}
	if strings.Contains(text+strings.Join(order, ""), "<no value>") {
		t.Errorf("a hole:\n%s", text)
	}
	tls, err := HostedGuide(Data{Host: "https://mirror.example"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(tls.Pitfalls, "\n"), "plain HTTP") {
		t.Error("the plain-HTTP pitfall over https")
	}
}

// The layout snippet is a configuration this build loads as it stands: the
// three raw repos, the pypi one and the npm one are hosted repos with the
// retention the comments describe.
func TestHostedLayoutLoads(t *testing.T) {
	g, err := HostedGuide(Data{Host: "https://mirror.example"})
	if err != nil {
		t.Fatal(err)
	}
	var layout string
	for _, s := range g.Snippets {
		if s.ID == "hosted.layout" {
			layout = s.Body
		}
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(layout+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path, Data: filepath.Join(dir, "data")})
	if err != nil {
		t.Fatalf("the layout does not load: %v\n%s", err, layout)
	}
	for name, rules := range map[string]int{"tools-ci": 1, "tools-snapshots": 2, "tools": 0} {
		r := cfg.Repo(name)
		if r == nil || !r.Hosted() || r.Format != config.FormatRaw || len(r.Retention) != rules {
			t.Errorf("%s: %+v", name, r)
		}
	}
	// A pypi repo's rule matches the version (hosted spec §9.1): its
	// development releases, never a release.
	if r := cfg.Repo("libs"); r == nil || !r.Hosted() || r.Format != config.FormatPyPI || len(r.Retention) != 1 ||
		!r.Retention[0].Match.MatchString("1.3.0.dev4") || r.Retention[0].Match.MatchString("1.3.0") || r.Retention[0].KeepLast != 5 {
		t.Errorf("libs: %+v", r)
	}
	// An npm repo's rule matches the version (Plan R ruling R13): its
	// prereleases, never a release.
	if r := cfg.Repo("js"); r == nil || !r.Hosted() || r.Format != config.FormatNPM || len(r.Retention) != 1 ||
		!r.Retention[0].Match.MatchString("2.0.0-rc.1") || r.Retention[0].Match.MatchString("2.0.0") || r.Retention[0].KeepLast != 5 {
		t.Errorf("js: %+v", r)
	}
	// The oci repos (hosted spec §10's lifecycle layout, Plan S ruling S20):
	// apps on a port of its own with immutable release tags, whose
	// untagged manifests go after 30 days; buildcache's after a day.
	if r := cfg.Repo("apps"); r == nil || !r.Hosted() || r.Format != config.FormatOCI || r.Listen == "" || r.ImmutableTags == nil ||
		!r.ImmutableTags.MatchString("v1.2.0") || r.ImmutableTags.MatchString("latest") || len(r.Retention) != 3 ||
		r.Retention[0].UntaggedDays != 30 || !r.Retention[1].Match.MatchString("v1.2.0") || r.Retention[1].KeepDays != 730 {
		t.Errorf("apps: %+v", r)
	}
	if r := cfg.Repo("buildcache"); r == nil || !r.Hosted() || r.Format != config.FormatOCI || len(r.Retention) != 2 ||
		r.Retention[0].UntaggedDays != 1 || r.Retention[1].KeepDays != 14 || r.Retention[1].KeepIfUsedDays != 7 {
		t.Errorf("buildcache: %+v", r)
	}
	if r := cfg.Repo("tools-snapshots"); r != nil && len(r.Retention) == 2 {
		if !r.Retention[0].Match.MatchString("nightly/tool-2026-09-27.tar.gz") || r.Retention[0].KeepLast != 10 ||
			r.Retention[1].KeepDays != 90 || r.Retention[1].KeepIfUsedDays != 30 {
			t.Errorf("tools-snapshots retention: %+v", r.Retention)
		}
	}
}

// The page is beside the Tokens guide and public like it; the index links
// it when a hosted repo is configured, and only then.
func TestHostedPage(t *testing.T) {
	h, cfg := testRig(t)
	if strings.Contains(get(t, h, Path).Body.String(), HostedPath) {
		t.Error("the index links the Hosted guide with no hosted repo")
	}
	w := get(t, h, HostedPath)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "rsync -a") {
		t.Fatalf("status %d:\n%s", w.Code, w.Body.String())
	}
	cfg.Repos = append(cfg.Repos, &config.Repo{Name: "builds", Format: config.FormatRaw, Type: config.TypeHosted})
	if !strings.Contains(get(t, h, Path).Body.String(), `href="`+HostedPath+`"`) {
		t.Error("the index does not link the Hosted guide")
	}
}
