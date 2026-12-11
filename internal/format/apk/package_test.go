package apk

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/zone33hq/kissmirror/internal/format"
)

// PackageName cuts a file name before -<version>-r<n>.apk (apk spec §6);
// an apk version has no "-", so the name keeps every "-" before it.
func TestCutName(t *testing.T) {
	for file, want := range map[string]string{
		"busybox-1.37.0-r20.apk":            "busybox",
		"py3-km-tools-2.0_rc1-r3.apk":       "py3-km-tools",
		"wolfi-baselayout-20230201-r18.apk": "wolfi-baselayout",
		"font-noto-cjk-2.004-r0.apk":        "font-noto-cjk",
		"lua5.4-lzlib-0.4.3-r2.apk":         "lua5.4-lzlib",
		"x-1-r0.apk":                        "x",
		"busybox-1.37.0.apk":                "",
		"busybox-r1.apk":                    "",
		"-1.0-r0.apk":                       "",
		"busybox-1.37.0-r.apk":              "",
		"busybox-1.37.0-rc.apk":             "",
		"APKINDEX.tar.gz":                   "",
	} {
		if got := cutName(file); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
}

// For a key a held table lists, PackageName is the table's P; for any
// other package key, the cut; for a key that is not a package file,
// nothing.
func TestPackageName(t *testing.T) {
	g := newRig(t, rigOptions{})
	// An entry whose name the cut gets wrong: a V with a "-" in it, which
	// apk versions do not have, but an index may say.
	odd := pkg{name: "km-odd", version: "2-0-r0", arch: "x86_64", body: "odd"}
	d := g1()
	d.pkgs = append(d.pkgs, odd)
	g.up().publish(t, d)
	if got := g.fmt.PackageName(file(d, odd)); got != "km-odd-2" {
		t.Fatalf("before any table: %q", got)
	}
	g.update(d)
	g.want(file(d, helloR0), http.StatusOK, "", "") // reads the table
	for key, want := range map[string]string{
		file(d, odd):                          "km-odd",
		file(d, helloR0):                      "km-hello",
		"v3.24/main/x86_64/km-new-1-r0.apk":   "km-new",
		"v3.23/main/x86_64/km-odd-2-0-r0.apk": "km-odd-2",
		indexPath(mainDir):                    "",
		"wolfi-signing.rsa.pub":               "",
		"v3.24/main/x86_64/":                  "",
	} {
		if got := g.fmt.PackageName(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	// A format built without anything is still a format.
	if got := New(format.Deps{}).PackageName(file(d, helloR0)); got != "km-hello" {
		t.Errorf("a bare format: %q", got)
	}
}

// The registry's entries by directory follow every change of the registry:
// a note, a drop, a mark taken back, an eviction past maxDirs.
func TestRegistryByDir(t *testing.T) {
	g := newRegistry()
	key := func(i int, up string) genKey {
		return genKey{repo: "alpine", upstream: up, dir: fmt.Sprintf("d%d", i)}
	}
	for i := range maxDirs {
		g.note(key(i, "a"), fmt.Sprint(i))
	}
	g.note(key(0, "b"), "b0") // past maxDirs: the oldest, d0 of a, goes
	g.drop(key(1, "a"))
	g.mark(key(2, "b"))
	g.unmark(key(2, "b"))
	g.mark(key(3, "b"))
	for i := range maxDirs {
		var want []string
		for k, l := range g.dirs {
			if k.dir == fmt.Sprintf("d%d", i) {
				want = append(want, l.sums...)
			}
		}
		if got := g.inDir(fmt.Sprintf("d%d", i)); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Fatalf("d%d: %v, want %v", i, got, want)
		}
	}
	n := 0
	for _, m := range g.byDir {
		n += len(m)
	}
	if n != len(g.dirs) || len(g.dirs) != maxDirs || g.byDir["d1"] != nil {
		t.Errorf("%d entries by directory, %d in all", n, len(g.dirs))
	}
}

// Two index requests for a directory not known yet each mark it, and the
// mark stays until both are taken back (apk spec §4.2): one whose serve
// failed does not unmark it under the other, whose serve from the same
// upstream is still streaming.
func TestConcurrentMarks(t *testing.T) {
	g := newRegistry()
	k := genKey{repo: "alpine", upstream: "up", dir: "d"}
	if !g.mark(k) {
		t.Fatal("the first mark of an unknown entry was not made")
	}
	if !g.mark(k) {
		t.Fatal("a second mark of an unconfirmed entry was not made")
	}
	g.unmark(k) // the first serve failed
	if !g.known(k) {
		t.Fatal("a failed serve took back the mark of one still streaming")
	}
	g.unmark(k)
	if g.known(k) {
		t.Fatal("both marks taken back, the entry stays")
	}
	g.mark(k)
	g.mark(k)
	g.served(k) // one serve came from that upstream
	g.unmark(k)
	if !g.known(k) || g.mark(k) {
		t.Error("a confirmed entry was taken back, or marked again")
	}
}

// packageName runs on every package request, hits included: with the
// registry full, it must not scan every directory (apk spec §6).
func BenchmarkPackageName(b *testing.B) {
	f := &Format{gens: newRegistry(), lookups: newLookups(1 << 20)}
	for i := range maxDirs {
		k := genKey{repo: "alpine", upstream: "up", dir: fmt.Sprintf("v3.%d/main/x86_64", i)}
		f.gens.note(k, fmt.Sprint(i))
	}
	l := classify("v3.7/main/x86_64/busybox-1.37.0-r20.apk")
	b.ResetTimer()
	for range b.N {
		if f.packageName(l) != "busybox" {
			b.Fatal("name")
		}
	}
}
