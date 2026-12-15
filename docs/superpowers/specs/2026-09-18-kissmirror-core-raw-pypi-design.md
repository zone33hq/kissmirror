# KissMirror — Step 1 Design: Core, Raw and PyPI Proxy Cache

Date: 2026-09-18
Status: approved in design review, awaiting written-spec review
Scope: step 1 of the project (the shared core, the raw format and the PyPI format, proxy cache only). Later steps are listed in §14 and are out of scope here, but every decision in this document is made so that they slot in without changing the on-disk format or the cache engine.
Source: `VISION.md`. §15 lists where this design departs from it.

---

## 1. Positioning

KissMirror is a **pull-through cache for package repositories**, shipped as a single Go binary with no external services. Step 1 serves PyPI and raw files. Docker/OCI, npm, apt and Maven follow, one step each.

The promise is **KISS that just works**: start the binary with no configuration and get a working, tested PyPI mirror; builds keep passing when the upstream is down; fifty CI jobs asking for the same uncached file cost one upstream download; a full disk slows builds down but never breaks them; and the cache can be inspected with `ls`.

The first user is an on-prem CI that must stop depending on a Nexus Community Edition instance for proxying. Nexus keeps the company's hosted packages during the transition, and KissMirror fronts it as one upstream among others.

**Out of scope for step 1**: hosted repositories and uploads, any authentication of readers, the S3 storage backend, other formats, multi-node operation, air-gap bundles, a browse and search UI, configuration reload without restart.

---

## 2. Decisions that bind every step

- **Proxy first.** A proxy is a cache: lose it and it refills. Hosted repositories are a system of record and come later, format by format.
- **The store is the truth, the index is disposable.** SQLite is a cache of what is in the store. It can be deleted at any time and is rebuilt from the sidecars. **Serving a page or a file never uses the index**; only listing, search, statistics and cleanup do. A schema change means drop and rebuild, never a migration.
- **The path is a hint, the JSON is the truth.** Every cached object has a JSON sidecar that names its repo, upstream and key. Rebuild tooling reads the sidecar, never the directory name.
- **Natural paths, no content addressing.** Objects are stored under readable paths. Deleting is a delete; there is no blob garbage collector. (OCI blobs, which are content-addressed by protocol, will be the one exception.)
- **What is tested is what ships.** Upstream definitions for public repositories are embedded in the binary as presets and built-in repos. Users enable, disable and override; they never retype a URL the project already tested. The same applies to client settings, which KissMirror generates.
- **One download, many readers.** A missing file is downloaded once, independently of any client, and every requester reads from the growing temporary file.
- **An outage never changes which upstream answers.** Only a clean 404 lets a lookup move to the next upstream.
- **An upstream 404 is an answer, not an outage.** What the upstream removed disappears from the mirror's indexes.
- **Downloads in progress always live on local disk** (`tmp/`), whatever the storage backend. This keeps the engine unchanged when the S3 backend arrives.
- **No second service.** One static binary, `CGO_ENABLED=0`, no external database, cache or queue.
- **The dashboard is read-only.** Every action that changes state goes through the CLI and the loopback admin listener.
- **Every format ships with a real-client test matrix**: an offline suite against local fixtures, and a live suite against each public preset.

---

## 3. Conventions

- Module `github.com/jonhicks/kissmirror`, Go 1.26, `CGO_ENABLED=0`.
- Dependencies: `modernc.org/sqlite`, `gopkg.in/yaml.v3`, the standard library otherwise. Logging with `log/slog`. Prometheus text format written by hand in `internal/metrics`.
- Layout: `cmd/kissmirror`, `internal/…`, `contrib/`, `test/e2e/`, `testdata/`, `docs/`.
- Makefile targets: `build`, `test` (`-race -count=1`), `vet` (with `gofmt -l`), `fuzz`, `tidy`, `e2e`, `e2e-live`.

---

## 4. On-disk format

### 4.1 Layout

```
<data>/
├── kissmirror.json                     {"format": 1}
├── .lock                               flock held by the running process
├── objects/<repo>/<upstream>/<key>     the cached bytes
├── meta/<repo>/<upstream>/<key>.json   one sidecar per object
├── tmp/                                downloads in progress, emptied at start
└── index.sqlite                        disposable (plus -wal, -shm)
```

Example: `objects/pypi/pypi.org/files/requests/requests-2.32.3-py3-none-any.whl`.

The upstream name is part of the path, so the origin of a file is never ambiguous and everything that came from one upstream sits in one directory. Sidecars live in a separate tree so that they can never collide with a real file name.

A second process pointed at the same `<data>` refuses to start because it cannot take `.lock`.

### 4.2 Keys

| Format | Object | Key |
|---|---|---|
| pypi | project page, body as received from the upstream | `simple/<project>/page` |
| pypi | distribution file | `files/<project>/<filename>` |
| pypi | PEP 658 metadata | `files/<project>/<filename>.metadata` |
| raw | file | the request path, unchanged |

`<project>` is always the PEP 503 normalised name.

### 4.3 Key validation

A key is a `/`-separated list of segments. Every segment must be non-empty, at most 255 bytes, not `.` or `..`, and free of NUL, control characters and backslashes. Repo names match `[a-z0-9][a-z0-9-]*`; upstream names match `[a-z0-9][a-z0-9.-]*`. An invalid key is answered with 400 and never touches the filesystem. The validator has a fuzz target.

At start, KissMirror probes `<data>` and refuses a case-insensitive filesystem unless `--allow-case-insensitive-fs` is given (development on macOS).

Known limit: a raw path that is both a file and a directory upstream (`/a` and `/a/b`) cannot be stored on a filesystem. The second one is served without caching, with a warning event.

### 4.4 The JSON sidecar

```json
{
  "v": 1,
  "repo": "pypi",
  "upstream": "pypi.org",
  "key": "files/requests/requests-2.32.3-py3-none-any.whl",
  "kind": "file",
  "name": "requests",
  "url": "https://files.pythonhosted.org/packages/…/requests-2.32.3-py3-none-any.whl",
  "size": 64928,
  "sha256": "…",
  "content_type": "application/octet-stream",
  "etag": "\"…\"",
  "last_modified": "Wed, 29 May 2024 15:37:47 GMT",
  "fetched_at": "2026-09-18T14:02:11Z",
  "checked_at": "2026-09-18T14:02:11Z"
}
```

`kind` is one of `page`, `file`, `metadata`, `raw`. `name` is the package name, empty for raw. `etag` and `last_modified` are the upstream's validators. `checked_at` is the last time the upstream confirmed the object (200 or 304).

### 4.5 Commit protocol

1. Bytes are written to a file in `tmp/` and fsynced.
2. The sidecar is written to `tmp/`, fsynced and renamed into `meta/`.
3. The data file is renamed into `objects/`. **This rename is the commit point.**
4. The index row is upserted.

Consequences: an object that exists is complete and described. An object without a sidecar, or whose size differs from its sidecar, is treated as not cached and is fetched again. A sidecar without an object is ignored and removed by the reconcile worker. Directory fsync is skipped: losing a rename in a power cut only costs a refetch.

Bumping `checked_at` after a 304 rewrites the sidecar alone (temp file, rename).

---

## 5. Configuration

### 5.1 Built-in defaults

The binary embeds `defaults.yaml`. It defines **upstream presets** and **built-in repos**. In step 1:

```yaml
presets:
  pypi.org:
    format: pypi
    url: https://pypi.org/simple/
    file_hosts: [files.pythonhosted.org]
    ttl: 10m
repos:
  pypi:
    format: pypi
    upstreams:
      - preset: pypi.org
```

Later steps add presets (`docker.io`, `ghcr.io`, `registry.npmjs.org`, `archive.ubuntu.com`, `security.ubuntu.com`, `ports.ubuntu.com`, `deb.debian.org`, …) and built-in repos (`docker`, `npm`, `ubuntu`, `debian`, …) through the same file. A preset carries the URL and everything learned in testing. There is no built-in raw repo, because raw has no universal public upstream; presets for common download sites can be added later.

Rules:

- Built-in repos are enabled by default. `kissmirror serve --data <dir>` with no configuration file is a working PyPI mirror.
- `builtin_repos: false` starts from nothing, so that an upgrade which adds a built-in repo never opens a new path to the internet on its own.
- Built-in repo names and preset names are frozen once released, because they appear in client URLs and user files.
- Users cannot define presets in step 1.

### 5.2 Merge

The user file is merged over the embedded defaults: maps merge key by key, scalars replace, **lists replace whole**. A repo whose name matches a built-in repo overrides it; `enabled: false` turns it off. A repo with a new name must state `format` and `upstreams`.

An upstream entry is either `preset: <name>` plus optional overrides, or a full definition with `name` and `url`. A preset entry takes the preset's name unless `name` is given.

The upstream list is restated in full on purpose: upstream order is a security decision and must be visible in the user's file.

After the merge the result is decoded strictly: an unknown key is an error.

### 5.3 Schema and defaults

```yaml
listen: ":8080"
admin_listen: "127.0.0.1:8081"
data: /var/lib/kissmirror        # or --data; required one way or the other
tls: { cert: "", key: "" }       # both set: HTTPS on `listen`; both empty: HTTP
dashboard: true
builtin_repos: true
log: { level: info, format: json }     # format: json | text
egress:
  proxy: ""                      # empty: HTTPS_PROXY / HTTP_PROXY / NO_PROXY from the environment
  no_proxy: []
  ca_file: ""                    # PEM bundle added to the system roots
cleanup:
  max_size: 0                    # 0: no cap. Sizes accept KiB, MiB, GiB, TiB
  unused_days: 0                 # 0: off
  min_free: 5%                   # percentage of the filesystem, or a size
  at: "03:00"                    # nightly run, local time
repos:
  <name>:
    format: pypi | raw
    enabled: true
    deny: []                     # globs, see §6.5
    upstreams:
      - preset: <preset>         # or name + url
        name: <name>
        url: <url>
        auth:                    # optional; exactly one of the two forms
          username: ci
          password_env: NEXUS_PASSWORD     # or password_file
          # token_env: X                   # or token_file → Authorization: Bearer
        names: []                # globs; pins, see §6.1
        ttl: 30s                 # freshness of pages (pypi) or files (raw); raw also accepts "forever"
        not_found_ttl: 10m
        file_hosts: []           # pypi only; extra hosts that file URLs may point to
        max_downloads: 32        # concurrent downloads from this upstream
```

Defaults for `ttl` when neither the entry nor a preset sets it: 30 seconds for pypi (so that a CI job can install what the previous job published to an internal upstream), 24 hours for raw.

For a pypi upstream, `url` is the root of the simple index, exactly what one would give pip as `--index-url`. For a raw upstream, `url` is the prefix that request paths are appended to.

A glob is a literal string in which `*` matches any run of characters, `/` included. For pypi, globs are matched against normalised project names.

The company file that motivated the project is the whole of this:

```yaml
data: /srv/kissmirror
cleanup: { max_size: 500GiB, unused_days: 90 }
repos:
  pypi:
    upstreams:
      - name: internal
        url: https://nexus.corp/repository/pypi-hosted/simple/
        auth: { username: ci, password_env: NEXUS_PASSWORD }
        names: ["acme-*", "corp-utils"]
      - preset: pypi.org
```

### 5.4 Validation and lifecycle

Validation fails the start (and `config check`) on: unknown keys, bad repo or upstream names, duplicate upstream names in a repo, a repo without upstreams, an unknown preset, a preset whose format differs from the repo's, an `auth` that names an unset environment variable or an unreadable file, only one of `tls.cert` and `tls.key`, an unparsable size, duration or time.

Secrets are read once at start and are never logged or shown by `config show`.

Configuration changes need a restart. Start-up is immediate, and only the in-memory state (§6.4) is lost. A repo that disappears from the configuration keeps its data on disk, unserved; a warning event is raised at start and `kissmirror admin purge` removes it.

---

## 6. The cache engine

### 6.1 Which upstream answers

For a lookup of package name or raw path `N` in a repo:

1. If `N` matches the repo's `deny` list, the answer is 403.
2. **Candidates.** If at least one upstream pins `N` through `names`, the candidates are those upstreams, in configuration order. Otherwise the candidates are the upstreams that have no `names`, in order. An upstream with `names` is therefore never asked for anything else, and a pinned name can never reach another upstream.
3. Candidates are tried in order. **Only a clean 404 or 410 moves to the next candidate.** An error or a timeout never does (§6.3).
4. If no candidate answers, the client receives 404.

### 6.2 Freshness

| Rule | Applies to | Behaviour |
|---|---|---|
| Immutable | pypi files and metadata | Fetched once, never rechecked. Leaves the cache only through cleanup or purge. |
| Revalidate | pypi pages, raw files | Fresh for `ttl` after `checked_at`. Then a conditional request with the stored validators. 304 bumps `checked_at`; 200 replaces the object. `ttl: forever` never rechecks. |

### 6.3 Lookup algorithm (revalidate rule)

For each candidate upstream, in order:

1. A cached object that is fresh is served. Result `hit`.
2. A fresh negative entry (§6.4) moves to the next candidate.
3. An open breaker (§7.2) counts as an upstream error: go to step 5.
4. The upstream is asked, conditionally if an object is held.
   - 200: the object is stored and served. Result `miss`.
   - 304: `checked_at` is bumped and the object is served. Result `hit`.
   - 404 or 410: any held object is deleted, a negative entry is recorded, and the lookup moves to the next candidate.
   - Anything else, or a transport error: step 5.
5. **Upstream error: the last known answer wins.** A held object is served, result `stale`. Otherwise, if a negative entry exists for this upstream and name, even an expired one, the last known answer is "not found" and the lookup moves on. Otherwise the lookup stops with 502, result `error`.

Known limit: negative entries live in memory. After a restart during an outage of the first upstream, a configuration that relies on fall-through without pins answers 502 for names never seen since the restart. Pinning internal names avoids this, and is the documented recommendation.

### 6.4 Negative cache

In memory, per process: an LRU of 100 000 entries keyed by repo, upstream and name or key. An entry records when the upstream last answered 404. It is *fresh* for `not_found_ttl`; after that it is kept for §6.3 step 5 until the LRU evicts it.

### 6.5 Deny list

`deny` globs block a repo's content outright. For pypi a glob is tested against the normalised project name and against file names: a matching project answers 403, and matching files are removed from rendered pages and answer 403. For raw a glob is tested against the path. Denied objects already in the cache stay until purged; they are just no longer served.

### 6.6 Downloads: one download, many readers

Files (pypi files and metadata, raw files) are fetched by a **fill**:

- Fills are keyed by repo, upstream and key. A request for a key with a fill in progress joins it (counted as coalesced).
- A fill has its own context, detached from every client. It requests the upstream with `Accept-Encoding: identity`, writes to a file in `tmp/`, and publishes its progress. A client that disconnects never aborts a fill.
- Every requester, the first included, is a **reader**: it opens the temporary file itself, streams what has been written, and waits for more. Nobody waits for the download to finish before receiving bytes. The response carries the upstream's `Content-Length` when known, so that clients detect truncation.
- On success the fill verifies the hash when one is expected (§8.4), always computes sha256, and commits (§4.5). Readers finish reading from their open file descriptor.
- On failure (transport error, no bytes for 60 seconds, hash mismatch, shutdown) the temporary file is discarded and readers close their connections. Clients retry; a fill is not retried internally.
- At most `max_downloads` fills run per upstream; further fills wait.
- For raw files the conditional request of §6.3 is made inside the fill, so that concurrent requests for a stale file cause one upstream request. A 304 ends the fill without a download and its readers are served from the store.
- A **Range request for an object that is not cached** is passed to the upstream unchanged and is not cached. Result `passthrough`. Range requests on cached objects are served locally.
- `HEAD` for an object that is not cached is passed to the upstream and does not start a fill.

Pages are small and must be parsed before they are served. They are fetched whole into memory (limit 64 MiB), with requests for the same page coalesced, and then committed.

### 6.7 Serving cached objects

A hit opens the object and its sidecar and serves with `http.ServeContent`: Range support, `ETag` set to the sha256, conditional requests honoured. Immutable objects carry `Cache-Control: public, max-age=31536000, immutable`. Raw objects carry the upstream's `Last-Modified` and no `Cache-Control`. Every response carries `X-KissMirror-Cache: hit | miss | stale | passthrough` for debugging.

Each served object records an access stamp (§9.2). Only `GET` and `HEAD` are accepted; anything else is 405.

### 6.8 Client request results

Every client request ends with exactly one result, used by logs, metrics and the dashboard:

| Result | Meaning |
|---|---|
| `hit` | Served from the store, including after a 304 |
| `miss` | Downloaded from an upstream and served |
| `stale` | The upstream failed and a held copy was served |
| `notfound` | 404 |
| `passthrough` | Proxied without caching (Range on a miss, HEAD on a miss, low disk, uncacheable path) |
| `denied` | 403 from the deny list or the pin check |
| `error` | 5xx |

Hit ratio is `hit / (hit + miss)`. *Saved* is the number of bytes served from the store.

---

## 7. Upstream client

### 7.1 HTTP

One `http.Client` per upstream.

- Proxy from `egress.proxy` and `egress.no_proxy`, else from the environment. `egress.ca_file` is added to the system roots.
- Timeouts: connect 10 s, TLS handshake 10 s, response headers 30 s, body idle 60 s. No overall limit on a body.
- A pooled HTTP/2 connection that has received nothing for 5 s is sent a PING; if no answer comes within 15 s it is closed and the requests waiting on it fail. A dead connection, one whose route disappeared with no FIN or RST, is therefore found within 20 s instead of costing the 30 s header timeout on every attempt. A slow upstream still answers PINGs, so the timeouts above still decide about it; 15 s (Go's own default) leaves room for a PING's answer queued behind a large body on a slow link, where a shorter wait would close a healthy connection and fail every download on it. After a transport error the upstream's idle connections are closed, so that the next request dials again instead of waiting on another dead connection. Known limits: HTTP/1.1 has no ping, so a request on a dead pooled HTTP/1.1 connection waits the header timeout, once; a partition that drops packets silently makes new dials wait the connect timeout until the breaker opens. *(Amended 2026-09-25 after the demo's first live run, where a cut network held a page's stale answer for 91 s.)*
- Page requests are retried twice on transport errors and on 502, 503 and 504, after 200 ms and 1 s. Fills are not retried.
- `User-Agent: kissmirror/<version>`.
- Basic or bearer credentials from `auth`. Up to 10 redirects are followed; Go drops the `Authorization` header when a redirect changes host, so credentials do not leak to storage back ends.
- A host the configuration does not name (the upstream's host, its `file_hosts` and `token_realms`, the proxy) is refused a loopback, unspecified or link-local address, checked on the address the connection goes to. A redirect from an upstream therefore cannot reach the admin API on loopback or a cloud metadata service; private ranges stay allowed, for mirrors inside a network. An upstream configured on `localhost` or a loopback address keeps its local redirects. *(Amended 2026-12-14 before the public release.)*
- Pages are requested with transparent gzip. Fills use `Accept-Encoding: identity`, so sizes and hashes describe the stored bytes.

### 7.2 Circuit breaker

Per upstream. Five consecutive failures (transport error, timeout, 5xx) open the breaker for 30 seconds. While it is open, lookups go straight to §6.3 step 5 without touching the network. After 30 seconds one probe request is let through: success closes the breaker, failure reopens it. Every change raises an event.

---

## 8. Formats

### 8.1 Routing

`/<repo>/…` is handled by the repo's format. Paths that begin with `_` are reserved: `/_health`, `/_metrics`, `/_status`. `/` is the dashboard. `/robots.txt` answers `Disallow: /` to everyone, without credentials: a mirror holds nothing a search index wants (repo names have no `.`, so it collides with nothing). Repo names cannot begin with `_`, so nothing collides. An unknown or disabled repo answers 404.

A format implements: the HTTP handler for its repos, the package name of a key (for the index), and the client settings shown on the dashboard.

### 8.2 PyPI endpoints

Clients use `index-url = http(s)://<host>/<repo>/simple/`.

| Endpoint | Behaviour |
|---|---|
| `GET /<repo>/simple/` | The projects present in the cache, from the index (a listing; it can be incomplete while the index rebuilds). JSON or HTML. The upstream's own list is never fetched: it is very large and no installer needs it. |
| `GET /<repo>/simple/<project>/` | The project page. A name that is not normalised, or a missing trailing slash, gets a 301 to the canonical URL. |
| `GET /<repo>/files/<upstream>/<project>/<filename>` | A distribution file. |
| `GET /<repo>/files/<upstream>/<project>/<filename>.metadata` | PEP 658 metadata. |

Name normalisation is PEP 503: lower case, runs of `-`, `_` and `.` become `-`.

### 8.3 PyPI project pages

**Upstream side.** The upstream is asked with `Accept: application/vnd.pypi.simple.v1+json, application/vnd.pypi.simple.v1+html;q=0.2, text/html;q=0.1`. The response's content type decides the parser. The body is cached exactly as received, under the revalidate rule with the upstream's `ttl`.

**Model.** A page is parsed into a list of files: filename, URL (resolved to absolute against the page URL), hashes, `requires-python`, yanked flag and reason, core-metadata (boolean or hashes; the `core-metadata`, `dist-info-metadata`, `data-core-metadata` and `data-dist-info-metadata` spellings are all read), size, upload time, GPG signature flag. For a JSON upstream the original document is kept, so that **unknown fields pass through untouched and only `url` is rewritten**; future PEPs keep working without a release.

**Filtering.** A file is dropped from the rendered page when its URL host is neither the upstream's own host nor one of its `file_hosts` (one event per upstream and host), when its name is not a valid key segment, or when it matches `deny`. This also guarantees that KissMirror only ever fetches URLs listed by a configured upstream on an allowed host: it cannot be used as an open proxy.

**Client side.** Content negotiation follows PEP 691, with q-values: `application/vnd.pypi.simple.v1+json`, `application/vnd.pypi.simple.v1+html`, `text/html`. `*/*` or no `Accept` gives HTML. Nothing acceptable gives 406. Responses carry `Vary: Accept`, an `ETag` derived from the rendered body, and `Cache-Control: max-age=<upstream ttl, capped at 600>`.

- Links are **relative**: `../../files/<upstream>/<project>/<filename>#sha256=<hex>`. There is no base URL setting, and the page works behind any reverse proxy. sha256 is preferred for the fragment, else the first hash offered.
- HTML output carries `data-requires-python`, `data-yanked`, and both `data-core-metadata` and `data-dist-info-metadata`.
- JSON output from a JSON upstream keeps the upstream's `meta`, `versions`, sizes and upload times (PEP 700, which uv uses for `--exclude-newer`), minus the PEP 708 `tracks` and `alternate-locations` keys. JSON output from an HTML upstream declares `api-version` 1.0, because sizes and versions are not known.
- PEP 740 provenance links are passed through and keep pointing at the upstream. Documented limit.
- Core metadata is advertised only when the upstream advertises it.

Rendered pages are kept in an in-memory LRU (256 entries) keyed by repo, upstream, project, output format and `fetched_at`, which changes only when the upstream body does.

### 8.4 PyPI files

1. The upstream named in the URL must exist in the repo and must be a candidate for the project under §6.1; otherwise 403. A hand-made URL therefore cannot pull a pinned name from the wrong upstream. The deny list is applied.
2. If the object is in the store, it is served. No page is read and the index is not touched.
3. Otherwise the project page of that one upstream is obtained with the per-upstream steps of §6.3 (fresh copy, else revalidation, else the stale copy), and the filename is looked up in it. If it is absent and the page was not fetched during this request, the page is revalidated once. Still absent: 404.
4. A fill starts or is joined (§6.6) with the file's URL and its sha256 when the page gives one. A mismatch discards the download, raises an event and increments a counter; the file never enters the cache. Clients that were already streaming are protected by their own hash check, which pip, uv and poetry all perform.
5. For `.metadata` the URL is the file's URL plus `.metadata`, and the expected hash comes from the core-metadata attribute when it carries one.

### 8.5 Raw

- `GET` and `HEAD /<repo>/<path>` map to `<upstream url>/<path>`. §6.1 and §6.3 apply, with `names` and `deny` matched against the path. Bodies are fetched by fills.
- Revalidate rule, `ttl` 24 hours by default; `ttl: forever` suits immutable release archives.
- The cached `content_type` is served back.
- Documented limits: a path that ends in `/` is passed through without caching; the query string is not part of the key and is not forwarded; the file-and-directory conflict of §4.3.

### 8.6 Not supported in step 1

The legacy PyPI JSON API (`/pypi/<project>/json`), XML-RPC search, and uploads. pip, uv and poetry do not need them to install from a custom index.

---

## 9. The index

### 9.1 Schema

`index.sqlite`, WAL mode, `synchronous=NORMAL`, one writer goroutine.

```sql
CREATE TABLE schema (name TEXT PRIMARY KEY, version INTEGER NOT NULL);

CREATE TABLE objects (
  repo TEXT NOT NULL, upstream TEXT NOT NULL, key TEXT NOT NULL,
  kind TEXT NOT NULL, name TEXT NOT NULL DEFAULT '',
  size INTEGER NOT NULL, sha256 TEXT NOT NULL,
  fetched_at INTEGER NOT NULL, last_access INTEGER NOT NULL,
  hits INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, upstream, key)
) WITHOUT ROWID;
CREATE INDEX objects_lru  ON objects (last_access);
CREATE INDEX objects_name ON objects (repo, name);

CREATE TABLE stats (
  repo TEXT NOT NULL, hour INTEGER NOT NULL,        -- unix hour; 0 is the all-time row
  client_requests INTEGER NOT NULL DEFAULT 0,
  hits INTEGER NOT NULL DEFAULT 0,  misses INTEGER NOT NULL DEFAULT 0,
  stale INTEGER NOT NULL DEFAULT 0, notfound INTEGER NOT NULL DEFAULT 0,
  passthrough INTEGER NOT NULL DEFAULT 0, denied INTEGER NOT NULL DEFAULT 0,
  errors INTEGER NOT NULL DEFAULT 0,
  upstream_requests INTEGER NOT NULL DEFAULT 0, upstream_errors INTEGER NOT NULL DEFAULT 0,
  bytes_from_cache INTEGER NOT NULL DEFAULT 0, bytes_from_upstream INTEGER NOT NULL DEFAULT 0,
  bytes_fetched INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (repo, hour)
) WITHOUT ROWID;
```

`objects` and `stats` have separate versions in `schema`. A version change on `objects` drops and rebuilds that table only, so history survives. A version change on `stats` drops history. Deleting `index.sqlite` restarts history from zero; nothing else is affected.

### 9.2 Writes

- An object row is upserted right after its commit, and deleted with the object.
- Access stamps (`last_access`, `hits`) are batched in memory and flushed every 10 seconds and at shutdown, in one transaction.
- Request counters are flushed every 60 seconds into the current hour's row and the all-time row. Hourly rows older than 90 days are deleted by the nightly run.
- An index write error is logged and counted; it never fails a client request.

### 9.3 Rebuild and reconcile

- At start, a missing file, a missing `objects` table or an old `objects` version triggers a **rebuild in the background**: walk `meta/`, read every sidecar, insert in batches with `last_access` set to now and `hits` to zero, so that nothing is evicted early. Serving starts immediately, because the read path does not use the index. Cleanup and the store figures on the dashboard wait for the end of the rebuild; the dashboard says so.
- `kissmirror index rebuild --data <dir>` does the same offline.
- A weekly, paced **reconcile** walks `meta/` and `objects/`: it adds missing rows, deletes rows whose object is gone, and removes orphan sidecars and orphan objects.

---

## 10. Workers

| Worker | Schedule | Job |
|---|---|---|
| index flush | 10 s | access stamps |
| stats flush | 60 s | request counters into hourly rows |
| aggregates | 30 s | per-repo `SUM(size)`, `COUNT(*)`, `COUNT(DISTINCT name)` (empty names excluded) for the dashboard and gauges |
| disk watch | 60 s | free space and store size against the limits; triggers cleanup |
| cleanup | nightly at `cleanup.at`, on disk-watch trigger, on `admin cleanup` | see below |
| reconcile | weekly | §9.3 |

**Cleanup**, in this order:

1. With `unused_days` set, delete objects whose `last_access` is older.
2. With `max_size` set and the store above it, delete least recently used objects until the store is at 90% of `max_size`.
3. With free space under `min_free`, delete least recently used objects until free space is back above `min_free` plus a margin of 1% of the filesystem.

All kinds of objects follow the same rules. With no configuration at all, rule 3 alone makes the cache self-managing: it fills the disk to 95% and then recycles.

**Low-disk pass-through.** While free space is under `min_free` (cleanup has not caught up yet, or the disk is filled by something else), requests for uncached objects are proxied without caching, result `passthrough`, with an event. A full disk must slow builds down, never break them.

---

## 11. Listeners, admin surface, dashboard, observability

### 11.1 Listeners

- **Public** (`listen`): repos, `/`, `/_health`, `/_metrics`, `/_status`. HTTP, or HTTPS when `tls` is set. Anonymous.
- **Admin** (`admin_listen`, loopback by default): the admin API. No authentication in step 1, which is why it must stay on loopback; binding it elsewhere logs a warning at start.

Shutdown on SIGTERM or SIGINT: stop accepting, give requests 30 seconds, cancel fills, flush the index.

### 11.2 Admin API and CLI

```
kissmirror serve [--config file] [--data dir] [--allow-case-insensitive-fs]
kissmirror version
kissmirror config check [file] | show [file]
kissmirror client-config <repo> [--config file] [--host URL]
kissmirror index rebuild --data dir                     offline
kissmirror admin status
kissmirror admin ls <repo> [glob] [--upstream name]
kissmirror admin search <text>
kissmirror admin purge <repo> (<glob> | --all) [--upstream name]
kissmirror admin invalidate <repo> [glob]
kissmirror admin cleanup
```

`admin` commands call the admin API (`GET /status`, `GET /objects`, `GET /search`, `POST /purge`, `POST /invalidate`, `POST /cleanup`) at `admin_listen` from the configuration or `--admin`. `ls` and `search` read the index. `purge` deletes objects, sidecars and rows, and also works on repos that are no longer configured. `invalidate` zeroes `checked_at` in the matching sidecars, so that the next request revalidates; the stale copy is kept for outages.

### 11.3 Dashboard

One server-rendered page at `GET /`: `html/template`, embedded CSS, inline SVG sparklines drawn on the server, no JavaScript framework, no external font, script or image (it must work in an air gap). It follows the system's light or dark theme and refreshes every 30 seconds. It is strictly read-only. `dashboard: false` replaces it with a one-line text page. The same data is served as JSON at `/_status`, which `admin status` prints.

Content:

- **Header**: version, uptime, store size against `max_size`, free disk space, downloads in flight, "index rebuilding" when it applies.
- **Per repo**: format and state; each upstream with its state (up, breaker open, last error); store size, number of files, number of packages; for the last 24 hours and for all time: client requests, hit ratio, hits, misses, stale, not found, errors, upstream requests, upstream errors, bytes served, bytes fetched, **bytes saved**; a 24-hour sparkline of requests and hit ratio; the ten most downloaded packages (`SUM(hits)` of files by `name`); the client settings in a collapsed block.
- **Recent events**: an in-memory ring of the last 50 notable events: upstream errors, breaker changes, hash mismatches, low-disk pass-through, dropped file hosts, orphan repos, index rebuilds.

Client settings are generated per format, with the host taken from the request (`Host`, `X-Forwarded-Host`, `X-Forwarded-Proto`). For pypi: a `pip.conf` block (with `trusted-host` when the page is served over plain HTTP), a `uv.toml` `[[index]]` block with `default = true`, and the `poetry source add --priority=primary` command.

The dashboard shows package names. This is the same exposure as `/<repo>/simple/`, under the same anonymous-read decision.

The visual design is done during implementation; this section fixes the content only.

### 11.4 Metrics

`/_metrics`, Prometheus text format. Labels never carry package names.

| Group | Metrics |
|---|---|
| Clients | `kissmirror_client_requests_total{repo,format,result}`, `kissmirror_client_response_bytes_total{repo,source}` (`source`: `cache`, `upstream`), `kissmirror_client_request_duration_seconds{repo,result}` (histogram) |
| Upstreams | `kissmirror_upstream_requests_total{repo,upstream,code_class}` (`2xx`, `304`, `404`, `4xx`, `5xx`, `error`), `kissmirror_upstream_request_duration_seconds{repo,upstream}` (histogram, time to response headers), `kissmirror_upstream_bytes_total{repo,upstream}`, `kissmirror_upstream_breaker_open{repo,upstream}` |
| Downloads | `kissmirror_downloads_in_flight{repo}`, `kissmirror_download_readers_coalesced_total{repo}`, `kissmirror_hash_mismatch_total{repo,upstream}` |
| Store | `kissmirror_store_bytes{repo}`, `kissmirror_store_objects{repo}`, `kissmirror_store_packages{repo}`, `kissmirror_store_max_bytes`, `kissmirror_disk_free_bytes` |
| Housekeeping | `kissmirror_cleanup_deleted_objects_total{repo,reason}`, `kissmirror_cleanup_deleted_bytes_total{repo,reason}` (`reason`: `unused`, `size`, `disk`), `kissmirror_negative_cache_entries`, `kissmirror_negative_cache_hits_total{repo}`, `kissmirror_index_rebuilds_total`, `kissmirror_index_write_errors_total`, `kissmirror_build_info{version,goversion}` |

One set of in-memory counters feeds the metrics endpoint, the hourly `stats` rows and the dashboard. A Grafana dashboard ships in `contrib/grafana/`.

### 11.5 Logs and health

`slog`, JSON by default. One line per client request: repo, path, status, result, bytes, duration, upstream, client address. Upstream requests are logged at debug level, events at info or warn. Secrets and `Authorization` headers are never logged.

`/_health` answers 200 once the listeners are up and the store is writable, 503 otherwise.

### 11.6 Packaging

A static binary; `contrib/systemd/kissmirror.service`; `contrib/docker/Dockerfile` (scratch base, the data directory as a volume).

---

## 12. Internal components

| Package | Job | Depends on |
|---|---|---|
| `config` | Embedded defaults, merge, strict decode, validation, secrets, globs | — |
| `store` | The `Store` interface and the filesystem backend: open, stat, commit a finished temporary file, rewrite a sidecar, delete, walk, temporary files, key validation, lock, filesystem probe | — |
| `index` | SQLite: schema versions, object rows, access batches, stats rows, queries for cleanup, listing, search and aggregates, rebuild, reconcile | `store` |
| `metrics` | Counters, gauges, histograms, text exposition, the event ring | — |
| `upstream` | One HTTP client per upstream: egress, credentials, timeouts, retries, breaker | `config`, `metrics` |
| `cache` | The engine of §6: candidates, freshness, lookup, negative cache, fills and readers, serving, results | `store`, `index`, `upstream`, `metrics` |
| `format/pypi` | Routing, page parsers (JSON, HTML), model, renderers, negotiation, file lookup, client settings | `cache` |
| `format/raw` | Routing, path mapping, client settings | `cache` |
| `dashboard` | The page, `/_status`, sparklines, client settings block | `index`, `metrics`, formats |
| `admin` | Admin API handlers and the CLI client | `index`, `store`, `cache` |
| `workers` | §10 | `index`, `store`, `metrics` |
| `server` | Listeners, TLS, routing, request logging, health, shutdown | everything above |
| `cmd/kissmirror` | Command line | everything above |

The `Store` interface is written for a second backend: `Commit` takes ownership of a finished local temporary file (a filesystem rename today, an upload later), and `Open` returns a seekable reader (a file today, ranged reads later). Formats never see the filesystem.

---

## 13. Testing and acceptance

### 13.1 Tests

- **Unit tests** for every package, run with `-race`.
- **Engine tests** against a scriptable fake upstream (`httptest`): slow bodies, a disconnect in the middle of a body, 304, 404, 410, 5xx, a wrong hash, redirects across hosts, 50 concurrent requesters for one key, a client that gives up, Range and HEAD on a miss, leftovers in `tmp/`, a store that reports a full disk, breaker opening and closing, last-known-answer behaviour, pins under outage.
- **Fuzz targets**: key validation, glob matching, the HTML page parser, the JSON page rewriter, name normalisation, `Accept` parsing, the configuration merge.
- **Offline end-to-end** (`make e2e`, build tag `e2e`): the real binary and real clients, skipped when absent unless `KISSMIRROR_E2E_REQUIRE=1`. A fixture upstream, written in Go, serves small wheels generated by the test (with dependencies between them, so that resolvers have a graph to walk) in JSON mode and in HTML-only, basic-auth, relative-link "Nexus-like" mode. Cases: pip, uv and poetry install cold and warm; `pip install --require-hashes`; PEP 658 metadata is used when advertised; the pinning test asserts that the public fixture never sees a pinned name, including while the internal fixture is down; curl drives raw, with Range and HEAD.
- **Live end-to-end** (`make e2e-live`, nightly in CI): the same clients through KissMirror with no configuration file, against the real `pypi.org` preset, installing a project with at least 50 dependencies and one large wheel.
- **Crash tests**: `kill -9` during fills, restart, verify that no partial object is served and `tmp/` is empty; delete `index.sqlite`, restart, verify service during the rebuild and the index afterwards.
- **Figures test**: after a scripted run with known traffic, `/_status`, `/_metrics` and the `stats` table report the same hits, misses and bytes.

### 13.2 Acceptance criteria

1. With no configuration file, pip, uv and poetry install a real project of 50 or more dependencies, one large wheel included. A second run downloads no file from the upstream.
2. Fifty concurrent requests for one uncached file cause exactly one upstream download, and all succeed.
3. With the upstream unreachable, warm installs succeed. When the network dies under a pooled HTTP/2 connection, the first request that must revalidate answers `stale` within 20 s (about 21 s for a page with its retries); the requests after it, and every request once the breaker is open, answer in under a second.
4. A pinned name never reaches another upstream, including while its own upstream is down.
5. After `kill -9` during downloads, no partial file is ever served.
6. After deleting `index.sqlite`, the service is unaffected and the index comes back.
7. The store stays under `max_size`; a nearly full disk degrades to pass-through, not to errors.
8. The dashboard, `/_status` and Prometheus agree on hits, misses and bytes after the end-to-end run.
9. The company CI runs on it for two weeks with no build failure caused by KissMirror.

---

## 14. Later steps

Each gets its own spec, plan and implementation cycle, in this order unless real use says otherwise:

1. **S3 backend** for the store (any S3-compatible service).
2. **Docker/OCI** pull-through, with presets for Docker Hub and the other public registries.
3. **npm.**
4. **apt**, with presets for Ubuntu and Debian archives, tested per distribution.
5. **Maven.**
6. Reader authentication (shared tokens, then LDAP).
7. Browse and search UI.
8. Hosted repositories, format by format, with the Nexus content migrated by re-publishing.
9. Multi-node operation over a shared bucket.
10. Air-gap bundles. The store already holds exactly what was requested, which is the record half of record-and-replay.

Also deferred: configuration reload without restart, resuming interrupted downloads, user-defined presets, raw presets for common download sites, the legacy PyPI JSON API.

---

## 15. Departures from VISION.md

| VISION.md | This design |
|---|---|
| Proxy, hosted and group from the start | Proxy only; hosted later |
| Group repositories | Ordered upstreams inside one repo, with pins; a lookup is answered by one upstream, pages are never merged |
| Content-addressed blobs and a metadata database as the source of truth | Natural paths and sidecars as the source of truth; SQLite as a disposable index; no blob garbage collection |
| Blobs in S3 first | Filesystem first, S3 as the next step behind the same interface |
| Local users, tokens, LDAP and OIDC in the core | No reader authentication in step 1 |
| Minimal browse and search UI | A read-only statistics dashboard in step 1; browse and search later |
| Every repo configured by the user | Tested presets and built-in repos, enabled by default |
| v0.1 is core, raw, PyPI and Maven | Step 1 is core, raw and PyPI; Maven moves to the end of the list |

---

## 16. Assumptions

- Linux with a case-sensitive filesystem in production; macOS for development behind a flag.
- One process owns the data directory. One node.
- Readers are on a trusted network: anonymous read is a decision, not an omission. Internal packages fetched from the company's Nexus become readable by anyone who can reach KissMirror.
- Configured upstreams are trusted to list and to redirect honestly. `file_hosts` limits where a page can send KissMirror; redirects are followed.
- The company's Nexus hosted PyPI repository serves PEP 503 HTML with relative links and accepts basic authentication. The offline suite imitates this; the real instance is checked during roll-out.
- The end-to-end suites run the current releases of pip, uv and poetry. HTML rendering keeps older pips working; they are not tested.
- TTLs use the wall clock.

---

## 17. Amendments after the security review (2026-12-11)

- §6.7, and every answer of every repo of every format (hit, fill, pass-through, page, refusal): **`Content-Security-Policy: default-src 'none'; sandbox` and `X-Content-Type-Options: nosniff`**, the hosted files' headers (hosted spec §14). A proxy repo serves the upstream's bytes under the upstream's `Content-Type` on the instance's origin, which is the admin UI's (`/_admin/`, a `Path=/` cookie): an HTML or SVG file fetched through a repo would otherwise run as the admin UI's origin and drive it. The server sets both before the format answers, so that no serving path can forget them. Package clients ignore both. `Content-Disposition: attachment` is not added: the sandbox already gives such a page a unique origin, and `curl -J`, `wget --content-disposition` and the Hub's own `Content-Disposition` (AI spec) name files by it.
- §6.6, pages: **at most 64 page requests are in flight across the instance**. Each is read whole into memory, up to 64 MiB, and flights coalesce only requests for one key, so a burst of distinct pages (a lockfile's packages, or made-up names) had no bound on memory. A page request past the bound waits for a slot, as a fill waits for `max_downloads`, and `pageTimeout` starts once it has one; each client keeps its own context and stops waiting when it goes away.
