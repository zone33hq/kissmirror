// Package tunnel is the format of a tunnel repo (tunnel spec §4): a repo
// that serves no objects, only the allowlist the tunnel listener opens
// CONNECTs to. It exists so that server.New keeps its rule that every repo
// has a format, and so that the tunnel guides sit under guides/ like every
// other format's (ruling V3). The listener itself is internal/tunnel.
package tunnel

import (
	"net/http"
	"time"

	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// Format is the tunnel format (format.Format).
type Format struct {
	deps format.Deps
}

// New builds the tunnel format.
func New(deps format.Deps) format.Format {
	return &Format{deps: deps}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatTunnel }

// PackageName is empty: a tunnel repo stores nothing to index.
func (f *Format) PackageName(string) string { return "" }

// Guides are none yet: the proxy settings of each client ship with the
// matrix rows that run them (tunnel spec §10), in a later plan.
func (f *Format) Guides() []guides.Template { return nil }

// Handler answers every path of a tunnel repo on the main listener 404 with
// where the repo is used instead (spec §5.1: the main listener never opens
// tunnels), so that a client pointed at /<repo>/ as if it were a mirror is
// told what to change rather than left with a bare not-found.
func (f *Format) Handler(repo *config.Repo) http.Handler {
	msg := repo.Name + " is a tunnel repo: it has no path here; point the client's HTTPS proxy at the tunnel listener"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		http.Error(w, msg, http.StatusNotFound)
		// The request line every repo path gets (spec §11.5); a request
		// with no object has no result, like a refused method.
		if f.deps.Engine != nil {
			f.deps.Engine.Record(r, repo.Name, cache.Outcome{Status: http.StatusNotFound}, time.Since(start))
		}
	})
}
