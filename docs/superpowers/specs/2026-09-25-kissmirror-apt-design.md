# KissMirror step 5: apt pull-through

Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows (Plan H).

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (the store, the engine, the upstream client, the workers, the guides and the matrix, which this step extends and does not repeat), the OCI spec `2026-09-24-kissmirror-oci-design.md` (aliases, which apply here too), the admin UI spec `2026-09-25-kissmirror-admin-ui-design.md` (the operator pages, which count this format like the others) and the npm spec `2026-09-25-kissmirror-npm-design.md` (step 4, which lands first; see §14).

---

## 1. Goal

`kissmirror serve` becomes a pull-through cache for apt: `apt-get update`, `apt-get install`, `apt-get source` and `apt-get build-dep` on Debian and Ubuntu, in CI jobs and in Dockerfiles, go through the mirror to the distribution archives and to the common third-party repositories (Docker, Microsoft, PostgreSQL, NodeSource, Launchpad PPAs). A package file is fetched once and served from disk after. A client never sees an index file that disagrees with the `InRelease` the mirror served it, so an archive push upstream never produces "Hash Sum mismatch" behind the mirror.

## 2. Principles, in addition to step 1's

- **`InRelease` is the anchor.** The signed `InRelease` of a suite is the only mutable object of an archive that matters; it names every index file by sha256. The mirror revalidates `InRelease` and serves every index file as the immutable object that hash names. The consistency apt needs follows from content addressing, not from timing.
- **Signatures pass through.** The mirror never re-signs and never verifies a signature. It reads the signed body of `InRelease` for its hash table and serves the file as the upstream wrote it; clients verify it with their own keyring, as they would against the archive.
- **No engine change.** apt uses what the engine already has: revalidated objects, immutable files with a sha256 resolved by the format, pass-through. apt's code lives in new files; the shared files only gain lines (§14).
- **Read-only.** Hosted apt repositories, with their generated and signed indexes, are a later step. A write answers 405 with the read-only line of the npm spec §4.

## 3. Scope

In: the archive layout of `dists/` and `pool/` under any path prefix; `InRelease`, `Release` and `Release.gpg`; every index file an `InRelease` lists (`Packages`, `Sources`, `Translation-*`, `Contents-*`, dep11, cnf, pdiff `Index` and patches), compressed or not, by path and by hash; binary packages (`.deb`, `.udeb`, `.ddeb`) and source packages (`.dsc`, `.tar.*`, `.diff.gz`), verified; signing keys and other files the upstreams publish beside their archives; ten presets and ten built-in repos (§5.1); guides for the distributions, Dockerfiles and the five third-party repositories; matrix rows; dashboard, `/_status`, admin UI and metrics counting the format like the others.

Out: hosted repositories and signing; flat repositories (`deb http://host/path ./`, no `dists/`), which work untested through the "other" class (§4.1) without the consistency rule; apt's `Acquire::http::Proxy` mode (absolute-form requests); `keyserver.ubuntu.com`; snapshot archives (`snapshot.debian.org`, `snapshot.ubuntu.com`) as tested presets; mirror-list methods (`mirror+http`), which work when the list names the mirror.

## 4. Routing

An `apt` repo is served under `/<repo>/` on the main listener, plus its aliases. A path below the prefix maps one to one onto the same path under the upstream's URL, as for raw (step-1 spec §8.5): the key is the decoded path, and the upstream URL is built from the key, never from the request's spelling. A path that fails `store.ValidateKey` answers 400 before any upstream call. `GET` and `HEAD` are served; any other method answers 405 with `Allow: GET, HEAD`.

This one-to-one mapping covers every layout the presets use: an archive root (`/ubuntu/dists/noble/...`), a per-version root (`/microsoft/ubuntu/24.04/prod/dists/...`), a per-owner root (`/ppa/<owner>/<name>/ubuntu/dists/...`), and Docker's repository, which keeps its packages under `dists/<suite>/pool/`.

### 4.1 Path classes

The format sorts each path into one class, in this order:

| Class | Paths | Served as | Store kind, key |
|---|---|---|---|
| **listing** | ends in `/` | pass-through, never cached | – |
| **release** | `<root>/dists/<suite>/InRelease`, `.../Release`, `.../Release.gpg` | revalidated object (§4.2) | `page`, the path |
| **index** | any other path under `<root>/dists/<suite>/` that is not a package file, or `.../by-hash/SHA256/<hex>` | immutable file resolved through the held `InRelease` (§4.3) | `file`, `<root>/dists/<suite>/<dir>/by-hash/SHA256/<hex>` |
| **package** | a file name ending in `.deb`, `.udeb`, `.ddeb`, `.dsc`, `.diff.gz`, or containing `.tar.` | immutable file verified through a held index (§4.4) | `file`, the path |
| **other** | anything else: `gpg`, `*.asc`, `*.gpg.key`, `README`, `ls-lR.gz` | revalidated object, as raw | `raw`, the path |

`<root>` is everything before the first `dists` segment, possibly empty; `<suite>` is the one segment after `dists`, which is how every preset names its suites (`noble-security`, `bookworm-security`, `nodistro`). The class decides the handling, not the upstream: a path of the index class on a repo whose `InRelease` has no `SHA256` section falls back to the other class (§4.3).

### 4.2 Release files

`InRelease`, `Release` and `Release.gpg` are revalidated objects in the step-1 sense: fresh for the upstream's `ttl` (default `5m`, §5.2), revalidated with `If-Modified-Since` or `If-None-Match` when stale, served stale when the upstream fails and a copy is held, remembered as not found for `not_found_ttl`. `Cache-Control: max-age` is capped at the `ttl`.

`Release` and `Release.gpg` are revalidated independently. During an archive push a client of the legacy pair may get a `Release` and a `Release.gpg` from two generations; apt then reports a bad signature and the next `apt-get update` succeeds. Every apt version under support fetches `InRelease` first, so the pair is a fallback only; the limitation is accepted and stated in the guides.

The mirror reads `InRelease` without verifying it: it strips the clearsign framing (`-----BEGIN PGP SIGNED MESSAGE-----`, the `Hash:` armor headers, the signature block), undoes dash-escaping (`- ` at line start), accepts LF and CRLF, and parses the deb822 fields it needs: `SHA256` (path, size, hex per line), `Acquire-By-Hash`, `Valid-Until`, `Suite`, `Codename`. Any other field is ignored. An `InRelease` that does not parse leaves its suite's index paths in the other class, with an event naming the repo and suite once per start.

### 4.3 Index files

For a path of the index class the format:

1. obtains the suite's `InRelease` through `Engine.Page` (so a stale one is revalidated first, and a held one is used while the upstream is down);
2. for a `.../by-hash/SHA256/<hex>` path, takes `<hex>` as it is; otherwise looks the path, relative to `dists/<suite>/`, up in the `SHA256` section; a path the section does not list answers 404 (apt treats this as "not in this suite" for optional files);
3. serves the immutable file keyed `<root>/dists/<suite>/<dir>/by-hash/SHA256/<hex>` with `ServeFile`, whose `Resolve` returns the upstream's by-hash URL when `InRelease` says `Acquire-By-Hash: yes` and the plain path otherwise, and `<hex>` as the sha256 to verify.

Two consequences. A client that asks for `.../binary-amd64/Packages.xz` gets exactly the bytes its `InRelease` names, whether or not it uses by-hash and whatever the upstream published since. A plain path and its by-hash name share one stored object.

A fill whose bytes do not match fails with 502 and an event, stores nothing, and is counted in `kissmirror_hash_mismatch_total` (the engine's rule for a hash mismatch). An upstream that has already dropped the object behind a by-hash URL answers 404; the answer is 404 and apt's next `update` takes the next `InRelease`.

An `InRelease` that has no `SHA256` section (a few old third-party repositories publish MD5 and SHA1 only) makes its suite's index paths other-class objects: revalidated, not content-addressed, without the consistency rule. One `warn` event per repo and suite per start says so.

### 4.4 Package files

A hit is served from the store with no index read, keeping `sendfile`, ranges and HEAD. On a miss, the format finds the upstream, the URL and the sha256 through the indexes it holds:

1. **Candidates.** For each upstream of the repo in order (pins applied to the suite, §5.3), each `InRelease` held for that upstream, each index entry of it that could list the file: `Packages` indexes for `.deb`, `.udeb`, `.ddeb`, restricted to the architecture in the file name (`_amd64.deb` → `binary-amd64`; `_all` matches every architecture); `Sources` indexes for source files. A path under `<root>/pool/<component>/` restricts to that component; a path under `<root>/dists/<suite>/pool/<component>/` (Docker's layout) restricts to that suite and component.
2. **Lookups.** Each candidate index is parsed into a map from the file's path relative to `<root>` (a `Packages` stanza's `Filename`; a `Sources` stanza's `Directory` joined with each `Checksums-Sha256` entry) to its sha256. The map is built from the smallest compressed variant held (xz, then gz, then plain), or from that variant fetched by hash when none is held (the case of an index evicted by cleanup). Maps live in an in-memory LRU keyed by the index's sha256, so an entry never goes stale; the LRU is bounded by `apt.index_cache` (§5.2), counted as the bytes of keys and hashes.
3. **First match.** The first candidate that lists the path gives the upstream, the URL (`<upstream url><path>`) and the sha256 for `ServeFile`'s `Resolve`. A mismatch fails the fill as in §4.3.
4. **No match.** The file is proxied from the first upstream in order (the suite's pin applies when the path names a suite) with `ServePassthrough`: streamed to the client, not stored, counted as `passthrough`, with one `info` event per repo and path per start. apt still verifies it against its own lists. This covers a client whose lists did not come through the mirror and an index gone from both the store and the upstream.

An index that fails to parse is skipped as a candidate with an event; its bytes are still served, since they passed the hash check.

### 4.5 Other files

Signing keys and the other files an upstream keeps beside its archive are revalidated objects exactly like raw files, so a CI job with no internet access fetches the repository key through the mirror too: `<mirror>/docker-ce/ubuntu/gpg`, `<mirror>/microsoft/keys/microsoft.asc`, `<mirror>/postgresql/ACCC4CF8.asc`, `<mirror>/nodesource/gpgkey/nodesource-repo.gpg.key`.

### 4.6 `Valid-Until`

apt refuses an `InRelease` past its `Valid-Until` (Debian security sets 7 days) whatever the mirror does, so a mirror cut off from its upstream keeps a suite usable until then. When the mirror serves an `InRelease` whose `Valid-Until` is less than 24 hours away or past, it records a `warn` event naming the repo, the suite and the date, once per suite per day. The event appears on the dashboard and in the admin UI like every other event.

## 5. Configuration

### 5.1 Presets and the built-in repos

```yaml
presets:
  deb.debian.org:          { format: apt, url: https://deb.debian.org/debian/, ttl: 5m }
  deb.debian.org-security: { format: apt, url: https://deb.debian.org/debian-security/, ttl: 5m }
  archive.ubuntu.com:      { format: apt, url: http://archive.ubuntu.com/ubuntu/, ttl: 5m }
  security.ubuntu.com:     { format: apt, url: http://security.ubuntu.com/ubuntu/, ttl: 5m }
  ports.ubuntu.com:        { format: apt, url: http://ports.ubuntu.com/ubuntu-ports/, ttl: 5m }
  download.docker.com:     { format: apt, url: https://download.docker.com/linux/, ttl: 5m }
  packages.microsoft.com:  { format: apt, url: https://packages.microsoft.com/, ttl: 5m }
  apt.postgresql.org:      { format: apt, url: https://apt.postgresql.org/pub/repos/apt/, ttl: 5m }
  deb.nodesource.com:      { format: apt, url: https://deb.nodesource.com/, ttl: 5m }
  ppa.launchpadcontent.net: { format: apt, url: https://ppa.launchpadcontent.net/, ttl: 5m }
repos:
  debian:          { format: apt, upstreams: [{ preset: deb.debian.org }] }
  debian-security: { format: apt, upstreams: [{ preset: deb.debian.org-security }] }
  ubuntu:          { format: apt, upstreams: [{ preset: archive.ubuntu.com }] }
  ubuntu-security: { format: apt, upstreams: [{ preset: security.ubuntu.com }] }
  ubuntu-ports:    { format: apt, upstreams: [{ preset: ports.ubuntu.com }] }
  docker-ce:       { format: apt, upstreams: [{ preset: download.docker.com }] }
  microsoft:       { format: apt, upstreams: [{ preset: packages.microsoft.com }] }
  postgresql:      { format: apt, upstreams: [{ preset: apt.postgresql.org }] }
  nodesource:      { format: apt, upstreams: [{ preset: deb.nodesource.com }] }
  ppa:             { format: apt, upstreams: [{ preset: ppa.launchpadcontent.net }] }
```

What a client points at:

| Repo | Client URL | Covers |
|---|---|---|
| `debian` | `<mirror>/debian` | Debian main archive, every architecture |
| `debian-security` | `<mirror>/debian-security` | Debian security |
| `ubuntu` | `<mirror>/ubuntu` | Ubuntu amd64 and i386: release, updates, backports |
| `ubuntu-security` | `<mirror>/ubuntu-security` | Ubuntu amd64 and i386 security |
| `ubuntu-ports` | `<mirror>/ubuntu-ports` | Ubuntu arm64, armhf, ppc64el, s390x, riscv64, security included |
| `docker-ce` | `<mirror>/docker-ce/ubuntu`, `<mirror>/docker-ce/debian` | Docker Engine |
| `microsoft` | `<mirror>/microsoft/ubuntu/<version>/prod`, `<mirror>/microsoft/debian/<version>/prod`, `<mirror>/microsoft/repos/<name>` | Microsoft packages |
| `postgresql` | `<mirror>/postgresql` | PGDG, suites `<codename>-pgdg` |
| `nodesource` | `<mirror>/nodesource/node_<major>.x` | NodeSource, suite `nodistro` |
| `ppa` | `<mirror>/ppa/<owner>/<name>/ubuntu` | any Launchpad PPA |

The built-in repos are enabled by default, like the others; `builtin_repos: false` turns them off with the others. A repo costs nothing until a client uses it. Names are frozen once released.

> Amended by `2026-09-25-kissmirror-defaults-first-run-design.md` (§7, §8): Plan H is drafted after that step. The ten repos are catalogue entries, each with a `note:`, which exist only when listed under `repos:`; `builtin_repos` is removed, and the configuration test of §10 checks that they exist only when listed.


Choices behind the table:

- **One repo per host a sources file names.** The guides then rewrite a host and a path and nothing else, and Ubuntu security is not delayed behind the archive's sync.
- **Ubuntu's archives are plain HTTP upstream.** `archive`, `security` and `ports` serve HTTPS unevenly across their mirror rotation; integrity rests on the signed `InRelease` and the hash chain, as it does for apt itself. Debian and the third-party hosts are HTTPS.
- **No `file_hosts`.** None of these hosts redirects package downloads today. The live suite asserts it (§10), so a change shows as a failing row, not as an egress-fence refusal in production.
- **`ppa` is one repo for every PPA.** It proxies one host, like the `docker` repo proxies Docker Hub; which PPAs a client may use is the operator's deny list, as for any repo.

### 5.2 Format-specific keys

| Key | Where | Meaning |
|---|---|---|
| `format: apt` | repo | this format |
| `ttl` | preset or upstream | freshness of release-class and other-class objects; index and package files are immutable. Default `5m`: revalidation is one conditional GET, and everything under it is content-addressed |
| `not_found_ttl` | preset or upstream | as step 1 |
| `file_hosts`, `auth`, `names`, `aliases` | as step 1 and the OCI spec | unchanged |
| `apt.index_cache` | top level | the LRU of §4.4; a size, default `64MiB` (about 400 000 entries) |

```yaml
apt:
  index_cache: 64MiB
```

Validation (`internal/config/apt.go`) fails the start on a non-positive or unparsable `apt.index_cache` with a key-named message. Everything else is step 1's validation.

### 5.3 Private archives and pins

```yaml
repos:
  ubuntu:
    upstreams:
      - name: company
        url: https://apt.corp/ubuntu/
        auth: { username: ci, password_file: /etc/kissmirror/apt-password }
        names: ["acme-*"]
      - preset: archive.ubuntu.com
```

For apt the name that pins and the deny list match is the **suite**: a release-class or index-class path matched by an upstream's `names` is asked from that upstream only, even while it is down; a suite matched by none goes to the first upstream that has it. A package file follows the upstream whose index listed it (§4.4), so a pinned suite's packages are never asked from another upstream. Other-class paths match `names` on the full path, as raw. `auth` is step 1's block; it applies to every request to that upstream.

## 6. Upstream client

Unchanged: `Accept-Encoding: identity`, the breaker, the redirect rule that drops credentials across hosts, the egress fence. Package URLs are built from the upstream's own base and a `Filename` checked by `store.ValidateKey`, so they never leave its host. apt's own `Range` and `If-Range` requests for partial downloads are answered by the hit path; the fill always downloads whole files.

## 7. Store and index

No new kind: release files are `page`, index and package files are `file`, other files are `raw`. Keys are the paths of §4.1, per repo and upstream.

`PackageName`:

- a key under `<root>/pool/<component>/<prefix>/<source>/` maps to `<source>`, the source package, so `kissmirror admin purge --package nginx` and the admin UI's search act on every binary and source file of it;
- any other package-class key maps to the part of its file name before the first `_`;
- release, index and other keys map to `""`: they are not packages, and a listing of packages does not show them.

Cleanup, reconcile and the not-found cache apply as in step 1. An index evicted by cleanup is fetched again by hash when a lookup needs it (§4.4).

## 8. Dashboard, `/_status`, metrics, admin

Nothing format-specific: the `apt` repos appear with hits, misses, stale answers, pass-through, bytes and upstream health like the others; `kissmirror_requests_total` carries their names; the admin UI's objects, search, purge and invalidate act on the keys of §7. Invalidating an `InRelease` makes the next request revalidate it; its index files stay, since they are immutable. The events of §4.2 to §4.6 appear with the others.

## 9. Guides and client matrix

### 9.1 Guides

One template per environment, rendered for the instance and served at `/_guides/apt/<env>` and by `kissmirror client-config --repo <repo> --env <env>`:

| Env | Snippets | Content |
|---|---|---|
| `debian` | `debian.sources`, `sources.list.debian`, `apt.check` | the deb822 file of Debian 12 and later (`/etc/apt/sources.list.d/debian.sources`) pointing at `debian` and `debian-security`; the one-line form; `curl -fsI <mirror>/debian/dists/<codename>/InRelease` |
| `ubuntu` | `ubuntu.sources`, `sources.list.ubuntu`, `apt.check` | the deb822 file of 24.04 and later pointing at `ubuntu` and `ubuntu-security`, the `ubuntu-ports` variant for other architectures; the `sources.list` of 22.04 |
| `dockerfile` | `dockerfile.debian`, `dockerfile.ubuntu` | `ARG APT_MIRROR=<mirror>`, then one `sed` that rewrites whichever of the two file forms the image has, then `apt-get update && apt-get install`, then an optional line that restores the original sources so the final image does not carry the mirror's URL |
| `docker-ce` | `docker-ce.sources` | the key fetched through the mirror into `/etc/apt/keyrings/docker.asc`, a deb822 file with `Signed-By` and the codename from `/etc/os-release` |
| `microsoft` | `microsoft.sources` | the same shape, `<mirror>/microsoft/<distro>/<version>/prod` |
| `postgresql` | `postgresql.sources` | the same shape, suite `<codename>-pgdg` |
| `nodesource` | `nodesource.sources` | the same shape, suite `nodistro`, the major version as a variable |
| `ppa` | `ppa.sources` | a deb822 file for `<owner>/<name>`; the key by fingerprint from `keyserver.ubuntu.com`, stated as the one step that needs that host |

Every guide's pitfalls say: address the mirror over **http** in a fresh image, which has no `ca-certificates` yet (apt verifies integrity itself; https would need that package first); `apt-get update` must go through the mirror too, or package files are proxied rather than cached (§4.4); the mirror's URL is baked into an image layer unless the restore line runs; `Valid-Until` bounds how long a mirror cut off from its upstream serves Debian security (§4.6); the legacy `Release`/`Release.gpg` pair may fail once during a push (§4.2).

### 9.2 Offline fixture

A static signed archive is committed under `test/e2e/fixture/apt/`, a few KB: tiny binary packages for two architectures and `all`, one source package, `Packages`, `Sources`, `Release` and `InRelease` in two generations (`g1`, `g2`, the second as an archive push would leave it, by-hash objects of both kept), with `Acquire-By-Hash: yes`, and the test signing key. `gen.sh` beside it regenerates the tree with `dpkg-deb`, `dpkg-scanpackages`, `dpkg-scansources` and `gpg` in a pinned Debian container; it is run by hand, and its output is committed, so the test suite needs no OpenPGP library and the repository stays reproducible.

`test/e2e/fixture/apt.go` serves the archive under each layout of §5.1 (an archive root, Docker's `dists/<suite>/pool/`, the PPA path, the Microsoft path, the NodeSource `nodistro` suite, the key paths), under one prefix per row family so that counters stay separate, and switches a family from `g1` to `g2` on a control request. The harness points each apt preset at it.

### 9.3 Client matrix

Rows appended at the end of `test/e2e/matrix.yaml`. Each row writes a sources file that names the **real** host (`http://deb.debian.org/debian`, `http://archive.ubuntu.com/ubuntu`, ...) with `signed-by` the test key and the fixture's suite, then runs its guide's snippets verbatim, so the rewrite itself is under test; then `apt-get update`, `apt-get install`, and a second container's install, which must fetch no package file from the fixture:

- Debian 12 (apt 2.6) and Debian 13 (apt 3.0), deb822;
- Ubuntu 22.04 (apt 2.4, `sources.list`), 24.04 (apt 2.8) and 26.04, deb822; 22.04 and 26.04 are the quick tier;
- `apt-source`: `apt-get source` on Debian 13, through `Sources` and a `.dsc`;
- `apt-ports`: Ubuntu 24.04, `arch: arm64`, through `ubuntu-ports`;
- `apt-dockerfile-debian`, `apt-dockerfile-ubuntu`: `docker build` with the Dockerfile guide;
- `apt-push`: `update` on `g1`, the fixture switches to `g2` with the preset's `ttl` at 0, `update` and `install` again; asserts no `Hash Sum mismatch` and that the second install got `g2`'s package;
- five third-party rows, one per preset, each fetching its key through the mirror;
- edge, nightly, never blocking: Debian testing and the Ubuntu development release.

The client support policy of step 1 §11.7 applies: a row is added with a distribution release and removed at the end of its standard support.

## 10. Testing and acceptance

Unit tests, in the format's own harness against a fake upstream:

- `InRelease` parsing: the clearsign framing, dash-escaping, CRLF, a missing `SHA256` section, `Acquire-By-Hash`, `Valid-Until`; a fuzz test on the parser.
- Index parsing: `Packages` and `Sources` stanzas, continuation lines, `Directory` with `Checksums-Sha256`, xz, gz and plain input; a fuzz test.
- Path classes: a table over every layout of §5.1, and invalid keys answered 400.
- Consistency: the fake upstream moves to a new `InRelease` between a client's `InRelease` and its `Packages` request; the client gets the bytes its `InRelease` named; a plain path and its by-hash name are one stored object.
- Package lookup: first match across upstreams, suite pins, `_all` against every architecture, the component and Docker-layout narrowing, LRU eviction under `index_cache`, the evicted-index case (the index fetched by hash, then the package served), an unlisted file proxied and not stored, a hash mismatch answered 502 with nothing stored.
- Release files: revalidation, 304, stale serving while the upstream is down with index and package files still served, the `Valid-Until` event.
- `PackageName` over pool, Docker and flat keys.
- Configuration: the presets and repos are present, `builtin_repos: false` removes them, `apt.index_cache` is validated, `config show` lists them.

End to end: the fixture and rows of §9.2 and §9.3.

Live, nightly, opt-in: a real `apt-get update` and `apt-get install` of a small package through each of the ten built-in repos with the real keys (`ubuntu-ports` on arm64), asserting that no package download was redirected to another host.

Acceptance:

1. Every blocking matrix row is green, and each row's second install fetched no package file from the fixture.
2. `apt-push` is green: no `Hash Sum mismatch` across an archive push.
3. The live suite is green against the ten built-in repos.
4. A `docker build` of an Ubuntu image with the Dockerfile guide, run twice with `--no-cache`, fetches no package file from upstream the second time.
5. A package file altered on the fixture between two fills is refused, and the previous good copy keeps serving.
6. Hits keep `sendfile` (the step-1 test extended to a `.deb`).
7. The dashboard, `/_status`, `/_metrics` and the admin UI count and list the `apt` repos like the others; a purge of a source package from the admin UI removes its binary and source files.
8. `kissmirror config check` refuses a bad `apt.index_cache` with a key-named message.

## 11. Internal components (additions)

- `internal/format/apt`: `New(format.Deps)`; `handler.go` (the classes of §4.1 and the dispatch to the engine), `release.go` (the `InRelease` reader of §4.2 and the `Valid-Until` event), `index.go` (the `Packages` and `Sources` parsers), `lookup.go` (the candidates and the LRU of §4.4), `package.go` (`PackageName`), `guides.go` with `guides/`, a fake-upstream harness and the fuzz tests.
- `internal/config/apt.go`: `apt.index_cache` and its validation.
- `test/e2e/fixture/apt.go` and `test/e2e/fixture/apt/` (the committed archive and `gen.sh`); rows at the end of `test/e2e/matrix.yaml`; the apt case of `test/live`.
- Lines added to shared files, and nothing else changed in them: `internal/config/config.go` (`FormatAPT`, the `apt` block's field), `internal/config/resolve.go` (the format check, the default `ttl` of 5m), `internal/config/defaults.yaml` (ten presets, ten repos, the `apt` block), `internal/config/show.go`, `cmd/kissmirror/formats.go` (the registration), the e2e harness (the fixture's start and the preset overrides).

## 12. Departures from earlier documents

| Earlier | Now |
|---|---|
| Step-1 spec §5 names `ubuntu` and `debian` as the later built-in repos and `archive.ubuntu.com`, `security.ubuntu.com`, `ports.ubuntu.com`, `deb.debian.org` as presets | Ten repos and ten presets: the security and ports archives are their own repos, and five third-party repositories are tested defaults |
| Step-1 spec §14 lists apt as step 4 | npm took step 4; apt is step 5, apk follows, RPM and Maven later (decision of 2026-09-25) |
| VISION rates apt proxying "easy" | Easy only with the consistency rule of §2: index files are served by the hash the held `InRelease` names, never on a timer |
| Formats verify a file against a hash from their own page | A package file is verified against a hash from an index that is itself verified against `InRelease`; one link longer, same engine call |

## 13. Assumptions

- apt, in every version of §9.3, fetches `InRelease` before any index file of a suite and verifies every index file against it; the mirror's consistency rule relies on the first and apt enforces the second.
- The preset hosts keep serving `InRelease` with a `SHA256` section and do not redirect package downloads; the live suite is the check, and a redirect would become a `file_hosts` entry, which is a data change.
- An upstream that advertises `Acquire-By-Hash: yes` keeps the objects of at least the previous generation, as Debian's and Ubuntu's archives do; one that does not only costs a 404 and one more `apt-get update`.
- The trusted network of step 1 holds: the mirror is anonymous read, and the `ppa` repo is as open as the operator's deny list leaves it.

## 14. Landing after step 4

The npm cycle (Plan G) and this one touch the same shared files (§11, last item). This spec and Plan H's code-first draft are written against the current main; Plan H is rebased onto the main that contains Plan G before its verifier runs, and merged after Plan G. apt's code lives in new files and the shared files only gain lines, so the rebase is a matter of one-line conflicts.

## 15. Amendments after the code-first drafting and the review

Plan H's code was drafted and tested before the plan was written, then reviewed whole with a live probe against deb.debian.org, archive.ubuntu.com and download.docker.com; its execution's task reviews and final review (live against packages.microsoft.com too) amended it again. What the drafting and the review changed in this spec, authoritative where the sections above say otherwise:

| § | Was | Now |
|---|---|---|
| 2, 11 | No engine change | Two read-only engine entry points, in the new file `internal/cache/open.go`: `Engine.OpenFile(ctx, FileRequest) (store.Object, *store.Meta, error)`, which returns a held immutable file or runs the same verified fill as `ServeFile` (a format cannot read a held file's bytes otherwise, and the lookup of §4.4 must parse held indexes); and `Engine.Held(ctx, store.ID) bool`, one stat with no access stamp, so a package hit is found without a side effect. `ErrUnavailable` (low disk, unstorable key, local failure) makes the format proxy the package file. `format.Deps` gains `Config *config.Config` for `apt.index_cache`. |
| 3, 11 | No new dependency implied | No new module dependency. apt fetches `Packages.xz` first and the standard library has no xz decoder: xz is decoded by `internal/xz`, a vendored copy of `github.com/xi2/xz` at `v0.0.0-20171230120015-48954b6210f8` (public domain, a port of XZ Embedded), which refuses a dictionary above 64 MiB before allocating it, keeps one dictionary per reader and enforces every chunk's declared size; a two-line patch in `decBlockHeader` reuses the filter states from block to block. Execution tried `ulikunitz/xz` (a crafted file of about 100 bytes reserved 1–4 GiB) and the unpatched `xi2/xz` (filter state held per block, ≈22× the file's size) first. Indexes published only as bz2, lzma or zstd cannot be read; their package files are proxied. |
| 4.1 | Five classes; `.tar.` names anywhere are packages | Directories are **listings**, passed through and never stored, whether or not the client wrote the trailing slash: `<root>dists`, `<root>dists/<suite>`, every non-package path under a `pool` segment (inside `dists/<suite>/`, under the suite's own `pool/`), and any other-class path whose last segment has no `.` and, inside a suite with a table, any path the table does not list whose last segment has no `.` (a repo root such as `microsoft/debian/12/prod`; Docker's extensionless `gpg` key is therefore proxied, not cached). A root whose last segment has a dot (NodeSource's `node_22.x`), asked without its slash, is still an other-class object; the complete rule, an engine that never stores a response the upstream reached by redirecting to `<path>/`, is left to a later step, and until then an operator purges the key. (Stored, the upstream's HTML listing would sit at a key that is the parent directory of every key beneath it, and the whole archive root would become uncacheable; the review reproduced it live.) Inside `dists/<suite>/`, a package name is a package only under `pool/` (Docker's layout); every other name there, `.tar.*` included (dep11 icons, installer images), is an index. A suite with neither `InRelease` nor `Release` serves its `dists/` paths as other-class objects. |
| 4.2 | Release files served by `ServeRevalidated` | `InRelease` and `Release` are read with `Engine.Page`, parsed, noted in the registry of §4.3, and written by the format (`ETag` the body's sha256, the upstream's `Last-Modified`, `max-age` the `ttl` capped at one hour); `Release.gpg` is served by `ServeRevalidated`. |
| 4.3 | The index path is looked up in the `InRelease` obtained through `Engine.Page` | It is looked up in an in-memory **registry** of the release files the format last served or read, per repo, upstream, root and suite: the one the client most likely holds, which does not change when the mirror's copy goes stale. The registry keeps the last two generations of each suite, a generation being identified by its parsed hash table (so `InRelease` and `Release` of one push are one generation, and concurrent requests for a new one never drop the previous); a by-hash name is resolved through both, so a client one push behind still gets its bytes. `Engine.Page` is used only when the registry has nothing for the suite, after a start. Without this, a plain-path index request just after the `ttl` ran out would get a pushed generation's bytes, the "Hash Sum mismatch" §2 rules out. |
| 4.3 | By-hash `SHA256` only | `by-hash/SHA512/<hex>` is served too (packages.microsoft.com publishes it and apt asks for the strongest hash), mapped through the table to the sha256 and stored as the same object; `MD5Sum` and `SHA1` by-hash names answer 404. A by-hash object's content type comes from the path a held table gives its hash, `application/octet-stream` when no held table lists it; the label stored is the first fill's, and the plain path served from that object carries it too. A package name the table does not list (a flat repository keeping `.deb` files under `dists/` outside `pool/`) is handed to the package path: verified through that suite's `Packages` when it lists the file, proxied otherwise. Index requests carry no package name; the deny list matches the request path (a by-hash name offers the hex only). pdiff patches asked by plain path are not in `InRelease` and answer 404 (apt then fetches the full index); by hash they are served. |
| 4.3 | The deny list matches the suite | The deny list matches an index request's path and, for a package file (also one under `dists/` in a suite without a table), its package name and file name. |
| 4.3, 4.4 | Indexes are parsed within the budget | Parser bounds, all enforced before a client verifies anything (three presets are plain HTTP): lines of 64 KiB; at most 256 files per `Sources` stanza; decompressed text capped at 16 × `apt.index_cache` (1 MiB at least), treated like the budget; an index whose compressed bytes run more than 1 MiB ahead of its text is unreadable (xz and gz); the xz bounds of row 3. In memory: at most 1024 suites in the registry (the oldest is forgotten and its package misses are proxied until the next update), 4096 entries in the served set (evicted in order), 4096 unlisted paths, 4096 event keys. |
| 4.3, 4.4 | A mismatch answers 502 | 502 when the mismatch is found before the first byte; after streaming started, the engine withholds the last byte and drops the connection. Nothing is stored in either case. |
| 4.4 | Candidates are "each `InRelease` held" | The registry of §4.3 is the list of held suites; it is empty after a start, so a package miss before the next `apt-get update` is proxied. A lookup reads only indexes already parsed, held in the store, or served to a client (and fetched again by hash when cleanup evicted them): it never fetches an index no client asked for. Candidates are ranked once across all of an upstream's suites; `.udeb` files are matched only against installer indexes and every other package only outside them. A path no index lists is remembered as unlisted (bounded) until a suite of the repo gets a new generation or an index is served for the first time; a lookup that could not read one of its indexes is not remembered. `_all` narrows to every `binary-*` index, those already parsed or served to clients first; a component is the first or second segment after `pool/` (Debian security's `pool/updates/main/...`). A table is parsed within the `apt.index_cache` budget: an index larger than the budget is read only up to it, the entries read answer the lookups waiting on that load and are not kept, and a file the index lists past that point is proxied as unlisted. `HEAD` and `Range` on a package the mirror does not hold are relayed (step-1 engine rule); once held they are hits. |
| 4.4, 4.6 | Events per path | `unlisted` is one `info` event per repo per start, naming the first path; `nosha256` and `unparsed` one `warn` per repo and suite; an unreadable index one `warn` per index, except when the engine reports it unavailable (low disk, an unstorable key), which raises none; `Valid-Until` one `warn` per suite per day. The per-path detail stays in the request log. |
| 4.2 | `max-age` | The release file's `max-age` is the `ttl` capped at one hour, not the time the held copy has left; apt does not use it. |
| 4.3 | By-hash fills | Under `Acquire-By-Hash` an index is filled from `by-hash/SHA256/<hex>`; an upstream publishing by-hash names for SHA512 only would answer 404 (none of the presets does: packages.microsoft.com serves both). Retrying by plain path needs an engine change and is left to a later step. |
| 5.1 | Ten built-in repos, enabled by default | Ten catalogue entries with notes, which exist only when listed under `repos:` (defaults-first-run spec, §8). |
| 5.2 | `file_hosts` as step 1 (pypi only) | Allowed on apt upstreams. `apt.index_cache` counts entries' key bytes plus 32; the process's memory for it is two to three times the figure. Its messages: `apt.index_cache: invalid size "…"`, `apt.index_cache: must be positive (…)`. |
| 5.3 | `names` match the suite | `names` on an apt upstream fails the load: the engine's pin check matches the package name, which for a package file is the source package, so a suite pin would refuse the pinned archive's own files. A private archive is a repo of its own, as it is a line of its own in a sources file. Several upstreams in one apt repo are an ordered failover; a package file comes from the upstream whose index listed it. |
| 7 | `PackageName` = `<source>` under `pool/<component>/<prefix>/` | The directory holding the file when at least four segments follow a `pool` that is not under `dists/`; otherwise the file-name rule. |
| 9.1 | `apt.check` is a `curl -I` | `apt.check` runs `apt-cache policy` (fresh images have no curl; a `curl -fsI` line stays in the guide's text). The third-party guides add two pitfalls: fetching the key needs `curl` (and `ca-certificates` only when the mirror is HTTPS), and a repository that republishes a file name with new bytes gives "Hash Sum mismatch" until the stored copy is purged with `kissmirror admin purge <repo> '<path>'`. The HTTPS variant of the first pitfall says that serving plain HTTP as well takes a second instance or a reverse proxy. Third-party snippets end at the sources file. Dockerfile snippets start `FROM debian:13` / `FROM ubuntu:24.04`, keep the originals as `*.kissmirror.bak` and restore them on the last line. Distribution guides name the companion repos after the guide's own repo. |
| 9.2 | Tree `g1`, `g2` with `dists` and `pool` | `g1|g2/{std,docker}` (Docker's layout needs its own indexes), suites `kmtest` and `nodistro`, SHA256 by-hash, no `Valid-Until`; the signing key is regenerated by every `gen.sh` run and only the public key is committed. 165 files, about 150 KB. |
| 9.3 | Row shape | Row keys `apt_preset`, `apt_ttl`, `apt_generation`, `repo`; one apt repo per row family; `tier: edge` with `make e2e-edge`; build rows honour `runs:`; assertion keys `apt_packages_min`, `apt_packages_last`, `apt_package_repeats_max`, `apt_indexes_min`. `apt-push` moves the fixture between two containers and proves a new generation installs without a mismatch; the window between one client's `InRelease` and its index request is a unit test. |
| 14 | Resolve returns hex | Plan G makes `FileRequest.Resolve` return `"<algo>:<hex>"`; the apt format keeps that in one helper, `engineHash`. |

### 15.1 Amendments of Plan T (AI spec §4.1, 2026-09-29)

Flat repositories, which NVIDIA's CUDA and container toolkit repositories are, never worked through the mirror before Plan T. These rows record what Plan T changed; they are authoritative where the sections above differ.

| § | Was | Now |
|---|---|---|
| 3 | Flat repositories (`deb http://host/path ./`, no `dists/`) work untested through the "other" class, without the consistency rule | Flat repositories are in scope and tested (AI spec §4.1): NVIDIA's CUDA (`<distro>/<arch>/`, SHA256) and container toolkit (`stable/deb/<arch>/`, SHA512 only) run matrix rows and live rows. A flat repository's directory is its root with no suite. Its `InRelease`, `Release` and `Release.gpg` are of the release class, and its `Packages` and `Sources` indexes in any compression and their `by-hash/<algo>/<hex>` names are of the index class. Everything else in the directory keeps its class. They are served under the consistency rule exactly as a suite's are, and its package files are verified through its `Packages` index, which names them `./<file>` from the directory. **Limit:** a sources line that names a subdirectory of the archive root (`deb URL binary/`, Jenkins' layout), whose index writes `Filename:` from the root (`binary/x.deb`), is not matched: its package files are proxied, not cached. No preset has that layout. |
| 4 | A path that fails `store.ValidateKey` answers 400 | `.` segments are dropped before the key is built. apt asks for `<dir>/./InRelease` when the suite is `./`, and for `<dir>/./<file>` from `Filename: ./<file>`. A `.` names the directory it is in, so both spellings are one key; `dists/<suite>/./InRelease` is therefore no longer a 400. `..` still answers 400. |
| 4.1 | The first `dists` segment decides; index class under `dists/<suite>/` only | As above: outside `dists/` and any `pool`, the flat names are of the release and index classes, with the directory as root and suite `""`. The `dists` branch wins for any path that has a `dists` segment, so flat keys and suite keys cannot collide (`dists//x` is refused by `store.ValidateKey`). On an upstream with `dists/`, a flat-looking path with no release file beside it costs two negatively cached lookups (InRelease and Release, 404 once each), not a request per GET, and is then served as it comes. |
| 4.3 | By-hash `SHA256` only; a release file with no `SHA256` section makes its index paths other-class | The table an index path is resolved through is the `SHA256` section, or the `SHA512` section when there is no `SHA256` one (NVIDIA's container toolkit lists SHA512 only, checked 2026-09-28). A SHA512-table index is stored as `<suiteDir>/<dir>/by-hash/SHA512/<hex>` and verified by the engine with sha512. A `by-hash/SHA512/<hex>` name, listed or not, is served from, or filled and checked against, its own name. Only a release file with neither section serves its indexes as they come, with one `warn` event per repo and suite ("has neither a SHA256 nor a SHA512 section"). Events name a flat repository by its directory, and one at the repo root as `/`. |
