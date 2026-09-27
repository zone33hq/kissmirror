package hosted

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// pypiRig is the rig with its repo "tools" a hosted pypi repo.
func pypiRig(t *testing.T, mods ...func(*config.Repo)) *rig {
	t.Helper()
	return newRig(t, append([]func(*config.Repo){func(r *config.Repo) { r.Format = config.FormatPyPI }}, mods...)...)
}

// pypiUpload is the upload of one file of a project's version, as the pypi
// format makes it: the key files/<project>/<file>, the project its package.
func (g *rig) pypiUpload(project, file, version, body string) Upload {
	u := g.upload("files/"+project+"/"+file, body)
	u.Name, u.Version, u.Kind = project, version, store.KindFile
	return u
}

func (g *rig) mustPublishPyPI(project, file, version string) *store.Meta {
	g.t.Helper()
	m, err := g.svc.Publish(ctx, g.pypiUpload(project, file, version, "bytes of "+file))
	if err != nil {
		g.t.Fatalf("publish %s: %v", file, err)
	}
	return m
}

// A PyPI file's package is its project, the key's segment as written (Plan Q
// ruling Q3); a key of no project is its own package.
func TestPackageOfAPyPIKey(t *testing.T) {
	pypi := &config.Repo{Name: "libs", Type: config.TypeHosted, Format: config.FormatPyPI}
	raw := &config.Repo{Name: "tools", Type: config.TypeHosted, Format: config.FormatRaw}
	for key, want := range map[string]string{
		"files/zope-interface/zope.interface-6.0-cp312-cp312-manylinux_2_17_x86_64.whl": "zope-interface",
		"files/numpy/numpy-2.1.0.tar.gz":                                                "numpy",
		"files/Not-Normal/x-1.0.tar.gz":                                                 "Not-Normal",
		"files/numpy/":                                                                  "files/numpy/",
		"files//x.whl":                                                                  "files//x.whl",
		"simple/numpy/page":                                                             "simple/numpy/page",
		"numpy-2.1.0.tar.gz":                                                            "numpy-2.1.0.tar.gz",
	} {
		if got := PackageOf(pypi, key); got != want {
			t.Errorf("pypi %q: %q, want %q", key, got, want)
		}
	}
	if got := PackageOf(raw, "files/numpy/numpy-2.1.0.tar.gz"); got != "files/numpy/numpy-2.1.0.tar.gz" {
		t.Errorf("raw: %q", got)
	}
}

// A PyPI unit is a version with all its files (hosted spec §9.1, Plan Q
// ruling Q5): named <project>==<version>, matched by its version, kept_last
// per project, published when its first file was, last used when any of its
// files was, held when any is, yanked when every file is.
func TestPyPIUnits(t *testing.T) {
	g := pypiRig(t)
	t0 := g.clock.now()
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.clock.advance(time.Hour)
	g.mustPublishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
	g.mustPublishPyPI("demo", "demo-2.0rc1.tar.gz", "2.0rc1")
	g.mustPublishPyPI("demo-cli", "demo_cli-1.0.tar.gz", "1.0")
	// Rows that are no PyPI file are left alone.
	if err := g.ix.Upsert(indexRow("tools", "stray.txt", "")); err != nil {
		t.Fatal(err)
	}

	units, err := g.svc.Units(ctx, g.repo)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, u := range units {
		names = append(names, u.Name)
	}
	if want := []string{"demo-cli==1.0", "demo==1.0", "demo==2.0rc1"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("units %v, want %v", names, want)
	}
	u := units[1]
	if u.Match != "1.0" || u.Group != "demo" || !u.Time.Equal(t0) || len(u.Keys) != 2 ||
		u.Size != int64(len("bytes of demo-1.0.tar.gz")+len("bytes of demo-1.0-py3-none-any.whl")) || u.Protected != "" || u.State != "" {
		t.Fatalf("demo==1.0: %+v", u)
	}

	// Held when any file is; yanked only when every file is.
	whl := g.id("files/demo/demo-1.0-py3-none-any.whl")
	if err := g.eng.UpdateHosted(ctx, whl, func(m *store.Meta) error {
		m.Record.State, m.Record.StateBy = store.StateYanked, "alice"
		m.Record.Hold = &store.Hold{By: "alice", At: t0, Reason: "audit"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	u, err = pypiUnits{g.ix}.Unit(ctx, g.repo, "demo==1.0")
	if err != nil || u.Protected != "hold: audit" || u.State != "" || len(u.Keys) != 2 {
		t.Fatalf("one file yanked and held: %+v %v", u, err)
	}
	sdist := g.id("files/demo/demo-1.0.tar.gz")
	if err := g.eng.UpdateHosted(ctx, sdist, func(m *store.Meta) error {
		m.Record.State, m.Record.StateBy = store.StateYanked, "alice"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if u, err = (pypiUnits{g.ix}).Unit(ctx, g.repo, "demo==1.0"); err != nil || u.State != store.StateYanked {
		t.Fatalf("every file yanked: %+v %v", u, err)
	}
	if units, _ := g.svc.Units(ctx, g.repo); units[1].State != store.StateYanked || units[2].State != "" {
		t.Fatalf("units %+v", units)
	}

	// The lookup by name reads the project's rows only, and finds nothing
	// for a name that is not <project>==<version>.
	for _, name := range []string{"demo==3.0", "demo", "==1.0", "demo==", "nope==1.0", "a/b==1.0"} {
		if _, err := (pypiUnits{g.ix}).Unit(ctx, g.repo, name); !errors.Is(err, ErrNotFound) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if u, err := (pypiUnits{g.ix}).Unit(ctx, g.repo, "demo-cli==1.0"); err != nil || len(u.Keys) != 1 || u.Group != "demo-cli" {
		t.Errorf("demo-cli==1.0: %+v %v", u, err)
	}
}

// The rows of one project are read up to the bound, and a project past it
// is ErrTooManyFiles, never a page that misses files.
func TestProjectRowsAreBounded(t *testing.T) {
	g := pypiRig(t)
	for _, key := range []string{"files/a-b/a_b-1.tar.gz", "files/a/a-1.tar.gz", "files/a/a-2.tar.gz", "files/a/a-3.tar.gz", "files/ab/ab-1.tar.gz"} {
		if err := g.ix.Upsert(indexRow("tools", key, "1")); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := projectRows(g.ix, "tools", "a", 3)
	if err != nil || len(rows) != 3 || !strings.HasPrefix(rows[0].Key, "files/a/") || !strings.HasPrefix(rows[2].Key, "files/a/") {
		t.Fatalf("rows %+v %v", rows, err)
	}
	if _, err := projectRows(g.ix, "tools", "a", 2); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("past the bound: %v", err)
	}
	if rows, err := projectRows(g.ix, "tools", "zz", 3); err != nil || len(rows) != 0 {
		t.Fatalf("no project: %+v %v", rows, err)
	}
}

// indexRow is a hosted row of a key with a version, and nothing behind it.
func indexRow(repo, key, version string) index.Row {
	return index.Row{Repo: repo, Upstream: store.HostedUpstream, Key: key, Kind: string(store.KindFile), Version: version,
		PublishedAt: now, FetchedAt: now, SHA256: sum(key)}
}

// The rows of a project are read page by page, past the index's page.
func TestProjectRowsPage(t *testing.T) {
	g := pypiRig(t)
	for i := 0; i < 2*unitPage+7; i++ {
		for _, p := range []string{"big", "big-x", "bigx"} {
			if err := g.ix.Upsert(indexRow("tools", fmt.Sprintf("files/%s/%s-%04d.tar.gz", p, p, i), "1")); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := projectRows(g.ix, "tools", "big", maxProjectFiles)
	if err != nil || len(rows) != 2*unitPage+7 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	for _, r := range rows {
		if !strings.HasPrefix(r.Key, "files/big/") {
			t.Fatalf("row %s", r.Key)
		}
	}
}
