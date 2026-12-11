# KissMirror benchmark, pypi, run-20260926-134817

- version: `1de1599-dirty`, binary reports `kissmirror fe0b518-dirty`
- server: POP2-HC-48C-96G (9.6 Gbit/s, 48 cores, kernel 6.8.0-139-generic); client: POP2-HC-48C-96G
- packages: profile `profiles/pypi-small.json`, working set fit (1 cop(ies) in the warm set)
- warm: 50 clients, 300s per run, two runs a leg: the installs' metadata only, then whole installs, each as its client does it
- cold: round 3, 20 clients, shape storm, on the HTTP listener
- seed: 5 warm packages, 1.20 GiB in the tree, filled with 5 installs (15 requests, 5 files, 0 misses) in 0 s; 5 installed again with every request a hit
- working set of 5 projects, 2.92 MiB, against the pypi render cache of 256 projects: inside the render cache

The pypi figure is metadata service (bench packages spec §1): metadata requests per second and their latency from the metadata-only runs, inside or beyond the render cache, next to the installs and the file throughput of whole installs.

> This machine has 48 cores against the reference's 16 (HA design §8); the link was chosen over the core count, as for the raw record.

## Result

Metadata only (the headline):

| leg | metadata req/s | p50 | p95 | p99 | link allows | server CPU s / 1000 req | errors |
|---|---:|---:|---:|---:|---:|---:|---:|
| http | **3837** | 1.06 ms | 56.05 ms | 251.64 ms | 3888 req/s | 0.87 | 0 |

Whole installs:

| leg | installs/s | link allows | throughput (metadata + files) | share of the link | metadata req/s | file p99 | server CPU s / install | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| http | 495.4 | 501.0 | 9.50 Gbit/s | 99 % of 9.6 Gbit/s | 991 | 692.71 ms | 0.0043 | 0 |

> **Warning**: link-bound (http, metadata only): 3837 metadata requests/s is 90 % or more of the 3888 the link allows at 301.42 KiB a request: this is what the link allowed, not what the mirror can serve.

> **Warning**: link-bound (http, installs): 495.4 installs/s is 90 % or more of the 501.0 the link allows: the installs' metadata rate here is the link's, read the metadata-only figure.

Cold (storm, 20 clients): 100 installs, 0 failed, install p50 87.09 ms, p95 690.33 ms; every path fetched from the upstream once.

## Cold round 3, storm

- 20 clients, 5 packages of profile `pypi-small` (1 cop(ies)), against `http://<bench-server>:8080` (prefix `pypi`)

| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 100 | 0 | 87.09 ms | 690.33 ms | 702.69 ms | 1.3 s | 229.35 MiB (1.48 Gbit/s) | 11.31 MiB (0.07 Gbit/s) |

Upstream fetches per path (15 paths): 1 GET(s) × 15 paths — every path fetched from the upstream once; the upstream answered 0 HEADs on the round's paths.

The mirror's own counters over the phase (spec §11.4):

- client requests by result: hit:67 miss:233
- upstream requests by class: 2xx:15
- upstream bytes: 11.31 MiB; readers that joined a download in flight: 218

## Leg http

### The installs' metadata only

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `pypi`), 5 warm packages of profile `pypi-small`
- working set of 5 projects, 2.92 MiB, against the pypi render cache of 256 projects: inside the render cache

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 1150956 | 3837 | 330.85 GiB | 9.47 Gbit/s | 12.62 ms | 1.06 ms | 56.05 ms | 251.64 ms | 912.89 ms | 0 |

**3837 metadata requests/s** (p99 251.64 ms), with no file on the link; the link allows 3888; 0.87 server CPU-seconds per 1000 metadata requests

| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-requests` | 114806 | 6.76 ms | 8.10 ms | 14.38 GiB |
| `bench1-urllib3` | 114754 | 6.00 ms | 7.61 ms | 12.41 GiB |
| `bench1-certifi` | 116028 | 4.65 ms | 6.23 ms | 8.82 GiB |
| `bench1-django` | 114667 | 18.97 ms | 21.91 ms | 46.57 GiB |
| `bench1-boto3` | 115222 | 93.86 ms | 275.23 ms | 248.69 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:1151007
- response bytes by source: cache:330.89 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 32.33 GiB in 1943 objects; disk free 54.08 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.08 Gbit/s | 9.72 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 24 | 0.0 | 1.9 | 0 |
| sdb | 0 | 1 | 0.0 | 0.2 | 0 |

- server CPU (sar -u): 3.3 of 48 cores busy, user + system, mean over the capture

### Whole installs

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `pypi`), 5 warm packages of profile `pypi-small`
- working set of 5 projects, 2.92 MiB, against the pypi render cache of 256 projects: inside the render cache

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 297328 | 991 | 85.37 GiB | 2.44 Gbit/s | 13.23 ms | 1.12 ms | 60.10 ms | 258.47 ms | 1071.77 ms | 0 |
| file | 50 | 148624 | 495 | 246.34 GiB | 7.05 Gbit/s | 73.55 ms | 3.48 ms | 428.90 ms | 692.71 ms | 1815.93 ms | 0 |
| **total** | 50 | 445952 | 1487 | 331.71 GiB | 9.50 Gbit/s | 33.33 ms | 2.35 ms | 233.90 ms | 570.53 ms | 1815.93 ms | 0 |

**495.4 installs/s** (148624); the link allows 501.0, 7.05 Gbit/s of files; their metadata 991 requests/s; 0.0043 server CPU-seconds per install

| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-requests` | 29421 | 10.86 ms | 12.73 ms | 5.69 GiB |
| `bench1-urllib3` | 29687 | 12.41 ms | 14.56 ms | 6.96 GiB |
| `bench1-certifi` | 30130 | 11.27 ms | 12.82 ms | 6.13 GiB |
| `bench1-django` | 29676 | 363.86 ms | 715.72 ms | 244.93 GiB |
| `bench1-boto3` | 29710 | 106.41 ms | 282.06 ms | 68.00 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:446005
- response bytes by source: cache:331.79 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 32.33 GiB in 1943 objects; disk free 54.08 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.08 Gbit/s | 9.75 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 40 | 0.0 | 1.2 | 0 |
| sdb | 0 | 1 | 0.0 | 0.2 | 0 |

- server CPU (sar -u): 2.1 of 48 cores busy, user + system, mean over the capture

- **metadata**: the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), and the wheel's .metadata, sent from the store with sendfile: half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.

> The HTTPS leg was skipped (HTTPS=0).

## /status after the run

```json
{
 "v": 1,
 "version": "fe0b518-dirty",
 "started_at": "2026-09-26T11:48:19.184786994Z",
 "uptime_seconds": 610.22113105,
 "index_ready": true,
 "low_disk": false,
 "downloads_in_flight": 0,
 "store": {
  "bytes": 34719378480,
  "max_bytes": 0,
  "disk_free_bytes": 58065444864,
  "disk_total_bytes": 97828827136,
  "blobs": 0,
  "blob_bytes": 0,
  "blob_references": 0,
  "blob_saved_bytes": 0
 },
 "figures_at": "2026-09-26T11:58:19.185680297Z",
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
   "name": "pypi",
   "format": "pypi",
   "configured": true,
   "downloads_in_flight": 0,
   "upstreams": [
    {
     "name": "seed",
     "breaker_open": false
   
```
