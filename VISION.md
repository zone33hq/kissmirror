# KissMirror — Vision & Intent

> Status: idea stage. Written 2026-09-18, out of a discussion held while working on KISS3.
> Nothing here is a spec yet. Next step is a brainstorming → spec pass (same workflow as KISS3).

---

## 1. One-line pitch

**A simple, quota-free, self-hosted artifact repository: a single binary that stores artifacts in S3, with a pull-through cache and hosting for PyPI, Maven, npm, OCI/Docker, apt and raw. Air-gap transfer comes later.**

"80% of Nexus OSS: one binary, S3-native, no quotas, configured as code."

## 2. Origin: the real pain

- Many on-prem CIs use **Sonatype Nexus OSS/Community Edition** as a proxy cache and internal registry for **PyPI, Maven, npm, Docker and apt/raw**.
- The Community Edition now has usage quotas that a busy CI hits.
- There is **no easy replacement**, especially for Python. npm has Verdaccio. Everything else means one tool per format, which is 4–5 separate tools to run, patch, back up and monitor.

Short-term workaround, so this pressure doesn't rush the design: run **proxpi** (PyPI cache only) or **devpi** (cache plus private indexes). Use a persistent uv or pip cache on the CI runners.

## 3. Goals

1. **Replace Nexus OSS for a typical on-prem CI**: proxy (pull-through cache), hosted (internal publishing) and group (several repos merged behind one URL), for:
   - raw
   - PyPI
   - Maven
   - npm
   - OCI / Docker
   - apt
2. **Operationally trivial:**
   - one static Go binary, with no JVM, no Elasticsearch and no embedded OrientDB
   - blobs in S3 (**KISS3** or any S3-compatible store), content-addressed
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
- Every format under the sun. Six formats first, and others (Go, Cargo, NuGet, Helm-as-index, …) only on real demand.
- SaaS / managed hosting (at least initially).

## 5. Formats: effort and pitfalls

| Format | Proxy | Hosted | Complexity | Est. effort (solo) | Pitfalls |
|---|---|---|---|---|---|
| **raw** | ✅ | ✅ | trivial | days | none; proves the storage core |
| **PyPI** | ✅ | ✅ (twine upload) | low | 1–2 weeks | PEP 503 HTML + PEP 691 JSON index; **PEP 658/714 `.metadata` sidecars** (without them pip/uv download whole wheels); rewriting `files.pythonhosted.org` URLs; yanked (PEP 592); `requires-python`; hash fragments; dependency-confusion protection when private and public packages are mixed (PEP 708) |
| **npm** | ✅ | ✅ (publish) | low–medium | 2–3 weeks | rewriting tarball URLs in package metadata; abbreviated metadata (`application/vnd.npm.install-v1+json`); scoped packages; dist-tags; `_authToken` auth |
| **Maven** | ✅ | ✅ | medium | 3–4 weeks | **caching 404s is critical** (Maven probes every repo); SNAPSHOT timestamped versions; merging `maven-metadata.xml` across group repos; checksum sidecars (.sha1/.md5/.sha256/.sha512) |
| **OCI / Docker** | ✅ | ✅ | medium–high | 4–6 weeks | OCI distribution spec; Docker Hub bearer-token auth; **Docker Hub rate limits** (a selling point); manifest lists / image indexes; chunked uploads; cross-repo blob mount; mutable tags (TTL); blob GC |
| **apt** | ✅ easy | ⚠️ harder | medium | 1–2 weeks proxy, +2–3 weeks hosted | hosted repos need Release/Packages/InRelease generated as one atomic snapshot; GPG signing; `by-hash` |

**Suggested order:** core + raw → **PyPI** (the immediate pain) → **Maven** → npm → OCI → apt.

**First useful release (v0.1):** core + raw + PyPI + Maven, in about 3 months.
**All six formats:** about 40–60k LOC of Go, 6–9 months solo.

## 6. Shared core (where most of the effort goes)

- **Storage:** content-addressed blobs in S3 (KISS3) and a metadata database (SQLite → Postgres).
- **Repo model:** `proxy` / `hosted` / `group` for each format. Group repos are what make Nexus easy to use.
- **Cache behaviour:** metadata TTL, 404 caching, fetching each missing upstream file only once, handling upstream outages (serve stale).
- **Auth:** local users and tokens, per-repo read/write permissions, **LDAP and OIDC** (companies won't adopt without them; not gated behind a paid tier).
- **Cleanup / GC:** declarative retention plus mark-and-sweep of unreferenced blobs.
- **Observability:** Prometheus metrics, structured logs, audit log of writes and deletes.
- **Minimal UI:** read-only browse and search.
- **Migration:** a Nexus importer (later, but a strong adoption lever).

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
- Fits the family: **KISS3** (object storage) + **KissMirror** (artifacts and air gap) as one coherent "sovereign on-prem" line.

## 8. Open questions

- License: Apache-2.0 vs AGPL.
- Metadata store: SQLite-only v1, or Postgres from the start for HA?
- Should blobs live only in S3, or also on local filesystem for tiny installs?
- Where KissMirror stops and KISS3 starts (shared libraries? shared auth?).
- Bundle format for air-gap mode (OCI artifacts as the container format?).
- Naming: "KissMirror" undersells the hosted/registry side. Keep it or rename?
