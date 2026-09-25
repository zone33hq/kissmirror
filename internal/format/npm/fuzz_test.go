package npm

import (
	"bytes"
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/format"
)

// fuzzDecode reads JSON the way the invariant compares it: numbers as
// written, so that a rewrite that rounds one is caught.
func fuzzDecode(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// FuzzRewrite is the invariant of npm spec §4.2 over any input: what the
// rewriter produces is JSON; every top-level field but versions is what the
// upstream wrote; every version it keeps is the upstream's, but for a
// dist.tarball that now points at the mirror, under the package's own name.
// Duplicate keys are read the way encoding/json reads them, the last one
// winning, and the seeds include documents that have them.
func FuzzRewrite(f *testing.F) {
	f.Add([]byte(fullDoc))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"x/-/x-1.tgz"}}}}`))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"https://registry.example/download/x"}}},"dist-tags":{"latest":"1"}}`))
	f.Add([]byte(`{"versions":null}`))
	f.Add([]byte(`{"a":1,"a":2,"versions":{"1":{"dist":{"tarball":"https://registry.example/x-1.tgz","k":1,"k":2}}}}`))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"https://registry.example/é-1.tgz"}}}}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{"versions":{"1":{"dist":{"tarball":"https://evil.example/x-1.tgz"},"dist":{"tarball":"https://registry.example/x-1.tgz"}},"1":{"dist":{}}}}`))
	f.Add([]byte(` {"vers\u0069ons":{"1":{"d\u0069st":{"tarball":"https://registry.example/x-1.tgz"}}}, "versions":null} `))
	f.Fuzz(func(t *testing.T, doc []byte) {
		d, err := rewrite(doc, "x", docURL, nil)
		if err != nil {
			return
		}
		// The rendered copy names no host, and nothing else can look like
		// the place where the base goes (review 1 C1).
		if n := bytes.Count(d.body, []byte(sentinel)); n != d.bases {
			t.Fatalf("%d sentinels in the rendered copy, %d counted", n, d.bases)
		}
		out := expand(d.body, base)
		if len(out) != expandedLen(len(d.body), d.bases, baseText(base)) {
			t.Fatalf("the length announced is not the length sent")
		}
		got, err := fuzzDecode(out)
		if err != nil {
			t.Fatalf("the rewrite is not JSON: %v\n%s", err, out)
		}
		want, err := fuzzDecode(doc)
		if err != nil {
			t.Fatalf("a document that is not JSON was rewritten: %q", doc)
		}
		g, w := got.(map[string]any), want.(map[string]any)
		for k, v := range w {
			if k == "versions" {
				continue
			}
			if !reflect.DeepEqual(g[k], v) {
				t.Fatalf("field %q changed: %v became %v", k, v, g[k])
			}
		}
		gv, _ := g["versions"].(map[string]any)
		wv, _ := w["versions"].(map[string]any)
		for v, gotVersion := range gv {
			wantVersion, ok := wv[v]
			if !ok {
				t.Fatalf("version %q appeared from nowhere", v)
			}
			dist := gotVersion.(map[string]any)["dist"].(map[string]any)
			tb, _ := dist["tarball"].(string)
			if !strings.HasPrefix(tb, base+"/x/-/") || !strings.HasSuffix(tb, ".tgz") {
				t.Fatalf("version %q: tarball %q is not the mirror's", v, tb)
			}
			file, err := url.PathUnescape(strings.TrimPrefix(tb, base+"/x/-/"))
			if err != nil || !validFile(file) {
				t.Fatalf("version %q: the tarball %q names no valid file", v, tb)
			}
			dist["tarball"] = wantVersion.(map[string]any)["dist"].(map[string]any)["tarball"]
			if !reflect.DeepEqual(gotVersion, wantVersion) {
				t.Fatalf("version %q changed beyond its tarball:\n got %v\nwant %v", v, gotVersion, wantVersion)
			}
		}
	})
}

// FuzzName holds the name rules to what the store and the URLs need: a name
// validName accepts is a key segment pair the store takes, and it names
// itself through the upstream's escaped form.
func FuzzName(f *testing.F) {
	for _, s := range []string{"lodash", "@types/node", "JSONStream", "..", "@a/..", "a/b", "@x/y/z", "-", "\x00", "ü"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if !validName(name) {
			return
		}
		for _, key := range []string{docKey(name, true), docKey(name, false), tarballKey(name, "a-1.tgz")} {
			if !validKey(key) {
				t.Fatalf("validName(%q) but the key %q is not one the store takes", name, key)
			}
			if got := New(format.Deps{}).PackageName(key); got != name {
				t.Fatalf("PackageName(%q) = %q, want %q", key, got, name)
			}
		}
		if u, err := url.PathUnescape(escapedName(name)); err != nil || u != name {
			t.Fatalf("escapedName(%q) = %q, which reads back as %q (%v)", name, escapedName(name), u, err)
		}
		segs := strings.Split(name, "/")
		got, rest, ok := splitName(segs)
		if !ok || got != name || len(rest) != 0 {
			t.Fatalf("splitName(%q) = %q, %v, %v", name, got, rest, ok)
		}
	})
}

// FuzzStripLegacy holds the audit stripper (review 1 I1, re-review 1 N1)
// to its promises over any body, legacy or bulk: it never panics; what it
// makes of JSON is JSON; a body it takes nothing out of goes as it came;
// and no name to take out is left where it looks, whatever the nesting,
// the duplicates or the escapes. It reads each body once, so a deep seed
// takes no longer than a flat one of its size.
func FuzzStripLegacy(f *testing.F) {
	f.Add([]byte(legacyAudit), false)
	f.Add([]byte(`{"@myco/a":["1"],"lodash":["4.17.20"]}`), true)
	f.Add([]byte(`{"dependencies":{"@myco/a":{},"b":{"dependencies":{"@myco/c":1,"d":{"requires":{"@myco/e":"1"}}}}}}`), false)
	f.Add([]byte(`{"install":["@myco/a@1.0.0","x@^1",1,null],"remove":["@myco/b"],"requires":{"@myco/a":"1"}}`), false)
	f.Add([]byte(`{"dependencies":[],"dependencies":{"@myco/a":1},"requires":null}`), false)
	f.Add([]byte(strings.Repeat(`{"dependencies":{"a":`, 200)+`{"requires":{"@myco/z":"1"}}`+strings.Repeat(`}}`, 200)), false)
	f.Add([]byte(` { } `), false)
	f.Add([]byte(`[{"@myco/a":1}]`), true)
	f.Add([]byte(`{"a":`), false)
	drop := func(name string) bool { return strings.HasPrefix(name, "@myco/") }
	f.Fuzz(func(t *testing.T, body []byte, bulk bool) {
		in := bytes.Clone(body)
		out := withoutNames(body, bulk, drop)
		if !bytes.Equal(body, in) {
			t.Fatalf("the body was written to")
		}
		if !json.Valid(body) {
			if !bytes.Equal(out, body) {
				t.Fatalf("a body that is not JSON became %q", out)
			}
			return
		}
		if !json.Valid(out) {
			t.Fatalf("JSON became what is not JSON:\n in %s\nout %s", body, out)
		}
		got, err := fuzzDecode(out)
		if err != nil {
			t.Fatal(err)
		}
		o, ok := got.(map[string]any)
		if !ok {
			return
		}
		if bulk {
			for k := range o {
				if drop(k) {
					t.Fatalf("%q is still in the bulk body %s", k, out)
				}
			}
			return
		}
		fuzzNoPinned(t, o, true, drop, out)
	})
}

// fuzzNoPinned fails the test when a name to take out is left in a legacy
// tree: a key of requires or dependencies at any level, an entry of
// install or remove at the top.
func fuzzNoPinned(t *testing.T, tree map[string]any, top bool, drop func(string) bool, out []byte) {
	t.Helper()
	if req, ok := tree["requires"].(map[string]any); ok {
		for k := range req {
			if drop(k) {
				t.Fatalf("%q is still required in %s", k, out)
			}
		}
	}
	if deps, ok := tree["dependencies"].(map[string]any); ok {
		for k, v := range deps {
			if drop(k) {
				t.Fatalf("%q is still a dependency in %s", k, out)
			}
			if sub, ok := v.(map[string]any); ok {
				fuzzNoPinned(t, sub, false, drop, out)
			}
		}
	}
	if !top {
		return
	}
	for _, list := range []string{"install", "remove"} {
		entries, _ := tree[list].([]any)
		for _, e := range entries {
			if s, ok := e.(string); ok && drop(specName(s)) {
				t.Fatalf("%q is still in %s of %s", s, list, out)
			}
		}
	}
}
