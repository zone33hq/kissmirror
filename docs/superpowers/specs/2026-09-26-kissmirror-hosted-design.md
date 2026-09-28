# KissMirror: hosted repositories (raw, PyPI, npm, OCI)

Status: design approved in conversation on 2026-09-26; this document is the spec for the four plans that follow (§13).

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§4.5 the commit protocol, §9 the index, access stamps, rebuild and reconcile, §10 cleanup), the OCI spec `2026-09-24-kissmirror-oci-design.md` (§4 the `/v2/` routing, §6 shared layers and their references), the npm spec (packument rendering, the render cache), the defaults spec `2026-09-25-kissmirror-defaults-first-run-design.md` (§2.3 `type` reserved), the auth spec `2026-09-25-kissmirror-auth-design.md` (levels, tokens, the audit log, fail closed), and the S3 store spec `2026-09-26-kissmirror-s3-store-design.md`, which stores what this step writes.

---

## 1. Goal

Teams publish their own packages and images to KissMirror: Python libraries with twine or uv, npm packages, container images and BuildKit caches from CI, and plain files. What they publish is a **system of record**: immutable where the format says so, deleted only by a person with the right to, or by declarative retention that can be previewed, and every change is audited.

This step runs on **one node's local filesystem, without PostgreSQL** (decided 2026-09-25; it departs from HA spec §7). Its on-disk records map one to one onto the bucket keys of the S3 store spec, which comes next for durability and capacity.

## 2. Principles

- **Immutable by format.** A PyPI file name and an npm version are never reused, even after a delete, as on the public registries. OCI digests are immutable by nature; tags move unless the repo makes them immutable. raw files are immutable unless the repo allows overwriting.
- **Soft before hard.** Yank (PyPI) and deprecate (npm) warn clients without breaking lockfiles; a hard delete needs the `delete` level and leaves a tombstone.
- **Retention is declarative and previewable.** Rules live in the YAML, a dry run shows the next pass, and a safety valve stops a pass that would delete most of a repo.
- **No publish without an audit record.** The record is written before the object is committed.
- **Hosted objects are originals.** No cleanup rule ever evicts them; only retention and deletes remove them. Until an S3 store exists, their only copy is the operator's backup.
- **One sidecar per file.** Records are the existing sidecars with a `record` field, plus small pointer and tombstone files. The index stays disposable and rebuildable.
- **Groups come next.** This step serves each hosted repo on its own address; the group step gives one pull address over hosted and proxy repos.

## 3. Scope

In: `type: hosted` for raw, PyPI, npm and OCI; uploads, immutability, overwrite (raw), immutable tags (OCI), yank and deprecate, deletes and tombstones, dist-tags, OCI tags and referrers; the token repo scope; audit actions; retention with holds, dry run and safety valve; rebuild and reconcile of hosted content; disk-full behaviour; guides, including backups and the BuildKit registry cache; client-matrix rows; the OCI conformance suite.

Out: group repos (the next step); promote; S3 (its own spec); hosted apt, RPM and apk, which need signing keys; hosted Maven; the Nexus migration helper; a size-bounded cache repo type; quotas; webhooks; `npm login`.

## 4. Configuration

```yaml
repos:
  libs:
    type: hosted
    format: pypi               # raw | pypi | npm | oci
    read_only: false           # a frozen repo: writes refused, reads unaffected
    max_upload: 1GiB           # per file or blob
    retention: [ … ]           # §9; absent keeps everything for ever
    retention_max_fraction: 0.5
  tools:
    type: hosted
    format: raw
    overwrite: true            # raw only; default false
  apps:
    type: hosted
    format: oci
    immutable_tags: 'v\d+\.\d+\.\d+'   # a pattern, or true for every tag; default false
```

- `type` is `proxy` (the default) or `hosted`; `group` stays reserved for the next step.
- A hosted repo has no `upstreams`, `unused_days` or pins; giving one is a configuration error. A hosted repo named like a catalogue entry is the operator's own repo, and the catalogue entry is ignored (defaults spec §2.3).
- `max_upload` defaults: raw 10 GB, PyPI 1 GB, npm 256 MB, OCI 10 GB per blob.
- `overwrite` is accepted for raw only, `immutable_tags` for OCI only.
- Patterns (`immutable_tags`, retention `match`) are RE2, anchored on the whole string.

## 5. The on-disk model

### 5.1 Layout

```
objects/<repo>/_hosted/<key>                    # the uploaded bytes
meta/<repo>/_hosted/<key>.json                  # the sidecar, with its record
records/<repo>/tags/<image>/<tag>.json          # OCI: tag → manifest digest
records/<repo>/dist-tags/<package>/<tag>.json   # npm: dist-tag → version
records/<repo>/tombstones/<key>.json            # a deleted key: when, by whom, sha256, reason
```

- `_hosted` is the reserved upstream slot of a hosted repo. Upstream names cannot begin with `_`, so it never collides; the store accepts it as the one exception.
- OCI layers use the shared blob tree and its references (OCI spec §6), so a layer pushed to two hosted repos, or cached by a proxy, is stored once.
- A tombstone is not a sidecar: a sidecar without its object is an orphan to reconcile (core §9.3), and a tombstone must survive.
- Every file of `records/` is written with the commit protocol (temporary file, fsync, rename, fsync of the directory). Reconcile knows the tree and never treats its files as orphans.
- Every path maps onto the S3 store's bucket keys; `records/` joins `objects/` and `meta/` (S3 spec §3.2).
- The data directory's format becomes **4**. An older binary refuses to start rather than rewrite sidecars and lose their records.

### 5.2 The record

The sidecar gains an optional `record`:

| Field | Content |
|---|---|
| `package`, `version` | the normalised name and the version; for raw, the directory and empty |
| `published_at`, `published_by` | the time; the actor and the token's public id |
| `state` | empty, `yanked` (PyPI) or `deprecated` (npm), with `state_reason`, `state_at`, `state_by` |
| `hold` | who, when and why, or empty |
| `format` | the format's own data: PyPI core metadata (for PEP 658), npm's version manifest (the `package.json` slice the packument shows), OCI media type, config digest, platform and `subject` |

### 5.3 The index

Hosted rows gain `version`, `published_at`, `state` and `hold`. Two tables, `pointers` (tags and dist-tags) and `tombstones`, are filled from `records/`. The index is still disposable: a rebuild reads `meta/` and `records/` (§11).

## 6. Uploads

### 6.1 The common path

1. **Authenticate and authorise:** `write` on the repo (§7). A `read_only` repo answers `405`; no credentials, `401`; anonymous never writes.
2. **Size:** `Content-Length` is checked against `max_upload` before reading, and the stream is cut past it: `413`.
3. **Stream to `tmp/`**, hashed as it arrives: sha256 always, and the format's own digest (sha512 for npm, the OCI digest's algorithm).
4. **Format checks** (§8): names, versions, digests, tombstones, immutability.
5. **Audit** the `publish` (key, sha256, size). If the audit log cannot be written, the upload is refused before anything is committed (auth spec, fail closed).
6. **Commit under the package lock**: a lock on (repo, package) held from the immutability check to the commit, so that two concurrent uploads of one version never both pass. The object and its sidecar, then the pointer records, then the index row.
7. **Answer** the client.

If the commit fails after the audit record, `publish.failed` is audited. A crash between the two leaves an audit record without an object, which is harmless: the client got no success and retries. The order exists so that the opposite, an object without a record of who published it, cannot happen.

### 6.2 Disk

Hosted objects are never evicted by cleanup rules 1, 2 or 3: rule 3 (`min_free`) evicts from the proxy LRU only. When free space is under `min_free` and the proxy LRU has nothing left, uploads get `507 Insufficient Storage`, audited, with a dashboard event. An earlier event is raised when free space comes within 10 % above `min_free` while hosted repos hold most of the disk; it lists the hosted repos by size.

## 7. Permissions and audit

### 7.1 Levels

| Action | Level |
|---|---|
| download, list, search | `read` |
| upload, set or move a tag or dist-tag, yank, unyank, deprecate | `write` |
| delete a file, version, manifest or tag | `delete` |
| hold, release, run retention now, remove a tombstone | `admin` |

The `anonymous` group's `*` never matches a hosted repo (auth spec §4.2); a hosted repo is anonymously readable only when named in the group's grants.

### 7.2 The token repo scope

```
kissmirror token create ci-bot --name "apps-ci push" --repos apps-ci,buildcache --expires 90d
```

- The rights of a request are the owner's grants, restricted to the token's `repos`, then capped by `read_only`. A scope only narrows; it never grants a right the owner lacks.
- Exact repo names; no scope means every repo of the owner, as today.
- The scope is shown on the Tokens and Access pages, recorded in `token.create`'s detail, and carried by `auth export` and `import`. A request outside it gets `403`, audited as a refusal.

### 7.3 Audit actions

`publish`, `publish.failed`, `overwrite` (raw; old and new sha256), `tag.set` and `tag.delete` (OCI tags and npm dist-tags; old and new target), `yank`, `unyank`, `deprecate`, `delete` (the sha256 of what went; the tombstone written), `hold`, `release`, `tombstone.remove`, `retention.delete` (one record per unit) and `retention.pass` (a summary per repo), `retention.stopped` (the safety valve). Each carries the actor, the token id and the client address.

## 8. Formats

### 8.1 raw

- `PUT /<repo>/<path>` stores a file (`curl -T`): `201`. With `overwrite: false`, a PUT of an existing path answers `200` for identical bytes (a retried job) and `409` otherwise; with `overwrite: true` it replaces the file, audited as `overwrite`.
- `DELETE /<repo>/<path>` (`delete`) removes it and writes a tombstone, which blocks reuse only under `overwrite: false`.
- The directory listing of a hosted raw repo is rendered from the index.

### 8.2 PyPI

- **Upload:** the legacy `POST /<repo>/` multipart form (`:action=file_upload`), which twine, `uv publish` and poetry all speak.
- **Checks:** the file name parses as a wheel or an sdist; the project name is normalised (PEP 503) and the version valid under PEP 440; the file name's name and version match the form's; `sha256_digest`, when sent, matches; a wheel's `METADATA` is extracted and its name and version match too.
- **Duplicates**, as PyPI.org answers them: an identical file, `200` (no change); another file under the same name, `400 File already exists` (the text `twine --skip-existing` recognises); a tombstoned name, `400 This filename has already been used`.
- **Serving:** PEP 503 HTML and PEP 691 JSON rendered from the index, with hashes, `requires-python`, `yanked` and, for wheels, the `.metadata` file (PEP 658, PEP 714), through the render cache.
- **Yank and unyank** have no client API on PyPI: `kissmirror pypi yank <repo> <project> <version> --reason …` and `unyank`, a button in the admin UI, and the admin API.

### 8.3 npm

- **Publish:** `PUT /<repo>/<package>` with the packument-shaped body carrying **exactly one new version** and its base64 tarball in `_attachments`.
- **Checks:** the tarball's sha512 equals `dist.integrity` and its sha1 `dist.shasum`; `package/package.json` inside the tarball has the same name and version; the version is valid semver; scoped names (`@corp/lib`) are accepted. A version that exists or is tombstoned is refused (`403`, npm's answer for "cannot publish over").
- **Also:** `npm dist-tag add | rm | ls` (`/-/package/<package>/dist-tags/<tag>`); `npm deprecate` and `npm unpublish <package>@<version>` (the packument PUT carrying the `_rev` KissMirror serves, and the tarball DELETE); `npm whoami`. `npm login` is not supported: tokens go into `.npmrc` as `_authToken`.
- **Serving:** the full and the abbreviated (`application/vnd.npm.install-v1+json`) packuments, rendered from the index with `time`, `dist-tags` and `deprecated`, through the existing render cache.

### 8.4 OCI

- **Blob uploads** per the distribution spec: monolithic (`POST …/blobs/uploads/?digest=`), chunked (`POST`, ordered `PATCH` with `Content-Range`, `PUT ?digest=`), and the session's status (`GET`). Sessions live in `tmp/` and expire after one hour idle.
- **Cross-repo mount** (`POST …?mount=<digest>&from=<repo>`): `201` without copying when the caller has `read` on the source repo and the layer is in the same store; otherwise `202` and an ordinary upload, so that a mount never leaks a layer between repos.
- **Manifests:** `PUT` by tag or digest. Any media type is accepted, for manifests, configs and layers (BuildKit caches, Helm charts, ORAS artifacts, cosign signatures). Every blob and child manifest a manifest references must be present: otherwise `MANIFEST_BLOB_UNKNOWN` or `MANIFEST_UNKNOWN`.
- **Immutable tags:** re-pointing a tag that `immutable_tags` covers to another digest is refused with the error code `DENIED` (status `409`, confirmed against docker and buildx in the client matrix); the same digest answers `201`.
- **Referrers** (OCI 1.1): a manifest's `subject` is recorded, and `GET /v2/<repo>/<image>/referrers/<digest>` answers with the `artifactType` filter, so that cosign and notation signatures and SBOMs attach to images.
- **Deletes** (`delete`): a manifest by digest, with its tags; a tag (OCI 1.1). A layer goes when its last reference goes (OCI spec §6.4).
- **Listings:** `tags/list`, paginated; `_catalog`, listing only the images the caller can read.

## 9. Retention, holds and deletes

### 9.1 Rules

```yaml
retention:
  - match: 'v\d+\.\d+\.\d+'
    keep_days: 730
  - match: 'rc-.*'
    keep_last: 10
  - match: '[0-9a-f]{7,40}'
    keep_days: 15
    keep_if_used_days: 7
  - untagged_days: 1
```

What a rule applies to depends on the format:

| Format | Unit | `match` against | `keep_last` counts per |
|---|---|---|---|
| raw | a file | its path | directory |
| PyPI | a version, with all its files | the version | project |
| npm | a version | the version | package |
| OCI | a tag; an untagged manifest | the tag | image |

- The **first rule that matches** a unit decides; a unit that no rule matches is kept. A rule without `match` matches every unit; an `untagged_days` rule matches only OCI manifests with no tag.
- Within its rule, a unit is **kept** if it is younger than `keep_days` (since publish, or since the tag was set), or among the `keep_last` most recent, or, past both, **used** within `keep_if_used_days`.
- **Used** reuses the access stamps (core §9.2): a download for raw, PyPI and npm; a manifest `GET` or `HEAD` by tag or digest for OCI (a `docker pull` of an image already present sends only a `HEAD`). Layer downloads do not count. A publish is not a use, nor is a hold, a release or a change of state: a unit nobody downloaded is "never used".

### 9.2 Never deleted by retention

- A held unit.
- An npm version a dist-tag points to, `latest` first.
- An OCI manifest referenced by a kept index: the platform manifests of a multi-arch image stay with their parent.
- A referrer (a signature, an SBOM) while its subject is kept; it goes with its subject.

When retention removes the last tag of a manifest that no index references, the manifest goes in the same pass. `untagged_days` is for the manifests a moved tag left behind, the BuildKit cache case.

### 9.3 Tombstones

Retention writes tombstones like a manual delete. PyPI file names and npm versions stay unusable for ever; OCI digests need none; raw tombstones block reuse only under `overwrite: false`. `kissmirror tombstone rm <repo> <key>` (`admin`, audited) serves the rare legitimate reuse.

### 9.4 Running it

- Nightly, in the cleanup pass (`cleanup.at`), under its one-pass lock, in batches of 500.
- `kissmirror retention plan <repo>` and a per-repo page of the admin UI show the next pass: what would be deleted, with size and rule, and what is kept and why (hold, dist-tag, used so many days ago, parent index).
- `kissmirror retention run <repo>` (`admin`) runs a pass now.
- **Safety valve:** a pass that would delete more than `retention_max_fraction` (default 0.5) of a repo's units, and more than ten of them (a small repo turning over is normal), deletes nothing in that repo, audits `retention.stopped`, raises an event, and waits for `kissmirror retention run <repo> --confirm`. A regex typo cannot empty a release repo.

### 9.5 Holds

`kissmirror hold <repo> <unit> --reason …` and `kissmirror release <repo> <unit>` (`admin`, audited), also on the unit's page in the admin UI. A hold exempts a unit from every retention rule and is shown in the dry run.

## 10. Guides

- **Per client**, with a scoped token: `.pypirc`, `uv publish`, poetry; `.npmrc` (`@corp:registry=…` and `_authToken`); `docker login`, buildx, crane, helm, oras, cosign.
- **Until groups exist:** npm by scope, OCI by path, PyPI with uv's per-package index pinning. The guide warns that pip's `--extra-index-url` mixes a hosted repo with PyPI.org by highest version, the dependency-confusion hole, and should only be used with hosted-only indexes.
- **Laying out repos by lifecycle:** one repo per lifecycle (`apps-ci` 15 days, `apps-snapshots` 90 days, `apps` 2 years with immutable release tags), tokens scoped per repo, the group step for one pull address later.
- **The BuildKit registry cache**, on local disk and never on an S3 store:

  ```yaml
  buildcache:
    type: hosted
    format: oci
    retention:
      - untagged_days: 1
      - keep_days: 14
        keep_if_used_days: 7
  ```

  with `--cache-to type=registry,ref=…/buildcache/<app>:<branch>,mode=max,image-manifest=true,oci-mediatypes=true,ignore-error=true`. Retention bounds it by age, not by size; a size-bounded cache repo type is a later step.
- **Backups.** Hosted repos on local disk are originals and nothing else holds a copy. Back up the data directory except `tmp/` and the SQLite index, with `auth/` and the audit log: volume snapshots (LVM, ZFS, a cloud disk snapshot) or restic and borg. Times must be preserved (`rsync -a`); `kissmirror index restamp` repairs a copy that lost them. The dashboard shows "hosted repos on local disk: N GB, not replicated" until they live in an S3 store.

## 11. Rebuild and reconcile

- **Rebuild** reads `meta/`, with the hosted sidecars' records, and `records/`. Access stamps are set to now (core §9.3), which can only delay a `keep_if_used_days` deletion.
- **Reconcile**, for hosted repos, is stricter than for proxy repos, because their objects are originals:
  - an object without a sidecar, older than the grace period, is removed only when the index has no row for it **and** it is newer than the index's last build: an upload that crashed before its answer. With a row, or older than the index (a rebuild cannot index an object whose sidecar is gone), it may be a published original: a tombstone naming its sha256, not older than its publish, finishes the delete a crash cut short; otherwise its bytes are kept and reported (`hosted_no_sidecar`), not served, until its sidecar is restored from a backup or an operator removes it by hand, accepting the loss;
  - a sidecar whose object is gone, or a tag or dist-tag pointing to nothing, is **data loss**: an event per key and a metric, never a silent removal. `kissmirror admin reconcile --accept-missing <repo>` (`admin`, audited) removes such rows and pointers.

## 12. Testing and acceptance

### 12.1 Tests

- **Format checks**, with unit tests and fuzzing: PyPI multipart forms and file names, npm packument bodies and tarballs, OCI manifests and `Content-Range`.
- **The OCI distribution-spec conformance suite** (push, pull, content discovery, content management), in CI.
- **Client matrix, publish then install from another client:** twine, `uv publish`, poetry; npm, pnpm, yarn; docker, podman, buildx with the registry cache round trip, crane, skopeo, helm, oras, cosign sign and verify.
- **Crash tests** at each step of §6.1, in the style of `make crash`.
- **Retention scenarios:** every rule field, first match, holds, dist-tags, multi-arch parents, referrers, `keep_if_used_days` with HEAD-only pulls, the safety valve, the dry run equal to the pass that follows.
- **Permissions:** each level, the token scope narrowing and never widening, `read_only`, anonymous never writing.

### 12.2 Acceptance criteria

1. Each client of the matrix publishes to a hosted repo, and another installs what it published.
2. A PyPI file name and an npm version cannot be published twice, even after a delete; an identical retry answers as the public registries do.
3. An immutable OCI tag cannot be moved; a mutable one can; a BuildKit registry cache round trip works.
4. Every publish, tag change, yank, deprecate, delete, hold and retention deletion has an audit record; a publish with the audit log unwritable is refused.
5. `retention plan` shows exactly what the next pass deletes; the safety valve stops a pass over its fraction.
6. A token scoped to one repo cannot write to another, whatever its owner's grants.
7. The OCI conformance suite passes.
8. No cleanup rule evicts a hosted object; with the disk full, uploads get `507` and reads continue.

## 13. Plans

One spec, four plans, each mergeable and useful on its own. The letters N and O went to the RPM and Maven plans, drafted at the same time, so the hosted plans are P to S:

- **Plan P, hosted core and raw:** configuration, `_hosted` and `records/`, format 4, the upload path, the package lock, the token scope, audit actions, retention with holds, dry run and safety valve, tombstones, disk behaviour, rebuild and reconcile, the raw format, the backup guide.
- **Plan Q, PyPI:** upload, checks, rendering with PEP 658 metadata, yank, the guides.
- **Plan R, npm:** publish, dist-tags, deprecate, unpublish, whoami, rendering, the guides.
- **Plan S, OCI:** uploads and sessions, mounts, manifests, immutable tags, referrers, deletes, listings, the conformance suite, the BuildKit cache guide.

## 14. Amendments from the drafting of Plan P

Plan P was drafted code first (five lanes, an integration pass, a whole-draft review, two fix rounds and a re-review). What the drafting settled that the sections above left open, or changed:

**Configuration**
- Until its plan lands, a hosted pypi, npm or oci repo is refused ("repos.X.type: hosted <format> repos arrive with a later version"); Plan P accepts hosted raw only. `type: group` is refused as a later step.
- Every key only a hosted repo has (`read_only`, `max_upload`, `overwrite`, `immutable_tags`, `retention`, `retention_max_fraction`) is refused on a proxy repo, and `upstreams`, `unused_days` and `deny` are refused on a hosted repo, each with its own message. `immutable_tags: true` is the pattern `.*`.
- Sizes use binary units (`1GiB`), as everywhere in the configuration.
- `untagged_days` is at least 1 and stands alone in its rule; any other rule keeps something (a `keep_*` above zero).

**Store and index**
- The sidecar's version stays 1; the data directory's format is 4. Putting the marker back to 3 after something was published lets an older binary treat hosted sidecars as unreadable and remove them: the upgrade notes say a rollback is safe only before the first publish.
- A hosted commit renames the object first, then writes its sidecar (the reverse of a proxy fill), and a hosted delete removes the sidecar first: a crash leaves an object without a sidecar, which reconcile removes after the grace as an unanswered upload (when the index has no row for it and it is newer than the index), never a false data loss. An overwrite never inherits the old stamp (its time moves on when size and time would match), so the old sidecar can never describe new bytes.
- Publish and tag times are stored to the nanosecond, so that `keep_last` ranks files a CI job publishes within one second.
- `max_size` and `min_free` measure and evict proxy objects only; hosted bytes have their own gauge, `kissmirror_hosted_bytes{repo}`.

**Uploads**
- A raw file is its own package: the package lock is the key, and `keep_last` still groups by directory.
- An upload asks for room before it is read: its declared length, or nothing for a body of unknown length, which a full disk then stops with ENOSPC (507). The check never waits for a cleanup pass already running (it answers 507 after at most 5 s), a cleanup refused as busy does not use up its once-a-minute turn, and a client that goes away while it waits is not recorded as "no space" (the request log shows 499).
- Every refused publish or delete by a caller that passed admission is audited (`publish` or `delete` refused, with the reason), not only the 507: a `read_only` repo's 405 and a declared oversize 413 included, and counted in `kissmirror_hosted_uploads_total` (`refused`, `too_large`). A 401 (no credentials) is recorded by the auth audit, not as a publish.
- A DELETE of a key whose sidecar cannot be read answers 409, like a PUT, a hold and a release of it, audited `delete` refused with reason `unreadable`; retention skips such a unit.
- An identical retry answers as the public registries do and counts as `published` in the client request metrics, `identical` in `kissmirror_hosted_uploads_total`.
- A hold blocks every delete and every overwrite (409 "held (<reason>): release it first").
- An object whose bytes do not match its sidecar (an interrupted write): an overwrite repo replaces it (audited with `undescribed: true`), any other repo answers 409 naming `kissmirror index restamp`; a DELETE removes the pair, audited with `undescribed: true`. `index restamp` and `index verify` hash hosted objects and never bless other bytes.
- An original whose bytes are lost: the same bytes are a restore (audited `publish` with `restore: true`, the original record kept); other bytes answer 409 unless the repo allows overwriting (then `overwrite` with `lost: true`). A sidecar that cannot be read (undecodable, or naming another object) blocks every upload of its key, overwrite included: 409 "restore it from a backup, or ask an admin", audited `publish` refused with reason `unreadable`; a hold or release of such a key answers 409 too, while holds and releases of an undescribed object work.
- A publish or delete whose tombstone could not be written (a path conflict in `records/`) answers 409.
- A GET of a hosted raw file carries `Content-Security-Policy: default-src 'none'; sandbox` and `nosniff`: an uploaded HTML file must not run as the instance's origin.

**Permissions**
- A token with `repos` never carries the admin right, and never opens `/_metrics`.
- Once a hosted repo is configured, `/_metrics` needs a token with read on every repo, hosted ones included (decided by the user, 2026-09-27): Prometheus uses a service account in a group granted `*: read`. Anonymous search becomes the filtered, bounded one, and leftover rows of a removed hosted repo are never shown to anonymous.
- Purge and invalidate refuse a hosted repo; `retention plan` needs admin.

**Retention**
- Retention is generic over units that each format supplies; a rule with `match` never matches an untagged unit; a protected unit takes no `keep_last` place; ties rank by name; a repo without rules has no pass and no audit record.
- It runs in the nightly pass only; by hand it is `retention run` (the plan, a confirmation, the admin as actor). `admin cleanup` is cleanup only.
- A pass deletes a key only if its sha256 and publish time still match the plan; otherwise it is skipped as "changed since the plan". Undescribed objects are skipped with the restamp reason.
- A `read_only` repo is frozen: its plan keeps everything, `retention run` answers 400, and the nightly pass notes "skipped: read_only".
- The plan is built in memory (paging is for later), not in batches of 500.
- A publish is not a use: `keep_if_used_days` and the plan's "used N days ago" count downloads only. A published row starts "never used"; a hold, a release or a change of state leaves its last use as it was. A rebuild still sets the stamps to now (§11), which can only delay a deletion.

**Reconcile**
- Data loss raises one event per repo per pass with the count, a log line per key, and `kissmirror_hosted_missing_objects{repo}`. A sidecar that cannot be read is counted once, as unreadable, not also as missing.
- A tombstone with the same sha256, newer than the sidecar's publish time, finishes a delete that a crash cut short, instead of counting a loss. Presence is judged by the object's own file, so present bytes are never removed, whatever their sidecar says.
- A hosted object without a sidecar is removed only when the index has no row for it **and** it is newer than the index (the index records when its last finished rebuild started): an upload never answered. With a row, a tombstone of its sha256 not older than its publish finishes the delete; without a row and older than the index, a tombstone naming the hash of its bytes, not older than the file, does the same. Otherwise the bytes are kept and reported (`hosted_no_sidecar` in the report, the repo's event, a log line per key), not served, until restored from a backup or removed by hand. The removal of an unanswered upload takes the key's package lock, then its object lock, and looks again at the sidecar and the file's time under both. `--accept-missing` names in its planned record the held keys whose hold goes with their sidecar. Loss events of a repo that has left the configuration are shown to admins only.
- `--accept-missing` writes two records (the candidates, fail closed, then the keys removed), and writes no tombstone. One reconcile pass runs at a time; another answers 409.

**Operations and guides**
- The admin operations are served by a dedicated admin API package; a run an admin asks for is audited as that admin, nightly passes as the system.
- The disk's early warning (free space within a tenth above `min_free` while hosted bytes exceed proxy bytes) has hysteresis and is shown to admins only.
- Guides may be scoped to the repos they fit; the raw `upload` guide shows only for hosted raw repos. The backup text is the instance guide page `/_guides/hosted`, with the lifecycle layout, retention and the metrics token.

## 15. Amendments from the drafting of Plan Q (hosted PyPI)

Plan Q was drafted code first like Plan P (five lanes, a whole-draft review, two fix rounds, a scoped re-review). What it settled for PyPI, beyond §8.2:

**Files and releases**
- **A file has an identity**: the project's escaped, lower-cased name; the release key; for a wheel its build tag and its lower-cased python, abi and platform tag sets; for an sdist the kind. An upload whose identity matches another file of the project, stored or deleted, under another name is refused like that file (`400 File already exists: … is the file …` or `400 This filename has already been used …`): a file cannot come back by being spelt differently (case, `_` or `.`, zeros, tag case). Legacy `.zip` sdists are refused (PEP 625). The check reads the project's rows and tombstones in the index under the package lock (an identity column in the index is a later optimisation); while the index is built, uploads answer 503 with `Retry-After`. A hosted index write that fails (a row, its removal, a tombstone, its removal) marks the hosted part of the index stale, in memory and in the index file (Plan Q final review I2, replacing an instance-wide "not ready"): what reads the hosted rows and tombstones answers 503 or is refused while it stands (the identity check and the inheritance of an upload, which is refused before its body is read, the pypi pages and root listing, the raw hosted listings, yank, hold, release, release deletes, retention and `--accept-missing`), and reconcile leaves a hosted object with neither sidecar nor row to its next pass instead of judging it. Everything else keeps working: the index stays ready for cleanup, the disk watch, search, the proxy listings and the proxy pages, so a disk that the failed writes met full is still freed. The rebuild worker's pass runs the hosted resync (about a minute, plus a walk of the hosted sidecars and `records/`; after a restart, its first pass): it rewrites every hosted row from its sidecar under the object's lock, keeping the row's last access and hits (never reset to now, as a rebuild does), removes the rows whose sidecar is gone and the tombstone rows whose record is gone (the ghosts of a removal that failed), keeps the rows of lost objects for reconcile, rewrites the pointers, and clears the mark only if no hosted write failed while it ran. So the check never runs on a stale index. The check costs about 100 ms per upload at 9,000 rows and 50,000 tombstones. A respelling names the other file as "stored", "stored and lost" (upload it under its own name to restore it) or "recorded" (its sidecar cannot be read).
- **The release key** is the canonical PEP 440 version with trailing `.0` release segments dropped down to two (`1`, `1.0` and `1.0.0` are `1.0`; `2.0.0rc1` is `2.0rc1`), since PEP 440 holds them equal. Units (a release with all its files) are named `<project>==<release key>`; yank, hold, delete, retention `match` and the identity use it; a record keeps the version as uploaded.
- **A yank and a hold belong to the release**: a file uploaded into a release whose files are all yanked is yanked with the same reason; into a held release, it is held (the publish record says `inherited_state` / `inherited_hold`). A unit is shown yanked when every file is, held when any is.
- **Deletes**: `DELETE /<repo>/files/_hosted/<project>/<file>` at the `delete` level, and `kissmirror pypi delete <repo> <project> <version>` (admin) for a whole release under one lock, one `delete` record per file; tombstones stand for every file.

**Uploads**
- The legacy form is read with bounds: fields of at most 64 KiB (1 MiB for `description` and `license`), 256 fields, 2 MiB of field values, 3 MiB before the file part, 64 KiB after it; the file part must be the last one. A declared body past `max_upload` plus the form's overhead is refused before reading; any other is cut while it streams.
- A wheel's METADATA is read from the staged file within bounds: at most 100,000 entries, a central directory of at most 32 MiB checked before the zip is parsed (the reader never sees another directory than the one checked), METADATA of at most about 760 KiB (a record's `format` is at most 1 MiB), at most 4 wheels read at once. The directory must end where its (zip64) end record starts, with no prepended data or gap, and every counted entry must be read; the zip64 records are read exactly when Go's archive/zip reads them, so a wheel whose directory is exactly 65,535 bytes or holds exactly 65,535 entries without a zip64 record is refused (rare). `.metadata` (PEP 658/714) is served from the record.
- Every refusal of an admitted caller is audited, including form errors before a key exists (keyed by the client's file name, clipped); a body that fails, or a client that leaves, is not a refusal (not audited, counted failed), in the head of the form as much as after the file. Other bytes under the name of a stored file answer `400 File already exists` whether the file is held or not (a hold is what refuses an overwrite, which pypi repos do not allow). An identical re-upload answers 200 before the form's own checks. Versions in the form, the file name and METADATA must agree after canonicalisation.
- twine 7 refuses `--skip-existing` for any repository but PyPI's: re-running `twine upload` for the same files succeeds (identical is 200); `poetry publish --skip-existing` and `uv publish --index` (its check URL) skip what exists.

**Pages**
- Pages render from the index (the row's `summary` and `state_reason`; objectsVersion 4 rebuilds the index, which resets the proxy cache's `last_access` and hits as Plan P's bump did), never from sidecars; they are cached by a per-project generation that every change, and every index rebuild, moves; `Cache-Control: no-cache` with a weak ETag; renders are single-flighted (a render that panics answers 500 to every waiting request), and a project past 10,000 files answers 500 (cached per generation) while unit operations still work release by release. Pages and the root listing carry the hosted files' `Content-Security-Policy: default-src 'none'; sandbox`, and a hosted resync moves every generation, as a rebuild does.

**Operations**
- Yank and unyank are admin operations in this plan (CLI through the admin socket, the admin UI's retention page, the admin API); a write-level yank over HTTP is later. On the admin socket a yank of a read_only repo answers 409, too many files 507, a changed package 409.
- `retention.delete` stays one record per file.
- Audited refusals of deletes: a client's DELETE and a release delete (`kissmirror pypi delete`) audit their refusals (`delete` refused, with the reason: `read_only`, `held`, `unreadable`, `tombstone conflict`); an admin unit operation that finds its unit changed since it was read (`ErrChanged`), past the bound of files (`ErrTooManyFiles`) or absent (`ErrNotFound`) answers without a record, as nothing was attempted.
- A release delete, like retention's deletion of a unit, goes whole once every file is checked: a client that leaves does not stop it half way. One that fails part way says how many files went, and running it again finishes it.
- A lost file (its sidecar stands, its bytes are gone) is not part of the unit its release's operations lock: a release delete leaves it no tombstone (it was not there to delete), and a yank or a hold of the release made while it is lost does not reach its record. A restore of it after the delete (the same bytes uploaded again) brings it back with its own record, unheld and unyanked unless that record says otherwise. `kissmirror admin reconcile --accept-missing` is the path for lost files.

## 16. Amendments from the drafting of Plan R (hosted npm)

Plan R was drafted code first like Plans P and Q (five lanes, a whole-draft review, two fix rounds, a scoped re-review), with every flow run against npm 11, pnpm 12 and yarn berry 4. What it settled for npm, beyond §8.3:

**Names, versions and keys**
- A version's key is `<package>/-/<unscoped>-<version>.tgz`, the proxy's tarball path; the tarball URL the client sent and its attachment's name are ignored. A tombstone per key keeps a version unusable for ever.
- A publish refuses a name that is not valid for a new package (validate-npm-package-name's `validForNewPackages`: capitals and the other characters npmjs.com refuses), with npm's wording, although npm, pnpm and yarn send such names. So no two stored names differ only by case.
- The version in the body must be canonical SemVer 2.0 without build metadata (the clients strip it; `1.0.0+a` and `1.0.0+b` would be one version for npm). The tarball's `package.json` must name the same package and, after npm's loose clean (`v`, `=`, spaces, `+build`), the same version. Two versions that differ only by case (`1.0.0-RC.1`, `1.0.0-rc.1`) cannot both exist, living or deleted: their files would collide on a case-insensitive filesystem.
- An existing or deleted version answers `403 You cannot publish over the previously published versions: X.`, with "(it was deleted; npm versions are never reused)" for a tombstone. **An identical re-publish is also 403**, as npmjs.com answers (§12.2's "as the public registries do"); npm 11 checks before it sends, pnpm and yarn do not, and the guide says how a CI retry tolerates it.
- The body is read as it streams, whatever the order of its members (yarn sends `_attachments` first), the base64 tarball decoded straight into staging with its sha1, sha256 and sha512; its bounds are a declared length of at most `ceil(max_upload/3)*4 + 16 MiB`, one `.tgz` attachment (a provenance `.sigstore` attachment is refused: "provenance is not supported"), at most 8 MiB of JSON besides it, depth 64, 10,016 members per object, 1 MiB strings. `dist.integrity` and `dist.shasum` must match the bytes. The tarball is read within bounds (inflated at most min(1 GiB, max(16×, 64 MiB)), 100,000 entries, one regular `package/package.json` of at most 1 MiB, no sparse or device entries, every entry under `package/`, 4 reads at once), and `fileCount`, `unpackedSize`, `hasInstallScript` and `_hasShrinkwrap` are computed from it, never trusted from the body.

**Records and packuments**
- The record's `format` holds the version manifest as sent, without `readme`, `readmeFilename` and the client's `dist`, `deprecated`, `_npmUser` and `hasInstallScript`, with the server's `dist` and `_npmUser: {name, email: ""}`; the version's readme is kept cut to 64 KiB. The row's summary is npm's render slice, bounded at 64 KiB (1 KiB for the other formats); a larger manifest keeps the install fields only.
- Packuments, full and abbreviated (the documented abbreviated fields, `devDependencies` included), render from index rows and pointers, plus one record read for the latest version's readme, cached by generation like PyPI's pages, with a content ETag. A package holds at most 10,000 versions and 64 MiB of summaries: a publish past either is refused (413, audited "package full"), and the render stops at 64 MiB.
- Every full packument carries a `_rev` computed from the package's versions, their sha256, state and reason and its dist-tags, so that it survives restarts and rebuilds. `PUT /<package>/-rev/<rev>` and the `-rev` DELETEs check it: another answers 409 "the package changed since it was read; run the command again".

**Dist-tags, deprecate and unpublish**
- A publish sets its tag to the new version, and `latest` too when the package has none. `latest` cannot be removed, only moved. Tag names are 1 to 214 URL-safe characters, never a SemVer range, and never differ only by case from another tag of the package (a case-insensitive filesystem would fold their records): a tag that folds to `latest` without being it is refused, whether a dist-tag request or a publish asks for it (the tags a publish sets, `latest` included, are checked together), audited `tag case`; one refused while a publish's body is read is audited under the package's name, as its version's key is not known yet. Removing such a tag, left by an older version on a case-sensitive filesystem, is not refused. A version's delete moves its tags first: `latest` goes to the highest remaining release, else the highest pre-release. Every tag change is audited (`tag.set`, `tag.delete`, old and new) before it is written, fail closed. A pre-release published as `latest` by pnpm or yarn is accepted, as on npmjs.com; the guide warns. A package holds at most 1,000 dist-tags: adding one more (by `npm dist-tag add` or by a publish's tag, `latest` included) is refused with 400, audited `too many tags`, while moving an existing tag is always allowed; the reads of a package's tags are bounded accordingly. A dist-tag add or a tarball DELETE naming a version that differs from a stored or deleted one only by case answers as not published (404).
- `dist-tag add` and `rm` need `write`: `DELETE /-/package/<package>/dist-tags/<tag>` is admitted at write on a hosted npm repo (the method alone would ask for delete). npm's bulk audit and search POSTs are admitted at read and answer 404.
- Deprecation is per version (`state: deprecated`, the message at most 1 KiB, one printable line), at write; an empty message clears it, audited `undeprecate` (a new action). A metadata PUT may change only `deprecated` values; a version a later publish adds inherits nothing.
- An unpublish PUT that drops exactly one version deletes it and needs `delete`, checked on the caller once the body shows what it drops (403 "needs the delete right", audited); the tarball DELETE that follows answers 200 when the version is already gone. The whole-package `DELETE /<package>/-rev/<rev>`, which npm sends to unpublish the last version, deletes every version under one lock, whole once checked; one that stops part way says how many versions went and that running it again finishes it. No refusal of an unpublish answers 404, which npm reports as success.
- `/-/whoami` names the caller; `/-/ping` answers `{}`; `npm login` answers 501 "put a KissMirror token in .npmrc as _authToken". An admission refusal on an npm repo, proxy or hosted, has a JSON `{"error": …}` body, which npm prints.
- A unit is a version, `<package>@<version>`, split at the last `@`. Hold, release, `tombstone rm` and retention take it; a version a dist-tag points to is kept by retention (`latest` first in the reason), and a pass re-reads the tags under the lock. There is no `kissmirror npm` command: deprecate, dist-tags and unpublish are the clients' own.

**The hosted resync (all hosted formats)**
- The resync skips an unreadable sidecar whose index row exists, keeping that row. An unreadable tombstone or pointer record, a sidecar without a row, or a directory under `meta/<repo>/_hosted` or `records/<repo>` it cannot read keeps the hosted part stale: identity checks depend on them, so uploads, pages and packuments, listings, yank, hold, release and dist-tag changes answer 503 until an admin makes the named file readable or restores it (one log line per pass names it). Only entries of configured hosted repos keep the mark: an unreadable entry of a proxy repo, or of a repo no longer configured, is passed over and logged. The pointer step takes the package lock.

## 17. Amendments from the drafting of Plan S (hosted OCI)

Plan S was drafted code first like Plans P to R (five lanes, a whole-draft review, two fix rounds, a scoped re-review, an integration pass after Plan R merged), with every flow run against docker 29, buildx with BuildKit 0.33, crane, oras 1.3, cosign 3.1, helm 3 and 4, skopeo 1.22 and podman 5.8, and the distribution-spec conformance suite v1.1.1 (pull, push, content discovery and content management: 74 passed, 5 skipped by configuration). What it settled for OCI, beyond §8.4:

**Keys, digests and names**
- A layer is `blobs/sha256/<hex>` in the shared blob tree, with a reference in the repo's `_hosted`; a manifest is `manifests/<image>/-/sha256/<hex>`, whose record names the image as its package and `sha256:<hex>` as its version; a tag is a pointer record (`tags/<image>/<tag>.json`), as dist-tags are.
- Only `sha256:` and 64 lower-case hexadecimal digits are accepted, in URLs, descriptors, subjects and admin units: nothing is canonicalised, and sha512 answers `DIGEST_INVALID` "only sha256 digests are supported".
- An image name follows the distribution grammar, lower case, at most 255 bytes, each segment at most 250 (a store key's segment), no segment ending in `.json` (its tags' records would collide with a parent image's tag). OCI tags are case-sensitive: npm's case-folding check does not apply to them.
- OCI keeps no tombstones: a deleted digest can be pushed again, and its history is the audit log. `tombstone rm` on an oci repo says so.

**Manifests**
- §8.4's "any media type" applies to configs, layers and `artifactType`; a manifest itself is one of the four known types (OCI image manifest and index, Docker v2 manifest and list). Schema 1 is refused.
- A manifest is at most 4 MiB, parsed within bounds (10,000 descriptors, depth 64, 16 KiB of top-level annotations); a member spelled in another case, or given twice, is refused, so that the checked and the pulled lists cannot differ. The body's `mediaType` and the Content-Type must agree when both are there; either alone decides (helm sends no `mediaType`). Descriptors need a media type; a missing size is 0 (docker omits it for the empty layer); embedded `data` must match its size and digest. Non-distributable layers (`urls`, foreign media types) are refused `MANIFEST_INVALID`.
- Every config and layer must be a layer of this repo, every child manifest a manifest of this image: otherwise `MANIFEST_BLOB_UNKNOWN` or `MANIFEST_UNKNOWN` (400). An index entry whose media type is not a manifest type is a layer (BuildKit's `image-manifest=false` cache is such an index). Declared sizes are not compared with the stored layers, as distribution does. The subject may be absent.
- The row's summary keeps the digests the manifest references, bounded at 64 KiB (about 900 digests); a larger manifest is refused `MANIFEST_INVALID` rather than stored without its references.
- A PUT with a subject answers `OCI-Subject`, so oras and cosign write no fallback tag. A manifest by tag is served `no-cache`, by digest immutable; stored bytes are served whatever the Accept.

**Uploads**
- Monolithic (`POST ?digest=`), `POST` then `PUT`, streamed or placed `PATCH` (`Content-Range` exactly `start-end`, else 416 with `Range`), `GET` status and `DELETE` cancel (at write). A session belongs to its principal (another gets `BLOB_UPLOAD_UNKNOWN`), lives in memory with its tmp file, and ends after an hour idle, five minutes if it never received a byte, or at a restart. At most 256 open sessions per repo and 64 per principal (429 `TOOMANYREQUESTS`); `max_upload` bounds a session's total (413 `SIZE_INVALID` ends it); disk space is checked per chunk (507).
- A mount (`?mount=&from=`) tries `from` as a repo, then the default repo, then this repo, each only when the caller can read it, and answers 201 when that repo holds the layer; otherwise 202 and an upload, which reveals nothing. A mount onto a lost reference is refused so that the upload restores it.
- A blob `DELETE` is 405 `UNSUPPORTED`: layers go by the collection.

**Tags, holds and deletes**
- Tag writes take the image's package lock; a tag cannot be re-pointed while its record is unreadable if it is immutable. An immutable tag re-pointed to another digest is 409 `DENIED` "tag X is immutable (immutable_tags)", audited; the same digest answers 201 and writes nothing; the manifest by digest is stored either way. A client cannot remove an immutable tag, by untagging or by deleting its manifest: `kissmirror oci delete <repo> <unit>` (admin) and retention can.
- An image holds at most 10,000 tags (400 `DENIED`, audited "too many tags"), counted from the records, not npm's 1,000. Tag removals are written in one batch (each directory synced once), which keeps "the changes before a failing one stand".
- `untagged_at` is written into a manifest's record when a tag leaves it, before the pointer moves, and fails the move closed if it cannot be written.
- Units are `<image>:<tag>` and `<image>@sha256:<hex>`. A hold by tag holds the manifest the tag names, its children and its referrers, and remembers the tag: a release by that tag frees it only while the hold still names it, else the release names the digest to use. A hold does not freeze the tag name; `immutable_tags` does.
- A client `DELETE` by tag untags (202, audited `tag.delete`); by digest it removes the manifest and its tags (202), refused 409 `DENIED` when held, when an immutable tag names it, or when a kept index lists it. A client delete does not cascade to children or referrers; retention and an admin's delete do, and an admin may delete a referrer by its digest. A whole-image delete does not exist.
- Retention: `keep_*` count an image's tags; `untagged_days` counts from `untagged_at` (a never-tagged manifest from its publish); untagged children and referrers stay while their index or subject stays.

**Layers go by collection**
- §8.4's "a layer goes when its last reference goes" becomes: at the nightly pass, for every hosted oci repo with or without rules, a layer that no manifest record of the repo references and that has not been used for 24 hours (its publish, a mount, an identical upload, a HEAD or GET) is removed, without a tombstone, under its layer lock and checked again there. The mark is read from the manifest records, not the index, and waits for the index to be ready; an unreadable record stops the collection (event, `gc_error`). One `retention.pass` record per repo carries the count, the bytes and the first 100 digests, written before the sweep, fail closed. A pass the safety valve stopped collects nothing. The collection finishes a layer a kill left half removed.
- Reconcile never removes the bytes of a layer whose reference is lost: it reports it (`HostedNoSidecar`) and leaves unreferenced ones to the collection.

**Listings and referrers**
- `tags/list` gives every tag, with `n`, `last` and `Link`. `_catalog` lists the images of the hosted oci repos the caller can read (a repo's images under `<repo>/`, the default repo's bare, a listener's own), never proxy repos, paged at 1,000 with `Link`; anonymous with nothing readable is challenged, a token with nothing readable gets an empty list.
- `GET …/referrers/<digest>` answers an image index of the image's manifests whose subject is that digest (found in the index, then decoded), with `?artifactType=` applied and `OCI-Filters-Applied`, paged at 4 MiB with `Link`; an image with more than 10,000 manifests answers 500 rather than a partial list.
- Tag resolution and tag writes read the records, so pulls and pushes by tag work while the hosted part is stale; listings, referrers and deletes answer 503 then.

**Configuration and serving**
- A hosted oci repo may be `oci.default_repo` or have a `listen:`. `oci.default_repo` is required only while a proxy oci repo is enabled; without one, `/v2/` is answered by the server and a bare `/v2/<name>` is `NAME_UNKNOWN`.
- podman, skopeo and buildah (containers/image) ping `/v2/` without credentials and never send them when it answers 200, which it does on a listener whose anonymous group reads an oci repo. Such a listener serving a hosted oci repo is warned about at start and on the dashboard (to viewers who can read the repo); the guides push through the hosted repo's own `listen:` port. A Bearer token flow is a later step.
- Every OCI answer's error is the distribution JSON (`{"errors":[…]}`), the proxy's included; client texts carry no internal prefixes or store messages.

**Operations and guides**
- `kissmirror oci delete <repo> <unit>` (admin, `/hosted/oci/delete`) deletes a unit, immutable tags included; `kissmirror hold` prints the digest it held. The retention page shows image, tag or digest, what keeps a manifest, and the last collection's count; the plan does not preview the collection. Yank, `pypi delete` and `tombstone rm` on an oci repo name what to use instead.
- Guides: docker login and push, buildx multi-platform and registry cache, crane, oras, helm, cosign (offline key pair; referrers), podman and skopeo through the repo's port, and the lifecycle layout (`apps` with immutable release tags and `untagged_days`, `buildcache`); the mirror guides are for proxy repos only.

**All hosted formats**
- The index records that it is open. A start after a process that did not stop cleanly (a kill, or a shutdown whose grace ran out with handlers still running) marks the hosted part stale and runs the hosted resync at once, not at the weekly reconcile, since a kill between a hosted commit and its row's write leaves an object without its row. Until it ends, hosted listings, uploads that check identities and deletes answer 503 (§16's resync).
