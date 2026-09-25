# KissMirror demo: three acts through one mirror, and a live acceptance run

Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§6.3 the lookup and its stale answer, §11.3 the dashboard, §11.4 the metrics, §13.2 item 4 "with the upstream unreachable, warm installs succeed"), the step-2 spec `2026-09-24-kissmirror-oci-design.md` (§6.1 layer dedup, §7.3 rate limits, §10 and §15 the BuildKit mirror form) and the step-3 spec `2026-09-25-kissmirror-admin-ui-design.md` (the dashboard this demo points at). The demo itself changes no product code; its first live run found one product defect (a dead pooled connection held the stale answer for 30–90 s), fixed in this step as the plan's first task and amended into the step-1 spec §7.1 (§13 here).

---

## 1. Goal

Someone who has just cloned the repository types one command and watches real builds (a container image, Python packages, a release tarball, and each format as it lands) pull through KissMirror three times: cold, warm, and with the mirror cut off from the internet. The builders have no route to the internet at any point, so every byte they receive came through the mirror. A final scoreboard shows, per format and per act, the time taken, the bytes fetched from the internet and the hit rate. The same run, in a quick form, is a live acceptance test that runs nightly.

It is a showcase first. It depends on the real internet, so it is never a pull-request gate; the offline matrix (`test/e2e`) remains that.

## 2. Principles

- **Nothing in the numbers is borrowed from another cache.** BuildKit keeps its own layer and content cache; if it survived from one act to the next, the warm act would measure BuildKit, not KissMirror. Every act therefore starts with buildkitd restarted on an emptied state volume, and builds with `--no-cache`. The live test checks it (§10, assertion 5): Act 2 must ask KissMirror for at least as much as Act 1 fetched.
- **The builders never have internet.** BuildKit, and the `RUN` steps that share its network namespace, sit on an internal network. KissMirror is the only container on both that network and the egress network. The dashboard's relay (`front`, §5) is also on `builders`, but it forwards only to KissMirror and has IP forwarding off. The claim "every byte came through KissMirror" is enforced by the topology, not by configuration that could leak.
- **The cut is real.** Act 3 disconnects KissMirror from the egress network, then asks it to revalidate everything it holds (`admin invalidate` on every repo), so that every mutable object must be answered stale whatever its TTL. Nothing is simulated.
- **Formats are plugins of the demo.** The runner discovers which formats the running KissMirror serves and which workloads exist. A new format adds one workload directory; neither the runner nor this spec changes.
- **The topology is readable.** `compose.yaml` is the reference for "KissMirror in front of BuildKit on an isolated network"; the runner does only what compose cannot: reset BuildKit between acts, cut the network, time the jobs, read the metrics and draw the UI.

## 3. Scope

In: `demo/` (compose file, KissMirror and BuildKit configuration, the runner, the workloads for oci, pypi and raw, and for npm and Maven if those formats are on `main` when the plan is written), the terminal UI and scoreboard, `summary.json`, a VHS tape for a README recording, a live acceptance test, `make` targets, and the product fix of §13 item 1. npm and Maven were not on `main` when the plan was written; each adds its workload directory with its own plan.

Out: a web UI of the demo's own (KissMirror's dashboard is the browser view), running without Docker, rootless Docker, Windows without WSL2, a no-clone one-liner (§11), timing assertions, any other product change. SELinux and userns-remap hosts are supported through the mount and service options of §5.

## 4. Layout

```
demo/
  run.sh                     entry point
  compose.yaml
  kissmirror.yaml            built-in repos, a raw repo for the Go toolchain, log.requests: errors
  buildkitd.toml             registry mirrors to kissmirror
  demo.tape                  VHS script for the README recording
  .gitignore                 out/
  README.md                  how to run it, what it proves, requirements
  runner/                    Go, standard library and yaml.v3 only; package main
    Dockerfile               runner + docker CLI + buildctl
    testdata/                real /_metrics and /_status captures, goldens, fake docker and buildctl
  workloads/
    oci/    workload.yaml  Dockerfile
    pypi/   workload.yaml  Dockerfile  requirements.txt  requirements-quick.txt
    raw/    workload.yaml  Dockerfile
  out/                       logs/<act>-<job>.log, summary.json (not committed)
```

The runner is in the main module (`github.com/jonhicks/kissmirror/demo/runner`) and imports the standard library and `gopkg.in/yaml.v3`, which `go.mod` already requires, so `go.mod` does not change. It has its own Prometheus text parser rather than importing `test/bench/loadgen`'s: `loadgen` is a `main` package, and the demo must not tie the bench's code to its own. Nothing is built into the repository root; a local build goes to `bin/` (`go build -o bin/demo-runner ./demo/runner`).

## 5. Topology (`compose.yaml`)

| Service | Image | Networks | Notes |
|---|---|---|---|
| `kissmirror` | built from `contrib/docker/Dockerfile` (the checkout under test) | `builders`, `egress` | no published port; data in the volume `kissmirror-demo-data`; configuration `demo/kissmirror.yaml` |
| `front` | `alpine/socat`, pinned by digest | `builders`, `front` | publishes `127.0.0.1:${KISSMIRROR_DEMO_PORT:-8080}:8080` and relays every connection to `kissmirror:8080`, and nowhere else; IP forwarding off, read-only, no capabilities. It keeps the dashboard reachable in Act 3: a port published by KissMirror itself would go through the egress network the cut removes |
| `buildkit` | `moby/buildkit`, pinned by digest | `builders` | privileged, `userns_mode: host`; `buildkitd.toml` mounted; state in the volume `kissmirror-demo-buildkit-state`, emptied in place before each act (stopped, the volume emptied by a throwaway container `kissmirror-demo-reset` with no network, started again); listens on `tcp://buildkit:1234` inside `builders` |
| `demo` | built from `demo/runner/Dockerfile` | `builders` | profile `runner`; mounts `/var/run/docker.sock` and `demo/` (workloads read-only, `out/` read-write); `userns_mode: host`, `label=disable`; started with `compose run` as `kissmirror-demo-runner`, not `up` |

Containers, networks and volumes carry fixed `kissmirror-demo*` names, so that the runner drives them with plain `docker` commands and never needs host paths. File mounts carry the `z` option for SELinux hosts.

Networks: `builders` is `internal: true` (no route out); `egress` is a normal bridge network, KissMirror's way out; `front` is a normal bridge network used only to publish the dashboard's port.

`buildkitd.toml` sends each registry to the mirror in the form the OCI spec's §15 settled on (BuildKit prepends `/v2` to a mirror's path itself):

```toml
[worker.oci]
  networkMode = "host"
[registry."docker.io"]
  mirrors = ["kissmirror:8080"]
[registry."ghcr.io"]
  mirrors = ["kissmirror:8080/ghcr"]
[registry."quay.io"]
  mirrors = ["kissmirror:8080/quay"]
[registry."gcr.io"]
  mirrors = ["kissmirror:8080/gcr"]
[registry."public.ecr.aws"]
  mirrors = ["kissmirror:8080/ecr-public"]
[registry."kissmirror:8080"]
  http = true
[dns]
  nameservers = ["127.0.0.11"]
```

`RUN` steps share buildkitd's network namespace (`networkMode = "host"`), and BuildKit replaces a loopback nameserver with a public one in them unless `[dns]` names Docker's embedded resolver: without it `kissmirror` does not resolve inside a build.

If a mirror answers badly BuildKit falls back to the registry itself; on the `builders` network that fallback cannot connect, so a mirror failure is a build failure, as it must be.

`kissmirror.yaml` keeps the built-in repos and adds one raw repo, `golang`, whose upstream is `{ name: dl.google.com, url: "https://dl.google.com/go/" }` (an upstream without a preset needs a name; the URL answers without a redirect). It sets `log.requests: errors` so that the container's log holds what went wrong and nothing else.

## 6. Workloads

A workload is a directory `demo/workloads/<name>/` with a `Dockerfile` (and whatever it copies) and a `workload.yaml`:

```yaml
format: pypi                       # matched against the formats /_status reports
title: "numpy pandas scipy pyarrow (pip + uv)"
full:
  args:
    REQUIREMENTS: requirements.txt
    INDEX: "{{.Mirror}}/pypi/simple/"
quick:                             # optional; defaults to full's arguments
  args:
    REQUIREMENTS: requirements-quick.txt
    INDEX: "{{.Mirror}}/pypi/simple/"
```

There is no list of repos: a row's figures are those of every repo of its format (§7.4). One workload per format; two workloads of one format are a load error.

Build arguments may use `{{.Mirror}}` (`http://kissmirror:8080`) and `{{.MirrorHost}}` (`kissmirror:8080`). The runner builds each workload with `buildctl --addr tcp://buildkit:1234 build --frontend dockerfile.v0 --no-cache`, the directory as context, the arguments as `--opt build-arg:`, and output discarded: the build succeeding is the assertion.

The workload file is read with `yaml.v3` with unknown keys refused, and its templates are expanded at load time, so that a typo fails in preflight.

Initial workloads:

| Name | Full | Quick | What it shows |
|---|---|---|---|
| `oci` | `python:3.13-slim` (Docker Hub), `ghcr.io/astral-sh/uv`, `quay.io/prometheus/busybox` and `gcr.io/go-containerregistry/crane` as stages; then crane, as a second client inside a `RUN` step, pulls ECR Public's copy of `python:3.13-slim` through the mirror; every reference pinned by manifest-list digest | Docker Hub and ghcr only | several registries through one mirror; the Hub and ECR copies are the same blobs, stored once (`kissmirror_blob_dedup_saved_bytes`) |
| `pypi` | numpy, pandas, scipy, pyarrow, pinned, installed once with pip and once with uv | `requests` with pip | large wheels; two clients sharing one cache |
| `raw` | the Go toolchain tarball for the build platform from the `golang` repo, checked against its published sha256 | the same | a generic file proxy |

All three build from the same `python:3.13-slim` digest, so the base image is one pull per act. Dedup cannot be shown with a second `FROM`: BuildKit fetches a digest once whichever registry names it, so only one repo would be asked; a second client is what a second CI job would be.

The Dockerfiles take the mirror as build arguments, never `ENV`, as `exemples/docker` does, and each ends with a step that fails the build if what was installed is unusable (an import, `go version`).

Adding a format (npm, Maven, apt, …) means adding its workload directory; that format's plan adds it, and "its demo row passes" becomes one of that format's acceptance items.

## 7. The run

### 7.1 `run.sh`

```
./demo/run.sh            full run
./demo/run.sh --quick    small workloads (CI, slow connections)
./demo/run.sh --keep     leave KissMirror running afterwards, reconnected to the internet
./demo/run.sh down       remove the stack, its networks and its volumes
```

`run.sh` (bash 3.2 or later) checks for `docker` and `docker compose` (v2), checks that `127.0.0.1:$KISSMIRROR_DEMO_PORT` is free (else exit 2, naming the variable), builds the images, brings any previous stack down so that Act 1 is cold, starts `kissmirror`, `front` and `buildkit`, runs `docker compose run --rm --name kissmirror-demo-runner demo <flags>` in the background with its traps already set (without a TTY in a process group of its own), forwarding INT and TERM to the runner's container, retried until the container exists, so that the runner reconnects and prints its partial scoreboard, and, without `--keep`, brings the stack down at the end. Its exit code is the runner's. `down` removes containers, then volumes, then networks named `kissmirror-demo*`, including those compose did not create, and carries on past a failure.

The runner also takes `--plain` (one line per event even on a terminal).

### 7.2 Preflight (exit code 2)

- The Docker socket answers; the runner's container can see the `kissmirror` and `buildkit` services.
- KissMirror's `/_health` answers (otherwise the last lines of its log are printed).
- Free disk covers the estimate, 3 GB for a full run and 1 GB for quick, read from `kissmirror_disk_free_bytes` (KissMirror's volume is on the Docker data root).
- KissMirror reaches the internet: after a `GET /pypi/simple/pip/` and a `HEAD` of an image manifest through the `docker` repo, `/_status` shows those upstreams with no breaker open and no error newer than the probes. The HEAD also gives the Docker Hub budget gauge a value before Act 1.
- The Docker Hub pull budget (`kissmirror_upstream_ratelimit_remaining` for Docker Hub, when present) is at least 4 (Act 1 costs one pull); otherwise the runner says that Hub refills it over a rolling window of up to 6 hours, and stops.
- Workload discovery: the formats of the enabled repos in `/_status` (each repo carries its `format`) against the workload directories. The "coming next" line lists the planned formats (npm, apt, rpm, apk, maven, in that order) and the formats of workloads KissMirror does not serve, minus every format that is both served and has a workload. Neither case is an error.

### 7.3 Acts

For each act the runner empties BuildKit's state (§5) and says so, waits until `buildctl debug workers` answers, snapshots `/_metrics`, runs every workload in parallel, snapshots `/_metrics` again, and records the deltas per row and the act's wall time (first build's start to last build's end). After Act 1 it waits (up to 45 s, and says so) for KissMirror's next figures pass, since the dedup gauge is recomputed there and not when a blob is stored, then reads the gauge again.

| Act | KissMirror | Retries | Proves |
|---|---|---|---|
| 1 cold | empty store, internet on | a failed job is retried once (the internet may be flaky); the retry is recorded, and its note names the registry when an upstream refused with 429 | the mirror fills from every upstream |
| 2 warm | filled, internet on | none | every content byte comes from the store |
| 3 cut | filled, disconnected from `egress` (`docker network disconnect`), then `docker exec kissmirror-demo /kissmirror admin --config /etc/kissmirror.yaml invalidate <repo>` for every configured repo | none | builds pass with no internet; pages and raw files answer stale. Images pinned by digest are immutable and answer hit |

A failure in Act 2 or 3 is a KissMirror defect; that is what the demo exists to show, so it is never retried.

The runner reconnects KissMirror to `egress` on every exit path (normal end, failure, SIGINT, SIGTERM), before it prints anything else.

### 7.4 What an act measures, per row

From the `/_metrics` deltas, summed over every repo whose `format` in `/_status` is the row's. The builds run in parallel and all pull their images through the oci repos, so per-workload attribution is impossible; the pypi and raw builds' image traffic counts in the `oci` row, and the scoreboard says so.

- **from internet**: `kissmirror_upstream_bytes_total` (labels `repo`, `upstream`), which counts body bytes only: a tag revalidation by HEAD and a 304 add nothing.
- **requests by result**: `kissmirror_client_requests_total` (labels `repo`, `format`, `result`), results hit, miss, stale, notfound, passthrough, denied, error; the hit rate is (hit + stale) / all.
- **Docker Hub pulls**: the drop in `kissmirror_upstream_ratelimit_remaining` (labels `repo`, `upstream`), when the upstream reports one.
- **dedup**: `kissmirror_blob_dedup_saved_bytes` at the end of the act (a gauge, not a delta), after the figures pass (§7.3).

A row's time is its job's wall-clock time; a retried job's includes the failed attempt. The act's time is its wall time.

## 8. Terminal UI

Plain ANSI escapes, no TUI library.

- First line: `KissMirror demo — dashboard: http://localhost:8080/`.
- Per act, a header, then one line per job: a spinner, the elapsed time, and a live "from internet" counter read from `/_metrics` every 500 ms. In Act 2 and Act 3 the audience watches it stay at 0 B. A finished job collapses to `✓ 58s`; a failed one to `✗`, followed by the last 30 lines of its log and the log's path.
- At the end, the scoreboard:

```
            cold     warm      cut   from internet
  oci         7s       3s       2s    77 MB → 0 B → 0 B
  pypi       18s      13s      15s   114 MB → 0 B → 0 B
  raw         7s       4s       5s    64 MB → 0 B → 0 B
  total      18s      13s      15s   255 MB → 0 B → 0 B
  hits              100 %    100 %   (act 3: 13 stale answers)
  Docker Hub pulls used: 1 in act 1, 0 after
  Layers shared between registries: 43 MB stored once

  npm · apt · rpm · apk · maven — coming next
```

(The full run of 2026-09-25 on an arm64 laptop, made while the PING timeout of §13 item 1 was 3 s; with the final 15 s, a row whose first Act 3 request meets a connection that died with the cut takes about 20 s, as the quick run of the same day showed: pypi 21 s, raw 20 s.) `total` is each act's wall time, not the sum of the rows. A retried job reads `58s*` with a footnote; a failed one `✗`; an act that did not run is a column of `—`. A footnote says that every build pulls its base image and any other image it copies from through the oci repos, so those bytes count in the oci row. A violated honesty check (§10, assertion 5) is printed as a `!` line. The last line is the "coming next" line of §7.2.

Without a TTY (CI, `--quick` in the live test), the spinner and live counter are replaced by one plain line per event (job started, job finished, act finished), and the scoreboard is printed the same way.

The browser view is KissMirror's own dashboard at `/`, which shows the same figures per repo while the run goes on, Act 3 included (through `front`). The demo adds no page of its own.

## 9. `summary.json`

Written to `demo/out/summary.json` at the end of every run, complete or not:

```json
{
  "version": 1,
  "mode": "full",
  "kissmirror_version": "…",
  "started_at": "2026-09-25T14:03:11Z",
  "complete": true,
  "acts": [
    {
      "name": "cold",
      "seconds": 18.4,
      "rows": [
        {
          "workload": "pypi", "format": "pypi", "ok": true, "retried": false,
          "seconds": 18.1, "upstream_bytes": 114083712, "requests": 36,
          "results": { "hit": 0, "miss": 212, "stale": 0, "notfound": 0, "passthrough": 0, "denied": 0, "error": 0 }
        }
      ],
      "dockerhub_pulls": 6,
      "dedup_saved_bytes": 50331648
    }
  ],
  "coming": ["npm", "apt", "rpm", "apk", "maven"]
}
```

`complete` is false when the run stopped early (a preflight failure, a signal, a failed metrics read), and `failure` then says why; the acts that ran are still recorded. The file is written atomically.

## 10. Testing and acceptance

**Runner unit tests** (plain `go test ./demo/runner/`, offline, run with the rest of `make test`): the deltas and rows computed from real `/_metrics` captures; workload discovery against a real `/_status` capture, including the "coming next" line; the workload reader; the scoreboard and both UIs against golden text (regenerated with `-update`); the three acts, retries, preflight failures, signals and the reconnect on every exit path against a fake `docker` and `buildctl` on `PATH` and a fake KissMirror whose figures pass can lag.

**Live acceptance** (`test/live/demo_test.go`, build tags `live && unix`, `make e2e-demo`): runs `demo/run.sh --quick` without a TTY on a free port and asserts on `summary.json`. On its timeout it sends SIGINT to run.sh's process group, so the runner reconnects and writes its summary, and it always runs `run.sh down`.

1. `complete` is true and every row is `ok` in all three acts.
2. `upstream_bytes` is 0 for every row in Act 2 and in Act 3 (absolute: no per-result fallback).
3. In Act 3, no row has an `error` result, and at least one `stale` result exists across the rows (the cut happened and the stale answer carried the revalidations).
4. When run in full mode (`KISSMIRROR_DEMO_FULL=1`), `dedup_saved_bytes` is above 0 after Act 1.
5. Honesty: for every row that passed in both acts, Act 2's `hit` count is at least Act 1's `miss` count. If BuildKit had kept anything, Act 2 would ask KissMirror for less.

Times are reported in the test log, never asserted. `make e2e-live` runs every live test, this one included (about a minute quick, two full). The test skips without Docker or the network, unless `KISSMIRROR_E2E_REQUIRE=1`, as the other live suites do. It runs nightly with them and never blocks a pull request.

**Make targets**: `make demo` (full run), `make e2e-demo` (the live test).

**Before a release**: a full run by hand, and the recording regenerated with `vhs demo/demo.tape` into `docs/demo.gif`, for the top-level README once there is one.

## 11. Later, not in this step

Once a release publishes the KissMirror and runner images to a registry, check that the same `compose.yaml`, with the workloads baked into the runner image, can be published as an OCI artifact (`docker compose publish`) and started with `docker compose -f oci://…/kissmirror-demo up` without a clone. If it can, the README gets that one-liner; the compose file stays the single description of the topology.

## 12. Assumptions checked while drafting the plan (2026-09-25)

All held on OrbStack (arm64); Docker Desktop, plain Linux, SELinux and userns-remap hosts were not tried.

1. The `raw` format follows `dl.google.com`'s redirects, or the upstream URL needs to be the final host. The workload is adjusted, not the product.
2. Act 2 fetches no body bytes. Checked against the code on 2026-09-25: `kissmirror_upstream_bytes_total` counts body bytes only, so the HEAD revalidations of tags (30 s TTL) and conditional page revalidations answered 304 count nothing. What remains to check in the run is that no page changes upstream between acts; a pypi project page that did would be re-fetched, legitimately. The pinned requirements keep that rare, and if it happens in practice assertion 2 is restated per result: 0 bytes for rows whose Act 2 has no `miss`.
3. Emptying BuildKit's state and disconnecting a network through the mounted socket work the same on Docker Desktop (macOS) and on Linux.
4. `ghcr.io/astral-sh/uv`, the chosen quay.io image and ECR Public's copy of `python:3.13-slim` are served anonymously, and the ECR copy has the same index digest as Docker Hub's. ECR Public throttles anonymous bursts per IP with 429; Act 1's one retry and the README cover it.

## 13. Amendments after the drafting and the reviews (2026-09-25)

The plan was drafted code first and run live before it was written down; these are the decisions that changed this document, all applied in place above.

1. **Product fix, the plan's Task 1.** The first live run showed Act 3 taking minutes: when the route to an upstream disappears, a pooled HTTP/2 connection receives no FIN or RST and stays in the pool, and each attempt of a revalidation waited the 30 s header timeout on it (a page: three attempts, 91 s). The upstream client now sends an HTTP/2 PING after 5 s with no frame and closes the connection if no answer comes within 15 s (Go's default: a shorter wait would close healthy connections on slow links), and closes an upstream's idle connections after a transport error. The step-1 spec §7.1 and §13.2 are amended accordingly. Act 3 went from 2m47s to about 20 s for the rows that meet a dead connection.
2. The workload file is read with `yaml.v3` (already required); it has no `repos:` key.
3. Figures are per format, not per workload's repos (§7.4); the oci row carries every build's image traffic.
4. Act 3 invalidates every repo after the cut, so that stale answers happen whatever the TTLs; images pinned by digest answer hit, pages and raw files stale.
5. The honesty check (§10, assertion 5) and the `requests` field.
6. Disk is read from `kissmirror_disk_free_bytes`; one base image for every workload.
7. BuildKit's state is emptied in place rather than the container recreated, which would need host paths.
8. `[worker.oci] networkMode` and `[dns]` in `buildkitd.toml`; the `gcr.io` mirror (crane comes from there).
9. Dedup is shown by crane pulling ECR's copy as a second client; a second `FROM` cannot show it.
10. The dashboard is published by a relay, `front`, so that it stays up in Act 3.
11. `total` is each act's wall time; acts carry `seconds`; the figures pass is waited for after Act 1 and not counted in the act's time.
12. `run.sh`: port check, INT and TERM forwarded to the runner's container (retried until it exists, traps set before compose starts, with or without a TTY), a tolerant `down`, fixed container names; SELinux and userns options; rootless Docker is out.
13. The PING timeout is 15 s, not 3 s: a PING's answer can queue behind a large body on a slow link, and a lost PING closes every stream of the connection.
