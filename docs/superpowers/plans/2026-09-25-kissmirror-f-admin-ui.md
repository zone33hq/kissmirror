# KissMirror Plan F — The Admin Web UI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 3 of KissMirror: an operator does the daily work in a browser with one password, on the main listener, without SSH and without the loopback socket: sign in, find objects and purge or invalidate them through a confirmation page, run cleanup, read the events and the upstreams' health, the blobs, the effective configuration and the guides, and the figures the dashboard already shows. The dashboard stays public; signed in, it grows the actions. Users come later behind one interface.

**Architecture:** The configuration gains an `admin_ui` block whose secret is read like an upstream's credentials and never printed. The admin API's handlers become thin wrappers over one `admin.Service` (`Operations`), which the new `internal/adminui` package calls too, so a purge from a browser and from the CLI are one code path; exact-key selections (`Keys`) join the glob and whole-repo forms. `adminui` holds the constant-time password authenticator behind an `Authenticator` interface, in-memory sessions with an opaque cookie, a per-address rate limiter, CSRF tokens and the cross-site refusal, and one `html/template` per page over the dashboard's CSS with the dashboard's CSP (`form-action 'self'` on signed-in pages). The dashboard renders a signed-in variant when the UI reports an operator. The server mounts `/_admin/` on the main listener only. `serve` wires it all, warns at start when the UI runs over plain HTTP with no trusted proxy, and the UI records an event at the first sign-in that travelled in clear.

**Tech Stack:** Go 1.26, standard library only for the new code (`crypto/rand`, `crypto/sha256`, `crypto/subtle`, `html/template`, `net/http`); `gopkg.in/yaml.v3` and `modernc.org/sqlite` as before. No new Go dependency.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-admin-ui-design.md`, which extends the step-1 spec (§11.2, §11.3) and the step-2 spec (§9). The rulings the drafting made against the spec are in the footer and must be written into the spec when this plan is merged.

**How this plan was made:** as Plans B to E: the code was written and tested first in a scratch copy by two drafting agents in parallel on a seeded base that fixed the shared names (the configuration block, the service interface and the `Keys` fields, the dashboard's `Operator` hook, the server's mount option), merged, then a third agent wired `serve` and wrote the integration test against the real binary; the whole draft was reviewed by the strongest model with a live probe, fixed in one wave, verified task by task on a clean checkout (each task's tests fail before its code and pass after, the end state equals the draft), race-run on macOS and on Linux, and only then assembled: every code block below is a tested file, byte for byte.

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. **No new dependency**: the standard library, `gopkg.in/yaml.v3` and `modernc.org/sqlite` only.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`. `gofmt -l .` prints nothing; `go vet` is silent with and without `-tags e2e,live,crash,bench`.
- Tests pass on macOS and on Linux. A task that touches `internal/adminui`, `internal/admin` or `internal/server` is run three times under `-race` before it is committed. **No sleep as synchronisation in tests** (fake clocks, `eventually`, a recorder in place of the limiter's wait).
- **The password lives only in `config.AdminUI`'s unexported field**, read from a file or an environment variable at load; it never appears in `config show`, `/_status`, a log, an event, an error or a page; the authenticator keeps a digest and compares in constant time.
- **The UI exists only when a password is configured.** Without one, the binary behaves exactly as step 2: `/_admin/` is 404 and `/` carries no "Sign in" link (`dashboard.Deps.Operator` stays nil).
- **No script, no external resource in any page.** Every page carries the dashboard's CSP; signed-in pages and the login page allow `form-action 'self'`, the signed-out dashboard keeps `form-action 'none'`; `Cache-Control: no-store` on every admin page.
- Sessions are opaque 256-bit identifiers in the cookie `kissmirror_admin` (`HttpOnly`, `SameSite=Strict`, `Path=/`, `Secure` under TLS, no `Max-Age`), in memory, idle `session_hours`, absolute seven days, at most 100. Every POST carries a per-session CSRF token; every `/_admin/` request is refused when `Origin` or `Sec-Fetch-Site` says cross-site; anything but GET and POST is 405.
- After five failed sign-ins from one address within ten minutes, every attempt from that address waits `LimiterWait` (ten seconds) before it is answered; the wait never holds a lock another address needs.
- `/_admin/` is served on the main listener only: never on a repo listener, never on the admin socket. Every list is bounded (objects and search: limit 200 by default, 5000 at most; blobs: paged with `after`), and every destructive action passes a confirmation page that shows its scope and count.
- Errors are prefixed with the package name (`adminui: …`, `admin: …`); configuration errors keep the key-name convention. Comments say why, in full sentences, with spec references; English; no em-dashes.
- Commit after every task with a conventional-commit message. A trailer comes after a blank line (`git commit -m "<subject>" -m "<trailer>"`).
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. Templates and YAML follow the same rule.

## Review Focus

1. A password that is wrong five times from one address must slow the sixth attempt and not the next address, and parallel attempts from the penalised address must queue rather than share one wait (Task 4's limiter tests with a fake clock and a recorder; Task 7's integration test measures the sixth attempt).
2. A cross-site POST with a valid cookie (`Origin: https://evil.example`, or `Sec-Fetch-Site: cross-site`) must be refused on every action, and a same-origin form POST through a trusted proxy's forwarded host must be accepted (Task 4's CSRF tests, Task 5's handler tests, Task 7's integration test).
3. A confirmation page must act on exactly what it showed: a selection carried through the form, a glob's count re-derived at confirm time, a search's "everything matching" turned into an exact-key selection, and a store walk offered when the index rebuilds (Task 5's confirm-flow tests, Task 2's `Keys` semantics).
4. The signed-out surface must be exactly step 2's: no "Sign in" link and `form-action 'none'` without a configured password, the same headers on `/`, `/_status`, `/_metrics` and `/_guides/` (Task 6's three dashboard variants, Task 7's "admin_ui unset" case).
5. A dashboard tab refreshing every 30 seconds must not keep a session alive for seven days: `SignedIn` and `FormToken` do not extend a session, only admin pages count as activity (Task 4's session tests).

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/config/adminui_test.go                      Task 1
cmd/kissmirror/config_cmd_test.go                    (replaced) Task 1
internal/config/config.go                            (replaced) Task 1
internal/config/raw.go                               (replaced) Task 1
internal/config/resolve.go                           (replaced) Task 1
internal/config/show.go                              (replaced) Task 1
internal/config/defaults.yaml                        (replaced) Task 1
internal/config/adminui.go                           Task 1
internal/admin/service_test.go                       Task 2
internal/admin/service.go                            Task 2
internal/admin/api.go                                (replaced) Task 2
internal/admin/blobs.go                              (replaced) Task 2
internal/server/adminui_test.go                      Task 3
internal/server/harness_test.go                      (replaced) Task 3
internal/server/server.go                            (replaced) Task 3
internal/adminui/auth_test.go                        Task 4
internal/adminui/sessions_test.go                    Task 4
internal/adminui/limiter_test.go                     Task 4
internal/adminui/csrf_test.go                        Task 4
internal/adminui/doc.go                              Task 4
internal/adminui/auth.go                             Task 4
internal/adminui/sessions.go                         Task 4
internal/adminui/limiter.go                          Task 4
internal/adminui/csrf.go                             Task 4
internal/adminui/harness_test.go                     Task 5
internal/adminui/ui_test.go                          Task 5
internal/adminui/objects_test.go                     Task 5
internal/adminui/pages_test.go                       Task 5
internal/dashboard/style_test.go                     Task 5
internal/dashboard/status.go                         (replaced) Task 5
internal/dashboard/style.go                          Task 5
internal/dashboard/operator.go                       Task 5
internal/adminui/ui.go                               Task 5
internal/adminui/login.go                            Task 5
internal/adminui/objects.go                          Task 5
internal/adminui/pages.go                            Task 5
internal/adminui/templates/layout.tmpl               Task 5
internal/adminui/templates/login.tmpl                Task 5
internal/adminui/templates/message.tmpl              Task 5
internal/adminui/templates/notready.tmpl             Task 5
internal/adminui/templates/objects.tmpl              Task 5
internal/adminui/templates/search.tmpl               Task 5
internal/adminui/templates/confirm.tmpl              Task 5
internal/adminui/templates/result.tmpl               Task 5
internal/adminui/templates/blobs.tmpl                Task 5
internal/adminui/templates/events.tmpl               Task 5
internal/adminui/templates/cleanup.tmpl              Task 5
internal/adminui/templates/config.tmpl               Task 5
internal/adminui/templates/guides.tmpl               Task 5
internal/dashboard/operator_test.go                  Task 6
internal/dashboard/plainhttp_test.go                 Task 6
internal/dashboard/page.go                           (replaced) Task 6
internal/dashboard/page.tmpl                         (replaced) Task 6
cmd/kissmirror/serve_adminui_test.go                 Task 7
cmd/kissmirror/serve_cmd.go                          (replaced) Task 7
```

---

### Task 1: The `admin_ui` configuration block

The block of spec §4: `password_file` or `password_env` (exactly one, or neither, which leaves the UI off even with `session_hours` set), `session_hours` from 1 to 168 with a default of 12. The secret is read at load through the same `readSecret` an upstream's `auth` uses: a file's whole content with its trailing newline stripped, or an environment variable; an unreadable file, an unset variable or an empty secret fails the start with the key name in the message, as the other configuration errors do. `AdminUI.Enabled()` is true exactly when a secret was read; `Password()` is the only way to read it; `LogValue`, `String` and `GoString` print the source, never the value. `config show` always writes the block, with the file or variable name only, so that its output reloads to the same configuration and a `config show` in a ticket leaks nothing; the `cmd/kissmirror` test that pins it is replaced here.

**Files:**
- Replace: `internal/config/config.go`
- Replace: `internal/config/raw.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/show.go`
- Replace: `internal/config/defaults.yaml`
- Create: `internal/config/adminui.go`
- Test: `internal/config/adminui_test.go`
- Test: `cmd/kissmirror/config_cmd_test.go`

**Interfaces:**
- Consumes: Plan A's config package; the seeded `config.AdminUI` (`Enabled`, `Password`, `SetPassword`).
- Produces: the raw keys `admin_ui.password_file`, `admin_ui.password_env`, `admin_ui.session_hours`; `resolveAdminUI`; `AdminUI.LogValue`; the validation messages `adminui_test.go` pins; `config show`'s `admin_ui:` block.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/adminui_test.go`:

```go
package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The admin UI is off unless a password is configured (step-3 spec §4), and
// the idle limit of a session defaults to twelve hours.
func TestAdminUIIsOffByDefault(t *testing.T) {
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.AdminUI
	if a.Enabled() || a.Password() != "" || a.PasswordFile != "" || a.PasswordEnv != "" {
		t.Fatalf("admin_ui: %v, enabled %v", a, a.Enabled())
	}
	if a.SessionHours != 12 {
		t.Errorf("session_hours = %d, want the default 12", a.SessionHours)
	}
	// session_hours alone, with neither form of the password, is a valid
	// file whose UI stays off: the operator may prepare the block before the
	// secret exists.
	cfg, err = loadString(t, "data: /d\nadmin_ui: { session_hours: 4 }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminUI.Enabled() || cfg.AdminUI.SessionHours != 4 {
		t.Fatalf("admin_ui: %v, enabled %v", cfg.AdminUI, cfg.AdminUI.Enabled())
	}
}

// The secret is read like an upstream's auth: the whole file with its
// trailing newline stripped, or the variable as it is (spec §4).
func TestAdminUIPassword(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte("  a pass phrase \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadString(t, "data: /d\nadmin_ui: { password_file: "+pw+", session_hours: 8 }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.AdminUI
	if !a.Enabled() || a.Password() != "  a pass phrase " || a.PasswordFile != pw || a.SessionHours != 8 {
		t.Fatalf("from a file: %v, password %q", a, a.Password())
	}

	cfg, err = loadString(t, "data: /d\nadmin_ui: { password_env: ADMIN_PASSWORD }\n", map[string]string{"ADMIN_PASSWORD": "from-env"})
	if err != nil {
		t.Fatal(err)
	}
	a = cfg.AdminUI
	if !a.Enabled() || a.Password() != "from-env" || a.PasswordEnv != "ADMIN_PASSWORD" {
		t.Fatalf("from the environment: %v, password %q", a, a.Password())
	}
	// The default idle limit is merged under a block that sets only the
	// password.
	if a.SessionHours != 12 {
		t.Errorf("session_hours = %d, want the default 12", a.SessionHours)
	}
}

// Every mistake in the block stops the start, and names the key.
func TestAdminUIFailures(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, yaml, want string
	}{
		{"both forms", "admin_ui: { password_env: ADMIN_PASSWORD, password_file: /f }", "admin_ui: set one of password_file or password_env, not both"},
		{"variable not set", "admin_ui: { password_env: NOPE }", "admin_ui: environment variable NOPE is not set"},
		{"variable empty", "admin_ui: { password_env: EMPTY }", "admin_ui: the secret from EMPTY is empty"},
		{"file unreadable", "admin_ui: { password_file: /no/such/admin-password }", "admin_ui: open /no/such/admin-password"},
		{"file empty", "admin_ui: { password_file: " + empty + " }", "admin_ui: the secret from " + empty + " is empty"},
		{"session_hours zero", "admin_ui: { password_env: ADMIN_PASSWORD, session_hours: 0 }", "admin_ui.session_hours: 0 is not between 1 and 168"},
		{"session_hours too long", "admin_ui: { password_env: ADMIN_PASSWORD, session_hours: 169 }", "admin_ui.session_hours: 169 is not between 1 and 168"},
		{"session_hours negative without a password", "admin_ui: { session_hours: -1 }", "admin_ui.session_hours: -1 is not between 1 and 168"},
		{"unknown key", "admin_ui: { password: hunter2 }", "field password not found"},
	}
	env := map[string]string{"ADMIN_PASSWORD": "s3cret-admin", "EMPTY": ""}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, "data: /d\n"+c.yaml+"\n", env)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not say %q", err, c.want)
			}
			if !strings.Contains(err.Error(), "kissmirror.yaml") {
				t.Errorf("error %q does not name the file", err)
			}
			if strings.Contains(err.Error(), "s3cret-admin") {
				t.Errorf("error %q carries the password", err)
			}
		})
	}
	// The bounds themselves are valid.
	for _, hours := range []string{"1", "168"} {
		if _, err := loadString(t, "data: /d\nadmin_ui: { password_env: ADMIN_PASSWORD, session_hours: "+hours+" }\n", env); err != nil {
			t.Errorf("session_hours %s: %v", hours, err)
		}
	}
}

// adminUIFixture loads a configuration whose admin UI password comes from
// the environment.
func adminUIFixture(t *testing.T) *Config {
	t.Helper()
	cfg, err := loadString(t, "data: /d\nadmin_ui: { password_env: ADMIN_PASSWORD, session_hours: 6 }\n",
		map[string]string{"ADMIN_PASSWORD": "s3cret-admin"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminUI.Password() != "s3cret-admin" {
		t.Fatalf("password %q", cfg.AdminUI.Password())
	}
	return cfg
}

// The password never appears in anything fmt or slog writes (spec §4, §9).
func TestAdminUINeverPrintsItsPassword(t *testing.T) {
	cfg := adminUIFixture(t)
	a := cfg.AdminUI
	printed := []string{
		fmt.Sprintf("%v", a), fmt.Sprintf("%+v", a), fmt.Sprintf("%#v", a), fmt.Sprintf("%s", a),
		fmt.Sprintf("%v", &a), fmt.Sprintf("%+v", &a), fmt.Sprintf("%#v", &a),
		fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", *cfg), fmt.Sprintf("%#v", *cfg),
	}
	for _, s := range printed {
		if strings.Contains(s, "s3cret-admin") {
			t.Errorf("the password was printed: %s", s)
		}
	}
	// Where the password comes from stays visible.
	if s := fmt.Sprintf("%v", a); !strings.Contains(s, "password_env") {
		t.Errorf("%q does not say where the password comes from", s)
	}
	handlers := map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	}
	for name, newHandler := range handlers {
		var b bytes.Buffer
		slog.New(newHandler(&b)).Info("config", "admin_ui", a, "pointer", &a, "config", cfg)
		if out := b.String(); strings.Contains(out, "s3cret-admin") {
			t.Errorf("the %s handler logged the password: %s", name, out)
		}
	}
}

// config show writes the block with the name of the variable or the file,
// never the secret, and its output loads back to the same block (spec §4).
func TestShowWritesTheAdminUIBlockWithoutItsPassword(t *testing.T) {
	cfg := adminUIFixture(t)
	out := show(t, cfg)
	if strings.Contains(out, "s3cret-admin") {
		t.Fatalf("Show printed the admin password:\n%s", out)
	}
	if !strings.Contains(out, "admin_ui:\n  password_env: ADMIN_PASSWORD\n  session_hours: 6\n") {
		t.Fatalf("Show lacks the admin_ui block:\n%s", out)
	}
	again, err := loadString(t, out, map[string]string{"ADMIN_PASSWORD": "s3cret-admin"})
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if again.AdminUI.Password() != "s3cret-admin" || again.AdminUI.SessionHours != 6 {
		t.Fatalf("admin_ui did not survive Show: %v", again.AdminUI)
	}

	// Off, the block still says its idle limit, so that a reload of the
	// output does not depend on a later version's default.
	off, err := loadString(t, "data: /d\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out = show(t, off)
	if !strings.Contains(out, "admin_ui:\n  session_hours: 12\n") {
		t.Fatalf("Show of an instance without the admin UI:\n%s", out)
	}
	again, err = loadString(t, out, nil)
	if err != nil || again.AdminUI.Enabled() {
		t.Fatalf("reload: %v, %v", again, err)
	}
}
```

Replace `cmd/kissmirror/config_cmd_test.go`:

```go
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConfigCheck(t *testing.T) {
	code, out, _ := runCLI("config", "check", writeConfig(t, "data: /d\n"))
	if code != 0 || out != "ok: 8 repos enabled: docker, ecr-public, gcr, ghcr, k8s, mcr, pypi, quay\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", "--data", "/d")
	if code != 0 || !strings.HasPrefix(out, "ok: ") {
		t.Fatalf("defaults only: code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nbuiltin_repos: false\n"))
	if code != 0 || out != "ok: no repo enabled\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	// Two or more repos: the count and the names, in order.
	// One repo: the singular. builtin_repos: false leaves the one named here.
	code, out, _ = runCLI("config", "check", writeConfig(t, "data: /d\nbuiltin_repos: false\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n"))
	if code != 0 || out != "ok: 1 repo enabled: tools\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
	code, out, _ = runCLI("config", "check", writeConfig(t, `
data: /d
builtin_repos: false
repos:
  tools: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
  alpha: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
`))
	if code != 0 || out != "ok: 2 repos enabled: alpha, tools\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestConfigCheckReportsErrors(t *testing.T) {
	path := writeConfig(t, "data: /d\nlisen: x\n")
	code, _, errs := runCLI("config", "check", path)
	if code != 1 || !strings.Contains(errs, path) || !strings.Contains(errs, "lisen") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestConfigShow(t *testing.T) {
	t.Setenv("NEXUS_PASSWORD", "s3cret")
	path := writeConfig(t, `
data: /d
repos:
  pypi:
    upstreams:
      - { name: internal, url: "https://nexus.corp/simple/", auth: { username: ci, password_env: NEXUS_PASSWORD } }
      - { preset: pypi.org }
`)
	code, out, errs := runCLI("config", "show", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "https://pypi.org/simple/") {
		t.Fatalf("out:\n%s", out)
	}
}

// The admin UI's password is a secret like an upstream's: `config show`
// names where it comes from and never prints it (step-3 spec §4).
func TestConfigShowNeverPrintsTheAdminPassword(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte("s3cret-admin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, "data: /d\nadmin_ui: { password_file: "+pw+" }\n")
	code, out, errs := runCLI("config", "show", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if strings.Contains(out, "s3cret-admin") || !strings.Contains(out, "password_file: "+pw) {
		t.Fatalf("out:\n%s", out)
	}
}

func TestConfigUsage(t *testing.T) {
	for _, args := range [][]string{{"config"}, {"config", "frob"}, {"config", "show", "a", "b"}, {"config", "show", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `adminui_test.go` fails: the `admin_ui` key is unknown to the loader, and the `config show` test finds no `admin_ui:` block.

- [ ] **Step 3: Write the implementation**

Replace `internal/config/config.go`:

```go
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
)

// Formats of a repo.
const (
	FormatPyPI = "pypi"
	FormatRaw  = "raw"
	FormatOCI  = "oci"
)

// Config is the resolved configuration: defaults applied, presets expanded,
// secrets read, everything validated. The YAML tags serve Show.
type Config struct {
	Listen        string
	AdminListen   string
	Data          string // absolute
	TLS           TLS
	Dashboard     bool
	ShutdownDrain Duration
	BuiltinRepos  bool
	Log           Log
	Egress        Egress
	Cleanup       Cleanup
	// TrustedProxies is the list of networks whose X-Forwarded-* headers are
	// believed, as it was written. Empty — the default — trusts nobody.
	// SetTrustedProxies is what fills it, because the parsed form beside it
	// has to stay in step.
	TrustedProxies []string
	Repos          []*Repo // enabled repos only, sorted by name
	// OCI holds the format-wide settings of the OCI spec §5.2.
	OCI OCI
	// AdminUI is the admin web UI of the step-3 spec (§4): off unless a
	// password is configured.
	AdminUI AdminUI

	// trusted is TrustedProxies parsed once, at load. It is unexported so
	// that it can never disagree with the strings above: TrustsProxy reads
	// it on every request and a Config built by hand (a test) is simply
	// trusting nobody until SetTrustedProxies is called.
	trusted []netip.Prefix
}

// SetTrustedProxies validates the list and keeps both forms. An entry is a
// CIDR ("10.0.0.0/8", "2001:db8::/32") or a plain address, which stands for
// the single host (/32 or /128): an operator naming the one reverse proxy in
// front should not have to think about masks.
//
// It is a method rather than a field so that no caller can set the strings
// without the parsed prefixes; the server and the guides ask TrustsProxy.
func (c *Config) SetTrustedProxies(list []string) error {
	prefixes := make([]netip.Prefix, 0, len(list))
	for _, entry := range list {
		p, err := parsePrefix(entry)
		if err != nil {
			return fmt.Errorf("trusted_proxies: %w", err)
		}
		prefixes = append(prefixes, p)
	}
	c.TrustedProxies = list
	c.trusted = prefixes
	return nil
}

// parsePrefix accepts a CIDR or a bare address.
func parsePrefix(entry string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(entry); err == nil {
		// Masked, so that "10.0.0.7/8" means the network the operator meant
		// rather than never matching anything.
		return p.Masked(), nil
	}
	addr, err := netip.ParseAddr(entry)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is neither a CIDR network (10.0.0.0/8) nor an address", entry)
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// TrustsProxy reports whether a connection from this address may set the
// X-Forwarded-* headers: the client address of the request log (spec §11.5)
// and the host the guides and the dashboard print (spec §11.7).
//
// The default is to trust nobody, because both headers are public input: a
// listener reachable by clients would otherwise let anyone decide what the
// log says about them. remote is the connection's own address, with or
// without its port; anything that is not an IP address — a Unix socket —
// matches nothing.
func (c *Config) TrustsProxy(remote string) bool {
	if len(c.trusted) == 0 {
		return false
	}
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	addr, err := netip.ParseAddr(remote)
	if err != nil {
		return false
	}
	// The zone goes with the mapping: netip.Prefix.Contains is false for any
	// address that carries one, so a link-local proxy — "fe80::1%eth0" as the
	// peer of a Unix-less local hop — would never match a prefix that names
	// it. The zone says which interface, not which address.
	addr = addr.Unmap().WithZone("")
	for _, p := range c.trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// Repo returns the enabled repo of that name, or nil.
func (c *Config) Repo(name string) *Repo {
	for _, r := range c.Repos {
		if r.Name == name {
			return r
		}
	}
	return nil
}

type TLS struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// Enabled reports whether the public listener serves HTTPS.
func (t TLS) Enabled() bool { return t.Cert != "" }

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	// Requests selects which client requests get their log line (spec
	// §11.5): every one (the default), only the ones an operator would look
	// for, or none. Metrics, /_status and the events never depend on it.
	Requests string `yaml:"requests"`
}

// The values of `log.requests`.
const (
	LogRequestsAll    = "all"    // one line per client request
	LogRequestsErrors = "errors" // a status of 400 or more, a stale answer, a cut transfer
	LogRequestsNone   = "none"   // no request line at all
)

// Egress is how KissMirror reaches its upstreams. The proxy URL never holds
// credentials: they come from ProxyAuth, through the environment or a file,
// like every other secret.
type Egress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *Auth    `yaml:"proxy_auth,omitempty"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type Cleanup struct {
	MaxSize    Size      `yaml:"max_size"`
	UnusedDays int       `yaml:"unused_days"`
	MinFree    MinFree   `yaml:"min_free"`
	At         ClockTime `yaml:"at"`
}

type Repo struct {
	Name   string `yaml:"-"`
	Format string `yaml:"format"`
	// UnusedDays is the repo's own value when it sets one, else
	// cleanup.unused_days; 0 keeps objects forever (cleanup rule 1, §10).
	UnusedDays int      `yaml:"unused_days"`
	Deny       []string `yaml:"deny,omitempty"`
	// Aliases are URL prefixes routed to this repo as if they were /<name>
	// (OCI spec §4.4: Nexus-shaped paths). Each starts with "/". Only a pypi
	// or raw repo has one: an oci repo has no /<name> path to stand for.
	Aliases []string `yaml:"aliases,omitempty"`
	// Listen is an oci repo's own listener (OCI spec §4.4: Nexus's connector
	// port), on which bare /v2/<name> is always this repo. Empty: none.
	Listen    string      `yaml:"listen,omitempty"`
	Upstreams []*Upstream `yaml:"upstreams"`
}

// OCI is the format-wide configuration of the OCI spec §5.2.
type OCI struct {
	// DefaultRepo owns bare /v2/<name> requests on the main listener (§4.1
	// rule 2). It must name an enabled oci repo; the built-in is "docker".
	DefaultRepo string `yaml:"default_repo"`
}

// Upstream is one source of a repo. URL always ends in "/".
type Upstream struct {
	Preset      string   `yaml:"preset,omitempty"`
	Name        string   `yaml:"name"`
	URL         string   `yaml:"url"`
	Auth        *Auth    `yaml:"auth,omitempty"`
	Names       []string `yaml:"names,omitempty"`
	TTL         TTL      `yaml:"ttl"`
	NotFoundTTL Duration `yaml:"not_found_ttl"`
	// FileHosts has no omitempty: an explicit `file_hosts: []` narrows a
	// preset, and Show must write it, or a reload of its own output would
	// widen the upstream back to the preset's hosts.
	FileHosts    []string `yaml:"file_hosts"`
	MaxDownloads int      `yaml:"max_downloads"`
	// LibraryPrefix (oci) makes a single-segment image name library/<name>
	// before the upstream is asked and in the store key (OCI spec §4.2):
	// Docker Hub's official images.
	LibraryPrefix bool `yaml:"library_prefix,omitempty"`
	// BlobHosts (oci) lists the hosts blob downloads are known to redirect
	// to. Informational (OCI spec §7.2): blob redirects follow any HTTPS host.
	BlobHosts []string `yaml:"blob_hosts,omitempty"`
}

// Auth holds where a credential comes from and, unexported, its value. YAML
// never sees the secret, because the fields that hold it are unexported; fmt
// and slog never see it either, because of the three methods below. Password
// and Token are the only ways to read it.
type Auth struct {
	Username     string `yaml:"username,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	TokenEnv     string `yaml:"token_env,omitempty"`
	TokenFile    string `yaml:"token_file,omitempty"`

	password, token string
}

// String says where the credential comes from, never what it is. The
// receiver is a value, so that both Auth and *Auth carry the method and fmt
// uses it wherever an Auth is nested, in an Upstream or in a Config.
func (a Auth) String() string {
	switch {
	case a.PasswordEnv != "":
		return fmt.Sprintf("basic(username=%s, password_env=%s)", a.Username, a.PasswordEnv)
	case a.PasswordFile != "":
		return fmt.Sprintf("basic(username=%s, password_file=%s)", a.Username, a.PasswordFile)
	case a.TokenEnv != "":
		return fmt.Sprintf("bearer(token_env=%s)", a.TokenEnv)
	case a.TokenFile != "":
		return fmt.Sprintf("bearer(token_file=%s)", a.TokenFile)
	}
	return "auth(no credential)"
}

// GoString covers %#v, which would otherwise print the unexported fields.
func (a Auth) GoString() string { return "config.Auth(" + a.String() + ")" }

// LogValue covers slog, whose handlers format an unknown value the way fmt
// does.
func (a Auth) LogValue() slog.Value { return slog.StringValue(a.String()) }

// Password returns the basic-auth password, or "" for token auth.
func (a *Auth) Password() string { return a.password }

// Token returns the bearer token, or "" for basic auth.
func (a *Auth) Token() string { return a.token }

// AdminUI is the `admin_ui` block of the step-3 spec §4. The password is read
// from a file or an environment variable at load, like an upstream's Auth,
// and kept in an unexported field so that neither YAML nor fmt ever sees it.
type AdminUI struct {
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	SessionHours int    `yaml:"session_hours"`

	password string
}

// Enabled reports whether a password is configured, which is what turns the
// admin UI on (spec §4).
func (a AdminUI) Enabled() bool { return a.password != "" }

// Password is the only way to read the secret.
func (a AdminUI) Password() string { return a.password }

// SetPassword is how the loader stores the secret it read; tests use it too.
func (a *AdminUI) SetPassword(p string) { a.password = p }

// String and GoString keep the secret out of fmt and slog.
func (a AdminUI) String() string   { return "admin_ui{" + a.source() + "}" }
func (a AdminUI) GoString() string { return a.String() }

// LogValue covers slog the way Auth's does: a handler that formats an unknown
// value itself is given the same sentence as fmt.
func (a AdminUI) LogValue() slog.Value { return slog.StringValue(a.String()) }

func (a AdminUI) source() string {
	switch {
	case a.PasswordFile != "":
		return "password_file"
	case a.PasswordEnv != "":
		return "password_env"
	}
	return "off"
}
```

Replace `internal/config/raw.go`:

```go
package config

// The raw types are what the YAML decodes into. Pointers mean "not set", so
// that presets and defaults can fill the gaps in resolve.go.

type rawConfig struct {
	Listen        string   `yaml:"listen"`
	AdminListen   string   `yaml:"admin_listen"`
	Data          string   `yaml:"data"`
	TLS           TLS      `yaml:"tls"`
	Dashboard     bool     `yaml:"dashboard"`
	ShutdownDrain Duration `yaml:"shutdown_drain"`
	BuiltinRepos  bool     `yaml:"builtin_repos"`
	// TrustedProxies replaces whole, like every list: an operator who names
	// one proxy is not adding to a default set, because there is none.
	TrustedProxies []string             `yaml:"trusted_proxies"`
	Log            Log                  `yaml:"log"`
	Egress         rawEgress            `yaml:"egress"`
	Cleanup        Cleanup              `yaml:"cleanup"`
	Presets        map[string]rawPreset `yaml:"presets"`
	Repos          map[string]*rawRepo  `yaml:"repos"`
	OCI            rawOCI               `yaml:"oci"`
	AdminUI        rawAdminUI           `yaml:"admin_ui"`

	// userDefaultRepo says whether the user's own file sets
	// oci.default_repo. The built-in value names the built-in docker repo,
	// and an instance whose oci repos are all off must not fail on a default
	// it never wrote (OCI spec §5.2); a value the user wrote is always
	// checked. load sets it, from the user's text before the merge.
	userDefaultRepo bool
}

// rawAdminUI is the `admin_ui` block of the step-3 spec §4. Only the names
// of the secret's sources are decoded here; the secret itself is read in
// resolveAdminUI.
type rawAdminUI struct {
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	SessionHours int    `yaml:"session_hours"`
}

type rawOCI struct {
	DefaultRepo string `yaml:"default_repo"`
}

type rawEgress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *rawAuth `yaml:"proxy_auth"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type rawPreset struct {
	Format        string    `yaml:"format"`
	URL           string    `yaml:"url"`
	FileHosts     []string  `yaml:"file_hosts"`
	TTL           *TTL      `yaml:"ttl"`
	NotFoundTTL   *Duration `yaml:"not_found_ttl"`
	MaxDownloads  *int      `yaml:"max_downloads"`
	LibraryPrefix *bool     `yaml:"library_prefix"`
	BlobHosts     []string  `yaml:"blob_hosts"`
}

type rawRepo struct {
	Format     string        `yaml:"format"`
	Enabled    *bool         `yaml:"enabled"`
	UnusedDays *int          `yaml:"unused_days"`
	Deny       []string      `yaml:"deny"`
	Aliases    []string      `yaml:"aliases"`
	Listen     string        `yaml:"listen"`
	Upstreams  []rawUpstream `yaml:"upstreams"`
}

type rawUpstream struct {
	Preset       string    `yaml:"preset"`
	Name         string    `yaml:"name"`
	URL          string    `yaml:"url"`
	Auth         *rawAuth  `yaml:"auth"`
	Names        []string  `yaml:"names"`
	TTL          *TTL      `yaml:"ttl"`
	NotFoundTTL  *Duration `yaml:"not_found_ttl"`
	FileHosts    []string  `yaml:"file_hosts"`
	MaxDownloads *int      `yaml:"max_downloads"`
	// LibraryPrefix is a pointer so that an explicit false overrides a
	// preset's true, and BlobHosts a list whose explicit [] narrows a
	// preset's, as file_hosts does.
	LibraryPrefix *bool    `yaml:"library_prefix"`
	BlobHosts     []string `yaml:"blob_hosts"`
}

type rawAuth struct {
	Username     string `yaml:"username"`
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	TokenEnv     string `yaml:"token_env"`
	TokenFile    string `yaml:"token_file"`
}
```

Replace `internal/config/resolve.go`:

```go
package config

import (
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

const (
	defaultNotFoundTTL  = Duration(10 * time.Minute)
	defaultMaxDownloads = 32
)

// defaultTTL is the freshness of pages (pypi), files (raw) or tags (oci)
// when neither the upstream entry nor its preset sets one (spec §5.3, OCI
// spec §5.2). An oci tag gets the same 30 seconds as a pypi page, for the
// same reason: a CI job pulls what the previous job has just pushed.
var defaultTTL = map[string]TTL{
	FormatPyPI: {D: 30 * time.Second},
	FormatRaw:  {D: 24 * time.Hour},
	FormatOCI:  {D: 30 * time.Second},
}

// resolve validates the decoded file and builds the Config.
func resolve(raw *rawConfig, opts Options) (*Config, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.LookupEnv
	}
	cfg := &Config{
		Listen: raw.Listen, AdminListen: raw.AdminListen, Data: raw.Data, TLS: raw.TLS,
		Dashboard: raw.Dashboard, ShutdownDrain: raw.ShutdownDrain, BuiltinRepos: raw.BuiltinRepos,
		Log: raw.Log, Cleanup: raw.Cleanup,
		Egress: Egress{Proxy: raw.Egress.Proxy, NoProxy: raw.Egress.NoProxy, CAFile: raw.Egress.CAFile},
	}
	switch {
	case cfg.Data == "" && !opts.DataOptional:
		return nil, errors.New("data: required (set `data` in the configuration file, or pass --data)")
	case (cfg.TLS.Cert == "") != (cfg.TLS.Key == ""):
		return nil, errors.New("tls: cert and key must be set together")
	case !slices.Contains([]string{"debug", "info", "warn", "error"}, cfg.Log.Level):
		return nil, fmt.Errorf("log.level: %q is not one of debug, info, warn, error", cfg.Log.Level)
	case !slices.Contains([]string{"json", "text"}, cfg.Log.Format):
		return nil, fmt.Errorf("log.format: %q is not one of json, text", cfg.Log.Format)
	case !slices.Contains([]string{LogRequestsAll, LogRequestsErrors, LogRequestsNone}, cfg.Log.Requests):
		return nil, fmt.Errorf("log.requests: %q is not one of all, errors, none", cfg.Log.Requests)
	case cfg.Cleanup.UnusedDays < 0:
		return nil, errors.New("cleanup.unused_days: must not be negative")
	}
	for _, l := range []struct{ field, addr string }{{"listen", cfg.Listen}, {"admin_listen", cfg.AdminListen}} {
		if err := checkListen(l.field, l.addr); err != nil {
			return nil, err
		}
	}
	// Parsed at load, not per request: a malformed network must stop the
	// process, not silently widen or narrow what the log believes.
	if err := cfg.SetTrustedProxies(raw.TrustedProxies); err != nil {
		return nil, err
	}
	// With DataOptional and nothing naming a directory there is no path to
	// make absolute; Data stays empty and no caller of such a Config opens a
	// store.
	if cfg.Data != "" {
		abs, err := filepath.Abs(cfg.Data)
		if err != nil {
			return nil, fmt.Errorf("data: %w", err)
		}
		cfg.Data = abs
	}
	if err := checkEgress(cfg.Egress); err != nil {
		return nil, err
	}
	var err error
	if cfg.Egress.ProxyAuth, err = resolveProxyAuth(cfg.Egress.Proxy, raw.Egress.ProxyAuth, getenv); err != nil {
		return nil, err
	}
	if cfg.AdminUI, err = resolveAdminUI(raw.AdminUI, getenv); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(raw.Repos))
	for name := range raw.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rr := raw.Repos[name]
		if err := store.ValidateRepo(name); err != nil {
			return nil, fmt.Errorf("repos.%s: %w", name, err)
		}
		if rr == nil {
			return nil, fmt.Errorf("repos.%s: empty definition", name)
		}
		if rr.Enabled != nil && !*rr.Enabled {
			continue
		}
		repo, err := resolveRepo(name, rr, cfg.Cleanup.UnusedDays, raw.Presets, getenv)
		if err != nil {
			return nil, err
		}
		cfg.Repos = append(cfg.Repos, repo)
	}
	if err := checkAliases(cfg.Repos, names); err != nil {
		return nil, err
	}
	if err := checkRepoListeners(cfg); err != nil {
		return nil, err
	}
	if cfg.OCI.DefaultRepo, err = resolveDefaultRepo(cfg.Repos, raw.OCI.DefaultRepo, raw.userDefaultRepo); err != nil {
		return nil, err
	}
	return cfg, nil
}

// serviceRE matches a port given as a service name, as /etc/services spells
// it.
var serviceRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]*$`)

// checkListen accepts a "host:port" listen address. An empty host means
// every interface; the port is a number or a service name.
func checkListen(field, addr string) error {
	bad := fmt.Errorf("%s: %q is not a listen address (want host:port, such as \":8080\" or \"127.0.0.1:8081\")", field, addr)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return bad
	}
	if n, err := strconv.Atoi(port); err == nil {
		if n < 0 || n > 65535 {
			return bad
		}
		return nil
	}
	if !serviceRE.MatchString(port) {
		return bad
	}
	return nil
}

func checkEgress(e Egress) error {
	// The proxy URL can hold a password, so the error names the field and
	// says what is wrong; it never echoes the value.
	if e.Proxy != "" {
		u, err := url.Parse(e.Proxy)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return errors.New("egress.proxy: must be an absolute URL with a scheme and a host, such as http://proxy.corp:3128")
		}
		if u.User != nil {
			return errors.New("egress.proxy: must not contain credentials; put them in egress.proxy_auth")
		}
	}
	// A bundle that holds no certificate would be found only when a fetch
	// fails, so it is read and parsed here.
	if e.CAFile != "" {
		b, err := os.ReadFile(e.CAFile)
		if err != nil {
			return fmt.Errorf("egress.ca_file: %w", err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(b) {
			return fmt.Errorf("egress.ca_file: %s holds no PEM certificate", e.CAFile)
		}
	}
	return nil
}

// resolveProxyAuth reads the proxy's credentials. A proxy takes a user name
// and a password; a bearer token makes no sense there.
func resolveProxyAuth(proxy string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	if proxy == "" {
		return nil, errors.New("egress.proxy_auth: set without egress.proxy")
	}
	if ra.TokenEnv != "" || ra.TokenFile != "" {
		return nil, errors.New("egress.proxy_auth: needs username with one of password_env or password_file")
	}
	return resolveAuth("egress.proxy_auth", ra, getenv)
}

func resolveRepo(name string, rr *rawRepo, unusedDays int, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Repo, error) {
	where := "repos." + name
	if rr.Format != FormatPyPI && rr.Format != FormatRaw && rr.Format != FormatOCI {
		return nil, fmt.Errorf("%s: format must be %q, %q or %q, not %q", where, FormatPyPI, FormatRaw, FormatOCI, rr.Format)
	}
	if len(rr.Upstreams) == 0 {
		return nil, fmt.Errorf("%s: at least one upstream is required", where)
	}
	if err := checkGlobs(where+".deny", rr.Deny); err != nil {
		return nil, err
	}
	// The repo's own unused_days wins over cleanup.unused_days; 0 keeps
	// its objects forever.
	if rr.UnusedDays != nil {
		if *rr.UnusedDays < 0 {
			return nil, fmt.Errorf("%s.unused_days: must not be negative", where)
		}
		unusedDays = *rr.UnusedDays
	}
	// A repo's own listener exists for Docker clients, which need /v2/ at the
	// root of a host (OCI spec §4.4); no other format has a use for one.
	if rr.Listen != "" {
		if rr.Format != FormatOCI {
			return nil, fmt.Errorf("%s.listen: only an oci repo can have a listener of its own", where)
		}
		if err := checkListen(where+".listen", rr.Listen); err != nil {
			return nil, err
		}
	}
	if err := checkRepoAliases(where+".aliases", rr.Format, rr.Aliases); err != nil {
		return nil, err
	}
	repo := &Repo{Name: name, Format: rr.Format, UnusedDays: unusedDays, Deny: rr.Deny, Aliases: rr.Aliases, Listen: rr.Listen}
	seen := map[string]bool{}
	for i := range rr.Upstreams {
		u, err := resolveUpstream(fmt.Sprintf("%s.upstreams[%d]", where, i), &rr.Upstreams[i], rr.Format, presets, getenv)
		if err != nil {
			return nil, err
		}
		if seen[u.Name] {
			return nil, fmt.Errorf("%s: duplicate upstream name %q", where, u.Name)
		}
		seen[u.Name] = true
		repo.Upstreams = append(repo.Upstreams, u)
	}
	return repo, nil
}

func resolveUpstream(where string, ru *rawUpstream, format string, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Upstream, error) {
	u := &Upstream{Preset: ru.Preset, Name: ru.Name, URL: ru.URL, Names: ru.Names, FileHosts: ru.FileHosts, BlobHosts: ru.BlobHosts}
	ttl, notFound, maxDownloads, libraryPrefix := ru.TTL, ru.NotFoundTTL, ru.MaxDownloads, ru.LibraryPrefix
	if ru.Preset != "" {
		p, ok := presets[ru.Preset]
		if !ok {
			return nil, fmt.Errorf("%s: unknown preset %q", where, ru.Preset)
		}
		if p.Format != format {
			return nil, fmt.Errorf("%s: preset %q is for format %q, the repo is %q", where, ru.Preset, p.Format, format)
		}
		if u.Name == "" {
			u.Name = ru.Preset
		}
		if u.URL == "" {
			u.URL = p.URL
		}
		if u.FileHosts == nil {
			u.FileHosts = p.FileHosts
		}
		if ttl == nil {
			ttl = p.TTL
		}
		if notFound == nil {
			notFound = p.NotFoundTTL
		}
		if maxDownloads == nil {
			maxDownloads = p.MaxDownloads
		}
		if libraryPrefix == nil {
			libraryPrefix = p.LibraryPrefix
		}
		if u.BlobHosts == nil {
			u.BlobHosts = p.BlobHosts
		}
	}
	if u.Name == "" {
		return nil, fmt.Errorf("%s: name is required (or use a preset)", where)
	}
	if err := store.ValidateUpstream(u.Name); err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	normalised, err := normaliseURL(u.URL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	u.URL = normalised

	u.TTL = defaultTTL[format]
	if ttl != nil {
		u.TTL = *ttl
	}
	if u.TTL.Forever && format != FormatRaw {
		return nil, fmt.Errorf("%s: ttl \"forever\" is only allowed for raw repos", where)
	}
	u.NotFoundTTL = defaultNotFoundTTL
	if notFound != nil {
		u.NotFoundTTL = *notFound
	}
	u.MaxDownloads = defaultMaxDownloads
	if maxDownloads != nil {
		u.MaxDownloads = *maxDownloads
	}
	if u.MaxDownloads < 1 {
		return nil, fmt.Errorf("%s: max_downloads must be at least 1", where)
	}
	if len(u.FileHosts) > 0 && format != FormatPyPI {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi repos", where)
	}
	// Only true is refused elsewhere: Show writes library_prefix and
	// blob_hosts for oci upstreams alone, and a false or an empty list says
	// nothing a pypi or raw upstream could misread (OCI spec §5.2).
	u.LibraryPrefix = libraryPrefix != nil && *libraryPrefix
	if u.LibraryPrefix && format != FormatOCI {
		return nil, fmt.Errorf("%s: library_prefix only applies to oci repos", where)
	}
	if len(u.BlobHosts) > 0 && format != FormatOCI {
		return nil, fmt.Errorf("%s: blob_hosts only applies to oci repos", where)
	}
	if err := checkGlobs(where+".names", u.Names); err != nil {
		return nil, err
	}
	if u.Auth, err = resolveAuth(where+".auth", ru.Auth, getenv); err != nil {
		return nil, err
	}
	return u, nil
}

// normaliseURL checks an upstream URL and makes it end in "/".
func normaliseURL(s string) (string, error) {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("url %q must be an absolute http or https URL, without credentials, query or fragment", s)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u.String(), nil
}

func checkGlobs(where string, globs []string) error {
	for _, g := range globs {
		if g == "" {
			return fmt.Errorf("%s: empty pattern", where)
		}
	}
	return nil
}

// resolveAuth checks that exactly one form of credentials is given and reads
// the secret.
func resolveAuth(where string, ra *rawAuth, getenv func(string) (string, bool)) (*Auth, error) {
	if ra == nil {
		return nil, nil
	}
	a := &Auth{
		Username: ra.Username, PasswordEnv: ra.PasswordEnv, PasswordFile: ra.PasswordFile,
		TokenEnv: ra.TokenEnv, TokenFile: ra.TokenFile,
	}
	passwords := count(a.PasswordEnv, a.PasswordFile)
	tokens := count(a.TokenEnv, a.TokenFile)
	var err error
	switch {
	case a.Username != "" && passwords == 1 && tokens == 0:
		a.password, err = readSecret(a.PasswordEnv, a.PasswordFile, getenv)
	case a.Username == "" && passwords == 0 && tokens == 1:
		a.token, err = readSecret(a.TokenEnv, a.TokenFile, getenv)
	default:
		err = errors.New("auth needs either username with one of password_env or password_file, or one of token_env or token_file")
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", where, err)
	}
	return a, nil
}

func count(values ...string) int {
	n := 0
	for _, v := range values {
		if v != "" {
			n++
		}
	}
	return n
}

// readSecret reads a secret from an environment variable or from a file.
// The error never contains the secret.
func readSecret(env, file string, getenv func(string) (string, bool)) (string, error) {
	var secret string
	if env != "" {
		v, ok := getenv(env)
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", env)
		}
		secret = v
	} else {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		secret = strings.TrimRight(string(b), "\r\n")
	}
	if secret == "" {
		return "", fmt.Errorf("the secret from %s%s is empty", env, file)
	}
	return secret, nil
}
```

Replace `internal/config/show.go`:

```go
package config

import (
	"errors"
	"io"

	"gopkg.in/yaml.v3"
)

// showDoc is the shape of the configuration file.
type showDoc struct {
	Listen        string   `yaml:"listen"`
	AdminListen   string   `yaml:"admin_listen"`
	Data          string   `yaml:"data"`
	TLS           TLS      `yaml:"tls"`
	Dashboard     bool     `yaml:"dashboard"`
	ShutdownDrain Duration `yaml:"shutdown_drain"`
	BuiltinRepos  bool     `yaml:"builtin_repos"`
	// TrustedProxies has no omitempty: an explicit empty list is the
	// default and must be written, so that a reload of Show's own output
	// keeps trusting nobody whatever a later version defaults to.
	TrustedProxies []string `yaml:"trusted_proxies"`
	Log            Log      `yaml:"log"`
	Egress         Egress   `yaml:"egress"`
	Cleanup        Cleanup  `yaml:"cleanup"`
	// OCI is written even when its default is empty, so that a reload of
	// Show's own output never falls back to the built-in docker repo.
	OCI OCI `yaml:"oci"`
	// AdminUI is written even when the UI is off, for the same reason: the
	// idle limit a reload gets must be this one, not a later default. Its
	// password is an unexported field, which YAML never sees; only the name
	// of the file or of the variable is written (step-3 spec §4).
	AdminUI AdminUI    `yaml:"admin_ui"`
	Repos   *yaml.Node `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full and builtin_repos is false, so loading it gives this same
// configuration whatever the built-in defaults of a later version. Secrets
// are never written: Auth and AdminUI keep them in unexported fields, and the
// proxy URL cannot hold credentials.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		if r.Format == FormatOCI {
			if err := showOCIUpstreams(&value, r.Upstreams); err != nil {
				return err
			}
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain, BuiltinRepos: false,
		TrustedProxies: c.TrustedProxies,
		Log:            c.Log, Egress: c.Egress, Cleanup: c.Cleanup, OCI: c.OCI, AdminUI: c.AdminUI, Repos: repos,
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Close()
}

// showOCIUpstreams writes library_prefix and blob_hosts on every upstream of
// an oci repo, false and empty included. The Upstream fields omit them when
// empty, so that pypi and raw upstreams do not carry keys of another format;
// an oci upstream must carry them, because an explicit false or [] overrides
// its preset, and a reload of Show's output would otherwise give the preset's
// values back (OCI spec §5.2).
func showOCIUpstreams(repo *yaml.Node, ups []*Upstream) error {
	list := mapGet(repo, "upstreams")
	if list == nil || len(list.Content) != len(ups) {
		return errors.New("config: show: the upstreams of an oci repo did not encode as a list")
	}
	for i, up := range ups {
		node := list.Content[i]
		// Removed and written again, so that every oci upstream shows the
		// two keys in the same order whether or not they were empty.
		mapDelete(node, "library_prefix")
		mapDelete(node, "blob_hosts")
		var prefix yaml.Node
		if err := prefix.Encode(up.LibraryPrefix); err != nil {
			return err
		}
		hosts := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		if len(up.BlobHosts) == 0 {
			hosts.Style = yaml.FlowStyle // "[]", as file_hosts shows it
		}
		for _, h := range up.BlobHosts {
			hosts.Content = append(hosts.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: h})
		}
		node.Content = append(node.Content, scalarKey("library_prefix"), &prefix, scalarKey("blob_hosts"), hosts)
	}
	return nil
}

func scalarKey(k string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k} }
```

Replace `internal/config/defaults.yaml`:

```yaml
# KissMirror built-in defaults. The user's file is merged over this one:
# maps merge key by key, scalars replace, lists replace whole.
listen: ":8080"
admin_listen: "127.0.0.1:8081"
dashboard: true
shutdown_drain: 10s
builtin_repos: true
# Networks whose X-Forwarded-For and X-Forwarded-Host are believed. Empty
# trusts nobody: the listener is anonymous, so a header from an untrusted
# peer must never decide what the log or a guide says.
trusted_proxies: []
log: { level: info, format: json, requests: all }
cleanup: { max_size: 0, unused_days: 90, min_free: 5%, at: "03:00" }
# The admin web UI (step-3 spec §4) exists only once a password is set with
# password_file or password_env; session_hours is the idle limit of a
# signed-in session.
admin_ui: { session_hours: 12 }

# Upstream presets: what the project tests against. A preset carries the URL
# and everything learned in testing. Names are frozen once released.
presets:
  pypi.org:
    format: pypi
    url: https://pypi.org/simple/
    file_hosts: [files.pythonhosted.org]
    ttl: 10m
  # Container registries (OCI spec §5.1). A preset's name is the registry's
  # name in image references, which is what the guides print. blob_hosts
  # lists where blob downloads are known to redirect; it is informational,
  # because blob redirects follow any HTTPS host (OCI spec §7.2).
  docker.io:
    format: oci
    url: https://registry-1.docker.io/
    # Docker Hub's official images are library/<name>: dockerd sends that,
    # and a client that names nginx alone must reach the same object.
    library_prefix: true
    blob_hosts: [production.cloudflare.docker.com]
  ghcr.io:
    format: oci
    url: https://ghcr.io/
    blob_hosts: [pkg-containers.githubusercontent.com]
  quay.io:
    format: oci
    url: https://quay.io/
    blob_hosts: []
  gcr.io:
    format: oci
    url: https://gcr.io/
    blob_hosts: [storage.googleapis.com]
  mcr.microsoft.com:
    format: oci
    url: https://mcr.microsoft.com/
    blob_hosts: []
  registry.k8s.io:
    format: oci
    url: https://registry.k8s.io/
    blob_hosts: []
  public.ecr.aws:
    format: oci
    url: https://public.ecr.aws/
    blob_hosts: []

# Built-in repos, enabled by default. Names are frozen once released, because
# they appear in client URLs.
repos:
  pypi:
    format: pypi
    upstreams:
      - preset: pypi.org
  docker:
    format: oci
    upstreams:
      - preset: docker.io
  ghcr:
    format: oci
    upstreams:
      - preset: ghcr.io
  quay:
    format: oci
    upstreams:
      - preset: quay.io
  gcr:
    format: oci
    upstreams:
      - preset: gcr.io
  mcr:
    format: oci
    upstreams:
      - preset: mcr.microsoft.com
  k8s:
    format: oci
    upstreams:
      - preset: registry.k8s.io
  ecr-public:
    format: oci
    upstreams:
      - preset: public.ecr.aws

# The oci repo that owns bare /v2/<name>, which is what dockerd's
# registry-mirrors sends (OCI spec §4.1, rule 2).
oci:
  default_repo: docker
```

Create `internal/config/adminui.go`:

```go
package config

import (
	"errors"
	"fmt"
)

// The bounds of admin_ui.session_hours (step-3 spec §4). One hour is the
// shortest idle limit that lets an operator read a page and come back to it;
// a week is the absolute limit of a session (spec §6), so an idle limit
// beyond it would never apply.
const (
	minSessionHours = 1
	maxSessionHours = 168
)

// resolveAdminUI checks the `admin_ui` block of the step-3 spec §4 and reads
// its password.
//
// The password is read exactly like an upstream's auth (readSecret): a file
// is read whole with its trailing newline stripped, a variable is taken as it
// is, and an unreadable file, an unset variable or an empty secret stops the
// start. Neither form leaves the UI off, which is the default; both forms at
// once are refused, because the operator would otherwise have to guess which
// one signs them in.
//
// session_hours is checked whether or not a password is set, so that a
// mistake in a block prepared ahead of its secret is found the day it is
// written, not the day the UI is turned on.
//
// No error carries the password: readSecret names the variable or the file
// and never the value.
func resolveAdminUI(raw rawAdminUI, getenv func(string) (string, bool)) (AdminUI, error) {
	a := AdminUI{PasswordEnv: raw.PasswordEnv, PasswordFile: raw.PasswordFile, SessionHours: raw.SessionHours}
	if a.SessionHours < minSessionHours || a.SessionHours > maxSessionHours {
		return AdminUI{}, fmt.Errorf("admin_ui.session_hours: %d is not between %d and %d (the idle limit of a session, in hours)",
			a.SessionHours, minSessionHours, maxSessionHours)
	}
	switch count(a.PasswordEnv, a.PasswordFile) {
	case 0:
		return a, nil
	case 2:
		return AdminUI{}, errors.New("admin_ui: set one of password_file or password_env, not both")
	}
	secret, err := readSecret(a.PasswordEnv, a.PasswordFile, getenv)
	if err != nil {
		return AdminUI{}, fmt.Errorf("admin_ui: %w", err)
	}
	a.SetPassword(secret)
	return a, nil
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/config_cmd_test.go internal/config internal/config/config.go internal/config/defaults.yaml internal/config/raw.go internal/config/resolve.go internal/config/show.go
git commit -m "feat(config): the admin_ui block: the password from a file or an environment variable, never printed, session_hours bounded, config show writes the source only"
```

---

### Task 2: The admin service under the API, and exact-key selections

Spec §7: one implementation of the admin operations for two fronts. `Operations` implements the seeded `admin.Service` (`Ready`, `Objects`, `Search`, `Blobs`, `Purge`, `Invalidate`, `Cleanup`) from today's dependencies; the API's handlers in `api.go` and `blobs.go` become wrappers that decode the request, call the service and encode the answer, with exactly today's status mapping (`ErrInvalid` answers 400 with the text after `admin: invalid request: `, `ErrIndexNotReady` 503, "this instance runs no cleanup" 503, anything else 500, and a purge that stops part-way returns its partial result beside the error as before). `ErrIndexNotReady` moves into `service.go`; `APIHandler(service, cfg, status)` is the new constructor and `Handler(deps)` stays as its shorthand, so `serve` compiles unchanged until Task 7. Walk rides on the requests as `Walk bool` with `json:"-"` (the wrapper sets it from `walk=1`; a request body cannot).

`Keys` on `PurgeRequest` and `InvalidateRequest` select exact keys, the UI's checkboxes: exact match only (a `*` in a key is never a wildcard), every upstream's copy unless `Upstream` is given, duplicates removed, an unknown key not an error, an empty key or `Keys` together with `Glob` or `All` refused with `ErrInvalid`. They are found with one `Index.List` over the longest common prefix of the keys followed by `*` and an exact filter (the same filter inside a walk), so that the admin `Index` interface is unchanged and objects of upstreams no longer configured are still found; the cost is one scan of the repo, as for any glob purge. The CLI and its client are untouched.

**Files:**
- Create: `internal/admin/service.go`
- Replace: `internal/admin/api.go`
- Replace: `internal/admin/blobs.go`
- Test: `internal/admin/service_test.go`

**Interfaces:**
- Consumes: Plan D's admin package, the seeded `admin.Service`, `admin.ErrInvalid`, `PurgeRequest.Keys`, `InvalidateRequest.Keys`, `ObjectsQuery`.
- Produces: `admin.Operations` (`NewService(Deps) *Operations`), `admin.ErrIndexNotReady` (moved), `admin.APIHandler(s Service, cfg *config.Config, status http.Handler) http.Handler`, `PurgeRequest.Walk` and `InvalidateRequest.Walk` (`json:"-"`); the `Keys` semantics above.

- [ ] **Step 1: Write the failing tests**

Create `internal/admin/service_test.go`:

```go
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

// service is the rig's service, built from the same Deps as its API: what
// the admin UI calls (step-3 spec §7).
func (g *rig) service() *Operations { return NewService(g.dep) }

// The service refuses what the API answers with 400, and says so with
// ErrInvalid, so that the UI can tell a mistake from a failure.
func TestServiceRefusesAnInvalidRequest(t *testing.T) {
	g := newRig(t)
	seed(g)
	s := g.service()
	for name, call := range map[string]func() error{
		"objects without a repo": func() error { _, err := s.Objects(ctx, ObjectsQuery{}); return err },
		"objects with a negative limit": func() error {
			_, err := s.Objects(ctx, ObjectsQuery{Repo: "tools", Limit: -1})
			return err
		},
		"search without text":  func() error { _, err := s.Search(ctx, "", 0, false); return err },
		"blobs after garbage":  func() error { _, err := s.Blobs(ctx, "not-hex", 0, false); return err },
		"purge without a repo": func() error { _, err := s.Purge(ctx, PurgeRequest{Glob: "*"}); return err },
		"purge without a glob": func() error { _, err := s.Purge(ctx, PurgeRequest{Repo: "tools"}); return err },
		"purge with keys and a glob": func() error {
			_, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"notes/readme.txt"}, Glob: "dist/*"})
			return err
		},
		"purge with keys and all": func() error {
			_, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"notes/readme.txt"}, All: true})
			return err
		},
		"purge with an empty key": func() error {
			_, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{""}})
			return err
		},
		"invalidate with keys and a glob": func() error {
			_, err := s.Invalidate(ctx, InvalidateRequest{Repo: "tools", Keys: []string{"notes/readme.txt"}, Glob: "dist/*"})
			return err
		},
		"invalidate an unconfigured repo": func() error {
			_, err := s.Invalidate(ctx, InvalidateRequest{Repo: "gone"})
			return err
		},
	} {
		if err := call(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	for _, id := range []store.ID{
		{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"},
		{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"},
	} {
		if !g.exists(id) {
			t.Errorf("a refused request deleted %s", id)
		}
	}
}

// Every method answers ErrIndexNotReady while the index is rebuilding, and
// the walk while the caller asks for one (ruling 2).
func TestServiceWhileTheIndexIsRebuilding(t *testing.T) {
	g := newRig(t, func(d *Deps) {
		d.Index = notReadyIndex{d.Index}
		d.Cleanup = func(context.Context, string) (any, error) { return struct{}{}, nil }
	})
	seed(g)
	s := g.service()
	if s.Ready() {
		t.Fatal("Ready while the index is rebuilding")
	}
	for name, call := range map[string]func(walk bool) (string, error){
		"objects": func(walk bool) (string, error) {
			res, err := s.Objects(ctx, ObjectsQuery{Repo: "tools", Walk: walk})
			return res.Source, err
		},
		"search": func(walk bool) (string, error) {
			res, err := s.Search(ctx, "readme", 0, walk)
			return res.Source, err
		},
		"blobs": func(walk bool) (string, error) {
			res, err := s.Blobs(ctx, "", 0, walk)
			return res.Source, err
		},
		"invalidate": func(walk bool) (string, error) {
			res, err := s.Invalidate(ctx, InvalidateRequest{Repo: "tools", Glob: "notes/*", Walk: walk})
			return res.Source, err
		},
		"purge": func(walk bool) (string, error) {
			res, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Glob: "notes/*", Walk: walk})
			return res.Source, err
		},
	} {
		if _, err := call(false); !errors.Is(err, ErrIndexNotReady) {
			t.Errorf("%s: %v, want ErrIndexNotReady", name, err)
		}
		if source, err := call(true); err != nil || source != "store" {
			t.Errorf("%s with a walk: source %q, %v", name, source, err)
		}
	}
	if _, err := s.Cleanup(ctx, "test"); !errors.Is(err, ErrIndexNotReady) {
		t.Errorf("cleanup: %v, want ErrIndexNotReady", err)
	}
}

// Keys select exact keys: every upstream's copy when no upstream is named,
// one upstream's when one is, and never a key a glob would have matched.
func TestPurgeKeys(t *testing.T) {
	g := newRig(t)
	seed(g)
	s := g.service()
	res, err := s.Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"dist/a-1.0.tgz", "notes/readme.txt", "absent", "dist/a-1.0.tgz"}})
	if err != nil {
		t.Fatal(err)
	}
	// dist/a-1.0.tgz from both upstreams (4 and 2 bytes) and the readme (1);
	// a key named twice is deleted once, and a key nobody holds is no error.
	if res.Deleted != 3 || res.Bytes != 7 || res.Source != "index" || !res.Configured {
		t.Fatalf("%+v", res)
	}
	for _, id := range []store.ID{
		{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"},
		{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"},
		{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"},
	} {
		if g.exists(id) || g.indexed(id) {
			t.Errorf("%s survived", id)
		}
	}
	if kept := (store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}); !g.exists(kept) || !g.indexed(kept) {
		t.Error("a purge by keys took a key it did not name")
	}
}

func TestPurgeKeysOfOneUpstream(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Purge(ctx, PurgeRequest{Repo: "tools", Upstream: "other", Keys: []string{"dist/a-1.0.tgz"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.Bytes != 2 {
		t.Fatalf("%+v", res)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}) {
		t.Error("the named upstream's copy survived")
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the purge crossed upstreams")
	}
}

// A key is a key, not a pattern: "dist/*" names an object called dist/*,
// which nobody holds, and not the three under dist/.
func TestPurgeKeysAreNotGlobs(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"dist/*", "*"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 0 {
		t.Fatalf("%+v", res)
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("a key was read as a glob")
	}
}

// Keys work on a repo that is no longer configured, through the store and
// the index, like a glob does (spec §11.2), and through a walk of the store.
func TestPurgeKeysOfAnUnconfiguredRepoAndByWalk(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Purge(ctx, PurgeRequest{Repo: "gone", Keys: []string{"files/pkg/pkg-1.0.whl"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.Configured {
		t.Fatalf("%+v", res)
	}

	g = newRig(t, func(d *Deps) { d.Index = notReadyIndex{d.Index} })
	seed(g)
	res, err = g.service().Purge(ctx, PurgeRequest{Repo: "tools", Keys: []string{"notes/readme.txt", "dist/*"}, Walk: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || res.Source != "store" {
		t.Fatalf("%+v", res)
	}
	if g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "notes/readme.txt"}) {
		t.Error("the walked purge by keys deleted nothing")
	}
	if !g.exists(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) {
		t.Error("the walk read a key as a glob")
	}
}

func TestInvalidateKeys(t *testing.T) {
	g := newRig(t)
	seed(g)
	res, err := g.service().Invalidate(ctx, InvalidateRequest{Repo: "tools", Keys: []string{"dist/a-1.0.tgz"}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Invalidated != 2 || res.Source != "index" {
		t.Fatalf("%+v", res)
	}
	checked := func(id store.ID) bool {
		t.Helper()
		m, err := g.st.Stat(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return !m.CheckedAt.IsZero()
	}
	if checked(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-1.0.tgz"}) ||
		checked(store.ID{Repo: "tools", Upstream: "other", Key: "dist/a-1.0.tgz"}) {
		t.Error("a named key was not invalidated")
	}
	if !checked(store.ID{Repo: "tools", Upstream: "up", Key: "dist/a-2.0.tgz"}) {
		t.Error("an invalidation by keys touched a key it did not name")
	}
}

// Keys arrive through the API's JSON like every other field; the CLI never
// sends them, but the API is the one door the service has on the socket.
func TestPurgeKeysThroughTheAPI(t *testing.T) {
	g := newRig(t)
	seed(g)
	var res PurgeResult
	g.decode(g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "keys": []string{"notes/readme.txt"}}), &res)
	if res.Deleted != 1 {
		t.Fatalf("%+v", res)
	}
	msg := g.errorOf(g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "keys": []string{"a"}, "all": true}), http.StatusBadRequest)
	if !strings.Contains(msg, "keys") || strings.HasPrefix(msg, "admin:") {
		t.Errorf("%q", msg)
	}
	// The walk is the query's, as for every POST; a body cannot ask for it.
	msg = g.errorOf(g.call(http.MethodPost, PathPurge, map[string]any{"repo": "tools", "glob": "*", "walk": true}), http.StatusBadRequest)
	if !strings.Contains(msg, "walk") {
		t.Errorf("%q", msg)
	}
}

// fakeService records what the API asked for and answers what the test set.
type fakeService struct {
	err error

	objects    ObjectsQuery
	search     []any
	blobs      []any
	purge      PurgeRequest
	purgeRes   PurgeResult
	invalidate InvalidateRequest
	reason     string
}

func (f *fakeService) Ready() bool { return true }

func (f *fakeService) Objects(_ context.Context, q ObjectsQuery) (ObjectsResult, error) {
	f.objects = q
	return ObjectsResult{Source: "index", Count: 1, Objects: []Object{{Repo: q.Repo, Key: "k"}}}, f.err
}

func (f *fakeService) Search(_ context.Context, text string, limit int, walk bool) (ObjectsResult, error) {
	f.search = []any{text, limit, walk}
	return ObjectsResult{Source: "store", Objects: []Object{}}, f.err
}

func (f *fakeService) Blobs(_ context.Context, after string, limit int, walk bool) (BlobsResult, error) {
	f.blobs = []any{after, limit, walk}
	return BlobsResult{Source: "index", Blobs: []Blob{}}, f.err
}

func (f *fakeService) Purge(_ context.Context, req PurgeRequest) (PurgeResult, error) {
	f.purge = req
	return f.purgeRes, f.err
}

func (f *fakeService) Invalidate(_ context.Context, req InvalidateRequest) (InvalidateResult, error) {
	f.invalidate = req
	return InvalidateResult{Source: "index", Invalidated: 3}, f.err
}

func (f *fakeService) Cleanup(_ context.Context, reason string) (CleanupResult, error) {
	f.reason = reason
	return CleanupResult{Cleanup: json.RawMessage(`{"objects":1}`)}, f.err
}

// callAPI performs one request against the API over a service.
func callAPI(t *testing.T, s Service, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := request(method, path, strings.NewReader(body))
	if method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	APIHandler(s, nil, nil).ServeHTTP(w, r)
	return w
}

// The handlers are wrappers: they turn the query and the body into the
// service's arguments, and its answer into the JSON the API documents.
func TestTheAPIPassesItsArgumentsToTheService(t *testing.T) {
	f := &fakeService{}
	w := callAPI(t, f, http.MethodGet, PathObjects+"?repo=tools&upstream=up&glob=dist/*&limit=5&walk=1", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"key":"k"`) {
		t.Fatalf("objects: %d %s", w.Code, w.Body.String())
	}
	if want := (ObjectsQuery{Repo: "tools", Upstream: "up", Glob: "dist/*", Limit: 5, Walk: true}); f.objects != want {
		t.Errorf("objects: %+v", f.objects)
	}
	callAPI(t, f, http.MethodGet, PathSearch+"?q=readme&limit=2", "")
	if !reflect.DeepEqual(f.search, []any{"readme", 2, false}) {
		t.Errorf("search: %v", f.search)
	}
	callAPI(t, f, http.MethodGet, PathBlobs+"?after=ab&limit=3&walk=yes", "")
	if !reflect.DeepEqual(f.blobs, []any{"ab", 3, true}) {
		t.Errorf("blobs: %v", f.blobs)
	}
	callAPI(t, f, http.MethodPost, PathPurge+"?walk=1", `{"repo":"tools","upstream":"up","keys":["a","b"]}`)
	if want := (PurgeRequest{Repo: "tools", Upstream: "up", Keys: []string{"a", "b"}, Walk: true}); !reflect.DeepEqual(f.purge, want) {
		t.Errorf("purge: %+v", f.purge)
	}
	w = callAPI(t, f, http.MethodPost, PathInvalidate, `{"repo":"tools","glob":"dist/*"}`)
	if want := (InvalidateRequest{Repo: "tools", Glob: "dist/*"}); !reflect.DeepEqual(f.invalidate, want) || !strings.Contains(w.Body.String(), `"invalidated":3`) {
		t.Errorf("invalidate: %+v, %s", f.invalidate, w.Body.String())
	}
	w = callAPI(t, f, http.MethodPost, PathCleanup, "")
	if f.reason != "admin" || !strings.Contains(w.Body.String(), `"cleanup":{"objects":1}`) {
		t.Errorf("cleanup: reason %q, %s", f.reason, w.Body.String())
	}
}

// The status of an answer comes from the service's error, exactly as the API
// answered before the service existed: ErrInvalid is 400 with the sentence
// after its prefix, ErrIndexNotReady 503, anything else 500, and a purge that
// stopped half way carries what it had deleted.
func TestTheAPIMapsTheServicesErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
		msg  string
	}{
		{"invalid", fmt.Errorf("%w: glob is not a glob", ErrInvalid), http.StatusBadRequest, "glob is not a glob"},
		{"not ready", ErrIndexNotReady, http.StatusServiceUnavailable, ErrIndexNotReady.Error()},
		{"not ready, wrapped", fmt.Errorf("cleanup: %w", ErrIndexNotReady), http.StatusServiceUnavailable, "cleanup: " + ErrIndexNotReady.Error()},
		{"failure", errors.New("admin: the disk is on fire"), http.StatusInternalServerError, "admin: the disk is on fire"},
	}
	calls := map[string][2]string{
		"objects":    {http.MethodGet, PathObjects + "?repo=tools"},
		"search":     {http.MethodGet, PathSearch + "?q=a"},
		"blobs":      {http.MethodGet, PathBlobs},
		"purge":      {http.MethodPost, PathPurge},
		"invalidate": {http.MethodPost, PathInvalidate},
		"cleanup":    {http.MethodPost, PathCleanup},
	}
	for _, c := range cases {
		for name, call := range calls {
			body := ""
			if call[0] == http.MethodPost && name != "cleanup" {
				body = `{"repo":"tools","all":true}`
				if name == "invalidate" {
					body = `{"repo":"tools"}`
				}
			}
			w := callAPI(t, &fakeService{err: c.err}, call[0], call[1], body)
			var doc errorDoc
			if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
				t.Fatalf("%s, %s: %v", c.name, name, err)
			}
			if w.Code != c.code || doc.Error != c.msg {
				t.Errorf("%s, %s: %d %q, want %d %q", c.name, name, w.Code, doc.Error, c.code, c.msg)
			}
		}
	}

	f := &fakeService{err: errors.New("admin: purge tools/up/b: stuck"), purgeRes: PurgeResult{Source: "index", Deleted: 2, Bytes: 6}}
	w := callAPI(t, f, http.MethodPost, PathPurge, `{"repo":"tools","all":true}`)
	var doc errorDoc
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError || doc.Deleted != 2 || doc.Bytes != 6 || doc.Error != "admin: purge tools/up/b: stuck" {
		t.Fatalf("%d %+v", w.Code, doc)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/admin/`
Expected: `service_test.go` does not build: `NewService`, `Operations` and `APIHandler` are undefined.

- [ ] **Step 3: Write the implementation**

Create `internal/admin/service.go`:

```go
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/glob"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Service is the one implementation of the admin operations that both the
// loopback API and the admin web UI call (step-3 spec §7), so that a purge
// from a browser and a purge from the CLI are one code path. The API's
// handlers are wrappers over it; the UI calls it directly.
//
// Every method answers ErrIndexNotReady while the index is rebuilding unless
// the query asks for a walk of the store, and wraps ErrInvalid for a request
// the API would answer 400. Results are the API's own documents.
type Service interface {
	// Ready reports whether the index describes the store.
	Ready() bool
	Objects(ctx context.Context, q ObjectsQuery) (ObjectsResult, error)
	Search(ctx context.Context, text string, limit int, walk bool) (ObjectsResult, error)
	Blobs(ctx context.Context, afterHex string, limit int, walk bool) (BlobsResult, error)
	Purge(ctx context.Context, req PurgeRequest) (PurgeResult, error)
	Invalidate(ctx context.Context, req InvalidateRequest) (InvalidateResult, error)
	Cleanup(ctx context.Context, reason string) (CleanupResult, error)
}

// ErrInvalid is wrapped by every error the API answers with 400: a missing
// repo, a bad glob, a limit out of range, Keys together with Glob or All.
var ErrInvalid = errors.New("admin: invalid request")

// ErrIndexNotReady is the 503 of ruling 2. It is exported because the pieces
// this package calls out to have their own "not ready" error (the workers'
// cleanup does), and the wiring maps theirs onto this one, so that every
// endpoint answers the same status and the same sentence.
//
// Its text carries no "admin: " prefix, alone among this package's errors, on
// purpose: it is not a message about a failure inside this package but the
// body an operator reads out of `kissmirror admin`, and the client prefixes
// it once when it turns the answer back into an error.
var ErrIndexNotReady = errors.New("the index is being rebuilt, so it does not describe the store yet; retry, or pass walk=1 to walk the store instead")

// ErrUnavailable is wrapped by the error of an operation this instance has no
// piece for: a cleanup with no cleanup worker. The API answers it 503, like
// the index that is not ready, because it is a state of the instance and not
// a mistake of the caller. It is exported so that the admin UI answers it
// with the same status (step-3 spec §7: one service, two fronts).
var ErrUnavailable = errors.New("admin: unavailable")

// invalid is an ErrInvalid with the sentence the API sends after its prefix.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Operations is the Service of a running instance: its own store, index,
// engine and cleanup worker, as Deps gives them. It holds nothing between
// two calls, so one value serves the API and the UI at once, and a purge from
// either takes the same locks through the same engine.
type Operations struct {
	d Deps
}

var _ Service = (*Operations)(nil)

// NewService builds the service from the instance's pieces. Deps.Status is
// not read: the status document is the dashboard's handler, which the API
// mounts as it is (spec §11.2) and the UI renders from the dashboard itself.
// Any piece may be nil, as for Handler: an operation that needs it fails with
// the sentence the API has always answered.
func NewService(d Deps) *Operations {
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	return &Operations{d: d}
}

// Ready reports whether the index describes the store (ruling 2).
func (o *Operations) Ready() bool { return o.d.Index != nil && o.d.Index.Ready() }

// Objects lists the cached objects of one repo, from the index or, when the
// query asks for it, from a walk of the store.
func (o *Operations) Objects(ctx context.Context, q ObjectsQuery) (ObjectsResult, error) {
	if q.Repo == "" {
		return ObjectsResult{}, invalid("repo is required")
	}
	if err := checkLimit(q.Limit); err != nil {
		return ObjectsResult{}, err
	}
	rows, source, err := o.rows(ctx, q.Walk, selection{repo: q.Repo, upstream: q.Upstream, glob: q.Glob}, q.Limit)
	if err != nil {
		return ObjectsResult{}, err
	}
	return objectsResult(source, rows), nil
}

// Search finds the objects whose key or package name contains text, whatever
// the case.
func (o *Operations) Search(ctx context.Context, text string, limit int, walk bool) (ObjectsResult, error) {
	if text == "" {
		return ObjectsResult{}, invalid("q is required")
	}
	if err := checkLimit(limit); err != nil {
		return ObjectsResult{}, err
	}
	if walk {
		// The substring test runs inside the walk, so that limit stops it: a
		// filter applied afterwards would read the whole store however few
		// rows the caller asked for.
		needle := strings.ToLower(text)
		rows, err := o.walk(ctx, func(m *store.Meta) bool { return matches(m, needle) }, limit)
		if err != nil {
			return ObjectsResult{}, err
		}
		return objectsResult("store", rows), nil
	}
	if !o.Ready() {
		return ObjectsResult{}, ErrIndexNotReady
	}
	rows, err := o.d.Index.Search(text, limit)
	if err != nil {
		return ObjectsResult{}, err
	}
	return objectsResult("index", rows), nil
}

// Purge deletes objects, their sidecars and their rows. A repo that is no
// longer configured has no engine, since nothing serves it, so its objects
// are deleted through the store and the index directly (spec §11.2).
//
// A purge that stops half way returns what it had already deleted beside the
// error. Purging is idempotent (the store forgives a delete of what is not
// there), so the operator can simply run it again; they still have to be told
// how much is already gone rather than only that one object could not go.
func (o *Operations) Purge(ctx context.Context, req PurgeRequest) (PurgeResult, error) {
	switch {
	case req.Repo == "":
		return PurgeResult{}, invalid("repo is required")
	case len(req.Keys) > 0 && (req.Glob != "" || req.All):
		return PurgeResult{}, invalid("give keys, a glob or all, only one of them")
	case req.All && req.Glob != "":
		return PurgeResult{}, invalid("give a glob or all, not both")
	case !req.All && req.Glob == "" && len(req.Keys) == 0:
		return PurgeResult{}, invalid("give a glob, or all to purge the whole repo")
	}
	keys, err := keySet(req.Keys)
	if err != nil {
		return PurgeResult{}, err
	}
	sel := selection{repo: req.Repo, upstream: req.Upstream, glob: req.Glob, keys: keys}
	if req.All {
		sel.glob = ""
	}
	rows, source, err := o.rows(ctx, req.Walk, sel, 0)
	if err != nil {
		return PurgeResult{}, err
	}

	configured := o.d.Engine != nil && o.d.Engine.Repo(req.Repo) != nil
	result := PurgeResult{Source: source, Configured: configured}
	for _, row := range rows {
		// The admin listener closes first at a shutdown, and the store and the
		// index close behind it: a purge that kept deleting would remove files
		// after the data directory's lock was released and fail every row
		// delete. What is already gone is reported with the error.
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("admin: purge: %w", err)
		}
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := o.delete(ctx, id, configured); err != nil {
			o.d.Logger.Error("a purge could not delete an object", "object", id.String(), "err", err)
			return result, fmt.Errorf("admin: purge %s: %w", id, err)
		}
		result.Deleted++
		result.Bytes += row.Size
	}
	o.d.Logger.Info("purge", "repo", req.Repo, "glob", sel.glob, "all", req.All, "keys", len(keys),
		"upstream", req.Upstream, "deleted", result.Deleted, "bytes", result.Bytes, "source", source)
	return result, nil
}

// delete removes one object. Through the engine when the repo is configured,
// so that the deletion takes the object's lock and never races a commit; and
// through the store and the index for a repo nothing serves any more, where
// there is no lock to take because there is no traffic.
func (o *Operations) delete(ctx context.Context, id store.ID, configured bool) error {
	if configured {
		return o.d.Engine.Delete(ctx, id)
	}
	if o.d.Store == nil {
		return errors.New("admin: this instance has no store")
	}
	if err := o.d.Store.Delete(ctx, id); err != nil {
		return err
	}
	if o.d.Index != nil {
		// A row that outlives its object is what reconcile removes anyway;
		// failing the purge over it would leave the operator unsure whether
		// the bytes went.
		if err := o.d.Index.Delete(id.Repo, id.Upstream, id.Key); err != nil {
			o.d.Logger.Warn("the object was deleted but its index row was not", "object", id.String(), "err", err)
		}
	}
	return nil
}

// Invalidate zeroes checked_at in the matching sidecars, so that the next
// request revalidates; the copy is kept for outages (spec §11.2). An empty
// glob with no keys is every object of the repo: invalidating keeps the
// bytes, so there is nothing to lose by asking for too much.
func (o *Operations) Invalidate(ctx context.Context, req InvalidateRequest) (InvalidateResult, error) {
	switch {
	case req.Repo == "":
		return InvalidateResult{}, invalid("repo is required")
	case len(req.Keys) > 0 && req.Glob != "":
		return InvalidateResult{}, invalid("give keys or a glob, not both")
	}
	keys, err := keySet(req.Keys)
	if err != nil {
		return InvalidateResult{}, err
	}
	if o.d.Engine == nil || o.d.Engine.Repo(req.Repo) == nil {
		// Only the engine can invalidate, and it only knows configured repos.
		// A repo nobody serves has nothing to revalidate against: purge it.
		return InvalidateResult{}, invalid("repo %q is not configured; there is nothing to revalidate against (purge it instead)", req.Repo)
	}
	sel := selection{repo: req.Repo, upstream: req.Upstream, glob: req.Glob, keys: keys}
	rows, source, err := o.rows(ctx, req.Walk, sel, 0)
	if err != nil {
		return InvalidateResult{}, err
	}
	result := InvalidateResult{Source: source}
	for _, row := range rows {
		// As in Purge: the socket closes before the index and the store do.
		// Nothing is lost by stopping, since an object that was not
		// invalidated is simply not revalidated yet, so the API sends no
		// partial count; the result returned beside the error is the count so
		// far.
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("admin: invalidate: %w", err)
		}
		id := store.ID{Repo: row.Repo, Upstream: row.Upstream, Key: row.Key}
		if err := o.d.Engine.Invalidate(ctx, id); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				// The object went between the listing and the rewrite: the
				// next request fetches it, which is what was asked for.
				continue
			}
			return result, fmt.Errorf("admin: invalidate %s: %w", id, err)
		}
		result.Invalidated++
	}
	o.d.Logger.Info("invalidate", "repo", req.Repo, "glob", req.Glob, "keys", len(keys), "upstream", req.Upstream,
		"invalidated", result.Invalidated, "source", source)
	return result, nil
}

// Cleanup runs one pass now and reports what it deleted. reason is what the
// workers record for the pass: the API passes "admin".
//
// The index is asked first, and with the same sentence as everywhere else: a
// pass run against an index that does not describe the store would evict by
// what it happens to hold, and the operator must see the 503 that says "retry"
// rather than a 500 that says nothing. The wiring maps the workers' own
// sentinel onto ErrIndexNotReady too, for the pass that becomes unready
// between this check and the call.
func (o *Operations) Cleanup(ctx context.Context, reason string) (CleanupResult, error) {
	if o.d.Cleanup == nil {
		return CleanupResult{}, fmt.Errorf("%w: this instance runs no cleanup", ErrUnavailable)
	}
	if !o.Ready() {
		return CleanupResult{}, ErrIndexNotReady
	}
	report, err := o.d.Cleanup(ctx, reason)
	if err != nil {
		return CleanupResult{}, err
	}
	b, err := json.Marshal(report)
	if err != nil {
		return CleanupResult{}, fmt.Errorf("admin: the cleanup report could not be rendered: %w", err)
	}
	return CleanupResult{Cleanup: b}, nil
}

// checkLimit refuses a negative limit; 0 means no limit, as in the API.
func checkLimit(n int) error {
	if n < 0 {
		return invalid("limit %d is not a number of rows (0 means no limit)", n)
	}
	return nil
}

// selection is what a listing, a purge or an invalidation is about: a repo,
// an upstream (empty for every one), a glob (empty for every key) and, for
// the UI's checkboxes, a set of exact keys (nil for none).
type selection struct {
	repo, upstream, glob string
	keys                 map[string]bool
}

// keySet turns Keys into the set a selection holds, nil when there are none.
// An empty key is refused: it names no object, and a set that silently held
// one would purge less than the operator ticked without a word.
func keySet(keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k == "" {
			return nil, invalid("keys: an empty key names no object")
		}
		set[k] = true
	}
	return set, nil
}

// holds is the walk's form of what Index.List selects in SQL, plus the exact
// keys.
func (s selection) holds(m *store.Meta) bool {
	switch {
	case s.repo != "" && m.Repo != s.repo,
		s.upstream != "" && m.Upstream != s.upstream,
		s.glob != "" && !glob.Match(s.glob, m.Key),
		s.keys != nil && !s.keys[m.Key]:
		return false
	}
	return true
}

// rows enumerates the objects a request is about: from the index, or from a
// walk of the store when the index cannot be believed and the caller accepted
// the cost.
//
// Exact keys are looked for among the rows of a glob that covers them all and
// then tested one by one: a key is never read as a pattern (the one wildcard,
// '*', may be part of a key), and with no upstream given every upstream's
// copy is found, which a lookup by (repo, upstream, key) could only do for
// the upstreams the configuration still names.
func (o *Operations) rows(ctx context.Context, walk bool, sel selection, limit int) ([]index.Row, string, error) {
	if walk {
		rows, err := o.walk(ctx, sel.holds, limit)
		return rows, "store", err
	}
	if !o.Ready() {
		return nil, "", ErrIndexNotReady
	}
	if sel.keys == nil {
		rows, err := o.d.Index.List(sel.repo, sel.upstream, sel.glob, limit)
		return rows, "index", err
	}
	rows, err := o.d.Index.List(sel.repo, sel.upstream, keysPattern(sel.keys), 0)
	if err != nil {
		return nil, "", err
	}
	rows = slices.DeleteFunc(rows, func(r index.Row) bool { return !sel.keys[r.Key] })
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, "index", nil
}

// keysPattern is a glob that matches every key of the set: their longest
// common prefix followed by '*'. Index.List reads the repo's rows whatever
// the pattern and keeps the ones that match, so the pattern bounds what a
// purge by keys holds in memory rather than what it reads: three keys ticked
// in a listing of dist/ keep the rows under dist/, not the whole repo. The
// prefix stops before a '*', so that the pattern never matches less than the
// keys; the exact test comes after.
func keysPattern(keys map[string]bool) string {
	prefix, first := "", true
	for k := range keys {
		if first {
			prefix, first = k, false
			continue
		}
		n := 0
		for n < len(prefix) && n < len(k) && prefix[n] == k[n] {
			n++
		}
		prefix = prefix[:n]
	}
	if i := strings.IndexByte(prefix, '*'); i >= 0 {
		prefix = prefix[:i]
	}
	return prefix + "*"
}

// walk enumerates the store itself: every complete, described object that
// keep accepts, which is the truth the index is a cache of (spec §2). The
// test is applied inside the callback and the walk stops at limit, so that a
// caller's limit bounds the work and the memory and not only the answer.
func (o *Operations) walk(ctx context.Context, keep func(*store.Meta) bool, limit int) ([]index.Row, error) {
	if o.d.Store == nil {
		return nil, errors.New("admin: this instance has no store")
	}
	var out []index.Row
	err := o.d.Store.Walk(ctx, func(m *store.Meta) error {
		if !keep(m) {
			return nil
		}
		out = append(out, index.RowFromMeta(m, time.Time{}))
		if limit > 0 && len(out) >= limit {
			return errEnough
		}
		return nil
	})
	if err != nil && !errors.Is(err, errEnough) {
		return nil, err
	}
	return out, nil
}

// errEnough stops a walk that has found what it was asked for.
var errEnough = errors.New("admin: enough")

// matches is the walk's substring search: what Index.Search does in SQL. The
// needle is already lower case.
func matches(m *store.Meta, needle string) bool {
	return strings.Contains(strings.ToLower(m.Key), needle) ||
		strings.Contains(strings.ToLower(m.Name), needle)
}

func objectsResult(source string, rows []index.Row) ObjectsResult {
	res := ObjectsResult{Source: source, Count: len(rows), Objects: make([]Object, 0, len(rows))}
	for _, r := range rows {
		o := Object{
			Repo: r.Repo, Upstream: r.Upstream, Key: r.Key, Kind: r.Kind, Name: r.Name,
			Size: r.Size, SHA256: r.SHA256, FetchedAt: r.FetchedAt.UTC(), Hits: r.Hits,
		}
		if !r.LastAccess.IsZero() {
			at := r.LastAccess.UTC()
			o.LastAccess = &at
		}
		res.Objects = append(res.Objects, o)
	}
	return res
}
```

Replace `internal/admin/api.go`:

```go
// Package admin is the administrative surface of spec §11.2: the service that
// lists, purges, invalidates and cleans up, the JSON API on the loopback
// listener that wraps it, and the client `kissmirror admin` speaks to that
// API with.
//
// # One service, two fronts
//
// The operations live in the Service (service.go), and the API's handlers
// only turn a request into its arguments and its answer into JSON. The admin
// web UI of step 3 calls the same Service, so that a purge from a browser and
// a purge from the CLI are one code path with one set of tests (step-3 spec
// §7).
//
// # Why there is no authentication
//
// The API has none, which is exactly why its listener binds to loopback
// (spec §11.1): reaching it is the credential. Binding it elsewhere is warned
// about at start, by whoever starts the listener; this package answers
// whoever reaches it. The web UI has a password of its own, and lives on the
// main listener (step-3 spec §2).
//
// # Why the index may refuse
//
// Purging and invalidating enumerate objects, and the index is the only cheap
// enumeration. While it is being rebuilt it does not describe the store, so a
// purge run against it would quietly delete a fraction of what was asked for
// and report success. Such a request is refused with 503 instead; ?walk=1
// asks for the honest, slow answer, a walk of the store itself, for an
// operator who cannot wait (ruling 2).
package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Index is the index as this package reads and writes it. index.Late
// satisfies it, and answers empty rather than failing while no index is open,
// which is why Ready is part of the interface: an empty answer and an answer
// about an empty store must not look the same.
type Index interface {
	Ready() bool
	List(repo, upstream, pattern string, limit int) ([]index.Row, error)
	Search(text string, limit int) ([]index.Row, error)
	Blobs(afterHex string, limit int) ([]index.BlobRow, error)
	Delete(repo, upstream, key string) error
}

// Engine is the cache engine as this package uses it: deletions and
// invalidations go through it, under the object's lock, so that they never
// race a commit (spec §11.2).
type Engine interface {
	Repo(name string) *config.Repo
	Delete(ctx context.Context, id store.ID) error
	Invalidate(ctx context.Context, id store.ID) error
}

// CleanupFunc runs one cleanup pass now and returns what it deleted. The
// report is whatever the workers' RunCleanup returns: this package only
// marshals it, so that the admin API does not have to be changed every time
// a figure is added to it.
type CleanupFunc func(ctx context.Context, reason string) (any, error)

// Deps are what the service and the API are built from. Everything may be
// nil: the operations that need a missing piece fail, and the API answers
// 503 where an operator reaching an instance that is still starting should
// see it.
type Deps struct {
	Config *config.Config
	Store  store.Store
	Index  Index
	Engine Engine
	// Status is the dashboard's /_status handler, mounted at /status so that
	// the two documents can never drift apart (spec §11.2). It is the API's
	// alone: the service does not read it.
	Status  http.Handler
	Cleanup CleanupFunc
	Logger  *slog.Logger
}

// Object is one cached object as the API reports it. LastAccess and Hits are
// absent when the answer came from a walk of the store: the sidecars do not
// carry them, the index does.
type Object struct {
	Repo       string     `json:"repo"`
	Upstream   string     `json:"upstream"`
	Key        string     `json:"key"`
	Kind       string     `json:"kind"`
	Name       string     `json:"name,omitempty"`
	Size       int64      `json:"size"`
	SHA256     string     `json:"sha256"`
	FetchedAt  time.Time  `json:"fetched_at"`
	LastAccess *time.Time `json:"last_access,omitempty"`
	Hits       int64      `json:"hits"`
}

// ObjectsResult is the answer of /objects and /search. Source is "index" or
// "store": a walk knows nothing about accesses, and a script must be able to
// tell the two apart without guessing.
type ObjectsResult struct {
	Source  string   `json:"source"`
	Count   int      `json:"count"`
	Objects []Object `json:"objects"`
}

// PurgeRequest is the body of POST /purge. Exactly one of Glob, All and Keys
// says what to delete: "everything" is spelled out, so that a missing pattern
// cannot empty a repo by accident.
type PurgeRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	All      bool   `json:"all,omitempty"`
	Upstream string `json:"upstream,omitempty"`
	// Keys selects exact keys instead of a glob (the admin UI's checkboxes,
	// step-3 spec §5); with Keys set, Glob and All must be empty. Without an
	// upstream, every upstream's copy of a key is selected.
	Keys []string `json:"keys,omitempty"`
	// Walk asks for a walk of the store in place of the index (ruling 2).
	// The API takes it from the query, as it always has, never from the
	// body: the field is the service's argument, not part of the document.
	Walk bool `json:"-"`
}

// PurgeResult is what a purge deleted.
type PurgeResult struct {
	Source  string `json:"source"`
	Deleted int    `json:"deleted"`
	Bytes   int64  `json:"bytes"`
	// Configured is false for a repo that is no longer in the configuration:
	// it was deleted through the store and the index directly, because there
	// is no engine for it (spec §11.2).
	Configured bool `json:"configured"`
}

// InvalidateRequest is the body of POST /invalidate. An empty glob with no
// keys is every object of the repo: invalidating keeps the bytes, so there is
// nothing to lose by asking for too much.
type InvalidateRequest struct {
	Repo     string `json:"repo"`
	Glob     string `json:"glob,omitempty"`
	Upstream string `json:"upstream,omitempty"`
	// Keys selects exact keys instead of a glob, as for a purge.
	Keys []string `json:"keys,omitempty"`
	// Walk is the query's walk=1, as for a purge.
	Walk bool `json:"-"`
}

// InvalidateResult is what a revalidation pass touched.
type InvalidateResult struct {
	Source      string `json:"source"`
	Invalidated int    `json:"invalidated"`
}

// CleanupResult wraps the workers' own report, so that the envelope of the
// answer stays this package's and the report stays theirs.
type CleanupResult struct {
	Cleanup json.RawMessage `json:"cleanup"`
}

// errorDoc is every failure of this API. The message is for a person reading
// `kissmirror admin`, so it says what to do next, and it never carries a
// secret or an upstream query string (spec §11.5).
//
// Deleted and Bytes are what a purge had already removed when it stopped
// (Operations.Purge says why the operator is told).
type errorDoc struct {
	Error   string `json:"error"`
	Deleted int    `json:"deleted,omitempty"`
	Bytes   int64  `json:"bytes,omitempty"`
}

// Paths of the endpoints: the six of spec §11.2 and the blobs listing of OCI
// spec §9. They are constants because the client and the tests name them too.
const (
	PathStatus     = "/status"
	PathObjects    = "/objects"
	PathSearch     = "/search"
	PathPurge      = "/purge"
	PathInvalidate = "/invalidate"
	PathCleanup    = "/cleanup"
	PathBlobs      = "/blobs"
)

// Handler is the whole admin API over a service built from d: what an
// instance that has no other front mounts, and what the tests build.
func Handler(d Deps) http.Handler { return APIHandler(NewService(d), d.Config, d.Status) }

// APIHandler is the whole admin API over a service built elsewhere: `serve`
// builds one service and hands it to the API and to the admin UI (step-3 spec
// §7). cfg names the listener for the Host check and status is the
// dashboard's /_status handler; either may be nil.
//
// Every answer is JSON, an unknown path and a wrong method included:
// `kissmirror admin` parses whatever comes back, and a plain-text 405 from
// the multiplexer would read as a broken connection. The methods are checked
// here rather than through the multiplexer's own method patterns for the same
// reason.
func APIHandler(s Service, cfg *config.Config, status http.Handler) http.Handler {
	a := api{svc: s, cfg: cfg}
	mux := http.NewServeMux()
	route := func(path, method string, h func(http.ResponseWriter, *http.Request)) {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != method && !(method == http.MethodGet && r.Method == http.MethodHead) {
				w.Header().Set("Allow", method)
				fail(w, http.StatusMethodNotAllowed, fmt.Sprintf("%s takes %s", path, method))
				return
			}
			if !a.fromATool(w, r) {
				return
			}
			if method == http.MethodPost && !jsonBody(w, r) {
				return
			}
			h(w, r)
		})
	}
	route(PathStatus, http.MethodGet, func(w http.ResponseWriter, r *http.Request) {
		if status == nil {
			fail(w, http.StatusServiceUnavailable, "this instance has no status document")
			return
		}
		status.ServeHTTP(w, r)
	})
	route(PathObjects, http.MethodGet, a.objects)
	route(PathSearch, http.MethodGet, a.search)
	route(PathPurge, http.MethodPost, a.purge)
	route(PathInvalidate, http.MethodPost, a.invalidate)
	route(PathCleanup, http.MethodPost, a.cleanup)
	route(PathBlobs, http.MethodGet, a.blobs)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, fmt.Sprintf("no admin endpoint %s %s", r.Method, r.URL.Path))
	})
	return mux
}

// api is the JSON front of the service.
type api struct {
	svc Service
	cfg *config.Config
}

// fromATool reports whether a request came from a program rather than from a
// page in the operator's browser, and answers the caller itself when it did
// not.
//
// Loopback is the credential against the network (spec §11.1); it is no
// credential at all against a web page the operator has open, which can send
// a request to 127.0.0.1 without ever reading the answer. It guards every
// request, the GETs included: /objects?walk=1 and /search?walk=1 change
// nothing, but they read every sidecar in the store, and a page that cannot
// read the answer does not have to in order to cost an instance that. Two
// cheap checks close the door:
//
//   - Origin and Sec-Fetch-Site say a page sent it. `curl` and the admin
//     client send neither; a browser sends both, and "same-origin"/"none" is
//     this listener itself, not somebody else's tab.
//   - Host must name this listener. A page at http://evil.example:8081/ whose
//     name has been re-resolved to 127.0.0.1 (DNS rebinding) is same-origin to
//     the browser: it sends "same-origin", no Origin, and application/json
//     needs no preflight there, so the two checks above all pass. Its Host
//     header still says evil.example, and `curl` and the client send
//     127.0.0.1 or localhost.
//
// The body's content type is checked separately, for POSTs only (jsonBody).
func (a api) fromATool(w http.ResponseWriter, r *http.Request) bool {
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "none", "same-origin":
	default:
		fail(w, http.StatusForbidden, fmt.Sprintf("a %s request may not use the admin API", site))
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		fail(w, http.StatusForbidden, "a request that carries an Origin may not use the admin API")
		return false
	}
	if !a.thisListener(r.Host) {
		fail(w, http.StatusForbidden,
			fmt.Sprintf("the admin API answers on loopback; %q is not one of its names", r.Host))
		return false
	}
	return true
}

// thisListener reports whether a Host header names this listener: a loopback
// address, "localhost", or the host `admin_listen` was configured with, since
// an operator who binds the listener to a name reaches it by that name.
func (a api) thisListener(host string) bool {
	name := hostOf(host)
	if name == "" {
		return false
	}
	if strings.EqualFold(name, "localhost") {
		return true
	}
	if ip := net.ParseIP(name); ip != nil {
		return ip.IsLoopback()
	}
	if a.cfg == nil {
		return false
	}
	configured := hostOf(a.cfg.AdminListen)
	return configured != "" && strings.EqualFold(name, configured)
}

// hostOf is the host part of an authority, without its port and without the
// brackets of an IPv6 literal.
func hostOf(authority string) string {
	if h, _, err := net.SplitHostPort(authority); err == nil {
		authority = h
	}
	return strings.Trim(authority, "[]")
}

// jsonBody reports whether a POST carries the one content type this API
// accepts. A form, a plain text body and a multipart body are the three types
// a page can send without a preflight; anything else forces an OPTIONS this
// multiplexer never answers with the headers a browser needs, so the POST is
// never sent at all.
func jsonBody(w http.ResponseWriter, r *http.Request) bool {
	ct := r.Header.Get("Content-Type")
	if mediaType, _, err := mime.ParseMediaType(ct); err != nil || mediaType != "application/json" {
		fail(w, http.StatusUnsupportedMediaType,
			fmt.Sprintf("this endpoint takes application/json, not %q", ct))
		return false
	}
	return true
}

// objects is GET /objects: Service.Objects.
func (a api) objects(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.svc.Objects(r.Context(), ObjectsQuery{
		Repo: q.Get("repo"), Upstream: q.Get("upstream"), Glob: q.Get("glob"), Limit: limit, Walk: walkAsked(r),
	})
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// search is GET /search: Service.Search, a substring of a key or a package
// name.
func (a api) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.svc.Search(r.Context(), q.Get("q"), limit, walkAsked(r))
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// purge is POST /purge: Service.Purge. A purge that stopped half way answers
// with what it had already deleted.
func (a api) purge(w http.ResponseWriter, r *http.Request) {
	var req PurgeRequest
	if !decode(w, r, &req) {
		return
	}
	req.Walk = walkAsked(r)
	res, err := a.svc.Purge(r.Context(), req)
	if err != nil {
		failPurge(w, res, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// invalidate is POST /invalidate: Service.Invalidate.
func (a api) invalidate(w http.ResponseWriter, r *http.Request) {
	var req InvalidateRequest
	if !decode(w, r, &req) {
		return
	}
	req.Walk = walkAsked(r)
	res, err := a.svc.Invalidate(r.Context(), req)
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// cleanup is POST /cleanup: Service.Cleanup, recorded as the admin's.
func (a api) cleanup(w http.ResponseWriter, r *http.Request) {
	res, err := a.svc.Cleanup(r.Context(), "admin")
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// walkAsked reports whether the caller accepted a walk of the store in place
// of the index.
func walkAsked(r *http.Request) bool {
	switch r.URL.Query().Get("walk") {
	case "1", "true", "yes":
		return true
	}
	return false
}

func limitOf(s string) (int, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("limit %q is not a number of rows (0 means no limit)", s)
	}
	return n, nil
}

// decode reads a JSON body. A body that is not JSON is the caller's mistake,
// and unknown fields are refused: a purge whose "glob" was spelled "pattern"
// must fail, not delete a whole repo.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, http.StatusBadRequest, "the request body is not the expected JSON: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		// Nothing honest is left to send; the client sees a 500 with a body
		// it can still parse.
		b, status = []byte(`{"error":"the answer could not be rendered"}`), http.StatusInternalServerError
	}
	b = append(b, '\n')
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(b)
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorDoc{Error: msg})
}

// failErr answers a service error with the status and the sentence of
// answerOf.
func failErr(w http.ResponseWriter, err error) {
	status, msg := answerOf(err)
	writeJSON(w, status, errorDoc{Error: msg})
}

// failPurge is failErr with what the purge had already deleted, so that an
// operator whose purge stopped half way knows how much is gone.
func failPurge(w http.ResponseWriter, res PurgeResult, err error) {
	status, msg := answerOf(err)
	writeJSON(w, status, errorDoc{Error: msg, Deleted: res.Deleted, Bytes: res.Bytes})
}

// answerOf maps a service error onto the status and the message the API has
// always answered with. A mistake in the request is 400 with the sentence
// alone, since the client adds "admin: " once of its own; "the index is not
// ready" and a piece the instance lacks are 503, the conditions a caller can
// do something about (retry, or walk); anything else is 500 with the whole
// error.
func answerOf(err error) (int, string) {
	switch {
	case errors.Is(err, ErrInvalid):
		return http.StatusBadRequest, strings.TrimPrefix(err.Error(), ErrInvalid.Error()+": ")
	case errors.Is(err, ErrUnavailable):
		return http.StatusServiceUnavailable, strings.TrimPrefix(err.Error(), ErrUnavailable.Error()+": ")
	case errors.Is(err, ErrIndexNotReady):
		return http.StatusServiceUnavailable, err.Error()
	}
	return http.StatusInternalServerError, err.Error()
}
```

Replace `internal/admin/blobs.go`:

```go
package admin

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// Blob is one blob of the shared tree as the API reports it (OCI spec §9):
// what `admin blobs` prints for the operator who asks what dedup bought.
// LastAccess is absent when the answer came from a walk of the store, for the
// same reason as an Object's.
type Blob struct {
	Hex        string     `json:"hex"`
	Size       int64      `json:"size"`
	References int64      `json:"references"`
	LastAccess *time.Time `json:"last_access,omitempty"`
}

// BlobsResult is the answer of /blobs. It pages by digest: the caller passes
// the last Hex it received as after, and a page shorter than its limit is the
// last one.
type BlobsResult struct {
	Source string `json:"source"`
	Count  int    `json:"count"`
	Blobs  []Blob `json:"blobs"`
}

// afterRE is a paging cursor: a digest, or the start of one. Anything else
// is a mistake the caller should hear about rather than a query that
// silently starts somewhere.
var afterRE = regexp.MustCompile(`^[0-9a-f]{0,64}$`)

// Blobs lists the blobs of the shared tree with their reference counts, one
// page at a time by digest, from the index, or from a walk of the store's
// sidecars when the index cannot be believed and the caller accepted the cost
// (ruling 2).
func (o *Operations) Blobs(ctx context.Context, after string, limit int, walk bool) (BlobsResult, error) {
	if !afterRE.MatchString(after) {
		return BlobsResult{}, invalid("after %.80q is not a sha256 digest in lower-case hexadecimal", after)
	}
	if err := checkLimit(limit); err != nil {
		return BlobsResult{}, err
	}
	if walk {
		rows, err := o.walkBlobs(ctx, after, limit)
		if err != nil {
			return BlobsResult{}, err
		}
		return blobsResult("store", rows), nil
	}
	if !o.Ready() {
		return BlobsResult{}, ErrIndexNotReady
	}
	rows, err := o.d.Index.Blobs(after, limit)
	if err != nil {
		return BlobsResult{}, err
	}
	return blobsResult("index", rows), nil
}

// blobs is GET /blobs: Service.Blobs.
func (a api) blobs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := limitOf(q.Get("limit"))
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := a.svc.Blobs(r.Context(), q.Get("after"), limit, walkAsked(r))
	if err != nil {
		failErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// walkBlobs counts the references of every blob by walking the sidecars,
// which is the truth the index's figures are a cache of. Unlike the other
// walks it cannot stop at limit: a blob's count is only known once every
// sidecar has been read. What it holds is one entry per blob, not per file.
func (o *Operations) walkBlobs(ctx context.Context, after string, limit int) ([]index.BlobRow, error) {
	if o.d.Store == nil {
		return nil, errors.New("admin: this instance has no store")
	}
	byHex := map[string]*index.BlobRow{}
	err := o.d.Store.Walk(ctx, func(m *store.Meta) error {
		hex, ok := store.IsBlobKey(m.Key)
		if m.Kind != store.KindBlob || !ok || hex <= after {
			return nil
		}
		b := byHex[hex]
		if b == nil {
			b = &index.BlobRow{Hex: hex, Size: m.Size}
			byHex[hex] = b
		}
		b.References++
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]index.BlobRow, 0, len(byHex))
	for _, b := range byHex {
		out = append(out, *b)
	}
	slices.SortFunc(out, func(a, b index.BlobRow) int { return strings.Compare(a.Hex, b.Hex) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func blobsResult(source string, rows []index.BlobRow) BlobsResult {
	res := BlobsResult{Source: source, Count: len(rows), Blobs: make([]Blob, 0, len(rows))}
	for _, r := range rows {
		b := Blob{Hex: r.Hex, Size: r.Size, References: r.References}
		if !r.LastAccess.IsZero() {
			at := r.LastAccess.UTC()
			b.LastAccess = &at
		}
		res.Blobs = append(res.Blobs, b)
	}
	return res
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/admin/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/admin internal/admin/api.go internal/admin/blobs.go
git commit -m "feat(admin): one service under the API, the handlers thin wrappers with the same status mapping, exact-key selections for purge and invalidate, walk carried on the request"
```

---

### Task 3: The `/_admin` mount on the main listener

Spec §8: `Options.AdminUI`, when not nil, answers `/_admin` and `/_admin/...` in the router's reserved-path branch of the main listener, with the full path handed to the handler (the UI redirects the bare `/_admin` itself and answers 405 for other methods). A repo listener answers 404 for it, the admin socket never sees it, `/_administrator` does not reach it, and a nil handler is a 404 like any unknown reserved path. Request lines for `/_admin/...` carry no repo and no cache result, no query string and no body, and nothing about `/_admin` reaches `/_metrics` (requests that name no repo already produce no metric; the test pins it).

**Files:**
- Replace: `internal/server/server.go`
- Test: `internal/server/adminui_test.go`
- Test: `internal/server/harness_test.go`

**Interfaces:**
- Consumes: Plan D and E's server (the router, the repo listeners, the admin socket), the seeded `server.Options.AdminUI`.
- Produces: `routes.adminUI`; the mount behaviour above; `rigOptions.AdminUI` in the test harness.

- [ ] **Step 1: Write the failing tests**

Create `internal/server/adminui_test.go`:

```go
package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// uiStub stands for the admin UI: it answers with the method and the path it
// received, and remembers every path, so that a test can say where a request
// went and where it did not.
type uiStub struct {
	mu    sync.Mutex
	paths []string
}

func (u *uiStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.paths = append(u.paths, r.URL.Path)
	u.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "ui %s %s", r.Method, r.URL.Path)
}

func (u *uiStub) reached() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.paths...)
}

// /_admin and everything under /_admin/ go to the admin UI, whole: the UI
// sees the path the browser asked for and answers every method itself
// (step-3 spec §8). /_administrator is not under /_admin/.
func TestAdminUIIsMountedOnTheMainListener(t *testing.T) {
	ui := &uiStub{}
	g := newRig(t, func(o *rigOptions) { o.AdminUI = ui })
	for _, path := range []string{"/_admin", "/_admin/", "/_admin/login", "/_admin/objects?repo=tools"} {
		resp, body := g.get(path)
		want := "ui GET " + strings.SplitN(path, "?", 2)[0]
		if resp.StatusCode != http.StatusOK || body != want {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	resp, body, err := g.try(http.MethodPost, "/_admin/logout")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body != "ui POST /_admin/logout" {
		t.Errorf("POST /_admin/logout: %d %q", resp.StatusCode, body)
	}
	before := len(ui.reached())
	if resp, _ := g.get("/_administrator"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("/_administrator: %d, want 404", resp.StatusCode)
	}
	if len(ui.reached()) != before {
		t.Error("/_administrator reached the admin UI")
	}
	// The other reserved paths and the repos are where they were.
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("/_health: %d", resp.StatusCode)
	}
	if _, body := g.get("/stubs/x"); body != "stub\n" {
		t.Errorf("/stubs/x: %q", body)
	}
}

// Without an admin UI (no password configured) /_admin/ is a reserved path
// like any other: 404, exactly as in step 2 (step-3 spec §10, criterion 1).
func TestWithoutAnAdminUIItIs404(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/_admin", "/_admin/", "/_admin/login"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
}

// A repo's own listener serves /v2/ and nothing else (OCI spec §4.4); the
// admin UI is the main listener's alone (step-3 spec §8).
func TestAdminUIIsNotOnARepoListener(t *testing.T) {
	ui := &uiStub{}
	g := newRig(t, withRepoListener, func(o *rigOptions) { o.AdminUI = ui })
	for _, path := range []string{"/_admin", "/_admin/", "/_admin/login"} {
		if resp, _ := g.repoGet("docker", path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s on the repo listener: %d, want 404", path, resp.StatusCode)
		}
	}
	if paths := ui.reached(); len(paths) != 0 {
		t.Errorf("the repo listener reached the admin UI: %v", paths)
	}
}

// The admin socket carries the JSON API and nothing else: the UI has a
// password and the API has loopback, and neither front is reachable through
// the other's door (step-3 spec §2, §8).
func TestAdminUIIsNotOnTheAdminSocket(t *testing.T) {
	ui := &uiStub{}
	var api bool
	g := newRig(t, func(o *rigOptions) {
		o.AdminUI = ui
		o.Admin = adminStub(&api)
	})
	resp, err := g.client.Get("http://" + g.srv.AdminAddr() + "/_admin/login")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !api || strings.HasPrefix(string(body), "ui ") {
		t.Errorf("the admin socket answered %q", body)
	}
	if paths := ui.reached(); len(paths) != 0 {
		t.Errorf("the admin socket reached the admin UI: %v", paths)
	}
}

// The UI's requests are logged like every request that names no repo: one
// line, with neither repo nor result, without the query string, and nothing
// from the body, where the password travels (step-3 spec §6, §8). They are
// counted against no repo.
func TestAdminUIRequestsAreLoggedLikeTheOtherPages(t *testing.T) {
	ui := &uiStub{}
	g := newRig(t, func(o *rigOptions) { o.AdminUI = ui })
	g.get("/_admin/objects?repo=tools&glob=secret-looking")
	req, err := http.NewRequest(http.MethodPost, g.url("/_admin/login"), strings.NewReader("password=s3cret-admin"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var objects, login map[string]any
	eventually(t, "the two admin UI lines", func() bool {
		var ok1, ok2 bool
		objects, ok1 = g.logs.lineFor("/_admin/objects")
		login, ok2 = g.logs.lineFor("/_admin/login")
		return ok1 && ok2
	})
	for _, attrs := range []map[string]any{objects, login} {
		if attrs["status"] != int64(200) || attrs["client"] == nil {
			t.Errorf("%v", attrs)
		}
		for _, key := range []string{"repo", "result"} {
			if _, ok := attrs[key]; ok {
				t.Errorf("the line carries a %s: %v", key, attrs)
			}
		}
	}
	if login["method"] != http.MethodPost {
		t.Errorf("%v", login)
	}
	g.logs.mu.Lock()
	for _, r := range g.logs.records {
		if line := fmt.Sprint(r.Message, r); strings.Contains(line, "s3cret-admin") || strings.Contains(line, "secret-looking") {
			t.Errorf("a log record carries the body or the query: %s", line)
		}
	}
	g.logs.mu.Unlock()
	if _, body := g.get("/_metrics"); strings.Contains(body, "_admin") {
		t.Errorf("/_admin/ was counted in the metrics:\n%s", body)
	}
}
```

Replace `internal/server/harness_test.go`:

```go
package server

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var ctx = context.Background()

// nopIndex is the engine's index here: the server never reads it.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error         { return nil }
func (nopIndex) Delete(_, _, _ string) error    { return nil }
func (nopIndex) Names(string) ([]string, error) { return nil, nil }
func (nopIndex) Ready() bool                    { return true }

// stubFormat stands for a format the server does not need to know about: the
// tests of the front door (panics, a stalled client) drive it directly.
type stubFormat struct {
	h *atomic.Pointer[http.HandlerFunc]
}

func (f stubFormat) Name() string              { return "stub" }
func (f stubFormat) PackageName(string) string { return "" }
func (f stubFormat) Guides() []guides.Template { return nil }
func (f stubFormat) Handler(*config.Repo) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*f.h.Load())(w, r) })
}

// echoFormat stands for the oci format in the routing tests: it answers
// with the repo it was given and the path it received, which is what the
// router decides, and counts the request against its repo as a format does.
// A test that needs an oci answer to block sets the rig's ociStub.
type echoFormat struct {
	eng  *cache.Engine
	stub *atomic.Pointer[http.HandlerFunc]
}

func (echoFormat) Name() string              { return config.FormatOCI }
func (echoFormat) PackageName(string) string { return "" }
func (echoFormat) Guides() []guides.Template { return nil }
func (f echoFormat) Handler(repo *config.Repo) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := f.stub.Load(); h != nil {
			(*h)(w, r)
			return
		}
		start := time.Now()
		w.Header().Set("X-Test-Prefix", format.Prefix(r, "none"))
		n, _ := io.WriteString(w, "repo="+repo.Name+" path="+r.URL.Path+"\n")
		f.eng.Record(r, repo.Name, cache.Outcome{Result: cache.Hit, Status: http.StatusOK, Bytes: int64(n)}, time.Since(start))
	})
}

// logRecorder keeps the records a test asserts on.
type logRecorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *logRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *logRecorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *logRecorder) WithGroup(string) slog.Handler            { return h }

func (h *logRecorder) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}

// find returns the attributes of the last record with that message.
func (h *logRecorder) find(msg string) (map[string]any, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := len(h.records) - 1; i >= 0; i-- {
		if h.records[i].Message != msg {
			continue
		}
		attrs := map[string]any{}
		h.records[i].Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		return attrs, true
	}
	return nil, false
}

// all returns the attributes of every record with that message, oldest
// first: what a test asks for when several requests are logged and it wants
// one of them by an attribute rather than by its place in the list.
func (h *logRecorder) all(msg string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for i := range h.records {
		if h.records[i].Message != msg {
			continue
		}
		attrs := map[string]any{}
		h.records[i].Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		out = append(out, attrs)
	}
	return out
}

// rigOptions are what a test changes about the instance under it.
type rigOptions struct {
	WriteGrace time.Duration
	WriteRate  int64
	WriteChunk int64
	Health     func() bool
	TLS        bool
	// TrustedProxies defaults to loopback, because that is where the tests
	// connect from and most of them are about what a proxy in front says. A
	// test about an untrusted peer sets it to an address nothing uses.
	TrustedProxies []string
	// LogRequests is `log.requests`; empty means the default, every request.
	LogRequests string
	// Dashboard, Status and Admin are the handlers of §11.2 and §11.3. The
	// server mounts whatever it is given; what they answer is their packages'
	// business, so the rig passes stubs.
	Dashboard, Status, Admin http.Handler
	AdminListen              string
	// AdminUI is the admin web UI of the step-3 spec, a stub here like the
	// three above: where it is mounted is the server's business, what it
	// answers is its package's.
	AdminUI http.Handler
	// Configure changes the configuration before the server is built: the
	// oci tests add repos, aliases, listeners and the default repo there.
	Configure func(*config.Config)
	// RealOCI serves oci repos with the oci format itself rather than with
	// echoFormat, for the tests that go through the whole stack.
	RealOCI bool
}

// rig is a whole instance: a real engine over a real store, the raw format,
// the guides, and the server on a port the kernel chose.
type rig struct {
	t    *testing.T
	cfg  *config.Config
	eng  *cache.Engine
	st   *store.FS
	srv  *Server
	logs *logRecorder
	stub atomic.Pointer[http.HandlerFunc]
	// ociStub, when set, answers every request of echoFormat instead.
	ociStub atomic.Pointer[http.HandlerFunc]

	mu       sync.Mutex
	files    map[string]string
	hits     map[string]int
	outcomes []cache.Outcome

	client *http.Client
	served chan error
}

func newRig(t *testing.T, opts ...func(*rigOptions)) *rig {
	t.Helper()
	var o rigOptions
	for _, fn := range opts {
		fn(&o)
	}
	g := &rig{t: t, logs: &logRecorder{}, files: map[string]string{}, hits: map[string]int{}}
	def := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "stub\n") })
	g.stub.Store(&def)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.hits[r.URL.Path]++
		body, ok := g.files[r.URL.Path]
		g.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-test")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(up.Close)

	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	g.st = st
	g.cfg = &config.Config{
		Listen: "127.0.0.1:0",
		Repos: []*config.Repo{
			{Name: "stubs", Format: "stub"},
			{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{
				Name: "up", URL: up.URL + "/", TTL: config.TTL{D: time.Hour},
				NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 4,
			}}},
		},
	}
	if o.TrustedProxies == nil {
		o.TrustedProxies = []string{"127.0.0.1", "::1"}
	}
	if err := g.cfg.SetTrustedProxies(o.TrustedProxies); err != nil {
		t.Fatal(err)
	}
	g.cfg.Log.Requests = o.LogRequests
	if o.Configure != nil {
		o.Configure(g.cfg)
	}
	var caPEM []byte
	if o.TLS {
		var cert, key string
		cert, key, caPEM = selfSignedCert(t)
		g.cfg.TLS = config.TLS{Cert: cert, Key: key}
	}
	logger := slog.New(g.logs)
	reg := metrics.NewRegistry()
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: st, Index: nopIndex{}, Registry: reg,
		Tallies: metrics.NewTallies(), Events: metrics.NewEvents(),
		Logger: logger, OnRequest: g.record(RequestLog(logger, g.cfg.TrustsProxy, g.cfg.Log.Requests)),
	})
	if err != nil {
		t.Fatal(err)
	}
	rawFormat := raw.New(format.Deps{Engine: g.eng, Index: nopIndex{}, Logger: logger})
	guideReg := guides.New()
	for _, tmpl := range rawFormat.Guides() {
		guideReg.Add(rawFormat.Name(), tmpl)
	}
	if o.Admin != nil && o.AdminListen == "" {
		o.AdminListen = "127.0.0.1:0"
	}
	var ociFormat format.Format = echoFormat{eng: g.eng, stub: &g.ociStub}
	if o.RealOCI {
		ociFormat = oci.New(format.Deps{Engine: g.eng, Logger: logger})
	}
	g.srv, err = New(Options{
		Config: g.cfg, Engine: g.eng, Registry: reg, Logger: logger, Guides: guideReg,
		Formats: map[string]format.Format{
			config.FormatRaw: rawFormat, config.FormatOCI: ociFormat, "stub": stubFormat{h: &g.stub},
		},
		Health:      o.Health,
		Dashboard:   o.Dashboard,
		Status:      o.Status,
		Admin:       o.Admin,
		AdminListen: o.AdminListen,
		AdminUI:     o.AdminUI,
		WriteGrace:  o.WriteGrace, WriteRate: o.WriteRate, WriteChunk: o.WriteChunk,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.srv.Listen(); err != nil {
		t.Fatal(err)
	}
	g.served = make(chan error, 1)
	go func() { g.served <- g.srv.Serve(ctx) }()
	g.client = newClient(t, caPEM)
	t.Cleanup(func() {
		g.srv.Shutdown(ctx, 0, 5*time.Second)
		<-g.served
		g.eng.Close()
		st.Close()
	})
	return g
}

// serveFile makes the upstream answer path with body.
func (g *rig) serveFile(path, body string) {
	g.mu.Lock()
	g.files[path] = body
	g.mu.Unlock()
}

func (g *rig) setStub(h http.HandlerFunc) { g.stub.Store(&h) }

func (g *rig) setOCIStub(h http.HandlerFunc) { g.ociStub.Store(&h) }

func (g *rig) url(path string) string { return g.srv.URL() + path }

// get performs a GET on the instance and reads the whole body.
func (g *rig) get(path string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body, err := g.try(http.MethodGet, path, header...)
	if err != nil {
		g.t.Fatalf("GET %s: %v", path, err)
	}
	return resp, body
}

func (g *rig) try(method, path string, header ...string) (*http.Response, string, error) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.url(path), nil)
	if err != nil {
		return nil, "", err
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, string(b), err
}

// prime fetches a raw path and waits for the object to be committed, so that
// the next request is a hit served from an *os.File.
func (g *rig) prime(repoPath, key string) {
	g.t.Helper()
	if resp, _ := g.get(repoPath); resp.StatusCode != http.StatusOK {
		g.t.Fatalf("GET %s: status %d", repoPath, resp.StatusCode)
	}
	id := store.ID{Repo: "tools", Upstream: "up", Key: key}
	eventually(g.t, "the commit of "+id.String(), func() bool {
		_, err := g.st.Stat(ctx, id)
		return err == nil
	})
}

// record keeps every outcome the engine reports before passing it to the
// real hook: a test about a transfer that was cut asserts what was recorded
// (the bytes, the abort), not only that a line was logged.
func (g *rig) record(next func(*http.Request, string, cache.Outcome, time.Duration)) func(*http.Request, string, cache.Outcome, time.Duration) {
	return func(r *http.Request, repo string, o cache.Outcome, took time.Duration) {
		g.mu.Lock()
		g.outcomes = append(g.outcomes, o)
		g.mu.Unlock()
		next(r, repo, o, took)
	}
}

// lastOutcome is what the engine recorded for the request that was answered
// last. It is read after the log line it belongs to has appeared, which is
// what requestLines waits for: the outcome is kept before the line is
// written.
func (g *rig) lastOutcome() cache.Outcome {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.outcomes) == 0 {
		g.t.Fatal("no request was answered")
	}
	return g.outcomes[len(g.outcomes)-1]
}

// requestLines is how many requests the log has recorded: what a test waits
// for when the client is the one that went away and has nothing to read.
func (g *rig) requestLines() int {
	g.logs.mu.Lock()
	defer g.logs.mu.Unlock()
	n := 0
	for _, r := range g.logs.records {
		if r.Message == "request" {
			n++
		}
	}
	return n
}

// eventually waits for something another goroutine brings about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/server/`
Expected: `adminui_test.go` does not build (`rigOptions.AdminUI` undefined) and the mount answers 404 for everything.

- [ ] **Step 3: Write the implementation**

Replace `internal/server/server.go`:

```go
// Package server is the public listener of spec §11.1: the routing of
// /<repo>/… to the repo's format, the fixed endpoints (/, /_health,
// /_metrics, /_guides/, and /_admin/ when the admin UI of step 3 is on), the
// request log, and the shutdown with a drain. It
// also routes /v2/ to the oci repos, resolves path aliases, and runs the
// listeners oci repos may have of their own (OCI spec §4).
//
// It owns nothing of what it serves: the formats answer for the repos, the
// engine counts and logs what it serves, and this package only decides who
// gets the request and makes sure every answer goes through one
// ResponseWriter (spec §6.7).
//
// # HTTP/1.1 only, TLS included
//
// The TLS listener negotiates no HTTP/2: tls.NewListener with no NextProtos,
// and srv.Serve rather than srv.ServeTLS, which would add h2 of its own. That
// is a decision, not an oversight. One protocol means one deadline model —
// the rolling write deadline of ruling 3 is set on the connection, and over
// h2 a connection carries many streams whose deadlines would interact — and
// one code path for sendfile, which is what a cache of large files is for.
// What clients gain from h2 here is concurrency on one connection, which
// installers already get by opening several. Serving h2 is a later step, and
// it starts with http.ResponseController.SetWriteDeadline, which works there
// too.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Timeouts of the public listener (Plan C ruling 3). Bodies are never read,
// so ReadTimeout only bounds a client that opened a connection and stalled.
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	idleTimeout       = 120 * time.Second
)

// Options are what the server is built from. Logger, Health and Now can be
// nil; Formats must cover the format of every enabled repo.
type Options struct {
	Config   *config.Config
	Engine   *cache.Engine
	Formats  map[string]format.Format
	Guides   *guides.Registry
	Registry *metrics.Registry
	Logger   *slog.Logger
	// Health reports whether the store is writable. It is called on every
	// /_health request; nil means "nothing else to check".
	Health func() bool
	Now    func() time.Time

	// Dashboard and Status are the two pages of spec §11.3, mounted at / and
	// /_status when they are not nil. A nil Dashboard keeps the one-line text
	// page, which is what `dashboard: false` asks for; a nil Status answers
	// 404, which is what an instance built without one has to say.
	Dashboard http.Handler
	Status    http.Handler

	// Admin is the API of spec §11.2 and AdminListen the address it binds
	// (the configuration's admin_listen). Both are needed for the second
	// listener to exist: a handler with no address has nowhere to listen, and
	// an address with no handler would open a port that answers nothing.
	//
	// It carries no authentication, which is why binding it away from
	// loopback is warned about here, at start, where an operator sees it.
	Admin       http.Handler
	AdminListen string

	// AdminUI is the admin web UI of the step-3 spec, mounted at /_admin and
	// under /_admin/ on the main listener only when not nil; repo listeners
	// answer 404 for it, and the admin socket never carries it (§8). It is
	// given the request as the browser sent it, path and method included:
	// the UI answers every method of its own pages.
	AdminUI http.Handler

	// WriteGrace and WriteRate are the rolling write deadline: a write of n
	// bytes is given WriteGrace + n/WriteRate. WriteChunk is how much of a
	// cached file one deadline covers, so that a long transfer is given its
	// budget a piece at a time. Zero takes the defaults; a test shortens them
	// to watch a stalled client be dropped.
	WriteGrace time.Duration
	WriteRate  int64
	WriteChunk int64
}

// Server is the public listener.
type Server struct {
	cfg      *config.Config
	log      *slog.Logger
	health   func() bool
	grace    time.Duration
	rate     int64
	chunk    int64
	handler  http.Handler
	srv      *http.Server
	tlsCfg   *tls.Config
	draining atomic.Bool

	// engine and now are what the endpoints of this package do not read: the
	// dashboard and /_status are built outside and arrive as handlers, and
	// these stay for whatever a later step mounts here.
	engine *cache.Engine
	now    func() time.Time

	// trusted decides whether a connection's X-Forwarded-* headers are
	// believed (`trusted_proxies`, spec §11.5).
	trusted func(remote string) bool
	// logRequests is `log.requests`, the selection both request lines make.
	logRequests string

	// admin is the second listener of spec §11.1. It carries no TLS and is
	// not drained: it is the operator's own socket on loopback, and an
	// operator who stops the process is not waiting for their own request to
	// be load-balanced away.
	adminAddr string
	adminSrv  *http.Server
	adminOnce sync.Once

	// repoListeners are the listeners of oci repos that have one (OCI spec
	// §4.4). They share the TLS, the logging, the metrics and the drain of
	// the public listener.
	repoListeners []*repoListener

	mu      sync.Mutex
	ln      net.Listener
	adminLn net.Listener
}

// New builds the server. It fails when a repo's format has no handler, which
// is a wiring mistake and must be seen at start, not as a 404 in production.
func New(o Options) (*Server, error) {
	if o.Config == nil || o.Registry == nil {
		return nil, errors.New("server: Config and Registry are required")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.WriteGrace <= 0 {
		o.WriteGrace = defaultWriteGrace
	}
	if o.WriteRate <= 0 {
		o.WriteRate = defaultWriteRate
	}
	if o.WriteChunk <= 0 {
		o.WriteChunk = defaultWriteChunk
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Server{
		cfg: o.Config, log: o.Logger, health: o.Health,
		grace: o.WriteGrace, rate: o.WriteRate, chunk: o.WriteChunk, engine: o.Engine, now: o.Now,
		trusted:     o.Config.TrustsProxy,
		logRequests: o.Config.Log.Requests,
	}

	rt := routes{
		repos: map[string]http.Handler{}, oci: map[string]http.Handler{},
		registry: o.Registry, dashboard: o.Dashboard, status: o.Status, adminUI: o.AdminUI,
	}
	for _, repo := range o.Config.Repos {
		f := o.Formats[repo.Format]
		if f == nil {
			return nil, fmt.Errorf("server: repo %q has format %q, which this build does not serve", repo.Name, repo.Format)
		}
		h := f.Handler(repo)
		if repo.Format != config.FormatOCI {
			rt.repos[repo.Name] = repoHandler(repo.Name, h)
			// An alias stands for /<repo>, which only the path formats
			// have: an oci repo lives under /v2/, and Nexus's Docker
			// clients are served by its listener instead (OCI spec §4.4).
			// The configuration refuses aliases on an oci repo; one given
			// to it by hand routes nothing.
			for _, alias := range repo.Aliases {
				rt.aliases = append(rt.aliases, pathAlias{prefix: alias, repo: repo.Name})
			}
			continue
		}
		rt.oci[repo.Name] = h
		if repo.Listen != "" {
			s.repoListeners = append(s.repoListeners, &repoListener{repo: repo.Name, addr: repo.Listen, handler: h})
		}
	}
	// The default repo owns bare /v2/<name> (OCI spec §4.1, rule 2). The
	// configuration has checked that it names an enabled oci repo; a Config
	// built by hand that names another simply has no default.
	rt.defaultOCI = rt.oci[o.Config.OCI.DefaultRepo]
	if rt.defaultOCI != nil {
		rt.defaultName = o.Config.OCI.DefaultRepo
	}
	if o.Guides != nil {
		rt.guides = guides.Handler(o.Guides, o.Config)
	}
	s.handler = s.instrument(s.recoverer(s.router(rt)))

	if err := s.setUpAdmin(o); err != nil {
		return nil, err
	}

	if o.Config.TLS.Enabled() {
		cert, err := tls.LoadX509KeyPair(o.Config.TLS.Cert, o.Config.TLS.Key)
		if err != nil {
			return nil, fmt.Errorf("server: tls: %w", err)
		}
		s.tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	s.srv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          errorLog(o.Logger),
	}
	for _, rl := range s.repoListeners {
		// The same wrappers as the public listener: one front door, one
		// request log, one set of metrics (OCI spec §4.4).
		rl.srv = &http.Server{
			Handler:           s.instrument(s.recoverer(listenerRouter(rl.handler))),
			ReadHeaderTimeout: readHeaderTimeout,
			ReadTimeout:       readTimeout,
			IdleTimeout:       idleTimeout,
			ErrorLog:          errorLog(o.Logger),
		}
	}
	return s, nil
}

// Handler is the whole stack, from the front door's ResponseWriter to the
// formats. Tests and later steps that serve it themselves use it; Serve uses
// the same value.
func (s *Server) Handler() http.Handler { return s.handler }

// routes is what the router dispatches to.
type routes struct {
	repos map[string]http.Handler // the repos under /<repo>/, prefix stripped
	// oci holds the oci repos, whose handlers take /v2/<name>/... (OCI spec
	// §4.1), and defaultOCI the one that owns bare /v2/<name>, named
	// defaultName; nil and "" for none.
	oci               map[string]http.Handler
	defaultOCI        http.Handler
	defaultName       string
	aliases           []pathAlias
	guides            http.Handler
	registry          *metrics.Registry
	dashboard, status http.Handler
	// adminUI serves /_admin and /_admin/ (step-3 spec §8); nil when no
	// password is configured, which leaves both a 404.
	adminUI http.Handler
}

// router dispatches a request to a repo or to a fixed endpoint. Repo names
// cannot begin with '_' (store.ValidateRepo), so the reserved paths of spec
// §8.1 collide with nothing.
func (s *Server) router(rt routes) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/":
			if rt.dashboard != nil {
				rt.dashboard.ServeHTTP(w, r)
				return
			}
			s.serveRoot(w, r)
		case p == "/v2" || strings.HasPrefix(p, "/v2/"):
			s.routeOCI(w, r, rt)
		case strings.HasPrefix(p, "/_"):
			switch {
			case p == "/_health":
				s.serveHealth(w, r)
			case p == "/_metrics":
				serveMetrics(w, r, rt.registry)
			case p == "/_status" && rt.status != nil:
				rt.status.ServeHTTP(w, r)
			case rt.guides != nil && (p == strings.TrimSuffix(guides.Path, "/") || strings.HasPrefix(p, guides.Path)):
				rt.guides.ServeHTTP(w, r)
			case rt.adminUI != nil && (p == "/_admin" || strings.HasPrefix(p, "/_admin/")):
				// A reserved path like the others (spec §8.1, step-3 spec
				// §8): instrument logs it with neither repo nor result, and
				// no repo counts it.
				rt.adminUI.ServeHTTP(w, r)
			default:
				http.NotFound(w, r)
			}
		default:
			if a, ok := rt.alias(p); ok {
				// The alias stands for /<repo>, exactly (OCI spec §4.4). The
				// path the client used stays in the context for the log.
				r = a.rewrite(r)
				p = r.URL.Path
			}
			name, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
			if h := rt.repos[name]; h != nil {
				// The engine logs this one, with its repo and its cache
				// result; instrument must not log it a second time.
				dispatched(r)
				h.ServeHTTP(w, r)
				return
			}
			// An unknown or disabled repo answers 404 (spec §8.1). It is not
			// counted against any repo: there is none.
			http.NotFound(w, r)
		}
	})
}

// repoHandler strips the repo prefix, so that a format sees a path that
// starts at its own root. /<repo> without the trailing slash is the repo's
// root, not a missing page: it is rewritten rather than redirected, so that
// the format answers it and counts it like any other request.
func repoHandler(name string, h http.Handler) http.Handler {
	stripped := http.StripPrefix("/"+name, h)
	bare := "/" + name
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == bare {
			r2 := r.Clone(r.Context())
			r2.URL.Path += "/"
			if r2.URL.RawPath != "" {
				r2.URL.RawPath += "/"
			}
			r = r2
		}
		stripped.ServeHTTP(w, r)
	})
}

// serveRoot is the one-line page of Plan C: the dashboard of §11.3 is a later
// step, and an instance must still say what it is and where its guides are.
func (s *Server) serveRoot(w http.ResponseWriter, r *http.Request) {
	if !allowGetHead(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		fmt.Fprintf(w, "KissMirror %s — guides at %s\n", buildinfo.Version, guides.Path)
	}
}

// serveMetrics is /_metrics in the Prometheus text format (spec §11.4).
func serveMetrics(w http.ResponseWriter, r *http.Request, reg *metrics.Registry) {
	if !allowGetHead(w, r) {
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	// A failure here has already written part of the body; there is nothing
	// honest left to say to the client, and the scrape simply fails.
	_ = reg.WriteText(w)
}

// Listen binds both listeners. It is separate from Serve so that the bound
// addresses are known before the first request: `listen` may name port 0, and
// the operator — or a test — reads the ports that were chosen. Binding the
// admin listener here rather than in Serve also means that a port already in
// use stops the process at start, beside the public one.
func (s *Server) Listen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		ln, err := net.Listen("tcp", s.cfg.Listen)
		if err != nil {
			return fmt.Errorf("server: listen on %q: %w", s.cfg.Listen, err)
		}
		if s.tlsCfg != nil {
			// HTTP/1.1 only, on purpose: see the package comment. srv.Serve
			// on a TLS listener negotiates nothing else, where srv.ServeTLS
			// would add h2 and with it a second deadline model.
			ln = tls.NewListener(ln, s.tlsCfg)
		}
		s.ln = ln
	}
	if s.adminSrv != nil && s.adminLn == nil {
		ln, err := net.Listen("tcp", s.adminAddr)
		if err != nil {
			// The public listener is left bound: Shutdown closes it, and a
			// caller that gives up here exits anyway.
			return fmt.Errorf("server: admin listen on %q: %w", s.adminAddr, err)
		}
		s.adminLn = ln
	}
	for _, rl := range s.repoListeners {
		if rl.ln != nil {
			continue
		}
		ln, err := net.Listen("tcp", rl.addr)
		if err != nil {
			return fmt.Errorf("server: listen for repo %q on %q: %w", rl.repo, rl.addr, err)
		}
		if s.tlsCfg != nil {
			// The public listener's TLS, HTTP/1.1 only for the same reason.
			ln = tls.NewListener(ln, s.tlsCfg)
		}
		rl.ln = ln
	}
	return nil
}

// Addr is the bound address, empty before Listen.
func (s *Server) Addr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return ""
	}
	return s.ln.Addr().String()
}

// URL is how a client on this host reaches the instance: what the guides and
// the log line print.
func (s *Server) URL() string {
	addr := s.Addr()
	if addr == "" {
		return ""
	}
	scheme := "http"
	if s.tlsCfg != nil {
		scheme = "https"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return scheme + "://" + addr
	}
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "localhost"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// Serve accepts on both listeners until Shutdown is called. A cancelled ctx
// is not an orderly stop: it closes them and drops what is in flight, which
// is what a caller that has given up wants.
//
// It returns when the public listener stops. The admin listener is closed
// then, whatever it was doing: an admin request that outlives the service it
// administers has nothing left to administer.
func (s *Server) Serve(ctx context.Context) error {
	if err := s.Listen(); err != nil {
		return err
	}
	s.mu.Lock()
	ln, adminLn := s.ln, s.adminLn
	s.mu.Unlock()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			s.srv.Close()
			s.closeAdmin()
			s.closeRepoListeners()
		case <-done:
		}
	}()
	// The repo listeners run beside the public one and stop with it: Shutdown
	// shuts them down together, and a public listener that fails closes them.
	repoDone := make(chan error, len(s.repoListeners))
	for _, rl := range s.repoListeners {
		go func() { repoDone <- rl.srv.Serve(rl.ln) }()
	}
	defer func() {
		for range s.repoListeners {
			if err := <-repoDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("a repo listener stopped", "err", err)
			}
		}
	}()
	if adminLn != nil {
		admin := make(chan error, 1)
		go func() { admin <- s.adminSrv.Serve(adminLn) }()
		defer func() {
			s.closeAdmin()
			if err := <-admin; err != nil && !errors.Is(err, http.ErrServerClosed) {
				// Nothing can be returned from here — the public listener's
				// error is the one the caller acts on — so it is logged.
				s.log.Error("the admin listener stopped", "err", err)
			}
		}()
	}
	if err := s.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.closeRepoListeners()
		return fmt.Errorf("server: %w", err)
	}
	return nil
}

// Shutdown stops the server the way spec §11.1 asks: /_health answers 503
// for `drain` while requests are still served, so that a load balancer takes
// this node out of rotation; then the listener closes and the requests in
// flight are given `grace` to finish. A cancelled ctx skips the drain — that
// is the second signal — and never shortens the grace: a client in the
// middle of a download is not the reason the operator is in a hurry.
func (s *Server) Shutdown(ctx context.Context, drain, grace time.Duration) error {
	s.draining.Store(true)
	// The admin listener closes at once: it is not behind a load balancer,
	// nothing retries against it, and an operator who asked for a shutdown is
	// not waiting to be taken out of rotation.
	s.closeAdmin()
	if drain > 0 {
		t := time.NewTimer(drain)
		defer t.Stop()
		select {
		case <-t.C:
		case <-ctx.Done():
		}
	}
	stop, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	// The repo listeners stop with the public one and under the same grace,
	// all at once, so that the grace is not spent on one listener after
	// another (OCI spec §4.4: they share the drain).
	servers := []*http.Server{s.srv}
	for _, rl := range s.repoListeners {
		servers = append(servers, rl.srv)
	}
	errs := make([]error, len(servers))
	var wg sync.WaitGroup
	for i, srv := range servers {
		wg.Go(func() {
			if err := srv.Shutdown(stop); err != nil {
				// The grace period ran out: what is left is dropped, so that
				// the process can exit and the data directory's lock is
				// released.
				srv.Close()
				errs[i] = err
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("server: shutdown: %w", err)
	}
	return nil
}

// errorLog turns net/http's own messages into slog records at debug level.
// They describe broken connections, one line each, and would otherwise go
// straight to standard error, beside the structured log.
func errorLog(l *slog.Logger) *log.Logger {
	return log.New(slogWriter{l}, "", 0)
}

type slogWriter struct{ l *slog.Logger }

func (w slogWriter) Write(p []byte) (int, error) {
	w.l.Debug("http", "msg", strings.TrimSpace(string(p)))
	return len(p), nil
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/server/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/server internal/server/harness_test.go internal/server/server.go
git commit -m "feat(server): /_admin mounted on the main listener only, never on a repo listener or the admin socket, logged without a repo or a result"
```

---

### Task 4: adminui: the authenticator, sessions, the rate limiter, CSRF

The four mechanisms of spec §6, each in its own file with its own tests, none of them knowing about pages. `PasswordAuthenticator` implements `Authenticator` (`Authenticate(ctx, password) bool`): it keeps a SHA-256 digest of the secret, never the secret, compares digests in constant time, refuses everything when the secret is empty, and prints neither in `String` or `GoString`; the later user store replaces it behind the interface. Sessions are opaque 256-bit identifiers from `crypto/rand`, kept in memory with the idle limit of `session_hours`, an absolute limit of seven days, a cap of 100 with the oldest evicted, and explicit invalidation on sign-out; the cookie is `kissmirror_admin` with `HttpOnly`, `SameSite=Strict`, `Path=/`, `Secure` when the request arrived over TLS (the listener's own, or `X-Forwarded-Proto: https` from a peer in `trusted_proxies`), no `Max-Age`; a restart ends every session. Two calls the dashboard makes on every refresh, `SignedIn` and `FormToken`, do not count as activity, or a dashboard tab refreshing every 30 seconds would keep a session alive for its seven days. The rate limiter is per client address: after five failures within ten minutes, every attempt from that address is answered only after `LimiterWait` (ten seconds, shortened by tests through `Deps`), parallel attempts from a penalised address get successive slots one wait apart (a hundred connections must not buy a hundred guesses per wait), at most five attempts wait per address and the next gets 429, the address table is capped at 10,000 entries, and the wait happens outside the lock so that another address is never slowed. CSRF: a per-session token in every form, checked on POST; every `/_admin/` request refused (403) when `Sec-Fetch-Site` is cross-site or same-site, or when `Origin` names a host other than `Host` or the host a trusted proxy forwards (browsers send `Origin` on every form POST, so the admin API's rule of refusing any `Origin` cannot be copied verbatim); the login form has no token, because there is no session yet, and the cross-site check with `SameSite=Strict` covers it.

**Files:**
- Create: `internal/adminui/doc.go`
- Create: `internal/adminui/auth.go`
- Create: `internal/adminui/sessions.go`
- Create: `internal/adminui/limiter.go`
- Create: `internal/adminui/csrf.go`
- Test: `internal/adminui/auth_test.go`
- Test: `internal/adminui/sessions_test.go`
- Test: `internal/adminui/limiter_test.go`
- Test: `internal/adminui/csrf_test.go`

**Interfaces:**
- Consumes: `config.AdminUI`, `config.TLS.Enabled()`, `guides.Trusted`.
- Produces: `adminui.Authenticator`, `adminui.PasswordAuthenticator(secret) Authenticator`; the session store and its cookie; the limiter with `LimiterWait`; the CSRF token and the cross-site check; the fake clock the tests share.

- [ ] **Step 1: Write the failing tests**

Create `internal/adminui/auth_test.go`:

```go
package adminui

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

var ctx = context.Background()

func TestPasswordAuthenticatorAcceptsOnlyTheSecret(t *testing.T) {
	a := PasswordAuthenticator("correct horse")
	if !a.Authenticate(ctx, "correct horse") {
		t.Error("the configured password was refused")
	}
	for _, wrong := range []string{"", "correct", "correct horse ", "Correct horse", "correct horse battery"} {
		if a.Authenticate(ctx, wrong) {
			t.Errorf("%q was accepted", wrong)
		}
	}
}

// An empty secret is a UI that was never enabled (spec §4): it must not turn
// into a UI that accepts an empty password.
func TestPasswordAuthenticatorWithoutASecretRefusesEverything(t *testing.T) {
	a := PasswordAuthenticator("")
	for _, p := range []string{"", " ", "anything"} {
		if a.Authenticate(ctx, p) {
			t.Errorf("an empty secret accepted %q", p)
		}
	}
}

// The authenticator keeps a digest, not the secret: printing it, which a
// debugging session or a panic might do, shows nothing to copy (spec §9).
func TestPasswordAuthenticatorDoesNotHoldTheSecret(t *testing.T) {
	a := PasswordAuthenticator("s3cret-value")
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(format, a); strings.Contains(s, "s3cret-value") {
			t.Errorf("%s prints the secret: %s", format, s)
		}
	}
}
```

Create `internal/adminui/sessions_test.go`:

```go
package adminui

import (
	"encoding/base64"
	"sync"
	"testing"
	"time"
)

// clock is a fake clock the tests move by hand: sessions and the limiter are
// all about durations, and no test here may wait for one to pass. It is
// locked because the handler tests read it from several requests at once.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *clock { return &clock{t: time.Date(2026, 9, 25, 9, 0, 0, 0, time.UTC)} }

func TestSessionIdentifiersAreRandom256Bits(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	seen := map[string]bool{}
	for range 50 {
		got := s.create()
		raw, err := base64.RawURLEncoding.DecodeString(got.id)
		if err != nil || len(raw) != 32 {
			t.Fatalf("session id %q is not 256 bits of URL-safe base64 (%v)", got.id, err)
		}
		if raw, err := base64.RawURLEncoding.DecodeString(got.token); err != nil || len(raw) != 32 {
			t.Fatalf("form token %q is not 256 bits (%v)", got.token, err)
		}
		if got.id == got.token {
			t.Fatal("the form token is the session id: a page would carry the cookie")
		}
		if seen[got.id] {
			t.Fatalf("session id %q issued twice", got.id)
		}
		seen[got.id] = true
	}
}

func TestSessionIdleLimit(t *testing.T) {
	c := newClock()
	s := newSessions(2*time.Hour, c.now)
	id := s.create().id

	// Activity inside the idle limit keeps the session alive past it.
	c.advance(90 * time.Minute)
	if _, ok := s.touch(id); !ok {
		t.Fatal("the session ended inside its idle limit")
	}
	c.advance(90 * time.Minute)
	if _, ok := s.touch(id); !ok {
		t.Fatal("activity did not extend the session")
	}
	c.advance(2*time.Hour + time.Second)
	if _, ok := s.touch(id); ok {
		t.Fatal("the session outlived its idle limit")
	}
	if n := s.len(); n != 0 {
		t.Errorf("an expired session is still held (%d)", n)
	}
}

// A dashboard left open refreshes every 30 seconds; a peek must not count as
// activity, or that tab would keep a session alive for its whole seven days.
func TestSessionPeekDoesNotExtend(t *testing.T) {
	c := newClock()
	s := newSessions(time.Hour, c.now)
	id := s.create().id
	for range 3 {
		c.advance(30 * time.Minute)
		s.peek(id)
	}
	if _, ok := s.peek(id); ok {
		t.Fatal("peeking kept an idle session alive")
	}
}

func TestSessionAbsoluteLimit(t *testing.T) {
	c := newClock()
	s := newSessions(168*time.Hour, c.now)
	id := s.create().id
	for elapsed := time.Duration(0); elapsed < absoluteLimit-time.Hour; elapsed += time.Hour {
		c.advance(time.Hour)
		if _, ok := s.touch(id); !ok {
			t.Fatalf("the session ended after %s", elapsed+time.Hour)
		}
	}
	c.advance(time.Hour)
	if _, ok := s.touch(id); ok {
		t.Fatal("a session in constant use outlived the seven-day absolute limit")
	}
}

func TestSessionCapEvictsTheOldest(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	first := s.create().id
	c.advance(time.Second)
	second := s.create().id
	for range maxSessions - 1 {
		c.advance(time.Second)
		s.create()
	}
	if n := s.len(); n != maxSessions {
		t.Fatalf("%d sessions held, want the cap of %d", n, maxSessions)
	}
	if _, ok := s.peek(first); ok {
		t.Error("the oldest session survived the cap")
	}
	if _, ok := s.peek(second); !ok {
		t.Error("the second oldest went too")
	}
}

// Signing out ends the session on the server: the cookie a browser still
// holds, or one copied off it, is worth nothing afterwards (spec §6).
func TestSessionEnd(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	id := s.create().id
	s.end(id)
	if _, ok := s.touch(id); ok {
		t.Fatal("a session outlived its sign-out")
	}
	s.end("never-issued") // harmless
}

// Sessions live in memory: a restart is a new store that knows none of the
// old identifiers (spec §6).
func TestSessionsDoNotSurviveARestart(t *testing.T) {
	c := newClock()
	id := newSessions(12*time.Hour, c.now).create().id
	if _, ok := newSessions(12*time.Hour, c.now).peek(id); ok {
		t.Fatal("a new store accepted an identifier it never issued")
	}
}

func TestSessionUnknownAndEmptyIdentifiers(t *testing.T) {
	c := newClock()
	s := newSessions(12*time.Hour, c.now)
	s.create()
	for _, id := range []string{"", "x", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"} {
		if _, ok := s.touch(id); ok {
			t.Errorf("%q was accepted", id)
		}
	}
}

// len is how many sessions the store holds, for the tests.
func (s *sessions) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.byKey)
}
```

Create `internal/adminui/limiter_test.go`:

```go
package adminui

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// newTestLimiter is a limiter on a fake clock whose waits are recorded
// instead of slept: the test reads how long an attempt would have waited.
func newTestLimiter(c *clock, wait time.Duration) (*limiter, *[]time.Duration) {
	l := newLimiter(c.now, wait)
	var mu sync.Mutex
	waits := &[]time.Duration{}
	l.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		*waits = append(*waits, d)
		return nil
	}
	return l, waits
}

func TestLimiterWaitsAfterFiveFailures(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for i := range failureLimit {
		if err := l.hold(ctx, "192.0.2.7"); err != nil {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		l.failed("192.0.2.7")
		c.advance(time.Minute)
	}
	if len(*waits) != 0 {
		t.Fatalf("the first five attempts waited: %v", *waits)
	}
	if err := l.hold(ctx, "192.0.2.7"); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] != 10*time.Second {
		t.Fatalf("the sixth attempt waited %v, want 10s", *waits)
	}
}

// Another address is a different client: one client's failures must not
// slow down anyone else (spec §6).
func TestLimiterIsPerAddress(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	if err := l.hold(ctx, "192.0.2.8"); err != nil || len(*waits) != 0 {
		t.Fatalf("another address waited: %v, %v", err, *waits)
	}
}

func TestLimiterResetsOnSuccess(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	l.hold(ctx, "192.0.2.7")
	l.succeeded("192.0.2.7")
	*waits = nil
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 0 {
		t.Fatalf("an attempt after a success waited: %v", *waits)
	}
}

// Ten minutes of quiet is a reset; nine are not.
func TestLimiterResetsAfterTenMinutesOfQuiet(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	c.advance(9 * time.Minute)
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 1 {
		t.Fatalf("an attempt after nine quiet minutes did not wait: %v", *waits)
	}
	l.failed("192.0.2.7")
	c.advance(quietReset)
	*waits = nil
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 0 {
		t.Fatalf("an attempt after ten quiet minutes waited: %v", *waits)
	}
}

// Failures spread over more than ten minutes, but never ten minutes apart,
// are one run: "quiet" is measured from the last attempt.
func TestLimiterCountsASlowRun(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
		c.advance(8 * time.Minute)
	}
	l.hold(ctx, "192.0.2.7")
	if len(*waits) != 1 {
		t.Fatalf("five failures eight minutes apart did not trigger the wait: %v", *waits)
	}
}

// Attempts sent in parallel from a penalised address are answered one wait
// apart, not all after the same ten seconds: otherwise a client could try a
// hundred passwords every ten seconds by opening a hundred connections.
// Past a handful queued, an attempt is refused outright.
func TestLimiterSpacesParallelAttempts(t *testing.T) {
	c := newClock()
	l, waits := newTestLimiter(c, 10*time.Second)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	for i := range maxQueued {
		if err := l.hold(ctx, "192.0.2.7"); err != nil {
			t.Fatalf("queued attempt %d: %v", i+1, err)
		}
	}
	for i, d := range *waits {
		if want := time.Duration(i+1) * 10 * time.Second; d != want {
			t.Errorf("queued attempt %d waits %s, want %s", i+1, d, want)
		}
	}
	if err := l.hold(ctx, "192.0.2.7"); !errors.Is(err, errTooManyAttempts) {
		t.Fatalf("an attempt past the queue: %v, want errTooManyAttempts", err)
	}
	// Once the queue has drained, attempts are one wait apart again.
	c.advance(time.Duration(maxQueued) * 10 * time.Second)
	*waits = nil
	if err := l.hold(ctx, "192.0.2.7"); err != nil || len(*waits) != 1 || (*waits)[0] != 10*time.Second {
		t.Fatalf("after the queue drained: %v, %v", err, *waits)
	}
}

// Attempts are counted when they are admitted, not when they fail: a burst
// of attempts sent at the same instant, before any has been answered, gets
// five unpenalised checks and no more (the review's M2). A success still
// resets the count.
func TestLimiterCountsAttemptsInFlight(t *testing.T) {
	c := newClock()
	l, _ := newTestLimiter(c, 10*time.Second)
	for i := range failureLimit {
		if d, err := l.admit("192.0.2.7"); err != nil || d != 0 {
			t.Fatalf("attempt %d of the burst: wait %s, %v", i+1, d, err)
		}
	}
	if d, err := l.admit("192.0.2.7"); err != nil || d != 10*time.Second {
		t.Fatalf("the sixth attempt of the burst: wait %s, %v; want 10s", d, err)
	}
	l.succeeded("192.0.2.7")
	if d, err := l.admit("192.0.2.7"); err != nil || d != 0 {
		t.Fatalf("an attempt after a success: wait %s, %v", d, err)
	}
}

// The wait happens outside the limiter's lock: an address that is waiting
// must not hold up an attempt from another one (spec §6).
func TestLimiterWaitDoesNotBlockOtherAddresses(t *testing.T) {
	c := newClock()
	l := newLimiter(c.now, 10*time.Second)
	release := make(chan struct{})
	waiting := make(chan struct{})
	l.sleep = func(ctx context.Context, d time.Duration) error {
		close(waiting)
		<-release
		return nil
	}
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	done := make(chan error, 1)
	go func() { done <- l.hold(ctx, "192.0.2.7") }()
	<-waiting
	// The penalised address is now inside its wait; another address goes
	// straight through, and records its own failure without blocking.
	if err := l.hold(ctx, "198.51.100.1"); err != nil {
		t.Fatal(err)
	}
	l.failed("198.51.100.1")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A client that gives up while waiting is not answered: the wait ends with
// its context.
func TestLimiterWaitEndsWithTheRequest(t *testing.T) {
	c := newClock()
	l := newLimiter(c.now, time.Hour)
	for range failureLimit {
		l.hold(ctx, "192.0.2.7")
		l.failed("192.0.2.7")
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.hold(cctx, "192.0.2.7"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait: %v", err)
	}
}

// The table is bounded: a flood of addresses cannot grow it without limit.
// Addresses that went quiet go first; if none has, the one quiet the longest.
func TestLimiterTableIsBounded(t *testing.T) {
	c := newClock()
	l, _ := newTestLimiter(c, 10*time.Second)
	for i := range maxTracked + 50 {
		addr := fmt.Sprintf("10.%d.%d.%d", i>>16&255, i>>8&255, i&255)
		l.failed(addr)
		c.advance(time.Millisecond)
	}
	if n := l.len(); n > maxTracked {
		t.Fatalf("%d addresses tracked, the bound is %d", n, maxTracked)
	}
	// The most recent address is still counted.
	last := fmt.Sprintf("10.%d.%d.%d", (maxTracked+49)>>16&255, (maxTracked+49)>>8&255, (maxTracked+49)&255)
	if l.attempts(last) != 1 {
		t.Error("the newest address was evicted")
	}
}

func TestLimiterConcurrentAddresses(t *testing.T) {
	c := newClock()
	l, _ := newTestLimiter(c, 10*time.Second)
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			addr := fmt.Sprintf("192.0.2.%d", g)
			for i := range 20 {
				if err := l.hold(ctx, addr); err != nil && !errors.Is(err, errTooManyAttempts) {
					t.Error(err)
					return
				}
				if i%7 == 6 {
					l.succeeded(addr)
				} else {
					l.failed(addr)
				}
			}
		})
	}
	wg.Wait()
}

// len and attempts read the table for the tests.
func (l *limiter) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.byAddr)
}

func (l *limiter) attempts(addr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.byAddr[addr]; e != nil {
		return e.attempts
	}
	return 0
}
```

Create `internal/adminui/csrf_test.go`:

```go
package adminui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	proxy := func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	for _, tc := range []struct {
		name    string
		headers map[string]string
		remote  string
		ok      bool
	}{
		{name: "a tool sends neither header", ok: true},
		{name: "typed in the address bar", headers: map[string]string{"Sec-Fetch-Site": "none"}, ok: true},
		{name: "a form of this instance", headers: map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://mirror.test:8080"}, ok: true},
		{name: "another site", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}},
		// A sibling host is another origin: the admin API refuses it, and so
		// does the UI.
		{name: "a sibling host", headers: map[string]string{"Sec-Fetch-Site": "same-site"}},
		{name: "another origin, no fetch metadata", headers: map[string]string{"Origin": "http://evil.test"}},
		{name: "another port", headers: map[string]string{"Origin": "http://mirror.test:9090"}},
		{name: "an opaque origin", headers: map[string]string{"Origin": "null"}},
		{name: "a malformed origin", headers: map[string]string{"Origin": "::::"}},
		// Behind a trusted reverse proxy the browser's origin is the host the
		// proxy forwards, not the one it connects to.
		{
			name:    "the host a trusted proxy forwards",
			headers: map[string]string{"Origin": "https://mirror.corp", "X-Forwarded-Host": "mirror.corp"},
			remote:  "192.0.2.1:4000", ok: true,
		},
		{
			name:    "the host an untrusted peer forwards",
			headers: map[string]string{"Origin": "https://mirror.corp", "X-Forwarded-Host": "mirror.corp"},
			remote:  "198.51.100.9:4000",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://mirror.test:8080/_admin/confirm", nil)
			if tc.remote != "" {
				r.RemoteAddr = tc.remote
			}
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			reason, ok := sameOrigin(r, proxy)
			if ok != tc.ok {
				t.Fatalf("sameOrigin = %v (%q), want %v", ok, reason, tc.ok)
			}
			// A refusal names what it compared: the host this instance is
			// reached as, and the Origin's host when there is one.
			if !ok && (reason.Host != r.Host || !strings.Contains(reason.String(), r.Host)) {
				t.Errorf("the refusal %q does not name the host %q", reason, r.Host)
			}
			if o := tc.headers["Origin"]; !ok && o != "" && !strings.Contains(reason.String(), strings.TrimPrefix(strings.TrimPrefix(o, "http://"), "https://")) {
				t.Errorf("the refusal %q does not name the origin %q", reason, o)
			}
		})
	}
}

// A GET from another site passes only as a top-level navigation:
// Sec-Fetch-Mode "navigate" with Sec-Fetch-Dest "document" or absent. Current
// browsers send "navigate" for a frame too, with Sec-Fetch-Dest "iframe" or
// "frame"; such a frame on a sibling host carries the SameSite=Strict cookie,
// so it is refused like any other subresource.
func TestFromAPageLetsThroughOnlyATopLevelNavigation(t *testing.T) {
	for _, tc := range []struct {
		name             string
		site, mode, dest string
		ok               bool
	}{
		{name: "no fetch metadata", ok: true},
		{name: "typed in the address bar", site: "none", mode: "navigate", dest: "document", ok: true},
		{name: "this instance's own frame", site: "same-origin", mode: "navigate", dest: "iframe", ok: true},
		{name: "this instance's own fetch", site: "same-origin", mode: "cors", dest: "empty", ok: true},
		{name: "a link from another site", site: "cross-site", mode: "navigate", dest: "document", ok: true},
		{name: "a link from a sibling host", site: "same-site", mode: "navigate", dest: "document", ok: true},
		{name: "a navigation without a destination", site: "same-site", mode: "navigate", ok: true},
		{name: "a site alone", site: "cross-site", ok: true},
		{name: "an iframe on a sibling host", site: "same-site", mode: "navigate", dest: "iframe"},
		{name: "a frame on another site", site: "cross-site", mode: "navigate", dest: "frame"},
		{name: "an embed on a sibling host", site: "same-site", mode: "navigate", dest: "embed"},
		{name: "an object on a sibling host", site: "same-site", mode: "navigate", dest: "object"},
		{name: "an iframe without a mode", site: "same-site", dest: "iframe"},
		{name: "an image on a sibling host", site: "same-site", mode: "no-cors", dest: "image"},
		{name: "a fetch from another site", site: "cross-site", mode: "cors", dest: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "http://mirror.test:8080/_admin/objects?repo=pypi&walk=1", nil)
			for k, v := range map[string]string{"Sec-Fetch-Site": tc.site, "Sec-Fetch-Mode": tc.mode, "Sec-Fetch-Dest": tc.dest} {
				if v != "" {
					r.Header.Set(k, v)
				}
			}
			reason, ok := fromAPage(r, func(string) bool { return false })
			if ok != tc.ok {
				t.Fatalf("fromAPage = %v (%q), want %v", ok, reason, tc.ok)
			}
			if ok {
				return
			}
			// The refusal names the site, and the destination when that is
			// the reason, the mode otherwise.
			named := tc.mode
			if tc.mode == "" || tc.mode == "navigate" {
				named = tc.dest
			}
			if s := reason.String(); !strings.Contains(s, tc.site) || !strings.Contains(s, named) {
				t.Errorf("the refusal %q does not name %q and %q", s, tc.site, named)
			}
		})
	}
}

func TestFormTokenCheck(t *testing.T) {
	const token = "Zm9ybS10b2tlbi1vZi10aGlzLXNlc3Npb24tMzJieXQ"
	for _, tc := range []struct {
		name, session, submitted string
		ok                       bool
	}{
		{"the session's token", token, token, true},
		{"missing", token, "", false},
		{"another session's (stale) token", token, "c3RhbGUtdG9rZW4tb2YtYW4tb2xkLXNlc3Npb24tMzI", false},
		{"a prefix", token, token[:20], false},
		{"no session token at all", "", "", false},
	} {
		if got := validToken(tc.session, tc.submitted); got != tc.ok {
			t.Errorf("%s: validToken = %v, want %v", tc.name, got, tc.ok)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/adminui/`
Expected: the four test files do not build: `PasswordAuthenticator`, the session store, the limiter and the CSRF helpers are undefined.

- [ ] **Step 3: Write the implementation**

Create `internal/adminui/doc.go`:

```go
// Package adminui is the admin web UI of the step-3 spec: the operator's
// pages under /_admin/ on the main listener, behind one password (§5, §6).
//
// # What it is made of
//
// An Authenticator checks the submitted password (the single-password one is
// the only implementation in this step, and the seam the later user store
// replaces); sessions are opaque random identifiers held in memory; a
// limiter slows down an address that keeps failing; every form carries a
// per-session token; a POST is refused when its headers say that another
// site sent it, and so is a GET that another site sent and that is not a
// top-level navigation (Sec-Fetch-Site "cross-site" or "same-site" passes
// only with Sec-Fetch-Mode "navigate" and a Sec-Fetch-Dest absent or
// "document"; a destination of "iframe", "frame", "embed", "object" or any
// other non-document one is refused, since browsers send "navigate" for a
// frame too). A request with no Sec-Fetch-* headers at all, from an older
// browser, goes through. The pages call admin.Service, the same functions
// the loopback API's handlers call (§7), so this package renders and routes
// and decides nothing about what a purge means.
//
// # Why there is no script
//
// Like the dashboard, every page is server-side html/template with the
// dashboard's own CSS and a Content-Security-Policy that forbids scripts and
// every fetch: it works in an air gap, and a strict policy is what would
// catch an external resource slipping into a template. A confirmation is a
// page, not a dialog (§5).
package adminui
```

Create `internal/adminui/auth.go`:

```go
package adminui

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
)

// Authenticator decides whether submitted credentials are accepted. It is
// the one seam the step-3 spec leaves for users, roles and LDAP (§6): the
// later user store is another implementation, and the pages do not change.
// In this step the credentials are a password alone; the principal is the
// implied "admin", so the answer is a yes or a no.
type Authenticator interface {
	// Authenticate returns true when the submitted credentials are accepted.
	Authenticate(ctx context.Context, password string) bool
}

// PasswordAuthenticator is the single-password implementation of §6. It keeps
// the SHA-256 digest of the secret rather than the secret itself, and compares
// digests: both are 32 bytes whatever the password's length, so the
// comparison, which is constant-time, takes the same time for a password of
// any length. crypto/subtle alone returns early when the lengths differ,
// which would tell a patient client how long the password is.
//
// An empty secret refuses everything, the empty password included: a UI that
// was never given a password must not become one that accepts none.
func PasswordAuthenticator(secret string) Authenticator {
	if secret == "" {
		return passwordAuthenticator{}
	}
	return passwordAuthenticator{sum: sha256.Sum256([]byte(secret)), set: true}
}

type passwordAuthenticator struct {
	sum [sha256.Size]byte
	set bool
}

func (p passwordAuthenticator) Authenticate(_ context.Context, password string) bool {
	got := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(got[:], p.sum[:]) == 1 && p.set
}

// String and GoString keep even the digest out of fmt and slog: an unsalted
// digest of a short password is a password to anyone with a dictionary.
func (p passwordAuthenticator) String() string   { return "adminui.PasswordAuthenticator" }
func (p passwordAuthenticator) GoString() string { return p.String() }
```

Create `internal/adminui/sessions.go`:

```go
package adminui

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
)

// The bounds of §6: a session ends after its idle limit (session_hours) or
// after seven days whatever its use, and at most 100 are held, the oldest
// going first. The cap is a bound on memory, not a feature: one operator at
// a time is the common case (§12).
const (
	absoluteLimit = 7 * 24 * time.Hour
	maxSessions   = 100
)

// session is what the server holds for a signed-in browser. The form token
// is separate from the identifier because it is written into every page,
// and a page must never carry the cookie's value (§6).
type session struct {
	token   string
	created time.Time
	seen    time.Time
}

// issued is what a new session gives its caller: the identifier for the
// cookie and the token for the forms.
type issued struct {
	id, token string
}

// sessions is the in-memory session store of §6. A restart ends every
// session, which is the whole cost of keeping them nowhere else.
//
// The map is keyed by the SHA-256 digest of the identifier, not by the
// identifier: a timing difference in the map's key comparison can then say
// something about a digest, which is worth nothing, and never about a live
// cookie value.
type sessions struct {
	mu    sync.Mutex
	idle  time.Duration
	now   func() time.Time
	byKey map[[sha256.Size]byte]*session
}

func newSessions(idle time.Duration, now func() time.Time) *sessions {
	return &sessions{idle: idle, now: now, byKey: map[[sha256.Size]byte]*session{}}
}

// create issues a new session, evicting what has expired first and then, at
// the cap, the oldest session.
func (s *sessions) create() issued {
	out := issued{id: random256(), token: random256()}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.byKey {
		if s.expired(v, now) {
			delete(s.byKey, k)
		}
	}
	for len(s.byKey) >= maxSessions {
		var oldest [sha256.Size]byte
		var at time.Time
		first := true
		for k, v := range s.byKey {
			if first || v.created.Before(at) {
				oldest, at, first = k, v.created, false
			}
		}
		delete(s.byKey, oldest)
	}
	s.byKey[sha256.Sum256([]byte(out.id))] = &session{token: out.token, created: now, seen: now}
	return out
}

// touch looks a session up for an operator's action and counts the action
// as activity. It returns the session's form token.
func (s *sessions) touch(id string) (string, bool) { return s.lookup(id, true) }

// peek looks a session up without extending it. The dashboard asks this on
// every refresh: a tab left open refreshes every 30 seconds, and counting
// that as activity would keep a session alive until its absolute limit.
func (s *sessions) peek(id string) (string, bool) { return s.lookup(id, false) }

func (s *sessions) lookup(id string, extend bool) (string, bool) {
	if id == "" {
		return "", false
	}
	key := sha256.Sum256([]byte(id))
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.byKey[key]
	if v == nil {
		return "", false
	}
	now := s.now()
	if s.expired(v, now) {
		delete(s.byKey, key)
		return "", false
	}
	if extend {
		v.seen = now
	}
	return v.token, true
}

// end is sign-out: the session is gone on the server, so a copy of the
// cookie is worth nothing afterwards (§6).
func (s *sessions) end(id string) {
	key := sha256.Sum256([]byte(id))
	s.mu.Lock()
	delete(s.byKey, key)
	s.mu.Unlock()
}

func (s *sessions) expired(v *session, now time.Time) bool {
	return now.Sub(v.seen) >= s.idle || now.Sub(v.created) >= absoluteLimit
}

// random256 is 256 bits from the operating system's generator, in URL-safe
// base64 so that it can be a cookie value and a form field as it is.
// crypto/rand.Read does not return an error since Go 1.24: it crashes the
// process instead, which is the right answer for a machine that cannot
// produce randomness and is about to issue credentials.
func random256() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
```

Create `internal/adminui/limiter.go`:

```go
package adminui

import (
	"context"
	"errors"
	"sync"
	"time"
)

// The rate limit of §6: after five failures from one address, every further
// attempt from it waits before it is answered, whatever the password, until
// a success or ten minutes without an attempt.
//
// What is counted is attempts, when they are admitted, rather than failures
// when they are answered: a success deletes the count, so for a client that
// waits for each answer the two are the same, and a burst sent at one
// instant, before any answer, gets five unpenalised checks rather than as
// many as it has connections (the review's M2).
const (
	failureLimit = 5
	quietReset   = 10 * time.Minute
	// maxQueued is how many penalised attempts from one address may be
	// waiting at once. They are answered one wait apart (see admit), so this
	// bounds the goroutines a single address can park here to a handful.
	maxQueued = 5
	// maxTracked bounds the table: a client that invents addresses (a
	// trusted proxy passes X-Forwarded-For on) cannot grow it without limit.
	maxTracked = 10000
)

// errTooManyAttempts refuses an attempt from an address that already has
// maxQueued attempts waiting.
var errTooManyAttempts = errors.New("adminui: too many sign-in attempts from this address are already waiting")

// record is one address's attempts since its last success.
type record struct {
	attempts int
	last     time.Time // the last attempt or failure: "quiet" is measured from it
	next     time.Time // the earliest time the next penalised attempt may be answered
}

// limiter is the per-address sign-in limiter of §6. Its lock guards the
// table only: the wait itself happens outside it, so an address that is
// waiting never holds up another one.
type limiter struct {
	mu     sync.Mutex
	now    func() time.Time
	wait   time.Duration
	byAddr map[string]*record
	// sleep is the wait. Tests replace it to record the durations instead
	// of waiting them out.
	sleep func(ctx context.Context, d time.Duration) error
}

func newLimiter(now func() time.Time, wait time.Duration) *limiter {
	return &limiter{now: now, wait: wait, byAddr: map[string]*record{}, sleep: sleepCtx}
}

// hold makes an attempt from addr wait its turn. It returns at once for an
// address below the limit; errTooManyAttempts when too many attempts from it
// are already waiting; and the context's error when the client leaves first.
func (l *limiter) hold(ctx context.Context, addr string) error {
	d, err := l.admit(addr)
	if err != nil || d <= 0 {
		return err
	}
	return l.sleep(ctx, d)
}

// admit counts an attempt and decides how long it waits: nothing for the
// first five since the last success, a wait for every one after them.
// Penalised attempts are given successive slots one wait apart rather than
// all the same wait: a client that opened a hundred connections would
// otherwise try a hundred passwords every ten seconds. A client that waits
// for each answer before the next attempt sees exactly one wait per attempt,
// which is what §6 describes.
func (l *limiter) admit(addr string) (time.Duration, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e := l.track(addr, now)
	e.attempts++
	e.last = now
	if e.attempts <= failureLimit {
		return 0, nil
	}
	start := now
	if e.next.After(now) {
		start = e.next
	}
	slot := start.Add(l.wait)
	d := slot.Sub(now)
	if d > time.Duration(maxQueued)*l.wait {
		return 0, errTooManyAttempts
	}
	e.next = slot
	return d, nil
}

// failed records a refused password. The attempt was counted when it was
// admitted; its answer is what "quiet" is measured from, since a penalised
// attempt is answered after its wait. When a concurrent success has deleted
// the record meanwhile, the failure starts a new one, counted as the one
// attempt it was.
func (l *limiter) failed(addr string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	e := l.track(addr, now)
	if e.attempts == 0 {
		e.attempts = 1
	}
	e.last = now
}

// succeeded is the reset on success of §6.
func (l *limiter) succeeded(addr string) {
	l.mu.Lock()
	delete(l.byAddr, addr)
	l.mu.Unlock()
}

// track is an address's record, a new one when it has none or when its ten
// minutes of quiet have passed, which is the other reset of §6.
func (l *limiter) track(addr string, now time.Time) *record {
	if e := l.byAddr[addr]; e != nil && now.Sub(e.last) < quietReset {
		return e
	}
	delete(l.byAddr, addr)
	l.makeRoom(now)
	e := &record{}
	l.byAddr[addr] = e
	return e
}

// makeRoom keeps the table under its bound before a new address goes in:
// first every address that has gone quiet, and if none has, the one quiet
// the longest. It scans the table, which only happens when the table is full.
func (l *limiter) makeRoom(now time.Time) {
	if len(l.byAddr) < maxTracked {
		return
	}
	for addr, e := range l.byAddr {
		if now.Sub(e.last) >= quietReset {
			delete(l.byAddr, addr)
		}
	}
	for len(l.byAddr) >= maxTracked {
		var victim string
		var at time.Time
		first := true
		for addr, e := range l.byAddr {
			if first || e.last.Before(at) {
				victim, at, first = addr, e.last, false
			}
		}
		delete(l.byAddr, victim)
	}
}

// sleepCtx waits d, or less when the client goes away.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
```

Create `internal/adminui/csrf.go`:

```go
package adminui

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// crossSite is what sameOrigin compared when it refused a request. The rule
// is right to refuse a form whose Origin does not name this instance, but a
// bare "another site" leaves the operator of a misconfigured reverse proxy
// with nothing to go on: every form of the instance, the login's included, is
// refused. So the refusal names both sides of the comparison, on the page and
// in the log line (§6, §8).
type crossSite struct {
	// Site is Sec-Fetch-Site when the browser itself marked the request as
	// sent by another site; "" when Origin is what refused it.
	Site string
	// Mode is Sec-Fetch-Mode when a GET was refused for not being a
	// navigation; "" for a POST, and for a GET refused for its destination
	// alone.
	Mode string
	// Dest is Sec-Fetch-Dest when a GET was refused for not being a
	// top-level document (a frame, an embed, an object, an image); "" for a
	// POST, and for a GET refused for its mode alone.
	Dest string
	// Origin is the host the Origin header names; the header as it was sent
	// when it names none ("null", or something unparsable); "" without one.
	Origin string
	// Opaque says that Origin names no host.
	Opaque bool
	// Host is the Host header: the host this instance is reached as.
	Host string
	// Forwarded is the host a trusted reverse proxy says the browser used,
	// "" when no trusted proxy forwards one.
	Forwarded string
}

// String is the refusal in sentences, for the page after "This request came
// from another site: " and for the log line.
func (c crossSite) String() string {
	reached := fmt.Sprintf("this instance is reached as %q", c.Host)
	if c.Forwarded != "" && !strings.EqualFold(c.Forwarded, c.Host) {
		reached += fmt.Sprintf(" and a trusted proxy forwards %q", c.Forwarded)
	}
	switch {
	case c.Site != "":
		// The browser decided this from the page's address and the form's
		// target, which a proxy does not change: the remedy is to use the
		// instance's own pages.
		origin := "no Origin was sent"
		if c.Origin != "" {
			origin = fmt.Sprintf("Origin names %q", c.Origin)
		}
		mode := ""
		switch {
		case c.Mode != "" && c.Dest != "":
			mode = fmt.Sprintf(" with Sec-Fetch-Mode %q and Sec-Fetch-Dest %q, which is not a top-level navigation,", c.Mode, c.Dest)
		case c.Mode != "":
			mode = fmt.Sprintf(" with Sec-Fetch-Mode %q, which is not a navigation,", c.Mode)
		case c.Dest != "":
			mode = fmt.Sprintf(" with Sec-Fetch-Dest %q, which is not a top-level document,", c.Dest)
		}
		return fmt.Sprintf("the browser marked it Sec-Fetch-Site %q%s and %s, while %s. Open the admin UI at its own address and use its own pages.",
			c.Site, mode, origin, reached)
	case c.Opaque:
		return fmt.Sprintf("Origin is %q, which names no site, while %s.", c.Origin, reached)
	default:
		return fmt.Sprintf("Origin names %q while %s. Behind a reverse proxy, pass Host through, or send X-Forwarded-Host and list the proxy in trusted_proxies.",
			c.Origin, reached)
	}
}

// sameOrigin reports whether a POST may reach the UI, and what it compared
// when it may not. It is the admin API's rule (internal/admin's fromATool),
// adapted to a browser being the expected client (§6):
//
//   - Sec-Fetch-Site must be absent, "none" (typed in the address bar, a
//     bookmark) or "same-origin". "same-site" is refused too: a sibling host
//     under the same domain is another origin, and the API refuses it.
//   - Origin, when present, must name this instance. The API refuses any
//     Origin because its callers are tools; a browser sends one on every
//     form POST, its own included, so here it is compared with the host the
//     request was sent to, or with the host a trusted reverse proxy says the
//     browser used (the rule the guides and the request log follow). A proxy
//     that rewrites Host must therefore pass the original on, as
//     X-Forwarded-Host from an address in trusted_proxies.
//
// The UI applies it whole to POSTs. A GET is refused only when it is not a
// top-level navigation (see fromAPage): such a navigation changes nothing and
// is let through, so that a link followed from another site (a wiki, a ticket),
// which SameSite=Strict sends without the cookie, lands signed out and goes
// to the login like any other visit (the review's ruling M4). The form token
// and SameSite=Strict are the other two layers.
func sameOrigin(r *http.Request, trusted guides.Trusted) (crossSite, bool) {
	c := crossSite{Host: r.Host}
	if _, forwarded, ok := strings.Cut(guides.HostFrom(r, trusted), "://"); ok && forwarded != r.Host {
		c.Forwarded = forwarded
	}
	origin := r.Header.Get("Origin")
	u, err := url.Parse(origin)
	switch {
	case origin == "":
	case err != nil || u.Host == "":
		c.Origin, c.Opaque = origin, true
	default:
		c.Origin = u.Host
	}
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "none", "same-origin":
	default:
		c.Site = site
		return c, false
	}
	switch {
	case origin == "":
		return c, true
	case c.Opaque:
		return c, false
	case strings.EqualFold(c.Origin, c.Host), c.Forwarded != "" && strings.EqualFold(c.Origin, c.Forwarded):
		return c, true
	}
	return c, false
}

// fromAPage reports whether a GET may reach the UI, and what was compared
// when it may not. A GET whose Sec-Fetch-Site is "cross-site" or "same-site"
// passes only as a top-level navigation: Sec-Fetch-Mode "navigate" and
// Sec-Fetch-Dest absent or "document". Any other mode (an <img>, a fetch) is
// refused, and so is any other destination ("iframe", "frame", "embed",
// "object" or anything that is not a document), because current browsers
// send Sec-Fetch-Mode "navigate" for a frame too and tell it apart only by
// its destination. From a sibling host such a request carries the
// SameSite=Strict cookie, and a listing with walk=1 reads every sidecar in
// the store whether or not the page can read the answer: frame-ancestors
// 'none' stops a frame's display only after the server has done the work.
// A request from a browser that sends no Sec-Fetch-* headers at all goes
// through (an absent Sec-Fetch-Mode counts as a navigation, as it always
// has), as does a top-level navigation, and reaches the login or the
// operator's page as any visit does. Origin is not compared on a GET: that
// is the POST rule of sameOrigin.
func fromAPage(r *http.Request, trusted guides.Trusted) (crossSite, bool) {
	mode, dest := r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("Sec-Fetch-Dest")
	navigation := mode == "" || mode == "navigate"
	document := dest == "" || dest == "document"
	if navigation && document {
		return crossSite{}, true
	}
	c, _ := sameOrigin(r, trusted)
	if c.Site == "" {
		return c, true
	}
	if !navigation {
		c.Mode = mode
	}
	if !document {
		c.Dest = dest
	}
	return c, false
}

// validToken reports whether a submitted form token is the session's. The
// comparison is constant-time, and an empty session token accepts nothing:
// a request that has no session can never pass by submitting no token.
func validToken(session, submitted string) bool {
	return session != "" && subtle.ConstantTimeCompare([]byte(session), []byte(submitted)) == 1
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/adminui/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/adminui
git commit -m "feat(adminui): the constant-time password authenticator behind an interface, opaque in-memory sessions with the cookie flags of the spec, a per-address rate limiter whose wait never blocks another address, CSRF tokens and the cross-site refusal"
```

---

### Task 5: adminui: the pages and templates, and the dashboard's exported style

Every page of spec §5, one embedded `html/template` each over a shared layout, with the dashboard's CSS: the login page (one field; a wrong password answers 403 with one line and no detail); sign-out (POST only); objects (list by `repo`, `upstream`, `glob`, `limit`, from the index or, with `walk=1`, a store walk; every row a checkbox whose value carries repo, upstream, key and size; "Purge selected", "Invalidate selected", "Purge everything matching", "Invalidate everything matching"); search across repos with the same rows, where "everything matching" becomes an exact-key selection of the matches capped at 5000, so that Confirm acts on exactly what the page listed; the confirmation page, which shows the action, the scope (a selection, a glob, a whole repo sent as `All`), the count the service reports ("5000 or more objects" when capped) and the bytes of a selection, then performs the action on Confirm and shows the result (deleted, invalidated, skipped, partial with the reason), one `Purge` or `Invalidate` per (repo, upstream) with `Keys` for a selection; blobs paged with `after`; events newest first with every upstream's state, breaker, last error and pull budget; cleanup (GET the rules in force and the last pass run from this page since start, POST runs it with the reason `admin` and renders the report); the configuration as `config show` prints it, redacted, in a `<pre>`; the guides index with links to the public `/_guides/`. A service that answers `ErrIndexNotReady` renders a page that says so and offers the walk; a confirmation that meets it re-plans with `walk=1` so the count is shown again before Confirm, then sends `Walk` on the request. `/_admin` redirects to `/_admin/`, which goes to `/` signed in and to the login signed out; HEAD and other methods are 405; every admin page carries `Cache-Control: no-store` and the CSP with `form-action 'self'`; a POSTed form is read up to 8 MiB, enough for 5000 selected keys.

Three dashboard files come with this task because the pages need them: `status.go` carries the `Operator` interface and the `Deps.Operator` hook the UI implements (the page itself reads it in Task 6); `style.go` exports the dashboard's stylesheet (moved out of `page.tmpl` in Task 6) with the top bar and form rules, the two CSPs (`CSP` with `form-action 'none'`, `CSPForms` with `'self'`) and the byte and count formatters; `operator.go` exports the login and logout paths, the token field name, the navigation links and the optional `FormTokens` interface the dashboard's sign-out form uses.

**Files:**
- Replace: `internal/dashboard/status.go`
- Create: `internal/dashboard/style.go`
- Create: `internal/dashboard/operator.go`
- Create: `internal/adminui/ui.go`
- Create: `internal/adminui/login.go`
- Create: `internal/adminui/objects.go`
- Create: `internal/adminui/pages.go`
- Create: `internal/adminui/templates/layout.tmpl`
- Create: `internal/adminui/templates/login.tmpl`
- Create: `internal/adminui/templates/message.tmpl`
- Create: `internal/adminui/templates/notready.tmpl`
- Create: `internal/adminui/templates/objects.tmpl`
- Create: `internal/adminui/templates/search.tmpl`
- Create: `internal/adminui/templates/confirm.tmpl`
- Create: `internal/adminui/templates/result.tmpl`
- Create: `internal/adminui/templates/blobs.tmpl`
- Create: `internal/adminui/templates/events.tmpl`
- Create: `internal/adminui/templates/cleanup.tmpl`
- Create: `internal/adminui/templates/config.tmpl`
- Create: `internal/adminui/templates/guides.tmpl`
- Test: `internal/adminui/harness_test.go`
- Test: `internal/adminui/ui_test.go`
- Test: `internal/adminui/objects_test.go`
- Test: `internal/adminui/pages_test.go`
- Test: `internal/dashboard/style_test.go`

**Interfaces:**
- Consumes: Task 2's `admin.Service`, `PurgeRequest.Keys/Walk`, `InvalidateRequest.Keys/Walk`, `ObjectsQuery`; Task 4's authenticator, sessions, limiter and CSRF; `dashboard.Build`, `dashboard.StatusDoc`; `guides.Registry.List/Render`; `config.(*Config).Show`; `metrics.Events`.
- Produces: `adminui.Deps{Config, Auth, Service, Status func() dashboard.StatusDoc, Guides, Trusted, ClientAddr func(*http.Request) string, Logger, Now, LimiterWait}`, `adminui.New(Deps) *UI`, `(*UI).Handler() http.Handler`, `(*UI).SignedIn(*http.Request) bool`, `(*UI).FormToken(*http.Request) string`; `dashboard.CSS`, `dashboard.CSP`, `dashboard.CSPForms`, `dashboard.HumanBytes`, `dashboard.Count`, `dashboard.LoginPath`, `dashboard.LogoutPath`, `dashboard.TokenField`, `dashboard.NavLink`, `dashboard.OperatorNav()`, `dashboard.FormTokens`.

- [ ] **Step 1: Write the failing tests**

Create `internal/adminui/harness_test.go`:

```go
package adminui

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/glob"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// testPassword is the configured secret of every rig. The tests assert that
// it never reaches a page or a log line.
const testPassword = "correct horse battery staple"

// fakeService is admin.Service over a slice: the UI's tests cover rendering
// and the flows, and the semantics of a purge are the service's own tests'
// (step-3 spec §7). It records every request so that a test can assert what
// the UI asked for.
type fakeService struct {
	mu      sync.Mutex
	ready   bool
	objects []admin.Object
	blobs   []admin.Blob

	queries     []admin.ObjectsQuery
	searches    []string
	purges      []admin.PurgeRequest
	invalidates []admin.InvalidateRequest
	cleanups    []string

	// purgeFailAfter makes a purge stop with an error after deleting that
	// many objects, as the API's partial purge does; 0 never fails.
	purgeFailAfter int
	cleanupErr     error
}

func (f *fakeService) Ready() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ready
}

func (f *fakeService) Objects(ctx context.Context, q admin.ObjectsQuery) (admin.ObjectsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	if q.Repo == "" {
		return admin.ObjectsResult{}, fmt.Errorf("%w: repo is required", admin.ErrInvalid)
	}
	if q.Glob == "[" {
		return admin.ObjectsResult{}, fmt.Errorf("%w: glob %q is malformed", admin.ErrInvalid, q.Glob)
	}
	source, err := f.source(q.Walk)
	if err != nil {
		return admin.ObjectsResult{}, err
	}
	return result(source, f.match(q.Repo, q.Upstream, q.Glob, q.Limit)), nil
}

func (f *fakeService) Search(ctx context.Context, text string, limit int, walk bool) (admin.ObjectsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches = append(f.searches, text)
	source, err := f.source(walk)
	if err != nil {
		return admin.ObjectsResult{}, err
	}
	var out []admin.Object
	for _, o := range f.objects {
		if strings.Contains(o.Key, text) || strings.Contains(o.Name, text) {
			out = append(out, o)
			if limit > 0 && len(out) == limit {
				break
			}
		}
	}
	return result(source, out), nil
}

func (f *fakeService) Blobs(ctx context.Context, after string, limit int, walk bool) (admin.BlobsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	source, err := f.source(walk)
	if err != nil {
		return admin.BlobsResult{}, err
	}
	res := admin.BlobsResult{Source: source, Blobs: []admin.Blob{}}
	for _, b := range f.blobs {
		if b.Hex > after {
			res.Blobs = append(res.Blobs, b)
			if limit > 0 && len(res.Blobs) == limit {
				break
			}
		}
	}
	res.Count = len(res.Blobs)
	return res, nil
}

func (f *fakeService) Purge(ctx context.Context, req admin.PurgeRequest) (admin.PurgeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.purges = append(f.purges, req)
	if !f.ready && !req.Walk {
		return admin.PurgeResult{}, admin.ErrIndexNotReady
	}
	victims := f.selected(req.Repo, req.Upstream, req.Glob, req.All, req.Keys)
	res := admin.PurgeResult{Source: "index", Configured: true}
	for _, o := range victims {
		if f.purgeFailAfter > 0 && res.Deleted == f.purgeFailAfter {
			return res, fmt.Errorf("admin: purge %s/%s/%s: disk on fire", o.Repo, o.Upstream, o.Key)
		}
		f.objects = slices.DeleteFunc(f.objects, func(x admin.Object) bool {
			return x.Repo == o.Repo && x.Upstream == o.Upstream && x.Key == o.Key
		})
		res.Deleted++
		res.Bytes += o.Size
	}
	return res, nil
}

func (f *fakeService) Invalidate(ctx context.Context, req admin.InvalidateRequest) (admin.InvalidateResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.invalidates = append(f.invalidates, req)
	if !f.ready && !req.Walk {
		return admin.InvalidateResult{}, admin.ErrIndexNotReady
	}
	n := len(f.selected(req.Repo, req.Upstream, req.Glob, false, req.Keys))
	return admin.InvalidateResult{Source: "index", Invalidated: n}, nil
}

func (f *fakeService) Cleanup(ctx context.Context, reason string) (admin.CleanupResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleanups = append(f.cleanups, reason)
	if f.cleanupErr != nil {
		return admin.CleanupResult{}, f.cleanupErr
	}
	if !f.ready {
		return admin.CleanupResult{}, admin.ErrIndexNotReady
	}
	return admin.CleanupResult{Cleanup: json.RawMessage(
		`{"reason":"admin","deleted":3,"bytes":4096,"by_rule":{"unused":{"deleted":3,"bytes":4096}},"failed":0}`)}, nil
}

func (f *fakeService) source(walk bool) (string, error) {
	if walk {
		return "store", nil
	}
	if !f.ready {
		return "", admin.ErrIndexNotReady
	}
	return "index", nil
}

func (f *fakeService) match(repo, upstream, pattern string, limit int) []admin.Object {
	var out []admin.Object
	for _, o := range f.objects {
		if o.Repo != repo || (upstream != "" && o.Upstream != upstream) || (pattern != "" && !glob.Match(pattern, o.Key)) {
			continue
		}
		out = append(out, o)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out
}

func (f *fakeService) selected(repo, upstream, pattern string, all bool, keys []string) []admin.Object {
	if len(keys) == 0 {
		return f.match(repo, upstream, pattern, 0)
	}
	var out []admin.Object
	for _, o := range f.match(repo, upstream, "", 0) {
		if slices.Contains(keys, o.Key) {
			out = append(out, o)
		}
	}
	return out
}

func result(source string, objs []admin.Object) admin.ObjectsResult {
	return admin.ObjectsResult{Source: source, Count: len(objs), Objects: append([]admin.Object{}, objs...)}
}

// fakeTemplate is a guide: this package does not import a format.
type fakeTemplate struct{ env string }

func (f fakeTemplate) Env() string   { return f.env }
func (f fakeTemplate) Title() string { return "Use " + f.env }
func (f fakeTemplate) Render(d guides.Data) (guides.Guide, error) {
	return guides.Guide{Purpose: "Point " + f.env + " here."}, nil
}

var testTime = time.Date(2026, 9, 25, 9, 0, 0, 0, time.UTC)

// rig is the UI over a fake service, a fake clock and a log buffer, with its
// limiter's waits recorded rather than slept.
type rig struct {
	t     *testing.T
	ui    *UI
	h     http.Handler
	svc   *fakeService
	clock *clock
	cfg   *config.Config
	logs  *syncBuffer
	mu    sync.Mutex
	waits []time.Duration
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func testObjects() []admin.Object {
	at := testTime.Add(-time.Hour)
	return []admin.Object{
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/numpy-2.1.0.tar.gz", Kind: "file", Name: "numpy", Size: 2 << 20, LastAccess: &at, Hits: 12},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/numpy-2.0.0.tar.gz", Kind: "file", Name: "numpy", Size: 1 << 20, Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: "simple/numpy/", Kind: "page", Name: "numpy", Size: 4096, Hits: 40},
		{Repo: "pypi", Upstream: "mirror", Key: "files/requests-2.32.0.whl", Kind: "file", Name: "requests", Size: 65536},
		{Repo: "tools", Upstream: "up", Key: "bin/tool-1.0", Kind: "file", Size: 1000},
	}
}

func newRig(t *testing.T, build ...func(*Deps)) *rig {
	t.Helper()
	cfg := &config.Config{
		Cleanup: config.Cleanup{MaxSize: config.Size(100 << 30), UnusedDays: 90, At: config.ClockTime{Hour: 3, Minute: 30}},
		Repos: []*config.Repo{
			{Name: "pypi", Format: config.FormatPyPI, UnusedDays: 30, Upstreams: []*config.Upstream{{Name: "pypi.org"}, {Name: "mirror"}}},
			{Name: "tools", Format: config.FormatRaw, UnusedDays: 90, Upstreams: []*config.Upstream{{Name: "up"}}},
		},
		AdminUI: config.AdminUI{PasswordFile: "/etc/kissmirror/admin-password", SessionHours: 12},
	}
	cfg.AdminUI.SetPassword(testPassword)
	reg := guides.New()
	reg.Add(config.FormatPyPI, fakeTemplate{env: "pip"})
	reg.Add(config.FormatPyPI, fakeTemplate{env: "uv"})
	reg.Add(config.FormatRaw, fakeTemplate{env: "curl"})

	g := &rig{t: t, svc: &fakeService{ready: true, objects: testObjects()}, clock: &clock{t: testTime}, cfg: cfg, logs: &syncBuffer{}}
	d := Deps{
		Config:  cfg,
		Service: g.svc,
		Status:  func() dashboard.StatusDoc { return testStatus() },
		Guides:  reg,
		ClientAddr: func(r *http.Request) string {
			host, _, _ := strings.Cut(r.RemoteAddr, ":")
			return host
		},
		Logger:      slog.New(slog.NewTextHandler(g.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:         g.clock.now,
		LimiterWait: 10 * time.Second,
	}
	for _, f := range build {
		f(&d)
	}
	g.ui = New(d)
	g.ui.limiter.sleep = func(ctx context.Context, d time.Duration) error {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.waits = append(g.waits, d)
		return nil
	}
	g.h = g.ui.Handler()
	return g
}

// testStatus is the dashboard document the events and blobs pages read.
func testStatus() dashboard.StatusDoc {
	failed := testTime.Add(-2 * time.Minute)
	remaining := int64(0)
	seen := testTime.Add(-time.Minute)
	return dashboard.StatusDoc{
		Store: dashboard.StoreDoc{Blobs: 4, BlobBytes: 40 << 20, BlobReferences: 9, BlobSavedBytes: 50 << 20},
		Repos: []dashboard.RepoDoc{
			{Name: "pypi", Format: "pypi", Configured: true, Upstreams: []dashboard.UpstreamDoc{
				{Name: "pypi.org", BreakerOpen: true, LastError: "dial tcp: connection refused", LastErrorAt: &failed},
				{Name: "mirror"},
			}},
			{Name: "docker", Format: "oci", Configured: true, Upstreams: []dashboard.UpstreamDoc{
				{Name: "docker.io", RateLimitLimit: 100, RateLimitRemaining: &remaining, RateLimitAt: &seen},
			}},
		},
		Events: []dashboard.EventDoc{
			{Time: testTime.Add(-time.Minute), Level: "warn", Repo: "pypi", Upstream: "pypi.org", Message: "the breaker opened"},
			{Time: testTime.Add(-time.Hour), Level: "info", Message: "the index was rebuilt from the store"},
		},
	}
}

// request is one request to the UI. from is the client's address; a
// session, when given, is sent as the cookie.
type request struct {
	method, target string
	form           url.Values
	session        *http.Cookie
	from           string
	headers        map[string]string
	// host is the Host header, "mirror.test:8080" when empty: a reverse
	// proxy that rewrites it sends another one.
	host string
	// tls makes the request arrive over the listener's own TLS, as
	// net/http marks it with a connection state.
	tls bool
}

func (g *rig) do(q request) *httptest.ResponseRecorder {
	g.t.Helper()
	var r *http.Request
	if q.form != nil {
		r = httptest.NewRequest(q.method, q.target, strings.NewReader(q.form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(q.method, q.target, nil)
	}
	r.Host = "mirror.test:8080"
	if q.host != "" {
		r.Host = q.host
	}
	r.RemoteAddr = "192.0.2.7:51000"
	if q.from != "" {
		r.RemoteAddr = q.from + ":51000"
	}
	if q.tls {
		r.TLS = &tls.ConnectionState{}
	}
	if q.session != nil {
		r.AddCookie(q.session)
	}
	for k, v := range q.headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	return w
}

func (g *rig) get(target string, s *http.Cookie) *httptest.ResponseRecorder {
	g.t.Helper()
	return g.do(request{method: http.MethodGet, target: target, session: s})
}

func (g *rig) post(target string, s *http.Cookie, form url.Values) *httptest.ResponseRecorder {
	g.t.Helper()
	return g.do(request{method: http.MethodPost, target: target, session: s, form: form})
}

// signIn signs in and returns the session cookie and the form token, the
// latter read off a page the way a browser would find it.
func (g *rig) signIn() (*http.Cookie, string) {
	g.t.Helper()
	w := g.post("/_admin/login", nil, url.Values{"password": {testPassword}})
	if w.Code != http.StatusSeeOther {
		g.t.Fatalf("sign-in: status %d: %s", w.Code, w.Body.String())
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			cookie = c
		}
	}
	if cookie == nil {
		g.t.Fatal("sign-in set no session cookie")
	}
	page := g.get("/_admin/events", cookie)
	token := tokenOf(page.Body.String())
	if token == "" {
		g.t.Fatalf("no form token on a signed-in page:\n%s", page.Body.String())
	}
	return cookie, token
}

var tokenRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func tokenOf(body string) string {
	if m := tokenRE.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func (g *rig) recordedWaits() []time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Duration{}, g.waits...)
}

// wantPage checks what every page of the UI must be: HTML under the
// signed-in CSP, never cached, with no script and nothing external (§5).
func wantPage(t *testing.T, w *httptest.ResponseRecorder, status int) string {
	t.Helper()
	if w.Code != status {
		t.Fatalf("status %d, want %d:\n%s", w.Code, status, w.Body.String())
	}
	h := w.Header()
	if ct := h.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
	if csp := h.Get("Content-Security-Policy"); csp != dashboard.CSPForms {
		t.Errorf("content security policy %q, want %q", csp, dashboard.CSPForms)
	}
	if cc := h.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("cache control %q", cc)
	}
	body := w.Body.String()
	wantNoScript(t, body)
	return body
}

var srcHrefRE = regexp.MustCompile(`(?:src|href|action)="([^"]*)"`)

func wantNoScript(t *testing.T, body string) {
	t.Helper()
	lower := strings.ToLower(body)
	for _, bad := range []string{"<script", "javascript:", "@import", "url(", "<img", "<iframe", "<link", " on"} {
		if bad == " on" {
			if regexp.MustCompile(`<[^>]+\son[a-z]+=`).MatchString(lower) {
				t.Errorf("the page has an inline event handler")
			}
			continue
		}
		if strings.Contains(lower, bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
	for _, m := range srcHrefRE.FindAllStringSubmatch(body, -1) {
		if strings.HasPrefix(m[1], "http://") || strings.HasPrefix(m[1], "https://") || strings.HasPrefix(m[1], "//") {
			t.Errorf("the page refers to %q", m[1])
		}
	}
	if strings.Contains(body, testPassword) {
		t.Error("the page contains the password")
	}
}
```

Create `internal/adminui/ui_test.go`:

```go
package adminui

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// operatorPages are the GET pages of §5 that need a session.
var operatorPages = []string{
	"/_admin/objects", "/_admin/objects?repo=pypi", "/_admin/search", "/_admin/search?q=numpy",
	"/_admin/blobs", "/_admin/events", "/_admin/cleanup", "/_admin/config", "/_admin/guides",
}

func TestSignedOutPagesRedirectToTheLogin(t *testing.T) {
	g := newRig(t)
	if w := g.get("/_admin", nil); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/_admin/" {
		t.Errorf("GET /_admin: status %d, location %q", w.Code, w.Header().Get("Location"))
	}
	for _, p := range append(operatorPages, "/_admin/") {
		w := g.get(p, nil)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_admin/login" {
			t.Errorf("GET %s signed out: status %d, location %q", p, w.Code, w.Header().Get("Location"))
		}
		if csp := w.Header().Get("Content-Security-Policy"); csp == "" {
			t.Errorf("GET %s: the redirect carries no CSP", p)
		}
	}
}

// The confirmation and sign-out exist only for a session: signed out they
// are not there at all (§5).
func TestSignedOutConfirmAndLogoutAreNotFound(t *testing.T) {
	g := newRig(t)
	for _, p := range []string{"/_admin/confirm", "/_admin/logout"} {
		for _, m := range []string{http.MethodGet, http.MethodPost} {
			w := g.do(request{method: m, target: p, form: url.Values{"do": {"purge-matching"}, "repo": {"pypi"}}})
			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s signed out: status %d", m, p, w.Code)
			}
		}
	}
}

func TestEveryPageSignedIn(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	for _, p := range operatorPages {
		body := wantPage(t, g.get(p, s), http.StatusOK)
		for _, link := range dashboard.OperatorNav() {
			if !strings.Contains(body, `href="`+link.URL+`"`) {
				t.Errorf("GET %s: the top bar has no link to %s", p, link.URL)
			}
		}
		if !strings.Contains(body, `action="`+dashboard.LogoutPath+`"`) {
			t.Errorf("GET %s: no sign-out form", p)
		}
		// Every POST form carries the session's token.
		forms := strings.Count(body, `method="post"`)
		if n := strings.Count(body, `name="csrf" value="`+token+`"`); n != forms || forms == 0 {
			t.Errorf("GET %s: %d POST forms, %d carry the token", p, forms, n)
		}
	}
}

func TestLoginPage(t *testing.T) {
	g := newRig(t)
	body := wantPage(t, g.get("/_admin/login", nil), http.StatusOK)
	if n := strings.Count(body, "<input"); n != 1 || !strings.Contains(body, `type="password"`) {
		t.Errorf("the login form has %d inputs, want the password alone:\n%s", n, body)
	}
	if strings.Contains(body, "username") || strings.Contains(body, dashboard.LogoutPath) {
		t.Error("the login page has a username field or a sign-out form")
	}
	// Signed in, the login page is the dashboard.
	s, _ := g.signIn()
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		w := g.do(request{method: m, target: "/_admin/login", session: s, form: url.Values{}})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
			t.Errorf("%s /_admin/login signed in: status %d, location %q", m, w.Code, w.Header().Get("Location"))
		}
	}
}

func TestWrongPasswordSaysNoMore(t *testing.T) {
	g := newRig(t)
	w := g.post("/_admin/login", nil, url.Values{"password": {"hunter2-wrong"}})
	body := wantPage(t, w, http.StatusForbidden)
	if !strings.Contains(body, "The password was not accepted.") {
		t.Errorf("the refusal line is missing:\n%s", body)
	}
	if strings.Contains(body, "hunter2-wrong") {
		t.Error("the page repeats the submitted password")
	}
	if len(w.Result().Cookies()) != 0 {
		t.Error("a refused sign-in set a cookie")
	}
	logs := g.logs.String()
	if strings.Contains(logs, "hunter2-wrong") || strings.Contains(logs, testPassword) {
		t.Errorf("a password reached the log:\n%s", logs)
	}
	if !strings.Contains(logs, "192.0.2.7") {
		t.Errorf("the refusal is not logged with the address:\n%s", logs)
	}
}

// The cookie is Secure when the request arrived over TLS: the listener's
// own, or a trusted reverse proxy's that says so in X-Forwarded-Proto (§6).
// The same header from anyone else is a stranger's claim and changes nothing.
func TestSessionCookieFlags(t *testing.T) {
	proxy := func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	https := map[string]string{"X-Forwarded-Proto": "https"}
	for _, tc := range []struct {
		name    string
		tls     bool
		from    string
		headers map[string]string
		secure  bool
		signOut bool
	}{
		{name: "plain HTTP"},
		{name: "the listener's TLS", tls: true, secure: true},
		{name: "a trusted proxy forwarding https", from: "192.0.2.1", headers: https, secure: true, signOut: true},
		{name: "an untrusted peer claiming https", from: "198.51.100.9", headers: https},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, func(d *Deps) { d.Trusted = proxy })
			w := g.do(request{method: http.MethodPost, target: "/_admin/login", tls: tc.tls, from: tc.from, headers: tc.headers,
				form: url.Values{"password": {testPassword}}})
			if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
				t.Fatalf("sign-in: status %d, location %q", w.Code, w.Header().Get("Location"))
			}
			raw := w.Header().Get("Set-Cookie")
			c := w.Result().Cookies()[0]
			if c.Name != "kissmirror_admin" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" {
				t.Errorf("cookie %q: want kissmirror_admin, HttpOnly, SameSite=Strict, Path=/", raw)
			}
			if c.Secure != tc.secure {
				t.Errorf("cookie %q has Secure %v, want %v", raw, c.Secure, tc.secure)
			}
			// A browser session: no lifetime, so that closing the browser ends it.
			if strings.Contains(raw, "Max-Age") || strings.Contains(raw, "Expires") {
				t.Errorf("cookie %q has a lifetime", raw)
			}
			if strings.Contains(raw, testPassword) {
				t.Error("the cookie carries the password")
			}
			if !tc.signOut {
				return
			}
			// The cookie that clears the session on sign-out follows the
			// same rule, so that the browser replaces the Secure one.
			page := g.do(request{method: http.MethodGet, target: "/_admin/events", session: c, from: tc.from, headers: tc.headers})
			token := tokenOf(page.Body.String())
			if token == "" {
				t.Fatalf("no form token on a signed-in page:\n%s", page.Body.String())
			}
			w = g.do(request{method: http.MethodPost, target: "/_admin/logout", session: c, from: tc.from, headers: tc.headers,
				form: url.Values{"csrf": {token}}})
			cleared := w.Result().Cookies()
			if w.Code != http.StatusSeeOther || len(cleared) != 1 || cleared[0].MaxAge >= 0 || cleared[0].Secure != tc.secure {
				t.Errorf("sign-out: status %d, cookie %q; want a clearing cookie with Secure %v", w.Code, w.Header().Get("Set-Cookie"), tc.secure)
			}
		})
	}
}

// A sign-in that did not arrive over TLS sent the password in clear: the UI
// logs it and records the event once per instance, not once per attempt,
// whether the password was right or wrong (§4). A sign-in that arrived over
// TLS, the listener's or a trusted proxy's, records nothing.
func TestPlainHTTPSignInIsRecordedOnce(t *testing.T) {
	proxy := func(remote string) bool { return strings.HasPrefix(remote, "192.0.2.1:") }
	warning := `level=WARN msg="` + dashboard.AdminUIPlainHTTP + `"`
	for _, tc := range []struct {
		name    string
		tls     bool
		from    string
		headers map[string]string
		warned  bool
	}{
		{name: "plain HTTP", warned: true},
		{name: "a trusted proxy forwarding https", from: "192.0.2.1", headers: map[string]string{"X-Forwarded-Proto": "https"}},
		{name: "the listener's TLS", tls: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := metrics.NewEvents()
			g := newRig(t, func(d *Deps) { d.Trusted = proxy; d.Events = events })
			for _, pw := range []string{"not the password", testPassword} {
				g.do(request{method: http.MethodPost, target: "/_admin/login", tls: tc.tls, from: tc.from, headers: tc.headers,
					form: url.Values{"password": {pw}}})
			}
			recent := events.Recent()
			logs := g.logs.String()
			warns := strings.Count(logs, dashboard.AdminUIPlainHTTP)
			if !tc.warned {
				if len(recent) != 0 || warns != 0 {
					t.Fatalf("recorded: events %+v, %d warnings in the log:\n%s", recent, warns, logs)
				}
				return
			}
			if len(recent) != 1 || recent[0].Level != "warn" || recent[0].Message != dashboard.AdminUIPlainHTTP {
				t.Fatalf("events: %+v", recent)
			}
			if warns != 1 || !strings.Contains(logs, warning) {
				t.Fatalf("%d warnings in the log, want one at WARN:\n%s", warns, logs)
			}
			if strings.Contains(logs, testPassword) {
				t.Error("the log carries the password")
			}
		})
	}
	// Without an event ring the log line is still written.
	g := newRig(t)
	g.post("/_admin/login", nil, url.Values{"password": {testPassword}})
	if !strings.Contains(g.logs.String(), warning) {
		t.Errorf("no warning in the log without an event ring:\n%s", g.logs.String())
	}
}

func TestSignOut(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	// Sign-out is a POST, and a POST needs the token.
	if w := g.get("/_admin/logout", s); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /_admin/logout signed in: status %d", w.Code)
	}
	if w := g.post("/_admin/logout", s, url.Values{}); w.Code != http.StatusForbidden {
		t.Errorf("sign-out without the token: status %d", w.Code)
	}
	w := g.post("/_admin/logout", s, url.Values{"csrf": {token}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("sign-out: status %d, location %q", w.Code, w.Header().Get("Location"))
	}
	cleared := w.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != cookieName || cleared[0].MaxAge >= 0 {
		t.Errorf("sign-out does not clear the cookie: %v", w.Header().Get("Set-Cookie"))
	}
	// The old cookie is worth nothing now, on the server.
	if w := g.get("/_admin/events", s); w.Code != http.StatusSeeOther {
		t.Errorf("a signed-out cookie still opens a page: status %d", w.Code)
	}
	if g.ui.SignedIn(withCookie(s)) {
		t.Error("SignedIn is true after sign-out")
	}
}

func withCookie(c *http.Cookie) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}

func TestSignedIn(t *testing.T) {
	g := newRig(t)
	if g.ui.SignedIn(withCookie(nil)) {
		t.Error("a request without a cookie is signed in")
	}
	if g.ui.SignedIn(withCookie(&http.Cookie{Name: cookieName, Value: "forged"})) {
		t.Error("a forged cookie is signed in")
	}
	s, token := g.signIn()
	if !g.ui.SignedIn(withCookie(s)) {
		t.Error("a session is not signed in")
	}
	if got := g.ui.FormToken(withCookie(s)); got != token {
		t.Errorf("FormToken = %q, want the session's %q", got, token)
	}
	if got := g.ui.FormToken(withCookie(nil)); got != "" {
		t.Errorf("FormToken without a session = %q", got)
	}
	// The dashboard asks on every refresh; that is not activity (§6).
	for range 5 {
		g.clock.advance(3 * time.Hour)
		g.ui.SignedIn(withCookie(s))
	}
	if g.ui.SignedIn(withCookie(s)) {
		t.Error("dashboard refreshes kept an idle session alive")
	}
}

// session_hours is the idle limit (§4, §6).
func TestSessionHoursIsTheIdleLimit(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Config.AdminUI.SessionHours = 1 })
	s, _ := g.signIn()
	g.clock.advance(50 * time.Minute)
	if w := g.get("/_admin/events", s); w.Code != http.StatusOK {
		t.Fatalf("inside the idle limit: status %d", w.Code)
	}
	g.clock.advance(61 * time.Minute)
	if w := g.get("/_admin/events", s); w.Code != http.StatusSeeOther {
		t.Fatalf("past the idle limit: status %d", w.Code)
	}
}

// Five wrong passwords make the sixth attempt wait; the right password after
// that still succeeds, and resets the count (§6, acceptance 3).
func TestSignInRateLimit(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.LimiterWait = 3 * time.Second })
	for i := range failureLimit {
		if w := g.post("/_admin/login", nil, url.Values{"password": {"wrong"}}); w.Code != http.StatusForbidden {
			t.Fatalf("wrong password %d: status %d", i+1, w.Code)
		}
	}
	if w := g.recordedWaits(); len(w) != 0 {
		t.Fatalf("the first five attempts waited: %v", w)
	}
	if w := g.post("/_admin/login", nil, url.Values{"password": {"wrong"}}); w.Code != http.StatusForbidden {
		t.Fatalf("sixth attempt: status %d", w.Code)
	}
	if w := g.recordedWaits(); len(w) != 1 || w[0] != 3*time.Second {
		t.Fatalf("the sixth attempt waited %v, want the configured 3s", w)
	}
	// Another address is not slowed down.
	if w := g.do(request{method: http.MethodPost, target: "/_admin/login", from: "198.51.100.4", form: url.Values{"password": {"wrong"}}}); w.Code != http.StatusForbidden {
		t.Fatalf("another address: status %d", w.Code)
	}
	if w := g.recordedWaits(); len(w) != 1 {
		t.Fatalf("another address waited: %v", w)
	}
	// The right password, after its wait, succeeds and resets the count.
	if w := g.post("/_admin/login", nil, url.Values{"password": {testPassword}}); w.Code != http.StatusSeeOther {
		t.Fatalf("the right password after the limit: status %d", w.Code)
	}
	if w := g.recordedWaits(); len(w) != 2 {
		t.Fatalf("the right password did not wait its turn: %v", w)
	}
	g.post("/_admin/login", nil, url.Values{"password": {"wrong"}})
	if w := g.recordedWaits(); len(w) != 2 {
		t.Fatalf("the count was not reset by the success: %v", w)
	}
}

// Past a handful of attempts queued from one address, the next one is
// answered at once with 429 rather than parked.
func TestSignInQueueIsBounded(t *testing.T) {
	g := newRig(t)
	for range failureLimit {
		g.post("/_admin/login", nil, url.Values{"password": {"wrong"}})
	}
	// The recorded sleep returns at once, so the clock has to stand still
	// for the queue to fill: every attempt below reserves the next slot.
	for range maxQueued {
		g.post("/_admin/login", nil, url.Values{"password": {"wrong"}})
	}
	w := g.post("/_admin/login", nil, url.Values{"password": {testPassword}})
	body := wantPage(t, w, http.StatusTooManyRequests)
	if !strings.Contains(body, "Too many attempts") {
		t.Errorf("the 429 page does not say why:\n%s", body)
	}
}

func TestCrossSiteRequestsAreRefusedWithOrWithoutTheCookie(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	for _, cookie := range []*http.Cookie{nil, s} {
		for _, h := range []map[string]string{
			{"Origin": "http://evil.test"},
			{"Sec-Fetch-Site": "cross-site"},
		} {
			w := g.do(request{method: http.MethodPost, target: "/_admin/confirm", session: cookie, headers: h,
				form: url.Values{"csrf": {token}, "do": {"purge-matching"}, "repo": {"pypi"}, "step": {"perform"}}})
			wantPage(t, w, http.StatusForbidden)
		}
	}
	// A cross-site GET is not refused by its headers: it arrives without the
	// cookie and is sent to the login (TestCrossSiteGetIsSentToTheLogin).
	if len(g.svc.purges) != 0 {
		t.Errorf("a cross-site request reached the service: %v", g.svc.purges)
	}
	// The instance's own form, as a browser sends it, passes.
	w := g.do(request{method: http.MethodPost, target: "/_admin/logout", session: s, form: url.Values{"csrf": {token}},
		headers: map[string]string{"Origin": "http://mirror.test:8080", "Sec-Fetch-Site": "same-origin"}})
	if w.Code != http.StatusSeeOther {
		t.Errorf("a same-origin form was refused: status %d", w.Code)
	}
}

func TestPostWithoutAValidTokenIsRefused(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	_, other := g.signIn() // another session's token is a stale one here
	for _, token := range []string{"", other, "forged"} {
		w := g.post("/_admin/confirm", s, url.Values{"csrf": {token}, "do": {"purge-matching"}, "repo": {"pypi"}, "step": {"perform"}})
		wantPage(t, w, http.StatusForbidden)
		w = g.post("/_admin/cleanup", s, url.Values{"csrf": {token}})
		wantPage(t, w, http.StatusForbidden)
	}
	if len(g.svc.purges) != 0 || len(g.svc.cleanups) != 0 {
		t.Error("a request without the token reached the service")
	}
}

func TestMethods(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodHead, http.MethodOptions} {
		for _, cookie := range []*http.Cookie{nil, s} {
			w := g.do(request{method: m, target: "/_admin/objects?repo=pypi", session: cookie})
			if w.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s: status %d", m, w.Code)
			}
		}
	}
	// A GET page is not a POST target: nothing changes on a page that
	// only shows.
	for _, p := range []string{"/_admin/objects", "/_admin/events", "/_admin/config"} {
		if w := g.post(p, s, url.Values{}); w.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s: status %d", p, w.Code)
		}
	}
	// And the confirmation takes no GET.
	if w := g.get("/_admin/confirm", s); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /_admin/confirm signed in: status %d", w.Code)
	}
}

func TestUnknownPath(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	for _, cookie := range []*http.Cookie{nil, s} {
		wantPage(t, g.get("/_admin/nothing", cookie), http.StatusNotFound)
	}
}

// Without a password the UI does not exist (§4): every path is 404, and no
// request is signed in.
func TestWithoutAPasswordThereIsNoUI(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Config.AdminUI = config.AdminUI{} })
	for _, p := range []string{"/_admin/login", "/_admin/", "/_admin/objects"} {
		if w := g.get(p, nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s without a password: status %d", p, w.Code)
		}
	}
	if w := g.post("/_admin/login", nil, url.Values{"password": {""}}); w.Code != http.StatusNotFound {
		t.Errorf("an empty password against no password: status %d", w.Code)
	}
	if g.ui.SignedIn(withCookie(&http.Cookie{Name: cookieName, Value: "x"})) {
		t.Error("signed in without a UI")
	}
}

// Deps.Auth replaces the password check: the seam for the later user store.
func TestAnotherAuthenticator(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Auth = PasswordAuthenticator("from-the-user-store") })
	if w := g.post("/_admin/login", nil, url.Values{"password": {testPassword}}); w.Code != http.StatusForbidden {
		t.Errorf("the configured password still works with another authenticator: status %d", w.Code)
	}
	if w := g.post("/_admin/login", nil, url.Values{"password": {"from-the-user-store"}}); w.Code != http.StatusSeeOther {
		t.Errorf("the authenticator's password: status %d", w.Code)
	}
}

// A form larger than any the pages can produce is refused before it is read
// whole; a malformed one is a 400.
func TestFormBounds(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	big := url.Values{"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "sel": {strings.Repeat("x", maxFormBytes)}}
	wantPage(t, g.post("/_admin/confirm", s, big), http.StatusRequestEntityTooLarge)
	r := httptest.NewRequest(http.MethodPost, "/_admin/confirm", strings.NewReader("csrf=%zz"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.AddCookie(s)
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	wantPage(t, w, http.StatusBadRequest)
}

// A reverse proxy that rewrites Host and sends no X-Forwarded-Host makes
// every form of the instance look cross-site: the browser's Origin names the
// proxy's host, the request names the backend's. The rule is right to refuse
// it, and the refusal must say what was compared and what to change, on the
// page and in the log (§6, §8).
func TestCrossSiteRefusalNamesBothHostsAndTheRemedy(t *testing.T) {
	g := newRig(t)
	w := g.do(request{method: http.MethodPost, target: "/_admin/login", host: "kissmirror:8080",
		headers: map[string]string{"Origin": "https://front.example", "Sec-Fetch-Site": "same-origin"},
		form:    url.Values{"password": {testPassword}}})
	body := wantPage(t, w, http.StatusForbidden)
	for _, want := range []string{"front.example", "kissmirror:8080", "X-Forwarded-Host", "trusted_proxies"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal does not name %q:\n%s", want, body)
		}
	}
	logs := g.logs.String()
	for _, want := range []string{"origin=front.example", "host=kissmirror:8080"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log line does not carry %q:\n%s", want, logs)
		}
	}
	// A refusal by Sec-Fetch-Site alone says that no Origin was sent.
	w = g.do(request{method: http.MethodPost, target: "/_admin/login", host: "kissmirror:8080",
		headers: map[string]string{"Sec-Fetch-Site": "cross-site"}, form: url.Values{"password": {testPassword}}})
	body = wantPage(t, w, http.StatusForbidden)
	for _, want := range []string{"cross-site", "no Origin", "kissmirror:8080"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal by Sec-Fetch-Site does not say %q:\n%s", want, body)
		}
	}
}

// A refusal is rendered for a request that may have been forged, so it must
// not carry the session's form token: the cross-site refusal and the method
// refusal have no top bar and no sign-out form.
func TestRefusalsDoNotCarryTheFormToken(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	w := g.do(request{method: http.MethodPost, target: "/_admin/confirm", session: s,
		headers: map[string]string{"Sec-Fetch-Site": "same-site"},
		form:    url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}}})
	body := wantPage(t, w, http.StatusForbidden)
	if strings.Contains(body, `value="`+token+`"`) {
		t.Errorf("the cross-site refusal carries the session's token:\n%s", body)
	}
	for _, m := range []string{http.MethodPut, http.MethodPost} {
		w = g.do(request{method: m, target: "/_admin/events", session: s, form: url.Values{"csrf": {token}}})
		body = wantPage(t, w, http.StatusMethodNotAllowed)
		if strings.Contains(body, `value="`+token+`"`) {
			t.Errorf("%s refused: the page carries the session's token:\n%s", m, body)
		}
	}
}

// A cross-site GET navigation is a link followed from another site (a wiki,
// a ticket). SameSite=Strict keeps the cookie off it, so it reaches the UI
// signed out and is sent to the login like any signed-out visit; a POST is
// refused by its headers (§6), and so is a GET that is not a navigation
// (TestNonNavigationGetFromAnotherSiteIsRefused).
func TestCrossSiteGetIsSentToTheLogin(t *testing.T) {
	g := newRig(t)
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "cross-site"},
		{"Origin": "http://wiki.example"},
		{"Sec-Fetch-Site": "cross-site", "Origin": "http://wiki.example"},
	} {
		w := g.do(request{method: http.MethodGet, target: "/_admin/objects", headers: h})
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/_admin/login" {
			t.Errorf("a cross-site GET %v: status %d, location %q", h, w.Code, w.Header().Get("Location"))
		}
		w = g.do(request{method: http.MethodPost, target: "/_admin/login", headers: h, form: url.Values{"password": {testPassword}}})
		wantPage(t, w, http.StatusForbidden)
	}
	wantPage(t, g.do(request{method: http.MethodGet, target: "/_admin/login",
		headers: map[string]string{"Sec-Fetch-Site": "cross-site"}}), http.StatusOK)
}

// A GET from another site that is not a top-level navigation (an <img>, a
// fetch, a frame) is refused: from a sibling host it carries the
// SameSite=Strict cookie, and a walk costs the instance a read of every
// sidecar whether or not the page can read the answer. Current browsers send
// Sec-Fetch-Mode "navigate" for a frame too, with Sec-Fetch-Dest "iframe" or
// "frame", so the destination is what tells a frame from a followed link. A
// top-level navigation (Sec-Fetch-Dest "document" or absent), or a request
// from a browser that sends no fetch metadata, goes through.
func TestNonNavigationGetFromAnotherSiteIsRefused(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	const target = "/_admin/objects?repo=pypi&walk=1"
	for _, h := range []map[string]string{
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors"},
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "frame"},
	} {
		w := g.do(request{method: http.MethodGet, target: target, session: s, headers: h})
		body := wantPage(t, w, http.StatusForbidden)
		// The refusal names what refused it: the destination of a frame, the
		// mode of anything else.
		named := h["Sec-Fetch-Mode"]
		if d := h["Sec-Fetch-Dest"]; d != "" {
			named = d
		}
		if !strings.Contains(body, named) {
			t.Errorf("%v: the refusal does not name %q:\n%s", h, named, body)
		}
		if strings.Contains(body, `value="`+token+`"`) {
			t.Errorf("%v: the refusal carries the session's token", h)
		}
	}
	if len(g.svc.queries) != 0 {
		t.Fatalf("a subresource or a frame from another site reached the service: %v", g.svc.queries)
	}
	served := []map[string]string{
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate"},
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"},
		{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "no-cors"},
		{},
	}
	for _, h := range served {
		wantPage(t, g.do(request{method: http.MethodGet, target: target, session: s, headers: h}), http.StatusOK)
	}
	if len(g.svc.queries) != len(served) {
		t.Errorf("the navigations reached the service %d times, want %d", len(g.svc.queries), len(served))
	}
}
```

Create `internal/adminui/objects_test.go`:

```go
package adminui

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
)

func TestObjectsListsARepo(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&upstream=pypi.org&glob=files/*", s), http.StatusOK)
	for _, want := range []string{
		"files/numpy-2.1.0.tar.gz", "files/numpy-2.0.0.tar.gz", // the rows
		"2.0 MiB", "1.0 MiB", // sizes
		"pypi.org", // the upstream
		testTime.Add(-time.Hour).Format(time.RFC3339), // the last access
		"Purge selected", "Invalidate selected", "Purge everything matching", "Invalidate everything matching",
		`name="sel"`, "from the index",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the objects page does not contain %q", want)
		}
	}
	if strings.Contains(body, "simple/numpy/") || strings.Contains(body, "requests") {
		t.Error("the glob and the upstream were not applied")
	}
	q := g.svc.queries[len(g.svc.queries)-1]
	if q != (admin.ObjectsQuery{Repo: "pypi", Upstream: "pypi.org", Glob: "files/*", Limit: defaultLimit}) {
		t.Errorf("the service was asked %+v", q)
	}
}

// Without a repo there is nothing to list: the page offers the repos.
func TestObjectsWithoutARepoOffersThem(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects", s), http.StatusOK)
	for _, want := range []string{`href="/_admin/objects?repo=pypi"`, `href="/_admin/objects?repo=tools"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the repo picker has no %s", want)
		}
	}
	if len(g.svc.queries) != 0 {
		t.Error("the service was asked for a listing without a repo")
	}
}

// Every list is bounded: 200 rows by default, at most 5000 (§5).
func TestObjectsLimit(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	wantPage(t, g.get("/_admin/objects?repo=pypi&limit=5000", s), http.StatusOK)
	if q := g.svc.queries[len(g.svc.queries)-1]; q.Limit != 5000 {
		t.Errorf("limit 5000 was asked as %d", q.Limit)
	}
	for _, bad := range []string{"5001", "0", "-1", "all"} {
		body := wantPage(t, g.get("/_admin/objects?repo=pypi&limit="+bad, s), http.StatusBadRequest)
		if !strings.Contains(body, "5000") {
			t.Errorf("limit %s: the page does not say the bound:\n%s", bad, body)
		}
	}
	if n := len(g.svc.queries); n != 1 {
		t.Errorf("an out-of-range limit reached the service (%d queries)", n)
	}
	// A listing that fills its limit says there may be more.
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&limit=2", s), http.StatusOK)
	if !strings.Contains(body, "limit") || !strings.Contains(body, "may be more") {
		t.Errorf("a full page does not say there may be more:\n%s", body)
	}
}

// While the index rebuilds, the page says so and offers the walk (§5).
func TestObjectsWhileTheIndexRebuilds(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	g.svc.ready = false
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&glob=files/*", s), http.StatusServiceUnavailable)
	if !strings.Contains(body, "rebuilt") {
		t.Errorf("the page does not say the index is being rebuilt:\n%s", body)
	}
	walk := regexp.MustCompile(`href="([^"]*walk=1[^"]*)"`).FindStringSubmatch(body)
	if walk == nil {
		t.Fatalf("no walk offered:\n%s", body)
	}
	u, err := url.Parse(html.UnescapeString(walk[1]))
	if err != nil || u.Path != "/_admin/objects" || u.Query().Get("repo") != "pypi" || u.Query().Get("glob") != "files/*" {
		t.Fatalf("the walk link %q does not repeat the listing", walk[1])
	}
	body = wantPage(t, g.get(u.String(), s), http.StatusOK)
	if !strings.Contains(body, "a walk of the store") || !strings.Contains(body, "files/numpy-2.1.0.tar.gz") {
		t.Errorf("the walked listing:\n%s", body)
	}
	if q := g.svc.queries[len(g.svc.queries)-1]; !q.Walk {
		t.Error("the walk was not asked of the service")
	}
}

// A request the service calls invalid is a 400 with its message, without
// the package's prefix.
func TestObjectsInvalidRequest(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects?repo=pypi&glob=[", s), http.StatusBadRequest)
	if !strings.Contains(body, "glob &#34;[&#34; is malformed") || strings.Contains(body, "admin: invalid request") {
		t.Errorf("the service's message:\n%s", body)
	}
}

// A key is upstream data: it is escaped like anything else.
func TestObjectsEscapeWhatTheyShow(t *testing.T) {
	g := newRig(t)
	g.svc.objects = append(g.svc.objects, admin.Object{Repo: "tools", Upstream: "up", Key: `bin/<script>alert(1)</script>`, Kind: "file"})
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/objects?repo=tools", s), http.StatusOK)
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("the key is missing or unescaped:\n%s", body)
	}
}

func TestSearchAcrossRepos(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/search", s), http.StatusOK)
	if !strings.Contains(body, `name="q"`) || len(g.svc.searches) != 0 {
		t.Error("the empty search page is not a form alone")
	}
	body = wantPage(t, g.get("/_admin/search?q=numpy", s), http.StatusOK)
	for _, want := range []string{"files/numpy-2.1.0.tar.gz", "simple/numpy/", "Purge selected", "Invalidate everything matching"} {
		if !strings.Contains(body, want) {
			t.Errorf("the search page does not contain %q", want)
		}
	}
	if strings.Contains(body, "requests-2.32.0") {
		t.Error("the search shows what it does not match")
	}
	g.svc.ready = false
	body = wantPage(t, g.get("/_admin/search?q=numpy", s), http.StatusServiceUnavailable)
	if !strings.Contains(body, "walk=1") {
		t.Errorf("the search offers no walk while the index rebuilds:\n%s", body)
	}
}

// selection is the checkbox values of the objects a test picks off a page.
func selection(t *testing.T, body string, keys ...string) []string {
	t.Helper()
	var out []string
	for _, m := range regexp.MustCompile(`name="sel" value="([^"]+)"`).FindAllStringSubmatch(body, -1) {
		v := html.UnescapeString(m[1])
		q, err := url.ParseQuery(v)
		if err != nil {
			t.Fatalf("checkbox value %q: %v", v, err)
		}
		if slices.Contains(keys, q.Get("key")) {
			out = append(out, v)
		}
	}
	if len(out) != len(keys) {
		t.Fatalf("found %d of the checkboxes of %v", len(out), keys)
	}
	return out
}

// hiddenForm is the form of the confirmation page, as the browser would
// submit it with its Confirm button.
func hiddenForm(t *testing.T, body string) url.Values {
	t.Helper()
	out := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(body, -1) {
		out.Add(m[1], html.UnescapeString(m[2]))
	}
	if out.Get("step") != "perform" {
		t.Fatalf("the confirmation page has no Confirm form:\n%s", body)
	}
	return out
}

// The two-step flow for a selection: the list posts to the confirmation, the
// confirmation shows the action, the repo, the keys and the count, and only
// its Confirm performs (§5).
func TestConfirmPurgeASelection(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	list := wantPage(t, g.get("/_admin/objects?repo=pypi", s), http.StatusOK)
	sel := selection(t, list, "files/numpy-2.0.0.tar.gz", "files/requests-2.32.0.whl")

	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"}, "sel": sel,
	}), http.StatusOK)
	for _, want := range []string{"Purge", "2 objects", "pypi", "files/numpy-2.0.0.tar.gz", "files/requests-2.32.0.whl", "1.1 MiB", ">Confirm<", ">Back<"} {
		if !strings.Contains(body, want) {
			t.Errorf("the confirmation page does not contain %q:\n%s", want, body)
		}
	}
	if len(g.svc.purges) != 0 {
		t.Fatal("the confirmation page purged before Confirm")
	}

	form := hiddenForm(t, body)
	res := wantPage(t, g.post("/_admin/confirm", s, form), http.StatusOK)
	// One request per (repo, upstream): the two keys live under two
	// upstreams, and a key is named exactly within its own.
	want := []admin.PurgeRequest{
		{Repo: "pypi", Upstream: "pypi.org", Keys: []string{"files/numpy-2.0.0.tar.gz"}},
		{Repo: "pypi", Upstream: "mirror", Keys: []string{"files/requests-2.32.0.whl"}},
	}
	if fmt.Sprint(g.svc.purges) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
	if !strings.Contains(res, "Deleted 2 objects") {
		t.Errorf("the result page:\n%s", res)
	}
}

// An object that went between the listing and the Confirm is reported as
// skipped, not as a failure: the selection asked for it to be gone.
func TestConfirmReportsSkippedObjects(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	sel := selection(t, g.get("/_admin/objects?repo=pypi", s).Body.String(), "files/numpy-2.0.0.tar.gz", "files/numpy-2.1.0.tar.gz")
	body := g.post("/_admin/confirm", s, url.Values{"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"}, "sel": sel}).Body.String()
	form := hiddenForm(t, body)
	g.svc.objects = slices.DeleteFunc(g.svc.objects, func(o admin.Object) bool { return o.Key == "files/numpy-2.0.0.tar.gz" })
	res := wantPage(t, g.post("/_admin/confirm", s, form), http.StatusOK)
	if !strings.Contains(res, "Deleted 1 object") || !strings.Contains(res, "1 skipped") {
		t.Errorf("the result page:\n%s", res)
	}
}

// A glob: the confirmation shows the count the service reports and the
// bytes, and Confirm sends the glob, not a list of keys.
func TestConfirmPurgeAGlob(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}, "upstream": {"pypi.org"}, "glob": {"files/*"},
	}), http.StatusOK)
	for _, want := range []string{"files/*", "pypi.org", "2 objects", "3.0 MiB"} {
		if !strings.Contains(body, want) {
			t.Errorf("the confirmation page does not contain %q:\n%s", want, body)
		}
	}
	if q := g.svc.queries[len(g.svc.queries)-1]; q.Limit != countCap || q.Glob != "files/*" || q.Upstream != "pypi.org" {
		t.Errorf("the count was asked as %+v", q)
	}
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "pypi", Upstream: "pypi.org", Glob: "files/*"}
	if len(g.svc.purges) != 1 || fmt.Sprint(g.svc.purges[0]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
}

// No glob is the whole repo, which is spelled out on the page and sent as
// "all", never as an empty pattern (the API's rule).
func TestConfirmPurgeAWholeRepo(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"},
	}), http.StatusOK)
	if !strings.Contains(body, "every object of repo") || !strings.Contains(body, "4 objects") {
		t.Errorf("the whole-repo confirmation:\n%s", body)
	}
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "pypi", All: true}
	if len(g.svc.purges) != 1 || fmt.Sprint(g.svc.purges[0]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
	if !strings.Contains(res, "Deleted 4 objects") {
		t.Errorf("the result page:\n%s", res)
	}
}

// The count is bounded like every listing: past 5000 the page says "5000 or
// more" and does not pretend to know the bytes.
func TestConfirmCountIsCapped(t *testing.T) {
	g := newRig(t)
	for i := range countCap + 1 {
		g.svc.objects = append(g.svc.objects, admin.Object{Repo: "tools", Upstream: "up", Key: fmt.Sprintf("bulk/%05d", i), Size: 1})
	}
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"invalidate-matching"}, "from": {"objects"}, "repo": {"tools"}, "glob": {"bulk/*"},
	}), http.StatusOK)
	if !strings.Contains(body, "5000 or more objects") {
		t.Errorf("a capped count:\n%s", body)
	}
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.InvalidateRequest{Repo: "tools", Glob: "bulk/*"}
	if len(g.svc.invalidates) != 1 || fmt.Sprint(g.svc.invalidates[0]) != fmt.Sprint(want) {
		t.Errorf("invalidates %+v, want %+v", g.svc.invalidates, want)
	}
}

func TestConfirmInvalidateASelection(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	sel := selection(t, g.get("/_admin/objects?repo=tools", s).Body.String(), "bin/tool-1.0")
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"invalidate-selected"}, "from": {"objects"}, "repo": {"tools"}, "sel": sel,
	}), http.StatusOK)
	if !strings.Contains(body, "Invalidate") || !strings.Contains(body, "1 object") {
		t.Errorf("the confirmation page:\n%s", body)
	}
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.InvalidateRequest{Repo: "tools", Upstream: "up", Keys: []string{"bin/tool-1.0"}}
	if len(g.svc.invalidates) != 1 || fmt.Sprint(g.svc.invalidates[0]) != fmt.Sprint(want) {
		t.Errorf("invalidates %+v, want %+v", g.svc.invalidates, want)
	}
	if !strings.Contains(res, "Invalidated 1 object") {
		t.Errorf("the result page:\n%s", res)
	}
}

// "Everything matching" a search is not a glob: the confirmation turns the
// search's matches into a selection, so that Confirm acts on exactly what
// the page showed.
func TestConfirmEverythingASearchMatches(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-matching"}, "from": {"search"}, "q": {"numpy"},
	}), http.StatusOK)
	if !strings.Contains(body, "3 objects") || !strings.Contains(body, "numpy") {
		t.Errorf("the confirmation page:\n%s", body)
	}
	form := hiddenForm(t, body)
	if len(form["sel"]) != 3 {
		t.Fatalf("the confirmation carries %d keys, want the 3 matches", len(form["sel"]))
	}
	wantPage(t, g.post("/_admin/confirm", s, form), http.StatusOK)
	want := []admin.PurgeRequest{{Repo: "pypi", Upstream: "pypi.org", Keys: []string{"files/numpy-2.1.0.tar.gz", "files/numpy-2.0.0.tar.gz", "simple/numpy/"}}}
	if fmt.Sprint(g.svc.purges) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
}

func TestConfirmWithNothingSelected(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"},
	}), http.StatusBadRequest)
	if !strings.Contains(body, "Nothing was selected") {
		t.Errorf("an empty selection:\n%s", body)
	}
	for _, bad := range []url.Values{
		{"do": {"format-disk"}, "from": {"objects"}, "repo": {"pypi"}},
		{"do": {"purge-matching"}, "from": {"objects"}},
		{"do": {"purge-selected"}, "from": {"objects"}, "repo": {"pypi"}, "sel": {"%zz"}},
	} {
		bad.Set("csrf", token)
		wantPage(t, g.post("/_admin/confirm", s, bad), http.StatusBadRequest)
	}
	if len(g.svc.purges) != 0 {
		t.Error("an invalid confirmation reached the service")
	}
}

// A selection is bounded like the listings it comes from.
func TestConfirmSelectionIsBounded(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	form := url.Values{"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"tools"}}
	for i := range countCap + 1 {
		form.Add("sel", url.Values{"repo": {"tools"}, "upstream": {"up"}, "key": {fmt.Sprintf("k%d", i)}}.Encode())
	}
	body := wantPage(t, g.post("/_admin/confirm", s, form), http.StatusBadRequest)
	if !strings.Contains(body, "5000") {
		t.Errorf("an oversized selection:\n%s", body)
	}
}

// A purge that stops half way says how much is already gone and why it
// stopped, as the API does (§5).
func TestConfirmPartialPurge(t *testing.T) {
	g := newRig(t)
	g.svc.purgeFailAfter = 1
	s, token := g.signIn()
	body := g.post("/_admin/confirm", s, url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}, "glob": {"files/*"}}).Body.String()
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusInternalServerError)
	for _, want := range []string{"Deleted 1 object", "stopped", "disk on fire"} {
		if !strings.Contains(res, want) {
			t.Errorf("the partial result does not contain %q:\n%s", want, res)
		}
	}
}

// The index can start rebuilding between the confirmation and Confirm: the
// action is refused with the page that says so, and that page offers the
// same action over a walk of the store (§5), counted again before Confirm.
func TestConfirmWhileTheIndexRebuilds(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	ask := url.Values{"csrf": {token}, "do": {"purge-matching"}, "from": {"objects"}, "repo": {"pypi"}, "glob": {"files/*"}}
	body := g.post("/_admin/confirm", s, ask).Body.String()
	g.svc.ready = false
	res := wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusServiceUnavailable)
	if !strings.Contains(res, "rebuilt") {
		t.Errorf("the refusal:\n%s", res)
	}
	if len(g.svc.purges) != 1 || g.svc.purges[0].Walk {
		t.Fatalf("purges %+v, want one over the index", g.svc.purges)
	}

	// The count asked while it rebuilds says so too, and offers the walk.
	res = wantPage(t, g.post("/_admin/confirm", s, ask), http.StatusServiceUnavailable)
	walk := walkForm(t, res)
	if walk.Get("walk") != "1" || walk.Get("glob") != "files/*" || walk.Get("step") != "" {
		t.Fatalf("the walk offer posts %v", walk)
	}
	body = wantPage(t, g.post("/_admin/confirm", s, walk), http.StatusOK)
	if !strings.Contains(body, "a walk of the store") || !strings.Contains(body, "3 objects") {
		t.Errorf("the walked confirmation:\n%s", body)
	}
	if q := g.svc.queries[len(g.svc.queries)-1]; !q.Walk {
		t.Error("the count did not walk the store")
	}
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "pypi", Glob: "files/*", Walk: true}
	if len(g.svc.purges) != 2 || fmt.Sprint(g.svc.purges[1]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v last", g.svc.purges, want)
	}
}

// A selection made from a walked listing is purged over a walk too.
func TestConfirmASelectionFromAWalk(t *testing.T) {
	g := newRig(t)
	g.svc.ready = false
	s, token := g.signIn()
	list := wantPage(t, g.get("/_admin/objects?repo=tools&walk=1", s), http.StatusOK)
	if !strings.Contains(list, `<input type="hidden" name="walk" value="1">`) {
		t.Fatalf("the walked listing's actions do not carry the walk:\n%s", list)
	}
	body := wantPage(t, g.post("/_admin/confirm", s, url.Values{
		"csrf": {token}, "do": {"purge-selected"}, "from": {"objects"}, "repo": {"tools"}, "walk": {"1"},
		"sel": selection(t, list, "bin/tool-1.0"),
	}), http.StatusOK)
	wantPage(t, g.post("/_admin/confirm", s, hiddenForm(t, body)), http.StatusOK)
	want := admin.PurgeRequest{Repo: "tools", Upstream: "up", Keys: []string{"bin/tool-1.0"}, Walk: true}
	if len(g.svc.purges) != 1 || fmt.Sprint(g.svc.purges[0]) != fmt.Sprint(want) {
		t.Errorf("purges %+v, want %+v", g.svc.purges, want)
	}
}

// walkForm is the not-ready page's form, as the browser would post it.
func walkForm(t *testing.T, body string) url.Values {
	t.Helper()
	i := strings.Index(body, `action="/_admin/confirm"`)
	if i < 0 {
		t.Fatalf("no walk offered:\n%s", body)
	}
	out := url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(body[i:], -1) {
		out.Add(m[1], html.UnescapeString(m[2]))
	}
	return out
}
```

Create `internal/adminui/pages_test.go`:

```go
package adminui

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/dashboard"
)

func TestBlobsPage(t *testing.T) {
	g := newRig(t)
	for i := range 5 {
		g.svc.blobs = append(g.svc.blobs, admin.Blob{Hex: fmt.Sprintf("%064x", i+1), Size: int64(i+1) << 20, References: int64(i + 1)})
	}
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/blobs?limit=2", s), http.StatusOK)
	for _, want := range []string{
		"4 blobs", "40.0 MiB", "50.0 MiB saved", // the dedup figures on top
		fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2), "2.0 MiB",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the blobs page does not contain %q", want)
		}
	}
	if strings.Contains(body, fmt.Sprintf("%064x", 3)) {
		t.Error("the page is not bounded by its limit")
	}
	// A full page links to the next one, after its last digest.
	next := "/_admin/blobs?after=" + fmt.Sprintf("%064x", 2) + "&amp;limit=2"
	if !strings.Contains(body, next) {
		t.Fatalf("no link to the next page %q:\n%s", next, body)
	}
	body = wantPage(t, g.get("/_admin/blobs?after="+fmt.Sprintf("%064x", 4)+"&limit=2", s), http.StatusOK)
	if !strings.Contains(body, fmt.Sprintf("%064x", 5)) || strings.Contains(body, "after="+fmt.Sprintf("%064x", 5)) {
		t.Errorf("the last page:\n%s", body)
	}
	g.svc.ready = false
	body = wantPage(t, g.get("/_admin/blobs", s), http.StatusServiceUnavailable)
	if !strings.Contains(body, "walk=1") {
		t.Errorf("the blobs page offers no walk while the index rebuilds:\n%s", body)
	}
}

func TestEventsPage(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/events", s), http.StatusOK)
	breaker, rebuilt := strings.Index(body, "the breaker opened"), strings.Index(body, "the index was rebuilt")
	if breaker < 0 || rebuilt < 0 || breaker > rebuilt {
		t.Errorf("the events are not all there, newest first:\n%s", body)
	}
	for _, want := range []string{
		"pypi.org", "breaker open", "dial tcp: connection refused",
		testTime.Add(-2 * time.Minute).Format(time.RFC3339), // when the error was
		"mirror", "docker.io", "pull budget 0 of 100",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the events page does not contain %q", want)
		}
	}
}

func TestCleanupPage(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	body := wantPage(t, g.get("/_admin/cleanup", s), http.StatusOK)
	for _, want := range []string{"100 GiB", "90", "03:30", "pypi", "30", "Run cleanup now", "No cleanup has been run from this page"} {
		if !strings.Contains(body, want) {
			t.Errorf("the cleanup page does not contain %q", want)
		}
	}
	if len(g.svc.cleanups) != 0 {
		t.Fatal("a GET ran a cleanup")
	}
	body = wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusOK)
	if len(g.svc.cleanups) != 1 || g.svc.cleanups[0] != "admin" {
		t.Fatalf("cleanups %v, want one with the API's reason", g.svc.cleanups)
	}
	for _, want := range []string{"<dl", "<dt>deleted</dt>", "<dd>3</dd>", "by_rule.unused.bytes", "4096"} {
		if !strings.Contains(body, want) {
			t.Errorf("the report does not contain %q:\n%s", want, body)
		}
	}
	// The last report stays on the page.
	body = wantPage(t, g.get("/_admin/cleanup", s), http.StatusOK)
	if !strings.Contains(body, "by_rule.unused.bytes") || !strings.Contains(body, testTime.Format(time.RFC3339)) {
		t.Errorf("the last report is not shown:\n%s", body)
	}
}

func TestCleanupRefusals(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	g.svc.ready = false
	body := wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusServiceUnavailable)
	if !strings.Contains(body, "rebuilt") {
		t.Errorf("a cleanup while the index rebuilds:\n%s", body)
	}
	g.svc.cleanupErr = errors.New("admin: a cleanup pass is already running")
	body = wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusInternalServerError)
	if !strings.Contains(body, "already running") {
		t.Errorf("a refused cleanup:\n%s", body)
	}
}

// An instance without a cleanup worker answers the API's 503, not a 500:
// it is a state of the instance, not a failure (the review's M3).
func TestCleanupWithoutAWorkerIsUnavailable(t *testing.T) {
	g := newRig(t)
	s, token := g.signIn()
	g.svc.cleanupErr = fmt.Errorf("%w: this instance runs no cleanup", admin.ErrUnavailable)
	body := wantPage(t, g.post("/_admin/cleanup", s, url.Values{"csrf": {token}}), http.StatusServiceUnavailable)
	if !strings.Contains(body, "this instance runs no cleanup") || strings.Contains(body, "admin: unavailable") {
		t.Errorf("the page does not say the sentence alone:\n%s", body)
	}
	if got := statusOf(g.svc.cleanupErr); got != http.StatusServiceUnavailable {
		t.Errorf("statusOf = %d, want 503", got)
	}
}

func TestConfigPage(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/config", s), http.StatusOK)
	if !strings.Contains(body, "<pre>") || !strings.Contains(body, "pypi:") || !strings.Contains(body, "max_size: 100GiB") {
		t.Errorf("the configuration page:\n%s", body)
	}
}

func TestGuidesPage(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	body := wantPage(t, g.get("/_admin/guides", s), http.StatusOK)
	for _, want := range []string{
		`href="/_guides/pypi/pip"`, `href="/_guides/pypi/uv"`, `href="/_guides/tools/curl"`, `href="/_guides/"`,
		`id="repo-pypi"`, "Use pip", "http://mirror.test:8080",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the guides page does not contain %q", want)
		}
	}
}

// A UI without a status document or guides still renders its pages: an
// instance that is starting shows what it has.
func TestPagesWithoutOptionalDeps(t *testing.T) {
	g := newRig(t, func(d *Deps) { d.Status, d.Guides = nil, nil })
	s, _ := g.signIn()
	for _, p := range []string{"/_admin/events", "/_admin/blobs", "/_admin/guides", "/_admin/objects"} {
		wantPage(t, g.get(p, s), http.StatusOK)
	}
}

// The signed-in pages use the dashboard's own stylesheet (§5).
func TestPagesUseTheDashboardStyle(t *testing.T) {
	g := newRig(t)
	s, _ := g.signIn()
	for _, p := range []string{"/_admin/login", "/_admin/events"} {
		cookie := s
		if p == "/_admin/login" {
			cookie = nil
		}
		body := g.get(p, cookie).Body.String()
		if !strings.Contains(body, strings.TrimSpace(dashboard.CSS)[:80]) {
			t.Errorf("%s does not carry the dashboard's CSS", p)
		}
	}
}
```

Create `internal/dashboard/style_test.go`:

```go
package dashboard

import (
	"strings"
	"testing"
)

// The two policies differ in form-action alone: the signed-in pages and the
// login page post their forms to this instance, and the public page posts
// nothing anywhere (step-3 spec §5).
func TestTheTwoPoliciesDifferInFormActionAlone(t *testing.T) {
	if !strings.Contains(CSP, "form-action 'none'") || !strings.Contains(CSPForms, "form-action 'self'") {
		t.Fatalf("CSP %q, CSPForms %q", CSP, CSPForms)
	}
	if strings.Replace(CSPForms, "form-action 'self'", "form-action 'none'", 1) != CSP {
		t.Errorf("the policies differ beyond form-action:\n%s\n%s", CSP, CSPForms)
	}
	for _, want := range []string{"default-src 'none'", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(CSPForms, want) {
			t.Errorf("CSPForms lacks %q", want)
		}
	}
}

// The stylesheet is shared with the admin UI, so it carries the same
// promise as the page: nothing fetched from anywhere, and both themes.
func TestTheStylesheetFetchesNothing(t *testing.T) {
	for _, bad := range []string{"@import", "url(", "</style"} {
		if strings.Contains(strings.ToLower(CSS), bad) {
			t.Errorf("the stylesheet contains %q", bad)
		}
	}
	for _, want := range []string{"prefers-color-scheme: dark", "nav.topbar"} {
		if !strings.Contains(CSS, want) {
			t.Errorf("the stylesheet lacks %q", want)
		}
	}
}

func TestOperatorNav(t *testing.T) {
	var names []string
	for _, l := range OperatorNav() {
		if !strings.HasPrefix(l.URL, "/_admin/") {
			t.Errorf("%s links outside the admin UI: %s", l.Name, l.URL)
		}
		names = append(names, l.Name)
	}
	// The order of the step-3 spec §5's top bar; sign out is a form, not a link.
	if got := strings.Join(names, ","); got != "objects,search,blobs,events,cleanup,configuration,guides" {
		t.Errorf("top bar %s", got)
	}
	// A caller may not change the list for everyone else.
	OperatorNav()[0].URL = "/elsewhere"
	if OperatorNav()[0].URL == "/elsewhere" {
		t.Error("OperatorNav returns a shared slice")
	}
}

func TestExportedFormatters(t *testing.T) {
	if HumanBytes(3<<30) != "3.0 GiB" || Count(1234567) != "1 234 567" {
		t.Errorf("HumanBytes %q, Count %q", HumanBytes(3<<30), Count(1234567))
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/adminui/ ./internal/dashboard/`
Expected: the adminui handler tests and `dashboard/style_test.go` do not build: `New`, `Deps`, `dashboard.CSS`, `CSPForms` and `OperatorNav` are undefined.

- [ ] **Step 3: Write the implementation**

Replace `internal/dashboard/status.go`:

```go
// Package dashboard is the read-only face of a running instance (spec
// §11.3): the JSON document of /_status, which `kissmirror admin status`
// prints, and the one server-rendered page at /.
//
// # Nothing here queries the index
//
// The page and the document are anonymous-reachable and refresh every 30
// seconds, so a figure that costs a SQL query would let any client decide how
// much work the database does. Everything expensive — per-repo sizes, the
// hourly series, the ten most downloaded packages — comes from a Snapshot the
// aggregates worker refreshes on its own schedule; what is free comes live
// (the engine's own state, the event ring). A request
// that arrives before the first snapshot renders the live half and says the
// figures are not in yet.
//
// # Every change of state goes elsewhere
//
// Nothing in this package writes anything. Purging, invalidating and cleaning
// up are the admin listener's, on loopback (spec §11.1).
package dashboard

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/workers"
)

// StatusVersion is the "v" of the /_status document. It is the promise this
// package makes to whatever reads it — `admin status`, a script, a later
// release's own tooling — and it changes only when a field's meaning does.
const StatusVersion = 1

// HourlyWindow is how many hourly rows the 24-hour figures and the sparklines
// cover (spec §11.3).
const HourlyWindow = 24

// Source is where the figures that cost a query come from: the aggregates
// worker publishes one Snapshot every 30 seconds and this package reads the
// last one published (spec §10, §11.3).
//
// It is workers.Snapshotter under this package's own name. The interface
// belongs to the consumer, but the producer already declares exactly it, and
// two names for one method set would only invite them to drift; the alias
// keeps the dashboard's vocabulary and the workers' single definition. A nil
// Source, and a Snapshot from a worker that has not run a pass yet, are both
// "no figures in yet".
type Source = workers.Snapshotter

// Snapshot and RepoFigures are the workers' types, named here so that the
// rest of this package — and its tests — do not have to spell the producer's
// package on every line. Reading one repo out of a snapshot is the workers'
// FiguresOf, for the same reason the types are theirs: they build the
// snapshot and carry figures over between passes with that function, and two
// copies of "find the repo, or the zero value" would be two answers to one
// question.
type (
	Snapshot    = workers.Snapshot
	RepoFigures = workers.RepoFigures
	HourPoint   = workers.HourPoint
)

// Statuser is the engine as this package reads it: what is downloading and
// how the upstreams are doing (cache.Engine.Status).
type Statuser interface {
	Status() cache.Status
}

// Deps are what the document and the page are built from. Source, Engine,
// Events, Tallies, Guides and IndexReady may all be nil: an instance that is
// still starting renders what it has.
type Deps struct {
	Config *config.Config
	Source Source
	Engine Statuser
	Events *metrics.Events
	// Tallies are the live per-repo counters, the same ones /_metrics reads.
	// The document adds what they hold beyond the snapshot's flushed mark to
	// the stored figures, so that /_status and /_metrics agree at every
	// instant; without them the document lags by up to a flush period.
	Tallies *metrics.Tallies
	Guides  *guides.Registry
	// IndexReady is the live answer (index.Late.Ready), which is exact,
	// where the snapshot's own flag is as of the last pass. The page says
	// "index rebuilding", so it must not be up to thirty seconds late.
	IndexReady func() bool
	// Trusted says which peers may set X-Forwarded-* (`trusted_proxies`).
	// The page renders the guide snippets with the host it yields, exactly
	// as /_guides/ does.
	Trusted guides.Trusted
	// Started is when the process began serving; Now is the clock.
	Started time.Time
	Now     func() time.Time

	// Operator says whether a request carries a signed-in operator (step-3
	// spec §5): the page then renders its signed-in variant. Nil: no admin UI.
	Operator Operator
}

// Operator is what the dashboard asks about a request's session; the admin
// UI implements it. The dashboard never sees the session itself.
type Operator interface {
	SignedIn(r *http.Request) bool
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// StatusDoc is the /_status document (spec §11.3). Its shape is the contract
// of StatusVersion.
type StatusDoc struct {
	V             int       `json:"v"`
	Version       string    `json:"version"`
	StartedAt     time.Time `json:"started_at"`
	UptimeSeconds float64   `json:"uptime_seconds"`
	// IndexReady is false while the index is being rebuilt: listings are
	// empty and the figures below are the last ones the workers published.
	IndexReady bool `json:"index_ready"`
	// LowDisk says that what is not held is proxied, not cached (spec §10).
	LowDisk           bool       `json:"low_disk"`
	DownloadsInFlight int        `json:"downloads_in_flight"`
	Store             StoreDoc   `json:"store"`
	FiguresAt         *time.Time `json:"figures_at"` // null before the first snapshot
	Repos             []RepoDoc  `json:"repos"`
	Events            []EventDoc `json:"events"`
}

// StoreDoc is the header's store line: size against max_size, free disk.
//
// Bytes counts every blob of the shared tree once; each repo's bytes count it
// once per reference (OCI spec §6.1), so the repos add up to more than the
// store by BlobSavedBytes. The four blob figures were added in step 2 under
// the same version: fields added, none renamed.
type StoreDoc struct {
	Bytes          int64  `json:"bytes"`
	MaxBytes       int64  `json:"max_bytes"` // 0 means no limit
	DiskFreeBytes  uint64 `json:"disk_free_bytes"`
	DiskTotalBytes uint64 `json:"disk_total_bytes"`
	// Blobs and BlobBytes are the shared tree's blobs and their bytes counted
	// once, BlobReferences how many (repo, upstream) references they have,
	// and BlobSavedBytes what dedup saves: the sum over blobs of
	// (references - 1) * size (OCI spec §9).
	Blobs          int64 `json:"blobs"`
	BlobBytes      int64 `json:"blob_bytes"`
	BlobReferences int64 `json:"blob_references"`
	BlobSavedBytes int64 `json:"blob_saved_bytes"`
}

// RepoDoc is one repo of the document.
type RepoDoc struct {
	Name   string `json:"name"`
	Format string `json:"format"`
	// Configured is false for a repo whose objects are still in the store
	// although it has left the configuration: its files take room, and an
	// operator has to be able to see that before wondering where the disk
	// went (spec §11.2's purge of an unconfigured repo).
	Configured        bool          `json:"configured"`
	DownloadsInFlight int           `json:"downloads_in_flight"`
	Upstreams         []UpstreamDoc `json:"upstreams"`
	Bytes             int64         `json:"bytes"`
	Objects           int64         `json:"objects"`
	Packages          int64         `json:"packages"`
	Day               CountersDoc   `json:"day"`
	Total             CountersDoc   `json:"total"`
	TopPackages       []PackageDoc  `json:"top_packages"`
	Hourly            []HourDoc     `json:"hourly"`
	// Platforms is the platforms of the image manifests the repo holds, with
	// how many carry each (OCI spec §8). It is absent from a repo that holds
	// none, which is every repo of another format.
	Platforms map[string]int64 `json:"platforms,omitempty"`
}

// UpstreamDoc is one upstream's state. LastError carries the message the
// upstream client kept, which never holds a credential or a query string
// (spec §11.5).
type UpstreamDoc struct {
	Name        string     `json:"name"`
	BreakerOpen bool       `json:"breaker_open"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
	// The pull budget the upstream last announced (Docker Hub's
	// ratelimit-limit and ratelimit-remaining, OCI spec §7.3) and when it
	// was seen. All three are absent while the upstream has sent none.
	// What remains is a pointer so that a spent budget reads 0 rather than
	// vanishing with the zero value: it is the figure an operator looks for.
	RateLimitLimit     int64      `json:"ratelimit_limit,omitempty"`
	RateLimitRemaining *int64     `json:"ratelimit_remaining,omitempty"`
	RateLimitAt        *time.Time `json:"ratelimit_at,omitempty"`
}

// CountersDoc is one period's counters, with the two figures §11.3 asks for
// that are not stored: the hit ratio and the bytes saved.
type CountersDoc struct {
	ClientRequests    int64 `json:"client_requests"`
	Hits              int64 `json:"hits"`
	Misses            int64 `json:"misses"`
	Stale             int64 `json:"stale"`
	NotFound          int64 `json:"not_found"`
	Passthrough       int64 `json:"passthrough"`
	Denied            int64 `json:"denied"`
	Errors            int64 `json:"errors"`
	UpstreamRequests  int64 `json:"upstream_requests"`
	UpstreamErrors    int64 `json:"upstream_errors"`
	BytesFromCache    int64 `json:"bytes_from_cache"`
	BytesFromUpstream int64 `json:"bytes_from_upstream"`
	BytesFetched      int64 `json:"bytes_fetched"`
	// HitRatio is hits over the requests that could have been hits — hits,
	// misses and stale. A 404 or a denied name is not a cache failure, so it
	// does not count against the ratio. -1 means "nothing to divide".
	HitRatio float64 `json:"hit_ratio"`
	// BytesSaved is what was served from the cache instead of being fetched
	// again: the bytes that never crossed the egress link.
	BytesSaved int64 `json:"bytes_saved"`
}

// PackageDoc is one of the ten most downloaded packages.
type PackageDoc struct {
	Name string `json:"name"`
	Hits int64  `json:"hits"`
}

// HourDoc is one point of the 24-hour history.
type HourDoc struct {
	Hour           int64   `json:"hour"` // the Unix hour
	ClientRequests int64   `json:"client_requests"`
	Hits           int64   `json:"hits"`
	HitRatio       float64 `json:"hit_ratio"`
}

// EventDoc is one line of the event ring (spec §11.3).
type EventDoc struct {
	Time     time.Time `json:"time"`
	Level    string    `json:"level"`
	Repo     string    `json:"repo,omitempty"`
	Upstream string    `json:"upstream,omitempty"`
	Message  string    `json:"message"`
}

// Build assembles the document. It never fails: a missing piece is a zero
// field, because an operator looking at a half-started instance needs the
// half that works, not an error page.
func Build(d Deps) StatusDoc {
	now := d.now()
	var snap *Snapshot
	if d.Source != nil {
		snap = d.Source.Snapshot()
	}

	doc := StatusDoc{
		V: StatusVersion, Version: buildinfo.Version,
		StartedAt: d.Started.UTC(), IndexReady: d.IndexReady == nil || d.IndexReady(),
	}
	if !d.Started.IsZero() {
		doc.UptimeSeconds = now.Sub(d.Started).Seconds()
	}
	if snap != nil {
		at := snap.At.UTC()
		doc.FiguresAt = &at
		doc.Store.Bytes = snap.Bytes
		doc.Store.MaxBytes = snap.MaxBytes
		doc.Store.DiskFreeBytes, doc.Store.DiskTotalBytes = snap.Disk.FreeBytes, snap.Disk.TotalBytes
		doc.Store.Blobs, doc.Store.BlobBytes = snap.Blobs.Blobs, snap.Blobs.Bytes
		doc.Store.BlobReferences, doc.Store.BlobSavedBytes = snap.Blobs.References, snap.Blobs.SavedBytes
		if d.IndexReady == nil {
			doc.IndexReady = snap.IndexReady
		}
	}
	if doc.Store.MaxBytes == 0 && d.Config != nil {
		// Before the first pass the limit still comes from the
		// configuration: it is the one header figure that needs no query.
		doc.Store.MaxBytes = int64(d.Config.Cleanup.MaxSize)
	}

	var status cache.Status
	if d.Engine != nil {
		status = d.Engine.Status()
	}
	doc.LowDisk = status.LowDisk
	byRepo := make(map[string]cache.RepoStatus, len(status.Repos))
	for _, r := range status.Repos {
		byRepo[r.Name] = r
		doc.DownloadsInFlight += r.DownloadsInFlight
	}

	// The configuration is the list of repos, so that a repo that has never
	// held an object still appears — with zeroes, which is the answer to
	// "why is nothing being cached?". A repo that has left the configuration
	// but still holds objects follows, so that the room it takes is visible.
	var live map[string]metrics.Counts
	if d.Tallies != nil {
		live = d.Tallies.Snapshot()
	}
	seen := map[string]bool{}
	for _, repo := range reposOf(d, status, snap) {
		seen[repo.Name] = true
		doc.Repos = append(doc.Repos, repoDoc(repo, workers.FiguresOf(snap, repo.Name), byRepo[repo.Name], sinceFlush(live, snap, repo.Name)))
	}
	if snap != nil {
		for _, rf := range snap.Repos {
			if seen[rf.Repo] {
				continue
			}
			doc.Repos = append(doc.Repos, repoDoc(repoSummary{Name: rf.Repo}, rf, cache.RepoStatus{}, sinceFlush(live, snap, rf.Repo)))
		}
	}

	if d.Events != nil {
		for _, e := range d.Events.Recent() {
			doc.Events = append(doc.Events, EventDoc{
				Time: e.Time.UTC(), Level: e.Level, Repo: e.Repo, Upstream: e.Upstream, Message: e.Message,
			})
		}
	}
	return doc
}

// repoSummary is what the document iterates over: the configured repos, or
// the engine's or the snapshot's list when there is no configuration (a
// test, or an instance whose configuration named none).
type repoSummary struct {
	Name, Format string
	Configured   bool
}

func reposOf(d Deps, status cache.Status, snap *Snapshot) []repoSummary {
	if d.Config != nil {
		out := make([]repoSummary, 0, len(d.Config.Repos))
		for _, r := range d.Config.Repos {
			out = append(out, repoSummary{Name: r.Name, Format: r.Format, Configured: true})
		}
		return out
	}
	out := make([]repoSummary, 0, len(status.Repos))
	for _, r := range status.Repos {
		out = append(out, repoSummary{Name: r.Name, Format: r.Format, Configured: true})
	}
	return out
}

// sinceFlush is what a repo has counted since the last statistics flush: the
// live tallies minus the mark the snapshot was built against.
//
// The mark is the flush, not the snapshot: the stored rows are behind the
// tallies by however long ago the last flush was, and subtracting a mark
// taken at the aggregates pass would leave that period missing — the bug this
// replaces. The aggregates pass reads the rows and the mark under one lock,
// so the two always describe the same moment.
//
// Clamped at zero: a flush can land between the tallies and the snapshot
// pointer being read here, and a negative figure on a dashboard is worse than
// a figure that is a second stale.
func sinceFlush(live map[string]metrics.Counts, snap *Snapshot, repo string) index.Counters {
	if live == nil {
		return index.Counters{}
	}
	c := index.Counters(live[repo])
	if snap != nil {
		c.Sub(index.Counters(snap.Flushed[repo]))
	}
	c.ClampZero()
	return c
}

// repoDoc assembles one repo from its four sources: the configuration (name
// and format), the snapshot (everything that costs a query), the engine (what
// is happening right now) and the traffic counted since the last flush, which
// is added to the periods the flush has not reached yet.
func repoDoc(repo repoSummary, rf RepoFigures, st cache.RepoStatus, since index.Counters) RepoDoc {
	day, total := rf.Window, rf.Totals
	day.Add(since)
	total.Add(since)
	rd := RepoDoc{
		Name: repo.Name, Format: repo.Format, Configured: repo.Configured,
		Bytes: rf.Bytes, Objects: rf.Objects, Packages: rf.Packages,
		Day:   counters(day),
		Total: counters(total),
		// The snapshot's map is shared by every reader and never written
		// after it is published, so the document may hold it as it is.
		Platforms: rf.Platforms,
	}
	if st.Name != "" {
		rd.DownloadsInFlight = st.DownloadsInFlight
		if rd.Format == "" {
			rd.Format = st.Format
		}
		for _, up := range st.Upstreams {
			ud := UpstreamDoc{Name: up.Name, BreakerOpen: up.BreakerOpen, LastError: up.LastError}
			if !up.LastErrorAt.IsZero() {
				at := up.LastErrorAt.UTC()
				ud.LastErrorAt = &at
			}
			if up.RateLimit != 0 {
				remaining, at := up.RateRemaining, up.RateLimitAt.UTC()
				ud.RateLimitLimit, ud.RateLimitRemaining, ud.RateLimitAt = up.RateLimit, &remaining, &at
			}
			rd.Upstreams = append(rd.Upstreams, ud)
		}
	}
	for _, p := range rf.Top {
		rd.TopPackages = append(rd.TopPackages, PackageDoc{Name: p.Name, Hits: p.Hits})
	}
	for i, h := range rf.Hourly {
		c := h.Counters
		if i == len(rf.Hourly)-1 {
			// The last point is the hour in progress, which is where the
			// traffic since the flush belongs. The snapshot's own slice is
			// never touched: it is shared by every reader.
			//
			// "The last point" is the last hour the aggregates pass saw, so
			// for up to one pass period after an hour rolls over the new
			// hour's traffic is drawn on the previous hour's point. Bounded by
			// thirty seconds and invisible on a 24-point sparkline; the
			// periods above (the day and the all-time row) are exact either
			// way, because the delta is added to their totals.
			c.Add(since)
		}
		rd.Hourly = append(rd.Hourly, HourDoc{
			Hour: h.Hour, ClientRequests: c.ClientRequests, Hits: c.Hits, HitRatio: ratio(c),
		})
	}
	return rd
}

// counters projects one period onto the document.
//
// The figures are the stored rows plus the traffic since the last flush (see
// sinceFlush), so that /_status and /_metrics agree at every instant for this
// process: both are the live tallies. figures_at is still in the document,
// because the figures that cannot be counted live — the store's size, the
// object counts, the top packages — are as of that pass.
//
// One thing to know when the two are compared after a restart: the all-time
// row here is the history in the index plus this process, while /_metrics is
// this process alone. A comparison must either be of deltas over a period, or
// run in a fresh data directory.
func counters(c index.Counters) CountersDoc {
	return CountersDoc{
		ClientRequests: c.ClientRequests, Hits: c.Hits, Misses: c.Misses, Stale: c.Stale,
		NotFound: c.NotFound, Passthrough: c.Passthrough, Denied: c.Denied, Errors: c.Errors,
		UpstreamRequests: c.UpstreamRequests, UpstreamErrors: c.UpstreamErrors,
		BytesFromCache: c.BytesFromCache, BytesFromUpstream: c.BytesFromUpstream, BytesFetched: c.BytesFetched,
		HitRatio: ratio(c), BytesSaved: c.BytesFromCache,
	}
}

// ratio is hits over what could have been a hit. -1 says there is nothing to
// divide, which a renderer shows as "—" rather than as 0 %.
func ratio(c index.Counters) float64 {
	n := c.Hits + c.Misses + c.Stale
	if n == 0 {
		return -1
	}
	return float64(c.Hits) / float64(n)
}

// StatusHandler serves GET /_status. It is never cached: a cached status is
// a lie by one polling interval, like /_health.
func StatusHandler(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowGetHead(w, r) {
			return
		}
		// Marshalled into memory first: a failure halfway would otherwise
		// leave half a document under a 200.
		b, err := json.Marshal(Build(d))
		if err != nil {
			http.Error(w, "the status could not be rendered", http.StatusInternalServerError)
			return
		}
		b = append(b, '\n')
		h := w.Header()
		h.Set("Content-Type", "application/json; charset=utf-8")
		h.Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Write(b)
	})
}

// allowGetHead answers 405 to anything but a GET or a HEAD: the dashboard is
// strictly read-only (spec §11.3).
func allowGetHead(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	w.Header().Set("Allow", "GET, HEAD")
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}
```

Create `internal/dashboard/style.go`:

```go
package dashboard

// CSS is the dashboard's stylesheet, shared with the admin UI so that its
// pages look like the page they grow out of (step-3 spec §5). It is a
// constant rather than a file the pages link to: a stylesheet fetched by URL
// would need the CSP to allow a fetch, and the page must fetch nothing.
const CSS = `:root {
  color-scheme: light dark;
  --bg: #fbfbfa; --panel: #ffffff; --ink: #1c1c1a; --dim: #6b6b64;
  --line: #e2e1dc; --accent: #2f6f4f; --warn: #a1421f; --spark: #2f6f4f;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #16171a; --panel: #1d1e22; --ink: #e8e8e4; --dim: #9a9a93;
    --line: #2c2e33; --accent: #6fbf95; --warn: #e28a6b; --spark: #6fbf95;
  }
}
* { box-sizing: border-box; }
body {
  margin: 0; padding: 1.5rem 1rem 3rem; background: var(--bg); color: var(--ink);
  font: 15px/1.5 system-ui, -apple-system, "Segoe UI", Roboto, sans-serif;
}
main { max-width: 68rem; margin: 0 auto; }
h1 { font-size: 1.35rem; margin: 0; letter-spacing: -0.01em; }
h1 span { color: var(--dim); font-weight: 400; font-size: 0.85rem; margin-left: 0.5rem; }
h2 { font-size: 1.05rem; margin: 0; }
h3 { font-size: 0.8rem; margin: 1.2rem 0 0.4rem; text-transform: uppercase; letter-spacing: 0.08em; color: var(--dim); }
a { color: var(--accent); }
header { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0.75rem; margin-bottom: 1rem; }
.facts { display: flex; flex-wrap: wrap; gap: 0.5rem 1.5rem; padding: 0.85rem 1rem; margin-bottom: 1.5rem;
  background: var(--panel); border: 1px solid var(--line); border-radius: 8px; }
.fact { display: flex; flex-direction: column; min-width: 7rem; }
.fact b { font-weight: 600; font-variant-numeric: tabular-nums; }
.fact small { color: var(--dim); font-size: 0.75rem; text-transform: uppercase; letter-spacing: 0.06em; }
.badge { display: inline-block; padding: 0.1rem 0.5rem; border-radius: 999px; font-size: 0.75rem;
  border: 1px solid var(--line); color: var(--dim); }
.badge.warn { color: var(--warn); border-color: var(--warn); }
.repo { background: var(--panel); border: 1px solid var(--line); border-radius: 8px;
  padding: 1rem 1.15rem 1.25rem; margin-bottom: 1.25rem; }
.repo-head { display: flex; flex-wrap: wrap; align-items: baseline; gap: 0.6rem; }
.grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(9rem, 1fr)); gap: 0.6rem 1rem; }
.sparks { display: grid; grid-template-columns: repeat(auto-fit, minmax(16rem, 1fr)); gap: 1rem; }
.spark { width: 100%; height: 44px; display: block; }
.spark polyline { fill: none; stroke: var(--spark); stroke-width: 1.6; stroke-linejoin: round; stroke-linecap: round; vector-effect: non-scaling-stroke; }
.spark circle { fill: var(--spark); }
.sparkbox { border: 1px solid var(--line); border-radius: 6px; padding: 0.5rem 0.6rem; }
table { border-collapse: collapse; width: 100%; font-variant-numeric: tabular-nums; }
th, td { text-align: left; padding: 0.25rem 0.6rem 0.25rem 0; border-bottom: 1px solid var(--line); font-size: 0.9rem; }
th { color: var(--dim); font-weight: 500; font-size: 0.78rem; text-transform: uppercase; letter-spacing: 0.06em; }
td.n, th.n { text-align: right; }
pre { background: var(--bg); border: 1px solid var(--line); border-radius: 6px; padding: 0.7rem 0.8rem;
  overflow-x: auto; font: 13px/1.5 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
.links { display: flex; flex-wrap: wrap; gap: 0.4rem 0.9rem; font-size: 0.85rem; }
.muted { color: var(--dim); }
.dedup { flex-basis: 100%; margin: 0.25rem 0 0; font-size: 0.9rem; }
footer { color: var(--dim); font-size: 0.8rem; margin-top: 2rem; }
.events td:first-child { white-space: nowrap; color: var(--dim); font-size: 0.8rem; }
.events tr.warn td:last-child { color: var(--warn); }
/* A long message must wrap inside its column rather than widen the document:
   on a phone the whole page would otherwise scroll sideways. The box scrolls
   too, for the timestamp column, which cannot be broken. */
.events td:last-child { overflow-wrap: anywhere; }
/* The operator's top bar and forms (step-3 spec §5): the signed-in
   dashboard and every page of the admin UI draw them from this sheet. */
nav.topbar { display: flex; flex-wrap: wrap; align-items: center; gap: 0.35rem 1rem; padding: 0.55rem 0.9rem;
  margin-bottom: 1.25rem; background: var(--panel); border: 1px solid var(--line); border-radius: 8px; font-size: 0.9rem; }
nav.topbar a { text-decoration: none; }
nav.topbar a[aria-current] { color: var(--ink); font-weight: 600; }
nav.topbar .home { color: var(--ink); font-weight: 600; margin-right: 0.5rem; }
nav.topbar form { margin: 0 0 0 auto; }
button, input, select { font: inherit; }
button { padding: 0.3rem 0.85rem; border: 1px solid var(--line); border-radius: 6px;
  background: var(--panel); color: var(--ink); cursor: pointer; }
button:hover { border-color: var(--accent); }
button.danger { color: var(--warn); border-color: var(--warn); }
input[type=text], input[type=password], input[type=search], input[type=number] { padding: 0.3rem 0.5rem;
  border: 1px solid var(--line); border-radius: 6px; background: var(--bg); color: var(--ink); }
.signin { margin-left: auto; font-size: 0.85rem; }
`

// CSP is the dashboard's Content-Security-Policy: the machine-readable form
// of "works in an air gap". The page's own inline style, and nothing else;
// it is what would catch an external font, image or script slipping into a
// template. Inline SVG is part of the document, not a fetch, so nothing has
// to allow it. It posts no form anywhere, which is what form-action 'none'
// says of the public page (step-3 spec §5).
const CSP = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors 'none'"

// CSPForms is CSP for a page with forms: the signed-in dashboard, every page
// of the admin UI and its login page post to this instance and nowhere else
// (step-3 spec §5). Everything else is the same policy.
const CSPForms = "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; " +
	"form-action 'self'; frame-ancestors 'none'"

// HumanBytes prints a size the way the dashboard does, for the admin UI's
// pages: one figure must read the same on both.
func HumanBytes(n int64) string { return humanBytes(n) }

// Count prints a number the way the dashboard does, digits grouped.
func Count(n int64) string { return count(n) }
```

Create `internal/dashboard/operator.go`:

```go
package dashboard

import "net/http"

// The admin UI's paths and form field that the signed-in dashboard needs to
// draw its top bar (step-3 spec §5). They live here rather than in adminui
// because adminui imports this package, not the other way round.
const (
	// LoginPath is where the signed-out page's "Sign in" link goes.
	LoginPath = "/_admin/login"
	// LogoutPath takes the top bar's sign-out form, a POST.
	LogoutPath = "/_admin/logout"
	// TokenField is the name of the per-session form token every POST form
	// carries (step-3 spec §6).
	TokenField = "csrf"
)

// AdminUIPlainHTTP is the warning of step-3 spec §4: the admin UI logs it and
// records it as an event, once per instance, when a sign-in arrived without
// TLS, neither the listener's nor that of a trusted proxy forwarding
// X-Forwarded-Proto: https, so that a password really crossed the network in
// clear. It lives here, like server.AdminNotLoopback lives in the server, so
// that the one sentence is written once: the signed-out page leaves this event
// out ("the dashboard's signed-out page carries no hint of it"), and it can
// only recognise the event by its text.
const AdminUIPlainHTTP = "the admin UI was signed in to over plain HTTP: the password travelled in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"

// NavLink is one entry of the operator's top bar.
type NavLink struct {
	Name, URL string
}

// OperatorNav is the top bar of the signed-in pages, in the order of the
// step-3 spec §5, without sign-out, which is a form. The dashboard and every
// admin UI page draw it from this one list, so that the two cannot drift. It
// returns a fresh slice, so that no caller can change it for the others.
func OperatorNav() []NavLink {
	return []NavLink{
		{"objects", "/_admin/objects"},
		{"search", "/_admin/search"},
		{"blobs", "/_admin/blobs"},
		{"events", "/_admin/events"},
		{"cleanup", "/_admin/cleanup"},
		{"configuration", "/_admin/config"},
		{"guides", "/_admin/guides"},
	}
}

// FormTokens is implemented by an Operator whose forms carry a per-session
// token (step-3 spec §6): the signed-in page's sign-out form is one of them,
// and it can only carry the token the UI hands out. It is a separate
// interface, asked for by type assertion, so that Operator stays the one
// question the page needs to decide which variant to render.
type FormTokens interface {
	// FormToken is the request's session token, "" without a session.
	FormToken(r *http.Request) string
}
```

Create `internal/adminui/ui.go`:

```go
package adminui

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// Paths of the UI (§5). The server mounts the handler at /_admin and
// /_admin/ without stripping the prefix, so the handler matches whole paths
// and the links it writes need no other prefix, as the guides' do.
const (
	pathRoot    = "/_admin/"
	pathConfirm = "/_admin/confirm"
	pathObjects = "/_admin/objects"
	pathSearch  = "/_admin/search"
	pathBlobs   = "/_admin/blobs"
	pathEvents  = "/_admin/events"
	pathCleanup = "/_admin/cleanup"
	pathConfig  = "/_admin/config"
	pathGuides  = "/_admin/guides"
)

// cookieName is the session cookie of §6.
const cookieName = "kissmirror_admin"

// Body bounds. A sign-in is one field; a confirmation carries at most
// countCap selected keys, each a few hundred bytes at worst.
const (
	maxLoginBytes = 64 << 10
	maxFormBytes  = 8 << 20
)

// defaultSessionHours is session_hours when a Config built by hand leaves it
// at zero; the loader's own default is the same (§4).
const defaultSessionHours = 12

// defaultLimiterWait is the ten seconds of §6.
const defaultLimiterWait = 10 * time.Second

// Deps are what the UI is built from. Config and Service are needed for
// anything to work; Status and Guides may be nil, and the pages that read
// them say they have nothing to show, as the dashboard does for an instance
// that is still starting.
type Deps struct {
	Config *config.Config
	// Auth checks a sign-in. Nil is the password of Config.AdminUI, which is
	// the only implementation in this step (§6). With neither, there is no
	// UI: every path answers 404 (§4).
	Auth    Authenticator
	Service admin.Service
	// Status is the dashboard's document (dashboard.Build over its Deps): the
	// events page and the blobs page's dedup figures read it, so that they
	// cost no query and agree with / and /_status.
	Status func() dashboard.StatusDoc
	Guides *guides.Registry
	// Trusted says which peers may set X-Forwarded-* (`trusted_proxies`):
	// the cross-site check compares Origin with the host they forward, and
	// the guides page prints the host the guides are written for.
	Trusted guides.Trusted
	// ClientAddr is the client's address as the request log computes it
	// (server.ClientAddr with the trusted proxies), which is what the
	// limiter counts failures by. It is a function because this package
	// must not import the server, which mounts it. Nil: the connection's
	// own address.
	ClientAddr func(*http.Request) string
	// Events is the ring /_status and the events page read. A sign-in that
	// sent the password in clear is recorded there, once (§4); nil records
	// nothing, and the log line is still written.
	Events *metrics.Events
	Logger *slog.Logger
	Now    func() time.Time
	// LimiterWait is the wait after five failures; 10 s by default, tests shorten it (spec §10).
	LimiterWait time.Duration
}

// UI is the admin web UI. It implements dashboard.Operator, so that the
// dashboard renders its signed-in variant for a session, and
// dashboard.FormTokens, so that the dashboard's sign-out form carries the
// session's token.
type UI struct {
	d        Deps
	auth     Authenticator // nil: there is no UI (§4)
	sessions *sessions
	limiter  *limiter
	log      *slog.Logger

	mu          sync.Mutex
	lastCleanup *cleanupRun

	// plainHTTP makes the warning of a sign-in over plain HTTP one log line
	// and one event per instance: the finding is that it happens, and
	// fifty attempts would otherwise push every other event out of the
	// ring (§4).
	plainHTTP sync.Once
}

// New builds the UI. It never fails: a UI without a password is a UI that
// answers 404 everywhere, which is what §4 asks of an instance without one.
func New(d Deps) *UI {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	if d.LimiterWait <= 0 {
		d.LimiterWait = defaultLimiterWait
	}
	u := &UI{d: d, auth: d.Auth, log: d.Logger}
	hours := defaultSessionHours
	if d.Config != nil {
		if d.Config.AdminUI.SessionHours > 0 {
			hours = d.Config.AdminUI.SessionHours
		}
		if u.auth == nil && d.Config.AdminUI.Enabled() {
			u.auth = PasswordAuthenticator(d.Config.AdminUI.Password())
		}
	}
	u.sessions = newSessions(time.Duration(hours)*time.Hour, d.Now)
	u.limiter = newLimiter(d.Now, d.LimiterWait)
	return u
}

// Handler serves everything under /_admin/.
func (u *UI) Handler() http.Handler { return http.HandlerFunc(u.serve) }

// SignedIn reports whether a request carries a live session. It is the
// dashboard's question on every refresh, so it does not count as activity
// (see sessions.peek).
func (u *UI) SignedIn(r *http.Request) bool {
	_, ok := u.peek(r)
	return ok
}

// FormToken is the request's session token, for the dashboard's sign-out
// form; "" without a session.
func (u *UI) FormToken(r *http.Request) string {
	token, _ := u.peek(r)
	return token
}

func (u *UI) peek(r *http.Request) (string, bool) {
	if u.auth == nil {
		return "", false
	}
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", false
	}
	return u.sessions.peek(c.Value)
}

// touch is peek for an operator's action, which extends the session.
func (u *UI) touch(r *http.Request) (string, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return "", false
	}
	return u.sessions.touch(c.Value)
}

// page is one operator page: the handler of a path once the session, the
// method and the form token have been checked.
type page func(w http.ResponseWriter, r *http.Request, token string)

func (u *UI) serve(w http.ResponseWriter, r *http.Request) {
	if u.auth == nil {
		http.NotFound(w, r)
		return
	}
	// Set before anything is written, so that every answer carries them:
	// redirects and refusals included.
	h := w.Header()
	h.Set("Content-Security-Policy", dashboard.CSPForms)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	// The refusals below answer requests that may have been forged, so their
	// pages carry no session token: no top bar, no sign-out form.
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		h.Set("Allow", "GET, POST")
		u.fail(w, "", http.StatusMethodNotAllowed, "Method not allowed", "The admin UI answers GET and POST only.")
		return
	}
	// A POST must come from this instance's own pages; a GET only must not
	// be another site's subresource (sameOrigin and fromAPage say why).
	check := sameOrigin
	if r.Method == http.MethodGet {
		check = fromAPage
	}
	if c, ok := check(r, u.d.Trusted); !ok {
		u.log.Warn("the admin UI refused a cross-site request", "client", u.clientAddr(r), "method", r.Method, "path", r.URL.Path,
			"origin", c.Origin, "host", c.Host, "forwarded_host", c.Forwarded, "sec_fetch_site", c.Site, "sec_fetch_mode", c.Mode,
			"reason", c.String())
		u.fail(w, "", http.StatusForbidden, "Refused", "This request came from another site: "+c.String())
		return
	}
	switch r.URL.Path {
	case "/_admin":
		// The server hands the path over unstripped; the UI lives under the
		// slash, like the guides.
		http.Redirect(w, r, pathRoot, http.StatusMovedPermanently)
	case pathRoot:
		// The signed-in home is the dashboard itself (§2: one UI).
		if _, ok := u.peek(r); ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, dashboard.LoginPath, http.StatusSeeOther)
	case dashboard.LoginPath:
		u.login(w, r)
	case dashboard.LogoutPath:
		u.operator(w, r, http.MethodPost, false, u.logout)
	case pathConfirm:
		u.operator(w, r, http.MethodPost, false, u.confirm)
	case pathObjects:
		u.operator(w, r, http.MethodGet, true, u.objects)
	case pathSearch:
		u.operator(w, r, http.MethodGet, true, u.search)
	case pathBlobs:
		u.operator(w, r, http.MethodGet, true, u.blobs)
	case pathEvents:
		u.operator(w, r, http.MethodGet, true, u.events)
	case pathCleanup:
		u.operator(w, r, "GET, POST", true, u.cleanup)
	case pathConfig:
		u.operator(w, r, http.MethodGet, true, u.config)
	case pathGuides:
		u.operator(w, r, http.MethodGet, true, u.guides)
	default:
		// A mistyped address is not a forged request: the operator keeps the
		// top bar, so as not to be stranded.
		token, _ := u.peek(r)
		u.fail(w, token, http.StatusNotFound, "Not found", "There is no admin page at this address.")
	}
}

// operator runs an operator page. Without a session, a page redirects to the
// login and an action (the confirmation, sign-out) does not exist (§5). With
// one, the method must be one the page takes, and a POST must carry the
// session's form token (§6).
func (u *UI) operator(w http.ResponseWriter, r *http.Request, methods string, redirect bool, p page) {
	token, ok := u.touch(r)
	if !ok {
		if redirect {
			http.Redirect(w, r, dashboard.LoginPath, http.StatusSeeOther)
			return
		}
		u.fail(w, "", http.StatusNotFound, "Not found", "There is no admin page at this address.")
		return
	}
	// The method, the form and the token are refused without the session's
	// token on the page: until the token has been checked, the request may
	// have been sent by another site.
	if !slices.Contains(strings.Split(methods, ", "), r.Method) {
		w.Header().Set("Allow", methods)
		u.fail(w, "", http.StatusMethodNotAllowed, "Method not allowed", "This page takes "+methods+".")
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
		if err := r.ParseForm(); err != nil {
			status := http.StatusBadRequest
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				status = http.StatusRequestEntityTooLarge
			}
			u.fail(w, "", status, "Form refused", "The form could not be read.")
			return
		}
		if !validToken(token, r.PostForm.Get(dashboard.TokenField)) {
			u.log.Warn("the admin UI refused a form without its session's token", "client", u.clientAddr(r), "path", r.URL.Path)
			u.fail(w, "", http.StatusForbidden, "Form refused",
				"This form did not come from this session's pages. Go back, reload the page and try again.")
			return
		}
	}
	p(w, r, token)
}

func (u *UI) clientAddr(r *http.Request) string {
	if u.d.ClientAddr != nil {
		return u.d.ClientAddr(r)
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func (u *UI) now() time.Time { return u.d.Now() }

func (u *UI) status() dashboard.StatusDoc {
	if u.d.Status == nil {
		return dashboard.StatusDoc{}
	}
	return u.d.Status()
}

//go:embed templates/*.tmpl
var templateFS embed.FS

// pageNames are the templates of §5, one per page, each parsed over the
// layout so that it defines only its "content".
var pageNames = []string{
	"login", "message", "notready", "objects", "search", "confirm", "result",
	"blobs", "events", "cleanup", "config", "guides",
}

var funcs = template.FuncMap{
	// objects says "1 object" and "3 objects". Counts on these pages are
	// plain integers: "5000 or more" must read as the bound it is.
	"objects": func(n int) string {
		if n == 1 {
			return "1 object"
		}
		return strconv.Itoa(n) + " objects"
	},
}

var pages = func() map[string]*template.Template {
	layout := template.Must(template.New("layout.tmpl").Funcs(funcs).ParseFS(templateFS, "templates/layout.tmpl"))
	out := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		out[name] = template.Must(template.Must(layout.Clone()).ParseFS(templateFS, "templates/"+name+".tmpl"))
	}
	return out
}()

// view is what every template is executed with: the layout's part (the
// title, the top bar, the stylesheet) and the page's own data.
type view struct {
	Title string
	// Nav is the top bar entry of this page, "" for none.
	Nav string
	// Token is the session's form token. The layout draws the top bar only
	// when there is one: the login page and a signed-out error have none.
	Token  string
	Links  []dashboard.NavLink
	Logout string
	CSS    template.CSS
	Page   any
}

// css is the dashboard's sheet and the few rules only these pages need.
var css = template.CSS(dashboard.CSS + extraCSS)

// extraCSS styles what only the admin pages have: filters, the checkbox
// column, confirmation and report lists.
const extraCSS = `
.panel { background: var(--panel); border: 1px solid var(--line); border-radius: 8px;
  padding: 1rem 1.15rem 1.25rem; margin-bottom: 1.25rem; }
.panel h1 { margin-bottom: 0.75rem; }
.scroll { overflow-x: auto; }
form.filters { display: flex; flex-wrap: wrap; gap: 0.5rem 0.9rem; align-items: flex-end; margin-bottom: 1rem; }
form.filters label { display: flex; flex-direction: column; gap: 0.15rem; font-size: 0.78rem; color: var(--dim); }
form.filters label.check { flex-direction: row; align-items: center; gap: 0.35rem; }
.actions { display: flex; flex-wrap: wrap; align-items: center; gap: 0.5rem 0.75rem; margin-top: 1rem; }
td.key, li.key { overflow-wrap: anywhere; font: 13px/1.45 ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; }
ul.keys { padding-left: 1.1rem; max-height: 24rem; overflow-y: auto; }
.notice { padding: 0.6rem 0.8rem; border: 1px solid var(--line); border-radius: 6px; margin: 0 0 1rem; }
.notice.warn { color: var(--warn); border-color: var(--warn); }
dl.report { display: grid; grid-template-columns: max-content 1fr; gap: 0.3rem 1.2rem; margin: 0; }
dl.report dt { color: var(--dim); }
dl.report dd { margin: 0; font-variant-numeric: tabular-nums; overflow-wrap: anywhere; }
.login { max-width: 24rem; margin: 3rem auto; }
.login form { display: flex; flex-direction: column; gap: 0.75rem; margin: 1rem 0; }
.login label { display: flex; flex-direction: column; gap: 0.25rem; }
`

// render executes a page into memory first, as the dashboard does: a
// failure half way must not leave half a page under a 200.
func (u *UI) render(w http.ResponseWriter, status int, name string, v view) {
	v.CSS, v.Logout = css, dashboard.LogoutPath
	if v.Token != "" {
		v.Links = dashboard.OperatorNav()
	}
	var b bytes.Buffer
	if err := pages[name].ExecuteTemplate(&b, "layout", v); err != nil {
		u.log.Error("adminui: a page could not be rendered", "page", name, "err", err)
		http.Error(w, "adminui: the page could not be rendered", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(b.Bytes())
}

// messagePage is a page that says one thing: a refusal, an error, "nothing
// to do".
type messagePage struct {
	Heading, Text, Back string
}

// fail answers with a message page. token is the session's form token when
// the page may carry the top bar, "" when it must not: a refusal of a
// request that may have been forged (another site, a wrong method, a form
// without its token) never writes the token into its answer.
func (u *UI) fail(w http.ResponseWriter, token string, status int, heading, text string) {
	u.render(w, status, "message", view{Title: heading, Token: token, Page: messagePage{Heading: heading, Text: text}})
}

// notReadyPage says that the index is being rebuilt (§5) and offers the
// walk: Walk is a listing's own address asking for a walk of the store, and
// Fields are an action's form, posted back to the confirmation with the
// walk asked for. Neither is set where no walk applies (a cleanup). Back
// returns to where the operator came from.
type notReadyPage struct {
	Walk   string
	Fields []field
	Back   string
}

// notReady reports whether an error is the index rebuilding.
func notReady(err error) (notReadyPage, bool) {
	return notReadyPage{}, errors.Is(err, admin.ErrIndexNotReady)
}

// serviceFailed renders an error of the service: ErrIndexNotReady as the
// page that offers the walk, ErrInvalid as a 400 with the service's own
// sentence, ErrUnavailable (a piece this instance does not run) as a 503
// with its sentence, as the API answers it, anything else as a 500 with the
// error.
func (u *UI) serviceFailed(w http.ResponseWriter, token string, err error, walk, back string) {
	if nr, ok := notReady(err); ok {
		nr.Walk, nr.Back = walk, back
		u.render(w, http.StatusServiceUnavailable, "notready", view{Title: "Index rebuilding", Token: token, Page: nr})
		return
	}
	switch {
	case errors.Is(err, admin.ErrInvalid):
		u.render(w, http.StatusBadRequest, "message", view{Title: "Invalid request", Token: token,
			Page: messagePage{Heading: "Invalid request", Text: invalidText(err), Back: back}})
	case errors.Is(err, admin.ErrUnavailable):
		u.render(w, http.StatusServiceUnavailable, "message", view{Title: "Unavailable", Token: token,
			Page: messagePage{Heading: "Unavailable", Text: strings.TrimPrefix(err.Error(), admin.ErrUnavailable.Error()+": "), Back: back}})
	default:
		u.log.Error("adminui: the admin service failed", "err", err)
		u.render(w, http.StatusInternalServerError, "message", view{Title: "Failed", Token: token,
			Page: messagePage{Heading: "The request failed", Text: err.Error(), Back: back}})
	}
}

// invalidText is the service's sentence without the "admin: invalid
// request: " it is wrapped in: the operator reads what was wrong, as the
// API's 400 says it.
func invalidText(err error) string {
	return strings.TrimPrefix(err.Error(), admin.ErrInvalid.Error()+": ")
}

// statusOf maps a service error onto a status, as the API does.
func statusOf(err error) int {
	switch {
	case errors.Is(err, admin.ErrIndexNotReady), errors.Is(err, admin.ErrUnavailable):
		return http.StatusServiceUnavailable
	case errors.Is(err, admin.ErrInvalid):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

// Listing bounds (§5): 200 rows by default and at most 5000, the count on a
// confirmation page is bounded by the same figure, and a confirmation names
// at most maxShown keys.
const (
	defaultLimit = 200
	maxLimit     = 5000
	countCap     = maxLimit
	maxShown     = 100
)

// limitOf parses a listing's limit. Zero, which the API reads as "no
// limit", is refused: every list of the UI is bounded (§5).
func limitOf(s string) (int, string) {
	if s == "" {
		return defaultLimit, ""
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > maxLimit {
		return defaultLimit, fmt.Sprintf("The limit must be a number of rows from 1 to %d.", maxLimit)
	}
	return n, ""
}

// walkAsked reports whether a listing asks for a walk of the store.
func walkAsked(s string) bool {
	switch s {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// withWalk is a listing's own address asking for a walk of the store: the
// offer of the page that says the index is being rebuilt.
func withWalk(r *http.Request) string {
	q := r.URL.Query()
	q.Set("walk", "1")
	return r.URL.Path + "?" + q.Encode()
}
```

Create `internal/adminui/login.go`:

```go
package adminui

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// loginPage is the sign-in form. Refused is the one line a failure gets:
// nothing says whether the password was close, or how many attempts are
// left (§5).
type loginPage struct {
	Refused string
}

// login is GET and POST /_admin/login (§5, §6).
func (u *UI) login(w http.ResponseWriter, r *http.Request) {
	if _, ok := u.peek(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if r.Method == http.MethodGet {
		u.render(w, http.StatusOK, "login", view{Title: "Sign in"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBytes)
	if err := r.ParseForm(); err != nil {
		u.render(w, http.StatusBadRequest, "login", view{Title: "Sign in", Page: loginPage{Refused: "The form could not be read."}})
		return
	}
	if r.PostForm.Has("password") && !u.overTLS(r) {
		u.warnPlainHTTP()
	}
	addr := u.clientAddr(r)
	// The wait comes before the check and whatever the password: an
	// address past the limit learns nothing faster by guessing right (§6).
	if err := u.limiter.hold(r.Context(), addr); err != nil {
		if errors.Is(err, errTooManyAttempts) {
			u.log.Warn("the admin UI refused a sign-in: too many attempts waiting", "client", addr)
			u.render(w, http.StatusTooManyRequests, "login", view{Title: "Sign in",
				Page: loginPage{Refused: "Too many attempts from this address are waiting. Try again in a minute."}})
		}
		// Otherwise the client went away while it waited: nobody to answer.
		return
	}
	// The password is read here and passed to the authenticator, and goes
	// nowhere else: not into a log line, an error or the page (§9).
	if !u.auth.Authenticate(r.Context(), r.PostForm.Get("password")) {
		u.limiter.failed(addr)
		u.log.Warn("the admin UI refused a sign-in", "client", addr)
		u.render(w, http.StatusForbidden, "login", view{Title: "Sign in", Page: loginPage{Refused: "The password was not accepted."}})
		return
	}
	u.limiter.succeeded(addr)
	s := u.sessions.create()
	http.SetCookie(w, u.cookie(r, s.id, false))
	u.log.Info("an operator signed in to the admin UI", "client", addr)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// logout is POST /_admin/logout: the session ends on the server and the
// cookie is cleared (§6).
func (u *UI) logout(w http.ResponseWriter, r *http.Request, _ string) {
	if c, err := r.Cookie(cookieName); err == nil {
		u.sessions.end(c.Value)
	}
	http.SetCookie(w, u.cookie(r, "", true))
	u.log.Info("an operator signed out of the admin UI", "client", u.clientAddr(r))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// cookie is the session cookie of §6: HttpOnly, SameSite=Strict, Path=/,
// Secure when the request arrived over TLS, and no Max-Age, so that it ends
// with the browser. Path is / rather than /_admin/ because the dashboard at /
// asks for the session too. clear makes the cookie that deletes it.
func (u *UI) cookie(r *http.Request, value string, clear bool) *http.Cookie {
	c := &http.Cookie{
		Name: cookieName, Value: value, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: u.overTLS(r),
	}
	if clear {
		c.MaxAge = -1
	}
	return c
}

// overTLS reports whether the request arrived over TLS: the listener's own,
// or a reverse proxy's in `trusted_proxies` that says so in
// X-Forwarded-Proto. Behind a proxy that terminates TLS the listener itself
// speaks plain HTTP while the browser's leg is encrypted, so the listener's
// configuration cannot answer (§6). The scheme is the one the guides are
// written for, derived in one place.
func (u *UI) overTLS(r *http.Request) bool {
	return strings.HasPrefix(guides.HostFrom(r, u.d.Trusted), "https://")
}

// warnPlainHTTP logs and records, once per instance, that a password was
// sent in clear (§4). It is called for every sign-in that carried one and did
// not arrive over TLS, whether the password was right or wrong, because it
// crossed the network either way; and only then, so that an instance behind
// a proxy that terminates TLS never shows it. The sentence is the
// dashboard's, which leaves the event off its signed-out page.
func (u *UI) warnPlainHTTP() {
	u.plainHTTP.Do(func() {
		u.log.Warn(dashboard.AdminUIPlainHTTP)
		if u.d.Events != nil {
			u.d.Events.Add(metrics.Event{Level: "warn", Message: dashboard.AdminUIPlainHTTP})
		}
	})
}

// The dashboard asks the UI through these two interfaces.
var (
	_ dashboard.Operator   = (*UI)(nil)
	_ dashboard.FormTokens = (*UI)(nil)
)
```

Create `internal/adminui/objects.go`:

```go
package adminui

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/dashboard"
)

// listing is the objects page and the search page (§5): the filters, the
// rows with their checkboxes, and the four actions below the table.
type listing struct {
	// From is "objects" or "search": the confirmation needs to know what
	// "everything matching" means, a glob or a search's matches.
	From                    string
	Repo, Upstream, Glob, Q string
	Limit                   int
	Walk                    bool
	// Source is where the rows came from, "index" or "store".
	Source string
	Rows   []objectRow
	// Full says that the listing filled its limit: there may be more.
	Full bool
	// Problem is a line about the query itself, such as a limit out of
	// bounds; the page is answered 400 with the filters to correct it.
	Problem string
	// Repos is the objects page's repo picker, shown when no repo was
	// given: a listing needs one (§5).
	Repos []string
}

// objectRow is one row. Value is the checkbox's value: the object's repo,
// upstream and key, and its size for the confirmation's total, as a query
// string, which is unambiguous whatever characters a key holds.
type objectRow struct {
	Value                                       string
	Repo, Upstream, Key, Kind, Size, LastAccess string
	Hits                                        int64
}

// objects is GET /_admin/objects.
func (u *UI) objects(w http.ResponseWriter, r *http.Request, token string) {
	q := r.URL.Query()
	p := listing{From: "objects", Repo: q.Get("repo"), Upstream: q.Get("upstream"), Glob: q.Get("glob"), Walk: walkAsked(q.Get("walk"))}
	v := view{Title: "Objects", Nav: "objects", Token: token}
	if p.Repo == "" {
		p.Limit, p.Repos = defaultLimit, u.repoNames()
		v.Page = p
		u.render(w, http.StatusOK, "objects", v)
		return
	}
	if p.Limit, p.Problem = limitOf(q.Get("limit")); p.Problem != "" {
		v.Page = p
		u.render(w, http.StatusBadRequest, "objects", v)
		return
	}
	res, err := u.d.Service.Objects(r.Context(), admin.ObjectsQuery{
		Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Limit: p.Limit, Walk: p.Walk,
	})
	if err != nil {
		u.serviceFailed(w, token, err, withWalk(r), pathObjects)
		return
	}
	p.fill(res)
	v.Page = p
	u.render(w, http.StatusOK, "objects", v)
}

// search is GET /_admin/search: q across every repo, with the same rows and
// the same actions as the objects page (§5).
func (u *UI) search(w http.ResponseWriter, r *http.Request, token string) {
	q := r.URL.Query()
	p := listing{From: "search", Q: q.Get("q"), Walk: walkAsked(q.Get("walk")), Limit: defaultLimit}
	v := view{Title: "Search", Nav: "search", Token: token}
	if p.Q == "" {
		v.Page = p
		u.render(w, http.StatusOK, "search", v)
		return
	}
	if p.Limit, p.Problem = limitOf(q.Get("limit")); p.Problem != "" {
		v.Page = p
		u.render(w, http.StatusBadRequest, "search", v)
		return
	}
	res, err := u.d.Service.Search(r.Context(), p.Q, p.Limit, p.Walk)
	if err != nil {
		u.serviceFailed(w, token, err, withWalk(r), pathSearch)
		return
	}
	p.fill(res)
	v.Page = p
	u.render(w, http.StatusOK, "search", v)
}

func (p *listing) fill(res admin.ObjectsResult) {
	p.Source = res.Source
	p.Full = len(res.Objects) >= p.Limit
	for _, o := range res.Objects {
		row := objectRow{
			Value: url.Values{"repo": {o.Repo}, "upstream": {o.Upstream}, "key": {o.Key}, "size": {strconv.FormatInt(o.Size, 10)}}.Encode(),
			Repo:  o.Repo, Upstream: o.Upstream, Key: o.Key, Kind: o.Kind,
			Size: dashboard.HumanBytes(o.Size), Hits: o.Hits, LastAccess: "never",
		}
		if o.LastAccess != nil {
			row.LastAccess = o.LastAccess.UTC().Format(time.RFC3339)
		}
		if res.Source == "store" {
			// A walk reads sidecars, which do not record accesses: "never"
			// would be a lie.
			row.LastAccess = "unknown"
		}
		p.Rows = append(p.Rows, row)
	}
}

// repoNames is the objects page's picker: the configured repos, then the
// repos that are no longer configured but still hold objects, which the
// dashboard's document lists and which can still be purged (step-1 §11.2).
func (u *UI) repoNames() []string {
	var out []string
	if u.d.Config != nil {
		for _, r := range u.d.Config.Repos {
			out = append(out, r.Name)
		}
	}
	for _, r := range u.status().Repos {
		if !slices.Contains(out, r.Name) {
			out = append(out, r.Name)
		}
	}
	return out
}

// item is one selected object.
type item struct {
	Repo, Upstream, Key string
	Size                int64
}

// plan is an action as the forms describe it: what to do, and to what.
type plan struct {
	Purge bool
	// Matching is an objects page's "everything matching": a glob, or the
	// whole repo when there is none. A search's "everything matching" is
	// turned into a selection of its matches on the confirmation page.
	Matching                bool
	From                    string
	Repo, Upstream, Glob, Q string
	Items                   []item
	// Walk: the listing was a walk of the store, so the count and the action
	// walk it too, which is how they work while the index is rebuilt.
	Walk bool
}

// parsePlan reads a plan from a posted form, and says in a sentence what is
// wrong with one it cannot read.
func parsePlan(f url.Values) (plan, string) {
	p := plan{From: f.Get("from"), Repo: f.Get("repo"), Upstream: f.Get("upstream"), Glob: f.Get("glob"), Q: f.Get("q"), Walk: walkAsked(f.Get("walk"))}
	verb, scope, _ := strings.Cut(f.Get("do"), "-")
	switch verb {
	case "purge":
		p.Purge = true
	case "invalidate":
	default:
		return p, "The form does not say whether to purge or to invalidate."
	}
	if p.From != "objects" && p.From != "search" {
		return p, "The form does not say which list it came from."
	}
	switch scope {
	case "matching":
		p.Matching = true
		if p.From == "objects" && p.Repo == "" {
			return p, "Everything matching needs a repo."
		}
		if p.From == "search" && p.Q == "" {
			return p, "Everything matching needs a search."
		}
		return p, ""
	case "selected":
	default:
		return p, "The form does not say whether to act on the selection or on everything matching."
	}
	sel := f["sel"]
	if len(sel) == 0 {
		return p, "Nothing was selected. Tick the objects to act on, or use the buttons that act on everything matching."
	}
	if len(sel) > countCap {
		return p, fmt.Sprintf("At most %d objects can be selected at once.", countCap)
	}
	for _, v := range sel {
		q, err := url.ParseQuery(v)
		it := item{Repo: q.Get("repo"), Upstream: q.Get("upstream"), Key: q.Get("key")}
		if err != nil || it.Repo == "" || it.Upstream == "" || it.Key == "" {
			return p, "A selected object could not be read."
		}
		it.Size, _ = strconv.ParseInt(q.Get("size"), 10, 64)
		p.Items = append(p.Items, it)
	}
	return p, ""
}

// do is the form's "do" value for the plan.
func (p plan) do() string {
	verb, scope := "invalidate", "selected"
	if p.Purge {
		verb = "purge"
	}
	if p.Matching {
		scope = "matching"
	}
	return verb + "-" + scope
}

// fields are the plan as form fields: the Confirm form carries them to the
// second step, and the walk offer carries them back to the first.
func (p plan) fields() []field {
	out := []field{{"do", p.do()}, {"from", p.From}}
	for _, f := range []field{{"repo", p.Repo}, {"upstream", p.Upstream}, {"glob", p.Glob}, {"q", p.Q}} {
		if f.Value != "" {
			out = append(out, f)
		}
	}
	if p.Walk {
		out = append(out, field{"walk", "1"})
	}
	for _, it := range p.Items {
		out = append(out, field{"sel", url.Values{
			"repo": {it.Repo}, "upstream": {it.Upstream}, "key": {it.Key}, "size": {strconv.FormatInt(it.Size, 10)},
		}.Encode()})
	}
	return out
}

// back is the list the plan came from.
func (p plan) back() string {
	if p.From == "search" {
		return pathSearch + "?" + url.Values{"q": {p.Q}}.Encode()
	}
	q := url.Values{"repo": {p.Repo}}
	if p.Upstream != "" {
		q.Set("upstream", p.Upstream)
	}
	if p.Glob != "" {
		q.Set("glob", p.Glob)
	}
	if p.Walk {
		q.Set("walk", "1")
	}
	return pathObjects + "?" + q.Encode()
}

// field is one hidden form field.
type field struct{ Name, Value string }

// confirmPage is the first step of §5's two-step flow: what will be done,
// to what, how many, then Confirm or Back.
type confirmPage struct {
	Purge  bool
	Verb   string // "Purge" or "Invalidate"
	Effect string // what the verb does, in a sentence
	Scope  string // what it applies to, in words
	Repo   string // the repos concerned
	Count  string // "2 objects", "5000 or more objects"
	Bytes  string // "" when not known
	Note   string // a line about a bound that was reached
	Walk   bool
	Shown  []item // at most maxShown of the keys
	More   int    // how many more there are than Shown
	Fields []field
	Back   string
}

// resultPage is the second step's answer: what was done, what was skipped,
// and why an action stopped half way (§5).
type resultPage struct {
	Purge   bool
	Done    int
	Bytes   string
	Skipped int
	Stopped string
	Back    string
}

// confirm is POST /_admin/confirm. Without step=perform it is the first step
// and changes nothing; with it, it performs the plan it carries.
func (u *UI) confirm(w http.ResponseWriter, r *http.Request, token string) {
	p, problem := parsePlan(r.PostForm)
	if problem != "" {
		u.render(w, http.StatusBadRequest, "message", view{Title: "Nothing to confirm", Token: token,
			Page: messagePage{Heading: "Nothing to confirm", Text: problem, Back: p.backIfKnown()}})
		return
	}
	if r.PostForm.Get("step") == "perform" {
		u.perform(w, r, token, p)
		return
	}
	u.review(w, r, token, p)
}

// backIfKnown is back, or the objects page when the form did not say where
// it came from.
func (p plan) backIfKnown() string {
	if p.From == "search" || (p.From == "objects" && p.Repo != "") {
		return p.back()
	}
	return pathObjects
}

// review renders the confirmation page. The count of a glob is the one the
// service reports, bounded like a listing: past countCap the page says "5000
// or more" and does not claim to know the bytes.
func (u *UI) review(w http.ResponseWriter, r *http.Request, token string, p plan) {
	c := confirmPage{Purge: p.Purge, Verb: "Invalidate", Walk: p.Walk, Back: p.back(),
		Effect: "the files stay; the next request for each is revalidated with its upstream"}
	if p.Purge {
		c.Verb, c.Effect = "Purge", "the files, their sidecars and their index rows are deleted; the next request fetches them again"
	}
	var bytes int64
	switch {
	case p.Matching && p.From == "objects":
		res, err := u.d.Service.Objects(r.Context(), admin.ObjectsQuery{
			Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Limit: countCap, Walk: p.Walk,
		})
		if err != nil {
			u.actionFailed(w, token, err, p)
			return
		}
		c.Repo = p.Repo
		c.Scope = "every object of repo " + p.Repo
		if p.Glob != "" {
			c.Scope = "the objects of repo " + p.Repo + " whose key matches " + p.Glob
		}
		if p.Upstream != "" {
			c.Scope += ", from upstream " + p.Upstream
		}
		for _, o := range res.Objects {
			bytes += o.Size
			if len(c.Shown) < maxShown {
				c.Shown = append(c.Shown, item{Repo: o.Repo, Upstream: o.Upstream, Key: o.Key})
			}
		}
		if res.Count == 0 {
			u.nothingToDo(w, token, p)
			return
		}
		c.More = res.Count - len(c.Shown)
		c.Count = countLine(res.Count)
		if res.Count >= countCap {
			c.Count = fmt.Sprintf("%d or more objects", countCap)
			c.More, bytes = 0, -1
			c.Note = fmt.Sprintf("The count stops at %d; Confirm acts on every object that matches.", countCap)
		}
	case p.Matching:
		// A search is not a glob the service can act on: its matches become
		// the selection, so that Confirm acts on exactly what this page
		// shows.
		res, err := u.d.Service.Search(r.Context(), p.Q, countCap, p.Walk)
		if err != nil {
			u.actionFailed(w, token, err, p)
			return
		}
		if len(res.Objects) == 0 {
			u.nothingToDo(w, token, p)
			return
		}
		for _, o := range res.Objects {
			p.Items = append(p.Items, item{Repo: o.Repo, Upstream: o.Upstream, Key: o.Key, Size: o.Size})
		}
		p.Matching = false
		c.Scope = fmt.Sprintf("the %s the search for %q matches", countLine(len(p.Items)), p.Q)
		if len(p.Items) >= countCap {
			c.Note = fmt.Sprintf("The search matches %d objects or more; Confirm acts on the first %d, the ones counted here.", countCap, countCap)
		}
		fallthrough
	default:
		if c.Scope == "" {
			c.Scope = "the " + countLine(len(p.Items)) + " selected"
		}
		c.Count = countLine(len(p.Items))
		var repos []string
		for _, it := range p.Items {
			bytes += it.Size
			if !slices.Contains(repos, it.Repo) {
				repos = append(repos, it.Repo)
			}
			if len(c.Shown) < maxShown {
				c.Shown = append(c.Shown, it)
			}
		}
		c.Repo = strings.Join(repos, ", ")
		c.More = len(p.Items) - len(c.Shown)
	}
	if bytes >= 0 {
		c.Bytes = dashboard.HumanBytes(bytes)
	}
	c.Fields = append(p.fields(), field{"step", "perform"})
	u.render(w, http.StatusOK, "confirm", view{Title: c.Verb + " " + c.Count, Nav: p.From, Token: token, Page: c})
}

func (u *UI) nothingToDo(w http.ResponseWriter, token string, p plan) {
	u.render(w, http.StatusOK, "message", view{Title: "Nothing to do", Nav: p.From, Token: token,
		Page: messagePage{Heading: "Nothing to do", Text: "Nothing matches any more.", Back: p.back()}})
}

// countLine is a count of objects in words.
func countLine(n int) string {
	if n == 1 {
		return "1 object"
	}
	return strconv.Itoa(n) + " objects"
}

// actionFailed is serviceFailed for the confirmation: while the index is
// rebuilt, the walk it offers is the same plan counted and performed over a
// walk of the store, posted back to the first step so that the operator sees
// the count again before confirming.
func (u *UI) actionFailed(w http.ResponseWriter, token string, err error, p plan) {
	if !p.Walk {
		if nr, ok := notReady(err); ok {
			walked := p
			walked.Walk = true
			nr.Fields, nr.Back = walked.fields(), p.back()
			u.render(w, http.StatusServiceUnavailable, "notready", view{Title: "Index rebuilding", Nav: p.From, Token: token, Page: nr})
			return
		}
	}
	u.serviceFailed(w, token, err, "", p.back())
}

// perform is the second step: the plan, carried out. A selection is one
// request per (repo, upstream), each naming its keys exactly, so that a key
// is never looked for under an upstream it was not listed from.
func (u *UI) perform(w http.ResponseWriter, r *http.Request, token string, p plan) {
	if p.Matching && p.From == "search" {
		// The first step turns a search's matches into a selection; a form
		// that skips it has not been shown what it would act on.
		u.render(w, http.StatusBadRequest, "message", view{Title: "Nothing to confirm", Token: token,
			Page: messagePage{Heading: "Nothing to confirm", Text: "A search's matches are confirmed from the confirmation page.", Back: p.back()}})
		return
	}
	res := resultPage{Purge: p.Purge, Back: p.back()}
	var bytes int64
	var err error
	if p.Matching {
		if p.Purge {
			req := admin.PurgeRequest{Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Walk: p.Walk}
			// No glob is the whole repo, which the API wants spelled out
			// as All, never as an empty pattern.
			req.All = p.Glob == ""
			var pr admin.PurgeResult
			pr, err = u.d.Service.Purge(r.Context(), req)
			res.Done, bytes = pr.Deleted, pr.Bytes
		} else {
			var ir admin.InvalidateResult
			ir, err = u.d.Service.Invalidate(r.Context(), admin.InvalidateRequest{Repo: p.Repo, Upstream: p.Upstream, Glob: p.Glob, Walk: p.Walk})
			res.Done = ir.Invalidated
		}
	} else {
		for _, g := range groups(p.Items) {
			if p.Purge {
				var pr admin.PurgeResult
				pr, err = u.d.Service.Purge(r.Context(), admin.PurgeRequest{Repo: g.repo, Upstream: g.upstream, Keys: g.keys, Walk: p.Walk})
				res.Done, bytes = res.Done+pr.Deleted, bytes+pr.Bytes
			} else {
				var ir admin.InvalidateResult
				ir, err = u.d.Service.Invalidate(r.Context(), admin.InvalidateRequest{Repo: g.repo, Upstream: g.upstream, Keys: g.keys, Walk: p.Walk})
				res.Done += ir.Invalidated
			}
			if err != nil {
				break
			}
		}
	}
	res.Bytes = dashboard.HumanBytes(bytes)
	u.log.Info("admin UI action", "action", p.do(), "repo", p.Repo, "upstream", p.Upstream, "glob", p.Glob,
		"selected", len(p.Items), "done", res.Done, "bytes", bytes, "walk", p.Walk, "client", u.clientAddr(r), "err", err)
	if err != nil {
		if res.Done == 0 {
			u.actionFailed(w, token, err, p)
			return
		}
		res.Stopped = err.Error()
		u.render(w, statusOf(err), "result", view{Title: "Stopped", Nav: p.From, Token: token, Page: res})
		return
	}
	if !p.Matching && len(p.Items) > res.Done {
		res.Skipped = len(p.Items) - res.Done
	}
	u.render(w, http.StatusOK, "result", view{Title: "Done", Nav: p.From, Token: token, Page: res})
}

// group is the keys of one (repo, upstream) of a selection.
type group struct {
	repo, upstream string
	keys           []string
}

// groups splits a selection by (repo, upstream), in the order the objects
// were listed, each object once.
func groups(items []item) []group {
	var out []group
	at := map[[2]string]int{}
	seen := map[item]bool{}
	for _, it := range items {
		it.Size = 0
		if seen[it] {
			continue
		}
		seen[it] = true
		k := [2]string{it.Repo, it.Upstream}
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, group{repo: it.Repo, upstream: it.Upstream})
		}
		out[i].keys = append(out[i].keys, it.Key)
	}
	return out
}
```

Create `internal/adminui/pages.go`:

```go
package adminui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// blobsPage is the shared blob tree (OCI spec §9), paged by digest with the
// API's after cursor, the dedup figures on top (§5).
type blobsPage struct {
	Dedup  string
	Source string
	Rows   []blobRow
	Limit  int
	Walk   bool
	After  string
	// Next is the next page's address, "" on the last page; First is the
	// first page's, "" on the first.
	Next, First string
	Problem     string
}

type blobRow struct {
	Hex, Size, References, LastAccess string
}

// blobs is GET /_admin/blobs.
func (u *UI) blobs(w http.ResponseWriter, r *http.Request, token string) {
	q := r.URL.Query()
	p := blobsPage{After: q.Get("after"), Walk: walkAsked(q.Get("walk"))}
	if s := u.status().Store; s.Blobs > 0 {
		// The dashboard's own sentence, from the same document.
		p.Dedup = fmt.Sprintf("%s blobs, %s, referenced %s times, %s saved",
			dashboard.Count(s.Blobs), dashboard.HumanBytes(s.BlobBytes), dashboard.Count(s.BlobReferences), dashboard.HumanBytes(s.BlobSavedBytes))
	}
	v := view{Title: "Blobs", Nav: "blobs", Token: token}
	if p.Limit, p.Problem = limitOf(q.Get("limit")); p.Problem != "" {
		v.Page = p
		u.render(w, http.StatusBadRequest, "blobs", v)
		return
	}
	res, err := u.d.Service.Blobs(r.Context(), p.After, p.Limit, p.Walk)
	if err != nil {
		u.serviceFailed(w, token, err, withWalk(r), pathBlobs)
		return
	}
	p.Source = res.Source
	for _, b := range res.Blobs {
		row := blobRow{Hex: b.Hex, Size: dashboard.HumanBytes(b.Size), References: dashboard.Count(b.References), LastAccess: "unknown"}
		if b.LastAccess != nil {
			row.LastAccess = b.LastAccess.UTC().Format(time.RFC3339)
		}
		p.Rows = append(p.Rows, row)
	}
	page := func(after string) string {
		q := url.Values{"limit": {strconv.Itoa(p.Limit)}}
		if after != "" {
			q.Set("after", after)
		}
		if p.Walk {
			q.Set("walk", "1")
		}
		return pathBlobs + "?" + q.Encode()
	}
	// A page shorter than its limit is the last one (the API's contract).
	if n := len(res.Blobs); n > 0 && n >= p.Limit {
		p.Next = page(res.Blobs[n-1].Hex)
	}
	if p.After != "" {
		p.First = page("")
	}
	v.Page = p
	u.render(w, http.StatusOK, "blobs", v)
}

// eventsPage is the event ring, newest first, and every upstream's health
// (§5): what the dashboard shows as badges, spelled out.
type eventsPage struct {
	Events []eventRow
	Repos  []healthRepo
}

type eventRow struct {
	When, Level, Where, Message string
	Warn                        bool
}

type healthRepo struct {
	Name, Format string
	Upstreams    []healthUpstream
}

type healthUpstream struct {
	Name, State, LastError, LastErrorAt, Budget string
	Bad                                         bool
}

// events is GET /_admin/events. It reads the dashboard's document, so it
// costs no query and says what / and /_status say.
func (u *UI) events(w http.ResponseWriter, r *http.Request, token string) {
	doc := u.status()
	var p eventsPage
	// The ring is at most 50 events and Recent returns them newest first
	// (step-1 §11.3): the page keeps that order.
	for _, e := range doc.Events {
		where := e.Repo
		if e.Upstream != "" {
			where = strings.TrimPrefix(where+"/"+e.Upstream, "/")
		}
		p.Events = append(p.Events, eventRow{
			When: e.Time.UTC().Format(time.RFC3339), Level: e.Level, Where: where, Message: e.Message,
			Warn: e.Level == "warn" || e.Level == "error",
		})
	}
	for _, rd := range doc.Repos {
		hr := healthRepo{Name: rd.Name, Format: rd.Format}
		for _, up := range rd.Upstreams {
			hu := healthUpstream{Name: up.Name, State: "up", LastError: up.LastError}
			if up.BreakerOpen {
				hu.State, hu.Bad = "breaker open", true
			}
			if up.LastErrorAt != nil {
				hu.LastErrorAt = up.LastErrorAt.UTC().Format(time.RFC3339)
			}
			if up.RateLimitLimit != 0 && up.RateLimitRemaining != nil && up.RateLimitAt != nil {
				hu.Budget = fmt.Sprintf("pull budget %s of %s, seen %s",
					dashboard.Count(*up.RateLimitRemaining), dashboard.Count(up.RateLimitLimit), up.RateLimitAt.UTC().Format(time.RFC3339))
			}
			hr.Upstreams = append(hr.Upstreams, hu)
		}
		p.Repos = append(p.Repos, hr)
	}
	u.render(w, http.StatusOK, "events", view{Title: "Events", Nav: "events", Token: token, Page: p})
}

// cleanupPage is the rules in force and the last report of a run from this
// page (§5).
type cleanupPage struct {
	Rules []entry
	Repos []entry
	Last  *cleanupRun
}

// cleanupRun is a report as the page shows it: a definition list, flattened
// from the workers' JSON so that a figure they add later shows up without a
// change here.
type cleanupRun struct {
	At        string
	Entries   []entry
	Truncated bool
}

type entry struct{ Name, Value string }

// maxReportEntries bounds the report's list; today's report has a dozen.
const maxReportEntries = 200

// cleanupReason is the reason a pass run from here reports: the API's,
// because it is the same operation (§7).
const cleanupReason = "admin"

// cleanup is GET /_admin/cleanup (the rules and the last report) and POST
// (run a pass now, then show its report). The service refuses while the
// index rebuilds and runs one pass at a time, as the API does.
func (u *UI) cleanup(w http.ResponseWriter, r *http.Request, token string) {
	if r.Method == http.MethodPost {
		res, err := u.d.Service.Cleanup(r.Context(), cleanupReason)
		if err != nil {
			u.log.Warn("a cleanup run from the admin UI failed", "client", u.clientAddr(r), "err", err)
			u.serviceFailed(w, token, err, "", pathCleanup)
			return
		}
		run := &cleanupRun{At: u.now().UTC().Format(time.RFC3339)}
		run.Entries, run.Truncated = reportEntries(res.Cleanup)
		u.mu.Lock()
		u.lastCleanup = run
		u.mu.Unlock()
		u.log.Info("a cleanup was run from the admin UI", "client", u.clientAddr(r))
	}
	p := cleanupPage{}
	u.mu.Lock()
	p.Last = u.lastCleanup
	u.mu.Unlock()
	if cfg := u.d.Config; cfg != nil {
		c := cfg.Cleanup
		maxSize := "no limit"
		if c.MaxSize > 0 {
			maxSize = dashboard.HumanBytes(int64(c.MaxSize))
		}
		minFree := c.MinFree.String()
		if c.MinFree.Percent == 0 && c.MinFree.Bytes == 0 {
			minFree = "none"
		}
		p.Rules = []entry{
			{"max_size", maxSize},
			{"min_free", minFree},
			{"unused_days", days(c.UnusedDays)},
			{"at", "every day at " + c.At.String()},
		}
		for _, repo := range cfg.Repos {
			p.Repos = append(p.Repos, entry{repo.Name, days(repo.UnusedDays)})
		}
	}
	u.render(w, http.StatusOK, "cleanup", view{Title: "Cleanup", Nav: "cleanup", Token: token, Page: p})
}

// days is an unused_days value in words: 0 keeps objects forever (§10).
func days(n int) string {
	if n == 0 {
		return "0 (kept forever)"
	}
	return strconv.Itoa(n) + " days"
}

// reportEntries flattens a JSON report into sorted name and value pairs,
// nested names joined with dots, bounded by maxReportEntries. A report that
// is not a JSON object is shown whole, as one entry.
func reportEntries(raw json.RawMessage) ([]entry, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []entry{{"report", string(raw)}}, false
	}
	var out []entry
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				name := k
				if prefix != "" {
					name = prefix + "." + k
				}
				walk(name, child)
			}
		case []any:
			for i, child := range x {
				walk(prefix+"."+strconv.Itoa(i), child)
			}
		case nil:
			out = append(out, entry{prefix, ""})
		default:
			out = append(out, entry{prefix, fmt.Sprint(x)})
		}
	}
	walk("", v)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	if len(out) > maxReportEntries {
		return out[:maxReportEntries], true
	}
	return out, false
}

// configPage is the effective configuration as `config show` prints it.
type configPage struct {
	Text string
}

// config is GET /_admin/config. Show redacts every secret (step-1 §11.2 and
// §4 here): the page prints what `kissmirror config show` would.
func (u *UI) config(w http.ResponseWriter, r *http.Request, token string) {
	var b strings.Builder
	if u.d.Config == nil {
		b.WriteString("# this instance has no configuration to show\n")
	} else if err := u.d.Config.Show(&b); err != nil {
		u.serviceFailed(w, token, fmt.Errorf("adminui: the configuration could not be shown: %w", err), "", "/")
		return
	}
	u.render(w, http.StatusOK, "config", view{Title: "Configuration", Nav: "configuration", Token: token, Page: configPage{Text: b.String()}})
}

// guidesPage is the guides index of step-1 §11.7 with the operator's links:
// every environment of every enabled repo, and the address the public
// guides are written for.
type guidesPage struct {
	Host  string
	Index string
	Repos []guideRepo
}

type guideRepo struct {
	Name, Format string
	Links        []guideLink
}

type guideLink struct{ Title, URL string }

// guides is GET /_admin/guides. The guides themselves stay public at
// /_guides/ (§5); this page only lists them.
func (u *UI) guides(w http.ResponseWriter, r *http.Request, token string) {
	p := guidesPage{Host: guides.HostFrom(r, u.d.Trusted), Index: guides.Path}
	if u.d.Guides != nil && u.d.Config != nil {
		for _, e := range u.d.Guides.List(u.d.Config) {
			if n := len(p.Repos); n == 0 || p.Repos[n-1].Name != e.Repo {
				p.Repos = append(p.Repos, guideRepo{Name: e.Repo, Format: e.Format})
			}
			last := &p.Repos[len(p.Repos)-1]
			last.Links = append(last.Links, guideLink{Title: e.Title, URL: guides.Path + e.Repo + "/" + e.Env})
		}
	}
	u.render(w, http.StatusOK, "guides", view{Title: "Guides", Nav: "guides", Token: token, Page: p})
}
```

Create `internal/adminui/templates/layout.tmpl`:

```
{{- /*
The layout of every admin page (step-3 spec §5): the dashboard's stylesheet,
the operator's top bar when there is a session, and the page's "content".
No script and nothing fetched: the Content-Security-Policy forbids both.
Every POST form carries the session's token as the field "csrf"
(dashboard.TokenField).
*/ -}}
{{define "layout"}}<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · KissMirror admin</title>
<style>{{.CSS}}</style>
</head>
<body>
<main>
{{if .Token}}
<nav class="topbar">
  <a class="home" href="/">KissMirror</a>
  {{range .Links}}<a href="{{.URL}}"{{if eq .Name $.Nav}} aria-current="page"{{end}}>{{.Name}}</a>
  {{end}}<form method="post" action="{{.Logout}}"><input type="hidden" name="csrf" value="{{.Token}}"><button type="submit">sign out</button></form>
</nav>
{{end}}
{{template "content" .}}
</main>
</body>
</html>
{{end}}

{{- /* listing is the table of the objects and search pages, with the four
actions of §5 below it. The actions post to the confirmation page, which
changes nothing: only its own Confirm does. */ -}}
{{define "listing"}}{{with .Page}}
{{if .Rows}}
<p class="muted">{{objects (len .Rows)}}, from {{if eq .Source "store"}}a walk of the store (the sidecars record no access, so last access and hits are unknown){{else}}the index{{end}}.
{{if .Full}}The listing reached its limit of {{.Limit}}: there may be more. Narrow it, or raise the limit (at most 5000).{{end}}</p>
<form method="post" action="/_admin/confirm">
<input type="hidden" name="csrf" value="{{$.Token}}">
<input type="hidden" name="from" value="{{.From}}">
{{if .Repo}}<input type="hidden" name="repo" value="{{.Repo}}">{{end}}
{{if .Upstream}}<input type="hidden" name="upstream" value="{{.Upstream}}">{{end}}
{{if .Glob}}<input type="hidden" name="glob" value="{{.Glob}}">{{end}}
{{if .Q}}<input type="hidden" name="q" value="{{.Q}}">{{end}}
{{if .Walk}}<input type="hidden" name="walk" value="1">{{end}}
<div class="scroll">
<table>
  <tr><th></th>{{if eq .From "search"}}<th>repo</th>{{end}}<th>key</th><th>kind</th><th class="n">size</th><th>upstream</th><th>last access</th><th class="n">hits</th></tr>
  {{range .Rows}}<tr><td><input type="checkbox" name="sel" value="{{.Value}}" aria-label="select {{.Key}}"></td>{{if eq $.Page.From "search"}}<td>{{.Repo}}</td>{{end}}<td class="key">{{.Key}}</td><td>{{.Kind}}</td><td class="n">{{.Size}}</td><td>{{.Upstream}}</td><td>{{.LastAccess}}</td><td class="n">{{if eq .LastAccess "unknown"}}?{{else}}{{.Hits}}{{end}}</td></tr>
  {{end}}
</table>
</div>
<div class="actions">
  <button type="submit" name="do" value="purge-selected" class="danger">Purge selected</button>
  <button type="submit" name="do" value="invalidate-selected">Invalidate selected</button>
  <button type="submit" name="do" value="purge-matching" class="danger">Purge everything matching</button>
  <button type="submit" name="do" value="invalidate-matching">Invalidate everything matching</button>
</div>
<p class="muted">Each action shows what it will do, and how much, before it does anything.</p>
</form>
{{else if not .Problem}}
<p class="muted">Nothing matches.</p>
{{end}}
{{end}}{{end}}
```

Create `internal/adminui/templates/login.tmpl`:

```
{{define "content"}}
<section class="panel login">
<h1>KissMirror admin</h1>
<p class="muted">Sign in to administer this instance.</p>
{{with .Page}}{{with .Refused}}<p class="notice warn">{{.}}</p>{{end}}{{end}}
<form method="post" action="/_admin/login">
  <label>password <input type="password" name="password" autocomplete="current-password" required autofocus></label>
  <button type="submit">Sign in</button>
</form>
<p class="muted"><a href="/">Back to the dashboard</a></p>
</section>
{{end}}
```

Create `internal/adminui/templates/message.tmpl`:

```
{{define "content"}}{{with .Page}}
<section class="panel">
<h1>{{.Heading}}</h1>
<p>{{.Text}}</p>
<p><a href="{{if .Back}}{{.Back}}{{else}}/{{end}}">Back</a></p>
</section>
{{end}}{{end}}
```

Create `internal/adminui/templates/notready.tmpl`:

```
{{define "content"}}{{with .Page}}
<section class="panel">
<h1>The index is being rebuilt</h1>
<p>While it is rebuilt the index does not describe the store, so a listing or an action based on it would miss objects. Retry in a moment, or walk the store instead: slower, because it reads every sidecar, but exact.</p>
{{if .Walk}}<p><a href="{{.Walk}}">List by walking the store</a></p>{{end}}
{{if .Fields}}
<form method="post" action="/_admin/confirm">
<input type="hidden" name="csrf" value="{{$.Token}}">
{{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">
{{end}}<div class="actions"><button type="submit">Count it again by walking the store</button></div>
</form>
{{end}}
<p><a href="{{if .Back}}{{.Back}}{{else}}/{{end}}">Back</a></p>
</section>
{{end}}{{end}}
```

Create `internal/adminui/templates/objects.tmpl`:

```
{{define "content"}}{{with .Page}}
<h1>Objects{{if .Repo}} of {{.Repo}}{{end}}</h1>
{{if .Repos}}
<section class="panel">
<p>Choose a repo to list its objects.</p>
<div class="links">{{range .Repos}}<a href="/_admin/objects?repo={{.}}">{{.}}</a>{{end}}</div>
</section>
{{end}}
<form method="get" action="/_admin/objects" class="filters">
  <label>repo <input type="text" name="repo" value="{{.Repo}}" required></label>
  <label>upstream <input type="text" name="upstream" value="{{.Upstream}}"></label>
  <label>glob <input type="text" name="glob" value="{{.Glob}}" placeholder="files/*"></label>
  <label>limit <input type="number" name="limit" value="{{.Limit}}" min="1" max="5000"></label>
  <label class="check"><input type="checkbox" name="walk" value="1"{{if .Walk}} checked{{end}}> walk the store</label>
  <button type="submit">List</button>
</form>
{{with .Problem}}<p class="notice warn">{{.}}</p>{{end}}
{{end}}
{{if .Page.Repo}}{{template "listing" .}}{{end}}
{{end}}
```

Create `internal/adminui/templates/search.tmpl`:

```
{{define "content"}}{{with .Page}}
<h1>Search</h1>
<form method="get" action="/_admin/search" class="filters">
  <label>key or package name contains <input type="search" name="q" value="{{.Q}}" required></label>
  <label>limit <input type="number" name="limit" value="{{.Limit}}" min="1" max="5000"></label>
  <label class="check"><input type="checkbox" name="walk" value="1"{{if .Walk}} checked{{end}}> walk the store</label>
  <button type="submit">Search</button>
</form>
{{with .Problem}}<p class="notice warn">{{.}}</p>{{end}}
{{end}}
{{if .Page.Q}}{{template "listing" .}}{{end}}
{{end}}
```

Create `internal/adminui/templates/confirm.tmpl`:

```
{{define "content"}}{{with .Page}}
<section class="panel">
<h1>{{.Verb}} {{.Count}}?</h1>
<dl class="report">
  <dt>action</dt><dd>{{.Verb}}: {{.Effect}}.</dd>
  <dt>repo</dt><dd>{{.Repo}}</dd>
  <dt>what</dt><dd>{{.Scope}}</dd>
  <dt>count</dt><dd>{{.Count}}</dd>
  {{if .Bytes}}<dt>size</dt><dd>{{.Bytes}}</dd>{{end}}
  {{if .Walk}}<dt>source</dt><dd>a walk of the store</dd>{{end}}
</dl>
{{with .Note}}<p class="notice warn">{{.}}</p>{{end}}
{{if .Shown}}
<h3>{{if .More}}the first {{len .Shown}}{{else}}the objects{{end}}</h3>
<ul class="keys">{{range .Shown}}<li class="key">{{.Repo}} / {{.Upstream}} / {{.Key}}</li>{{end}}</ul>
{{if .More}}<p class="muted">and {{.More}} more.</p>{{end}}
{{end}}
<form method="post" action="/_admin/confirm">
<input type="hidden" name="csrf" value="{{$.Token}}">
{{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">
{{end}}<div class="actions">
  <button type="submit"{{if .Purge}} class="danger"{{end}}>Confirm</button>
  <a href="{{.Back}}">Back</a>
</div>
</form>
</section>
{{end}}{{end}}
```

Create `internal/adminui/templates/result.tmpl`:

```
{{define "content"}}{{with .Page}}
<section class="panel">
<h1>{{if .Stopped}}Stopped{{else}}Done{{end}}</h1>
{{if .Purge}}<p>Deleted {{objects .Done}}, {{.Bytes}}.</p>
{{else}}<p>Invalidated {{objects .Done}}: the next request for each revalidates it with its upstream.</p>{{end}}
{{if .Skipped}}<p class="muted">{{.Skipped}} skipped: they were no longer in the store.</p>{{end}}
{{if .Stopped}}<p class="notice warn">The {{if .Purge}}purge{{else}}invalidation{{end}} stopped: {{.Stopped}}.{{if .Purge}} What is counted above is already gone; running it again is safe.{{end}}</p>{{end}}
<p><a href="{{.Back}}">Back to the list</a></p>
</section>
{{end}}{{end}}
```

Create `internal/adminui/templates/blobs.tmpl`:

```
{{define "content"}}{{with .Page}}
<h1>Blobs</h1>
{{if .Dedup}}<section class="facts"><p class="dedup"><b>{{.Dedup}}</b> <span class="muted">by sharing image layers</span></p></section>{{end}}
{{with .Problem}}<p class="notice warn">{{.}}</p>{{end}}
{{if .Rows}}
<p class="muted">{{len .Rows}} blobs, from {{if eq .Source "store"}}a walk of the store{{else}}the index{{end}}{{if .After}}, after {{.After}}{{end}}.</p>
<div class="scroll">
<table>
  <tr><th>digest</th><th class="n">size</th><th class="n">references</th><th>last access</th></tr>
  {{range .Rows}}<tr><td class="key">{{.Hex}}</td><td class="n">{{.Size}}</td><td class="n">{{.References}}</td><td>{{.LastAccess}}</td></tr>
  {{end}}
</table>
</div>
{{else if not .Problem}}<p class="muted">No blob{{if .After}} after {{.After}}{{end}}.</p>{{end}}
<div class="links">{{if .First}}<a href="{{.First}}">first page</a>{{end}}{{if .Next}}<a href="{{.Next}}">next page</a>{{end}}</div>
{{end}}{{end}}
```

Create `internal/adminui/templates/events.tmpl`:

```
{{define "content"}}{{with .Page}}
<h1>Events and upstreams</h1>
<h3>upstreams</h3>
{{if .Repos}}
<div class="scroll">
<table>
  <tr><th>repo</th><th>upstream</th><th>state</th><th>last error</th><th>when</th><th>pull budget</th></tr>
  {{range $r := .Repos}}{{range .Upstreams}}<tr{{if .Bad}} class="warn"{{end}}><td>{{$r.Name}}</td><td>{{.Name}}</td><td>{{if .Bad}}<span class="badge warn">{{.State}}</span>{{else}}{{.State}}{{end}}</td><td>{{.LastError}}</td><td>{{.LastErrorAt}}</td><td>{{.Budget}}</td></tr>
  {{end}}{{end}}
</table>
</div>
{{else}}<p class="muted">No upstream to report on yet.</p>{{end}}
<h3>recent events, newest first</h3>
{{if .Events}}
<div class="scroll">
<table class="events">
  <tr><th>when</th><th>level</th><th>where</th><th>what</th></tr>
  {{range .Events}}<tr{{if .Warn}} class="warn"{{end}}><td>{{.When}}</td><td>{{.Level}}</td><td>{{.Where}}</td><td>{{.Message}}</td></tr>
  {{end}}
</table>
</div>
{{else}}<p class="muted">Nothing notable has happened.</p>{{end}}
{{end}}{{end}}
```

Create `internal/adminui/templates/cleanup.tmpl`:

```
{{define "content"}}{{with .Page}}
<h1>Cleanup</h1>
<section class="panel">
<h3>rules in force</h3>
{{if .Rules}}<dl class="report">{{range .Rules}}<dt>{{.Name}}</dt><dd>{{.Value}}</dd>{{end}}</dl>{{end}}
{{if .Repos}}<h3>unused_days per repo</h3>
<dl class="report">{{range .Repos}}<dt>{{.Name}}</dt><dd>{{.Value}}</dd>{{end}}</dl>{{end}}
<form method="post" action="/_admin/cleanup">
<input type="hidden" name="csrf" value="{{$.Token}}">
<div class="actions"><button type="submit" class="danger">Run cleanup now</button>
<span class="muted">Deletes what the rules above select, now rather than at the scheduled time.</span></div>
</form>
</section>
<section class="panel">
<h3>last report</h3>
{{with .Last}}
<p class="muted">Run from this page at {{.At}}.</p>
<dl class="report">{{range .Entries}}<dt>{{.Name}}</dt><dd>{{.Value}}</dd>{{end}}</dl>
{{if .Truncated}}<p class="muted">The report is longer than this page shows.</p>{{end}}
{{else}}<p class="muted">No cleanup has been run from this page since the instance started; the scheduled passes are in the events.</p>{{end}}
</section>
{{end}}{{end}}
```

Create `internal/adminui/templates/config.tmpl`:

```
{{define "content"}}{{with .Page}}
<h1>Configuration</h1>
<p class="muted">The effective configuration, as <code>kissmirror config show</code> prints it: defaults applied, secrets never shown. It is read-only here; the configuration stays a file.</p>
<pre>{{.Text}}</pre>
{{end}}{{end}}
```

Create `internal/adminui/templates/guides.tmpl`:

```
{{define "content"}}{{with .Page}}
<h1>Guides</h1>
<p class="muted">The integration guides are public at <a href="{{.Index}}">{{.Index}}</a>, written for {{.Host}}, the address this page was reached at.</p>
{{range .Repos}}
<section class="panel" id="repo-{{.Name}}">
<div class="repo-head"><h2>{{.Name}}</h2><span class="badge">{{.Format}}</span><a href="/_admin/objects?repo={{.Name}}">objects</a></div>
<div class="links">{{range .Links}}<a href="{{.URL}}">{{.Title}}</a>{{end}}</div>
</section>
{{else}}
<p class="muted">No guide is available.</p>
{{end}}
{{end}}{{end}}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/adminui/ ./internal/dashboard/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/adminui internal/adminui/templates internal/dashboard internal/dashboard/status.go
git commit -m "feat(adminui,dashboard): every operator page with its template over the dashboard's exported style, the confirmation flow for selections, globs, whole repos and searches, the walk offer, the cookie and CSP per page"
```

---

### Task 6: The dashboard's signed-in variant

Spec §5's first row. The page reads its stylesheet from `dashboard.CSS` instead of carrying it inline, chooses `CSPForms` when the request carries a signed-in operator and `CSP` otherwise, and renders: signed in, the top bar with the operator's links and a sign-out form carrying the CSRF token (obtained through the optional `FormTokens` interface, which `*adminui.UI` implements; when it is implemented, the token alone decides "signed in", one lookup, so the two answers can never disagree), per-repo links to `/_admin/objects?repo=<name>` and to the repo's guides, the files figure linked to the objects page, and a footer line; signed out, a "Sign in" link to `/_admin/login`; with no operator hook at all (no admin UI configured), exactly the step-2 page. `Deps.Operator` (in `status.go`, replaced in Task 5 because the pages implement it) is the only thing the dashboard asks about a request.

**Files:**
- Replace: `internal/dashboard/page.go`
- Replace: `internal/dashboard/page.tmpl`
- Test: `internal/dashboard/operator_test.go`
- Test: `internal/dashboard/plainhttp_test.go`

**Interfaces:**
- Consumes: Task 5's `dashboard.CSS`, `CSP`, `CSPForms`, `OperatorNav`, `FormTokens`, `LoginPath`, `LogoutPath`, `TokenField`; the seeded `dashboard.Operator` and `Deps.Operator`.
- Produces: the three variants of `/` (`operator_test.go` pins them: no UI, signed out, signed in), `page.go`'s `operatorOf` and the per-repo `ObjectsURL`/`GuidesURL`.

- [ ] **Step 1: Write the failing tests**

Create `internal/dashboard/operator_test.go`:

```go
package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeOperator is the admin UI as the dashboard sees it: one answer for
// every request, and the token its forms carry.
type fakeOperator struct {
	signedIn bool
	token    string
}

func (f fakeOperator) SignedIn(r *http.Request) bool    { return f.signedIn }
func (f fakeOperator) FormToken(r *http.Request) string { return f.token }

// operatorOnly implements Operator without FormTokens.
type operatorOnly struct{ signedIn bool }

func (o operatorOnly) SignedIn(r *http.Request) bool { return o.signedIn }

// Without an admin UI the page is step 1's: no sign-in link, no form, and
// the policy that allows no form (step-3 spec §4, acceptance 1).
func TestPageWithoutAnAdminUI(t *testing.T) {
	deps, _ := testDeps(t)
	w := render(t, deps)
	body := w.Body.String()
	for _, bad := range []string{"Sign in", "/_admin/", "<form", "topbar\""} {
		if strings.Contains(body, bad) {
			t.Errorf("the page without an admin UI contains %q", bad)
		}
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != CSP {
		t.Errorf("content security policy %q, want %q", csp, CSP)
	}
}

// Signed out, the page is step 1's plus a "Sign in" link (step-3 spec §5).
func TestPageSignedOut(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{}
	w := render(t, deps)
	body := w.Body.String()
	if !strings.Contains(body, `href="`+LoginPath+`">Sign in</a>`) {
		t.Errorf("the signed-out page has no sign-in link:\n%s", body)
	}
	for _, bad := range []string{"<form", "/_admin/objects", LogoutPath, `class="topbar"`} {
		if strings.Contains(body, bad) {
			t.Errorf("the signed-out page contains %q", bad)
		}
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != CSP {
		t.Errorf("content security policy %q, want %q", csp, CSP)
	}
}

// Signed in, the same page grows the top bar and, per repo, links to its
// objects and its guides; its forms post to this instance, which the
// policy now allows (step-3 spec §5).
func TestPageSignedIn(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{signedIn: true, token: "tok-123"}
	w := render(t, deps)
	body := w.Body.String()
	if csp := w.Header().Get("Content-Security-Policy"); csp != CSPForms {
		t.Errorf("content security policy %q, want %q", csp, CSPForms)
	}
	for _, l := range OperatorNav() {
		if !strings.Contains(body, `href="`+l.URL+`"`) {
			t.Errorf("the top bar has no link to %s", l.URL)
		}
	}
	for _, want := range []string{
		`<form method="post" action="` + LogoutPath + `">`,
		`<input type="hidden" name="` + TokenField + `" value="tok-123">`,
		`href="/_admin/objects?repo=pypi"`, `href="/_admin/objects?repo=tools"`,
		`href="/_admin/guides#repo-pypi"`, `href="/_admin/guides#repo-tools"`,
		"4 211", // the figures stay, linked to the objects page
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the signed-in page does not contain %q", want)
		}
	}
	if strings.Contains(body, "Sign in") {
		t.Error("the signed-in page offers to sign in")
	}
	// Still no script and nothing external, signed in or not.
	for _, bad := range []string{"<script", "javascript:", "url("} {
		if strings.Contains(strings.ToLower(body), bad) {
			t.Errorf("the signed-in page contains %q", bad)
		}
	}
	// The same figures as the public page: the signed-in page adds actions,
	// not numbers (step-3 spec §5).
	if !strings.Contains(body, "numpy") || !strings.Contains(body, "the breaker opened") {
		t.Error("the signed-in page lost the figures")
	}
}

// A repo name reaches a URL: it is escaped there as anywhere else.
func TestPageSignedInEscapesTheRepoInLinks(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Config.Repos[1].Name = "a&b"
	deps.Operator = fakeOperator{signedIn: true, token: "t"}
	body := render(t, deps).Body.String()
	if !strings.Contains(body, `href="/_admin/objects?repo=a%26b"`) {
		t.Errorf("the repo is not escaped in its objects link")
	}
}

// When the operator hands out form tokens, the token decides: one lookup,
// so that "signed in" and "the token" cannot disagree about a session that
// expired in between.
func TestPageSignedInTakesTheTokenAsTheAnswer(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{signedIn: true, token: ""}
	if body := render(t, deps).Body.String(); strings.Contains(body, LogoutPath) || !strings.Contains(body, "Sign in") {
		t.Error("a session without a token rendered the signed-in page")
	}
	// An operator without tokens is asked the plain question.
	deps.Operator = operatorOnly{signedIn: true}
	if body := render(t, deps).Body.String(); !strings.Contains(body, LogoutPath) {
		t.Error("an operator without tokens is never signed in")
	}
}

func TestPageSignedInHead(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Operator = fakeOperator{signedIn: true, token: "t"}
	w := httptest.NewRecorder()
	Handler(deps).ServeHTTP(w, httptest.NewRequest(http.MethodHead, "/", nil))
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Content-Security-Policy") != CSPForms {
		t.Errorf("HEAD signed in: status %d, %d bytes, CSP %q", w.Code, w.Body.Len(), w.Header().Get("Content-Security-Policy"))
	}
}

// Without an admin UI the page keeps step 2's lines, not only its markup
// (step-3 spec §10, acceptance 1): the blocks this step added leave no line
// behind where they show nothing. The places the step touched are counted:
// one blank line between <main> and the header; the header's heading and
// its two badge slots; each repo head's name and its four badge slots.
// Signed out, the sign-in link joins a line rather than adding one.
func TestPageWithoutAnAdminUIKeepsStepTwosLines(t *testing.T) {
	for _, tc := range []struct {
		name     string
		operator Operator
	}{
		{"no admin UI", nil},
		{"signed out", fakeOperator{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, _ := testDeps(t)
			deps.Operator = tc.operator
			lines := strings.Split(render(t, deps).Body.String(), "\n")
			if got := between(lines, "<main>", "<header>"); len(got) != 1 || strings.TrimSpace(got[0]) != "" {
				t.Errorf("between <main> and <header>: %q, want one blank line", got)
			}
			if got := between(lines, "  <h1>", "</header>"); len(got) != 2 {
				t.Errorf("the header's lines after its heading: %q, want the two badge slots", got)
			}
			heads := 0
			for i, l := range lines {
				if !strings.HasPrefix(l, "    <h2>") {
					continue
				}
				heads++
				if got := between(lines[i:], "    <h2>", "  </div>"); len(got) != 4 {
					t.Errorf("repo head %s: lines %q, want the four badge slots", l, got)
				}
			}
			if heads == 0 {
				t.Fatal("no repo head on the page")
			}
		})
	}
}

// between is the lines after the first line that starts with from, up to the
// first line after it that starts with to, both excluded; nil when either
// is missing.
func between(lines []string, from, to string) []string {
	for i, l := range lines {
		if !strings.HasPrefix(l, from) {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(lines[j], to) {
				return lines[i+1 : j]
			}
		}
		return nil
	}
	return nil
}
```

Create `internal/dashboard/plainhttp_test.go`:

```go
package dashboard

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/metrics"
)

// The plain-HTTP warning of step-3 spec §4 is an operator's finding: the
// signed-in page lists it with the other events, and the signed-out page
// carries no hint of it, while the events around it stay public as in step 1.
// /_status, a document for monitoring rather than a page, keeps it.
func TestPlainHTTPWarningIsForOperatorsOnly(t *testing.T) {
	deps, _ := testDeps(t)
	deps.Events = metrics.NewEvents()
	deps.Events.Add(metrics.Event{Level: "warn", Message: AdminUIPlainHTTP})
	deps.Events.Add(metrics.Event{Level: "warn", Repo: "tools", Upstream: "up", Message: "a public finding"})

	deps.Operator = fakeOperator{}
	if body := render(t, deps).Body.String(); strings.Contains(body, "plain HTTP") || !strings.Contains(body, "a public finding") {
		t.Errorf("the signed-out page:\n%s", body)
	}
	deps.Operator = fakeOperator{signedIn: true, token: "tok-123"}
	if body := render(t, deps).Body.String(); !strings.Contains(body, AdminUIPlainHTTP) || !strings.Contains(body, "a public finding") {
		t.Errorf("the signed-in page:\n%s", body)
	}
	if doc := Build(deps); len(doc.Events) != 2 || doc.Events[1].Message != AdminUIPlainHTTP {
		t.Errorf("/_status's events: %+v", doc.Events)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/dashboard/`
Expected: `operator_test.go` fails: the page shows no top bar signed in and no sign-in link signed out, and its CSP never switches.

- [ ] **Step 3: Write the implementation**

Replace `internal/dashboard/page.go`:

```go
package dashboard

import (
	_ "embed"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/guides"
)

//go:embed page.tmpl
var pageTmpl string

// page is the one page of spec §11.3. Like the guides it embeds its style and
// loads nothing from anywhere: an instance in an air gap renders it whole.
// There is no script at all — the refresh is a meta tag, and the sparklines
// are SVG this package draws — so a browser with scripting off sees the same
// page as everyone else.
var page = template.Must(template.New("page").Parse(pageTmpl))

// refreshSeconds is the meta refresh of spec §11.3. It matches the aggregates
// worker's period: refreshing faster would only redraw the same figures.
const refreshSeconds = 30

// Handler serves the dashboard at GET /. `dashboard: false` never reaches it:
// the server keeps its one-line page instead (spec §11.3).
func Handler(d Deps) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowGetHead(w, r) {
			return
		}
		p := build(d, r)
		var b strings.Builder
		if err := page.Execute(&b, p); err != nil {
			http.Error(w, "the dashboard could not be rendered", http.StatusInternalServerError)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		// The signed-in page posts its sign-out form to this instance; the
		// public page posts nothing anywhere (step-3 spec §5).
		if p.Operator != nil {
			h.Set("Content-Security-Policy", CSPForms)
		} else {
			h.Set("Content-Security-Policy", CSP)
		}
		h.Set("Cache-Control", "no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(b.String()))
	})
}

// pageData is what the template is executed with. Everything is preformatted
// here rather than in the template: a figure that is hard to read is a bug in
// Go code, where it can be tested, not in an expression buried in HTML.
type pageData struct {
	CSS             template.CSS
	Version         string
	Uptime          string
	IndexRebuilding bool
	LowDisk         bool
	Store           storeLine
	Downloads       int
	FiguresAt       string
	RefreshSeconds  int
	GuidesURL       string
	Repos           []pageRepo
	Events          []pageEvent
	// SignIn is the "Sign in" link of a signed-out page when the instance
	// has an admin UI, "" without one: the page is then exactly step 1's.
	SignIn string
	// Operator is the signed-in page's top bar, nil on the public page.
	Operator *pageOperator
}

// pageOperator is what the signed-in variant adds at the top (step-3 spec
// §5): the operator's pages and the sign-out form with its token.
type pageOperator struct {
	Links  []NavLink
	Logout string
	Token  string
}

type storeLine struct {
	Size      string
	Max       string // "" when there is no limit
	Percent   int    // of max_size, -1 without one
	DiskFree  string
	DiskTotal string
	DiskKnown bool // false before the first snapshot: "free of 0 B" is worse than nothing
	// Dedup is the line of the shared blob tree (OCI spec §9), "" when the
	// store holds no blob: a line of zeroes would be noise on every
	// instance that serves no image.
	Dedup string
}

type pageRepo struct {
	Name, Format             string
	Unconfigured             bool
	Downloads                int
	Upstreams                []pageUpstream
	Size, Objects, Packages  string
	Day, Total               pageCounters
	Requests, Ratio          template.HTML
	PeakRequests, HoursShown string
	Top                      []PackageDoc
	Platforms                string // "" for a repo that holds no image manifest
	Guide                    *pageGuide
	Links                    []pageLink
	// ObjectsURL and GuidesURL are the repo's links on the signed-in page:
	// its objects in the admin UI, and its entry of the guides index there.
	// Both are "" on the public page.
	ObjectsURL, GuidesURL string
}

type pageUpstream struct {
	Name, State, Detail string
	Bad                 bool
	// Budget is Docker Hub's pull budget as the upstream last announced it
	// (OCI spec §7.3), "" for an upstream that announced none.
	Budget string
}

type pageCounters struct {
	Requests, Hits, Misses, Stale, NotFound, Denied, Errors string
	UpstreamRequests, UpstreamErrors                        string
	Ratio                                                   string
	Served, Fetched, Saved                                  string
}

// pageGuide is the snippet the page shows for a repo. Only what the template
// renders is here: the links beside it carry the titles and the URLs.
type pageGuide struct {
	Purpose, Body        string
	MissingSnippetReason string
}

type pageLink struct{ Env, Title, URL string }

type pageEvent struct {
	When, Level, Where, Message string
	Warn                        bool
}

// build turns the document into what the template shows.
func build(d Deps, r *http.Request) pageData {
	doc := Build(d)
	host := ""
	if r != nil {
		host = guides.HostFrom(r, d.Trusted)
	}
	p := pageData{
		CSS: template.CSS(CSS), Version: doc.Version, Uptime: humanDuration(time.Duration(doc.UptimeSeconds) * time.Second),
		IndexRebuilding: !doc.IndexReady, LowDisk: doc.LowDisk,
		Downloads: doc.DownloadsInFlight, RefreshSeconds: refreshSeconds, GuidesURL: guides.Path,
		Store: storeLine{
			Size: humanBytes(doc.Store.Bytes), Percent: -1,
			DiskFree: humanBytes(int64(doc.Store.DiskFreeBytes)), DiskTotal: humanBytes(int64(doc.Store.DiskTotalBytes)),
		},
		FiguresAt: "not collected yet",
	}
	if doc.Store.MaxBytes > 0 {
		p.Store.Max = humanBytes(doc.Store.MaxBytes)
		p.Store.Percent = percentOf(doc.Store.Bytes, doc.Store.MaxBytes)
	}
	if doc.Store.DiskTotalBytes > 0 {
		p.Store.DiskKnown = true
	}
	if s := doc.Store; s.Blobs > 0 {
		p.Store.Dedup = fmt.Sprintf("%s blobs, %s, referenced %s times, %s saved",
			count(s.Blobs), humanBytes(s.BlobBytes), count(s.BlobReferences), humanBytes(s.BlobSavedBytes))
	}
	if doc.FiguresAt != nil {
		p.FiguresAt = doc.FiguresAt.Format(time.RFC3339)
	}
	if r != nil {
		p.SignIn, p.Operator = operatorOf(d, r)
	}

	for _, rd := range doc.Repos {
		pr := pageRepo{
			Name: rd.Name, Format: rd.Format, Unconfigured: !rd.Configured, Downloads: rd.DownloadsInFlight,
			Size: humanBytes(rd.Bytes), Objects: count(rd.Objects), Packages: count(rd.Packages),
			Day: countersLine(rd.Day), Total: countersLine(rd.Total), Top: rd.TopPackages,
			Platforms: platformsLine(rd.Platforms),
		}
		for _, up := range rd.Upstreams {
			// "up" is the state, and a past failure is said as a past failure.
			// An upstream that refused one connection and has not been asked
			// since is not "recovered": nothing recovered, nobody tried. The
			// message itself is in the title, where it does not push the
			// badges of a repo with several upstreams off the line.
			pu := pageUpstream{Name: up.Name, State: "up"}
			if up.BreakerOpen {
				pu.State, pu.Bad = "breaker open", true
			}
			if up.LastError != "" {
				pu.Detail = up.LastError
				when := ""
				if up.LastErrorAt != nil {
					when = " " + up.LastErrorAt.Format(time.RFC3339)
					pu.Detail += " (" + up.LastErrorAt.Format(time.RFC3339) + ")"
				}
				pu.State += " · last error" + when
			}
			if up.RateLimitLimit != 0 && up.RateLimitRemaining != nil && up.RateLimitAt != nil {
				pu.Budget = fmt.Sprintf("pull budget %s of %s, seen %s",
					count(*up.RateLimitRemaining), count(up.RateLimitLimit), up.RateLimitAt.Format(time.RFC3339))
			}
			pr.Upstreams = append(pr.Upstreams, pu)
		}
		requests := make([]float64, 0, len(rd.Hourly))
		ratios := make([]float64, 0, len(rd.Hourly))
		for _, h := range rd.Hourly {
			requests = append(requests, float64(h.ClientRequests))
			ratios = append(ratios, h.HitRatio) // -1 for an hour with nothing to divide
		}
		peak := 0.0
		for _, v := range requests {
			peak = math.Max(peak, v)
		}
		pr.Requests = sparkline(requests, peak, false)
		pr.Ratio = sparkline(ratios, 1, true)
		pr.PeakRequests = count(int64(peak))
		pr.HoursShown = strconv.Itoa(len(rd.Hourly))
		pr.Guide, pr.Links = guideFor(d, rd.Name, host)
		if p.Operator != nil {
			pr.ObjectsURL = "/_admin/objects?" + url.Values{"repo": {rd.Name}}.Encode()
			pr.GuidesURL = "/_admin/guides#repo-" + rd.Name
		}
		p.Repos = append(p.Repos, pr)
	}

	for _, e := range doc.Events {
		if p.Operator == nil && e.Message == AdminUIPlainHTTP {
			// An operator's finding, which the public page does not
			// advertise (step-3 spec §4); /_status, a document for
			// monitoring, keeps it.
			continue
		}
		where := e.Repo
		if e.Upstream != "" {
			where = strings.TrimPrefix(where+"/"+e.Upstream, "/")
		}
		p.Events = append(p.Events, pageEvent{
			When: e.Time.Format(time.RFC3339), Level: e.Level, Where: where,
			Message: e.Message, Warn: e.Level == "warn" || e.Level == "error",
		})
	}
	return p
}

// operatorOf decides between the public page and the signed-in one (step-3
// spec §5). Without an admin UI there is neither a link nor a bar. When the
// UI hands out form tokens, the token is the answer: one lookup, so that
// "signed in" and "the token" cannot disagree about a session that expired
// between two questions.
func operatorOf(d Deps, r *http.Request) (string, *pageOperator) {
	if d.Operator == nil {
		return "", nil
	}
	token, signedIn := "", false
	if ft, ok := d.Operator.(FormTokens); ok {
		token = ft.FormToken(r)
		signedIn = token != ""
	} else {
		signedIn = d.Operator.SignedIn(r)
	}
	if !signedIn {
		return LoginPath, nil
	}
	return "", &pageOperator{Links: OperatorNav(), Logout: LogoutPath, Token: token}
}

// guideFor is the repo's default guide — its format's first environment — and
// the links to every guide it has (spec §11.3). A user who has just installed
// KissMirror lands on this page: the snippet to copy must be on it.
func guideFor(d Deps, repo, host string) (*pageGuide, []pageLink) {
	if d.Guides == nil || d.Config == nil {
		return nil, nil
	}
	cfgRepo := d.Config.Repo(repo)
	if cfgRepo == nil {
		return nil, nil
	}
	envs := d.Guides.Envs(cfgRepo.Format)
	links := make([]pageLink, 0, len(envs))
	for _, env := range envs {
		links = append(links, pageLink{Env: env, Title: env, URL: guides.Path + repo + "/" + env})
	}
	if len(envs) == 0 {
		return nil, nil
	}
	env := envs[0]
	g, err := d.Guides.Render(cfgRepo.Format, env, guides.DataForHost(host, cfgRepo, d.Config.OCI.DefaultRepo))
	if err != nil {
		// A broken template must not take the page with it; the guides
		// endpoint reports it in its own way.
		return &pageGuide{MissingSnippetReason: "this guide could not be rendered"}, links
	}
	pg := &pageGuide{Purpose: g.Purpose}
	if len(g.Snippets) > 0 {
		pg.Body = g.Snippets[0].Body
	} else {
		pg.MissingSnippetReason = "this guide has no snippet yet"
	}
	for i, l := range links {
		if l.Env == env {
			links[i].Title = g.Title
		}
	}
	return pg, links
}

// platformsLine is a repo's platforms, the most common first: the line that
// tells an operator that arm64 runners pull through this instance (OCI spec
// §8). Ties are broken by name, so that the line does not shuffle on every
// refresh.
func platformsLine(platforms map[string]int64) string {
	names := make([]string, 0, len(platforms))
	for name := range platforms {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := platforms[names[i]], platforms[names[j]]
		return a > b || (a == b && names[i] < names[j])
	})
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = name + " (" + count(platforms[name]) + ")"
	}
	return strings.Join(parts, " · ")
}

func countersLine(c CountersDoc) pageCounters {
	return pageCounters{
		Requests: count(c.ClientRequests), Hits: count(c.Hits), Misses: count(c.Misses),
		Stale: count(c.Stale), NotFound: count(c.NotFound), Denied: count(c.Denied), Errors: count(c.Errors),
		UpstreamRequests: count(c.UpstreamRequests), UpstreamErrors: count(c.UpstreamErrors),
		Ratio:   percentString(c.HitRatio),
		Served:  humanBytes(c.BytesFromCache + c.BytesFromUpstream),
		Fetched: humanBytes(c.BytesFetched), Saved: humanBytes(c.BytesSaved),
	}
}

// sparkline draws one series as an SVG polyline, on the server (spec §11.3).
// A point below zero is a gap — an hour whose ratio has nothing to divide —
// and breaks the line rather than dropping it to the floor, which would read
// as an outage that did not happen.
func sparkline(values []float64, max float64, asRatio bool) template.HTML {
	const w, h, pad = 280.0, 44.0, 3.0
	if len(values) == 0 {
		return template.HTML(`<svg class="spark" viewBox="0 0 280 44" role="img" aria-label="no history"></svg>`)
	}
	if max <= 0 {
		max = 1
	}
	step := (w - 2*pad) / math.Max(1, float64(len(values)-1))
	var segments []string
	var current []string
	flush := func() {
		if len(current) > 1 {
			segments = append(segments, `<polyline points="`+strings.Join(current, " ")+`"/>`)
		} else if len(current) == 1 {
			// One lonely point still deserves a mark, or an instance with a
			// single hour of traffic draws an empty box.
			f := strings.Fields(strings.ReplaceAll(current[0], ",", " "))
			segments = append(segments, `<circle cx="`+f[0]+`" cy="`+f[1]+`" r="1.6"/>`)
		}
		current = nil
	}
	for i, v := range values {
		if v < 0 {
			flush()
			continue
		}
		x := pad + float64(i)*step
		y := h - pad - (v/max)*(h-2*pad)
		current = append(current, num(x)+","+num(y))
	}
	flush()
	label := "requests per hour, peak " + strconv.FormatFloat(max, 'f', -1, 64)
	if asRatio {
		label = "hit ratio per hour, 0 to 100%"
	}
	return template.HTML(`<svg class="spark" viewBox="0 0 280 44" preserveAspectRatio="none" role="img" aria-label="` +
		template.HTMLEscapeString(label) + `">` + strings.Join(segments, "") + `</svg>`)
}

func num(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) }

// humanBytes prints a size the way an operator reads it. Binary units,
// because that is what `max_size` and `min_free` are parsed in.
func humanBytes(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " B"
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	v := float64(n)
	i := -1
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	if v >= 100 {
		return strconv.FormatFloat(v, 'f', 0, 64) + " " + units[i]
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + " " + units[i]
}

// count groups digits so that a seven-figure number can be read at a glance.
func count(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ' ')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}

func percentOf(part, whole int64) int {
	if whole <= 0 {
		return -1
	}
	return int(math.Round(float64(part) / float64(whole) * 100))
}

// percentString renders a ratio, with an em dash for "nothing to divide": a
// fresh instance has no hit ratio, and showing 0 % would read as a failure.
func percentString(r float64) string {
	if r < 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f %%", r*100)
}

// humanDuration is an uptime: the two largest units, which is what an
// operator glances at.
func humanDuration(d time.Duration) string {
	if d < time.Second {
		return "just started"
	}
	days := int(d / (24 * time.Hour))
	hours := int(d/time.Hour) % 24
	minutes := int(d/time.Minute) % 60
	seconds := int(d/time.Second) % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh", days, hours)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm %ds", minutes, seconds)
	}
	return fmt.Sprintf("%ds", seconds)
}
```

Replace `internal/dashboard/page.tmpl`:

```
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="{{.RefreshSeconds}}">
<title>KissMirror</title>
<style>{{.CSS}}</style>
</head>
<body>
<main>
{{- with .Operator}}
<nav class="topbar">
  <a class="home" href="/" aria-current="page">KissMirror</a>
  {{range .Links}}<a href="{{.URL}}">{{.Name}}</a>
  {{end}}<form method="post" action="{{.Logout}}"><input type="hidden" name="csrf" value="{{.Token}}"><button type="submit">sign out</button></form>
</nav>
{{- end}}

<header>
  <h1>KissMirror <span>{{.Version}}</span></h1>
  {{if .IndexRebuilding}}<span class="badge warn">index rebuilding</span>{{end}}
  {{if .LowDisk}}<span class="badge warn">low disk: not caching</span>{{end}}
  {{- with .SignIn}}<a class="signin" href="{{.}}">Sign in</a>{{end}}
</header>

<section class="facts">
  <div class="fact"><small>uptime</small><b>{{.Uptime}}</b></div>
  <div class="fact"><small>store</small><b>{{.Store.Size}}{{if .Store.Max}} / {{.Store.Max}}{{end}}</b></div>
  {{if ge .Store.Percent 0}}<div class="fact"><small>of max_size</small><b>{{.Store.Percent}} %</b></div>{{end}}
  <div class="fact"><small>disk free</small><b>{{.Store.DiskFree}}{{if .Store.DiskKnown}} of {{.Store.DiskTotal}}{{end}}</b></div>
  <div class="fact"><small>downloads in flight</small><b>{{.Downloads}}</b></div>
  <div class="fact"><small>figures</small><b>{{.FiguresAt}}</b></div>
  {{if .Store.Dedup}}<p class="dedup"><b>{{.Store.Dedup}}</b> <span class="muted">by sharing image layers; the store size counts each blob once, each repo's size counts it once per reference</span></p>{{end}}
</section>

{{range .Repos}}
<section class="repo">
  <div class="repo-head">
    <h2>{{.Name}}</h2>
    {{if .Format}}<span class="badge">{{.Format}}</span>{{end}}
    {{if .Unconfigured}}<span class="badge warn">no longer configured</span>{{end}}
    {{range .Upstreams}}<span class="badge{{if .Bad}} warn{{end}}" title="{{.Detail}}">{{.Name}}: {{.State}}</span>{{end}}
    {{if gt .Downloads 0}}<span class="badge">{{.Downloads}} downloading</span>{{end}}
    {{- if .ObjectsURL}}<span class="links"><a href="{{.ObjectsURL}}">objects</a><a href="{{.GuidesURL}}">guides</a></span>{{end}}
  </div>

  <h3>store</h3>
  <div class="grid">
    <div class="fact"><small>size</small><b>{{.Size}}</b></div>
    <div class="fact"><small>files</small><b>{{if .ObjectsURL}}<a href="{{.ObjectsURL}}">{{.Objects}}</a>{{else}}{{.Objects}}{{end}}</b></div>
    <div class="fact"><small>packages</small><b>{{.Packages}}</b></div>
  </div>
  {{if .Platforms}}<p class="muted">platforms: {{.Platforms}}</p>{{end}}
  {{range .Upstreams}}{{if .Budget}}<p class="muted">{{.Name}}: {{.Budget}}</p>{{end}}{{end}}

  <h3>traffic</h3>
  <div style="overflow-x:auto">
  <table>
    <tr><th>period</th><th class="n">requests</th><th class="n">hit ratio</th><th class="n">hits</th><th class="n">misses</th><th class="n">stale</th><th class="n">not found</th><th class="n">denied</th><th class="n">errors</th><th class="n">upstream</th><th class="n">up. errors</th><th class="n">served</th><th class="n">fetched</th><th class="n">saved</th></tr>
    <tr><th>24 hours</th><td class="n">{{.Day.Requests}}</td><td class="n">{{.Day.Ratio}}</td><td class="n">{{.Day.Hits}}</td><td class="n">{{.Day.Misses}}</td><td class="n">{{.Day.Stale}}</td><td class="n">{{.Day.NotFound}}</td><td class="n">{{.Day.Denied}}</td><td class="n">{{.Day.Errors}}</td><td class="n">{{.Day.UpstreamRequests}}</td><td class="n">{{.Day.UpstreamErrors}}</td><td class="n">{{.Day.Served}}</td><td class="n">{{.Day.Fetched}}</td><td class="n">{{.Day.Saved}}</td></tr>
    <tr><th>all time</th><td class="n">{{.Total.Requests}}</td><td class="n">{{.Total.Ratio}}</td><td class="n">{{.Total.Hits}}</td><td class="n">{{.Total.Misses}}</td><td class="n">{{.Total.Stale}}</td><td class="n">{{.Total.NotFound}}</td><td class="n">{{.Total.Denied}}</td><td class="n">{{.Total.Errors}}</td><td class="n">{{.Total.UpstreamRequests}}</td><td class="n">{{.Total.UpstreamErrors}}</td><td class="n">{{.Total.Served}}</td><td class="n">{{.Total.Fetched}}</td><td class="n">{{.Total.Saved}}</td></tr>
  </table>
  </div>

  <h3>last {{.HoursShown}} hours</h3>
  <div class="sparks">
    <div class="sparkbox"><small class="muted">requests per hour — peak {{.PeakRequests}}</small>{{.Requests}}</div>
    <div class="sparkbox"><small class="muted">hit ratio per hour — 0 to 100 %</small>{{.Ratio}}</div>
  </div>

  {{if .Top}}
  <h3>most downloaded packages</h3>
  <table>
    <tr><th>package</th><th class="n">downloads</th></tr>
    {{range .Top}}<tr><td>{{.Name}}</td><td class="n">{{.Hits}}</td></tr>{{end}}
  </table>
  {{end}}

  {{with .Guide}}
  <h3>point a client at this repo</h3>
  {{if .Purpose}}<p class="muted">{{.Purpose}}</p>{{end}}
  {{if .Body}}<pre>{{.Body}}</pre>{{else}}<p class="muted">{{.MissingSnippetReason}}</p>{{end}}
  {{end}}
  {{if .Links}}
  <div class="links">{{range .Links}}<a href="{{.URL}}">{{.Title}}</a>{{end}}</div>
  {{end}}
</section>
{{else}}
<section class="repo"><p class="muted">No repository is enabled.</p></section>
{{end}}

<h3>recent events</h3>
{{if .Events}}
<div style="overflow-x:auto">
<table class="events">
  <tr><th>when</th><th>level</th><th>where</th><th>what</th></tr>
  {{range .Events}}<tr{{if .Warn}} class="warn"{{end}}><td>{{.When}}</td><td>{{.Level}}</td><td>{{.Where}}</td><td>{{.Message}}</td></tr>{{end}}
</table>
</div>
{{else}}
<p class="muted">Nothing notable has happened.</p>
{{end}}

<footer>
  {{if .Operator}}Signed in: the operator's pages are in the bar at the top, and each repo links to its objects.{{else}}Read-only; every change goes through the admin listener on loopback.{{end}}
  This page refreshes every {{.RefreshSeconds}} seconds.
  <a href="{{.GuidesURL}}">Integration guides</a> · <a href="/_status">/_status</a> · <a href="/_metrics">/_metrics</a>
</footer>

</main>
</body>
</html>
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./internal/dashboard/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/dashboard internal/dashboard/page.go internal/dashboard/page.tmpl
git commit -m "feat(dashboard): the signed-in variant of the page: top bar, sign-out form with the token, per-repo objects and guides links, the CSP switching on the operator; the signed-out page unchanged"
```

---

### Task 7: `serve` wired, the plain-HTTP warning, the integration test

`serve` builds `admin.NewService` once (its cleanup closure keeps the workers' `ErrIndexNotReady` mapped to the admin API's) and hands it to `admin.APIHandler` for the loopback socket and, only when `cfg.AdminUI.Enabled()`, to `adminui.New` with the dashboard's `Build` for the status, the guides registry, the trusted-proxies predicate, `server.ClientAddr` for the limiter's address, the logger and `adminLimiterWait`, an unexported package variable that only the integration test sets (zero means the ten-second default, no flag, no environment variable, the same pattern as `shutdownGrace`). `deps.Operator` and `Options.AdminUI` are set only when enabled, because a non-nil operator hook makes the signed-out page show "Sign in", which acceptance criterion 1 forbids. At start, next to the not-loopback warning, `warnAdminUIOverPlainHTTP` logs the sentence of spec §4 and records the event when the UI is on and the listener has no TLS; the signed-out dashboard hides that one event (Task 6), while `/_status`, the events page and the signed-in dashboard keep it.

The integration test drives the real `serve` in-process with a password file, a cookie jar and the CSRF token parsed out of the forms, and covers spec §10's list end to end: the signed-out page, sign-in and the cookie flags, the signed-in page, listing and search, a purge through the confirmation page (the first step deletes nothing; afterwards the object is gone from the UI, from the loopback API and is fetched again from the upstream), an invalidation of a glob (a second read was a hit before, goes upstream after), a wrong token and a cross-site POST refused, a client without the cookie sent to the login, cleanup with its report, the configuration page without the password, the guides and events pages, sign-out with the old cookie refused afterwards, five wrong passwords then a sixth attempt measured slower than the limiter's wait and the right password accepted after it, the warning in `/_status` and the log, and the password absent from every page, the log and `/_status`. A second test proves that without `admin_ui` nothing of this exists.

**Files:**
- Replace: `cmd/kissmirror/serve_cmd.go`
- Test: `cmd/kissmirror/serve_adminui_test.go`

**Interfaces:**
- Consumes: everything above: `admin.NewService`, `admin.APIHandler`, `adminui.New`, `dashboard.Deps.Operator`, `server.Options.AdminUI`, `dashboard.AdminUIPlainHTTP`.
- Produces: the running admin UI; `adminLimiterWait`; `warnAdminUIOverPlainHTTP`.

- [ ] **Step 1: Write the failing tests**

Create `cmd/kissmirror/serve_adminui_test.go`:

```go
package main

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
)

// uiPassword is the admin UI's secret in these tests. It is distinctive, so
// that finding it anywhere it must not be (a log line, an event, a page) is
// a plain substring test (step-3 spec §9).
const uiPassword = "kiss-mirror-admin-secret-4711"

// plainHTTPSentence is the event of step-3 spec §4, recorded when a sign-in
// arrived over plain HTTP, and plainHTTPStartSentence the start-up log line
// for an instance where no sign-in can arrive protected. They are written out
// here rather than taken from the code, so that a change to a sentence is a
// change to the spec that this test notices.
const (
	plainHTTPSentence      = "the admin UI was signed in to over plain HTTP: the password travelled in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"
	plainHTTPStartSentence = "the admin UI is enabled over plain HTTP: every sign-in will send the password in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"
)

// countingUpstream serves fixed files and counts the requests for each path,
// so that a test can tell a purged or invalidated object, which is fetched or
// revalidated again, from one served out of the cache.
type countingUpstream struct {
	mu    sync.Mutex
	files map[string]string
	hits  map[string]int
}

func newCountingUpstream(t *testing.T, files map[string]string) (*countingUpstream, *httptest.Server) {
	t.Helper()
	c := &countingUpstream{files: files, hits: map[string]int{}}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.hits[r.URL.Path]++
		body, ok := c.files[r.URL.Path]
		c.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(up.Close)
	return c, up
}

func (c *countingUpstream) count(path string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits[path]
}

// browser is an operator's browser: a cookie jar, and redirects left to the
// test, which asserts where each one points. Every page it reads is kept, so
// that the test can check at the end that none of them held the password.
type browser struct {
	t      *testing.T
	origin string
	c      *http.Client

	mu    sync.Mutex
	pages []string
}

func newBrowser(t *testing.T, in *instance) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, origin: "http://" + in.addr, c: &http.Client{
		Jar:     jar,
		Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

// do sends one request and returns the answer with its body read.
func (b *browser) do(req *http.Request) (*http.Response, string) {
	b.t.Helper()
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	b.mu.Lock()
	b.pages = append(b.pages, string(body))
	b.mu.Unlock()
	return resp, string(body)
}

func (b *browser) get(path string, header ...string) (*http.Response, string) {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodGet, b.origin+path, nil)
	if err != nil {
		b.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return b.do(req)
}

// post submits a form the way a browser does: with an Origin that names the
// page's own origin, unless the test gives another one.
func (b *browser) post(path string, form url.Values, header ...string) (*http.Response, string) {
	b.t.Helper()
	req, err := http.NewRequest(http.MethodPost, b.origin+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", b.origin)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return b.do(req)
}

// signIn posts the login form and returns the answer.
func (b *browser) signIn(password string) *http.Response {
	b.t.Helper()
	resp, _ := b.post("/_admin/login", url.Values{"password": {password}})
	return resp
}

// csrfRE finds the form token of a page; every POST form of the UI carries
// it under this name (dashboard.TokenField).
var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]*)"`)

func csrfOf(t *testing.T, page string) string {
	t.Helper()
	m := csrfRE.FindStringSubmatch(page)
	if m == nil || m[1] == "" {
		t.Fatalf("no form token on the page:\n%s", page)
	}
	return html.UnescapeString(m[1])
}

// inputRE matches the inputs the UI's forms carry: hidden fields and the
// listing's checkboxes. The templates write the three attributes in this
// order.
var inputRE = regexp.MustCompile(`<input type="(hidden|checkbox)" name="([^"]+)" value="([^"]*)"`)

// formOf reads the POST form of a page whose action is the given path: its
// hidden fields, and the values of its checkboxes, by the key each one
// selects. It is what a browser would submit, minus the operator's choice.
func formOf(t *testing.T, page, action string) (url.Values, map[string]string) {
	t.Helper()
	start := strings.Index(page, `<form method="post" action="`+action+`">`)
	if start < 0 {
		t.Fatalf("no form posting to %s on the page:\n%s", action, page)
	}
	end := strings.Index(page[start:], "</form>")
	if end < 0 {
		t.Fatalf("the form posting to %s is not closed", action)
	}
	hidden, boxes := url.Values{}, map[string]string{}
	for _, m := range inputRE.FindAllStringSubmatch(page[start:start+end], -1) {
		name, value := m[2], html.UnescapeString(m[3])
		if m[1] == "hidden" {
			hidden.Add(name, value)
			continue
		}
		sel, err := url.ParseQuery(value)
		if err != nil {
			t.Fatalf("a checkbox value is not a query string: %q", value)
		}
		boxes[sel.Get("key")] = value
	}
	return hidden, boxes
}

// wantRedirect asserts a 303 to the given location.
func wantRedirect(t *testing.T, what string, resp *http.Response, location string) {
	t.Helper()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != location {
		t.Fatalf("%s: status %d, Location %q; want 303 to %s", what, resp.StatusCode, resp.Header.Get("Location"), location)
	}
}

// startServeWithUI runs `serve` with the admin UI on, its password in a
// file, every request logged and the limiter's wait shortened; extraYAML is
// added to the configuration.
func startServeWithUI(t *testing.T, upURL string, extraYAML ...string) *instance {
	t.Helper()
	pw := filepath.Join(t.TempDir(), "admin-password")
	// The trailing newline is what an editor leaves; the loader strips it
	// (§4), so the password is the line without it.
	if err := os.WriteFile(pw, []byte(uiPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The wait is shortened before the server starts and restored after it
	// has stopped (the cleanups run in reverse order), so that only one
	// goroutine touches the variable at a time.
	saved := adminLimiterWait
	t.Cleanup(func() { adminLimiterWait = saved })
	adminLimiterWait = 10 * time.Millisecond
	yaml := fmt.Sprintf("log: { requests: all }\nadmin_ui: { password_file: %q }", pw)
	for _, y := range extraYAML {
		yaml += "\n" + y
	}
	return startServeWith(t, t.TempDir(), upURL, yaml)
}

// The operator's routine against the real binary (step-3 spec §10, the
// integration tier; acceptance criteria 2 to 6): sign in, list, search, purge
// one object through the confirmation page, invalidate a glob, run cleanup,
// read the configuration and the guides, sign out; a browser without the
// session and a cross-site form refused; the rate limit hit and released;
// the plain-HTTP warning; the password nowhere.
func TestServeAdminUI(t *testing.T) {
	origin, up := newCountingUpstream(t, map[string]string{
		"/dist/a.tar.gz": "the a bytes",
		"/dist/b.tar.gz": "the b bytes",
		"/docs/c.txt":    "the c text",
	})
	in := startServeWithUI(t, up.URL)
	for _, p := range []string{"/tools/dist/a.tar.gz", "/tools/dist/b.tar.gz", "/tools/docs/c.txt"} {
		if resp, _ := in.get(p); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", p, resp.StatusCode)
		}
	}
	// A second read of c.txt is served from the cache, which is what the
	// invalidation below changes.
	if resp, _ := in.get("/tools/docs/c.txt"); resp.StatusCode != http.StatusOK || origin.count("/docs/c.txt") != 1 {
		t.Fatalf("the cached c.txt: status %d, upstream asked %d times", resp.StatusCode, origin.count("/docs/c.txt"))
	}

	op := newBrowser(t, in)

	// Signed out, the dashboard offers the sign-in and forbids forms (§5),
	// and carries no hint of the plain-HTTP warning (§4).
	resp, body := op.get("/")
	if !strings.Contains(body, `href="/_admin/login"`) || strings.Contains(body, "sign out") || strings.Contains(body, "plain HTTP") ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'none'") {
		t.Fatalf("the signed-out dashboard: CSP %q\n%s", resp.Header.Get("Content-Security-Policy"), body)
	}
	if resp, _ := op.get("/_admin/objects?repo=tools"); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Fatalf("objects signed out: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// Nobody has signed in yet, so no password has crossed the network: the
	// start-up only logs its reminder, and records no event (§4).
	if _, status := in.get("/_status"); strings.Contains(status, "admin UI") {
		t.Fatalf("/_status has an admin UI event before any sign-in:\n%s", status)
	}

	// Sign in over plain HTTP: the cookie of §6, then the dashboard's
	// signed-in variant, whose events include the warning that sign-in
	// recorded.
	resp = op.signIn(uiPassword)
	wantRedirect(t, "sign in", resp, "/")
	var session *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "kissmirror_admin" {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode || session.Secure || session.MaxAge != 0 {
		t.Fatalf("the session cookie: %+v", session)
	}
	resp, body = op.get("/")
	if !strings.Contains(body, "sign out") || !strings.Contains(body, `/_admin/objects?repo=tools`) ||
		strings.Contains(body, `href="/_admin/login"`) || !strings.Contains(body, plainHTTPSentence) ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self'") {
		t.Fatalf("the signed-in dashboard: CSP %q\n%s", resp.Header.Get("Content-Security-Policy"), body)
	}

	// List the repo. The index is written behind the requests, so the page
	// is read until it shows all three objects.
	eventually(t, "the three objects on the objects page", func() bool {
		resp, body = op.get("/_admin/objects?repo=tools")
		return resp.StatusCode == http.StatusOK && strings.Contains(body, "dist/a.tar.gz") &&
			strings.Contains(body, "dist/b.tar.gz") && strings.Contains(body, "docs/c.txt")
	})
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'self'") {
		t.Errorf("the objects page's CSP: %q", resp.Header.Get("Content-Security-Policy"))
	}
	// Find a package by name (acceptance 2), across repos.
	if resp, body := op.get("/_admin/search?q=b.tar"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "dist/b.tar.gz") || strings.Contains(body, "dist/a.tar.gz") {
		t.Fatalf("search: %d\n%s", resp.StatusCode, body)
	}

	// Purge one object through the confirmation page (§5): the first step
	// shows what will be done and changes nothing, the second does it.
	form, boxes := formOf(t, body, "/_admin/confirm")
	if boxes["dist/a.tar.gz"] == "" {
		t.Fatalf("no checkbox for dist/a.tar.gz: %v", boxes)
	}
	form.Set("do", "purge-selected")
	form.Add("sel", boxes["dist/a.tar.gz"])
	resp, body = op.post("/_admin/confirm", form)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Purge 1 object?") || !strings.Contains(body, "dist/a.tar.gz") {
		t.Fatalf("the purge's confirmation: %d\n%s", resp.StatusCode, body)
	}
	if _, body := op.get("/_admin/objects?repo=tools"); !strings.Contains(body, "dist/a.tar.gz") {
		t.Fatal("the confirmation page purged before Confirm")
	}
	confirm, _ := formOf(t, body, "/_admin/confirm")
	resp, body = op.post("/_admin/confirm", confirm)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Deleted 1 object") {
		t.Fatalf("the purge: %d\n%s", resp.StatusCode, body)
	}
	// Gone: from the UI's listing, from the admin API the CLI reads (one
	// service, two fronts, §7), and from the cache, which fetches it again.
	if _, body := op.get("/_admin/objects?repo=tools"); strings.Contains(body, "dist/a.tar.gz") || !strings.Contains(body, "dist/b.tar.gz") {
		t.Fatalf("the listing after the purge:\n%s", body)
	}
	if keys := apiKeys(t, in, "tools"); strings.Contains(keys, "dist/a.tar.gz") || !strings.Contains(keys, "dist/b.tar.gz") {
		t.Fatalf("the admin API after the purge: %s", keys)
	}
	if resp, got := in.get("/tools/dist/a.tar.gz"); resp.StatusCode != http.StatusOK || got != "the a bytes" || origin.count("/dist/a.tar.gz") != 2 {
		t.Fatalf("the purged object: %d %q, upstream asked %d times", resp.StatusCode, got, origin.count("/dist/a.tar.gz"))
	}

	// Invalidate a glob: the listing filtered by it, "Invalidate everything
	// matching", Confirm; the next read of the object revalidates it.
	_, body = op.get("/_admin/objects?" + url.Values{"repo": {"tools"}, "glob": {"docs/*"}}.Encode())
	form, _ = formOf(t, body, "/_admin/confirm")
	form.Set("do", "invalidate-matching")
	resp, body = op.post("/_admin/confirm", form)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Invalidate 1 object?") || !strings.Contains(body, "docs/*") {
		t.Fatalf("the invalidation's confirmation: %d\n%s", resp.StatusCode, body)
	}
	confirm, _ = formOf(t, body, "/_admin/confirm")
	resp, body = op.post("/_admin/confirm", confirm)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Invalidated 1 object") {
		t.Fatalf("the invalidation: %d\n%s", resp.StatusCode, body)
	}
	if resp, _ := in.get("/tools/docs/c.txt"); resp.StatusCode != http.StatusOK || origin.count("/docs/c.txt") != 2 {
		t.Fatalf("the invalidated object: %d, upstream asked %d times", resp.StatusCode, origin.count("/docs/c.txt"))
	}

	// Refusals before the cleanup runs, so that its page proves none of them
	// ran it. A form without the session's token, a form from another site
	// with the cookie (acceptance 5). A cross-site navigation is not refused
	// by its headers but arrives without the cookie, which SameSite=Strict
	// keeps off it, and is sent to the login (the review's ruling M4).
	_, body = op.get("/_admin/cleanup")
	token := csrfOf(t, body)
	if resp, _ := op.post("/_admin/cleanup", url.Values{"csrf": {"not-the-token"}}); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a form with a wrong token: %d", resp.StatusCode)
	}
	if resp, _ := op.post("/_admin/cleanup", url.Values{"csrf": {token}}, "Origin", "https://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a cross-site form with the cookie and the token: %d", resp.StatusCode)
	}
	if resp, _ := op.post("/_admin/confirm", confirm, "Origin", "https://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a cross-site confirmation: %d", resp.StatusCode)
	}
	if resp, _ := newBrowser(t, in).get("/_admin/objects?repo=tools", "Sec-Fetch-Site", "cross-site"); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Errorf("a cross-site navigation: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// A second browser, without the session (§10): the pages send it to the
	// login and the actions do not exist for it (§5), even with a valid
	// token lifted from the first browser.
	other := newBrowser(t, in)
	if resp, _ := other.get("/_admin/objects?repo=tools"); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Errorf("objects without the session: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := other.post("/_admin/confirm", confirm); resp.StatusCode != http.StatusNotFound {
		t.Errorf("a confirmation without the session: %d", resp.StatusCode)
	}
	if resp, _ := other.post("/_admin/cleanup", url.Values{"csrf": {token}}); resp.StatusCode != http.StatusSeeOther ||
		resp.Header.Get("Location") != "/_admin/login" {
		t.Errorf("a cleanup without the session: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, body := op.get("/_admin/cleanup"); !strings.Contains(body, "No cleanup has been run from this page") {
		t.Fatalf("a refused request ran the cleanup:\n%s", body)
	}

	// Run cleanup: the report comes back on the same page.
	resp, body = op.post("/_admin/cleanup", url.Values{"csrf": {token}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Run from this page at") {
		t.Fatalf("the cleanup: %d\n%s", resp.StatusCode, body)
	}

	// The configuration, as `config show` prints it: the password's file,
	// never the password.
	if resp, body := op.get("/_admin/config"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, "admin_ui") || !strings.Contains(body, "password_file") {
		t.Fatalf("the configuration page: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := op.get("/_admin/guides"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "/_guides/tools/") {
		t.Fatalf("the guides page: %d\n%s", resp.StatusCode, body)
	}
	if resp, body := op.get("/_admin/events"); resp.StatusCode != http.StatusOK || !strings.Contains(body, plainHTTPSentence) {
		t.Fatalf("the events page: %d\n%s", resp.StatusCode, body)
	}

	// Sign out: the session ends on the server, not only in this browser. The
	// cookie it had is refused afterwards.
	_, body = op.get("/_admin/config")
	wantRedirect(t, "sign out", func() *http.Response {
		resp, _ := op.post("/_admin/logout", url.Values{"csrf": {csrfOf(t, body)}})
		return resp
	}(), "/")
	wantRedirect(t, "objects after the sign-out", func() *http.Response {
		resp, _ := op.get("/_admin/objects?repo=tools")
		return resp
	}(), "/_admin/login")
	replay := newBrowser(t, in)
	u, _ := url.Parse(replay.origin)
	replay.c.Jar.SetCookies(u, []*http.Cookie{{Name: session.Name, Value: session.Value, Path: "/"}})
	wantRedirect(t, "the old cookie after the sign-out", func() *http.Response {
		resp, _ := replay.get("/_admin/objects?repo=tools")
		return resp
	}(), "/_admin/login")

	// The rate limit (§6, acceptance 3), from a fresh browser: five wrong
	// passwords are answered at once, the sixth attempt waits the limiter's
	// wait, and the right password after that is still accepted.
	guesser := newBrowser(t, in)
	for i := range 5 {
		if resp := guesser.signIn("wrong " + fmt.Sprint(i)); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("wrong password %d: %d", i+1, resp.StatusCode)
		}
	}
	started := time.Now()
	if resp := guesser.signIn("wrong again"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("the sixth attempt: %d", resp.StatusCode)
	}
	if waited := time.Since(started); waited < adminLimiterWait {
		t.Errorf("the sixth attempt took %v, less than the limiter's wait of %v", waited, adminLimiterWait)
	}
	started = time.Now()
	wantRedirect(t, "the right password after the limit", guesser.signIn(uiPassword), "/")
	if waited := time.Since(started); waited < adminLimiterWait {
		t.Errorf("the right password past the limit took %v, less than the limiter's wait of %v", waited, adminLimiterWait)
	}
	if resp, _ := guesser.get("/_admin/objects?repo=tools"); resp.StatusCode != http.StatusOK {
		t.Errorf("objects after the late sign-in: %d", resp.StatusCode)
	}

	// The plain-HTTP warning (§4, acceptance 6): one event in /_status, for
	// the first sign-in, however many followed it.
	_, status := in.get("/_status")
	if n := strings.Count(status, plainHTTPSentence); n != 1 {
		t.Errorf("/_status has %d plain-HTTP events, want 1:\n%s", n, status)
	}

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
	log := in.log.String()
	if n := strings.Count(log, plainHTTPSentence); n != 1 {
		t.Errorf("the log has %d plain-HTTP sign-in warnings, want 1", n)
	}
	for _, want := range []string{
		plainHTTPStartSentence,
		// §8: the UI's requests are logged like the other non-repo paths.
		`"path":"/_admin/login"`, `"path":"/_admin/confirm"`,
		// §6: failures are logged with the address.
		"the admin UI refused a sign-in",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not contain %q", want)
		}
	}
	// §9: the password is nowhere: not in the log, the status document or
	// any page either browser was given.
	if strings.Contains(log, uiPassword) {
		t.Errorf("the password is in the log")
	}
	if strings.Contains(status, uiPassword) {
		t.Errorf("the password is in /_status")
	}
	for _, b := range []*browser{op, other, replay, guesser} {
		for _, page := range b.pages {
			if strings.Contains(page, uiPassword) {
				t.Fatalf("the password is on a page:\n%s", page)
			}
		}
	}
}

// apiKeys lists a repo's keys through the loopback admin API, which is what
// `kissmirror admin ls` reads.
func apiKeys(t *testing.T, in *instance, repo string) string {
	t.Helper()
	resp, err := harnessClient.Get("http://" + in.adminAddr + admin.PathObjects + "?" + url.Values{"repo": {repo}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var res admin.ObjectsResult
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("admin objects: %d, %v", resp.StatusCode, err)
	}
	var keys []string
	for _, o := range res.Objects {
		keys = append(keys, o.Key)
	}
	return strings.Join(keys, " ")
}

// Without `admin_ui`, the binary is step 2's (acceptance 1): /_admin/ does
// not exist, the dashboard has no sign-in link and forbids forms, and there
// is no plain-HTTP warning.
func TestServeWithoutTheAdminUI(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServe(t, t.TempDir(), up.URL)
	for _, p := range []string{"/_admin/login", "/_admin/", "/_admin", "/_admin/objects?repo=tools"} {
		if resp, _ := in.get(p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, resp.StatusCode)
		}
	}
	resp, body := in.get("/")
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "Sign in") || strings.Contains(body, "/_admin/") ||
		!strings.Contains(resp.Header.Get("Content-Security-Policy"), "form-action 'none'") {
		t.Fatalf("the dashboard: %d, CSP %q\n%s", resp.StatusCode, resp.Header.Get("Content-Security-Policy"), body)
	}
	if _, status := in.get("/_status"); strings.Contains(status, "admin UI") {
		t.Errorf("/_status mentions the admin UI:\n%s", status)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if strings.Contains(in.log.String(), "admin UI") {
		t.Errorf("the log mentions the admin UI:\n%s", in.log.String())
	}
}

// Behind a reverse proxy in trusted_proxies that terminates TLS (step-3 spec
// §4, §6, §13): the start-up does not warn, since a sign-in may well arrive
// protected; a sign-in the proxy forwards as https gets a Secure cookie and
// records nothing; a sign-in that did come over plain HTTP gets a cookie
// without Secure and records the event, once however many follow.
func TestServeAdminUIBehindATrustedProxy(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServeWithUI(t, up.URL, `trusted_proxies: ["127.0.0.1/32"]`)
	sessionCookie := func(resp *http.Response) *http.Cookie {
		t.Helper()
		for _, c := range resp.Cookies() {
			if c.Name == "kissmirror_admin" {
				return c
			}
		}
		t.Fatalf("no session cookie: %v", resp.Header.Values("Set-Cookie"))
		return nil
	}

	proxied := newBrowser(t, in)
	resp, _ := proxied.post("/_admin/login", url.Values{"password": {uiPassword}}, "X-Forwarded-Proto", "https")
	wantRedirect(t, "the sign-in through the proxy", resp, "/")
	if c := sessionCookie(resp); !c.Secure {
		t.Errorf("the cookie of a sign-in forwarded as https is not Secure: %v", resp.Header.Values("Set-Cookie"))
	}
	if _, status := in.get("/_status"); strings.Contains(status, plainHTTPSentence) {
		t.Fatalf("a sign-in forwarded as https recorded the plain-HTTP event:\n%s", status)
	}

	for i := range 2 {
		plain := newBrowser(t, in)
		resp := plain.signIn(uiPassword)
		wantRedirect(t, "a sign-in over plain HTTP", resp, "/")
		if c := sessionCookie(resp); c.Secure {
			t.Errorf("the cookie of a sign-in over plain HTTP is Secure: %v", resp.Header.Values("Set-Cookie"))
		}
		if _, status := in.get("/_status"); strings.Count(status, plainHTTPSentence) != 1 {
			t.Fatalf("after %d sign-ins over plain HTTP, /_status has %d plain-HTTP events, want 1:\n%s",
				i+1, strings.Count(status, plainHTTPSentence), status)
		}
	}

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
	log := in.log.String()
	if strings.Contains(log, plainHTTPStartSentence) {
		t.Errorf("the start-up warned about plain HTTP behind trusted proxies:\n%s", log)
	}
	if n := strings.Count(log, plainHTTPSentence); n != 1 {
		t.Errorf("the log has %d plain-HTTP sign-in warnings, want 1:\n%s", n, log)
	}
	if strings.Contains(log, uiPassword) {
		t.Error("the password is in the log")
	}
}

// The start-up warning of §4 is a log line for the one configuration where
// no sign-in can arrive protected: the UI on, no TLS on the listener and no
// trusted proxy that could be terminating it. It records no event; the event
// is for a sign-in that did travel in clear. With TLS, with trusted proxies,
// or without the UI, nothing is logged.
func TestWarnAdminUIOverPlainHTTP(t *testing.T) {
	for _, tc := range []struct {
		name     string
		password string
		tls      config.TLS
		proxies  []string
		warned   bool
	}{
		{"the UI over plain HTTP", uiPassword, config.TLS{}, nil, true},
		{"the UI over TLS", uiPassword, config.TLS{Cert: "/c.pem", Key: "/k.pem"}, nil, false},
		{"the UI over plain HTTP behind trusted proxies", uiPassword, config.TLS{}, []string{"10.0.0.0/8"}, false},
		{"no UI", "", config.TLS{}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{TLS: tc.tls}
			if err := cfg.SetTrustedProxies(tc.proxies); err != nil {
				t.Fatal(err)
			}
			cfg.AdminUI.SetPassword(tc.password)
			var logged syncBuffer
			warnAdminUIOverPlainHTTP(cfg, slog.New(slog.NewJSONHandler(&logged, nil)))
			log := logged.String()
			if !tc.warned {
				if log != "" {
					t.Fatalf("warned: %q", log)
				}
				return
			}
			if !strings.Contains(log, `"level":"WARN"`) || !strings.Contains(log, plainHTTPStartSentence) ||
				strings.Contains(log, uiPassword) {
				t.Fatalf("log: %s", log)
			}
		})
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./cmd/kissmirror/`
Expected: `serve_adminui_test.go` does not build: `adminLimiterWait` and `warnAdminUIOverPlainHTTP` are undefined.

- [ ] **Step 3: Write the implementation**

Replace `cmd/kissmirror/serve_cmd.go`:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/adminui"
	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/dashboard"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/server"
	"github.com/jonhicks/kissmirror/internal/store"
	"github.com/jonhicks/kissmirror/internal/workers"
)

// shutdownGrace is what requests in flight are given once the listener has
// closed (spec §11.1). The drain before it comes from the configuration. It
// is a variable so that a test can shorten it; nothing else writes it.
var shutdownGrace = 30 * time.Second

// adminLimiterWait replaces the admin UI's wait after five failed sign-ins
// (step-3 spec §6) when it is not zero. The integration test shortens it so
// that it does not wait ten seconds (§10); nothing else writes it, and no flag
// or environment variable reaches it, so a real run always has the ten
// seconds.
var adminLimiterWait time.Duration

func init() {
	register("serve", "serve the configured repositories", runServe)
}

// serveHooks are what a test replaces: the signals that stop the server, and
// a callback once it is listening, which is how a test finds the port when
// `listen` names port 0. A real run leaves both nil.
type serveHooks struct {
	signals <-chan os.Signal
	// ready is called with the public and the admin addresses, in that
	// order; the admin one is empty when there is no admin listener.
	ready func(addr, adminAddr string)
}

func runServe(args []string, stdout, stderr io.Writer) int {
	return serveWith(args, stdout, stderr, serveHooks{})
}

func serveWith(args []string, _ io.Writer, stderr io.Writer, hooks serveHooks) int {
	const usage = "Usage: kissmirror serve [--config file] [--data dir] [--allow-case-insensitive-fs]"
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("config", "", "configuration file")
	data := fs.String("data", "", "data directory; overrides `data` in the file")
	allow := fs.Bool("allow-case-insensitive-fs", false, "accept a case-insensitive filesystem (development only)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cfg, err := config.Load(config.Options{Path: *path, Data: *data})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	log, err := newLogger(cfg.Log, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	if err := serve(cfg, log, *allow, hooks); err != nil {
		log.Error("kissmirror stopped", "err", err)
		return 1
	}
	return 0
}

// newLogger builds the process logger from `log` (spec §11.5): JSON by
// default, text for a terminal.
func newLogger(c config.Log, w io.Writer) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(c.Level)); err != nil {
		return nil, fmt.Errorf("log.level: %q is not a level (debug, info, warn, error)", c.Level)
	}
	opts := &slog.HandlerOptions{Level: level}
	switch strings.ToLower(c.Format) {
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	case "", "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	}
	return nil, fmt.Errorf("log.format: %q is not a format (json, text)", c.Format)
}

// serve runs the instance until a signal stops it. Everything it opens is
// closed in the reverse order, so that the data directory's lock is the last
// thing to go — and the workers stop before the index and the store, because
// their last flush writes to both.
func serve(cfg *config.Config, log *slog.Logger, allowCaseInsensitive bool, hooks serveHooks) error {
	st, err := store.OpenFS(cfg.Data, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return err
	}
	defer st.Close()

	reg, tallies, events := metrics.NewRegistry(), metrics.NewTallies(), metrics.NewEvents()
	registerBuildInfo(reg)

	ix := index.NewLate(filepath.Join(st.Root(), index.FileName), st, log, events, reg, time.Now)
	defer ix.Close()

	eng, err := cache.New(cache.Options{
		Config: cfg, Store: st, Index: ix, Registry: reg, Tallies: tallies, Events: events,
		Logger: log, OnRequest: server.RequestLog(log, cfg.TrustsProxy, cfg.Log.Requests),
	})
	if err != nil {
		return err
	}
	defer eng.Close()

	formats := newFormats(format.Deps{Engine: eng, Index: ix, Logger: log, Events: events, Now: time.Now})
	guideReg := newGuides(formats)

	background, stopBackground := context.WithCancel(context.Background())
	defer stopBackground()

	// The index is opened before the workers start, so that their first
	// aggregates pass — which runs before the first tick — sees the store's
	// figures instead of an index that is not there yet; the rebuild, when one
	// is needed, stays in the index's own goroutine. The workers are stopped
	// before the index and the store, which their last flush writes to.
	ix.Start(background)
	work, err := workers.Start(background, workers.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng,
		Registry: reg, Tallies: tallies, Events: events, Logger: log,
	})
	if err != nil {
		return err
	}
	// "stopped" comes after this, so it is registered first: the last line of
	// a run must be the one that says the process is down, not an error from
	// the close that happened before it.
	defer log.Info("stopped")
	defer func() {
		if err := work.Close(); err != nil {
			// What is lost is the last period's counters — the stamps and the
			// tallies the final flush could not write, most often because the
			// index was never opened. The process cannot help it and nothing
			// is wrong with the data it served, so it is a warning that names
			// what went, not an error that makes systemd mark the unit failed.
			log.Warn("the last figures could not be written; this period's counters are lost", "err", err)
		}
	}()

	deps := dashboard.Deps{
		Config: cfg, Source: work, Engine: eng, Events: events, Tallies: tallies, Guides: guideReg,
		IndexReady: ix.Ready, Trusted: cfg.TrustsProxy, Started: time.Now(), Now: time.Now,
	}

	// One service under the admin API and the admin UI (step-3 spec §7): a
	// purge from the browser and a purge from the CLI are the same call.
	svc := admin.NewService(admin.Deps{
		Config: cfg, Store: st, Index: ix, Engine: eng,
		Cleanup: func(ctx context.Context, reason string) (any, error) {
			rep, err := work.RunCleanup(ctx, reason)
			if errors.Is(err, workers.ErrIndexNotReady) {
				// The workers' sentinel is theirs; the status the operator
				// sees is the admin API's, so that every endpoint answers the
				// same 503 and the same sentence.
				err = admin.ErrIndexNotReady
			}
			return rep, err
		},
		Logger: log,
	})

	// The admin UI exists only with a password (§4). Without one, neither the
	// dashboard nor the server hears of it: a non-nil Operator is what makes
	// the signed-out dashboard offer "Sign in", and step 2's page has no such
	// link (acceptance criterion 1).
	var uiHandler http.Handler
	if cfg.AdminUI.Enabled() {
		// The UI reads the dashboard's document for the events and the
		// upstreams' health, built from the same Deps as / and /_status so
		// that the three always agree. The closure reads deps when a page is
		// rendered, after the Operator below has been set.
		ui := adminui.New(adminui.Deps{
			Config:  cfg,
			Service: svc,
			Status:  func() dashboard.StatusDoc { return dashboard.Build(deps) },
			Guides:  guideReg,
			Trusted: cfg.TrustsProxy,
			// The limiter counts failures by the address the request log
			// writes, `trusted_proxies` honoured (§6).
			ClientAddr: func(r *http.Request) string { return server.ClientAddr(r, cfg.TrustsProxy) },
			// A sign-in that sent the password in clear is recorded in the
			// ring /_status and the events pages read (§4).
			Events:      events,
			Logger:      log,
			LimiterWait: adminLimiterWait,
		})
		deps.Operator = ui
		uiHandler = ui.Handler()
	}

	statusHandler := dashboard.StatusHandler(deps)
	// `dashboard: false` replaces the page with the server's one-line text
	// page; /_status is not a page and stays either way, because it is what
	// `admin status` and any monitoring read (spec §11.1, §11.3).
	var pageHandler http.Handler
	if cfg.Dashboard {
		pageHandler = dashboard.Handler(deps)
	}
	adminHandler := admin.APIHandler(svc, cfg, statusHandler)

	srv, err := server.New(server.Options{
		Config: cfg, Engine: eng, Formats: formats, Guides: guideReg,
		Registry: reg, Logger: log,
		Health:    func() bool { return writable(st) },
		Now:       time.Now,
		Dashboard: pageHandler,
		Status:    statusHandler,
		Admin:     adminHandler,
		AdminUI:   uiHandler,
	})
	if err != nil {
		return err
	}
	// The listeners are bound before anything is served, so that the
	// addresses they really took — `listen` may name port 0 — are in the
	// first log line, and so that a port in use stops the process at start.
	if err := srv.Listen(); err != nil {
		return err
	}
	log.Info("listening", "addr", srv.Addr(), "url", srv.URL(), "admin", srv.AdminAddr(),
		"version", buildinfo.Version, "repos", len(cfg.Repos), "data", st.Root(),
		"tls", cfg.TLS.Enabled(), "dashboard", cfg.Dashboard)
	// One more line per repo with a listener of its own (OCI spec §4.4), so
	// that the port each one took is in the log beside the public one's.
	for _, repo := range cfg.Repos {
		if addr := srv.RepoAddr(repo.Name); addr != "" {
			log.Info("listening", "repo", repo.Name, "addr", addr, "tls", cfg.TLS.Enabled())
		}
	}
	if !server.IsLoopback(cfg.AdminListen) {
		// The log line above says where it is; this one is what the dashboard
		// shows, because an admin API reachable from the network is the one
		// configuration mistake that hands the cache to anyone (spec §11.1).
		// The sentence is the server's own, word for word: two of them for one
		// condition would eventually disagree.
		events.Add(metrics.Event{Level: "warn", Message: server.AdminNotLoopback})
	}
	warnAdminUIOverPlainHTTP(cfg, log)
	if hooks.ready != nil {
		hooks.ready(srv.Addr(), srv.AdminAddr())
	}

	served := make(chan error, 1)
	go func() { served <- srv.Serve(context.Background()) }()

	signals := hooks.signals
	if signals == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(ch)
		signals = ch
	}
	select {
	case err := <-served:
		return err
	case sig := <-signals:
		log.Info("shutting down", "signal", sig.String(), "drain", time.Duration(cfg.ShutdownDrain).String())
	}

	// A second signal skips the drain (spec §11.1); it never shortens the
	// grace period, so a download in progress still ends cleanly.
	skip, stopWatching := context.WithCancel(context.Background())
	defer stopWatching()
	go func() {
		select {
		case sig := <-signals:
			log.Warn("the drain is skipped", "signal", sig.String())
			stopWatching()
		case <-skip.Done():
		}
	}()
	err = srv.Shutdown(skip, time.Duration(cfg.ShutdownDrain), shutdownGrace)
	<-served
	stopBackground()
	if errors.Is(err, context.DeadlineExceeded) {
		// The grace ran out and what was still in flight was cut: that is the
		// designed end of a shutdown (spec §11.1), not a failure of the
		// process. Reporting it as one makes systemd mark every busy restart
		// `failed` and an orchestrator count it as a crash.
		log.Warn("requests still in flight were cut after the grace", "grace", shutdownGrace.String())
		err = nil
	}
	return err
}

// adminUIPlainHTTPStart is the start-up warning of step-3 spec §4.
const adminUIPlainHTTPStart = "the admin UI is enabled over plain HTTP: every sign-in will send the password in clear on the network; put TLS on the listener, or in front of it with the proxy in trusted_proxies forwarding X-Forwarded-Proto"

// warnAdminUIOverPlainHTTP logs the start-up warning of step-3 spec §4 when
// the admin UI is enabled with neither TLS on the listener nor a trusted
// proxy: no sign-in can then arrive protected, and the trusted network is the
// only protection the password has (§9). With a trusted proxy the instance
// may well sit behind one that terminates TLS, which the configuration cannot
// tell, so it says nothing; the UI itself records the event when a sign-in
// does arrive in clear, which is the finding, rather than at every start. The
// log line names neither the password nor its file.
func warnAdminUIOverPlainHTTP(cfg *config.Config, log *slog.Logger) {
	if !cfg.AdminUI.Enabled() || cfg.TLS.Enabled() || len(cfg.TrustedProxies) > 0 {
		return
	}
	log.Warn(adminUIPlainHTTPStart)
}

// writable probes the store the way /_health promises: a temporary file that
// is created and removed. A read-only mount or a full disk fails here, which
// is what takes the node out of a load balancer's rotation (spec §11.5).
func writable(st store.Store) bool {
	f, err := st.TempFile()
	if err != nil {
		return false
	}
	store.Discard(f)
	return true
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && CGO_ENABLED=1 go test -race -count=1 ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror cmd/kissmirror/serve_cmd.go
git commit -m "feat(cmd): serve builds the admin service once for the API and the UI, mounts the UI and hands the dashboard its operator only when a password is configured, warns and records an event when the UI runs over plain HTTP; an integration test drives the whole flow against the real binary"
```

---

## Done criteria for Plan F

- `make vet`, `make test`, `make build`, `make e2e-quick`, `make crash` pass on macOS and Linux; `make e2e` and `make e2e-live` are unchanged by this plan.
- Spec §10's acceptance criteria 1 to 6 hold on the unit, handler and integration tests: nothing changes without a password; a browser and the CLI observe the same purge; the rate limit bites and releases; every page carries the CSP with no script and the public endpoints stay public; a cross-site POST is refused; the plain-HTTP warning appears at start and the event at the first clear-text sign-in, and over TLS, the listener's own or a trusted proxy's, the cookie is `Secure`.
- Criterion 7 (the operator's daily routine on the internal instance needs neither SSH nor the CLI) is the roll-out's: the private deployment repository adds the password file to `make deploy`, and the operator signs in at the instance's address.

## What comes after

The remaining formats (npm, apt, RPM, apk, Maven), each with its guides and matrix rows; users and LDAP behind `Authenticator`; then the HA proxy, the S3 tier, PostgreSQL and hosted repositories with the Nexus migration helper.

## What later plans build on

| Plan | Uses from Plan F |
|---|---|
| G and after | `admin.Service` for any new operator action (add a method, both fronts get it); `adminui.Authenticator` for the user store; the session store, the limiter and the CSRF helpers as they are; `dashboard.CSS`/`CSP`/`CSPForms` and `OperatorNav` for any new page; `admin_ui` as the model for a block whose secret is read at load and never printed. |
| Amendments after the drafting and the review (already in the code above, and written into spec §13) | The drafting's rulings: walk rides on the purge and invalidate requests (`Walk`, `json:"-"`) rather than as a separate argument; `Keys` are exact, per (repo, upstream), found by one `List` over the longest common prefix; objects and search are bounded by `limit` (200 default, 5000 max, 0 refused) rather than paged, blobs paged with `after`; a search's "everything matching" is an exact selection of the first 5000 matches; the cleanup page's "last report" is the last pass run from the page since start; penalised attempts are queued one wait apart with at most five waiting and then 429; `SignedIn` and `FormToken` do not extend a session; `Origin` is accepted when its host equals `Host` or a trusted proxy's `X-Forwarded-Host`; `Sec-Fetch-Site: same-site` is refused; the login form carries no token; a wrong password is 403; `/_admin` is 301, `/_admin/` 303; the dashboard's sign-out form takes its token through the optional `FormTokens` interface; the signed-out dashboard hides the plain-HTTP event while `/_status` keeps it. The review's (Fable, with a live probe over curl and a cookie jar) findings, fixed in one wave: **Important**, behind a reverse proxy that rewrites `Host` without `X-Forwarded-Host` every POST was refused with a message that did not say why (the refusal now names the two hosts and the remedy, the log line carries both); **Minor**, refusal pages carried the session's CSRF token in their top bar (now none), the limiter counted failures rather than attempts in flight (a same-instant burst could get more than five checks; attempts are now counted when admitted), `ErrUnavailable` rendered 500 from the UI (exported, 503 from both fronts), a cross-site GET navigation answered 403 instead of the login page (a GET is now refused only when it is a non-navigation request from another site, `Sec-Fetch-Site` cross-site or same-site with a `Sec-Fetch-Mode` other than `navigate`, which closes the sibling-host subresource case `SameSite=Strict` leaves open; navigations reach the login page; POST unchanged), and the template blocks left blank lines in the signed-out page (trimmed). Three review notes became spec text: the queue on a shared address, the cleanup page's scope, the review-time count versus the Confirm-time action of a glob. |
| Amendments after the execution (already in the code above) | The plan was executed task by task with a review after each; the code blocks above are the repository after every fix. Task 4's review found that the navigation exemption let a sibling-host iframe through: browsers send `Sec-Fetch-Mode: navigate` for iframe loads too, with `Sec-Fetch-Dest: iframe`, so an embedded `/_admin/objects?walk=1` would have run the walk with the `SameSite=Strict` cookie before `frame-ancestors 'none'` stopped the display; the exemption now applies to a top-level document only (`Sec-Fetch-Dest` absent or `document`), any other destination from another site is refused, and Task 5's `nested-navigate` test case (a mode value browsers no longer send) was replaced with real headers. The per-task reviews asked for the three-pass race gate the Global Constraints name, which the controller ran on admin, server, adminui, dashboard and cmd. |
| Amendment after the final review (already in the code above) | The final whole-branch review (a live probe of the built binary) found that behind a TLS-terminating reverse proxy the session cookie was never `Secure` and the start-up plain-HTTP warning and event were a permanent false alarm. Now `Secure` is derived per request from the scheme `guides.HostFrom` computes (the listener's TLS, or `X-Forwarded-Proto: https` from a peer in `trusted_proxies`), on the sign-in cookie and on the clearing cookie; the start-up warning is a log line only, and only when `tls` is empty and `trusted_proxies` is empty; the event, and one warning line, fire once per instance at the first sign-in form that carried a password and arrived in clear, so the event means a password travelled in clear. Spec §4, §6, §9, §10 criterion 6 corrected in place, §13 amended. |
| Deferred minors (none blocking) | `config check` and `client-config` read the admin password file like an upstream's `auth`, so they fail on a machine without it (a `--no-secrets` check is a later option); `admin.Handler(deps)` is unused by `serve` and kept for the API's test harness; a 5000-row objects page is about 1.7 MB rendered in memory; HEAD answers 405 on admin pages while the dashboard allows it; `/_admin` answers a cacheable 301; the `Secure` flag under real TLS is unit-tested, not probed; the walk offer under a genuinely rebuilding index is unit-tested, not reproduced live; a peer inside a wide `trusted_proxies` range can invent client addresses for the limiter (the known cost of trusting a range); a per-address limit does not model an IPv6 /64. |
