package main

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// UI is what the audience sees while the run goes on (spec §8). The runner
// calls it from several goroutines — a ticker for progress, one goroutine
// per build for its end — so every implementation serialises its calls.
type UI interface {
	Banner(dashboardURL, mode string)
	ActStart(act string, jobs []string) // act: "cold" | "warm" | "cut"
	// JobProgress is called every 500 ms per running job with its elapsed
	// time and the bytes its format has fetched from the internet so far
	// in this act. The plain UI ignores it.
	JobProgress(job string, elapsed time.Duration, upstreamBytes int64)
	JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string)
	ActDone(act string, elapsed time.Duration)
	Note(msg string) // preflight lines, "reconnected to the internet", …
	Final(s Summary) // prints RenderScoreboard
}

// NewUI returns the terminal UI when tty is true — a spinner and a live
// "from internet" counter per job, redrawn in place — and otherwise the
// plain one: one line per event and no escape, for CI logs and the live
// test. Neither needs a TUI library: four ANSI controls do (cursor up,
// clear the line, clear to the end of the screen, colour).
func NewUI(w io.Writer, tty bool) UI {
	if tty {
		return &ttyUI{w: w}
	}
	return &plainUI{w: w}
}

// The pieces both UIs write the same way.

func bannerLines(dashboardURL, mode string) []string {
	lines := []string{"KissMirror demo — dashboard: " + dashboardURL}
	if mode == "quick" {
		lines = append(lines, "Quick run: the small workloads.")
	}
	return lines
}

// doneLine is a finished job: "  ✓ oci    1m42s", with its mark coloured by
// the caller when it can.
func doneLine(mark, job string, width int, retried bool, elapsed time.Duration) string {
	s := fmt.Sprintf("  %s %s  %s", mark, padRight(job, width), padLeft(formatSeconds(elapsed.Seconds()), 5))
	if retried {
		s += " (retried)"
	}
	return s
}

// failureLines are what a failed job leaves on the screen: the end of its
// log, where the reason usually is, and where the rest is.
func failureLines(job string, tail []string, logPath string) []string {
	if len(tail) == 0 {
		return []string{fmt.Sprintf("  %s failed; its log: %s", job, logPath)}
	}
	lines := []string{fmt.Sprintf("  %s failed; the end of its log (%s):", job, logPath)}
	for _, l := range tail {
		lines = append(lines, "    | "+l)
	}
	return lines
}

func jobsWidth(jobs []string) int {
	w := 0
	for _, j := range jobs {
		w = max(w, utf8.RuneCountInString(j))
	}
	return w
}

// plainUI writes one line per event.
type plainUI struct {
	mu    sync.Mutex
	w     io.Writer
	width int
}

func (u *plainUI) println(lines ...string) {
	for _, l := range lines {
		fmt.Fprintln(u.w, l)
	}
}

func (u *plainUI) Banner(dashboardURL, mode string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.println(bannerLines(dashboardURL, mode)...)
}

func (u *plainUI) ActStart(act string, jobs []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.width = jobsWidth(jobs)
	u.println("", actTitle(act))
	for _, j := range jobs {
		u.println(fmt.Sprintf("  · %s  started", padRight(j, u.width)))
	}
}

func (u *plainUI) JobProgress(string, time.Duration, int64) {}

func (u *plainUI) JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	mark := "✓"
	if !ok {
		mark = "✗"
	}
	u.println(doneLine(mark, job, u.width, retried, elapsed))
	if !ok {
		u.println(failureLines(job, tail, logPath)...)
	}
}

func (u *plainUI) ActDone(act string, elapsed time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.println("  done in " + formatSeconds(elapsed.Seconds()))
}

func (u *plainUI) Note(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.println(msg)
}

func (u *plainUI) Final(s Summary) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprint(u.w, "\n"+RenderScoreboard(s))
}

// The terminal's controls.
const (
	csiUp        = "\x1b[%dA" // cursor up n lines
	csiClearLine = "\r\x1b[2K"
	csiClearDown = "\r\x1b[J" // from the cursor to the end of the screen
	sgrBold      = "\x1b[1m"
	sgrGreen     = "\x1b[32m"
	sgrRed       = "\x1b[31m"
	sgrReset     = "\x1b[0m"
)

// spinner is the Braille spinner most terminal tools use; one frame per
// progress call of a job, so that a job that stops reporting stops turning.
var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

// ttyJob is one line of the act's block.
type ttyJob struct {
	name          string
	frame         int
	elapsed       time.Duration
	upstreamBytes int64
	done, ok      bool
	retried       bool
}

// ttyUI keeps the running act's jobs as a block of lines at the bottom of
// the output and redraws the block in place: cursor up over it, then each
// line cleared and written again. Anything else printed while the block is
// on the screen — a failed job's log, a note — goes above it: the block is
// cleared, the text written, the block drawn again under it. So the block
// is always the last thing on the screen, and the cursor always sits at the
// start of the line below it.
type ttyUI struct {
	mu    sync.Mutex
	w     io.Writer
	jobs  []*ttyJob
	width int
	drawn int // lines of the block now on the screen; 0 when none
}

func (u *ttyUI) job(name string) *ttyJob {
	for _, j := range u.jobs {
		if j.name == name {
			return j
		}
	}
	return nil
}

func (u *ttyUI) line(j *ttyJob) string {
	if j.done {
		mark := sgrGreen + "✓" + sgrReset
		if !j.ok {
			mark = sgrRed + "✗" + sgrReset
		}
		return doneLine(mark, j.name, u.width, j.retried, j.elapsed)
	}
	return fmt.Sprintf("  %c %s  %s   %s from internet",
		spinner[j.frame%len(spinner)], padRight(j.name, u.width),
		padLeft(formatSeconds(j.elapsed.Seconds()), 5), HumanBytes(j.upstreamBytes))
}

// redraw writes the block over itself, or for the first time.
func (u *ttyUI) redraw() {
	var b strings.Builder
	if u.drawn > 0 {
		fmt.Fprintf(&b, csiUp, u.drawn)
	}
	for _, j := range u.jobs {
		b.WriteString(csiClearLine + u.line(j) + "\n")
	}
	u.drawn = len(u.jobs)
	fmt.Fprint(u.w, b.String())
}

// above prints lines above the block, which is drawn again under them.
func (u *ttyUI) above(lines ...string) {
	var b strings.Builder
	if u.drawn > 0 {
		fmt.Fprintf(&b, csiUp, u.drawn)
		b.WriteString(csiClearDown)
	}
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	fmt.Fprint(u.w, b.String())
	if u.drawn > 0 {
		u.drawn = 0
		u.redraw()
	}
}

func (u *ttyUI) Banner(dashboardURL, mode string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	lines := bannerLines(dashboardURL, mode)
	lines[0] = sgrBold + lines[0] + sgrReset
	u.above(lines...)
}

func (u *ttyUI) ActStart(act string, jobs []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	// A block left on the screen by an act that never said it was done
	// stays as it was drawn; the new act starts under it.
	u.drawn = 0
	u.jobs = nil
	for _, name := range jobs {
		u.jobs = append(u.jobs, &ttyJob{name: name})
	}
	u.width = jobsWidth(jobs)
	fmt.Fprint(u.w, "\n"+sgrBold+actTitle(act)+sgrReset+"\n")
	u.redraw()
}

func (u *ttyUI) JobProgress(job string, elapsed time.Duration, upstreamBytes int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.job(job)
	if j == nil || j.done || u.drawn == 0 {
		return
	}
	j.frame++
	j.elapsed, j.upstreamBytes = elapsed, upstreamBytes
	u.redraw()
}

func (u *ttyUI) JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	j := u.job(job)
	if j == nil || u.drawn == 0 {
		return
	}
	j.done, j.ok, j.retried, j.elapsed = true, ok, retried, elapsed
	if ok {
		u.redraw()
		return
	}
	// above draws the block again, with this job's ✗, under its log.
	u.above(failureLines(job, tail, logPath)...)
}

func (u *ttyUI) ActDone(act string, elapsed time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.drawn > 0 {
		u.redraw()
	}
	// The block is final: what follows is written under it, and it is never
	// redrawn again.
	u.drawn = 0
	u.jobs = nil
	fmt.Fprint(u.w, "  done in "+formatSeconds(elapsed.Seconds())+"\n")
}

func (u *ttyUI) Note(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.above(msg)
}

func (u *ttyUI) Final(s Summary) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.drawn = 0
	u.jobs = nil
	fmt.Fprint(u.w, "\n"+RenderScoreboard(s))
}
