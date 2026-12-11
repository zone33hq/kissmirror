# KissMirror: users, service accounts, tokens, audit log and a read-only MCP

Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§4.5 the commit protocol, §11 the listeners, admin API, dashboard, logs and guides, §13 the client matrix), the step-2 spec `2026-09-24-kissmirror-oci-design.md` (§4 the `/v2/` routing, §4.4 the repo listeners), the step-3 spec `2026-09-25-kissmirror-admin-ui-design.md` (§6 sign-in, sessions, CSRF, the `Authenticator` seam), the defaults spec `2026-09-25-kissmirror-defaults-first-run-design.md` (repos listed in `repos:`), and the HA design (§7, PostgreSQL later; multi-node operation is a design in progress, not yet published).

---

## 1. Goal

KissMirror knows who is asking. People sign in to the admin UI with their own account; CI jobs and agents use tokens of service accounts; every repo is readable, writable or deletable by the groups an administrator chose; every change, sign-in and refusal is written to a tamper-evident audit log that the UI, the CLI, the log stream and an MCP endpoint can read. An install that is upgraded changes nothing for its clients until an administrator closes the anonymous group.

This step comes before hosted repositories so that push, retention and immutable tags (the next steps) are built on identities and an audit log that already exist and are already tested.

## 2. Principles

- **Identities are data, not configuration.** Users, service accounts, groups and tokens are created and changed at runtime, from the admin UI or the CLI, and stored in the data directory. The YAML file keeps repos, upstreams, rules and the `auth:` settings of §10. This is the one deliberate exception to "configuration as code" (§14).
- **One store, one interface.** Every read and write of an identity goes through `AuthStore`. This step ships a file implementation; the HA step adds PostgreSQL behind the same interface. Records have stable ids and timestamps so that `auth export | import` moves them losslessly.
- **One decision point.** Every permission check and every identity change goes through one `authz` service. The UI, the CLI, the repo handlers and MCP all call it; none has rules of its own.
- **Nothing breaks on upgrade.** The built-in `anonymous` group starts with read on every repo that exists, so clients without credentials keep working. Closing it is an administrator's decision.
- **The hot path stays hot.** A token check is one sha256 and one map lookup; no key derivation, no disk I/O per request.
- **Credentials never travel on.** A client's credentials are never forwarded to an upstream.
- **Fail closed where it matters.** An identity change, a purge or a sign-in that cannot be audited is refused. An unreadable identity record stops the start.

## 3. Scope

In: users with passwords, service accounts, groups with per-repo grants, the built-in `root` and `anonymous`, tokens (create, list, revoke, expiry, read-only cap, last use), authentication on every repo endpoint of every format and on the instance endpoints, the admin UI pages and CLI commands to manage all of it, the audit log (file, log stream, UI, CLI, hash chain, verification), a read-only MCP endpoint, guides with a token, client-matrix rows against closed repos, `auth export` and `import`.

Out: LDAP and OIDC sign-in (the `Authenticator` seam of step 3 stays the place for them), CI OIDC job tokens (GitLab, GitHub), grants per image or package name, MCP tools that change anything, hosted repositories and push, token sharing across nodes, an OAuth authorization server for MCP.

## 4. Identities

### 4.1 Kinds

| Kind | Signs in to the UI | Has tokens | Managed by |
|---|---|---|---|
| **user** | yes, with a password | yes, their own | admins (create, disable, reset, groups); the user (password, own tokens) |
| **service account** | never | yes | admins |
| **`root`** (built-in) | yes, with `admin_ui.password_file` | never | the configuration file |
| **`anonymous`** (built-in group, not an account) | — | — | admins (its grants) |

- **Names** of users and service accounts share one namespace, so that an `actor` in a log is never ambiguous: `[a-z0-9][a-z0-9._-]{0,62}`. `root`, `anonymous`, `system` and names beginning with `_` are reserved. A name never changes; renaming is delete and create.
- **Users** have a password, `must_change` (true after creation or reset by an admin: the next sign-in leads to the password page and nothing else), `disabled`, groups. Passwords are 12 (`auth.password_min_length`) to 256 characters, stored as PBKDF2-HMAC-SHA256 with a 16-byte random salt and 600,000 iterations (`crypto/pbkdf2` of the standard library: no new dependency, and an approved function for FIPS 140-3 builds).
- **Service accounts** have a description, an optional owning user (informational, shown in lists), `disabled`, groups.
- **`root`** has every right on everything. It exists only while `admin_ui.password_file` (or `password_env`) is set. It is the bootstrap account and the recovery path; every action it takes is audited as `root`. The guides say: create named admin users, then keep the password file in a vault.
- **Disabling** a user or service account makes its tokens fail at once and ends the user's sessions. **Deleting** one revokes its tokens (each revocation audited) and removes it from its groups.

### 4.2 Groups and grants

A group has a name (same grammar), a description, members (users and service accounts), an `admin` flag, and grants: a map from a repo name, or `*`, to one level.

- **Levels**: `read` < `write` < `delete`; each includes the ones below.
- **Rights of a principal** are the union of its groups' grants: for a repo, the highest level granted by any group, through the repo's own name or `*`. `admin` is true if any group has the flag. A read-only token caps the result at `read` and removes `admin`.
- **What the levels mean in this step**:

| Action | Level needed |
|---|---|
| GET/HEAD of any repo content (every format), `ls`, `search`, object details | `read` on the repo |
| `invalidate` | `write` on the repo |
| `purge` | `delete` on the repo |
| cleanup run, index rebuild and verify, users, service accounts, groups, other principals' tokens, the audit log, the Access page, the effective configuration page | `admin` |

  `write` becomes push in the hosted step; it is checked from this step on so that the level exists and is tested.
- **Dormant grants**: a grant on a repo that is not in the configuration is kept, shown as "unknown repo", and grants nothing. It is never an error, so that removing a repo from the YAML and adding it back keeps its grants.
- **Built-in groups**, created at the first start and never deletable:
  - `anonymous`: the rights of a request without credentials. Created with `*: read`. It can hold only `read` grants, never `admin`, and has no members. **Its `*` never matches a hosted repo** (a rule written now for the hosted step): a hosted repo is readable anonymously only if named in the group's grants.
  - `admins`: `admin` flag and `*: delete`, no members at creation. Its members can be changed; the group itself cannot be deleted.
- **Guards**: an admin cannot disable, delete or remove the admin right from themself; the last enabled user with `admin` cannot lose it (root does not count, so that there is always a named admin once one exists).

### 4.3 Tokens

- **Format**: `km_<owner>_<secret>`, where `<secret>` is 32 random bytes in base64url without padding (43 characters). The prefix lets secret scanners (GitHub, GitLab, trufflehog) recognise a leaked KissMirror token and its owner; the guides give the pattern `km_[a-z0-9._-]{1,63}_[A-Za-z0-9_-]{43}`.
- **Record**: public id (the first 12 hex digits of the token's sha256; public, derivable from a leaked token, so that an audit line can name a token nobody knows), full sha256, owner, name (free text, "gitlab runners"), `read_only`, `created_at`, `created_by`, `expires_at`, `last_used_at`, `last_used_ip`, `revoked_at`, `revoked_by`. The secret is shown once, at creation, and never stored.
- **Expiry is mandatory**: default `auth.token_default_days` (90), at most `auth.token_max_days` (365). An expired token fails as a revoked one. Seven days before expiry the dashboard raises one event per token, and `/_status` lists the tokens expiring within 14 days (ids, owners, dates) for monitoring.
- **Who manages which**: every user creates, lists and revokes their own tokens; admins create, list and revoke any token, service accounts' included. A token never signs in to the UI.
- **Last use** is updated in memory on each accepted request and written to the record at most once per minute per token, and at shutdown.

## 5. Store

### 5.1 Files

```
<data>/auth/
├── users/<name>.json
├── service-accounts/<name>.json
├── groups/<name>.json
└── tokens/<id>.json
```

Each record is one JSON document with `id`, `kind`, `created_at`, `updated_at` and its fields. Every write uses the step-1 commit protocol: a temporary file in the same directory, `fsync`, rename, `fsync` of the directory. The files are mode 0600, the directories 0700.

### 5.2 In memory

At start the whole tree is read into an immutable snapshot (maps by name, by token sha256, and the resolved rights per principal). A write takes one mutex, writes the file, builds a new snapshot and swaps it atomically; readers never lock. The snapshot is small (hundreds of records) and rebuilt in microseconds. On one node a revocation is effective on the next request.

A record that cannot be read or parsed stops the start with the file's path: identities are not a cache, and starting without one could silently open or close access. `kissmirror auth check` reports every such file without starting.

### 5.3 The interface

```go
type AuthStore interface {
    Snapshot() *auth.Snapshot                       // lock-free, current
    Apply(ctx context.Context, ch auth.Change) error // one validated change, durable on return
    TouchTokens(ctx context.Context, uses []auth.TokenUse) error
    Export(ctx context.Context, w io.Writer) error
    Import(ctx context.Context, r io.Reader) error   // empty store only
}
```

The file store is the only implementation in this step. The PostgreSQL implementation of the HA step keeps the snapshot and adds a change feed; the 10-second bound on how long a revocation takes to reach another node is decided there, not here.

### 5.4 Export, import, backups

`kissmirror auth export` writes one JSON document (format version, every record, password hashes and token hashes included, never a secret). `import` refuses a non-empty store, validates everything before writing anything, and is audited. `<data>/auth/` and `<data>/audit/` are the first parts of the data directory that are not a disposable cache: the operations guide says to back them up, and `index verify` reports their presence and record counts.

### 5.5 The data directory marker

The marker goes from `{"format": 2}` to `{"format": 3}`, upgraded at open as step 2 did. An older binary refuses a directory that has identities instead of serving it with no authentication at all. A rollback needs the marker put back by hand, and the operator then knowingly runs without authentication.

## 6. Authenticating requests

### 6.1 Credentials

Every repo endpoint of every format, and `/_status`, `/_metrics` and `/_mcp`, accept:

- `Authorization: Basic base64(<anything>:<token>)`: the username is ignored (the guides write `token`); this is what pip, uv, poetry, `docker login`, podman, BuildKit, kaniko, apt's `auth.conf.d`, Maven and curl send.
- `Authorization: Bearer <token>`: npm's `_authToken`, MCP, curl.

A user's password is never accepted there, only on the UI's sign-in form. A header that is present but malformed, or a Basic password that does not have the token format, is an invalid credential (401), not an anonymous request.

### 6.2 Decision

| Situation | Answer |
|---|---|
| no credentials, `anonymous` has the level | served |
| no credentials, `anonymous` lacks it | 401, `WWW-Authenticate: Basic realm="KissMirror"`; under `/v2/` the OCI error body `UNAUTHORIZED` |
| unknown, expired or revoked token, or disabled owner | 401 as above; audited `auth.failed` (§8.3) |
| valid token without the level | 403, body naming the repo and the level needed (`DENIED` under `/v2/`); audited `auth.refused` |

Failed credentials count toward the admin UI's per-address rate limiter (step 3 §6): after five failures in ten minutes from one address, further requests from it wait ten seconds before they are answered. A valid token is never slowed.

### 6.3 The `/v2/` probe

`GET /v2/` answers 200 when a valid token is sent, 401 when an invalid one is sent, and, with no credentials, 200 if `anonymous` can read at least one OCI repo served on that listener, else 401 with the challenge. So `docker login` against a closed instance really checks the token. How each client (dockerd, containerd, podman, BuildKit, kaniko) behaves with an open probe and a closed repo is what the client matrix establishes (§12); the guides follow what it finds.

### 6.4 Upstream isolation

The format handlers' outgoing requests never carry the client's `Authorization` header: fills, revalidations and pass-through build their headers from the upstream's own `auth`. An engine test per format sends a client token and asserts that no upstream request contains it or any header derived from it.

### 6.5 Instance endpoints

| Endpoint | Rule |
|---|---|
| `/_health` | public, as today |
| `/` (dashboard) | anonymous or signed-in: shows only the repos the caller can read; with none readable, the sign-in page |
| `/_status` | token or anonymous; only readable repos; instance-wide figures need `read` on at least one repo |
| `/_metrics` | open when `anonymous` has `*: read`; otherwise a token whose owner has `admin` or `*: read` (Prometheus `authorization.credentials_file`) |
| `/_admin/` | sessions, §7 |
| `/_mcp` | a token, always, §9 |

### 6.6 The admin socket

The admin API on `admin_listen` (loopback) keeps its step-1 rule, "loopback is the credential", and acts as `root`, audited with `via: cli`. The new CLI commands of §7.3 go through it.

### 6.7 Logs and metrics

Every request log line gains `actor` (a name, `anonymous` or `root`) and `token` (the public id, when one was used). New metrics: `kissmirror_auth_requests_total{result}` (`anonymous`, `token`, `invalid`, `refused`), `kissmirror_tokens{state}` (`active`, `expiring`, `expired`, `revoked`), `kissmirror_audit_records_total`, `kissmirror_audit_write_errors_total`.

## 7. Admin UI and CLI

### 7.1 Sign-in and sessions

The sign-in form gains a username field (pre-filled with `root` while no user exists). `root` signs in with the password file, users with their password; both through the `Authenticator` seam of step 3, whose principal is now a name, a kind and the rights snapshot. The rate limit, cookies, CSRF and the plain-HTTP warning of step 3 apply unchanged. Disabling a user or changing their password ends their other sessions. A session's rights are re-read from the current snapshot on every request, so a revoked right takes effect on the next click.

### 7.2 Pages

Every page checks the right it needs; a page the principal cannot use is not linked.

| Page | Right | Contents |
|---|---|---|
| My account | any signed-in user | change password; own tokens (create with name, read-only and expiry; revoke); own groups and effective rights |
| Users | admin | list; create with a one-time password (`must_change`); disable, enable; reset password; groups; delete |
| Service accounts | admin | list; create; description, owner, groups; tokens (create, revoke); disable; delete |
| Groups | admin | list; create; grants as a table of repos (configured ones and `*`, plus dormant ones flagged) against levels; admin flag; members; `anonymous` editable within its limits |
| Tokens | admin | every token: owner, name, scope, created, expires, last used (time, address), state; filters: expired, unused for 30 days, expiring within 14 days; revoke |
| Access | admin | a user, service account or token id → its effective rights per repo and, for each, the group that grants it |
| Audit | admin | §8.5 |

**Token creation** shows the secret once, with copy buttons and the client snippets of the guides (§11) rendered with this instance's URL and the secret itself, for the repos the owner can read. Leaving the page loses the secret; the page says so.

### 7.3 CLI

```
kissmirror user   list | create <name> | disable <name> | enable <name> | passwd <name> | delete <name> | groups <name> <group>...
kissmirror sa     list | create <name> [--description …] [--owner <user>] | disable | enable | delete | groups
kissmirror group  list | create <name> | grant <group> <repo|*> <read|write|delete> | revoke <group> <repo|*> | admin <group> on|off | delete <name>
kissmirror token  list [--owner …] | create <owner> [--name …] [--read-only] [--expires 90d] | revoke <id>
kissmirror access <user|sa|token-id>
kissmirror audit  [--actor …] [--action …] [--result …] [--since …] [--until …] | verify
kissmirror auth   export | import <file> | check
```

`user create` and `passwd` read the password from the terminal, or from standard input with `--password-stdin`, never from an argument. `token create` prints the secret alone on standard output, so that a script can capture it.

## 8. Audit log

### 8.1 Records

One JSON object per line:

```json
{"ts":"2026-09-25T14:03:11.412Z","seq":18231,"actor":"alice","actor_kind":"user",
 "via":"ui","ip":"10.1.0.7","action":"token.create","target":"sa:ci-build/token:3f9a0c21b7e4",
 "result":"ok","detail":{"read_only":false,"expires":"2026-12-24"},"prev":"9f2c…"}
```

- `seq` increases by one per record for the life of the data directory; at start it continues from the last record on disk.
- `actor_kind`: `user`, `service_account`, `root`, `anonymous`, `system`.
- `via`: `ui`, `cli`, `api` (a repo or instance request), `mcp`, `system` (expiry, cleanup, start).
- `result`: `ok`, `refused` (a right was missing), `failed` (bad credentials, validation).
- `detail` never holds a password, a password hash, a token secret or a token hash.
- `prev`: the sha256 (hex) of the previous line's bytes, the first record's being the sha256 of the empty string.

### 8.2 Actions

| Area | Actions |
|---|---|
| sessions | `login` (ok or failed, with the name tried), `logout`, `password.change`, `password.reset` |
| identities | `user.create`, `.disable`, `.enable`, `.delete`, `.groups`; `sa.*` likewise; `group.create`, `.grant`, `.revoke`, `.admin`, `.members`, `.delete`; `token.create`, `.revoke`, `.expire` |
| credentials on requests | `auth.failed`, `auth.refused` (aggregated, §8.3) |
| repo content | `purge`, `invalidate`, `cleanup.run`, `index.rebuild` |
| instance | `serve.start` (version, configuration hash), `config.changed` (at start, when the configuration hash differs from the last `serve.start`), `auth.import`, `audit.prune` |

Successful reads are not audited: the request log carries them with `actor`. Reading the audit log is request-logged, not audited.

### 8.3 Aggregation of failures

`auth.failed` and `auth.refused` are grouped per (address, token id or none, repo, result) per minute: the first occurrence is written at once, later ones in that minute are counted and written as one record with `count` when the minute ends. A misconfigured CI job produces one line a minute, not ten thousand.

### 8.4 Storage and failure

Records go to `<data>/audit/YYYY-MM-DD.jsonl` (UTC day), appended by one goroutine and flushed with `fsync` after each record or batch of records, and to the log stream (`msg: "audit"`, same fields) for the SIEM. Files older than `auth.audit_keep_days` (400) are deleted by the nightly workers, which audit the deletion (`audit.prune`, with the file names and the last `seq` and hash of each; the chain then starts from that recorded hash).

**Fail closed**: an identity change, a purge, an invalidate, a cleanup run or a sign-in whose audit record cannot be written is refused with 503 and an event. An aggregated `auth.failed` or `auth.refused` record that cannot be written is dropped and counted in `kissmirror_audit_write_errors_total`, so that a full disk does not also stop reads.

### 8.5 Reading and verifying

The UI's Audit page, `kissmirror audit` and the MCP `audit` tool read the same files through one reader: filters by actor, action, result, time range; newest first; pages of 100; the UI can download a day's file. `kissmirror audit verify [--since …]` recomputes the chain and reports the first line whose `prev` or `seq` does not follow, with its file and line number. The chain does not stop someone with root on the host from rewriting every file; it makes a silent edit or deletion detectable, above all against the copy the SIEM holds.

## 9. MCP (read-only)

### 9.1 Endpoint

`/_mcp` on the main listener, Streamable HTTP, stateless (one JSON-RPC exchange per HTTP request, no server-side session), implemented with the official Go SDK `github.com/modelcontextprotocol/go-sdk`, the step's one new direct dependency. Repo listeners answer 404, as for `/_admin/`. Tools only: no resources, no prompts.

A token is always required (`Authorization: Bearer`); there is no anonymous MCP and no OAuth authorization server. A missing or invalid token gets 401 with `WWW-Authenticate: Bearer realm="KissMirror"`. The guides give the client line:

```
claude mcp add --transport http kissmirror https://mirror.corp/_mcp \
  --header "Authorization: Bearer km_agent-ops_…"
```

### 9.2 Tools

`tools/list` returns only the tools the caller's rights allow.

| Tool | Answer | Right |
|---|---|---|
| `status` | version, uptime, disk, store totals, dedup, each upstream's state, breaker, last error, pull budget | `read` on at least one repo; only readable repos appear |
| `events` | the recent event ring, optional `since` | same |
| `repos` | per repo: format, figures (hits, misses, bytes, hit ratio), idle, platforms | `read`, per repo |
| `search` | cached objects by repo and name or glob; at most 200 per answer, with a `cursor` | `read` on the repo |
| `object` | one object's record: key, kind, size, hash, upstream, fetched and checked times, hits | `read` on the repo |
| `guide` | the client snippets for a repo and an environment, rendered for this instance, with a `<TOKEN>` placeholder | `read` on the repo |
| `access` | a principal's effective rights and where each comes from | `admin` |
| `audit` | audit records with the filters of §8.5, at most 100 per answer, with a `cursor` | `admin` |

No tool changes anything. Tools that would (`invalidate`, `purge` with a dry run by default, `cleanup_run`) are a later addition, behind the levels of §4.2 and audited with `via: mcp`. Tools that create or change identities or credentials are never offered over MCP: an agent must not be able to give itself rights or mint a credential.

### 9.3 Rules

- Each tool calls the same functions as the admin API and the UI, through `authz`.
- Answers are bounded (items and bytes, 256 KiB) and structured: names that come from upstreams (packages, images, tags) are JSON fields, never interpolated into prose, which limits what a hostile package name can inject into an agent's context.
- Every MCP request is request-logged with `actor` and the tool name.
- The recommended set-up, in the guide: a service account `agent-ops` in a group with `*: read`.

## 10. Configuration

```yaml
auth:
  token_default_days: 90      # 1 to token_max_days
  token_max_days: 365         # 1 to 3650
  password_min_length: 12     # 8 to 256
  audit_keep_days: 400        # 1 to 36500
admin_ui:
  password_file: /etc/kissmirror/admin-password   # the root account; unset: no root
  session_hours: 12
```

Values outside their ranges fail the start. There is no switch to turn authentication off: an open instance is one whose `anonymous` group reads everything, which is the state after an upgrade.

`admin_ui` without a password file and with no user yet: the UI answers its sign-in page, which says to create a user with `kissmirror user create` on the host. Step 3's rule "no password, no UI" becomes "no root and no user, no sign-in".

## 11. Guides

Every guide gains a "with a token" variant beside the anonymous one, rendered with a `<TOKEN>` placeholder (the token creation page renders them with the secret):

| Client | Snippet |
|---|---|
| pip | `index-url = https://token:<TOKEN>@host/pypi/simple/` in `pip.conf`, or `.netrc` |
| uv | `UV_INDEX_<NAME>_USERNAME=token`, `UV_INDEX_<NAME>_PASSWORD=<TOKEN>` |
| poetry | `poetry config http-basic.<source> token <TOKEN>` |
| npm, pnpm, yarn, bun | `//host/npm/:_authToken=<TOKEN>` and the equivalents (once Plan G lands) |
| docker, podman | `docker login host -u token --password-stdin` |
| BuildKit, buildx | the Docker config the builder reads |
| kaniko | `/kaniko/.docker/config.json` |
| containerd | the CRI registry `auth` section; `ctr --user token:<TOKEN>` |
| apt | `/etc/apt/auth.conf.d/kissmirror.conf` (once Plan H lands) |
| curl, wget | `-u token:<TOKEN>`, `--header "Authorization: Bearer <TOKEN>"` |
| Dockerfile | BuildKit secrets (`--mount=type=secret`), never `ARG` for a token |
| Prometheus | `authorization: { credentials_file: … }` |
| MCP | §9.1 |

The guides also give the token pattern for secret scanners and say that CI should use service-account tokens, one per pipeline or runner group, never a person's.

## 12. Testing and acceptance

### 12.1 Tests

- **Unit**: rights evaluation (union, levels, `*`, dormant grants, read-only cap, `anonymous` limits and its `*` excluding hosted repos, disabled owner, expired and revoked tokens, the admin guards); password hashing and constant-time comparison; the file store (every change kind, a crash between temporary file and rename, a restart, an unreadable record stopping the start, export and import round trip, import refused on a non-empty store); token format and parsing; last-use batching; the audit writer (sequence across restart, day rotation, chain, pruning with the recorded hash, fail-closed refusal, aggregation per minute); `audit verify` finding a changed, a deleted and a reordered line.
- **Fuzz**: `Authorization` parsing (Basic, Bearer, malformed, oversized), token parsing, grant names.
- **Engine**: for every format, a client token never reaches an upstream, in fills, revalidations and pass-through; 401 and 403 bodies per format (the OCI error bodies under `/v2/`).
- **Admin UI**: the step-3 page tests extended to every page of §7.2, rights per page, CSRF on every new form, `must_change`, sessions ended by disable and by password change.
- **MCP**: an end-to-end test with the SDK's client: 401 without a token, `tools/list` filtered by rights, every tool's answer bounded and restricted to readable repos, `audit` and `access` refused without `admin`.
- **Client matrix**: every existing row runs a second time against a closed repo with its "with a token" guide; one row per format with a revoked token asserts a clear failure. The `/v2/` probe behaviour of §6.3 is established per OCI client here.
- **Benchmark**: the step-1 cache-hit run with a Bearer token on every request.
- **Manual**: `claude mcp add` against the demo stack, recorded in the plan's execution notes.

### 12.2 Acceptance criteria

1. After upgrading an existing install, every client works with no change; `anonymous` has `*: read`; the data directory marker is 3.
2. With `anonymous` closed, a request without a token gets 401, and every client row succeeds with a service-account token using the guides as published.
3. A token revoked in the UI fails on its next request.
4. A read-only token of an admin cannot purge; a user's password never works on a repo endpoint; a disabled user's sessions and tokens stop at once.
5. Every identity change, sign-in, refusal and purge appears on the Audit page, in `kissmirror audit`, on the log stream and through MCP `audit`; `kissmirror audit verify` passes, and fails naming the line after one line of a file is edited.
6. An agent with an `agent-ops` token answers "why is the npm repo slow?" from `status`, `events` and `repos`, and sees no repo its groups cannot read.
7. `auth export` into an empty data directory's `auth import` gives identical rights for every principal.
8. The cache-hit benchmark with a token on every request stays within 5 % of the anonymous figure.
9. No client credential appears in any upstream request, in any log line or in any audit record.

## 13. Internal components

| Package | Job | Depends on |
|---|---|---|
| `auth` | records, names, tokens (format, hashing), passwords, the snapshot and rights evaluation, the `AuthStore` interface, the file store, export and import | `store` (commit helpers) |
| `authz` | the one decision point: checks and identity changes, each change audited | `auth`, `audit` |
| `audit` | the writer (sequence, chain, rotation, pruning, aggregation, fail-closed), the reader with filters, `verify` | `metrics` |
| `server` | credential extraction, the decision of §6.2, `actor` in the request context and the request log, stripping `Authorization` before any format sees the request | `authz` |
| `format/*` | unchanged except the 401/403 bodies under `/v2/` | — |
| `adminui` | the username field, principals in sessions, the pages of §7.2 | `authz`, `audit` |
| `dashboard` | readable repos only | `authz` |
| `mcp` | the endpoint and the tools of §9.2 | `authz`, `admin`, `guides`, `audit` |
| `guides` | the token variants and the `<TOKEN>` placeholder | — |
| `cmd/kissmirror` | the commands of §7.3 | the admin API |

## 14. Departures from earlier documents

| Earlier | Now | Why |
|---|---|---|
| Step 1 §2 and the defaults spec: configuration as code; "the UI never edits config" | identities are runtime data managed from the UI and the CLI; everything else stays in the YAML | identities change daily and belong to people, not to a reviewed file; the store maps directly to PostgreSQL tables for the HA step |
| Step 1 §16: no reader authentication, anonymous read by decision | every endpoint authenticates; anonymous read is the `anonymous` group's grants, open after an upgrade | compliance installs, and the hosted step that follows |
| Step 1: the data directory is a disposable cache plus a disposable index | `auth/` and `audit/` must be backed up | identities and the audit trail cannot be refetched |
| Step 3 §6: one password, no users | `root` plus users with their own passwords, through the same `Authenticator` seam | the seam was left for this |
| HA design §7.1 and step 1 §14 item 11: hosted repositories arrive with PostgreSQL | identities (and next, hosted repos) live on the single node's filesystem first; PostgreSQL comes with multi-node | decision of 2026-09-25: filesystem, then S3, then HA as a minimal validation architecture |
| Step-1 spec §4.1 marker `{"format": 2}` | `{"format": 3}` | an older binary must not serve a directory with identities unauthenticated |

## 15. Assumptions

- A few hundred identities and a few thousand tokens per instance; the snapshot is rebuilt whole on every change.
- Clients that authenticate send credentials the way their guides say; a client that sends credentials only after a challenge gets one (§6.2, §6.3).
- The official MCP Go SDK supports stateless Streamable HTTP and header-based bearer authentication on the server side; the plan pins the version it is verified with.
- Operators who close `anonymous` put TLS on the listener or behind a trusted proxy; the step-3 warning about plain HTTP now covers tokens too, and its text says so.

---

## 16. Amendments after the drafting and the review (2026-09-26)

The code of Plan K was drafted, reviewed with a live probe and fixed before the plan was assembled; where it departs from the sections above, the code is right and the section is amended here.

- §4.1, §4.2: **membership is stored on the principal** (a user's or service account's `groups`); a group record has no member list, and "members" is computed. Records carry no `id` or `kind` field: the name (a token's public id) is the id and the directory is the kind; `Group.Builtin` is derived from the name.
- §4.2: **a credential never lowers access**: every principal's rights include the `anonymous` group's grants; a disabled or unknown principal has none.
- §4.2: **root has every right even without a password file**: the admin socket acts as root (§6.6), so the first user can be created with `kissmirror user create` on a fresh install; the password file only enables root's sign-in to the UI.
- §4.2 guards: evaluated on a preview of the change; the last enabled user with `admin` cannot lose it **except through root**, which is the recovery path and may disable, delete or demote a compromised sole admin.
- §4.2: a principal authenticated **by a token cannot change identities or tokens** (not even its own); reads (Access, token lists) stay open to an admin, non-read-only token. A user who must change their password can do nothing but change it: no token creation or revocation, no identity change.
- §4.3: token ids collide → regenerated once; `Token.ExpiryAudited` is stored so that `token.expire` is written once across restarts; the `unused` filter is a live token not used, or never used and created, 30 days ago. `tokens_expiring` in `/_status`, and the token-expiry events on the dashboard, `/_admin/events` and MCP `events`, are shown to administrators only.
- §5.2: symlinks or non-regular entries in `auth/` stop the start like an unreadable record; an existing `auth/` directory with a looser mode is tightened to 0700.
- §6.1: an `Authorization` header that is present but empty, or sent more than once, is an invalid credential (401).
- §6.2: an anonymous request without the level gets 401 and is not audited; a token without the level gets 403 and `auth.refused`. Failed credentials are audited only when the limiter admits them; an unknown or malformed token is aggregated per (address, reason, repo) without its id (the first id seen is in the detail); the aggregation table is bounded (10,000 keys; overflow counted in one record per minute). A request refused by the limiter is answered 429 with `Retry-After: 10`, is not audited, and is counted under a new `result` label value `limited` of `kissmirror_auth_requests_total` (§6.7). The admin UI's sign-in and the tokens share one limiter.
- §6.3 **the `/v2/` probe keeps its rule**, now with the client matrix's evidence: with no credentials it answers 200 when `anonymous` can read at least one OCI repo on that listener. The alternative (200 only when `anonymous` reads every OCI repo of the listener) was tested and refused: dockerd and podman then fail to pull an open repo without a login (dockerd: `no basic auth credentials`; podman answers the challenge with an empty Basic credential). With the kept rule, dockerd and podman cannot pull a closed repo that shares a listener with an open one, even after `docker login`; containerd, BuildKit and kaniko can. The guides say so and give the remedy: a closed repo on its own `listen` port, or every OCI repo of a listener closed to `anonymous`. No rule serves dockerd on a mixed listener.
- §6.4: `Cookie` and `Proxy-Authorization` are stripped with `Authorization` before a format sees a repo request.
- §6.5: `/_guides/` follows the viewer's rights like `/`: the index lists only readable repos; a closed repo's guide answers 401/403; `/_guides/tokens` stays public. A signed-in user who can read no repo sees the page shell with "you can read no repository", not a refusal. The viewer of `/`, `/_status` and `/_guides/` is the UI session's principal, else the request's caller, else anonymous.
- §6.6: **`admin_listen` must be a loopback address**; any other value fails configuration validation (`config check` too) and stops the start (the listener acts as root over users and tokens). Anyone on the host who can reach it is root over identities; the operations notes say so.
- §6.7: a reader without `*: read` searching the store scans at most ten times its page, and never more than 10,000 rows; the answer says `truncated` when the scan stopped first.
- §6.7: the request line of an admin UI request names the session's principal.
- OCI spec §6.1 "Linking": a blob held through another repo is linked to this repo only after **this repo's upstream confirms the digest** with a HEAD; bytes stay stored once, references are never shared across repos without the upstream's answer, so a reader of one repo cannot fetch another repo's layers by digest. The cost: a repo whose registry is down cannot serve a blob held only through another repo (502), where it used to be linked.
- §7.1: the admin UI exists whenever authentication exists, not only with a password file; with neither root nor any user, the sign-in page has no form and prints the CLI lines that create the first administrator.
- §7.2: deleting a user, a service account or a group asks for confirmation; revoking a token does not. The grants form applies one grant or revocation per changed row, each audited. Success notices are chosen from a fixed list by a code in the URL. There are no copy buttons (the UI runs no script): the secret is in a block selected by one click.
- §7.3: passwords on a terminal are read twice with echo off; otherwise `--password-stdin` is required. `user passwd` is an administrator's reset and sets `must_change`. Confirmations go to standard error, data to standard output. `audit verify` and `auth check` work offline with `--data`.
- §8.2: new action `sa.update` (description and owner); deleting a principal writes one `*.delete` record whose detail lists the revoked tokens; purge, invalidate and cleanup write their `ok` record before running, since they cannot be undone, and a later failure gets a `failed` record; `index.rebuild` (offline) and the scheduled and low-disk cleanups (`via: system`, only when they deleted something) are audited after the work, best effort and not fail-closed: the cache is disposable, and a full disk is when the low-disk cleanup must run and the log cannot be written.
- §8.4 **access removal is never blocked by the audit log**: a change that only removes access (token revocation, disabling or deleting a user or service account, revoking a grant, removing the admin flag, removing memberships, deleting a group — rights are the union of groups, so a deletion only removes) stays applied when its record cannot be written; the full record is written to the log stream at error level, an event is raised, the write-error metric counts it, and the caller gets 503 saying the change is applied but not recorded. Changes that grant or create still roll back and fail with 503.
- §8.5: `audit verify` without `--since` requires the log's true start (the first record's `prev` is the hash of nothing, or an `audit.prune` record names it); a log whose beginning was cut fails. Truncation of the end is not detectable from the files alone: the SIEM copy catches it. The reader streams day files with a bounded line size.
- §9: `DisableLocalhostProtection` is set on the SDK handler: the endpoint takes only a bearer token, which a browser never sends by itself, and a loopback reverse proxy forwarding the public `Host` must work. The byte bound applies to the structured answer (the SDK also copies it into a text block); lists are cut at an item with `truncated` and a cursor, at least one item per answer; search and repos cursors are offsets, capped at 10,000 (`MaxOffset`; beyond it, or malformed, the answer is JSON-RPC invalid params); the audit cursor is the record's `seq`. An unreadable repo is answered exactly like a missing one.
- §10: `config.Auth` is named `AuthSettings` in code (`config.Auth` was already the upstream credential type).
- §11: snippet ids end in `.token` or name what they are (`docker.login`, `docker.login.port`, `podman.login`, `buildkit.login`, `kaniko.config`, `apt.auth`, `pip.netrc`); secrets appear only in commands a person runs and in files in the user's home; committed files (CI, Dockerfiles) use the CI's secret store or BuildKit secrets. pip's `index-url` is the one place a token is in a URL. The Tokens guide at `/_guides/tokens` holds the scanner pattern, the Prometheus and MCP client lines. Pitfalls proven by the matrix: dockerd's `registry-mirrors` never sends a login; a login over plain HTTP needs its host in `insecure-registries`, BuildKit's `docker login` goes through dockerd's configuration.
- §12: the client matrix runs every token snippet against a second, closed instance with the same configuration, one revoked row per format (serially, last), and asserts that no token secret reaches a fixture, a log or an audit file; the upgrade leg runs a real format-2 binary built from history (`test/oldbin`). The benchmark's token variant is `make bench TOKEN=1`; the load generator reads the token from `KISSMIRROR_TOKEN` only.

---

## 17. Amendments after the execution's reviews (2026-09-26)

Plan K was executed task by task with a review after each task and a whole-branch review at the end. Where those reviews changed the code, the code is right and the sections above are amended here; the plan was re-synchronised with the branch.

- §4.2, §5.2 **built-in groups at first open**: the two built-in groups are written one at a time, `anonymous` first, so that a start interrupted between them (a crash, a full disk) leaves `anonymous` in place and the next start recreates `admins` alone. A store that already holds any record (a user, a service account, a group or a token) is not fresh: a missing `anonymous` is recreated **with no grants**, never with `*: read`, and the start logs a warning and raises an administrators-only event saying every repo now needs a token. A missing `admins` is recreated as at the first start.
- §4.3: the public id is the first 12 hex digits of the sha256 of the **whole** token string (`km_<owner>_<secret>`), and the stored hash is that full sha256.
- §6.1, §6.2 **credentials that are not tokens**: while `anonymous` has the level a request needs, a credential that is not shaped like a KissMirror token (a Basic password that is not in `km_` form, a user's password, a Bearer value that is not in `km_` form) is served as anonymous: it is counted as `invalid` and named on the request line, but not audited and not counted by the limiter, so that clients configured for Nexus keep working after an upgrade. Where `anonymous` lacks the level, such a credential gets 401 as before, audited and limited; a token-shaped credential that fails is always 401, audited and limited; a malformed header is always 401; `/_mcp` always requires a token. On `/` and `/_status` a non-token credential is always treated as anonymous: on an instance where `anonymous` reads nothing, it gets the page's own refusal (401, or the sign-in page) without an audit record or a limiter count — no password is checked there, so only the audit line is missing (a known limit, left for a later step).
- §6.5: `/_guides/` answers a valid and an invalid token differently without counting or auditing the check; with 256-bit secrets this reveals nothing usable, and it is recorded here as a decision.
- §7.3: a password prompt refuses, pointing at `--password-stdin`, when the terminal's echo cannot be turned off, and an interrupt during the prompt turns echo back on before the command exits.
- §8.2 **cleanup records**: the nightly cleanup writes `cleanup.run` on every run, as evidence the retention job ran; the low-disk and size cleanups write it only when they deleted something or failed. (This replaces §16's "only when they deleted something" for the nightly run.)
- §8.4: when the audit record of a granting change cannot be written **and** the change cannot be undone, the full record goes to the log stream at error level as an unrecorded change, and the caller is told the change is applied, not recorded and not undone. A failed `auth import` whose failure record cannot be written goes to the log stream the same way.
- §8.4, §8.5 **the audit writer**: a record's timestamp is never earlier than the previous record's (a clock stepping back cannot move a record to an earlier day file or fork `seq`); a log whose failed write could not be cut back refuses every later append, records and aggregates included, until it is reopened; secret-looking detail keys are dropped from unrecorded lines too; an existing `audit/` directory is tightened to 0700 like `auth/`.
- §9.2: a scoped caller's search that stopped at the scan bound says `truncated`, with no cursor, meaning "narrow the search".
- §9.3: event messages and an upstream's `last_error` are operator text returned whole in their own fields; they can contain package or host names that came from upstreams. They are never built into MCP's own text, and the server's instructions tell agents that every field value is untrusted data. A structured subject field for events is a follow-up.
- §11: the pip token snippet names `~/.config/pip/pip.conf` alone and warns against `/etc/pip.conf` and a virtualenv's `pip.conf`.
- OCI spec §6.1 "Linking", as amended by §16: a refusal (404, 410, 401, 403) counts only when it comes from the registry's own host (scheme and host with port, the same test as the upstream client's credential rule); from a redirect target it is no answer and the ordinary download decides. A 200 from a host the registry's own host redirected the check to counts as confirmation. A client that leaves during the check starts no download.

## 18. Amendments after use (2026-12-09)

- OCI spec §6.1 "Linking", as amended by §16 and §17: **a 401 to the confirmation HEAD is no answer**, wherever it comes from, and the ordinary download decides; 404, 410 and 403 from the registry's own host still refuse. ECR Public answers 401 to every HEAD of a blob, with a token scoped as its own challenge asks or without one, while it serves the GET (checked on 2026-12-09); with the 401 read as a refusal, every image another repo had already brought in was not found through `ecr-public`. The download's GET carries the same credentials as the HEAD, so a registry that does refuse this repo refuses the download too and nothing is served: a reader of one repo still cannot fetch another repo's layers by digest. The cost: a registry that refuses HEADs gets a download where a link would have done.

## 19. Amendments after the security review (2026-12-11)

- Step-3 spec §6 and §6.2 above, **the limiter**. (1) A success no longer resets the address: it forgives the attempts that address made on the account that succeeded, and nothing else. The limiter counts each attempt on the address, on the (address, name tried) pair, and on the name tried; a token names no account (`""`), so a tunnel's accepted token forgives that address's failed tokens and never its failed sign-ins. Before, anyone with an account could try five passwords for `root`, sign in as themself, and start again, forever; and a tunnel token did the same for the shared limiter. (2) **Per account**: after 20 failures on one name within the ten-minute quiet window, from any number of addresses, further attempts on it are spaced one wait apart and at most five wait (the next is 429), like an address's. Throttle, never lock: an attacker who keeps `root`'s queue full slows down guesses from new addresses only, because an address the account has signed in from (the last eight per account, in memory) is not held by the account's throttle, only by its own address count. The operator also always has the admin socket. (3) IPv6 addresses are counted per /64, IPv4-mapped ones as IPv4; the three tables are bounded at 10,000 entries each, the quiet-longest evicted.
- Step-3 spec §6, **sessions**: one principal holds at most five sessions, its own oldest ending first, under the global cap of 100: an account holder signing in over and over no longer signs everyone else out.
- `root`'s password stays compared through a plain SHA-256, in memory: it is never stored, and the password itself is in `password_file`, so a slow hash would protect nothing; online guessing is the limiter's to slow.
- §8.5, **`audit verify` on an empty log fails** (exit 1, "the audit log holds no record at all") unless `--allow-empty`: a wiped log, or one whose files were all removed, read "ok: 0 records chained", which a check run from cron takes for good news. Every start of an instance with auth writes records, so an empty log is the exception. A `--since` window with no record, in a log that holds some, is a quiet instance: it passes, and says where the log ends (`ok: no record since …; the log ends at seq N`).
- §8.1, §8.4, **the chain at start**: a log whose files were all removed starts again at `seq` 1 and the hash of nothing, which the files alone cannot tell from a new instance. `serve` logs `audit log opened` with `seq` and `head` (the last record's `seq` and hash, 0 and the hash of nothing for an empty log) on the log stream, so that the SIEM sees the chain go back, or its head change between a stop and the next start.
