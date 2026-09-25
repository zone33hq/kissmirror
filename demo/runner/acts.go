package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// The three acts of demo spec §7.3, and the reconnect that ends every run.

// actNames is the order of the acts; the names are summary.json's.
var actNames = []string{"cold", "warm", "cut"}

// jobTimeout bounds one build. A full cold run takes a few minutes on a good
// connection; a build still going after this long is stuck, not slow, and the
// run should say so rather than hang a nightly job until its own timeout.
const jobTimeout = 45 * time.Minute

// progressEvery is how often the live "from internet" counters are refreshed.
const progressEvery = 500 * time.Millisecond

// tailLines is how much of a failed job's log is printed under it.
const tailLines = 30

// acts runs the three acts in order and records each in sum. It returns
// whether every job succeeded, and an error when the run had to stop early
// (a signal, or the stack itself failing: BuildKit not restarting, KissMirror
// not answering).
//
// KissMirror is reconnected to the internet on the way out, whatever the way
// out is — the end of Act 3, a failure, a signal cancelling ctx, a panic — and
// before anything else is printed: a person who stops the demo with Ctrl-C
// must not be left with a mirror that has no way out.
func (r *runner) acts(ctx context.Context, st Status, ws []Workload, sum *Summary) (allOK bool, err error) {
	defer r.reconnect()
	r.status = st
	formats := st.Formats()
	var repos []string
	for _, rp := range st.Repos {
		if rp.Configured {
			repos = append(repos, rp.Name)
		}
	}
	sort.Strings(repos)

	allOK = true
	for _, name := range actNames {
		if ctx.Err() != nil {
			return allOK, context.Cause(ctx)
		}
		a, ok, err := r.act(ctx, name, ws, formats, repos)
		if a != nil {
			sum.Acts = append(sum.Acts, *a)
		}
		allOK = allOK && ok
		if err != nil {
			// A signal kills whatever docker command was running, and its
			// "signal: killed" says nothing a person needs: the signal is
			// the reason the run stopped.
			if ctx.Err() != nil {
				return allOK, context.Cause(ctx)
			}
			return allOK, err
		}
	}
	if ctx.Err() != nil {
		// The signal arrived after the last build: the acts all ran, but
		// the run was still interrupted, and says so.
		return allOK, context.Cause(ctx)
	}
	return allOK, nil
}

// act runs one act. The ActSummary is returned whenever the builds started,
// even when the act was interrupted, so that summary.json keeps what ran.
func (r *runner) act(ctx context.Context, name string, ws []Workload, formats map[string][]string, repos []string) (*ActSummary, bool, error) {
	if name == "cut" {
		if err := r.cut(ctx, repos); err != nil {
			return nil, false, err
		}
	}
	if err := r.resetBuildKit(ctx); err != nil {
		return nil, false, err
	}
	before, err := r.mirror.Metrics(ctx)
	if err != nil {
		return nil, false, err
	}

	jobs := make([]string, len(ws))
	for i, w := range ws {
		jobs[i] = w.Name
	}
	r.ui.ActStart(name, jobs)
	start := time.Now()

	// The live counters: while the builds run, /_metrics is read every
	// progressEvery and each running job is shown the bytes its format's repos
	// fetched since the act began. A failed read skips one refresh; the
	// figures that count are the two snapshots around the act.
	var (
		mu      sync.Mutex
		running = map[string]bool{}
	)
	for _, j := range jobs {
		running[j] = true
	}
	stop := make(chan struct{})
	var progress sync.WaitGroup
	progress.Add(1)
	go func() {
		defer progress.Done()
		t := time.NewTicker(progressEvery)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			now, err := r.mirror.Metrics(ctx)
			if err != nil {
				continue
			}
			mu.Lock()
			for _, w := range ws {
				if running[w.Name] {
					r.ui.JobProgress(w.Name, time.Since(start), Measure(before, now, formats[w.Format]).UpstreamBytes)
				}
			}
			mu.Unlock()
		}
	}()

	rows := make([]RowSummary, len(ws))
	var wg sync.WaitGroup
	for i, w := range ws {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows[i] = r.job(ctx, name, w)
			mu.Lock()
			running[w.Name] = false
			mu.Unlock()
		}()
	}
	wg.Wait()
	close(stop)
	progress.Wait()

	// The act's time is its builds' (demo spec §8 and D5): the audience waited
	// for them, side by side; what follows is the demo reading figures.
	took := time.Since(start)
	buildsEnd := start.Add(took)
	a := &ActSummary{Name: name, Seconds: took.Seconds(), Rows: rows}
	ok := true
	for _, row := range rows {
		ok = ok && row.OK
	}
	r.ui.ActDone(name, took)

	// The closing snapshot is taken even when a signal cancelled ctx, so
	// that an interrupted act still records what it fetched. When it cannot
	// be read, the act is still recorded — its builds ran, passed or failed,
	// and took the time they took — with no figures, and the run stops: the
	// acts after it would be measured against nothing.
	after, err := r.metricsNow(ctx)
	if err != nil {
		return a, ok, fmt.Errorf("KissMirror's figures after %s: %w", actTitle(name), err)
	}
	a.DockerHubPulls = DockerHubPulls(before, after)
	for i, w := range ws {
		f := Measure(before, after, formats[w.Format])
		a.Rows[i].UpstreamBytes, a.Rows[i].Results, a.Rows[i].Requests = f.UpstreamBytes, f.Results, f.Requests
	}

	// The dedup gauge is not a counter the requests move: KissMirror's
	// aggregates pass recomputes it every 30 seconds. Read right after Act 1's
	// builds it still says what the store held before them (0, on the first
	// run: the live run showed it). So after the act that fills the store,
	// the runner waits for a pass that began after the builds ended, then
	// reads it again, with a context of its own: the wait may take most of
	// the 30 seconds. Acts 2 and 3 store nothing new, and after that wait the
	// gauge is already current for them.
	dedup := after
	if name == "cold" && ctx.Err() == nil {
		r.ui.Note("waiting for KissMirror's figures pass, which refreshes the dedup figure every 30 s…")
		if err := r.mirror.WaitFigures(ctx, buildsEnd, r.figuresWait); err != nil {
			if ctx.Err() == nil {
				r.ui.Note(err.Error() + "; the dedup figure may lag")
			}
		} else if snap, err := r.metricsNow(ctx); err != nil {
			r.ui.Note("could not read KissMirror's figures again: " + err.Error() + "; the dedup figure may lag")
		} else {
			dedup = snap
		}
	}
	a.DedupSavedBytes = int64(dedup.Sum("kissmirror_blob_dedup_saved_bytes", nil))
	return a, ok, nil
}

// metricsNow reads /_metrics once, with ten seconds of its own: a closing
// figure is read even when a signal has cancelled the run's context.
func (r *runner) metricsNow(ctx context.Context) (Snapshot, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return r.mirror.Metrics(ctx)
}

// job builds one workload and returns its row, figures not yet filled in.
// Act 1 retries a failed build once, because the internet may be flaky and
// that is not what the demo is about; Acts 2 and 3 never do, because a
// failure there is KissMirror's, and showing it is the point.
func (r *runner) job(ctx context.Context, act string, w Workload) RowSummary {
	row := RowSummary{Workload: w.Name, Format: w.Format, Results: Results{}}
	logName := act + "-" + w.Name + ".log"
	logPath := filepath.Join(r.opts.out, "logs", logName)
	shown := filepath.Join(r.opts.shownOut, "logs", logName)
	start := time.Now()

	err := func() error {
		args, err := w.BuildArgs(r.opts.quick, r.mirror.Ref())
		if err != nil {
			return err
		}
		f, err := os.Create(logPath)
		if err != nil {
			return err
		}
		defer f.Close()
		jctx, cancel := context.WithTimeout(ctx, jobTimeout)
		defer cancel()
		err = r.buildkit.Build(jctx, w.Dir, args, f)
		if err != nil && act == "cold" && ctx.Err() == nil {
			why := r.failureReason(logPath, err)
			fmt.Fprintf(f, "\n--- the build failed (%s); Act 1 retries once\n\n", why)
			r.ui.Note(fmt.Sprintf("%s failed in act 1 and is retried once: %s", w.Name, why))
			row.Retried = true
			err = r.buildkit.Build(jctx, w.Dir, args, f)
		}
		return err
	}()
	// A retried job's time includes its failed first attempt: it is how long
	// the row took in that act, which is what the scoreboard's column says,
	// and the retry mark next to it tells why it is longer.
	elapsed := time.Since(start)
	row.OK = err == nil
	row.Seconds = elapsed.Seconds()

	// An interrupted build's log ends mid-sentence, and the person who
	// pressed Ctrl-C knows why: its tail is not printed, only its path.
	var tail []string
	if !row.OK && ctx.Err() == nil {
		tail = lastLines(logPath, tailLines)
		if len(tail) == 0 {
			tail = []string{err.Error()}
		}
	}
	r.ui.JobDone(w.Name, row.OK, row.Retried, elapsed, tail, shown)
	return row
}

// failureReason says in one line why a build failed, for the retry's note.
// The one cause worth naming is an upstream's rate limit: ECR Public and
// Docker Hub limit anonymous pulls per address, a demo run from a busy
// network meets them, and KissMirror passes the refusal on. The line that
// says 429 carries KissMirror's path, whose first segment is the repo, and
// the repo's upstreams in /_status are the registry to name. Otherwise it is
// the log's last line, which is BuildKit's own summary of the failure.
func (r *runner) failureReason(logPath string, err error) string {
	lines := lastLines(logPath, 200)
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		lower := strings.ToLower(l)
		if !strings.Contains(l, "429") && !strings.Contains(lower, "toomanyrequests") &&
			!strings.Contains(lower, "too many requests") {
			continue
		}
		if reg := r.registryIn(l); reg != "" {
			return reg + " refused KissMirror with 429 Too Many Requests: its anonymous limit for this address is spent for now"
		}
		return "an upstream refused KissMirror with 429 Too Many Requests: " + strings.TrimSpace(l)
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return err.Error()
}

// registryIn names the upstreams of the repo a KissMirror path in line
// belongs to: the repo whose "/name/" comes first in the line (in
// "/v2/ecr-public/docker/library/python", ecr-public, not docker). Empty when
// no configured repo appears.
func (r *runner) registryIn(line string) string {
	best, at := "", -1
	for _, rp := range r.status.Repos {
		if !rp.Configured || len(rp.Upstreams) == 0 {
			continue
		}
		i := strings.Index(line, "/"+rp.Name+"/")
		if i < 0 || (at >= 0 && i >= at) {
			continue
		}
		names := make([]string, len(rp.Upstreams))
		for j, u := range rp.Upstreams {
			names[j] = u.Name
		}
		best, at = strings.Join(names, ", "), i
	}
	return best
}

// cut disconnects KissMirror from the egress network, then marks every object
// of every configured repo for revalidation (brief ruling R3). Without the
// second step, whether Act 3 shows a stale answer at all depends on timing: a
// tag looked up in Act 2 less than 30 seconds ago is still fresh and answers
// hit. Invalidated, every tag, pypi page and raw file is revalidated on its
// next request, the revalidation fails because there is no way out, and the
// cached copy answers stale — which is the behaviour Act 3 exists to show.
//
// The admin listener is on the container's loopback, so the command runs
// inside the container, with the binary's own admin client.
func (r *runner) cut(ctx context.Context, repos []string) error {
	// Marked before the call: a disconnect that failed half-way is still
	// undone on the way out, and reconnect takes a container that is still
	// connected for what it is.
	r.disconnected = true
	if err := r.docker.Disconnect(ctx, r.stack.Egress, r.stack.KissMirror); err != nil {
		return fmt.Errorf("cutting KissMirror off: %w", err)
	}
	r.ui.Note("KissMirror disconnected from " + r.stack.Egress + ": it has no way to the internet")
	for _, repo := range repos {
		if _, err := r.docker.Exec(ctx, r.stack.KissMirror,
			"/kissmirror", "admin", "--config", r.stack.KissMirrorCfg, "invalidate", repo); err != nil {
			return fmt.Errorf("invalidating %s: %w", repo, err)
		}
	}
	r.ui.Note(fmt.Sprintf("every cached tag, page and file of the %d repos is due for revalidation", len(repos)))
	return nil
}

// reconnect undoes cut. It runs on every way out of acts (deferred), with a
// context of its own: the run's may be cancelled by the very signal that
// brought us here.
func (r *runner) reconnect() {
	if !r.disconnected {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := r.docker.Connect(ctx, r.stack.Egress, r.stack.KissMirror)
	switch {
	case err == nil:
		r.disconnected = false
		r.ui.Note("KissMirror reconnected to the internet")
	case strings.Contains(err.Error(), "already exists"):
		// The daemon's answer for a container already on the network: the
		// disconnect failed, so there was nothing to undo.
		r.disconnected = false
		r.ui.Note("KissMirror is still connected to the internet")
	default:
		r.ui.Note(fmt.Sprintf("could not reconnect KissMirror to the internet: %v\n"+
			"  run: docker network connect %s %s", err, r.stack.Egress, r.stack.KissMirror))
	}
}

// resetBuildKit gives the act a BuildKit with nothing in it (demo spec §2:
// nothing in the numbers is borrowed from another cache).
//
// How: stop the compose-created container, empty its state volume from a
// throwaway container, start it again. The alternatives were weighed:
//   - removing the container and the volume and recreating both with
//     `docker run` would duplicate compose.yaml's definition in Go, and the
//     buildkitd.toml bind mount needs a host path the runner does not know
//     (compose resolved it on the host; this process is in a container);
//   - state on a tmpfs, emptied by a restart, holds the unpacked wheels and
//     toolchain in the VM's memory, several gigabytes in a full run;
//   - `buildctl prune --all` leaves the content store's metadata and
//     whatever it does not consider cache, and "prune removed everything" is
//     a claim to prove rather than to assume.
//
// Emptying the volume is complete by construction, and the check after the
// deletion fails the act if anything is left. The proof that no layer
// survived is in the figures (R4, Summary.Honest): an Act 2 that asked the
// mirror for less than Act 1 fetched would mean BuildKit kept something.
func (r *runner) resetBuildKit(ctx context.Context) error {
	if r.buildkitImage == "" {
		img, err := r.docker.Image(ctx, r.stack.BuildKit)
		if err != nil {
			return fmt.Errorf("resetting BuildKit: %w", err)
		}
		r.buildkitImage = img
	}
	if err := r.docker.Stop(ctx, r.stack.BuildKit); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	if err := r.docker.EmptyVolume(ctx, r.stack.ResetContainer, r.buildkitImage, r.stack.BuildKitVolume); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	if err := r.docker.Start(ctx, r.stack.BuildKit); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	if err := r.buildkit.WaitReady(ctx, r.buildkitWait); err != nil {
		return fmt.Errorf("resetting BuildKit: %w", err)
	}
	r.ui.Note("BuildKit restarted on an empty state volume")
	return nil
}

// lastLines returns the last n lines of a file; nothing if it cannot be read.
func lastLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return lines
}
