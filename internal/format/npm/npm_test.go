package npm

import (
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
)

func TestNameIsTheConfigurationsFormat(t *testing.T) {
	if got := New(format.Deps{}).Name(); got != config.FormatNPM {
		t.Errorf("Name() = %q, want %q", got, config.FormatNPM)
	}
}

func TestKeysOfSpec7(t *testing.T) {
	for _, c := range []struct{ got, want string }{
		{docKey("lodash", true), "lodash/-/abbrev"},
		{docKey("lodash", false), "lodash/-/full"},
		{docKey("@types/node", true), "@types/node/-/abbrev"},
		{tarballKey("lodash", "lodash-4.17.21.tgz"), "lodash/-/lodash-4.17.21.tgz"},
		{tarballKey("@types/node", "node-20.1.0.tgz"), "@types/node/-/node-20.1.0.tgz"},
	} {
		if c.got != c.want {
			t.Errorf("key %q, want %q", c.got, c.want)
		}
	}
}

// PackageName maps every key of npm spec §7 to its package, so that the
// index, the dashboard, the admin UI's search and a purge by package act on
// a package's two documents and all of its tarballs at once.
func TestPackageNameOfEveryKey(t *testing.T) {
	f := New(format.Deps{})
	for key, want := range map[string]string{
		"lodash/-/abbrev":               "lodash",
		"lodash/-/full":                 "lodash",
		"lodash/-/lodash-4.17.21.tgz":   "lodash",
		"@types/node/-/abbrev":          "@types/node",
		"@types/node/-/full":            "@types/node",
		"@types/node/-/node-20.1.0.tgz": "@types/node",
		"JSONStream/-/JSONStream-1.tgz": "JSONStream",
		"lodash":                        "",
		"lodash/4.17.21":                "",
		"lodash/-/":                     "",
		"lodash/-/other":                "",
		"@types/-/abbrev":               "",
		"simple/requests/page":          "",
		"-/-/abbrev":                    "",
		"blobs/sha256/" + string(hex64): "",
	} {
		if got := f.PackageName(key); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", key, got, want)
		}
	}
}

var hex64 = []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
