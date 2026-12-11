# KissMirror benchmark, npm, run-20260926-123503

- version: `fe0b518-dirty`, binary reports `kissmirror fe0b518-dirty`
- server: POP2-HC-48C-96G (9.6 Gbit/s, 48 cores, kernel 6.8.0-139-generic); client: POP2-HC-48C-96G
- packages: profile `profiles/npm.json`, working set overflow (6 cop(ies) in the warm set)
- warm: 50 clients, 300s per run, two runs a leg: the installs' metadata only, then whole installs, each as its client does it
- cold: round 2, 20 clients, shape storm, on the HTTP listener
- seed: 72 warm packages, 1.00 GiB in the tree, filled with 72 installs (144 requests, 72 files, 60 misses) in 2 s; 8 installed again with every request a hit
- working set of 72 documents, 278.56 MiB, against the npm render cache of 256 documents and 128.00 MiB: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again

The npm figure is metadata service (bench packages spec §1): metadata requests per second and their latency from the metadata-only runs, inside or beyond the render cache, next to the installs and the file throughput of whole installs.

> This machine has 48 cores against the reference's 16 (HA design §8); the link was chosen over the core count, as for the raw record.

## Result

Metadata only (the headline):

| leg | metadata req/s | p50 | p95 | p99 | link allows | server CPU s / 1000 req | errors |
|---|---:|---:|---:|---:|---:|---:|---:|
| http | **294** | 42.86 ms | 799.68 ms | 1298.13 ms | 297 req/s | 23.73 | 0 |

Whole installs:

| leg | installs/s | link allows | throughput (metadata + files) | share of the link | metadata req/s | file p99 | server CPU s / install | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| http | 131.0 | 132.6 | 9.51 Gbit/s | 99 % of 9.6 Gbit/s | 131 | 2073.20 ms | 0.0379 | 0 |

> **Warning**: link-bound (http, metadata only): 294 metadata requests/s is 90 % or more of the 297 the link allows at 3.86 MiB a request: this is what the link allowed, not what the mirror can serve.

> **Warning**: link-bound (http, installs): 131.0 installs/s is 90 % or more of the 132.6 the link allows: the installs' metadata rate here is the link's, read the metadata-only figure.

Cold (storm, 20 clients): 240 installs, 0 failed, install p50 70.96 ms, p95 1274.75 ms; every path fetched from the upstream once.

## Cold round 2, storm

- 20 clients, 12 packages of profile `npm` (1 cop(ies)), against `http://<bench-server>:8080` (prefix `npm`)

| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 240 | 0 | 70.96 ms | 1274.75 ms | 1418.63 ms | 3.0 s | 2.01 GiB (5.72 Gbit/s) | 102.97 MiB (0.29 Gbit/s) |

Upstream fetches per path (24 paths): 1 GET(s) × 24 paths — every path fetched from the upstream once; the upstream answered 0 HEADs on the round's paths.

The mirror's own counters over the phase (spec §11.4):

- client requests by result: hit:41 miss:439
- upstream requests by class: 2xx:24
- upstream bytes: 102.97 MiB; readers that joined a download in flight: 415

## Leg http

### The installs' metadata only

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `npm`), 72 warm packages of profile `npm`
- working set of 72 documents, 278.56 MiB, against the npm render cache of 256 documents and 128.00 MiB: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 88205 | 294 | 332.12 GiB | 9.51 Gbit/s | 167.24 ms | 42.86 ms | 799.68 ms | 1298.13 ms | 2204.68 ms | 0 |

**294 metadata requests/s** (p99 1298.13 ms), with no file on the link; the link allows 297; 23.73 server CPU-seconds per 1000 metadata requests

| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `lodash` × 6 | 7209 | 3.43 ms | 5.41 ms | 476.58 MiB |
| `express` × 6 | 7199 | 12.65 ms | 17.38 ms | 2.28 GiB |
| `chalk` × 6 | 7449 | 2.45 ms | 3.92 ms | 346.41 MiB |
| `react` × 6 | 7323 | 146.18 ms | 398.20 ms | 19.90 GiB |
| `webpack` × 6 | 7521 | 120.17 ms | 348.85 ms | 14.52 GiB |
| `eslint` × 6 | 7392 | 90.71 ms | 285.38 ms | 8.24 GiB |
| `@types/node` × 6 | 7340 | 132.72 ms | 374.35 ms | 15.88 GiB |
| `typescript` × 6 | 7326 | 342.42 ms | 702.41 ms | 59.34 GiB |
| `next` × 6 | 7296 | 907.89 ms | 1502.12 ms | 173.96 GiB |
| `aws-sdk` × 6 | 7366 | 176.69 ms | 456.23 ms | 25.85 GiB |
| `@babel/core` × 6 | 7316 | 16.27 ms | 21.96 ms | 2.90 GiB |
| `@angular/core` × 6 | 7468 | 91.24 ms | 282.43 ms | 8.44 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:88251
- response bytes by source: cache:332.17 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 823.73 MiB in 192 objects; disk free 85.63 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.06 Gbit/s | 9.72 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 75 | 0.0 | 0.8 | 0 |
| sdb | 0 | 1 | 0.0 | 0.1 | 0 |

- server CPU (sar -u): 7.0 of 48 cores busy, user + system, mean over the capture

### Whole installs

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `npm`), 72 warm packages of profile `npm`
- working set of 72 documents, 278.56 MiB, against the npm render cache of 256 documents and 128.00 MiB: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 39334 | 131 | 148.94 GiB | 4.26 Gbit/s | 189.82 ms | 49.84 ms | 1038.24 ms | 1577.31 ms | 2683.01 ms | 0 |
| file | 50 | 39311 | 131 | 183.03 GiB | 5.24 Gbit/s | 188.41 ms | 9.45 ms | 1444.05 ms | 2073.20 ms | 3288.07 ms | 0 |
| **total** | 50 | 78645 | 262 | 331.97 GiB | 9.51 Gbit/s | 189.11 ms | 22.20 ms | 1224.18 ms | 1895.06 ms | 3288.07 ms | 0 |

**131.0 installs/s** (39311); the link allows 132.6, 5.24 Gbit/s of files; their metadata 131 requests/s; 0.0379 server CPU-seconds per install

| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `lodash` × 6 | 3236 | 17.12 ms | 20.67 ms | 1.16 GiB |
| `express` × 6 | 3233 | 17.95 ms | 23.53 ms | 1.09 GiB |
| `chalk` × 6 | 3232 | 3.96 ms | 6.26 ms | 200.81 MiB |
| `react` × 6 | 3159 | 147.89 ms | 370.18 ms | 8.66 GiB |
| `webpack` × 6 | 3464 | 194.38 ms | 485.29 ms | 14.51 GiB |
| `eslint` × 6 | 3234 | 96.41 ms | 281.74 ms | 5.50 GiB |
| `@types/node` × 6 | 3234 | 140.22 ms | 352.59 ms | 8.42 GiB |
| `typescript` × 6 | 3226 | 419.57 ms | 792.67 ms | 27.24 GiB |
| `next` × 6 | 3284 | 2732.21 ms | 3715.37 ms | 206.55 GiB |
| `aws-sdk` × 6 | 3340 | 623.78 ms | 1106.29 ms | 48.46 GiB |
| `@babel/core` × 6 | 3292 | 24.23 ms | 34.20 ms | 1.43 GiB |
| `@angular/core` × 6 | 3377 | 130.08 ms | 328.34 ms | 8.74 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:78696
- response bytes by source: cache:332.01 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 823.73 MiB in 192 objects; disk free 85.63 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.07 Gbit/s | 9.75 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 69 | 0.0 | 0.7 | 0 |
| sdb | 0 | 1 | 0.0 | 0.1 | 0 |

- server CPU (sar -u): 5.0 of 48 cores busy, user + system, mean over the capture

- **metadata**: the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) with every dist.tarball pointed at the mirror; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.

> The HTTPS leg was skipped (HTTPS=0).

## /status after the run

```json
{
 "v": 1,
 "version": "fe0b518-dirty",
 "started_at": "2026-09-26T10:35:05.339170812Z",
 "uptime_seconds": 612.772719542,
 "index_ready": true,
 "low_disk": false,
 "downloads_in_flight": 0,
 "store": {
  "bytes": 863743448,
  "max_bytes": 0,
  "disk_free_bytes": 91941490688,
  "disk_total_bytes": 97828827136,
  "blobs": 0,
  "blob_bytes": 0,
  "blob_references": 0,
  "blob_saved_bytes": 0
 },
 "figures_at": "2026-09-26T10:45:05.339472184Z",
 "repos": [
  {
   "name": "docker",
   "format": "oci",
   "configured": true,
   "downloads_in_flight": 0,
   "upstreams": [
    {
     "name": "docker.io",
     "breaker_open": false
    }
   ],
   "bytes": 0,
   "objects": 0,
   "packages": 0,
   "day": {
    "client_requests": 0,
    "hits": 0,
    "misses": 0,
    "stale": 0,
    "not_found": 0,
    "passthrough": 0,
    "denied": 0,
    "errors": 0,
    "upstream_requests": 0,
    "upstream_errors": 0,
    "bytes_from_cache": 0,
    "bytes_from_upstream": 0,
    "bytes_fetched": 0,
    "hit_ratio": -1,
    "bytes_saved": 0
   },
   "total": {
    "client_requests": 0,
    "hits": 0,
    "misses": 0,
    "stale": 0,
    "not_found": 0,
    "passthrough": 0,
    "denied": 0,
    "errors": 0,
    "upstream_requests": 0,
    "upstream_errors": 0,
    "bytes_from_cache": 0,
    "bytes_from_upstream": 0,
    "bytes_fetched": 0,
    "hit_ratio": -1,
    "bytes_saved": 0
   },
   "top_packages": null,
   "hourly": [
    {
     "hour": 497315,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497316,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497317,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497318,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497319,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497320,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497321,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497322,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497323,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497324,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497325,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497326,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497327,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497328,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497329,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497330,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497331,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497332,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497333,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497334,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497335,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497336,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497337,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    },
    {
     "hour": 497338,
     "client_requests": 0,
     "hits": 0,
     "hit_ratio": -1
    }
   ],
   "last_used": null,
   "idle": false
  },
  {
   "name": "npm",
   "format": "npm",
   "configured": true,
   "downloads_in_flight": 0,
   "upstreams": [
    {
     "name": "seed",
     "breaker_open": false
    }

```
