// Command runner is the KissMirror demo's orchestrator (demo spec §7): it runs
// in a container of demo/compose.yaml, on the builders network, with the
// Docker socket, and drives three acts of real builds through KissMirror —
// cold, warm, and with the mirror cut off from the internet — then prints the
// scoreboard and writes summary.json.
//
// It is started by demo/run.sh (`docker compose run --rm demo [--quick]`),
// never by hand; the defaults of its flags are the paths and names of that
// container.
//
// Exit codes: 0 every job succeeded and the figures are honest; 1 a job failed,
// the stack failed during an act, or the honesty check (Summary.Honest) found
// that BuildKit kept something between acts; 2 the preflight failed; 130 and
// 143 interrupted by SIGINT and SIGTERM.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type options struct {
	quick     bool
	keep      bool
	plain     bool
	workloads string // the workload directories, read-only
	out       string // summary.json and logs/, as this process sees them
	shownOut  string // the same directory as the person at the terminal sees it
	mirror    string // KissMirror's main listener on the builders network
	buildkit  string // buildkitd's address on the builders network
	dashboard string // KissMirror's dashboard as the person's browser reaches it
}

// runner holds what the acts share. It is used from one goroutine, except
// for ui (wrapped in syncUI) and the fields the acts' goroutines only read.
type runner struct {
	opts     options
	ui       UI
	docker   Docker
	buildkit BuildKit
	mirror   *Mirror
	stack    Stack

	// How long to wait for KissMirror to answer /_health, and for a restarted
	// buildkitd to list its workers. Fields rather than constants so that the
	// tests do not wait a minute for a failure they provoke.
	healthWait   time.Duration
	buildkitWait time.Duration
	figuresWait  time.Duration // for KissMirror's aggregates pass after Act 1

	buildkitImage string // what BuildKit's container runs, read once
	disconnected  bool   // Act 3 cut KissMirror off and nobody has reconnected it yet
	status        Status // KissMirror's /_status at the preflight: the repos and their upstreams
}

func main() {
	os.Exit(realMain(os.Args[1:], os.Stdout, os.Stderr))
}

func realMain(args []string, stdout, stderr io.Writer) int {
	opts, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go watchSignals(ctx, sigs, cancel)

	r := newRunner(opts, NewUI(stdout, !opts.plain && isTerminal(stdout)))
	return r.execute(ctx)
}

func parseFlags(args []string, stderr io.Writer) (options, error) {
	fs := flag.NewFlagSet("runner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o options
	fs.BoolVar(&o.quick, "quick", false, "small workloads (CI, slow connections)")
	fs.BoolVar(&o.keep, "keep", false, "KissMirror stays up after the run (run.sh acts on it; the runner only says so)")
	fs.BoolVar(&o.plain, "plain", false, "one plain line per event even on a terminal")
	fs.StringVar(&o.workloads, "workloads", "/demo/workloads", "the workload directories")
	fs.StringVar(&o.out, "out", "/demo/out", "where summary.json and logs/ are written")
	fs.StringVar(&o.shownOut, "shown-out", "demo/out", "the output directory as printed to the person")
	fs.StringVar(&o.mirror, "mirror", "http://kissmirror:8080", "KissMirror's main listener")
	fs.StringVar(&o.buildkit, "buildkit", "tcp://buildkit:1234", "buildkitd's address")
	fs.StringVar(&o.dashboard, "dashboard", envOr("KISSMIRROR_DEMO_DASHBOARD", "http://localhost:8080/"),
		"KissMirror's dashboard, for the banner")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "runner: unexpected argument %q\n", fs.Arg(0))
		return o, errors.New("usage")
	}
	return o, nil
}

func newRunner(opts options, ui UI) *runner {
	return &runner{
		opts:     opts,
		ui:       &syncUI{ui: ui},
		docker:   Docker{Bin: "docker"},
		buildkit: BuildKit{Bin: "buildctl", Addr: opts.buildkit},
		mirror:   NewMirror(opts.mirror),
		stack:    DefaultStack,

		// run.sh starts KissMirror just before the runner, and a store opens
		// its index first; buildkitd on an empty state volume initialises its
		// snapshotter. Both take seconds; these are far above that.
		healthWait:   60 * time.Second,
		buildkitWait: 90 * time.Second,
		// The aggregates pass runs every 30 seconds; one full period and a
		// margin for a pass that is slow on a large index.
		figuresWait: 45 * time.Second,
	}
}

// execute is the whole run: preflight, the acts, summary.json, the
// scoreboard. It returns the exit code.
func (r *runner) execute(ctx context.Context) int {
	sum := Summary{
		Version:   1,
		Mode:      "full",
		StartedAt: time.Now().UTC().Truncate(time.Second),
		Acts:      []ActSummary{},
		Coming:    []string{},
	}
	if r.opts.quick {
		sum.Mode = "quick"
	}
	r.ui.Banner(r.opts.dashboard, sum.Mode)

	code := r.perform(ctx, &sum)

	if err := r.prepareOut(false); err == nil {
		if err := sum.Write(filepath.Join(r.opts.out, "summary.json")); err != nil {
			r.ui.Note("could not write summary.json: " + err.Error())
		}
	}
	r.ui.Final(sum)
	if r.opts.keep {
		r.ui.Note("KissMirror stays up: " + r.opts.dashboard)
	}
	return code
}

// perform fills sum and returns the exit code; execute does the output.
func (r *runner) perform(ctx context.Context, sum *Summary) int {
	if err := r.prepareOut(true); err != nil {
		sum.Failure = err.Error()
		r.ui.Note(sum.Failure)
		return r.exitCode(ctx, 2)
	}
	st, ws, coming, err := r.preflight(ctx)
	if err != nil {
		sum.Failure = strings.TrimPrefix(err.Error(), errPreflight.Error()+": ")
		// A signal kills the check that was running, which then reads like
		// a broken stack ("the Docker daemon does not answer … signal:
		// killed"): the signal is the reason, as in acts.
		if ctx.Err() != nil {
			sum.Failure = context.Cause(ctx).Error()
		}
		r.ui.Note(sum.Failure)
		return r.exitCode(ctx, 2)
	}
	sum.KissMirrorVersion, sum.Coming = st.Version, coming

	allOK, err := r.acts(ctx, st, ws, sum)
	if err != nil {
		sum.Failure = err.Error()
		r.ui.Note(sum.Failure)
		return r.exitCode(ctx, 1)
	}
	sum.Complete = true
	if !allOK || len(sum.Honest()) > 0 {
		return 1
	}
	return 0
}

// prepareOut makes the output directory and, at the start of a run, empties
// logs/ of the previous run's files, so that a quick run does not leave a
// full run's logs beside its own. run.sh creates both directories as the
// person running it; this process runs as root in its container, and on a
// Linux host the files it writes are root's, but deletable by their owner
// because the directories are theirs.
func (r *runner) prepareOut(clean bool) error {
	logs := filepath.Join(r.opts.out, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		return fmt.Errorf("output directory: %w", err)
	}
	if !clean {
		return nil
	}
	old, _ := filepath.Glob(filepath.Join(logs, "*.log"))
	for _, f := range old {
		if err := os.Remove(f); err != nil {
			return fmt.Errorf("output directory: %w", err)
		}
	}
	return nil
}

// interrupted is the cancellation cause a signal leaves on the run's context.
type interrupted struct{ sig os.Signal }

func (i interrupted) Error() string {
	switch i.sig {
	case syscall.SIGINT:
		return "interrupted (SIGINT)"
	case syscall.SIGTERM:
		return "interrupted (SIGTERM)"
	}
	return "interrupted by " + i.sig.String()
}

// watchSignals cancels the run on the first SIGINT or SIGTERM. The builds
// see the cancelled context and stop; acts reconnects KissMirror on its way
// out; execute still writes summary.json (complete false) and the partial
// scoreboard. A second signal is not waited for: the first one's path out is
// short, and docker stops the container itself if it has to.
func watchSignals(ctx context.Context, sigs <-chan os.Signal, cancel context.CancelCauseFunc) {
	select {
	case s := <-sigs:
		cancel(interrupted{sig: s})
	case <-ctx.Done():
	}
}

// exitCode is 128 + the signal's number when a signal stopped the run (the
// shell's convention: 130 for SIGINT, 143 for SIGTERM), else fallback.
func (r *runner) exitCode(ctx context.Context, fallback int) int {
	var in interrupted
	if errors.As(context.Cause(ctx), &in) {
		if s, ok := in.sig.(syscall.Signal); ok {
			return 128 + int(s)
		}
		return 130
	}
	return fallback
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// isTerminal says whether w is a character device: `docker compose run`
// allocates a TTY when run.sh's own output is one, and not in CI.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// syncUI serialises the calls into the UI: the jobs of an act finish in
// their own goroutines and the live counters tick in another, and a UI that
// redraws lines in place must see one call at a time.
type syncUI struct {
	mu sync.Mutex
	ui UI
}

func (s *syncUI) Banner(d, mode string) { s.mu.Lock(); defer s.mu.Unlock(); s.ui.Banner(d, mode) }
func (s *syncUI) ActStart(act string, jobs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.ActStart(act, jobs)
}
func (s *syncUI) JobProgress(job string, elapsed time.Duration, upstreamBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.JobProgress(job, elapsed, upstreamBytes)
}
func (s *syncUI) JobDone(job string, ok, retried bool, elapsed time.Duration, tail []string, logPath string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.JobDone(job, ok, retried, elapsed, tail, logPath)
}
func (s *syncUI) ActDone(act string, elapsed time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.ActDone(act, elapsed)
}
func (s *syncUI) Note(msg string) { s.mu.Lock(); defer s.mu.Unlock(); s.ui.Note(msg) }
func (s *syncUI) Final(sum Summary) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ui.Final(sum)
}
