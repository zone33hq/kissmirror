# KissMirror: tunnel repos, an allowlist proxy for everything that is not a package

Status: approved on 2026-12-07. Written that day from a conversation about a production network with no internet access, reviewed against the code the same day; the architect ruled the eight decisions of §16 as drafted and the review's three additions (§16, rulings 9 to 11); ruling 12 was added while writing the plans. Plans V (config, authorisation, the listener) and W (observability, CLI, guides, the client matrix) implement it.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§2 the decisions that bind every step, §5.4 validation, §7.1 the upstream client and `egress`, §11 listeners, metrics and logs), the OCI spec `2026-09-24-kissmirror-oci-design.md` (§4.4 repo listeners), the admin UI spec `2026-09-25-kissmirror-admin-ui-design.md` (§4 the plain-HTTP warning), the auth spec `2026-09-25-kissmirror-auth-design.md` (§4.2 groups and grants, §6 authenticating requests, §8 the audit log), the hosted spec `2026-09-26-kissmirror-hosted-design.md` (§7 the `anonymous` rule), and the firewall spec `2026-09-25-kissmirror-firewall-design.md`.

---

## 1. Goal

A machine with no route to the internet already gets its packages and images from KissMirror. What it cannot get is the rest: the payment API its application calls, the object storage endpoint, the ACME directory that issues its certificate. Today the operator adds a second tool for that, usually Squid or tinyproxy, with its own configuration language, its own log and its own idea of who the client is.

A **tunnel repo** closes that gap. It is a named list of hosts, written in the same YAML file as the mirrors. A client that may read the repo may open an HTTPS tunnel (`CONNECT`) to one of its hosts, and to nothing else. KissMirror relays the bytes without reading them, and logs who reached what, for how long and how much.

With it, the firewall of an isolated network has one outbound rule: KissMirror.

## 2. Principles

- **Nothing is allowed until it is written.** A fresh instance has no tunnel repo and no tunnel listener. No built-in tunnel repo exists, and no grant covers one by default (§6.3). An instance that never configures one behaves exactly as before.
- **KissMirror never reads the traffic.** No TLS interception, no certificate authority to install on clients, no content rule. The decision is made on the host and port the client asks for, and on who asks.
- **A tunnel repo is a repo.** It has a name, lives under `repos:`, is granted to groups like any repo, appears on the dashboard, and is logged with the same `actor`. An operator learns nothing new to give a service account access to it.
- **The check is on the address dialled, not only on the name.** A hostname that resolves to a loopback, link-local or private address is refused, and the address that was checked is the one that is connected to (§7).
- **Every refusal says why.** The client gets one line naming the host and the reason; the log and the audit record carry the same reason.
- **`CONNECT` only.** Plain HTTP is not proxied, so there is nothing to parse after the request line and its headers.

## 3. Scope

In:
- The `tunnel` format: repos that list hosts (§4, §5).
- A tunnel listener that serves `CONNECT` and nothing else (§5).
- Access through the existing identities, tokens, groups and grants, plus an optional list of client networks per repo (§6).
- The address rules (§7), the limits and timeouts (§8).
- Request log, audit records, metrics, dashboard figures, the `tunnel ls` and `tunnel check` commands (§9).
- Guides and client matrix rows for curl, wget, Python `requests`, Go `net/http`, git and an ACME client (§10).

Out, in this order of likely value:
- Requiring the tunnel's first bytes to be a TLS ClientHello whose server name equals the host asked for. It ties the tunnel to TLS, but it does not stop a request for another tenant of the same CDN, and Encrypted Client Hello would defeat it. See §12.
- Chaining through `egress.proxy`, for a KissMirror that itself sits behind a corporate proxy. Until then a tunnel repo and an `egress.proxy` that applies to its hosts fail the start (§4.3).
- Built-in tunnel repos for common services (payment providers, cloud APIs, ACME directories), on the model of the upstream presets.
- Reloading the configuration without cutting open tunnels (§8.4).
- Closing one tunnel from the CLI; byte or rate quotas per actor.
- Plain HTTP forwarding, SOCKS, transparent interception, PROXY protocol, HTTP/2 and HTTP/3 `CONNECT`.

## 4. Configuration

### 4.1 Schema

```yaml
tunnel:
  listen: ":3128"              # unset: no tunnel listener
  idle_timeout: 10m            # 10s to 24h
  max_tunnels: 1000            # 1 to 100000, whole instance
  max_tunnels_per_client: 100  # 1 to max_tunnels, per client address
  resolver: ""                 # host:port of a DNS server; unset: the system's

repos:
  payments:
    format: tunnel
    hosts:
      - api.stripe.com
  object-storage:
    format: tunnel
    hosts:
      - s3.fr-par.scw.cloud
      - "*.s3.fr-par.scw.cloud"
    clients:                   # optional; unset: any address
      - 10.20.0.0/16
      - 51.15.0.10
  mail:
    format: tunnel
    hosts:
      - smtp.tem.scaleway.com:465
  intranet:
    format: tunnel
    allow_private: true
    hosts:
      - ledger.corp.example
```

### 4.2 Fields

| Key | Where | Meaning |
|---|---|---|
| `tunnel.listen` | top level | the tunnel listener's address. Unset: none. |
| `tunnel.idle_timeout` | top level | a tunnel on which no byte moved in either direction for this long is closed. |
| `tunnel.max_tunnels`, `tunnel.max_tunnels_per_client` | top level | §8.2. |
| `tunnel.resolver` | top level | the DNS server tunnel hosts are resolved with, as `host:port` with an IP address for host (UDP, then TCP for a truncated answer). Unset: the system resolver. Upstreams keep the system resolver. |
| `format: tunnel` | repo | makes the repo a tunnel repo. |
| `hosts` | tunnel repo | the destinations, at least one. Each is a host, or a host and a port. Without a port, 443. |
| `clients` | tunnel repo | networks (CIDR) or addresses the connection must come from, parsed like `trusted_proxies`. |
| `allow_private` | tunnel repo | lifts the private-address refusal of §7.2 for this repo's hosts. Default false. |

A host entry is:

- an exact name, compared case-insensitively, a trailing dot ignored: `api.stripe.com`;
- or a name with one leading wildcard label: `*.s3.fr-par.scw.cloud` matches any name that ends in `.s3.fr-par.scw.cloud`, at any depth, and does not match `s3.fr-par.scw.cloud` itself.

A wildcard anywhere else, a bare `*`, an IP address, a scheme, a path, or a name that is not a valid DNS name is refused at start. An internationalised name is written in its ASCII (`xn--`) form.

### 4.3 Validation

In addition to step-1 §5.4, the start and `config check` fail on:

- a tunnel repo while `tunnel.listen` is unset, and the reverse is only a warning (`a tunnel listener with no tunnel repo refuses everything`);
- `tunnel.listen` equal to `listen`, `admin_listen` or a repo's `listen`;
- `tunnel.resolver` that is not an IP address and a port;
- a tunnel repo with `type`, `upstreams`, `aliases`, `listen`, `deny`, `unused_days`, or any field of a hosted or `hf` repo;
- `hosts` empty or with an invalid entry (§4.2), a port outside 1 to 65535, the same host and port twice in one repo;
- `hosts`, `clients` or `allow_private` on a repo of another format;
- an invalid `clients` entry;
- a tunnel repo while `egress.proxy` is set and does not exclude every one of its hosts through `egress.no_proxy` (chaining is out of scope, §3). The test is the upstream client's own `no_proxy` matching (step-1 §7.1: `*`, the host itself, or a domain it belongs to, with or without a leading dot), moved into `config` so that the two cannot disagree. An exact host is excluded when that matching bypasses the proxy for it. A wildcard `*.d` is excluded when an entry is `*`, `d` or `.d`, or a domain `d` belongs to: an entry that covers only some names under `d` does not count;
- a value outside the ranges of §4.1.

The start warns, with an event, when a tunnel host is also the host or a `file_hosts` entry of an enabled upstream: `clients allowed to tunnel to pypi.org bypass the cache and the firewall of repo pypi`.

`config show` prints tunnel repos with their hosts; `kissmirror presets` lists them after the upstream hosts, since the two lists together are what the outbound firewall rule of the KissMirror host needs.

## 5. The tunnel listener

### 5.1 What it serves

HTTP/1.1 `CONNECT host:port`, and nothing else.

| Request | Answer |
|---|---|
| `CONNECT` allowed (§6, §7) and the destination connected | `200 Connection Established`, then bytes relayed both ways |
| any other method, including `GET http://…` in absolute form | `405`, `Allow: CONNECT`, one line: `this listener only opens HTTPS tunnels (CONNECT); plain HTTP is not proxied` |
| a `CONNECT` target that is not `host:port`, or is an IP address | `400` |
| refusals | §6.2 and §7.3 |

`/`, `/_health`, `/_status`, `/_metrics`, `/_admin/` and every repo path are not served there. The main listener, repo listeners and the admin listener never serve `CONNECT`: they answer it as they do today.

### 5.2 TLS

The tunnel listener serves TLS with `tls.cert` and `tls.key` when they are set, like a repo listener (OCI spec §4.4), and plain HTTP otherwise. Over TLS it offers `http/1.1` only.

A token sent to a plain-HTTP tunnel listener crosses the network in clear. With `tls` unset, the start logs a warning on the model of the admin UI's (admin UI spec §4): `the tunnel listener is plain HTTP: every token sent to it crosses the network in clear; set tls, or restrict tunnel repos with clients and grant them to anonymous`. The guides (§10) write the proxy URL as `https://` when `tls` is set.

Not every client speaks TLS to its proxy. curl, Go's `net/http`, Python `requests` (urllib3 1.26 or later) and git (through libcurl) do; GNU wget does not. A client that cannot is given the plain-HTTP form by its guide, which then says that the tunnel listener must be reached over a network the operator trusts, or that the repo should be restricted with `clients`.

### 5.3 The request

Only the request line and headers are read: at most 16 KiB, within 10 seconds, or the connection is closed. Headers other than `Host` and `Proxy-Authorization` are ignored and none is forwarded. Bytes the client sent after the header block are the start of the tunnel and are forwarded as such.

### 5.4 The relay

After the `200`, bytes are copied in both directions until both sides have closed. A half-close is propagated: when one side finishes sending, the other side's write half is closed and the opposite direction keeps flowing. TCP keep-alive is on for both connections. There is no limit on a tunnel's duration or volume other than `idle_timeout`.

## 6. Who may open a tunnel

### 6.1 Decision

For `CONNECT host:port`:

1. **Candidates**: the tunnel repos with a host entry that matches `host:port`. None: refused, `host`.
2. **Credentials**: `Proxy-Authorization: Basic base64(<anything>:<token>)` or `Proxy-Authorization: Bearer <token>`, with the token rules of auth spec §6.1. A header that is present but invalid is refused whatever `anonymous` could do, and so is a well-formed header whose credential is not a token (a password left over from the proxy KissMirror replaces). This departs from auth spec §6.1 as amended, which serves such a header as anonymous on repo paths (ruling 9).
3. **Allowed repos**: the candidates on which the principal has `read`, and whose `clients`, when set, contains the connection's address. None: refused (§6.2).
4. The first allowed repo in name order is the one the tunnel is attributed to in logs and metrics.

The connection's address is the TCP peer. `trusted_proxies` and `X-Forwarded-For` are not consulted on the tunnel listener.

The principal is what the token names, with the token's limits (ruling 10):

- **root never opens a tunnel.** root holds every right on every repo (auth spec §4.1), but it has no token and is not a principal of the tunnel listener; the admin socket, which acts as root, does not open tunnels either.
- **A read-only token may open a tunnel**: `read` is the right a tunnel needs.
- **A token scoped to repos (hosted spec §7.2) opens tunnels only to the tunnel repos of its scope.**

### 6.2 Answers

| Situation | Answer | `result` |
|---|---|---|
| host and port in no tunnel repo | `403`: `<host>:<port> is not in any tunnel repo of this instance` | `denied_host` |
| no credentials, and `anonymous` cannot open it | `407`, `Proxy-Authenticate: Basic realm="KissMirror"` | `auth_required` |
| unknown, expired or revoked token, disabled owner | `407` as above; audited `auth.failed` | `auth_failed` |
| valid token, no `read` on a candidate | `403`: `<actor> may not open tunnels to <host>:<port>`, naming no repo, since the dashboard hides from an actor the repos it cannot read | `denied_actor` |
| `read` held, but the address is in no candidate's `clients` | `403`: `<address> is not in the clients of <repo>` | `denied_client` |

Failed credentials count toward the per-address rate limiter of auth spec §6.2.

The host check comes before the credential check, so a client without credentials learns whether a host is on the allowlist (`403` or `407`). The list is not a secret: `kissmirror presets` prints it, and it is the outbound firewall rule of the KissMirror host (§4.3). The order is kept because a `407` for a host nobody may reach would send a client looking for credentials that cannot help it (ruling 11).

### 6.3 Grants

`read` on a tunnel repo is the right to open tunnels to its hosts. `write` and `delete` add nothing. `invalidate` and `purge` on a tunnel repo are refused: it holds no object.

Two rules keep a tunnel repo from being opened by accident:

- **A `*` grant never covers a tunnel repo**, in any group, `admins` included. A tunnel repo is granted by its name. Without this rule, the CI service account that reads every mirror through `*: read` would gain internet egress the day a tunnel repo is added.
- **`anonymous` may be granted a tunnel repo by name only when the repo sets `clients`.** A request without credentials for a repo with no `clients` is answered `407` whatever the grant says, and the start warns about the grant. This is the tokenless mode: the client's address is the credential, for clients that cannot send proxy credentials.

## 7. The address rules

### 7.1 Resolution

The host is resolved by KissMirror, never by the client: a `CONNECT` to an IP address is refused (§5.1). Each address the name resolves to is tried in the order the resolver gives, IPv6 and IPv4 raced as Go's dialler does, with a 10-second connect timeout.

The check of §7.2 runs on the address of each connection attempt, at the moment it is made. There is no second resolution between the check and the connection, so a name that answers a public address and then a private one gains nothing.

### 7.2 Refused addresses

| Class | With `allow_private` |
|---|---|
| loopback (`127.0.0.0/8`, `::1`) | refused |
| link-local (`169.254.0.0/16`, `fe80::/10`), which includes the cloud metadata address | refused |
| unspecified, multicast, broadcast | refused |
| private (`10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16`), shared (`100.64.0.0/10`), unique local (`fc00::/7`) | allowed |

An IPv4-mapped IPv6 address is judged as the IPv4 address it carries.

### 7.3 Answers

| Situation | Answer | `result` |
|---|---|---|
| every address of the name is refused | `403`: `<host> resolves to <address>, a <class> address` | `denied_address` |
| the name does not resolve | `502` | `dns_error` |
| no address accepted the connection | `502`, or `504` when every attempt timed out | `dial_error` |

## 8. Limits and lifecycle

### 8.1 Timeouts

Header read 10 s (§5.3); resolution 5 s; connect 10 s per attempt (§7.1); idle `tunnel.idle_timeout`.

### 8.2 Bounds

`max_tunnels` open tunnels on the instance, `max_tunnels_per_client` per client address. A `CONNECT` beyond either is answered `503` with `Retry-After: 1` and `result: limit`, and an event fires once per hour while a bound is being hit. The bounds are counted when the request is admitted, before the destination is dialled.

### 8.3 Shutdown

On SIGTERM the tunnel listener stops accepting at once. Open tunnels keep relaying for `shutdown_drain` plus the 30 seconds given to requests (step-1 §11.1), then are closed. A second signal closes them immediately.

### 8.4 Configuration changes

A change to the YAML file takes a restart, as for every repo, and a restart closes every open tunnel. Grants, tokens and group membership are runtime state: a change applies to the next `CONNECT`. A tunnel already open is not closed when its token is revoked or its grant removed; disabling the owner does not close it either. `tunnel ls` (§9.4) shows what is open.

## 9. Observability

### 9.1 Request log

One line when a tunnel ends, and one for each refusal, with: `repo` (absent for `denied_host`), `host`, `port`, `address` (the one connected to), `status`, `result`, `bytes_in` (client to destination), `bytes_out`, `duration`, `client`, `actor`, `token`. `result` is `tunnel` for a tunnel that was opened, else a value of §6.2, §7.3 or §8.2.

Under `log.requests: errors`, only the refusals and failures are logged. An instance used as an egress gate should keep `all`, the default: the lines of opened tunnels are the record of what the network reached.

### 9.2 Audit

Refusals are audited as `tunnel.refused` with the host, the port and the result, aggregated per (address, token or none, host and port, result) per minute exactly as `auth.refused` is (auth spec §8.3). Opened tunnels are not audited: like successful reads, they are in the request log. A record that cannot be written is dropped and counted, so a full disk does not stop tunnels.

### 9.3 Metrics

`kissmirror_tunnel_requests_total{repo,result}` (`repo` empty for `denied_host`), `kissmirror_tunnels_open{repo}`, `kissmirror_tunnel_bytes_total{repo,direction}` (`in`, `out`), `kissmirror_tunnel_duration_seconds{repo}` (histogram). No label carries a host name: a refused host is client input.

### 9.4 Dashboard and CLI

- The dashboard shows a tunnel repo to whoever can read it: its hosts, tunnels open, opened and refused in the last 24 hours, bytes each way. It has no objects page and no cleanup figures.
- `kissmirror tunnel ls`, through the admin socket: every open tunnel with its repo, host, actor, client, age and bytes. The signed-in UI shows the same list to admins.
- `kissmirror tunnel check <host[:port]> [--as <name>] [--from <address>]` explains the decision of §6.1 without connecting anywhere: the candidate repos, the grant found or missing, the `clients` match. With the admin socket unreachable it reads the configuration alone and says that grants were not consulted.

## 10. Guides and the client matrix

A tunnel repo has guides like any repo: `kissmirror client-config <repo> --env <client>` prints the proxy settings, with the token variant and a command that proves the traffic goes through the tunnel. Per step-1 §2, a guide ships only with the matrix row that runs it verbatim.

First rows, offline, against a fixture TLS server and a fixture resolver:

| Client | What the row proves |
|---|---|
| curl | `--proxy` with a token; a host outside the repo is refused with the 403 line |
| wget | `https_proxy` from the environment |
| Python `requests` | the environment variables, proxy credentials in the URL |
| Go `net/http` | `HTTPS_PROXY`, credentials sent on the first `CONNECT` |
| git | a clone over HTTPS through `http.proxy` |
| an ACME client | a certificate issued by a local Pebble directory, the client having no other route |

Each row runs twice when the client can speak TLS to its proxy (§5.2): against a plain-HTTP tunnel listener and against a TLS one. The wget row runs against the plain-HTTP listener only. One more row runs a gateway instance (§13.1) from its documented configuration, with curl.

## 11. Positioning

Step-1 §1 describes a cache and an artifact repository. A tunnel caches nothing and stores nothing, so this is a new kind of repo, not a new format of the old kind. It is here because the operator's problem is one problem: an isolated network needs one way out, and running a second proxy beside the mirror doubles the configuration, the logs and the firewall rules for it. The air-gap goal of VISION §3 (goal 6) and the firewall spec already make KissMirror the gate for artifacts; tunnel repos make it the gate for the rest.

The constraint in `AGENTS.md`, "no outbound connection except to configured upstreams", becomes "except to configured upstreams and the hosts of tunnel repos".

## 12. What this does not protect against

Stated in the README's limits and on the guide of every tunnel repo:

- **An allowed host can carry data out.** A tunnel to an object storage endpoint reaches every bucket on it, the attacker's included. The allowlist narrows where data can go; it does not inspect what goes.
- **A shared front can hide another destination.** On a CDN that routes by the inner `Host` header, a tunnel opened to one tenant's name may reach another tenant. KissMirror sees neither header.
- **The tunnel is not required to carry TLS.** Any protocol may run inside it, to the allowed host and port only.
- **Revocation does not close an open tunnel** (§8.4).
- **Behind a TCP load balancer the client address is the balancer's.** The tunnel listener reads no PROXY protocol header and trusts no `X-Forwarded-For` (§6.1), so behind a balancer that does not preserve the source address, `clients` and `max_tunnels_per_client` see one client. In a multi-node deployment (HA design) the tunnel listener is reached directly, or through a balancer that keeps the source address (direct server return, transparent mode), or `clients` is not used.

## 13. Security summary

Off by default, in three independent ways: no listener, no repo, no grant. Only `CONNECT`, only to a host and port written in the file, only for a principal granted that repo by name, optionally only from listed networks. The destination is resolved by KissMirror and the address connected to is the address checked, so loopback, link-local and, by default, private addresses are unreachable whatever a DNS answer says. Nothing of the client's request is forwarded but the bytes of the tunnel. Credentials are tokens, never passwords, and the start warns when they would travel in clear. Tunnels are bounded in number per instance and per client. Every refusal is logged and audited with its reason; every opened tunnel is logged with its actor, destination address, duration and volume.

An operator who wants the gate and the cache in separate processes runs two instances, each with its own data directory and unit: one with the mirrors, one with only tunnel repos. Nothing in this design needs them to share state.

### 13.1 A gateway instance

Where tunnels run is a choice made in the YAML file, not in the code: the same binary and the same `serve` command run a mirror, a mirror with tunnel repos, or a **gateway instance** that has only tunnel repos. A gateway instance is an ordinary instance:

```yaml
listen: ":8080"            # health, status, the dashboard, the admin UI
admin_listen: "127.0.0.1:8081"
data: /var/lib/kissmirror-gateway
tunnel:
  listen: ":3128"
repos:
  payments:
    format: tunnel
    hosts:
      - api.stripe.com
```

- It keeps a main listener: `/_health` and `/_status` for its supervisor, the dashboard, and the admin UI when a password is set. With no other repo, the main listener serves no repo path.
- Its identities are its own. Service accounts, tokens and groups are created on it with the same commands as on a mirror (`kissmirror sa`, `kissmirror token`, `kissmirror group`, through its own admin listener), and a token of the mirror instance is unknown to it.
- `kissmirror init --formats tunnel` prints this starter: the `tunnel` block, one tunnel repo with a placeholder host, and no mirror. `tunnel` given with other formats adds the block and the placeholder repo to the mirror starter.
- Two instances on one host need distinct data directories, listeners and units; the packaged unit runs one, and the second is a copy with its own `--config` and `--data`.

A gateway instance is the deployment to choose when the gate must sit in another network zone than the cache, or when a fault in one must not take the other down. One instance with both is the one to choose when a single set of identities and a single outbound rule matter more.

## 14. Testing and acceptance

Tests, in the step-1 tiers:

- Unit: the host matcher (exact, wildcard, case, trailing dot, ports) with a fuzz target; the address classes of §7.2, IPv4-mapped forms included; every validation failure of §4.3; the decision of §6.1 as a table over grants, `clients` and credentials.
- Handlers, over a fake dialler and a fake resolver: every row of §5.1, §6.2, §7.3 and §8.2; a name that resolves to a public then a private address is refused on the attempt that would reach the private one; bytes sent with the header block arrive first; half-close in each direction; the idle timeout with a fake clock; the per-client and instance bounds under concurrency.
- Integration, against the real binary: a tunnel through a plain-HTTP and a TLS listener; a token revoked between two `CONNECT`s; the drain; `tunnel ls` and `tunnel check`; the log line and the audit record of each result.
- The client matrix rows of §10.
- A benchmark row: throughput and added latency of one tunnel and of 1,000 concurrent ones, against a direct connection.

Acceptance criteria:

1. With no `tunnel` block and no tunnel repo, the binary behaves exactly as before: no new port is open and `CONNECT` on every existing listener is answered as it was.
2. With one tunnel repo, a service account granted it by name fetches a page from the fixture host through the proxy with curl; the same account is refused, with the reason, for a host outside the repo.
3. A group holding `*: read` cannot open a tunnel until the repo is granted to it by name.
4. A request without credentials is refused for a repo without `clients`, even when `anonymous` is granted it, and served for a repo whose `clients` contains its address.
5. A fixture name that resolves to `127.0.0.1`, to `169.254.169.254` or to `10.0.0.1` is refused; the last is served once the repo sets `allow_private`.
6. An ACME client with no other route obtains a certificate through a tunnel repo that lists the directory's host.
7. Each opened tunnel leaves one log line with actor, host, address, duration and both byte counts; each refusal leaves a log line and an audit record with the same result.
8. A host shared with an enabled upstream produces the bypass warning at start.

## 15. Internal components (additions)

| Package | Job | Depends on |
|---|---|---|
| `config` | the `tunnel` block, the `tunnel` format and its repo fields, the host grammar, validation, `show` | — |
| `tunnel` (new) | the host matcher, the address rules, the decision, the relay, the bounds, the registry of open tunnels | `config`, `authz` through an interface, `metrics`, `audit` |
| `auth` | a grant lookup by name only, `*` ignored, which `Rights` gains beside its hosted-aware one | — |
| `authz` | `*` never covering a tunnel repo; root refused; the `anonymous` and `clients` rule; the `tunnel.refused` audit action | `auth`, `config` |
| `upstream` | its `no_proxy` matcher moved to `config`, used from there | `config` |
| `mcp` | tunnel repos listed with their format and hosts; no tunnel tool | `config` |
| `server` | the tunnel listener, its TLS, its drain; `CONNECT` refused elsewhere | `tunnel` |
| `admin`, `adminui`, `dashboard` | the open-tunnel list; the repo's figures | `tunnel` |
| `guides` | the tunnel guides | `config` |
| `cmd/kissmirror` | `tunnel ls`, `tunnel check`; the start-up warnings | everything |

## 16. Rulings

Ruled by the architect on 2026-12-07: rulings 1 to 8 as drafted, 9 to 11 added by the review against the code the same day.

1. **A repo format, not a separate block.** Tunnel destinations are repos with `format: tunnel`, so that grants, tokens, the dashboard and the logs apply unchanged. The alternative is a top-level `tunnel.rules` list with its own access syntax.
2. **`*` never covers a tunnel repo, for any group** (§6.3). This departs from auth spec §4.2, where only `anonymous` and hosted repos have such a rule.
3. **Tokenless access needs `clients`** (§6.3), instead of being refused outright or allowed freely.
4. **In the `serve` process, with two instances as the isolation answer** (§13), instead of a separate `kissmirror tunnel` daemon that would have to read the identity store of another process.
5. **No ClientHello check in this step** (§3, §12).
6. **A restart closes every tunnel** (§8.4), which makes adding a host a brief interruption for long-lived connections.
7. **Chaining through `egress.proxy` is refused at start** rather than supported without the address check.
8. **Port 443 by default, any port when written** (§4.2), which lets a tunnel repo carry SMTP submission or another TCP protocol.
9. **A credential that is not a token is refused on the tunnel listener** (§6.1), instead of being served as anonymous as on repo paths: a client that still sends the old proxy's password is told so, rather than being let through or refused depending on what `anonymous` holds.
10. **root never opens a tunnel; read-only and scoped tokens keep their limits** (§6.1). The `*` rule of ruling 2 alone would leave root, which holds every right without a grant, as the one principal that reaches every tunnel repo.
11. **The host is checked before the credentials** (§6.2), which tells a client without credentials whether a host is on the allowlist; the list is not a secret.
12. **`tunnel.resolver` names the DNS server of the tunnel listener** (§4.2), added while writing the plans: the client matrix needs fixture names that KissMirror, not the client, resolves, and a gateway in its own network zone often has a resolver of its own. It applies to tunnel hosts only.

## 17. Assumptions

- Clients can be given a proxy URL and honour it for HTTPS. A client that cannot use an HTTP proxy at all is out of reach of this design.
- The host running KissMirror has outbound access to the tunnel hosts and to a resolver the operator trusts: a resolver an attacker controls can still point an allowed name at any public address. `tunnel.resolver` names that resolver when it is not the system's.
- The number of tunnel repos and hosts is small (tens, not thousands); the matcher is a scan.

## 18. Amendments from Plan V's execution

Decisions taken while implementing Plan V, each reviewed; they change or complete the sections they name. Code comments cite these items.

1. **Results** (§9.1). Besides the values of §6.2, §7.3 and §8.2, a line's `result` can be `bad_request` (a request line, method or target that is not a `CONNECT host:port` with a DNS name; a `405` included; the answer never echoes what the client sent), `auth_limited` (the auth spec §6.2 limiter: `429`, `Retry-After: 10`), `client_gone` (the client left before the tunnel opened; nothing is written) and `shutdown` (a tunnel the drain ended before it opened). None of these four is audited.
2. **HTTP/1.0** (§5.1). A `CONNECT` sent as HTTP/1.0 is served like an HTTP/1.1 one: nothing after the request line is HTTP, and older clients send it. "HTTP/1.1 only" means that HTTP/2 and HTTP/3 `CONNECT` are not offered.
3. **The `anonymous` grant on a repo without `clients`** (§6.3). Every account carries the `anonymous` group's grants. Such a grant on a tunnel repo that sets no `clients` therefore gives nothing to anyone, signed in or not; otherwise every token would gain egress through a grant the start warning calls refused.
4. **Who sees a tunnel repo** (§9.4). Seeing is not opening: a principal with the admin right (root, an admin group) sees every tunnel repo on the dashboard, in `/_status` and in `admin status`; anyone else sees one only when granted it by name. Opening a tunnel always takes a grant by name.
5. **`/_metrics`** (§9.3). The tunnel series name tunnel repos, so "reads every repo" for `/_metrics` also requires `read` on every tunnel repo by name; the admin right still opens it. Searching objects and the Access report keep the meaning they had: a tunnel repo holds no object.
6. **Addresses that carry an IPv4 address** (§7.2). `64:ff9b::/96`, `64:ff9b:1::/48` (NAT64) and `2002::/16` (6to4) are judged by the IPv4 address they embed; IPv4-compatible `::/96` is refused; site-local `fec0::/10` is private. On a host behind NAT64, a name whose AAAA record embeds a private or metadata address would otherwise reach it.
7. **Audit grouping** (§9.2). A `denied_host` refusal is audited under the one target `tunnel:`, with the requested host and port in the record's detail; a refusal on a listed host is keyed on the matching entry of the repo (`*.s3.fr-par.scw.cloud:443`), the requested host in the detail. What a client invents freely is never part of the grouping, or one client could write a record per name it makes up.
8. **Bounds and figures** (§4.1, §9.3). `max_tunnels_per_client` defaults to the smaller of 100 and `max_tunnels`. The tunnel duration histogram has buckets up to a day (300 s, 900 s, 1 h, 4 h, 24 h added), since tunnels last minutes to hours.

## 19. Amendments from Plan W's execution

Decisions taken while implementing Plan W, each reviewed; they change or complete the sections they name. Code comments cite these items.

1. **wget on an instance with `tls`** (§5.2, §10). With `tls` set, the tunnel listener speaks TLS only: there is no plain-HTTP form to give a client that cannot speak TLS to its proxy. The wget guide then says that wget cannot reach this instance's tunnel listener and names the clients that can (curl, wget2); it prints no proxy URL.
2. **The figures on a tunnel repo's card** (§9.4). "Opened" counts the tunnels admitted in the window, at the moment they open; bytes count when a tunnel ends, in the hour it ends. "Refused" counts the refusals that name the repo — the audited results of §6.2, §7.3 and §8.2, `limit` and `auth_limited` included — and never `client_gone` or `shutdown`, nor a refusal that names no repo (`denied_host`). The window is the last 24 whole hours. The figures live in memory and start again at zero when the process restarts. A tunnel repo's card shows these figures only, never the request tallies of the mirror engine.
3. **`kissmirror tunnel check`** (§9.4). It answers for an account (`--as` names a user or service account, `anonymous` or `root`), not for a token: when the answer is "allowed", it notes that a token of that account scoped to other repos is still refused. Without `--from`, a candidate that sets `clients` leaves the answer undecided. It exits 0 whatever the answer, since it explains and probes nothing; its JSON carries the verdict.
4. **The proxy URL in a guide** (§10). The host is the one clients use for the main listener (`--host`, or the configured public URL); the port is that of `tunnel.listen`, whatever address it binds.
