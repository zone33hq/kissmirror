//go:build live && unix

package live

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestDemo is the demo's live acceptance (demo spec §10): demo/run.sh --quick
// without a TTY — or the full run with KISSMIRROR_DEMO_FULL=1 — and then the
// assertions on demo/out/summary.json:
//
//  1. the run is complete and every row is ok in all three acts;
//  2. no row fetched a byte from the internet in Act 2 or Act 3;
//  3. in Act 3 no row has an error result, and at least one stale answer
//     exists (the cut happened, and the stale answer carried the lookups);
//  4. in the full run, layers shared between registries were stored once
//     (dedup_saved_bytes above 0 after Act 1);
//  5. (brief ruling R4) for every row, Act 2 answered at least as many hits
//     as Act 1 had misses: BuildKit kept nothing between the acts, or Act 2
//     would have asked the mirror for less.
//
// Times are logged, never asserted. The run needs docker with compose v2 and
// the internet; without them the test skips, unless KISSMIRROR_E2E_REQUIRE=1.
//
//	make e2e-demo
//	go test -tags live -count=1 -v -run Demo ./test/live/
func TestDemo(t *testing.T) {
	requireDocker(t)
	requireNetwork(t)
	if out, err := exec.Command("docker", "compose", "version").CombinedOutput(); err != nil {
		skipOrFail(t, fmt.Sprintf("docker compose v2 is missing: %v: %s", err, strings.TrimSpace(string(out))))
	}
	root := repoRoot(t)
	full := os.Getenv("KISSMIRROR_DEMO_FULL") == "1"
	args := []string{"--quick"}
	if full {
		args = nil
	}

	// A free port for the dashboard, so that the test does not collide with
	// a KissMirror the machine runs on 8080.
	port := freePort(t)
	summaryPath := filepath.Join(root, "demo", "out", "summary.json")
	_ = os.Remove(summaryPath) // a stale summary must not pass for this run's

	runSh := filepath.Join(root, "demo", "run.sh")
	// Registered before the run, so that it runs however the test ends — the
	// timeout, a failed assertion, a panic: run.sh brings the stack down
	// itself, and this covers a run.sh that did not get that far.
	t.Cleanup(func() {
		if out, err := exec.Command(runSh, "down").CombinedOutput(); err != nil {
			t.Logf("demo/run.sh down: %v\n%s", err, out)
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), demoTimeout(full))
	defer cancel()
	cmd := exec.CommandContext(ctx, runSh, args...)
	cmd.Env = append(os.Environ(), "KISSMIRROR_DEMO_PORT="+strconv.Itoa(port))
	// The timeout must reach the runner, which is two processes below run.sh
	// (docker compose run, then the container), as the signal it handles:
	// on SIGINT it stops the builds, reconnects KissMirror and writes a
	// partial summary.json. So run.sh leads a process group of its own and
	// the cancellation is a SIGINT to the whole group, as Ctrl-C at a
	// terminal would be. Killing run.sh alone (CommandContext's default)
	// would leave compose holding the output pipe, and the test waiting on
	// it until go test's own timeout, with the stack up and cut off.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
	// After the SIGINT, the runner's way out and run.sh's `down` take some
	// seconds; past this, run.sh is killed and the pipe closed regardless,
	// and the rest of its group is killed below.
	cmd.WaitDelay = 60 * time.Second
	// Not a TTY: the runner prints one plain line per event, which is what a
	// test log wants.
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	t.Logf("demo/run.sh %s:\n%s", strings.Join(args, " "), out)

	b, rerr := os.ReadFile(summaryPath)
	if rerr != nil {
		t.Fatalf("run.sh: %v, and no summary.json: %v", err, rerr)
	}
	var s demoSummary
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("summary.json: %v", err)
	}
	if err != nil {
		t.Errorf("run.sh failed: %v (the assertions below say where)", err)
	}
	for _, a := range s.Acts {
		for _, r := range a.Rows {
			t.Logf("%-5s %-5s ok=%v retried=%v %6.1fs from internet %s, results %v",
				a.Name, r.Workload, r.OK, r.Retried, r.Seconds, decimalBytes(r.UpstreamBytes), r.Results)
		}
		t.Logf("%-5s %6.1fs in all, Docker Hub pulls %d, dedup %s",
			a.Name, a.Seconds, a.DockerHubPulls, decimalBytes(a.DedupSavedBytes))
	}

	// 1. Complete, every row ok in every act.
	if !s.Complete {
		t.Fatalf("the run is not complete: %s", s.Failure)
	}
	acts := map[string]demoAct{}
	for _, a := range s.Acts {
		acts[a.Name] = a
	}
	for _, name := range []string{"cold", "warm", "cut"} {
		a, ok := acts[name]
		if !ok || len(a.Rows) == 0 {
			t.Fatalf("act %s is missing or has no rows", name)
		}
		for _, r := range a.Rows {
			if !r.OK {
				t.Errorf("act %s: %s failed (demo/out/logs/%s-%s.log)", name, r.Workload, name, r.Workload)
			}
		}
	}

	// 2. Nothing from the internet after Act 1.
	for _, name := range []string{"warm", "cut"} {
		for _, r := range acts[name].Rows {
			if r.UpstreamBytes != 0 {
				t.Errorf("act %s: %s fetched %d bytes from the internet, want 0", name, r.Workload, r.UpstreamBytes)
			}
		}
	}

	// 3. Act 3: no error, and at least one stale answer.
	var stale int64
	for _, r := range acts["cut"].Rows {
		if r.Results["error"] != 0 {
			t.Errorf("act cut: %s has %d error results", r.Workload, r.Results["error"])
		}
		stale += r.Results["stale"]
	}
	if stale == 0 {
		t.Error("act cut: no stale answer at all; the cut and the invalidation did not happen as the demo claims")
	}

	// 4. Dedup, in the full run (the quick run leaves out the second
	// registry that shares the base image's layers).
	if full && acts["cold"].DedupSavedBytes <= 0 {
		t.Error("full run: dedup_saved_bytes is 0 after act 1; the ECR copy of the base image was not stored once")
	}

	// 5. R4: Act 2 asked for everything Act 1 fetched. A row that failed in
	// either act is not judged (assertion 1 reports it): a failed build
	// stops asking early.
	for _, c := range acts["cold"].Rows {
		for _, w := range acts["warm"].Rows {
			if w.Workload == c.Workload && c.OK && w.OK && w.Results["hit"] < c.Results["miss"] {
				t.Errorf("%s: act 2 had %d hits for %d misses in act 1: BuildKit kept something between the acts",
					c.Workload, w.Results["hit"], c.Results["miss"])
			}
		}
	}
}

// demoSummary is the part of summary.json (demo spec §9) the test reads. The
// runner is a main package, so its types are not importable; the JSON is the
// contract anyway.
type demoSummary struct {
	Complete bool      `json:"complete"`
	Failure  string    `json:"failure"`
	Acts     []demoAct `json:"acts"`
}

type demoAct struct {
	Name            string    `json:"name"`
	Seconds         float64   `json:"seconds"`
	Rows            []demoRow `json:"rows"`
	DockerHubPulls  int64     `json:"dockerhub_pulls"`
	DedupSavedBytes int64     `json:"dedup_saved_bytes"`
}

type demoRow struct {
	Workload      string           `json:"workload"`
	OK            bool             `json:"ok"`
	Retried       bool             `json:"retried"`
	Seconds       float64          `json:"seconds"`
	UpstreamBytes int64            `json:"upstream_bytes"`
	Results       map[string]int64 `json:"results"`
}

// demoTimeout bounds run.sh: the image builds and three acts, the first of
// which downloads everything. Generous, because a slow connection is not what
// this test is about.
func demoTimeout(full bool) time.Duration {
	if full {
		return 60 * time.Minute
	}
	return 30 * time.Minute
}

// decimalBytes writes a byte count in the scoreboard's decimal units, so that
// the test log and the board it sits beside agree: "77 MB", not "73.43 MiB".
func decimalBytes(n int64) string {
	v, units := float64(n), []string{"B", "kB", "MB", "GB", "TB"}
	u := 0
	for v >= 1000 && u < len(units)-1 {
		v /= 1000
		u++
	}
	if u == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.*f %s", int(math.Max(0, 2-math.Floor(math.Log10(v)))), v, units[u])
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
