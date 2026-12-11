# Changelog

Every change a KissMirror user will notice, written for them. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions
follow [Semantic Versioning](https://semver.org/): before 1.0, a minor release
may break what a major one would, and its "Upgrade notes" say how to move.
`RELEASING.md` says how an entry becomes a release.

## [Unreleased]

### Added

- `dashboard: public`: anyone can watch the dashboard's figures while pulls
  keep needing a token; no package name is shown.
- Release builds: Linux amd64 and arm64 archives, `.deb` and `.rpm`
  packages, and a multi-arch image at `ghcr.io/zone33hq/kissmirror`, each
  signed, with provenance and an SBOM. `SECURITY.md` says how to verify them.
  Each carries `THIRD_PARTY_LICENSES`, the licences of Go and of every
  module built into the binary, beside `LICENSE` and `NOTICE` (in
  `/usr/share/doc/kissmirror/` in the packages and the image).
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

### Fixed

- `kissmirror presets` lists `auth.docker.io` among Docker Hub's hosts: a
  firewall built from the list let the registry through but not its token
  realm, so no image could be pulled.

- `kissmirror audit verify` fails on an audit log with no record, which is
  what a wiped log looks like, instead of answering "ok: 0 records"; pass
  `--allow-empty` when an empty log is expected. `serve` logs `audit log
  opened` with the chain's `seq` and `head` at start, so that a log
  collector sees a chain that started over.

- At most 64 index pages (PyPI project pages, npm documents, tags, …) are
  fetched from upstreams at once; further requests wait their turn. A burst
  of requests for many different packages could otherwise hold up to 64 MiB
  of memory each.

- The sign-in rate limit can no longer be reset by signing in to another
  account, or by using a valid tunnel token: a success forgives only its own
  account's failed attempts from that address. Failed sign-ins are also
  counted per account, whatever the address (after 20, further attempts are
  spaced ten seconds apart, except from addresses the account has signed in
  from), and IPv6 clients are counted per /64. One account holds at most
  five admin UI sessions, so signing in repeatedly no longer signs other
  people out.

- A container registry's credentials go only to a token realm on the
  registry's own host, or on a host listed in the upstream's new
  `token_realms` key (the `docker.io` preset lists `auth.docker.io`), and a
  401 from a file host or a redirect target is no longer answered with a
  token request: such a host could name a realm and receive the credentials.
  Upgrade note: a private registry with credentials whose realm is on
  another host (GitLab's `registry.gitlab.com` uses `gitlab.com`) needs
  that host in `token_realms`; until then it is asked anonymously, and the
  error says so.

- Every answer of a repo now carries `Content-Security-Policy: default-src
  'none'; sandbox` and `X-Content-Type-Options: nosniff`: an HTML or SVG file
  fetched through a proxy repo could otherwise run scripts as the admin UI's
  origin in the browser of a signed-in administrator who opened it.

- An image pulled through one container repo, then through `ecr-public`, is
  served again: ECR Public answers 401 to every HEAD of a blob, which
  KissMirror took for a refusal, so the second pull failed with "unknown
  blob". The blob is now downloaded through `ecr-public` instead.
