# KissMirror Plan A — Foundations Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build and prove the three foundations of KissMirror: the configuration loader with embedded, tested defaults; the filesystem store with its sidecars and commit protocol; and the disposable SQLite index with its rebuild.

**Architecture:** Three packages with no HTTP in them. `internal/config` merges the user's YAML over an embedded `defaults.yaml`, expands presets, validates, and resolves secrets into plain Go values. `internal/store` defines the `Store` interface and its filesystem backend: natural paths under `objects/`, one JSON sidecar per object under `meta/`, downloads in `tmp/`, a lock, and a commit protocol in which the object's rename is the commit point. `internal/index` is a SQLite cache of the sidecars plus hourly statistics; it is dropped and rebuilt instead of migrated. A small `internal/glob` package serves both `config` and `index`. The command line gains `version`, `config check|show` and `index rebuild`.

**Tech Stack:** Go 1.26, standard library, `gopkg.in/yaml.v3` v3.0.1, `modernc.org/sqlite` v1.59.0 (pure Go, no cgo). Tests use `testing`, native fuzzing and `t.TempDir()`.

**Spec:** `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` — sections 2, 3, 4, 5, 9 and the parts of 11.2 that concern `version`, `config` and `index rebuild`. The spec already includes the step-1 changes required by `docs/superpowers/specs/2026-09-18-kissmirror-ha-design.md` (its §9); of those, this plan implements the nanosecond `fetched_at`, the stamp check (§4.5), the orphan grace period (§9.3) and `shutdown_drain` (§5.3).

**Later plans for the same spec:** Plan B (metrics, upstream client, cache engine), Plan C (PyPI and raw formats, server, `serve`, offline end-to-end suite), Plan D (workers, admin API and CLI, dashboard, packaging, live and crash suites). Each is written after the previous one has been executed.

## Global Constraints

- Go `1.26` or later. Module path `github.com/jonhicks/kissmirror`.
- The only third-party dependencies allowed in this plan are `gopkg.in/yaml.v3` v3.0.1 and `modernc.org/sqlite` v1.59.0. Everything else is standard library.
- The binary builds with `CGO_ENABLED=0`. Only the race-detector test run sets `CGO_ENABLED=1`, because `-race` needs cgo on Linux.
- Production is Linux on a case-sensitive filesystem; macOS is for development. Tests must pass on both, so every test that opens a store passes `AllowCaseInsensitive: true` (the case-probe test is the one exception: it checks both outcomes).
- No package in this plan performs HTTP or starts a goroutine that outlives a call.
- On-disk names follow spec §4 exactly: `kissmirror.json`, `.lock`, `objects/<repo>/<upstream>/<key>`, `meta/<repo>/<upstream>/<key>.json`, `tmp/`, `index.sqlite`.
- Spec amendments made by this plan (already applied to the spec file): a key segment is at most **250** bytes, not 255, because the sidecar adds `.json` and a file name cannot exceed 255 bytes; a key is at most 2048 bytes and must be valid UTF-8, because the sidecar is JSON; a conflict in the `meta/` tree (key `a` and key `a.json/x`) is treated like the file-and-directory conflict of §4.3.
- Configuration errors are for humans: they name the field by path (`repos.pypi.upstreams[0]: …`) and never print a secret. Errors of `store` and `index` are prefixed with the package name.
- All tests run with `go test -race ./...`. Commit after every task with a conventional-commit message.
- **Code blocks introduced by a line of the form ``Create `path`:`` are complete files.** Write them exactly as given.

---

## File Structure

```
go.mod, Makefile, .gitignore
cmd/kissmirror/main.go               command registry, usage, `version`
cmd/kissmirror/config_cmd.go         `config check`, `config show`
cmd/kissmirror/index_cmd.go          `index rebuild`
cmd/kissmirror/*_test.go

internal/buildinfo/buildinfo.go      Version, stamped by the Makefile

internal/glob/glob.go                Match, MatchAny: '*' matches any run of characters
internal/glob/glob_test.go           table tests and FuzzMatch

internal/config/defaults.yaml        embedded defaults, presets and built-in repos
internal/config/units.go             Size, MinFree, TTL, Duration, ClockTime and their YAML forms
internal/config/merge.go             parseRoot, mergeNodes and mapping helpers
internal/config/config.go            the resolved types the rest of the program uses
internal/config/raw.go               the decode types, close to the YAML
internal/config/load.go              Options, Load: strict check, merge, decode
internal/config/resolve.go           validation, preset expansion, defaults, secrets
internal/config/show.go              Show: the effective configuration as YAML, secrets never included
internal/config/*_test.go

internal/store/key.go                ID, ValidateRepo, ValidateUpstream, ValidateKey (Task 5, before the loader that uses it)
internal/store/meta.go               Kind, Meta, Encode, DecodeMeta
internal/store/store.go              the Store interface, Object, Orphan, errors, Discard
internal/store/fs.go                 FS, OpenFS: layout, format file, lock, tmp, case probe, paths
internal/store/lock_unix.go          flock
internal/store/fs_ops.go             TempFile, Commit, Open, Stat, PutMeta, Delete
internal/store/fs_walk.go            Walk, Orphans, RemoveOrphan
internal/store/disk_unix.go          DiskUsage
internal/store/*_test.go

internal/index/index.go              Index, Open, schema versions, Ready, Close
internal/index/objects.go            Row, RowFromMeta, Upsert, Delete, Get, ApplyAccess, Each
internal/index/queries.go            Unused, LRU, TotalSize, Aggregates, Names, List, Search, TopPackages
internal/index/stats.go              Counters, AddStats, HourlyStats, WindowStats, Totals, PruneStats
internal/index/rebuild.go            Rebuild
internal/index/*_test.go
```

---

### Task 1: Module scaffold and the command registry

**Files:**
- Create: `go.mod`, `Makefile`, `.gitignore`
- Create: `internal/buildinfo/buildinfo.go`
- Create: `cmd/kissmirror/main.go`
- Test: `cmd/kissmirror/main_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `buildinfo.Version string`; in package `main`, `register(name, summary string, run func(args []string, stdout, stderr io.Writer) int)` and `run(args []string, stdout, stderr io.Writer) int`. Later tasks add commands by calling `register` from an `init` function in their own file.

- [ ] **Step 1: Create the module files**

Create `go.mod`:

```
module github.com/jonhicks/kissmirror

go 1.26
```

Create `.gitignore`:

```
# Go
/bin/
/dist/
*.test
*.out
coverage.*
# Local runtime data
/data/
/tmp/
*.sqlite
*.sqlite-wal
*.sqlite-shm
# Editors / OS
.DS_Store
.idea/
.vscode/
# SDD scratch
/.superpowers/
.env
```

Create `Makefile`:

```make
GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-live bench

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

# The race detector needs cgo on Linux; the binary itself never does.
test:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.
FUZZ_TARGETS = ./internal/glob:FuzzMatch ./internal/config:FuzzMerge ./internal/store:FuzzValidateKey
fuzz:
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime 20s || exit 1; \
	done

tidy:
	$(GO) mod tidy

# Filled in by Plan C and Plan D. e2e is the full offline client matrix;
# e2e-quick is the subset pull requests run (spec §3 and §13).
e2e: build
	@echo "no end-to-end suite yet"

e2e-quick: build
	@echo "no end-to-end suite yet"

e2e-live: build
	@echo "no live suite yet"

bench: build
	@echo "no benchmark yet"
```

Create `internal/buildinfo/buildinfo.go`:

```go
// Package buildinfo carries the version stamped at build time.
package buildinfo

// Version is set by the Makefile with -ldflags "-X …".
var Version = "dev"
```

- [ ] **Step 2: Write the failing test**

Create `cmd/kissmirror/main_test.go`:

```go
package main

import (
	"bytes"
	"strings"
	"testing"
)

func runCLI(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestVersion(t *testing.T) {
	code, out, _ := runCLI("version")
	if code != 0 || out != "kissmirror dev\n" {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestUnknownCommand(t *testing.T) {
	code, _, errs := runCLI("frobnicate")
	if code != 2 || !strings.Contains(errs, `unknown command "frobnicate"`) {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestNoArgumentsPrintsUsage(t *testing.T) {
	code, _, errs := runCLI()
	if code != 2 || !strings.Contains(errs, "version") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestHelpExitsZero(t *testing.T) {
	code, out, _ := runCLI("help")
	if code != 0 || !strings.Contains(out, "Commands:") {
		t.Fatalf("code %d, out %q", code, out)
	}
}
```

- [ ] **Step 3: Run the test to verify it fails**

Run: `go test ./cmd/kissmirror/`
Expected: FAIL to build with `undefined: run`.

- [ ] **Step 4: Write the implementation**

Create `cmd/kissmirror/main.go`:

```go
// Command kissmirror is a pull-through cache for package repositories.
package main

import (
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
)

// command is one sub-command. run returns the process exit code.
type command struct {
	summary string
	run     func(args []string, stdout, stderr io.Writer) int
}

// commands is filled by the init function of each *_cmd.go file.
var commands = map[string]command{}

func register(name, summary string, run func(args []string, stdout, stderr io.Writer) int) {
	commands[name] = command{summary: summary, run: run}
}

func init() {
	register("version", "print the version", func(_ []string, stdout, _ io.Writer) int {
		fmt.Fprintln(stdout, "kissmirror", buildinfo.Version)
		return 0
	})
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return 0
	}
	cmd, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(stderr, "kissmirror: unknown command %q\n\n", args[0])
		usage(stderr)
		return 2
	}
	return cmd.run(args[1:], stdout, stderr)
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "Usage: kissmirror <command> [arguments]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(w, "  %-10s %s\n", name, commands[name].summary)
	}
}
```

- [ ] **Step 5: Run the tests and the build**

Run: `go test ./... && make build && ./bin/kissmirror version`
Expected: tests PASS; the last command prints `kissmirror ` followed by a version such as a commit hash.

- [ ] **Step 6: Commit**

```bash
git add go.mod Makefile .gitignore internal/buildinfo cmd/kissmirror
git commit -m "feat: module scaffold, command registry and version"
```

---

### Task 2: Globs

One glob syntax serves `names`, `deny`, `admin ls` and `admin purge` (spec §5.3): `*` matches any run of characters, `/` included; everything else is literal.

**Files:**
- Create: `internal/glob/glob.go`
- Test: `internal/glob/glob_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces: `glob.Match(pattern, s string) bool`, `glob.MatchAny(patterns []string, s string) bool`.

- [ ] **Step 1: Write the failing tests**

Create `internal/glob/glob_test.go`:

```go
package glob

import (
	"regexp"
	"strings"
	"testing"
)

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, s string
		want       bool
	}{
		{"corp-utils", "corp-utils", true},
		{"corp-utils", "corp-utils2", false},
		{"acme-*", "acme-lib", true},
		{"acme-*", "acme-", true},
		{"acme-*", "acme", false},
		{"*", "", true},
		{"*", "anything/at/all", true},
		{"", "", true},
		{"", "x", false},
		{"*.whl", "pkg-1.0-py3-none-any.whl", true},
		{"*.whl", "pkg-1.0.tar.gz", false},
		{"dist/*/node-*.tar.gz", "dist/v20.1.0/node-v20.1.0.tar.gz", true},
		{"dist/*", "dist/a/b/c", true},
		{"a*a", "a", false},
		{"a*a", "aa", true},
		{"a*b*c", "abcbc", true},
		{"a*b*c", "acb", false},
		{"a?c", "abc", false},
		{"a?c", "a?c", true},
		{"[ab]", "a", false},
	}
	for _, c := range cases {
		if got := Match(c.pattern, c.s); got != c.want {
			t.Errorf("Match(%q, %q) = %v, want %v", c.pattern, c.s, got, c.want)
		}
	}
}

func TestMatchAny(t *testing.T) {
	if !MatchAny([]string{"x", "acme-*"}, "acme-lib") {
		t.Error("want a match")
	}
	if MatchAny([]string{"x", "y"}, "acme-lib") || MatchAny(nil, "acme-lib") {
		t.Error("want no match")
	}
}

// FuzzMatch checks Match against the equivalent regular expression.
func FuzzMatch(f *testing.F) {
	f.Add("acme-*", "acme-lib")
	f.Add("a*b*c", "abcbc")
	f.Add("*", "")
	f.Fuzz(func(t *testing.T, pattern, s string) {
		parts := strings.Split(pattern, "*")
		for i, p := range parts {
			parts[i] = regexp.QuoteMeta(p)
		}
		re, err := regexp.Compile(`(?s)\A` + strings.Join(parts, `.*`) + `\z`)
		if err != nil {
			t.Skip()
		}
		if got, want := Match(pattern, s), re.MatchString(s); got != want {
			t.Fatalf("Match(%q, %q) = %v, regexp says %v", pattern, s, got, want)
		}
	})
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/glob/`
Expected: FAIL to build with `undefined: Match`.

- [ ] **Step 3: Write the implementation**

Create `internal/glob/glob.go`:

```go
// Package glob implements the one pattern syntax of KissMirror: '*' matches
// any run of characters, '/' included, and every other character is literal.
package glob

import "strings"

// Match reports whether s matches pattern.
func Match(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	first, last := parts[0], parts[len(parts)-1]
	if !strings.HasPrefix(s, first) {
		return false
	}
	s = s[len(first):]
	// Taking the leftmost occurrence of each middle part leaves the longest
	// possible remainder for the parts that follow, so it never misses a match.
	for _, part := range parts[1 : len(parts)-1] {
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s = s[i+len(part):]
	}
	return strings.HasSuffix(s, last)
}

// MatchAny reports whether s matches at least one pattern.
func MatchAny(patterns []string, s string) bool {
	for _, p := range patterns {
		if Match(p, s) {
			return true
		}
	}
	return false
}
```

- [ ] **Step 4: Run the tests and a short fuzz**

Run: `go test ./internal/glob/ && go test ./internal/glob/ -run '^$' -fuzz '^FuzzMatch$' -fuzztime 10s`
Expected: PASS, and the fuzz run ends without a failure.

- [ ] **Step 5: Commit**

```bash
git add internal/glob
git commit -m "feat(glob): star-only glob matching with a regexp-checked fuzz target"
```

---

### Task 3: Configuration units

The scalar types of the configuration file (spec §5.3): sizes, the `min_free` threshold, TTLs with `forever`, durations and the nightly clock time. Each parses from and prints to its YAML form.

**Files:**
- Create: `internal/config/units.go`
- Test: `internal/config/units_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `type Size int64`, `ParseSize(string) (Size, error)`, `(Size).String() string`
  - `type MinFree struct{ Percent float64; Bytes Size }`, `ParseMinFree(string) (MinFree, error)`, `(MinFree).Threshold(total uint64) uint64`, `(MinFree).String() string`
  - `type TTL struct{ D time.Duration; Forever bool }`, `ParseTTL(string) (TTL, error)`, `(TTL).Fresh(checkedAt, now time.Time) bool`, `(TTL).String() string`
  - `type Duration time.Duration`, `type ClockTime struct{ Hour, Minute int }`, `ParseClockTime(string) (ClockTime, error)`
  - All five implement `yaml.Unmarshaler` and `yaml.Marshaler`.

- [ ] **Step 1: Add the YAML dependency**

Run: `go get gopkg.in/yaml.v3@v3.0.1`
Expected: `go.mod` gains `require gopkg.in/yaml.v3 v3.0.1`.

- [ ] **Step 2: Write the failing tests**

Create `internal/config/units_test.go`:

```go
package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestParseSize(t *testing.T) {
	good := map[string]Size{
		"0": 0, "1024": 1024, "10B": 10, "1KiB": 1 << 10, " 2 MiB ": 2 << 20,
		"500GiB": 500 << 30, "1.5TiB": 3 << 39,
	}
	for in, want := range good {
		got, err := ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "-1", "5GB", "1e30TiB", "NaN", "Inf"} {
		if _, err := ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q): want an error", in)
		}
	}
}

func TestSizeString(t *testing.T) {
	cases := map[Size]string{0: "0", 1536: "1536", 1 << 10: "1KiB", 500 << 30: "500GiB", 3 << 40: "3TiB"}
	for in, want := range cases {
		if got := in.String(); got != want {
			t.Errorf("Size(%d).String() = %q, want %q", in, got, want)
		}
	}
}

func TestParseMinFree(t *testing.T) {
	m, err := ParseMinFree("5%")
	if err != nil || m.Percent != 5 || m.Bytes != 0 {
		t.Fatalf("got %+v, %v", m, err)
	}
	if got := m.Threshold(1000); got != 50 {
		t.Errorf("Threshold = %d, want 50", got)
	}
	m, err = ParseMinFree("10GiB")
	if err != nil || m.Percent != 0 || m.Bytes != 10<<30 {
		t.Fatalf("got %+v, %v", m, err)
	}
	if got := m.Threshold(1); got != 10<<30 {
		t.Errorf("Threshold = %d", got)
	}
	for _, in := range []string{"100%", "-1%", "x%", "", "5 percent"} {
		if _, err := ParseMinFree(in); err == nil {
			t.Errorf("ParseMinFree(%q): want an error", in)
		}
	}
}

func TestParseTTL(t *testing.T) {
	ttl, err := ParseTTL("30s")
	if err != nil || ttl.D != 30*time.Second || ttl.Forever {
		t.Fatalf("got %+v, %v", ttl, err)
	}
	now := time.Now()
	if !ttl.Fresh(now.Add(-10*time.Second), now) || ttl.Fresh(now.Add(-31*time.Second), now) {
		t.Error("Fresh is wrong for 30s")
	}
	forever, err := ParseTTL("forever")
	if err != nil || !forever.Forever || !forever.Fresh(now.Add(-24*time.Hour), now) {
		t.Fatalf("got %+v, %v", forever, err)
	}
	// A zero checked_at is never fresh, whatever the ttl: `admin invalidate`
	// zeroes it, and a "forever" upstream must be rechecked afterwards.
	if forever.Fresh(time.Time{}, now) || ttl.Fresh(time.Time{}, now) {
		t.Error("a zero checked_at must never be fresh")
	}
	for _, in := range []string{"", "soon", "-5s", "10"} {
		if _, err := ParseTTL(in); err == nil {
			t.Errorf("ParseTTL(%q): want an error", in)
		}
	}
}

func TestParseClockTime(t *testing.T) {
	c, err := ParseClockTime("03:00")
	if err != nil || c.Hour != 3 || c.Minute != 0 || c.String() != "03:00" {
		t.Fatalf("got %+v, %v", c, err)
	}
	for _, in := range []string{"25:00", "3", "03:60", ""} {
		if _, err := ParseClockTime(in); err == nil {
			t.Errorf("ParseClockTime(%q): want an error", in)
		}
	}
}

type unitsDoc struct {
	S Size      `yaml:"s"`
	M MinFree   `yaml:"m"`
	T TTL       `yaml:"t"`
	F TTL       `yaml:"f"`
	D Duration  `yaml:"d"`
	C ClockTime `yaml:"c"`
	U ClockTime `yaml:"u"`
}

func TestUnitsYAMLRoundTrip(t *testing.T) {
	in := "s: 500GiB\nm: 5%\nt: 10m\nf: forever\nd: 90s\nc: \"03:00\"\nu: 23:59\n"
	var doc unitsDoc
	if err := yaml.Unmarshal([]byte(in), &doc); err != nil {
		t.Fatal(err)
	}
	want := unitsDoc{
		S: 500 << 30, M: MinFree{Percent: 5}, T: TTL{D: 10 * time.Minute}, F: TTL{Forever: true},
		D: Duration(90 * time.Second), C: ClockTime{Hour: 3}, U: ClockTime{Hour: 23, Minute: 59},
	}
	if doc != want {
		t.Fatalf("decoded %+v, want %+v", doc, want)
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var again unitsDoc
	if err := yaml.Unmarshal(out, &again); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if again != want {
		t.Fatalf("round trip gave %+v\n%s", again, out)
	}
}

func TestUnitsYAMLErrors(t *testing.T) {
	for _, in := range []string{"s: 12XB", "m: 100%", "t: soon", "d: -1s", "c: 25:00", "s: [1]"} {
		var doc unitsDoc
		if err := yaml.Unmarshal([]byte(in), &doc); err == nil {
			t.Errorf("%q: want an error", in)
		}
	}
}
```

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test ./internal/config/`
Expected: FAIL to build with `undefined: Size` and the other types.

- [ ] **Step 4: Write the implementation**

Create `internal/config/units.go`:

```go
// Package config loads the configuration: embedded defaults, the user's
// file merged over them, presets expanded, everything validated.
package config

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Size is a number of bytes. In YAML it is a bare number of bytes, or a
// number followed by KiB, MiB, GiB or TiB.
type Size int64

var sizeUnits = []struct {
	suffix string
	factor int64
}{
	{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1},
}

// ParseSize parses "0", "1024", "500GiB" or "1.5TiB".
func ParseSize(s string) (Size, error) {
	t := strings.TrimSpace(s)
	factor := int64(1)
	for _, u := range sizeUnits {
		if rest, ok := strings.CutSuffix(t, u.suffix); ok {
			factor, t = u.factor, strings.TrimSpace(rest)
			break
		}
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || math.IsNaN(f) || f < 0 || f*float64(factor) >= math.MaxInt64 {
		return 0, fmt.Errorf("invalid size %q (use a number of bytes, or KiB, MiB, GiB, TiB)", s)
	}
	return Size(f * float64(factor)), nil
}

// String prints the size with the largest unit that divides it exactly.
func (s Size) String() string {
	for _, u := range sizeUnits[:4] {
		if s != 0 && int64(s)%u.factor == 0 {
			return strconv.FormatInt(int64(s)/u.factor, 10) + u.suffix
		}
	}
	return strconv.FormatInt(int64(s), 10)
}

func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseSize(n.Value)
	if err != nil {
		return err
	}
	*s = v
	return nil
}

func (s Size) MarshalYAML() (any, error) { return s.String(), nil }

// MinFree is the free-space threshold: a percentage of the filesystem or a
// size. At most one of the two fields is set.
type MinFree struct {
	Percent float64
	Bytes   Size
}

// ParseMinFree parses "5%" or a size.
func ParseMinFree(s string) (MinFree, error) {
	t := strings.TrimSpace(s)
	if p, ok := strings.CutSuffix(t, "%"); ok {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || math.IsNaN(f) || f < 0 || f >= 100 {
			return MinFree{}, fmt.Errorf("invalid percentage %q (from 0 to under 100)", s)
		}
		return MinFree{Percent: f}, nil
	}
	b, err := ParseSize(t)
	if err != nil {
		return MinFree{}, fmt.Errorf("invalid min_free %q (use a percentage such as 5%%, or a size)", s)
	}
	return MinFree{Bytes: b}, nil
}

// Threshold returns the number of bytes that must stay free on a
// filesystem of the given total size.
func (m MinFree) Threshold(total uint64) uint64 {
	if m.Percent > 0 {
		return uint64(float64(total) * m.Percent / 100)
	}
	return uint64(m.Bytes)
}

func (m MinFree) String() string {
	if m.Percent > 0 {
		return strconv.FormatFloat(m.Percent, 'f', -1, 64) + "%"
	}
	return m.Bytes.String()
}

func (m *MinFree) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseMinFree(n.Value)
	if err != nil {
		return err
	}
	*m = v
	return nil
}

func (m MinFree) MarshalYAML() (any, error) { return m.String(), nil }

// TTL is how long a revalidated object stays fresh. Forever never rechecks.
type TTL struct {
	D       time.Duration
	Forever bool
}

// ParseTTL parses a Go duration such as "30s", or "forever".
func ParseTTL(s string) (TTL, error) {
	t := strings.TrimSpace(s)
	if t == "forever" {
		return TTL{Forever: true}, nil
	}
	d, err := time.ParseDuration(t)
	if err != nil || d < 0 {
		return TTL{}, fmt.Errorf("invalid ttl %q (use a duration such as 30s, 10m or 24h, or \"forever\")", s)
	}
	return TTL{D: d}, nil
}

// Fresh reports whether an object last confirmed at checkedAt is still
// fresh. A zero checkedAt is never fresh, not even with "forever": that is
// how `admin invalidate` forces a recheck, by zeroing checked_at.
func (t TTL) Fresh(checkedAt, now time.Time) bool {
	if checkedAt.IsZero() {
		return false
	}
	return t.Forever || now.Sub(checkedAt) < t.D
}

func (t TTL) String() string {
	if t.Forever {
		return "forever"
	}
	return t.D.String()
}

func (t *TTL) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseTTL(n.Value)
	if err != nil {
		return err
	}
	*t = v
	return nil
}

func (t TTL) MarshalYAML() (any, error) { return t.String(), nil }

// Duration is a non-negative time.Duration with a YAML form such as "10m".
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(strings.TrimSpace(n.Value))
	if err != nil || v < 0 {
		return fmt.Errorf("invalid duration %q (use a duration such as 30s, 10m or 24h)", n.Value)
	}
	*d = Duration(v)
	return nil
}

func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// ClockTime is a local time of day, "HH:MM".
type ClockTime struct {
	Hour, Minute int
}

// ParseClockTime parses "03:00".
func ParseClockTime(s string) (ClockTime, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return ClockTime{}, fmt.Errorf("invalid time %q (use HH:MM)", s)
	}
	return ClockTime{Hour: t.Hour(), Minute: t.Minute()}, nil
}

func (c ClockTime) String() string { return fmt.Sprintf("%02d:%02d", c.Hour, c.Minute) }

func (c *ClockTime) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseClockTime(n.Value)
	if err != nil {
		return err
	}
	*c = v
	return nil
}

func (c ClockTime) MarshalYAML() (any, error) { return c.String(), nil }
```

- [ ] **Step 5: Run the tests**

Run: `go test ./internal/config/`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum internal/config
git commit -m "feat(config): sizes, min_free, TTLs, durations and clock times with their YAML forms"
```

---

### Task 4: YAML merge

The user's file is merged over the embedded defaults at the level of YAML nodes (spec §5.2): maps merge key by key, scalars replace, lists replace whole.

**Files:**
- Create: `internal/config/merge.go`
- Test: `internal/config/merge_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces (package-private, used by Task 5):
  - `parseRoot(data []byte) (*yaml.Node, error)` — the root mapping of one document, `nil` for an empty document, an error when the root is not a mapping
  - `mergeNodes(dst, src *yaml.Node) *yaml.Node`
  - `mapIndex(m *yaml.Node, key string) int` — index of the key node in `m.Content`, or -1
  - `mapGet(m *yaml.Node, key string) *yaml.Node` — the value node, or `nil`
  - `mapDelete(m *yaml.Node, key string)`

- [ ] **Step 1: Write the failing tests**

Create `internal/config/merge_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func mustRoot(t *testing.T, s string) *yaml.Node {
	t.Helper()
	n, err := parseRoot([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func decodeMap(t *testing.T, n *yaml.Node) map[string]any {
	t.Helper()
	var m map[string]any
	if n != nil {
		if err := n.Decode(&m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestParseRoot(t *testing.T) {
	for _, in := range []string{"", "# only a comment\n", "~\n"} {
		n, err := parseRoot([]byte(in))
		if err != nil || n != nil {
			t.Errorf("parseRoot(%q) = %v, %v; want nil, nil", in, n, err)
		}
	}
	if _, err := parseRoot([]byte("- a\n- b\n")); err == nil {
		t.Error("a list at the top level: want an error")
	}
	if _, err := parseRoot([]byte("a: [unclosed")); err == nil {
		t.Error("broken YAML: want an error")
	}
}

func TestMergeNodes(t *testing.T) {
	dst := mustRoot(t, `
listen: ":8080"
cleanup: { max_size: 0, min_free: 5% }
repos:
  pypi:
    format: pypi
    upstreams: [ { preset: pypi.org } ]
`)
	src := mustRoot(t, `
data: /srv
cleanup: { max_size: 500GiB }
repos:
  pypi:
    upstreams: [ { name: internal }, { preset: pypi.org } ]
  tools:
    format: raw
`)
	got := decodeMap(t, mergeNodes(dst, src))
	want := map[string]any{
		"listen":  ":8080",
		"data":    "/srv",
		"cleanup": map[string]any{"max_size": "500GiB", "min_free": "5%"},
		"repos": map[string]any{
			"pypi": map[string]any{
				"format":    "pypi",
				"upstreams": []any{map[string]any{"name": "internal"}, map[string]any{"preset": "pypi.org"}},
			},
			"tools": map[string]any{"format": "raw"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged:\n%#v\nwant:\n%#v", got, want)
	}
}

// A null in the user's file must not erase the defaults under the key: a
// `cleanup:` whose children are all commented out is a mapping with a null
// value, and it used to switch the disk protection off in silence.
func TestNullNeverOverridesTheDefaults(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ncleanup:\nrepos:\nlisten:\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cleanup.MinFree.Percent != 5 || cfg.Cleanup.At.Hour != 3 {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	if cfg.Listen != ":8080" {
		t.Errorf("listen: %q", cfg.Listen)
	}
	if len(cfg.Repos) != 1 || cfg.Repos[0].Name != "pypi" {
		t.Errorf("repos: %+v", cfg.Repos)
	}
	// A null for a repo the defaults define keeps the built-in repo.
	cfg, err = loadString(t, "data: /d\nrepos: { pypi: ~ }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 1 || cfg.Repos[0].Name != "pypi" {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	// A null for a key the defaults do not have is still an empty definition.
	if _, err := loadString(t, "data: /d\nrepos: { tools: ~ }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "repos.tools: empty definition") {
		t.Fatalf("repos: { tools: ~ }: %v", err)
	}
}

func TestMergeNodesNil(t *testing.T) {
	a := mustRoot(t, "a: 1\n")
	if mergeNodes(a, nil) != a || mergeNodes(nil, a) != a || mergeNodes(nil, nil) != nil {
		t.Error("nil handling is wrong")
	}
}

func TestMergeScalarReplacesMap(t *testing.T) {
	got := decodeMap(t, mergeNodes(mustRoot(t, "a: {b: 1}\n"), mustRoot(t, "a: 2\n")))
	if !reflect.DeepEqual(got, map[string]any{"a": 2}) {
		t.Fatalf("got %#v", got)
	}
}

func TestMapHelpers(t *testing.T) {
	m := mustRoot(t, "a: 1\nb: 2\nc: 3\n")
	if mapIndex(m, "b") != 2 || mapIndex(m, "z") != -1 {
		t.Error("mapIndex is wrong")
	}
	if v := mapGet(m, "c"); v == nil || v.Value != "3" {
		t.Error("mapGet is wrong")
	}
	if mapGet(m, "z") != nil || mapGet(nil, "a") != nil {
		t.Error("mapGet of a missing key must be nil")
	}
	mapDelete(m, "b")
	mapDelete(m, "z")
	if got := decodeMap(t, m); !reflect.DeepEqual(got, map[string]any{"a": 1, "c": 3}) {
		t.Fatalf("after delete: %#v", got)
	}
}

// FuzzMerge checks that merging two arbitrary documents never panics and
// that merging nothing changes nothing.
func FuzzMerge(f *testing.F) {
	f.Add([]byte("a: {b: 1}\n"), []byte("a: {c: [1, 2]}\n"))
	f.Add([]byte("repos: {pypi: {enabled: false}}\n"), []byte(""))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		ra, err := parseRoot(a)
		if err != nil {
			t.Skip()
		}
		rb, err := parseRoot(b)
		if err != nil {
			t.Skip()
		}
		if ra != nil && mergeNodes(ra, nil) != ra {
			t.Fatal("merging nil changed the destination")
		}
		mergeNodes(ra, rb)
	})
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/config/`
Expected: FAIL to build with `undefined: parseRoot`.

- [ ] **Step 3: Write the implementation**

Create `internal/config/merge.go`:

```go
package config

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// parseRoot parses one YAML document and returns its root mapping. An empty
// document gives nil.
func parseRoot(data []byte) (*yaml.Node, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: the top level must be a mapping", root.Line)
	}
	return root, nil
}

// mergeNodes merges src into dst and returns the result: mappings merge key
// by key, anything else (scalars, lists) is replaced by src. A null in src
// never overrides a value dst already has: "cleanup:" with its children
// commented out is a key with a null value, and it must not switch the disk
// protection off in silence. A null for a key dst lacks is still appended,
// so that an empty repo definition keeps failing.
func mergeNodes(dst, src *yaml.Node) *yaml.Node {
	if src == nil {
		return dst
	}
	if dst == nil || dst.Kind != yaml.MappingNode || src.Kind != yaml.MappingNode {
		return src
	}
	for i := 0; i+1 < len(src.Content); i += 2 {
		key, value := src.Content[i], src.Content[i+1]
		j := mapIndex(dst, key.Value)
		switch {
		case j < 0:
			dst.Content = append(dst.Content, key, value)
		case isNull(value):
		default:
			dst.Content[j+1] = mergeNodes(dst.Content[j+1], value)
		}
	}
	return dst
}

// isNull reports whether n is a null scalar: "~", "null" or nothing at all.
func isNull(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// mapIndex returns the index of the key node in m.Content, or -1.
func mapIndex(m *yaml.Node, key string) int {
	if m == nil || m.Kind != yaml.MappingNode {
		return -1
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return i
		}
	}
	return -1
}

// mapGet returns the value node of key, or nil.
func mapGet(m *yaml.Node, key string) *yaml.Node {
	if i := mapIndex(m, key); i >= 0 {
		return m.Content[i+1]
	}
	return nil
}

// mapDelete removes key and its value.
func mapDelete(m *yaml.Node, key string) {
	if i := mapIndex(m, key); i >= 0 {
		m.Content = append(m.Content[:i], m.Content[i+2:]...)
	}
}
```

- [ ] **Step 4: Run the tests and a short fuzz**

Run: `go test ./internal/config/ && go test ./internal/config/ -run '^$' -fuzz '^FuzzMerge$' -fuzztime 10s`
Expected: PASS, and the fuzz run ends without a failure.

- [ ] **Step 5: Commit**

```bash
git add internal/config
git commit -m "feat(config): YAML node merge, maps merge and lists replace"
```

---

### Task 5: Store identifiers and key validation

An object is named by repo, upstream and key (spec §4.2, §4.3). Validation is what keeps a request path from ever escaping the data directory, so it comes with a fuzz target. It is written before the configuration loader, which uses the same name rules.

**Files:**
- Create: `internal/store/key.go`
- Test: `internal/store/key_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `const MaxSegment = 250`, `const MaxKey = 2048`
  - `var ErrInvalidKey error`
  - `ValidateRepo(name string) error`, `ValidateUpstream(name string) error`, `ValidateKey(key string) error` (the last wraps `ErrInvalidKey`)
  - `type ID struct{ Repo, Upstream, Key string }`, `(ID).Validate() error` (wraps `ErrInvalidKey`), `(ID).String() string`

- [ ] **Step 1: Write the failing tests**

Create `internal/store/key_test.go`:

```go
package store

import (
	"errors"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateRepoAndUpstream(t *testing.T) {
	for _, name := range []string{"pypi", "tools-2", "0day"} {
		if err := ValidateRepo(name); err != nil {
			t.Errorf("ValidateRepo(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", "PyPI", "_status", "-x", "a.b", "a/b", "a b", strings.Repeat("a", 251)} {
		if err := ValidateRepo(name); err == nil {
			t.Errorf("ValidateRepo(%q): want an error", name)
		}
	}
	// "v2" is reserved: Docker clients ask for /v2/ at the host root.
	err := ValidateRepo("v2")
	if err == nil || !strings.Contains(err.Error(), "/v2/") {
		t.Errorf("ValidateRepo(\"v2\") = %v, want an error that says why", err)
	}
	if err := ValidateRepo("v20"); err != nil {
		t.Errorf("only \"v2\" itself is reserved: %v", err)
	}
	for _, name := range []string{"pypi.org", "internal", "files.pythonhosted.org", "up-1"} {
		if err := ValidateUpstream(name); err != nil {
			t.Errorf("ValidateUpstream(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", ".", "..", ".hidden", "Up", "a/b", "a_b"} {
		if err := ValidateUpstream(name); err == nil {
			t.Errorf("ValidateUpstream(%q): want an error", name)
		}
	}
}

func TestValidateKey(t *testing.T) {
	good := []string{
		"simple/requests/page",
		"files/requests/requests-2.32.3-py3-none-any.whl",
		"files/requests/requests-2.32.3-py3-none-any.whl.metadata",
		"dist/v20.1.0/node-v20.1.0.tar.gz",
		".well-known/x", "a", "naïve/ключ",
		strings.Repeat("a", MaxSegment),
	}
	for _, key := range good {
		if err := ValidateKey(key); err != nil {
			t.Errorf("ValidateKey(%q): %v", key, err)
		}
	}
	bad := []string{
		"", "/", "/a", "a/", "a//b", ".", "..", "a/./b", "a/../b", "../etc/passwd",
		"a\\b", "a\x00b", "a\nb", "a\x7fb", "bad\xffutf8",
		// C1 controls, which arrive as two UTF-8 bytes: U+0085 (NEL) and
		// U+009F, invisible in a file name and refused like the C0 ones.
		"ab", "ab", "",
		strings.Repeat("a", MaxSegment+1),
		strings.Repeat("ab/", MaxKey/3+1) + "x",
	}
	for _, key := range bad {
		err := ValidateKey(key)
		if !errors.Is(err, ErrInvalidKey) {
			t.Errorf("ValidateKey(%q) = %v, want ErrInvalidKey", key, err)
		}
	}
}

func TestIDValidate(t *testing.T) {
	ok := ID{Repo: "pypi", Upstream: "pypi.org", Key: "simple/requests/page"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := ok.String(); got != "pypi/pypi.org/simple/requests/page" {
		t.Errorf("String() = %q", got)
	}
	for _, id := range []ID{
		{Repo: "PyPI", Upstream: "pypi.org", Key: "a"},
		{Repo: "pypi", Upstream: "..", Key: "a"},
		{Repo: "pypi", Upstream: "pypi.org", Key: "../a"},
	} {
		if err := id.Validate(); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%+v: got %v, want ErrInvalidKey", id, err)
		}
	}
}

// FuzzValidateKey checks that a key that passes validation is already clean
// and stays inside the directory it is joined to.
func FuzzValidateKey(f *testing.F) {
	f.Add("files/requests/requests-2.32.3.tar.gz")
	f.Add("../../etc/passwd")
	f.Add("a//b")
	f.Fuzz(func(t *testing.T, key string) {
		if ValidateKey(key) != nil {
			t.Skip()
		}
		if path.Clean(key) != key {
			t.Fatalf("valid key %q is not clean", key)
		}
		root := filepath.FromSlash("/data/objects/repo/upstream")
		joined := filepath.Join(root, filepath.FromSlash(key))
		if !strings.HasPrefix(joined, root+string(filepath.Separator)) {
			t.Fatalf("valid key %q escapes: %q", key, joined)
		}
	})
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to build with `undefined: ValidateRepo`.

- [ ] **Step 3: Write the implementation**

Create `internal/store/key.go`:

```go
// Package store holds the cached objects: natural paths, one JSON sidecar
// per object, and a commit protocol in which an object that exists is
// complete and described (spec §4).
package store

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxSegment is the longest key segment, in bytes. It leaves room for
	// the ".json" of the sidecar under the 255-byte limit of file names.
	MaxSegment = 250
	// MaxKey is the longest key, in bytes.
	MaxKey = 2048
)

// ErrInvalidKey is wrapped by every validation error of an ID.
var ErrInvalidKey = errors.New("store: invalid key")

var (
	repoRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	upstreamRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)
)

// ValidateRepo checks a repo name: lower-case letters, digits and '-'. The
// name "v2" is reserved, because a Docker client asks for /v2/ at the host
// root and a repo of that name would sit on the same path.
func ValidateRepo(name string) error {
	if name == "v2" {
		return fmt.Errorf("invalid repo name %q (reserved: Docker clients require /v2/ at the host root)", name)
	}
	if len(name) > MaxSegment || !repoRE.MatchString(name) {
		return fmt.Errorf("invalid repo name %q (lower-case letters, digits and '-', not starting with '-')", name)
	}
	return nil
}

// ValidateUpstream checks an upstream name: like a repo name, plus '.'.
func ValidateUpstream(name string) error {
	if len(name) > MaxSegment || !upstreamRE.MatchString(name) {
		return fmt.Errorf("invalid upstream name %q (lower-case letters, digits, '-' and '.', starting with a letter or digit)", name)
	}
	return nil
}

// ValidateKey checks a key: '/'-separated segments, each non-empty, at most
// MaxSegment bytes, not "." or "..", without control characters or
// backslashes; valid UTF-8 and at most MaxKey bytes overall.
func ValidateKey(key string) error {
	if key == "" || len(key) > MaxKey || !utf8.ValidString(key) {
		return fmt.Errorf("%w: %.80q", ErrInvalidKey, key)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." || len(seg) > MaxSegment {
			return fmt.Errorf("%w: %.80q", ErrInvalidKey, key)
		}
		// Every Unicode control character, not only the C0 bytes: the C1
		// range is two UTF-8 bytes and just as invisible in a file name.
		for _, r := range seg {
			if unicode.IsControl(r) || r == '\\' {
				return fmt.Errorf("%w: %.80q", ErrInvalidKey, key)
			}
		}
	}
	return nil
}

// ID names one object.
type ID struct {
	Repo, Upstream, Key string
}

// Validate checks the three parts. Every error wraps ErrInvalidKey.
func (id ID) Validate() error {
	if err := ValidateRepo(id.Repo); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKey, err)
	}
	if err := ValidateUpstream(id.Upstream); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidKey, err)
	}
	return ValidateKey(id.Key)
}

func (id ID) String() string { return id.Repo + "/" + id.Upstream + "/" + id.Key }
```

- [ ] **Step 4: Run the tests and a short fuzz**

Run: `go test ./internal/store/ && go test ./internal/store/ -run '^$' -fuzz '^FuzzValidateKey$' -fuzztime 10s`
Expected: PASS, and the fuzz run ends without a failure.

- [ ] **Step 5: Commit**

```bash
git add internal/store
git commit -m "feat(store): object identifiers and key validation with a fuzz target"
```

---

### Task 6: Configuration loader: defaults, merge, presets, validation, secrets

`Load` turns the embedded defaults and the optional user file into the resolved `Config` the rest of the program uses (spec §5). Everything in spec §5.4 fails here, with a message that names the field.

**Files:**
- Create: `internal/config/defaults.yaml`
- Create: `internal/config/config.go`, `internal/config/raw.go`, `internal/config/load.go`, `internal/config/resolve.go`
- Test: `internal/config/load_test.go`, `internal/config/resolve_test.go`

**Interfaces:**
- Consumes: `parseRoot`, `mergeNodes`, `mapIndex`, `mapGet`, `mapDelete` (Task 4); `Size`, `MinFree`, `TTL`, `Duration`, `ClockTime` (Task 3); `store.ValidateRepo`, `store.ValidateUpstream` (Task 5).
- Produces:
  - `const FormatPyPI = "pypi"`, `const FormatRaw = "raw"`
  - `type Options struct{ Path, Data string; Getenv func(string) (string, bool) }`
  - `Load(opts Options) (*Config, error)`
  - `type Config struct{ Listen, AdminListen, Data string; TLS TLS; Dashboard bool; ShutdownDrain Duration; BuiltinRepos bool; Log Log; Egress Egress; Cleanup Cleanup; Repos []*Repo }` — `Repos` holds the enabled repos only, sorted by name; `Data` is absolute
  - `(*Config).Repo(name string) *Repo`
  - `type TLS struct{ Cert, Key string }`, `(TLS).Enabled() bool`; `type Log struct{ Level, Format string }`; `type Egress struct{ Proxy string; NoProxy []string; CAFile string }`; `type Cleanup struct{ MaxSize Size; UnusedDays int; MinFree MinFree; At ClockTime }`
  - `type Repo struct{ Name, Format string; UnusedDays int; Deny []string; Upstreams []*Upstream }` — `UnusedDays` is the repo's own value, else `cleanup.unused_days`; 0 keeps forever
  - `type Upstream struct{ Preset, Name, URL string; Auth *Auth; Names []string; TTL TTL; NotFoundTTL Duration; FileHosts []string; MaxDownloads int }` — `URL` always ends in `/`
  - `type Auth struct{ Username, PasswordEnv, PasswordFile, TokenEnv, TokenFile string }`, `(*Auth).Password() string`, `(*Auth).Token() string`

- [ ] **Step 1: Write the failing tests for the happy paths**

Create `internal/config/load_test.go`:

```go
package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// loadString writes text to a temporary file and loads it with a fake
// environment.
func loadString(t *testing.T, text string, env map[string]string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(Options{Path: path, Getenv: func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}})
}

func TestEmbeddedDefaultsAreStrict(t *testing.T) {
	if err := strictCheck(defaultsYAML); err != nil {
		t.Fatal(err)
	}
}

func TestDefaultsOnly(t *testing.T) {
	cfg, err := Load(Options{Data: "/srv/kissmirror"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8080" || cfg.AdminListen != "127.0.0.1:8081" || cfg.Data != "/srv/kissmirror" {
		t.Errorf("listeners or data: %+v", cfg)
	}
	if !cfg.Dashboard || !cfg.BuiltinRepos || cfg.TLS.Enabled() || cfg.ShutdownDrain != Duration(10*time.Second) {
		t.Errorf("flags: %+v", cfg)
	}
	if cfg.Log != (Log{Level: "info", Format: "json"}) {
		t.Errorf("log: %+v", cfg.Log)
	}
	wantCleanup := Cleanup{UnusedDays: 90, MinFree: MinFree{Percent: 5}, At: ClockTime{Hour: 3}}
	if cfg.Cleanup != wantCleanup {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	if len(cfg.Repos) != 1 {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	want := &Repo{Name: "pypi", Format: FormatPyPI, UnusedDays: 90, Upstreams: []*Upstream{{
		Preset: "pypi.org", Name: "pypi.org", URL: "https://pypi.org/simple/",
		TTL: TTL{D: 10 * time.Minute}, NotFoundTTL: Duration(10 * time.Minute),
		FileHosts: []string{"files.pythonhosted.org"}, MaxDownloads: 32,
	}}}
	if !reflect.DeepEqual(cfg.Repos[0], want) {
		t.Errorf("pypi repo:\n got %+v\nwant %+v", cfg.Repos[0].Upstreams[0], want.Upstreams[0])
	}
	if cfg.Repo("pypi") != cfg.Repos[0] || cfg.Repo("nope") != nil {
		t.Error("Repo lookup is wrong")
	}
}

// A repo takes cleanup.unused_days unless it sets its own; 0 keeps forever
// (spec §5.3 and §10, cleanup rule 1).
func TestUnusedDaysPerRepo(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
cleanup: { unused_days: 30 }
repos:
  tools:
    format: raw
    unused_days: 0
    upstreams: [ { name: a, url: "https://x/" } ]
  keep:
    format: raw
    unused_days: 7
    upstreams: [ { name: a, url: "https://x/" } ]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"pypi": 30, "tools": 0, "keep": 7} {
		if got := cfg.Repo(name).UnusedDays; got != want {
			t.Errorf("%s: unused_days = %d, want %d", name, got, want)
		}
	}
}

func TestDataIsRequired(t *testing.T) {
	if _, err := Load(Options{}); err == nil {
		t.Fatal("want an error")
	}
}

const companyFile = `
data: /srv/kissmirror
cleanup: { max_size: 500GiB, unused_days: 90 }
repos:
  pypi:
    upstreams:
      - name: internal
        url: https://nexus.corp/repository/pypi-hosted/simple
        auth: { username: ci, password_env: NEXUS_PASSWORD }
        names: ["acme-*", "corp-utils"]
      - preset: pypi.org
`

func TestCompanyFile(t *testing.T) {
	cfg, err := loadString(t, companyFile, map[string]string{"NEXUS_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	wantCleanup := Cleanup{MaxSize: 500 << 30, UnusedDays: 90, MinFree: MinFree{Percent: 5}, At: ClockTime{Hour: 3}}
	if cfg.Cleanup != wantCleanup {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	ups := cfg.Repo("pypi").Upstreams
	if len(ups) != 2 || ups[0].Name != "internal" || ups[1].Name != "pypi.org" {
		t.Fatalf("upstreams: %+v", ups)
	}
	in := ups[0]
	if in.URL != "https://nexus.corp/repository/pypi-hosted/simple/" {
		t.Errorf("url: %q (a trailing slash must be added)", in.URL)
	}
	if in.TTL != (TTL{D: 30 * time.Second}) || in.NotFoundTTL != Duration(10*time.Minute) || in.MaxDownloads != 32 {
		t.Errorf("defaults of a custom pypi upstream: %+v", in)
	}
	if !reflect.DeepEqual(in.Names, []string{"acme-*", "corp-utils"}) || in.FileHosts != nil {
		t.Errorf("names or file hosts: %+v", in)
	}
	if in.Auth == nil || in.Auth.Username != "ci" || in.Auth.Password() != "s3cret" || in.Auth.Token() != "" {
		t.Errorf("auth: %+v", in.Auth)
	}
	if ups[1].Auth != nil || ups[1].TTL != (TTL{D: 10 * time.Minute}) {
		t.Errorf("preset upstream: %+v", ups[1])
	}
}

func TestBuiltinReposFalse(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nbuiltin_repos: false\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 0 || cfg.BuiltinRepos {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
}

func TestDisableBuiltinRepo(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { enabled: false } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 0 {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
}

func TestRawRepoAndOrder(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
dashboard: false
shutdown_drain: 0s
repos:
  tools:
    format: raw
    deny: ["*.exe"]
    upstreams:
      - { name: nodejs, url: "https://nodejs.org/dist" }
      - { name: archive, url: "http://archive.example/pub/", ttl: forever, not_found_ttl: 1m, max_downloads: 4 }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dashboard || cfg.ShutdownDrain != 0 {
		t.Errorf("dashboard %v, drain %v", cfg.Dashboard, cfg.ShutdownDrain)
	}
	if len(cfg.Repos) != 2 || cfg.Repos[0].Name != "pypi" || cfg.Repos[1].Name != "tools" {
		t.Fatalf("repos must be sorted by name: %+v", cfg.Repos)
	}
	tools := cfg.Repos[1]
	if tools.Format != FormatRaw || !reflect.DeepEqual(tools.Deny, []string{"*.exe"}) {
		t.Errorf("tools: %+v", tools)
	}
	a, b := tools.Upstreams[0], tools.Upstreams[1]
	if a.URL != "https://nodejs.org/dist/" || a.TTL != (TTL{D: 24 * time.Hour}) {
		t.Errorf("first upstream: %+v", a)
	}
	if !b.TTL.Forever || b.NotFoundTTL != Duration(time.Minute) || b.MaxDownloads != 4 {
		t.Errorf("second upstream: %+v", b)
	}
}

func TestPresetOverrides(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  pypi:
    upstreams:
      - { preset: pypi.org, name: mirror, ttl: 1m, max_downloads: 4, file_hosts: [files.example] }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := cfg.Repo("pypi").Upstreams[0]
	if u.Name != "mirror" || u.Preset != "pypi.org" || u.URL != "https://pypi.org/simple/" ||
		u.TTL != (TTL{D: time.Minute}) || u.MaxDownloads != 4 || !reflect.DeepEqual(u.FileHosts, []string{"files.example"}) {
		t.Fatalf("got %+v", u)
	}
}

func TestDataFlagOverridesFileAndBecomesAbsolute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.yaml")
	if err := os.WriteFile(path, []byte("data: /from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Options{Path: path, Data: "relative/dir"})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cfg.Data) || filepath.Base(cfg.Data) != "dir" {
		t.Fatalf("data = %q", cfg.Data)
	}
}

func TestSecretsFromFiles(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "pw")
	tok := filepath.Join(dir, "tok")
	os.WriteFile(pw, []byte("from-file\n"), 0o600)
	os.WriteFile(tok, []byte("tok-123\r\n"), 0o600)
	cfg, err := loadString(t, `
data: /d
repos:
  tools:
    format: raw
    upstreams:
      - { name: a, url: "https://a.example/", auth: { username: u, password_file: `+pw+` } }
      - { name: b, url: "https://b.example/", auth: { token_file: `+tok+` } }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	ups := cfg.Repo("tools").Upstreams
	if ups[0].Auth.Password() != "from-file" || ups[1].Auth.Token() != "tok-123" {
		t.Fatalf("secrets: %q, %q", ups[0].Auth.Password(), ups[1].Auth.Token())
	}
}

func TestMissingFile(t *testing.T) {
	if _, err := Load(Options{Path: filepath.Join(t.TempDir(), "absent.yaml")}); err == nil {
		t.Fatal("want an error")
	}
}
```

- [ ] **Step 2: Write the failing tests for every validation failure of spec §5.4**

Create `internal/config/resolve_test.go`:

```go
package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidationFailures(t *testing.T) {
	raw := func(upstream string) string {
		return "data: /d\nrepos:\n  tools:\n    format: raw\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct {
		name, yaml, want string
	}{
		{"unknown key", "data: /d\nlisen: x\n", "lisen"},
		{"presets in a user file", "data: /d\npresets: { x: { format: raw, url: \"https://x/\" } }\n", "presets cannot be defined"},
		{"bad repo name", "data: /d\nrepos: { Bad_Name: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.Bad_Name: invalid repo name"},
		{"empty repo", "data: /d\nrepos: { tools: ~ }\n", "repos.tools: empty definition"},
		{"no format", "data: /d\nrepos: { tools: { upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi" or "raw"`},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi" or "raw"`},
		{"no upstreams", "data: /d\nrepos: { tools: { format: raw } }\n", "at least one upstream"},
		{"empty deny glob", "data: /d\nrepos: { tools: { format: raw, deny: [\"\"], upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "empty pattern"},
		{"unknown preset", raw(`{ preset: nope }`), `unknown preset "nope"`},
		{"preset of another format", raw(`{ preset: pypi.org }`), "is for format"},
		{"no name", raw(`{ url: "https://x/" }`), "name is required"},
		{"bad upstream name", raw(`{ name: "Bad Name", url: "https://x/" }`), "invalid upstream name"},
		{"duplicate upstream", "data: /d\nrepos:\n  tools:\n    format: raw\n    upstreams:\n      - { name: a, url: \"https://x/\" }\n      - { name: a, url: \"https://y/\" }\n", `duplicate upstream name "a"`},
		{"no url", raw(`{ name: a }`), "must be an absolute http or https URL"},
		{"relative url", raw(`{ name: a, url: "nexus/repo" }`), "must be an absolute http or https URL"},
		{"url with credentials", raw(`{ name: a, url: "https://u:p@x/" }`), "must be an absolute http or https URL"},
		{"url with query", raw(`{ name: a, url: "https://x/?a=1" }`), "must be an absolute http or https URL"},
		{"file_hosts on raw", raw(`{ name: a, url: "https://x/", file_hosts: [y] }`), "file_hosts"},
		{"max_downloads zero", raw(`{ name: a, url: "https://x/", max_downloads: 0 }`), "max_downloads"},
		{"empty names glob", raw(`{ name: a, url: "https://x/", names: [""] }`), "empty pattern"},
		{"forever on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, ttl: forever } ] } }\n", `"forever" is only allowed for raw`},
		{"auth with both forms", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: P, token_env: T } }`), "auth needs"},
		{"auth with two passwords", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: P, password_file: /f } }`), "auth needs"},
		{"auth without a secret", raw(`{ name: a, url: "https://x/", auth: { username: u } }`), "auth needs"},
		{"auth env not set", raw(`{ name: a, url: "https://x/", auth: { username: u, password_env: NOPE } }`), "environment variable NOPE is not set"},
		{"auth env empty", raw(`{ name: a, url: "https://x/", auth: { token_env: EMPTY } }`), "is empty"},
		{"auth file unreadable", raw(`{ name: a, url: "https://x/", auth: { token_file: /no/such/file } }`), "/no/such/file"},
		{"tls half set", "data: /d\ntls: { cert: /c.pem }\n", "cert and key must be set together"},
		{"bad size", "data: /d\ncleanup: { max_size: 12XB }\n", "invalid size"},
		{"bad min_free", "data: /d\ncleanup: { min_free: 100% }\n", "invalid percentage"},
		{"bad clock", "data: /d\ncleanup: { at: \"25:00\" }\n", "invalid time"},
		{"negative unused_days", "data: /d\ncleanup: { unused_days: -1 }\n", "cleanup.unused_days"},
		{"negative repo unused_days", "data: /d\nrepos: { pypi: { unused_days: -1 } }\n", "repos.pypi.unused_days"},
		{"bad duration", raw(`{ name: a, url: "https://x/", not_found_ttl: soon }`), "invalid duration"},
		{"bad ttl", raw(`{ name: a, url: "https://x/", ttl: soon }`), "invalid ttl"},
		{"bad drain", "data: /d\nshutdown_drain: -5s\n", "invalid duration"},
		{"bad log level", "data: /d\nlog: { level: loud }\n", "log.level"},
		{"bad log format", "data: /d\nlog: { format: xml }\n", "log.format"},
		{"bad proxy", "data: /d\negress: { proxy: \"not a url\" }\n", "egress.proxy"},
		{"missing ca_file", "data: /d\negress: { ca_file: /no/such/ca.pem }\n", "egress.ca_file"},
		{"empty listen", "data: /d\nlisten: \"\"\n", "listen"},
		{"listen without a port", "data: /d\nlisten: \"0.0.0.0\"\n", "listen"},
		{"listen with an empty port", "data: /d\nlisten: \"0.0.0.0:\"\n", "listen"},
		{"listen with a bad port", "data: /d\nlisten: \"0.0.0.0:http server\"\n", "listen"},
		{"listen with a port out of range", "data: /d\nlisten: \":70000\"\n", "listen"},
		{"bad admin_listen", "data: /d\nadmin_listen: \"127.0.0.1\"\n", "admin_listen"},
		{"top level is a list", "- a\n", "mapping"},
	}
	env := map[string]string{"EMPTY": ""}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, env)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
			if !strings.Contains(err.Error(), "kissmirror.yaml") {
				t.Errorf("error %q does not name the file", err)
			}
		})
	}
}

// The proxy URL can hold a password, so an error about it names the field
// and says what is wrong, never the value.
func TestProxyErrorNeverEchoesTheURL(t *testing.T) {
	_, err := loadString(t, "data: /d\negress: { proxy: \"ci:hunter2@egress.internal:3128\" }\n", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "egress.internal") {
		t.Fatalf("the error echoes the proxy URL: %v", err)
	}
	if !strings.Contains(err.Error(), "egress.proxy") {
		t.Errorf("the error does not name the field: %v", err)
	}
}

// ca_file must be a PEM bundle, not merely a file that exists: a wrong path
// to a text file would otherwise be found only when a fetch fails.
func TestCAFileMustHoldACertificate(t *testing.T) {
	dir := t.TempDir()
	junk := filepath.Join(dir, "junk.pem")
	if err := os.WriteFile(junk, []byte("-----BEGIN CERTIFICATE-----\nnot base64\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadString(t, "data: /d\negress: { ca_file: "+junk+" }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "egress.ca_file") {
		t.Fatalf("a file that is not PEM: %v", err)
	}
	good := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(good, testCertPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadString(t, "data: /d\negress: { ca_file: "+good+" }\n", nil); err != nil {
		t.Fatalf("a real PEM bundle: %v", err)
	}
}

// testCertPEM makes a throw-away self-signed certificate in PEM form.
func testCertPEM(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test"}, IsCA: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestListenAddresses(t *testing.T) {
	for _, addr := range []string{":8080", "127.0.0.1:8081", "[::1]:8080", ":0", ":http", "0.0.0.0:65535"} {
		if _, err := loadString(t, "data: /d\nlisten: \""+addr+"\"\n", nil); err != nil {
			t.Errorf("listen %q: %v", addr, err)
		}
	}
}

func TestDisabledRepoIsNotResolved(t *testing.T) {
	// A disabled repo may name a secret that is not available here.
	_, err := loadString(t, `
data: /d
repos:
  tools:
    format: raw
    enabled: false
    upstreams: [ { name: a, url: "https://x/", auth: { token_env: NOT_SET } } ]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
}
```

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test ./internal/config/`
Expected: FAIL to build with `undefined: Load`, `undefined: Options` and others.

- [ ] **Step 4: Write the embedded defaults**

Create `internal/config/defaults.yaml`:

```yaml
# KissMirror built-in defaults. The user's file is merged over this one:
# maps merge key by key, scalars replace, lists replace whole.
listen: ":8080"
admin_listen: "127.0.0.1:8081"
dashboard: true
shutdown_drain: 10s
builtin_repos: true
log: { level: info, format: json }
cleanup: { max_size: 0, unused_days: 90, min_free: 5%, at: "03:00" }

# Upstream presets: what the project tests against. A preset carries the URL
# and everything learned in testing. Names are frozen once released.
presets:
  pypi.org:
    format: pypi
    url: https://pypi.org/simple/
    file_hosts: [files.pythonhosted.org]
    ttl: 10m

# Built-in repos, enabled by default. Names are frozen once released, because
# they appear in client URLs.
repos:
  pypi:
    format: pypi
    upstreams:
      - preset: pypi.org
```

- [ ] **Step 5: Write the types**

Create `internal/config/config.go`:

```go
package config

import (
	"fmt"
	"log/slog"
)

// Formats of a repo.
const (
	FormatPyPI = "pypi"
	FormatRaw  = "raw"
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
	Repos         []*Repo // enabled repos only, sorted by name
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
}

type Egress struct {
	Proxy   string   `yaml:"proxy"`
	NoProxy []string `yaml:"no_proxy"`
	CAFile  string   `yaml:"ca_file"`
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
	UnusedDays int         `yaml:"unused_days"`
	Deny       []string    `yaml:"deny,omitempty"`
	Upstreams  []*Upstream `yaml:"upstreams"`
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
```

Create `internal/config/raw.go`:

```go
package config

// The raw types are what the YAML decodes into. Pointers mean "not set", so
// that presets and defaults can fill the gaps in resolve.go.

type rawConfig struct {
	Listen        string               `yaml:"listen"`
	AdminListen   string               `yaml:"admin_listen"`
	Data          string               `yaml:"data"`
	TLS           TLS                  `yaml:"tls"`
	Dashboard     bool                 `yaml:"dashboard"`
	ShutdownDrain Duration             `yaml:"shutdown_drain"`
	BuiltinRepos  bool                 `yaml:"builtin_repos"`
	Log           Log                  `yaml:"log"`
	Egress        Egress               `yaml:"egress"`
	Cleanup       Cleanup              `yaml:"cleanup"`
	Presets       map[string]rawPreset `yaml:"presets"`
	Repos         map[string]*rawRepo  `yaml:"repos"`
}

type rawPreset struct {
	Format       string    `yaml:"format"`
	URL          string    `yaml:"url"`
	FileHosts    []string  `yaml:"file_hosts"`
	TTL          *TTL      `yaml:"ttl"`
	NotFoundTTL  *Duration `yaml:"not_found_ttl"`
	MaxDownloads *int      `yaml:"max_downloads"`
}

type rawRepo struct {
	Format     string        `yaml:"format"`
	Enabled    *bool         `yaml:"enabled"`
	UnusedDays *int          `yaml:"unused_days"`
	Deny       []string      `yaml:"deny"`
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
}

type rawAuth struct {
	Username     string `yaml:"username"`
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	TokenEnv     string `yaml:"token_env"`
	TokenFile    string `yaml:"token_file"`
}
```

- [ ] **Step 6: Write the loader**

Create `internal/config/load.go`:

```go
package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"

	"gopkg.in/yaml.v3"
)

//go:embed defaults.yaml
var defaultsYAML []byte

// Options selects what Load reads.
type Options struct {
	Path   string                      // the user's file; "" loads the built-in defaults alone
	Data   string                      // when not empty, overrides `data` (the --data flag)
	Getenv func(string) (string, bool) // nil means os.LookupEnv
}

// Load reads the embedded defaults and the user's file, merges them, and
// returns the resolved configuration.
func Load(opts Options) (*Config, error) {
	var user []byte
	if opts.Path != "" {
		b, err := os.ReadFile(opts.Path)
		if err != nil {
			return nil, err
		}
		user = b
	}
	cfg, err := load(defaultsYAML, user, opts)
	if err != nil && opts.Path != "" {
		return nil, fmt.Errorf("%s: %w", opts.Path, err)
	}
	return cfg, err
}

func load(defaults, user []byte, opts Options) (*Config, error) {
	droot, err := parseRoot(defaults)
	if err != nil {
		return nil, fmt.Errorf("embedded defaults: %w", err)
	}
	uroot, err := parseRoot(user)
	if err != nil {
		return nil, err
	}
	// Unknown keys are caught on the user's own text, so that the line
	// numbers of the error are the lines of the user's file.
	if err := strictCheck(user); err != nil {
		return nil, err
	}
	if mapIndex(uroot, "presets") >= 0 {
		return nil, errors.New("presets: presets cannot be defined in a configuration file")
	}
	if v := mapGet(uroot, "builtin_repos"); v != nil {
		var builtin bool
		if err := v.Decode(&builtin); err == nil && !builtin {
			mapDelete(droot, "repos")
		}
	}
	var raw rawConfig
	if merged := mergeNodes(droot, uroot); merged != nil {
		if err := merged.Decode(&raw); err != nil {
			return nil, err
		}
	}
	if opts.Data != "" {
		raw.Data = opts.Data
	}
	return resolve(&raw, opts)
}

// strictCheck decodes one document with unknown keys refused.
func strictCheck(data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var raw rawConfig
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}
```

Create `internal/config/resolve.go`:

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

// defaultTTL is the freshness of pages (pypi) or files (raw) when neither
// the upstream entry nor its preset sets one (spec §5.3).
var defaultTTL = map[string]TTL{
	FormatPyPI: {D: 30 * time.Second},
	FormatRaw:  {D: 24 * time.Hour},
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
		Log: raw.Log, Egress: raw.Egress, Cleanup: raw.Cleanup,
	}
	switch {
	case cfg.Data == "":
		return nil, errors.New("data: required (set `data` in the configuration file, or pass --data)")
	case (cfg.TLS.Cert == "") != (cfg.TLS.Key == ""):
		return nil, errors.New("tls: cert and key must be set together")
	case !slices.Contains([]string{"debug", "info", "warn", "error"}, cfg.Log.Level):
		return nil, fmt.Errorf("log.level: %q is not one of debug, info, warn, error", cfg.Log.Level)
	case !slices.Contains([]string{"json", "text"}, cfg.Log.Format):
		return nil, fmt.Errorf("log.format: %q is not one of json, text", cfg.Log.Format)
	case cfg.Cleanup.UnusedDays < 0:
		return nil, errors.New("cleanup.unused_days: must not be negative")
	}
	for _, l := range []struct{ field, addr string }{{"listen", cfg.Listen}, {"admin_listen", cfg.AdminListen}} {
		if err := checkListen(l.field, l.addr); err != nil {
			return nil, err
		}
	}
	abs, err := filepath.Abs(cfg.Data)
	if err != nil {
		return nil, fmt.Errorf("data: %w", err)
	}
	cfg.Data = abs
	if err := checkEgress(cfg.Egress); err != nil {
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

func resolveRepo(name string, rr *rawRepo, unusedDays int, presets map[string]rawPreset, getenv func(string) (string, bool)) (*Repo, error) {
	where := "repos." + name
	if rr.Format != FormatPyPI && rr.Format != FormatRaw {
		return nil, fmt.Errorf("%s: format must be %q or %q, not %q", where, FormatPyPI, FormatRaw, rr.Format)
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
	repo := &Repo{Name: name, Format: rr.Format, UnusedDays: unusedDays, Deny: rr.Deny}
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
	u := &Upstream{Preset: ru.Preset, Name: ru.Name, URL: ru.URL, Names: ru.Names, FileHosts: ru.FileHosts}
	ttl, notFound, maxDownloads := ru.TTL, ru.NotFoundTTL, ru.MaxDownloads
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

- [ ] **Step 7: Run the tests**

Run: `go test ./internal/config/`
Expected: PASS.

- [ ] **Step 8: Commit**

```bash
git add internal/config
git commit -m "feat(config): embedded defaults, presets, validation and secrets"
```

---

### Task 7: `config show` and `config check`

`Show` prints the effective configuration (spec §5.1: nothing is hidden). Its output is itself a valid, self-contained configuration file: it lists every enabled repo in full and sets `builtin_repos: false`, so loading it gives the same configuration whatever the defaults of a later version. Secrets are never printed.

**Files:**
- Create: `internal/config/show.go`
- Create: `cmd/kissmirror/config_cmd.go`
- Test: `internal/config/show_test.go`, `cmd/kissmirror/config_cmd_test.go`

**Interfaces:**
- Consumes: `config.Load`, `config.Options`, `config.Config` (Task 6); `register` (Task 1).
- Produces: `(*Config).Show(w io.Writer) error`; the commands `kissmirror config check [--data dir] [file]` and `kissmirror config show [--data dir] [file]` (exit 0 on success, 1 on a configuration error, 2 on a usage error).

- [ ] **Step 1: Write the failing tests**

Create `internal/config/show_test.go`:

```go
package config

import (
	"bytes"
	"strings"
	"testing"
)

func show(t *testing.T, cfg *Config) string {
	t.Helper()
	var b bytes.Buffer
	if err := cfg.Show(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestShowRoundTrips(t *testing.T) {
	env := map[string]string{"NEXUS_PASSWORD": "s3cret", "PROXY": "x"}
	texts := map[string]string{
		"company":  companyFile,
		"defaults": "data: /d\n",
		"nothing":  "data: /d\nbuiltin_repos: false\n",
		"disabled": "data: /d\nrepos: { pypi: { enabled: false }, tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", ttl: forever } ] } }\n",
	}
	for name, text := range texts {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadString(t, text, env)
			if err != nil {
				t.Fatal(err)
			}
			first := show(t, cfg)
			again, err := loadString(t, first, env)
			if err != nil {
				t.Fatalf("the output of Show does not load: %v\n%s", err, first)
			}
			if second := show(t, again); second != first {
				t.Fatalf("Show is not stable:\n%s\n---\n%s", first, second)
			}
			if len(again.Repos) != len(cfg.Repos) {
				t.Fatalf("repos: %d, then %d", len(cfg.Repos), len(again.Repos))
			}
		})
	}
}

// An explicit empty file_hosts narrows a preset. Show must write it, or a
// reload of its own output would widen the upstream back to the preset's
// hosts.
func TestExplicitEmptyFileHostsSurvivesShow(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, file_hosts: [] } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := cfg.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("file_hosts: %v", hosts)
	}
	out := show(t, cfg)
	if !strings.Contains(out, "file_hosts: []") {
		t.Fatalf("Show dropped the empty file_hosts:\n%s", out)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hosts := again.Repo("pypi").Upstreams[0].FileHosts; len(hosts) != 0 {
		t.Fatalf("the preset's hosts came back after a reload: %v", hosts)
	}
}

func TestShowNeverPrintsSecrets(t *testing.T) {
	cfg, err := loadString(t, companyFile+"egress: { proxy: \"http://user:hunter2@proxy.corp:3128\" }\n",
		map[string]string{"NEXUS_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, secret := range []string{"s3cret", "hunter2"} {
		if strings.Contains(out, secret) {
			t.Fatalf("Show printed the secret %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"password_env: NEXUS_PASSWORD", "builtin_repos: false", "proxy.corp:3128", "preset: pypi.org", "max_size: 500GiB"} {
		if !strings.Contains(out, want) {
			t.Errorf("Show output lacks %q:\n%s", want, out)
		}
	}
}
```

Create `cmd/kissmirror/config_cmd_test.go`:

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
	if code != 0 || out != "ok: 1 repo enabled: pypi\n" {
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
	code, out, _ = runCLI("config", "check", writeConfig(t, `
data: /d
repos:
  tools: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
  alpha: { format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
`))
	if code != 0 || out != "ok: 3 repos enabled: alpha, pypi, tools\n" {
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

func TestConfigUsage(t *testing.T) {
	for _, args := range [][]string{{"config"}, {"config", "frob"}, {"config", "show", "a", "b"}, {"config", "show", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/config/ ./cmd/kissmirror/`
Expected: FAIL to build with `cfg.Show undefined`, and the command tests fail with `unknown command "config"`.

- [ ] **Step 3: Write the implementation**

Create `internal/config/show.go`:

```go
package config

import (
	"io"
	"net/url"

	"gopkg.in/yaml.v3"
)

// showDoc is the shape of the configuration file.
type showDoc struct {
	Listen        string     `yaml:"listen"`
	AdminListen   string     `yaml:"admin_listen"`
	Data          string     `yaml:"data"`
	TLS           TLS        `yaml:"tls"`
	Dashboard     bool       `yaml:"dashboard"`
	ShutdownDrain Duration   `yaml:"shutdown_drain"`
	BuiltinRepos  bool       `yaml:"builtin_repos"`
	Log           Log        `yaml:"log"`
	Egress        Egress     `yaml:"egress"`
	Cleanup       Cleanup    `yaml:"cleanup"`
	Repos         *yaml.Node `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full and builtin_repos is false, so loading it gives this same
// configuration whatever the built-in defaults of a later version. Secrets
// are never written: Auth keeps them in unexported fields, and a password in
// the proxy URL is masked.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain, BuiltinRepos: false,
		Log: c.Log, Egress: c.Egress, Cleanup: c.Cleanup, Repos: repos,
	}
	if u, err := url.Parse(c.Egress.Proxy); err == nil && u.User != nil {
		doc.Egress.Proxy = u.Redacted()
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Close()
}
```

Create `cmd/kissmirror/config_cmd.go`:

```go
package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
)

func init() {
	register("config", "check or show the configuration", runConfig)
}

func runConfig(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror config check|show [--data dir] [file]"
	if len(args) == 0 || (args[0] != "check" && args[0] != "show") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("config "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "", "data directory; overrides `data` in the file")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cfg, err := config.Load(config.Options{Path: fs.Arg(0), Data: *data})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	if args[0] == "show" {
		if err := cfg.Show(stdout); err != nil {
			fmt.Fprintln(stderr, "kissmirror:", err)
			return 1
		}
		return 0
	}
	names := make([]string, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	switch len(names) {
	case 0:
		fmt.Fprintln(stdout, "ok: no repo enabled")
	case 1:
		fmt.Fprintln(stdout, "ok: 1 repo enabled:", names[0])
	default:
		fmt.Fprintf(stdout, "ok: %d repos enabled: %s\n", len(names), strings.Join(names, ", "))
	}
	return 0
}
```

- [ ] **Step 4: Run the tests**

Run: `go test ./internal/config/ ./cmd/kissmirror/`
Expected: PASS.

- [ ] **Step 5: Try it by hand**

Run: `make build && ./bin/kissmirror config show --data /tmp/km`
Expected: a YAML document with `listen`, `cleanup`, and a `repos` mapping that contains `pypi` with the `pypi.org` upstream, its URL, `ttl: 10m0s` and `max_downloads: 32`.

- [ ] **Step 6: Commit**

```bash
git add internal/config cmd/kissmirror
git commit -m "feat(config): show the effective configuration; config check and show commands"
```

---

### Task 8: The JSON sidecar

Every object has a sidecar that names and describes it (spec §4.4). The path is a hint, the JSON is the truth. `fetched_at` keeps its nanoseconds, because it also stamps the object (spec §4.5); `checked_at` is written to the second.

**Files:**
- Create: `internal/store/meta.go`
- Test: `internal/store/meta_test.go`

**Interfaces:**
- Consumes: `ID`, `ErrInvalidKey` (Task 5).
- Produces:
  - `const MetaVersion = 1`
  - `type Kind string` with `KindPage`, `KindFile`, `KindMetadata`, `KindRaw`
  - `type Meta struct{ V int; Repo, Upstream, Key string; Kind Kind; Name, URL string; Size int64; SHA256, ContentType, ETag, LastModified string; FetchedAt, CheckedAt time.Time }`
  - `(*Meta).ID() ID`, `(*Meta).Encode() ([]byte, error)`, `DecodeMeta(b []byte) (*Meta, error)`

- [ ] **Step 1: Write the failing tests**

Create `internal/store/meta_test.go`:

```go
package store

import (
	"strings"
	"testing"
	"time"
)

func sampleMeta() *Meta {
	return &Meta{
		V: MetaVersion, Repo: "pypi", Upstream: "pypi.org",
		Key:  "files/requests/requests-2.32.3-py3-none-any.whl",
		Kind: KindFile, Name: "requests",
		URL:         "https://files.pythonhosted.org/packages/ab/cd/requests-2.32.3-py3-none-any.whl",
		Size:        64928,
		SHA256:      strings.Repeat("ab", 32),
		ContentType: "application/octet-stream",
		ETag:        `"abc"`, LastModified: "Wed, 29 May 2024 15:37:47 GMT",
		FetchedAt: time.Date(2026, 9, 18, 14, 2, 11, 482913507, time.UTC),
		CheckedAt: time.Date(2026, 9, 18, 15, 0, 0, 999, time.UTC),
	}
}

func TestMetaRoundTrip(t *testing.T) {
	m := sampleMeta()
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{
		`"v": 1`, `"repo": "pypi"`, `"kind": "file"`, `"content_type": "application/octet-stream"`,
		`"fetched_at": "2026-09-18T14:02:11.482913507Z"`, `"checked_at": "2026-09-18T15:00:00Z"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("sidecar lacks %s:\n%s", want, text)
		}
	}
	got, err := DecodeMeta(b)
	if err != nil {
		t.Fatal(err)
	}
	if !got.FetchedAt.Equal(m.FetchedAt) {
		t.Errorf("fetched_at lost precision: %v", got.FetchedAt)
	}
	if !got.CheckedAt.Equal(m.CheckedAt.Truncate(time.Second)) {
		t.Errorf("checked_at: %v", got.CheckedAt)
	}
	got.FetchedAt, got.CheckedAt = m.FetchedAt, m.CheckedAt
	if *got != *m {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, m)
	}
	if got.ID() != (ID{Repo: "pypi", Upstream: "pypi.org", Key: m.Key}) {
		t.Errorf("ID() = %+v", got.ID())
	}
}

func TestMetaOmitsEmptyValidators(t *testing.T) {
	m := sampleMeta()
	m.ETag, m.LastModified = "", ""
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "etag") || strings.Contains(string(b), "last_modified") {
		t.Fatalf("empty validators must be omitted:\n%s", b)
	}
}

func TestMetaValidation(t *testing.T) {
	breakers := map[string]func(*Meta){
		"version": func(m *Meta) { m.V = 2 },
		"repo":    func(m *Meta) { m.Repo = "Bad" },
		"key":     func(m *Meta) { m.Key = "../x" },
		// Encode stays strict: this version writes only the kinds it knows.
		"kind":           func(m *Meta) { m.Kind = "blob" },
		"malformed kind": func(m *Meta) { m.Kind = "Page" },
		"size":           func(m *Meta) { m.Size = -1 },
		"sha256":         func(m *Meta) { m.SHA256 = "abc" },
		"sha256 hex":     func(m *Meta) { m.SHA256 = strings.Repeat("zz", 32) },
		// The sha256 becomes the ETag, so its case is part of the format.
		"sha256 upper case": func(m *Meta) { m.SHA256 = strings.Repeat("AB", 32) },
		"fetched_at":        func(m *Meta) { m.FetchedAt = time.Time{} },
	}
	for name, breakIt := range breakers {
		m := sampleMeta()
		breakIt(m)
		if _, err := m.Encode(); err == nil {
			t.Errorf("%s: Encode must fail", name)
		}
	}
	for _, in := range []string{"", "{", `{"v": 1}`, `[]`} {
		if _, err := DecodeMeta([]byte(in)); err == nil {
			t.Errorf("DecodeMeta(%q): want an error", in)
		}
	}
}

// A later version may add kinds. Decoding accepts any well-formed one, so
// that an older binary does not treat what a newer one wrote as garbage and
// delete it; only Encode is closed to the kinds this version knows.
func TestDecodeAcceptsAnUnknownKind(t *testing.T) {
	sidecar := func(kind string) []byte {
		m := sampleMeta()
		b, err := m.Encode()
		if err != nil {
			t.Fatal(err)
		}
		out := strings.Replace(string(b), `"kind": "file"`, `"kind": "`+kind+`"`, 1)
		if out == string(b) {
			t.Fatal("the sidecar does not hold \"kind\": \"file\"")
		}
		return []byte(out)
	}
	for _, kind := range []string{"blob", "index_2", "x", strings.Repeat("k", 32)} {
		m, err := DecodeMeta(sidecar(kind))
		if err != nil || string(m.Kind) != kind {
			t.Errorf("DecodeMeta with kind %q: %v", kind, err)
		}
	}
	for _, kind := range []string{"", "Page", "2fast", "a b", "with.dot", strings.Repeat("k", 33)} {
		if _, err := DecodeMeta(sidecar(kind)); err == nil {
			t.Errorf("DecodeMeta with kind %q: want an error", kind)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to build with `undefined: Meta`.

- [ ] **Step 3: Write the implementation**

Create `internal/store/meta.go`:

```go
package store

import (
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// MetaVersion is the version of the sidecar format.
const MetaVersion = 1

// Kind says what an object is.
type Kind string

const (
	KindPage     Kind = "page"     // a pypi project page, as received from the upstream
	KindFile     Kind = "file"     // a pypi distribution file
	KindMetadata Kind = "metadata" // PEP 658 metadata of a distribution file
	KindRaw      Kind = "raw"      // a file of a raw repo
)

// kindRE is what a well-formed kind looks like. Decoding accepts any of
// them, not only the four constants above: a later version may add kinds,
// and an older binary must leave what it wrote alone rather than treat it
// as an unreadable sidecar and delete it.
var kindRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// sha256RE is 64 lower-case hexadecimal digits. The case is part of the
// format: the digest is served as the ETag of the object.
var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Meta is the JSON sidecar of one object (spec §4.4). The path of an object
// is a hint; the sidecar is the truth.
//
// Fields: a sidecar rewritten by an older version (PutMeta, which encodes
// the Meta it decoded) loses the fields that version does not know, because
// they never reach the struct. A field that must survive such a rewrite
// needs a bump of MetaVersion, which makes the older version leave the
// sidecar alone instead.
type Meta struct {
	V            int    `json:"v"`
	Repo         string `json:"repo"`
	Upstream     string `json:"upstream"`
	Key          string `json:"key"`
	Kind         Kind   `json:"kind"`
	Name         string `json:"name"` // the package name; empty for raw
	URL          string `json:"url"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	ContentType  string `json:"content_type"`
	ETag         string `json:"etag,omitempty"`          // the upstream's validator
	LastModified string `json:"last_modified,omitempty"` // the upstream's validator
	// FetchedAt is when the bytes were fetched. It keeps its nanoseconds,
	// because it is also the modification time of the object (the stamp
	// check of spec §4.5).
	FetchedAt time.Time `json:"fetched_at"`
	// CheckedAt is the last time the upstream confirmed the object.
	CheckedAt time.Time `json:"checked_at"`
}

// ID returns the identifier the sidecar names.
func (m *Meta) ID() ID { return ID{Repo: m.Repo, Upstream: m.Upstream, Key: m.Key} }

func (m *Meta) validate() error {
	if m.V != MetaVersion {
		return fmt.Errorf("store: sidecar version %d is not supported (want %d)", m.V, MetaVersion)
	}
	if err := m.ID().Validate(); err != nil {
		return err
	}
	if !kindRE.MatchString(string(m.Kind)) {
		return fmt.Errorf("store: sidecar of %s: malformed kind %q", m.ID(), m.Kind)
	}
	if m.Size < 0 {
		return fmt.Errorf("store: sidecar of %s: negative size", m.ID())
	}
	if !sha256RE.MatchString(m.SHA256) {
		return fmt.Errorf("store: sidecar of %s: sha256 is not 64 lower-case hexadecimal digits", m.ID())
	}
	if m.FetchedAt.IsZero() {
		return fmt.Errorf("store: sidecar of %s: fetched_at is not set", m.ID())
	}
	return nil
}

// Encode validates the sidecar and returns its JSON form. Writing is strict
// where decoding is not: this version only ever writes a kind it knows.
func (m *Meta) Encode() ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	switch m.Kind {
	case KindPage, KindFile, KindMetadata, KindRaw:
	default:
		return nil, fmt.Errorf("store: sidecar of %s: unknown kind %q", m.ID(), m.Kind)
	}
	c := *m
	c.FetchedAt = m.FetchedAt.UTC()
	c.CheckedAt = m.CheckedAt.UTC().Truncate(time.Second)
	b, err := json.MarshalIndent(&c, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// DecodeMeta parses and validates a sidecar. Unknown fields and any
// well-formed kind are accepted, so that a later version can add some.
func DecodeMeta(b []byte) (*Meta, error) {
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("store: sidecar: %w", err)
	}
	if err := m.validate(); err != nil {
		return nil, err
	}
	return &m, nil
}
```

- [ ] **Step 4: Run the tests**

Run: `go test ./internal/store/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store
git commit -m "feat(store): the JSON sidecar, with nanosecond fetched_at"
```

---

### Task 9: The `Store` interface and opening the filesystem backend

`OpenFS` prepares a data directory (spec §4.1): the layout, the format file, the lock that keeps a second process out, an empty `tmp/`, and the case-sensitivity probe (spec §4.3).

**Files:**
- Create: `internal/store/store.go`, `internal/store/fs.go`, `internal/store/lock_unix.go`
- Test: `internal/store/fs_test.go`

**Interfaces:**
- Consumes: `ID`, `Meta` (Tasks 5 and 8).
- Produces:
  - `var ErrNotFound, ErrConflict, ErrLocked error`
  - `const OrphanGrace = time.Hour`
  - `type Object interface{ io.ReadSeekCloser }` — the dynamic type is `*os.File` for the filesystem backend, which is what lets `http.ServeContent` reach `sendfile`
  - `type Orphan struct{ Path, Reason string }`, `const ReasonUnreadable`, `ReasonNoObject`, `ReasonNoSidecar`
  - `type Store interface` with `Open`, `Stat`, `TempFile`, `Commit`, `PutMeta`, `Delete`, `Walk`, `Orphans`, `RemoveOrphan`, `DiskUsage`, `Close` (signatures in the code below; implemented in Tasks 10 and 11)
  - `Discard(tmp *os.File)`
  - `type FSOptions struct{ AllowCaseInsensitive bool }`, `type FS struct`, `OpenFS(dir string, opts FSOptions) (*FS, error)`, `(*FS).Root() string`, `(*FS).Close() error`
  - package-private: `(*FS).objectPath(id ID) string`, `(*FS).metaPath(id ID) string`, `caseInsensitive(dir string) (bool, error)`; the field `mu sync.RWMutex` of `FS`, which orders renames into the trees (read side) against the pruning of empty directories (write side)

- [ ] **Step 1: Write the failing tests**

Create `internal/store/fs_test.go`:

```go
package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// newFS opens a store in a fresh directory. macOS is case-insensitive by
// default, so every test allows it.
func newFS(t *testing.T) *FS {
	t.Helper()
	s, err := OpenFS(t.TempDir(), FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenFSCreatesTheLayout(t *testing.T) {
	s := newFS(t)
	for _, name := range []string{"objects", "meta", "tmp"} {
		fi, err := os.Stat(filepath.Join(s.Root(), name))
		if err != nil || !fi.IsDir() {
			t.Errorf("%s: %v", name, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(s.Root(), "kissmirror.json"))
	if err != nil || string(b) != "{\"format\": 1}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), ".lock")); err != nil {
		t.Error(err)
	}
}

func TestOpenFSRejectsAnotherFormat(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 2}`), 0o644)
	if _, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true}); err == nil {
		t.Fatal("want an error")
	}
	// The failed open must have released the lock.
	os.WriteFile(filepath.Join(dir, "kissmirror.json"), []byte(`{"format": 1}`), 0o644)
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestOpenFSLocksTheDirectory(t *testing.T) {
	dir := t.TempDir()
	first, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true}); !errors.Is(err, ErrLocked) {
		t.Fatalf("second open: %v, want ErrLocked", err)
	}
	first.Close()
	second, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	second.Close()
}

func TestOpenFSEmptiesTmp(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(dir, "tmp", "dl-123")
	os.WriteFile(leftover, []byte("half a download"), 0o644)
	s.Close()
	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := os.Stat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover still there: %v", err)
	}
}

// A directory that holds somebody else's files is not adopted: `--data /`
// used to create objects/ there and empty whatever tmp/ it found.
func TestOpenFSRefusesAForeignDirectory(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "tmp"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "tmp", "somebody-elses-file"), []byte("precious"), 0o644))
	_, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err == nil || !strings.Contains(err.Error(), "not empty and not a KissMirror data directory") {
		t.Fatalf("got %v", err)
	}
	for _, name := range []string{"objects", "meta", formatFile} {
		if _, statErr := os.Stat(filepath.Join(dir, name)); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s was created in a foreign directory: %v", name, statErr)
		}
	}
	if b, readErr := os.ReadFile(filepath.Join(dir, "tmp", "somebody-elses-file")); readErr != nil || string(b) != "precious" {
		t.Fatalf("a foreign file was touched: %q, %v", b, readErr)
	}
}

// A freshly formatted volume holds lost+found and nothing else.
func TestOpenFSAcceptsAFreshVolume(t *testing.T) {
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "lost+found"), 0o700))
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := os.Stat(filepath.Join(dir, formatFile)); err != nil {
		t.Errorf("the format file was not written: %v", err)
	}
}

// An empty format file is a write that never finished: it is rewritten,
// and the directory is still checked as a new one.
func TestOpenFSTreatsAnEmptyFormatFileAsMissing(t *testing.T) {
	dir := t.TempDir()
	must(t, os.WriteFile(filepath.Join(dir, formatFile), nil, 0o644))
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	b, err := os.ReadFile(filepath.Join(dir, formatFile))
	if err != nil || string(b) != "{\"format\": 1}\n" {
		t.Fatalf("format file: %q, %v", b, err)
	}
}

// Only what the store itself leaves in tmp/ is cleaned, and only files.
func TestOpenFSCleansOnlyItsOwnTemporaries(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "tmp")
	gone := []string{"dl-123", "meta-456"}
	kept := []string{"somebody-elses-file", ".hidden"}
	for _, name := range append(append([]string{}, gone...), kept...) {
		must(t, os.WriteFile(filepath.Join(tmp, name), []byte("x"), 0o600))
	}
	must(t, os.Mkdir(filepath.Join(tmp, "dl-directory"), 0o700))
	must(t, os.WriteFile(filepath.Join(tmp, "dl-directory", "inside"), []byte("x"), 0o600))
	s.Close()

	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, name := range gone {
		if _, err := os.Stat(filepath.Join(tmp, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived: %v", name, err)
		}
	}
	for _, name := range append(kept, "dl-directory/inside") {
		if _, err := os.Stat(filepath.Join(tmp, filepath.FromSlash(name))); err != nil {
			t.Errorf("%s was removed: %v", name, err)
		}
	}
}

// A symlinked tmp/ would let a crafted data directory point the cleaning at
// somebody else's files.
func TestOpenFSRefusesASymlinkedTmp(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	target := t.TempDir()
	precious := filepath.Join(target, "dl-precious")
	must(t, os.WriteFile(precious, []byte("x"), 0o600))
	must(t, os.Remove(filepath.Join(dir, "tmp")))
	must(t, os.Symlink(target, filepath.Join(dir, "tmp")))

	if _, err := OpenFS(dir, FSOptions{AllowCaseInsensitive: true}); err == nil {
		t.Fatal("want an error")
	}
	if _, err := os.Stat(precious); err != nil {
		t.Fatalf("the target of the symlink was emptied: %v", err)
	}
	// The failed open released the lock.
	must(t, os.Remove(filepath.Join(dir, "tmp")))
	s, err = OpenFS(dir, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

// The root is created without access for anybody else; an existing
// directory keeps the mode its owner chose.
func TestOpenFSCreatesTheRootPrivately(t *testing.T) {
	parent := t.TempDir()
	fresh := filepath.Join(parent, "data")
	s, err := OpenFS(fresh, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	fi, err := os.Stat(fresh)
	if err != nil || fi.Mode().Perm()&0o007 != 0 {
		t.Fatalf("mode %v, %v", fi.Mode().Perm(), err)
	}
	existing := filepath.Join(parent, "existing")
	must(t, os.Mkdir(existing, 0o755))
	s, err = OpenFS(existing, FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	fi, err = os.Stat(existing)
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("an existing directory was chmodded: %v, %v", fi.Mode().Perm(), err)
	}
}

func TestCaseProbe(t *testing.T) {
	dir := t.TempDir()
	insensitive, err := caseInsensitive(dir)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenFS(dir, FSOptions{})
	if err == nil {
		s.Close()
	}
	if insensitive == (err == nil) {
		t.Fatalf("case-insensitive %v, but OpenFS without the option returned %v", insensitive, err)
	}
}

func TestPaths(t *testing.T) {
	s := newFS(t)
	id := ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.32.3.tar.gz"}
	wantObject := filepath.Join(s.Root(), "objects", "pypi", "pypi.org", "files", "requests", "requests-2.32.3.tar.gz")
	wantMeta := filepath.Join(s.Root(), "meta", "pypi", "pypi.org", "files", "requests", "requests-2.32.3.tar.gz.json")
	if got := s.objectPath(id); got != wantObject {
		t.Errorf("objectPath = %q", got)
	}
	if got := s.metaPath(id); got != wantMeta {
		t.Errorf("metaPath = %q", got)
	}
}

func TestDiscard(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	Discard(f)
	if _, err := os.Stat(f.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("still there: %v", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to build with `undefined: OpenFS`.

- [ ] **Step 3: Write the implementation**

Create `internal/store/store.go`:

```go
package store

import (
	"context"
	"errors"
	"io"
	"os"
	"time"
)

var (
	// ErrNotFound means the object is not cached: absent, incomplete, not
	// described by its sidecar, or not carrying its sidecar's stamp.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict means the object cannot be stored because its path is
	// both a file and a directory (spec §4.3). The caller serves it
	// without caching.
	ErrConflict = errors.New("store: the path is both a file and a directory")
	// ErrLocked means another process owns the data directory.
	ErrLocked = errors.New("store: the data directory is in use by another process")
)

// OrphanGrace is how old an orphan must be before reconcile removes it
// (spec §9.3): a younger one can be a commit in progress.
const OrphanGrace = time.Hour

// Object is the bytes of a cached object. For the filesystem backend its
// dynamic type is *os.File, which lets http.ServeContent use sendfile; do
// not wrap it.
type Object interface {
	io.ReadSeekCloser
}

// Orphan is a file of the store that does not belong to a complete,
// described object. Path is opaque to callers: it is the backend's own name
// for the file, and only RemoveOrphan of the same store understands it.
type Orphan struct {
	Path   string
	Reason string
}

// Usage is what the storage of the data directory has left. Inodes matter
// as much as bytes: a cache of many small files can run out of them while
// the free space still looks healthy. A filesystem that has no fixed inode
// count reports zero for both inode fields.
type Usage struct {
	FreeBytes, TotalBytes   uint64
	FreeInodes, TotalInodes uint64
}

// Reasons of an Orphan.
const (
	ReasonUnreadable = "unreadable sidecar"
	ReasonNoObject   = "sidecar without a described object"
	ReasonNoSidecar  = "object without a sidecar"
)

// Store is where cached objects live. Downloads in progress always live on
// local disk, whatever the backend: TempFile returns a local file, and
// Commit takes ownership of it.
//
// The store orders its renames into the trees against the pruning of empty
// directories, and nothing else: two operations on the same ID are the
// caller's business, and the caller serializes them.
type Store interface {
	// Open returns the object and its sidecar, or ErrNotFound.
	Open(ctx context.Context, id ID) (Object, *Meta, error)
	// Stat returns the sidecar of a cached object, or ErrNotFound.
	Stat(ctx context.Context, id ID) (*Meta, error)
	// TempFile creates a local file for a download in progress. The caller
	// then calls Commit or Discard.
	TempFile() (*os.File, error)
	// Commit stores the finished temporary file under id and describes it
	// with m. It closes tmp, and removes it on failure. It fills the
	// identifier fields of m and may adjust m.FetchedAt to what the backend
	// kept. It returns ErrConflict for a path that cannot be stored.
	Commit(ctx context.Context, id ID, tmp *os.File, m *Meta) error
	// PutMeta rewrites the sidecar of a cached object, to bump CheckedAt.
	// The caller must not change FetchedAt.
	PutMeta(ctx context.Context, id ID, m *Meta) error
	// Delete removes an object and its sidecar. A missing object is not an
	// error.
	Delete(ctx context.Context, id ID) error
	// Walk calls fn for every complete, described object.
	Walk(ctx context.Context, fn func(*Meta) error) error
	// Orphans calls fn for every orphan older than olderThan.
	Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) error
	// RemoveOrphan removes what Orphans reported, by the Path of that same
	// store.
	RemoveOrphan(ctx context.Context, o Orphan) error
	// DiskUsage returns what the underlying storage has left.
	DiskUsage(ctx context.Context) (Usage, error)
	Close() error
}

// Discard closes and removes a temporary file that will not be committed.
func Discard(tmp *os.File) {
	tmp.Close()
	os.Remove(tmp.Name())
}
```

Create `internal/store/lock_unix.go`:

```go
//go:build linux || darwin

package store

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// lockFile takes an exclusive, non-blocking flock on path. The lock lives
// as long as the returned file is open.
func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrLocked, path)
		}
		return nil, fmt.Errorf("store: lock %s: %w", path, err)
	}
	return f, nil
}
```

Create `internal/store/fs.go`:

```go
package store

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// FormatVersion is the version of the data directory layout.
	FormatVersion = 1
	formatFile    = "kissmirror.json"
	lockName      = ".lock"
)

// FSOptions tunes OpenFS.
type FSOptions struct {
	// AllowCaseInsensitive accepts a case-insensitive filesystem. It is
	// for development on macOS only.
	AllowCaseInsensitive bool
}

// FS is the filesystem backend (spec §4): objects/<repo>/<upstream>/<key>,
// meta/<repo>/<upstream>/<key>.json and tmp/ under one data directory.
type FS struct {
	root, objects, meta, tmp string
	lock                     *os.File
	// mu orders the renames into the trees (read side) against the pruning
	// of empty directories (write side), so that a directory cannot vanish
	// between its creation and the rename that fills it. One process owns
	// the data directory, so a lock inside the process is enough.
	mu sync.RWMutex
}

// OpenFS prepares the data directory and takes its lock. Nothing but the
// root itself is created before the format check has said that this
// directory is ours: `--data /` must not turn the root of the filesystem
// into a cache.
func OpenFS(dir string, opts FSOptions) (*FS, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	s := &FS{
		root:    root,
		objects: filepath.Join(root, "objects"),
		meta:    filepath.Join(root, "meta"),
		tmp:     filepath.Join(root, "tmp"),
	}
	// 0750 applies to a directory this call creates; an existing one keeps
	// the mode its owner chose, so MkdirAll and never a chmod.
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	// The lock comes before anything that writes, so that a second process
	// never empties the tmp/ of the first.
	if s.lock, err = lockFile(filepath.Join(root, lockName)); err != nil {
		return nil, err
	}
	if err := s.prepare(opts); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *FS) prepare(opts FSOptions) error {
	if err := s.checkFormat(); err != nil {
		return err
	}
	// The three trees keep the 0755 of every directory inside the store;
	// the root above them is what keeps other users out.
	for _, d := range []string{s.objects, s.meta, s.tmp} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("store: %w", err)
		}
	}
	if err := s.cleanTmp(); err != nil {
		return err
	}
	insensitive, err := caseInsensitive(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if insensitive && !opts.AllowCaseInsensitive {
		return errors.New("store: the data directory is on a case-insensitive filesystem; use a case-sensitive one (--allow-case-insensitive-fs is for development only)")
	}
	return nil
}

// cleanTmp removes the temporary files of an interrupted run: regular files
// named as TempFile and writeSidecar name theirs, and nothing else. A
// symlinked tmp/ is refused rather than followed, and RemoveAll is never
// used: whatever else lives here belongs to somebody.
func (s *FS) cleanTmp() error {
	fi, err := os.Lstat(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("store: %s is not a directory", s.tmp)
	}
	entries, err := os.ReadDir(s.tmp)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "dl-") && !strings.HasPrefix(name, "meta-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if absent(err) {
				continue
			}
			return fmt.Errorf("store: %w", err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(s.tmp, name)); err != nil && !absent(err) {
			return fmt.Errorf("store: %w", err)
		}
	}
	return nil
}

// checkFormat checks the format file of an existing data directory, and
// writes one for a new directory. A directory without a format file is
// adopted only when it holds nothing but the lock and the lost+found of a
// freshly formatted volume: anything else is somebody's data.
func (s *FS) checkFormat() error {
	path := filepath.Join(s.root, formatFile)
	b, err := os.ReadFile(path)
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("store: %w", err)
	// An empty file is a write that never finished; it is not a format.
	case err != nil || len(bytes.TrimSpace(b)) == 0:
		if err := s.checkEmpty(); err != nil {
			return err
		}
		return s.writeFormat(path)
	}
	var doc struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("store: %s: %w", path, err)
	}
	if doc.Format != FormatVersion {
		return fmt.Errorf("store: %s: data directory format %d is not supported by this version (want %d)", path, doc.Format, FormatVersion)
	}
	return nil
}

// checkEmpty reports whether the root can be adopted as a new data
// directory: the lock this process just took, the lost+found of a fresh
// volume and the empty format file are all it may hold.
func (s *FS) checkEmpty() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	for _, e := range entries {
		switch e.Name() {
		case lockName, "lost+found", formatFile:
		default:
			return fmt.Errorf("store: %s is not empty and not a KissMirror data directory (it holds %q)", s.root, e.Name())
		}
	}
	return nil
}

// writeFormat writes the format file through a temporary file in the root
// and a rename, so that a reader never sees half of it.
func (s *FS) writeFormat(path string) error {
	tmp, err := os.CreateTemp(s.root, "format-*")
	if err != nil {
		return fmt.Errorf("store: %w", err)
	}
	_, err = fmt.Fprintf(tmp, "{\"format\": %d}\n", FormatVersion)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("store: %w", err)
	}
	return nil
}

// caseInsensitive reports whether dir is on a case-insensitive filesystem.
func caseInsensitive(dir string) (bool, error) {
	probe := filepath.Join(dir, ".CaseProbe")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		return false, err
	}
	defer os.Remove(probe)
	_, err := os.Lstat(filepath.Join(dir, ".caseprobe"))
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	}
	return false, err
}

// Root returns the absolute data directory.
func (s *FS) Root() string { return s.root }

// Close releases the lock.
func (s *FS) Close() error {
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close()
	s.lock = nil
	return err
}

func (s *FS) objectPath(id ID) string {
	return filepath.Join(s.objects, id.Repo, id.Upstream, filepath.FromSlash(id.Key))
}

func (s *FS) metaPath(id ID) string {
	return filepath.Join(s.meta, id.Repo, id.Upstream, filepath.FromSlash(id.Key)) + ".json"
}
```

- [ ] **Step 4: Run the tests**

Run: `go test ./internal/store/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store
git commit -m "feat(store): the Store interface; open a data directory with its lock, format file and case probe"
```

---

### Task 10: Commit, open, stat, rewrite a sidecar, delete

The commit protocol of spec §4.5, including the **stamp check**: the object carries its sidecar's `fetched_at` as its modification time, and an object whose stamp differs is not cached. `Commit` sets the modification time and then reads it back into the sidecar, so that the two are equal by construction whatever the timestamp precision of the filesystem.

Two rules keep the trees sound under concurrency and failure. **Renames against pruning:** `Delete` prunes the directories it empties, and a directory must not vanish between its creation and the rename that fills it, so every directory creation and rename into a tree holds the read side of `FS.mu` and `prune` holds the write side. **A failed commit leaves no directory behind:** an empty directory turns a path into a directory, and a valid key of that name would then be refused as a conflict; the sidecar is therefore validated before anything is created, and the failure path prunes. `prune` uses `rmdir`, never `os.Remove`, because after a refused conflict the "directory" it is given can be somebody's object.

**Files:**
- Create: `internal/store/fs_ops.go`
- Test: `internal/store/fs_ops_test.go`

**Interfaces:**
- Consumes: `FS`, `objectPath`, `metaPath`, `ErrNotFound`, `ErrConflict` (Task 9); `Meta`, `DecodeMeta` (Task 8).
- Produces: `(*FS).TempFile() (*os.File, error)`, `(*FS).Commit(ctx, id, tmp, m) error`, `(*FS).Open(ctx, id) (Object, *Meta, error)`, `(*FS).Stat(ctx, id) (*Meta, error)`, `(*FS).PutMeta(ctx, id, m) error`, `(*FS).Delete(ctx, id) error`; package-private `absent(err error) bool`, `described(fi os.FileInfo, m *Meta) bool`, `failed(op string, id ID, err error) error`, `makeRoom(path string) error`, `(*FS).room(path string) error`, `(*FS).renameInto(from, to string) error`, `(*FS).writeSidecar(id ID, sidecar []byte) error`, `(*FS).checkObject(id ID, m *Meta) error`, `(*FS).prune(dir, root string)`; the test helpers `put`, `read`, `metaFor`, `ctx`, `wheel`.

- [ ] **Step 1: Write the failing tests**

Create `internal/store/fs_ops_test.go`:

```go
package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

var ctx = context.Background()

func metaFor(body string, kind Kind) *Meta {
	sum := sha256.Sum256([]byte(body))
	return &Meta{
		Kind: kind, Name: "pkg", URL: "https://up.example/x",
		Size: int64(len(body)), SHA256: hex.EncodeToString(sum[:]),
		ContentType: "application/octet-stream",
		FetchedAt:   time.Now(), CheckedAt: time.Now(),
	}
}

// put commits body under id and returns the sidecar as committed.
func put(t *testing.T, s *FS, id ID, body string) *Meta {
	t.Helper()
	tmp, err := s.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tmp.WriteString(body); err != nil {
		t.Fatal(err)
	}
	m := metaFor(body, KindFile)
	if err := s.Commit(ctx, id, tmp, m); err != nil {
		t.Fatal(err)
	}
	return m
}

func read(t *testing.T, s *FS, id ID) (string, *Meta) {
	t.Helper()
	obj, m, err := s.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	b, err := io.ReadAll(obj)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), m
}

var wheel = ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0-py3-none-any.whl"}

func TestCommitThenOpen(t *testing.T) {
	s := newFS(t)
	committed := put(t, s, wheel, "wheel bytes")
	body, m := read(t, s, wheel)
	if body != "wheel bytes" {
		t.Fatalf("body %q", body)
	}
	if m.V != MetaVersion || m.ID() != wheel || m.Size != 11 || m.Kind != KindFile {
		t.Errorf("sidecar: %+v", m)
	}
	// The stamp: the object's modification time is the sidecar's fetched_at.
	fi, err := os.Stat(s.objectPath(wheel))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(m.FetchedAt) || !m.FetchedAt.Equal(committed.FetchedAt) {
		t.Errorf("stamp: file %v, sidecar %v, committed %v", fi.ModTime(), m.FetchedAt, committed.FetchedAt)
	}
	if time.Since(m.FetchedAt) > time.Minute {
		t.Errorf("fetched_at drifted: %v", m.FetchedAt)
	}
	entries, _ := os.ReadDir(filepath.Join(s.Root(), "tmp"))
	if len(entries) != 0 {
		t.Errorf("tmp is not empty: %v", entries)
	}
	obj, _, err := s.Open(ctx, wheel)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	if _, ok := obj.(*os.File); !ok {
		t.Errorf("Open must return an *os.File for sendfile, got %T", obj)
	}
}

func TestStat(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "abc")
	m, err := s.Stat(ctx, wheel)
	if err != nil || m.Size != 3 {
		t.Fatalf("%+v, %v", m, err)
	}
}

func TestNotFound(t *testing.T) {
	s := newFS(t)
	damage := map[string]func(){
		"never stored":    func() {},
		"sidecar removed": func() { os.Remove(s.metaPath(wheel)) },
		"object removed":  func() { os.Remove(s.objectPath(wheel)) },
		"size differs": func() {
			// Truncating also changes the modification time: the stamp is
			// put back, so that the size check alone refuses the object.
			m, _ := s.Stat(ctx, wheel)
			os.Truncate(s.objectPath(wheel), 2)
			os.Chtimes(s.objectPath(wheel), m.FetchedAt, m.FetchedAt)
		},
		"stamp differs": func() {
			other := time.Now().Add(-time.Hour)
			os.Chtimes(s.objectPath(wheel), other, other)
		},
		"sidecar unreadable": func() { os.WriteFile(s.metaPath(wheel), []byte("{"), 0o644) },
		"sidecar of another object": func() {
			b, _ := os.ReadFile(s.metaPath(ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/other"}))
			os.WriteFile(s.metaPath(wheel), b, 0o644)
		},
	}
	for name, do := range damage {
		t.Run(name, func(t *testing.T) {
			if name != "never stored" {
				put(t, s, wheel, "abc")
				put(t, s, ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/other"}, "abc")
			} else {
				s.Delete(ctx, wheel)
			}
			do()
			if _, _, err := s.Open(ctx, wheel); !errors.Is(err, ErrNotFound) {
				t.Errorf("Open: %v, want ErrNotFound", err)
			}
			if _, err := s.Stat(ctx, wheel); !errors.Is(err, ErrNotFound) {
				t.Errorf("Stat: %v, want ErrNotFound", err)
			}
		})
	}
}

func TestInvalidID(t *testing.T) {
	s := newFS(t)
	bad := ID{Repo: "pypi", Upstream: "pypi.org", Key: "../../etc/passwd"}
	if _, _, err := s.Open(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Open: %v", err)
	}
	if err := s.Delete(ctx, bad); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Delete: %v", err)
	}
	tmp, _ := s.TempFile()
	if err := s.Commit(ctx, bad, tmp, metaFor("", KindRaw)); !errors.Is(err, ErrInvalidKey) {
		t.Errorf("Commit: %v", err)
	}
	if _, err := os.Stat(tmp.Name()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed Commit must remove the temporary file: %v", err)
	}
}

func TestCommitReplaces(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "first")
	put(t, s, wheel, "second version")
	if body, m := read(t, s, wheel); body != "second version" || m.Size != 14 {
		t.Fatalf("body %q, size %d", body, m.Size)
	}
}

func TestCommitRejectsAWrongSize(t *testing.T) {
	s := newFS(t)
	tmp, _ := s.TempFile()
	tmp.WriteString("abc")
	m := metaFor("abc", KindFile)
	m.Size = 99
	if err := s.Commit(ctx, wheel, tmp, m); err == nil {
		t.Fatal("want an error")
	}
	if _, err := s.Stat(ctx, wheel); !errors.Is(err, ErrNotFound) {
		t.Errorf("nothing must be committed: %v", err)
	}
}

func TestCommitConflicts(t *testing.T) {
	s := newFS(t)
	raw := func(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }
	put(t, s, raw("a"), "file a")
	put(t, s, raw("x/y"), "file x/y")
	for _, key := range []string{"a/b", "x"} {
		tmp, _ := s.TempFile()
		tmp.WriteString("z")
		err := s.Commit(ctx, raw(key), tmp, metaFor("z", KindRaw))
		if !errors.Is(err, ErrConflict) {
			t.Errorf("Commit(%q): %v, want ErrConflict", key, err)
		}
		if _, err := s.Stat(ctx, raw(key)); !errors.Is(err, ErrNotFound) {
			t.Errorf("Stat(%q) after a conflict: %v", key, err)
		}
	}
	// The objects that were there are untouched.
	if body, _ := read(t, s, raw("a")); body != "file a" {
		t.Errorf("a: %q", body)
	}
	if body, _ := read(t, s, raw("x/y")); body != "file x/y" {
		t.Errorf("x/y: %q", body)
	}
	// The same conflict in the meta tree: the sidecar of "k" is the file
	// k.json, and "k.json/z" needs a directory of that name.
	put(t, s, raw("k"), "k")
	tmp, _ := s.TempFile()
	tmp.WriteString("z")
	if err := s.Commit(ctx, raw("k.json/z"), tmp, metaFor("z", KindRaw)); !errors.Is(err, ErrConflict) {
		t.Errorf("meta-tree conflict: %v", err)
	}
}

func TestPutMeta(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "abc")
	m, _ := s.Stat(ctx, wheel)
	later := m.CheckedAt.Add(2 * time.Hour)
	m.CheckedAt = later
	if err := s.PutMeta(ctx, wheel, m); err != nil {
		t.Fatal(err)
	}
	body, got := read(t, s, wheel)
	if body != "abc" || !got.CheckedAt.Equal(later.Truncate(time.Second)) {
		t.Fatalf("body %q, checked_at %v", body, got.CheckedAt)
	}
	absentID := ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/absent"}
	if err := s.PutMeta(ctx, absentID, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("PutMeta of an absent object: %v", err)
	}
	// A sidecar that no longer describes the object is refused.
	m.FetchedAt = m.FetchedAt.Add(time.Second)
	if err := s.PutMeta(ctx, wheel, m); !errors.Is(err, ErrNotFound) {
		t.Errorf("PutMeta with another stamp: %v", err)
	}
}

func TestDelete(t *testing.T) {
	s := newFS(t)
	put(t, s, wheel, "abc")
	if err := s.Delete(ctx, wheel); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Stat(ctx, wheel); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
	for _, dir := range []string{"objects", "meta"} {
		if _, err := os.Stat(filepath.Join(s.Root(), dir, "pypi")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s/pypi must be pruned: %v", dir, err)
		}
		if _, err := os.Stat(filepath.Join(s.Root(), dir)); err != nil {
			t.Errorf("%s itself must stay: %v", dir, err)
		}
	}
	if err := s.Delete(ctx, wheel); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
	// Deleting a key that is a directory of other objects leaves them alone.
	put(t, s, ID{Repo: "tools", Upstream: "up", Key: "d/file"}, "abc")
	if err := s.Delete(ctx, ID{Repo: "tools", Upstream: "up", Key: "d"}); err != nil {
		t.Errorf("deleting a directory key: %v", err)
	}
	if _, err := s.Stat(ctx, ID{Repo: "tools", Upstream: "up", Key: "d/file"}); err != nil {
		t.Errorf("d/file must survive: %v", err)
	}
}

func TestFailedCommitLeavesNoDirectory(t *testing.T) {
	s := newFS(t)
	raw := func(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }

	// An invalid sidecar is refused before anything is created on disk.
	tmp, _ := s.TempFile()
	tmp.WriteString("z")
	bad := metaFor("z", KindRaw)
	bad.SHA256 = "abc"
	if err := s.Commit(ctx, raw("deep/nest/obj"), tmp, bad); err == nil {
		t.Fatal("want an error")
	}
	for _, tree := range []string{"objects", "meta"} {
		if _, err := os.Stat(filepath.Join(s.Root(), tree, "tools")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s/tools was left behind: %v", tree, err)
		}
	}

	// A refused conflict must not turn a valid sibling key into a conflict:
	// "k.json/z" is refused because the sidecar of "k" is the file k.json,
	// and the directory objects/…/k.json must not survive the refusal.
	put(t, s, raw("k"), "k")
	tmp, _ = s.TempFile()
	tmp.WriteString("z")
	if err := s.Commit(ctx, raw("k.json/z"), tmp, metaFor("z", KindRaw)); !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want ErrConflict", err)
	}
	put(t, s, raw("k.json"), "valid")
	if body, _ := read(t, s, raw("k.json")); body != "valid" {
		t.Errorf("k.json: %q", body)
	}
	if body, _ := read(t, s, raw("k")); body != "k" {
		t.Errorf("k: %q", body)
	}
}

func TestConflictErrorHasOnePrefix(t *testing.T) {
	s := newFS(t)
	put(t, s, ID{Repo: "tools", Upstream: "up", Key: "a"}, "file a")
	tmp, _ := s.TempFile()
	tmp.WriteString("z")
	err := s.Commit(ctx, ID{Repo: "tools", Upstream: "up", Key: "a/b"}, tmp, metaFor("z", KindRaw))
	want := "store: the path is both a file and a directory: tools/up/a/b"
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %q", err, want)
	}
}

// TestCommitWhileASiblingIsDeleted commits and deletes two keys of the same
// directory from two goroutines. Every time both are gone the directory is
// pruned, which used to race with the other goroutine's renames.
func TestCommitWhileASiblingIsDeleted(t *testing.T) {
	s := newFS(t)
	const rounds = 200
	churn := func(id ID) error {
		for i := 0; i < rounds; i++ {
			tmp, err := s.TempFile()
			if err != nil {
				return err
			}
			if _, err := tmp.WriteString("abc"); err != nil {
				return err
			}
			if err := s.Commit(ctx, id, tmp, metaFor("abc", KindRaw)); err != nil {
				return err
			}
			if err := s.Delete(ctx, id); err != nil {
				return err
			}
		}
		return nil
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, key := range []string{"dir/sub/victim", "dir/sub/other"} {
		wg.Add(1)
		go func(id ID) {
			defer wg.Done()
			errs <- churn(id)
		}(ID{Repo: "tools", Upstream: "up", Key: key})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to build with `s.TempFile undefined`, `s.Commit undefined` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/store/fs_ops.go`:

```go
package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// absent reports whether err means "there is nothing at this path": the
// path does not exist, a parent is a file, or the path is a directory.
func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR)
}

// described reports whether the file is the one the sidecar describes: a
// regular file of the right size that carries the sidecar's stamp.
func described(fi os.FileInfo, m *Meta) bool {
	return fi.Mode().IsRegular() && fi.Size() == m.Size && fi.ModTime().Equal(m.FetchedAt)
}

// failed wraps an error of an operation on id. A conflict keeps the bare
// sentinel in front, so that the package prefix appears once.
func failed(op string, id ID, err error) error {
	if errors.Is(err, ErrConflict) {
		return fmt.Errorf("%w: %s", ErrConflict, id)
	}
	return fmt.Errorf("store: %s %s: %w", op, id, err)
}

// TempFile creates a file in tmp/ for a download in progress. It has mode
// 0600 and keeps it once committed, like the sidecars: a cache can hold
// private packages, so only the service's user reads the data directory.
// The data root is created 0750 for the same reason, and OpenFS cleans tmp/
// by this "dl-" prefix, so a temporary file must keep the name it is given.
func (s *FS) TempFile() (*os.File, error) {
	f, err := os.CreateTemp(s.tmp, "dl-*")
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	return f, nil
}

// Commit implements the protocol of spec §4.5: fsync the bytes, write the
// sidecar, rename the object into place. The rename is the commit point.
func (s *FS) Commit(ctx context.Context, id ID, tmp *os.File, m *Meta) (err error) {
	name := tmp.Name()
	defer func() {
		tmp.Close()
		if err != nil {
			os.Remove(name)
		}
	}()
	if err = id.Validate(); err != nil {
		return err
	}
	if m.FetchedAt.IsZero() {
		return fmt.Errorf("store: commit %s: fetched_at is not set", id)
	}
	// The stamp: the object carries fetched_at as its modification time.
	// It is set before the fsync, which then makes it durable, and it is
	// read back, so that the sidecar records exactly what this filesystem
	// kept, whatever its timestamp precision.
	if err = os.Chtimes(name, m.FetchedAt, m.FetchedAt); err != nil {
		return failed("commit", id, err)
	}
	if err = tmp.Sync(); err != nil {
		return failed("commit", id, err)
	}
	fi, err := tmp.Stat()
	if err != nil {
		return failed("commit", id, err)
	}
	if fi.Size() != m.Size {
		return fmt.Errorf("store: commit %s: the file has %d bytes, the sidecar says %d", id, fi.Size(), m.Size)
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	m.FetchedAt = fi.ModTime().UTC()
	// The sidecar is validated before anything is created on disk.
	sidecar, err := m.Encode()
	if err != nil {
		return err
	}

	object, meta := s.objectPath(id), s.metaPath(id)
	// A failed commit leaves no directory behind. An empty directory is not
	// harmless: it turns a path into a directory, and a valid key of that
	// name would then be refused as a conflict (spec §4.3).
	defer func() {
		if err != nil {
			s.prune(filepath.Dir(object), s.objects)
			s.prune(filepath.Dir(meta), s.meta)
		}
	}()
	// A conflict in the objects tree is refused before the sidecar is written.
	if err = s.room(object); err != nil {
		return failed("commit", id, err)
	}
	if err = s.writeSidecar(id, sidecar); err != nil {
		return err
	}
	if err = s.renameInto(name, object); err != nil {
		os.Remove(meta)
		return failed("commit", id, err)
	}
	return nil
}

// makeRoom creates the parent directory of path and checks that path itself
// is not a directory. A path that is both a file and a directory gives
// ErrConflict. The caller holds the read side of s.mu: creating directories
// while prune removes their parents fails in ways that depend on the system.
func makeRoom(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, fs.ErrExist) {
			return ErrConflict
		}
		return err
	}
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return ErrConflict
	}
	return nil
}

// room is makeRoom under the read side of s.mu.
func (s *FS) room(path string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return makeRoom(path)
}

// renameInto moves a finished temporary file to its place in a tree. It
// holds the read side of s.mu from the creation of the directory to the
// rename, so that prune, the write side, cannot remove the directory in
// between. Once the rename is done the directory is not empty, and prune
// leaves it alone.
func (s *FS) renameInto(from, to string) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := makeRoom(to); err != nil {
		return err
	}
	return os.Rename(from, to)
}

// writeSidecar writes an encoded sidecar: temporary file, fsync, rename.
func (s *FS) writeSidecar(id ID, sidecar []byte) error {
	tmp, err := os.CreateTemp(s.tmp, "meta-*")
	if err != nil {
		return failed("sidecar of", id, err)
	}
	_, err = tmp.Write(sidecar)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = s.renameInto(tmp.Name(), s.metaPath(id))
	}
	if err != nil {
		os.Remove(tmp.Name())
		return failed("sidecar of", id, err)
	}
	return nil
}

// readMeta returns the sidecar of id, or ErrNotFound when it is missing,
// unreadable or names another object.
func (s *FS) readMeta(id ID) (*Meta, error) {
	b, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		if absent(err) {
			return nil, ErrNotFound
		}
		return nil, failed("sidecar of", id, err)
	}
	m, err := DecodeMeta(b)
	if err != nil || m.ID() != id {
		return nil, ErrNotFound
	}
	return m, nil
}

// Open returns the object and its sidecar. The checks are made on the open
// file, so that they hold for the bytes that are served.
func (s *FS) Open(ctx context.Context, id ID) (Object, *Meta, error) {
	if err := id.Validate(); err != nil {
		return nil, nil, err
	}
	m, err := s.readMeta(id)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(s.objectPath(id))
	if err != nil {
		if absent(err) {
			return nil, nil, ErrNotFound
		}
		return nil, nil, failed("open", id, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, failed("open", id, err)
	}
	if !described(fi, m) {
		f.Close()
		return nil, nil, ErrNotFound
	}
	return f, m, nil
}

// Stat returns the sidecar of a cached object.
func (s *FS) Stat(ctx context.Context, id ID) (*Meta, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	m, err := s.readMeta(id)
	if err != nil {
		return nil, err
	}
	if err := s.checkObject(id, m); err != nil {
		return nil, err
	}
	return m, nil
}

// checkObject returns ErrNotFound unless the object of id is described by m.
func (s *FS) checkObject(id ID, m *Meta) error {
	fi, err := os.Stat(s.objectPath(id))
	if err != nil {
		if absent(err) {
			return ErrNotFound
		}
		return failed("stat", id, err)
	}
	if !described(fi, m) {
		return ErrNotFound
	}
	return nil
}

// PutMeta rewrites the sidecar of a cached object.
func (s *FS) PutMeta(ctx context.Context, id ID, m *Meta) error {
	if err := id.Validate(); err != nil {
		return err
	}
	m.V, m.Repo, m.Upstream, m.Key = MetaVersion, id.Repo, id.Upstream, id.Key
	sidecar, err := m.Encode()
	if err != nil {
		return err
	}
	if err := s.checkObject(id, m); err != nil {
		return err
	}
	return s.writeSidecar(id, sidecar)
}

// Delete removes the object, then its sidecar, then the directories that
// became empty.
func (s *FS) Delete(ctx context.Context, id ID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	for _, p := range []struct{ path, root string }{
		{s.objectPath(id), s.objects},
		{s.metaPath(id), s.meta},
	} {
		if fi, err := os.Lstat(p.path); err != nil || fi.IsDir() {
			if err != nil && !absent(err) {
				return failed("delete", id, err)
			}
			continue
		}
		if err := os.Remove(p.path); err != nil && !absent(err) {
			return failed("delete", id, err)
		}
		s.prune(filepath.Dir(p.path), p.root)
	}
	return nil
}

// prune removes dir and its parents while they are empty, up to root. It
// holds the write side of s.mu: see renameInto.
func (s *FS) prune(dir, root string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		// Rmdir, not os.Remove: dir can be a regular file when a commit was
		// refused as a conflict, and that file is somebody's object.
		if syscall.Rmdir(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
```

- [ ] **Step 4: Run the tests**

Run: `go test -race ./internal/store/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store
git commit -m "feat(store): commit protocol with the stamp check, open, stat, sidecar rewrite, delete"
```

---

### Task 11: Walk, orphans and disk usage

`Walk` feeds the index rebuild. `Orphans` and `RemoveOrphan` serve the reconcile worker of Plan D; orphans younger than the grace period are left alone (spec §9.3). `DiskUsage` serves the disk watch.

What `Orphans` reports gets deleted, so it reports only what is **positively** garbage. Examining a sidecar has four outcomes, never two: a healthy pair; a positive orphan (the bytes do not parse, name another path, or describe no object); an entry to leave alone (it vanished during the walk, or a **later version of the format** wrote it); or an error (it could not be read or its object could not be examined). An error is never a reason: `Orphans` leaves such entries alone, finishes the walk, and returns an error that counts them. `Walk` is a best-effort enumeration for the index and skips them.

**Files:**
- Create: `internal/store/fs_walk.go`, `internal/store/disk_unix.go`
- Test: `internal/store/fs_walk_test.go`

**Interfaces:**
- Consumes: everything of Tasks 9 and 10.
- Produces: `(*FS).Walk(ctx, fn func(*Meta) error) error`, `(*FS).Orphans(ctx, olderThan time.Duration, fn func(Orphan) error) error`, `(*FS).RemoveOrphan(ctx, o Orphan) error`, `(*FS).DiskUsage(ctx) (Usage, error)` with `Usage{FreeBytes, TotalBytes, FreeInodes, TotalInodes uint64}`; the assertion `var _ Store = (*FS)(nil)` in `fs_walk.go`; package-private `(*FS).sidecarAt(path string) (m *Meta, reason string, err error)` and `newerSidecar(b []byte) bool`.

- [ ] **Step 1: Write the failing tests**

Create `internal/store/fs_walk_test.go`:

```go
package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func rawID(key string) ID { return ID{Repo: "tools", Upstream: "up", Key: key} }

// must fails the test when a step of its setup fails.
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// age sets the modification time of a file two hours back, past OrphanGrace.
func age(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-2 * time.Hour)
	must(t, os.Chtimes(path, old, old))
}

func walkKeys(t *testing.T, s *FS) []string {
	t.Helper()
	var keys []string
	err := s.Walk(ctx, func(m *Meta) error {
		keys = append(keys, m.ID().String())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	return keys
}

func TestWalk(t *testing.T) {
	s := newFS(t)
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Fatalf("empty store: %v", keys)
	}
	put(t, s, wheel, "abc")
	put(t, s, rawID("a/b.tar.gz"), "abc")
	put(t, s, rawID("gone"), "abc")
	put(t, s, rawID("restamped"), "abc")
	must(t, os.Remove(s.objectPath(rawID("gone"))))
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(s.objectPath(rawID("restamped")), old, old))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "README"), []byte("stray"), 0o644))

	want := []string{wheel.String(), "tools/up/a/b.tar.gz"}
	sort.Strings(want)
	got := walkKeys(t, s)
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("walk: %v, want %v", got, want)
	}
}

func TestWalkStops(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("a"), "abc")
	put(t, s, rawID("b"), "abc")
	stop := errors.New("stop")
	if err := s.Walk(ctx, func(*Meta) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("got %v", err)
	}
}

func orphans(t *testing.T, s *FS, olderThan time.Duration) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := s.Orphans(ctx, olderThan, func(o Orphan) error {
		rel, _ := filepath.Rel(s.Root(), o.Path)
		found[filepath.ToSlash(rel)] = o.Reason
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestOrphans(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("healthy"), "abc")
	put(t, s, rawID("no-object"), "abc")
	put(t, s, rawID("no-sidecar"), "abc")
	must(t, os.Remove(s.objectPath(rawID("no-object"))))
	must(t, os.Remove(s.metaPath(rawID("no-sidecar"))))
	must(t, os.WriteFile(filepath.Join(s.Root(), "meta", "tools", "up", "junk.json"), []byte("{"), 0o644))

	// Everything is young: a commit may be in progress.
	if found := orphans(t, s, OrphanGrace); len(found) != 0 {
		t.Fatalf("young orphans must be left alone: %v", found)
	}
	want := map[string]string{
		"meta/tools/up/no-object.json": ReasonNoObject,
		"meta/tools/up/junk.json":      ReasonUnreadable,
		"objects/tools/up/no-sidecar":  ReasonNoSidecar,
	}
	found := orphans(t, s, 0)
	if len(found) != len(want) {
		t.Fatalf("orphans: %v, want %v", found, want)
	}
	for path, reason := range want {
		if found[path] != reason {
			t.Errorf("%s: %q, want %q", path, found[path], reason)
		}
	}
	for path := range found {
		if err := s.RemoveOrphan(ctx, Orphan{Path: filepath.Join(s.Root(), filepath.FromSlash(path))}); err != nil {
			t.Fatal(err)
		}
	}
	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("after removal: %v", found)
	}
	if _, err := s.Stat(ctx, rawID("healthy")); err != nil {
		t.Errorf("the healthy object must survive: %v", err)
	}
}

func TestRemoveOrphanStaysInside(t *testing.T) {
	s := newFS(t)
	outside := filepath.Join(t.TempDir(), "precious")
	must(t, os.WriteFile(outside, []byte("x"), 0o644))
	format := filepath.Join(s.Root(), "kissmirror.json")
	put(t, s, rawID("dir/file"), "abc")
	for _, path := range []string{
		outside,
		format,
		filepath.Join(s.Root(), "objects", "..", "kissmirror.json"),
		filepath.Join(s.Root(), "objects") + "/../kissmirror.json",
		filepath.Join(s.Root(), "objects", "tools", "up", "dir"), // a directory
	} {
		if err := s.RemoveOrphan(ctx, Orphan{Path: path}); err == nil {
			t.Errorf("RemoveOrphan(%q): want an error", path)
		}
	}
	for _, path := range []string{outside, format} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("a file outside the trees was touched: %v", err)
		}
	}
	if _, err := s.Stat(ctx, rawID("dir/file")); err != nil {
		t.Errorf("dir/file must survive: %v", err)
	}
	if err := s.RemoveOrphan(ctx, Orphan{Path: filepath.Join(s.Root(), "objects", "gone")}); err != nil {
		t.Errorf("a missing orphan is not an error: %v", err)
	}
}

func TestDiskUsage(t *testing.T) {
	s := newFS(t)
	u, err := s.DiskUsage(ctx)
	if err != nil || u.TotalBytes == 0 || u.FreeBytes > u.TotalBytes {
		t.Fatalf("%+v, %v", u, err)
	}
	// A cache of many small files can run out of inodes while the bytes
	// still look healthy. Some filesystems (btrfs) report no inode count at
	// all, and report 0 for both.
	if u.FreeInodes > u.TotalInodes {
		t.Fatalf("inodes: %+v", u)
	}
}

// A sidecar that cannot be examined is never an orphan: what Orphans
// reports gets deleted.
func TestOrphansNeverReportWhatTheyCannotExamine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	s := newFS(t)
	put(t, s, rawID("locked"), "abc")
	sidecar := s.metaPath(rawID("locked"))
	age(t, sidecar)
	must(t, os.Chmod(sidecar, 0o000))
	t.Cleanup(func() { os.Chmod(sidecar, 0o600) })

	var reported []Orphan
	err := s.Orphans(ctx, OrphanGrace, func(o Orphan) error {
		reported = append(reported, o)
		return nil
	})
	if len(reported) != 0 {
		t.Fatalf("reported %v", reported)
	}
	if err == nil || !strings.Contains(err.Error(), "1 entries could not be examined") {
		t.Fatalf("got %v, want an error that counts the entry", err)
	}
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Errorf("Walk must skip what it cannot examine: %v", keys)
	}
}

// A sidecar written by a later version of the format is not garbage.
func TestNewerSidecarsAreLeftAlone(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("future"), "abc")
	sidecar := s.metaPath(rawID("future"))
	b, err := os.ReadFile(sidecar)
	must(t, err)
	newer := strings.Replace(string(b), `"v": 1`, `"v": 2`, 1)
	if newer == string(b) {
		t.Fatal("the sidecar does not hold \"v\": 1")
	}
	must(t, os.WriteFile(sidecar, []byte(newer), 0o600))
	age(t, sidecar)
	age(t, s.objectPath(rawID("future")))

	if found := orphans(t, s, OrphanGrace); len(found) != 0 {
		t.Fatalf("a newer sidecar or its object was reported: %v", found)
	}
	if keys := walkKeys(t, s); len(keys) != 0 {
		t.Errorf("this version cannot describe it, so Walk skips it: %v", keys)
	}
	if _, err := s.Stat(ctx, rawID("future")); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stat: %v, want ErrNotFound", err)
	}
}

// An object whose kind a later version introduced is a normal object here:
// it is walked, it opens, and reconcile must not report it as an orphan.
func TestUnknownKindIsAFullObject(t *testing.T) {
	s := newFS(t)
	id := rawID("blob")
	put(t, s, id, "abc")
	sidecar := s.metaPath(id)
	b, err := os.ReadFile(sidecar)
	must(t, err)
	unknown := strings.Replace(string(b), `"kind": "file"`, `"kind": "blob"`, 1)
	if unknown == string(b) {
		t.Fatal("the sidecar does not hold \"kind\": \"file\"")
	}
	must(t, os.WriteFile(sidecar, []byte(unknown), 0o600))

	if found := orphans(t, s, 0); len(found) != 0 {
		t.Fatalf("an unknown kind was reported as an orphan: %v", found)
	}
	if keys := walkKeys(t, s); len(keys) != 1 || keys[0] != id.String() {
		t.Fatalf("Walk: %v", keys)
	}
	obj, m, err := s.Open(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	if m.Kind != "blob" {
		t.Errorf("kind: %q", m.Kind)
	}
}

func TestWalkAndOrphansStopWhenCancelled(t *testing.T) {
	s := newFS(t)
	put(t, s, rawID("a"), "abc")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Walk(cancelled, func(*Meta) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Walk: %v", err)
	}
	if err := s.Orphans(cancelled, 0, func(Orphan) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("Orphans: %v", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/store/`
Expected: FAIL to build with `s.Walk undefined`, `s.Orphans undefined` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/store/fs_walk.go`:

```go
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var _ Store = (*FS)(nil)

// sidecarAt examines the sidecar at path. Exactly one of four things comes
// back: the sidecar of a healthy pair (m); a reason, when the file is
// positively an orphan; nothing at all, when the entry must be left alone
// (it vanished, or a newer version wrote it); or an error, when it could
// not be examined. "I could not read this" never becomes a reason: what is
// reported as an orphan gets deleted.
func (s *FS) sidecarAt(path string) (m *Meta, reason string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if absent(err) {
			return nil, "", nil
		}
		return nil, "", err
	}
	m, err = DecodeMeta(b)
	if err != nil {
		if newerSidecar(b) {
			return nil, "", nil
		}
		return nil, ReasonUnreadable, nil
	}
	if s.metaPath(m.ID()) != path {
		return nil, ReasonUnreadable, nil
	}
	switch err := s.checkObject(m.ID(), m); {
	case err == nil:
		return m, "", nil
	case errors.Is(err, ErrNotFound):
		return nil, ReasonNoObject, nil
	default:
		return nil, "", err
	}
}

// newerSidecar reports whether b is a sidecar written by a later version of
// the format. Such a file is not garbage: this version leaves it alone.
func newerSidecar(b []byte) bool {
	var probe struct {
		V int `json:"v"`
	}
	return json.Unmarshal(b, &probe) == nil && probe.V > MetaVersion
}

// Walk calls fn for every complete, described object. It is a best-effort
// enumeration for the index: entries that vanish during the walk, and
// entries that cannot be examined, are skipped. Orphans is where the latter
// are reported.
func (s *FS) Walk(ctx context.Context, fn func(*Meta) error) error {
	return filepath.WalkDir(s.meta, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if absent(err) {
				return nil
			}
			return fmt.Errorf("store: walk: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		if m, _, _ := s.sidecarAt(path); m != nil {
			return fn(m)
		}
		return nil
	})
}

// Orphans calls fn for every file of meta/ and objects/ that is positively
// not part of a complete, described object and is older than olderThan.
// Files that could not be examined are never reported; the walk goes on, and
// Orphans returns an error that counts them once it is over.
//
// The age is the file's modification time. For a sidecar that is when it
// was written, so the grace period protects a commit in progress. For an
// object it is the fetched_at stamp, which says nothing about when the file
// arrived; that is sound here, because the sidecar is always written first:
// an object without a sidecar is never a commit in progress.
func (s *FS) Orphans(ctx context.Context, olderThan time.Duration, fn func(Orphan) error) error {
	cutoff := time.Now().Add(-olderThan)
	var unexamined int
	var first error
	visit := func(root string, check func(path string) (string, error)) error {
		return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				if absent(err) {
					return nil
				}
				return fmt.Errorf("store: orphans: %w", err)
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			info, err := d.Info()
			if err != nil || info.ModTime().After(cutoff) {
				return nil
			}
			reason, err := check(path)
			if err != nil {
				if unexamined++; first == nil {
					first = err
				}
				return nil
			}
			if reason != "" {
				return fn(Orphan{Path: path, Reason: reason})
			}
			return nil
		})
	}
	if err := visit(s.meta, func(path string) (string, error) {
		_, reason, err := s.sidecarAt(path)
		return reason, err
	}); err != nil {
		return err
	}
	if err := visit(s.objects, func(path string) (string, error) {
		rel, err := filepath.Rel(s.objects, path)
		if err != nil {
			return "", err
		}
		parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
		if len(parts) < 3 {
			return ReasonNoSidecar, nil
		}
		id := ID{Repo: parts[0], Upstream: parts[1], Key: parts[2]}
		// A sidecar that does not describe this object is reported from the
		// meta tree; once it is gone, the object is reported here.
		if _, err := os.Lstat(s.metaPath(id)); err != nil {
			if absent(err) {
				return ReasonNoSidecar, nil
			}
			return "", err
		}
		return "", nil
	}); err != nil {
		return err
	}
	if unexamined > 0 {
		return fmt.Errorf("store: orphans: %d entries could not be examined and were left alone, the first: %w", unexamined, first)
	}
	return nil
}

// RemoveOrphan removes a file that Orphans reported, and the directories
// that became empty. It refuses any path outside objects/ and meta/, and
// anything that is not a file.
func (s *FS) RemoveOrphan(ctx context.Context, o Orphan) error {
	for _, root := range []string{s.objects, s.meta} {
		if !strings.HasPrefix(o.Path, root+string(filepath.Separator)) || filepath.Clean(o.Path) != o.Path {
			continue
		}
		fi, err := os.Lstat(o.Path)
		if err != nil {
			if absent(err) {
				return nil
			}
			return fmt.Errorf("store: remove orphan: %w", err)
		}
		if fi.IsDir() {
			return fmt.Errorf("store: remove orphan: %s is a directory", o.Path)
		}
		if err := os.Remove(o.Path); err != nil && !absent(err) {
			return fmt.Errorf("store: remove orphan: %w", err)
		}
		s.prune(filepath.Dir(o.Path), root)
		return nil
	}
	return fmt.Errorf("store: remove orphan: %s is outside the store", o.Path)
}
```

Create `internal/store/disk_unix.go`:

```go
//go:build linux || darwin

package store

import (
	"context"
	"fmt"
	"syscall"
)

// DiskUsage reports what the filesystem that holds the data directory has
// left: the bytes available to this process, its size, and the inodes,
// which a cache of many small files exhausts first.
func (s *FS) DiskUsage(ctx context.Context) (Usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.root, &st); err != nil {
		return Usage{}, fmt.Errorf("store: statfs %s: %w", s.root, err)
	}
	blockSize := uint64(st.Bsize)
	return Usage{
		FreeBytes:   uint64(st.Bavail) * blockSize,
		TotalBytes:  uint64(st.Blocks) * blockSize,
		FreeInodes:  uint64(st.Ffree),
		TotalInodes: uint64(st.Files),
	}, nil
}
```

- [ ] **Step 4: Run the tests**

Run: `go test -race ./internal/store/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store
git commit -m "feat(store): walk, orphans with a grace period, disk usage"
```

---

### Task 12: Open the index, with schema versions instead of migrations

The index is disposable (spec §2, §9.1). `objects` and `stats` each have a version in the `schema` table; a table whose version differs is dropped and recreated. Dropping `objects` makes the index not ready until a rebuild; dropping `stats` only loses history. A file that SQLite cannot read as a database (not a database, or corrupt) is replaced, and `Replaced` tells the caller, because the statistics are lost with it. **Every other failure to open is returned and the file is left alone**: a lock held by another program, a full disk or a permission problem must never destroy a good index.

**Files:**
- Create: `internal/index/index.go`
- Test: `internal/index/index_test.go`

**Interfaces:**
- Consumes: nothing.
- Produces:
  - `const FileName = "index.sqlite"`
  - `type Index struct` with package-private handles `w` (one writer connection) and `r` (a pool of readers)
  - `Open(path string) (*Index, error)`, `(*Index).Ready() bool` (true only when the `objects` table was kept AND the persisted `objects_complete` flag is 1), `(*Index).Replaced() error` (the error that made `Open` replace the file it found, or nil), `(*Index).Close() error`; package-private `unusable(err error) bool`
  - the test helper `newIndex(t) *Index`

- [ ] **Step 1: Add the SQLite dependency**

Run: `go get modernc.org/sqlite@v1.59.0`
Expected: `go.mod` gains `require modernc.org/sqlite v1.59.0` and its indirect dependencies.

- [ ] **Step 2: Write the failing tests**

Create `internal/index/index_test.go`:

```go
package index

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/jonhicks/kissmirror/internal/store"
)

func newIndex(t *testing.T) *Index {
	t.Helper()
	ix, err := Open(filepath.Join(t.TempDir(), FileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func tableCount(t *testing.T, ix *Index, table string) int {
	t.Helper()
	var n int
	if err := ix.r.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenCreatesTheSchema(t *testing.T) {
	ix := newIndex(t)
	if ix.Ready() {
		t.Error("a new index has no rows yet: it must not be ready before a rebuild")
	}
	for _, table := range []string{"objects", "stats"} {
		if n := tableCount(t, ix, table); n != 0 {
			t.Errorf("%s has %d rows", table, n)
		}
	}
	var mode string
	if err := ix.w.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q, %v", mode, err)
	}
}

func reopen(t *testing.T, path string, between func(ix *Index)) *Index {
	t.Helper()
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ix.w.Exec(`INSERT INTO objects (repo, upstream, key, kind, size, sha256, fetched_at, last_access) VALUES ('r', 'u', 'k', 'raw', 1, 'x', 1, 1)`)
	ix.w.Exec(`INSERT INTO stats (repo, hour, hits) VALUES ('r', 1, 5)`)
	// Readiness goes through the database, the way a finished rebuild
	// records it; the point of the test is what survives a reopen.
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	between(ix)
	ix.Close()
	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func TestReopenKeepsEverything(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(*Index) {})
	if !ix.Ready() || tableCount(t, ix, "objects") != 1 || tableCount(t, ix, "stats") != 1 {
		t.Fatalf("ready %v, objects %d, stats %d", ix.Ready(), tableCount(t, ix, "objects"), tableCount(t, ix, "stats"))
	}
}

func TestAnotherObjectsVersionDropsObjectsOnly(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
		ix.w.Exec(`UPDATE schema SET version = 0 WHERE name = 'objects'`)
	})
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Errorf("objects must be dropped and the index not ready: ready %v, rows %d", ix.Ready(), tableCount(t, ix, "objects"))
	}
	if tableCount(t, ix, "stats") != 1 {
		t.Error("the statistics must survive")
	}
}

func TestAnotherStatsVersionDropsStatsOnly(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
		ix.w.Exec(`UPDATE schema SET version = 99 WHERE name = 'stats'`)
	})
	if !ix.Ready() || tableCount(t, ix, "objects") != 1 || tableCount(t, ix, "stats") != 0 {
		t.Fatalf("ready %v, objects %d, stats %d", ix.Ready(), tableCount(t, ix, "objects"), tableCount(t, ix, "stats"))
	}
}

func TestMissingTableIsRecreated(t *testing.T) {
	ix := reopen(t, filepath.Join(t.TempDir(), FileName), func(ix *Index) {
		ix.w.Exec(`DROP TABLE objects`)
	})
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatal("a missing objects table must be recreated, not ready")
	}
}

func TestUnusableFileIsReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte("this is not a database, it is a sentence that is long enough to look like one"), 0o644); err != nil {
		t.Fatal(err)
	}
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatal("want a fresh, not ready index")
	}
	if ix.Replaced() == nil {
		t.Error("Replaced must tell the caller that a file was replaced")
	}
	if fresh := newIndex(t); fresh.Replaced() != nil {
		t.Errorf("a new index replaced nothing: %v", fresh.Replaced())
	}
}

// Only a file that SQLite cannot read as a database is replaced. Any other
// failure leaves the file alone: a good index must survive a bad moment,
// here a file that lost its permissions (a restore made as another user).
func TestOpenLeavesAGoodFileAlone(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens every file")
	}
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.w.Exec(`INSERT INTO stats (repo, hour, hits) VALUES ('r', 1, 5)`); err != nil {
		t.Fatal(err)
	}
	ix.Close()

	if err := os.Chmod(path, 0o000); err != nil {
		t.Fatal(err)
	}
	ix, err = Open(path)
	if err == nil {
		ix.Close()
	}
	if chmodErr := os.Chmod(path, 0o600); chmodErr != nil {
		t.Fatalf("the file is gone: %v", chmodErr)
	}
	if err == nil {
		t.Fatal("opening a file that cannot be opened: want an error")
	}
	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if ix.Replaced() != nil || tableCount(t, ix, "stats") != 1 {
		t.Fatalf("the good file was destroyed: replaced %v, stats rows %d", ix.Replaced(), tableCount(t, ix, "stats"))
	}
}

// Ready promises that the objects table describes the store, and only a
// rebuild that ran to its end can promise it. Completion therefore lives in
// the database, not in memory: an interrupted rebuild used to leave an
// index that looked ready for good.
func TestReadyIsPersisted(t *testing.T) {
	st := newStore(t)
	putObject(t, st, store.ID{Repo: "tools", Upstream: "up", Key: "f"}, store.KindRaw, "", "abc")
	path := filepath.Join(t.TempDir(), FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	again := func() {
		t.Helper()
		if err := ix.Close(); err != nil {
			t.Fatal(err)
		}
		if ix, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	defer func() { ix.Close() }()

	mustUpsert(t, ix, row("tools", "up", "f", "raw", "", 3, t0))
	again()
	if ix.Ready() {
		t.Error("an upsert does not describe the store: reopening must not be ready")
	}
	if n := tableCount(t, ix, "objects"); n != 1 {
		t.Errorf("the rows of an unfinished rebuild must be kept: %d", n)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ix.Rebuild(cancelled, st, t0); err == nil {
		t.Fatal("want an error from a cancelled rebuild")
	}
	again()
	if ix.Ready() {
		t.Error("a cancelled rebuild must not leave a ready index")
	}

	if _, err := ix.Rebuild(context.Background(), st, t0); err != nil {
		t.Fatal(err)
	}
	if !ix.Ready() {
		t.Fatal("a finished rebuild makes the index ready")
	}
	again()
	if !ix.Ready() {
		t.Error("reopening after a rebuild must stay ready")
	}

	if err := ix.Reset(); err != nil {
		t.Fatal(err)
	}
	again()
	if ix.Ready() {
		t.Error("reopening after Reset must not be ready")
	}
}

// One long Each cursor whose callback writes grew the WAL past a gigabyte;
// SQLite never shrinks a WAL file without this limit.
func TestWALHasASizeLimit(t *testing.T) {
	ix := newIndex(t)
	for _, db := range []*sql.DB{ix.w, ix.r} {
		var limit int64
		if err := db.QueryRow(`PRAGMA journal_size_limit`).Scan(&limit); err != nil || limit != 64<<20 {
			t.Errorf("journal_size_limit = %d, %v", limit, err)
		}
	}
}

// '%', '?' and '#' are delimiters and escapes in the URI of the DSN: a data
// directory whose name holds them must still open.
func TestOpenInAnAwkwardDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kiss #1? 50% off")
	if err := os.Mkdir(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	ix, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	mustUpsert(t, ix, row("tools", "up", "f", "raw", "", 3, t0))
	if err := ix.Close(); err != nil {
		t.Fatal(err)
	}
	ix, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if _, ok, err := ix.Get("tools", "up", "f"); !ok || err != nil {
		t.Fatalf("the row did not survive: %v, %v", ok, err)
	}
	if ix.Replaced() != nil {
		t.Errorf("the file was replaced: %v", ix.Replaced())
	}
}

func TestOpenInAMissingDirectory(t *testing.T) {
	if _, err := Open(filepath.Join(t.TempDir(), "missing", FileName)); err == nil {
		t.Fatal("want an error")
	}
}
```

- [ ] **Step 3: Run the tests to verify they fail**

Run: `go test ./internal/index/`
Expected: FAIL to build with `undefined: Open`.

- [ ] **Step 4: Write the implementation**

Create `internal/index/index.go`:

```go
// Package index is the disposable SQLite cache of the sidecars, plus the
// hourly statistics (spec §9). Serving a page or a file never uses it; only
// listing, search, statistics and cleanup do. It is never migrated: a table
// whose version differs is dropped and rebuilt.
package index

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// FileName is the name of the index inside the data directory.
const FileName = "index.sqlite"

const (
	objectsVersion = 1
	statsVersion   = 1
	readers        = 4
	// completeName is the row of the schema table that says whether a
	// rebuild ever finished: 1 after Rebuild, 0 from the creation of the
	// objects table and from Reset. The table alone cannot say it, because
	// an interrupted rebuild leaves a table that exists and describes only
	// part of the store.
	completeName = "objects_complete"
	// walLimit caps the WAL file. SQLite never shrinks one without it, and
	// a long cursor whose callback writes can grow it without end.
	walLimit = 64 << 20
)

const createObjects = `
CREATE TABLE objects (
  repo        TEXT NOT NULL,
  upstream    TEXT NOT NULL,
  key         TEXT NOT NULL,
  kind        TEXT NOT NULL,
  name        TEXT NOT NULL DEFAULT '',
  size        INTEGER NOT NULL,
  sha256      TEXT NOT NULL,
  fetched_at  INTEGER NOT NULL,
  last_access INTEGER NOT NULL,
  hits        INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, upstream, key)
) WITHOUT ROWID;
CREATE INDEX objects_lru      ON objects (last_access);
CREATE INDEX objects_repo_lru ON objects (repo, last_access);
CREATE INDEX objects_name     ON objects (repo, name);
`

const createStats = `
CREATE TABLE stats (
  repo                TEXT NOT NULL,
  hour                INTEGER NOT NULL,
  client_requests     INTEGER NOT NULL DEFAULT 0,
  hits                INTEGER NOT NULL DEFAULT 0,
  misses              INTEGER NOT NULL DEFAULT 0,
  stale               INTEGER NOT NULL DEFAULT 0,
  notfound            INTEGER NOT NULL DEFAULT 0,
  passthrough         INTEGER NOT NULL DEFAULT 0,
  denied              INTEGER NOT NULL DEFAULT 0,
  errors              INTEGER NOT NULL DEFAULT 0,
  upstream_requests   INTEGER NOT NULL DEFAULT 0,
  upstream_errors     INTEGER NOT NULL DEFAULT 0,
  bytes_from_cache    INTEGER NOT NULL DEFAULT 0,
  bytes_from_upstream INTEGER NOT NULL DEFAULT 0,
  bytes_fetched       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, hour)
) WITHOUT ROWID;
`

// Index wraps one SQLite database through two handles: w, a single writer
// connection (SQLite has one writer anyway), and r, a pool of readers. WAL
// lets the readers run beside the writer without blocking either way.
type Index struct {
	w, r     *sql.DB
	ready    atomic.Bool
	replaced error
}

func dsn(path string) string {
	return "file:" + escapePath(path) +
		"?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)" +
		fmt.Sprintf("&_pragma=journal_size_limit(%d)", walLimit)
}

// escapePath hides from the URI of the DSN the three characters it reads
// itself: '?' and '#' end the path, and '%' starts an escape. A data
// directory is a name the user chose, so it can hold any of them.
func escapePath(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// Open opens or creates the index. A file that SQLite cannot read as a
// database is a lost cache, not a failure: it is removed and a new one is
// created, and Replaced tells the caller. Every other failure (a lock held by
// another program, a full disk, a permission problem) is returned, and the
// file is left alone: a good index must not be destroyed because the moment
// was bad.
func Open(path string) (*Index, error) {
	ix, err := open(path)
	if err == nil {
		return ix, nil
	}
	if !unusable(err) {
		return nil, fmt.Errorf("index: %w", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		os.Remove(path + suffix)
	}
	ix, retryErr := open(path)
	if retryErr != nil {
		return nil, fmt.Errorf("index: %w (after removing an unusable file: %v)", retryErr, err)
	}
	ix.replaced = err
	return ix, nil
}

// unusable reports whether err says that the file is not a database that
// SQLite can read: not a database at all, or a corrupt one.
func unusable(err error) bool {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() & 0xff { // the primary result code
	case sqlite3.SQLITE_NOTADB, sqlite3.SQLITE_CORRUPT:
		return true
	}
	return false
}

// Replaced returns the error that made Open replace the file it found, or
// nil. The caller reports it: a replaced index has lost its statistics.
func (ix *Index) Replaced() error { return ix.replaced }

func open(path string) (*Index, error) {
	w, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, err
	}
	w.SetMaxOpenConns(1)
	r, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		w.Close()
		return nil, err
	}
	r.SetMaxOpenConns(readers)
	// Idle readers are kept: a connection that is closed and opened again
	// loses its pragmas, journal_size_limit among them.
	r.SetMaxIdleConns(readers)
	ix := &Index{w: w, r: r}
	if err := ix.init(); err != nil {
		ix.Close()
		return nil, err
	}
	return ix, nil
}

func (ix *Index) init() error {
	tx, err := ix.w.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema (name TEXT PRIMARY KEY, version INTEGER NOT NULL)`); err != nil {
		return err
	}
	objectsKept, err := ensureTable(tx, "objects", objectsVersion, createObjects)
	if err != nil {
		return err
	}
	// A table that was just created describes nothing yet.
	if !objectsKept {
		if err := setComplete(tx, 0); err != nil {
			return err
		}
	}
	if _, err := ensureTable(tx, "stats", statsVersion, createStats); err != nil {
		return err
	}
	var complete int
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, completeName).Scan(&complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// The rows of an unfinished rebuild are kept: upserts are idempotent, so
	// the next rebuild completes them. Only Ready is withheld.
	ix.ready.Store(objectsKept && complete == 1)
	return nil
}

// setComplete records whether the objects table describes the whole store.
func setComplete(e interface {
	Exec(query string, args ...any) (sql.Result, error)
}, version int) error {
	_, err := e.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, completeName, version)
	return err
}

// ensureTable keeps the table when it exists at the wanted version, and
// otherwise drops and recreates it. name is one of our own constants.
func ensureTable(tx *sql.Tx, name string, version int, ddl string) (kept bool, err error) {
	var have, exists int
	err = tx.QueryRow(`SELECT version FROM schema WHERE name = ?`, name).Scan(&have)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	err = tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&exists)
	if err != nil {
		return false, err
	}
	if have == version && exists == 1 {
		return true, nil
	}
	if _, err := tx.Exec(`DROP TABLE IF EXISTS ` + name); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ddl); err != nil {
		return false, err
	}
	_, err = tx.Exec(`INSERT INTO schema (name, version) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET version = excluded.version`, name, version)
	return false, err
}

// Ready reports whether the objects table describes the store: the table
// was kept at this version, and a rebuild has finished at least once. Both
// halves are read from the database, so an interrupted rebuild is still
// unfinished after a restart. Cleanup and the store figures wait for it;
// serving never does.
func (ix *Index) Ready() bool { return ix.ready.Load() }

// Close closes both handles.
func (ix *Index) Close() error {
	return errors.Join(ix.r.Close(), ix.w.Close())
}
```

- [ ] **Step 5: Run the tests**

Run: `go test -race ./internal/index/`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add go.mod go.sum internal/index
git commit -m "feat(index): open the SQLite index; tables are versioned, dropped and recreated, never migrated"
```

---

### Task 13: Object rows and access stamps

**Files:**
- Create: `internal/index/objects.go`
- Test: `internal/index/objects_test.go`

**Interfaces:**
- Consumes: `Index` (Task 12); `store.Meta` (Task 8).
- Produces:
  - `type Row struct{ Repo, Upstream, Key, Kind, Name string; Size int64; SHA256 string; FetchedAt, LastAccess time.Time; Hits int64 }` — times have second precision, in UTC
  - `RowFromMeta(m *store.Meta, lastAccess time.Time) Row`
  - `type Access struct{ Repo, Upstream, Key string; At time.Time; Hits int64 }`
  - `(*Index).Upsert(row Row) error` — keeps `hits`, and keeps the later of the two `last_access`
  - `(*Index).Delete(repo, upstream, key string) error`
  - `(*Index).Get(repo, upstream, key string) (Row, bool, error)`
  - `(*Index).ApplyAccess(batch []Access) error` — one transaction; unknown keys are skipped
  - `(*Index).Each(ctx context.Context, fn func(Row) error) error`
  - `(*Index).Reset() error` — empties `objects` and marks the index not ready
  - package-private: `rowColumns`, `scanRow`, `(*Index).queryRows(query string, args ...any) ([]Row, error)`, `(*Index).upsertAll(rows []Row) error`

- [ ] **Step 1: Write the failing tests**

Create `internal/index/objects_test.go`:

```go
package index

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

var t0 = time.Date(2026, 9, 18, 12, 0, 0, 0, time.UTC)

func row(repo, upstream, key, kind, name string, size int64, lastAccess time.Time) Row {
	return Row{
		Repo: repo, Upstream: upstream, Key: key, Kind: kind, Name: name,
		Size: size, SHA256: strings.Repeat("ab", 32), FetchedAt: t0, LastAccess: lastAccess,
	}
}

func mustUpsert(t *testing.T, ix *Index, rows ...Row) {
	t.Helper()
	for _, r := range rows {
		if err := ix.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRowFromMeta(t *testing.T) {
	m := &store.Meta{
		Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl", Kind: store.KindFile,
		Name: "pkg", Size: 7, SHA256: strings.Repeat("ab", 32),
		FetchedAt: t0.Add(123 * time.Millisecond),
	}
	got := RowFromMeta(m, t0.Add(time.Hour))
	want := Row{
		Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl", Kind: "file", Name: "pkg",
		Size: 7, SHA256: m.SHA256, FetchedAt: m.FetchedAt, LastAccess: t0.Add(time.Hour),
	}
	if got != want {
		t.Fatalf("got %+v", got)
	}
}

func TestUpsertGetDelete(t *testing.T) {
	ix := newIndex(t)
	r := row("pypi", "pypi.org", "files/pkg/pkg-1.0.whl", "file", "pkg", 7, t0)
	mustUpsert(t, ix, r)
	got, ok, err := ix.Get(r.Repo, r.Upstream, r.Key)
	if err != nil || !ok || got != r {
		t.Fatalf("got %+v, %v, %v", got, ok, err)
	}
	if _, ok, _ := ix.Get("pypi", "pypi.org", "absent"); ok {
		t.Error("an absent row was found")
	}
	if err := ix.Delete(r.Repo, r.Upstream, r.Key); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := ix.Get(r.Repo, r.Upstream, r.Key); ok {
		t.Error("the row survived Delete")
	}
	if err := ix.Delete(r.Repo, r.Upstream, r.Key); err != nil {
		t.Errorf("deleting twice: %v", err)
	}
}

func TestUpsertKeepsHitsAndTheLaterAccess(t *testing.T) {
	ix := newIndex(t)
	r := row("pypi", "pypi.org", "simple/pkg/page", "page", "pkg", 10, t0)
	mustUpsert(t, ix, r)
	if err := ix.ApplyAccess([]Access{{Repo: r.Repo, Upstream: r.Upstream, Key: r.Key, At: t0.Add(2 * time.Hour), Hits: 5}}); err != nil {
		t.Fatal(err)
	}
	// The page is fetched again: new size, and an older access time than
	// the one on record.
	r.Size, r.LastAccess = 20, t0.Add(time.Hour)
	mustUpsert(t, ix, r)
	got, _, _ := ix.Get(r.Repo, r.Upstream, r.Key)
	if got.Size != 20 || got.Hits != 5 || !got.LastAccess.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("got %+v", got)
	}
}

func TestApplyAccess(t *testing.T) {
	ix := newIndex(t)
	a := row("pypi", "pypi.org", "files/a/a-1.whl", "file", "a", 1, t0)
	b := row("pypi", "pypi.org", "files/b/b-1.whl", "file", "b", 1, t0)
	mustUpsert(t, ix, a, b)
	err := ix.ApplyAccess([]Access{
		{Repo: "pypi", Upstream: "pypi.org", Key: a.Key, At: t0.Add(time.Minute), Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: a.Key, At: t0.Add(time.Second), Hits: 1},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/unknown", At: t0, Hits: 9},
	})
	if err != nil {
		t.Fatal(err)
	}
	gotA, _, _ := ix.Get("pypi", "pypi.org", a.Key)
	gotB, _, _ := ix.Get("pypi", "pypi.org", b.Key)
	if gotA.Hits != 4 || !gotA.LastAccess.Equal(t0.Add(time.Minute)) {
		t.Errorf("a: %+v", gotA)
	}
	if gotB.Hits != 0 || !gotB.LastAccess.Equal(t0) {
		t.Errorf("b: %+v", gotB)
	}
	if err := ix.ApplyAccess(nil); err != nil {
		t.Errorf("an empty batch: %v", err)
	}
}

func TestEachAndReset(t *testing.T) {
	ix := newIndex(t)
	mustUpsert(t, ix,
		row("pypi", "pypi.org", "files/a/a-1.whl", "file", "a", 1, t0),
		row("tools", "up", "x/y", "raw", "", 1, t0))
	if err := setComplete(ix.w, 1); err != nil {
		t.Fatal(err)
	}
	var keys []string
	err := ix.Each(context.Background(), func(r Row) error {
		keys = append(keys, r.Repo+"/"+r.Key)
		return nil
	})
	if err != nil || len(keys) != 2 || keys[0] != "pypi/files/a/a-1.whl" || keys[1] != "tools/x/y" {
		t.Fatalf("keys %v, %v", keys, err)
	}
	if err := ix.Reset(); err != nil {
		t.Fatal(err)
	}
	if ix.Ready() || tableCount(t, ix, "objects") != 0 {
		t.Fatal("Reset must empty the table and mark the index not ready")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/index/`
Expected: FAIL to build with `undefined: Row`.

- [ ] **Step 3: Write the implementation**

Create `internal/index/objects.go`:

```go
package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// Row is one cached object as the index sees it. Times have second
// precision and are in UTC.
type Row struct {
	Repo, Upstream, Key string
	Kind, Name          string
	Size                int64
	SHA256              string
	FetchedAt           time.Time
	LastAccess          time.Time
	Hits                int64
}

// RowFromMeta projects a sidecar onto a Row.
func RowFromMeta(m *store.Meta, lastAccess time.Time) Row {
	return Row{
		Repo: m.Repo, Upstream: m.Upstream, Key: m.Key, Kind: string(m.Kind), Name: m.Name,
		Size: m.Size, SHA256: m.SHA256, FetchedAt: m.FetchedAt, LastAccess: lastAccess,
	}
}

// Access is what serving an object adds to its row.
type Access struct {
	Repo, Upstream, Key string
	At                  time.Time
	Hits                int64
}

const rowColumns = "repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits"

// A refreshed object keeps its hits and the later of the two access times.
const upsertSQL = `
INSERT INTO objects (repo, upstream, key, kind, name, size, sha256, fetched_at, last_access, hits)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0)
ON CONFLICT (repo, upstream, key) DO UPDATE SET
  kind = excluded.kind, name = excluded.name, size = excluded.size, sha256 = excluded.sha256,
  fetched_at = excluded.fetched_at, last_access = MAX(last_access, excluded.last_access)`

func scanRow(s interface{ Scan(...any) error }) (Row, error) {
	var r Row
	var fetched, accessed int64
	err := s.Scan(&r.Repo, &r.Upstream, &r.Key, &r.Kind, &r.Name, &r.Size, &r.SHA256, &fetched, &accessed, &r.Hits)
	r.FetchedAt, r.LastAccess = time.Unix(fetched, 0).UTC(), time.Unix(accessed, 0).UTC()
	return r, err
}

// queryRows runs a query that selects rowColumns.
func (ix *Index) queryRows(query string, args ...any) ([]Row, error) {
	rows, err := ix.r.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Upsert records an object right after its commit.
func (ix *Index) Upsert(row Row) error { return ix.upsertAll([]Row{row}) }

// upsertAll writes the rows in one transaction.
func (ix *Index) upsertAll(rows []Row) error {
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(upsertSQL)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, r := range rows {
		_, err := stmt.Exec(r.Repo, r.Upstream, r.Key, r.Kind, r.Name, r.Size, r.SHA256,
			r.FetchedAt.Unix(), r.LastAccess.Unix())
		if err != nil {
			return fmt.Errorf("index: upsert %s/%s/%s: %w", r.Repo, r.Upstream, r.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// Delete forgets an object. A missing row is not an error.
func (ix *Index) Delete(repo, upstream, key string) error {
	_, err := ix.w.Exec(`DELETE FROM objects WHERE repo = ? AND upstream = ? AND key = ?`, repo, upstream, key)
	if err != nil {
		return fmt.Errorf("index: delete %s/%s/%s: %w", repo, upstream, key, err)
	}
	return nil
}

// Get returns one row.
func (ix *Index) Get(repo, upstream, key string) (Row, bool, error) {
	r, err := scanRow(ix.r.QueryRow(`SELECT `+rowColumns+` FROM objects WHERE repo = ? AND upstream = ? AND key = ?`,
		repo, upstream, key))
	if errors.Is(err, sql.ErrNoRows) {
		return Row{}, false, nil
	}
	if err != nil {
		return Row{}, false, fmt.Errorf("index: %w", err)
	}
	return r, true, nil
}

// ApplyAccess adds a batch of access stamps in one transaction. Stamps of
// objects the index does not know are skipped.
func (ix *Index) ApplyAccess(batch []Access) error {
	if len(batch) == 0 {
		return nil
	}
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`UPDATE objects SET last_access = MAX(last_access, ?), hits = hits + ?
		WHERE repo = ? AND upstream = ? AND key = ?`)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, a := range batch {
		if _, err := stmt.Exec(a.At.Unix(), a.Hits, a.Repo, a.Upstream, a.Key); err != nil {
			return fmt.Errorf("index: access %s/%s/%s: %w", a.Repo, a.Upstream, a.Key, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// Each calls fn for every row, ordered by repo, upstream and key. The
// callback must be quick and must not write in bulk: the cursor holds a
// read transaction open, so every write made under it stays in the WAL,
// which cannot be checkpointed until the cursor is closed. A long scan that
// writes must page by key instead — read a page, close the cursor, write,
// then read the next page from the last key. That is a requirement on the
// reconcile worker of Plan D.
func (ix *Index) Each(ctx context.Context, fn func(Row) error) error {
	rows, err := ix.r.QueryContext(ctx, `SELECT `+rowColumns+` FROM objects ORDER BY repo, upstream, key`)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return fmt.Errorf("index: %w", err)
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Reset empties the objects table and marks the index not ready, before an
// explicit rebuild. The statistics are kept.
func (ix *Index) Reset() error {
	if _, err := ix.w.Exec(`DELETE FROM objects`); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	if err := setComplete(ix.w, 0); err != nil {
		return fmt.Errorf("index: reset: %w", err)
	}
	ix.ready.Store(false)
	return nil
}
```

- [ ] **Step 4: Run the tests**

Run: `go test -race ./internal/index/`
Expected: PASS. (`TestRowFromMeta` compares a `FetchedAt` with milliseconds: `RowFromMeta` keeps the value as it is, and only the database truncates to seconds.)

- [ ] **Step 5: Commit**

```bash
git add internal/index
git commit -m "feat(index): object rows, batched access stamps, iteration and reset"
```

---

### Task 14: Queries for cleanup, listing, search and the dashboard

**Files:**
- Create: `internal/index/queries.go`
- Test: `internal/index/queries_test.go`

**Interfaces:**
- Consumes: `Index`, `Row`, `rowColumns`, `queryRows` (Tasks 12 and 13); `glob.Match` (Task 2).
- Produces:
  - `(*Index).Unused(repo string, before time.Time, limit int) ([]Row, error)` — rows of one repo last read before `before`, oldest first (cleanup rule 1 works per repo)
  - `(*Index).LRU(limit int) ([]Row, error)` — least recently read first
  - `(*Index).TotalSize() (int64, error)`
  - `type Aggregate struct{ Repo string; Bytes, Objects, Packages int64 }`, `(*Index).Aggregates() ([]Aggregate, error)` — sorted by repo; `Packages` counts distinct non-empty names
  - `(*Index).Names(repo string) ([]string, error)` — distinct non-empty names, sorted
  - `(*Index).List(repo, upstream, pattern string, limit int) ([]Row, error)` — `upstream` and `pattern` may be empty; `limit <= 0` means no limit
  - `(*Index).Search(text string, limit int) ([]Row, error)` — case-insensitive substring of the key or the name
  - `type NameHits struct{ Name string; Hits int64 }`, `(*Index).TopPackages(repo string, n int) ([]NameHits, error)` — file downloads by package

- [ ] **Step 1: Write the failing tests**

Create `internal/index/queries_test.go`:

```go
package index

import (
	"reflect"
	"testing"
	"time"
)

// seed fills an index with two repos. The access times are t0 plus the
// given number of hours.
func seed(t *testing.T) *Index {
	t.Helper()
	ix := newIndex(t)
	at := func(h int) time.Time { return t0.Add(time.Duration(h) * time.Hour) }
	mustUpsert(t, ix,
		row("pypi", "pypi.org", "simple/requests/page", "page", "requests", 100, at(5)),
		row("pypi", "pypi.org", "files/requests/requests-2.0.whl", "file", "requests", 1000, at(1)),
		row("pypi", "pypi.org", "files/requests/requests-2.1.whl", "file", "requests", 2000, at(3)),
		row("pypi", "internal", "files/acme-lib/acme_lib-1.0.whl", "file", "acme-lib", 300, at(2)),
		row("tools", "up", "dist/Node-v20.tar.gz", "raw", "", 50000, at(4)),
	)
	if err := ix.ApplyAccess([]Access{
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.0.whl", At: at(1), Hits: 4},
		{Repo: "pypi", Upstream: "pypi.org", Key: "files/requests/requests-2.1.whl", At: at(3), Hits: 6},
		{Repo: "pypi", Upstream: "internal", Key: "files/acme-lib/acme_lib-1.0.whl", At: at(2), Hits: 3},
		{Repo: "pypi", Upstream: "pypi.org", Key: "simple/requests/page", At: at(5), Hits: 50},
	}); err != nil {
		t.Fatal(err)
	}
	return ix
}

func keysOf(rows []Row) []string {
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.Key
	}
	return keys
}

// Cleanup rule 1 works per repo, because unused_days is a per-repo setting.
func TestUnusedAndLRU(t *testing.T) {
	ix := seed(t)
	unused, err := ix.Unused("pypi", t0.Add(150*time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"files/requests/requests-2.0.whl", "files/acme-lib/acme_lib-1.0.whl"}
	if got := keysOf(unused); !reflect.DeepEqual(got, want) {
		t.Errorf("Unused = %v, want %v", got, want)
	}
	if one, _ := ix.Unused("pypi", t0.Add(150*time.Minute), 1); len(one) != 1 {
		t.Errorf("limit: %v", keysOf(one))
	}
	// The other repo has one row, older than every pypi row.
	other, err := ix.Unused("tools", t0.Add(5*time.Hour), 10)
	if err != nil || !reflect.DeepEqual(keysOf(other), []string{"dist/Node-v20.tar.gz"}) {
		t.Errorf("tools: %v, %v", keysOf(other), err)
	}
	if none, _ := ix.Unused("nope", t0.Add(100*time.Hour), 10); len(none) != 0 {
		t.Errorf("an unknown repo: %v", keysOf(none))
	}
	lru, err := ix.LRU(3)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{"files/requests/requests-2.0.whl", "files/acme-lib/acme_lib-1.0.whl", "files/requests/requests-2.1.whl"}
	if got := keysOf(lru); !reflect.DeepEqual(got, want) {
		t.Errorf("LRU = %v, want %v", got, want)
	}
}

func TestTotalsAndAggregates(t *testing.T) {
	ix := seed(t)
	total, err := ix.TotalSize()
	if err != nil || total != 53400 {
		t.Fatalf("TotalSize = %d, %v", total, err)
	}
	got, err := ix.Aggregates()
	if err != nil {
		t.Fatal(err)
	}
	want := []Aggregate{
		{Repo: "pypi", Bytes: 3400, Objects: 4, Packages: 2},
		{Repo: "tools", Bytes: 50000, Objects: 1, Packages: 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Aggregates = %+v", got)
	}
	empty := newIndex(t)
	if total, err := empty.TotalSize(); err != nil || total != 0 {
		t.Errorf("empty TotalSize = %d, %v", total, err)
	}
}

func TestNames(t *testing.T) {
	ix := seed(t)
	names, err := ix.Names("pypi")
	if err != nil || !reflect.DeepEqual(names, []string{"acme-lib", "requests"}) {
		t.Fatalf("Names = %v, %v", names, err)
	}
	if names, _ := ix.Names("tools"); len(names) != 0 {
		t.Errorf("raw has no names: %v", names)
	}
}

func TestList(t *testing.T) {
	ix := seed(t)
	all, err := ix.List("pypi", "", "", 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("all: %v, %v", keysOf(all), err)
	}
	if all[0].Upstream != "internal" {
		t.Errorf("rows are ordered by upstream, then key: %+v", all[0])
	}
	wheels, _ := ix.List("pypi", "pypi.org", "files/*.whl", 0)
	want := []string{"files/requests/requests-2.0.whl", "files/requests/requests-2.1.whl"}
	if got := keysOf(wheels); !reflect.DeepEqual(got, want) {
		t.Errorf("List = %v, want %v", got, want)
	}
	if one, _ := ix.List("pypi", "", "files/*", 1); len(one) != 1 {
		t.Errorf("limit: %v", keysOf(one))
	}
	if none, _ := ix.List("nope", "", "", 0); len(none) != 0 {
		t.Errorf("unknown repo: %v", keysOf(none))
	}
}

func TestSearch(t *testing.T) {
	ix := seed(t)
	found, err := ix.Search("node-V20", 10)
	if err != nil || len(found) != 1 || found[0].Repo != "tools" {
		t.Fatalf("by key, any case: %v, %v", keysOf(found), err)
	}
	found, _ = ix.Search("acme-lib", 10)
	if len(found) != 1 || found[0].Key != "files/acme-lib/acme_lib-1.0.whl" {
		t.Errorf("by name: %v", keysOf(found))
	}
	if found, _ := ix.Search("requests", 2); len(found) != 2 {
		t.Errorf("limit: %v", keysOf(found))
	}
	if found, _ := ix.Search("100%_nothing", 10); len(found) != 0 {
		t.Errorf("no wildcard characters: %v", keysOf(found))
	}
}

func TestTopPackages(t *testing.T) {
	ix := seed(t)
	top, err := ix.TopPackages("pypi", 10)
	if err != nil {
		t.Fatal(err)
	}
	// Page hits do not count: a download is a file.
	want := []NameHits{{Name: "requests", Hits: 10}, {Name: "acme-lib", Hits: 3}}
	if !reflect.DeepEqual(top, want) {
		t.Fatalf("TopPackages = %+v", top)
	}
	if one, _ := ix.TopPackages("pypi", 1); len(one) != 1 {
		t.Errorf("limit: %+v", one)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/index/`
Expected: FAIL to build with `ix.Unused undefined` and others.

- [ ] **Step 3: Write the implementation**

Create `internal/index/queries.go`:

```go
package index

import (
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/glob"
)

// sqlLimit turns "no limit" into what SQLite understands.
func sqlLimit(limit int) int {
	if limit <= 0 {
		return -1
	}
	return limit
}

// Unused returns the rows of one repo last read before the given time,
// oldest first. It takes a repo because unused_days is a per-repo setting
// (cleanup rule 1, spec §10).
func (ix *Index) Unused(repo string, before time.Time, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects WHERE repo = ? AND last_access < ?
		ORDER BY last_access, upstream, key LIMIT ?`, repo, before.Unix(), sqlLimit(limit))
}

// LRU returns the least recently read rows (cleanup rules 2 and 3).
func (ix *Index) LRU(limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		ORDER BY last_access, repo, upstream, key LIMIT ?`, sqlLimit(limit))
}

// TotalSize returns the bytes of every indexed object.
func (ix *Index) TotalSize() (int64, error) {
	var n int64
	if err := ix.r.QueryRow(`SELECT COALESCE(SUM(size), 0) FROM objects`).Scan(&n); err != nil {
		return 0, fmt.Errorf("index: %w", err)
	}
	return n, nil
}

// Aggregate is the store figures of one repo.
type Aggregate struct {
	Repo                     string
	Bytes, Objects, Packages int64
}

// Aggregates returns the figures of every repo that has objects, sorted by
// repo. Packages counts the distinct non-empty names.
func (ix *Index) Aggregates() ([]Aggregate, error) {
	rows, err := ix.r.Query(`SELECT repo, COALESCE(SUM(size), 0), COUNT(*), COUNT(DISTINCT NULLIF(name, ''))
		FROM objects GROUP BY repo ORDER BY repo`)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Aggregate
	for rows.Next() {
		var a Aggregate
		if err := rows.Scan(&a.Repo, &a.Bytes, &a.Objects, &a.Packages); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// Names returns the package names present in a repo, sorted. It backs the
// root of the simple index (spec §8.2).
func (ix *Index) Names(repo string) ([]string, error) {
	rows, err := ix.r.Query(`SELECT DISTINCT name FROM objects WHERE repo = ? AND name != '' ORDER BY name`, repo)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// List returns the rows of a repo whose key matches the glob, ordered by
// upstream and key. An empty upstream means all of them, an empty pattern
// matches everything, and limit <= 0 means no limit. The glob is applied
// here rather than in SQL, because SQLite's GLOB has more wildcards.
func (ix *Index) List(repo, upstream, pattern string, limit int) ([]Row, error) {
	rows, err := ix.r.Query(`SELECT `+rowColumns+` FROM objects
		WHERE repo = ? AND (? = '' OR upstream = ?) ORDER BY upstream, key`, repo, upstream, upstream)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		if pattern != "" && !glob.Match(pattern, r.Key) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, rows.Err()
}

// Search returns the rows whose key or name contains text, whatever the
// case. instr has no wildcards, so text needs no escaping.
func (ix *Index) Search(text string, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		WHERE instr(lower(key), lower(?)) > 0 OR instr(lower(name), lower(?)) > 0
		ORDER BY repo, upstream, key LIMIT ?`, text, text, sqlLimit(limit))
}

// NameHits is the number of file downloads of one package.
type NameHits struct {
	Name string
	Hits int64
}

// TopPackages returns the n most downloaded packages of a repo. Only files
// count: a page view is not a download.
func (ix *Index) TopPackages(repo string, n int) ([]NameHits, error) {
	rows, err := ix.r.Query(`SELECT name, SUM(hits) AS h FROM objects
		WHERE repo = ? AND kind = 'file' AND name != ''
		GROUP BY name HAVING h > 0 ORDER BY h DESC, name LIMIT ?`, repo, sqlLimit(n))
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []NameHits
	for rows.Next() {
		var nh NameHits
		if err := rows.Scan(&nh.Name, &nh.Hits); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, nh)
	}
	return out, rows.Err()
}
```

- [ ] **Step 4: Run the tests**

Run: `go test -race ./internal/index/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/index
git commit -m "feat(index): queries for cleanup, listing, search and the dashboard"
```

---

### Task 15: Hourly statistics

Request counters are flushed into one row per repo and hour, and into an all-time row (spec §9.1, §9.2). Hour 0 is the all-time row.

**Files:**
- Create: `internal/index/stats.go`
- Test: `internal/index/stats_test.go`

**Interfaces:**
- Consumes: `Index` (Task 12).
- Produces:
  - `type Counters struct{ ClientRequests, Hits, Misses, Stale, NotFound, Passthrough, Denied, Errors, UpstreamRequests, UpstreamErrors, BytesFromCache, BytesFromUpstream, BytesFetched int64 }`, `(*Counters).Add(o Counters)`
  - `HourOf(t time.Time) int64` — the Unix hour
  - `(*Index).AddStats(hour int64, deltas map[string]Counters) error` — adds each repo's delta to the row of that hour and to the all-time row, in one transaction
  - `(*Index).HourlyStats(repo string, fromHour, toHour int64) (map[int64]Counters, error)` — both bounds included
  - `(*Index).WindowStats(repo string, fromHour int64) (Counters, error)` — the sum of the hourly rows from `fromHour` on
  - `(*Index).Totals(repo string) (Counters, error)` — the all-time row
  - `(*Index).PruneStats(beforeHour int64) error` — never touches the all-time row

- [ ] **Step 1: Write the failing tests**

Create `internal/index/stats_test.go`:

```go
package index

import (
	"reflect"
	"testing"
	"time"
)

func TestHourOf(t *testing.T) {
	if got := HourOf(time.Unix(3600*500+59, 0)); got != 500 {
		t.Fatalf("HourOf = %d", got)
	}
}

func TestCountersAdd(t *testing.T) {
	a := Counters{ClientRequests: 1, Hits: 2, BytesFetched: 3}
	a.Add(Counters{ClientRequests: 10, Misses: 5, BytesFetched: 30})
	want := Counters{ClientRequests: 11, Hits: 2, Misses: 5, BytesFetched: 33}
	if a != want {
		t.Fatalf("got %+v", a)
	}
}

func TestAddStatsAccumulates(t *testing.T) {
	ix := newIndex(t)
	full := Counters{
		ClientRequests: 1, Hits: 2, Misses: 3, Stale: 4, NotFound: 5, Passthrough: 6, Denied: 7,
		Errors: 8, UpstreamRequests: 9, UpstreamErrors: 10, BytesFromCache: 11, BytesFromUpstream: 12, BytesFetched: 13,
	}
	if err := ix.AddStats(500, map[string]Counters{"pypi": full, "tools": {Hits: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := ix.AddStats(500, map[string]Counters{"pypi": full}); err != nil {
		t.Fatal(err)
	}
	if err := ix.AddStats(501, map[string]Counters{"pypi": {Hits: 100}}); err != nil {
		t.Fatal(err)
	}

	double := full
	double.Add(full)
	hourly, err := ix.HourlyStats("pypi", 500, 501)
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]Counters{500: double, 501: {Hits: 100}}
	if !reflect.DeepEqual(hourly, want) {
		t.Fatalf("HourlyStats = %+v", hourly)
	}
	if only, _ := ix.HourlyStats("pypi", 501, 600); len(only) != 1 {
		t.Errorf("bounds: %+v", only)
	}

	total := double
	total.Add(Counters{Hits: 100})
	if got, err := ix.Totals("pypi"); err != nil || got != total {
		t.Errorf("Totals = %+v, %v", got, err)
	}
	if got, err := ix.WindowStats("pypi", 500); err != nil || got != total {
		t.Errorf("WindowStats(500) = %+v, %v", got, err)
	}
	if got, _ := ix.WindowStats("pypi", 501); got != (Counters{Hits: 100}) {
		t.Errorf("WindowStats(501) = %+v", got)
	}
	if got, err := ix.Totals("unknown"); err != nil || got != (Counters{}) {
		t.Errorf("Totals of an unknown repo = %+v, %v", got, err)
	}
	if got, err := ix.WindowStats("unknown", 0); err != nil || got != (Counters{}) {
		t.Errorf("WindowStats of an unknown repo = %+v, %v", got, err)
	}
}

func TestAddStatsRefusesHourZero(t *testing.T) {
	ix := newIndex(t)
	if err := ix.AddStats(0, map[string]Counters{"pypi": {Hits: 1}}); err == nil {
		t.Fatal("hour 0 is the all-time row: want an error")
	}
}

func TestPruneStatsKeepsTheAllTimeRow(t *testing.T) {
	ix := newIndex(t)
	ix.AddStats(100, map[string]Counters{"pypi": {Hits: 1}})
	ix.AddStats(200, map[string]Counters{"pypi": {Hits: 2}})
	if err := ix.PruneStats(150); err != nil {
		t.Fatal(err)
	}
	hourly, _ := ix.HourlyStats("pypi", 1, 1000)
	if len(hourly) != 1 || hourly[200].Hits != 2 {
		t.Errorf("after prune: %+v", hourly)
	}
	if total, _ := ix.Totals("pypi"); total.Hits != 3 {
		t.Errorf("the all-time row must keep everything: %+v", total)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/index/`
Expected: FAIL to build with `undefined: Counters`.

- [ ] **Step 3: Write the implementation**

Create `internal/index/stats.go`:

```go
package index

import (
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Counters is what one repo counted during a period (spec §6.8, §9.1).
type Counters struct {
	ClientRequests, Hits, Misses, Stale, NotFound, Passthrough, Denied, Errors int64
	UpstreamRequests, UpstreamErrors                                           int64
	BytesFromCache, BytesFromUpstream, BytesFetched                            int64
}

// statColumns are the columns of the stats table, in the order of fields.
var statColumns = []string{
	"client_requests", "hits", "misses", "stale", "notfound", "passthrough", "denied", "errors",
	"upstream_requests", "upstream_errors", "bytes_from_cache", "bytes_from_upstream", "bytes_fetched",
}

// fields returns pointers to the counters, in the order of statColumns.
func (c *Counters) fields() []*int64 {
	return []*int64{
		&c.ClientRequests, &c.Hits, &c.Misses, &c.Stale, &c.NotFound, &c.Passthrough, &c.Denied, &c.Errors,
		&c.UpstreamRequests, &c.UpstreamErrors, &c.BytesFromCache, &c.BytesFromUpstream, &c.BytesFetched,
	}
}

// Add adds o to c.
func (c *Counters) Add(o Counters) {
	theirs := o.fields()
	for i, mine := range c.fields() {
		*mine += *theirs[i]
	}
}

// scanDest returns the Scan destinations for the stat columns.
func (c *Counters) scanDest() []any {
	dest := make([]any, 0, len(statColumns))
	for _, p := range c.fields() {
		dest = append(dest, p)
	}
	return dest
}

// allTime is the hour of the all-time row.
const allTime = 0

// HourOf returns the Unix hour of t.
func HourOf(t time.Time) int64 { return t.Unix() / 3600 }

var (
	addStatsSQL = func() string {
		sets := make([]string, len(statColumns))
		for i, c := range statColumns {
			sets[i] = c + " = " + c + " + excluded." + c
		}
		return "INSERT INTO stats (repo, hour, " + strings.Join(statColumns, ", ") + ") VALUES (?, ?" +
			strings.Repeat(", ?", len(statColumns)) + ") ON CONFLICT (repo, hour) DO UPDATE SET " + strings.Join(sets, ", ")
	}()
	sumStatsSQL = func() string {
		sums := make([]string, len(statColumns))
		for i, c := range statColumns {
			sums[i] = "COALESCE(SUM(" + c + "), 0)"
		}
		return "SELECT " + strings.Join(sums, ", ") + " FROM stats WHERE repo = ? AND hour >= ? AND hour > 0"
	}()
)

// AddStats adds each repo's delta to the row of the hour and to the
// all-time row, in one transaction.
func (ix *Index) AddStats(hour int64, deltas map[string]Counters) error {
	if hour <= allTime {
		return fmt.Errorf("index: stats: hour %d is reserved", hour)
	}
	repos := make([]string, 0, len(deltas))
	for repo := range deltas {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	tx, err := ix.w.Begin()
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(addStatsSQL)
	if err != nil {
		return fmt.Errorf("index: %w", err)
	}
	defer stmt.Close()
	for _, repo := range repos {
		delta := deltas[repo]
		for _, h := range []int64{hour, allTime} {
			args := []any{repo, h}
			for _, p := range delta.fields() {
				args = append(args, *p)
			}
			if _, err := stmt.Exec(args...); err != nil {
				return fmt.Errorf("index: stats of %s: %w", repo, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("index: %w", err)
	}
	return nil
}

// HourlyStats returns the rows of a repo from fromHour to toHour, both
// included. The all-time row is never part of the result.
func (ix *Index) HourlyStats(repo string, fromHour, toHour int64) (map[int64]Counters, error) {
	rows, err := ix.r.Query("SELECT hour, "+strings.Join(statColumns, ", ")+
		" FROM stats WHERE repo = ? AND hour >= ? AND hour <= ? AND hour > 0", repo, fromHour, toHour)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	out := map[int64]Counters{}
	for rows.Next() {
		var hour int64
		var c Counters
		if err := rows.Scan(append([]any{&hour}, c.scanDest()...)...); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out[hour] = c
	}
	return out, rows.Err()
}

// WindowStats returns the sum of the hourly rows of a repo from fromHour on.
func (ix *Index) WindowStats(repo string, fromHour int64) (Counters, error) {
	var c Counters
	if err := ix.r.QueryRow(sumStatsSQL, repo, fromHour).Scan(c.scanDest()...); err != nil {
		return Counters{}, fmt.Errorf("index: %w", err)
	}
	return c, nil
}

// Totals returns the all-time row of a repo.
func (ix *Index) Totals(repo string) (Counters, error) {
	var c Counters
	err := ix.r.QueryRow("SELECT "+strings.Join(statColumns, ", ")+" FROM stats WHERE repo = ? AND hour = 0", repo).
		Scan(c.scanDest()...)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Counters{}, fmt.Errorf("index: %w", err)
	}
	return c, nil
}

// PruneStats deletes the hourly rows before the given hour. The all-time
// row stays.
func (ix *Index) PruneStats(beforeHour int64) error {
	if _, err := ix.w.Exec(`DELETE FROM stats WHERE hour > 0 AND hour < ?`, beforeHour); err != nil {
		return fmt.Errorf("index: prune stats: %w", err)
	}
	return nil
}
```

- [ ] **Step 4: Run the tests**

Run: `go test -race ./internal/index/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/index
git commit -m "feat(index): hourly and all-time statistics per repo"
```

---

### Task 16: Rebuild, and the offline `index rebuild` command

`Rebuild` walks the store and upserts a row per complete object, with `last_access` set to now so that nothing is evicted early (spec §9.3). It never deletes: rows of vanished objects are the reconcile worker's job (Plan D). Serving continues during a rebuild, so commits may upsert rows at the same time; both writes are idempotent.

**Files:**
- Create: `internal/index/rebuild.go`
- Create: `cmd/kissmirror/index_cmd.go`
- Test: `internal/index/rebuild_test.go`, `cmd/kissmirror/index_cmd_test.go`

**Interfaces:**
- Consumes: `store.Store`, `store.OpenFS`, `store.Meta` (Tasks 8 to 11); `Index`, `Replaced`, `RowFromMeta`, `upsertAll`, `Reset` (Tasks 12 and 13); `register` (Task 1). The command reports on stderr when `Open` had to replace an unreadable index.
- Produces: `(*Index).Rebuild(ctx context.Context, st store.Store, now time.Time) (int, error)` — returns the number of objects indexed and marks the index ready; the command `kissmirror index rebuild --data dir [--allow-case-insensitive-fs]` (exit 0 on success, 1 on failure, 2 on a usage error).

- [ ] **Step 1: Write the failing tests**

Create `internal/index/rebuild_test.go`:

```go
package index

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

func newStore(t *testing.T) *store.FS {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func putObject(t *testing.T, st *store.FS, id store.ID, kind store.Kind, name, body string) {
	t.Helper()
	tmp, err := st.TempFile()
	if err != nil {
		t.Fatal(err)
	}
	tmp.WriteString(body)
	sum := sha256.Sum256([]byte(body))
	m := &store.Meta{
		Kind: kind, Name: name, URL: "https://up.example/" + id.Key, Size: int64(len(body)),
		SHA256: hex.EncodeToString(sum[:]), ContentType: "application/octet-stream",
		FetchedAt: time.Now(), CheckedAt: time.Now(),
	}
	if err := st.Commit(context.Background(), id, tmp, m); err != nil {
		t.Fatal(err)
	}
}

func TestRebuild(t *testing.T) {
	st := newStore(t)
	ix := newIndex(t)
	file := store.ID{Repo: "pypi", Upstream: "pypi.org", Key: "files/pkg/pkg-1.0.whl"}
	putObject(t, st, file, store.KindFile, "pkg", "wheel")
	putObject(t, st, store.ID{Repo: "pypi", Upstream: "pypi.org", Key: "simple/pkg/page"}, store.KindPage, "pkg", "<html>")
	broken := store.ID{Repo: "tools", Upstream: "up", Key: "broken"}
	putObject(t, st, broken, store.KindRaw, "", "abc")
	os.Remove(filepath.Join(st.Root(), "objects", "tools", "up", "broken"))

	// A row that is already there keeps its hits.
	mustUpsert(t, ix, row(file.Repo, file.Upstream, file.Key, "file", "pkg", 5, t0))
	ix.ApplyAccess([]Access{{Repo: file.Repo, Upstream: file.Upstream, Key: file.Key, At: t0, Hits: 7}})

	now := t0.Add(24 * time.Hour)
	n, err := ix.Rebuild(context.Background(), st, now)
	if err != nil || n != 2 {
		t.Fatalf("Rebuild = %d, %v", n, err)
	}
	if !ix.Ready() {
		t.Error("the index must be ready after a rebuild")
	}
	got, ok, _ := ix.Get(file.Repo, file.Upstream, file.Key)
	if !ok || got.Hits != 7 || !got.LastAccess.Equal(now) || got.Kind != "file" || got.Name != "pkg" || got.Size != 5 {
		t.Errorf("file row: %+v", got)
	}
	if _, ok, _ := ix.Get(broken.Repo, broken.Upstream, broken.Key); ok {
		t.Error("an object without bytes must not be indexed")
	}
}

func TestRebuildInBatches(t *testing.T) {
	old := rebuildBatch
	rebuildBatch = 2
	t.Cleanup(func() { rebuildBatch = old })

	st := newStore(t)
	ix := newIndex(t)
	for i := 0; i < 5; i++ {
		putObject(t, st, store.ID{Repo: "tools", Upstream: "up", Key: fmt.Sprintf("f%d", i)}, store.KindRaw, "", "abc")
	}
	n, err := ix.Rebuild(context.Background(), st, t0)
	if err != nil || n != 5 || tableCount(t, ix, "objects") != 5 {
		t.Fatalf("Rebuild = %d, %v, rows %d", n, err, tableCount(t, ix, "objects"))
	}
}

func TestRebuildCancelled(t *testing.T) {
	st := newStore(t)
	ix := newIndex(t)
	putObject(t, st, store.ID{Repo: "tools", Upstream: "up", Key: "f"}, store.KindRaw, "", "abc")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ix.Rebuild(ctx, st, t0); err == nil {
		t.Fatal("want an error")
	}
	if ix.Ready() {
		t.Error("a cancelled rebuild must leave the index not ready")
	}
}
```

Create `cmd/kissmirror/index_cmd_test.go`:

```go
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

func seedDataDir(t *testing.T, keys ...string) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, key := range keys {
		tmp, _ := st.TempFile()
		tmp.WriteString("abc")
		sum := sha256.Sum256([]byte("abc"))
		m := &store.Meta{
			Kind: store.KindRaw, URL: "https://up.example/" + key, Size: 3, SHA256: hex.EncodeToString(sum[:]),
			ContentType: "text/plain", FetchedAt: time.Now(), CheckedAt: time.Now(),
		}
		if err := st.Commit(context.Background(), store.ID{Repo: "tools", Upstream: "up", Key: key}, tmp, m); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestIndexRebuild(t *testing.T) {
	dir := seedDataDir(t, "a", "b/c")
	// History must survive an offline rebuild.
	ix, err := index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	ix.AddStats(500, map[string]index.Counters{"tools": {Hits: 9}})
	ix.Close()

	code, out, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || out != "indexed 2 objects\n" {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
	ix, err = index.Open(filepath.Join(dir, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	if !ix.Ready() {
		t.Error("the rebuilt index must be ready when it is opened again")
	}
	if _, ok, _ := ix.Get("tools", "up", "b/c"); !ok {
		t.Error("b/c is not indexed")
	}
	if total, _ := ix.Totals("tools"); total.Hits != 9 {
		t.Errorf("the statistics were lost: %+v", total)
	}
}

func TestIndexRebuildReportsAReplacedIndex(t *testing.T) {
	dir := seedDataDir(t, "a")
	garbage := []byte("this is not a database, it is a sentence that is long enough to look like one")
	if err := os.WriteFile(filepath.Join(dir, index.FileName), garbage, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 0 || out != "indexed 1 objects\n" || !strings.Contains(errs, "was replaced") {
		t.Fatalf("code %d, out %q, stderr %q", code, out, errs)
	}
}

func TestIndexRebuildRefusesARunningStore(t *testing.T) {
	dir := seedDataDir(t, "a")
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	code, _, errs := runCLI("index", "rebuild", "--data", dir, "--allow-case-insensitive-fs")
	if code != 1 || !strings.Contains(errs, "in use") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestIndexRebuildRefusesAnotherDirectory(t *testing.T) {
	code, _, errs := runCLI("index", "rebuild", "--data", t.TempDir())
	if code != 1 || !strings.Contains(errs, "not a KissMirror data directory") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestIndexUsage(t *testing.T) {
	for _, args := range [][]string{{"index"}, {"index", "frob"}, {"index", "rebuild"}, {"index", "rebuild", "--data", "x", "extra"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/index/ ./cmd/kissmirror/`
Expected: FAIL to build with `ix.Rebuild undefined` and `undefined: rebuildBatch`; the command tests fail with `unknown command "index"`.

- [ ] **Step 3: Write the implementation**

Create `internal/index/rebuild.go`:

```go
package index

import (
	"context"
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/store"
)

// rebuildBatch is the number of rows per transaction. Tests lower it.
var rebuildBatch = 1000

// Rebuild walks the store and upserts one row per complete, described
// object, with last_access set to now so that nothing is evicted early
// (spec §9.3). Rows that are already there keep their hits. It marks the
// index ready, in the database, and returns the number of objects indexed.
//
// Rebuild never deletes. Serving continues during a rebuild, and a commit
// that upserts the same row at the same time is harmless. A delete or a
// purge during a rebuild is not: the walk may have read the sidecar just
// before it went, and the row it then writes describes an object that is
// gone. Such a ghost row lives until reconcile removes it (Plan D).
func (ix *Index) Rebuild(ctx context.Context, st store.Store, now time.Time) (int, error) {
	batch := make([]Row, 0, rebuildBatch)
	n := 0
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := ix.upsertAll(batch); err != nil {
			return err
		}
		n += len(batch)
		batch = batch[:0]
		return nil
	}
	err := st.Walk(ctx, func(m *store.Meta) error {
		batch = append(batch, RowFromMeta(m, now))
		if len(batch) >= rebuildBatch {
			return flush()
		}
		return nil
	})
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		err = flush()
	}
	if err != nil {
		return n, fmt.Errorf("index: rebuild: %w", err)
	}
	// Completion is written only here, at the successful end.
	if err := setComplete(ix.w, 1); err != nil {
		return n, fmt.Errorf("index: rebuild: %w", err)
	}
	ix.ready.Store(true)
	return n, nil
}
```

Create `cmd/kissmirror/index_cmd.go`:

```go
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

func init() {
	register("index", "rebuild the index offline", runIndex)
}

func runIndex(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror index rebuild --data dir [--allow-case-insensitive-fs]"
	if len(args) == 0 || args[0] != "rebuild" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("index rebuild", flag.ContinueOnError)
	fs.SetOutput(stderr)
	data := fs.String("data", "", "data directory")
	allow := fs.Bool("allow-case-insensitive-fs", false, "accept a case-insensitive filesystem (development only)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *data == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := rebuildIndex(*data, *allow, stdout, stderr); err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	return 0
}

// rebuildIndex empties the objects table and fills it again from the store.
// The statistics are kept. The store's lock makes sure no server is running.
func rebuildIndex(dir string, allowCaseInsensitive bool, stdout, stderr io.Writer) error {
	if _, err := os.Stat(filepath.Join(dir, "kissmirror.json")); err != nil {
		return fmt.Errorf("%s is not a KissMirror data directory (no kissmirror.json)", dir)
	}
	st, err := store.OpenFS(dir, store.FSOptions{AllowCaseInsensitive: allowCaseInsensitive})
	if err != nil {
		return err
	}
	defer st.Close()
	ix, err := index.Open(filepath.Join(st.Root(), index.FileName))
	if err != nil {
		return err
	}
	defer ix.Close()
	if err := ix.Replaced(); err != nil {
		fmt.Fprintf(stderr, "kissmirror: the index file could not be read and was replaced; its statistics are lost: %v\n", err)
	}
	if err := ix.Reset(); err != nil {
		return err
	}
	n, err := ix.Rebuild(context.Background(), st, time.Now())
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "indexed %d objects\n", n)
	return nil
}
```

- [ ] **Step 4: Run every test, the vet target and the build**

Run: `make vet && make test && make build && go mod tidy && git diff --exit-code go.mod go.sum`
Expected: all PASS; `go mod tidy` changes nothing.

- [ ] **Step 5: Try it by hand**

Run:

```bash
./bin/kissmirror index rebuild --data /tmp/not-a-data-dir
```

Expected: `kissmirror: /tmp/not-a-data-dir is not a KissMirror data directory (no kissmirror.json)` and exit code 1.

- [ ] **Step 6: Commit**

```bash
git add internal/index cmd/kissmirror go.mod go.sum
git commit -m "feat(index): rebuild from the store; offline index rebuild command"
```

---

## Amendments after the final whole-branch review

The final review of the branch (no Critical finding, seven Important ones) led to one fix wave. **Every code block of
this plan was then synchronised with the repository**, so the blocks above already contain these changes; this section
records what changed and why, because the task texts above were written before it.

| Finding | Ruling implemented |
|---|---|
| An interrupted rebuild left the index "ready" for good | Completion is persisted as a second `schema` row, `objects_complete` (0 or 1). `Ready()` is true only when the `objects` table was kept and that row is 1. `Rebuild` writes 1 at its successful end, `Reset` and the (re)creation of the table write 0. An index reopened at 0 keeps its rows and is not ready. |
| `unused_days` (spec §5.3, §10, added by the HA design after this plan was written) | `cleanup.unused_days` defaults to 90; a repo can override it (`0` keeps forever); `config.Repo.UnusedDays` is the resolved value; `index.Unused(repo, before, limit)` filters by repo, backed by an index on `(repo, last_access)`. |
| `OpenFS` adopted any directory and emptied whatever `tmp` it found | Order: create the root (0750) → lock → format check → sub-directories → clean `tmp` → case probe. Without `kissmirror.json` only an empty directory is accepted (`.lock` and `lost+found` allowed). `tmp` must be a real directory; cleaning it removes only the store's own `dl-*` and `meta-*` regular files. The format file is written atomically. |
| A YAML null erased the defaults under it (`cleanup:` alone switched the disk protection off) | In the merge a null never overrides an existing value. A null for a new key is still appended, so an empty new repo still fails with "empty definition". |
| A closed set of kinds on decode made an older binary delete what a newer one wrote | `DecodeMeta` accepts any well-formed kind (`^[a-z][a-z0-9_-]{0,31}$`); `Encode` stays strict. A sidecar rewritten by an older version loses the fields that version does not know, so a field that must survive needs a `v` bump. |
| `Each` invited a pattern that grows the WAL without bound | `journal_size_limit` of 64 MiB in the DSN, idle reader connections kept, the DSN path escaped. `Each`'s callback must be quick and must not write in bulk: Plan D's reconcile pages by key. |
| `config.Auth` printed its secret through `fmt` and `slog` | `Auth` has redacting `String`, `GoString` and `LogValue`. |

Folded in because they define a long-lived format, a frozen name or an interface that later plans consume: every
Unicode control character is refused in keys; `sha256` is lower-case hex only; the repo name `v2` is reserved (Docker
clients need `/v2/` at the root of the host); an invalid repo name is reported as `repos.<name>: …`; the proxy URL is
never echoed in an error, `ca_file` must hold a PEM certificate, `listen` and `admin_listen` must be listen addresses;
`file_hosts: []` over a preset survives `Show`; a zero `checked_at` is never fresh, even with `ttl: forever`, so that
`admin invalidate` works everywhere; `Store.RemoveOrphan` and `Store.DiskUsage` take a context, and `DiskUsage`
returns `Usage{FreeBytes, TotalBytes, FreeInodes, TotalInodes}`; the `Makefile` has the `e2e-quick` placeholder.

Create `internal/config/config_test.go`:

```go
package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// authFixture resolves a configuration whose first upstream holds a
// basic-auth secret read from the environment.
func authFixture(t *testing.T) *Config {
	t.Helper()
	cfg, err := loadString(t, companyFile, map[string]string{"NEXUS_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestAuthNeverPrintsItsSecret(t *testing.T) {
	cfg := authFixture(t)
	up := cfg.Repo("pypi").Upstreams[0]
	a := up.Auth
	printed := []string{
		fmt.Sprintf("%v", a), fmt.Sprintf("%+v", a), fmt.Sprintf("%#v", a), fmt.Sprintf("%s", a),
		fmt.Sprintf("%v", *a), fmt.Sprintf("%+v", *a), fmt.Sprintf("%#v", *a), fmt.Sprintf("%s", *a),
		fmt.Sprintf("%v", up), fmt.Sprintf("%+v", *up), fmt.Sprintf("%#v", *up),
		fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", *cfg),
	}
	for _, s := range printed {
		if strings.Contains(s, "s3cret") {
			t.Errorf("a secret was printed: %s", s)
		}
	}
	// Where the credential comes from must stay visible.
	for _, s := range []string{fmt.Sprintf("%v", a), fmt.Sprintf("%#v", *a)} {
		if !strings.Contains(s, "ci") || !strings.Contains(s, "NEXUS_PASSWORD") {
			t.Errorf("%q does not say where the credential comes from", s)
		}
	}
	// Token auth names its variable too, and an empty Auth says so.
	if got := fmt.Sprintf("%v", Auth{TokenEnv: "TOKEN_VAR", token: "t-1"}); !strings.Contains(got, "TOKEN_VAR") || strings.Contains(got, "t-1") {
		t.Errorf("token auth: %q", got)
	}
	if got := fmt.Sprintf("%v", Auth{}); got == "" {
		t.Error("an empty Auth must still print something")
	}
}

func TestAuthNeverLogsItsSecret(t *testing.T) {
	a := authFixture(t).Repo("pypi").Upstreams[0].Auth
	handlers := map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	}
	for name, newHandler := range handlers {
		var b bytes.Buffer
		slog.New(newHandler(&b)).Info("upstream", "auth", a, "value", *a)
		out := b.String()
		if strings.Contains(out, "s3cret") {
			t.Errorf("the %s handler logged the secret: %s", name, out)
		}
		if !strings.Contains(out, "NEXUS_PASSWORD") {
			t.Errorf("the %s handler lost the variable name: %s", name, out)
		}
	}
}
```

### Requirements this review places on the later plans

- **Plan B (engine):** one critical section per key covering `Commit`, `PutMeta` and every `Delete` (cleanup, purge and the 404 path included), because the store orders renames against pruning but not same-key operations against each other, and `Commit`'s rollback removes the sidecar unconditionally. `Open`'s `ErrNotFound` is transient during a replacement: after joining a fill, or finding none, `Open` again before downloading. Add `egress.proxy_auth` (env or file) and refuse credentials inside `egress.proxy`, as upstream URLs already do.
- **Plan C (server):** decide what `serve` does when `index.Open` fails for a reason other than an unreadable file (start without an index and retry, or refuse to start). `make bench` includes a large cleanup running against commits (`FS.mu` is one lock). `Names` and `TopPackages` are reachable from the anonymous listener: cache them.
- **Plan D (workers, admin):** reconcile pages by key, reports unreadable and newer sidecars as events, skips and counts directory-level walk errors, and turns a failed rebuild into an event plus a retry. `Orphan` carries its `ModTime` and `RemoveOrphan` refuses when it changed. Purge and invalidate refuse, or fall back to `Walk`, while the index is not ready. Cleanup drops rows whose object is gone and makes progress when a `Delete` fails. An offline `restamp`/`verify` command repairs modification times from the sidecars; the operator documentation names backup tools that keep nanosecond times (`tar --format=posix`, `rsync -a`, `cp -a`).

## Done criteria for Plan A

- `make vet`, `make test` and `make fuzz` pass on Linux and on macOS.
- `make build` produces a static `bin/kissmirror` with `CGO_ENABLED=0`.
- `kissmirror version`, `kissmirror config check|show [--data dir] [file]` and `kissmirror index rebuild --data dir` behave as their tests describe.
- `config.Load` with no file and a data directory returns the built-in `pypi` repo with the `pypi.org` preset; the company file of spec §5.3 loads; every failure of spec §5.4 is refused with a message that names the field; `Show` never prints a secret and its output loads back to the same configuration.
- A store object exists only if it is complete, described by its sidecar and stamped with its sidecar's `fetched_at`; a conflict of paths returns `store.ErrConflict`; young orphans are left alone.
- Deleting `index.sqlite`, or changing the version of `objects`, gives an index that is not ready and that `Rebuild` fills again; the statistics survive a rebuild and a change of the `objects` version.

## What the later plans build on

| Plan | Uses from Plan A |
|---|---|
| B (metrics, upstream client, cache engine) | `config.Upstream`, `config.Egress`, `config.TTL.Fresh`, `glob.MatchAny` for pins and deny lists; `store.Store` (`Open`, `Stat`, `TempFile`, `Commit`, `PutMeta`, `Delete`, `ErrNotFound`, `ErrConflict`); `index.Upsert`, `index.Delete`, `index.RowFromMeta` |
| C (formats, server, `serve`) | `config.Config`, `config.Repo`; `index.Names` for the root of the simple index; `register` for the `serve` command |
| D (workers, admin, dashboard) | `index.ApplyAccess`, `AddStats`, `HourlyStats`, `WindowStats`, `Totals`, `PruneStats`, `Unused`, `LRU`, `TotalSize`, `Aggregates`, `TopPackages`, `List`, `Search`, `Each`, `Ready`; `store.Orphans`, `RemoveOrphan`, `OrphanGrace`, `DiskUsage`; `config.Cleanup`, `config.MinFree.Threshold` |




