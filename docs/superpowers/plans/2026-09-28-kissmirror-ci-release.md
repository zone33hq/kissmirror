# CI and Release Pipeline Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** GitHub Actions CI with a pull-request verdict in about fifteen minutes, an `edge` image from every green `main`, and a tag that releases Linux amd64/arm64 archives, `.deb`/`.rpm` packages and a multi-arch ghcr image, signed once the repository is public and verified after publishing.

**Architecture:** Every job calls a `make` target, so CI and a laptop run the same thing. GoReleaser (pinned v2.18.2) builds binaries, archives, packages, SBOMs and the release image from one `.goreleaser.yaml`; the edge image is `docker buildx` over the same binaries and the same `Dockerfile.release`. Signing and attestations are explicit workflow steps that run only when the repository is public. The client matrix pulls its rows' images through the public demo instance when its host and token are configured.

**Tech Stack:** GitHub Actions, GoReleaser v2.18.2 (nfpm inside), syft v1.52.0, cosign v3.1.3, actionlint v1.7.12, shellcheck, Renovate, Docker buildx, POSIX sh, Go 1.26.

**Spec:** `docs/superpowers/specs/2026-09-28-kissmirror-ci-release-design.md` (approved 2026-09-28).

**How this plan was made:** code first. Every file below was written and run in a scratch copy of `main` (e4afc41 + the spec, 9c4f71b) before this document was assembled from it: the rename built and vetted on every tag; the fuzz check failed on the old hand-kept list and passed on the derived one; the harness pulled quick rows and a build row's `FROM` base through a real KissMirror container; `goreleaser check` and a full snapshot passed; the snapshot image ran, served an HTTPS upstream and wrote its volume; the packages passed `packaging/test.sh` in Debian 12, Ubuntu 24.04, Rocky 9 and Amazon Linux 2023; two snapshot builds with touched files gave identical archive, package and binary checksums; the multi-arch edge image built; the release gate refused every bad case against a throwaway repository; actionlint (with shellcheck) and shellcheck passed; Renovate's validator accepted `renovate.json`, whose patterns cover all 210 digests of the matrix; `make vet`, `make test` and `make e2e-quick` passed on the result. Execution is transcription: write each file exactly as given.

## Global Constraints

- Base: `main` at or after 9c4f71b (Plan R merged, e4afc41). `README.md` exists at the repository root: the README step comes before this plan, and the archives ship it (Task 4). If it does not exist, stop and say so.
- Module path after Task 1: `github.com/zone33hq/kissmirror`. `docs/superpowers/` is history and keeps the old path; binary files (the RPM fixtures) keep it too.
- Pinned versions, one place each: `GORELEASER_VERSION = v2.18.2`, `ACTIONLINT_VERSION = v1.7.12` (Makefile); `GORELEASER_VERSION: v2.18.2`, `SYFT_VERSION: v1.52.0`, `COSIGN_VERSION: v3.1.3` (workflow `env:`). Actions are pinned by the commit SHAs written in Task 7, with the version in a comment.
- Platforms: `linux/amd64` and `linux/arm64` only. Image: `ghcr.io/zone33hq/kissmirror` only.
- Signing, attestations, `unit-arm64` and arm64 verification run only when `github.event.repository.private` is false; the nightly schedule only when the repository API says it is public.
- The only secrets: `KISSMIRROR_CI_TOKEN`, `DOCKERHUB_TOKEN` (read-only pulls). Variables: `KISSMIRROR_CI_MIRROR`, `DOCKERHUB_USERNAME`. Publishing uses `GITHUB_TOKEN`.
- Shell scripts are POSIX `sh`, pass `shellcheck -x -s sh`, and use tabs like the existing scripts.
- Commits: `type(scope): why`, signed off (`git commit -s`), author `Jonathan <jonathan@zone33.fr>`, ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Never use `git stash` in this repository: its stash is shared with other worktrees and sessions. Set work aside with a commit.

## Rulings (where this plan refines the spec)

1. **The fuzz list is derived, not checked** (spec §3.1, criterion 2). `FUZZ_TARGETS` is computed from the source, so a new `Fuzz` function runs without editing the Makefile; `test/repo` checks the derivation against `go/parser`. The three targets never run (`apt:FuzzDecompressXZ`, `oci:FuzzKeysNeverNest`, `oci:FuzzParseRoute`) run from Task 2 on.
2. **The edge image is `make edge-image`**: GoReleaser builds the binaries (`build --snapshot`) and `docker buildx` pushes one multi-arch image from `Dockerfile.release`. GoReleaser's snapshot mode never pushes images (spec §4.5 said "the same GoReleaser configuration in snapshot mode").
3. **No `sha-*` cleanup** (spec §4.5). Deleting ghcr package versions also deletes the untagged per-platform manifests that tagged multi-arch images point to, which breaks them; storage of public ghcr packages is free. Revisit if the list becomes a problem.
4. **Signing is workflow steps** (`cosign`, `attest-build-provenance`), not GoReleaser's `signs`, which cannot be switched on by the repository's visibility. The image SBOM is BuildKit's attestation (`sbom: true`, `--sbom=true`), attached to the image in the registry.
5. **An `-rc` takes its notes from `## [Unreleased]`**, since its version is not final (spec §4.4 named only `## [X.Y.Z]`).
6. **The DCO check is the `dco` job alone**; no DCO app at launch (spec §7.2 item 4 listed both).
7. **The packages depend on `passwd` (deb) and `shadow-utils` (rpm)**, which provide the `groupadd` and `useradd` of the preinstall script.
8. **On the demo instance Docker Hub images take the bare form** (`<host>/library/python`): with `docker` as the default oci repo, `<host>/docker/…` names Docker Hub's `docker/` namespace (the oci guides' pitfall). Other registries take their repo prefix (`ghcr/`, `quay/`, `redhat/`, `cgr/`).
9. **Verification runs natively on each architecture's runner** (amd64 always, arm64 when public) instead of under emulation.
10. **The nightly workflow asks the API whether the repository is private**: a scheduled run's event carries no repository.
11. **A snapshot's version comes from `packaging/version.sh`**: `git describe --tags` without its `v`, or `0.0.0-<short commit>` before the first tag, because a package version must start with a digit.
12. **The unit's `ExecStart` keeps `--data /var/lib/kissmirror`** beside `--config` (spec §5.2 had `--config` alone): the unit's sandbox lets the service write that directory only, so the flag pins it whatever `data:` the file says. `cmd/kissmirror/contrib_test.go`'s test that the unit starts without a configuration file (a step-1 choice) becomes a test of the packaged layout.

## Review Focus

1. **A pull request from a fork** receives no secrets and no write token: `e2e-quick` must fall back to anonymous pulls and pass, `dco` must run, and `edge` must not run. Pinned by the image-source action's third branch (Task 7) and the `edge` job's `if`.
2. **A tag pushed on a commit CI has not passed, or with no changelog section,** must publish nothing. Pinned by the gate tests against a throwaway repository (Task 6, Step 4).
3. **An LTS patch** (`v0.1.4` after `v0.2.0` exists) must not move `latest` or `0`. Pinned by `is_highest` tests (Task 6).
4. **A package upgrade over an edited `/etc/kissmirror/kissmirror.yaml`**, and a removal, must keep the edit and the data directory. Pinned by `packaging/test.sh` steps 5 and 6 (Task 5).
5. **The demo instance down, or missing a repo,** must not fail a pull request: the row's image is pulled directly and the log says so. Pinned by `TestRunRefFollowsWhatWasPulled` and the `pip-rhel8-s2i` run of Task 3, Step 6.

## File Structure

| Path | Responsibility | Task |
|---|---|---|
| `go.mod`, every text file naming the module | the module path `github.com/zone33hq/kissmirror` | 1 |
| `Makefile` | derived fuzz list and shards; release, package, edge, script and lint targets | 2, 4, 5, 6, 7 |
| `test/repo/fuzz_test.go` | every fuzz function under `cmd/` and `internal/` is in `make fuzz` | 2 |
| `test/e2e/imagemirror_test.go`, `imagemirror_ref_test.go`, `docker_test.go` | rows' images through the demo instance | 3 |
| `.goreleaser.yaml` | binaries, archives, packages, SBOMs, the release image, the GitHub release | 4, 5 |
| `contrib/docker/Dockerfile.release` | the image from prebuilt binaries | 4 |
| `packaging/version.sh` | a snapshot's version | 4 |
| `CHANGELOG.md` | user-facing changes | 4 |
| `contrib/systemd/kissmirror.service` | the packaged unit | 5 |
| `packaging/scripts/*.sh`, `packaging/test.sh` | package scripts and their test | 5 |
| `.github/scripts/release-lib.sh` (+ `_test.sh`), `release-gate.sh`, `release-verify.sh`, `dco.sh`, `nightly-report.sh` | the release gate, the post-publish check, the DCO check, the nightly issues | 6 |
| `.github/actions/image-source/action.yml`, `.github/workflows/{ci,nightly,release}.yml` | the workflows | 7 |
| `renovate.json`, `RELEASING.md`, `SECURITY.md` | dependency updates, the release procedure, verification | 8 |

---

### Task 1: The module becomes `github.com/zone33hq/kissmirror`

**Files:**
- Modify: `go.mod`, and every tracked text file outside `docs/superpowers/` that names `github.com/jonhicks/kissmirror` (about 400: Go imports, the Makefile's ldflags, `contrib/`, `bench/scaleway/`, `internal/xz/README.md`, the fixture generators `test/e2e/fixture/{apk,rpm}/gen.sh`)
- Not modified: `docs/superpowers/**` (history), binary files (the RPM fixtures carry the old URL inside signed headers)

**Interfaces:**
- Produces: the import path `github.com/zone33hq/kissmirror/...` every later task uses, and `-X github.com/zone33hq/kissmirror/internal/buildinfo.Version=...`.

- [ ] **Step 1: Rewrite the path in text files only**

`git grep -I` skips binary files; BSD `sed -i` on a binary file fails and leaves a `.!NNNN!` temp file behind.

```bash
go mod edit -module github.com/zone33hq/kissmirror
git grep -lI 'github.com/jonhicks/kissmirror' -- ':!docs/superpowers' \
  | xargs sed -i.bak 's|github.com/jonhicks/kissmirror|github.com/zone33hq/kissmirror|g'
git status --porcelain --untracked-files=all | awk '/^\?\? .*\.bak$/ { print $2 }' | xargs rm -f
```

(On Linux, `sed -i` without a suffix works too; the `.bak` form works on both.)

- [ ] **Step 2: Nothing textual names the old path**

Run: `git grep -nI 'jonhicks' -- ':!docs/superpowers'`
Expected: no output. `git status --short | grep -v '^ M'` prints nothing (no new file).

- [ ] **Step 3: Fix the import order gofmt now wants**

`github.com/zone33hq/...` sorts after `github.com/modelcontextprotocol/...`:

```bash
gofmt -l .
gofmt -w $(gofmt -l .)
```

Expected: the first command lists the files whose import blocks need re-sorting (on 2026-09-28, `cmd/kissmirror/serve_auth_test.go` alone); after the second, `gofmt -l .` prints nothing.

- [ ] **Step 4: Build, vet on every tag, test**

Run: `go build ./... && make vet && make test`
Expected: all pass.

- [ ] **Step 5: Commit**

```bash
git add -A
git commit -s -m "chore: the module is github.com/zone33hq/kissmirror, where the repository lives; docs/superpowers keeps the old path as history, and the RPM fixtures keep it inside their signed headers" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 2: Every fuzz target runs, in shards

**Files:**
- Modify: `Makefile` (the `FUZZ_TARGETS` block and the `fuzz` target; `.PHONY`)
- Create: `test/repo/fuzz_test.go`

**Interfaces:**
- Produces: `make fuzz-list` (one `./<pkg>:<Fuzz>` per line), `make fuzz FUZZTIME=<d> FUZZ_SHARD=<n>/<m>` — used by `ci.yml` (`FUZZTIME=10s`, four shards) and `nightly.yml` (`FUZZTIME=2m`).

- [ ] **Step 1: Write the failing test**

`test/repo/fuzz_test.go`:

```go
// Package repo holds tests about the repository itself rather than about a
// package: what CI relies on being true of the tree.
package repo

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// root is the repository root, from this package's directory.
const root = "../.."

// TestFuzzTargetsAllRun checks the Makefile's derived FUZZ_TARGETS against
// what go/parser finds: every fuzz function under cmd/ and internal/, and
// nothing else, so `make fuzz` and CI's shards run them all (CI spec §3.1).
func TestFuzzTargetsAllRun(t *testing.T) {
	want := fuzzFunctions(t)
	if len(want) == 0 {
		t.Fatal("found no fuzz function under cmd/ or internal/")
	}
	cmd := exec.Command("make", "-s", "fuzz-list")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("make -s fuzz-list: %v", err)
	}
	got := strings.Fields(string(out))
	slices.Sort(got)
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("%s is a fuzz function that make fuzz does not run", w)
		}
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			t.Errorf("make fuzz runs %s, which is not a fuzz function", g)
		}
	}
}

// fuzzFunctions lists ./<package dir>:<name> for every top-level function of
// a _test.go file under cmd/ and internal/ named Fuzz… whose only parameter is
// a *testing.F, sorted.
func fuzzFunctions(t *testing.T) []string {
	t.Helper()
	var found []string
	fset := token.NewFileSet()
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Fuzz") || !takesF(fn) {
					continue
				}
				found = append(found, "./"+filepath.ToSlash(rel)+":"+fn.Name.Name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// takesF reports whether fn's only parameter is a *testing.F.
func takesF(fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "testing" && sel.Sel.Name == "F"
}
```

- [ ] **Step 2: Run it: it fails**

Run: `go test -count=1 ./test/repo`
Expected: FAIL — `make -s fuzz-list` has no rule (`No rule to make target 'fuzz-list'`).

- [ ] **Step 3: Derive the list and shard it**

In `Makefile`, replace everything from `# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.` through the end of the `fuzz:` recipe (the line before `tidy:`) with:

```make
# Every fuzz target under cmd/ and internal/, as ./<package>:<Fuzz function>.
# The list is derived, not kept by hand: a target nobody added to a list never
# ran (CI spec §3.1), and test/repo checks the derivation against go/parser.
FUZZ_TARGETS = $(shell grep -rE --include='*_test.go' '^func Fuzz[A-Za-z0-9_]*' cmd internal \
	| sed -E 's|^(.*)/[^/]*:func (Fuzz[A-Za-z0-9_]*).*|./\1:\2|' | sort -u)
# FUZZTIME is how long each target runs. FUZZ_SHARD=n/m runs the targets whose
# position in the list, counted from 1, is n modulo m: CI splits the run into
# parallel jobs with it.
FUZZTIME ?= 20s
FUZZ_SHARD ?= 1/1

fuzz-list:
	@printf '%s\n' $(FUZZ_TARGETS)

fuzz:
	@n=$(firstword $(subst /, ,$(FUZZ_SHARD))); m=$(lastword $(subst /, ,$(FUZZ_SHARD))); i=0; \
	for t in $(FUZZ_TARGETS); do \
		i=$$((i + 1)); [ $$(( (i - 1) % m + 1 )) -eq $$n ] || continue; \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime $(FUZZTIME) || exit 1; \
	done
```

Make counts parentheses inside `$(shell …)` even within quotes, so the patterns contain none: `[A-Za-z0-9_]*` stops at the `(` by itself. Add `fuzz-list` to `.PHONY` after `fuzz`.

- [ ] **Step 4: Run the test and the shards**

Run: `go test -count=1 ./test/repo && make -s fuzz-list | wc -l && for s in 1/4 2/4 3/4 4/4; do make -s fuzz FUZZ_SHARD=$s GO=echo | wc -l; done`
Expected: `ok`; 36 (or more if fuzz functions were added since); four shard counts summing to the same number (9 each for 36). `GO=echo` prints each `go test` command instead of running it.

- [ ] **Step 5: Commit**

```bash
git add Makefile test/repo/fuzz_test.go
git commit -s -m "test(fuzz): make fuzz runs every fuzz function, found in the source rather than listed by hand, in shards with FUZZTIME and FUZZ_SHARD; test/repo checks the list against go/parser; FuzzDecompressXZ, FuzzKeysNeverNest and FuzzParseRoute run for the first time" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 3: The matrix pulls its images through an image mirror

**Files:**
- Create: `test/e2e/imagemirror_test.go`, `test/e2e/imagemirror_ref_test.go`
- Modify: `test/e2e/docker_test.go` (`pull`, and the image of `runArgs`)

**Interfaces:**
- Consumes: `docker(t, tag, dir string, args ...string) (string, int)` and `(*Row).Ref()` of the harness.
- Produces: the environment variable `KISSMIRROR_E2E_IMAGE_MIRROR=<host>` (set by the image-source action, Task 7); `mirrorRef(host, ref string) string`; `mirrored sync.Map` (reference → the mirror name it was pulled as); `runRef(ref string) string`.

- [ ] **Step 1: Write the failing test**

`test/e2e/imagemirror_ref_test.go`:

```go
//go:build e2e

package e2e

import "testing"

func TestMirrorRef(t *testing.T) {
	const host = "demo.example.org"
	for _, c := range []struct{ host, ref, want string }{
		{"", "python:3.13-slim", ""},
		{host, "python:3.13-slim", host + "/library/python:3.13-slim"},
		{host, "python@sha256:8d9d", host + "/library/python@sha256:8d9d"},
		{host, "library/python:3.13", host + "/library/python:3.13"},
		{host, "curlimages/curl:8.10.1", host + "/curlimages/curl:8.10.1"},
		{host, "docker.io/moby/buildkit:v0.20.0", host + "/moby/buildkit:v0.20.0"},
		{host, "ghcr.io/astral-sh/uv:0.8@sha256:ab", host + "/ghcr/astral-sh/uv:0.8@sha256:ab"},
		{host, "quay.io/podman/stable:v5", host + "/quay/podman/stable:v5"},
		{host, "registry.access.redhat.com/ubi9/ubi:9.6", host + "/redhat/ubi9/ubi:9.6"},
		{host, "cgr.dev/chainguard/wolfi-base:latest", host + "/cgr/chainguard/wolfi-base:latest"},
		{host, "mcr.microsoft.com/dotnet/sdk:9.0", ""},
		{host, "localhost:5000/app:1", ""},
	} {
		if got := mirrorRef(c.host, c.ref); got != c.want {
			t.Errorf("mirrorRef(%q, %q) = %q, want %q", c.host, c.ref, got, c.want)
		}
	}
}

func TestBaseMirrorRefPinsTheDigest(t *testing.T) {
	const host, digest = "demo.example.org", "sha256:8d9d"
	for _, c := range []struct {
		host string
		base Base
		want string
	}{
		{"", Base{Ref: "python:3.13-slim", Digest: digest}, ""},
		{host, Base{Ref: "python:3.13-slim"}, ""},
		{host, Base{Ref: "python:3.13-slim", Digest: digest}, host + "/library/python@" + digest},
		{host, Base{Ref: "curlimages/curl:8.10.1", Digest: digest}, host + "/curlimages/curl@" + digest},
		{host, Base{Ref: "ghcr.io/astral-sh/uv:0.8", Digest: digest}, host + "/ghcr/astral-sh/uv@" + digest},
		{host, Base{Ref: "ghcr.io/astral-sh/uv", Digest: digest}, host + "/ghcr/astral-sh/uv@" + digest},
		{host, Base{Ref: "mcr.microsoft.com/dotnet/sdk:9.0", Digest: digest}, ""},
		{host, Base{Ref: "localhost:5000/app:1", Digest: digest}, ""},
	} {
		if got := baseMirrorRef(c.host, &c.base); got != c.want {
			t.Errorf("baseMirrorRef(%q, %+v) = %q, want %q", c.host, c.base, got, c.want)
		}
	}
}

func TestRunRefFollowsWhatWasPulled(t *testing.T) {
	const ref = "python@sha256:8d9d"
	if got := runRef(ref); got != ref {
		t.Errorf("before any pull through the mirror, runRef(%q) = %q", ref, got)
	}
	mirrored.Store(ref, "demo.example.org/library/"+ref)
	defer mirrored.Delete(ref)
	if got, want := runRef(ref), "demo.example.org/library/"+ref; got != want {
		t.Errorf("after a pull through the mirror, runRef(%q) = %q, want %q", ref, got, want)
	}
}
```

- [ ] **Step 2: Run it: it fails**

Run: `go test -tags e2e -count=1 -run '^(TestMirrorRef|TestRunRefFollowsWhatWasPulled)$' ./test/e2e`
Expected: FAIL to compile — `undefined: mirrorRef` (and `runRef`, `mirrored`).

- [ ] **Step 3: The mapping**

`test/e2e/imagemirror_test.go`:

```go
//go:build e2e

package e2e

import (
	"strings"
	"sync"
)

// imageMirrorEnv names the KissMirror host the rows' own images are pulled
// through (CI spec §3.4), such as demo.example.org. Unset, they are pulled
// from their registries. The docker CLI must already be logged in to it.
const imageMirrorEnv = "KISSMIRROR_E2E_IMAGE_MIRROR"

// mirrorRepos maps a registry to the path prefix of the oci repo that proxies
// it on the mirror. Docker Hub takes the bare form, as the oci guides say of
// an instance whose default oci repo is docker: a reference that starts with
// docker/ would name Docker Hub's docker/ namespace instead.
var mirrorRepos = map[string]string{
	"docker.io":                  "",
	"ghcr.io":                    "ghcr/",
	"quay.io":                    "quay/",
	"registry.access.redhat.com": "redhat/",
	"cgr.dev":                    "cgr/",
}

// mirrorRef is ref as named through the mirror at host, or "" when host is
// empty or ref's registry has no repo there (that image is pulled directly).
func mirrorRef(host, ref string) string {
	if host == "" {
		return ""
	}
	registry, rest := "docker.io", ref
	if first, after, ok := strings.Cut(ref, "/"); ok && (strings.ContainsAny(first, ".:") || first == "localhost") {
		registry, rest = first, after
	}
	prefix, ok := mirrorRepos[registry]
	if !ok {
		return ""
	}
	if registry == "docker.io" {
		name, _, _ := strings.Cut(rest, "@")
		name, _, _ = strings.Cut(name, ":")
		if !strings.Contains(name, "/") {
			rest = "library/" + rest
		}
	}
	return host + "/" + prefix + rest
}

// baseMirrorRef is a snippet's base image as named through the mirror at host
// by the digest the matrix records, or "" when there is no digest or no repo
// for its registry: pinned, the mirror cannot substitute a base image any
// more than a row's own (CI spec §3.4).
func baseMirrorRef(host string, b *Base) string {
	if b.Digest == "" {
		return ""
	}
	name, _, _ := strings.Cut(b.Ref, "@")
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	return mirrorRef(host, name+"@"+b.Digest)
}

// mirrored holds, for each reference pull fetched through the mirror, the
// name it was fetched as. A reference the mirror did not serve was pulled
// directly and is not in it: the mirror speeds CI up and must not be what
// fails it (CI spec §3.4).
var mirrored sync.Map

// runRef is the reference a row's container runs from: the mirror's name for
// the image when pull fetched it through the mirror, because a digest
// reference cannot be tagged under another name, so the original name is not
// there locally.
func runRef(ref string) string {
	if m, ok := mirrored.Load(ref); ok {
		return m.(string)
	}
	return ref
}
```

- [ ] **Step 4: Pull through it, run from it**

In `test/e2e/docker_test.go`, replace the `pull` function and its comment with:

```go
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
```

and in `runArgs` replace `r.Ref()` in the `--entrypoint` line with `runRef(r.Ref())`:

```go
	args = append(args, "--entrypoint", r.Entrypoint, runRef(r.Ref()), "-s")
```

A tag is re-tagged under its original name so that a Dockerfile's `FROM` finds it locally; a digest reference cannot be tagged, so a row's container runs from the mirror's name. An image the mirror does not serve (the instance is down, or lacks the repo) is pulled directly: the mirror speeds CI up and must never be what fails it.

- [ ] **Step 5: Run the unit test and vet**

Run: `go test -tags e2e -count=1 -run '^(TestMirrorRef|TestRunRefFollowsWhatWasPulled)$' ./test/e2e && make vet`
Expected: `ok`; vet clean.

- [ ] **Step 6: Through a real KissMirror (needs Docker)**

```bash
docker build -q -f contrib/docker/Dockerfile -t kissmirror:mirror-check .
docker run -d --name km-mirror -p 5099:8080 kissmirror:mirror-check
make build
KISSMIRROR_E2E_IMAGE_MIRROR=localhost:5099 KISSMIRROR_E2E_REQUIRE=1 \
  go test -tags e2e -count=1 -v -run 'TestE2E/rows/(raw-curl|pip-rhel8-s2i|docker-python)$' ./test/e2e -timeout 20m
docker logs km-mirror 2>&1 | grep -c '/manifests/'
docker rm -f km-mirror
```

Expected: the three rows PASS. The log shows `docker pull --quiet localhost:5099/curlimages/curl@sha256:…`; for `docker-python`, `docker tag localhost:5099/library/python:3.13-slim python:3.13-slim`; and for `pip-rhel8-s2i`, `the image mirror did not serve localhost:5099/redhat/ubi8/python-38@… pulling registry.access.redhat.com/ubi8/python-38@… directly` — this local instance has no `redhat` repo, which is the fallback working. The manifest count is non-zero. A published port reaches the daemon as `localhost`, which Docker allows over plain HTTP.

- [ ] **Step 7: Commit**

```bash
git add test/e2e/imagemirror_test.go test/e2e/imagemirror_ref_test.go test/e2e/docker_test.go
git commit -s -m "test(e2e): KISSMIRROR_E2E_IMAGE_MIRROR pulls the rows' own images through a KissMirror (CI spec §3.4): Docker Hub in the bare form, ghcr, quay, Red Hat and cgr.dev under their repos, anything else directly; a tag gets its original name back for FROM, a digest runs by its mirror name, and an image the mirror does not serve is pulled directly" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 4: GoReleaser builds the archives and the image

**Files:**
- Create: `.goreleaser.yaml` (without its `nfpms:` block, added by Task 5), `contrib/docker/Dockerfile.release`, `packaging/version.sh`, `CHANGELOG.md`
- Modify: `Makefile` (`release-snapshot`, `edge-image`; `.PHONY`), `.gitignore`

**Interfaces:**
- Consumes: Task 1's module path in the ldflags.
- Produces: `make release-snapshot [GORELEASER=goreleaser]` (dist/ with archives, SBOMs, checksums, per-platform images), `make edge-image [EDGE_PUSH=1]` (writes `dist/edge-metadata.json` with `containerimage.digest`), `packaging/version.sh`, and the environment `.goreleaser.yaml` reads: `KISSMIRROR_LATEST`, `KISSMIRROR_MOVE_MAJOR`, `KISSMIRROR_VERSION`.

Install the tools once for the local checks (the workflows install their own):

```bash
mkdir -p "$HOME/.local/kissmirror-tools" && cd "$HOME/.local/kissmirror-tools"
os=$(uname -s); arch=$(uname -m); [ "$arch" = x86_64 ] || arch=arm64
curl -sSL "https://github.com/goreleaser/goreleaser/releases/download/v2.18.2/goreleaser_${os}_${arch}.tar.gz" | tar xz goreleaser
curl -sSL "https://github.com/anchore/syft/releases/download/v1.52.0/syft_1.52.0_$(uname -s | tr A-Z a-z)_$( [ "$(uname -m)" = x86_64 ] && echo amd64 || echo arm64).tar.gz" | tar xz syft
cd - && export PATH="$HOME/.local/kissmirror-tools:$PATH"
```

- [ ] **Step 1: The snapshot version**

`packaging/version.sh`:

```sh
#!/bin/sh
# The version of a build that is not a release (CI spec §4.5): `git describe`
# without its v, such as 0.1.0-12-g84a4642, or 0.0.0-<short commit> before the
# first tag. Packages need a version that starts with a digit.
set -eu
if v=$(git describe --tags --match 'v[0-9]*' 2>/dev/null); then
	echo "${v#v}"
else
	echo "0.0.0-$(git rev-parse --short HEAD)"
fi
```

`chmod +x packaging/version.sh`. Run: `packaging/version.sh` → `0.0.0-<short commit>` before any tag.

- [ ] **Step 2: The changelog**

`CHANGELOG.md`:

```markdown
# Changelog

Every change a KissMirror user will notice, written for them. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions
follow [Semantic Versioning](https://semver.org/): before 1.0, a minor release
may break what a major one would, and its "Upgrade notes" say how to move.
`RELEASING.md` says how an entry becomes a release.

## [Unreleased]

### Added

- Release builds: Linux amd64 and arm64 archives, `.deb` and `.rpm`
  packages, and a multi-arch image at `ghcr.io/zone33hq/kissmirror`, each
  signed, with provenance and an SBOM. `SECURITY.md` says how to verify them.
```

- [ ] **Step 3: The release image's Dockerfile**

`contrib/docker/Dockerfile.release`:

```dockerfile
# The release and edge image (CI spec §4.3, §4.5), built from binaries
# GoReleaser already built: the context holds each at $TARGETPLATFORM/kissmirror
# (GoReleaser's dockers_v2 lays it out so; `make edge-image` copies them so). contrib/docker/Dockerfile builds from source; this
# one keeps everything that file does for a reason (read its comments): scratch,
# the CA certificates, /data made and owned by the runtime user before VOLUME,
# a non-root numeric user.
#
# The prep stage runs on the build machine's own platform: it only makes a
# directory and provides the certificates, which are the same bytes on every
# architecture, so no emulator is needed for arm64.
FROM --platform=$BUILDPLATFORM alpine:3.22@sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8 AS prep
RUN mkdir -p /data && chown 65532:65532 /data

FROM scratch
ARG TARGETPLATFORM
ARG VERSION=dev
ARG REVISION=unknown
ARG CREATED
LABEL org.opencontainers.image.title="KissMirror" \
      org.opencontainers.image.description="A pull-through cache and artifact repository in one binary." \
      org.opencontainers.image.source="https://github.com/zone33hq/kissmirror" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.revision="$REVISION" \
      org.opencontainers.image.created="$CREATED"
COPY --from=prep /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY $TARGETPLATFORM/kissmirror /kissmirror
COPY --from=prep --chown=65532:65532 /data /data
VOLUME ["/data"]
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/kissmirror"]
CMD ["serve", "--data", "/data"]
```

The alpine digest is `alpine:3.22`'s index on 2026-09-28; Renovate keeps it current.

- [ ] **Step 4: The GoReleaser configuration**

Write `.goreleaser.yaml` as below **without** the `nfpms:` block (from `nfpms:` up to the blank line before `checksum:`), which Task 5 adds, and without `- id: package-sboms` and its `artifacts: package` line under `sboms:`:

`.goreleaser.yaml`:

```yaml
# The release (CI spec §4 and §5), run by .github/workflows/release.yml on a
# tag and, in snapshot mode, by ci.yml for the edge image and by
# `make release-snapshot` on a laptop. GoReleaser is pinned in the workflows and
# the Makefile (GORELEASER_VERSION); this file follows that version's schema.
#
# Environment it reads, set by the release workflow's gate (release-gate.sh):
#   KISSMIRROR_LATEST      true when this release is the highest so far: moves
#                          `latest` and marks the GitHub release as latest
#   KISSMIRROR_MOVE_MAJOR  true when it is the highest of its major: moves `X`
#   KISSMIRROR_VERSION     a snapshot's version (packaging/version.sh)
#
# Signing and attestations are steps of the workflows, not of this file: they
# run only once the repository is public (§6, §7.1). The edge image is built by
# `make edge-image` from binaries this file builds (§4.5).
version: 2
project_name: kissmirror

before:
  hooks:
    - go mod download
    # The packages ship `kissmirror init`'s starter configuration as
    # /etc/kissmirror/kissmirror.yaml (§5.1); it is generated, never kept.
    # Its header names the release, as the packaged binary's version does.
    - sh -c 'go run -ldflags "-X github.com/zone33hq/kissmirror/internal/buildinfo.Version={{ .Version }}" ./cmd/kissmirror init > packaging/kissmirror.yaml'

builds:
  - id: kissmirror
    main: ./cmd/kissmirror
    binary: kissmirror
    env:
      - CGO_ENABLED=0
    goos: [linux]
    goarch: [amd64, arm64]
    flags: [-trimpath]
    ldflags:
      - -s -w -X github.com/zone33hq/kissmirror/internal/buildinfo.Version={{ .Version }}
    # The files' times are the commit's, so that a rebuild of the tag gives
    # the same archive bytes (§4.2).
    mod_timestamp: "{{ .CommitTimestamp }}"

archives:
  - id: archives
    ids: [kissmirror]
    formats: [tar.gz]
    name_template: "{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}"
    # Every entry carries the commit's time, the binary included, so that the
    # archive does not depend on when the files were checked out (§4.2).
    builds_info:
      mtime: "{{ .CommitDate }}"
    files:
      - src: LICENSE
        info: &committime
          mtime: "{{ .CommitDate }}"
      - src: NOTICE
        info: *committime
      - src: README.md
        info: *committime
      - src: CHANGELOG.md
        info: *committime
      - src: contrib/systemd/kissmirror.service
        strip_parent: true
        info: *committime

nfpms:
  - id: packages
    ids: [kissmirror]
    package_name: kissmirror
    vendor: Zone33 Technologies SASU
    homepage: https://github.com/zone33hq/kissmirror
    maintainer: Zone33 Technologies <jonathan@zone33.fr>
    description: A pull-through cache and artifact repository for PyPI, npm, OCI, apt, RPM, apk, Maven and raw, in one binary.
    license: Apache-2.0
    formats: [deb, rpm]
    bindir: /usr/bin
    file_name_template: "{{ .ConventionalFileName }}"
    mtime: "{{ .CommitDate }}"
    contents:
      - src: contrib/systemd/kissmirror.service
        dst: /usr/lib/systemd/system/kissmirror.service
        file_info:
          mode: 0644
      - src: packaging/kissmirror.yaml
        dst: /etc/kissmirror/kissmirror.yaml
        type: config|noreplace
        file_info:
          mode: 0644
    # The preinstall script creates the account with groupadd and useradd.
    overrides:
      deb:
        dependencies: [passwd]
      rpm:
        dependencies: [shadow-utils]
    scripts:
      preinstall: packaging/scripts/preinstall.sh
      postinstall: packaging/scripts/postinstall.sh
      preremove: packaging/scripts/preremove.sh
      postremove: packaging/scripts/postremove.sh

checksum:
  name_template: checksums.txt
  algorithm: sha256

sboms:
  - id: archive-sboms
    artifacts: archive
  - id: package-sboms
    artifacts: package

dockers_v2:
  # X.Y.Z always; X.Y and X on a stable release (X only when it is the highest
  # of its major); latest only when it is the highest so far. An -rc gets
  # X.Y.Z-rc.N alone (§4.3). An empty tag is skipped. The labels are in the
  # Dockerfile, from these build arguments.
  - id: release
    ids: [kissmirror]
    dockerfile: contrib/docker/Dockerfile.release
    images: [ghcr.io/zone33hq/kissmirror]
    platforms: [linux/amd64, linux/arm64]
    tags:
      - "{{ .Version }}"
      - '{{ if not .Prerelease }}{{ .Major }}.{{ .Minor }}{{ end }}'
      - '{{ if and (not .Prerelease) (eq (envOrDefault "KISSMIRROR_MOVE_MAJOR" "false") "true") }}{{ .Major }}{{ end }}'
      - '{{ if and (not .Prerelease) (eq (envOrDefault "KISSMIRROR_LATEST" "false") "true") }}latest{{ end }}'
    build_args:
      VERSION: "{{ .Version }}"
      REVISION: "{{ .FullCommit }}"
      CREATED: "{{ .CommitDate }}"
    sbom: true

snapshot:
  version_template: '{{ envOrDefault "KISSMIRROR_VERSION" "0.0.0-snapshot" }}'

changelog:
  # The notes are CHANGELOG.md's section for the version, passed with
  # --release-notes by the release workflow (§4.4).
  disable: true

release:
  github:
    owner: zone33hq
    name: kissmirror
  prerelease: auto
  make_latest: '{{ envOrDefault "KISSMIRROR_LATEST" "false" }}'
```

Append to `.gitignore`:

```gitignore
# Generated by GoReleaser from `kissmirror init` (.goreleaser.yaml).
/packaging/kissmirror.yaml
```

- [ ] **Step 5: The Makefile targets**

After the `tidy:` target, add:

```make
# A whole release built locally and published nowhere (CI spec §4): archives,
# packages, SBOMs and one image per platform, in dist/. The workflows pin the
# same GoReleaser version; syft must be on PATH for the SBOMs.
GORELEASER_VERSION = v2.18.2
GORELEASER ?= $(GO) run github.com/goreleaser/goreleaser/v2@$(GORELEASER_VERSION)
release-snapshot:
	KISSMIRROR_VERSION=$$(packaging/version.sh) $(GORELEASER) release --snapshot --clean
```

```make
# The edge image (CI spec §4.5): this commit's binaries, built by GoReleaser,
# in one multi-arch image tagged edge and sha-<short commit>. EDGE_PUSH=1
# pushes it, with BuildKit's SBOM and provenance; without it the image is only
# built, which checks that it builds. Needs a buildx builder that can build
# both platforms (setup-buildx-action's does).
EDGE_IMAGE ?= ghcr.io/zone33hq/kissmirror
edge-image:
	KISSMIRROR_VERSION=$$(packaging/version.sh) $(GORELEASER) build --snapshot --clean
	rm -rf dist/edge && mkdir -p dist/edge/linux/amd64 dist/edge/linux/arm64
	cp dist/kissmirror_linux_amd64*/kissmirror dist/edge/linux/amd64/
	cp dist/kissmirror_linux_arm64*/kissmirror dist/edge/linux/arm64/
	docker buildx build --platform linux/amd64,linux/arm64 -f contrib/docker/Dockerfile.release \
		--build-arg VERSION=$$(packaging/version.sh) --build-arg REVISION=$$(git rev-parse HEAD) \
		--build-arg CREATED=$$(git show -s --format=%cI HEAD) \
		$(if $(EDGE_PUSH),--push --sbom=true --provenance=mode=max,--output type=cacheonly) \
		--metadata-file dist/edge-metadata.json \
		-t $(EDGE_IMAGE):edge -t $(EDGE_IMAGE):sha-$$(git rev-parse --short HEAD) dist/edge
```

Add `release-snapshot edge-image` to `.PHONY`.

- [ ] **Step 6: Check, build, and rebuild identically**

```bash
goreleaser check
make release-snapshot GORELEASER=goreleaser
v=$(packaging/version.sh); a=$(go env GOARCH)
docker run --rm "ghcr.io/zone33hq/kissmirror:$v-$a" version
docker image inspect "ghcr.io/zone33hq/kissmirror:$v-$a" --format '{{index .Config.Labels "org.opencontainers.image.licenses"}} {{.Config.User}}'
cp dist/checksums.txt /tmp/sums1.txt
touch LICENSE NOTICE README.md CHANGELOG.md contrib/systemd/kissmirror.service
make release-snapshot GORELEASER=goreleaser
diff <(grep -v sbom /tmp/sums1.txt) <(grep -v sbom dist/checksums.txt) && echo SAME
```

Expected: `1 configuration file(s) validated`; both archives and their `.sbom.json` in `dist/`; `kissmirror <v>`; `Apache-2.0 65532:65532`; `SAME` (the SBOMs carry their own timestamps and are left out of the comparison). A snapshot builds one image per platform, tagged `<v>-amd64` and `<v>-arm64`, and pushes nothing.

- [ ] **Step 7: The image serves**

```bash
docker run -d --name kmimg -v kmcheck:/data -p 5098:8080 "ghcr.io/zone33hq/kissmirror:$v-$a"; sleep 2
curl -s -o /dev/null -w '%{http_code}\n' http://localhost:5098/_health
curl -s -o /dev/null -w '%{http_code}\n' http://localhost:5098/pypi/simple/six/
docker rm -f kmimg && docker volume rm kmcheck
```

Expected: `200` and `200` (the second fetches from pypi.org over HTTPS: the CA certificates are there, and the volume is writable by 65532).

- [ ] **Step 8: The edge image builds for both platforms**

```bash
docker buildx inspect kmci >/dev/null 2>&1 || docker buildx create --name kmci --driver docker-container
BUILDX_BUILDER=kmci make edge-image GORELEASER=goreleaser
jq -r 'keys[]' dist/edge-metadata.json
```

Expected: success; the keys include `buildx.build.provenance/linux/amd64` and `…/linux/arm64`. (The default `docker` driver cannot build two platforms; CI's `setup-buildx-action` builder can.)

- [ ] **Step 9: Commit**

```bash
git add .goreleaser.yaml contrib/docker/Dockerfile.release packaging/version.sh CHANGELOG.md Makefile .gitignore
git commit -s -m "build(release): GoReleaser builds the Linux amd64 and arm64 archives, their SBOMs, the checksums and the release image from one pinned configuration, reproducibly; make edge-image pushes the multi-arch edge image from the same binaries and Dockerfile; CHANGELOG.md starts" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 5: The `.deb` and `.rpm` packages

**Files:**
- Create: `packaging/scripts/preinstall.sh`, `postinstall.sh`, `preremove.sh`, `postremove.sh`, `packaging/test.sh`
- Modify: `contrib/systemd/kissmirror.service`, `cmd/kissmirror/contrib_test.go` (the unit's `ExecStart` test), `.goreleaser.yaml` (the `nfpms:` block and the package SBOMs), `Makefile` (`package-test`; `.PHONY`)

**Interfaces:**
- Consumes: Task 4's `make release-snapshot`.
- Produces: `make package-test` (tests the packages in `dist/` for this machine's architecture), used by `ci.yml`'s `release-dry-run` and by `release-verify.sh`.

- [ ] **Step 1: Write the failing tests**

In `cmd/kissmirror/contrib_test.go`, replace `TestSystemdUnitHasNoReloadAndStartsWithoutAConfigFile` and its comment with:

```go
// `serve` handles SIGINT and SIGTERM and nothing else; SIGHUP's default action
// terminates a Go process, so an ExecReload built on it would make
// `systemctl reload kissmirror` a crash followed by Restart=on-failure. And the
// unit runs the packaged layout (CI spec §5.2): the binary in /usr/bin, the
// configuration the packages ship, and the data directory its sandbox allows;
// installed by hand, `kissmirror init` writes that configuration.
func TestSystemdUnitHasNoReloadAndRunsThePackagedLayout(t *testing.T) {
	b, err := os.ReadFile("../../contrib/systemd/kissmirror.service")
	if err != nil {
		t.Fatal(err)
	}
	var execStart []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ExecReload=") {
			t.Errorf("the unit has %q: SIGHUP kills the process, it does not reload it", line)
		}
		if strings.HasPrefix(line, "ExecStart=") {
			execStart = append(execStart, line)
		}
	}
	const want = "ExecStart=/usr/bin/kissmirror serve --config /etc/kissmirror/kissmirror.yaml --data /var/lib/kissmirror"
	if len(execStart) != 1 || execStart[0] != want {
		t.Fatalf("the unit's ExecStart lines are %q, want only %q", execStart, want)
	}
	if !strings.Contains(string(b), "kissmirror init > /etc/kissmirror/kissmirror.yaml") {
		t.Error("the unit does not say how an install by hand writes its configuration")
	}
}
```

Then the package test:

`packaging/test.sh`:

```sh
#!/bin/sh
# The package tests (CI spec §5.4), run as root inside a distribution's image:
#   packaging/test.sh <kissmirror .deb or .rpm>
# `make package-test` runs it in each supported image against dist/. It
# installs systemd's tools for `systemd-analyze verify`, so it needs the
# distribution's repositories.
set -eu

pkg=$1
fail() {
	echo "FAIL: $*" >&2
	exit 1
}
step() { echo "--- $*"; }
# Any command that fails stops the script (set -e); say which package failed.
report() {
	status=$?
	[ "$status" -eq 0 ] || echo "FAIL: $pkg (exit $status)" >&2
}
trap report EXIT

case "$pkg" in
*.deb)
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -qq >/dev/null
	apt-get install -y -qq systemd >/dev/null
	install() { dpkg -i "$1" >/dev/null; }
	remove() { dpkg --purge kissmirror >/dev/null; }
	;;
*.rpm)
	dnf install -y -q systemd >/dev/null
	install() { rpm -U --replacepkgs "$1" >/dev/null; }
	remove() { rpm -e kissmirror >/dev/null; }
	;;
*) fail "$pkg is neither a .deb nor an .rpm" ;;
esac

step "install $pkg"
install "$pkg"

step "the account"
getent group kissmirror >/dev/null || fail "no kissmirror group"
entry=$(getent passwd kissmirror) || fail "no kissmirror user"
[ "$(echo "$entry" | cut -d: -f6)" = /var/lib/kissmirror ] || fail "home is not /var/lib/kissmirror: $entry"
case "$(echo "$entry" | cut -d: -f7)" in
*/nologin) ;;
*) fail "the kissmirror user has a login shell: $entry" ;;
esac

step "files, owners and modes"
check() { # path mode owner
	[ -f "$1" ] || fail "$1 is missing"
	got=$(stat -c '%a %U:%G' "$1")
	[ "$got" = "$2 $3" ] || fail "$1 is $got, want $2 $3"
}
check /usr/bin/kissmirror 755 root:root
check /usr/lib/systemd/system/kissmirror.service 644 root:root
check /etc/kissmirror/kissmirror.yaml 644 root:root

step "the binary and the shipped configuration"
kissmirror version
kissmirror config check /etc/kissmirror/kissmirror.yaml >/dev/null || fail "the shipped configuration does not check"

step "the unit"
systemd-analyze verify /usr/lib/systemd/system/kissmirror.service

step "an upgrade keeps an edited configuration"
echo "# edited by packaging/test.sh" >>/etc/kissmirror/kissmirror.yaml
install "$pkg"
grep -q 'edited by packaging/test.sh' /etc/kissmirror/kissmirror.yaml || fail "the upgrade replaced the edited configuration"

step "removal keeps the data directory"
mkdir -p /var/lib/kissmirror/audit
touch /var/lib/kissmirror/audit/marker
remove
[ ! -e /usr/bin/kissmirror ] || fail "the binary is still there after removal"
[ -e /var/lib/kissmirror/audit/marker ] || fail "removal deleted the data directory"

echo "PASS: $pkg"
```

`chmod +x packaging/test.sh`. Add the Makefile target after `release-snapshot`:

```make
# The package tests (CI spec §5.4): packaging/test.sh in each supported
# distribution's image, against the packages in dist/ for this machine's
# architecture. Run release-snapshot first.
PACKAGE_IMAGES = debian:12 ubuntu:24.04 rockylinux:9 amazonlinux:2023
package-test:
	@arch=$$($(GO) env GOARCH); rpmarch=$$([ $$arch = amd64 ] && echo x86_64 || echo aarch64); \
	for img in $(PACKAGE_IMAGES); do \
		case $$img in \
		debian:* | ubuntu:*) pkg=$$(ls dist/kissmirror_*_$$arch.deb) ;; \
		*) pkg=$$(ls dist/kissmirror-*.$$rpmarch.rpm) ;; \
		esac; \
		echo "== $$img $$pkg"; \
		docker run --rm --platform linux/$$arch -v $(CURDIR)/dist:/dist:ro \
			-v $(CURDIR)/packaging/test.sh:/test.sh:ro $$img sh /test.sh /$$pkg || exit 1; \
	done
```

and `package-test` to `.PHONY`.

- [ ] **Step 2: Run them: they fail**

Run: `go test -count=1 -run TestSystemdUnitHasNoReloadAndRunsThePackagedLayout ./cmd/kissmirror`
Expected: FAIL — `the unit's ExecStart lines are ["ExecStart=/usr/local/bin/kissmirror serve --data /var/lib/kissmirror"], want only "ExecStart=/usr/bin/kissmirror serve --config /etc/kissmirror/kissmirror.yaml --data /var/lib/kissmirror"`.

Run: `make release-snapshot GORELEASER=goreleaser && make package-test`
Expected: FAIL — no package in `dist/` yet: `ls` reports `dist/kissmirror_*_<arch>.deb` missing and `packaging/test.sh` refuses the empty name (`FAIL: / is neither a .deb nor an .rpm`).

- [ ] **Step 3: The unit, for the packaged layout**

In `contrib/systemd/kissmirror.service`, replace the block that starts `# Create the user and the data directory before the first start:` (three lines and the `#` after them) with:

```ini
# The .deb and .rpm packages install this file, the binary in /usr/bin and the
# configuration in /etc/kissmirror (CI spec §5). Installed by hand from an
# archive, put the binary in /usr/bin too, write the configuration with
# `kissmirror init > /etc/kissmirror/kissmirror.yaml`, and create the user
# before the first start (systemd creates the data directory, StateDirectory):
#   useradd --system --home-dir /var/lib/kissmirror --shell /usr/sbin/nologin kissmirror
#
```

replace the block from `# No --config: the built-in defaults serve the demo set` through the drop-in example's last `#` line with:

```ini
# The configuration is /etc/kissmirror/kissmirror.yaml, which the packages ship
# (the output of `kissmirror init`) and keep across upgrades once edited; a
# unit that names a file which does not exist fails at start. --data pins the
# data directory to the one this unit lets the service write (StateDirectory,
# ReadWritePaths): it overrides `data` in the file. To change the command line,
# use a drop-in, which survives an upgrade of this file:
#
#   systemctl edit kissmirror
#   [Service]
#   ExecStart=
#   ExecStart=/usr/bin/kissmirror serve --config /etc/kissmirror/staging.yaml --data /var/lib/kissmirror
#
```

and replace the `ExecStart=` line with:

```ini
ExecStart=/usr/bin/kissmirror serve --config /etc/kissmirror/kissmirror.yaml --data /var/lib/kissmirror
```

Run: `go test -count=1 -run 'TestSystemdUnit|TestContrib' ./cmd/kissmirror` → `ok`.

- [ ] **Step 4: The package scripts**

`packaging/scripts/preinstall.sh`:

```sh
#!/bin/sh
# Before install or upgrade: the account the service runs as (CI spec §5.3).
set -e
if ! getent group kissmirror >/dev/null; then
	groupadd --system kissmirror
fi
if ! getent passwd kissmirror >/dev/null; then
	useradd --system --gid kissmirror --home-dir /var/lib/kissmirror --no-create-home \
		--shell /usr/sbin/nologin --comment "KissMirror" kissmirror
fi
```

`packaging/scripts/postinstall.sh`:

```sh
#!/bin/sh
# After install or upgrade (CI spec §5.3). A first install starts nothing: a
# network service should start once an administrator has read its
# configuration. An upgrade restarts the service only if it was running.
set -e
command -v systemctl >/dev/null || exit 0
systemctl daemon-reload >/dev/null 2>&1 || true
# deb passes "configure" and the old version on upgrade; rpm passes the count
# of installed copies, 2 or more on upgrade.
case "$1" in
configure) upgrade=${2:+yes} ;;
[0-9]*) [ "$1" -ge 2 ] && upgrade=yes ;;
esac
if [ "$upgrade" = yes ]; then
	systemctl try-restart kissmirror.service >/dev/null 2>&1 || true
else
	echo "KissMirror is installed. Review /etc/kissmirror/kissmirror.yaml, then:"
	echo "  systemctl enable --now kissmirror"
fi
```

`packaging/scripts/preremove.sh`:

```sh
#!/bin/sh
# Before removal, not before an upgrade: stop and disable the service.
set -e
command -v systemctl >/dev/null || exit 0
# deb passes "remove"; rpm passes 0 when no copy stays installed.
case "$1" in
remove | 0) systemctl disable --now kissmirror.service >/dev/null 2>&1 || true ;;
esac
```

`packaging/scripts/postremove.sh`:

```sh
#!/bin/sh
# After removal. The data directory stays, purge included: it holds the audit
# log and the identities, which cannot be fetched again (CI spec §5.3).
set -e
case "$1" in
purge | 0)
	if [ -d /var/lib/kissmirror ]; then
		echo "KissMirror's data stays in /var/lib/kissmirror (the cache, the identities, the audit log). Delete it with rm -r when you no longer need it."
	fi
	;;
esac
if command -v systemctl >/dev/null; then
	systemctl daemon-reload >/dev/null 2>&1 || true
fi
```

`chmod +x packaging/scripts/*.sh`.

- [ ] **Step 5: The packages in GoReleaser**

In `.goreleaser.yaml`, add between `archives:` and `checksum:`:

```yaml
nfpms:
  - id: packages
    ids: [kissmirror]
    package_name: kissmirror
    vendor: Zone33 Technologies SASU
    homepage: https://github.com/zone33hq/kissmirror
    maintainer: Zone33 Technologies <jonathan@zone33.fr>
    description: A pull-through cache and artifact repository for PyPI, npm, OCI, apt, RPM, apk, Maven and raw, in one binary.
    license: Apache-2.0
    formats: [deb, rpm]
    bindir: /usr/bin
    file_name_template: "{{ .ConventionalFileName }}"
    mtime: "{{ .CommitDate }}"
    contents:
      - src: contrib/systemd/kissmirror.service
        dst: /usr/lib/systemd/system/kissmirror.service
        file_info:
          mode: 0644
      - src: packaging/kissmirror.yaml
        dst: /etc/kissmirror/kissmirror.yaml
        type: config|noreplace
        file_info:
          mode: 0644
    # The preinstall script creates the account with groupadd and useradd.
    overrides:
      deb:
        dependencies: [passwd]
      rpm:
        dependencies: [shadow-utils]
    scripts:
      preinstall: packaging/scripts/preinstall.sh
      postinstall: packaging/scripts/postinstall.sh
      preremove: packaging/scripts/preremove.sh
      postremove: packaging/scripts/postremove.sh
```

and under `sboms:`, after the `archive-sboms` entry:

```yaml
  - id: package-sboms
    artifacts: package
```

- [ ] **Step 6: Run the package tests**

Run: `goreleaser check && make release-snapshot GORELEASER=goreleaser && make package-test`
Expected: four `PASS: /dist/kissmirror…` lines (Debian 12, Ubuntu 24.04, Rocky 9, Amazon Linux 2023). On an RPM system the removal prints `warning: /etc/kissmirror/kissmirror.yaml saved as /etc/kissmirror/kissmirror.yaml.rpmsave`: rpm keeps an edited config, as intended.

- [ ] **Step 7: Rebuild identically, packages included**

Repeat Task 4 Step 6's `touch` and comparison. Expected: `SAME`, the four packages included.

- [ ] **Step 8: Commit**

```bash
git add contrib/systemd/kissmirror.service cmd/kissmirror/contrib_test.go packaging .goreleaser.yaml Makefile
git commit -s -m "build(packages): .deb and .rpm install the binary in /usr/bin, the hardened unit and kissmirror init's configuration, kept once edited; create the kissmirror account; start nothing on install, restart on upgrade only if running, keep the data directory on purge; packaging/test.sh checks all of it in Debian, Ubuntu, Rocky and Amazon Linux" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 6: The release gate, the release check, the DCO check and the nightly report

**Files:**
- Create: `.github/scripts/release-lib.sh`, `release-lib_test.sh`, `release-gate.sh`, `release-verify.sh`, `dco.sh`, `nightly-report.sh`
- Modify: `Makefile` (`scripts-test`, `shellcheck`; `.PHONY`)

**Interfaces:**
- Produces: `tag_version <tag>`, `changelog_section <section> <file>`, `is_highest <version> [<major>]` (tags on stdin) in `release-lib.sh`; `release-gate.sh` writing `version`, `prerelease`, `latest`, `move_major` to `GITHUB_OUTPUT` and `release-notes.md`; `release-verify.sh <version> <signed>`; `dco.sh <base> <head>`; `nightly-report.sh` reading `NEEDS` and `RUN_URL` — all used by Task 7.

- [ ] **Step 1: Write the failing test**

`.github/scripts/release-lib_test.sh`:

```sh
#!/bin/sh
# Tests of release-lib.sh: `make scripts-test`.
set -u
# shellcheck source=.github/scripts/release-lib.sh
. "$(dirname "$0")/release-lib.sh"
fails=0
ok() { # description, then the command that must succeed
	d=$1; shift
	if ! "$@" >/dev/null 2>&1; then echo "FAIL: $d"; fails=$((fails + 1)); fi
}
no() { # description, then the command that must fail
	d=$1; shift
	if "$@" >/dev/null 2>&1; then echo "FAIL: $d"; fails=$((fails + 1)); fi
}
eq() { # description, got, want
	[ "$2" = "$3" ] || { echo "FAIL: $1: got '$2', want '$3'"; fails=$((fails + 1)); }
}

eq "a stable tag" "$(tag_version v0.1.0)" 0.1.0
eq "an rc tag" "$(tag_version v1.2.3-rc.4)" 1.2.3-rc.4
no "a tag without v" tag_version 0.1.0
no "a leading zero" tag_version v0.01.0
no "an rc without a number" tag_version v0.1.0-rc
no "an rc.0" tag_version v0.1.0-rc.0
no "another suffix" tag_version v0.1.0-beta.1
no "a fourth part" tag_version v0.1.0.1

log=$(mktemp)
cat >"$log" <<'CL'
# Changelog

## [Unreleased]

### Added

- next thing

## [0.2.0] - 2026-11-01

### Fixed

- a fix

## [0.1.0] - 2026-10-01

## [0.0.9] - 2026-09-30

- old
CL
eq "a section's body" "$(changelog_section 0.2.0 "$log" | grep -c 'a fix')" 1
no "the next section is not included" sh -c ". $(dirname "$0")/release-lib.sh; changelog_section 0.2.0 $log | grep -q old"
no "an empty section" changelog_section 0.1.0 "$log"
no "a missing section" changelog_section 0.3.0 "$log"
no "a prefix of another version" changelog_section 0.2 "$log"
rm -f "$log"

tags='v0.1.0
v0.2.0
v0.2.1
v1.0.0
v1.1.0-rc.1'
ok "a new highest" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 1.0.1; }"
no "a patch of an older minor" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 0.2.2; }"
ok "the highest of its major" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 0.2.2 0; }"
no "an older patch of its major" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 0.1.1 0; }"
no "an rc" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 1.1.0-rc.2; }"
ok "the tag itself already listed" sh -c "printf '%s\n' '$tags' | { . $(dirname "$0")/release-lib.sh; is_highest 1.0.0; }"
ok "no tags at all" sh -c "printf '' | { . $(dirname "$0")/release-lib.sh; is_highest 0.1.0; }"
ok "10 sorts after 9" sh -c "printf 'v0.9.0\n' | { . $(dirname "$0")/release-lib.sh; is_highest 0.10.0; }"

[ "$fails" -eq 0 ] && echo "release-lib: all passed"
exit "$fails"
```

`chmod +x .github/scripts/release-lib_test.sh`. Add to the Makefile, after `edge-image`:

```make
# The tests of the release workflow's shell functions.
scripts-test:
	sh .github/scripts/release-lib_test.sh

# The release and packaging scripts; the runners have shellcheck.
shellcheck:
	shellcheck -x -s sh .github/scripts/*.sh packaging/*.sh packaging/scripts/*.sh
```

and `scripts-test shellcheck` to `.PHONY`.

- [ ] **Step 2: Run it: it fails**

Run: `make scripts-test`
Expected: FAIL — `release-lib.sh: No such file or directory`.

- [ ] **Step 3: The functions**

`.github/scripts/release-lib.sh`:

```sh
# shellcheck shell=sh
# Functions of the release gate (CI spec §4.1), sourced by release-gate.sh and
# by release-lib_test.sh. POSIX sh plus GNU sort -V, which the runners have.

# tag_version prints X.Y.Z or X.Y.Z-rc.N for a release tag, and fails for any
# other name.
tag_version() {
	echo "$1" | grep -Eq '^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-rc\.[1-9][0-9]*)?$' || return 1
	echo "${1#v}"
}

# changelog_section prints the body of CHANGELOG.md's `## [<version>]` section
# (file $2), up to the next `## [` heading, and fails when it is missing or
# empty.
changelog_section() {
	body=$(awk -v head="## [$1]" '
		/^## \[/ { if (found) exit; if (index($0, head) == 1) { found = 1; next } }
		found' "$2")
	[ -n "$(echo "$body" | tr -d '[:space:]')" ] || return 1
	echo "$body"
}

# is_highest succeeds when version $1 is at least every stable version among
# the tags on stdin, and is stable itself. With a major $2, only that major's
# tags count. An -rc is never the highest.
is_highest() {
	case "$1" in *-*) return 1 ;; esac
	top=$(grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | sed 's/^v//' |
		{ if [ -n "${2:-}" ]; then grep -E "^$2\." || true; else cat; fi; } |
		{ cat; echo "$1"; } | sort -V | tail -n 1)
	[ "$top" = "$1" ]
}
```

Run: `make scripts-test` → `release-lib: all passed`. Then break the `-rc` rule (delete the `case "$1" in *-*) return 1 ;; esac` line), run again, and see `FAIL: an rc`; restore it.

- [ ] **Step 4: The gate, tried against a throwaway repository**

`.github/scripts/release-gate.sh`:

```sh
#!/bin/sh
# The release gate (CI spec §4.1, job 1): refuses a tag that is not a release
# tag, whose commit is on neither main nor a release/X.Y branch, whose commit
# ci.yml has not passed, or whose notes are missing from CHANGELOG.md. It
# writes the notes to release-notes.md and, to GITHUB_OUTPUT, version,
# prerelease, latest and move_major (§4.3).
# Needs a full clone, GITHUB_REF_NAME, GITHUB_SHA, GITHUB_REPOSITORY, GH_TOKEN.
set -eu
# shellcheck source=.github/scripts/release-lib.sh
. "$(dirname "$0")/release-lib.sh"
refuse() {
	echo "::error::$*"
	exit 1
}

tag=$GITHUB_REF_NAME
version=$(tag_version "$tag") || refuse "$tag is not a release tag: vX.Y.Z or vX.Y.Z-rc.N"

git fetch --quiet origin '+refs/heads/main:refs/remotes/origin/main' '+refs/heads/release/*:refs/remotes/origin/release/*'
git branch --remotes --contains "$GITHUB_SHA" --format '%(refname:short)' |
	grep -Eq '^origin/(main|release/[0-9]+\.[0-9]+)$' ||
	refuse "$tag points at $GITHUB_SHA, which is on neither main nor a release/X.Y branch"

passed=$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yml/runs?head_sha=$GITHUB_SHA&status=success&per_page=1" --jq .total_count)
[ "$passed" -gt 0 ] || refuse "ci.yml has not passed on $GITHUB_SHA: push the commit, wait for a green run, then tag"

# A release's notes are its own section; an -rc's are what is still under
# Unreleased, since its version is not final yet (RELEASING.md).
case "$version" in
*-rc.*) section=Unreleased ;;
*) section=$version ;;
esac
changelog_section "$section" CHANGELOG.md >release-notes.md ||
	refuse "CHANGELOG.md has no section '## [$section]' with entries"

latest=false
move_major=false
if git tag --list 'v*' | is_highest "$version"; then latest=true; fi
if git tag --list 'v*' | is_highest "$version" "${version%%.*}"; then move_major=true; fi
case "$version" in *-*) prerelease=true ;; *) prerelease=false ;; esac

{
	echo "version=$version"
	echo "prerelease=$prerelease"
	echo "latest=$latest"
	echo "move_major=$move_major"
} >>"$GITHUB_OUTPUT"
echo "Releasing $version (prerelease $prerelease, latest $latest, moves ${version%%.*}: $move_major)."
```

```bash
chmod +x .github/scripts/release-gate.sh
T=$(mktemp -d); mkdir "$T/bin"; printf '#!/bin/sh\necho "${FAKE_CI_PASSED:-1}"\n' > "$T/bin/gh"; chmod +x "$T/bin/gh"
git init -q --bare "$T/origin.git"; git clone -q "$T/origin.git" "$T/work"; cd "$T/work"
git -c user.name=t -c user.email=t@t commit -q --allow-empty -m one; git push -q origin HEAD:main; git tag v0.1.0
printf '# Changelog\n\n## [Unreleased]\n\n- next\n\n## [0.2.0] - 2026-10-01\n\n- a thing\n' > CHANGELOG.md
git add .; git -c user.name=t -c user.email=t@t commit -q -m two; git push -q origin HEAD:main
gate() { : > "$T/out"; GITHUB_OUTPUT=$T/out GITHUB_REF_NAME=$1 GITHUB_SHA=$(git rev-parse HEAD) GITHUB_REPOSITORY=x/y GH_TOKEN=t PATH=$T/bin:$PATH sh "$OLDPWD/.github/scripts/release-gate.sh" 2>&1 | tail -1; }
gate v0.2.0; cat "$T/out"; gate v0.3.0-rc.1; gate 0.2.0; gate v0.3.0; FAKE_CI_PASSED=0 gate v0.2.0
git -c user.name=t -c user.email=t@t commit -q --allow-empty -m side; gate v0.2.0
cd "$OLDPWD"; rm -rf "$T"
```

Expected, in order: `Releasing 0.2.0 (prerelease false, latest true, moves 0: true).` with `version=0.2.0 prerelease=false latest=true move_major=true`; `Releasing 0.3.0-rc.1 (prerelease true, latest false, moves 0: false).`; `::error::0.2.0 is not a release tag…`; `::error::CHANGELOG.md has no section '## [0.3.0]'…`; `::error::ci.yml has not passed on …`; `::error::v0.2.0 points at …, which is on neither main nor a release/X.Y branch`.

- [ ] **Step 5: The release check, the DCO check, the nightly report**

`.github/scripts/release-verify.sh`:

```sh
#!/bin/sh
# Checks a published release the way a user would (CI spec §4.1, job 5), on
# this runner's architecture: release-verify.sh <X.Y.Z[-rc.N]> <signed: true|false>.
# Downloads the release's files into dist/, checks the checksums and, once the
# repository is public, the signatures and attestations with the commands of
# SECURITY.md; runs `kissmirror version` from the archive and from the image;
# runs the package tests (make package-test). Needs gh, cosign, docker, make.
set -eu
version=$1
signed=$2
repo=zone33hq/kissmirror
image=ghcr.io/$repo:$version
id='^https://github.com/zone33hq/kissmirror/.github/workflows/release.yml@refs/tags/v'
issuer=https://token.actions.githubusercontent.com
arch=$(go env GOARCH)
fail() {
	echo "::error::$*"
	exit 1
}

rm -rf dist && mkdir dist
gh release download "v$version" --repo "$repo" --dir dist
cd dist
sha256sum --ignore-missing -c checksums.txt
archive=kissmirror_${version}_linux_$arch.tar.gz
if [ "$signed" = true ]; then
	cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
		--certificate-identity-regexp "$id" --certificate-oidc-issuer "$issuer"
	for f in *.tar.gz *.deb *.rpm; do
		gh attestation verify "$f" --repo "$repo"
	done
	cosign verify "$image" --certificate-identity-regexp "$id" --certificate-oidc-issuer "$issuer" >/dev/null
	gh attestation verify "oci://$image" --repo "$repo"
fi
tar -xzf "$archive" kissmirror
[ "$(./kissmirror version)" = "kissmirror $version" ] || fail "the $arch archive's binary says $(./kissmirror version)"
[ "$(docker run --rm "$image" version)" = "kissmirror $version" ] || fail "$image says $(docker run --rm "$image" version)"
cd ..
make package-test
echo "Release $version verified on $arch."
```

`.github/scripts/dco.sh`:

```sh
#!/bin/sh
# Every commit of a pull request carries a Signed-off-by trailer (CONTRIBUTING.md,
# CI spec §3.1): dco.sh <base commit> <head commit>. Merge commits are exempt.
set -eu
missing=$(git log --no-merges --format='%h%x09%(trailers:key=Signed-off-by,valueonly,separator=%x2C)%x09%s' "$1..$2" |
	awk -F '\t' '$2 == "" { print "  " $1 " " $3 }')
if [ -n "$missing" ]; then
	echo "These commits have no Signed-off-by line (git commit -s; see CONTRIBUTING.md):"
	echo "$missing"
	exit 1
fi
echo "Every commit is signed off."
```

`.github/scripts/nightly-report.sh`:

```sh
#!/bin/sh
# The nightly run's report (CI spec §3.2): for each job, a failure opens the
# issue "nightly: <job> fails", or comments on it when it is open already, and
# a success closes it. NEEDS is the workflow's toJSON(needs); RUN_URL links
# the run. Needs gh, jq and a token with issues: write.
set -eu
label=nightly
gh label create "$label" --color B60205 --description "A nightly job fails" 2>/dev/null || true
echo "$NEEDS" | jq -r 'to_entries[] | "\(.key) \(.value.result)"' | while read -r job result; do
	title="nightly: $job fails"
	open=$(gh issue list --label "$label" --state open --search "\"$title\" in:title" --json number,title \
		--jq ".[] | select(.title == \"$title\") | .number" | head -n 1)
	case "$result" in
	failure)
		if [ -n "$open" ]; then
			gh issue comment "$open" --body "Still failing: $RUN_URL"
		else
			gh issue create --label "$label" --title "$title" --body "The nightly job \`$job\` failed: $RUN_URL"
		fi
		;;
	success)
		if [ -n "$open" ]; then
			gh issue close "$open" --comment "Passing again: $RUN_URL"
		fi
		;;
	esac
done
```

`chmod +x .github/scripts/*.sh`. Run: `.github/scripts/dco.sh HEAD~1 HEAD` → `Every commit is signed off.` (Task 5's commit is signed off).

- [ ] **Step 6: Lint the scripts**

Run: `make shellcheck && make scripts-test`
Expected: no shellcheck output; `release-lib: all passed`. (Without a local shellcheck: `docker run --rm -v "$PWD:/mnt" -w /mnt koalaman/shellcheck:stable -x -s sh .github/scripts/*.sh packaging/*.sh packaging/scripts/*.sh`.)

- [ ] **Step 7: Commit**

```bash
git add .github/scripts Makefile
git commit -s -m "ci(scripts): the release gate refuses a tag that is not vX.Y.Z or vX.Y.Z-rc.N, off main and release/X.Y, without a green ci run or without its changelog notes, and says whether latest and the major tag move; the release check verifies a published release as SECURITY.md says; the DCO check; the nightly report opens, updates and closes issues" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 7: The workflows

**Files:**
- Create: `.github/actions/image-source/action.yml`, `.github/workflows/ci.yml`, `.github/workflows/nightly.yml`, `.github/workflows/release.yml`
- Modify: `Makefile` (`actionlint`; `.PHONY`)

**Interfaces:**
- Consumes: every earlier task's targets and scripts.
- Produces: the required checks of spec §3.1 (`lint`, `unit`, `fuzz (1..4)`, `e2e-quick`, `crash`, and `unit-arm64` once public), named for branch protection at launch.

Pinned actions (each SHA is the commit its tag named on 2026-09-28; each action's inputs were read from its `action.yml` at that commit):

| Action | Version | Commit |
|---|---|---|
| `actions/checkout` | v7.0.1 | `3d3c42e5aac5ba805825da76410c181273ba90b1` |
| `actions/setup-go` | v7.0.0 | `b7ad1dad31e06c5925ef5d2fc7ad053ef454303e` |
| `docker/setup-buildx-action` | v4.4.1 | `f87e5991a6d7451dcb8d9637bfbc97413f497069` |
| `docker/login-action` | v4.6.0 | `dbcb813823bdd20940b903addbd779551569679f` |
| `goreleaser/goreleaser-action` | v7.2.3 | `f06c13b6b1a9625abc9e6e439d9c05a8f2190e94` |
| `sigstore/cosign-installer` | v4.1.2 | `6f9f17788090df1f26f669e9d70d6ae9567deba6` |
| `anchore/sbom-action/download-syft` | v0.24.2 | `3ad7283483fc7af8ff2b4ea19663c2d5ca935e26` |
| `actions/attest-build-provenance` | v4.2.2 | `4d101475d8b20a2381f78447822ac1eab6504dd8` |

- [ ] **Step 1: The actionlint target**

Add after `shellcheck`:

```make
# The workflows, checked by actionlint at the version CI pins.
ACTIONLINT_VERSION = v1.7.12
actionlint:
	$(GO) run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
```

and `actionlint` to `.PHONY`. Step 6 runs it over the workflows this task writes.

- [ ] **Step 2: Where the matrix's images come from**

`.github/actions/image-source/action.yml`:

```yaml
name: Image source
description: >
  Where the client matrix pulls its rows' images from (CI spec §3.4): the demo
  instance with its token, else Docker Hub with a read-only token, else
  anonymously (pull requests from forks receive no secrets).
inputs:
  mirror:
    description: The demo instance's host (repository variable KISSMIRROR_CI_MIRROR).
    default: ""
  mirror-token:
    description: The github-ci service account's read-only token.
    default: ""
  dockerhub-username:
    description: The Docker Hub account of the read-only token.
    default: ""
  dockerhub-token:
    description: A read-only Docker Hub token.
    default: ""
runs:
  using: composite
  steps:
    - name: Log in to the image source
      shell: bash
      env:
        MIRROR: ${{ inputs.mirror }}
        MIRROR_TOKEN: ${{ inputs.mirror-token }}
        HUB_USER: ${{ inputs.dockerhub-username }}
        HUB_TOKEN: ${{ inputs.dockerhub-token }}
      run: |
        # A mirror or a token that does not log in falls through to the next
        # source: a demo instance that is down never fails a pull request (§3.4).
        mirror= why="no mirror is configured"
        if [ -n "$MIRROR" ] && [ -n "$MIRROR_TOKEN" ]; then
          # KissMirror ignores a Basic username; the guides write "token".
          if echo "$MIRROR_TOKEN" | docker login "$MIRROR" --username token --password-stdin >/dev/null 2>&1; then
            mirror=ok
          else
            why="the mirror's login failed"
            echo "::warning::The mirror $MIRROR is configured but unreachable, or its token is refused; falling back."
          fi
        fi
        if [ -n "$mirror" ]; then
          echo "KISSMIRROR_E2E_IMAGE_MIRROR=$MIRROR" >> "$GITHUB_ENV"
          echo "The rows' images come through $MIRROR."
        elif [ -n "$HUB_USER" ] && [ -n "$HUB_TOKEN" ] &&
          echo "$HUB_TOKEN" | docker login --username "$HUB_USER" --password-stdin >/dev/null 2>&1; then
          echo "The rows' images come from their registries, logged in to Docker Hub."
        else
          echo "::warning::The rows' images come from their registries, anonymously: $why."
        fi
```

- [ ] **Step 3: `ci.yml`**

`.github/workflows/ci.yml`:

```yaml
# Continuous integration (CI spec §3.1): every pull request, and every push to
# main or a release/X.Y branch. Every job runs make targets, so what CI runs, a
# laptop runs. A push to main that passes publishes the edge image (§4.5).
name: ci

on:
  pull_request:
  push:
    branches: [main, "release/**"]

permissions:
  contents: read

concurrency:
  group: ci-${{ github.ref }}
  cancel-in-progress: ${{ github.event_name == 'pull_request' }}

env:
  GORELEASER_VERSION: v2.18.2
  SYFT_VERSION: v1.52.0
  COSIGN_VERSION: v3.1.3

jobs:
  lint:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - run: make vet
      - name: go mod tidy changes nothing
        run: go mod tidy && git diff --exit-code go.mod go.sum
      - run: make scripts-test
      - run: make shellcheck
      - run: make actionlint
      - uses: goreleaser/goreleaser-action@f06c13b6b1a9625abc9e6e439d9c05a8f2190e94 # v7.2.3
        with:
          version: ${{ env.GORELEASER_VERSION }}
          args: check

  unit:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - run: make test

  # We ship arm64, so we test it. arm64 runners are free for public
  # repositories only (§7.1).
  unit-arm64:
    if: ${{ !github.event.repository.private }}
    runs-on: ubuntu-24.04-arm
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - run: make test

  fuzz:
    runs-on: ubuntu-24.04
    strategy:
      fail-fast: false
      matrix:
        shard: [1, 2, 3, 4]
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - run: make fuzz FUZZTIME=10s FUZZ_SHARD=${{ matrix.shard }}/4

  e2e-quick:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - uses: ./.github/actions/image-source
        with:
          mirror: ${{ vars.KISSMIRROR_CI_MIRROR }}
          mirror-token: ${{ secrets.KISSMIRROR_CI_TOKEN }}
          dockerhub-username: ${{ vars.DOCKERHUB_USERNAME }}
          dockerhub-token: ${{ secrets.DOCKERHUB_TOKEN }}
      - run: make e2e-quick
        env:
          KISSMIRROR_E2E_REQUIRE: "1"

  crash:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - run: make crash

  # The whole release, published nowhere, and its packages installed (§5.4):
  # on every push, and on a pull request that touches what a release is made of.
  release-dry-run:
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
          fetch-depth: 0
      - name: Does this change touch the release?
        id: touched
        env:
          BASE: ${{ github.event.pull_request.base.sha }}
        run: |
          if [ "$GITHUB_EVENT_NAME" != pull_request ] ||
            git diff --name-only "$BASE" HEAD | grep -Eq '^(\.goreleaser\.yaml|Makefile|go\.(mod|sum)|packaging/|contrib/|cmd/kissmirror/|internal/config/|\.github/)'; then
            echo "run=true" >> "$GITHUB_OUTPUT"
          fi
      - if: steps.touched.outputs.run
        uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - if: steps.touched.outputs.run
        uses: anchore/sbom-action/download-syft@3ad7283483fc7af8ff2b4ea19663c2d5ca935e26 # v0.24.2
        with:
          syft-version: ${{ env.SYFT_VERSION }}
      # The builder the release's publish job has: the image build and its
      # SBOM attestation need buildx, which a runner's default driver lacks.
      - if: steps.touched.outputs.run
        uses: docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069 # v4.4.1
      - if: steps.touched.outputs.run
        uses: goreleaser/goreleaser-action@f06c13b6b1a9625abc9e6e439d9c05a8f2190e94 # v7.2.3
        with:
          version: ${{ env.GORELEASER_VERSION }}
          install-only: true
      - if: steps.touched.outputs.run
        run: make release-snapshot GORELEASER=goreleaser
      - if: steps.touched.outputs.run
        run: make package-test

  # Every commit of a pull request is signed off (CONTRIBUTING.md). The
  # history before launch is not checked: only a pull request's own commits are.
  dco:
    if: github.event_name == 'pull_request'
    runs-on: ubuntu-24.04
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
          fetch-depth: 0
      - env:
          BASE: ${{ github.event.pull_request.base.sha }}
          HEAD: ${{ github.event.pull_request.head.sha }}
        run: .github/scripts/dco.sh "$BASE" "$HEAD"

  # The edge image (§4.5), once everything above passed on a push to main.
  # unit-arm64 is skipped while the repository is private, which is not a
  # failure. Signed and attested once the repository is public (§6, §7.1).
  edge:
    needs: [lint, unit, unit-arm64, fuzz, e2e-quick, crash, release-dry-run]
    if: >-
      ${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/main'
      && !contains(needs.*.result, 'failure') }}
    runs-on: ubuntu-24.04
    permissions:
      contents: read
      packages: write
      id-token: write
      attestations: write
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
          fetch-depth: 0
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - uses: docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069 # v4.4.1
      - uses: docker/login-action@dbcb813823bdd20940b903addbd779551569679f # v4.6.0
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - uses: goreleaser/goreleaser-action@f06c13b6b1a9625abc9e6e439d9c05a8f2190e94 # v7.2.3
        with:
          version: ${{ env.GORELEASER_VERSION }}
          install-only: true
      - run: make edge-image GORELEASER=goreleaser EDGE_PUSH=1
      - name: The pushed image's digest
        id: image
        run: echo "digest=$(jq -r '."containerimage.digest"' dist/edge-metadata.json)" >> "$GITHUB_OUTPUT"
      - if: ${{ !github.event.repository.private }}
        uses: sigstore/cosign-installer@6f9f17788090df1f26f669e9d70d6ae9567deba6 # v4.1.2
        with:
          cosign-release: ${{ env.COSIGN_VERSION }}
      - name: Sign the image
        if: ${{ !github.event.repository.private }}
        env:
          DIGEST: ${{ steps.image.outputs.digest }}
        run: cosign sign --yes --recursive "ghcr.io/zone33hq/kissmirror@$DIGEST"
      - if: ${{ !github.event.repository.private }}
        uses: actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8 # v4.2.2
        with:
          subject-name: ghcr.io/zone33hq/kissmirror
          subject-digest: ${{ steps.image.outputs.digest }}
          push-to-registry: true
```

- [ ] **Step 4: `nightly.yml`**

`.github/workflows/nightly.yml`:

```yaml
# The nightly run (CI spec §3.2): the full client matrix, the upgrade matrix,
# the development distributions, the live suites and long fuzzing. None blocks
# anything; a failure opens an issue labelled nightly and a success closes it.
# While the repository is private, only a manual run does anything: the
# organisation's free minutes would not last a month of nights (§7.1).
name: nightly

on:
  schedule:
    - cron: "0 3 * * *"
  workflow_dispatch:

permissions:
  contents: read

jobs:
  # A scheduled run's event does not say whether the repository is private.
  gate:
    runs-on: ubuntu-24.04
    outputs:
      run: ${{ steps.gate.outputs.run }}
    steps:
      - id: gate
        env:
          GH_TOKEN: ${{ github.token }}
        run: |
          private=$(gh api "repos/$GITHUB_REPOSITORY" --jq .private)
          if [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] || [ "$private" = false ]; then
            echo "run=true" >> "$GITHUB_OUTPUT"
          fi

  # One job per suite, so that each failing suite gets its own issue: the
  # report sees a job's result, not a matrix leg's. The steps are shared.
  e2e:
    needs: gate
    if: needs.gate.outputs.run
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    env:
      TARGET: e2e
      KISSMIRROR_E2E_REQUIRE: "1"
    steps: &suite
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - uses: ./.github/actions/image-source
        with:
          mirror: ${{ vars.KISSMIRROR_CI_MIRROR }}
          mirror-token: ${{ secrets.KISSMIRROR_CI_TOKEN }}
          dockerhub-username: ${{ vars.DOCKERHUB_USERNAME }}
          dockerhub-token: ${{ secrets.DOCKERHUB_TOKEN }}
      - run: make "$TARGET"

  e2e-upgrade:
    needs: gate
    if: needs.gate.outputs.run
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    env:
      TARGET: e2e-upgrade
      KISSMIRROR_E2E_REQUIRE: "1"
    steps: *suite

  e2e-edge:
    needs: gate
    if: needs.gate.outputs.run
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    env:
      TARGET: e2e-edge
      KISSMIRROR_E2E_REQUIRE: "1"
    steps: *suite

  e2e-live:
    needs: gate
    if: needs.gate.outputs.run
    runs-on: ubuntu-24.04
    timeout-minutes: 100
    env:
      TARGET: e2e-live
      KISSMIRROR_E2E_REQUIRE: "1"
    steps: *suite

  e2e-demo:
    needs: gate
    if: needs.gate.outputs.run
    runs-on: ubuntu-24.04
    timeout-minutes: 80
    env:
      TARGET: e2e-demo
      KISSMIRROR_E2E_REQUIRE: "1"
    steps: *suite

  fuzz:
    needs: gate
    if: needs.gate.outputs.run
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    strategy:
      fail-fast: false
      matrix:
        shard: [1, 2, 3, 4]
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - run: make fuzz FUZZTIME=2m FUZZ_SHARD=${{ matrix.shard }}/4

  report:
    needs: [gate, e2e, e2e-upgrade, e2e-edge, e2e-live, e2e-demo, fuzz]
    if: ${{ !cancelled() && needs.gate.outputs.run }}
    runs-on: ubuntu-24.04
    permissions:
      contents: read
      issues: write
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - env:
          GH_TOKEN: ${{ github.token }}
          NEEDS: ${{ toJSON(needs) }}
          RUN_URL: ${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}
        run: .github/scripts/nightly-report.sh
```

The suites are separate jobs sharing their steps through a YAML anchor, so that each failing suite gets its own issue: `needs` gives a job's result, not a matrix leg's.

- [ ] **Step 5: `release.yml`**

`.github/workflows/release.yml`:

```yaml
# A release (CI spec §4.1), on a pushed tag vX.Y.Z or vX.Y.Z-rc.N: the gate,
# the full client matrix, the build and publish (after the maintainer approves
# the release environment), then the published release checked the way a user
# would. Signing and attestations run once the repository is public (§6, §7.1).
name: release

on:
  push:
    tags: ["v*"]

permissions:
  contents: read

concurrency:
  group: release-${{ github.ref }}

env:
  GORELEASER_VERSION: v2.18.2
  SYFT_VERSION: v1.52.0
  COSIGN_VERSION: v3.1.3

jobs:
  gate:
    runs-on: ubuntu-24.04
    permissions:
      contents: read
      actions: read
    outputs:
      version: ${{ steps.gate.outputs.version }}
      prerelease: ${{ steps.gate.outputs.prerelease }}
      latest: ${{ steps.gate.outputs.latest }}
      move_major: ${{ steps.gate.outputs.move_major }}
    steps:
      # The gate's own `git fetch` of main and release/* (release-gate.sh) needs
      # the token while the repository is private; this job's token is
      # contents: read only, so the checkout must keep it.
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: true
          fetch-depth: 0
      - id: gate
        env:
          GH_TOKEN: ${{ github.token }}
        run: .github/scripts/release-gate.sh

  # §13.1 of the step-1 spec: the full offline matrix blocks a release.
  matrix:
    needs: gate
    runs-on: ubuntu-24.04
    timeout-minutes: 60
    strategy:
      fail-fast: false
      matrix:
        target: [e2e, e2e-upgrade]
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - uses: ./.github/actions/image-source
        with:
          mirror: ${{ vars.KISSMIRROR_CI_MIRROR }}
          mirror-token: ${{ secrets.KISSMIRROR_CI_TOKEN }}
          dockerhub-username: ${{ vars.DOCKERHUB_USERNAME }}
          dockerhub-token: ${{ secrets.DOCKERHUB_TOKEN }}
      - run: make ${{ matrix.target }}
        env:
          KISSMIRROR_E2E_REQUIRE: "1"

  publish:
    needs: [gate, matrix]
    runs-on: ubuntu-24.04
    environment: release
    permissions:
      contents: write
      packages: write
      id-token: write
      attestations: write
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
          fetch-depth: 0
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - uses: docker/setup-buildx-action@f87e5991a6d7451dcb8d9637bfbc97413f497069 # v4.4.1
      - uses: docker/login-action@dbcb813823bdd20940b903addbd779551569679f # v4.6.0
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - uses: anchore/sbom-action/download-syft@3ad7283483fc7af8ff2b4ea19663c2d5ca935e26 # v0.24.2
        with:
          syft-version: ${{ env.SYFT_VERSION }}
      - name: The release notes
        env:
          VERSION: ${{ needs.gate.outputs.version }}
        run: |
          . .github/scripts/release-lib.sh
          case "$VERSION" in *-rc.*) section=Unreleased ;; *) section=$VERSION ;; esac
          changelog_section "$section" CHANGELOG.md > "$RUNNER_TEMP/release-notes.md"
      - uses: goreleaser/goreleaser-action@f06c13b6b1a9625abc9e6e439d9c05a8f2190e94 # v7.2.3
        with:
          version: ${{ env.GORELEASER_VERSION }}
          args: release --clean --release-notes ${{ runner.temp }}/release-notes.md
        env:
          GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}
          KISSMIRROR_LATEST: ${{ needs.gate.outputs.latest }}
          KISSMIRROR_MOVE_MAJOR: ${{ needs.gate.outputs.move_major }}
      - name: The image's digest
        id: image
        env:
          VERSION: ${{ needs.gate.outputs.version }}
        run: |
          digest=$(docker buildx imagetools inspect "ghcr.io/zone33hq/kissmirror:$VERSION" --format '{{json .Manifest}}' | jq -r .digest)
          echo "digest=$digest" >> "$GITHUB_OUTPUT"
      - if: ${{ !github.event.repository.private }}
        uses: sigstore/cosign-installer@6f9f17788090df1f26f669e9d70d6ae9567deba6 # v4.1.2
        with:
          cosign-release: ${{ env.COSIGN_VERSION }}
      - name: Sign the checksums and the image
        if: ${{ !github.event.repository.private }}
        env:
          GH_TOKEN: ${{ github.token }}
          DIGEST: ${{ steps.image.outputs.digest }}
        run: |
          cosign sign-blob --yes --bundle dist/checksums.txt.sigstore.json dist/checksums.txt
          gh release upload "$GITHUB_REF_NAME" dist/checksums.txt.sigstore.json
          cosign sign --yes --recursive "ghcr.io/zone33hq/kissmirror@$DIGEST"
      - if: ${{ !github.event.repository.private }}
        uses: actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8 # v4.2.2
        with:
          subject-path: |
            dist/*.tar.gz
            dist/*.deb
            dist/*.rpm
      - if: ${{ !github.event.repository.private }}
        uses: actions/attest-build-provenance@4d101475d8b20a2381f78447822ac1eab6504dd8 # v4.2.2
        with:
          subject-name: ghcr.io/zone33hq/kissmirror
          subject-digest: ${{ steps.image.outputs.digest }}
          push-to-registry: true

  # The published release, checked on each architecture as a user would. arm64
  # runners are free for public repositories only (§7.1).
  verify:
    needs: [gate, publish]
    runs-on: ${{ matrix.runner }}
    permissions:
      attestations: read
      contents: read
      issues: write
      packages: read
    strategy:
      fail-fast: false
      matrix:
        runner: ${{ fromJSON(github.event.repository.private && '["ubuntu-24.04"]' || '["ubuntu-24.04", "ubuntu-24.04-arm"]') }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e # v7.0.0
        with:
          go-version-file: go.mod
      - uses: sigstore/cosign-installer@6f9f17788090df1f26f669e9d70d6ae9567deba6 # v4.1.2
        with:
          cosign-release: ${{ env.COSIGN_VERSION }}
      - uses: docker/login-action@dbcb813823bdd20940b903addbd779551569679f # v4.6.0
        with:
          registry: ghcr.io
          username: ${{ github.actor }}
          password: ${{ secrets.GITHUB_TOKEN }}
      - env:
          GH_TOKEN: ${{ github.token }}
          VERSION: ${{ needs.gate.outputs.version }}
          SIGNED: ${{ !github.event.repository.private }}
        run: .github/scripts/release-verify.sh "$VERSION" "$SIGNED"
      - name: Mark the release broken
        if: failure()
        env:
          GH_TOKEN: ${{ github.token }}
          RUN_URL: ${{ github.server_url }}/${{ github.repository }}/actions/runs/${{ github.run_id }}
          RUNNER: ${{ matrix.runner }}
        run: |
          gh issue create --title "release $GITHUB_REF_NAME is broken" \
            --body "The published release failed its checks on $RUNNER: $RUN_URL. Do not announce it; fix and release a patch."
```

- [ ] **Step 6: Lint the workflows, with shellcheck on their `run:` blocks**

Run: `make actionlint` (with `shellcheck` on PATH, actionlint also checks every `run:` block; without it: `docker run --rm -v "$PWD:/repo" -w /repo rhysd/actionlint:1.7.12 -no-color`)
Expected: no output, exit 0.

- [ ] **Step 7: Commit**

```bash
git add .github Makefile
git commit -s -m "ci: GitHub Actions: lint, unit (amd64, and arm64 once public), four fuzz shards, the quick matrix through the demo instance, crash, a release dry run with package tests and the DCO check on every pull request; the edge image from a green main; nightly suites that open issues; a tag release gated, fully tested, approved, published, signed once public, and verified per architecture" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

### Task 8: Renovate, `RELEASING.md` and release verification in `SECURITY.md`

**Files:**
- Create: `renovate.json`, `RELEASING.md`
- Modify: `SECURITY.md` (a "Verifying a release" section before "For operators")

- [ ] **Step 1: Renovate**

`renovate.json`:

```json
{
  "$schema": "https://docs.renovatebot.com/renovate-schema.json",
  "description": "Dependency updates (CI spec \u00a73.3): Go modules, the GitHub Actions pinned by commit, and the client matrix's image digests.",
  "extends": [
    "config:recommended",
    "helpers:pinGitHubActionDigests"
  ],
  "schedule": [
    "before 6am on monday"
  ],
  "customManagers": [
    {
      "description": "A matrix row's image, tag and digest (test/e2e/matrix.yaml).",
      "customType": "regex",
      "managerFilePatterns": [
        "/^test/e2e/matrix\\.yaml$/"
      ],
      "matchStrings": [
        "image: (?<depName>[^\\s#]+)\\n\\s+tag: \"?(?<currentValue>[^\"\\s#]+)\"?[^\\n]*\\n\\s+digest: (?<currentDigest>sha256:[a-f0-9]{64})",
        "ref: (?<depName>[^\\s:#]+):(?<currentValue>[^\\s#]+)[^\\n]*\\n\\s+digest: (?<currentDigest>sha256:[a-f0-9]{64})"
      ],
      "datasourceTemplate": "docker"
    },
    {
      "description": "A matrix base named without a tag, which is latest (test/e2e/matrix.yaml).",
      "customType": "regex",
      "managerFilePatterns": [
        "/^test/e2e/matrix\\.yaml$/"
      ],
      "matchStrings": [
        "ref: (?<depName>[^\\s:#]+)\\s*(?:#[^\\n]*)?\\n\\s+digest: (?<currentDigest>sha256:[a-f0-9]{64})"
      ],
      "currentValueTemplate": "latest",
      "datasourceTemplate": "docker"
    }
  ],
  "packageRules": [
    {
      "description": "A row's tag is the client version it tests, chosen by the client support policy (step-1 spec \u00a713.1): only its digest moves.",
      "matchManagers": [
        "custom.regex"
      ],
      "matchUpdateTypes": [
        "major",
        "minor",
        "patch"
      ],
      "enabled": false
    },
    {
      "description": "The matrix's digests, in one weekly pull request.",
      "matchManagers": [
        "custom.regex"
      ],
      "matchUpdateTypes": [
        "digest"
      ],
      "groupName": "client matrix image digests"
    },
    {
      "matchManagers": [
        "github-actions"
      ],
      "groupName": "GitHub Actions"
    },
    {
      "matchManagers": [
        "gomod"
      ],
      "groupName": "Go modules"
    }
  ],
  "postUpdateOptions": [
    "gomodTidy"
  ]
}
```

Run: `npx --yes --package renovate@latest renovate-config-validator renovate.json`
Expected: `Config validated successfully`.

- [ ] **Step 2: Every matrix digest is covered**

```bash
python3 - <<'EOF'
import json, re
s = open('test/e2e/matrix.yaml').read(); covered = set()
for cm in json.load(open('renovate.json'))['customManagers']:
    for p in cm['matchStrings']:
        for m in re.finditer(re.sub(r'\(\?<', '(?P<', p), s):
            covered.add(m.start('currentDigest'))
print(len(covered), 'of', len(re.findall(r'digest: sha256:[a-f0-9]{64}', s)))
EOF
```

Expected: `N of N` (210 of 210 on 2026-09-28).

- [ ] **Step 3: `RELEASING.md`**

`RELEASING.md`:

````markdown
# Releasing KissMirror

How a version is published. The pipeline is `.github/workflows/release.yml`;
the design is `docs/superpowers/specs/2026-09-28-kissmirror-ci-release-design.md`.

## A release

1. On `main` (or `release/X.Y` for a patch of an older minor, below), the
   changes are under `## [Unreleased]` in `CHANGELOG.md`, written for users.
2. Rename that heading to the version and its date, and open a new empty
   `## [Unreleased]` above it:

   ```markdown
   ## [Unreleased]

   ## [0.2.0] - 2026-10-14
   ```

3. Commit with `-s`, push, and wait for `ci` to pass on that commit.
4. Tag it and push the tag:

   ```sh
   git tag -s v0.2.0 -m v0.2.0   # or -a without a signing key
   git push origin v0.2.0
   ```

5. The `release` workflow's gate checks the tag, the branch, the green `ci`
   run and the changelog section; the full client matrix runs; then the
   `publish` job waits for your approval of the `release` environment.
6. Approve. The `verify` job then checks the published release on amd64, and
   on arm64 once the repository is public, as a user would. If it fails, it opens an issue "release vX.Y.Z is
   broken": do not announce the release; fix, and release the next patch.

A tag refused by the gate publishes nothing. Delete it (`git push origin
:refs/tags/vX.Y.Z`), fix what it said, and tag again.

## A release candidate

Tag `vX.Y.Z-rc.N` on a green commit while the changes are still under
`## [Unreleased]`: that section becomes the notes. An -rc is a GitHub
prerelease and its image gets the `X.Y.Z-rc.N` tag alone; `latest`, `X.Y` and
`X` do not move. The final release is then cut as above. While the repository
is private, a free organisation's environments have no required reviewers, so
`publish` runs without waiting for an approval.

## A patch of an older minor (LTS)

Patches of a minor that is not the newest are made on `release/X.Y`, branched
from its last tag the first time:

```sh
git switch -c release/0.1 v0.1.3
```

Cherry-pick the fixes (`git cherry-pick -x -s`), add their `CHANGELOG.md`
section, push the branch, wait for `ci`, tag `v0.1.4` on it. Its image moves
`0.1.4` and `0.1`; it moves `0` only if no newer 0.x exists, and `latest`
only if it is the highest version released. Add the same changelog section to
`main`'s `CHANGELOG.md` so the history stays in one place.

## Before a minor release

Run the benchmark on the reference hardware (`make bench-cloud`), commit its
record under `bench/results/`, and link it from the release's changelog
section (CI spec §4.6 and §10).
````

- [ ] **Step 4: `SECURITY.md`**

Insert before `## For operators`:

````markdown
## Verifying a release

Every release is signed without a stored key: the signature's identity is the
release workflow of this repository, vouched for by GitHub, and recorded in
Sigstore's public transparency log. Provenance attestations say which workflow
run built each file. With [cosign](https://docs.sigstore.dev/cosign/) and the
[GitHub CLI](https://cli.github.com/):

```sh
ID='^https://github.com/zone33hq/kissmirror/.github/workflows/release.yml@refs/tags/v'
ISSUER=https://token.actions.githubusercontent.com

# the image
cosign verify ghcr.io/zone33hq/kissmirror:0.1.0 \
  --certificate-identity-regexp "$ID" --certificate-oidc-issuer "$ISSUER"
gh attestation verify oci://ghcr.io/zone33hq/kissmirror:0.1.0 --repo zone33hq/kissmirror

# an archive or a package, next to checksums.txt and checksums.txt.sigstore.json
cosign verify-blob checksums.txt --bundle checksums.txt.sigstore.json \
  --certificate-identity-regexp "$ID" --certificate-oidc-issuer "$ISSUER"
sha256sum --ignore-missing -c checksums.txt
gh attestation verify kissmirror_0.1.0_linux_amd64.tar.gz --repo zone33hq/kissmirror
```

The release workflow runs these same commands against every release it
publishes. The `edge` images are signed by the `ci.yml` workflow instead, so a
policy that names `release.yml` accepts releases only. Each image also carries
its SBOM as an attestation, and each archive and package has an SPDX SBOM next
to it on the release page.
````

- [ ] **Step 5: The whole branch**

Run: `make vet && make test && make scripts-test && make shellcheck && make actionlint && goreleaser check`
Expected: all pass.

- [ ] **Step 6: Commit**

```bash
git add renovate.json RELEASING.md SECURITY.md
git commit -s -m "docs(release): RELEASING.md says how a release, a release candidate and an LTS patch are cut; SECURITY.md says how to verify one; Renovate keeps Go modules, the pinned actions and the matrix's image digests current, never a row's tag" -m "Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
```

---

## After the plan: the first run on GitHub

Not tasks of this plan (they need the repository and its settings), in this order, recorded in the spec §7:

1. Push the branch's commits to `main`. Watch `ci`: every job green; `unit-arm64` skipped (private); `edge` publishes `ghcr.io/zone33hq/kissmirror:edge` unsigned.
2. Set the variables and secrets of spec §3.4 once the demo instance exists; until then, `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN`.
3. Create the `release` environment with the maintainer as required reviewer; tag `v0.1.0-rc.1` to exercise the release path while private (unsigned).
4. At launch: spec §7.2.
5. The step-1 spec's §13.1 "Benchmark" line and its §13.3, which the CI spec amends (§10), exist only in an uncommitted edit of `docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md` in the main checkout (2026-09-28). When that edit is committed, apply the amendment to its Benchmark line: "run in CI on every release" becomes "run by hand on the reference hardware (`make bench-cloud`) before each minor release; the record is committed to `bench/results/` and linked from the release notes (CI spec §4.6)". This plan does not touch that file.

## Executed

Executed subagent-driven on 2026-09-30 in the worktree `launch`, on main b85737a (Plans T and U merged) after the README step (f4ff335: `README.md`, `VISION.md` moved to `docs/VISION.md`, `cmd/kissmirror/readme_test.go`), which the Global Constraints require. Eight tasks, each transcribed with `plantool check` and reviewed (Tasks 1 to 6 and 8 by Sonnet, Task 7 by Opus), then a whole-branch review by Opus, one fix wave, and one scoped re-review.

Rulings made during execution:
- Commit trailers name the model that wrote each commit, not the "Claude Opus 5.5" the blocks show.
- goreleaser, syft, shellcheck and actionlint were installed under `~/.local/kissmirror-tools` from their GitHub releases for the local checks.
- The counts the plan states from 2026-09-28 grew with Plans T and U and are accepted: 46 fuzz targets (shards 12/12/11/11), 243 matrix digests, 452 files in the rename.
- **Task 7 fix round** (0936334), against the release.yml block, the spec's §7.1 being the authority ("release.yml, testable with an -rc tag, unsigned" while private): the `verify` job gains `packages: read`, without which it cannot pull a private ghcr image; the `gate` job's checkout keeps `persist-credentials: true`, without which `release-gate.sh`'s `git fetch` of main and release/* has no credentials while the repository is private.

Final review (Opus, base b85737a): ready with fixes; no Critical.
- **I-1** (edc6cf8): the image-source action's `docker login` failed the step under `bash -eo pipefail` when the demo instance was down or its token refused, which failed every same-repository pull request, the release matrix and every nightly, against spec §3.4; each login is now a condition that falls through to Docker Hub (only when both its username and token are set) or to anonymous pulls with a `::warning::` saying why. Also: `cosign sign --recursive` on the edge image (spec §6.1); `attestations: read` on `verify`; `docker/setup-buildx-action` on `release-dry-run`, which runs `dockers_v2` with `sbom: true` and had been proven only on Docker Desktop.
- **I-2** (b6add22): a snippet's base image went through the mirror by tag, unpinned, against §3.4's integrity claim; `checkBases` now pulls a base with a recorded digest as `<mirror>/<name>@<digest>` (`baseMirrorRef`, unit-tested) and tags it under its name, falling back to the tag pull and saying so; the drift note is skipped when the base was pinned. No quick-tier row has bases: the path ran end to end in the targeted `docker-python` check against a local KissMirror, and runs in the full matrix.
- **I-3** (902d876): the CI spec records the twelve rulings, the Task 7 fix round and this wave, section by section, with a dated §12; its status line says the branch executed it.
- **M-1** (e259de0): the `init` hook of `.goreleaser.yaml` passes the version ldflag, so the packaged `/etc/kissmirror/kissmirror.yaml` no longer says "(kissmirror dev)".
- **M-4, M-5, M-6** (32327e8): `RELEASING.md` says verify runs on arm64 once public and that a private `-rc` publishes without an approval pause; `AGENTS.md` and `CONTRIBUTING.md` carry the changelog rule the gate depends on.
- The fix wave ran `make vet`, `make test`, `make scripts-test`, `make shellcheck`, `make actionlint`, `goreleaser check`, `make e2e-quick` with and without `KISSMIRROR_E2E_IMAGE_MIRROR`, and `make crash`: all green.

Deferred minors, not blocking: no `timeout-minutes` on the jobs (values wait for a first real run); the push concurrency group can drop a pending intermediate run, which the gate then refuses safely; a signing failure after GoReleaser has published opens no issue; the two verify legs can each open a "broken" issue; the nightly report searches for a "gate" issue; the anonymous warning's reason ignores a failed Docker Hub login; `postinstall.sh` prints the first-install message on deb `abort-*`; `postremove.sh` prints the data reminder on purge only; `CHANGELOG.md`'s Unreleased entry claims signing a private `-rc` does not have; renovate's `ref:` regex would misparse a registry with a port (no such row); a `Fuzz` function in a build-tagged `_test.go` would pass `test/repo` yet fail `make fuzz`; spec §4.1 still says "jobs 3 and 4" for what are steps of `publish`; one `RELEASING.md` line is unwrapped; the commit 32327e8 subject has no scope.

Watch on the first GitHub run: `release-dry-run` with the buildx builder and `sbom: true` on a hosted runner; the full matrix's disk and time on a hosted runner before tagging `v0.1.0-rc.1`; `gh attestation verify` once public.

Re-sync: the blocks of the files the fix round and the fix wave changed were replaced with the branch's content, so that the plan's blocks are the merged code again: Task 3 `test/e2e/imagemirror_test.go` and `imagemirror_ref_test.go`; Task 4 `.goreleaser.yaml` (the full block, as before); Task 7 `.github/actions/image-source/action.yml`, `.github/workflows/ci.yml` and `release.yml`; Task 8 `RELEASING.md`. Task 3's `docker_test.go` prose block keeps `pull` as written; `pullPinnedBase` and the `checkBases` hook are on the branch only. `AGENTS.md`, `CONTRIBUTING.md` and the spec are not blocks of this plan.
