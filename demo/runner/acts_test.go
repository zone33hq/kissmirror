package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A whole run against the fakes: three acts, BuildKit emptied before each,
// the cut and the invalidations before Act 3, the reconnect after it, the
// figures of every row from the metrics deltas.
func TestRunThreeActs(t *testing.T) {
	h := newHarness(t)
	if code := h.runner(false).execute(context.Background()); code != 0 {
		t.Fatalf("exit %d, want 0; output:\n%s", code, h.ui.String())
	}
	s := h.summary()
	if !s.Complete || s.Failure != "" || s.Mode != "full" || s.KissMirrorVersion != "v-test" {
		t.Errorf("summary header = complete %v, failure %q, mode %q, version %q", s.Complete, s.Failure, s.Mode, s.KissMirrorVersion)
	}
	if len(s.Acts) != 3 || s.Acts[0].Name != "cold" || s.Acts[1].Name != "warm" || s.Acts[2].Name != "cut" {
		t.Fatalf("acts = %+v", s.Acts)
	}
	for _, w := range []string{"oci", "pypi", "raw"} {
		cold, warm, cut := rowOf(t, s, "cold", w), rowOf(t, s, "warm", w), rowOf(t, s, "cut", w)
		if !cold.OK || !warm.OK || !cut.OK || cold.Retried {
			t.Errorf("%s: ok %v %v %v, retried %v", w, cold.OK, warm.OK, cut.OK, cold.Retried)
		}
		if cold.UpstreamBytes != 1000 || cold.Results["miss"] != 10 || cold.Requests != 10 {
			t.Errorf("%s cold = %d bytes, %v", w, cold.UpstreamBytes, cold.Results)
		}
		if warm.UpstreamBytes != 0 || warm.Results["hit"] != 10 {
			t.Errorf("%s warm = %d bytes, %v", w, warm.UpstreamBytes, warm.Results)
		}
		if cut.Results["stale"] != 10 {
			t.Errorf("%s cut = %v", w, cut.Results)
		}
		if cold.Format != w {
			t.Errorf("%s: format %q", w, cold.Format)
		}
	}
	if s.Acts[0].DedupSavedBytes != 4096 {
		t.Errorf("dedup = %d", s.Acts[0].DedupSavedBytes)
	}
	if strings.Join(s.Coming, " ") != "npm apt rpm apk maven" {
		t.Errorf("coming = %v", s.Coming)
	}

	// BuildKit: stopped, emptied, started and waited for, before every act.
	var reset []string
	for _, c := range h.calls("docker stop", "docker run", "docker start", "buildctl --addr tcp://fake:1234 debug") {
		reset = append(reset, strings.Fields(c)[1])
	}
	if got, want := strings.Join(reset, " "), strings.TrimSpace(strings.Repeat("stop run start --addr ", 3)); got != want {
		t.Errorf("BuildKit reset sequence = %v", reset)
	}
	if run := h.calls("docker run"); len(run) != 3 || !strings.Contains(run[0],
		"--name kissmirror-demo-reset --userns host --network none --entrypoint sh --volume kissmirror-demo-buildkit-state:/state moby/buildkit:fake") {
		t.Errorf("volume emptying = %v", run)
	}
	// A reset container a killed run left behind is removed first: its name
	// is fixed, so that ./demo/run.sh down finds it, and a second one of the
	// same name could not start.
	if rm := h.calls("docker rm -f kissmirror-demo-reset"); len(rm) != 3 {
		t.Errorf("leftover reset containers removed %d times, want 3", len(rm))
	}
	if n := strings.Count(h.ui.String(), "BuildKit restarted on an empty state volume"); n != 3 {
		t.Errorf("the reset is announced %d times, want once per act:\n%s", n, h.ui.String())
	}

	// The cut: disconnect, then every configured repo invalidated (not the
	// unconfigured one), then Act 3's builds, then the reconnect.
	h.assertReconnected()
	var order []string
	for _, line := range h.readLog() {
		switch {
		case strings.HasPrefix(line, "docker network disconnect"):
			order = append(order, "disconnect")
		case strings.HasPrefix(line, "docker exec"):
			f := strings.Fields(line)
			order = append(order, "invalidate "+f[len(f)-1])
			if !strings.Contains(line, "docker exec kissmirror-demo /kissmirror admin --config /etc/kissmirror.yaml invalidate") {
				t.Errorf("invalidation call = %q", line)
			}
		case strings.HasPrefix(line, "docker network connect"):
			order = append(order, "connect")
		case strings.HasPrefix(line, "buildctl") && strings.Contains(line, " build ") && len(order) > 0 && order[len(order)-1] != "build":
			order = append(order, "build")
		}
	}
	want := "disconnect,invalidate docker,invalidate ghcr,invalidate golang,invalidate pypi,build,connect"
	if got := strings.Join(order, ","); got != want {
		t.Errorf("act 3 order = %s\nwant %s", got, want)
	}

	// One log per act and job.
	logs, _ := filepath.Glob(filepath.Join(h.dir, "out", "logs", "*.log"))
	if len(logs) != 9 {
		t.Errorf("logs = %v", logs)
	}
	if !strings.Contains(h.ui.String(), "reconnected") {
		t.Errorf("the output does not say KissMirror was reconnected:\n%s", h.ui.String())
	}
}

func TestRunQuickUsesQuickArgs(t *testing.T) {
	h := newHarness(t)
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Fatalf("exit %d; output:\n%s", code, h.ui.String())
	}
	if s := h.summary(); s.Mode != "quick" {
		t.Errorf("mode = %q", s.Mode)
	}
	builds := strings.Join(h.calls("buildctl --addr tcp://fake:1234 build"), "\n")
	for _, want := range []string{
		"--opt build-arg:REQUIREMENTS=requirements-quick.txt",
		"--opt build-arg:EXTRAS=extras-quick",
		"--opt build-arg:INDEX=" + h.srv.URL + "/pypi/simple/",
		"--opt build-arg:MIRROR_HOST=" + strings.TrimPrefix(h.srv.URL, "http://"),
		"--no-cache",
	} {
		if !strings.Contains(builds, want) {
			t.Errorf("no build has %q:\n%s", want, builds)
		}
	}
}

// KissMirror is reconnected on every way out of the acts once it has been cut
// off, and never touched when it was not.
func TestReconnectOnEveryExitPath(t *testing.T) {
	for _, tc := range []struct {
		name         string
		env          map[string]string
		wantCode     int
		wantComplete bool
		cut          bool // whether Act 3 got as far as the disconnect
		// buildkitWait, when set, replaces the harness's budget: the case in
		// which buildkitd never answers waits for all of it.
		buildkitWait time.Duration
	}{
		{"a job fails in act 3", map[string]string{"FAKE_BUILD_FAIL": "cut:raw"}, 1, true, true, 0},
		{"a job fails in act 2", map[string]string{"FAKE_BUILD_FAIL": "warm:pypi"}, 1, true, true, 0},
		{"the invalidation fails", map[string]string{"FAKE_FAIL": "exec"}, 1, false, true, 0},
		{"the disconnect fails", map[string]string{"FAKE_FAIL": "network-disconnect"}, 1, false, true, 0},
		{"buildkit never restarts", map[string]string{"FAKE_FAIL": "start"}, 1, false, false, 0},
		{"buildkitd never answers", map[string]string{"FAKE_FAIL": "workers"}, 1, false, false, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			r := h.runner(true)
			if tc.buildkitWait > 0 {
				r.buildkitWait = tc.buildkitWait
			}
			code := r.execute(context.Background())
			if code != tc.wantCode {
				t.Errorf("exit %d, want %d; output:\n%s", code, tc.wantCode, h.ui.String())
			}
			s := h.summary()
			if s.Complete != tc.wantComplete {
				t.Errorf("complete = %v, want %v (failure %q)", s.Complete, tc.wantComplete, s.Failure)
			}
			if !tc.wantComplete && s.Failure == "" {
				t.Error("an incomplete run has no failure")
			}
			if tc.cut {
				h.assertReconnected()
			} else if n := h.networkCalls(); len(n) != 0 {
				t.Errorf("network calls without a cut: %v", n)
			}
			// A disconnect that failed left KissMirror connected; the
			// reconnect finding it so is not an error to shout about.
			if out := h.ui.String(); strings.Contains(out, "could not reconnect") {
				t.Errorf("a spurious reconnect failure:\n%s", out)
			}
		})
	}
}

// A buildkitd that takes longer than a second to answer its first call still
// gets its run. The fake stands in for the process start that a machine busy
// with other work (a whole-tree test run, a race run, a build) can stretch
// past a second: the runner's budget for BuildKit is what the harness sets,
// and a budget sized for the test in which BuildKit never answers made the
// healthy runs fail on such a machine.
func TestSlowBuildKitAnswerStillRuns(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_WORKERS_SLEEP", "1.5")
	if code := h.runner(true).execute(context.Background()); code != 0 {
		t.Fatalf("exit %d; output:\n%s", code, h.ui.String())
	}
	if s := h.summary(); !s.Complete {
		t.Errorf("incomplete run: %q", s.Failure)
	}
}

// A signal in the middle of Act 3: the builds stop, KissMirror is reconnected,
// the summary says the run is incomplete and keeps the three acts, and the
// exit code is the signal's.
func TestSignalDuringCutReconnects(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_SLEEP", "1")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		for ctx.Err() == nil {
			if len(h.calls("buildctl --addr tcp://fake:1234 build")) > 6 && len(h.calls("docker network disconnect")) == 1 {
				cancel(interrupted{sig: syscall.SIGTERM})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	code := h.runner(true).execute(ctx)
	if code != 143 {
		t.Errorf("exit %d, want 143; output:\n%s", code, h.ui.String())
	}
	h.assertReconnected()
	s := h.summary()
	if s.Complete || !strings.Contains(s.Failure, "interrupted") {
		t.Errorf("complete %v, failure %q", s.Complete, s.Failure)
	}
	if len(s.Acts) != 3 {
		t.Fatalf("acts = %d, want the three that started", len(s.Acts))
	}
	for _, r := range s.Acts[2].Rows {
		if r.OK {
			t.Errorf("act 3 row %s ok although it was interrupted", r.Workload)
		}
	}
	// The reconnect is printed before the scoreboard.
	out := h.ui.String()
	if i, j := strings.Index(out, "reconnected"), strings.LastIndex(out, "coming next"); i < 0 || j < 0 || i > j {
		t.Errorf("the reconnect is not reported before the scoreboard:\n%s", out)
	}
}

// A signal while BuildKit is being reset (docker stop killed half-way): the
// failure is the signal, not the killed command's "signal: killed".
func TestSignalDuringResetSaysInterrupted(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_STOP_SLEEP", "2")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		for ctx.Err() == nil {
			if len(h.calls("docker stop")) == 2 {
				cancel(interrupted{sig: syscall.SIGINT})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if code := h.runner(true).execute(ctx); code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	if s := h.summary(); s.Complete || s.Failure != "interrupted (SIGINT)" || len(s.Acts) != 1 {
		t.Errorf("complete %v, failure %q, %d acts; want the interruption and act 1", s.Complete, s.Failure, len(s.Acts))
	}
}

// A signal during the preflight (the live run's Ctrl-C right after the runner
// started): the failure is the signal, not the check the signal killed ("the
// Docker daemon does not answer … signal: killed"), and the exit code is
// 130, not the preflight's 2.
func TestSignalDuringPreflightSaysInterrupted(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(interrupted{sig: syscall.SIGINT})
	if code := h.runner(true).execute(ctx); code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	if s := h.summary(); s.Complete || s.Failure != "interrupted (SIGINT)" || len(s.Acts) != 0 {
		t.Errorf("complete %v, failure %q, %d acts; want the interruption and no act", s.Complete, s.Failure, len(s.Acts))
	}
}

// C1 and D5. KissMirror refreshes the dedup gauge in its aggregates pass, as
// rarely as every 30 seconds; after Act 1 the runner waits for a pass that
// began after the builds, then reads the gauge. Here a pass comes 12 s after
// the last one — longer than the 10 s the closing read may take — and the
// gauge must still be the pass's figure, not the stale one read at the end
// of the builds. The act's time is its builds' wall time: three one-second
// builds side by side take a second, not three, and the wait for the
// figures is not in it.
func TestDedupAfterASlowFiguresPass(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_SLEEP", "1")
	h.set(func(h *harness) { h.figuresEvery = 12 * time.Second })
	r := h.runner(true)
	r.figuresWait = 20 * time.Second
	if code := r.execute(context.Background()); code != 0 {
		t.Fatalf("exit %d; output:\n%s", code, h.ui.String())
	}
	s := h.summary()
	if s.Acts[0].DedupSavedBytes != 4096 {
		t.Errorf("act 1 dedup = %d, want the figure of the pass after the builds (4096)", s.Acts[0].DedupSavedBytes)
	}
	for _, a := range s.Acts {
		if a.Seconds < 1 || a.Seconds > 2.5 {
			t.Errorf("act %s took %.1fs, want the wall time of three parallel one-second builds", a.Name, a.Seconds)
		}
	}
	out := h.ui.String()
	done, wait := strings.Index(out, "done in"), strings.Index(out, "waiting for KissMirror's figures")
	if done < 0 || wait < 0 || wait < done {
		t.Errorf("the act must be done before the wait for the figures is announced:\n%s", out)
	}
}

// M1: the closing /_metrics read fails. The act's rows are kept — the builds
// ran and passed — with empty figures, and the run stops on the error.
func TestClosingFiguresFailureKeepsTheAct(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) { h.metricsDownAt = 3 })
	if code := h.runner(true).execute(context.Background()); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	s := h.summary()
	if s.Complete || !strings.Contains(s.Failure, "/_metrics answered 500") {
		t.Errorf("complete %v, failure %q", s.Complete, s.Failure)
	}
	if len(s.Acts) != 1 || len(s.Acts[0].Rows) != 3 {
		t.Fatalf("acts = %+v, want act 1 and its three rows", s.Acts)
	}
	for _, r := range s.Acts[0].Rows {
		if !r.OK || r.UpstreamBytes != 0 {
			t.Errorf("row %+v, want ok with no figures", r)
		}
	}
}

// M6: a first attempt refused by an upstream's rate limit says which
// registry, on the terminal and in the log, before the retry.
func TestThrottledRetryNamesTheRegistry(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) {
		h.status.Repos = append(h.status.Repos, StatusRepo{Name: "ecr-public", Format: "oci", Configured: true,
			Upstreams: []StatusUpstream{{Name: "public.ecr.aws"}}})
	})
	t.Setenv("FAKE_BUILD_FAIL_ONCE", "cold:oci")
	t.Setenv("FAKE_BUILD_FAIL_MSG", "Error: GET http://kissmirror:8080/v2/ecr-public/docker/library/python/manifests/sha256:0f: "+
		"unexpected status code 429 Too Many Requests")
	// The exit code is not the point: the fake counts both attempts' requests
	// as misses, which the honesty check then flags.
	h.runner(true).execute(context.Background())
	want := "public.ecr.aws refused KissMirror with 429 Too Many Requests"
	if out := h.ui.String(); !strings.Contains(out, "oci failed in act 1") || !strings.Contains(out, want) {
		t.Errorf("the retry does not name the registry:\n%s", out)
	}
	b, _ := os.ReadFile(filepath.Join(h.dir, "out", "logs", "cold-oci.log"))
	if !strings.Contains(string(b), want) {
		t.Errorf("cold-oci.log does not name the registry:\n%s", b)
	}
}

// A SIGINT in Act 1: no cut happened, so nothing is reconnected; 130.
func TestSignalDuringColdAct(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_SLEEP", "1")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	go func() {
		for ctx.Err() == nil {
			if len(h.calls("buildctl --addr tcp://fake:1234 build")) > 0 {
				cancel(interrupted{sig: syscall.SIGINT})
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if code := h.runner(true).execute(ctx); code != 130 {
		t.Errorf("exit %d, want 130", code)
	}
	if n := h.networkCalls(); len(n) != 0 {
		t.Errorf("network calls = %v", n)
	}
	if s := h.summary(); s.Complete || len(s.Acts) != 1 {
		t.Errorf("complete %v, %d acts", s.Complete, len(s.Acts))
	}
}

// Act 1 retries a failed job once; Acts 2 and 3 never retry.
func TestRetryOnlyInColdAct(t *testing.T) {
	h := newHarness(t)
	t.Setenv("FAKE_BUILD_FAIL_ONCE", "cold:oci warm:pypi")
	if code := h.runner(true).execute(context.Background()); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	s := h.summary()
	if r := rowOf(t, s, "cold", "oci"); !r.OK || !r.Retried {
		t.Errorf("cold oci: ok %v retried %v, want a successful retry", r.OK, r.Retried)
	}
	if r := rowOf(t, s, "warm", "pypi"); r.OK || r.Retried {
		t.Errorf("warm pypi: ok %v retried %v, want a failure without retry", r.OK, r.Retried)
	}
	b, err := os.ReadFile(filepath.Join(h.dir, "out", "logs", "cold-oci.log"))
	if err != nil || !strings.Contains(string(b), "Act 1 retries once") || strings.Count(string(b), "$ buildctl") != 2 {
		t.Errorf("cold-oci.log does not hold both attempts: %v\n%s", err, b)
	}
	// The failed job's tail and log path are shown.
	if out := h.ui.String(); !strings.Contains(out, "failed once on purpose") || !strings.Contains(out, "demo/out/logs/warm-pypi.log") {
		t.Errorf("the failure is not shown:\n%s", out)
	}
}

// R4: an Act 2 asking the mirror for less than Act 1 fetched means BuildKit
// kept something between the acts, and the run fails.
func TestHonestyViolationFails(t *testing.T) {
	h := newHarness(t)
	h.set(func(h *harness) { h.warmHitsPer = 4 })
	if code := h.runner(true).execute(context.Background()); code != 1 {
		t.Errorf("exit %d, want 1", code)
	}
	s := h.summary()
	if !s.Complete || len(s.Honest()) != 3 {
		t.Errorf("complete %v, honesty %v", s.Complete, s.Honest())
	}
}

// The previous run's logs go; the directory stays.
func TestPrepareOutEmptiesLogs(t *testing.T) {
	h := newHarness(t)
	r := h.runner(true)
	logs := filepath.Join(r.opts.out, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"cold-old.log", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(logs, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.prepareOut(true); err != nil {
		t.Fatal(err)
	}
	left, _ := os.ReadDir(logs)
	if len(left) != 1 || left[0].Name() != "keep.txt" {
		t.Errorf("left = %v", left)
	}
}

func TestLastLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "l")
	var b strings.Builder
	for i := range 40 {
		b.WriteString(strings.Repeat("x", i) + "\n")
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	got := lastLines(p, 30)
	if len(got) != 30 || got[0] != strings.Repeat("x", 10) || got[29] != strings.Repeat("x", 39) {
		t.Errorf("lastLines = %d lines, first %q", len(got), got[0])
	}
	if lastLines(filepath.Join(t.TempDir(), "missing"), 30) != nil {
		t.Error("a missing file has lines")
	}
}
