package apk

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	busy  = pkg{name: "km-busy", version: "1.37.0-r20", arch: "x86_64", body: "KM-APK-OK busy"}
	tools = pkg{name: "py3-km-tools", version: "2.0_rc1-r3", arch: "x86_64", body: "KM-APK-OK tools"}
)

func parse(t *testing.T, b []byte) (table, int) {
	t.Helper()
	tb, _, unusable, err := parseIndex(bytes.NewReader(b), 0, 64<<20)
	if err != nil {
		t.Fatal(err)
	}
	return tb, unusable
}

func TestIndexReader(t *testing.T) {
	for _, c := range []struct {
		name string
		o    indexOpts
	}{
		{"signed RSA, as Alpine", indexOpts{sig: "RSA"}},
		{"signed RSA256, as Wolfi", indexOpts{sig: "RSA256"}},
		{"unsigned, one member", indexOpts{}},
		{"CRLF", indexOpts{sig: "RSA", crlf: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tb, unusable := parse(t, apkindex(t, c.o, hello, busy, tools))
			if unusable != 0 || len(tb) != 3 {
				t.Fatalf("%d entries, %d unusable: %v", len(tb), unusable, tb)
			}
			for _, p := range []pkg{hello, busy, tools} {
				b := p.build(t)
				e, ok := tb[p.file()]
				if !ok {
					t.Fatalf("%s is not listed: %v", p.file(), slices.Sorted(maps.Keys(tb)))
				}
				if e.name != p.name || e.arch != p.arch || e.size != int64(len(b.bytes)) || e.sum != b.sum() {
					t.Errorf("%s: %+v", p.file(), e)
				}
			}
		})
	}
}

// A stanza without S, or with a C other than a Q1, is kept out of the
// table and counted (apk spec §4.3): its file is then proxied (§4.4 step 5).
// Fields the reader does not keep, and lines it does not know, change
// nothing.
func TestIndexReaderUnusableStanzas(t *testing.T) {
	extra := "C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:no-size\nV:1-r0\nA:x86_64\n\n" +
		"C:d41d8cd98f00b204e9800998ecf8427e\nP:md5-form\nV:1-r0\nA:x86_64\nS:10\n\n" +
		"C:Q2AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:another-q\nV:1-r0\nA:x86_64\nS:10\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:bad-size\nV:1-r0\nA:x86_64\nS:ten\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nV:1-r0\nA:x86_64\nS:10\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:no-arch\nV:1-r0\nS:10\nx:an unknown field\nnot a field at all\n\n\n\n" +
		"C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=\nP:last\nV:2-r0\nA:noarch\nS:11\nD:" + strings.Repeat("so:libx.so.1 ", 2000)
	tb, unusable := parse(t, apkindex(t, indexOpts{sig: "RSA", extra: extra}, hello))
	if unusable != 5 {
		t.Errorf("%d unusable stanzas, want 5", unusable)
	}
	for _, name := range []string{"km-hello-1.0-r0.apk", "no-arch-1-r0.apk", "last-2-r0.apk"} {
		if _, ok := tb[name]; !ok {
			t.Errorf("%s is not listed", name)
		}
	}
	if len(tb) != 3 {
		t.Errorf("%d entries: %v", len(tb), tb)
	}
	if e := tb["last-2-r0.apk"]; e.size != 11 || e.arch != "noarch" {
		t.Errorf("the stanza after a long line: %+v", e)
	}
}

func TestIndexReaderRefuses(t *testing.T) {
	good := apkindex(t, indexOpts{sig: "RSA"}, hello)
	for _, c := range []struct {
		name string
		b    []byte
		want error
	}{
		{"not gzip", []byte("C:Q1...\n"), nil},
		{"no APKINDEX", gz(t, tarStream(t, tarFile{"DESCRIPTION", "x"})), errNoAPKINDEX},
		{"a signature alone", gz(t, tarStream(t, tarFile{".SIGN.RSA.k.rsa.pub", "x"})), errNoAPKINDEX},
		{"cut in the middle", good[:len(good)-30], nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, _, _, err := parseIndex(bytes.NewReader(c.b), 0, 64<<20)
			if err == nil {
				t.Fatal("read")
			}
			if c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
		})
	}
}

// An index that inflates past 16 times the budget, 1 MiB at least, is not a
// lookup source (apk spec §4.3): a small index of garbage cannot be made to
// inflate without end.
func TestIndexReaderBound(t *testing.T) {
	filler := strings.Repeat("x:padding that compresses well\n", (2<<20)/31)
	big := indexOf(t, "RSA", hello.stanza(t)+filler)
	if len(big) > 1<<16 {
		t.Fatalf("the test index is %d bytes compressed", len(big))
	}
	if _, _, _, err := parseIndex(bytes.NewReader(big), 0, 1024); !errors.Is(err, errIndexTextBound) {
		t.Errorf("past the bound: %v", err)
	}
	if _, _, _, err := parseIndex(bytes.NewReader(big), 0, 1<<20); err != nil {
		t.Errorf("within the bound: %v", err)
	}
	if indexTextBound(64<<20) != 1<<30 || indexTextBound(1) != 1<<20 || indexTextBound(1<<62) <= 0 {
		t.Errorf("bounds %d %d %d", indexTextBound(64<<20), indexTextBound(1), indexTextBound(1<<62))
	}
}

// Entries stop being added once the table costs more than the budget: the
// table is then used by the lookup that read it and not kept.
func TestIndexReaderBudget(t *testing.T) {
	var many []pkg
	for _, v := range []string{"1-r0", "2-r0", "3-r0", "4-r0", "5-r0", "6-r0"} {
		many = append(many, pkg{name: "km-many", version: v, arch: "x86_64", body: v})
	}
	b := apkindex(t, indexOpts{sig: "RSA"}, many...)
	all, cost, _, err := parseIndex(bytes.NewReader(b), 0, 1<<20)
	if err != nil || len(all) != 6 {
		t.Fatalf("%d entries, %v", len(all), err)
	}
	per := cost / 6
	some, over, _, err := parseIndex(bytes.NewReader(b), 0, 2*per)
	if err != nil {
		t.Fatal(err)
	}
	if len(some) != 3 || over <= 2*per {
		t.Errorf("a budget of two entries: %d entries, cost %d of %d", len(some), over, 2*per)
	}
}

// A GNU sparse APKINDEX with a huge realsize would read for years without bound
// if parseStanzas did not limit what it reads from the tar entry. The fix makes
// it quickly return errIndexTextBound (apk spec §4.3).
func TestIndexReaderRefusesSparseAPKINDEX(t *testing.T) {
	// Sparse APKINDEX with 64 GiB realsize, compressed to ~520 bytes.
	idx := gz(t, gnuSparse("APKINDEX", 1<<36))

	done := make(chan error, 1)
	go func() {
		_, _, _, err := parseIndex(bytes.NewReader(idx), 0, 1<<16)
		done <- err
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted a sparse APKINDEX")
		}
		if !errors.Is(err, errIndexTextBound) {
			t.Errorf("got %v, want errIndexTextBound", err)
		}
	case <-ctx.Done():
		t.Errorf("parseIndex still running after 5s on a sparse APKINDEX")
	}
}
