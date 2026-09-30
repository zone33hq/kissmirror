package hf

import (
	"bytes"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

var fuzzRoutes = []string{
	"/api/models/org/m", "/api/models/gpt2/revision/main", "/api/datasets/o/d/revision/refs%2Fconvert%2Fparquet",
	"/api/models/org/m/tree/main/onnx%2Fx", "/api/models/org/m/paths-info/v1.0", "/org/m/resolve/main/config.json",
	"/gpt2/resolve/" + sha1Hex + "/a/b.bin", "/datasets/o/d/resolve/refs%2Fpr%2F1/default/train/0000.parquet",
	"/org/resolve/resolve/main/f", "/o/m/resolve/ma%69n/%7E.json", "/o/m/resolve/main/a%2F..%2Fb", "/api/models/o/m/tree/main/~",
}

// keysOf is every key a route may write: its ref, and the info, a tree page
// and the blobs of a commit (sha1Hex stands for the commit it resolves to).
func keysOf(rt route, query string) []string {
	keys := []string{refKey(rt.repo, rt.rev), infoKey(rt.repo, sha1Hex), sha256Key(strings.Repeat("a", 64)), gitSHA1Key(sha1Hex)}
	if rt.kind == routeTree {
		keys = append(keys, treeKey(rt.repo, sha1Hex, rt.path, query))
	}
	return keys
}

// canonical writes a route back as the mirror would: the id as it is, the
// revision escaped once, the path escaped segment by segment.
func canonical(rt route) string {
	rev := url.PathEscape(rt.rev)
	switch rt.kind {
	case routeResolve:
		return rt.before + rt.repo.id + "/resolve/" + rev + "/" + escapePath(rt.path)
	case routeTree:
		p := ""
		if rt.path != "" {
			p = "/" + escapePath(rt.path)
		}
		return rt.before + rt.repo.id + "/tree/" + rev + p
	case routePathsInfo:
		return rt.before + rt.repo.id + "/paths-info/" + rev
	}
	if rt.rev == "" {
		return rt.before + rt.repo.id
	}
	return rt.before + rt.repo.id + "/revision/" + rev
}

// FuzzParseRoute checks the path parser and the names together (U12):
// whatever a client sends, an accepted route names keys that are valid,
// whose repo the index reads back, and that the canonical spelling of the
// same request gives again, so that no two spellings of one object are two
// keys.
func FuzzParseRoute(f *testing.F) {
	for _, s := range fuzzRoutes {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, path string) {
		rt, err := parseRoute(path)
		if err != nil || rt.kind == routeNone || rt.kind == routeXetToken {
			return
		}
		if !validID(rt.repo.id) || (rt.rev != "" && !validRevision(rt.rev)) || (rt.path != "" && !validPath(rt.path)) {
			t.Fatalf("%q accepted as %+v", path, rt)
		}
		keys := keysOf(rt, "expand=false&recursive=true")
		for _, k := range keys {
			if err := store.ValidateKey(k); err != nil {
				t.Fatalf("%q gives the invalid key %q: %v", path, k, err)
			}
			want := rt.repo.name()
			if isRefKey(k) {
				// A ref is keyed by the id lowercased (refKey).
				want = repoID{dataset: rt.repo.dataset, id: strings.ToLower(rt.repo.id)}.name()
			}
			if !strings.HasPrefix(k, "blobs/") && packageName(k) != want {
				t.Fatalf("PackageName(%q) = %q, want %q", k, packageName(k), want)
			}
		}
		again, err := parseRoute(canonical(rt))
		if err != nil || again.repo != rt.repo || again.rev != rt.rev || again.path != rt.path || again.kind != rt.kind {
			t.Fatalf("%q: the canonical spelling %q reads as %+v, %v", path, canonical(rt), again, err)
		}
		if !slices.Equal(keysOf(again, "expand=false&recursive=true"), keys) {
			t.Fatalf("%q: two spellings, two keys", path)
		}
	})
}

// FuzzKeysNoPrefix checks the rule of OCI spec §6.3 for hf (U7, U11): no key
// of any request is a directory of a key of any other, so that no object
// can sit where another's children are.
func FuzzKeysNoPrefix(f *testing.F) {
	for i, a := range fuzzRoutes {
		f.Add(a, fuzzRoutes[(i+3)%len(fuzzRoutes)], "", "data")
	}
	f.Fuzz(func(t *testing.T, a, b, qa, pb string) {
		ra, errA := parseRoute(a)
		rb, errB := parseRoute(b)
		if errA != nil || errB != nil || ra.kind == routeNone || rb.kind == routeNone || ra.kind == routeXetToken || rb.kind == routeXetToken {
			return
		}
		ka := keysOf(ra, qa)
		kb := keysOf(rb, qa)
		if validPath(pb) {
			kb = append(kb, treeKey(rb.repo, sha1Hex, pb, qa))
		}
		for _, x := range ka {
			for _, y := range kb {
				if strings.HasPrefix(y, x+"/") || strings.HasPrefix(x, y+"/") {
					t.Fatalf("%q and %q: %q and %q", a, b, x, y)
				}
				if isRefKey(x) != isRefKey(y) && foldedDirsMeet(x, y) {
					t.Fatalf("%q and %q: %q and %q share a directory spelled two ways", a, b, x, y)
				}
			}
		}
	})
}

// isRefKey reports whether k is a ref's key, the one key whose id is
// lowercased (refKey).
func isRefKey(k string) bool { return strings.HasPrefix(k, refsTop+"/") }

// foldedDirsMeet reports whether two keys have a directory that a store
// ignoring case takes for one and that they spell two ways (the re-review
// of Plan U, R-M3): the directory the first key made is the other's, and
// the store's walk, which reads a sidecar back only under the path its key
// names, would pass over the objects of one of them.
func foldedDirsMeet(x, y string) bool {
	xs, ys := strings.Split(x, "/"), strings.Split(y, "/")
	for i := 0; i < len(xs)-1 && i < len(ys)-1; i++ {
		if !strings.EqualFold(xs[i], ys[i]) {
			return false
		}
		if xs[i] != ys[i] {
			return true
		}
	}
	return false
}

// FuzzStripXet checks the JSON rewriter (§10): what it gives is JSON with
// no xetHash member anywhere, and a document that had none comes out as
// the same document.
func FuzzStripXet(f *testing.F) {
	for _, s := range []string{
		`[{"type":"file","oid":"x","size":1,"lfs":{"oid":"y"},"xetHash":"z","path":"a"}]`,
		`{"xetHash":1,"a":[{"b":{"xetHash":[1,2]}}]}`, `{"a":1.50e3,"b":"<é>"}`, `[]`, `null`, `"xetHash"`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, doc []byte) {
		out, err := stripXet(doc)
		if err != nil {
			return
		}
		if len(out) > 2*len(doc) { // the bound stripXet states (review of Task 5)
			t.Fatalf("%q: len(out)=%d > 2*len(doc)=%d", doc, len(out), 2*len(doc))
		}
		var got any
		dec := json.NewDecoder(bytes.NewReader(out))
		dec.UseNumber()
		if err := dec.Decode(&got); err != nil {
			t.Fatalf("%q gives %q, not JSON: %v", doc, out, err)
		}
		if hasXet(got) {
			t.Fatalf("%q gives %q, with xetHash", doc, out)
		}
		var in any
		dec = json.NewDecoder(bytes.NewReader(doc))
		dec.UseNumber()
		if dec.Decode(&in) == nil && !hasXet(in) && !reflect.DeepEqual(in, got) {
			t.Fatalf("%q changed into %q", doc, out)
		}
	})
}

func hasXet(v any) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if k == xetKey || hasXet(e) {
				return true
			}
		}
	case []any:
		for _, e := range x {
			if hasXet(e) {
				return true
			}
		}
	}
	return false
}

// FuzzParseInfo checks that an info from the upstream, whatever it holds,
// gives only files the mirror can name and verify (U1).
func FuzzParseInfo(f *testing.F) {
	f.Add([]byte(`{"id":"a/b","sha":"` + sha1Hex + `","gated":"auto","siblings":[{"rfilename":"x/y.bin","blobId":"` + sha1Hex + `","size":3,"lfs":{"sha256":"` + strings.Repeat("0", 64) + `","size":3}}]}`))
	f.Add([]byte(`{"id":"a","sha":"` + sha1Hex + `","siblings":[{"rfilename":"../x","blobId":"` + sha1Hex + `","size":-1}]}`))
	f.Fuzz(func(t *testing.T, body []byte) {
		in, err := parseInfo(body)
		if err != nil {
			return
		}
		if !validID(in.id) || !isCommit(in.sha) {
			t.Fatalf("%+v", in)
		}
		for p, e := range in.files {
			if !validPath(p) || !isHex(e.oid, 40) || e.size < 0 || (e.sha256 != "" && !isHex(e.sha256, 64)) {
				t.Fatalf("%q: %+v", p, e)
			}
		}
		for d := range in.dirs {
			if !validPath(d) {
				t.Fatalf("dir %q", d)
			}
		}
	})
}

// FuzzRequestInputs checks what a client sends besides the path: a
// paths-info body (U9), a tree query (U11) and a Link the upstream sends.
// What is accepted is what the Hub reads, and nothing else.
func FuzzRequestInputs(f *testing.F) {
	f.Add("application/x-www-form-urlencoded", "paths=a&paths=b/c&expand=true", "recursive=true&expand=false&limit=5&cursor=abc", `<https://h/x?cursor=ab%3D>; rel="next"`)
	f.Add("application/json", `{"paths":["a","a"],"expand":true}`, "cursor=%00", `<x>; rel="prev"`)
	f.Fuzz(func(t *testing.T, ct, body, query, link string) {
		if paths, _, ok := readPathsInfo(ct, []byte(body)); ok {
			if len(paths) == 0 || !slices.IsSorted(paths) || len(slices.Compact(slices.Clone(paths))) != len(paths) {
				t.Fatalf("paths %q", paths)
			}
			for _, p := range paths {
				if !validPath(p) {
					t.Fatalf("path %q", p)
				}
			}
		}
		if v, err := url.ParseQuery(query); err == nil {
			if q, ok := treeQuery(v); ok {
				for k := range q {
					if k != "recursive" && k != "expand" && k != "limit" && k != "cursor" {
						t.Fatalf("query key %q", k)
					}
				}
				if c := q.Get("cursor"); c != "" && !validCursor(c) {
					t.Fatalf("cursor %q", c)
				}
			}
		}
		if c, err := nextCursor(link); err == nil && c != "" && !validCursor(c) {
			t.Fatalf("cursor %q of %q", c, link)
		}
	})
}
