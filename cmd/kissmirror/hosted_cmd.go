package main

import (
	"encoding/json"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin/hostedapi"
	"github.com/jonhicks/kissmirror/internal/hosted"
)

// The commands of hosted repos' operators (hosted spec §9.3 to §9.5):
// `retention plan` and `run`, `hold`, `release` and `tombstone rm` (and, in
// pypi_cmd.go, `pypi yank` and `unyank`). Like the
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

Flags:
  --reason text    why, one line; required` + socketFlags

const releaseUsage = `Usage: kissmirror release <repo> <unit>

Lifts a unit's hold: retention applies to it again. The unit is named as for
hold: a raw repo's file by its path, a pypi repo's release as
<project>==<version>.` + socketFlags

const tombstoneUsage = `Usage: kissmirror tombstone rm <repo> <key>

Removes the tombstone a delete left, so that the key can be published again:
the rare legitimate reuse of a name.` + socketFlags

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
		if rep.Failed > 0 {
			return 1
		}
		return 0
	}
	return c.usageError()
}

// printPlan writes the plan as a table, its totals, and the safety valve's
// warning when it would stop the pass.
func printPlan(out io.Writer, p hosted.RetentionPlan) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "UNIT\tSIZE\tAGE\tLAST USE\tDECISION\tREASON")
	for _, d := range p.Units {
		decision := "keep"
		if d.Delete {
			decision = "delete"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", d.Name, humanBytes(d.Size), age(d.Time, p.At), lastUse(d.LastUse, p.At), decision, d.Reason)
	}
	tw.Flush()
	fmt.Fprintf(out, "%s, %s; the next pass deletes %s, %s", count(p.Total, "unit"), humanBytes(p.Bytes),
		count(p.Deletes, "unit"), humanBytes(p.DeleteBytes))
	if p.Rules == 0 {
		fmt.Fprint(out, " (the repo has no retention rules)")
	}
	fmt.Fprintln(out)
	if p.Frozen {
		fmt.Fprintf(out, "%s is read-only: retention is frozen, and no pass deletes anything until read_only is removed from its configuration.\n", p.Repo)
	}
	if p.Stopped {
		fmt.Fprintf(out, "The safety valve stops this pass: it deletes more than %g of the units, and more than ten. "+
			"Nothing will be deleted until `kissmirror retention run %s --confirm`.\n", p.MaxFraction, p.Repo)
	}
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
	return c.done(c.post(hostedapi.PathHold, hostedapi.HoldRequest{Repo: pos[0], Unit: pos[1], Reason: *reason}, nil),
		"%s in %s is held: retention keeps it until it is released", pos[1], pos[0])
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
