package workers

import (
	"context"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// The housekeeping of the auth step (auth spec §4.3, §8.4): the tokens'
// last uses written from memory every minute, the tokens that expire looked
// at every hour, and the audit files older than auth.audit_keep_days
// deleted every night.

// The schedules of the auth workers, variables for the same reason as the
// others.
var (
	tokenUsesEvery = time.Minute
	expiryEvery    = time.Hour
	pruneEvery     = time.Minute
)

// TokenUses writes the last uses a store noted in memory to its records
// (ruling 7); the auth store satisfies it.
type TokenUses interface {
	FlushTokenUses(ctx context.Context) error
}

// TokenExpiry is authz as the expiry worker and the tokens gauge use it:
// ExpireTokens writes token.expire for the tokens that have expired and
// returns those that will within seven days; Snapshot is what the gauge
// counts.
type TokenExpiry interface {
	ExpireTokens(ctx context.Context) ([]auth.Token, error)
	Snapshot() *auth.Snapshot
}

// AuditLog is the audit log as the workers use it (spec §8.4): Prune
// deletes the files older than auth.audit_keep_days and audits the deletion;
// Write records a cleanup pass nobody asked for (cleanupRecord).
type AuditLog interface {
	Prune(now time.Time) error
	Write(ctx context.Context, r audit.Record) error
}

// cleanupRecord writes cleanup.run by system for a pass the workers started
// themselves, nightly or for the disk (spec §8.2, fix wave M3), with what
// it did. The admin API's pass is authz's to record, before it runs. This
// one is written after the pass and best effort, unlike the fail-closed
// record of a requested run: the cache is disposable, nothing here changes
// who can read what, and a full disk, when the log cannot be written, is
// exactly when the disk pass must not be stopped. A disk pass that deleted
// nothing and failed nothing is not recorded: the watch may run every
// minute while the disk stays low.
func (w *Workers) cleanupRecord(ctx context.Context, rep Report, err error) {
	if w.deps.Audit == nil || rep.Reason == ReasonAdmin || rep.Reason != ReasonNightly && rep.Deleted == 0 && err == nil {
		return
	}
	r := audit.Record{Actor: auth.SystemName, ActorKind: string(auth.KindSystem), Via: audit.ViaSystem,
		Action: audit.ActionCleanupRun, Result: audit.ResultOK,
		Detail: map[string]any{"reason": rep.Reason, "deleted": rep.Deleted, "bytes": rep.Bytes, "failed": rep.Failed}}
	if err != nil {
		r.Result, r.Detail["error"] = audit.ResultFailed, err.Error()
	}
	if werr := w.deps.Audit.Write(context.WithoutCancel(ctx), r); werr != nil {
		w.log.Warn("a cleanup pass could not be audited", "reason", rep.Reason, "deleted", rep.Deleted, "err", werr)
	}
}

// startAuth starts the loops whose dependency is there. Each is optional,
// so that the tests of the other workers, and an instance built without the
// auth step, need none of them.
func (w *Workers) startAuth() {
	if w.deps.TokenUses != nil {
		w.every(tokenUsesEvery, false, func(ctx context.Context) {
			w.report("token uses", w.deps.TokenUses.FlushTokenUses(ctx))
		})
	}
	if w.deps.Tokens != nil {
		// At start too: an instance restarted every night still raises the
		// day's events, which the ring of the process before took with it.
		w.every(expiryEvery, true, func(ctx context.Context) { w.report("token expiry", w.CheckTokens(ctx)) })
	}
	if w.deps.Audit != nil {
		w.every(pruneEvery, false, w.prunePass)
	}
}

// CheckTokens is the hourly expiry pass: authz writes token.expire for every
// token that has crossed its expiry, and each token that expires within
// seven days raises one event a day, for the admins (the id and the owner
// are not the public page's).
func (w *Workers) CheckTokens(ctx context.Context) error {
	soon, err := w.deps.Tokens.ExpireTokens(ctx)
	if err != nil {
		return err
	}
	today := w.clock.Now().UTC().Format(time.DateOnly)
	w.expiry.mu.Lock()
	defer w.expiry.mu.Unlock()
	seen := make(map[string]string, len(soon))
	for _, t := range soon {
		seen[t.ID] = today
		if w.expiry.raised[t.ID] == today {
			continue
		}
		w.deps.Events.Add(metrics.Event{Level: "warn", AdminOnly: true, Message: fmt.Sprintf(
			"token %s of %s expires on %s", t.ID, t.Owner, t.ExpiresAt.UTC().Format(time.DateOnly))})
	}
	// Only the tokens still expiring are remembered: one revoked or renewed
	// meanwhile leaves the table with this pass.
	w.expiry.raised = seen
	return nil
}

// prunePass runs the nightly prune at cleanup.at, the hour an operator chose
// for the night's deletions.
func (w *Workers) prunePass(context.Context) {
	now := w.clock.Now()
	w.due.mu.Lock()
	last := w.due.prune
	w.due.mu.Unlock()
	if !due(now, last, w.deps.Config.Cleanup.At) {
		return
	}
	w.report("audit prune", w.deps.Audit.Prune(now))
	// A prune that failed is not retried every minute: it has written its
	// own record or its error, and the next night tries again.
	w.due.mu.Lock()
	w.due.prune = now
	w.due.mu.Unlock()
}

// registerAuthMetrics registers kissmirror_tokens{state} (spec §6.7),
// counted from the snapshot at every scrape: a few thousand tokens are
// counted in microseconds, and a figure computed when it is read is never
// stale.
func (w *Workers) registerAuthMetrics() {
	if w.deps.Tokens == nil {
		return
	}
	states := []string{auth.TokenActive, auth.TokenExpiring, auth.TokenExpired, auth.TokenRevoked}
	w.deps.Registry.Func("kissmirror_tokens", "Tokens by state: active, expiring within 14 days, expired, revoked.", "gauge",
		[]string{"state"}, func() []metrics.Sample {
			counts := map[string]float64{}
			if snap := w.deps.Tokens.Snapshot(); snap != nil {
				now := w.clock.Now()
				for _, t := range snap.Tokens() {
					counts[t.State(now)]++
				}
			}
			out := make([]metrics.Sample, 0, len(states))
			for _, s := range states {
				out = append(out, metrics.Sample{Labels: []string{s}, Value: counts[s]})
			}
			return out
		})
}
