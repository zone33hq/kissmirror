// Package hostedapi is the operators' side of hosted repositories (hosted
// spec §7.1, §8.2, §9.3 to §9.5, §11): retention plans and runs, holds and
// releases, yanks and unyanks, deletes of a pypi release, tombstone
// removals, reconcile and accept-missing. An npm repo's unit, a version, is
// named <package>@<version> (Plan R ruling R13); its deprecations, dist-tags
// and unpublishes are the clients' (npm deprecate, dist-tag, unpublish), so
// no endpoint here does them. An oci repo's unit is a tag,
// <image>:<tag>, or a manifest by its digest, <image>@sha256:<hex> (Plan S
// ruling S12); its pushes, tags and client deletes are the clients', and
// the one oci operation here is an admin's delete of a unit (`kissmirror
// oci delete`), which removes an immutable tag too (ruling S27). Ops
// checks the admin right
// through authz and calls the hosted service and the workers, which audit
// what they change; Handler serves Ops on the admin socket for `kissmirror
// retention`, `hold`, `release`, `pypi yank`, `unyank` and `delete`,
// `oci delete`, `tombstone` and `admin reconcile`, and the admin UI calls Ops with the
// session's caller.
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
	"strings"

	"github.com/zone33hq/kissmirror/internal/admin"
	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format/oci"
	"github.com/zone33hq/kissmirror/internal/format/pypi"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/semver"
	"github.com/zone33hq/kissmirror/internal/workers"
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
	PathYank            = "/hosted/pypi/yank"
	PathUnyank          = "/hosted/pypi/unyank"
	PathPyPIDelete      = "/hosted/pypi/delete"
	PathOCIDelete       = "/hosted/oci/delete"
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

// Hold exempts a unit from retention (hosted spec §9.5). A unit of a pypi
// repo is named "<project>==<version>", one of an npm repo
// "<package>@<version>" (Plan R ruling R13), and may be written as a person
// types it: it is normalised first (unitName).
func (o *Ops) Hold(ctx context.Context, c authz.Caller, repo, unit, reason string) error {
	_, err := o.HoldUnit(ctx, c, repo, unit, reason)
	return err
}

// HoldUnit is Hold, and returns the manifest an oci repo's tag held, the
// one it points to now, <image>@sha256:<hex> (Plan S ruling S96); "" for
// any other unit, which holds itself.
func (o *Ops) HoldUnit(ctx context.Context, c authz.Caller, repo, unit, reason string) (string, error) {
	r, err := o.repo(ctx, c, audit.ActionHold, repo)
	if err != nil {
		return "", err
	}
	if unit, err = unitName(r, unit); err != nil {
		return "", err
	}
	held, err := o.Hosted.HoldUnit(ctx, c, r, unit, reason)
	if held == unit {
		held = ""
	}
	return held, err
}

// Release lifts a unit's hold.
func (o *Ops) Release(ctx context.Context, c authz.Caller, repo, unit string) error {
	r, err := o.repo(ctx, c, audit.ActionRelease, repo)
	if err != nil {
		return err
	}
	if unit, err = unitName(r, unit); err != nil {
		return err
	}
	return o.Hosted.Release(ctx, c, r, unit)
}

// Yank marks every file of a version of a hosted pypi repo yanked (hosted
// spec §8.2, PEP 592, Plan Q ruling Q13): pip and uv skip it unless it is
// pinned with ==. reason is optional, one line. It returns the unit's name,
// "<project>==<version>" normalised, which the answer names.
func (o *Ops) Yank(ctx context.Context, c authz.Caller, repo, project, version, reason string) (string, error) {
	r, err := o.repo(ctx, c, audit.ActionYank, repo)
	if err != nil {
		return "", err
	}
	if err := yankable(r); err != nil {
		return "", err
	}
	unit, err := pypiUnit(project, version)
	if err != nil {
		return "", err
	}
	return unit, o.Hosted.Yank(ctx, c, r, unit, reason)
}

// Unyank clears the yank of a version of a hosted pypi repo.
func (o *Ops) Unyank(ctx context.Context, c authz.Caller, repo, project, version string) (string, error) {
	r, err := o.repo(ctx, c, audit.ActionUnyank, repo)
	if err != nil {
		return "", err
	}
	if err := yankable(r); err != nil {
		return "", err
	}
	unit, err := pypiUnit(project, version)
	if err != nil {
		return "", err
	}
	return unit, o.Hosted.Unyank(ctx, c, r, unit)
}

// DeleteRelease deletes every file of a release of a hosted pypi repo, and
// leaves their tombstones, so that no name of them is published again
// (hosted spec §9.3, Plan Q ruling Q33): `kissmirror pypi delete`, the
// operator's delete of a whole release, which a client deletes a file at a
// time. The admin right is checked as for every operation here; the hosted
// service audits the delete of each file. It returns the release's unit and
// how many files went.
func (o *Ops) DeleteRelease(ctx context.Context, c authz.Caller, repo, project, version string) (DeleteResult, error) {
	res := DeleteResult{Repo: repo}
	r, err := o.repo(ctx, c, audit.ActionDelete, repo)
	if err != nil {
		return res, err
	}
	switch r.Format {
	case config.FormatPyPI:
	case config.FormatNPM:
		// An npm version is one tarball, which a client with the delete
		// right removes (Plan R ruling R13): there is no admin command for
		// it, and the operator is told which one does it.
		return res, fmt.Errorf("%w: only the releases of a pypi repo are deleted whole; an npm version is deleted by "+
			"npm unpublish <package>@<version> with a token that has the delete right on %s", admin.ErrInvalid, repo)
	case config.FormatOCI:
		return res, fmt.Errorf("%w: only the releases of a pypi repo are deleted whole; a unit of an oci repo is deleted by "+
			"kissmirror oci delete %s <image>:<tag> (or <image>@sha256:<hex>)", admin.ErrInvalid, repo)
	default:
		return res, fmt.Errorf("%w: only the releases of a pypi repo are deleted whole, and %s is a %s repo", admin.ErrInvalid, repo, r.Format)
	}
	if res.Unit, err = pypiUnit(project, version); err != nil {
		return res, err
	}
	res.Files, err = o.Hosted.DeleteUnit(ctx, c, r, res.Unit)
	if err != nil && res.Files > 0 {
		// The answer of a failure carries only its error, which is all
		// `kissmirror pypi delete` prints: it says what went (Plan Q final
		// review M7). The error's kind, and so its status, is kept.
		files := fmt.Sprintf("%d of the release's files were", res.Files)
		if res.Files == 1 {
			files = "1 of the release's files was"
		}
		err = fmt.Errorf("%w (%s deleted before it stopped: run the delete again to finish it)", err, files)
	}
	return res, err
}

// maxProject bounds a project name as a request gives it: a project is part
// of every file name of its distributions, which the pypi format bounds.
const maxProject = pypi.MaxFilename

// pypiUnit is the unit of a PyPI version as the hosted service names it
// (Plan Q rulings Q5, Q29, Q37): the project PEP 503 normalised, the
// version its release key (PEP 440 normalised, trailing ".0" segments
// dropped down to two), so that `yank libs Demo_Pkg 1.0.0.post0` finds the
// unit the plan lists as demo-pkg==1.0.post0. A project that is not a PEP
// 508 name or a version that is not a PEP 440 one is a request to correct.
func pypiUnit(project, version string) (string, error) {
	project = strings.TrimSpace(project)
	if !validProject(project) {
		return "", fmt.Errorf("%w: %q is not a project name (letters, digits, '.', '_' and '-', a letter or a digit at each end, at most %d bytes)",
			admin.ErrInvalid, project, maxProject)
	}
	v, err := pypi.NormalizeVersion(version)
	if err != nil {
		return "", fmt.Errorf("%w: %s", admin.ErrInvalid, strings.TrimPrefix(err.Error(), "pypi: "))
	}
	return hosted.PyPIUnit(pypi.Normalize(project), v), nil
}

// validProject reports whether s is a project name by PEP 508: ASCII
// letters, digits, '.', '_' and '-', beginning and ending with a letter or a
// digit.
func validProject(s string) bool {
	if s == "" || len(s) > maxProject {
		return false
	}
	alnum := func(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' }
	for i := 0; i < len(s); i++ {
		if c := s[i]; !alnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return alnum(s[0]) && alnum(s[len(s)-1])
}

// yankable refuses a yank or an unyank of a repo whose versions are not
// yanked: an npm version is deprecated instead, by a client at the write
// level (Plan R ruling R10), which the refusal names.
func yankable(r *config.Repo) error {
	switch r.Format {
	case config.FormatNPM:
		return fmt.Errorf("%w: only the versions of a pypi repo are yanked; an npm version is deprecated by "+
			"npm deprecate <package>@<version> <message> with a token that has the write right on %s", admin.ErrInvalid, r.Name)
	case config.FormatOCI:
		// An oci repo has no yank: what a pull finds is its tags, which
		// the clients move and remove (Plan S ruling S14).
		return fmt.Errorf("%w: only the versions of a pypi repo are yanked; an oci repo has no yank: a tag is moved by a push "+
			"(docker push, crane tag) with the write right on %s, removed by crane delete <image>:<tag> with the delete right, "+
			"and an admin deletes a unit by kissmirror oci delete %s <image>:<tag>", admin.ErrInvalid, r.Name, r.Name)
	}
	return nil
}

// unitName is the unit name a hold or a release gives, normalised for a
// pypi repo, whose units are "<project>==<version>", and for an npm repo,
// whose units are "<package>@<version>", checked for an oci repo, whose
// units are "<image>:<tag>" and "<image>@sha256:<hex>"; a raw repo's unit, a
// path, is its own name.
func unitName(r *config.Repo, unit string) (string, error) {
	switch r.Format {
	case config.FormatPyPI:
		project, version, ok := strings.Cut(unit, "==")
		if !ok {
			return "", fmt.Errorf("%w: %q is not a unit of a pypi repo, which is named <project>==<version>", admin.ErrInvalid, unit)
		}
		return pypiUnit(project, version)
	case config.FormatNPM:
		return npmUnit(unit)
	case config.FormatOCI:
		return ociUnit(unit)
	}
	return unit, nil
}

// maxNPMUnit bounds an npm unit as a request gives it: a package name of
// at most 214 bytes, "@", and a version npm bounds.
const maxNPMUnit = 214 + 1 + semver.MaxLength

// npmUnit is the unit of an npm version as the hosted service names it
// (Plan R ruling R13): <package>@<version>, split at the last "@" so that a
// scope stays whole (@corp/lib@1.2.3), the version cleaned as npm cleans
// one (surrounding space, a leading "v" or "=" dropped, as `npm view` and
// `npm deprecate` take it), so that `hold js @corp/lib@v1.2.3` finds the
// unit the plan lists as @corp/lib@1.2.3. The package's case is kept: npm
// folds no name, and a hosted package's name is lower case already (ruling
// R2), so another spelling is another package, which is not there. What is
// not a unit, or a version that is not SemVer, is a request to correct.
func npmUnit(unit string) (string, error) {
	unit = strings.TrimSpace(unit)
	if len(unit) > maxNPMUnit {
		return "", fmt.Errorf("%w: the unit is longer than %d bytes", admin.ErrInvalid, maxNPMUnit)
	}
	pkg, version, ok := hosted.SplitNPMUnit(unit)
	if !ok {
		return "", fmt.Errorf("%w: %q is not a unit of an npm repo, which is named <package>@<version> (demo@1.2.3, @corp/lib@1.2.3)",
			admin.ErrInvalid, unit)
	}
	v, ok := semver.Clean(version)
	if !ok {
		return "", fmt.Errorf("%w: %q is not a semver version (%s)", admin.ErrInvalid, version, unit)
	}
	return hosted.NPMUnit(pkg, v), nil
}

// DeleteOCI deletes a unit of a hosted oci repo as an admin (Plan S
// rulings S12, S27, S28): a tag unit, <image>:<tag>, loses its tag, then
// its manifest when no other tag, no index of the image and no subject
// keeps it; a manifest by its digest, <image>@sha256:<hex>, loses its tags,
// then goes, refused when it is held or an index of the image lists it.
// Each manifest goes with the child manifests and referrers nothing else
// keeps. immutable_tags does not stop it: it is how an immutable tag is
// removed, which a client cannot do. Nothing leaves a tombstone (ruling
// S2), and the layers go at the blob collection of a later pass (ruling
// S6). The hosted service audits each tag and each manifest, fail closed.
// It returns the unit and how many manifests went.
func (o *Ops) DeleteOCI(ctx context.Context, c authz.Caller, repo, unit string) (OCIDeleteResult, error) {
	res := OCIDeleteResult{Repo: repo}
	r, err := o.repo(ctx, c, audit.ActionDelete, repo)
	if err != nil {
		return res, err
	}
	if r.Format != config.FormatOCI {
		what := "a pypi release is deleted by kissmirror pypi delete"
		switch r.Format {
		case config.FormatNPM:
			what = "an npm version is deleted by npm unpublish <package>@<version> with a token that has the delete right"
		case config.FormatRaw:
			what = "a raw file is deleted by an HTTP DELETE of its URL with a token that has the delete right"
		}
		return res, fmt.Errorf("%w: %s is a %s repo, not an oci one: %s", admin.ErrInvalid, repo, r.Format, what)
	}
	if res.Unit, err = ociUnit(unit); err != nil {
		return res, err
	}
	res.Manifests, err = o.Hosted.DeleteUnit(ctx, c, r, res.Unit)
	if err != nil && res.Manifests > 0 {
		// As for a pypi release (Plan Q final review M7): the answer of a
		// failure carries only its error, which says what went.
		err = fmt.Errorf("%w (%d manifests were deleted before it stopped: run the delete again to finish it)", err, res.Manifests)
	}
	return res, err
}

// maxOCIUnit bounds an oci unit as a request gives it: an image name of at
// most 255 bytes, then ":" and a tag of at most 128 bytes, or "@" and a
// digest of 71.
const maxOCIUnit = 255 + 1 + 128

// ociUnitForm is the unit's form an error names, with examples.
const ociUnitForm = "an oci unit is <image>:<tag> or <image>@sha256:<hex> (app:1.2, team/app@sha256:<64 hex digits>)"

// ociUnit checks the unit of an oci repo as the hosted service names it
// (Plan S ruling S12): <image>:<tag> or <image>@sha256:<hex>, the image by
// the rules of a push's name (oci.CheckPushName: lower case, no segment
// ending in .json), the tag by the distribution grammar, the digest sha256
// with 64 lower-case hexadecimal digits. Only surrounding space is dropped:
// nothing else is folded or rewritten, as a push folds nothing (Plan S
// ruling S34), so that the unit named is the one the plan lists, and the
// error says which part is wrong.
func ociUnit(unit string) (string, error) {
	unit = strings.TrimSpace(unit)
	if len(unit) > maxOCIUnit {
		return "", fmt.Errorf("%w: the unit is longer than %d bytes", admin.ErrInvalid, maxOCIUnit)
	}
	if _, _, _, ok := hosted.SplitOCIUnit(unit); ok {
		return unit, nil
	}
	i, digest := strings.IndexByte(unit, '@'), true
	if i < 0 {
		i, digest = strings.IndexByte(unit, ':'), false
	}
	switch {
	case i < 0:
		return "", fmt.Errorf("%w: %q is not a unit of an oci repo: %s", admin.ErrInvalid, unit, ociUnitForm)
	case oci.CheckPushName(unit[:i]) != nil:
		return "", fmt.Errorf("%w: %q is not an image name (lower-case letters and digits, joined by '.', '_', '__' or '-', "+
			"segments of at most 250 bytes separated by '/', none ending in .json): %s", admin.ErrInvalid, unit[:i], ociUnitForm)
	case digest && !strings.HasPrefix(unit[i+1:], "sha256:"):
		return "", fmt.Errorf("%w: %q is not a sha256 digest: only sha256 digests are supported; %s", admin.ErrInvalid, unit[i+1:], ociUnitForm)
	case digest:
		return "", fmt.Errorf("%w: %q is not a digest (sha256: and 64 lower-case hexadecimal digits): %s", admin.ErrInvalid, unit[i+1:], ociUnitForm)
	}
	if _, _, _, ok := hosted.SplitOCIUnit("a:" + unit[i+1:]); ok {
		// The tag is one, and the push's rules took the image the hosted
		// service refuses: the two grammars differ (Plan S ruling S44).
		return "", fmt.Errorf("%w: %q is not a unit of an oci repo: %s", admin.ErrInvalid, unit, ociUnitForm)
	}
	return "", fmt.Errorf("%w: %q is not a tag (letters, digits, '_', '.' and '-', not starting with '.' or '-', at most 128 bytes): %s",
		admin.ErrInvalid, unit[i+1:], ociUnitForm)
}

// RemoveTombstone frees a deleted key for reuse (hosted spec §9.3). The
// tombstone of an npm version is named by its key (a path with "/-/") or by
// its unit, <package>@<version>, normalised as for a hold (Plan R ruling
// R13).
func (o *Ops) RemoveTombstone(ctx context.Context, c authz.Caller, repo, key string) error {
	r, err := o.repo(ctx, c, audit.ActionTombstoneRemove, repo)
	if err != nil {
		return err
	}
	if r.Format == config.FormatOCI {
		// Nothing of an oci repo leaves a tombstone (Plan S ruling S2): a
		// digest names its bytes, so that the same one pushed again is the
		// same content, and a tag is a pointer that moves.
		return fmt.Errorf("%w: %s is an oci repo, which keeps no tombstones: a deleted manifest or layer can be pushed again as it is, "+
			"and a deleted tag set again by a push", admin.ErrInvalid, repo)
	}
	if r.Format == config.FormatNPM && !strings.Contains(key, "/-/") {
		if key, err = npmUnit(key); err != nil {
			return err
		}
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
// held, one not yanked, one whose sidecar cannot be read, one whose package
// or files changed while its lock was taken, a delete of a held release or
// of one whose tombstone could not be written, a yank of a read_only repo or a
// reconcile pass already running, a delete of an oci manifest an index of
// its image lists (Plan S ruling S14) 409, a release of more than 10,000
// files, which no unit operation reads whole, 507, and 503 when the audit
// log cannot be written (nothing was changed) or the index is being built
// (Plan Q review M3). What is left, hosted.ErrInternal among it, is 500.
//
// A read_only repo's refusal is 409 here, where a client's upload gets 405
// (hosted spec §7.2): the admin socket's request is a POST it takes, so a
// 405 would say the method is wrong (admin.Guard's answer to a GET) when
// the request only conflicts with the repo's state, as an unyank of a
// version that is not yanked does.
func Status(err error) int {
	switch {
	case errors.Is(err, authz.ErrForbidden):
		return http.StatusForbidden
	case errors.Is(err, admin.ErrInvalid), errors.Is(err, hosted.ErrInvalid), errors.Is(err, hosted.ErrNoSource):
		return http.StatusBadRequest
	case errors.Is(err, hosted.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, hosted.ErrNotHeld), errors.Is(err, workers.ErrReconcileRunning), errors.Is(err, hosted.ErrUnreadable),
		errors.Is(err, hosted.ErrNotYanked), errors.Is(err, hosted.ErrReadOnly), errors.Is(err, hosted.ErrChanged),
		errors.Is(err, hosted.ErrHeld), errors.Is(err, hosted.ErrTombstoneConflict), errors.Is(err, hosted.ErrReferenced):
		return http.StatusConflict
	case errors.Is(err, hosted.ErrTooManyFiles):
		return http.StatusInsufficientStorage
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
	// Held, in the answer to a hold of an oci tag, is the manifest it
	// held, <image>@sha256:<hex> (Plan S ruling S96).
	Held string `json:"held,omitempty"`
}

// YankRequest yanks (Reason optional) or unyanks a version of a project of a
// hosted pypi repo; the answer is a UnitResult.
type YankRequest struct {
	Repo    string `json:"repo"`
	Project string `json:"project"`
	Version string `json:"version"`
	Reason  string `json:"reason,omitempty"`
}

// DeleteRequest deletes a release of a project of a hosted pypi repo; the
// answer is a DeleteResult.
type DeleteRequest struct {
	Repo    string `json:"repo"`
	Project string `json:"project"`
	Version string `json:"version"`
}

// DeleteResult names the release a delete removed, normalised, and how many
// files went (some, when it failed half way: the error says why).
type DeleteResult struct {
	Repo  string `json:"repo"`
	Unit  string `json:"unit"`
	Files int    `json:"files"`
}

// OCIDeleteRequest deletes a unit of a hosted oci repo, <image>:<tag> or
// <image>@sha256:<hex>; the answer is an OCIDeleteResult.
type OCIDeleteRequest struct {
	Repo string `json:"repo"`
	Unit string `json:"unit"`
}

// OCIDeleteResult names the unit a delete removed and how many manifests
// went with it: 0 for a tag whose manifest another tag, an index or a
// subject still keeps (some, when it failed half way: the error says why).
type OCIDeleteResult struct {
	Repo      string `json:"repo"`
	Unit      string `json:"unit"`
	Manifests int    `json:"manifests"`
}

// UnitResult names the unit a yank or an unyank changed, normalised.
type UnitResult struct {
	Repo string `json:"repo"`
	Unit string `json:"unit"`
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
			held, err := o.HoldUnit(r.Context(), caller(r), req.Repo, req.Unit, req.Reason)
			req.Held = held
			answer(w, req, err)
		}
	})
	route(PathRelease, func(w http.ResponseWriter, r *http.Request) {
		var req HoldRequest
		if admin.Decode(w, r, &req) {
			answer(w, req, o.Release(r.Context(), caller(r), req.Repo, req.Unit))
		}
	})
	route(PathYank, func(w http.ResponseWriter, r *http.Request) {
		var req YankRequest
		if admin.Decode(w, r, &req) {
			unit, err := o.Yank(r.Context(), caller(r), req.Repo, req.Project, req.Version, req.Reason)
			answer(w, UnitResult{Repo: req.Repo, Unit: unit}, err)
		}
	})
	route(PathUnyank, func(w http.ResponseWriter, r *http.Request) {
		var req YankRequest
		if admin.Decode(w, r, &req) {
			unit, err := o.Unyank(r.Context(), caller(r), req.Repo, req.Project, req.Version)
			answer(w, UnitResult{Repo: req.Repo, Unit: unit}, err)
		}
	})
	route(PathPyPIDelete, func(w http.ResponseWriter, r *http.Request) {
		var req DeleteRequest
		if admin.Decode(w, r, &req) {
			res, err := o.DeleteRelease(r.Context(), caller(r), req.Repo, req.Project, req.Version)
			answer(w, res, err)
		}
	})
	route(PathOCIDelete, func(w http.ResponseWriter, r *http.Request) {
		var req OCIDeleteRequest
		if admin.Decode(w, r, &req) {
			res, err := o.DeleteOCI(r.Context(), caller(r), req.Repo, req.Unit)
			answer(w, res, err)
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
	return []string{PathRetentionPlan, PathRetentionRun, PathHold, PathRelease, PathTombstoneRemove, PathReconcile,
		PathYank, PathUnyank, PathPyPIDelete,
		PathOCIDelete}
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
