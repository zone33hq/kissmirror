package main

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// What the package formats' phases say: the working set against the render
// cache, the warning of a window that was not all hits, and the Markdown of
// run and cold.

// renderStatement is the working set of a run against the format's render
// cache (bench packages spec §6), read from the tree's manifest: the
// documents the installs put through the cache and their bytes, the cache's
// bounds, and whether the set fits. The mirror exposes no render-cache
// counters, so this is what the tree says, not what the cache did.
type renderStatement struct {
	Documents      int    `json:"documents"`
	Bytes          int64  `json:"bytes"`
	CacheDocuments int    `json:"cache_documents,omitempty"`
	CacheBytes     int64  `json:"cache_bytes,omitempty"`
	Inside         bool   `json:"inside"`
	Text           string `json:"text"`
}

// renderStatementOf reads the working set of packages: every metadata
// document marked Rendered, once.
func renderStatementOf(f pkgFormat, packages []pkgPackage) renderStatement {
	rc := f.renderCache()
	s := renderStatement{CacheDocuments: rc.Documents, CacheBytes: rc.Bytes}
	seen := map[string]bool{}
	for _, p := range packages {
		for _, m := range p.Metadata {
			if m.Rendered && !seen[m.File] {
				seen[m.File] = true
				s.Documents++
				s.Bytes += m.Size
			}
		}
	}
	if rc.Documents == 0 {
		s.Text = fmt.Sprintf("the %s format has no render cache: its metadata hits are served from the store", f.name())
		return s
	}
	what := rc.What
	if what == "" {
		what = "documents"
	}
	bound := fmt.Sprintf("%d %s", rc.Documents, what)
	if rc.Bytes > 0 {
		bound += " and " + human(float64(rc.Bytes))
	}
	s.Inside = s.Documents <= rc.Documents && (rc.Bytes == 0 || s.Bytes <= rc.Bytes)
	verdict := "inside the render cache"
	if !s.Inside {
		verdict = "beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again"
	}
	s.Text = fmt.Sprintf("working set of %d %s, %s, against the %s render cache of %s: %s",
		s.Documents, what, human(float64(s.Bytes)), f.name(), bound, verdict)
	return s
}

// notOnlyHitsOf reads the mirror's own counters over the window, as oci's
// notOnlyHits does, for the bench repo: a warm run should see nothing but
// hits, and a page served stale or revalidated says hit to its client. The
// series are chosen by repo, not by format, so that the demo set's repo of
// the same format (pypi) on the cloud instance does not count (review 1 M5).
// Empty when both scrapes did not answer.
func notOnlyHitsOf(repo string, before, after snapshot) string {
	if len(before) == 0 || len(after) == 0 {
		return ""
	}
	var all float64
	others := map[string]float64{}
	for _, s := range delta(before, after, []string{"kissmirror_client_requests_total"}) {
		if !strings.Contains(s.Series, `repo="`+repo+`"`) {
			continue
		}
		all += s.Value
		if m := resultLabel.FindStringSubmatch(s.Series); m != nil && m[1] != "hit" {
			others[m[1]] += s.Value
		}
	}
	if len(others) == 0 {
		return ""
	}
	var n float64
	var parts []string
	for _, r := range slices.Sorted(maps.Keys(others)) {
		n += others[r]
		parts = append(parts, fmt.Sprintf("%s %.0f", r, others[r]))
	}
	return fmt.Sprintf("the mirror's counters show not only hits: %.0f of %.0f requests to repo %s in the window were %s; "+
		"the clients were told hit, but this is not a pure-hit figure; give the bench repo a ttl longer than the run "+
		"(ttl: 8760h) and seed again", n, all, repo, strings.Join(parts, ", "))
}

// pkgMarkdown is a package format's run table: oci's columns, with rows for
// metadata and files; the metadata requests per second the mirror
// sustained, then the installs and each package's, the working set against
// the render cache, and what makes the figures unrepresentative.
func (r *results) pkgMarkdown() string {
	var b strings.Builder
	p := r.Pkg
	title := "## KissMirror load generator, " + r.Format
	if p.MetadataOnly {
		title += ", metadata only"
	}
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	fmt.Fprintf(&b, "- mirror: `%s` (prefix `%s`), %d clients, %.1f s\n", r.Mirror, p.Prefix, r.Clients, r.Seconds)
	if p.MetadataOnly {
		fmt.Fprintf(&b, "- packages: %d warm packages of profile `%s`; each client loops on the metadata requests of an install, no file\n", p.Packages, p.Profile)
	} else {
		fmt.Fprintf(&b, "- packages: %d warm packages of profile `%s`, each install as its client does it\n", p.Packages, p.Profile)
	}
	fmt.Fprintf(&b, "- %s\n", p.RenderCache.Text)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	ociRow(&b, classMetadata, r.Classes[classMetadata])
	if !p.MetadataOnly {
		ociRow(&b, classFile, r.Classes[classFile])
		ociRow(&b, "**total**", r.Total)
	}
	if p.MetadataOnly {
		fmt.Fprintf(&b, "\n**%.0f metadata requests/s** (p99 %s): the metadata figure, with no file on the link (%d passes over an install's metadata in %.1f s)\n\n",
			p.MetadataRequestsPerSecond, ms(p.MetadataP99Seconds), p.Installs, r.Seconds)
	} else {
		fmt.Fprintf(&b, "\n**%.1f installs/s** (%d in %.1f s) and %.1f MB/s of files (%s); their metadata %.0f requests/s (p99 %s), "+
			"which the files bound where they fill the link: the metadata figure is the metadata-only run's\n\n",
			p.InstallsPerSecond, p.Installs, r.Seconds, p.FileBytesPerSecond/1e6, bits(p.FileBytesPerSecond),
			p.MetadataRequestsPerSecond, ms(p.MetadataP99Seconds))
	}
	rows, head := p.PerPackage, "package"
	if len(p.PerProfile) > 0 {
		rows, head = p.PerProfile, "profile entry (every copy)"
	}
	fmt.Fprintf(&b, "| %s | installs | mean | p95 | bytes |\n", head)
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|")
	for _, pr := range rows {
		name := "`" + pr.Package + "`"
		if pr.Copies > 1 {
			name += fmt.Sprintf(" × %d", pr.Copies)
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s |\n", name, pr.Installs, ms(pr.MeanSeconds), ms(pr.P95Seconds), human(float64(pr.Bytes)))
	}
	fmt.Fprintln(&b)
	for _, w := range p.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}
	fmt.Fprintf(&b, pkgFigureMeaning, p.MetadataRow)
	if r.Total != nil && r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}
	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

// pkgFigureMeaning takes the format's own account of its metadata row.
const pkgFigureMeaning = "" +
	"- **metadata**: %s; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.\n" +
	"- **file**: every tarball, wheel or package file; its throughput is what the link carried.\n" +
	"- **installs/s**: whole installs, every request answered from the cache.\n\n"

// Markdown is the cold phase's report.
func (r *pkgColdResults) Markdown() string {
	var b strings.Builder
	title := fmt.Sprintf("## KissMirror load generator, %s cold — %s", r.Format, r.Shape)
	if r.Lockfile {
		title += " from a lockfile"
	}
	if r.Label != "" {
		title += ", " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	clients := fmt.Sprintf("%d clients", r.Clients)
	if r.ActiveClients != r.Clients {
		clients = fmt.Sprintf("%d clients asked for, %d installed", r.Clients, r.ActiveClients)
	}
	fmt.Fprintf(&b, "- mirror: `%s` (prefix `%s`), %s\n", r.Mirror, r.Prefix, clients)
	cold := ""
	if r.Unfetched == 0 && len(r.OverFetched) == 0 && len(r.Unexpected) == 0 && r.Failed == 0 && r.PrepareFailed == 0 {
		cold = ", never installed through this mirror before"
	}
	fmt.Fprintf(&b, "- round %d: %d packages (%d cop%s of profile `%s`)%s\n",
		r.Round, r.Packages, r.Copies, plural(r.Copies, "y", "ies"), r.Profile, cold)
	if r.Lockfile {
		fmt.Fprintln(&b, "- the clients asked for the files only, as with a lockfile: the mirror fetched the metadata itself")
	}
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |")
	fmt.Fprintln(&b, "|---:|---:|---:|---:|---:|---:|---:|---:|")
	fmt.Fprintf(&b, "| %d | %d | %s | %s | %s | %.1f s | %s (%.1f MB/s) | %s (%.1f MB/s) |\n\n",
		r.Installs, r.Failed, ms(r.InstallP50Seconds), ms(r.InstallP95Seconds), ms(r.InstallMaxSeconds), r.Seconds,
		human(float64(r.ClientBytes)), r.ClientBytesPerSecond/1e6, human(float64(r.UpstreamBytes)), r.UpstreamBytesPerSecond/1e6)

	fmt.Fprintf(&b, "Upstream fetches per path (%d paths): %s", r.Paths, pathFetchesText(r.FetchesPerPath))
	switch {
	case len(r.OverFetched) > 0:
		fmt.Fprintf(&b, " — **%d paths were fetched more than once: a deduplication failure**\n\n", len(r.OverFetched))
		fmt.Fprintln(&b, "| path | GETs |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, o := range r.OverFetched {
			fmt.Fprintf(&b, "| `%s` | %d |\n", o.Path, o.GETs)
		}
		fmt.Fprintln(&b)
	case r.Failed > 0 || r.PrepareFailed > 0:
		fmt.Fprintf(&b, " — **%d of %d installs and %d updates failed** (see the errors below)\n\n", r.Failed, r.Installs, r.PrepareFailed)
	case r.cached():
		fmt.Fprintf(&b, " — **%d paths never reached the upstream: the round was already cached, and these are not cold figures**\n\n",
			r.Unfetched)
	case r.mismatched():
		fmt.Fprintf(&b, " — **%d of %d round paths never reached the upstream while the others did, or the mirror asked for "+
			"paths outside the round: it fetched other paths than the bench expects**\n\n", r.Unfetched, r.Paths)
		r.pathLists(&b)
	default:
		fmt.Fprint(&b, " — every path once, however many clients asked\n\n")
	}
	fmt.Fprintf(&b, "- the upstream answered %d HEADs on the round's paths\n\n", r.Heads)
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}
	if len(r.MetricsDelta) > 0 {
		fmt.Fprintln(&b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "| series | delta |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(&b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(&b)
	}
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(&b, "Errors (first few, verbatim):")
		fmt.Fprintln(&b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(&b, "- `%s`\n", s)
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

// pathLists writes the round's paths the upstream never answered and the
// paths it answered that the round does not name (the upstream serves this
// round alone during cold, so the second list is exactly what the mirror
// asked for instead), twenty of each at most.
func (r *pkgColdResults) pathLists(b *strings.Builder) {
	if len(r.Missing) > 0 {
		fmt.Fprintln(b, "Round paths never fetched:")
		fmt.Fprintln(b)
		for i, p := range r.Missing {
			if i == 20 {
				fmt.Fprintf(b, "- … %d more\n", len(r.Missing)-20)
				break
			}
			fmt.Fprintf(b, "- `%s`\n", p)
		}
		fmt.Fprintln(b)
	}
	if len(r.Unexpected) > 0 {
		fmt.Fprintln(b, "Upstream requests outside the round:")
		fmt.Fprintln(b)
		for i, o := range r.Unexpected {
			if i == 20 {
				fmt.Fprintf(b, "- … %d more\n", len(r.Unexpected)-20)
				break
			}
			fmt.Fprintf(b, "- `%s` × %d\n", o.Path, o.GETs)
		}
		fmt.Fprintln(b)
	}
}

// pathFetchesText is "1 GET × 10 paths", or the distribution.
func pathFetchesText(m map[string]int) string {
	keys := make([]int, 0, len(m))
	for k := range m {
		n, _ := strconv.Atoi(k)
		keys = append(keys, n)
	}
	sort.Ints(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d GET%s × %d paths", k, plural(k, "", "s"), m[strconv.Itoa(k)]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
