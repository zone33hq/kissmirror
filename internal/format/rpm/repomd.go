package rpm

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"strconv"
	"strings"
)

// maxRepomd is the largest repomd.xml the format reads (rpm spec §4.2): the
// presets' are 2 to 8 KB. A larger one is served as the upstream wrote it
// and is no lookup source.
const maxRepomd = 1 << 20

// errRepomdTooLarge is a repomd.xml larger than maxRepomd.
var errRepomdTooLarge = fmt.Errorf("rpm: repomd.xml is larger than %d bytes", maxRepomd)

// The checksum types the format verifies with (rpm spec §4.2, §4.4): what
// the engine's fill checks, "<type>:<hex>" (npm spec §4.4).
const (
	algoSHA256 = "sha256"
	algoSHA512 = "sha512"
	algoSHA1   = "sha1"
)

// checksum is one checksum an index gives: its type and its lower-case hex.
type checksum struct{ algo, hex string }

// String is the hash as the engine's Resolve gives it.
func (c checksum) String() string { return c.algo + ":" + c.hex }

// newHash is the hash of a checksum type the format verifies with.
func newHash(algo string) hash.Hash {
	switch algo {
	case algoSHA512:
		return sha512.New()
	case algoSHA1:
		return sha1.New()
	}
	return sha256.New()
}

// parseChecksum reads the type and the value of a <checksum> element. The
// type is sha256, sha512 or sha1, which createrepo also spells "sha"; the
// value is the hex of that many bytes. Anything else gives false.
func parseChecksum(typ, value string) (checksum, bool) {
	var algo string
	var n int
	switch strings.ToLower(typ) {
	case "sha256":
		algo, n = algoSHA256, 64
	case "sha512":
		algo, n = algoSHA512, 128
	case "sha1", "sha":
		algo, n = algoSHA1, 40
	default:
		return checksum{}, false
	}
	hx := strings.ToLower(strings.TrimSpace(value))
	if len(hx) != n || strings.Trim(hx, "0123456789abcdef") != "" {
		return checksum{}, false
	}
	return checksum{algo: algo, hex: hx}, true
}

// dataEntry is what the format keeps of one <data> entry of a repomd.xml
// (rpm spec §4.2): its type, where it is below the repository's root, and
// its checksum.
type dataEntry struct {
	typ  string
	href string // cleaned, relative to the root: "repodata/<sha>-primary.xml.zst"
	sum  checksum
	// size is the file's <size>, the bytes the upstream serves, or 0 when
	// the entry gives none that reads: what bounds the background fill of a
	// zchunk index (handler.go).
	size int64
}

// dataCost is what an entry costs the LRU besides its strings.
const dataCost = 32

// cleanHref is an href relative to the root it is read against, cleaned; it
// gives false for one that is absolute, carries a scheme, or climbs above
// the root. It is how both readers take a location, the package reader
// then joining it to the root (resolve).
func cleanHref(href string) (string, bool) {
	if href == "" || strings.HasPrefix(href, "/") || strings.Contains(href, "://") {
		return "", false
	}
	p := path.Clean(href)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	return p, true
}

// parseRepomd reads a repomd.xml into a table of its <data> entries by
// href, and its primary index (rpm spec §4.2). The file is read whole, at
// most maxRepomd bytes of it, with encoding/xml under the token and depth
// bounds of the primary reader. An entry whose checksum is not one of the
// three types, whose location is absolute, climbs above the root or
// carries xml:base, or with a field longer than maxField, is left out and
// counted in skipped; a file that does
// not parse, or is larger than maxRepomd, fails whole.
func parseRepomd(r io.Reader) (t table, cost int64, skipped int, err error) {
	b, err := io.ReadAll(io.LimitReader(r, maxRepomd+1))
	if err != nil {
		return table{}, 0, 0, err
	}
	if len(b) > maxRepomd {
		return table{}, 0, 0, errRepomdTooLarge
	}
	d := xml.NewDecoder(&tokenBound{r: bytes.NewReader(b)})
	t = table{data: map[string]dataEntry{}}
	var (
		depth        int
		cur          dataEntry
		sumType, sum string
		href         string
		base, inData bool
		inSum, root  bool
		inSize       bool
		size         string
		long         bool // a field of the entry is longer than maxField
	)
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			if depth != 0 || !root {
				return table{}, 0, 0, errNotXML(io.ErrUnexpectedEOF)
			}
			return t, cost, skipped, nil
		}
		if err != nil {
			return table{}, 0, 0, errNotXML(err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxDepth {
				return table{}, 0, 0, errDepth
			}
			switch {
			case depth == 1 && (root || tok.Name.Space != "" || tok.Name.Local != "repomd"):
				return table{}, 0, 0, errors.New("rpm: the file is not a repomd.xml")
			case depth == 1:
				root = true
			case depth == 2 && tok.Name.Space == "" && tok.Name.Local == "data":
				inData, cur, sumType, sum, href, base, size = true, dataEntry{typ: attr(tok, "", "type")}, "", "", "", false, ""
				long = len(cur.typ) > maxField
			case depth == 3 && inData && tok.Name.Space == "" && tok.Name.Local == "checksum":
				inSum, sumType = true, attr(tok, "", "type")
			case depth == 3 && inData && tok.Name.Space == "" && tok.Name.Local == "size":
				inSize = true
			case depth == 3 && inData && tok.Name.Space == "" && tok.Name.Local == "location":
				href = attr(tok, "", "href")
				base = hasAttr(tok, "xml", "base")
				long = long || len(href) > maxField
			}
		case xml.CharData:
			if inSum {
				long = long || !addField(&sum, tok)
			}
			if inSize {
				long = long || !addField(&size, tok)
			}
		case xml.EndElement:
			switch {
			case depth == 3:
				inSum, inSize = false, false
			case depth == 2 && inData:
				inData = false
				c, okSum := parseChecksum(sumType, sum)
				rel, okHref := cleanHref(href)
				if !okSum || !okHref || base || long || cur.typ == "" {
					skipped++
					break
				}
				cur.href, cur.sum = rel, c
				if n, err := strconv.ParseInt(strings.TrimSpace(size), 10, 64); err == nil && n > 0 {
					cur.size = n
				}
				if _, dup := t.data[rel]; dup {
					break
				}
				t.data[rel] = cur
				cost += int64(len(rel)+len(cur.typ)+len(c.hex)) + dataCost
				if cur.typ == "primary" && t.primary == nil {
					e := cur
					t.primary = &e
				}
			}
			depth--
		}
	}
}

// attr is the value of an attribute of an element read with RawToken, whose
// names keep their prefix as their space: "" for none, "xml" for xml:base.
func attr(tok xml.StartElement, space, local string) string {
	for _, a := range tok.Attr {
		if a.Name.Space == space && a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// hasAttr reports whether an element has an attribute, whatever its value.
func hasAttr(tok xml.StartElement, space, local string) bool {
	for _, a := range tok.Attr {
		if a.Name.Space == space && a.Name.Local == local {
			return true
		}
	}
	return false
}
