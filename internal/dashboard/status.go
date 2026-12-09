// Package dashboard is the read-only face of a running instance (spec
// §11.3): the JSON document of /_status, which `kissmirror admin status`
// prints, and the one server-rendered page at /.
//
// # Nothing here queries the index
//
// The page and the document are anonymous-reachable and refresh every 30
// seconds, so a figure that costs a SQL query would let any client decide how
// much work the database does. Everything expensive — per-repo sizes, the
// hourly series, the ten most downloaded packages — comes from a Snapshot the
// aggregates worker refreshes on its own schedule; what is free comes live
// (the engine's own state, the event ring). A request
// that arrives before the first snapshot renders the live half and says the
// figures are not in yet.
//
// # Every change of state goes elsewhere
//
// Nothing in this package writes anything. Purging, invalidating and cleaning
// up are the admin listener's, on loopback (spec §11.1).
package dashboard

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/buildinfo"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/tunnel"
	"github.com/zone33hq/kissmirror/internal/workers"
)

// StatusVersion is the "v" of the /_status document. It is the promise this
// package makes to whatever reads it — `admin status`, a script, a later
// release's own tooling — and it changes only when a field's meaning does.
const StatusVersion = 1

// IdleAfter is how long a configured repo goes unread before the page folds
// its card (defaults first-run spec §5.2). It is fixed: a setting would be
// one more thing to explain for a page that only tidies itself.
const IdleAfter = 7 * 24 * time.Hour

// HourlyWindow is how many hourly rows the 24-hour figures and the sparklines
// cover (spec §11.3).
const HourlyWindow = 24

// Source is where the figures that cost a query come from: the aggregates
// worker publishes one Snapshot every 30 seconds and this package reads the
// last one published (spec §10, §11.3).
//
// It is workers.Snapshotter under this package's own name. The interface
// belongs to the consumer, but the producer already declares exactly it, and
// two names for one method set would only invite them to drift; the alias
// keeps the dashboard's vocabulary and the workers' single definition. A nil
// Source, and a Snapshot from a worker that has not run a pass yet, are both
// "no figures in yet".
type Source = workers.Snapshotter

// Snapshot and RepoFigures are the workers' types, named here so that the
// rest of this package — and its tests — do not have to spell the producer's
// package on every line. Reading one repo out of a snapshot is the workers'
// FiguresOf, for the same reason the types are theirs: they build the
// snapshot and carry figures over between passes with that function, and two
// copies of "find the repo, or the zero value" would be two answers to one
// question.
type (
	Snapshot    = workers.Snapshot
	RepoFigures = workers.RepoFigures
	HourPoint   = workers.HourPoint
)

// Statuser is the engine as this package reads it: what is downloading and
// how the upstreams are doing (cache.Engine.Status).
type Statuser interface {
	Status() cache.Status
}

// Deps are what the document and the page are built from. Source, Engine,
// Events, Tallies, Guides and IndexReady may all be nil: an instance that is
// still starting renders what it has.
type Deps struct {
	Config *config.Config
	Source Source
	Engine Statuser
	Events *metrics.Events
	// Tallies are the live per-repo counters, the same ones /_metrics reads.
	// The document adds what they hold beyond the snapshot's flushed mark to
	// the stored figures, so that /_status and /_metrics agree at every
	// instant; without them the document lags by up to a flush period.
	Tallies *metrics.Tallies
	Guides  *guides.Registry
	// Catalogue is the embedded catalogue of built-in repos (config.Catalogue)
	// the page lists the unlisted ones from (defaults first-run spec §5.3).
	// Nil: the page has no such section.
	Catalogue []config.CatalogueEntry
	// IndexReady is the live answer (index.Late.Ready), which is exact,
	// where the snapshot's own flag is as of the last pass. The page says
	// "index rebuilding", so it must not be up to thirty seconds late.
	IndexReady func() bool
	// Trusted says which peers may set X-Forwarded-* (`trusted_proxies`).
	// The page renders the guide snippets with the host it yields, exactly
	// as /_guides/ does.
	Trusted guides.Trusted
	// Started is when the process began serving; Now is the clock.
	Started time.Time
	Now     func() time.Time

	// Operator says whether a request carries a signed-in operator (step-3
	// spec §5): the page then renders its signed-in variant. Nil: no admin UI.
	Operator Operator

	// Authz decides which repos a request may see (auth spec §6.5): the
	// document and the page show the repos the viewer can read, and nothing
	// at all to a viewer who can read none. Nil shows everything, as before
	// this step.
	Authz *authz.Service

	// Tunnels are a tunnel repo's figures: the last day's tallies and the
	// tunnels open now (tunnel spec §9.4). Nil when there is no tunnel
	// listener: a tunnel repo then shows its hosts and zeros.
	Tunnels func(repo string) tunnel.Figures
}

// Operator is what the dashboard asks about a request's session; the admin
// UI implements it. The dashboard never sees the session itself.
type Operator interface {
	SignedIn(r *http.Request) bool
}

// Callers is implemented by an Operator whose sessions belong to someone
// (auth spec §7.1): the page then shows what the session's principal can
// read, rather than what the request's own caller can, which for a browser
// is anonymous. It is asked for by type assertion, like FormTokens.
type Callers interface {
	// Caller is the caller of the request's session, false without one.
	Caller(r *http.Request) (authz.Caller, bool)
}

// Navigator is implemented by an Operator that draws the top bar for each
// session (auth spec §7.2: a page the principal cannot use is not linked).
// Without it the signed-in page links every page of OperatorNav.
type Navigator interface {
	// NavLinks is the session's top bar, nil without a session.
	NavLinks(r *http.Request) []NavLink
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// StatusDoc is the /_status document (spec §11.3). Its shape is the contract
// of StatusVersion.
type StatusDoc struct {
	V             int       `json:"v"`
	Version       string    `json:"version"`
	StartedAt     time.Time `json:"started_at"`
	UptimeSeconds float64   `json:"uptime_seconds"`
	// IndexReady is false while the index is being rebuilt: listings are
	// empty and the figures below are the last ones the workers published.
	IndexReady bool `json:"index_ready"`
	// LowDisk says that what is not held is proxied, not cached (spec §10).
	LowDisk           bool       `json:"low_disk"`
	DownloadsInFlight int        `json:"downloads_in_flight"`
	Store             StoreDoc   `json:"store"`
	FiguresAt         *time.Time `json:"figures_at"` // null before the first snapshot
	Repos             []RepoDoc  `json:"repos"`
	Events            []EventDoc `json:"events"`
	// TokensExpiring lists the live tokens that expire within 14 days, for
	// monitoring (auth spec §4.3); only an admin's document carries it,
	// since token ids and owners are not for anonymous eyes. Added in the
	// auth step under the same version: a field added, none renamed.
	TokensExpiring []TokenDoc `json:"tokens_expiring,omitempty"`
	// LastUseKnown says that the repos' last uses can be believed: the
	// snapshot was built from a complete index and the index is still
	// complete. The page reads it rather than deciding again, so that its
	// "never" and this document's idle and last_used cannot disagree. Not in
	// the JSON: null last uses with idle false already say it there.
	LastUseKnown bool `json:"-"`
}

// StoreDoc is the header's store line: size against max_size, free disk.
//
// Bytes counts every blob of the shared tree once; each repo's bytes count it
// once per reference (OCI spec §6.1), so the repos add up to more than the
// store by BlobSavedBytes. The four blob figures were added in step 2 under
// the same version: fields added, none renamed.
type StoreDoc struct {
	Bytes          int64  `json:"bytes"`
	MaxBytes       int64  `json:"max_bytes"` // 0 means no limit
	DiskFreeBytes  uint64 `json:"disk_free_bytes"`
	DiskTotalBytes uint64 `json:"disk_total_bytes"`
	// Blobs and BlobBytes are the shared tree's blobs and their bytes counted
	// once, BlobReferences how many (repo, upstream) references they have,
	// and BlobSavedBytes what dedup saves: the sum over blobs of
	// (references - 1) * size (OCI spec §9).
	Blobs          int64 `json:"blobs"`
	BlobBytes      int64 `json:"blob_bytes"`
	BlobReferences int64 `json:"blob_references"`
	BlobSavedBytes int64 `json:"blob_saved_bytes"`
	// HostedBytes is the part of Bytes published to the hosted repos the
	// viewer reads, HostedRepos how many of them there are: originals on
	// local disk that nothing else holds a copy of, until an S3 store
	// replicates them (hosted spec §10, the backups). Added in Plan P under
	// the same version.
	HostedBytes int64 `json:"hosted_bytes"`
	HostedRepos int   `json:"hosted_repos"`
}

// RepoDoc is one repo of the document.
type RepoDoc struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	// Type is "hosted" for a hosted repo and "proxy" for every other
	// (hosted spec §4); HostedBytes is what was published to it, which a
	// repo that has left the configuration may still hold. Both added in
	// Plan P under the same version.
	Type        string `json:"type"`
	HostedBytes int64  `json:"hosted_bytes,omitempty"`
	// Configured is false for a repo whose objects are still in the store
	// although it has left the configuration: its files take room, and an
	// operator has to be able to see that before wondering where the disk
	// went (spec §11.2's purge of an unconfigured repo).
	Configured        bool          `json:"configured"`
	DownloadsInFlight int           `json:"downloads_in_flight"`
	Upstreams         []UpstreamDoc `json:"upstreams"`
	Bytes             int64         `json:"bytes"`
	Objects           int64         `json:"objects"`
	Packages          int64         `json:"packages"`
	Day               CountersDoc   `json:"day"`
	Total             CountersDoc   `json:"total"`
	TopPackages       []PackageDoc  `json:"top_packages"`
	Hourly            []HourDoc     `json:"hourly"`
	// Platforms is the platforms of the image manifests the repo holds, with
	// how many carry each (OCI spec §8). It is absent from a repo that holds
	// none, which is every repo of another format.
	Platforms map[string]int64 `json:"platforms,omitempty"`
	// LastUsed is the latest read of any of the repo's objects, null when it
	// holds none, the figures are not in, or they cannot be believed (the
	// document's LastUseKnown is false: the page then says "unknown"). Idle
	// says that the page folds the repo's card: nobody has read from it for
	// IdleAfter (defaults first-run spec §5.2). Both were added in the
	// defaults step under the same version: fields added, none renamed.
	LastUsed *time.Time `json:"last_used"`
	Idle     bool       `json:"idle"`
	// Tunnel is the figures of a tunnel repo (Type "tunnel") and absent from
	// every other (tunnel spec §9.4); added under the same version.
	Tunnel *TunnelDoc `json:"tunnel,omitempty"`
	// Public marks the card of a repo the viewer cannot read, shown under
	// `dashboard: public`: figures only (public dashboard spec §5). Never in
	// the JSON: /_status is never public.
	Public bool `json:"-"`
}

// TypeTunnel is RepoDoc.Type of a tunnel repo.
const TypeTunnel = "tunnel"

// TunnelDoc is what a tunnel repo reports: its allowlist, the tunnels open
// now, and the last 24 hours' tunnels, refusals and bytes each way.
type TunnelDoc struct {
	Hosts       []string `json:"hosts"`
	Open        int      `json:"open"`
	Opened24h   int      `json:"opened_24h"`
	Refused24h  int      `json:"refused_24h"`
	BytesIn24h  int64    `json:"bytes_in_24h"`
	BytesOut24h int64    `json:"bytes_out_24h"`
}

// UpstreamDoc is one upstream's state. LastError carries the message the
// upstream client kept, which never holds a credential or a query string
// (spec §11.5).
type UpstreamDoc struct {
	Name        string     `json:"name"`
	BreakerOpen bool       `json:"breaker_open"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	// The pull budget the upstream last announced (Docker Hub's
	// ratelimit-limit and ratelimit-remaining, OCI spec §7.3) and when it
	// was seen. All three are absent while the upstream has sent none.
	// What remains is a pointer so that a spent budget reads 0 rather than
	// vanishing with the zero value: it is the figure an operator looks for.
	RateLimitLimit     int64      `json:"ratelimit_limit,omitempty"`
	RateLimitRemaining *int64     `json:"ratelimit_remaining,omitempty"`
	RateLimitAt        *time.Time `json:"ratelimit_at,omitempty"`
}

// CountersDoc is one period's counters, with the two figures §11.3 asks for
// that are not stored: the hit ratio and the bytes saved.
type CountersDoc struct {
	ClientRequests    int64 `json:"client_requests"`
	Hits              int64 `json:"hits"`
	Misses            int64 `json:"misses"`
	Stale             int64 `json:"stale"`
	NotFound          int64 `json:"not_found"`
	Passthrough       int64 `json:"passthrough"`
	Denied            int64 `json:"denied"`
	Errors            int64 `json:"errors"`
	UpstreamRequests  int64 `json:"upstream_requests"`
	UpstreamErrors    int64 `json:"upstream_errors"`
	BytesFromCache    int64 `json:"bytes_from_cache"`
	BytesFromUpstream int64 `json:"bytes_from_upstream"`
	BytesFetched      int64 `json:"bytes_fetched"`
	// HitRatio is hits over the requests that could have been hits — hits,
	// misses and stale. A 404 or a denied name is not a cache failure, so it
	// does not count against the ratio. -1 means "nothing to divide".
	HitRatio float64 `json:"hit_ratio"`
	// BytesSaved is what was served from the cache instead of being fetched
	// again: the bytes that never crossed the egress link.
	BytesSaved int64 `json:"bytes_saved"`
}

// PackageDoc is one of the ten most downloaded packages.
type PackageDoc struct {
	Name string `json:"name"`
	Hits int64  `json:"hits"`
}

// HourDoc is one point of the 24-hour history.
type HourDoc struct {
	Hour           int64   `json:"hour"` // the Unix hour
	ClientRequests int64   `json:"client_requests"`
	Hits           int64   `json:"hits"`
	HitRatio       float64 `json:"hit_ratio"`
}

// EventDoc is one line of the event ring (spec §11.3).
type EventDoc struct {
	Time     time.Time `json:"time"`
	Level    string    `json:"level"`
	Repo     string    `json:"repo,omitempty"`
	Upstream string    `json:"upstream,omitempty"`
	Message  string    `json:"message"`
	// AdminOnly is the event's metrics.Event.AdminOnly: Filter keeps it
	// for an admin alone. Not in the JSON: a document that carries it is
	// an admin's already.
	AdminOnly bool `json:"-"`
}

// TokenDoc is one token of TokensExpiring: its public id, its owner and
// when it expires.
type TokenDoc struct {
	ID        string    `json:"id"`
	Owner     string    `json:"owner"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Build assembles the document. It never fails: a missing piece is a zero
// field, because an operator looking at a half-started instance needs the
// half that works, not an error page.
func Build(d Deps) StatusDoc {
	now := d.now()
	var snap *Snapshot
	if d.Source != nil {
		snap = d.Source.Snapshot()
	}

	doc := StatusDoc{
		V: StatusVersion, Version: buildinfo.Version,
		StartedAt: d.Started.UTC(), IndexReady: d.IndexReady == nil || d.IndexReady(),
	}
	if !d.Started.IsZero() {
		doc.UptimeSeconds = now.Sub(d.Started).Seconds()
	}
	if snap != nil {
		at := snap.At.UTC()
		doc.FiguresAt = &at
		doc.Store.Bytes = snap.Bytes
		doc.Store.MaxBytes = snap.MaxBytes
		doc.Store.DiskFreeBytes, doc.Store.DiskTotalBytes = snap.Disk.FreeBytes, snap.Disk.TotalBytes
		doc.Store.Blobs, doc.Store.BlobBytes = snap.Blobs.Blobs, snap.Blobs.Bytes
		doc.Store.BlobReferences, doc.Store.BlobSavedBytes = snap.Blobs.References, snap.Blobs.SavedBytes
		if d.IndexReady == nil {
			doc.IndexReady = snap.IndexReady
		}
	}
	if doc.Store.MaxBytes == 0 && d.Config != nil {
		// Before the first pass the limit still comes from the
		// configuration: it is the one header figure that needs no query.
		doc.Store.MaxBytes = int64(d.Config.Cleanup.MaxSize)
	}

	var status cache.Status
	if d.Engine != nil {
		status = d.Engine.Status()
	}
	doc.LowDisk = status.LowDisk
	byRepo := make(map[string]cache.RepoStatus, len(status.Repos))
	for _, r := range status.Repos {
		byRepo[r.Name] = r
		doc.DownloadsInFlight += r.DownloadsInFlight
	}

	// The configuration is the list of repos, so that a repo that has never
	// held an object still appears — with zeroes, which is the answer to
	// "why is nothing being cached?". A repo that has left the configuration
	// but still holds objects follows, so that the room it takes is visible.
	var live map[string]metrics.Counts
	if d.Tallies != nil {
		live = d.Tallies.Snapshot()
	}
	seen := map[string]bool{}
	// The last uses are known when the snapshot was built from a complete
	// index and the index is still complete: before the first pass, or while
	// a rebuild runs, a repo's last use reads as zero, and folding on that
	// would hide every card at once.
	doc.LastUseKnown = doc.IndexReady && snap != nil && snap.IndexReady
	for _, repo := range reposOf(d, status, snap) {
		seen[repo.Name] = true
		if repo.Tunnel {
			doc.Repos = append(doc.Repos, tunnelDoc(d, repo))
			continue
		}
		rf := workers.FiguresOf(snap, repo.Name)
		rd := repoDoc(repo, rf, byRepo[repo.Name], sinceFlush(live, snap, repo.Name), doc.LastUseKnown)
		rd.Idle = doc.LastUseKnown && idle(rf.LastUsed, d.Started, now)
		doc.Repos = append(doc.Repos, rd)
	}
	// A repo that has left the configuration is never idle: its objects take
	// room nobody asked for, which is an alert, not a card to tuck away.
	if snap != nil {
		for _, rf := range snap.Repos {
			if seen[rf.Repo] {
				continue
			}
			doc.Repos = append(doc.Repos, repoDoc(repoSummary{Name: rf.Repo}, rf, cache.RepoStatus{}, sinceFlush(live, snap, rf.Repo), doc.LastUseKnown))
		}
	}

	countHosted(&doc)

	if d.Events != nil {
		for _, e := range d.Events.Recent() {
			doc.Events = append(doc.Events, EventDoc{
				Time: e.Time.UTC(), Level: e.Level, Repo: e.Repo, Upstream: e.Upstream, Message: e.Message,
				AdminOnly: e.AdminOnly,
			})
		}
	}
	return doc
}

// idle is the rule of defaults first-run spec §5.2: a repo is idle when its
// last use is more than IdleAfter ago, and a repo that holds nothing counts
// from the start of the process, so that a fresh install folds nothing for
// its first week.
// An unknown start (a test, a half-built Deps) folds nothing either.
func idle(lastUsed, started, now time.Time) bool {
	if lastUsed.IsZero() {
		return !started.IsZero() && now.Sub(started) > IdleAfter
	}
	return now.Sub(lastUsed) > IdleAfter
}

// repoSummary is what the document iterates over: the configured repos, or
// the engine's or the snapshot's list when there is no configuration (a
// test, or an instance whose configuration named none).
type repoSummary struct {
	Name, Format string
	Configured   bool
	Hosted       bool
	// TunnelHosts is a tunnel repo's allowlist as written (spec §4.1); Tunnel
	// says the repo is one, since an empty list is not a proxy repo.
	Tunnel      bool
	TunnelHosts []string
}

func reposOf(d Deps, status cache.Status, snap *Snapshot) []repoSummary {
	if d.Config != nil {
		out := make([]repoSummary, 0, len(d.Config.Repos))
		for _, r := range d.Config.Repos {
			rs := repoSummary{Name: r.Name, Format: r.Format, Configured: true, Hosted: r.Hosted(), Tunnel: r.Tunnel()}
			for _, h := range r.TunnelHosts() {
				rs.TunnelHosts = append(rs.TunnelHosts, h.String())
			}
			out = append(out, rs)
		}
		return out
	}
	out := make([]repoSummary, 0, len(status.Repos))
	for _, r := range status.Repos {
		out = append(out, repoSummary{Name: r.Name, Format: r.Format, Configured: true})
	}
	return out
}

// sinceFlush is what a repo has counted since the last statistics flush: the
// live tallies minus the mark the snapshot was built against.
//
// The mark is the flush, not the snapshot: the stored rows are behind the
// tallies by however long ago the last flush was, and subtracting a mark
// taken at the aggregates pass would leave that period missing — the bug this
// replaces. The aggregates pass reads the rows and the mark under one lock,
// so the two always describe the same moment.
//
// Clamped at zero: a flush can land between the tallies and the snapshot
// pointer being read here, and a negative figure on a dashboard is worse than
// a figure that is a second stale.
func sinceFlush(live map[string]metrics.Counts, snap *Snapshot, repo string) index.Counters {
	if live == nil {
		return index.Counters{}
	}
	c := index.Counters(live[repo])
	if snap != nil {
		c.Sub(index.Counters(snap.Flushed[repo]))
	}
	c.ClampZero()
	return c
}

// repoDoc assembles one repo from its four sources: the configuration (name
// and format), the snapshot (everything that costs a query), the engine (what
// is happening right now) and the traffic counted since the last flush, which
// is added to the periods the flush has not reached yet. lastUseKnown is the
// document's LastUseKnown: without it the last use is left null.
func repoDoc(repo repoSummary, rf RepoFigures, st cache.RepoStatus, since index.Counters, lastUseKnown bool) RepoDoc {
	day, total := rf.Window, rf.Totals
	day.Add(since)
	total.Add(since)
	rd := RepoDoc{
		Name: repo.Name, Format: repo.Format, Configured: repo.Configured, Type: config.TypeProxy,
		Bytes: rf.Bytes, Objects: rf.Objects, Packages: rf.Packages, HostedBytes: rf.HostedBytes,
		Day:   counters(day),
		Total: counters(total),
		// The snapshot's map is shared by every reader and never written
		// after it is published, so the document may hold it as it is.
		Platforms: rf.Platforms,
	}
	if repo.Hosted {
		rd.Type = config.TypeHosted
	}
	// A last use that cannot be believed (the index is rebuilding, or the
	// snapshot was built from an incomplete one) is null, so that the
	// document says what the page's "unknown" says rather than a value the
	// page declines to show.
	if lastUseKnown && !rf.LastUsed.IsZero() {
		at := rf.LastUsed.UTC()
		rd.LastUsed = &at
	}
	if st.Name != "" {
		rd.DownloadsInFlight = st.DownloadsInFlight
		if rd.Format == "" {
			rd.Format = st.Format
		}
		for _, up := range st.Upstreams {
			ud := UpstreamDoc{Name: up.Name, BreakerOpen: up.BreakerOpen, LastError: up.LastError}
			if !up.LastErrorAt.IsZero() {
				at := up.LastErrorAt.UTC()
				ud.LastErrorAt = &at
			}
			if up.RateLimit != 0 {
				remaining, at := up.RateRemaining, up.RateLimitAt.UTC()
				ud.RateLimitLimit, ud.RateLimitRemaining, ud.RateLimitAt = up.RateLimit, &remaining, &at
			}
			rd.Upstreams = append(rd.Upstreams, ud)
		}
	}
	for _, p := range rf.Top {
		rd.TopPackages = append(rd.TopPackages, PackageDoc{Name: p.Name, Hits: p.Hits})
	}
	for i, h := range rf.Hourly {
		c := h.Counters
		if i == len(rf.Hourly)-1 {
			// The last point is the hour in progress, which is where the
			// traffic since the flush belongs. The snapshot's own slice is
			// never touched: it is shared by every reader.
			//
			// "The last point" is the last hour the aggregates pass saw, so
			// for up to one pass period after an hour rolls over the new
			// hour's traffic is drawn on the previous hour's point. Bounded by
			// thirty seconds and invisible on a 24-point sparkline; the
			// periods above (the day and the all-time row) are exact either
			// way, because the delta is added to their totals.
			c.Add(since)
		}
		rd.Hourly = append(rd.Hourly, HourDoc{
			Hour: h.Hour, ClientRequests: c.ClientRequests, Hits: c.Hits, HitRatio: ratio(c),
		})
	}
	return rd
}

// tunnelDoc is a tunnel repo's entry (tunnel spec §9.4): its hosts and the
// tunnel figures, and nothing of a store, an upstream or the engine's request
// tallies, which the stub format's 404s would otherwise feed. It is never
// idle: it holds no object whose last use could age.
func tunnelDoc(d Deps, repo repoSummary) RepoDoc {
	td := &TunnelDoc{Hosts: repo.TunnelHosts}
	if d.Tunnels != nil {
		f := d.Tunnels(repo.Name)
		td.Open, td.Opened24h, td.Refused24h, td.BytesIn24h, td.BytesOut24h = f.Open, f.Opened, f.Refused, f.In, f.Out
	}
	return RepoDoc{Name: repo.Name, Format: repo.Format, Type: TypeTunnel, Configured: true, Tunnel: td}
}

// counters projects one period onto the document.
//
// The figures are the stored rows plus the traffic since the last flush (see
// sinceFlush), so that /_status and /_metrics agree at every instant for this
// process: both are the live tallies. figures_at is still in the document,
// because the figures that cannot be counted live — the store's size, the
// object counts, the top packages — are as of that pass.
//
// One thing to know when the two are compared after a restart: the all-time
// row here is the history in the index plus this process, while /_metrics is
// this process alone. A comparison must either be of deltas over a period, or
// run in a fresh data directory.
func counters(c index.Counters) CountersDoc {
	return CountersDoc{
		ClientRequests: c.ClientRequests, Hits: c.Hits, Misses: c.Misses, Stale: c.Stale,
		NotFound: c.NotFound, Passthrough: c.Passthrough, Denied: c.Denied, Errors: c.Errors,
		UpstreamRequests: c.UpstreamRequests, UpstreamErrors: c.UpstreamErrors,
		BytesFromCache: c.BytesFromCache, BytesFromUpstream: c.BytesFromUpstream, BytesFetched: c.BytesFetched,
		HitRatio: ratio(c), BytesSaved: c.BytesFromCache,
	}
}

// ratio is hits over what could have been a hit. -1 says there is nothing to
// divide, which a renderer shows as "—" rather than as 0 %.
func ratio(c index.Counters) float64 {
	n := c.Hits + c.Misses + c.Stale
	if n == 0 {
		return -1
	}
	return float64(c.Hits) / float64(n)
}

// StatusHandler serves GET /_status. It is never cached: a cached status is
// a lie by one polling interval, like /_health.
func StatusHandler(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowGetHead(w, r) {
			return
		}
		doc, p, ok := docFor(d, r, ViewStandard)
		if !ok {
			refuse(w, p)
			return
		}
		// Marshalled into memory first: a failure halfway would otherwise
		// leave half a document under a 200.
		b, err := json.Marshal(doc)
		if err != nil {
			http.Error(w, "the status could not be rendered", http.StatusInternalServerError)
			return
		}
		b = append(b, '\n')
		h := w.Header()
		h.Set("Content-Type", "application/json; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Write(b)
	})
}

// allowGetHead answers 405 to anything but a GET or a HEAD: the dashboard is
// strictly read-only (spec §11.3).
func allowGetHead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

// countHosted sums the hosted bytes and counts the hosted repos of the
// document's repos: what the "not replicated" line says. Filter calls it
// again on the repos a viewer reads.
func countHosted(doc *StatusDoc) {
	doc.Store.HostedBytes, doc.Store.HostedRepos = 0, 0
	for _, rd := range doc.Repos {
		doc.Store.HostedBytes += rd.HostedBytes
		if rd.Type == config.TypeHosted {
			doc.Store.HostedRepos++
		}
	}
}
