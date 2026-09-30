# KissMirror: signed bundles across an air gap

Status: design approved in conversation on 2026-09-28, section by section; this document is the spec for the plans that follow.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§4 the on-disk format, §5 configuration, §6 the cache engine, §7 the upstream client, §10 workers, §11 the admin surface), the firewall spec `2026-09-25-kissmirror-firewall-design.md` (§6 subjects, §6.4 the refusal, §7.1 verdicts, §8 waivers, §16 its amendments of 2026-09-28: ICAP, `scan_content`, RPM, apk and Maven subjects, the verdict at sealing), the auth spec `2026-09-25-kissmirror-auth-design.md` (§4.2 grants, §8 the audit log), the format specs (PyPI in step 1 §8, npm, OCI, apt, apk, RPM, Maven), the hosted spec `2026-09-26-kissmirror-hosted-design.md`, and VISION.md §6 (air-gap mode).

---

## 1. Goal

A site whose build network has no route to the internet gets the packages it needs from a KissMirror on the connected side, through files that cross the gap in one direction. What crosses was chosen by what builds really fetched, was judged by the organisation's policy at the moment it was sealed, was approved by a named person, and can be proved afterwards: which bundle brought this file, who signed it, what the report said.

The first buyer is regulated industry (banking, energy, health, under NIS2 and DORA): a transfer station, a human approver, evidence for an auditor. The format also works through a one-way data diode with nobody attending, because nothing in it needs an answer from the inside.

## 2. Principles

- **One binary, two roles.** An *outer* instance is connected and writes bundles. An *inner* instance is disconnected and reads them. An instance with neither role behaves as today.
- **No back-channel.** The outer instance never waits for, or needs, anything from the inside. Sequence numbers, a hash chain and idempotent imports replace acknowledgements.
- **The store crosses as it is.** A bundle carries cached objects and their sidecars; the inner instance serves them with the same handlers, at the same URLs, with the upstream's signatures intact.
- **The inner instance never dials.** It builds no upstream client. "No outbound connection" is a property a test asserts, not a configuration to get right.
- **A bundle is untrusted input.** Signatures are checked before anything else is believed, and a bundle is admitted whole or refused whole.
- **Policy at the crossing.** The verdict that counts is the one computed when the bundle is sealed, not when the object was fetched.
- **KissMirror does not carry files.** It writes a directory and reads a directory. Diodes, transfer stations and removable media are the site's.
- **Honest about what it does not resolve.** KissMirror records what clients asked for; it never runs a dependency resolver.

## 3. Scope

In:
- The roles and their configuration (§4).
- The bundle format, streams, continuity (§5) and signatures (§6).
- The outer side: the journal, companions per format, the wanted list, the gate at sealing, the report (§7).
- The inner side: the engine's inner mode, import, revocations, the held-only metadata of PyPI and npm, the wanted journal (§8).
- Refusals, the audit records, rights (§9), what people see (§10).
- All eight proxy formats: raw, PyPI, npm, OCI, apt, RPM, apk, Maven.
- Tests, the client matrix, a demo act (§12).

Out (later steps, in this order of value):
- The held-only filter for Maven metadata (it needs a parser, a renderer and a Maven version ordering that do not exist; pinned builds work without it, §8.5).
- Verification of the OpenPGP signatures of apt and RPM indexes, and of apk's RSA signatures, at sealing (OpenPGP needs a dependency; clients inside verify as today).
- Keys on hardware tokens (PKCS#11).
- Encryption of bundles.
- Hosted packages crossing the gap.
- A record of what each build fetched, as an SBOM per token (the journal of §7.1 already keeps the data).
- Transport of any kind.

## 4. Roles and configuration

```yaml
bundles:
  role: outer                     # outer | inner; absent: neither
  key_file: /etc/kissmirror/bundle-key      # outer: the instance's private key
  outbox: /var/lib/kissmirror/outbox        # outer: where bundles are written
  part_size: 1GiB
  streams:
    artifacts: {repos: ["*"], except: [trivy-db, malicious-packages], every: 1d}
    feeds:     {repos: [trivy-db, malicious-packages], every: 6h}
```

```yaml
bundles:
  role: inner
  inbox: /var/lib/kissmirror/inbox
  require_policy: true            # refuse a bundle sealed without a firewall
  streams:
    artifacts: {approvals: 1, max_age: 14d}
    feeds:     {approvals: 0, max_age: 7d}
  trusted_keys:
    - {name: outer-prod, role: instance, key: "ed25519:…"}
    - {name: a.martin,   role: approver, key: "ed25519:…", not_after: 2027-10-01}
```

- The `repos:` section is **the same file on both sides**: repo and upstream names are part of every object's path (step-1 §4), so they must match. On an inner instance an upstream's URL and credentials are read, validated and never used.
- A stream names the repos it carries, and with `every` the rhythm at which a worker seals it; without `every`, bundles are sealed by the CLI only. A repo belongs to at most one stream; a repo in none never crosses.
- `role: inner` with a hosted repo is valid: hosted repos work inside as today.
- `role: inner` fails the start when `trusted_keys` holds no key of role `instance`, or when a stream requires more approvals than there are approver keys.
- `role: outer` fails the start when `key_file` is missing, unreadable, or readable by others than its owner.
- The configuration is parsed strictly, so an older binary refuses a file with `bundles:`.

## 5. The bundle

### 5.1 Files

A bundle is a directory of plain files, named `<stream>-<seq, 8 digits>`.

| File | Content |
|---|---|
| `manifest.json` | the header (§5.2) |
| `entries.jsonl` | one line per object (§5.3) |
| `report.json` | the change report (§7.5) |
| `part-0001.tar`, … | the object bytes |
| `manifest.sig` | the signatures, one JSON line each (§6) |

- **Parts** are POSIX tar files written with `archive/tar`, uncompressed, at most `part_size` each (an object larger than `part_size` has a part of its own). A member's name is the 64 hexadecimal characters of its sha256, and nothing else: no directory, no link, no other type than a regular file.
- **Content-addressed**: an object held under three repos has three entries and one member.
- Parts may arrive in any order. A bundle is complete when every file the manifest names is present with its size.

### 5.2 The manifest

```json
{"bundle_format": 1, "stream": "artifacts", "seq": 14,
 "prev": "<sha256 of manifest 13, or of nothing for the first>",
 "full": false,
 "source": {"instance": "outer-prod", "version": "1.4.0"},
 "created_at": "2026-10-02T06:00:00Z",
 "covers": {"from": "2026-09-30T06:00:00Z", "to": "2026-10-02T06:00:00Z"},
 "policy": {"evaluated": true, "config_hash": "…", "db_version": "2026-10-02T04:00:00Z"},
 "files": [{"name": "entries.jsonl", "size": 48211, "sha256": "…"},
           {"name": "report.json", "size": 9120, "sha256": "…"},
           {"name": "part-0001.tar", "size": 1073741824, "sha256": "…"}],
 "revocations": [{"sha256": "…", "subject": "pkg:npm/example@1.2.3", "reason": "MAL-2026-1234"}],
 "lifted": ["<sha256>"]}
```

- `bundle_format` changes when a reader of the previous version would misread the bundle. An import refuses a version it does not know.
- `policy.evaluated: false` says the outer instance had no firewall; `config_hash` and `db_version` are then absent.
- Unknown fields are refused: the inner side never guesses.

### 5.3 An entry

One JSON object per line: `repo`, `upstream`, `key`, and the sidecar's fields as step-1 §4 defines them (`kind`, `name`, `url`, `size`, `sha256`, `verified`, `content_type`, `platform`, `etag`, `last_modified`, `fetched_at`). `checked_at` does not cross: the import sets it. For an OCI blob the entry is the per-repo reference, and the member is the blob.

### 5.4 Streams and continuity

- Each stream has its own sequence, starting at 1, and its own chain: `prev` is the sha256 of the previous manifest's bytes in that stream.
- The inner instance imports seq *n* only after seq *n−1* of the same stream, and checks `prev`.
- **The same bundle again** (same stream, seq and manifest hash as one already imported) is accepted and changes nothing.
- **A full bundle** (`full: true`) carries everything the stream's repos hold that passes the gate. It is accepted at any seq above the last imported, whatever its `prev`, and the chain continues from it. It brings up a new site and repairs a lost bundle.
- A seq at or below the last imported, with a different manifest hash, is a replay and is refused.

### 5.5 Feeds

The firewall's adapter fetches its databases through ordinary KissMirror repos (firewall spec §5.2): Trivy's database through an OCI repo, the malicious-packages dataset through a raw repo. A feed bundle is an artifact bundle of those repos, in a stream of its own, sealed on its own schedule. Nothing else distinguishes it.

## 6. Signatures and keys

- **Algorithm**: Ed25519, `crypto/ed25519`. No new dependency.
- **Signed message**: the bytes `kissmirror-bundle-v1\n` followed by the sha256 of `manifest.json`, in hexadecimal. The manifest covers every other file by hash.
- **A signature line**: `{"role": "instance", "name": "outer-prod", "key_id": "<first 16 hex of the public key's sha256>", "signed_at": "…", "sig": "<base64>"}`.
- **Roles**: `instance`, added by the outer instance at sealing; `approver`, added by a person.
- **An import requires** one valid `instance` signature from a trusted key, and the stream's `approvals` count of valid `approver` signatures from **different** trusted keys. A key past its `not_after` is not trusted for a bundle whose `created_at` is later.
- **Keys are files**: a private key is a PEM file, mode 0600. `kissmirror bundle key create --out <file>` writes it and prints the public key in the form the YAML takes.
- **`kissmirror bundle approve <dir> --key <file>`** is offline: it needs the bundle and a key file, not an instance. It verifies the manifest's hashes of `entries.jsonl` and `report.json`, prints the report's summary, and appends a signature. It runs on the transfer station.
- **`kissmirror bundle verify <dir> [--config file]`** is offline too: hashes always, signatures and approvals when given a configuration.
- Trust changes are YAML changes on the inner side, recorded by `config.changed` (auth spec §8.2).

## 7. The outer side

### 7.1 The journal

- `<data>/journal/YYYY-MM-DD.jsonl`, one line per **object, requester and day**: `repo`, `upstream`, `key`, `sha256`, `actor` (a user, a token's owner and id, or `anonymous`), `first_at`.
- A set in memory removes duplicates; a line is written when an entry is new for the day. A served hit costs one lookup in that set.
- Written only when `role: outer`. `journal/` is in the backup list, like `audit/`.
- The journal records requests that were **served**. A request refused by the firewall is in the request log, not here.
- Retention follows the audit log's setting (auth spec §8).

### 7.2 Selection

`kissmirror bundle create --stream <name> [--full]` seals a bundle; a worker does the same on `streams.<name>.every` when set.

1. The candidates are the journal's objects in the stream's repos since the previous bundle's `covers.to`, with their companions (§7.3). With `--full`: every described object of those repos.
2. Objects that crossed already with the same sha256 are left out. The outer instance knows what crossed from the manifests and entries it keeps in `<data>/bundles/<stream>/`.
3. The gate (§7.4) removes what policy forbids.
4. An empty selection with no revocation writes no bundle and uses no sequence number.

### 7.3 Companions

An object alone does not install. Each format declares, behind one interface, what crosses with a recorded object.

| Format | A recorded object brings |
|---|---|
| raw | nothing |
| PyPI | the project's page; the file's `.metadata` (PEP 658) when the page advertises it |
| npm | both variants of the package document (full and abbreviated) |
| Maven | the artifact's POM, its checksum files, the artifact-level `maven-metadata.xml` |
| OCI | the tag object, the manifest or index, the image manifests of the **recorded platforms**, and their blobs with the repo's references |
| apt | `InRelease` (or `Release` and `Release.gpg`) and every index file it names that the instance holds or can fetch |
| RPM | `repomd.xml`, its signature and key files, and the index files it names |
| apk | `APKINDEX.tar.gz` |

- Mutable companions (pages, documents, tags, signed indexes) are **revalidated against the upstream at sealing**, so the inside receives the current view. A revalidation that fails keeps the held copy and is noted in the report.
- For apt, RPM and apk the signed index and the files it names cross **as one snapshot**: a bundle never carries an index without the index files it names.
- A companion the outer instance does not hold is fetched through the normal engine, under the same gate.

### 7.4 The gate at sealing

- With a firewall configured, each candidate's verdict is computed at sealing, as `blocking` mode would (firewall spec §7.1), whatever the repo's own mode. A repo with `scan_content` (firewall spec §16.2) has its files' content verdicts included.
- **Excluded**: `block`, `cooldown`, `unidentified`, `scan_error`, and a subject that still has no findings after the scanner was asked (a scanner that is down seals nothing new). Each appears in the report with its reason.
- **Admitted by exception**: a subject an active waiver covers (firewall spec §8), named in the report with the waiver's id, reason, ticket and expiry.
- **Revoked**: an object that crossed earlier and whose verdict now blocks. It enters `revocations`.
- **Lifted**: a revoked object whose verdict passes again, or that a waiver now covers. It enters `lifted`.
- With no firewall, nothing is excluded and the manifest says `policy.evaluated: false`.
- Formats the firewall cannot judge (`unavailable`, firewall spec §4) cross unjudged; the report counts them as such.

### 7.5 The report

`report.json`, and `kissmirror bundle report <dir> [--format text|html]` to read it.

| Section | Content |
|---|---|
| Summary | stream, seq, period covered, counts and total size, policy evaluated or not, the scanner databases' date |
| New | per package and version (or image, or file): repo, size, publication date when known, the requesters |
| Changed | pages, documents and indexes replaced |
| Excluded | what was held back, the verdict and the finding that decided |
| Waivers | the exceptions used |
| Revocations and lifted | what the inside must stop serving, or may serve again |
| Not judged | objects of formats the firewall does not cover |
| Notes | revalidations that failed, companions that could not be fetched |

### 7.6 The wanted list

- A text file, one request per line: `<repo> <purl>` or `<repo> <path>`. Lines starting with `#` are comments.
- `kissmirror bundle want --file <list>` fetches each line through the normal engine as the caller, so the firewall applies and the journal records it. A purl is turned into the format's file requests: every file of that version for PyPI, the tarball for npm, the POM and the artifacts it names for Maven, the recorded or default platform for OCI.
- **No dependency resolution.** A wanted package whose dependencies are missing inside causes new misses there, and another round trip. Builds run on the connected side stay the recommended way; the guide says so.
- Lines that fail (not found, refused by the firewall) are printed with their reason and do not stop the others.

## 8. The inner side

### 8.1 The engine's inner mode

| Behaviour | Step-1 | Inner role |
|---|---|---|
| Upstream client | one per upstream (§7) | none is built; any code path that would dial gets an error saying so |
| A held mutable object | fresh for its TTL, then revalidated | always current, served as a `hit` |
| A miss | a fill | 404, body `not imported: <repo>/<key>`, and an entry in the wanted journal (§8.6) |
| An OCI blob whose reference is not held | a HEAD to the registry | 404 as a miss; bundles carry the references |
| OCI `tags/list` | passed through | answered from the tag objects held |
| Maven directory listings | passed through | 404 |
| Cleanup by `unused_days` | per repo | not applied to proxy repos, whatever the file says (it is the outer side's file too); `config show` says so |
| Cleanup by `max_size` | evicts | not applied to proxy repos; an import that does not fit is refused (§8.2) |
| Negative entries | kept | not used |

### 8.2 Import

`kissmirror bundle import <dir>` through the admin API on a running instance, or the inbox worker, which looks at `inbox` every minute and imports each complete bundle in sequence order per stream.

1. **Read the manifest header** with a bounded reader, and check `bundle_format`.
2. **Signatures**: §6. Nothing else in the bundle is parsed before this passes.
3. **Continuity**: §5.4.
4. **Policy**: with `require_policy`, `policy.evaluated` must be true.
5. **Hashes**: every file the manifest names; then every member of every part against its name and against the entries. A member no entry names, or an entry with no member, is a refusal.
6. **Configuration**: every entry's repo and upstream is configured and belongs to the bundle's stream.
7. **Disk**: the bytes the import will add must fit and leave `min_free` (step-1 §10).
8. **The audit record** `bundle.import` is written. If it cannot be written, nothing is imported (auth spec §8.4).
9. **Commit**, through the store's commit path, with `checked_at` set to the import time: immutable objects first, then mutable ones, and last the signed indexes and tag objects. A client never sees an index naming a file that is not there yet.
10. **Revocations and lifted** are applied (§8.3), and the render caches are told what changed (§8.4).
11. **Evidence**: the manifest, the entries, the report and the signatures are kept in `<data>/bundles/<stream>/<seq>/`. The parts are not. `bundles/` is in the backup list.

Steps 1 to 7 write nothing to the store. A crash during step 9 is repaired by importing the same bundle again: commits are idempotent, and the evidence of step 11 is what marks a bundle as imported.

A mutable object replaced by an import keeps no history inside the store; the evidence of the bundle that brought each version is the history.

### 8.3 Revocations

- A revoked sha256 is refused in every repo: 403, with the body and header of firewall spec §6.4, the reason taken from the revocation (`blocked by firewall: MAL-2026-1234 (revoked by bundle artifacts-00000014)`). Under `/v2/`: `DENIED`.
- The set lives in `<data>/bundles/revoked.json`, written with the store's commit helpers, and in memory: a hit costs one map lookup.
- The bytes stay on disk, as evidence, until an administrator purges them.
- A sha256 in `lifted` leaves the set.
- The held-only metadata (§8.4) does not list a revoked file.

### 8.4 Held-only metadata: PyPI and npm

A page recorded outside names every version the upstream has. The inner instance lists only what it holds and has not revoked.

- **PyPI**: after the existing filter, a file that is not held is dropped. `versions` (PEP 700) is rebuilt from the files kept. The PEP 658 advertisement is dropped for a file whose `.metadata` object is not held. A project none of whose files is held is absent from the root listing and answers 404.
- **npm**: a version whose tarball is not held is dropped from `versions`. `dist-tags` is rebuilt: a tag whose version is gone is dropped, and `latest` becomes the highest version held by semver order when its own is gone, as the hosted renderer does. `time` loses the entries of dropped versions. `/<name>/<version>` and the dist-tags endpoint follow.
- **What is held** comes from one index query per render, for the rows of one package under one upstream. When the index is not ready, from one store lookup per file.
- **The render caches** key on a per-package generation that the engine bumps when it commits or deletes a file of that package, modelled on the hosted generations.
- The filter exists only in the inner role. An outer or plain instance renders as today.

### 8.5 Formats without a filter

- **Maven**: `maven-metadata.xml` crosses and is served as the upstream wrote it. A build that names exact versions never reads it. A version range, a plugin declared without a version or a SNAPSHOT may pick a version that did not cross: the request is a 404 and enters the wanted journal. The matrix checks a pinned build (§12.3); the guide states the limit.
- **apt, RPM, apk**: the index is signed upstream and cannot be filtered. A package that did not cross is a 404 and enters the wanted journal.
- **OCI**: a tag that did not cross is a 404; an image index names platforms that did not cross, and a pull for one of them is a 404 on its manifest.

### 8.6 The wanted journal

- `<data>/wanted/YYYY-MM-DD.jsonl`, one line per **repo, key and day**, with the actor and, when the format can tell, the purl. Requests for keys that are not valid for the format are not recorded.
- `kissmirror bundle wanted [--since <date>] [--repo <name>]` writes the list in the form §7.6 reads. Nothing is ever sent: carrying the list out is the site's procedure.
- **A pinned version hidden by the filter causes no miss**: `pip install foo==2.1` reads the page, finds no such version and stops. `kissmirror bundle want add <repo> <purl>` and a form on the Bundles page (§10.2) record a request by name and version. They need `read` on the repo.

### 8.7 The firewall inside

- None is needed for revocations to apply.
- When a scanner is configured inside, the firewall spec applies as written. Its databases arrive by the feeds stream, and `db_max_age` is set to match that stream's rhythm.

## 9. Refusals, audit and rights

### 9.1 Refusals at import

A refusal is for the whole bundle. It writes `bundle.refused`, raises an event, shows on the dashboard, and leaves the bundle in the inbox untouched. The inbox worker does not try the same manifest hash again until the bundle's files change.

| Cause | Message names |
|---|---|
| unknown `bundle_format` | the version found, the versions supported |
| a signature that does not verify, from an unknown key, or from a key past `not_after` | the signature's name and key id |
| too few approvals | the number present, the number required |
| a gap in the sequence | the missing seq |
| a replay | the seq, and the last imported |
| a hash mismatch, a missing file, a member without an entry | the file or member |
| a member name that is not a sha256, or not a regular file | the part |
| an unknown field, a malformed line | the file and the line |
| no policy evaluated, when required | — |
| a repo or upstream not configured, or not in the stream | its name |
| not enough disk | the bytes needed, the bytes free |
| the audit log cannot be written | — |

### 9.2 Audit

Actions added to auth spec §8.2:

| Action | When | Detail |
|---|---|---|
| `bundle.create` | a bundle is sealed | stream, seq, manifest sha256, counts |
| `bundle.import` | before the commits of an import | stream, seq, manifest sha256, the signers' names and key ids |
| `bundle.refused` | a refusal | stream, seq when readable, the cause |
| `bundle.revoke` | once per import that changes the set | the sha256s revoked and lifted |
| `bundle.want` | a request by `want add`, or a `want --file` run | repo, purl or path, or the count |

An approval is not an audit record: it happens offline, and the signature kept with the manifest is the evidence.

### 9.3 Rights

| Command | Right |
|---|---|
| `bundle create`, `bundle import`, `bundle wanted` | `admin` |
| `bundle want --file` | `read` on every repo named |
| `bundle want add` | `read` on the repo |
| `bundle list`, `bundle show` | `admin`, or `read` on every repo of the stream |
| `bundle approve`, `bundle verify`, `bundle report`, `bundle key create` | none: offline, on files |

## 10. What people and tools see

### 10.1 Dashboard (public)

Per stream: the last seq, its date, its age, and a warning past `max_age` (inner) or past twice `every` (outer). An inner instance shows its role. Counts only.

### 10.2 Bundles page (signed in)

- The bundles created or imported: stream, seq, date, size, signers, a link to the report.
- The refusals, with their cause.
- Inner: the revocations in force; the wanted journal, with the form of §8.6.

### 10.3 CLI

`kissmirror bundle create | import | list | show | wanted | want` through the admin API; `approve | verify | report | key create` offline.

### 10.4 Health, metrics, request log

- `health` reports a stream past its age.
- `kissmirror_bundle_last_seq{stream}`, `kissmirror_bundle_age_seconds{stream}`, `kissmirror_bundle_refused_total{stream,cause}`, `kissmirror_bundle_revoked`, `kissmirror_wanted_total{repo}`.
- The request log's `result` gains `not_imported` and `revoked`.

### 10.5 MCP

Read-only tools added to auth spec §9.2: `bundles` (streams, last seq, ages, refusals) and `bundle_report` (one bundle's report), with the rights of `bundle list`.

## 11. Internal components

| Package | Job | Depends on |
|---|---|---|
| `bundle` | the manifest, entries, parts, chain; reading with bounds; writing | `store` |
| `bundle/sign` | keys, signatures, the trust check | — |
| `bundle/export` | selection, the gate, the report, sealing | `bundle`, `journal`, `cache`, `firewall` when present |
| `bundle/imports` | the checks of §8.2, the commits, the evidence, the inbox worker | `bundle`, `store`, `index`, `audit` |
| `bundle/revoked` | the set and its file | `store` (commit helpers) |
| `journal` | the requests journal and the wanted journal | — |
| `format/*` | each format's companions, behind one interface; the held-only filter for PyPI and npm | `index` |
| `cache` | the inner mode; the per-package generation | `bundle/revoked` |
| `index` | the query for one proxied package's rows | — |
| `config` | the `bundles:` section, the inner role's rules | — |
| `adminui`, `dashboard`, `mcp`, `cmd/kissmirror` | §10 | the admin API, `bundle` |

## 12. Testing and acceptance

### 12.1 Tests

- **Unit**: the manifest and entries round trip; the chain (gap, replay, the same bundle again, a full bundle); signatures (each role, an unknown key, an expired key, two approvals by one key); parts (bounded size, one member for an object held twice); companions per format; selection (what crossed already, a changed mutable object); the PyPI and npm filters against fixtures with held and missing files.
- **Fuzz**: the manifest, the entries and the part readers; the wanted list.
- **Engine**: in the inner mode, a miss never reaches the upstream client; a held page past its TTL is a hit; a revoked object is refused in every repo; an import bumps the generation and the next render lists the new file.
- **Hostile bundles**: a member with a path, a link, a device; a part larger than declared; an entry for a repo outside the stream; a manifest of 1 GiB; a valid signature over another manifest.
- **Crash** (`test/crash`): a kill during the commits of an import, then the same bundle again; a kill during sealing leaves no bundle and uses no seq.
- **Isolation**: the inner instance runs the whole matrix on a Docker network with no route out, with a listener counting connection attempts to every configured upstream address: zero.

### 12.2 Benchmarks

- Cache hits with the journal on: p99 latency within 2 % of off, the same throughput.
- Cache hits in the inner mode with 100,000 revocations: within 2 % of none.
- An import of 10 GiB in 50,000 objects: the time, and the share of hashing.

### 12.3 Client matrix

Rows in `test/e2e/matrix.yaml`, per format with its real client: the client installs outside; a bundle is sealed, approved and imported; the same client installs inside with the same guide snippet.

- pip and uv with and without a pinned version; npm, pnpm and yarn; Maven and Gradle with pinned versions; docker, podman and containerd by tag and by digest; apt, dnf and apk.
- A package that did not cross: what the client prints, and that the wanted journal holds it.
- A revoked package: the 403 reason reaches the terminal.

### 12.4 Demo

A new act of `./demo/run.sh`: a build outside, a bundle sealed and approved, an import into an instance with no network, the same build inside; then a revocation crossing and the refusal.

### 12.5 Acceptance criteria

1. Upgrading with no `bundles:` section changes nothing.
2. For each of the eight formats, what a real client installed outside installs inside after one bundle, with the guide's snippet unchanged.
3. An inner instance opens no connection to any upstream during the whole matrix.
4. A bundle with too few approvals, a gap in its sequence, a changed byte in any file, or an unknown key is refused whole, with a message naming the cause, and the store is unchanged.
5. The same bundle imported twice changes nothing the second time.
6. An import killed during its commits completes when the bundle is imported again.
7. With a firewall outside, a version with a blocking verdict at sealing does not cross and is named in the report; with a waiver it crosses and the report names the waiver.
8. An object revoked by a later bundle is refused inside with a 403 naming the reason, and served again once lifted.
9. `pip install` and `npm install` of an unpinned package inside pick the newest version held.
10. `kissmirror bundle approve` and `verify` run on a machine with no instance and no network.
11. The cache-hit benchmarks of §12.2 stay within 2 %.

## 13. Plans

| Plan | Content | Needs the firewall |
|---|---|---|
| 1. Format and outer side | the bundle, keys, signing, approving, verifying; the journal; selection and sealing; the report without policy sections; raw and PyPI | no |
| 2. Inner side | the role and the engine's inner mode; import and refusals; the PyPI and npm filters; the wanted journal; the Bundles page | no |
| 3. Remaining formats | companions and matrix rows for npm, Maven, OCI, apt, RPM, apk | no |
| 4. The gate | the verdict at sealing, exclusions and waivers in the report, revocations and lifted | yes |

Plans 1 to 3 run in parallel with the firewall's plans. Plan 4 follows the firewall's first plan.

## 14. Departures from earlier documents

| Earlier | Now | Why |
|---|---|---|
| VISION §6: each format adapter has two modes, *record via proxy* and *replay from bundle* | the engine has an inner mode; each format declares its companions, and PyPI and npm a filter | the store is self-describing (step-1 §4), so the handlers serve imported objects unchanged |
| VISION §6: the bundle format is open (OCI artifacts?) | a directory of tar parts with a JSON manifest | the standard library reads and writes it; a diode carries plain files |
| Step-1 §5: a proxy repo has at least one upstream, which is contacted | on an inner instance the upstreams are named and never contacted | names are part of every object's path |
| Step-1 §6.3: a held mutable object is revalidated after its TTL | in the inner mode it is current until a bundle replaces it | there is nothing to revalidate against |
| Step-1 §10: cleanup evicts by age and size | off in the inner mode | what was imported on purpose must not disappear |
| Step-1 §2: a proxy is a cache, lose it and it refills; auth spec §14: `auth/` and `audit/` must be backed up | `journal/`, `wanted/` and `bundles/` must be backed up too; an inner instance's store refills only from a full bundle | selection and evidence are records; inside there is no upstream to refill from |
| Step-1 §2: serving a page never uses the index | in the inner mode, rendering a PyPI or npm page reads the index once per package generation, and the store when the index is not ready | what is held is a listing, and the render is cached |
| Firewall spec §4: the mode decides whether a verdict blocks | at sealing the verdict is applied as `blocking` would, whatever the repo's mode | the crossing is the control the approver signs for |
| Firewall spec §6.4: a refusal comes from the firewall's verdict | it also comes from a revocation, with no scanner inside | retroactive blocking without running a scanner in the gap |
| Auth spec §8.2, §9.2 | the actions of §9.2 and the tools of §10.5 are added | — |
| PyPI (step-1 §8) and npm specs: pages list what the upstream lists | in the inner mode they list what is held | pip and npm pick the newest listed version |

## 15. Assumptions

- Pinned Maven and Gradle builds install inside without a metadata filter; plan 3's matrix rows check it first, and the filter moves into scope if they do not.
- A site's transfer carries files of `part_size` (1 GiB by default); the value is configurable down to 16 MiB.
- An outer instance seals a few bundles a day at most; selection reads the journal files of the period and the kept entries, with no index of its own.
- A few hundred thousand objects per bundle at most; `entries.jsonl` is read as a stream, never held whole in memory.
- Revocations number in the thousands, not the millions; the set is held in memory.
- The data directory marker moves by one, for `journal/`, `wanted/` and `bundles/`; an upgrade creates them empty.
- The firewall's first plan exposes the function of firewall spec §16.4, which gives the verdict of a subject as `blocking` mode would; plan 4 depends on it and on nothing else of the firewall.

## 16. Amendments of 2026-09-29 (AI spec)

- **§3, §7.3.** The Hugging Face format (`hf`, AI spec §5 to §10) is a ninth proxy format. Its row of §7.3: a recorded blob brings the commit's `info` (which lists every file with its hashes), the tree pages recorded for that commit, and the refs (`refs/{models,datasets}/<id>/-/<rev>`) that resolved to it at recording; refs are the mutable companions, revalidated at sealing.
- **§8.5.** `hf` is among the formats without a held-only filter: a file the inner side does not hold answers `EntryNotFound` and lands on the wanted journal. `paths-info` is relayed, not stored, so it answers 502 inside until a later step derives it from the held info (AI spec §14.2).
