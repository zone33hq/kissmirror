package pypi

import (
	"errors"
	"strings"
	"testing"
)

// TestParseDistFilename checks ParseDistFilename against packaging 26.3's
// parse_wheel_filename and parse_sdist_filename on the same names, real
// ones from PyPI first (hosted spec §8.2). The rows marked stricter are the
// three places it refuses what packaging would take.
func TestParseDistFilename(t *testing.T) {
	for _, tc := range []struct {
		name             string
		project, version string // "" when refused
		kind             DistKind
	}{
		{"numpy-2.1.3-cp312-cp312-manylinux_2_17_x86_64.manylinux2014_x86_64.whl", "numpy", "2.1.3", KindWheel},
		{"numpy-2.1.3.tar.gz", "numpy", "2.1.3", KindSdist},
		{"cryptography-46.0.1-cp311-abi3-macosx_10_9_universal2.whl", "cryptography", "46.0.1", KindWheel},
		{"cryptography-46.0.1.tar.gz", "cryptography", "46.0.1", KindSdist},
		{"zope.interface-6.0-cp311-cp311-macosx_11_0_arm64.whl", "zope-interface", "6.0", KindWheel},
		{"zope_interface-7.0.1-cp312-cp312-win_amd64.whl", "zope-interface", "7.0.1", KindWheel},
		{"zope.interface-5.4.0.tar.gz", "zope-interface", "5.4.0", KindSdist},
		{"zope_interface-7.0.1.tar.gz", "zope-interface", "7.0.1", KindSdist},
		{"requests-2.32.3-py3-none-any.whl", "requests", "2.32.3", KindWheel},
		{"six-1.16.0-py2.py3-none-any.whl", "six", "1.16.0", KindWheel},
		{"foo-1.0-1-py3-none-any.whl", "foo", "1.0", KindWheel},
		{"foo-1.0-1abc-py3-none-any.whl", "foo", "1.0", KindWheel},
		{"foo-1.0-7-py3-none-any.whl", "foo", "1.0", KindWheel},
		{"pkg-1.0-1.0-py3-none-any.whl", "pkg", "1.0", KindWheel},
		{"foo-1.0+abc-py3-none-any.whl", "foo", "1.0+abc", KindWheel},
		{"foo-1!2.0-py3-none-any.whl", "foo", "1!2.0", KindWheel},
		{"foo-1.0.post1.dev2-py3-none-any.whl", "foo", "1.0.post1.dev2", KindWheel},
		{"Foo_Bar-v1.0RC1-py3-none-any.whl", "foo-bar", "1.0rc1", KindWheel},
		{"foo-bar-1.0.tar.gz", "foo-bar", "1.0", KindSdist},
		{"foo-bar-1.0.post1.tar.gz", "foo-bar", "1.0.post1", KindSdist},
		{"foo-1.0-1.tar.gz", "foo-1-0", "1", KindSdist},
		{"foo-1.0-py3-none-any.whl.whl", "foo", "1.0", KindWheel},

		{"foo-1.0-abc-py3-none-any.whl", "", "", 0},
		{"foo__bar-1.0-py3-none-any.whl", "", "", 0},
		{"foo-bar-1.0-py3-none-any.whl", "", "", 0},
		{"foo.tar.gz", "", "", 0},
		{"foo-1.0.tar.bz2", "", "", 0},
		{"foo-1.0.whl", "", "", 0},
		{"foo-1.0-py3-none.whl", "", "", 0},
		{"foo-x.y-py3-none-any.whl", "", "", 0},
		{"foo-1.0-py3-none-any.WHL", "", "", 0},
		{"foo-1.0.TAR.GZ", "", "", 0},
		{"-1.0.tar.gz", "", "", 0},
		{"foo-.tar.gz", "", "", 0},
		{"foo-1.0-py3.-none-any.whl", "", "", 0},
		{"foo-1.0-py3--any.whl", "", "", 0},
		{"foo-1.0-7-8-py3-none-any.whl", "", "", 0},
		{"foo-1.0--py3-none-any.whl", "", "", 0}, // an empty build tag (found by FuzzDistFilename)

		// Stricter than packaging: a name that does not start and end with
		// a letter or a digit, a non-ASCII name, white space around the
		// version, a tag with a character outside [A-Za-z0-9_.], and a path.
		{"_foo-1.0-py3-none-any.whl", "", "", 0},
		{"foo_-1.0-py3-none-any.whl", "", "", 0},
		{"foé-1.0-py3-none-any.whl", "", "", 0},
		{"foo- 1.0.tar.gz", "", "", 0},
		{"foo-1.0\t-py3-none-any.whl", "", "", 0},
		{"foo-1.0-py3-none-any+x.whl", "", "", 0},
		{"../foo-1.0.tar.gz", "", "", 0},
		{"dir/foo-1.0.tar.gz", "", "", 0},
		{"", "", "", 0},
		// A legacy .zip sdist (Plan Q ruling Q28).
		{"Django-1.0.zip", "", "", 0},
	} {
		d, err := ParseDistFilename(tc.name)
		if tc.project == "" {
			if !errors.Is(err, ErrBadFilename) {
				t.Errorf("ParseDistFilename(%q) = %+v, %v; want ErrBadFilename", tc.name, d, err)
			}
			continue
		}
		if err != nil || d.Project != tc.project || d.Version != tc.version || d.Kind != tc.kind || d.Filename != tc.name {
			t.Errorf("ParseDistFilename(%q) = %+v, %v; want %s %s %v", tc.name, d, err, tc.project, tc.version, tc.kind)
		}
	}
}

// TestParseDistFilenameTags checks the parts of a wheel name the upload
// check compares with the form (filetype, pyversion).
func TestParseDistFilenameTags(t *testing.T) {
	d, err := ParseDistFilename("zope.interface-6.0-1b-cp311-cp311-macosx_11_0_arm64.whl")
	if err != nil {
		t.Fatal(err)
	}
	want := Dist{Filename: d.Filename, Project: "zope-interface", Version: "6.0", Kind: KindWheel,
		Build: "1b", Python: "cp311", ABI: "cp311", Platform: "macosx_11_0_arm64"}
	if d != want {
		t.Errorf("got %+v, want %+v", d, want)
	}
	if KindWheel.String() != "bdist_wheel" || KindSdist.String() != "sdist" {
		t.Errorf("kinds spell %q and %q", KindWheel, KindSdist)
	}
	s, err := ParseDistFilename("numpy-2.1.3.tar.gz")
	if err != nil || s.Build != "" || s.Python != "" {
		t.Errorf("an sdist has no tags: %+v, %v", s, err)
	}
}

// TestParseDistFilenameBound proves MaxFilename: the longest name is read,
// one byte more is refused before any parsing.
func TestParseDistFilenameBound(t *testing.T) {
	suffix := "-1.0-py3-none-any.whl"
	name := strings.Repeat("a", MaxFilename-len(suffix)) + suffix
	if _, err := ParseDistFilename(name); err != nil {
		t.Errorf("a %d-byte name: %v", len(name), err)
	}
	name = "a" + name
	if _, err := ParseDistFilename(name); !errors.Is(err, ErrBadFilename) || !strings.Contains(err.Error(), "longer than") {
		t.Errorf("a %d-byte name: %v; want the length refusal", len(name), err)
	}
}

// A legacy .zip sdist is refused in the words PEP 625 gives (Plan Q ruling
// Q28).
func TestParseDistFilenameRefusesZipSdists(t *testing.T) {
	_, err := ParseDistFilename("Django-1.0.zip")
	if !errors.Is(err, ErrBadFilename) || !strings.Contains(err.Error(), "sdists are .tar.gz (PEP 625)") {
		t.Fatalf("a .zip sdist: %v", err)
	}
}

// Two file names have one identity when pip and uv take them for one file
// (Plan Q ruling Q28): the project normalised, the versions PEP 440 calls
// equal, the tags in any case and order; a wheel's build tag, its tags, and
// the kind of file tell files apart.
func TestDistIdentity(t *testing.T) {
	same := [][]string{
		{"foo-1.0.tar.gz", "Foo-1.0.tar.gz", "foo-01.0.tar.gz", "foo-1.00.tar.gz", "foo-1.0.0.tar.gz", "FOO-v1.0.tar.gz", "foo-1.tar.gz"},
		{"foo_bar-1.0.tar.gz", "foo.bar-1.0.tar.gz", "foo-bar-1.0.tar.gz", "Foo__Bar-1.0.tar.gz"},
		{"foo-1.0-py3-none-any.whl", "Foo-1.0.0-py3-none-any.whl", "foo-1.0-PY3-NONE-ANY.whl", "foo-01.0-py3-None-Any.whl"},
		{"six-1.16.0-py2.py3-none-any.whl", "six-1.16-py3.py2-none-any.whl", "six-1.16.0-py3.py2.py3-none-any.whl"},
		{"foo-1.0-1-py3-none-any.whl", "foo-1.0-01-py3-none-any.whl"},
		{"zope.interface-7.0.1-cp312-cp312-macosx_11_0_arm64.whl", "zope_interface-7.0.1-cp312-cp312-MACOSX_11_0_ARM64.whl"},
		{"foo-2.0rc1.tar.gz", "foo-2.0.0rc1.tar.gz", "foo-2.0c1.tar.gz"},
	}
	var groups []string
	for _, names := range same {
		first, err := ParseDistFilename(names[0])
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range names[1:] {
			d, err := ParseDistFilename(n)
			if err != nil {
				t.Fatalf("%s: %v", n, err)
			}
			if d.Identity() != first.Identity() {
				t.Errorf("%s is %q, %s is %q", n, d.Identity(), names[0], first.Identity())
			}
		}
		groups = append(groups, first.Identity())
	}
	for _, n := range []string{
		"foo-1.0.1.tar.gz", "foo-1.0.post0.tar.gz", "foo-1.0-2-py3-none-any.whl",
		"foo-1.0-1a-py3-none-any.whl", "foo-1.0-py2-none-any.whl", "foo-1.0-py3-abi3-any.whl", "foo-1.0+local.tar.gz",
		"foo-1!1.0.tar.gz", "foox-1.0.tar.gz", "foo-1.0-cp312-cp312-manylinux_2_17_x86_64.whl",
	} {
		d, err := ParseDistFilename(n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		groups = append(groups, d.Identity())
	}
	seen := map[string]bool{}
	for _, id := range groups {
		if seen[id] {
			t.Errorf("two files share the identity %q", id)
		}
		seen[id] = true
	}
}
