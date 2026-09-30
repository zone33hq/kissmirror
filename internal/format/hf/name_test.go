package hf

import (
	"net/url"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/store"
)

const sha1Hex = "f171d7baecaf37b5da5a3616d8833b9969753535"

// The routes of AI spec §5.2 as the clients send them (survey §8.5), read
// from the escaped path.
func TestParseRoute(t *testing.T) {
	for _, c := range []struct {
		path string
		want route
	}{
		{"/api/models/org/m", route{kind: routeInfo, repo: repoID{id: "org/m"}, before: "/api/models/"}},
		{"/api/models/gpt2", route{kind: routeInfo, repo: repoID{id: "gpt2"}, before: "/api/models/"}},
		{"/api/models/org/m/revision/main", route{kind: routeInfo, repo: repoID{id: "org/m"}, rev: "main", before: "/api/models/", after: "/revision/main"}},
		{"/api/models/gpt2/revision/main", route{kind: routeInfo, repo: repoID{id: "gpt2"}, rev: "main", before: "/api/models/", after: "/revision/main"}},
		{"/api/datasets/o/d/revision/refs%2Fconvert%2Fparquet", route{kind: routeInfo, repo: repoID{dataset: true, id: "o/d"}, rev: "refs/convert/parquet", before: "/api/datasets/", after: "/revision/refs%2Fconvert%2Fparquet"}},
		{"/api/models/org/m/tree/" + sha1Hex, route{kind: routeTree, repo: repoID{id: "org/m"}, rev: sha1Hex, before: "/api/models/", after: "/tree/" + sha1Hex}},
		{"/api/datasets/o/d/tree/main/data%2Ftrain/x", route{kind: routeTree, repo: repoID{dataset: true, id: "o/d"}, rev: "main", path: "data/train/x", before: "/api/datasets/", after: "/tree/main/data%2Ftrain/x"}},
		{"/api/models/gpt2/tree/main/onnx", route{kind: routeTree, repo: repoID{id: "gpt2"}, rev: "main", path: "onnx", before: "/api/models/", after: "/tree/main/onnx"}},
		{"/api/models/org/m/paths-info/main", route{kind: routePathsInfo, repo: repoID{id: "org/m"}, rev: "main", before: "/api/models/", after: "/paths-info/main"}},
		{"/api/models/org/m/xet-read-token/main", route{kind: routeXetToken}},
		{"/org/m/resolve/main/config.json", route{kind: routeResolve, repo: repoID{id: "org/m"}, rev: "main", path: "config.json", before: "/", after: "/resolve/main/config.json"}},
		{"/gpt2/resolve/main/config.json", route{kind: routeResolve, repo: repoID{id: "gpt2"}, rev: "main", path: "config.json", before: "/", after: "/resolve/main/config.json"}},
		{"/org/m/resolve/main/onnx%2Fmodel.onnx", route{kind: routeResolve, repo: repoID{id: "org/m"}, rev: "main", path: "onnx/model.onnx", before: "/", after: "/resolve/main/onnx%2Fmodel.onnx"}},
		{"/datasets/o/d/resolve/refs%2Fconvert%2Fparquet/default/train/0000.parquet", route{kind: routeResolve, repo: repoID{dataset: true, id: "o/d"}, rev: "refs/convert/parquet", path: "default/train/0000.parquet", before: "/datasets/", after: "/resolve/refs%2Fconvert%2Fparquet/default/train/0000.parquet"}},
		// The ambiguity of U12: segment 2 wins.
		{"/org/resolve/resolve/main/f", route{kind: routeResolve, repo: repoID{id: "org/resolve"}, rev: "main", path: "f", before: "/", after: "/resolve/main/f"}},
		{"/resolve/resolve/main/f", route{kind: routeResolve, repo: repoID{id: "resolve"}, rev: "main", path: "f", before: "/", after: "/resolve/main/f"}},
		// Paths the mirror does not serve.
		{"/api/datasets/o/d/parquet", route{}},
		{"/api/datasets/o/d/parquet/default/train", route{}},
		{"/api/models/org/m/revision/refs/convert/parquet", route{}},
		{"/api/spaces/o/s", route{}},
		{"/api/models", route{}},
		{"/spaces/o/s/resolve/main/app.py", route{}},
		{"/models/o/m/resolve/main/x", route{}},
		{"/api/agent-harnesses", route{}},
		{"/", route{}},
		{"/o/m/blob/main/x", route{}},
	} {
		got, err := parseRoute(c.path)
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v; want %+v", c.path, got, err, c.want)
		}
	}
}

// What cannot name anything the Hub holds is a 400 before any key (U12).
func TestParseRouteRefuses(t *testing.T) {
	for _, p := range []string{
		"/org/m/resolve/main/..%2Fetc",
		"/org/m/resolve/main/a/../b",
		"/org/m/resolve/main/a//b",
		"/org/m/resolve/main/a/./b",
		"/org/m/resolve/main/a%5Cb",
		"/org/m/resolve/main/a%00b",
		"/org/m/resolve/main/dir/",
		"/org/m/resolve/%7Edefault/x",
		"/org/m/resolve/ma%20in/x",
		"/org/m/resolve/a..b/x",
		"/org/m/resolve/%2Fmain/x",
		"/org/m/resolve/main%zz/x",
		"/o--x/m/resolve/main/x",
		"/o/m.git/resolve/main/x",
		"/%67pt2/resolve/main/x",
		"/-o/m/resolve/main/x",
		"/api/models/o/m%2Fx/revision/main",
		"/api/models/o/m/tree/main/..",
		"/api/models/o/m/revision/" + strings.Repeat("a", 201),
		"/org/m/resolve/main/" + strings.Repeat("a", 256),
	} {
		if rt, err := parseRoute(p); err == nil {
			t.Errorf("%s: accepted as %+v", p, rt)
		}
	}
}

// A revision is decoded once and escaped once (U12): every spelling of one
// revision is one key segment.
func TestRevisionSpellings(t *testing.T) {
	for _, spellings := range [][]string{
		{"refs%2Fconvert%2Fparquet", "refs%2fconvert%2fparquet", "%72efs%2Fconvert%2Fparquet"},
		{"main", "m%61in", "%6D%61%69%6E"},
		{"v1.0", "v1%2E0"},
	} {
		want := ""
		for _, s := range spellings {
			rev, err := parseRevision(s)
			if err != nil {
				t.Fatalf("%s: %v", s, err)
			}
			seg := refSegment(rev)
			if want == "" {
				want = seg
			}
			if seg != want {
				t.Errorf("%s gives %s, %s gives %s", spellings[0], want, s, seg)
			}
		}
	}
	if got := refSegment("refs/convert/parquet"); got != "refs%2Fconvert%2Fparquet" {
		t.Errorf("refSegment: %s", got)
	}
	if got := refSegment(""); got != defaultRef {
		t.Errorf("the default branch: %s", got)
	}
	if validRevision(defaultRef) {
		t.Error("~default is a revision")
	}
	// A revision whose escaped form does not fit a key segment (84 '!' are
	// 252 bytes escaped; the FuzzParseRoute crasher) is hashed, as a long
	// tree path is, and stays apart from every other (the review of Plan U,
	// U-M3).
	for _, rev := range []string{strings.Repeat("!", 84), strings.Repeat("é", 50), strings.Repeat("a", maxRevision)} {
		seg := refSegment(rev)
		if err := store.ValidateKey(refKey(repoID{id: "o/m"}, rev)); err != nil {
			t.Errorf("%.20s: %v", rev, err)
		}
		if len(url.PathEscape(rev)) > 250 && (!strings.HasPrefix(seg, "~sha256-") || seg == refSegment(rev+"!")) {
			t.Errorf("%.20s: %s", rev, seg)
		}
	}
}

// The keys of §6.1 as U2, U4 and U11 fix them, and each is a valid store key.
func TestKeys(t *testing.T) {
	m := repoID{id: "org/m"}
	d := repoID{dataset: true, id: "o/d"}
	for _, c := range []struct{ got, want string }{
		{refKey(m, "main"), "refs/models/org/m/-/main"},
		{refKey(m, ""), "refs/models/org/m/-/~default"},
		{refKey(d, "refs/convert/parquet"), "refs/datasets/o/d/-/refs%2Fconvert%2Fparquet"},
		{infoKey(repoID{id: "gpt2"}, sha1Hex), "models/gpt2/-/commits/" + sha1Hex + "/info.json"},
		{treeKey(m, sha1Hex, "", "expand=false&recursive=true"), "models/org/m/-/commits/" + sha1Hex + "/tree/~/b18c1ad6bd470042160c487343631a8279f325fc43c8e366396b367badbe88d0"},
		{treeSegment("data/train"), "data%2Ftrain"},
		{treeSegment("~"), "%7E"},
		{treeSegment("a~b"), "a%7Eb"},
		{sha256Key(strings.Repeat("a", 64)), "blobs/sha256/" + strings.Repeat("a", 64)},
		{gitSHA1Key(sha1Hex), "blobs/gitsha1/" + sha1Hex},
	} {
		if c.got != c.want {
			t.Errorf("got %s, want %s", c.got, c.want)
		}
		if strings.HasPrefix(c.want, "models/") || strings.HasPrefix(c.want, "datasets/") || strings.HasPrefix(c.want, "blobs/") || strings.HasPrefix(c.want, "refs/") {
			if err := store.ValidateKey(c.got); err != nil {
				t.Errorf("%s: %v", c.got, err)
			}
		}
	}
	// A ref is keyed by the id lowercased, the Hub's ids being
	// case-insensitive: the case variants a client invents share one ref,
	// one object and one upstream request (the review of Plan U, U-M6).
	if refKey(repoID{id: "ORG/M"}, "main") != refKey(m, "main") || refKey(repoID{id: "GPT2"}, "") != "refs/models/gpt2/-/~default" {
		t.Errorf("a case variant's ref: %s", refKey(repoID{id: "ORG/M"}, "main"))
	}
	if refKey(repoID{id: "gpt2"}, "") == refKey(repoID{id: "gpt2/x"}, "") {
		t.Error("a legacy id shares a two-segment id's ref")
	}
	// The refs live apart from the ids' other keys (the re-review of Plan
	// U, R-M3): a mixed-case id's ref, keyed lowercased, makes no directory
	// that a store ignoring case would take for the canonical id's, whose
	// infos and tree pages the walk would then pass over.
	mixed := repoID{id: "Org/Mixed"}
	for _, k := range []string{infoKey(mixed, sha1Hex), treeKey(mixed, sha1Hex, "", ""), sha256Key(strings.Repeat("a", 64))} {
		if foldedDirsMeet(refKey(mixed, "main"), k) {
			t.Errorf("%s and %s share a directory spelled two ways", refKey(mixed, "main"), k)
		}
	}
	long := strings.Repeat("dir/", 100) + "x"
	seg := treeSegment(long)
	if !strings.HasPrefix(seg, "~sha256-") || len(seg) > 250 {
		t.Errorf("a long path: %s", seg)
	}
	if err := store.ValidateKey(treeKey(m, sha1Hex, long, "")); err != nil {
		t.Error(err)
	}
}

// The index reads the repo id back from every key but a blob's (§6.5).
func TestPackageName(t *testing.T) {
	for key, want := range map[string]string{
		refKey(repoID{id: "org/m"}, "main"):                          "org/m",
		refKey(repoID{id: "gpt2"}, ""):                               "gpt2",
		infoKey(repoID{dataset: true, id: "o/d"}, sha1Hex):           "datasets/o/d",
		treeKey(repoID{dataset: true, id: "squad"}, sha1Hex, "", ""): "datasets/squad",
		sha256Key(strings.Repeat("a", 64)):                           "",
		gitSHA1Key(sha1Hex):                                          "",
		refKey(repoID{dataset: true, id: "O/D"}, "v1"):               "datasets/o/d",
		"refs/models/org/m/x/-/main":                                 "",
		"refs/models/org":                                            "",
		"refs/other/org/m/-/main":                                    "",
		"models/org/m/-/refs/main":                                   "",
		"models/org":                                                 "",
		"other/org/m/-/commits/" + sha1Hex + "/info.json":            "",
	} {
		if got := packageName(key); got != want {
			t.Errorf("PackageName(%s) = %q, want %q", key, got, want)
		}
	}
}

func TestValidID(t *testing.T) {
	for id, want := range map[string]bool{
		"gpt2": true, "openai-community/gpt2": true, "Org_1/m.v2": true, "a/b/c": false, "": false,
		"a/": false, "/a": false, "-a/b": false, "a/b-": false, "a--b/c": false, "a/b..c": false,
		"a/b.git": false, "a b/c": false, "a/" + strings.Repeat("x", 97): false, "é/x": false, "-": false,
	} {
		if validID(id) != want {
			t.Errorf("validID(%q) = %v", id, !want)
		}
	}
}
