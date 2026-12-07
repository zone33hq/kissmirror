# Plan W: tunnel repos, operations (dashboard, CLI, guides, client matrix) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An operator sees and checks tunnel repos (dashboard figures, `kissmirror tunnel ls`, `kissmirror tunnel check`, the admin UI list, presets, init, MCP), and a user gets a tested guide per client; the client matrix runs those guides verbatim, an ACME client included, against plain-HTTP and TLS tunnel listeners and a gateway instance.

**Architecture:** Plan V's `tunnel.Server` already reports every ended tunnel and refusal through `Options.Observe` and lists open tunnels with `Open()`. This plan adds hourly tallies fed by `Observe`, two admin-socket endpoints, two CLI subcommands, an admin UI page, the dashboard card branch, the `tunnel` guides under `internal/format/tunnel/guides/`, and e2e fixtures: a TLS origin, a DNS responder that the e2e instance names in `tunnel.resolver`, and Pebble.

**Tech Stack:** Go 1.26 standard library; the e2e harness (`test/e2e`, Docker); Pebble and lego images pinned by digest.

**Spec:** `docs/superpowers/specs/2026-12-07-kissmirror-tunnel-design.md` (§9.4, §10, §13.1, §14). Requires Plan V (`2026-12-07-kissmirror-v-tunnel-core.md`) merged.

## Global Constraints

- Everything in Plan V's Global Constraints.
- A guide snippet ships only with the matrix row that runs it verbatim (step-1 §2, AGENTS.md).
- The dashboard shows a tunnel repo only to whoever can read it, through `authz.LevelIn` (which Plan V made name-only for tunnel repos) (spec §9.4).
- `tunnel check` connects nowhere (spec §9.4).
- Matrix images are pinned by digest and covered by Renovate like the others (CI spec); tunnel rows are `tier: full` except one curl row in `quick`.
- Never mention the marketing site or SEO anywhere (project rule).

## Review Focus

1. **A dashboard viewer who reads every mirror through `*`** sees no tunnel card, no tunnel event and no tunnel figure in `/_status`: Task 1 pins it.
2. **`tunnel check --as` naming a principal that does not exist, or a token id instead of a name:** expected a one-line error, exit 2, no stack. Task 3 pins it.
3. **`client-config payments` when `tunnel.listen` is `":3128"`** (any-host bind): the proxy URL uses the `--host` value or the main listener's host with port 3128, never `:3128` alone. Task 5 pins it.
4. **wget given an `https://` proxy URL by mistake**: its guide never prints one (spec §5.2). Task 5 pins it.
5. **Open tunnels at the moment of `tunnel ls` with a zero-byte tunnel and a tunnel opened by anonymous** (actor `anonymous`, no token): listed, not dropped. Task 2 pins it.

---

## File Structure

| File | Responsibility |
|---|---|
| `internal/tunnel/tallies.go` (new) | 24 hourly buckets per repo: opened, refused, bytes in/out |
| `internal/dashboard/{status.go,page.go,page.tmpl,access.go}` | the tunnel card and its `/_status` figures |
| `internal/admin/authapi/tunnels.go` (new) | `GET /tunnels`, `POST /tunnel/check` on the admin socket |
| `internal/tunnel/check.go` (new) | the explanation of the §6.1 decision, offline-capable |
| `cmd/kissmirror/tunnel_cmd.go` (new) | `kissmirror tunnel ls`, `kissmirror tunnel check` |
| `internal/adminui/{ui.go,tunnels.go,templates/tunnels.tmpl}` | the admins' open-tunnel list |
| `internal/mcp/tools.go` | hosts in a tunnel repo's entry |
| `cmd/kissmirror/{presets_cmd.go,init_cmd.go}`, `internal/config/starter.go` | tunnel hosts after upstream hosts; `init --formats tunnel` |
| `internal/format/tunnel/{guides.go,guides/*.tmpl}` | six guides |
| `internal/guides/guides.go` | `Data.TunnelURL` |
| `test/e2e/{fixture/tunnel/,instance_test.go,matrix.yaml,matrix_test.go}` | TLS origin, DNS responder, Pebble, the rows |
| `test/bench/loadgen/tunnel_*.go`, `bench/results/README.md` | the benchmark row |
| `README.md`, `CHANGELOG.md` | the limits of spec §12, the user-facing lines |

---

### Task 1: Tallies and the dashboard card

**Files:**
- Create: `internal/tunnel/tallies.go`, `internal/tunnel/tallies_test.go`
- Modify: `internal/dashboard/status.go`, `page.go`, `page.tmpl`, `access.go`, their tests; `cmd/kissmirror/serve_cmd.go` (wire `Observe` and `dashboard.Deps`)

**Interfaces:**
- Consumes: Plan V `tunnel.Record`, `tunnel.Options.Observe`, `(*tunnel.Server).Open()`, `(*tunnel.Bounds).Count`.
- Produces:
  - `type Figures struct { Open, Opened, Refused int; In, Out int64 }`
  - `func NewTallies(now func() time.Time) *Tallies`; `func (t *Tallies) Observe(r Record)`; `func (t *Tallies) Figures(repo string) Figures` (last 24 hours, `Open` filled by the caller).
  - `dashboard.Deps.Tunnels func(repo string) tunnel.Figures` (nil when no tunnel listener).
  - `RepoDoc.Type == "tunnel"` and `RepoDoc.Tunnel *TunnelDoc{Hosts []string; Open, Opened24h, Refused24h int; BytesIn24h, BytesOut24h int64}`.

- [ ] **Step 1: Write the failing tests**
  - `TestTalliesWindow`: records at t, t+1h, t+25h → at t+25h `Figures` counts only the last two; a refusal with `Repo == ""` (`denied_host`) counts nowhere.
  - `TestStatusTunnelRepo` (dashboard): a config with `payments` and a `Tunnels` stub → `RepoDoc{Type: "tunnel", Tunnel: &TunnelDoc{Hosts: ["api.stripe.com:443"], Open: 1, Opened24h: 3, …}}`, no `Store`, `Upstreams` or cleanup figures.
  - `TestFilterHidesTunnelFromStar`: a viewer with `*: read` → `payments` absent from the filtered doc and from events; a viewer granted `payments` → present.
  - `TestPageTunnelCard`: the rendered page shows the hosts, "open", "opened (24 h)", "refused (24 h)", bytes each way, and no objects or guides-of-the-mirror links (the guides link stays: Task 5's guides).
- [ ] **Step 2:** Run `go test ./internal/tunnel ./internal/dashboard -count=1`; expected FAIL.
- [ ] **Step 3: Implement.** Tallies: `[24]bucket` per repo indexed by hour, cleared when reused. In `repoDoc`, a `repo.Tunnel()` branch fills `TunnelDoc` and leaves the cache figures zero; `page.tmpl` `card` gets an `{{if .Tunnel}}` block. `serve_cmd.go`: one `tunnel.NewTallies(time.Now)` passed as `Observe` and read by `Deps.Tunnels`, which adds `Bounds.Count(repo)`.
- [ ] **Step 4:** Run `go test ./internal/tunnel ./internal/dashboard ./cmd/kissmirror -count=1`; expected PASS.
- [ ] **Step 5: Commit** `feat(dashboard): a tunnel repo's card shows its hosts, open tunnels and the last day's tunnels, refusals and bytes, to whoever reads it (tunnel spec §9.4)`

---

### Task 2: `tunnel ls` and the admin UI list

**Files:**
- Create: `internal/admin/authapi/tunnels.go`, `cmd/kissmirror/tunnel_cmd.go`, `internal/adminui/tunnels.go`, `internal/adminui/templates/tunnels.tmpl`, tests beside each
- Modify: `internal/admin/authapi/authapi.go` (`Options.Tunnels func() []tunnel.Open`, route), `internal/adminui/ui.go` (`pathTunnels = "/_admin/tunnels"`, `rightOf` → `adminRight`, `serve` case, `nav()` link shown only when a tunnel listener exists, `pageNames`), `cmd/kissmirror/serve_cmd.go`

**Interfaces:**
- Produces:
  - `authapi.PathTunnels = "/tunnels"`, `GET` → `TunnelsResult{Tunnels []TunnelDoc}` with `TunnelDoc{ID uint64; Repo, Host string; Port int; Address, Actor, Token, Client string; Since time.Time; AgeSeconds int64; BytesIn, BytesOut int64}`.
  - `register("tunnel", "list open tunnels or explain a tunnel decision (ls, check)", runTunnel)`.
- [ ] **Step 1: Write the failing tests**
  - `TestTunnelsEndpoint`: two open tunnels (one by anonymous with zero bytes) → both in the JSON, oldest first, anonymous with `Actor: "anonymous"`, `Token: ""`.
  - `TestTunnelLs` (cmd, through `newCLI`/`call` against a test socket): columns `REPO HOST ACTOR CLIENT AGE IN OUT`, one line per tunnel, ages as `1h2m`, bytes human (`1.5 MiB`, the helper `admin ls` uses); `no open tunnel` when empty; with no tunnel listener configured: `no tunnel listener is configured` and exit 0.
  - `TestAdminUITunnelsPage`: an admin sees the list; a non-admin gets the page's usual 403; the nav link is absent with no tunnel listener.
- [ ] **Step 2:** Run the three packages' tests; expected FAIL.
- [ ] **Step 3: Implement** with the `groups` endpoint (`authapi.go:452`) and `runAccess` (`auth_cmd.go:665`) as models; the admin UI page with `usersPage` (`identities.go:164`).
- [ ] **Step 4:** Run `go test ./internal/admin/... ./internal/adminui ./cmd/kissmirror -count=1`; expected PASS.
- [ ] **Step 5: Commit** `feat(admin): kissmirror tunnel ls and the admin UI list what is open, by whom and to where, since revoking a token does not close its tunnel (tunnel spec §8.4, §9.4)`

---

### Task 3: `tunnel check`

**Files:**
- Create: `internal/tunnel/check.go`, `internal/tunnel/check_test.go`
- Modify: `internal/admin/authapi/tunnels.go` (`POST /tunnel/check`), `cmd/kissmirror/tunnel_cmd.go`

**Interfaces:**
- Consumes: Plan V `Decide`'s candidate logic, `config.TunnelHost`, `authz.Service.TunnelAllowed`.
- Produces:
  - `type Explanation struct { Host string; Port int; Candidates []CandidateDoc; GrantsConsulted bool; Verdict, Result string }` with `CandidateDoc{Repo string; Clients []string; ClientMatch *bool; Grant string /* group or "" */; Allowed *bool}`.
  - `func Explain(cfg *config.Config, az CheckAuthorizer /* nil offline */, hostport, as string, from netip.Addr) (Explanation, error)`; `CheckAuthorizer` resolves a principal by name (user or service account, `anonymous`) and answers `TunnelAllowed` and `SourceIn`.
  - `authapi.PathTunnelCheck = "/tunnel/check"`, body `{host, as, from}`.
- [ ] **Step 1: Write the failing tests**
  - `TestExplainNoCandidate`: `evil.test` → `Verdict: "refused"`, `Result: "denied_host"`, no candidates.
  - `TestExplainGrantMissing`: `api.stripe.com --as ci` where `ci` has `*: read` → candidate `payments`, `Grant: ""`, `Allowed: false`, `Result: "denied_actor"`, and the text output says `a '*' grant never covers a tunnel repo; grant payments by name`.
  - `TestExplainClients`: `--from 10.9.9.9` on `object-storage` → `ClientMatch: false`, `denied_client`.
  - `TestExplainOffline`: `az == nil` → `GrantsConsulted: false`, candidates and `clients` match filled, output line `the admin socket is unreachable: grants were not consulted`.
  - `TestExplainUnknownPrincipal`: `--as nobody` → error `no user or service account named nobody`, exit 2.
  - `TestExplainNeverDials`: a `Dialer` whose `Dial` fails the test if called is never used (`Explain` takes none).
- [ ] **Step 2:** Run; expected FAIL.
- [ ] **Step 3: Implement.** The CLI posts to the socket; on a connection error it loads the config (`--config`) and calls `Explain` with `az == nil`. Text output: one line per candidate, then the verdict.
- [ ] **Step 4:** Run `go test ./internal/tunnel ./internal/admin/... ./cmd/kissmirror -count=1`; expected PASS.
- [ ] **Step 5: Commit** `feat(cli): kissmirror tunnel check explains, without connecting, why a host is or is not reachable for an account from an address (tunnel spec §9.4)`

---

### Task 4: Presets, init, MCP

**Files:**
- Modify: `cmd/kissmirror/presets_cmd.go`, `internal/config/starter.go`, `cmd/kissmirror/init_cmd.go`, `internal/mcp/tools.go`, their tests

**Interfaces:**
- Produces: `config.SelectStarter` accepts the item `tunnel`; `StarterSelection.Tunnel bool`; `RenderStarter` writes the gateway starter of spec §13.1 when `tunnel` is the only item, and adds the `tunnel:` block and a placeholder repo otherwise. MCP's repo entry gains `Hosts []string` for tunnel repos.
- [ ] **Step 1: Write the failing tests**
  - `TestPresetsTunnelHosts`: `presets --config f` with a tunnel repo prints, after the upstream table, a `TUNNEL REPO  HOSTS` table: `payments  api.stripe.com:443`.
  - `TestInitTunnelOnly`: `init --formats tunnel` output loads with `config.Load` (data dir optional), has `tunnel.listen: ":3128"`, one tunnel repo `example` with host `api.example.com`, no other repo, and the comment lines of §13.1 (main listener, identities of its own).
  - `TestInitTunnelWithPypi`: `--formats pypi,tunnel` → the pypi starter plus the block and placeholder.
  - `TestMCPReposTunnel`: a reader granted `payments` gets `{name: payments, format: tunnel, hosts: [...]}`; a `*: read` reader does not get it.
- [ ] **Step 2:** Run; expected FAIL.
- [ ] **Step 3: Implement.** `tunnel` is not a catalogue format, so `SelectStarter` handles it before the catalogue lookup, and `starterError`'s list of formats names it.
- [ ] **Step 4:** Run `go test ./internal/config ./internal/mcp ./cmd/kissmirror -count=1`; expected PASS.
- [ ] **Step 5: Commit** `feat(cli): presets list tunnel hosts beside upstream hosts, and init --formats tunnel prints a gateway instance, so that the outbound firewall rule and a separate gateway are each one command away (tunnel spec §4.3, §13.1)`

---

### Task 5: The guides

**Files:**
- Create: `internal/format/tunnel/guides.go`, `internal/format/tunnel/guides/{common,curl,wget,python,go,git,acme}.tmpl`, `internal/format/tunnel/guides_test.go`
- Modify: `internal/format/tunnel/tunnel.go` (`Guides()`), `internal/guides/guides.go` (`Data.TunnelURL`, filled by `DataForConfig` and `DataForHost`), `cmd/kissmirror/client_config_cmd.go` (nothing if `DataForConfig` fills it; check)

**Interfaces:**
- Produces: `guides.Data.TunnelURL string`: `https://` when `tls` is set else `http://`, the host of `Data.Host`, the port of `tunnel.listen`; `""` with no tunnel listener. Guide envs `curl`, `wget`, `python`, `go`, `git`, `acme`; snippet ids `curl`, `curl.token`, `wget.env`, `python.env`, `go.env`, `git.config`, `acme.env`.
- Snippet content (the rows run them verbatim, so these are fixed):
  - `curl`: `curl --proxy {{.TunnelURL}} --proxy-user "token:$KISSMIRROR_TOKEN" https://<first host>/` (host and port from the repo's first entry; a wildcard entry is written as `<label>.<suffix>` with a comment).
  - `wget.env`: `export https_proxy=http://token:$KISSMIRROR_TOKEN@<host>:<port>/`, always `http://` (spec §5.2), with the pitfall line that names the trusted network or `clients`.
  - `python.env`, `go.env`: `export HTTPS_PROXY={{proxy URL with token:$KISSMIRROR_TOKEN@}}` and `export NO_PROXY=…` left to the user's existing value.
  - `git.config`: `git config --global http.https://<first host>/.proxy {{proxy URL with credentials}}`.
  - `acme.env`: `export HTTPS_PROXY=…` plus the note that the ACME directory and the CA's validation are two different directions: only the client's calls go through the tunnel.
  - Every guide's `check` block proves the traffic goes through the tunnel: `kissmirror tunnel ls` on the server or the `request` log line, and a host outside the repo answering the §6.2 `403` line.
  - Every guide's `pitfalls` include spec §12's four limits in one line each.
- [ ] **Step 1: Write the failing tests**
  - `TestTunnelGuidesRender`: for each env, `Render` with `Host: "https://km.example:8443"`, `tunnel.listen: ":3128"`, `tls` set → the snippet contains `https://km.example:3128`; wget's contains `http://km.example:3128`.
  - `TestTunnelGuideAnyHostBind`: `tunnel.listen: ":3128"` and `client-config payments --env curl --host km.internal` → `https://km.internal:3128` (Review Focus 3).
  - `TestTunnelGuideNoListener`: `TunnelURL == ""` → `Render` returns an error `tunnel.listen is not set: this repo cannot be reached`.
  - `TestClientConfigTunnel` (cmd): `kissmirror client-config payments` lists the six envs.
- [ ] **Step 2:** Run; expected FAIL.
- [ ] **Step 3: Implement** with `internal/format/raw/guides.go` as the model (`//go:embed guides/*.tmpl`, `newGuide(env, title, snippet{...})`).
- [ ] **Step 4:** Run `go test ./internal/format/tunnel ./internal/guides ./cmd/kissmirror -count=1`; expected PASS.
- [ ] **Step 5: Commit** `feat(tunnel): guides for curl, wget, Python, Go, git and an ACME client, written for the listener's real scheme and port (tunnel spec §10)`

---

### Task 6: The e2e fixtures and the client rows

**Files:**
- Create: `test/e2e/fixture/tunnel/origin.go` (TLS origin), `test/e2e/fixture/tunnel/dns.go` (UDP/TCP A/AAAA responder, the shape of Plan V's `dnsfixture_test.go`), tests
- Modify: `test/e2e/instance_test.go` (a tunnel listener, plain by default and a second instance with `tls` for the TLS variants; `tunnel.resolver` pointing at the DNS fixture; a service account `tunnel-ci` granted `payments` and its token in the rows' env), `test/e2e/matrix_test.go` (row fields `tunnel_tls bool`, template variables `.TunnelURL`, `.OriginHost`, `.OriginCA`), `test/e2e/matrix.yaml`

**Interfaces:**
- The DNS fixture answers `origin.tunnel.test` and `pebble.tunnel.test` with the host address the containers reach (on Linux the host's address on the Docker bridge, on macOS the first non-loopback IPv4 of the host) and `loopback.tunnel.test` with `127.0.0.1`. The e2e tunnel repo `payments` lists `origin.tunnel.test:8443` and sets `allow_private: true` (the fixture's address is private; the loopback name stays refused).
- The origin serves `GET /` → `KM-TUNNEL-ORIGIN-OK` with a certificate for `origin.tunnel.test` from a test CA the rows trust through `.OriginCA` placed in the container.
- [ ] **Step 1: Write the rows** (they fail until the fixtures exist):
  - `tunnel-curl` (`curlimages/curl`, `tier: quick`, snippets `[curl]`): runs the snippet, asserts `KM-TUNNEL-ORIGIN-OK`; then `curl --proxy … https://loopback.tunnel.test/` asserts stdout or stderr contains `CONNECT tunnel failed, response 403` and the instance log has `denied_address`; `https://evil.tunnel.test/` → `403` with `denied_host`. Its TLS twin `tunnel-curl-tls` (`tier: full`, `tunnel_tls: true`).
  - `tunnel-wget` (`buildpack-deps:bookworm-curl`, GNU wget): `wget.env` then `wget -qO- --ca-certificate=… https://origin.tunnel.test:8443/`; plain only.
  - `tunnel-python` (`python:3.13-slim`): `python.env`, then `python3 -c "from pip._vendor import requests; print(requests.get('https://origin.tunnel.test:8443/', verify='/ca.pem').text)"`. `pip._vendor.requests` is the requests library vendored by pip, which honours the same environment variables; it keeps the row offline without vendoring wheels. Plain and TLS twins.
  - `tunnel-go` (`golang:1.26` pinned): `go.env`, then a ten-line `main.go` from the row's `setup` doing `http.Get` with the CA; plain and TLS.
  - `tunnel-git` (`buildpack-deps:bookworm-scm`): `git.config`, then `git ls-remote https://origin.tunnel.test:8443/repo.git` against a dumb-HTTP repository the origin serves as static files (`info/refs` and `HEAD`, from a fixture repository built at start), with `GIT_SMART_HTTP=0`; plain and TLS.
- [ ] **Step 2:** Run `make e2e` filtered to the rows (`KISSMIRROR_E2E_ROWS=tunnel-` if the harness has a row filter; else the `-run` pattern the harness documents); expected FAIL.
- [ ] **Step 3: Implement the fixtures and the harness fields.**
- [ ] **Step 4:** Run `make e2e-quick` and the tunnel rows of `make e2e`; expected PASS, and the existing rows unchanged.
- [ ] **Step 5: Commit** `test(e2e): the tunnel guides run verbatim with curl, wget, Python, Go and git through plain and TLS tunnel listeners, against a fixture origin and resolver (tunnel spec §10, §14)`

---

### Task 7: The ACME row and the gateway row

**Files:**
- Modify: `test/e2e/matrix.yaml`, `test/e2e/instance_test.go` (start Pebble with `PEBBLE_VA_ALWAYS_VALID=1` on a published port, `pebble.tunnel.test:14000` in a second tunnel repo `acme`; a gateway instance from `init --formats tunnel` output with the placeholder host replaced)

- [ ] **Step 1: Write the rows**
  - `tunnel-acme` (`goacme/lego` pinned, `network: none` plus the tunnel listener reachable only through `--add-host`; the container has no route but the proxy): `acme.env`, then `lego --server https://pebble.tunnel.test:14000/dir --email a@example.test --domains app.example.test --http run` with Pebble's CA trusted through `LEGO_CA_CERTIFICATES`; asserts `Server responded with a certificate` (acceptance 6).
  - `tunnel-gateway` (`curlimages/curl`): against the gateway instance (no mirror repo): the `curl` snippet succeeds, and `GET /pypi/simple/` on that instance's main listener answers 404 (spec §13.1: a gateway serves no repo path).
- [ ] **Step 2:** Run the two rows; expected FAIL.
- [ ] **Step 3: Implement the Pebble start and the gateway instance in the harness.** If `network: none` cannot reach the host's proxy port on the CI runner, use an internal Docker network with no gateway and attach the e2e proxy port to it; the assertion that matters is that the client has no other route.
- [ ] **Step 4:** Run; expected PASS.
- [ ] **Step 5: Commit** `test(e2e): an ACME client with no other route obtains a certificate through a tunnel repo, and a gateway instance printed by init serves tunnels and nothing else (tunnel spec §13.1, §14 criterion 6)`

---

### Task 8: Benchmark row, README limits, CHANGELOG

**Files:**
- Create: `test/bench/loadgen/tunnel_profile.go`, `tunnel_install.go` (the loadgen shape of the other formats)
- Modify: `Makefile` (`SCENARIO=tunnel`), `bench/results/README.md`, `README.md` (limits: spec §12's five bullets, one line each), `CHANGELOG.md`

- [ ] **Step 1:** Write `TestTunnelProfile` (loadgen unit test): the scenario opens 1 and 1,000 concurrent tunnels to a local echo origin and reports throughput (MB/s) and added connect latency (p50, p99) against a direct connection.
- [ ] **Step 2:** Run it; expected FAIL.
- [ ] **Step 3:** Implement; `make bench SCENARIO=tunnel` runs it locally; record one local result file under `bench/results/` with the `<version>-<date>-tunnel.md` name.
- [ ] **Step 4:** Run `make vet && make test`; expected PASS. `README.md` limits checked by `cmd/kissmirror/readme_test.go` if it asserts sections (update the test if so).
- [ ] **Step 5: Commit** `docs: the README states what a tunnel repo does not protect against, and the bench measures what a tunnel adds to a direct connection (tunnel spec §12, §14)`; CHANGELOG line under `## [Unreleased]`: `- kissmirror tunnel ls and tunnel check, tunnel figures on the dashboard, guides for curl, wget, Python, Go, git and ACME clients, and init --formats tunnel for a gateway instance.`

---

## Rulings this plan makes within the spec

- **W1. The Python row uses `pip._vendor.requests`** (Task 6): the same library and the same environment handling as `requests`, without vendoring wheels into the repository.
- **W2. The git row uses git's dumb HTTP protocol** against static files: what is under test is the proxy path, not git's server side.
- **W3. Pebble validates nothing** (`PEBBLE_VA_ALWAYS_VALID=1`): the row proves the client's calls to the directory go through the tunnel; validation goes the other way (spec §10's ACME guide says so).
- **W4. The e2e instance resolves tunnel hosts through `tunnel.resolver`** (spec ruling 12) pointed at a fixture responder, and its tunnel repo sets `allow_private`, because the fixture origin's address is private; `loopback.tunnel.test` keeps the address rules under test.

## Spec coverage

§9.4 → Tasks 1–3. §10 → Tasks 5–7. §12 → Task 5 (pitfalls), Task 8 (README). §13.1 → Task 4 (init), Task 7 (gateway row). §14 acceptance 6 → Task 7; matrix and bench → Tasks 6–8. §15 `admin`, `adminui`, `dashboard`, `guides`, `mcp` → Tasks 1, 2, 4, 5.
