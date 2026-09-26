# KissMirror benchmark, pypi, run-20260926-130701

- version: `1de1599-dirty`, binary reports `kissmirror fe0b518-dirty`
- server: POP2-HC-48C-96G (9.6 Gbit/s, 48 cores, kernel 6.8.0-139-generic); client: POP2-HC-48C-96G
- packages: profile `profiles/pypi.json`, working set overflow (52 cop(ies) in the warm set)
- warm: 50 clients, 300s per run, two runs a leg: the installs' metadata only, then whole installs, each as its client does it
- cold: round 2, 20 clients, shape storm, on the HTTP listener
- seed: 520 warm packages, 2.45 GiB in the tree, filled with 520 installs (1560 requests, 520 files, 510 misses) in 31 s; 8 installed again with every request a hit
- working set of 520 projects, 669.77 MiB, against the pypi render cache of 256 projects: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again

The pypi figure is metadata service (bench packages spec §1): metadata requests per second and their latency from the metadata-only runs, inside or beyond the render cache, next to the installs and the file throughput of whole installs.

> This machine has 48 cores against the reference's 16 (HA design §8); the link was chosen over the core count, as for the raw record.

## Result

Metadata only (the headline):

| leg | metadata req/s | p50 | p95 | p99 | link allows | server CPU s / 1000 req | errors |
|---|---:|---:|---:|---:|---:|---:|---:|
| http | **788** | 3.50 ms | 442.89 ms | 492.29 ms | 1759 req/s | 53.22 | 0 |

Whole installs:

| leg | installs/s | link allows | throughput (metadata + files) | share of the link | metadata req/s | file p99 | server CPU s / install | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| http | 19.9 | 20.7 | 9.52 Gbit/s | 99 % of 9.6 Gbit/s | 40 | 24831.94 ms | 0.1124 | 0 |

> **Warning**: link-bound (http, installs): 19.9 installs/s is 90 % or more of the 20.7 the link allows: the installs' metadata rate here is the link's, read the metadata-only figure.

Cold (storm, 20 clients): 200 installs, 0 failed, install p50 502.38 ms, p95 8609.83 ms; every path fetched from the upstream once.

## Cold round 2, storm

- 20 clients, 10 packages of profile `pypi` (1 cop(ies)), against `http://<bench-server>:8080` (prefix `pypi`)

| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 200 | 0 | 502.38 ms | 8609.83 ms | 9225.47 ms | 13.2 s | 11.65 GiB (7.60 Gbit/s) | 595.89 MiB (0.38 Gbit/s) |

Upstream fetches per path (30 paths): 1 GET(s) × 30 paths — every path fetched from the upstream once; the upstream answered 0 HEADs on the round's paths.

The mirror's own counters over the phase (spec §11.4):

- client requests by result: hit:152 miss:448
- upstream requests by class: 2xx:30
- upstream bytes: 595.89 MiB; readers that joined a download in flight: 418

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.35 Gbit/s | 6.72 Gbit/s |

- server CPU (sar -u): 5.4 of 48 cores busy, user + system, mean over the capture

## Leg http

### The installs' metadata only

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `pypi`), 520 warm packages of profile `pypi`
- working set of 520 projects, 669.77 MiB, against the pypi render cache of 256 projects: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 236484 | 788 | 150.24 GiB | 4.30 Gbit/s | 62.27 ms | 3.50 ms | 442.89 ms | 492.29 ms | 849.28 ms | 0 |

**788 metadata requests/s** (p99 492.29 ms), with no file on the link; the link allows 1759; 53.22 server CPU-seconds per 1000 metadata requests

| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `requests` × 52 | 11788 | 16.81 ms | 42.41 ms | 1.48 GiB |
| `urllib3` × 52 | 11818 | 14.59 ms | 37.32 ms | 1.28 GiB |
| `certifi` × 52 | 11945 | 12.04 ms | 30.90 ms | 930.79 MiB |
| `numpy` × 52 | 11584 | 263.53 ms | 501.08 ms | 31.17 GiB |
| `pandas` × 52 | 11932 | 147.65 ms | 303.61 ms | 18.85 GiB |
| `django` × 52 | 11928 | 42.63 ms | 96.94 ms | 4.85 GiB |
| `boto3` × 52 | 11938 | 219.62 ms | 440.90 ms | 25.80 GiB |
| `botocore` × 52 | 11714 | 260.85 ms | 500.08 ms | 29.74 GiB |
| `cryptography` × 52 | 11964 | 234.30 ms | 447.08 ms | 29.13 GiB |
| `torch` × 52 | 11631 | 57.72 ms | 123.25 ms | 7.03 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:236536
- response bytes by source: cache:150.33 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 32.23 GiB in 1812 objects; disk free 54.18 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.01 Gbit/s | 4.22 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 1 | 66 | 0.0 | 1.1 | 1 |
| sdb | 0 | 1 | 0.0 | 0.4 | 0 |

- server CPU (sar -u): 42.0 of 48 cores busy, user + system, mean over the capture

### Whole installs

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `pypi`), 520 warm packages of profile `pypi`
- working set of 520 projects, 669.77 MiB, against the pypi render cache of 256 projects: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 12034 | 40 | 7.63 GiB | 0.22 Gbit/s | 67.51 ms | 1.92 ms | 411.24 ms | 588.71 ms | 1307.21 ms | 0 |
| file | 50 | 5968 | 20 | 325.02 GiB | 9.31 Gbit/s | 2297.56 ms | 166.11 ms | 22446.37 ms | 24831.94 ms | 28315.78 ms | 0 |
| **total** | 50 | 18002 | 60 | 332.65 GiB | 9.52 Gbit/s | 806.81 ms | 5.66 ms | 786.55 ms | 23629.36 ms | 28315.78 ms | 0 |

**19.9 installs/s** (5968); the link allows 20.7, 9.31 Gbit/s of files; their metadata 40 requests/s; 0.1124 server CPU-seconds per install

| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `requests` × 52 | 601 | 18.30 ms | 32.72 ms | 119.08 MiB |
| `urllib3` × 52 | 600 | 15.86 ms | 29.54 ms | 144.17 MiB |
| `certifi` × 52 | 598 | 17.07 ms | 25.04 ms | 124.72 MiB |
| `numpy` × 52 | 583 | 962.09 ms | 1559.96 ms | 10.65 GiB |
| `pandas` × 52 | 599 | 558.95 ms | 1010.94 ms | 6.97 GiB |
| `django` × 52 | 624 | 355.95 ms | 693.58 ms | 5.15 GiB |
| `boto3` × 52 | 633 | 248.76 ms | 537.96 ms | 1.45 GiB |
| `botocore` × 52 | 568 | 905.00 ms | 1456.20 ms | 9.92 GiB |
| `cryptography` × 52 | 614 | 431.20 ms | 867.00 ms | 4.22 GiB |
| `torch` × 52 | 548 | 22719.43 ms | 25246.78 ms | 293.92 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:18055
- response bytes by source: cache:332.76 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 32.23 GiB in 1812 objects; disk free 54.18 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.06 Gbit/s | 9.75 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 37 | 0.0 | 0.3 | 0 |
| sdb | 0 | 2 | 0.0 | 0.4 | 0 |

- server CPU (sar -u): 2.2 of 48 cores busy, user + system, mean over the capture

- **metadata**: the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), and the wheel's .metadata, sent from the store with sendfile: half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.

> The HTTPS leg was skipped (HTTPS=0).

## /status after the run

```json
{
 "v": 1,
 "version": "fe0b518-dirty",
 "started_at": "2026-09-26T11:07:04.789948734Z",
 "uptime_seconds": 624.686088395,
 "index_ready": true,
 "low_disk": false,
 "downloads_in_flight": 0,
 "store": {
  "bytes": 34604729336,
  "max_bytes": 0,
  "disk_free_bytes": 58179203072,
  "disk_total_bytes": 97828827136,
  "blobs": 0,
  "blob_bytes": 0,
  "blob_references": 0,
  "blob_saved_bytes": 0
 },
 "figures_at": "2026-09-26T11:17:04.79091774Z",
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
