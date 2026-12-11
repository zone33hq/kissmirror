package hosted

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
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

// A PyPI unit is a release with all its files (hosted spec §9.1, Plan Q
// rulings Q5, Q29): named <project>==<release key>, matched by its release
// key, kept_last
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
	rows, err := projectRows(ctx, g.ix, "tools", "a", 3)
	if err != nil || len(rows) != 3 || !strings.HasPrefix(rows[0].Key, "files/a/") || !strings.HasPrefix(rows[2].Key, "files/a/") {
		t.Fatalf("rows %+v %v", rows, err)
	}
	if _, err := projectRows(ctx, g.ix, "tools", "a", 2); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("past the bound: %v", err)
	}
	if rows, err := projectRows(ctx, g.ix, "tools", "zz", 3); err != nil || len(rows) != 0 {
		t.Fatalf("no project: %+v %v", rows, err)
	}
}

// The rows are read on the caller's context: a request that ends stops
// the read.
func TestProjectRowsStopWithTheCaller(t *testing.T) {
	g := pypiRig(t)
	if err := g.ix.Upsert(indexRow("tools", "files/a/a-1.tar.gz", "1")); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if rows, err := projectRows(gone, g.ix, "tools", "a", 3); !errors.Is(err, context.Canceled) {
		t.Fatalf("rows %+v, %v: want context.Canceled", rows, err)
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
	rows, err := projectRows(ctx, g.ix, "tools", "big", maxProjectFiles)
	if err != nil || len(rows) != 2*unitPage+7 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	for _, r := range rows {
		if !strings.HasPrefix(r.Key, "files/big/") {
			t.Fatalf("row %s", r.Key)
		}
	}
}

// The release key drops the trailing .0 segments of a canonical version's
// release down to two segments, and nothing else (Plan Q rulings Q29,
// Q37): the versions PEP 440 calls equal have one key, which reads like a
// release.
func TestPyPIReleaseKey(t *testing.T) {
	for v, want := range map[string]string{
		"1":                     "1.0",
		"1.0":                   "1.0",
		"1.0.0":                 "1.0",
		"0":                     "0.0",
		"0.0":                   "0.0",
		"0.0.0":                 "0.0",
		"10.0":                  "10.0",
		"1.2.0":                 "1.2",
		"1.2.3.0":               "1.2.3",
		"1.10":                  "1.10",
		"1.10.0":                "1.10",
		"3.0.1":                 "3.0.1",
		"2rc1":                  "2.0rc1",
		"2.0rc1":                "2.0rc1",
		"2.0.0rc1":              "2.0rc1",
		"1.0.post0":             "1.0.post0",
		"1.0.0.dev3":            "1.0.dev3",
		"1.0a1.post2.dev3":      "1.0a1.post2.dev3",
		"1!2.0.0":               "1!2.0",
		"1!2.0.0.post1+local.0": "1!2.0.post1+local.0",
		"1.0.0+abc.0":           "1.0+abc.0",
		"7.0.1":                 "7.0.1",
		"":                      "",
		"x":                     "x",
	} {
		if got := PyPIReleaseKey(v); got != want {
			t.Errorf("%q: %q, want %q", v, got, want)
		}
		if got := PyPIReleaseKey(want); got != want {
			t.Errorf("%q is not its own key: %q", want, got)
		}
	}
	if PyPIUnit("demo", "1.0.0") != "demo==1.0" {
		t.Error(PyPIUnit("demo", "1.0.0"))
	}
}

// The files of 1.0 and 1.0.0 are one release, pip's and uv's: one unit,
// which a hold, a yank and a lookup by either spelling find whole (Plan Q
// ruling Q29). Each record keeps its version as uploaded.
func TestPyPIUnitsGroupEqualVersions(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-1.0.0-py3-none-any.whl", "1.0.0")
	g.mustPublishPyPI("demo", "demo-1.0.1.tar.gz", "1.0.1")
	units, err := g.svc.Units(ctx, g.repo)
	if err != nil || len(units) != 2 || units[0].Name != "demo==1.0" || units[0].Match != "1.0" || len(units[0].Keys) != 2 || units[1].Name != "demo==1.0.1" {
		t.Fatalf("units %+v %v", units, err)
	}
	for _, name := range []string{"demo==1.0", "demo==1.0", "demo==1.0.0"} {
		if u, err := (pypiUnits{g.ix}).Unit(ctx, g.repo, name); err != nil || u.Name != "demo==1.0" || len(u.Keys) != 2 {
			t.Errorf("%s: %+v %v", name, u, err)
		}
	}
	if err := g.svc.Yank(ctx, admin, g.repo, "demo==1.0.0", "x"); err != nil {
		t.Fatal(err)
	}
	for key, version := range map[string]string{"files/demo/demo-1.0.tar.gz": "1.0", "files/demo/demo-1.0.0-py3-none-any.whl": "1.0.0"} {
		if m, err := g.st.Stat(ctx, g.id(key)); err != nil || m.Record.State != store.StateYanked || m.Record.Version != version {
			t.Errorf("%s: %+v %v", key, m.Record, err)
		}
	}
}

// A unit operation reads no more than its release's rows, whatever the size
// of its project (Plan Q ruling Q30): in a project of more than 10,000
// files, whose page cannot be rendered, retention deletes a release, and a
// hold and a yank find theirs, which is the remedy. A release of more than
// 10,000 files is ErrTooManyFiles.
func TestUnitOperationsOfAProjectPastTheBound(t *testing.T) {
	g := pypiRig(t, func(r *config.Repo) {
		r.Retention = []config.RetentionRule{{Match: pattern(`^1\.0$`)}}
	})
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-1.0-py3-none-any.whl", "1.0")
	g.mustPublishPyPI("demo", "demo-3.0.tar.gz", "3.0")
	for i := 0; i < maxProjectFiles+1; i++ {
		if err := g.ix.Upsert(indexRow("tools", fmt.Sprintf("files/demo/demo-2.%d.tar.gz", i), fmt.Sprintf("2.%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := g.svc.Rows(ctx, "tools", "demo"); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("the page's rows: %v", err)
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "demo==3", "legal"); err != nil {
		t.Fatalf("hold: %v", err)
	}
	if err := g.svc.Yank(ctx, admin, g.repo, "demo==3", "broken"); err != nil {
		t.Fatalf("yank: %v", err)
	}
	rep, err := g.svc.Run(ctx, admin, g.repo, false)
	if err != nil || rep.Deleted != 1 || rep.Keys != 2 || rep.Failed != 0 {
		t.Fatalf("retention: %+v %v", rep, err)
	}
	for _, f := range []string{"demo-1.0.tar.gz", "demo-1.0-py3-none-any.whl"} {
		if _, ok := g.held("files/demo/" + f); ok {
			t.Errorf("%s is still there", f)
		}
	}

	// A release of more than 10,000 files is refused whole.
	for i := 0; i < maxProjectFiles+1; i++ {
		if err := g.ix.Upsert(indexRow("tools", fmt.Sprintf("files/big/big-1.0-%d-py3-none-any.whl", i), "1.0")); err != nil {
			t.Fatal(err)
		}
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "big==1", "legal"); !errors.Is(err, ErrTooManyFiles) {
		t.Fatalf("hold of a release past the bound: %v", err)
	}
}

// A file whose SameFile names another key of its package is refused under
// the package lock, before its check, whatever the repo allows: a stored
// one as a *SameFileError that is ErrExists, a deleted one as one that is
// ErrTombstone, each audited as a refused publish that names the other key
// (Plan Q ruling Q28). Keys of other projects, and the key itself, are not
// asked about; nothing is published while the index is being built.
func TestPublishRefusesTheSameFileUnderAnotherName(t *testing.T) {
	g := pypiRig(t, func(r *config.Repo) { r.Overwrite = true })
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-2.0.tar.gz", "2.0")
	g.mustPublishPyPI("demox", "demox-3.0.tar.gz", "3.0")
	if err := g.svc.Delete(ctx, ci, g.repo, "files/demo/demo-2.0.tar.gz", store.TombstoneDelete); err != nil {
		t.Fatal(err)
	}
	// same says that every key holding the version of the upload is its
	// file, as the pypi format's identity does for 1.0 and 1.0.0.
	upload := func(file, version string, same func(string) bool) (Upload, *[]string) {
		asked := &[]string{}
		u := g.pypiUpload("demo", file, version, "other bytes of "+file)
		u.SameFile = func(key string) bool {
			*asked = append(*asked, key)
			return same(key)
		}
		u.Check = func(Staged) (Derived, error) {
			if !strings.HasPrefix(file, "demo-3.0") {
				t.Errorf("%s was checked", file)
			}
			return Derived{}, nil
		}
		return u, asked
	}
	contains := func(s string) func(string) bool { return func(k string) bool { return strings.Contains(k, s) } }

	g.audit.reset()
	u, asked := upload("demo-1.0.0.tar.gz", "1.0.0", contains("-1.0"))
	_, err := g.svc.Publish(ctx, u)
	var same *SameFileError
	if !errors.As(err, &same) || same.Other != "files/demo/demo-1.0.tar.gz" || same.Deleted || !errors.Is(err, ErrExists) || errors.Is(err, ErrTombstone) {
		t.Fatalf("the same file stored: %v", err)
	}
	for _, k := range *asked {
		if !strings.HasPrefix(k, "files/demo/") || k == u.Key {
			t.Errorf("asked about %s", k)
		}
	}
	if _, ok := g.held(u.Key); ok {
		t.Fatal("published")
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "same file" ||
		calls[0].detail["other"] != "files/demo/demo-1.0.tar.gz" || calls[0].key != u.Key {
		t.Fatalf("audit %+v", calls)
	}

	u, _ = upload("demo-2.0.0.tar.gz", "2.0.0", contains("-2.0"))
	_, err = g.svc.Publish(ctx, u)
	if !errors.As(err, &same) || same.Other != "files/demo/demo-2.0.tar.gz" || !same.Deleted || !errors.Is(err, ErrTombstone) || errors.Is(err, ErrExists) {
		t.Fatalf("the same file deleted: %v", err)
	}
	if calls := g.audit.recorded(); calls[len(calls)-1].detail["reason"] != "same file deleted" {
		t.Fatalf("audit %+v", calls[len(calls)-1])
	}

	// Another file of the project, and one whose identity is only the key's
	// own, are published.
	u, _ = upload("demo-3.0.tar.gz", "3.0", contains("-3.0"))
	if _, err := g.svc.Publish(ctx, u); err != nil {
		t.Fatalf("another file: %v", err)
	}

	g.svc.d.Index = notReady{g.ix}
	u, _ = upload("demo-4.0.tar.gz", "4.0", contains("-4.0"))
	if _, err := g.svc.Publish(ctx, u); !errors.Is(err, ErrIndexNotReady) {
		t.Fatalf("while the index is built: %v", err)
	}
}

// A file published into a release takes the release's yank and hold (Plan
// Q ruling Q31): yanked with the release's reason, time and actor when all
// its files are, held with its hold when any is, each said in the publish's
// audit record; a release only partly yanked yanks nothing new, and a
// restore keeps its own record.
func TestPublishIntoAReleaseInheritsItsYankAndHold(t *testing.T) {
	g := pypiRig(t)
	g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
	g.mustPublishPyPI("demo", "demo-2.0.tar.gz", "2.0")
	g.mustPublishPyPI("demo", "demo-2.0-py3-none-any.whl", "2.0")
	yankedAt := g.clock.now().Add(time.Hour)
	g.clock.advance(time.Hour)
	if err := g.svc.Yank(ctx, admin, g.repo, "demo==1.0", "CVE-2026-1234"); err != nil {
		t.Fatal(err)
	}
	if err := g.svc.Hold(ctx, admin, g.repo, "demo==1.0", "legal"); err != nil {
		t.Fatal(err)
	}
	g.clock.advance(time.Hour)
	g.audit.reset()
	m := g.mustPublishPyPI("demo", "demo-1.0.0-py3-none-any.whl", "1.0.0")
	if r := m.Record; r.State != store.StateYanked || r.StateReason != "CVE-2026-1234" || r.StateBy != "alice" || !r.StateAt.Equal(yankedAt) ||
		r.Hold == nil || r.Hold.Reason != "legal" || r.Hold.By != "alice" || !r.Hold.At.Equal(yankedAt) || r.Version != "1.0.0" {
		t.Fatalf("the new file's record %+v (hold %+v)", r, r.Hold)
	}
	if row, _, _ := g.ix.Get("tools", store.HostedUpstream, "files/demo/demo-1.0.0-py3-none-any.whl"); row.State != store.StateYanked || row.Hold != "legal" {
		t.Errorf("row %+v", row)
	}
	calls := g.audit.recorded()
	if len(calls) != 1 || calls[0].detail["inherited_state"] != store.StateYanked || calls[0].detail["inherited_hold"] != "legal" {
		t.Fatalf("audit %+v", calls)
	}
	u, err := (pypiUnits{g.ix}).Unit(ctx, g.repo, "demo==1.0")
	if err != nil || u.State != store.StateYanked || u.Protected != "hold: legal" || len(u.Keys) != 2 {
		t.Fatalf("unit %+v %v", u, err)
	}

	// Partly yanked: nothing new is yanked; nothing held: nothing is.
	if err := g.eng.UpdateHosted(ctx, g.id("files/demo/demo-2.0.tar.gz"), func(m *store.Meta) error {
		m.Record.State = store.StateYanked
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	m = g.mustPublishPyPI("demo", "demo-2.0-py2-none-any.whl", "2.0")
	if m.Record.State != "" || m.Record.Hold != nil {
		t.Fatalf("a file of a release partly yanked: %+v", m.Record)
	}
	if calls := g.audit.recorded(); calls[0].detail["inherited_state"] != nil || calls[0].detail["inherited_hold"] != nil {
		t.Fatalf("audit %+v", calls)
	}
}

// Other bytes under the name of a held file, in a repo that does not allow
// overwriting, are refused as existing, PyPI's "File already exists", not
// as held (Plan Q final review M3): no upload could replace the file held
// or not, and twine and uv recognise the first. Under overwrite, the hold
// is what refuses.
func TestOtherBytesOverAHeldFileAreRefusedAsExisting(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		g := pypiRig(t, func(r *config.Repo) { r.Overwrite = overwrite })
		g.mustPublishPyPI("demo", "demo-1.0.tar.gz", "1.0")
		if err := g.svc.Hold(ctx, admin, g.repo, "demo==1.0", "legal"); err != nil {
			t.Fatal(err)
		}
		g.audit.reset()
		_, err := g.svc.Publish(ctx, g.pypiUpload("demo", "demo-1.0.tar.gz", "1.0", "other bytes"))
		calls := g.audit.recorded()
		if overwrite {
			if !errors.Is(err, ErrHeld) || len(calls) != 1 || calls[0].detail["reason"] != "held" {
				t.Errorf("overwrite: %v, audit %+v; want held", err, calls)
			}
			continue
		}
		if !errors.Is(err, ErrExists) || errors.Is(err, ErrHeld) || len(calls) != 1 || calls[0].detail["reason"] != "exists" {
			t.Errorf("no overwrite: %v, audit %+v; want exists", err, calls)
		}
	}
}
