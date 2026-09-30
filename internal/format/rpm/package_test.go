package rpm

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/zone33hq/kissmirror/internal/format"
)

// PackageName cuts a file name before <version>-<release>.<arch>.rpm (rpm
// spec §6): a version and a release hold no "-", so the name keeps every
// "-" before them.
func TestCutName(t *testing.T) {
	for file, want := range map[string]string{
		"bash-5.1.8-9.el9.x86_64.rpm":                     "bash",
		"python3-libs-3.9.18-1.el9.x86_64.rpm":            "python3-libs",
		"bash-5.1.8-9.el9.src.rpm":                        "bash",
		"7zip-25.01-8.amzn2023.0.1.x86_64.rpm":            "7zip",
		"docker-ce-28.4.0-1.el9.x86_64.rpm":               "docker-ce",
		"postgresql17-server-17.6-1PGDG.rhel9.x86_64.rpm": "postgresql17-server",
		"epel-release-latest-9.noarch.rpm":                "epel-release",
		"x-1-1.noarch.rpm":                                "x",
		"bash-5.1.8.x86_64.rpm":                           "",
		"bash.x86_64.rpm":                                 "",
		"-1-1.noarch.rpm":                                 "",
		"bash-1-.x86_64.rpm":                              "",
		"bash-1-1..rpm":                                   "",
		"bash-1-1.rpm":                                    "",
		"repomd.xml":                                      "",
	} {
		if got := cutName(file); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
}

// For a key a held table lists, PackageName is the table's name; for any
// other package key, the cut; for a key that is not a package file,
// nothing.
func TestPackageName(t *testing.T) {
	g := newRig(t, rigOptions{})
	// An entry whose name the cut gets wrong: a release with a "-" in it,
	// which RPM releases do not have, but an index may say.
	odd := rpmPkg{name: "km-odd", version: "2", release: "0-1", arch: "noarch", body: "odd"}
	d := g1()
	d.pkgs = append(d.pkgs, odd)
	b := g.up().publish(t, d)
	if got := g.fmt.PackageName(pkgPath(d, odd)); got != "km-odd-2" {
		t.Fatalf("before any table: %q", got)
	}
	g.makecache(d, b)
	g.want(pkgPath(d, helloR1), http.StatusOK, "", "") // reads the table
	for key, want := range map[string]string{
		pkgPath(d, odd):     "km-odd",
		pkgPath(d, helloR1): "km-hello",
		baseOS + "Packages/k/km-new-1-1.noarch.rpm":                "km-new",
		"9/AppStream/x86_64/os/Packages/k/km-odd-2-0-1.noarch.rpm": "km-odd-2",
		baseOS + repomdRel:    "",
		b.primary:             "",
		"RPM-GPG-KEY-Rocky-9": "",
		baseOS:                "",
	} {
		if got := g.fmt.PackageName(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	// A format built without anything is still a format.
	if got := New(format.Deps{}).PackageName(pkgPath(d, helloR1)); got != "km-hello" {
		t.Errorf("a bare format: %q", got)
	}
}

// packageName runs on every package request, hits included: with the
// registry full, it looks at the roots above the key only.
func BenchmarkPackageName(b *testing.B) {
	f := &Format{gens: newRegistry(), lookups: newLookups(1 << 20)}
	for i := range maxRoots {
		f.gens.note(genKey{repo: "rocky", upstream: "up", root: fmt.Sprintf("9.%d/BaseOS/x86_64/os/", i)}, fmt.Sprint(i))
	}
	p := "9.7/BaseOS/x86_64/os/Packages/b/bash-5.1.8-9.el9.x86_64.rpm"
	b.ResetTimer()
	for range b.N {
		if f.packageName(p) != "bash" {
			b.Fatal("name")
		}
	}
}
