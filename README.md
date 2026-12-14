# KissMirror

A pull-through cache and artifact repository for PyPI, npm, Docker/OCI, apt,
RPM, apk, Maven, raw files and, experimental, the Hugging Face Hub. One
static Go binary, one data directory, one YAML file kept in git. No quotas,
no telemetry, no licence key: Apache-2.0, every feature in the one build.

Point your CI at it and builds keep passing when the upstream is down, fifty
jobs asking for the same file cost one download, a full disk slows builds
down but never breaks them, and the store is plain files on disk, each with
a JSON sidecar saying where it came from.

## Quickstart

```sh
docker run -d --name kissmirror -p 127.0.0.1:8080:8080 -v kissmirror-data:/data \
  --stop-timeout 50 ghcr.io/zone33hq/kissmirror
```

Out of the box anyone who reaches the port can pull through it (the built-in
`anonymous` group reads every proxy repository), so the quickstart binds to
loopback. Before opening it to a network, close that group in the admin UI
or read [Limits](#limits-as-of-this-release).

Open <http://localhost:8080/>: the dashboard shows every repository, its
figures, and a guide per client. Out of the box two repositories are on,
`pypi` from pypi.org and `docker` from Docker Hub. To point pip at a mirror
running at `http://mirror.example:8080`:

```ini
# /etc/pip.conf (system), ~/.config/pip/pip.conf (user) or $VIRTUAL_ENV/pip.conf
[global]
index-url = http://mirror.example:8080/pypi/simple/
trusted-host = mirror.example
```

That snippet is part of the pip guide that
`kissmirror client-config pypi --env pip --host http://mirror.example:8080`
prints (without `--host`, the guide names the `listen` address). The same
command prints the guides for uv, poetry, a Dockerfile, GitLab CI, GitHub
Actions or Jenkins, and Docker Engine's is
`kissmirror client-config docker --env dockerd`.

Releases ship Linux amd64 and arm64 archives, `.deb` and `.rpm` packages
with a systemd unit, and the image above. The `edge` image tag is built from
the tip of `main` after each passing CI run: it is for testing, not for
production. From source: `go build ./cmd/kissmirror && ./kissmirror serve
--data ./data` (Go 1.26, no C compiler).

KissMirror runs on Linux. It also builds and runs on macOS for development;
there the store needs a case-sensitive filesystem: use Docker, or add
`--allow-case-insensitive-fs` to look around. Other systems are not
supported.

## Formats

| Format | Proxy | Hosted | Clients the test matrix runs |
|---|---|---|---|
| raw | yes | yes | curl, wget, a Dockerfile download step |
| PyPI | yes | yes | pip, uv, poetry, twine; GitLab CI, GitHub Actions, Jenkins |
| npm | yes | yes | npm, Yarn 1 and berry, pnpm, Bun |
| Docker / OCI | yes | yes | Docker Engine, containerd, podman, skopeo, BuildKit and buildx, kaniko; crane, ORAS, Helm and cosign for hosted repos |
| apt | yes | later | apt on Debian and Ubuntu; Docker CE, Microsoft, PostgreSQL, NodeSource, Launchpad PPAs, CUDA, the NVIDIA container toolkit, ROCm |
| RPM | yes | later | dnf on Rocky, AlmaLinux, CentOS Stream, Fedora, Oracle, UBI and Amazon Linux 2023; EPEL, Docker CE, Microsoft, PostgreSQL, NodeSource, HashiCorp |
| apk | yes | later | apk on Alpine, Wolfi and Chainguard |
| Maven | yes | later | Maven, Gradle, sbt; Central, Google, the Gradle plugin portal |
| Hugging Face Hub | yes, experimental | no | huggingface_hub, transformers, datasets, the hf CLI, vLLM, Ollama |

Every row above is a real client run against a real KissMirror in
`test/e2e/matrix.yaml`, and every snippet a guide shows is one of those rows.
The Hugging Face format is new in this release and marked experimental until
it has been through a release cycle.

## Configuration

`kissmirror init` prints a starter file that lists every built-in repository,
commented out; a repository exists once its name is under `repos:`.
`kissmirror presets` lists each one's upstream and the hosts it reaches,
which is the list a firewall rule needs.

```yaml
listen: ":8080"
data: /var/lib/kissmirror
repos:
  pypi:
  docker:
  ghcr:
  debian:
  internal-pypi:                 # a company index behind basic auth
    format: pypi
    upstreams:
      - name: nexus
        url: https://nexus.corp.example/repository/pypi-internal/simple/
        auth: { username: ci, password_file: /etc/kissmirror/nexus.pw }
cleanup:
  max_size: 200GiB               # then the least recently used goes first
  unused_days: 90
```

Everything else has a tested default. `kissmirror config check` validates a
file before a restart, and `kissmirror config show` prints what the running
defaults resolve to.

## Pointing clients at it

The guides on the dashboard, and `kissmirror client-config <repo> --env <client>`,
give the exact configuration for each client, with a token variant for
closed repositories and a check that traffic really goes through the mirror.
They cover what people most often get wrong: Docker's `registry-mirrors`
applies to Docker Hub only, so other registries go through containerd's
`hosts.toml` or podman's `registries.conf`; `mirrorlist=` and `metalink=`
bypass a mirror and are replaced by a fixed `baseurl`.

A CI moving off Nexus can keep its URLs: the `/repository/<name>/` shapes
Nexus uses for PyPI, npm and Maven are accepted as aliases of the
repository's own path.

## Operating it

- **The data directory is the whole state.** Store, sidecars, index,
  identities under `auth/` and the audit log under `audit/`. Copy it with
  `rsync -a` or `cp -a`; the index is rebuilt from the store when missing,
  and `kissmirror index verify` checks one offline. `auth/`, `audit/` and
  hosted repositories are the parts that cannot be fetched again, so back
  those up. [docs/ARCHITECTURE.md](./docs/ARCHITECTURE.md) has the layout,
  how upgrades work and what to back up.
- **Endpoints.** `/_health` answers `ok`, and 503 while draining; `/_status`
  is the dashboard as JSON; `/_metrics` is Prometheus (`kissmirror_*`), with
  the Grafana board in `contrib/grafana/`; `/_guides/` are the client guides.
- **Identities are runtime state**: users, service accounts, groups and
  tokens are managed with `kissmirror user`, `sa`, `group` and `token`,
  through a second listener that is loopback-only and unauthenticated on
  purpose. A signed-in administrator gets the admin UI at `/_admin/`. Every
  write is in a hash-chained audit log that `kissmirror audit verify` checks.
- **MCP for agents.** `/_mcp` is a read-only Model Context Protocol endpoint
  on the main listener, always on and token-only: an agent can ask for the
  instance's status, events, repos, cached objects and client guides, and an
  administrator's token also gets effective rights and audit records. It
  shows only the repos the token may read and changes nothing.
- **A public dashboard.** `dashboard: public` (beside `true` and `false`)
  shows anyone each proxy repo's figures (sizes, counters, hit ratio, the
  hourly curve, upstream health) and the guides of repos whose upstreams are
  all presets, while pulls, listings, search, `/_status` and `/_metrics` keep
  following read rights. No package name, upstream error or event is shown
  to a viewer who cannot read the repo; hosted and tunnel repos are never
  shown. For a screen in an office or a public demo.
- **Space.** `cleanup.max_size`, `unused_days` and `min_free` bound the cache;
  hosted repositories have retention rules (`kissmirror retention plan`).
  When the disk is full the mirror passes requests through instead of failing
  them.
- **Shutdown.** SIGTERM drains: the health check goes 503, in-flight
  downloads get a grace period, then the process exits. The systemd unit in
  `contrib/systemd/` and the Dockerfile in `contrib/docker/` carry the
  hardening.
- **Logs** are JSON, one line per request, with the actor.

## Tunnel repos

A machine with no route to the internet gets its packages through the
mirror, but not the rest: a payment API, an object storage endpoint, an ACME
directory. A tunnel repo is a named list of such hosts in the same YAML
file. An account granted the repo may open an HTTPS tunnel (`CONNECT`) to
those hosts through a separate tunnel listener (`tunnel.listen`), and to
nothing else. KissMirror relays the bytes without reading them, checks the
address it dials (never loopback or link-local, and private ranges only with
`allow_private`), and logs who reached what, for how long and how much. Nothing is allowed until it is written: with no tunnel repo
there is no tunnel listener. `kissmirror tunnel check` explains a decision,
and `kissmirror init --formats tunnel` prints a gateway configuration.

## Limits, as of this release

- One node, one process on the data directory. Multi-node operation is
  designed, not built.
- No group repository yet: a hosted and a proxy repository are two URLs.
  This is the next step.
- A change to the YAML file takes a restart. Identities and tokens do not.
- No LDAP or OIDC: identities are local to the instance.
- A download interrupted midway restarts from zero on the next request.
- Hosted repositories exist for raw, PyPI, npm and OCI; apt, RPM, apk and
  Maven are proxy only.
- Storage is the local filesystem. S3 is designed, not built.
- Readers are assumed to be on a trusted network: proxy repositories are
  readable anonymously unless a group says otherwise.
- A tunnel repo carries data out as well as in: an allowed host such as an
  object storage endpoint reaches every bucket on it, the attacker's included.
- Behind a shared front (a CDN that routes by the inner `Host` header) a
  tunnel to one tenant's name may reach another tenant: KissMirror sees
  neither header.
- A tunnel is not required to carry TLS: any protocol may run inside it, to
  the allowed host and port only.
- Revoking a token does not close a tunnel that is already open.
- Behind a TCP load balancer that does not keep the source address, a tunnel
  listener sees the balancer as its one client: `clients` and
  `max_tunnels_per_client` then apply to everyone at once.

## What KissMirror is not

- Not a vulnerability scanner: it serves what the upstream publishes,
  checked against the hashes the upstream publishes where there are any.
- Not a cluster: one process, one disk, no replication.
- Not configured through a UI: repositories live in the YAML file.

Other tools cover parts of the same ground. In scope only, as we understand
each project's own description:

| Project | Formats | Shape |
|---|---|---|
| KissMirror | the nine above, proxy; four hosted | one Go binary, local disk, SQLite index |
| Sonatype Nexus Repository | many, proxy, hosted and group | Java server, configured in its UI or REST API |
| JFrog Artifactory | many, remote, local and virtual | Java server with a database |
| Harbor | OCI images and artifacts | several services, PostgreSQL and Redis |
| zot | OCI images and artifacts | one Go binary |
| devpi | PyPI | Python server |
| Verdaccio | npm | Node.js server |
| Pulp | many, as plugins | Python services with PostgreSQL |

There is no benchmark of KissMirror against any of them; its own figures
are under [bench/results/](./bench/results/README.md).

## More

- `./demo/run.sh` builds real images three times through one KissMirror:
  cold, warm, and with the internet cut ([demo/README.md](./demo/README.md)).
- [docs/ARCHITECTURE.md](./docs/ARCHITECTURE.md): the store, sidecars, the
  SQLite index, fills, upgrades and backups.
- [CONTRIBUTING.md](./CONTRIBUTING.md), [SECURITY.md](./SECURITY.md),
  [LICENSING.md](./LICENSING.md): DCO sign-off, how to report a
  vulnerability, and what Apache-2.0 means here.
- [docs/VISION.md](./docs/VISION.md) is the intent this started from, and
  [docs/superpowers/](./docs/superpowers/README.md) holds the design of each
  step and the record of how it was built: the Go code in this repository
  was written by AI agents under a human architect, and says so.
