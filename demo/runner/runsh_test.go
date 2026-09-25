//go:build unix

package main

import (
	"errors"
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

// run.sh's signal handling, offline: the fake docker of testdata/runsh stands
// for the daemon, compose and the runner (its comment says how). run.sh runs
// without a terminal, in a process group of its own, as under CI or a
// supervisor, and what it must do is what the runner's partial scoreboard
// depends on: a SIGINT to its group, or a SIGTERM to run.sh alone, reaches
// the runner, even when it arrives before compose has created the runner's
// container, and run.sh exits with the runner's code.
func TestRunShForwardsSignalsToTheRunner(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	for _, tc := range []struct {
		name string
		// delay is how long compose takes to create the runner's container,
		// in seconds; runner, how long the runner runs if nothing stops it.
		delay, runner string
		exit          string // the runner's exit code, if it is not stopped
		// sig is sent as soon as the fake has logged when, to run.sh's
		// process group (a Ctrl-C, a supervisor) or, with toScript, to run.sh
		// alone (a timeout wrapper, a service manager).
		when     string
		sig      syscall.Signal
		toScript bool
		wantCode int
		wantLog  string // a line the fake must have logged
	}{
		{"SIGINT to the group before the container exists", "2", "8", "0", composeRun, syscall.SIGINT, false, 130, "runner got INT"},
		{"SIGTERM to run.sh before the container exists", "2", "8", "0", composeRun, syscall.SIGTERM, true, 143, "runner got TERM"},
		{"SIGINT to the group while the runner runs", "0", "8", "0", "runner started", syscall.SIGINT, false, 130, "runner got INT"},
		{"the runner's own failure", "0", "0", "1", "", 0, false, 1, "runner started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "docker.log")
			bin, err := filepath.Abs(filepath.Join("testdata", "runsh"))
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", filepath.Join("..", "run.sh"), "--quick")
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"FAKE_LOG="+log,
				"FAKE_CREATE_DELAY="+tc.delay,
				"FAKE_RUNNER_SECONDS="+tc.runner,
				"FAKE_RUNNER_EXIT="+tc.exit,
				"KISSMIRROR_DEMO_PORT="+freePort(t),
			)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var out strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			pid := cmd.Process.Pid
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			t.Cleanup(func() {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				// compose runs in a group of its own: what the fake left
				// behind is found by its state file.
				if b, err := os.ReadFile(log + ".runner"); err == nil {
					if p, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
						_ = syscall.Kill(p, syscall.SIGKILL)
					}
				}
			})

			if tc.sig != 0 {
				waitForLog(t, log, tc.when, done)
				target := -pid
				if tc.toScript {
					target = pid
				}
				if err := syscall.Kill(target, tc.sig); err != nil {
					t.Fatal(err)
				}
			}

			var werr error
			select {
			case werr = <-done:
			case <-time.After(15 * time.Second):
				t.Fatalf("run.sh has not exited 15 s on (the runner runs %s s if nothing stops it); its output:\n%s", tc.runner, out.String())
			}
			code := 0
			var ee *exec.ExitError
			if errors.As(werr, &ee) {
				code = ee.ExitCode()
			} else if werr != nil {
				t.Fatal(werr)
			}
			logged, _ := os.ReadFile(log)
			if code != tc.wantCode {
				t.Errorf("run.sh exited %d, want %d", code, tc.wantCode)
			}
			if !strings.Contains(string(logged), tc.wantLog+"\n") {
				t.Errorf("the fake did not log %q", tc.wantLog)
			}
			if strings.Contains(string(logged), "compose got") {
				t.Error("the signal reached compose, which removes the runner's container, output and all")
			}
			if t.Failed() {
				t.Logf("run.sh's output:\n%s\nthe fake's log:\n%s", out.String(), logged)
			}
		})
	}
}

// composeRun is in the fake's log from the moment run.sh starts compose run.
const composeRun = " run --rm --name kissmirror-demo-runner "

// waitForLog waits for a line containing s in the fake's log, or run.sh's
// exit, which fails the test.
func waitForLog(t *testing.T, log, s string, done <-chan error) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, _ := os.ReadFile(log); strings.Contains(string(b), s) {
			return
		}
		select {
		case err := <-done:
			b, _ := os.ReadFile(log)
			t.Fatalf("run.sh exited (%v) before the fake logged %q; its log:\n%s", err, s, b)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("the fake did not log %q within 10 s", s)
}

// freePort is a loopback port nothing listens on, for run.sh's check that
// the dashboard's port is free.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// `./demo/run.sh down` removes what is named kissmirror-demo*, and only that.
// docker's name filter matches anywhere in a name (it is a regular
// expression, unanchored), so an unanchored one would also remove a volume
// someone named my-kissmirror-demo-backup: every filter must be anchored.
func TestRunShDownFiltersOnThePrefixOnly(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	log := filepath.Join(t.TempDir(), "docker.log")
	bin, err := filepath.Abs(filepath.Join("testdata", "runsh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join("..", "run.sh"), "down")
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_LOG="+log,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run.sh down: %v\n%s", err, out)
	}
	logged, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	filters := 0
	for _, f := range strings.Fields(string(logged)) {
		if !strings.HasPrefix(f, "name=") {
			continue
		}
		filters++
		if f != "name=^kissmirror-demo" {
			t.Errorf("run.sh down filters on %q, want name=^kissmirror-demo", f)
		}
	}
	// ps, volume ls and network ls, then the same three for the check.
	if filters != 6 {
		t.Errorf("run.sh down used %d name filters, want 6; the fake's log:\n%s", filters, logged)
	}
}
