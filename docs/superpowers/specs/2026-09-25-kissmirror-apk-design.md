# KissMirror step 6: apk pull-through

Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows (Plan K).

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (the store, the engine, the upstream client, the workers, the guides and the matrix, which this step extends and does not repeat), the OCI spec `2026-09-24-kissmirror-oci-design.md` (aliases, which apply here too), the defaults spec `2026-09-25-kissmirror-defaults-first-run-design.md` (the catalogue, `init` and `presets`, which this step adds entries to), and the apt spec `2026-09-25-kissmirror-apt-design.md` (step 5, whose lookup shape this step reuses).

---

## 1. Goal

`kissmirror serve` becomes a pull-through cache for apk: `apk update` and `apk add` on Alpine Linux and on Wolfi, in CI jobs and in Dockerfiles, go through the mirror to `dl-cdn.alpinelinux.org` and `packages.wolfi.dev`. A package file is fetched once, verified against the index the mirror served, and served from disk after.

## 2. Principles, in addition to step 1's

- **`APKINDEX.tar.gz` is the anchor.** It is the only mutable object of a repository that matters: it names every package file with its size and a checksum. The mirror revalidates it and verifies every package file it stores against an index it served.
- **Signatures pass through.** The mirror never re-signs and never verifies a signature. It reads the index for its table and serves the file as the upstream wrote it; `apk` verifies it with the keys in `/etc/apk/keys`, as it would against the upstream.
- **One engine change: a format-supplied verifier.** An apk index gives no hash of the whole package file (§4.4), so the fill's `"<algo>:<hex>"` check cannot express what must be verified. The engine gains a streaming verifier that a format supplies (§6). Everything else is what the engine already has; apk's code lives in new files and the other shared files only gain lines.
- **Read-only.** Hosted apk repositories, with their generated and RSA-signed indexes, are a later step. A write answers 405 with the read-only line of the npm spec §4.

## 3. Scope

In: the repository layout `<dir>/APKINDEX.tar.gz` and `<dir>/<name>-<version>.apk` under any path prefix, which covers Alpine (`<branch>/<section>/<arch>/`) and Wolfi (`<arch>/`); apk v2 package files and v2 indexes signed RSA-SHA1 (`.SIGN.RSA.`, Alpine) or RSA-SHA256 (`.SIGN.RSA256.`, Wolfi), which is what apk-tools 2 and apk-tools 3 fetch from both upstreams today; signing keys, release files (`releases/`: minirootfs tarballs, ISOs, `latest-releases.yaml`) and other files beside the repositories; two presets and two catalogue entries (§5.1); guides for Alpine, Dockerfiles, Wolfi and a private repository; matrix rows; dashboard, `/_status`, admin UI and metrics counting the format like the others.

Out: hosted repositories and signing; apk v3 (ADB) indexes and packages, which neither upstream publishes (checked 2026-09-25 on Alpine 3.24, edge and Wolfi: gzip v2 files only), and whose index entries, if they appear, are handled by §4.4 step 5; postmarketOS and other apk distributions as tested presets (they work as the user's own `apk` repos); `apk.cgr.dev` and other authenticated Chainguard repositories as presets; signature verification by the mirror.

## 4. Routing

An `apk` repo is served under `/<repo>/` on the main listener, plus its aliases. A path below the prefix maps one to one onto the same path under the upstream's URL, as for raw (step-1 spec §8.5) and apt: the key is the decoded path, and the upstream URL is built from the key, never from the request's spelling. A path that fails `store.ValidateKey` answers 400 before any upstream call. `GET` and `HEAD` are served; any other method answers 405 with `Allow: GET, HEAD`.

### 4.1 Path classes

The format sorts each path into one class, in this order. `<dir>` is everything before the last segment, possibly empty.

| Class | Paths | Served as | Store kind, key |
|---|---|---|---|
| **listing** | ends in `/` | pass-through, never cached | – |
| **index** | `<dir>/APKINDEX.tar.gz` | revalidated object (§4.2) | `page`, the path |
| **package** | `<dir>/<file>.apk` | immutable file verified through a held index of the same `<dir>` (§4.4) | `file`, the path |
| **other** | anything else: `wolfi-signing.rsa.pub`, `releases/…`, `MIRRORS.txt`, `last-updated` | revalidated object, as raw | `raw`, the path |

### 4.2 Index files

`APKINDEX.tar.gz` is a revalidated object in the step-1 sense: fresh for the upstream's `ttl` (default `5m`, §5.2), revalidated with `If-None-Match` or `If-Modified-Since` when stale, served stale when the upstream fails and a copy is held, remembered as not found for `not_found_ttl`. `Cache-Control: max-age` is capped at the `ttl`. The upstream's own cache headers do not shorten it: Wolfi answers `Cache-Control: no-store`, and the `ttl` rules.

Each time the mirror serves an index, it notes the generation (the sha256 of the stored bytes) for the repo, upstream and `<dir>`. A repo keeps the generations it served since start, newest first, bounded to the last 8 per `<dir>`.

### 4.3 The index reader

An `APKINDEX.tar.gz` is a concatenation of gzip members: the first holds a tar entry `.SIGN.RSA.<key>.rsa.pub` or `.SIGN.RSA256.<key>.rsa.pub`, the second a tar with `DESCRIPTION` and `APKINDEX`. The reader skips the members until the tar that holds `APKINDEX` (so an unsigned index, one member, reads too), and parses its stanzas: blank-line separated, one `<letter>:<value>` per line. It keeps, per stanza, `P` (name), `V` (version), `A` (architecture), `S` (size in bytes) and `C` (checksum); every other field is ignored. The file name of a stanza is `<P>-<V>.apk`.

A stanza whose `C` is `Q1` followed by 28 base64 characters decoding to 20 bytes gives a SHA-1. A stanza with any other `C` form, or without `S`, is kept out of the table with one `info` event per repo and index generation (§4.4 step 5 then applies to its file). Decompression is bounded like apt's (`indexTextBound`, 16 times `apk.index_cache`); an index past the bound, or that does not parse, is skipped as a lookup source with an event, and its bytes are still served, since the mirror serves an index as the upstream wrote it.

### 4.4 Package files

A hit is served from the store with no index read, keeping `sendfile`, ranges and HEAD. On a miss:

1. **Candidates.** The generations of §4.2 held for the same `<dir>`, newest first, across the repo's upstreams in order.
2. **Tables.** Each candidate is parsed (§4.3) into a table from file name to (size, SHA-1). Tables live in an in-memory LRU keyed by the index's sha256, so an entry never goes stale; the LRU is bounded by `apk.index_cache` (§5.2), counted as the bytes of keys and values. An index evicted from the store by cleanup is dropped as a candidate.
3. **First match.** The first table that lists the file name gives the upstream (the one whose index it is), the URL (`<upstream url><path>`) and the expected size and SHA-1, which `Resolve` hands to the fill with the verifier of §6.
4. **Mismatch.** A fill that fails the verifier answers 502, stores nothing, counts in `kissmirror_hash_mismatch_total` and records a `warn` event, as for every other format.
5. **No match.** The file is proxied from the first upstream in order (the pin rule of §5.3 applies) with `ServePassthrough`: streamed to the client, not stored, counted as `passthrough`, with one `info` event per repo and path per start. `apk` still verifies it against its own index. This covers a client whose index did not come through the mirror, and an entry of §4.3 with no usable checksum.

### 4.5 The apk verifier

An apk v2 package file is three gzip members: the signature, the control part (`.PKGINFO` and scripts), and the data. The index's `Q1` checksum is the SHA-1 of the control member's compressed bytes; `.PKGINFO`'s `datahash` is the sha256 of the data member's compressed bytes (both checked against the live CDN on 2026-09-25). The verifier, fed the bytes in order:

- counts them, and fails when the total is not the index's `S`;
- inflates the first member only to find where it ends, and the second only to find where it ends and to read `datahash` from `.PKGINFO` (a few KB); inflation is bounded to 1 MiB per member, past which the file fails;
- computes the SHA-1 of the second member's bytes, and fails when it is not the index's `Q1`;
- computes the sha256 of every byte after the second member without inflating it, and fails when `datahash` is present and differs;
- fails when fewer than three members are found, or when the data member is followed by anything but its own end.

A `.PKGINFO` without `datahash` (packages older than apk-tools 2.4) is checked on size and `Q1` only. The sidecar records `verified: apk`.

### 4.6 Other files

Signing keys and the other files an upstream keeps beside its repositories are revalidated objects exactly like raw files, so a CI job with no internet access fetches the key through the mirror too: `<mirror>/wolfi/wolfi-signing.rsa.pub`, `<mirror>/alpine/v3.24/releases/x86_64/alpine-minirootfs-3.24.0-x86_64.tar.gz`.

## 5. Configuration

### 5.1 Presets and catalogue entries

```yaml
presets:
  dl-cdn.alpinelinux.org: { format: apk, url: https://dl-cdn.alpinelinux.org/alpine/, ttl: 5m }
  packages.wolfi.dev:     { format: apk, url: https://packages.wolfi.dev/os/, ttl: 5m }
catalogue:
  alpine:
    format: apk
    note: Alpine Linux, every branch (v3.x, edge) and section (main, community, testing)
    upstreams: [{ preset: dl-cdn.alpinelinux.org }]
  wolfi:
    format: apk
    note: Wolfi, Chainguard's rolling apk distribution; point apk at /wolfi
    upstreams: [{ preset: packages.wolfi.dev }]
```

| Repo | Client URL | Covers |
|---|---|---|
| `alpine` | `<mirror>/alpine/<branch>/<section>` | Alpine packages and `releases/`, every architecture |
| `wolfi` | `<mirror>/wolfi` | Wolfi `os`, every architecture; its key at `<mirror>/wolfi/wolfi-signing.rsa.pub` |

Following the defaults spec, a catalogue entry exists only once listed under `repos:`; `kissmirror presets` and `kissmirror init --formats apk` pick both entries up with no code of their own. Neither host redirects package downloads, so neither has `file_hosts`; the live suite asserts it (§9), so a change shows as a failing row, not as an egress refusal in production. Names are frozen once released.

### 5.2 Format-specific keys

| Key | Where | Meaning |
|---|---|---|
| `format: apk` | repo | this format |
| `ttl` | preset or upstream | freshness of index-class and other-class objects; package files are immutable. Default `5m` |
| `not_found_ttl`, `file_hosts`, `auth`, `names`, `aliases` | as step 1 and the OCI spec | unchanged |
| `apk.index_cache` | top level | the LRU of §4.4; a size, default `64MiB` (Wolfi's index of about 112 000 packages costs about 10 MB) |

```yaml
apk:
  index_cache: 64MiB
```

Validation (`internal/config/apk.go`) fails the start on a non-positive or unparsable `apk.index_cache` with a key-named message.

### 5.3 Private repositories and pins

Signed apk indexes cannot be merged, so a company apk repository is **its own repo**, added as its own line in `/etc/apk/repositories`:

```yaml
repos:
  alpine:
  acme-apk:
    format: apk
    upstreams:
      - name: company
        url: https://apk.corp/
        auth: { username: ci, password_file: /etc/kissmirror/apk-password }
```

An `apk` repo with several upstreams follows raw's rule for index-class and other-class paths: an upstream whose `names` match the full path (`v3.24/acme/*`) is asked alone, even while it is down; a path matched by none goes to the first upstream that has it. A package file follows the upstream whose index listed it (§4.4). The deny list matches the package name (`P`, from `PackageName`, §6) for package files and the file name for every other path.

## 6. Engine and internal components

**The engine change** (`internal/cache`). `FileRequest.Resolve` may return, beside the URL and the hash string, a **verifier**: a value with `Write([]byte)` fed every byte of the fill in order and `Verify() error` called at the end. It takes the place of the `"<algo>:<hex>"` check and uses the same gate: `withheld` holds the last byte of a declared body from the readers until `Verify` returns nil; a non-nil error discards the file, counts in `kissmirror_hash_mismatch_total`, records the event and fails the fill, exactly as a hash mismatch does. The verifier names itself (`verified` in the sidecar). A fill with neither a hash nor a verifier behaves as today. No other format changes.

**`internal/format/apk`**: `New(format.Deps)`; `handler.go` (the classes of §4.1 and the dispatch), `index.go` (the reader of §4.3), `lookup.go` (the generations, the candidates and the LRU of §4.4), `verify.go` (§4.5), `package.go` (`PackageName`: the name `P` of a package key, found by the index table that listed it or, for a key no held table lists, by cutting `-<version>-r<n>.apk`), `guides.go` with `guides/`, a fake-upstream harness and the fuzz tests.

**Shared files, lines added only**: `internal/config/config.go` (`FormatAPK`, the `apk` block's field), `internal/config/apk.go`, `internal/config/resolve.go` (the format check, the default `ttl` of 5m), `internal/config/defaults.yaml` (two presets, two catalogue entries, the `apk` block), `internal/config/show.go`, `cmd/kissmirror/formats.go` (the registration), the e2e harness (the fixture's start and the preset overrides).

**Dashboard, `/_status`, metrics, admin**: nothing format-specific. The `apk` repos appear with hits, misses, stale answers, pass-through, bytes and upstream health like the others; the admin UI's objects, search, purge and invalidate act on the keys of §4.1. Invalidating an index makes the next request revalidate it; its package files stay.

**For the firewall step**: the identity of a package file (`P`, `V`, `A`, the purl `pkg:apk/<distro>/<P>@<V>?arch=<A>`) is in the table that listed it; the firewall step reads it from there. This step does not build it.

## 7. Guides

One template per environment, rendered for the instance and served at `/_guides/apk/<env>` and by `kissmirror client-config --repo <repo> --env <env>`:

| Env | Snippets | Content |
|---|---|---|
| `alpine` | `repositories.alpine`, `apk.check` | the `/etc/apk/repositories` lines for `main` and `community` on the image's branch (`v$(cut -d. -f1,2 /etc/alpine-release)`, or `edge`); `apk update` as the check |
| `dockerfile` | `dockerfile.alpine` | `ARG APK_MIRROR=<mirror>`, one `sed` rewriting `https://dl-cdn.alpinelinux.org/alpine` to `${APK_MIRROR}/alpine` in `/etc/apk/repositories`, `apk add --no-cache`, then an optional line restoring the original file so the final image does not carry the mirror's URL |
| `wolfi` | `repositories.wolfi`, `dockerfile.wolfi` | the same for `wolfi-base` (`https://packages.wolfi.dev/os` → `<mirror>/wolfi`), the key fetched through the mirror into `/etc/apk/keys/` for an image that does not carry it |
| `private` | `repositories.private` | a company repo as its own repo (§5.3): the added `repositories` line and its key in `/etc/apk/keys/` |

Every guide's pitfalls say: `apk add --no-cache` still fetches the index through the mirror, which is what makes the packages cached; an image whose index was fetched elsewhere gets its packages proxied, not cached (§4.4 step 5); `http://` works, since apk verifies signatures itself; the mirror's URL is baked into a layer unless the restore line runs.

## 8. Offline fixture and client matrix

### 8.1 Fixture

A static repository is committed under `test/e2e/fixture/apk/`, a few KB: two tiny packages in `x86_64/` and `aarch64/`, in two generations (`g1`; `g2` adds release `-r1` of one package and drops its `-r0`, as a push upstream does); one index tree signed RSA-SHA1 (the Alpine form) and one signed RSA-SHA256 (the Wolfi form); the test key pair's public half. `gen.sh` beside it regenerates the tree with `abuild`, `apk index` and `abuild-sign` in a pinned Alpine container (`openssl` for the RSA-SHA256 signature if `abuild-sign` in that image cannot make it); it is run by hand and its output is committed, so the test suite needs no crypto library and the repository stays reproducible. A tampered copy of one package (a data byte flipped, size kept) is committed beside it for acceptance item 2.

`test/e2e/fixture/apk.go` serves the Alpine layout (`<branch>/main/<arch>/`) and the Wolfi layout (`<arch>/`) under one prefix per row family, so that counters stay separate, and switches a family from `g1` to `g2`, or to the tampered package, on a control request. The harness points both presets at it.

### 8.2 Client matrix

Rows appended at the end of `test/e2e/matrix.yaml`. Each row writes `/etc/apk/repositories` naming the **real** host with the fixture's key in `/etc/apk/keys/`, runs its guide's snippets verbatim (so the rewrite itself is under test), then `apk update` and `apk add`, and a second container's `apk add`, which must fetch no package file from the fixture:

- Alpine 3.21 and 3.22 (apk-tools 2), 3.23 and 3.24 (apk-tools 3); 3.22 and 3.24 are the quick tier, one per apk-tools major;
- `apk-arm64`: Alpine 3.24, `arch: arm64`;
- `apk-wolfi`: `wolfi-base`, through the RSA-SHA256 index;
- `apk-dockerfile`: `docker build` with the Dockerfile guide;
- `apk-push`: `update` and `add` on `g1`, the fixture switches to `g2` with the preset's `ttl` at 0, `update` and `add` again; asserts the new release was installed and stored, and that the `g1` package stored earlier is still served;
- edge, nightly, never blocking: Alpine `edge`.

The client support policy of step 1 §11.7 applies: a row is added with an Alpine release and removed at the end of its support.

## 9. Testing and acceptance

Unit tests, in the format's own harness against a fake upstream:

- The index reader: signed and unsigned indexes, RSA and RSA256 signature members, stanzas with missing `S` or another `C` form, CRLF, the decompression bound; a fuzz test.
- The verifier: a good package; a wrong size; a bad `Q1`; a bad `datahash`; no `datahash`; a truncated file; two members; four members; a data byte flipped; a control member past the inflation bound; bytes fed in chunks of every size from 1; a fuzz test.
- Path classes: a table over both layouts, and invalid keys answered 400.
- Lookup: the newest generation first, an older generation still found, the upstream of the listing index used, LRU eviction under `index_cache`, an index evicted from the store dropped as a candidate, an unlisted file proxied and not stored, a mismatch answered 502 with nothing stored.
- Index files: revalidation, 304, `no-store` from the upstream ignored, stale serving while the upstream is down with package files still served.
- `PackageName` for listed and unlisted keys.
- Configuration: the presets and catalogue entries, `apk.index_cache` validated, `init --formats apk` and `presets` list both entries, `config show`.
- The engine: a fake verifier holds the last byte from concurrent readers until `Verify`; a failing `Verify` discards the file and counts the mismatch; a fill with a hash and no verifier is unchanged.

End to end: the fixture and rows of §8.

Live, nightly, opt-in: a real `apk update` and `apk add` of a small package through `alpine` (3.24 and `edge`) and `wolfi` with the real keys, asserting that no package download was redirected to another host.

Acceptance:

1. Every blocking matrix row is green, and each row's second install fetched no package file from the fixture.
2. A package file altered on the fixture between two fills is refused with 502, and the good copy keeps serving.
3. `apk-push` is green.
4. A `docker build` of an Alpine image with the Dockerfile guide, run twice with `--no-cache`, fetches no package file from upstream the second time.
5. Hits keep `sendfile` (the step-1 test extended to an `.apk`).
6. The dashboard, `/_status`, `/_metrics` and the admin UI count and list the `apk` repos like the others.
7. `kissmirror config check` refuses a bad `apk.index_cache` with a key-named message.

## 10. Departures from earlier documents

| Earlier | Now |
|---|---|
| Step-1 spec §14 item 6: apk with presets for Alpine | Two presets and catalogue entries: Alpine and Wolfi |
| Step-1 spec §14 order: apt, RPM, apk | apk is step 6, before RPM and Maven (decision of 2026-09-25) |
| apt spec §2: "No engine change" | The engine gains a format-supplied streaming verifier (§6), because an apk index hashes the control part, not the file; RPM and Maven may use it too |
| VISION §3 rates apk proxying "easy" | Easy once the verifier exists: the index is mutable and hashes part of the file only |

## 11. Assumptions

- `apk`, in every version of §8.2, fetches `APKINDEX.tar.gz` before installing from a repository and verifies the package's control checksum against it; the mirror's cache relies on the first and apk enforces the second.
- Alpine and Wolfi never publish different bytes under one package file name: a rebuild bumps the release number. If one did, a cached copy would be served on a hit and `apk` would report a checksum error until an operator invalidates the file (§4.4, hits read no index); the `apk-push` row covers the documented case, not this one.
- The preset hosts keep serving v2 indexes and packages without redirecting package downloads; the live suite is the check.
- The trusted network of step 1 holds: the mirror is anonymous read until the auth step.
