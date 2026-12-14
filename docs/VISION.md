# KissMirror — Vision & Intent

> Status: the intent this project started from, written 2026-09-18 and kept
> as history. What was built is in [README.md](../README.md); the design of
> each step is under [superpowers/specs/](./superpowers/specs/), and §15 of
> the step-1 spec lists where the build departed from this document.

---

## 1. One-line pitch

**A simple, quota-free, self-hosted artifact repository: a single binary that stores artifacts in S3, with a pull-through cache and hosting for PyPI, Maven, npm, OCI/Docker, apt, RPM, apk and raw. Air-gap transfer comes later.**

"80% of Nexus OSS: one binary, S3-native, no quotas, configured as code."

## 2. Origin: the real pain

- Many on-prem CIs use **Sonatype Nexus OSS/Community Edition** as a proxy cache and internal registry for **PyPI, Maven, npm, Docker and apt/raw**.
- The Community Edition now has usage quotas that a busy CI hits.
- There is **no easy replacement**, especially for Python. npm has Verdaccio. Everything else means one tool per format, which is 4–5 separate tools to run, patch, back up and monitor.
- Large uploads to a repository manager backed by S3 can be slow: a multi-gigabyte Docker layer reaches 100%, then stalls for minutes before it is accepted (see the "no copy after upload" rule in §6).

Short-term workaround, so this pressure doesn't rush the design: run **proxpi** (PyPI cache only) or **devpi** (cache plus private indexes). Use a persistent uv or pip cache on the CI runners.

## 3. Goals

1. **Replace Nexus OSS for a typical on-prem CI**: proxy (pull-through cache), hosted (internal publishing) and group (several repos merged behind one URL), for:
   - raw
   - PyPI
   - Maven
   - npm
   - OCI / Docker
   - apt
   - RPM (dnf/yum), for RHEL-family systems and images
   - apk, for Alpine images
2. **Operationally trivial:**
   - one static Go binary, with no JVM, no Elasticsearch and no embedded OrientDB
   - blobs in S3 (**KISS3**, the author's object-storage project, not public, or any S3-compatible store), content-addressed
   - a small metadata store: SQLite first, Postgres optional
   - HA by running stateless nodes behind a load balancer (target, not v1)
3. **Configuration as code:** repos, groups, cleanup rules and permissions in a YAML file kept in git. The UI is for browsing and search, not configuration.
4. **Cleanup as a first-class feature:** declarative retention ("keep last N snapshots", "delete if not downloaded in X days"), plus blob garbage collection. Disks filling up is a common Nexus complaint.
5. **Fast and correct for CI:**
   - cache 404s from upstream
   - when many clients request the same missing file at once, fetch it upstream only once
   - TTLs on metadata; artifacts are immutable and cached forever
   - Prometheus metrics
6. **Later: air-gap mode** (see §6), turning the tool into the "mirror → transfer → serve" product for disconnected environments.

## 4. Non-goals (scope-creep traps)

- Full Nexus/Artifactory parity: staging/promotion workflows, the Nexus REST API, a build-info database.
- Built-in vulnerability scanning. Integrate with Trivy or Grype through hooks instead.
- A rich admin UI.
- Every format under the sun. Eight formats first, and others (Go, Cargo, NuGet, Helm-as-index, …) only on real demand.
- SaaS / managed hosting (at least initially).

## 5. Formats: effort and pitfalls

| Format | Proxy | Hosted | Complexity | Est. effort (solo) | Pitfalls |
|---|---|---|---|---|---|
| **raw** | ✅ | ✅ | trivial | days | none; proves the storage core |
| **PyPI** | ✅ | ✅ (twine upload) | low | 1–2 weeks | PEP 503 HTML + PEP 691 JSON index; **PEP 658/714 `.metadata` sidecars** (without them pip/uv download whole wheels); rewriting `files.pythonhosted.org` URLs; yanked (PEP 592); `requires-python`; hash fragments; dependency-confusion protection when private and public packages are mixed (PEP 708) |
| **npm** | ✅ | ✅ (publish) | low–medium | 2–3 weeks | rewriting tarball URLs in package metadata; abbreviated metadata (`application/vnd.npm.install-v1+json`); scoped packages; dist-tags; `_authToken` auth |
| **Maven** | ✅ | ✅ | medium | 3–4 weeks | **caching 404s is critical** (Maven probes every repo); SNAPSHOT timestamped versions; merging `maven-metadata.xml` across group repos; checksum sidecars (.sha1/.md5/.sha256/.sha512) |
| **OCI / Docker** | ✅ | ✅ | medium–high | 4–6 weeks | OCI distribution spec; Docker Hub bearer-token auth; **Docker Hub rate limits** (the cache absorbs them); manifest lists / image indexes; chunked uploads; cross-repo blob mount; mutable tags (TTL); blob GC |
| **apt** | ✅ easy | ⚠️ harder | medium | 1–2 weeks proxy, +2–3 weeks hosted | hosted repos need Release/Packages/InRelease generated as one atomic snapshot; GPG signing; `by-hash` |
| **RPM** (dnf/yum) | ✅ easy | ⚠️ harder | medium | 1–2 weeks proxy, +2–3 weeks hosted | `repodata/repomd.xml` and checksum-named metadata; `mirrorlist=`/`metalink=` must be replaced by a fixed `baseurl` or they bypass the mirror; hosted repos need createrepo-style metadata and GPG signing. Essential for RHEL-heavy regulated buyers |
| **apk** | ✅ easy | ⚠️ harder | low–medium | about 1 week proxy | signed `APKINDEX.tar.gz`; very common as a base for container images; hosted repos need index generation and RSA signing |

**Suggested order:** core + raw → **PyPI** (the immediate pain) → **Maven** → npm → OCI → apt.

*Update 2026-09-18:* RPM and apk were added, because they are what Dockerfiles on RHEL-family and Alpine images install from. The current order is in §14 of the step-1 spec (`docs/superpowers/specs/2026-09-18-kissmirror-core-raw-pypi-design.md`).

**First useful release (v0.1):** core + raw + PyPI + Maven, in about 3 months.
**All eight formats:** about 45–65k LOC of Go, 7–10 months solo.

## 6. Shared core (where most of the effort goes)

- **Storage:** content-addressed blobs in S3 (KISS3) and a metadata database (SQLite → Postgres).
- **Repo model:** `proxy` / `hosted` / `group` for each format. Group repos are what make Nexus easy to use.
- **Cache behaviour:** metadata TTL, 404 caching, fetching each missing upstream file only once, handling upstream outages (serve stale).
- **Auth:** local users and tokens, per-repo read/write permissions, **LDAP and OIDC** (required for adoption in companies).
- **Cleanup / GC:** declarative retention plus mark-and-sweep of unreferenced blobs.
- **Observability:** Prometheus metrics, structured logs, audit log of writes and deletes.
- **Minimal UI:** read-only browse and search.
- **Migration:** a Nexus importer (later).

### Core design rule: no copy after upload, the commit takes O(1)

Nexus on S3 stalls after large uploads because it follows a filesystem pattern (write to a temp blob, then rename) on a store where rename is CopyObject + Delete: a full re-read and re-write of the blob, plus a re-hash, while the client waits for the final `PUT` with no bytes flowing.

KissMirror never does that:
- **Hash while streaming:** compute sha256 incrementally across `PATCH` requests. Go's sha256 state is `encoding.BinaryMarshaler`, so it can be persisted between chunks, even across nodes.
- **Stream straight into S3 multipart:** each `PATCH` becomes `UploadPart` calls (≥ 5 MiB, e.g. 64 MiB); the final `PUT` becomes `CompleteMultipartUpload`, which is metadata-only.
- **Never move blobs:** store the blob under an upload-ID key; the metadata DB maps `digest → storage key`. Content addressing lives in the index, not in the S3 key. No CopyObject, ever.
- **Deduplicate first:** `HEAD /blobs/<digest>` and cross-repo mounts are answered from the index.
- **Proxy side:** on a cache miss, stream to the client while writing to the cache (tee). Never download fully and then serve.
- The same path applies to every format (Maven/npm publishes, PyPI uploads, large raw files).

**Acceptance test:** push a 4 GiB layer on HDD-backed storage; time from last byte sent to `201` < 1 s.

### Air-gap mode (later, the differentiator)

A caching proxy is useless *inside* an air gap, because there's no upstream. On the connected side, though, it solves the hardest problem of air-gap mirroring: **knowing which subset to mirror** (you can't mirror all of PyPI or npm; they're tens of terabytes).

1. **Record:** point dev and CI builds at the proxy on the connected side. It records exactly which files were really requested, with the right platforms, Python versions and optional extras. No need to reproduce pip's, npm's or Maven's resolvers.
2. **Bundle:** export that set as a signed, content-addressed bundle (full or incremental), with provenance and an audit trail. It must work through a one-way data diode.
3. **Replay:** import on the disconnected side into a read-only instance that serves the same protocols.

Each format adapter therefore has two modes: *record via proxy* and *replay from bundle*.

## 7. The KISS philosophy applied

- One binary, one YAML config, one S3 bucket.
- Stateless nodes; HA comes from the storage layer, not from a clustered database.
- No feature that needs a second service to run (no Elasticsearch, no Redis).
- Honest, documented limits (see §4).
- Sibling of **KISS3** (object storage): KissMirror works on any S3, and on KISS3 in particular.

## 8. Open questions

- License: Apache-2.0 vs AGPL. *Resolved: Apache-2.0 ([LICENSING.md](../LICENSING.md)).*
- Metadata store: SQLite-only v1, or Postgres from the start for HA?
- Should blobs live only in S3, or also on local filesystem for tiny installs?
- Where KissMirror stops and KISS3 starts (shared libraries? shared auth?).
- Bundle format for air-gap mode (OCI artifacts as the container format?).
- Naming: "KissMirror" undersells the hosted/registry side. Keep it or rename? *Resolved: the name was kept.*
