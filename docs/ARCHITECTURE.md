# How KissMirror works

A short tour for operators and contributors. The specs under
[superpowers/specs/](./superpowers/specs/) are the full design; the section
numbers below are the step-1 core spec's unless another spec is named.

## One process, one data directory

`kissmirror serve` is the whole server: the listeners, the cache engine, the
format handlers, the admin API and the background workers, in one static Go
binary built with `CGO_ENABLED=0`. It runs on Linux; it also builds and runs
on macOS for development (on a case-sensitive volume, or with
`--allow-case-insensitive-fs`). No other operating system is supported: the
store's file locking and disk accounting are written for those two.

Everything it keeps is under the data directory:

```
<data>/
├── kissmirror.json                   the layout version (format 4 today)
├── .lock                             held by the running process
├── objects/<repo>/<upstream>/<key>   the cached bytes
├── meta/<repo>/<upstream>/<key>.json one JSON sidecar per object
├── blobs/sha256/<hex>                OCI layers and configs, stored once
├── records/<repo>/...                hosted repos: tags, dist-tags, tombstones
├── tmp/                              downloads in progress, emptied at start
├── auth/                             users, service accounts, groups, tokens
├── audit/YYYY-MM-DD.jsonl            the audit log, one record per line
└── index.sqlite                      the index, disposable
```

A second process pointed at the same directory refuses to start: it cannot
take `.lock`.

## The store: plain files and sidecars

An object's path names its repo, the upstream it came from and its key, for
example `objects/pypi/pypi.org/files/requests/requests-2.32.3-py3-none-any.whl`.
Its sidecar under `meta/` records where it came from, its size, its sha256,
the upstream's validators and when it was fetched (§4.4). A hosted repo's
uploads sit in the reserved upstream slot `_hosted` (hosted spec §5.1).

A write follows one commit protocol (§4.5): the bytes go to `tmp/` and are
fsynced, the sidecar is written and renamed into `meta/`, then the bytes are
renamed into `objects/`. That rename is the commit. An object is served only
while its size and modification time match its sidecar, so a half-written or
half-copied file is never served: it is fetched again.

OCI layers and image configs are content-addressed: one file under
`blobs/sha256/`, whatever repo, upstream or image it came through, and a
small reference sidecar per repo (OCI spec §6.1). Two registries serving the
same layer cost one copy on disk.

## The index: SQLite, rebuilt from the store

`index.sqlite` (modernc's SQLite, pure Go, WAL mode, one writer) holds a row
per object with its last access and hit count, and the hourly request
counters the dashboard draws (§9). The read path does not use it: a request
is answered from the store and its sidecar.

The index can always be rebuilt from `meta/`. When it is missing or its
schema is old, the server rebuilds it in the background while it serves;
`kissmirror index rebuild` does the same offline, and `kissmirror index
verify` reports objects that no longer carry their sidecar's stamp. Deleting
the index loses the counters' history and nothing else. A weekly reconcile
pass removes orphan files and fixes rows that no longer match the store.

## Fills: one download, many readers

A miss starts a **fill** (§6.6). Fills are keyed by repo, upstream and key,
so fifty requests for the same file join one download. The fill writes to a
file in `tmp/`; every requester, the first one included, reads that file as
it grows, so nobody waits for the end of the download before receiving bytes.
A client that disconnects does not abort the fill. Where the format says
what the bytes must hash to (an OCI digest, a hash in a PyPI page or in apt
or RPM metadata), the fill checks it, and the readers do not get the last
byte until it matches. On success the file is committed; on failure it is
discarded and the readers' connections are closed.

Index pages (a PyPI project page, an npm document, apt and RPM metadata) are
small and parsed before they are served: requests for the same page are
coalesced the same way, in memory. Each upstream has a circuit breaker and a
limit on concurrent downloads (`max_downloads`). When an upstream fails, a
copy the cache holds is served even if it is due for a check (§6.3).

## Space

Background workers flush access stamps and counters, watch the disk and run
cleanup: objects unused for `unused_days`, then least recently used ones
above `max_size`, then whatever brings free space back above `min_free`
(§10). Hosted repos are not evicted; they have retention rules instead
(`kissmirror retention plan`). While free space is under `min_free`, misses
are passed through without being cached, so a full disk slows builds down
rather than breaking them.

## Identities and the audit log

Users, service accounts, groups and tokens live as files under `auth/`;
passwords and tokens are stored as hashes (auth spec §5). They are managed
with `kissmirror user`, `sa`, `group` and `token` through the admin listener,
which must be a loopback address, or through the admin UI by a signed-in
administrator. Every change is appended to `audit/` as a JSON record chained
to the one before by its sha256, and copied to the server's log;
`kissmirror audit verify` checks the chain (auth spec §8).

## Upgrades

`kissmirror.json` carries the layout version. A newer binary upgrades an
older data directory when it opens it (formats 1, 2 and 3 to 4 so far), and
an older binary refuses a newer directory rather than damage it: there is no
downgrade once a newer version has started on the directory. The upgrade
from each earlier format is tested against the binary that wrote it, built
from this repository's history (`test/crash/upgrade_test.go`,
`test/oldbin`), and `make e2e-upgrade` runs the client matrix against an
upgraded instance. Read a release's "Upgrade notes" in
[CHANGELOG.md](../CHANGELOG.md) before moving across a minor version.

## Backups

- **The cache** (`objects/`, `meta/`, `blobs/`) can be fetched again; back
  it up only to save the downloads. Copy it with a tool that keeps
  modification times to the nanosecond (`rsync -a`, `cp -a`,
  `tar --format=posix`): an object whose time does not match its sidecar is
  not served. If a restore rounded the times, `kissmirror index restamp`
  repairs them.
- **`auth/` and `audit/`** cannot be fetched again: back them up.
  `kissmirror auth export` writes every identity, hashes included, and
  `kissmirror auth import` loads an export into an instance that holds no
  identity yet.
- **Hosted repos** (`objects/<repo>/_hosted`, `meta/<repo>/_hosted`,
  `records/`) are originals: back them up like `auth/`.
- **`index.sqlite`** need not be backed up: it is rebuilt from the store.

The `kissmirror index` commands take the data directory's lock, so they run
while no `kissmirror serve` holds it.
