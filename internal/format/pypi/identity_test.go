package pypi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/store"
)

// rootCaller is an admin, as the admin socket's caller.
var rootCaller = authz.Caller{Principal: auth.Principal{Name: "root", Kind: auth.KindUser}, Via: "cli"}

// stored returns the sidecar of a hosted key, or false when nothing is
// stored there.
func (g *hostedPyPI) stored(key string) (*store.Meta, bool) {
	m, err := g.st.Stat(context.Background(), store.ID{Repo: "libs", Upstream: store.HostedUpstream, Key: key})
	return m, err == nil
}

// demoWheel is a pure-Python wheel of the project foo_bar at a version,
// its .dist-info directory and METADATA spelt as given.
func demoWheel(t testing.TB, distInfo, name, version, extra string) []byte {
	t.Helper()
	return buildZip(t,
		zipEntry{"foo_bar/__init__.py", "# foo_bar " + extra + "\n"},
		zipEntry{distInfo + ".dist-info/METADATA", "Metadata-Version: 2.1\nName: " + name + "\nVersion: " + version + "\n"},
		zipEntry{distInfo + ".dist-info/WHEEL", "Wheel-Version: 1.0\nRoot-Is-Purelib: true\n"},
		zipEntry{distInfo + ".dist-info/RECORD", ""},
	)
}

// A file is its identity, not its spelling (Plan Q ruling Q28): once
// foo_bar 1.0's sdist and wheel are stored, every name pip and uv take for
// one of them (the project's case and separators, the version's zeros, the
// tags' case) is refused as PyPI refuses the file itself, "File already
// exists", naming the stored file, audited; once they are deleted, every
// such name is refused as the name itself is, "This filename has already
// been used". A legacy .zip sdist is refused before any of it. The page
// keeps the files as they were uploaded.
func TestHostedPyPIRefusesTheSameFileUnderAnotherName(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "foo_bar-1.0", "Metadata-Version: 2.1\nName: foo-bar\nVersion: 1.0\n")
	resp, body := g.upload("foo_bar-1.0.tar.gz", src, uploadFields("foo-bar", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	whl := demoWheel(t, "foo_bar-1.0", "foo-bar", "1.0", "")
	resp, body = g.upload("foo_bar-1.0-py3-none-any.whl", whl, uploadFields("foo-bar", "1.0", "bdist_wheel", whl)...)
	g.want(resp, body, http.StatusOK)
	g.audit.take()

	type respelling struct {
		file, version, is string
		content           []byte
	}
	other := sdist(t, "foo_bar-1.0", "Metadata-Version: 2.1\nName: foo-bar\nVersion: 1.0\nSummary: other bytes\n")
	var respellings []respelling
	for _, c := range []struct{ file, version string }{
		{"Foo_Bar-1.0.tar.gz", "1.0"},     // the project's case
		{"foo.bar-1.0.tar.gz", "1.0"},     // "." for "_"
		{"foo-bar-1.0.tar.gz", "1.0"},     // "-" for "_", as an sdist may
		{"foo_bar-01.0.tar.gz", "1.0"},    // a leading zero
		{"foo_bar-1.00.tar.gz", "1.0"},    // a trailing one
		{"foo_bar-1.0.0.tar.gz", "1.0.0"}, // PEP 440 equality: 1.0 == 1.0.0
		{"foo_bar-1.tar.gz", "1"},
		{"FOO_BAR-v1.0.tar.gz", "1.0"},
	} {
		respellings = append(respellings, respelling{c.file, c.version, "foo_bar-1.0.tar.gz", other})
	}
	// The same bytes under another name are the same file too, not an
	// identical retry of it.
	respellings = append(respellings, respelling{"foo.bar-1.0.tar.gz", "1.0", "foo_bar-1.0.tar.gz", src})
	for _, c := range []struct{ file, distInfo, version string }{
		{"foo_bar-1.0.0-py3-none-any.whl", "foo_bar-1.0.0", "1.0.0"},
		{"foo_bar-1.0-PY3-NONE-ANY.whl", "foo_bar-1.0", "1.0"}, // the tags' case
		{"Foo.Bar-01.0-py3-none-Any.whl", "Foo.Bar-01.0", "1.0"},
	} {
		respellings = append(respellings, respelling{c.file, c.version, "foo_bar-1.0-py3-none-any.whl", demoWheel(t, c.distInfo, "foo-bar", c.version, "other")})
	}
	check := func(want string) {
		t.Helper()
		for _, r := range respellings {
			filetype := "sdist"
			if strings.HasSuffix(r.file, ".whl") {
				filetype = "bdist_wheel"
			}
			resp, body := g.upload(r.file, r.content, uploadFields("Foo.Bar", r.version, filetype, r.content)...)
			g.want(resp, body, http.StatusBadRequest)
			if !strings.HasPrefix(body, want) || !strings.Contains(body, r.file+" is the file "+r.is) {
				t.Errorf("%s: %q, want %q naming %s", r.file, body, want, r.is)
			}
			if _, ok := g.stored("files/foo-bar/" + r.file); ok {
				t.Errorf("%s was stored", r.file)
			}
		}
	}
	check("File already exists: ")
	got := g.audit.take()
	if len(got) != len(respellings) || !slices.Contains(got, "publish refused files/foo-bar/foo_bar-1.0.0.tar.gz: same file") {
		t.Errorf("audit %q", got)
	}
	_, page := g.get("/libs/simple/foo-bar/")
	if strings.Count(page, "<a ") != 2 || !strings.Contains(page, ">foo_bar-1.0.tar.gz<") || !strings.Contains(page, ">foo_bar-1.0-py3-none-any.whl<") {
		t.Errorf("the page:\n%s", page)
	}

	// A legacy .zip sdist, whatever it holds.
	resp, body = g.upload("foo_bar-1.0.zip", other, uploadFields("foo-bar", "1.0", "sdist", other)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.Contains(body, "sdists are .tar.gz (PEP 625)") {
		t.Errorf(".zip: %q", body)
	}
	g.audit.take()

	// Deleted: no spelling brings the file back.
	for _, key := range []string{"files/foo-bar/foo_bar-1.0.tar.gz", "files/foo-bar/foo_bar-1.0-py3-none-any.whl"} {
		if err := g.svc.Delete(context.Background(), rootCaller, g.repo, key, store.TombstoneDelete); err != nil {
			t.Fatal(err)
		}
	}
	check("This filename has already been used, use a different version: ")
	if got := g.audit.take(); !slices.Contains(got, "publish refused files/foo-bar/Foo_Bar-1.0.tar.gz: same file deleted") {
		t.Errorf("audit %q", got)
	}

	// Another release and another wheel of the release are other files.
	src2 := sdist(t, "foo_bar-1.0.1", "Metadata-Version: 2.1\nName: foo-bar\nVersion: 1.0.1\n")
	resp, body = g.upload("foo_bar-1.0.1.tar.gz", src2, uploadFields("foo-bar", "1.0.1", "sdist", src2)...)
	g.want(resp, body, http.StatusOK)
	whl2 := demoWheel(t, "foo_bar-1.0", "foo-bar", "1.0", "py2")
	resp, body = g.upload("foo_bar-1.0-py2-none-any.whl", whl2, uploadFields("foo-bar", "1.0", "bdist_wheel", whl2)...)
	g.want(resp, body, http.StatusOK)
}

// A respelling of a file whose bytes are lost (its row and its sidecar
// stand) is refused as one of a stored file, and says the file is lost,
// not that it is stored (Plan Q re-review N6, ruling Q43).
func TestHostedPyPIRespellingOfALostFile(t *testing.T) {
	g := newHostedPyPI(t)
	src := sdist(t, "demo-1.0", "Name: demo\n")
	resp, body := g.upload("demo-1.0.tar.gz", src, uploadFields("demo", "1.0", "sdist", src)...)
	g.want(resp, body, http.StatusOK)
	if err := os.Remove(filepath.Join(g.st.Root(), "objects", "libs", store.HostedUpstream, "files", "demo", "demo-1.0.tar.gz")); err != nil {
		t.Fatal(err)
	}
	src0 := sdist(t, "demo-1.0.0", "Name: demo\n")
	resp, body = g.upload("demo-1.0.0.tar.gz", src0, uploadFields("demo", "1.0.0", "sdist", src0)...)
	g.want(resp, body, http.StatusBadRequest)
	if !strings.HasPrefix(body, "File already exists: demo-1.0.0.tar.gz is the file demo-1.0.tar.gz, which was stored and is lost") {
		t.Errorf("%q", body)
	}
}
