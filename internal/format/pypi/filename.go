package pypi

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jonhicks/kissmirror/internal/hosted"
)

// MaxFilename is the longest distribution file name ParseDistFilename
// accepts, in bytes. The name becomes the last segment of the hosted key
// files/<project>/<file> (store.MaxSegment is 250), with room left for the
// ".metadata" a PEP 658 URL appends to it (hosted spec §8.2).
const MaxFilename = 240

// ErrBadFilename is what every refusal of ParseDistFilename wraps.
var ErrBadFilename = errors.New("pypi: not a wheel or sdist file name")

// DistKind is the kind of a distribution file.
type DistKind uint8

const (
	// KindWheel is a built distribution, a .whl (PEP 427).
	KindWheel DistKind = iota + 1
	// KindSdist is a source distribution, a .tar.gz (PEP 625).
	KindSdist
)

// String is the kind as the upload form's filetype field spells it:
// "bdist_wheel" or "sdist".
func (k DistKind) String() string {
	switch k {
	case KindWheel:
		return "bdist_wheel"
	case KindSdist:
		return "sdist"
	}
	return fmt.Sprintf("DistKind(%d)", uint8(k))
}

// Dist is what a distribution file name says (hosted spec §8.2).
type Dist struct {
	Filename string   // as given
	Project  string   // the PEP 503 normalised project name
	Version  string   // the PEP 440 canonical version
	Kind     DistKind // wheel or sdist
	// Wheels only, as written in the file name: the optional build tag and
	// the three compressed tag sets (PEP 425), e.g. "py2.py3", "none", "any".
	Build, Python, ABI, Platform string
}

// ParseDistFilename reads a distribution file name the way pip's packaging
// library does (parse_wheel_filename, parse_sdist_filename), and refuses
// every other file (hosted spec §8.2, Plan Q ruling Q6):
//
//   - a wheel, <name>-<version>[-<build>]-<python>-<abi>-<platform>.whl
//     (PEP 427, with the escaping of the binary distribution format
//     specification): the name has no "-", the version is PEP 440 and has
//     none either, the build tag starts with a digit;
//   - an sdist, <name>-<version>.tar.gz, split at its last "-" (a PEP 440
//     version has no "-" once written in a file name). A legacy .zip sdist
//     is refused (Plan Q ruling Q28): PEP 625 made .tar.gz the one sdist
//     format, and PyPI refuses new .zip sdists.
//
// It is stricter than packaging in three ways that no real file needs: the
// name is ASCII and starts and ends with a letter or a digit (PEP 508), the
// tags are ASCII letters, digits and "_" joined by ".", and the whole name
// is at most MaxFilename bytes. The project name and version come back
// normalised, so that they compare with the form's and the METADATA's by
// equality.
func ParseDistFilename(filename string) (Dist, error) {
	if len(filename) > MaxFilename {
		return Dist{}, fmt.Errorf("%w: longer than %d bytes", ErrBadFilename, MaxFilename)
	}
	switch {
	case strings.HasSuffix(filename, ".whl"):
		return parseWheelFilename(filename)
	case strings.HasSuffix(filename, ".tar.gz"):
		return parseSdistFilename(filename, strings.TrimSuffix(filename, ".tar.gz"))
	case strings.HasSuffix(filename, ".zip"):
		return Dist{}, zipSdistError(filename)
	}
	return Dist{}, fmt.Errorf("%w: %q does not end in .whl or .tar.gz", ErrBadFilename, filename)
}

// zipSdistError is the refusal of a legacy .zip sdist (Plan Q ruling Q28),
// in the words a client is told.
type zipSdistError string

func (e zipSdistError) Error() string {
	return fmt.Sprintf("pypi: sdists are .tar.gz (PEP 625): %q is a legacy .zip sdist", string(e))
}

func (e zipSdistError) Unwrap() error { return ErrBadFilename }

// Identity is what a distribution file is, however its name is spelt (Plan
// Q ruling Q28): two files of one project with one identity are one file to
// pip and uv, which normalise the name, compare versions under PEP 440
// (1.0 == 1.0.0 == 01.0) and read the tags case-insensitively as sets. It is
// the project, PEP 503 normalised (as PEP 491's escaping lower-cased, which
// makes the same names equal), the version's release key
// (hosted.PyPIReleaseKey), and for a wheel its build tag (its number without
// leading zeros, then the rest) and its python, abi and platform tag sets,
// lower-cased, each sorted; for an sdist the kind, as a project has one
// sdist per release. A hosted pypi repo refuses a file whose identity is a
// stored or a deleted file's under another name.
func (d Dist) Identity() string {
	id := d.Project + " " + hosted.PyPIReleaseKey(d.Version)
	if d.Kind != KindWheel {
		return id + " sdist"
	}
	build := d.Build
	if build != "" {
		digits := len(build) - len(strings.TrimLeft(build, "0123456789"))
		build = trimZeros(build[:digits]) + build[digits:]
	}
	return id + " wheel " + build + " " + tagSet(d.Python) + "-" + tagSet(d.ABI) + "-" + tagSet(d.Platform)
}

// tagSet is a compressed tag set (PEP 425) as a set: its tags lower-cased,
// sorted and each once, joined by ".".
func tagSet(s string) string {
	tags := strings.Split(strings.ToLower(s), ".")
	sort.Strings(tags)
	out := tags[:0]
	for i, t := range tags {
		if i == 0 || t != tags[i-1] {
			out = append(out, t)
		}
	}
	return strings.Join(out, ".")
}

func parseWheelFilename(filename string) (Dist, error) {
	parts := strings.Split(strings.TrimSuffix(filename, ".whl"), "-")
	if len(parts) != 5 && len(parts) != 6 {
		return Dist{}, fmt.Errorf("%w: %q is not <name>-<version>[-<build>]-<python>-<abi>-<platform>.whl", ErrBadFilename, filename)
	}
	name := parts[0]
	if !isDistName(name, false) || strings.Contains(name, "__") {
		return Dist{}, fmt.Errorf("%w: %q: %q is not an escaped project name", ErrBadFilename, filename, name)
	}
	version, err := NormalizeVersion(parts[1])
	if err != nil || parts[1] != strings.TrimSpace(parts[1]) {
		return Dist{}, fmt.Errorf("%w: %q: %q is not a PEP 440 version", ErrBadFilename, filename, parts[1])
	}
	d := Dist{Filename: filename, Project: Normalize(name), Version: version, Kind: KindWheel}
	tags := parts[2:]
	if len(parts) == 6 {
		d.Build, tags = parts[2], parts[3:]
		if !isTagSet(d.Build) || d.Build[0] < '0' || d.Build[0] > '9' {
			return Dist{}, fmt.Errorf("%w: %q: the build tag %q does not start with a digit", ErrBadFilename, filename, d.Build)
		}
	}
	for _, tag := range tags {
		if !isTagSet(tag) {
			return Dist{}, fmt.Errorf("%w: %q: %q is not a compatibility tag", ErrBadFilename, filename, tag)
		}
	}
	d.Python, d.ABI, d.Platform = tags[0], tags[1], tags[2]
	return d, nil
}

func parseSdistFilename(filename, stem string) (Dist, error) {
	i := strings.LastIndexByte(stem, '-')
	if i < 0 {
		return Dist{}, fmt.Errorf("%w: %q is not <name>-<version>.tar.gz", ErrBadFilename, filename)
	}
	name, raw := stem[:i], stem[i+1:]
	if !isDistName(name, true) {
		return Dist{}, fmt.Errorf("%w: %q: %q is not a project name", ErrBadFilename, filename, name)
	}
	version, err := NormalizeVersion(raw)
	if err != nil || raw != strings.TrimSpace(raw) {
		return Dist{}, fmt.Errorf("%w: %q: %q is not a PEP 440 version", ErrBadFilename, filename, raw)
	}
	return Dist{Filename: filename, Project: Normalize(name), Version: version, Kind: KindSdist}, nil
}

// isDistName reports whether s is a PEP 508 project name as a file name
// writes it: ASCII letters, digits, "." and "_" (and "-" when dash is set),
// starting and ending with a letter or a digit.
func isDistName(s string, dash bool) bool {
	if s == "" || !isAlnum(s[0]) || !isAlnum(s[len(s)-1]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isAlnum(c) && c != '.' && c != '_' && (c != '-' || !dash) {
			return false
		}
	}
	return true
}

// isTagSet reports whether s is a compressed tag set of PEP 425: one or more
// tags of ASCII letters, digits and "_", joined by ".".
func isTagSet(s string) bool {
	if s == "" || s[0] == '.' || s[len(s)-1] == '.' || strings.Contains(s, "..") {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !isAlnum(c) && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}
