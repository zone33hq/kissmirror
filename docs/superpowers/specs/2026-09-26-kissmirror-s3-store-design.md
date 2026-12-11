# KissMirror: the S3 store with a local tier

Status: design approved in conversation on 2026-09-26; this document is the spec for the plan that follows.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§4.5 the commit protocol, §6.6 fills, §9 the index and access stamps, §10 cleanup), the OCI spec `2026-09-24-kissmirror-oci-design.md` (§6 shared blobs and their references), the auth spec `2026-09-25-kissmirror-auth-design.md` (grants and tokens), the HA design, a design in progress for multi-node operation that is not yet published (§3 and §5, which this spec replaces for a single node; §6.2, multi-node coordination, stays with the HA step).

Depends on: **hosted repositories on the local filesystem** (the next step, not yet specified). This spec stores what the hosted step writes; it does not define uploads, records or retention. The hosted step lays out its records so that they map one to one onto the bucket keys of §3.2.

---

## 1. Goal

An enterprise keeps its uploaded packages (builds, apps, container images) in an S3 bucket it already runs, for durability, backups, compliance and capacity: a VM is not given two terabytes, a bucket is. KissMirror must do this without the two costs seen with Nexus on S3: requests that get slower because every read goes to the bucket, and a constant flow of requests and bytes between the server and the bucket, which the organisation pays for.

The answer is a **local tier**: a fixed budget of local NVMe, say 100 GB, in front of each S3 store, holding copies of what was read recently. The bucket is the **copy of record**; the node's disk is a disposable cache.

## 2. Principles

- **The bucket is the copy of record.** An upload is acknowledged only once the object and its sidecar are in the bucket. A node lost after the acknowledgement loses nothing.
- **S3 is never on the path of a local hit, nor of housekeeping.** A hit, an access stamp, a `404`, a metadata document, cleanup and the weekly reconcile make no GET or PUT to the bucket. What reaches S3 is: uploads, first reads of an object the local tier does not hold, deletes, and one paced LIST a week.
- **The index can be rebuilt from the bucket alone.** A new VM pointed at an existing bucket, with an empty disk, comes back without a manual step.
- **The bucket's layout is ready for several nodes.** No node names, no temporary files, no locks in the bucket. Coordinating several nodes (PostgreSQL) is the HA step's; this spec only keeps the door open.
- **S3 is for hosted repositories.** Proxy repos are caches and always live on local disk, in every deployment, multi-node included. Keeping proxied content for years is done by promoting it into a hosted repo (a later step), an explicit decision rather than a side effect of caching.
- **Only the basics of S3 are required.** PUT, GET, ranged GET, DELETE, LIST and multipart upload, with strong read-after-write consistency. Versioning, replication, Object Lock and lifecycle rules are the bucket owner's, and documented (§9).
- **KissMirror drives every delete.** Bucket lifecycle rules never expire current objects: they know neither tags nor shared layers, and would remove what the index still lists (§9.2).

## 3. Configuration and layout

### 3.1 Stores and repos

```yaml
data: /var/lib/kissmirror             # local disk: proxy repos and the local tier of every S3 store
stores:
  archive:
    type: s3
    endpoint: https://s3.fr-par.scw.cloud
    bucket: kissmirror-prod
    prefix: ""                        # several instances or environments can share a bucket
    region: fr-par
    access_key_env: S3_ACCESS_KEY     # or access_key_file / secret_key_file
    secret_key_env: S3_SECRET_KEY
    ca_file: ""                       # a CA bundle for an internal S3 endpoint
    insecure: false                   # plain http://, for a local MinIO in development only
    local_cache: 100GB                # this store's local tier budget
repos:
  apps:                               # hosted (the hosted step)
    store: archive
  pypi:                               # proxy: always local
    upstreams: [{ preset: pypi.org }]
```

- `store` defaults to `local`, the data directory. A configuration without `stores:` is unchanged.
- A proxy repo with `store:` naming an S3 store is a configuration error: `repo pypi: proxy repos are caches and stay on local disk; to keep proxied packages, promote them to a hosted repo`.
- `local_cache` is **required** for an S3 store, with no default: it is the one sizing decision the operator must make. It is at least 1 GB.
- An `http://` endpoint is refused unless `insecure: true`, which logs a warning at every start.
- Credentials follow the rules of upstream credentials (`*_env` or `*_file`, never inline).

### 3.2 Bucket layout

Under `prefix`, the same keys as the local layout:

```
kissmirror.json                       # store identity: format version, store id, created_at
objects/<repo>/<key>                  # the bytes
meta/<repo>/<key>.json                # the sidecar
blobs/sha256/<hex>                    # OCI layers, shared by the repos of this store
```

- There is no `tmp/`, no lock file and no node name: uploads in progress live on local disk (§4.1).
- `kissmirror.json` is written when the store is first used, and read at every start. A bucket and prefix holding another store id, or a newer format version, stop the start with a message naming both. Two configurations cannot write over each other's data by mistake.
- A sidecar is written once per upload. It changes only for what the hosted step defines on records (a tag moved, a retention hold). `checked_at` is never written for a hosted object, which is never revalidated, and access stamps never leave SQLite.

### 3.3 The local tier

The local copies of an S3 store's objects live in the data directory with the core layout (`objects/<repo>/…`, `meta/<repo>/…`) and commit protocol. Repo names are unique across stores, so the paths never collide. A local copy is a copy: losing it costs one GET from the bucket.

## 4. Writing and reading

### 4.1 Upload

An upload of a hosted object is acknowledged only once it is durable in the bucket:

1. The client's body streams to `tmp/` on local disk and is hashed as it arrives (core §4.5).
2. The hosted step's checks run: digest, name, version, and whether the version exists. That last check reads the **local index**, never the bucket.
3. The object is written to the bucket: one PUT up to 64 MB, multipart above (64 MB parts, 4 in parallel), always with the `x-amz-checksum-sha256` header, so that the bucket checks the bytes it received.
4. The sidecar is written to the bucket **after** the object. As on disk, a sidecar in the bucket means a complete, described object.
5. The object is committed to the local tier (the core commit protocol) and its index row is written, with `local = 1`.
6. The client is answered (`201`, or what the format requires).

On failure:

- **S3 unreachable, slow past its timeouts, or refusing:** the upload fails with `503`, `tmp/` is discarded, nothing is committed. Reads are not affected.
- **Crash between 3 and 4:** an object without a sidecar is an orphan in the bucket; reconcile removes it after the grace period (§6.2).
- **Crash between 4 and 5:** the bucket holds a complete object the index does not know; reconcile adds its row (§6.2), and a rebuild would too.

On a single node, two uploads of the same key are serialised by the engine's key lock. Several nodes writing the same repo is the HA step's (conditional writes or PostgreSQL).

### 4.2 Reads

- **Local hit:** served from the local tier with `sendfile`, and the access stamp is recorded in memory as for any object (core §9.2). The bucket is not touched.
- **Local miss, row in the index:** a **fill whose source is the bucket**, with the machinery of core §6.6: one GET, streamed to `tmp/` and to every waiting reader at once, on a context detached from the clients, checked against the sidecar's sha256, then committed to the local tier (`local = 1`). Concurrent readers share the one GET.
- **Range request on a local miss:** answered with a ranged GET to the bucket, and a background fill brings the whole object into the local tier.
- **Not in the index:** `404`, without asking the bucket. A scanner probing random paths costs no S3 request. The one exception is a rebuild in progress (§6.1).
- **Metadata documents** of hosted repos (npm packuments, the PyPI simple pages, apt `Packages`, OCI tag lists) are rendered locally from the index. Their inputs are the sidecar records, which the index holds; how those records are shaped is the hosted step's.

## 5. The local tier and cleanup

### 5.1 Evict and delete

For an S3 store, two operations differ:

- **Evict** removes the local copy only. The object stays in the bucket; its index row stays, with `local = 0`. The next read is a fill from the bucket.
- **Delete** removes the object from the bucket, from the local tier and from the index. Only the hosted step's retention and the admin purge delete. Cleanup never deletes an object of an S3 store: it only evicts.

The index gains a `local` column (1 for every row of a local store) and the index `(repo, local, last_access)`.

### 5.2 Cleanup rules

The rules of core §10, updated:

- **Rule 1, unused (`unused_days`)** applies to proxy repos only. Hosted repos, whatever their store, follow the hosted step's retention.
- **Rule 2, size (`max_size`)** covers the local store only. The local tiers of S3 stores do not count against it.
- **Rule 2b, local tier (new):** for each S3 store, while its local copies exceed `local_cache`, evict the least recently used copies until they are at ninety per cent of it. The query is rule 2's, restricted to the store's repos and `local = 1`, in batches of 500; the size is summed from the index.
- **Rule 3, disk (`min_free`)** evicts the local copies of S3 stores first, least recently used across all of them, because they are the cheapest to get back (no upstream, known intact), and only then the proxy LRU.

A pass runs rule 2b at the nightly cleanup, and at once when an upload or a fill commits a copy that takes its store over `local_cache`.

### 5.3 OCI layers

In the bucket, a layer is one `blobs/sha256/<hex>` per store, shared by the references of every repo of the store (OCI spec §6). Reference counts come from the **index** (the `objects_blobs` index), never from listing the bucket. Deleting the last reference deletes the blob from the bucket. In the local tier, the unit of eviction is the layer file, dated by the most recent access of any of its references (`index.Blobs` already computes this).

### 5.4 Cost visibility

Metrics:

- `kissmirror_s3_requests_total{store, op}`: `put`, `get`, `get_range`, `list`, `delete`, `multipart_create`, `multipart_part`, `multipart_complete`, `multipart_abort`.
- `kissmirror_s3_request_errors_total{store, op, kind}`: `timeout`, `status_4xx`, `status_5xx`, `network`, `checksum`.
- `kissmirror_s3_bytes_total{store, direction}`: `in` (uploads) and `out` (reads, which the organisation pays as egress).
- `kissmirror_local_tier_bytes{store}`, `kissmirror_local_tier_budget_bytes{store}`, `kissmirror_local_tier_requests_total{store, result}` (`hit`, `fill`), `kissmirror_local_tier_evictions_total{store, rule}`.

The dashboard gives each S3 store a card: its state, the local tier's hit ratio and use against `local_cache`, and the bytes read from the bucket over 24 hours ("archive: 98.7 % served locally, 4.2 GB read from S3 in 24 h"). A falling hit ratio tells the operator that `local_cache` is too small.

### 5.5 Not in this step

Pinning objects in the local tier, warming a new node (`admin warm`), and a budget per repo. The LRU and the metrics come first; a real need adds them later.

## 6. Rebuild and reconcile

### 6.1 Rebuild

When the index does not describe the store (a new VM on an existing bucket, a lost data directory, a lost index):

- For each S3 store, LIST `meta/` and GET every sidecar, 32 at a time, and write a row per complete object with `local = 0`. A local copy that is still on disk and whose sidecar matches marks its row `local = 1`.
- As for the local store (core §9.3), `last_access` is set to now: nothing is evicted early, and cleanup never deletes an object of an S3 store anyway.
- At 200,000 objects this is about 200 LIST requests and 200,000 small GETs: cents on AWS, minutes of wall time, once.
- **While a store's rebuild runs**, a lookup that misses in the index for one of its repos falls back to a GET of the sidecar, so that a client never gets a false `404`. The fallback ends when the store is marked ready.

### 6.2 Weekly reconcile

Reconcile of an S3 store compares a LIST of the bucket with the index. It is paced like the local walk (core §9.3) and makes no GET for an object the index knows:

- **A sidecar the index does not know:** GET that sidecar and add the row.
- **A row whose sidecar is gone from the bucket:** reported as data loss, with an event per object and a metric. The row is kept. `kissmirror admin reconcile --accept-missing <store>` removes such rows, audited.
- **An object without a sidecar, older than 24 hours:** an orphan (an upload that crashed), deleted.
- **Multipart uploads started more than 24 hours ago:** aborted (`ListMultipartUploads`).

The 24-hour grace is longer than any upload. The guides also give the bucket lifecycle rule `AbortIncompleteMultipartUpload` (1 day) as a second safety.

## 7. Failures

| Situation | Behaviour |
|---|---|
| S3 unreachable | Local hits are served. A miss on an object the index knows gets `503` with `Retry-After: 30`. Uploads get `503`. The node reports itself **degraded, not down** (`/_status`, readiness stays up so the load balancer keeps it), with an event and the error metric. |
| S3 slow | Timeouts per operation: connect 5 s, first byte 30 s, idle between reads 60 s. A multipart part is retried three times with backoff. A local hit never waits on S3. |
| Checksum mismatch on a fill from the bucket | The copy is neither served nor committed. The client gets `502`; an event names the object as corrupt in the bucket. Nothing is deleted automatically. |
| The bucket answers 404 for an indexed object | Data loss: an event, the row kept and reported (§6.2), the client gets `502`. |
| Wrong or expired credentials | At start, KissMirror reads `kissmirror.json` and writes then deletes `_probe/<random>`; a failure stops the start with the S3 error. At runtime a `403` raises an event. |
| Wrong bucket or prefix | A foreign store id or a newer format stops the start (§3.2). |
| Local disk lost | The data directory is recreated and the index rebuilt from the bucket (§6.1). |

## 8. Encryption

- **In transit, in this step:** TLS to the endpoint is required, with `ca_file` for an internal CA. `insecure: true` is the only way to plain HTTP.
- **At rest, documented:** the bucket's default encryption (SSE-S3, or SSE-KMS set on the bucket) needs nothing from KissMirror. The local tier is protected by the operator's disk encryption (LUKS, an encrypted volume), like the rest of the data directory.
- **Later:** `sse: kms` and `kms_key_id` on the store, sent on every PUT, for organisations that require the key per object. SSE-C and encryption by KissMirror before upload are out: they break ranged reads, bring key management into KissMirror, and add nothing to SSE-KMS against the threats that matter here.

## 9. Guides

### 9.1 Recommended bucket settings

- Versioning on, with a lifecycle rule expiring noncurrent versions after 30 days: any delete by retention or purge can be undone for 30 days.
- `AbortIncompleteMultipartUpload` after 1 day.
- Replication to a second region or site if the organisation's policy asks for it; KissMirror is unaware of it.

### 9.2 Lifecycle rules: what not to do

No lifecycle rule may expire **current** objects under the store's prefix. A rule does not know tags; a layer shared by a 15-day commit image and a 2-year release would go with the first; and the index would still list what the rule removed, which reconcile reports as data loss. Retention belongs to KissMirror (the hosted step).

### 9.3 Object Lock (WORM)

KissMirror does not set Object Lock in this step, and works on a bucket where the owner configured it:

- Enable Object Lock at bucket creation (it requires versioning), with a default retention in governance or compliance mode.
- A delete by retention or purge then succeeds as a delete marker, and the locked versions stay until their retention date. Match the lock period to the longest retention of the store's repos, or expect locked versions to outlive KissMirror's retention.
- Native Object Lock (KissMirror setting a retention date per release, and retention refusing to delete what is locked) is a candidate for the hosted step's compliance work.

### 9.4 Laying out repos by lifecycle

The recommended layout keeps one hosted repo per lifecycle, with a store chosen for each, and a group repo (a later step) as the single pull address:

```yaml
repos:
  apps-ci:        { type: hosted, format: oci, store: local }     # commit builds, 15 days
  apps-snapshots: { type: hosted, format: oci, store: archive }   # 90 days
  apps:           { type: hosted, format: oci, store: archive }   # releases, 2 years
  apps-all:       { type: group, members: [apps, apps-snapshots, apps-ci] }
```

Commit builds, short-lived and pulled by the next stage of their own pipeline, never reach the bucket. Retention settings, groups and promotion are the hosted and group steps'; this guide is written with them.

### 9.5 Sizing `local_cache`

At least the working set of a week: what the clients read in seven days. The dashboard's hit ratio says whether it is enough.

### 9.6 Why not mount the bucket

Mounting the bucket (mountpoint-s3, s3fs, rclone) under the local store is not supported: the commit protocol needs an atomic `rename`, which mountpoint-s3 does not offer and s3fs emulates by copying, and the cache behaviour would be out of KissMirror's hands.

## 10. Testing and acceptance

### 10.1 Tests

- **The store contract:** the store conformance tests run against the tiered store, with MinIO in Docker.
- **Request counts:** an S3 fake that counts every call. The tests assert:
  - 10,000 local hits cost 0 S3 requests;
  - a `404` costs 0;
  - rendering a hosted repo's metadata costs 0;
  - a nightly cleanup, rule 2b included, costs 0;
  - a weekly reconcile of a store the index describes costs LIST requests only;
  - a rebuild of N objects costs about N/1000 LIST requests and N GETs;
  - an upload costs 2 PUTs (object and sidecar), or the multipart equivalent.
- **Faults:** S3 down, slow past each timeout, a `500` on one multipart part, corrupt bytes on a fill, a `404` for an indexed object, and a crash between each step of §4.1 (in the style of `make crash`).
- **Eviction:** rule 2b at the budget, rule 3 evicting S3 copies before the proxy LRU, the layer as the unit of eviction.
- **Live suite:** MinIO and Garage in CI; Scaleway Object Storage and AWS S3 when credentials are given; Ceph RGW when it can be run.
- **Bench:** a scenario with `local_cache` smaller than the working set, reporting the hit ratio and the bytes read from the bucket beside the throughput.

### 10.2 Acceptance criteria

1. A hosted repo on an S3 store accepts uploads and serves them; an upload is answered only after the object and its sidecar are in the bucket.
2. The request-count tests of §10.1 pass.
3. With S3 stopped, local hits are served, misses get `503`, uploads get `503`, and `/_status` says degraded.
4. A new VM with an empty data directory, pointed at the bucket, rebuilds its index and serves every object, with no manual step.
5. A proxy repo configured on an S3 store is refused with the message of §3.1.
6. The dashboard shows each S3 store's hit ratio, local use against `local_cache`, and bytes read from the bucket in 24 hours.

## 11. Later

- **Multi-node** (HA step): PostgreSQL for the index of S3 repos, the change feed, locks for scheduled jobs, access stamps shared across nodes.
- **`sse: kms`** (§8) and **native Object Lock** (§9.3).
- **Pinning, warming, per-repo budgets** (§5.5).
- **Promote** a proxied package into a hosted repo, the way to keep proxied content for years.
- **A cache repo type** (a separate step): mutable, rebuildable content evicted by use, on local disk. It has two flavours: OCI for BuildKit's `type=registry` cache, and raw HTTP GET/PUT for the Gradle build cache, the Bazel HTTP remote cache, ccache and sccache. In an HA deployment, the load balancer sends a cache repo's path to one node with failover, and the guides tell BuildKit users to set `ignore-error=true` on `--cache-to`. The GitLab runners' distributed cache speaks S3 and is pointed at an S3 server. The GitHub Actions cache protocol is not implemented.
