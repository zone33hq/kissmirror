// Package oci is the pull side of the OCI distribution API (OCI spec §4):
// the routes of /v2/<name>/..., image names and their library/ form, the
// platform map of §8, and the integration guides of §10. What is cached and
// how is the engine's business (§6); this package decides what a request
// asks for and of which upstream, and never sees the filesystem.
//
// The server hands a repo's handler every request that repo owns with the
// path /v2/<name>/...: the repo prefix of rule 1 (§4.1), when there was one,
// is already gone.
package oci

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/hosted"
)

// engine is what the format asks of the cache engine. *cache.Engine is the
// one implementation; the tests drive the handler through a fake.
type engine interface {
	ServeBlob(http.ResponseWriter, *http.Request, cache.BlobRequest) cache.Outcome
	ServeManifest(http.ResponseWriter, *http.Request, cache.ManifestRequest) cache.Outcome
	ResolveTag(context.Context, cache.TagRequest) (cache.TagInfo, error)
	ServePassthrough(http.ResponseWriter, *http.Request, cache.LookupRequest) cache.Outcome
	// Record counts the answers the format writes itself: the probe, a
	// refused push, a malformed request, a tag that could not be resolved.
	Record(*http.Request, string, cache.Outcome, time.Duration)
}

// Format is the oci repository format.
type Format struct {
	eng engine
	// platforms maps the hex of a manifest named by an index to its
	// platform (§8).
	platforms *lru
	// origins maps repo and image name to the upstream that last resolved
	// one of the image's tags, so that its manifests and blobs are asked
	// from where the tag was found (see upstreamFor).
	origins *lru

	// deps, cache and hosted serve the hosted oci repos (hosted.go, Plan
	// S): the engine itself, whose ServeStored answers from the store, and
	// the hosted service; nil where nothing is served, and a hosted repo
	// then answers 503.
	deps   format.Deps
	cache  *cache.Engine
	hosted hostedOCI
}

// New builds the format. Deps.Engine may be nil for a caller that only
// renders guides, such as `kissmirror client-config`; such a Format must
// never serve a request.
func New(d format.Deps) *Format {
	// A nil *cache.Engine in the interface would not be a nil interface, and
	// the handler would fail far from here; it is left out instead.
	var eng engine
	if d.Engine != nil {
		eng = d.Engine
	}
	f := newFormat(eng)
	f.deps, f.cache = d, d.Engine
	if f.deps.Logger == nil {
		f.deps.Logger = slog.New(slog.DiscardHandler)
	}
	if h, ok := d.Hosted.(hostedOCI); ok {
		f.hosted = h
	}
	return f
}

func newFormat(eng engine) *Format {
	return &Format{eng: eng, platforms: newLRU(platformEntries), origins: newLRU(platformEntries)}
}

func (f *Format) Name() string { return config.FormatOCI }

// nameEnd is the segment that ends the image name in the engine's keys,
// manifests/<name>/-/sha256/<hex> and tags/<name>/-/<tag> (OCI spec §6.3).
// A name has any number of segments, so without it the tag v1 of org/app,
// tags/org/app/v1, would be the directory of every tag of the image
// org/app/v1. No name segment can be "-" (segmentRE), and a tag or a digest
// has no "/", so the key reads back one way only.
const nameEnd = "-"

// PackageName is the image a key belongs to, for the index: the name of a
// manifest (manifests/<name>/-/sha256/<hex>) or of a tag
// (tags/<name>/-/<tag>). A blob belongs to every image that references it,
// so it has none (§9: blobs are logged with the digest, not the image).
func (f *Format) PackageName(key string) string {
	segs := strings.Split(key, "/")
	n := len(segs)
	switch {
	case segs[0] == "manifests" && n >= 5 && segs[n-3] == nameEnd && segs[n-2] == "sha256":
		return strings.Join(segs[1:n-3], "/")
	case segs[0] == "tags" && n >= 4 && segs[n-2] == nameEnd:
		return strings.Join(segs[1:n-2], "/")
	}
	return ""
}

// Handler serves one repo's share of /v2/: a hosted repo's push and pull
// (hosted.go), a proxy repo's pull.
func (f *Format) Handler(repo *config.Repo) http.Handler {
	if repo.Hosted() {
		return &hostedHandler{f: f, repo: repo, idle: hosted.UploadIdle}
	}
	return &repoHandler{f: f, repo: repo}
}

// Guides are the six environments of OCI spec §10.
func (f *Format) Guides() []guides.Template { return Guides() }
