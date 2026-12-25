package pypi

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestParseHTMLReadsAnchors(t *testing.T) {
	base := mustURL(t, "https://nexus.example/repository/pypi/simple/requests/")
	body := []byte(`<!DOCTYPE html>
<html><head><meta name="pypi:repository-version" content="1.0"><title>Links for requests</title></head>
<body>
<h1>Links for requests</h1>
<!-- <a href="commented-out.whl">never</a> -->
<a href="../../packages/requests-2.32.3-py3-none-any.whl#sha256=aa" data-requires-python="&gt;=3.8" data-core-metadata="sha256=bb">requests-2.32.3-py3-none-any.whl</a><br/>
<A HREF='requests-2.31.0.tar.gz#md5=cc' DATA-YANKED='broken' data-gpg-sig="true">requests-2.31.0.tar.gz</A><br/>
<a href=requests-2.30.0.tar.gz data-dist-info-metadata>requests-2.30.0.tar.gz</a><br/>
<a>no href at all</a>
</body></html>`)
	p, err := ParseHTML(body, base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Meta.APIVersion != "1.0" {
		t.Errorf("repository version = %q", p.Meta.APIVersion)
	}
	if len(p.Files) != 3 {
		t.Fatalf("files: %d, %+v", len(p.Files), p.Files)
	}
	f := p.Files[0]
	if f.URL != "https://nexus.example/repository/pypi/packages/requests-2.32.3-py3-none-any.whl" {
		t.Errorf("relative link not resolved: %q", f.URL)
	}
	if f.Hashes["sha256"] != "aa" {
		t.Errorf("fragment hash: %+v", f.Hashes)
	}
	if f.RequiresPython != ">=3.8" {
		t.Errorf("entity not decoded: %q", f.RequiresPython)
	}
	if f.CoreMetadata == nil || f.CoreMetadata.Hashes["sha256"] != "bb" {
		t.Errorf("core metadata: %+v", f.CoreMetadata)
	}
	// Upper-case tags and attributes, single quotes.
	y := p.Files[1]
	if !y.Yanked || y.YankedReason != "broken" || y.Hashes["md5"] != "cc" {
		t.Errorf("second anchor: %+v", y)
	}
	if y.GPGSig == nil || !*y.GPGSig {
		t.Errorf("gpg-sig: %v", y.GPGSig)
	}
	// An unquoted href, and a bare data-dist-info-metadata.
	u := p.Files[2]
	if u.URL != "https://nexus.example/repository/pypi/simple/requests/requests-2.30.0.tar.gz" {
		t.Errorf("unquoted href: %q", u.URL)
	}
	if u.CoreMetadata == nil || len(u.CoreMetadata.Hashes) != 0 {
		t.Errorf("bare attribute: %+v", u.CoreMetadata)
	}
}

func TestParseHTMLHonoursBaseHref(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	body := []byte(`<html><head><base href="https://files.example/x/"></head><body>
<a href="x-1.whl">x-1.whl</a></body></html>`)
	p, err := ParseHTML(body, base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files[0].URL != "https://files.example/x/x-1.whl" {
		t.Errorf("base href ignored: %q", p.Files[0].URL)
	}
}

func TestParseHTMLTakesTheFilenameFromTheURLWhenTheAnchorIsEmpty(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	p, err := ParseHTML([]byte(`<a href="/d/x-1.whl#sha256=aa"></a>`), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Filename != "x-1.whl" {
		t.Fatalf("files: %+v", p.Files)
	}
}

func TestParseHTMLDecodesEntities(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	body := []byte(`<a href="a&amp;b.whl" data-requires-python="&gt;=3.8,&lt;4 &quot;x&quot; &#39;y&#39; &#x41;&#66;&unknown;">a&amp;b.whl</a>`)
	p, err := ParseHTML(body, base)
	if err != nil {
		t.Fatal(err)
	}
	f := p.Files[0]
	if f.Filename != "a&b.whl" {
		t.Errorf("text entity: %q", f.Filename)
	}
	if want := `>=3.8,<4 "x" 'y' AB&unknown;`; f.RequiresPython != want {
		t.Errorf("attribute entities: %q, want %q", f.RequiresPython, want)
	}
	if !strings.Contains(f.URL, "a&b.whl") {
		t.Errorf("href entity: %q", f.URL)
	}
}

func TestParseHTMLSurvivesRubbish(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	for _, body := range []string{
		"", "<", "<a", "<a href", "<a href=", `<a href="`, "<!--", "<!-- unterminated",
		"< a href=x>y</a>", "<a href=x", "</a>", "<a href='x' >text", "<a//href=x>y</a>",
		"<a href=x =>y</a>", "&", "&#;", "&#x;", "&#999999999;", "&#xD800;",
	} {
		if _, err := ParseHTML([]byte(body), base); err != nil {
			t.Errorf("ParseHTML(%q): %v", body, err)
		}
	}
}

func TestDecodeEntities(t *testing.T) {
	cases := map[string]string{
		"":             "",
		"plain":        "plain",
		"&amp;":        "&",
		"&AMP;":        "&",
		"&lt;&gt;":     "<>",
		"&quot;&#39;":  `"'`,
		"&apos;":       "'",
		"&#65;":        "A",
		"&#x41;":       "A",
		"&#X41;":       "A",
		"a & b":        "a & b",
		"&notanentity": "&notanentity",
		"&#0;":         "&#0;",
		"&#xD800;":     "&#xD800;",
	}
	for in, want := range cases {
		if got := decodeEntities(in); got != want {
			t.Errorf("decodeEntities(%q) = %q, want %q", in, got, want)
		}
	}
}

// An anchor whose href is only a fragment or only a query is not a file: it
// resolves to the page's own URL, passes the host check of Filter, and would
// be downloaded as a distribution file on the first miss.
func TestAnchorsWithoutAFileURLAreDropped(t *testing.T) {
	base := mustURL(t, "https://nexus.example/repository/pypi/simple/requests/")
	body := `<a href="#sha256=aa">fragment-1.whl</a>
<a href="?x=1">query-1.whl</a>
<a href="">empty-1.whl</a>
<a href="./">self-1.whl</a>
<a href="../../packages/real-1.whl#sha256=bb">real-1.whl</a>`
	p, err := ParseHTML([]byte(body), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Filename != "real-1.whl" {
		for _, f := range p.Files {
			t.Logf("kept %s -> %s", f.Filename, f.URL)
		}
		t.Fatalf("kept %d files, want only the anchor with a URL of its own", len(p.Files))
	}
}

// A <base href> moves where relative links resolve, not which URL is the page:
// an anchor that leads back to the page through the base, or names the page
// by its absolute URL, is still the page and not a file.
func TestAnchorsBackToThePageThroughABaseHrefAreDropped(t *testing.T) {
	base := mustURL(t, "https://nexus.example/repository/pypi/simple/requests/")
	body := `<base href="https://nexus.example/repository/pypi/packages/">
<a href="../simple/requests/">relative-1.whl</a>
<a href="https://nexus.example/repository/pypi/simple/requests/#sha256=aa">absolute-1.whl</a>
<a href="https://NEXUS.example/repository/pypi/simple/requests/">upper-1.whl</a>
<a href="real-1.whl#sha256=bb">real-1.whl</a>`
	p, err := ParseHTML([]byte(body), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Filename != "real-1.whl" {
		for _, f := range p.Files {
			t.Logf("kept %s -> %s", f.Filename, f.URL)
		}
		t.Fatalf("kept %d files, want only the anchor with a URL of its own", len(p.Files))
	}
}

// A run of ampersands must not cost a scan to the end of the page for each
// one: the entity decoder looks only as far as a reference can reach.
func TestARunOfAmpersandsIsLinear(t *testing.T) {
	body := "<a href=\"x-1.0.whl\">" + strings.Repeat("&", 1<<20) + "</a>"
	base, _ := url.Parse("https://up.example/simple/x/")
	start := time.Now()
	p, err := ParseHTML([]byte(body), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 {
		t.Fatalf("%d files", len(p.Files))
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("1 MiB of & took %s", d)
	}
}
