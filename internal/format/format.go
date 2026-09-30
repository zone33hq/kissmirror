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

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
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
	// Hosted is the engine side of hosted repos (hosted spec §6, Plan P
	// ruling R15): uploads, deletes, tombstones and listings. nil where
	// nothing is served (client-config); a hosted repo then answers 503.
	Hosted Hosted
	// Registry is the process's metrics registry, for the families a format
	// publishes of its own (kissmirror_hf_refused_total, AI spec §8.2); nil
	// where nothing is published (client-config), and a format then keeps
	// its counters to itself.
	Registry *metrics.Registry
}

// Hosted is what a format asks of the hosted package: *hosted.Service. The
// format decides what a request means (a key, a package, its own checks in
// Upload.Check); the hosted package stores, audits and deletes.
type Hosted interface {
	Publish(ctx context.Context, u hosted.Upload) (*store.Meta, error)
	Delete(ctx context.Context, c authz.Caller, repo *config.Repo, key, reason string) error
	Tombstoned(ctx context.Context, repo, key string) (bool, error)
	List(repo, afterKey string, limit int) ([]index.Row, error)
	// Rows are the index rows of one package's files, what a hosted pypi
	// page or npm packument is rendered from, and Generation the change
	// counter of a package ("" for the repo's root listing) that such a
	// page is cached under, read before the rows (Plan Q rulings Q12, Q20,
	// Q21, Plan R ruling R5). Record is
	// the sidecar of one hosted file, for the one request that needs it (a
	// wheel's core metadata, Q11).
	Rows(ctx context.Context, repo, project string) ([]index.Row, error)
	Record(ctx context.Context, repo, key string) (*store.Meta, error)
	Generation(repo, project string) uint64
	// RefuseUpload audits and counts an upload refused before it had a key
	// (Plan Q ruling Q8): a malformed form, a file name of no distribution.
	RefuseUpload(ctx context.Context, c authz.Caller, repo, name, reason string)
	// RefuseRequest audits any other request refused before the hosted
	// package was asked for the change: npm's tag names, metadata PUTs and
	// _revs (Plan R).
	RefuseRequest(ctx context.Context, c authz.Caller, repo, action, key, reason string)
	// FailedUpload counts an upload whose body failed before it had a key
	// (Plan Q final review M2), unaudited, as Publish counts one whose body
	// failed after.
	FailedUpload(repo string)
	// IndexReady says whether the hosted rows and tombstones of the index
	// describe the store: not while it is built, nor while its hosted part
	// is stale after a failed write (Plan Q final review I2). A page or a
	// listing cached from the index is not served otherwise: 503.
	IndexReady() bool

	// What hosted npm asks besides (Plan R). Pointers are a package's
	// dist-tags from the index, read after the package's Generation as its
	// Rows are; SetPointer and DeletePointer are `npm dist-tag add` and
	// `rm`, under the package lock, audited tag.set and tag.delete, fail
	// closed (ruling R9). SetState deprecates a version, or clears its
	// deprecation with state "" (ruling R10); DeleteUnit unpublishes one
	// version, <package>@<version>, and DeletePackage a whole package, each
	// moving the package's dist-tags first (ruling R11). Allowed and
	// RequireLevel check a level beyond the request's method's, npm's
	// unpublish PUT needing delete (ruling R12). SetLatestOf registers the
	// format's pick of latest among a package's versions, which the hosted
	// package, knowing no version order, asks when latest's version goes
	// (ruling R9).
	Pointers(ctx context.Context, repo, pkg string) ([]index.Pointer, error)
	SetPointer(ctx context.Context, c authz.Caller, repo *config.Repo, pkg, name, target string) error
	DeletePointer(ctx context.Context, c authz.Caller, repo *config.Repo, pkg, name string) error
	SetState(ctx context.Context, c authz.Caller, repo *config.Repo, unit, state, reason string) error
	DeleteUnit(ctx context.Context, c authz.Caller, repo *config.Repo, unit string) (int, error)
	DeletePackage(ctx context.Context, c authz.Caller, repo *config.Repo, pkg string) (int, error)
	Allowed(c authz.Caller, repo string, lvl auth.Level) bool
	RequireLevel(ctx context.Context, c authz.Caller, repo *config.Repo, lvl auth.Level, action, key string) error
	SetLatestOf(format string, fn hosted.LatestOf)
	// BareRows is Rows without the summaries (Plan R ruling R34): what
	// npm's _rev and deprecations are compared with.
	BareRows(ctx context.Context, repo, project string) ([]index.Row, error)
	// FoldedVersion says whether an npm tarball key is another stored or
	// deleted version's only under ASCII case folding (Plan R final review
	// M4): no version, whatever a case-insensitive filesystem finds there.
	FoldedVersion(ctx context.Context, repo *config.Repo, key string) (bool, error)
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

// The hosted service is what formats are given.
var _ Hosted = (*hosted.Service)(nil)
