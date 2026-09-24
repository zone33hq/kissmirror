# KissMirror step 2: Docker/OCI pull-through, layer dedup, drop-in URLs

Status: design approved in conversation on 2026-09-24; this document is the spec for the plan that follows.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (the store, the engine, the workers, the guides and the matrix, which this step extends and does not repeat) and the HA design `2026-09-18-kissmirror-ha-design.md` (the S3 tier, which the blob tree must fit).

---

## 1. Goal

`kissmirror serve` becomes a pull-through cache for container images: every OCI-compliant client on the network pulls through it from Docker Hub and the other public registries, and from private registries with pinned names. A layer is stored once whatever image, platform, registry or repo it came through. A tag that changes is seen within its TTL. A fleet behind one NAT address stops meeting Docker Hub's pull limit. Nexus-shaped URLs keep working, so that the switch from Nexus needs no client change.

## 2. Principles, in addition to step 1's

- **Content addressing where the protocol has it, and nowhere else.** Step 1 stores objects under natural paths and has no blob garbage collector. OCI blobs and manifests are named by digest by the protocol itself, so this step adds one content-addressed tree, `blobs/`, and one rule for removing a blob nobody references. Manifests and tags stay natural-path objects. Nothing else changes.
- **The mirror never chooses a platform.** An image index is served as received; each platform's manifest is cached when a client asks for it. A client on arm64 and a client on amd64 pull the same tag and get their own manifest, and the layers they share are stored once.
- **Understand the minimum, pass the rest through.** Manifests are stored and served as bytes with their media type. Unknown media types, annotations, artifact manifests and the referrers API pass through. Only what security needs is verified: digests.
- **One URL shape for every client.** `/v2/[<repo>/]<name>/...` serves dockerd's bare mirror form and every client that carries a prefix. Nexus's shapes are aliases of the same routes.

## 3. Scope

In: the pull side of the OCI Distribution API (`/v2/`, manifests, blobs, GET and HEAD; tags list and referrers passed through), seven public registries as built-in repos, private registries as upstreams with pins, bearer-token auth, Docker Hub's rate-limit signals, layer dedup, cleanup of blobs, guides and matrix rows for dockerd, containerd, podman and skopeo, BuildKit and kaniko, multi-platform behaviour, path aliases and per-repo listeners for Nexus drop-in.

Out: push, delete, catalog, hosted images, schema 1 manifests, signature verification (signatures are referrers and pass through), garbage collection beyond the reference rule of §6.4, pre-fetching every platform of an index.

## 4. Routing

### 4.1 The shape

Every OCI request is `/v2/<path>`. The router reads the first segment of `<path>`:

1. If it names an enabled OCI repo, that repo owns the request and `<name>` is the rest of the path up to `/manifests/`, `/blobs/`, `/tags/` or `/referrers/`.
2. Otherwise the **default OCI repo** owns the request and `<name>` is the whole path. The default is the built-in `docker` repo; `oci.default_repo` in the configuration names another.

`/v2/` alone answers 200 with `{}` and `Docker-Distribution-API-Version: registry/2.0`, which is how clients probe a registry.

This one shape covers every client: dockerd's `registry-mirrors` sends `/v2/library/nginx/...` (rule 2); an image reference rewritten to `<mirror>/ghcr/owner/image` sends `/v2/ghcr/owner/image/...` (rule 1); containerd's `hosts.toml` with `override_path` on `<mirror>/v2/ghcr`, podman's mirror `location = "<mirror>/ghcr"`, BuildKit's `mirrors = ["<mirror>/v2/ghcr"]` and kaniko's `--registry-map` all send the same. The client matrix proves each (§10).

A Docker Hub namespace whose name equals a repo name (`quay/…` on Docker Hub, say) is reachable as `/v2/docker/quay/...`, since `docker` is itself a repo name. The guides say so.

### 4.2 Names

`<name>` is one to N path segments, each matching the distribution spec's grammar `[a-z0-9]+(?:[._-][a-z0-9]+)*`, at most 255 bytes in total. Anything else is 400. On an upstream whose preset says `library_prefix: true` (Docker Hub), a single-segment name becomes `library/<name>` before the upstream is asked and in the store key. That is what dockerd, and kaniko through a registry map, send for official images.

### 4.3 Endpoints

| Request | Handling |
|---|---|
| `GET/HEAD /v2/` | 200, the API header, `{}` |
| `GET/HEAD /v2/<name>/manifests/<digest>` | immutable object, §6.2 |
| `GET/HEAD /v2/<name>/manifests/<tag>` | tag object with TTL, resolved to a manifest, §6.3 |
| `GET/HEAD /v2/<name>/blobs/<digest>` | blob, §6.1 |
| `GET /v2/<name>/tags/list` | passed through, not cached, the upstream's pagination headers relayed |
| `GET /v2/<name>/referrers/<digest>` | passed through, not cached |
| `POST/PUT/PATCH/DELETE` under `/v2/` | 405, body `KissMirror is a pull-through cache; it accepts no push`, `Allow: GET, HEAD` |
| `GET /v2/_catalog` | 404 |

A pinned name (§5.3) is never asked from another upstream. The deny list of step 1 applies to `<name>`.

### 4.4 Path aliases (Nexus drop-in)

Any repo may declare `aliases`, a list of URL prefixes. A request whose path starts with an alias is routed to the repo exactly as if the alias were `/<repo>`:

```yaml
repos:
  pypi:
    aliases: ["/repository/pypi-all", "/repository/pypi-group"]
```

`/repository/pypi-all/simple/requests/` is then `/pypi/simple/requests/`. An alias is one or more segments, must not start with `/_` or `/v2`, must not equal a repo name, and must not be the prefix of another alias. Guides keep printing the canonical URL; the alias is for the clients that already exist.

Nexus serves Docker repositories on a port of their own, because Docker clients need `/v2/` at the root of a host. So an OCI repo may declare its own listener:

```yaml
repos:
  docker:
    listen: ":8082"          # Nexus's connector port for this repo
```

On that listener rule 2 of §4.1 applies with this repo as the default, and rule 1 does not: `/v2/<name>` is always this repo. The listener shares TLS, logging, metrics and drain with the main one. `admin_listen` and the reserved `_` paths are not served there.

With aliases for the path formats and listeners for Docker, the name `nexus.corp` can point at KissMirror and no `pip.conf`, `daemon.json` or Dockerfile changes. The client matrix has one Nexus-shaped row per format that exists (§10).

## 5. Configuration

### 5.1 Presets and built-in repos

```yaml
presets:
  docker.io:
    format: oci
    url: https://registry-1.docker.io/
    library_prefix: true
    blob_hosts: [production.cloudflare.docker.com]
  ghcr.io:          { format: oci, url: https://ghcr.io/,            blob_hosts: [pkg-containers.githubusercontent.com] }
  quay.io:          { format: oci, url: https://quay.io/,            blob_hosts: [] }
  gcr.io:           { format: oci, url: https://gcr.io/,             blob_hosts: [storage.googleapis.com] }
  mcr.microsoft.com: { format: oci, url: https://mcr.microsoft.com/, blob_hosts: [] }
  registry.k8s.io:  { format: oci, url: https://registry.k8s.io/,    blob_hosts: [] }
  public.ecr.aws:   { format: oci, url: https://public.ecr.aws/,     blob_hosts: [] }
repos:
  docker:     { format: oci, upstreams: [{ preset: docker.io }] }
  ghcr:       { format: oci, upstreams: [{ preset: ghcr.io }] }
  quay:       { format: oci, upstreams: [{ preset: quay.io }] }
  gcr:        { format: oci, upstreams: [{ preset: gcr.io }] }
  mcr:        { format: oci, upstreams: [{ preset: mcr.microsoft.com }] }
  k8s:        { format: oci, upstreams: [{ preset: registry.k8s.io }] }
  ecr-public: { format: oci, upstreams: [{ preset: public.ecr.aws }] }
oci:
  default_repo: docker
```

All seven are enabled by default (decision of 2026-09-24): a cache fetches only what it is asked for, and the network is trusted. `builtin_repos: false` turns all of them off, as in step 1. `blob_hosts` lists the hosts blob downloads are known to redirect to; it is informational, for the guides' firewall notes, because of §7.2, and the lists above are completed from what the live tier observes when the presets are written.

### 5.2 Format-specific keys

| Key | Where | Meaning |
|---|---|---|
| `format: oci` | repo | this format |
| `listen` | oci repo | its own listener, §4.4; empty: none |
| `aliases` | any repo | path prefixes, §4.4 |
| `library_prefix` | preset or upstream | single-segment names get `library/`, §4.2 |
| `blob_hosts` | preset or upstream | known redirect targets, §7.2 |
| `ttl` | upstream | freshness of **tags**; blobs and manifests by digest are immutable. Default `30s` |
| `not_found_ttl` | upstream | as step 1; applies to manifests and tags. Default `10m` |
| `oci.default_repo` | top level | the repo that owns bare `/v2/<name>`; must be an enabled oci repo |

Validation fails the start on: an alias that breaks a rule of §4.4; a `listen` on a non-oci repo or equal to another listener; a `default_repo` that is not an enabled oci repo; `library_prefix` on a non-oci upstream.

### 5.3 Private registries and pins

A private registry, the company's Nexus Docker repositories included, is an upstream of an oci repo with `names`:

```yaml
repos:
  docker:
    upstreams:
      - name: nexus
        url: https://nexus.corp:8083/
        auth: { username: ci, password_file: /etc/kissmirror/nexus-password }
        names: ["myco/*"]
      - preset: docker.io
```

Step 1's candidate rule applies unchanged: a name matched by an upstream's `names` is asked from that upstream only, even while it is down. Glob matching is on the full `<name>` after `library/` normalisation.

## 6. Store

### 6.1 Blobs: one tree, references per repo and upstream

```
<data>/
├── blobs/sha256/<hex>                                the bytes, once
├── meta/<repo>/<upstream>/blobs/sha256/<hex>.json    one reference sidecar per (repo, upstream)
```

A blob is committed by the step-1 protocol with one difference at the commit point: the temporary file is renamed to `blobs/sha256/<hex>` if that path does not exist, and discarded if it does (the bytes are the same, by digest). The reference sidecar is then written under `meta/`. Order: blob first, reference second. A reference without a blob is not cached (the request fills again); a blob without a reference is an orphan (§6.4).

The sidecar is the step-1 sidecar with `kind: blob`, `key: blobs/sha256/<hex>`, `sha256` equal to the digest, `name` the image name the blob was first fetched for (informational), `content_type` the upstream's. The index row is the reference: `(repo, upstream, key)`, so listing, search, per-repo figures and cleanup rules work per repo as they do now. **Store figures count a blob's bytes once** in the store total and once per reference in each repo's figure; the dashboard says so beside the dedup figure (§9).

Blobs are immutable and verified by digest while streaming (a mismatch fails the fill and nothing is served). The **stamp check** of step 1 (§4.5 there) does not apply to `blobs/`: a blob has one set of bytes and many references, each with its own `fetched_at`. The size check does apply.

sha512 digests are accepted from clients and upstreams and stored under `blobs/sha512/<hex>`; nothing dedups across algorithms.

### 6.2 Manifests by digest

`objects/<repo>/<upstream>/manifests/<name>/sha256/<hex>`, kind `manifest`, immutable, stored as received with the upstream's `Content-Type` (the media type is part of what a client needs back). Verified by digest. Served with `Docker-Content-Digest`, `Content-Type` and `Cache-Control: public, max-age=31536000, immutable`. Manifests are small; they are ordinary objects because a manifest's bytes are one image's, not shared like a layer, and because natural paths keep `admin ls docker` readable.

### 6.3 Tags

`objects/<repo>/<upstream>/tags/<name>/<tag>`, kind `tag`, a small JSON body:

```json
{"digest": "sha256:…", "media_type": "application/vnd.oci.image.index.v1+json", "size": 1234}
```

A tag request is resolved in two steps: the tag object gives the digest (fresh, else revalidated, else stale, by step 1's lookup algorithm), then the manifest by digest is served from the store or filled. Revalidation is a `HEAD` on the upstream's `manifests/<tag>` comparing `Docker-Content-Digest`: when it is unchanged, only `checked_at` is bumped, no manifest is downloaded, and Docker Hub does not count a HEAD as a pull. A tag whose digest changed is rewritten and the new manifest filled.

**Accept.** A tag is resolved with a fixed, complete Accept list (OCI index, OCI manifest, Docker manifest list, Docker manifest v2), so that the stored answer is the richest one the upstream has, an index when one exists, and every client gets the same digest for the same tag. A manifest by digest forwards the client's Accept, because the bytes are fixed by the digest and only the upstream's negotiation could fail. This is the one exception to "forward negotiation" and it is what makes a tag one object.

### 6.4 Cleanup and reconcile

Cleanup rules 1 to 3 of step 1 run on references, manifests and tags like on any object. Deleting a reference deletes the blob **when it was the last reference**: the store's `Delete` for a blob reference removes the sidecar, then removes `blobs/sha256/<hex>` if no other `meta/*/*/blobs/sha256/<hex>.json` exists. The index answers that question in one query (`SELECT COUNT(*) WHERE key = ?`); when the index is not ready, the store walks `meta/*/*/blobs/sha256/<hex>.json` for that one digest (a bounded glob, not a full walk).

Reconcile adds two rules: a blob with no reference sidecar and older than one hour is removed (the one-hour grace of step 1, for a commit in progress on a shared store); a reference whose blob is gone is removed with its row. Rebuild counts references from sidecars, so the disposable index stays disposable.

A cached manifest whose layers were evicted is not an error: the next pull refetches the missing layers. KissMirror is a cache, not an image archive, and the dashboard's dedup figure is not an integrity figure.

## 7. Upstream client

### 7.1 Bearer tokens

A registry answers 401 with `WWW-Authenticate: Bearer realm="…",service="…",scope="…"`. The client fetches a token from the realm (basic credentials from `auth` when set, anonymous otherwise), caches it per (upstream, scope) until its `expires_in` minus 30 seconds, and retries the request once. A second 401 with the token is an upstream error under step 1's rules. Basic auth registries (`auth` set, no Bearer challenge) work as in step 1. Tokens never appear in logs or events.

### 7.2 Blob redirects

Registries answer a blob GET with a 307 to a CDN, signed, on a host that changes without notice. So for blobs, redirects are followed to **any HTTPS host**, with the `Authorization` header dropped; `blob_hosts` is informational. This is the one place where step 1's "only the upstream's own host or its `file_hosts`" is widened, and only for `blobs/`: manifests and tokens follow step 1's rule. A redirect to plain HTTP is refused.

### 7.3 Rate limits

Docker Hub sends `ratelimit-limit` and `ratelimit-remaining` on manifest requests. They are exposed as `kissmirror_upstream_ratelimit_limit` and `_remaining` gauges per upstream, shown on the dashboard, and an event fires once per hour while the remaining budget is under 10 % of the limit. Today's limits (verified 2026-09-24): 100 pulls per 6 hours per address anonymously, 200 with a free account, unlimited on paid plans. The guides recommend an account on the `docker.io` upstream.

## 8. Platforms

An image index lists one manifest per platform. The mirror stores the index as the tag's manifest and each platform manifest as the client asks for it by digest. Consequences, all tested:

- `docker pull nginx` on amd64 and on arm64 through the mirror: one index, two platform manifests, two sets of layers, the layers that are identical (there are usually none between architectures, but always some between images of one architecture) stored once.
- `docker pull --platform linux/arm64` on an amd64 runner works, and caches the arm64 manifest and layers.
- `docker buildx build --platform linux/amd64,linux/arm64` pulls both platforms of every base image through the mirror.
- `skopeo copy --all` copies the whole index through the mirror.
- A client that does not accept indexes gets the index anyway and fails as it would against the registry; the guides name the minimum client versions.

The dashboard's per-repo figures gain a `platforms` line: the platform strings seen in cached manifests, with their counts, so that an operator sees that arm64 runners exist.

## 9. Dashboard, `/_status`, metrics, admin

- `/_status` stays `v: 1` (fields added, none renamed, per Plan D's rule): `store.blobs`, `store.blob_bytes`, `store.blob_references`, and per repo `platforms`. The dashboard shows "N blobs, X GiB, referenced M times" and the platform line.
- Metrics: the rate-limit gauges of §7.3; `kissmirror_blob_dedup_saved_bytes` (the sum over blobs of `(references - 1) * size`).
- Admin: `ls`, `search`, `purge` and `invalidate` work on references, manifests and tags by key; `purge` of the last reference removes the blob (§6.4). One new command, `admin blobs`, lists blobs with their reference counts, for the operator who asks what dedup bought.
- Request log: the format field says `oci`; the name field is `<name>`; blobs are logged with the digest, not the image.

## 10. Guides and client matrix

Guides, one per environment, every snippet executed by the matrix:

| Environment | Snippets |
|---|---|
| dockerd | `daemon.json` with `registry-mirrors` for Docker Hub; rewritten references for the other repos with `insecure-registries` when the listener is plain HTTP; the Nexus-port form |
| containerd, Kubernetes nodes | `hosts.toml` per registry with `override_path`, `skip_verify` for plain HTTP; a note on which config directory each Kubernetes distribution reads |
| podman, buildah, skopeo | `registries.conf` with `[[registry.mirror]]` per registry and `insecure = true` for plain HTTP |
| BuildKit, buildx | `buildkitd.toml` with `mirrors` per registry, `http = true` for plain HTTP; the buildx `--config` line |
| kaniko | `--registry-map` per registry, `--insecure-pull` for plain HTTP; the guide names `osscontainertools/kaniko`, since Google archived kaniko in June 2025 |
| Dockerfile | `FROM` with a rewritten reference, and why `ARG` beats hard-coding |

Pitfalls the guides cover: `registry-mirrors` is Docker Hub only; a plain-HTTP mirror needs each client's insecure flag, and HTTPS with the organisation's CA is the recommended production setting; Docker Hub official images are `library/…` and the mirror adds it; a multi-platform build pulls every platform; the mirror never has an image "complete", only what was pulled; the Nexus drop-in needs the DNS switch and nothing else.

Matrix rows (offline, against the fixture registries): dockerd (Docker-in-Docker with the mirror as `registry-mirrors`, then a rewritten reference), containerd (`nerdctl` in a container with a `hosts.toml`), podman, skopeo (`copy --all` and `inspect`), BuildKit (`buildkitd` plus `buildctl build` with a `FROM` through the mirror), kaniko (a build whose `FROM` comes through `--registry-map`), the multi-platform rows of §8, the dedup row (the same image through two repos backed by the two fixtures, then `admin blobs` shows one blob per layer), and the Nexus-shaped row for oci (the connector-port listener) and for pypi (the alias).

The fixture is a Go registry serving a generated multi-platform image (an index, two platform manifests, layers of which some are shared between two images, a config blob), with modes: anonymous, Bearer with a token endpoint, Basic, blob redirects to a second host, rate-limit headers, and slow or cut bodies for the crash suite. Digests of real images in the matrix are pinned as in step 1.

## 11. Testing and acceptance

Tests follow step 1's tiers. New unit and engine suites: name grammar (fuzz), routing (rule 1 versus rule 2, aliases, listeners), the tag lookup and HEAD revalidation, the blob commit under concurrency (fifty concurrent fills of one digest through two repos produce one file and two references), the reference-count delete, reconcile's two rules, the token cache, redirect policy, Accept handling. The crash suite gains "kill -9 during a layer download" and "kill -9 between blob commit and reference write" (the blob becomes an orphan and reconcile removes it after an hour; a request meanwhile refills the reference without downloading, because the blob exists).

Acceptance criteria:

1. With no configuration file, `docker pull`, `nerdctl pull`, `podman pull` and `skopeo copy` of `nginx`, `ghcr.io/…` and `quay.io/…` images succeed through the mirror; the second pull of each downloads nothing from upstream.
2. Every matrix row passes with the guide snippets exactly as published.
3. Fifty concurrent pulls of one uncached image cause exactly one upstream download per blob and per manifest.
4. The same image pulled through two repos backed by two registries is stored once per layer; `admin blobs` shows two references per blob.
5. An amd64 pull and an arm64 pull of one tag give each client its manifest; the index was downloaded once.
6. A tag moved on the upstream is served from its new digest within `ttl`, at the cost of one HEAD.
7. A pinned name never reaches another registry, including while its registry is down.
8. After `kill -9` during a layer download, no partial blob is ever served; after a kill between commit and reference, the blob is reused or removed, never duplicated.
9. Cleanup keeps a blob while any reference is under its rules, and removes it with the last one; `max_size` holds with blobs counted once.
10. With Nexus-shaped URLs (`/repository/<name>/simple/` for pypi, the connector port for Docker) the existing client configurations work unchanged.
11. Docker Hub's rate-limit gauges and event appear on the dashboard during a run against the real registry (`e2e-live`).
12. The company CI's Docker traffic runs through the internal instance for the same two-week window as PyPI's, with no build failure caused by KissMirror.

## 12. Internal components (additions)

| Package | Job | Depends on |
|---|---|---|
| `store` | the `blobs/` tree: content-addressed commit, reference sidecars, last-reference delete, the two reconcile rules; `Kind` gains `blob`, `manifest`, `tag` | — |
| `index` | reference counting by key; `Blobs` query for `/_status` and `admin blobs`; the added status fields | `store` |
| `upstream` | Bearer challenge and token cache; the blob redirect policy; rate-limit headers | `config`, `metrics` |
| `cache` | `ServeBlob` (a `FileRequest` whose `Resolve` returns the digest as the hash, committed content-addressed) and `ServeManifest`; tag lookup with HEAD revalidation | `store`, `index`, `upstream` |
| `format/oci` | routing of §4, names, endpoints, the fixed Accept list, guides | `cache` |
| `server` | aliases; per-repo listeners; `oci.default_repo` | everything |
| `admin` | `blobs` | `index`, `store` |

The `Store` interface gains nothing a second backend cannot do: on S3, `blobs/sha256/<hex>` is a key like any other and the "exists already" check is a HEAD before the PUT (HA design §5.3).

## 13. Departures from earlier documents

| Earlier | Now | Why |
|---|---|---|
| Step 1 §2: natural paths, no content addressing | `blobs/` is content-addressed; everything else stays natural | the protocol names layers by digest, and the user asked for dedup across repos and registries |
| Step 1 §7.1: redirects only to the upstream's host or `file_hosts` | blob redirects to any HTTPS host, credentials dropped | registries move CDNs without notice; a moved CDN must never force an upgrade |
| Step 1 §2: forward `Accept` | tags are resolved with a fixed complete Accept list | one tag must be one object; a manifest by digest still forwards |
| Step 1 §11.1: one listener plus the admin socket | an optional listener per oci repo | Docker clients need `/v2/` at a host's root; Nexus's connector ports are what existing clients have |
| Step 1 §14: HA proxy before Docker | Docker first | the user's priority of 2026-09-24: formats and the admin UI validate the project |

## 14. Assumptions

- Clients on the network are trusted readers; a private registry's images become readable by anyone who can reach the mirror (step 1's assumption, restated because it matters more for images).
- The public registries listed keep answering the distribution API as they do on 2026-09-24; the matrix's live tier is what notices a change.
- Docker Hub's rate-limit headers keep their names; when they go, the gauges read zero and nothing else breaks.
- The company's Nexus Docker repositories are served on connector ports with Basic authentication, which §5.3 covers; checked during roll-out.
