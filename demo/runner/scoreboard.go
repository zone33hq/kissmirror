package main

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// actOrder is the three acts, in the order they run and are shown.
var actOrder = []string{"cold", "warm", "cut"}

// actTitle is an act's name as the audience reads it.
func actTitle(name string) string {
	switch name {
	case "cold":
		return "Act 1  cold cache"
	case "warm":
		return "Act 2  warm cache"
	case "cut":
		return "Act 3  internet cut"
	}
	return name
}

// RenderScoreboard draws the board of spec §8 from a summary, for the end of
// a run and for nothing else: it is a pure function of the summary, so what
// the audience reads is exactly what summary.json holds.
//
//	          cold     warm      cut   from internet
//	oci      1m42s       9s       9s   612 MB → 0 B → 0 B
//	…
//
// A row is a workload; its times are the jobs' wall-clock times, and "total"
// is the act's own wall time (ActSummary.Seconds): the jobs run side by side,
// so the total is how long the audience waited, not the sum of the rows. An
// act that did not run is a column of dashes, a failed job is ✗ before its
// time, and a job that passed on its retry carries a *.
func RenderScoreboard(s Summary) string {
	var b strings.Builder
	if !s.Complete {
		reason := s.Failure
		if reason == "" {
			reason = "the run did not finish"
		}
		fmt.Fprintf(&b, "  Run stopped early: %s\n", reason)
	}

	acts := make([]*ActSummary, len(actOrder))
	ran := false
	for i, name := range actOrder {
		acts[i] = s.act(name)
		ran = ran || acts[i] != nil
	}
	if ran {
		if !s.Complete {
			b.WriteString("\n")
		}
		renderTable(&b, s, acts)
	}

	if len(s.Coming) > 0 {
		fmt.Fprintf(&b, "\n  %s — coming next\n", strings.Join(s.Coming, " · "))
	}
	// Blank cells at the end of a line pad nothing; a terminal recording
	// and a golden file are both better without them.
	lines := strings.Split(b.String(), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// renderTable writes the rows, the totals and the notes under them.
func renderTable(b *strings.Builder, s Summary, acts []*ActSummary) {
	// The workloads, in the order they first appear.
	var names []string
	formats := map[string]string{}
	for _, a := range acts {
		if a == nil {
			continue
		}
		for _, r := range a.Rows {
			if _, seen := formats[r.Workload]; !seen {
				names = append(names, r.Workload)
				formats[r.Workload] = r.Format
			}
		}
	}
	row := func(a *ActSummary, name string) *RowSummary {
		if a == nil {
			return nil
		}
		for i := range a.Rows {
			if a.Rows[i].Workload == name {
				return &a.Rows[i]
			}
		}
		return nil
	}

	nameWidth := len("total")
	for _, n := range names {
		nameWidth = max(nameWidth, utf8.RuneCountInString(n))
	}
	const timeWidth = 8

	// Each act's bytes are right-aligned in their own width, so that the
	// arrows of the "from internet" column line up down the board.
	bytesCell := func(i int, name string) string {
		if name == "total" {
			var sum int64
			for _, r := range acts[i].Rows {
				sum += r.UpstreamBytes
			}
			return HumanBytes(sum)
		}
		if r := row(acts[i], name); r != nil {
			return HumanBytes(r.UpstreamBytes)
		}
		return "—"
	}
	bytesWidth := make([]int, len(acts))
	for i, a := range acts {
		if a == nil {
			continue
		}
		for _, n := range append(append([]string{}, names...), "total") {
			bytesWidth[i] = max(bytesWidth[i], utf8.RuneCountInString(bytesCell(i, n)))
		}
	}
	fromInternet := func(name string) string {
		var cells []string
		for i, a := range acts {
			if a != nil {
				cells = append(cells, padLeft(bytesCell(i, name), bytesWidth[i]))
			}
		}
		return strings.Join(cells, " → ")
	}

	// The header.
	fmt.Fprintf(b, "  %s", strings.Repeat(" ", nameWidth))
	for _, name := range actOrder {
		b.WriteString(padLeft(name, timeWidth+1))
	}
	b.WriteString("   from internet\n")

	// One line per workload.
	retried := false
	for _, n := range names {
		fmt.Fprintf(b, "  %s", padRight(n, nameWidth))
		for _, a := range acts {
			cell := "—"
			if r := row(a, n); r != nil {
				cell = formatSeconds(r.Seconds)
				if !r.OK {
					cell = "✗ " + cell
				}
				if r.Retried {
					cell += "*"
					retried = true
				}
			}
			b.WriteString(padLeft(cell, timeWidth+1))
		}
		fmt.Fprintf(b, "   %s\n", fromInternet(n))
	}

	// The totals.
	fmt.Fprintf(b, "  %s", padRight("total", nameWidth))
	for _, a := range acts {
		cell := "—"
		if a != nil {
			cell = formatSeconds(a.Seconds)
		}
		b.WriteString(padLeft(cell, timeWidth+1))
	}
	fmt.Fprintf(b, "   %s\n", fromInternet("total"))

	// The hit rate of the acts that should have been all hits. Act 1's is
	// left blank: a cold cache has nothing to hit, and a figure there would
	// only invite the question.
	fmt.Fprintf(b, "  %s", padRight("hits", nameWidth))
	b.WriteString(strings.Repeat(" ", timeWidth+1))
	var cutStale int64
	for _, a := range acts[1:] {
		cell := ""
		if a != nil {
			all := Results{}
			for _, r := range a.Rows {
				for k, v := range r.Results {
					all[k] += v
				}
			}
			if a.Name == "cut" {
				cutStale = all["stale"]
			}
			// Floored: 99.6 % is not 100 %, and the board must never round
			// a miss away.
			cell = fmt.Sprintf("%d %%", int(math.Floor(all.HitRate()*100)))
		}
		b.WriteString(padLeft(cell, timeWidth+1))
	}
	if acts[2] != nil {
		// A stale answer is how Act 3 is carried: every tag, page and file
		// was invalidated after the cut, asked for, and served from the
		// store because the upstream could not be reached (ruling R3).
		fmt.Fprintf(b, "   (act 3: %s)", plural(cutStale, "stale answer", "stale answers"))
	}
	b.WriteString("\n")

	// The notes.
	if retried {
		b.WriteString("  * passed on its retry, after a failure in act 1\n")
	}
	if acts[0] != nil {
		var after int64
		for _, a := range acts[1:] {
			if a != nil {
				after += a.DockerHubPulls
			}
		}
		fmt.Fprintf(b, "  Docker Hub pulls used: %d in act 1", acts[0].DockerHubPulls)
		if acts[1] != nil {
			fmt.Fprintf(b, ", %d after", after)
		}
		b.WriteString("\n")
	}
	var dedup int64
	for _, a := range acts {
		if a != nil {
			dedup = max(dedup, a.DedupSavedBytes)
		}
	}
	if dedup > 0 {
		fmt.Fprintf(b, "  Layers shared between registries: %s stored once\n", HumanBytes(dedup))
	}
	// Ruling R2: the builds run side by side, and every one of them pulls its
	// base image — and the pypi build its uv binary, copied from ghcr.io —
	// through the oci repos, so a row is a format, not a build.
	oci, others := false, false
	for _, n := range names {
		if formats[n] == "oci" {
			oci = true
		} else {
			others = true
		}
	}
	if oci && others {
		b.WriteString("  Every build pulls its base image and any other image it copies from through the oci repos:\n" +
			"  those bytes count in the oci row.\n")
	}
	for _, v := range s.Honest() {
		fmt.Fprintf(b, "  ! %s\n", v)
	}
}

// plural writes n and the noun that agrees with it.
func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// HumanBytes writes a byte count in decimal units, as the spec's board does:
// "0 B", "999 B", "1.2 kB", "612 MB". Under ten units it keeps one decimal,
// above it none; a count that rounds to 1000 of a unit is written in the
// next one.
func HumanBytes(n int64) string {
	if n <= 0 {
		return "0 B"
	}
	if n < 1000 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"kB", "MB", "GB", "TB", "PB"}
	v := float64(n) / 1000
	u := 0
	for v >= 999.5 && u < len(units)-1 {
		v /= 1000
		u++
	}
	if r := math.Round(v*10) / 10; r < 10 {
		return fmt.Sprintf("%.1f %s", r, units[u])
	}
	return fmt.Sprintf("%d %s", int64(math.Round(v)), units[u])
}

// formatSeconds writes a job's time as the board does: "58s", "1m42s",
// "2h03m", rounded to the second.
func formatSeconds(secs float64) string {
	s := int64(math.Round(secs))
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm%02ds", s/60, s%60)
	}
	return fmt.Sprintf("%dh%02dm", s/3600, s%3600/60)
}

// padLeft and padRight pad to a width in runes: the board holds ✗, → and —,
// which are one column each and several bytes.
func padLeft(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return strings.Repeat(" ", width-n) + s
	}
	return s
}

func padRight(s string, width int) string {
	if n := utf8.RuneCountInString(s); n < width {
		return s + strings.Repeat(" ", width-n)
	}
	return s
}
