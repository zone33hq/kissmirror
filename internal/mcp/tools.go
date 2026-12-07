package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// tools are the tools of one request, for its caller.
type tools struct {
	d      Deps
	c      authz.Caller
	rights auth.Rights // read once: one request answers from one snapshot
	host   string      // the instance as the client sees it, for the guides
}

// register adds the tools the caller's rights allow (spec §9.2): the six
// read tools with read on at least one configured repo, access and audit
// with the admin right, which a read-only token never has.
func (t *tools) register(s *sdk.Server) {
	if slices.ContainsFunc(t.d.Config.Repos, func(r *config.Repo) bool { return t.visible(r.Name) }) {
		add(t, s, "status", "The instance: version, uptime, disk and store totals, dedup, and each readable repo's upstreams with their breaker, last error and pull budget.", t.status)
		add(t, s, "events", "The recent events (upstream errors, breakers, hash mismatches), newest first, for the readable repos and the instance.", t.events)
		add(t, s, "repos", "Each readable repo's format and figures: hits, misses, bytes, hit ratio, last 24 hours, most downloaded packages, idle, platforms.", t.repos)
		add(t, s, "search", fmt.Sprintf("Cached objects by repo and name or glob, at most %d per answer; pass the answer's cursor to continue. Truncated without a cursor means the caller scanned a bound: narrow the search (a repo, a longer name).", MaxSearchItems), t.search)
		add(t, s, "object", "One cached object's record in a repo: key, kind, size, sha256, upstream, fetched time, last access, hits.", t.object)
		add(t, s, "guide", "How to point a client at a repo of this instance: the snippets of one environment, with a <TOKEN> placeholder.", t.guide)
	}
	if t.rights.Admin() {
		add(t, s, "access", "A user's, service account's or token's effective rights per repo, and the group each comes from.", t.access)
		add(t, s, "audit", fmt.Sprintf("Audit records, newest first, filtered by actor, action, result and time, at most %d per answer; pass the answer's cursor to continue.", MaxAuditItems), t.audit)
	}
}

// add registers one tool, read-only for the client, whose calls are
// logged with the caller and the tool's name (spec §9.3).
func add[In, Out any](t *tools, s *sdk.Server, name, description string, fn func(context.Context, In) (Out, error)) {
	closed := false
	tool := &sdk.Tool{Name: name, Description: description, Annotations: &sdk.ToolAnnotations{
		ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closed,
	}}
	sdk.AddTool(s, tool, func(ctx context.Context, _ *sdk.CallToolRequest, in In) (*sdk.CallToolResult, Out, error) {
		out, err := fn(ctx, in)
		t.log(name, err)
		return nil, out, err
	})
}

// log writes the call's line: who, with which token, which tool. The
// request line the server writes has the actor too, but not the tool,
// which only this package knows.
func (t *tools) log(tool string, err error) {
	attrs := []any{"actor", t.c.Principal.Name, "token", t.c.Principal.TokenID, "ip", t.c.IP, "tool", tool}
	if err != nil {
		attrs = append(attrs, "error", err.Error())
	}
	t.d.Logger.Info("mcp", attrs...)
}

// readable reports whether the caller reads a repo, hosted-aware (Plan P
// ruling R6): anonymous's '*' never reaches a hosted repo.
func (t *tools) readable(repo string) bool { return t.d.Authz.LevelIn(t.rights, repo) >= auth.Read }

// visible is readable, and for an admin every tunnel repo too, as on the
// dashboard (tunnel spec §18.4): seeing a tunnel repo is not opening a tunnel
// through it, which takes a grant that names it. Only the tools that list
// repos use it; the ones that read objects stay with readable.
func (t *tools) visible(repo string) bool {
	return t.readable(repo) || t.rights.Admin() && t.d.Authz.Tunnel(repo)
}

// repo is a configured repo the caller can read. One it cannot read is
// answered exactly as one that does not exist, so that asking by name
// does not reveal it.
func (t *tools) repo(name string) (*config.Repo, error) {
	if r := t.d.Config.Repo(name); r != nil && t.readable(name) {
		return r, nil
	}
	return nil, fmt.Errorf("there is no repo %q that you can read", name)
}

// ops is the step-1 operations as the caller may use them.
func (t *tools) ops() (admin.Service, error) {
	if t.d.Admin == nil {
		return nil, fmt.Errorf("cached objects are %w", errUnavailable)
	}
	return t.d.Authz.Admin(t.d.Admin, t.c), nil
}

func (t *tools) status(_ context.Context, _ StatusIn) (StatusOut, error) {
	if t.d.Status == nil {
		return StatusOut{}, fmt.Errorf("the status is %w", errUnavailable)
	}
	doc := t.d.Status()
	out := StatusOut{
		Version: doc.Version, StartedAt: doc.StartedAt, UptimeSeconds: doc.UptimeSeconds,
		IndexReady: doc.IndexReady, LowDisk: doc.LowDisk, DownloadsInFlight: doc.DownloadsInFlight,
		Store: doc.Store, Repos: []RepoState{},
	}
	for _, r := range doc.Repos {
		if t.visible(r.Name) {
			ups := r.Upstreams
			if ups == nil {
				ups = []dashboard.UpstreamDoc{}
			}
			out.Repos = append(out.Repos, RepoState{Name: r.Name, Format: r.Format, DownloadsInFlight: r.DownloadsInFlight, Upstreams: ups})
		}
	}
	n := fit(out.Repos)
	out.Repos, out.Truncated = out.Repos[:n], n < len(out.Repos)
	return out, nil
}

func (t *tools) events(_ context.Context, in EventsIn) (EventsOut, error) {
	if t.d.Events == nil {
		return EventsOut{}, fmt.Errorf("the events are %w", errUnavailable)
	}
	since, err := parseTime("since", in.Since)
	if err != nil {
		return EventsOut{}, err
	}
	out := EventsOut{Events: []dashboard.EventDoc{}}
	for _, e := range t.d.Events.Recent() {
		// An event of the instance names no repo; one of a repo is the
		// caller's only if the repo is; one about tokens (their ids and
		// owners) is an admin's alone, as on the dashboard (auth spec §6.5).
		if e.Time.Before(since) || e.Repo != "" && !t.visible(e.Repo) || e.AdminOnly && !t.rights.Admin() {
			continue
		}
		out.Events = append(out.Events, dashboard.EventDoc{Time: e.Time, Level: e.Level, Repo: e.Repo, Upstream: e.Upstream, Message: e.Message})
	}
	n := fit(out.Events)
	out.Events, out.Truncated = out.Events[:n], n < len(out.Events)
	return out, nil
}

func (t *tools) repos(_ context.Context, in ReposIn) (ReposOut, error) {
	if t.d.Status == nil {
		return ReposOut{}, fmt.Errorf("the figures are %w", errUnavailable)
	}
	off, err := offset(in.Cursor)
	if err != nil {
		return ReposOut{}, err
	}
	var readable []RepoEntry
	for _, r := range t.d.Status().Repos {
		if t.visible(r.Name) {
			e := RepoEntry{RepoDoc: r}
			if cr := t.d.Config.Repo(r.Name); cr != nil && cr.Tunnel() {
				for _, h := range cr.TunnelHosts() {
					e.Hosts = append(e.Hosts, h.String())
				}
			}
			readable = append(readable, e)
		}
	}
	var out ReposOut
	out.Repos, out.Truncated, out.Cursor = page(readable[min(off, len(readable)):], off, len(readable))
	return out, nil
}

func (t *tools) search(ctx context.Context, in SearchIn) (SearchOut, error) {
	off, err := offset(in.Cursor)
	if err != nil {
		return SearchOut{}, err
	}
	ops, err := t.ops()
	if err != nil {
		return SearchOut{}, err
	}
	// One more than a page says whether there is a next one. The
	// operations have no offset of their own, so a later page asks for
	// the earlier ones again and skips them.
	limit := off + MaxSearchItems + 1
	var res admin.ObjectsResult
	switch {
	case in.Repo != "":
		if _, err := t.repo(in.Repo); err != nil {
			return SearchOut{}, err
		}
		pattern := in.Name
		if pattern != "" && !strings.Contains(pattern, "*") {
			pattern = "*" + pattern + "*"
		}
		res, err = ops.Objects(ctx, admin.ObjectsQuery{Repo: in.Repo, Glob: pattern, Limit: limit})
	case strings.Contains(in.Name, "*"):
		return SearchOut{}, errors.New("a glob needs a repo: without one, name is a part of a key or a package name")
	case in.Name != "":
		// Answered from the repos the caller can read (authz.Admin).
		res, err = ops.Search(ctx, in.Name, limit, false)
	default:
		return SearchOut{}, errors.New("give a repo, a name, or both")
	}
	if err != nil {
		return SearchOut{}, err
	}
	objects := res.Objects[min(off, len(res.Objects)):]
	var out SearchOut
	var pageTruncated bool
	out.Objects, pageTruncated, out.Cursor = page(objects, off, MaxSearchItems)
	// Truncated when either the authz scan hit its bound or page() cut the answer.
	out.Truncated = res.Truncated || pageTruncated
	return out, nil
}

// objectCopies bounds the listing an object's key is looked up in: a key
// is a glob that matches itself, and more if it holds a '*'.
const objectCopies = 1000

func (t *tools) object(ctx context.Context, in ObjectIn) (ObjectOut, error) {
	if _, err := t.repo(in.Repo); err != nil {
		return ObjectOut{}, err
	}
	if in.Key == "" {
		return ObjectOut{}, errors.New("key is required")
	}
	ops, err := t.ops()
	if err != nil {
		return ObjectOut{}, err
	}
	res, err := ops.Objects(ctx, admin.ObjectsQuery{Repo: in.Repo, Upstream: in.Upstream, Glob: in.Key, Limit: objectCopies})
	if err != nil {
		return ObjectOut{}, err
	}
	out := ObjectOut{Objects: []admin.Object{}}
	for _, o := range res.Objects {
		if o.Key == in.Key {
			out.Objects = append(out.Objects, o)
		}
	}
	if len(out.Objects) == 0 {
		// The key is the caller's own text, and may be an upstream's name:
		// the sentence does not repeat it.
		return ObjectOut{}, fmt.Errorf("repo %q holds no object with that key", in.Repo)
	}
	return out, nil
}

func (t *tools) guide(_ context.Context, in GuideIn) (GuideOut, error) {
	repo, err := t.repo(in.Repo)
	if err != nil {
		return GuideOut{}, err
	}
	if t.d.Guides == nil {
		return GuideOut{}, fmt.Errorf("the guides are %w", errUnavailable)
	}
	out := GuideOut{Repo: repo.Name, Format: repo.Format}
	envs := t.d.Guides.RepoEnvs(repo)
	if in.Env == "" {
		out.Envs = envs
		return out, nil
	}
	if !slices.Contains(envs, in.Env) {
		return GuideOut{}, fmt.Errorf("repo %q has no guide %q; its guides are %s", repo.Name, in.Env, strings.Join(envs, ", "))
	}
	// Token "" renders the <TOKEN> placeholder: a guide over MCP never
	// carries a secret, the caller's own included (spec §9.2).
	g, err := t.d.Guides.Render(repo.Format, in.Env, guides.DataForConfig(t.host, repo, t.d.Config))
	if err != nil {
		return GuideOut{}, err
	}
	out.Env, out.Title, out.Purpose, out.Check, out.Pitfalls = g.Env, g.Title, g.Purpose, g.Check, g.Pitfalls
	for _, s := range g.Snippets {
		out.Snippets = append(out.Snippets, Snippet{ID: s.ID, Title: s.Title, Lang: s.Lang, Body: s.Body})
	}
	return out, nil
}

func (t *tools) access(_ context.Context, in AccessIn) (AccessOut, error) {
	rep, err := t.d.Authz.Access(t.c, in.Target)
	if err != nil {
		return AccessOut{}, err
	}
	out := AccessOut{
		Principal: rep.Principal, Disabled: rep.Disabled, TokenState: rep.TokenState,
		Groups: rep.Groups, Admin: rep.Admin, AdminGroup: rep.AdminGroup,
		Repos: []RepoLevel{}, Dormant: []RepoLevel{},
	}
	if out.Groups == nil {
		out.Groups = []string{}
	}
	for _, r := range rep.Repos {
		out.Repos = append(out.Repos, RepoLevel{Repo: r.Repo, Format: r.Format, Level: r.Level.String(), Group: r.Group})
	}
	for _, g := range rep.Dormant {
		out.Dormant = append(out.Dormant, RepoLevel{Repo: g.Repo, Level: g.Level.String(), Group: g.Group})
	}
	return out, nil
}

func (t *tools) audit(ctx context.Context, in AuditIn) (AuditOut, error) {
	if !t.rights.Admin() {
		return AuditOut{}, fmt.Errorf("%s does not have the admin right", t.c.Principal.Name)
	}
	if t.d.Audit == nil {
		return AuditOut{}, fmt.Errorf("the audit log is %w", errUnavailable)
	}
	q := audit.Query{Actor: in.Actor, Action: in.Action, Result: in.Result, Cursor: in.Cursor, Limit: MaxAuditItems}
	var err error
	if q.Since, err = parseTime("since", in.Since); err != nil {
		return AuditOut{}, err
	}
	if q.Until, err = parseTime("until", in.Until); err != nil {
		return AuditOut{}, err
	}
	recs, next, err := t.d.Audit.Read(ctx, q)
	if err != nil {
		return AuditOut{}, err
	}
	out := AuditOut{Records: recs, Cursor: next}
	if out.Records == nil {
		out.Records = []audit.Record{}
	}
	// The log's cursor is the seq of the last record answered, and the
	// next page starts below it: a page cut short continues from the last
	// record kept.
	if n := fit(out.Records); n < len(out.Records) {
		out.Records, out.Truncated = out.Records[:n], true
		out.Cursor = strconv.FormatUint(out.Records[n-1].Seq, 10)
	}
	return out, nil
}

// envelope is what an answer holds besides its list: the other fields and
// the JSON around them. The lists are cut to MaxBytes less this.
const envelope = 4 << 10

// fit is how many of items, from the first, fit in an answer of MaxBytes.
// It is at least one when there is one: a single item larger than the
// bound would otherwise stop a cursor from ever moving past it, and no
// key, record or event comes near it.
func fit[T any](items []T) int {
	used := envelope
	for i, it := range items {
		b, err := json.Marshal(it)
		if err != nil {
			return i
		}
		if used += len(b) + 1; used > MaxBytes && i > 0 {
			return i
		}
	}
	return len(items)
}

// page cuts items, which start at offset off, to at most max and to
// MaxBytes. truncated says the bytes cut it; cursor, the offset of the
// first item left out, is "" when nothing is.
func page[T any](items []T, off, max int) (kept []T, truncated bool, cursor string) {
	kept = items[:min(len(items), max)]
	n := fit(kept)
	truncated = n < len(kept)
	if kept = kept[:n]; n < len(items) {
		cursor = strconv.Itoa(off + n)
	}
	if kept == nil {
		kept = []T{}
	}
	return kept, truncated, cursor
}

// offset reads a cursor of search or repos: the number of items the
// earlier pages held, at most MaxOffset. A cursor it cannot take is the
// protocol's invalid params, as MCP's pagination asks, not a tool error:
// the call itself is wrong, whatever the tool would find.
func offset(cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(cursor)
	if err != nil || n < 0 {
		return 0, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "cursor is not one this tool answered"}
	}
	if n > MaxOffset {
		// Every page reads the earlier ones again (search has no offset
		// of its own), so a far cursor is a scan of the whole index.
		return 0, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf(
			"cursor goes past the first %d items, which is as far as this tool pages: narrow the search with a repo or a longer name", MaxOffset)}
	}
	return n, nil
}

// parseTime reads an optional RFC 3339 time.
func parseTime(field, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s is not an RFC 3339 time, such as 2026-09-25T14:00:00Z", field)
	}
	return at, nil
}
