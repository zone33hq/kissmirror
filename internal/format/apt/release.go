package apt

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
)

// releaseFile is what the format reads from a suite's InRelease or Release
// (apt spec §4.2): the hash table of its index files, and the few fields
// that decide how they are fetched. Every other field is ignored.
type releaseFile struct {
	Suite, Codename string
	// AcquireByHash says that the upstream keeps every index file under
	// <dir>/by-hash/SHA256/<hex> too, where the objects of the previous
	// generations stay for a while (§13): a fill asks for that URL, which
	// can never hold other bytes than the ones named.
	AcquireByHash bool
	// ValidUntil is when apt stops accepting this file; zero when the field
	// is absent or unreadable (§4.6).
	ValidUntil time.Time
	// SHA256 maps the path of each index file, relative to dists/<suite>/, to
	// its hash. It is nil when the file has no SHA256 section, or none that
	// parses: the suite's index files are then resolved through its SHA512
	// section (table), or served as other-class objects when it has none
	// either (§4.3).
	SHA256 map[string]fileHash
	// SHA512 maps a sha512 to the path it names. apt asks for
	// by-hash/SHA512/<hex> when a Release lists SHA512 (apt-ftparchive
	// writes it by default), and the store keeps each index file once, under
	// its sha256: this is how the one is found from the other. nil when the
	// section is absent.
	SHA512 map[string]string

	// SHA512ByPath is the SHA512 section keyed by path, as SHA256 is: the
	// table of a release file that has no SHA256 section (table). nil when
	// the section is absent.
	SHA512ByPath map[string]fileHash
}

// table is what the index files are resolved through (§4.3): the SHA256
// section, or, for a release file that has none, its SHA512 section
// (NVIDIA's container toolkit repository lists SHA512 only; AI spec §4.1).
// algo names it as a by-hash directory does, "SHA256" or "SHA512". Both are
// empty when the file has neither section: its index files are then served
// as other-class objects.
func (rf *releaseFile) table() (map[string]fileHash, string) {
	switch {
	case rf.SHA256 != nil:
		return rf.SHA256, "SHA256"
	case rf.SHA512ByPath != nil:
		return rf.SHA512ByPath, "SHA512"
	}
	return nil, ""
}

// fileHash is one line of a SHA256 section.
type fileHash struct {
	Hex  string
	Size int64
}

// errNotSigned is the error of an InRelease that does not start with the
// clearsign framing: apt refuses it, and the format does not read it.
var errNotSigned = errors.New("apt: the InRelease is not a clearsigned message")

// The clearsign framing of RFC 4880 §7.
const (
	beginSigned    = "-----BEGIN PGP SIGNED MESSAGE-----"
	beginSignature = "-----BEGIN PGP SIGNATURE-----"
)

// parseInRelease reads a clearsigned InRelease without verifying it (§2:
// the signatures pass through, and the clients verify them). It strips the
// framing — the BEGIN line, the Hash: armor headers up to the blank line,
// the signature block — undoes the dash-escaping of lines that start with
// "- ", accepts LF and CRLF, and parses the signed body.
func parseInRelease(b []byte) (*releaseFile, error) {
	lines := splitLines(string(b))
	i := 0
	for i < len(lines) && strings.TrimSpace(lines[i]) == "" {
		i++
	}
	if i == len(lines) || strings.TrimRight(lines[i], " \t") != beginSigned {
		return nil, errNotSigned
	}
	// The armor headers ("Hash: SHA512") end at the first blank line.
	for i++; i < len(lines) && strings.TrimSpace(lines[i]) != ""; i++ {
		if !strings.Contains(lines[i], ":") {
			return nil, errors.New("apt: the InRelease has a malformed armor header")
		}
	}
	if i == len(lines) {
		return nil, errors.New("apt: the InRelease has no signed text")
	}
	var body []string
	signed := false
	for i++; i < len(lines); i++ {
		line := lines[i]
		if strings.TrimRight(line, " \t") == beginSignature {
			signed = true
			break
		}
		// Dash-escaping (RFC 4880 §7.1): a line of the text that starts with
		// "-" is written "- -..."; the escape is dropped here.
		body = append(body, strings.TrimPrefix(line, "- "))
	}
	if !signed {
		return nil, errors.New("apt: the InRelease has no signature block")
	}
	return parseReleaseFields(body)
}

// parseRelease reads an unsigned Release: the same fields, no framing.
func parseRelease(b []byte) (*releaseFile, error) {
	return parseReleaseFields(splitLines(string(b)))
}

// splitLines splits a text into lines, LF or CRLF.
func splitLines(s string) []string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

// parseReleaseFields parses the first deb822 paragraph of a Release body.
// Field names are case-insensitive; a line that starts with a space or a tab
// continues the field before it; a line that starts with "#" is a comment.
// A line of a hash section that does not read "<hex> <size> <path>", with a
// path that could be a key, is skipped: one bad line must not take the
// suite's consistency away.
func parseReleaseFields(lines []string) (*releaseFile, error) {
	rf := &releaseFile{}
	field, seen := "", false
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if seen {
				break // the end of the first paragraph
			}
			continue
		}
		if line[0] == '#' {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if field == "" {
				return nil, errors.New("apt: a Release starts with a continuation line")
			}
			switch field {
			case "sha256":
				if p, h, ok := hashLine(line, isSHA256Hex); ok {
					rf.SHA256[p] = h
				}
			case "sha512":
				if p, h, ok := hashLine(line, isSHA512Hex); ok {
					rf.SHA512[h.Hex] = p
					rf.SHA512ByPath[p] = h
				}
			}
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || name == "" {
			return nil, errors.New("apt: a Release line is neither a field nor a continuation")
		}
		field, seen = strings.ToLower(strings.TrimSpace(name)), true
		value = strings.TrimSpace(value)
		switch field {
		case "suite":
			rf.Suite = value
		case "codename":
			rf.Codename = value
		case "acquire-by-hash":
			rf.AcquireByHash = strings.EqualFold(value, "yes")
		case "valid-until":
			rf.ValidUntil = parseReleaseDate(value)
		case "sha256":
			if rf.SHA256 == nil {
				rf.SHA256 = map[string]fileHash{}
			}
		case "sha512":
			if rf.SHA512 == nil {
				rf.SHA512, rf.SHA512ByPath = map[string]string{}, map[string]fileHash{}
			}
		}
	}
	if !seen {
		return nil, errors.New("apt: the Release has no fields")
	}
	if len(rf.SHA256) == 0 {
		rf.SHA256 = nil
	}
	if len(rf.SHA512) == 0 {
		rf.SHA512, rf.SHA512ByPath = nil, nil
	}
	return rf, nil
}

// hashLine parses " <hex> <size> <path>". The path must be a valid key
// segment list: it becomes part of a store key and of an upstream URL.
func hashLine(line string, valid func(string) bool) (string, fileHash, bool) {
	f := strings.Fields(line)
	if len(f) != 3 || !valid(f[0]) {
		return "", fileHash{}, false
	}
	size, err := strconv.ParseInt(f[1], 10, 64)
	if err != nil || size < 0 || store.ValidateKey(f[2]) != nil {
		return "", fileHash{}, false
	}
	return f[2], fileHash{Hex: f[0], Size: size}, true
}

// releaseDateLayouts are the spellings of a Release date: RFC 2822, with a
// zone name ("UTC") or an offset, and a day of one or two digits.
var releaseDateLayouts = []string{
	"Mon, 02 Jan 2006 15:04:05 MST",
	"Mon, 2 Jan 2006 15:04:05 MST",
	"Mon, 02 Jan 2006 15:04:05 -0700",
	"Mon, 2 Jan 2006 15:04:05 -0700",
}

// parseReleaseDate reads a Date or Valid-Until value; zero when it does not
// parse, which the format treats as no date at all.
func parseReleaseDate(v string) time.Time {
	for _, layout := range releaseDateLayouts {
		if t, err := time.Parse(layout, v); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
