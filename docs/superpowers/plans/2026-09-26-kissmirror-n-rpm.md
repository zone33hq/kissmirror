# KissMirror Plan N — RPM Pull-Through Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Step 7 of KissMirror: `dnf` (4 and 5) and `yum` on Rocky Linux, AlmaLinux, CentOS Stream, Fedora, EPEL, Oracle Linux, Red Hat UBI and Amazon Linux 2023, and on the Docker CE, Microsoft, PostgreSQL, NodeSource and HashiCorp repositories, go through the mirror; a package file is fetched once, verified by sha256 against a `primary.xml` the mirror served, and served from disk after.

**Architecture:** A new format, `internal/format/rpm`, sorts every path into five classes (listing, anchor, index, package, other). `repomd.xml` is a revalidated page; each generation the mirror serves is noted per root in a bounded registry. An index file is served as the immutable object the served `repomd.xml` names, verified by its checksum; a package miss looks its resolved path up in the tables of the root's primary indexes (gzip, xz or zstd, read as a bounded stream into an LRU bounded by `rpm.index_cache`), and fills it with the engine's existing hash check. Signatures pass through; clients are pointed at the mirror with `baseurl=` by the guides, which rewrite each image's own repository files. No engine change.

**Tech Stack:** Go 1.26; one new module dependency, `github.com/klauspost/compress` (its `zstd` package only; the user's decision of 2026-09-26), because Fedora, EPEL 10 and Docker CE compress their primary index with zstd; xz through the vendored `internal/xz`. The fixture repositories are built by `gen.sh` with `rpmbuild`, `rpmsign`, `createrepo_c` and `gpg` in a pinned Fedora 43 container; its output is committed.

**Spec:** `docs/superpowers/specs/2026-09-26-kissmirror-rpm-design.md`, with its §12 (the amendments made by the drafting, the integration against real clients and the review, authoritative where the sections above it differ). It extends the step-1 spec, the defaults spec (the catalogue), and reuses the apt spec's anchor and the apk spec's registry, lookup and bounds (with the apk spec's §12).

**Base and landing:** drafted and verified against `c85a259` (main with Plan K, auth). Plan O (Maven) is drafted in parallel on the same base and is rebased onto this plan before its own verification; this plan lands first.

**How this plan was made:** as Plans B to L: the code was written and tested first in a scratch copy, by two drafting agents in parallel (the format and its configuration, run against the real upstreams on twelve real images and Fedora Rawhide; the signed fixture, the harness, the matrix rows and the live case), merged, integrated by a third against the real `dnf` clients of the matrix (which found a real race: an index fetched twice when a client asked for it while its `repomd.xml` was being revalidated), reviewed whole by Opus with probes (two Critical memory bugs in the XML readers, two ways for an anonymous client to burn CPU and upstream requests, all fixed with tests that fail without the fix), re-reviewed on the fixes, verified task by task on a clean checkout (each task's tests fail before its code and pass after; the end state equals the draft), race-run on macOS and on Linux as root and as uid 1000, and only then assembled: every code block below is a tested file, byte for byte, and the fixture repositories are one base64 block of the tested files.

**How it was executed:** subagent-driven on the branch `worktree-plan-n-rpm` from `cdbecab`: Haiku implementers transcribed each task byte for byte, Sonnet (Tasks 1, 2, 4) and Opus (Task 3) reviewers gated each task, and an Opus final review probed the branch with the race detector, a minute of fuzzing per target, the quick matrix and the live case against the thirteen upstreams. Task 3's review replaced a sleep used as synchronisation in a test with an unexported hook the test waits on; the final review found that the Fedora rows reached Fedora's and Cisco's hosts (the guide leaves Cisco's codecs repository alone by design), so the rows now disable that repository themselves, and it reworded the http pitfall to say what plain http does not protect. This document was re-assembled from the branch afterwards, so its blocks are the executed code, verified again task by task.

## Global Constraints

- Go `1.26`. Module path `github.com/jonhicks/kissmirror`. One new module dependency, `github.com/klauspost/compress` (only `zstd` is imported), added in Task 3 by the `go.mod` and `go.sum` blocks.
- The binary builds with `CGO_ENABLED=0`; only the race-detector test run sets `CGO_ENABLED=1`. `gofmt -l .` prints nothing; `go vet` is silent with and without `-tags e2e,live,crash,bench`.
- Tests pass on macOS and on Linux. A task that touches `internal/format/rpm` is run three times under `-race` before it is committed. **No sleep as synchronisation in tests** (stalls and holds released by the test, `eventually`).
- **Nothing unverified is stored** (rpm spec §2, §4.3, §4.4): an index file is stored only when it matches the checksum a served `repomd.xml` gives; a package only when it matches the checksum a served `primary.xml` gives; anything else is proxied with `ServePassthrough`. The mirror never verifies or rewrites a signature.
- **Every read of upstream data is bounded** (rpm spec §4.4, §12): decompressed text at 64 × `rpm.index_cache`; tokens at 64 KiB, nesting at 64, each kept field at 1 KiB; XML directives refused; zstd windows at 64 MiB; at most 2 primary indexes parsed at once; unreadable, oversize and failed indexes remembered (bounded).
- **Every set an anonymous request can grow is bounded**: the registry (8 generations per root, 4096 roots per repo), the LRU, the remembered sets, the events (once per repo for anything a made-up path can trigger).
- **Listings are never stored**: a path ending in `/`, or whose last segment names a directory (no dot, or only digits after its last dot).
- **Read-only.** Any method other than `GET` and `HEAD` answers 405 with `Allow: GET, HEAD`.
- Errors are prefixed with the package name (`rpm: …`); configuration errors name the key (`rpm.index_cache: …`). Comments say why, in full sentences, with spec references (`rpm spec §x`); English; no em-dashes.
- Shared files only gain lines where they can (Plan O lands on top of this plan).
- Commit after every task with a conventional-commit message.
- **Code blocks introduced by ``Create `path`:`` or ``Replace `path`:`` are complete files.** Write them exactly as given; a replaced file is overwritten whole. YAML, templates, goldens, test data, `go.mod` and `go.sum` follow the same rule. The fixture repositories are unpacked from their block, never regenerated (`gen.sh` makes a new key on every run).

## Review Focus

- **A hostile or huge primary index** from a configured upstream (a DOCTYPE with a comment inside, a `<name>` split into millions of CDATA runs, 4 GiB of text, a zstd frame declaring a huge window): refused or bounded in memory and CPU, never blowing the heap. Pinned by `TestDirectiveRefused`, `TestFieldBound`, `TestTokenBound`, the allocation ceiling of `FuzzRPMPrimary` and `FuzzRPMRepomd`, and `TestParsesBounded` (Task 3).
- **An index asked for while its `repomd.xml` is being revalidated after a push** (dnf asks for the new primary at once): served verified and stored, never fetched twice. Pinned by `TestIndexWhileItsRepomdIsRevalidated` (Task 3) and the `rpm-push` row (Task 4).
- **Made-up package names from an anonymous client**: no older primary parsed or fetched again, at most two parses at once, a failed fetch remembered, one event per repo. Pinned by `TestOlderGenerationsHeldTablesOnly`, `TestParsesBounded`, `TestParseSlotLeftWithTheRequest` (Task 3).
- **Each image's own repository files** (Rocky's commented `baseurl`, Fedora and CentOS Stream metalinks, UBI's `baseurl = `, Oracle's `$ociregion`, Amazon's `mirror.list` and blobstore, Rawhide's `/usr/share/dnf5/repos.d`): rewritten to the mirror, and nothing trusted unchecked (epel-release from the distribution's signed extras). Pinned by the guides' tests over the real `.repo` files in `testdata/repos/` (Task 2) and every rpm row of the matrix, which runs the snippets verbatim (Task 4).
- **Amazon Linux's packages outside their root** (`../../../../blobstore/<sha>/`): verified and stored under the resolved path, and an `href` leaving the upstream's path space never followed. Pinned by the lookup tests (Task 3) and the `rpm-amazonlinux2023` row (Task 4).

---

## File Structure

One line per file the plan creates or replaces (tests sit beside their code; the task number says where):

```
internal/config/rpm_test.go                              Task 1
internal/config/apt_test.go                              (replaced) Task 1
internal/config/catalogue_test.go                        (replaced) Task 1
internal/config/oci_test.go                              (replaced) Task 1
internal/config/resolve_test.go                          (replaced) Task 1
internal/config/starter_test.go                          (replaced) Task 1
cmd/kissmirror/init_cmd_test.go                          (replaced) Task 1
cmd/kissmirror/testdata/init.golden                      (replaced) Task 1
cmd/kissmirror/testdata/presets.golden                   (replaced) Task 1
internal/config/config.go                                (replaced) Task 1
internal/config/rpm.go                                   Task 1
internal/config/raw.go                                   (replaced) Task 1
internal/config/resolve.go                               (replaced) Task 1
internal/config/show.go                                  (replaced) Task 1
internal/config/defaults.yaml                            (replaced) Task 1
internal/format/rpm/guides_test.go                       Task 2
internal/format/rpm/testdata/repos/                      Task 2
internal/format/rpm/guides.go                            Task 2
internal/format/rpm/guides/almalinux.tmpl                Task 2
internal/format/rpm/guides/amazonlinux.tmpl              Task 2
internal/format/rpm/guides/centos-stream.tmpl            Task 2
internal/format/rpm/guides/common.tmpl                   Task 2
internal/format/rpm/guides/docker-ce-rpm.tmpl            Task 2
internal/format/rpm/guides/dockerfile.tmpl               Task 2
internal/format/rpm/guides/epel.tmpl                     Task 2
internal/format/rpm/guides/fedora.tmpl                   Task 2
internal/format/rpm/guides/hashicorp.tmpl                Task 2
internal/format/rpm/guides/microsoft-rpm.tmpl            Task 2
internal/format/rpm/guides/nodesource-rpm.tmpl           Task 2
internal/format/rpm/guides/oracle.tmpl                   Task 2
internal/format/rpm/guides/postgresql-rpm.tmpl           Task 2
internal/format/rpm/guides/private.tmpl                  Task 2
internal/format/rpm/guides/rocky.tmpl                    Task 2
internal/format/rpm/guides/ubi.tmpl                      Task 2
internal/format/rpm/build_test.go                        Task 3
internal/format/rpm/harness_test.go                      Task 3
internal/format/rpm/repomd_test.go                       Task 3
internal/format/rpm/primary_test.go                      Task 3
internal/format/rpm/fuzz_test.go                         Task 3
internal/format/rpm/handler_test.go                      Task 3
internal/format/rpm/anchor_test.go                       Task 3
internal/format/rpm/lookup_test.go                       Task 3
internal/format/rpm/package_test.go                      Task 3
internal/format/rpm/sendfile_test.go                     Task 3
cmd/kissmirror/rpm_cmd_test.go                           Task 3
cmd/kissmirror/serve_rpm_test.go                         Task 3
internal/format/rpm/testdata/repomd/                     Task 3
go.mod                                                   (replaced) Task 3
go.sum                                                   (replaced) Task 3
internal/format/rpm/decompress.go                        Task 3
internal/format/rpm/repomd.go                            Task 3
internal/format/rpm/primary.go                           Task 3
internal/format/rpm/rpm.go                               Task 3
internal/format/rpm/handler.go                           Task 3
internal/format/rpm/lookup.go                            Task 3
internal/format/rpm/package.go                           Task 3
internal/format/rpm/events.go                            Task 3
cmd/kissmirror/formats.go                                (replaced) Task 3
test/e2e/fixture/rpm_test.go                             Task 4
test/e2e/fixture/rpm/gen.sh                              Task 4
test/e2e/fixture/rpm.go                                  Task 4
test/e2e/rpm_test.go                                     Task 4
test/e2e/apk_test.go                                     (replaced) Task 4
test/e2e/e2e_test.go                                     (replaced) Task 4
test/e2e/instance_test.go                                (replaced) Task 4
test/e2e/matrix.yaml                                     (replaced) Task 4
test/e2e/matrix_test.go                                  (replaced) Task 4
test/e2e/oci_test.go                                     (replaced) Task 4
test/e2e/rows_test.go                                    (replaced) Task 4
test/live/rpm_test.go                                    Task 4
Makefile                                                 (replaced) Task 4
test/e2e/fixture/rpm/{RPM-GPG-KEY-kissmirror-test,empty,extras,g1,g2,packages,tampered} Task 4
```

---

### Task 1: Configuration: format rpm, thirteen presets and catalogue entries, rpm.index_cache

`format: rpm` is accepted, with a default `ttl` of 5 minutes (rpm spec §5.2). Thirteen presets go into the embedded defaults (rpm spec §5.1: eight distributions with EPEL, five third-party repositories; `-rpm` suffixes where apt already has the name), and thirteen catalogue entries with their notes, which exist only once listed under `repos:` (defaults spec). The top-level `rpm:` block has one key, `index_cache`, a size, default `64MiB`, refused with a key-named message when it does not parse or is not positive. `file_hosts` becomes valid on rpm upstreams. `config show` always writes the `rpm:` block. `kissmirror init` and `kissmirror presets` pick the entries up with no code of their own, so their goldens change here.

**Files:**
- Replace: `internal/config/config.go`
- Create: `internal/config/rpm.go`
- Replace: `internal/config/raw.go`
- Replace: `internal/config/resolve.go`
- Replace: `internal/config/show.go`
- Replace: `internal/config/defaults.yaml`
- Test: `internal/config/rpm_test.go`
- Test: `internal/config/apt_test.go` (replace)
- Test: `internal/config/catalogue_test.go` (replace)
- Test: `internal/config/oci_test.go` (replace)
- Test: `internal/config/resolve_test.go` (replace)
- Test: `internal/config/starter_test.go` (replace)
- Test: `cmd/kissmirror/init_cmd_test.go` (replace)
- Test: `cmd/kissmirror/testdata/init.golden` (replace)
- Test: `cmd/kissmirror/testdata/presets.golden` (replace)

**Interfaces:**
- Consumes: `Size` and its parser, `resolveRepo`, `resolveUpstream`, `showDoc`, the catalogue.
- Produces: `const FormatRPM = "rpm"`; `Config.RPM RPM`; `type RPM struct{ IndexCache Size }`; `const DefaultRPMIndexCache = Size(64 << 20)`; `defaultTTL[FormatRPM] = 5m`; the thirteen presets and catalogue entries of rpm spec §5.1.

- [ ] **Step 1: Write the failing tests**

Create `internal/config/rpm_test.go`:

```go
package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// rpmPresets are the thirteen rpm presets of the rpm spec §5.1 and their
// URLs.
var rpmPresets = map[string]string{
	"dl.rockylinux.org":          "https://dl.rockylinux.org/pub/rocky/",
	"repo.almalinux.org":         "https://repo.almalinux.org/almalinux/",
	"mirror.stream.centos.org":   "https://mirror.stream.centos.org/",
	"dl.fedoraproject.org":       "https://dl.fedoraproject.org/pub/fedora/linux/",
	"dl.fedoraproject.org-epel":  "https://dl.fedoraproject.org/pub/epel/",
	"yum.oracle.com":             "https://yum.oracle.com/repo/OracleLinux/",
	"cdn-ubi.redhat.com":         "https://cdn-ubi.redhat.com/content/public/ubi/dist/",
	"cdn.amazonlinux.com":        "https://cdn.amazonlinux.com/",
	"download.docker.com-rpm":    "https://download.docker.com/linux/",
	"packages.microsoft.com-rpm": "https://packages.microsoft.com/",
	"download.postgresql.org":    "https://download.postgresql.org/pub/repos/yum/",
	"rpm.nodesource.com":         "https://rpm.nodesource.com/",
	"rpm.releases.hashicorp.com": "https://rpm.releases.hashicorp.com/",
}

// rpmRepos are the thirteen catalogue entries of the rpm spec §5.1 and the
// preset each one proxies.
var rpmRepos = map[string]string{
	"rocky":          "dl.rockylinux.org",
	"almalinux":      "repo.almalinux.org",
	"centos-stream":  "mirror.stream.centos.org",
	"fedora":         "dl.fedoraproject.org",
	"epel":           "dl.fedoraproject.org-epel",
	"oracle":         "yum.oracle.com",
	"ubi":            "cdn-ubi.redhat.com",
	"amazonlinux":    "cdn.amazonlinux.com",
	"docker-ce-rpm":  "download.docker.com-rpm",
	"microsoft-rpm":  "packages.microsoft.com-rpm",
	"postgresql-rpm": "download.postgresql.org",
	"nodesource-rpm": "rpm.nodesource.com",
	"hashicorp":      "rpm.releases.hashicorp.com",
}

// The thirteen rpm presets of the rpm spec §5.1, each one in an rpm repo of
// the user's own: no file_hosts (no host redirects its package downloads),
// repomd.xml revalidated every five minutes; and the default index cache.
func TestRPMPresets(t *testing.T) {
	var text strings.Builder
	text.WriteString("data: /d\nrepos:\n")
	i := 0
	for preset := range rpmPresets {
		i++
		text.WriteString("  r" + strings.Repeat("x", i) + ": { format: rpm, upstreams: [ { preset: " + preset + " } ] }\n")
	}
	cfg, err := loadString(t, text.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(rpmPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatRPM || up.Name != up.Preset || up.URL != rpmPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		if len(up.FileHosts) != 0 || len(up.Names) != 0 || up.TTL != (TTL{D: 5 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
	if cfg.RPM.IndexCache != DefaultRPMIndexCache || DefaultRPMIndexCache != 64<<20 {
		t.Errorf("rpm.index_cache = %v, want 64MiB", cfg.RPM.IndexCache)
	}
}

// The thirteen built-in rpm repos (rpm spec §5.1) are catalogue entries:
// they exist only when listed under repos:, each one listed bare is an rpm
// repo on its preset, and its only egress host is the preset's.
func TestRPMBuiltinReposOnlyWhenListed(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { debian: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	for repo := range rpmRepos {
		if cfg.Repo(repo) != nil {
			t.Errorf("%s exists without being listed", repo)
		}
	}
	var names []string
	for _, e := range Catalogue() {
		if e.Format != FormatRPM {
			continue
		}
		names = append(names, e.Name)
		preset := rpmRepos[e.Name]
		host := strings.Split(strings.TrimPrefix(rpmPresets[preset], "https://"), "/")[0]
		if hosts := e.EgressHosts(); !slices.Equal(hosts, []string{host}) {
			t.Errorf("%s: egress hosts %v", e.Name, hosts)
		}
		if e.Note == "" {
			t.Errorf("%s: no note", e.Name)
		}
	}
	if len(names) != len(rpmRepos) {
		t.Errorf("the catalogue has %d rpm entries, want %d: %v", len(names), len(rpmRepos), names)
	}
	for repo, preset := range rpmRepos {
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatRPM ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != preset || r.Upstreams[0].URL != rpmPresets[preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
}

// Every key an rpm repo of the user's own takes (§5.2, §5.3): a company
// repository with auth, several upstreams with a pin on a path, file_hosts,
// aliases, and the rpm block.
func TestRPMKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
rpm: { index_cache: 8MiB }
repos:
  rocky:
  acme-rpm:
    format: rpm
    aliases: ["/repository/rpm-corp"]
    upstreams:
      - name: company
        url: https://rpm.corp
        names: ["9/acme/*"]
        file_hosts: [cdn.corp]
        auth: { username: ci, password_env: RPM_PASSWORD }
      - { preset: dl.rockylinux.org, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"RPM_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.RPM.IndexCache != 8<<20 {
		t.Errorf("rpm.index_cache = %v", cfg.RPM.IndexCache)
	}
	corp := cfg.Repo("acme-rpm")
	if corp == nil || corp.Format != FormatRPM || len(corp.Aliases) != 1 || len(corp.Upstreams) != 2 {
		t.Fatalf("acme-rpm: %+v", corp)
	}
	a, b := corp.Upstreams[0], corp.Upstreams[1]
	if a.URL != "https://rpm.corp/" || a.TTL != (TTL{D: 5 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		!slices.Equal(a.Names, []string{"9/acme/*"}) || !slices.Equal(a.FileHosts, []string{"cdn.corp"}) {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}
}

// config check refuses a bad rpm.index_cache with a key-named message
// (acceptance 7), and the keys an rpm repo does not take.
func TestRPMValidation(t *testing.T) {
	rpm := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: rpm\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"index_cache zero", "data: /d\nrpm: { index_cache: 0 }\n", "rpm.index_cache: must be positive"},
		{"index_cache unparsable", "data: /d\nrpm: { index_cache: lots }\n", "rpm.index_cache: invalid size"},
		{"index_cache negative", "data: /d\nrpm: { index_cache: -1MiB }\n", "rpm.index_cache: invalid size"},
		{"index_cache empty", "data: /d\nrpm: { index_cache: \"\" }\n", "rpm.index_cache: invalid size"},
		{"unknown rpm key", "data: /d\nrpm: { index: 1MiB }\n", "index"},
		{"forever on rpm", rpm(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"rpm preset on apt", "data: /d\nrepos: { tools: { format: apt, upstreams: [ { preset: dl.rockylinux.org } ] } }\n", "is for format"},
		{"apt preset on rpm", "data: /d\nrepos: { tools: { format: rpm, upstreams: [ { preset: download.docker.com } ] } }\n", "is for format"},
		{"library_prefix on rpm", rpm(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"rocky as another format", "data: /d\nrepos: { rocky: { format: apt } }\n", "differs from the built-in repo rocky (rpm)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// config show writes the rpm block always, like apk's, so that a reload of
// its own output keeps this index cache whatever a later default is; and it
// lists the rpm repos like the others.
func TestShowWritesRPM(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\n": "rpm:\n  index_cache: 64MiB\n",
		"data: /d\nrepos: {}\nrpm: { index_cache: 3MiB }\n": "rpm:\n  index_cache: 3MiB\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := show(t, cfg)
		if !strings.Contains(out, want) {
			t.Fatalf("Show does not write %q:\n%s", want, out)
		}
		again, err := loadString(t, out, nil)
		if err != nil {
			t.Fatal(err)
		}
		if again.RPM != cfg.RPM || len(again.Repos) != len(cfg.Repos) {
			t.Errorf("rpm %+v, then %+v; %d repos, then %d", cfg.RPM, again.RPM, len(cfg.Repos), len(again.Repos))
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos: { amazonlinux: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  amazonlinux:\n    format: rpm\n", "preset: cdn.amazonlinux.com", "url: https://cdn.amazonlinux.com/", "ttl: 5m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q", w)
		}
	}
}
```

Replace `internal/config/apt_test.go`:

```go
package config

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// aptPresets are the ten apt presets of the apt spec §5.1 and their URLs.
var aptPresets = map[string]string{
	"deb.debian.org":           "https://deb.debian.org/debian/",
	"deb.debian.org-security":  "https://deb.debian.org/debian-security/",
	"archive.ubuntu.com":       "http://archive.ubuntu.com/ubuntu/",
	"security.ubuntu.com":      "http://security.ubuntu.com/ubuntu/",
	"ports.ubuntu.com":         "http://ports.ubuntu.com/ubuntu-ports/",
	"download.docker.com":      "https://download.docker.com/linux/",
	"packages.microsoft.com":   "https://packages.microsoft.com/",
	"apt.postgresql.org":       "https://apt.postgresql.org/pub/repos/apt/",
	"deb.nodesource.com":       "https://deb.nodesource.com/",
	"ppa.launchpadcontent.net": "https://ppa.launchpadcontent.net/",
}

// aptRepos are the ten built-in apt repos of the apt spec §5.1 and the preset
// each one proxies.
var aptRepos = map[string]string{
	"debian":          "deb.debian.org",
	"debian-security": "deb.debian.org-security",
	"ubuntu":          "archive.ubuntu.com",
	"ubuntu-security": "security.ubuntu.com",
	"ubuntu-ports":    "ports.ubuntu.com",
	"docker-ce":       "download.docker.com",
	"microsoft":       "packages.microsoft.com",
	"postgresql":      "apt.postgresql.org",
	"nodesource":      "deb.nodesource.com",
	"ppa":             "ppa.launchpadcontent.net",
}

// The ten apt presets of the apt spec §5.1, each one in an apt repo of the
// user's own (the only repos the file lists), and the default index cache.
func TestAPTPresets(t *testing.T) {
	var text strings.Builder
	text.WriteString("data: /d\nrepos:\n")
	i := 0
	for preset := range aptPresets {
		fmt.Fprintf(&text, "  r%d: { format: apt, upstreams: [ { preset: %s } ] }\n", i, preset)
		i++
	}
	cfg, err := loadString(t, text.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(aptPresets) {
		t.Fatalf("%d repos", len(cfg.Repos))
	}
	for _, r := range cfg.Repos {
		up := r.Upstreams[0]
		if r.Format != FormatAPT || up.Name != up.Preset || up.URL != aptPresets[up.Preset] {
			t.Errorf("%s: preset %q, name %q, url %q", r.Name, up.Preset, up.Name, up.URL)
		}
		// No preset host redirects its package downloads (§5.1), and release
		// files are revalidated every five minutes (§5.2).
		if len(up.FileHosts) != 0 || len(up.Names) != 0 || up.TTL != (TTL{D: 5 * time.Minute}) ||
			up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: %+v", up.Preset, up)
		}
	}
	if cfg.APT.IndexCache != DefaultAPTIndexCache || DefaultAPTIndexCache != 64<<20 {
		t.Errorf("apt.index_cache = %v, want 64MiB", cfg.APT.IndexCache)
	}
}

// The ten built-in apt repos (apt spec §5.1) are catalogue entries: they
// exist only when listed under repos: (apt spec §10, as amended by the
// defaults first-run spec §8), and each one listed bare is an apt repo on
// its preset. Neither the demo set nor repos: {} has any of them.
func TestAPTBuiltinReposOnlyWhenListed(t *testing.T) {
	for name, text := range map[string]string{
		"no repos:": "data: /d\n",
		"repos: {}": "data: /d\nrepos: {}\n",
		"npm alone": "data: /d\nrepos: { npm: }\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for repo := range aptRepos {
			if cfg.Repo(repo) != nil {
				t.Errorf("%s: %s exists without being listed", name, repo)
			}
		}
	}

	notes := map[string]string{}
	for _, e := range Catalogue() {
		if e.Format == FormatAPT {
			notes[e.Name] = e.Note
		}
	}
	if len(notes) != len(aptRepos) {
		t.Errorf("the catalogue has %d apt entries, want %d: %v", len(notes), len(aptRepos), notes)
	}

	var all strings.Builder
	all.WriteString("data: /d\nrepos:\n")
	for repo, preset := range aptRepos {
		if notes[repo] == "" {
			t.Errorf("%s: not in the catalogue, or no note", repo)
		}
		fmt.Fprintf(&all, "  %s:\n", repo)
		cfg, err := loadString(t, "data: /d\nrepos:\n  "+repo+":\n", nil)
		if err != nil {
			t.Fatalf("%s listed bare: %v", repo, err)
		}
		r := cfg.Repo(repo)
		if len(cfg.Repos) != 1 || r == nil || !r.Builtin || r.Format != FormatAPT ||
			len(r.Upstreams) != 1 || r.Upstreams[0].Preset != preset || r.Upstreams[0].URL != aptPresets[preset] {
			t.Errorf("%s listed bare: %+v", repo, cfg.Repos)
		}
	}
	cfg, err := loadString(t, all.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != len(aptRepos) {
		t.Errorf("the ten listed: %s", cfg.ReposLine())
	}
}

// Every key an apt repo of the user's own takes (§5.2), the ones it refuses,
// and the apt block.
func TestAPTKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
apt: { index_cache: 8MiB }
repos:
  corp:
    format: apt
    aliases: ["/repository/apt-corp"]
    upstreams:
      - name: company
        url: https://apt.corp/ubuntu
        auth: { username: ci, password_env: APT_PASSWORD }
        file_hosts: [cdn.corp]
      - { preset: archive.ubuntu.com, ttl: 1m, not_found_ttl: 2m }
`, map[string]string{"APT_PASSWORD": "s3cret"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APT.IndexCache != 8<<20 {
		t.Errorf("apt.index_cache = %v", cfg.APT.IndexCache)
	}
	corp := cfg.Repo("corp")
	if corp == nil || corp.Format != FormatAPT || len(corp.Aliases) != 1 || len(corp.Upstreams) != 2 {
		t.Fatalf("corp: %+v", corp)
	}
	a, b := corp.Upstreams[0], corp.Upstreams[1]
	if a.URL != "https://apt.corp/ubuntu/" || a.TTL != (TTL{D: 5 * time.Minute}) || a.Auth.Password() != "s3cret" ||
		len(a.FileHosts) != 1 || a.FileHosts[0] != "cdn.corp" {
		t.Errorf("first upstream: %+v", a)
	}
	if b.TTL != (TTL{D: time.Minute}) || b.NotFoundTTL != Duration(2*time.Minute) {
		t.Errorf("second upstream: %+v", b)
	}

	// A number of bytes is a size too.
	cfg, err = loadString(t, "data: /d\napt: { index_cache: 1048576 }\n", nil)
	if err != nil || cfg.APT.IndexCache != 1<<20 {
		t.Fatalf("%v, %v", cfg, err)
	}
}

func TestAPTValidation(t *testing.T) {
	apt := func(upstream string) string {
		return "data: /d\nrepos:\n  corp:\n    format: apt\n    upstreams:\n      - " + upstream + "\n"
	}
	cases := []struct{ name, yaml, want string }{
		{"index_cache zero", "data: /d\napt: { index_cache: 0 }\n", "apt.index_cache: must be positive"},
		{"index_cache unparsable", "data: /d\napt: { index_cache: lots }\n", "apt.index_cache: invalid size"},
		{"index_cache negative", "data: /d\napt: { index_cache: -1MiB }\n", "apt.index_cache: invalid size"},
		{"index_cache empty", "data: /d\napt: { index_cache: \"\" }\n", "apt.index_cache: invalid size"},
		{"unknown apt key", "data: /d\napt: { index: 1MiB }\n", "index"},
		// §5.3 as amended: one repo per archive, no pins.
		{"names on apt", apt(`{ name: a, url: "https://x/", names: ["acme-*"] }`), "repos.corp.upstreams[0].names: apt repos take no names; give a private archive a repo of its own"},
		{"names on a preset", apt(`{ preset: archive.ubuntu.com, names: [noble] }`), "repos.corp.upstreams[0].names: apt repos take no names"},
		{"forever on apt", apt(`{ name: a, url: "https://x/", ttl: forever }`), `"forever" is only allowed for raw`},
		{"apt preset on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { preset: deb.debian.org } ] } }\n", "is for format"},
		{"library_prefix on apt", apt(`{ name: a, url: "https://x/", library_prefix: true }`), "library_prefix only applies to oci repos"},
		{"listen on apt", "data: /d\nrepos: { corp: { format: apt, listen: \":8082\", upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.corp.listen: only an oci repo"},
		{"file_hosts on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", file_hosts: [y] } ] } }\n", "file_hosts only applies to pypi, npm, apt, apk and rpm repos"},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm", "apt", "apk" or "rpm", not "maven"`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// config show writes the apt block always, like oci and admin_ui, so that a
// reload of its own output keeps this index cache whatever a later default
// is; and it lists the apt repos like the others.
func TestShowWritesAPT(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\n": "apt:\n  index_cache: 64MiB\n",
		"data: /d\nrepos: {}\napt: { index_cache: 3MiB }\n": "apt:\n  index_cache: 3MiB\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		out := show(t, cfg)
		if !strings.Contains(out, want) {
			t.Fatalf("Show does not write %q:\n%s", want, out)
		}
		again, err := loadString(t, out, nil)
		if err != nil {
			t.Fatal(err)
		}
		if again.APT != cfg.APT || len(again.Repos) != len(cfg.Repos) {
			t.Errorf("apt %+v, then %+v; %d repos, then %d", cfg.APT, again.APT, len(cfg.Repos), len(again.Repos))
		}
	}
	cfg, err := loadString(t, "data: /d\nrepos: { ubuntu: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, w := range []string{"  ubuntu:\n    format: apt\n", "preset: archive.ubuntu.com", "url: http://archive.ubuntu.com/ubuntu/", "ttl: 5m0s"} {
		if !strings.Contains(out, w) {
			t.Errorf("Show does not write %q", w)
		}
	}
}
```

Replace `internal/config/catalogue_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"
)

// The catalogue is defaults.yaml's catalogue:, in the order the file lists
// it, each entry with its note and its upstreams resolved through the
// presets (defaults first-run spec §2.2). Catalogue panics on invalid
// embedded defaults: this test is what proves they are not.
func TestCatalogue(t *testing.T) {
	cat := Catalogue()
	var names []string
	for _, e := range cat {
		names = append(names, e.Name)
		if e.Note == "" || strings.Contains(e.Note, "\n") {
			t.Errorf("%s: the note must be one line: %q", e.Name, e.Note)
		}
		if len(e.Upstreams) == 0 {
			t.Errorf("%s: no upstream", e.Name)
		}
		for _, u := range e.Upstreams {
			if !strings.HasSuffix(u.URL, "/") || u.Name == "" {
				t.Errorf("%s: upstream not resolved: %+v", e.Name, u)
			}
		}
	}
	want := []string{"pypi", "docker", "ghcr", "quay", "gcr", "mcr", "k8s", "ecr-public", "npm",
		"debian", "debian-security", "ubuntu", "ubuntu-security", "ubuntu-ports",
		"docker-ce", "microsoft", "postgresql", "nodesource", "ppa",
		"alpine", "wolfi", "chainguard",
		"rocky", "almalinux", "centos-stream", "fedora", "epel", "oracle", "ubi", "amazonlinux",
		"docker-ce-rpm", "microsoft-rpm", "postgresql-rpm", "nodesource-rpm", "hashicorp"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("catalogue order: %v, want %v", names, want)
	}
	pypi, docker := cat[0], cat[1]
	if pypi.Format != FormatPyPI || pypi.Note != "the Python Package Index" ||
		pypi.Upstreams[0].URL != "https://pypi.org/simple/" || pypi.Upstreams[0].Preset != "pypi.org" {
		t.Errorf("pypi: %+v %+v", pypi, pypi.Upstreams[0])
	}
	if got := pypi.EgressHosts(); !reflect.DeepEqual(got, []string{"pypi.org", "files.pythonhosted.org"}) {
		t.Errorf("pypi egress hosts: %v", got)
	}
	if docker.Format != FormatOCI || docker.Note != "Docker Hub; the default repo for bare /v2/ paths" || !docker.Upstreams[0].LibraryPrefix {
		t.Errorf("docker: %+v %+v", docker, docker.Upstreams[0])
	}
	if got := docker.EgressHosts(); !reflect.DeepEqual(got, []string{"registry-1.docker.io", "production.cloudflare.docker.com"}) {
		t.Errorf("docker egress hosts: %v", got)
	}
}

// The formats are listed once each, in the order of their first entry: the
// order in which `presets` and `init` group the entries, and the list their
// errors give.
func TestCatalogueFormats(t *testing.T) {
	if got := CatalogueFormats(); !reflect.DeepEqual(got, []string{FormatPyPI, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM}) {
		t.Errorf("formats: %v", got)
	}
	got := CatalogueFormats()
	got[0] = "changed"
	if CatalogueFormats()[0] != FormatPyPI {
		t.Error("a caller changed the formats")
	}
}

// An upstream reaches its URL's host, then its file_hosts and blob_hosts,
// each once; an entry reaches what its upstreams reach, each once.
func TestEgressHosts(t *testing.T) {
	a := &Upstream{URL: "https://a.example/simple/", FileHosts: []string{"b.example", "a.example"}, BlobHosts: []string{"c.example", "b.example"}}
	if got := a.EgressHosts(); !reflect.DeepEqual(got, []string{"a.example", "b.example", "c.example"}) {
		t.Errorf("upstream: %v", got)
	}
	b := &Upstream{URL: "https://d.example/", BlobHosts: []string{"a.example"}}
	if got := (CatalogueEntry{Upstreams: []*Upstream{a, b}}).EgressHosts(); !reflect.DeepEqual(got, []string{"a.example", "b.example", "c.example", "d.example"}) {
		t.Errorf("entry: %v", got)
	}
}

// Each call returns its own slice: a caller that sorts or trims what it got
// does not change what the next caller sees.
func TestCatalogueIsACopy(t *testing.T) {
	first := Catalogue()
	first[0] = CatalogueEntry{Name: "changed"}
	if Catalogue()[0].Name != "pypi" {
		t.Fatal("a caller changed the catalogue")
	}
}

// Every catalogue entry, listed alone by its bare name, loads and resolves to
// exactly the entry, marked built-in. A new entry is covered on the day it is
// added.
func TestEveryCatalogueEntryLoadsWhenListed(t *testing.T) {
	for _, e := range Catalogue() {
		t.Run(e.Name, func(t *testing.T) {
			text := "data: /d\nrepos:\n  " + e.Name + ":\n"
			if e.Format == FormatOCI && e.Name != "docker" {
				text += "oci: { default_repo: " + e.Name + " }\n"
			}
			cfg, err := loadString(t, text, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(cfg.Repos) != 1 || cfg.Repos[0].Name != e.Name {
				t.Fatalf("repos: %+v", cfg.Repos)
			}
			r := cfg.Repos[0]
			if !r.Builtin || r.Format != e.Format || !reflect.DeepEqual(r.Upstreams, e.Upstreams) {
				t.Errorf("%s: builtin %v, format %q, upstreams %+v, want %+v", e.Name, r.Builtin, r.Format, r.Upstreams, e.Upstreams)
			}
		})
	}
}

// No file, a file without repos: and a file whose repos: is null (every line
// commented out) all give the demo set, pypi and docker (spec §2.1).
func TestDemoSet(t *testing.T) {
	check := func(name string, cfg *Config) {
		t.Helper()
		if got := cfg.ReposLine(); got != "docker (builtin), pypi (builtin)" {
			t.Errorf("%s: %s", name, got)
		}
		if cfg.OCI.DefaultRepo != "docker" {
			t.Errorf("%s: default_repo %q", name, cfg.OCI.DefaultRepo)
		}
	}
	cfg, err := Load(Options{Data: "/d"})
	if err != nil {
		t.Fatal(err)
	}
	check("no file", cfg)
	for name, text := range map[string]string{
		"no repos:":   "data: /d\n",
		"null repos:": "data: /d\nrepos:\n  # pypi:\n  # ghcr:\n",
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		check(name, cfg)
	}
}

// The user's repos: is the list of repos that exist: it replaces the demo
// set whole, and repos: {} leaves none (spec §2.1).
func TestUserReposReplaceTheDemoSet(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "tools (own)" {
		t.Errorf("repos: %s", got)
	}
	if cfg.OCI.DefaultRepo != "" {
		t.Errorf("default_repo %q with no oci repo", cfg.OCI.DefaultRepo)
	}
	cfg, err = loadString(t, "data: /d\nrepos: {}\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 0 || cfg.ReposLine() != "none" {
		t.Errorf("repos: {}: %+v", cfg.Repos)
	}
}

// A built-in name with fields is the catalogue's definition with those
// fields merged over it, lists replacing whole (spec §2.1).
func TestBuiltinRepoOverride(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  pypi:
  ghcr:
    listen: ":8082"
    upstreams:
      - { name: mirror, url: "https://ghcr-mirror.corp/" }
      - { preset: ghcr.io, ttl: 5m }
  tools:
    format: raw
    upstreams: [ { name: a, url: "https://x/" } ]
oci: { default_repo: ghcr }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "ghcr (builtin), pypi (builtin), tools (own)" {
		t.Errorf("repos: %s", got)
	}
	ghcr := cfg.Repo("ghcr")
	if ghcr.Format != FormatOCI || ghcr.Listen != ":8082" || len(ghcr.Upstreams) != 2 {
		t.Fatalf("ghcr: %+v", ghcr)
	}
	if u := ghcr.Upstreams[1]; u.URL != "https://ghcr.io/" || !reflect.DeepEqual(u.BlobHosts, []string{"pkg-containers.githubusercontent.com"}) {
		t.Errorf("the preset upstream: %+v", u)
	}
}

// enabled: false keeps its meaning, and the names so listed are kept, sorted,
// for the dashboard (spec §5.3).
func TestDisabledRepos(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
repos:
  quay: { enabled: false }
  pypi:
  tools: { enabled: false, format: raw, upstreams: [ { name: a, url: "https://x/" } ] }
  docker: { enabled: false }
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "pypi (builtin)" {
		t.Errorf("repos: %s", got)
	}
	if !reflect.DeepEqual(cfg.Disabled, []string{"docker", "quay", "tools"}) {
		t.Errorf("disabled: %v", cfg.Disabled)
	}
}

// catalogue: and builtin_repos are refused with their own sentences, not with
// the unknown-key error a strict decode would give (spec §2.2, §2.3).
func TestRemovedAndReservedKeys(t *testing.T) {
	for text, want := range map[string]string{
		"data: /d\nbuiltin_repos: false\n": "builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)",
		"data: /d\nbuiltin_repos: true\n":  "builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)",
		"data: /d\ncatalogue: { mine: { format: raw, note: x, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n": "catalogue: the built-in repo catalogue cannot be defined in a configuration file",
	} {
		_, err := loadString(t, text, nil)
		if err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}

// note: belongs to a catalogue entry; under the user's repos: it is an
// unknown key (spec §2.2).
func TestNoteIsNotARepoKey(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { pypi: { note: mine } }\n", nil)
	if err == nil || !strings.Contains(err.Error(), "note") {
		t.Fatalf("got %v", err)
	}
}

// A name outside the catalogue is a new repo, which needs a format; within
// two edits of a catalogue name it is most likely that name mistyped, and
// the error says so (spec §2.1). One candidate, the closest, ties going to
// the first in catalogue order. A name the store refuses gets the hint too
// when its lower-case form is near a catalogue name; and a disabled name is
// held to the same rules, so that a typo in a repo one means to switch off
// is not silently accepted.
func TestCatalogueHint(t *testing.T) {
	cases := []struct{ text, want string }{
		{"repos: { dokcer: }", "repos.dokcer: a new repo needs format and upstreams; did you mean the built-in repo docker?"},
		{"repos: { pipy: { upstreams: [ { preset: pypi.org } ] } }", "repos.pipy: a new repo needs format and upstreams; did you mean the built-in repo pypi?"},
		{"repos: { ecr: { enabled: true } }", "repos.ecr: a new repo needs format and upstreams; did you mean the built-in repo gcr?"},
		{"repos: { xcr: { upstreams: [ { preset: gcr.io } ] } }", "; did you mean the built-in repo gcr?"},
		{"repos: { dokcer: { enabled: false } }", "repos.dokcer: a new repo needs format and upstreams; did you mean the built-in repo docker?"},
		{"repos: { Docker: }", `repos.Docker: invalid repo name "Docker" (lower-case letters, digits and '-', not starting with '-'); did you mean the built-in repo docker?`},
		{"repos: { PiPy: { enabled: false } }", "; did you mean the built-in repo pypi?"},
	}
	for _, c := range cases {
		_, err := loadString(t, "data: /d\n"+c.text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), c.want) {
			t.Errorf("%s: %v, want the suffix %q", c.text, err, c.want)
		}
	}
	// Far from every name, or with a format of its own: no hint.
	for text, want := range map[string]string{
		"repos: { tools: }":                                                 "repos.tools: a new repo needs format and upstreams",
		"repos: { tools: { enabled: false } }":                              "repos.tools: a new repo needs format and upstreams",
		"repos: { Tools: { format: raw } }":                                 `repos.Tools: invalid repo name "Tools"`,
		"repos: { dokcer: { format: raw } }":                                "repos.dokcer: at least one upstream is required",
		"repos: { internal-pypi: { upstreams: [ { preset: pypi.org } ] } }": "repos.internal-pypi: a new repo needs format and upstreams",
	} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || strings.Contains(err.Error(), "did you mean") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q without a hint", text, err, want)
		}
	}
}

// A built-in name keeps its format. An entry that changes it is a repo of
// one's own under a name that is taken, and the error says that, rather
// than complaining about the catalogue's upstreams, which the user never
// wrote.
func TestBuiltinRepoKeepsItsFormat(t *testing.T) {
	for text, want := range map[string]string{
		"repos: { pypi: { format: raw } }":                  "repos.pypi: format raw differs from the built-in repo pypi (pypi); give your own repo another name",
		"repos: { quay: { format: pypi, enabled: false } }": "repos.quay: format pypi differs from the built-in repo quay (oci); give your own repo another name",
		// An empty format is not another format: it is the ordinary
		// invalid-format error, without an empty name in the sentence.
		`repos: { pypi: { format: "" } }`: `repos.pypi: format must be "pypi", "raw", "oci", "npm", "apt", "apk" or "rpm", not ""`,
	} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), want) {
			t.Errorf("%s: %v, want %q", text, err, want)
		}
	}
	for _, text := range []string{"repos: { pypi: { format: pypi } }", "repos: { ghcr: { format: oci, enabled: false } }"} {
		if _, err := loadString(t, "data: /d\n"+text+"\n", nil); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
}

// repos: holds the names as keys. A list of names is the likely slip now
// that a bare name is how a built-in repo is listed, and it is told so in
// those words rather than in the decoder's (spec §2.1).
func TestReposMustBeAMapping(t *testing.T) {
	for _, text := range []string{"repos: [pypi, docker]", "repos:\n  - pypi\n  - docker", "repos: pypi"} {
		_, err := loadString(t, "data: /d\n"+text+"\n", nil)
		if err == nil || !strings.HasSuffix(err.Error(), ": repos: list each repo as a key (pypi:, docker:), not as a list") {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestEditDistance(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"", "", 0}, {"docker", "docker", 0}, {"dokcer", "docker", 2}, {"pipy", "pypi", 2},
		{"gcr", "ghcr", 1}, {"", "abc", 3}, {"k8s", "ecr-public", 10},
	} {
		if got := editDistance(c.a, c.b); got != c.want {
			t.Errorf("editDistance(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// ReposLine is the start-up line's list (spec §5.4).
func TestReposLine(t *testing.T) {
	cfg := &Config{Repos: []*Repo{{Name: "a", Builtin: true}, {Name: "b"}}}
	if got := cfg.ReposLine(); got != "a (builtin), b (own)" {
		t.Errorf("got %q", got)
	}
	if got := (&Config{}).ReposLine(); got != "none" {
		t.Errorf("no repo: %q", got)
	}
}
```

Replace `internal/config/oci_test.go`:

```go
package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

// The seven built-in oci repos of the OCI spec §5.1, each on the preset that
// carries its registry, all present once listed by name (defaults first-run
// spec §2.1), with docker as the repo that owns bare /v2/<name>.
func TestBuiltinOCIRepos(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nrepos: { pypi: , docker: , ghcr: , quay: , gcr: , mcr: , k8s: , ecr-public: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		preset, url   string
		libraryPrefix bool
		blobHosts     []string
	}{
		"docker":     {"docker.io", "https://registry-1.docker.io/", true, []string{"production.cloudflare.docker.com"}},
		"ghcr":       {"ghcr.io", "https://ghcr.io/", false, []string{"pkg-containers.githubusercontent.com"}},
		"quay":       {"quay.io", "https://quay.io/", false, []string{}},
		"gcr":        {"gcr.io", "https://gcr.io/", false, []string{"storage.googleapis.com"}},
		"mcr":        {"mcr.microsoft.com", "https://mcr.microsoft.com/", false, []string{}},
		"k8s":        {"registry.k8s.io", "https://registry.k8s.io/", false, []string{}},
		"ecr-public": {"public.ecr.aws", "https://public.ecr.aws/", false, []string{}},
	}
	for name, w := range want {
		repo := cfg.Repo(name)
		if repo == nil {
			t.Errorf("%s: not enabled", name)
			continue
		}
		if !repo.Builtin || repo.Format != FormatOCI || len(repo.Upstreams) != 1 || repo.Listen != "" || len(repo.Aliases) != 0 {
			t.Errorf("%s: %+v", name, repo)
			continue
		}
		up := repo.Upstreams[0]
		if up.Preset != w.preset || up.Name != w.preset || up.URL != w.url {
			t.Errorf("%s: preset %q, name %q, url %q", name, up.Preset, up.Name, up.URL)
		}
		if up.LibraryPrefix != w.libraryPrefix || !reflect.DeepEqual(up.BlobHosts, w.blobHosts) {
			t.Errorf("%s: library_prefix %v, blob_hosts %#v", name, up.LibraryPrefix, up.BlobHosts)
		}
		// Tags are fresh for 30 seconds; manifests and blobs by digest never
		// change (OCI spec §5.2).
		if up.TTL != (TTL{D: 30 * time.Second}) || up.NotFoundTTL != Duration(10*time.Minute) || up.MaxDownloads != 32 {
			t.Errorf("%s: ttl %v, not_found_ttl %v, max_downloads %d", name, up.TTL, up.NotFoundTTL, up.MaxDownloads)
		}
	}
	if len(cfg.Repos) != len(want)+1 {
		t.Errorf("repos: %d, want the seven oci repos and pypi", len(cfg.Repos))
	}
	if cfg.OCI.DefaultRepo != "docker" {
		t.Errorf("oci.default_repo = %q, want docker", cfg.OCI.DefaultRepo)
	}
}

// Every key of the OCI spec §5.2 on a repo of the user's own.
func TestOCIKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
oci: { default_repo: hub }
repos:
  hub:
    format: oci
    listen: ":8082"
    upstreams:
      - { name: nexus, url: "https://nexus.corp:8083", names: ["myco/*"], blob_hosts: [cdn.corp] }
      - { preset: docker.io, library_prefix: false, blob_hosts: [], ttl: 5m, not_found_ttl: 1m }
  pypi:
    aliases: ["/repository/pypi-all", "/repository/pypi-group"]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OCI.DefaultRepo != "hub" {
		t.Errorf("default_repo = %q", cfg.OCI.DefaultRepo)
	}
	hub := cfg.Repo("hub")
	if hub.Listen != ":8082" || len(hub.Aliases) != 0 {
		t.Errorf("hub: listen %q, aliases %v", hub.Listen, hub.Aliases)
	}
	nexus, hubUp := hub.Upstreams[0], hub.Upstreams[1]
	if nexus.URL != "https://nexus.corp:8083/" || nexus.LibraryPrefix || !reflect.DeepEqual(nexus.BlobHosts, []string{"cdn.corp"}) {
		t.Errorf("nexus: %+v", nexus)
	}
	if nexus.TTL != (TTL{D: 30 * time.Second}) {
		t.Errorf("the default ttl of an oci upstream: %v", nexus.TTL)
	}
	// An upstream overrides its preset's library_prefix and blob_hosts both
	// ways: an explicit false and an explicit empty list win.
	if hubUp.LibraryPrefix || hubUp.BlobHosts == nil || len(hubUp.BlobHosts) != 0 {
		t.Errorf("docker.io overrides: library_prefix %v, blob_hosts %#v", hubUp.LibraryPrefix, hubUp.BlobHosts)
	}
	if hubUp.TTL != (TTL{D: 5 * time.Minute}) || hubUp.NotFoundTTL != Duration(time.Minute) {
		t.Errorf("docker.io ttl %v, not_found_ttl %v", hubUp.TTL, hubUp.NotFoundTTL)
	}
	if got := cfg.Repo("pypi").Aliases; !reflect.DeepEqual(got, []string{"/repository/pypi-all", "/repository/pypi-group"}) {
		t.Errorf("pypi aliases: %v", got)
	}
}

// A file that lists no oci repo, or lists them all disabled, has none, and an
// instance without one needs no default: bare /v2/<name> then has no owner
// and answers 404.
func TestDefaultRepoWithoutOCIRepos(t *testing.T) {
	for name, text := range map[string]string{
		"no repo":    "data: /d\nrepos: {}\n",
		"pypi alone": "data: /d\nrepos: { pypi: }\n",
		"every oci repo off": "data: /d\nrepos: { docker: { enabled: false }, ghcr: { enabled: false }, quay: { enabled: false }, " +
			"gcr: { enabled: false }, mcr: { enabled: false }, k8s: { enabled: false }, ecr-public: { enabled: false } }\n",
		"explicitly empty": "data: /d\nrepos: {}\noci: { default_repo: \"\" }\n",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadString(t, text, nil)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.OCI.DefaultRepo != "" {
				t.Errorf("default_repo = %q, want empty", cfg.OCI.DefaultRepo)
			}
		})
	}
	// Another enabled oci repo can be named instead of the built-in one.
	cfg, err := loadString(t, "data: /d\noci: { default_repo: ghcr }\nrepos: { docker: { enabled: false }, ghcr: }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OCI.DefaultRepo != "ghcr" {
		t.Errorf("default_repo = %q", cfg.OCI.DefaultRepo)
	}
}

// The start fails on every case the OCI spec §5.2 lists, and on the alias
// rules of §4.4.
func TestOCIValidationFailures(t *testing.T) {
	oci := func(extra string) string {
		return "data: /d\nrepos:\n  hub:\n    format: oci\n" + extra + "    upstreams: [ { name: a, url: \"https://r.example/\" } ]\n"
	}
	// alias gives the built-in pypi repo one alias, written as YAML, beside
	// the built-in docker repo.
	alias := func(a string) string {
		return "data: /d\nrepos: { docker: , pypi: { aliases: [" + a + "] } }\n"
	}
	cases := []struct{ name, yaml, want string }{
		// oci.default_repo
		{"default repo unknown", "data: /d\noci: { default_repo: nope }\n", `oci.default_repo: "nope" is not an enabled oci repo`},
		{"default repo not oci", "data: /d\noci: { default_repo: pypi }\n", `oci.default_repo: "pypi" is not an enabled oci repo`},
		{"default repo disabled", "data: /d\nrepos: { docker: { enabled: false }, ghcr: }\n", "oci.default_repo: required while an oci repo is enabled"},
		{"default repo not listed", "data: /d\nrepos: { ghcr: }\n", "oci.default_repo: required while an oci repo is enabled; name the repo that serves bare /v2/<name>, such as ghcr"},
		{"default repo empty with oci repos", "data: /d\noci: { default_repo: \"\" }\n", "oci.default_repo: required"},
		{"default repo missing with an own oci repo alone", oci(""), "oci.default_repo: required while an oci repo is enabled"},
		{"default repo named and disabled", "data: /d\noci: { default_repo: docker }\nrepos: { docker: { enabled: false } }\n", `oci.default_repo: "docker" is not an enabled oci repo`},
		{"unknown oci key", "data: /d\noci: { default: docker }\n", "default"},
		// listen
		{"listen on pypi", "data: /d\nrepos: { pypi: { listen: \":8082\" } }\n", "repos.pypi.listen: only an oci repo"},
		{"listen malformed", oci("    listen: \"8082\"\n"), "repos.hub.listen"},
		{"listen equals listen", oci("    listen: \":8080\"\n"), `repos.hub.listen: ":8080" is already the address of listen`},
		{"listen equals listen on another host", oci("    listen: \"0.0.0.0:8080\"\n"), "is already the address of listen"},
		{"listen equals admin_listen", oci("    listen: \"127.0.0.1:8081\"\n"), "is already the address of admin_listen"},
		{"listen equals another repo", "data: /d\nrepos: { docker: { listen: \":8082\" }, ghcr: { listen: \":8082\" } }\n", "is already the address of repos.docker.listen"},
		// library_prefix and blob_hosts
		{"library_prefix on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", library_prefix: true } ] } }\n", "library_prefix only applies to oci repos"},
		{"library_prefix on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: pypi.org, library_prefix: true } ] } }\n", "library_prefix only applies to oci repos"},
		{"blob_hosts on raw", "data: /d\nrepos: { tools: { format: raw, upstreams: [ { name: a, url: \"https://x/\", blob_hosts: [cdn] } ] } }\n", "blob_hosts only applies to oci repos"},
		{"file_hosts on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, file_hosts: [cdn] } ] } }\n", "file_hosts only applies to pypi, npm, apt, apk and rpm repos"},
		{"forever on oci", "data: /d\nrepos: { docker: { upstreams: [ { preset: docker.io, ttl: forever } ] } }\n", `"forever" is only allowed for raw`},
		{"oci preset on pypi", "data: /d\nrepos: { pypi: { upstreams: [ { preset: docker.io } ] } }\n", "is for format"},
		// aliases (§4.4)
		{"alias on an oci repo", oci("    aliases: [\"/repository/docker-group\"]\n"), "repos.hub.aliases: an oci repo takes no alias"},
		{"alias on a built-in oci repo", "data: /d\nrepos: { docker: { aliases: [\"/repository/docker-group\"] } }\n", "repos.docker.aliases: an oci repo takes no alias"},
		{"alias without a slash", alias(`"repository/x"`), "must start with /"},
		{"alias that is the root", alias(`"/"`), "at least one segment"},
		{"alias with an empty segment", alias(`"/repository//x"`), "empty or invalid segment"},
		{"alias with a trailing slash", alias(`"/repository/x/"`), "empty or invalid segment"},
		{"alias with a dot segment", alias(`"/repository/../x"`), "empty or invalid segment"},
		{"alias with a space", alias(`"/repository/a b"`), "empty or invalid segment"},
		{"alias reserved", alias(`"/_status"`), "must not start with /_"},
		{"alias under v2", alias(`"/v2/x"`), "must not start with /v2"},
		{"alias equal to a repo", alias(`"/docker"`), `equals the repo name "docker"`},
		{"alias equal to a disabled repo", "data: /d\nrepos: { docker: { enabled: false }, pypi: { aliases: [\"/docker\"] } }\n", `equals the repo name "docker"`},
		{"alias prefix of another", "data: /d\nrepos: { pypi: { aliases: [\"/repository\"] }, tools: { format: raw, aliases: [\"/repository/tools\"], upstreams: [ { name: a, url: \"https://r.example/\" } ] } }\n", "is a prefix of"},
		{"alias twice in one repo", "data: /d\nrepos: { pypi: { aliases: [\"/repository/pypi\", \"/repository/pypi\"] } }\n", "is a prefix of"},
		{"alias in two repos", "data: /d\nrepos: { pypi: { aliases: [\"/nexus/x\"] }, tools: { format: raw, aliases: [\"/nexus/x\"], upstreams: [ { name: a, url: \"https://r.example/\" } ] } }\n", "is a prefix of"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadString(t, c.yaml, nil)
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// With one oci repo of the user's own and docker not listed, the built-in
// default names a repo that does not exist. The user never wrote it, so the
// start says what is missing and names a repo that could be it, instead of
// refusing a key the file does not hold (OCI spec §5.2).
func TestDefaultRepoRequiredForOwnOCIRepos(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos:\n  hub:\n    format: oci\n    upstreams: [ { name: a, url: \"https://r.example/\" } ]\n", nil)
	if err == nil {
		t.Fatal("want an error")
	}
	if msg := err.Error(); !strings.Contains(msg, "oci.default_repo: required while an oci repo is enabled") ||
		!strings.Contains(msg, "such as hub") || strings.Contains(msg, "docker") {
		t.Fatalf("error %q", msg)
	}
}

// Aliases that only share leading characters, not a whole segment, are two
// different prefixes: /repository/pypi does not cover /repository/pypi-all.
func TestAliasesThatShareCharactersAreNotPrefixes(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { pypi: { aliases: [\"/repository/pypi\", \"/repository/pypi-all\"] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
}

// Two repos may each let the kernel choose a port: ":0" is not a collision.
func TestListenPortZeroIsNotACollision(t *testing.T) {
	cfg, err := loadString(t, "data: /d\nlisten: \"127.0.0.1:0\"\nrepos: { docker: { listen: \"127.0.0.1:0\" }, ghcr: { listen: \"127.0.0.1:0\" } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Repo("docker").Listen != "127.0.0.1:0" || cfg.Repo("ghcr").Listen != "127.0.0.1:0" {
		t.Errorf("listen: %q, %q", cfg.Repo("docker").Listen, cfg.Repo("ghcr").Listen)
	}
}

// A disabled repo is not validated: its listener is not opened and its
// aliases route nothing, so neither can collide.
func TestDisabledRepoKeysAreNotChecked(t *testing.T) {
	_, err := loadString(t, "data: /d\nrepos: { ghcr: { enabled: false, listen: \":8080\", aliases: [\"/_x\"] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
}

// Show writes every oci key, and its output loads back to the same thing:
// an explicit library_prefix: false or blob_hosts: [] must survive, or a
// reload would give the upstream its preset's values back.
func TestShowWritesTheOCIKeys(t *testing.T) {
	cfg, err := loadString(t, `
data: /d
oci: { default_repo: hub }
repos:
  docker:
  hub:
    format: oci
    listen: ":8082"
    upstreams:
      - { preset: docker.io, library_prefix: false, blob_hosts: [] }
  pypi:
    aliases: ["/repository/pypi-all"]
`, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	for _, want := range []string{
		"oci:\n  default_repo: hub\n",
		"listen: :8082", "- /repository/pypi-all",
		"library_prefix: false", "blob_hosts: []",
		"library_prefix: true", "- production.cloudflare.docker.com",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("Show output lacks %q:\n%s", want, out)
		}
	}
	// pypi and raw upstreams carry no oci key.
	pypiPart := out[strings.Index(out, "  pypi:"):]
	if end := strings.Index(pypiPart, "  quay:"); end > 0 {
		pypiPart = pypiPart[:end]
	}
	if strings.Contains(pypiPart, "library_prefix") || strings.Contains(pypiPart, "blob_hosts") {
		t.Errorf("a pypi upstream shows oci keys:\n%s", pypiPart)
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if second := show(t, again); second != out {
		t.Fatalf("Show is not stable:\n%s\n---\n%s", out, second)
	}
	up := again.Repo("hub").Upstreams[0]
	if up.LibraryPrefix || up.BlobHosts == nil || len(up.BlobHosts) != 0 {
		t.Errorf("after a reload: library_prefix %v, blob_hosts %#v", up.LibraryPrefix, up.BlobHosts)
	}
	if again.OCI.DefaultRepo != "hub" || again.Repo("hub").Listen != ":8082" {
		t.Errorf("after a reload: %+v", again.OCI)
	}
}
```

Replace `internal/config/resolve_test.go`:

```go
package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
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
		{"empty repo", "data: /d\nrepos: { tools: ~ }\n", "repos.tools: a new repo needs format and upstreams"},
		{"no format", "data: /d\nrepos: { tools: { upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", "repos.tools: a new repo needs format and upstreams"},
		{"unknown format", "data: /d\nrepos: { tools: { format: maven, upstreams: [ { name: a, url: \"https://x/\" } ] } }\n", `format must be "pypi", "raw", "oci", "npm", "apt", "apk" or "rpm"`},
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
		{"bad log requests", "data: /d\nlog: { requests: some }\n", "log.requests"},
		{"bad proxy", "data: /d\negress: { proxy: \"not a url\" }\n", "egress.proxy"},
		{"missing ca_file", "data: /d\negress: { ca_file: /no/such/ca.pem }\n", "egress.ca_file"},
		{"credentials in the proxy URL", "data: /d\negress: { proxy: \"http://svc:hunter2@proxy.corp:3128\" }\n", "put them in egress.proxy_auth"},
		{"proxy_auth without a proxy", "data: /d\negress: { proxy_auth: { username: svc, password_env: EMPTY } }\n", "egress.proxy_auth: set without egress.proxy"},
		{"proxy_auth with a token", "data: /d\negress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { token_env: EMPTY } }\n", "egress.proxy_auth: needs username"},
		{"proxy_auth env not set", "data: /d\negress: { proxy: \"http://proxy.corp:3128\", proxy_auth: { username: svc, password_env: NOPE } }\n", "egress.proxy_auth: environment variable NOPE is not set"},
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

// An admin_listen off loopback is refused at load (auth spec §6.6, amended
// by the fix wave, I4 and N2): `kissmirror config check` says so, and serve
// stops before it opens the data directory or audits a start it will not
// make. The message is the server's, which keeps the check as a backstop.
func TestAdminListenMustBeLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:8081", ":8081", "10.0.0.1:8081", "[::]:8081"} {
		_, err := loadString(t, fmt.Sprintf("data: /d\nadmin_listen: %q\n", addr), nil)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("admin_listen %q %s", addr, AdminNotLoopback)) {
			t.Errorf("admin_listen %s: %v", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:8081", "[::1]:8081", "127.0.0.2:0"} {
		if _, err := loadString(t, fmt.Sprintf("data: /d\nadmin_listen: %q\n", addr), nil); err != nil {
			t.Errorf("admin_listen %s: %v", addr, err)
		}
	}
}

func TestIsLoopback(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8081", true},
		{"127.5.5.5:8081", true},
		{"[::1]:8081", true},
		{"localhost:8081", true},
		{":8081", false},
		{"0.0.0.0:8081", false},
		{"[::]:8081", false},
		{"10.0.0.1:8081", false},
		{"nonsense", false},
	} {
		if got := IsLoopback(tc.addr); got != tc.want {
			t.Errorf("IsLoopback(%q) = %v, want %v", tc.addr, got, tc.want)
		}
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

Replace `internal/config/starter_test.go`:

```go
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// loadStarter loads what RenderStarter wrote, with serve's validation.
func loadStarter(t *testing.T, text []byte) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Options{Path: path})
	if err != nil {
		t.Fatalf("the starter does not load: %v\n%s", err, text)
	}
	return cfg
}

// The starter always loads, and resolves to exactly what was selected: for
// every format, every catalogue name and all (defaults first-run spec §4).
// The cases come from the catalogue, so a new entry is covered on the day it
// is added.
func TestEveryStarterLoads(t *testing.T) {
	cat := Catalogue()
	want := map[string][]string{"all": nil}
	for _, e := range cat {
		want[e.Format] = append(want[e.Format], e.Name)
		want["all"] = append(want["all"], e.Name)
	}
	// A name that is also a format (pypi) selects the format.
	for _, e := range cat {
		if _, ok := want[e.Name]; !ok {
			want[e.Name] = []string{e.Name}
		}
	}
	// Mixed items, in any order, repeats counted once.
	want["ghcr,pypi,ghcr"] = []string{"pypi", "ghcr"}
	for item, names := range want {
		t.Run(item, func(t *testing.T) {
			sel, err := SelectStarter(strings.Split(item, ","))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sel.Names, names) {
				t.Fatalf("selected %v, want %v", sel.Names, names)
			}
			cfg := loadStarter(t, RenderStarter(sel, "kissmirror init --formats "+item, "dev"))
			var got []string
			for _, r := range cfg.Repos {
				if !r.Builtin {
					t.Errorf("%s is not built-in", r.Name)
				}
				got = append(got, r.Name)
			}
			wantSorted := slices.Sorted(slices.Values(names))
			if !reflect.DeepEqual(got, wantSorted) {
				t.Errorf("repos %v, want %v", got, wantSorted)
			}
		})
	}
}

// No --formats is the demo set.
func TestStarterDefaultSelection(t *testing.T) {
	sel, err := SelectStarter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sel.Names, []string{"pypi", "docker"}) || sel.All {
		t.Fatalf("got %+v", sel)
	}
}

// The file's shape (spec §4): the header, every catalogue entry under its
// format, selected or commented out, the notes aligned, and oci.default_repo
// when an oci selection leaves docker out.
func TestStarterShape(t *testing.T) {
	sel, err := SelectStarter([]string{"pypi", "ghcr", "quay"})
	if err != nil {
		t.Fatal(err)
	}
	out := string(RenderStarter(sel, "kissmirror init --formats pypi,ghcr,quay", "1.2.3"))
	lines := strings.Split(out, "\n")
	if lines[0] != "# KissMirror configuration, written by `kissmirror init --formats pypi,ghcr,quay` (kissmirror 1.2.3)." {
		t.Errorf("header: %q", lines[0])
	}
	for _, want := range []string{
		"\nrepos:\n  # pypi\n  pypi:", "\n  # oci\n  # docker:", "\n  ghcr:", "\n  quay:", "\n  # k8s:",
		"\noci: { default_repo: ghcr }\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the starter lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "all ") {
		t.Errorf("a warning without all:\n%s", out)
	}
	// Every note starts in the same column.
	col := -1
	for _, l := range lines {
		i := strings.Index(l, ":  ")
		if !strings.HasPrefix(l, "  ") || i < 0 {
			continue
		}
		c := i + strings.Index(l[i:], "#")
		if col < 0 {
			col = c
		} else if c != col {
			t.Errorf("the note of %q starts at %d, not %d", l, c, col)
		}
	}
	if col < 0 {
		t.Fatalf("no note found:\n%s", out)
	}
}

// With docker selected, it owns bare /v2/ as the defaults say, and the file
// does not repeat it.
func TestStarterWithDockerWritesNoDefaultRepo(t *testing.T) {
	sel, _ := SelectStarter([]string{"oci"})
	if out := string(RenderStarter(sel, "kissmirror init --formats oci", "dev")); strings.Contains(out, "default_repo") {
		t.Errorf("default_repo written with docker selected:\n%s", out)
	}
}

// all carries the warning, as a comment above repos: (cmd prints it on
// stderr too).
func TestStarterAll(t *testing.T) {
	sel, err := SelectStarter([]string{"oci", "all"})
	if err != nil {
		t.Fatal(err)
	}
	if !sel.All || len(sel.Names) != len(Catalogue()) {
		t.Fatalf("got %+v", sel)
	}
	warning := StarterAllWarning()
	if want := fmt.Sprintf("all %d built-in repos are enabled: each is an anonymous path from this mirror to an upstream; keep the ones you use.", len(Catalogue())); warning != want {
		t.Errorf("warning %q, want %q", warning, want)
	}
	out := string(RenderStarter(sel, "kissmirror init --formats oci,all", "dev"))
	if !strings.Contains(out, "\n# "+warning+"\nrepos:\n") {
		t.Errorf("the warning is not above repos::\n%s", out)
	}
}

// An unknown item, an empty item or an empty list is refused with the valid
// names.
func TestSelectStarterErrors(t *testing.T) {
	for _, items := range [][]string{{}, {""}, {"pypi", ""}, {"npn"}, {"pypi", "Docker"}} {
		_, err := SelectStarter(items)
		if err == nil {
			t.Errorf("%q: want an error", items)
			continue
		}
		for _, want := range []string{
			"formats: pypi, oci, npm, apt, apk, rpm;",
			"repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, " +
				"ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard, " +
				"rocky, almalinux, centos-stream, fedora, epel, oracle, ubi, amazonlinux, " +
				"docker-ce-rpm, microsoft-rpm, postgresql-rpm, nodesource-rpm, hashicorp;",
			"or all",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %q lacks %q", items, err, want)
			}
		}
	}
}
```

Replace `cmd/kissmirror/init_cmd_test.go`:

```go
package main

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// Without --formats, init prints the demo set's starter on stdout and nothing
// else (defaults first-run spec §4); the file loads as serve would load it.
func TestInit(t *testing.T) {
	code, out, errs := runCLI("init")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	golden(t, "init.golden", out)
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "docker (builtin), pypi (builtin)" {
		t.Errorf("repos: %s", got)
	}
}

// The header names the command that was run, in a form that runs again.
func TestInitHeader(t *testing.T) {
	// However the list was spelt, the header gives it in the one form that
	// can be pasted back: items trimmed, joined by commas, nothing to quote.
	for _, args := range [][]string{{"--formats", "pypi,ghcr"}, {"--formats", "pypi, ghcr"}, {"--formats= pypi ,ghcr "}} {
		code, out, _ := runCLI(append([]string{"init"}, args...)...)
		if code != 0 || !strings.HasPrefix(out, "# KissMirror configuration, written by `kissmirror init --formats pypi,ghcr` (kissmirror dev).\n") {
			t.Fatalf("%q: code %d:\n%s", args, code, out)
		}
		if !strings.Contains(out, "\n  ghcr:") || !strings.Contains(out, "\noci: { default_repo: ghcr }\n") {
			t.Errorf("%q: the selection:\n%s", args, out)
		}
	}
}

// all warns on stderr and in the file.
func TestInitAll(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "all")
	warning := config.StarterAllWarning()
	if code != 0 || errs != "kissmirror: "+warning+"\n" || !strings.Contains(out, "# "+warning+"\nrepos:\n") {
		t.Fatalf("code %d, stderr %q:\n%s", code, errs, out)
	}
}

// An unknown item or an empty list: exit 2, the valid names on stderr,
// nothing on stdout.
func TestInitErrors(t *testing.T) {
	for _, args := range [][]string{
		{"init", "--formats", "npn"}, {"init", "--formats", ""}, {"init", "--formats=pypi,"},
	} {
		code, out, errs := runCLI(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "formats: pypi, oci, npm, apt, apk, rpm;") ||
			!strings.Contains(errs, "repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard, "+
				"rocky, almalinux, centos-stream, fedora, epel, oracle, ubi, amazonlinux, docker-ce-rpm, microsoft-rpm, postgresql-rpm, nodesource-rpm, hashicorp;") {
			t.Errorf("%q: code %d, stdout %q, stderr %q", args, code, out, errs)
		}
	}
	for _, args := range [][]string{{"init", "extra"}, {"init", "--nope"}} {
		if code, out, _ := runCLI(args...); code != 2 || out != "" {
			t.Errorf("%v: code %d, stdout %q", args, code, out)
		}
	}
}
```

Replace `cmd/kissmirror/testdata/init.golden`:

```
# KissMirror configuration, written by `kissmirror init` (kissmirror dev).
# `kissmirror presets` lists every built-in repo, its upstream and the hosts it reaches.
# A repo exists once it is listed under repos:; remove the # in front of a name to add it.
listen: ":8080"
data: /var/lib/kissmirror
repos:
  # pypi
  pypi:               # the Python Package Index
  # oci
  docker:             # Docker Hub; the default repo for bare /v2/ paths
  # ghcr:             # GitHub Container Registry
  # quay:             # Red Hat Quay (quay.io)
  # gcr:              # Google Container Registry (gcr.io)
  # mcr:              # Microsoft Container Registry
  # k8s:              # Kubernetes images (registry.k8s.io)
  # ecr-public:       # Amazon ECR Public Gallery
  # npm
  # npm:              # the public npm registry
  # apt
  # debian:           # the Debian archive, every architecture
  # debian-security:  # Debian security updates
  # ubuntu:           # Ubuntu amd64 and i386 (release, updates, backports)
  # ubuntu-security:  # Ubuntu amd64 and i386 security updates
  # ubuntu-ports:     # Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included
  # docker-ce:        # Docker Engine; point apt at /docker-ce/ubuntu or /docker-ce/debian
  # microsoft:        # Microsoft packages; point apt at /microsoft/<distro>/<version>/prod or /microsoft/repos/<name>
  # postgresql:       # PostgreSQL (PGDG), suites <codename>-pgdg
  # nodesource:       # NodeSource; point apt at /nodesource/node_<major>.x, suite nodistro
  # ppa:              # any Launchpad PPA; point apt at /ppa/<owner>/<name>/ubuntu
  # apk
  # alpine:           # Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
  # wolfi:            # Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
  # chainguard:       # Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard
  # rpm
  # rocky:            # Rocky Linux; point dnf at /rocky/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
  # almalinux:        # AlmaLinux; point dnf at /almalinux/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
  # centos-stream:    # CentOS Stream; point dnf at /centos-stream/<9 or 10>-stream/<BaseOS, AppStream, CRB>/$basearch/os/
  # fedora:           # Fedora; point dnf at /fedora/releases/$releasever/Everything/$basearch/os/ and /fedora/updates/$releasever/Everything/$basearch/
  # epel:             # EPEL (Extra Packages for Enterprise Linux); point dnf at /epel/$releasever/Everything/$basearch/
  # oracle:           # Oracle Linux; point dnf at /oracle/OL<major>/<repository>/$basearch/
  # ubi:              # Red Hat Universal Base Image; point dnf at /ubi/ubi<major>/<major>/$basearch/<baseos, appstream, codeready-builder>/os/
  # amazonlinux:      # Amazon Linux 2023; point dnf at /amazonlinux/al2023/core/guids/<hash>/$basearch/, which mirror.list names
  # docker-ce-rpm:    # Docker Engine for RPM systems; point dnf at /docker-ce-rpm/<centos, rhel or fedora>/$releasever/$basearch/stable/
  # microsoft-rpm:    # Microsoft packages for RPM systems; point dnf at /microsoft-rpm/<distro>/<version>/prod/
  # postgresql-rpm:   # PostgreSQL (PGDG) for RPM systems; point dnf at /postgresql-rpm/<major>/redhat/rhel-$releasever-$basearch/
  # nodesource-rpm:   # NodeSource for RPM systems; point dnf at /nodesource-rpm/pub_<major>.x/nodistro/nodejs/$basearch/
  # hashicorp:        # HashiCorp's RPM repository; point dnf at /hashicorp/RHEL/$releasever/$basearch/stable/
```

Replace `cmd/kissmirror/testdata/presets.golden`:

```
FORMAT  REPO             UPSTREAM                                             EGRESS HOSTS                                                           NOTE
pypi    pypi             https://pypi.org/simple/                             pypi.org files.pythonhosted.org                                        the Python Package Index
oci     docker           https://registry-1.docker.io/                        registry-1.docker.io production.cloudflare.docker.com                  Docker Hub; the default repo for bare /v2/ paths
oci     ghcr             https://ghcr.io/                                     ghcr.io pkg-containers.githubusercontent.com                           GitHub Container Registry
oci     quay             https://quay.io/                                     quay.io                                                                Red Hat Quay (quay.io)
oci     gcr              https://gcr.io/                                      gcr.io storage.googleapis.com                                          Google Container Registry (gcr.io)
oci     mcr              https://mcr.microsoft.com/                           mcr.microsoft.com                                                      Microsoft Container Registry
oci     k8s              https://registry.k8s.io/                             registry.k8s.io                                                        Kubernetes images (registry.k8s.io)
oci     ecr-public       https://public.ecr.aws/                              public.ecr.aws                                                         Amazon ECR Public Gallery
npm     npm              https://registry.npmjs.org/                          registry.npmjs.org                                                     the public npm registry
apt     debian           https://deb.debian.org/debian/                       deb.debian.org                                                         the Debian archive, every architecture
apt     debian-security  https://deb.debian.org/debian-security/              deb.debian.org                                                         Debian security updates
apt     ubuntu           http://archive.ubuntu.com/ubuntu/                    archive.ubuntu.com                                                     Ubuntu amd64 and i386 (release, updates, backports)
apt     ubuntu-security  http://security.ubuntu.com/ubuntu/                   security.ubuntu.com                                                    Ubuntu amd64 and i386 security updates
apt     ubuntu-ports     http://ports.ubuntu.com/ubuntu-ports/                ports.ubuntu.com                                                       Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included
apt     docker-ce        https://download.docker.com/linux/                   download.docker.com                                                    Docker Engine; point apt at /docker-ce/ubuntu or /docker-ce/debian
apt     microsoft        https://packages.microsoft.com/                      packages.microsoft.com                                                 Microsoft packages; point apt at /microsoft/<distro>/<version>/prod or /microsoft/repos/<name>
apt     postgresql       https://apt.postgresql.org/pub/repos/apt/            apt.postgresql.org                                                     PostgreSQL (PGDG), suites <codename>-pgdg
apt     nodesource       https://deb.nodesource.com/                          deb.nodesource.com                                                     NodeSource; point apt at /nodesource/node_<major>.x, suite nodistro
apt     ppa              https://ppa.launchpadcontent.net/                    ppa.launchpadcontent.net                                               any Launchpad PPA; point apt at /ppa/<owner>/<name>/ubuntu
apk     alpine           https://dl-cdn.alpinelinux.org/alpine/               dl-cdn.alpinelinux.org                                                 Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
apk     wolfi            https://packages.wolfi.dev/os/                       packages.wolfi.dev                                                     Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
apk     chainguard       https://apk.cgr.dev/chainguard/                      apk.cgr.dev 9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com  Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard
rpm     rocky            https://dl.rockylinux.org/pub/rocky/                 dl.rockylinux.org                                                      Rocky Linux; point dnf at /rocky/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
rpm     almalinux        https://repo.almalinux.org/almalinux/                repo.almalinux.org                                                     AlmaLinux; point dnf at /almalinux/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
rpm     centos-stream    https://mirror.stream.centos.org/                    mirror.stream.centos.org                                               CentOS Stream; point dnf at /centos-stream/<9 or 10>-stream/<BaseOS, AppStream, CRB>/$basearch/os/
rpm     fedora           https://dl.fedoraproject.org/pub/fedora/linux/       dl.fedoraproject.org                                                   Fedora; point dnf at /fedora/releases/$releasever/Everything/$basearch/os/ and /fedora/updates/$releasever/Everything/$basearch/
rpm     epel             https://dl.fedoraproject.org/pub/epel/               dl.fedoraproject.org                                                   EPEL (Extra Packages for Enterprise Linux); point dnf at /epel/$releasever/Everything/$basearch/
rpm     oracle           https://yum.oracle.com/repo/OracleLinux/             yum.oracle.com                                                         Oracle Linux; point dnf at /oracle/OL<major>/<repository>/$basearch/
rpm     ubi              https://cdn-ubi.redhat.com/content/public/ubi/dist/  cdn-ubi.redhat.com                                                     Red Hat Universal Base Image; point dnf at /ubi/ubi<major>/<major>/$basearch/<baseos, appstream, codeready-builder>/os/
rpm     amazonlinux      https://cdn.amazonlinux.com/                         cdn.amazonlinux.com                                                    Amazon Linux 2023; point dnf at /amazonlinux/al2023/core/guids/<hash>/$basearch/, which mirror.list names
rpm     docker-ce-rpm    https://download.docker.com/linux/                   download.docker.com                                                    Docker Engine for RPM systems; point dnf at /docker-ce-rpm/<centos, rhel or fedora>/$releasever/$basearch/stable/
rpm     microsoft-rpm    https://packages.microsoft.com/                      packages.microsoft.com                                                 Microsoft packages for RPM systems; point dnf at /microsoft-rpm/<distro>/<version>/prod/
rpm     postgresql-rpm   https://download.postgresql.org/pub/repos/yum/       download.postgresql.org                                                PostgreSQL (PGDG) for RPM systems; point dnf at /postgresql-rpm/<major>/redhat/rhel-$releasever-$basearch/
rpm     nodesource-rpm   https://rpm.nodesource.com/                          rpm.nodesource.com                                                     NodeSource for RPM systems; point dnf at /nodesource-rpm/pub_<major>.x/nodistro/nodejs/$basearch/
rpm     hashicorp        https://rpm.releases.hashicorp.com/                  rpm.releases.hashicorp.com                                             HashiCorp's RPM repository; point dnf at /hashicorp/RHEL/$releasever/$basearch/stable/
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: build failure: `undefined: FormatRPM` and `cfg.RPM undefined`; `TestInit` and `TestPresets` differ from their goldens.

- [ ] **Step 3: Write the implementation**

Replace `internal/config/config.go`:

```go
package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
)

// Formats of a repo.
const (
	FormatPyPI = "pypi"
	FormatRaw  = "raw"
	FormatOCI  = "oci"
	FormatNPM  = "npm"
	FormatAPT  = "apt"
	FormatAPK  = "apk"
	FormatRPM  = "rpm"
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
	Log           Log
	Egress        Egress
	Cleanup       Cleanup
	// TrustedProxies is the list of networks whose X-Forwarded-* headers are
	// believed, as it was written. Empty — the default — trusts nobody.
	// SetTrustedProxies is what fills it, because the parsed form beside it
	// has to stay in step.
	TrustedProxies []string
	Repos          []*Repo // enabled repos only, sorted by name
	// Disabled names the repos the file lists with `enabled: false`, sorted:
	// the dashboard tells an operator how to switch a built-in one back on
	// (defaults first-run spec §5.3).
	Disabled []string
	// OCI holds the format-wide settings of the OCI spec §5.2.
	OCI OCI
	// AdminUI is the admin web UI of the step-3 spec (§4): off unless a
	// password is configured.
	AdminUI AdminUI
	// APT holds the format-wide settings of the apt spec §5.2.
	APT APT
	// Auth holds the settings of the auth spec §10: token lives, the
	// password length, how long the audit log is kept.
	Auth AuthSettings
	// APK holds the format-wide settings of the apk spec §5.2.
	APK APK
	// RPM holds the format-wide settings of the rpm spec §5.2.
	RPM RPM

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

// ReposLine is the start-up log's list of the active repos, in Repos order,
// each marked builtin or own (defaults first-run spec §5.4):
// "pypi (builtin), internal-raw (own)". "none" when there is no repo.
func (c *Config) ReposLine() string {
	if len(c.Repos) == 0 {
		return "none"
	}
	parts := make([]string, len(c.Repos))
	for i, r := range c.Repos {
		kind := "own"
		if r.Builtin {
			kind = "builtin"
		}
		parts[i] = r.Name + " (" + kind + ")"
	}
	return strings.Join(parts, ", ")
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
	Name string `yaml:"-"`
	// Builtin says that the name is a catalogue entry and the definition
	// came from it, overridden or not (defaults first-run spec §2.1).
	Builtin bool   `yaml:"-"`
	Format  string `yaml:"format"`
	// UnusedDays is the repo's own value when it sets one, else
	// cleanup.unused_days; 0 keeps objects forever (cleanup rule 1, §10).
	UnusedDays int      `yaml:"unused_days"`
	Deny       []string `yaml:"deny,omitempty"`
	// Aliases are URL prefixes routed to this repo as if they were /<name>
	// (OCI spec §4.4: Nexus-shaped paths). Each starts with "/". A repo of
	// any format but oci may have them: an oci repo has no /<name> path to
	// stand for.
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
	// Services (npm) marks the upstream that audit and search requests are
	// forwarded to (npm spec §4.5, §5.2): the first upstream with it set. The
	// public registry's preset sets it; a private registry does not, so that a
	// lockfile's package list is not sent where it does not belong.
	Services bool `yaml:"services,omitempty"`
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

Create `internal/config/rpm.go`:

```go
package config

import (
	"errors"
	"fmt"
)

// DefaultRPMIndexCache is rpm.index_cache when the file does not set it
// (rpm spec §5.2).
const DefaultRPMIndexCache = Size(64 << 20)

// RPM holds the format-wide settings of the rpm spec §5.2.
type RPM struct {
	// IndexCache bounds the parsed repomd.xml and primary.xml tables kept in
	// memory (rpm spec §4.4), counted as the bytes of their paths and
	// checksums: the process takes two to three times that.
	IndexCache Size `yaml:"index_cache"`
}

// rawRPM is the `rpm` block as written. The size is decoded as text and
// parsed in resolveRPM, so that a value that does not parse is refused with
// the key's name, which Size's own decoding cannot give.
type rawRPM struct {
	IndexCache string `yaml:"index_cache"`
}

// resolveRPM checks the `rpm` block (rpm spec §5.2). The built-in defaults
// set index_cache, so an empty value is one the user wrote.
func resolveRPM(raw rawRPM) (RPM, error) {
	size, err := ParseSize(raw.IndexCache)
	switch {
	case err != nil:
		return RPM{}, fmt.Errorf("rpm.index_cache: %w", err)
	case size <= 0:
		return RPM{}, errors.New("rpm.index_cache: must be positive (the memory kept for parsed repomd.xml and primary.xml tables, such as 64MiB)")
	}
	return RPM{IndexCache: size}, nil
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
	APT            rawAPT               `yaml:"apt"`
	Auth           AuthSettings         `yaml:"auth"`
	APK            rawAPK               `yaml:"apk"`
	RPM            rawRPM               `yaml:"rpm"`

	// userDefaultRepo says whether the user's own file sets
	// oci.default_repo. The built-in value names the built-in docker repo,
	// and an instance whose oci repos are all off must not fail on a default
	// it never wrote (OCI spec §5.2); a value the user wrote is always
	// checked. load sets it, from the user's text before the merge.
	userDefaultRepo bool

	// catalogue is the names of the built-in repo catalogue, in its order: a
	// repo of that name is built-in, and a new name close to one gets a hint.
	// load sets it, from the embedded defaults.
	catalogue []string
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
	Services      *bool     `yaml:"services"`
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
	// Services (npm) is a pointer for the same reason as LibraryPrefix: an
	// upstream on the registry.npmjs.org preset can keep its lockfiles'
	// package lists to itself with an explicit false (npm spec §5.2).
	Services *bool `yaml:"services"`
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

// defaultTTL is the freshness of pages (pypi), files (raw), tags (oci) or
// documents (npm) when neither the upstream entry nor its preset sets one
// (spec §5.3, OCI spec §5.2, npm spec §5.2). An oci tag gets the same 30
// seconds as a pypi page, for the same reason: a CI job pulls what the
// previous job has just pushed. An npm document gets the public registry's
// 10 minutes on every upstream: a private registry's documents are no
// fresher a thing to ask for, and the not-found default is the same 10
// minutes for every format (defaultNotFoundTTL).
var defaultTTL = map[string]TTL{
	FormatPyPI: {D: 30 * time.Second},
	FormatRaw:  {D: 24 * time.Hour},
	FormatOCI:  {D: 30 * time.Second},
	FormatNPM:  {D: 10 * time.Minute},
	// apt revalidates only its release files (InRelease) and the files
	// beside the archive; everything under InRelease is content-addressed
	// (apt spec §5.2).
	FormatAPT: {D: 5 * time.Minute},
	// apk revalidates its APKINDEX files and the files beside the
	// repositories; package files are immutable (apk spec §5.2).
	FormatAPK: {D: 5 * time.Minute},
	// rpm revalidates its repomd.xml files and the files beside the
	// repositories; index and package files are immutable (rpm spec §5.2).
	FormatRPM: {D: 5 * time.Minute},
}

// resolve validates the decoded file and builds the Config.
func resolve(raw *rawConfig, opts Options) (*Config, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.LookupEnv
	}
	cfg := &Config{
		Listen: raw.Listen, AdminListen: raw.AdminListen, Data: raw.Data, TLS: raw.TLS,
		Dashboard: raw.Dashboard, ShutdownDrain: raw.ShutdownDrain,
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
	// Here and not only in server.New, which keeps it as a backstop: a
	// refusal at load is what `config check` reports, and serve stops before
	// it opens the data directory or audits a start it will not make.
	if !IsLoopback(cfg.AdminListen) {
		return nil, fmt.Errorf("admin_listen %q %s", cfg.AdminListen, AdminNotLoopback)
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
	if cfg.APT, err = resolveAPT(raw.APT); err != nil {
		return nil, err
	}
	if cfg.Auth, err = resolveAuthSettings(raw.Auth); err != nil {
		return nil, err
	}
	if cfg.APK, err = resolveAPK(raw.APK); err != nil {
		return nil, err
	}
	if cfg.RPM, err = resolveRPM(raw.RPM); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(raw.Repos))
	for name := range raw.Repos {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rr := raw.Repos[name]
		// A name the store refuses (Docker:) may still be a built-in one
		// with a capital: the hint compares its lower-case form.
		if err := store.ValidateRepo(name); err != nil {
			return nil, fmt.Errorf("repos.%s: %w%s", name, err, catalogueHint(strings.ToLower(name), raw.catalogue))
		}
		// A built-in name has been given its entry's definition by now; any
		// other name is a repo of one's own, which says its format. Checked
		// before enabled: false, so that a mistyped name one means to switch
		// off is not accepted in silence.
		builtin := slices.Contains(raw.catalogue, name)
		if !builtin && (rr == nil || rr.Format == "") {
			return nil, fmt.Errorf("repos.%s: a new repo needs format and upstreams%s", name, catalogueHint(name, raw.catalogue))
		}
		if rr.Enabled != nil && !*rr.Enabled {
			cfg.Disabled = append(cfg.Disabled, name)
			continue
		}
		repo, err := resolveRepo(name, rr, cfg.Cleanup.UnusedDays, raw.Presets, getenv)
		if err != nil {
			return nil, err
		}
		repo.Builtin = builtin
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

// AdminNotLoopback is why an admin listener off loopback is refused (auth
// spec §6.6, amended by the fix wave, I4; it was a warning in step 1,
// §11.1). The admin API acts as root, with no authentication of its own:
// "loopback is the credential" holds only on loopback. It is exported
// because server.New refuses the same address with the same sentence, for a
// Config that was not loaded from a file.
const AdminNotLoopback = "is not a loopback address: the admin API acts as root over users and tokens, and over the cache, " +
	"with no authentication of its own, so anyone who reached it would be root. Bind admin_listen to loopback " +
	"(127.0.0.1:8081 or [::1]:8081) and reach it from another machine through SSH (ssh -L 8081:127.0.0.1:8081 <host>)"

// IsLoopback reports whether a listen address is reachable only from this
// host: an explicit loopback address, or a host name that resolves to
// loopback alone. An address with no host — ":8081" — is every interface,
// which is not loopback.
//
// It is exported because server.New asks the same question as a backstop,
// and two answers to "is this loopback?" would eventually disagree.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	// A name: it is loopback only when everything it resolves to is. A name
	// that does not resolve is not assumed to be safe.
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return false
		}
	}
	return true
}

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
	if !slices.Contains([]string{FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM}, rr.Format) {
		return nil, fmt.Errorf("%s: format must be %q, %q, %q, %q, %q, %q or %q, not %q", where, FormatPyPI, FormatRaw, FormatOCI, FormatNPM, FormatAPT, FormatAPK, FormatRPM, rr.Format)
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
	ttl, notFound, maxDownloads, libraryPrefix, services := ru.TTL, ru.NotFoundTTL, ru.MaxDownloads, ru.LibraryPrefix, ru.Services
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
		if services == nil {
			services = p.Services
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
	// An npm document names its tarballs by absolute URL, like a pypi page,
	// and a private registry may serve them from another host (npm spec
	// §5.2); a private apt archive may send its package files from another
	// host too (apt spec §5.2), and apk.cgr.dev sends its package files
	// from Cloudflare R2 (apk spec §5.1). The egress fence needs the list for
	// all. A company RPM repository may send its package files from another
	// host as well (rpm spec §5.2).
	if len(u.FileHosts) > 0 && format != FormatPyPI && format != FormatNPM && format != FormatAPT && format != FormatAPK && format != FormatRPM {
		return nil, fmt.Errorf("%s: file_hosts only applies to pypi, npm, apt, apk and rpm repos", where)
	}
	// Only true is refused elsewhere: Show writes library_prefix and
	// blob_hosts for oci upstreams alone, services for npm upstreams alone,
	// and a false or an empty list says nothing an upstream of another
	// format could misread (OCI spec §5.2, npm spec §5.2).
	u.LibraryPrefix = libraryPrefix != nil && *libraryPrefix
	if u.LibraryPrefix && format != FormatOCI {
		return nil, fmt.Errorf("%s: library_prefix only applies to oci repos", where)
	}
	if len(u.BlobHosts) > 0 && format != FormatOCI {
		return nil, fmt.Errorf("%s: blob_hosts only applies to oci repos", where)
	}
	u.Services = services != nil && *services
	if u.Services && format != FormatNPM {
		return nil, fmt.Errorf("%s: services only applies to npm repos", where)
	}
	if err := checkGlobs(where+".names", u.Names); err != nil {
		return nil, err
	}
	if err := checkAPTNames(where, format, u.Names); err != nil {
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
	// TrustedProxies has no omitempty: an explicit empty list is the
	// default and must be written, so that a reload of Show's own output
	// keeps trusting nobody whatever a later version defaults to.
	TrustedProxies []string `yaml:"trusted_proxies"`
	Log            Log      `yaml:"log"`
	Egress         Egress   `yaml:"egress"`
	Cleanup        Cleanup  `yaml:"cleanup"`
	// APT is written always, like OCI and AdminUI below and for the same
	// reason: a reload of Show's own output keeps this index cache, not a
	// later default (apt spec §5.2).
	APT APT `yaml:"apt"`
	// APK is written always, for the same reason (apk spec §5.2).
	APK APK `yaml:"apk"`
	// RPM is written always, for the same reason (rpm spec §5.2).
	RPM RPM `yaml:"rpm"`
	// OCI is written even when its default is empty, so that a reload of
	// Show's own output never falls back to the built-in docker repo.
	OCI OCI `yaml:"oci"`
	// AdminUI is written even when the UI is off, for the same reason: the
	// idle limit a reload gets must be this one, not a later default. Its
	// password is an unexported field, which YAML never sees; only the name
	// of the file or of the variable is written (step-3 spec §4).
	AdminUI AdminUI `yaml:"admin_ui"`
	// Auth is written whole, for the reason APT is.
	Auth  AuthSettings `yaml:"auth"`
	Repos *yaml.Node   `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full under repos:, which is the whole list of repos a file has, so
// loading it gives this same configuration whatever the catalogue of a later
// version (defaults first-run spec §2.5). Secrets
// are never written: Auth and AdminUI keep them in unexported fields, and the
// proxy URL cannot hold credentials.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		switch r.Format {
		case FormatOCI:
			if err := showOCIUpstreams(&value, r.Upstreams); err != nil {
				return err
			}
		case FormatNPM:
			if err := showNPMUpstreams(&value, r.Upstreams); err != nil {
				return err
			}
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain,
		TrustedProxies: c.TrustedProxies,
		Log:            c.Log, Egress: c.Egress, Cleanup: c.Cleanup, OCI: c.OCI, AdminUI: c.AdminUI, Repos: repos,
		APT: c.APT, Auth: c.Auth,
		APK: c.APK,
		RPM: c.RPM,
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

// showNPMUpstreams writes services on every upstream of an npm repo, false
// included, for the reason showOCIUpstreams gives: the Upstream field omits a
// false, so that no other format carries the key, and an explicit false on
// the registry.npmjs.org preset would come back true from a reload of Show's
// output (npm spec §5.2).
func showNPMUpstreams(repo *yaml.Node, ups []*Upstream) error {
	list := mapGet(repo, "upstreams")
	if list == nil || len(list.Content) != len(ups) {
		return errors.New("config: show: the upstreams of an npm repo did not encode as a list")
	}
	for i, up := range ups {
		node := list.Content[i]
		// Removed and written again, so that the key is in the same place
		// on every npm upstream whether it was true or false.
		mapDelete(node, "services")
		var services yaml.Node
		if err := services.Encode(up.Services); err != nil {
			return err
		}
		node.Content = append(node.Content, scalarKey("services"), &services)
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
  # The public npm registry (npm spec §5.1). It serves its tarballs from its
  # own host, so it needs no file_hosts. services sends audit and search here
  # (§4.5): the package list of a lockfile goes to the public registry, which
  # is where npm itself would send it.
  registry.npmjs.org:
    format: npm
    url: https://registry.npmjs.org/
    services: true
    ttl: 10m
  # apt archives (apt spec §5.1): one preset per host a sources file names.
  # ttl is the freshness of InRelease and of the files beside the archive;
  # everything InRelease names is content-addressed. None of these hosts
  # redirects package downloads, so none has file_hosts. Ubuntu's archives
  # are plain HTTP: their mirror rotation serves HTTPS unevenly, and
  # integrity rests on the signed InRelease, as it does for apt itself.
  deb.debian.org:
    format: apt
    url: https://deb.debian.org/debian/
    ttl: 5m
  deb.debian.org-security:
    format: apt
    url: https://deb.debian.org/debian-security/
    ttl: 5m
  archive.ubuntu.com:
    format: apt
    url: http://archive.ubuntu.com/ubuntu/
    ttl: 5m
  security.ubuntu.com:
    format: apt
    url: http://security.ubuntu.com/ubuntu/
    ttl: 5m
  ports.ubuntu.com:
    format: apt
    url: http://ports.ubuntu.com/ubuntu-ports/
    ttl: 5m
  download.docker.com:
    format: apt
    url: https://download.docker.com/linux/
    ttl: 5m
  packages.microsoft.com:
    format: apt
    url: https://packages.microsoft.com/
    ttl: 5m
  apt.postgresql.org:
    format: apt
    url: https://apt.postgresql.org/pub/repos/apt/
    ttl: 5m
  deb.nodesource.com:
    format: apt
    url: https://deb.nodesource.com/
    ttl: 5m
  ppa.launchpadcontent.net:
    format: apt
    url: https://ppa.launchpadcontent.net/
    ttl: 5m
  # apk repositories (apk spec §5.1). ttl is the freshness of APKINDEX.tar.gz
  # and of the files beside the repositories; package files are immutable,
  # and verified through the index the mirror served. dl-cdn.alpinelinux.org
  # and packages.wolfi.dev serve package downloads themselves; apk.cgr.dev
  # answers them with a 303 to Cloudflare R2, the file_hosts an egress
  # firewall must allow.
  dl-cdn.alpinelinux.org:
    format: apk
    url: https://dl-cdn.alpinelinux.org/alpine/
    ttl: 5m
  packages.wolfi.dev:
    format: apk
    url: https://packages.wolfi.dev/os/
    ttl: 5m
  apk.cgr.dev:
    format: apk
    url: https://apk.cgr.dev/chainguard/
    ttl: 5m
    file_hosts: [9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com]
  # RPM repositories (rpm spec §5.1). ttl is the freshness of repomd.xml and
  # of the files beside the repositories; every index file repomd.xml names
  # and every package file are immutable, and verified through the repomd.xml
  # and primary.xml the mirror served. Every host was checked on 2026-09-26:
  # none redirects package downloads, so none has file_hosts. Where an apt
  # preset has the host's name, the rpm one takes a suffix.
  dl.rockylinux.org:
    format: rpm
    url: https://dl.rockylinux.org/pub/rocky/
    ttl: 5m
  repo.almalinux.org:
    format: rpm
    url: https://repo.almalinux.org/almalinux/
    ttl: 5m
  mirror.stream.centos.org:
    format: rpm
    url: https://mirror.stream.centos.org/
    ttl: 5m
  dl.fedoraproject.org:
    format: rpm
    url: https://dl.fedoraproject.org/pub/fedora/linux/
    ttl: 5m
  dl.fedoraproject.org-epel:
    format: rpm
    url: https://dl.fedoraproject.org/pub/epel/
    ttl: 5m
  yum.oracle.com:
    format: rpm
    url: https://yum.oracle.com/repo/OracleLinux/
    ttl: 5m
  cdn-ubi.redhat.com:
    format: rpm
    url: https://cdn-ubi.redhat.com/content/public/ubi/dist/
    ttl: 5m
  cdn.amazonlinux.com:
    format: rpm
    url: https://cdn.amazonlinux.com/
    ttl: 5m
  download.docker.com-rpm:
    format: rpm
    url: https://download.docker.com/linux/
    ttl: 5m
  packages.microsoft.com-rpm:
    format: rpm
    url: https://packages.microsoft.com/
    ttl: 5m
  download.postgresql.org:
    format: rpm
    url: https://download.postgresql.org/pub/repos/yum/
    ttl: 5m
  rpm.nodesource.com:
    format: rpm
    url: https://rpm.nodesource.com/
    ttl: 5m
  rpm.releases.hashicorp.com:
    format: rpm
    url: https://rpm.releases.hashicorp.com/
    ttl: 5m

# The built-in repo catalogue (defaults first-run spec §2.2): the tested
# definition of each built-in repo. A catalogue entry exists on an instance
# only once its name is listed under repos:, so that an upgrade which adds an
# entry never opens a new path to the internet on its own. note is the one
# line `kissmirror presets`, `kissmirror init` and the dashboard print; it is
# not a repo setting. Names are frozen once released, because they appear in
# client URLs and in users' files. A configuration file cannot define this key.
catalogue:
  pypi:
    format: pypi
    note: the Python Package Index
    upstreams:
      - preset: pypi.org
  docker:
    format: oci
    note: Docker Hub; the default repo for bare /v2/ paths
    upstreams:
      - preset: docker.io
  ghcr:
    format: oci
    note: GitHub Container Registry
    upstreams:
      - preset: ghcr.io
  quay:
    format: oci
    note: Red Hat Quay (quay.io)
    upstreams:
      - preset: quay.io
  gcr:
    format: oci
    note: Google Container Registry (gcr.io)
    upstreams:
      - preset: gcr.io
  mcr:
    format: oci
    note: Microsoft Container Registry
    upstreams:
      - preset: mcr.microsoft.com
  k8s:
    format: oci
    note: Kubernetes images (registry.k8s.io)
    upstreams:
      - preset: registry.k8s.io
  ecr-public:
    format: oci
    note: Amazon ECR Public Gallery
    upstreams:
      - preset: public.ecr.aws
  npm:
    format: npm
    note: the public npm registry
    upstreams:
      - preset: registry.npmjs.org
  # apt archives (apt spec §5.1): one repo per host a sources file names, so
  # that a guide rewrites a host and a path and nothing else. Where a client
  # points at more than <mirror>/<repo>, the note says the path (the spec's
  # table), since presets and the dashboard are where a user reads it.
  debian:
    format: apt
    note: the Debian archive, every architecture
    upstreams:
      - preset: deb.debian.org
  debian-security:
    format: apt
    note: Debian security updates
    upstreams:
      - preset: deb.debian.org-security
  ubuntu:
    format: apt
    note: Ubuntu amd64 and i386 (release, updates, backports)
    upstreams:
      - preset: archive.ubuntu.com
  ubuntu-security:
    format: apt
    note: Ubuntu amd64 and i386 security updates
    upstreams:
      - preset: security.ubuntu.com
  ubuntu-ports:
    format: apt
    note: Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included
    upstreams:
      - preset: ports.ubuntu.com
  docker-ce:
    format: apt
    note: Docker Engine; point apt at /docker-ce/ubuntu or /docker-ce/debian
    upstreams:
      - preset: download.docker.com
  microsoft:
    format: apt
    note: Microsoft packages; point apt at /microsoft/<distro>/<version>/prod or /microsoft/repos/<name>
    upstreams:
      - preset: packages.microsoft.com
  postgresql:
    format: apt
    note: PostgreSQL (PGDG), suites <codename>-pgdg
    upstreams:
      - preset: apt.postgresql.org
  nodesource:
    format: apt
    note: NodeSource; point apt at /nodesource/node_<major>.x, suite nodistro
    upstreams:
      - preset: deb.nodesource.com
  ppa:
    format: apt
    note: any Launchpad PPA; point apt at /ppa/<owner>/<name>/ubuntu
    upstreams:
      - preset: ppa.launchpadcontent.net
  # apk repositories (apk spec §5.1): one repo per upstream, since signed
  # indexes cannot be merged. Where a client points at more than
  # <mirror>/<repo>, the note says the path.
  alpine:
    format: apk
    note: Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
    upstreams:
      - preset: dl-cdn.alpinelinux.org
  wolfi:
    format: apk
    note: Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
    upstreams:
      - preset: packages.wolfi.dev
  chainguard:
    format: apk
    note: Chainguard's public apk repository, what wolfi-base installs from; point apk at /chainguard
    upstreams:
      - preset: apk.cgr.dev
  # RPM repositories (rpm spec §5.1): one repo per upstream, since a
  # repomd.xml and its signature cannot be merged. The note says the path a
  # client's baseurl= names below <mirror>/<repo>.
  rocky:
    format: rpm
    note: Rocky Linux; point dnf at /rocky/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
    upstreams:
      - preset: dl.rockylinux.org
  almalinux:
    format: rpm
    note: AlmaLinux; point dnf at /almalinux/$releasever/<BaseOS, AppStream, CRB, extras>/$basearch/os/
    upstreams:
      - preset: repo.almalinux.org
  centos-stream:
    format: rpm
    note: CentOS Stream; point dnf at /centos-stream/<9 or 10>-stream/<BaseOS, AppStream, CRB>/$basearch/os/
    upstreams:
      - preset: mirror.stream.centos.org
  fedora:
    format: rpm
    note: Fedora; point dnf at /fedora/releases/$releasever/Everything/$basearch/os/ and /fedora/updates/$releasever/Everything/$basearch/
    upstreams:
      - preset: dl.fedoraproject.org
  epel:
    format: rpm
    note: EPEL (Extra Packages for Enterprise Linux); point dnf at /epel/$releasever/Everything/$basearch/
    upstreams:
      - preset: dl.fedoraproject.org-epel
  oracle:
    format: rpm
    note: Oracle Linux; point dnf at /oracle/OL<major>/<repository>/$basearch/
    upstreams:
      - preset: yum.oracle.com
  ubi:
    format: rpm
    note: Red Hat Universal Base Image; point dnf at /ubi/ubi<major>/<major>/$basearch/<baseos, appstream, codeready-builder>/os/
    upstreams:
      - preset: cdn-ubi.redhat.com
  amazonlinux:
    format: rpm
    note: Amazon Linux 2023; point dnf at /amazonlinux/al2023/core/guids/<hash>/$basearch/, which mirror.list names
    upstreams:
      - preset: cdn.amazonlinux.com
  docker-ce-rpm:
    format: rpm
    note: Docker Engine for RPM systems; point dnf at /docker-ce-rpm/<centos, rhel or fedora>/$releasever/$basearch/stable/
    upstreams:
      - preset: download.docker.com-rpm
  microsoft-rpm:
    format: rpm
    note: Microsoft packages for RPM systems; point dnf at /microsoft-rpm/<distro>/<version>/prod/
    upstreams:
      - preset: packages.microsoft.com-rpm
  postgresql-rpm:
    format: rpm
    note: PostgreSQL (PGDG) for RPM systems; point dnf at /postgresql-rpm/<major>/redhat/rhel-$releasever-$basearch/
    upstreams:
      - preset: download.postgresql.org
  nodesource-rpm:
    format: rpm
    note: NodeSource for RPM systems; point dnf at /nodesource-rpm/pub_<major>.x/nodistro/nodejs/$basearch/
    upstreams:
      - preset: rpm.nodesource.com
  hashicorp:
    format: rpm
    note: HashiCorp's RPM repository; point dnf at /hashicorp/RHEL/$releasever/$basearch/stable/
    upstreams:
      - preset: rpm.releases.hashicorp.com

# The repos of an instance with no configuration file, or with a file that
# has no repos: of its own: a working demo. A user's repos: replaces this map
# whole; a bare catalogue name there takes the entry above.
repos:
  pypi:
  docker:

# The oci repo that owns bare /v2/<name>, which is what dockerd's
# registry-mirrors sends (OCI spec §4.1, rule 2). When docker is not listed,
# this value counts as unset (defaults first-run spec §2.4).
oci:
  default_repo: docker

# The memory kept for the Packages and Sources indexes a package lookup has
# parsed (apt spec §4.4, §5.2), counted as the bytes of their entries, a
# path and a hash each: about 400 000 entries. The process takes two to three
# times that. An index larger than the whole of it is read up to it only, and
# the files it lists past that point are proxied, not cached.
apt:
  index_cache: 64MiB

# Tokens, passwords and the audit log (auth spec §10). Identities are not
# configuration: users, service accounts, groups and tokens live in
# <data>/auth/ and are managed from the admin UI or the CLI. There is no
# switch to turn authentication off: an open instance is one whose anonymous
# group reads every repo, which is how an upgraded instance starts.
auth:
  token_default_days: 90
  token_max_days: 365
  password_min_length: 12
  audit_keep_days: 400

# The memory kept for the APKINDEX tables a package lookup has parsed (apk
# spec §4.4, §5.2), counted as the bytes of their entries: Wolfi's index of
# about 112 000 packages costs about 10 MB. The process takes two to three
# times that. An index larger than the whole of it is not a lookup source at
# all: every file it lists is proxied, not cached, with a warning event,
# until index_cache is raised past it or the index shrinks.
apk:
  index_cache: 64MiB

# The memory kept for the repomd.xml and primary.xml tables a lookup has
# parsed (rpm spec §4.4, §5.2), counted as the bytes of their paths and
# checksums: Fedora's primary index of about 75 000 packages costs about
# 15 MB. The process takes two to three times that. A primary index larger
# than the whole of it is not a lookup source at all: every file it lists is
# proxied, not cached, with a warning event, until index_cache is raised
# past it.
rpm:
  index_cache: 64MiB
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/config/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/init_cmd_test.go cmd/kissmirror/testdata/init.golden cmd/kissmirror/testdata/presets.golden internal/config/apt_test.go internal/config/catalogue_test.go internal/config/config.go internal/config/defaults.yaml internal/config/oci_test.go internal/config/raw.go internal/config/resolve.go internal/config/resolve_test.go internal/config/rpm.go internal/config/rpm_test.go internal/config/show.go internal/config/starter_test.go
git commit -m "feat(config): format rpm, thirteen presets and catalogue entries, rpm.index_cache, file_hosts on rpm upstreams, show writes rpm"
```

---

### Task 2: Format rpm: the guides

One environment per distribution, plus EPEL, Dockerfiles, the five third-party repositories and a private one (rpm spec §7 as amended in §12). The distribution snippets rewrite the image's own repository files: `mirrorlist=` and `metalink=` commented out and `baseurl=` pointed at the mirror (Rocky Linux and AlmaLinux from their commented upstream `baseurl`, CentOS Stream and Fedora from the paths of §5.1, UBI and Oracle Linux by host); Amazon Linux resolves its `guids/<hash>/` paths from `mirror.list` fetched through the mirror; Fedora Rawhide's files are copied from `/usr/share/dnf5/repos.d`; EPEL installs `epel-release` from the distribution's own signed extras. The third-party snippets write a `.repo` file whose `baseurl=` and `gpgkey=` both name the mirror (PGDG picks its aarch64 key by architecture). The tests run every snippet's `sed` over the real `.repo` files of each image, kept in `testdata/repos/`.

**Files:**
- Create: `internal/format/rpm/guides.go`
- Create: `internal/format/rpm/guides/almalinux.tmpl`
- Create: `internal/format/rpm/guides/amazonlinux.tmpl`
- Create: `internal/format/rpm/guides/centos-stream.tmpl`
- Create: `internal/format/rpm/guides/common.tmpl`
- Create: `internal/format/rpm/guides/docker-ce-rpm.tmpl`
- Create: `internal/format/rpm/guides/dockerfile.tmpl`
- Create: `internal/format/rpm/guides/epel.tmpl`
- Create: `internal/format/rpm/guides/fedora.tmpl`
- Create: `internal/format/rpm/guides/hashicorp.tmpl`
- Create: `internal/format/rpm/guides/microsoft-rpm.tmpl`
- Create: `internal/format/rpm/guides/nodesource-rpm.tmpl`
- Create: `internal/format/rpm/guides/oracle.tmpl`
- Create: `internal/format/rpm/guides/postgresql-rpm.tmpl`
- Create: `internal/format/rpm/guides/private.tmpl`
- Create: `internal/format/rpm/guides/rocky.tmpl`
- Create: `internal/format/rpm/guides/ubi.tmpl`
- Test: `internal/format/rpm/guides_test.go`
- Test: `internal/format/rpm/testdata/repos/` (real upstream files, unpacked from a block)

**Interfaces:**
- Consumes: `internal/guides` (`Template`, `Guide`, `Data`, `Lookup`), `config.Repo` and its presets (Task 1).
- Produces: `func Templates() []guides.Template` (envs `rocky`, `almalinux`, `centos-stream`, `fedora`, `oracle`, `ubi`, `amazonlinux`, `epel`, `dockerfile`, `docker-ce-rpm`, `microsoft-rpm`, `postgresql-rpm`, `nodesource-rpm`, `hashicorp`, `private`; snippets `repos.<env>`, `dnf.check`, `dockerfile.<env>`, `<env>.repo`, `repos.private`), used by `Format.Guides` in Task 3 and by the matrix in Task 4.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/rpm/guides_test.go`:

```go
package rpm

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of rpm spec §7: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"rocky":          {"repos.rocky", "dnf.check"},
	"almalinux":      {"repos.almalinux", "dnf.check"},
	"centos-stream":  {"repos.centos-stream", "dnf.check"},
	"fedora":         {"repos.fedora", "dnf.check"},
	"oracle":         {"repos.oracle", "dnf.check"},
	"ubi":            {"repos.ubi", "dnf.check"},
	"amazonlinux":    {"repos.amazonlinux", "dnf.check"},
	"epel":           {"repos.epel"},
	"dockerfile":     {"dockerfile.rocky", "dockerfile.almalinux", "dockerfile.fedora", "dockerfile.ubi", "dockerfile.amazonlinux"},
	"docker-ce-rpm":  {"docker-ce-rpm.repo"},
	"microsoft-rpm":  {"microsoft-rpm.repo"},
	"postgresql-rpm": {"postgresql-rpm.repo"},
	"nodesource-rpm": {"nodesource-rpm.repo"},
	"hashicorp":      {"hashicorp.repo"},
	"private":        {"repos.private"},
}

func rpmRepo(name, preset, url string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatRPM, Upstreams: []*config.Upstream{
		{Preset: preset, Name: name, URL: url},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: two
// catalogue entries and a company's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		rpmRepo("rocky", "dl.rockylinux.org", "https://dl.rockylinux.org/pub/rocky/"),
		rpmRepo("amazonlinux", "cdn.amazonlinux.com", "https://cdn.amazonlinux.com/"),
		rpmRepo("acme-rpm", "", "https://rpm.corp/"),
	}
}

// renderAll renders every guide into env -> snippet id -> body.
func renderAll(t *testing.T, d guides.Data) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tpl := range Templates() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = map[string]string{}
		for _, s := range g.Snippets {
			out[tpl.Env()][s.ID] = s.Body
		}
	}
	return out
}

// guideFor is the template of one environment.
func guideFor(env string) guides.Template {
	for _, tpl := range Templates() {
		if tpl.Env() == env {
			return tpl
		}
	}
	panic("no guide " + env)
}

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatRPM, tpl)
	}
	want := "rocky,almalinux,centos-stream,fedora,oracle,ubi,amazonlinux,epel,dockerfile,docker-ce-rpm,microsoft-rpm,postgresql-rpm,nodesource-rpm,hashicorp,private"
	if envs := reg.Envs(config.FormatRPM); strings.Join(envs, ",") != want {
		t.Fatalf("environments: %v", envs)
	}
	// Every catalogue entry of §5.1 has a view the guides can name.
	for _, e := range config.Catalogue() {
		if e.Format != config.FormatRPM {
			continue
		}
		if u, ok := upstreamRepos[e.Name]; !ok || u.name != e.Name || u.preset != e.Upstreams[0].Preset {
			t.Errorf("%s: %+v", e.Name, u)
		}
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	for _, repo := range guideRepos() {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			for _, tpl := range Templates() {
				g, err := tpl.Render(guides.DataForHost(host, repo, ""))
				if err != nil {
					t.Fatalf("%s/%s: %v", repo.Name, tpl.Env(), err)
				}
				if g.Format != config.FormatRPM || g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: format %q, purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Format, g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || (s.Lang != "bash" && s.Lang != "dockerfile") {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					if !strings.Contains(s.Body, host) {
						t.Errorf("%s/%s/%s does not name the instance:\n%s", repo.Name, tpl.Env(), s.ID, s.Body)
					}
					for _, bad := range []string{"&amp;", "&#", "&lt;", "<no value>", "\x00"} {
						if strings.Contains(s.Body+g.Check+g.Purpose+strings.Join(g.Pitfalls, ""), bad) {
							t.Errorf("%s/%s/%s: the text is escaped or incomplete (%q)", repo.Name, tpl.Env(), s.ID, bad)
						}
					}
					ids = append(ids, s.ID)
				}
				if want := wantGuideSnippets[tpl.Env()]; strings.Join(ids, ",") != strings.Join(want, ",") {
					t.Errorf("%s/%s: snippets %v, want %v", repo.Name, tpl.Env(), ids, want)
				}
			}
		}
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	if _, err := guideFor("rocky").Render(guides.Data{Host: "http://m"}); err == nil {
		t.Error("a guide rendered with no repo")
	}
}

// ---- The rewrites, applied to the repository files the images ship ----

// sedCommand is one sed -i -E command of a snippet: its expressions, and
// the files it names (a shell glob, or "$f" in a loop).
type sedCommand struct {
	exprs []string
	files string
}

var (
	sedLineRE = regexp.MustCompile(`sed -i -E ((?:-e '[^']*' ?)+)(.*)$`)
	sedArgRE  = regexp.MustCompile(`-e '([^']*)'`)
)

// sedCommands finds the sed -i -E commands of a snippet run as a command,
// whose expressions are single-quoted.
func sedCommands(snippet string) []sedCommand {
	var out []sedCommand
	for _, line := range strings.Split(snippet, "\n") {
		m := sedLineRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		var c sedCommand
		for _, a := range sedArgRE.FindAllStringSubmatch(m[1], -1) {
			c.exprs = append(c.exprs, a[1])
		}
		c.files = strings.TrimSpace(m[2])
		out = append(out, c)
	}
	return out
}

// sedExprRE is the one form of expression the guides write: an optional
// /address/, then s|from|to| with optional flags.
var sedExprRE = regexp.MustCompile(`^(?:/([^/]*)/)?s\|([^|]*)\|([^|]*)\|(g?)$`)

// applySed applies sed -E expressions to a file, line by line, as GNU sed
// does. Extended regular expressions and Go's agree on everything the
// guides write but the replacement's back-references, which are rewritten,
// and a "$" in a replacement, which is literal in sed.
func applySed(t *testing.T, exprs []string, file string) string {
	t.Helper()
	type rule struct {
		addr, from *regexp.Regexp
		to         string
		all        bool
	}
	var rules []rule
	for _, e := range exprs {
		m := sedExprRE.FindStringSubmatch(e)
		if m == nil {
			t.Fatalf("an expression the test cannot read: %q", e)
		}
		r := rule{from: regexp.MustCompile(m[2]), all: m[4] == "g"}
		if m[1] != "" {
			r.addr = regexp.MustCompile(m[1])
		}
		r.to = regexp.MustCompile(`\\(\d)`).ReplaceAllString(strings.ReplaceAll(m[3], "$", "$$"), "$${$1}")
		rules = append(rules, r)
	}
	lines := strings.Split(file, "\n")
	for i, line := range lines {
		for _, r := range rules {
			if r.addr != nil && !r.addr.MatchString(line) {
				continue
			}
			if r.all {
				line = r.from.ReplaceAllString(line, r.to)
			} else if loc := r.from.FindStringSubmatchIndex(line); loc != nil {
				line = line[:loc[0]] + string(r.from.ExpandString(nil, r.to, line, loc)) + line[loc[1]:]
			}
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// section is one [section] of a repository file after the rewrite.
type section struct {
	id, file              string
	enabled               bool
	baseurl, mirror, meta string // the active baseurl, mirrorlist and metalink
}

func sections(file, body string) []section {
	var out []section
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			out = append(out, section{id: line[1 : len(line)-1], file: file})
			continue
		}
		if len(out) == 0 || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		s := &out[len(out)-1]
		switch k, v = strings.TrimSpace(k), strings.TrimSpace(v); k {
		case "enabled":
			s.enabled = v == "1"
		case "baseurl":
			s.baseurl = v
		case "mirrorlist":
			s.mirror = v
		case "metalink":
			s.meta = v
		}
	}
	return out
}

// The rewrites of §7 turn the repository files each image ships (checked
// out of the images on 2026-09-26, testdata/repos) into files whose every
// repository is on the mirror, with no mirrorlist or metalink left
// active: the enabled ones, which dnf reads, and the disabled ones, which a
// user may enable. The exceptions are the ones the guides name: Cisco's
// OpenH264 repositories, AlmaLinux's vault, and CentOS Stream's debuginfo
// and source repositories.
func TestRewritesTheRepositoryFiles(t *testing.T) {
	const m = "http://mirror.example:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	for _, c := range []struct {
		env, id string
		images  []string
		files   string // the files the snippet edits, as a glob
		enabled map[string]string
	}{
		{"rocky", "repos.rocky", []string{"rocky9", "rocky10"}, "rocky*.repo", map[string]string{
			"baseos": m + "/rocky/$releasever/BaseOS/$basearch/os/", "appstream": m + "/rocky/$releasever/AppStream/$basearch/os/", "extras": m + "/rocky/$releasever/extras/$basearch/os/"}},
		{"almalinux", "repos.almalinux", []string{"almalinux9", "almalinux10"}, "almalinux*.repo", map[string]string{
			"baseos": m + "/almalinux/$releasever/BaseOS/$basearch/os/", "appstream": m + "/almalinux/$releasever/AppStream/$basearch/os/"}},
		{"centos-stream", "repos.centos-stream", []string{"stream9", "stream10"}, "centos*.repo", map[string]string{
			"baseos": m + "/centos-stream/$stream/BaseOS/$basearch/os/", "appstream": m + "/centos-stream/$stream/AppStream/$basearch/os/",
			"extras-common": m + "/centos-stream/SIGs/$stream/extras/$basearch/extras-common/"}},
		{"fedora", "repos.fedora", []string{"fedora43", "fedora44"}, "fedora*.repo", map[string]string{
			"fedora": m + "/fedora/releases/$releasever/Everything/$basearch/os/", "updates": m + "/fedora/updates/$releasever/Everything/$basearch/"}},
		{"oracle", "repos.oracle", []string{"oracle9"}, "*.repo", map[string]string{
			"ol9_baseos_latest": m + "/oracle/OL9/baseos/latest/$basearch/", "ol9_appstream": m + "/oracle/OL9/appstream/$basearch/"}},
		{"ubi", "repos.ubi", []string{"ubi9", "ubi10"}, "ubi.repo", map[string]string{
			"ubi-9-baseos-rpms": m + "/ubi/ubi9/9/$basearch/baseos/os", "ubi-10-for-$basearch-baseos-rpms": m + "/ubi/ubi10/10/$basearch/baseos/os"}},
		{"epel", "repos.epel", []string{"epel9", "epel10"}, "epel*.repo", map[string]string{
			"epel": m + "/epel/"}},
	} {
		cmds := sedCommands(snips[c.env][c.id])
		if len(cmds) != 1 {
			t.Fatalf("%s: %d sed commands", c.id, len(cmds))
		}
		for _, img := range c.images {
			files, _ := filepath.Glob(filepath.Join("testdata/repos", img, c.files))
			if len(files) == 0 {
				t.Fatalf("%s: no files", img)
			}
			var all []section
			for _, f := range files {
				b, err := os.ReadFile(f)
				if err != nil {
					t.Fatal(err)
				}
				body := string(b)
				// The loops of the snippets leave Cisco's files alone, and
				// the EPEL sed names epel.repo and epel-testing.repo only.
				if !strings.Contains(f, "cisco") {
					body = applySed(t, cmds[0].exprs, body)
				}
				all = append(all, sections(filepath.Base(f), body)...)
			}
			for _, s := range all {
				switch {
				case strings.Contains(s.id, "cisco-openh264"):
					if s.meta == "" || s.baseurl != "" {
						t.Errorf("%s %s: Cisco's repository was changed: %+v", img, s.id, s)
					}
					continue
				case s.mirror != "" || s.meta != "":
					t.Errorf("%s %s (%s): a mirrorlist or metalink is left: %+v", img, s.id, s.file, s)
				case c.env == "centos-stream" && (strings.HasSuffix(s.id, "-debuginfo") || strings.HasSuffix(s.id, "-source")):
					if s.baseurl != "" || s.enabled {
						t.Errorf("%s %s: %+v", img, s.id, s)
					}
					continue
				case c.env == "almalinux" && strings.HasPrefix(s.baseurl, "https://vault.almalinux.org/"):
					continue
				case !strings.HasPrefix(s.baseurl, m+"/"+c.env+"/"):
					t.Errorf("%s %s (%s): baseurl %q is not on the mirror", img, s.id, s.file, s.baseurl)
				case strings.Contains(strings.TrimPrefix(s.baseurl, "http://"), "//"):
					t.Errorf("%s %s: a double slash in %q", img, s.id, s.baseurl)
				}
			}
			for id, want := range c.enabled {
				i := slices.IndexFunc(all, func(s section) bool { return s.id == id })
				if i < 0 {
					if !strings.Contains(id, "ubi-") {
						t.Errorf("%s: no section %s", img, id)
					}
					continue
				}
				if s := all[i]; !strings.HasPrefix(s.baseurl, want) {
					t.Errorf("%s %s: baseurl %q, want %q", img, id, s.baseurl, want)
				}
			}
		}
	}
	// Rawhide's baseurl has a double slash (development/rawhide//Everything),
	// which the Fedora rewrite folds.
	rawhide := "[rawhide]\n#baseurl=http://download.example/pub/fedora/linux/development/rawhide//Everything/$basearch/os/\nmetalink=https://mirrors.fedoraproject.org/metalink?repo=rawhide&arch=$basearch\n"
	got := applySed(t, sedCommands(snips["fedora"]["repos.fedora"])[0].exprs, rawhide)
	if s := sections("r", got)[0]; s.baseurl != m+"/fedora/development/rawhide/Everything/$basearch/os/" || s.meta != "" {
		t.Errorf("rawhide: %+v", s)
	}
}

// unquoteDouble is what sh makes of a double-quoted word with DNF_MIRROR
// set: "\" escapes "$", "`", "\"" and "\\" only, and ${DNF_MIRROR} expands.
func unquoteDouble(s, mirror string) string {
	s = strings.ReplaceAll(s, "${DNF_MIRROR}", "\x00")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && strings.ContainsRune("$`\"\\", rune(s[i+1])) {
			i++
		}
		b.WriteByte(s[i])
	}
	return strings.ReplaceAll(b.String(), "\x00", mirror)
}

// The Dockerfile snippets hand sed the same expressions as the commands,
// once the shell has read their double quotes with DNF_MIRROR set to the
// mirror (rpm spec §7).
func TestDockerfileRewritesAreTheCommands(t *testing.T) {
	const m = "http://m:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	for env, id := range map[string]string{"rocky": "dockerfile.rocky", "almalinux": "dockerfile.almalinux", "fedora": "dockerfile.fedora", "ubi": "dockerfile.ubi"} {
		cmd := sedCommands(snips[env]["repos."+env])[0].exprs
		var sedLine string
		for _, l := range strings.Split(snips["dockerfile"][id], "\n") {
			if strings.Contains(l, "sed -i -E") {
				sedLine = l
			}
		}
		var build []string
		for _, a := range regexp.MustCompile(`-e "((?:[^"\\]|\\.)*)"`).FindAllStringSubmatch(sedLine, -1) {
			build = append(build, unquoteDouble(a[1], m))
		}
		if !slices.Equal(build, cmd) {
			t.Errorf("%s:\n%q\nwant\n%q", id, build, cmd)
		}
	}
}

// The Dockerfile snippets take the mirror and the packages as build
// arguments, and copy, rewrite, install and restore in one RUN (rpm spec
// §7), from the images the matrix builds.
func TestDockerfileSnippets(t *testing.T) {
	snips := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[0], ""))
	for id, from := range map[string]string{
		"dockerfile.rocky": "FROM rockylinux/rockylinux:9", "dockerfile.almalinux": "FROM almalinux:9", "dockerfile.fedora": "FROM fedora:44",
		"dockerfile.ubi": "FROM registry.access.redhat.com/ubi9/ubi:latest", "dockerfile.amazonlinux": "FROM amazonlinux:2023",
	} {
		body := snips["dockerfile"][id]
		for _, w := range []string{from + "\n", "ARG DNF_MIRROR=http://m:8080\n", `ARG PACKAGES="`, `if [ -n "$DNF_MIRROR" ]; then`,
			"dnf install -y $PACKAGES;", "dnf clean all;", `mv "$f" "${f%.kissmirror.bak}"`} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", id, w, body)
			}
		}
		if n := strings.Count(body, "RUN "); n != 1 {
			t.Errorf("%s: %d RUN steps", id, n)
		}
	}
}

// listing is the Lookup of a configuration that lists the named rpm repos.
func listing(names ...string) func(string) *config.Repo {
	return func(name string) *config.Repo {
		if slices.Contains(names, name) {
			return rpmRepo(name, "", "http://x/")
		}
		return nil
	}
}

// A catalogue entry exists only when listed (defaults spec §8): a snippet
// rewrites a client to it only then, and otherwise carries a comment naming
// the repo to list and rewrites nothing; the prose promises the mirror only
// for what is listed (rpm spec §7).
func TestGuidesOnlyNameListedRepos(t *testing.T) {
	const m = "http://mirror.example:8080"
	snippetOf := map[string][]string{
		"rocky": {"repos.rocky", "dockerfile.rocky"}, "almalinux": {"repos.almalinux", "dockerfile.almalinux"},
		"centos-stream": {"repos.centos-stream"}, "fedora": {"repos.fedora", "dockerfile.fedora"}, "oracle": {"repos.oracle"},
		"ubi": {"repos.ubi", "dockerfile.ubi"}, "amazonlinux": {"repos.amazonlinux", "dockerfile.amazonlinux"}, "epel": {"repos.epel"},
		"docker-ce-rpm": {"docker-ce-rpm.repo"}, "microsoft-rpm": {"microsoft-rpm.repo"}, "postgresql-rpm": {"postgresql-rpm.repo"},
		"nodesource-rpm": {"nodesource-rpm.repo"}, "hashicorp": {"hashicorp.repo"},
	}
	envOf := func(id string) string {
		if strings.HasPrefix(id, "dockerfile.") {
			return "dockerfile"
		}
		if e, ok := strings.CutSuffix(id, ".repo"); ok {
			return e
		}
		return strings.TrimPrefix(id, "repos.")
	}
	for _, listed := range [][]string{{"rocky"}, {"acme-rpm"}, {"rocky", "epel", "hashicorp"}} {
		d := guides.DataForHost(m, guideRepos()[2], "")
		d.Lookup = listing(listed...)
		snips := renderAll(t, d)
		for entry, ids := range snippetOf {
			missing := !slices.Contains(listed, entry)
			for _, id := range ids {
				body := snips[envOf(id)][id]
				hasNote := strings.Contains(body, "add "+entry+": under repos:")
				writes := strings.Contains(body, "sed -i") || strings.Contains(body, "cat > ") || strings.Contains(body, "dnf install -y http")
				if hasNote != missing || writes == missing {
					t.Errorf("%v listed, %s: note %v, rewrites %v:\n%s", listed, id, hasNote, writes, body)
				}
				if missing && strings.Contains(body, m+"/"+entry) {
					t.Errorf("%s names %s, which is not listed:\n%s", id, entry, body)
				}
			}
			if env := entry; env != "docker-ce-rpm" || true {
				g, err := guideFor(env).Render(d)
				if err != nil {
					t.Fatal(err)
				}
				prose := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
				through := regexp.MustCompile(`(through |` + regexp.QuoteMeta(m) + `/)` + regexp.QuoteMeta(entry) + `([^-\w]|$)`)
				if missing && through.MatchString(prose) {
					t.Errorf("the %s guide sends traffic through %s, which is not listed:\n%s", env, entry, prose)
				}
			}
		}
	}
}

// A configuration that lists every catalogue entry renders the guides
// exactly as one rendered without a configuration.
func TestGuidesWithEveryRepoListed(t *testing.T) {
	var all []string
	for name := range upstreamRepos {
		all = append(all, name)
	}
	for _, repo := range guideRepos() {
		d := guides.DataForHost("http://m:8080", repo, "")
		without := renderAll(t, d)
		d.Lookup = listing(append(all, repo.Name)...)
		for env, snips := range renderAll(t, d) {
			for id, body := range snips {
				if body != without[env][id] {
					t.Errorf("%s/%s for %s differs:\n%s\nwant\n%s", env, id, repo.Name, body, without[env][id])
				}
			}
		}
	}
}

// A repo on a catalogue entry's preset under another name is the one its
// guides rewrite to; the other entries keep the catalogue's names.
func TestCatalogueRepoNames(t *testing.T) {
	d := guides.DataForHost("http://m:8080", rpmRepo("mirror-rocky", "dl.rockylinux.org", "https://dl.rockylinux.org/pub/rocky/"), "")
	snips := renderAll(t, d)
	if !strings.Contains(snips["rocky"]["repos.rocky"], "baseurl=http://m:8080/mirror-rocky/") ||
		!strings.Contains(snips["dockerfile"]["dockerfile.rocky"], "${DNF_MIRROR}/mirror-rocky/") ||
		!strings.Contains(snips["fedora"]["repos.fedora"], "http://m:8080/fedora/") {
		t.Errorf("names:\n%s\n%s", snips["rocky"]["repos.rocky"], snips["dockerfile"]["dockerfile.rocky"])
	}
	if g, _ := guideFor("private").Render(d); strings.Contains(g.Purpose, "mirror-rocky") {
		t.Errorf("a catalogue entry's repo is taken for a company's: %s", g.Purpose)
	}
}

// Every guide's pitfalls say what §7 lists: http works, since gpgcheck
// verifies every package; dnf's metadata_expire adds to the ttl;
// repo_gpgcheck may fail once during a push; metadata fetched elsewhere
// gets the packages proxied; the mirror's URL stays in a layer unless the
// restore runs.
func TestPitfallsCoverSpec7(t *testing.T) {
	for _, host := range []string{"http://m:8080", "https://m"} {
		for _, tpl := range Templates() {
			g, err := tpl.Render(guides.DataForHost(host, guideRepos()[0], ""))
			if err != nil {
				t.Fatal(err)
			}
			p := strings.Join(g.Pitfalls, "\n")
			for _, w := range []string{"Plain http", "gpgcheck verifies every package", "metadata_expire", "repo_gpgcheck=1", "proxied, not cached", "into that image layer"} {
				if host == "http://m:8080" && w == "Plain http" {
					w = "plain http"
				}
				if !strings.Contains(p, w) {
					t.Errorf("%s (%s): the pitfalls lack %q:\n%s", tpl.Env(), host, w, p)
				}
			}
		}
	}
}

// fakeTools writes executables that stand for the image's tools: each
// prints what the map gives it, or runs it as a shell body.
func fakeTools(t *testing.T, tools map[string]string) string {
	t.Helper()
	bin := t.TempDir()
	for name, body := range tools {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// runSnippet runs a snippet with sh -e, its absolute paths moved under a
// temporary root and the tools given in front of PATH.
func runSnippet(t *testing.T, body, root, bin string, env ...string) string {
	t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	// Only paths the shell opens: a file:// URL in a repository file names
	// the path the image will have.
	body = regexp.MustCompile(`(^|[ "'])/(etc|usr/share/dnf5)/`).ReplaceAllString(body, "${1}"+root+"/${2}/")
	cmd := exec.Command(sh, "-ec", body)
	cmd.Env = append([]string{"PATH=" + bin + ":" + os.Getenv("PATH")}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v:\n%s\n---\n%s", err, out, body)
	}
	return string(out)
}

// The repository files the third-party guides write name the mirror for
// their packages and their keys, check every package, the repository's
// metadata too for PGDG, with its aarch64 key on aarch64, and leave dnf's
// variables to dnf (rpm spec §7).
func TestThirdPartyRepositoryFiles(t *testing.T) {
	const m = "http://m:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))
	for _, c := range []struct {
		id, file, arch string
		env            []string
		want           []string
	}{
		{"docker-ce-rpm.repo", "docker-ce.repo", "x86_64", nil, []string{"baseurl=" + m + "/docker-ce-rpm/centos/$releasever/$basearch/stable", "gpgkey=" + m + "/docker-ce-rpm/centos/gpg"}},
		{"docker-ce-rpm.repo", "docker-ce.repo", "x86_64", []string{"DISTRO=fedora"}, []string{"baseurl=" + m + "/docker-ce-rpm/fedora/$releasever/$basearch/stable"}},
		{"microsoft-rpm.repo", "microsoft-prod.repo", "x86_64", nil, []string{"baseurl=" + m + "/microsoft-rpm/rhel/9/prod/", "gpgkey=" + m + "/microsoft-rpm/keys/microsoft.asc"}},
		{"postgresql-rpm.repo", "pgdg.repo", "x86_64", nil, []string{"[pgdg17]", "baseurl=" + m + "/postgresql-rpm/17/redhat/rhel-$releasever-$basearch", "baseurl=" + m + "/postgresql-rpm/common/redhat/rhel-$releasever-$basearch", "repo_gpgcheck=1", "gpgkey=" + m + "/postgresql-rpm/keys/PGDG-RPM-GPG-KEY-RHEL\n"}},
		{"postgresql-rpm.repo", "pgdg.repo", "aarch64", []string{"PG_MAJOR=16"}, []string{"[pgdg16]", "gpgkey=" + m + "/postgresql-rpm/keys/PGDG-RPM-GPG-KEY-AARCH64-RHEL\n"}},
		{"nodesource-rpm.repo", "nodesource-nodejs.repo", "x86_64", nil, []string{"baseurl=" + m + "/nodesource-rpm/pub_22.x/nodistro/nodejs/$basearch", "gpgkey=" + m + "/nodesource-rpm/gpgkey/ns-operations-public.key"}},
		{"hashicorp.repo", "hashicorp.repo", "x86_64", nil, []string{"baseurl=" + m + "/hashicorp/RHEL/$releasever/$basearch/stable", "gpgkey=" + m + "/hashicorp/gpg"}},
	} {
		root := t.TempDir()
		if err := os.MkdirAll(root+"/etc/yum.repos.d", 0o755); err != nil {
			t.Fatal(err)
		}
		bin := fakeTools(t, map[string]string{"dnf": "exit 0", "rpm": `[ "$1 $2" = "-E %rhel" ] && echo 9`, "uname": "echo " + c.arch})
		runSnippet(t, snips[c.id[:strings.Index(c.id, ".repo")]][c.id], root, bin, c.env...)
		b, err := os.ReadFile(root + "/etc/yum.repos.d/" + c.file)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range append(c.want, "enabled=1", "gpgcheck=1") {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s (%s %v): %s lacks %q:\n%s", c.id, c.arch, c.env, c.file, w, b)
			}
		}
		for _, s := range sections(c.file, string(b)) {
			if !strings.HasPrefix(s.baseurl, m+"/") {
				t.Errorf("%s: %+v", c.id, s)
			}
		}
	}
}

// The company repository's guide names the repo it is rendered for when
// that is not a catalogue entry's, asks for the name otherwise, fetches
// the key through the mirror, and writes a section whose baseurl keeps
// dnf's variables (rpm spec §5.3, §7).
func TestPrivateGuide(t *testing.T) {
	const m = "http://m:8080"
	body := renderAll(t, guides.DataForHost(m, guideRepos()[2], ""))["private"]["repos.private"]
	root := t.TempDir()
	for _, d := range []string{"/etc/yum.repos.d", "/etc/pki/rpm-gpg"} {
		if err := os.MkdirAll(root+d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bin := fakeTools(t, map[string]string{"dnf": "exit 0", "curl": `[ "$1 $2" = "-fsS -o" ] && echo "key from $4" > "$3"`})
	runSnippet(t, body, root, bin, "REPO_PATH=el9/$basearch", "KEY=RPM-GPG-KEY-kissmirror-test")
	b, err := os.ReadFile(root + "/etc/yum.repos.d/acme-rpm.repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"[acme-rpm]\n", "baseurl=" + m + "/acme-rpm/el9/$basearch/\n", "gpgcheck=1\n", "gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-acme-rpm\n"} {
		if !strings.Contains(string(b), w) {
			t.Errorf("the section lacks %q:\n%s", w, b)
		}
	}
	if k, _ := os.ReadFile(root + "/etc/pki/rpm-gpg/RPM-GPG-KEY-acme-rpm"); string(k) != "key from "+m+"/acme-rpm/RPM-GPG-KEY-kissmirror-test\n" {
		t.Errorf("the key: %q", k)
	}
	// Rendered for a catalogue entry's repo, it asks for the name.
	if body := renderAll(t, guides.DataForHost(m, guideRepos()[0], ""))["private"]["repos.private"]; !strings.Contains(body, `REPO="${REPO:?set REPO`) || strings.Contains(body, "?set REPO to the name of the company repository's") {
		t.Errorf("for rocky:\n%s", body)
	}
}

// The guides' fetch runs under sh with curl alone, with wget alone, and
// fails with neither, rather than leave an empty key behind.
func TestFetchWithCurlOrWget(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	body := renderAll(t, guides.DataForHost("http://m:8080", guideRepos()[2], ""))["private"]["repos.private"]
	var fn string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "fetch() {") {
			fn = l
		}
	}
	fakes := map[string]string{
		"wget": "#!/bin/sh\n[ \"$1 $2\" = \"-q -O\" ] || exit 2\necho \"wget $4\" > \"$3\"\n",
		"curl": "#!/bin/sh\n[ \"$1 $2\" = \"-fsS -o\" ] || exit 2\necho \"curl $4\" > \"$3\"\n",
	}
	for _, c := range []struct {
		tools []string
		want  string
	}{{[]string{"wget"}, "wget http://m/k"}, {[]string{"curl"}, "curl http://m/k"}, {[]string{"wget", "curl"}, "curl http://m/k"}, {nil, ""}} {
		bin, out := t.TempDir(), filepath.Join(t.TempDir(), "key")
		for _, tool := range c.tools {
			if err := os.WriteFile(filepath.Join(bin, tool), []byte(fakes[tool]), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(sh, "-ec", fn+"\nfetch "+out+" http://m/k")
		cmd.Env = []string{"PATH=" + bin}
		msg, err := cmd.CombinedOutput()
		got, _ := os.ReadFile(out)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("with no tool: fetch passed (%s)", msg)
		case c.want != "" && (err != nil || strings.TrimSpace(string(got)) != c.want):
			t.Errorf("with %v: %v, %q (%s)", c.tools, err, got, msg)
		}
	}
}

// gnuSed reports whether the sed on PATH is GNU sed, which the snippets'
// sed -i -E is written for: the images all have it.
func gnuSed() bool {
	out, err := exec.Command("sed", "--version").CombinedOutput()
	return err == nil && strings.Contains(string(out), "GNU")
}

// The Amazon Linux snippet resolves the image's release through the mirror
// and writes the guids path its mirror.list names as each repository's
// baseurl; the Fedora snippet copies Rawhide's repository files from
// /usr/share/dnf5/repos.d and leaves Cisco's alone. Both run with GNU sed,
// as in the images (rpm spec §7); the live smoke ran them in the images.
func TestSnippetsRunWithGNUSed(t *testing.T) {
	if !gnuSed() {
		t.Skip("sed is not GNU sed")
	}
	const m = "http://m:8080"
	snips := renderAll(t, guides.DataForHost(m, guideRepos()[1], ""))
	root := t.TempDir()
	os.MkdirAll(root+"/etc/yum.repos.d", 0o755)
	b, _ := os.ReadFile("testdata/repos/amazonlinux2023/amazonlinux.repo")
	os.WriteFile(root+"/etc/yum.repos.d/amazonlinux.repo", b, 0o644)
	bin := fakeTools(t, map[string]string{
		"dnf": "exit 0", "uname": "echo aarch64", "rpm": `echo 2023.12.20260831`,
		"curl": `case "$2" in ` + m + `/amazonlinux/al2023/core/mirrors/2023.12.20260831/*/mirror.list) p=${2#*2023.12.20260831/}; echo "https://cdn.amazonlinux.com/al2023/core/guids/abc/${p%/mirror.list}/";; *) exit 22;; esac`,
	})
	runSnippet(t, snips["amazonlinux"]["repos.amazonlinux"], root, bin)
	got, _ := os.ReadFile(root + "/etc/yum.repos.d/amazonlinux.repo")
	for _, w := range []string{"baseurl=" + m + "/amazonlinux/al2023/core/guids/abc/aarch64/\n", "baseurl=" + m + "/amazonlinux/al2023/core/guids/abc/SRPMS/\n", "baseurl=" + m + "/amazonlinux/al2023/core/guids/abc/debuginfo/aarch64/\n"} {
		if !strings.Contains(string(got), w) || strings.Contains(string(got), "\nmirrorlist=") {
			t.Errorf("amazonlinux.repo lacks %q:\n%s", w, got)
		}
	}

	root = t.TempDir()
	os.MkdirAll(root+"/etc/yum.repos.d", 0o755)
	os.MkdirAll(root+"/usr/share/dnf5/repos.d", 0o755)
	for _, f := range []string{"fedora.repo", "fedora-cisco-openh264.repo"} {
		b, _ := os.ReadFile("testdata/repos/fedora44/" + f)
		os.WriteFile(root+"/usr/share/dnf5/repos.d/"+f, b, 0o644)
	}
	runSnippet(t, snips["fedora"]["repos.fedora"], root, fakeTools(t, map[string]string{"dnf": "exit 0"}))
	got, _ = os.ReadFile(root + "/etc/yum.repos.d/fedora.repo")
	cisco, _ := os.ReadFile(root + "/etc/yum.repos.d/fedora-cisco-openh264.repo")
	if !strings.Contains(string(got), "baseurl="+m+"/fedora/releases/$releasever/Everything/$basearch/os/") || !strings.Contains(string(cisco), "\nmetalink=") {
		t.Errorf("fedora.repo:\n%s\ncisco:\n%s", got, cisco)
	}
}

// Nothing a guide installs or trusts is fetched unchecked through the mirror
// (rpm spec §7): the EPEL guide installs epel-release from the
// distribution's own repository, signed with its key, never by URL; and a
// guide that fetches a signing key through the mirror says that over plain
// http the key is only as trustworthy as the network.
func TestNothingTrustedUnchecked(t *testing.T) {
	d := guides.DataForHost("http://m:8080", guideRepos()[0], "")
	snips := renderAll(t, d)
	epel := snips["epel"]["repos.epel"]
	if !strings.Contains(epel, "dnf install -y epel-release\n") || strings.Contains(epel, ".noarch.rpm") {
		t.Errorf("the EPEL snippet:\n%s", epel)
	}
	for _, tpl := range Templates() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatal(err)
		}
		fetchesKey := false
		for _, s := range g.Snippets {
			fetchesKey = fetchesKey || strings.Contains(s.Body, "gpgkey=http") || strings.Contains(s.Body, `fetch "/etc/pki/rpm-gpg/`)
		}
		warns := strings.Contains(strings.Join(g.Pitfalls, "\n"), "only as trustworthy as the network")
		if fetchesKey != warns {
			t.Errorf("%s: fetches a key through the mirror %v, warns %v", tpl.Env(), fetchesKey, warns)
		}
	}
}

// TestDNFCheckMatchesRealLabels runs "dnf.check" (rpm spec §7) against text
// shaped exactly like dnf5's own `repo info --enabled` (captured from a real
// Fedora 44 container on 2026-09-27, mirrors.fedoraproject.org reachable):
// the label spelling and the padding before the colon it looks for. This is
// the check's own evidence, independent of any live repository: previously
// that evidence came only from fedora-cisco-openh264, which the matrix rows
// now disable offline (final review I1), so nothing else demonstrated that
// the grep still recognises dnf5's real output. It also covers dnf4's
// `repolist --enabled -v` labels the same block falls back to.
func TestDNFCheckMatchesRealLabels(t *testing.T) {
	const host = "http://m:8080"
	check := renderAll(t, guides.DataForHost(host, guideRepos()[0], ""))["fedora"]["dnf.check"]
	// dnfProbe answers "makecache" with success and "repo info --enabled" (or
	// dnf4's "repolist --enabled -v") with the file DNFOUT names, so the
	// canned text below is never embedded in the executable itself.
	const dnfProbe = `
case "$1" in
makecache) exit 0 ;;
esac
case "$1 $2 $3" in
"repo info --enabled"|"repolist --enabled -v") cat "$DNFOUT"; exit 0 ;;
esac
exit 1
`
	for _, c := range []struct {
		name, out, wantLine, wantAbsent string
	}{
		{
			name: "a repository left on its own metalink is printed, unfiltered",
			out: "Repo ID              : fedora-cisco-openh264\n" +
				"Config file          : /etc/yum.repos.d/fedora-cisco-openh264.repo\n" +
				"URLs                 : \n" +
				"  Base URL           : https://codecs.fedoraproject.org/openh264/44/x86_64/ (1 more)\n" +
				"  Metalink           : https://mirrors.fedoraproject.org/metalink?repo=fedora-cisco-openh264-44&arch=x86_64\n",
			wantLine: "  Metalink           : https://mirrors.fedoraproject.org/metalink?repo=fedora-cisco-openh264-44&arch=x86_64",
		},
		{
			name: "a repository rewritten to the mirror is filtered out",
			out: "Repo ID              : fedora\n" +
				"Config file          : /etc/yum.repos.d/fedora.repo\n" +
				"URLs                 : \n" +
				"  Base URL           : " + host + "/fedora/releases/44/Everything/x86_64/os/ (0 more)\n",
			wantLine:   "every enabled repository goes through " + host,
			wantAbsent: host + "/fedora/releases",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			outFile := filepath.Join(dir, "dnfout")
			if err := os.WriteFile(outFile, []byte(c.out), 0o644); err != nil {
				t.Fatal(err)
			}
			bin := fakeTools(t, map[string]string{"dnf": dnfProbe, "dnf5": "exit 0"})
			got := runSnippet(t, check, t.TempDir(), bin, "DNFOUT="+outFile)
			if !strings.Contains(got, c.wantLine) {
				t.Errorf("dnf.check lacks %q:\n%s", c.wantLine, got)
			}
			if c.wantAbsent != "" && strings.Contains(got, c.wantAbsent) {
				t.Errorf("dnf.check should filter %q out:\n%s", c.wantAbsent, got)
			}
		})
	}
}
```

Unpack `internal/format/rpm/testdata/repos/` (37 files: real upstream files kept byte for byte, some without a final newline, so they come as an archive):

```bash
mkdir -p internal/format/rpm/testdata/repos/ && base64 -d <<'ARCHIVE' | tar -xzf - -C internal/format/rpm/testdata/repos/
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
KFCgQIECBQoUKIcu/wceDmm6AJABAA==
ARCHIVE
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/rpm/`
Expected: build failure: `undefined: Templates`.

- [ ] **Step 3: Write the implementation**

Create `internal/format/rpm/guides.go`:

```go
package rpm

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation. They are text templates, as the other formats'
// are: what they render is a command or a file a user copies, and escaping
// belongs to the page that shows it.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (rpm spec §7, §8.2).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// distroSnippets are the snippets of a distribution's guide: its rewrite
// and the check.
func distroSnippets(env, what string) []snippetSpec {
	return []snippetSpec{
		{id: "repos." + env, title: "Point " + what + " at the mirror", lang: "bash"},
		{id: "dnf.check", title: "Check that every enabled repository goes through the mirror", lang: "bash"},
	}
}

// repoFileSnippet is the snippet of a third-party repository's guide: its
// repository file, written through the mirror.
func repoFileSnippet(env, what string) []snippetSpec {
	return []snippetSpec{{id: env + ".repo", title: "Add " + what + " through the mirror", lang: "bash"}}
}

// specs are the environments of rpm spec §7, in the order the index lists
// them.
var specs = []guideSpec{
	{env: "rocky", title: "Rocky Linux", snippets: distroSnippets("rocky", "Rocky Linux's repositories")},
	{env: "almalinux", title: "AlmaLinux", snippets: distroSnippets("almalinux", "AlmaLinux's repositories")},
	{env: "centos-stream", title: "CentOS Stream", snippets: distroSnippets("centos-stream", "CentOS Stream's repositories")},
	{env: "fedora", title: "Fedora", snippets: distroSnippets("fedora", "Fedora's repositories")},
	{env: "oracle", title: "Oracle Linux", snippets: distroSnippets("oracle", "Oracle Linux's repositories")},
	{env: "ubi", title: "Red Hat Universal Base Image", snippets: distroSnippets("ubi", "the UBI repositories")},
	{env: "amazonlinux", title: "Amazon Linux 2023", snippets: distroSnippets("amazonlinux", "Amazon Linux's repositories")},
	{env: "epel", title: "EPEL", snippets: []snippetSpec{
		{id: "repos.epel", title: "Install EPEL and point it at the mirror", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.rocky", title: "A Rocky Linux image", lang: "dockerfile"},
		{id: "dockerfile.almalinux", title: "An AlmaLinux image", lang: "dockerfile"},
		{id: "dockerfile.fedora", title: "A Fedora image", lang: "dockerfile"},
		{id: "dockerfile.ubi", title: "A UBI image", lang: "dockerfile"},
		{id: "dockerfile.amazonlinux", title: "An Amazon Linux 2023 image", lang: "dockerfile"},
	}},
	{env: "docker-ce-rpm", title: "Docker Engine (RPM)", snippets: repoFileSnippet("docker-ce-rpm", "Docker's repository")},
	{env: "microsoft-rpm", title: "Microsoft packages (RPM)", snippets: repoFileSnippet("microsoft-rpm", "Microsoft's repository")},
	{env: "postgresql-rpm", title: "PostgreSQL (PGDG, RPM)", snippets: repoFileSnippet("postgresql-rpm", "the PGDG repository")},
	{env: "nodesource-rpm", title: "Node.js (NodeSource, RPM)", snippets: repoFileSnippet("nodesource-rpm", "NodeSource's repository")},
	{env: "hashicorp", title: "HashiCorp", snippets: repoFileSnippet("hashicorp", "HashiCorp's repository")},
	{env: "private", title: "A company RPM repository", snippets: []snippetSpec{
		{id: "repos.private", title: "Add the repository and its key", lang: "bash"},
	}},
}

// Templates are the rpm guides of §7, one per environment.
func Templates() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// commonFile holds the blocks every environment's template may use: the
// pitfalls §7 gives every guide, and the check.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("rpm: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("rpm: guide %s: %v", s.env, err))
		}
	}
	return &guideTemplate{spec: s, tmpl: t}
}

func (g *guideTemplate) Env() string   { return g.spec.env }
func (g *guideTemplate) Title() string { return g.spec.title }

// Render produces the guide for one instance and one repo.
func (g *guideTemplate) Render(d guides.Data) (guides.Guide, error) {
	v, err := newView(d)
	if err != nil {
		return guides.Guide{}, err
	}
	out := guides.Guide{Format: config.FormatRPM, Env: g.spec.env, Title: g.spec.title}
	if out.Purpose, err = g.block("purpose", v); err != nil {
		return guides.Guide{}, err
	}
	if out.Check, err = g.block("check", v); err != nil {
		return guides.Guide{}, err
	}
	pitfalls, err := g.block("pitfalls", v)
	if err != nil {
		return guides.Guide{}, err
	}
	for _, line := range strings.Split(pitfalls, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out.Pitfalls = append(out.Pitfalls, line)
		}
	}
	for _, s := range g.spec.snippets {
		body, err := g.block("snippet:"+s.id, v)
		if err != nil {
			return guides.Guide{}, err
		}
		if body == "" {
			return guides.Guide{}, fmt.Errorf("rpm: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("rpm: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("rpm: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// upstreamRepo is a catalogue entry a guide rewrites a client to (§5.1):
// its default name, its preset, the host clients use without the mirror,
// and the sed -E expressions of its rewrite, whose replacement puts the
// mirror where mirrorMark is.
type upstreamRepo struct {
	name, preset, host, what string
	rewrite                  []string
}

// mirrorMark stands for the mirror's URL of the repo in a rewrite.
const mirrorMark = "\x00mirror\x00"

// centosRepos are CentOS Stream's repositories, by the name its metalinks
// give them and their directory on mirror.stream.centos.org.
var centosRepos = [][2]string{
	{"baseos", "BaseOS"}, {"appstream", "AppStream"}, {"crb", "CRB"},
	{"highavailability", "HighAvailability"}, {"nfv", "NFV"}, {"rt", "RT"}, {"resilientstorage", "ResilientStorage"},
}

// upstreamRepos are the catalogue entries of §5.1, by the guide's
// environment. The rewrites were checked against the repository files of
// rockylinux/rockylinux:9 and :10, almalinux:9 and :10,
// quay.io/centos/centos:stream9 and :stream10, fedora:43 and :44,
// oraclelinux:9, ubi9 and ubi10, amazonlinux:2023 and epel-release 9 and
// 10 on 2026-09-26 (§7).
var upstreamRepos = map[string]upstreamRepo{
	// Rocky ships each section's baseurl commented out, on
	// http://dl.rockylinux.org/$contentdir/, beside its mirrorlist.
	"rocky": {name: "rocky", preset: "dl.rockylinux.org", host: "dl.rockylinux.org", what: "Rocky Linux", rewrite: []string{
		`s|^mirrorlist=|#mirrorlist=|`,
		`s|^#?baseurl=https?://dl\.rockylinux\.org/\$contentdir/|baseurl=` + mirrorMark + `/|`,
	}},
	// AlmaLinux ships "# baseurl=" on repo.almalinux.org for its
	// repositories, and on vault.almalinux.org for their debuginfo and
	// source, which stay there.
	"almalinux": {name: "almalinux", preset: "repo.almalinux.org", host: "repo.almalinux.org", what: "AlmaLinux", rewrite: []string{
		`s|^mirrorlist=|#mirrorlist=|`,
		`s|^# ?baseurl=https?://repo\.almalinux\.org/almalinux/|baseurl=` + mirrorMark + `/|`,
		`s|^# ?baseurl=(https://vault\.almalinux\.org/)|baseurl=\1|`,
	}},
	// CentOS Stream ships metalinks only: each repository's metalink
	// becomes the baseurl of its directory; those of the debuginfo and
	// source repositories are commented out.
	"centos-stream": {name: "centos-stream", preset: "mirror.stream.centos.org", host: "mirror.stream.centos.org", what: "CentOS Stream", rewrite: centosRewrite()},
	// Fedora ships "#baseurl=" on download.example beside its metalink.
	// Rawhide's has a double slash, which the last expression folds.
	"fedora": {name: "fedora", preset: "dl.fedoraproject.org", host: "dl.fedoraproject.org", what: "Fedora", rewrite: []string{
		`s|^metalink=|#metalink=|`,
		`s|^#baseurl=https?://download\.example/pub/fedora/linux/|baseurl=` + mirrorMark + `/|`,
		`/^baseurl=/s|([^:/])//+|\1/|g`,
	}},
	// epel-release writes "#baseurl=" on download.example too.
	"epel": {name: "epel", preset: "dl.fedoraproject.org-epel", host: "dl.fedoraproject.org", what: "EPEL", rewrite: []string{
		`s|^metalink=|#metalink=|`,
		`s|^#baseurl=https?://download\.example/pub/epel/|baseurl=` + mirrorMark + `/|`,
	}},
	// Oracle Linux's baseurls name yum$ociregion.$ocidomain, which is
	// yum.oracle.com outside Oracle's cloud.
	"oracle": {name: "oracle", preset: "yum.oracle.com", host: "yum.oracle.com", what: "Oracle Linux", rewrite: []string{
		`s|^baseurl=https?://yum[^/]*/repo/OracleLinux/|baseurl=` + mirrorMark + `/|`,
	}},
	// UBI writes "baseurl = " with spaces, and every section, disabled ones
	// included, on cdn-ubi.redhat.com.
	"ubi": {name: "ubi", preset: "cdn-ubi.redhat.com", host: "cdn-ubi.redhat.com", what: "UBI", rewrite: []string{
		`s|^(baseurl *= *)https?://cdn-ubi\.redhat\.com/content/public/ubi/dist/|\1` + mirrorMark + `/|`,
	}},
	// Amazon Linux's are mirrorlists the guide resolves (amazonlinux.tmpl).
	"amazonlinux":    {name: "amazonlinux", preset: "cdn.amazonlinux.com", host: "cdn.amazonlinux.com", what: "Amazon Linux"},
	"docker-ce-rpm":  {name: "docker-ce-rpm", preset: "download.docker.com-rpm", host: "download.docker.com", what: "Docker's repository"},
	"microsoft-rpm":  {name: "microsoft-rpm", preset: "packages.microsoft.com-rpm", host: "packages.microsoft.com", what: "Microsoft's repository"},
	"postgresql-rpm": {name: "postgresql-rpm", preset: "download.postgresql.org", host: "download.postgresql.org", what: "The PGDG repository"},
	"nodesource-rpm": {name: "nodesource-rpm", preset: "rpm.nodesource.com", host: "rpm.nodesource.com", what: "NodeSource's repository"},
	"hashicorp":      {name: "hashicorp", preset: "rpm.releases.hashicorp.com", host: "rpm.releases.hashicorp.com", what: "HashiCorp's repository"},
}

// centosRewrite is CentOS Stream's rewrite: a metalink names its repository
// as repo=centos-<name>-$stream, and its directory is <Name>; extras-common
// is the Extras SIG's, under SIGs/.
func centosRewrite() []string {
	var out []string
	for _, r := range centosRepos {
		out = append(out, `s|^metalink=.*[?&]repo=centos-`+r[0]+`-\$stream&.*|baseurl=`+mirrorMark+`/$stream/`+r[1]+`/$basearch/os/|`)
	}
	return append(out,
		`s|^metalink=.*[?&]repo=centos-extras-sig-extras-common-\$stream&.*|baseurl=`+mirrorMark+`/SIGs/$stream/extras/$basearch/extras-common/|`,
		`s|^metalink=|#metalink=|`)
}

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL or a sed expression itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Mirror   string // Host/Repo
	Insecure bool   // plain http

	// R holds a view of every catalogue entry a guide may rewrite to, by
	// its environment (§5.1): rocky, centos-stream, docker-ce-rpm.
	R map[string]repoView

	// Private is the repo a company repository is served by: the guide's
	// own repo when it is none of the catalogue's, "" otherwise, and the
	// snippet then asks for its name (§5.3).
	Private string
}

// repoView is one catalogue entry as a guide names it.
type repoView struct {
	// Name is the repo: the catalogue's name, or the guide's own repo's
	// when it is on the entry's preset.
	Name string
	// Has says whether the configuration lists it: a repo exists only when
	// listed (defaults spec §8), and a guide rewrites nothing to a repo that
	// would answer 404; Note is then the comment a snippet carries instead,
	// naming the line to add under repos:.
	Has  bool
	Note string
	URL  string // Host/Name
	// Sed are the -e arguments of the rewrite for a command run as it is,
	// the mirror spelled out; SedBuild the same for a Dockerfile, the
	// mirror taken from $DNF_MIRROR.
	Sed, SedBuild string
}

// entryRepo is the repo of a catalogue entry: the guide's own repo when it
// is on the entry's preset, the catalogue's name otherwise.
func entryRepo(repo *config.Repo, u upstreamRepo) string {
	if slices.ContainsFunc(repo.Upstreams, func(up *config.Upstream) bool { return up.Preset == u.preset }) {
		return repo.Name
	}
	return u.name
}

// listed reports whether the configuration has the rpm repo name. Without a
// configuration to look in (d.Lookup nil) every repo counts as listed, and
// the guide is the one of a catalogue that has them all.
func listed(d guides.Data, name string) bool {
	if d.Lookup == nil {
		return true
	}
	r := d.Lookup(name)
	return r != nil && r.Format == config.FormatRPM
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("rpm: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{Host: host, Repo: d.Repo.Name, Mirror: host + "/" + d.Repo.Name, Insecure: d.Insecure, R: map[string]repoView{}}
	private := true
	for env, u := range upstreamRepos {
		rv := repoView{Name: entryRepo(d.Repo, u)}
		rv.URL, rv.Has = host+"/"+rv.Name, listed(d, rv.Name)
		if rv.Name == d.Repo.Name {
			private = false
		}
		if !rv.Has {
			rv.Note = fmt.Sprintf("%s stays on %s: add %s: under repos: to mirror it.", u.what, u.host, rv.Name)
		} else if len(u.rewrite) > 0 {
			rv.Sed = sedArgs(u.rewrite, "'", rv.URL)
			rv.SedBuild = sedArgs(u.rewrite, `"`, "${DNF_MIRROR}/"+rv.Name)
		}
		v.R[env] = rv
	}
	if private {
		v.Private = d.Repo.Name
	}
	return v, nil
}

// sedArgs writes the -e arguments of a rewrite: in single quotes for a
// command, the mirror spelled out; in double quotes for a Dockerfile, where
// the shell expands the mirror's variable, so every "\", "$", "`" and '"'
// of the expressions themselves is escaped from it.
func sedArgs(exprs []string, quote, mirror string) string {
	var b strings.Builder
	for i, e := range exprs {
		if i > 0 {
			b.WriteString(" ")
		}
		if quote == `"` {
			e = strings.NewReplacer(`\`, `\\`, `$`, `\$`, "`", "\\`", `"`, `\"`).Replace(e)
		}
		b.WriteString("-e " + quote + strings.ReplaceAll(e, mirrorMark, mirror) + quote)
	}
	return b.String()
}
```

Create `internal/format/rpm/guides/almalinux.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "almalinux"}}
{{- if .Has}}
Point an AlmaLinux system at this instance: every repository of repo.almalinux.org through {{.Name}}. Only the URLs change, so the repositories, their keys and `$releasever` stay what the system had.
{{- else}}
Point an AlmaLinux system at this instance once {{.Name}} is listed under `repos:`: until then its repositories stay on repo.almalinux.org.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.almalinux"}}
# As root, on AlmaLinux 9 or 10: each repository's baseurl, which the
# image ships commented out on repo.almalinux.org, is written on the
# mirror, and its mirrorlist commented out; the debuginfo and source
# repositories keep vault.almalinux.org.
{{- with index .R "almalinux"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
sed -i -E {{.Sed}} /etc/yum.repos.d/almalinux*.repo
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "snippet:dnf.check"}}
{{- template "check:dnf" .}}
{{end}}

{{define "check"}}
{{- with index .R "almalinux"}}
{{- if .Has}}
`dnf repolist -v` names {{.URL}}/ for every enabled repository, and `curl -sI {{.URL}}/$(rpm -E %rhel)/BaseOS/$(uname -m)/os/repodata/repomd.xml` shows an `X-KissMirror-Cache` header. Install a package on two machines: the dashboard at {{$.Host}}/ counts a miss for the first and a hit for the second in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches AlmaLinux's metadata from repo.almalinux.org, and the check prints its mirror lists.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
{{with index .R "almalinux"}}{{if .Has}}The rewrite changes the URLs on repo.almalinux.org only: a system set up with another mirror names that mirror's URL instead, which you replace with {{.URL}}/ by hand.{{end}}{{end}}
The debuginfo and source repositories are on vault.almalinux.org, which the mirror does not proxy: they keep it, and stay disabled unless you enable them.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/amazonlinux.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with .R.amazonlinux}}
{{- if .Has}}
Point an Amazon Linux 2023 system at this instance: the core repositories of cdn.amazonlinux.com through {{.Name}}. Amazon names them with mirror lists, one per release: the guide resolves the image's release through the mirror and writes the path it names as the baseurl.
{{- else}}
Point an Amazon Linux 2023 system at this instance once {{.Name}} is listed under `repos:`: until then its repositories stay on cdn.amazonlinux.com.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.amazonlinux"}}
# As root, on Amazon Linux 2023: the image's release (the version of
# system-release, which dnf takes as $releasever) has a mirror.list for each
# repository, fetched through the mirror with the image's curl, that names
# one guids/<hash>/ path; that path, on the mirror, replaces the mirrorlist.
{{- with .R.amazonlinux}}
{{- if .Note}}
# {{.Note}}
{{- else}}
M={{.URL}}
RV=$(rpm -q --qf '%{VERSION}' system-release)
ARCH=$(uname -m)
# point KIND PATH: the mirrorlist of .../mirrors/$releasever/KIND/mirror.list
# becomes a baseurl on the path the release's mirror.list at PATH names.
point() {
  u=$(curl -fsS "$M/al2023/core/mirrors/$RV/$2/mirror.list" | head -n 1)
  [ -n "$u" ] || return 1
  sed -i -E "s|^mirrorlist=.*/mirrors/\\\$releasever/$1/mirror\\.list\$|baseurl=$M/${u#https://cdn.amazonlinux.com/}|" /etc/yum.repos.d/amazonlinux.repo
}
point '\$basearch' "$ARCH"
point SRPMS SRPMS || true
point 'debuginfo/\$basearch' "debuginfo/$ARCH" || true
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "snippet:dnf.check"}}
{{- template "check:dnf" .}}
{{end}}

{{define "check"}}
{{- with .R.amazonlinux}}
{{- if .Has}}
`dnf repolist -v` names {{.URL}}/al2023/core/guids/<hash>/ for amazonlinux, and the dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row: the packages are under {{.URL}}/al2023/blobstore/, which is where Amazon's index places them.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches Amazon Linux's metadata from cdn.amazonlinux.com, and the check prints its mirror lists.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
The baseurl is the image's release, as the mirrorlist was: Amazon Linux 2023 updates only within it. To move to a newer release, run `dnf upgrade --releasever=<version>` after pointing the repositories anew with that version as RV, or run the snippet again in the newer image.
The mirror.list is fetched with curl, which every Amazon Linux 2023 image has (curl-minimal).
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/centos-stream.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "centos-stream"}}
{{- if .Has}}
Point a CentOS Stream system at this instance: every repository of mirror.stream.centos.org through {{.Name}}. The image ships metalinks only, so each one becomes the baseurl of its repository's directory on the mirror, under `$stream` (9-stream, 10-stream).
{{- else}}
Point a CentOS Stream system at this instance once {{.Name}} is listed under `repos:`: until then its repositories stay on mirrors.centos.org's metalinks.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.centos-stream"}}
# As root, on CentOS Stream 9 or 10: each repository's metalink becomes the
# baseurl of its directory on the mirror (BaseOS, AppStream, CRB, the
# add-ons and the Extras SIG's extras-common); the metalinks left, those of
# the debuginfo and source repositories, are commented out.
{{- with index .R "centos-stream"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
sed -i -E {{.Sed}} /etc/yum.repos.d/centos*.repo
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "snippet:dnf.check"}}
{{- template "check:dnf" .}}
{{end}}

{{define "check"}}
{{- with index .R "centos-stream"}}
{{- if .Has}}
`dnf repolist -v` names {{.URL}}/ for every enabled repository, and `curl -sI {{.URL}}/$(rpm -E %rhel)-stream/BaseOS/$(uname -m)/os/repodata/repomd.xml` shows an `X-KissMirror-Cache` header. The dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches CentOS Stream's metadata through its metalinks, and the check prints them.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
{{with index .R "centos-stream"}}{{if .Has}}The debuginfo and source repositories are left with neither a metalink nor a baseurl: to enable one, give it a baseurl of {{.URL}}/$stream/<Repository>/$basearch/debug/tree/ or {{.URL}}/$stream/<Repository>/source/tree/.{{end}}{{end}}
The rewrite recognises the metalinks the image ships (repo=centos-<repository>-$stream): a repository file of another origin is left as it is, and the check prints it.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/common.tmpl`:

```gotemplate
{{/*
Blocks shared by every environment: the pitfalls of rpm spec §7, one line
each, since a pitfall is one line of the guide; the check; the key fetch.
*/}}

{{define "pitfall:http"}}
{{- if .Insecure}}This instance is addressed over plain http, which dnf takes: gpgcheck verifies every package's signature with keys the image holds, but with the metalink commented out and most images at repo_gpgcheck=0, a network attacker between the client and the mirror can freeze or downgrade repomd.xml itself, holding metadata back or serving an older one; prefer https for the mirror, or repo_gpgcheck=1 where the repository signs repomd.xml, to protect the metadata too.
{{- else}}This instance is addressed over https, which the RHEL family's images reach with the certificates they ship; with a private certificate authority, add its certificate to the image first (update-ca-trust). Plain http reaches it too, where gpgcheck verifies every package's signature with keys the image holds, but with the metalink commented out and most images at repo_gpgcheck=0, that path lets a network attacker freeze or downgrade repomd.xml itself; prefer https.
{{- end}}
{{- end}}

{{define "pitfall:keys"}}
{{- /* The guides whose snippet fetches a signing key through the mirror. */ -}}
The signing key is fetched through the mirror and trusted from then on: over plain http it is only as trustworthy as the network between the client and the mirror, so reach the mirror over https{{if .Insecure}} (this instance is addressed over http){{end}}, or put the key in the image.
{{- end}}

{{define "fetch"}}
# fetch FILE URL: with curl or wget, whichever the image has.
fetch() { if command -v curl >/dev/null; then curl -fsS -o "$1" "$2"; else wget -q -O "$1" "$2"; fi; }
{{- end}}

{{define "check:dnf"}}
dnf makecache
# The URLs of the enabled repositories that do not name the mirror, if any
# (dnf 5 prints them with repo info, dnf 4 with repolist -v).
if command -v dnf5 >/dev/null; then dnf repo info --enabled; else dnf repolist --enabled -v; fi 2>/dev/null |
  grep -E '^ *(Repo-baseurl|Repo-mirrors|Repo-metalink|Base URL|Mirrorlist|Metalink) *:' |
  grep -vF ': {{.Host}}/' || echo "every enabled repository goes through {{.Host}}"
{{- end}}

{{define "pitfalls:common"}}
dnf keeps its metadata for metadata_expire (hours on most images) and the mirror revalidates repomd.xml every ttl (5 minutes): a push upstream reaches a client after both, so run `dnf makecache --refresh` when a new release must be seen at once.
With repo_gpgcheck=1, a dnf that fetches repomd.xml and repomd.xml.asc while the upstream is pushing may get them from two generations and report a bad signature once: the next `dnf makecache` succeeds.
A client whose metadata did not come through the mirror, or whose metadata came before the mirror last started, gets its packages proxied, not cached, until `dnf makecache` runs through the mirror.
{{template "pitfall:http" .}}
A repository file rewritten in a `RUN` step carries the mirror's URL into that image layer unless the same `RUN` puts the original back, as the Dockerfile guide's last line does.
{{end}}
```

Create `internal/format/rpm/guides/docker-ce-rpm.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "docker-ce-rpm"}}
{{- if .Has}}
Install Docker Engine from Docker's RPM repository through {{.Name}}: the repository file names the mirror for its packages and for its signing key, so a system with no internet access installs it too.
{{- else}}
Add Docker's repository through this instance once {{.Name}} is listed under `repos:`: until then it stays on download.docker.com.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:docker-ce-rpm.repo"}}
{{- with index .R "docker-ce-rpm"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
# As root. DISTRO is the directory of Docker's repository for the system:
# centos for Rocky Linux, AlmaLinux, CentOS Stream and Oracle Linux, rhel for
# RHEL and UBI, fedora for Fedora. dnf fills in $releasever and $basearch.
DISTRO="${DISTRO:-centos}"
cat > /etc/yum.repos.d/docker-ce.repo <<EOF
[docker-ce-stable]
name=Docker CE Stable - \$basearch
baseurl={{.URL}}/$DISTRO/\$releasever/\$basearch/stable
enabled=1
gpgcheck=1
gpgkey={{.URL}}/$DISTRO/gpg
EOF
dnf -y makecache
{{- end}}
{{- end}}
{{end}}

{{define "check"}}
{{- with index .R "docker-ce-rpm"}}
{{- if .Has}}
`dnf install -y docker-ce-cli` fetches from {{.URL}}/, and the dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, Docker's repository stays on download.docker.com.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
dnf fetches the key from the mirror the first time it checks one of the repository's packages, and imports it: `dnf install -y` answers its question.
{{template "pitfall:keys" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/dockerfile.tmpl`:

```gotemplate
{{define "purpose"}}
Install an image's packages through this instance while it builds, on Rocky Linux, AlmaLinux, Fedora, UBI or Amazon Linux 2023, and ship an image that does not name the mirror.
{{end}}

{{define "snippet:dockerfile.rocky"}}
# Builds through KissMirror by default; from Rocky Linux's own repositories with:
#   docker build --build-arg DNF_MIRROR= .
FROM rockylinux/rockylinux:9
ARG DNF_MIRROR={{.Host}}
ARG PACKAGES="jq"
# The rewrite points the image's repositories at the mirror, on copies of
# the originals. The last line is optional: it puts the originals back, so
# that the image does not carry the mirror's URL.
{{- with index .R "rocky"}}
{{- if .Note}}
# {{.Note}}
{{- end}}
RUN set -e; \
{{- if .SedBuild}}
    if [ -n "$DNF_MIRROR" ]; then \
      for f in /etc/yum.repos.d/*.repo; do cp "$f" "$f.kissmirror.bak"; done; \
      sed -i -E {{.SedBuild}} /etc/yum.repos.d/rocky*.repo; \
    fi; \
{{- end}}
{{- end}}
    dnf install -y $PACKAGES; \
    dnf clean all; \
    for f in /etc/yum.repos.d/*.kissmirror.bak; do [ ! -e "$f" ] || mv "$f" "${f%.kissmirror.bak}"; done
{{end}}

{{define "snippet:dockerfile.almalinux"}}
# Builds through KissMirror by default; from AlmaLinux's own repositories with:
#   docker build --build-arg DNF_MIRROR= .
FROM almalinux:9
ARG DNF_MIRROR={{.Host}}
ARG PACKAGES="jq"
# The rewrite points the image's repositories at the mirror, on copies of
# the originals. The last line is optional: it puts the originals back, so
# that the image does not carry the mirror's URL.
{{- with index .R "almalinux"}}
{{- if .Note}}
# {{.Note}}
{{- end}}
RUN set -e; \
{{- if .SedBuild}}
    if [ -n "$DNF_MIRROR" ]; then \
      for f in /etc/yum.repos.d/*.repo; do cp "$f" "$f.kissmirror.bak"; done; \
      sed -i -E {{.SedBuild}} /etc/yum.repos.d/almalinux*.repo; \
    fi; \
{{- end}}
{{- end}}
    dnf install -y $PACKAGES; \
    dnf clean all; \
    for f in /etc/yum.repos.d/*.kissmirror.bak; do [ ! -e "$f" ] || mv "$f" "${f%.kissmirror.bak}"; done
{{end}}

{{define "snippet:dockerfile.fedora"}}
# Builds through KissMirror by default; from Fedora's own repositories with:
#   docker build --build-arg DNF_MIRROR= .
FROM fedora:44
ARG DNF_MIRROR={{.Host}}
ARG PACKAGES="jq"
# The rewrite points the image's repositories at the mirror, on copies of
# the originals. The last line is optional: it puts the originals back, so
# that the image does not carry the mirror's URL.
{{- with index .R "fedora"}}
{{- if .Note}}
# {{.Note}}
{{- end}}
RUN set -e; \
{{- if .SedBuild}}
    if [ -n "$DNF_MIRROR" ]; then \
      for f in /etc/yum.repos.d/*.repo; do cp "$f" "$f.kissmirror.bak"; done; \
      for f in /etc/yum.repos.d/fedora*.repo; do \
        case "$f" in *cisco*) continue ;; esac; \
        sed -i -E {{.SedBuild}} "$f"; \
      done; \
    fi; \
{{- end}}
{{- end}}
    dnf install -y $PACKAGES; \
    dnf clean all; \
    for f in /etc/yum.repos.d/*.kissmirror.bak; do [ ! -e "$f" ] || mv "$f" "${f%.kissmirror.bak}"; done
{{end}}

{{define "snippet:dockerfile.ubi"}}
# Builds through KissMirror by default; from Red Hat's own repositories with:
#   docker build --build-arg DNF_MIRROR= .
FROM registry.access.redhat.com/ubi9/ubi:latest
ARG DNF_MIRROR={{.Host}}
ARG PACKAGES="jq"
# The rewrite points the image's repositories at the mirror, on copies of
# the originals. The last line is optional: it puts the originals back, so
# that the image does not carry the mirror's URL.
{{- with index .R "ubi"}}
{{- if .Note}}
# {{.Note}}
{{- end}}
RUN set -e; \
{{- if .SedBuild}}
    if [ -n "$DNF_MIRROR" ]; then \
      for f in /etc/yum.repos.d/*.repo; do cp "$f" "$f.kissmirror.bak"; done; \
      sed -i -E {{.SedBuild}} /etc/yum.repos.d/ubi.repo; \
    fi; \
{{- end}}
{{- end}}
    dnf install -y $PACKAGES; \
    dnf clean all; \
    for f in /etc/yum.repos.d/*.kissmirror.bak; do [ ! -e "$f" ] || mv "$f" "${f%.kissmirror.bak}"; done
{{end}}

{{define "snippet:dockerfile.amazonlinux"}}
# Builds through KissMirror by default; from cdn.amazonlinux.com with:
#   docker build --build-arg DNF_MIRROR= .
FROM amazonlinux:2023
ARG DNF_MIRROR={{.Host}}
ARG PACKAGES="jq"
# The rewrite resolves the image's release through the mirror (mirror.list)
# and points the repository at the path it names, on a copy of the
# original. The last line is optional: it puts the original back, so that
# the image does not carry the mirror's URL.
{{- with .R.amazonlinux}}
{{- if .Note}}
# {{.Note}}
{{- end}}
RUN set -e; \
{{- if .Has}}
    if [ -n "$DNF_MIRROR" ]; then \
      M="$DNF_MIRROR/{{.Name}}"; \
      RV=$(rpm -q --qf '%{VERSION}' system-release); \
      u=$(curl -fsS "$M/al2023/core/mirrors/$RV/$(uname -m)/mirror.list" | head -n 1); \
      [ -n "$u" ]; \
      cp /etc/yum.repos.d/amazonlinux.repo /etc/yum.repos.d/amazonlinux.repo.kissmirror.bak; \
      sed -i -E "s|^mirrorlist=.*/mirrors/\\\$releasever/\\\$basearch/mirror\\.list\$|baseurl=$M/${u#https://cdn.amazonlinux.com/}|" /etc/yum.repos.d/amazonlinux.repo; \
    fi; \
{{- end}}
{{- end}}
    dnf install -y $PACKAGES; \
    dnf clean all; \
    for f in /etc/yum.repos.d/*.kissmirror.bak; do [ ! -e "$f" ] || mv "$f" "${f%.kissmirror.bak}"; done
{{end}}

{{define "check"}}
Build twice with `docker build --no-cache .`: the dashboard at {{.Host}}/ counts misses for the first build and hits for the second. `docker run --rm <image> grep -rF {{.Host}} /etc/yum.repos.d` prints nothing when the last line ran.
{{end}}

{{define "pitfalls"}}
The mirror is a build argument whose default is the mirror: a CI job builds through it with no flag, and `--build-arg DNF_MIRROR=` builds from the distribution's own repositories where the mirror cannot be reached.
The copy, the rewrite, the install and the restore are one `RUN`: split across several, the rewritten repository files stay in a layer of the image even when a later step puts them back.
`dnf clean all` drops the metadata dnf fetched through the mirror, so that the image does not carry that either.
The Rocky Linux image is rockylinux/rockylinux:9: the Docker Official Image rockylinux stopped at 9.3.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/epel.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with .R.epel}}
{{- if .Has}}
Add EPEL to a Rocky Linux, AlmaLinux or CentOS Stream system through this instance: epel-release from the distribution's own repository, and EPEL's repositories on dl.fedoraproject.org through {{.Name}}. Point the distribution's own repositories at the mirror first: epel-release comes from them, and EPEL's packages depend on them.
{{- else}}
Add EPEL through this instance once {{.Name}} is listed under `repos:`: until then EPEL stays on mirrors.fedoraproject.org's metalinks.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.epel"}}
# As root, on Rocky Linux, AlmaLinux or CentOS Stream 9 or 10, whose own
# repositories go through the mirror: epel-release, from the distribution's
# extras (extras-common on CentOS Stream) and checked with its key, writes
# EPEL's repository files; their baseurl, shipped commented out on
# download.example, is written on the mirror, and their metalink commented
# out. EPEL 9's epel-cisco-openh264 is on codecs.fedoraproject.org and is
# left as it is.
{{- with .R.epel}}
{{- if .Note}}
# {{.Note}}
{{- else}}
dnf install -y epel-release
sed -i -E {{.Sed}} /etc/yum.repos.d/epel.repo /etc/yum.repos.d/epel-testing.repo
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "check"}}
{{- with .R.epel}}
{{- if .Has}}
`dnf repolist -v` names {{.URL}}/$(rpm -E %rhel)/Everything/ for epel (EPEL 10 appends the minor release, 10.2), and the dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches EPEL's metadata through its metalinks.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
epel-release comes from the distribution's own repository, signed with the distribution's key, never from a URL: dnf installs a package named by its URL without a signature check. Oracle Linux ships EPEL's packages in a repository of its own (oracle-epel-release-el<N>, on yum.oracle.com), and RHEL no epel-release: this guide covers neither.
Many EPEL packages depend on CRB (CodeReady Builder, PowerTools before EL9): enable it with `dnf config-manager --set-enabled crb` on Rocky Linux, AlmaLinux and CentOS Stream, once their repositories go through the mirror.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/fedora.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with .R.fedora}}
{{- if .Has}}
Point a Fedora system at this instance: releases and updates of dl.fedoraproject.org through {{.Name}}. Only the URLs change, so the repositories, their keys and `$releasever` stay what the system had.
{{- else}}
Point a Fedora system at this instance once {{.Name}} is listed under `repos:`: until then its repositories stay on mirrors.fedoraproject.org's metalinks.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.fedora"}}
# As root, on Fedora: each repository's baseurl, which the image ships
# commented out on download.example, is written on the mirror, and its
# metalink commented out. Rawhide keeps its repository files in
# /usr/share/dnf5/repos.d: they are copied to /etc/yum.repos.d first, where
# a copy overrides them. Cisco's OpenH264 repository is on
# codecs.fedoraproject.org, which no preset mirrors: it is left as it is.
{{- with .R.fedora}}
{{- if .Note}}
# {{.Note}}
{{- else}}
for f in /usr/share/dnf5/repos.d/fedora*.repo; do
  if [ -e "$f" ] && [ ! -e "/etc/yum.repos.d/${f##*/}" ]; then cp "$f" /etc/yum.repos.d/; fi
done
for f in /etc/yum.repos.d/fedora*.repo; do
  case "$f" in *cisco*) continue ;; esac
  sed -i -E {{.Sed}} "$f"
done
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "snippet:dnf.check"}}
{{- template "check:dnf" .}}
{{end}}

{{define "check"}}
{{- with .R.fedora}}
{{- if .Has}}
`dnf repo info --enabled` names {{.URL}}/ for fedora and updates, and `curl -sI {{.URL}}/releases/$(rpm -E %fedora)/Everything/$(uname -m)/os/repodata/repomd.xml` shows an `X-KissMirror-Cache` header. The dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches Fedora's metadata through its metalinks, and the check prints them.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
fedora-cisco-openh264 stays on codecs.fedoraproject.org, which the check prints: it is skip_if_unavailable, so a CI job with no internet access goes on without it, or disable it with `dnf config-manager setopt fedora-cisco-openh264.enabled=0`.
{{with .R.fedora}}{{if .Has}}dl.fedoraproject.org is Fedora's primary server: a cache fetches each file once, which is the load of one client; to fetch from a nearby mirror instead, override the upstream url of {{.Name}} under repos:.{{end}}{{end}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/hashicorp.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "hashicorp"}}
{{- if .Has}}
Install HashiCorp's tools (Terraform, Vault, Consul, Nomad, Packer) from rpm.releases.hashicorp.com through {{.Name}}: the repository file names the mirror for its packages and for its signing key.
{{- else}}
Add HashiCorp's repository through this instance once {{.Name}} is listed under `repos:`: until then it stays on rpm.releases.hashicorp.com.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:hashicorp.repo"}}
{{- with index .R "hashicorp"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
# As root. DISTRO is the directory of HashiCorp's repository for the
# system: RHEL for the RHEL family, fedora for Fedora.
DISTRO="${DISTRO:-RHEL}"
cat > /etc/yum.repos.d/hashicorp.repo <<EOF
[hashicorp]
name=Hashicorp Stable - \$basearch
baseurl={{.URL}}/$DISTRO/\$releasever/\$basearch/stable
enabled=1
gpgcheck=1
gpgkey={{.URL}}/gpg
EOF
dnf -y makecache
{{- end}}
{{- end}}
{{end}}

{{define "check"}}
{{- with index .R "hashicorp"}}
{{- if .Has}}
`dnf install -y terraform` fetches from {{.URL}}/, and the dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, HashiCorp's repository stays on rpm.releases.hashicorp.com.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
HashiCorp's repository keeps every release of every tool: its primary index is read once per push, and the first package miss after a push waits for that read.
{{template "pitfall:keys" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/microsoft-rpm.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "microsoft-rpm"}}
{{- if .Has}}
Install Microsoft's packages (PowerShell, .NET, azure-cli, SQL Server tools) from packages.microsoft.com through {{.Name}}: the repository file names the mirror for its packages and for its signing key.
{{- else}}
Add Microsoft's repository through this instance once {{.Name}} is listed under `repos:`: until then it stays on packages.microsoft.com.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:microsoft-rpm.repo"}}
{{- with index .R "microsoft-rpm"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
# As root. REPO_PATH is the repository below packages.microsoft.com:
# rhel/<major>/prod for the RHEL family (the default, from the system's
# major version), fedora/<version>/prod on Fedora.
REPO_PATH="${REPO_PATH:-rhel/$(rpm -E %rhel)/prod}"
cat > /etc/yum.repos.d/microsoft-prod.repo <<EOF
[packages-microsoft-com-prod]
name=packages-microsoft-com-prod
baseurl={{.URL}}/$REPO_PATH/
enabled=1
gpgcheck=1
gpgkey={{.URL}}/keys/microsoft.asc
EOF
dnf -y makecache
{{- end}}
{{- end}}
{{end}}

{{define "check"}}
{{- with index .R "microsoft-rpm"}}
{{- if .Has}}
`dnf install -y powershell` fetches from {{.URL}}/, and the dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, Microsoft's repository stays on packages.microsoft.com.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
Microsoft publishes one repository for every architecture, and several per distribution (prod, and product repositories such as mssql-server-2022): each is another REPO_PATH, in a [section] of its own.
{{template "pitfall:keys" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/nodesource-rpm.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "nodesource-rpm"}}
{{- if .Has}}
Install Node.js from NodeSource's RPM repository through {{.Name}}: the repository file names the mirror for its packages and for its signing key.
{{- else}}
Add NodeSource's repository through this instance once {{.Name}} is listed under `repos:`: until then it stays on rpm.nodesource.com.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:nodesource-rpm.repo"}}
{{- with index .R "nodesource-rpm"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
# As root. NODE_MAJOR is the Node.js major version; NodeSource builds one
# repository per major version for every RPM distribution (nodistro).
NODE_MAJOR="${NODE_MAJOR:-22}"
cat > /etc/yum.repos.d/nodesource-nodejs.repo <<EOF
[nodesource-nodejs]
name=Node.js Packages for \$basearch
baseurl={{.URL}}/pub_$NODE_MAJOR.x/nodistro/nodejs/\$basearch
priority=9
enabled=1
gpgcheck=1
gpgkey={{.URL}}/gpgkey/ns-operations-public.key
module_hotfixes=1
EOF
dnf -y makecache
{{- end}}
{{- end}}
{{end}}

{{define "check"}}
{{- with index .R "nodesource-rpm"}}
{{- if .Has}}
`dnf install -y nodejs` fetches from {{.URL}}/, and the dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, NodeSource's repository stays on rpm.nodesource.com.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
priority=9 and module_hotfixes=1 are NodeSource's own: they make its nodejs win over the distribution's nodejs module.
{{template "pitfall:keys" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/oracle.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with .R.oracle}}
{{- if .Has}}
Point an Oracle Linux system at this instance: every repository of yum.oracle.com through {{.Name}}. Only the host and the prefix of each baseurl change.
{{- else}}
Point an Oracle Linux system at this instance once {{.Name}} is listed under `repos:`: until then its repositories stay on yum.oracle.com.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.oracle"}}
# As root, on Oracle Linux: every baseurl on yum$ociregion.$ocidomain (which
# is yum.oracle.com outside Oracle's cloud) is rewritten to the mirror.
{{- with .R.oracle}}
{{- if .Note}}
# {{.Note}}
{{- else}}
sed -i -E {{.Sed}} /etc/yum.repos.d/*.repo
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "snippet:dnf.check"}}
{{- template "check:dnf" .}}
{{end}}

{{define "check"}}
{{- with .R.oracle}}
{{- if .Has}}
`dnf repolist -v` names {{.URL}}/ for every enabled repository, and `curl -sI {{.URL}}/OL$(rpm -E %rhel)/baseos/latest/$(uname -m)/repodata/repomd.xml` shows an `X-KissMirror-Cache` header. The dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches Oracle Linux's metadata from yum.oracle.com, and the check prints its URLs.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
Oracle's baseos/latest primary index is the largest of the presets, about 1 GB of text: the first package miss after each push waits a few seconds while the mirror reads it.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/postgresql-rpm.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "postgresql-rpm"}}
{{- if .Has}}
Install PostgreSQL from the PostgreSQL Global Development Group's repository (PGDG) through {{.Name}}: one major version's repository and PGDG's common one, their signing key and their signed repomd.xml, all through the mirror.
{{- else}}
Add the PGDG repository through this instance once {{.Name}} is listed under `repos:`: until then it stays on download.postgresql.org.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:postgresql-rpm.repo"}}
{{- with index .R "postgresql-rpm"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
# As root. PG_MAJOR is the PostgreSQL major version. PGDG signs its
# aarch64 repositories with a key of their own, picked by the machine's
# architecture. repo_gpgcheck=1: dnf checks repomd.xml's signature too,
# and asks before it imports the key for that, which -y answers.
PG_MAJOR="${PG_MAJOR:-17}"
KEY=PGDG-RPM-GPG-KEY-RHEL
if [ "$(uname -m)" = aarch64 ]; then KEY=PGDG-RPM-GPG-KEY-AARCH64-RHEL; fi
cat > /etc/yum.repos.d/pgdg.repo <<EOF
[pgdg$PG_MAJOR]
name=PostgreSQL $PG_MAJOR for RHEL \$releasever - \$basearch
baseurl={{.URL}}/$PG_MAJOR/redhat/rhel-\$releasever-\$basearch
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey={{.URL}}/keys/$KEY

[pgdg-common]
name=PostgreSQL common RPMs for RHEL \$releasever - \$basearch
baseurl={{.URL}}/common/redhat/rhel-\$releasever-\$basearch
enabled=1
gpgcheck=1
repo_gpgcheck=1
gpgkey={{.URL}}/keys/$KEY
EOF
dnf -y makecache
{{- end}}
{{- end}}
{{end}}

{{define "check"}}
{{- with index .R "postgresql-rpm"}}
{{- if .Has}}
`dnf install -y postgresql17` fetches from {{.URL}}/, and the dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, the PGDG repository stays on download.postgresql.org.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
On EL8, disable the distribution's postgresql module first (`dnf -qy module disable postgresql`), as PGDG's own instructions say; EL9 and EL10 need nothing.
{{template "pitfall:keys" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/private.tmpl`:

```gotemplate
{{define "purpose"}}
Use a company RPM repository through {{if .Private}}{{.Private}}{{else}}a repo of its own on this instance{{end}}: a signed repomd.xml cannot be merged with another, so the repository is its own repo and its own section in `/etc/yum.repos.d`, beside the distribution's.
{{end}}

{{define "snippet:repos.private"}}
# As root. The repository is a repo of its own under repos:, and gets a
# section of its own. REPO_PATH is where its repodata/ is below the repo
# (el9/$basearch for el9/<arch>/repodata/repomd.xml: dnf fills in $basearch
# and $releasever, so quote it with single quotes), empty when repodata/ is
# at the repo's root; KEY is the path of its signing key below the repo.
# (No apostrophe inside the messages below: some shells misread one there.)
{{- if .Private}}
REPO="${REPO:-{{.Private}}}"
{{- else}}
REPO="${REPO:?set REPO to the name, under repos:, of the repo of the company repository}"
{{- end}}
REPO_PATH="${REPO_PATH-}"
KEY="${KEY:?set KEY to the path of the signing key below the repo, such as RPM-GPG-KEY-acme}"
{{- template "fetch"}}
fetch "/etc/pki/rpm-gpg/RPM-GPG-KEY-$REPO" "{{.Host}}/$REPO/$KEY"
cat > "/etc/yum.repos.d/$REPO.repo" <<EOF
[$REPO]
name=$REPO through KissMirror
baseurl={{.Host}}/$REPO${REPO_PATH:+/$REPO_PATH}/
enabled=1
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-$REPO
EOF
dnf -y makecache
{{end}}

{{define "check"}}
`dnf repolist -v` names {{.Host}}/{{if .Private}}{{.Private}}{{else}}<repo>{{end}}/ for the repository, and the dashboard at {{.Host}}/ counts the downloads in the {{if .Private}}{{.Private}}{{else}}repo's{{end}} row.
{{end}}

{{define "pitfalls"}}
A repository kept beside the distribution's in one repo is a pin on its path (`names: [9/acme/*]` on the company upstream): each repomd.xml is still its own, and its packages follow the upstream whose primary index listed them.
The key is fetched with curl or wget, whichever the image has, into /etc/pki/rpm-gpg; dnf imports it the first time it checks a package. In a Dockerfile, `ADD {{.Host}}/{{if .Private}}{{.Private}}{{else}}<repo>{{end}}/<key> /etc/pki/rpm-gpg/` fetches it instead.
With repo_gpgcheck=1 in the section, dnf checks the signature of repomd.xml too: the repository must publish repomd.xml.asc, which the mirror serves beside it.
{{template "pitfall:keys" .}}
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/rocky.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with index .R "rocky"}}
{{- if .Has}}
Point a Rocky Linux system at this instance: every repository of dl.rockylinux.org through {{.Name}}. Only the URLs change, so the repositories, their keys and `$releasever` stay what the system had.
{{- else}}
Point a Rocky Linux system at this instance once {{.Name}} is listed under `repos:`: until then its repositories stay on dl.rockylinux.org.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.rocky"}}
# As root, on Rocky Linux 9 or 10: each repository's baseurl, which the
# image ships commented out on dl.rockylinux.org, is written on the mirror,
# and its mirrorlist commented out.
{{- with index .R "rocky"}}
{{- if .Note}}
# {{.Note}}
{{- else}}
sed -i -E {{.Sed}} /etc/yum.repos.d/rocky*.repo
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "snippet:dnf.check"}}
{{- template "check:dnf" .}}
{{end}}

{{define "check"}}
{{- with index .R "rocky"}}
{{- if .Has}}
`dnf repolist -v` names {{.URL}}/ for every enabled repository, and `curl -sI {{.URL}}/$(rpm -E %rhel)/BaseOS/$(uname -m)/os/repodata/repomd.xml` shows an `X-KissMirror-Cache` header. Install a package on two machines: the dashboard at {{$.Host}}/ counts a miss for the first and a hit for the second in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches Rocky Linux's metadata from dl.rockylinux.org, and the check prints its mirror lists.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
{{with index .R "rocky"}}{{if .Has}}The rewrite changes the URLs on dl.rockylinux.org only: a system set up with another mirror names that mirror's URL instead, which you replace with {{.URL}}/ by hand.{{end}}{{end}}
The rewrite leaves the major version to `$releasever`, so dnf follows the latest minor release, as the mirrorlist did; for a pinned minor release (vault), point a repository of its own at dl.rockylinux.org/vault.
{{template "pitfalls:common" .}}
{{end}}
```

Create `internal/format/rpm/guides/ubi.tmpl`:

```gotemplate
{{define "purpose"}}
{{- with .R.ubi}}
{{- if .Has}}
Point a Red Hat Universal Base Image at this instance: the UBI repositories of cdn-ubi.redhat.com through {{.Name}}. Only the host and the prefix of each baseurl change.
{{- else}}
Point a Red Hat Universal Base Image at this instance once {{.Name}} is listed under `repos:`: until then its repositories stay on cdn-ubi.redhat.com.
{{- end}}
{{- end}}
{{end}}

{{define "snippet:repos.ubi"}}
# As root, on ubi9/ubi or ubi10/ubi: every baseurl of ubi.repo, disabled
# repositories included, is rewritten to the mirror.
{{- with .R.ubi}}
{{- if .Note}}
# {{.Note}}
{{- else}}
sed -i -E {{.Sed}} /etc/yum.repos.d/ubi.repo
{{- end}}
{{- end}}
dnf makecache
{{end}}

{{define "snippet:dnf.check"}}
{{- template "check:dnf" .}}
{{end}}

{{define "check"}}
{{- with .R.ubi}}
{{- if .Has}}
`dnf repolist -v` names {{.URL}}/ for every enabled repository, and `curl -sI {{.URL}}/ubi$(rpm -E %rhel)/$(rpm -E %rhel)/$(uname -m)/baseos/os/repodata/repomd.xml` shows an `X-KissMirror-Cache` header. The dashboard at {{$.Host}}/ counts the downloads in the {{.Name}} row.
{{- else}}
Until {{.Name}} is listed under `repos:`, dnf fetches the UBI metadata from cdn-ubi.redhat.com, and the check prints its URLs.
{{- end}}
{{- end}}
{{end}}

{{define "pitfalls"}}
The UBI repositories are the freely redistributable part of RHEL only: a RHEL host's subscription repositories (cdn.redhat.com, with client certificates) are not a preset, and stay on Red Hat's CDN.
ubi-minimal has microdnf, which reads the same ubi.repo: the snippet works there too, with microdnf in place of dnf.
{{template "pitfalls:common" .}}
{{end}}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/rpm/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/format/rpm/guides internal/format/rpm/guides.go internal/format/rpm/guides_test.go internal/format/rpm/testdata/repos
git commit -m "feat(rpm): guides for the RHEL family, EPEL, Dockerfiles, five third-party repositories and a private one (rpm spec §7, §12)"
```

---

### Task 3: Format rpm: the readers, the registry and lookup, the handler; registration

The format itself (rpm spec §4, §6, §12). `decompress.go` opens gzip, xz (the vendored `internal/xz`) and zstd (`github.com/klauspost/compress/zstd`, a 64 MiB window, one goroutine) under a text bound; `repomd.go` reads a `repomd.xml` of at most 1 MiB; `primary.go` streams a primary index through a small lexer that bounds tokens and depth, refuses directives and skips the bulk of `<format>`, keeping per package its resolved path and checksum (1 KiB fields). The handler sorts paths into classes, serves `repomd.xml` with `ServeRevalidated` (marking the root before, noting the generation after), serves index files by the checksum the served `repomd.xml` gives (waiting with `Settle` for a `repomd.xml` still being revalidated), fills a zchunk index whole in the background when dnf reads it by Range, and serves packages from the store, or through the lookup (roots longest first, Amazon's out-of-root scan, generations newest first, older ones only through held tables, at most two parses at once) and `ServeFile`, or through `ServePassthrough` with one event per repo. The format is registered in the binary.

**Files:**
- Replace: `go.mod`
- Replace: `go.sum`
- Create: `internal/format/rpm/decompress.go`
- Create: `internal/format/rpm/repomd.go`
- Create: `internal/format/rpm/primary.go`
- Create: `internal/format/rpm/rpm.go`
- Create: `internal/format/rpm/handler.go`
- Create: `internal/format/rpm/lookup.go`
- Create: `internal/format/rpm/package.go`
- Create: `internal/format/rpm/events.go`
- Replace: `cmd/kissmirror/formats.go`
- Test: `internal/format/rpm/build_test.go`
- Test: `internal/format/rpm/harness_test.go`
- Test: `internal/format/rpm/repomd_test.go`
- Test: `internal/format/rpm/primary_test.go`
- Test: `internal/format/rpm/fuzz_test.go`
- Test: `internal/format/rpm/handler_test.go`
- Test: `internal/format/rpm/anchor_test.go`
- Test: `internal/format/rpm/lookup_test.go`
- Test: `internal/format/rpm/package_test.go`
- Test: `internal/format/rpm/sendfile_test.go`
- Test: `cmd/kissmirror/rpm_cmd_test.go`
- Test: `cmd/kissmirror/serve_rpm_test.go`
- Test: `internal/format/rpm/testdata/repomd/` (real upstream files, unpacked from a block)

**Interfaces:**
- Consumes: Task 1 (`FormatRPM`, `Deps.Config`, `RPM.IndexCache`, `DefaultRPMIndexCache`), Task 2 (`Templates`); the engine's `ServeRevalidated`, `ServeFile`, `ServePassthrough`, `OpenFile`, `Held`, `Settle`, `Candidates`, `Record`, `Fail`; `internal/xz`; `metrics.Events`.
- Produces: `type Format`; `func New(d format.Deps) *Format`; `Name() string` = `"rpm"`; `Handler(repo *config.Repo) http.Handler`; `PackageName(key string) string`; `Guides() []guides.Template`; `newFormats` returns an `"rpm"` entry; fuzz targets `FuzzRPMRepomd`, `FuzzRPMPrimary`.

- [ ] **Step 1: Write the failing tests**

Create `internal/format/rpm/build_test.go`:

```go
package rpm

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"hash/crc64"
	"html"
	"path"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// ---- RPM repositories, built in Go ----
//
// The format never reads a package file (rpm spec §2): a test package is a
// few bytes that stand for one, and what is under test is the metadata:
// primary.xml as createrepo_c writes it, compressed with gzip, xz or zstd,
// and a repomd.xml naming it by sha256 under a content-addressed name, as
// every preset publishes them (checked on 2026-09-26). Amazon Linux's
// layout, whose packages climb out of their root to a blobstore, is built
// by the same helpers.

// rpmPkg describes a test package.
type rpmPkg struct {
	name, version, release, arch string
	body                         string // the file's bytes
}

func (p rpmPkg) file() string {
	return p.name + "-" + p.version + "-" + p.release + "." + p.arch + ".rpm"
}

func (p rpmPkg) sha256() string { return hexSum(p.body) }

func hexSum(b string) string {
	s := sha256.Sum256([]byte(b))
	return hex.EncodeToString(s[:])
}

// primaryOpts shape a test primary index.
type primaryOpts struct {
	// href maps a package to its location; the default is
	// Packages/<first letter>/<file>, as the RHEL family lays it out.
	href func(rpmPkg) string
	// extra is XML appended inside <metadata>, raw.
	extra string
}

func defaultHref(p rpmPkg) string { return "Packages/" + p.name[:1] + "/" + p.file() }

// primaryXML writes a primary.xml listing the packages, with the elements
// and namespaces createrepo_c writes, a description and requirements the
// reader must read past.
func primaryXML(o primaryOpts, pkgs ...rpmPkg) string {
	href := o.href
	if href == nil {
		href = defaultHref
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<metadata xmlns=\"http://linux.duke.edu/metadata/common\" xmlns:rpm=\"http://linux.duke.edu/metadata/rpm\" packages=\"%d\">\n", len(pkgs))
	for _, p := range pkgs {
		fmt.Fprintf(&b, `<package type="rpm">
  <name>%s</name>
  <arch>%s</arch>
  <version epoch="0" ver="%s" rel="%s"/>
  <checksum type="sha256" pkgid="YES">%s</checksum>
  <summary>the %s test package</summary>
  <description>A package &amp; its &lt;description&gt;, on
two lines.</description>
  <packager>KissMirror</packager>
  <url>https://example.org</url>
  <time file="1758844800" build="1758844800"/>
  <size package="%d" installed="%d" archive="%d"/>
  <location href="%s"/>
  <format>
    <rpm:license>MIT</rpm:license>
    <rpm:sourcerpm>%s-%s-%s.src.rpm</rpm:sourcerpm>
    <rpm:header-range start="4504" end="6541"/>
    <rpm:provides>
      <rpm:entry name="%s" flags="EQ" epoch="0" ver="%s" rel="%s"/>
    </rpm:provides>
    <rpm:requires>
      <rpm:entry name="libc.so.6()(64bit)"/>
    </rpm:requires>
    <file>/usr/bin/%s</file>
  </format>
</package>
`, p.name, p.arch, p.version, p.release, p.sha256(), p.name, len(p.body), len(p.body), len(p.body),
			html.EscapeString(href(p)), p.name, p.version, p.release, p.name, p.version, p.release, p.name)
	}
	b.WriteString(o.extra)
	b.WriteString("</metadata>\n")
	return b.String()
}

// compress compresses a text as createrepo_c's --general-compress-type
// does: "gz", "xz", "zst", or "" for none.
func compress(t testing.TB, text, how string) string {
	t.Helper()
	var b bytes.Buffer
	switch how {
	case "gz":
		w := gzip.NewWriter(&b)
		w.Write([]byte(text))
		w.Close()
	case "xz":
		return string(xzFile(xzCheckCRC64, storedBlock(text, 22)))
	case "zst":
		w, err := zstd.NewWriter(&b, zstd.WithEncoderConcurrency(1))
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(text))
		w.Close()
	case "":
		return text
	default:
		t.Fatalf("compression %q", how)
	}
	return b.String()
}

// ext is the file name extension of a compression.
func ext(how string) string {
	if how == "" {
		return ""
	}
	return "." + how
}

// dataFile is one <data> entry of a test repomd.xml: its type, its location
// and its bytes (whose sha256 it is given); a checksum type other than
// sha256 and a raw checksum value may be forced.
type dataFile struct {
	typ, href, body string
	sumType, sum    string
	base            string // an xml:base on its location
}

// repomdXML writes a repomd.xml naming the files, as createrepo_c does.
func repomdXML(revision string, files ...dataFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<repomd xmlns=\"http://linux.duke.edu/metadata/repo\" xmlns:rpm=\"http://linux.duke.edu/metadata/rpm\">\n  <revision>%s</revision>\n", revision)
	for _, f := range files {
		st, s := f.sumType, f.sum
		if st == "" {
			st = "sha256"
		}
		if s == "" {
			s = hexSum(f.body)
		}
		base := ""
		if f.base != "" {
			base = ` xml:base="` + f.base + `"`
		}
		fmt.Fprintf(&b, "  <data type=%q>\n    <checksum type=%q>%s</checksum>\n    <open-checksum type=\"sha256\">%s</open-checksum>\n    <location%s href=%q/>\n    <timestamp>1758844800</timestamp>\n    <size>%d</size>\n  </data>\n",
			f.typ, st, s, hexSum(f.body+"open"), base, f.href, len(f.body))
	}
	b.WriteString("</repomd>\n")
	return b.String()
}

// repoTree is one repository as an upstream publishes it under a root.
type repoTree struct {
	root string // "9/BaseOS/x86_64/os/", "" at the repo's root
	pkgs []rpmPkg
	// comp is the compression of the index files: "gz" by default.
	comp string
	// href places the packages; nil is Packages/<letter>/<file>.
	href func(rpmPkg) string
	// plainNames names the index files without their checksum, as Amazon
	// Linux does (repodata/primary.xml.gz).
	plainNames bool
	// unlisted are published without an entry in the index.
	unlisted []rpmPkg
	// sumType is the checksum type repomd.xml gives the index files:
	// sha256 by default.
	sumType string
}

// built is what publish put on the upstream: the repomd.xml and the paths
// of its index files, below the repo.
type built struct {
	repomd           string
	primary, others  string // paths of the primary index and of the other index
	primaryBody      string
	primarySum       string
	primaryHrefBelow string // the primary's href relative to the root
}

// indexName is where an index file lives below the root.
func (d repoTree) indexName(typ, body string) string {
	name := typ + ".xml" + ext(d.comp)
	if d.plainNames {
		return "repodata/" + name
	}
	return "repodata/" + hexSum(body) + "-" + name
}

// publish puts a repository on an upstream: every package file, its index
// files and its repomd.xml. A file already there is kept, as an upstream
// keeps the files of the generation before.
func (u *fakeUpstream) publish(t testing.TB, d repoTree) built {
	t.Helper()
	if d.comp == "" {
		d.comp = "gz"
	}
	href := d.href
	if href == nil {
		href = defaultHref
	}
	for _, p := range append(append([]rpmPkg(nil), d.pkgs...), d.unlisted...) {
		u.put(path.Join(d.root, href(p)), p.body)
	}
	primary := compress(t, primaryXML(primaryOpts{href: href}, d.pkgs...), d.comp)
	other := compress(t, "<otherdata packages=\"0\"/>\n", d.comp)
	pn, on := d.indexName("primary", primary), d.indexName("other", other)
	u.put(d.root+pn, primary)
	u.put(d.root+on, other)
	entry := func(typ, href, body string) dataFile {
		f := dataFile{typ: typ, href: href, body: body, sumType: d.sumType}
		if d.sumType != "" {
			h := newHash(d.sumType)
			h.Write([]byte(body))
			f.sum = hex.EncodeToString(h.Sum(nil))
		}
		return f
	}
	repomd := repomdXML(fmt.Sprint(len(d.pkgs)), entry("primary", pn, primary), entry("other", on, other))
	u.put(d.root+repomdRel, repomd)
	return built{repomd: repomd, primary: d.root + pn, others: d.root + on, primaryBody: primary, primarySum: hexSum(primary), primaryHrefBelow: pn}
}

// ---- xz files, built by hand as apt's tests build them ----
//
// An LZMA2 stream of uncompressed chunks is valid xz, so that no xz writer
// is a dependency of the module (internal/format/apt/archive_test.go).

type xzBlock struct {
	dictCode byte
	data     []byte
	text     string
}

// storedBlock holds a text as uncompressed LZMA2 chunks of at most 64 KiB,
// the first of which resets the dictionary.
func storedBlock(text string, dictCode byte) xzBlock {
	var data []byte
	control := byte(1)
	for rest := text; len(rest) > 0; control = 2 {
		n := min(len(rest), 1<<16)
		data = append(data, control, byte((n-1)>>8), byte(n-1))
		data = append(data, rest[:n]...)
		rest = rest[n:]
	}
	return xzBlock{dictCode: dictCode, data: append(data, 0), text: text}
}

const (
	xzCheckNone  = 0
	xzCheckCRC64 = 4
)

// xzFile builds one xz stream of the blocks given. Only the CRC64 and no
// check are written.
func xzFile(check byte, blocks ...xzBlock) []byte {
	le32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
	pad := func(b []byte) []byte {
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
		return b
	}
	flags := []byte{0, check}
	out := append([]byte("\xfd7zXZ\x00"), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(flags))...)
	index := []byte{0}
	index = binary.AppendUvarint(index, uint64(len(blocks)))
	for _, b := range blocks {
		header := []byte{0, 0, 0x21, 1, b.dictCode}
		for (len(header)+4)%4 != 0 {
			header = append(header, 0)
		}
		header[0] = byte((len(header)+4)/4 - 1)
		header = append(header, le32(crc32.ChecksumIEEE(header))...)
		var sum []byte
		if check == xzCheckCRC64 {
			sum = binary.LittleEndian.AppendUint64(nil, crc64ECMA(b.text))
		}
		index = binary.AppendUvarint(index, uint64(len(header)+len(b.data)+len(sum)))
		index = binary.AppendUvarint(index, uint64(len(b.text)))
		out = append(out, header...)
		out = append(out, pad(append([]byte(nil), b.data...))...)
		out = append(out, sum...)
	}
	index = pad(index)
	index = append(index, le32(crc32.ChecksumIEEE(index))...)
	out = append(out, index...)
	back := append(le32(uint32(len(index)/4-1)), flags...)
	out = append(out, le32(crc32.ChecksumIEEE(back))...)
	out = append(out, back...)
	return append(out, "YZ"...)
}

var crc64Table = crc64.MakeTable(crc64.ECMA)

func crc64ECMA(s string) uint64 { return crc64.Checksum([]byte(s), crc64Table) }
```

Create `internal/format/rpm/harness_test.go`:

```go
package rpm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/metrics"
	"github.com/jonhicks/kissmirror/internal/store"
)

var ctx = context.Background()

func sum(body string) string {
	s := sha256.Sum256([]byte(body))
	return hex.EncodeToString(s[:])
}

// ---- The fake upstream ----

// fakeUpstream serves a repository under /<base>/ and counts the requests
// of each path, the way the presets' hosts do: an ETag and conditional
// requests.
type fakeUpstream struct {
	*httptest.Server
	mu    sync.Mutex
	files map[string]string // path below the base → body
	hits  map[string]int    // full request path → count
	down  bool              // every request fails with 500
	// stalls holds a GET of a path after the first half of its body, until
	// the channel is closed.
	stalls map[string]chan struct{}
	// holds keeps any request for a path but a range, before it is
	// answered, until the channel is closed.
	holds map[string]chan struct{}
	base  string // "/up/"
}

func newUpstream(t *testing.T, base string) *fakeUpstream {
	u := &fakeUpstream{files: map[string]string{}, hits: map[string]int{}, base: base}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		body, ok := u.files[strings.TrimPrefix(r.URL.Path, u.base)]
		down := u.down
		stall := u.stalls[strings.TrimPrefix(r.URL.Path, u.base)]
		hold := u.holds[strings.TrimPrefix(r.URL.Path, u.base)]
		u.mu.Unlock()
		if hold != nil && r.Header.Get("Range") == "" {
			<-hold
			u.mu.Lock()
			body, ok = u.files[strings.TrimPrefix(r.URL.Path, u.base)]
			u.mu.Unlock()
		}
		switch {
		case down:
			http.Error(w, "down", http.StatusInternalServerError)
			return
		case !ok:
			http.NotFound(w, r)
			return
		}
		etag := `"` + sum(body)[:16] + `"`
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header()["Content-Type"] = nil
		if stall != nil && r.Method == http.MethodGet {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			io.WriteString(w, body[:len(body)/2])
			w.(http.Flusher).Flush()
			<-stall
			io.WriteString(w, body[len(body)/2:])
			return
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(body))
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) put(p, body string) {
	u.mu.Lock()
	u.files[p] = body
	u.mu.Unlock()
}

// stall makes the GETs of a path stop after the first half of the body
// until the returned func is called.
func (u *fakeUpstream) stall(p string) (release func()) {
	ch := make(chan struct{})
	u.mu.Lock()
	if u.stalls == nil {
		u.stalls = map[string]chan struct{}{}
	}
	u.stalls[p] = ch
	u.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// hold keeps the requests of a path, before they are answered, until the
// returned func is called: they are then answered with what the upstream
// holds at that moment. A range is answered at once: what a zchunk fill's
// test holds is the fill, not the client's range.
func (u *fakeUpstream) hold(p string) (release func()) {
	ch := make(chan struct{})
	u.mu.Lock()
	if u.holds == nil {
		u.holds = map[string]chan struct{}{}
	}
	u.holds[p] = ch
	u.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

func (u *fakeUpstream) remove(p string) {
	u.mu.Lock()
	delete(u.files, p)
	u.mu.Unlock()
}

func (u *fakeUpstream) setDown(down bool) {
	u.mu.Lock()
	u.down = down
	u.mu.Unlock()
}

// hitsOf counts the requests for a path below the base.
func (u *fakeUpstream) hitsOf(p string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[u.base+p]
}

// ---- The rig ----

// clock is a time source the tests move by hand.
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
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// hookStore is the rig's store as the engine sees it, with a hook run after
// an Open that found nothing, for a context that carries hookKey: a test
// runs something between a lookup's look at the store and what follows it.
// The objects of the keys in failing fail to read past their first bytes,
// as a disk that returns EIO.
type hookStore struct {
	store.Store
	mu      sync.Mutex
	onMiss  func(store.ID)
	failing map[string]bool
	// slow holds the first read of the objects of its keys until it is
	// closed, counting the readers held at once: what a parse's
	// concurrency is observed by.
	slow            map[string]bool
	slowGate        chan struct{}
	reading, peakRd atomic.Int64
	// counted are the keys whose objects are counted: live is how many are
	// open, closed how many were closed.
	counted      map[string]bool
	live, closed atomic.Int64
}

// countedObject counts its Close in its store.
type countedObject struct {
	store.Object
	s    *hookStore
	once sync.Once
}

func (o *countedObject) Close() error {
	o.once.Do(func() {
		o.s.live.Add(-1)
		o.s.closed.Add(1)
	})
	return o.Object.Close()
}

// count makes the objects of the keys counted as they are opened and
// closed.
func (s *hookStore) count(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counted = map[string]bool{}
	for _, k := range keys {
		s.counted[k] = true
	}
}

// slowObject holds its first read until the store's gate is closed.
type slowObject struct {
	store.Object
	s    *hookStore
	once bool
}

func (o *slowObject) Read(p []byte) (int, error) {
	if !o.once {
		o.once = true
		n := o.s.reading.Add(1)
		for peak := o.s.peakRd.Load(); n > peak && !o.s.peakRd.CompareAndSwap(peak, n); peak = o.s.peakRd.Load() {
		}
		<-o.s.slowGate
		o.s.reading.Add(-1)
	}
	return o.Object.Read(p)
}

// slowReads makes the first read of the objects of the keys wait for
// release.
func (s *hookStore) slowReads(keys ...string) (release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slow, s.slowGate = map[string]bool{}, make(chan struct{})
	for _, k := range keys {
		s.slow[k] = true
	}
	var once sync.Once
	gate := s.slowGate
	return func() { once.Do(func() { close(gate) }) }
}

// errEIO is the read failure of a failing object.
var errEIO = errors.New("input/output error")

// failingObject reads its first n bytes, then fails.
type failingObject struct {
	store.Object
	n int
}

func (o *failingObject) Read(p []byte) (int, error) {
	if o.n <= 0 {
		return 0, errEIO
	}
	if len(p) > o.n {
		p = p[:o.n]
	}
	n, err := o.Object.Read(p)
	o.n -= n
	return n, err
}

// fail makes the objects of a key fail to read past their first bytes, or
// read whole again.
func (s *hookStore) fail(key string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failing == nil {
		s.failing = map[string]bool{}
	}
	s.failing[key] = fail
}

type hookKey struct{}

func (s *hookStore) Open(ctx context.Context, id store.ID) (store.Object, *store.Meta, error) {
	obj, m, err := s.Store.Open(ctx, id)
	s.mu.Lock()
	failing, slow, counted := s.failing[id.Key], s.slow[id.Key], s.counted[id.Key]
	s.mu.Unlock()
	if err == nil && failing {
		obj = &failingObject{Object: obj, n: 64}
	}
	if err == nil && slow {
		obj = &slowObject{Object: obj, s: s}
	}
	if err == nil && counted {
		s.live.Add(1)
		obj = &countedObject{Object: obj, s: s}
	}
	if errors.Is(err, store.ErrNotFound) && ctx.Value(hookKey{}) != nil {
		s.mu.Lock()
		hook := s.onMiss
		s.onMiss = nil
		s.mu.Unlock()
		if hook != nil {
			hook(id)
		}
	}
	return obj, m, err
}

// nopIndex is the engine's index: the format never reads it.
type nopIndex struct{}

func (nopIndex) Upsert(index.Row) error      { return nil }
func (nopIndex) Delete(_, _, _ string) error { return nil }

type answer struct {
	path string
	out  cache.Outcome
}

// rigOptions shape a rig.
type rigOptions struct {
	upstreams  []string // names, in order; default one, "up"
	names      map[string][]string
	ttl        time.Duration
	indexCache config.Size
	deny       []string
}

// rig is the format over a real engine, a real store and fake upstreams,
// behind a front server that strips the repo prefix /rocky the way the
// server does.
type rig struct {
	t       *testing.T
	eng     *cache.Engine
	st      *store.FS
	hooks   *hookStore
	repo    *config.Repo
	cfg     *config.Config
	fmt     *Format
	ups     map[string]*fakeUpstream
	reg     *metrics.Registry
	events  *metrics.Events
	clock   *clock
	front   *httptest.Server
	mu      sync.Mutex
	answers []answer
	active  atomic.Int64 // requests the handler has not returned from
}

func newRig(t *testing.T, o rigOptions) *rig {
	t.Helper()
	st, err := store.OpenFS(t.TempDir(), store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	if o.upstreams == nil {
		o.upstreams = []string{"up"}
	}
	if o.ttl == 0 {
		o.ttl = 5 * time.Minute
	}
	g := &rig{
		t: t, st: st, ups: map[string]*fakeUpstream{}, events: metrics.NewEvents(), reg: metrics.NewRegistry(),
		clock: &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)},
		repo:  &config.Repo{Name: "rocky", Format: config.FormatRPM, Deny: o.deny},
		hooks: &hookStore{Store: st},
	}
	for _, name := range o.upstreams {
		u := newUpstream(t, "/"+name+"/")
		g.ups[name] = u
		g.repo.Upstreams = append(g.repo.Upstreams, &config.Upstream{
			Name: name, URL: u.URL + u.base, TTL: config.TTL{D: o.ttl}, Names: o.names[name],
			NotFoundTTL: config.Duration(time.Minute), MaxDownloads: 8,
		})
	}
	g.cfg = &config.Config{Repos: []*config.Repo{g.repo}, RPM: config.RPM{IndexCache: o.indexCache}}
	g.eng, err = cache.New(cache.Options{
		Config: g.cfg, Store: g.hooks, Index: nopIndex{}, Registry: g.reg,
		Tallies: metrics.NewTallies(), Events: g.events, Now: g.clock.now,
		OnRequest: func(r *http.Request, _ string, out cache.Outcome, _ time.Duration) {
			g.mu.Lock()
			g.answers = append(g.answers, answer{path: r.URL.Path, out: out})
			g.mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	g.restart()
	t.Cleanup(func() {
		g.front.Close()
		g.eng.Close()
		st.Close()
	})
	return g
}

// restart builds a new format over the same engine and store: what a
// restart of the process leaves, an empty registry and an empty LRU.
func (g *rig) restart() {
	if g.front != nil {
		g.front.Close()
	}
	g.fmt = New(format.Deps{Engine: g.eng, Events: g.events, Now: g.clock.now, Config: g.cfg})
	h := http.StripPrefix("/rocky", g.fmt.Handler(g.repo))
	// The handler goes on after its answer (noteServed): settle waits for it.
	g.front = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.active.Add(1)
		defer g.active.Add(-1)
		h.ServeHTTP(w, r)
	}))
}

// up is the upstream of that name; "up" by default.
func (g *rig) up(name ...string) *fakeUpstream {
	if len(name) == 0 {
		return g.ups["up"]
	}
	return g.ups[name[0]]
}

func (g *rig) do(method, p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	req, err := http.NewRequest(method, g.front.URL+"/rocky/"+p, nil)
	if err != nil {
		g.t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, p, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		g.t.Fatalf("%s %s: %v", method, p, err)
	}
	return resp, string(b)
}

// get asks for a path below the repo and waits for the engine to settle, so
// that the next request never joins a fill that is finishing.
func (g *rig) get(p string, header ...string) (*http.Response, string) {
	g.t.Helper()
	resp, body := g.do(http.MethodGet, p, header...)
	g.settle()
	return resp, body
}

// want asks for a path and checks the status, the body and the cache header.
func (g *rig) want(p string, status int, body string, res cache.Result) *http.Response {
	g.t.Helper()
	resp, got := g.get(p)
	if resp.StatusCode != status {
		g.t.Fatalf("GET %s: status %d, want %d (%q)", p, resp.StatusCode, status, got)
	}
	if body != "" && got != body {
		g.t.Fatalf("GET %s: body %.60q, want %.60q", p, got, body)
	}
	if res != "" {
		if h := resp.Header.Get(cache.CacheHeader); h != string(res) {
			g.t.Fatalf("GET %s: %s %q, want %q", p, cache.CacheHeader, h, res)
		}
	}
	return resp
}

// refused asks for a path whose fill must fail its hash check, and reports
// whether the client was refused the bytes: a 502 when the check failed
// before anything was sent, a broken transfer when the body was streaming
// (the engine withholds the last byte until the hash matched), so a client
// never receives a body that fails it whole.
func (g *rig) refused(p string) bool {
	g.t.Helper()
	defer g.settle()
	resp, err := http.Get(g.front.URL + "/rocky/" + p)
	if err != nil {
		return true
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return err != nil || resp.StatusCode == http.StatusBadGateway
}

func (g *rig) settle() {
	g.t.Helper()
	eventually(g.t, "the downloads in progress to end", func() bool {
		if g.active.Load() != 0 {
			return false
		}
		for _, r := range g.eng.Status().Repos {
			if r.DownloadsInFlight != 0 {
				return false
			}
		}
		return true
	})
}

func (g *rig) id(upstream, key string) store.ID {
	return store.ID{Repo: "rocky", Upstream: upstream, Key: key}
}

func (g *rig) held(upstream, key string) bool {
	_, err := g.st.Stat(ctx, g.id(upstream, key))
	return err == nil
}

func (g *rig) meta(upstream, key string) *store.Meta {
	g.t.Helper()
	m, err := g.st.Stat(ctx, g.id(upstream, key))
	if err != nil {
		g.t.Fatalf("%s:%s: %v", upstream, key, err)
	}
	return m
}

// keys lists the keys the store holds, sorted.
func (g *rig) keys() []string {
	var out []string
	err := g.st.Walk(ctx, func(m *store.Meta) error {
		out = append(out, m.Upstream+":"+m.Key)
		return nil
	})
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		g.t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// recorded returns the outcomes recorded for a path below the repo.
func (g *rig) recorded(p string) []cache.Outcome {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []cache.Outcome
	for _, a := range g.answers {
		if a.path == "/"+p {
			out = append(out, a.out)
		}
	}
	return out
}

// eventsWith returns the messages of the events that contain s.
func (g *rig) eventsWith(s string) []string {
	var out []string
	for _, ev := range g.events.Recent() {
		if strings.Contains(ev.Message, s) {
			out = append(out, ev.Message)
		}
	}
	return out
}

// metric returns the exposition lines that start with name.
func (g *rig) metric(name string) []string {
	g.t.Helper()
	var text strings.Builder
	if err := g.reg.WriteText(&text); err != nil {
		g.t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(text.String(), "\n") {
		if strings.HasPrefix(l, name) {
			out = append(out, l)
		}
	}
	return out
}

// takeParseSlots takes every parse slot; free gives them back, once, and
// may be deferred so that a failing test does not leave a lookup waiting.
func (g *rig) takeParseSlots() (free func()) {
	for range maxParses {
		g.fmt.lookups.parses <- struct{}{}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for range maxParses {
				<-g.fmt.lookups.parses
			}
		})
	}
}

// eventually waits for a condition another goroutine brings about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// ---- The repository most tests use ----

// baseOS is Rocky Linux's BaseOS root, the layout of §5.1.
const baseOS = "9/BaseOS/x86_64/os/"

var (
	helloR1 = rpmPkg{name: "km-hello", version: "1.0", release: "1.el9", arch: "x86_64", body: "KM-RPM-OK g1"}
	helloR2 = rpmPkg{name: "km-hello", version: "1.0", release: "2.el9", arch: "x86_64", body: "KM-RPM-OK g2"}
	dataPkg = rpmPkg{name: "km-data", version: "2.1", release: "1.el9", arch: "noarch", body: "KM data"}
)

// g1 is the first generation of the BaseOS root; g2 the one after a push,
// which adds release 2 of km-hello and drops release 1 (rpm spec §8.1).
func g1() repoTree { return repoTree{root: baseOS, pkgs: []rpmPkg{helloR1, dataPkg}} }
func g2() repoTree { return repoTree{root: baseOS, pkgs: []rpmPkg{helloR2, dataPkg}} }

// makecache does what dnf makecache does against the rig: the root's
// repomd.xml and its primary index, served and noted.
func (g *rig) makecache(d repoTree, b built) {
	g.t.Helper()
	g.want(d.root+repomdRel, http.StatusOK, "", "")
	g.want(b.primary, http.StatusOK, b.primaryBody, "")
}

// pkgPath is the path of a package of a root, in the default layout.
func pkgPath(d repoTree, p rpmPkg) string { return d.root + defaultHref(p) }

// generations returns the generations of a root's repomd.xml noted for an
// upstream, newest first, as a lookup sees them.
func (g *rig) generations(upstream, root string) []string {
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.generations(ctx, h.upstream(upstream), root)
	return g.fmt.gens.of(genKey{repo: g.repo.Name, upstream: upstream, root: root})
}
```

Create `internal/format/rpm/repomd_test.go`:

```go
package rpm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The repomd.xml of every preset (fetched on 2026-09-26, testdata/repomd):
// each names a primary index by sha256, and every <data> entry is kept,
// with its type, its cleaned href and its checksum (rpm spec §4.2).
func TestRepomdOfThePresets(t *testing.T) {
	files, err := filepath.Glob("testdata/repomd/*.xml")
	if err != nil || len(files) != 14 {
		t.Fatalf("%d samples: %v", len(files), err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		tb, cost, skipped, err := parseRepomd(strings.NewReader(string(b)))
		if err != nil || skipped != 0 {
			t.Fatalf("%s: %v, %d skipped", f, err, skipped)
		}
		if n := strings.Count(string(b), "<data "); len(tb.data) != n || cost <= 0 {
			t.Errorf("%s: %d entries of %d, cost %d", f, len(tb.data), n, cost)
		}
		p := tb.primary
		if p == nil || p.typ != "primary" || p.sum.algo != algoSHA256 || len(p.sum.hex) != 64 ||
			!strings.HasPrefix(p.href, "repodata/") || !strings.Contains(p.href, "primary.xml") || tb.data[p.href] != *p {
			t.Errorf("%s: primary %+v", f, p)
		}
		for href, e := range tb.data {
			if e.size <= 0 {
				t.Errorf("%s: %s has no size", f, href)
			}
		}
	}
}

// An entry's checksum is sha256, sha512 or sha1 ("sha" in createrepo's old
// spelling), in any case; one of another type, a location that climbs above
// the root, an absolute one, one with xml:base or none at all is left out
// and counted (rpm spec §4.2).
func TestRepomdEntries(t *testing.T) {
	x := repomdXML("1",
		dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"},
		dataFile{typ: "filelists", href: "repodata/./f.xml.gz", body: "f", sumType: "sha512", sum: strings.Repeat("AB", 64)},
		dataFile{typ: "other", href: "repodata/o.xml.gz", body: "o", sumType: "sha", sum: strings.Repeat("0", 40)},
		dataFile{typ: "group", href: "repodata/g.xml", body: "g", sumType: "sha1", sum: strings.Repeat("1", 40)},
		dataFile{typ: "md5", href: "repodata/m.xml", body: "m", sumType: "md5", sum: strings.Repeat("2", 32)},
		dataFile{typ: "short", href: "repodata/s.xml", body: "s", sum: "abc"},
		dataFile{typ: "up", href: "../x/repodata/u.xml", body: "u"},
		dataFile{typ: "abs", href: "/repodata/a.xml", body: "a"},
		dataFile{typ: "url", href: "https://elsewhere/repodata/a.xml", body: "a"},
		dataFile{typ: "based", href: "repodata/b.xml", body: "b", base: "https://elsewhere/"},
	) + ""
	x = strings.Replace(x, "</repomd>", "<data type=\"nolocation\"><checksum type=\"sha256\">"+hexSum("n")+"</checksum></data></repomd>", 1)
	tb, _, skipped, err := parseRepomd(strings.NewReader(x))
	if err != nil {
		t.Fatal(err)
	}
	if skipped != 7 || len(tb.data) != 4 {
		t.Fatalf("%d skipped, %d kept: %v", skipped, len(tb.data), tb.data)
	}
	for href, want := range map[string]checksum{
		"repodata/p.xml.gz": {algoSHA256, hexSum("p")},
		"repodata/f.xml.gz": {algoSHA512, strings.Repeat("ab", 64)},
		"repodata/o.xml.gz": {algoSHA1, strings.Repeat("0", 40)},
		"repodata/g.xml":    {algoSHA1, strings.Repeat("1", 40)},
	} {
		if tb.data[href].sum != want {
			t.Errorf("%s: %+v, want %+v", href, tb.data[href].sum, want)
		}
	}
	if tb.primary == nil || tb.primary.href != "repodata/p.xml.gz" || tb.primary.sum.String() != "sha256:"+hexSum("p") {
		t.Errorf("primary %+v", tb.primary)
	}
	// <size> is the file's (not <open-size>, not zchunk's <header-size>);
	// one that does not read, or is not positive, is none.
	for in, want := range map[string]int64{"1": 1, " 42 ": 42, "-3": 0, "x": 0, "0": 0} {
		x := strings.Replace(repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.zck", body: "p"}),
			"<size>1</size>", "<header-size>7</header-size><open-size>9</open-size><size>"+in+"</size>", 1)
		tb, _, _, err := parseRepomd(strings.NewReader(x))
		if err != nil || tb.data["repodata/p.xml.zck"].size != want {
			t.Errorf("<size>%s</size>: %+v, %v, want %d", in, tb.data["repodata/p.xml.zck"], err, want)
		}
	}
	// A repomd.xml that names no primary index is a table all the same.
	tb, _, _, err = parseRepomd(strings.NewReader(repomdXML("1", dataFile{typ: "other", href: "repodata/o.xml", body: "o"})))
	if err != nil || tb.primary != nil || len(tb.data) != 1 {
		t.Errorf("no primary: %+v, %v", tb, err)
	}
}

// repomd.xml is read over at most 1 MiB (rpm spec §4.2); a larger one, one
// that does not parse, one that is not a repomd.xml, one nested past the
// depth bound or with a token past the token bound fails whole.
func TestRepomdRefused(t *testing.T) {
	big := repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"})
	big = strings.Replace(big, "<revision>", "<revision>"+strings.Repeat("1 ", maxRepomd/2), 1)
	deep := "<repomd>" + strings.Repeat("<a>", maxDepth) + strings.Repeat("</a>", maxDepth) + "</repomd>"
	for name, c := range map[string]struct {
		text string
		want error
	}{
		"larger than 1 MiB": {big, errRepomdTooLarge},
		"not XML":           {"not xml at all", nil},
		"cut":               {"<repomd><data type=\"primary\">", nil},
		"another document":  {"<metadata/>", nil},
		"two documents":     {"<repomd/><repomd/>", nil},
		"too deep":          {deep, errDepth},
		"long token":        {"<repomd><revision>" + strings.Repeat("1", maxToken+1) + "</revision></repomd>", errToken},
		"unknown entity":    {"<repomd><revision>&bogus;</revision></repomd>", nil},
	} {
		_, _, _, err := parseRepomd(strings.NewReader(c.text))
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// Exactly the bound is read.
	ok := repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"})
	pad := strings.Repeat("<x/>", (maxRepomd-len(ok))/4)
	ok = strings.Replace(ok, "<revision>", pad+strings.Repeat(" ", (maxRepomd-len(ok))%4)+"<revision>", 1)
	if len(ok) != maxRepomd {
		t.Fatalf("%d bytes", len(ok))
	}
	if _, _, _, err := parseRepomd(strings.NewReader(ok)); err != nil {
		t.Errorf("a repomd.xml of exactly 1 MiB: %v", err)
	}
}
```

Create `internal/format/rpm/primary_test.go`:

```go
package rpm

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// The primary reader takes the index compressed with gzip, xz or zstd, or
// not at all, whatever its name says (rpm spec §4.4 step 2): the table maps
// each package's path below the repo to its name and checksum.
func TestPrimaryCompressions(t *testing.T) {
	text := primaryXML(primaryOpts{}, helloR1, dataPkg)
	for _, how := range []string{"gz", "xz", "zst", ""} {
		tb, cost, leftOut, err := parsePrimary(strings.NewReader(compress(t, text, how)), baseOS, 0, 1<<20)
		if err != nil || leftOut != 0 || len(tb.pkgs) != 2 || cost <= 0 {
			t.Fatalf("%q: %v, %d left out, %d entries, cost %d", how, err, leftOut, len(tb.pkgs), cost)
		}
		e := tb.pkgs[baseOS+"Packages/k/"+helloR1.file()]
		if e.name != "km-hello" || e.sum != (checksum{algoSHA256, helloR1.sha256()}) {
			t.Errorf("%q: %+v", how, e)
		}
	}
}

// A location resolves against the root, ".." included, as Amazon Linux's
// climb to its blobstore; one that leaves the repo's path space, is
// absolute, carries a scheme or xml:base, or cannot be a key is left out
// and counted; so is a package with no checksum of a type the format
// verifies with (rpm spec §4.4 step 2).
func TestPrimaryLocations(t *testing.T) {
	const root = "al2023/core/guids/abc/x86_64/"
	blob := func(p rpmPkg) string { return "../../../../blobstore/" + p.sha256() + "/" + p.file() }
	extra := `<package type="rpm"><name>based</name><checksum type="sha256">` + hexSum("b") + `</checksum><location xml:base="https://elsewhere/" href="b.rpm"/></package>
<package type="rpm"><name>up</name><checksum type="sha256">` + hexSum("u") + `</checksum><location href="../../../../../../u.rpm"/></package>
<package type="rpm"><name>abs</name><checksum type="sha256">` + hexSum("a") + `</checksum><location href="/a.rpm"/></package>
<package type="rpm"><name>url</name><checksum type="sha256">` + hexSum("w") + `</checksum><location href="https://x/w.rpm"/></package>
<package type="rpm"><name>ctl</name><checksum type="sha256">` + hexSum("c") + `</checksum><location href="c\\d.rpm"/></package>
<package type="rpm"><name>md5</name><checksum type="md5">` + strings.Repeat("0", 32) + `</checksum><location href="m.rpm"/></package>
<package type="rpm"><name>nosum</name><location href="n.rpm"/></package>
<package type="rpm"><name>noloc</name><checksum type="sha256">` + hexSum("n") + `</checksum></package>
<package type="rpm"><name>sha1</name><checksum type="sha">` + strings.Repeat("A", 40) + `</checksum><location href="./Packages/../s.rpm"/></package>
`
	tb, _, leftOut, err := parsePrimary(strings.NewReader(primaryXML(primaryOpts{href: blob, extra: extra}, helloR1, dataPkg)), root, 0, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if leftOut != 8 || len(tb.pkgs) != 3 {
		t.Fatalf("%d left out, %v", leftOut, tb.pkgs)
	}
	for p, want := range map[string]pkgEntry{
		"al2023/blobstore/" + helloR1.sha256() + "/" + helloR1.file(): {"km-hello", checksum{algoSHA256, helloR1.sha256()}},
		"al2023/blobstore/" + dataPkg.sha256() + "/" + dataPkg.file(): {"km-data", checksum{algoSHA256, dataPkg.sha256()}},
		root + "s.rpm": {"sha1", checksum{algoSHA1, strings.Repeat("a", 40)}},
	} {
		if tb.pkgs[p] != want {
			t.Errorf("%s: %+v, want %+v", p, tb.pkgs[p], want)
		}
	}
	// At the repo's own root, a location may not climb at all.
	tb, _, leftOut, _ = parsePrimary(strings.NewReader(primaryXML(primaryOpts{href: func(p rpmPkg) string { return "../" + p.file() }}, helloR1)), "", 0, 1<<20)
	if leftOut != 1 || len(tb.pkgs) != 0 {
		t.Errorf("above the repo's root: %d left out, %v", leftOut, tb.pkgs)
	}
}

// The budget: entries are added while the table costs no more than it,
// and the read stops at the first one past it (rpm spec §4.4 step 3).
func TestPrimaryBudget(t *testing.T) {
	var pkgs []rpmPkg
	for i := range 50 {
		pkgs = append(pkgs, rpmPkg{name: "p" + strings.Repeat("x", i), version: "1", release: "1", arch: "noarch", body: "b"})
	}
	text := primaryXML(primaryOpts{}, pkgs...)
	whole, cost, _, err := parsePrimary(strings.NewReader(text), "", 0, 1<<20)
	if err != nil || len(whole.pkgs) != 50 {
		t.Fatal(err)
	}
	cut, got, _, err := parsePrimary(strings.NewReader(text), "", 0, cost/2)
	if err != nil || got <= cost/2 || len(cut.pkgs) >= 50 || len(cut.pkgs) == 0 {
		t.Errorf("a budget of half: %v, cost %d of %d, %d entries", err, got, cost, len(cut.pkgs))
	}
}

// The bounds of §4.4 step 3, each proved: the text, a token, the nesting
// depth, the xz dictionary, the zstd window, and compressed bytes that
// decode to nothing. Each is refused, not read.
func TestPrimaryBounds(t *testing.T) {
	// Text past 64 times the budget (1 MiB at least) before any package.
	long := "<metadata>" + strings.Repeat("<x/>", 300_000) + "</metadata>"
	deep := "<metadata>" + strings.Repeat("<package>", maxDepth) + strings.Repeat("</package>", maxDepth) + "</metadata>"
	token := primaryXML(primaryOpts{extra: "<package><description>" + strings.Repeat("d", maxToken+1) + "</description></package>"})
	attr := primaryXML(primaryOpts{extra: `<package><location href="` + strings.Repeat("a", maxToken) + `"/></package>`})
	var member bytes.Buffer
	gzip.NewWriter(&member).Close()
	empty := strings.Repeat(member.String(), 3*maxIndexOverhead/member.Len())
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"text":            {compress(t, long, "gz"), errTextBound},
		"plain text":      {long, errTextBound},
		"depth":           {compress(t, deep, "zst"), errDepth},
		"token":           {compress(t, token, "xz"), errToken},
		"attribute":       {compress(t, attr, "gz"), errToken},
		"empty members":   {empty, errOverhead},
		"xz dictionary":   {string(xzFile(xzCheckNone, storedBlock("<metadata/>", 40))), nil},
		"not XML":         {compress(t, "hello", "gz"), nil},
		"not a primary":   {compress(t, "<repomd/>", "gz"), nil},
		"cut":             {compress(t, "<metadata><package>", "zst"), nil},
		"unknown entity":  {"<metadata><package><name>&x;</name></package></metadata>", nil},
		"corrupt gzip":    {compress(t, primaryXML(primaryOpts{}, helloR1), "gz")[:40], nil},
		"not compression": {"\x28\xb5\x2f\xfd garbage", nil},
	} {
		_, _, _, err := parsePrimary(strings.NewReader(c.body), "", 0, 1024)
		if err == nil || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// A text of exactly its bound reads.
	ok := "<metadata>" + strings.Repeat(" <x/>", (1<<20-len("<metadata></metadata>"))/5)
	ok += strings.Repeat(" ", 1<<20-len(ok)-len("</metadata>")) + "</metadata>"
	if _, _, _, err := parsePrimary(strings.NewReader(compress(t, ok, "gz")), "", 0, 1024); len(ok) != 1<<20 || err != nil {
		t.Errorf("a text of exactly 1 MiB (%d): %v", len(ok), err)
	}
}

// A zstd frame declaring a window past 64 MiB is refused before any
// allocation (rpm spec §4.4 step 3), and so is a single-segment frame whose
// content, its window, is larger.
func TestZstdWindowRefused(t *testing.T) {
	// A frame header with no content size, not single segment, and a
	// window descriptor of 2^(10+17) = 128 MiB, then a raw block.
	large := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 17 << 3}, rawBlock("<metadata/>")...)
	// Single segment, an 8-byte content size of 1 GiB.
	single := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0}, binary.LittleEndian.AppendUint64(nil, 1<<30)...)
	single = append(single, rawBlock("<metadata/>")...)
	// A window of exactly 64 MiB reads.
	ok := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 16 << 3}, rawBlock("<metadata/>")...)
	for name, frame := range map[string][]byte{"128 MiB window": large, "1 GiB single segment": single} {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		text, done, err := decompress(bytes.NewReader(frame), 1<<30)
		if err == nil {
			_, err = io.Copy(io.Discard, text)
			done()
		}
		runtime.ReadMemStats(&after)
		if !errors.Is(err, zstd.ErrWindowSizeExceeded) && !errors.Is(err, zstd.ErrDecoderSizeExceeded) {
			t.Errorf("%s: %v", name, err)
		}
		if n := after.TotalAlloc - before.TotalAlloc; n > 8<<20 {
			t.Errorf("%s: %d bytes allocated before the refusal", name, n)
		}
	}
	text, done, err := decompress(bytes.NewReader(ok), 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if b, err := io.ReadAll(text); err != nil || string(b) != "<metadata/>" {
		t.Errorf("a 64 MiB window: %q, %v", b, err)
	}
}

// rawBlock is one last zstd block that holds text as it is.
func rawBlock(text string) []byte {
	h := uint32(len(text))<<3 | 1 // Last_Block, Block_Type raw
	return append([]byte{byte(h), byte(h >> 8), byte(h >> 16)}, text...)
}

// The token bound follows XML's token boundaries (rpm spec §4.4 step 3): a
// '>' inside a quoted attribute, a comment, a CDATA section, a processing
// instruction does not end the markup early, and a long one of each is
// refused; the same markup of a legal length passes. A directive is refused
// whatever its length (TestDirectiveRefused).
func TestTokenBound(t *testing.T) {
	long := strings.Repeat("y", maxToken)
	for _, c := range []struct {
		name, text string
		ok         bool
	}{
		{"short of everything", `<?xml version="1.0"?><!-- c > d --><m a="x>y"><![CDATA[ a > b ]]>text</m>`, true},
		{"attribute past a quoted >", `<m a="x>` + long + `"/>`, false},
		{"comment", `<m><!-- > -` + long + ` --></m>`, false},
		{"CDATA", `<m><![CDATA[ ]> ` + long + `]]></m>`, false},
		{"processing instruction", `<?pi > ` + long + `?><m/>`, false},
		{"directive", `<!DOCTYPE m><m/>`, false},
		{"text", `<m>` + long + `x</m>`, false},
		{"many short tokens", "<m>" + strings.Repeat(`<a b="c>d"/>text<!--c--><![CDATA[x]]>`, 3000) + "</m>", true},
	} {
		for _, chunk := range []int{1, 7, 4096} {
			tb := &tokenBound{r: &chunked{s: c.text, n: chunk}}
			_, err := io.Copy(io.Discard, tb)
			if (err == nil) != c.ok || (err != nil && !errors.Is(err, errToken) && !errors.Is(err, errDirective)) {
				t.Errorf("%s (chunks of %d): %v", c.name, chunk, err)
			}
		}
	}
}

// chunked reads a string n bytes at a time.
type chunked struct {
	s string
	n int
}

func (c *chunked) Read(p []byte) (int, error) {
	if c.s == "" {
		return 0, io.EOF
	}
	n := copy(p[:min(len(p), c.n)], c.s)
	c.s = c.s[n:]
	return n, nil
}

// The content of <format> is not handed to the XML reader (skipFormat):
// the table is the same with it and without it, a token longer than the
// bound inside it costs nothing, and a </format> cut across reads still
// ends it.
func TestFormatSkipped(t *testing.T) {
	text := primaryXML(primaryOpts{}, helloR1, dataPkg)
	long := strings.Replace(text, "<file>/usr/bin/km-hello</file>", "<file>"+strings.Repeat("f", 2*maxToken)+"</file>", 1)
	want, _, _, err := parsePrimary(strings.NewReader(strings.ReplaceAll(text, "<format>", "<format >")), baseOS, 0, 1<<20)
	if err != nil || len(want.pkgs) != 2 {
		t.Fatalf("not skipped: %v %v", want, err)
	}
	for _, chunk := range []int{1, 5, 9, 4096} {
		for _, body := range []string{text, long} {
			tb, _, _, err := parsePrimary(&chunked{s: body, n: chunk}, baseOS, 0, 1<<20)
			if err != nil || len(tb.pkgs) != 2 || tb.pkgs[pkgPath(g1(), helloR1)] != want.pkgs[pkgPath(g1(), helloR1)] {
				t.Errorf("chunks of %d: %v, %v", chunk, tb.pkgs, err)
			}
		}
	}
	// What the XML reader is given.
	var b strings.Builder
	io.Copy(&b, &tokenBound{r: &chunked{s: "<m><format><a>&x;</a></form</format><b/></m>", n: 3}, skipFormat: true})
	if b.String() != "<m><format></format><b/></m>" {
		t.Errorf("handed over %q", b.String())
	}
	// Outside a primary index nothing is skipped.
	b.Reset()
	io.Copy(&b, &tokenBound{r: strings.NewReader("<m><format><a/></format></m>")})
	if b.String() != "<m><format><a/></format></m>" {
		t.Errorf("handed over %q", b.String())
	}
}

// allocated is how many bytes f allocates, counted by the runtime: what the
// memory tests and the fuzz targets bound a read with. A goroutine that runs
// meanwhile counts too, so the bounds leave room for the runtime's own.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// pattern reads a head, then body again and again up to n bytes in all:
// a large text that is never held in memory whole.
type pattern struct {
	head, body string
	n, off     int64
}

func (p *pattern) Read(b []byte) (int, error) {
	if p.off >= p.n {
		return 0, io.EOF
	}
	b = b[:min(int64(len(b)), p.n-p.off)]
	for i := range b {
		o := p.off + int64(i)
		if o < int64(len(p.head)) {
			b[i] = p.head[o]
		} else {
			b[i] = p.body[(o-int64(len(p.head)))%int64(len(p.body))]
		}
	}
	p.off += int64(len(b))
	return len(b), nil
}

// A directive is refused whole, in either reader (rpm spec §4.4 step 3):
// createrepo_c never writes one, and encoding/xml reads a comment inside
// one as part of it, which the token bound cannot follow. A DOCTYPE with a
// comment inside, then text split by empty comments, would otherwise be
// held by encoding/xml as one directive token up to the text bound.
func TestDirectiveRefused(t *testing.T) {
	chunk := strings.Repeat("a", maxToken-16) + "<!---->"
	var err error
	n := allocated(func() {
		_, _, _, err = parsePrimary(&pattern{head: "<!DOCTYPE a [<!-- >> -->", body: chunk, n: 64 << 20}, "", 0, 1<<20)
	})
	if !errors.Is(err, errDirective) {
		t.Errorf("a DOCTYPE with a comment inside: %v", err)
	}
	if n > 4<<20 {
		t.Errorf("%d bytes allocated before the refusal", n)
	}
	for _, text := range []string{
		`<!DOCTYPE metadata><metadata/>`,
		`<metadata><!ENTITY a "b"></metadata>`,
		`<metadata><!x></metadata>`,
	} {
		if _, _, _, err := parsePrimary(strings.NewReader(text), "", 0, 1<<20); !errors.Is(err, errDirective) {
			t.Errorf("%s: %v", text, err)
		}
	}
	if _, _, _, err := parseRepomd(strings.NewReader(`<!DOCTYPE repomd [<!-- > -->]><repomd/>`)); !errors.Is(err, errDirective) {
		t.Errorf("repomd.xml: %v", err)
	}
}

// The text of each field a reader keeps is bounded at maxField (rpm spec
// §4.4 step 3): encoding/xml hands over one token per CDATA section, and
// one per run of text between comments, so a <name> of many short sections
// would otherwise grow up to the text bound, copied whole at each one. A
// package, or a repomd.xml entry, whose field is longer is left out and
// counted; the others are read.
func TestFieldBound(t *testing.T) {
	ok := primaryXML(primaryOpts{}, helloR1, dataPkg)
	for _, split := range []string{"<![CDATA[aaaaaaaaaaaaaaaa]]>", "aaaaaaaaaaaaaaaa<!---->"} {
		many := strings.Repeat(split, (512<<10)/len(split))
		for field, text := range map[string]string{
			"name":     strings.Replace(ok, "<name>km-hello", "<name>"+many+"km-hello", 1),
			"checksum": strings.Replace(ok, `pkgid="YES">`, `pkgid="YES">`+strings.ReplaceAll(many, "a", " "), 1),
		} {
			var tb table
			var leftOut int
			var err error
			n := allocated(func() { tb, _, leftOut, err = parsePrimary(strings.NewReader(text), baseOS, 0, 1<<20) })
			if err != nil || leftOut != 1 || len(tb.pkgs) != 1 {
				t.Errorf("%s of %q sections: %d kept, %d left out, %v", field, split, len(tb.pkgs), leftOut, err)
			}
			if n > 16<<20 {
				t.Errorf("%s of %q sections: %d bytes allocated", field, split, n)
			}
		}
	}
	long := strings.Repeat("a", maxField+1)
	text := primaryXML(primaryOpts{href: func(p rpmPkg) string { return long + "/" + p.file() }}, helloR1)
	if tb, _, leftOut, err := parsePrimary(strings.NewReader(text), baseOS, 0, 1<<20); err != nil || leftOut != 1 || len(tb.pkgs) != 0 {
		t.Errorf("a location of %d bytes: %d kept, %d left out, %v", len(long), len(tb.pkgs), leftOut, err)
	}
	// repomd.xml: the checksum, the size and the location.
	for _, spoil := range []func(string) string{
		func(s string) string {
			return strings.Replace(s, "<checksum type=\"sha256\">", "<checksum type=\"sha256\">"+strings.Repeat(" <!---->", maxField), 1)
		},
		func(s string) string {
			return strings.Replace(s, "<size>", "<size>"+strings.Repeat("<![CDATA[0]]>", maxField), 1)
		},
		func(s string) string { return strings.Replace(s, `href="repodata/`, `href="repodata/`+long, 1) },
	} {
		text := spoil(repomdXML("1", dataFile{typ: "primary", href: "repodata/p.xml.gz", body: "p"}, dataFile{typ: "filelists", href: "repodata/f.xml.gz", body: "f"}))
		tb, _, skipped, err := parseRepomd(strings.NewReader(text))
		if err != nil || skipped != 1 || len(tb.data) != 1 {
			t.Errorf("%.120s: %d kept, %d skipped, %v", text, len(tb.data), skipped, err)
		}
	}
}
```

Create `internal/format/rpm/fuzz_test.go`:

```go
package rpm

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fuzzAllocCeiling is the most a read of n bytes of input may allocate in a
// fuzz target, whose text bound is text: a zstd window, what encoding/xml
// allocates for a text of many short tokens (about 30 bytes per byte), and
// the input's own copies. A read that allocates more grows with its input
// in some way no bound catches, as a field kept across many tokens did
// (rpm spec §4.4 step 3).
func fuzzAllocCeiling(n int, text int64) uint64 {
	return uint64(maxZstdWindow + 64*text + 64*int64(n))
}

// FuzzRPMRepomd feeds the repomd.xml reader any bytes: it never panics,
// stays within its allocation ceiling, and every entry it keeps has a type,
// a clean relative href and a checksum of one of the three types (rpm spec
// §4.2).
func FuzzRPMRepomd(f *testing.F) {
	files, _ := filepath.Glob("testdata/repomd/*.xml")
	for _, name := range files {
		if b, err := os.ReadFile(name); err == nil {
			f.Add(b)
		}
	}
	f.Add([]byte(repomdXML("1", dataFile{typ: "primary", href: "repodata/../x", body: "p", base: "b"})))
	f.Add([]byte("<repomd><data type=\"primary\"><checksum type=\"sha\">zz</checksum><location href=\"/x\"/></data></repomd>"))
	f.Add([]byte("<!DOCTYPE repomd [<!ENTITY a \"b\">]><repomd><!-- > --><![CDATA[ ]]></repomd>"))
	f.Add([]byte("<repomd><data type=\"primary\"><checksum type=\"sha256\">" + strings.Repeat("<![CDATA[0]]>", 60_000) + "</checksum></data></repomd>"))
	f.Fuzz(func(t *testing.T, b []byte) {
		var (
			tb      table
			cost    int64
			skipped int
			err     error
		)
		if n := allocated(func() { tb, cost, skipped, err = parseRepomd(bytes.NewReader(b)) }); n > fuzzAllocCeiling(len(b), maxRepomd) {
			t.Fatalf("%d bytes allocated for %d bytes of input", n, len(b))
		}
		if err != nil {
			return
		}
		if cost < 0 || skipped < 0 {
			t.Fatalf("cost %d, skipped %d", cost, skipped)
		}
		for href, e := range tb.data {
			if e.typ == "" || e.href != href || strings.HasPrefix(href, "/") || strings.HasPrefix(href, "../") || href == ".." ||
				(e.sum.algo != algoSHA256 && e.sum.algo != algoSHA512 && e.sum.algo != algoSHA1) {
				t.Fatalf("%q: %+v", href, e)
			}
		}
		if tb.primary != nil && tb.data[tb.primary.href] != *tb.primary {
			t.Fatalf("primary %+v", tb.primary)
		}
	})
}

// FuzzRPMPrimary feeds the primary reader any bytes, compressed or not: it
// never panics, never exceeds its bounds, stays within its allocation
// ceiling, and every entry it keeps is a path below the repo that could be
// a key, with a checksum (rpm spec §4.4). The budget is the smallest whose
// text bound is the floor, 1 MiB, so that the ceiling is tight.
func FuzzRPMPrimary(f *testing.F) {
	text := primaryXML(primaryOpts{href: func(p rpmPkg) string { return "../x/" + p.file() }}, helloR1, dataPkg)
	for _, how := range []string{"", "gz", "xz", "zst"} {
		f.Add([]byte(compress(f, text, how)), "9/os/")
	}
	f.Add([]byte("<metadata><package><name>a</name><checksum type=\"sha1\">"+strings.Repeat("a", 40)+"</checksum><location xml:base=\"x\" href=\"b.rpm\"/></package></metadata>"), "")
	f.Add([]byte{0x28, 0xb5, 0x2f, 0xfd, 0x00, 0x88, 0, 0, 0}, "")
	f.Add(xzFile(xzCheckNone, storedBlock("<metadata/>", 40)), "r/")
	f.Add([]byte(compress(f, "<metadata><package><name>"+strings.Repeat("<![CDATA[a]]>", 80_000)+"</name></package></metadata>", "zst")), "")
	const budget = 1 << 14
	f.Fuzz(func(t *testing.T, b []byte, root string) {
		var (
			tb      table
			cost    int64
			leftOut int
			err     error
		)
		if n := allocated(func() { tb, cost, leftOut, err = parsePrimary(bytes.NewReader(b), root, 0, budget) }); n > fuzzAllocCeiling(len(b), textBound(budget)) {
			t.Fatalf("%d bytes allocated for %d bytes of input", n, len(b))
		}
		if err != nil {
			return
		}
		if cost < 0 || leftOut < 0 {
			t.Fatalf("cost %d, left out %d", cost, leftOut)
		}
		for p, e := range tb.pkgs {
			if strings.HasPrefix(p, "../") || p == ".." || strings.HasPrefix(p, "/") || e.sum.hex == "" {
				t.Fatalf("%q: %+v", p, e)
			}
		}
	})
}
```

Create `internal/format/rpm/handler_test.go`:

```go
package rpm

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The classes of rpm spec §4.1 over every layout of §5.1.
func TestClassify(t *testing.T) {
	const guid = "al2023/core/guids/e2ad65cc2659f83c707304b5ab189ed04b5458f4744c2331760b10f79058452b/x86_64/"
	const sha = "2a0e0568b170eb998c5683df57ef779f0679ca83b0d0815c20b4baaa518a3cc9"
	for _, c := range []struct {
		path      string
		class     class
		root, rel string
	}{
		// Listings: a trailing slash, or a directory's name.
		{"", classListing, "", ""},
		{"9/", classListing, "", ""},
		{"9.8", classListing, "", ""},
		{"9/BaseOS", classListing, "", ""},
		{"9/BaseOS/x86_64/os", classListing, "", ""},
		{"10-stream/BaseOS/x86_64/os/Packages", classListing, "", ""},
		{"OL9/baseos/latest/x86_64", classListing, "", ""},
		{"al2023/core/mirrors/2023.8.20250915", classListing, "", ""},
		{guid[:len(guid)-1], classListing, "", ""},
		{"releases/43/Everything/x86_64/os/images/", classListing, "", ""},
		{"9/BaseOS/x86_64/os/repodata", classListing, "", ""},
		{"9/BaseOS/x86_64/os/repodata/", classListing, "", ""},
		// The anchor, under every root, the repo's own root included.
		{"9/BaseOS/x86_64/os/repodata/repomd.xml", classAnchor, "9/BaseOS/x86_64/os/", "repodata/repomd.xml"},
		{"9/BaseOS/x86_64/os/repodata/repomd.xml.asc", classAnchor, "9/BaseOS/x86_64/os/", "repodata/repomd.xml.asc"},
		{"17/redhat/rhel-9-x86_64/repodata/repomd.xml.key", classAnchor, "17/redhat/rhel-9-x86_64/", "repodata/repomd.xml.key"},
		{"repodata/repomd.xml", classAnchor, "", "repodata/repomd.xml"},
		{guid + "repodata/repomd.xml", classAnchor, guid, "repodata/repomd.xml"},
		{"RHEL/9/x86_64/stable/repodata/repomd.xml", classAnchor, "RHEL/9/x86_64/stable/", "repodata/repomd.xml"},
		// Index files: anything else under repodata/.
		{"releases/43/Everything/x86_64/os/repodata/" + sha + "-primary.xml.zst", classIndex, "releases/43/Everything/x86_64/os/", "repodata/" + sha + "-primary.xml.zst"},
		{guid + "repodata/primary.xml.gz", classIndex, guid, "repodata/primary.xml.gz"},
		{"9/AppStream/x86_64/os/repodata/" + sha + "-modules.yaml.gz", classIndex, "9/AppStream/x86_64/os/", "repodata/" + sha + "-modules.yaml.gz"},
		{"9/BaseOS/x86_64/os/repodata/" + sha + "-comps-BaseOS.x86_64.xml", classIndex, "9/BaseOS/x86_64/os/", "repodata/" + sha + "-comps-BaseOS.x86_64.xml"},
		{"repodata/repomd.xml.sig", classIndex, "", "repodata/repomd.xml.sig"},
		{"a/repodata/b/repodata/c.xml.gz", classIndex, "a/repodata/b/", "repodata/c.xml.gz"},
		// Packages, binary and source, below their root or not.
		{"9/BaseOS/x86_64/os/Packages/b/bash-5.1.8-9.el9.x86_64.rpm", classPackage, "", ""},
		{"9/BaseOS/source/tree/Packages/b/bash-5.1.8-9.el9.src.rpm", classPackage, "", ""},
		{"al2023/blobstore/" + sha + "/7zip-25.01-8.amzn2023.0.1.x86_64.rpm", classPackage, "", ""},
		{"OL9/baseos/latest/x86_64/getPackage/bash-5.1.8-9.el9.x86_64.rpm", classPackage, "", ""},
		{"epel-release-latest-9.noarch.rpm", classPackage, "", ""},
		// Other files: keys, repository files, mirror lists, trees, deltas.
		{"RPM-GPG-KEY-Rocky-9", classOther, "", ""},
		{"keys/PGDG-RPM-GPG-KEY-RHEL", classOther, "", ""},
		{"centos/gpg", classOther, "", ""},
		{"gpg", classOther, "", ""},
		{"keys/microsoft.asc", classOther, "", ""},
		{"gpgkey/ns-operations-public.key", classOther, "", ""},
		{"centos/docker-ce.repo", classOther, "", ""},
		{"al2023/core/mirrors/2023.8.20250915/x86_64/mirror.list", classOther, "", ""},
		{"releases/43/Everything/x86_64/os/.treeinfo", classOther, "", ""},
		{"9/BaseOS/x86_64/os/drpms/bash-5.1.8-8.el9_5.1.8-9.el9.x86_64.drpm", classOther, "", ""},
	} {
		l := classify(c.path)
		if l.class != c.class || l.root != c.root || l.rel != c.rel || l.path != c.path {
			t.Errorf("%q: %v %q %q, want %v %q %q", c.path, l.class, l.root, l.rel, c.class, c.root, c.rel)
		}
	}
}

// A path that cannot be a key answers 400 before any upstream is asked
// (rpm spec §4); a write answers 405 with the methods that are served.
func TestRefusedRequests(t *testing.T) {
	g := newRig(t, rigOptions{})
	for _, p := range []string{"9//BaseOS/x86_64/os/repodata/repomd.xml", "9/BaseOS/./x86_64/x.rpm", "a/%2E%2E/b.rpm", "9/a%00.rpm", "x//"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		resp, body := g.do(m, pkgPath(g1(), helloR1))
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != "GET, HEAD" || !strings.Contains(body, "read-only") {
			t.Errorf("%s: %d, Allow %q, %q", m, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}
	if n := len(g.up().hits); n != 0 {
		t.Errorf("the upstream was asked %d times", n)
	}
}

// A listing is proxied and never stored; a file beside the repositories
// (a signing key, a .repo file, Amazon's mirror.list) is a revalidated
// object, as raw's are (§4.5): a signing key without an extension
// included, which a CI job with no internet access fetches through the
// mirror.
func TestListingsAndOtherFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.put("", "<html>index of /</html>")
	u.put("9/BaseOS/x86_64/os/", "<html>index of os</html>")
	u.put("9/BaseOS", "<html>index of BaseOS</html>")
	u.put("RPM-GPG-KEY-Rocky-9", "-----BEGIN PGP PUBLIC KEY BLOCK-----\n")
	u.put("centos/gpg", "-----BEGIN PGP PUBLIC KEY BLOCK-----\ndocker\n")
	u.put("centos/docker-ce.repo", "[docker-ce-stable]\n")
	u.put("al2023/core/mirrors/latest/x86_64/mirror.list", "https://cdn.amazonlinux.com/al2023/core/guids/x/x86_64/\n")

	for _, p := range []string{"", "9/BaseOS/x86_64/os/", "9/BaseOS"} {
		for range 2 {
			g.want(p, http.StatusOK, "", cache.Passthrough)
		}
	}
	others := []string{"RPM-GPG-KEY-Rocky-9", "al2023/core/mirrors/latest/x86_64/mirror.list", "centos/docker-ce.repo", "centos/gpg"}
	for _, p := range others {
		g.want(p, http.StatusOK, "", cache.Miss)
		g.want(p, http.StatusOK, "", cache.Hit)
		if m := g.meta("up", p); m.Kind != store.KindRaw {
			t.Errorf("%s is stored as %s", p, m.Kind)
		}
	}
	if len(g.keys()) != len(others) {
		t.Errorf("stored %v", g.keys())
	}
	g.want("keys/none.asc", http.StatusNotFound, "", cache.NotFound)
}

// The deny list matches the package's name and the file name of a package
// file, and the file name of every other path (rpm spec §5.3).
func TestDenyList(t *testing.T) {
	g := newRig(t, rigOptions{deny: []string{"km-hello", "RPM-GPG-KEY-*", dataPkg.file()}})
	b := g.up().publish(t, g1())
	g.up().put("RPM-GPG-KEY-Rocky-9", "key")
	g.makecache(g1(), b)
	for _, p := range []string{pkgPath(g1(), helloR1), pkgPath(g1(), dataPkg), "RPM-GPG-KEY-Rocky-9"} {
		resp, _ := g.get(p)
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d", p, resp.StatusCode)
		}
	}
	if g.up().hitsOf(pkgPath(g1(), helloR1))+g.up().hitsOf("RPM-GPG-KEY-Rocky-9") != 0 {
		t.Error("a denied file was fetched")
	}
	d := newRig(t, rigOptions{deny: []string{"repomd.xml"}})
	d.up().publish(t, g1())
	if resp, _ := d.get(baseOS + repomdRel); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a denied repomd.xml: %d", resp.StatusCode)
	}
}
```

Create `internal/format/rpm/anchor_test.go`:

```go
package rpm

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/store"
)

// repomd.xml is a revalidated object (rpm spec §4.2): fresh for the ttl,
// revalidated with the upstream's validators when stale, with a max-age of
// the ttl; and each generation served is noted for the lookups, its table
// read at once.
func TestRepomdRevalidation(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	p := baseOS + repomdRel

	resp := g.want(p, http.StatusOK, b1.repomd, cache.Miss)
	if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
		t.Errorf("Cache-Control %q", cc)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/xml" {
		t.Errorf("Content-Type %q", ct)
	}
	if m := g.meta("up", p); m.Kind != store.KindPage || m.SHA256 != hexSum(b1.repomd) {
		t.Errorf("stored as %s, %s", m.Kind, m.SHA256)
	}
	if _, ok := g.fmt.lookups.peek(repomdKey(hexSum(b1.repomd))); !ok {
		t.Error("the served generation's table was not read")
	}
	g.want(p, http.StatusOK, b1.repomd, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times within the ttl", n)
	}

	// Stale, unchanged: a 304 from the upstream, the copy kept.
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, b1.repomd, cache.Hit)
	if n := u.hitsOf(p); n != 2 {
		t.Errorf("the upstream was asked %d times, want a revalidation", n)
	}
	if got := g.generations("up", baseOS); len(got) != 1 || got[0] != hexSum(b1.repomd) {
		t.Errorf("generations %v", got)
	}
	// Stale, changed: the new generation is served, and both are
	// candidates.
	b2 := u.publish(t, g2())
	g.clock.advance(6 * time.Minute)
	g.want(p, http.StatusOK, b2.repomd, cache.Miss)
	if got := g.generations("up", baseOS); len(got) != 2 || got[0] != hexSum(b2.repomd) || got[1] != hexSum(b1.repomd) {
		t.Errorf("generations %v", got)
	}

	// A client's own copy: a 304, which notes the generation too.
	g.restart()
	resp, _ = g.get(p, "If-None-Match", `"`+hexSum(b2.repomd)+`"`)
	if resp.StatusCode != http.StatusNotModified || resp.Header.Get("Cache-Control") != "max-age=300" {
		t.Errorf("a conditional request: %d, %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	if got := g.generations("up", baseOS); len(got) != 1 || got[0] != hexSum(b2.repomd) {
		t.Errorf("generations after a 304: %v", got)
	}
}

// repomd.xml.asc and repomd.xml.key are revalidated on their own, like
// repomd.xml, and are not lookup sources (rpm spec §4.2).
func TestRepomdSignatureFiles(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	u.put(baseOS+repomdAscRel, "-----BEGIN PGP SIGNATURE-----\n")
	u.put(baseOS+repomdKeyRel, "-----BEGIN PGP PUBLIC KEY BLOCK-----\n")
	for _, rel := range []string{repomdAscRel, repomdKeyRel} {
		resp := g.want(baseOS+rel, http.StatusOK, "", cache.Miss)
		if cc := resp.Header.Get("Cache-Control"); cc != "max-age=300" {
			t.Errorf("%s: Cache-Control %q", rel, cc)
		}
		g.want(baseOS+rel, http.StatusOK, "", cache.Hit)
		if m := g.meta("up", baseOS+rel); m.Kind != store.KindPage {
			t.Errorf("%s: stored as %s", rel, m.Kind)
		}
	}
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Error("a signature file noted the root")
	}
	// A new signature upstream is fetched when its own ttl runs out, and
	// only then.
	u.put(baseOS+repomdAscRel, "-----BEGIN PGP SIGNATURE-----\nnew\n")
	g.want(baseOS+repomdAscRel, http.StatusOK, "-----BEGIN PGP SIGNATURE-----\n", cache.Hit)
	g.clock.advance(6 * time.Minute)
	g.want(baseOS+repomdAscRel, http.StatusOK, "-----BEGIN PGP SIGNATURE-----\nnew\n", cache.Miss)
}

// An index file is served as the immutable object of the checksum the
// served repomd.xml gives (rpm spec §4.3): fetched once, verified, stored
// under its path, served from the store after.
func TestIndexFileResolved(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	resp := g.want(b.primary, http.StatusOK, b.primaryBody, cache.Miss)
	if ct := resp.Header.Get("Content-Type"); ct != "application/gzip" {
		t.Errorf("Content-Type %q", ct)
	}
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Hit)
	g.want(b.others, http.StatusOK, "", cache.Miss)
	if n := u.hitsOf(b.primary); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	if m := g.meta("up", b.primary); m.Kind != store.KindFile || m.Verified != "sha256" || m.SHA256 != b.primarySum {
		t.Errorf("sidecar: kind %s, verified %q, sha256 %s", m.Kind, m.Verified, m.SHA256)
	}
}

// An index file whose bytes are not the ones repomd.xml names fails with
// 502, stores nothing and is counted as a hash mismatch (rpm spec §4.3).
func TestIndexFileMismatch(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	u.put(b.primary, "not the bytes repomd.xml names")
	if !g.refused(b.primary) {
		t.Fatal("an altered index file was served whole")
	}
	if g.held("up", b.primary) {
		t.Error("an altered index file was stored")
	}
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="rocky",upstream="up"}`); len(got) != 1 || strings.HasSuffix(got[0], " 0") {
		t.Errorf("mismatch counter: %v", got)
	}
}

// An index path no noted generation lists is proxied uncached (rpm spec
// §4.3): the client verifies it against its own repomd.xml. So is every
// index path after a start, until repomd.xml is served again.
func TestIndexFileNotListed(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	u.put(baseOS+"repodata/extra.xml.gz", "extra")
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	for range 2 {
		g.want(baseOS+"repodata/extra.xml.gz", http.StatusOK, "extra", cache.Passthrough)
	}
	g.want(baseOS+"repodata/none.xml.gz", http.StatusNotFound, "", "")
	g.restart()
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Passthrough)
	if g.held("up", b.primary) || g.held("up", baseOS+"repodata/extra.xml.gz") {
		t.Errorf("an unlisted index file was stored: %v", g.keys())
	}
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Hit)
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Miss)
}

// A client that fetched the older repomd.xml before a push still gets that
// generation's index files, resolved through its table, which is held
// (rpm spec §4.3): every preset's index files are content-addressed, and
// the upstream keeps the older ones for a while.
func TestIndexFileOfAnOlderGeneration(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.want(baseOS+repomdRel, http.StatusOK, b2.repomd, cache.Miss)
	g.want(b1.primary, http.StatusOK, b1.primaryBody, cache.Miss)
	g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Miss)
	if m := g.meta("up", b1.primary); m.SHA256 != b1.primarySum {
		t.Errorf("the older primary index is stored as %s", m.SHA256)
	}
}

// An upstream that reuses an index file's name, as Amazon Linux names its
// primary.xml.gz, leaves a held copy that is another generation's: the
// file is proxied rather than served from it, with one event per repo
// (rpm spec §11). The held copy is told from the one repomd.xml names by
// every checksum type the format verifies with.
func TestIndexFileNameReused(t *testing.T) {
	for _, algo := range []string{algoSHA256, algoSHA512, algoSHA1} {
		t.Run(algo, func(t *testing.T) { testIndexFileNameReused(t, algo) })
	}
}

func testIndexFileNameReused(t *testing.T, algo string) {
	g := newRig(t, rigOptions{})
	u := g.up()
	d1, d2 := g1(), g2()
	d1.plainNames, d2.plainNames = true, true
	d1.sumType, d2.sumType = algo, algo
	b1 := u.publish(t, d1)
	g.makecache(d1, b1)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, d2)
	if b1.primary != b2.primary {
		t.Fatal("the names differ")
	}
	g.want(baseOS+repomdRel, http.StatusOK, b2.repomd, cache.Miss)
	for range 2 {
		g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Passthrough)
	}
	if ev := g.eventsWith("reuses index file names"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	// Its packages are still verified through the new primary index: the
	// lookup replaces the held copy with the one the new repomd.xml names.
	g.want(pkgPath(d2, helloR2), http.StatusOK, helloR2.body, cache.Miss)
	if m := g.meta("up", b2.primary); m.SHA256 != b2.primarySum {
		t.Errorf("the primary index held is %s", m.SHA256)
	}
	g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Hit)
}

// While the upstream is down, the held repomd.xml is served stale, and so
// are the index and package files the store holds (rpm spec §4.2).
func TestUpstreamDown(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)

	u.setDown(true)
	g.clock.advance(time.Hour)
	g.want(baseOS+repomdRel, http.StatusOK, b.repomd, cache.Stale)
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Hit)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Hit)

	// Nothing held: a 502, which carries no max-age for a cache in front.
	resp, _ := g.get("9/AppStream/x86_64/os/" + repomdRel)
	if resp.StatusCode != http.StatusBadGateway || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("a repomd.xml never held, upstream down: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
	u.setDown(false)
	resp, _ = g.get("9/AppStream/x86_64/os/" + repomdRel)
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Cache-Control") != "" {
		t.Errorf("a repomd.xml the upstream does not have: %d, Cache-Control %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}
}

// The max-age of the anchor is the shortest ttl of the upstreams that may
// answer for it, capped at an hour (rpm spec §4.2).
func TestAnchorMaxAge(t *testing.T) {
	for _, c := range []struct {
		ttl  time.Duration
		want string
	}{{time.Minute, "max-age=60"}, {24 * time.Hour, "max-age=3600"}} {
		g := newRig(t, rigOptions{ttl: c.ttl})
		g.up().publish(t, g1())
		if cc := g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss).Header.Get("Cache-Control"); cc != c.want {
			t.Errorf("ttl %v: %q, want %q", c.ttl, cc, c.want)
		}
	}
}

// A repomd.xml that does not parse, or is larger than 1 MiB, is served as
// the upstream wrote it and is no lookup source, with one event per repo
// and generation (rpm spec §4.2): its index and package files are proxied.
func TestUnreadableRepomd(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	bad := "<repomd><data type=\"primary\">"
	u.put(baseOS+repomdRel, bad)
	for range 2 {
		g.want(baseOS+repomdRel, http.StatusOK, bad, "")
		g.want(b.primary, http.StatusOK, b.primaryBody, cache.Passthrough)
		g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Passthrough)
	}
	if ev := g.eventsWith("could not be read for lookups"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	big := b.repomd + strings.Repeat("<!-- padding -->", maxRepomd/16)
	u.put(baseOS+repomdRel, big)
	g.clock.advance(6 * time.Minute)
	g.want(baseOS+repomdRel, http.StatusOK, big, cache.Miss)
	if ev := g.eventsWith("larger than"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// dnf reads a zchunk index (primary.xml.zck) by ranges only: a range of an
// index file not held is proxied, and a .zck file its repomd.xml lists with
// a size is fetched whole and verified in the background, once, so that the
// next client's ranges are hits (rpm spec §4.3). A range fetches nothing
// more for a file the repomd.xml does not list, for another form than
// zchunk, or for an entry with no size; and the fill reads no more than the
// size, and is not tried again for the same checksum.
func TestIndexFileByRanges(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	zck, gz, nosize, long := "the zchunk primary index", "a gzip other index", "a zchunk index with no size", "short"
	rel := func(typ, body, ext string) string { return "repodata/" + hexSum(body) + "-" + typ + ".xml" + ext }
	x := repomdXML("1",
		dataFile{typ: "primary_zck", href: rel("primary", zck, ".zck"), body: zck},
		dataFile{typ: "other", href: rel("other", gz, ".gz"), body: gz},
		dataFile{typ: "filelists_zck", href: rel("filelists", nosize, ".zck"), body: nosize},
		dataFile{typ: "other_zck", href: rel("other", long, ".zck"), body: long},
	)
	x = strings.Replace(x, fmt.Sprintf("<size>%d</size>", len(nosize)), "", 1)
	u.put(baseOS+repomdRel, x)
	u.put(baseOS+rel("primary", zck, ".zck"), zck)
	u.put(baseOS+rel("other", gz, ".gz"), gz)
	u.put(baseOS+rel("filelists", nosize, ".zck"), nosize)
	u.put(baseOS+rel("other", long, ".zck"), long+" and then a great deal more than repomd.xml gives")
	u.put(baseOS+"repodata/extra.xml.zck", "extra bytes")
	g.want(baseOS+repomdRel, http.StatusOK, x, cache.Miss)

	p := baseOS + rel("primary", zck, ".zck")
	// The fill is held until the first range was answered, so that it
	// cannot commit first and make that range a hit.
	release := u.hold(p)
	resp, body := g.do(http.MethodGet, p, "Range", "bytes=0-9")
	release()
	if resp.StatusCode != http.StatusPartialContent || body != zck[:10] || resp.Header.Get(cache.CacheHeader) != string(cache.Passthrough) {
		t.Fatalf("the first range: %d %s %q", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	eventually(t, "the index to be stored", func() bool { return g.held("up", p) })
	g.settle()
	if m := g.meta("up", p); m.Verified != "sha256" || m.SHA256 != hexSum(zck) {
		t.Errorf("sidecar %+v", m)
	}
	resp, body = g.do(http.MethodGet, p, "Range", "bytes=10-19")
	if resp.StatusCode != http.StatusPartialContent || body != zck[10:20] || resp.Header.Get(cache.CacheHeader) != string(cache.Hit) {
		t.Errorf("the next range: %d %s %q", resp.StatusCode, resp.Header.Get(cache.CacheHeader), body)
	}
	if n := u.hitsOf(p); n != 2 {
		t.Errorf("the index was fetched %d times, want the proxied range and the fill", n)
	}

	// A file longer than its size is refused, not stored, and a range of it
	// again fetches the range alone.
	lp := baseOS + rel("other", long, ".zck")
	for i := range 2 {
		g.do(http.MethodGet, lp, "Range", "bytes=0-1")
		g.settle()
		if i == 0 {
			eventually(t, "the refused fill", func() bool { return len(g.eventsWith("the upstream sent more than the 5 bytes")) == 1 })
		}
	}
	if g.held("up", lp) {
		t.Error("a file longer than its size was stored")
	}
	if n := u.hitsOf(lp); n != 3 {
		t.Errorf("the long file was fetched %d times, want two ranges and one fill", n)
	}

	// Nothing more for an unlisted file, a gzip index or an entry without
	// a size.
	for _, q := range []string{baseOS + "repodata/extra.xml.zck", baseOS + rel("other", gz, ".gz"), baseOS + rel("filelists", nosize, ".zck")} {
		g.do(http.MethodGet, q, "Range", "bytes=0-1")
		g.do(http.MethodGet, q, "Range", "bytes=0-1")
		g.settle()
		if n := u.hitsOf(q); n != 2 || g.held("up", q) {
			t.Errorf("%s: fetched %d times, stored %v: want the two ranges alone", q, n, g.held("up", q))
		}
	}
}

// A zchunk fill that failed is tried again by the first range fetchRetry
// after (rpm spec §4.3), not before; and a .zck file two roots list with
// the same checksum is filled under each root's path.
func TestZchunkFillRetried(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	zck := "the zchunk primary index"
	rel := "repodata/" + hexSum(zck) + "-primary.xml.zck"
	x := repomdXML("1", dataFile{typ: "primary_zck", href: rel, body: zck})
	const other = "9/AppStream/x86_64/os/"
	for _, root := range []string{baseOS, other} {
		u.put(root+repomdRel, x)
		u.put(root+rel, zck)
		g.want(root+repomdRel, http.StatusOK, x, "")
	}
	p := baseOS + rel
	u.setDown(true)
	g.do(http.MethodGet, p, "Range", "bytes=0-9")
	g.settle()
	eventually(t, "the failed fill", func() bool { return u.hitsOf(p) == 2 })
	u.setDown(false)
	g.do(http.MethodGet, p, "Range", "bytes=0-9")
	g.settle()
	if n := u.hitsOf(p); n != 3 || g.held("up", p) {
		t.Fatalf("within fetchRetry: fetched %d times, held %v; want the ranges alone", n, g.held("up", p))
	}
	g.clock.advance(fetchRetry)
	g.do(http.MethodGet, p, "Range", "bytes=0-9")
	eventually(t, "the index to be stored", func() bool { return g.held("up", p) })
	g.settle()
	// The other root's copy of the same file.
	g.do(http.MethodGet, other+rel, "Range", "bytes=0-9")
	eventually(t, "the other root's index to be stored", func() bool { return g.held("up", other+rel) })
	g.settle()
}

// fillSet starts a fill of each key once while it runs or after it
// succeeded, again fetchRetry after it failed, and remembers at most its
// bound of keys, the oldest forgotten first.
func TestFillSet(t *testing.T) {
	c := &clock{t: time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)}
	s := newFillSet(2, c.now)
	for _, k := range []struct {
		key   string
		start bool
	}{{"a", true}, {"a", false}, {"b", true}, {"c", true}, {"b", false}, {"a", true}, {"c", false}, {"b", true}} {
		end, ok := s.start(k.key)
		if ok != k.start {
			t.Errorf("%s: %v, want %v", k.key, ok, k.start)
		}
		if ok {
			end(nil)
		}
	}
	if len(s.fills) != 2 || len(s.order) != 2 {
		t.Errorf("%d keys remembered", len(s.fills))
	}
	end, _ := s.start("x")
	end(errors.New("upstream down"))
	if _, ok := s.start("x"); ok {
		t.Error("a failed fill started again at once")
	}
	c.advance(fetchRetry)
	end, ok := s.start("x")
	if !ok {
		t.Fatal("a failed fill not started again after fetchRetry")
	}
	if _, ok := s.start("x"); ok {
		t.Error("a fill started again while it runs")
	}
	end(nil)
	c.advance(fetchRetry)
	if _, ok := s.start("x"); ok {
		t.Error("a fill started again after it succeeded")
	}
}
```

Create `internal/format/rpm/lookup_test.go`:

```go
package rpm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// A package file listed in the primary index of a served repomd.xml is
// fetched once, verified against its checksum (rpm spec §4.4), stored under
// its path, and served from the store after, with HEAD and ranges.
func TestPackageVerifiedAndStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	p := pkgPath(g1(), helloR1)

	g.want(p, http.StatusOK, helloR1.body, cache.Miss)
	g.want(p, http.StatusOK, helloR1.body, cache.Hit)
	if n := u.hitsOf(p); n != 1 {
		t.Errorf("the upstream was asked %d times", n)
	}
	m := g.meta("up", p)
	if m.Verified != "sha256" || m.Name != "km-hello" || m.Size != int64(len(helloR1.body)) || m.ContentType != "application/x-rpm" {
		t.Errorf("sidecar: verified %q, name %q, size %d, type %q", m.Verified, m.Name, m.Size, m.ContentType)
	}
	resp, got := g.do(http.MethodHead, p)
	if resp.StatusCode != http.StatusOK || got != "" || resp.ContentLength != int64(len(helloR1.body)) {
		t.Errorf("HEAD: %d, %d bytes", resp.StatusCode, resp.ContentLength)
	}
	resp, got = g.do(http.MethodGet, p, "Range", "bytes=0-1")
	if resp.StatusCode != http.StatusPartialContent || got != helloR1.body[:2] {
		t.Errorf("range: %d %q", resp.StatusCode, got)
	}
}

// Every compression the presets use for their primary index (rpm spec
// §4.4 step 2), and a source package.
func TestPackageThroughEveryCompression(t *testing.T) {
	src := rpmPkg{name: "km-hello", version: "1.0", release: "1.el9", arch: "src", body: "source"}
	for _, how := range []string{"gz", "xz", "zst"} {
		g := newRig(t, rigOptions{})
		d := g1()
		d.comp, d.pkgs = how, append(d.pkgs, src)
		b := g.up().publish(t, d)
		g.makecache(d, b)
		for _, p := range []rpmPkg{helloR1, src} {
			g.want(pkgPath(d, p), http.StatusOK, p.body, cache.Miss)
		}
	}
}

// dnf asks for the primary index right after repomd.xml, whose fill
// commits after its last byte went to the client: the index's lookup waits
// for that fill and resolves the index through it, rather than proxy it
// (rpm spec §4.4 step 4, apk spec §12).
func TestIndexWhileItsRepomdIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	idx := make(chan *http.Response, 1)
	go func() {
		resp, _ := g.get(b.primary)
		idx <- resp
	}()
	select {
	case resp := <-idx:
		t.Fatalf("the index was answered (%s) before its repomd.xml was stored", resp.Header.Get(cache.CacheHeader))
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("repomd.xml: %d", code)
	}
	if resp := <-idx; resp.StatusCode != http.StatusOK || resp.Header.Get(cache.CacheHeader) != string(cache.Miss) {
		t.Fatalf("the index: %d %s, want a verified miss", resp.StatusCode, resp.Header.Get(cache.CacheHeader))
	}
}

// After a push, the revalidation of repomd.xml fills the new generation over
// the copy the store holds, and commits after its last byte went to dnf,
// which asks for the new primary index at once: the index's lookup waits for
// that fill too, rather than read the old copy, which does not list the new
// index, and proxy it (rpm spec §4.3; the client matrix's rpm-push row met
// it as an index fetched twice).
func TestIndexWhileItsRepomdIsRevalidated(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.makecache(g1(), b1)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	h := &repoHandler{f: g.fmt, repo: g.repo}
	type found struct {
		e  dataEntry
		ok bool
	}
	got := make(chan found, 1)
	go func() {
		_, e, ok := h.indexEntry(ctx, classify(b2.primary))
		got <- found{e, ok}
	}()
	select {
	case f := <-got:
		t.Fatalf("the index was looked up (%v) before the new repomd.xml was stored", f.ok)
	case <-time.After(100 * time.Millisecond):
	}
	release()
	if code := <-done; code != http.StatusOK {
		t.Fatalf("repomd.xml: %d", code)
	}
	if f := <-got; !f.ok || f.e.sum.hex != b2.primarySum {
		t.Fatalf("the new primary index was not found: %v %+v", f.ok, f.e)
	}
	g.want(b2.primary, http.StatusOK, b2.primaryBody, cache.Miss)
	if n := u.hitsOf(b2.primary); n != 1 {
		t.Errorf("the new primary index was fetched %d times", n)
	}
}

// A lookup that leaves while it waits for repomd.xml's fill is not a
// missing repomd.xml: the root keeps its mark (rpm spec §4.4 step 4).
func TestLookupLeavesWhileRepomdIsStored(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	h := &repoHandler{f: g.fmt, repo: g.repo}
	cctx, cancel := context.WithCancel(ctx)
	found := make(chan bool, 1)
	settled := make(chan struct{}, 1)
	old := testHookSettleWait
	// The send is non-blocking (final review M6): if storedRepomd enters
	// Settle more than once before the test reads, a full channel must
	// never hang the lookup goroutine, for example through readRepomd's
	// uncancelable context in the out-of-root scan.
	testHookSettleWait = func(root string) {
		select {
		case settled <- struct{}{}:
		default:
		}
	}
	defer func() { testHookSettleWait = old }()
	go func() {
		_, ok := h.lookup(cctx, classify(pkgPath(g1(), helloR1)))
		found <- ok
	}()
	eventually(t, "the lookup to enter Settle", func() bool {
		select {
		case <-settled:
			return true
		default:
			return false
		}
	})
	cancel()
	if <-found {
		t.Fatal("a lookup that left found a match")
	}
	if !g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Fatal("a lookup that left dropped the root")
	}
	release()
	<-done
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// repomd.xml's fill may commit and end between a lookup's look at the store
// and its Settle, which then has nothing to wait for: the lookup looks at
// the store again and finds the copy (apk spec §12).
func TestRepomdCommittedBeforeSettle(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	release := u.stall(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the repomd.xml fill", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 1 })
	id := g.id("up", baseOS+repomdRel)
	g.hooks.mu.Lock()
	g.hooks.onMiss = func(missed store.ID) {
		if missed != id {
			t.Errorf("the lookup missed %v first", missed)
		}
		release()
		eventually(t, "the fill to end", func() bool { return g.eng.Status().Repos[0].DownloadsInFlight == 0 })
	}
	g.hooks.mu.Unlock()
	h := &repoHandler{f: g.fmt, repo: g.repo}
	up, e, ok := h.indexEntry(context.WithValue(ctx, hookKey{}, true), classify(b.primary))
	if !ok || up.Name != "up" || e.sum.hex != b.primarySum {
		t.Fatalf("the lookup found no entry: %v %+v", ok, e)
	}
	if code := <-done; code != http.StatusOK {
		t.Fatalf("repomd.xml: %d", code)
	}
}

// A client whose metadata cache is still fresh asks for packages without
// asking for the primary index again: the lookup reads it from the store,
// or fetches and verifies it through the engine when the store does not
// hold it (rpm spec §4.4 step 2).
func TestPackageFetchesItsPrimaryIndex(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
	if m := g.meta("up", b.primary); m.Verified != "sha256" || m.SHA256 != b.primarySum {
		t.Errorf("the primary index: %+v", m)
	}
	g.want(b.primary, http.StatusOK, b.primaryBody, cache.Hit)
	if n := u.hitsOf(b.primary); n != 1 {
		t.Errorf("the primary index was fetched %d times", n)
	}
}

// A package file altered upstream fails its checksum: 502, nothing stored,
// the mismatch counted and recorded (rpm spec §4.4 step 5, acceptance 2),
// and the good copy, once fetched, keeps serving.
func TestPackageMismatch(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	p := pkgPath(g1(), helloR1)
	tampered := []byte(helloR1.body)
	tampered[3] ^= 1 // a byte flipped, the size kept
	u.put(p, string(tampered))

	if !g.refused(p) {
		t.Fatal("a tampered package was served whole")
	}
	if g.held("up", p) {
		t.Error("a tampered package was stored")
	}
	if got := g.metric(`kissmirror_hash_mismatch_total{repo="rocky",upstream="up"}`); len(got) != 1 || strings.HasSuffix(got[0], " 0") {
		t.Errorf("mismatch counter: %v", got)
	}
	if ev := g.eventsWith("hash mismatch on " + p); len(ev) == 0 {
		t.Errorf("events: %v", g.events.Recent())
	}
	u.put(p, helloR1.body)
	g.want(p, http.StatusOK, helloR1.body, cache.Miss)
	u.put(p, string(tampered))
	g.want(p, http.StatusOK, helloR1.body, cache.Hit)
}

// The generations served are candidates newest first (rpm spec §4.4 step
// 1): an entry of the newest is the one used, and a package only an older
// generation lists is still found through that generation's primary table,
// held since a lookup read it before the push (rpm-push, §8.2).
func TestGenerations(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	// g1 lists km-data with a wrong checksum; g2 lists it right. Newest
	// first means the fetch is verified against g2's entry.
	bad := dataPkg
	bad.body = "not the published bytes"
	d1 := g1()
	d1.pkgs = []rpmPkg{helloR1, bad}
	b1 := u.publish(t, d1)
	u.put(pkgPath(d1, dataPkg), dataPkg.body)
	g.makecache(d1, b1)
	// A miss reads g1's primary index while g1 is the newest generation.
	g.do(http.MethodGet, baseOS+"Packages/z/made-up-1-1.x86_64.rpm")

	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2()) // adds release 2, drops release 1 from the index; the file stays
	g.makecache(g2(), b2)

	g.want(pkgPath(g2(), dataPkg), http.StatusOK, dataPkg.body, cache.Miss)
	g.want(pkgPath(g2(), helloR2), http.StatusOK, helloR2.body, cache.Miss)
	// Release 1 is in g1 only: a client that ran makecache before the push
	// still installs it, cached.
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
	if got := g.generations("up", baseOS); len(got) != 2 {
		t.Errorf("generations %v", got)
	}
}

// evictPrimaries drops every primary table from the LRU, as its pressure
// does.
func evictPrimaries(g *rig) {
	l := g.fmt.lookups
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, el := range l.items {
		if strings.HasPrefix(k, "primary\x00") {
			l.used -= el.Value.(*lookupEntry).cost
			l.order.Remove(el)
			delete(l.items, k)
		}
	}
}

// An older generation is a lookup source only through the primary table
// the LRU holds (rpm spec §4.4 step 4): once that table left, a miss
// neither parses its primary index again nor fetches it, however many
// generations the root has, so that made-up package paths cost no parse
// and no upstream request per generation. The newest generation's index
// is still read on demand; a fetch of it that fails is remembered, and
// tried again only after fetchRetry.
func TestOlderGenerationsHeldTablesOnly(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.makecache(g1(), b1)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.makecache(g2(), b2)
	g.want(pkgPath(g2(), helloR2), http.StatusOK, "", cache.Miss)
	k1 := primaryKey(baseOS, checksum{algoSHA256, b1.primarySum})
	if _, ok := g.fmt.lookups.peek(k1); !ok {
		t.Fatal("g1's primary table is not held")
	}
	// g1's table held: a package only g1 lists is found through it.
	if err := g.eng.Delete(ctx, g.id("up", pkgPath(g1(), helloR1))); err != nil {
		t.Fatal(err)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)

	// Its table evicted, g1's primary index, still stored, is not parsed.
	evictPrimaries(g)
	g.do(http.MethodGet, baseOS+"Packages/z/made-up-1-1.x86_64.rpm")
	if _, ok := g.fmt.lookups.peek(k1); ok {
		t.Fatal("a miss parsed the older generation's primary index again")
	}

	// g1's primary index gone from the store and the upstream.
	u.remove(b1.primary)
	if err := g.eng.Delete(ctx, g.id("up", b1.primary)); err != nil {
		t.Fatal(err)
	}
	before := u.hitsOf(b1.primary)
	for i := range 5 {
		evictPrimaries(g)
		g.do(http.MethodGet, baseOS+"Packages/z/made-up-"+string(rune('a'+i))+"-1-1.x86_64.rpm")
	}
	if n := u.hitsOf(b1.primary) - before; n != 0 {
		t.Errorf("the older generation's primary index was asked of the upstream %d times", n)
	}
	// Its table not held, a package only g1 lists is proxied.
	if err := g.eng.Delete(ctx, g.id("up", pkgPath(g1(), helloR1))); err != nil {
		t.Fatal(err)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Passthrough)

	// The newest generation's primary index gone too: fetched once, the
	// failure remembered, fetched again after fetchRetry.
	u.remove(b2.primary)
	if err := g.eng.Delete(ctx, g.id("up", b2.primary)); err != nil {
		t.Fatal(err)
	}
	before = u.hitsOf(b2.primary)
	for i := range 5 {
		evictPrimaries(g)
		g.do(http.MethodGet, baseOS+"Packages/z/made-up-"+string(rune('a'+i))+"-1-1.x86_64.rpm")
	}
	if n := u.hitsOf(b2.primary) - before; n != 1 {
		t.Errorf("the newest primary index was asked of the upstream %d times for 5 misses", n)
	}
	g.clock.advance(fetchRetry + time.Second)
	g.do(http.MethodGet, baseOS+"Packages/z/made-up-z-1-1.x86_64.rpm")
	if n := u.hitsOf(b2.primary) - before; n != 2 {
		t.Errorf("after fetchRetry, the newest primary index was asked of the upstream %d times", n)
	}
}

// At most maxParses primary indexes are parsed at once, format-wide (rpm
// spec §4.4 step 3): misses on many roots whose tables are not held, the
// shape of an anonymous flood, use that many cores and tables' memory
// whatever their number, and the others wait for a slot.
func TestParsesBounded(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	var primaries []string
	var primarySum string
	for i := range 8 {
		d := g1()
		d.root = fmt.Sprintf("9/R%d/x86_64/os/", i)
		b := u.publish(t, d)
		g.makecache(d, b)
		primaries, primarySum = append(primaries, b.primary), b.primarySum
	}
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	g.fmt.lookups.wait = time.Minute // every lookup gets a slot, however loaded the machine
	release := g.hooks.slowReads(primaries...)
	defer release()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			g.do(http.MethodGet, fmt.Sprintf("9/R%d/x86_64/os/Packages/z/made-up-1-1.x86_64.rpm", i))
		})
	}
	eventually(t, "two parses to start", func() bool { return g.hooks.reading.Load() >= maxParses })
	if n := g.hooks.peakRd.Load(); n > maxParses {
		t.Errorf("%d primary indexes parsed at once", n)
	}
	release()
	wg.Wait()
	if n := g.hooks.peakRd.Load(); n > maxParses {
		t.Errorf("%d primary indexes parsed at once", n)
	}
	for i := range 8 {
		root := fmt.Sprintf("9/R%d/x86_64/os/", i)
		if _, ok := g.fmt.lookups.peek(primaryKey(root, checksum{algoSHA256, primarySum})); !ok {
			t.Errorf("the primary table of %s is not held", root)
		}
	}
}

// A lookup waiting for a parse slot leaves with its request (rpm spec
// §4.4 step 3): nothing is remembered of the index, which the next request
// reads, and a request that got no slot is never answered with an error.
func TestParseSlotLeftWithTheRequest(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	for range maxParses {
		g.fmt.lookups.parses <- struct{}{}
	}
	c, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(c, http.MethodGet, g.front.URL+"/rocky/"+pkgPath(g1(), helloR1), nil)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
		t.Fatalf("answered %d while every parse slot was taken", resp.StatusCode)
	}
	eventually(t, "the request to leave", func() bool { return g.active.Load() == 0 })
	for range maxParses {
		<-g.fmt.lookups.parses
	}
	k := primaryKey(baseOS, checksum{algoSHA256, b.primarySum})
	if g.fmt.lookups.remembered(k) {
		t.Error("a lookup that left is remembered as a failure")
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
	if ev := g.eventsWith("could not be read"); len(ev) != 0 {
		t.Errorf("events: %v", ev)
	}
}

// The wait for a parse slot is bounded (rpm spec §4.4 step 3): a request
// that gets none within it is proxied, although its client is still there,
// and nothing is remembered of the index, which the next request reads.
func TestParseSlotWaitBounded(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.fmt.lookups.wait = 200 * time.Millisecond
	free := g.takeParseSlots()
	defer free()
	done := make(chan string, 1)
	go func() {
		resp, got := g.get(pkgPath(g1(), helloR1))
		done <- fmt.Sprintf("%d %s %s", resp.StatusCode, resp.Header.Get(cache.CacheHeader), got)
	}()
	select {
	case r := <-done:
		if want := fmt.Sprintf("200 %s %s", cache.Passthrough, helloR1.body); r != want {
			t.Errorf("answered %q, want %q", r, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting for a parse slot 10 s in, with a bound of 200 ms")
	}
	free()
	if g.fmt.lookups.remembered(primaryKey(baseOS, checksum{algoSHA256, b.primarySum})) {
		t.Error("a lookup that got no slot is remembered as a failure")
	}
	if ev := g.eventsWith("could not be read"); len(ev) != 0 {
		t.Errorf("events: %v", ev)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// A lookup waiting for a parse slot holds no open file (rpm spec §4.4
// step 3): the primary index is fetched and verified first, then closed,
// and opened again once the slot is taken.
func TestParseSlotWaiterHoldsNoFile(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.hooks.count(b.primary)
	g.fmt.lookups.wait = time.Minute
	free := g.takeParseSlots()
	defer free()
	done := make(chan string, 1)
	go func() {
		resp, _ := g.do(http.MethodGet, pkgPath(g1(), helloR1))
		done <- resp.Header.Get("X-KissMirror-Cache")
	}()
	eventually(t, "the primary index to be opened and closed", func() bool { return g.hooks.closed.Load() >= 1 })
	if n := g.hooks.live.Load(); n != 0 {
		t.Errorf("%d primary index files open while the lookup waits for a slot", n)
	}
	select {
	case r := <-done:
		t.Fatalf("answered %q while every parse slot was taken", r)
	default:
	}
	free()
	if r := <-done; r != string(cache.Miss) {
		t.Errorf("answered %q, want a miss", r)
	}
	if n := g.hooks.live.Load(); n != 0 {
		t.Errorf("%d primary index files left open", n)
	}
}

// A primary index whose location is not an index file under its root (rpm
// spec §4.4 step 2), such as the repomd.xml itself, a package or the index
// of a root below, is no
// lookup source: nothing is opened, fetched or deleted under that path,
// the packages are proxied, and one event per repo says so.
func TestPrimaryHrefNotAnIndex(t *testing.T) {
	for _, href := range []string{repomdRel, "Packages/k/" + helloR1.file(), "sub/repodata/p.xml.gz"} {
		t.Run(href, func(t *testing.T) {
			g := newRig(t, rigOptions{})
			u := g.up()
			u.publish(t, g1())
			target := path.Join(baseOS, href)
			u.put(baseOS+repomdRel, repomdXML("1", dataFile{typ: "primary", href: href, body: "not the primary index"}))
			g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
			before := u.hitsOf(target)
			for i := range 3 {
				g.want(fmt.Sprintf("%sPackages/z/made-up-%d-1-1.x86_64.rpm", baseOS, i), http.StatusNotFound, "", "")
			}
			if !g.held("up", baseOS+repomdRel) {
				t.Error("the stored repomd.xml was deleted")
			}
			if n := u.hitsOf(target) - before; n != 0 {
				t.Errorf("%s was asked of the upstream %d times", target, n)
			}
			if ev := g.eventsWith("not an index file"); len(ev) != 1 {
				t.Errorf("events: %v", g.events.Recent())
			}
		})
	}
}

// A generation whose repomd.xml table has left the LRU, and whose bytes the
// store no longer holds, cannot be read any more (rpm spec §4.4 step 4): it
// is forgotten, and a file only it lists is proxied, uncached.
func TestGenerationGone(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b1 := u.publish(t, g1())
	g.makecache(g1(), b1)
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.makecache(g2(), b2)
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache)) // every table evicted
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Passthrough)
	if g.held("up", pkgPath(g1(), helloR1)) {
		t.Error("stored without an index to verify it through")
	}
	if got := g.generations("up", baseOS); len(got) != 1 || got[0] != hexSum(b2.repomd) {
		t.Errorf("generations %v", got)
	}
}

// The upstream whose repomd.xml lists a file is the one it is fetched from
// (rpm spec §4.4 step 5), over the upstreams in order: a repomd.xml the
// first upstream does not have is served by the next, and so are the files
// it lists. The mark made before the serve is taken back for the upstream
// that did not serve it.
func TestUpstreamOfTheListingRepomd(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	arm := g1()
	arm.root = "9/BaseOS/aarch64/os/"
	ba := a.publish(t, arm)
	bb := b.publish(t, g1())
	g.makecache(g1(), bb) // a answers 404, b serves it
	g.makecache(arm, ba)  // a serves it
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "a", root: baseOS}) || !g.fmt.gens.known(genKey{repo: "rocky", upstream: "b", root: baseOS}) {
		t.Error("the root is marked under the wrong upstream")
	}
	for _, c := range []struct {
		d repoTree
		n string
	}{{g1(), "b"}, {arm, "a"}} {
		p := pkgPath(c.d, helloR1)
		g.want(p, http.StatusOK, helloR1.body, cache.Miss)
		if !g.held(c.n, p) || !g.held(c.n, c.d.root+repomdRel) {
			t.Errorf("%s is not stored under %s: %v", p, c.n, g.keys())
		}
	}
	if a.hitsOf(pkgPath(g1(), helloR1)) != 0 || b.hitsOf(pkgPath(arm, helloR1)) != 0 {
		t.Error("an upstream was asked for a file its repomd.xml does not list")
	}
}

// A mark made before repomd.xml's serve is taken back when another upstream
// served it, even when a lookup meanwhile noted a generation under the
// mark (apk spec §12): a copy the store kept for the first upstream from
// before a restart is not a lookup source for a repomd.xml the second one
// served.
func TestMarkTakenBackAfterALookup(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"a", "b"}})
	a, b := g.up("a"), g.up("b")
	old := a.publish(t, g1())
	g.makecache(g1(), old)
	g.restart()
	a.remove(baseOS + repomdRel) // a answers 404 now, b serves repomd.xml
	b.publish(t, g2())
	g.clock.advance(10 * time.Minute)
	release := a.hold(baseOS + repomdRel)
	defer release()
	done := make(chan int, 1)
	go func() {
		resp, _ := g.get(baseOS + repomdRel)
		done <- resp.StatusCode
	}()
	eventually(t, "the revalidation of a's copy", func() bool { return a.hitsOf(baseOS+repomdRel) == 2 })
	h := &repoHandler{f: g.fmt, repo: g.repo}
	h.lookup(ctx, classify(pkgPath(g1(), helloR1)))
	if !slices.Contains(g.fmt.gens.of(genKey{repo: "rocky", upstream: "a", root: baseOS}), hexSum(old.repomd)) {
		t.Fatal("the lookup did not note a's stored copy")
	}
	release()
	code := <-done
	if out := g.recorded(baseOS + repomdRel); code != http.StatusOK || out[len(out)-1].Upstream != "b" {
		t.Fatalf("repomd.xml: %d %v", code, out)
	}
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "a", root: baseOS}) {
		t.Error("a is still a lookup source of a repomd.xml b served")
	}
	if got := g.fmt.gens.inRoot(baseOS); slices.Contains(got, hexSum(old.repomd)) {
		t.Errorf("the root's generations hold a's stale copy: %v", got)
	}
}

// A mark never evicts a root the registry knows (rpm spec §4.2): with the
// repo's roots all taken, requests for repomd.xml files that do not exist
// leave every root known, and one actually served is noted after its serve.
func TestMarkNeverEvicts(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	for i := range maxRoots {
		g.fmt.gens.note(genKey{repo: "rocky", upstream: "up", root: fmt.Sprintf("r%d/", i)}, fmt.Sprint(i))
	}
	// Another repo's roots count for that repo only.
	g.fmt.gens.note(genKey{repo: "other", upstream: "up", root: "x/"}, "x")
	for i := range 10 {
		g.want(fmt.Sprintf("made-up/%d/", i)+repomdRel, http.StatusNotFound, "", "")
	}
	for i := range maxRoots {
		if !g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: fmt.Sprintf("r%d/", i)}) {
			t.Fatalf("r%d/ was forgotten for a repomd.xml that does not exist", i)
		}
	}
	g.makecache(g1(), b)
	if !g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) || g.fmt.gens.perRepo["rocky"] != maxRoots ||
		!g.fmt.gens.known(genKey{repo: "other", upstream: "up", root: "x/"}) {
		t.Errorf("a repomd.xml served with the registry full: %d roots", g.fmt.gens.perRepo["rocky"])
	}
}

// A file no primary index the mirror served lists is proxied from the first
// upstream, not stored, with one event per repo per start naming the first
// such file (rpm spec §4.4 step 6).
func TestUnlistedProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	extra := rpmPkg{name: "km-extra", version: "1", release: "1", arch: "noarch", body: "extra"}
	second := rpmPkg{name: "km-extra2", version: "1", release: "1", arch: "noarch", body: "extra2"}
	d := g1()
	d.unlisted = []rpmPkg{extra, second}
	b := u.publish(t, d)
	p := pkgPath(d, helloR1)

	// Before any makecache through the mirror: the first unlisted file, so
	// it is the one the event names.
	g.want(p, http.StatusOK, helloR1.body, cache.Passthrough)
	g.makecache(d, b)
	for range 2 {
		g.want(pkgPath(d, extra), http.StatusOK, extra.body, cache.Passthrough)
	}
	g.want(pkgPath(d, second), http.StatusOK, second.body, cache.Passthrough)
	if g.held("up", pkgPath(d, extra)) {
		t.Error("an unlisted file was stored")
	}
	if ev := g.eventsWith("is listed in no primary index"); len(ev) != 1 || !strings.Contains(ev[0], p) {
		t.Errorf("events: %v", ev)
	}
	// After a restart, the registry is empty until the next makecache: a
	// miss is proxied, a hit served as ever.
	g.want(p, http.StatusOK, "", cache.Miss)
	g.restart()
	g.want(p, http.StatusOK, "", cache.Hit)
	g.want(pkgPath(d, dataPkg), http.StatusOK, "", cache.Passthrough)
	g.makecache(d, b)
	g.want(pkgPath(d, dataPkg), http.StatusOK, "", cache.Miss)
}

// A package the table left out (a checksum type the format does not verify
// with) is proxied, with one event per repo and index (rpm spec §4.4 step
// 2).
func TestLeftOutEntryProxied(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	legacy := rpmPkg{name: "km-legacy", version: "0.1", release: "1", arch: "noarch", body: "legacy"}
	u.publish(t, g1())
	u.put(pkgPath(g1(), legacy), legacy.body)
	extra := `<package type="rpm"><name>km-legacy</name><checksum type="md5">` + strings.Repeat("0", 32) + `</checksum><location href="` + defaultHref(legacy) + `"/></package>`
	primary := compress(t, primaryXML(primaryOpts{extra: extra}, helloR1, dataPkg), "gz")
	pn := "repodata/" + hexSum(primary) + "-primary.xml.gz"
	u.put(baseOS+pn, primary)
	u.put(baseOS+repomdRel, repomdXML("1", dataFile{typ: "primary", href: pn, body: primary}))
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	for range 2 {
		g.want(pkgPath(g1(), legacy), http.StatusOK, legacy.body, cache.Passthrough)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
	if ev := g.eventsWith("lists 1 packages with no checksum"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// A repomd.xml the store no longer holds (evicted by cleanup, purged) drops
// its root as a candidate (rpm spec §4.4 step 4): the files it listed are
// proxied until a client runs makecache again.
func TestRepomdEvictedDropped(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	b := u.publish(t, g1())
	g.makecache(g1(), b)
	g.want(pkgPath(g1(), dataPkg), http.StatusOK, "", cache.Miss)
	if err := g.eng.Delete(ctx, g.id("up", baseOS+repomdRel)); err != nil {
		t.Fatal(err)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Passthrough)
	if g.fmt.gens.known(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Error("the root is still a candidate")
	}
	g.makecache(g1(), b)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
}

// Roots are candidates longest first (rpm spec §4.4 step 1): a repository
// nested in another's tree is the one its packages are verified through.
func TestRootsLongestFirst(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	inner := repoTree{root: "9/", pkgs: []rpmPkg{helloR1}}
	outer := repoTree{root: "", href: func(p rpmPkg) string { return "9/" + defaultHref(p) }, pkgs: []rpmPkg{{name: helloR1.name, version: helloR1.version, release: helloR1.release, arch: helloR1.arch, body: "the outer bytes"}}}
	bo := u.publish(t, outer)
	bi := u.publish(t, inner) // the inner package's bytes are the ones upstream
	g.makecache(outer, bo)
	g.makecache(inner, bi)
	g.want(pkgPath(inner, helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// Amazon Linux's packages are not below their root: its primary index names
// them ../../../../blobstore/<sha>/<file>. A root qualifies when its table
// lists the path, scanned in the order of the roots' last serve, and at
// most one root whose tables are not held is read per request (rpm spec
// §4.4 step 1).
func TestAmazonOutOfRoot(t *testing.T) {
	const guid1 = "al2023/core/guids/aaaa/x86_64/"
	const guid2 = "al2023/core/guids/bbbb/x86_64/"
	blob := func(p rpmPkg) string { return "../../../../blobstore/" + p.sha256() + "/" + p.file() }
	blobPath := func(p rpmPkg) string { return "al2023/blobstore/" + p.sha256() + "/" + p.file() }
	g := newRig(t, rigOptions{})
	u := g.up()
	older := rpmPkg{name: "km-old", version: "1", release: "1.amzn2023", arch: "x86_64", body: "old"}
	d1 := repoTree{root: guid1, pkgs: []rpmPkg{older}, href: blob, plainNames: true}
	d2 := repoTree{root: guid2, pkgs: []rpmPkg{helloR1, dataPkg}, href: blob, plainNames: true}
	b1, b2 := u.publish(t, d1), u.publish(t, d2)
	g.makecache(d1, b1)
	g.makecache(d2, b2)
	g.want(blobPath(helloR1), http.StatusOK, helloR1.body, cache.Miss)
	g.want(blobPath(helloR1), http.StatusOK, helloR1.body, cache.Hit)
	if m := g.meta("up", blobPath(helloR1)); m.Verified != "sha256" || m.Name != "km-hello" {
		t.Errorf("sidecar %+v", m)
	}
	// A package of the root served before: its tables are held, found too.
	g.want(blobPath(older), http.StatusOK, older.body, cache.Miss)

	// With no table held, one root is read per request: the one served
	// last first.
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	g.want(blobPath(older), http.StatusOK, older.body, cache.Hit)
	g.want(blobPath(dataPkg), http.StatusOK, dataPkg.body, cache.Miss)
	if _, ok := g.fmt.lookups.peek(primaryKey(guid1, checksum{algoSHA256, hexSum(b1.primaryBody)})); ok {
		t.Error("a second root was read in the same request")
	}
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	unknown := "al2023/blobstore/" + hexSum("x") + "/km-none-1-1.x86_64.rpm"
	u.put(unknown, "none")
	g.want(unknown, http.StatusOK, "none", cache.Passthrough) // reads guid2's tables
	g.want(unknown, http.StatusOK, "none", cache.Passthrough) // reads guid1's
	g.want(unknown, http.StatusOK, "none", cache.Passthrough) // reads nothing
	if n := u.hitsOf(b1.primary) + u.hitsOf(b2.primary); n != 2 {
		t.Errorf("the primary indexes were fetched %d times", n)
	}
}

// A root whose table lists nothing outside it, as every preset's but Amazon
// Linux's, is not looked in by the out-of-root scan (rpm spec §4.4 step 1):
// made-up package paths do not parse the repo's primary indexes one by one
// once each was read.
func TestOutOfRootScanSkipsInsideRoots(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	arm := g1()
	arm.root = "9/BaseOS/aarch64/os/"
	for _, d := range []repoTree{g1(), arm} {
		g.makecache(d, u.publish(t, d))
		g.want(pkgPath(d, helloR1), http.StatusOK, "", cache.Miss)
	}
	for _, root := range []string{baseOS, arm.root} {
		if !g.fmt.gens.inside(genKey{repo: "rocky", upstream: "up", root: root}) {
			t.Errorf("%s is not known to list nothing outside it", root)
		}
	}
	g.fmt.lookups = newLookups(int64(config.DefaultRPMIndexCache))
	u.put("made-up/km-x-1-1.noarch.rpm", "x")
	for range 3 {
		g.want("made-up/km-x-1-1.noarch.rpm", http.StatusOK, "x", cache.Passthrough)
	}
	for _, root := range []string{baseOS, arm.root} {
		if _, ok := g.fmt.lookups.peek(repomdKey(g.generations("up", root)[0])); ok {
			t.Errorf("the scan read the tables of %s", root)
		}
	}
	// A new generation is not known until its table is read.
	g.clock.advance(6 * time.Minute)
	b2 := u.publish(t, g2())
	g.want(baseOS+repomdRel, http.StatusOK, b2.repomd, cache.Miss)
	if g.fmt.gens.inside(genKey{repo: "rocky", upstream: "up", root: baseOS}) {
		t.Error("a new generation kept the flag of the one before")
	}
}

// The LRU is bounded by rpm.index_cache (rpm spec §4.4 step 3): past it,
// the table used longest ago goes, and a table larger than the whole bound
// is used and not kept, remembered as oversize with one warning.
func TestLookupLRU(t *testing.T) {
	var one int64
	{
		b := newRig(t, rigOptions{}).up().publish(t, g1())
		_, cost, _, err := parsePrimary(strings.NewReader(b.primaryBody), baseOS, int64(len(b.primary)), 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		one = cost
	}
	d1, d2 := g1(), g1()
	d2.root = "9/BaseOS/aarch64/os/"
	for i := range d2.pkgs {
		d2.pkgs[i].arch, d2.pkgs[i].body = "aarch64", d2.pkgs[i].body+" arm"
	}
	g := newRig(t, rigOptions{indexCache: config.Size(one*2 + one/2)})
	u := g.up()
	b1, b2 := u.publish(t, d1), u.publish(t, d2)
	g.makecache(d1, b1)
	g.makecache(d2, b2)
	k1, k2 := primaryKey(d1.root, checksum{algoSHA256, b1.primarySum}), primaryKey(d2.root, checksum{algoSHA256, b2.primarySum})
	g.want(pkgPath(d1, helloR1), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(k1); !ok {
		t.Fatal("the first table is not held")
	}
	g.want(pkgPath(d2, d2.pkgs[0]), http.StatusOK, "", cache.Miss)
	if _, ok := g.fmt.lookups.peek(k1); ok {
		t.Error("the table used longest ago is still held past the bound")
	}
	if _, ok := g.fmt.lookups.peek(k2); !ok {
		t.Error("the newest table is not held")
	}
	// Evicted from the LRU, a table is read again from the store.
	g.want(pkgPath(d1, dataPkg), http.StatusOK, "", cache.Miss)

	// A primary index of many packages, whose table is larger than the
	// LRU, which its repomd.xml's table fits in.
	many := g1()
	for i := range 40 {
		many.pkgs = append(many.pkgs, rpmPkg{name: fmt.Sprintf("km-many%d", i), version: "1", release: "1", arch: "noarch", body: fmt.Sprint(i)})
	}
	small := newRig(t, rigOptions{indexCache: config.Size(one * 2)})
	bs := small.up().publish(t, many)
	small.makecache(many, bs)
	small.want(pkgPath(many, helloR1), http.StatusOK, "", cache.Miss)
	small.want(pkgPath(many, dataPkg), http.StatusOK, "", cache.Passthrough)
	k1 = primaryKey(many.root, checksum{algoSHA256, bs.primarySum})
	if _, ok := small.fmt.lookups.peek(k1); ok || !small.fmt.lookups.isOversize(k1) {
		t.Error("a table larger than the whole LRU is kept, or not remembered")
	}
	if ev := small.eventsWith("larger than rpm.index_cache"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
}

// A primary index that does not parse is remembered by its checksum (rpm
// spec §4.4 step 3): each package miss is proxied without inflating it
// again. A failure that is not the bytes' (a store that could not read the
// copy) is not remembered, and a later lookup reads the copy again.
func TestUnreadablePrimaryRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	u := g.up()
	u.publish(t, g1())
	bad := compress(t, "<metadata><package>", "gz")
	pn := "repodata/" + hexSum(bad) + "-primary.xml.gz"
	u.put(baseOS+pn, bad)
	u.put(baseOS+repomdRel, repomdXML("1", dataFile{typ: "primary", href: pn, body: bad}))
	g.want(baseOS+repomdRel, http.StatusOK, "", cache.Miss)
	for range 3 {
		g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Passthrough)
	}
	if ev := g.eventsWith("could not be read for package lookups"); len(ev) != 1 {
		t.Errorf("events: %v", ev)
	}
	if n := len(g.fmt.lookups.unreadable); n != 1 {
		t.Errorf("%d unreadable remembered", n)
	}
	for i := range maxUnreadable + 1 {
		g.fmt.lookups.load(ctx, fmt.Sprint(i), func() (table, int64, error) { return table{}, 0, unreadable{errDepth} })
	}
	if n := len(g.fmt.lookups.unreadable); n == 0 || n > maxUnreadable {
		t.Errorf("%d unreadable indexes remembered", n)
	}
}

func TestStoreReadFailureNotRemembered(t *testing.T) {
	g := newRig(t, rigOptions{})
	b := g.up().publish(t, g1())
	g.makecache(g1(), b)
	g.hooks.fail(b.primary, true)
	for range 2 {
		g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Passthrough)
	}
	if len(g.fmt.lookups.unreadable) != 0 {
		t.Fatal("a failure of the store was remembered")
	}
	g.hooks.fail(b.primary, false)
	g.want(pkgPath(g1(), helloR1), http.StatusOK, helloR1.body, cache.Miss)
}

// An rpm repo with several upstreams follows raw's rule for its repomd.xml
// (rpm spec §5.3): an upstream whose names match the path is asked alone;
// a package file follows the upstream whose primary index listed it, and is
// listed in the store under its path, which the engine's pin check matches.
func TestPinnedUpstream(t *testing.T) {
	g := newRig(t, rigOptions{upstreams: []string{"company", "up"}, names: map[string][]string{"company": {"9/acme/*"}}})
	acme := repoTree{root: "9/acme/x86_64/", pkgs: []rpmPkg{{name: "acme-tool", version: "3", release: "1", arch: "x86_64", body: "acme"}}}
	ba := g.up("company").publish(t, acme)
	bu := g.up("up").publish(t, g1())
	g.makecache(acme, ba)
	g.makecache(g1(), bu)
	if g.up("up").hitsOf(acme.root+repomdRel) != 0 || g.up("company").hitsOf(baseOS+repomdRel) != 0 {
		t.Error("a repomd.xml was asked of the wrong upstream")
	}
	p := pkgPath(acme, acme.pkgs[0])
	g.want(p, http.StatusOK, "acme", cache.Miss)
	g.want(p, http.StatusOK, "", cache.Hit)
	if m := g.meta("company", p); m.Verified != "sha256" || m.Name != p {
		t.Errorf("sidecar: verified %q, name %q", m.Verified, m.Name)
	}
	g.want(pkgPath(g1(), helloR1), http.StatusOK, "", cache.Miss)
	if m := g.meta("up", pkgPath(g1(), helloR1)); m.Name != "km-hello" {
		t.Errorf("an open upstream's package: name %q", m.Name)
	}
}

// A lookup never re-creates a registry entry that serveAnchor took back,
// and never drops one a serve re-created (apk spec §12).
func TestRegistryConditionalNoteAndDrop(t *testing.T) {
	g := newRegistry()
	a := genKey{repo: "rocky", upstream: "a", root: "r/"}
	if !g.mark(a) {
		t.Fatal("mark")
	}
	l, _ := g.entry(a)
	g.unmark(a)
	if g.noteIf(a, l, "stale") || g.known(a) {
		t.Error("a conditional note re-created an unmarked entry")
	}
	if !g.mark(a) {
		t.Error("mark failed after an unmark and a failed note")
	}
	old, _ := g.entry(a)
	g.unmark(a)
	g.served(a)
	g.note(a, "new")
	g.dropIf(a, old)
	if !g.known(a) || len(g.of(a)) != 1 {
		t.Error("a conditional drop dropped an entry a serve re-created")
	}
}

// The registry's entries by root and per repo follow every change: a note,
// a drop, a mark taken back, an eviction past maxRoots within a repo; and
// byLastServe gives a repo's roots, the one served last first.
func TestRegistryBookkeeping(t *testing.T) {
	g := newRegistry()
	key := func(i int, up string) genKey {
		return genKey{repo: "rocky", upstream: up, root: fmt.Sprintf("r%d/", i)}
	}
	for i := range maxRoots {
		g.note(key(i, "a"), fmt.Sprint(i))
	}
	g.note(genKey{repo: "other", upstream: "a", root: "r0/"}, "o")
	g.note(key(0, "b"), "b0") // past maxRoots in rocky: its oldest, r0/ of a, goes
	g.dropIf(key(1, "a"), mustEntry(g, key(1, "a")))
	g.mark(key(2, "b"))
	g.unmark(key(2, "b"))
	if g.known(key(0, "a")) || !g.known(genKey{repo: "other", upstream: "a", root: "r0/"}) || g.perRepo["rocky"] != maxRoots-1 || g.perRepo["other"] != 1 {
		t.Fatalf("eviction: r0/ of a known %v, %d rocky roots", g.known(key(0, "a")), g.perRepo["rocky"])
	}
	n := 0
	for _, m := range g.byRoot {
		n += len(m)
	}
	if n != len(g.roots) || g.byRoot["r1/"] != nil {
		t.Errorf("%d entries by root, %d in all", n, len(g.roots))
	}
	if got := g.inRoot("r0/"); !slices.Equal(slices.Sorted(slices.Values(got)), []string{"b0", "o"}) {
		t.Errorf("r0/: %v", got)
	}
	g.served(key(5, "a"))
	if order := g.byLastServe("rocky"); len(order) != maxRoots-1 || order[0] != key(5, "a") || order[1] != key(0, "b") {
		t.Errorf("by last serve: %v", order[:2])
	}
}

func mustEntry(g *registry, k genKey) *genList {
	l, ok := g.entry(k)
	if !ok {
		panic("no entry")
	}
	return l
}

// A load waiter that leaves stops waiting with its context's error, and the
// shared load goes on for the others.
func TestLoadWaiterLeaves(t *testing.T) {
	c := newLookups(1 << 20)
	started, finish := make(chan struct{}), make(chan struct{})
	go c.load(ctx, "slow", func() (table, int64, error) {
		close(started)
		<-finish
		return table{pkgs: map[string]pkgEntry{"k": {name: "pkg"}}}, 100, nil
	})
	<-started
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := c.load(cctx, "slow", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a waiter that left: %v", err)
	}
	close(finish)
	eventually(t, "the load", func() bool { _, ok := c.peek("slow"); return ok })
	if tb, err := c.load(ctx, "slow", nil); err != nil || len(tb.pkgs) != 1 {
		t.Errorf("the shared load: %v, %v", tb, err)
	}
}

// A load whose fn panics is not left behind (rpm spec §4.4 step 3): the
// panic goes on up, the requests that shared the load are answered with an
// error (and proxy their file), and the next request loads the index again.
func TestLoadPanicForgotten(t *testing.T) {
	c := newLookups(1 << 20)
	var call *loadCall
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not go on up")
			}
		}()
		c.load(ctx, "k", func() (table, int64, error) {
			c.mu.Lock()
			call = c.loading["k"]
			c.mu.Unlock()
			panic("parse")
		})
	}()
	select {
	case <-call.done:
		if call.err == nil {
			t.Error("the requests that shared the load are answered with no error")
		}
	default:
		t.Fatal("the requests that shared the load wait for good")
	}
	c.mu.Lock()
	n := len(c.loading)
	c.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d loads left behind", n)
	}
	ran := false
	if _, err := c.load(ctx, "k", func() (table, int64, error) { ran = true; return table{}, 1, nil }); err != nil || !ran {
		t.Errorf("the next load: ran %v, %v", ran, err)
	}
}
```

Create `internal/format/rpm/package_test.go`:

```go
package rpm

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/jonhicks/kissmirror/internal/format"
)

// PackageName cuts a file name before <version>-<release>.<arch>.rpm (rpm
// spec §6): a version and a release hold no "-", so the name keeps every
// "-" before them.
func TestCutName(t *testing.T) {
	for file, want := range map[string]string{
		"bash-5.1.8-9.el9.x86_64.rpm":                     "bash",
		"python3-libs-3.9.18-1.el9.x86_64.rpm":            "python3-libs",
		"bash-5.1.8-9.el9.src.rpm":                        "bash",
		"7zip-25.01-8.amzn2023.0.1.x86_64.rpm":            "7zip",
		"docker-ce-28.4.0-1.el9.x86_64.rpm":               "docker-ce",
		"postgresql17-server-17.6-1PGDG.rhel9.x86_64.rpm": "postgresql17-server",
		"epel-release-latest-9.noarch.rpm":                "epel-release",
		"x-1-1.noarch.rpm":                                "x",
		"bash-5.1.8.x86_64.rpm":                           "",
		"bash.x86_64.rpm":                                 "",
		"-1-1.noarch.rpm":                                 "",
		"bash-1-.x86_64.rpm":                              "",
		"bash-1-1..rpm":                                   "",
		"bash-1-1.rpm":                                    "",
		"repomd.xml":                                      "",
	} {
		if got := cutName(file); got != want {
			t.Errorf("%s: %q, want %q", file, got, want)
		}
	}
}

// For a key a held table lists, PackageName is the table's name; for any
// other package key, the cut; for a key that is not a package file,
// nothing.
func TestPackageName(t *testing.T) {
	g := newRig(t, rigOptions{})
	// An entry whose name the cut gets wrong: a release with a "-" in it,
	// which RPM releases do not have, but an index may say.
	odd := rpmPkg{name: "km-odd", version: "2", release: "0-1", arch: "noarch", body: "odd"}
	d := g1()
	d.pkgs = append(d.pkgs, odd)
	b := g.up().publish(t, d)
	if got := g.fmt.PackageName(pkgPath(d, odd)); got != "km-odd-2" {
		t.Fatalf("before any table: %q", got)
	}
	g.makecache(d, b)
	g.want(pkgPath(d, helloR1), http.StatusOK, "", "") // reads the table
	for key, want := range map[string]string{
		pkgPath(d, odd):     "km-odd",
		pkgPath(d, helloR1): "km-hello",
		baseOS + "Packages/k/km-new-1-1.noarch.rpm":                "km-new",
		"9/AppStream/x86_64/os/Packages/k/km-odd-2-0-1.noarch.rpm": "km-odd-2",
		baseOS + repomdRel:    "",
		b.primary:             "",
		"RPM-GPG-KEY-Rocky-9": "",
		baseOS:                "",
	} {
		if got := g.fmt.PackageName(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	// A format built without anything is still a format.
	if got := New(format.Deps{}).PackageName(pkgPath(d, helloR1)); got != "km-hello" {
		t.Errorf("a bare format: %q", got)
	}
}

// packageName runs on every package request, hits included: with the
// registry full, it looks at the roots above the key only.
func BenchmarkPackageName(b *testing.B) {
	f := &Format{gens: newRegistry(), lookups: newLookups(1 << 20)}
	for i := range maxRoots {
		f.gens.note(genKey{repo: "rocky", upstream: "up", root: fmt.Sprintf("9.%d/BaseOS/x86_64/os/", i)}, fmt.Sprint(i))
	}
	p := "9.7/BaseOS/x86_64/os/Packages/b/bash-5.1.8-9.el9.x86_64.rpm"
	b.ResetTimer()
	for range b.N {
		if f.packageName(p) != "bash" {
			b.Fatal("name")
		}
	}
}
```

Create `internal/format/rpm/sendfile_test.go`:

```go
package rpm

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// readerFromRecorder is a ResponseWriter with a ReadFrom that records the
// source it was handed: what the kernel would be given for sendfile.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	source io.Reader
}

func (s *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	s.source = src
	return io.Copy(s.ResponseRecorder, src)
}

// Hits keep sendfile (rpm spec §9, acceptance 5): a package file and an
// index file, served as the engine serves every file, and repomd.xml,
// served through anchorWriter, whose ReadFrom hands the store's file on.
func TestHitsKeepSendfile(t *testing.T) {
	g := newRig(t, rigOptions{})
	b := g.up().publish(t, g1())
	g.makecache(g1(), b)
	p := pkgPath(g1(), helloR1)
	g.want(p, http.StatusOK, "", cache.Miss)
	for _, path := range []string{p, b.primary, baseOS + repomdRel} {
		spy := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
		g.fmt.Handler(g.repo).ServeHTTP(spy, httptest.NewRequest(http.MethodGet, "/"+path, nil))
		if spy.Code != http.StatusOK || spy.Header().Get(cache.CacheHeader) != string(cache.Hit) {
			t.Fatalf("%s: %d %s", path, spy.Code, spy.Header().Get(cache.CacheHeader))
		}
		src := spy.source
		if lr, ok := src.(*io.LimitedReader); ok {
			src = lr.R
		}
		if _, ok := src.(*os.File); !ok {
			t.Errorf("%s: the response writer was given a %T, not the file: sendfile is lost", path, spy.source)
		}
	}
}
```

Create `cmd/kissmirror/rpm_cmd_test.go`:

```go
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// rpmEntries are the thirteen rpm catalogue entries of the rpm spec §5.1, in
// the catalogue's order, and the host each one proxies.
var rpmEntries = [][2]string{
	{"rocky", "dl.rockylinux.org"}, {"almalinux", "repo.almalinux.org"}, {"centos-stream", "mirror.stream.centos.org"},
	{"fedora", "dl.fedoraproject.org"}, {"epel", "dl.fedoraproject.org"}, {"oracle", "yum.oracle.com"},
	{"ubi", "cdn-ubi.redhat.com"}, {"amazonlinux", "cdn.amazonlinux.com"}, {"docker-ce-rpm", "download.docker.com"},
	{"microsoft-rpm", "packages.microsoft.com"}, {"postgresql-rpm", "download.postgresql.org"},
	{"nodesource-rpm", "rpm.nodesource.com"}, {"hashicorp", "rpm.releases.hashicorp.com"},
}

// `init --formats rpm` selects the thirteen rpm catalogue entries, with no
// code of their own (rpm spec §5.1), and the file loads as serve would load
// it.
func TestInitFormatsRPM(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "rpm")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	var want []string
	for _, e := range rpmEntries {
		if !strings.Contains(out, "\n  "+e[0]+":") {
			t.Errorf("init --formats rpm does not select %q:\n%s", e[0], out)
		}
		want = append(want, e[0]+" (builtin)")
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(cfg.ReposLine(), ", "); len(got) != len(want) {
		t.Errorf("repos: %v", got)
	}
}

// `presets --format rpm` lists the thirteen entries, each with the one
// egress host of its preset: none redirects its package downloads (rpm
// spec §5.1).
func TestPresetsFormatRPM(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "rpm")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != len(rpmEntries)+1 {
		t.Fatalf("--format rpm:\n%s", out)
	}
	for i, e := range rpmEntries {
		f := strings.Fields(lines[i+1])
		if len(f) < 4 || f[0] != "rpm" || f[1] != e[0] || f[3] != e[1] || !strings.Contains(f[2], e[1]) {
			t.Errorf("line %d: %q, want %s on %s", i+1, lines[i+1], e[0], e[1])
		}
	}
}

// `client-config` prints each rpm guide for a repo, the format being
// registered with the binary.
func TestClientConfigRPM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("data: "+dir+"\nrepos:\n  rocky:\n  epel:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for env, ids := range map[string][]string{
		"rocky":          {"repos.rocky", "dnf.check"},
		"amazonlinux":    {"repos.amazonlinux", "dnf.check"},
		"epel":           {"repos.epel"},
		"dockerfile":     {"dockerfile.rocky", "dockerfile.almalinux", "dockerfile.fedora", "dockerfile.ubi", "dockerfile.amazonlinux"},
		"postgresql-rpm": {"postgresql-rpm.repo"},
		"private":        {"repos.private"},
	} {
		code, out, errs := runCLI("client-config", "rocky", "--env", env, "--config", path, "--host", "http://mirror.example:8080")
		if code != 0 {
			t.Fatalf("%s: code %d, stderr %q", env, code, errs)
		}
		for _, id := range ids {
			if !strings.Contains(out, "["+id+"]") {
				t.Errorf("%s: no snippet %s:\n%s", env, id, out)
			}
		}
	}
	// amazonlinux is not listed: its snippet says which line to add, and
	// rewrites nothing.
	_, out, _ := runCLI("client-config", "rocky", "--env", "amazonlinux", "--config", path, "--host", "http://mirror.example:8080")
	if !strings.Contains(out, "add amazonlinux: under repos:") || strings.Contains(out, "point '") {
		t.Errorf("an unlisted entry:\n%s", out)
	}
}
```

Create `cmd/kissmirror/serve_rpm_test.go`:

```go
package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// An rpm repo is served by the binary (rpm spec §4): a key beside its
// repositories comes through it as a revalidated object, and the repo is
// listed at /_status with its format, as every other format's repo is (rpm spec §9 acceptance 6; the dashboard has
// nothing format-specific, so this pins that rpm is wired into serve like
// the others).
func TestServeRPM(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/RPM-GPG-KEY-acme": "-----BEGIN PGP PUBLIC KEY BLOCK-----\n"})
	data := t.TempDir()
	body := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  corp:
    format: rpm
    upstreams:
      - name: corp
        url: %q
`, data, up.URL+"/")
	in := startServeConfig(t, data, body)

	if resp, respBody := in.get("/corp/RPM-GPG-KEY-acme"); resp.StatusCode != http.StatusOK ||
		!strings.HasPrefix(respBody, "-----BEGIN PGP PUBLIC KEY BLOCK") {
		t.Errorf("the key through the mirror: %d %q", resp.StatusCode, respBody)
	}
	if resp, respBody := in.get("/_status"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(respBody, `"name":"corp"`) || !strings.Contains(respBody, `"format":"rpm"`) {
		t.Errorf("/_status does not list the rpm repo: %d\n%s", resp.StatusCode, respBody)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d: %s", code, in.log.String())
	}
}
```

Unpack `internal/format/rpm/testdata/repomd/` (14 files: real upstream files kept byte for byte, some without a final newline, so they come as an archive):

```bash
mkdir -p internal/format/rpm/testdata/repomd/ && base64 -d <<'ARCHIVE' | tar -xzf - -C internal/format/rpm/testdata/repomd/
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
ARCHIVE
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./internal/format/rpm/ ./cmd/kissmirror/`
Expected: `[setup failed]`: the tests import `github.com/klauspost/compress/zstd`, which `go.mod` does not require yet; `TestClientConfigRPM` fails: this build does not serve the `rpm` format.

- [ ] **Step 3: Write the implementation**

Replace `go.mod`:

```
module github.com/jonhicks/kissmirror

go 1.26

require (
	github.com/klauspost/compress v1.20.1
	github.com/modelcontextprotocol/go-sdk v1.8.0
	gopkg.in/yaml.v3 v3.0.1
	modernc.org/sqlite v1.59.0
)

require (
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/google/jsonschema-go v0.4.3 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/segmentio/asm v1.1.3 // indirect
	github.com/segmentio/encoding v0.5.4 // indirect
	github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
	golang.org/x/oauth2 v0.35.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/time v0.15.0 // indirect
	modernc.org/libc v1.75.7 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
)
```

Replace `go.sum`:

```
github.com/dustin/go-humanize v1.0.1 h1:GzkhY7T5VNhEkwH0PVJgjz+fX1rhBrR7pRT3mDkpeCY=
github.com/dustin/go-humanize v1.0.1/go.mod h1:Mu1zIs6XwVuF/gI1OepvI0qD18qycQx+mFykh5fBlto=
github.com/golang-jwt/jwt/v5 v5.3.1 h1:kYf81DTWFe7t+1VvL7eS+jKFVWaUnK9cB1qbwn63YCY=
github.com/golang-jwt/jwt/v5 v5.3.1/go.mod h1:fxCRLWMO43lRc8nhHWY6LGqRcf+1gQWArsqaEUEa5bE=
github.com/google/go-cmp v0.7.0 h1:wk8382ETsv4JYUZwIsn6YpYiWiBsYLSJiTsyBybVuN8=
github.com/google/go-cmp v0.7.0/go.mod h1:pXiqmnSA92OHEEa9HXL2W4E7lf9JzCmGVUdgjX3N/iU=
github.com/google/jsonschema-go v0.4.3 h1:/DBOLZTfDow7pe2GmaJNhltueGTtDKICi8V8p+DQPd0=
github.com/google/jsonschema-go v0.4.3/go.mod h1:r5quNTdLOYEz95Ru18zA0ydNbBuYoo9tgaYcxEYhJVE=
github.com/google/pprof v0.0.0-20260802141513-ef3492d7dac3 h1:LMLX+LgTNWpfvCBdFebv6EsYotImrt/Ppc5cXIriCSo=
github.com/google/pprof v0.0.0-20260802141513-ef3492d7dac3/go.mod h1:jl5iWTm0/hd5PjEYEOuwAJ57L/CibdZfrqZ5XA5GrCk=
github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=
github.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=
github.com/hashicorp/golang-lru/v2 v2.0.7 h1:a+bsQ5rvGLjzHuww6tVxozPZFVghXaHOwFs4luLUK2k=
github.com/hashicorp/golang-lru/v2 v2.0.7/go.mod h1:QeFd9opnmA6QUJc5vARoKUSoFhyfM2/ZepoAG6RGpeM=
github.com/klauspost/compress v1.20.1 h1:T7kKElXUMXrUJ2E9QhQhxFtcK5rPyLdsGZvdbLMPdiQ=
github.com/klauspost/compress v1.20.1/go.mod h1:LUdAzn7YLVvxLpc7y3V1m40wESHTgc1422pwwBSKYuI=
github.com/mattn/go-isatty v0.0.24 h1:tGZZoVgT/KiqK1c8ocVLeDS8BSWMRd47J3Lbz7vsReI=
github.com/mattn/go-isatty v0.0.24/go.mod h1:nMCL3Zebbrt45jsMDgnfIwz6ydEQApk5oEI3HqDio6A=
github.com/modelcontextprotocol/go-sdk v1.8.0 h1:KIvahhYqwtbeniWVPs3TcXEA7b8jEtwfBpOTAI+Urx4=
github.com/modelcontextprotocol/go-sdk v1.8.0/go.mod h1:dL7u98E/zjJTGzEq+j30jQ8K2k1mb6LeAH4inEcSGts=
github.com/ncruces/go-strftime v1.0.0 h1:HMFp8mLCTPp341M/ZnA4qaf7ZlsbTc+miZjCLOFAw7w=
github.com/ncruces/go-strftime v1.0.0/go.mod h1:Fwc5htZGVVkseilnfgOVb9mKy6w1naJmn9CehxcKcls=
github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec h1:W09IVJc94icq4NjY3clb7Lk8O1qJ8BdBEF8z0ibU0rE=
github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec/go.mod h1:qqbHyh8v60DhA7CoWK5oRCqLrMHRGoxYCSS9EjAz6Eo=
github.com/segmentio/asm v1.1.3 h1:WM03sfUOENvvKexOLp+pCqgb/WDjsi7EK8gIsICtzhc=
github.com/segmentio/asm v1.1.3/go.mod h1:Ld3L4ZXGNcSLRg4JBsZ3//1+f/TjYl0Mzen/DQy1EJg=
github.com/segmentio/encoding v0.5.4 h1:OW1VRern8Nw6ITAtwSZ7Idrl3MXCFwXHPgqESYfvNt0=
github.com/segmentio/encoding v0.5.4/go.mod h1:HS1ZKa3kSN32ZHVZ7ZLPLXWvOVIiZtyJnO1gPH1sKt0=
github.com/yosida95/uritemplate/v3 v3.0.2 h1:Ed3Oyj9yrmi9087+NczuL5BwkIc4wvTb5zIM+UJPGz4=
github.com/yosida95/uritemplate/v3 v3.0.2/go.mod h1:ILOh0sOhIJR3+L/8afwt/kE++YT040gmv5BQTMR2HP4=
golang.org/x/mod v0.38.0 h1:MECBjubtXD7yj4HrhIUcywNaGeNVUdfVnxmPajOk4yk=
golang.org/x/mod v0.38.0/go.mod h1:V6Xz0pq8TQ3dGqVQ1FVHuelZpAL0uNhSkk9ogYP3c40=
golang.org/x/oauth2 v0.35.0 h1:Mv2mzuHuZuY2+bkyWXIHMfhNdJAdwW3FuWeCPYN5GVQ=
golang.org/x/oauth2 v0.35.0/go.mod h1:lzm5WQJQwKZ3nwavOZ3IS5Aulzxi68dUSgRHujetwEA=
golang.org/x/sync v0.22.0 h1:SZjpbeLmrCk4xhRSZFNZW5gFUeCeFgjekvI/+gfScek=
golang.org/x/sync v0.22.0/go.mod h1:9xrNwdLfx4jkKbNva9FpL6vEN7evnE43NNNJQ2LF3+0=
golang.org/x/sys v0.47.0 h1:o7XGOvZQCADBQQ4Y7VNq2dRWQR7JmOUW8Kxx4ZsNgWs=
golang.org/x/sys v0.47.0/go.mod h1:4GL1E5IUh+htKOUEOaiffhrAeqysfVGipDYzABqnCmw=
golang.org/x/time v0.15.0 h1:bbrp8t3bGUeFOx08pvsMYRTCVSMk89u4tKbNOZbp88U=
golang.org/x/time v0.15.0/go.mod h1:Y4YMaQmXwGQZoFaVFk4YpCt4FLQMYKZe9oeV/f4MSno=
golang.org/x/tools v0.48.0 h1:3+hClM1aLL5mjMKm5ovokw9epgRXPuu2tILgismM6RE=
golang.org/x/tools v0.48.0/go.mod h1:08xX0orndb/F7jJxGDicx061tyd5pcMto75YMAXr6lk=
gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405 h1:yhCVgyC4o1eVCa2tZl7eS0r+SDo693bJlVdllGtEeKM=
gopkg.in/check.v1 v0.0.0-20161208181325-20d25e280405/go.mod h1:Co6ibVJAznAaIkqp8huTwlJQCZ016jof/cbN4VW5Yz0=
gopkg.in/yaml.v3 v3.0.1 h1:fxVm/GzAzEWqLHuvctI91KS9hhNmmWOoWu0XTYJS7CA=
gopkg.in/yaml.v3 v3.0.1/go.mod h1:K4uyk7z7BCEPqu6E+C64Yfv1cQ7kz7rIZviUmN+EgEM=
modernc.org/cc/v4 v4.29.2 h1:h6+9ciCnPKutf4I03CvheAvDLX7+IHlqR6Iy6J+cgd8=
modernc.org/cc/v4 v4.29.2/go.mod h1:OnovgIhbbMXMu1aISnJ0wvVD1KnW+cAUJkIrAWh+kVI=
modernc.org/ccgo/v4 v4.35.0 h1:F+TUsmw09QxLzmi3aeYYGxjAXarmZaKgj3mKQHNaA8w=
modernc.org/ccgo/v4 v4.35.0/go.mod h1:qrVGs9S3Sr2Ztcg9ve+kTAYMp5a3YvWjo+SoN06kJ5I=
modernc.org/fileutil v1.4.0 h1:j6ZzNTftVS054gi281TyLjHPp6CPHr2KCxEXjEbD6SM=
modernc.org/fileutil v1.4.0/go.mod h1:EqdKFDxiByqxLk8ozOxObDSfcVOv/54xDs/DUHdvCUU=
modernc.org/gc/v2 v2.6.5 h1:nyqdV8q46KvTpZlsw66kWqwXRHdjIlJOhG6kxiV/9xI=
modernc.org/gc/v2 v2.6.5/go.mod h1:YgIahr1ypgfe7chRuJi2gD7DBQiKSLMPgBQe9oIiito=
modernc.org/gc/v3 v3.1.5 h1:21ldfPfRYE31Tb7B3mwAK8gy1AxP4+dKjrOQPfqakoc=
modernc.org/gc/v3 v3.1.5/go.mod h1:HFK/6AGESC7Ex+EZJhJ2Gni6cTaYpSMmU/cT9RmlfYY=
modernc.org/goabi0 v0.2.0 h1:HvEowk7LxcPd0eq6mVOAEMai46V+i7Jrj13t4AzuNks=
modernc.org/goabi0 v0.2.0/go.mod h1:CEFRnnJhKvWT1c1JTI3Avm+tgOWbkOu5oPA8eH8LnMI=
modernc.org/libc v1.75.7 h1:o3DTP9/0p9pKmY2WCKQaySW6wIiZhNM7wc2lUoyhfew=
modernc.org/libc v1.75.7/go.mod h1:bO5o2ztHxBb2rjz0PgdHN0sSMw57CgxGFLZ3Qd/QpVQ=
modernc.org/mathutil v1.7.1 h1:GCZVGXdaN8gTqB1Mf/usp1Y/hSqgI2vAGGP4jZMCxOU=
modernc.org/mathutil v1.7.1/go.mod h1:4p5IwJITfppl0G4sUEDtCr4DthTaT47/N3aT6MhfgJg=
modernc.org/memory v1.12.1 h1:nFMiWrpStgZczNl6XI9GnIk/rWhYIyHGUaR04pGbp9g=
modernc.org/memory v1.12.1/go.mod h1:/JP4VbVC+K5sU2wZi9bHoq2MAkCnrt2r98UGeSK7Mjw=
modernc.org/opt v0.2.0 h1:tGyef5ApycA7FSEOMraay9SaTk5zmbx7Tu+cJs4QKZg=
modernc.org/opt v0.2.0/go.mod h1:03fq9lsNfvkYSfxrfUhZCWPk1lm4cq4N+Bh//bEtgns=
modernc.org/sortutil v1.2.1 h1:+xyoGf15mM3NMlPDnFqrteY07klSFxLElE2PVuWIJ7w=
modernc.org/sortutil v1.2.1/go.mod h1:7ZI3a3REbai7gzCLcotuw9AC4VZVpYMjDzETGsSMqJE=
modernc.org/sqlite v1.59.0 h1:X1es1GpqBlS/5T+vbM4HLUdaa8OtQx468DF2vrx+38A=
modernc.org/sqlite v1.59.0/go.mod h1:+paeT2A3iPRHkQDwG7oA6Tk0zQd5woMEI8q7orfry8k=
modernc.org/strutil v1.2.1 h1:UneZBkQA+DX2Rp35KcM69cSsNES9ly8mQWD71HKlOA0=
modernc.org/strutil v1.2.1/go.mod h1:EHkiggD70koQxjVdSBM3JKM7k6L0FbGE5eymy9i3B9A=
modernc.org/token v1.1.0 h1:Xl7Ap9dKaEs5kLoOQeQmPWevfnk/DM5qcLcYlA8ys6Y=
modernc.org/token v1.1.0/go.mod h1:UGzOrNV1mAFSEB63lOFHIpNRUVMvYTc6yu1SMY/XTDM=
```

Create `internal/format/rpm/decompress.go`:

```go
package rpm

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/klauspost/compress/zstd"

	"github.com/jonhicks/kissmirror/internal/xz"
)

// The bounds of a compressed index (rpm spec §4.4 step 3).
const (
	// maxXZDict is the largest LZMA2 dictionary an xz index may declare:
	// internal/xz refuses a block that declares more before anything is
	// allocated for it (apt spec §4.4, the same ceiling). createrepo_c
	// writes 8 MiB at most.
	maxXZDict = 64 << 20
	// maxZstdWindow is the largest window a zstd frame may declare. The
	// decoder refuses a frame whose header declares more before it
	// allocates the window, and a single-segment frame whose content is
	// larger (its window is its content). createrepo_c writes 8 MiB at
	// most.
	maxZstdWindow = 64 << 20
	// maxIndexOverhead is how far the compressed bytes of an index may
	// outrun its text: an index of frames, blocks or members that decode to
	// nothing fails within this many bytes (apt spec §4.4, the same guard).
	// A real primary.xml expands several-fold.
	maxIndexOverhead = 1 << 20
	// maxTextRead is the most text one read asks the decoder for, so that
	// what the decoder consumes during a read stays well inside
	// maxIndexOverhead.
	maxTextRead = 64 << 10
)

// The magic numbers an index file opens with.
var (
	gzipMagic = []byte{0x1f, 0x8b}
	xzMagic   = []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}
	zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}
)

var (
	// errTextBound is an index whose text is longer than its bound.
	errTextBound = errors.New("rpm: the index decompresses past its bound")
	// errOverhead is an index whose compressed bytes outrun its text.
	errOverhead = errors.New("rpm: an index whose compressed bytes outrun its text")
)

// textBound is how long the text of a primary index may be for a table of
// budget bytes (rpm spec §4.4 step 3): 64 times it, 4 GiB at the default
// rpm.index_cache, and at least 1 MiB. The spec's 16 times, apk's ratio,
// is too little for RPM, whose primary index is mostly the provides,
// requires and files the table keeps nothing of: Oracle Linux 9's
// baseos/latest primary.xml, the largest of the presets (checked on
// 2026-09-26), is 1.09 GB of text for a table of 3.6 MB, and Rocky Linux
// 9's BaseOS 237 MB for 0.5 MB. The bound is a bound on the time a read
// takes, not on memory: the text is streamed.
func textBound(budget int64) int64 {
	if budget > math.MaxInt64/64 {
		return math.MaxInt64
	}
	return max(64*budget, 1<<20)
}

// decompress returns a reader of an index's text, whichever way it is
// compressed: gzip, xz or zstd, told by the magic number the file opens
// with, since the name an upstream gives it is not what is read; anything
// else is read as it is, and the XML reader refuses it if it is not XML.
// The text is bounded at bound bytes: a byte past it fails the read with
// errTextBound. done releases the decoder.
//
// xz goes through the vendored internal/xz under maxXZDict; zstd through
// github.com/klauspost/compress/zstd, one decoder goroutine at most, and a
// window of maxZstdWindow at most (rpm spec §4.4 step 3). Both, and gzip,
// are read under the overhead guard.
func decompress(r io.Reader, bound int64) (text io.Reader, done func(), err error) {
	br := bufio.NewReader(r)
	head, _ := br.Peek(len(xzMagic))
	g := &overheadGuard{}
	g.in.g, g.in.r = g, br
	done = func() {}
	switch {
	case bytes.HasPrefix(head, gzipMagic):
		zr, err := gzip.NewReader(&g.in)
		if err != nil {
			return nil, nil, fmt.Errorf("rpm: cannot read a gzip index: %w", err)
		}
		g.text = zr
	case bytes.HasPrefix(head, xzMagic):
		xr, err := xz.NewReader(&g.in, maxXZDict)
		if err != nil {
			return nil, nil, fmt.Errorf("rpm: cannot read an xz index: %w", err)
		}
		g.text = xr
	case bytes.HasPrefix(head, zstdMagic):
		zr, err := zstd.NewReader(&g.in,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(maxZstdWindow),
			zstd.WithDecoderMaxMemory(maxZstdWindow))
		if err != nil {
			return nil, nil, fmt.Errorf("rpm: cannot read a zstd index: %w", err)
		}
		g.text, done = zr, zr.Close
	default:
		return &boundedText{r: br, left: bound}, done, nil
	}
	return &boundedText{r: g, left: bound}, done, nil
}

// overheadGuard is the text of a compressed index read under
// maxIndexOverhead: in is what the decoder reads the compressed bytes
// through, and text the decoder. It is apt's (apt spec §4.4), copied.
type overheadGuard struct {
	text      io.Reader
	in        guardedInput
	read, out int64 // compressed bytes read, text bytes produced
	tripped   bool
}

// guardedInput is the compressed input of an index, which refuses to read
// further once the bytes read outrun the text by maxIndexOverhead.
type guardedInput struct {
	g *overheadGuard
	r io.Reader
}

func (in *guardedInput) Read(p []byte) (int, error) {
	g := in.g
	if g.read > g.out+maxIndexOverhead {
		g.tripped = true
		return 0, errOverhead
	}
	n, err := in.r.Read(p)
	g.read += int64(n)
	return n, err
}

func (g *overheadGuard) Read(p []byte) (int, error) {
	if len(p) > maxTextRead {
		p = p[:maxTextRead]
	}
	n, err := g.text.Read(p)
	g.out += int64(n)
	// Whatever the decoder makes of its input's refusal, the index is
	// refused.
	if g.tripped {
		return n, errOverhead
	}
	return n, err
}

// boundedText reads text up to left bytes. Once they are read, a byte past
// them fails with errTextBound; a text that ends exactly at the bound ends
// as it would unbounded.
type boundedText struct {
	r    io.Reader
	left int64
}

func (b *boundedText) Read(p []byte) (int, error) {
	if b.left <= 0 {
		var one [1]byte
		if n, err := io.ReadFull(b.r, one[:]); n == 0 {
			return 0, err
		}
		return 0, errTextBound
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.r.Read(p)
	b.left -= int64(n)
	return n, err
}
```

Create `internal/format/rpm/repomd.go`:

```go
package rpm

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"strconv"
	"strings"
)

// maxRepomd is the largest repomd.xml the format reads (rpm spec §4.2): the
// presets' are 2 to 8 KB. A larger one is served as the upstream wrote it
// and is no lookup source.
const maxRepomd = 1 << 20

// errRepomdTooLarge is a repomd.xml larger than maxRepomd.
var errRepomdTooLarge = fmt.Errorf("rpm: repomd.xml is larger than %d bytes", maxRepomd)

// The checksum types the format verifies with (rpm spec §4.2, §4.4): what
// the engine's fill checks, "<type>:<hex>" (npm spec §4.4).
const (
	algoSHA256 = "sha256"
	algoSHA512 = "sha512"
	algoSHA1   = "sha1"
)

// checksum is one checksum an index gives: its type and its lower-case hex.
type checksum struct{ algo, hex string }

// String is the hash as the engine's Resolve gives it.
func (c checksum) String() string { return c.algo + ":" + c.hex }

// newHash is the hash of a checksum type the format verifies with.
func newHash(algo string) hash.Hash {
	switch algo {
	case algoSHA512:
		return sha512.New()
	case algoSHA1:
		return sha1.New()
	}
	return sha256.New()
}

// parseChecksum reads the type and the value of a <checksum> element. The
// type is sha256, sha512 or sha1, which createrepo also spells "sha"; the
// value is the hex of that many bytes. Anything else gives false.
func parseChecksum(typ, value string) (checksum, bool) {
	var algo string
	var n int
	switch strings.ToLower(typ) {
	case "sha256":
		algo, n = algoSHA256, 64
	case "sha512":
		algo, n = algoSHA512, 128
	case "sha1", "sha":
		algo, n = algoSHA1, 40
	default:
		return checksum{}, false
	}
	hx := strings.ToLower(strings.TrimSpace(value))
	if len(hx) != n || strings.Trim(hx, "0123456789abcdef") != "" {
		return checksum{}, false
	}
	return checksum{algo: algo, hex: hx}, true
}

// dataEntry is what the format keeps of one <data> entry of a repomd.xml
// (rpm spec §4.2): its type, where it is below the repository's root, and
// its checksum.
type dataEntry struct {
	typ  string
	href string // cleaned, relative to the root: "repodata/<sha>-primary.xml.zst"
	sum  checksum
	// size is the file's <size>, the bytes the upstream serves, or 0 when
	// the entry gives none that reads: what bounds the background fill of a
	// zchunk index (handler.go).
	size int64
}

// dataCost is what an entry costs the LRU besides its strings.
const dataCost = 32

// cleanHref is an href relative to the root it is read against, cleaned; it
// gives false for one that is absolute, carries a scheme, or climbs above
// the root. It is how both readers take a location, the package reader
// then joining it to the root (resolve).
func cleanHref(href string) (string, bool) {
	if href == "" || strings.HasPrefix(href, "/") || strings.Contains(href, "://") {
		return "", false
	}
	p := path.Clean(href)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", false
	}
	return p, true
}

// parseRepomd reads a repomd.xml into a table of its <data> entries by
// href, and its primary index (rpm spec §4.2). The file is read whole, at
// most maxRepomd bytes of it, with encoding/xml under the token and depth
// bounds of the primary reader. An entry whose checksum is not one of the
// three types, whose location is absolute, climbs above the root or
// carries xml:base, or with a field longer than maxField, is left out and
// counted in skipped; a file that does
// not parse, or is larger than maxRepomd, fails whole.
func parseRepomd(r io.Reader) (t table, cost int64, skipped int, err error) {
	b, err := io.ReadAll(io.LimitReader(r, maxRepomd+1))
	if err != nil {
		return table{}, 0, 0, err
	}
	if len(b) > maxRepomd {
		return table{}, 0, 0, errRepomdTooLarge
	}
	d := xml.NewDecoder(&tokenBound{r: bytes.NewReader(b)})
	t = table{data: map[string]dataEntry{}}
	var (
		depth        int
		cur          dataEntry
		sumType, sum string
		href         string
		base, inData bool
		inSum, root  bool
		inSize       bool
		size         string
		long         bool // a field of the entry is longer than maxField
	)
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			if depth != 0 || !root {
				return table{}, 0, 0, errNotXML(io.ErrUnexpectedEOF)
			}
			return t, cost, skipped, nil
		}
		if err != nil {
			return table{}, 0, 0, errNotXML(err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxDepth {
				return table{}, 0, 0, errDepth
			}
			switch {
			case depth == 1 && (root || tok.Name.Space != "" || tok.Name.Local != "repomd"):
				return table{}, 0, 0, errors.New("rpm: the file is not a repomd.xml")
			case depth == 1:
				root = true
			case depth == 2 && tok.Name.Space == "" && tok.Name.Local == "data":
				inData, cur, sumType, sum, href, base, size = true, dataEntry{typ: attr(tok, "", "type")}, "", "", "", false, ""
				long = len(cur.typ) > maxField
			case depth == 3 && inData && tok.Name.Space == "" && tok.Name.Local == "checksum":
				inSum, sumType = true, attr(tok, "", "type")
			case depth == 3 && inData && tok.Name.Space == "" && tok.Name.Local == "size":
				inSize = true
			case depth == 3 && inData && tok.Name.Space == "" && tok.Name.Local == "location":
				href = attr(tok, "", "href")
				base = hasAttr(tok, "xml", "base")
				long = long || len(href) > maxField
			}
		case xml.CharData:
			if inSum {
				long = long || !addField(&sum, tok)
			}
			if inSize {
				long = long || !addField(&size, tok)
			}
		case xml.EndElement:
			switch {
			case depth == 3:
				inSum, inSize = false, false
			case depth == 2 && inData:
				inData = false
				c, okSum := parseChecksum(sumType, sum)
				rel, okHref := cleanHref(href)
				if !okSum || !okHref || base || long || cur.typ == "" {
					skipped++
					break
				}
				cur.href, cur.sum = rel, c
				if n, err := strconv.ParseInt(strings.TrimSpace(size), 10, 64); err == nil && n > 0 {
					cur.size = n
				}
				if _, dup := t.data[rel]; dup {
					break
				}
				t.data[rel] = cur
				cost += int64(len(rel)+len(cur.typ)+len(c.hex)) + dataCost
				if cur.typ == "primary" && t.primary == nil {
					e := cur
					t.primary = &e
				}
			}
			depth--
		}
	}
}

// attr is the value of an attribute of an element read with RawToken, whose
// names keep their prefix as their space: "" for none, "xml" for xml:base.
func attr(tok xml.StartElement, space, local string) string {
	for _, a := range tok.Attr {
		if a.Name.Space == space && a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// hasAttr reports whether an element has an attribute, whatever its value.
func hasAttr(tok xml.StartElement, space, local string) bool {
	for _, a := range tok.Attr {
		if a.Name.Space == space && a.Name.Local == local {
			return true
		}
	}
	return false
}
```

Create `internal/format/rpm/primary.go`:

```go
package rpm

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/jonhicks/kissmirror/internal/store"
)

// pkgEntry is what a table keeps of one package a primary index lists (rpm
// spec §4.4 step 2): its name, which PackageName and the deny list read,
// and the checksum its file is verified against. The firewall step extends
// it with the version, the release and the architecture (§6).
type pkgEntry struct {
	name string
	sum  checksum
}

// entryCost is what a package entry costs the LRU besides its strings: the
// entry and its share of the map.
const entryCost = 48

// table is one parsed index the LRU keeps (rpm spec §4.4 step 3): a
// repomd.xml's entries, or a primary index's packages.
type table struct {
	// data are a repomd.xml's <data> entries by href, and primary the one
	// of type primary, nil when it lists none.
	data    map[string]dataEntry
	primary *dataEntry
	// pkgs are a primary index's packages by resolved path: the path below
	// the repo that a client asks for. outside says whether one of them is
	// not below the index's root, as Amazon Linux's are.
	pkgs    map[string]pkgEntry
	outside bool
}

// resolve is the path below the repo of a package location read against a
// root (rpm spec §4.4 step 2): the root joined with the href, cleaned, so
// that Amazon Linux's ../../../../blobstore/<sha>/<file>.rpm resolves
// against the root's directory. It gives false for a path that leaves the
// repo's path space (above the upstream URL's path), or that could not be
// a key.
func resolve(root, href string) (string, bool) {
	if href == "" || strings.HasPrefix(href, "/") || strings.Contains(href, "://") {
		return "", false
	}
	p := path.Join(root, href)
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || store.ValidateKey(p) != nil {
		return "", false
	}
	return p, true
}

// parsePrimary reads a primary index, compressed with gzip, xz or zstd or
// not at all, into a table from the resolved path of each <package> to its
// name and checksum (rpm spec §4.4 step 2), starting from cost and within
// budget.
//
// The text is read as a stream with encoding/xml, under the bounds of §4.4
// step 3: at most textBound(budget) bytes of text, no token longer than
// maxToken, no element nested deeper than maxDepth, and the decompressors'
// own. Entries are added while the table costs no more than budget; once
// one makes the cost exceed it, the read stops there: the table is then
// larger than the whole LRU, which does not keep it and remembers the
// index as oversize instead (lookups.put).
//
// leftOut counts the packages kept out of the table: no location, a
// location with xml:base or one whose resolved path leaves the repo's path
// space, no checksum of a type the format verifies with, a field longer
// than maxField.
func parsePrimary(r io.Reader, root string, cost, budget int64) (t table, total int64, leftOut int, err error) {
	text, done, err := decompress(r, textBound(budget))
	if err != nil {
		return table{}, 0, 0, err
	}
	defer done()
	d := xml.NewDecoder(&tokenBound{r: text, skipFormat: true})
	t = table{pkgs: map[string]pkgEntry{}}
	var (
		depth              int
		inPkg              bool
		field              string // "name" or "checksum" while its text is read
		name, sumType, sum string
		href               string
		base, seen         bool
		long               bool // a field of the package is longer than maxField
	)
	for {
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			if depth != 0 || !seen {
				return table{}, 0, 0, errNotXML(io.ErrUnexpectedEOF)
			}
			return t, max(cost, 0), leftOut, nil
		}
		if err != nil {
			return table{}, 0, 0, errNotXML(err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if depth++; depth > maxDepth {
				return table{}, 0, 0, errDepth
			}
			switch {
			case depth == 1 && (seen || tok.Name.Space != "" || tok.Name.Local != "metadata"):
				return table{}, 0, 0, errors.New("rpm: the file is not a primary index")
			case depth == 1:
				seen = true
			case depth == 2 && tok.Name.Space == "" && tok.Name.Local == "package":
				inPkg, name, sumType, sum, href, base, long = true, "", "", "", "", false, false
			case depth == 3 && inPkg && tok.Name.Space == "":
				switch tok.Name.Local {
				case "name":
					field = "name"
				case "checksum":
					field, sumType = "checksum", attr(tok, "", "type")
				case "location":
					href, base = attr(tok, "", "href"), hasAttr(tok, "xml", "base")
					long = long || len(href) > maxField
				}
			}
		case xml.CharData:
			switch field {
			case "name":
				long = long || !addField(&name, tok)
			case "checksum":
				long = long || !addField(&sum, tok)
			}
		case xml.EndElement:
			switch {
			case depth == 3:
				field = ""
			case depth == 2 && inPkg:
				inPkg = false
				c, okSum := parseChecksum(sumType, sum)
				p, okPath := resolve(root, href)
				if !okSum || !okPath || base || long {
					leftOut++
					break
				}
				if _, dup := t.pkgs[p]; dup {
					break
				}
				name = strings.TrimSpace(name)
				t.pkgs[p] = pkgEntry{name: name, sum: c}
				t.outside = t.outside || !strings.HasPrefix(p, root)
				if cost += int64(len(p)+len(name)+len(c.hex)) + entryCost; cost > budget {
					// Past the budget: the LRU will not keep the table, so
					// reading further would only cost time.
					return t, cost, leftOut, nil
				}
			}
			depth--
		}
	}
}

// The bounds of an XML index (rpm spec §4.2, §4.4 step 3).
const (
	// maxToken is the longest token an XML index may hold: an element's
	// tag with its attributes, a run of character data, a comment, a CDATA
	// section or a processing instruction. encoding/xml holds
	// a whole token in memory, however long, so the text is refused before
	// a longer one reaches it. createrepo_c's longest tokens are
	// descriptions, a few KB.
	maxToken = 64 << 10
	// maxDepth is how deeply an XML index may nest its elements: primary.xml
	// nests five deep, repomd.xml three.
	maxDepth = 64
	// maxField is the longest text a reader keeps of one field: a package's
	// name, a checksum, a location, a size. encoding/xml hands over one
	// token per CDATA section and per run of text between comments, so the
	// token bound alone leaves a field made of many short ones growing up to
	// the text bound. An entry with a longer field is left out and counted.
	// RPM names are well under 256 bytes, a checksum is at most 128 hex
	// digits, and the longest location of the presets is under 200 bytes.
	maxField = 1 << 10
)

// addField appends a token of text to a field, and reports false when the
// field would then be longer than maxField, leaving it as it was.
func addField(field *string, tok []byte) bool {
	if len(*field)+len(tok) > maxField {
		return false
	}
	*field += string(tok)
	return true
}

var errDepth = fmt.Errorf("rpm: the index nests its elements deeper than %d", maxDepth)

// errToken is an index with a token longer than maxToken.
var errToken = fmt.Errorf("rpm: the index has a token longer than %d bytes", maxToken)

// errDirective is an index with a directive (<!DOCTYPE …>, <!ENTITY …>):
// createrepo_c never writes one, and encoding/xml reads a comment inside
// one as part of it, a '>' in the comment included, which a lexer of
// token boundaries could only follow by parsing a DTD. Refused whole, so
// that the token bound and encoding/xml never disagree on where a token
// ends (rpm spec §4.4 step 3).
var errDirective = errors.New("rpm: the index has a directive (<!DOCTYPE or <!ENTITY), which no repository metadata holds")

// lexState is where tokenBound is in the XML text.
type lexState int

const (
	lexText    lexState = iota // character data, or nothing yet
	lexOpen                    // just after '<'
	lexBang                    // after "<!": a comment, a CDATA section or a directive
	lexTag                     // an element's tag, up to its '>'
	lexComment                 // up to "-->"
	lexCDATA                   // up to "]]>"
	lexPI                      // a processing instruction, up to "?>"
)

// tokenBound is the text an XML reader is given, refused as soon as one of
// its tokens grows past maxToken (rpm spec §4.4 step 3): encoding/xml has no
// bound of its own, and reads a token whole before it hands it over, so a
// hostile index of one endless description or attribute would be held in
// memory up to the text's own bound. It follows the text with a small
// lexer of XML's token boundaries: '<' starts markup, and markup ends at
// the '>' of its kind, quotes, comments, CDATA sections and processing
// instructions understood. A directive is refused (errDirective).
//
// With skipFormat, the content of each <format> element is left out of
// what the XML reader is given: the reader then sees <format></format>.
// The primary reader keeps nothing of it, and it is most of a primary
// index's text (provides, requires, files): Oracle Linux 9's baseos/latest
// primary.xml is 1.09 GB of text, which encoding/xml takes about 10 seconds
// to tokenize, for a table of 3.6 MB. The content is not lexed: a
// </format> inside a comment or a CDATA section there ends it early, and
// what follows is read as it comes, which only a hand-written index would
// do, and which only costs the mirror the entries that follow.
type tokenBound struct {
	r          io.Reader
	skipFormat bool
	buf        []byte // what is read from r
	out        []byte // the bytes the next Read hands over
	end        error  // r's error, handed over once out is empty
	state      lexState
	run        int    // bytes of the current token so far
	quote      byte   // the quote an attribute value is open with, or 0
	tail       int    // how many of the closing delimiter's leading bytes were just read
	bang       []byte // the bytes after "<!" while it is not yet known whether they open a comment or a CDATA section
	head       []byte // the first bytes of a tag, to tell <format>
	skipping   bool   // inside <format>, looking for </format>
	match      int    // how much of </format> was just read
	err        error
}

// The element whose content skipFormat leaves out.
const (
	formatOpen  = "<format>"
	formatClose = "</format>"
)

func (t *tokenBound) Read(p []byte) (int, error) {
	for len(t.out) == 0 {
		if t.err != nil {
			return 0, t.err
		}
		if t.end != nil {
			t.err = t.end
			return 0, t.err
		}
		if t.buf == nil {
			t.buf = make([]byte, 32<<10)
		}
		n, err := t.r.Read(t.buf)
		t.out = t.out[:0]
		if lerr := t.scan(t.buf[:n]); lerr != nil {
			t.err = lerr
			return 0, lerr
		}
		t.end = err
	}
	n := copy(p, t.out)
	t.out = t.out[n:]
	return n, nil
}

// scan follows the token boundaries through b, and appends to out what the
// XML reader is given.
func (t *tokenBound) scan(b []byte) error {
	for i := 0; i < len(b); i++ {
		if t.skipping {
			// Up to </format>, not handed over and not lexed.
			if t.match == 0 {
				j := bytes.IndexByte(b[i:], '<')
				if j < 0 {
					break
				}
				i += j
			}
			if b[i] == formatClose[t.match] {
				t.match++
			} else if t.match = 0; b[i] == '<' {
				t.match = 1
			}
			if t.match == len(formatClose) {
				t.skipping, t.match = false, 0
				t.out = append(t.out, formatClose...)
			}
			continue
		}
		if t.state == lexText {
			// Character data runs to the next '<': it is handed over whole.
			j := bytes.IndexByte(b[i:], '<')
			if j < 0 {
				t.run += len(b) - i
				t.out = append(t.out, b[i:]...)
				break
			}
			t.run += j
			if t.run > maxToken {
				return errToken
			}
			t.out = append(t.out, b[i:i+j+1]...)
			i += j
			t.state, t.run, t.head = lexOpen, 1, append(t.head[:0], '<')
			continue
		}
		t.run++
		if t.run > maxToken {
			return errToken
		}
		t.out = append(t.out, b[i])
		if err := t.step(b[i]); err != nil {
			return err
		}
	}
	if t.run > maxToken {
		return errToken
	}
	return nil
}

// step moves the lexer over one byte of markup. It fails on a directive.
func (t *tokenBound) step(c byte) error {
	switch t.state {
	case lexOpen:
		t.head = append(t.head, c)
		switch c {
		case '!':
			t.state, t.bang = lexBang, t.bang[:0]
		case '?':
			t.state, t.tail = lexPI, 0
		default:
			t.state, t.quote = lexTag, 0
			t.tagByte(c)
		}
	case lexBang:
		t.bang = append(t.bang, c)
		switch {
		case string(t.bang) == "--":
			t.state, t.tail = lexComment, 0
		case string(t.bang) == "[CDATA[":
			t.state, t.tail = lexCDATA, 0
		case bytes.HasPrefix([]byte("--"), t.bang) || bytes.HasPrefix([]byte("[CDATA["), t.bang):
			// Still one or the other.
		default:
			return errDirective
		}
	case lexTag:
		if len(t.head) < len(formatOpen) {
			t.head = append(t.head, c)
		}
		t.tagByte(c)
	case lexComment:
		t.closeOn(c, '-', 2)
	case lexCDATA:
		t.closeOn(c, ']', 2)
	case lexPI:
		t.closeOn(c, '?', 1)
	}
	return nil
}

// tagByte is one byte of an element's tag: it ends at the first '>' outside
// a quoted attribute value.
func (t *tokenBound) tagByte(c byte) {
	switch {
	case t.quote != 0:
		if c == t.quote {
			t.quote = 0
		}
	case c == '"' || c == '\'':
		t.quote = c
	case c == '>':
		format := t.skipFormat && t.run == len(formatOpen) && string(t.head) == formatOpen
		t.close()
		t.skipping = format
	}
}

// closeOn ends a comment, a CDATA section or a processing instruction at a
// '>' that follows n bytes of mark.
func (t *tokenBound) closeOn(c, mark byte, n int) {
	switch {
	case c == '>' && t.tail >= n:
		t.close()
	case c == mark:
		t.tail++
	default:
		t.tail = 0
	}
}

// close ends the markup: what follows is character data, a new token.
func (t *tokenBound) close() {
	t.state, t.run, t.tail, t.quote = lexText, 0, 0, 0
}

// errNotXML wraps what encoding/xml says of a text it refuses.
func errNotXML(err error) error {
	if errors.Is(err, errToken) || errors.Is(err, errDirective) || errors.Is(err, errTextBound) || errors.Is(err, errOverhead) {
		return err
	}
	return fmt.Errorf("rpm: the index is not XML: %w", err)
}
```

Create `internal/format/rpm/rpm.go`:

```go
// Package rpm is the RPM repository format (rpm spec): a pull-through cache
// of the RHEL family (Rocky Linux, AlmaLinux, CentOS Stream, Fedora, Oracle
// Linux, Red Hat UBI, Amazon Linux 2023, EPEL) and of any repository laid
// out by createrepo_c. repomd.xml is the anchor: it is revalidated, every
// index file it names is served as the immutable object of the checksum
// the served repomd.xml gives, and every package file is verified against
// the checksum of a primary index a served repomd.xml names (§2, §4).
package rpm

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// Format is the RPM repository format (format.Format).
type Format struct {
	deps    format.Deps
	now     func() time.Time
	events  *onceEvents
	gens    *registry
	lookups *lookups
	whole   *fillSet // the zchunk indexes filled whole (fillWhole)
	sums    *sumMemo // held bytes compared with a sha512 or sha1 (holdsSum)
}

// New builds the format. The size of the lookup LRU is rpm.index_cache
// (§5.2), or its default when the format is built without a configuration
// (client-config).
func New(d format.Deps) *Format {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	size := config.DefaultRPMIndexCache
	if d.Config != nil && d.Config.RPM.IndexCache > 0 {
		size = d.Config.RPM.IndexCache
	}
	l := newLookups(int64(size))
	l.now = now
	return &Format{
		deps: d, now: now, events: newOnceEvents(d.Events, now),
		gens: newRegistry(), lookups: l, whole: newFillSet(maxWholeFills, now), sums: &sumMemo{},
	}
}

// Name is the format's name in the configuration.
func (f *Format) Name() string { return config.FormatRPM }

// PackageName is the package a key belongs to, for the index (§6): "" for
// a key that is not a package file.
func (f *Format) PackageName(key string) string {
	l := classify(key)
	if l.class != classPackage {
		return ""
	}
	return f.packageName(l.path)
}

// Guides are the rpm integration guides of §7.
func (f *Format) Guides() []guides.Template { return Templates() }

// Handler serves one rpm repo. The request's path has the repo prefix
// stripped, so it starts with "/".
func (f *Format) Handler(repo *config.Repo) http.Handler {
	return &repoHandler{f: f, repo: repo}
}
```

Create `internal/format/rpm/handler.go`:

```go
package rpm

import (
	"context"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// class is what the format does with a path (rpm spec §4.1).
type class int

const (
	// classListing is a path that ends in "/", the repo root among them,
	// or whose last segment names a directory (dirName): proxied, never
	// stored.
	classListing class = iota
	// classAnchor is <root>repodata/repomd.xml and its signature files: a
	// revalidated object; each repomd.xml served is noted for the lookups
	// (§4.2).
	classAnchor
	// classIndex is any other file under <root>repodata/: an immutable file
	// resolved through a served repomd.xml (§4.3).
	classIndex
	// classPackage is a file whose name ends in .rpm: an immutable file
	// verified through a served primary index (§4.4).
	classPackage
	// classOther is anything else: a signing key, a .repo file, Amazon's
	// mirror.list, .treeinfo (a revalidated object, as raw, §4.5).
	classOther
)

func (c class) String() string {
	switch c {
	case classListing:
		return "listing"
	case classAnchor:
		return "anchor"
	case classIndex:
		return "index"
	case classPackage:
		return "package"
	}
	return "other"
}

// The anchor's files, relative to a root (§4.1).
const (
	repomdRel    = "repodata/repomd.xml"
	repomdAscRel = "repodata/repomd.xml.asc"
	repomdKeyRel = "repodata/repomd.xml.key"
	repodataDir  = "repodata/"
)

// location is a path of the repo split the way the classes need it. Every
// field is a decoded path: the upstream URL is built from them, never from
// the request's spelling (spec §4, raw's rule).
type location struct {
	path  string // the whole path below the repo prefix, without the leading "/"
	class class
	// root is everything before the repodata/ segment of an anchor or an
	// index path: "" or a path ending in "/". rel is the rest, from
	// repodata/ on.
	root, rel string
	name      string // the last segment
}

// classify sorts a path into its class, in the order of §4.1: listing,
// anchor, index, package, other. <root> is everything before the last
// repodata/ segment, under any prefix, so every preset's layout is sorted
// by the same rules.
//
// A listing is not only a path that ends in "/": a path whose last segment
// names a directory (dirName) is one too, as apk's rule has it (apk spec
// §4.1, §12). A directory stored as an object would sit at the key that is
// the parent of every key below it, and the store could then hold none of
// them. The signing keys the upstreams keep beside their repositories are
// the exception the spec names as other-class files (§4.1, §4.5): Rocky's
// RPM-GPG-KEY-Rocky-9, PGDG's PGDG-RPM-GPG-KEY-RHEL and Docker's and
// HashiCorp's gpg have no extension, and a CI job with no internet access
// fetches them through the mirror, so they are kept (keyName).
func classify(p string) location {
	l := location{path: p}
	if p == "" || strings.HasSuffix(p, "/") {
		l.class = classListing
		return l
	}
	l.name = lastSegment(p)
	if dirName(l.name) && !keyName(l.name) {
		l.class = classListing
		return l
	}
	if i := strings.LastIndex("/"+p, "/"+repodataDir); i >= 0 {
		l.root, l.rel = p[:i], p[i:]
		switch l.rel {
		case repomdRel, repomdAscRel, repomdKeyRel:
			l.class = classAnchor
		default:
			l.class = classIndex
		}
		return l
	}
	if strings.HasSuffix(l.name, ".rpm") {
		l.class = classPackage
		return l
	}
	l.class = classOther
	return l
}

// dirName reports whether a last segment names a directory rather than a
// file: it has no ".", or what follows its last "." is digits alone, a
// version rather than an extension (apk spec §4.1). That covers the
// directories of every preset's layout: 9.8, BaseOS, x86_64, os, Packages,
// 10-stream, OL9, al2023, the guids and the blobstore's sha256s.
func dirName(name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i < 0 {
		return true
	}
	ext := name[i+1:]
	return ext != "" && strings.Trim(ext, "0123456789") == ""
}

// keyName reports whether a name without an extension is a signing key the
// upstreams publish beside their repositories: RPM-GPG-KEY-*, and the gpg
// of Docker's and HashiCorp's repositories.
func keyName(name string) bool {
	return name == "gpg" || strings.Contains(name, "GPG-KEY")
}

// escapePath is the escaped form of a decoded path: "/" stays a separator,
// and a space, a '#' or a '?' in a name is escaped, so that the upstream is
// asked for the one object the key names (raw's rule, spec §4).
func escapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// Content types, used when the upstream sends none.
const (
	xmlType     = "application/xml"
	rpmType     = "application/x-rpm"
	octetStream = "application/octet-stream"
)

// contentType is what a file is labelled with when the upstream says
// nothing, from its name.
func contentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".rpm"):
		return rpmType
	case strings.HasSuffix(name, ".xml"):
		return xmlType
	case strings.HasSuffix(name, ".gz"):
		return "application/gzip"
	case strings.HasSuffix(name, ".xz"):
		return "application/x-xz"
	case strings.HasSuffix(name, ".zst"):
		return "application/zstd"
	case strings.HasSuffix(name, ".bz2"):
		return "application/x-bzip2"
	case strings.HasSuffix(name, ".asc"):
		return "application/pgp-signature"
	case strings.HasSuffix(name, ".key"):
		return "application/pgp-keys"
	}
	return octetStream
}

type repoHandler struct {
	f    *Format
	repo *config.Repo
}

func (h *repoHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Read-only (§2): a write is refused before anything is looked up. A
		// refused method has no result (step-1 spec §6.8).
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed: this repository is a read-only mirror", http.StatusMethodNotAllowed)
		h.record(r, cache.Outcome{Status: http.StatusMethodNotAllowed}, start)
		return
	}
	// The key is the decoded path, and every upstream URL is built from it,
	// never from the request's spelling (§4, raw's rule). A path that cannot
	// be a key answers 400 before any upstream is asked; the one trailing
	// slash of a listing is not part of the key, and the repo root is the
	// only empty path.
	p := strings.TrimPrefix(r.URL.Path, "/")
	if key := strings.TrimSuffix(p, "/"); key != "" || p != "" {
		if err := store.ValidateKey(key); err != nil {
			h.record(r, cache.Fail(w, http.StatusBadRequest, cache.Result(""), "", "that path cannot name an object here"), start)
			return
		}
	}
	l := classify(p)
	switch l.class {
	case classListing:
		h.f.deps.Engine.ServePassthrough(w, r, h.otherRequest(l))
	case classAnchor:
		h.serveAnchor(w, r, l, start)
	case classIndex:
		h.serveIndex(w, r, l, start)
	case classPackage:
		h.servePackage(w, r, l, start)
	default:
		if cache.Denied(h.repo, l.name) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		h.f.deps.Engine.ServeRevalidated(w, r, h.otherRequest(l))
	}
}

// otherRequest describes a revalidated object that is served as it is
// stored: an other-class file, and a listing. Pins match the path, as
// raw's do (§5.3), and so does the engine's deny check; the format checks
// the deny list against the file name before (§5.3: "the file name for
// every other path").
func (h *repoHandler) otherRequest(l location) cache.LookupRequest {
	return cache.LookupRequest{
		Repo: h.repo, Name: l.path, Key: l.path, Kind: store.KindRaw,
		URL:         func(up *config.Upstream) string { return up.URL + escapePath(l.path) },
		ContentType: contentType(l.name),
	}
}

// serveAnchor answers repomd.xml, repomd.xml.asc and repomd.xml.key (§4.2):
// pages, each revalidated every ttl on its own, served stale while the
// upstream is down, from the store with sendfile. Once served, the
// generation of repomd.xml the store holds is noted for the lookups of its
// root.
//
// The root is marked served under each upstream that may answer for it
// before the serve, not after, as apk's index is (apk spec §12): the engine
// may write the last bytes of a fill straight to the socket, so dnf can hold
// the whole repomd.xml, and ask for its primary index and its packages,
// before ServeRevalidated returns. Their lookups then find the root known,
// and wait for the fill to commit (storedRepomd). A mark this request made
// is taken back when the serve failed, or came from another upstream,
// unless a serve from that upstream confirmed it meanwhile.
func (h *repoHandler) serveAnchor(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if cache.Denied(h.repo, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	q := h.otherRequest(l)
	q.Kind = store.KindPage
	aw := &anchorWriter{ResponseWriter: w, maxAge: h.anchorMaxAge(l.path)}
	if l.rel != repomdRel {
		h.f.deps.Engine.ServeRevalidated(aw, r, q)
		return
	}
	var marked []genKey
	for _, up := range cache.Candidates(h.repo, l.path) {
		if k := (genKey{repo: h.repo.Name, upstream: up.Name, root: l.root}); h.f.gens.mark(k) {
			marked = append(marked, k)
		}
	}
	out := h.f.deps.Engine.ServeRevalidated(aw, r, q)
	served := ""
	switch out.Status {
	case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
		served = out.Upstream
	}
	for _, k := range marked {
		if k.upstream != served {
			h.f.gens.unmark(k)
		}
	}
	if up := h.upstream(served); up != nil {
		h.noteServed(r.Context(), up, l.root)
	}
}

// noteServed notes a repomd.xml served for an upstream (§4.2), and the
// generation the store holds now: the sha256 of the stored bytes, read from
// the sidecar without fetching anything. The fill of this very request may
// still be committing, over the copy before or where there was none: it is
// waited for first (cache.Settle), so that the generation noted is the one
// the client was served. The generation's table is read at once: a
// repomd.xml is small, and an older generation is a lookup source only
// while its table is held, so a client that fetched this one keeps its
// index files resolved after the next push.
func (h *repoHandler) noteServed(ctx context.Context, up *config.Upstream, root string) {
	k := genKey{repo: h.repo.Name, upstream: up.Name, root: root}
	// Marked before the serve (serveAnchor), but a lookup that found no copy
	// meanwhile may have dropped it.
	h.f.gens.served(k)
	if _, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: repomdPath(root)}); err != nil {
		return
	}
	obj, m, err := h.storedRepomd(ctx, up, root)
	if err != nil {
		return
	}
	obj.Close()
	h.f.gens.note(k, m.SHA256)
	h.repomdTable(ctx, up, root, m.SHA256)
}

// maxAnchorAge caps the max-age of a repomd.xml for a long ttl.
const maxAnchorAge = time.Hour

// anchorMaxAge is the max-age the anchor's files go out with (§4.2): the
// shortest ttl of the upstreams that may answer for them, capped at an
// hour. The upstream's own cache headers do not lengthen it.
func (h *repoHandler) anchorMaxAge(p string) time.Duration {
	age := maxAnchorAge
	for _, up := range cache.Candidates(h.repo, p) {
		if !up.TTL.Forever && up.TTL.D < age {
			age = max(up.TTL.D, 0)
		}
	}
	return age
}

// anchorWriter sets the Cache-Control of an anchor's file on an answer that
// carries it (a 200, a 206 or a 304) and on no error: a 502 must not be
// kept by a cache in front of the mirror. It keeps the engine's sendfile
// path. It is apk's indexWriter (apk spec §4.2).
type anchorWriter struct {
	http.ResponseWriter
	maxAge  time.Duration
	written bool
}

func (w *anchorWriter) WriteHeader(status int) {
	if !w.written {
		w.written = true
		switch status {
		case http.StatusOK, http.StatusPartialContent, http.StatusNotModified:
			w.Header().Set("Cache-Control", "max-age="+strconv.FormatInt(int64(w.maxAge/time.Second), 10))
		}
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *anchorWriter) Write(p []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

// ReadFrom hands the reader to the underlying writer, so that a file from
// the store still goes out through sendfile.
func (w *anchorWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}

func (w *anchorWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *anchorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// serveIndex answers an index file (§4.3): the path, relative to its root,
// is looked up in the tables of the root's noted generations of
// repomd.xml, newest first, per upstream in order, and served as the
// immutable file of the checksum the first one that lists it gives. A
// client therefore gets the exact bytes its repomd.xml named. A path no
// noted generation lists is proxied uncached: the client verifies it
// against its own repomd.xml.
//
// A copy held under the path whose sha256 is not the one the table gives
// is another generation's, which an upstream that reuses an index file's
// name leaves (§11): the file is proxied rather than served from it.
func (h *repoHandler) serveIndex(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	if cache.Denied(h.repo, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	up, e, ok := h.indexEntry(r.Context(), l)
	if !ok {
		q := h.otherRequest(l)
		q.Kind = store.KindFile
		h.f.deps.Engine.ServePassthrough(w, r, q)
		return
	}
	q := cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: l.path,
		ContentType: contentType(l.name),
		Resolve: func(context.Context) (string, string, error) {
			return up.URL + escapePath(l.path), e.sum.String(), nil
		},
	}
	held := h.held(r.Context(), up, l.path)
	if !held && r.Method == http.MethodGet && r.Header.Get("Range") != "" {
		h.fillWhole(r.Context(), q, up, l, e)
	}
	if held {
		held := q
		held.Resolve = func(context.Context) (string, string, error) { return "", "", cache.ErrNotFound }
		if obj, m, err := h.f.deps.Engine.OpenFile(r.Context(), held); err == nil {
			same, err := h.f.holdsSum(obj, m, e.sum)
			obj.Close()
			if err == nil && !same {
				h.f.events.add("reused\x00"+h.repo.Name, "info", h.repo.Name, up.Name,
					"%s is held with other bytes than the repomd.xml the mirror served names (the upstream reuses index file names): proxied, not cached; so is every other such file of this repo", l.path)
				p := h.otherRequest(l)
				p.Kind = store.KindFile
				h.f.deps.Engine.ServePassthrough(w, r, p)
				return
			}
		}
	}
	h.f.deps.Engine.ServeFile(w, r, q)
}

// fillWhole fetches a zchunk index whole in the background. A range of a
// file not held is proxied (step-1 spec §6.6), and dnf reads the zchunk form
// of an index (primary.xml.zck, Fedora's) by ranges only, so none of its
// requests would ever store it: the file is fetched whole, verified, shared
// with any other fill of it, while the range is proxied, and the next
// client's ranges are hits.
//
// A client names the path, not what is fetched, so that a range costs no
// more than the file it names: only a .zck file that a served repomd.xml
// lists with a <size> is fetched so (indexEntry found it), once per repo,
// upstream, path and checksum while the memory of maxWholeFills of them
// holds it (fillSet), and the fill reads at most that size (sizeVerifier).
// A fill that failed is tried again at the first range fetchRetry after.
// Any other range of a file not held is proxied only.
func (h *repoHandler) fillWhole(ctx context.Context, q cache.FileRequest, up *config.Upstream, l location, e dataEntry) {
	if !strings.HasSuffix(l.name, ".zck") || e.size <= 0 {
		return
	}
	end, ok := h.f.whole.start(h.repo.Name + "\x00" + up.Name + "\x00" + l.path + "\x00" + e.sum.String())
	if !ok {
		return
	}
	u := up.URL + escapePath(l.path)
	q.Resolve = nil
	q.ResolveVerifier = func(context.Context) (string, cache.Verifier, error) { return u, newSizeVerifier(e), nil }
	go func(ctx context.Context) {
		obj, _, err := h.f.deps.Engine.OpenFile(ctx, q)
		if err == nil {
			obj.Close()
		}
		end(err)
	}(context.WithoutCancel(ctx))
}

// servePackage answers a package file (§4.4). A file held under one of the
// repo's upstreams is served from the store with no index read. On a miss
// the primary indexes of the repomd.xml generations the mirror served say
// which upstream lists it, with which checksum; a file none of them lists
// is proxied from the first upstream, not stored (§4.4 step 6).
func (h *repoHandler) servePackage(w http.ResponseWriter, r *http.Request, l location, start time.Time) {
	pkg := h.f.packageName(l.path)
	if cache.Denied(h.repo, pkg, l.name) {
		h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
		return
	}
	for _, up := range h.repo.Upstreams {
		if h.held(r.Context(), up, l.path) {
			h.serveFile(w, r, l, pkg, up, func(ctx context.Context) (string, string, error) {
				// The copy went between the look and the serve: the lookup
				// decides, for this upstream only, since the fill stores
				// under it.
				if m, ok := h.lookup(ctx, l); ok && m.up == up {
					return m.url, m.e.sum.String(), nil
				}
				return "", "", cache.ErrNotFound
			})
			return
		}
	}
	if m, ok := h.lookup(r.Context(), l); ok {
		// The table's name is the package's, which the cut of the file name
		// gave before when no table was held (§6): a name it differs from
		// is checked too.
		if m.e.name != "" && m.e.name != pkg && cache.Denied(h.repo, m.e.name) {
			h.fail(w, r, http.StatusForbidden, cache.Refused, "blocked by the deny list", start)
			return
		}
		name := m.e.name
		if name == "" {
			name = pkg
		}
		h.serveFile(w, r, l, name, m.up, func(context.Context) (string, string, error) {
			return m.url, m.e.sum.String(), nil
		})
		return
	}
	// No match (§4.4 step 6): a client whose metadata did not come through
	// the mirror, an index no longer held upstream, a start since the last
	// dnf makecache, or an entry the table left out. dnf verifies the file
	// with gpgcheck. One event per repo per start, naming the first such
	// file: a stream of unlisted paths must not flush the events ring,
	// which is 50 entries (internal/metrics/events.go), of everything else
	// an operator wants to see.
	h.f.events.add("unlisted\x00"+h.repo.Name, "info", h.repo.Name, "",
		"%s is listed in no primary index the mirror served: proxied, not cached; so is every other such file of this repo, each in the request log (run dnf makecache through the mirror)", l.path)
	q := h.otherRequest(l)
	q.Kind, q.Package = store.KindFile, pkg
	h.f.deps.Engine.ServePassthrough(w, r, q)
}

// serveFile serves a package file through the engine, which answers and
// counts the request, the deny list included.
func (h *repoHandler) serveFile(w http.ResponseWriter, r *http.Request, l location, pkg string, up *config.Upstream, resolve func(context.Context) (string, string, error)) {
	h.f.deps.Engine.ServeFile(w, r, cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: l.path, Kind: store.KindFile, Package: h.pinName(up, pkg, l.path),
		ContentType: rpmType, Resolve: resolve,
	})
}

// pinName is the name the engine's pin check matches for a package file of
// an upstream (cache.Candidate): the package's name when the upstream is a
// candidate for it, as every upstream without names is, and the file's
// path otherwise, which the names of a path-pinned upstream (9/acme/*)
// match (§5.3, apk spec §12). The name is also what the store's sidecar
// records.
func (h *repoHandler) pinName(up *config.Upstream, pkg, path string) string {
	if pkg != "" && cache.Candidate(h.repo, up.Name, pkg) != nil {
		return pkg
	}
	return path
}

// held reports whether the store holds an object under an upstream, without
// reading an index, fetching anything or recording an access stamp: the
// serve that follows records the hit's one stamp.
func (h *repoHandler) held(ctx context.Context, up *config.Upstream, key string) bool {
	return h.f.deps.Engine.Held(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: key})
}

// upstream returns the repo's upstream of that name, or nil.
func (h *repoHandler) upstream(name string) *config.Upstream {
	for _, up := range h.repo.Upstreams {
		if up.Name == name {
			return up
		}
	}
	return nil
}

func (h *repoHandler) fail(w http.ResponseWriter, r *http.Request, status int, res cache.Result, msg string, start time.Time) {
	h.record(r, cache.Fail(w, status, res, "", msg), start)
}

func (h *repoHandler) record(r *http.Request, out cache.Outcome, start time.Time) {
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
}

// maxWholeFills bounds the memory of the zchunk indexes fillWhole fetched:
// past this many, the oldest is forgotten, and is fetched again at most
// once more should a range ask for it.
const maxWholeFills = 4096

// fillSet remembers the fills fillWhole started: one running, or done, is
// not started again; one that failed is started again fetchRetry after it
// failed. It holds at most max keys, the oldest forgotten first.
type fillSet struct {
	mu    sync.Mutex
	fills map[string]*fillState
	order []string // a ring of the keys, oldest at next once full
	next  int
	max   int
	now   func() time.Time
}

// fillState is one fill: failed is when it failed, zero while it runs and
// once it succeeded.
type fillState struct{ failed time.Time }

func newFillSet(max int, now func() time.Time) *fillSet {
	return &fillSet{fills: map[string]*fillState{}, max: max, now: now}
}

// start reports whether a fill of key starts now, and remembers it as
// running; end records how it ended.
func (s *fillSet) start(key string) (end func(error), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.fills[key]
	switch {
	case f == nil:
		if len(s.order) < s.max {
			s.order = append(s.order, key)
		} else {
			delete(s.fills, s.order[s.next])
			s.order[s.next] = key
			s.next = (s.next + 1) % s.max
		}
		f = &fillState{}
		s.fills[key] = f
	case f.failed.IsZero() || s.now().Sub(f.failed) < fetchRetry:
		return nil, false
	default:
		f.failed = time.Time{}
	}
	return func(err error) {
		if err != nil {
			s.mu.Lock()
			f.failed = s.now()
			s.mu.Unlock()
		}
	}, true
}

// holdsSum reports whether a held object's bytes are those a checksum
// names (rpm spec §11): for a sha256, the digest the sidecar records; for a
// sha512 or a sha1, the bytes hashed with that algorithm, the object then
// read again from its start. What a hash found is remembered by the stored
// sha256 and the checksum (sumMemo), so that a hit is hashed once. Until
// the memo holds it, requests that ask at once each hash the whole file:
// no preset's upstream gives a sha512 or sha1 index checksum, so the work
// is not shared.
func (f *Format) holdsSum(obj store.Object, m *store.Meta, c checksum) (bool, error) {
	if c.algo == algoSHA256 {
		return m.SHA256 == c.hex, nil
	}
	k := m.SHA256 + "\x00" + c.String()
	if same, ok := f.sums.get(k); ok {
		return same, nil
	}
	hs := newHash(c.algo)
	if _, err := io.Copy(hs, obj); err != nil {
		return false, err
	}
	if _, err := obj.Seek(0, io.SeekStart); err != nil {
		return false, err
	}
	same := hex.EncodeToString(hs.Sum(nil)) == c.hex
	f.sums.put(k, same)
	return same, nil
}

// maxSums bounds sumMemo: past it, it is cleared at once.
const maxSums = 4096

// sumMemo remembers whether stored bytes, by their sha256, are those a
// sha512 or sha1 checksum names (holdsSum).
type sumMemo struct {
	mu   sync.Mutex
	same map[string]bool
}

func (s *sumMemo) get(k string) (same, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	same, ok = s.same[k]
	return same, ok
}

func (s *sumMemo) put(k string, same bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.same == nil || len(s.same) >= maxSums {
		s.same = map[string]bool{}
	}
	s.same[k] = same
}

// sizeVerifier checks a zchunk index filled whole (fillWhole) against its
// repomd.xml entry: the checksum, and the size, past which it refuses the
// file at once, so that the fill reads no more than the entry gives (rpm
// spec §4.3).
type sizeVerifier struct {
	want checksum
	size int64
	n    int64
	h    hash.Hash
}

func newSizeVerifier(e dataEntry) *sizeVerifier {
	return &sizeVerifier{want: e.sum, size: e.size, h: newHash(e.sum.algo)}
}

func (v *sizeVerifier) Write(p []byte) (int, error) {
	if v.n += int64(len(p)); v.n > v.size {
		return 0, fmt.Errorf("rpm: the upstream sent more than the %d bytes repomd.xml gives", v.size)
	}
	return v.h.Write(p)
}

func (v *sizeVerifier) Verify() error {
	if v.n != v.size {
		return fmt.Errorf("rpm: the upstream sent %d bytes, repomd.xml gives %d", v.n, v.size)
	}
	if got := hex.EncodeToString(v.h.Sum(nil)); got != v.want.hex {
		return fmt.Errorf("rpm: got %s %s, repomd.xml gives %s", v.want.algo, got, v.want.hex)
	}
	return nil
}

// Name is what the sidecar's Verified records: the checksum's type, as for
// a file the engine checks against a hash.
func (v *sizeVerifier) Name() string { return v.want.algo }
```

Create `internal/format/rpm/lookup.go`:

```go
package rpm

import (
	"cmp"
	"container/list"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The LRU's keys: a repomd.xml's table by the sha256 of its bytes, a
// primary index's by the checksum its repomd.xml gives it (§4.4 step 3)
// and the root it is read against, since its table holds the paths its
// locations resolve to below that root: Rocky's 9/ and 9.6/ serve the same
// primary.xml, whose packages are two sets of paths.
func repomdKey(sum string) string { return "repomd\x00" + sum }
func primaryKey(root string, c checksum) string {
	return "primary\x00" + root + "\x00" + c.String()
}

// repomdPath is the path of a root's repomd.xml.
func repomdPath(root string) string { return root + repomdRel }
func isCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
func eventKey(what, repo, k string) string { return what + "\x00" + repo + "\x00" + k }

// testHookSettleWait is called when storedRepomd enters Settle: for testing
// only, nil in production.
var testHookSettleWait func(string)

// match is where a package file is found (§4.4 step 5): the upstream whose
// primary index listed it, the URL to fetch, and the entry to verify it
// against.
type match struct {
	up  *config.Upstream
	url string
	e   pkgEntry
}

// errGone is a generation whose bytes the store no longer holds: the
// repomd.xml was revalidated to newer bytes since, and the table of these
// has left the LRU. An older generation is a lookup source only while its
// table is held (§4.4 step 4). It is not a failure, and raises no event.
var errGone = errors.New("rpm: that generation of repomd.xml is no longer held")

// generations are the noted generations of a root's repomd.xml for an
// upstream, newest first, as a lookup sees them (§4.2, §4.4 step 4).
//
// The newest generation is the one the store holds: only a serve writes a
// repomd.xml to the store, so for a root served since start the stored copy
// is the last one served. It is noted here, and not only when served,
// because a fill commits after its client was answered: a lookup that
// follows dnf's fetch of repomd.xml at once must find the bytes that fetch
// got. The lookup notes and drops only the registry entry it saw (noteIf,
// dropIf), and only a root whose repomd.xml the store no longer holds is
// dropped: a client that left while its lookup waited, or a store that
// failed to open the copy, skips the root for this request.
func (h *repoHandler) generations(ctx context.Context, up *config.Upstream, root string) []string {
	k := genKey{repo: h.repo.Name, upstream: up.Name, root: root}
	genl, ok := h.f.gens.entry(k)
	if !ok {
		return nil
	}
	obj, m, err := h.storedRepomd(ctx, up, root)
	if errors.Is(err, cache.ErrNotFound) {
		h.f.gens.dropIf(k, genl)
		return nil
	}
	if err != nil {
		return nil
	}
	obj.Close()
	if !h.f.gens.noteIf(k, genl, m.SHA256) {
		return nil
	}
	return h.f.gens.of(k)
}

// indexEntry is the lookup of an index file (§4.3): the path, relative to
// its root, in the tables of the root's noted generations of repomd.xml,
// newest first, per upstream in order.
//
// After a push, the revalidation of repomd.xml fills the new generation over
// the copy the store holds, and commits after its last byte went to dnf,
// which asks for the new index files at once: the copy the lookup reads
// then is the old generation, which lists none of them. A path no noted
// generation lists is therefore looked up once more after the downloads of
// the root's repomd.xml in progress, if any, ended (cache.Settle), rather
// than proxied.
func (h *repoHandler) indexEntry(ctx context.Context, l location) (*config.Upstream, dataEntry, bool) {
	find := func() (*config.Upstream, dataEntry, bool) {
		for _, up := range h.repo.Upstreams {
			for _, sum := range h.generations(ctx, up, l.root) {
				t, err := h.repomdTable(ctx, up, l.root, sum)
				if err != nil {
					continue
				}
				if e, ok := t.data[l.rel]; ok {
					return up, e, true
				}
			}
		}
		return nil, dataEntry{}, false
	}
	if up, e, ok := find(); ok {
		return up, e, true
	}
	waited := false
	for _, up := range h.repo.Upstreams {
		if !h.f.gens.known(genKey{repo: h.repo.Name, upstream: up.Name, root: l.root}) {
			continue
		}
		w, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: repomdPath(l.root)})
		if err != nil {
			return nil, dataEntry{}, false
		}
		waited = waited || w
	}
	if !waited {
		return nil, dataEntry{}, false
	}
	return find()
}

// lookup is steps 1 to 5 of §4.4: the first primary table that lists the
// file gives the match.
//
// The candidates are first the roots with noted generations that are a
// prefix of the path, longest first; within a root, its generations newest
// first, across the repo's upstreams in order. An older generation is a
// candidate only through the tables the LRU holds, or remembers (step 4):
// its primary index is never parsed or fetched again, so that a made-up
// path costs at most one read per root, that of its newest generation,
// however many generations the root has. Amazon Linux's packages are
// not below their root (../../../../blobstore/<sha>/), so a root also
// qualifies when its table lists the path: the other roots of the repo are
// then scanned in the order of their last serve (outOfRoot).
func (h *repoHandler) lookup(ctx context.Context, l location) (match, bool) {
	below := map[string]bool{}
	for _, root := range prefixes(l.path) {
		if !h.f.gens.hasRoot(h.repo.Name, root) {
			continue
		}
		below[root] = true
		for _, up := range h.repo.Upstreams {
			k := genKey{repo: h.repo.Name, upstream: up.Name, root: root}
			for i, sum := range h.generations(ctx, up, root) {
				if i > 0 && h.gone(k, sum) {
					continue
				}
				if m, ok := h.find(ctx, k, up, sum, l.path, olderLoads(i, nil)); ok {
					return m, true
				}
			}
		}
	}
	return h.outOfRoot(ctx, l, below)
}

// outOfRoot is the scan of §4.4 step 1 for a package no root above it
// lists: the repo's other roots, the one served last first. It is bounded
// by what the LRU holds, so that a stream of made-up paths does not parse
// every primary index of the repo for each: the tables it holds are looked
// in, at most one root whose tables it does not hold is read per request,
// and a root whose last table read lists nothing outside it (every preset
// but Amazon Linux) is not looked in at all. An older generation is read
// only from the tables held, as in lookup.
func (h *repoHandler) outOfRoot(ctx context.Context, l location, below map[string]bool) (match, bool) {
	loads := 1
	for _, k := range h.f.gens.byLastServe(h.repo.Name) {
		if below[k.root] || h.f.gens.inside(k) {
			continue
		}
		up := h.upstream(k.upstream)
		if up == nil {
			continue
		}
		for i, sum := range h.f.gens.of(k) {
			if i > 0 && h.gone(k, sum) {
				continue
			}
			if m, ok := h.find(ctx, k, up, sum, l.path, olderLoads(i, &loads)); ok {
				return m, true
			}
		}
	}
	return match{}, false
}

// olderLoads is the load budget of the i-th generation of a root, newest
// first: loads for the newest, none for an older one, whose tables are
// looked in only while the LRU holds them (rpm spec §4.4 step 4).
func olderLoads(i int, loads *int) *int {
	if i > 0 {
		return new(int)
	}
	return loads
}

// gone reports whether an older generation of a root is no lookup source
// any more, and forgets it then: the LRU neither holds nor remembers its
// repomd.xml table, which could only be read again from the store's copy,
// a newer generation's now (rpm spec §4.4 step 4).
func (h *repoHandler) gone(k genKey, sum string) bool {
	if _, ok := h.f.lookups.peek(repomdKey(sum)); ok || h.f.lookups.remembered(repomdKey(sum)) {
		return false
	}
	h.f.gens.forget(k, sum)
	return true
}

// find looks a path up in the primary table of one generation of a root.
// With loads set, a generation whose tables the LRU does not hold, or does
// not remember as unreadable, is read only while *loads is positive, and
// counts against it.
func (h *repoHandler) find(ctx context.Context, k genKey, up *config.Upstream, sum, p string, loads *int) (match, bool) {
	root := k.root
	if loads != nil && !h.tablesKnown(root, sum) {
		if *loads <= 0 {
			return match{}, false
		}
		*loads--
	}
	rt, err := h.repomdTable(ctx, up, root, sum)
	if err != nil || rt.primary == nil {
		return match{}, false
	}
	pt, err := h.primaryTable(ctx, up, root, *rt.primary)
	if err != nil {
		return match{}, false
	}
	h.f.gens.setInside(k, sum, !pt.outside)
	if e, ok := pt.pkgs[p]; ok {
		return match{up: up, url: up.URL + escapePath(p), e: e}, true
	}
	return match{}, false
}

// tablesKnown reports whether the tables of a generation are held, or
// remembered as unreadable or oversize, so that reading them costs no parse.
func (h *repoHandler) tablesKnown(root, sum string) bool {
	rt, ok := h.f.lookups.peek(repomdKey(sum))
	if !ok {
		return h.f.lookups.remembered(repomdKey(sum))
	}
	if rt.primary == nil {
		return true
	}
	k := primaryKey(root, rt.primary.sum)
	_, ok = h.f.lookups.peek(k)
	return ok || h.f.lookups.remembered(k)
}

// repomdTable returns the table of one generation of a root's repomd.xml:
// from the LRU, else parsed from the store's copy when it is still that
// generation. A generation no longer held is forgotten.
func (h *repoHandler) repomdTable(ctx context.Context, up *config.Upstream, root, sum string) (table, error) {
	key := repomdKey(sum)
	if t, ok := h.f.lookups.get(key); ok {
		return t, nil
	}
	// The load is shared by every request that needs this repomd.xml: one
	// that leaves must not fail the others.
	ctxNoCancel := context.WithoutCancel(ctx)
	t, err := h.f.lookups.load(ctx, key, func() (table, int64, error) {
		return h.readRepomd(ctxNoCancel, up, root, sum)
	})
	switch {
	case errors.Is(err, errGone):
		h.f.gens.forget(genKey{repo: h.repo.Name, upstream: up.Name, root: root}, sum)
	case err != nil && !isCanceled(err):
		h.f.events.add(eventKey("repomd", h.repo.Name, sum), "warn", h.repo.Name, up.Name,
			"the repomd.xml of %s (sha256 %.12s) could not be read for lookups (%v): it is served as the upstream wrote it, and the index and package files it names are proxied, not cached",
			rootName(root), sum, err)
	}
	return t, err
}

// readRepomd parses the store's copy of a root's repomd.xml, if it holds
// that generation (§4.2). The copy is opened through the engine, whose
// Resolve here refuses to fetch.
func (h *repoHandler) readRepomd(ctx context.Context, up *config.Upstream, root, sum string) (table, int64, error) {
	obj, m, err := h.storedRepomd(ctx, up, root)
	switch {
	case errors.Is(err, cache.ErrNotFound):
		return table{}, 0, errGone
	case err != nil:
		return table{}, 0, err
	}
	defer obj.Close()
	if m.SHA256 != sum {
		return table{}, 0, errGone
	}
	rd := &readFailure{r: obj}
	t, cost, skipped, err := parseRepomd(rd)
	switch {
	case err != nil && rd.err != nil:
		// The store failed to read the copy: the bytes may parse next time.
		return table{}, 0, err
	case err != nil:
		return table{}, 0, unreadable{err}
	}
	if skipped > 0 {
		h.f.events.add(eventKey("repomd-skipped", h.repo.Name, sum), "info", h.repo.Name, up.Name,
			"the repomd.xml of %s (sha256 %.12s) names %d index files with a checksum other than sha256, sha512 or sha1, or a location the mirror does not resolve: they are proxied, not cached",
			rootName(root), sum, skipped)
	}
	return t, cost + int64(len(root)), nil
}

// primaryTable returns the table of a primary index: from the LRU, else read
// from the store, or fetched and verified through the engine when the store
// does not hold it (§4.4 step 2).
func (h *repoHandler) primaryTable(ctx context.Context, up *config.Upstream, root string, e dataEntry) (table, error) {
	k := primaryKey(root, e.sum)
	if t, ok := h.f.lookups.get(k); ok {
		return t, nil
	}
	ctxNoCancel := context.WithoutCancel(ctx)
	t, err := h.f.lookups.load(ctx, k, func() (table, int64, error) {
		return h.readPrimary(ctxNoCancel, ctx, up, root, e)
	})
	switch {
	case errors.Is(err, errPrimaryHref):
		h.f.events.add(eventKey("primary-href", h.repo.Name, ""), "warn", h.repo.Name, up.Name,
			"the repomd.xml of %s names %s as its primary index, which is not an index file under that root: its packages are proxied, not cached; so are those of any other such repomd.xml of this repo",
			rootName(root), e.href)
	case err == nil && h.f.lookups.isOversize(k):
		// The table was read, and is used for this request only (lookups.put).
		h.primaryFailed(up, root, e, errOversize)
	case err != nil && !isCanceled(err) && !errors.Is(err, errParseBusy):
		h.primaryFailed(up, root, e, err)
	}
	return t, err
}

// primaryFailed raises the warning of a primary index that is no lookup
// source, once per repo and index (§4.4 step 3).
func (h *repoHandler) primaryFailed(up *config.Upstream, root string, e dataEntry, err error) {
	h.f.events.add(eventKey("primary", h.repo.Name, primaryKey(root, e.sum)), "warn", h.repo.Name, up.Name,
		"the primary index %s%s (%s %.12s) could not be read for package lookups (%v): the files it lists are proxied, not cached",
		root, e.href, e.sum.algo, e.sum.hex, err)
}

// readPrimary parses a primary index. The engine opens it from the store,
// or fetches it verified against the checksum its repomd.xml gives, as dnf
// would: a client whose metadata cache is still fresh asks for packages
// without asking for the index again. A fetch that fails is a
// fetchFailure, which the LRU remembers for fetchRetry.
//
// The index is fetched and verified outside a parse slot, then closed, and
// opened again once a slot is taken: a lookup waiting for a slot holds no
// open file. The slot is waited for at most lookups.wait, and as long as
// waitCtx, the context of the request that started the load, is not done:
// every request that joined the load shares its outcome, so all of them
// proxy their file when it got no slot or its request left.
func (h *repoHandler) readPrimary(ctx, waitCtx context.Context, up *config.Upstream, root string, e dataEntry) (table, int64, error) {
	p := root + e.href
	if err := store.ValidateKey(p); err != nil {
		return table{}, 0, unreadable{fmt.Errorf("rpm: the primary index's location cannot be a key: %w", err)}
	}
	if l := classify(p); l.class != classIndex || l.root != root {
		// Opened as the primary index, the root's repomd.xml would fail its
		// checksum and be deleted, and a package would be fetched as an
		// index: nothing is opened under such a path.
		return table{}, 0, unreadable{errPrimaryHref}
	}
	obj, err := h.openPrimary(ctx, up, p, e.sum)
	if err != nil {
		return table{}, 0, err
	}
	obj.Close()
	release, err := h.f.lookups.parseSlot(waitCtx)
	if err != nil {
		return table{}, 0, err
	}
	defer release()
	// The store's copy was verified a moment ago; one that went meanwhile
	// is fetched and verified again.
	obj, err = h.openPrimary(ctx, up, p, e.sum)
	if err != nil {
		return table{}, 0, err
	}
	defer obj.Close()
	rd := &readFailure{r: obj}
	t, cost, leftOut, err := parsePrimary(rd, root, int64(len(p)), h.f.lookups.max)
	switch {
	case err != nil && rd.err != nil:
		return table{}, 0, err
	case err != nil:
		return table{}, 0, unreadable{err}
	}
	if leftOut > 0 {
		h.f.events.add(eventKey("left-out", h.repo.Name, primaryKey(root, e.sum)), "info", h.repo.Name, up.Name,
			"the primary index %s (%s %.12s) lists %d packages with no checksum the mirror verifies with, or a location it does not resolve (xml:base, or above the repository): their files are proxied, not cached",
			p, e.sum.algo, e.sum.hex, leftOut)
	}
	return t, cost, nil
}

// openPrimary opens the primary index at p through the engine: the store's
// copy when it holds the bytes sum names, else fetched and verified. A
// failure to fetch is a fetchFailure; a store that failed to read the copy
// and a context that is done are not. A sha512 or sha1 held copy is
// hashed outside the parse slot (holdsSum).
func (h *repoHandler) openPrimary(ctx context.Context, up *config.Upstream, p string, sum checksum) (store.Object, error) {
	q := cache.FileRequest{
		Repo: h.repo, Upstream: up, Key: p, Kind: store.KindFile, Package: p, ContentType: contentType(p),
		Resolve: func(context.Context) (string, string, error) { return up.URL + escapePath(p), sum.String(), nil },
	}
	obj, m, err := h.f.deps.Engine.OpenFile(ctx, q)
	if err == nil {
		same, herr := h.f.holdsSum(obj, m, sum)
		if herr != nil {
			// The store failed to read the copy: not remembered.
			obj.Close()
			return nil, herr
		}
		if !same {
			// The copy held is another generation's, under a name the
			// upstream reuses (§11), whatever the checksum type: it gives
			// way to the one this repomd.xml names, which the engine then
			// fetches and verifies.
			obj.Close()
			if err := h.f.deps.Engine.Delete(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: p}); err != nil {
				return nil, err
			}
			obj, _, err = h.f.deps.Engine.OpenFile(ctx, q)
		}
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, fetchFailure{err}
	}
	return obj, nil
}

// storedRepomd opens the copy of a root's repomd.xml the store holds for an
// upstream, through the engine, whose Resolve here refuses to fetch: a
// lookup never downloads a repomd.xml, and a copy that went is
// cache.ErrNotFound.
//
// The fill of a repomd.xml commits after its last byte went to the client,
// and dnf asks for the index files right after reading it: a copy not in
// the store while a download of it is in progress is waited for
// (cache.Settle), and looked for again, whether Settle waited or not (apk
// spec §12). A caller that leaves while it waits gets its context's error,
// which is not a missing copy.
func (h *repoHandler) storedRepomd(ctx context.Context, up *config.Upstream, root string) (store.Object, *store.Meta, error) {
	p := repomdPath(root)
	q := cache.FileRequest{
		// Package is the path: the pin check matches it, as it matched the
		// path when repomd.xml was served (§5.3).
		Repo: h.repo, Upstream: up, Key: p, Kind: store.KindPage, Package: p,
		Resolve: func(context.Context) (string, string, error) { return "", "", cache.ErrNotFound },
	}
	obj, m, err := h.f.deps.Engine.OpenFile(ctx, q)
	if errors.Is(err, cache.ErrNotFound) {
		if testHookSettleWait != nil {
			testHookSettleWait(root)
		}
		if _, err := h.f.deps.Engine.Settle(ctx, store.ID{Repo: h.repo.Name, Upstream: up.Name, Key: p}); err != nil {
			return nil, nil, err
		}
		return h.f.deps.Engine.OpenFile(ctx, q)
	}
	return obj, m, err
}

// rootName is how an event names a root.
func rootName(root string) string {
	if root == "" {
		return "the repo's root"
	}
	return root
}

// readFailure is a reader that remembers its first error other than io.EOF:
// what tells a store that failed from bytes that do not parse.
type readFailure struct {
	r   io.Reader
	err error
}

func (r *readFailure) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF && r.err == nil {
		r.err = err
	}
	return n, err
}

// genKey names the repomd.xml of one root as one upstream of one repo
// serves it: root is the path before repodata/, "" or a path ending in "/".
type genKey struct{ repo, upstream, root string }

// maxGenerations is how many generations of one repomd.xml a repo keeps as
// candidates (rpm spec §4.2): the ones served since start, newest first.
const maxGenerations = 8

// maxRoots bounds the roots the registry holds for one repo (rpm spec §4.2):
// a distribution's layout is a root per release, repository and
// architecture, a few hundred a busy instance serves. Past this many the
// root noted longest ago is forgotten, and its next package miss is
// proxied until a client runs dnf makecache again.
const maxRoots = 4096

// registry is the generations of each repomd.xml the format served (rpm
// spec §4.2), by the sha256 of its stored bytes. It is empty after a start
// until the clients fetch their repomd.xml again; until then an index or
// package-file miss is proxied uncached (§4.3, §4.4 step 6), and a hit is
// served as ever. It is apk's registry (apk spec §4.2, §12), copied, with
// roots for directories, a bound per repo, and the order of the last serve
// that Amazon Linux's out-of-root packages are looked up in.
type registry struct {
	mu    sync.Mutex
	seq   uint64
	roots map[genKey]*genList
	// byRoot holds the same entries by root, for the candidates of a path
	// and for PackageName, which every package request asks.
	byRoot map[string]map[genKey]*genList
	// perRepo counts the entries of each repo, for maxRoots.
	perRepo map[string]int
}

type genList struct {
	sums []string // newest first
	seq  uint64   // when it was noted or served last
	// inside says that the table last read for the newest generation, that
	// of sums[0], lists no package outside the root: the out-of-root scan
	// skips the root (outOfRoot). A new generation clears it.
	inside bool
	// marks counts the repomd.xml requests whose mark (serveAnchor) holds
	// an entry that no serve from its upstream confirmed yet: the last mark
	// taken back removes it, whatever a lookup noted meanwhile. 0 is an
	// entry confirmed, or noted without a mark.
	marks int
}

func newRegistry() *registry {
	return &registry{roots: map[genKey]*genList{}, byRoot: map[string]map[genKey]*genList{}, perRepo: map[string]int{}}
}

// served records that a repomd.xml was served, whatever its bytes: the
// root's lookups then read the generation the store holds. It confirms a
// mark.
func (g *registry) served(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.list(k).marks = 0
}

// mark is called before the serve (serveAnchor): it reports whether this
// request marked the root, not confirmed until now, so that the caller can
// take the mark back. A mark never evicts a root the registry knows: any
// request for a repomd.xml marks, whether it exists or not, so evicting for
// one would let requests for made-up paths empty a full registry. A repo
// whose roots are all taken marks nothing; the repomd.xml is noted after
// its serve (noteServed), which evicts as a serve always did (apk spec §12).
func (g *registry) mark(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil {
		if l.marks == 0 {
			return false
		}
		l.marks++
		return true
	}
	if g.perRepo[k.repo] >= maxRoots {
		return false
	}
	g.list(k).marks = 1
	return true
}

// unmark takes back a mark whose serve did not come from that upstream: the
// root is forgotten with its last mark, unless a serve from that upstream
// confirmed it meanwhile.
func (g *registry) unmark(k genKey) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil && l.marks > 0 {
		if l.marks--; l.marks == 0 {
			g.remove(k)
		}
	}
}

// known reports whether a repomd.xml was served since start.
func (g *registry) known(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.roots[k] != nil
}

// entry returns the registry entry of a key, or false. A lookup captures it
// for noteIf and dropIf, which then act only on that same entry (apk spec
// §12).
func (g *registry) entry(k genKey) (*genList, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.roots[k]
	return l, l != nil
}

// list returns the entry of a root, made and marked as used now. Past
// maxRoots for its repo the entry of that repo used longest ago is
// forgotten. g.mu is held.
func (g *registry) list(k genKey) *genList {
	g.seq++
	l := g.roots[k]
	if l == nil {
		l = &genList{}
		g.roots[k] = l
		if g.byRoot[k.root] == nil {
			g.byRoot[k.root] = map[genKey]*genList{}
		}
		g.byRoot[k.root][k] = l
		if g.perRepo[k.repo]++; g.perRepo[k.repo] > maxRoots {
			var oldest genKey
			var at uint64
			for rk, rl := range g.roots {
				if rk.repo == k.repo && rk != k && (at == 0 || rl.seq < at) {
					oldest, at = rk, rl.seq
				}
			}
			g.remove(oldest)
		}
	}
	l.seq = g.seq
	return l
}

// remove forgets an entry. g.mu is held.
func (g *registry) remove(k genKey) {
	if g.roots[k] == nil {
		return
	}
	delete(g.roots, k)
	if m := g.byRoot[k.root]; m != nil {
		delete(m, k)
		if len(m) == 0 {
			delete(g.byRoot, k.root)
		}
	}
	if g.perRepo[k.repo]--; g.perRepo[k.repo] <= 0 {
		delete(g.perRepo, k.repo)
	}
}

// note records a generation of a repomd.xml the mirror served: it becomes
// the newest of its root, and one past maxGenerations is forgotten.
func (g *registry) note(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	push(g.list(k), sum)
}

// noteIf records a generation only if the entry is still the one a lookup
// captured: a lookup never re-creates an entry a serve took back (apk spec
// §12). It reports whether it noted.
func (g *registry) noteIf(k genKey, l *genList, sum string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.roots[k] != l {
		return false
	}
	push(l, sum)
	return true
}

// push makes sum the newest generation of l.
func push(l *genList, sum string) {
	if len(l.sums) == 0 || l.sums[0] != sum {
		l.inside = false
	}
	if i := slices.Index(l.sums, sum); i >= 0 {
		copy(l.sums[1:i+1], l.sums[:i])
		l.sums[0] = sum
		return
	}
	l.sums = append([]string{sum}, l.sums...)
	if len(l.sums) > maxGenerations {
		l.sums = l.sums[:maxGenerations]
	}
}

// of returns the generations of a root's repomd.xml, newest first.
func (g *registry) of(k genKey) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil {
		return slices.Clone(l.sums)
	}
	return nil
}

// dropIf forgets a root only if the entry is still the one a lookup
// captured: a lookup never drops an entry a serve just confirmed.
func (g *registry) dropIf(k genKey, l *genList) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.roots[k] == l {
		g.remove(k)
	}
}

// forget drops one generation of a root: the store holds other bytes now,
// and the table of these is no longer held.
func (g *registry) forget(k genKey, sum string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil {
		if i := slices.Index(l.sums, sum); i >= 0 {
			l.sums = slices.Delete(l.sums, i, i+1)
		}
	}
}

// inRoot returns the generations of every repomd.xml of a root, whichever
// repo and upstream served it: what PackageName looks a key up in.
func (g *registry) inRoot(root string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, l := range g.byRoot[root] {
		out = append(out, l.sums...)
	}
	return out
}

// hasRoot reports whether any upstream of the repo has the root noted.
func (g *registry) hasRoot(repo, root string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.byRoot[root] {
		if k.repo == repo {
			return true
		}
	}
	return false
}

// byLastServe returns the keys of a repo's roots, the one served last
// first: the order Amazon Linux's out-of-root packages are looked up in
// (rpm spec §4.4 step 1).
func (g *registry) byLastServe(repo string) []genKey {
	g.mu.Lock()
	defer g.mu.Unlock()
	type kl struct {
		k   genKey
		seq uint64
	}
	var all []kl
	for k, l := range g.roots {
		if k.repo == repo {
			all = append(all, kl{k, l.seq})
		}
	}
	slices.SortFunc(all, func(a, b kl) int { return cmp.Compare(b.seq, a.seq) })
	out := make([]genKey, len(all))
	for i, e := range all {
		out[i] = e.k
	}
	return out
}

// lookups is the LRU of rpm spec §4.4 step 3: the tables of the repomd.xml
// and primary indexes read, keyed by what names their bytes (a repomd.xml's
// sha256, a primary index's checksum), so that an entry never goes stale.
// It is bounded by rpm.index_cache, counted as the bytes of the paths,
// names and checksums it holds: the process takes two to three times that.
// Loads of one index by concurrent requests are shared: a large index is
// parsed once. It is apk's (apk spec §4.4, §12), copied.
//
// An index whose bytes do not parse is remembered too, by the same key, so
// that each miss does not inflate it again only to fail the same way; and
// so is one larger than the whole LRU: at most maxUnreadable of each,
// forgotten all at once past that.
type lookups struct {
	mu         sync.Mutex
	max        int64
	used       int64
	order      *list.List // front is the most recently used; values are *lookupEntry
	items      map[string]*list.Element
	loading    map[string]*loadCall
	unreadable map[string]error
	oversize   map[string]error
	// failed are the indexes whose fetch failed (fetchFailure), with when,
	// at most maxUnreadable, forgotten all at once past that.
	failed map[string]failedLoad
	now    func() time.Time
	// parses holds a token for each primary index being parsed (parseSlot).
	parses chan struct{}
	// wait bounds the wait for a parse slot: parseWait, which tests
	// shorten or lengthen.
	wait time.Duration
}

// maxParses bounds the primary indexes parsed at once, format-wide (rpm
// spec §4.4 step 3): a parse takes a core and two to three times its
// table's memory, about a second for Fedora's, and an anonymous client can
// ask for misses on as many roots as the upstreams have. It is a constant:
// two parses keep up with the misses of real clients, which read each
// table once per generation.
const maxParses = 2

// parseWait bounds the wait for a parse slot (rpm spec §4.4 step 3): the
// server bounds no handler, so a client that stays connected would
// otherwise wait behind every miss queued before it, past dnf's own
// timeout of about 30 s.
const parseWait = 2 * time.Second

// errParseBusy is a lookup that got no parse slot within lookups.wait: the
// file is proxied (§4.4 step 6), and nothing is remembered.
var errParseBusy = errors.New("rpm: every primary index parse slot stayed taken")

// parseSlot waits for one of the maxParses slots, at most c.wait and as
// long as ctx is not done: it then gives errParseBusy or ctx's error,
// neither of which is remembered, and the lookup proxies the file (§4.4
// step 6). release gives the slot back.
func (c *lookups) parseSlot(ctx context.Context) (release func(), err error) {
	release = func() { <-c.parses }
	select {
	case c.parses <- struct{}{}:
		return release, nil
	default:
	}
	timer := time.NewTimer(c.wait)
	defer timer.Stop()
	select {
	case c.parses <- struct{}{}:
		return release, nil
	case <-timer.C:
		return nil, errParseBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// failedLoad is a fetch that failed, and when.
type failedLoad struct {
	err error
	at  time.Time
}

// maxUnreadable bounds the indexes remembered as unreadable, those
// remembered as oversize, and those whose fetch failed.
const maxUnreadable = 1024

// unreadable is an index whose bytes do not parse: the same bytes fail the
// same way, so the failure is kept by what names them.
type unreadable struct{ err error }

func (u unreadable) Error() string { return u.err.Error() }
func (u unreadable) Unwrap() error { return u.err }

// errPrimaryHref is a primary index whose location is not an index file
// under its root (rpm spec §4.4 step 2): the repomd.xml itself, a package,
// the index of another root.
var errPrimaryHref = errors.New("rpm: the primary index's location is not an index file under its root")

// errLoadPanic is what the requests that shared a load whose fn panicked
// are answered: they proxy their file, and nothing is remembered.
var errLoadPanic = errors.New("rpm: the load of an index panicked")

// fetchFailure is a primary index the engine could neither open from the
// store nor fetch and verify (rpm spec §4.4 step 3): an upstream that
// failed or answered 404, a hash mismatch, a store that failed to open it.
// It is remembered by the index's key for fetchRetry, so that a stream of
// package misses does not ask the upstream for it once each; it may be
// transient, so it is tried again after.
type fetchFailure struct{ err error }

func (f fetchFailure) Error() string { return f.err.Error() }
func (f fetchFailure) Unwrap() error { return f.err }

// fetchRetry is how long a primary index whose fetch failed is not asked
// for again.
const fetchRetry = time.Minute

// errOversize is an index whose table is larger than rpm.index_cache: the
// lookup that parsed it answers from that table once, and the table is kept
// nowhere, so every package of that index is proxied as unlisted from the
// next miss on, without the index being parsed again.
var errOversize = unreadable{errors.New("rpm: the index is larger than rpm.index_cache and cannot be kept in memory")}

type lookupEntry struct {
	key  string
	t    table
	cost int64
}

type loadCall struct {
	done chan struct{}
	t    table
	err  error
}

func newLookups(max int64) *lookups {
	return &lookups{max: max, order: list.New(), items: map[string]*list.Element{}, loading: map[string]*loadCall{},
		unreadable: map[string]error{}, oversize: map[string]error{}, failed: map[string]failedLoad{}, now: time.Now, parses: make(chan struct{}, maxParses), wait: parseWait}
}

// get returns a table, if it is held, and makes it the most recently used.
func (c *lookups) get(key string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return table{}, false
	}
	c.order.MoveToFront(el)
	return el.Value.(*lookupEntry).t, true
}

// peek is get without making the table the most recently used: what
// PackageName asks, which must not keep a table in memory by itself.
func (c *lookups) peek(key string) (table, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		return el.Value.(*lookupEntry).t, true
	}
	return table{}, false
}

// isOversize reports whether an index is remembered as larger than the LRU.
func (c *lookups) isOversize(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.oversize[key] != nil
}

// load returns a table, from the LRU or from fn, which runs once for every
// caller that asks while it runs. An index fn found unreadable or oversize
// gives that error again without running fn, and so does one whose fetch
// failed, for fetchRetry. A waiter that leaves returns its context's
// error, and the load goes on for the others. A load whose fn panics is
// forgotten before the panic goes on up.
func (c *lookups) load(ctx context.Context, key string, fn func() (table, int64, error)) (table, error) {
	c.mu.Lock()
	if el, ok := c.items[key]; ok {
		c.order.MoveToFront(el)
		c.mu.Unlock()
		return el.Value.(*lookupEntry).t, nil
	}
	if err := c.unreadable[key]; err != nil {
		c.mu.Unlock()
		return table{}, err
	}
	if err := c.oversize[key]; err != nil {
		c.mu.Unlock()
		return table{}, err
	}
	if err := c.failedErr(key); err != nil {
		c.mu.Unlock()
		return table{}, err
	}
	if call := c.loading[key]; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.t, call.err
		case <-ctx.Done():
			return table{}, ctx.Err()
		}
	}
	call := &loadCall{done: make(chan struct{})}
	c.loading[key] = call
	c.mu.Unlock()

	finished := false
	defer func() {
		if finished {
			return
		}
		// fn panicked: the load is forgotten, the requests that shared it
		// are answered with errLoadPanic, and the panic goes on up.
		c.mu.Lock()
		delete(c.loading, key)
		c.mu.Unlock()
		call.err = errLoadPanic
		close(call.done)
	}()
	t, cost, err := fn()
	finished = true
	call.t, call.err = t, err

	c.mu.Lock()
	delete(c.loading, key)
	if err == nil {
		c.put(key, t, cost)
	}
	if errors.As(err, new(unreadable)) {
		if len(c.unreadable) >= maxUnreadable {
			clear(c.unreadable)
		}
		c.unreadable[key] = err
	}
	if errors.As(err, new(fetchFailure)) {
		if len(c.failed) >= maxUnreadable {
			clear(c.failed)
		}
		c.failed[key] = failedLoad{err: err, at: c.now()}
	}
	c.mu.Unlock()
	close(call.done)
	return t, err
}

// put keeps a table, evicting the least recently used ones past the bound.
// A table larger than the whole bound is used once, by the requests that
// loaded it, and not kept: it is remembered as oversize instead. c.mu is
// held.
func (c *lookups) put(key string, t table, cost int64) {
	if cost > c.max {
		if len(c.oversize) >= maxUnreadable {
			clear(c.oversize)
		}
		c.oversize[key] = errOversize
		return
	}
	c.items[key] = c.order.PushFront(&lookupEntry{key: key, t: t, cost: cost})
	c.used += cost
	for c.used > c.max {
		last := c.order.Back()
		e := last.Value.(*lookupEntry)
		c.order.Remove(last)
		delete(c.items, e.key)
		c.used -= e.cost
	}
}

// remembered reports whether an index is remembered as unreadable or
// oversize, or its fetch as failed less than fetchRetry ago: a load of it
// answers at once, with no parse.
func (c *lookups) remembered(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unreadable[key] != nil || c.oversize[key] != nil || c.failedErr(key) != nil
}

// failedErr is the error of a fetch of an index that failed less than
// fetchRetry ago, or nil; an older one is forgotten. c.mu is held.
func (c *lookups) failedErr(key string) error {
	f, ok := c.failed[key]
	if !ok {
		return nil
	}
	if c.now().Sub(f.at) >= fetchRetry {
		delete(c.failed, key)
		return nil
	}
	return f.err
}

// setInside records what a table read for a generation of a root says of
// its packages' paths, when that generation is the root's newest.
func (g *registry) setInside(k genKey, sum string, inside bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.roots[k]; l != nil && len(l.sums) > 0 && l.sums[0] == sum {
		l.inside = inside
	}
}

// inside reports whether the newest table read for a root lists no package
// outside it.
func (g *registry) inside(k genKey) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.roots[k]
	return l != nil && l.inside
}
```

Create `internal/format/rpm/package.go`:

```go
package rpm

import "strings"

// packageName is the package a package file belongs to (rpm spec §6): the
// name of the entry that lists it in a primary table held for one of the
// roots above it, whichever repo and upstream served that root's
// repomd.xml, or, for a file no held table lists, its name cut at its
// version (cutName). Tables are only peeked at: naming a key must not keep
// an index's table in memory.
func (f *Format) packageName(p string) string {
	for _, root := range prefixes(p) {
		for _, sum := range f.gens.inRoot(root) {
			rt, ok := f.lookups.peek(repomdKey(sum))
			if !ok || rt.primary == nil {
				continue
			}
			pt, ok := f.lookups.peek(primaryKey(root, rt.primary.sum))
			if !ok {
				continue
			}
			if e, ok := pt.pkgs[p]; ok && e.name != "" {
				return e.name
			}
		}
	}
	return cutName(lastSegment(p))
}

// cutName is the name of a package file, <name>-<version>-<release>.<arch>.rpm,
// cut before its version: an RPM version and release hold no "-", so the
// cut is at the second "-" from the end, once the architecture (the last
// "." part, src for a source package) is taken off:
// python3-libs-3.9.18-1.el9.x86_64.rpm is python3-libs. A name that does
// not have the four parts gives "".
func cutName(file string) string {
	base, ok := strings.CutSuffix(file, ".rpm")
	if !ok {
		return ""
	}
	i := strings.LastIndexByte(base, '.')
	if i <= 0 || i+1 == len(base) {
		return ""
	}
	base = base[:i] // the architecture
	for range 2 {
		j := strings.LastIndexByte(base, '-')
		if j <= 0 || j+1 == len(base) {
			return ""
		}
		base = base[:j] // the release, then the version
	}
	return base
}

// prefixes are the roots a path may be below, longest first: every
// directory of the path with its trailing "/", then "" for the repo's own
// root.
func prefixes(p string) []string {
	var out []string
	for i := strings.LastIndexByte(p, '/'); i >= 0; i = strings.LastIndexByte(p[:i], '/') {
		out = append(out, p[:i+1])
	}
	return append(out, "")
}

// lastSegment is what follows the last "/" of a path.
func lastSegment(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}
```

Create `internal/format/rpm/events.go`:

```go
package rpm

import (
	"fmt"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/metrics"
)

// maxSeenEvents bounds the memory of which events were raised. Their keys
// name a repo and a path or an index generation, which clients multiply:
// past this many the memory is cleared rather than allowed to grow, and the
// next ones are raised again.
const maxSeenEvents = 4096

// onceEvents raises each event of the format once per what its key says
// (rpm spec §4.2, §4.4): "once per repo and generation", "once per repo per
// start". An event is a line for an operator, not a line per request. It is
// apk's, copied (rpm spec §6).
type onceEvents struct {
	to   *metrics.Events // nil: nothing is raised
	now  func() time.Time
	mu   sync.Mutex
	seen map[string]bool
}

func newOnceEvents(to *metrics.Events, now func() time.Time) *onceEvents {
	return &onceEvents{to: to, now: now, seen: map[string]bool{}}
}

// add raises the event unless one with the same key was raised already,
// and reports whether it did.
func (o *onceEvents) add(key, level, repo, upstream, format string, args ...any) bool {
	if o.to == nil {
		return false
	}
	o.mu.Lock()
	if o.seen[key] {
		o.mu.Unlock()
		return false
	}
	if len(o.seen) >= maxSeenEvents {
		clear(o.seen)
	}
	o.seen[key] = true
	o.mu.Unlock()
	o.to.Add(metrics.Event{
		Time: o.now(), Level: level, Repo: repo, Upstream: upstream,
		Message: fmt.Sprintf(format, args...),
	})
	return true
}
```

Replace `cmd/kissmirror/formats.go`:

```go
package main

import (
	"runtime"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/format/apk"
	"github.com/jonhicks/kissmirror/internal/format/apt"
	"github.com/jonhicks/kissmirror/internal/format/npm"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/format/rpm"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// newFormats builds one handler per repository format, keyed by the name the
// configuration uses. A repo whose format is missing here is refused by
// server.New at start, not answered with a 404 in production.
//
// This is the one place a format is added to the binary.
func newFormats(deps format.Deps) map[string]format.Format {
	out := map[string]format.Format{}
	for _, f := range []format.Format{
		pypi.New(deps),
		raw.New(deps),
		oci.New(deps),
		npm.New(deps),
		apt.New(deps),
		apk.New(deps),
		rpm.New(deps),
	} {
		out[f.Name()] = f
	}
	return out
}

// newGuides is the registry of every format's integration guides (§11.7),
// which the server serves and `client-config` prints.
func newGuides(formats map[string]format.Format) *guides.Registry {
	reg := guides.New()
	for _, f := range formats {
		for _, t := range f.Guides() {
			reg.Add(f.Name(), t)
		}
	}
	return reg
}

// registerBuildInfo publishes what this binary is (spec §11.4). It is a
// property of the process, not of the engine, so it is registered here.
func registerBuildInfo(reg *metrics.Registry) {
	reg.Func("kissmirror_build_info", "What this binary is.", "gauge", []string{"version", "goversion"},
		func() []metrics.Sample {
			return []metrics.Sample{{Labels: []string{buildinfo.Version, runtime.Version()}, Value: 1}}
		})
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live ./test/... && CGO_ENABLED=1 go test -race -count=1 ./internal/format/rpm/ ./cmd/kissmirror/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/kissmirror/formats.go cmd/kissmirror/rpm_cmd_test.go cmd/kissmirror/serve_rpm_test.go go.mod go.sum internal/format/rpm/anchor_test.go internal/format/rpm/build_test.go internal/format/rpm/decompress.go internal/format/rpm/events.go internal/format/rpm/fuzz_test.go internal/format/rpm/handler.go internal/format/rpm/handler_test.go internal/format/rpm/harness_test.go internal/format/rpm/lookup.go internal/format/rpm/lookup_test.go internal/format/rpm/package.go internal/format/rpm/package_test.go internal/format/rpm/primary.go internal/format/rpm/primary_test.go internal/format/rpm/repomd.go internal/format/rpm/repomd_test.go internal/format/rpm/rpm.go internal/format/rpm/sendfile_test.go internal/format/rpm/testdata/repomd
git commit -m "feat(rpm): the format: repomd.xml revalidated and noted per root, index files and packages verified through a served repomd.xml and primary index (gzip, xz, zstd, bounded), unlisted files proxied; registered in the binary (rpm spec §4, §6, §12)"
```

---

### Task 4: Fixture repositories, matrix rows, live case

The signed fixture repositories (`gen.sh` and its committed output: km-hello in two releases for x86_64 and aarch64 with its source package, km-data noarch, a stand-in `epel-release` in Rocky's and Alma's extras, generations `g1` and `g2` with gzip, xz and zstd primaries, Amazon Linux's blobstore layout, Microsoft's multi-arch repository, `repomd.xml.asc` everywhere, empty repositories for the other sections, a tampered package, the public test key) and the `RPM` fixture server that serves them in each preset's layout, with per-family counters and in-process generation and tamper switches. The harness gives each rpm row a repo of its own on its family; the rows run the guides' snippets verbatim against Rocky Linux 9 and 10, AlmaLinux 9 and 10, CentOS Stream 9 and 10, Fedora 43 and 44 (dnf 5), Oracle Linux 9, UBI 9 and 10, Amazon Linux 2023, arm64, EPEL, a push, `repo_gpgcheck`, five Dockerfiles, five third-party repositories, a private repository and Rawhide (edge); the tamper check needs no container. The live case installs through all thirteen catalogue repos against the real upstreams. The apk tamper check's flake (an EOF from a reused connection counted as a failure, about 3 runs in 25) is fixed the same way the rpm check is written. The Makefile fuzzes the two rpm targets.

**Files:**
- Create: `test/e2e/fixture/rpm/gen.sh`
- Create: `test/e2e/fixture/rpm.go`
- Create: `test/e2e/rpm_test.go`
- Replace: `test/e2e/apk_test.go`
- Replace: `test/e2e/e2e_test.go`
- Replace: `test/e2e/instance_test.go`
- Replace: `test/e2e/matrix.yaml`
- Replace: `test/e2e/matrix_test.go`
- Replace: `test/e2e/oci_test.go`
- Replace: `test/e2e/rows_test.go`
- Create: `test/live/rpm_test.go`
- Replace: `Makefile`
- Create: `test/e2e/fixture/rpm/RPM-GPG-KEY-kissmirror-test`, `empty/`, `extras/`, `g1/`, `g2/`, `packages/`, `tampered/` (the signed repositories, unpacked from the block in the implementation step)
- Test: `test/e2e/fixture/rpm_test.go`

**Interfaces:**
- Consumes: the whole format (Tasks 1–3); the `fixture` package conventions; the `matrix.yaml` row schema.
- Produces: `fixture.RPM`, `NewRPM`, `StartRPM`, `RPMOptions`, `UpstreamURL(family, preset)`, `SetGeneration`, `TamperPackages`, `RPMExpect` (assertion keys `rpm_packages_min`, `rpm_packages_last`, `rpm_package_repeats_max`, `rpm_repomd_min`, `rpm_repomd_last`, `rpm_index_repeats_max`, `rpm_signatures_min`, `rpm_others_min`), `RPMAmazonGUID`; row keys `rpm_preset`, `rpm_ttl`, `rpm_generation`, `rpm_repos`; `TestLiveRPM`; `FUZZ_TARGETS` += `FuzzRPMRepomd`, `FuzzRPMPrimary`.

- [ ] **Step 1: Write the failing tests**

Create `test/e2e/fixture/rpm_test.go`:

```go
package fixture_test

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/xz"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The rpm fixture is what every rpm row believes: a repomd.xml that names
// bytes the fixture does not serve, or a primary.xml that names a package it
// does not, would read as a mirror failure. These tests hold the chain with
// the standard library (and the vendored xz reader) alone, under every
// layout and in both generations: each file repomd.xml names has the size
// and sha256 it names, and each package the primary index lists (its gzip
// and xz forms parsed, its zstd form held to the same XML through
// repomd.xml's open-checksum) is served, at the path its location resolves
// to, with the sha256 it lists. The OpenPGP signatures (the packages', each
// repomd.xml.asc) are checked by gen.sh with rpm and gpg, and by dnf in
// every row.

// rpmRepomd is what the tests read of a repomd.xml.
type rpmRepomd struct {
	Data []struct {
		Type     string `xml:"type,attr"`
		Checksum struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"checksum"`
		OpenChecksum struct {
			Value string `xml:",chardata"`
		} `xml:"open-checksum"`
		Location struct {
			Href string `xml:"href,attr"`
		} `xml:"location"`
		Size int `xml:"size"`
	} `xml:"data"`
}

// rpmPrimary is what the tests read of a primary.xml.
type rpmPrimary struct {
	Count    int `xml:"packages,attr"`
	Packages []struct {
		Name     string `xml:"name"`
		Arch     string `xml:"arch"`
		Checksum struct {
			Type  string `xml:"type,attr"`
			Value string `xml:",chardata"`
		} `xml:"checksum"`
		Location struct {
			Href string `xml:"href,attr"`
			Base string `xml:"base,attr"`
		} `xml:"location"`
		Size struct {
			Package int `xml:"package,attr"`
		} `xml:"size"`
	} `xml:"package"`
}

// rpmRepo is one repository directory of the fixture, as a URL path.
func rpmRepo(r *fixture.RPM, family, preset, arch string) string {
	return r.UpstreamURL(family, preset) + fixture.RPMRepoPath(preset, arch)
}

// rpmReadRepomd GETs a repository's repomd.xml, checks every file it names
// against its size and sha256, and returns it with the primary index's
// bytes, decompressed where the standard library and the vendored xz can.
func rpmReadRepomd(t *testing.T, h http.Handler, repo string) (rpmRepomd, string, []byte) {
	t.Helper()
	var md rpmRepomd
	if err := xml.Unmarshal(mustGet(t, h, repo+"repodata/repomd.xml"), &md); err != nil {
		t.Fatalf("%srepodata/repomd.xml: %v", repo, err)
	}
	if len(md.Data) == 0 {
		t.Fatalf("%srepodata/repomd.xml names no file", repo)
	}
	var primaryHref string
	var primary []byte
	for _, d := range md.Data {
		if !strings.HasPrefix(d.Location.Href, "repodata/") {
			t.Errorf("%s: %s is at %s, outside repodata/", repo, d.Type, d.Location.Href)
		}
		body := mustGet(t, h, repo+d.Location.Href)
		if d.Checksum.Type != "sha256" || aptSum(body) != d.Checksum.Value || len(body) != d.Size {
			t.Errorf("%s%s: size %d, sha256 %s; repomd.xml says %d, %s %s",
				repo, d.Location.Href, len(body), aptSum(body), d.Size, d.Checksum.Type, d.Checksum.Value)
		}
		if d.Type == "primary" {
			primaryHref, primary = d.Location.Href, body
		}
	}
	if primaryHref == "" {
		t.Fatalf("%srepodata/repomd.xml names no primary index", repo)
	}
	return md, primaryHref, rpmDecompress(t, primaryHref, primary)
}

// rpmDecompress is a primary index's XML, or nil for its zstd form, which
// the standard library cannot read.
func rpmDecompress(t *testing.T, name string, b []byte) []byte {
	t.Helper()
	var r io.Reader
	switch {
	case strings.HasSuffix(name, ".gz"):
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r = zr
	case strings.HasSuffix(name, ".xz"):
		xr, err := xz.NewReader(bytes.NewReader(b), 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		r = xr
	case strings.HasSuffix(name, ".zst"):
		if !bytes.HasPrefix(b, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
			t.Fatalf("%s is not a zstd frame", name)
		}
		return nil
	default:
		t.Fatalf("%s: unknown compression", name)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return out
}

func rpmParsePrimary(t *testing.T, what string, b []byte) rpmPrimary {
	t.Helper()
	var p rpmPrimary
	if err := xml.Unmarshal(b, &p); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if p.Count != len(p.Packages) {
		t.Errorf("%s: packages=%d, %d listed", what, p.Count, len(p.Packages))
	}
	return p
}

// rpmOpenChecksum is the open-checksum of a repository's primary index.
func rpmOpenChecksum(md rpmRepomd) string {
	for _, d := range md.Data {
		if d.Type == "primary" {
			return d.OpenChecksum.Value
		}
	}
	return ""
}

// rpmArchesOf are the architectures of a preset's repositories that list the
// packages: "" is the Microsoft layout's single repository.
func rpmArchesOf(preset string) []string {
	if preset == "packages.microsoft.com-rpm" {
		return []string{""}
	}
	return fixture.RPMArches
}

func TestRPMRepositoryChain(t *testing.T) {
	for _, gen := range []string{fixture.RPMGen1, fixture.RPMGen2} {
		for _, preset := range fixture.RPMPresets() {
			for _, arch := range rpmArchesOf(preset) {
				r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
				if err := r.SetGeneration("f", gen); err != nil {
					t.Fatal(err)
				}
				h := r.Handler()
				repo := rpmRepo(r, "f", preset, arch)
				md, href, xmlBody := rpmReadRepomd(t, h, repo)
				if xmlBody == nil {
					// The zstd form: the same XML as the gzip form of the
					// same generation and architecture, which is parsed.
					gz := rpmRepo(r, "f", "dl.rockylinux.org", arch)
					gzmd, _, _ := rpmReadRepomd(t, h, gz)
					if a, b := rpmOpenChecksum(md), rpmOpenChecksum(gzmd); a == "" || a != b {
						t.Errorf("%s: the zstd primary's open-checksum %q is not the gzip one's %q", repo, a, b)
					}
					continue
				}
				p := rpmParsePrimary(t, repo+href, xmlBody)
				var want []string
				if arch == "" {
					for _, a := range fixture.RPMArches {
						want = append(want, fixture.RPMFiles(gen, a)...)
					}
				} else {
					want = fixture.RPMFiles(gen, arch)
				}
				if preset == "cdn.amazonlinux.com" {
					want = want[:2] // Amazon Linux's form lists no source package
				}
				slices.Sort(want)
				want = slices.Compact(want)
				var got []string
				for _, pkg := range p.Packages {
					if pkg.Location.Base != "" {
						t.Errorf("%s: %s has xml:base %q, which no preset uses", repo, pkg.Name, pkg.Location.Base)
					}
					if pkg.Name != fixture.RPMPackage && pkg.Name != fixture.RPMDataPackage {
						t.Errorf("%s lists %s", repo, pkg.Name)
					}
					// The location resolved as a client resolves it: against
					// the repository directory, .. segments and all.
					p := path.Clean(path.Join(repo, pkg.Location.Href))
					body := mustGet(t, h, p)
					if pkg.Checksum.Type != "sha256" || aptSum(body) != pkg.Checksum.Value || len(body) != pkg.Size.Package {
						t.Errorf("%s: %d bytes, sha256 %s; the primary says %d, %s %s",
							p, len(body), aptSum(body), pkg.Size.Package, pkg.Checksum.Type, pkg.Checksum.Value)
					}
					if preset == "cdn.amazonlinux.com" {
						if !strings.HasPrefix(pkg.Location.Href, "../../../../blobstore/"+pkg.Checksum.Value+"/") {
							t.Errorf("%s: %s is at %s, not in the blobstore under its sha256", repo, pkg.Name, pkg.Location.Href)
						}
					} else if !strings.HasPrefix(pkg.Location.Href, "Packages/k/") {
						t.Errorf("%s: %s is at %s, not under Packages/k/", repo, pkg.Name, pkg.Location.Href)
					}
					got = append(got, path.Base(pkg.Location.Href))
				}
				slices.Sort(got)
				if !slices.Equal(got, want) {
					t.Errorf("%s (%s) lists %v, want %v", repo, gen, got, want)
				}
				// Every repodata/ is signed for repo_gpgcheck, and names the
				// key where a client may look for it.
				asc := mustGet(t, h, repo+"repodata/repomd.xml.asc")
				if !bytes.HasPrefix(asc, []byte("-----BEGIN PGP SIGNATURE-----")) {
					t.Errorf("%srepodata/repomd.xml.asc is not an armored signature: %q", repo, asc)
				}
				if key := mustGet(t, h, repo+"repodata/repomd.xml.key"); !bytes.Equal(key, fixture.RPMKey()) {
					t.Errorf("%srepodata/repomd.xml.key is not the fixture's key", repo)
				}
			}
		}
	}
}

// TestRPMMetadataNames is the real hosts' naming (spec §4.1, §11): every
// preset's index files begin with their sha256, Amazon Linux's are simple
// names; the compression is the real host's.
func TestRPMMetadataNames(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	wantExt := map[string]string{
		"dl.fedoraproject.org": ".zst", "download.docker.com-rpm": ".zst", "dl.fedoraproject.org-epel": ".xz",
	}
	for _, preset := range fixture.RPMPresets() {
		repo := rpmRepo(r, "f", preset, "x86_64")
		if preset == "packages.microsoft.com-rpm" {
			repo = rpmRepo(r, "f", preset, "")
		}
		_, href, _ := rpmReadRepomd(t, h, repo)
		ext := wantExt[preset]
		if ext == "" {
			ext = ".gz"
		}
		if !strings.HasSuffix(href, "-primary.xml"+ext) && !(preset == "cdn.amazonlinux.com" && href == "repodata/primary.xml.gz") {
			t.Errorf("%s: the primary index is %s, want *-primary.xml%s", preset, href, ext)
		}
		if preset != "cdn.amazonlinux.com" {
			sum, _, _ := strings.Cut(path.Base(href), "-")
			if body := mustGet(t, h, repo+href); aptSum(body) != sum {
				t.Errorf("%s: %s does not begin with its sha256", preset, href)
			}
		}
	}
}

func TestRPMPushDropsTheOldRelease(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	repo := rpmRepo(r, "f", "dl.rockylinux.org", "x86_64")
	old := repo + "Packages/k/km-hello-1.0-1.x86_64.rpm"
	_, oldPrimary, _ := rpmReadRepomd(t, h, repo)
	mustGet(t, h, old)
	if err := r.SetGeneration("f", fixture.RPMGen2); err != nil {
		t.Fatal(err)
	}
	if got := r.Generation("f"); got != fixture.RPMGen2 {
		t.Fatalf("generation %s", got)
	}
	for _, p := range []string{old, repo + oldPrimary, repo + "Packages/k/km-hello-1.0-1.src.rpm"} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("after the push, %s answered %d, want 404", p, rec.Code)
		}
	}
	mustGet(t, h, repo+"Packages/k/km-hello-1.0-2.x86_64.rpm")
	mustGet(t, h, repo+"Packages/k/km-data-1.0-1.noarch.rpm")
	if err := r.SetGeneration("f", "g3"); err == nil {
		t.Error("an unknown generation was accepted")
	}
	if err := r.SetGeneration("nope", fixture.RPMGen1); err == nil {
		t.Error("an unknown family was accepted")
	}
}

// TestRPMEmptySections: every other directory below a root serves a
// repository with no package, compressed like its preset's, so that the
// sections an image enables beside the one a row installs from answer.
func TestRPMEmptySections(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	for _, p := range []string{
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/AppStream/x86_64/os/",
		r.UpstreamURL("f", "dl.rockylinux.org") + "10/CRB/aarch64/os/",
		r.UpstreamURL("f", "repo.almalinux.org") + "10/CRB/x86_64/os/",
		r.UpstreamURL("f", "mirror.stream.centos.org") + "SIGs/9-stream/extras/x86_64/extras-common/",
		r.UpstreamURL("f", "dl.fedoraproject.org") + "updates/44/Everything/x86_64/",
		r.UpstreamURL("f", "dl.fedoraproject.org-epel") + "9/Everything/x86_64/debug/",
		r.UpstreamURL("f", "cdn-ubi.redhat.com") + "ubi9/9/x86_64/codeready-builder/os/",
		r.UpstreamURL("f", "cdn.amazonlinux.com") + "al2023/kernel-livepatch/guids/" + fixture.RPMAmazonGUID(fixture.RPMGen1) + "/x86_64/",
		r.UpstreamURL("f", "download.postgresql.org") + "common/redhat/rhel-9-x86_64/",
	} {
		_, href, body := rpmReadRepomd(t, h, p)
		if body == nil {
			continue // zstd: its checksums were checked
		}
		if pr := rpmParsePrimary(t, p+href, body); len(pr.Packages) != 0 {
			t.Errorf("%s lists %d packages, want none", p, len(pr.Packages))
		}
	}
}

func TestRPMTamperPackages(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f", "g"}})
	h := r.Handler()
	repo := rpmRepo(r, "f", "dl.rockylinux.org", "x86_64")
	pkg := repo + "Packages/k/km-hello-1.0-1.x86_64.rpm"
	_, href, primary := rpmReadRepomd(t, h, repo)
	var listed string
	for _, p := range rpmParsePrimary(t, href, primary).Packages {
		if path.Base(p.Location.Href) == "km-hello-1.0-1.x86_64.rpm" {
			listed = p.Checksum.Value
		}
	}
	good := mustGet(t, h, pkg)
	src := mustGet(t, h, repo+"Packages/k/km-hello-1.0-1.src.rpm")
	if aptSum(good) != listed {
		t.Fatalf("the good copy does not match its primary")
	}
	r.TamperPackages("f", true)
	bad := mustGet(t, h, pkg)
	if len(bad) != len(good) || aptSum(bad) == listed {
		t.Fatalf("the tampered copy: %d bytes (good %d), sha256 matches the primary: %v", len(bad), len(good), aptSum(bad) == listed)
	}
	diff := 0
	for i := range good {
		if good[i] != bad[i] {
			diff++
		}
	}
	if diff != 1 {
		t.Errorf("the tampered copy differs in %d bytes, want 1", diff)
	}
	// Only that file, and only that family.
	if b := mustGet(t, h, repo+"Packages/k/km-hello-1.0-1.src.rpm"); !bytes.Equal(b, src) {
		t.Error("the source package was tampered too")
	}
	if b := mustGet(t, h, rpmRepo(r, "g", "dl.rockylinux.org", "x86_64")+"Packages/k/km-hello-1.0-1.x86_64.rpm"); !bytes.Equal(b, good) {
		t.Error("the other family was tampered too")
	}
	// Amazon Linux's blobstore serves the same tampered bytes under the good
	// copy's sha256.
	blob := r.UpstreamURL("f", "cdn.amazonlinux.com") + "al2023/blobstore/" + listed + "/km-hello-1.0-1.x86_64.rpm"
	if b := mustGet(t, h, blob); !bytes.Equal(b, bad) {
		t.Error("the blobstore does not serve the tampered copy")
	}
	r.TamperPackages("f", false)
	if b := mustGet(t, h, pkg); !bytes.Equal(b, good) {
		t.Error("the good copy is not back")
	}
}

func TestRPMFamiliesAreSeparate(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f", "g"}})
	h := r.Handler()
	fr := rpmRepo(r, "f", "dl.rockylinux.org", "aarch64")
	mustGet(t, h, fr+"repodata/repomd.xml")
	mustGet(t, h, fr+"Packages/k/km-hello-1.0-1.aarch64.rpm")
	aptGet(t, h, http.MethodHead, fr+"Packages/k/km-data-1.0-1.noarch.rpm")
	if err := r.SetGeneration("g", fixture.RPMGen2); err != nil {
		t.Fatal(err)
	}
	if r.Generation("f") != fixture.RPMGen1 {
		t.Error("moving g moved f")
	}
	c := r.Snapshot()
	if c.RPMPackages("f") != 1 || c.RPMAnchors("f") != 1 || c.RPMPackages("g") != 0 {
		t.Errorf("counts %v", c)
	}
	if c[fixture.HeadKey(fr+"Packages/k/km-data-1.0-1.noarch.rpm")] != 1 {
		t.Errorf("the HEAD was not counted under its own key: %v", c)
	}
	if rec := aptGet(t, h, http.MethodGet, "/nope/dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os/repodata/repomd.xml"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown family answered %d", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodGet, "/f/nope/repodata/repomd.xml"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown preset answered %d", rec.Code)
	}
	// A package under a directory that lists none, or of the other
	// architecture, is not there.
	for _, p := range []string{
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/AppStream/aarch64/os/Packages/k/km-hello-1.0-1.aarch64.rpm",
		fr + "Packages/k/km-hello-1.0-1.x86_64.rpm",
		fr + "km-hello-1.0-1.aarch64.rpm",
		fr,
	} {
		if rec := aptGet(t, h, http.MethodGet, p); rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", p, rec.Code)
		}
	}
}

func TestRPMRevalidationAndMethods(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	p := rpmRepo(r, "f", "dl.rockylinux.org", "x86_64") + "repodata/repomd.xml"
	rec := aptGet(t, h, http.MethodGet, p)
	etag, lm := rec.Header().Get("ETag"), rec.Header().Get("Last-Modified")
	if etag == "" || lm == "" {
		t.Fatalf("no validators: %v", rec.Header())
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusNotModified {
		t.Errorf("If-None-Match answered %d", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-Modified-Since", lm); rec.Code != http.StatusNotModified {
		t.Errorf("If-Modified-Since answered %d", rec.Code)
	}
	if err := r.SetGeneration("f", fixture.RPMGen2); err != nil {
		t.Fatal(err)
	}
	if rec := aptGet(t, h, http.MethodGet, p, "If-None-Match", etag); rec.Code != http.StatusOK {
		t.Errorf("after a push, If-None-Match answered %d", rec.Code)
	}
	if rec := aptGet(t, h, http.MethodPut, p); rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("PUT answered %d, Allow %q", rec.Code, rec.Header().Get("Allow"))
	}
	if rec := aptGet(t, h, http.MethodHead, p); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("HEAD answered %d with %d bytes", rec.Code, rec.Body.Len())
	}
}

// TestRPMKeys: the key files of spec §4.5, which a guide fetches through
// the mirror, serve the fixture's key.
func TestRPMKeys(t *testing.T) {
	if !bytes.HasPrefix(fixture.RPMKey(), []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		t.Fatal("RPMKey is not an armored public key")
	}
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	want := map[string][]string{
		"download.docker.com-rpm":    {"centos/gpg"},
		"packages.microsoft.com-rpm": {"keys/microsoft.asc"},
		"download.postgresql.org":    {"keys/PGDG-RPM-GPG-KEY-RHEL", "keys/PGDG-RPM-GPG-KEY-AARCH64-RHEL"},
		"rpm.nodesource.com":         {"gpgkey/ns-operations-public.key"},
		"rpm.releases.hashicorp.com": {"gpg"},
		"dl.fedoraproject.org-epel":  {"RPM-GPG-KEY-EPEL-9"},
		fixture.RPMPrivate:           {fixture.RPMKeyName},
	}
	for preset, keys := range want {
		for _, k := range keys {
			if !slices.Contains(fixture.RPMKeyPaths(preset), k) {
				t.Errorf("%s does not list %s", preset, k)
			}
		}
	}
	for _, preset := range fixture.RPMPresets() {
		for _, k := range append(fixture.RPMKeyPaths(preset), "RPM-GPG-KEY-anything") {
			if b := mustGet(t, h, r.UpstreamURL("f", preset)+k); !bytes.Equal(b, fixture.RPMKey()) {
				t.Errorf("%s/%s is not the fixture's key", preset, k)
			}
		}
	}
}

// TestRPMAmazonMirrorList: Amazon Linux's mirror.list names the generation's
// guids/ directory on the real host, whatever release the image asks for;
// the blobstore answers a package only under its good sha256.
func TestRPMAmazonMirrorList(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	root := r.UpstreamURL("f", "cdn.amazonlinux.com")
	for _, gen := range []string{fixture.RPMGen1, fixture.RPMGen2} {
		if err := r.SetGeneration("f", gen); err != nil {
			t.Fatal(err)
		}
		// The image's amazonlinux.repo names a mirror.list for the
		// architecture, for SRPMS and for debuginfo/<arch>: the guide
		// resolves all three.
		for _, arch := range append(slices.Clone(fixture.RPMArches), "SRPMS", "debuginfo/x86_64") {
			got := string(mustGet(t, h, root+"al2023/core/mirrors/2023.9.20260915/"+arch+"/mirror.list"))
			want := "https://cdn.amazonlinux.com/al2023/core/guids/" + fixture.RPMAmazonGUID(gen) + "/" + arch + "/\n"
			if got != want {
				t.Errorf("%s mirror.list %q, want %q", gen, got, want)
			}
		}
	}
	if fixture.RPMAmazonGUID(fixture.RPMGen1) == fixture.RPMAmazonGUID(fixture.RPMGen2) {
		t.Error("a push must name a new guid")
	}
	zero := strings.Repeat("0", 64)
	if rec := aptGet(t, h, http.MethodGet, root+"al2023/blobstore/"+zero+"/km-data-1.0-1.noarch.rpm"); rec.Code != http.StatusNotFound {
		t.Errorf("a blob under a wrong sha256 answered %d", rec.Code)
	}
}

// TestRPMEPELRelease: Rocky Linux's and AlmaLinux's extras list epel-release
// and serve it, in either generation, as the real ones list EPEL's; no other
// directory serves it, and it is not counted as a package of the row.
func TestRPMEPELRelease(t *testing.T) {
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	h := r.Handler()
	for _, preset := range []string{"dl.rockylinux.org", "repo.almalinux.org"} {
		for _, gen := range []string{fixture.RPMGen1, fixture.RPMGen2} {
			if err := r.SetGeneration("f", gen); err != nil {
				t.Fatal(err)
			}
			dir := r.UpstreamURL("f", preset) + "9/extras/aarch64/os/"
			_, href, primary := rpmReadRepomd(t, h, dir)
			pkgs := rpmParsePrimary(t, href, primary).Packages
			if len(pkgs) != 1 || pkgs[0].Location.Href != "Packages/k/"+fixture.RPMEPELRelease {
				t.Errorf("%s %s: the extras list %+v", preset, gen, pkgs)
			}
			b := mustGet(t, h, dir+"Packages/k/"+fixture.RPMEPELRelease)
			if !bytes.HasPrefix(b, []byte{0xed, 0xab, 0xee, 0xdb}) {
				t.Errorf("%s: epel-release is not an rpm file", preset)
			}
		}
	}
	if c := r.Snapshot(); c.RPMPackages("f") != 0 {
		t.Errorf("epel-release counted as a repository package: %v", c)
	}
	for _, u := range []string{
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/BaseOS/x86_64/os/Packages/k/" + fixture.RPMEPELRelease,
		r.UpstreamURL("f", "dl.fedoraproject.org-epel") + "epel-release-latest-9.noarch.rpm",
		r.UpstreamURL("f", "dl.rockylinux.org") + "9/extras/x86_64/os/Packages/k/km-data-1.0-1.noarch.rpm",
	} {
		if rec := aptGet(t, h, http.MethodGet, u); rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d", u, rec.Code)
		}
	}
}

func TestRPMClass(t *testing.T) {
	for p, want := range map[string]string{
		"/f/p/9/BaseOS/x86_64/os/repodata/repomd.xml":                  fixture.RPMClassAnchor,
		"/f/p/9/BaseOS/x86_64/os/repodata/repomd.xml.asc":              fixture.RPMClassAnchor,
		"repodata/repomd.xml.key":                                      fixture.RPMClassAnchor,
		"/f/p/9/BaseOS/x86_64/os/repodata/abc-primary.xml.gz":          fixture.RPMClassIndex,
		"/f/p/al2023/core/guids/x/x86_64/repodata/comps.xml":           fixture.RPMClassIndex,
		"/f/p/9/BaseOS/x86_64/os/Packages/k/km-hello-1.0-1.x86_64.rpm": fixture.RPMClassPackage,
		"/f/p/al2023/blobstore/abc/km-data-1.0-1.noarch.rpm":           fixture.RPMClassPackage,
		"/f/p/centos/gpg": fixture.RPMClassOther,
		"/f/p/al2023/core/mirrors/2023/x86_64/mirror.list": fixture.RPMClassOther,
		"/f/p/9/BaseOS/x86_64/os/":                         fixture.RPMClassOther,
	} {
		if got := fixture.RPMClass(p); got != want {
			t.Errorf("RPMClass(%q) = %s, want %s", p, got, want)
		}
	}
}

func TestRPMCountsAndExpect(t *testing.T) {
	zero, one := 0, 1
	first := fixture.Counts{
		"/f/p/r/repodata/repomd.xml":                                                 1,
		"/f/p/r/repodata/a-primary.xml.gz":                                           1,
		"/f/p/r/Packages/k/km-hello-1.0-1.x86_64.rpm":                                1,
		"/f/p/r/Packages/k/km-data-1.0-1.noarch.rpm":                                 1,
		"/f/p/9/extras/x86_64/os/Packages/k/epel-release-9-11.kissmirror.noarch.rpm": 1,
		"/g/p/r/Packages/k/km-hello-1.0-1.x86_64.rpm":                                1,
		"/f/p/r/repodata/repomd.xml.asc":                                             1,
		"/f/p/keys/microsoft.asc":                                                    1,
	}
	last := fixture.Counts{"/f/p/9/extras/x86_64/os/Packages/k/epel-release-9-11.kissmirror.noarch.rpm": 1}
	total := fixture.Counts{}
	for _, c := range []fixture.Counts{first, last} {
		for k, v := range c {
			total[k] += v
		}
	}
	e := fixture.RPMExpect{
		PackagesFirstMin: 2, PackagesLast: &zero, PackageRepeatsMax: &one, RepomdMin: 1, RepomdLast: &zero,
		IndexRepeatsMax: &one, SignaturesMin: 1, OthersMin: 1,
	}
	if msgs := e.Check("f", first, last, total); len(msgs) != 0 {
		t.Errorf("a good row failed: %v", msgs)
	}
	total["/f/p/r/repodata/a-primary.xml.gz"]++
	total["/f/p/r/Packages/k/km-data-1.0-1.noarch.rpm"]++
	last["/f/p/r/repodata/repomd.xml"] = 1
	e.PackagesFirstMin = 3
	e.RepomdMin = 5
	e.SignaturesMin = 2
	e.OthersMin = 2
	if msgs := e.Check("f", first, last, total); len(msgs) != 7 {
		t.Errorf("want 7 failures, got %d: %v", len(msgs), msgs)
	}
}

// TestRPMPresetURLs: the fixture stands in for exactly the presets of rpm
// spec §5.1, and each repo's upstream URL is the preset's own path below
// the family and the preset's slot.
func TestRPMPresetURLs(t *testing.T) {
	want := []string{
		"cdn-ubi.redhat.com", "cdn.amazonlinux.com", "dl.fedoraproject.org", "dl.fedoraproject.org-epel",
		"dl.rockylinux.org", "download.docker.com-rpm", "download.postgresql.org", "mirror.stream.centos.org",
		"packages.microsoft.com-rpm", fixture.RPMPrivate, "repo.almalinux.org", "rpm.nodesource.com",
		"rpm.releases.hashicorp.com", "yum.oracle.com",
	}
	slices.Sort(want)
	if got := fixture.RPMPresets(); !slices.Equal(got, want) {
		t.Errorf("presets %v, want %v", got, want)
	}
	r := fixture.NewRPM(fixture.RPMOptions{Families: []string{"f"}})
	for preset, root := range map[string]string{
		"dl.rockylinux.org":          "/f/dl.rockylinux.org/pub/rocky/",
		"repo.almalinux.org":         "/f/repo.almalinux.org/almalinux/",
		"mirror.stream.centos.org":   "/f/mirror.stream.centos.org/",
		"dl.fedoraproject.org":       "/f/dl.fedoraproject.org/pub/fedora/linux/",
		"dl.fedoraproject.org-epel":  "/f/dl.fedoraproject.org-epel/pub/epel/",
		"yum.oracle.com":             "/f/yum.oracle.com/repo/OracleLinux/",
		"cdn-ubi.redhat.com":         "/f/cdn-ubi.redhat.com/content/public/ubi/dist/",
		"cdn.amazonlinux.com":        "/f/cdn.amazonlinux.com/",
		"download.docker.com-rpm":    "/f/download.docker.com-rpm/linux/",
		"packages.microsoft.com-rpm": "/f/packages.microsoft.com-rpm/",
		"download.postgresql.org":    "/f/download.postgresql.org/pub/repos/yum/",
		"rpm.nodesource.com":         "/f/rpm.nodesource.com/",
		"rpm.releases.hashicorp.com": "/f/rpm.releases.hashicorp.com/",
	} {
		if got := r.UpstreamURL("f", preset); got != root {
			t.Errorf("UpstreamURL(%s) = %s, want %s", preset, got, root)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("an unknown preset did not panic")
		}
	}()
	r.UpstreamURL("f", "nope")
}

// TestRPMStart runs the fixture on a real listener, as the harness does.
func TestRPMStart(t *testing.T) {
	r := fixture.StartRPM(t, fixture.RPMOptions{Families: []string{"f"}})
	resp, err := http.Get(rpmRepo(r, "f", "dl.rockylinux.org", "x86_64") + "repodata/repomd.xml")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET answered %d", resp.StatusCode)
	}
	r.Stop()
	if r.URL() != "" {
		t.Error("URL after Stop")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test -count=1 ./test/e2e/fixture/`
Expected: build failure: `undefined: fixture.RPM…` (the fixture's names).

- [ ] **Step 3: Write the implementation**

Create `test/e2e/fixture/rpm/gen.sh`:

```bash
#!/usr/bin/env bash
# Regenerates the signed RPM repositories of the offline client matrix (rpm
# spec §8.1). It is run by hand, and its output is committed next to it, so
# that the test suite needs no RPM or OpenPGP tool and no network: `bash
# gen.sh` here, then `git add -A .`.
#
# Everything is built in a pinned Fedora container with Fedora's own tools:
# rpmbuild for the packages (a shell script and a data file, so any target
# architecture builds on any host), rpmsign for their signatures, createrepo_c
# for the repository metadata and gpg for the key and the detached signature
# of each repomd.xml. The output is deterministic where the tools allow it
# (SOURCE_DATE_EPOCH, createrepo_c's --revision with
# --set-timestamp-to-revision, file times clamped); the signing key and the
# signatures are not: each run makes a new key, which is harmless since the
# key, the signatures and the repositories are committed together, and only
# the public half is.
#
# What it writes, beside this script:
#
#   RPM-GPG-KEY-kissmirror-test     the public key, ASCII-armored: what a row
#                                   imports with rpm --import, and what every
#                                   key path of the fixture serves
#   packages/*.rpm                  every package file of both generations:
#                                   km-hello-1.0-1 and 1.0-2 for x86_64 and
#                                   aarch64, their .src.rpm, km-data-1.0-1
#                                   (noarch), and epel-release-9-11.kissmirror,
#                                   the stand-in for the epel-release the
#                                   distributions' extras ship (EPEL 9's three
#                                   repository files, and the test key as
#                                   RPM-GPG-KEY-EPEL-9)
#   g1/, g2/                        the repodata/ of the two generations, one
#                                   directory per tree:
#     gz-<arch>/, xz-<arch>/, zst-<arch>/
#                                   one architecture's packages, the noarch
#                                   one and the source package, under
#                                   Packages/k/, primary, filelists and other
#                                   compressed with gzip, xz or zstd (the
#                                   same XML under all three), file names
#                                   prefixed with their sha256 (createrepo_c's
#                                   default, which every preset but Amazon
#                                   Linux keeps)
#     gz-multi/                     both architectures in one repository, as
#                                   packages.microsoft.com publishes them
#     amazon-<arch>/                Amazon Linux's form: simple file names
#                                   (repodata/primary.xml.gz) and packages
#                                   outside the repository, each under
#                                   ../../../../blobstore/<its sha256>/
#   empty/<gz|xz|zst>/              a repository with no package: what every
#                                   enabled section a row does not install from
#                                   (AppStream, updates) serves
#   extras/gz/                      a repository of the stand-in epel-release
#                                   alone: what Rocky Linux's and AlmaLinux's
#                                   extras serve, from which the EPEL guide
#                                   installs it
#   tampered/km-hello-1.0-1.x86_64.rpm
#                                   that package with one byte of its payload
#                                   flipped: same size, a sha256 that no longer
#                                   matches the primary.xml that lists it
#
# Each repodata/ holds repomd.xml, its detached ASCII-armored signature
# repomd.xml.asc (for repo_gpgcheck=1) and the files repomd.xml names.
#
# The packages: km-hello (arch-specific) prints
# "KM-RPM-OK <generation> <arch> data=<km-data's version-release>" and
# requires km-data (noarch), which holds its own version. g1 is km-hello
# 1.0-1 and km-data 1.0-1; g2 adds km-hello 1.0-2 and drops 1.0-1, as a push
# leaves a repository, with km-data unchanged.
set -euo pipefail

# fedora:43, the manifest-list digest taken on 2026-09-26 with
#   docker buildx imagetools inspect fedora:43 --format '{{.Manifest.Digest}}'
IMAGE="fedora@sha256:a651ddf48ea28a06ed4e1e6519f51c9f47e7a5a138722ade87369b8fbb7e5b42"

# The two generations' dates: g2 is a day after g1.
G1_EPOCH=1767225600 # 2026-01-01T00:00:00Z
G2_EPOCH=1767312000 # 2026-01-02T00:00:00Z

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

if [ "${1:-}" != "--inside" ]; then
  exec docker run --rm -v "$HERE:/fixture" -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
    "$IMAGE" bash /fixture/gen.sh --inside
fi

# ---------------------------------------------------------------- in the container

dnf -q -y install rpm-build rpm-sign createrepo_c gnupg2 >/dev/null 2>&1
export LC_ALL=C TZ=UTC

WORK=/work
OUT="$WORK/out"
rm -rf "$WORK"
mkdir -p "$OUT/packages" "$WORK/src"

KEYNAME=RPM-GPG-KEY-kissmirror-test
UID_NAME="KissMirror test repository <nobody@invalid>"
export GNUPGHOME="$WORK/gnupg"
mkdir -p -m 700 "$GNUPGHOME"
gpg -q --batch --pinentry-mode loopback --passphrase '' \
  --quick-generate-key "$UID_NAME" rsa3072 sign never
gpg -q --batch --armor --export "$UID_NAME" >"$OUT/$KEYNAME"

# rpmbuild and rpmsign: v4 packages with a gzip payload, which every rpm of
# the matrix reads (4.16 on EL9 and Amazon Linux, 6.0 on Fedora 43 and 44),
# built and signed without a passphrase.
cat >"$HOME/.rpmmacros" <<EOF
%_topdir $WORK/rpmbuild
%_rpmformat 4
%_binary_payload w9.gzdio
%_source_payload w9.gzdio
%_buildhost kissmirror-fixture
%use_source_date_epoch_as_buildtime 1
%clamp_mtime_to_source_date_epoch 1
%debug_package %{nil}
%_gpg_name $UID_NAME
%_gpg_sign_cmd_extra_args --pinentry-mode loopback --passphrase ''
EOF

cat >"$WORK/src/km-hello.spec" <<'EOF'
Name:      km-hello
Version:   1.0
Release:   %{rel}
Summary:   KissMirror rpm fixture: prints KM-RPM-OK and its generation
License:   MIT
URL:       https://github.com/jonhicks/kissmirror
Requires:  km-data

%description
A package of KissMirror's offline client matrix (rpm spec §8.1): its command
prints KM-RPM-OK, the repository generation it came from, its architecture
and the version of km-data it found.

%install
mkdir -p %{buildroot}/usr/bin
cat > %{buildroot}/usr/bin/km-hello <<SCRIPT
#!/bin/sh
echo "KM-RPM-OK %{gen} %{_target_cpu} data=\$(cat /usr/share/km-data/version)"
SCRIPT
chmod 755 %{buildroot}/usr/bin/km-hello

%files
/usr/bin/km-hello
EOF

cat >"$WORK/src/km-data.spec" <<'EOF'
Name:      km-data
Version:   1.0
Release:   1
Summary:   KissMirror rpm fixture: the data km-hello reads
License:   MIT
URL:       https://github.com/jonhicks/kissmirror
BuildArch: noarch

%description
The data km-hello of KissMirror's offline client matrix reads.

%install
mkdir -p %{buildroot}/usr/share/km-data
echo %{version}-%{release} > %{buildroot}/usr/share/km-data/version

%files
/usr/share/km-data/version
EOF

# The stand-in for EPEL's epel-release: EPEL 9's three repository files,
# exactly as epel-release-9-11.el9 installs them (checked on 2026-09-26),
# and the test key where epel.repo's gpgkey= points.
mkdir -p "$WORK/src/epel"
cp "$OUT/$KEYNAME" "$WORK/src/epel/RPM-GPG-KEY-EPEL-9"
cat >"$WORK/src/epel/epel.repo" <<'EOF'
[epel]
name=Extra Packages for Enterprise Linux 9 - $basearch
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/9/Everything/$basearch/
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-9&arch=$basearch&infra=$infra&content=$contentdir
enabled=1
gpgcheck=1
countme=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9

[epel-debuginfo]
name=Extra Packages for Enterprise Linux 9 - $basearch - Debug
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/9/Everything/$basearch/debug/
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-debug-9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1

[epel-source]
name=Extra Packages for Enterprise Linux 9 - $basearch - Source
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/9/Everything/source/tree/
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-source-9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1
EOF
cat >"$WORK/src/epel/epel-testing.repo" <<'EOF'
[epel-testing]
name=Extra Packages for Enterprise Linux 9 - Testing - $basearch
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/testing/9/Everything/$basearch/
metalink=https://mirrors.fedoraproject.org/metalink?repo=testing-epel9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgcheck=1
countme=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9

[epel-testing-debuginfo]
name=Extra Packages for Enterprise Linux 9 - Testing - $basearch - Debug
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/testing/9/Everything/$basearch/debug/
metalink=https://mirrors.fedoraproject.org/metalink?repo=testing-debug-epel9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1

[epel-testing-source]
name=Extra Packages for Enterprise Linux 9 - Testing - $basearch - Source
# It is much more secure to use the metalink, but if you wish to use a local mirror
# place its address here.
#baseurl=https://download.example/pub/epel/testing/9/Everything/source/tree/
metalink=https://mirrors.fedoraproject.org/metalink?repo=testing-source-epel9&arch=$basearch&infra=$infra&content=$contentdir
enabled=0
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
gpgcheck=1
EOF
cat >"$WORK/src/epel/epel-cisco-openh264.repo" <<'EOF'
[epel-cisco-openh264]
name=Extra Packages for Enterprise Linux 9 openh264 (From Cisco) - $basearch
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-cisco-openh264-9&arch=$basearch
type=rpm
enabled=1
metadata_expire=14d
repo_gpgcheck=0
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
skip_if_unavailable=True

[epel-cisco-openh264-debuginfo]
name=Extra Packages for Enterprise Linux 9 openh264 (From Cisco) - $basearch - Debug
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-cisco-openh264-debug-9&arch=$basearch
type=rpm
enabled=0
metadata_expire=14d
repo_gpgcheck=0
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
skip_if_unavailable=True

[epel-cisco-openh264-source]
name=Extra Packages for Enterprise Linux 9 openh264 (From Cisco) - $basearch - Source
metalink=https://mirrors.fedoraproject.org/metalink?repo=epel-cisco-openh264-source-9&arch=$basearch
type=rpm
enabled=0
metadata_expire=14d
repo_gpgcheck=0
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
skip_if_unavailable=True
EOF
cat >"$WORK/src/epel-release.spec" <<EOF
Name:      epel-release
Version:   9
Release:   11.kissmirror
Summary:   KissMirror rpm fixture: EPEL 9's repository files, signed by the test key
License:   GPL-2.0-only
URL:       https://github.com/jonhicks/kissmirror
BuildArch: noarch

%description
The stand-in for EPEL's epel-release in KissMirror's offline client matrix:
the repository files EPEL 9 ships, the test key as RPM-GPG-KEY-EPEL-9.

%install
mkdir -p %{buildroot}/etc/yum.repos.d %{buildroot}/etc/pki/rpm-gpg
install -m 644 $WORK/src/epel/*.repo %{buildroot}/etc/yum.repos.d/
install -m 644 $WORK/src/epel/RPM-GPG-KEY-EPEL-9 %{buildroot}/etc/pki/rpm-gpg/

%files
%config(noreplace) /etc/yum.repos.d/epel.repo
%config(noreplace) /etc/yum.repos.d/epel-testing.repo
%config(noreplace) /etc/yum.repos.d/epel-cisco-openh264.repo
/etc/pki/rpm-gpg/RPM-GPG-KEY-EPEL-9
EOF

ARCHES="x86_64 aarch64"
RPMS="$WORK/rpmbuild/RPMS"
SRPMS="$WORK/rpmbuild/SRPMS"

# build <spec> [rpmbuild args...]: the binary package(s), and the source
# package where asked for with -ba.
build() {
  local spec=$1
  shift
  rpmbuild --quiet "$@" "$WORK/src/$spec" >/dev/null
}

export SOURCE_DATE_EPOCH=$G1_EPOCH
build km-data.spec -bb
build epel-release.spec -bb
for arch in $ARCHES; do
  build km-hello.spec -bb --target "$arch" --define "rel 1" --define "gen g1"
done
build km-hello.spec -bs --define "rel 1" --define "gen g1"
export SOURCE_DATE_EPOCH=$G2_EPOCH
for arch in $ARCHES; do
  build km-hello.spec -bb --target "$arch" --define "rel 2" --define "gen g2"
done
build km-hello.spec -bs --define "rel 2" --define "gen g2"

cp "$RPMS"/*/*.rpm "$SRPMS"/*.rpm "$OUT/packages/"
# rpmsign warns that it cannot set GPG_TTY with no terminal: harmless here.
rpmsign --addsign "$OUT"/packages/*.rpm > /dev/null 2> >(grep -v GPG_TTY >&2)
# Every signature must verify against the key a row imports.
rpm --import "$OUT/$KEYNAME"
rpm -K "$OUT"/packages/*.rpm | grep -v 'digests signatures OK$' && { echo "gen.sh: a signature does not verify" >&2; exit 1; }
touch -h -d "@$G1_EPOCH" "$OUT"/packages/*.rpm

# repo <out dir> <compression> <form> <packages...>: a repository of the
# given package files, of which only repodata/ is kept. Form std puts the
# files under Packages/k/; form amazon puts each under blobstore/<sha256>/
# and prefixes every location with ../../../../, which is Amazon Linux's
# guids/<guid>/<arch>/ climbing to al2023/, with simple metadata file names.
repo() {
  local out=$1 comp=$2 form=$3 dir sum
  shift 3
  dir="$WORK/repo/$(basename "$(dirname "$out")")-$(basename "$out")"
  rm -rf "$dir"
  mkdir -p "$dir"
  local extra=()
  for f in "$@"; do
    if [ "$form" = amazon ]; then
      sum=$(sha256sum "$OUT/packages/$f" | cut -d' ' -f1)
      mkdir -p "$dir/blobstore/$sum"
      cp -p "$OUT/packages/$f" "$dir/blobstore/$sum/"
    else
      mkdir -p "$dir/Packages/k"
      cp -p "$OUT/packages/$f" "$dir/Packages/k/"
    fi
  done
  if [ "$form" = amazon ]; then
    extra=(--simple-md-filenames --location-prefix ../../../../)
  fi
  createrepo_c --quiet --no-database --general-compress-type "$comp" \
    --revision "$SOURCE_DATE_EPOCH" --set-timestamp-to-revision "${extra[@]}" "$dir" >/dev/null
  gpg -q --batch --pinentry-mode loopback --passphrase '' --local-user "$UID_NAME" \
    --armor --detach-sign -o "$dir/repodata/repomd.xml.asc" "$dir/repodata/repomd.xml"
  gpg -q --batch --verify "$dir/repodata/repomd.xml.asc" "$dir/repodata/repomd.xml" 2>/dev/null
  mkdir -p "$out"
  cp -a "$dir/repodata" "$out/"
}

for gen in g1 g2; do
  case $gen in
    g1) export SOURCE_DATE_EPOCH=$G1_EPOCH rel=1.0-1 ;;
    g2) export SOURCE_DATE_EPOCH=$G2_EPOCH rel=1.0-2 ;;
  esac
  for arch in $ARCHES; do
    files=("km-data-1.0-1.noarch.rpm" "km-hello-$rel.$arch.rpm" "km-hello-$rel.src.rpm")
    repo "$OUT/$gen/gz-$arch" gz std "${files[@]}"
    repo "$OUT/$gen/xz-$arch" xz std "${files[@]}"
    repo "$OUT/$gen/zst-$arch" zstd std "${files[@]}"
    repo "$OUT/$gen/amazon-$arch" gz amazon "km-data-1.0-1.noarch.rpm" "km-hello-$rel.$arch.rpm"
  done
  repo "$OUT/$gen/gz-multi" gz std "km-data-1.0-1.noarch.rpm" "km-hello-$rel.x86_64.rpm" \
    "km-hello-$rel.aarch64.rpm" "km-hello-$rel.src.rpm"
done
export SOURCE_DATE_EPOCH=$G1_EPOCH
repo "$OUT/empty/gz" gz std
repo "$OUT/empty/xz" xz std
repo "$OUT/empty/zst" zstd std
repo "$OUT/extras/gz" gz std "epel-release-9-11.kissmirror.noarch.rpm"

# The tampered copy: one byte of the payload flipped, the size kept. The
# payload is the gzip stream at the end of the file; 16 bytes from the end
# is in its compressed data, before the 8-byte trailer.
mkdir -p "$OUT/tampered"
bad="$OUT/tampered/km-hello-1.0-1.x86_64.rpm"
cp "$OUT/packages/km-hello-1.0-1.x86_64.rpm" "$bad"
off=$(($(stat -c %s "$bad") - 16))
byte=$(od -An -tu1 -j "$off" -N1 "$bad" | tr -d ' ')
printf "$(printf '\\%03o' $((byte ^ 255)))" | dd of="$bad" bs=1 seek="$off" conv=notrunc 2>/dev/null
cmp -s "$bad" "$OUT/packages/km-hello-1.0-1.x86_64.rpm" && { echo "gen.sh: the tampered copy is unchanged" >&2; exit 1; }

find "$OUT" -exec touch -h -d "@$G1_EPOCH" {} +
rm -rf /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/extras /fixture/tampered /fixture/"$KEYNAME"
cp -a "$OUT/." /fixture/
chown -R "$HOST_UID:$HOST_GID" /fixture/packages /fixture/g1 /fixture/g2 /fixture/empty /fixture/extras /fixture/tampered /fixture/"$KEYNAME"
echo "gen.sh: wrote $(find "$OUT" -type f | wc -l) files, $(du -sk "$OUT" | cut -f1) KiB"
```

Create `test/e2e/fixture/rpm.go`:

```go
package fixture

import (
	"bytes"
	"embed"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// RPM is the fixture of the rpm rows (rpm spec §8.1): the signed repositories
// committed under rpm/, which gen.sh regenerates, served under the layout of
// every rpm preset (spec §5.1), once per row family. It never reaches the
// network, and it counts every request so that a row can assert what a
// client made KissMirror ask for.
//
// A request path is /<family>/<preset>/<rest>. The family comes first so that
// the rows that go through the same preset still count separately, and the
// preset second because several real hosts publish their repositories at
// the root of their URL, whose layouts would otherwise meet: each rpm repo
// of the harness points its preset at <URL>/<family>/<preset>/<root>, which
// UpstreamURL spells. <rest> is the path under the preset's root, exactly as
// the real host has it:
//
//	dl.rockylinux.org          pub/rocky/<ver>/BaseOS/<arch>/os/, and
//	                           <ver>/extras/<arch>/os/ listing epel-release
//	repo.almalinux.org         almalinux/<ver>/BaseOS/<arch>/os/, and
//	                           <ver>/extras/<arch>/os/ listing epel-release
//	mirror.stream.centos.org   <n>-stream/BaseOS/<arch>/os/
//	dl.fedoraproject.org       pub/fedora/linux/releases/<ver>/Everything/<arch>/os/
//	                           and development/rawhide/Everything/<arch>/os/
//	dl.fedoraproject.org-epel  pub/epel/<ver>/Everything/<arch>/
//	yum.oracle.com             repo/OracleLinux/OL<n>/baseos/latest/<arch>/
//	cdn-ubi.redhat.com         content/public/ubi/dist/ubi<n>/<ver>/<arch>/baseos/os/
//	cdn.amazonlinux.com        al2023/core/guids/<guid>/<arch>/ (any guid of 64
//	                           hex digits), al2023/<section>/mirrors/<release>/<arch>/mirror.list
//	                           naming RPMAmazonGUID, and the packages under
//	                           al2023/blobstore/<sha256>/
//	download.docker.com-rpm    linux/{centos,rhel,fedora}/<ver>/<arch>/stable/
//	packages.microsoft.com-rpm {rhel,centos,fedora,amazonlinux}/<ver>/prod/, both
//	                           architectures in one repository
//	download.postgresql.org    pub/repos/yum/<major>/redhat/rhel-<ver>-<arch>/
//	rpm.nodesource.com         pub_<major>.x/nodistro/nodejs/<arch>/
//	rpm.releases.hashicorp.com {RHEL,fedora,AmazonLinux}/<ver>/<arch>/stable/
//	private                    private/<any path>/<arch>/, a company repository
//	                           (spec §5.3)
//
// Those directories list the packages: km-hello and km-data, and the source
// package, under Packages/k/ (Amazon Linux's under the blobstore). Every
// other directory below a preset's root that a client asks a repodata/ file
// of is a repository with no package, compressed like the preset's: the
// sections an image enables beside the one a row installs from (AppStream,
// extras, updates, CRB) must answer, or dnf stops. Rocky Linux's and
// AlmaLinux's extras list the stand-in epel-release, as the real ones list
// EPEL's, from which the EPEL guide installs it. The metadata's
// compression is the real host's: zstd for Fedora and Docker, xz for EPEL,
// gzip for the others; Amazon Linux's metadata files have simple names, the
// others' begin with their sha256.
//
// Every repodata/ has repomd.xml.asc, signed with the key RPMKey, which
// every key path of RPMKeyPaths serves, as does any file named
// RPM-GPG-KEY-* and every repomd.xml.key.
//
// Counts are keyed by request path for a GET, whatever its answer, and by
// HeadKey(path) for a HEAD, as the apt and apk fixtures' are.
type RPM struct {
	opts RPMOptions

	mu     sync.Mutex
	gen    map[string]string // family -> RPMGen1 or RPMGen2
	tamper map[string]bool   // family -> tampered package files served
	counts map[string]int

	srv *httptest.Server
}

// RPMOptions configures an rpm fixture.
type RPMOptions struct {
	// Families are the path prefixes served; any other first segment is a
	// 404. Every family starts at RPMGen1.
	Families []string
}

// The repositories' generations and packages as gen.sh writes them.
const (
	// RPMGen1 is the repository before a push: km-hello 1.0-1 and km-data
	// 1.0-1.
	RPMGen1 = "g1"
	// RPMGen2 is the repository after a push: km-hello 1.0-2 replaces 1.0-1,
	// whose file is gone, as a push leaves a repository; km-data is
	// unchanged.
	RPMGen2 = "g2"

	// RPMPackage is the arch-specific package a row installs. Its command,
	// of the same name, prints RPMOutput(gen, arch); it requires km-data,
	// which is noarch.
	RPMPackage     = "km-hello"
	RPMDataPackage = "km-data"

	// RPMKeyName is the file name of the public key: where a row puts RPMKey
	// under /etc/pki/rpm-gpg/, and what the private layout serves it as.
	RPMKeyName = "RPM-GPG-KEY-kissmirror-test"

	// RPMEPELRelease is the stand-in for the epel-release that Rocky
	// Linux's and AlmaLinux's extras list, from which the EPEL guide
	// installs it: it installs EPEL 9's own repository files, and the test
	// key as RPM-GPG-KEY-EPEL-9. It is signed with the test key, as the
	// real one is with the distribution's.
	RPMEPELRelease = "epel-release-9-11.kissmirror.noarch.rpm"

	// RPMPrivate is the pseudo-preset of a company repository, which has no
	// preset: its URL is the fixture's private/ root.
	RPMPrivate = "private"
)

// RPMArches are the architectures of every layout, as dnf's $basearch names
// them.
var RPMArches = []string{"x86_64", "aarch64"}

// RPMRelease is the version-release of km-hello in a generation.
func RPMRelease(gen string) string {
	if gen == RPMGen2 {
		return "1.0-2"
	}
	return "1.0-1"
}

// RPMDataRelease is the version-release of km-data, the same in both
// generations.
const RPMDataRelease = "1.0-1"

// RPMFiles are the package file names a generation's repository of one
// architecture lists: km-data, km-hello of that architecture and its source
// package. Amazon Linux's form lists no source package.
func RPMFiles(gen, arch string) []string {
	return []string{
		RPMDataPackage + "-" + RPMDataRelease + ".noarch.rpm",
		RPMPackage + "-" + RPMRelease(gen) + "." + arch + ".rpm",
		RPMPackage + "-" + RPMRelease(gen) + ".src.rpm",
	}
}

// RPMOutput is what km-hello prints: what a row's stdout assertion looks
// for.
func RPMOutput(gen, arch string) string {
	return "KM-RPM-OK " + gen + " " + arch + " data=" + RPMDataRelease
}

// RPMAmazonGUID is the guids/ directory Amazon Linux's mirror.list names in a
// generation: a new one per release, as cdn.amazonlinux.com's.
func RPMAmazonGUID(gen string) string {
	if gen == RPMGen2 {
		return "2222222222222222222222222222222222222222222222222222222222222222"
	}
	return "1111111111111111111111111111111111111111111111111111111111111111"
}

// rpmDates are the generations' Last-Modified: g2 is a day after g1, as
// gen.sh's SOURCE_DATE_EPOCH.
var rpmDates = map[string]time.Time{
	RPMGen1: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	RPMGen2: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
}

//go:embed rpm/g1 rpm/g2 rpm/empty rpm/extras rpm/packages rpm/tampered rpm/RPM-GPG-KEY-kissmirror-test
var rpmFS embed.FS

// RPMKey is the repositories' public key, ASCII-armored: what a row imports
// with rpm --import, and what every key path of the fixture serves.
func RPMKey() []byte { return mustReadRPM("rpm/" + RPMKeyName) }

func mustReadRPM(name string) []byte {
	b, err := rpmFS.ReadFile(name)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// The forms of the committed trees: the compression of the metadata, or
// Amazon Linux's form.
const (
	rpmGzip   = "gz"
	rpmXZ     = "xz"
	rpmZstd   = "zst"
	rpmAmazon = "amazon"
)

// rpmLayout is one preset as the fixture serves it.
type rpmLayout struct {
	// root is where the preset's URL points, relative to its slot: what the
	// real host's URL has after the host.
	root string
	// repo matches the directories below root that list the packages; its
	// first group is the architecture, and a layout without one publishes
	// both architectures in one repository.
	repo *regexp.Regexp
	// example is one such directory, {arch} standing for the architecture.
	example string
	// form is the committed tree its repositories read.
	form string
	// keys are the key files below root the real host publishes (spec §4.5).
	keys []string
	// extras matches the directories below root that list epel-release
	// alone (RPMEPELRelease), nil for a layout with none.
	extras *regexp.Regexp
}

const rpmArch = `(x86_64|aarch64)`

var rpmLayouts = map[string]rpmLayout{
	"dl.rockylinux.org": {
		root: "pub/rocky/", form: rpmGzip, example: "9/BaseOS/{arch}/os/",
		repo:   regexp.MustCompile(`^[0-9][0-9.]*/BaseOS/` + rpmArch + `/os/$`),
		extras: regexp.MustCompile(`^[0-9][0-9.]*/extras/` + rpmArch + `/os/$`),
	},
	"repo.almalinux.org": {
		root: "almalinux/", form: rpmGzip, example: "9/BaseOS/{arch}/os/",
		repo:   regexp.MustCompile(`^[0-9][0-9.]*/BaseOS/` + rpmArch + `/os/$`),
		extras: regexp.MustCompile(`^[0-9][0-9.]*/extras/` + rpmArch + `/os/$`),
	},
	"mirror.stream.centos.org": {
		root: "", form: rpmGzip, example: "9-stream/BaseOS/{arch}/os/",
		repo: regexp.MustCompile(`^[0-9]+-stream/BaseOS/` + rpmArch + `/os/$`),
	},
	"dl.fedoraproject.org": {
		root: "pub/fedora/linux/", form: rpmZstd, example: "releases/44/Everything/{arch}/os/",
		repo: regexp.MustCompile(`^(?:releases/[0-9]+|development/rawhide)/Everything/` + rpmArch + `/os/$`),
	},
	"dl.fedoraproject.org-epel": {
		root: "pub/epel/", form: rpmXZ, example: "9/Everything/{arch}/",
		repo: regexp.MustCompile(`^[0-9][0-9.]*/Everything/` + rpmArch + `/$`),
		keys: []string{"RPM-GPG-KEY-EPEL-9", "RPM-GPG-KEY-EPEL-10"},
	},
	"yum.oracle.com": {
		root: "repo/OracleLinux/", form: rpmGzip, example: "OL9/baseos/latest/{arch}/",
		repo: regexp.MustCompile(`^OL[0-9]+/baseos/latest/` + rpmArch + `/$`),
	},
	"cdn-ubi.redhat.com": {
		root: "content/public/ubi/dist/", form: rpmGzip, example: "ubi9/9/{arch}/baseos/os/",
		repo: regexp.MustCompile(`^ubi[0-9]+/[0-9][0-9.]*/` + rpmArch + `/baseos/os/$`),
	},
	"cdn.amazonlinux.com": {
		root: "", form: rpmAmazon, example: "al2023/core/guids/" + RPMAmazonGUID(RPMGen1) + "/{arch}/",
		repo: regexp.MustCompile(`^al2023/core/guids/[0-9a-f]{64}/` + rpmArch + `/$`),
	},
	"download.docker.com-rpm": {
		root: "linux/", form: rpmZstd, example: "centos/9/{arch}/stable/",
		repo: regexp.MustCompile(`^(?:centos|rhel|fedora)/[0-9][0-9.]*/` + rpmArch + `/stable/$`),
		keys: []string{"centos/gpg", "rhel/gpg", "fedora/gpg"},
	},
	"packages.microsoft.com-rpm": {
		root: "", form: rpmGzip, example: "rhel/9/prod/",
		repo: regexp.MustCompile(`^(?:rhel|centos|fedora|amazonlinux)/[0-9][0-9.]*/prod/$`),
		keys: []string{"keys/microsoft.asc"},
	},
	"download.postgresql.org": {
		root: "pub/repos/yum/", form: rpmGzip, example: "17/redhat/rhel-9-{arch}/",
		repo: regexp.MustCompile(`^[0-9]+/redhat/rhel-[0-9][0-9.]*-` + rpmArch + `/$`),
		// PGDG signs its aarch64 repositories with a key of their own
		// (checked on 2026-09-26: the RHEL key fails repo_gpgcheck there).
		keys: []string{"keys/PGDG-RPM-GPG-KEY-RHEL", "keys/PGDG-RPM-GPG-KEY-AARCH64-RHEL"},
	},
	"rpm.nodesource.com": {
		root: "", form: rpmGzip, example: "pub_22.x/nodistro/nodejs/{arch}/",
		repo: regexp.MustCompile(`^pub_[0-9]+\.x/nodistro/nodejs/` + rpmArch + `/$`),
		keys: []string{"gpgkey/ns-operations-public.key"},
	},
	"rpm.releases.hashicorp.com": {
		root: "", form: rpmGzip, example: "RHEL/9/{arch}/stable/",
		repo: regexp.MustCompile(`^(?:RHEL|fedora|AmazonLinux)/[0-9][0-9.]*/` + rpmArch + `/stable/$`),
		keys: []string{"gpg"},
	},
	RPMPrivate: {
		root: "private/", form: rpmGzip, example: "el9/{arch}/",
		repo: regexp.MustCompile(`^(?:[A-Za-z0-9._-]+/)*` + rpmArch + `/$`),
		keys: []string{RPMKeyName},
	},
}

// RPMPresets are the rpm presets the fixture stands in for, sorted, with
// RPMPrivate.
func RPMPresets() []string { return slices.Sorted(maps.Keys(rpmLayouts)) }

// RPMKeyPaths are the key files a preset's host publishes, relative to the
// preset's root (spec §4.5): each serves RPMKey.
func RPMKeyPaths(preset string) []string { return slices.Clone(rpmLayoutOf(preset).keys) }

func rpmLayoutOf(preset string) rpmLayout {
	l, ok := rpmLayouts[preset]
	if !ok {
		panic("fixture: no rpm preset " + preset)
	}
	return l
}

// UpstreamURL is what an rpm repo of the harness sets as its upstream's url
// for one family: the fixture's base, the family, the preset's slot, then
// the path the real preset URL has. The client-side path under the repo is
// then the real one: <mirror>/rocky/9/BaseOS/x86_64/os/.
func (r *RPM) UpstreamURL(family, preset string) string {
	return r.URL() + "/" + family + "/" + preset + "/" + rpmLayoutOf(preset).root
}

// RPMRepoPath is one directory of a preset's layout that lists the packages of
// an architecture, relative to the preset's root: the path below a repo that
// a client's baseurl names, such as 9/BaseOS/x86_64/os/. The Microsoft
// layout's has no architecture.
func RPMRepoPath(preset, arch string) string {
	return strings.ReplaceAll(rpmLayoutOf(preset).example, "{arch}", arch)
}

// NewRPM builds an rpm fixture without starting a listener.
func NewRPM(o RPMOptions) *RPM {
	r := &RPM{opts: o, gen: map[string]string{}, tamper: map[string]bool{}, counts: map[string]int{}}
	for _, f := range o.Families {
		r.gen[f] = RPMGen1
	}
	return r
}

// StartRPM runs an rpm fixture on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartRPM(t testing.TB, o RPMOptions) *RPM {
	t.Helper()
	r := NewRPM(o)
	r.srv = httptest.NewServer(r.Handler())
	t.Cleanup(r.Stop)
	return r
}

// URL is the fixture's base URL.
func (r *RPM) URL() string {
	if r.srv == nil {
		return ""
	}
	return r.srv.URL
}

// Stop closes the listener. The counts stay readable afterwards.
func (r *RPM) Stop() {
	if r.srv != nil {
		r.srv.Close()
		r.srv = nil
	}
}

// SetGeneration moves a family's repositories to another generation, every
// layout at once: a push (the rpm-push row of spec §8.2).
func (r *RPM) SetGeneration(family, gen string) error {
	if gen != RPMGen1 && gen != RPMGen2 {
		return fmt.Errorf("fixture: no rpm generation %q", gen)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.gen[family]; !ok {
		return fmt.Errorf("fixture: no rpm family %q", family)
	}
	r.gen[family] = gen
	return nil
}

// Generation is the generation a family serves now.
func (r *RPM) Generation(family string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gen[family]
}

// TamperPackages makes a family serve the committed tampered copy in place of
// the package file it replaces (x86_64's km-hello 1.0-1, one payload byte
// flipped, the size kept), or the good one again: a file altered upstream
// behind its primary.xml (acceptance criterion 2), which the mirror must
// refuse.
func (r *RPM) TamperPackages(family string, on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tamper[family] = on
}

// Snapshot is the request counter as it stands.
func (r *RPM) Snapshot() Counts {
	r.mu.Lock()
	defer r.mu.Unlock()
	return Counts(maps.Clone(r.counts))
}

// Handler is the fixture as an http.Handler.
func (r *RPM) Handler() http.Handler { return http.HandlerFunc(r.serve) }

var (
	rpmMirrorListRE = regexp.MustCompile(`^al2023/([a-z0-9-]+)/mirrors/[^/]+/((?:[a-z0-9_]+/)?[A-Za-z0-9_]+)/mirror\.list$`)
	rpmBlobRE       = regexp.MustCompile(`^al2023/blobstore/([0-9a-f]{64})/([^/]+\.rpm)$`)
)

func (r *RPM) serve(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the fixture serves reads only", http.StatusMethodNotAllowed)
		return
	}
	segs := strings.SplitN(strings.TrimPrefix(req.URL.Path, "/"), "/", 3)
	family := segs[0]
	r.mu.Lock()
	gen, known := r.gen[family]
	tamper := r.tamper[family]
	if known {
		if req.Method == http.MethodHead {
			r.counts[HeadKey(req.URL.Path)]++
		} else {
			r.counts[req.URL.Path]++
		}
	}
	r.mu.Unlock()
	if !known || len(segs) < 3 {
		http.NotFound(w, req)
		return
	}
	l, ok := rpmLayouts[segs[1]]
	if !ok {
		http.NotFound(w, req)
		return
	}
	rest, ok := strings.CutPrefix(segs[2], l.root)
	if !ok {
		http.NotFound(w, req)
		return
	}
	name, body := l.resolve(rest, gen, tamper)
	if body == nil {
		http.NotFound(w, req)
		return
	}
	switch {
	case strings.HasSuffix(name, ".rpm"):
		w.Header().Set("Content-Type", "application/x-rpm")
	case strings.HasSuffix(name, ".xml"):
		w.Header().Set("Content-Type", "application/xml")
	default:
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	// The ETag and Last-Modified make a revalidation of a repomd.xml a 304
	// until the family moves to the other generation.
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	http.ServeContent(w, req, "", rpmDates[gen], bytes.NewReader(body))
}

// resolve is what a path below a layout's root serves in a generation: the
// embedded file's name and bytes, or no bytes for a 404.
func (l rpmLayout) resolve(rest, gen string, tamper bool) (string, []byte) {
	read := func(name string) (string, []byte) {
		b, err := rpmFS.ReadFile(name)
		if err != nil {
			return name, nil
		}
		return name, b
	}
	if rest == "" || strings.HasSuffix(rest, "/") {
		return "", nil // a listing: no host of the matrix is asked for one
	}
	if slices.Contains(l.keys, rest) || strings.HasPrefix(path.Base(rest), "RPM-GPG-KEY-") {
		return RPMKeyName, RPMKey()
	}
	if l.form == rpmAmazon {
		if m := rpmMirrorListRE.FindStringSubmatch(rest); m != nil {
			line := "https://cdn.amazonlinux.com/al2023/" + m[1] + "/guids/" + RPMAmazonGUID(gen) + "/" + m[2] + "/\n"
			return "mirror.list", []byte(line)
		}
		if m := rpmBlobRE.FindStringSubmatch(rest); m != nil {
			return l.blob(m[1], m[2], gen, tamper)
		}
	}
	dir, file := path.Split(rest)
	if repo, ok := strings.CutSuffix(dir, "repodata/"); ok {
		if file == "repomd.xml.key" {
			return RPMKeyName, RPMKey()
		}
		return read("rpm/" + l.tree(repo, gen) + "/repodata/" + file)
	}
	repo, ok := strings.CutSuffix(dir, "Packages/k/")
	if !ok || l.form == rpmAmazon {
		return "", nil
	}
	if l.extras != nil && l.extras.MatchString(repo) {
		if file != RPMEPELRelease {
			return "", nil
		}
		return read("rpm/packages/" + file)
	}
	m := l.repo.FindStringSubmatch(repo)
	if m == nil {
		return "", nil
	}
	arches := RPMArches
	if len(m) > 1 {
		arches = []string{m[1]}
	}
	for _, arch := range arches {
		if slices.Contains(RPMFiles(gen, arch), file) {
			return read(rpmPackageFile(file, tamper))
		}
	}
	return "", nil
}

// tree is the committed tree a repository directory of the layout reads in a
// generation: its form's for the directories that list the packages, the
// extras for those that list epel-release, whatever the generation, the
// empty repository of its compression for any other.
func (l rpmLayout) tree(repo, gen string) string {
	m := l.repo.FindStringSubmatch(repo)
	switch {
	case m == nil && l.extras != nil && l.extras.MatchString(repo):
		return "extras/" + rpmGzip
	case m == nil && l.form == rpmAmazon:
		return "empty/" + rpmGzip
	case m == nil:
		return "empty/" + l.form
	case len(m) == 1:
		return gen + "/" + l.form + "-multi"
	}
	return gen + "/" + l.form + "-" + m[1]
}

// blob is Amazon Linux's blobstore: a package file of the generation, of
// either architecture, whose good copy's sha256 names the directory.
func (l rpmLayout) blob(sum, file, gen string, tamper bool) (string, []byte) {
	for _, arch := range RPMArches {
		if !slices.Contains(RPMFiles(gen, arch)[:2], file) {
			continue
		}
		good, err := rpmFS.ReadFile(rpmPackageFile(file, false))
		if err != nil || hexSum(good) != sum {
			return "", nil
		}
		name := rpmPackageFile(file, tamper)
		b, err := rpmFS.ReadFile(name)
		if err != nil {
			return "", nil
		}
		return name, b
	}
	return "", nil
}

// rpmPackageFile is the embedded file of a package: the committed copy, or
// the tampered one where there is one and the family is tampered.
func rpmPackageFile(file string, tamper bool) string {
	if tamper {
		if _, err := rpmFS.Open("rpm/tampered/" + file); err == nil {
			return "rpm/tampered/" + file
		}
	}
	return "rpm/packages/" + file
}

// The classes of rpm spec §4.1, as the fixture counts them. A listing (a
// path ending in /) is "other" here: the fixture has none.
const (
	RPMClassAnchor  = "anchor"  // repodata/repomd.xml and its signature files
	RPMClassIndex   = "index"   // any other file under repodata/
	RPMClassPackage = "package" // *.rpm
	RPMClassOther   = "other"   // keys, mirror.list and the rest
)

// RPMClass sorts a path (a request path, a key or a path under a root) into
// the class of rpm spec §4.1 it belongs to.
func RPMClass(p string) string {
	dir, base := path.Split(p)
	switch {
	case base == "":
		return RPMClassOther
	case strings.HasSuffix(dir, "/repodata/") || dir == "repodata/":
		if base == "repomd.xml" || base == "repomd.xml.asc" || base == "repomd.xml.key" {
			return RPMClassAnchor
		}
		return RPMClassIndex
	case strings.HasSuffix(base, ".rpm"):
		return RPMClassPackage
	}
	return RPMClassOther
}

// rpmFamily is whether a counted path (GETs only: a HEAD's key does not
// start with /) is one of a family's of a class. A package counts when it is
// one a row installs, km-hello or km-data: the stand-in epel-release, which
// the EPEL row installs from the extras beside them, is left out, so that
// the row's counts are those of EPEL's own packages.
func rpmFamily(family, class string) func(string) bool {
	prefix := "/" + family + "/"
	return func(p string) bool {
		if !strings.HasPrefix(p, prefix) || RPMClass(p) != class {
			return false
		}
		return class != RPMClassPackage || strings.HasPrefix(path.Base(p), "km-")
	}
}

// RPMPackages is how many package files a family was asked for.
func (c Counts) RPMPackages(family string) int {
	return c.Matching(rpmFamily(family, RPMClassPackage))
}

// RPMAnchors is how many anchor-class requests (repomd.xml and its signature
// files) a family answered, revalidations included.
func (c Counts) RPMAnchors(family string) int { return c.Matching(rpmFamily(family, RPMClassAnchor)) }

// rpmAnchor counts one file of the anchor class of a family.
func (c Counts) rpmAnchor(family, base string) int {
	keep := rpmFamily(family, RPMClassAnchor)
	return c.Matching(func(p string) bool { return keep(p) && path.Base(p) == base })
}

// RPMRepomds is how many repomd.xml requests a family answered,
// revalidations included.
func (c Counts) RPMRepomds(family string) int { return c.rpmAnchor(family, "repomd.xml") }

// RPMSignatures is how many repomd.xml.asc requests a family answered: a
// client with repo_gpgcheck=1 asks for one beside each repomd.xml.
func (c Counts) RPMSignatures(family string) int { return c.rpmAnchor(family, "repomd.xml.asc") }

// RPMOthers is how many files of the other class (keys, mirror.list) a
// family was asked for.
func (c Counts) RPMOthers(family string) int { return c.Matching(rpmFamily(family, RPMClassOther)) }

// RPMIndexes is how many index files (primary, filelists, other) a family
// was asked for.
func (c Counts) RPMIndexes(family string) int { return c.Matching(rpmFamily(family, RPMClassIndex)) }

// rpmRepeated is the paths of a family's class asked for more than max
// times, with their counts: what a repeat check names.
func (c Counts) rpmRepeated(family, class string, max int) []string {
	keep := rpmFamily(family, class)
	var out []string
	for p, n := range c {
		if keep(p) && n > max {
			out = append(out, fmt.Sprintf("%s %d times", p, n))
		}
	}
	slices.Sort(out)
	return out
}

// rpmRepeats is the most times one path of a family's class was asked for.
func (c Counts) rpmRepeats(family, class string) int {
	keep, most := rpmFamily(family, class), 0
	for p, n := range c {
		if keep(p) && n > most {
			most = n
		}
	}
	return most
}

// RPMPackageRepeats is the most times one package file of a family was
// asked for: 1 is "every package file fetched from the upstream once".
func (c Counts) RPMPackageRepeats(family string) int { return c.rpmRepeats(family, RPMClassPackage) }

// RPMIndexRepeats is the most times one index file of a family was asked
// for: 1 is "every index file fetched once", the immutable objects of spec
// §4.3.
func (c Counts) RPMIndexRepeats(family string) int { return c.rpmRepeats(family, RPMClassIndex) }

// RPMExpect is what an rpm row's `fixture:` block may assert, counted over
// the row's own family. The matrix inlines it into its Fixture block, so the
// keys sit beside the pypi, apt and apk ones.
type RPMExpect struct {
	// PackagesFirstMin is the least number of package files the first run
	// made the fixture serve: a cold install really went upstream.
	PackagesFirstMin int `yaml:"rpm_packages_min"`
	// PackagesLast is how many the last run may make it serve. Zero is the
	// second container's install of acceptance criterion 1.
	PackagesLast *int `yaml:"rpm_packages_last"`
	// PackageRepeatsMax is the most times any one package file may have been
	// fetched over the whole row: 1 is "fetched once, served from disk after".
	PackageRepeatsMax *int `yaml:"rpm_package_repeats_max"`
	// RepomdMin is the least number of repomd.xml requests the row made the
	// fixture answer: dnf makecache went through the mirror.
	RepomdMin int `yaml:"rpm_repomd_min"`
	// RepomdLast is how many the last run may make it answer. Zero is a
	// repomd.xml served from the cache within its ttl.
	RepomdLast *int `yaml:"rpm_repomd_last"`
	// IndexRepeatsMax is the most times any one index file may have been
	// fetched over the whole row: 1 is the immutable index file of spec §4.3.
	IndexRepeatsMax *int `yaml:"rpm_index_repeats_max"`
	// SignaturesMin is the least number of repomd.xml.asc requests the row
	// made the fixture answer: repo_gpgcheck=1 went through the mirror.
	SignaturesMin int `yaml:"rpm_signatures_min"`
	// OthersMin is the least number of other-class files (a key, Amazon
	// Linux's mirror.list) the row made the fixture serve: the file a guide
	// or dnf fetches through the mirror (spec §4.5).
	OthersMin int `yaml:"rpm_others_min"`
}

// Check returns what does not hold, one line each, empty when all does.
func (e RPMExpect) Check(family string, first, last, total Counts) []string {
	var out []string
	if n := first.RPMPackages(family); n < e.PackagesFirstMin {
		out = append(out, fmt.Sprintf("the first run made the fixture serve %d package files, want at least %d (%v)",
			n, e.PackagesFirstMin, first.Paths()))
	}
	if e.PackagesLast != nil {
		if n := last.RPMPackages(family); n != *e.PackagesLast {
			out = append(out, fmt.Sprintf("the last run made the fixture serve %d package files, want %d (%v)",
				n, *e.PackagesLast, last.Paths()))
		}
	}
	if e.PackageRepeatsMax != nil {
		if n := total.RPMPackageRepeats(family); n > *e.PackageRepeatsMax {
			out = append(out, fmt.Sprintf("a package file was fetched %d times, want at most %d (%v)",
				n, *e.PackageRepeatsMax, total.rpmRepeated(family, RPMClassPackage, *e.PackageRepeatsMax)))
		}
	}
	if n := total.RPMRepomds(family); n < e.RepomdMin {
		out = append(out, fmt.Sprintf("the fixture answered %d repomd.xml requests, want at least %d (%v)",
			n, e.RepomdMin, total.Paths()))
	}
	if e.RepomdLast != nil {
		if n := last.RPMRepomds(family); n != *e.RepomdLast {
			out = append(out, fmt.Sprintf("the last run made the fixture answer %d repomd.xml requests, want %d (%v)",
				n, *e.RepomdLast, last.Paths()))
		}
	}
	if e.IndexRepeatsMax != nil {
		if n := total.RPMIndexRepeats(family); n > *e.IndexRepeatsMax {
			out = append(out, fmt.Sprintf("an index file was fetched %d times, want at most %d (%v)",
				n, *e.IndexRepeatsMax, total.rpmRepeated(family, RPMClassIndex, *e.IndexRepeatsMax)))
		}
	}
	if n := total.RPMSignatures(family); n < e.SignaturesMin {
		out = append(out, fmt.Sprintf("the fixture answered %d repomd.xml.asc requests, want at least %d (%v)",
			n, e.SignaturesMin, total.Paths()))
	}
	if n := total.RPMOthers(family); n < e.OthersMin {
		out = append(out, fmt.Sprintf("the fixture served %d keys and other files, want at least %d (%v)",
			n, e.OthersMin, total.Paths()))
	}
	return out
}
```

Create `test/e2e/rpm_test.go`:

```go
//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The rpm rows of rpm spec §8.2. Each row has a repo of its own, named by
// `repo:` (the family by default), with the preset `rpm_preset:` names and
// that preset's URL pointed at the row's family on the rpm fixture: the
// guides are rendered for the real host (dl.rockylinux.org,
// cdn.amazonlinux.com), so the rewrite of a guide is under test, and a row
// counts only what its own client made the fixture serve. The rows that take
// the catalogue's names (rocky, fedora, the third-party repositories) run
// the guides a user of the catalogue reads.
//
// A row keeps the image's own repository files and runs the guide's
// snippets verbatim. The prelude writes the fixture's public key to
// rpmKeyFile; a distribution row imports it with rpm --import in its setup,
// since the image's repository files name the distribution's own key, and a
// third-party row leaves it to dnf, which fetches the key its repository
// file names through the mirror.

// rpmKeyFile is where the prelude of an rpm row puts the fixture's public
// key.
const rpmKeyFile = "/etc/pki/rpm-gpg/" + fixture.RPMKeyName

// rpmDefaultTTL keeps an rpm row's repomd.xml fresh for the length of a row,
// like the other formats' pages: only the push row revalidates.
const rpmDefaultTTL = "10m"

// rpmTamperFamily is the family and the repo of assertRPMTamper, which no
// row owns.
const rpmTamperFamily = "rpm-tamper"

func (r *Row) normaliseRPM() error {
	if r.Registry != "" || r.MoveTag != nil {
		return fmt.Errorf("registry and move_tag are for oci rows")
	}
	if !slices.Contains(fixture.RPMPresets(), r.RPMPreset) {
		return fmt.Errorf("rpm_preset %q is not one of %v", r.RPMPreset, fixture.RPMPresets())
	}
	if r.Repo == "" {
		r.Repo = r.Family
	}
	for repo, preset := range r.RPMRepos {
		if !slices.Contains(fixture.RPMPresets(), preset) || preset == fixture.RPMPrivate {
			return fmt.Errorf("rpm_repos: %s: %q is not a preset of %v", repo, preset, fixture.RPMPresets())
		}
		if repo == r.Repo || repo == rpmTamperFamily {
			return fmt.Errorf("rpm_repos: %s is the row's own repo or the tamper check's", repo)
		}
	}
	for s, repo := range r.SnippetRepos {
		if !slices.Contains(r.Snippets, s) {
			return fmt.Errorf("snippet_repos names %q, which the row does not run", s)
		}
		if _, ok := r.RPMRepos[repo]; !ok && repo != r.Repo {
			return fmt.Errorf("snippet_repos: %s is not a repo of the row", repo)
		}
	}
	if r.Repo == rpmTamperFamily || r.Family == rpmTamperFamily {
		return fmt.Errorf("%s is the tamper check's own repo and family", rpmTamperFamily)
	}
	if r.RPMTTL == "" {
		r.RPMTTL = rpmDefaultTTL
	}
	if _, err := time.ParseDuration(r.RPMTTL); err != nil {
		return fmt.Errorf("rpm_ttl: %w", err)
	}
	switch r.RPMGeneration {
	case "", fixture.RPMGen1, fixture.RPMGen2:
	default:
		return fmt.Errorf("rpm_generation %q is not %s or %s", r.RPMGeneration, fixture.RPMGen1, fixture.RPMGen2)
	}
	if r.RPMGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("rpm_generation moves the repository after the first run: the row needs runs: 2 or more")
	}
	return nil
}

// rpmRows are the rpm rows of the matrix, and rpmFamilies their families
// with the tamper check's.
func rpmRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "rpm" {
			out = append(out, r)
		}
	}
	return out
}

func rpmFamilies(rows []*Row) []string {
	out := []string{rpmTamperFamily}
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// rpmConfig is the repos: entries of the rpm rows, appended to the
// instance's configuration: one repo per row, and one per entry of its
// rpm_repos, each with its preset pointed at the row's family on the
// fixture, and the tamper check's. A company
// repository (fixture.RPMPrivate) has no preset: its upstream is named, as
// spec §5.3 writes it.
func (in *instance) rpmConfig() string {
	var b strings.Builder
	upstream := func(repo, family, preset, ttl string) {
		fmt.Fprintf(&b, "  %s:\n    format: rpm\n    upstreams:\n", repo)
		if preset == fixture.RPMPrivate {
			fmt.Fprintf(&b, "      - name: company\n")
		} else {
			fmt.Fprintf(&b, "      - preset: %s\n", preset)
		}
		fmt.Fprintf(&b, "        url: %q\n        ttl: %s\n", in.rpm.UpstreamURL(family, preset), ttl)
	}
	for _, r := range in.rpmRows {
		upstream(r.Repo, r.Family, r.RPMPreset, r.RPMTTL)
		for _, repo := range slices.Sorted(maps.Keys(r.RPMRepos)) {
			upstream(repo, r.Family, r.RPMRepos[repo], r.RPMTTL)
		}
	}
	upstream(rpmTamperFamily, rpmTamperFamily, "dl.rockylinux.org", rpmDefaultTTL)
	return b.String()
}

// rpmPush is the push of the rpm-push row: the family moves to the row's
// generation, every layout at once. The row's repo has a ttl of 0s, so the
// next dnf makecache revalidates repomd.xml and sees it.
func (in *instance) rpmPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.rpm.SetGeneration(r.Family, r.RPMGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the rpm fixture moved %s to %s: a push", r.Family, r.RPMGeneration)
}

// rpmPrelude puts the fixture's key where a row's setup imports it from.
func rpmPrelude(b *strings.Builder) {
	fmt.Fprintf(b, "mkdir -p %s\n", rpmKeyFile[:strings.LastIndexByte(rpmKeyFile, '/')])
	heredoc(b, rpmKeyFile, string(fixture.RPMKey()))
}

// assertRPM checks what an rpm row made the fixture serve (acceptance
// criterion 1: the second install fetched no package file).
func assertRPM(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.RPMExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// rpmPrimaryRE finds the primary index's location in a repomd.xml.
var rpmPrimaryRE = regexp.MustCompile(`(?s)<data type="primary">.*?<location href="([^"]+)"`)

// assertRPMTamper is acceptance criterion 2: a package file altered on the
// upstream behind the primary.xml the mirror served is refused and not
// stored, however often it is asked for: with a 502 when the fill failed
// before the answer started, and otherwise with a transfer broken before its
// last byte, which the engine withholds until the checksum passed, so that
// no client takes the altered file for a whole one; the good file, once the
// upstream has it again, is stored, and keeps being served from the store
// while the upstream is altered once more. It needs no container: the
// requests are the harness's own, on the tamper check's repo.
//
// The client keeps no connection alive: after a transfer the mirror broke,
// a kept connection is the next request's EOF, which is not the answer
// under test. A request that fails outright (EOF, a reset) is the broken
// transfer, as a short body is.
func assertRPMTamper(t *testing.T, in *instance) {
	t.Run(rpmTamperFamily, func(t *testing.T) {
		dir := "/" + fixture.RPMRepoPath("dl.rockylinux.org", "x86_64")
		pkg := dir + "Packages/k/km-hello-1.0-1.x86_64.rpm"
		mirror := "http://" + in.addr + "/" + rpmTamperFamily
		upstream := strings.TrimPrefix(in.rpm.UpstreamURL(rpmTamperFamily, "dl.rockylinux.org"), in.rpm.URL()) +
			strings.TrimPrefix(pkg, "/")
		client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		// get answers the status and the body, or 0 for a transfer that
		// broke before its end or a request that failed.
		get := func(p string) (int, []byte) {
			t.Helper()
			resp, err := client.Get(mirror + p)
			if err != nil {
				return 0, nil
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return 0, nil
			}
			return resp.StatusCode, body
		}
		defer in.rpm.TamperPackages(rpmTamperFamily, false)

		// repomd.xml and the primary index first, as dnf asks for them: the
		// mirror then holds the table the package file is verified against
		// (spec §4.4).
		code, repomd := get(dir + "repodata/repomd.xml")
		if code != http.StatusOK {
			t.Fatalf("repomd.xml answered %d", code)
		}
		m := rpmPrimaryRE.FindSubmatch(repomd)
		if m == nil {
			t.Fatalf("repomd.xml names no primary index:\n%s", repomd)
		}
		if code, _ := get(dir + string(m[1])); code != http.StatusOK {
			t.Fatalf("the primary index answered %d", code)
		}
		in.rpm.TamperPackages(rpmTamperFamily, true)
		before := in.rpm.Snapshot()
		for i := 1; i <= 2; i++ {
			if code, _ := get(pkg); code != http.StatusBadGateway && code != 0 {
				t.Errorf("fill %d of the altered file answered %d, want 502 or a broken transfer", i, code)
			}
		}
		if n := in.rpm.Snapshot().Since(before)[upstream]; n != 2 {
			t.Errorf("the upstream was asked %d times for the altered file, want 2: a refused fill stores nothing", n)
		}

		in.rpm.TamperPackages(rpmTamperFamily, false)
		code, good := get(pkg)
		if code != http.StatusOK {
			t.Fatalf("the good file answered %d", code)
		}
		in.rpm.TamperPackages(rpmTamperFamily, true)
		before = in.rpm.Snapshot()
		if code, again := get(pkg); code != http.StatusOK || !bytes.Equal(again, good) {
			t.Errorf("with the upstream altered again, the stored copy answered %d, same bytes %v", code, bytes.Equal(again, good))
		}
		if n := in.rpm.Snapshot().Since(before)[upstream]; n != 0 {
			t.Errorf("the stored copy went to the upstream %d times", n)
		}
		in.assertMetrics(t, &Row{Assert: Assert{Metrics: []MetricAssert{{
			Name: "kissmirror_hash_mismatch_total", Labels: []string{`repo="` + rpmTamperFamily + `"`}, Value: 2,
		}}}})
	})
}
```

Replace `test/e2e/apk_test.go`:

```go
//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The apk rows of apk spec §8.2. Each row has a repo of its own, named by
// `repo:` (the family by default), with the preset `apk_preset:` names and
// that preset's URL pointed at the row's family on the apk fixture: the
// guides are rendered for the real host (dl-cdn.alpinelinux.org,
// packages.wolfi.dev), so the rewrite of a guide is under test, and a row
// counts only what its own client made the fixture serve. Two rows take the
// catalogue's names, alpine and wolfi, so that the guides a user of the
// catalogue reads are among those run.
//
// A row writes /etc/apk/repositories naming the real host, with the
// fixture's key in /etc/apk/keys/ where the harness puts it (apkKeyFile),
// then runs the guide's snippets verbatim.

// apkKeyFile is where the prelude of an apk row puts the fixture's public
// key: the name every signature of the fixture carries.
const apkKeyFile = "/etc/apk/keys/" + fixture.APKKeyName

// apkDefaultTTL keeps an apk row's indexes fresh for the length of a row,
// like the other formats' pages: only the push row revalidates.
const apkDefaultTTL = "10m"

// apkTamperFamily is the family and the repo of assertAPKTamper, which no
// row owns.
const apkTamperFamily = "apk-tamper"

func (r *Row) normaliseAPK() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if !slices.Contains(fixture.APKPresets(), r.APKPreset) {
		return fmt.Errorf("apk_preset %q is not one of %v", r.APKPreset, fixture.APKPresets())
	}
	if r.Repo == "" {
		r.Repo = r.Family
	}
	if r.Repo == apkTamperFamily || r.Family == apkTamperFamily {
		return fmt.Errorf("%s is the tamper check's own repo and family", apkTamperFamily)
	}
	if r.APKTTL == "" {
		r.APKTTL = apkDefaultTTL
	}
	if _, err := time.ParseDuration(r.APKTTL); err != nil {
		return fmt.Errorf("apk_ttl: %w", err)
	}
	switch r.APKGeneration {
	case "", fixture.APKGen1, fixture.APKGen2:
	default:
		return fmt.Errorf("apk_generation %q is not %s or %s", r.APKGeneration, fixture.APKGen1, fixture.APKGen2)
	}
	if r.APKGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("apk_generation moves the repository after the first run: the row needs runs: 2 or more")
	}
	return nil
}

// apkRows are the apk rows of the matrix, and apkFamilies their families
// with the tamper check's.
func apkRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "apk" {
			out = append(out, r)
		}
	}
	return out
}

func apkFamilies(rows []*Row) []string {
	out := []string{apkTamperFamily}
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// apkConfig is the repos: entries of the apk rows, appended to the
// instance's configuration: one repo per row, each with its preset pointed at
// the row's family on the fixture, and the tamper check's. A company
// repository (fixture.APKPrivate) has no preset: its upstream is named, as
// spec §5.3 writes it.
func (in *instance) apkConfig() string {
	var b strings.Builder
	upstream := func(repo, family, preset, ttl string) {
		fmt.Fprintf(&b, "  %s:\n    format: apk\n    upstreams:\n", repo)
		if preset == fixture.APKPrivate {
			fmt.Fprintf(&b, "      - name: company\n")
		} else {
			fmt.Fprintf(&b, "      - preset: %s\n", preset)
		}
		fmt.Fprintf(&b, "        url: %q\n        ttl: %s\n", in.apk.UpstreamURL(family, preset), ttl)
	}
	for _, r := range in.apkRows {
		upstream(r.Repo, r.Family, r.APKPreset, r.APKTTL)
	}
	upstream(apkTamperFamily, apkTamperFamily, "dl-cdn.alpinelinux.org", apkDefaultTTL)
	return b.String()
}

// apkPush is the push of the apk-push row: the family moves to the row's
// generation, every layout at once. The row's repo has a ttl of 0s, so the
// next apk update revalidates the index and sees it.
func (in *instance) apkPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.apk.SetGeneration(r.Family, r.APKGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the apk fixture moved %s to %s: a push", r.Family, r.APKGeneration)
}

// apkPrelude puts the fixture's key where apk looks for it.
func apkPrelude(b *strings.Builder) {
	fmt.Fprintf(b, "mkdir -p %s\n", apkKeyFile[:strings.LastIndexByte(apkKeyFile, '/')])
	heredoc(b, apkKeyFile, string(fixture.APKKey()))
}

// assertAPK checks what an apk row made the fixture serve (acceptance
// criterion 1: the second install fetched no package file).
func assertAPK(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.APKExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// assertAPKTamper is acceptance criterion 2: a package file altered on the
// upstream behind the index the mirror served is refused and not stored,
// however often it is asked for: with a 502 when the verifier failed before
// the answer started, and otherwise with a transfer broken before its last
// byte, which the engine withholds until the verifier passed (apk spec §6),
// so that no client takes the altered file for a whole one; the good file, once the upstream
// has it again, is stored, and keeps being served from the store while the
// upstream is altered once more. It needs no container: the requests are
// the harness's own, on the tamper check's repo.
//
// The client keeps no connection alive: after a transfer the mirror broke,
// a kept connection is the next request's EOF, which is not the answer
// under test. A request that fails outright (EOF, a reset) is the broken
// transfer, as a short body is.
func assertAPKTamper(t *testing.T, in *instance) {
	t.Run(apkTamperFamily, func(t *testing.T) {
		dir := "/v3.24/main/x86_64/"
		pkg := dir + "km-hello-1.0-r0.apk"
		mirror := "http://" + in.addr + "/" + apkTamperFamily
		upstream := "/" + apkTamperFamily + "/alpine" + pkg
		client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		// get answers the status and the body, or 0 for a transfer that
		// broke before its end or a request that failed.
		get := func(p string) (int, []byte) {
			t.Helper()
			resp, err := client.Get(mirror + p)
			if err != nil {
				return 0, nil
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return 0, nil
			}
			return resp.StatusCode, body
		}
		defer in.apk.TamperPackages(apkTamperFamily, false)

		// The index first, as apk asks for it: the mirror then holds the
		// table the package file is verified against (spec §4.4).
		if code, _ := get(dir + "APKINDEX.tar.gz"); code != http.StatusOK {
			t.Fatalf("the index answered %d", code)
		}
		in.apk.TamperPackages(apkTamperFamily, true)
		before := in.apk.Snapshot()
		for i := 1; i <= 2; i++ {
			if code, _ := get(pkg); code != http.StatusBadGateway && code != 0 {
				t.Errorf("fill %d of the altered file answered %d, want 502 or a broken transfer", i, code)
			}
		}
		if n := in.apk.Snapshot().Since(before)[upstream]; n != 2 {
			t.Errorf("the upstream was asked %d times for the altered file, want 2: a refused fill stores nothing", n)
		}

		in.apk.TamperPackages(apkTamperFamily, false)
		code, good := get(pkg)
		if code != http.StatusOK {
			t.Fatalf("the good file answered %d", code)
		}
		in.apk.TamperPackages(apkTamperFamily, true)
		before = in.apk.Snapshot()
		if code, again := get(pkg); code != http.StatusOK || !bytes.Equal(again, good) {
			t.Errorf("with the upstream altered again, the stored copy answered %d, same bytes %v", code, bytes.Equal(again, good))
		}
		if n := in.apk.Snapshot().Since(before)[upstream]; n != 0 {
			t.Errorf("the stored copy went to the upstream %d times", n)
		}
		in.assertMetrics(t, &Row{Assert: Assert{Metrics: []MetricAssert{{
			Name: "kissmirror_hash_mismatch_total", Labels: []string{`repo="` + apkTamperFamily + `"`}, Value: 2,
		}}}})
	})
}
```

Replace `test/e2e/e2e_test.go`:

```go
//go:build e2e

// Package e2e is the offline end-to-end suite of spec §13.1: the real binary,
// a fixture upstream that never reaches the network, and one container per
// row of test/e2e/matrix.yaml running the integration guides' own snippets,
// rendered for this instance exactly as a user reads them (spec §2).
//
// It is skipped when docker is absent, unless KISSMIRROR_E2E_REQUIRE=1 says
// that a machine without docker is a failure. KISSMIRROR_E2E_TIER=quick runs
// the pull-request subset (`make e2e-quick`), KISSMIRROR_E2E_TIER=edge the
// rows of distributions' development releases alone (`make e2e-edge`),
// which the other tiers skip: they are nightly and never blocking.
// KISSMIRROR_E2E_EDGE=1 adds the edge column of npm spec §9.2 (a client's
// nightly build), which is skipped otherwise. KISSMIRROR_E2E_UPGRADE=1 has
// the open instance's data directory made by the binary of the step before
// the auth step first (auth spec acceptance criterion 1): the anonymous rows
// then run against an upgraded instance.
package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format/apk"
	"github.com/jonhicks/kissmirror/internal/format/apt"
	"github.com/jonhicks/kissmirror/internal/format/npm"
	"github.com/jonhicks/kissmirror/internal/format/oci"
	"github.com/jonhicks/kissmirror/internal/format/pypi"
	"github.com/jonhicks/kissmirror/internal/format/raw"
	"github.com/jonhicks/kissmirror/internal/format/rpm"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

func matrixPath(t *testing.T) string { return filepath.Join(repoRoot(t), "test", "e2e", "matrix.yaml") }

// TestMatrixRunsEverySnippet is the rule of spec §13.1: a guide snippet that
// no row runs is documentation nothing tests, which §2 refuses to ship. It
// needs neither docker nor a running instance, so a machine without docker
// still catches a guide that grew a snippet.
func TestMatrixRunsEverySnippet(t *testing.T) {
	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	run := map[string]bool{}
	for _, r := range m.Rows {
		for _, s := range r.Snippets {
			env, id := r.snippetEnv(s)
			run[r.Format+"/"+env+"/"+id] = true
		}
	}
	reg, repos := referenceRegistry()
	for format, repo := range repos {
		for _, env := range reg.Envs(format) {
			g, err := reg.Render(format, env, guides.DataForHost("http://mirror.example:8080", repo, "docker"))
			if err != nil {
				t.Fatalf("%s/%s: %v", format, env, err)
			}
			if len(g.Snippets) == 0 {
				t.Errorf("%s/%s has no snippet", format, env)
			}
			for _, s := range g.Snippets {
				if !run[format+"/"+env+"/"+s.ID] {
					t.Errorf("no row runs snippet %s of guide %s/%s", s.ID, format, env)
				}
			}
		}
	}
	// And the other way round: a row that names a snippet no guide has.
	for _, r := range m.Rows {
		repo := repos[r.Format]
		if repo == nil {
			t.Errorf("row %s has format %q", r.ID, r.Format)
			continue
		}
		for _, s := range r.Snippets {
			env, id := r.snippetEnv(s)
			if _, err := reg.Snippet(env, id, guides.DataForHost("http://mirror.example:8080", repo, "docker")); err != nil {
				t.Errorf("row %s: %v", r.ID, err)
			}
		}
	}
}

// referenceRegistry is the guides of this build, with a repo shaped like the
// test instance's: plain HTTP and a pinned upstream, so that the variants of
// §11.7 are the ones the matrix runs. The oci repo has a listener of its own,
// so that the connector-port snippet of OCI spec §4.4 is one to run.
func referenceRegistry() (*guides.Registry, map[string]*config.Repo) {
	reg := newGuides()
	pinned := []*config.Upstream{{Name: "internal", Names: []string{"internal-*"}}, {Name: "public"}}
	return reg, map[string]*config.Repo{
		"pypi": {Name: "pypi", Format: "pypi", Upstreams: pinned},
		"raw":  {Name: "raw", Format: "raw", Upstreams: []*config.Upstream{{Name: "files"}}},
		"oci": {Name: "docker", Format: "oci", Listen: ":8082", Upstreams: []*config.Upstream{
			{Name: "docker.io", Preset: "docker.io", URL: "https://registry-1.docker.io/", LibraryPrefix: true},
		}},
		"npm": {Name: "npm", Format: "npm", Upstreams: []*config.Upstream{
			{Name: "internal-npm", Names: []string{npmInternalScope + "/*"}},
			{Name: "registry.npmjs.org", Preset: "registry.npmjs.org", URL: "https://registry.npmjs.org/", Services: true},
		}},
		"apt": {Name: "debian", Format: "apt", Upstreams: []*config.Upstream{
			{Name: "deb.debian.org", Preset: "deb.debian.org", URL: "https://deb.debian.org/debian/"},
		}},
		"apk": {Name: "alpine", Format: "apk", Upstreams: []*config.Upstream{
			{Name: "dl-cdn.alpinelinux.org", Preset: "dl-cdn.alpinelinux.org", URL: "https://dl-cdn.alpinelinux.org/alpine/"},
		}},
		"rpm": {Name: "rocky", Format: "rpm", Upstreams: []*config.Upstream{
			{Name: "dl.rockylinux.org", Preset: "dl.rockylinux.org", URL: "https://dl.rockylinux.org/pub/rocky/"},
		}},
	}
}

// newGuides is every format's guides, as the binary registers them.
func newGuides() *guides.Registry {
	reg := guides.New()
	for _, tpl := range pypi.Guides() {
		reg.Add("pypi", tpl)
	}
	for _, tpl := range raw.Templates() {
		reg.Add("raw", tpl)
	}
	for _, tpl := range oci.Guides() {
		reg.Add("oci", tpl)
	}
	for _, tpl := range npm.Guides() {
		reg.Add("npm", tpl)
	}
	for _, tpl := range apt.Templates() {
		reg.Add("apt", tpl)
	}
	for _, tpl := range apk.Templates() {
		reg.Add("apk", tpl)
	}
	for _, tpl := range rpm.Templates() {
		reg.Add("rpm", tpl)
	}
	return reg
}

func TestE2E(t *testing.T) {
	ok, why := dockerAvailable()
	if !ok {
		if os.Getenv("KISSMIRROR_E2E_REQUIRE") == "1" {
			t.Fatalf("KISSMIRROR_E2E_REQUIRE=1 and %s", why)
		}
		t.Skipf("skipping the client matrix: %s", why)
	}
	t.Logf("docker server %s", why)

	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	tier := os.Getenv("KISSMIRROR_E2E_TIER")
	quick, edge := tier == "quick", tier == "edge"
	// The edge column runs where it is asked for, the nightly job, and
	// never blocks anything else (npm spec §9.2). It is not the edge tier,
	// the development releases of apt spec §9.2, which has its own switch.
	edgeColumn := os.Getenv("KISSMIRROR_E2E_EDGE") == "1"
	in := start(t, m)

	// Rows that take a fixture down run last and on their own, and so do the
	// rows with a revoked token: their failures from one address are what
	// the limiter slows (auth spec §6.2), and a queue of them would turn
	// their 401 into a 429. Everything else runs at the same time, which is
	// what makes the matrix bearable. A row with `auth:` runs against the
	// closed instance.
	var last []*Row
	t.Run("rows", func(t *testing.T) {
		for _, r := range m.Rows {
			if quick && r.Tier != "quick" || edge && r.Tier != "edge" {
				continue
			}
			if r.Tier == "edge" && !edge {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is a development release: its row runs with KISSMIRROR_E2E_TIER=edge, nightly and never blocking", r.TagRef())
				})
				continue
			}
			if r.Edge && !edgeColumn {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is the edge column: KISSMIRROR_E2E_EDGE=1 runs it", r.Image)
				})
				continue
			}
			if r.Arch != "" && r.Arch != runtime.GOARCH {
				t.Run(r.ID, func(t *testing.T) {
					t.Skipf("%s is published for linux/%s only, and this host is %s", r.Image, r.Arch, runtime.GOARCH)
				})
				continue
			}
			if r.StopInternal || r.Auth == "revoked" || r.Probe != "" {
				last = append(last, r)
				continue
			}
			t.Run(r.ID, func(t *testing.T) {
				t.Parallel()
				runRow(t, in.forRow(r), r)
			})
		}
	})
	for _, r := range last {
		t.Run(r.ID, func(t *testing.T) {
			if r.Probe == "mixed" {
				in.closed.mixProbe(t)
			}
			runRow(t, in.forRow(r), r)
		})
	}

	assertPinsHeld(t, in)
	assertNPMPinsHeld(t, in)
	assertAPKTamper(t, in)
	assertRPMTamper(t, in)
	in.assertCredentialsKept(t)
}

// assertPinsHeld is acceptance criterion 5: a pinned name never reaches
// another upstream, and the outage row makes sure that holds while its own
// upstream is down.
func assertPinsHeld(t *testing.T, in *instance) {
	t.Helper()
	seen := in.public.Snapshot()
	if n := seen.Containing("internal-"); n != 0 {
		var offending []string
		for _, p := range seen.Paths() {
			if strings.Contains(p, "internal-") {
				offending = append(offending, p)
			}
		}
		t.Errorf("the public upstream was asked for a pinned name %d times: %v", n, offending)
	}
}

// runRow renders the row's snippets for this instance and executes them.
func runRow(t *testing.T, in *instance, r *Row) {
	v := in.varsFor(r)
	snips := in.snippets(t, r)
	bodies := make([]string, 0, len(snips))
	for _, id := range r.Snippets {
		bodies = append(bodies, snips[id].Body)
	}
	checkBases(t, r, bodies)
	pull(t, r.ID, r.Ref())

	switch r.Kind {
	case "run":
		in.runShell(t, r, v, snips, render(t, r.ID+".script", r.Script, v))
	case "ci":
		in.runCI(t, r, v, snips)
	case "build":
		in.runBuild(t, r, v, snips)
	}
	if r.Auth == "revoked" {
		in.assertRevokedRefused(t, r)
	}
}

// runShell is the common row: the snippets are written where the guide says
// they belong, and the row's script uses them.
func (in *instance) runShell(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet, body string) {
	script := in.prelude(t, r, v, snips) + body
	u := in.countsFor(r)
	start := u.Snapshot()
	var otherStart, clientStart fixture.Counts
	switch r.Format {
	case "oci":
		otherStart = in.otherRegistry(r).Snapshot()
	case "npm":
		clientStart = in.npmFor(r).ClientRequests()
	}
	var first, last fixture.Counts
	for i := 0; i < r.Runs; i++ {
		if i > 0 && r.StopInternal {
			in.stopInternalUpstream(t)
		}
		if i == 1 && r.MoveTag != nil {
			in.moveTag(t, r)
		}
		if i == 1 && r.APTGeneration != "" {
			in.aptPush(t, r)
		}
		if i == 1 && r.APKGeneration != "" {
			in.apkPush(t, r)
		}
		if i == 1 && r.RPMGeneration != "" {
			in.rpmPush(t, r)
		}
		before := u.Snapshot()
		out, code := dockerEnv(t, fmt.Sprintf("%s#%d", r.ID, i+1), script, in.tokenEnv(r), in.runArgs(r)...)
		assertOutput(t, r, v, out, code, i+1)
		if i == r.Runs-1 {
			assertLast(t, r, v, out)
		}
		delta := u.Snapshot().Since(before)
		if i == 0 {
			first = delta
		}
		last = delta
	}
	total := u.Snapshot().Since(start)
	switch r.Format {
	case "oci":
		in.assertRegistry(t, r, first, last, total, in.otherRegistry(r).Snapshot().Since(otherStart))
	case "npm":
		assertNPM(t, r, v, first, last, total, in.npmFor(r).ClientRequests().Since(clientStart))
	case "apt":
		assertAPT(t, r, first, last, total)
	case "apk":
		assertAPK(t, r, first, last, total)
	case "rpm":
		assertRPM(t, r, first, last, total)
	default:
		assertFixture(t, r, v, first, last, total)
	}
	in.assertMetrics(t, r)
}

// runCI parses the CI snippet, checks that it says what the instance needs,
// and then runs its own variables and commands in the image it names
// (spec §11.7).
func (in *instance) runCI(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) {
	if len(r.Snippets) != 1 {
		t.Fatalf("a ci row runs exactly one snippet, %s runs %d", r.ID, len(r.Snippets))
	}
	c := parseCI(t, r.CI, v.Token, snips[r.Snippets[0]].Body)
	// A token row's index carries the token as the password of the URL:
	// pip's index-url is the one place a guide puts it there (auth spec
	// §11). Jenkins sets it in the sh step itself, so that Groovy never
	// interpolates the credential.
	want := v.Index
	if v.Token != "" {
		want = strings.Replace(v.Index, "://", "://token:"+v.Token+"@", 1)
	}
	if got := c.indexURL(); got != want {
		t.Errorf("the snippet sets PIP_INDEX_URL=%q, the instance is at %q", redact(got, v.Token), redact(want, v.Token))
	}
	// The instance is plain HTTP, so every pypi guide must carry pip's
	// trusted-host variant (§11.7).
	// pip's trusted-host is a host name, never host:port: pip 9.0.3 refuses
	// the second spelling outright.
	if got := c.Env["PIP_TRUSTED_HOST"]; got != v.Hostname {
		t.Errorf("the snippet sets PIP_TRUSTED_HOST=%q, want %q", got, v.Hostname)
	}
	if r.CI.Image != "" && c.Image != r.CI.Image {
		t.Errorf("the snippet names image %q, the matrix pins %q", c.Image, r.CI.Image)
	}
	in.runShell(t, r, v, snips, ciScript(c)+render(t, r.ID+".script", r.Script, v))
}

// runBuild is a Dockerfile snippet: the snippet is the Dockerfile, the row
// supplies the rest of the build context, and nothing of the instance may
// survive into the image that ships. A row with runs: 2 builds twice with
// --no-cache, the second build's downloads asserted apart (apt spec §10,
// criterion 4).
func (in *instance) runBuild(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) {
	dockerfile, ok := snips[r.Build.Dockerfile]
	if !ok {
		t.Fatalf("row %s builds snippet %q, which it does not run", r.ID, r.Build.Dockerfile)
	}
	args := map[string]string{}
	for name, body := range r.Build.Args {
		args[name] = render(t, r.ID+".arg."+name, body, v)
	}
	checkBuildArgs(t, r, dockerfile.Body, args)
	checkBuildSecrets(t, r, dockerfile.Body)
	secrets := secretArgs(t, r, v, t.TempDir())
	for name, body := range r.Build.OwnArgs {
		if _, ok := args[name]; ok {
			t.Fatalf("row %s passes --build-arg %s in both args and own_args", r.ID, name)
		}
		args[name] = render(t, r.ID+".own_arg."+name, body, v)
	}
	files := map[string]string{}
	for name, body := range r.Build.Context {
		files[name] = render(t, r.ID+".context."+name, body, v)
	}
	dir := t.TempDir()
	body := insertAfterFrom(t, dockerfile.Body, render(t, r.ID+".after_from", r.Build.AfterFrom, v))
	writeContext(t, dir, body, files)

	image := "kissmirror-e2e-" + r.ID + ":test"
	t.Cleanup(func() { docker(t, r.ID, "", "image", "rm", "-f", image) })

	u := in.countsFor(r)
	start := u.Snapshot()
	var clientsBefore fixture.Counts
	if r.Format == "npm" {
		clientsBefore = in.npmFor(r).ClientRequests()
	}
	var first, last fixture.Counts
	for i := 0; i < r.Runs; i++ {
		tag := fmt.Sprintf("%s#%d", r.ID, i+1)
		before := u.Snapshot()
		out, code := dockerEnv(t, tag, "", in.tokenEnv(r), buildCommand(r, args, secrets, dir, image)...)
		if code == 0 && v.Token != "" {
			assertNotInImage(t, tag, image, v.Token)
		}
		if r.Build.RunAfter != "" && code == 0 {
			after, rc := docker(t, tag+"#run", "",
				"run", "--rm", "--entrypoint", "/bin/sh", image, "-c", render(t, r.ID+".run_after", r.Build.RunAfter, v))
			out += after
			if rc != 0 {
				code = rc
			}
		}
		assertOutput(t, r, v, out, code, i+1)
		if i == r.Runs-1 {
			assertLast(t, r, v, out)
		}
		delta := u.Snapshot().Since(before)
		if i == 0 {
			first = delta
		}
		last = delta
	}
	total := u.Snapshot().Since(start)
	switch r.Format {
	case "npm":
		assertNPM(t, r, v, first, last, total, in.npmFor(r).ClientRequests().Since(clientsBefore))
		return
	case "apt":
		assertAPT(t, r, first, last, total)
		return
	case "apk":
		assertAPK(t, r, first, last, total)
		return
	case "rpm":
		assertRPM(t, r, first, last, total)
		return
	}
	assertFixture(t, r, v, first, last, total)
}
```

Replace `test/e2e/instance_test.go`:

```go
//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// internalPassword is the credential of the Nexus-like fixture. It reaches
// the binary through the environment, the way §5.3 says a secret does, so
// that the configuration file the suite writes holds no secret either.
//
// The private registry behind the ghcr repo is reached the same way, with a
// credential of its own.
const (
	internalUser     = "kissmirror"
	internalPassword = "e2e-not-a-real-secret"
	passwordEnv      = "KM_E2E_INTERNAL_PASSWORD"
	registryUser     = "kissmirror"
	registryPassword = "e2e-registry-not-a-real-secret"
	registryEnv      = "KM_E2E_REGISTRY_PASSWORD"
)

// instance is one running KissMirror with its fixture upstreams, and
// everything a row needs to be rendered and executed against it.
type instance struct {
	public   *fixture.Upstream // the JSON index, unpinned
	internal *fixture.Upstream // the HTML-only, basic-auth, relative-link index, pinned to internal-*

	// npmPublic stands for registry.npmjs.org behind the npm repo, and
	// npmInternal for a company registry, behind a token, pinned to
	// @km-internal (npm spec §9.2).
	npmPublic, npmInternal *fixture.NPMRegistry

	// registries are the two fixture registries of the oci rows, by the name
	// a row gives them: "1" behind the docker repo, "2" behind ghcr.
	registries map[string]*fixture.Registry

	// apt is the signed archive of the apt rows, one family per row, and
	// aptRows the rows it serves, each with a repo of its own.
	apt     *fixture.APT
	aptRows []*Row

	// apk is the signed repositories of the apk rows, one family per row,
	// and apkRows the rows it serves, each with a repo of its own.
	apk     *fixture.APK
	apkRows []*Row

	// rpm is the signed repositories of the rpm rows, one family per row,
	// and rpmRows the rows it serves, each with a repo of its own.
	rpm     *fixture.RPM
	rpmRows []*Row

	cfg    *config.Config
	reg    *guides.Registry
	repo   map[string]*config.Repo // by format name, for pypi and raw
	byName map[string]*config.Repo // by repo name, for the oci and apt repos

	addr     string // 127.0.0.1:port, as the harness reaches it
	host     string // scheme://host:port, as a container reaches it
	netArgs  []string
	admin    string // the admin listener, 127.0.0.1:port
	data     string // the data directory, where blobs/ is
	repoPort string // the port of the docker repo's own listener (OCI spec §4.4)

	stopInternal sync.Once

	// closed is the second instance of auth spec §12.1, nil on itself: the
	// same configuration in a data directory of its own, in front of the
	// same fixtures, with the anonymous group's grants taken away. The rows
	// with `auth:` run against it.
	closed *instance
	// token is the closed instance's matrix service account token, which
	// reads every repo; revoked are the tokens of the rows with a revoked
	// one, by row id, each revoked before its row runs.
	token   string
	revoked map[string]string

	logMu sync.Mutex
	log   strings.Builder // the binary's standard error, one JSON line each
}

// registryRepos pairs each fixture registry with the repo it stands behind.
var registryRepos = map[string]string{"1": "docker", "2": "ghcr"}

// start brings the whole instance up for the duration of the test.
func start(t *testing.T, m *Matrix) *instance {
	t.Helper()
	in := &instance{repo: map[string]*config.Repo{}, byName: map[string]*config.Repo{}}

	// Every row owns a project family, so that two rows running at the same
	// time never see each other's downloads in the fixture's counters.
	var public, internalFamilies, images, npmPublic, npmInternal []string
	for _, r := range m.Rows {
		switch {
		case r.Format == "oci":
			images = append(images, r.Family)
		case r.Format == "npm" && r.Upstream == "internal":
			npmInternal = append(npmInternal, r.Family)
		case r.Format == "npm":
			npmPublic = append(npmPublic, r.Family)
		case r.Format != "pypi": // raw is served by the public fixture, apt below
		case r.Upstream == "internal":
			internalFamilies = append(internalFamilies, r.Family)
		default:
			public = append(public, r.Family)
		}
	}
	in.public = fixture.Start(t, fixture.Options{Mode: fixture.ModeJSON, Families: public, Raw: true})
	in.internal = fixture.Start(t, fixture.Options{
		Mode: fixture.ModeNexus, Families: internalFamilies,
		Username: internalUser, Password: internalPassword,
	})
	in.npmPublic = fixture.StartNPM(t, fixture.NPMOptions{Families: npmPublic})
	in.npmInternal = fixture.StartNPM(t, fixture.NPMOptions{Families: npmInternal, Scope: npmInternalScope, Token: npmToken})
	// Registry 1 is Docker Hub as a mirror meets it: the library/ namespace,
	// the Docker media types, anonymous Bearer tokens from a realm, blobs
	// redirected to a CDN on another host, and the pull budget in headers.
	// Registry 2 is a private registry, the company's Nexus say: OCI media
	// types and Basic credentials on every request. Both serve every family,
	// so that one image can be pulled through two repos (OCI spec §6.1).
	in.registries = map[string]*fixture.Registry{
		"1": fixture.StartRegistry(t, fixture.RegistryOptions{
			Families: images, LibraryPrefix: true, DockerMediaTypes: true,
			Bearer: true, BlobRedirect: true, RateLimit: &fixture.RateLimit{Limit: 100, Remaining: 90},
		}),
		"2": fixture.StartRegistry(t, fixture.RegistryOptions{
			Families: images, Username: registryUser, Password: registryPassword,
		}),
	}

	in.aptRows = aptRows(m)
	in.apt = fixture.StartAPT(t, fixture.APTOptions{Families: aptFamilies(in.aptRows)})
	in.apkRows = apkRows(m)
	in.apk = fixture.StartAPK(t, fixture.APKOptions{Families: apkFamilies(in.apkRows)})
	in.rpmRows = rpmRows(m)
	in.rpm = fixture.StartRPM(t, fixture.RPMOptions{Families: rpmFamilies(in.rpmRows)})
	in.reg = newGuides()
	in.launch(t, os.Getenv(upgradeEnv) == "1")

	// The closed instance shares every fixture: each row owns its family
	// whichever instance it runs against, so the counters stay the row's.
	in.closed = &instance{
		public: in.public, internal: in.internal, npmPublic: in.npmPublic, npmInternal: in.npmInternal,
		registries: in.registries, apt: in.apt, aptRows: in.aptRows, apk: in.apk, apkRows: in.apkRows, reg: in.reg,
		rpm: in.rpm, rpmRows: in.rpmRows,
		repo: map[string]*config.Repo{}, byName: map[string]*config.Repo{},
	}
	in.closed.launch(t, false)
	in.closed.close(t, m)
	return in
}

// launch writes this instance's configuration, runs the binary on it and
// waits until it answers. With upgrade, the data directory is first made by
// the binary of the step before the auth step (upgrade_test.go).
func (in *instance) launch(t *testing.T, upgrade bool) {
	t.Helper()
	dir := t.TempDir()
	in.data = filepath.Join(dir, "data")
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(cfgPath, []byte(in.configFile(in.data)), 0o644); err != nil {
		t.Fatal(err)
	}
	// The harness reads the same file the binary does, for the repos the
	// guides are rendered with. The credentials are handed over explicitly
	// rather than put in this process's environment: only the child needs
	// them.
	cfg, err := config.Load(config.Options{Path: cfgPath, Getenv: func(name string) (string, bool) {
		switch name {
		case passwordEnv:
			return internalPassword, true
		case registryEnv:
			return registryPassword, true
		case npmTokenEnv:
			return npmToken, true
		}
		return os.LookupEnv(name)
	}})
	if err != nil {
		t.Fatalf("the generated configuration is not valid: %v", err)
	}
	in.cfg = cfg
	for _, r := range cfg.Repos {
		in.byName[r.Name] = r
		if r.Format != "oci" && r.Format != "apt" {
			in.repo[r.Format] = r
		}
	}

	if upgrade {
		// The format-2 binary predates the apk and rpm formats and refuses a
		// repo of either: it is given the same file without the apk and rpm
		// repos, which this build then adds to the upgraded data directory.
		oldPath := filepath.Join(dir, "kissmirror-format2.yaml")
		old := strings.TrimSuffix(in.configFile(in.data), in.apkConfig()+in.rpmConfig())
		if err := os.WriteFile(oldPath, []byte(old), 0o644); err != nil {
			t.Fatal(err)
		}
		in.prepareWithOldBinary(t, oldPath)
	}
	in.serve(t, cfgPath)
	if upgrade {
		in.assertUpgraded(t)
	}
	// The docker repo's listener is on port 0, like the main one; the guide
	// is rendered for the port it took, as a user's own file would name it.
	in.byName["docker"].Listen = net.JoinHostPort("0.0.0.0", in.repoPort)

	// Ruling 7: on Linux the containers share the host's network stack; on
	// macOS they reach the host by name, and the listener is on 0.0.0.0 for
	// exactly that.
	if runtime.GOOS == "linux" {
		in.netArgs = []string{"--network", "host"}
		in.host = "http://" + in.addr
	} else {
		in.netArgs = []string{"--add-host=host.docker.internal:host-gateway"}
		_, port, _ := net.SplitHostPort(in.addr)
		in.host = "http://host.docker.internal:" + port
	}
	t.Logf("KissMirror on %s; containers reach it at %s", in.addr, in.host)
}

// configFile is the instance of spec §13.1: one pypi repo whose pinned,
// Nexus-like upstream comes first and whose public upstream comes second, and
// one raw repo. The file's repos: is the whole list of repos, and each built-in
// name here has its upstreams replaced, so nothing here can reach the real
// pypi.org.
//
// The oci repos of OCI spec §5.1 keep their names and presets, with the
// presets' URLs pointed at the fixture registries: the guides are then
// rendered for docker.io and ghcr.io, as users read them, and a client that
// fell back to the real registry would find none of the fixture's images.
// The docker repo has a listener of its own and the pypi repo an alias, which
// are the two Nexus shapes of §4.4. The npm repo of npm spec §9.2 follows.
//
// Each apt row adds a repo of its own (apt_test.go), with its preset pointed
// at the row's family on the apt fixture.
//
// Each apk row does the same on the apk fixture (apk_test.go), and each rpm
// row on the rpm fixture (rpm_test.go).
func (in *instance) configFile(data string) string {
	return fmt.Sprintf(`# Generated by test/e2e. Nothing here reaches the internet.
listen: "0.0.0.0:0"
# Port 0, like the public listener: the default 8081 would collide with
# whatever is already running on the machine, and with a second suite.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
shutdown_drain: 0s
log: { level: info, format: json }
oci: { default_repo: docker }
repos:
  pypi:
    format: pypi
    # The URL an existing Nexus client configuration points at.
    aliases: ["/repository/pypi-all"]
    upstreams:
      # The pinned upstream is first, so that a pinned name never reaches the
      # public one (spec §6.1). Its short ttl is what makes the outage row a
      # real stale-serve.
      - name: internal
        url: %q
        names: ["internal-*"]
        ttl: 1s
        auth:
          username: %q
          password_env: %s
      - name: public
        url: %q
        ttl: 10m
  raw:
    format: raw
    upstreams:
      - name: files
        url: %q
        ttl: 10m
  docker:
    format: oci
    # Nexus's connector port for this repo: port 0 here, like the main
    # listener.
    listen: "0.0.0.0:0"
    upstreams:
      # Tags stay fresh for the length of a row, so that a warm pull asks
      # nothing; the tag row invalidates through the admin API instead.
      - preset: docker.io
        url: %q
        ttl: 10m
  ghcr:
    format: oci
    upstreams:
      - preset: ghcr.io
        url: %q
        ttl: 10m
        auth:
          username: %q
          password_env: %s
`, data, in.internal.SimpleURL(), internalUser, passwordEnv, in.public.SimpleURL(), in.public.RawURL(),
		in.registries["1"].URL(), in.registries["2"].URL(), registryUser, registryEnv) + in.npmRepoConfig() + in.aptConfig() +
		in.apkConfig() + in.rpmConfig()
}

// serve runs the real binary and waits for its health endpoint. The port is
// read from the first log line, because `listen` names port 0.
func (in *instance) serve(t *testing.T, cfgPath string) {
	t.Helper()
	bin := binary(t)
	ctx, cancel := context.WithCancel(context.Background())
	// The suite's data directory is a temporary directory on the machine that
	// runs it, which on macOS is case-insensitive. That is a development
	// machine, which is exactly what the flag is for; the store's own tests
	// are what guard the rule.
	cmd := exec.CommandContext(ctx, bin, "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
	cmd.Env = append(os.Environ(), passwordEnv+"="+internalPassword, registryEnv+"="+registryPassword, npmTokenEnv+"="+npmToken)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s serve: %v", bin, err)
	}

	// The first `listening` line is the main listener's, with the admin
	// one's address; one more follows per repo with a listener of its own.
	type listening struct{ Msg, Addr, Admin, Repo string }
	var (
		done     = make(chan struct{})
		listened = make(chan listening, 1)
		repoLn   = make(chan listening, 1)
	)
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			in.logMu.Lock()
			in.log.WriteString(line)
			in.log.WriteByte('\n')
			in.logMu.Unlock()
			var rec listening
			if json.Unmarshal([]byte(line), &rec) != nil || rec.Msg != "listening" {
				continue
			}
			ch := listened
			if rec.Repo != "" {
				ch = repoLn
			}
			select {
			case ch <- rec:
			default:
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = cmd.Wait()
		in.logMu.Lock()
		defer in.logMu.Unlock()
		t.Logf("kissmirror serve log (%s):\n%s", in.data, in.log.String())
	})

	select {
	case rec := <-listened:
		// The wildcard address is where it listens ("[::]:54321" on a
		// dual-stack machine); the harness itself talks to it on loopback.
		_, port, err := net.SplitHostPort(rec.Addr)
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", rec.Addr, err)
		}
		in.addr = "127.0.0.1:" + port
		if _, adminPort, err := net.SplitHostPort(rec.Admin); err == nil {
			in.admin = "127.0.0.1:" + adminPort
		} else {
			t.Fatalf("the listening line names no admin listener (%q): the oci rows read `admin blobs`", rec.Admin)
		}
	case <-done:
		// stderr closed before a listening line: the binary refused to start,
		// and the log the cleanup prints says why.
		t.Fatal("kissmirror serve exited before it listened")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}
	select {
	case rec := <-repoLn:
		_, port, err := net.SplitHostPort(rec.Addr)
		if err != nil || rec.Repo != "docker" {
			t.Fatalf("the repo listener line %+v is not the docker repo's host:port", rec)
		}
		in.repoPort = port
	case <-done:
		t.Fatal("kissmirror serve exited before the docker repo's own listener was up")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged the docker repo's own listener")
	}
	in.waitHealthy(t)
}

func (in *instance) waitHealthy(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + in.addr + "/_health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// binary is the real binary the matrix runs against: what `make build`
// produced, or KISSMIRROR_BIN.
func binary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	p := filepath.Join(repoRoot(t), "bin", "kissmirror")
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s is missing: run `make build` first (or set KISSMIRROR_BIN)", p)
	}
	return p
}

// repoRoot walks up from the package directory to the module root, so that
// the suite finds bin/kissmirror and matrix.yaml wherever it is run from.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test directory")
		}
		dir = parent
	}
}

// fixtureFor is the upstream a row's family lives on.
func (in *instance) fixtureFor(r *Row) *fixture.Upstream {
	if r.Upstream == "internal" {
		return in.internal
	}
	return in.public
}

// stopInternalUpstream takes the pinned upstream down, once, for the outage
// row of spec §13.1.
func (in *instance) stopInternalUpstream(t *testing.T) {
	in.stopInternal.Do(func() {
		t.Log("stopping the internal fixture: what follows must be answered from the cache")
		in.internal.Stop()
	})
}

// dockerAvailable reports whether this machine can run the matrix. Without
// docker the suite is skipped, unless KISSMIRROR_E2E_REQUIRE says that a
// machine without docker is a failure (spec §13.1).
func dockerAvailable() (bool, string) {
	if _, err := exec.LookPath("docker"); err != nil {
		return false, "docker is not on PATH"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput()
	if err != nil {
		return false, fmt.Sprintf("docker info failed: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return true, strings.TrimSpace(string(out))
}
```

Replace `test/e2e/matrix.yaml`:

```yaml
# KissMirror offline client matrix (spec §13.1).
#
# A row is a container image pinned by digest, the guide snippets it runs —
# rendered for the test instance exactly as users read them (§2, §11.7) — the
# shell that runs them, and what must be true afterwards. The harness
# (e2e_test.go) starts the real binary, two fixture upstreams and two fixture
# registries, then runs one `docker run` (or `docker build`) per row, in
# parallel.
#
# Digests are the manifest-list digests, so a row is the same image on every
# architecture. They were taken with
#   docker buildx imagetools inspect <image>:<tag> --format '{{.Manifest.Digest}}'
# on 2026-09-23; an automated dependency bot bumps them (§13.1).
#
# `network:` says why a row needs the network at run time (a package installed
# from a distribution repository). Such a row is never `tier: quick`: the quick
# tier is what every pull request runs, and it must not depend on a
# distribution mirror.
#
# Every row owns a project family in the fixture (`family:`, the row id by
# default), so that rows running at the same time never see each other's
# downloads in the fixture's counters.
#
# Template values usable in `script`, `setup`, `build.args`, `build.context`
# and `build.run_after`:
#   .Host .HostPort .Hostname .Index .RawBase .Example .Large .LargeLen .Work
#   .Family .App .Lib .Core .AppMod .LibMod .CoreMod .AppVersion
# and, for the npm rows (npm spec §9.2):
#   .Registry .NPMApp .NPMLib .NPMCore .NPMUtil .NPMAppVersion .PackageJSON .Lockfile

rows:
  # ---------------------------------------------------------------- pip, distributions

  - id: pip-rhel8
    title: "RHEL 8 python3-pip — pip 9.0.3 on Python 3.6.8, the oldest client under standard support"
    image: registry.access.redhat.com/ubi8/ubi
    tag: "8.10"
    digest: sha256:e73df389c1e6d3fd591e31e46cb8d23c070fd7c6703b1f6f552ffca9ed2dcaa9
    tier: full
    network: "dnf install python3-pip needs the RHEL 8 repositories"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      dnf -y -q install python3-pip >/dev/null 2>&1
      python3 -m pip --version
    script: |
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-rhel9
    title: "RHEL 9 python3-pip — pip 21.3.1 on Python 3.9.21"
    image: registry.access.redhat.com/ubi9/ubi
    tag: "9.6"
    digest: sha256:dec374e05cc13ebbc0975c9f521f3db6942d27f8ccdf06b180160490eef8bdbc
    tier: full
    network: "dnf install python3-pip needs the RHEL 9 repositories"
    format: pypi
    guide: pip
    snippets: [pip.env]
    setup: |
      dnf -y -q install python3-pip >/dev/null 2>&1
      python3 -m pip --version
    script: |
      . {{.Work}}/snippets/pip.env
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-rhel8-s2i
    title: "RHEL 8 ubi8/python-38 — pip 22.2.2, offline after the pull, the oldest quick row"
    image: registry.access.redhat.com/ubi8/python-38
    tag: latest
    digest: sha256:74e5b2d063d424cb06f8e41ef1983a94b1cb890e62ec656c52e81074be21c15e
    tier: quick
    user: "0"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    runs: 2
    script: |
      python3 -m pip --version
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  - id: pip-debian-oldstable
    title: "Debian 12 (bookworm, oldstable) python3-pip — pip 23.0.1 on Python 3.11.2"
    image: debian
    tag: "12"
    digest: sha256:f37a335e82bca302e955fa39f9dfe28f1be618f016f8a2b56318e5a5111afc26
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Debian repositories"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-debian-stable
    title: "Debian 13 (trixie, stable) python3-pip — pip 25.1.1 on Python 3.13.5"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Debian repositories"
    format: pypi
    guide: pip
    snippets: [pip.env]
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      . {{.Work}}/snippets/pip.env
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-ubuntu-2404
    title: "Ubuntu 24.04 LTS python3-pip — pip 24.0 on Python 3.12.3"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Ubuntu repositories"
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-ubuntu-2604
    title: "Ubuntu 26.04 LTS python3-pip — pip 25.1.1 on Python 3.14.4"
    image: ubuntu
    tag: "26.04"
    digest: sha256:da6fc2be547864451aa253836dd926da33623312df4a9a243e35dc877c378a78
    tier: full
    network: "apt-get install python3-pip python3-venv needs the Ubuntu repositories"
    format: pypi
    guide: pip
    snippets: [pip.env]
    setup: |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y python3-pip python3-venv >/dev/null 2>&1
      python3 -m venv {{.Work}}/venv
    script: |
      . {{.Work}}/snippets/pip.env
      {{.Work}}/venv/bin/python -m pip --version
      {{.Work}}/venv/bin/python -m pip install --no-cache-dir -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  # ---------------------------------------------------------------- pip, latest

  - id: pip-latest
    title: "latest pip — pip 26.2.1 on the official python:3.14-slim image; cold then warm, PEP 658"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: quick
    format: pypi
    guide: pip
    snippets: [pip.conf, pip.env]
    place:
      pip.conf: /etc/pip.conf
    runs: 2
    script: |
      python3 -m pip --version
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      # The environment-variable form of the same guide must reach the same
      # index, with no pip.conf left anywhere.
      rm -f /etc/pip.conf
      . {{.Work}}/snippets/pip.env
      python3 -m pip download --no-cache-dir -d {{.Work}}/dl -r requirements.txt
      ls {{.Work}}/dl | grep -q '{{.AppMod}}-' && echo KM-PIPENV-OK
      python3 - <<'PYEOF'
      import urllib.request
      r = urllib.request.urlopen("{{.Index}}{{.App}}/")
      print("KM-CACHE=" + (r.headers.get("X-KissMirror-Cache") or "none"))
      PYEOF
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-PIPENV-OK", "KM-CACHE=hit", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        metadata_min: 1
        pages_min: 1

  - id: pip-require-hashes
    title: "pip install --require-hashes on the latest pip — every file pinned to a sha256"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    format: pypi
    guide: pip
    snippets: [pip.env]
    script: |
      . {{.Work}}/snippets/pip.env
      cat {{.Work}}/requirements-hashes.txt
      python3 -m pip install --no-cache-dir --require-hashes -r {{.Work}}/requirements-hashes.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      # A wrong hash must fail: the mirror serves the bytes the page promised.
      sed 's/--hash=sha256:.*/--hash=sha256:0000000000000000000000000000000000000000000000000000000000000000/' {{.Work}}/requirements-hashes.txt > {{.Work}}/bad.txt
      if python3 -m pip install --no-cache-dir --force-reinstall --require-hashes -r {{.Work}}/bad.txt; then
        echo KM-BAD-HASH-ACCEPTED
        exit 1
      fi
      echo KM-BAD-HASH-REFUSED
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-BAD-HASH-REFUSED", "KM-OK"]
      stdout_absent: ["KM-BAD-HASH-ACCEPTED"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  # ---------------------------------------------------------------- uv and poetry

  - id: uv
    title: "uv 0.9.30 on the astral-sh uv image (Python 3.13) — uv.toml then the environment variables"
    image: ghcr.io/astral-sh/uv
    tag: python3.13-bookworm-slim
    digest: sha256:531f855bda2c73cd6ef67d56b733b357cea384185b3022bd09f05e002cd144ca
    tier: full
    format: pypi
    guide: uv
    snippets: [uv.toml, uv.env]
    place:
      uv.toml: /tmp/km/uv.toml
    env:
      - UV_NO_PROGRESS=1
    runs: 2
    script: |
      uv --version
      uv venv --python "$(command -v python3)" {{.Work}}/venv
      uv pip install --python {{.Work}}/venv/bin/python --reinstall -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      # Now without the file, with the environment variables the same guide
      # publishes: they must reach the same index on their own.
      rm -f {{.Work}}/uv.toml
      . {{.Work}}/snippets/uv.env
      uv pip install --python {{.Work}}/venv/bin/python --reinstall -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}; print('KM-UVENV-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-UVENV-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  - id: poetry
    title: "Poetry on python:3.13-slim — poetry source add --priority=primary"
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    network: "poetry itself is installed from the real PyPI before the guide is applied"
    format: pypi
    guide: poetry
    snippets: [poetry.config]
    env:
      - POETRY_NO_INTERACTION=1
      - PYTHON_KEYRING_BACKEND=keyring.backends.null.Keyring
      - POETRY_VIRTUALENVS_IN_PROJECT=true
    setup: |
      python3 -m pip install --quiet --no-cache-dir poetry
      poetry --version
    runs: 2
    script: |
      rm -rf {{.Work}}/proj
      mkdir -p {{.Work}}/proj
      cd {{.Work}}/proj
      poetry init -n --name km-e2e --python ">=3.9"
      sh -e {{.Work}}/snippets/poetry.config
      poetry source show
      poetry add {{.App}}
      poetry run python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  # ---------------------------------------------------------------- Dockerfile and CI

  - id: docker-python
    title: "the Dockerfile guide on the official python image — docker build, multi-stage, ARG never ENV"
    kind: build
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: docker
    snippets: [dockerfile.python]
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    build:
      dockerfile: dockerfile.python
      args:
        PIP_INDEX_URL: "{{.Index}}"
        # The host name alone: pip refuses a trusted-host that carries a port.
        PIP_TRUSTED_HOST: "{{.Hostname}}"
      context:
        requirements.txt: "{{.App}}\n"
      run_after: |
        python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
        if env | grep -qi PIP_INDEX_URL; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED"]
      fixture:
        wheels_first_min: 3

  - id: gitlab-ci
    title: "the GitLab CI guide — the snippet's YAML parsed, then its variables and script run in its own image"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: gitlab-ci
    snippets: [gitlab-ci]
    ci:
      flavour: gitlab
      image: python:3.13-slim
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: github-actions
    title: "the GitHub Actions guide — the workflow parsed, then its env and run steps executed"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: github-actions
    snippets: [github-actions]
    ci:
      flavour: github
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: jenkins
    title: "the Jenkins guide — the pipeline's braces checked, then its environment block and sh steps run"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    format: pypi
    guide: jenkins
    snippets: [jenkins]
    ci:
      flavour: jenkins
      image: python:3.13-slim
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  # ---------------------------------------------------------------- the pinned, Nexus-like upstream

  - id: pip-nexus
    title: "the HTML-only, basic-auth, relative-link upstream — a pinned name resolved through it"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    family: internal-nexus
    upstream: internal
    script: |
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-pinned-outage
    title: "the pinning test — a warm install of a pinned name while its own upstream is down (criterion 5)"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    format: pypi
    guide: pip
    snippets: [pip.conf]
    place:
      pip.conf: /etc/pip.conf
    family: internal-pin
    upstream: internal
    stop_internal: true
    runs: 2
    script: |
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  # ---------------------------------------------------------------- raw

  - id: raw-curl
    title: "curl 8.22 on curlimages/curl — the download, the check block, Range and HEAD"
    image: curlimages/curl
    tag: latest
    digest: sha256:58adaa4e8dca9c988bae2aba4ab3434a0bb2da16bbe3f92dec39ec7785166777
    tier: quick
    format: raw
    guide: curl
    snippets: [curl]
    check: true
    script: |
      sh -e {{.Work}}/snippets/curl
      test -s example-1.0.tar.gz
      test -s example-resumed.tar.gz
      cmp example-1.0.tar.gz example-resumed.tar.gz && echo KM-SAME-BYTES
      # The guide's own "how to check" block must print the cache header.
      sh {{.Work}}/snippets/check.sh > {{.Work}}/hdr.txt
      cat {{.Work}}/hdr.txt
      grep -qi 'x-kissmirror-cache' {{.Work}}/hdr.txt && echo KM-CACHE-HEADER-OK
      # Range and HEAD on a file that is not cached yet are proxied (§8.5).
      curl -fsS -r 0-1023 -o {{.Work}}/part.bin {{.RawBase}}/{{.Large}}
      test $(wc -c < {{.Work}}/part.bin) -eq 1024 && echo KM-RANGE-OK
      curl -fsSI {{.RawBase}}/{{.Large}} | tr -d '\r' | grep -qi '^content-length: {{.LargeLen}}$' && echo KM-HEAD-OK
      # The first plain GET is what fills the cache; the second is a hit.
      curl -fsS -o {{.Work}}/full.bin {{.RawBase}}/{{.Large}}
      test $(wc -c < {{.Work}}/full.bin) -eq {{.LargeLen}} && echo KM-FULL-OK
      # The fill is committed after the last byte reaches the client, so the
      # next GET is asked for until it is a hit rather than once at a moment
      # that is nobody's business.
      i=0
      while [ $i -lt 50 ]; do
        curl -fsS -D {{.Work}}/h2.txt -o {{.Work}}/full2.bin {{.RawBase}}/{{.Large}}
        if tr -d '\r' < {{.Work}}/h2.txt | grep -qi '^x-kissmirror-cache: hit$'; then break; fi
        i=$((i+1)); sleep 0.1
      done
      cmp {{.Work}}/full.bin {{.Work}}/full2.bin && echo KM-LARGE-SAME
      tr -d '\r' < {{.Work}}/h2.txt | grep -qi '^x-kissmirror-cache: hit$' && echo KM-HIT-OK
      echo KM-OK
    assert:
      stdout_contains:
        - KM-SAME-BYTES
        - KM-CACHE-HEADER-OK
        - KM-RANGE-OK
        - KM-HEAD-OK
        - KM-FULL-OK
        - KM-LARGE-SAME
        - KM-HIT-OK
        - KM-OK

  - id: raw-wget
    title: "BusyBox wget on alpine:3 — the wget guide, offline after the pull"
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    format: raw
    guide: wget
    snippets: [wget]
    check: true
    script: |
      wget --help 2>&1 | head -1
      sh -e {{.Work}}/snippets/wget
      test -s example-1.0.tar.gz
      tar tzf example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
      sh {{.Work}}/snippets/check.sh > {{.Work}}/hdr.txt 2>&1
      cat {{.Work}}/hdr.txt
      grep -qi 'x-kissmirror-cache' {{.Work}}/hdr.txt && echo KM-CACHE-HEADER-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-CACHE-HEADER-OK", "KM-OK"]

  - id: raw-dockerfile
    title: "the raw Dockerfile download step — docker build on alpine:3, the mirror an ARG and not an ENV"
    kind: build
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    format: raw
    guide: dockerfile
    snippets: [dockerfile.download]
    bases:
      - ref: alpine:3 # 2026-09-23
        digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    build:
      dockerfile: dockerfile.download
      args:
        MIRROR: "{{.RawBase}}"
      run_after: |
        test -s /opt/example-1.0.tar.gz && echo KM-ARTIFACT-OK
        tar tzf /opt/example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
        if env | grep -qi MIRROR; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-ARTIFACT-OK", "KM-TARBALL-OK", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED"]

  # ---------------------------------------------------------------- oci (OCI spec §10)
  #
  # The oci rows pull the fixture registries' generated images through the
  # docker repo (registry 1: Docker Hub's shapes, Bearer tokens, a blob CDN,
  # library/) and the ghcr repo (registry 2: a private registry behind Basic
  # credentials). `family:` names the images: <family>/app, <family>/base,
  # <family> and docker/<family>. The docker repo is the default oci repo,
  # reached by the bare /v2/<name>: /v2/docker/<name> is Docker Hub's own
  # docker/ namespace, so no row names the docker repo in a path. Template
  # values of the oci rows, besides .Host, .HostPort and .Work:
  #   .Image .BaseImage .SingleImage .NamespaceImage .NamespaceDigest
  #   .IndexDigest .MovedDigest .Platform .OtherPlatform
  # The clients' digests were taken on 2026-09-24, the same way as above.
  # Every image is published for linux/amd64 and linux/arm64, so no row
  # needs `arch:`.
  # A daemon started by a row writes its log under /tmp and prints it when it
  # does not come up; the loops wait for it, they never time anything.

  - id: dockerd-mirror
    title: "Docker Engine 27.5.1 in Docker-in-Docker: registry-mirrors for Docker Hub, cold then warm, library/ added by the mirror"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    tier: quick
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: &dockerd |
      # dind mounts an empty tmpfs over /tmp unless /tmp is a mount point
      # already, which would hide this row's files: mount one first, with
      # the files in it.
      cp -a /tmp /tmp.row
      mount -t tmpfs tmpfs /tmp
      cp -a /tmp.row/. /tmp/
      dind dockerd --host=unix:///var/run/docker.sock >/tmp/dockerd.log 2>&1 &
      i=0
      until docker info >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/dockerd.log; exit 1; fi
        sleep 0.1
      done
      docker version --format 'dockerd {{"{{"}}.Server.Version{{"}}"}}'
    runs: 2
    script: |
      docker pull {{.Image}}
      docker image inspect {{.Image}} >/dev/null && echo KM-INSPECT-OK
      # Pull the image twice (the guide's own check): the second pull takes
      # every layer from the mirror again.
      docker rmi {{.Image}}
      docker pull {{.Image}}
      # dockerd sends library/<name> for a one-segment name itself; a
      # reference that names the mirror sends the bare name, which reaches
      # the default repo and which the mirror normalises to the same object
      # (OCI spec §4.1 rule 2, §4.2).
      docker pull {{.SingleImage}}
      docker pull {{.HostPort}}/{{.SingleImage}}
      docker image inspect {{.HostPort}}/{{.SingleImage}} >/dev/null && echo KM-LIBRARY-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INSPECT-OK", "KM-LIBRARY-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]
        token_requests: 1
        cdn_saw_auth: false
        references: 1

  - id: dockerd-docker-namespace
    title: "Docker Engine 27.5.1: registry-mirrors and an image of Docker Hub's own docker/ namespace, the default repo's name"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      # dockerd sends /v2/docker/<family>/…: the default repo, image
      # docker/<family>, and never the one-segment <family>.
      docker pull {{.NamespaceImage}}
      echo KM-OK
    assert:
      stdout_contains: ["Digest: {{.NamespaceDigest}}", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: dockerd-rewritten
    title: "Docker Engine 27.5.1: a reference rewritten through the ghcr repo, plain HTTP by insecure-registries"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.pull]
    snippet_repos:
      docker.pull: ghcr
    registry: "2"
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    runs: 2
    script: |
      export IMAGE={{.Image}}:latest
      sh -e {{.Work}}/snippets/docker.pull
      docker image inspect {{.HostPort}}/ghcr/{{.Image}}:latest >/dev/null && echo KM-INSPECT-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INSPECT-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]
        references: 1

  - id: dockerd-port
    title: "Docker Engine 27.5.1: registry-mirrors on the docker repo's own port, the Nexus connector-port form"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json.port]
    place:
      daemon.json.port: /etc/docker/daemon.json
    setup: *dockerd
    runs: 2
    script: |
      cat /etc/docker/daemon.json
      docker pull {{.Image}}
      docker image inspect {{.Image}} >/dev/null && echo KM-INSPECT-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INSPECT-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: containerd
    title: "containerd 1.7.25 and ctr from the docker:27-dind image: hosts.toml for Docker Hub and for ghcr.io"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: containerd
    snippets: [hosts.toml.hub, hosts.toml.registry]
    snippet_repos:
      hosts.toml.registry: ghcr
    place:
      hosts.toml.hub: /etc/containerd/certs.d/docker.io/hosts.toml
      hosts.toml.registry: /etc/containerd/certs.d/ghcr.io/hosts.toml
    setup: |
      containerd >/tmp/containerd.log 2>&1 &
      i=0
      until ctr version >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/containerd.log; exit 1; fi
        sleep 0.1
      done
      ctr version | grep -m1 Version
    runs: 2
    script: |
      ctr image pull --hosts-dir /etc/containerd/certs.d docker.io/{{.Image}}:latest
      ctr image ls -q | grep -qx docker.io/{{.Image}}:latest && echo KM-HUB-OK
      # The same image through the ghcr repo, with containerd's own copy
      # gone: its layers are in the mirror's store already, so registry 2
      # serves the manifests and no blob, and each layer gains a reference.
      ctr image rm --sync docker.io/{{.Image}}:latest
      ctr image pull --hosts-dir /etc/containerd/certs.d ghcr.io/{{.Image}}:latest
      ctr image ls -q | grep -qx ghcr.io/{{.Image}}:latest && echo KM-GHCR-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-HUB-OK", "KM-GHCR-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]
        references: 2
        other_registry_blobs: 0

  - id: podman
    title: "podman 5.8.7 on quay.io/podman/stable: registries.conf with a mirror for docker.io, pulled twice"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    format: oci
    guide: podman
    snippets: [registries.conf]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    runs: 2
    script: |
      podman --version
      podman pull docker.io/{{.Image}}:latest
      podman rmi docker.io/{{.Image}}:latest
      podman pull docker.io/{{.Image}}:latest
      podman image exists docker.io/{{.Image}}:latest && echo KM-IMAGE-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMAGE-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: skopeo
    title: "skopeo 1.22.3 on quay.io/skopeo/stable: copy --all of a whole index through the ghcr repo, then inspect --raw"
    image: quay.io/skopeo/stable
    tag: v1.22.3
    digest: sha256:6cc6b5002dc40f2adf2b3b32e775c9d50c3cf63e15100f15581be6971ab0c9e5
    format: oci
    guide: podman
    snippets: [registries.conf]
    repo: ghcr
    registry: "2"
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-ghcr.conf
    runs: 2
    script: |
      skopeo --version
      rm -rf {{.Work}}/out
      skopeo copy --all docker://ghcr.io/{{.Image}}:latest dir:{{.Work}}/out
      ls {{.Work}}/out
      skopeo inspect --raw docker://ghcr.io/{{.Image}}:latest > {{.Work}}/index.json
      cat {{.Work}}/index.json; echo
      grep -q '"architecture":"amd64"' {{.Work}}/index.json && grep -q '"architecture":"arm64"' {{.Work}}/index.json && echo KM-INDEX-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-INDEX-OK", "KM-OK"]
      registry:
        requests_first_min: 10
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [linux/amd64, linux/arm64]
        index_requests: 1
        references: 1

  - id: buildkit
    title: "BuildKit v0.33.0 on moby/buildkit: buildkitd.toml mirrors for docker.io, a FROM of a Docker Hub image"
    image: moby/buildkit
    tag: v0.33.0
    digest: sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3
    privileged: true
    format: oci
    guide: buildkit
    snippets: [buildkitd.toml]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
    setup: &buildkitd |
      buildkitd --config /etc/buildkit/buildkitd.toml >/tmp/buildkitd.log 2>&1 &
      i=0
      until buildctl debug workers >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/buildkitd.log; exit 1; fi
        sleep 0.1
      done
      buildctl --version
    runs: 2
    script: |
      mkdir -p {{.Work}}/ctx
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > {{.Work}}/ctx/Dockerfile
      echo hello > {{.Work}}/ctx/hello.txt
      buildctl build --frontend dockerfile.v0 --local context={{.Work}}/ctx --local dockerfile={{.Work}}/ctx \
        --output type=local,dest={{.Work}}/rootfs
      test -s {{.Work}}/rootfs/km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      test -s {{.Work}}/rootfs/hello.txt && echo KM-BUILD-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-BUILD-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: buildx
    title: "docker buildx in Docker-in-Docker: a builder created with the guide's buildkitd.toml, a two-platform build"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    network: "buildx create pulls moby/buildkit:buildx-stable-1 from Docker Hub for the builder"
    format: oci
    guide: buildkit
    snippets: [buildkitd.toml, buildx.create]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
    setup: *dockerd
    script: |
      docker buildx version
      sh -e {{.Work}}/snippets/buildx.create
      mkdir -p {{.Work}}/ctx
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > {{.Work}}/ctx/Dockerfile
      echo hello > {{.Work}}/ctx/hello.txt
      # A multi-platform build pulls every platform of its base image
      # through the mirror (OCI spec §8).
      docker buildx build --platform linux/amd64,linux/arm64 --output type=local,dest={{.Work}}/out {{.Work}}/ctx
      test -s {{.Work}}/out/linux_amd64/km/{{.Family}}/base-amd64.txt && echo KM-AMD64-OK
      test -s {{.Work}}/out/linux_arm64/km/{{.Family}}/base-arm64.txt && echo KM-ARM64-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-AMD64-OK", "KM-ARM64-OK", "KM-OK"]
      registry:
        requests_first_min: 6
        blob_requests_per_layer: 1
        platforms: [linux/amd64, linux/arm64]

  - id: kaniko
    title: "kaniko 1.28.5, the osscontainertools fork's debug executor: --registry-map and --insecure-pull, a FROM of Docker Hub"
    image: ghcr.io/osscontainertools/kaniko
    tag: v1.28.5-debug
    digest: sha256:d6d74217dc077acfd3094992e917c357080a2d3fdd1042a49e34e29a7e57c572
    entrypoint: /busybox/sh
    format: oci
    guide: kaniko
    snippets: [kaniko.args]
    runs: 2
    script: |
      mkdir -p /workspace
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > /workspace/Dockerfile
      echo hello > /workspace/hello.txt
      cd /workspace
      sh -e {{.Work}}/snippets/kaniko.args
      # kaniko builds in its own root: the base image's layers and the COPY
      # are there once it is done.
      test -s /km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      test -s /hello.txt && echo KM-BUILD-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-BUILD-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: dockerfile
    title: "the Dockerfile guide's FROM with a rewritten reference, built by BuildKit v0.33.0 (buildctl), plain HTTP by buildkitd.toml"
    image: moby/buildkit
    tag: v0.33.0
    digest: sha256:6c2fa84a6b61ccd72899dde4239f8d5717f05f9a8ca6f3cad185fb1a95a94de3
    privileged: true
    format: oci
    guide: dockerfile
    snippets: [buildkit/buildkitd.toml, dockerfile.from]
    place:
      buildkit/buildkitd.toml: /etc/buildkit/buildkitd.toml
    setup: *buildkitd
    runs: 2
    script: |
      mkdir -p {{.Work}}/ctx
      cp {{.Work}}/snippets/dockerfile.from {{.Work}}/ctx/Dockerfile
      # The build argument is the one the snippet tells the reader to pass,
      # and it names this instance.
      REGISTRY=$(sed -n 's/.*--build-arg REGISTRY=\([^ ]*\).*/\1/p' {{.Work}}/snippets/dockerfile.from)
      echo "REGISTRY=$REGISTRY"
      case "$REGISTRY" in {{.HostPort}}|{{.HostPort}}/*) ;; *) echo "KM-REGISTRY-NOT-THIS-INSTANCE"; exit 1;; esac
      buildctl build --frontend dockerfile.v0 --local context={{.Work}}/ctx --local dockerfile={{.Work}}/ctx \
        --opt build-arg:REGISTRY="$REGISTRY" --opt build-arg:IMAGE={{.BaseImage}}:latest \
        --output type=local,dest={{.Work}}/rootfs
      test -s {{.Work}}/rootfs/km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        requests_last: 0
        blob_requests_per_layer: 1
        platforms: [native]

  - id: multiarch-pull
    title: "Docker Engine 27.5.1: docker pull --platform of both platforms of one tag, one index, two manifests, layer 1 once"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      docker pull --platform {{.OtherPlatform}} {{.Image}}
      docker image inspect {{.Image}} | grep -q '"Architecture": "{{slice .OtherPlatform 6}}"' && echo KM-OTHER-OK
      docker pull --platform {{.Platform}} {{.Image}}
      docker image inspect {{.Image}} | grep -q '"Architecture": "{{slice .Platform 6}}"' && echo KM-NATIVE-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-OTHER-OK", "KM-NATIVE-OK", "KM-OK"]
      registry:
        blob_requests_per_layer: 1
        platforms: [linux/amd64, linux/arm64]
        index_requests: 1
        references: 1

  - id: dedup-two-registries
    title: "Docker Engine 27.5.1: one image through the docker repo and the ghcr repo, one blob per layer, two references"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.pull]
    snippet_repos:
      docker.pull: ghcr
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      docker pull {{.Image}}
      # dockerd's own copy goes, so that the second pull asks the mirror for
      # every layer again, through the other repo.
      docker rmi {{.Image}}
      export IMAGE={{.Image}}:latest
      sh -e {{.Work}}/snippets/docker.pull
      echo KM-OK
    assert:
      stdout_contains: ["KM-OK"]
      registry:
        blob_requests_per_layer: 1
        platforms: [native]
        references: 2
        other_registry_blobs: 0

  - id: tag-moves
    title: "Docker Engine 27.5.1: a tag moved on the registry is served at its new digest after one HEAD"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    format: oci
    guide: dockerd
    snippets: [daemon.json]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    runs: 2
    move_tag: { image: app, tag: latest, to: "2.0" }
    script: |
      docker pull {{.Image}}:latest
      echo KM-OK
    assert:
      stdout_contains: ["KM-OK"]
      last_stdout_contains: ["Digest: {{.MovedDigest}}"]
      registry:
        blob_requests_per_layer: 1
        platforms: [native]
        head_revalidations: 1

  - id: bearer-and-redirect
    title: "skopeo 1.22.3 through the docker repo: Bearer tokens once per scope, blobs from a CDN that never sees a credential"
    image: quay.io/skopeo/stable
    tag: v1.22.3
    digest: sha256:6cc6b5002dc40f2adf2b3b32e775c9d50c3cf63e15100f15581be6971ab0c9e5
    format: oci
    guide: podman
    snippets: [registries.conf]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    script: |
      skopeo copy docker://docker.io/{{.Image}}:latest dir:{{.Work}}/out
      skopeo copy docker://docker.io/{{.BaseImage}}:latest dir:{{.Work}}/base
      echo KM-OK
    assert:
      stdout_contains: ["KM-OK"]
      registry:
        blob_requests_per_layer: 1
        platforms: [native]
        token_requests: 1
        cdn_saw_auth: false
      metrics:
        - name: kissmirror_upstream_ratelimit_limit
          labels: ['repo="docker"', 'upstream="docker.io"']
          value: 100
        - name: kissmirror_upstream_ratelimit_remaining
          labels: ['repo="docker"', 'upstream="docker.io"']
          value: 90

  - id: nexus-pypi-alias
    title: "pip through the Nexus-shaped URL /repository/pypi-all/simple/: an existing client configuration, unchanged"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: quick
    format: pypi
    guide: pip
    runs: 2
    setup: |
      # What a machine configured for Nexus already has (OCI spec §4.4).
      cat > /etc/pip.conf <<'KM_PIP'
      [global]
      index-url = {{.Host}}/repository/pypi-all/simple/
      trusted-host = {{.Hostname}}
      KM_PIP
    script: |
      python3 -m pip install --no-cache-dir --force-reinstall -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        wheels_last: 0
        pages_min: 1

  # ---------------------------------------------------------------- npm (npm spec §9.2)
  #
  # Every npm row installs its family's app, whose tree is a library, a core
  # package and a scoped util. The rows with `lockfile: true` install from a
  # package-lock.json whose resolved URLs name https://registry.npmjs.org/,
  # as a developer outside the network commits it: npm replaces that host by
  # its configured registry, and the harness asserts that no request reached
  # the fixture registry but through the mirror. Every row runs twice, in a
  # fresh container: the second run is served from the mirror's store
  # alone.
  #
  # Node 20 reached its end of life on 2026-04-30 and is not a row (step-1
  # spec §11.7); RHEL 9's oldest supported stream is nodejs:22.

  - id: npm-node24
    title: "npm 11.19 on node:24-slim: the npmjs lockfile through the mirror, npm view, dist-tag ls, audit; the three npm snippets"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: quick
    format: npm
    guide: npm
    snippets: [npmrc, npm.env, npm.check]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    script: |
      npm --version
      sh -e {{.Work}}/snippets/npm.check
      grep -q '"resolved": "https://registry.npmjs.org/' package-lock.json
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-VIEW=$(npm view {{.NPMApp}} version --cache {{.Work}}/npm-cache --prefer-online)"
      npm dist-tag ls {{.NPMApp}} --cache {{.Work}}/npm-cache
      npm audit --cache {{.Work}}/npm-cache && echo KM-AUDIT-OK
      # The environment-variable form reaches the same registry, with no
      # .npmrc left anywhere.
      rm -rf /root/.npmrc node_modules {{.Work}}/npm-cache
      . {{.Work}}/snippets/npm.env
      echo "KM-REGISTRY=$(npm config get registry)"
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-ENV-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains:
        - PONG
        - "KM-REQUIRE-OK {{.NPMAppVersion}}"
        - "KM-VIEW={{.NPMAppVersion}}"
        - "latest: {{.NPMAppVersion}}"
        - KM-AUDIT-OK
        - "KM-REGISTRY={{.Registry}}"
        - "KM-ENV-OK {{.NPMAppVersion}}"
        - KM-OK
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4
        documents_last: 0

  - id: npm-node22
    title: "npm 10.9 on node:22-slim: the npmjs lockfile through the mirror, cold then warm"
    image: node
    tag: 22-slim
    digest: sha256:43ac6c60b8f89723f746e8a92ce91abd5017e627ce1ddfe4238355d3a30b772c
    tier: full
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    script: &npm-ci-script |
      npm --version
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert: &npm-ci-assert
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: npm-debian-stable
    title: "Debian 13 (trixie, stable) npm: npm 9.2.0 on Node.js 20.19"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    tier: full
    network: "apt-get install npm needs the Debian repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: &npm-apt |
      export DEBIAN_FRONTEND=noninteractive
      apt-get -qq update >/dev/null 2>&1
      apt-get -qq install -y npm >/dev/null 2>&1
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-ubuntu-2404
    title: "Ubuntu 24.04 LTS npm: npm 9.2.0 on Node.js 18.19"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    tier: full
    network: "apt-get install npm needs the Ubuntu repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: *npm-apt
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-ubuntu-2604
    title: "Ubuntu 26.04 LTS npm: npm 9.2.0 on Node.js 22.22"
    image: ubuntu
    tag: "26.04"
    digest: sha256:da6fc2be547864451aa253836dd926da33623312df4a9a243e35dc877c378a78
    tier: full
    network: "apt-get install npm needs the Ubuntu repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: *npm-apt
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-rhel9
    title: "RHEL 9 nodejs:22 module: npm 10.9.8, the oldest stream under standard support"
    image: registry.access.redhat.com/ubi9/ubi
    tag: "9.6"
    digest: sha256:dec374e05cc13ebbc0975c9f521f3db6942d27f8ccdf06b180160490eef8bdbc
    tier: full
    network: "dnf module install nodejs:22 needs the RHEL 9 repositories"
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    lockfile: true
    runs: 2
    setup: |
      dnf -y -q module enable nodejs:22 >/dev/null 2>&1
      dnf -y -q install nodejs npm >/dev/null 2>&1
    script: *npm-ci-script
    assert: *npm-ci-assert

  - id: npm-pinned
    title: "the pinned scope, @km-internal from the private registry, behind its token, from an npmjs lockfile"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    format: npm
    guide: npm
    snippets: [npmrc]
    place:
      npmrc: /root/.npmrc
    family: pinned
    upstream: internal
    lockfile: true
    runs: 2
    script: |
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-VIEW=$(npm view {{.NPMUtil}} version --cache {{.Work}}/npm-cache)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-VIEW=1.0.0", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: npm-nexus-alias
    title: "npm through the Nexus-shaped URL /repository/npm-group/: an existing client configuration, unchanged, and tarball URLs that keep it"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: quick
    format: npm
    guide: npm
    lockfile: true
    runs: 2
    setup: |
      # What a machine configured for Nexus already has (OCI spec §4.4).
      echo "registry={{.Host}}/repository/npm-group/" > /root/.npmrc
    script: |
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-TARBALL=$(npm view {{.NPMApp}} dist.tarball --cache {{.Work}}/npm-cache)"
      echo KM-OK
    assert:
      stdout_contains:
        - "KM-REQUIRE-OK {{.NPMAppVersion}}"
        - "KM-TARBALL={{.Host}}/repository/npm-group/{{.NPMApp}}/-/{{.NPMApp}}-{{.NPMAppVersion}}.tgz"
        - KM-OK
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0

  - id: yarn-classic
    title: "Yarn 1.22.22 through corepack on node:24-slim: a yarn.lock made behind the mirror, then a frozen install from it"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: &corepack-env ["COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "COREPACK_ENABLE_AUTO_PIN=0"]
    format: npm
    guide: yarn
    snippets: [yarn.config]
    runs: 2
    setup: |
      corepack enable
      corepack prepare yarn@1.22.22 --activate >/dev/null
    script: |
      yarn --version
      sh -e {{.Work}}/snippets/yarn.config
      yarn install --non-interactive --no-progress --cache-folder {{.Work}}/yarn-cache
      grep -q '{{.Registry}}' yarn.lock && echo KM-LOCK-NAMES-THE-MIRROR
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf node_modules {{.Work}}/yarn-cache
      yarn install --frozen-lockfile --non-interactive --no-progress --cache-folder {{.Work}}/yarn-cache
      node -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-LOCK-NAMES-THE-MIRROR", "KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: yarn-berry
    title: "Yarn 4.18.1 through corepack on node:24-slim: .yarnrc.yml with the plain-HTTP whitelist, then an immutable install"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: ["COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "COREPACK_ENABLE_AUTO_PIN=0", "YARN_ENABLE_GLOBAL_CACHE=false", "YARN_ENABLE_TELEMETRY=0"]
    format: npm
    guide: yarn-berry
    snippets: [yarnrc.yml]
    place:
      yarnrc.yml: /tmp/km/.yarnrc.yml
    runs: 2
    setup: |
      corepack enable
      corepack prepare yarn@4.18.1 --activate >/dev/null
    script: |
      yarn --version
      yarn install
      yarn node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf .yarn/cache .pnp.cjs .pnp.loader.mjs
      yarn install --immutable
      yarn node -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: pnpm
    title: "pnpm 12.6.0 through corepack on node:24-slim: a lockfile made behind the mirror, then a frozen install into an empty store"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads pnpm itself from registry.npmjs.org"
    env: *corepack-env
    format: npm
    guide: pnpm
    snippets: [pnpm.npmrc]
    place:
      pnpm.npmrc: /tmp/km/.npmrc
    runs: 2
    setup: |
      corepack enable
      corepack prepare pnpm@12.6.0 --activate >/dev/null
    script: |
      pnpm --version
      pnpm install --reporter=append-only --store-dir {{.Work}}/store-1
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf node_modules
      pnpm install --frozen-lockfile --reporter=append-only --store-dir {{.Work}}/store-2
      node -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0
        documents_min: 4

  - id: bun
    title: "bun canary (nightly), the edge column: bunfig.toml, then a frozen install into an empty cache; never blocking"
    image: oven/bun
    tag: canary
    digest: sha256:dc9c512cd22ab5ff20ff7db32c7b3d19ce212873442d176ef7f43352993d310a
    tier: full
    edge: true
    format: npm
    guide: bun
    snippets: [bunfig.toml]
    place:
      bunfig.toml: /tmp/km/bunfig.toml
    runs: 2
    script: |
      bun --version
      bun install --cache-dir {{.Work}}/bun-cache-1
      bun -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      rm -rf node_modules
      bun install --frozen-lockfile --cache-dir {{.Work}}/bun-cache-2
      bun -e "console.log('KM-FROZEN-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-FROZEN-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        tarballs_last: 0

  - id: npm-dockerfile
    title: "the Dockerfile guide on node:24-slim: docker build, npm ci from the npmjs lockfile, ARG never ENV"
    kind: build
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    format: npm
    guide: docker
    snippets: [dockerfile.node]
    bases:
      - ref: node:24-slim # 2026-09-25
        digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    build:
      dockerfile: dockerfile.node
      args:
        NPM_CONFIG_REGISTRY: "{{.Registry}}"
      context:
        package.json: "{{.PackageJSON}}"
        package-lock.json: "{{.Lockfile}}"
      run_after: |
        node -e "console.log('KM-REQUIRE-OK ' + require('/app/node_modules/{{.NPMApp}}').version)"
        if env | grep -qi NPM_CONFIG_REGISTRY; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED"]
      fixture:
        tarballs_first_min: 4

  # ---------------------------------------------------------------- apt (apt spec §9.3)
  #
  # The apt rows install from the signed archive of test/e2e/fixture/apt/
  # (gen.sh): km-hello, arch-specific, which prints "KM-APT-OK <gen> <arch>
  # data=<gen>" and depends on km-data (Architecture: all), and the source
  # package km-hello. Each row has a repo of its own, `repo:` (the row's id
  # by default), whose `apt_preset:` URL points at the row's family on the
  # apt fixture. The guides are therefore rendered for the real host, and a
  # row writes a sources file naming it (http://deb.debian.org/debian,
  # http://archive.ubuntu.com/ubuntu/, ...) with the suite kmtest and
  # Signed-By the fixture's key, which the harness puts at .APTKeyFile; then
  # it runs the guide's snippets verbatim, so the rewrite itself is under
  # test. A third-party guide takes its suite from /etc/os-release, so those
  # rows switch it to kmtest after the snippet. Every row runs twice, in two
  # containers (a build row builds twice with --no-cache): the second must
  # fetch no package file from the fixture.
  #
  # Template values of the apt rows, besides .Host, .HostPort and .Work:
  #   .APTKey .APTKeyFile .Mirror
  # The digests were taken on 2026-09-25, the same way as above; Debian 13's
  # is the one gen.sh runs in. No row needs the network: nothing but the
  # fixture's archive is in any sources file.

  - id: apt-debian12
    title: "Debian 12 — apt 2.6, debian.sources (deb822) rewritten by the guide's sed"
    image: debian
    tag: "12"
    digest: sha256:f37a335e82bca302e955fa39f9dfe28f1be618f016f8a2b56318e5a5111afc26
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [debian.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-debian13
    title: "Debian 13 — apt 3.0, debian.sources (deb822)"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [debian.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu2204
    title: "Ubuntu 22.04 — apt 2.4, the one-line sources.list rewritten by the guide's sed"
    image: ubuntu
    tag: "22.04"
    digest: sha256:b8b6ee6aa931ecd9d0d952abc34dc0e5f7c6a30c6bb71b079fe399fde0329c02
    tier: quick
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [sources.list.ubuntu, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list <<'KM_SOURCES'
      deb [signed-by={{.APTKeyFile}}] http://archive.ubuntu.com/ubuntu/ kmtest main
      KM_SOURCES
    script: |
      sh -e snippets/sources.list.ubuntu
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu2404
    title: "Ubuntu 24.04 — apt 2.8, ubuntu.sources (deb822)"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://archive.ubuntu.com/ubuntu/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu2604
    title: "Ubuntu 26.04 — apt 3.2, ubuntu.sources (deb822)"
    image: ubuntu
    tag: "26.04"
    digest: sha256:da6fc2be547864451aa253836dd926da33623312df4a9a243e35dc877c378a78
    tier: quick
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://archive.ubuntu.com/ubuntu/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-source
    title: "apt-get source on Debian 13 — Sources and a .dsc through the one-line form's deb-src"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [sources.list.debian]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list.d/debian.sources
      cat > /etc/apt/sources.list <<'KM_SOURCES'
      deb [signed-by={{.APTKeyFile}}] http://deb.debian.org/debian kmtest main
      deb-src [signed-by={{.APTKeyFile}}] http://deb.debian.org/debian kmtest main
      KM_SOURCES
    script: |
      sh -e snippets/sources.list.debian
      # A directory the _apt user may write to, so that the download is
      # sandboxed as it is on a real machine. dpkg-dev is not in the image:
      # the files are downloaded and checked, not unpacked.
      mkdir -p {{.Work}}/src && chmod 777 {{.Work}}/src && cd {{.Work}}/src
      apt-get source --download-only km-hello
      ls km-hello_1.0.dsc km-hello_1.0.tar.xz && echo KM-SOURCE-OK
    assert:
      stdout_contains: ["KM-SOURCE-OK"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ports
    title: "Ubuntu 24.04 on arm64 through the ports repo — ports.ubuntu.com rewritten by the same sed"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    arch: arm64
    format: apt
    apt_preset: ports.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://ports.ubuntu.com/ubuntu-ports/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1 arm64", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-dockerfile-debian
    title: "docker build with the Dockerfile guide on Debian 13, twice with --no-cache: nothing of the mirror in the image"
    kind: build
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    guide: dockerfile
    snippets: [dockerfile.debian]
    runs: 2
    bases:
      - ref: debian:13 # 2026-09-25
        digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    build:
      dockerfile: dockerfile.debian
      own_args:
        PACKAGES: km-hello
      context:
        km-test.asc: "{{.APTKey}}"
        debian.sources: |
          Types: deb
          URIs: http://deb.debian.org/debian
          Suites: kmtest
          Components: main
          Signed-By: {{.APTKeyFile}}
      after_from: |
        COPY km-test.asc {{.APTKeyFile}}
        COPY debian.sources /etc/apt/sources.list.d/debian.sources
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apt /var/lib/apt/lists; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
        ls /etc/apt/sources.list.d/ | grep -q kissmirror && echo KM-BACKUP-LEFT || echo KM-RESTORED
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-NO-LEAK", "KM-RESTORED"]
      stdout_absent: ["KM-LEAKED", "KM-BACKUP-LEFT", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-dockerfile-ubuntu
    title: "docker build with the Dockerfile guide on Ubuntu 24.04, twice with --no-cache (acceptance criterion 4)"
    kind: build
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    format: apt
    apt_preset: archive.ubuntu.com
    guide: dockerfile
    snippets: [dockerfile.ubuntu]
    runs: 2
    bases:
      - ref: ubuntu:24.04 # 2026-09-25
        digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    build:
      dockerfile: dockerfile.ubuntu
      own_args:
        PACKAGES: km-hello
      context:
        km-test.asc: "{{.APTKey}}"
        ubuntu.sources: |
          Types: deb
          URIs: http://archive.ubuntu.com/ubuntu/
          Suites: kmtest
          Components: main
          Signed-By: {{.APTKeyFile}}
      after_from: |
        COPY km-test.asc {{.APTKeyFile}}
        COPY ubuntu.sources /etc/apt/sources.list.d/ubuntu.sources
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apt /var/lib/apt/lists; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
        ls /etc/apt/ /etc/apt/sources.list.d/ | grep -q kissmirror && echo KM-BACKUP-LEFT || echo KM-RESTORED
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-NO-LEAK", "KM-RESTORED"]
      stdout_absent: ["KM-LEAKED", "KM-BACKUP-LEFT", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  # The fixture switches to g2 between the row's two containers, so each
  # apt-get update sees one generation from its InRelease to its last
  # package. The window this row cannot reach — a push between a client's
  # InRelease and its index requests — is TestAClientGetsTheIndexItsInReleaseNamed
  # and TestByHashNamesOfThePreviousGeneration in internal/format/apt.
  - id: apt-push
    title: "an archive push between two updates (repo ttl 0s): no Hash Sum mismatch, and the second install gets the new generation"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    format: apt
    apt_preset: deb.debian.org
    apt_ttl: 0s
    apt_generation: g2
    guide: debian
    snippets: [debian.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK"]
      last_stdout_contains: ["KM-APT-OK g2", "data=g2"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        # g2's own package files: 1.1 of km-hello and km-data, each fetched
        # once.
        apt_packages_last: 2
        apt_package_repeats_max: 1
        apt_indexes_min: 2

  # The five third-party repositories. Their guides fetch the key with curl,
  # so these rows run on buildpack-deps' curl images, the official images
  # plus curl and ca-certificates. The distribution's own sources are
  # removed: nothing in these containers reaches the internet.

  - id: apt-docker-ce
    title: "Docker's repository on Debian 13 — the key through the mirror, packages under dists/<suite>/pool/"
    image: buildpack-deps
    tag: trixie-curl
    digest: sha256:1fc77c1cf7efed94e9a8311321dd7c3c4e7294d1d2ddabb4f63b8ffbebb79ccf
    format: apt
    apt_preset: download.docker.com
    guide: docker-ce
    snippets: [docker-ce.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/docker-ce.sources
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/docker.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-microsoft
    title: "Microsoft's repository on Ubuntu 24.04 — <mirror>/microsoft/ubuntu/24.04/prod"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    format: apt
    apt_preset: packages.microsoft.com
    guide: microsoft
    snippets: [microsoft.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/microsoft.sources
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/microsoft-prod.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/ubuntu/24.04/prod kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-postgresql
    title: "PostgreSQL's repository (PGDG) on Debian 12 — suite <codename>-pgdg"
    image: buildpack-deps
    tag: bookworm-curl
    digest: sha256:5135e67ffae6dc97b3d17d6d5b2b64bff157327afb8c8c3a19d0bbb44ee1899d
    format: apt
    apt_preset: apt.postgresql.org
    guide: postgresql
    snippets: [postgresql.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/postgresql.sources
      grep -q '^Suites: bookworm-pgdg$' /etc/apt/sources.list.d/pgdg.sources && echo KM-PGDG-SUITE
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/pgdg.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-PGDG-SUITE"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-nodesource
    title: "NodeSource on Ubuntu 24.04 — node_22.x, suite nodistro, as the guide writes it"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    format: apt
    apt_preset: deb.nodesource.com
    guide: nodesource
    snippets: [nodesource.sources]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/nodesource.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/node_22.x nodistro"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ppa
    title: "a Launchpad PPA on Ubuntu 24.04 — <mirror>/ppa/<owner>/<name>/ubuntu, the key already in place"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    format: apt
    apt_preset: ppa.launchpadcontent.net
    guide: ppa
    snippets: [ppa.sources]
    runs: 2
    # The guide's one step outside the mirror is the key from
    # keyserver.ubuntu.com: the row puts the fixture's key where the guide
    # keeps a key it already has, so that the snippet runs offline.
    env: [DEBIAN_FRONTEND=noninteractive, PPA=kmtest/hello, FINGERPRINT=the-row-places-the-key]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
      cp {{.APTKeyFile}} /etc/apt/keyrings/ppa-kmtest-hello.asc
    script: |
      sh -e snippets/ppa.sources
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/ppa-kmtest-hello.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/kmtest/hello/ubuntu kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  # The development releases: nightly, never blocking (`tier: edge`, which
  # only KISSMIRROR_E2E_TIER=edge runs). Their tags move; the digests are
  # bumped with the others.

  - id: apt-debian-testing
    title: "Debian testing — the next apt, debian.sources"
    image: debian
    tag: testing
    digest: sha256:16faa8d1cd99fcb2d30eebe90454e26b20499055fa7094e9b55d32d1a7666f08
    tier: edge
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [debian.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  - id: apt-ubuntu-devel
    title: "Ubuntu's development release — the next apt, ubuntu.sources"
    image: ubuntu
    tag: devel
    digest: sha256:ee126c2fa0249079a7e24ae3a3d29b04783ef93ab33c868751c9a1289d3fffff
    tier: edge
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [ubuntu.sources, apt.check]
    runs: 2
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://archive.ubuntu.com/ubuntu/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_packages_last: 0
        apt_package_repeats_max: 1
        apt_indexes_min: 1

  # ---------------------------------------------------------------- apk (apk spec §8.2)
  #
  # The apk rows install from the signed repositories of
  # test/e2e/fixture/apk/ (gen.sh): km-hello, arch-specific, which prints
  # "KM-APK-OK <gen> <arch> data=1.0-r0" and depends on km-data. Each row has
  # a repo of its own, `repo:` (the row's id by default; the catalogue's
  # names alpine, wolfi and chainguard for one row each), whose
  # `apk_preset:` URL points at the row's family on the apk fixture. The
  # guides are therefore rendered for the real host, and a row writes
  # /etc/apk/repositories naming it (https://dl-cdn.alpinelinux.org/alpine/
  # <branch>/main and community, https://packages.wolfi.dev/os,
  # https://apk.cgr.dev/chainguard), with the fixture's key in
  # /etc/apk/keys/ (.APKKeyFile, which the harness writes); then it runs the
  # guide's snippets verbatim, so the rewrite itself is under test. Every row
  # runs twice, in two containers (a build row builds twice with
  # --no-cache): the second must fetch no package file from the fixture.
  # cdn.alpinelinux.org (dl-cdn's too) in the output is a line the rewrite
  # left on the real host.
  #
  # Template values of the apk rows, besides .Host, .HostPort and .Work:
  #   .APKKey .APKKeyFile .Mirror
  # The digests were taken on 2026-09-25, the same way as above; Alpine
  # 3.22's is the one gen.sh runs in. No row needs the network: nothing but
  # the fixture's repositories is in any repositories file.

  - id: apk-alpine321
    title: "Alpine 3.21 — apk-tools 2.14, the repositories file rewritten by the guide"
    image: alpine
    tag: "3.21"
    digest: sha256:ce64758a109eb420d874a118f87920e625e12d3634e03b4a5573fd9f6e5d3507
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.21/main
      https://dl-cdn.alpinelinux.org/alpine/v3.21/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.21/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-alpine322
    title: "Alpine 3.22 — apk-tools 2.14, the last apk-tools 2 release"
    image: alpine
    tag: "3.22"
    digest: sha256:5291449c3df73caf6ed85e649dec1b9e818b39a5d8c871e97afc13e9cd5e8fa8
    tier: quick
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.22/main
      https://dl-cdn.alpinelinux.org/alpine/v3.22/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.22/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-alpine323
    title: "Alpine 3.23 — apk-tools 3.0, fetching the same v2 index"
    image: alpine
    tag: "3.23"
    digest: sha256:85fe1e81d6758c208f3e1eed4338a1997e19d4be002d4dd32d3100c9a8c010a0
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.23/main
      https://dl-cdn.alpinelinux.org/alpine/v3.23/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.23/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-alpine324
    title: "Alpine 3.24 — apk-tools 3.0, through the catalogue's alpine repo"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: quick
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    repo: alpine
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.24/main
      https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}/v3.24/main"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-arm64
    title: "Alpine 3.24 on arm64 — the aarch64 directories, through the same rewrite"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    arch: arm64
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.24/main
      https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APK-OK g1 aarch64", "data=1.0-r0"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  # The fixture answers Wolfi's indexes with Cache-Control: no-store, as
  # packages.wolfi.dev does: the second container's apk update must still
  # be answered from the cache, the repo's ttl ruling (apk spec §4.2). The
  # image is wolfi-base with the repositories file of a Wolfi image built
  # with apko or melange, which names packages.wolfi.dev/os; the packages
  # are unsigned, as Wolfi's are (apk spec §4.5).
  - id: apk-wolfi
    title: "Wolfi (packages.wolfi.dev/os on wolfi-base) — the RSA256 index, unsigned packages, through the catalogue's wolfi repo"
    image: cgr.dev/chainguard/wolfi-base
    tag: latest
    digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    format: apk
    apk_preset: packages.wolfi.dev
    repo: wolfi
    guide: wolfi
    snippets: [repositories.wolfi]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://packages.wolfi.dev/os
      KM_REPOS
    script: |
      sh -e snippets/repositories.wolfi
      apk update
      apk add km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}"]
      stdout_absent: ["packages.wolfi.dev", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1
        apk_indexes_last: 0

  # wolfi-base as it ships: /etc/apk/repositories names
  # https://apk.cgr.dev/chainguard, whose fixture layout answers every
  # package download with a 303 to a storage bucket, as apk.cgr.dev does to
  # Cloudflare R2: the mirror follows it, verifies and stores the file.
  - id: apk-chainguard
    title: "Chainguard (wolfi-base) — apk.cgr.dev's redirected package downloads, through the catalogue's chainguard repo"
    image: cgr.dev/chainguard/wolfi-base
    tag: latest
    digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    format: apk
    apk_preset: apk.cgr.dev
    repo: chainguard
    guide: chainguard
    snippets: [repositories.chainguard]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://apk.cgr.dev/chainguard
      KM_REPOS
    script: |
      sh -e snippets/repositories.chainguard
      apk update
      apk add km-hello
      km-hello
      cat /etc/apk/repositories
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}"]
      stdout_absent: ["apk.cgr.dev", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1
        apk_indexes_last: 0

  - id: apk-dockerfile
    title: "docker build with the Dockerfile guide on Alpine 3.24, twice with --no-cache (acceptance criterion 4): nothing of the mirror in the image"
    kind: build
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: dockerfile
    snippets: [dockerfile.alpine]
    runs: 2
    bases:
      - ref: alpine:3.24 # 2026-09-25
        digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    build:
      dockerfile: dockerfile.alpine
      own_args:
        PACKAGES: km-hello
      context:
        kissmirror-test.rsa.pub: "{{.APKKey}}"
        repositories: |
          https://dl-cdn.alpinelinux.org/alpine/v3.24/main
          https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      after_from: |
        COPY kissmirror-test.rsa.pub {{.APKKeyFile}}
        COPY repositories /etc/apk/repositories
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apk /lib/apk /var/cache/apk; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  - id: apk-dockerfile-chainguard
    title: "docker build with the chainguard guide's Dockerfile on wolfi-base, twice with --no-cache"
    kind: build
    image: cgr.dev/chainguard/wolfi-base
    tag: latest
    digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    format: apk
    apk_preset: apk.cgr.dev
    guide: chainguard
    snippets: [dockerfile.chainguard]
    runs: 2
    bases:
      - ref: cgr.dev/chainguard/wolfi-base # 2026-09-25
        digest: sha256:08df5982c3d27e70a4ce1607e3bb9af09d746f8722cf135a7694afef879fc5a2
    build:
      dockerfile: dockerfile.chainguard
      own_args:
        PACKAGES: km-hello
      context:
        kissmirror-test.rsa.pub: "{{.APKKey}}"
        repositories: |
          https://apk.cgr.dev/chainguard
      after_from: |
        COPY kissmirror-test.rsa.pub {{.APKKeyFile}}
        COPY repositories /etc/apk/repositories
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/apk /lib/apk /var/cache/apk; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  # The fixture moves to g2 after the first container: km-hello 1.0-r1
  # replaces 1.0-r0, whose file the fixture no longer serves. The second
  # container installs 1.0-r1 through a revalidated index (ttl 0s), the
  # third installs it again from the store, and every container fetches
  # 1.0-r0 from the mirror, which only its store can answer after the push.
  - id: apk-push
    title: "a push between two updates (repo ttl 0s): the new release installed and stored, the old one still served"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    apk_ttl: 0s
    apk_generation: g2
    guide: alpine
    snippets: [repositories.alpine]
    runs: 3
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://dl-cdn.alpinelinux.org/alpine/v3.24/main
      https://dl-cdn.alpinelinux.org/alpine/v3.24/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      wget -q -O /tmp/old.apk "{{.Mirror}}/v3.24/main/$(apk --print-arch)/km-hello-1.0-r0.apk" && echo KM-OLD-SERVED
    assert:
      stdout_contains: ["KM-APK-OK", "KM-OLD-SERVED"]
      last_stdout_contains: ["KM-APK-OK g2", "data=1.0-r0"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        # The third container's install: 1.0-r1 was stored by the second.
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 2

  # A company repository as its own repo (apk spec §5.3): no preset, the
  # upstream the fixture's private/ root, signed RSA256 by the fixture's key,
  # with unsigned packages as melange writes them, <arch>/ at the repo's
  # root (REPO_PATH empty). The key is fetched through the mirror by the
  # guide. The image's own repositories are emptied, so that the company's
  # is the only one.
  - id: apk-private
    title: "a company apk repository as its own repo on Alpine 3.24 — the guide's added line"
    image: alpine
    tag: "3.24"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    format: apk
    apk_preset: private
    guide: private
    snippets: [repositories.private]
    runs: 2
    setup: |
      : > /etc/apk/repositories
    script: |
      KEY=kissmirror-test.rsa.pub sh -e snippets/repositories.private
      cat /etc/apk/repositories
      apk update
      apk add km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0", "{{.Mirror}}"]
      stdout_absent: ["UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  # The development release: nightly, never blocking (`tier: edge`). Its tag
  # moves; the digest is bumped with the others. The row writes what the
  # image's own repositories file names, https://cdn.alpinelinux.org/edge/
  # with no /alpine (checked 2026-09-25), which the guide's sed rewrites to
  # the repo as it does dl-cdn.alpinelinux.org/alpine/.
  - id: apk-edge
    title: "Alpine edge — the next apk-tools"
    image: alpine
    tag: edge
    digest: sha256:020dfcbaaf4cc1078bf2d9c7ba31a8466e334061dcd2f248001d68f79e52c000
    tier: edge
    format: apk
    apk_preset: dl-cdn.alpinelinux.org
    guide: alpine
    snippets: [repositories.alpine, apk.check]
    runs: 2
    setup: |
      cat > /etc/apk/repositories <<'KM_REPOS'
      https://cdn.alpinelinux.org/edge/main
      https://cdn.alpinelinux.org/edge/community
      KM_REPOS
    script: |
      sh -e snippets/repositories.alpine
      apk update
      apk add km-hello
      km-hello
      sh -e snippets/apk.check
    assert:
      stdout_contains: ["KM-APK-OK g1", "data=1.0-r0"]
      stdout_absent: ["cdn.alpinelinux.org", "UNTRUSTED", "BAD signature", "ERROR:"]
      fixture:
        apk_packages_min: 2
        apk_packages_last: 0
        apk_package_repeats_max: 1
        apk_indexes_min: 1

  # ---------------------------------------------------------------- with a token (auth spec §12.1)
  #
  # The rows with `auth:` run against the closed instance: the same
  # configuration in front of the same fixtures, the anonymous group
  # reading nothing, and a service account whose token reads every repo,
  # all made with the CLI (auth_test.go). They run the guides' "with a
  # token" snippets, rendered with the token as the token creation page
  # renders them; the container has it in KISSMIRROR_TOKEN, as a CI job has
  # its masked variable; a build is given the BuildKit secrets its
  # snippet's build command names (`build.secrets`), and the harness checks
  # that the token is in no layer's history and no image configuration. A
  # CI row's secret store is the harness (`ci.secrets`).
  #
  # A row with `auth: revoked` has a token of its own, revoked before the
  # matrix starts: its script asserts that the client fails, and the harness
  # that the mirror answered 401 naming that token and wrote auth.failed
  # (acceptance criterion 3). They run last, one at a time: the limiter
  # slows an address's failures (auth spec §6.2). At the end, no token is in
  # any fixture's requests, the closed instance's log or its audit files
  # (criterion 9). Template value, besides the others: .Token.

  - id: pip-token
    title: "latest pip with a token: pip.conf's index-url with the token, then pip.conf without it and ~/.netrc"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    auth: token
    format: pypi
    guide: pip
    snippets: [pip.conf.token, pip.conf, pip.netrc]
    place:
      pip.conf.token: /etc/pip.conf
    script: |
      python3 -m pip --version
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      # The token out of pip.conf and in ~/.netrc: the same index answers.
      cp {{.Work}}/snippets/pip.conf /etc/pip.conf
      sh -e {{.Work}}/snippets/pip.netrc
      test "$(stat -c %a ~/.netrc)" = 600 && echo KM-NETRC-PRIVATE
      python3 -m pip download --no-cache-dir -d {{.Work}}/dl -r requirements.txt
      ls {{.Work}}/dl | grep -q '{{.AppMod}}-' && echo KM-NETRC-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-NETRC-PRIVATE", "KM-NETRC-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: pip-rhel8-token
    title: "RHEL 8 pip 9.0.3 with a token: ~/.netrc beside the anonymous pip.conf, then the index-url form"
    image: registry.access.redhat.com/ubi8/ubi
    tag: "8.10"
    digest: sha256:e73df389c1e6d3fd591e31e46cb8d23c070fd7c6703b1f6f552ffca9ed2dcaa9
    tier: full
    network: "dnf install python3-pip needs the RHEL 8 repositories"
    auth: token
    format: pypi
    guide: pip
    snippets: [pip.conf, pip.netrc, pip.conf.token]
    place:
      pip.conf: /etc/pip.conf
    setup: |
      dnf -y -q install python3-pip >/dev/null 2>&1
      python3 -m pip --version
    script: |
      sh -e {{.Work}}/snippets/pip.netrc
      # pip 9 reads ~/.netrc: requests does it for pip (the pip guide's
      # pitfall said otherwise until this row ran).
      python3 -m pip download --no-cache-dir -d {{.Work}}/dl -r requirements.txt
      ls {{.Work}}/dl | grep -q '{{.AppMod}}-' && echo KM-NETRC-OK
      cp {{.Work}}/snippets/pip.conf.token /etc/pip.conf
      python3 -m pip install --no-cache-dir -r requirements.txt
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-NETRC-OK", "KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: uv-token
    title: "uv 0.9.30 with a token: the uv.toml index and its UV_INDEX_KISSMIRROR_ credentials"
    image: ghcr.io/astral-sh/uv
    tag: python3.13-bookworm-slim
    digest: sha256:531f855bda2c73cd6ef67d56b733b357cea384185b3022bd09f05e002cd144ca
    tier: full
    auth: token
    format: pypi
    guide: uv
    snippets: [uv.toml, uv.token]
    place:
      uv.toml: /tmp/km/uv.toml
    env:
      - UV_NO_PROGRESS=1
    script: |
      uv --version
      . {{.Work}}/snippets/uv.token
      uv venv --python "$(command -v python3)" {{.Work}}/venv
      uv pip install --python {{.Work}}/venv/bin/python -r requirements.txt
      {{.Work}}/venv/bin/python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: poetry-token
    title: "Poetry with a token: the primary source and its http-basic credentials, then poetry add"
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    network: "poetry itself is installed from the real PyPI before the guide is applied"
    auth: token
    format: pypi
    guide: poetry
    snippets: [poetry.token]
    env:
      - POETRY_NO_INTERACTION=1
      - PYTHON_KEYRING_BACKEND=keyring.backends.null.Keyring
      - POETRY_VIRTUALENVS_IN_PROJECT=true
    setup: |
      python3 -m pip install --quiet --no-cache-dir poetry
      poetry --version
    script: |
      mkdir -p {{.Work}}/proj
      cd {{.Work}}/proj
      poetry init -n --name km-e2e --python ">=3.9"
      sh -e {{.Work}}/snippets/poetry.token
      poetry add {{.App}}
      poetry run python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK ' + {{.AppMod}}.__version__)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK 1.1.0", "KM-OK"]
      fixture:
        wheels_first_min: 3
        pages_min: 1

  - id: docker-python-token
    title: "the Dockerfile guide with a token: ~/.netrc as a BuildKit secret, in no layer and no build argument"
    kind: build
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: docker
    snippets: [dockerfile.python.token]
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    build:
      dockerfile: dockerfile.python.token
      args:
        PIP_INDEX_URL: "{{.Index}}"
        PIP_TRUSTED_HOST: "{{.Hostname}}"
      secrets:
        # What the pip guide's .netrc snippet writes.
        netrc: "machine {{.Hostname}} login token password {{.Token}}\n"
      context:
        requirements.txt: "{{.App}}\n"
      run_after: |
        python -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
        if grep -rqsF "{{.Token}}" /root /app /etc /usr/local; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-NO-TOKEN"]
      stdout_absent: ["KM-TOKEN-SHIPPED"]
      fixture:
        wheels_first_min: 3

  - id: gitlab-ci-token
    title: "the GitLab CI guide with a token: KISSMIRROR_TOKEN a masked variable, expanded into PIP_INDEX_URL"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: gitlab-ci
    snippets: [gitlab-ci.token]
    ci:
      flavour: gitlab
      image: python:3.13-slim
      secrets: [KISSMIRROR_TOKEN]
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: github-actions-token
    title: "the GitHub Actions guide with a token: secrets.KISSMIRROR_TOKEN in the job's env"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: github-actions
    snippets: [github-actions.token]
    ci:
      flavour: github
      secrets: [KISSMIRROR_TOKEN]
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: jenkins-token
    title: "the Jenkins guide with a token: a Secret text credential bound by credentials(), expanded by the sh step"
    kind: ci
    image: python
    tag: 3.13-slim
    digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    tier: full
    auth: token
    format: pypi
    guide: jenkins
    snippets: [jenkins.token]
    ci:
      flavour: jenkins
      image: python:3.13-slim
      secrets: [kissmirror-token]
    bases:
      - ref: python:3.13-slim # 2026-09-23
        digest: sha256:8d9d0b8bcf6506481eae4907c18f5e3e7902e629f5f6d684f9e7c32e85e3ddf0
    script: |
      python3 -c "import {{.AppMod}}, {{.LibMod}}, {{.CoreMod}}; print('KM-IMPORT-OK')"
      echo KM-OK
    assert:
      stdout_contains: ["KM-IMPORT-OK", "KM-OK"]
      fixture:
        wheels_first_min: 3

  - id: pip-revoked
    title: "latest pip with a revoked token in pip.conf: the install fails, and the mirror says 401"
    image: python
    tag: 3.14-slim
    digest: sha256:caaf356f40667c496d405780745b9ac25771c189a51dfcc42430d531ea09f8a2
    tier: full
    auth: revoked
    format: pypi
    guide: pip
    snippets: [pip.conf.token]
    place:
      pip.conf.token: /etc/pip.conf
    script: |
      # --no-input: pip would otherwise ask for a user name on standard
      # input, which is this script.
      if python3 -m pip install --no-input --no-cache-dir -r requirements.txt; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: raw-curl-token
    title: "curl with a token: -u token:<token>, then the same token as a Bearer header"
    image: curlimages/curl
    tag: latest
    digest: sha256:58adaa4e8dca9c988bae2aba4ab3434a0bb2da16bbe3f92dec39ec7785166777
    tier: full
    auth: token
    format: raw
    guide: curl
    snippets: [curl.token]
    script: |
      sh -e {{.Work}}/snippets/curl.token
      tar tzf example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
      cmp example-1.0.tar.gz example-bearer.tar.gz && echo KM-SAME-BYTES
      echo KM-OK
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-SAME-BYTES", "KM-OK"]

  - id: raw-wget-token
    title: "BusyBox wget with a token: the Bearer header"
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    auth: token
    format: raw
    guide: wget
    snippets: [wget.token]
    script: |
      sh -e {{.Work}}/snippets/wget.token
      tar tzf example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-OK"]

  - id: raw-dockerfile-token
    title: "the raw Dockerfile download step with a token: KISSMIRROR_TOKEN a BuildKit secret, never a build argument"
    kind: build
    image: alpine
    tag: "3"
    digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    tier: full
    auth: token
    format: raw
    guide: dockerfile
    snippets: [dockerfile.download.token]
    bases:
      - ref: alpine:3 # 2026-09-23
        digest: sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6
    build:
      dockerfile: dockerfile.download.token
      args:
        MIRROR: "{{.RawBase}}"
      secrets:
        kissmirror_token: env
      run_after: |
        tar tzf /opt/example-1.0.tar.gz | grep -q 'example-1.0/VERSION' && echo KM-TARBALL-OK
        if grep -rqsF "{{.Token}}" /opt /etc /tmp /root; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-TARBALL-OK", "KM-NO-TOKEN"]
      stdout_absent: ["KM-TOKEN-SHIPPED"]

  - id: raw-revoked
    title: "curl with a revoked token: -f fails the download, and the mirror says 401"
    image: curlimages/curl
    tag: latest
    digest: sha256:58adaa4e8dca9c988bae2aba4ab3434a0bb2da16bbe3f92dec39ec7785166777
    tier: full
    auth: revoked
    format: raw
    guide: curl
    snippets: [curl.token]
    script: |
      if sh -e {{.Work}}/snippets/curl.token; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: dockerd-token
    title: "Docker Engine 27.5.1 with a token: docker login on both ports, a pull by a reference that names the instance"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.login]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/docker.login
      docker pull {{.HostPort}}/{{.Image}}
      docker image inspect {{.HostPort}}/{{.Image}} >/dev/null && echo KM-INSPECT-OK
      # The guide's pitfall: dockerd sends no login to a registry mirror,
      # so registry-mirrors meets the closed repo without the token.
      if docker pull {{.BaseImage}}; then echo KM-MIRROR-PULLED; else echo KM-MIRROR-REFUSED; fi
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-INSPECT-OK", "KM-MIRROR-REFUSED", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: dockerd-port-token
    title: "Docker Engine 27.5.1 with a token on the docker repo's own port: daemon.json.port, its login, a pull by reference"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    format: oci
    guide: dockerd
    snippets: [daemon.json.port, docker.login.port]
    place:
      daemon.json.port: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/docker.login.port
      docker pull {{.PortHostPort}}/{{.Image}}
      docker image inspect {{.PortHostPort}}/{{.Image}} >/dev/null && echo KM-INSPECT-OK
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-INSPECT-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: containerd-token
    title: "containerd 1.7.25 and ctr with a token: hosts.toml with the Authorization header for the mirror alone"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    format: oci
    guide: containerd
    snippets: [hosts.toml.token]
    place:
      hosts.toml.token: /etc/containerd/certs.d/docker.io/hosts.toml
    setup: |
      containerd >/tmp/containerd.log 2>&1 &
      i=0
      until ctr version >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/containerd.log; exit 1; fi
        sleep 0.1
      done
      ctr version | grep -m1 Version
    script: |
      ctr image pull --hosts-dir /etc/containerd/certs.d docker.io/{{.Image}}:latest
      ctr image ls -q | grep -qx docker.io/{{.Image}}:latest && echo KM-HUB-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-HUB-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: podman-token
    title: "podman 5.8.7 with a token: podman login to the mirror, registries.conf's mirror for docker.io"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    auth: token
    format: oci
    guide: podman
    snippets: [registries.conf, podman.login]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    script: |
      sh -e {{.Work}}/snippets/podman.login
      podman pull docker.io/{{.Image}}:latest
      podman image exists docker.io/{{.Image}}:latest && echo KM-IMAGE-OK
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-IMAGE-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: buildx-token
    title: "docker buildx with a token: the builder pulls a docker.io base through the mirror with the host's docker login"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    network: "buildx create pulls moby/buildkit:buildx-stable-1 from Docker Hub for the builder"
    auth: token
    format: oci
    guide: buildkit
    # The login is dockerd's: over plain HTTP it needs the Docker Engine
    # guide's daemon.json, which the BuildKit guide's pitfall names.
    snippets: [buildkitd.toml, buildx.create, buildkit.login, dockerd/daemon.json]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
      dockerd/daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/buildkit.login
      sh -e {{.Work}}/snippets/buildx.create
      mkdir -p {{.Work}}/ctx
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > {{.Work}}/ctx/Dockerfile
      echo hello > {{.Work}}/ctx/hello.txt
      docker buildx build --output type=local,dest={{.Work}}/out {{.Work}}/ctx
      test -s {{.Work}}/out/km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      echo KM-OK
    assert:
      stdout_contains: ["Login Succeeded", "KM-BASE-LAYERS-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: kaniko-token
    title: "kaniko 1.28.5 with a token: /kaniko/.docker/config.json for the mirror, then --registry-map"
    image: ghcr.io/osscontainertools/kaniko
    tag: v1.28.5-debug
    digest: sha256:d6d74217dc077acfd3094992e917c357080a2d3fdd1042a49e34e29a7e57c572
    entrypoint: /busybox/sh
    auth: token
    format: oci
    guide: kaniko
    snippets: [kaniko.config, kaniko.args]
    script: |
      sh -e {{.Work}}/snippets/kaniko.config
      mkdir -p /workspace
      printf 'FROM {{.BaseImage}}:latest\nCOPY hello.txt /hello.txt\n' > /workspace/Dockerfile
      echo hello > /workspace/hello.txt
      cd /workspace
      sh -e {{.Work}}/snippets/kaniko.args
      test -s /km/{{.Family}}/shared.txt && echo KM-BASE-LAYERS-OK
      test -s /hello.txt && echo KM-BUILD-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-BASE-LAYERS-OK", "KM-BUILD-OK", "KM-OK"]
      registry:
        requests_first_min: 4
        blob_requests_per_layer: 1
        platforms: [native]

  - id: podman-revoked
    title: "podman login with a revoked token: the login fails, and the mirror says 401"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    auth: revoked
    format: oci
    guide: podman
    snippets: [podman.login]
    script: |
      if sh -e {{.Work}}/snippets/podman.login; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: npm-token
    title: "npm 11.19 with a token: ~/.npmrc's _authToken, the npmjs lockfile, npm view and npm audit through the mirror"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    auth: token
    format: npm
    guide: npm
    snippets: [npmrc.token]
    place:
      npmrc.token: /root/.npmrc
    lockfile: true
    script: |
      npm --version
      npm ci --no-fund --cache {{.Work}}/npm-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo "KM-VIEW=$(npm view {{.NPMApp}} version --cache {{.Work}}/npm-cache --prefer-online)"
      npm audit --cache {{.Work}}/npm-cache && echo KM-AUDIT-OK
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-VIEW={{.NPMAppVersion}}", "KM-AUDIT-OK", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: yarn-classic-token
    title: "Yarn 1.22.22 with a token: ~/.npmrc with the registry, the token and always-auth"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: *corepack-env
    auth: token
    format: npm
    guide: yarn
    snippets: [yarn.token]
    setup: |
      corepack enable
      corepack prepare yarn@1.22.22 --activate >/dev/null
    script: |
      yarn --version
      # After corepack has fetched Yarn: the file points every registry
      # request at the mirror.
      cp {{.Work}}/snippets/yarn.token /root/.npmrc
      yarn install --non-interactive --no-progress --cache-folder {{.Work}}/yarn-cache
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: yarn-berry-token
    title: "Yarn 4.18.1 with a token: the project's .yarnrc.yml, and npmRegistries with the token in ~/.yarnrc.yml"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads Yarn itself from registry.npmjs.org"
    env: ["COREPACK_ENABLE_DOWNLOAD_PROMPT=0", "COREPACK_ENABLE_AUTO_PIN=0", "YARN_ENABLE_GLOBAL_CACHE=false", "YARN_ENABLE_TELEMETRY=0"]
    auth: token
    format: npm
    guide: yarn-berry
    snippets: [yarnrc.yml, yarnrc.yml.token]
    place:
      yarnrc.yml: /tmp/km/.yarnrc.yml
    setup: |
      corepack enable
      corepack prepare yarn@4.18.1 --activate >/dev/null
    script: |
      yarn --version
      cp {{.Work}}/snippets/yarnrc.yml.token /root/.yarnrc.yml
      yarn install
      yarn node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: pnpm-token
    title: "pnpm 12.6.0 with a token: ~/.npmrc's registry and _authToken"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    network: "corepack downloads pnpm itself from registry.npmjs.org"
    env: *corepack-env
    auth: token
    format: npm
    guide: pnpm
    snippets: [pnpm.npmrc.token]
    setup: |
      corepack enable
      corepack prepare pnpm@12.6.0 --activate >/dev/null
    script: |
      pnpm --version
      cp {{.Work}}/snippets/pnpm.npmrc.token /root/.npmrc
      pnpm install --reporter=append-only --store-dir {{.Work}}/store
      node -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4
        documents_min: 4

  - id: bun-token
    title: "bun canary with a token, the edge column: ~/.bunfig.toml's registry with its token; never blocking"
    image: oven/bun
    tag: canary
    digest: sha256:dc9c512cd22ab5ff20ff7db32c7b3d19ce212873442d176ef7f43352993d310a
    tier: full
    edge: true
    auth: token
    format: npm
    guide: bun
    snippets: [bunfig.toml.token]
    place:
      bunfig.toml.token: /root/.bunfig.toml
    script: |
      bun --version
      bun install --cache-dir {{.Work}}/bun-cache
      bun -e "console.log('KM-REQUIRE-OK ' + require('{{.NPMApp}}').version)"
      echo KM-OK
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-OK"]
      fixture:
        tarballs_first_min: 4

  - id: npm-dockerfile-token
    title: "the npm Dockerfile guide with a token: ~/.npmrc as a BuildKit secret, npm ci from the npmjs lockfile"
    kind: build
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    auth: token
    format: npm
    guide: docker
    snippets: [dockerfile.node.token]
    bases:
      - ref: node:24-slim # 2026-09-25
        digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    build:
      dockerfile: dockerfile.node.token
      args:
        NPM_CONFIG_REGISTRY: "{{.Registry}}"
      secrets:
        # What the npm guide's ~/.npmrc snippet holds.
        npmrc: |
          registry={{.Registry}}
          //{{.HostPort}}/npm/:_authToken={{.Token}}
      context:
        package.json: "{{.PackageJSON}}"
        package-lock.json: "{{.Lockfile}}"
      run_after: |
        node -e "console.log('KM-REQUIRE-OK ' + require('/app/node_modules/{{.NPMApp}}').version)"
        if grep -rqsF "{{.Token}}" /root /app /etc; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-REQUIRE-OK {{.NPMAppVersion}}", "KM-NO-TOKEN"]
      stdout_absent: ["KM-TOKEN-SHIPPED"]
      fixture:
        tarballs_first_min: 4

  - id: npm-revoked
    title: "npm ci with a revoked token in ~/.npmrc: E401, and the mirror says 401"
    image: node
    tag: 24-slim
    digest: sha256:0e0ff40c39bc087845bfb27465a0df4ea419520094bc35842ff83dd8cbe6f9b6
    tier: full
    auth: revoked
    format: npm
    guide: npm
    snippets: [npmrc.token]
    place:
      npmrc.token: /root/.npmrc
    lockfile: true
    script: |
      if npm ci --no-fund --cache {{.Work}}/npm-cache; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  - id: apt-debian-token
    title: "Debian 13 with a token: auth.conf.d before the guide's debian.sources rewrite"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    auth: token
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [apt.auth, debian.sources, apt.check]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: &apt-debian-sources |
      cat > /etc/apt/sources.list.d/debian.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://deb.debian.org/debian
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/apt.auth
      test "$(stat -c %a /etc/apt/auth.conf.d/kissmirror.conf)" = 600 && echo KM-AUTH-PRIVATE
      sh -e snippets/debian.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-AUTH-PRIVATE", "KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Debian source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-ubuntu-token
    title: "Ubuntu 24.04 with a token: auth.conf.d before the guide's ubuntu.sources rewrite"
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    auth: token
    format: apt
    apt_preset: archive.ubuntu.com
    guide: ubuntu
    snippets: [apt.auth, ubuntu.sources, apt.check]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      cat > /etc/apt/sources.list.d/ubuntu.sources <<'KM_SOURCES'
      Types: deb
      URIs: http://archive.ubuntu.com/ubuntu/
      Suites: kmtest
      Components: main
      Signed-By: {{.APTKeyFile}}
      KM_SOURCES
    script: |
      sh -e snippets/apt.auth
      sh -e snippets/ubuntu.sources
      apt-get install -y --no-install-recommends km-hello
      km-hello
      sh -e snippets/apt.check
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}} kmtest/main", "every Ubuntu source goes through {{.Host}}"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-dockerfile-debian-token
    title: "docker build with the Dockerfile guide's token variant on Debian 13: the token a BuildKit secret, its auth.conf.d file removed"
    kind: build
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    auth: token
    format: apt
    apt_preset: deb.debian.org
    guide: dockerfile
    snippets: [dockerfile.debian.token]
    bases:
      - ref: debian:13 # 2026-09-25
        digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    build:
      dockerfile: dockerfile.debian.token
      own_args:
        PACKAGES: km-hello
      secrets:
        kissmirror_token: env
      context:
        km-test.asc: "{{.APTKey}}"
        debian.sources: |
          Types: deb
          URIs: http://deb.debian.org/debian
          Suites: kmtest
          Components: main
          Signed-By: {{.APTKeyFile}}
      after_from: |
        COPY km-test.asc {{.APTKeyFile}}
        COPY debian.sources /etc/apt/sources.list.d/debian.sources
      run_after: |
        km-hello
        test -e /etc/apt/auth.conf.d/kissmirror.conf && echo KM-AUTH-LEFT || echo KM-AUTH-GONE
        if grep -rqsF "{{.Token}}" /etc /var/lib/apt /root; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-AUTH-GONE", "KM-NO-TOKEN"]
      stdout_absent: ["KM-AUTH-LEFT", "KM-TOKEN-SHIPPED", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-dockerfile-ubuntu-token
    title: "docker build with the Dockerfile guide's token variant on Ubuntu 24.04"
    kind: build
    image: ubuntu
    tag: "24.04"
    digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    auth: token
    format: apt
    apt_preset: archive.ubuntu.com
    guide: dockerfile
    snippets: [dockerfile.ubuntu.token]
    bases:
      - ref: ubuntu:24.04 # 2026-09-25
        digest: sha256:008173c23f95b170204355c12626cb5a965d779a7e1283b09e9cffbb1bf33ca3
    build:
      dockerfile: dockerfile.ubuntu.token
      own_args:
        PACKAGES: km-hello
      secrets:
        kissmirror_token: env
      context:
        km-test.asc: "{{.APTKey}}"
        ubuntu.sources: |
          Types: deb
          URIs: http://archive.ubuntu.com/ubuntu/
          Suites: kmtest
          Components: main
          Signed-By: {{.APTKeyFile}}
      after_from: |
        COPY km-test.asc {{.APTKeyFile}}
        COPY ubuntu.sources /etc/apt/sources.list.d/ubuntu.sources
      run_after: |
        km-hello
        test -e /etc/apt/auth.conf.d/kissmirror.conf && echo KM-AUTH-LEFT || echo KM-AUTH-GONE
        if grep -rqsF "{{.Token}}" /etc /var/lib/apt /root; then echo KM-TOKEN-SHIPPED; else echo KM-NO-TOKEN; fi
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "KM-AUTH-GONE", "KM-NO-TOKEN"]
      stdout_absent: ["KM-AUTH-LEFT", "KM-TOKEN-SHIPPED", "Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-docker-ce-token
    title: "Docker's repository on Debian 13 with a token: the credentials, then the key through the mirror with curl -u"
    image: buildpack-deps
    tag: trixie-curl
    digest: sha256:1fc77c1cf7efed94e9a8311321dd7c3c4e7294d1d2ddabb4f63b8ffbebb79ccf
    auth: token
    format: apt
    apt_preset: download.docker.com
    guide: docker-ce
    snippets: [docker-ce.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/docker-ce.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/docker.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-microsoft-token
    title: "Microsoft's repository on Ubuntu 24.04 with a token"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    auth: token
    format: apt
    apt_preset: packages.microsoft.com
    guide: microsoft
    snippets: [microsoft.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/microsoft.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/microsoft-prod.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/ubuntu/24.04/prod kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-postgresql-token
    title: "PostgreSQL's repository on Debian 12 with a token"
    image: buildpack-deps
    tag: bookworm-curl
    digest: sha256:5135e67ffae6dc97b3d17d6d5b2b64bff157327afb8c8c3a19d0bbb44ee1899d
    auth: token
    format: apt
    apt_preset: apt.postgresql.org
    guide: postgresql
    snippets: [postgresql.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/postgresql.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/pgdg.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-nodesource-token
    title: "NodeSource on Ubuntu 24.04 with a token"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    auth: token
    format: apt
    apt_preset: deb.nodesource.com
    guide: nodesource
    snippets: [nodesource.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
    script: |
      sh -e snippets/nodesource.sources.token
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/node_22.x nodistro"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-ppa-token
    title: "a Launchpad PPA on Ubuntu 24.04 with a token, the key already in place"
    image: buildpack-deps
    tag: noble-curl
    digest: sha256:20153d0e51926e10ed2e2c17343edae0080e4537fa6d613f784b6f64d2df0b69
    auth: token
    format: apt
    apt_preset: ppa.launchpadcontent.net
    guide: ppa
    snippets: [ppa.sources.token]
    env: [DEBIAN_FRONTEND=noninteractive, PPA=kmtest/hello, FINGERPRINT=the-row-places-the-key]
    setup: |
      rm -f /etc/apt/sources.list /etc/apt/sources.list.d/*
      cp {{.APTKeyFile}} /etc/apt/keyrings/ppa-kmtest-hello.asc
    script: |
      sh -e snippets/ppa.sources.token
      sed -i 's/^Suites: .*/Suites: kmtest/' /etc/apt/sources.list.d/ppa-kmtest-hello.sources
      apt-get update
      apt-get install -y --no-install-recommends km-hello
      km-hello
    assert:
      stdout_contains: ["KM-APT-OK g1", "data=g1", "{{.Mirror}}/kmtest/hello/ubuntu kmtest"]
      stdout_absent: ["Hash Sum mismatch", "NO_PUBKEY", "Failed to fetch"]
      fixture:
        apt_packages_min: 2
        apt_indexes_min: 1

  - id: apt-revoked
    title: "Debian 13 with a revoked token in auth.conf.d: apt-get fails, and the mirror says 401"
    image: debian
    tag: "13"
    digest: sha256:9cc080028c43b27d2074d63a5f9caf7166d731494965616c1a6d2827a004585c
    auth: revoked
    format: apt
    apt_preset: deb.debian.org
    guide: debian
    snippets: [apt.auth, debian.sources]
    env: [DEBIAN_FRONTEND=noninteractive]
    setup: *apt-debian-sources
    script: |
      sh -e snippets/apt.auth
      if sh -e snippets/debian.sources && apt-get install -y --no-install-recommends km-hello; then
        echo KM-ACCEPTED
        exit 1
      fi
      echo KM-REFUSED
    assert:
      stdout_contains: ["KM-REFUSED"]
      stdout_absent: ["KM-ACCEPTED"]

  # The listener of the /v2/ probe (auth spec §6.3) that serves one oci repo
  # open and one closed: anonymous reads the ghcr repo for the length of
  # each of these rows, and the docker repo stays closed, so the main
  # listener's probe answers 200 without credentials. Each row pulls the
  # open repo first, with no login at all, then logs in and pulls the closed
  # repo. Every client pulls the open repo. dockerd and podman send a login
  # only after a challenge at the probe, so they cannot pull the closed
  # repo here: their guides say to give it a port of its own or to close
  # every oci repo of the listener. The other way round, a probe closed
  # while any oci repo of the listener is, lets them log in but stops them
  # pulling an open repo with no login: dockerd refuses the probe's
  # challenge with "no basic auth credentials", podman answers it with an
  # empty Basic credential, which is an invalid one (§6.1). A client with no
  # credentials must keep pulling what anonymous may read, so the probe
  # stays open while anonymous reads an oci repo of the listener (the fix
  # wave's matrix run, recorded in the plan).

  - id: probe-dockerd
    title: "a mixed listener: Docker Engine 27.5.1 pulls the open repo with no login, not the closed one after docker login"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    probe: mixed
    format: oci
    guide: dockerd
    snippets: [daemon.json, docker.login]
    place:
      daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      if docker pull {{.HostPort}}/ghcr/{{.Image}}; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/docker.login
      if docker pull {{.HostPort}}/{{.Image}}; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "Login Succeeded", "unauthorized", "KM-NOT-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-PULLED"]

  - id: probe-containerd
    title: "a mixed listener: containerd 1.7.25 pulls the open repo with no header, the closed one with hosts.toml's header"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    auth: token
    probe: mixed
    format: oci
    guide: containerd
    snippets: [hosts.toml.token]
    place:
      hosts.toml.token: /etc/containerd/certs.d/docker.io/hosts.toml
    setup: |
      containerd >/tmp/containerd.log 2>&1 &
      i=0
      until ctr version >/dev/null 2>&1; do
        i=$((i+1))
        if [ $i -gt 600 ]; then cat /tmp/containerd.log; exit 1; fi
        sleep 0.1
      done
    script: |
      if ctr image pull --plain-http {{.HostPort}}/ghcr/{{.Image}}:latest; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      if ctr image pull --hosts-dir /etc/containerd/certs.d docker.io/{{.Image}}:latest; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "KM-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-NOT-PULLED"]

  - id: probe-podman
    title: "a mixed listener: podman 5.8.7 pulls the open repo with no login, not the closed one after podman login"
    image: quay.io/podman/stable
    tag: v5.8.7
    digest: sha256:0da679a76d0ec35880419caeaf89b3627c3fbbc8e6cbf5456b69368b58bac628
    privileged: true
    auth: token
    probe: mixed
    format: oci
    guide: podman
    snippets: [registries.conf, podman.login]
    place:
      registries.conf: /etc/containers/registries.conf.d/kissmirror-docker.conf
    script: |
      if podman pull --tls-verify=false {{.HostPort}}/ghcr/{{.Image}}:latest; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/podman.login
      if podman pull docker.io/{{.Image}}:latest; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "Login Succeeded", "unauthorized", "KM-NOT-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-PULLED"]

  - id: probe-buildx
    title: "a mixed listener: docker buildx builds FROM the open repo with no login, FROM the closed one after the builder's docker login"
    image: docker
    tag: 27-dind
    digest: sha256:aa3df78ecf320f5fafdce71c659f1629e96e9de0968305fe1de670e0ca9176ce
    privileged: true
    network: "buildx create pulls moby/buildkit:buildx-stable-1 from Docker Hub for the builder"
    auth: token
    probe: mixed
    format: oci
    guide: buildkit
    snippets: [buildkitd.toml, buildx.create, buildkit.login, dockerd/daemon.json]
    place:
      buildkitd.toml: /etc/buildkit/buildkitd.toml
      dockerd/daemon.json: /etc/docker/daemon.json
    setup: *dockerd
    script: |
      sh -e {{.Work}}/snippets/buildx.create
      mkdir -p {{.Work}}/open {{.Work}}/ctx
      printf 'FROM {{.HostPort}}/ghcr/{{.BaseImage}}:latest\n' > {{.Work}}/open/Dockerfile
      if docker buildx build --output type=local,dest={{.Work}}/open-out {{.Work}}/open; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/buildkit.login
      printf 'FROM {{.BaseImage}}:latest\n' > {{.Work}}/ctx/Dockerfile
      if docker buildx build --output type=local,dest={{.Work}}/out {{.Work}}/ctx; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "KM-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-NOT-PULLED"]

  - id: probe-kaniko
    title: "a mixed listener: kaniko 1.28.5 builds FROM the open repo with no config.json, FROM the closed one with it"
    image: ghcr.io/osscontainertools/kaniko
    tag: v1.28.5-debug
    digest: sha256:d6d74217dc077acfd3094992e917c357080a2d3fdd1042a49e34e29a7e57c572
    entrypoint: /busybox/sh
    auth: token
    probe: mixed
    format: oci
    guide: kaniko
    snippets: [kaniko.config, kaniko.args]
    script: |
      mkdir -p /open /workspace
      printf 'FROM {{.HostPort}}/ghcr/{{.BaseImage}}:latest\n' > /open/Dockerfile
      if /kaniko/executor --context /open --dockerfile Dockerfile --no-push --insecure-pull; then echo KM-OPEN-PULLED; else echo KM-OPEN-NOT-PULLED; fi
      sh -e {{.Work}}/snippets/kaniko.config
      printf 'FROM {{.BaseImage}}:latest\n' > /workspace/Dockerfile
      cd /workspace
      if sh -e {{.Work}}/snippets/kaniko.args; then echo KM-PULLED; else echo KM-NOT-PULLED; fi
      echo KM-OK
    assert:
      stdout_contains: ["KM-OPEN-PULLED", "KM-PULLED", "KM-OK"]
      stdout_absent: ["KM-OPEN-NOT-PULLED", "KM-NOT-PULLED"]

  # ---------------------------------------------------------------- rpm (rpm spec §8.2)
  #
  # The rpm rows install from the signed repositories of
  # test/e2e/fixture/rpm/ (gen.sh): km-hello, arch-specific, which prints
  # "KM-RPM-OK <gen> <arch> data=1.0-1" and requires km-data (noarch). Each
  # row has a repo of its own, `repo:` (the row's id by default; the
  # catalogue's names for one row each), whose `rpm_preset:` URL points at the
  # row's family on the rpm fixture, which serves every preset's layout. The
  # guides are therefore rendered for the real host, and a row keeps the
  # image's own repository files (every enabled section: BaseOS, AppStream,
  # extras, updates, CRB), which the guide's snippets rewrite verbatim, so the
  # rewrite itself is under test; the sections the fixture does not install
  # from answer with a repository with no package. A distribution row
  # imports the fixture's key (.RPMKeyFile, which the harness writes) with
  # rpm --import, since the image's files name the distribution's key; a
  # third-party, EPEL or company row removes the image's repository files and
  # imports nothing: dnf fetches the key the guide names, through the
  # mirror. Every row runs twice, in two containers (a build row builds twice
  # with --no-cache): the second must fetch no package file and no
  # repomd.xml from the fixture (rpm_packages_last, rpm_repomd_last), and no
  # index file is fetched twice (rpm_index_repeats_max: spec §4.3). The last
  # line of a run row prints the enabled baseurl=, mirrorlist= and metalink=
  # lines: the real host in them is a section the rewrite left upstream.
  #
  # Template values of the rpm rows, besides .Host, .HostPort and .Work:
  #   .RPMKey .RPMKeyFile .Mirror
  # The digests were taken on 2026-09-26 (fedora:43's is the one gen.sh runs
  # in). rockylinux/rockylinux is the Rocky Enterprise Software
  # Foundation's own image: the library image rockylinux stopped at 9.3. No
  # row needs the network: the Fedora and EPEL images' openh264 sections
  # name Fedora's metalink and are skip_if_unavailable.

  - id: rpm-rocky9
    title: "Rocky Linux 9 — dnf 4, through the catalogue's rocky repo"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    tier: quick
    format: rpm
    rpm_preset: dl.rockylinux.org
    repo: rocky
    guide: rocky
    snippets: [repos.rocky, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-rocky10
    title: "Rocky Linux 10 — dnf 4.20"
    image: rockylinux/rockylinux
    tag: "10"
    digest: sha256:827d37bc128288ccf160ee318bb3cb92d591164cb217e92f8bc61e3982ae1834
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: rocky
    snippets: [repos.rocky, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-almalinux9
    title: "AlmaLinux 9 — the commented-out baseurl on repo.almalinux.org"
    image: almalinux
    tag: "9"
    digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    format: rpm
    rpm_preset: repo.almalinux.org
    repo: almalinux
    guide: almalinux
    snippets: [repos.almalinux, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.almalinux
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["repo.almalinux.org", "mirrors.almalinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-almalinux10
    title: "AlmaLinux 10 — CRB enabled beside BaseOS, AppStream and extras"
    image: almalinux
    tag: "10"
    digest: sha256:957738702313e6ee452cdb17bc1431542c467be9a4e2f4da3b8e551b0ebb9677
    format: rpm
    rpm_preset: repo.almalinux.org
    guide: almalinux
    snippets: [repos.almalinux, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.almalinux
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["repo.almalinux.org", "mirrors.almalinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 4
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-centos-stream9
    title: "CentOS Stream 9 — metalink only, $stream in the path"
    image: quay.io/centos/centos
    tag: "stream9"
    digest: sha256:0996d37c69b3a8c33042932d415ad7bf5a8122270264e835e5c0153615aef0e4
    format: rpm
    rpm_preset: mirror.stream.centos.org
    repo: centos-stream
    guide: centos-stream
    snippets: [repos.centos-stream, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.centos-stream
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["mirrors.centos.org", "mirror.stream.centos.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-centos-stream10
    title: "CentOS Stream 10"
    image: quay.io/centos/centos
    tag: "stream10"
    digest: sha256:fd6b1e14d330489aac4624aeb6269428163b6fd557cfb572fd1098c73109e84b
    format: rpm
    rpm_preset: mirror.stream.centos.org
    guide: centos-stream
    snippets: [repos.centos-stream, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.centos-stream
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["mirrors.centos.org", "mirror.stream.centos.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-fedora43
    title: "Fedora 43 — dnf5, zstd metadata"
    image: fedora
    tag: "43"
    digest: sha256:a651ddf48ea28a06ed4e1e6519f51c9f47e7a5a138722ade87369b8fbb7e5b42
    format: rpm
    rpm_preset: dl.fedoraproject.org
    guide: fedora
    snippets: [repos.fedora, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
      # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
      # guide (spec §7, §12): disabled here, in the row, not in the guide
      # under test, so this row needs no egress to Fedora's infrastructure
      # (step-1 spec §2, §11, final review I1).
      dnf config-manager setopt fedora-cisco-openh264.enabled=0
    script: |
      sh -e snippets/repos.fedora
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["metalink?repo=fedora-$releasever", "metalink?repo=fedora-43&", "metalink?repo=fedora-debug-", "metalink?repo=fedora-source-", "metalink?repo=updates-", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-fedora44
    title: "Fedora 44 — dnf5 5.4, zstd metadata, through the catalogue's fedora repo"
    image: fedora
    tag: "44"
    digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    tier: quick
    format: rpm
    rpm_preset: dl.fedoraproject.org
    repo: fedora
    guide: fedora
    snippets: [repos.fedora, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
      # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
      # guide (spec §7, §12): disabled here, in the row, not in the guide
      # under test, so this row needs no egress to Fedora's infrastructure
      # (step-1 spec §2, §11, final review I1).
      dnf config-manager setopt fedora-cisco-openh264.enabled=0
    script: |
      sh -e snippets/repos.fedora
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["metalink?repo=fedora-$releasever", "metalink?repo=fedora-44&", "metalink?repo=fedora-debug-", "metalink?repo=fedora-source-", "metalink?repo=updates-", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-oracle9
    title: "Oracle Linux 9 — the yum$ociregion.$ocidomain baseurl rewritten"
    image: oraclelinux
    tag: "9"
    digest: sha256:b14adaf5e90e551efe477483f8766d662057f4b3e8c12283f25375641223ed53
    format: rpm
    rpm_preset: yum.oracle.com
    repo: oracle
    guide: oracle
    snippets: [repos.oracle, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.oracle
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["yum$ociregion", "yum.oracle.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 2
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-ubi9
    title: "Red Hat UBI 9 — cdn-ubi.redhat.com's baseurl, spaces around its ="
    image: registry.access.redhat.com/ubi9/ubi
    tag: "latest"
    digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    format: rpm
    rpm_preset: cdn-ubi.redhat.com
    repo: ubi
    guide: ubi
    snippets: [repos.ubi, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.ubi
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["cdn-ubi.redhat.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  - id: rpm-ubi10
    title: "Red Hat UBI 10"
    image: registry.access.redhat.com/ubi10/ubi
    tag: "latest"
    digest: sha256:223f8b83bcaa1159416724627ff2fadbfd2444653756b0c00d9dae1eacccbfbc
    format: rpm
    rpm_preset: cdn-ubi.redhat.com
    guide: ubi
    snippets: [repos.ubi, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.ubi
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["cdn-ubi.redhat.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  # The image's section names cdn.amazonlinux.com's mirror.list for its
  # release; the guide fetches it through the mirror (rpm_others_min) and
  # writes the guids/<guid>/ path it names. The fixture's primary.xml locates
  # every package at ../../../../blobstore/<sha256>/, as Amazon Linux's does.
  - id: rpm-amazonlinux2023
    title: "Amazon Linux 2023 — mirror.list resolved through the mirror, packages from the blobstore above the repository"
    image: amazonlinux
    tag: "2023"
    digest: sha256:74c545e3e04db388b00bd31d7cc5640d4e9c12058a6d72af938d113da3c82893
    format: rpm
    rpm_preset: cdn.amazonlinux.com
    repo: amazonlinux
    guide: amazonlinux
    snippets: [repos.amazonlinux, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.amazonlinux
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["https://cdn.amazonlinux.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-arm64
    title: "Rocky Linux 9 on arm64 — the aarch64 repositories, through the same rewrite"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    arch: arm64
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: rocky
    snippets: [repos.rocky]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1 aarch64", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  # EPEL on Rocky Linux 9: the image's own sections go through the row's
  # repo of Rocky Linux (the rocky guide's snippet), from whose extras the
  # EPEL guide installs epel-release (the fixture's stand-in, signed with the
  # test key, which installs EPEL 9's own repository files and the test key
  # as RPM-GPG-KEY-EPEL-9), then rewrites epel.repo. km-hello is installed
  # from EPEL alone (Rocky Linux's BaseOS lists it too), as dnf's list of
  # installed packages shows; epel-release is stored like any package of
  # Rocky Linux's, and is not counted.
  - id: rpm-epel
    title: "EPEL 9 on Rocky Linux 9 — epel-release from Rocky Linux's extras through the mirror, then the metalink rewritten"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.fedoraproject.org-epel
    repo: epel
    rpm_repos: {epel-rocky: dl.rockylinux.org}
    guide: epel
    snippets: [rocky/repos.rocky, repos.epel]
    snippet_repos: {rocky/repos.rocky: epel-rocky}
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      sh -e snippets/repos.epel
      dnf -y --repo epel install km-hello
      km-hello
      dnf list --installed km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/", "@epel"]
      stdout_absent: ["repo=epel-9&", "dl.rockylinux.org", "mirrors.rockylinux.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1

  # The Dockerfile guide, built twice with --no-cache (acceptance criterion
  # 4): the second build fetches no package file from the fixture, and the
  # image names the mirror nowhere, in its repository files or dnf's cache.
  # The key is put in the image, and imported, after the FROM line
  # (after_from), where a user's image has its distribution's own.
  - id: rpm-dockerfile-rocky
    title: "docker build with the Dockerfile guide on Rocky Linux 9, twice with --no-cache (acceptance criterion 4): nothing of the mirror in the image"
    kind: build
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: dockerfile
    snippets: [dockerfile.rocky]
    runs: 2
    bases:
      - ref: rockylinux/rockylinux:9 # 2026-09-26
        digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    build:
      dockerfile: dockerfile.rocky
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-almalinux
    title: "docker build with the Dockerfile guide on AlmaLinux 9, twice with --no-cache"
    kind: build
    image: almalinux
    tag: "9"
    digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    format: rpm
    rpm_preset: repo.almalinux.org
    guide: dockerfile
    snippets: [dockerfile.almalinux]
    runs: 2
    bases:
      - ref: almalinux:9 # 2026-09-26
        digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    build:
      dockerfile: dockerfile.almalinux
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-fedora
    title: "docker build with the Dockerfile guide on Fedora 44 (dnf5), twice with --no-cache"
    kind: build
    image: fedora
    tag: "44"
    digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    format: rpm
    rpm_preset: dl.fedoraproject.org
    guide: dockerfile
    snippets: [dockerfile.fedora]
    runs: 2
    bases:
      - ref: fedora:44 # 2026-09-26
        digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    build:
      dockerfile: dockerfile.fedora
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
        # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
        # guide (spec §7, §12): disabled here, before the snippet's own RUN,
        # not in the guide under test, so this build needs no egress to
        # Fedora's infrastructure (step-1 spec §2, §11, final review I1).
        RUN dnf config-manager setopt fedora-cisco-openh264.enabled=0
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-ubi
    title: "docker build with the Dockerfile guide on UBI 9, twice with --no-cache"
    kind: build
    image: registry.access.redhat.com/ubi9/ubi
    tag: "latest"
    digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    format: rpm
    rpm_preset: cdn-ubi.redhat.com
    guide: dockerfile
    snippets: [dockerfile.ubi]
    runs: 2
    bases:
      - ref: registry.access.redhat.com/ubi9/ubi:latest # 2026-09-26
        digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    build:
      dockerfile: dockerfile.ubi
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  - id: rpm-dockerfile-amazonlinux
    title: "docker build with the Dockerfile guide on Amazon Linux 2023, twice with --no-cache"
    kind: build
    image: amazonlinux
    tag: "2023"
    digest: sha256:74c545e3e04db388b00bd31d7cc5640d4e9c12058a6d72af938d113da3c82893
    format: rpm
    rpm_preset: cdn.amazonlinux.com
    guide: dockerfile
    snippets: [dockerfile.amazonlinux]
    runs: 2
    bases:
      - ref: amazonlinux:2023 # 2026-09-26
        digest: sha256:74c545e3e04db388b00bd31d7cc5640d4e9c12058a6d72af938d113da3c82893
    build:
      dockerfile: dockerfile.amazonlinux
      own_args:
        PACKAGES: km-hello
      context:
        RPM-GPG-KEY-kissmirror-test: "{{.RPMKey}}"
      after_from: |
        COPY RPM-GPG-KEY-kissmirror-test {{.RPMKeyFile}}
        RUN rpm --import {{.RPMKeyFile}}
      run_after: |
        km-hello
        if grep -rqsF "{{.HostPort}}" /etc/yum.repos.d /etc/dnf /usr/share/dnf5/repos.d /var/cache/dnf /var/cache/libdnf5; then echo KM-LEAKED; else echo KM-NO-LEAK; fi
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "KM-NO-LEAK"]
      stdout_absent: ["KM-LEAKED", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_index_repeats_max: 1

  # The fixture moves to g2 after the first container: km-hello 1.0-2
  # replaces 1.0-1, whose file (and source package) the fixture no longer
  # serves, and repomd.xml names new index files. The second container
  # installs 1.0-2 through a revalidated repomd.xml (ttl 0s), the third
  # installs it again from the store, and every container fetches 1.0-1 and
  # its .src.rpm from the mirror, which only its store can answer after the
  # push.
  - id: rpm-push
    title: "a push between two makecaches (repo ttl 0s): the new release installed and stored, the old one still served"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.rockylinux.org
    rpm_ttl: 0s
    rpm_generation: g2
    guide: rocky
    snippets: [repos.rocky]
    runs: 3
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      dnf -y install km-hello
      km-hello
      arch=$(uname -m)
      curl -fsS -o /tmp/old.rpm "{{.Mirror}}/9/BaseOS/$arch/os/Packages/k/km-hello-1.0-1.$arch.rpm" && rpm -K /tmp/old.rpm && echo KM-OLD-SERVED
      curl -fsS -o /tmp/old.src.rpm "{{.Mirror}}/9/BaseOS/$arch/os/Packages/k/km-hello-1.0-1.src.rpm" && rpm -K /tmp/old.src.rpm && echo KM-SRC-SERVED
    assert:
      stdout_contains: ["KM-RPM-OK", "KM-OLD-SERVED", "KM-SRC-SERVED"]
      last_stdout_contains: ["KM-RPM-OK g2", "data=1.0-1"]
      stdout_absent: ["dl.rockylinux.org", "GPG check FAILED", "Curl error", "NOT OK"]
      fixture:
        rpm_packages_min: 3
        # The third container's install: 1.0-2 was stored by the second.
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 6
        rpm_index_repeats_max: 1

  # repo_gpgcheck=1 (rpm spec §4.2): the rewritten sections verify each
  # repomd.xml against its repomd.xml.asc, fetched through the mirror, with
  # the fixture's key.
  - id: rpm-repo-gpgcheck
    title: "repo_gpgcheck=1 on Rocky Linux 9 — repomd.xml.asc through the mirror"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: dl.rockylinux.org
    guide: rocky
    snippets: [repos.rocky]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
    script: |
      sh -e snippets/repos.rocky
      sed -i -e 's/^gpgcheck=1$/gpgcheck=1\nrepo_gpgcheck=1/' -e 's|^gpgkey=.*|gpgkey=file://{{.RPMKeyFile}}|' /etc/yum.repos.d/rocky*.repo
      grep -c '^repo_gpgcheck=1' /etc/yum.repos.d/rocky.repo
      dnf -y install km-hello
      km-hello
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1"]
      stdout_absent: ["GPG signature verification error", "Bad GPG signature", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 3
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_signatures_min: 3

  # The five third-party repositories (rpm spec §5.1), one row each, through
  # the catalogue's names: the guide's repository file names the mirror for
  # its baseurl= and its gpgkey=, and dnf fetches the key through the mirror
  # (rpm_others_min) before it verifies the first package. The image's own
  # sections are removed, so that km-hello can only come from the
  # third-party repository. PGDG's file sets repo_gpgcheck=1.
  - id: rpm-docker-ce
    title: "Docker's repository on Fedora 44 (dnf5) — download.docker.com's zstd metadata, the key through the mirror"
    image: fedora
    tag: "44"
    digest: sha256:43b29f65a41eb9c35e1cd5323e3bdf3b655c2357a9f4f1ff2f9c2798e5045d80
    format: rpm
    rpm_preset: download.docker.com-rpm
    repo: docker-ce-rpm
    guide: docker-ce-rpm
    snippets: [docker-ce-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/docker-ce-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["download.docker.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-microsoft
    title: "Microsoft's repository on UBI 9 — both architectures in one repository, <mirror>/microsoft-rpm/rhel/9/prod"
    image: registry.access.redhat.com/ubi9/ubi
    tag: "latest"
    digest: sha256:a4b9ec09b1e790a53ef25b7777c539976abe519248264298e5194dcbceac8c31
    format: rpm
    rpm_preset: packages.microsoft.com-rpm
    repo: microsoft-rpm
    guide: microsoft-rpm
    snippets: [microsoft-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/microsoft-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["packages.microsoft.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-postgresql
    title: "PostgreSQL's repository (PGDG) on Rocky Linux 9 — repo_gpgcheck=1, the key through the mirror"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: download.postgresql.org
    repo: postgresql-rpm
    guide: postgresql-rpm
    snippets: [postgresql-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/postgresql-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["download.postgresql.org", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1
        rpm_signatures_min: 1

  - id: rpm-nodesource
    title: "NodeSource's repository on AlmaLinux 9 — pub_<major>.x/nodistro"
    image: almalinux
    tag: "9"
    digest: sha256:3a3fa7f043b142bc8008c8b308d39b47d2c84008addcd52f9f9a7a82d2a90474
    format: rpm
    rpm_preset: rpm.nodesource.com
    repo: nodesource-rpm
    guide: nodesource-rpm
    snippets: [nodesource-rpm.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/nodesource-rpm.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["rpm.nodesource.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  - id: rpm-hashicorp
    title: "HashiCorp's repository on Rocky Linux 9"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: rpm.releases.hashicorp.com
    repo: hashicorp
    guide: hashicorp
    snippets: [hashicorp.repo]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      sh -e snippets/hashicorp.repo
      dnf -y install km-hello
      km-hello
      grep -hE '^ *(baseurl|mirrorlist|metalink) *=' /etc/yum.repos.d/*.repo || true
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["rpm.releases.hashicorp.com", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  # A company repository as its own repo (rpm spec §5.3): no preset, the
  # upstream the fixture's private/ root, with the repository at
  # el9/<arch>/ below it and the key at its root, which the guide fetches
  # through the mirror with curl or wget. The image's own sections are
  # removed, so that the company's is the only one.
  - id: rpm-private
    title: "a company RPM repository as its own repo on Rocky Linux 9 — its section and its key through the mirror"
    image: rockylinux/rockylinux
    tag: "9"
    digest: sha256:8101994123cf3d0a8fee517bee7f39e555c7d92bd2d9eb3303cc988a0eeed00f
    format: rpm
    rpm_preset: private
    guide: private
    snippets: [repos.private]
    runs: 2
    setup: |
      rm -f /etc/yum.repos.d/*.repo
    script: |
      REPO_PATH='el9/$basearch' KEY=RPM-GPG-KEY-kissmirror-test sh -e snippets/repos.private
      cat /etc/yum.repos.d/*.repo
      dnf -y install km-hello
      km-hello
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1", "{{.Mirror}}/"]
      stdout_absent: ["GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
        rpm_others_min: 1

  # The development release: nightly, never blocking (`tier: edge`). Its tag
  # moves; the digest is bumped with the others. It is Fedora's own image on
  # quay.io. Fedora 45 and later keep the distribution's repository files in
  # /usr/share/dnf5/repos.d/, not /etc/yum.repos.d/ (checked on 2026-09-26),
  # and name development/rawhide//Everything, with two slashes, in the
  # commented-out baseurl.
  - id: rpm-fedora-rawhide
    title: "Fedora Rawhide — the next dnf5"
    image: quay.io/fedora/fedora
    tag: "rawhide"
    digest: sha256:d298ed1458caaa2c32e1070972e1f4c309359e509799c7fa7a54c1469fd4f771
    tier: edge
    format: rpm
    rpm_preset: dl.fedoraproject.org
    guide: fedora
    snippets: [repos.fedora, dnf.check]
    runs: 2
    setup: |
      rpm --import {{.RPMKeyFile}}
      # fedora-cisco-openh264 is left on codecs.fedoraproject.org by the
      # guide (spec §7, §12): disabled here, in the row, not in the guide
      # under test, so this row needs no egress to Fedora's infrastructure
      # (step-1 spec §2, §11, final review I1). config-manager writes an
      # override that applies regardless of where the repository file
      # itself lives, so it works before the guide's own copy step too.
      dnf config-manager setopt fedora-cisco-openh264.enabled=0
    script: |
      sh -e snippets/repos.fedora
      dnf -y install km-hello
      km-hello
      sh -e snippets/dnf.check
    assert:
      stdout_contains: ["KM-RPM-OK g1", "data=1.0-1"]
      stdout_absent: ["metalink?repo=rawhide", "GPG check FAILED", "Curl error"]
      fixture:
        rpm_packages_min: 2
        rpm_packages_last: 0
        rpm_package_repeats_max: 1
        rpm_repomd_min: 1
        rpm_repomd_last: 0
        rpm_index_repeats_max: 1
```

Replace `test/e2e/matrix_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The matrix is data (spec §13.1): a row names an image pinned by digest, the
// guide snippets it runs, the shell that runs them and what must be true
// afterwards. Nothing about a client lives in Go; adding a distribution
// release is a row.

// Matrix is test/e2e/matrix.yaml.
type Matrix struct {
	Rows []*Row `yaml:"rows"`
}

// Row is one client.
type Row struct {
	ID    string `yaml:"id"`
	Title string `yaml:"title"`
	// Kind is how the row is executed: "run" (docker run, the common case),
	// "build" (docker build, for the Dockerfile snippets) or "ci" (a CI
	// snippet: parsed, then its variables and commands run in the image).
	Kind  string `yaml:"kind"`
	Tier  string `yaml:"tier"` // "quick", "full" or "edge" (development releases: nightly, never blocking)
	Image string `yaml:"image"`
	Tag   string `yaml:"tag"`
	// Digest pins the image. It is the manifest-list digest, so that the row
	// is the same image on every architecture. The tag and the date it was
	// taken are in the comment next to it.
	Digest string `yaml:"digest"`
	// Network, when not empty, says why this row needs the network at run
	// time (a package installed from a distribution repository). Such a row
	// never belongs to the quick tier.
	Network string `yaml:"network"`

	Entrypoint string   `yaml:"entrypoint"` // the shell, overriding the image's entrypoint
	User       string   `yaml:"user"`       // docker run --user
	Env        []string `yaml:"env"`        // docker run -e

	// Auth is how the row authenticates (auth spec §12.1): "" is the
	// anonymous row of the open instance, as every row was before the auth
	// step; "token" runs against the closed instance, where anonymous reads
	// nothing, with the matrix service account's token; "revoked" runs
	// there with a token of its own, revoked before the row starts, and
	// must fail clearly: its script asserts the client's failure, and the
	// harness the 401 and the auth.failed record the mirror wrote for it.
	// The row's snippets are rendered with the token, as the token creation
	// page renders them, and its container has it in KISSMIRROR_TOKEN, as a
	// CI job has its masked variable.
	Auth string `yaml:"auth"`
	// Probe "mixed" is the listener of auth spec §6.3 that serves some oci
	// repos open and others closed: for the row's run, anonymous may read
	// the ghcr repo while the docker repo stays closed, so the main
	// listener's probe answers 200 without credentials. The row pulls the
	// open repo with no login first, then the closed one with its login,
	// and records what the client does with each. Such a row runs last, on
	// its own.
	Probe string `yaml:"probe"`

	// Privileged is docker run --privileged: the rows that start a daemon of
	// their own inside the container (dockerd, containerd, podman, BuildKit).
	Privileged bool `yaml:"privileged"`
	// Edge marks the edge column (npm spec §9.2): a client's nightly build,
	// which runs only when KISSMIRROR_E2E_EDGE=1 says so and never blocks
	// anything else. It is never quick, and it is not the tier "edge" of
	// the distributions' development releases (apt spec §9.2).
	Edge bool `yaml:"edge"`
	// Arch, when set, is the only architecture the row runs on ("amd64" or
	// "arm64"): a client published for one architecture only. Elsewhere the
	// harness skips it and says why, rather than the row being deleted.
	Arch string `yaml:"arch"`

	Format   string `yaml:"format"` // "pypi", "raw", "oci", "npm" or "apt"
	GuideEnv string `yaml:"guide"`  // the guide environment
	// Snippets are the snippet identifiers this row runs, from the row's
	// guide, or "<env>/<id>" for a snippet of another guide of the same
	// format: a Dockerfile built by BuildKit needs BuildKit's configuration
	// as well as the Dockerfile.
	Snippets []string          `yaml:"snippets"`
	Place    map[string]string `yaml:"place"` // snippet -> where its body belongs in the container
	Check    bool              `yaml:"check"` // also run the guide's "how to check" block

	// Repo is the oci repo the row's snippets are rendered for (default
	// docker); SnippetRepos names another for one snippet, since a row may
	// configure Docker Hub through one repo and pull through another.
	// For an apt row it is the row's own repo (default the family).
	Repo         string            `yaml:"repo"`
	SnippetRepos map[string]string `yaml:"snippet_repos"`
	// Registry is which fixture registry of an oci row the assertions read:
	// "1" (the default), the Docker-Hub-like one behind the docker repo, or
	// "2", the private one behind the ghcr repo. Both serve every family.
	Registry string `yaml:"registry"`
	// MoveTag moves a tag of the row's family on its registry after the first
	// run, and invalidates the mirror's copy of it through the admin API:
	// the tag-freshness row of OCI spec §6.3.
	MoveTag *MoveTag `yaml:"move_tag"`

	// APTPreset is the preset of an apt row's repo: the harness gives each
	// apt row a repo of its own, Repo, with that preset and its URL pointed
	// at the row's family on the apt fixture, so that the guides name the
	// real host (apt spec §9.3) and the counters stay the row's own.
	APTPreset string `yaml:"apt_preset"`
	// APTTTL is that repo's ttl, 10m by default: fresh for the length of a
	// row. The push row sets 0s, so that the next update sees the push.
	APTTTL string `yaml:"apt_ttl"`
	// APTGeneration moves the row's family on the apt fixture to that
	// generation after the first run: an archive push (apt spec §9.3).
	APTGeneration string `yaml:"apt_generation"`

	// APKPreset, APKTTL and APKGeneration are the apk rows' counterparts
	// (apk spec §8.2): the preset of the row's own repo, pointed at the
	// row's family on the apk fixture (fixture.APKPrivate for a company
	// repository, which has none), its ttl (10m by default, 0s for the push
	// row), and the generation the family moves to after the first run.
	APKPreset     string `yaml:"apk_preset"`
	APKTTL        string `yaml:"apk_ttl"`
	APKGeneration string `yaml:"apk_generation"`

	// RPMPreset, RPMTTL and RPMGeneration are the rpm rows' counterparts
	// (rpm spec §8.2): the preset of the row's own repo, pointed at the
	// row's family on the rpm fixture (fixture.RPMPrivate for a company
	// repository, which has none), its ttl (10m by default, 0s for the push
	// row), and the generation the family moves to after the first run.
	RPMPreset     string `yaml:"rpm_preset"`
	RPMTTL        string `yaml:"rpm_ttl"`
	RPMGeneration string `yaml:"rpm_generation"`
	// RPMRepos are more repos of an rpm row, by name, each with the preset
	// it names, pointed at the row's family like the row's own: a row whose
	// guide installs from a distribution's repositories as well (the EPEL
	// row, whose epel-release comes from Rocky Linux's extras). snippet_repos
	// names the one a snippet is rendered for.
	RPMRepos map[string]string `yaml:"rpm_repos"`

	// Family is the fixture project family this row installs; it defaults to
	// the row's id, so that rows can run in parallel and still assert what
	// their own client made the fixture serve.
	Family string `yaml:"family"`
	// Upstream is which fixture holds the family: "public" (the default) or
	// "internal" (the pinned, Nexus-like one; for npm, the registry pinned to
	// the @km-internal scope).
	Upstream string `yaml:"upstream"`
	// Lockfile (npm) writes the family's package-lock.json beside its
	// package.json, with every resolved URL on registry.npmjs.org: the
	// lockfile a developer outside the network commits (npm spec §4.3).
	Lockfile bool `yaml:"lockfile"`
	// StopInternal stops the internal fixture after the first run: the
	// pinning test of spec §13.1 asserts that a warm install still succeeds
	// and that the public fixture is never asked for a pinned name.
	StopInternal bool `yaml:"stop_internal"`

	Runs   int     `yaml:"runs"` // how many times the script runs; default 1
	Setup  string  `yaml:"setup"`
	Script string  `yaml:"script"`
	Bases  []*Base `yaml:"bases"` // images a snippet names itself (FROM, a CI image)

	Build  Build  `yaml:"build"`
	CI     CI     `yaml:"ci"`
	Assert Assert `yaml:"assert"`
}

// Base is an image a snippet names in its own text. The matrix records its
// digest so that the bot that bumps digests sees it, and the harness checks
// that the snippet still names it: a guide whose image tag drifts away from
// the matrix is exactly what spec §2 refuses.
type Base struct {
	Ref    string `yaml:"ref"`
	Digest string `yaml:"digest"`
}

// MoveTag points <image>:<tag> of the row's family at what <to>, another tag
// of the same image, points at.
type MoveTag struct {
	Image string `yaml:"image"` // "app" or "base"
	Tag   string `yaml:"tag"`
	To    string `yaml:"to"`
}

// Build describes a "docker build" row.
type Build struct {
	Dockerfile string            `yaml:"dockerfile"` // the snippet id whose body is the Dockerfile
	Args       map[string]string `yaml:"args"`       // --build-arg, templated
	Context    map[string]string `yaml:"context"`    // extra files in the build context, templated
	RunAfter   string            `yaml:"run_after"`  // a command run in the built image
	// Secrets are the BuildKit secrets a token row's build is given, by id,
	// as the snippet's build command names them: "env" is the token itself,
	// --secret id=<id>,env=KISSMIRROR_TOKEN; anything else is a file's body,
	// templated, which the harness writes outside the context and passes as
	// --secret id=<id>,src=<file>.
	Secrets map[string]string `yaml:"secrets"`
	// OwnArgs are --build-arg values, templated, that the row passes for its
	// own fixture and the snippet does not publish, so checkBuildArgs leaves
	// them alone: the packages an apt row installs, which only the fixture
	// has.
	OwnArgs map[string]string `yaml:"own_args"`
	// AfterFrom are Dockerfile lines, templated, that the harness inserts
	// after the snippet's first FROM line and nowhere else: what an apt row
	// needs in the image before the snippet's own RUN, its sources file
	// naming the real host and the fixture's key. The snippet is otherwise
	// the Dockerfile as users read it.
	AfterFrom string `yaml:"after_from"`
}

// CI describes a CI snippet row.
type CI struct {
	Flavour string `yaml:"flavour"` // gitlab, github, jenkins
	Image   string `yaml:"image"`   // the image the snippet itself names
	// Secrets are the names under which the CI system holds the row's
	// token: a masked variable of GitLab, a secret of GitHub Actions, a
	// Secret text credential's id in Jenkins. The harness expands them
	// where the CI system would.
	Secrets []string `yaml:"secrets"`
}

// Assert is what must hold after the row ran.
type Assert struct {
	Exit           int      `yaml:"exit"`
	StdoutContains []string `yaml:"stdout_contains"`
	StdoutAbsent   []string `yaml:"stdout_absent"`
	// LastContains is what the last run alone must print: after a tag moved,
	// the new digest.
	LastContains []string       `yaml:"last_stdout_contains"`
	Fixture      Fixture        `yaml:"fixture"`
	Registry     RegistryAssert `yaml:"registry"`
	// Metrics are series of /_metrics that must hold a value once the row
	// ran: the rate-limit gauges of OCI spec §7.3.
	Metrics []MetricAssert `yaml:"metrics"`
}

// RegistryAssert is what an oci row made the fixture registries serve,
// counted over the row's own family only (its app, base and one-segment
// images), so that rows do not see each other's traffic.
type RegistryAssert struct {
	// RequestsFirstMin is the least number of requests the first run made the
	// row's registry answer: a cold pull really went upstream.
	RequestsFirstMin int `yaml:"requests_first_min"`
	// RequestsLast is how many the last run may make it answer, HEADs
	// included. Zero is the warm pull of acceptance criterion 1.
	RequestsLast *int `yaml:"requests_last"`
	// BlobRequestsPerLayer is how many times every blob the row's registry
	// served was downloaded from it, over the whole row: 1 is "one upstream
	// download per blob" (criteria 1 and 3).
	BlobRequestsPerLayer int `yaml:"blob_requests_per_layer"`
	// Platforms are the platform manifests the registry served, exactly:
	// "native" is the host's own. The mirror never picks a platform
	// (OCI spec §8), so no other one may have been asked for.
	Platforms []string `yaml:"platforms"`
	// IndexRequests is how many times an index of the family was downloaded,
	// by tag or by digest (criterion 5: once).
	IndexRequests *int `yaml:"index_requests"`
	// HeadRevalidations is how many HEADs of a tag the registry answered
	// (criterion 6: one per moved tag).
	HeadRevalidations *int `yaml:"head_revalidations"`
	// TokenRequests is how many tokens were issued per scope the row used
	// (OCI spec §7.1: one, then the cache).
	TokenRequests *int `yaml:"token_requests"`
	// CDNSawAuth is whether the blob CDN of registry 1 was ever sent an
	// Authorization header (OCI spec §7.2: never).
	CDNSawAuth *bool `yaml:"cdn_saw_auth"`
	// References is how many references `admin blobs` must report for every
	// blob the row's registry served, each stored once under blobs/
	// (criterion 4: two, through two repos).
	References int `yaml:"references"`
	// OtherRegistryBlobs is how many blobs of the family the other registry
	// served: zero when the store already held them (dedup, OCI spec §6.1).
	OtherRegistryBlobs *int `yaml:"other_registry_blobs"`
}

// MetricAssert is one series of /_metrics: the family and label fragments
// it must carry, and its value.
type MetricAssert struct {
	Name   string   `yaml:"name"`
	Labels []string `yaml:"labels"`
	Value  float64  `yaml:"value"`
}

// Fixture is what the upstream must have been asked, counted over the row's
// own projects only, so that rows do not see each other's traffic.
type Fixture struct {
	// WheelsFirstMin is the least number of distribution files the first run
	// must have made the fixture serve: a cold install really downloaded.
	WheelsFirstMin int `yaml:"wheels_first_min"`
	// WheelsLast is how many the last run may make it serve. Zero is the warm
	// install of acceptance criterion 1.
	WheelsLast *int `yaml:"wheels_last"`
	// MetadataMin is the least number of PEP 658 .metadata documents the
	// fixture must have served: the client used them.
	MetadataMin int `yaml:"metadata_min"`
	PagesMin    int `yaml:"pages_min"`

	// The npm rows' counterparts, over the row's own packages (npm spec
	// §9.2): the tarballs the first run made the registry serve, the
	// tarballs the last run may make it serve (zero is "hits only"), the
	// documents it served in all, and the documents the last run may make
	// it serve (zero is criterion 4: npm view and dist-tag ls answered from
	// the cache).
	TarballsFirstMin int  `yaml:"tarballs_first_min"`
	TarballsLast     *int `yaml:"tarballs_last"`
	DocumentsMin     int  `yaml:"documents_min"`
	DocumentsLast    *int `yaml:"documents_last"`

	// The apt rows' keys, counted over the row's family on the apt fixture:
	// apt_packages_min, apt_packages_last, apt_package_repeats_max and
	// apt_indexes_min.
	fixture.APTExpect `yaml:",inline"`

	// The apk rows' keys, counted over the row's family on the apk fixture:
	// apk_packages_min, apk_packages_last, apk_package_repeats_max,
	// apk_indexes_min and apk_indexes_last.
	fixture.APKExpect `yaml:",inline"`

	// The rpm rows' keys, counted over the row's family on the rpm fixture:
	// rpm_packages_min, rpm_packages_last, rpm_package_repeats_max,
	// rpm_repomd_min, rpm_repomd_last, rpm_index_repeats_max,
	// rpm_signatures_min and rpm_others_min.
	fixture.RPMExpect `yaml:",inline"`
}

func loadMatrix(path string) (*Matrix, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	var m Matrix
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, r := range m.Rows {
		if err := r.normalise(); err != nil {
			return nil, fmt.Errorf("%s: row %q: %w", path, r.ID, err)
		}
		if seen[r.ID] {
			return nil, fmt.Errorf("%s: duplicate row id %q", path, r.ID)
		}
		seen[r.ID] = true
	}
	return &m, nil
}

func (r *Row) normalise() error {
	if r.ID == "" || r.Image == "" || r.Digest == "" {
		return fmt.Errorf("id, image and digest are required")
	}
	if !strings.HasPrefix(r.Digest, "sha256:") {
		return fmt.Errorf("digest %q is not a sha256 digest", r.Digest)
	}
	if r.Kind == "" {
		r.Kind = "run"
	}
	if r.Tier == "" {
		r.Tier = "full"
	}
	if r.Runs == 0 {
		r.Runs = 1
	}
	if r.Family == "" {
		r.Family = r.ID
	}
	if r.Upstream == "" {
		r.Upstream = "public"
	}
	if r.Entrypoint == "" {
		r.Entrypoint = "/bin/sh"
	}
	switch r.Kind {
	case "run", "build", "ci":
	default:
		return fmt.Errorf("kind %q is not run, build or ci", r.Kind)
	}
	switch r.Auth {
	case "", "token", "revoked":
	default:
		return fmt.Errorf("auth %q is not token or revoked", r.Auth)
	}
	if r.Auth == "" && (len(r.Build.Secrets) > 0 || len(r.CI.Secrets) > 0) {
		return fmt.Errorf("build.secrets and ci.secrets hold a token: the row needs auth")
	}
	if r.Auth == "revoked" && (r.Runs > 1 || r.StopInternal) {
		return fmt.Errorf("a row with a revoked token runs once, on its own")
	}
	switch {
	case r.Probe == "":
	case r.Probe != "mixed":
		return fmt.Errorf("probe %q is not mixed", r.Probe)
	case r.Auth != "token" || r.Format != "oci":
		return fmt.Errorf("probe: mixed is for oci rows with auth: token")
	}
	switch r.Tier {
	case "quick", "full", "edge":
	default:
		return fmt.Errorf("tier %q is not quick, full or edge", r.Tier)
	}
	if r.Tier == "quick" && r.Network != "" {
		return fmt.Errorf("a row that needs the network at run time cannot be quick")
	}
	if r.Tier == "quick" && r.Edge {
		return fmt.Errorf("the edge column cannot be quick")
	}
	if r.Lockfile && r.Format != "npm" {
		return fmt.Errorf("lockfile is for npm rows")
	}
	switch r.Upstream {
	case "public", "internal":
	default:
		return fmt.Errorf("upstream %q is not public or internal", r.Upstream)
	}
	switch r.Arch {
	case "", "amd64", "arm64":
	default:
		return fmt.Errorf("arch %q is not amd64 or arm64", r.Arch)
	}
	if r.Format != "apt" && (r.APTPreset != "" || r.APTTTL != "" || r.APTGeneration != "") {
		return fmt.Errorf("apt_preset, apt_ttl and apt_generation are for apt rows")
	}
	if r.Format == "apt" {
		return r.normaliseAPT()
	}
	if r.Format != "apk" && (r.APKPreset != "" || r.APKTTL != "" || r.APKGeneration != "") {
		return fmt.Errorf("apk_preset, apk_ttl and apk_generation are for apk rows")
	}
	if r.Format == "apk" {
		return r.normaliseAPK()
	}
	if r.Format != "rpm" && (r.RPMPreset != "" || r.RPMTTL != "" || r.RPMGeneration != "") {
		return fmt.Errorf("rpm_preset, rpm_ttl and rpm_generation are for rpm rows")
	}
	if r.Format != "rpm" && len(r.RPMRepos) > 0 {
		return fmt.Errorf("rpm_repos is for rpm rows")
	}
	if r.Format == "rpm" {
		return r.normaliseRPM()
	}
	if r.Format != "oci" {
		if r.Repo != "" || r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
			return fmt.Errorf("repo, registry, snippet_repos and move_tag are for oci rows")
		}
		return nil
	}
	// The family is an image name's first segment on both registries.
	if !familyRE.MatchString(r.Family) {
		return fmt.Errorf("family %q is not an image name segment", r.Family)
	}
	if r.Repo == "" {
		r.Repo = "docker"
	}
	if r.Registry == "" {
		r.Registry = "1"
	}
	if r.Registry != "1" && r.Registry != "2" {
		return fmt.Errorf("registry %q is not 1 or 2", r.Registry)
	}
	for s := range r.SnippetRepos {
		if !slices.Contains(r.Snippets, s) {
			return fmt.Errorf("snippet_repos names %q, which the row does not run", s)
		}
	}
	return nil
}

// familyRE is one segment of an image name (OCI spec §4.2).
var familyRE = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*$`)

// snippetEnv splits a snippet of the row into its guide environment and its
// identifier: "<env>/<id>" names another guide, a bare id the row's own.
func (r *Row) snippetEnv(s string) (env, id string) {
	if env, id, ok := strings.Cut(s, "/"); ok {
		return env, id
	}
	return r.GuideEnv, s
}

// snippetRepo is the repo a snippet of an oci row is rendered for.
func (r *Row) snippetRepo(s string) string {
	if repo := r.SnippetRepos[s]; repo != "" {
		return repo
	}
	return r.Repo
}

// Ref is the image as docker must be asked for it: pinned by digest, with the
// tag kept in the matrix's comment for the humans and the bot.
func (r *Row) Ref() string { return r.Image + "@" + r.Digest }

// TagRef is the image as its tag names it, which is what a snippet writes in
// a FROM line.
func (r *Row) TagRef() string { return r.Image + ":" + r.Tag }
```

Replace `test/e2e/oci_test.go`:

```go
//go:build e2e

package e2e

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The oci rows of OCI spec §10. What a client made KissMirror ask the fixture
// registries is counted over the row's own family (its app, base and
// one-segment images), and what the store holds is read through the admin
// API, the way an operator reads it with `kissmirror admin blobs`.

// hostFor is how a row's container reaches the instance, and the arguments
// that make it so (ruling 7). A row that starts a daemon of its own inside
// its container is never on the host's network, even on Linux: a dockerd
// that shares the host's network namespace would take over the host's own
// bridge and firewall rules. It reaches the instance through the host
// gateway instead, which is what every row does on macOS.
func (in *instance) hostFor(r *Row) (string, []string) {
	if runtime.GOOS == "linux" && r.Privileged {
		_, port, _ := net.SplitHostPort(in.addr)
		return "http://host.docker.internal:" + port, []string{"--add-host=host.docker.internal:host-gateway"}
	}
	return in.host, in.netArgs
}

// nativePlatform is the host's own platform, which is what a client pulls
// when it is not told otherwise; otherPlatform is the other one every
// fixture image carries.
func nativePlatform() string { return "linux/" + runtime.GOARCH }

func otherPlatform() string {
	for _, p := range fixture.Platforms {
		if p != nativePlatform() {
			return p
		}
	}
	return ""
}

// snapshotter is a fixture whose requests a row counts.
type snapshotter interface{ Snapshot() fixture.Counts }

// countsFor is the fixture a row's assertions are counted on.
func (in *instance) countsFor(r *Row) snapshotter {
	switch r.Format {
	case "oci":
		return in.registries[r.Registry]
	case "npm":
		return in.npmFor(r)
	case "apt":
		return in.apt
	case "apk":
		return in.apk
	case "rpm":
		return in.rpm
	}
	return in.fixtureFor(r)
}

// otherRegistry is the registry an oci row's assertions are not about.
func (in *instance) otherRegistry(r *Row) *fixture.Registry {
	if r.Registry == "1" {
		return in.registries["2"]
	}
	return in.registries["1"]
}

// moveTag is the tag-freshness step of OCI spec §6.3: the registry points
// the tag at another index, and the mirror's copy of the tag is invalidated
// through the admin API so that the next pull revalidates it now rather than
// at the end of its ttl.
func (in *instance) moveTag(t *testing.T, r *Row) {
	t.Helper()
	reg := in.registries[r.Registry]
	name := r.Family + "/" + r.MoveTag.Image
	to := reg.Image(name, r.MoveTag.To)
	if to == nil {
		t.Fatalf("row %s: the registry has no %s:%s to move %s to", r.ID, name, r.MoveTag.To, r.MoveTag.Tag)
	}
	if err := reg.MoveTag(name, r.MoveTag.Tag, to.Index.Digest); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The tag object's key: tags/<name>/-/<tag>, the "-" keeping a longer
	// image name from ever colliding with a tag's file (OCI spec §6.3, as
	// the Plan E fix wave amends it).
	res, err := admin.New(in.admin).Invalidate(ctx, admin.InvalidateRequest{
		Repo: registryRepos[r.Registry], Glob: "tags/" + name + "/-/" + r.MoveTag.Tag,
	}, true)
	if err != nil {
		t.Fatalf("invalidating %s:%s: %v", name, r.MoveTag.Tag, err)
	}
	if res.Invalidated != 1 {
		t.Fatalf("invalidating %s:%s touched %d objects, want the one tag", name, r.MoveTag.Tag, res.Invalidated)
	}
	t.Logf("moved %s:%s to %s and invalidated the mirror's tag", name, r.MoveTag.Tag, to.Index.Digest)
}

// family is what one registry serves of a row's family, indexed for the
// assertions.
type family struct {
	names     []string          // app, base, the one-segment and the docker/ images, as served
	platforms map[string]string // platform manifest digest -> os/arch
	indexes   map[string]bool   // index digests
	sizes     map[string]int    // blob digest -> size
}

func familyOf(reg *fixture.Registry, f string) family {
	fam := family{
		names:     []string{fixture.AppName(f), fixture.BaseName(f), reg.SingleName(f), fixture.DockerNamespaceName(f)},
		platforms: map[string]string{}, indexes: map[string]bool{}, sizes: map[string]int{},
	}
	for _, name := range fam.names {
		for _, tag := range []string{"latest", "1.0", "2.0"} {
			im := reg.Image(name, tag)
			if im == nil {
				continue
			}
			fam.indexes[im.Index.Digest] = true
			for _, p := range im.Platforms {
				fam.platforms[p.Manifest.Digest] = p.Platform
				for _, b := range p.Blobs() {
					fam.sizes[b.Digest] = len(b.Bytes)
				}
			}
		}
	}
	return fam
}

// route splits a count's key into its method and the name, kind and
// reference of a distribution path of the family; ok is false for a key
// that is not one (a refusal, a token, another family).
func (fam family) route(key string) (method, name, kind, ref string, ok bool) {
	method = http.MethodGet
	if rest, found := strings.CutPrefix(key, "HEAD "); found {
		method, key = http.MethodHead, rest
	}
	for _, n := range fam.names {
		rest, found := strings.CutPrefix(key, "/v2/"+n+"/")
		if !found {
			continue
		}
		kind, ref, _ = strings.Cut(rest, "/")
		// The one-segment name is a prefix of two others ("f/" of
		// "f/app/…"): the kind is what tells them apart.
		switch kind {
		case "manifests", "blobs", "tags":
			return method, n, kind, ref, true
		}
	}
	return "", "", "", "", false
}

// requests is how many requests of the family a registry answered, HEADs
// included and refusals for want of a token not.
func (fam family) requests(c fixture.Counts) int {
	n := 0
	for k, v := range c {
		if _, _, _, _, ok := fam.route(k); ok {
			n += v
		}
	}
	return n
}

// blobGets is how many times each blob of the family was downloaded.
func (fam family) blobGets(c fixture.Counts) map[string]int {
	out := map[string]int{}
	for k, v := range c {
		if method, _, kind, ref, ok := fam.route(k); ok && method == http.MethodGet && kind == "blobs" {
			out[ref] += v
		}
	}
	return out
}

// usedNames are the family's names the registry answered anything for.
func (fam family) usedNames(c fixture.Counts) []string {
	seen := map[string]bool{}
	for k := range c {
		if _, name, _, _, ok := fam.route(k); ok {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// assertRegistry checks what an oci row made the fixture registries serve
// and what the store holds afterwards.
func (in *instance) assertRegistry(t *testing.T, r *Row, first, last, total, otherTotal fixture.Counts) {
	t.Helper()
	a := r.Assert.Registry
	reg := in.registries[r.Registry]
	fam := familyOf(reg, r.Family)

	if n := fam.requests(first); n < a.RequestsFirstMin {
		t.Errorf("the first run made registry %s answer %d requests of the family, want at least %d (%v)",
			r.Registry, n, a.RequestsFirstMin, first.Paths())
	}
	if a.RequestsLast != nil {
		if n := fam.requests(last); n != *a.RequestsLast {
			t.Errorf("the last run made registry %s answer %d requests of the family, want %d (%v)",
				r.Registry, n, *a.RequestsLast, last.Paths())
		}
	}
	gets := fam.blobGets(total)
	if a.BlobRequestsPerLayer > 0 {
		if len(gets) == 0 {
			t.Errorf("registry %s served no blob of the family at all (%v)", r.Registry, total.Paths())
		}
		for d, n := range gets {
			if n != a.BlobRequestsPerLayer {
				t.Errorf("blob %s was downloaded %d times from registry %s, want %d", d, n, r.Registry, a.BlobRequestsPerLayer)
			}
		}
	}

	// Platform manifests are counted per name: the same bytes under two
	// names are two objects of the mirror, each downloaded once.
	type manifestRef struct{ name, digest string }
	manifests, indexes, heads := map[manifestRef]int{}, 0, 0
	for k, v := range total {
		method, name, kind, ref, ok := fam.route(k)
		if !ok || kind != "manifests" {
			continue
		}
		byDigest := strings.HasPrefix(ref, "sha256:")
		switch {
		case method == http.MethodHead && !byDigest:
			heads += v
		case method != http.MethodGet:
		case !byDigest || fam.indexes[ref]:
			indexes += v
		default:
			manifests[manifestRef{name, ref}] += v
		}
	}
	if len(a.Platforms) > 0 {
		want := make([]string, 0, len(a.Platforms))
		for _, p := range a.Platforms {
			switch p {
			case "native":
				p = nativePlatform()
			case "other":
				p = otherPlatform()
			}
			want = append(want, p)
		}
		var got []string
		for m, n := range manifests {
			p := fam.platforms[m.digest]
			if !slices.Contains(got, p) {
				got = append(got, p)
			}
			if n != 1 {
				t.Errorf("the %s manifest %s@%s was downloaded %d times, want once: it is immutable", p, m.name, m.digest, n)
			}
		}
		sort.Strings(want)
		sort.Strings(got)
		if !slices.Equal(got, want) {
			t.Errorf("registry %s served the platform manifests of %v, want exactly %v: the mirror never picks a platform",
				r.Registry, got, want)
		}
	}
	if a.IndexRequests != nil && indexes != *a.IndexRequests {
		t.Errorf("an index of the family was downloaded %d times, want %d (%v)", indexes, *a.IndexRequests, total.Paths())
	}
	if a.HeadRevalidations != nil && heads != *a.HeadRevalidations {
		t.Errorf("registry %s answered %d HEADs of a tag, want %d (%v)", r.Registry, heads, *a.HeadRevalidations, total.Paths())
	}
	if a.TokenRequests != nil {
		for _, name := range fam.usedNames(total) {
			if n := total[fixture.TokenKey(fixture.Scope(name))]; n != *a.TokenRequests {
				t.Errorf("the token realm issued %d tokens for %s, want %d: tokens are cached per scope",
					n, fixture.Scope(name), *a.TokenRequests)
			}
		}
	}
	if a.CDNSawAuth != nil {
		if got := in.registries["1"].CDNSawAuth(); got != *a.CDNSawAuth {
			t.Errorf("the blob CDN saw an Authorization header: %v, want %v", got, *a.CDNSawAuth)
		}
	}
	if a.OtherRegistryBlobs != nil {
		other := familyOf(in.otherRegistry(r), r.Family)
		n := 0
		for _, v := range other.blobGets(otherTotal) {
			n += v
		}
		if n != *a.OtherRegistryBlobs {
			t.Errorf("the other registry served %d blobs of the family, want %d (%v)", n, *a.OtherRegistryBlobs, otherTotal.Paths())
		}
	}
	if a.References > 0 {
		in.assertReferences(t, gets, fam.sizes, a.References)
	}
}

// assertReferences reads `admin blobs` until every blob the row downloaded
// has the references it should: the index is written behind the requests,
// so the answer is waited for rather than read once. Each blob is also one
// file of the shared tree, of its own size (OCI spec §6.1).
func (in *instance) assertReferences(t *testing.T, downloaded map[string]int, sizes map[string]int, want int) {
	t.Helper()
	var got map[string]admin.Blob
	deadline := time.Now().Add(30 * time.Second)
	for {
		got = in.adminBlobs(t)
		ready := true
		for d := range downloaded {
			if got[strings.TrimPrefix(d, "sha256:")].References != int64(want) {
				ready = false
			}
		}
		if ready || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	for d := range downloaded {
		hex := strings.TrimPrefix(d, "sha256:")
		b, ok := got[hex]
		switch {
		case !ok:
			t.Errorf("admin blobs does not list %s", hex)
		case b.References != int64(want):
			t.Errorf("admin blobs gives %s %d references, want %d", hex, b.References, want)
		}
		fi, err := os.Stat(filepath.Join(in.data, "blobs", "sha256", hex))
		switch {
		case err != nil:
			t.Errorf("blob %s is not in the shared tree: %v", hex, err)
		case fi.Size() != int64(sizes[d]):
			t.Errorf("blob %s is %d bytes in the shared tree, the registry served %d", hex, fi.Size(), sizes[d])
		}
	}
}

// adminBlobs is every page of `admin blobs`, by digest.
func (in *instance) adminBlobs(t *testing.T) map[string]admin.Blob {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c := admin.New(in.admin)
	out := map[string]admin.Blob{}
	after := ""
	for {
		res, err := c.Blobs(ctx, after, 1000, false)
		var ae *admin.Error
		if errors.As(err, &ae) && ae.NotReady() {
			// The index is still being filled; the walk answers meanwhile.
			res, err = c.Blobs(ctx, after, 1000, true)
		}
		if err != nil {
			t.Fatalf("admin blobs: %v", err)
		}
		for _, b := range res.Blobs {
			out[b.Hex] = b
			after = b.Hex
		}
		if len(res.Blobs) < 1000 {
			return out
		}
	}
}

// assertMetrics checks the /_metrics series a row names.
func (in *instance) assertMetrics(t *testing.T, r *Row) {
	t.Helper()
	if len(r.Assert.Metrics) == 0 {
		return
	}
	req, err := http.NewRequest(http.MethodGet, "http://"+in.addr+"/_metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	if in.token != "" {
		// The closed instance's metrics need a token that reads `*` (auth
		// spec §6.5), which the matrix's is.
		req.Header.Set("Authorization", "Bearer "+in.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range r.Assert.Metrics {
		var matched []string
		sum := 0.0
		for _, line := range strings.Split(string(body), "\n") {
			series, value, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok || strings.HasPrefix(series, "#") ||
				(series != want.Name && !strings.HasPrefix(series, want.Name+"{")) {
				continue
			}
			if !containsAll(series, want.Labels) {
				continue
			}
			v, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			if err != nil {
				continue
			}
			matched = append(matched, series)
			sum += v
		}
		if len(matched) == 0 {
			t.Errorf("/_metrics has no series %s with %v", want.Name, want.Labels)
			continue
		}
		if sum != want.Value {
			t.Errorf("%v = %g, want %g", matched, sum, want.Value)
		}
	}
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
```

Replace `test/e2e/rows_test.go`:

```go
//go:build e2e

package e2e

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// workDir is where a row's snippets, its requirements files and its downloads
// live inside the container. It is under /tmp because several of the images
// run as a user who owns nothing else.
const workDir = "/tmp/km"

// vars is what a row's script and build arguments are rendered with: the
// instance as the container sees it, and the row's own projects.
type vars struct {
	Host     string // scheme://host:port
	HostPort string // host:port
	Hostname string // host, without the port: what pip trusts
	Index    string // the pypi index-url
	RawBase  string // scheme://host:port/raw
	Example  string // the path every raw guide downloads
	Large    string // the raw path with a few megabytes behind it
	LargeLen int

	Family                  string
	App, Lib, Core          string
	AppMod, LibMod, CoreMod string
	AppVersion              string
	Work                    string

	// The oci rows' images, as their registry names them: <family>/app,
	// <family>/base, the one-segment <family> and docker/<family>, with
	// the latter's index digest; the digest app:latest has when the row
	// starts and the one a moved tag points at; the host's own platform and
	// the other one of the two every image carries.
	Image, BaseImage, SingleImage   string
	NamespaceImage, NamespaceDigest string
	IndexDigest, MovedDigest        string
	Platform, OtherPlatform         string
	// PortHostPort is the docker repo's own listener (OCI spec §4.4) as
	// the container reaches it, host:port.
	PortHostPort string

	// The npm rows' registry, the repo's URL with its slash as the guides
	// write it, and the row's packages (npm spec §9.2): the app, the
	// library it depends on, the core and the scoped util below that, the
	// app's newest version, and the project a row installs them into.
	Registry                         string
	NPMApp, NPMLib, NPMCore, NPMUtil string
	NPMAppVersion                    string
	PackageJSON, Lockfile            string

	// The apt rows': the fixture archive's public key, ASCII-armored (a
	// build row puts it in its context), where the prelude of a run row
	// puts it, and the row's repo as a client names it.
	APTKey, APTKeyFile, Mirror string

	// The apk rows': the fixture's public key, PEM (a build row puts it in
	// its context), and where the prelude of a run row puts it; Mirror is
	// the row's repo as for an apt row.
	APKKey, APKKeyFile string

	// The rpm rows': the fixture's public key, ASCII-armored (a build row
	// puts it in its context), and where the prelude of a run row puts it;
	// Mirror is the row's repo as for an apt row.
	RPMKey, RPMKeyFile string

	// Token is the secret of a row with `auth:` (auth spec §12.1), "" for
	// the others: what a build row's secret file holds.
	Token string
}

func (in *instance) varsFor(r *Row) vars {
	host, _ := in.hostFor(r)
	hostPort := strings.TrimPrefix(host, "http://")
	app, lib, core := r.Family+"-app", r.Family+"-lib", r.Family+"-core"
	hostname, _, _ := net.SplitHostPort(hostPort)
	v := vars{
		Host: host, HostPort: hostPort, Hostname: hostname,
		Index:    in.host + "/pypi/simple/",
		RawBase:  in.host + "/raw",
		Example:  fixture.RawExamplePath,
		Large:    fixture.RawLargePath,
		LargeLen: len(in.public.Blob(fixture.RawLargePath)),
		Family:   r.Family,
		App:      app, Lib: lib, Core: core,
		AppMod: mod(app), LibMod: mod(lib), CoreMod: mod(core),
		Work:  workDir,
		Token: in.secretFor(r),
	}
	if r.Format == "npm" {
		reg, n := in.npmFor(r), npmNames(r)
		v.Registry = host + "/npm/"
		v.NPMApp, v.NPMLib, v.NPMCore, v.NPMUtil = n.App, n.Lib, n.Core, n.Util
		v.NPMAppVersion = reg.Package(n.App).Latest().Version
		v.PackageJSON, v.Lockfile = reg.PackageJSON(r.Family), reg.Lockfile(r.Family)
		return v
	}
	if r.Format == "apt" {
		v.APTKey, v.APTKeyFile, v.Mirror = string(fixture.APTKey()), aptKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "apk" {
		v.APKKey, v.APKKeyFile, v.Mirror = string(fixture.APKKey()), apkKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "rpm" {
		v.RPMKey, v.RPMKeyFile, v.Mirror = string(fixture.RPMKey()), rpmKeyFile, host+"/"+r.Repo
		return v
	}
	if r.Format == "oci" {
		reg := in.registries[r.Registry]
		v.Image, v.BaseImage, v.SingleImage = fixture.AppName(r.Family), fixture.BaseName(r.Family), r.Family
		v.NamespaceImage = fixture.DockerNamespaceName(r.Family)
		v.NamespaceDigest = reg.Image(v.NamespaceImage, "latest").Index.Digest
		v.IndexDigest = reg.Image(v.Image, "latest").Index.Digest
		if r.MoveTag != nil {
			v.MovedDigest = reg.Image(r.Family+"/"+r.MoveTag.Image, r.MoveTag.To).Index.Digest
		}
		v.Platform, v.OtherPlatform = nativePlatform(), otherPlatform()
		v.PortHostPort = net.JoinHostPort(hostname, in.repoPort)
		return v
	}
	if p := in.fixtureFor(r).Project(app); p != nil {
		v.AppVersion = p.Dists[len(p.Dists)-1].Version
	}
	return v
}

func mod(project string) string { return strings.ReplaceAll(project, "-", "_") }

// render is how a row's own text reaches the container: the same templating
// the guides use, with the instance's values.
func render(t *testing.T, what, body string, v vars) string {
	t.Helper()
	tmpl, err := template.New(what).Option("missingkey=error").Parse(body)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	var b strings.Builder
	if err := tmpl.Execute(&b, v); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return b.String()
}

// snippets renders the row's snippets exactly as the instance publishes them
// (spec §2: what is documented is what is tested).
func (in *instance) snippets(t *testing.T, r *Row) map[string]guides.Snippet {
	t.Helper()
	host, _ := in.hostFor(r)
	out := map[string]guides.Snippet{}
	for _, s := range r.Snippets {
		env, id := r.snippetEnv(s)
		snip, err := in.reg.Snippet(env, id, in.dataFor(r, host, in.repoFor(t, r, s)))
		if err != nil {
			t.Fatalf("snippet %s/%s: %v", env, id, err)
		}
		out[s] = snip
	}
	return out
}

// dataFor is what a row's guides are rendered with: the instance as the
// container reaches it and, for a row with `auth:`, its token, as the token
// creation page renders the "with a token" snippets (auth spec §11). The
// anonymous snippets never read it.
func (in *instance) dataFor(r *Row, host string, repo *config.Repo) guides.Data {
	d := guides.DataForHost(host, repo, "docker")
	d.Token = in.secretFor(r)
	return d
}

// repoFor is the repo a snippet of a row is rendered for: the one of its
// format, for an oci row the one it names, for an apt row its own.
func (in *instance) repoFor(t *testing.T, r *Row, snippet string) *config.Repo {
	t.Helper()
	repo := in.repo[r.Format]
	switch r.Format {
	case "oci":
		repo = in.byName[r.snippetRepo(snippet)]
	case "apt":
		repo = in.byName[r.Repo]
	case "apk":
		repo = in.byName[r.Repo]
	case "rpm":
		repo = in.byName[r.snippetRepo(snippet)]
	}
	if repo == nil {
		t.Fatalf("row %s: no repo for snippet %q in the configuration", r.ID, snippet)
	}
	return repo
}

// checkBlock is the guide's "how to check that traffic goes through
// KissMirror" (§11.7). The raw guides write it as shell, so a row can run it.
func (in *instance) checkBlock(t *testing.T, r *Row) string {
	t.Helper()
	host, _ := in.hostFor(r)
	g, err := in.reg.Render(r.Format, r.GuideEnv, in.dataFor(r, host, in.repoFor(t, r, "")))
	if err != nil {
		t.Fatalf("guide %s/%s: %v", r.Format, r.GuideEnv, err)
	}
	return g.Check
}

// prelude writes into the container everything the row's script expects: the
// snippet bodies under their identifiers, a requirements file, and the
// hash-pinned requirements of the --require-hashes case. Snippets go in
// through a quoted here-document, so the shell never expands a $ that belongs
// to the snippet.
func (in *instance) prelude(t *testing.T, r *Row, v vars, snips map[string]guides.Snippet) string {
	t.Helper()
	var b strings.Builder
	b.WriteString("set -e\n")
	fmt.Fprintf(&b, "mkdir -p %s/snippets\ncd %s\n", workDir, workDir)
	for _, s := range r.Snippets {
		heredoc(&b, workDir+"/snippets/"+snippetFile(r, s), snips[s].Body+"\n")
	}
	if r.Check {
		heredoc(&b, workDir+"/snippets/check.sh", in.checkBlock(t, r)+"\n")
	}
	if r.Format == "pypi" {
		heredoc(&b, workDir+"/requirements.txt", v.App+"\n")
		heredoc(&b, workDir+"/requirements-hashes.txt", in.hashedRequirements(t, r, v))
	}
	if r.Format == "npm" {
		heredoc(&b, workDir+"/package.json", v.PackageJSON)
		if r.Lockfile {
			heredoc(&b, workDir+"/package-lock.json", v.Lockfile)
		}
	}
	if r.Format == "apt" {
		aptPrelude(&b)
	}
	if r.Format == "apk" {
		apkPrelude(&b)
	}
	if r.Format == "rpm" {
		rpmPrelude(&b)
	}
	for s, where := range r.Place {
		if _, ok := snips[s]; !ok {
			t.Fatalf("row %s places snippet %q, which it does not run", r.ID, s)
		}
		fmt.Fprintf(&b, "mkdir -p \"$(dirname %s)\"\ncp %s/snippets/%s %s\n", where, workDir, snippetFile(r, s), where)
	}
	if r.Setup != "" {
		b.WriteString(render(t, r.ID+".setup", r.Setup, v) + "\n")
	}
	return b.String()
}

// snippetFile is the name a snippet's body is written under in the
// container: its identifier, without the environment a row may prefix it
// with.
func snippetFile(r *Row, s string) string {
	_, id := r.snippetEnv(s)
	return id
}

// hashedRequirements pins every project of the row's family to a version and
// a sha256, which is what `pip install --require-hashes` demands: the whole
// graph, transitively, or it refuses to install anything.
func (in *instance) hashedRequirements(t *testing.T, r *Row, v vars) string {
	t.Helper()
	u := in.fixtureFor(r)
	var b strings.Builder
	for _, name := range []string{v.App, v.Lib, v.Core} {
		p := u.Project(name)
		if p == nil {
			t.Fatalf("the fixture has no project %q", name)
		}
		d := p.Dists[len(p.Dists)-1]
		fmt.Fprintf(&b, "%s==%s \\\n    --hash=sha256:%s\n", d.Project, d.Version, d.SHA256)
	}
	return b.String()
}

// heredoc writes a file whose content is taken literally.
func heredoc(b *strings.Builder, path, body string) {
	fmt.Fprintf(b, "cat > %s <<'KM_EOF_%d'\n%sKM_EOF_%d\n", path, len(body), body, len(body))
}

// projects are the fixture paths a row's assertions are counted over: its own
// three projects and nothing else, so that rows can run in parallel.
func (v vars) pagePaths() []string {
	return []string{fixture.PagePath(v.App), fixture.PagePath(v.Lib), fixture.PagePath(v.Core)}
}

func (v vars) packagePrefixes() []string {
	return []string{fixture.PackagePrefix(v.App), fixture.PackagePrefix(v.Lib), fixture.PackagePrefix(v.Core)}
}

func (v vars) wheels(c fixture.Counts) int {
	return c.Matching(func(p string) bool {
		return v.underPackages(p) && !strings.HasSuffix(p, ".metadata")
	})
}

func (v vars) metadata(c fixture.Counts) int {
	return c.Matching(func(p string) bool {
		return v.underPackages(p) && strings.HasSuffix(p, ".metadata")
	})
}

func (v vars) pages(c fixture.Counts) int {
	n := 0
	for _, p := range v.pagePaths() {
		n += c[p]
	}
	return n
}

func (v vars) underPackages(p string) bool {
	for _, prefix := range v.packagePrefixes() {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// assertFixture checks what the client made KissMirror ask the upstream: a
// cold install downloads, a warm one does not (acceptance criterion 1), and
// PEP 658 metadata is used where it is advertised.
func assertFixture(t *testing.T, r *Row, v vars, first, last, total fixture.Counts) {
	t.Helper()
	f := r.Assert.Fixture
	if n := v.wheels(first); n < f.WheelsFirstMin {
		t.Errorf("the first run made the fixture serve %d distribution files, want at least %d (%v)",
			n, f.WheelsFirstMin, first.Paths())
	}
	if f.WheelsLast != nil {
		if n := v.wheels(last); n != *f.WheelsLast {
			t.Errorf("the last run made the fixture serve %d distribution files, want %d (%v)",
				n, *f.WheelsLast, last.Paths())
		}
	}
	if n := v.metadata(total); n < f.MetadataMin {
		t.Errorf("the fixture served %d PEP 658 .metadata documents, want at least %d (%v)",
			n, f.MetadataMin, total.Paths())
	}
	if n := v.pages(total); n < f.PagesMin {
		t.Errorf("the fixture served %d project pages, want at least %d (%v)", n, f.PagesMin, total.Paths())
	}
}
```

Create `test/live/rpm_test.go`:

```go
//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The rpm case of the live suite (rpm spec §9): a real dnf install of a
// small package through each of the thirteen rpm catalogue entries, with the
// real keys, and no package download redirected to a host outside the
// preset's file_hosts (§5.1: no preset has any, and this is where a host
// that starts redirecting shows).
//
// The repos are catalogue entries that exist only when a configuration lists
// them, so this case runs the binary with a configuration of its own, the
// thirteen listed by their bare names, on ports of its own. The images are
// the matrix's rows, run as they are published: the guide's snippets, as the
// instance serves them at /_guides/<repo>/<env>, are what point dnf at the
// mirror, so an image whose repository files the guide does not rewrite
// fails here, with the repo holding nothing. A distribution case keeps the
// image's own sections and installs a package from its base repository; the
// EPEL case rewrites Rocky Linux's too, since epel-release comes from Rocky
// Linux's extras through the mirror, and an EPEL package may need one of the
// base repository's; a third-party case downloads the smallest
// package its repository lists, with dnf, through the mirror, and verifies
// it with the key the guide names.

// rpmLiveRepos are the repos of rpm spec §5.1, each with its preset.
var rpmLiveRepos = []struct{ repo, preset string }{
	{"rocky", "dl.rockylinux.org"},
	{"almalinux", "repo.almalinux.org"},
	{"centos-stream", "mirror.stream.centos.org"},
	{"fedora", "dl.fedoraproject.org"},
	{"epel", "dl.fedoraproject.org-epel"},
	{"oracle", "yum.oracle.com"},
	{"ubi", "cdn-ubi.redhat.com"},
	{"amazonlinux", "cdn.amazonlinux.com"},
	{"docker-ce-rpm", "download.docker.com-rpm"},
	{"microsoft-rpm", "packages.microsoft.com-rpm"},
	{"postgresql-rpm", "download.postgresql.org"},
	{"nodesource-rpm", "rpm.nodesource.com"},
	{"hashicorp", "rpm.releases.hashicorp.com"},
}

// rpmCase is one container: the matrix row whose image it runs, the guide
// snippets it runs (each rendered for its own repo, as <repo>/<env>/<id>),
// what runs before and after them, and the repos it reaches, with whether
// each must hold a package file afterwards.
type rpmCase struct {
	name, row string
	snippets  []string
	before    string
	after     string
	repos     map[string]bool
}

// rpmInstall is the end of a distribution case: a small package from the
// base repository, installed and run.
func rpmInstall(pkg, run string) string {
	return "dnf -y install " + pkg + "\n" + run + "\n"
}

// rpmSmallest is the end of a third-party case: the smallest package the
// repository file the guide added lists, downloaded by dnf through the
// mirror (its dependencies from the image's own sections, which the case
// keeps) and verified by rpm against the keys the file names, fetched
// through the mirror as dnf fetched them. The package is one of the
// machine's architecture or noarch: Microsoft's repository lists every
// architecture in one. The case's image is dnf 4, whose
// repoquery knows %{size}; rpmBefore, run before the snippet, is how the
// file is told from the image's.
const (
	rpmBefore   = "ls /etc/yum.repos.d > /tmp/km-before\n"
	rpmSmallest = `new=$(ls /etc/yum.repos.d | grep -vxFf /tmp/km-before | head -1)
id=$(sed -n 's/^\[\(.*\)\]$/\1/p' "/etc/yum.repos.d/$new" | head -1)
echo "KM-REPO=$id"
dnf -y makecache
pkg=$(dnf -q repoquery --repo "$id" --arch "$(uname -m),noarch" --latest-limit 1 --qf '%{size} %{name}-%{version}-%{release}.%{arch}' | sort -n | head -1 | cut -d' ' -f2)
echo "KM-PACKAGE=$pkg"
mkdir -p /tmp/dl
dnf -y install --downloadonly --downloaddir /tmp/dl "$pkg"
for k in $(sed -n 's/^gpgkey *= *//p' "/etc/yum.repos.d/$new" | tr ',' ' '); do
  curl -fsS -o /tmp/km.key "$k" && rpm --import /tmp/km.key
done
rpm -K "/tmp/dl/$pkg.rpm"
`
)

func rpmCases() []rpmCase {
	distro := func(name, row, env, pkg, run string) rpmCase {
		return rpmCase{
			name: name, row: row, snippets: []string{name + "/" + env + "/repos." + env},
			after: rpmInstall(pkg, run), repos: map[string]bool{name: true},
		}
	}
	third := func(name string) rpmCase {
		return rpmCase{
			name: name, row: "rpm-hashicorp", snippets: []string{name + "/" + name + "/" + name + ".repo"},
			before: rpmBefore, after: rpmSmallest, repos: map[string]bool{name: true},
		}
	}
	return []rpmCase{
		distro("rocky", "rpm-rocky9", "rocky", "tree", "tree --version"),
		distro("almalinux", "rpm-almalinux9", "almalinux", "tree", "tree --version"),
		distro("centos-stream", "rpm-centos-stream9", "centos-stream", "tree", "tree --version"),
		distro("fedora", "rpm-fedora44", "fedora", "tree", "tree --version"),
		distro("oracle", "rpm-oracle9", "oracle", "tree", "tree --version"),
		// UBI's repositories are a subset of RHEL's: jq is in them, tree
		// is not.
		distro("ubi", "rpm-ubi9", "ubi", "jq", "jq --version"),
		distro("amazonlinux", "rpm-amazonlinux2023", "amazonlinux", "tree", "tree --version"),
		{
			// htop is in EPEL 9, and needs nothing from Rocky Linux's
			// AppStream that its BaseOS lacks. epel-release is stored under
			// rocky: the guide installs it from Rocky Linux's extras.
			name: "epel", row: "rpm-epel",
			snippets: []string{"rocky/rocky/repos.rocky", "epel/epel/repos.epel"},
			after:    rpmInstall("htop", "htop --version"),
			repos:    map[string]bool{"epel": true, "rocky": true},
		},
		third("docker-ce-rpm"),
		third("microsoft-rpm"),
		third("postgresql-rpm"),
		third("nodesource-rpm"),
		third("hashicorp"),
	}
}

func TestLiveRPM(t *testing.T) {
	requireDocker(t)
	requireRPMHosts(t)
	cfgPath, cfg := rpmConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}
	for _, c := range rpmCases() {
		t.Run(c.name, func(t *testing.T) {
			var script strings.Builder
			script.WriteString("set -e\n" + c.before)
			for i, s := range c.snippets {
				parts := strings.SplitN(s, "/", 3)
				body := in.servedSnippet(t, parts[0], parts[1], parts[2])
				fmt.Fprintf(&script, "cat > /tmp/km-snippet-%d <<'KM_SNIPPET'\n%s\nKM_SNIPPET\nsh -e /tmp/km-snippet-%d\n", i, body, i)
			}
			script.WriteString(c.after + "echo KM-OK\n")
			ref := matrixImage(t, c.row)
			pull(t, c.name, ref)
			out := in.rpmRun(t, ref, script.String())
			t.Logf("%s", tail(out, 15))
			for repo, needPackage := range c.repos {
				in.assertRPMRepo(t, cfg.Repo(repo), needPackage)
			}
		})
	}
}

// rpmConfig writes the configuration of the rpm case: the thirteen built-in
// repos listed by their bare names, which is how a user turns them on
// (defaults first-run spec §2.1), so that the catalogue's definitions are
// what the live suite runs against, and nothing else.
func rpmConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range rpmLiveRepos {
		fmt.Fprintf(&b, "  %s:\n", r.repo)
	}
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: path})
	if err != nil {
		t.Fatalf("the rpm case's configuration: %v", err)
	}
	// The catalogue is what is under test: each repo must still be the one
	// on the preset this suite was written for.
	for _, r := range rpmLiveRepos {
		if repo := cfg.Repo(r.repo); repo == nil || repo.Format != config.FormatRPM || repo.Upstreams[0].Preset != r.preset {
			t.Fatalf("%s is not the built-in rpm repo on %s: %+v", r.repo, r.preset, repo)
		}
	}
	return path, cfg
}

// rpmRun runs one case's script in a fresh container of the image.
func (in *instance) rpmRun(t *testing.T, ref, script string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", ref, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("%v:\n%s", err, tail(out.String(), 60))
	}
	for _, bad := range []string{"GPG check FAILED", "NOT OK", "Curl error", "does not match"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("dnf said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertRPMRepo checks what the mirror holds for a repo after its case: a
// repomd.xml at least, a package file at least where the case installed from
// the repo, and for every package file it stored, the upstream's own answer
// to that file, asked with redirects not followed. A redirect must go to
// one of the preset's file_hosts (spec §5.1: none), which `kissmirror
// presets` prints for the egress firewall: a host that starts redirecting
// fails here with its name, not in an egress refusal in production.
func (in *instance) assertRPMRepo(t *testing.T, repo *config.Repo, needPackage bool) {
	t.Helper()
	if repo == nil {
		t.Fatal("no such repo in the configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := admin.New(in.admin).Objects(ctx, admin.ObjectsQuery{Repo: repo.Name, Walk: true})
	if err != nil {
		t.Fatalf("admin objects of %s: %v", repo.Name, err)
	}
	var anchors, packages, redirected int
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	fileHosts := repo.Upstreams[0].FileHosts
	for _, o := range res.Objects {
		switch {
		case strings.HasSuffix(o.Key, "/repodata/repomd.xml"):
			anchors++
		case strings.HasSuffix(o.Key, ".rpm"):
			packages++
			u := repo.Upstreams[0].URL + o.Key
			resp, err := noRedirect.Head(u)
			if err != nil {
				t.Errorf("HEAD %s: %v", u, err)
				continue
			}
			resp.Body.Close()
			if resp.StatusCode >= 300 && resp.StatusCode < 400 {
				loc, err := url.Parse(resp.Header.Get("Location"))
				if err != nil || !slices.Contains(fileHosts, loc.Hostname()) {
					t.Errorf("%s redirects its package downloads (%d to %s), to a host not in the preset's file_hosts %v",
						u, resp.StatusCode, redactQuery(resp.Header.Get("Location")), fileHosts)
				} else {
					redirected++
				}
			}
		}
	}
	if anchors == 0 {
		t.Errorf("%s holds no repomd.xml: dnf did not go through it (%d objects)", repo.Name, len(res.Objects))
	}
	if needPackage && packages == 0 {
		t.Errorf("%s holds no package file: the case installed nothing through it", repo.Name)
	}
	t.Logf("%s: %d objects, %d repomd.xml, %d package files, %d redirected to its file_hosts",
		repo.Name, len(res.Objects), anchors, packages, redirected)
}

// requireRPMHosts skips the case when the repositories cannot be reached.
func requireRPMHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{
		"https://dl.rockylinux.org/pub/rocky/9/BaseOS/x86_64/os/repodata/repomd.xml",
		"https://dl.fedoraproject.org/pub/fedora/linux/releases/44/Everything/x86_64/os/repodata/repomd.xml",
		"https://cdn.amazonlinux.com/al2023/core/mirrors/latest/x86_64/mirror.list",
	} {
		req, err := http.NewRequest(http.MethodHead, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not reachable: %v", u, err))
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			skipOrFail(t, fmt.Sprintf("%s answered %d", u, resp.StatusCode))
			return
		}
	}
}
```

Replace `Makefile`:

```makefile
GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-edge e2e-upgrade e2e-live demo e2e-demo crash bench loadgen \
	bench-cloud bench-cloud-up bench-cloud-down

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

# The race detector needs cgo on Linux; the binary itself never does.
test:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...
	$(GO) vet -tags e2e ./test/...
	$(GO) vet -tags live ./test/...
	$(GO) vet -tags crash ./test/...
	$(GO) vet -tags bench ./test/...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.
FUZZ_TARGETS = ./internal/glob:FuzzMatch ./internal/config:FuzzMerge ./internal/store:FuzzValidateKey \
	./internal/format/pypi:FuzzNormalize ./internal/format/pypi:FuzzParseJSON \
	./internal/format/pypi:FuzzParseHTML ./internal/format/pypi:FuzzNegotiate \
	./internal/format/npm:FuzzRewrite ./internal/format/npm:FuzzName ./internal/format/npm:FuzzStripLegacy \
	./internal/format/apt:FuzzParseInRelease ./internal/format/apt:FuzzParseIndex \
	./internal/auth:FuzzParseToken ./internal/auth:FuzzValidGrantRepo ./internal/authz:FuzzParseAuthorization
FUZZ_TARGETS += ./internal/format/apk:FuzzAPKIndex ./internal/format/apk:FuzzAPKVerify
FUZZ_TARGETS += ./internal/format/rpm:FuzzRPMRepomd ./internal/format/rpm:FuzzRPMPrimary
fuzz:
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime 20s || exit 1; \
	done

tidy:
	$(GO) mod tidy

# The offline client matrix (spec §13.1). e2e runs every row of
# test/e2e/matrix.yaml, e2e-quick the subset every pull request runs (the rows
# marked `tier: quick`): the oldest and the newest pip rows, one raw row, since
# step 2 the dockerd mirror row and the Nexus-shaped pypi alias row, since
# step 4 npm on the newest Node LTS (npm-node24) and the Nexus-shaped npm alias
# row (npm-nexus-alias), and since step 5 the Ubuntu 22.04 and 26.04 apt rows.
# e2e-edge runs the rows of the distributions' development releases alone
# (`tier: edge`): nightly, never blocking, skipped by the other two. The npm
# edge column (`edge: true`, a client's nightly build) is a full-tier row that
# runs only with KISSMIRROR_E2E_EDGE=1. All need docker; without it the suite
# skips, unless KISSMIRROR_E2E_REQUIRE=1. The timeout leaves room for the
# image pulls, which are part of a cold run.
E2E_TIMEOUT ?= 40m
E2E_QUICK_TIMEOUT ?= 20m
LIVE_TIMEOUT ?= 90m
CRASH_TIMEOUT ?= 15m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

e2e-edge: build
	KISSMIRROR_E2E_TIER=edge $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

# e2e-upgrade runs the whole matrix against an upgraded instance (auth spec
# acceptance criterion 1): the open instance's data directory is made by the
# format-2 binary first, and every anonymous row must still pass.
e2e-upgrade: build
	KISSMIRROR_E2E_UPGRADE=1 $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

# The live suite (spec §13.1, acceptance §13.2 item 1): the real binary with no
# configuration file against pypi.org, with pip, uv and poetry in the matrix's
# own images, and against registry.npmjs.org with npm (npm spec §10). Nightly
# in CI, never blocking; skipped without the network or docker unless
# KISSMIRROR_E2E_REQUIRE=1. It listens on the default :8080, because "no
# configuration file" is the thing being tested; where that port is taken, a
# configuration file moves the two listeners and sets nothing else.
e2e-live: build
	$(GO) test -tags live -count=1 -v ./test/live/ -timeout $(LIVE_TIMEOUT)

# The demo (demo/README.md): real builds through KissMirror cold, warm and cut
# off from the internet, and a scoreboard. It builds its own images from this
# checkout, so it does not depend on `build`. e2e-demo is its live acceptance:
# the quick run, then the assertions of demo spec §10 on summary.json.
# Nightly with e2e-live, never blocking; KISSMIRROR_DEMO_FULL=1 makes it the
# full run.
DEMO_TIMEOUT ?= 70m

demo:
	demo/run.sh

e2e-demo:
	$(GO) test -tags live -count=1 -v -run '^TestDemo$$' ./test/live/ -timeout $(DEMO_TIMEOUT)

# The crash suite and the figures test (spec §13.1): kill -9 during fills, a
# deleted index, and the three places that count hits, misses and bytes agreeing
# with each other. No docker and no network: the upstream is the e2e fixture.
crash: build
	CGO_ENABLED=1 $(GO) test -tags crash -race -count=1 -v ./test/crash/ -timeout $(CRASH_TIMEOUT)

loadgen:
	$(GO) build -o bin/loadgen ./test/bench/loadgen

# `make bench` is the local smoke run: the load generator against a loopback
# instance for 30 seconds, printing its table. The figure that is published per
# release comes from bench-cloud — a laptop is not the reference node of HA
# design §8, and this target records nothing.
# SCENARIO=oci benches container images instead of files (bench OCI spec §6):
# seed, a cold pull storm, then warm pulls, on the small profile.
# SCENARIO=npm, pypi or apt benches a package format the same way (bench
# packages spec §7); WORKING_SET=overflow seeds enough copies of the small
# profile to overflow the format's render cache twice over. TOKEN=1 closes
# the anonymous group and sends a service account's Bearer token on every
# request (auth spec §12.1): run it beside a run without, whose figure it must
# stay within 5 % of.
BENCH_DURATION ?= 30s
BENCH_CLIENTS ?= 50
SCENARIO ?= raw
WORKING_SET ?= fit
TOKEN ?= 0
bench: build loadgen
	SCENARIO=$(SCENARIO) WORKING_SET=$(WORKING_SET) TOKEN=$(TOKEN) DURATION=$(BENCH_DURATION) CLIENTS=$(BENCH_CLIENTS) test/bench/local.sh

# The Scaleway benchmark (bench/scaleway/README.md). bench-cloud is the
# ephemeral run: it creates the two machines, measures, reports and destroys
# them. bench-cloud-up leaves them up for manual work — and then they are
# billed until bench-cloud-down. Credentials come from .env's SCW_ lines.
bench-cloud:
	YES=1 bench/scaleway/run.sh all
	YES=1 bench/scaleway/run.sh down

bench-cloud-up:
	bench/scaleway/run.sh all
	@echo "the machines are still up; 'make bench-cloud-down' destroys them"

bench-cloud-down:
	YES=1 bench/scaleway/run.sh down
```

Unpack `test/e2e/fixture/rpm/` (120 files, the output of `gen.sh` that the tests were run against; `gen.sh` makes a new signing key on every run, so run the block, not the script):

```bash
base64 -d <<'ARCHIVE' | tar -xzf - -C test/e2e/fixture/rpm/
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
5Colk52R7oUlIkNEnL/0poMXujQRY2auXwWbDOaISYd7xWEVlWZXK1Q6qcgtDPk9NrlartPKUI8A
h7W0yBoyBWS0KpyuhwO4XeOJkHbCkpBbc2U6NNuvgyiri3MaLJhYKDZ7/LmYXxvjnQgeybFGBAQj
E+Nuv1IUikKZRIZcTOVkeTRxUgbBJpXOylpCmbAGUCooMWkNxtIC1jDjoCUB3JWZK/WYMaUgpJL4
LG42Nyeb52NpsYQ/EIt6tTk5QodNi4Aad66HgWBrDCWpMJBrA7USlPWms4402hENW8UavyAtIQMy
3AGNUgOqIcxoCCMantUmmIBGpTL+xH8dURNbwH/fd7GBIspDJXzelhQVZOwY8vd64GfrOP2b/D+A
4G/2/0ZxuGD85/tu/z2m8u4EyhY/mqet759mX4auWza1i+5onY5Fq9QcVzLWNPhyR58TVe3mLhX6
f6Jrt2zTpRdp7f1dzwfmf9StWvlaL6udv2ra/uLC7XPbVrcfuzxjwnmuy97Nup2Z4pVLTpSZ83nt
NS8auWt3Bdyr9pwqsdH6HP2AXbFlJd65eXn9tP2zGhlzXdLigzSNV586HBre1rjd75GcNK3b1jds
3bt3yImZe+HdyJPWNQ7PZPs6xpYpBp2tI7z5/MGWap9MzTNuB+5W+bZS/RszGhBDX1Tqd7FHji29
in/68O2vTqAXx01sNXTqyDoTH5ZqWnfB86zjO+91mlXm9tBDZUdLgo2m6MdVaXtEcKh6rmzY/m9u
rnq029Y0I1x9T+p8+8TTYv6HgXO3j9ndZM9d2Y3Xj9dFpx85uLXa5ScLOhTGbi1eUbHIf73+f7aO
679N/wjwpv6Bgvnf3rv+R+b3/ygrfzIl9X6vjxuOqNt8x3eJvo8LaekSxYoVS0f3LJ1vz/5845L2
lh8bbm1yZu03yIoPrGt7aVO+GFt0VuWvz87b2O/J2jODB3QaferBpWM1AorHU3avIm8+zovve7Bc
N/wbtH2JDZk9r1e6E1t1f2n7ZcV3fpR7vpbSvuJ5rXPQly9udiyza6z4Wr9SDQW1FwPYmhJzhrdt
7pvtXP9IbuK2r6+wfZXpnimwb2irRoU1xMh+1IZaij5Xa7Qu6WhfcdKQ5c8RZtXBPYN2Xk0kliCt
y4/ALVOnsb2rZwzYTlPrR6ntt+bIu366Yv6QKzvMjW7pR+HV3E2V505/2HfB/E7Xd6dlr9parU2N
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
yJAhQ4aM/z78PwIkvzcAwAMA
ARCHIVE
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l . ; go vet ./... && go vet -tags e2e,live,crash,bench ./test/... && go test -count=1 ./test/e2e/fixture/ && make build && go test -tags e2e -count=1 -run 'TestE2E/rows/rpm-|TestE2E/rpm-tamper$|TestE2E/apk-tamper$|TestMatrixRunsEverySnippet' ./test/e2e/`
Expected: `gofmt` prints nothing, `vet` is silent, PASS. The rpm rows, the rpm and apk tamper checks and the snippet check pass, and the Rawhide row is skipped (about 40 s on a warm machine); `make e2e-quick` and `make e2e` pass; `make e2e-edge` runs Rawhide. The live case needs the internet: `go test -tags live -run TestLiveRPM ./test/live/` (about 3 minutes).

- [ ] **Step 5: Commit**

```bash
git add Makefile test/e2e/apk_test.go test/e2e/e2e_test.go test/e2e/fixture/rpm test/e2e/fixture/rpm.go test/e2e/fixture/rpm_test.go test/e2e/instance_test.go test/e2e/matrix.yaml test/e2e/matrix_test.go test/e2e/oci_test.go test/e2e/rows_test.go test/e2e/rpm_test.go test/live/rpm_test.go
git commit -m "test(rpm): signed fixture repositories in every preset's layout and their server, the rpm matrix rows and tamper check, the live case over the thirteen catalogue repos, the rpm fuzz targets; the apk tamper check keeps no connection alive"
```

---

## Rulings made while drafting

| Where | Ruling |
|---|---|
| Upstreams | B (user, 2026-09-26): eight distributions with EPEL and five third-party repositories, thirteen catalogue entries |
| Clients | A (user): the guides rewrite `mirrorlist=`/`metalink=` to `baseurl=`; the mirror never generates a mirror list |
| zstd | a module dependency on `github.com/klauspost/compress` (user), not a vendored copy |
| Lane A | text bound 64 × `rpm.index_cache` (Oracle's primary is 1.09 GB of text); `<format>` skipped before the XML reader; primary tables keyed by root and checksum; a zchunk index read by Range filled whole in the background, bounded by its listed size, once per checksum, retried after a failure |
| Integration | an index path no noted generation lists waits for a `repomd.xml` still being revalidated (the push race); `repomd.xml`'s `<size>` read |
| Review | directives refused; 1 KiB fields; older generations only through held tables; failed fetches remembered for a minute; two parses at once; a primary href must be an index under its root; held index copies compared whatever the checksum type; epel-release from the distribution's signed extras; a keys-over-http pitfall; a package asked during a revalidation may be proxied once (dnf's order is covered) |
| Execution | Task 3: `testHookSettleWait` (nil in production) replaces a sleep in the lookup-leaves test; final review: the Fedora rows disable `fedora-cisco-openh264` in their setup (and the Dockerfile row before the guide's RUN), `TestDNFCheckMatchesRealLabels` keeps the check's label evidence offline, the http pitfall names what plain http leaves unprotected (metadata freshness without `repo_gpgcheck`); deferred: failure memories keyed per format rather than per repo, the out-of-root scan's sort under one lock, one commit trailer naming another model |
| apk | the apk tamper check's flake (reused connection) is fixed here, with the rpm check written the same way |
