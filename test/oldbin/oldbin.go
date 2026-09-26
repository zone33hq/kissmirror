// Package oldbin gives the upgrade tests the binary of an earlier step: the
// one that wrote the data directory the current binary must upgrade (auth
// spec §5.5, acceptance criterion 1). It is built from this checkout's own
// history, so that "the binary before the change" is whatever the history
// says it was, not a download.
package oldbin

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Env names a binary to use instead of building one: an older release, say,
// or the build of a machine without the git history.
const Env = "KISSMIRROR_OLD_BIN"

// ForFormat returns a kissmirror binary whose data directory format is
// format: $KISSMIRROR_OLD_BIN when it is set, otherwise the build of the
// parent of the commit that made internal/store/fs.go say
// `FormatVersion = <format+1>`, the last commit that wrote format. The build
// is kept in the system's temporary directory under that commit's hash, so
// that the suites that need it build it once. A checkout without that
// history skips the test and says why.
func ForFormat(t testing.TB, root string, format int) string {
	t.Helper()
	if p := os.Getenv(Env); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s=%s: %v", Env, p, err)
		}
		return p
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	out, err := run(ctx, root, nil, "git", "log", "--reverse", "--format=%H",
		"-S", fmt.Sprintf("FormatVersion = %d", format+1), "--", "internal/store/fs.go")
	if err != nil {
		t.Skipf("no git history to build the format-%d binary from (%v); set %s", format, err, Env)
	}
	commits := strings.Fields(out)
	if len(commits) == 0 {
		t.Skipf("no commit of this checkout makes the data directory format %d; set %s", format+1, Env)
	}
	ref := commits[0] + "^"
	hash, err := run(ctx, root, nil, "git", "rev-parse", "--short=12", ref)
	if err != nil {
		t.Skipf("the parent of %s: %v; set %s", commits[0], err, Env)
	}
	bin := filepath.Join(os.TempDir(), "kissmirror-format"+fmt.Sprint(format)+"-"+strings.TrimSpace(hash))
	if _, err := os.Stat(bin); err == nil {
		return bin
	}

	src := t.TempDir()
	archive := filepath.Join(src, "src.tar")
	if _, err := run(ctx, root, nil, "git", "archive", "--format=tar", "-o", archive, ref); err != nil {
		t.Fatalf("git archive %s: %v", ref, err)
	}
	if _, err := run(ctx, src, nil, "tar", "-xf", archive); err != nil {
		t.Fatalf("unpacking %s: %v", ref, err)
	}
	// Built beside the final name and renamed, so that two suites building
	// at once never run a half-written file.
	tmp := bin + fmt.Sprintf(".%d.tmp", os.Getpid())
	if _, err := run(ctx, src, []string{"CGO_ENABLED=0"}, "go", "build", "-o", tmp, "./cmd/kissmirror"); err != nil {
		t.Fatalf("building the format-%d binary at %s: %v", format, ref, err)
	}
	if err := os.Rename(tmp, bin); err != nil {
		t.Fatal(err)
	}
	t.Logf("built the format-%d binary of %s at %s", format, strings.TrimSpace(hash), bin)
	return bin
}

// run runs a command in dir and returns its standard output; its standard
// error is in the error.
func run(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
