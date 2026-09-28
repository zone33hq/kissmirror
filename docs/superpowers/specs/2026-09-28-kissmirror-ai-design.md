# KissMirror: AI and GPU artifacts, and a Hugging Face Hub pull-through

Status: design approved in conversation on 2026-09-28; this document is the spec for the two plans that follow: plan 1, the GPU and AI catalogue entries on existing formats (§4), and plan 2, the Hugging Face format (§5 to §10). The plans are independent; plan 1 comes first because it is small.

Related: the step-1 spec `2026-09-18-kissmirror-core-raw-pypi-design.md` (the store, the engine, the upstream client, `file_hosts`, `deny`, the guides and the matrix, which this step extends and does not repeat), the OCI spec `2026-09-24-kissmirror-oci-design.md` (the shape of mutable tags and shared blobs that §6 follows), the apt spec `2026-09-25-kissmirror-apt-design.md` (flat repositories, §4.3), the defaults spec `2026-09-25-kissmirror-defaults-first-run-design.md` (the catalogue and its opt-in rule), the auth spec `2026-09-25-kissmirror-auth-design.md` (bearer tokens), the apk spec `2026-09-25-kissmirror-apk-design.md` (the engine's streaming `Verifier`), the firewall spec `2026-09-25-kissmirror-firewall-design.md` and the air-gap bundles spec `2026-09-28-kissmirror-airgap-bundles-design.md` (§11 lists what this step changes in them).

---

## 1. Goal

A site that builds or runs machine-learning workloads gets its models, its datasets and its GPU software stack through KissMirror, and an air-gapped site gets them across the gap with the bundles of the air-gap spec. Concretely:

1. `pip`, `uv`, `apt`, `dnf`, `docker` and `ollama` fetch PyTorch's CUDA wheels, NVIDIA's wheels, the CUDA, NVIDIA container toolkit and ROCm packages, NGC images and Ollama models through the mirror, from tested catalogue entries (§4).
2. `huggingface_hub` and everything built on it (`transformers`, `datasets`, `diffusers`, `sentence-transformers`, vLLM, the `hf` CLI) fetch models and datasets from the Hugging Face Hub through the mirror by setting `HF_ENDPOINT`. A file is fetched once, verified against the hash the Hub gives for it, stored once whatever the number of commits and repos that carry it, and served from disk after (§5 to §7).
3. The organisation decides in its configuration which gated models it has accepted the licence of, and which file types that can run code on load it refuses (§8).

## 2. Principles, in addition to step 1's

- **The mirror stays in the path.** The Hub's Xet storage would send a client with `hf_xet` installed straight to `cas-server.xethub.hf.co`, around the mirror, and in an air gap to nowhere. The mirror removes every Xet signal from what it answers, so clients take their plain HTTP path, through the mirror (§5.3). Xet is never spoken, upstream or downstream.
- **A file is its hash.** Model weights are large and repeat across commits, forks and quantisations. File contents are stored by hash, like OCI blobs; a commit only maps paths to hashes (§6). A README commit never downloads the weights again.
- **Verified before stored.** The Hub gives each file's hash in its answer to a `HEAD` (`X-Linked-Etag`, a sha256, for LFS and Xet files; `ETag`, a git blob sha1, for the others). The fill checks it while streaming (§6.3). The anchor is the Hub's TLS answer: the Hub signs nothing, and this spec says so rather than pretending otherwise.
- **Policy is configuration.** Which gated models may enter and which file types are refused are YAML kept in git (§8), decided before any byte is served, and answered in the Hub's own error vocabulary, so clients print them.
- **Read-only.** Hosted Hugging Face repositories are a later step (§12). Uploads answer 405.
- **No new dependency.** JSON rewriting, sha1 and sha256 are the standard library.

## 3. Scope

In: the catalogue entries of §4 with their guides and matrix rows, and the flat apt repositories they need; a `hf` format serving models and datasets of the Hugging Face Hub read-only: model and dataset info, revisions, file listings (`tree`, `paths-info`), `resolve` downloads, the Parquet conversion API and its `refs/convert/parquet` revision; the gated allowlist and the file-type policy; guides; an offline fixture Hub; matrix rows; dashboard, `/_status`, admin UI and metrics counting the format like the others; the companions the air-gap bundles need.

Out: hosted repositories and uploads; Spaces; search and listing APIs (`/api/models?search=`); git over HTTP and git-lfs (`git clone https://huggingface.co/...`); Xet as a transfer protocol; per-user token passthrough (§12); filtered file listings inside an air gap (§7.2); the Rust `hf-hub` crate and `huggingface.js` as tested clients; conda.

---

## 4. Plan 1: GPU and AI catalogue entries

No new format. Each entry is a preset and a catalogue entry in `internal/config/defaults.yaml`, opt-in as every catalogue entry is (defaults spec §2), with a guide and a matrix row running the real client. **An entry whose row does not pass is not shipped.**

| Catalogue entry | Format | Upstream | What the probe of 2026-09-28 found | Work |
|---|---|---|---|---|
| `pytorch-cpu`, `pytorch-cu126`, `pytorch-cu128` (current variants at plan time) | pypi | `https://download.pytorch.org/whl/<variant>/` | HTML only (no PEP 691 JSON); absolute links to `download-r2.pytorch.org`; PEP 658 metadata advertised (`data-core-metadata`) | One entry per variant, as PyTorch's own install lines use one `--index-url` each; `file_hosts: [download-r2.pytorch.org, download.pytorch.org]`. The plan checks that the `.metadata` sidecars are served. |
| `nvidia-pypi` | pypi | `https://pypi.nvidia.com/` | HTML, relative links, no metadata sidecars | Preset only. |
| `cuda` (per distribution: Ubuntu 22.04 and 24.04, Debian 12) | apt | `https://developer.download.nvidia.com/compute/cuda/repos/` | Answers; a **flat** repository (`deb … /ubuntu2404/x86_64/ /`) | Flat repositories become tested (§4.1). |
| `cuda-rpm` (RHEL 8 and 9 families, Amazon Linux 2023) | rpm | same host | `repodata/repomd.xml` answers | Preset only. |
| `nvidia-container-toolkit`, `nvidia-container-toolkit-rpm` | apt, rpm | `https://nvidia.github.io/libnvidia-container/` | Answers; the apt side is flat | As `cuda`. |
| `rocm`, `rocm-rpm` | apt, rpm | `https://repo.radeon.com/` | Normal `dists/` layout | Preset only. |
| `nvcr` | oci | `https://nvcr.io/` | `401` with `Bearer realm="https://nvcr.io/proxy_auth"` | The plan checks anonymous tokens for public NGC images; private ones use the upstream's existing `auth:`. |
| none (Docker Hub's `ai/*`) | oci | the existing `docker` entry | Docker Model Runner's models are OCI artifacts on Docker Hub | A matrix row for `docker model pull` through the `docker` repo; no entry. |
| `ollama` | oci | `https://registry.ollama.ai/` | `/v2/` answers **404**; manifests answer (Docker v2 schema, `application/vnd.ollama.image.*` layers) | The plan's first task probes `ollama pull` through the OCI proxy. If it needs more than a small upstream quirk, the entry moves to a step of its own and does not hold plan 1. |

### 4.1 Flat apt repositories

The apt spec §3 lists flat repositories (`deb http://host/path ./`, no `dists/`) as working untested through the "other" class, without the consistency rule. NVIDIA's CUDA and container toolkit repositories are flat, so plan 1 makes flat repositories tested: a matrix row installs from each, and the plan decides, with a failing test first, whether the consistency rule of the apt spec applies to a flat `InRelease` and its `Packages` (it should: the same signed-index anchor exists). The outcome is recorded as an amendment of the apt spec.

---

## 5. The Hugging Face format: routing

A `hf` repo is served under `/<repo>/` on the main listener, plus its aliases, and a client uses that URL as `HF_ENDPOINT`. `GET` and `HEAD` are served, and `POST` for `paths-info` only; any other method answers 405 with the read-only line of the npm spec §4.

### 5.1 Repo ids and revisions

A **repo id** is `<org>/<name>` (a model) or `datasets/<org>/<name>` (a dataset), each segment a valid key segment. Legacy ids without an org (`gpt2`) are asked of the upstream as given; the Hub redirects them to their canonical id, and the mirror answers the client with the same redirect, relative to itself.

A **revision** is a branch, a tag, a ref (`refs/convert/parquet`, `refs/pr/<n>`) or a commit sha. In URLs it arrives percent-encoded (`refs%2Fconvert%2Fparquet`); in store keys it is escaped as one segment. A 40-hex revision is a commit and needs no resolution. A request without a revision (`/api/models/<id>`) means the repo's default branch, whatever its name; its `ref` is stored under the name `~default`, which git forbids as a ref name.

### 5.2 Paths

| Request | Answer | Objects (§6) |
|---|---|---|
| `GET /api/models/<id>[/revision/<rev>]`, `GET /api/datasets/<org>/<name>[/revision/<rev>]` | the info as received, for the resolved commit | `ref`, `info` |
| `GET /api/{models,datasets}/<id>/tree/<rev>[/<path>]` (with `recursive`, `expand` and the `cursor` pagination passed through as the key) | the listing, `xetHash` removed from each entry, `Link` rewritten to the mirror | `ref`, `listing` |
| `POST /api/{models,datasets}/<id>/paths-info/<rev>` | as received, `xetHash` removed; the form body is part of the key | `ref`, `listing` |
| `HEAD /<id>/resolve/<rev>/<file>` | 200, answered by the mirror (§5.3) | `ref`, `entry` |
| `GET /<id>/resolve/<rev>/<file>` | the file, with the headers of the `HEAD`, ranges served on a hit | `ref`, `entry`, `blob` |
| `GET /api/datasets/<org>/<name>/parquet[/…]` | as received, every `https://huggingface.co/` URL rewritten to the mirror | `ref`, `listing` |
| `GET /api/{models,datasets}/<id>/xet-read-token/<rev>` | 404 (§5.3) | – |
| anything else under the repo | 404, `X-Error-Code: EntryNotFound`, `X-Error-Message` saying the mirror does not serve this path | – |

### 5.3 What the mirror answers, and what it removes

The mirror never passes the Hub's redirect to a CDN through to a client, and never forwards an Xet header. A `resolve` answer carries:

- `X-Repo-Commit`: the resolved commit;
- `ETag`: the Hub's `X-Linked-Etag` for an LFS or Xet file (the sha256), its `ETag` for another file (the git blob sha1), quoted as the Hub quotes them;
- `X-Linked-Etag` and `X-Linked-Size` for an LFS or Xet file;
- `Content-Length`, `Accept-Ranges: bytes`, and the Hub's `Content-Disposition`.

It never carries `X-Xet-Hash`, `X-Xet-Refresh-Route`, a `Link` with `rel="xet-auth"` or `rel="xet-reconstruction-info"`, or a `Location`. Listings lose `xetHash`. The Xet token route answers 404.

This is enough, per `huggingface_hub` 2.0.0 (read 2026-09-28): the client uses Xet only when a `resolve` answer carries `X-Xet-Hash` with an xet-auth link or refresh route, or when a cached tree entry carries `xetHash`; otherwise it downloads with one plain `GET` of the `resolve` URL, adding a `Range` only to resume an interrupted file. The matrix proves it with `hf_xet` installed (§9.2).

A `resolve` on a miss is one fill: the engine's single flight, and the step-1 rules for `HEAD` and `Range` on a miss (passed through, not cached) are unchanged. A resumed download on a miss therefore goes to the upstream while the fill completes for everybody else; no engine change is needed.

### 5.4 Errors

Errors carry `X-Error-Code` and `X-Error-Message`, which `huggingface_hub` turns into its typed exceptions:

| Case | Status | `X-Error-Code` |
|---|---|---|
| repo or revision unknown upstream | 404 (the upstream's 401 on an unknown repo is answered as 404) | `RepoNotFound` or `RevisionNotFound` |
| file unknown at the commit | 404 | `EntryNotFound` |
| gated repo not in `gated:` (§8.1) | 403 | `GatedRepo` |
| gated repo in `gated:` that the upstream token cannot read | the upstream's status and message | `GatedRepo` |
| file refused by `refuse:` (§8.2) | 403 | `PolicyRefused`, with a message naming the class, the setting and how to add an exception |
| repo or file matched by `deny:` | 403, as step-1 §6.5 | none; `X-Error-Message` says the repo id is denied |
| upstream unreachable, nothing held | 502 | – |

---

## 6. Storage

### 6.1 Objects

Under `objects/<repo>/<upstream>/`:

| Kind | Key | Life |
|---|---|---|
| `ref` | `{models,datasets}/<org>/<name>/-/refs/<escaped rev>` | mutable, revalidated after the upstream's `ttl`, like an OCI tag (OCI spec §6.3); holds the commit sha |
| `info` | `…/-/commits/<sha>/info.json` | immutable; the info as received. Its `downloads` and `likes` counters go stale by design: they are cosmetic, and freezing them keeps hits off the upstream |
| `entry` | `…/-/commits/<sha>/entries/<file path>` | immutable, small: `oid`, `lfs` flag, `size`, `sha256`, the Hub's `Content-Disposition`; filled by one upstream `HEAD` of `resolve/<sha>/<file>` |
| `listing` | `…/-/commits/<sha>/tree/<path>[?query]`, `…/paths-info/<body hash>`, `…/parquet/<path>` | immutable, stored as received; removal of `xetHash` and URL rewriting happen when serving |
| `blob` | `blobs/sha256/<hex>` (LFS and Xet files), `blobs/gitsha1/<hex>` (other files) | immutable, shared by every model, dataset, fork and commit of the KissMirror repo |

A `ref` for a revision that is already a commit sha is never written. The natural paths keep `admin ls` readable; `blobs/` reads like OCI's.

### 6.2 Serving a file

`resolve/<rev>/<file>`: `<rev>` → `ref` → commit; → `info` for the gated check (§8.1); → `entry`; → `deny` and `refuse` checks (§8.2); → `blob`. A hit contacts no upstream. The `entry`'s fill follows the Hub's redirects for `HEAD` without downloading the body; the `blob`'s fill follows the Hub's 302 to its CDN (`file_hosts`, §8.3) or its relative 307 to `/api/resolve-cache/…`.

### 6.3 Verification

The `blob` fill is verified while it streams, through the engine's existing hooks:

- an LFS or Xet file: `Resolve` returns `sha256:<X-Linked-Etag>`;
- another file: `ResolveVerifier` returns a `Verifier` computing the git blob sha1, `sha1("blob <size>\x00" + content)`, against the `ETag`; its `Name` is `"gitsha1"`.

A mismatch discards the fill as for every format. A size that disagrees with the `entry` is a mismatch.

### 6.4 Cleanup, disk and crash safety

The step-1 cleanup rules apply unchanged (`unused_days`, `max_size`, `min_free`). A blob's last access moves on every hit through any repo id, so shared weights stay while anything uses them. The low-disk rule (a file is proxied, not cached) covers a disk filled by a large model. Every fill goes through `Store.Commit`; the crash suite gains a `blob` fill killed midway and a `ref` update killed midway.

### 6.5 Index and listings

One index row per stored object, as for other formats. `PackageName` of a key is its repo id (`<org>/<name>` or `datasets/<org>/<name>`), `-` for `blobs/`; the dashboard and `admin ls` list repo ids. A blob counts once in a repo's size.

---

## 7. Air-gap bundles

### 7.1 Companions

The air-gap spec's companions (§7.3 there) gain a Hugging Face row: a recorded `blob` travels with the `entry` that led to it, that commit's `info` and the listings recorded for it, and the `ref`s that resolved to it at recording. `ref`s are the mutable companions, revalidated at sealing like any other.

### 7.2 Inside

The engine's inner mode (air-gap spec §8.1) already never expires a mutable object; every other `hf` object is immutable. Nothing specific to Hugging Face is needed inside. Listings are not filtered to what the inner side holds in the first version: a missing file answers `EntryNotFound` and lands on the wanted journal, as apt, RPM and apk do (air-gap spec §8.5).

---

## 8. Configuration and policy

### 8.1 Preset, catalogue entry, repo keys

```yaml
# defaults.yaml
presets:
  huggingface.co:
    format: hf
    url: https://huggingface.co/
    file_hosts: [us.aws.cdn.hf.co, cas-bridge.xethub.hf.co, cdn-lfs.hf.co, cdn-lfs-us-1.hf.co]
    ttl: 10m
catalogue:
  huggingface:
    format: hf
    note: Hugging Face Hub models and datasets
    upstreams:
      - preset: huggingface.co
```

The `file_hosts` list is the one the probe of 2026-09-28 met, completed by the plan against the live Hub; a redirect elsewhere fails the fill with an event, as for every format. `huggingface` is not in the default demo repos.

```yaml
# a user's file
repos:
  huggingface:
    upstreams:
      - preset: huggingface.co
        auth: { token_file: /etc/kissmirror/hf-token }
    gated:
      - meta-llama/Llama-3.1-8B
      - google/gemma-3-*
      - datasets/some-org/some-set
    refuse: [pickle, remote_code]
    allow:
      - { repo: some-org/legacy-model, classes: [pickle], reason: "SEC-1234, reviewed 2026-09" }
    deny: [some-org/*]
```

- `auth` is the existing upstream `auth` (step-1 spec §7): a bearer token from a file or an environment variable, sent only to the upstream's own host. It is needed for gated repos and raises the Hub's rate limit (3 000 resolutions per 5 minutes anonymously on 2026-09-28).
- **`gated`**: the gated repo ids, as globs of the `deny` syntax, whose licence the organisation has accepted. A repo is gated when its info's `gated` field is not `false`. A gated repo not matched answers 403 `GatedRepo` **even when the upstream token could read it**, so what enters is decided in git, not by whoever owns the Hub account. The check is made on every request, from the held `info`, and costs no upstream request on a hit.
- **`refuse`**, **`allow`**: §8.2.
- `deny` is the existing repo-level list, matched against the repo id.

These keys belong to `hf` repos only; on another format they are a configuration error. There is no reload: adding a gated model is a restart, as any repository change is today (§12).

### 8.2 File classes

A file is classified by its name, before any byte is served:

| Class | Names | Why |
|---|---|---|
| `pickle` | `*.bin`, `*.pt`, `*.pth`, `*.ckpt`, `*.pkl`, `*.pickle`, `*.joblib`, `*.dill`, `*.npy`, `*.npz` | loading them can run code |
| `keras` | `*.h5`, `*.keras` | a Lambda layer can run code |
| `remote_code` | `*.py` | what `trust_remote_code=True` and dataset loading scripts execute |

Safetensors, GGUF, ONNX, msgpack, JSON and text files, tokenizers, Parquet, Arrow and CSV are never refused by class.

`refuse` lists the classes refused; the catalogue entry and a hand-written `hf` repo without the key both refuse `[pickle, remote_code]`, and `refuse: []` turns the policy off. `allow` entries lift classes for the repo ids their `repo` glob matches; `reason` is required. A refused file answers 403 `PolicyRefused` (§5.4) on `HEAD` and `GET`, is counted per repo and class in the metrics and logged with the repo id and file; it is not audited, as a `deny` is not.

A name is a coarse rule: a `.bin` that is not a pickle is refused until allowed, and a pickle under another name passes. Content inspection (pickle scanning) belongs to the firewall (§11), which can refine this rule without changing it.

### 8.3 Client authentication

Clients authenticate to KissMirror as the auth spec says. `huggingface_hub` sends `HF_TOKEN` as `Authorization: Bearer`, the header KissMirror reads, so the guides set `HF_TOKEN` to a KissMirror token. The upstream token never leaves the server. An instance with anonymous read needs no `HF_TOKEN`.

---

## 9. Guides, fixture and client matrix

### 9.1 Guides

`internal/format/hf/guides/*.tmpl`, generated with the instance's URL:

- shell and CI: `HF_ENDPOINT=<url>/<repo>`, `HF_TOKEN` when reading needs a token, and `HF_HUB_DISABLE_XET=1` as a second guard (not needed: §5.3);
- Python (`huggingface_hub`, `transformers`, `datasets`), the `hf` CLI, a vLLM container, a Dockerfile;
- inside an air gap: nothing more, since the inner instance answers as the Hub; `HF_HUB_OFFLINE` is not needed;
- the limits: gated models and the policy, disk sizing, the unsupported paths of §3.

Plan 1's entries get guides in their formats' existing templates.

### 9.2 Offline fixture and matrix

A fixture Hub in Go serves the header shapes met on 2026-09-28: `X-Xet-Hash` and the xet `Link`s, the 302 to a separate "CDN" host, the relative 307 to `/api/resolve-cache/…`, `X-Error-Code`, a gated repo, `refs/convert/parquet`, a paginated tree. Matrix rows, running the guides verbatim:

- `hf download` of a small model, cold then warm; the warm run reaches no upstream (checked on the fixture);
- `transformers` `from_pretrained` of a tiny model **with `hf_xet` installed**; the fixture's Xet routes are never hit;
- `datasets.load_dataset` of a Parquet dataset and of `refs/convert/parquet`;
- an unlisted gated repo gives `GatedRepo` and `transformers` prints the message; a listed one downloads;
- a pickle-only model gives 403 `PolicyRefused`; an `allow` entry lets it download;
- vLLM against the mirror, as a manual row if its image is too large for CI;
- one live row against huggingface.co, manual, as the other live checks are;
- plan 1: one row per entry of §4.

---

## 10. Testing and acceptance

- Unit: revision escaping and resolution, repo id parsing, `xetHash` removal and URL rewriting, the `resolve` headers of §5.3 (no Xet header, no `Location`, ever), the git blob sha1 verifier, the gated rule, file classes and `allow`, the errors of §5.4.
- Fuzz: the JSON rewriter; repo id and revision parsing.
- Engine: a blob fill with a wrong sha256, a wrong git sha1 and a wrong size; one blob served under two repo ids is fetched once.
- Crash: §6.4.
- E2e: §9.2.
- Acceptance: with `hf_xet` installed and `HF_ENDPOINT` set, a model and a dataset download through the mirror, and a second download from another client reaches no upstream.

---

## 11. Changes to earlier documents

Applied with the plans, each where the plan touches it:

- **VISION.md** §4 and §5: the Hugging Face Hub is a ninth format, for the reasons of §1 (air-gapped sites need their models inside, and pickle files must be refusable); proxy first, hosted later.
- **Step-1 spec** §14: this step, then hosted Hugging Face after the hosted OCI plan.
- **apt spec** §3 and §4.3: flat repositories are tested, with the outcome of §4.1.
- **Firewall spec**: `hf` is `unavailable` in the first version; pickle scanning (modelscan or picklescan behind the files call) is listed as deferred, as a refinement of §8.2.
- **Air-gap bundles spec** §3 and §7.3: the Hugging Face companions of §7.1; `hf` among the formats without a filter (§8.5 there).

## 12. Deferred

- Changing `gated`, `refuse` and `allow` without a restart, with configuration reload or as runtime data like the firewall's waivers.
- Passing each user's own Hub token upstream, if a customer asks: it respects per-person licence acceptance but conflicts with the shared cache and with KissMirror's own `Authorization`.
- Hosted Hugging Face repositories (uploads through `huggingface_hub`).
- Filtered listings inside an air gap.
- The Rust `hf-hub` crate (TGI, candle) and `huggingface.js` as tested clients.
- conda (conda-forge, NVIDIA's channel), as a format of its own.
- Ollama, if §4's probe moves it out of plan 1.

## 13. Assumptions

- The Hub's behaviour read on 2026-09-28 (headers, redirects, `huggingface_hub` 2.0.0's Xet selection) holds; the fixture pins it, and the live row detects a change.
- The Hub's hashes, received over TLS from the configured upstream, are trusted as step 1 trusts configured upstreams.
- A site that lists a gated model has accepted its licence for everyone who can read the KissMirror repo; restricting who reads it is the auth spec's repo grants.
