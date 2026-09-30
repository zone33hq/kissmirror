package npm

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/semver"
)

// The fuzz targets of the hosted parsers (Plan R ruling R20). Each checks,
// besides its invariants, that the work an input costs is bounded by the
// input: what it allocates is at most a constant and a small multiple of
// its size (Plan Q's lesson: a METADATA of 1 KB once cost 3.6 GiB).

// allocated is what fn allocates, in bytes. The fuzz engine runs one input
// at a time in each worker, so the count is fn's.
func allocated(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// fixtureFiles are the captured bodies of a directory of testdata.
func fixtureFiles(f *testing.F, dir string) [][]byte {
	f.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", dir, "*.json"))
	if err != nil || len(files) == 0 {
		f.Fatalf("no fixtures in %s: %v", dir, err)
	}
	var out [][]byte
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

func FuzzSemver(f *testing.F) {
	for _, s := range []string{"1.0.0", "v1.0.0", "=1.0.0", " 1.0.0 ", "1.0.0+b1", "01.0.0", "1.0.0-01", "1.0.0-RC.1",
		"1.2.34.5", "1.2.3-", "1.2.3--", "9007199254740992.0.0", "1.0.0-99999999999999999999", "x", "~1.2", "*1.2.3",
		"latest", "vv1", "1.x", "", strings.Repeat("9", 300)} {
		f.Add(s, "1.0.0-rc.1")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		refused := func(err error) {
			if err != nil && !errors.Is(err, ErrRefused) {
				t.Fatalf("%v is not a Refusal", err)
			}
		}
		va, errA := semver.Parse(a)
		if errA == nil {
			again, err := semver.Parse(va.String())
			if err != nil || again.String() != va.String() || CheckPublishVersion(va.String()) != nil {
				t.Fatalf("semver.Parse(%q) = %s, which does not read back canonical", a, va)
			}
			if semver.Compare(va, va) != 0 {
				t.Fatalf("%s is not equal to itself", va)
			}
		}
		err := CheckPublishVersion(a)
		refused(err)
		if err == nil && (errA != nil || va.String() != a || strings.Contains(a, "+")) {
			t.Fatalf("CheckPublishVersion accepted %q", a)
		}
		if c, ok := semver.Clean(a); ok {
			if again, ok := semver.Clean(c); !ok || again != c {
				t.Fatalf("semver.Clean(%q) = %q, then %q", a, c, again)
			}
		}
		if vb, err := semver.Parse(b); err == nil && errA == nil {
			if semver.Compare(va, vb) != -semver.Compare(vb, va) {
				t.Fatalf("semver.Compare(%s, %s) is not antisymmetric", va, vb)
			}
		}
		if semver.Fold(semver.Fold(a)) != semver.Fold(a) {
			t.Fatalf("semver.Fold(%q) is not idempotent", a)
		}
		err = CheckTagName(a)
		refused(err)
		if err == nil && (a == "" || len(a) > maxTag || !uriComponentSafe(a) || errA == nil || (a != "latest" && strings.EqualFold(a, "latest"))) {
			t.Fatalf("CheckTagName accepted %q", a)
		}
		err = CheckNewName(a)
		refused(err)
		if err == nil && (!validName(a) || strings.ToLower(a) != a) {
			t.Fatalf("CheckNewName accepted %q", a)
		}
	})
}

func FuzzPublishBody(f *testing.F) {
	for _, b := range fixtureFiles(f, "publish") {
		f.Add(b)
	}
	for _, b := range fixtureFiles(f, "metaput") {
		f.Add(b)
	}
	tgz := makeTarball(f, pkgJSON(`{"name":"@corp/lib","version":"1.0.0"}`))
	ok := validBody("@corp/lib", "1.0.0", tgz)
	f.Add([]byte(ok.String()))
	ok.AttachFirst = true
	f.Add([]byte(ok.String()))
	ok.Attachments = strings.ReplaceAll(ok.Attachments, "/", `\/`)
	f.Add([]byte(ok.String()))
	f.Add([]byte(`{"_attachments":{"a.tgz":{"data":"YQ==","length":1},"a.sigstore":{}}}`))
	f.Add([]byte(`{"a":[[[{"b":"\u00e9"}]]],"_attachments":null}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		var tgz bytes.Buffer
		var put *Put
		var err error
		n := allocated(func() { put, err = ReadPut(bytes.NewReader(body), "@corp/lib", &tgz, 1<<20) })
		if limit := uint64(64*len(body)) + 2<<20; n > limit {
			t.Fatalf("%d bytes allocated for a body of %d", n, len(body))
		}
		if err != nil {
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("%v is not a Refusal", err)
			}
			return
		}
		if !json.Valid(put.Doc) || len(put.Doc) > MaxMetaPut {
			t.Fatalf("the document is not valid JSON within its bound")
		}
		p := put.Publish
		if p == nil {
			if tgz.Len() != 0 {
				t.Fatalf("a metadata PUT wrote %d bytes of tarball", tgz.Len())
			}
			if m, err := ParseMetaPut(put.Doc, "@corp/lib"); err == nil {
				checkMetaPut(t, m)
			}
			return
		}
		sum := sha256.Sum256(tgz.Bytes())
		switch {
		case len(put.Doc) > MaxPublishJSON:
			t.Fatalf("a publish's JSON of %d bytes", len(put.Doc))
		case p.Size != int64(tgz.Len()) || p.Size == 0 || p.Size > 1<<20 || p.SHA256 != hex.EncodeToString(sum[:]):
			t.Fatalf("size %d, %d written, sha256 %s", p.Size, tgz.Len(), p.SHA256)
		case p.Name != "@corp/lib" || CheckPublishVersion(p.Version) != nil || CheckTagName(p.Tag) != nil:
			t.Fatalf("%+v", p)
		case !json.Valid(p.Manifest) || p.Manifest[0] != '{':
			t.Fatalf("manifest %q", p.Manifest)
		case p.Access != "" && p.Access != "public" && p.Access != "restricted":
			t.Fatalf("access %q", p.Access)
		}
		rec, err := BuildVersion(p, &TarFacts{Name: p.Name, Version: p.Version, FileCount: 1, UnpackedSize: 1}, "alice")
		if err != nil {
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("BuildVersion: %v", err)
			}
			return
		}
		if !json.Valid(rec.Format) || !json.Valid(rec.Summary) || len(rec.Summary) > MaxSummary {
			t.Fatalf("the record is not valid JSON within its bounds")
		}
		for _, abbrev := range []bool{false, true} {
			v, err := appendVersion(nil, rec.Summary, abbrev, p.Name, "lib-"+p.Version+".tgz", "old")
			if err != nil || !json.Valid(expand(v, base)) || bytes.Count(v, []byte(sentinel)) != 1 {
				t.Fatalf("the version object %q: %v", v, err)
			}
		}
	})
}

func FuzzPackageTar(f *testing.F) {
	for _, b := range fixtureFiles(f, "publish") {
		var doc struct {
			Attachments map[string]struct{ Data string } `json:"_attachments"`
		}
		if json.Unmarshal(b, &doc) == nil {
			for _, a := range doc.Attachments {
				tgz, _ := base64.StdEncoding.DecodeString(a.Data)
				f.Add(tgz)
			}
		}
	}
	f.Add(makeTarball(f, pkgJSON(`{"name":"a","version":"1.0.0","scripts":{"install":"x"}}`), tarEntry{name: "package/binding.gyp", body: "{}"}))
	f.Add(makeTarball(f, tarEntry{name: "package/", flag: tar.TypeDir}, pkgJSON(`{"name":"a","version":"v1.0.0"}`), tarEntry{name: "package/s", flag: tar.TypeSymlink}))
	f.Add(sparseTarball(f))
	f.Add([]byte{0x1f, 0x8b})
	f.Fuzz(func(t *testing.T, tgz []byte) {
		var facts *TarFacts
		var err error
		n := allocated(func() { facts, err = ParsePackageTar(bytes.NewReader(tgz), int64(len(tgz))) })
		// package.json may inflate to 1 MiB from a few bytes, which
		// io.ReadAll holds in a few doublings.
		if limit := uint64(64*len(tgz)) + 8<<20; n > limit {
			t.Fatalf("%d bytes allocated for a tarball of %d", n, len(tgz))
		}
		if err != nil {
			if !errors.Is(err, ErrBadTarball) || !errors.Is(err, ErrRefused) {
				t.Fatalf("%v is not a tarball refusal", err)
			}
			return
		}
		if facts.FileCount < 1 || facts.FileCount > MaxTarEntries || facts.UnpackedSize < 0 {
			t.Fatalf("%+v", facts)
		}
	})
}

func FuzzMetaPut(f *testing.F) {
	for _, b := range fixtureFiles(f, "metaput") {
		f.Add(b)
	}
	f.Add([]byte(`{"versions":{"1.0.0":{"deprecated":"a","x":[1,{"deprecated":2}]},"1.0.\u0031":{}},"_rev":"1-a"}`))
	f.Add([]byte(`{"versions":{"1.0.0":{"deprecated":"a","deprecated":null}}}`))
	f.Fuzz(func(t *testing.T, doc []byte) {
		var m *MetaPut
		var err error
		n := allocated(func() { m, err = ParseMetaPut(doc, "demo-lib") })
		if limit := uint64(16*len(doc)) + 1<<20; n > limit {
			t.Fatalf("%d bytes allocated for a document of %d", n, len(doc))
		}
		if err != nil {
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("%v is not a Refusal", err)
			}
			return
		}
		checkMetaPut(t, m)
	})
}

// checkMetaPut checks what ParseMetaPut read, and that Diff reads it back.
func checkMetaPut(t *testing.T, m *MetaPut) {
	t.Helper()
	current := make(map[string]string)
	for _, v := range m.Versions {
		if _, dup := current[v]; dup {
			t.Fatalf("version %q twice", v)
		}
		current[v] = ""
	}
	for v, msg := range m.Deprecated {
		if _, ok := current[v]; !ok || len(msg) > MaxDeprecation || !printable(msg) {
			t.Fatalf("deprecated %q: %q", v, msg)
		}
	}
	c, err := m.Diff(current, true)
	if err != nil {
		t.Fatalf("Diff against its own versions: %v", err)
	}
	if len(c.Removed) != 0 {
		t.Fatalf("Diff removed %q", c.Removed)
	}
	current["\x00extra"] = ""
	if c, err := m.Diff(current, false); err != nil || len(c.Removed) != 0 {
		t.Fatalf("a deprecate removed %v: %v", c, err)
	}
}
