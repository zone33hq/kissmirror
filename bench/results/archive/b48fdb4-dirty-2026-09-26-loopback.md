# KissMirror loopback benchmark, loopback-20260926-141243

- version: `b48fdb4-dirty`, 2026-09-26
- machine: POP2-HC-48C-96G (48 cores, kernel 6.8.0-139-generic); mirror pinned to CPUs 0-15, load generator to 16-47
- 120s per measured run; scenarios: raw oci npm npm:overflow pypi pypi:overflow apt

Mirror and clients share one machine over loopback: no link caps these figures, and what bounds them is the software on the mirror's cores. They are the ceiling of one node, not a network figure; the two-machine records are the 10 GbE ones.

Large files (raw, oci blobs) over loopback move at memory speed: the mirror hands cached pages to the socket with sendfile and the only real cost is the client's copy, so their Gbit/s measure the machine's memory, not a network, and say only that no network card would find the mirror short. The figures that measure the mirror are its request rates where it does work per request (npm, pypi and apt metadata), with its CPU.

## raw

- mirror CPU: mean 13.5 cores, peak 15.4, of the 0-15 it is pinned to
- load generator CPU: mean 13.7 cores, peak 16.3

- mirror: `http://127.0.0.1:18080/bench/`, 200 clients, 120.0 s, mix 90:10 (small:large **by client**: 180 loop on small files, 20 on large)
| class | clients | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| small | 180 | 3306842 | 27557 | 12.61 GiB | 903.0 Mbit/s | 1.54 ms | 39.87 ms | 67.14 ms | 292.66 ms | 0 |
| large | 20 | 16902 | 141 | 8.26 TiB | 605.29 Gbit/s | 132.26 ms | 217.30 ms | 264.70 ms | 401.30 ms | 0 |
| **total** | 200 | 3323744 | 27698 | 8.27 TiB | 606.20 Gbit/s | 1.56 ms | 42.23 ms | 77.86 ms | 401.30 ms | 0 |
- **small**: the metadata figure — how many small files the mirror serves per second, and the latency of one, while the large clients hold the link busy. This is what a build farm's `simple/` traffic feels.
- **large**: the link figure — the throughput column is what the large clients pulled through the cache; that is the number HA design §8 reads against the 10 GbE target. Its latency is the time of a whole file.
- **total**: the two added together. Its throughput is dominated by the large clients and its p50 by the small ones; neither class is diluted by the other, because the classes never share a client.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="bench",format="raw",result="hit"}` | 3323813 |
| `kissmirror_client_response_bytes_total{repo="bench",source="cache"}` | 9092481380352 |

## oci

- mirror CPU: mean 13.3 cores, peak 15.8, of the 0-15 it is pinned to
- load generator CPU: mean 17.2 cores, peak 21.4

| pulls | failed | pull p50 | pull p95 | pull max | wall | to the clients | from the registry |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 100 | 0 | 168.56 ms | 3882.03 ms | 3925.03 ms | 5.1 s | 37.14 GiB (7757.4 MB/s) | 1.86 GiB (387.9 MB/s) |
Upstream fetches per blob (34 blobs): 1 GET × 34 blobs — every blob once, however many clients asked
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="bench",format="oci",result="hit"}` | 174 |
| `kissmirror_client_requests_total{repo="bench",format="oci",result="miss"}` | 706 |
| `kissmirror_client_response_bytes_total{repo="bench",source="cache"}` | 18031128 |
| `kissmirror_client_response_bytes_total{repo="bench",source="upstream"}` | 39858441012 |
| `kissmirror_download_readers_coalesced_total{repo="bench"}` | 662 |
| `kissmirror_upstream_bytes_total{repo="bench",upstream="seed"}` | 1993823607 |
| `kissmirror_upstream_requests_total{repo="bench",upstream="seed",code_class="2xx"}` | 44 |
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| manifest | 56639 | 472 | 44.68 MiB | 0.4 MB/s (3.1 Mbit/s) | 8.81 ms | 33.62 ms | 78.48 ms | 142.59 ms | 0 |
| blob | 193107 | 1609 | 10.32 TiB | 94525.3 MB/s (756.20 Gbit/s) | 13.64 ms | 103.35 ms | 656.95 ms | 1041.05 ms | 0 |
| **total** | 249746 | 2081 | 10.32 TiB | 94525.7 MB/s (756.21 Gbit/s) | 12.23 ms | 88.24 ms | 632.65 ms | 1041.05 ms | 0 |
**237.0 pull-equivalents/s** (blob bytes per second over the mean pull of the set, 380.29 MiB)
- whole pulls: 235.6 pulls/s (28275 in 120.0 s)
| image | pulls | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `warm/alpine-1` | 5579 | 48.29 ms | 104.25 ms | 18.87 GiB |
| `warm/nginx-1` | 5676 | 83.97 ms | 150.59 ms | 382.77 GiB |
| `warm/python-slim-1` | 5654 | 67.02 ms | 130.12 ms | 227.77 GiB |
| `warm/node-1` | 5692 | 168.56 ms | 246.65 ms | 2.12 TiB |
| `warm/cuda-runtime-1` | 5674 | 687.89 ms | 842.37 ms | 7.59 TiB |
- **manifest**: every request for a tag, an index or a platform's manifest — the metadata of a pull, and what a runner waits on before the first layer.
- **blob**: every config and layer; its throughput is what the link carried to the runners, and its latency is the time of one whole blob, from a few hundred bytes to the heavy image's layers.
- **pull-equivalents/s**: the blob throughput in pulls of the set's mean size — the figure that does not depend on the duration; **pulls/s** counts whole pulls, every request answered from the cache, and favours the small images when the heavy ones cannot finish in the window.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="bench",format="oci",result="hit"}` | 249811 |
| `kissmirror_client_response_bytes_total{repo="bench",source="cache"}` | 11342251041064 |

## npm

- mirror CPU: mean 15.4 cores, peak 15.8, of the 0-15 it is pinned to
- load generator CPU: mean 17.9 cores, peak 18.4

[1;34m[bench][0m seeding the fit working set of profiles/npm.json, then installing every package through the mirror
| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 240 | 0 | 56.37 ms | 936.97 ms | 978.74 ms | 2.0 s | 2.01 GiB (1065.1 MB/s) | 102.93 MiB (53.2 MB/s) |
Upstream fetches per path (24 paths): 1 GET × 24 paths — every path once, however many clients asked
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="npm",format="npm",result="hit"}` | 25 |
| `kissmirror_client_requests_total{repo="npm",format="npm",result="miss"}` | 455 |
| `kissmirror_client_response_bytes_total{repo="npm",source="cache"}` | 8236582 |
| `kissmirror_client_response_bytes_total{repo="npm",source="upstream"}` | 2151850158 |
| `kissmirror_download_readers_coalesced_total{repo="npm"}` | 431 |
| `kissmirror_upstream_bytes_total{repo="npm",upstream="seed"}` | 107931525 |
| `kissmirror_upstream_requests_total{repo="npm",upstream="seed",code_class="2xx"}` | 24 |
- working set of 12 documents, 46.43 MiB, against the npm render cache of 256 documents and 128.00 MiB: inside the render cache
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 153110 | 1276 | 576.39 GiB | 5156.8 MB/s (41.25 Gbit/s) | 21.38 ms | 158.46 ms | 194.50 ms | 282.00 ms | 0 |
**1276 metadata requests/s** (p99 194.50 ms): the metadata figure, with no file on the link (153110 passes over an install's metadata in 120.0 s)
| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-lodash` | 12666 | 14.75 ms | 26.45 ms | 833.11 MiB |
| `bench1-express` | 12561 | 15.81 ms | 27.94 ms | 3.97 GiB |
| `bench1-chalk` | 12848 | 14.52 ms | 26.11 ms | 595.87 MiB |
| `bench1-react` | 12630 | 28.81 ms | 45.87 ms | 34.22 GiB |
| `bench1-webpack` | 12827 | 24.05 ms | 39.83 ms | 24.73 GiB |
| `bench1-eslint` | 12876 | 20.14 ms | 35.26 ms | 14.34 GiB |
| `@bench1-types/node` | 12928 | 25.68 ms | 41.24 ms | 27.88 GiB |
| `bench1-typescript` | 12887 | 72.24 ms | 97.75 ms | 104.26 GiB |
| `bench1-next` | 12653 | 182.35 ms | 222.59 ms | 301.35 GiB |
| `bench1-aws-sdk` | 12806 | 35.73 ms | 55.50 ms | 44.86 GiB |
| `@bench1-babel/core` | 12714 | 16.14 ms | 28.72 ms | 5.03 GiB |
| `@bench1-angular/core` | 12714 | 20.57 ms | 35.06 ms | 14.33 GiB |
- **metadata**: the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) with every dist.tarball pointed at the mirror; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="npm",format="npm",result="hit"}` | 153157 |
| `kissmirror_client_response_bytes_total{repo="npm",source="cache"}` | 618890167217 |
- working set of 12 documents, 46.43 MiB, against the npm render cache of 256 documents and 128.00 MiB: inside the render cache
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 138764 | 1156 | 524.04 GiB | 4689.0 MB/s (37.51 Gbit/s) | 17.75 ms | 105.71 ms | 140.71 ms | 217.60 ms | 0 |
| file | 138754 | 1156 | 638.61 GiB | 5714.2 MB/s (45.71 Gbit/s) | 9.42 ms | 35.13 ms | 56.03 ms | 130.17 ms | 0 |
| **total** | 277518 | 2313 | 1.14 TiB | 10403.2 MB/s (83.23 Gbit/s) | 13.15 ms | 69.41 ms | 128.38 ms | 217.60 ms | 0 |
**1156.3 installs/s** (138754 in 120.0 s) and 5714.2 MB/s of files (45.71 Gbit/s); their metadata 1156 requests/s (p99 140.71 ms), which the files bound where they fill the link: the metadata figure is the metadata-only run's
| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-lodash` | 11429 | 25.06 ms | 58.57 ms | 4.09 GiB |
| `bench1-express` | 11365 | 24.71 ms | 57.01 ms | 3.83 GiB |
| `bench1-chalk` | 11619 | 24.54 ms | 57.58 ms | 720.46 MiB |
| `bench1-react` | 11501 | 36.65 ms | 69.48 ms | 31.44 GiB |
| `bench1-webpack` | 11553 | 32.46 ms | 65.84 ms | 48.35 GiB |
| `bench1-eslint` | 11717 | 27.60 ms | 61.10 ms | 19.91 GiB |
| `@bench1-types/node` | 11761 | 34.00 ms | 66.19 ms | 30.53 GiB |
| `bench1-typescript` | 11720 | 65.22 ms | 100.68 ms | 98.83 GiB |
| `bench1-next` | 11518 | 151.82 ms | 198.88 ms | 722.15 GiB |
| `bench1-aws-sdk` | 11612 | 43.13 ms | 76.73 ms | 168.21 GiB |
| `@bench1-babel/core` | 11509 | 24.93 ms | 57.73 ms | 4.99 GiB |
| `@bench1-angular/core` | 11450 | 28.40 ms | 61.20 ms | 29.61 GiB |
- **metadata**: the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) with every dist.tarball pointed at the mirror; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="npm",format="npm",result="hit"}` | 277563 |
| `kissmirror_client_response_bytes_total{repo="npm",source="cache"}` | 1248385068894 |

## npm:overflow

- mirror CPU: mean 10.5 cores, peak 11.6, of the 0-15 it is pinned to
- load generator CPU: mean 7.7 cores, peak 8.8

[1;34m[bench][0m seeding the overflow working set of profiles/npm.json, then installing every package through the mirror
| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 240 | 0 | 56.37 ms | 1032.20 ms | 1032.20 ms | 2.1 s | 2.01 GiB (1033.8 MB/s) | 102.93 MiB (51.7 MB/s) |
Upstream fetches per path (24 paths): 1 GET × 24 paths — every path once, however many clients asked
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="npm",format="npm",result="hit"}` | 39 |
| `kissmirror_client_requests_total{repo="npm",format="npm",result="miss"}` | 441 |
| `kissmirror_client_response_bytes_total{repo="npm",source="cache"}` | 9311695 |
| `kissmirror_client_response_bytes_total{repo="npm",source="upstream"}` | 2150775045 |
| `kissmirror_download_readers_coalesced_total{repo="npm"}` | 417 |
| `kissmirror_upstream_bytes_total{repo="npm",upstream="seed"}` | 107931525 |
| `kissmirror_upstream_requests_total{repo="npm",upstream="seed",code_class="2xx"}` | 24 |
- working set of 72 documents, 278.56 MiB, against the npm render cache of 256 documents and 128.00 MiB: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 69241 | 577 | 259.53 GiB | 2322.1 MB/s (18.58 Gbit/s) | 8.78 ms | 368.34 ms | 595.65 ms | 816.08 ms | 0 |
**577 metadata requests/s** (p99 595.65 ms): the metadata figure, with no file on the link (69241 passes over an install's metadata in 120.0 s)
| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `lodash` × 6 | 5662 | 1.43 ms | 4.86 ms | 372.42 MiB |
| `express` × 6 | 5690 | 3.32 ms | 8.77 ms | 1.80 GiB |
| `chalk` × 6 | 5809 | 1.20 ms | 4.17 ms | 269.41 MiB |
| `react` × 6 | 5741 | 104.16 ms | 338.44 ms | 15.55 GiB |
| `webpack` × 6 | 5906 | 90.52 ms | 320.63 ms | 11.39 GiB |
| `eslint` × 6 | 5770 | 85.66 ms | 307.76 ms | 6.43 GiB |
| `@types/node` × 6 | 5773 | 99.98 ms | 324.63 ms | 12.45 GiB |
| `typescript` × 6 | 5712 | 149.62 ms | 423.19 ms | 46.20 GiB |
| `next` × 6 | 5702 | 308.03 ms | 673.90 ms | 135.76 GiB |
| `aws-sdk` × 6 | 5829 | 107.50 ms | 345.92 ms | 20.42 GiB |
| `@babel/core` × 6 | 5770 | 3.74 ms | 9.97 ms | 2.28 GiB |
| `@angular/core` × 6 | 5877 | 84.29 ms | 308.06 ms | 6.63 GiB |
- **metadata**: the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) with every dist.tarball pointed at the mirror; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="npm",format="npm",result="hit"}` | 69244 |
| `kissmirror_client_response_bytes_total{repo="npm",source="cache"}` | 278670788818 |
- working set of 72 documents, 278.56 MiB, against the npm render cache of 256 documents and 128.00 MiB: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 67109 | 559 | 251.63 GiB | 2251.5 MB/s (18.01 Gbit/s) | 8.65 ms | 369.74 ms | 601.09 ms | 815.05 ms | 0 |
| file | 67109 | 559 | 308.17 GiB | 2757.4 MB/s (22.06 Gbit/s) | 0.44 ms | 7.40 ms | 12.90 ms | 73.60 ms | 0 |
| **total** | 134218 | 1118 | 559.80 GiB | 5009.0 MB/s (40.07 Gbit/s) | 1.62 ms | 295.47 ms | 508.11 ms | 815.05 ms | 0 |
**559.2 installs/s** (67109 in 120.0 s) and 2757.4 MB/s of files (22.06 Gbit/s); their metadata 559 requests/s (p99 601.09 ms), which the files bound where they fill the link: the metadata figure is the metadata-only run's
| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `lodash` × 6 | 5500 | 1.89 ms | 5.19 ms | 1.97 GiB |
| `express` × 6 | 5499 | 3.81 ms | 9.99 ms | 1.86 GiB |
| `chalk` × 6 | 5628 | 1.60 ms | 5.06 ms | 348.98 MiB |
| `react` × 6 | 5591 | 103.62 ms | 340.49 ms | 15.28 GiB |
| `webpack` × 6 | 5726 | 91.47 ms | 321.78 ms | 23.96 GiB |
| `eslint` × 6 | 5586 | 88.08 ms | 308.20 ms | 9.49 GiB |
| `@types/node` × 6 | 5585 | 97.01 ms | 328.04 ms | 14.50 GiB |
| `typescript` × 6 | 5516 | 158.04 ms | 426.62 ms | 46.51 GiB |
| `next` × 6 | 5533 | 319.28 ms | 691.08 ms | 346.88 GiB |
| `aws-sdk` × 6 | 5648 | 113.62 ms | 349.60 ms | 81.81 GiB |
| `@babel/core` × 6 | 5581 | 4.20 ms | 10.82 ms | 2.42 GiB |
| `@angular/core` × 6 | 5716 | 89.68 ms | 315.12 ms | 14.78 GiB |
- **metadata**: the abbreviated packument, rendered from the render cache (and rendered again, from the stored document, beyond it) with every dist.tarball pointed at the mirror; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="npm",format="npm",result="hit"}` | 134242 |
| `kissmirror_client_response_bytes_total{repo="npm",source="cache"}` | 601078913390 |

## pypi

- mirror CPU: mean 12.4 cores, peak 15.8, of the 0-15 it is pinned to
- load generator CPU: mean 25.6 cores, peak 31.5

[1;34m[bench][0m seeding the fit working set of profiles/pypi.json, then installing every package through the mirror
| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 200 | 0 | 502.38 ms | 1063.53 ms | 1083.17 ms | 4.9 s | 11.65 GiB (2554.4 MB/s) | 595.89 MiB (127.6 MB/s) |
Upstream fetches per path (30 paths): 1 GET × 30 paths — every path once, however many clients asked
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"}` | 194 |
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="miss"}` | 406 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="cache"}` | 488212371 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="upstream"}` | 12022201649 |
| `kissmirror_download_readers_coalesced_total{repo="pypi"}` | 376 |
| `kissmirror_upstream_bytes_total{repo="pypi",upstream="seed"}` | 624833072 |
| `kissmirror_upstream_requests_total{repo="pypi",upstream="seed",code_class="2xx"}` | 30 |
- working set of 10 projects, 12.86 MiB, against the pypi render cache of 256 projects: inside the render cache
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 2203217 | 18359 | 1.37 TiB | 12516.2 MB/s (100.13 Gbit/s) | 0.92 ms | 4.11 ms | 6.30 ms | 52.12 ms | 0 |
**18359 metadata requests/s** (p99 6.30 ms): the metadata figure, with no file on the link (1101591 passes over an install's metadata in 120.0 s)
| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-requests` | 110072 | 2.24 ms | 5.58 ms | 13.79 GiB |
| `bench1-urllib3` | 110092 | 2.19 ms | 5.53 ms | 11.90 GiB |
| `bench1-certifi` | 110218 | 2.12 ms | 5.49 ms | 8.38 GiB |
| `bench1-numpy` | 109717 | 10.53 ms | 14.99 ms | 294.91 GiB |
| `bench1-pandas` | 110757 | 7.01 ms | 10.93 ms | 174.77 GiB |
| `bench1-django` | 110415 | 2.87 ms | 6.26 ms | 44.84 GiB |
| `bench1-boto3` | 110118 | 6.58 ms | 10.40 ms | 237.63 GiB |
| `bench1-botocore` | 109763 | 7.31 ms | 11.17 ms | 278.26 GiB |
| `bench1-cryptography` | 110113 | 9.76 ms | 14.03 ms | 267.85 GiB |
| `bench1-torch` | 110326 | 3.87 ms | 7.35 ms | 66.57 GiB |
- **metadata**: the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), and the wheel's .metadata, sent from the store with sendfile: half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"}` | 2203234 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="cache"}` | 1502067649027 |
- working set of 10 projects, 12.86 MiB, against the pypi render cache of 256 projects: inside the render cache
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 301717 | 2514 | 191.92 GiB | 1717.2 MB/s (13.74 Gbit/s) | 2.77 ms | 13.37 ms | 21.34 ms | 70.00 ms | 0 |
| file | 150820 | 1257 | 8.36 TiB | 76630.9 MB/s (613.05 Gbit/s) | 6.31 ms | 222.32 ms | 263.60 ms | 348.25 ms | 0 |
| **total** | 452537 | 3771 | 8.55 TiB | 78348.0 MB/s (626.78 Gbit/s) | 3.64 ms | 20.59 ms | 239.03 ms | 348.25 ms | 0 |
**1256.8 installs/s** (150820 in 120.0 s) and 76630.9 MB/s of files (613.05 Gbit/s); their metadata 2514 requests/s (p99 21.34 ms), which the files bound where they fill the link: the metadata figure is the metadata-only run's
| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1-requests` | 14936 | 12.21 ms | 29.41 ms | 2.89 GiB |
| `bench1-urllib3` | 14892 | 12.18 ms | 28.91 ms | 3.49 GiB |
| `bench1-certifi` | 15108 | 12.22 ms | 29.26 ms | 3.08 GiB |
| `bench1-numpy` | 15045 | 28.16 ms | 45.76 ms | 274.69 GiB |
| `bench1-pandas` | 15266 | 21.57 ms | 38.71 ms | 177.47 GiB |
| `bench1-django` | 15303 | 16.27 ms | 32.56 ms | 126.21 GiB |
| `bench1-boto3` | 15191 | 16.84 ms | 33.47 ms | 34.77 GiB |
| `bench1-botocore` | 14974 | 24.09 ms | 41.91 ms | 260.24 GiB |
| `bench1-cryptography` | 15093 | 22.08 ms | 39.44 ms | 103.80 GiB |
| `bench1-torch` | 15012 | 232.92 ms | 281.87 ms | 7.59 TiB |
- **metadata**: the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), and the wheel's .metadata, sent from the store with sendfile: half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"}` | 452579 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="cache"}` | 9402299157486 |

## pypi:overflow

- mirror CPU: mean 13.6 cores, peak 15.5, of the 0-15 it is pinned to
- load generator CPU: mean 1.6 cores, peak 3.0

[1;34m[bench][0m seeding the overflow working set of profiles/pypi.json, then installing every package through the mirror
| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 200 | 0 | 399.05 ms | 1170.81 ms | 1170.81 ms | 4.6 s | 11.65 GiB (2743.6 MB/s) | 595.89 MiB (137.0 MB/s) |
Upstream fetches per path (30 paths): 1 GET × 30 paths — every path once, however many clients asked
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"}` | 155 |
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="miss"}` | 445 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="cache"}` | 246954495 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="upstream"}` | 12263459525 |
| `kissmirror_download_readers_coalesced_total{repo="pypi"}` | 415 |
| `kissmirror_upstream_bytes_total{repo="pypi",upstream="seed"}` | 624833072 |
| `kissmirror_upstream_requests_total{repo="pypi",upstream="seed",code_class="2xx"}` | 30 |
- working set of 520 projects, 669.77 MiB, against the pypi render cache of 256 projects: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 59870 | 499 | 38.03 GiB | 340.3 MB/s (2.72 Gbit/s) | 22.29 ms | 606.93 ms | 744.67 ms | 1011.46 ms | 0 |
**499 metadata requests/s** (p99 744.67 ms): the metadata figure, with no file on the link (29931 passes over an install's metadata in 120.0 s)
| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `requests` × 52 | 3002 | 55.33 ms | 108.92 ms | 385.71 MiB |
| `urllib3` × 52 | 2932 | 52.66 ms | 105.60 ms | 325.01 MiB |
| `certifi` × 52 | 3055 | 49.32 ms | 97.22 ms | 238.06 MiB |
| `numpy` × 52 | 2914 | 380.39 ms | 795.81 ms | 7.84 GiB |
| `pandas` × 52 | 3041 | 227.58 ms | 488.30 ms | 4.81 GiB |
| `django` × 52 | 2958 | 91.97 ms | 194.26 ms | 1.20 GiB |
| `boto3` × 52 | 3049 | 320.23 ms | 690.35 ms | 6.59 GiB |
| `botocore` × 52 | 2968 | 380.41 ms | 793.07 ms | 7.54 GiB |
| `cryptography` × 52 | 2997 | 340.84 ms | 708.34 ms | 7.30 GiB |
| `torch` × 52 | 3015 | 105.13 ms | 228.94 ms | 1.82 GiB |
- **metadata**: the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), and the wheel's .metadata, sent from the store with sendfile: half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"}` | 59884 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="cache"}` | 40835960323 |
- working set of 520 projects, 669.77 MiB, against the pypi render cache of 256 projects: beyond it: a metadata hit that finds no rendered copy re-reads the stored document and renders it again
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 50963 | 425 | 32.15 GiB | 287.7 MB/s (2.30 Gbit/s) | 17.22 ms | 578.08 ms | 685.53 ms | 934.41 ms | 0 |
| file | 25471 | 212 | 1.43 TiB | 13079.7 MB/s (104.64 Gbit/s) | 17.96 ms | 348.20 ms | 434.91 ms | 612.29 ms | 0 |
| **total** | 76434 | 637 | 1.46 TiB | 13367.4 MB/s (106.94 Gbit/s) | 17.49 ms | 530.22 ms | 664.12 ms | 934.41 ms | 0 |
**212.3 installs/s** (25471 in 120.0 s) and 13079.7 MB/s of files (104.64 Gbit/s); their metadata 425 requests/s (p99 685.53 ms), which the files bound where they fill the link: the metadata figure is the metadata-only run's
| profile entry (every copy) | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `requests` × 52 | 2587 | 61.74 ms | 111.12 ms | 512.57 MiB |
| `urllib3` × 52 | 2451 | 59.61 ms | 108.05 ms | 588.93 MiB |
| `certifi` × 52 | 2665 | 56.00 ms | 97.48 ms | 555.82 MiB |
| `numpy` × 52 | 2480 | 378.67 ms | 767.12 ms | 45.30 GiB |
| `pandas` × 52 | 2579 | 228.58 ms | 469.24 ms | 29.99 GiB |
| `django` × 52 | 2563 | 100.30 ms | 188.77 ms | 21.14 GiB |
| `boto3` × 52 | 2557 | 323.48 ms | 656.93 ms | 5.86 GiB |
| `botocore` × 52 | 2459 | 379.58 ms | 760.36 ms | 42.75 GiB |
| `cryptography` × 52 | 2561 | 332.62 ms | 680.55 ms | 17.62 GiB |
| `torch` × 52 | 2569 | 439.57 ms | 613.10 ms | 1.30 TiB |
- **metadata**: the project page (PEP 691 JSON), rendered from the render cache (parsed and rendered again beyond it), and the wheel's .metadata, sent from the store with sendfile: half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="pypi",format="pypi",result="hit"}` | 76456 |
| `kissmirror_client_response_bytes_total{repo="pypi",source="cache"}` | 1603474895583 |

## apt

- mirror CPU: mean 11.2 cores, peak 11.9, of the 0-15 it is pinned to
- load generator CPU: mean 12.1 cores, peak 12.7

[1;34m[bench][0m seeding the fit working set of profiles/apt.json, then installing every package through the mirror
| installs | failed | install p50 | install p95 | install max | wall | to the clients | from the upstream |
|---:|---:|---:|---:|---:|---:|---:|---:|
| 340 | 0 | 8.63 ms | 47.92 ms | 49.17 ms | 0.3 s | 1.57 GiB (6251.2 MB/s) | 47.07 MiB (183.3 MB/s) |
Upstream fetches per path (53 paths): 1 GET × 53 paths — every path once, however many clients asked
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="apt",format="apt",result="hit"}` | 680 |
| `kissmirror_client_requests_total{repo="apt",format="apt",result="miss"}` | 1060 |
| `kissmirror_client_response_bytes_total{repo="apt",source="cache"}` | 696540660 |
| `kissmirror_client_response_bytes_total{repo="apt",source="upstream"}` | 987225660 |
| `kissmirror_download_readers_coalesced_total{repo="apt"}` | 1007 |
| `kissmirror_upstream_bytes_total{repo="apt",upstream="seed"}` | 49361283 |
| `kissmirror_upstream_requests_total{repo="apt",upstream="seed",code_class="2xx"}` | 53 |
- the apt format has no render cache: its metadata hits are served from the store
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 1290244 | 10752 | 1.21 TiB | 11121.2 MB/s (88.97 Gbit/s) | 2.76 ms | 11.47 ms | 16.50 ms | 42.08 ms | 0 |
**10752 metadata requests/s** (p99 16.50 ms): the metadata figure, with no file on the link (645109 passes over an install's metadata in 120.0 s)
| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1/cloud-utils, librte-mbuf24, ibus-mozc` | 37965 | 9.33 ms | 18.50 ms | 73.15 GiB |
| `bench1/language-pack-it, python-pyxattr-doc, python3-neutron-lib` | 37661 | 9.29 ms | 18.44 ms | 72.56 GiB |
| `bench1/language-pack-gnome-mk, linux-azure-cloud-tools-6.8.0-1007, libidn2-doc` | 37851 | 9.30 ms | 18.35 ms | 72.93 GiB |
| `bench1/libwhoopsie-preferences-dev, ruby-ethon, python3-designate` | 37919 | 9.26 ms | 18.21 ms | 73.06 GiB |
| `bench1/dns-root-data, libsmbclient-dev, libcups2-dev` | 37908 | 9.30 ms | 18.38 ms | 73.03 GiB |
| `bench1/libteam-dev, libnetfilter-conntrack3, xkb-data` | 37841 | 9.32 ms | 18.34 ms | 72.91 GiB |
| `bench1/libemail-date-format-perl, bubblewrap, ovn-doc` | 37752 | 9.29 ms | 18.49 ms | 72.74 GiB |
| `bench1/libxkbregistry-dev, python3-arrow, hunspell-ar` | 38045 | 9.29 ms | 18.42 ms | 73.30 GiB |
| `bench1/lockfile-progs, zlib1g, libvirt-daemon-driver-qemu` | 38273 | 9.28 ms | 18.30 ms | 73.74 GiB |
| `bench1/linux-tools-virtual-hwe-24.04-edge, hyphen-is, zlib1g-dev` | 38313 | 9.27 ms | 18.36 ms | 73.82 GiB |
| `bench1/libcolord-gtk-headers, libgexiv2-2, sphinx-rtd-theme-common` | 37852 | 9.33 ms | 18.53 ms | 72.93 GiB |
| `bench1/libmnl0, nvme-stas, language-pack-gnome-be-base` | 38043 | 9.31 ms | 18.46 ms | 73.30 GiB |
| `bench1/libfile-sharedir-perl, libsereal-decoder-perl, python-openstackclient-doc` | 37846 | 9.32 ms | 18.34 ms | 72.92 GiB |
| `bench1/librte-telemetry24, libavahi-core-dev, sphinx-doc` | 37853 | 9.26 ms | 18.34 ms | 72.93 GiB |
| `bench1/libapache2-mod-auth-pgsql, cdrkit-doc, linux-headers-6.8.0-1005-ibm` | 37894 | 9.32 ms | 18.42 ms | 73.01 GiB |
| `bench1/grub-legacy-ec2, ubuntu-mono, john-data` | 38133 | 9.25 ms | 18.11 ms | 73.47 GiB |
| `bench1/python3-netplan, python3-oslo.vmware, libwebkitgtk-6.0-4` | 37960 | 9.34 ms | 18.43 ms | 73.14 GiB |
- **metadata**: the suite's InRelease, read whole from the store on every hit, and its Packages.gz by hash, sent from the store with sendfile: an update, half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="apt",format="apt",result="hit"}` | 1290379 |
| `kissmirror_client_response_bytes_total{repo="apt",source="cache"}` | 1334671789727 |
- the apt format has no render cache: its metadata hits are served from the store
| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| metadata | 888922 | 7408 | 856.31 GiB | 7662.1 MB/s (61.30 Gbit/s) | 1.98 ms | 9.84 ms | 14.45 ms | 37.38 ms | 0 |
| file | 1333316 | 11111 | 1.12 TiB | 10296.6 MB/s (82.37 Gbit/s) | 0.79 ms | 6.88 ms | 10.86 ms | 33.52 ms | 0 |
| **total** | 2222238 | 18518 | 1.96 TiB | 17958.7 MB/s (143.67 Gbit/s) | 1.21 ms | 8.35 ms | 12.77 ms | 37.38 ms | 0 |
**3703.5 installs/s** (444431 in 120.0 s) and 10296.6 MB/s of files (82.37 Gbit/s); their metadata 7408 requests/s (p99 14.45 ms), which the files bound where they fill the link: the metadata figure is the metadata-only run's
| package | installs | mean | p95 | bytes |
|---|---:|---:|---:|---:|
| `bench1/cloud-utils, librte-mbuf24, ibus-mozc` | 26264 | 12.73 ms | 23.38 ms | 55.91 GiB |
| `bench1/language-pack-it, python-pyxattr-doc, python3-neutron-lib` | 25929 | 12.85 ms | 23.51 ms | 55.87 GiB |
| `bench1/language-pack-gnome-mk, linux-azure-cloud-tools-6.8.0-1007, libidn2-doc` | 26117 | 12.83 ms | 23.48 ms | 57.08 GiB |
| `bench1/libwhoopsie-preferences-dev, ruby-ethon, python3-designate` | 26256 | 12.87 ms | 23.51 ms | 58.41 GiB |
| `bench1/dns-root-data, libsmbclient-dev, libcups2-dev` | 25990 | 12.86 ms | 23.41 ms | 59.01 GiB |
| `bench1/libteam-dev, libnetfilter-conntrack3, xkb-data` | 25996 | 12.96 ms | 23.69 ms | 60.88 GiB |
| `bench1/libemail-date-format-perl, bubblewrap, ovn-doc` | 26159 | 13.06 ms | 23.72 ms | 63.86 GiB |
| `bench1/libxkbregistry-dev, python3-arrow, hunspell-ar` | 26277 | 13.01 ms | 23.70 ms | 67.36 GiB |
| `bench1/lockfile-progs, zlib1g, libvirt-daemon-driver-qemu` | 26377 | 13.12 ms | 23.91 ms | 70.75 GiB |
| `bench1/linux-tools-virtual-hwe-24.04-edge, hyphen-is, zlib1g-dev` | 26367 | 13.10 ms | 23.54 ms | 74.71 GiB |
| `bench1/libcolord-gtk-headers, libgexiv2-2, sphinx-rtd-theme-common` | 26106 | 13.14 ms | 23.75 ms | 77.09 GiB |
| `bench1/libmnl0, nvme-stas, language-pack-gnome-be-base` | 26152 | 13.28 ms | 23.91 ms | 84.10 GiB |
| `bench1/libfile-sharedir-perl, libsereal-decoder-perl, python-openstackclient-doc` | 26063 | 13.47 ms | 24.03 ms | 95.98 GiB |
| `bench1/librte-telemetry24, libavahi-core-dev, sphinx-doc` | 26038 | 13.45 ms | 23.96 ms | 110.54 GiB |
| `bench1/libapache2-mod-auth-pgsql, cdrkit-doc, linux-headers-6.8.0-1005-ibm` | 26039 | 13.75 ms | 24.48 ms | 137.37 GiB |
| `bench1/grub-legacy-ec2, ubuntu-mono, john-data` | 26235 | 15.15 ms | 25.83 ms | 278.07 GiB |
| `bench1/python3-netplan, python3-oslo.vmware, libwebkitgtk-6.0-4` | 26066 | 17.84 ms | 28.56 ms | 600.07 GiB |
- **metadata**: the suite's InRelease, read whole from the store on every hit, and its Packages.gz by hash, sent from the store with sendfile: an update, half the requests each; its requests/s and latency, from the metadata-only run, are the figure these scenarios exist for.
- **file**: every tarball, wheel or package file; its throughput is what the link carried.
- **installs/s**: whole installs, every request answered from the cache.
| series | delta |
|---|---:|
| `kissmirror_client_requests_total{repo="apt",format="apt",result="hit"}` | 2222373 |
| `kissmirror_client_response_bytes_total{repo="apt",source="cache"}` | 2155179181554 |

