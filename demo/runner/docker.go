package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// The two command-line tools the runner drives: the docker CLI, through the
// mounted socket, and buildctl, over TCP to buildkitd on the builders network.
// Both are run as programs rather than spoken to through an SDK: the runner
// stays standard-library only, and the commands in the logs are the ones a
// person would type to do the same by hand.
//
// Every name here is fixed by demo/compose.yaml (container_name and the
// networks' and volumes' `name:`), which is what lets the runner work on the
// stack with plain docker commands. It never runs `docker compose`: compose
// resolves bind mounts on the client, and inside the runner's container the
// client's paths are not the host's.

// Stack names the objects of demo/compose.yaml the runner acts on.
type Stack struct {
	KissMirror     string // container
	BuildKit       string // container
	BuildKitVolume string // BuildKit's state, emptied before every act
	Egress         string // the network Act 3 disconnects KissMirror from
	KissMirrorCfg  string // the configuration file inside the KissMirror container
	ResetContainer string // the throwaway container that empties BuildKitVolume
}

// DefaultStack is what demo/compose.yaml creates.
var DefaultStack = Stack{
	KissMirror:     "kissmirror-demo",
	BuildKit:       "kissmirror-demo-buildkit",
	BuildKitVolume: "kissmirror-demo-buildkit-state",
	Egress:         "kissmirror-demo-egress",
	KissMirrorCfg:  "/etc/kissmirror.yaml",
	ResetContainer: "kissmirror-demo-reset",
}

// Docker runs the docker CLI.
type Docker struct {
	Bin string // "docker", looked up on PATH
}

// run executes one docker command and returns its trimmed output. A failure
// carries the command and what it printed, which is the whole diagnosis in
// almost every case ("No such container", "permission denied" on the socket).
func (d Docker) run(ctx context.Context, args ...string) (string, error) {
	return command(ctx, d.Bin, args...)
}

func command(ctx context.Context, bin string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		if s == "" {
			return s, fmt.Errorf("%s %s: %w", bin, strings.Join(args, " "), err)
		}
		return s, fmt.Errorf("%s %s: %w: %s", bin, strings.Join(args, " "), err, s)
	}
	return s, nil
}

// ServerVersion answers whether the daemon behind the socket answers.
func (d Docker) ServerVersion(ctx context.Context) (string, error) {
	return d.run(ctx, "version", "--format", "{{.Server.Version}}")
}

// Running returns an error naming every container of names that does not
// exist or is not running.
func (d Docker) Running(ctx context.Context, names ...string) error {
	var missing []string
	for _, n := range names {
		out, err := d.run(ctx, "inspect", "--format", "{{.State.Running}}", n)
		if err != nil || out != "true" {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("not running: %s (start the demo with ./demo/run.sh, which starts them)", strings.Join(missing, ", "))
	}
	return nil
}

// Image returns the image reference a container was created from, as the
// compose file wrote it (tag@digest).
func (d Docker) Image(ctx context.Context, container string) (string, error) {
	return d.run(ctx, "inspect", "--format", "{{.Config.Image}}", container)
}

func (d Docker) Stop(ctx context.Context, container string) error {
	_, err := d.run(ctx, "stop", "--time", "10", container)
	return err
}

func (d Docker) Start(ctx context.Context, container string) error {
	_, err := d.run(ctx, "start", container)
	return err
}

// EmptyVolume deletes everything in a named volume, from a throwaway container
// of the given image, and fails unless the volume is empty afterwards. The
// volume is named, so the daemon resolves it: no host path is involved, which
// is what makes this work from inside the runner's container.
//
// The container has a fixed name, in the stack's kissmirror-demo prefix, so
// that `./demo/run.sh down` finds one a killed run left behind (it holds the
// volume, which could not be removed while it exists); and one of that name
// left here is removed first, or the new one could not be created.
//
// It runs in the host's user namespace, as buildkitd does (userns_mode: host
// in compose.yaml): on a daemon that remaps user namespaces, the remapped root
// of an ordinary container could not delete the files buildkitd's real root
// wrote into the volume, and the check below would fail every act.
func (d Docker) EmptyVolume(ctx context.Context, name, image, volume string) error {
	_, _ = d.run(ctx, "rm", "-f", name) // usually "no such container"
	_, err := d.run(ctx, "run", "--rm", "--name", name, "--userns", "host", "--network", "none", "--entrypoint", "sh",
		"--volume", volume+":/state", image,
		"-c", `find /state -mindepth 1 -delete && test -z "$(ls -A /state)"`)
	return err
}

func (d Docker) Disconnect(ctx context.Context, network, container string) error {
	_, err := d.run(ctx, "network", "disconnect", network, container)
	return err
}

func (d Docker) Connect(ctx context.Context, network, container string) error {
	_, err := d.run(ctx, "network", "connect", network, container)
	return err
}

// Logs returns the last lines a container printed, stdout and stderr
// together, as `docker logs` shows them.
func (d Docker) Logs(ctx context.Context, container string, lines int) (string, error) {
	return d.run(ctx, "logs", "--tail", fmt.Sprint(lines), container)
}

// Exec runs a command inside a running container.
func (d Docker) Exec(ctx context.Context, container string, args ...string) (string, error) {
	return d.run(ctx, append([]string{"exec", container}, args...)...)
}

// BuildKit runs buildctl against buildkitd.
type BuildKit struct {
	Bin  string // "buildctl", looked up on PATH
	Addr string // "tcp://buildkit:1234"
}

// Ready answers nil once buildkitd lists its workers.
func (b BuildKit) Ready(ctx context.Context) error {
	_, err := command(ctx, b.Bin, "--addr", b.Addr, "debug", "workers")
	return err
}

// WaitReady polls Ready until it answers or the time is up: a buildkitd
// started on an empty state directory initialises its snapshotter first.
func (b BuildKit) WaitReady(ctx context.Context, within time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	var err error
	for {
		if err = b.Ready(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("buildkitd does not answer after %s: %w", within, err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Build builds one workload: its directory as the context and the Dockerfile,
// the build arguments, no cache, and no output — the build succeeding is the
// assertion, so there is nothing to export. The build's plain progress goes
// to log.
func (b BuildKit) Build(ctx context.Context, dir string, args map[string]string, log io.Writer) error {
	argv := []string{"--addr", b.Addr, "build",
		"--frontend", "dockerfile.v0",
		"--local", "context=" + dir,
		"--local", "dockerfile=" + dir,
		"--no-cache",
		"--progress", "plain",
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		argv = append(argv, "--opt", "build-arg:"+k+"="+args[k])
	}
	fmt.Fprintf(log, "$ %s %s\n", b.Bin, strings.Join(argv, " "))
	cmd := exec.CommandContext(ctx, b.Bin, argv...)
	cmd.Stdout, cmd.Stderr = log, log
	// A cancelled context kills buildctl; buildkitd cancels the build when its
	// client goes. WaitDelay bounds the wait for the log pipes.
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	if err != nil && ctx.Err() != nil {
		return errors.Join(err, context.Cause(ctx))
	}
	return err
}
