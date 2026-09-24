package store

import (
	"strings"
	"testing"
	"time"
)

func sampleMeta() *Meta {
	return &Meta{
		V: MetaVersion, Repo: "pypi", Upstream: "pypi.org",
		Key:  "files/requests/requests-2.32.3-py3-none-any.whl",
		Kind: KindFile, Name: "requests",
		URL:         "https://files.pythonhosted.org/packages/ab/cd/requests-2.32.3-py3-none-any.whl",
		Size:        64928,
		SHA256:      strings.Repeat("ab", 32),
		ContentType: "application/octet-stream",
		ETag:        `"abc"`, LastModified: "Wed, 29 May 2024 15:37:47 GMT",
		FetchedAt: time.Date(2026, 9, 18, 14, 2, 11, 482913507, time.UTC),
		CheckedAt: time.Date(2026, 9, 18, 15, 0, 0, 999, time.UTC),
	}
}

func TestMetaRoundTrip(t *testing.T) {
	m := sampleMeta()
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{
		`"v": 1`, `"repo": "pypi"`, `"kind": "file"`, `"content_type": "application/octet-stream"`,
		`"fetched_at": "2026-09-18T14:02:11.482913507Z"`, `"checked_at": "2026-09-18T15:00:00Z"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("sidecar lacks %s:\n%s", want, text)
		}
	}
	got, err := DecodeMeta(b)
	if err != nil {
		t.Fatal(err)
	}
	if !got.FetchedAt.Equal(m.FetchedAt) {
		t.Errorf("fetched_at lost precision: %v", got.FetchedAt)
	}
	if !got.CheckedAt.Equal(m.CheckedAt.Truncate(time.Second)) {
		t.Errorf("checked_at: %v", got.CheckedAt)
	}
	got.FetchedAt, got.CheckedAt = m.FetchedAt, m.CheckedAt
	if *got != *m {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, m)
	}
	if got.ID() != (ID{Repo: "pypi", Upstream: "pypi.org", Key: m.Key}) {
		t.Errorf("ID() = %+v", got.ID())
	}
}

func TestMetaOmitsEmptyValidators(t *testing.T) {
	m := sampleMeta()
	m.ETag, m.LastModified = "", ""
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "etag") || strings.Contains(string(b), "last_modified") {
		t.Fatalf("empty validators must be omitted:\n%s", b)
	}
}

func TestMetaValidation(t *testing.T) {
	breakers := map[string]func(*Meta){
		"version": func(m *Meta) { m.V = 2 },
		"repo":    func(m *Meta) { m.Repo = "Bad" },
		"key":     func(m *Meta) { m.Key = "../x" },
		// Encode stays strict: this version writes only the kinds it knows.
		"kind":           func(m *Meta) { m.Kind = "layer" },
		"malformed kind": func(m *Meta) { m.Kind = "Page" },
		"size":           func(m *Meta) { m.Size = -1 },
		"sha256":         func(m *Meta) { m.SHA256 = "abc" },
		"sha256 hex":     func(m *Meta) { m.SHA256 = strings.Repeat("zz", 32) },
		// The sha256 becomes the ETag, so its case is part of the format.
		"sha256 upper case": func(m *Meta) { m.SHA256 = strings.Repeat("AB", 32) },
		"fetched_at":        func(m *Meta) { m.FetchedAt = time.Time{} },
	}
	for name, breakIt := range breakers {
		m := sampleMeta()
		breakIt(m)
		if _, err := m.Encode(); err == nil {
			t.Errorf("%s: Encode must fail", name)
		}
	}
	for _, in := range []string{"", "{", `{"v": 1}`, `[]`} {
		if _, err := DecodeMeta([]byte(in)); err == nil {
			t.Errorf("DecodeMeta(%q): want an error", in)
		}
	}
}

// A later version may add kinds. Decoding accepts any well-formed one, so
// that an older binary does not treat what a newer one wrote as garbage and
// delete it; only Encode is closed to the kinds this version knows.
func TestDecodeAcceptsAnUnknownKind(t *testing.T) {
	sidecar := func(kind string) []byte {
		m := sampleMeta()
		b, err := m.Encode()
		if err != nil {
			t.Fatal(err)
		}
		out := strings.Replace(string(b), `"kind": "file"`, `"kind": "`+kind+`"`, 1)
		if out == string(b) {
			t.Fatal("the sidecar does not hold \"kind\": \"file\"")
		}
		return []byte(out)
	}
	for _, kind := range []string{"chart", "index_2", "x", strings.Repeat("k", 32)} {
		m, err := DecodeMeta(sidecar(kind))
		if err != nil || string(m.Kind) != kind {
			t.Errorf("DecodeMeta with kind %q: %v", kind, err)
		}
	}
	for _, kind := range []string{"", "Page", "2fast", "a b", "with.dot", strings.Repeat("k", 33)} {
		if _, err := DecodeMeta(sidecar(kind)); err == nil {
			t.Errorf("DecodeMeta with kind %q: want an error", kind)
		}
	}
}

// Platform is "<os>/<arch>[/<variant>]", or empty (OCI spec §8). It is read
// back into the index and the dashboard, so a malformed one is refused at
// both ends; writing is strict about the kind too, since only a manifest has
// a platform.
func TestMetaPlatform(t *testing.T) {
	manifest := func(platform string) *Meta {
		m := sampleMeta()
		m.Kind, m.Key, m.Name = KindManifest, "manifests/library/nginx/-/sha256/"+m.SHA256, "library/nginx"
		m.Platform = platform
		return m
	}
	for _, platform := range []string{"", "linux/amd64", "linux/arm64/v8", "windows/amd64", "linux/ppc64le", "linux/arm/v7"} {
		b, err := manifest(platform).Encode()
		if err != nil {
			t.Errorf("Encode with platform %q: %v", platform, err)
			continue
		}
		if m, err := DecodeMeta(b); err != nil || m.Platform != platform {
			t.Errorf("DecodeMeta with platform %q: %+v, %v", platform, m, err)
		}
		if platform == "" && strings.Contains(string(b), "platform") {
			t.Errorf("an empty platform must be omitted:\n%s", b)
		}
	}
	for _, platform := range []string{"linux", "Linux/amd64", "linux//amd64", "linux/amd64/v8/x", "/amd64", "linux/amd64/", "linux/am d64", strings.Repeat("a", 40) + "/amd64"} {
		if _, err := manifest(platform).Encode(); err == nil {
			t.Errorf("Encode with platform %q: want an error", platform)
		}
	}
	file := sampleMeta()
	file.Platform = "linux/amd64"
	if _, err := file.Encode(); err == nil {
		t.Error("Encode must refuse a platform on a kind that has none")
	}
}

// A blob reference names its blob by its key, and the blob is stored under
// its digest: a sidecar in which the two disagree cannot be mapped to any
// bytes, so it is not a sidecar at all (OCI spec §6.1).
func TestMetaOfABlobNamesItsDigest(t *testing.T) {
	blob := sampleMeta()
	blob.Kind, blob.Key = KindBlob, "blobs/sha256/"+blob.SHA256
	b, err := blob.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeMeta(b); err != nil {
		t.Fatalf("DecodeMeta: %v", err)
	}
	for name, breakIt := range map[string]func(*Meta){
		"another digest":    func(m *Meta) { m.Key = "blobs/sha256/" + strings.Repeat("cd", 32) },
		"not a blob key":    func(m *Meta) { m.Key = "files/requests/requests-2.32.3.whl" },
		"another algorithm": func(m *Meta) { m.Key = "blobs/sha512/" + m.SHA256 },
	} {
		m := sampleMeta()
		m.Kind, m.Key = KindBlob, "blobs/sha256/"+m.SHA256
		breakIt(m)
		if _, err := m.Encode(); err == nil {
			t.Errorf("%s: Encode must fail", name)
		}
		good := sampleMeta()
		good.Kind, good.Key = KindBlob, "blobs/sha256/"+good.SHA256
		b, _ := good.Encode()
		bad := strings.Replace(string(b), `"key": "`+good.Key+`"`, `"key": "`+m.Key+`"`, 1)
		if _, err := DecodeMeta([]byte(bad)); err == nil {
			t.Errorf("%s: DecodeMeta must fail", name)
		}
	}
}
