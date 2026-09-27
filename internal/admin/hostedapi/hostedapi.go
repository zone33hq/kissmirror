// Package hostedapi is the operators' side of hosted repositories (hosted
// spec §7.1, §9.3 to §9.5, §11): retention plans and runs, holds and
// releases, tombstone removals, reconcile and accept-missing. Ops checks the
// admin right through authz and calls the hosted service and the workers,
// which audit what they change; Handler serves Ops on the admin socket for
// `kissmirror retention`, `hold`, `release`, `tombstone` and `admin
// reconcile`, and the admin UI calls Ops with the session's caller.
//
// It is a package of its own because it needs authz, the hosted service and
// the workers together, which neither package admin (imported by authz) nor
// authapi (which knows nothing of the store) may import.
package hostedapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/workers"
)

// Paths of the endpoints, which the CLI names too. Every one is a POST with
// a JSON body, the plan included: it names a repo, and the socket's POSTs
// are the ones a browser tab cannot send (admin.Guard).
const (
	PathRetentionPlan   = "/hosted/retention/plan"
	PathRetentionRun    = "/hosted/retention/run"
	PathHold            = "/hosted/hold"
	PathRelease         = "/hosted/release"
	PathTombstoneRemove = "/hosted/tombstone/remove"
	PathReconcile       = "/reconcile"
)

// Workers is what Ops needs of the workers: a retention pass of one repo and
// a reconcile pass, each under the workers' own locks. *workers.Workers
// implements it.
type Workers interface {
	RunRetention(ctx context.Context, c authz.Caller, repo string, confirm bool) (hosted.RetentionReport, error)
	RunReconcile(ctx context.Context) (workers.ReconcileReport, error)
}

var _ Workers = (*workers.Workers)(nil)

// Ops are the operations of hosted repos as a caller may use them: each
// needs the admin right (hosted spec §7.1), which authz checks, auditing a
// refused change; the hosted service audits the change itself, fail closed.
type Ops struct {
	Authz   *authz.Service
	Hosted  *hosted.Service
	Workers Workers
	Config  *config.Config
}

// ErrNotHosted is a request naming a repo that is not a configured hosted
// repo. It wraps admin.ErrInvalid: the API answers it 400.
var ErrNotHosted = fmt.Errorf("%w: not a hosted repo", admin.ErrInvalid)

// repo checks the admin right, audited under action when it is set, and
// returns the configured hosted repo of that name.
func (o *Ops) repo(ctx context.Context, c authz.Caller, action, name string) (*config.Repo, error) {
	if err := o.Authz.RequireAdmin(ctx, c, action, name); err != nil {
		return nil, err
	}
	r := o.Config.Repo(name)
	if r == nil || !r.Hosted() {
		return nil, fmt.Errorf("%w: %q", ErrNotHosted, name)
	}
	return r, nil
}

// Repos are the configured hosted repos, in the configuration's order.
func (o *Ops) Repos() []*config.Repo {
	var out []*config.Repo
	for _, r := range o.Config.Repos {
		if r.Hosted() {
			out = append(out, r)
		}
	}
	return out
}

// Plan is the dry run of a repo's next retention pass (hosted spec §9.4).
func (o *Ops) Plan(ctx context.Context, c authz.Caller, repo string) (hosted.RetentionPlan, error) {
	r, err := o.repo(ctx, c, "", repo)
	if err != nil {
		return hosted.RetentionPlan{}, err
	}
	return o.Hosted.Plan(ctx, r)
}

// Run is a retention pass of a repo now, as c; confirm runs one the safety
// valve would stop.
func (o *Ops) Run(ctx context.Context, c authz.Caller, repo string, confirm bool) (hosted.RetentionReport, error) {
	if _, err := o.repo(ctx, c, audit.ActionRetentionPass, repo); err != nil {
		return hosted.RetentionReport{Repo: repo}, err
	}
	return o.Workers.RunRetention(ctx, c, repo, confirm)
}

// Hold exempts a unit from retention (hosted spec §9.5).
func (o *Ops) Hold(ctx context.Context, c authz.Caller, repo, unit, reason string) error {
	r, err := o.repo(ctx, c, audit.ActionHold, repo)
	if err != nil {
		return err
	}
	return o.Hosted.Hold(ctx, c, r, unit, reason)
}

// Release lifts a unit's hold.
func (o *Ops) Release(ctx context.Context, c authz.Caller, repo, unit string) error {
	r, err := o.repo(ctx, c, audit.ActionRelease, repo)
	if err != nil {
		return err
	}
	return o.Hosted.Release(ctx, c, r, unit)
}

// RemoveTombstone frees a deleted key for reuse (hosted spec §9.3).
func (o *Ops) RemoveTombstone(ctx context.Context, c authz.Caller, repo, key string) error {
	r, err := o.repo(ctx, c, audit.ActionTombstoneRemove, repo)
	if err != nil {
		return err
	}
	return o.Hosted.RemoveTombstone(ctx, c, r, key)
}

// Reconcile runs a reconcile pass now (hosted spec §11): what it reports as
// lost in hosted repos it keeps.
func (o *Ops) Reconcile(ctx context.Context, c authz.Caller) (workers.ReconcileReport, error) {
	if err := o.Authz.RequireAdmin(ctx, c, "", ""); err != nil {
		return workers.ReconcileReport{}, err
	}
	return o.Workers.RunReconcile(ctx)
}

// AcceptMissing removes what reconcile reported as lost in a hosted repo.
func (o *Ops) AcceptMissing(ctx context.Context, c authz.Caller, repo string) (hosted.AcceptReport, error) {
	r, err := o.repo(ctx, c, audit.ActionReconcileAcceptMissing, repo)
	if err != nil {
		return hosted.AcceptReport{Repo: repo}, err
	}
	return o.Hosted.AcceptMissing(ctx, c, r)
}

// Status is the HTTP status of an error of Ops, for the API and the admin
// UI: a refusal 403, a request to correct 400, nothing there 404, a unit not
// held, one whose sidecar cannot be read or a reconcile pass already running 409, and 503 when the audit log cannot be written (nothing was
// changed) or the index is being built.
func Status(err error) int {
	switch {
	case errors.Is(err, authz.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, admin.ErrInvalid), errors.Is(err, hosted.ErrInvalid), errors.Is(err, hosted.ErrNoSource):
		return http.StatusBadRequest
	case errors.Is(err, hosted.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, hosted.ErrNotHeld), errors.Is(err, workers.ErrReconcileRunning), errors.Is(err, hosted.ErrUnreadable):
		return http.StatusConflict
	case errors.Is(err, hosted.ErrUnaudited), errors.Is(err, authz.ErrAuditUnavailable),
		errors.Is(err, hosted.ErrIndexNotReady), errors.Is(err, workers.ErrIndexNotReady):
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// RepoRequest names a hosted repo: a plan, a run (Confirm past the safety
// valve), accept-missing.
type RepoRequest struct {
	Repo    string `json:"repo"`
	Confirm bool   `json:"confirm,omitempty"`
}

// HoldRequest holds (Reason required) or releases a unit.
type HoldRequest struct {
	Repo   string `json:"repo"`
	Unit   string `json:"unit"`
	Reason string `json:"reason,omitempty"`
}

// TombstoneRequest names the tombstone of a key.
type TombstoneRequest struct {
	Repo string `json:"repo"`
	Key  string `json:"key"`
}

// ReconcileRequest runs a reconcile pass, or, with AcceptMissing naming a
// hosted repo, accepts its losses instead.
type ReconcileRequest struct {
	AcceptMissing string `json:"accept_missing,omitempty"`
}

// ReconcileResult is the answer of PathReconcile: the pass's report, or what
// accept-missing removed.
type ReconcileResult struct {
	Reconcile *workers.ReconcileReport `json:"reconcile,omitempty"`
	Accepted  *hosted.AcceptReport     `json:"accepted,omitempty"`
}

// Handler serves Ops on the admin socket. The caller is the request's
// (authapi puts root there, via cli).
func Handler(o *Ops, cfg *config.Config) http.Handler {
	mux := http.NewServeMux()
	route := func(path string, h http.HandlerFunc) {
		mux.Handle(path, admin.Guard(cfg, path, http.MethodPost, h))
	}
	route(PathRetentionPlan, func(w http.ResponseWriter, r *http.Request) {
		var req RepoRequest
		if admin.Decode(w, r, &req) {
			p, err := o.Plan(r.Context(), caller(r), req.Repo)
			answer(w, p, err)
		}
	})
	route(PathRetentionRun, func(w http.ResponseWriter, r *http.Request) {
		var req RepoRequest
		if admin.Decode(w, r, &req) {
			rep, err := o.Run(r.Context(), caller(r), req.Repo, req.Confirm)
			answer(w, rep, err)
		}
	})
	route(PathHold, func(w http.ResponseWriter, r *http.Request) {
		var req HoldRequest
		if admin.Decode(w, r, &req) {
			answer(w, req, o.Hold(r.Context(), caller(r), req.Repo, req.Unit, req.Reason))
		}
	})
	route(PathRelease, func(w http.ResponseWriter, r *http.Request) {
		var req HoldRequest
		if admin.Decode(w, r, &req) {
			answer(w, req, o.Release(r.Context(), caller(r), req.Repo, req.Unit))
		}
	})
	route(PathTombstoneRemove, func(w http.ResponseWriter, r *http.Request) {
		var req TombstoneRequest
		if admin.Decode(w, r, &req) {
			answer(w, req, o.RemoveTombstone(r.Context(), caller(r), req.Repo, req.Key))
		}
	})
	route(PathReconcile, func(w http.ResponseWriter, r *http.Request) {
		var req ReconcileRequest
		if !admin.Decode(w, r, &req) {
			return
		}
		if req.AcceptMissing != "" {
			rep, err := o.AcceptMissing(r.Context(), caller(r), req.AcceptMissing)
			answer(w, ReconcileResult{Accepted: &rep}, err)
			return
		}
		rep, err := o.Reconcile(r.Context(), caller(r))
		answer(w, ReconcileResult{Reconcile: &rep}, err)
	})
	return mux
}

// Paths are the paths Handler serves, for the socket's router.
func Paths() []string {
	return []string{PathRetentionPlan, PathRetentionRun, PathHold, PathRelease, PathTombstoneRemove, PathReconcile}
}

func caller(r *http.Request) authz.Caller {
	c, _ := authz.CallerFrom(r.Context())
	return c
}

// answer writes v, or the error with its status and its sentence.
func answer(w http.ResponseWriter, v any, err error) {
	if err != nil {
		admin.Fail(w, Status(err), err.Error())
		return
	}
	admin.WriteJSON(w, http.StatusOK, v)
}
