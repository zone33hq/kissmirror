# KissMirror benchmark, apt, run-20260926-135927

- version: `1de1599-dirty`, binary reports `kissmirror fe0b518-dirty`
- server: POP2-HC-48C-96G (9.6 Gbit/s, 48 cores, kernel 6.8.0-139-generic); client: POP2-HC-48C-96G
- packages: profile `profiles/apt-small.json`, working set fit (1 cop(ies) in the warm set)
- warm: 50 clients, 300s per run, two runs a leg: the installs' metadata only, then whole installs, each as its client does it
- cold: round 1, 20 clients, shape storm, on the HTTP listener
- seed: 5 warm packages, 25.88 MiB in the tree, filled with 5 installs (35 requests, 15 files, 15 misses) in 0 s; 5 installed again with every request a hit
- the apt format has no render cache: its metadata hits are served from the store

The apt figure is metadata service (bench packages spec §1): metadata requests per second and their latency from the metadata-only runs, inside or beyond the render cache, next to the installs and the file throughput of whole installs.

> This machine has 48 cores against the reference's 16 (HA design §8); the link was chosen over the core count, as for the raw record.

## Result

Metadata only (the headline):

| leg | metadata req/s | p50 | p95 | p99 | link allows | server CPU s / 1000 req | errors |
|---|---:|---:|---:|---:|---:|---:|---:|
| http | **6894** | 3.63 ms | 10.32 ms | 205.62 ms | 6971 req/s | 1.51 | 0 |

Whole installs:

| leg | installs/s | link allows | throughput (metadata + files) | share of the link | metadata req/s | file p99 | server CPU s / install | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| http | 211.5 | 214.1 | 9.50 Gbit/s | 99 % of 9.6 Gbit/s | 423 | 1250.12 ms | 0.0110 | 0 |

> **Warning**: link-bound (http, metadata only): 6894 metadata requests/s is 90 % or more of the 6971 the link allows at 168.12 KiB a request: this is what the link allowed, not what the mirror can serve.

> **Warning**: link-bound (http, installs): 211.5 installs/s is 90 % or more of the 214.1 the link allows: the installs' metadata rate here is the link's, read the metadata-only figure.

Cold (storm, 20 clients): 100 installs, 0 failed, install p50 15.78 ms, p95 136.46 ms; every path fetched from the upstream once.

## Cold round 1, storm

- 20 clients, 5 packages of profile `apt-small` (1 cop(ies)), against `http://<bench-server>:8080` (prefix `apt`)

| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 100 | 0 | 15.78 ms | 136.46 ms | 341.96 ms | 0.7 s | 538.82 MiB (6.16 Gbit/s) | 25.30 MiB (0.29 Gbit/s) |

Upstream fetches per path (17 paths): 1 GET(s) × 17 paths — every path fetched from the upstream once; the upstream answered 0 HEADs on the round's paths.

The mirror's own counters over the phase (spec §11.4):

- client requests by result: hit:203 miss:337
- upstream requests by class: 2xx:17
- upstream bytes: 25.30 MiB; readers that joined a download in flight: 320

## Leg http

### The installs' metadata only

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `apt`), 5 warm packages of profile `apt-small`
- the apt format has no render cache: its metadata hits are served from the store

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 2068219 | 6894 | 331.60 GiB | 9.49 Gbit/s | 7.13 ms | 3.63 ms | 10.32 ms | 205.62 ms | 666.77 ms | 0 |

**6894 metadata requests/s** (p99 205.62 ms), with no file on the link; the link allows 6971; 1.51 server CPU-seconds per 1000 metadata requests

| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1/cloud-utils, python-pyxattr-doc, libidn2-doc` | 206572 | 14.50 ms | 16.74 ms | 66.24 GiB |
| `bench1/dns-root-data, libsmbclient-dev, xkb-data` | 206561 | 14.49 ms | 16.68 ms | 66.24 GiB |
| `bench1/libxkbregistry-dev, zlib1g, zlib1g-dev` | 207610 | 14.50 ms | 16.64 ms | 66.57 GiB |
| `bench1/libmnl0, libsereal-decoder-perl, python-openstackclient-doc` | 206470 | 14.49 ms | 16.70 ms | 66.21 GiB |
| `bench1/libapache2-mod-auth-pgsql, ubuntu-mono, libwebkitgtk-6.0-4` | 206888 | 14.53 ms | 16.69 ms | 66.34 GiB |

- 49 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:2068370
- response bytes by source: cache:331.62 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 50.61 MiB in 34 objects; disk free 86.39 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.08 Gbit/s | 9.70 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 31 | 0.0 | 2.8 | 0 |
| sdb | 0 | 1 | 0.0 | 0.2 | 0 |

- server CPU (sar -u): 10.4 of 48 cores busy, user + system, mean over the capture

### Whole installs

- 50 clients, 300.0 s against `http://<bench-server>:8080` (prefix `apt`), 5 warm packages of profile `apt-small`
- the apt format has no render cache: its metadata hits are served from the store

| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50 | 127006 | 423 | 20.36 GiB | 0.58 Gbit/s | 8.35 ms | 3.90 ms | 11.29 ms | 210.74 ms | 624.39 ms | 0 |
| file | 50 | 190456 | 635 | 311.35 GiB | 8.92 Gbit/s | 73.00 ms | 1.91 ms | 706.97 ms | 1250.12 ms | 2579.66 ms | 0 |
| **total** | 50 | 317462 | 1058 | 331.72 GiB | 9.50 Gbit/s | 47.13 ms | 2.90 ms | 219.75 ms | 1110.61 ms | 2579.66 ms | 0 |

**211.5 installs/s** (63454); the link allows 214.1, 8.92 Gbit/s of files; their metadata 423 requests/s; 0.0110 server CPU-seconds per install

| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1/cloud-utils, python-pyxattr-doc, libidn2-doc` | 12553 | 30.39 ms | 205.06 ms | 7.23 GiB |
| `bench1/dns-root-data, libsmbclient-dev, xkb-data` | 12601 | 36.57 ms | 215.20 ms | 9.21 GiB |
| `bench1/libxkbregistry-dev, zlib1g, zlib1g-dev` | 12856 | 59.27 ms | 242.32 ms | 15.68 GiB |
| `bench1/libmnl0, libsereal-decoder-perl, python-openstackclient-doc` | 12692 | 97.03 ms | 277.60 ms | 26.34 GiB |
| `bench1/libapache2-mod-auth-pgsql, ubuntu-mono, libwebkitgtk-6.0-4` | 12752 | 952.10 ms | 1521.47 ms | 273.27 GiB |

- 50 transfers were still in flight at the deadline and were cut there; the bytes they had read are counted, so the throughput is bytes over the duration exactly.

The mirror's own counters over the same window (spec §11.4):

- client requests by result: hit:317619
- response bytes by source: cache:331.82 GiB
- upstream requests by class: - (a run against a filled cache reaches no upstream)
- store: 50.61 MiB in 34 objects; disk free 86.39 GiB

| interface | rx | tx |
|---|---:|---:|
| ens2 | 0.08 Gbit/s | 9.74 Gbit/s |

| device | r/s | w/s | read MB/s | write MB/s | %util |
|---|---:|---:|---:|---:|---:|
| sda | 0 | 49 | 0.0 | 1.0 | 0 |
| sdb | 0 | 1 | 0.0 | 0.2 | 0 |

- server CPU (sar -u): 2.3 of 48 cores busy, user + system, mean over the capture

- **metadata**: the suite's InRelease, read whole from the store on every hit, and its Packages.gz by hash, sent from the store with sendfile: an update, half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.

> The HTTPS leg was skipped (HTTPS=0).

## /status after the run

```json
{
 "v": 1,
 "version": "fe0b518-dirty",
 "started_at": "2026-09-26T11:59:28.700537596Z",
 "uptime_seconds": 610.167462076,
 "index_ready": true,
 "low_disk": false,
 "downloads_in_flight": 0,
 "store": {
  "bytes": 53065029,
  "max_bytes": 0,
  "disk_free_bytes": 92756967424,
  "disk_total_bytes": 97828827136,
  "blobs": 0,
  "blob_bytes": 0,
  "blob_references": 0,
  "blob_saved_bytes": 0
 },
 "figures_at": "2026-09-26T12:09:28.700622238Z",
 "repos": [
  {
   "name": "apt",
   "format": "apt",
   "configured": true,
   "downloads_in_flight": 0,
   "upstreams": [
    {
     "name": "seed",
     "breaker_open": false
    }
   ],
   "bytes": 53065029,
   "objects": 34,
   "packages": 30,
   "day": {
    "client_requests": 2386599,
    "hits": 2386232,
    "misses": 367,
    "stale": 0,
    "not_found": 0,
    "passthrough": 0,
    "denied": 0,
    "errors": 0,
    "upstream_requests": 34,
    "upstream_errors": 0,
    "bytes_from_cache": 712423640254,
    "bytes_from_upstream": 558720946,
    "bytes_fetched": 53065029,
    "hit_ratio": 0.9998462246904486,
    "bytes_saved": 712423640254
   },
   "total": {
    "client_requests": 2386599,
    "hits": 2386232,
    "misses": 367,
    "stale": 0,
    "not_found": 0,
    "passthrough": 0,
    "denied": 0,
    "errors": 0,
    "upstream_requests": 34,
    "upstream_errors": 0,
    "bytes_from_cache": 712423640254,
    "bytes_from_upstream": 558720946,
    "bytes_fetched": 53065029,
    "hit_ratio": 0.9998462246904486,
    "bytes_saved": 712423640254
   },
   "top_packages": [
    {
     "name": "cold1-bench1-cloud-utils",
     "hits": 20
    },
    {
     "name": "cold1-bench1-dns-root-data",
     "hits": 20
    },
    {
     "name": "cold1-bench1-libapache2-mod-auth-pgsql",
     "hits": 20
    },
    {
     "name": "cold1-bench1-libidn2-doc",
     "hits": 20
    },
    {
     "name": "cold1-bench1-libmnl0",
     "hits": 20
    },
    {
     "name": "cold1-bench1-libsereal-decoder-perl",
     "hits": 20
    },
    {
     "name": "cold1-bench1-libsmbclient-dev",
     "hits": 20
    },
    {
     "name": "cold1-bench1-libwebkitgtk-6.0-4",
     "hits": 20
    },
    {
     "name": "cold1-bench1-libxkbregistry-dev",
     "hits": 20
    },
    {
     "name": "cold1-bench1-python-openstackclient-doc",
     "hits": 20
    }
   ],
   "hourly": [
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
     "h
```
