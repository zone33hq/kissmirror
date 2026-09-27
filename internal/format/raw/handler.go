// Package raw is the raw repository format (spec §8.5): every path under
// /<repo>/ maps to the same path under the upstream's URL, with the
// revalidate rule of §6.3 and a default TTL of a day. It understands nothing
// about what it serves, which is the point: it mirrors release archives,
// installer scripts and anything else that is fetched by URL.
package raw

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Format is the raw format (format.Format).
type Format struct {
	deps format.Deps
}

// New builds the raw format over the engine it serves from.
func New(deps format.Deps) *Format {
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.DiscardHandler)
	}
	return &Format{deps: deps}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatRaw }

// PackageName is empty for every key: a raw repo has no notion of package,
// so its objects are indexed under no name and never appear in a listing of
// packages (spec §8.1).
func (f *Format) PackageName(string) string { return "" }

// Guides are the raw integration guides of spec §11.7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one raw repo. The request's path has the repo prefix
// stripped, so it starts with "/". A hosted repo is served by the hosted
// handler (hosted.go).
func (f *Format) Handler(repo *config.Repo) http.Handler {
	if repo.Hosted() {
		return &hostedHandler{f: f, repo: repo, idle: hosted.UploadIdle}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(w, r, repo)
	})
}

func (f *Format) serve(w http.ResponseWriter, r *http.Request, repo *config.Repo) {
	start := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		// A refused method has no result (spec §6.8).
		f.deps.Engine.Record(r, repo.Name, cache.Outcome{Status: http.StatusMethodNotAllowed}, time.Since(start))
		return
	}
	// The key is the decoded path, and the upstream URL is derived from that
	// key — never from the request's own spelling. Two URLs that decode to one
	// key must name one upstream object: were the URL taken from
	// r.URL.EscapedPath(), a request for /a%2Fb would fill the key "a/b" from
	// the upstream's /a%2Fb, and the next client asking for /a/b would be
	// served those bytes. Whoever reaches the listener first would decide what
	// every key holds.
	path := strings.TrimPrefix(r.URL.Path, "/")

	// A path with an empty, "." or ".." segment, a control character or a
	// segment longer than the store allows is not a key of this repo. An empty
	// segment is refused before the pass-through branch as well: "//" is not
	// the directory "/" of the upstream, and TrimSuffix only strips one slash.
	// Such a path is refused here rather than sent on: it could name an object
	// outside the upstream's base URL, and nothing could ever be stored under
	// it (spec §4.3).
	// The one trailing slash of a directory listing is not part of the key;
	// what is left of "//" is, which is how an empty segment is caught here
	// too. The repo root ("" after the prefix) is the only empty path.
	if key := strings.TrimSuffix(path, "/"); key != "" || path != "" {
		if err := store.ValidateKey(key); err != nil {
			f.deps.Engine.Record(r, repo.Name,
				cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), time.Since(start))
			return
		}
	}

	// The escaped form of the key: "/" stays a separator, and a space, a '#'
	// or a '?' in a name is escaped so that the upstream is asked for the one
	// object the key names.
	escaped := (&url.URL{Path: path}).EscapedPath()

	q := cache.LookupRequest{
		Repo: repo,
		// Pins and the deny list match the path (spec §8.5).
		Name: path,
		Key:  path,
		Kind: store.KindRaw,
		// The query string is neither part of the key nor forwarded: two
		// requests that differ only by it are the same object here.
		URL: func(up *config.Upstream) string { return up.URL + escaped },
	}
	// A path that ends in "/" is a directory listing and not an object: it is
	// proxied on every request and never cached (spec §8.5).
	if path == "" || strings.HasSuffix(path, "/") {
		f.deps.Engine.ServePassthrough(w, r, q)
		return
	}
	f.deps.Engine.ServeRevalidated(w, r, q)
}
