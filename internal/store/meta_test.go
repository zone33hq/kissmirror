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
		"version":    func(m *Meta) { m.V = 2 },
		"repo":       func(m *Meta) { m.Repo = "Bad" },
		"key":        func(m *Meta) { m.Key = "../x" },
		"kind":       func(m *Meta) { m.Kind = "blob" },
		"size":       func(m *Meta) { m.Size = -1 },
		"sha256":     func(m *Meta) { m.SHA256 = "abc" },
		"sha256 hex": func(m *Meta) { m.SHA256 = strings.Repeat("zz", 32) },
		"fetched_at": func(m *Meta) { m.FetchedAt = time.Time{} },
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
