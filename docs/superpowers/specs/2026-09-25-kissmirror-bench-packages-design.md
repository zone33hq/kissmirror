# KissMirror bench: the npm, pypi and apt scenarios

Date: 2026-09-25. Status: approved; drafted code first as Plan M and amended after its review (§10, which wins over the sections above where they differ).

## 1. Why

The load generator measures raw files (step 1) and container images (the OCI
scenario, `2026-09-25-kissmirror-bench-oci-design.md`, first record
`bench/results/archive/358c443-dirty-2026-09-25-oci.md`: 9.5 Gbit/s over HTTP and
HTTPS, link-bound). The three package formats the mirror also serves have no
figure. A survey of the code (2026-09-25) found where they differ from raw:

- **Files are raw.** npm tarballs, `.deb`s, wheels and sdists are immutable
  objects served with `sendfile`, as raw files and OCI blobs are. A bench of
  them alone would measure the link again.
- **Metadata is not.** A hit on package metadata does work per request:
  - **npm:** a packument is served from an in-memory render cache of 256
    documents or 128 MiB (`internal/format/npm/page.go`, `npm.go`), with every
    `dist.tarball` spliced to the client's base URL on each hit
    (`document.go`, `writeExpanded`); documents over 1 MiB render four at a
    time (`flight.go`). Beyond the cache, a hit re-reads the stored document,
    validates the JSON and renders again. Real packuments reach 11 MB
    (`@types/node`) and 16 MB (`typescript`), so about ten of them fill the
    cache.
  - **pypi:** a project page is served from a render cache of 256 entries with
    no byte bound (`internal/format/pypi/page.go`, `lru.go`); beyond it, a hit
    re-reads and re-parses the page.
  - **apt:** `InRelease` is read whole into memory on every hit, and indexes go
    through an in-memory registry under a lock before `sendfile`
    (`internal/format/apt/handler.go`). A package requested before its suite's
    `InRelease` and `Packages` index were served since the mirror started is
    proxied and not stored (`lookup.go`, `readable`), so a client must behave
    like `apt-get update` first.

So these scenarios measure metadata service: requests per second and latency
of metadata hits, inside and beyond the render caches, next to the file
throughput a real install also needs.

Decisions taken with the user (2026-09-25): all three formats in one spec and
one plan; generated upstreams shaped by profiles of real packages, as for OCI;
the OCI scenario is not refactored.

## 2. Shape

`loadgen seed|cold|run --format npm|pypi|apt`, with the same phases, flags and
rules as the OCI scenario (bench OCI spec §2, §5): each phase owns the
upstream's lifetime; `seed` fills the warm set and exits; `cold` serves the
tree and storms a fresh round (`--round`, default the next); `run` measures
warm installs with no upstream running. `--mirror` is the mirror's base URL
and `--prefix` the repo's path (`npm`, `pypi`, `apt` by default for the bench
repos, §7).

One interface, `pkgFormat`, in `test/bench/loadgen/pkg.go`, is what differs
per format:

- `generate(tree, profile, set, copies, seed) → pkgTree`: write the upstream's
  files and the tree manifest for a set (`warm` or `cold<R>`);
- `handler(tree) → http.Handler`: serve the tree as the upstream, counting
  every request by method and path (`/_seed/counts`, as the OCI registry);
- `install(ctx, client, pkg) → []fetch`: one install of one package, as the
  client does it (§4), with each request classed `metadata` or `file`;
- `prepare(ctx, client) → []fetch`: what a client does once before installs
  (apt's update, §4.3; nothing for npm and pypi).

One driver, `pkg_phases.go`, runs `seed`, `cold` and `run` for any
`pkgFormat`. The fetch type, the histograms, the per-class rows, the metrics
scrape and deltas, the warnings and the JSON follow the OCI scenario's, so
`report.py` renders them with the same code. Files per format:
`npm_*.go`, `pypi_*.go`, `apt_*.go` (profile and generator, upstream,
install).

## 3. Profiles and generation

### 3.1 Profiles

`test/bench/loadgen/profiles/<format>.json` and `<format>-small.json`,
committed and embedded, versioned (`"v": 1`), with `source` lines saying what
was recorded, from where and when. Recorded once from the public registries
(no quota applies to metadata reads there):

- **npm** (`npm.json`): about twelve packages across the range: small
  (`lodash`, `express`, `chalk`), mid (`react`, `webpack`, `eslint`), the
  large packuments (`@types/node`, `typescript`, `next`, `aws-sdk`) and scoped
  ones (`@babel/core`, `@angular/core`). Per package: the number of versions,
  the full and abbreviated document sizes, the size of the latest version's
  tarball. `npm-small.json`: five small ones.
- **pypi** (`pypi.json`): about ten projects: `requests`, `urllib3`,
  `numpy`, `pandas`, `django`, `boto3` and `botocore` (pages with thousands of
  files), `cryptography`, and one heavy wheel (`torch`, about 800 MB for
  `cp312` `manylinux x86_64`). Per project: files on the page, the PEP 691
  JSON page size, the chosen wheel's size and its `.metadata` size.
  `pypi-small.json`: five small ones.
- **apt** (`apt.json`): one suite shaped like Ubuntu `noble` `main`
  `binary-amd64`: the number of `Packages` entries, the uncompressed and gzip
  sizes of `Packages`, the size of `InRelease`, and a sample of `.deb` sizes
  (about fifty, spread across the distribution). `apt-small.json`: the same
  suite scaled to a few hundred entries.

### 3.2 Generation

Deterministic from `(seed, set, copy, package)`, streamed, skipping what is
already on disk with the right size, and cleaning stale `.part` files, as the
OCI generator does. Files are pseudo-random bytes of the recorded sizes with
the right names; the mirror never opens them.

- **npm:** copy `c` of package `p` is `bench<c>-<p>` (scoped:
  `@bench<c>/<name>`). Its full packument has the recorded number of versions,
  each with `dist.tarball` on the upstream's own `host:port` and
  `dist.integrity` (sha512) and `dist.shasum`; the document is padded (in a
  `description`-like field per version) to the recorded full size. The
  abbreviated document is derived the way the registry does it. Only the
  latest version's tarball is a real file; the others are listed, never
  requested.
- **pypi:** project `bench<c>-<p>`; its PEP 691 JSON page lists the recorded
  number of files with `sha256` hashes and `core-metadata` hashes, file URLs
  on the upstream's host; only the chosen wheel and its `.metadata` are real
  files. The HTML form is also served (the mirror falls back to it only when
  asked; the bench asks for JSON, §4.2).
- **apt:** suite `bench<c>` of the round, component `main`, architecture
  `amd64`: `Packages` (plain and `.gz`) with the recorded number of stanzas,
  each with `Package`, `Version`, `Architecture`, `Filename`
  (`pool/main/…`), `Size` and `SHA256`; only the sampled packages' `.deb`
  files are real, the rest are listed. `Release` carries the `SHA256` table
  of the indexes; `InRelease` is `Release` inside a clearsigned framing with a
  fixed placeholder signature block (the mirror checks the framing only, spec
  of the apt step §2; no key and no keyring exist). `Acquire-By-Hash: yes`,
  with `by-hash/SHA256/<hex>` paths served. No xz: the table lists plain and
  `.gz` only.

The tree manifest is `manifest.json`, version 3, format-tagged, listing for
each package its metadata paths and file paths with sizes and digests.

## 4. One install

Every request is checked against the tree manifest: length always, digest on
metadata documents and, in `seed` and `cold`, on files. Clients have up to
three connections.

### 4.1 npm

`GET /<prefix>/<name>` with `Accept: application/vnd.npm.install-v1+json;
q=1.0, application/json; q=0.8, */*` (npm's own), then `GET` of the latest
version's tarball at the URL the document gives, rewritten by the mirror. The
tarball URL is taken from the document served, so the bench also checks the
rewrite points at the mirror.

`cold --lockfile` requests the tarballs only, as `npm ci` with a lockfile
does; the mirror then fetches the abbreviated document from upstream itself
(the npm spec's tarball resolution, `tarball.go`), which the counts must show once per package.

### 4.2 pypi

`GET /<prefix>/simple/<project>/` with pip's PEP 691 `Accept`
(`application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html;
q=0.2, text/html; q=0.01`), then the chosen file's `.metadata`, then the
wheel, both at the URLs the page gives.

### 4.3 apt

`prepare` is an update: `GET dists/<suite>/InRelease`, then
`Packages.gz` by the by-hash path `InRelease` lists. An install is `GET` of one
sampled `.deb` by its `Filename`. Every client runs `prepare` once at the
start of each phase, because the cloud bench restarts the mirror between legs
and a restarted mirror needs the suite's update before a package miss can be
stored; hits need nothing. `seed` checks that every `.deb` it filled came back
`X-KissMirror-Cache: hit` on the verified sample, so that a proxied (not
stored) answer never passes for a fill.

## 5. Phases and figures

- **seed:** every package of the warm set once (npm: document and tarball;
  pypi: page, metadata, wheel; apt: update, then every sampled `.deb`), then a
  verified sample that must be all hits.
- **cold:** storm (all clients on the same packages, package after package)
  and spread (one client per package at most), as OCI. Upstream fetches per
  path: more than one GET fails the phase, none fails it as "already cached"
  unless installs failed, in which case the failure is the error (bench OCI
  spec §5.2 as amended). For apt, `InRelease` and the index are fetched once
  for the whole storm.
- **run:** clients loop installs of random warm packages (seeded) for
  `--duration`.

The table has two rows, **metadata** (requests/s, bytes, p50/p95/p99, errors)
and **file** (requests/s, MB/s, p50/p95/p99, errors), and the headline is
**metadata requests/s with its p99**, then **installs/s** (whole installs over
the duration, which for these formats are short) and file throughput. Per
package: installs, mean and p95 install time, bytes. Warnings, stored and
rendered, not failing: a package with no completed install; cut bytes above
10 % of file bytes; the mirror's counters showing anything but hits for the
repo's format over the window (bench OCI spec, final review I1).

## 6. The render caches

The working set decides whether npm and pypi metadata hits come from the
render caches or are re-rendered: `--copies` scales it. The report states the
working set of the run (npm: distinct documents and their total size against
256 documents and 128 MiB; pypi: distinct projects against 256), read from
the tree manifest, and says `inside the render cache` or `beyond it`. The
mirror exposes no render-cache counters today; adding them is a product
change outside this step.

Two named runs per format give the pair of figures that shows a cliff if
there is one:

- **fit:** `copies` such that the working set is well inside the cache (the
  default for `npm-small`, `pypi-small`);
- **overflow:** `copies` such that it is at least twice the cache (npm: the
  full profile at `--copies 2` is several hundred MiB of documents; pypi:
  `--copies 30` of the full profile is 300 projects).

apt has no render cache; its figure is `InRelease` and index service under
load, and `.deb` throughput.

## 7. Where it runs

- **Laptop:** `make bench SCENARIO=npm|pypi|apt` with the small profiles
  (`CLIENTS` 50, `DURATION` 30s, `COLD_CLIENTS` 20); `WORKING_SET=overflow`
  selects the overflow copies. `local.sh` writes the bench repo (`npm`,
  `pypi` or `apt`, format as named, the seed as upstream, `ttl: 8760h`).
- **Cloud:** `SCENARIO=npm|pypi|apt` in `bench/scaleway/run.sh`, full
  profiles, `CLIENTS` 50, `DURATION` 300s, both legs; `WORKING_SET=overflow`
  as above. Results in `bench/results/<version>-<date>-<format>.md`
  (`-overflow` appended for that run). `SCENARIO` must match between
  `provision`, `seed` and `bench`, and the client's tree directory is
  per-scenario (`/root/bench/tree-<scenario>`), which also closes the OCI
  review's deferred minor M2.
- **Internal network:** as for OCI, later, from the private repository.

## 8. Tests

- **Unit, per format:** generation is deterministic and consistent (every
  listed digest and size matches the file; npm integrity and shasum, pypi
  sha256 and metadata hashes, apt `Release` table against the indexes);
  rounds are disjoint; the upstream serves what the mirror expects (npm
  abbreviated versus full by `Accept`, scoped names with `%2f`; pypi JSON and
  HTML; apt by-hash paths and the clearsigned framing); one install against
  the upstream directly, request by request.
- **The driver:** storm, spread, the fetch-count rules, the warnings, the
  render-cache statement, with fabricated counts as in the OCI tests.
- **Integration** (`bench` build tag, the built binary): per format, a tiny
  profile through seed, cold (one fetch per path) and run (no errors, only
  hits); for apt, the mirror restarted between cold and run, to prove the
  update-first rule.
- **OCI and raw unchanged:** their tests pass untouched.

## 9. Not in this step

npm `audit`, search and other forwarded services; conditional requests
answered 304 (CI caches usually start empty); xz, bz2 or zstd indexes; real
`npm`, `pip`, `uv` or `apt` clients as the load (the e2e matrix runs them);
render-cache counters in the mirror; pypi HTML pages as the load; source
packages and `Sources` indexes for apt.

## 10. Amendments after the draft and its review (2026-09-25)

The draft (Plan M; letters K and L belong to the auth and apk plans) was
reviewed whole; these amendments record what it settled. They win over §1–§9.

- **§2, the interface as built.** `generate(g, profile, set, copies) →
  (packages, shared objects)`; `handler(tree, manifest)`, wrapped by a counting
  upstream the driver owns; `prepare(ctx, client, shared)`; plus
  `defaultProfile`, `repoYAML`, `renderCache`, `lockfile`, `readProfile`;
  formats register from an `init()`. The driver is split by responsibility
  (`pkg.go`, `pkg_gen.go`, `pkg_upstream.go`, `pkg_client.go`, `pkg_seed.go`,
  `pkg_cold.go`, `pkg_run.go`, `pkg_report.go`). `loadgen repo-config` (and
  `--entry`, the entry alone for a `repos:` map) is the scripts' single source
  of the bench repo; `seed --working-set fit|overflow` computes the copies.
  `report.py` renders package runs in code of their own.
- **§3.1, profiles as recorded.** npm: twelve packages; `npm-small` = lodash,
  express, chalk, @babel/core, @angular/core. pypi: ten projects including
  certifi; the torch wheel is 554.6 MB; fields `versions`, `wheel_tag` and
  `metadata`. apt: noble `main` amd64, 6099 stanzas, `Packages` 7165069 bytes
  (1808488 gzipped), `InRelease` 255850 bytes, 51 quantile samples of `.deb`
  sizes without the extreme tail (largest sampled 22 MB); `apt-small` = 300
  stanzas, 15 samples and the full-size `InRelease`.
- **§3.2, generation.** npm names `bench<c>-<p>` and `@bench<c>-<scope>/<name>`
  (so two scoped packages of one scope stay distinct), `cold<R>-bench<c>-…` in
  round R; the abbreviated document is padded with dependencies, the full one
  with descriptions; `dist.tarball` carries a placeholder the upstream replaces
  with the host it was asked at. pypi pages are compact with sorted keys,
  padded through provenance strings, with relative links; the tree also holds
  the page as the mirror renders it (`served.json`), which installs compare
  byte for byte. apt stanzas also carry SHA1 and SHA512; `InRelease` reaches
  its size through an MD5Sum section of padding; the gzipped index is within
  about 1 % of the recorded size. Copies of a set share their files through
  hard links (content keyed by package and size, not copy), so an overflow
  tree costs documents, not files, on the client; the mirror still stores one
  file per package. Generation checks free space first (estimate plus 10 %)
  and writes `manifest.json` and the reports atomically.
- **§4.** Metadata is hashed on every request, warm runs included; files in
  seed and cold only. **§4.2:** pip's `Accept` has `v1+html; q=0.1`; the order
  is page, `.metadata`, wheel; `.metadata` counts as metadata. **§4.3:** an
  install is `InRelease`, the `Packages.gz` by-hash index, then three `.deb`s
  (small, middling, large), all measured; `prepare` is the same update for
  every suite of the set, once per client per phase, unmeasured.
- **§5, figures.** The headline is a **metadata-only** warm measurement
  (`run --metadata-only`: each client loops the install's metadata requests
  only); whole installs give installs/s and file throughput. The report states
  the link ceiling of each figure and warns when a figure is within 10 % of
  it; the share of the link counts metadata and file bytes. A cold round is
  "already cached" only when none of its upstream paths was fetched; a partial
  fetch, or a fetch outside the round, fails and lists the paths.
- **§6, overflow.** The fewest copies whose rendered documents reach twice the
  cache, by count or bytes: npm.json 6 copies (bytes), pypi.json 52 (count),
  the small profiles 103. Under uniform choice about `1 − cache/working set` of
  the hits re-render, not all of them. "--copies 2" and "--copies 30" are
  dropped.
- **§7, where it runs.** Laptop and cloud run metadata-only then whole
  installs, each for `DURATION` (cloud 300 s each). `bench` takes the profile
  and working set from what was seeded and stops if the environment names
  others. After Plan I the cloud server's config lists the demo repos beside
  the bench repo; for `SCENARIO=pypi` the bench entry replaces the demo
  `pypi`. The scaleway README gives the disk each profile and working set
  needs, client and server. On the cloud the full npm and apt profiles are
  link-bound even metadata-only; run the small profiles too for a request-rate
  figure.
- **§8.** `TestRunOCIRefuses` uses an unregistered name instead of `apt`; the
  integration test restarts the mirror between cold and run for every format;
  apt adds a test of the update-first rule across a restart.
- **§5 and §7, after the re-review: CPU per request on the cloud.** The mirror
  sends metadata uncompressed, so on a 9.6 Gbit/s link even the metadata-only
  figure is capped by bytes: about 296 requests/s for npm, 1833 for pypi,
  1160 for apt, 2855 for npm-small, 4066 for pypi-small and 6960 for
  apt-small, which the laptop already exceeds. Re-rendering costs server CPU,
  so the cloud bench captures the server's CPU (`sar -u`) for every measured
  run, in every scenario, and reports the mean cores busy and, for package
  formats, **CPU-seconds per 1000 metadata requests** (and per install). That
  figure, compared between the fit and overflow records, is how the cloud
  shows a render-cache cliff that the link hides. No fixed-rate mode. (Outside
  the bench: npm clients ask for gzip and the mirror answers uncompressed.)
