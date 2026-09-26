# KissMirror step 7: RPM pull-through

Status: design approved in conversation on 2026-09-26; this document is the spec for the plan that follows (Plan N).

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (the store, the engine, the upstream client, the workers, the guides and the matrix, which this step extends and does not repeat), the OCI spec `2026-09-24-kissmirror-oci-design.md` (aliases), the defaults spec `2026-09-25-kissmirror-defaults-first-run-design.md` (the catalogue, `init`, `presets`), the apt spec `2026-09-25-kissmirror-apt-design.md` (the anchor and the third-party repositories this step mirrors for RPM) and the apk spec `2026-09-25-kissmirror-apk-design.md` (step 6, whose lookup, registry and bounds this step reuses, with its §12).

---

## 1. Goal

`kissmirror serve` becomes a pull-through cache for RPM repositories: `dnf` (4 and 5) and `yum` on the RHEL family (Rocky Linux, AlmaLinux, CentOS Stream, Fedora, Oracle Linux, Red Hat UBI, Amazon Linux 2023, EPEL) and on the common third-party repositories (Docker CE, Microsoft, PostgreSQL, NodeSource, HashiCorp), in CI jobs and in Dockerfiles, go through the mirror. A package file is fetched once, verified against a `primary.xml` the mirror served, and served from disk after.

## 2. Principles, in addition to step 1's

- **`repomd.xml` is the anchor.** It is the only mutable object of a repository that matters: it names every index file of `repodata/` with its checksum, and every preset publishes those files under names that begin with their own checksum. The mirror revalidates `repomd.xml`, serves every index file as the immutable object the served `repomd.xml` names, and verifies every package file against the `primary.xml` of a `repomd.xml` it served.
- **Signatures pass through.** `gpgcheck` and `repo_gpgcheck` run in the client with its own keys. The mirror never verifies or re-signs anything.
- **No engine change.** Every checksum the format needs is a sha256 of a whole file, which the engine's fill already checks (`Resolve` returning `"sha256:<hex>"`); `Engine.Settle` (apk spec §12) is reused as it is.
- **The mirror never generates a mirror list.** Clients are pointed at the mirror with a `baseurl=`; the guides do the rewriting (§7). The mirror proxies one fixed upstream per distribution, as it does for apt.
- **Read-only.** Hosted RPM repositories, with generated and signed metadata, are a later step. A write answers 405 with the read-only line of the npm spec §4.

## 3. Scope

In: the `repodata/` layout of `createrepo_c` under any path prefix; `repomd.xml`, `repomd.xml.asc` and `repomd.xml.key`; every index file `repomd.xml` lists (primary, filelists, other, their sqlite forms, comps, updateinfo, modules, prestodelta), compressed with gzip, xz or zstd; binary and source packages (`.rpm`, `.src.rpm`), verified; package locations that climb above the repository root (Amazon Linux's `../../../../blobstore/<sha>/…`); signing keys, `.repo` files and other files the upstreams publish beside their repositories; thirteen presets and catalogue entries (§5.1); guides for each distribution, Dockerfiles, EPEL, the five third-party repositories and a private repository; matrix rows for dnf 4 and dnf 5; dashboard, `/_status`, admin UI and metrics counting the format like the others.

Out: hosted repositories and signing; generating or rewriting mirror lists and metalinks (§2); `xml:base` package locations (none of the presets use one; such a package is proxied uncached); delta RPMs (`.drpm`, off by default since EL9 and Fedora 38; proxied as other files); the RHEL subscription CDN (`cdn.redhat.com`, client certificates); SUSE's zypper repositories (same metadata, untested); signature verification by the mirror.

## 4. Routing

An `rpm` repo is served under `/<repo>/` on the main listener, plus its aliases. A path below the prefix maps one to one onto the same path under the upstream's URL, as for raw (step-1 spec §8.5), apt and apk: the key is the decoded path, and the upstream URL is built from the key, never from the request's spelling. A path that fails `store.ValidateKey` answers 400 before any upstream call. `GET` and `HEAD` are served; any other method answers 405 with `Allow: GET, HEAD`.

`<root>` is everything before a `repodata/` segment, possibly empty.

### 4.1 Path classes

The format sorts each path into one class, in this order:

| Class | Paths | Served as | Store kind, key |
|---|---|---|---|
| **listing** | ends in `/`, or its last segment names a directory: no dot, or only digits after its last dot (`9.8`, `BaseOS`, `x86_64`, `os`), the apk rule (apk spec §12, §4.1) | pass-through, never stored | – |
| **anchor** | `<root>/repodata/repomd.xml`, `.../repomd.xml.asc`, `.../repomd.xml.key` | revalidated object (§4.2) | `page`, the path |
| **index** | any other file under `<root>/repodata/` | immutable file resolved through a served `repomd.xml` (§4.3) | `file`, the path |
| **package** | a file name ending in `.rpm` (binary and `.src.rpm`) | immutable file verified through a served `primary.xml` (§4.4) | `file`, the path |
| **other** | anything else: `RPM-GPG-KEY-*`, `gpg`, `*.asc`, `*.repo`, Amazon's `mirror.list`, `.treeinfo`, `images/`, `*.drpm` | revalidated object, as raw | `raw`, the path |

### 4.2 The anchor

`repomd.xml` and its signature files are revalidated objects in the step-1 sense: fresh for the upstream's `ttl` (default `5m`, §5.2), revalidated with `If-None-Match` or `If-Modified-Since` when stale, served stale when the upstream fails and a copy is held, remembered as not found for `not_found_ttl`. `Cache-Control: max-age` is capped at the `ttl`.

`repomd.xml`, `repomd.xml.asc` and `repomd.xml.key` are revalidated independently. During a push upstream a client with `repo_gpgcheck=1` (PGDG sets it) may get a `repomd.xml` and a `repomd.xml.asc` from two generations; `dnf` then reports a bad signature and the next `dnf makecache` succeeds. The limitation is accepted, as apt's for `Release.gpg` (apt spec §4.2), and stated in the guides.

Each `repomd.xml` the mirror serves is noted, as apk's indexes are (apk spec §4.2 and §12): the directory is marked before the serve under each upstream that may answer, the generation (the sha256 of the served bytes) noted after it, at most 8 generations per root, at most 4096 roots per repo, a mark never evicting a known root and a mark no serve confirmed removed whole. The reader of `repomd.xml` keeps, per `<data>` entry, its `type`, `location href` and `checksum` (type and value); an entry with a checksum type other than sha256, sha512 or sha1 is left out with one event per repo and generation. `repomd.xml` is read with `encoding/xml` over at most 1 MiB; a larger or unparsable one is served as the upstream wrote it and is no lookup source, with one event per repo and generation.

### 4.3 Index files

For a path of the index class the format looks the path, relative to `<root>`, up in the tables of the root's noted generations, newest first, per upstream in order, and serves the immutable file with `ServeFile`, whose `Resolve` returns the upstream URL and `"<type>:<hex>"` from the matching `<data>` entry. A client therefore always gets the exact bytes its `repomd.xml` named, whatever the upstream published since, and every preset's index files are content-addressed by name, so a push never replaces them. A fill whose bytes do not match fails with 502, stores nothing and is counted in `kissmirror_hash_mismatch_total`. A path no noted generation lists is proxied uncached with `ServePassthrough` (the client verifies it against its own `repomd.xml`).

### 4.4 Package files

A hit is served from the store with no index read, keeping `sendfile`, ranges and HEAD. On a miss:

1. **Candidates.** The roots with noted generations that are a prefix of the path, longest first; within a root, its generations newest first, across the repo's upstreams in order. Amazon Linux's packages are not below their root, so a root also qualifies when its table lists the path (step 2); the lookup scans the tables of the repo's roots in the order of their last serve, bounded by what the LRU holds.
2. **Tables.** The primary index of a candidate generation (the `<data type="primary">` entry; its gzip, xz or zstd form, whichever `repomd.xml` names) is read as a stream with `encoding/xml` and turned into a table from the resolved path of each `<package>` to its checksum. The resolved path is `<root>` joined with `location href`, cleaned: an `href` with `..` segments is resolved against the root's directory, and an `href` whose resolved path leaves the repo's path space (above the upstream URL's path) or that carries `xml:base` is left out and counted. Only `location href`, `checksum` (type and value) and `name` are kept.
3. **Bounds.** Decompressed text is bounded at 16 × `rpm.index_cache` (1 MiB at least); a token (element or attribute) is bounded at 64 KiB; nesting depth at 64; zstd frames are decoded with a window of at most 64 MiB and one decoder goroutine, and a frame declaring a larger window is refused before any allocation; xz uses the vendored `internal/xz` with its dictionary ceiling. Tables live in an in-memory LRU keyed by the primary file's sha256, bounded by `rpm.index_cache` (default `64MiB`), counted as the bytes of paths and checksums; a table larger than the budget is not kept and its sha256 is remembered as oversize, and an index that fails to parse is remembered as unreadable (together at most 1024, cleared at once past that), each with one `warn` event, so neither is inflated again for each package miss; a store read failure is not remembered.
4. **Consistency.** As apk's (apk spec §12): a lookup that finds no stored copy of a primary file whose fill is in progress waits for it with `Engine.Settle`, then opens the store again; the lookup notes and drops only the registry entry it saw (`noteIf`, `dropIf`); only a root whose `repomd.xml` the store no longer holds is dropped; an older generation is a lookup source only while its table is in the LRU.
5. **First match.** The first table that lists the path gives the upstream (the one whose `repomd.xml` it is), the URL (`<upstream url><path>`) and `"<type>:<hex>"` for `ServeFile`'s `Resolve`. A mismatch fails the fill as in §4.3.
6. **No match.** The file is proxied from the first upstream in order (the pin rule of §5.3 applies to the path) with `ServePassthrough`: streamed, not stored, counted as `passthrough`, with one `info` event per repo per start naming the first such path. `dnf` still verifies it with `gpgcheck`. This covers a client whose metadata did not come through the mirror, an index no longer held upstream, and an entry the table left out.

### 4.5 Other files

Signing keys, `.repo` files and the other files an upstream keeps beside its repositories are revalidated objects exactly like raw files, so a CI job with no internet access fetches the key and the repository file through the mirror too: `<mirror>/docker-ce-rpm/centos/gpg`, `<mirror>/microsoft-rpm/keys/microsoft.asc`, `<mirror>/postgresql-rpm/keys/PGDG-RPM-GPG-KEY-RHEL`, `<mirror>/nodesource-rpm/gpgkey/ns-operations-public.key`, `<mirror>/hashicorp/gpg`, `<mirror>/amazonlinux/al2023/core/mirrors/<releasever>/<arch>/mirror.list`.

## 5. Configuration

### 5.1 Presets and catalogue entries

Every host was checked on 2026-09-26: each serves `repodata/repomd.xml` over HTTPS with sha256 checksums and no `xml:base`, and none redirects package downloads, so no preset has `file_hosts`; the live suite asserts it (§9). Where an apt preset or repo already has the name, the rpm one takes a suffix.

```yaml
presets:
  dl.rockylinux.org:           { format: rpm, url: https://dl.rockylinux.org/pub/rocky/, ttl: 5m }
  repo.almalinux.org:          { format: rpm, url: https://repo.almalinux.org/almalinux/, ttl: 5m }
  mirror.stream.centos.org:    { format: rpm, url: https://mirror.stream.centos.org/, ttl: 5m }
  dl.fedoraproject.org:        { format: rpm, url: https://dl.fedoraproject.org/pub/fedora/linux/, ttl: 5m }
  dl.fedoraproject.org-epel:   { format: rpm, url: https://dl.fedoraproject.org/pub/epel/, ttl: 5m }
  yum.oracle.com:              { format: rpm, url: https://yum.oracle.com/repo/OracleLinux/, ttl: 5m }
  cdn-ubi.redhat.com:          { format: rpm, url: https://cdn-ubi.redhat.com/content/public/ubi/dist/, ttl: 5m }
  cdn.amazonlinux.com:         { format: rpm, url: https://cdn.amazonlinux.com/, ttl: 5m }
  download.docker.com-rpm:     { format: rpm, url: https://download.docker.com/linux/, ttl: 5m }
  packages.microsoft.com-rpm:  { format: rpm, url: https://packages.microsoft.com/, ttl: 5m }
  download.postgresql.org:     { format: rpm, url: https://download.postgresql.org/pub/repos/yum/, ttl: 5m }
  rpm.nodesource.com:          { format: rpm, url: https://rpm.nodesource.com/, ttl: 5m }
  rpm.releases.hashicorp.com:  { format: rpm, url: https://rpm.releases.hashicorp.com/, ttl: 5m }
```

| Catalogue entry | Preset | Client `baseurl` |
|---|---|---|
| `rocky` | `dl.rockylinux.org` | `<mirror>/rocky/$releasever/BaseOS/$basearch/os/` (AppStream, CRB, extras alike) |
| `almalinux` | `repo.almalinux.org` | `<mirror>/almalinux/$releasever/BaseOS/$basearch/os/` |
| `centos-stream` | `mirror.stream.centos.org` | `<mirror>/centos-stream/$stream/BaseOS/$basearch/os/` |
| `fedora` | `dl.fedoraproject.org` | `<mirror>/fedora/releases/$releasever/Everything/$basearch/os/`, `<mirror>/fedora/updates/$releasever/Everything/$basearch/` |
| `epel` | `dl.fedoraproject.org-epel` | `<mirror>/epel/$releasever/Everything/$basearch/` |
| `oracle` | `yum.oracle.com` | `<mirror>/oracle/OL9/baseos/latest/$basearch/` |
| `ubi` | `cdn-ubi.redhat.com` | `<mirror>/ubi/ubi9/9/$basearch/baseos/os/` |
| `amazonlinux` | `cdn.amazonlinux.com` | `<mirror>/amazonlinux/al2023/core/guids/<hash>/$basearch/`, resolved by the guide (§7) |
| `docker-ce-rpm` | `download.docker.com-rpm` | `<mirror>/docker-ce-rpm/centos/$releasever/$basearch/stable/` (and `rhel/`, `fedora/`) |
| `microsoft-rpm` | `packages.microsoft.com-rpm` | `<mirror>/microsoft-rpm/rhel/9/prod/` |
| `postgresql-rpm` | `download.postgresql.org` | `<mirror>/postgresql-rpm/<major>/redhat/rhel-$releasever-$basearch/` |
| `nodesource-rpm` | `rpm.nodesource.com` | `<mirror>/nodesource-rpm/pub_<major>.x/nodistro/nodejs/$basearch/` |
| `hashicorp` | `rpm.releases.hashicorp.com` | `<mirror>/hashicorp/RHEL/$releasever/$basearch/stable/` |

Following the defaults spec, a catalogue entry exists only once listed under `repos:`; `kissmirror presets` and `kissmirror init --formats rpm` pick the entries up with no code of their own. `dl.fedoraproject.org` is Fedora's primary server: a cache fetches each file once, which is the load of one client; an operator who prefers a nearby mirror overrides the upstream `url`. Names are frozen once released.

### 5.2 Format-specific keys

| Key | Where | Meaning |
|---|---|---|
| `format: rpm` | repo | this format |
| `ttl` | preset or upstream | freshness of anchor-class and other-class objects; index and package files are immutable. Default `5m` |
| `not_found_ttl`, `file_hosts`, `auth`, `names`, `aliases` | as step 1 and the OCI spec | unchanged; `file_hosts` is valid on rpm repos |
| `rpm.index_cache` | top level | the LRU of §4.4; a size, default `64MiB` |

```yaml
rpm:
  index_cache: 64MiB
```

Validation (`internal/config/rpm.go`) fails the start on a non-positive or unparsable `rpm.index_cache` with a key-named message; the `file_hosts` message becomes "file_hosts only applies to pypi, npm, apt, apk and rpm repos".

### 5.3 Private repositories and pins

As for apk (apk spec §5.3): a company RPM repository is its own repo, with its own `[section]` in the client's repository file, and an `auth` block for its upstream. An `rpm` repo with several upstreams follows raw's rule for anchor, index and other paths: an upstream whose `names` match the full path (`9/acme/*`) is asked alone, even while it is down; a path matched by none goes to the first upstream that has it. A package file follows the upstream whose `primary.xml` listed it. The deny list matches the package's `name` from the table for package files and the file name for every other path; the engine's pin check gets the package name when the upstream is a candidate for it and the path otherwise (apk spec §12).

## 6. Internal components

**`internal/format/rpm`**: `New(format.Deps)`; `handler.go` (the classes of §4.1 and the dispatch), `repomd.go` (the anchor's reader, §4.2), `primary.go` (the streaming primary reader and its bounds, §4.4), `decompress.go` (gzip, xz through `internal/xz`, zstd through `github.com/klauspost/compress/zstd` with the bounds of §4.4), `lookup.go` (the registry, the candidates, the LRU, the oversize and unreadable memory), `package.go` (`PackageName`: the `name` of the table entry, or, for a key no held table lists, the file name cut at its version), `events.go`, `guides.go` with `guides/`, a fake-upstream harness and fuzz tests (`FuzzRPMRepomd`, `FuzzRPMPrimary`).

The registry, the LRU with its load sharing and its oversize and unreadable memory, and the events set are the same shapes as apk's. Plan N copies them into the rpm package, as apk copied apt's events (apk spec §12, Plan L's ruling); moving the shared shapes into `internal/format` is a follow-up refactor across apt, apk and rpm.

**New module dependency**: `github.com/klauspost/compress` (the `zstd` package only; no transitive dependency), decided by the user on 2026-09-26 over vendoring: a decoder that parses bytes from upstreams gets its security fixes through `go get -u`.

**Shared files, lines added only**: `internal/config/config.go` (`FormatRPM`, the `rpm` block's field), `internal/config/rpm.go`, `internal/config/raw.go`, `internal/config/resolve.go` (the format check, the default `ttl` of 5m, the `file_hosts` rule), `internal/config/defaults.yaml` (thirteen presets and catalogue entries, the `rpm` block), `internal/config/show.go`, `cmd/kissmirror/formats.go` (the registration), `go.mod` and `go.sum`, the e2e harness, `test/e2e/matrix.yaml`, `Makefile` (the fuzz targets).

**Dashboard, `/_status`, metrics, admin**: nothing format-specific; the `rpm` repos appear like the others. Invalidating a `repomd.xml` makes the next request revalidate it; its index and package files stay.

**For the firewall step**: a package's identity (`name`, `version`, `release`, `arch`, the purl `pkg:rpm/<distro>/<name>@<version>-<release>?arch=<arch>`) is in `primary.xml`; the firewall step extends the table to keep it. This step keeps `name` only.

## 7. Guides

One template per environment, rendered for the instance and for the repo, served at `/_guides/rpm/<env>` and by `kissmirror client-config --repo <repo> --env <env>`:

| Env | Snippets | Content |
|---|---|---|
| `rocky`, `almalinux`, `centos-stream`, `fedora` | `repos.<env>`, `dnf.check` | one `sed` over `/etc/yum.repos.d/*.repo` that comments out `mirrorlist=` and `metalink=` and writes `baseurl=` on the mirror for each section (Rocky and AlmaLinux ship the upstream `baseurl` commented out; CentOS Stream and Fedora get the path of §5.1); `dnf.check` runs `dnf makecache` and prints every enabled repository that does not name the mirror |
| `oracle`, `ubi` | `repos.<env>`, `dnf.check` | one `sed` that rewrites the host and prefix of the existing `baseurl=` |
| `amazonlinux` | `repos.amazonlinux`, `dnf.check` | reads `$releasever` from `/etc/dnf/vars/releasever`, fetches `mirror.list` through the mirror with the image's `curl`, and writes the resolved `guids/<hash>/` path, on the mirror, as `baseurl=` in place of `mirrorlist=` |
| `epel` | `repos.epel` | installs `epel-release` through the mirror (`<mirror>/epel/epel-release-latest-$releasever.noarch.rpm`), then the same `metalink=` → `baseurl=` rewrite on `epel.repo` |
| `dockerfile` | `dockerfile.rocky`, `dockerfile.almalinux`, `dockerfile.fedora`, `dockerfile.ubi`, `dockerfile.amazonlinux` | `ARG DNF_MIRROR=<mirror>`, the environment's rewrite, `dnf install -y`, then an optional line restoring the original repository files so the final image does not carry the mirror's URL |
| `docker-ce-rpm`, `microsoft-rpm`, `postgresql-rpm`, `nodesource-rpm`, `hashicorp` | `<env>.repo` | a repository file whose `baseurl=` and `gpgkey=` both name the mirror, `gpgcheck=1` (and `repo_gpgcheck=1` for PGDG), the major version as a variable where the repository has one |
| `private` | `repos.private` | a company repository as a repo of its own (§5.3): a `[section]`, its `gpgkey`, fetched through the mirror with `curl` or `wget`, whichever the image has |

A snippet for a repo that is not listed carries a comment naming the line to add under `repos:` and rewrites nothing. Every guide's pitfalls say: `http://` works, since `gpgcheck` verifies every package; `dnf`'s own `metadata_expire` adds to the mirror's `ttl` before a client sees a push; `repo_gpgcheck=1` may fail once during a push (§4.2); a client whose metadata did not come through the mirror gets its packages proxied, not cached (§4.4 step 6); the mirror's URL is baked into an image layer unless the restore line runs.

## 8. Offline fixture and client matrix

### 8.1 Fixture

A static repository tree is committed under `test/e2e/fixture/rpm/`, a few KB: tiny packages for `x86_64`, `aarch64` and `noarch` and one `.src.rpm`, signed with a test key; two generations (`g1`, `g2`, as a push leaves them: `g2` adds a release of one package and drops the old one); the same packages under three roots whose `primary.xml` is compressed with gzip, xz and zstd respectively; an Amazon-form tree whose `location href` climbs to `../../blobstore/<sha>/`; a signed `repomd.xml.asc` for the `repo_gpgcheck` row; a tampered package (a byte flipped, size kept); the public key. `gen.sh` beside it regenerates the tree with `rpmbuild`, `createrepo_c`, `rpmsign` and `gpg` in a pinned Fedora container; it is run by hand and its output committed, so the test suite needs no RPM or OpenPGP tool.

`test/e2e/fixture/rpm.go` serves the tree under one prefix per row family, in each preset's layout, with per-family counters, and switches generations and the tampered package in-process, as apt's and apk's fixtures do.

### 8.2 Client matrix

Rows appended at the end of `test/e2e/matrix.yaml`. Each row keeps the image's own repository files, runs its guide's snippets verbatim (so the rewrite itself is under test) with the fixture's key imported, then `dnf install`, and a second container's `dnf install`, which must fetch no package file from the fixture:

- Rocky Linux 9 and 10, AlmaLinux 9 and 10, CentOS Stream 9 and 10, Fedora 43 and 44 (dnf 5), Oracle Linux 9, UBI 9 and 10, Amazon Linux 2023; Rocky 9 (dnf 4) and Fedora 44 (dnf 5) are the quick tier;
- `rpm-epel` on Rocky 9; `rpm-arm64` on Rocky 9, `arch: arm64`;
- `rpm-dockerfile-rocky`, `rpm-dockerfile-ubi`, `rpm-dockerfile-amazonlinux`: `docker build` with the Dockerfile guide, twice with `--no-cache`;
- `rpm-push`: `install` on `g1`, the fixture switches to `g2` with the preset's `ttl` at 0, `makecache` and `install` again; the new release is installed and stored, and a `g1` package stored earlier is still served;
- `rpm-repo-gpgcheck`: `repo_gpgcheck=1` against the signed `repomd.xml.asc`;
- five third-party rows, one per preset, each fetching its key and repository file through the mirror;
- `rpm-private`: a company repository with its key fetched through the mirror;
- the tamper check, with no container, as apk's;
- edge, nightly, never blocking: Fedora Rawhide.

The client support policy of step 1 §11.7 applies.

## 9. Testing and acceptance

Unit tests, in the format's own harness against a fake upstream:

- The `repomd.xml` reader: every `<data>` form of the presets, checksum types, the 1 MiB bound, an unparsable file; a fuzz test.
- The primary reader: gzip, xz and zstd; `location href` resolution with `..`, an `href` leaving the path space, `xml:base`; the text, token and depth bounds; a zstd frame declaring a window past 64 MiB refused before allocation; the budget, oversize and unreadable memory; a fuzz test.
- Path classes: a table over every layout of §5.1, directory names as listings, invalid keys answered 400.
- Lookup: roots longest first, Amazon's out-of-root packages, generations newest first, the upstream of the listing index, `Settle` for a primary fill in progress, the conditional note and drop, LRU eviction, an unlisted package proxied and not stored with one event per repo, a mismatch answered 502 with nothing stored.
- The anchor: revalidation, 304, stale serving while the upstream is down with index and package files still served.
- `PackageName` for listed and unlisted keys.
- Configuration: the presets and catalogue entries, `rpm.index_cache` validated, `file_hosts` accepted, `init --formats rpm` and `presets`, `config show`; `/_status` lists an rpm repo.

End to end: the fixture and rows of §8.

Live, nightly, opt-in: a real `dnf install` of a small package through each of the thirteen catalogue entries with the real keys, asserting that no package download was redirected to a host outside the preset's `file_hosts`.

Acceptance:

1. Every blocking matrix row is green, and each row's second install fetched no package file from the fixture.
2. A package file altered on the fixture between two fills is refused, and the good copy keeps serving.
3. `rpm-push` is green.
4. A `docker build` of a Rocky Linux image with the Dockerfile guide, run twice with `--no-cache`, fetches no package file from upstream the second time.
5. Hits keep `sendfile` for a package and for an index file.
6. The dashboard, `/_status`, `/_metrics` and the admin UI count and list the `rpm` repos like the others.
7. `kissmirror config check` refuses a bad `rpm.index_cache` with a key-named message.

## 10. Departures from earlier documents

| Earlier | Now |
|---|---|
| Step-1 spec §14 lists RPM with presets for the RHEL family | Thirteen presets and catalogue entries: eight distributions (EPEL included) and five third-party repositories, as apt's |
| Step-1 spec: no new module dependency beyond sqlite and yaml; apt vendored xz | `github.com/klauspost/compress` (zstd) is a module dependency, the user's decision of 2026-09-26: Fedora, EPEL 10 and Docker CE compress their primary index with zstd |
| apk spec §6: the registry, LRU and events live in the apk package | Plan N copies them into the rpm package; a shared helper is a follow-up |

## 11. Assumptions

- `dnf` and `yum`, in every version of §8.2, fetch `repomd.xml` before any index file of a repository and verify every index file against it, and verify every package against the checksum of the primary index they hold; the mirror's rule relies on the first and the client enforces the second.
- The preset hosts keep publishing index files under names that begin with their checksum (`createrepo_c`'s default) and do not redirect package downloads; the live suite is the check. A repository that reuses an index file name is still correct behind the mirror, because index files are resolved through the served `repomd.xml`, but a client whose `repomd.xml` is older than the mirror's stored copy is proxied rather than served that file.
- Amazon Linux keeps a `mirror.list` that resolves a release to one `guids/<hash>/` path, and its packages under `blobstore/<sha>/`.
- The trusted network of step 1 holds until the auth step.
