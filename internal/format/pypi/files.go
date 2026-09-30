package pypi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/store"
)

// fileContentType is what a distribution file is served as when the upstream
// says nothing. A wheel is an archive; nothing should try to render it.
const fileContentType = "application/octet-stream"

// file answers GET /<repo>/files/<upstream>/<project>/<filename> and its
// .metadata companion (spec §8.4).
//
// Step 1 is here, steps 2 and 4 belong to the engine, and step 3 — read the
// page of that one upstream and find the file in it — is the Resolve the
// engine calls only on a miss, so that a hit never reads a page.
func (h *repoHandler) file(w http.ResponseWriter, r *http.Request, upstreamName, project, filename string, start time.Time) {
	up := h.upstream(upstreamName)
	if up == nil {
		// A hand-made URL naming an upstream this repo does not have. It is
		// refused here rather than in the engine, which needs the upstream to
		// be able to refuse anything at all.
		h.fail(w, r, http.StatusForbidden, cache.Refused, "that upstream does not serve this repo", start)
		return
	}
	key := fileKeyFor(project, filename)
	if !validKey(key) {
		h.badRequest(w, r, start)
		return
	}
	// A distribution file whose own name ends in ".metadata" is unreachable:
	// the suffix always reads as "the core metadata of <name>". No index
	// publishes such a name, and the alternative — a query parameter or a
	// second path — would be a second key for one file (spec §4.2).
	kind, dist := store.KindFile, filename
	if name, ok := strings.CutSuffix(filename, metadataSuffix); ok {
		kind, dist = store.KindMetadata, name
	}
	// ServeFile answers and counts the request itself, the pin check and the
	// deny list of step 1 included.
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: key, Kind: kind, Package: project, ContentType: fileContentType,
		Resolve: func(ctx context.Context) (string, string, error) {
			return h.resolve(ctx, up, project, dist, kind == store.KindMetadata)
		},
	})
}

// resolve is step 3 and step 5 of spec §8.4: where the upstream keeps the
// file, and the hash its page gives for it, in the engine's "sha256:<hex>"
// form (npm spec §4.4).
func (h *repoHandler) resolve(ctx context.Context, up *config.Upstream, project, filename string, metadata bool) (string, string, error) {
	f, err := h.findFile(ctx, up, project, filename)
	if err != nil {
		return "", "", err
	}
	if !metadata {
		return f.URL, sha256Of(f.Hashes), nil
	}
	if f.CoreMetadata == nil {
		// Core metadata is advertised only when the upstream advertises it
		// (spec §8.3). Asking for a document the page does not announce would
		// be one upstream request per install for something that is not there.
		return "", "", cache.ErrNotFound
	}
	return metadataURL(f.URL), sha256Of(f.CoreMetadata.Hashes), nil
}

// metadataURL is the file's URL with .metadata appended to its path, as PEP
// 658 says and as uv does; a query string stays where it is. (pip appends to
// the URL without its fragment, query included; an upstream that signs its
// file URLs cannot serve metadata under either spelling and answers 403, and
// the installer falls back to the wheel.) An unparsable URL cannot have
// reached this point: Filter drops it.
func metadataURL(fileURL string) string {
	u, err := url.Parse(fileURL)
	if err != nil {
		return fileURL + metadataSuffix
	}
	u.Path += metadataSuffix
	if u.RawPath != "" {
		u.RawPath += metadataSuffix
	}
	return u.String()
}

// sha256Of is the digest the engine checks a download against, as
// "sha256:<hex>": the same value the rendered page advertises, and only when
// it is really a sha256. The page falls back to another hash when the
// upstream's sha256 is not a token, and handing the engine that value anyway
// would make every download mismatch: the file would never become
// cacheable, quietly, for as long as the upstream writes it that way.
func sha256Of(hashes map[string]string) string {
	if name, value := (File{Hashes: hashes}).Hash(); name == "sha256" {
		return "sha256:" + value
	}
	return ""
}

// findFile looks the filename up in the page of one upstream. A filename that
// is absent from a page the upstream was not asked about during this request
// costs one revalidation, and then the answer is "not found": the engine
// leaves a page checked less than ten seconds ago alone, so an anonymous
// request for a name that does not exist cannot hammer an upstream (§8.4).
func (h *repoHandler) findFile(ctx context.Context, up *config.Upstream, project, filename string) (File, error) {
	page, err := h.upstreamPage(ctx, up, project, false)
	if err != nil {
		return File{}, err
	}
	if f, ok := page.Find(filename); ok {
		return f, nil
	}
	if !page.asked {
		if page, err = h.upstreamPage(ctx, up, project, true); err != nil {
			return File{}, err
		}
		if f, ok := page.Find(filename); ok {
			return f, nil
		}
	}
	return File{}, cache.ErrNotFound
}

// parsedPage is a page of one upstream, with the flag that decides whether a
// forced revalidation is still worth it.
type parsedPage struct {
	*Page
	asked bool
}

// upstreamPage reads, parses and filters the project page of one upstream.
func (h *repoHandler) upstreamPage(ctx context.Context, up *config.Upstream, project string, revalidate bool) (parsedPage, error) {
	key := pageKeyFor(project)
	if !validKey(key) {
		return parsedPage{}, cache.ErrNotFound
	}
	q := h.pageRequest(project, key)
	asked := false
	for round := 0; round < 2; round++ {
		pg, err := h.f.deps.Engine.PageFrom(ctx, q, up, upstreamHeader, revalidate)
		if err != nil {
			return parsedPage{}, err
		}
		asked = asked || pg.Asked
		parsed, err := h.parse(pg, project)
		switch {
		case errors.Is(err, cache.ErrReplaced) || errors.Is(err, store.ErrNotFound):
			continue // the copy was replaced under us: look it up once more
		case err != nil:
			h.f.deps.Logger.Error("pypi: page not parsed", "repo", h.repo.Name, "upstream", up.Name, "project", project, "err", err)
			return parsedPage{}, cache.ErrUpstream
		}
		return parsedPage{Page: parsed, asked: asked}, nil
	}
	return parsedPage{}, cache.ErrUpstream
}
