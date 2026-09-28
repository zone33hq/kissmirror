package hosted

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// npmRig is the rig with its repo "tools" a hosted npm repo.
func npmRig(t *testing.T, mods ...func(*config.Repo)) *rig {
	t.Helper()
	return newRig(t, append([]func(*config.Repo){func(r *config.Repo) { r.Format = config.FormatNPM }}, mods...)...)
}

// npmUpload is the upload of one version's tarball, as the npm format makes
// it: the key <name>/-/<unscoped>-<version>.tgz, the name its package.
func (g *rig) npmUpload(pkg, version, body string) Upload {
	u := g.upload(NPMKey(pkg, version), body)
	u.Name, u.Version, u.Kind = pkg, version, store.KindFile
	return u
}

func (g *rig) mustPublishNPM(pkg, version string, tags ...string) *store.Meta {
	g.t.Helper()
	u := g.npmUpload(pkg, version, "tarball of "+pkg+"@"+version)
	u.Tags = tags
	m, err := g.svc.Publish(ctx, u)
	if err != nil {
		g.t.Fatalf("publish %s@%s: %v", pkg, version, err)
	}
	return m
}

// The summary bound is the format's (Plan R ruling R5): an npm version's
// render slice of 60 KiB is published and its index row carries it, and a
// pypi summary is still held to 1 KiB as the sidecar measures it, escaped.
func TestTheSummaryBoundIsTheFormats(t *testing.T) {
	g := npmRig(t)
	big := json.RawMessage(`{"dependencies":{"a":"` + strings.Repeat("x", 60<<10) + `"}}`)
	u := g.npmUpload("demo", "1.0.0", "t")
	u.Check = func(Staged) (Derived, error) { return Derived{Summary: big}, nil }
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
	rows, err := g.svc.Rows(ctx, "tools", "demo")
	if err != nil || len(rows) != 1 || rows[0].Summary != string(big) {
		t.Fatalf("rows: %d, %v", len(rows), err)
	}
	u = g.npmUpload("demo", "1.0.1", "t2")
	u.Check = func(Staged) (Derived, error) {
		return Derived{Summary: json.RawMessage(`{"a":"` + strings.Repeat("x", store.MaxRecordSummaryNPM) + `"}`)}, nil
	}
	if _, err := g.svc.Publish(ctx, u); err == nil {
		t.Fatal("an npm summary past 64 KiB was published")
	}

	p := pypiRig(t)
	w := p.pypiUpload("demo", "demo-1.0.tar.gz", "1.0", "sdist")
	// Every < becomes < in the sidecar: 1,200 bytes past 1 KiB.
	w.Check = func(Staged) (Derived, error) {
		return Derived{Summary: json.RawMessage(`{"a":"` + strings.Repeat("<", 200) + `"}`)}, nil
	}
	if _, err := p.svc.Publish(ctx, w); err == nil {
		t.Fatal("a pypi summary past 1 KiB was published")
	}
	calls := p.audit.recorded()
	if len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "invalid record" {
		t.Fatalf("audit %+v", calls)
	}
}

// An npm tarball's package is its name, the part of its key before "/-/",
// a scope kept (Plan R ruling R1); a key of no package is its own.
func TestPackageOfAnNPMKey(t *testing.T) {
	npm := &config.Repo{Name: "js", Type: config.TypeHosted, Format: config.FormatNPM}
	for key, want := range map[string]string{
		"demo/-/demo-1.0.0.tgz":               "demo",
		"@corp/lib/-/lib-1.0.0-rc.1.tgz":      "@corp/lib",
		"Demo-Upper/-/Demo-Upper-1.0.0.tgz":   "Demo-Upper",
		"demo/-/":                             "demo/-/",
		"demo/-/a/b.tgz":                      "demo/-/a/b.tgz",
		"/-/x.tgz":                            "/-/x.tgz",
		"@corp/-/x.tgz":                       "@corp/-/x.tgz",
		"a/b/-/x.tgz":                         "a/b/-/x.tgz",
		"@a/@b/-/x.tgz":                       "@a/@b/-/x.tgz",
		"../-/x.tgz":                          "../-/x.tgz",
		"demo-1.0.0.tgz":                      "demo-1.0.0.tgz",
		strings.Repeat("a", 215) + "/-/x.tgz": strings.Repeat("a", 215) + "/-/x.tgz",
	} {
		if got := PackageOf(npm, key); got != want {
			t.Errorf("%q: %q, want %q", key, got, want)
		}
	}
	if k := NPMKey("@corp/lib", "1.0.0"); k != "@corp/lib/-/lib-1.0.0.tgz" {
		t.Errorf("NPMKey: %q", k)
	}
	if k := NPMKey("demo", "2.0.0-rc.1"); k != "demo/-/demo-2.0.0-rc.1.tgz" {
		t.Errorf("NPMKey: %q", k)
	}
}

// A unit name splits at its last "@" (Plan R ruling R13).
func TestSplitNPMUnit(t *testing.T) {
	for unit, want := range map[string][2]string{
		"@corp/lib@1.2.3":  {"@corp/lib", "1.2.3"},
		"demo@1.0.0-rc.1":  {"demo", "1.0.0-rc.1"},
		"demo@1.0.0+build": {"demo", "1.0.0+build"},
		"@corp/lib":        {},
		"demo":             {},
		"demo@":            {},
		"@1.0.0":           {},
		"a/b@1.0.0":        {},
		"demo@1.0.0/x":     {},
		"@corp/lib@@1.0.0": {},
		"@corp/@lib@1.0.0": {},
	} {
		pkg, version, ok := SplitNPMUnit(unit)
		if ok != (want[0] != "") || pkg != want[0] || version != want[1] {
			t.Errorf("%q: %q %q %v, want %q", unit, pkg, version, ok, want)
		}
		if ok && NPMUnit(pkg, version) != unit {
			t.Errorf("%q: NPMUnit gives %q", unit, NPMUnit(pkg, version))
		}
	}
}

// SemVer 2.0 precedence (Plan R ruling R9), the specification's own list,
// then numbers of any length; a version that is not SemVer comes first.
func TestNPMVersionLess(t *testing.T) {
	order := []string{"01.0.0", "x.y", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2",
		"1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.10.0", "2.0.0", "10.0.0", "99999999999999999999.0.0"}
	for i := range order {
		for j := range order {
			if got := NPMVersionLess(order[i], order[j]); got != (i < j) {
				t.Errorf("%s < %s: %v", order[i], order[j], got)
			}
		}
	}
	if NPMVersionLess("1.0.0+a", "1.0.0+b") || NPMVersionLess("1.0.0+b", "1.0.0+a") {
		t.Error("build metadata is not ignored")
	}
	if !NPMVersionLess("1.0.0-RC.1", "1.0.0-rc.1") {
		t.Error("pre-release identifiers are compared in ASCII order")
	}
	for v, want := range map[string]bool{"1.0.0-rc.1": true, "1.0.0": false, "1.0.0+b": false, "x": false, "1.0.0-01": false} {
		if NPMPrerelease(v) != want {
			t.Errorf("prerelease %q: %v", v, !want)
		}
	}
}

// Rows of an npm package are its tarballs' rows, a scoped package's too,
// and nothing of a package whose name only starts the same (Plan R ruling
// R5).
func TestNPMRows(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0")
	g.mustPublishNPM("demo", "1.1.0")
	g.mustPublishNPM("demo-x", "1.0.0")
	g.mustPublishNPM("@corp/demo", "2.0.0")
	g.mustPublishNPM("@corp/demo-x", "2.0.0")
	rows, err := g.svc.Rows(ctx, "tools", "demo")
	if err != nil || len(rows) != 2 || rows[0].Key != "demo/-/demo-1.0.0.tgz" || rows[1].Version != "1.1.0" {
		t.Fatalf("demo: %+v %v", rows, err)
	}
	rows, err = g.svc.Rows(ctx, "tools", "@corp/demo")
	if err != nil || len(rows) != 1 || rows[0].Key != "@corp/demo/-/demo-2.0.0.tgz" || rows[0].Version != "2.0.0" {
		t.Fatalf("@corp/demo: %+v %v", rows, err)
	}
	for _, pkg := range []string{"", "a/b", "@corp", "@corp/", "..", "@corp/..", strings.Repeat("x", 215)} {
		if _, err := g.svc.Rows(ctx, "tools", pkg); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", pkg, err)
		}
	}
	if m, _ := g.st.Stat(ctx, g.id("@corp/demo/-/demo-2.0.0.tgz")); m.Record.Package != "@corp/demo" {
		t.Errorf("the record's package: %q", m.Record.Package)
	}
}

// A version equal to another of its package under ASCII case folding, live
// or deleted, is refused as that version (Plan R ruling R3): the tarball
// keys would be one file on a case-insensitive filesystem. The npm format
// asks it with SameFile, which the hosted package asks of every other key
// of the package, rows then tombstones.
func TestAVersionThatFoldsToAnotherIsRefused(t *testing.T) {
	g := npmRig(t)
	g.mustPublishNPM("demo", "1.0.0-rc.1")
	g.mustPublishNPM("demo", "2.0.0-beta.1")
	if err := g.svc.Delete(ctx, admin, g.repo, NPMKey("demo", "2.0.0-beta.1"), store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	folded := func(key string) func(string) bool {
		return func(other string) bool { return strings.EqualFold(other, key) }
	}
	for version, deleted := range map[string]bool{"1.0.0-RC.1": false, "2.0.0-BETA.1": true} {
		u := g.npmUpload("demo", version, "other bytes")
		u.SameFile = folded(u.Key)
		_, err := g.svc.Publish(ctx, u)
		var sf *SameFileError
		if !errors.As(err, &sf) || sf.Deleted != deleted {
			t.Fatalf("%s: %v", version, err)
		}
		if deleted {
			wantErr(t, err, ErrTombstone)
		} else {
			wantErr(t, err, ErrExists)
		}
	}
	u := g.npmUpload("demo", "1.0.0-rc.2", "new")
	u.SameFile = folded(u.Key)
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatal(err)
	}
}
