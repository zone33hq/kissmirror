package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withStdin runs f with standard input replaced, as a terminal or not.
func withStdin(t *testing.T, text string, terminal bool, f func()) {
	t.Helper()
	oldIn, oldTerm := stdin, stdinIsTerminal
	stdin, stdinIsTerminal = strings.NewReader(text), func() bool { return terminal }
	defer func() { stdin, stdinIsTerminal = oldIn, oldTerm }()
	// The terminal's echo is left alone: the test has none to turn off.
	oldEcho := echoTerminal
	echoTerminal = func(bool) error { return nil }
	defer func() { echoTerminal = oldEcho }()
	f()
}

// The usage of every identity command is one reviewable file.
func TestAuthCommandsUsage(t *testing.T) {
	var all strings.Builder
	// audit alone reads the log, so its usage is asked for with -h.
	for _, cmd := range [][]string{{"user"}, {"sa"}, {"group"}, {"token"}, {"access"}, {"audit", "-h"}, {"auth"}} {
		code, out, errs := runCLI(cmd...)
		if code != 2 || out != "" {
			t.Errorf("%s: code %d, stdout %q", cmd, code, out)
		}
		all.WriteString(errs + "\n")
	}
	golden(t, "auth-usage.golden", all.String())
	for _, args := range [][]string{
		{"user", "nope"}, {"user", "create"}, {"user", "disable", "a", "b"}, {"sa", "update"},
		{"group", "grant", "g", "repo"}, {"group", "admin", "g", "maybe"}, {"token", "create"},
		{"token", "create", "ci", "--expires", "soon"}, {"access"}, {"audit", "nope"}, {"auth", "import"},
		{"user", "--nope"},
	} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// A user is created with a password from the terminal, typed twice, or from
// standard input with --password-stdin; never from a pipe the command was
// not told about.
func TestUserPasswords(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	withStdin(t, "a-long-password\na-long-password\n", true, func() {
		if code, _, errs := authRun(in, "user", "create", "alice"); code != 0 || !strings.Contains(errs, "Password for alice: ") {
			t.Fatalf("terminal: %d %s", code, errs)
		}
	})
	withStdin(t, "a-long-password\nanother-password\n", true, func() {
		if code, _, errs := authRun(in, "user", "create", "bob"); code != 1 || !strings.Contains(errs, "differ") {
			t.Fatalf("mismatch: %d %s", code, errs)
		}
	})
	withStdin(t, "a-long-password\n", false, func() {
		if code, _, errs := authRun(in, "user", "create", "bob"); code != 1 || !strings.Contains(errs, "--password-stdin") {
			t.Fatalf("pipe without the flag: %d %s", code, errs)
		}
		if code, _, errs := authRun(in, "user", "create", "bob", "--password-stdin"); code != 0 {
			t.Fatalf("--password-stdin: %d %s", code, errs)
		}
	})
	withStdin(t, "short\n", false, func() {
		if code, _, errs := authRun(in, "user", "passwd", "bob", "--password-stdin"); code != 1 || !strings.Contains(errs, "12") {
			t.Fatalf("a short password: %d %s", code, errs)
		}
	})
	code, out, _ := authRun(in, "user", "list")
	if code != 0 || !strings.Contains(out, "alice") || !strings.Contains(out, "must change password") || strings.Contains(out, "pbkdf2") {
		t.Fatalf("list: %d\n%s", code, out)
	}
	for _, args := range [][]string{{"user", "groups", "alice", "admins"}, {"user", "disable", "bob"}, {"user", "enable", "bob"}, {"user", "delete", "bob"}} {
		if code, _, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %d %s", args, code, errs)
		}
	}
	// The admin socket acts as root, the recovery path, which the last-admin
	// rule does not hold (§4.2 as amended, I7): the operator can disable the
	// last admin, and enable them again.
	for _, args := range [][]string{{"user", "disable", "alice"}, {"user", "enable", "alice"}} {
		if code, _, errs := authRun(in, args...); code != 0 {
			t.Errorf("%v, alice the last admin: %d %s", args, code, errs)
		}
	}
}

// When echo cannot be turned off (restricted pty, odd terminal), readPassword
// refuses before reading from the user, so nothing is lost. The test uses a
// fake that fails for the `false` call and verifies nothing is read.
func TestUserPasswordsWhenEchoFails(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	withStdin(t, "a-long-password\n", true, func() {
		// Capture the echo calls to verify the sequence.
		var echoCalls []bool
		oldEcho := echoTerminal
		echoTerminal = func(on bool) error {
			echoCalls = append(echoCalls, on)
			if !on {
				return errors.New("terminal does not support stty")
			}
			return nil
		}
		defer func() { echoTerminal = oldEcho }()
		code, _, errs := authRun(in, "user", "create", "alice")
		if code != 1 || !strings.Contains(errs, "--password-stdin") {
			t.Fatalf("should refuse: %d %s", code, errs)
		}
		if len(echoCalls) == 0 || echoCalls[0] != false {
			t.Errorf("should have tried to turn echo off: %v", echoCalls)
		}
		// Verify echo was never restored before the failure.
		if len(echoCalls) > 1 {
			t.Errorf("echo on should not be called before the error: %v", echoCalls)
		}
	})
}

// Groups, service accounts, tokens and access, as an operator sets up a CI
// runner; then the audit log shows every step, as root, via cli.
func TestIdentityCommands(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	for _, args := range [][]string{
		{"group", "create", "builders", "--description", "CI"},
		{"group", "grant", "builders", "tools", "read"},
		{"group", "grant", "builders", "gone", "write"},
		{"sa", "create", "ci-build", "--description", "gitlab runners"},
		{"group", "members", "builders", "ci-build"},
		{"sa", "update", "ci-build", "--description", "all runners"},
		{"group", "admin", "builders", "off"},
	} {
		if code, out, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %d %s%s", args, code, out, errs)
		}
	}
	code, out, _ := authRun(in, "group", "list")
	if code != 0 || !strings.Contains(out, "gone: write, tools: read") || !strings.Contains(out, "ci-build") {
		t.Fatalf("group list: %d\n%s", code, out)
	}
	if code, out, _ := authRun(in, "sa", "list"); code != 0 || !strings.Contains(out, "all runners") {
		t.Fatalf("sa list: %d\n%s", code, out)
	}
	code, secret, _ := authRun(in, "token", "create", "ci-build", "--read-only", "--expires", "7")
	secret = strings.TrimSpace(secret)
	if code != 0 {
		t.Fatal("token create failed")
	}
	code, out, _ = authRun(in, "token", "list", "--owner", "ci-build")
	if code != 0 || !strings.Contains(out, "read-only") || !strings.Contains(out, "expiring") || strings.Contains(out, secret) {
		t.Fatalf("token list: %d\n%s", code, out)
	}
	tokenID := strings.Fields(strings.Split(out, "\n")[1])[0]

	code, out, _ = authRun(in, "access", tokenID)
	for _, want := range []string{"token " + tokenID + " of service account ci-build, read-only", "tools", "read", "builders", "gone (unknown repo)"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("access: no %q in\n%s", want, out)
		}
	}
	if code, _, errs := authRun(in, "token", "revoke", tokenID); code != 0 {
		t.Fatalf("revoke: %s", errs)
	}

	code, out, errs := authRun(in, "audit", "--action", "group.", "--limit", "2")
	if code != 0 || strings.Count(out, "group.") != 2 || !strings.Contains(out, "root") || !strings.Contains(errs, "--cursor") {
		t.Fatalf("audit: %d\n%s\n%s", code, out, errs)
	}
	code, out, _ = authRun(in, "audit", "--action", "token.create", "--json")
	if code != 0 || !strings.HasPrefix(out, `{"ts":`) || strings.Contains(out, secret) {
		t.Fatalf("audit --json: %d\n%s", code, out)
	}
	if code, out, _ := authRun(in, "audit", "verify"); code != 0 || !strings.HasPrefix(out, "ok: ") {
		t.Fatalf("verify: %d %s", code, out)
	}
	// The revocation's confirmation says what changed (final review).
	if code, out, errs := authRun(in, "group", "revoke", "builders", "gone"); code != 0 || strings.TrimSpace(errs) != "group builders no longer has a grant on gone" {
		t.Fatalf("group revoke: %d %q %s", code, out, errs)
	}
	for _, args := range [][]string{{"sa", "delete", "ci-build"}, {"group", "delete", "builders"}} {
		if code, _, errs := authRun(in, args...); code != 0 {
			t.Fatalf("%v: %s", args, errs)
		}
	}
}

// audit verify and auth check work on a data directory with no instance
// running (they are what an operator runs when one will not start), and name
// what is broken.
func TestOfflineVerifyAndCheck(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	in := startServe(t, data, up.URL)
	authRun(in, "group", "create", "builders")
	in.stop()

	if code, out, _ := runCLI("audit", "verify", "--data", data); code != 0 || !strings.HasPrefix(out, "ok: 4 records") {
		t.Fatalf("verify: %d %q", code, out)
	}
	if code, out, _ := runCLI("auth", "check", "--data", data); code != 0 || !strings.HasPrefix(out, "ok") {
		t.Fatalf("check: %d %q", code, out)
	}

	// The first line edited: the line after it names it (§8.5).
	files, _ := filepath.Glob(filepath.Join(data, "audit", "*.jsonl"))
	b, _ := os.ReadFile(files[0])
	os.WriteFile(files[0], []byte(strings.Replace(string(b), `"actor":"system"`, `"actor":"systen"`, 1)), 0o600)
	code, out, _ := runCLI("audit", "verify", "--data", data)
	if code != 1 || !strings.Contains(out, filepath.Base(files[0])+":2:") {
		t.Fatalf("verify an edited log: %d %q", code, out)
	}

	os.WriteFile(filepath.Join(data, "auth", "groups", "broken.json"), []byte("{"), 0o600)
	if code, out, _ := runCLI("auth", "check", "--data", data); code != 1 || !strings.Contains(out, "broken.json") {
		t.Fatalf("check a broken record: %d %q", code, out)
	}
}

// A log whose first lines were deleted still chains from what is left, and
// verify says the start is missing (fix wave I2): not that the chain breaks
// after the records it checked, which all hold. Offline and through the
// admin socket alike.
func TestVerifyNamesAMissingStart(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	startServe(t, data, up.URL).stop()
	files, _ := filepath.Glob(filepath.Join(data, "audit", "*.jsonl"))
	b, _ := os.ReadFile(files[0])
	_, rest, _ := strings.Cut(string(b), "\n")
	os.WriteFile(files[0], []byte(rest), 0o600)

	check := func(how string, code int, out, errs string) {
		t.Helper()
		if code != 1 || !strings.Contains(out, filepath.Base(files[0])+":1: the log does not start at its first record") ||
			errs != "kissmirror: the log does not start at its first record\n" {
			t.Errorf("verify %s: %d\nstdout %q\nstderr %q", how, code, out, errs)
		}
	}
	code, out, errs := runCLI("audit", "verify", "--data", data)
	check("offline", code, out, errs)
	in := startServe(t, data, up.URL)
	code, out, errs = authRun(in, "audit", "verify")
	check("through the socket", code, out, errs)
}

// A wiped log holds no record, and verify says so rather than "ok: 0
// records" (auth spec §19); --allow-empty is for a log that is meant to be
// empty.
func TestVerifyFailsOnAnEmptyLog(t *testing.T) {
	data := t.TempDir()
	if err := os.MkdirAll(filepath.Join(data, "audit"), 0o700); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("audit", "verify", "--data", data)
	if code != 1 || strings.HasPrefix(out, "ok") || !strings.Contains(errs, "no record at all") {
		t.Errorf("verify an empty log: %d\nstdout %q\nstderr %q", code, out, errs)
	}
	if code, out, _ := runCLI("audit", "verify", "--allow-empty", "--data", data); code != 0 || !strings.HasPrefix(out, "ok: 0 records") {
		t.Errorf("verify --allow-empty: %d %q", code, out)
	}
}

// A --since window with no record is a quiet instance, not a wiped log: it
// passes, and says how far the whole chain goes (auth spec §19).
func TestVerifyPassesOnAnEmptyWindow(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	startServe(t, data, up.URL).stop()
	code, out, errs := runCLI("audit", "verify", "--since", "2099-01-01", "--data", data)
	if code != 0 || !strings.HasPrefix(out, "ok: no record since") || !strings.Contains(out, "the log ends at seq ") {
		t.Errorf("verify an empty window: %d\nstdout %q\nstderr %q", code, out, errs)
	}
}

// export then import into an empty data directory gives the same records
// (acceptance criterion 7); import refuses a directory with identities.
func TestExportImportCommands(t *testing.T) {
	up := upstreamServing(t, nil)
	a := startServe(t, t.TempDir(), up.URL)
	withStdin(t, "a-long-password\n", false, func() {
		authRun(a, "user", "create", "alice", "--password-stdin")
	})
	authRun(a, "token", "create", "alice")
	code, doc, errs := authRun(a, "auth", "export")
	if code != 0 || !strings.Contains(doc, `"alice"`) || !strings.Contains(errs, "hashes") {
		t.Fatalf("export: %d %s", code, errs)
	}
	file := filepath.Join(t.TempDir(), "export.json")
	os.WriteFile(file, []byte(doc), 0o600)
	if code, _, errs := authRun(a, "auth", "import", file); code != 1 || !strings.Contains(errs, "already") {
		t.Errorf("import into a directory with identities: %d %s", code, errs)
	}
	b := startServe(t, t.TempDir(), up.URL)
	code, out, errs := authRun(b, "auth", "import", file)
	if code != 0 || out != "imported 1 users, 0 service accounts, 2 groups, 1 tokens\n" {
		t.Fatalf("import: %d %q %s", code, out, errs)
	}
	if _, out, _ := authRun(b, "user", "list"); !strings.Contains(out, "alice") {
		t.Errorf("after import:\n%s", out)
	}
}
