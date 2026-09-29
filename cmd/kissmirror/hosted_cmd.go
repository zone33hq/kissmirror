package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jonhicks/kissmirror/internal/admin/hostedapi"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The commands of hosted repos' operators (hosted spec §9.3 to §9.5):
// `retention plan` and `run`, `hold`, `release` and `tombstone rm` (and, in
// pypi_cmd.go, `pypi yank` and `unyank`). An npm repo's unit is a version,
// <package>@<version> (Plan R ruling R13); its dist-tags, deprecations and
// unpublishes are the npm clients' (npm dist-tag, deprecate, unpublish), so
// there is no `npm` command here. An oci repo's unit is a tag,
// <image>:<tag>, or an untagged manifest, <image>@sha256:<hex> (Plan S
// ruling S12); its admin's delete is `oci delete`, in oci_cmd.go. Like the
// identity commands they are clients of the admin socket, which acts as root;
// the running instance's hosted service does the work and audits it.

func init() {
	register("retention", "show or run the retention pass of a hosted repo (plan, run)", runRetention)
	register("hold", "exempt a unit of a hosted repo from retention", runHold)
	register("release", "lift a unit's hold", runRelease)
	register("tombstone", "remove the tombstone of a deleted key of a hosted repo (rm)", runTombstone)
}

const retentionUsage = `Usage: kissmirror retention <command> <repo> [flags]

Commands:
  plan <repo>      show the next pass: every unit, what it deletes and why it keeps the rest
  run <repo>       run a pass now

In a hosted oci repo the pass also removes the layers no manifest references,
24 h after their upload at the earliest (the blob collection): the plan does
not preview them, and run says how many went.

Flags:
  --json           print the plan as the instance sent it (plan)
  --confirm        run a pass the safety valve stopped: more than retention_max_fraction
                   of the repo's units and more than ten (run)` + socketFlags

const holdUsage = `Usage: kissmirror hold <repo> <unit> --reason text

Exempts a unit from every retention rule until it is released. A unit is
named as ` + "`kissmirror retention plan`" + ` lists it:
  a raw repo's unit is a file, named by its path          dist/tool-1.2.tgz
  a pypi repo's unit is a release with all its files,     demo-pkg==1.0
  named <project>==<version> (normalised: Demo_Pkg==v1.0.0 names it too)
  an npm repo's unit is a version, named                  @corp/lib@1.2.0
  <package>@<version>, split at the last @ so that a
  scope stays whole (a leading v is dropped:
  @corp/lib@v1.2.0 names it too)
  an oci repo's unit is a tag, <image>:<tag>, which     team/app:1.2
  holds the manifest it points to now, its platforms
  and its referrers, and names its digest (the tag
  itself can still move), or a manifest by              team/app@sha256:<hex>
  its digest; written exactly, case and all

Examples:
  kissmirror hold files dist/tool-1.2.tgz --reason "the 1.2 installer downloads it"
  kissmirror hold libs demo-pkg==1.0 --reason "pinned by the reporting job"
  kissmirror hold js @corp/lib@1.2.0 --reason "the mobile app 4.1 lockfile"
  kissmirror hold images team/app:1.2 --reason "running in production"

Flags:
  --reason text    why, one line; required` + socketFlags

const releaseUsage = `Usage: kissmirror release <repo> <unit>

Lifts a unit's hold: retention applies to it again. The unit is named as for
hold: a raw repo's file by its path, a pypi repo's release as
<project>==<version>, an npm repo's version as <package>@<version>, an oci
repo's tag as <image>:<tag> or manifest as <image>@sha256:<hex>. An oci tag
releases the manifest it held while it still points there; once it has
moved, release that manifest by the digest the hold named.

Examples:
  kissmirror release js @corp/lib@1.2.0
  kissmirror release images team/app:1.2` + socketFlags

const tombstoneUsage = `Usage: kissmirror tombstone rm <repo> <key>

Removes the tombstone a delete left, so that the key can be published again:
the rare legitimate reuse of a name. In an npm repo a version's tombstone is
named by its key or by its unit, <package>@<version>: @corp/lib@1.2.0 is the
key @corp/lib/-/lib-1.2.0.tgz. A lockfile that installed the deleted version
keeps its integrity, so an npm version published again with other bytes
fails those installs: publish a new version instead where you can. An oci
repo keeps no tombstones: a deleted manifest or layer can be pushed again.

Examples:
  kissmirror tombstone rm files dist/tool-1.2.tgz
  kissmirror tombstone rm js @corp/lib@1.2.0` + socketFlags

func runRetention(args []string, stdout, stderr io.Writer) int {
	c := newCLI("retention", retentionUsage, stdout, stderr)
	asJSON := c.fs.Bool("json", false, "print the plan as JSON")
	confirm := c.fs.Bool("confirm", false, "run a pass the safety valve stopped")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) != 2 {
		return c.usageError()
	}
	repo := pos[1]
	switch pos[0] {
	case "plan":
		var raw json.RawMessage
		if err := c.post(hostedapi.PathRetentionPlan, hostedapi.RepoRequest{Repo: repo}, &raw); err != nil {
			return c.finish(err)
		}
		if *asJSON {
			return c.finish(printJSON(stdout, raw))
		}
		var p hosted.RetentionPlan
		if err := json.Unmarshal(raw, &p); err != nil {
			return c.finish(err)
		}
		printPlan(stdout, p)
		return 0
	case "run":
		var rep hosted.RetentionReport
		if err := c.post(hostedapi.PathRetentionRun, hostedapi.RepoRequest{Repo: repo, Confirm: *confirm}, &rep); err != nil {
			return c.finish(err)
		}
		if rep.Stopped {
			fmt.Fprintf(stderr, "kissmirror: the safety valve stopped the pass: it would delete %d of %d units; nothing was deleted.\n"+
				"Check `kissmirror retention plan %s`, then run `kissmirror retention run %s --confirm`.\n", rep.Would, rep.Units, repo, repo)
			return 1
		}
		fmt.Fprintf(stdout, "deleted %s (%d objects, %s); %s, %d failed\n",
			count(rep.Deleted, "unit"), rep.Keys, humanBytes(rep.Bytes), rep.SkippedText(), rep.Failed)
		if rep.GC {
			// A hosted oci repo's blob collection (Plan S rulings S6, S31).
			fmt.Fprintf(stdout, "collected %s (%s) no manifest references\n", count(rep.GCBlobs, "layer"), humanBytes(rep.GCBytes))
		}
		if rep.Failed > 0 {
			return 1
		}
		return 0
	}
	return c.usageError()
}

// printPlan writes the plan as a table, its totals, and the safety valve's
// warning when it would stop the pass. A DIST-TAGS column (an npm version's
// tags, latest first) and a STATE column (yanked, or deprecated with its
// message) come before REASON when a unit has one (Plan R rulings R10,
// R13), so that a raw repo's table is as it was. An oci repo's table has a
// KIND column, "tag" or "untagged" (a manifest no tag points to, whose AGE
// is how long it has been untagged, Plan S rulings S12, S13), and says
// after its totals that the pass also collects layers, which the plan does
// not preview (ruling S6).
func printPlan(out io.Writer, p hosted.RetentionPlan) {
	var tags, states bool
	for _, d := range p.Units {
		tags = tags || len(d.Tags) > 0
		states = states || d.State != ""
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprint(tw, "UNIT\tSIZE\tAGE\tLAST USE\tDECISION\t")
	if p.GC {
		fmt.Fprint(tw, "KIND\t")
	}
	if tags {
		fmt.Fprint(tw, "DIST-TAGS\t")
	}
	if states {
		fmt.Fprint(tw, "STATE\t")
	}
	fmt.Fprintln(tw, "REASON")
	for _, d := range p.Units {
		decision := "keep"
		if d.Delete {
			decision = "delete"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t", d.Name, humanBytes(d.Size), age(d.Time, p.At), lastUse(d.LastUse, p.At), decision)
		if p.GC {
			kind := "tag"
			if d.Untagged {
				kind = "untagged"
			}
			fmt.Fprintf(tw, "%s\t", kind)
		}
		if tags {
			fmt.Fprintf(tw, "%s\t", orDash(strings.Join(d.Tags, ",")))
		}
		if states {
			fmt.Fprintf(tw, "%s\t", stateText(d.State, d.StateReason))
		}
		fmt.Fprintln(tw, d.Reason)
	}
	tw.Flush()
	fmt.Fprintf(out, "%s, %s; the next pass deletes %s, %s", count(p.Total, "unit"), humanBytes(p.Bytes),
		count(p.Deletes, "unit"), humanBytes(p.DeleteBytes))
	if p.Rules == 0 {
		fmt.Fprint(out, " (the repo has no retention rules)")
	}
	fmt.Fprintln(out)
	if p.GC && !p.Frozen {
		fmt.Fprintln(out, "The pass also removes the layers no manifest references, 24 h after their upload at the earliest: "+
			"the plan does not preview them, and `kissmirror retention run` says how many went.")
	}
	if p.Frozen {
		fmt.Fprintf(out, "%s is read-only: retention is frozen, and no pass deletes anything until read_only is removed from its configuration.\n", p.Repo)
	}
	if p.Stopped {
		fmt.Fprintf(out, "The safety valve stops this pass: it deletes more than %g of the units, and more than ten. "+
			"Nothing will be deleted until `kissmirror retention run %s --confirm`.\n", p.MaxFraction, p.Repo)
	}
}

// maxStateText bounds a state's message in the plan's table: a deprecation's
// is up to 1 KiB, which --json prints whole.
const maxStateText = 60

// stateText is a unit's state as the plan's table shows it: "-", "yanked",
// or "deprecated: <message>", the message cut at maxStateText bytes on a
// character boundary, with "...". A tab or a newline in it would break the
// table: the hosted service refuses them, and they are spaces here anyway.
func stateText(state, reason string) string {
	if state == "" {
		return "-"
	}
	if reason == "" || state != store.StateDeprecated {
		return state
	}
	reason = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, reason)
	if len(reason) > maxStateText {
		cut := maxStateText
		for cut > 0 && !utf8.RuneStart(reason[cut]) {
			cut--
		}
		reason = reason[:cut] + "..."
	}
	return state + ": " + reason
}

// age is how long before at t was, in days, or hours under a day.
func age(t, at time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := at.Sub(t)
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

func lastUse(t, at time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return age(t, at) + " ago"
}

func count(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

func runHold(args []string, stdout, stderr io.Writer) int {
	c := newCLI("hold", holdUsage, stdout, stderr)
	reason := c.fs.String("reason", "", "why the unit is held")
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) != 2 || *reason == "" {
		return c.usageError()
	}
	var out hostedapi.HoldRequest
	err := c.post(hostedapi.PathHold, hostedapi.HoldRequest{Repo: pos[0], Unit: pos[1], Reason: *reason}, &out)
	if err == nil && out.Held != "" {
		// An oci tag holds the manifest it points to now (Plan S ruling
		// S96): its digest is what releases it once the tag moves.
		return c.done(nil, "%s in %s is held, the manifest %s: retention keeps it until it is released", pos[1], pos[0], out.Held)
	}
	return c.done(err, "%s in %s is held: retention keeps it until it is released", pos[1], pos[0])
}

func runRelease(args []string, stdout, stderr io.Writer) int {
	c := newCLI("release", releaseUsage, stdout, stderr)
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) != 2 {
		return c.usageError()
	}
	return c.done(c.post(hostedapi.PathRelease, hostedapi.HoldRequest{Repo: pos[0], Unit: pos[1]}, nil),
		"%s in %s is released: retention applies to it again", pos[1], pos[0])
}

func runTombstone(args []string, stdout, stderr io.Writer) int {
	c := newCLI("tombstone", tombstoneUsage, stdout, stderr)
	pos, ok := c.parse(args)
	if !ok {
		return 2
	}
	if len(pos) != 3 || pos[0] != "rm" {
		return c.usageError()
	}
	return c.done(c.post(hostedapi.PathTombstoneRemove, hostedapi.TombstoneRequest{Repo: pos[1], Key: pos[2]}, nil),
		"the tombstone of %s in %s is removed: the key can be published again", pos[2], pos[1])
}
