package pypi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

func TestRenderJSONPassesTheUpstreamDocumentThrough(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/requests/")
	body := []byte(`{
      "meta": {"api-version": "1.1"},
      "name": "requests",
      "versions": ["2.32.3"],
      "tracks": ["https://pypi.org/simple/requests/"],
      "alternate-locations": ["https://mirror.example/simple/requests/"],
      "files": [{
        "filename": "requests-2.32.3-py3-none-any.whl",
        "url": "https://pypi.example/p/requests-2.32.3-py3-none-any.whl",
        "hashes": {"sha256": "aa"},
        "size": 64928,
        "upload-time": "2024-05-29T15:37:47.123456Z",
        "provenance": "https://pypi.example/integrity/x/provenance",
        "a-field-from-a-future-pep": {"kept": true}
      }]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	out, err := RenderJSON(p, "pypi.org")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if _, ok := doc["tracks"]; ok {
		t.Error("PEP 708 tracks survived")
	}
	if _, ok := doc["alternate-locations"]; ok {
		t.Error("PEP 708 alternate-locations survived")
	}
	if doc["versions"] == nil || doc["meta"].(map[string]any)["api-version"] != "1.1" {
		t.Errorf("PEP 700 fields lost: %v", doc)
	}
	f := doc["files"].([]any)[0].(map[string]any)
	if f["url"] != "../../files/pypi.org/requests/requests-2.32.3-py3-none-any.whl#sha256=aa" {
		t.Errorf("url = %v", f["url"])
	}
	if f["a-field-from-a-future-pep"] == nil {
		t.Error("an unknown field was dropped")
	}
	if f["provenance"] != "https://pypi.example/integrity/x/provenance" {
		t.Errorf("PEP 740 provenance rewritten: %v", f["provenance"])
	}
	if f["size"] == nil || f["upload-time"] == nil {
		t.Errorf("PEP 700 file fields lost: %v", f)
	}
}

func TestRenderJSONDropsFilteredFiles(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	body := []byte(`{"files":[
      {"filename":"keep.whl","url":"https://pypi.example/keep.whl"},
      {"filename":"drop.whl","url":"https://evil.example/drop.whl"}]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	Filter(p, &config.Upstream{Name: "u", URL: "https://pypi.example/simple/"}, &config.Repo{Name: "pypi"}, nil)
	out, err := RenderJSON(p, "u")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "drop.whl") {
		t.Errorf("a filtered file came back through the original document: %s", out)
	}
}

func TestRenderJSONFromAnHTMLUpstreamDeclares10(t *testing.T) {
	base := mustURL(t, "https://nexus.example/simple/x/")
	p, err := ParseHTML([]byte(`<a href="x-1.whl#sha256=aa" data-requires-python=">=3.8" data-yanked="why" data-core-metadata="sha256=bb">x-1.whl</a>`), base)
	if err != nil {
		t.Fatal(err)
	}
	p.Name = "x"
	out, err := RenderJSON(p, "nexus")
	if err != nil {
		t.Fatal(err)
	}
	var doc jsonPage
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Meta.APIVersion != "1.0" {
		t.Errorf("api-version = %q, want 1.0: sizes and versions are not knowable from HTML", doc.Meta.APIVersion)
	}
	if len(doc.Files) != 1 {
		t.Fatalf("files: %+v", doc.Files)
	}
	f := doc.Files[0]
	if f.URL != "../../files/nexus/x/x-1.whl#sha256=aa" || f.Requires != ">=3.8" || f.Yanked != "why" {
		t.Errorf("file: %+v", f)
	}
	if f.CoreMetadata == nil || f.DistInfoMetadata == nil {
		t.Errorf("both core-metadata spellings are written: %+v", f)
	}
}

func TestRenderHTMLCarriesTheAttributes(t *testing.T) {
	p := &Page{Name: "Requests", Files: []File{
		{Filename: "x-1.whl", URL: "https://p/x-1.whl", Hashes: map[string]string{"sha256": "aa"},
			RequiresPython: ">=3.8", Yanked: true, YankedReason: "broken & gone",
			CoreMetadata: &MetadataRef{Hashes: map[string]string{"sha256": "bb"}}},
		{Filename: "y&z-1.tar.gz", URL: "https://p/y.tar.gz", Hashes: map[string]string{"md5": "cc"}},
	}}
	out := string(RenderHTML(p, "up"))
	for _, want := range []string{
		`<meta name="pypi:repository-version" content="1.0">`,
		`href="../../files/up/requests/x-1.whl#sha256=aa"`,
		`data-requires-python="&gt;=3.8"`,
		`data-yanked="broken &amp; gone"`,
		`data-core-metadata="sha256=bb"`,
		`data-dist-info-metadata="sha256=bb"`,
		`>x-1.whl</a>`,
		`href="../../files/up/requests/y&amp;z-1.tar.gz#md5=cc"`,
		`>y&amp;z-1.tar.gz</a>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered page does not carry %s:\n%s", want, out)
		}
	}
	// The name in the links is the normalised one, whatever the upstream said.
	if strings.Contains(out, "files/up/Requests/") {
		t.Errorf("a link carries a name that is not normalised:\n%s", out)
	}
	// A page with no core metadata advertises none.
	if strings.Count(out, "data-core-metadata") != 1 {
		t.Errorf("core metadata advertised where the upstream advertised none:\n%s", out)
	}
}

func TestRenderHTMLIsStable(t *testing.T) {
	p := &Page{Name: "x", Files: []File{{Filename: "x-1.whl", URL: "https://p/x", Hashes: map[string]string{"md5": "b", "blake2b": "a"}}}}
	first := string(RenderHTML(p, "up"))
	for range 20 {
		if got := string(RenderHTML(p, "up")); got != first {
			t.Fatalf("two renderings differ:\n%s\n%s", first, got)
		}
	}
	// sha256 is preferred when it is there; else the first name in order.
	if !strings.Contains(first, "#blake2b=a") {
		t.Errorf("hash choice is not stable: %s", first)
	}
}

func TestETagFollowsTheBody(t *testing.T) {
	a, b := ETag([]byte("one")), ETag([]byte("two"))
	if a == b {
		t.Error("two bodies share an ETag")
	}
	if a != ETag([]byte("one")) {
		t.Error("the ETag of a body is not stable")
	}
	if !strings.HasPrefix(a, `"`) || !strings.HasSuffix(a, `"`) || len(a) != 66 {
		t.Errorf("ETag is not a quoted sha256: %s", a)
	}
}

func TestCacheControlIsCapped(t *testing.T) {
	cases := []struct {
		ttl  config.TTL
		want string
	}{
		{config.TTL{D: time.Minute}, "max-age=60"},
		{config.TTL{D: 24 * time.Hour}, "max-age=600"},
		{config.TTL{Forever: true}, "max-age=600"},
		{config.TTL{D: 0}, "max-age=0"},
		{config.TTL{D: 900 * time.Millisecond}, "max-age=0"},
	}
	for _, c := range cases {
		if got := CacheControl(c.ttl); got != c.want {
			t.Errorf("CacheControl(%v) = %q, want %q", c.ttl, got, c.want)
		}
	}
}

func TestFileLinkEscapesTheSegments(t *testing.T) {
	f := File{Filename: "a b;c,d?e.whl"}
	got := fileLink("up-1", "proj", f)
	if strings.ContainsAny(strings.TrimPrefix(got, "../../files/up-1/proj/"), " ;,?") {
		t.Errorf("link segment not escaped: %s", got)
	}
}
