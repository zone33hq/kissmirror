package npm

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// tarballContentType is what a tarball is served as when the upstream says
// nothing.
const tarballContentType = "application/octet-stream"

// located is where an upstream keeps a tarball, and the hash its document
// gives for it, in the engine's "<algo>:<hex>" form.
type located struct {
	up        *config.Upstream
	url, hash string
}

// tarball answers GET and HEAD /<name>/-/<file> (npm spec §4.3).
//
// The URL names no upstream, so that it has the public registry's shape,
// and the upstream is recovered from the documents. A name that one
// upstream pins, and a repo with one open upstream, have a single
// candidate, which is known before the store is asked: a hit reads no
// document. With several open upstreams, the first whose document lists the
// file is the one, and it is remembered, so that later hits read no
// document either.
func (h *repoHandler) tarball(w http.ResponseWriter, r *http.Request, name, file string, start time.Time) {
	key := tarballKey(name, file)
	if !validFile(file) || !validKey(key) {
		h.badRequest(w, r, "not a tarball file name", start)
		return
	}
	if cache.Denied(h.repo, name, file) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	cands := cache.Candidates(h.repo, name)
	if len(cands) == 0 {
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found", start)
		return
	}
	var up *config.Upstream
	var loc *located
	switch {
	case len(cands) == 1:
		up = cands[0]
	default:
		if up = h.origin(name, file); up == nil {
			var err error
			if loc, err = h.locate(r.Context(), cands, name, file); err != nil {
				h.resolveError(w, r, err, start)
				return
			}
			up = loc.up
		}
	}
	// ServeFile answers and counts the request itself, the pin check and
	// the deny list of step 1 included; Resolve runs on a miss only.
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: key, Kind: store.KindFile, Package: name, ContentType: tarballContentType,
		Resolve: func(ctx context.Context) (string, string, error) {
			if loc == nil {
				var err error
				if loc, err = h.find(ctx, up, name, file); err != nil {
					return "", "", err
				}
			}
			return loc.url, loc.hash, nil
		},
	})
}

// resolveError answers a tarball whose upstream could not be found.
func (h *repoHandler) resolveError(w http.ResponseWriter, r *http.Request, err error, start time.Time) {
	switch {
	case r.Context().Err() != nil:
		h.record(r, cache.Outcome{Status: 499}, start)
	case errors.Is(err, cache.ErrNotFound):
		h.fail(w, r, http.StatusNotFound, cache.NotFound, "not found upstream", start)
	case errors.Is(err, cache.ErrDenied):
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
	case errors.Is(err, cache.ErrClosed):
		h.fail(w, r, http.StatusServiceUnavailable, cache.Failed, "shutting down", start)
	default:
		h.fail(w, r, http.StatusBadGateway, cache.Failed, "the file could not be located upstream", start)
	}
}

// originKey keys the origins cache. Neither a repo name nor a package name
// holds a NUL.
func (h *repoHandler) originKey(name, file string) string {
	return h.repo.Name + "\x00" + name + "\x00" + file
}

// origin is the upstream whose document last listed the file, while it is
// still a candidate for the name, or nil.
func (h *repoHandler) origin(name, file string) *config.Upstream {
	if o, ok := h.f.origins.Get(h.originKey(name, file)); ok {
		return cache.Candidate(h.repo, o, name)
	}
	return nil
}

// locate is the search of npm spec §4.3 over several upstreams: in order,
// the first whose document lists the file. A document the upstream does not
// have, or one that does not list the file, moves on; an upstream that
// fails with nothing held stops the search, because the order is a security
// decision and the next upstream is not the one the operator put first
// (§5.3).
func (h *repoHandler) locate(ctx context.Context, cands []*config.Upstream, name, file string) (*located, error) {
	for _, up := range cands {
		loc, err := h.find(ctx, up, name, file)
		switch {
		case err == nil:
			h.f.origins.Put(h.originKey(name, file), up.Name)
			return loc, nil
		case !errors.Is(err, cache.ErrNotFound):
			return nil, err
		}
	}
	return nil, cache.ErrNotFound
}

// find looks the file up in the abbreviated document of one upstream,
// fetched if it is not held, which is the case of a lockfile install that
// asked for no document (§4.3). A file the document does not list costs
// one revalidation, in case it was published since, and then the answer is
// "not found": the engine leaves a document checked less than ten seconds
// ago alone, so a request for a file that does not exist cannot hammer an
// upstream (step-1 spec §8.4).
func (h *repoHandler) find(ctx context.Context, up *config.Upstream, name, file string) (*located, error) {
	asked := false
	for _, revalidate := range []bool{false, true} {
		if revalidate && asked {
			break
		}
		loc, pgAsked, err := h.findIn(ctx, up, name, file, revalidate)
		asked = asked || pgAsked
		if err != nil || loc != nil {
			return loc, err
		}
	}
	return nil, cache.ErrNotFound
}

// findIn reads one upstream's document once; loc is nil when the document
// does not list the file.
func (h *repoHandler) findIn(ctx context.Context, up *config.Upstream, name, file string, revalidate bool) (loc *located, asked bool, err error) {
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.PageFrom(ctx, h.docRequest(name, true), up, docHeader(true), revalidate)
		if err != nil {
			return nil, false, err
		}
		body, err := pg.Body()
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue // the copy was replaced under us: look it up once more
		case err != nil:
			return nil, pg.Asked, err
		}
		docURL, err := url.Parse(pg.Meta.URL)
		if err != nil {
			return nil, pg.Asked, fmt.Errorf("npm: the document's URL %q: %w", pg.Meta.URL, err)
		}
		v, ok, err := listed(body, name, file, docURL, h.keep(up, name))
		if err != nil {
			h.f.deps.Logger.Error("npm: document not read", "repo", h.repo.Name, "upstream", up.Name, "package", name, "err", err)
			return nil, pg.Asked, cache.ErrUpstream
		}
		if !ok {
			return nil, pg.Asked, nil
		}
		hash, err := hashOf(v.integrity, v.shasum)
		if err != nil {
			h.f.deps.Logger.Warn("npm: tarball not fetched", "repo", h.repo.Name, "upstream", up.Name, "package", name, "file", file, "err", err)
			return nil, pg.Asked, err
		}
		if hash == "" {
			h.event("info", up.Name, "%s has versions with neither integrity nor shasum: their tarballs are stored unverified", name)
		}
		return &located{up: up, url: v.url, hash: hash}, pg.Asked, nil
	}
	return nil, false, cache.ErrUpstream
}

// listedVersion is what the document says about the version whose tarball
// is the file.
type listedVersion struct {
	url, integrity, shasum string
}

// listed finds the version whose tarball is served as file, under the rules
// of the rewrite: the same file name, the same filter, so that the mirror
// fetches exactly what its documents advertise. Versions are read in a
// stable order, so that two versions claiming one file always resolve to
// the same one.
//
// It reads the document with the rewrite's raw scanner and its rules for
// keys (re-review 1 N2): matched exactly, escapes undone, the last of equal
// keys winning, a whole dist included. Decoding through a struct folded
// case, so that a "Versions" could be fetched while "versions" was
// advertised, and it copied the document on every tarball miss, outside
// the render slots.
func listed(doc []byte, name, file string, docURL *url.URL, keep keepFunc) (listedVersion, bool, error) {
	if !json.Valid(doc) {
		return listedVersion{}, false, fmt.Errorf("npm: the document of %s could not be read", name)
	}
	i := skipSpace(doc, 0)
	switch doc[i] {
	case '{':
	case 'n':
		return listedVersion{}, false, nil
	default:
		return listedVersion{}, false, fmt.Errorf("npm: the document of %s is not a JSON object", name)
	}
	all := member{start: -1}
	var err error
	eachMember(doc, i, func(m member) {
		if !keyIs(m.key, "versions") {
			return
		}
		if c := doc[m.start]; c != '{' && c != 'n' {
			err = fmt.Errorf("npm: the versions of %s are not an object", name)
		}
		all = m
	})
	switch {
	case err != nil:
		return listedVersion{}, false, err
	case all.start < 0 || doc[all.start] == 'n':
		return listedVersion{}, false, nil
	}
	last := map[string]member{}
	eachMember(doc, all.start, func(m member) { last[keyText(m.key)] = m })
	versions := make([]string, 0, len(last))
	for v := range last {
		versions = append(versions, v)
	}
	sort.Strings(versions)
	for _, v := range versions {
		dist, ok := lastDist(doc, last[v])
		if !ok {
			continue
		}
		u, f, ok := tarballFile(name, v, dist.url, docURL)
		if !ok || f != file || (keep != nil && !keep(u, f)) {
			continue
		}
		dist.url = u.String()
		return dist, true, nil
	}
	return listedVersion{}, false, nil
}

// lastDist is what a version's last dist says, as written; ok is false
// when the version or its dist is not an object, or when its tarball, its
// integrity or its shasum is there and is not a string (a null reads as
// nothing, as for encoding/json).
func lastDist(doc []byte, v member) (d listedVersion, ok bool) {
	if doc[v.start] != '{' {
		return d, false
	}
	dist := member{start: -1}
	eachMember(doc, v.start, func(m member) {
		if keyIs(m.key, "dist") {
			dist = m
		}
	})
	if dist.start < 0 || doc[dist.start] != '{' {
		return d, false
	}
	ok = true
	eachMember(doc, dist.start, func(m member) {
		var to *string
		switch {
		case keyIs(m.key, "tarball"):
			to = &d.url
		case keyIs(m.key, "integrity"):
			to = &d.integrity
		case keyIs(m.key, "shasum"):
			to = &d.shasum
		default:
			return
		}
		if doc[m.start] == 'n' {
			*to = ""
			return
		}
		s, isString := stringText(doc[m.start:m.end])
		ok = ok && isString
		*to = s
	})
	return d, ok
}

// hashOf is the hash the fill verifies (npm spec §4.4), in the engine's
// "<algo>:<hex>" form: the sha512 of dist.integrity when it has one, else
// its sha256 (review 1 M6: a few private registries write that one alone),
// else the sha1 of dist.shasum, else "" for none. integrity is an SRI
// string, "sha512-<base64>" in practice, possibly several of them separated
// by spaces, each with "?options" after it; other algorithms are ignored
// there. A sha512, a sha256 or a shasum that does not read is an error,
// never a silent "unverified": a document that says what a file must hash
// to and says it wrong is not a document to download on.
func hashOf(integrity, shasum string) (string, error) {
	for _, want := range []struct {
		algo string
		size int
	}{{"sha512", 64}, {"sha256", 32}} {
		for _, entry := range strings.Fields(integrity) {
			algo, digest, ok := strings.Cut(entry, "-")
			if !ok || algo != want.algo {
				continue
			}
			digest, _, _ = strings.Cut(digest, "?")
			sum, err := base64.StdEncoding.DecodeString(digest)
			if err != nil {
				sum, err = base64.RawStdEncoding.DecodeString(digest)
			}
			if err != nil || len(sum) != want.size {
				return "", fmt.Errorf("npm: the integrity %.100q is not a %s", entry, want.algo)
			}
			return want.algo + ":" + hex.EncodeToString(sum), nil
		}
	}
	if shasum == "" {
		return "", nil
	}
	if b, err := hex.DecodeString(shasum); err != nil || len(b) != 20 {
		return "", fmt.Errorf("npm: the shasum %.100q is not a sha1", shasum)
	}
	return "sha1:" + strings.ToLower(shasum), nil
}
