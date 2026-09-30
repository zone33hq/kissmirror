package adminui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/admin/hostedapi"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/dashboard"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The retention pages (hosted spec §9.4, §9.5): the hosted repos with what
// their next pass deletes, and one repo's plan, unit by unit, with a hold or
// a release per unit and "run now", and for a pypi repo a yank or an unyank
// per version (§8.2, Plan Q ruling Q13). An npm repo's page shows each
// version's dist-tags and deprecation (Plan R rulings R10, R13), which the
// clients change (npm dist-tag, npm deprecate), so it has no form for them.
// An oci repo's page shows each tag and each untagged manifest by its image
// and its tag or digest, how long a manifest has been untagged and what
// keeps it (Plan S rulings S12, S13), and says that layers go by the blob
// collection, which the plan does not preview (ruling S6); tags are the
// clients', and an admin's delete is `kissmirror oci delete`, so it has no
// form for them either.
// Admin only (§7.1); the operations are hostedapi.Ops', which check the
// right again and audit what they change.

// pathRetention lists the hosted repos; pathRetention/<repo> is one repo's
// plan.
const pathRetention = "/_admin/retention"

// Hosted is the operations of hosted repos as the UI calls them;
// *hostedapi.Ops implements it.
type Hosted interface {
	Repos() []*config.Repo
	Plan(ctx context.Context, c authz.Caller, repo string) (hosted.RetentionPlan, error)
	Run(ctx context.Context, c authz.Caller, repo string, confirm bool) (hosted.RetentionReport, error)
	Hold(ctx context.Context, c authz.Caller, repo, unit, reason string) error
	Release(ctx context.Context, c authz.Caller, repo, unit string) error
	Yank(ctx context.Context, c authz.Caller, repo, project, version, reason string) (string, error)
	Unyank(ctx context.Context, c authz.Caller, repo, project, version string) (string, error)
}

var _ Hosted = (*hostedapi.Ops)(nil)

// maxUnitRows bounds each table of a repo's page; the totals are always
// whole, and the CLI's plan lists every unit.
const maxUnitRows = 500

func init() {
	notices["held"] = "The unit is held: retention keeps it until it is released."
	notices["released"] = "The hold is lifted: retention applies to the unit again."
	notices["yanked"] = "The version is yanked: pip and uv skip it unless it is pinned with ==."
	notices["unyanked"] = "The yank is cleared: pip and uv pick the version again."
}

// hostedRepos reports whether the retention pages have anything to show.
func (u *UI) hostedRepos() bool { return u.d.Hosted != nil && len(u.d.Hosted.Repos()) > 0 }

// retentionRow is one hosted repo of the list.
type retentionRow struct {
	Name, URL, Rules, Units, Bytes, Deletes, Problem string
	Stopped, Frozen                                  bool
}

type retentionListPage struct {
	Rows []retentionRow
}

// retention is the list of hosted repos with their next pass.
func (u *UI) retention(w http.ResponseWriter, r *http.Request, v *visit) {
	if !u.hostedRepos() {
		u.fail(w, v, http.StatusNotFound, "Not found", "No hosted repo is configured.")
		return
	}
	var p retentionListPage
	for _, repo := range u.d.Hosted.Repos() {
		row := retentionRow{Name: repo.Name, URL: pathRetention + "/" + url.PathEscape(repo.Name), Rules: plural(len(repo.Retention), "rule")}
		plan, err := u.d.Hosted.Plan(r.Context(), v.caller, repo.Name)
		if err != nil {
			row.Problem = retentionProblem(err)
		} else {
			row.Units = fmt.Sprintf("%s, %s", plural(plan.Total, "unit"), dashboard.HumanBytes(plan.Bytes))
			row.Deletes = fmt.Sprintf("%s, %s", plural(plan.Deletes, "unit"), dashboard.HumanBytes(plan.DeleteBytes))
			row.Stopped, row.Frozen = plan.Stopped, plan.Frozen
		}
		p.Rows = append(p.Rows, row)
	}
	u.render(w, http.StatusOK, "retention", view{Title: "Retention", Nav: "retention", who: v, Page: p})
}

// unitRow is one unit of a repo's page. Project and Version are a PyPI
// unit's (its Group and Match), which its yank and unyank forms post; Tags
// an npm version's dist-tags, latest first, and Deprecated its deprecation
// message; Image, Ref and Digest an OCI unit's image, its tag or its digest
// cut short, and its whole digest, and KeptBy what keeps an untagged
// manifest or a tagged one named by its digest (an index, a subject, tags).
type unitRow struct {
	Name, Size, Age, LastUse, Reason, Held string
	Project, Version                       string
	Tags, Deprecated                       string
	Image, Ref, Digest, KeptBy             string
	Delete, Yanked                         bool
}

// unitTable is one table of a repo's page, with what its forms need.
type unitTable struct {
	Rows                   []unitRow
	CSRF, Action           string
	PyPI, NPM, OCI, Frozen bool
}

type retentionRepoPage struct {
	Repo, Notice, Problem string
	CSRF, Action          string
	Rules                 []string
	MaxFraction           string
	Total, Deletes        string
	Stopped, Frozen, PyPI bool
	NPM, OCI              bool
	Deleted, Kept         []unitRow
	MoreDeleted, MoreKept int
}

// retentionRepo is one repo's plan, and its forms: hold, release, run, and
// a pypi repo's yank and unyank.
func (u *UI) retentionRepo(w http.ResponseWriter, r *http.Request, v *visit) {
	name := strings.TrimPrefix(r.URL.Path, pathRetention+"/")
	back := pathRetention + "/" + url.PathEscape(name)
	if u.d.Hosted == nil {
		u.fail(w, v, http.StatusNotFound, "Not found", "No hosted repo is configured.")
		return
	}
	if r.Method == http.MethodPost {
		unit := r.PostForm.Get("unit")
		switch r.PostForm.Get("do") {
		case "hold":
			if err := u.d.Hosted.Hold(r.Context(), v.caller, name, unit, r.PostForm.Get("reason")); err != nil {
				u.retentionFailed(w, v, err, back)
				return
			}
			done(w, r, back, "held")
			return
		case "release":
			if err := u.d.Hosted.Release(r.Context(), v.caller, name, unit); err != nil {
				u.retentionFailed(w, v, err, back)
				return
			}
			done(w, r, back, "released")
			return
		case "yank":
			if _, err := u.d.Hosted.Yank(r.Context(), v.caller, name, r.PostForm.Get("project"), r.PostForm.Get("version"), r.PostForm.Get("reason")); err != nil {
				u.retentionFailed(w, v, err, back)
				return
			}
			done(w, r, back, "yanked")
			return
		case "unyank":
			if _, err := u.d.Hosted.Unyank(r.Context(), v.caller, name, r.PostForm.Get("project"), r.PostForm.Get("version")); err != nil {
				u.retentionFailed(w, v, err, back)
				return
			}
			done(w, r, back, "unyanked")
			return
		case "run-ask":
			u.retentionConfirm(w, r, v, name, back)
			return
		case "run":
			rep, err := u.d.Hosted.Run(r.Context(), v.caller, name, r.PostForm.Get("confirm") == "on")
			if err != nil {
				u.retentionFailed(w, v, err, back)
				return
			}
			u.log.Info("a retention pass was run from the admin UI", "client", u.clientAddr(r), "repo", name, "deleted", rep.Deleted)
			repo := u.d.Config.Repo(name)
			u.retentionPage(w, r, v, name, runNotice(rep, repo != nil && repo.Format == config.FormatOCI))
			return
		}
		u.fail(w, v, http.StatusBadRequest, "Invalid request", "This form asks for nothing this page does.")
		return
	}
	u.retentionPage(w, r, v, name, notice(r))
}

// runNotice says what a pass run from the page did, and for an oci repo
// what its blob collection removed (Plan S rulings S6, S31).
func runNotice(rep hosted.RetentionReport, oci bool) string {
	if rep.Stopped {
		return fmt.Sprintf("The safety valve stopped the pass: it would delete %s of %d. Nothing was deleted; run it again with the confirmation if the plan is right.",
			plural(rep.Would, "unit"), rep.Units)
	}
	note := fmt.Sprintf("The pass deleted %s (%s); %s, %d failed.", plural(rep.Deleted, "unit"), dashboard.HumanBytes(rep.Bytes), rep.SkippedText(), rep.Failed)
	switch {
	case rep.GC:
		note += fmt.Sprintf(" The blob collection removed %s (%s).", plural(rep.GCBlobs, "layer"), dashboard.HumanBytes(rep.GCBytes))
	case oci:
		note += " The blob collection did not run: the events and the audit log's retention.pass record say why."
	}
	return note
}

// retentionPage renders a repo's plan with a notice.
func (u *UI) retentionPage(w http.ResponseWriter, r *http.Request, v *visit, name, note string) {
	back := pathRetention + "/" + url.PathEscape(name)
	plan, err := u.d.Hosted.Plan(r.Context(), v.caller, name)
	if err != nil {
		u.retentionFailed(w, v, err, pathRetention)
		return
	}
	p := retentionRepoPage{Repo: name, Notice: note, CSRF: v.token, Action: back, Stopped: plan.Stopped, Frozen: plan.Frozen,
		MaxFraction: fmt.Sprintf("%g", plan.MaxFraction),
		Total:       fmt.Sprintf("%s, %s", plural(plan.Total, "unit"), dashboard.HumanBytes(plan.Bytes)),
		Deletes:     fmt.Sprintf("%s, %s", plural(plan.Deletes, "unit"), dashboard.HumanBytes(plan.DeleteBytes))}
	if repo := u.d.Config.Repo(name); repo != nil {
		p.PyPI = repo.Format == config.FormatPyPI
		p.NPM = repo.Format == config.FormatNPM
		p.OCI = repo.Format == config.FormatOCI
		for i, rule := range repo.Retention {
			p.Rules = append(p.Rules, fmt.Sprintf("%d. %s", i+1, ruleText(rule)))
		}
	}
	for _, d := range plan.Units {
		row := unitRow{Name: d.Name, Size: dashboard.HumanBytes(d.Size), Age: ageText(d.Time, plan.At), LastUse: "never",
			Reason: d.Reason, Delete: d.Delete}
		if p.PyPI {
			row.Project, row.Version, row.Yanked = d.Group, d.Match, d.State == store.StateYanked
		}
		if p.NPM {
			row.Tags = strings.Join(d.Tags, ", ")
			if d.State == store.StateDeprecated {
				row.Deprecated = d.StateReason
			}
		}
		if p.OCI {
			ociRow(&row, d)
		}
		if !d.LastUse.IsZero() {
			row.LastUse = ageText(d.LastUse, plan.At) + " ago"
		}
		if strings.HasPrefix(d.Protected, "hold: ") {
			row.Held = strings.TrimPrefix(d.Protected, "hold: ")
		}
		switch {
		case d.Delete && len(p.Deleted) < maxUnitRows:
			p.Deleted = append(p.Deleted, row)
		case d.Delete:
			p.MoreDeleted++
		case len(p.Kept) < maxUnitRows:
			p.Kept = append(p.Kept, row)
		default:
			p.MoreKept++
		}
	}
	u.render(w, http.StatusOK, "retentionrepo", view{Title: "Retention of " + name, Nav: "retention", who: v, Page: p})
}

// ociShort is how many hexadecimal digits of a digest a row shows; the
// whole digest is its title, and the unit's name what its forms post.
const ociShort = 12

// ociRow fills the OCI columns of a unit's row (Plan S rulings S12, S13):
// the image, the tag or the digest cut short, the age of an untagged
// manifest as how long it has been untagged, and what keeps it; a hold is
// the hold column's.
func ociRow(row *unitRow, d hosted.Decision) {
	image, tag, hex, ok := hosted.SplitOCIUnit(d.Name)
	if !ok {
		return
	}
	row.Image, row.Ref = image, tag
	if tag == "" {
		row.Digest, row.Ref = "sha256:"+hex, "sha256:"+hex[:ociShort]+"..."
	}
	if d.Untagged {
		row.Age = "untagged " + row.Age
	}
	if !strings.HasPrefix(d.Protected, "hold: ") {
		row.KeptBy = d.Protected
	}
}

type retentionConfirmPage struct {
	Repo, Back, CSRF, Deletes, MaxFraction string
	Stopped                                bool
}

// retentionConfirm asks before a pass runs: how much it deletes, and, when
// the safety valve would stop it, the confirmation that runs it anyway.
func (u *UI) retentionConfirm(w http.ResponseWriter, r *http.Request, v *visit, name, back string) {
	plan, err := u.d.Hosted.Plan(r.Context(), v.caller, name)
	if err != nil {
		u.retentionFailed(w, v, err, back)
		return
	}
	p := retentionConfirmPage{Repo: name, Back: back, CSRF: v.token, Stopped: plan.Stopped, MaxFraction: fmt.Sprintf("%g", plan.MaxFraction),
		Deletes: fmt.Sprintf("%s of %d, %s", plural(plan.Deletes, "unit"), plan.Total, dashboard.HumanBytes(plan.DeleteBytes))}
	u.render(w, http.StatusOK, "retentionrun", view{Title: "Run retention", Nav: "retention", who: v, Page: p})
}

// retentionFailed renders an error of the hosted operations with the status
// the API gives it.
func (u *UI) retentionFailed(w http.ResponseWriter, v *visit, err error, back string) {
	if errors.Is(err, authz.ErrForbidden) || errors.Is(err, authz.ErrAuditUnavailable) {
		u.authFailed(w, v, err, back)
		return
	}
	status := hostedapi.Status(err)
	heading := map[int]string{http.StatusBadRequest: "Invalid request", http.StatusNotFound: "Not found",
		http.StatusConflict: "Nothing to do", http.StatusServiceUnavailable: "Unavailable",
		http.StatusInsufficientStorage: "Too many files"}[status]
	if heading == "" {
		heading = "The request failed"
		u.log.Error("adminui: a hosted operation failed", "err", err)
	}
	u.render(w, status, "message", view{Title: heading, who: v, Page: messagePage{Heading: heading, Text: retentionProblem(err), Back: back}})
}

// retentionProblem is an error of the hosted operations as a sentence.
func retentionProblem(err error) string {
	switch {
	case errors.Is(err, hosted.ErrUnaudited):
		return "The audit log cannot be written, so nothing was changed: every change must be recorded before it counts."
	case errors.Is(err, hosted.ErrIndexNotReady):
		return "The index is being rebuilt: the plan is read from it. Try again in a moment."
	}
	msg := err.Error()
	for _, prefix := range []string{hosted.ErrInvalid.Error() + ": ", "admin: invalid request: ", "hosted: "} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return sentence(errors.New(msg))
}

// ruleText is a retention rule as the configuration writes it.
func ruleText(r config.RetentionRule) string {
	var parts []string
	if r.Match != nil {
		parts = append(parts, fmt.Sprintf("match %q", r.Match.Source))
	}
	for _, f := range []struct {
		name string
		n    int
	}{{"keep_days", r.KeepDays}, {"keep_last", r.KeepLast}, {"keep_if_used_days", r.KeepIfUsedDays}, {"untagged_days", r.UntaggedDays}} {
		if f.n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", f.name, f.n))
		}
	}
	if r.Match == nil && r.UntaggedDays == 0 {
		parts = append([]string{"every unit"}, parts...)
	}
	return strings.Join(parts, ", ")
}

// ageText is how long before at t was: days, or hours under a day.
func ageText(t, at time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := at.Sub(t)
	if d < 24*time.Hour {
		return plural(int(d.Hours()), "hour")
	}
	return plural(int(d.Hours()/24), "day")
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}
