# KissMirror: built-in repos listed, not enabled by default; `init`, `presets` and a dashboard that stays readable

Date: 2026-09-25
Status: design approved in conversation on 2026-09-25; this document is the spec for the plan that follows.
Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (§5, the configuration, which this step changes; §8 amends it), the OCI spec `2026-09-24-kissmirror-oci-design.md` (§5.1, the seven registries), the npm spec `2026-09-25-kissmirror-npm-design.md` and the apt spec `2026-09-25-kissmirror-apt-design.md` (their built-in repos), the admin UI spec `2026-09-25-kissmirror-admin-ui-design.md` (the dashboard this step extends).
Origin: an end-user review of KissMirror by another session, 2026-09-25. Its points on users and tokens, the launch formats and hosted repos are out of scope here (§9).

---

## 1. Goal

Every built-in repo that ships enabled is an anonymous path from the mirror to an upstream. There are eight today (pypi and the seven registries); npm adds one and apt ten. Two problems follow:

- **An upgrade opens new paths on its own.** Step-1 §5.1 says `builtin_repos: false` prevents that, but the default is `true`, so every install that kept the default gains npmjs, then ten apt upstreams, by upgrading.
- **The dashboard fills with repos nobody uses.** Every enabled repo gets a full card.

After this step:

- **The user's `repos:` section is the list of repos that exist.** A built-in repo exists once its name is written there. An upgrade adds entries to the catalogue, never to an install.
- **No configuration file still gives a working demo:** `pypi` and `docker`.
- **`kissmirror presets`** lists what the binary ships, with the hosts to open in the firewall. **`kissmirror init`** writes a first file with every built-in repo on its own line, the chosen ones enabled.
- **The dashboard reads well with 3 repos or 25:** a summary table on top, idle repos folded, and the built-in repos not listed shown with the line to add.

The tested-defaults rule is unchanged: users never retype a URL the project tested. They name a repo; the binary supplies its definition.

## 2. Configuration

### 2.1 `repos:` lists what exists

```yaml
repos:
  pypi:                          # a built-in name, no value: the tested definition
  docker:
  npm:                           # a built-in name with fields: they override the definition
    upstreams:
      - preset: company-nexus-npm
      - preset: registry.npmjs.org
  internal-raw:                  # a new name: your own repo
    format: raw
    upstreams: [{ name: files, url: https://files.example/ }]
```

Rules:

- **A built-in name with no value** (`pypi:`, YAML null) takes the catalogue's definition. This is the existing rule "a null never overrides" (step-1 §5.2).
- **A built-in name with fields** is the catalogue's definition with those fields merged over it, key by key, lists replacing whole: the step-1 merge, applied per repo.
- **A new name is your own repo** and must state `format` and `upstreams`, as today. When it does not, and it is within edit distance 2 of a catalogue name, the error names that catalogue name: `repos.dokcer: a new repo needs format and upstreams; did you mean the built-in repo docker?`.
- **`enabled: false`** keeps its meaning: the repo is off, its settings stay in the file.
- **The user's `repos:` replaces the default map whole.** This is the one change to the merge rule: maps still merge key by key everywhere else. It is what lets a user drop the demo repos.
- **No file, or a file without `repos:`, gives the demo set**, `pypi` and `docker`, the `repos:` of the embedded defaults. `repos:` with every line commented out is null and, by the same null rule, also gives the demo set; `repos: {}` gives none. `init` never writes either.
- **Presets stay usable in any repo.** `preset: ghcr.io` in a repo of one's own works whatever is listed; the catalogue governs which built-in repos exist, not which upstreams can be named.

### 2.2 The embedded defaults

`defaults.yaml` moves the built-in repo definitions to a new top-level key, `catalogue:`, and keeps under `repos:` only the demo set:

```yaml
catalogue:                       # built-in repo definitions; names frozen once released
  pypi:
    format: pypi
    note: the Python Package Index
    upstreams: [{ preset: pypi.org }]
  docker:
    format: oci
    note: Docker Hub; the default repo for bare /v2/ paths
    upstreams: [{ preset: docker.io }]
  ghcr:
    format: oci
    note: GitHub Container Registry
    upstreams: [{ preset: ghcr.io }]
  # … quay, gcr, mcr, k8s, ecr-public; later npm and the apt repos
repos:
  pypi:
  docker:
```

- **`catalogue:` is not user-settable,** like `presets:` today: `catalogue: the built-in repo catalogue cannot be defined in a configuration file`.
- **`note:` is a new field of a catalogue entry,** one line saying when to use the repo ("arm64 and other non-x86 hosts"). It is written by whoever adds the entry, next to the definition it describes, and read by `presets`, `init` and the dashboard. It is not a repo setting: a user's `note:` under `repos:` is an unknown key.
- **Names in the catalogue are frozen once released,** as built-in repo names are today.

### 2.3 Removed and reserved keys

- **`builtin_repos` is removed.** A file that sets it fails to load with `builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)`. No release is tagged, so there is no deprecation period.
- **`type` is reserved** for a later step: `type: proxy | hosted | group`, default `proxy`, which is what every repo is today. That step also decides that a built-in name given another `type` (`pypi: { type: group, members: [internal-pypi, pypi-public] }`) is a repo of one's own and the catalogue entry is ignored, not merged; and that a group's `members` must be listed repos, never enabled by being named. This step writes no code for `type`; it only keeps the name free.

### 2.4 `oci.default_repo`

The OCI spec's rule holds unchanged: when the user did not write `oci.default_repo` and `docker` is not an active repo, the default counts as unset, so a file listing another oci repo without `docker` gets the existing readable error asking for `oci.default_repo`.

### 2.5 `config show`

`config show` writes every active repo in full under `repos:` and no longer writes `builtin_repos`. Loading its output gives the same configuration: each repo is restated in full, so a later catalogue changes nothing it states.

## 3. `kissmirror presets`

```
$ kissmirror presets
FORMAT  REPO        UPSTREAM                         EGRESS HOSTS                                  NOTE
pypi    pypi        https://pypi.org/simple/         pypi.org files.pythonhosted.org              the Python Package Index
oci     docker      https://registry-1.docker.io/    registry-1.docker.io production.cloudflare…  Docker Hub; the default repo for bare /v2/ paths
oci     ghcr        https://ghcr.io/                 ghcr.io pkg-containers.githubusercontent.com GitHub Container Registry
…
```

- **One row per catalogue entry,** in catalogue order, grouped by format. The command reads the embedded catalogue and presets only; it needs no configuration file and no data directory.
- **Upstream:** the URL of each upstream the entry lists, one line each when there are several.
- **Egress hosts:** the host of each upstream URL, then the preset's `file_hosts` and `blob_hosts`, deduplicated. This is the list the operator gives to whoever runs the firewall.
- **`--format <f>`** keeps the rows of one format; an unknown format is an error that lists the formats.
- **`--config <file>`** adds a first column, `ON`, with `yes` for the repos active in that file, `off` for those listed with `enabled: false`, and nothing otherwise. The file is loaded and validated as `config check` does; an invalid file is the same error.
- The output is a plain text table (`text/tabwriter`), for people. There is no JSON form.

## 4. `kissmirror init`

`kissmirror init [--formats <list>]` prints a starter configuration on stdout:

```
$ kissmirror init --formats pypi,npm > kissmirror.yaml
```

- **Stdout only.** `init` never writes a file, so it can never overwrite one, and it works in scripts, Dockerfiles and configuration management.
- **`--formats`** is a comma-separated list. Each item is a format name, which selects every catalogue entry of that format except the extra ones (§11.2); a catalogue repo name, which selects that entry; or `all`, which selects every entry. Items may be mixed (`oci,npm` or `docker,ghcr`). An unknown item, or an empty list, is an error on stderr that lists the valid format and repo names, with exit code 2 and nothing on stdout.
- **Without `--formats`,** the selection is the demo set, `pypi` and `docker`.

The output, for `--formats pypi,npm`:

```yaml
# KissMirror configuration, written by `kissmirror init --formats pypi,npm` (kissmirror <version>).
# `kissmirror presets` lists every built-in repo, its upstream and the hosts it reaches.
# A repo exists once it is listed under repos:; remove the # in front of a name to add it.
listen: ":8080"
data: /var/lib/kissmirror
repos:
  # pypi
  pypi:                            # the Python Package Index
  # pypi, extra: selected by name, not by --formats pypi
  # pytorch-cpu:                   # PyTorch CPU wheels; every torch release; torch's --index-url is <mirror>/pytorch-cpu/simple/
  # …
  # nvidia-pypi:                   # NVIDIA's Python index (pypi.nvidia.com), for the nvidia-* packages it publishes
  # oci
  # docker:                        # Docker Hub; the default repo for bare /v2/ paths
  # ghcr:                          # GitHub Container Registry
  # …
  # oci, extra: selected by name, not by --formats oci
  # nvcr:                          # NVIDIA's NGC catalogue (nvcr.io); private images need the upstream's auth
  # npm
  npm:                             # the public npm registry
  # …
```

and, on stderr:

```
kissmirror: extra repos are selected by name only, left out: pytorch-cpu, pytorch-cu126, pytorch-cu130, pytorch-cu132, nvidia-pypi (for example --formats pypi,npm,pytorch-cpu)
```

- **Every catalogue entry appears,** in catalogue order under a comment naming its format, with its note as a trailing comment. The selected ones are written as `  <name>:`, the others as `  # <name>:`.
- **With `all`,** the same sentence goes to stderr and, as a comment, above `repos:`: `all N built-in repos are enabled: each is an anonymous path from this mirror to an upstream; keep the ones you use.`
- **The output always loads.** For every format, every repo name and `all`, `init`'s output loads with `serve`'s validation and resolves to exactly the selected repos; a test runs every case, so a new catalogue entry is covered on the day it is added. An `oci` selection without `docker` is the one case that also needs `oci.default_repo` (§2.4): `init` then writes `oci: { default_repo: <first selected oci repo> }`.

## 5. Dashboard and start-up log

All read-only; the signed-in admin pages, the events table and the guides are unchanged.

### 5.1 The summary table

The page opens with one table, one row per active repo, in configuration order: name (a link to its card), format, upstream health (one word per upstream, the same as the card's badges; the row is marked when any is bad), objects, size, hit ratio and last used. It answers "is everything fine?" without scrolling, whatever the number of repos.

### 5.2 Idle repos are folded

- **A repo is idle** when its last use is more than 7 days ago. Its last use is the latest `last_access` of its objects in the index; a repo with no objects counts from the instance's start, so a fresh install folds nothing for its first week.
- **Idle repos keep their row** in the summary table. Their cards move into one closed `<details>` at the end of the repo cards: `3 idle repos: gcr, mcr, quay`. No JavaScript, no setting; 7 days is fixed.
- **While the index is being rebuilt** (`index_ready` false), nothing is folded: last use is unknown, and an operator watching a rebuild wants to see everything.
- **`/_status`** gains, per repo, `last_used` (RFC 3339, null when the repo has no objects) and `idle` (boolean), so a script and the page give the same answer.

### 5.3 Built-in repos not listed

At the bottom of the page, a closed `<details>`: `12 more built-in repos available`. Each row shows the catalogue name, its format, its note and the line to add under `repos:` (`  npm:`), with a link to its guide. A catalogue repo listed with `enabled: false` appears here too, with `remove enabled: false from repos.<name>` instead of the line to add. This is `kissmirror presets` on the page; it edits nothing (the admin UI spec's rule that the UI never edits the configuration).

### 5.4 Start-up log

`serve` logs one info line at start listing the active repos, each marked `builtin` or `own` (`repos: pypi (builtin), docker (builtin), internal-raw (own)`). After an upgrade, this line is what shows that nothing new was switched on.

## 6. Testing

- **Configuration, unit:**
  - a bare built-in name takes the definition; a partial override merges; a repo of one's own; `enabled: false`;
  - the user's `repos:` replaces the default map whole; no file, no `repos:` and a null `repos:` give the demo set; `repos: {}` gives none;
  - `catalogue:` and `builtin_repos` in a user file fail with their messages; `note:` under `repos:` is an unknown key;
  - a new name without `format` near a catalogue name gets the hint, and one far from every name does not;
  - `oci.default_repo` with and without `docker` listed;
  - `config show`'s output loads back to the same configuration.
- **`init`:** for every format, every catalogue name and `all`, the output loads and resolves to exactly the selection (the table is generated from the catalogue, so new entries are covered); a golden file for the default output; the `all` warning on stderr and in the file; unknown items and an empty list fail with exit code 2 and empty stdout.
- **`presets`:** a golden file of the whole table; `--format`; `--config` with an active repo, a repo listed with `enabled: false` and an invalid file.
- **Dashboard:** with a fake clock, idle folding (a used repo, a repo idle for 8 days, a repo with no objects before and after 7 days of uptime, nothing folded while the index rebuilds); the summary table; the list of built-in repos not listed, with the `enabled: false` variant; `last_used` and `idle` in `/_status`.
- **End to end:** `serve` with no configuration file answers `/pypi/simple/` and `/v2/`, and answers 404 for `/ghcr/`; the start-up log line names the two demo repos.

## 7. Order of landing and rollout

This step changes `defaults.yaml` and `internal/config`, which Plan G (npm) and Plan H (apt) also change.

- **After Plan G, before Plan H.** Plan G keeps its current draft: its `npm` repo sits in today's `repos:` block, and this step moves it into `catalogue:`. Nothing is released in between, so no install ever sees npm enabled by an upgrade.
- **Plan H is drafted against this step:** its ten repos go into `catalogue:` with their notes, and its tests stop using `builtin_repos: false`. The apt session is told before it drafts Plan H.
- **The private deploy repo** lists, in the same deploy, the repos the VM serves today, since after this step an unlisted built-in repo no longer exists there.
- **The README,** when written, leads with the HTTPS form of each snippet. The generated guides already follow the scheme the client reached (`guides.HostFrom`: the listener's TLS or a trusted `X-Forwarded-Proto`) and add `trusted-host` or insecure-registry lines only over plain HTTP, so no code change is needed there.

## 8. Amendments to other specs

This section is authoritative where the specs below say otherwise.

- **Step-1 spec:**
  - §5.1: "Built-in repos are enabled by default" and "`builtin_repos: false` starts from nothing" are replaced by §2.1–2.2 above. "`kissmirror serve --data <dir>` with no configuration file is a working PyPI mirror" holds (it is also a Docker Hub mirror).
  - §5.2: the user's `repos:` replaces the default map whole (§2.1); `type` is reserved (§2.3).
  - §5.3: `builtin_repos` is removed from the schema; `catalogue:` and `note:` are added to the embedded defaults (§2.2).
- **OCI spec §5.1:** "All seven are enabled by default" becomes: `docker` is in the demo set; the other six are catalogue entries a user lists. §5.2's rule on `oci.default_repo` holds (§2.4).
- **npm spec §5.1 ("The built-in repo is enabled by default"):** the `npm` built-in repo is a catalogue entry with a note, listed on demand, once this step lands (§7).
- **apt spec §5.1 ("The built-in repos are enabled by default") and §10's configuration test:** the ten built-in repos are catalogue entries with notes; the test "`builtin_repos: false` removes them" becomes "they exist only when listed".

## 9. Out of scope

- Users, tokens, roles and credential placeholders in snippets: the users step, behind the admin UI's `Authenticator` seam.
- Hosted and group repos: a later step; this one only reserves `type` (§2.3).
- A command that edits an existing configuration file (`enable`, `disable`): the file is edited by hand and kept in git, and a rewrite would lose its comments.
- Toggles in the UI: the UI never edits the configuration.
- A configuration switch that enables every built-in repo including future ones: `init --formats all` writes them out, so each one is visible in the file and in its diff.
- A configurable idle period.

## 10. Acceptance

1. With no configuration file, `serve` answers for `pypi` and `docker` only, and its start-up line names them.
2. A file listing `ghcr:` alone, plus `oci.default_repo: ghcr`, serves ghcr and nothing else; the same file without `default_repo` fails with the readable message.
3. A file with `builtin_repos: false` fails to load with the message of §2.3.
4. `kissmirror init --formats <x>`, for every format, every catalogue name and `all`, prints a file that `serve` loads with exactly that selection.
5. `kissmirror presets` prints every catalogue entry with its egress hosts, without a configuration file or a data directory.
6. On a dashboard with a repo unused for 8 days, its card sits in the idle `<details>`, its row stays in the summary table, and `/_status` reports `idle: true`.
7. The dashboard lists the catalogue repos not listed, with the line to add for each.

## 11. Amendments after the code-first drafting (2026-09-25)

The drafting of Plan I and its review settled what this spec left open. Where they differ from the sections above, these win.

- **§2.1, errors.** A new name that is empty or has no `format` fails with `repos.<name>: a new repo needs format and upstreams`, plus the hint when a catalogue name is within edit distance 2. The hint also follows a name that fails validation but whose lower-case form is close to a catalogue name (`Docker:`). A repo listed with `enabled: false` is checked the same way, so a mistyped name is never accepted in silence. A catalogue name given another `format` fails: `repos.<name>: format <f> differs from the built-in repo <name> (<g>); give your own repo another name`. Taking a built-in name over stays reserved for the `type` step (§2.3). A `repos:` that is a list or a scalar fails before the unknown-key check (after the removed-key checks): `repos: list each repo as a key (pypi:, docker:), not as a list`. Aliases are still checked against the names in the file only, so a catalogue entry added by an upgrade cannot break a valid file.
- **§2.5.** `config show` writes the active repos only; repos listed with `enabled: false` are left out. Loading its output gives the same active configuration.
- **§3.** `presets --config` loads the file as `config check` does, except that it needs no `data`: the command touches no data directory. With several upstreams, the later lines of an entry repeat only UPSTREAM and EGRESS HOSTS, which are per upstream.
- **§4.** The header's command line is rebuilt from the normalised items (`--formats pypi,oci`), so it can be pasted. The note column starts two spaces after the longest `  # <name>:`. The `all` warning is written only for the item `all`. Items are trimmed, case-sensitive, and a repeat counts once.
- **§5.1.** The summary table lists repos in name order, as every other list does (the resolved configuration keeps no file order). Its columns: name, format, upstream health, files, size, hit ratio over 24 hours, last used. Last used reads `unknown` while the figures are not in or the index rebuilds, `never` for a repo that holds nothing, `just now` under a minute. A repo no longer configured gets the warning style.
- **§5.2.** A repo folds only when the index is ready and the aggregates worker has published a complete pass: before that every repo would read as never used. Exactly 7 days is not idle. A repo no longer configured is never folded. An offline index rebuild stamps every object as accessed at the rebuild, so nothing folds for a week after one.
- **§5.3.** The list of built-in repos not listed has no guide link, because guides exist only for listed repos. For an oci repo, when no oci default repo is active, the line to add also shows `oci: { default_repo: <name> }`, since the repo alone would not load; the column is headed "add to the configuration" and each of the two lines says where it goes (under `repos:`, at the top level). A catalogue name given an empty `format` gets the ordinary invalid-format error. The list is shown even when no repo is active.
- **§5.4.** The start-up line is `msg=repos`, attribute `active`: `active="docker (builtin), pypi (builtin)"`.

### 11.1 Amendments during the execution of Plan I (2026-09-25)

- **The ten apt repos are catalogue entries** (Plan H left them to this step): `debian`, `debian-security`, `ubuntu`, `ubuntu-security`, `ubuntu-ports`, `docker-ce`, `microsoft`, `postgresql`, `nodesource`, `ppa`, each with a note (the third-party ones say the path a client points at). None is in the demo set.
- **The apt guides name only repos that exist.** Since a built-in repo exists only once listed, a Debian or Ubuntu guide rewrites a line to the mirror (the archive, its security repo, the ports repo) only when that repo is listed; otherwise the line keeps its upstream URL and the guide says which name to add under `repos:`. A guide with nothing left to rewrite runs no `sed`. `serve` warns once per companion missing beside a listed archive (`debian` without `debian-security`, `ubuntu` without `ubuntu-security` or `ubuntu-ports`); an unlisted archive behind a third-party repo gets the guide's note, not a warning.
- **`/_status` gives `last_used: null`** while the last uses are unknown, as the page's "unknown" says.
- **Upgrade note:** `builtin_repos` is gone; a file with its own `repos:` serves those repos only; `kissmirror presets` and the start-up line show what is on. An own repo whose name a later release adds to the catalogue keeps its own upstreams (it is labelled `builtin` in the start-up line if its format matches); one with another format fails with `format … differs from the built-in repo`.
- **Open (follow-up):** the `blob_hosts` of the quay, mcr, k8s and ecr-public presets are empty, so `kissmirror presets` lists only their registry hosts although their blobs are served from other hosts; they are to be verified live and filled. The Dockerfile guide's check text still promises hits when nothing is rewritten.

### 11.2 Amendments during the drafting of Plan T (2026-09-29)

The AI spec's plan 1 adds twelve catalogue entries for GPU and AI stacks. Under §4 as written, `init --formats apt` (or `rpm`, `pypi`, `oci`) would select them, and so open paths to NVIDIA, AMD and PyTorch for a site that asked for Debian and Ubuntu. They are selected by name instead.

- **§2.2, `extra:`.** A catalogue entry may carry `extra: true`, a specialist entry that a user adds by name. Like `note:`, it describes the entry, it is not a repo setting: a user's `extra:` under `repos:` is an unknown key, and a listed extra entry is a repo like any other. `pytorch-cpu`, `pytorch-cu126`, `pytorch-cu130`, `pytorch-cu132`, `nvidia-pypi`, `nvcr`, `cuda`, `nvidia-container-toolkit`, `rocm`, `cuda-rpm`, `nvidia-container-toolkit-rpm` and `rocm-rpm` are extra; the demo set is not. Every format keeps at least one entry that is not extra, which the embedded defaults are checked for: a format made of extra entries alone would select nothing, and a `repos:` with every line commented out loads as the demo set (§2.1).
- **§3.** An extra entry's name is followed by ` *` in the REPO column (a word of its own, so the name copies alone), and the table ends with one line explaining it: ``* extra: `kissmirror init --formats <format>` leaves it out; name it to add it (--formats cuda, or cuda: under repos:)``. The line is written only when a row carries the mark, so `--format npm` has none.
- **§4, `--formats`.** A format item selects every catalogue entry of that format **except the extra ones**. A catalogue repo name selects that entry, extra or not, and `all` still selects every entry (its warning counts them all). When a format item leaves extra entries out and no other item names them, `init` says so on stderr, after the `all` warning if any, without changing the exit code: `kissmirror: extra repos are selected by name only, left out: cuda, nvidia-container-toolkit, rocm (for example --formats apt,cuda)`. `init -h` names the extra repos.
- **§4, the file.** Within its format, the extra entries follow the others under a heading of their own, `  # <format>, extra: selected by name, not by --formats <format>`; a format with no extra entry has no such heading. The note column is unchanged. The "output always loads" test takes the rule into account: a format case expects the format's entries that are not extra, a name case the entry alone.
- **§5.3.** Unchanged: the dashboard's list of built-in repos not listed already gives each one by name, with the line to add.
- **§10, acceptance 4** reads: for every format (its entries that are not extra), every catalogue name and `all`, `init` prints a file that `serve` loads with exactly that selection.
