//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// perStep is what one docker invocation is given. A pull of an image the
// machine has never seen is the slow part; the installs themselves take
// seconds.
const perStep = 15 * time.Minute

// logWriter streams a container's output into the test log line by line, so
// that a row that hangs still shows what it had reached, and keeps the whole
// thing for the assertions.
type logWriter struct {
	t   *testing.T
	tag string

	mu      sync.Mutex
	buf     bytes.Buffer
	partial []byte
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	w.partial = append(w.partial, p...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			return len(p), nil
		}
		w.t.Logf("[%s] %s", w.tag, strings.TrimRight(string(w.partial[:i]), "\r"))
		w.partial = w.partial[i+1:]
	}
}

func (w *logWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.partial) > 0 {
		w.t.Logf("[%s] %s", w.tag, string(w.partial))
		w.partial = nil
	}
}

func (w *logWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// docker runs one docker command, streaming its output, and returns what it
// printed and the exit code.
func docker(t *testing.T, tag string, stdin string, args ...string) (string, int) {
	t.Helper()
	return dockerEnv(t, tag, stdin, nil, args...)
}

// dockerEnv is docker with variables added to the docker command's own
// environment: a row's token reaches `docker run -e KISSMIRROR_TOKEN` and
// `docker build --secret id=…,env=KISSMIRROR_TOKEN` that way, by name, so
// that it is never an argument, which the test log prints.
func dockerEnv(t *testing.T, tag string, stdin string, env []string, args ...string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	w := &logWriter{t: t, tag: tag}
	cmd.Stdout, cmd.Stderr = w, w
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	t.Logf("[%s] docker %s", tag, strings.Join(args, " "))
	err := cmd.Run()
	w.flush()
	code := 0
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		t.Fatalf("[%s] docker %s: %v", tag, strings.Join(args, " "), err)
	}
	if ctx.Err() != nil {
		t.Fatalf("[%s] docker %s: timed out after %s", tag, strings.Join(args, " "), perStep)
	}
	return w.String(), code
}

// pull fetches an image and fails the row if it cannot: a pull failure is not
// a client failure, and saying so saves a long hunt. With an image mirror
// (imageMirrorEnv), the image is fetched through it first: a tag is then given
// its original name back, so that a Dockerfile's FROM finds it locally, and a
// digest is run by its mirror name (runRef). An image the mirror does not
// serve is pulled directly, and the log says so.
func pull(t *testing.T, tag, ref string) {
	t.Helper()
	if m := mirrorRef(os.Getenv(imageMirrorEnv), ref); m != "" {
		out, code := docker(t, tag, "", "pull", "--quiet", m)
		if code == 0 {
			if !strings.Contains(ref, "@") {
				if out, code := docker(t, tag, "", "tag", m, ref); code != 0 {
					t.Fatalf("docker tag %s %s failed (%d):\n%s", m, ref, code, out)
				}
			}
			mirrored.Store(ref, m)
			return
		}
		t.Logf("[%s] the image mirror did not serve %s (%d), pulling %s directly:\n%s", tag, m, code, ref, out)
	}
	if out, code := docker(t, tag, "", "pull", "--quiet", ref); code != 0 {
		t.Fatalf("docker pull %s failed (%d):\n%s", ref, code, out)
	}
}

// checkBases makes sure the images a snippet names in its own text still
// exist, and says so when the digest the matrix recorded has moved: spec
// §13.1 has a bot bump those, and a silent drift is what it must not be.
// Through an image mirror a base is pulled by that digest and tagged under
// its name for FROM, so the mirror cannot substitute it (CI spec §3.4).
func checkBases(t *testing.T, r *Row, bodies []string) {
	t.Helper()
	joined := strings.Join(bodies, "\n")
	for _, b := range r.Bases {
		if !strings.Contains(joined, b.Ref) {
			t.Errorf("the snippet no longer names %s, which the matrix pins; update matrix.yaml or the guide", b.Ref)
			continue
		}
		if pullPinnedBase(t, r.ID, b) {
			continue
		}
		pull(t, r.ID, b.Ref)
		out, code := docker(t, r.ID, "", "image", "inspect", "--format", "{{index .RepoDigests 0}}", b.Ref)
		if code != 0 {
			continue
		}
		got := strings.TrimSpace(out)
		if _, digest, ok := strings.Cut(got, "@"); ok && digest != b.Digest {
			t.Logf("note: %s now resolves to %s, the matrix records %s", b.Ref, digest, b.Digest)
		}
	}
}

// pullPinnedBase pulls base b through the image mirror by its recorded digest
// and tags it as b.Ref, reporting whether it did. The drift note of
// checkBases cannot fire then: the digest is what was asked for. A mirror
// that does not serve it leaves the base to pull, by tag.
func pullPinnedBase(t *testing.T, tag string, b *Base) bool {
	t.Helper()
	m := baseMirrorRef(os.Getenv(imageMirrorEnv), b)
	if m == "" {
		return false
	}
	if out, code := docker(t, tag, "", "pull", "--quiet", m); code != 0 {
		t.Logf("[%s] the image mirror did not serve %s (%d), pulling %s by its tag:\n%s", tag, m, code, b.Ref, out)
		return false
	}
	if out, code := docker(t, tag, "", "tag", m, b.Ref); code != 0 {
		t.Fatalf("docker tag %s %s failed (%d):\n%s", m, b.Ref, code, out)
	}
	t.Logf("[%s] %s is pinned: pulled as %s", tag, b.Ref, m)
	return true
}

// runEnv is the variable a row's script reads its run's number from, 1 for
// the cold run: a step that must first happen in a warm run (the hf-cli
// row's case variant) is run then only. Its value comes from the docker
// command's environment (dockerEnv), set by runShell.
const runEnv = "KM_E2E_RUN"

// runArgs are the arguments of a row's `docker run`: the networking that
// lets the container reach the instance, and the privileges of a
// row that starts a daemon of its own.
func (in *instance) runArgs(r *Row) []string {
	args := []string{"run", "--rm", "-i"}
	_, netArgs := in.hostFor(r)
	args = append(args, netArgs...)
	if r.Privileged {
		args = append(args, "--privileged")
	}
	if r.User != "" {
		args = append(args, "--user", r.User)
	}
	for _, e := range r.Env {
		args = append(args, "-e", e)
	}
	if r.Auth != "" {
		// The value comes from the docker command's environment (dockerEnv).
		args = append(args, "-e", tokenEnv)
	}
	if r.Auth != "" && r.hostedNPM() {
		args = append(args, "-e", writeTokenEnv)
	}
	args = append(args, "-e", runEnv)
	args = append(args, "--entrypoint", r.Entrypoint, runRef(r.Ref()), "-s")
	return args
}

// buildCommand is the `docker build` a build row runs: the row's own build
// arguments, already rendered and already checked against what the snippet
// publishes, its BuildKit secrets (secretArgs), and the networking that
// lets the build reach the mirror on the host.
func buildCommand(r *Row, args map[string]string, secrets []string, ctx, image string) []string {
	out := []string{"build", "--no-cache", "--progress=plain", "-t", image}
	if runtime.GOOS == "linux" {
		out = append(out, "--network", "host")
	} else {
		out = append(out, "--add-host=host.docker.internal:host-gateway")
	}
	names := make([]string, 0, len(args))
	for k := range args {
		names = append(names, k)
	}
	sort.Strings(names) // one command, the same every time
	for _, k := range names {
		out = append(out, "--build-arg", k+"="+args[k])
	}
	out = append(out, secrets...)
	return append(out, ctx)
}

// secretArgs are the --secret flags of a token row's build, as its snippet's
// build command writes them (Build.Secrets): the token by name from the
// environment, or a file the harness writes in dir, outside the context, so
// that nothing of it can be copied into the image.
func secretArgs(t *testing.T, r *Row, v vars, dir string) []string {
	t.Helper()
	ids := make([]string, 0, len(r.Build.Secrets))
	for id := range r.Build.Secrets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []string
	for _, id := range ids {
		body := r.Build.Secrets[id]
		if body == "env" {
			out = append(out, "--secret", "id="+id+",env="+tokenEnv)
			continue
		}
		p := filepath.Join(dir, id)
		if err := os.WriteFile(p, []byte(render(t, r.ID+".secret."+id, body, v)), 0o600); err != nil {
			t.Fatal(err)
		}
		out = append(out, "--secret", "id="+id+",src="+p)
	}
	return out
}

// checkBuildSecrets is checkBuildArgs for the secrets: the snippet's build
// command must name each secret the row passes, in the same form, so that
// a reader who copies the command gives the build what the row gives it.
func checkBuildSecrets(t *testing.T, r *Row, body string) {
	t.Helper()
	for id, src := range r.Build.Secrets {
		want := "--secret id=" + id + ",src="
		if src == "env" {
			want = "--secret id=" + id + ",env=" + tokenEnv
		}
		if !strings.Contains(body, want) {
			t.Errorf("the snippet never tells the reader to pass %s", want)
		}
	}
}

// writeContext lays out a build context: the Dockerfile is the snippet's own
// body, and nothing else is there that the snippet does not ask for.
func writeContext(t *testing.T, dir, dockerfile string, files map[string]string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// assertOutput checks the exit code and what the row's own script printed.
// The expected strings are templates like the script, so that a row can
// expect a digest the fixture computed.
func assertOutput(t *testing.T, r *Row, v vars, out string, code, run int) {
	t.Helper()
	if code != r.Assert.Exit {
		t.Fatalf("run %d exited %d, want %d", run, code, r.Assert.Exit)
	}
	for i, want := range r.Assert.StdoutContains {
		want = render(t, fmt.Sprintf("%s.stdout_contains[%d]", r.ID, i), want, v)
		if !strings.Contains(out, want) {
			t.Errorf("run %d: %q is not in the output", run, want)
		}
	}
	for i, bad := range r.Assert.StdoutAbsent {
		bad = render(t, fmt.Sprintf("%s.stdout_absent[%d]", r.ID, i), bad, v)
		if strings.Contains(out, bad) {
			t.Errorf("run %d: %q must not be in the output", run, bad)
		}
	}
}

// assertLast checks what the last run alone must print.
func assertLast(t *testing.T, r *Row, v vars, out string) {
	t.Helper()
	for i, want := range r.Assert.LastContains {
		want = render(t, fmt.Sprintf("%s.last_stdout_contains[%d]", r.ID, i), want, v)
		if !strings.Contains(out, want) {
			t.Errorf("the last run: %q is not in the output", want)
		}
	}
}

// checkBuildArgs is the guard against the matrix and a guide drifting apart:
// a Dockerfile snippet tells the reader which --build-arg to pass, so what the
// row passes must be what the snippet publishes. This is how a change like
// "trusted-host is a host name, not host:port" reaches the matrix by itself.
func checkBuildArgs(t *testing.T, r *Row, body string, args map[string]string) {
	t.Helper()
	for name, want := range args {
		i := strings.Index(body, "--build-arg "+name+"=")
		if i < 0 {
			t.Errorf("the snippet never tells the reader to pass --build-arg %s", name)
			continue
		}
		rest := body[i+len("--build-arg "+name+"="):]
		got := rest
		if j := strings.IndexAny(rest, " \t\n"); j >= 0 {
			got = rest[:j]
		}
		if got != want {
			t.Errorf("the snippet publishes --build-arg %s=%s, the row passes %s", name, got, want)
		}
	}
}
