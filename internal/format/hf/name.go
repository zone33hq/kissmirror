package hf

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The names of AI spec §5.1 and §5.2, and the store keys of §6.1 as the
// survey's rulings U4, U7, U11 and U12 amend them. Every name a client can
// spell two ways is brought to one spelling here, before any check or key:
// a revision is decoded once and escaped once, a file path is decoded
// segment by segment and checked, and a repo id is taken as written, with
// no escape allowed in it (its characters need none).

// errBadName is a request whose id, revision or path cannot name anything
// the Hub holds: a 400, before anything else is asked.
var errBadName = errors.New("hf: not a repo id, revision or path")

// idEnd is the segment that ends a repo id in a key, OCI's nameEnd (OCI spec
// §6.3): an id has one or two segments, so without it the legacy id gpt2's
// keys would be a directory of the keys of an id gpt2/<name>. No id segment
// can be "-" (validIDSegment), so a key reads back one way only.
const idEnd = "-"

// refsTop is the first segment of every ref's key (refKey): the refs live
// apart from the ids' other keys.
const refsTop = "refs"

// defaultRef is the name of the ref of a request that names no revision (AI
// spec §5.1): the repo's default branch, whatever it is called. Git forbids
// "~" in a ref name, and validRevision refuses it, so no branch can have it.
const defaultRef = "~default"

// repoID is a Hub repo: a model or a dataset, and its id as the client or
// the Hub wrote it, "<org>/<name>" or a legacy "<name>".
type repoID struct {
	dataset bool
	id      string
}

// typ is the id's kind as the API spells it: "models" or "datasets".
func (r repoID) typ() string {
	if r.dataset {
		return "datasets"
	}
	return "models"
}

// name is the id as the configuration matches it (deny, gated, allow and an
// upstream's names) and as the index lists it (AI spec §6.5): "<org>/<name>"
// for a model, "datasets/<org>/<name>" for a dataset.
func (r repoID) name() string {
	if r.dataset {
		return "datasets/" + r.id
	}
	return r.id
}

// keyBase is what every key of the id starts with: "<type>/<id>/-".
func (r repoID) keyBase() string { return r.typ() + "/" + r.id + "/" + idEnd }

// apiPath is the id's API path, relative to an upstream's root.
func (r repoID) apiPath() string { return "api/" + r.typ() + "/" + r.id }

// resolvePath is the id's file path prefix, relative to an upstream's root:
// "<id>" for a model, "datasets/<id>" for a dataset.
func (r repoID) resolvePath() string { return r.name() }

// validID reports whether id is a Hub repo id: one or two segments, the
// rule of huggingface_hub's validate_repo_id (utils/_validators.py) in
// ASCII: each segment 1 to 96 of letters, digits, '_', '-' and '.', starting
// and ending with a letter, a digit or '_'; no "--" or ".." anywhere, and no
// ".git" at the end.
func validID(id string) bool {
	segs := strings.Split(id, "/")
	if len(segs) > 2 || strings.Contains(id, "--") || strings.Contains(id, "..") || strings.HasSuffix(id, ".git") {
		return false
	}
	for _, s := range segs {
		if !validIDSegment(s) {
			return false
		}
	}
	return true
}

func validIDSegment(s string) bool {
	if len(s) < 1 || len(s) > 96 || !wordByte(s[0]) || !wordByte(s[len(s)-1]) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !wordByte(c) && c != '-' && c != '.' {
			return false
		}
	}
	return true
}

func wordByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// maxRevision bounds a revision, decoded: a git ref name is short. Its
// escaped form can be longer than a key segment, and is then hashed
// (refSegment).
const maxRevision = 200

// parseRevision decodes a revision from its one raw segment (survey U12):
// refs%2Fconvert%2Fparquet is refs/convert/parquet, and m%61in is main.
func parseRevision(raw string) (string, error) {
	rev, err := url.PathUnescape(raw)
	if err != nil || !validRevision(rev) {
		return "", errBadName
	}
	return rev, nil
}

// validRevision is git's rule for a ref name (git check-ref-format), which
// every branch, tag and ref of the Hub follows, plus a commit sha: no
// control character, space, '~', '^', ':', '?', '*', '[' or '\'; no "..",
// "@{" or "//"; no component that starts with '.' or ends with ".lock"; no
// '/' or '.' at either end; not "@". defaultRef is not one, which is why it
// is safe to key the default branch's ref under it.
func validRevision(rev string) bool {
	if rev == "" || rev == "@" || len(rev) > maxRevision || !utf8.ValidString(rev) ||
		strings.ContainsAny(rev, " ~^:?*[\\") || strings.Contains(rev, "..") ||
		strings.Contains(rev, "@{") || strings.Contains(rev, "//") ||
		strings.HasPrefix(rev, "/") || strings.HasSuffix(rev, "/") || strings.HasSuffix(rev, ".") {
		return false
	}
	for _, r := range rev {
		if unicode.IsControl(r) {
			return false
		}
	}
	for _, c := range strings.Split(rev, "/") {
		if strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// isCommit reports whether a revision is a commit sha: 40 lower-case hex
// digits, the form the Hub gives in sha and X-Repo-Commit. A commit needs no
// ref (AI spec §5.1).
func isCommit(rev string) bool { return isHex(rev, 40) }

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// refSegment is a revision as one key segment: escaped, so that
// refs/convert/parquet is refs%2Fconvert%2Fparquet whatever the client sent,
// defaultRef for the default branch, and "~sha256-<hex>" for a revision
// whose escaped form does not fit a segment, as treeSegment does (the
// review of Plan U, U-M3): a revision bounded at maxRevision bytes decoded
// can be three times longer escaped. No escaped revision starts with '~',
// which git and validRevision refuse.
func refSegment(rev string) string {
	if rev == "" {
		return defaultRef
	}
	esc := url.PathEscape(rev)
	if len(esc) > 250 {
		s := sha256.Sum256([]byte(rev))
		return "~sha256-" + hex.EncodeToString(s[:])
	}
	return esc
}

// Limits of a file path: what the Hub serves is well within them, and what
// is outside them is refused before a key is built.
const (
	maxPath        = 4096
	maxPathSegment = 255
)

// parsePath decodes a file or directory path from its raw segments (survey
// U12): each is decoded, %2F included, and they are joined, so that
// onnx%2Fconfig.json is onnx/config.json. A path with an empty, "." or ".."
// segment, a backslash or a control character is refused. The empty path,
// no segment at all, is the root; only a listing asks for it.
func parsePath(raw []string) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	p, err := url.PathUnescape(strings.Join(raw, "/"))
	if err != nil || !validPath(p) {
		return "", errBadName
	}
	return p, nil
}

// validPath reports whether p can be a file or directory of a Hub repo, and
// be named in a key.
func validPath(p string) bool {
	if p == "" || len(p) > maxPath || !utf8.ValidString(p) {
		return false
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." || len(s) > maxPathSegment {
			return false
		}
		for _, r := range s {
			if unicode.IsControl(r) || r == '\\' {
				return false
			}
		}
	}
	return true
}

// escapePath is a path for a URL: each segment escaped, the '/' kept.
func escapePath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// The keys of AI spec §6.1 as the survey's rulings U2, U4 and U11 fix them.
// Only a canonical id (the one the Hub's own answer names) is ever passed
// to infoKey, treeKey and the blob keys (survey U7); refKey takes the id as
// the client spelled it, lowercased, since the ref is what finds the
// canonical one.

// refKey is the key of a ref: refs/<type>/<id>/-/<escaped rev>, the id
// lowercased (the review of Plan U, U-M6). The Hub's ids are
// case-insensitive, so the case variants a client can invent share one ref,
// one object and one upstream request instead of one each; the ref's answer
// still names the canonical id, which the variant is sent to (U7). Only the
// ref's key is lowercased: every other key is the canonical id's as the Hub
// writes it.
//
// The refs live under their own first segment, apart from the ids' other
// keys (the re-review of Plan U, R-M3): under <type>/<id>/-/refs/, a
// mixed-case id's ref would make the directory <type>/<id lowercased>,
// which a store that ignores case (a development store on APFS) takes for
// the canonical id's own; its infos and tree pages would go into it, and
// the store's walk, which reads a sidecar back only under the path its key
// names, would pass over them and report them as orphans. No key starts
// with "refs" but a ref's, and every ref key is lowercase, so no two keys
// spell one directory two ways.
func refKey(r repoID, rev string) string {
	r.id = strings.ToLower(r.id)
	return refsTop + "/" + r.keyBase() + "/" + refSegment(rev)
}

// infoKey is the key of a commit's info: <type>/<id>/-/commits/<sha>/info.json.
func infoKey(r repoID, sha string) string {
	return r.keyBase() + "/commits/" + sha + "/info.json"
}

// treeKey is the key of one tree page (survey U11):
// <type>/<id>/-/commits/<sha>/tree/<path segment>/<query hash>. The listing
// of a directory is never a directory of another's, whatever git allows in
// a path, since the path is one segment.
func treeKey(r repoID, sha, path, query string) string {
	q := sha256.Sum256([]byte(query))
	return r.keyBase() + "/commits/" + sha + "/tree/" + treeSegment(path) + "/" + hex.EncodeToString(q[:])
}

// treeSegment is a directory path as one key segment: "~" for the root,
// the path escaped with '/' and '~' escaped too (so no escaped path is "~"
// or starts with "~sha256-"), and "~sha256-<hex>" for a path whose escaped
// form does not fit a segment.
func treeSegment(path string) string {
	if path == "" {
		return "~"
	}
	esc := strings.ReplaceAll(url.PathEscape(path), "~", "%7E")
	if len(esc) > 250 {
		s := sha256.Sum256([]byte(path))
		return "~sha256-" + hex.EncodeToString(s[:])
	}
	return esc
}

// The blob keys (survey U4): a file's bytes named by the hash the Hub gives
// for them, shared by every model, dataset, fork and commit of the repo and
// upstream (AI spec §6.1).
func sha256Key(hex string) string  { return "blobs/sha256/" + hex }
func gitSHA1Key(hex string) string { return "blobs/gitsha1/" + hex }

// routeKind is what a request asks for (AI spec §5.2, as amended).
type routeKind int

const (
	routeNone      routeKind = iota // anything else: 404 EntryNotFound
	routeInfo                       // api/<type>/<id>[/revision/<rev>]
	routeTree                       // api/<type>/<id>/tree/<rev>[/<path>]
	routePathsInfo                  // api/<type>/<id>/paths-info/<rev>
	routeXetToken                   // api/<type>/<id>/xet-read-token/<rev>: 404 (§5.3)
	routeResolve                    // [datasets/]<id>/resolve/<rev>/<path>
)

// route is a parsed request.
type route struct {
	kind routeKind
	repo repoID
	rev  string // decoded; "" for the default branch
	path string // decoded; the file of a resolve, the directory of a tree

	// before and after are the raw path around the id, so that a redirect to
	// the canonical id keeps everything else as the client wrote it (U7):
	// "/api/models/" or "/datasets/" or "/", and "/resolve/main/x.json".
	before, after string
}

// apiWords are the words that follow an id in an API path. When the second
// segment after the type is one of them, the id is a legacy one; when the
// third is, the id has two segments (survey U12's rule, in the API's
// terms). Words the mirror does not serve are listed too, so that
// api/models/gpt2/parquet is gpt2's parquet, a 404, and not an id.
var apiWords = map[string]bool{
	"revision": true, "tree": true, "paths-info": true, "xet-read-token": true,
	"parquet": true, "refs": true, "commits": true, "commit": true, "resolve": true,
	"treesize": true, "discussions": true, "settings": true, "preupload": true,
	"lfs-files": true, "scan": true, "compare": true, "croissant": true,
}

// parseRoute reads an escaped path (r.URL.EscapedPath(), the repo prefix
// stripped). An unknown shape is routeNone; a known shape whose id,
// revision or path cannot be one is errBadName.
func parseRoute(escaped string) (route, error) {
	segs := strings.Split(strings.TrimPrefix(escaped, "/"), "/")
	if segs[0] == "api" {
		return parseAPI(segs[1:])
	}
	return parseResolve(segs)
}

func parseAPI(segs []string) (route, error) {
	if len(segs) < 2 || (segs[0] != "models" && segs[0] != "datasets") {
		return route{}, nil
	}
	rt := route{repo: repoID{dataset: segs[0] == "datasets"}, before: "/api/" + segs[0] + "/"}
	s := segs[1:]
	n := 0
	switch {
	case len(s) >= 3 && apiWords[s[2]]:
		n = 2
	case len(s) >= 2 && apiWords[s[1]]:
		n = 1
	case len(s) <= 2:
		n = len(s)
	default:
		return route{}, nil
	}
	rt.repo.id = strings.Join(s[:n], "/")
	rt.after = joinAfter(s[n:])
	rest := s[n:]
	switch {
	case len(rest) == 0:
		rt.kind = routeInfo
	case rest[0] == "revision" && len(rest) == 2:
		rt.kind = routeInfo
	case rest[0] == "tree" && len(rest) >= 2:
		rt.kind = routeTree
	case rest[0] == "paths-info" && len(rest) == 2:
		rt.kind = routePathsInfo
	case rest[0] == "xet-read-token":
		return route{kind: routeXetToken}, nil
	default:
		return route{}, nil
	}
	if !validID(rt.repo.id) {
		return route{}, errBadName
	}
	var err error
	if len(rest) >= 2 {
		if rt.rev, err = parseRevision(rest[1]); err != nil {
			return route{}, err
		}
	}
	if rt.kind == routeTree {
		if rt.path, err = parsePath(rest[2:]); err != nil {
			return route{}, err
		}
	}
	return rt, nil
}

func parseResolve(segs []string) (route, error) {
	rt := route{kind: routeResolve, before: "/"}
	s := segs
	if s[0] == "datasets" {
		rt.repo.dataset, rt.before, s = true, "/datasets/", s[1:]
	}
	n := 0
	switch {
	case len(s) >= 5 && s[2] == "resolve":
		n = 2
	case len(s) >= 4 && s[1] == "resolve":
		n = 1
	default:
		return route{}, nil
	}
	if s[0] == "api" || s[0] == "spaces" || s[0] == "models" || s[0] == "datasets" {
		return route{}, nil // those prefixes are not ids (U12)
	}
	rt.repo.id = strings.Join(s[:n], "/")
	rt.after = joinAfter(s[n:])
	if !validID(rt.repo.id) {
		return route{}, errBadName
	}
	var err error
	if rt.rev, err = parseRevision(s[n+1]); err != nil {
		return route{}, err
	}
	if rt.path, err = parsePath(s[n+2:]); err != nil {
		return route{}, err
	}
	return rt, nil
}

func joinAfter(segs []string) string {
	if len(segs) == 0 {
		return ""
	}
	return "/" + strings.Join(segs, "/")
}

// PackageName is the repo a key belongs to (AI spec §6.5, survey U21): the
// id of a ref, an info or a tree page, "<org>/<name>" for a model and
// "datasets/<org>/<name>" for a dataset; a ref's is lowercased, as its key
// is. A blob is shared by every repo that lists it and has none from its
// key; its sidecar names the first repo it was fetched for.
func packageName(key string) string {
	segs := strings.Split(key, "/")
	ref := len(segs) > 0 && segs[0] == refsTop
	if ref {
		segs = segs[1:]
	}
	if len(segs) < 4 || (segs[0] != "models" && segs[0] != "datasets") {
		return ""
	}
	end := -1
	for i := 2; i <= 3 && i < len(segs); i++ {
		if segs[i] == idEnd {
			end = i
			break
		}
	}
	switch {
	case end < 0:
		return ""
	case ref && len(segs) != end+2:
		return "" // a ref's key ends with its revision's one segment
	case !ref && (len(segs) < end+3 || segs[end+1] != "commits"):
		return ""
	}
	r := repoID{dataset: segs[0] == "datasets", id: strings.Join(segs[1:end], "/")}
	if !validID(r.id) {
		return ""
	}
	return r.name()
}
