package workers

import (
	"context"
	"errors"
	"fmt"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
)

// Retention in the cleanup pass (hosted spec §9.4, Plan P ruling R17 as
// amended by review M4): the nightly pass applies the retention rules of
// every hosted repo after the three cleanup rules, under the same one-pass
// lock. No other pass does: one for a full disk or for max_size, since
// retention frees no room on purpose and must not run every minute the disk
// is low, and not `kissmirror admin cleanup` either, which is cleanup only.
// Retention by hand is RunRetention, the pass of one repo that `kissmirror
// retention run` asks for: after its plan, past the safety valve only when
// confirmed, audited as the admin who asked.

// RetentionSummary is what retention did to one repo within a cleanup pass.
// Error is the error that stopped it, if any; the other repos still ran.
type RetentionSummary struct {
	hosted.RetentionReport
	Error string `json:"error,omitempty"`
	// Note says why a repo with rules had no pass: "skipped: read_only",
	// a repo that read_only freezes (review I6), which is not audited.
	Note string `json:"note,omitempty"`
}

// NoteReadOnly is the Note of a read-only repo's summary.
const NoteReadOnly = "skipped: read_only"

// ErrNotHosted is a retention run asked for a repo that is not a configured
// hosted repo.
var ErrNotHosted = errors.New("workers: not a hosted repo")

// ErrNoHosted is a retention run on workers built without the hosted
// service.
var ErrNoHosted = errors.New("workers: retention needs the hosted service")

// systemCaller is who retention deletes as when nobody asked: the system,
// via system, like the cleanup record (auth spec §8.2).
var systemCaller = authz.Caller{Principal: auth.System, Via: audit.ViaSystem}

// retains reports whether a cleanup pass of that reason runs retention: the
// nightly one only (review M4).
func retains(reason string) bool { return reason == ReasonNightly }

// runRetention applies retention to every hosted repo with rules, as the
// system, and adds what it did to the report. It runs under cleanupSem, with
// the stamps just flushed, so that keep_if_used_days sees the last reads.
// A repo whose pass fails is logged and the next one runs; a context that
// ends stops them all.
func (w *Workers) runRetention(ctx context.Context, p *pass) error {
	if w.deps.Hosted == nil {
		return nil
	}
	for _, repo := range w.deps.Config.Repos {
		// A hosted oci repo runs its blob collection with or without rules
		// (Plan S ruling S6).
		if !repo.Hosted() || len(repo.Retention) == 0 && repo.Format != config.FormatOCI {
			continue
		}
		if repo.ReadOnly {
			// Frozen with the rest of the repo's writes (review I6).
			p.rep.Retention = append(p.rep.Retention, RetentionSummary{
				RetentionReport: hosted.RetentionReport{Repo: repo.Name}, Note: NoteReadOnly})
			continue
		}
		rep, err := w.deps.Hosted.Run(ctx, systemCaller, repo, false)
		s := RetentionSummary{RetentionReport: rep}
		if err != nil {
			if ctx.Err() != nil {
				p.rep.Retention = append(p.rep.Retention, s)
				return ctx.Err()
			}
			s.Error = err.Error()
			w.log.Warn("a retention pass failed", "repo", repo.Name, "err", err)
		}
		p.rep.Retention = append(p.rep.Retention, s)
	}
	return nil
}

// RunRetention runs one retention pass over a hosted repo now (`kissmirror
// retention run`), as c, under the cleanup pass's lock so that it never
// races the nightly one. confirm runs a pass the safety valve would stop.
// The index must describe the store (ErrIndexNotReady): a plan made from a
// partial index keeps what it does not see, but a pass is refused anyway,
// like cleanup.
func (w *Workers) RunRetention(ctx context.Context, c authz.Caller, repoName string, confirm bool) (hosted.RetentionReport, error) {
	repo := w.deps.Config.Repo(repoName)
	if repo == nil || !repo.Hosted() {
		return hosted.RetentionReport{Repo: repoName}, fmt.Errorf("%w: %s", ErrNotHosted, repoName)
	}
	if w.deps.Hosted == nil {
		return hosted.RetentionReport{Repo: repoName}, ErrNoHosted
	}
	select {
	case w.cleanupSem <- struct{}{}:
		defer func() { <-w.cleanupSem }()
	case <-ctx.Done():
		return hosted.RetentionReport{Repo: repoName}, ctx.Err()
	}
	// The hosted rows must describe the store too: a pass refuses while a
	// failed hosted write waits for its resync (Plan Q final review I2).
	if !w.deps.Index.Ready() || w.deps.Index.HostedStale() {
		return hosted.RetentionReport{Repo: repoName}, ErrIndexNotReady
	}
	w.report("stamps", w.FlushStamps())
	return w.deps.Hosted.Run(ctx, c, repo, confirm)
}
