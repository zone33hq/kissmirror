package npm

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// metaDoc reads a captured metadata PUT as the handler does: through
// ReadPut, then ParseMetaPut.
func metaDoc(t *testing.T, file, name string) *MetaPut {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata/metaput", file))
	if err != nil {
		t.Fatal(err)
	}
	put, err := ReadPut(strings.NewReader(string(body)), name, io.Discard, maxUploadNPM)
	if err != nil || put.Publish != nil {
		t.Fatalf("%s: %+v, %v", file, put, err)
	}
	m, err := ParseMetaPut(put.Doc, name)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return m
}

// TestTheMetadataPutsNPMAndPNPMSend are the captured flows (survey §3.4,
// §3.5): npm deprecate, undeprecate and unpublish of demo-lib 1.0.0, 1.1.0
// and 2.0.0, and pnpm deprecate and unpublish of @corp/pn 1.0.0 and 1.1.0.
func TestTheMetadataPutsNPMAndPNPMSend(t *testing.T) {
	none := map[string]string{"1.0.0": "", "1.1.0": "", "2.0.0": ""}
	both := map[string]string{"1.0.0": "use 2.x", "1.1.0": "use 2.x", "2.0.0": ""}
	after := map[string]string{"1.0.0": "", "1.1.0": "use 2.x", "2.0.0": ""}
	for _, c := range []struct {
		file, name string
		current    map[string]string
		unpublish  bool
		rev        string
		want       MetaChange
	}{
		// npm deprecate 'demo-lib@<2' "use 2.x": PUT /demo-lib.
		{"npm-deprecate.json", "demo-lib", none, false, "4-x", MetaChange{Deprecate: map[string]string{"1.0.0": "use 2.x", "1.1.0": "use 2.x"}}},
		// Sent again, it changes nothing.
		{"npm-deprecate.json", "demo-lib", both, false, "4-x", MetaChange{Deprecate: map[string]string{}}},
		// npm undeprecate demo-lib@1.0.0: "" clears.
		{"npm-undeprecate.json", "demo-lib", both, false, "5-x", MetaChange{Deprecate: map[string]string{"1.0.0": ""}}},
		// npm unpublish demo-lib@1.1.0: PUT /demo-lib/-rev/6-x without it.
		{"npm-unpublish.json", "demo-lib", after, true, "6-x", MetaChange{Removed: []string{"1.1.0"}, Deprecate: map[string]string{}}},
		// Without a _rev in the URL, a version left out stays.
		{"npm-unpublish.json", "demo-lib", after, false, "6-x", MetaChange{Deprecate: map[string]string{}}},
		{"pnpm-deprecate.json", "@corp/pn", map[string]string{"1.0.0": "", "1.1.0": ""}, false, "10-x", MetaChange{Deprecate: map[string]string{"1.0.0": "old"}}},
		{"pnpm-unpublish.json", "@corp/pn", map[string]string{"1.0.0": "old", "1.1.0": ""}, true, "11-x", MetaChange{Removed: []string{"1.0.0"}, Deprecate: map[string]string{}}},
	} {
		m := metaDoc(t, c.file, c.name)
		if m.Rev != c.rev {
			t.Errorf("%s: _rev %q", c.file, m.Rev)
		}
		got, err := m.Diff(c.current, c.unpublish)
		if err != nil {
			t.Errorf("%s: %v", c.file, err)
			continue
		}
		if !reflect.DeepEqual(*got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.file, *got, c.want)
		}
	}
}

func wantMetaRefusal(t *testing.T, err error, status int, want string) {
	t.Helper()
	var r *Refusal
	if !errors.As(err, &r) || r.Status != status || !strings.Contains(r.Msg, want) {
		t.Errorf("got %v, want a %d saying %q", err, status, want)
	}
}

// TestMetadataPutRefusals proves each refusal of ParseMetaPut and Diff.
func TestMetadataPutRefusals(t *testing.T) {
	for doc, want := range map[string]string{
		`{"versions":{}`: "not a JSON document",
		`{"a":` + strings.Repeat("[", 64) + strings.Repeat("]", 64) + `,"versions":{}}`: "nested at most 64 deep",
		`[]`:                                        "not a JSON object",
		`{"name":"other","versions":{}}`:            `name "\"other\"" is not the package of the URL, demo-lib`,
		`{"_id":"other","versions":{}}`:             `_id "\"other\"" is not the package`,
		`{"_rev":1,"versions":{}}`:                  "_rev is not a string",
		`{"versions":{},"versions":{}}`:             `the body has two "versions" members`,
		`{}`:                                        "the body has no versions object",
		`{"versions":[]}`:                           "the body has no versions object",
		`{"versions":{"1.0.0":{},"1.0.0":{}}}`:      `lists version "1.0.0" twice`,
		`{"versions":{"1.0.0":{},"1.0.\u0030":{}}}`: `lists version "1.0.0" twice`,
		`{"versions":{"1.0.0":"x"}}`:                `version "1.0.0" of the body is not an object`,
		`{"versions":{"1.0.0":{"deprecated":"a","deprecated":""}}}`:                             "has two deprecated members",
		`{"versions":{"1.0.0":{"deprecated":true}}}`:                                            "deprecated is not a string",
		`{"versions":{"1.0.0":{"deprecated":"` + strings.Repeat("a", MaxDeprecation+1) + `"}}}`: "longer than 1024 bytes",
		`{"versions":{"1.0.0":{"deprecated":"a\nb"}}}`:                                          "not printable text",
		`{"versions":{"1.0.0":{"deprecated":"a\u0000b"}}}`:                                      "not printable text",
		`{"versions":{"1.0.0":{"deprecated":"\ud800"}}}`:                                        "not printable text",
	} {
		_, err := ParseMetaPut([]byte(doc), "demo-lib")
		wantMetaRefusal(t, err, http.StatusBadRequest, want)
	}
	if m, err := ParseMetaPut([]byte(`{"versions":{"1.0.0":{"deprecated":"`+strings.Repeat("é", MaxDeprecation/2)+`"}},"_rev":null}`), "demo-lib"); err != nil || len(m.Deprecated["1.0.0"]) != MaxDeprecation {
		t.Errorf("a message of %d bytes: %v", MaxDeprecation, err)
	}
	_, err := ParseMetaPut(make([]byte, MaxMetaPut+1), "demo-lib")
	wantMetaRefusal(t, err, http.StatusRequestEntityTooLarge, "larger than 67108864 bytes")

	m, err := ParseMetaPut([]byte(`{"versions":{"1.0.0":{},"9.9.9":{"deprecated":"x"}}}`), "demo-lib")
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Diff(map[string]string{"1.0.0": ""}, false)
	wantMetaRefusal(t, err, http.StatusBadRequest, `version "9.9.9" is not a version of the package`)

	m, _ = ParseMetaPut([]byte(`{"versions":{"1.0.0":{}}}`), "demo-lib")
	_, err = m.Diff(map[string]string{"1.0.0": "", "1.1.0": "", "2.0.0": ""}, true)
	wantMetaRefusal(t, err, http.StatusBadRequest, "one version at a time: this one would remove 2")

	m, _ = ParseMetaPut([]byte(`{"versions":{"1.0.0":{"deprecated":"x"}}}`), "demo-lib")
	_, err = m.Diff(map[string]string{"1.0.0": "", "1.1.0": ""}, true)
	wantMetaRefusal(t, err, http.StatusBadRequest, "cannot change deprecations too")

	// Every version left out, one at a time or all: only the one.
	m, _ = ParseMetaPut([]byte(`{"versions":{}}`), "demo-lib")
	if c, err := m.Diff(map[string]string{"1.0.0": ""}, true); err != nil || !reflect.DeepEqual(c.Removed, []string{"1.0.0"}) {
		t.Errorf("%+v, %v", c, err)
	}
}

// TestTheVersionsOfAMetadataPutAreBounded: maxPackageVersions are read,
// one more is not.
func TestTheVersionsOfAMetadataPutAreBounded(t *testing.T) {
	doc := func(n int) []byte {
		var b strings.Builder
		b.WriteString(`{"versions":{`)
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"1.0.%d":{"deprecated":""}`, i)
		}
		b.WriteString("}}")
		return []byte(b.String())
	}
	if m, err := ParseMetaPut(doc(maxPackageVersions), "x"); err != nil || len(m.Versions) != maxPackageVersions {
		t.Errorf("%d versions: %v", maxPackageVersions, err)
	}
	_, err := ParseMetaPut(doc(maxPackageVersions+1), "x")
	wantMetaRefusal(t, err, http.StatusBadRequest, "more than 10000 versions")
}
