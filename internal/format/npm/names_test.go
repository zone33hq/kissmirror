package npm

import (
	"strings"
	"testing"
)

func TestValidNames(t *testing.T) {
	for _, name := range []string{
		"lodash", "left-pad", "a", "@types/node", "@babel/core", "lodash.merge",
		"socket.io", "@myco/lib_x", "json5", "a-b_c.d~e", "@a/b",
		// Names from before npm refused capitals and a few punctuation marks
		// for new packages are still in the registry, and installs name them
		// (npm spec §4.1, the ruling on the old names).
		"JSONStream", "Base64", "@Scope/Name", "highlight.js(old)", "stars*",
		strings.Repeat("a", 214),
	} {
		if !validName(name) {
			t.Errorf("validName(%q) = false, want true", name)
		}
	}
}

func TestInvalidNames(t *testing.T) {
	for _, name := range []string{
		"", ".hidden", "_private", ".", "..", "-", "node_modules", "favicon.ico", "FAVICON.ICO",
		"a/b", "@scope", "@scope/", "@/name", "@scope/a/b", "@scope/.x", "@.x/y", "@scope/-",
		"with space", "semi;colon", "per%cent", "back\\slash", "q?", "hash#", "ctrl\x01", "tab\t",
		"ünicode", "a@b", "@@x/y", strings.Repeat("a", 215),
	} {
		if validName(name) {
			t.Errorf("validName(%q) = true, want false", name)
		}
	}
}

func TestSplitNameReadsScopedAndUnscopedPaths(t *testing.T) {
	for _, c := range []struct {
		path, name string
		rest       []string
		ok         bool
	}{
		{"lodash", "lodash", nil, true},
		{"lodash/4.17.21", "lodash", []string{"4.17.21"}, true},
		{"lodash/-/lodash-4.17.21.tgz", "lodash", []string{"-", "lodash-4.17.21.tgz"}, true},
		{"@types/node", "@types/node", nil, true},
		{"@types/node/-/node-20.1.0.tgz", "@types/node", []string{"-", "node-20.1.0.tgz"}, true},
		{"@types/node/latest", "@types/node", []string{"latest"}, true},
		// A scope alone is a name for validName to refuse, not a path to
		// read on.
		{"@types", "@types", nil, true},
		{"", "", nil, false},
	} {
		name, rest, ok := splitName(strings.Split(c.path, "/"))
		if name != c.name || ok != c.ok || strings.Join(rest, "|") != strings.Join(c.rest, "|") {
			t.Errorf("splitName(%q) = %q, %q, %v; want %q, %q, %v", c.path, name, rest, ok, c.name, c.rest, c.ok)
		}
	}
}

func TestEscapedNameIsWhatTheRegistryIsAskedFor(t *testing.T) {
	// npm asks for @scope%2fname, and every registry of the step answers it;
	// a slash in the middle of a name is not something every repository
	// manager routes (npm spec §4.1).
	for in, want := range map[string]string{
		"lodash":      "lodash",
		"@types/node": "@types%2fnode",
		"JSONStream":  "JSONStream",
	} {
		if got := escapedName(in); got != want {
			t.Errorf("escapedName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidFiles(t *testing.T) {
	for _, f := range []string{"lodash-4.17.21.tgz", "node-20.1.0.tgz", "a-1.0.0-beta.1+build.5.tgz", "x.tgz"} {
		if !validFile(f) {
			t.Errorf("validFile(%q) = false, want true", f)
		}
	}
	for _, f := range []string{
		"", ".tgz", "a.tar.gz", "a.tgz/", "a/b.tgz", "..", "../a.tgz", ".a.tgz", "a\x00.tgz",
		"a\u0085.tgz", "a\\b.tgz", "a.TGZ", strings.Repeat("a", 252) + ".tgz",
	} {
		if validFile(f) {
			t.Errorf("validFile(%q) = true, want false", f)
		}
	}
}
