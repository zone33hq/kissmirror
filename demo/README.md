# KissMirror demo

One command, real builds, three times through one KissMirror:

```
./demo/run.sh            # full run: a few minutes, some 250 MB from the internet
./demo/run.sh --quick    # small workloads (CI, slow connections)
./demo/run.sh --keep     # leave KissMirror running afterwards, on the internet again
./demo/run.sh down       # remove the containers, networks and volumes
```

- **Act 1, cold**: KissMirror starts empty and fills from every upstream.
- **Act 2, warm**: the same builds; every byte comes from KissMirror's store.
- **Act 3, cut**: KissMirror is disconnected from the internet (a real
  `docker network disconnect`), every cached tag, page and file is marked for
  revalidation, and the same builds pass anyway, answered from the store.

After the scoreboard, in a terminal, the stack stays up so that the dashboard
(`http://localhost:8080/`) can still be read: press Enter (or Ctrl-C) to stop
the demo and remove everything. Without a terminal (CI, a pipe) it is removed
at once; `--keep` leaves it running until `./demo/run.sh down`.

The builders never have a route to the internet: BuildKit sits on an internal
network where KissMirror is the only way out (`compose.yaml`). Before every
act BuildKit is restarted on an empty state volume and builds with
`--no-cache`, so no figure is borrowed from BuildKit's own cache.

While it runs, KissMirror's dashboard is at <http://localhost:8080/>
(`KISSMIRROR_DEMO_PORT` changes the port), Act 3 included: a small relay on
the builders network publishes the port, so cutting KissMirror's way out does
not cut the browser's way in. At the end the runner prints a scoreboard —
time, bytes from the internet and hit rate per format and act, the total
being each act's wall time — and writes `demo/out/summary.json`; each build's
log is in `demo/out/logs/`.

Needs Docker with the compose v2 plugin (Docker Desktop, OrbStack or Linux;
not rootless Docker, since BuildKit runs privileged), 3 GB free for a full
run, and the internet. Exit codes: 0 all good, 1 a build failed (in Act 2 or
3 that is a KissMirror defect), 2 the preflight failed or the port is taken.

ECR Public and Docker Hub limit anonymous pulls per address. From a busy
network (an office, a CI runner) Act 1 may meet the limit: the runner retries
a failed Act 1 build once and says which registry refused; if the retry fails
too, run again later.

## Workloads

One directory per format under `workloads/`: a `Dockerfile` and a
`workload.yaml` giving the format, a title and the build arguments of the full
and the quick run (`{{.Mirror}}` and `{{.MirrorHost}}` expand to KissMirror's
address). The runner builds a workload when KissMirror serves its format; a
new format adds a directory, and neither the runner nor the compose file
changes.

| Workload | What it shows |
|---|---|
| `oci` | python, uv, busybox and crane from Docker Hub, ghcr.io, quay.io and gcr.io, and ECR Public's copy of the python image stored once beside Docker Hub's |
| `pypi` | numpy, pandas, scipy and pyarrow installed with pip and again with uv: two clients sharing one cache |
| `raw` | the Go toolchain from `dl.google.com`, checked against its sha256 |

`make e2e-demo` runs the quick demo as a live acceptance test and asserts on
`summary.json` (`test/live/demo_test.go`).

The runner is a Go program (`runner/`) that runs in a container of its own,
as root and with the host's Docker socket mounted: it stops and starts
BuildKit, empties its volume and disconnects KissMirror from the network, so
it has the run of the Docker daemon, as `docker` itself does. It touches only
what is named `kissmirror-demo*`. A run starts by removing whatever a previous
run left, a stack kept with `--keep` included (and its cache with it), since
Act 1 must start cold. `go test ./demo/runner/` tests the runner with a fake
`docker` and `buildctl`. To
build it on the host, write the binary where the repository ignores it:
`go build -o bin/demo-runner ./demo/runner`.
