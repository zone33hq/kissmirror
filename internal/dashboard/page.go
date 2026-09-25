package dashboard

import (
	_ "embed"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/guides"
)

//go:embed page.tmpl
var pageTmpl string

// page is the one page of spec §11.3. Like the guides it embeds its style and
// loads nothing from anywhere: an instance in an air gap renders it whole.
// There is no script at all — the refresh is a meta tag, and the sparklines
// are SVG this package draws — so a browser with scripting off sees the same
// page as everyone else.
var page = template.Must(template.New("page").Parse(pageTmpl))

// refreshSeconds is the meta refresh of spec §11.3. It matches the aggregates
// worker's period: refreshing faster would only redraw the same figures.
const refreshSeconds = 30

// Handler serves the dashboard at GET /. `dashboard: false` never reaches it:
// the server keeps its one-line page instead (spec §11.3).
func Handler(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowGetHead(w, r) {
			return
		}
		p := build(d, r)
		var b strings.Builder
		if err := page.Execute(&b, p); err != nil {
			http.Error(w, "the dashboard could not be rendered", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		// The signed-in page posts its sign-out form to this instance; the
		// public page posts nothing anywhere (step-3 spec §5).
		if p.Operator != nil {
			h.Set("Content-Security-Policy", CSPForms)
		} else {
			h.Set("Content-Security-Policy", CSP)
		}
		h.Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(b.String()))
	})
}

// pageData is what the template is executed with. Everything is preformatted
// here rather than in the template: a figure that is hard to read is a bug in
// Go code, where it can be tested, not in an expression buried in HTML.
type pageData struct {
	CSS             template.CSS
	Version         string
	Uptime          string
	IndexRebuilding bool
	LowDisk         bool
	Store           storeLine
	Downloads       int
	FiguresAt       string
	RefreshSeconds  int
	GuidesURL       string
	Repos           []pageRepo
	Events          []pageEvent
	// SignIn is the "Sign in" link of a signed-out page when the instance
	// has an admin UI, "" without one: the page is then exactly step 1's.
	SignIn string
	// Operator is the signed-in page's top bar, nil on the public page.
	Operator *pageOperator
}

// pageOperator is what the signed-in variant adds at the top (step-3 spec
// §5): the operator's pages and the sign-out form with its token.
type pageOperator struct {
	Links  []NavLink
	Logout string
	Token  string
}

type storeLine struct {
	Size      string
	Max       string // "" when there is no limit
	Percent   int    // of max_size, -1 without one
	DiskFree  string
	DiskTotal string
	DiskKnown bool // false before the first snapshot: "free of 0 B" is worse than nothing
	// Dedup is the line of the shared blob tree (OCI spec §9), "" when the
	// store holds no blob: a line of zeroes would be noise on every
	// instance that serves no image.
	Dedup string
}

type pageRepo struct {
	Name, Format             string
	Unconfigured             bool
	Downloads                int
	Upstreams                []pageUpstream
	Size, Objects, Packages  string
	Day, Total               pageCounters
	Requests, Ratio          template.HTML
	PeakRequests, HoursShown string
	Top                      []PackageDoc
	Platforms                string // "" for a repo that holds no image manifest
	Guide                    *pageGuide
	Links                    []pageLink
	// ObjectsURL and GuidesURL are the repo's links on the signed-in page:
	// its objects in the admin UI, and its entry of the guides index there.
	// Both are "" on the public page.
	ObjectsURL, GuidesURL string
}

type pageUpstream struct {
	Name, State, Detail string
	Bad                 bool
	// Budget is Docker Hub's pull budget as the upstream last announced it
	// (OCI spec §7.3), "" for an upstream that announced none.
	Budget string
}

type pageCounters struct {
	Requests, Hits, Misses, Stale, NotFound, Denied, Errors string
	UpstreamRequests, UpstreamErrors                        string
	Ratio                                                   string
	Served, Fetched, Saved                                  string
}

// pageGuide is the snippet the page shows for a repo. Only what the template
// renders is here: the links beside it carry the titles and the URLs.
type pageGuide struct {
	Purpose, Body        string
	MissingSnippetReason string
}

type pageLink struct{ Env, Title, URL string }

type pageEvent struct {
	When, Level, Where, Message string
	Warn                        bool
}

// build turns the document into what the template shows.
func build(d Deps, r *http.Request) pageData {
	doc := Build(d)
	host := ""
	if r != nil {
		host = guides.HostFrom(r, d.Trusted)
	}
	p := pageData{
		CSS: template.CSS(CSS), Version: doc.Version, Uptime: humanDuration(time.Duration(doc.UptimeSeconds) * time.Second),
		IndexRebuilding: !doc.IndexReady, LowDisk: doc.LowDisk,
		Downloads: doc.DownloadsInFlight, RefreshSeconds: refreshSeconds, GuidesURL: guides.Path,
		Store: storeLine{
			Size: humanBytes(doc.Store.Bytes), Percent: -1,
			DiskFree: humanBytes(int64(doc.Store.DiskFreeBytes)), DiskTotal: humanBytes(int64(doc.Store.DiskTotalBytes)),
		},
		FiguresAt: "not collected yet",
	}
	if doc.Store.MaxBytes > 0 {
		p.Store.Max = humanBytes(doc.Store.MaxBytes)
		p.Store.Percent = percentOf(doc.Store.Bytes, doc.Store.MaxBytes)
	}
	if doc.Store.DiskTotalBytes > 0 {
		p.Store.DiskKnown = true
	}
	if s := doc.Store; s.Blobs > 0 {
		p.Store.Dedup = fmt.Sprintf("%s blobs, %s, referenced %s times, %s saved",
			count(s.Blobs), humanBytes(s.BlobBytes), count(s.BlobReferences), humanBytes(s.BlobSavedBytes))
	}
	if doc.FiguresAt != nil {
		p.FiguresAt = doc.FiguresAt.Format(time.RFC3339)
	}
	if r != nil {
		p.SignIn, p.Operator = operatorOf(d, r)
	}

	for _, rd := range doc.Repos {
		pr := pageRepo{
			Name: rd.Name, Format: rd.Format, Unconfigured: !rd.Configured, Downloads: rd.DownloadsInFlight,
			Size: humanBytes(rd.Bytes), Objects: count(rd.Objects), Packages: count(rd.Packages),
			Day: countersLine(rd.Day), Total: countersLine(rd.Total), Top: rd.TopPackages,
			Platforms: platformsLine(rd.Platforms),
		}
		for _, up := range rd.Upstreams {
			// "up" is the state, and a past failure is said as a past failure.
			// An upstream that refused one connection and has not been asked
			// since is not "recovered": nothing recovered, nobody tried. The
			// message itself is in the title, where it does not push the
			// badges of a repo with several upstreams off the line.
			pu := pageUpstream{Name: up.Name, State: "up"}
			if up.BreakerOpen {
				pu.State, pu.Bad = "breaker open", true
			}
			if up.LastError != "" {
				pu.Detail = up.LastError
				when := ""
				if up.LastErrorAt != nil {
					when = " " + up.LastErrorAt.Format(time.RFC3339)
					pu.Detail += " (" + up.LastErrorAt.Format(time.RFC3339) + ")"
				}
				pu.State += " · last error" + when
			}
			if up.RateLimitLimit != 0 && up.RateLimitRemaining != nil && up.RateLimitAt != nil {
				pu.Budget = fmt.Sprintf("pull budget %s of %s, seen %s",
					count(*up.RateLimitRemaining), count(up.RateLimitLimit), up.RateLimitAt.Format(time.RFC3339))
			}
			pr.Upstreams = append(pr.Upstreams, pu)
		}
		requests := make([]float64, 0, len(rd.Hourly))
		ratios := make([]float64, 0, len(rd.Hourly))
		for _, h := range rd.Hourly {
			requests = append(requests, float64(h.ClientRequests))
			ratios = append(ratios, h.HitRatio) // -1 for an hour with nothing to divide
		}
		peak := 0.0
		for _, v := range requests {
			peak = math.Max(peak, v)
		}
		pr.Requests = sparkline(requests, peak, false)
		pr.Ratio = sparkline(ratios, 1, true)
		pr.PeakRequests = count(int64(peak))
		pr.HoursShown = strconv.Itoa(len(rd.Hourly))
		pr.Guide, pr.Links = guideFor(d, rd.Name, host)
		if p.Operator != nil {
			pr.ObjectsURL = "/_admin/objects?" + url.Values{"repo": {rd.Name}}.Encode()
			pr.GuidesURL = "/_admin/guides#repo-" + rd.Name
		}
		p.Repos = append(p.Repos, pr)
	}

	for _, e := range doc.Events {
		if p.Operator == nil && e.Message == AdminUIPlainHTTP {
			// An operator's finding, which the public page does not
			// advertise (step-3 spec §4); /_status, a document for
			// monitoring, keeps it.
			continue
		}
		where := e.Repo
		if e.Upstream != "" {
			where = strings.TrimPrefix(where+"/"+e.Upstream, "/")
		}
		p.Events = append(p.Events, pageEvent{
			When: e.Time.Format(time.RFC3339), Level: e.Level, Where: where,
			Message: e.Message, Warn: e.Level == "warn" || e.Level == "error",
		})
	}
	return p
}

// operatorOf decides between the public page and the signed-in one (step-3
// spec §5). Without an admin UI there is neither a link nor a bar. When the
// UI hands out form tokens, the token is the answer: one lookup, so that
// "signed in" and "the token" cannot disagree about a session that expired
// between two questions.
func operatorOf(d Deps, r *http.Request) (string, *pageOperator) {
	if d.Operator == nil {
		return "", nil
	}
	token, signedIn := "", false
	if ft, ok := d.Operator.(FormTokens); ok {
		token = ft.FormToken(r)
		signedIn = token != ""
	} else {
		signedIn = d.Operator.SignedIn(r)
	}
	if !signedIn {
		return LoginPath, nil
	}
	return "", &pageOperator{Links: OperatorNav(), Logout: LogoutPath, Token: token}
}

// guideFor is the repo's default guide — its format's first environment — and
// the links to every guide it has (spec §11.3). A user who has just installed
// KissMirror lands on this page: the snippet to copy must be on it.
func guideFor(d Deps, repo, host string) (*pageGuide, []pageLink) {
	if d.Guides == nil || d.Config == nil {
		return nil, nil
	}
	cfgRepo := d.Config.Repo(repo)
	if cfgRepo == nil {
		return nil, nil
	}
	envs := d.Guides.Envs(cfgRepo.Format)
	links := make([]pageLink, 0, len(envs))
	for _, env := range envs {
		links = append(links, pageLink{Env: env, Title: env, URL: guides.Path + repo + "/" + env})
	}
	if len(envs) == 0 {
		return nil, nil
	}
	env := envs[0]
	g, err := d.Guides.Render(cfgRepo.Format, env, guides.DataForHost(host, cfgRepo, d.Config.OCI.DefaultRepo))
	if err != nil {
		// A broken template must not take the page with it; the guides
		// endpoint reports it in its own way.
		return &pageGuide{MissingSnippetReason: "this guide could not be rendered"}, links
	}
	pg := &pageGuide{Purpose: g.Purpose}
	if len(g.Snippets) > 0 {
		pg.Body = g.Snippets[0].Body
	} else {
		pg.MissingSnippetReason = "this guide has no snippet yet"
	}
	for i, l := range links {
		if l.Env == env {
			links[i].Title = g.Title
		}
	}
	return pg, links
}

// platformsLine is a repo's platforms, the most common first: the line that
// tells an operator that arm64 runners pull through this instance (OCI spec
// §8). Ties are broken by name, so that the line does not shuffle on every
// refresh.
func platformsLine(platforms map[string]int64) string {
	names := make([]string, 0, len(platforms))
	for name := range platforms {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := platforms[names[i]], platforms[names[j]]
		return a > b || (a == b && names[i] < names[j])
	})
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + " (" + count(platforms[name]) + ")"
	}
	return strings.Join(parts, " · ")
}

func countersLine(c CountersDoc) pageCounters {
	return pageCounters{
		Requests: count(c.ClientRequests), Hits: count(c.Hits), Misses: count(c.Misses),
		Stale: count(c.Stale), NotFound: count(c.NotFound), Denied: count(c.Denied), Errors: count(c.Errors),
		UpstreamRequests: count(c.UpstreamRequests), UpstreamErrors: count(c.UpstreamErrors),
		Ratio:   percentString(c.HitRatio),
		Served:  humanBytes(c.BytesFromCache + c.BytesFromUpstream),
		Fetched: humanBytes(c.BytesFetched), Saved: humanBytes(c.BytesSaved),
	}
}

// sparkline draws one series as an SVG polyline, on the server (spec §11.3).
// A point below zero is a gap — an hour whose ratio has nothing to divide —
// and breaks the line rather than dropping it to the floor, which would read
// as an outage that did not happen.
func sparkline(values []float64, max float64, asRatio bool) template.HTML {
	const w, h, pad = 280.0, 44.0, 3.0
	if len(values) == 0 {
		return template.HTML(`<svg class="spark" viewBox="0 0 280 44" role="img" aria-label="no history"></svg>`)
	}
	if max <= 0 {
		max = 1
	}
	step := (w - 2*pad) / math.Max(1, float64(len(values)-1))
	var segments []string
	var current []string
	flush := func() {
		if len(current) > 1 {
			segments = append(segments, `<polyline points="`+strings.Join(current, " ")+`"/>`)
		} else if len(current) == 1 {
			// One lonely point still deserves a mark, or an instance with a
			// single hour of traffic draws an empty box.
			f := strings.Fields(strings.ReplaceAll(current[0], ",", " "))
			segments = append(segments, `<circle cx="`+f[0]+`" cy="`+f[1]+`" r="1.6"/>`)
		}
		current = nil
	}
	for i, v := range values {
		if v < 0 {
			flush()
			continue
		}
		x := pad + float64(i)*step
		y := h - pad - (v/max)*(h-2*pad)
		current = append(current, num(x)+","+num(y))
	}
	flush()
	label := "requests per hour, peak " + strconv.FormatFloat(max, 'f', -1, 64)
	if asRatio {
		label = "hit ratio per hour, 0 to 100%"
	}
	return template.HTML(`<svg class="spark" viewBox="0 0 280 44" preserveAspectRatio="none" role="img" aria-label="` +
		template.HTMLEscapeString(label) + `">` + strings.Join(segments, "") + `</svg>`)
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }

// humanBytes prints a size the way an operator reads it. Binary units,
// because that is what `max_size` and `min_free` are parsed in.
func humanBytes(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v := float64(n)
	i := -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v >= 100 {
		return strconv.FormatFloat(v, 'f', 0, 64) + " " + units[i]
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + " " + units[i]
}

// count groups digits so that a seven-figure number can be read at a glance.
func count(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ' ')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

func percentOf(part, whole int64) int {
	if whole <= 0 {
		return -1
	}
	return int(math.Round(float64(part) / float64(whole) * 100))
}

// percentString renders a ratio, with an em dash for "nothing to divide": a
// fresh instance has no hit ratio, and showing 0 % would read as a failure.
func percentString(r float64) string {
	if r < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f %%", r*100)
}

// humanDuration is an uptime: the two largest units, which is what an
// operator glances at.
func humanDuration(d time.Duration) string {
	if d < time.Second {
		return "just started"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d/time.Hour) % 24
	minutes := int(d/time.Minute) % 60
	seconds := int(d/time.Second) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}
