package pypi

import (
	"net/url"
	"testing"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestParseJSONReadsAPage(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/requests/")
	body := []byte(`{
      "meta": {"api-version": "1.1"},
      "name": "requests",
      "versions": ["2.32.3"],
      "files": [
        {"filename": "requests-2.32.3-py3-none-any.whl",
         "url": "../../packages/requests-2.32.3-py3-none-any.whl",
         "hashes": {"sha256": "aa"},
         "requires-python": ">=3.8",
         "size": 64928,
         "upload-time": "2024-05-29T15:37:47.123456Z",
         "gpg-sig": false,
         "yanked": "broken wheel"}
      ]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "requests" || p.Meta.APIVersion != "1.1" || len(p.Versions) != 1 {
		t.Fatalf("page header: %+v", p)
	}
	if !p.FromJSON() {
		t.Error("the original document was not kept")
	}
	if len(p.Files) != 1 {
		t.Fatalf("files: %+v", p.Files)
	}
	f := p.Files[0]
	if f.URL != "https://pypi.example/packages/requests-2.32.3-py3-none-any.whl" {
		t.Errorf("url not resolved against the page: %q", f.URL)
	}
	if !f.Yanked || f.YankedReason != "broken wheel" {
		t.Errorf("yanked: %v %q", f.Yanked, f.YankedReason)
	}
	if f.Size != 64928 || f.UploadTime == "" || f.RequiresPython != ">=3.8" {
		t.Errorf("PEP 700 fields: %+v", f)
	}
	if f.GPGSig == nil || *f.GPGSig {
		t.Errorf("gpg-sig: %v", f.GPGSig)
	}
	if f.CoreMetadata != nil {
		t.Error("core metadata advertised where the upstream advertised none")
	}
}

func TestParseJSONReadsTheFourCoreMetadataSpellings(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	for _, key := range coreMetadataKeys {
		body := []byte(`{"files":[{"filename":"x-1.whl","url":"x-1.whl","` + key + `":{"sha256":"cc"}}]}`)
		p, err := ParseJSON(body, base)
		if err != nil {
			t.Fatal(err)
		}
		m := p.Files[0].CoreMetadata
		if m == nil || m.Hashes["sha256"] != "cc" {
			t.Errorf("%s: core metadata = %+v", key, m)
		}
	}
	// The boolean form, in both directions.
	for _, body := range []string{
		`{"files":[{"filename":"x-1.whl","url":"x-1.whl","core-metadata":true}]}`,
		`{"files":[{"filename":"x-1.whl","url":"x-1.whl","dist-info-metadata":true}]}`,
	} {
		p, err := ParseJSON([]byte(body), base)
		if err != nil {
			t.Fatal(err)
		}
		if m := p.Files[0].CoreMetadata; m == nil || len(m.Hashes) != 0 {
			t.Errorf("%s: core metadata = %+v", body, m)
		}
	}
	p, err := ParseJSON([]byte(`{"files":[{"filename":"x-1.whl","url":"x-1.whl","core-metadata":false}]}`), base)
	if err != nil {
		t.Fatal(err)
	}
	if p.Files[0].CoreMetadata != nil {
		t.Error("core-metadata: false advertises metadata")
	}
}

func TestParseJSONSkipsUnusableEntries(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	body := []byte(`{"files":[
      {"url":"no-name.whl"},
      "not an object",
      {"filename":"good-1.whl","url":"good-1.whl"}
    ]}`)
	p, err := ParseJSON(body, base)
	if err != nil {
		t.Fatal(err)
	}
	// One bad entry must not cost the client the rest of the page.
	if len(p.Files) != 1 || p.Files[0].Filename != "good-1.whl" {
		t.Fatalf("files: %+v", p.Files)
	}
}

func TestParseJSONRejectsWhatIsNotAPage(t *testing.T) {
	base := mustURL(t, "https://pypi.example/simple/x/")
	for _, body := range []string{"", "[]", "not json", `{"files": 3}`} {
		if _, err := ParseJSON([]byte(body), base); err == nil {
			t.Errorf("ParseJSON(%q) returned no error", body)
		}
	}
	// A project with no files at all is a page, not an error.
	p, err := ParseJSON([]byte(`{"name":"x","meta":{"api-version":"1.0"}}`), base)
	if err != nil || p == nil || len(p.Files) != 0 {
		t.Fatalf("empty page: %+v, %v", p, err)
	}
}

// An entry with no `url`, or one whose url is only a fragment or a query,
// points at no file of its own: url.ResolveReference gives the page's own
// URL, which is on the upstream's host and therefore survives Filter. On a
// miss the page would be downloaded and stored under the wheel's name — with
// no hash to catch it. A broken page must degrade to "that file is absent".
func TestJSONEntriesWithoutAFileURLAreDropped(t *testing.T) {
	base := mustURL(t, "https://nexus.example/repository/pypi/simple/requests/")
	body := `{"name":"requests","files":[
	  {"filename":"no-url-1.whl"},
	  {"filename":"empty-1.whl","url":""},
	  {"filename":"fragment-1.whl","url":"#sha256=aa"},
	  {"filename":"query-1.whl","url":"?x=1"},
	  {"filename":"self-1.whl","url":"https://nexus.example/repository/pypi/simple/requests/"},
	  {"filename":"real-1.whl","url":"../../packages/real-1.whl"}]}`
	p, err := ParseJSON([]byte(body), base)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files) != 1 || p.Files[0].Filename != "real-1.whl" {
		for _, f := range p.Files {
			t.Logf("kept %s -> %s", f.Filename, f.URL)
		}
		t.Fatalf("kept %d files, want only the one with a URL of its own", len(p.Files))
	}
}
