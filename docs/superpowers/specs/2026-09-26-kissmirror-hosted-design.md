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
    max_upload: 1GB            # per file or blob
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
- **Used** reuses the access stamps (core §9.2): a download for raw, PyPI and npm; a manifest `GET` or `HEAD` by tag or digest for OCI (a `docker pull` of an image already present sends only a `HEAD`). Layer downloads do not count.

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
  - an object without a sidecar, older than the grace period, is removed: an upload that crashed before its answer;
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

One spec, four plans, each mergeable and useful on its own:

- **Plan N, hosted core and raw:** configuration, `_hosted` and `records/`, format 4, the upload path, the package lock, the token scope, audit actions, retention with holds, dry run and safety valve, tombstones, disk behaviour, rebuild and reconcile, the raw format, the backup guide.
- **Plan O, PyPI:** upload, checks, rendering with PEP 658 metadata, yank, the guides.
- **Plan P, npm:** publish, dist-tags, deprecate, unpublish, whoami, rendering, the guides.
- **Plan Q, OCI:** uploads and sessions, mounts, manifests, immutable tags, referrers, deletes, listings, the conformance suite, the BuildKit cache guide.
