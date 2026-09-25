// Package format is what a repository format looks like to the server: an
// HTTP handler per repo, the package name of a key for the index, and the
// integration guides of spec §11.7. Formats never see the filesystem
// (spec §12): they talk to the cache engine only.
package format

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Lister is what a format reads from the index: the listing of a repo, and
// whether the index is there to be read. Serving a page or a file never uses
// it (spec §2).
type Lister interface {
	Names(repo string) ([]string, error)
	Ready() bool
}

// Deps is what every format is built with.
type Deps struct {
	Engine *cache.Engine
	Index  Lister // may be nil while serve has no index
	Logger *slog.Logger
	Events *metrics.Events
	Now    func() time.Time
	// Trusted says whose X-Forwarded-Proto and X-Forwarded-Host are believed
	// when a format writes an absolute URL for the client, as npm's tarball
	// URLs are (npm spec §4.3): config.Config.TrustsProxy, the rule of the
	// guides (spec §11.5). nil trusts nobody.
	Trusted guides.Trusted
	// Config is the resolved configuration, for the format-wide settings
	// a format reads at start (apt.index_cache); nil in client-config.
	Config *config.Config
}

// Format is one repository format.
type Format interface {
	// Name is the format's name in the configuration: "pypi", "raw".
	Name() string
	// Handler serves the repo under /<repo>/: the request's path has the
	// repo prefix stripped (http.StripPrefix), so it starts with "/".
	Handler(repo *config.Repo) http.Handler
	// PackageName is the package a key belongs to, for the index; "" when
	// the format has no notion of package (raw).
	PackageName(key string) string
	// Guides are the format's integration guides.
	Guides() []guides.Template
}

// prefixKey carries the path prefix a router replaced before a format saw
// the request.
type prefixKey struct{}

// WithPrefix returns r carrying prefix: what the client's path had where the
// format's path now begins. The oci router sets "/v2/<repo>" for a request
// that named its repo (OCI spec §4.1, rule 1), whose format sees "/v2"
// there. A format that writes a URL for the client to follow, such as the
// Link of a tags/list page, puts the prefix back, so that the client stays
// on the route it chose.
func WithPrefix(r *http.Request, prefix string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), prefixKey{}, prefix))
}

// Prefix returns what WithPrefix set, or def when nothing did.
func Prefix(r *http.Request, def string) string {
	if p, ok := r.Context().Value(prefixKey{}).(string); ok {
		return p
	}
	return def
}
