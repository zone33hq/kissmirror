package adminui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// blobsPage is the shared blob tree (OCI spec §9), paged by digest with the
// API's after cursor, the dedup figures on top (§5).
type blobsPage struct {
	Dedup  string
	Source string
	Rows   []blobRow
	Limit  int
	Walk   bool
	After  string
	// Next is the next page's address, "" on the last page; First is the
	// first page's, "" on the first.
	Next, First string
	Problem     string
}

type blobRow struct {
	Hex, Size, References, LastAccess string
}

// blobs is GET /_admin/blobs.
func (u *UI) blobs(w http.ResponseWriter, r *http.Request, v *visit) {
	q := r.URL.Query()
	p := blobsPage{After: q.Get("after"), Walk: walkAsked(q.Get("walk"))}
	if s := u.status(v).Store; s.Blobs > 0 {
		// The dashboard's own sentence, from the same document.
		p.Dedup = fmt.Sprintf("%s blobs, %s, referenced %s times, %s saved",
			dashboard.Count(s.Blobs), dashboard.HumanBytes(s.BlobBytes), dashboard.Count(s.BlobReferences), dashboard.HumanBytes(s.BlobSavedBytes))
	}
	pv := view{Title: "Blobs", Nav: "blobs", who: v}
	if p.Limit, p.Problem = limitOf(q.Get("limit")); p.Problem != "" {
		pv.Page = p
		u.render(w, http.StatusBadRequest, "blobs", pv)
		return
	}
	res, err := u.svc(v).Blobs(r.Context(), p.After, p.Limit, p.Walk)
	if err != nil {
		u.serviceFailed(w, v, err, withWalk(r), pathBlobs)
		return
	}
	p.Source = res.Source
	for _, b := range res.Blobs {
		row := blobRow{Hex: b.Hex, Size: dashboard.HumanBytes(b.Size), References: dashboard.Count(b.References), LastAccess: "unknown"}
		if b.LastAccess != nil {
			row.LastAccess = b.LastAccess.UTC().Format(time.RFC3339)
		}
		p.Rows = append(p.Rows, row)
	}
	page := func(after string) string {
		q := url.Values{"limit": {strconv.Itoa(p.Limit)}}
		if after != "" {
			q.Set("after", after)
		}
		if p.Walk {
			q.Set("walk", "1")
		}
		return pathBlobs + "?" + q.Encode()
	}
	// A page shorter than its limit is the last one (the API's contract).
	if n := len(res.Blobs); n > 0 && n >= p.Limit {
		p.Next = page(res.Blobs[n-1].Hex)
	}
	if p.After != "" {
		p.First = page("")
	}
	pv.Page = p
	u.render(w, http.StatusOK, "blobs", pv)
}

// eventsPage is the event ring, newest first, and every upstream's health
// (§5): what the dashboard shows as badges, spelled out.
type eventsPage struct {
	Events []eventRow
	Repos  []healthRepo
}

type eventRow struct {
	When, Level, Where, Message string
	Warn                        bool
}

type healthRepo struct {
	Name, Format string
	Upstreams    []healthUpstream
}

type healthUpstream struct {
	Name, State, LastError, LastErrorAt, Budget string
	Bad                                         bool
}

// events is GET /_admin/events. It reads the dashboard's document, so it
// costs no query and says what / and /_status say: the repos the visit can
// read, and the events about them or about no repo (auth spec §6.5's rule
// for /_status), filtered by status.
func (u *UI) events(w http.ResponseWriter, r *http.Request, v *visit) {
	doc := u.status(v)
	var p eventsPage
	// The ring is at most 50 events and Recent returns them newest first
	// (step-1 §11.3): the page keeps that order.
	for _, e := range doc.Events {
		where := e.Repo
		if e.Upstream != "" {
			where = strings.TrimPrefix(where+"/"+e.Upstream, "/")
		}
		p.Events = append(p.Events, eventRow{
			When: e.Time.UTC().Format(time.RFC3339), Level: e.Level, Where: where, Message: e.Message,
			Warn: e.Level == "warn" || e.Level == "error",
		})
	}
	for _, rd := range doc.Repos {
		hr := healthRepo{Name: rd.Name, Format: rd.Format}
		for _, up := range rd.Upstreams {
			hu := healthUpstream{Name: up.Name, State: "up", LastError: up.LastError}
			if up.BreakerOpen {
				hu.State, hu.Bad = "breaker open", true
			}
			if up.LastErrorAt != nil {
				hu.LastErrorAt = up.LastErrorAt.UTC().Format(time.RFC3339)
			}
			if up.RateLimitLimit != 0 && up.RateLimitRemaining != nil && up.RateLimitAt != nil {
				hu.Budget = fmt.Sprintf("pull budget %s of %s, seen %s",
					dashboard.Count(*up.RateLimitRemaining), dashboard.Count(up.RateLimitLimit), up.RateLimitAt.UTC().Format(time.RFC3339))
			}
			hr.Upstreams = append(hr.Upstreams, hu)
		}
		p.Repos = append(p.Repos, hr)
	}
	u.render(w, http.StatusOK, "events", view{Title: "Events", Nav: "events", who: v, Page: p})
}

// cleanupPage is the rules in force and the last report of a run from this
// page (§5).
type cleanupPage struct {
	Rules []entry
	Repos []entry
	Last  *cleanupRun
}

// cleanupRun is a report as the page shows it: a definition list, flattened
// from the workers' JSON so that a figure they add later shows up without a
// change here.
type cleanupRun struct {
	At        string
	Entries   []entry
	Truncated bool
}

type entry struct{ Name, Value string }

// maxReportEntries bounds the report's list; today's report has a dozen.
const maxReportEntries = 200

// cleanupReason is the reason a pass run from here reports: the API's,
// because it is the same operation (§7).
const cleanupReason = "admin"

// cleanup is GET /_admin/cleanup (the rules and the last report) and POST
// (run a pass now, then show its report). The service refuses while the
// index rebuilds and runs one pass at a time, as the API does.
func (u *UI) cleanup(w http.ResponseWriter, r *http.Request, v *visit) {
	if r.Method == http.MethodPost {
		res, err := u.svc(v).Cleanup(r.Context(), cleanupReason)
		if err != nil {
			u.log.Warn("a cleanup run from the admin UI failed", "client", u.clientAddr(r), "err", err)
			u.serviceFailed(w, v, err, "", pathCleanup)
			return
		}
		run := &cleanupRun{At: u.now().UTC().Format(time.RFC3339)}
		run.Entries, run.Truncated = reportEntries(res.Cleanup)
		u.mu.Lock()
		u.lastCleanup = run
		u.mu.Unlock()
		u.log.Info("a cleanup was run from the admin UI", "client", u.clientAddr(r))
	}
	p := cleanupPage{}
	u.mu.Lock()
	p.Last = u.lastCleanup
	u.mu.Unlock()
	if cfg := u.d.Config; cfg != nil {
		c := cfg.Cleanup
		maxSize := "no limit"
		if c.MaxSize > 0 {
			maxSize = dashboard.HumanBytes(int64(c.MaxSize))
		}
		minFree := c.MinFree.String()
		if c.MinFree.Percent == 0 && c.MinFree.Bytes == 0 {
			minFree = "none"
		}
		p.Rules = []entry{
			{"max_size", maxSize},
			{"min_free", minFree},
			{"unused_days", days(c.UnusedDays)},
			{"at", "every day at " + c.At.String()},
		}
		for _, repo := range cfg.Repos {
			p.Repos = append(p.Repos, entry{repo.Name, days(repo.UnusedDays)})
		}
	}
	u.render(w, http.StatusOK, "cleanup", view{Title: "Cleanup", Nav: "cleanup", who: v, Page: p})
}

// days is an unused_days value in words: 0 keeps objects forever (§10).
func days(n int) string {
	if n == 0 {
		return "0 (kept forever)"
	}
	return strconv.Itoa(n) + " days"
}

// reportEntries flattens a JSON report into sorted name and value pairs,
// nested names joined with dots, bounded by maxReportEntries. A report that
// is not a JSON object is shown whole, as one entry.
func reportEntries(raw json.RawMessage) ([]entry, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []entry{{"report", string(raw)}}, false
	}
	var out []entry
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				name := k
				if prefix != "" {
					name = prefix + "." + k
				}
				walk(name, child)
			}
		case []any:
			for i, child := range x {
				walk(prefix+"."+strconv.Itoa(i), child)
			}
		case nil:
			out = append(out, entry{prefix, ""})
		default:
			out = append(out, entry{prefix, fmt.Sprint(x)})
		}
	}
	walk("", v)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) > maxReportEntries {
		return out[:maxReportEntries], true
	}
	return out, false
}

// configPage is the effective configuration as `config show` prints it.
type configPage struct {
	Text string
}

// config is GET /_admin/config. Show redacts every secret (step-1 §11.2 and
// §4 here): the page prints what `kissmirror config show` would.
func (u *UI) config(w http.ResponseWriter, r *http.Request, v *visit) {
	var b strings.Builder
	if u.d.Config == nil {
		b.WriteString("# this instance has no configuration to show\n")
	} else if err := u.d.Config.Show(&b); err != nil {
		u.serviceFailed(w, v, fmt.Errorf("adminui: the configuration could not be shown: %w", err), "", "/")
		return
	}
	u.render(w, http.StatusOK, "config", view{Title: "Configuration", Nav: "configuration", who: v, Page: configPage{Text: b.String()}})
}

// guidesPage is the guides index of step-1 §11.7 with the operator's links:
// every environment of every enabled repo, and the address the public
// guides are written for.
type guidesPage struct {
	Host  string
	Index string
	// Hosted links the Hosted guide (tokens scoped to a repo, retention,
	// backups), "" while no repo is hosted (Plan P ruling R27).
	Hosted string
	Repos  []guideRepo
}

type guideRepo struct {
	Name, Format string
	Links        []guideLink
}

type guideLink struct{ Title, URL string }

// guides is GET /_admin/guides. The guides themselves stay public at
// /_guides/ (§5); this page only lists them, for the repos the visit reads.
func (u *UI) guides(w http.ResponseWriter, r *http.Request, v *visit) {
	p := guidesPage{Host: guides.HostFrom(r, u.d.Trusted), Index: guides.Path}
	if u.d.Config != nil {
		for _, repo := range u.d.Config.Repos {
			if repo.Hosted() {
				p.Hosted = guides.HostedPath
				break
			}
		}
	}
	if u.d.Guides != nil && u.d.Config != nil {
		for _, e := range u.d.Guides.List(u.d.Config) {
			if !v.reads(e.Repo) {
				continue
			}
			if n := len(p.Repos); n == 0 || p.Repos[n-1].Name != e.Repo {
				p.Repos = append(p.Repos, guideRepo{Name: e.Repo, Format: e.Format})
			}
			last := &p.Repos[len(p.Repos)-1]
			last.Links = append(last.Links, guideLink{Title: e.Title, URL: guides.Path + e.Repo + "/" + e.Env})
		}
	}
	u.render(w, http.StatusOK, "guides", view{Title: "Guides", Nav: "guides", who: v, Page: p})
}
