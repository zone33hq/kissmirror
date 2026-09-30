package fixture_test

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/format/pypi"
	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The fixture is what every row of the client matrix believes; a broken
// wheel or an unparsable page would read as a client failure, so the fixture
// is tested with KissMirror's own parsers.

func TestWheelIsAValidArchive(t *testing.T) {
	u := fixture.New(fixture.Options{Families: []string{"demo"}})
	d := u.Project("demo-lib").Dists[0]
	zr, err := zip.NewReader(bytes.NewReader(d.Bytes), int64(len(d.Bytes)))
	if err != nil {
		t.Fatalf("the wheel is not a zip: %v", err)
	}
	want := map[string]bool{
		"demo_lib/__init__.py":              false,
		"demo_lib-1.0.0.dist-info/METADATA": false,
		"demo_lib-1.0.0.dist-info/WHEEL":    false,
		"demo_lib-1.0.0.dist-info/RECORD":   false,
	}
	for _, f := range zr.File {
		if _, ok := want[f.Name]; !ok {
			t.Errorf("unexpected member %q", f.Name)
			continue
		}
		want[f.Name] = true
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("%s is missing from the wheel", name)
		}
	}
	if d.Filename != "demo_lib-1.0.0-py3-none-any.whl" {
		t.Errorf("filename = %q", d.Filename)
	}
	if !strings.Contains(string(d.Metadata), "Requires-Dist: demo-core") {
		t.Errorf("the dependency is missing from METADATA:\n%s", d.Metadata)
	}
}

func TestRecordCoversEveryMember(t *testing.T) {
	u := fixture.New(fixture.Options{Families: []string{"demo"}})
	d := u.Project("demo-core").Dists[0]
	zr, err := zip.NewReader(bytes.NewReader(d.Bytes), int64(len(d.Bytes)))
	if err != nil {
		t.Fatal(err)
	}
	var record string
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "/RECORD") {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			record = string(b)
		}
	}
	for _, f := range zr.File {
		if !strings.Contains(record, f.Name+",") {
			t.Errorf("RECORD does not name %q:\n%s", f.Name, record)
		}
	}
}

func TestJSONPageIsPEP691(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Mode: fixture.ModeJSON, Families: []string{"demo"}})
	body, ctype := get(t, u.SimpleURL()+"demo-lib/", "")
	if ctype != "application/vnd.pypi.simple.v1+json" {
		t.Fatalf("content type = %q", ctype)
	}
	base, _ := url.Parse(u.SimpleURL() + "demo-lib/")
	page, err := pypi.ParseJSON(body, base)
	if err != nil {
		t.Fatalf("KissMirror cannot parse the page: %v", err)
	}
	if len(page.Files) != 1 {
		t.Fatalf("files = %d", len(page.Files))
	}
	f := page.Files[0]
	if f.CoreMetadata == nil || f.CoreMetadata.Hashes["sha256"] == "" {
		t.Errorf("demo-lib must advertise core metadata: %+v", f.CoreMetadata)
	}
	if f.Size == 0 || f.UploadTime == "" {
		t.Errorf("size and upload time must be there: %d %q", f.Size, f.UploadTime)
	}
	if !strings.HasPrefix(f.URL, u.URL()+"/packages/") {
		t.Errorf("url = %q", f.URL)
	}
}

func TestNexusPageIsHTMLWithRelativeLinksBehindAuth(t *testing.T) {
	u := fixture.Start(t, fixture.Options{
		Mode: fixture.ModeNexus, Families: []string{"demo"},
		Username: "kiss", Password: "s3cret",
	})
	resp, err := http.Get(u.SimpleURL() + "demo-core/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without credentials: status = %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, u.SimpleURL()+"demo-core/", nil)
	req.SetBasicAuth("kiss", "s3cret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("content type = %q", ct)
	}
	if !bytes.Contains(body, []byte(`href="../../packages/`)) {
		t.Fatalf("the links must be relative:\n%s", body)
	}
	base, _ := url.Parse(u.SimpleURL() + "demo-core/")
	page, err := pypi.ParseHTML(body, base)
	if err != nil {
		t.Fatalf("KissMirror cannot parse the page: %v", err)
	}
	if len(page.Files) != 1 {
		t.Fatalf("files = %d", len(page.Files))
	}
	if want := u.URL() + "/packages/demo-core/" + page.Files[0].Filename; page.Files[0].URL != want {
		t.Errorf("url = %q, want %q", page.Files[0].URL, want)
	}
	if page.Files[0].RequiresPython != ">=3.6" {
		t.Errorf("requires-python = %q", page.Files[0].RequiresPython)
	}
}

func TestTwoVersionsAndAGraph(t *testing.T) {
	u := fixture.New(fixture.Options{Families: []string{"demo"}})
	if got := u.Project("demo-app").Versions(); len(got) != 2 {
		t.Fatalf("versions = %v", got)
	}
	if !strings.Contains(string(u.Project("demo-app").Dists[0].Metadata), "Requires-Dist: demo-lib>=1.0") {
		t.Errorf("demo-app must depend on demo-lib")
	}
}

func TestMetadataIsServedOnlyWhereAdvertised(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Families: []string{"demo"}})
	lib := u.Project("demo-lib").Dists[0]
	body, _ := get(t, u.URL()+fixture.PackagePrefix("demo-lib")+lib.Filename+".metadata", "")
	if !bytes.Equal(body, lib.Metadata) {
		t.Errorf("the .metadata document must be the METADATA document")
	}
	core := u.Project("demo-core").Dists[0]
	resp, err := http.Get(u.URL() + fixture.PackagePrefix("demo-core") + core.Filename + ".metadata")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("an unadvertised .metadata must be 404, got %d", resp.StatusCode)
	}
}

func TestRawTreeRangeAndCounts(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Families: []string{"demo"}, Raw: true, LargeMiB: 1})
	before := u.Snapshot()

	body, _ := get(t, u.RawURL()+fixture.RawExamplePath, "")
	if len(body) == 0 || body[0] != 0x1f {
		t.Errorf("the example must be a gzip stream")
	}

	req, _ := http.NewRequest(http.MethodGet, u.RawURL()+fixture.RawLargePath, nil)
	req.Header.Set("Range", "bytes=0-1023")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	part, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || len(part) != 1024 {
		t.Fatalf("range: status %d, %d bytes", resp.StatusCode, len(part))
	}
	if !bytes.Equal(part, u.Blob(fixture.RawLargePath)[:1024]) {
		t.Errorf("the range does not match the file")
	}

	delta := u.Snapshot().Since(before)
	if n := delta["/raw/"+fixture.RawExamplePath]; n != 1 {
		t.Errorf("example requests = %d, want 1 (%v)", n, delta.Paths())
	}
	if n := delta["/raw/"+fixture.RawLargePath]; n != 1 {
		t.Errorf("large requests = %d, want 1", n)
	}
}

func TestDirectoryListing(t *testing.T) {
	u := fixture.Start(t, fixture.Options{Raw: true, LargeMiB: 1})
	body, ctype := get(t, u.RawURL()+"example/1.0/", "")
	if !strings.HasPrefix(ctype, "text/html") {
		t.Fatalf("content type = %q", ctype)
	}
	if !bytes.Contains(body, []byte("example-1.0.tar.gz")) {
		t.Errorf("listing:\n%s", body)
	}
}

func get(t *testing.T, u, accept string) ([]byte, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d", u, resp.StatusCode)
	}
	return body, resp.Header.Get("Content-Type")
}
