package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The build command: the directory as context and Dockerfile, the arguments
// in a stable order, no cache, plain progress into the log.
func TestBuildCommand(t *testing.T) {
	h := newHarness(t)
	var log bytes.Buffer
	b := BuildKit{Bin: "buildctl", Addr: "tcp://buildkit:1234"}
	err := b.Build(context.Background(), "/demo/workloads/pypi", map[string]string{"Z": "last", "A": "a b"}, &log)
	if err != nil {
		t.Fatal(err)
	}
	want := "buildctl --addr tcp://buildkit:1234 build --frontend dockerfile.v0 " +
		"--local context=/demo/workloads/pypi --local dockerfile=/demo/workloads/pypi " +
		"--no-cache --progress plain --opt build-arg:A=a b --opt build-arg:Z=last"
	if got := h.calls("buildctl"); len(got) != 1 || got[0] != want {
		t.Errorf("calls = %q\nwant %q", got, want)
	}
	if !strings.HasPrefix(log.String(), "$ buildctl --addr") || !strings.Contains(log.String(), "#1 DONE") {
		t.Errorf("log = %q", log.String())
	}
}

// A failed docker command's error carries the command and what it printed.
func TestDockerErrorsCarryOutput(t *testing.T) {
	newHarness(t)
	t.Setenv("FAKE_FAIL", "stop")
	err := Docker{Bin: "docker"}.Stop(context.Background(), "kissmirror-demo-buildkit")
	if err == nil || !strings.Contains(err.Error(), "docker stop --time 10 kissmirror-demo-buildkit") ||
		!strings.Contains(err.Error(), "failed on purpose") {
		t.Errorf("err = %v", err)
	}
}

// EmptyVolume names the volume, not a host path, and checks it is empty. Its
// container has a fixed name, removed first if a killed run left it, and runs
// in the host's user namespace, as the buildkit service does (userns_mode:
// host in compose.yaml): on a daemon that remaps user namespaces, a remapped
// root could not delete what buildkitd's real root wrote into the volume.
func TestEmptyVolumeCommand(t *testing.T) {
	h := newHarness(t)
	if err := (Docker{Bin: "docker"}).EmptyVolume(context.Background(), "reset", "moby/buildkit:x", "vol"); err != nil {
		t.Fatal(err)
	}
	got := h.calls("docker rm", "docker run")
	if len(got) != 2 || got[0] != "docker rm -f reset" ||
		!strings.Contains(got[1], "--rm --name reset --userns host --network none --entrypoint sh --volume vol:/state moby/buildkit:x -c") ||
		!strings.Contains(got[1], `test -z "$(ls -A /state)"`) {
		t.Errorf("calls = %q", got)
	}
}

func TestRunningNamesTheMissing(t *testing.T) {
	newHarness(t)
	t.Setenv("FAKE_NOT_RUNNING", "b a")
	err := Docker{Bin: "docker"}.Running(context.Background(), "a", "b", "c")
	if err == nil || !strings.Contains(err.Error(), "not running: a, b") {
		t.Errorf("err = %v", err)
	}
}

// The fakes are executable: a checkout or a transcription that lost the mode
// bits would make every orchestration test fail with "permission denied",
// which reads like a runner bug.
func TestFakesAreExecutable(t *testing.T) {
	for _, n := range []string{"bin/docker", "bin/buildctl", "runsh/docker"} {
		fi, err := os.Stat(filepath.Join("testdata", n))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode()&0o111 == 0 {
			t.Errorf("testdata/%s is not executable (mode %v): chmod +x demo/runner/testdata/*/*", n, fi.Mode())
		}
	}
}
