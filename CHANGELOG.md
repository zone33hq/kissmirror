# Changelog

Every change a KissMirror user will notice, written for them. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions
follow [Semantic Versioning](https://semver.org/): before 1.0, a minor release
may break what a major one would, and its "Upgrade notes" say how to move.
`RELEASING.md` says how an entry becomes a release.

## [Unreleased]

### Added

- `/robots.txt` answers `Disallow: /`, without credentials: search engines
  stop crawling a public instance's repos, `/_status` and `/_mcp`.

### Fixed

- A PyPI upstream page whose links lead back to the page itself, through a
  `<base href>` or with its host written in another case, no longer lists
  that page as a file: installing it would have downloaded the HTML page
  under a distribution's name.

## [0.1.0] - 2026-12-14

The first public release. Everything below is new.

### Added

- Pull-through caches for raw files, PyPI, npm, Docker/OCI, apt, RPM, apk
  and Maven, from a catalogue of built-in repositories (Docker Hub, GHCR,
  ECR Public, Debian, Ubuntu, the RPM distributions, Alpine, Maven Central
  and more) that `kissmirror init` lists and `kissmirror presets` describes
  with the hosts each reaches. Fifty requests for one file cost one
  download, and every reader streams it while it arrives. When an upstream
  fails, the copy held is served. OCI layers are stored once, whatever
  registry they came through.
- Hugging Face Hub pull-through, experimental: huggingface_hub, transformers,
  datasets, the hf CLI, vLLM and Ollama run through it in the client matrix.
- Hosted repositories for raw, PyPI, npm and OCI: publishing with the
  ordinary clients (twine, uv, poetry, npm, pnpm, yarn, docker, podman,
  buildx, crane, ORAS, Helm, cosign), immutable versions unless a repo
  allows overwrite, tombstones for deleted keys, PyPI yank, and retention
  rules with holds (`kissmirror retention`, `hold`, `release`).
- Client guides on the dashboard, at `/_guides/` and from
  `kissmirror client-config`: the configuration for each client, with a
  token variant and a check that traffic goes through the mirror. Each
  snippet is run verbatim by a row of the client matrix. Nexus's
  `/repository/<name>/` URLs are accepted for PyPI, npm and Maven.
- Users, service accounts, groups with per-repo grants, and tokens that can
  be capped at read, limited to some repos and given an expiry. They are
  managed with `kissmirror user`, `sa`, `group` and `token` through an
  admin listener that is loopback-only, and moved between instances with
  `kissmirror auth export` and `import`. `kissmirror access` shows anyone's
  effective rights.
- The admin UI at `/_admin/`, for a signed-in administrator: identities,
  tokens, cached and hosted objects, the audit log.
- A hash-chained audit log of every write under `audit/`, copied to the
  server's log for a SIEM; `kissmirror audit verify` checks the chain.
- The dashboard, with per-repo figures, upstream health and an hourly curve;
  `/_status` as JSON, `/_metrics` for Prometheus and a Grafana board in
  `contrib/grafana/`. `dashboard: public`: anyone can watch the dashboard's
  figures while pulls keep needing a token; no package name is shown.
- A read-only MCP endpoint at `/_mcp` for agents holding a token: status,
  events, repos, cached objects and guides, plus rights and audit records
  for an administrator's token.
- Space management: `cleanup.max_size`, `unused_days` and `min_free`, and a
  pass-through mode that keeps builds working when the disk is full.
  `kissmirror index verify`, `rebuild` and `restamp` check and repair a data
  directory offline.
- Tunnel repos: KissMirror can open HTTPS tunnels (CONNECT) to an allowlist
  of hosts written in the configuration, for the accounts granted the repo by
  name, so that an isolated network needs one way out. Off unless
  `tunnel.listen` and a tunnel repo are configured. With a tunnel repo
  configured, `/_metrics` also requires read on every tunnel repo by name.
  `kissmirror tunnel ls` and the admin UI's Tunnels page list the tunnels
  open now, since revoking a token does not close one. `kissmirror tunnel
  check <host> --as <account> --from <address>` explains, without
  connecting, why a host is or is not reachable.
  `kissmirror presets --config <file>` lists the hosts of the tunnel repos
  under the catalogue's, for the outbound rule, and `kissmirror init
  --formats tunnel` prints a gateway instance: the tunnel listener and one
  placeholder tunnel repo, no mirror. The MCP `repos` tool lists tunnel repos
  with their hosts, to whoever may see them. The dashboard shows the tunnels
  open and their volume, and `/_status` entries for tunnel repos carry
  `"type": "tunnel"` and a `tunnel` object with those figures. Each tunnel
  repo's guide has snippets for curl, wget, Python, Go, git and ACME clients.
- Defences a browser, an upstream and a guesser meet: every answer of a
  repo carries `Content-Security-Policy: default-src 'none'; sandbox` and
  `X-Content-Type-Options: nosniff`, so a file fetched through a proxy repo
  cannot run as the admin UI's origin. A container registry's credentials go
  only to a token realm on the registry's own host or on a host listed in
  the upstream's `token_realms` (the `docker.io` preset lists
  `auth.docker.io`; GitLab's registry needs `gitlab.com`). Failed sign-ins
  are counted per address (per /64 for IPv6) and per account, a success
  forgives only its own account's attempts, and one account holds at most
  five admin UI sessions. At most 64 index pages are fetched from upstreams
  at once. `kissmirror audit verify` fails on an audit log with no record,
  what a wiped log looks like, unless `--allow-empty`; `serve` logs the
  chain's `seq` and `head` at start.
- A redirect from an upstream cannot reach this machine or its link: a
  host the configuration does not name is refused loopback, unspecified
  and link-local addresses (the admin API, cloud metadata).
- An image pulled through one container repo, then through `ecr-public`, is
  served: ECR Public answers 401 to every HEAD of a blob, so the blob is
  downloaded through `ecr-public` rather than taken for refused.
- Release builds: Linux amd64 and arm64 archives, `.deb` and `.rpm`
  packages with a systemd unit, and a multi-arch image at
  `ghcr.io/zone33hq/kissmirror`, each signed, with provenance and an SBOM.
  `SECURITY.md` says how to verify them. Each carries
  `THIRD_PARTY_LICENSES`, the licences of Go and of every module built into
  the binary, beside `LICENSE` and `NOTICE` (in `/usr/share/doc/kissmirror/`
  in the packages and the image).
