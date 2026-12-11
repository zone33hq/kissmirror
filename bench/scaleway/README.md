# Scaleway benchmark

One KissMirror server and one load-generating client on Scaleway, driven by
`run.sh`. The client generates a deterministic tree (10 000 small files of
4 KiB and 8 large ones of 512 MiB by default), serves it as the mirror's raw
upstream long enough to fill the cache, and then asks for it again from 200
concurrent clients — over plain HTTP, and then over HTTPS with a self-signed
certificate. `/_metrics`, `sar` and `iostat` are captured around each leg and
rendered into `out/run-<timestamp>/results.md`.

This is the benchmark of spec §13.1 and the acceptance criterion of §13.2
item 10: *"on the reference node (16 cores, 64 GiB of RAM, local NVMe, 10 GbE),
cache hits saturate the link over plain HTTP with at least 200 concurrent
clients. The figure over HTTPS is measured and published."*

`make bench` is the local run (a loopback instance, 30 seconds, recorded
nowhere) and the one anyone can reproduce: start there
([bench/results/README.md](../results/README.md)). This directory is where the
published figure comes from. Neither compares KissMirror with another product.

## Prerequisites

- `terraform` (>= 1.5), `go`, `ssh`, `python3` on this machine.
- A `.env` at the repository root with `SCW_ACCESS_KEY`, `SCW_SECRET_KEY` and
  `SCW_DEFAULT_PROJECT_ID` (an API key allowed to manage instances, block
  volumes, security groups and flexible IPs in the project). `run.sh` sources
  only the `SCW_` lines of it and never prints them.
- Your SSH public key at `~/.ssh/id_ed25519.pub`, or `TF_VAR_ssh_public_key_path`
  pointing at another one.

## Run

    bench/scaleway/run.sh all      # build, apply, provision, seed, bench, report
    bench/scaleway/run.sh down     # destroy everything (YES=1 skips the prompt)

Or step by step: `build`, `up`, `provision`, `seed`, `bench`, `report`, `down`.
From the repository root, `make bench-cloud` is `all` followed by `down`, and
`make bench-cloud-up` is `all` without it.

Tunables (environment): `YES=1` (no Terraform prompt), `HTTPS=0` (skip the TLS
leg), `RECORD=1` (also write `bench/results/<version>-<date>.md`), `CLIENTS`
(200), `DURATION` (60s), `SMALL` (10000), `SMALL_SIZE` (4KiB), `LARGE` (8),
`LARGE_SIZE` (512MiB), `MIX` (90:10), `CONCURRENCY` (32, the fill's
parallelism).

`SCENARIO=oci` benches container images instead of files (bench OCI spec §6):
the server's `bench` repo is an oci repo and the default OCI repo, the client
seeds `COPIES` (1) copies of the images shaped by `PROFILE`
(`profiles/oci.json`, about 3.9 GB, built into loadgen), and `bench` first
pull-storms a cold round (`COLD_CLIENTS`, 20; `COLD_SHAPE`, storm or spread) on
the HTTP listener, then measures warm pulls on each leg with `CLIENTS` (50 for
oci) and `DURATION` (600s for oci: the heavy image must be able to finish pulls
within a leg). A leg warns when the transfers cut at the deadline hold more
than a tenth of its blob bytes, because the blob latencies and pulls/s leave
them out. With the defaults that takes a leg below about 3.5 Gbit/s, such as
an HTTPS leg bound by TLS. Such a warning then describes that leg's
pulls/s and latencies, not its pull-equivalents/s, which counts every byte. The round is by default the next one the client's tree has not
had, so a second `bench` on the same machines is cold again; `ROUND` forces one.
Each round adds about 3.9 GB on both machines. The cold phase fails when a blob
was fetched from the registry more than once, or when the round was already
cached; `bench` still runs the legs and writes the report, then exits non-zero.
`SCENARIO` must be the same for `provision` (which writes the server's
configuration) and for `seed` and `bench`. `RECORD=1` writes
`bench/results/<version>-<date>-oci.md`.

`SCENARIO=npm`, `pypi` or `apt` benches a package format (bench packages
spec §7): the server's bench repo is the format's own, named for it (`npm`,
`pypi`, `apt`), as `loadgen repo-config --entry` writes it — `build` also
makes a loadgen for this machine for that — listed with the demo set (`pypi`
and `docker`; for `SCENARIO=pypi` the bench repo takes the demo `pypi`
entry's place), with the client's upstream for the format and a ttl of a
year. The client generates `PROFILE` (`profiles/<format>.json`, built into
loadgen) for the `WORKING_SET`: `fit` (one copy, inside the format's render
cache) or `overflow` (the fewest copies whose documents are at least twice
the render cache, by count or by bytes: six copies of `npm.json`, 52 of
`pypi.json`), and installs every package through the mirror. `bench`
install-storms a fresh cold round (`COLD_CLIENTS`, 20; `COLD_SHAPE`) on the
HTTP listener — it fails when an upstream path was fetched more than once, or
when the mirror fetched other paths than the round's — then runs each leg
twice, `CLIENTS` (50) for `DURATION` (300s) each, so a leg takes ten minutes:

- **the installs' metadata only** (`loadgen run --metadata-only`): every
  client loops on the requests an install makes before its files (npm: the
  packument; pypi: the page and the `.metadata`; apt: `InRelease` and the
  `Packages.gz` by hash). Its metadata requests per second and their p99 are
  **the headline**; see below for what it can show on the cloud.
- **whole installs**: installs/s and the file throughput. On the cloud the
  files fill the link — with `pypi.json`, torch's 555 MB wheel is about nine
  tenths of the bytes — so the metadata rate of this run is the link's, not
  the mirror's. `report.py` computes what the link allows of each figure
  (its bytes per second over the mean bytes of a request, or of an install)
  and says *link-bound* when a figure is within a tenth of it.

On the cloud the metadata-only figure is itself link-bound: the mirror
sends documents uncompressed, and even the small profiles' documents fill
the link before the mirror runs out of cores (a laptop on loopback already
serves more than these). What the link allows of metadata requests per
second at 9.6 Gbit/s, from the committed profiles' mean document size:

| profile | the link allows |
|---|---:|
| `npm.json` | ~296 req/s |
| `pypi.json` | ~1833 req/s |
| `apt.json` | ~1160 req/s |
| `npm-small.json` | ~2855 req/s |
| `pypi-small.json` | ~4066 req/s |
| `apt-small.json` | ~6960 req/s |

So the figure to compare between the fit and the overflow record of a
format is **the server's CPU-seconds per 1000 metadata requests**: a
document re-rendered beyond the render cache costs CPU whatever the link
does. `run.sh` captures the server's CPU (`sar -u`) during every measured
run, and `report.py` prints each run's mean cores busy (user + system), the
CPU-seconds per 1000 metadata requests of the metadata-only run, and the
CPU-seconds per install of the whole installs. Every run — metadata only,
whole installs, the cold phase, and the raw and oci legs — has its own
network, disk and CPU capture.

The profile and the working set of `bench` are the seed's: `bench` reads them
from the client's seed report, and stops when `PROFILE` or `WORKING_SET` is
given and names something else. `RECORD=1` writes
`bench/results/<version>-<date>-<format>.md`, with `-overflow` appended for
an overflow working set; run both to see the render-cache cliff, if there is
one. apt has no render cache, and `WORKING_SET=overflow` is refused for it.
`apt-small.json` is no lighter per install than `apt.json` (its fifteen
samples keep a 22 MB `.deb`), so it is not a lighter cloud profile for apt.

The disk a package scenario takes (client: the generated tree, where the
copies of a set share their files through hard links; server: the store,
which keeps a copy per package, since the mirror keys by name). Each cold
round adds about the `fit` figures again on both machines.

| profile | working set | client tree | server store |
|---|---|---:|---:|
| `npm.json` | fit | 0.2 GB | 0.1 GB |
| `npm.json` | overflow (6 copies) | 0.9 GB | 0.7 GB |
| `pypi.json` | fit | 0.6 GB | 0.6 GB |
| `pypi.json` | overflow (52 copies) | 2.0 GB | 32.5 GB |
| `apt.json` | fit (overflow refused) | 0.06 GB | 0.05 GB |
| `*-small.json` | fit | under 0.03 GB | under 0.03 GB |
| `npm-small.json` | overflow (103 copies) | 0.8 GB | 0.4 GB |
| `pypi-small.json` | overflow (103 copies) | 0.6 GB | 1.2 GB |

The client's root volume is 60 GB and the server's store 100 GB; loadgen
refuses a generation its filesystem has no room for (the estimate and a
tenth), before writing anything.

The client's tree is `/root/bench/tree-<scenario>` and its seed report
`/root/bench/seed-<scenario>.json`, so scenarios seeded on the same machines
never overwrite each other's; the server's configuration is still one
scenario's, so each needs its own `provision`.

The three ports — 8080 (HTTP), 8443 (HTTPS) and 9080 (the seed tree) — are
**not** tunables. They are constants in `variables.tf`, which the security
groups and the Terraform side come from, and in `run.sh`, which writes the
listener and points the client at it; the two have to agree, so change them in
both places or not at all.

`run.sh all` destroys nothing, and neither does a failure inside it: when a
step fails, the script says `machines may still be running: … down destroys
them` on stderr, because that is the message worth EUR 2.60 an hour.

## What the figures mean

`MIX` is a share of the **clients**, not of the requests: `90:10` with 200
clients is 180 clients looping on 4 KiB files and 20 looping on 512 MiB files,
each on its own keep-alive connection, from the first second to the last. Each
row of the report is then a measurement of its own:

- **small** — metadata service *under load*: how many 4 KiB files the mirror
  answers per second, and the latency of one, while the large clients are
  saturating the link. This is what a build farm's `simple/` traffic feels.
- **large** — the link: the throughput of the 20 clients pulling whole files
  through the cache. This is the number HA design §8's "hits saturate a 10 GbE
  link" is read against; its latency is the time of a complete 512 MiB file.
- **total** — the two added. Its throughput is the large clients' and its p50
  the small clients', because the classes never share a client.

A mix by request count would measure neither: a 512 MiB transfer takes about a
thousand times as long as a 4 KiB one, so a client choosing per request spends
~99 % of the run inside a large file, the small figure becomes a handful of
requests made in the first second, and the large p50 becomes the whole run.

The window is exact. Whatever is still in flight when `DURATION` is up is cut
there through the request's context and the bytes it had already read are
counted, so the throughput is bytes over the duration and not bytes over a
duration stretched by a drain in which fewer and fewer clients were active.

## The machines, and why these types

The reference node of HA design §8 is 16 cores, 64 GiB and a 10 GbE link.
Scaleway sells bandwidth with vCPUs, and no 16-core type comes near 10 Gbit/s —
`POP2-16C-64G` is 3.2 Gbit/s and `STANDARD3-X16C-64G` is 4.0. The link is what
the criterion is about, so the link is what was chosen:

| type | vCPU | RAM | bandwidth | EUR/hour | note |
|---|---:|---:|---:|---:|---|
| `POP2-HC-48C-96G` | 48 | 96 GiB | **9.6 Gbit/s** | 1.2700 | the default, server and client |
| `COMPUTE3-X48C-96G` | 48 | 96 GiB | 16.0 Gbit/s | 1.3970 | headroom above 10 GbE |
| `POP2-HN-10` | 4 | 8 GiB | 10.0 Gbit/s | 0.7264 | the cheapest exact 10 GbE; too few cores for the TLS leg |
| `GP1-XL` | 48 | 256 GiB | 10.0 Gbit/s | 1.6738 | an older generation, exactly 10 GbE |
| `COMPUTE3-X32C-64G` | 32 | 64 GiB | 8.0 Gbit/s | 0.9363 | the reference's RAM, 80 % of its link |
| `POP2-16C-64G` | 16 | 64 GiB | 3.2 Gbit/s | 0.5900 | the reference's shape, a third of its link |

(Bandwidth from the Instance API's `network.sum_internal_bandwidth` per type in
`fr-par-1`, read on 2026-09-23; prices exclude VAT and change — check the
current ones before quoting a cost.)

`POP2-HC-48C-96G` is 96 % of the reference link and its block-storage bandwidth
(5.9 GB/s) is far above its NIC, so a large object read from the volume rather
than from the page cache never becomes the limit. Its **48 cores are three
times the reference's 16**: that does not matter for plain HTTP, which leaves
through `sendfile`, but it flatters the HTTPS leg, where Go encrypts every byte
in user space. Read the TLS figure as an upper bound for a 16-core node, and
say so wherever it is published; `report.py` prints that note with the results.

The client is the same type on purpose. A client with a narrower link caps the
whole run, and the figure would be the client's rather than the mirror's.

Other defaults: a 100 GB `sbs_15k` block volume mounted at `/var/lib/kissmirror`
(the store), a 60 GB root volume on the client (the generated tree is about
4 GiB, with room to raise `LARGE`), Ubuntu 24.04, zone `fr-par-1`.

## Cost per run

Two `POP2-HC-48C-96G` at EUR 1.27/hour is EUR 2.54/hour, plus a few cents an
hour for the block volume, the two root volumes and the two flexible IPs: about
**EUR 2.60 per hour**. A default run — apply, provision, seed about 4 GiB, two
60-second legs, report — takes 20 to 30 minutes, so roughly **EUR 1 to 1.50**,
and nothing is billed once `down` completes. Raising `LARGE` or `DURATION`
mostly costs time, not money; leaving the machines up costs EUR 2.60 an hour
until they are destroyed.

## Keeping the machines up

`run.sh all` never destroys anything: when it ends, both machines are still
there. That is how to poke at a running instance.

    bench/scaleway/run.sh all
    ssh root@$(terraform -chdir=bench/scaleway output -raw server_ip)

On the server: `systemctl status kissmirror`, `journalctl -u kissmirror -f`,
`curl -s http://127.0.0.1:8081/status | jq` (the admin listener stays on
loopback, spec §11.1), and the dashboard at
`http://<server_ip>:8080/` from an address in the allow-list. The load
generator is on the client as `/usr/local/bin/loadgen`, with its tree in
`/root/bench/tree-<scenario>`; another measurement is one `run.sh bench` away, and
`loadgen run --help` lists what can be changed without touching anything else.

When you are done:

    bench/scaleway/run.sh down       # or: make bench-cloud-down

## What is opened to whom

Both security groups drop everything inbound except what is named here:

- **server**: SSH from `var.allowed_cidrs`; ports 8080 and 8443 from
  `var.allowed_cidrs` and from the client's address. The admin listener
  (127.0.0.1:8081) is not opened at all — it is reached over SSH.
- **client**: SSH from `var.allowed_cidrs`; the seed port (9080) from the
  server's address only, because the tree is the mirror's upstream and nothing
  else has any business reading it.

`var.allowed_cidrs` defaults to the public IP of the machine running Terraform,
as a /32 (the `http` provider asks `api.ipify.org` for it). Run it from behind
the VPN whose egress you want whitelisted, or pass
`-var 'allowed_cidrs=["a.b.c.d/32"]'`.

## The two legs

One listener serves one scheme, so the legs are sequential: `provision` writes
`/etc/kissmirror/http.yaml` and `/etc/kissmirror/https.yaml`, and `bench` copies
one over `/etc/kissmirror/kissmirror.yaml` and restarts the service between
them. The store is the same directory both times, so the TLS leg measures the
same hits as the plain one; only the transport changes. The certificate is a
self-signed ECDSA P-256 certificate for the server's IP, written by `provision`
(the load generator is given `--insecure` for that leg, which is the only thing
it turns off).

`HTTPS=0` skips the second leg. Spec §13.2 item 10 asks for that figure to be
measured and published, so a recorded result should have it; the report says so
when it is missing.

## Output

`out/run-<timestamp>/` holds `run.env` (the parameters and the instance types),
`seed.json`, `results-<leg>.json` (the load generator's own measurement),
`metrics-<leg>-{before,after}.prom`, `sar-<leg>.log`, `iostat-<leg>.log`,
`status-after.json` (read after the last leg and before the restart back to
HTTP, so that it still describes the process that served it) and `results.md`.
`report.py` renders the Markdown; it reads
only those files, so a run directory can be re-rendered later
(`run.sh report out/run-<ts>`).

`RECORD=1` copies `results.md` to `bench/results/<version>-<date>.md` (with
`-<scenario>` for oci and the package formats, and `-overflow` for an overflow
working set), which is the per-release record of spec §13.1. The version and the date are the run's
own, read from its `run.env`, so an old run re-rendered later is filed under
the release it was measured on; an existing file is never overwritten — the
second record of the same release on the same day is `-2`, the third `-3` —
and the name is printed. `out/`, the Terraform state and any `*.tfvars` are
git-ignored.

## The loopback bench: one machine, no link

`loopback.sh` runs the mirror and the load generator on **one**
`POP2-HC-48C-96G`, over loopback, pinned to separate cores (the mirror on
`MIRROR_CPUS`, 0-15 by default: the reference node's 16 cores; the load
generator on `CLIENT_CPUS`, 16-47). No link caps the figure, so what bounds it
is the software on the mirror's cores: CPU, render caches, TLS. It is the
ceiling of one node, **not** a network figure; the two-machine records above
stay the 10 GbE ones.

    bench/scaleway/loopback.sh up        # one machine, SSH from your address only
    bench/scaleway/loopback.sh run       # every scenario of SCENARIOS, then results.md
    RECORD=1 bench/scaleway/loopback.sh report   # also bench/results/<version>-<date>-loopback.md
    bench/scaleway/loopback.sh down

It has its own Terraform root (`loopback/`) and state, and shares nothing with
the two-machine bench. `SCENARIOS` defaults to
`raw oci npm npm:overflow pypi pypi:overflow apt`, each with its full profile,
`DURATION` 120s per measured run; the report adds the mirror's and the load
generator's CPU (pidstat, mean and peak cores). A full default run takes about
an hour and a half; the machine costs about EUR 1.27 an hour until `down`.

On the two-machine bench, the server's interface counters (sar) include TCP
retransmissions: at the link's cap Scaleway's network drops the excess (about
4 % of segments at 9.6 Gbit/s, measured 2026-09-26: no drop on the client's
card or kernel, segments out of order), and the server sends them again. The
figure to read is the client's, which counts what arrived.
