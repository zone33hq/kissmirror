// Package apk is the apk repository format (apk spec): a pull-through cache
// of Alpine Linux and Wolfi, and of any repository laid out like them.
// APKINDEX.tar.gz is the anchor: it is revalidated, and each generation the
// mirror serves becomes a table that package files are verified through. An
// index gives no hash of a whole package file, only the SHA-1 of its control
// part, so a package file is checked by a streaming verifier the format
// hands the fill (§4.5, §6), not by a hash.
package apk

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// Format is the apk repository format (format.Format).
type Format struct {
	deps    format.Deps
	now     func() time.Time
	events  *onceEvents
	gens    *registry
	lookups *lookups
}

// New builds the format. The size of the lookup LRU is apk.index_cache
// (§5.2), or its default when the format is built without a configuration
// (client-config).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	size := config.DefaultAPKIndexCache
	if d.Config != nil && d.Config.APK.IndexCache > 0 {
		size = d.Config.APK.IndexCache
	}
	return &Format{
		deps: d, now: now, events: newOnceEvents(d.Events, now),
		gens: newRegistry(), lookups: newLookups(int64(size)),
	}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatAPK }

// PackageName is the package a key belongs to, for the index (§6).
func (f *Format) PackageName(key string) string {
	l := classify(key)
	if l.class != classPackage {
		return ""
	}
	return f.packageName(l)
}

// Guides are the apk integration guides of §7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one apk repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}
