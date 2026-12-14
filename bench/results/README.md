# Recorded benchmark figures

## Run it yourself first

    make bench                     # raw files; SCENARIO=oci, npm, pypi, apt or tunnel

`make bench` is the reproducible one: the real binary on loopback, its
upstream and the load generator (`test/bench/loadgen`) on the same machine,
30 seconds, a table on standard output and nothing else to set up. It
measures your machine, not a network, and is the way to check a figure
below or a change of your own. `test/bench/local.sh` lists its tunables. The
cloud runs (`bench/scaleway/`, `make bench-cloud`) are what this directory
records per release; they need a Scaleway account.

These are KissMirror's figures alone. There is no comparative benchmark
against Nexus, Artifactory or any other product, and none is claimed.

## The records

One file per measured release: `<version>-<date>.md`, for example
`v0.2.0-2026-10-14.md`. Spec §13.1: *"throughput is recorded per release, so
that a regression is noticed."* This directory is the record; a regression is
read by comparing two files of it.

No release has been measured yet. `archive/` holds the runs made while the
code was being written: every one of them was measured on a development
tree with uncommitted changes (`-dirty` in its name), so they are kept for
history and are not release figures. `79367a5-2026-12-07-tunnel.md` is a
local run of the tunnel scenario on a laptop, recorded by hand.

An oci record (`SCENARIO=oci`, bench OCI spec) is `<version>-<date>-oci.md`:
container-image pulls, not files. Its rows are `manifest` and `blob` plus pulls
per second, and a cold section with the upstream fetches per blob; it is never
compared with a raw record.

A package-format record (`SCENARIO=npm`, `pypi` or `apt`, bench packages spec)
is `<version>-<date>-<format>.md`, and `<version>-<date>-<format>-overflow.md`
for a working set twice the format's render cache. Its rows are `metadata` and
`file`; its headline is **metadata requests per second and their p99** from
the metadata-only run of each leg (the installs' metadata requests, no file),
then installs per second and the file throughput from whole installs, which
the link bounds on the cloud (the record says *link-bound* where a figure is
within a tenth of what the link allows) — on the cloud the metadata-only
figure is link-bound too, and the fit/overflow comparison is the server's
CPU-seconds per 1000 metadata requests, which the record prints per run; it
states its working set against
the render cache (`inside the render cache` or `beyond it`), and has a cold
section with the upstream fetches per path. Compare a record only with
the same format and working set; the fit and overflow records of one release
read together are the render-cache cliff, if there is one.

A tunnel record (`SCENARIO=tunnel`, tunnel spec §14) is `<version>-<date>-tunnel.md`:
what a tunnel repo adds to a direct connection to an echo origin, at 1 and at
1,000 concurrent connections: throughput in MB/s each way and the connect
latency (p50, p99) each way, whose difference is the added latency. The
local record is written by hand from `make bench SCENARIO=tunnel`'s table and
says it is a loopback run; it is never compared with another scenario's.

## How a file gets here

    RECORD=1 bench/scaleway/run.sh all      # or: RECORD=1 make bench-cloud

`run.sh report` writes `out/run-<timestamp>/results.md` and, with `RECORD=1`,
copies it to `bench/results/<version>-<date>.md`. The version is
`git describe --tags --always --dirty` at the time of the run, so a recorded
figure names the exact commit it measured — and a file whose name carries
`-dirty` was measured on an uncommitted tree and should not be published as a
release figure.

The file is `report.py`'s output, unedited. Notes belong under a heading of
their own at the end, not inside the tables: the tables are generated, and a
re-render (`run.sh report out/run-<ts>`) must produce the same file.

## What a record must carry

`report.py` prints all of it; this is what a reader of the record needs, and
what a hand-written record (a bare-metal run, another provider) must also
carry:

- **The version** measured, and what the binary reports as its own version.
- **The machines**: the instance types of the server and the client, the
  server's core count and its link bandwidth in Gbit/s. A figure without the
  link is not a figure: "3 GB/s" means one thing on 10 GbE and another on 25.
- **The load**: number of clients, duration, the small/large mix, and the tree
  (how many files of each size). The mix is a share of the **clients**: 90:10
  with 200 clients is 180 clients looping on small files and 20 on large ones,
  for the whole run. A record must say how many clients each class had, because
  that is what makes its row readable.
- **What each row means**: *small* is metadata service under load — small files
  per second and the latency of one while the link is busy; *large* is the link
  — the throughput the large clients pulled through the cache, which is the
  figure the reference node's 10 GbE target is read against; *total* is their sum
  (its throughput is the large clients', its p50 the small clients').
- **Both legs**: plain HTTP and HTTPS. §13.2 item 10 asks for the TLS figure to
  be measured and published; a record with `HTTPS=0` says so, and is
  incomplete.
- **Per class and total**: requests, requests/s, bytes, throughput, p50, p95,
  p99, max, errors. A run with errors is not a throughput result.
- **The mirror's own counters** over the same window, and whether they agree
  with what the clients counted (§13.2 item 9).
- **`sar` and `iostat`** averages, so that a figure short of the link can be
  read against the link and the disk.
- **How the machine differs from the reference node** (16 cores, 64 GiB, 10 GbE:
  the machine the throughput target is set for). The default Scaleway type has three times the cores and
  96 % of the link, which flatters the HTTPS leg; `report.py` prints that note
  and it must stay in the record.

## Comparing two records

Two records only compare when their loadgen results carry the same `v` (the
version of `results.json`): `v: 1` split the mix by request count and its
per-class rows mean something else than `v: 2`'s, which splits it by client.

Read the plain-HTTP **large** throughput first (the link), then the **small**
row's requests/s and p99 (metadata under load), then the HTTPS totals. A drop in throughput with the same instance types and the same
tree is the regression the record exists to catch — most often a
`http.ResponseWriter` wrapper that lost `io.ReaderFrom` and took the hit path
off `sendfile` (`TestHitFromTheFrontDoorKeepsSendfile` in
`internal/server` is the unit test that catches it before a benchmark has to).
