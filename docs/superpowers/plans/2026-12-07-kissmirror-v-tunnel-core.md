# Plan V: tunnel repos, the core (config, authorisation, the listener) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A `serve` process with a `tunnel:` block and `format: tunnel` repos opens HTTPS tunnels (`CONNECT`) to the listed hosts for principals granted the repo by name, and to nothing else; with neither, it behaves exactly as before.

**Architecture:** `config` parses the block, the repo fields and the host grammar. `auth` gains a grant lookup by name only, and `authz` routes tunnel repos to it everywhere (`LevelIn`, `SourceIn`), so root and every `*` grant are kept off tunnel repos in the dashboard, the admin UI and MCP as well as on the listener. A new `internal/tunnel` package owns the address rules, the dialler, the decision, the relay, the bounds and its own accept loop (no `net/http` server: the request line and headers are read with `http.ReadRequest`, and the connection is then the tunnel). `internal/server` binds, serves and drains it beside its other listeners; a stub `tunnel` format keeps every repo backed by a `format.Format`, which is also where Plan W's guides live.

**Tech Stack:** Go 1.26, standard library only (`net`, `net/netip`, `net/http` for request parsing, `crypto/tls`), the project's `internal/metrics`, `internal/audit`, `internal/limiter`.

**Spec:** `docs/superpowers/specs/2026-12-07-kissmirror-tunnel-design.md` (approved 2026-12-07, rulings §16). Plan W (`2026-12-07-kissmirror-w-tunnel-ops.md`) follows: dashboard figures, `tunnel ls`/`tunnel check`, presets/init/MCP, guides, client matrix, bench.

## Global Constraints

- Go 1.26, standard library first, no new dependency; `CGO_ENABLED=0` keeps building (AGENTS.md).
- No outbound connection except to configured upstreams and the hosts of tunnel repos (AGENTS.md as amended, spec §11).
- Nothing is allowed until it is written: no built-in tunnel repo, no tunnel listener by default, no grant covers one by default (spec §2).
- KissMirror never reads tunnel traffic: no TLS interception, no header forwarded (spec §2, §5.3).
- `CONNECT` only, HTTP/1.1 only; over TLS the listener offers `http/1.1` only (spec §5.1, §5.2).
- Defaults and ranges (spec §4.1): `idle_timeout: 10m` (10s to 24h), `max_tunnels: 1000` (1 to 100000), `max_tunnels_per_client: 100` (1 to `max_tunnels`). Default port 443.
- Timeouts (spec §8.1): header block 16 KiB within 10 s; connect 10 s per attempt.
- Refusal lines are the spec's exact sentences (§5.1, §6.2, §7.3); each refusal carries a `result` value from: `denied_host`, `auth_required`, `auth_failed`, `denied_actor`, `denied_client`, `denied_address`, `dns_error`, `dial_error`, `limit`; an opened tunnel is `tunnel`.
- Metrics carry no host label (spec §9.3).
- Comments say why and cite the spec section; commits `type(scope): why`, signed off with `-s` under the submitting human's identity, ending with the Co-Authored-By line of the session.
- Before handing back each task: `make vet` and `make test`. Task 8 also runs `make e2e-quick` (a format is added); `make crash` is not needed (no store, index or fill path changes).

## Review Focus

1. **A `*` grant reaching a tunnel repo through a path the listener does not use** (the Access page, `/_metrics`'s "reads every repo", MCP, the admin UI objects page): expected none. Task 3 pins `LevelIn`, `SourceIn` and `AccessReport`.
2. **A name that resolves to a public then a private address, or an IPv4-mapped `::ffff:127.0.0.1`:** expected refused on the attempt that would reach the refused one. Task 4 pins both.
3. **Bytes the client pipelines right after the header block** (curl and Go send the TLS ClientHello without waiting for the `200` when told to): expected forwarded first, in order. Task 7 pins it.
4. **A client that sends `Proxy-Authorization` with a password, not a token** (left over from Squid): expected `407` with `auth_failed`, never served as anonymous (ruling 9). Task 5 pins it.
5. **A tunnel repo named like a catalogue entry (`pypi: {format: tunnel, ...}`)**, which the catalogue merge would otherwise give upstreams: expected the same treatment as a hosted repo on a catalogue name. Task 2 pins it.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/config/tunnel_host.go` (new) | `TunnelHost`, its grammar and matcher |
| `internal/config/tunnel.go` (new) | the `tunnel` block, the tunnel repo fields and validation, `BypassProxy`, `TunnelWarnings` |
| `internal/config/{config.go,raw.go,resolve.go,hf.go,hosted.go,oci.go,show.go,defaults.yaml}` | the hooks those need |
| `internal/upstream/client.go` | uses `config.BypassProxy` |
| `internal/auth/snapshot.go` | `Rights.NamedSource`, `Rights.NamedLevel` |
| `internal/authz/{authz.go,admin.go,tunnel.go}` | routing, purge/invalidate refusal, `TunnelAllowed`, `TunnelRefused`, `AnonymousTunnelGrants` |
| `internal/audit/audit.go` | `ActionTunnelRefused` |
| `internal/admin/service.go` | `RefuseTunnel` |
| `internal/tunnel/address.go` | address classes (§7.2) |
| `internal/tunnel/dial.go` | resolution, the race, the per-attempt check (§7.1, §7.3) |
| `internal/tunnel/decide.go` | the decision of §6.1, §6.2 |
| `internal/tunnel/relay.go` | the copy, half-close, idle timeout (§5.4) |
| `internal/tunnel/bounds.go` | admission bounds and the registry of open tunnels (§8.2) |
| `internal/tunnel/server.go` | the accept loop, request reading, answers, log line, metrics, audit, drain (§5, §8.3, §9.1–§9.3) |
| `internal/format/tunnel/tunnel.go` (new) | the stub format: a repo path answers 404 with a pointer to the tunnel listener |
| `internal/server/{server.go,tunnel.go}` | bind, serve and drain the tunnel listener |
| `cmd/kissmirror/{formats.go,serve_cmd.go}` | register the format, build `tunnel.Server`, start-up warnings |
| `CHANGELOG.md` | the user-facing line |

---

### Task 1: The host grammar and matcher

**Files:**
- Create: `internal/config/tunnel_host.go`, `internal/config/tunnel_host_test.go`

**Interfaces:**
- Produces:
  - `type TunnelHost struct { Name string; Wildcard bool; Port int }`: `Name` lower-cased, no trailing dot; for a wildcard, `Name` is the suffix after `*.`.
  - `func ParseTunnelHost(s string) (TunnelHost, error)`
  - `func (h TunnelHost) Matches(host string, port int) bool`: `host` as the client sent it; lower-cased and its trailing dot stripped inside.
  - `func (h TunnelHost) String() string`: `api.stripe.com:443`, `*.s3.fr-par.scw.cloud:443`.

- [ ] **Step 1: Write the failing tests**

`TestParseTunnelHost` (table): accepted `api.stripe.com` → `{api.stripe.com false 443}`; `API.Stripe.com.` → `{api.stripe.com false 443}`; `smtp.tem.scaleway.com:465` → port 465; `*.s3.fr-par.scw.cloud` → `{s3.fr-par.scw.cloud true 443}`; `xn--bcher-kva.example` accepted. Refused, each with an error naming the entry: `*`, `a.*.b`, `*a.b`, `**.b`, `10.0.0.1`, `[::1]`, `::1`, `https://a.b`, `a.b/path`, `a_b.c`, `-a.b`, `a..b`, `bücher.example` (message says to write the `xn--` form), `a.b:0`, `a.b:65536`, `a.b:x`, a 254-byte name, a 64-byte label, `""`.

`TestTunnelHostMatches` (table): `api.stripe.com` matches `("api.stripe.com",443)`, `("API.STRIPE.COM.",443)`; not `("api.stripe.com",444)`, not `("x.api.stripe.com",443)`. `*.s3.fr-par.scw.cloud` matches `("b.s3.fr-par.scw.cloud",443)` and `("a.b.s3.fr-par.scw.cloud",443)`; not `("s3.fr-par.scw.cloud",443)`, not `("evils3.fr-par.scw.cloud",443)`.

`FuzzTunnelHost`: for any `s`, `ParseTunnelHost` does not panic; when it succeeds, `ParseTunnelHost(h.String())` gives `h` back and `h.Matches` of a name built from it is true. Add the target to the fuzz list the Makefile derives (CI spec: the derived fuzz list; check `make fuzz` picks it up).

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/config -run 'TunnelHost' -count=1`
Expected: FAIL, `undefined: ParseTunnelHost`.

- [ ] **Step 3: Implement `ParseTunnelHost`, `Matches`, `String` in `internal/config/tunnel_host.go`**

Split the port with `net.SplitHostPort` only when the entry has a `:` (an entry with `[` or more than one `:` is an IP literal: refused). Refuse what `netip.ParseAddr` accepts. A name is valid when it is at most 253 bytes, labels 1–63 bytes of `[a-z0-9-]`, not starting or ending with `-`; any byte ≥ 0x80 gets the `xn--` message. Cite spec §4.2 in the doc comment.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/config -run 'TunnelHost' -count=1 && go test ./internal/config -run '^$' -fuzz FuzzTunnelHost -fuzztime 30s`
Expected: PASS, no fuzz failure.

- [ ] **Step 5: Commit**

```bash
git add internal/config/tunnel_host.go internal/config/tunnel_host_test.go Makefile
git commit -s -m "feat(config): the tunnel host grammar, so that a tunnel repo's allowlist is parsed and matched one way (tunnel spec §4.2)"
```

---

### Task 2: The `tunnel` block, the tunnel repo, validation and `config show`

**Files:**
- Create: `internal/config/tunnel.go`, `internal/config/tunnel_test.go`
- Modify: `internal/config/config.go` (format const, `Config.Tunnel`, `Repo` fields), `raw.go` (`rawTunnel`, `rawRepo` fields), `defaults.yaml` (the block's defaults), `resolve.go` (format whitelist, the tunnel branch, `resolveTunnel` call), `hf.go` (beside `checkHFKeys`), `hosted.go` (`isHosted` sibling), `oci.go` (`checkRepoListeners`), `show.go`, `internal/upstream/client.go` (use `config.BypassProxy`, delete `bypassProxy`)

**Interfaces:**
- Consumes: Task 1's `ParseTunnelHost`, `TunnelHost`.
- Produces:
  - `const FormatTunnel = "tunnel"`
  - `type Tunnel struct { Listen string \`yaml:"listen,omitempty"\`; IdleTimeout Duration \`yaml:"idle_timeout"\`; MaxTunnels int \`yaml:"max_tunnels"\`; MaxTunnelsPerClient int \`yaml:"max_tunnels_per_client"\`; Resolver string \`yaml:"resolver,omitempty"\` }` and `Config.Tunnel Tunnel` (`Resolver`: spec ruling 12).
  - `Repo` fields `Hosts []string \`yaml:"hosts,omitempty"\``, `Clients []string \`yaml:"clients,omitempty"\``, `AllowPrivate bool \`yaml:"allow_private,omitempty"\``, unexported `tunnelHosts []TunnelHost`, `clients []netip.Prefix`.
  - `func (r *Repo) Tunnel() bool`, `func (r *Repo) TunnelHosts() []TunnelHost`, `func (r *Repo) MatchesHost(host string, port int) bool`, `func (r *Repo) HasClients() bool`, `func (r *Repo) ClientAllowed(a netip.Addr) bool` (unmaps `a`, drops its zone).
  - `func (c *Config) TunnelRepos() []*Repo` (name order, as `Repos`).
  - `func (r *Repo) SetTunnel(hosts, clients []string) error`: parses and stores both forms; the loader uses it, and tests in other packages build repos with it.
  - `func BypassProxy(noProxy []string, host string) bool`: the body of `upstream.bypassProxy`, moved unchanged.
  - `type Warning struct { Repo, Message string }` and `func (c *Config) TunnelWarnings() []Warning`.

- [ ] **Step 1: Write the failing tests** (`internal/config/tunnel_test.go`, loading YAML through `Load` as `hosted_test.go` does)

- `TestTunnelDefaults`: a file without `tunnel:` → `cfg.Tunnel == Tunnel{IdleTimeout: Duration(10*time.Minute), MaxTunnels: 1000, MaxTunnelsPerClient: 100}`, `Listen == ""`, `TunnelRepos()` empty.
- `TestTunnelRepoLoads`: the spec §4.1 example (four repos, `tunnel.listen: ":3128"`) loads; `payments` has `TunnelHosts() == []TunnelHost{{"api.stripe.com", false, 443}}`, `UnusedDays == 0`, `Upstreams == nil`; `object-storage.ClientAllowed(netip.MustParseAddr("10.20.3.4"))` true, `("10.21.0.1")` false, `("::ffff:51.15.0.10")` true; `intranet.AllowPrivate` true; `mail.MatchesHost("smtp.tem.scaleway.com", 465)` true and `(…, 443)` false.
- `TestTunnelValidation` (table: YAML fragment → error substring), one row per §4.3 line:
  - tunnel repo, no `tunnel.listen` → `repos.payments: a tunnel repo needs tunnel.listen`
  - `tunnel.listen` equal to `listen` → `tunnel.listen: ":8080" is already the address of listen` (and the rows for `admin_listen` and an oci repo's `listen`)
  - each of `type`, `upstreams`, `aliases`, `listen`, `deny`, `unused_days`, `gated`, `read_only`, `retention` on a tunnel repo → `repos.payments.<key>: a tunnel repo has no <key>`
  - `hosts: []` → `repos.payments.hosts: a tunnel repo needs at least one host`
  - `hosts: ["a.b", "A.B."]` → `repos.payments.hosts: a.b:443 is listed twice`
  - invalid host → `repos.payments.hosts[0]: ` + Task 1's message
  - `hosts`, `clients` or `allow_private` on a pypi repo → `repos.pypi.hosts: only a tunnel repo has hosts`
  - `clients: ["10.0.0.0/33"]` → `repos.payments.clients[0]: "10.0.0.0/33" is neither a CIDR network (10.0.0.0/8) nor an address`
  - `egress.proxy` set, `no_proxy: []` → `repos.payments.hosts: api.stripe.com:443 would go through egress.proxy; chaining a tunnel through it is not supported, list the host in egress.no_proxy`
  - `egress.proxy` set, `no_proxy: [".scw.cloud"]` with `*.s3.fr-par.scw.cloud` → loads; `no_proxy: ["a.s3.fr-par.scw.cloud"]` → refused (an entry covering only some names does not count, spec §4.3)
  - `idle_timeout: 5s`, `25h`; `max_tunnels: 0`, `100001`; `max_tunnels_per_client: 1001` with `max_tunnels: 1000` → `tunnel.<key>: <v> is not between <lo> and <hi>`
  - `resolver: "dns.example:53"`, `"10.0.0.53"` → `tunnel.resolver: "<v>" is not an IP address and a port (such as "10.0.0.53:53")`; `"10.0.0.53:53"`, `"[2001:db8::53]:53"` load
- `TestTunnelRepoOnCatalogueName`: `repos: {pypi: {format: tunnel, hosts: [pypi.org]}}` behaves as a hosted repo on a catalogue name does today (read `hosted.go` `isHosted` and the `builtin = builtin && !isHosted(rr)` line at `resolve.go:~150`, and the catalogue merge in `load.go`): the repo is the user's own (`Builtin == false`) with no upstreams. If the merge gives it the catalogue's upstreams before `resolve` runs, strip them the way hosted repos are protected; the test asserts the outcome, not the mechanism.
- `TestTunnelShow`: `Show` of the §4.1 config writes the `tunnel:` block with its four keys, and for `payments` exactly `format`, `hosts`; no `upstreams`, `unused_days` or `refuse`; reloading the output gives an equal `Config` (the round trip `show_test.go` already checks for other repos).
- `TestTunnelWarnings`: `tunnel.listen` set, no tunnel repo → one warning `a tunnel listener with no tunnel repo refuses everything`; a tunnel repo `pypi-direct` with host `pypi.org` while the built-in `pypi` is enabled → `Warning{Repo: "pypi-direct", Message: "clients allowed to tunnel to pypi.org bypass the cache and the firewall of repo pypi"}` (hosts from `(*Upstream).EgressHosts()`, port 443 only); `tls` unset with a tunnel listener → `the tunnel listener is plain HTTP: every token sent to it crosses the network in clear; set tls, or restrict tunnel repos with clients and grant them to anonymous`.
- In `internal/upstream`, the existing `bypassProxy` tests keep passing against `config.BypassProxy` (move them to `internal/config/tunnel_test.go` as `TestBypassProxy`).

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/config ./internal/upstream -count=1`
Expected: FAIL, `undefined: Tunnel` and friends.

- [ ] **Step 3: Implement**

- `raw.go`: `rawTunnel{Listen string; IdleTimeout Duration; MaxTunnels int; MaxTunnelsPerClient int}` with yaml tags; `rawRepo.Hosts []string`, `Clients []string`, `AllowPrivate *bool`; `rawConfig.Tunnel rawTunnel`. `strictCheck` then knows the keys.
- `defaults.yaml`: `tunnel: { idle_timeout: 10m, max_tunnels: 1000, max_tunnels_per_client: 100 }`.
- `resolve.go`: add `FormatTunnel` to the whitelist and to its message; `cfg.Tunnel, err = resolveTunnel(raw.Tunnel)` beside `resolveAPT`; in `resolveRepo`, right after the whitelist and before `checkHFKeys`: `if rr.Format == FormatTunnel { return resolveTunnelRepo(where, name, rr) }`; `checkTunnelKeys(where, rr)` (the `{key, set}` pattern of `checkHFKeys`) runs for every other format. After the repo loop: `checkTunnel(cfg)` (needs `tunnel.listen`, the `egress` rule using `noProxyCovers`).
- `oci.go` `checkRepoListeners`: put `{"tunnel.listen", cfg.Tunnel.Listen}` in the initial `taken` list when set, and check it against `listen`/`admin_listen` first so the error names `tunnel.listen`.
- `noProxyCovers(noProxy []string, h TunnelHost) bool`: exact → `BypassProxy(noProxy, h.Name)`; wildcard → some entry `e` (trimmed, lower-cased, leading dot removed) is `*`, or `h.Name == e`, or `strings.HasSuffix(h.Name, "."+e)`.
- `show.go`: a tunnel branch beside the hosted one deletes `unused_days`, `upstreams`, `refuse`; `showDoc` gains `Tunnel Tunnel \`yaml:"tunnel"\``.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/config ./internal/upstream -count=1 && make vet`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/config internal/upstream/client.go internal/upstream/*_test.go
git commit -s -m "feat(config): tunnel repos and the tunnel block, so that an allowlist is written in the same file as the mirrors and refused at start when it is wrong (tunnel spec §4)"
```

---

### Task 3: Authorisation: grants by name only, root kept out, the audit action

**Files:**
- Create: `internal/authz/tunnel.go`, `internal/authz/tunnel_test.go`
- Modify: `internal/auth/snapshot.go` (+ `snapshot_test.go`), `internal/authz/authz.go`, `internal/authz/admin.go`, `internal/admin/service.go`, `internal/audit/audit.go`

**Interfaces:**
- Consumes: Task 2's `(*config.Repo).Tunnel()`, `HasClients()`, `ClientAllowed()`.
- Produces:
  - `func (r Rights) NamedSource(repo string) (Level, string)`: `None, ""` when `r.all` (root) or the repo is outside a scoped token's scope; else the repo's own grant, capped. No `*` of any group.
  - `func (r Rights) NamedLevel(repo string) Level`
  - `func (s *Service) Tunnel(repo string) bool`: a configured tunnel repo.
  - `LevelIn` and `SourceIn` return `NamedLevel`/`NamedSource` for a tunnel repo, so `Allowed`, `Level`, `AccessReport`, MCP, the dashboard and the admin UI inherit the rule with no change of their own.
  - `func (s *Service) TunnelAllowed(p auth.Principal, repo *config.Repo, client netip.Addr) (result string)`: `""` when allowed; else `"auth_required"` (anonymous without the right, or anonymous on a repo with no `clients`, spec §6.3), `"denied_actor"`, `"denied_client"`.
  - `func (s *Service) AnonymousTunnelGrants() []string`: tunnel repos the anonymous group is granted by name while the repo sets no `clients`, name order.
  - `func (s *Service) TunnelRefused(c Caller, repo, hostport, result string)`: `audit.Log.Failure` with `Action: audit.ActionTunnelRefused`, `Target: "tunnel:"+hostport`, `Result: audit.ResultRefused`, `Detail: {"result": result, "repo": repo}` (+ `token` through `record`), group `c.Principal.TokenID + "/" + result` (spec §9.2: per address, token, host and port, result).
  - `const ActionTunnelRefused = "tunnel.refused"` in `audit`.
  - `func RefuseTunnel(op, repo string) error` in `admin` (an `invalid(...)`, 400): `<op> does not apply to tunnel repo <repo>: it holds no object`.

- [ ] **Step 1: Write the failing tests**

`internal/auth/snapshot_test.go` `TestNamedLevel`: a snapshot with groups `ci: {"*": read}`, `pay: {payments: read}`, `admins: admin, {"*": delete}`, anonymous `{"*": read}`:
- `Rights(Root).NamedLevel("payments") == None` while `Rights(Root).Level("payments", false) == Delete`;
- a user in `ci` only → `None`; in `pay` → `Read`; in `admins` → `None`;
- a read-only token of a `pay` member → `Read`; a token scoped to `[pypi]` → `None`; scoped to `[payments]` → `Read`.

`internal/authz/tunnel_test.go` (use the package's `harness_test.go` helpers):
- `TestTunnelLevelRouting`: with tunnel repo `payments` and proxy repo `pypi` configured, a `ci` member (`*: read`) has `LevelIn(rights,"pypi") == Read` and `LevelIn(rights,"payments") == None`; `SourceIn` gives `(None, "")`; `AccessReport` for that member lists `payments` with level none; root's `Allowed(auth.Root, "payments", auth.Read)` is false.
- `TestTunnelAllowed` (table over principal × grant × `clients` × address): granted user, no clients → `""`; ungranted user → `denied_actor`; granted user, address outside clients → `denied_client`; anonymous granted, repo without clients → `auth_required`; anonymous granted, address in clients → `""`; anonymous granted, address outside → `denied_client`; anonymous not granted → `auth_required`.
- `TestAnonymousTunnelGrants`: anonymous granted `payments` (no clients) and `object-storage` (clients) → `["payments"]`.
- `TestTunnelRefusedAggregates`: three `TunnelRefused` for the same caller, host and result inside one minute write one record, `Count` flushed as 3 on the next minute; a different result writes a second record.
- `TestPurgeInvalidateTunnelRefused`: `Purge` and `Invalidate` on `payments` as root → error wrapping `admin.ErrInvalid` with the `RefuseTunnel` sentence.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/auth ./internal/authz -count=1`
Expected: FAIL, `undefined: NamedLevel`.

- [ ] **Step 3: Implement**

`NamedSource` reads `r.repos[repo]` only; `LevelIn`/`SourceIn` branch on `s.Tunnel(repo)` before the hosted lookup. The direct `Rights.Level` calls outside `authz.LevelIn` were checked while writing this plan and need no change: `dashboard/access.go:29` runs only after `LevelIn` allowed the repo, and `authz/admin.go:76,112,121,142` filter object and search rows, which a tunnel repo never has. In `admin.go`, extend `needUnhosted` (rename to `needStored`, update its two callers) so that a tunnel repo returns `admin.RefuseTunnel(op, repo)`; mirror the check in `admin.Operations` where it refuses hosted repos (`o.hosted(repo)`), since the socket reaches it too. Comment `NamedSource` with rulings 2 and 10.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/auth ./internal/authz ./internal/admin/... ./internal/mcp ./internal/dashboard ./internal/adminui -count=1`
Expected: PASS (the last four prove the routing changed nothing for other repos).

- [ ] **Step 5: Commit**

```bash
git add internal/auth internal/authz internal/admin internal/audit
git commit -s -m "feat(authz): a tunnel repo is reached only through a grant that names it, never through '*' or root, so that adding one gives no existing account internet egress (tunnel spec §6.3, rulings 2 and 10)"
```

---

### Task 4: The address rules and the dialler

**Files:**
- Create: `internal/tunnel/address.go`, `internal/tunnel/dial.go`, `internal/tunnel/address_test.go`, `internal/tunnel/dial_test.go`

**Interfaces:**
- Produces:
  - `func Classify(a netip.Addr) (class string, private bool)`: classes `loopback`, `link-local`, `unspecified`, `multicast`, `broadcast` (`255.255.255.255`), `private`, `shared`, `unique local`, `""` for public; `private` true for the last three. IPv4-mapped addresses are unmapped first.
  - `type AddressError struct { Host string; Addr netip.Addr; Class string }` with `Error() == "<host> resolves to <addr>, a <class> address"` (spec §7.3).
  - `type Resolver interface { LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) }` (`*net.Resolver` satisfies it).
  - `type Dialer struct { Resolver Resolver; Dial func(ctx context.Context, network, addr string) (net.Conn, error); Timeout time.Duration; FallbackDelay time.Duration }`; zero values mean `net.DefaultResolver`, a `net.Dialer` with keep-alive, 10 s, 300 ms. Resolution gets its own 5 s timeout (spec §8.1).
  - `func ResolverFor(addr string) Resolver`: `net.DefaultResolver` for `""`; else `&net.Resolver{PreferGo: true, Dial: …}` that always dials `addr` (the network Go asks for, udp or tcp), for `tunnel.resolver` (spec ruling 12).
  - `func (d *Dialer) DialChecked(ctx context.Context, host string, port int, allowPrivate bool) (net.Conn, netip.AddrPort, error)`: errors are `*AddressError` (every address refused), `*DNSError` (wraps the lookup error), `*DialError{Timeout bool}` (every allowed attempt failed; `Timeout` when each one timed out).

- [ ] **Step 1: Write the failing tests**

`TestClassify` (table): `127.0.0.1`, `127.255.0.1`, `::1` loopback; `169.254.169.254`, `fe80::1` link-local; `0.0.0.0`, `::` unspecified; `224.0.0.1`, `ff02::1` multicast; `255.255.255.255` broadcast; `10.1.2.3`, `172.16.0.1`, `192.168.1.1` private; `100.64.0.1` shared; `fd00::1` unique local; `::ffff:127.0.0.1` loopback; `::ffff:10.0.0.1` private; `1.1.1.1`, `2606:4700::1111` public.

`dial_test.go`, with a fake `Resolver` (map host → addresses) and a fake `Dial` that records the addresses it is asked for and returns a `net.Pipe` end or an error:
- `TestDialRefusesLoopback`: `a.test → [127.0.0.1]` → `*AddressError` with the spec sentence; `Dial` never called.
- `TestDialPublicThenPrivate`: `a.test → [203.0.113.5, 10.0.0.1]`, the dial to the public address fails → the error is `*DialError` and `Dial` was called with `203.0.113.5:443` only: the private address is never dialled. With `allowPrivate` → `Dial` is called with both, in that order.
- `TestDialMetadataEvenWithAllowPrivate`: `169.254.169.254` refused with `allowPrivate`.
- `TestDialLiteralOnly`: every address passed to `Dial` is an IP literal with the port (no second resolution, spec §7.1).
- `TestDialRace`: `a.test → [2001:db8::1, 203.0.113.5]`, the IPv6 dial blocks until its context ends → the IPv4 dial starts after `FallbackDelay` (set 20 ms) and wins; the returned `AddrPort` is the IPv4 one.
- `TestResolverFor`: a stdlib-only DNS responder on `127.0.0.1:0` (UDP, A and AAAA, about 80 lines in `dnsfixture_test.go`; Plan W's e2e fixture reuses its shape) answering `api.test → 203.0.113.10`; `ResolverFor(addr).LookupNetIP(ctx, "ip", "api.test")` returns it.
- `TestDialErrors`: lookup error → `*DNSError`; every dial `os.ErrDeadlineExceeded` → `*DialError{Timeout: true}`; one refused, one timed out → `Timeout: false`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/tunnel -count=1`
Expected: FAIL, package has no Go files / undefined.

- [ ] **Step 3: Implement**

`Classify` on `netip.Addr` methods (`IsLoopback`, `IsLinkLocalUnicast`, `IsLinkLocalMulticast`, `IsMulticast`, `IsUnspecified`, `IsPrivate`) plus `100.64.0.0/10` and broadcast. `DialChecked`: resolve with `"ip"`, split accepted addresses (Classify, `private && !allowPrivate` refused) into the two families keeping the resolver's order, the family of the first accepted address being primary. The race (Go's `dialParallel` shape, written here because Go races only for a hostname and this dials literals):

```go
// primary tries its addresses one after the other; fallback starts after
// FallbackDelay, or as soon as primary has failed everything; the first
// connection wins and the other attempt is cancelled.
```

Each attempt gets its own `context.WithTimeout(ctx, d.Timeout)` and dials `netip.AddrPortFrom(a, port).String()`.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/tunnel -race -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tunnel
git commit -s -m "feat(tunnel): the address rules and a dialler that connects only to the address it checked, so that a DNS answer cannot point an allowed name at loopback, metadata or the private network (tunnel spec §7)"
```

---

### Task 5: The decision

**Files:**
- Create: `internal/tunnel/decide.go`, `internal/tunnel/decide_test.go`

**Interfaces:**
- Consumes: Task 2's `Config.TunnelRepos`, `Repo.MatchesHost`; Task 3's `TunnelAllowed`; `authz.Service.Authenticate(ctx, authorization, ip string) (auth.Principal, error)` and its `ErrNotToken`/`CredentialError`.
- Produces:
  - `type Authorizer interface { Authenticate(ctx context.Context, authorization, ip string) (auth.Principal, error); TunnelAllowed(p auth.Principal, repo *config.Repo, client netip.Addr) string }` (`*authz.Service` satisfies it).
  - `type Request struct { Host string; Port int; ProxyAuthorization []string; Client netip.Addr }` (all values of the header, so that two headers are refused as malformed, as `server.authenticate` does).
  - `type Decision struct { Repo *config.Repo; Candidates []*config.Repo; Principal auth.Principal; CredErr error; Result string; Status int; Message string }`: `Result == ""` means allowed.
  - `func Decide(ctx context.Context, cfg *config.Config, az Authorizer, req Request) Decision`

- [ ] **Step 1: Write the failing tests** (`decide_test.go`, fake `Authorizer`: tokens `km_good` → user `ci`, `km_revoked` → `CredentialError{Cause: auth.ErrTokenRevoked}`, `TunnelAllowed` from a table)

- `TestDecideHostNotListed`: `evil.test:443` → `403`, `denied_host`, `Message == "evil.test:443 is not in any tunnel repo of this instance"`, `Repo == nil`.
- `TestDecideNoCredentials`: listed host, no header, `TunnelAllowed(anonymous)` → `auth_required` → `407`, `auth_required`.
- `TestDecideBadCredentials`: `Bearer km_revoked` → `407`, `auth_failed`, `CredErr` set; two headers → `407`, `auth_failed`; `Basic base64("u:hunter2")` (Authenticate returns `ErrNotToken`) → `407`, `auth_failed`, never served as anonymous even where anonymous would be allowed (ruling 9).
- `TestDecideBasicCarriesToken`: `Basic base64("anything:km_good")` → passed through to `Authenticate` as the raw header value; allowed.
- `TestDecideDeniedActor`: `403`, `denied_actor`, `Message == "ci may not open tunnels to api.stripe.com:443"`.
- `TestDecideDeniedClient`: `403`, `denied_client`, `Message == "10.9.9.9 is not in the clients of object-storage"` (the first candidate whose `clients` refused, name order).
- `TestDecideFirstAllowedInNameOrder`: two candidates `a-pay`, `b-pay` both allowed → `Repo.Name == "a-pay"`; only `b-pay` allowed → `b-pay`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/tunnel -run Decide -count=1`
Expected: FAIL, `undefined: Decide`.

- [ ] **Step 3: Implement `Decide`**

Order of spec §6.1: candidates, then credentials (`len(ProxyAuthorization) > 1` or one empty value → `auth_failed` without calling `Authenticate`), then `TunnelAllowed` per candidate. When no candidate allows: the result is `auth_required` if any candidate said so for an anonymous principal, else `denied_client` if any said so, else `denied_actor`. The `407`'s challenge header is the server's job (Task 7).

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/tunnel -race -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tunnel/decide.go internal/tunnel/decide_test.go
git commit -s -m "feat(tunnel): the decision of who may open a tunnel to which host, with the spec's answer for every refusal (tunnel spec §6)"
```

---

### Task 6: The relay and the bounds

**Files:**
- Create: `internal/tunnel/relay.go`, `internal/tunnel/bounds.go`, `internal/tunnel/relay_test.go`, `internal/tunnel/bounds_test.go`

**Interfaces:**
- Produces:
  - `type Counters struct { In, Out atomic.Int64 }` (`In`: client to destination).
  - `func Relay(client, dest net.Conn, idle time.Duration, c *Counters) error`: returns when both directions are done or the idle timeout closed both; `ErrIdle` in the latter case.
  - `type Open struct { ID uint64; Repo, Host string; Port int; Addr netip.AddrPort; Actor, Token string; Client netip.Addr; Since time.Time; Counters *Counters }`
  - `type Bounds struct{...}`; `func NewBounds(max, perClient int) *Bounds`; `func (b *Bounds) Admit(client netip.Addr) (release func(), ok bool)`; `func (b *Bounds) Track(o *Open) (untrack func())`; `func (b *Bounds) List() []Open` (snapshot, oldest first); `func (b *Bounds) Count(repo string) int`.

- [ ] **Step 1: Write the failing tests**

`relay_test.go` over real loopback TCP pairs (`net.Listen("tcp","127.0.0.1:0")`, so `CloseWrite` exists):
- `TestRelayBothWays`: 1 MiB each way arrives intact; `c.In`, `c.Out` equal 1 MiB each.
- `TestRelayHalfCloseClient`: the client closes its write half after sending; the destination reads EOF and can still send a reply the client reads in full.
- `TestRelayHalfCloseDest`: the mirror image.
- `TestRelayIdle`: `idle = 100ms`, no traffic → `Relay` returns `ErrIdle` within 1 s and both conns are closed; with one byte every 50 ms for 400 ms → it does not return before the traffic stops.
- `TestRelayTLSHalfClose`: the client side is a `*tls.Conn` (as on a TLS tunnel listener): half-close uses `tls.Conn.CloseWrite`.

`bounds_test.go`:
- `TestBoundsPerClient`: `NewBounds(10, 2)`: two admits for `10.0.0.1` ok, the third refused, `10.0.0.2` ok; after one `release`, `10.0.0.1` ok again.
- `TestBoundsInstance`: `NewBounds(3, 3)` across three clients: the fourth refused.
- `TestBoundsConcurrent`: 200 goroutines admitting for one client with `NewBounds(1000, 50)` → exactly 50 succeed (`-race`).
- `TestBoundsList`: two tracked opens listed oldest first, `Count("payments")` 1, gone after `untrack`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/tunnel -run 'Relay|Bounds' -count=1`
Expected: FAIL, undefined.

- [ ] **Step 3: Implement**

`Relay`: two `io.Copy` goroutines through a counting writer that also stores the last-activity time (`atomic.Int64` of `time.Now().UnixNano()`); when one direction ends, `CloseWrite` on the other side's conn when it has one (`interface{ CloseWrite() error }`), else `Close`. An idle watcher ticks every `min(idle/4, time.Second)` and closes both conns once `idle` has passed with no activity. TCP keep-alive is set where the conns are made (Task 4's dialler, Task 7's listener), not here. `Bounds`: one mutex, a total count and `map[netip.Addr]int`.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/tunnel -race -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tunnel/relay.go internal/tunnel/bounds.go internal/tunnel/relay_test.go internal/tunnel/bounds_test.go
git commit -s -m "feat(tunnel): the relay with half-close and the idle timeout, and the bounds on open tunnels per client and per instance (tunnel spec §5.4, §8.2)"
```

---

### Task 7: The tunnel server

**Files:**
- Create: `internal/tunnel/server.go`, `internal/tunnel/server_test.go`

**Interfaces:**
- Consumes: Tasks 4–6; `*limiter.Limiter` (`Hold(ctx, addr) error`, `Failed(addr)`, `Succeeded(addr)`, `ErrTooManyAttempts`); `*metrics.Registry`; `*metrics.Events`; Task 3's `TunnelRefused` and `AuthFailed(c Caller, repo string, err error)`.
- Produces:
  - `type Auditor interface { TunnelRefused(c authz.Caller, repo, hostport, result string); AuthFailed(c authz.Caller, repo string, err error) }`
  - `type Record struct { Repo, Host string; Port int; Addr netip.AddrPort; Status int; Result string; In, Out int64; Duration time.Duration; Client netip.Addr; Actor, Token string }`: one per ended tunnel and per refusal (spec §9.1).
  - `type Options struct { Config *config.Config; Authz Authorizer; Audit Auditor; Limiter *limiter.Limiter; Dialer *Dialer; Registry *metrics.Registry; Events *metrics.Events; Logger *slog.Logger; Observe func(Record); Now func() time.Time }` (`Observe` is Plan W's hook for the dashboard; nil is fine).
  - `func New(o Options) *Server`
  - `func (s *Server) Serve(ln net.Listener) error`: returns `net.ErrClosed` after `StopAccepting`.
  - `func (s *Server) StopAccepting()`: closes the listener, tunnels keep relaying.
  - `func (s *Server) CloseAll()`: closes every open tunnel now.
  - `func (s *Server) Wait(ctx context.Context) error`: until every tunnel has ended or ctx is done.
  - `func (s *Server) Open() []Open`: for Plan W's `tunnel ls`.

- [ ] **Step 1: Write the failing tests** (`server_test.go`: a `Server` on `127.0.0.1:0` with a fake `Authorizer`; the `Dialer` has a fake `Resolver` mapping `api.test → 203.0.113.10` and a fake `Dial` that connects any public literal to a local echo server, since loopback is refused even with `allow_private`. Clients are raw `net.Conn`s writing request text, plus one `net/http` client using `Transport.Proxy`.)

- `TestServeTunnelEcho`: `CONNECT api.test:443 HTTP/1.1\r\nHost: api.test:443\r\nProxy-Authorization: Bearer km_good\r\n\r\n` → `HTTP/1.1 200 Connection Established\r\n\r\n`, then bytes echo; after both close, `Observe` got one `Record{Repo: "payments", Host: "api.test", Port: 443, Addr: 203.0.113.10:443, Status: 200, Result: "tunnel", Actor: "ci", In: n, Out: n}`, and the log has one `request` line with `repo, host, port, address, status, result, bytes_in, bytes_out, duration_ms, client, actor, token`.
- `TestServePipelinedBytes`: the header block and `hello` in one write → the echo server receives `hello` first.
- `TestServeGoClient`: `http.Client{Transport: &http.Transport{Proxy: http.ProxyURL("http://x:km_good@"+addr)}}` reaching an `httptest.NewTLSServer` through the fake dial → 200 (Go sends credentials on the first `CONNECT`).
- `TestServeAnswers` (table, raw requests): `GET http://api.test/ HTTP/1.1` → `405`, `Allow: CONNECT`, body `this listener only opens HTTPS tunnels (CONNECT); plain HTTP is not proxied`; `CONNECT api.test HTTP/1.1` (no port) → `400`; `CONNECT 203.0.113.10:443` → `400`; `CONNECT [::1]:443` → `400`; host not listed → `403` + `denied_host` line; no credentials → `407` with `Proxy-Authenticate: Basic realm="KissMirror"`; resolver error → `502` `dns_error`; dial timeouts → `504` `dial_error`; `127.0.0.1` answer → `403` `denied_address` with the §7.3 sentence. Every refusal produces one `Record` and, except `limit`, one `TunnelRefused` call with the same result.
- `TestServeHeaderLimits`: 17 KiB of headers → connection closed, no `200`; nothing sent for 10 s → closed (set the header timeout through an unexported field to 100 ms in the test).
- `TestServeLimiter`: six bad tokens from one address → the sixth waits or answers `429` with `Retry-After: 10` and `result: auth_limited` (the auth spec §6.2 limiter's answer; the spec's §6.2 table has no row for it, recorded in the plan's rulings below).
- `TestServeBounds`: `max_tunnels_per_client: 1`, one open tunnel → a second `CONNECT` gets `503`, `Retry-After: 1`, `result: limit`; one `warn` event `the tunnel listener refused a connection: max_tunnels_per_client (1) reached for 127.0.0.1`, and not a second one within the hour (inject `Now`).
- `TestServeStopAccepting`: after `StopAccepting`, a new dial fails, the open tunnel still echoes; `CloseAll` ends it; `Wait` returns nil.
- `TestServeLogErrorsOnly`: `log.requests: errors` → no line for an opened tunnel, one for a refusal; `none` → no line.
- Metrics after the above: `kissmirror_tunnel_requests_total{repo="payments",result="tunnel"} 1`, `{repo="",result="denied_host"} 1`; `kissmirror_tunnels_open{repo="payments"}` back to 0; `kissmirror_tunnel_bytes_total{repo="payments",direction="in"}` equals `In`; `kissmirror_tunnel_duration_seconds` has one observation. Series seeded at 0 for every tunnel repo at `New`.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/tunnel -run Serve -count=1`
Expected: FAIL, undefined.

- [ ] **Step 3: Implement**

Per connection: set a 10 s deadline, wrap in `bufio.NewReaderSize(io.LimitReader(conn, 16<<10), 4096)` read through `http.ReadRequest`; clear the deadline; parse `r.Host` (authority form) with `net.SplitHostPort`, refuse an IP literal; client address from `conn.RemoteAddr()` only (spec §6.1). `Decide`; on `auth_failed`: `Limiter.Hold` then `Failed`, `AuthFailed` unless limited; on success `Succeeded`. `Bounds.Admit` before dialling (spec §8.2). Dial with `Dialer.DialChecked(ctx, host, port, repo.AllowPrivate)`. On `200`, forward `reader.Buffered()` bytes to the destination first, then `Relay(conn, dest, idle, counters)`. Responses are written by hand as `HTTP/1.1 <code> <text>\r\nContent-Type: text/plain; charset=utf-8\r\nConnection: close\r\n...\r\n\r\n<line>\n`, then the conn is closed. Metrics names exactly as spec §9.3, `DurationBuckets` for the histogram. The log line is `logger.Info("request", ...)` with the §9.1 fields; the filter is `all` → every line, `errors` → `Result != "tunnel"`, `none` → nothing. The "once per hour" event follows `upstream/registry.go`'s `noteRateLimit` pattern.

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/tunnel -race -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/tunnel/server.go internal/tunnel/server_test.go
git commit -s -m "feat(tunnel): the tunnel listener, which reads only the request line and headers, answers every refusal with its reason, and logs, counts and audits each tunnel (tunnel spec §5, §8, §9.1-§9.3)"
```

---

### Task 8: Wiring into `serve`, the stub format, start-up warnings, acceptance

**Files:**
- Create: `internal/format/tunnel/tunnel.go`, `internal/format/tunnel/tunnel_test.go`, `internal/server/tunnel.go`, `cmd/kissmirror/serve_tunnel_test.go`
- Modify: `internal/server/server.go` (`Options.Tunnel`, `Listen`, `Serve`, `Shutdown`, `TunnelAddr`), `cmd/kissmirror/formats.go`, `cmd/kissmirror/serve_cmd.go`, `internal/adminui/objects.go` and `internal/dashboard` only if Step 4 shows a tunnel repo there (see below), `CHANGELOG.md`

**Interfaces:**
- Consumes: Task 7's `tunnel.Server`; Task 2's `TunnelWarnings`; Task 3's `AnonymousTunnelGrants`.
- Produces:
  - `tunnel.New(deps format.Deps) format.Format` in `internal/format/tunnel`: `Name() == "tunnel"`, `Handler(repo)` answers every path `404` with `<repo> is a tunnel repo: it has no path here; point the client's HTTPS proxy at the tunnel listener`, `PackageName` returns `""`, `Guides()` returns nil (Plan W fills it).
  - `server.Options.Tunnel *tunnel.Server`; `func (s *Server) TunnelAddr() string` (`""` when none).

- [ ] **Step 1: Write the failing tests**

`internal/format/tunnel/tunnel_test.go` `TestHandler404`: `GET /payments/x` → 404 with the sentence.

`cmd/kissmirror/serve_tunnel_test.go`, booting `serve` in-process the way `serve_hosted_test.go` does, with a fixture TLS server on loopback, the tunnel repo's `allow_private` unneeded because the test injects the `Dialer` through the serve hooks (add a `hooks.tunnelDialer` beside the existing test hooks) mapping `api.test` to the fixture:
- `TestServeNoTunnelUnchanged` (acceptance 1): a config without `tunnel` opens no extra port (`srv.TunnelAddr() == ""`), and `CONNECT api.test:443` on the main listener gets the same answer as on `main` before this plan (404, logged with method `CONNECT`), as does an oci repo listener.
- `TestServeTunnelCurlLike` (acceptance 2): a service account `ci` granted `payments` by name fetches `https://api.test/` through the tunnel listener with a Go client using `Proxy`; the same account gets `403` and the §6.2 line for `other.test`.
- `TestServeStarGrantDoesNotTunnel` (acceptance 3): a group with `*: read` → `403 denied_actor`; after `group grant <g> payments read` (through the admin socket) → tunnel opens, without a restart.
- `TestServeAnonymousNeedsClients` (acceptance 4): anonymous granted `payments` (no `clients`) → `407`; anonymous granted `office` with `clients: [127.0.0.1]` → tunnel opens without credentials.
- `TestServeAddressRules` (acceptance 5): fixture names resolving to `127.0.0.1`, `169.254.169.254`, `10.0.0.1` → `403 denied_address`; `10.0.0.1` served once the repo sets `allow_private: true` (the injected dial maps it to the fixture).
- `TestServeTunnelLogAndAudit` (acceptance 7): one `request` line with actor, host, address, `duration_ms`, `bytes_in`, `bytes_out` per tunnel; one line and one `tunnel.refused` audit record per refusal (`kissmirror audit` output).
- `TestServeTunnelWarnings` (acceptance 8): the bypass warning for a host shared with `pypi` and the plain-HTTP warning appear in the start log and as events; the anonymous-without-clients warning names the repo: `anonymous is granted tunnel repo payments, which sets no clients: requests without credentials are refused (tunnel spec §6.3)`.
- `TestServeTunnelTLS`: with `tls` set, the tunnel listener speaks TLS (`https://` proxy URL in the Go client), offers ALPN `http/1.1` only.
- `TestServeTunnelDrain`: SIGTERM (the test's shutdown hook) → new `CONNECT`s refused at once, an open tunnel still echoes during the drain, closed after `shutdown_drain` + grace (set both small); a second signal closes it at once.
- `TestServeTunnelRepoInert`: with a tunnel repo configured, `kissmirror admin cleanup` runs, `admin status` lists the repo without error, `admin purge payments` answers the `RefuseTunnel` sentence, no directory `<data>/store/payments` (or the store's equivalent path) is created, and the admin UI objects page does not list it.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/format/tunnel ./cmd/kissmirror -run 'Tunnel|NoTunnel|StarGrant|Anonymous|AddressRules' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

- `formats.go`: add `tunnel.New(deps)` to `newFormats` (then `server.New`'s format loop needs no change).
- `server.go`: in `Listen`, when `o.Tunnel != nil`, `net.Listen("tcp", cfg.Tunnel.Listen)`, wrapped in `tls.NewListener` with a clone of `s.tlsCfg` whose `NextProtos = []string{"http/1.1"}` when TLS is on. `Serve` runs `o.Tunnel.Serve(ln)` in a goroutine like the repo listeners. `Shutdown`: `StopAccepting()` beside `closeAdmin()` at the start; after the main servers' graceful stop (drain + grace), `Wait(ctx)` with what is left of the grace, then `CloseAll()`; a cancelled ctx (second signal) calls `CloseAll()` at once.
- `serve_cmd.go`: build `tunnel.New(tunnel.Options{...})` when `cfg.Tunnel.Listen != ""`, its `Dialer.Resolver` from `tunnel.ResolverFor(cfg.Tunnel.Resolver)`, sharing `failures` (the limiter), `reg`, `events`, `az`, the logger; pass it as `server.Options.Tunnel`; add a `"listening"` line `tunnel <addr>`; add `warnTunnel(cfg, az, log, events)` to the warnings at `:379-384`, printing `cfg.TunnelWarnings()` and `az.AnonymousTunnelGrants()` with `log.Warn` + `events.Add` (the `warnMavenGroupNames` pattern). `config check` prints `cfg.TunnelWarnings()` the way it prints `maven.NameWarnings`.
- Inertness: run `TestServeTunnelRepoInert` first; fix only what it shows. Expected from the code survey: the admin UI objects page (`adminui/objects.go:144`) lists every repo, so filter `Tunnel()` repos out there; dashboard cards are Plan W's (a tunnel repo shows as an empty card until then, acceptable for one plan).
- `CHANGELOG.md` under `## [Unreleased]`: `- Tunnel repos: KissMirror can open HTTPS tunnels (CONNECT) to an allowlist of hosts written in the configuration, for the accounts granted the repo by name, so that an isolated network needs one way out. Off unless tunnel.listen and a tunnel repo are configured.`

- [ ] **Step 4: Run them to see them pass**

Run: `make vet && make test && make e2e-quick`
Expected: PASS (e2e-quick proves the new format changes no existing row).

- [ ] **Step 5: Commit**

```bash
git add internal/format/tunnel internal/server cmd/kissmirror internal/adminui CHANGELOG.md
git commit -s -m "feat(serve): the tunnel listener runs beside the others and drains with them, so that a configured tunnel repo is served and an unconfigured instance behaves exactly as before (tunnel spec §5, §8.3, §14)"
```

---

## Rulings this plan makes within the spec

- **V1. The dialler races literals itself** (Task 4). Go's dialler races only when given a hostname, which would resolve a second time after the check; the plan resolves once, checks, and races the accepted literals with Go's 300 ms fallback delay. This is spec §7.1's "raced as Go's dialler does" kept with its "no second resolution".
- **V2. The limiter's answer on the tunnel listener is `429`, `Retry-After: 10`, `result: auth_limited`** (Task 7), as on every other listener (auth spec §6.2). Spec §6.2's table has no row for it; `auth_limited` joins the `result` values of §9.1.
- **V3. A tunnel repo is backed by a stub format** (Task 8) so that `server.New` keeps its "every repo has a format" rule and Plan W's guides sit under `internal/format/tunnel/guides/`, as AGENTS.md expects; its repo path on the main listener answers 404 with a pointer to the tunnel listener.
- **V4. The idle watcher ticks every `min(idle/4, 1s)`** (Task 6) and the tests use a 100 ms idle timeout instead of a fake clock (spec §14 says fake clock): the relay's activity is real I/O, which a fake clock would not drive.
- **V5. The refusal of `purge` and `invalidate` is `400` with `RefuseTunnel`'s sentence**, the shape of the hosted refusal.

## Spec coverage

§4 → Tasks 1, 2. §5 → Task 7 (5.1, 5.3, 5.4), Task 8 (5.2 TLS). §6 → Tasks 3, 5, 7. §7 → Task 4. §8 → Tasks 6, 7, 8. §9.1–9.3 → Task 7; §9.4 → Plan W. §10 → Plan W. §13.1 gateway → Plan W (init, matrix row); a gateway-only config is exercised by `TestServeTunnelCurlLike` when run with no other repo (add that variant). §14 acceptance 1–5, 7, 8 → Task 8; 6 (ACME) → Plan W. §15 `auth`, `authz`, `upstream`, `config`, `server`, `cmd` → Tasks 2, 3, 8; `mcp`, `admin` list, `adminui`, `dashboard`, `guides` → Plan W.
