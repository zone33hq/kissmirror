package hosted

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/metrics"
	"github.com/zone33hq/kissmirror/internal/store"
)

// Retention (hosted spec §9, Plan P rulings R16, R17). The planner knows the
// rules and nothing of the formats: each format lists its repo's units, and
// the plan decides, unit by unit, with the first rule that matches. Plan is
// the dry run, and Run is the pass: it plans again and deletes what that
// plan says, so that the dry run shows exactly what the pass that follows
// deletes (hosted spec §12.2, criterion 5).

// Unit is what one retention rule applies to (hosted spec §9.1): a raw file,
// and in the later plans a PyPI or npm version, an OCI tag or an untagged
// manifest.
type Unit struct {
	// Name is what the plan and the unit's page show, and what `kissmirror
	// hold` names: "dir/f.txt", "1.2.0", "v1.2".
	Name string `json:"name"`
	// Match is what a rule's match is matched against: the path, the
	// version or the tag.
	Match string `json:"match"`
	// Group is what keep_last counts per: the directory, the project, the
	// package or the image.
	Group string `json:"group"`
	// Time is when the unit was published, or when its tag was set; LastUse
	// the latest access stamp over its objects (hosted spec §9.1: "used").
	Time    time.Time `json:"time"`
	LastUse time.Time `json:"last_use"`
	// Keys are what deleting the unit deletes, in the repo's _hosted slot,
	// each as the source saw it.
	Keys []UnitKey `json:"-"`
	Size int64     `json:"size"`
	// Protected says why no rule may delete the unit ("hold: <reason>", a
	// dist-tag, a parent index): empty for none (hosted spec §9.2).
	Protected string `json:"protected,omitempty"`
	// Untagged is an OCI manifest with no tag, the one unit an untagged_days
	// rule matches.
	Untagged bool `json:"untagged,omitempty"`
	// State is store.StateYanked when every file of a PyPI version is
	// yanked (Plan Q ruling Q13), so that a page offers Yank or Unyank;
	// empty otherwise.
	State string `json:"state,omitempty"`
	// StateReason is why the state was set: an npm version's deprecation
	// message (Plan R ruling R10), which the operators' listings show.
	StateReason string `json:"state_reason,omitempty"`
	// Tags are the dist-tags that point to an npm version, latest first,
	// then the others in order (Plan R ruling R13): shown whether a tag or
	// a hold is what protects the unit.
	Tags []string `json:"dist_tags,omitempty"`
}

// UnitKey is one object of a unit as the plan saw it: retention deletes it
// only if it is still that object, the same bytes published at the same
// moment (review I2). A file published again since the plan, by an
// overwrite or a delete and a new publish, is another object, and the pass
// skips it.
type UnitKey struct {
	ID          store.ID
	SHA256      string
	PublishedAt time.Time
}

// UnitSource lists the units of a hosted repo of one format. Units reads the
// index, so the caller checks that it is ready.
type UnitSource interface {
	Units(ctx context.Context, repo *config.Repo) ([]Unit, error)
	// Unit finds one unit by its name (ErrNotFound when there is none),
	// reading no more of the index than that unit's rows: an operation on
	// a unit reads it again under its package lock, so that a file
	// published into it since it was listed is not left out (Plan Q ruling
	// Q4).
	Unit(ctx context.Context, repo *config.Repo, name string) (Unit, error)
}

// Decision is what the plan says of one unit: deleted or kept, the rule that
// decided (1 for the first, 0 when none matches) and why, in words.
type Decision struct {
	Unit
	Delete bool   `json:"delete"`
	Rule   int    `json:"rule,omitempty"`
	Reason string `json:"reason"`
}

// RetentionPlan is the next pass of one repo (hosted spec §9.4): every unit
// with its decision, ordered by name, the totals, and whether the safety
// valve would stop the pass.
type RetentionPlan struct {
	Repo  string     `json:"repo"`
	At    time.Time  `json:"at"`
	Rules int        `json:"rules"`
	Units []Decision `json:"units"`
	// Total and Bytes are every unit of the repo; Deletes and DeleteBytes
	// what the pass would delete.
	Total       int   `json:"total"`
	Bytes       int64 `json:"bytes"`
	Deletes     int   `json:"deletes"`
	DeleteBytes int64 `json:"delete_bytes"`
	// MaxFraction is the repo's retention_max_fraction; Stopped says that
	// the pass would delete more than that fraction of the units and more
	// than valveMinimum of them, so that it deletes nothing until it is run
	// with --confirm.
	MaxFraction float64 `json:"max_fraction"`
	Stopped     bool    `json:"stopped"`
	// Frozen says that the repo is read_only: retention is frozen with the
	// rest of its writes (review I6), every unit is kept, and no pass runs.
	Frozen bool `json:"frozen,omitempty"`
	// GC says that the pass also collects the layers no manifest of the
	// repo references, 24 h after their upload at the earliest (a hosted oci
	// repo, Plan S ruling S6): the plan does not preview them, since the
	// collection marks and sweeps under its own lock when the pass runs.
	GC bool `json:"gc,omitempty"`
}

// RetentionReport is what one pass over a repo did.
type RetentionReport struct {
	Repo string `json:"repo"`
	// Units is the repo's units when the pass planned; Deleted the units it
	// deleted, Keys their objects, Bytes their size.
	Units   int   `json:"units"`
	Deleted int   `json:"deleted"`
	Keys    int   `json:"keys"`
	Bytes   int64 `json:"bytes"`
	// Skipped is the units the plan listed that the pass did not delete,
	// and SkipReasons how many for each reason: held since the plan, gone,
	// changed since the plan (published again), undescribed (an object
	// that does not match its sidecar, which `kissmirror index restamp`
	// repairs: retention never deletes bytes it cannot vouch for), or a
	// tombstone that could not be written. Failed is the units whose delete
	// failed; the next pass tries them again.
	Skipped     int            `json:"skipped"`
	SkipReasons map[string]int `json:"skip_reasons,omitempty"`
	Failed      int            `json:"failed"`
	// Stopped says that the safety valve stopped the pass, which deleted
	// nothing; Would is what it would have deleted. Confirmed says that
	// the pass ran past the valve because it was asked to.
	Stopped   bool `json:"stopped"`
	Would     int  `json:"would,omitempty"`
	Confirmed bool `json:"confirmed,omitempty"`
	// GCBlobs and GCBytes are the layers of a hosted oci repo the blob
	// collection removed in the pass, and their bytes (Plan S ruling S6).
	GCBlobs int   `json:"gc_blobs,omitempty"`
	GCBytes int64 `json:"gc_bytes,omitempty"`
	// GC says that the blob collection ran, GCBlobs (0 included) being what
	// it removed: false when the pass stopped before it (the safety valve,
	// an unaudited delete), when its mark failed or when its record could
	// not be written (Plan S ruling S31).
	GC bool `json:"gc,omitempty"`
}

// SkippedText is the skipped units in words: "0 skipped", or "3 skipped (2
// changed since the plan; 1 held since the plan)", the reasons in order.
func (r RetentionReport) SkippedText() string {
	out := fmt.Sprintf("%d skipped", r.Skipped)
	if len(r.SkipReasons) == 0 {
		return out
	}
	reasons := make([]string, 0, len(r.SkipReasons))
	for why := range r.SkipReasons {
		reasons = append(reasons, why)
	}
	sort.Strings(reasons)
	for i, why := range reasons {
		reasons[i] = fmt.Sprintf("%d %s", r.SkipReasons[why], why)
	}
	return out + " (" + strings.Join(reasons, "; ") + ")"
}

// frozenError is the ErrFrozen of one repo, in the words the operator reads.
type frozenError string

func (e frozenError) Error() string {
	return "hosted: repo " + string(e) + " is read-only: retention is frozen"
}

func (e frozenError) Is(target error) bool { return target == ErrFrozen || target == ErrInvalid }

// HeldError is the ErrHeld of one key: the hold's reason is what the client
// is told, so that it knows why and whom to ask.
type HeldError struct {
	Key, Reason string
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("%v: %s (%s)", ErrHeld, e.Key, e.Reason)
}

func (e *HeldError) Unwrap() error { return ErrHeld }

// valveMinimum is the number of deletions under which the safety valve never
// stops a pass: a small repo turning over is normal (hosted spec §9.4).
const valveMinimum = 10

// unitPage is how many index rows a source reads at a time.
const unitPage = 500

// Errors of the operations of this file and of holds.
var (
	// ErrInvalid is a request the operator must correct: a hold without a
	// reason, a repo that is not hosted.
	ErrInvalid = errors.New("hosted: invalid request")
	// ErrHeld is a delete of a held object, by a client or by retention
	// (hosted spec §9.5, Plan P ruling R28): it is kept. Delete returns it
	// as a *HeldError, which names the hold's reason.
	ErrHeld = errors.New("hosted: the unit is held")
	// ErrNotHeld is a release of a unit that is not held.
	ErrNotHeld = errors.New("hosted: the unit is not held")
	// ErrNoSource is a retention plan of a format whose units no source
	// lists yet.
	ErrNoSource = errors.New("hosted: retention does not know this format's units")
	// ErrFrozen is a retention pass asked of a read_only repo (review I6):
	// read_only freezes the repo, and retention with it. Run returns it as a
	// frozenError, which is ErrInvalid too: the operator removes read_only
	// first.
	ErrFrozen = errors.New("hosted: retention is frozen")
	// ErrChanged is a retention delete of a key that is no longer what the
	// plan saw (review I2): other bytes, or the same published again.
	ErrChanged = errors.New("hosted: changed since the plan")
)

// The reasons of RetentionReport.SkipReasons.
const (
	SkipHeld        = "held since the plan"
	SkipGone        = "gone"
	SkipChanged     = "changed since the plan"
	SkipUndescribed = "undescribed: run kissmirror index restamp"
	SkipConflict    = "its tombstone would collide with another path's"
	// SkipUnreadable is a unit with a sidecar that cannot be read, which no
	// delete may take (Plan P final review M3); reconcile reports it.
	SkipUnreadable = "unreadable sidecar: restore it from a backup"
	// SkipTagged is an npm version a dist-tag was moved onto since the plan
	// (hosted spec §9.2, Plan R ruling R13): the tag protects it.
	SkipTagged = "dist-tagged since the plan"
)

// sources are the unit sources by format: raw's here, the later formats'
// added by their plans, one line each.
func (s *Service) sources() map[string]UnitSource {
	return map[string]UnitSource{
		config.FormatRaw:  rawUnits{s.d.Index},
		config.FormatPyPI: pypiUnits{s.d.Index},
		config.FormatNPM:  npmUnits{s.d.Index},
		config.FormatOCI:  ociUnits{s.d.Index},
	}
}

// Units lists a hosted repo's units, from the index (ErrIndexNotReady while
// it is being built).
func (s *Service) Units(ctx context.Context, repo *config.Repo) ([]Unit, error) {
	src, err := s.source(repo)
	if err != nil {
		return nil, err
	}
	return src.Units(ctx, repo)
}

// Plan is the dry run of a repo's next retention pass (hosted spec §9.4): no
// lock, no write. A repo without rules keeps every unit.
func (s *Service) Plan(ctx context.Context, repo *config.Repo) (RetentionPlan, error) {
	units, err := s.Units(ctx, repo)
	if err != nil {
		return RetentionPlan{}, err
	}
	return plan(repo, units, s.now()), nil
}

// plan decides every unit with the repo's rules at now. It is pure: the
// planner's tests call it with units they build.
func plan(repo *config.Repo, units []Unit, now time.Time) RetentionPlan {
	p := RetentionPlan{Repo: repo.Name, At: now.UTC(), Rules: len(repo.Retention), MaxFraction: repo.RetentionMaxFraction,
		Units: decide(repo.Retention, units, now), Total: len(units), Frozen: repo.ReadOnly}
	p.GC = repo.Format == config.FormatOCI
	for i := range p.Units {
		d := &p.Units[i]
		if p.Frozen && d.Delete {
			// The dry run is the pass that follows, and a read-only
			// repo's deletes nothing.
			d.Delete, d.Reason = false, "kept: the repo is read-only, retention is frozen ("+d.Reason+")"
		}
		p.Bytes += d.Size
		if d.Delete {
			p.Deletes++
			p.DeleteBytes += d.Size
		}
	}
	p.Stopped = p.Deletes > valveMinimum && float64(p.Deletes) > p.MaxFraction*float64(p.Total)
	return p
}

// matches reports whether rule applies to u (hosted spec §9.1): an
// untagged_days rule matches only an untagged manifest; a rule with a match
// only a unit with a name to match, whose name it matches; a rule with
// neither every unit.
func matches(rule config.RetentionRule, u Unit) bool {
	switch {
	case rule.UntaggedDays > 0:
		return u.Untagged
	case rule.Match != nil:
		return !u.Untagged && rule.Match.MatchString(u.Match)
	}
	return true
}

// decide applies the first rule that matches each unit (hosted spec §9.1).
// Within its rule, a unit is kept while it is younger than keep_days, while
// it is among the keep_last most recent of its group under that rule, or
// while it was used within keep_if_used_days; past all three it is deleted.
// A protected unit is kept whatever its rule says, and does not take one of
// the keep_last places: a hold never costs another unit its place.
func decide(rules []config.RetentionRule, units []Unit, now time.Time) []Decision {
	out := make([]Decision, len(units))
	type slot struct {
		rule  int
		group string
	}
	ranked := map[slot][]int{}
	for i, u := range units {
		out[i] = Decision{Unit: u, Reason: "kept: no rule matches"}
		for r, rule := range rules {
			if matches(rule, u) {
				out[i].Rule = r + 1
				break
			}
		}
		if out[i].Rule > 0 && u.Protected == "" {
			k := slot{out[i].Rule, u.Group}
			ranked[k] = append(ranked[k], i)
		}
	}
	// The rank of each unit among those of its group its rule decides, the
	// most recent first; a tie goes to the name, so that two plans agree.
	rank := make([]int, len(units))
	for _, idx := range ranked {
		sort.Slice(idx, func(a, b int) bool {
			ua, ub := units[idx[a]], units[idx[b]]
			if !ua.Time.Equal(ub.Time) {
				return ua.Time.After(ub.Time)
			}
			return ua.Name < ub.Name
		})
		for r, i := range idx {
			rank[i] = r
		}
	}
	for i := range out {
		d := &out[i]
		switch {
		case d.Protected != "":
			d.Reason = "kept: " + d.Protected
		case d.Rule > 0:
			d.Delete, d.Reason = judge(rules[d.Rule-1], d.Rule, d.Unit, rank[i], now)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// judge applies one rule to a unit of that rank in its group.
func judge(rule config.RetentionRule, n int, u Unit, rank int, now time.Time) (bool, string) {
	age := daysSince(u.Time, now)
	if rule.UntaggedDays > 0 {
		if now.Sub(u.Time) < days(rule.UntaggedDays) {
			return false, fmt.Sprintf("kept: untagged for %s, within untagged_days %d", plural(age, "day"), rule.UntaggedDays)
		}
		return true, fmt.Sprintf("delete: rule %d, untagged for %s", n, plural(age, "day"))
	}
	if rule.KeepDays > 0 && now.Sub(u.Time) < days(rule.KeepDays) {
		return false, fmt.Sprintf("kept: %s old, within keep_days %d", plural(age, "day"), rule.KeepDays)
	}
	if rule.KeepLast > 0 && rank < rule.KeepLast {
		return false, fmt.Sprintf("kept: among the last %d", rule.KeepLast)
	}
	if rule.KeepIfUsedDays > 0 && !u.LastUse.IsZero() && now.Sub(u.LastUse) < days(rule.KeepIfUsedDays) {
		return false, fmt.Sprintf("kept: used %s ago, within keep_if_used_days %d", plural(daysSince(u.LastUse, now), "day"), rule.KeepIfUsedDays)
	}
	used := "never used"
	if !u.LastUse.IsZero() {
		used = "unused for " + plural(daysSince(u.LastUse, now), "day")
	}
	return true, fmt.Sprintf("delete: rule %d, %s old, %s", n, plural(age, "day"), used)
}

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

// daysSince is the whole days from t to now, never negative.
func daysSince(t, now time.Time) int {
	if d := now.Sub(t); d > 0 {
		return int(d / (24 * time.Hour))
	}
	return 0
}

func plural(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// Run is one retention pass over a repo (hosted spec §9.4, Plan P ruling
// R17): it plans, and deletes what the plan says, unit by unit, each key
// through Delete with the reason retention, which writes its
// retention.delete record first and its tombstone before the object. A
// record that cannot be written stops the pass there (ErrUnaudited). A unit
// held since the plan was made is kept (ErrHeld), one already gone skipped.
//
// A read_only repo is frozen, retention included (review I6): ErrFrozen, no
// record. The safety valve: a plan that would delete more than retention_max_fraction
// of the repo's units, and more than ten of them, deletes nothing unless
// confirm is set; retention.stopped is audited and an event raised. Every
// pass that ran is recorded as retention.pass with its counts. A repo without
// rules has nothing to run: no pass, no record.
//
// The caller holds the cleanup pass's lock (workers.RunRetention and the
// nightly cleanup), so that two passes never delete from one repo at once.
func (s *Service) Run(ctx context.Context, c authz.Caller, repo *config.Repo, confirm bool) (RetentionReport, error) {
	rep := RetentionReport{Repo: repo.Name}
	if err := s.hostedRepo(repo); err != nil {
		return rep, err
	}
	// A hosted oci repo has its blob collection in every pass, rules or
	// none (Plan S ruling S6).
	if len(repo.Retention) == 0 && repo.Format != config.FormatOCI {
		return rep, nil
	}
	if repo.ReadOnly {
		return rep, frozenError(repo.Name)
	}
	p, err := s.Plan(ctx, repo)
	if err != nil {
		return rep, err
	}
	rep.Units = p.Total
	if p.Stopped && !confirm {
		rep.Stopped, rep.Would = true, p.Deletes
		detail := map[string]any{"units": p.Total, "would_delete": p.Deletes, "bytes": p.DeleteBytes, "max_fraction": p.MaxFraction}
		if err := s.d.Audit.Audit(context.WithoutCancel(ctx), c, audit.ActionRetentionStopped, repo.Name, "", audit.ResultRefused, detail); err != nil {
			s.log.Warn("retention.stopped could not be audited", "repo", repo.Name, "err", err)
		}
		s.log.Warn("retention stopped by the safety valve", "repo", repo.Name, "units", p.Total, "would_delete", p.Deletes)
		s.d.Events.Add(metrics.Event{Time: s.now(), Level: "warn", Repo: repo.Name, Message: fmt.Sprintf(
			"retention stopped: the pass would delete %d of %d units, over retention_max_fraction %g; nothing was deleted. "+
				"Check the plan (kissmirror retention plan %s), then run kissmirror retention run %s --confirm",
			p.Deletes, p.Total, p.MaxFraction, repo.Name, repo.Name)})
		return rep, nil
	}
	rep.Confirmed = p.Stopped && confirm

	var stop error
	for _, d := range p.Units {
		if !d.Delete {
			continue
		}
		if err := ctx.Err(); err != nil {
			stop = err
			break
		}
		keys, err := s.deleteUnit(ctx, c, repo, d.Unit)
		rep.Keys += keys
		skip := ""
		switch {
		case err == nil:
			rep.Deleted++
			rep.Bytes += d.Size
			s.retained.Inc(repo.Name)
		case errors.Is(err, ErrHeld):
			skip = SkipHeld
		case errors.Is(err, ErrNotFound):
			skip = SkipGone
		case errors.Is(err, ErrChanged):
			skip = SkipChanged
		case errors.Is(err, ErrUndescribed):
			skip = SkipUndescribed
		case errors.Is(err, ErrTombstoneConflict):
			skip = SkipConflict
		case errors.Is(err, ErrUnreadable):
			skip = SkipUnreadable
		case errors.Is(err, ErrTagged):
			skip = SkipTagged
		case errors.Is(err, ErrUnaudited):
			rep.Failed++
			stop = err
		default:
			rep.Failed++
			s.log.Warn("retention could not delete a unit", "repo", repo.Name, "unit", d.Name, "err", err)
		}
		if skip != "" {
			rep.Skipped++
			if rep.SkipReasons == nil {
				rep.SkipReasons = map[string]int{}
			}
			rep.SkipReasons[skip]++
		}
		if stop != nil {
			break
		}
	}
	if n := rep.SkipReasons[SkipUndescribed]; n > 0 {
		// Once per pass, not per unit: the operator's one command repairs
		// them all.
		s.log.Warn("retention skipped units whose object does not match its sidecar", "repo", repo.Name, "units", n)
		s.d.Events.Add(metrics.Event{Time: s.now(), Level: "warn", Repo: repo.Name, Message: fmt.Sprintf(
			"retention skipped %d units whose object does not match its sidecar: run kissmirror index restamp", n)})
	}

	// The blob collection, after the units: a manifest retention deleted
	// no longer marks its layers (Plan S ruling S6). Its lock is held from
	// the mark to the sweep.
	var sweep *ociSweep
	var gcErr error
	if repo.Format == config.FormatOCI && stop == nil {
		defer s.d.Engine.PackageLock(repo.Name, ociGCPackage)()
		if sweep, gcErr = s.ociMark(ctx, repo); gcErr != nil {
			s.log.Warn("the blob collection did not run", "repo", repo.Name, "err", gcErr)
			s.d.Events.Add(metrics.Event{Time: s.now(), Level: "warn", Repo: repo.Name, Message: gcErr.Error()})
		}
		if len(repo.Retention) == 0 && gcErr == nil && len(sweep.candidates) == 0 {
			rep.GC = true
			return rep, nil // no rules and nothing to collect: no pass to record
		}
	}

	detail := map[string]any{"units": rep.Units, "deleted": rep.Deleted, "keys": rep.Keys, "bytes": rep.Bytes,
		"skipped": rep.Skipped, "failed": rep.Failed, "confirmed": rep.Confirmed}
	if len(rep.SkipReasons) > 0 {
		detail["skip_reasons"] = rep.SkipReasons
	}
	if sweep != nil && len(sweep.candidates) > 0 {
		detail["gc_blobs"], detail["gc_bytes"], detail["gc_digests"] = len(sweep.candidates), sweep.bytes, sweep.digests()
		if len(sweep.candidates) > maxListedKeys {
			detail["gc_truncated"] = true
		}
	}
	if gcErr != nil {
		detail["gc_error"] = gcErr.Error()
	}
	result := audit.ResultOK
	if stop != nil {
		result, detail["error"] = audit.ResultFailed, stop.Error()
	}
	if err := s.d.Audit.Audit(context.WithoutCancel(ctx), c, audit.ActionRetentionPass, repo.Name, "", result, detail); err != nil {
		s.log.Warn("retention.pass could not be audited", "repo", repo.Name, "err", err)
		if sweep != nil && len(sweep.candidates) > 0 {
			// The record names the layers the sweep removes, before it
			// does: without it nothing goes (fail closed).
			s.log.Warn("the blob collection removed nothing: its record could not be written", "repo", repo.Name, "layers", len(sweep.candidates))
			sweep = nil
		}
	}
	rep.GC = sweep != nil
	if sweep != nil && len(sweep.candidates) > 0 {
		rep.GCBlobs, rep.GCBytes = s.ociSweepLocked(ctx, repo, sweep)
		if rep.GCBlobs > 0 {
			s.log.Info("blob collection", "repo", repo.Name, "layers", rep.GCBlobs, "bytes", rep.GCBytes)
		}
	}
	if rep.Deleted > 0 || rep.Failed > 0 {
		s.log.Info("retention pass", "repo", repo.Name, "deleted", rep.Deleted, "keys", rep.Keys, "bytes", rep.Bytes,
			"skipped", rep.Skipped, "failed", rep.Failed)
		level := "info"
		if rep.Failed > 0 {
			level = "warn"
		}
		s.d.Events.Add(metrics.Event{Time: s.now(), Level: level, Repo: repo.Name, Message: fmt.Sprintf(
			"retention deleted %d units (%d bytes); %d failed", rep.Deleted, rep.Bytes, rep.Failed)})
	}
	return rep, stop
}

// deleteUnit deletes the objects of one unit, each only if it is still what
// the plan saw (review I2), and returns how many went. The unit's package
// lock is taken once for all of them (Plan P carry-over c, Plan Q ruling
// Q4), and every object is looked at under it before the first goes: a hold
// on any of them, one changed or published into the unit since the plan, an
// undescribed object or a tombstone that could not be written skips the
// whole unit, so that a version is never half deleted by a change of one of
// its files. An object gone since the plan is passed over; a unit with none
// left is ErrNotFound. Each object then gets its own retention.delete
// record, written before it goes (fail closed per key); a failure stops the
// unit there, and is returned with the count of what went.
func (s *Service) deleteUnit(ctx context.Context, c authz.Caller, repo *config.Repo, u Unit) (int, error) {
	if repo.ReadOnly {
		return 0, ErrReadOnly
	}
	if repo.Format == config.FormatOCI {
		return s.deleteOCIUnit(ctx, c, repo, u)
	}
	unlock, lu, err := s.lockUnit(ctx, repo, u.Name)
	if err != nil {
		return 0, err
	}
	defer unlock()
	planned := map[string]UnitKey{}
	for _, k := range u.Keys {
		planned[k.ID.Key] = k
	}
	for _, o := range lu.objects {
		want, ok := planned[o.ID.Key]
		switch {
		case !ok:
			// Published into the unit since the plan: the unit is not
			// the one the plan decided.
			return 0, fmt.Errorf("%w: %s", ErrChanged, o.ID.Key)
		case o.Meta.SHA256 != want.SHA256 || !publishedAt(o.Meta).Equal(want.PublishedAt):
			return 0, fmt.Errorf("%w: %s", ErrChanged, o.ID.Key)
		case o.Undescribed:
			return 0, fmt.Errorf("%w: %s", ErrUndescribed, o.ID.Key)
		case o.Meta.Record != nil && o.Meta.Record.Hold != nil:
			return 0, &HeldError{Key: o.ID.Key, Reason: o.Meta.Record.Hold.Reason}
		}
		if err := s.tombstoneRoom(ctx, repo.Name, o.ID.Key); err != nil {
			return 0, err
		}
	}
	// A dist-tag protects its version (hosted spec §9.2), and one moved onto
	// it since the plan is read here, under the lock every tag is written
	// under (Plan R ruling R13).
	switch why, err := s.taggedLocked(repo, lu.pkg, unitVersions(lu.objects)); {
	case err != nil:
		return 0, err
	case why != "":
		return 0, fmt.Errorf("%w: %s (%s)", ErrTagged, lu.Name, why)
	}
	// Every object is checked: the unit goes whole, whatever happens to
	// the pass's context in the meantime (Plan Q final review I1), as
	// DeleteUnit's does.
	cctx := context.WithoutCancel(ctx)
	n := 0
	for _, o := range lu.objects {
		if err := s.deleteLocked(cctx, c, repo, o, audit.ActionRetentionDelete, store.TombstoneRetention); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// rawUnits is raw's unit source (hosted spec §9.1): a unit is a file, matched
// by its path, kept_last per directory.
type rawUnits struct{ ix Index }

// Unit is the file of that path.
func (r rawUnits) Unit(ctx context.Context, repo *config.Repo, name string) (Unit, error) {
	row, ok, err := r.ix.Get(repo.Name, store.HostedUpstream, name)
	switch {
	case err != nil:
		return Unit{}, fmt.Errorf("hosted: %w", err)
	case !ok:
		return Unit{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	return rawUnit(repo.Name, row), nil
}

// rawUnit is the unit of one file.
func rawUnit(repo string, row index.Row) Unit {
	at := row.PublishedAt
	if at.IsZero() {
		at = row.FetchedAt
	}
	dir := path.Dir(row.Key)
	if dir == "." {
		dir = ""
	}
	u := Unit{Name: row.Key, Match: row.Key, Group: dir, Time: at, LastUse: row.LastAccess, Size: row.Size, State: row.State,
		Keys: []UnitKey{{ID: store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: row.Key},
			SHA256: row.SHA256, PublishedAt: row.PublishedAt}}}
	if row.Hold != "" {
		u.Protected = "hold: " + row.Hold
	}
	return u
}

func (r rawUnits) Units(ctx context.Context, repo *config.Repo) ([]Unit, error) {
	var out []Unit
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := r.ix.HostedRows(repo.Name, after, unitPage)
		if err != nil {
			return nil, fmt.Errorf("hosted: %w", err)
		}
		for _, row := range rows {
			out = append(out, rawUnit(repo.Name, row))
		}
		if len(rows) < unitPage {
			return out, nil
		}
		after = rows[len(rows)-1].Key
	}
}
