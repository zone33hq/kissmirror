package npm

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
)

// maxServiceBody caps an audit request's body (npm spec §4.5): the package
// list of a large lockfile is a few hundred kilobytes.
const maxServiceBody = 8 << 20

// maxAuditDepth caps how deep a legacy audit body nests its objects and
// arrays (re-review 1 N1). A lockfile's tree nests a few dozen levels at
// the very most; a body nested thousands of levels deep is no lockfile,
// only a way of making the stripper work, and is refused before it is
// stripped. The bulk body is flat, name to versions, and has no such cap.
const maxAuditDepth = 64

// bulkAuditPath is the bulk advisory endpoint, relative to the registry's
// root; every other audit endpoint takes the legacy body.
const bulkAuditPath = "-/npm/v1/security/advisories/bulk"

// forward relays an audit or a search to the first upstream with services
// (npm spec §4.5), never stored. path is relative to the registry's root;
// the query goes with it for the search. Without such an upstream the
// answer is a 404, which npm install ignores and npm audit reports.
func (h *repoHandler) forward(w http.ResponseWriter, r *http.Request, path string, query bool, start time.Time) {
	up := h.servicesUpstream()
	if up == nil {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "no upstream of this repo has services: audit and search are not available", start)
		return
	}
	target := up.URL + path
	if query && r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	if r.Method == http.MethodPost {
		body, ok := h.requestBody(w, r, start)
		if !ok {
			return
		}
		// nestsDeeper reads any text, so it comes first, and the validity of
		// the rare deep body is checked alone: what is not JSON goes as it
		// came, however it looks.
		if path != bulkAuditPath && nestsDeeper(body, maxAuditDepth) && json.Valid(body) {
			h.writeJSON(w, r, http.StatusBadRequest, `{"error":"npm: the audit body nests too deep"}`, start)
			return
		}
		body = h.withoutPinned(up, path, body)
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Content-Encoding")
	}
	// Forward answers and counts the request itself; the client's
	// Authorization never reaches the upstream (§4.6).
	h.f.deps.Engine.Forward(w, r, cache.ForwardRequest{Repo: h.repo, Upstream: up, URL: target, MaxBody: maxServiceBody})
}

// servicesUpstream is the first upstream with services set, or nil.
func (h *repoHandler) servicesUpstream() *config.Upstream {
	for _, up := range h.repo.Upstreams {
		if up.Services {
			return up
		}
	}
	return nil
}

// requestBody reads an audit request's body, decoded. npm sends the bulk
// advisory request gzipped, with Content-Encoding: gzip, and the relay
// passes the request's Content-Type on and nothing else, so the body is
// decoded here, within the same cap, rather than handed to the upstream as
// bytes it would not know how to read; and the pinned names are taken out
// of the decoded text (review 1 I1). An encoding other than gzip is
// refused. ok is false when the request was answered instead.
func (h *repoHandler) requestBody(w http.ResponseWriter, r *http.Request, start time.Time) (body []byte, ok bool) {
	tooLarge := func() ([]byte, bool) {
		h.record(r, cache.Fail(w, http.StatusRequestEntityTooLarge, "", "", "the request body is larger than "+strconv.Itoa(maxServiceBody)+" bytes"), start)
		return nil, false
	}
	unreadable := func(msg string) ([]byte, bool) {
		if r.Context().Err() != nil {
			h.record(r, cache.Outcome{Status: 499}, start)
			return nil, false
		}
		h.badRequest(w, r, msg, start)
		return nil, false
	}
	if r.ContentLength > maxServiceBody {
		return tooLarge()
	}
	var in io.Reader = io.LimitReader(r.Body, maxServiceBody+1)
	gzipped := false
	switch strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))) {
	case "", "identity":
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(in)
		if err != nil {
			return unreadable("the request body is not gzip")
		}
		in, gzipped = zr, true
	default:
		h.record(r, cache.Fail(w, http.StatusUnsupportedMediaType, "", "", "the request body's encoding is not gzip"), start)
		return nil, false
	}
	plain, err := io.ReadAll(io.LimitReader(in, maxServiceBody+1))
	switch {
	case err != nil && gzipped:
		return unreadable("the request body is not gzip")
	case err != nil:
		return unreadable("the request body could not be read")
	case len(plain) > maxServiceBody:
		return tooLarge()
	}
	return plain, true
}

// withoutPinned is an audit body with the names pinned to another upstream
// taken out (review 1 I1). npm runs an audit on every install and sends it
// the whole lockfile's package list, pinned scopes included; the services
// upstream is usually the public registry, which is exactly where a pinned
// name must never go (npm spec §1, §5.3). A name the services upstream is
// not a candidate for is one it has no business hearing of.
//
// The bulk advisory body is an object keyed by name; the legacy audit body
// of npm 6 and Yarn 1 is the lockfile's tree, whose requires and
// dependencies name packages at every level, and whose install and remove
// list what the command changes. Only those are touched: every other value
// goes as the client wrote it, and a body with nothing to take out, or
// that is not JSON, goes byte for byte, for the upstream to judge. The
// legacy body's own name, the project's, is left: it is no dependency, and
// the audit needs it.
//
// The body is read once and written once, into one buffer, whatever its
// depth (re-review 1 N1); forward refuses a legacy body deeper than
// maxAuditDepth before it gets here.
func (h *repoHandler) withoutPinned(up *config.Upstream, path string, body []byte) []byte {
	return withoutNames(body, path == bulkAuditPath, func(name string) bool { return cache.Candidate(h.repo, up.Name, name) == nil })
}

// withoutNames is body, a bulk advisory body or a legacy one, without the
// names drop says to take out; body itself when there are none, or when
// it is not a JSON object.
func withoutNames(body []byte, bulk bool, drop func(name string) bool) []byte {
	if !json.Valid(body) {
		return body
	}
	at := skipSpace(body, 0)
	if body[at] != '{' {
		return body
	}
	s := &stripper{b: body, out: make([]byte, 0, len(body)), drop: drop}
	if bulk {
		s.object(at, s.named)
	} else {
		s.tree(at, true)
	}
	if !s.changed {
		return body
	}
	return s.out
}

// stripper takes package names out of a JSON text, b, writing what it
// keeps to out. Each of its methods writes one value of b to out and
// returns the index just past it in b, so that no part of b is read or
// written twice (re-review 1 N1). changed says whether it took anything
// out.
type stripper struct {
	b       []byte
	out     []byte
	drop    func(name string) bool
	changed bool
}

// dropKey reports whether a member is keyed by a name to take out.
func (s *stripper) dropKey(key []byte) bool {
	if s.drop(keyText(key)) {
		s.changed = true
		return true
	}
	return false
}

// object writes the object at b[at], each member's value written by value,
// which returns where the value ends and whether the member stays. value
// writes nothing of a member it leaves out, so that leaving it out is
// taking back its key and colon.
func (s *stripper) object(at int, value func(key []byte, start int) (end int, keep bool)) int {
	s.out = append(s.out, '{')
	first := true
	end := walkMembers(s.b, at, func(key []byte, kat, start int) int {
		mark := len(s.out)
		if !first {
			s.out = append(s.out, ',')
		}
		s.out = append(s.out, s.b[kat:start]...) // the key and its colon
		end, keep := value(key, start)
		if !keep {
			s.out = s.out[:mark]
			return end
		}
		first = false
		return end
	})
	s.out = append(s.out, '}')
	return end
}

// copied writes the value at b[start] as it is written.
func (s *stripper) copied(start int) (end int, keep bool) {
	end = valueEnd(s.b, start)
	s.out = append(s.out, s.b[start:end]...)
	return end, true
}

// named is a member keyed by a package name: out when the name is to be
// taken out, as it is written otherwise.
func (s *stripper) named(key []byte, start int) (end int, keep bool) {
	if s.dropKey(key) {
		return valueEnd(s.b, start), false
	}
	return s.copied(start)
}

// dependency is a member of a dependencies object: out when the name is to
// be taken out, a tree of its own when it is an object.
func (s *stripper) dependency(key []byte, start int) (end int, keep bool) {
	switch {
	case s.dropKey(key):
		return valueEnd(s.b, start), false
	case s.b[start] == '{':
		return s.tree(start, false), true
	}
	return s.copied(start)
}

// tree is the legacy audit body, or one of its dependencies: the pinned
// names out of requires and dependencies, and out of the dependencies of
// every dependency kept; at the top, out of install and remove.
func (s *stripper) tree(at int, top bool) int {
	return s.object(at, func(key []byte, start int) (int, bool) {
		switch c := s.b[start]; {
		case c == '{' && keyIs(key, "requires"):
			return s.object(start, s.named), true
		case c == '{' && keyIs(key, "dependencies"):
			return s.object(start, s.dependency), true
		case top && c == '[' && (keyIs(key, "install") || keyIs(key, "remove")):
			return s.names(start), true
		}
		return s.copied(start)
	})
}

// names is an array of package names, or of name@spec, without the ones
// to take out.
func (s *stripper) names(at int) int {
	s.out = append(s.out, '[')
	first := true
	end := walkElements(s.b, at, func(start int) int {
		end := valueEnd(s.b, start)
		v := s.b[start:end]
		if spec, ok := stringText(v); ok && s.drop(specName(spec)) {
			s.changed = true
			return end
		}
		if !first {
			s.out = append(s.out, ',')
		}
		first = false
		s.out = append(s.out, v...)
		return end
	})
	s.out = append(s.out, ']')
	return end
}

// specName is the package a spec names: "@scope/name@1.0.0" is
// "@scope/name", "name@^1" is "name", a bare name is itself.
func specName(spec string) string {
	from := 0
	if strings.HasPrefix(spec, "@") {
		from = 1
	}
	if i := strings.IndexByte(spec[from:], '@'); i >= 0 {
		return spec[:from+i]
	}
	return spec
}
