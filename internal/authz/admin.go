package authz

import (
	"context"
	"fmt"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/store"
)

// Admin returns the step-1 admin operations as c may use them (spec §4.2's
// table): listing a repo's objects needs read on it, and a search answers
// only the repos c can read; invalidate needs write, purge delete; cleanup
// and the shared blob tree, which belongs to no one repo, need admin. The
// admin API, the admin UI and MCP all call the operations through it, so
// that none has rules of its own.
//
// Invalidate, purge and cleanup are audited, and fail closed (§8.4): their
// record is written before they run, because a purge cannot be undone, and an
// operation that cannot be audited is refused with ErrAuditUnavailable before
// it touches anything. One that then fails gets a second record, failed,
// best effort, with the error and what was done.
func (s *Service) Admin(inner admin.Service, c Caller) admin.Service {
	return &guarded{s: s, inner: inner, c: c}
}

type guarded struct {
	s     *Service
	inner admin.Service
	c     Caller
}

func (g *guarded) Ready() bool { return g.inner.Ready() }

// need refuses a caller without lvl on repo.
func (g *guarded) need(repo string, lvl auth.Level) error {
	if g.s.Allowed(g.c.Principal, repo, lvl) {
		return nil
	}
	return forbidden("%s may not %s repo %s (%s needed)", g.c.Principal.Name, verb(lvl), repo, lvl)
}

// needStored is need, then the refusal of op on a hosted repo or a tunnel
// repo: neither has a cached object to purge or revalidate (tunnel spec
// §6.3).
//
// On a tunnel repo the level is by name only (LevelIn), which leaves root and
// every administrator with none, so the level check alone would answer them
// "forbidden" for an operation that applies to nobody. They are the callers
// the refusal is for: the admin right reaches it, anyone else needs the
// named level, and a caller with neither learns nothing more.
func (g *guarded) needStored(op, repo string, lvl auth.Level) error {
	tunnel := g.s.Tunnel(repo)
	if !tunnel || !g.s.Rights(g.c.Principal).Admin() {
		if err := g.need(repo, lvl); err != nil {
			return err
		}
	}
	if g.s.Hosted(repo) {
		return admin.RefuseHosted(op, repo)
	}
	if tunnel {
		return admin.RefuseTunnel(op, repo)
	}
	return nil
}

func verb(l auth.Level) string {
	switch l {
	case auth.Write:
		return "change"
	case auth.Delete:
		return "delete from"
	}
	return "read"
}

// Objects lists a repo the caller reads. A repo that is not configured as
// hosted can still hold the rows of a hosted one, having left the
// configuration or changed its type: those are originals, shown only to a
// principal that reads the repo as a hosted repo, never through anonymous's
// '*' (Plan P ruling R6), as Search does.
func (g *guarded) Objects(ctx context.Context, q admin.ObjectsQuery) (admin.ObjectsResult, error) {
	if err := g.need(q.Repo, auth.Read); err != nil {
		return admin.ObjectsResult{}, err
	}
	res, err := g.inner.Objects(ctx, q)
	if err != nil || g.s.Hosted(q.Repo) || g.s.Rights(g.c.Principal).Level(q.Repo, true) >= auth.Read {
		return res, err
	}
	kept := make([]admin.Object, 0, len(res.Objects))
	for _, o := range res.Objects {
		if o.Upstream != store.HostedUpstream {
			kept = append(kept, o)
		}
	}
	res.Objects, res.Count = kept, len(kept)
	return res, nil
}

// searchScan and searchScanMax bound the search a filtered caller is served
// by: ten rows read for each one asked for, at most 10,000 (fix wave M5).
const (
	searchScan    = 10
	searchScanMax = 10_000
)

// Search answers from the repos the caller can read. A caller who cannot
// read every repo is served by a wider search filtered here, so that the
// objects of repos it cannot see do not take the places of those it can.
// That search is bounded, or a reader of one small repo would make every
// search of theirs read the whole index or walk the whole store; one that
// reaches its bound before the page is full says Truncated.
//
// Reading every repo is asked hosted-aware (Plan P ruling R6): once a hosted
// repo is configured, a principal that reaches it only through anonymous's
// '*' is served the filtered search, and a hosted row is kept only for a
// principal that reads it as a hosted repo, whether or not its repo is still
// configured.
func (g *guarded) Search(ctx context.Context, text string, limit int, walk bool) (admin.ObjectsResult, error) {
	rights := g.s.Rights(g.c.Principal)
	if g.s.LevelIn(rights, auth.AllRepos) >= auth.Read {
		res, err := g.inner.Search(ctx, text, limit, walk)
		if err != nil || rights.Level(auth.AllRepos, true) >= auth.Read {
			return res, err
		}
		// No hosted repo is configured, and this reader has every repo
		// only through anonymous's '*': the rows a hosted repo left behind
		// (a repo removed from the configuration, or made a proxy) are
		// originals it does not read (review M3).
		kept := make([]admin.Object, 0, len(res.Objects))
		for _, o := range res.Objects {
			if o.Upstream != store.HostedUpstream || rights.Level(o.Repo, true) >= auth.Read {
				kept = append(kept, o)
			}
		}
		res.Objects, res.Count = kept, len(kept)
		return res, nil
	}
	scan := searchScanMax
	if limit > 0 && limit < searchScanMax/searchScan {
		scan = limit * searchScan
	}
	res, err := g.inner.Search(ctx, text, scan, walk)
	if err != nil {
		return res, err
	}
	scanned := len(res.Objects)
	kept := make([]admin.Object, 0, len(res.Objects))
	for _, o := range res.Objects {
		if limit > 0 && len(kept) == limit {
			break
		}
		if rights.Level(o.Repo, g.s.Hosted(o.Repo) || o.Upstream == store.HostedUpstream) >= auth.Read {
			kept = append(kept, o)
		}
	}
	res.Objects, res.Count = kept, len(kept)
	res.Truncated = scanned >= scan && (limit == 0 || len(kept) < limit)
	return res, nil
}

func (g *guarded) Blobs(ctx context.Context, after string, limit int, walk bool) (admin.BlobsResult, error) {
	if !g.s.Rights(g.c.Principal).Admin() {
		return admin.BlobsResult{}, forbidden("%s does not have the admin right the shared blob tree needs", g.c.Principal.Name)
	}
	return g.inner.Blobs(ctx, after, limit, walk)
}

// Purge and Invalidate of a hosted repo are refused (Plan P ruling R9),
// after the level check so that a caller without the level learns nothing
// more, and before the operation's ok record, which would say it ran.
func (g *guarded) Purge(ctx context.Context, req admin.PurgeRequest) (admin.PurgeResult, error) {
	detail := map[string]any{"glob": req.Glob, "all": req.All, "keys": len(req.Keys), "upstream": req.Upstream}
	return audited(ctx, g, audit.ActionPurge, repoTarget(req.Repo), detail, g.needStored("purge", req.Repo, auth.Delete),
		func() (admin.PurgeResult, error) { return g.inner.Purge(ctx, req) },
		func(r admin.PurgeResult) map[string]any {
			return map[string]any{"deleted": r.Deleted, "bytes": r.Bytes}
		})
}

func (g *guarded) Invalidate(ctx context.Context, req admin.InvalidateRequest) (admin.InvalidateResult, error) {
	detail := map[string]any{"glob": req.Glob, "keys": len(req.Keys), "upstream": req.Upstream}
	return audited(ctx, g, audit.ActionInvalidate, repoTarget(req.Repo), detail, g.needStored("invalidate", req.Repo, auth.Write),
		func() (admin.InvalidateResult, error) { return g.inner.Invalidate(ctx, req) },
		func(r admin.InvalidateResult) map[string]any { return map[string]any{"invalidated": r.Invalidated} })
}

func (g *guarded) Cleanup(ctx context.Context, reason string) (admin.CleanupResult, error) {
	var denied error
	if !g.s.Rights(g.c.Principal).Admin() {
		denied = forbidden("%s does not have the admin right a cleanup run needs", g.c.Principal.Name)
	}
	return audited(ctx, g, audit.ActionCleanupRun, "", map[string]any{"reason": reason}, denied,
		func() (admin.CleanupResult, error) { return g.inner.Cleanup(ctx, reason) },
		func(admin.CleanupResult) map[string]any { return nil })
}

// audited runs a mutating operation: refused with a record when denied is
// set, refused before it runs when its record cannot be written, and
// recorded again, failed, when it fails.
func audited[R any](ctx context.Context, g *guarded, action, target string, detail map[string]any, denied error,
	run func() (R, error), done func(R) map[string]any) (R, error) {
	var zero R
	if denied != nil {
		return zero, g.s.refuse(ctx, g.c, action, target, detail, denied)
	}
	if err := g.s.log.Write(ctx, g.s.record(g.c, action, target, audit.ResultOK, detail)); err != nil {
		return zero, fmt.Errorf("%w: %v", ErrAuditUnavailable, err)
	}
	res, err := run()
	if err != nil {
		d := map[string]any{}
		for k, v := range detail {
			d[k] = v
		}
		for k, v := range done(res) {
			d[k] = v
		}
		d["error"] = err.Error()
		_ = g.s.log.Write(context.WithoutCancel(ctx), g.s.record(g.c, action, target, audit.ResultFailed, d))
	}
	return res, err
}
