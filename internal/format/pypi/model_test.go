package pypi

import "testing"

func TestFileHashPrefersSHA256(t *testing.T) {
	f := File{Hashes: map[string]string{"md5": "bb", "sha256": "aa", "blake2b": "cc"}}
	if n, v := f.Hash(); n != "sha256" || v != "aa" {
		t.Errorf("Hash = %q, %q", n, v)
	}
	// Without sha256, the first name in order, so that two renderings agree.
	f = File{Hashes: map[string]string{"md5": "bb", "blake2b": "cc"}}
	if n, v := f.Hash(); n != "blake2b" || v != "cc" {
		t.Errorf("Hash = %q, %q", n, v)
	}
	if n, _ := (File{}).Hash(); n != "" {
		t.Error("a file with no hash gave one")
	}
	// A value that cannot go into a URL fragment is not a hash.
	f = File{Hashes: map[string]string{"sha256": "aa bb", "md5": "cc"}}
	if n, v := f.Hash(); n != "md5" || v != "cc" {
		t.Errorf("Hash = %q, %q: an unusable value was used", n, v)
	}
}

func TestIsHashToken(t *testing.T) {
	cases := map[string]bool{
		"sha256": true, "aa00-bb_cc.dd": true, "": false, "a b": false,
		"a%20": false, `a"b`: false, "a#b": false, "a/b": false,
	}
	for in, want := range cases {
		if got := isHashToken(in); got != want {
			t.Errorf("isHashToken(%q) = %v", in, got)
		}
	}
}

func TestPageFindIsExact(t *testing.T) {
	p := &Page{Files: []File{{Filename: "A-1.whl"}, {Filename: "a-1.whl"}}}
	f, ok := p.Find("a-1.whl")
	if !ok || f.Filename != "a-1.whl" {
		t.Errorf("Find = %+v, %v", f, ok)
	}
	if _, ok := p.Find("A-1.WHL"); ok {
		t.Error("Find folded case: a file name is part of a hash-checked identity")
	}
	if _, ok := p.Find("absent"); ok {
		t.Error("Find invented a file")
	}
}

func TestIsJSONContentType(t *testing.T) {
	cases := map[string]bool{
		mediaJSON:                     true,
		mediaJSON + "; charset=utf-8": true,
		"application/json":            true,
		"APPLICATION/JSON":            true,
		"application/vnd.x+json":      true,
		mediaHTMLv1:                   false,
		"text/html; charset=utf-8":    false,
		"":                            false,
		"application/octet-stream":    false,
	}
	for in, want := range cases {
		if got := isJSONContentType(in); got != want {
			t.Errorf("isJSONContentType(%q) = %v", in, got)
		}
	}
}

func TestFromJSONTellsTheParsersApart(t *testing.T) {
	if (&Page{}).FromJSON() {
		t.Error("a page with no document says it came from JSON")
	}
	if !(&Page{JSON: []byte("{}")}).FromJSON() {
		t.Error("a page with a document says it did not")
	}
}
