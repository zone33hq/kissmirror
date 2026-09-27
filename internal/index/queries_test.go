package index

import (
	"reflect"
	"testing"
	"time"
)

// seed fills an index with two repos. The access times are t0 plus the
// given number of hours.
func seed(t *testing.T) *Index {
	t.Helper()
	ix := newIndex(t)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	mustUpsert(t, ix,
		row("pypi", "pypi.org", "simple/requests/page", "page", "requests", 100, at(5)),
		row("pypi", "pypi.org", "files/requests/requests-2.0.whl", "file", "requests", 1000, at(1)),
		row("pypi", "pypi.org", "files/requests/requests-2.1.whl", "file", "requests", 2000, at(3)),
		row("pypi", "internal", "files/acme-lib/acme_lib-1.0.whl", "file", "acme-lib", 300, at(2)),
		row("tools", "up", "dist/Node-v20.tar.gz", "raw", "", 50000, at(4)),
	)
	if err := ix.ApplyAccess([]Access{
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.0.whl", At: at(1), Hits: 4},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.1.whl", At: at(3), Hits: 6},
		{Repo: "pypi", Upstream: "internal", Key: "files/acme-lib/acme_lib-1.0.whl", At: at(2), Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: "simple/requests/page", At: at(5), Hits: 50},
	}); err != nil {
		t.Fatal(err)
	}
	return ix
}

func keysOf(rows []Row) []string {
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	return keys
}

// Cleanup rule 1 works per repo, because unused_days is a per-repo setting.
func TestUnusedAndProxyLRU(t *testing.T) {
	ix := seed(t)
	unused, err := ix.Unused("pypi", t0.Add(150*time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"files/requests/requests-2.0.whl", "files/acme-lib/acme_lib-1.0.whl"}
	if got := keysOf(unused); !reflect.DeepEqual(got, want) {
		t.Errorf("Unused = %v, want %v", got, want)
	}
	if one, _ := ix.Unused("pypi", t0.Add(150*time.Minute), 1); len(one) != 1 {
		t.Errorf("limit: %v", keysOf(one))
	}
	// The other repo has one row, older than every pypi row.
	other, err := ix.Unused("tools", t0.Add(5*time.Hour), 10)
	if err != nil || !reflect.DeepEqual(keysOf(other), []string{"dist/Node-v20.tar.gz"}) {
		t.Errorf("tools: %v, %v", keysOf(other), err)
	}
	if none, _ := ix.Unused("nope", t0.Add(100*time.Hour), 10); len(none) != 0 {
		t.Errorf("an unknown repo: %v", keysOf(none))
	}
	lru, err := ix.ProxyLRU(3)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"files/requests/requests-2.0.whl", "files/acme-lib/acme_lib-1.0.whl", "files/requests/requests-2.1.whl"}
	if got := keysOf(lru); !reflect.DeepEqual(got, want) {
		t.Errorf("ProxyLRU = %v, want %v", got, want)
	}
}

func TestTotalsAndAggregates(t *testing.T) {
	ix := seed(t)
	total, err := ix.TotalSize()
	if err != nil || total != 53400 {
		t.Fatalf("TotalSize = %d, %v", total, err)
	}
	got, err := ix.Aggregates()
	if err != nil {
		t.Fatal(err)
	}
	// LastAccess is the latest read of any object of the repo: the page
	// read at t0+5h for pypi, the one row's t0+4h for tools.
	want := []Aggregate{
		{Repo: "pypi", Bytes: 3400, Objects: 4, Packages: 2, LastAccess: t0.Add(5 * time.Hour)},
		{Repo: "tools", Bytes: 50000, Objects: 1, Packages: 0, LastAccess: t0.Add(4 * time.Hour)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Aggregates = %+v", got)
	}
	empty := newIndex(t)
	if total, err := empty.TotalSize(); err != nil || total != 0 {
		t.Errorf("empty TotalSize = %d, %v", total, err)
	}
}

func TestNames(t *testing.T) {
	ix := seed(t)
	names, err := ix.Names("pypi")
	if err != nil || !reflect.DeepEqual(names, []string{"acme-lib", "requests"}) {
		t.Fatalf("Names = %v, %v", names, err)
	}
	if names, _ := ix.Names("tools"); len(names) != 0 {
		t.Errorf("raw has no names: %v", names)
	}
}

func TestList(t *testing.T) {
	ix := seed(t)
	all, err := ix.List("pypi", "", "", 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("all: %v, %v", keysOf(all), err)
	}
	if all[0].Upstream != "internal" {
		t.Errorf("rows are ordered by upstream, then key: %+v", all[0])
	}
	wheels, _ := ix.List("pypi", "pypi.org", "files/*.whl", 0)
	want := []string{"files/requests/requests-2.0.whl", "files/requests/requests-2.1.whl"}
	if got := keysOf(wheels); !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, want %v", got, want)
	}
	if one, _ := ix.List("pypi", "", "files/*", 1); len(one) != 1 {
		t.Errorf("limit: %v", keysOf(one))
	}
	if none, _ := ix.List("nope", "", "", 0); len(none) != 0 {
		t.Errorf("unknown repo: %v", keysOf(none))
	}
}

func TestSearch(t *testing.T) {
	ix := seed(t)
	found, err := ix.Search("node-V20", 10)
	if err != nil || len(found) != 1 || found[0].Repo != "tools" {
		t.Fatalf("by key, any case: %v, %v", keysOf(found), err)
	}
	found, _ = ix.Search("acme-lib", 10)
	if len(found) != 1 || found[0].Key != "files/acme-lib/acme_lib-1.0.whl" {
		t.Errorf("by name: %v", keysOf(found))
	}
	if found, _ := ix.Search("requests", 2); len(found) != 2 {
		t.Errorf("limit: %v", keysOf(found))
	}
	if found, _ := ix.Search("100%_nothing", 10); len(found) != 0 {
		t.Errorf("no wildcard characters: %v", keysOf(found))
	}
}

func TestTopPackages(t *testing.T) {
	ix := seed(t)
	top, err := ix.TopPackages("pypi", 10)
	if err != nil {
		t.Fatal(err)
	}
	// Page hits do not count: a download is a file.
	want := []NameHits{{Name: "requests", Hits: 10}, {Name: "acme-lib", Hits: 3}}
	if !reflect.DeepEqual(top, want) {
		t.Fatalf("TopPackages = %+v", top)
	}
	if one, _ := ix.TopPackages("pypi", 1); len(one) != 1 {
		t.Errorf("limit: %+v", one)
	}
}

// TestPageWalksEveryRowOnce is the paging the reconcile worker needs: a scan
// that writes cannot hold a cursor open, so it asks for the rows after the
// last one it saw.
func TestPageWalksEveryRowOnce(t *testing.T) {
	ix := seed(t)
	var seen []string
	var after Row
	for {
		rows, err := ix.Page(after, 2)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			break
		}
		if len(rows) > 2 {
			t.Fatalf("a page of %d rows, want at most 2", len(rows))
		}
		for _, r := range rows {
			seen = append(seen, r.Repo+"/"+r.Upstream+"/"+r.Key)
		}
		after = rows[len(rows)-1]
	}
	want := []string{
		"pypi/internal/files/acme-lib/acme_lib-1.0.whl",
		"pypi/pypi.org/files/requests/requests-2.0.whl",
		"pypi/pypi.org/files/requests/requests-2.1.whl",
		"pypi/pypi.org/simple/requests/page",
		"tools/up/dist/Node-v20.tar.gz",
	}
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("paging saw\n%v\nwant\n%v", seen, want)
	}
}

// TestPageWithoutALimitReadsEverything covers the call the admin API and the
// tests make when they want the whole table.
func TestPageWithoutALimitReadsEverything(t *testing.T) {
	ix := seed(t)
	rows, err := ix.Page(Row{}, 0)
	if err != nil || len(rows) != 5 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
}
