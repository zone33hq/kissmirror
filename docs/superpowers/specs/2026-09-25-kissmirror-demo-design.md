# KissMirror demo: three acts through one mirror, and a live acceptance run

Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§6.3 the lookup and its stale answer, §11.3 the dashboard, §11.4 the metrics, §13.2 item 4 "with the upstream unreachable, warm installs succeed"), the step-2 spec `2026-09-24-kissmirror-oci-design.md` (§6.1 layer dedup, §7.3 rate limits, §10 and §15 the BuildKit mirror form) and the step-3 spec `2026-09-25-kissmirror-admin-ui-design.md` (the dashboard this demo points at). This step changes no product code.

---

## 1. Goal

Someone who has just cloned the repository types one command and watches real builds (a container image, Python packages, a release tarball, and each format as it lands) pull through KissMirror three times: cold, warm, and with the mirror cut off from the internet. The builders have no route to the internet at any point, so every byte they receive came through the mirror. A final scoreboard shows, per format and per act, the time taken, the bytes fetched from the internet and the hit rate. The same run, in a quick form, is a live acceptance test that runs nightly.

It is a showcase first. It depends on the real internet, so it is never a pull-request gate; the offline matrix (`test/e2e`) remains that.

## 2. Principles

- **Nothing in the numbers is borrowed from another cache.** BuildKit keeps its own layer and content cache; if it survived from one act to the next, the warm act would measure BuildKit, not KissMirror. Every act therefore starts with a new buildkitd on an empty state volume, and builds with `--no-cache`.
- **The builders never have internet.** BuildKit, and the `RUN` steps that share its network namespace, sit on an internal network. KissMirror is the only container on both that network and the egress network. The claim "every byte came through KissMirror" is enforced by the topology, not by configuration that could leak.
- **The cut is real.** Act 3 disconnects KissMirror from the egress network. Nothing is simulated.
- **Formats are plugins of the demo.** The runner discovers which formats the running KissMirror serves and which workloads exist. A new format adds one workload directory; neither the runner nor this spec changes.
- **The topology is readable.** `compose.yaml` is the reference for "KissMirror in front of BuildKit on an isolated network"; the runner does only what compose cannot: reset BuildKit between acts, cut the network, time the jobs, read the metrics and draw the UI.

## 3. Scope

In: `demo/` (compose file, KissMirror and BuildKit configuration, the runner, the workloads for oci, pypi and raw, and for npm and Maven if those formats are on `main` when the plan is written), the terminal UI and scoreboard, `summary.json`, a VHS tape for a README recording, a live acceptance test, `make` targets.

Out: a web UI of the demo's own (KissMirror's dashboard is the browser view), running without Docker, Windows without WSL2, a no-clone one-liner (§11), timing assertions, any product change.

## 4. Layout

```
demo/
  run.sh                     entry point
  compose.yaml
  kissmirror.yaml            built-in repos, a raw repo for the Go toolchain, log.requests: errors
  buildkitd.toml             registry mirrors to kissmirror
  demo.tape                  VHS script for the README recording
  .gitignore                 out/
  runner/                    Go, standard library only; package main
    Dockerfile               runner + docker CLI + buildctl
  workloads/
    oci/    workload.yaml  Dockerfile
    pypi/   workload.yaml  Dockerfile  requirements.txt  requirements-quick.txt
    raw/    workload.yaml  Dockerfile
  out/                       logs/<act>-<job>.log, summary.json (not committed)
```

The runner is in the main module (`github.com/jonhicks/kissmirror/demo/runner`) and imports nothing outside the standard library, so `go.mod` does not change. The Prometheus text parser of `test/bench/loadgen/promdelta.go` is copied into the runner, not imported: `loadgen` is a `main` package, and the demo must not tie the bench's code to its own.

## 5. Topology (`compose.yaml`)

| Service | Image | Networks | Notes |
|---|---|---|---|
| `kissmirror` | built from `contrib/docker/Dockerfile` (the checkout under test) | `builders`, `egress` | publishes `127.0.0.1:${KISSMIRROR_DEMO_PORT:-8080}:8080`; data in the volume `kissmirror-demo-data`; configuration `demo/kissmirror.yaml` |
| `buildkit` | `moby/buildkit`, pinned by digest | `builders` | privileged; `buildkitd.toml` mounted; state in the volume `buildkit-demo-state`, recreated each act; listens on `tcp://buildkit:1234` inside `builders` |
| `demo` | built from `demo/runner/Dockerfile` | `builders` | mounts `/var/run/docker.sock` and `demo/` (workloads read-only, `out/` read-write); started with `compose run`, not `up` |

Networks: `builders` is `internal: true` (no route out); `egress` is a normal bridge network.

`buildkitd.toml` sends each registry to the mirror in the form the OCI spec's §15 settled on (BuildKit prepends `/v2` to a mirror's path itself):

```toml
[registry."docker.io"]
  mirrors = ["kissmirror:8080"]
[registry."ghcr.io"]
  mirrors = ["kissmirror:8080/ghcr"]
[registry."quay.io"]
  mirrors = ["kissmirror:8080/quay"]
[registry."public.ecr.aws"]
  mirrors = ["kissmirror:8080/ecr-public"]
[registry."kissmirror:8080"]
  http = true
```

If a mirror answers badly BuildKit falls back to the registry itself; on the `builders` network that fallback cannot connect, so a mirror failure is a build failure, as it must be.

`kissmirror.yaml` keeps the built-in repos and adds one raw repo, `golang`, whose upstream is `https://dl.google.com/go/`. It sets `log.requests: errors` so that the container's log holds what went wrong and nothing else.

## 6. Workloads

A workload is a directory `demo/workloads/<name>/` with a `Dockerfile` (and whatever it copies) and a `workload.yaml`:

```yaml
format: pypi                       # matched against the formats /_status reports
title: "numpy pandas scipy pyarrow (pip + uv)"
repos: [pypi]                      # whose counters make this row; oci lists every oci repo it uses
full:
  args: { REQUIREMENTS: requirements.txt }
quick:
  args: { REQUIREMENTS: requirements-quick.txt }
```

Build arguments may use `{{.Mirror}}` (`http://kissmirror:8080`) and `{{.MirrorHost}}` (`kissmirror:8080`). The runner builds each workload with `buildctl --addr tcp://buildkit:1234 build --frontend dockerfile.v0 --no-cache`, the directory as context, the arguments as `--opt build-arg:`, and output discarded: the build succeeding is the assertion.

The workload file is parsed by a small hand-written reader of this fixed shape (flat keys, one level of maps), so that the runner needs no YAML dependency.

Initial workloads:

| Name | Full | Quick | What it shows |
|---|---|---|---|
| `oci` | stages `FROM python:3.13-slim` (Docker Hub), `FROM public.ecr.aws/docker/library/python:3.13-slim` (the same image through ECR Public), `COPY --from=ghcr.io/astral-sh/uv`, one quay.io image; every reference pinned by manifest-list digest | Docker Hub and ghcr stages only | several registries through one mirror; the Hub and ECR copies are the same blobs, stored once (`kissmirror_blob_dedup_saved_bytes`) |
| `pypi` | numpy, pandas, scipy, pyarrow, pinned, installed once with pip and once with uv, from a base image pulled through the mirror | `requests` with pip | large wheels; two clients sharing one cache |
| `raw` | the Go toolchain tarball for the build platform from the `golang` repo, checked against its published sha256 | the same | a generic file proxy |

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

`run.sh` checks for `docker` and `docker compose` (v2), builds the images, removes the previous run's KissMirror volume so that Act 1 is cold, starts `kissmirror`, runs `docker compose run --rm demo <flags>`, and, without `--keep`, brings the stack down at the end. Its exit code is the runner's.

### 7.2 Preflight (exit code 2)

- The Docker socket answers; the runner's container can see the `kissmirror` and `buildkit` services.
- KissMirror's `/_health` answers.
- Free disk on the Docker data root covers the estimate: 3 GB for a full run, 1 GB for quick.
- KissMirror reaches the internet: `/_status` after one request each to the `pypi` and `docker` repos shows the upstreams up.
- The Docker Hub pull budget (`kissmirror_upstream_ratelimit_remaining` for Docker Hub, when present) covers the oci workload's manifest pulls; otherwise the runner says how long until it resets and stops.
- Workload discovery: the formats of the enabled repos in `/_status` (each repo carries its `format`) against the workload directories. A workload whose format is not served, and a served format with no workload, go to the "coming next" line; neither is an error.

### 7.3 Acts

For each act the runner recreates `buildkit` with an empty state volume, waits until `buildctl debug workers` answers, snapshots `/_metrics`, runs every workload in parallel, snapshots `/_metrics` again, and records the deltas per row.

| Act | KissMirror | Retries | Proves |
|---|---|---|---|
| 1 cold | empty store, internet on | a failed job is retried once (the internet may be flaky); the retry is recorded | the mirror fills from every upstream |
| 2 warm | filled, internet on | none | every content byte comes from the store |
| 3 cut | filled, disconnected from `egress` (`docker network disconnect`) | none | builds pass with no internet; tag lookups answer stale |

A failure in Act 2 or 3 is a KissMirror defect; that is what the demo exists to show, so it is never retried.

The runner reconnects KissMirror to `egress` on every exit path (normal end, failure, SIGINT, SIGTERM), before it prints anything else.

### 7.4 What an act measures, per row

From the `/_metrics` deltas, restricted to the row's repos:

- **from internet**: `kissmirror_upstream_bytes_total` (labels `repo`, `upstream`), which counts body bytes only: a tag revalidation by HEAD and a 304 add nothing.
- **requests by result**: `kissmirror_client_requests_total` (labels `repo`, `format`, `result`), results hit, miss, stale, notfound, passthrough, denied, error; the hit rate is (hit + stale) / all.
- **Docker Hub pulls**: the drop in `kissmirror_upstream_ratelimit_remaining` (labels `repo`, `upstream`), when the upstream reports one.
- **dedup**: `kissmirror_blob_dedup_saved_bytes` at the end of the act (a gauge, not a delta).

The time is the job's wall-clock time, measured by the runner.

## 8. Terminal UI

Plain ANSI escapes, no TUI library.

- First line: `KissMirror demo — dashboard: http://localhost:8080/`.
- Per act, a header, then one line per job: a spinner, the elapsed time, and a live "from internet" counter read from `/_metrics` every 500 ms. In Act 2 and Act 3 the audience watches it stay at 0 B. A finished job collapses to `✓ 58s`; a failed one to `✗`, followed by the last 30 lines of its log and the log's path.
- At the end, the scoreboard:

```
             cold     warm    cut      from internet
  oci       1m42s      9s      9s     612 MB → 0 B → 0 B
  pypi        58s      6s      6s     187 MB → 0 B → 0 B
  raw         21s      2s      2s      71 MB → 0 B → 0 B
  total     3m01s     17s     17s     870 MB → 0 B → 0 B
  hits               100 %   100 %    (act 3: 12 stale tag lookups)
  Docker Hub pulls used: 6 in act 1, 0 after
  Layers shared between registries: 48 MB stored once

  npm · apt · rpm · apk · maven — coming next
```

The last line lists the formats the step-1 spec §14 plans that neither KissMirror nor a workload provides yet.

Without a TTY (CI, `--quick` in the live test), the spinner and live counter are replaced by one plain line per event (job started, job finished, act finished), and the scoreboard is printed the same way.

The browser view is KissMirror's own dashboard at `/`, which shows the same figures per repo while the run goes on. The demo adds no page of its own.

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
      "rows": [
        {
          "workload": "pypi", "format": "pypi", "ok": true, "retried": false,
          "seconds": 58.2, "upstream_bytes": 196083712,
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

`complete` is false when the run stopped early (a preflight failure, a signal); the acts that ran are still recorded.

## 10. Testing and acceptance

**Runner unit tests** (plain `go test ./demo/runner/`, offline, run with the rest of `make test`): the deltas and rows computed from fixed `/_metrics` texts; workload discovery against a fake `/_status`, including the "coming next" line; the workload file reader; the scoreboard and the non-TTY output against golden text; the reconnect running on every exit path (with a fake `docker` on `PATH`).

**Live acceptance** (`test/live/demo_test.go`, build tag `live`, `make e2e-demo`): runs `demo/run.sh --quick` without a TTY and asserts on `summary.json`:

1. `complete` is true and every row is `ok` in all three acts.
2. `upstream_bytes` is 0 for every row in Act 2 and in Act 3.
3. In Act 3, no row has an `error` result, and at least one `stale` result exists across the rows (the cut happened and the stale answer carried the tag lookups).
4. When run in full mode (`KISSMIRROR_DEMO_FULL=1`), `dedup_saved_bytes` is above 0 after Act 1.

Times are reported in the test log, never asserted. The test skips without Docker or the network, unless `KISSMIRROR_E2E_REQUIRE=1`, as the other live suites do. It runs nightly with them and never blocks a pull request.

**Make targets**: `make demo` (full run), `make e2e-demo` (the live test).

**Before a release**: a full run by hand, and the recording regenerated with `vhs demo/demo.tape`, whose output (`docs/demo.gif`) the README embeds.

## 11. Later, not in this step

Once a release publishes the KissMirror and runner images to a registry, check that the same `compose.yaml`, with the workloads baked into the runner image, can be published as an OCI artifact (`docker compose publish`) and started with `docker compose -f oci://…/kissmirror-demo up` without a clone. If it can, the README gets that one-liner; the compose file stays the single description of the topology.

## 12. Assumptions to check while drafting the plan

1. The `raw` format follows `dl.google.com`'s redirects, or the upstream URL needs to be the final host. The workload is adjusted, not the product.
2. Act 2 fetches no body bytes. Checked against the code on 2026-09-25: `kissmirror_upstream_bytes_total` counts body bytes only, so the HEAD revalidations of tags (30 s TTL) and conditional page revalidations answered 304 count nothing. What remains to check in the run is that no page changes upstream between acts; a pypi project page that did would be re-fetched, legitimately. The pinned requirements keep that rare, and if it happens in practice assertion 2 is restated per result: 0 bytes for rows whose Act 2 has no `miss`.
3. Recreating the `buildkit` service and disconnecting a network through the mounted socket work the same on Docker Desktop (macOS) and on Linux.
4. `ghcr.io/astral-sh/uv`, the chosen quay.io image and ECR Public's copy of `python:3.13-slim` are served anonymously, and the ECR copy has the same layer digests as Docker Hub's.
