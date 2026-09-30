// Package rpm is the RPM repository format (rpm spec): a pull-through cache
// of the RHEL family (Rocky Linux, AlmaLinux, CentOS Stream, Fedora, Oracle
// Linux, Red Hat UBI, Amazon Linux 2023, EPEL) and of any repository laid
// out by createrepo_c. repomd.xml is the anchor: it is revalidated, every
// index file it names is served as the immutable object of the checksum
// the served repomd.xml gives, and every package file is verified against
// the checksum of a primary index a served repomd.xml names (§2, §4).
package rpm

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// Format is the RPM repository format (format.Format).
type Format struct {
	deps    format.Deps
	now     func() time.Time
	events  *onceEvents
	gens    *registry
	lookups *lookups
	whole   *fillSet // the zchunk indexes filled whole (fillWhole)
	sums    *sumMemo // held bytes compared with a sha512 or sha1 (holdsSum)
}

// New builds the format. The size of the lookup LRU is rpm.index_cache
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
	size := config.DefaultRPMIndexCache
	if d.Config != nil && d.Config.RPM.IndexCache > 0 {
		size = d.Config.RPM.IndexCache
	}
	l := newLookups(int64(size))
	l.now = now
	return &Format{
		deps: d, now: now, events: newOnceEvents(d.Events, now),
		gens: newRegistry(), lookups: l, whole: newFillSet(maxWholeFills, now), sums: &sumMemo{},
	}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatRPM }

// PackageName is the package a key belongs to, for the index (§6): "" for
// a key that is not a package file.
func (f *Format) PackageName(key string) string {
	l := classify(key)
	if l.class != classPackage {
		return ""
	}
	return f.packageName(l.path)
}

// Guides are the rpm integration guides of §7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one rpm repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}
