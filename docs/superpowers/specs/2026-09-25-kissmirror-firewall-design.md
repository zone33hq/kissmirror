# KissMirror: a firewall on the proxy, with external scanners

Status: design approved in conversation on 2026-09-25; this document is the spec for the plans that follow. Amended on 2026-09-28 (§16): an ICAP driver for file scans, content scans for package files, subjects for RPM, apk and Maven, the verdict at sealing.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§6 the fill and page flights, §11 the admin API, dashboard and logs, §13 the client matrix), the OCI spec `2026-09-24-kissmirror-oci-design.md` (§6 manifests and blobs, §8 platforms), the npm spec `2026-09-25-kissmirror-npm-design.md`, the apt spec `2026-09-25-kissmirror-apt-design.md`, the auth spec `2026-09-25-kissmirror-auth-design.md` (§4.2 grants, §8 the audit log, §9 MCP), the HA design (§7.1 compliance processing; multi-node operation is a design in progress, not yet published), and VISION.md §4 (no built-in scanning).

---

## 1. Goal

KissMirror refuses to serve what the organisation's policy forbids: a package version with a known critical vulnerability, a package known to be malicious, a version published too recently to be trusted, an image with critical CVEs, a raw file an antivirus recognises. The refusal happens **before the client receives a byte**, and keeps happening when a new advisory appears for something already cached. Every decision can be explained (which finding, which rule), overridden by an audited waiver with an expiry, and reported.

This is what Nexus Repository Firewall and Harbor's "prevent vulnerable images" sell. KissMirror does it without scanning anything itself: external scanners report findings through a small protocol, KissMirror applies the policy.

## 2. Principles

- **KissMirror never scans.** It asks a scanner for findings and decides from them (VISION §4). The scanner is replaceable; the protocol (§5) is the contract.
- **Findings in, verdicts out.** The scanner reports facts (advisory, severity, fixed version, malicious, malware). The policy lives in KissMirror's YAML. A policy change takes effect at once, with no rescan.
- **The hot path stays hot.** An object whose verdict is known costs one map lookup more than today. The scanner is called once per subject, never per request.
- **Packages are judged by identity, before download.** A package's vulnerabilities depend on its name and version, which KissMirror knows from the URL. The check runs before any byte is fetched, and streaming to clients is unchanged.
- **Content is judged after download, before serving.** Images and raw files need their bytes scanned; in `blocking` mode the client waits for the verdict, bounded by `scan_wait`.
- **What was cleared keeps being served when the scanner is down.** Only new subjects wait or fail.
- **Blocking means now.** In `blocking` mode, an object is refused as soon as the current findings and policy say so, even if it was served yesterday.
- **Honest about coverage.** A format with no scanner support shows `unavailable`; asking to protect it is a configuration error, never a silent no-op.

## 3. Scope

In:
- Per-repo modes `off`, `audit`, `blocking`, and the `unavailable` state (§4).
- The gate for PyPI, npm and apt packages by identity, OCI images by content, raw files by antivirus (§6); RPM, apk and Maven get theirs in their own format steps. *(Amended 2026-09-28: those steps merged first; their subjects are in §16.3, and package files of any format can be scanned by content, §16.2.)*
- Cooldown for PyPI, npm and Maven (Maven when its format step lands).
- The scanner protocol and the `kissmirror scanner` adapter driving a pinned Trivy and a clamd, shipped as a container image (§5).
- Findings storage, in-memory verdicts, the rescan worker (§7).
- Runtime waivers (§8).
- Limits, timeouts and failure behaviour (§9).
- The dashboard, the Firewall page, the CLI, MCP tools, audit records, the request log, metrics (§10).
- The inventory export as a CycloneDX SBOM of the mirror (§10.4).
- Tests, the client matrix, benchmarks, a demo act (§12).

Out (later steps, in this order of value): detection of upstream tampering (same version, different bytes); verification of publisher signatures and provenance (SHA256SUMS, cosign, Sigstore, npm provenance, PEP 740); heuristic analysers (GuardDog, YARA) and an LLM reviewer of version diffs, with a `suspicious` finding kind and a `hold` action; filtering blocked versions out of package metadata; per-repo waiver rights; periodic antivirus rescans of raw files; license policy; a waiver approval workflow.

## 4. Modes

| Mode | Check | Client sees |
|---|---|---|
| `off` | none | today's behaviour |
| `audit` | after serving, in the background | always served; the verdict is recorded and reported as "would block" |
| `blocking` | before serving, synchronously | 403 with the reason when blocked; the first request for a new subject waits for its verdict |
| `unavailable` (a state, not a setting) | none | today's behaviour; shown on the dashboard and in `firewall status` |

- A repo's mode is `firewall.mode` in its entry, else the global `firewall.mode`.
- **Default**: with no `firewall.scanner` configured, every repo is `off`. With a scanner configured, the global default is `audit`. Adding a scanner therefore changes nothing for clients; an administrator then moves repos to `blocking` one at a time.
- A repo whose format has no scanner support is `unavailable`. Setting `audit` or `blocking` in that repo's own entry fails the start with the repo name and the reason. The global `firewall.mode` does not apply to it and never makes the start fail.
- Setting `audit` or `blocking` with no `firewall.scanner` fails the start.

## 5. The scanner protocol and the adapter

### 5.1 Protocol

HTTP with JSON, version 1, at the URL in `firewall.scanner.url`. KissMirror authenticates with a bearer secret read from `firewall.scanner.token_file` (or `token_env`), with the same secret rules as upstream credentials.

| Call | Request | Answer |
|---|---|---|
| `GET /v1/status` | — | `{"version": "…", "db_version": "2026-09-25T06:00:00Z", "kinds": ["packages","images","files"]}` |
| `POST /v1/packages` | `{"purls": ["pkg:npm/lodash@4.17.21", "pkg:deb/debian/openssl@3.0.11-1?distro=debian-12", …]}` (at most 500) | `{"db_version": "…", "results": [{"purl": "…", "findings": [...]}, …]}`, one result per purl, same order |
| `POST /v1/images` | `{"ref": "<kissmirror host>/<repo>/<name>@sha256:…"}` | `{"db_version": "…", "findings": [...]}` |
| `POST /v1/files` | `{"url": "<kissmirror URL of the object>", "sha256": "…"}` | `{"db_version": "…", "findings": [...]}` |

A finding:

```json
{"kind": "vulnerability", "id": "CVE-2026-1234", "aliases": ["GHSA-xxxx-xxxx-xxxx"],
 "severity": "critical", "package": "pkg:npm/lodash@4.17.21", "fixed_in": "4.17.22",
 "title": "…", "url": "https://…"}
```

- `kind`: `vulnerability`, `malicious` (the package is known malware, e.g. an OSV `MAL-` advisory), `malware` (an antivirus signature matched), `scan_error` (the scanner could not analyse the subject; `title` says why).
- `severity`: `low`, `medium`, `high`, `critical`, `unknown`; absent for `malicious` and `malware`.
- `package` is the affected component; for an image it names the package inside the image.
- An empty `findings` array means scanned and clean.
- A non-2xx answer, a timeout or an invalid body is a failed call (§9.3), never a finding.

Unknown fields are ignored on both sides; the protocol grows by adding fields and calls, never by changing them.

### 5.2 The adapter: `kissmirror scanner`

A subcommand of the same binary, shipped with a pinned Trivy and a clamd as the container image `kissmirror-scanner`, with a compose example in `contrib/scanner/`. It is the tested default: users run it, they do not assemble one.

- **Packages**: builds a CycloneDX document of the batch's purls and has Trivy match it against its database; adds `malicious` findings from the OpenSSF malicious-packages dataset (OSV format), matched by exact name and version range.
- **Images**: Trivy scans the image, pulling it from KissMirror by digest with the scanner's service-account token (§6.5). The adapter keeps the image's CycloneDX SBOM in its own data directory, keyed by digest, so that a later rescan (§7.3) matches the SBOM again without pulling the layers.
- **Files** *(an ICAP driver beside clamd: §16.1)*: fetches the object from KissMirror and streams it to clamd (`INSTREAM`); a match is a `malware` finding with the signature name as `id`. Files over `files.max_size` are not sent; the answer is a `scan_error` finding "larger than max_size".
- **Databases**: Trivy's database is an OCI artifact; the adapter pulls it **through a KissMirror OCI repo**, so an air-gapped site serves it from its own mirror. The malicious-packages dataset comes through a raw repo. ClamAV signatures come from `freshclam` pointed at a private mirror (built with `cvdupdate`); the guide explains the set-up for air-gapped sites.
- `db_version` is the oldest of the databases' build times, so that KissMirror's staleness warning (§9.4) is never optimistic.
- It listens on loopback or on a private address and requires the bearer secret.

## 6. What is checked, and when

### 6.1 Subjects

| Format | Gated request | Subject | Identity from | Cooldown date from |
|---|---|---|---|---|
| PyPI | a distribution file (wheel, sdist) | purl `pkg:pypi/<name>@<version>` | the filename, name normalised per PEP 503 | `upload-time` of the file in the JSON page (PEP 700) |
| npm | a tarball | purl `pkg:npm/<name>@<version>` (scope included) | the URL `/<pkg>/-/<pkg>-<ver>.tgz` | `time[<version>]` in the packument |
| apt | a `.deb` from the pool | purl `pkg:deb/<distro>/<name>@<version>?arch=<arch>&distro=<distro>-<release>` | the filename, and the distro and release from the repo's configuration | none |
| OCI | a manifest GET or HEAD whose media type is an image manifest (not an index) | its digest | the digest | none |
| raw | any object | its sha256 | the stored object | none |

- Package pages, indexes and metadata (simple pages, packuments, `Release`, `Packages`, image indexes, tags lists) are never gated.
- An apt repo whose configuration does not give a distro and release that the adapter knows is `unavailable`, with that reason.
- **OCI blobs are not gated**: they are shared between images, and a client learns which blobs to fetch only from a manifest. Harbor draws the line in the same place.
- **Unidentified package**: a PyPI or apt filename, or an npm URL, from which no name and version can be parsed. The subject is the object's path, with the verdict `unidentified` (§7.1). No scanner call is made.

### 6.2 Order on each request

1. Mode `off` or `unavailable`: serve as today.
2. **Cooldown** (packages only, when `cooldown` > 0): if the version was published less than `cooldown` ago, the verdict is `cooldown`. When the page carrying the date is not cached (a lockfile install asking for the artifact directly), it is fetched through the normal page flight, with its TTL.
3. **Findings**: from memory, else from `firewall.sqlite`, else from the scanner (§9).
4. **Policy and waivers** give the verdict (§7.1).
5. `blocking` and the verdict blocks: 403 (§6.4). Otherwise serve.

In `audit` mode steps 2 to 4 run after the object is served, and never delay it.

### 6.3 Packages and content

- **Packages** (PyPI, npm, apt): the check completes before the fill starts. A blocked package is never downloaded from its upstream. A cleared package takes the existing fill path unchanged: one download, streamed to every waiting client.
- **Images and raw files** in `blocking` mode: the object is downloaded and committed as today, but no client receives a byte before the verdict. Clients wait on the object's check; when it completes they are served from the store (the `serveWhenStored` path of `file.go`) or refused. After `scan_wait` a waiting client gets 503 with `Retry-After`; the download and the scan continue, so a retry is fast.
- Objects cached before the firewall was switched on, or before a repo moved to `blocking`, are checked on their next request like any other.

### 6.4 The refusal

- Status 403, body one line: `blocked by firewall: CVE-2026-1234 (critical, fixed in 4.17.22); see <base URL>/_firewall/<repo>/<id>`.
  - Cooldown: `blocked by firewall: published 2026-09-24T10:12Z, cooldown 3d until 2026-09-27T10:12Z`.
  - Unidentified: `blocked by firewall: package name and version could not be identified`.
  - Scan error: `blocked by firewall: could not be scanned (<title>)`.
  - Several findings: the first by severity, then `and N more`.
- Under `/v2/`: the OCI error body with code `DENIED` and the same message.
- Header `X-KissMirror-Firewall: blocked`; the request log records the decision (§10.5).

### 6.5 The scanner's own requests

A group can carry a new flag `scanner`, beside `admin` (auth spec §4.2). A principal with it **passes the gate** on repos it can read; nothing else changes. The recommended set-up: a service account `scanner` in a group `scanners` with `*: read` and the flag. Its requests are request-logged with `actor: scanner` like any other.

A client held on a manifest and the scanner fetching the same manifest share the existing fill; the scanner's request does not wait on the gate, so they cannot deadlock. Layers the scanner pulls are cached, and the waiting client pulls them next.

## 7. Findings, verdicts, rescans

### 7.1 Verdict

Computed from the findings, the policy of §11 and the active waivers:

| Verdict | When | `blocking` | `audit` |
|---|---|---|---|
| `pass` | no finding matches a blocking rule | served | served |
| `warn` | findings exist, none matches a blocking rule | served, reported | served, reported |
| `block` | a finding matches `block.malicious`, `block.malware`, or `block.severity` (with `only_fixable`) | 403 | served, reported as would-block |
| `cooldown` | §6.2 step 2 | 403 | served, reported |
| `unidentified` | §6.1 | 403 | served, reported |
| `scan_error` | a `scan_error` finding | 403 | served, reported |

- `only_fixable: true` ignores a vulnerability with no `fixed_in`. `severity: unknown` findings never match `block.severity`.
- A waiver (§8) matching a finding removes it from the computation; one matching the subject's cooldown, unidentified or scan error state removes that state.
- `pending` is not a verdict but the state of a subject being checked.

### 7.2 Storage and memory

- `<data>/firewall.sqlite`, separate from `index.sqlite` so that `index rebuild` keeps it. One row per subject: subject, kind (`package`, `image`, `file`), findings (JSON), `db_version`, `scanned_at`, and the repos that asked. The file is **disposable**: deleting it costs rescans, nothing else. It is not in the backup list.
- In memory: a map from subject to verdict, tagged with the **policy generation** (a counter bumped by any waiver change; policy changes need a restart and start from generation zero). A verdict from an older generation is recomputed from the findings on next use. Findings missing from memory are read from SQLite (a point read); only a subject in neither is sent to the scanner.
- Verdicts are keyed by subject, not by repo: the same purl or digest in two repos is scanned once. The mode and cooldown are per repo, applied on top.

### 7.3 Rescans

A background worker polls `GET /v1/status` every 10 minutes. When `db_version` moves:

- **Packages**: every subject of kind `package` is sent again in batches, at most `rescan.batches_per_minute` (default 60), oldest `scanned_at` first.
- **Images**: every image subject is sent again; the adapter matches its stored SBOM (§5.2), so no layers are pulled. An image whose SBOM the adapter lost is scanned in full, under the images limit.
- **Raw files**: not rescanned in this step.
- Subjects with no findings (a failure during a scanner outage, a restart during a check) are picked up by the same worker, in both modes: **the cache is the queue**, and no persistent queue exists.

When a rescan turns a subject from not blocking to blocking in a repo that is `blocking`, an audit record `firewall.newly_blocked` is written, once per subject (§10.3), and the subject appears in "newly blocked in the last 24 h". The next request gets 403.

## 8. Waivers

Runtime data, like identities in the auth step: changed from the Firewall page or the CLI without a restart.

- **Record**: id, scope (a repo name or `*`), what it matches (one of: an advisory id with its aliases, `CVE-…` or `GHSA-…`; a purl with or without version; an image digest; a raw object's sha256; the cooldown of a purl with version), reason (required, free text), ticket (optional URL), `created_by`, `created_at`, `expires_at` (required, at most `waiver_max_days`, default 365), `revoked_by`, `revoked_at`.
- **Storage**: `<data>/firewall/waivers/<id>.json`, written with the store's commit helpers. `firewall/` must be backed up, like `auth/` and `audit/`; the operations guide and `index verify` say so.
- **Rights**: creating and revoking waivers needs `admin` in this step.
- **Audit**: `firewall.waiver.create`, `.revoke`, `.expire` (written by the nightly workers). A waiver change whose audit record cannot be written is refused with 503 (auth spec §8.4).
- `kissmirror firewall export` writes every waiver as one JSON document; `import` refuses a non-empty store, validates everything before writing, and is audited.
- An expired waiver stops applying at its expiry, not at the next worker run.

## 9. Limits, time and failures

### 9.1 One check per subject

A subject has at most one check in flight. Every request needing it waits on that check, like the fills of `fill.go`. The check belongs to the subject, not to a client: a client that leaves never cancels it.

### 9.2 Batching and limits

| Kind | Batching | In flight | A waiting `blocking` client gets 503 after |
|---|---|---|---|
| packages | purls collected for `batch_window` (10 ms), at most 500 per call | 4 calls | `packages.wait` (10 s) |
| images | none | 2 scans | `scan_wait` (2 min) |
| files | none | 2 scans | `scan_wait` (2 min) |

The kinds have separate limits: a slow image scan never delays a package lookup. A check waiting for a free slot counts against the client's wait like a running one. The default `scan_wait` is set from the client-matrix measurements of §12.3; 2 minutes is the starting value.

### 9.3 Scanner failures

- A failed call (§5.1) leaves the subject with no findings. In `blocking` mode the waiting clients get 503 `firewall scanner unavailable` with `Retry-After: 30`; in `audit` mode nothing is visible to clients. The rescan worker retries it (§7.3).
- **Subjects with findings keep their verdicts**, however old, while the scanner is down: an outage never breaks what already works.
- The scanner is marked down after 3 consecutive failed calls and up at the next successful one; both transitions are events and audit records (`firewall.scanner.down`, `.up`).
- A `scan_error` finding is a result, not a failure: it is stored, and retried when `db_version` next moves.

### 9.4 Staleness

When `db_version` is older than `db_max_age` (3 days), the dashboard warns, `health` reports it, and `kissmirror_firewall_db_age_seconds` shows it. Verdicts keep applying.

### 9.5 Shutdown

Clients waiting on a check get 503. Checks in progress are abandoned; the next request or the rescan worker starts them again.

## 10. What people and tools see

### 10.1 Dashboard (public)

Per repo: the mode or `unavailable` (with its reason on hover), and counts of objects blocked, or would-block in `audit`, in the last 24 h. For the instance: scanner up or down, `db_version` and its age. **Counts only**: no package, CVE or image names on the public page.

### 10.2 Firewall page (signed in)

- Blocked and would-block subjects of the repos the viewer can read, with verdict, findings, the rule that matched, the repos, `scanned_at`. Filters by repo, verdict, severity, advisory id.
- "Newly blocked in the last 24 h".
- Waivers, with those expiring within 14 days highlighted; admins create a waiver from a blocked subject in one click (the form is pre-filled, reason and expiry required) and revoke one.
- `/_firewall/<repo>/<id>`, the link in every 403 body, opens the subject's detail (sign-in required).

### 10.3 CLI and audit

Through the admin API, as the auth commands:

- `kissmirror firewall status`: modes per repo, scanner state, `db_version`, counts.
- `kissmirror firewall why <repo> <path>`: verdict, findings, rule, waivers applied.
- `kissmirror firewall waivers list | add | revoke`.
- `kissmirror firewall export | import`.
- `kissmirror inventory [--repo …] --format cyclonedx|csv` (§10.4).

Audit actions added to auth spec §8.2: `firewall.waiver.create`, `.revoke`, `.expire`, `firewall.newly_blocked` (once per subject and repo), `firewall.scanner.down`, `.up`, `firewall.import`. The policy is part of the configuration hash recorded by `serve.start` and `config.changed`, and `serve.start` records the firewall policy in its detail. Individual refusals are **not** audited: they go to the request log.

### 10.4 Inventory

`kissmirror inventory` writes a CycloneDX 1.6 document of the mirror: one component per cached package (purl) and image (digest), with the repos holding it, `fetched_at`, the last access; the findings as CycloneDX vulnerabilities; the verdict per repo as a property. `--format csv` gives one line per component and repo. It needs `admin`, or `read` on every repo named with `--repo`. It answers "which repos hold log4j-core 2.14, and since when?" with any SBOM tool, and it runs without the scanner.

### 10.5 Request log and metrics

Each request log line on a repo with the firewall on gains `firewall` (the verdict, or `pending` for a 503) and, when refused, `firewall_reason`. Metrics:

- `kissmirror_firewall_decisions_total{repo,decision}`, decision `pass`, `warn`, `block`, `would_block`, `unavailable`
- `kissmirror_firewall_check_seconds{kind}` (histogram), kind `packages`, `images`, `files`
- `kissmirror_firewall_inflight{kind}`, `kissmirror_firewall_wait_timeouts_total{kind}`
- `kissmirror_firewall_scanner_up`, `kissmirror_firewall_db_age_seconds`
- `kissmirror_firewall_rescan_pending{kind}`

### 10.6 MCP

Read-only tools added to auth spec §9.2, filtered by the same rights:

| Tool | Answer | Right |
|---|---|---|
| `firewall_status` | modes, scanner state, `db_version`, counts per repo | `read` on at least one repo |
| `firewall_why` | a subject's verdict, findings, rule and waivers | `read` on the repo |
| `inventory` | components by name, purl or advisory id, with repos and verdicts, at most 200 with a `cursor` | `read`, per repo |

## 11. Configuration

```yaml
firewall:
  scanner:
    url: http://127.0.0.1:8090
    token_file: /etc/kissmirror/scanner-token    # or token_env
  mode: audit              # the default for covered repos; off when no scanner
  block:
    malicious: true
    malware: true
    severity: critical     # none | low | medium | high | critical
    only_fixable: true
  cooldown: 3d             # 0 disables; packages only
  scan_wait: 2m
  packages:
    batch_window: 10ms
    batch_max: 500
    inflight: 4
    wait: 10s
  images:
    inflight: 2
  files:
    inflight: 2
    max_size: 1GiB
  rescan:
    batches_per_minute: 60
  db_max_age: 3d
  waiver_max_days: 365

repos:
  - name: npm
    firewall:
      mode: blocking
      cooldown: 7d
```

- Per repo only `mode` and `cooldown` can be set.
- Values outside their ranges fail the start. `batch_max` is at most 500; `scan_wait` between 5 s and 30 min; `cooldown` at most 90 days.
- `config show` prints the effective mode of every repo, `unavailable` ones with their reason.
- The configuration is parsed strictly, so an older binary refuses a file with `firewall:` instead of serving without the gate. No data directory marker change is needed: an older binary ignores `firewall.sqlite` and `firewall/`.

## 12. Testing and acceptance

### 12.1 Tests

- **A fake scanner**, in Go, implementing the protocol with findings, latency, errors and hangs set by the test, and counting calls per subject. Every engine test uses it.
- **Unit**: the verdict table of §7.1 (each rule, `only_fixable`, `unknown` severity, waivers of each kind, expiry at the exact time, generation bump); identity parsing per format (PyPI normalisation, scoped npm names, deb versions with epochs, unparseable names); purl building; configuration validation (unavailable repos, ranges, no scanner).
- **Fuzz**: filename and URL parsing into purls; the scanner's answers (oversized, malformed, mismatched order and count).
- **Engine** (`internal/cache`, in the style of `harness_test.go`):
  - 200 clients ask at once for one new package, image, file: the fake scanner sees one call each.
  - 300 distinct purls within 10 ms go out in one call; 1200 in three.
  - A hung image scan does not delay package lookups; past a limit the client gets 503 and the check still completes; a client leaving does not cancel it.
  - A blocked package is never requested from its upstream.
  - Scanner down: cleared subjects served, new ones 503 in `blocking`, served in `audit`, then checked by the worker once the scanner is back.
  - `db_version` moves, a finding appears, the next request gets 403 and `firewall.newly_blocked` is audited once.
  - Cooldown with and without the page cached.
- **Crash** (`test/crash`): kill during a held image scan and during a rescan; after restart `firewall.sqlite` opens, no object was served in `blocking` mode without a verdict, and the interrupted checks complete.
- **Adapter contract**: `kissmirror scanner` against the pinned Trivy and clamd, with a pinned Trivy database snapshot: a known vulnerable package version and a known clean one per ecosystem (chosen in the plan), a small image with a known CVE, the **EICAR** test file blocked on a raw repo, a malicious-package fixture from the OSV dataset.
- **Admin UI**: the Firewall page and its forms, rights, CSRF; the public dashboard shows counts and no names.
- **MCP**: the three tools, bounded and filtered by rights.

### 12.2 Benchmarks

`test/bench/loadgen` and the Scaleway runs, each with the firewall `off` and in `blocking`:

- Cache hits: p99 latency within 2 % and the same throughput.
- A cold `npm install` of about 500 packages with the fake scanner answering in 5 ms, then 50 ms: the time added, next to the upstream downloads.
- A cold pull of alpine, a python image and a large JDK image with the real adapter: time to first byte, the scan's share.
- 200 clients on the same cold subjects: one scanner call each, goroutines bounded.

### 12.3 Client matrix

Rows in `test/e2e/matrix.yaml` for pip, uv, npm, apt, docker, containerd (`ctr`/`nerdctl`), podman and the kubelet (a kind cluster):

- A blocked object: the 403 reason reaches the user's terminal (recorded per client, including where it does not).
- A 503 after `scan_wait`: whether the client retries by itself.
- A held manifest: how long each OCI client waits before giving up; the default `scan_wait` is set below the shortest, and the guide gives the figures.

### 12.4 Demo

A fourth act of `./demo/run.sh`: a package version published an hour ago is refused by cooldown; a version with a critical CVE is refused with its advisory; a waiver from the Firewall page lets it through; the scoreboard counts the decisions.

### 12.5 Acceptance criteria

1. Upgrading with no `firewall:` section changes nothing; adding a scanner puts every covered repo in `audit` and still changes nothing for clients.
2. In `blocking`, a package version with a critical fixable CVE is refused with a 403 naming it, by pip, npm and apt, and is never fetched from its upstream.
3. In `blocking`, the first pull of a cold image with a critical CVE is refused after its scan; a clean one is served; the EICAR file is refused on a raw repo.
4. A waiver created in the UI lets the next request through, is audited, and stops applying at its expiry.
5. A new advisory for a cached package makes the next request fail, with one `firewall.newly_blocked` audit record.
6. With the scanner stopped, every cleared object is served; new ones get 503 in `blocking`.
7. 200 concurrent requests for one cold subject cause one scanner call.
8. The cache-hit benchmark in `blocking` stays within 2 % of `off`.
9. `kissmirror inventory` output is accepted by `trivy sbom` and lists every cached package and image.
10. A repo whose format has no scanner support shows `unavailable`, and setting it to `blocking` fails the start with a clear message.

## 13. Internal components

| Package | Job | Depends on |
|---|---|---|
| `firewall` | policy and verdicts, the in-memory map and generations, subject checks (one per subject, batching, limits, waits), the scanner client, `firewall.sqlite`, the rescan worker | `config`, `metrics`, `audit` |
| `firewall/waivers` | waiver records, file store, expiry, export and import | `store` (commit helpers), `audit` |
| `firewall/purl` | purl building and parsing per ecosystem | — |
| `format/*` | each format's identity extraction (subject and cooldown date) behind one interface the engine calls | `firewall/purl` |
| `cache` | the gate in the serve path: before fills for packages, between commit and serve for content | `firewall` |
| `scanner` | `kissmirror scanner`: the protocol server, Trivy and clamd drivers, the SBOM store | — |
| `auth` | the `scanner` group flag | — |
| `adminui`, `dashboard`, `mcp` | §10 | `firewall` |
| `cmd/kissmirror` | `firewall …`, `inventory`, `scanner` | the admin API, `scanner` |

## 14. Departures from earlier documents

| Earlier | Now | Why |
|---|---|---|
| HA design §7.1: scanner verdicts are stored in PostgreSQL | findings live in a disposable `firewall.sqlite` on the node; waivers in `<data>/firewall/` | findings can be recomputed by a rescan; only waivers are records, and they follow the auth step's filesystem store (decision of 2026-09-25: filesystem, then S3, then HA) |
| HA design §7.1: verdicts from scanners received through hooks | scanners report findings; KissMirror calls them through a versioned protocol and computes verdicts from its own policy | a policy change needs no rescan; the scanner is replaceable |
| Step-1 spec and the defaults spec: configuration as code | waivers are runtime data | the configuration has no reload, and a waiver is often urgent |
| Auth spec §4.2: groups carry `admin` and grants | groups also carry `scanner` | the scanner must pass the gate to scan what it is asked about |
| Step-1 spec §6: a fill streams to its clients while it downloads | in `blocking` mode, images and raw files are served only once scanned | content cannot be judged before it is complete |

## 15. Assumptions

- The auth step is merged before this one: service accounts, group flags, the audit log and MCP exist.
- npm and apt are merged; RPM, apk and Maven add their identity extraction in their own format steps and are `unavailable` until then. *(Amended 2026-09-28: see §16.3.)*
- Trivy matches a CycloneDX document of a few hundred purls in well under a second in client–server mode; the plan measures it first and, if not, the adapter keeps Trivy's database open in-process. The protocol does not change either way.
- Trivy's database does not cover malicious packages well enough on its own, hence the OpenSSF malicious-packages dataset; the plan checks the coverage of both on the fixtures.
- OCI clients wait at least tens of seconds for a manifest answer; §12.3 measures it before `scan_wait` is fixed.
- A few hundred thousand subjects per instance; the in-memory map holds verdicts only, the findings stay in SQLite.
- The work is split into two plans: **(1) the package gate**: protocol, adapter with Trivy for packages, policy, cooldown, waivers, rescans, UI, CLI, metrics, audit, for PyPI, npm and apt; **(2) content**: OCI images, ClamAV for raw, the held-request path, the inventory export and the MCP tools.

## 16. Amendments of 2026-09-28

Decided while designing the air-gap bundles (`2026-09-28-kissmirror-airgap-bundles-design.md`), before any plan of this spec was written.

### 16.1 An ICAP driver for file scans

Enterprise antivirus products are reached over ICAP (RFC 3507). The adapter gains a second driver behind `POST /v1/files` (§5.1). KissMirror itself and the protocol do not change.

```yaml
# the adapter's configuration, not KissMirror's
files:
  drivers: [clamd, icap]          # one or both; both: clean only when both say so
  icap:
    url: icaps://av.example.internal:11344/avscan
    method: respmod               # respmod | reqmod
    timeout: 2m
    ca_file: /etc/kissmirror/av-ca.pem
```

- **No new dependency**: the client is written with the standard library.
- **Negotiation**: an `OPTIONS` call, repeated when its `Options-TTL` ends, gives the preview size, the `Allow: 204` support and the service's `ISTag`.
- **Clean**: `204 No Content`, or a `200` that returns the body unchanged with none of the headers below.
- **Infected**: a response carrying `X-Infection-Found`, `X-Virus-ID` or `X-Violations-Found`, or whose encapsulated HTTP status is 403, or whose body was replaced. The finding is `malware`, its `id` the threat name from the header, or `icap-modified` when the service names none.
- **Not scanned**: a file over `files.max_size`, a timeout, an ICAP `4xx` or `5xx`, a service that refuses the archive. The finding is `scan_error` with the cause as `title`.
- **The file leaves the adapter's host** for the ICAP service the operator configured. Nothing else does.
- **`ISTag` is not a date.** `GET /v1/status` reports it as `engines: [{"name": "icap", "istag": "…"}]`, and `db_version` (§5.2) does not include it: the freshness of an enterprise antivirus is its operators'. The staleness warning of §9.4 covers Trivy's database, the malicious-packages dataset and ClamAV only.
- **Tests**: a fake ICAP server in Go giving each answer above, with the header variants of the vendors' documentation; a fuzz target on the response parser; the adapter contract test (§12.1) runs **c-icap with ClamAV** and refuses the EICAR file. No vendor product runs in CI: the guide lists each one as "reported by users" with the date and the version, never as tested.

### 16.2 Content scans for package files: `scan_content`

```yaml
firewall:
  scan_content: false             # the default for every repo
repos:
  pypi:
    firewall:
      scan_content: true
```

- Per repo, beside `mode` and `cooldown` (§11). It applies to the **files** of any format: wheels and sdists, tarballs, `.deb`, `.rpm`, `.apk`, Maven artifacts, raw objects. It needs a scanner whose `kinds` include `files`.
- **Subject**: the file's sha256, of kind `file`, in addition to the package's purl when the format has one. **Verdict**: the stricter of the two.
- **Path**: a file of such a repo takes the content path of §6.3 on its first fetch in `blocking` mode: it is downloaded and committed, and no client receives a byte before the verdict. Later requests are hits. In `audit` mode it is served as today and scanned afterwards.
- A raw repo behaves as if `scan_content` were true, as in §6.1.
- **A format with no identity support** (§4, `unavailable`) can be set to `audit` or `blocking` when `scan_content` is true: its gate is the content verdict alone, and `config show` says so.
- **Not covered**: OCI layers. Images are judged by Trivy (§5.2); blobs stay ungated (§6.1).
- Pages, indexes and metadata stay ungated.
- **Acceptance**, added to §12.5: (11) with `scan_content` in `blocking`, a wheel, an npm tarball, a `.deb`, a `.rpm`, an `.apk` and a jar carrying the EICAR string are refused with a 403 naming the signature, by both drivers; (12) the second request for a clean file of such a repo is within 2 % of a plain hit.
- **Matrix**, added to §12.3: the first fetch of a package with `scan_content`, per client: whether it waits, and for how long.

### 16.3 Subjects for RPM, apk and Maven

Their format steps merged before this spec's plans, so their identity extraction belongs to the first plan here.

| Format | Gated request | Subject | Identity from | Cooldown date from |
|---|---|---|---|---|
| RPM | a `.rpm` | purl `pkg:rpm/<distro>/<name>@<version>-<release>?arch=<arch>&distro=<distro>-<major>` (an epoch as `epoch=`) | the package's entry in the primary index, and the distro from the repo's configuration | none |
| apk | an `.apk` | purl `pkg:apk/<distro>/<name>@<version>?arch=<arch>&distro=<distro>-<release>` | the package's entry in `APKINDEX`, and the distro from the repo's configuration | none |
| Maven | an artifact of a release version | purl `pkg:maven/<groupId>/<artifactId>@<version>` | the path | `Last-Modified` of the version's POM, as the upstream gave it |

- A repo whose configuration gives no distro the adapter knows is `unavailable`, as for apt (§6.1).
- Maven checksum files, `maven-metadata.xml` and SNAPSHOT versions are not gated by identity.

### 16.4 The verdict at sealing

The `firewall` package exposes one function that gives, for a subject and a repo, the verdict **as `blocking` mode would**, whatever the repo's mode, calling the scanner when the subject has no findings yet. The bundles' gate (bundles spec §7.4) is its only other caller. A refusal inside an air gap can also come from a revocation (bundles spec §8.3), with the body of §6.4 and no scanner.

### 16.5 Assumptions added

- Trivy matches `pkg:rpm` and `pkg:apk` purls with a `distro` qualifier as it does `pkg:deb`; the first plan checks it on fixtures, and a distro it cannot match is `unavailable`.
- The `Last-Modified` of a POM on Maven Central, Google's repository and the Gradle plugin portal is the version's publication time; the first plan checks it on known versions, and Maven has no cooldown if it is not.
- The ICAP driver and `scan_content` belong to the second plan (content).

## 17. Amendments of 2026-09-29 (AI spec)

- The `hf` format (AI spec §5 to §10) is `unavailable` in the first version of the firewall. Its own policy (`gated`, `refuse`, `allow`, AI spec §8) decides by repo id and file name before any byte is served, and needs no scanner.
- Deferred: scanning pickle files (modelscan or picklescan behind the files call of §16.1), which would refine the name rule of AI spec §8.2 without changing it.
