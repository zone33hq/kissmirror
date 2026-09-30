package npm

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/zone33hq/kissmirror/internal/store"
)

// The bounds of what a hosted version's record carries (Plan R ruling R5).
const (
	// MaxSummary is the largest record.summary of an npm version: the
	// render slice every index row of the package carries, from which the
	// packuments are rendered without a sidecar read.
	MaxSummary = 64 << 10
	// MaxReadme is the most bytes of a version's readme the record keeps:
	// a body may carry up to MaxJSONString, the packument shows the
	// latest's, and the public registry truncates long ones too.
	MaxReadme = 64 << 10
)

// dropped are the members of a version manifest as sent that the record
// does not keep as sent (ruling R5): the readme goes into the record apart,
// the tarball URL is the server's, deprecated is the record's state, and
// the rest the server computes itself.
var dropped = []string{
	"readme", "readmeFilename", "dist", "deprecated", "_id", "_npmUser", "hasInstallScript", "_hasShrinkwrap",
}

// corgiFields are the members of a version in the abbreviated packument
// (ruling R6, survey D3), the registry's documented set, which npm, pnpm
// and yarn install from: devDependencies among them (ruling R23), as the
// registry's documentation of the abbreviated format lists it.
var corgiFields = []string{
	"name", "version", "dist", "dependencies", "optionalDependencies", "peerDependencies", "peerDependenciesMeta",
	"bundleDependencies", "bin", "directories", "engines", "os", "cpu", "libc", "deprecated", "hasInstallScript",
	"_hasShrinkwrap", "funding", "license", "acceptDependencies", "devDependencies",
}

// VersionRecord is what BuildVersion makes of a publish for its record.
type VersionRecord struct {
	// Format is record.format: the version manifest as sent, without the
	// members of dropped, with _id, _npmUser, the server's dist, and
	// hasInstallScript and _hasShrinkwrap from the tarball, and the readme
	// truncated to MaxReadme bytes. At most store.MaxRecordFormat bytes.
	Format json.RawMessage
	// Summary is record.summary, the render slice: Format without its
	// readme, or, when that is larger than MaxSummary, only its
	// abbreviated fields with _id and _npmUser (Short).
	Summary json.RawMessage
	// Short says the summary holds only the abbreviated fields: the full
	// packument then shows those for this version.
	Short bool
}

// BuildVersion builds the record of a publish (ruling R5) from its body,
// the facts of its tarball, and the principal who published it, the
// _npmUser. The dist is the server's: the integrity from its sha512, the
// shasum from its sha1, fileCount and unpackedSize from the tarball; the
// client's tarball URL is never kept (ruling R1). Its refusals are
// Refusals: a manifest that stays larger than store.MaxRecordFormat, or
// whose abbreviated fields alone are larger than MaxSummary (413).
func BuildVersion(p *Publish, f *TarFacts, publisher string) (*VersionRecord, error) {
	sum, err := hex.DecodeString(p.SHA512)
	if err != nil {
		return nil, err
	}
	var server bytes.Buffer
	server.WriteString(`"_id":`)
	server.Write(jsonString(p.Name + "@" + p.Version))
	server.WriteString(`,"_npmUser":{"name":`)
	server.Write(jsonString(publisher))
	// An empty email, as no principal has one: npm view prints the
	// publisher as "name <email>", and "<undefined>" when it is missing
	// (Plan R ruling R30).
	server.WriteString(`,"email":""},"dist":{"integrity":"sha512-`)
	server.WriteString(base64.StdEncoding.EncodeToString(sum))
	server.WriteString(`","shasum":"`)
	server.WriteString(p.SHA1)
	server.WriteString(`","fileCount":`)
	server.WriteString(strconv.Itoa(f.FileCount))
	server.WriteString(`,"unpackedSize":`)
	server.WriteString(strconv.FormatInt(f.UnpackedSize, 10))
	server.WriteString(`}`)
	if f.HasInstallScript {
		server.WriteString(`,"hasInstallScript":true`)
	}
	server.WriteString(`,"_hasShrinkwrap":`)
	server.WriteString(strconv.FormatBool(f.HasShrinkwrap))

	full := sliceOf(p.Manifest, func(key []byte) bool {
		return !slices.ContainsFunc(dropped, func(k string) bool { return keyIs(key, k) })
	}, server.Bytes())
	rec := &VersionRecord{Summary: full}
	if len(full) > MaxSummary {
		rec.Short = true
		rec.Summary = sliceOf(p.Manifest, func(key []byte) bool {
			return !slices.ContainsFunc(dropped, func(k string) bool { return keyIs(key, k) }) &&
				slices.ContainsFunc(corgiFields, func(k string) bool { return keyIs(key, k) })
		}, server.Bytes())
		if len(rec.Summary) > MaxSummary {
			return nil, &Refusal{Status: http.StatusRequestEntityTooLarge, Msg: "version " + p.Version +
				"'s install fields (dependencies, bin, engines and the like) are larger than " + strconv.Itoa(MaxSummary) + " bytes"}
		}
	}
	rec.Format = full
	if p.Readme != "" {
		readme, err := encode(truncateUTF8(p.Readme, MaxReadme))
		if err != nil {
			return nil, err
		}
		rec.Format = append(append(append(full[:len(full)-1:len(full)-1], `,"readme":`...), readme...), '}')
	}
	if len(rec.Format) > store.MaxRecordFormat {
		return nil, &Refusal{Status: http.StatusRequestEntityTooLarge, Msg: "version " + p.Version +
			"'s manifest is larger than " + strconv.Itoa(store.MaxRecordFormat) + " bytes"}
	}
	return rec, nil
}

// sliceOf is the object manifest (a JSON object whose members have unique
// names) with the members keep keeps, in their order, then the members
// extra (JSON text without braces), compacted.
func sliceOf(manifest []byte, keep func(key []byte) bool, extra []byte) json.RawMessage {
	var out bytes.Buffer
	out.WriteByte('{')
	eachMember(manifest, skipSpace(manifest, 0), func(m member) {
		if !keep(m.key) {
			return
		}
		out.Write(manifest[m.at:m.end])
		out.WriteByte(',')
	})
	out.Write(extra)
	out.WriteByte('}')
	var c bytes.Buffer
	if json.Compact(&c, out.Bytes()) != nil {
		return out.Bytes() // valid JSON always compacts
	}
	return c.Bytes()
}

// truncateUTF8 is s cut to at most n bytes, at a character's start.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// appendVersion appends the object of one version of a packument, full or
// abbreviated (ruling R6), from the summary of its index row: the
// summary's members (the abbreviated fields alone for abbrev), with
// dist.tarball the sentinel then the tarball's path, /<name>/-/<file>, and
// deprecated when the version is. Each object holds one sentinel, which
// the caller counts in rendered.bases. The summary is the server's own
// (BuildVersion); one that is not a JSON object is an error.
func appendVersion(dst, summary []byte, abbrev bool, name, file, deprecated string) ([]byte, error) {
	i := skipSpace(summary, 0)
	if !json.Valid(summary) || summary[i] != '{' {
		return dst, errBadSummary
	}
	dst = append(dst, '{')
	first := true
	eachMember(summary, i, func(m member) {
		if abbrev && !slices.ContainsFunc(corgiFields, func(k string) bool { return keyIs(m.key, k) }) {
			return
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		if !keyIs(m.key, "dist") || summary[m.start] != '{' {
			dst = append(dst, summary[m.at:m.end]...)
			return
		}
		dst = append(dst, `"dist":{"tarball":"`...)
		dst = append(dst, sentinel...)
		link := jsonString(mirrorPath(name, file))
		dst = append(dst, link[1:]...)
		if inner := bytes.TrimSpace(summary[m.start+1 : m.end-1]); len(inner) > 0 {
			dst = append(dst, ',')
			dst = append(dst, inner...)
		}
		dst = append(dst, '}')
	})
	if deprecated != "" {
		if !first {
			dst = append(dst, ',')
		}
		dst = append(dst, `"deprecated":`...)
		dst = append(dst, jsonString(deprecated)...)
	}
	return append(dst, '}'), nil
}

// errBadSummary is an index row whose summary is not the object
// BuildVersion wrote.
var errBadSummary = errors.New("npm: a version's summary is not a JSON object")

// RevVersion is one version as Rev lists it: its sha256, and its state and
// reason (deprecated, and the message).
type RevVersion struct {
	Version, SHA256, State, Reason string
}

// Rev is a package's _rev (Plan R ruling R8): "1-" and 32 hex digits of the
// sha256 of a canonical listing of its versions, each with its sha256,
// state and reason, sorted by version, and of its dist-tags, sorted by
// name. It changes with every publish, delete, deprecation and tag change,
// and with nothing else; it is the same after a restart or a rebuild of
// the index, since it is computed from what they keep. A PUT or DELETE
// carrying another _rev was built from a packument that is no more.
func Rev(versions []RevVersion, tags map[string]string) string {
	vs := slices.Clone(versions)
	slices.SortFunc(vs, func(a, b RevVersion) int { return strings.Compare(a.Version, b.Version) })
	listing := struct {
		V [][4]string `json:"v"`
		T [][2]string `json:"t"`
	}{V: [][4]string{}, T: [][2]string{}}
	for _, v := range vs {
		listing.V = append(listing.V, [4]string{v.Version, v.SHA256, v.State, v.Reason})
	}
	names := make([]string, 0, len(tags))
	for n := range tags {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		listing.T = append(listing.T, [2]string{n, tags[n]})
	}
	b, _ := json.Marshal(listing) // strings and arrays always marshal
	sum := sha256.Sum256(b)
	return "1-" + hex.EncodeToString(sum[:])[:32]
}
