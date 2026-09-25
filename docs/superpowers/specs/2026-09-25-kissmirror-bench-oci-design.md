# KissMirror bench: the OCI scenario

Date: 2026-09-25. Status: approved; amended after the draft's review (§5.1, §5.2, §5.3, §5.4, §6).

## 1. Why

The load generator of step 1 (`test/bench/loadgen`, `make bench`,
`make bench-cloud`) knows the raw format only: its seed is a file server and
its clients GET paths. KissMirror has served container images since the OCI
step (`2026-09-24-kissmirror-oci-design.md`), and the internal deployment is
about to carry the runners' `docker pull` traffic, but no figure says what one
node sustains for images, warm or cold. The OCI e2e rows prove correctness
(one upstream download per blob under fifty concurrent pulls, OCI spec §10),
not throughput.

This step adds an `oci` scenario to the same program: a generated set of
images shaped like real ones, a minimal registry as the upstream, and clients
that pull the way a runtime does. The figure it produces is the reference for
images, comparable release to release, on a laptop, on the cloud bench and on
the internal network.

Decisions taken with the user (2026-09-25):

- **Generated images, not real ones.** Every machine on the internal network
  leaves through one gateway address; filling a bench from Docker Hub would
  spend the anonymous pull quota the CI runners need, and a cold phase against
  Docker Hub measures the internet, not the mirror. The realism comes from a
  profile of real images' shapes (§3), not from their bytes.
- **Warm and cold are both measured.** The warm figure answers "how many
  runners does a warm node serve"; the cold figure answers "what does a pull
  storm on images nobody has cached do": fill throughput, deduplication and
  latency while fills are in flight. Cold is where OCI differs most from raw.
- **A registry of its own, served from disk.** The e2e fixture
  (`test/e2e/fixture/oci.go`) holds every blob in memory, depends on
  `testing` and has fixed image families; a bench needs gigabyte layers and
  shapes from a file.

## 2. Shape

One program, `loadgen`, with a `--format` flag on its phases (`raw`, the
default and today's behaviour unchanged, or `oci`) and one new phase:

    loadgen seed --format oci   generate the images, serve them, fill the warm set, exit
    loadgen cold                serve the images, pull-storm a fresh cold set, report, exit
    loadgen run  --format oci   warm pulls only, no upstream running, report

Each phase owns the upstream's lifetime, as raw's seed already does: nothing
is serving while `run` measures, so no revalidation can reach an upstream in
the middle of a warm measurement, and `cold` serves only for as long as it
measures.

New code lives in `test/bench/loadgen`, in files of their own: `oci_profile.go`
(the profile and the generator), `oci_registry.go` (the seed's registry),
`oci_pull.go` (one pull, as a client does it), `cold.go` (the phase). The raw
files change only where the phases dispatch on `--format` and where the
report's rows are named.

## 3. The profile and the generated images

### 3.1 The profile

`test/bench/loadgen/profiles/oci.json`, committed. One entry per image:

```json
{
  "v": 1,
  "images": [
    {
      "name": "python",
      "source": "docker.io/library/python@sha256:<index digest>, recorded 2026-09-25",
      "platforms": [
        { "platform": "linux/amd64", "config": 7021, "layers": [29129920, 3512120, 16010240, 250] },
        { "platform": "linux/arm64", "config": 7033, "layers": [28057340, 3401030, 15890210, 249] }
      ]
    }
  ]
}
```

Sizes are the compressed sizes the registry serves, read once from the real
images by digest (with `crane manifest`), so the profile never changes unless
someone records it again; `source` says what was recorded and when. The set
covers the shapes a CI sees: `alpine` (one small layer), `nginx` (several small
layers), `python:3.12-slim`, `node:22` (many layers, one large), and one heavy
image of 1 to 2 GB (a data-science base) so that large-blob throughput is
measured without filling a node's disk. Every image keeps `linux/amd64` and
`linux/arm64` from the real index (the platforms runners use; more would only
multiply the disk a copy takes); a single-platform image is served as a plain
manifest, a multi-platform one as an index.

As recorded on 2026-09-25 (through the internal mirror, by digest), the five
images are `alpine:3.20`, `nginx:1.27`, `python:3.12-slim`, `node:22` and
`nvidia/cuda:12.4.1-runtime-ubuntu22.04` (the heavy one: 9 layers, 1.47 GB for
amd64). One copy of the profile is about 3.9 GB on the seed's disk and on the
mirror's. `profiles/oci-small.json` keeps the first three (about 240 MB), for
the laptop and the integration test's fast path.

`--profile` names another file; the format is versioned and a phase refuses a
version it does not know.

### 3.2 Generation

From the profile, a seed (`--seed`, default 1) and a number of copies
(`--copies`, default 1), `seed` writes the tree:

- every layer is `size` bytes of deterministic pseudo-random data from
  `(seed, image, copy, platform, layer index)`, so it does not compress, as
  gzip layers do not; the media type is
  `application/vnd.oci.image.layer.v1.tar+gzip` (the mirror never opens a
  layer, so the bytes need not be a real archive);
- the config is a valid OCI image config for the platform, padded to the
  profile's size, with one `diff_id` per layer;
- the manifest is an OCI image manifest; the index, where there is one, an OCI
  image index with the platforms;
- copy `c` of image `name` is the repository `warm/<name>-<c>`, tag `v1` (not
  `bench/…`: a first segment naming the bench repo itself would read as the
  repo prefix, OCI spec §4.1);
  every copy has distinct digests.

On disk: `blobs/sha256/<hex>` for every blob, config, manifest and index, and
`manifest.json` (the tree's manifest, version 2 for the oci format) listing
each image's repository, tag, top digest and media type, each platform's
manifest digest, and every blob's digest and size with the platform it belongs
to. The run and cold phases check what they are served against this file
without reading the blobs.

Generation is streamed (a layer never sits whole in memory) and skipped for a
blob whose file already has the right size, as raw's tree already does.

### 3.3 The cold set

`cold` needs images the mirror has never seen, every time it runs. It generates
them itself, into the same tree, from the same profile with `--round R`
(default: one more than the highest round already in the tree, §5.2) mixed
into the seed: round `R` is repository `cold<R>/<name>-<c>`,
with digests no other round shares. A second measurement on the same mirror is
`--round 2`; nothing needs wiping. `--cold-copies` sizes the set (default 1).

## 4. The seed registry

`oci_registry.go`: an `http.Handler` over the tree, the distribution API's pull
side and nothing else.

- `GET /v2/` answers 200 `{}` with `Docker-Distribution-API-Version:
  registry/2.0`.
- `GET` and `HEAD /v2/<name>/manifests/<ref>`: `<ref>` is the tag or a digest.
  The answer has the manifest's or index's own media type as `Content-Type`,
  `Docker-Content-Digest` and `Content-Length`. An unknown name or reference is
  404 with the registry error body `MANIFEST_UNKNOWN`.
- `GET` and `HEAD /v2/<name>/blobs/<digest>`: served from
  `blobs/sha256/<hex>` with `http.ServeContent`, so Range requests work, with
  `Docker-Content-Digest`. A digest not referenced by `<name>` is 404
  `BLOB_UNKNOWN`: the registry checks membership, as real ones do, so that a
  routing mistake in the mirror is a failure and not a lucky hit.
- No authentication. Tokens, Basic auth and CDN redirects are the real
  upstreams' business; the live tier covers them (OCI spec §10).
- Every answered request is counted by method and path. `GET /_seed/counts`
  returns the counts as JSON; `cold` reads them to prove deduplication (§5.2).

The registry listens on `--listen` (default `:9080`, as raw's seed).

## 5. The phases

### 5.1 `seed --format oci`

Generates the tree (§3.2), serves it (§4), and fills the mirror's cache with
every warm image: for each image, a full pull (§5.4) through
`--mirror`/`--prefix`, `--concurrency` pulls at a time (default 16, raw's). Every platform of every
image is filled, so that `run --platform any` is warm too.
Then it pulls a sample again and requires the mirror's `X-KissMirror-Cache:
hit` on every blob, as raw's fill verifies. It prints the fill report (pulls,
blobs, bytes, seconds) and exits, which stops the registry.

### 5.2 `cold`

Generates the round's cold set (§3.3) if it is not on disk, serves the whole
tree, and runs one of two shapes (`--shape`):

- **`storm`** (the default): all `--clients` pull the same image at once, image
  after image through the cold set. This is the deduplication path: N clients,
  one fill per blob.
- **`spread`**: the cold set is dealt round-robin to the clients and each
  pulls its own images, all at once. This is the fill-throughput path.

Each client does a full pull (§5.4). The phase reports, per shape:

- the time of each pull, as p50, p95 and max, and the wall time of the phase;
- the requested and the effective number of clients: `spread` uses at most
  one client per image of the round, and says so when that is fewer;
- the bytes delivered to clients and the bytes the registry sent, and both as
  MB/s over the wall time;
- **upstream fetches per blob**: from `/_seed/counts`, the number of `GET`s the
  registry answered for each path of the round (blobs, manifests by digest,
  tags). Anything above 1 is reported per path and fails the phase (exit 1): a
  pull storm that fetched a layer twice is a deduplication bug, not a slow
  run. Tags may also see `HEAD`s (the mirror revalidates tags with a HEAD, OCI
  spec §6.3). **Zero** `GET`s also fails the phase: the round was already
  cached, and its figures would be warm ones. `--round` therefore defaults to
  one more than the highest round already in the tree.
- the mirror's `/_metrics` deltas over the phase, as `run` already scrapes.

A client that fails (non-2xx, wrong length or digest) is counted and reported;
the phase fails when any did.

### 5.3 `run --format oci`

No upstream runs. `--clients` loop for `--duration`, each picking a warm image
at random (seeded, `--seed`, as raw) and doing a full pull (§5.4) of one
platform. `--platform` fixes the platform (default `linux/amd64`, the runners');
`--platform any` picks one of the image's at random.

The report has the table raw has, with two rows named for what they are:

- **`manifest`**: every request for a tag, an index or a manifest: requests/s,
  latency p50/p95/p99, errors;
- **`blob`**: every config and layer: requests/s, MB/s, latency p50/p95/p99,
  errors;

and, per image, the completed pulls, the mean and p95 pull time and the
bytes. The headline is **pull-equivalents/s**: blob bytes/s divided by the
mean bytes of one pull of the profile (config and layers, images weighted
equally, for the platforms the run used). It does not depend on the duration,
where complete pulls/s does: with many clients sharing a link, a large image
may finish no pull in a short window, and pulls/s then counts only the small
ones. Complete pulls/s is reported as a secondary line. The run warns (in the
table and the JSON, without failing) when an image completed no pull and when
the bytes cut at the deadline exceed 10 % of the blob bytes. The mirror's
`/_metrics` deltas and the JSON output (`--out`) are as raw's, with the format
and the profile's name in the JSON so that results of different scenarios are
never compared by mistake.

`--mix` does not apply to `oci` (a pull is its own mix) and is refused with
`--format oci`.

### 5.4 One pull

`oci_pull.go`, used by all three phases. A pull of `<repo>:v1` for a platform,
through `--mirror` (the base URL) and `--prefix` (the repo's segment, empty for
the mirror's default OCI repo, OCI spec §4.1):

1. `GET /v2/<prefix>/<repo>/manifests/v1` with the `Accept` list dockerd sends
   (OCI index, OCI manifest, Docker manifest list, Docker manifest v2, as one
   comma-separated header);
2. if it is an index, `GET` the platform's manifest by digest;
3. `GET` the config blob, then the layers, **three at a time** (dockerd's
   default `max-concurrent-downloads`), each read to the end.

Every body is checked against the tree's manifest: length always, and the
digest (SHA-256 of the body) for manifests and indexes always and for blobs in
`seed`'s verification and in `cold`. The warm `run` checks blob lengths only,
because hashing every byte on the client would make the client the bottleneck
of a throughput figure; the mirror verifies digests on fill (OCI spec §6.2).

This is dockerd's own pull. Docker Engine with the containerd image store,
and containerd itself, resolve a tag with a `HEAD` and then `GET` the index by
digest; the mirror serves both from the same objects, so the figures differ by
one small request per pull. The bench keeps dockerd's form.

A `--mirror` with a path (a raw-style `…/bench/`) is refused with
`--format oci`: the oci base is the mirror's root, and the repo is chosen by
`--prefix`. A first manifest request answered 404 or 502 names both causes:
an image not seeded, or a request that did not reach the bench repo.

Connections: one keep-alive `http.Client` per client with at most three
connections, so that the three parallel layer downloads do not queue.
`--insecure` works as for raw.

## 6. Where it runs

- **Laptop:** `make bench SCENARIO=oci` runs `test/bench/local.sh` with an
  `oci` bench repo (`bench`, `oci.default_repo: bench`, upstream the seed on
  loopback, `ttl: 8760h` so that no tag revalidates during `run`), then `seed`,
  `cold` (storm), `run`. Tunables: `COPIES` (1), `CLIENTS` (50), `DURATION`
  (30s), `COLD_CLIENTS` (20), `PROFILE` (`profiles/oci-small.json`). A smoke
  figure, as today.
- **Cloud bench** defaults for oci: `CLIENTS=50`, `DURATION=600s` (raw keeps
  200 and 60s), so that the heavy image completes pulls within the window.
  Each cold round adds about 3.9 GB on both machines with `oci.json`.
- **Cloud bench:** `bench/scaleway/run.sh` takes the same `SCENARIO`; the
  server's configuration gains the same repo, the client runs the three
  phases, and the results land in `bench/results/<version>-<date>-oci.md`.
  The reference figure comes from here.
- **Internal network:** a later change in the private deployment repository
  (a `bench-oci` repo on the internal mirror whose upstream is the bench
  client), not part of this step. `--prefix bench-oci` is what makes that
  possible with no code change.

## 7. Tests

- **Unit.** The generator: the same seed and profile give the same digests;
  every manifest's sizes and digests match its blobs; configs carry one
  `diff_id` per layer; a round's digests are disjoint from the warm set's. The
  registry: headers on GET and HEAD, a Range request, 404 bodies, membership
  (a blob of another repository is 404), counts. One pull against the
  registry directly: index, platform, three-at-a-time (a counting handler sees
  at most three layer requests in flight).
- **Integration** (as `integration_test.go`, against the built `kissmirror`
  binary): a tiny profile (two images, a few KiB each, one with two
  platforms): `seed` fills and verifies hits; `cold --shape storm` with ten
  clients reports one upstream fetch per blob; `run` for two seconds reports
  non-zero pulls/s and no errors.
- **Raw is unchanged.** The existing loadgen tests pass untouched; `--format`
  defaults to `raw`.

## 8. Not in this step

- Registry authentication, CDN redirects, rate-limit headers on the seed.
- `docker pull`, containerd or any real runtime as the client (their
  unpacking would dominate the figure; the e2e matrix already runs them).
- Pushes.
- A warm scenario over pinned real images on the internal mirror (possible
  later with `run --format oci` against an image list; not needed for the
  reference figure).
- Unpacking or decompressing layers on the client.
