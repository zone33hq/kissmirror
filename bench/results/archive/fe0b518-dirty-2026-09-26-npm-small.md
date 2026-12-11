# KissMirror benchmark, npm, run-20260926-133800

- version: `1de1599-dirty`, binary reports `kissmirror fe0b518-dirty`
- server: POP2-HC-48C-96G (9.6 Gbit/s, 48 cores, kernel 6.8.0-139-generic); client: POP2-HC-48C-96G
- packages: profile `profiles/npm-small.json`, working set fit (1 cop(ies) in the warm set)
- warm: 50 clients, 300s per run, two runs a leg: the installs' metadata only, then whole installs, each as its client does it
- cold: round 3, 20 clients, shape storm, on the HTTP listener
- seed: 5 warm packages, 383.32 MiB in the tree, filled with 5 installs (10 requests, 5 files, 0 misses) in 0 s; 5 installed again with every request a hit
- working set of 5 documents, 2.00 MiB, against the npm render cache of 256 documents and 128.00 MiB: inside the render cache

The npm figure is metadata service (bench packages spec §1): metadata requests per second and their latency from the metadata-only runs, inside or beyond the render cache, next to the installs and the file throughput of whole installs.

> This machine has 48 cores against the reference's 16 (HA design §8); the link was chosen over the core count, as for the raw record.

## Result

Metadata only (the headline):

| leg | metadata req/s | p50 | p95 | p99 | link allows | server CPU s / 1000 req | errors |
|---|---:|---:|---:|---:|---:|---:|---:|
| http | **2827** | 6.54 ms | 39.57 ms | 238.08 ms | 2860 req/s | 1.60 | 0 |

Whole installs:

| leg | installs/s | link allows | throughput (metadata + files) | share of the link | metadata req/s | file p99 | server CPU s / install | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| http | 1462.4 | 1479.8 | 9.49 Gbit/s | 99 % of 9.6 Gbit/s | 1462 | 245.57 ms | 0.0026 | 0 |

> **Warning**: link-bound (http, metadata only): 2827 metadata requests/s is 90 % or more of the 2860 the link allows at 409.68 KiB a request: this is what the link allowed, not what the mirror can serve.

> **Warning**: link-bound (http, installs): 1462.4 installs/s is 90 % or more of the 1479.8 the link allows: the installs' metadata rate here is the link's, read the metadata-only figure.

Cold (storm, 20 clients): 100 installs, 0 failed, install p50 27.17 ms, p95 74.43 ms; every path fetched from the upstream once.

## Cold round 3, storm

- 20 clients, 5 packages of profile `npm-small` (1 cop(ies)), against `http://<bench-server>:8080` (prefix `npm`)

| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 100 | 0 | 27.17 ms | 74.43 ms | 249.07 ms | 0.4 s | 77.42 MiB (1.85 Gbit/s) | 3.86 MiB (0.09 Gbit/s) |

Upstream fetches per path (10 paths): 1 GET(s) × 10 paths — every path fetched from the upstream once; the upstream answered 0 HEADs on the round's paths.

The mirror's own counters over the phase (spec §11.4):

- client requests by result: hit:3 miss:197
- upstream requests by class: 2xx:10
- upstream bytes: 3.86 MiB; readers that joined a download in flight: 187

## Leg http

### The installs' metadata only

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `npm`), 5 warm packages of profile `npm-small`
- working set of 5 documents, 2.00 MiB, against the npm render cache of 256 documents and 128.00 MiB: inside the render cache

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 847999 | 2827 | 331.31 GiB | 9.49 Gbit/s | 17.36 ms | 6.54 ms | 39.57 ms | 238.08 ms | 876.93 ms | 0 |

**2827 metadata requests/s** (p99 238.08 ms), with no file on the link; the link allows 2860; 1.60 server CPU-seconds per 1000 metadata requests

| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-lodash` | 169146 | 3.04 ms | 4.38 ms | 10.92 GiB |
| `bench1-express` | 169530 | 14.37 ms | 15.90 ms | 53.78 GiB |
| `bench1-chalk` | 170324 | 2.17 ms | 2.83 ms | 7.74 GiB |
| `@bench1-babel/core` | 169433 | 18.02 ms | 20.13 ms | 67.19 GiB |
| `@bench1-angular/core` | 169566 | 50.86 ms | 237.03 ms | 191.70 GiB |

- 49 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:848049
- response bytes by source: cache:331.33 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 32.32 GiB in 1928 objects; disk free 54.09 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.08 Gbit/s | 9.72 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 28 | 0.0 | 1.3 | 0 |
| sdb | 0 | 1 | 0.0 | 0.2 | 0 |

- server CPU (sar -u): 4.5 of 48 cores busy, user + system, mean over the capture

### Whole installs

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `npm`), 5 warm packages of profile `npm-small`
- working set of 5 documents, 2.00 MiB, against the npm render cache of 256 documents and 128.00 MiB: inside the render cache

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 438740 | 1462 | 171.25 GiB | 4.90 Gbit/s | 17.21 ms | 6.54 ms | 39.60 ms | 237.69 ms | 1096.41 ms | 0 |
| file | 50 | 438716 | 1462 | 160.13 GiB | 4.58 Gbit/s | 16.65 ms | 1.40 ms | 49.22 ms | 245.57 ms | 1046.27 ms | 0 |
| **total** | 50 | 877456 | 2925 | 331.38 GiB | 9.49 Gbit/s | 16.93 ms | 3.83 ms | 45.67 ms | 242.35 ms | 1096.41 ms | 0 |

**1462.4 installs/s** (438716); the link allows 1479.8, 4.58 Gbit/s of files; their metadata 1462 requests/s; 0.0026 server CPU-seconds per install

| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-lodash` | 87708 | 16.70 ms | 19.05 ms | 31.45 GiB |
| `bench1-express` | 87572 | 15.92 ms | 18.03 ms | 29.62 GiB |
| `bench1-chalk` | 88346 | 3.26 ms | 5.68 ms | 5.36 GiB |
| `@bench1-babel/core` | 87414 | 20.03 ms | 23.65 ms | 37.93 GiB |
| `@bench1-angular/core` | 87676 | 115.17 ms | 295.76 ms | 227.03 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:877508
- response bytes by source: cache:331.41 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 32.32 GiB in 1928 objects; disk free 54.09 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.08 Gbit/s | 9.73 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 27 | 0.0 | 1.4 | 0 |
| sdb | 0 | 1 | 0.0 | 0.2 | 0 |

- server CPU (sar -u): 3.7 of 48 cores busy, user + system, mean over the capture

- **metadata**: the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) with every dist.tarball pointed at the mirror; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.

> The HTTPS leg was skipped (HTTPS=0).

## /status after the run

```json
{
 "v": 1,
 "version": "fe0b518-dirty",
 "started_at": "2026-09-26T11:38:02.224854389Z",
 "uptime_seconds": 609.400590002,
 "index_ready": true,
 "low_disk": false,
 "downloads_in_flight": 0,
 "store": {
  "bytes": 34707521966,
  "max_bytes": 0,
  "disk_free_bytes": 58078031872,
  "disk_total_bytes": 97828827136,
  "blobs": 0,
  "blob_bytes": 0,
  "blob_references": 0,
  "blob_saved_bytes": 0
 },
 "figures_at": "2026-09-26T11:48:02.224945566Z",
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
    },
    {
     "hour": 497339,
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
    
```
