package rpm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The repomd.xml of every preset (fetched on 2026-09-26, testdata/repomd):
// each names a primary index by sha256, and every <data> entry is kept,
// with its type, its cleaned href and its checksum (rpm spec §4.2).
func TestRepomdOfThePresets(t *testing.T) {
	files, err := filepath.Glob("testdata/repomd/*.xml")
	if err != nil || len(files) != 14 {
		t.Fatalf("%d samples: %v", len(files), err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		tb, cost, skipped, err := parseRepomd(strings.NewReader(string(b)))
		if err != nil || skipped != 0 {
			t.Fatalf("%s: %v, %d skipped", f, err, skipped)
		}
		if n := strings.Count(string(b), "<data "); len(tb.data) != n || cost <= 0 {
			t.Errorf("%s: %d entries of %d, cost %d", f, len(tb.data), n, cost)
		}
		p := tb.primary
		if p == nil || p.typ != "primary" || p.sum.algo != algoSHA256 || len(p.sum.hex) != 64 ||
			!strings.HasPrefix(p.href, "repodata/") || !strings.Contains(p.href, "primary.xml") || tb.data[p.href] != *p {
			t.Errorf("%s: primary %+v", f, p)
		}
		for href, e := range tb.data {
			if e.size <= 0 {
				t.Errorf("%s: %s has no size", f, href)
			}
		}
	}
}

// An entry's checksum is sha256, sha512 or sha1 ("sha" in createrepo's old
// spelling), in any case; one of another type, a location that climbs above
// the root, an absolute one, one with xml:base or none at all is left out
// and counted (rpm spec §4.2).
func TestRepomdEntries(t *testing.T) {
	x := repomdXML("1",
		dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"},
		dataFile{typ: "filelists", href: "repodata/./f.xml.gz", body: "f", sumType: "sha512", sum: strings.Repeat("AB", 64)},
		dataFile{typ: "other", href: "repodata/o.xml.gz", body: "o", sumType: "sha", sum: strings.Repeat("0", 40)},
		dataFile{typ: "group", href: "repodata/g.xml", body: "g", sumType: "sha1", sum: strings.Repeat("1", 40)},
		dataFile{typ: "md5", href: "repodata/m.xml", body: "m", sumType: "md5", sum: strings.Repeat("2", 32)},
		dataFile{typ: "short", href: "repodata/s.xml", body: "s", sum: "abc"},
		dataFile{typ: "up", href: "../x/repodata/u.xml", body: "u"},
		dataFile{typ: "abs", href: "/repodata/a.xml", body: "a"},
		dataFile{typ: "url", href: "https://elsewhere/repodata/a.xml", body: "a"},
		dataFile{typ: "based", href: "repodata/b.xml", body: "b", base: "https://elsewhere/"},
	) + ""
	x = strings.Replace(x, "</repomd>", "<data type=\"nolocation\"><checksum type=\"sha256\">"+hexSum("n")+"</checksum></data></repomd>", 1)
	tb, _, skipped, err := parseRepomd(strings.NewReader(x))
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 7 || len(tb.data) != 4 {
		t.Fatalf("%d skipped, %d kept: %v", skipped, len(tb.data), tb.data)
	}
	for href, want := range map[string]checksum{
		"repodata/p.xml.gz": {algoSHA256, hexSum("p")},
		"repodata/f.xml.gz": {algoSHA512, strings.Repeat("ab", 64)},
		"repodata/o.xml.gz": {algoSHA1, strings.Repeat("0", 40)},
		"repodata/g.xml":    {algoSHA1, strings.Repeat("1", 40)},
	} {
		if tb.data[href].sum != want {
			t.Errorf("%s: %+v, want %+v", href, tb.data[href].sum, want)
		}
	}
	if tb.primary == nil || tb.primary.href != "repodata/p.xml.gz" || tb.primary.sum.String() != "sha256:"+hexSum("p") {
		t.Errorf("primary %+v", tb.primary)
	}
	// <size> is the file's (not <open-size>, not zchunk's <header-size>);
	// one that does not read, or is not positive, is none.
	for in, want := range map[string]int64{"1": 1, " 42 ": 42, "-3": 0, "x": 0, "0": 0} {
		x := strings.Replace(repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.zck", body: "p"}),
			"<size>1</size>", "<header-size>7</header-size><open-size>9</open-size><size>"+in+"</size>", 1)
		tb, _, _, err := parseRepomd(strings.NewReader(x))
		if err != nil || tb.data["repodata/p.xml.zck"].size != want {
			t.Errorf("<size>%s</size>: %+v, %v, want %d", in, tb.data["repodata/p.xml.zck"], err, want)
		}
	}
	// A repomd.xml that names no primary index is a table all the same.
	tb, _, _, err = parseRepomd(strings.NewReader(repomdXML("1", dataFile{typ: "other", href: "repodata/o.xml", body: "o"})))
	if err != nil || tb.primary != nil || len(tb.data) != 1 {
		t.Errorf("no primary: %+v, %v", tb, err)
	}
}

// repomd.xml is read over at most 1 MiB (rpm spec §4.2); a larger one, one
// that does not parse, one that is not a repomd.xml, one nested past the
// depth bound or with a token past the token bound fails whole.
func TestRepomdRefused(t *testing.T) {
	big := repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"})
	big = strings.Replace(big, "<revision>", "<revision>"+strings.Repeat("1 ", maxRepomd/2), 1)
	deep := "<repomd>" + strings.Repeat("<a>", maxDepth) + strings.Repeat("</a>", maxDepth) + "</repomd>"
	for name, c := range map[string]struct {
		text string
		want error
	}{
		"larger than 1 MiB": {big, errRepomdTooLarge},
		"not XML":           {"not xml at all", nil},
		"cut":               {"<repomd><data type=\"primary\">", nil},
		"another document":  {"<metadata/>", nil},
		"two documents":     {"<repomd/><repomd/>", nil},
		"too deep":          {deep, errDepth},
		"long token":        {"<repomd><revision>" + strings.Repeat("1", maxToken+1) + "</revision></repomd>", errToken},
		"unknown entity":    {"<repomd><revision>&bogus;</revision></repomd>", nil},
	} {
		_, _, _, err := parseRepomd(strings.NewReader(c.text))
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// Exactly the bound is read.
	ok := repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"})
	pad := strings.Repeat("<x/>", (maxRepomd-len(ok))/4)
	ok = strings.Replace(ok, "<revision>", pad+strings.Repeat(" ", (maxRepomd-len(ok))%4)+"<revision>", 1)
	if len(ok) != maxRepomd {
		t.Fatalf("%d bytes", len(ok))
	}
	if _, _, _, err := parseRepomd(strings.NewReader(ok)); err != nil {
		t.Errorf("a repomd.xml of exactly 1 MiB: %v", err)
	}
}
