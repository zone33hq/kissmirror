# Plan J: the bench's OCI scenario — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give `loadgen` an `oci` scenario — generated images shaped like real ones, a disk-backed seed registry, and three phases (seed, cold, run) — so that one node's image throughput, warm and cold, is measured and comparable release to release.

**Architecture:** Everything lives in `test/bench/loadgen` (package `main`, standard library only) plus the bench scripts. A committed profile of real images' shapes drives a deterministic generator; a small registry serves the generated tree from disk and counts every request; one pull function does what dockerd does (tag, index, platform manifest, config, layers three at a time) and is shared by `seed --format oci` (fill the warm set), `cold` (a pull storm on a fresh round, failing on any path fetched twice or never) and `run --format oci` (warm pulls, pull-equivalents/s as the headline). Raw stays the default and unchanged.

**Tech Stack:** Go (standard library), bash (`test/bench/local.sh`, `bench/scaleway/run.sh`), Python 3 (`bench/scaleway/report.py`), Make.

**Spec:** `docs/superpowers/specs/2026-09-25-kissmirror-bench-oci-design.md` (as amended through 718ba71). Read it before Task 1.

**How this plan was made.** Code first: every file below was written and tested in a scratch clone, reviewed whole by a strong model (1 Critical, 4 Important, 8 Minor), fixed, re-reviewed (1 Important, 5 Minor), fixed again, and then checked task by task on clean checkouts: each task's tests fail before its code and pass after (Task 6's test passes on arrival, see there). The blocks below are those files, byte for byte; extracting them in order reproduces the draft. Transcribe them exactly.

## Global Constraints

- `--format` defaults to `raw`; raw behaviour, flags, report output and scripts are unchanged except the `"format": "raw"` field in the results JSON.
- `test/bench/loadgen` stays package `main`, standard library only, no new module dependency.
- Profiles: `profiles/oci.json` (5 images, amd64 and arm64, about 3.9 GB per copy) and `profiles/oci-small.json` (its first three, about 240 MB), both also embedded in the binary; the built-in copy is used only for the exact names `oci` and `oci-small`.
- Warm repositories `warm/<name>-<c>`, cold rounds `cold<R>/<name>-<c>`, tag `v1`; `--round` defaults to one more than the highest round in the tree.
- A pull: `GET /v2/<prefix>/<repo>/manifests/v1` with dockerd's Accept list, the platform manifest by digest, the config, then layers three at a time.
- `cold` exits 1 when any path of the round was answered more than once, or (with no failed pull) never.
- Headline of `run --format oci`: pull-equivalents/s = blob bytes/s ÷ the mean bytes of one pull; warnings (not failures) when an image completed no pull or cut bytes exceed 10 %.
- Laptop: `make bench SCENARIO=oci` (`oci-small`, 50 clients, 30 s, 20 cold clients). Cloud: `SCENARIO=oci`, 50 clients, 600 s; raw keeps 200 and 60 s.
- Every commit ends with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` (the commit messages below carry it).

## Review Focus

These are the inputs most likely to bite that no test below exercises; the executor does not add tests for them (the code is fixed), the final reviewer and the first real run watch them.

- **The cloud path has never run.** `bench/scaleway/run.sh` and `report.py` with `SCENARIO=oci` were checked with `bash -n` and on local run directories only; the first `SCENARIO=oci make bench-cloud` is their real test. Expect: seed, cold, two warm legs, a report in `bench/results/<version>-<date>-oci.md`.
- **Disk.** One copy of `oci.json` is about 3.9 GB on the client and on the server, and each cold round adds as much; the cloud server's store is 100 GB. Expect a clear failure (not a hang, not a truncated figure) when a volume fills.
- **An interrupted seed.** Ctrl-C during generation of a 1.4 GB layer leaves a `.part` file; the next seed removes it (tested) and regenerates only what is missing (tested for complete blobs).
- **A mirror whose bench repo revalidates during `run`.** The laptop and cloud configs use `ttl: 8760h`; a hand-written repo with the default 30 s tag ttl would make the warm run send HEADs to a registry that is no longer serving, and fail. The internal deployment's future `bench-oci` repo must set the same ttl.
- **`seed`, `cold` and `run` on the same tree at once.** Not supported; the phases are sequential by design (spec §2). Expect undefined figures, not corruption of the mirror.


---

### Task 1: The profile and the generator

**Files:**
- Create: `test/bench/loadgen/oci_profile_test.go`
- Create: `test/bench/loadgen/oci_profile.go`
- Create: `test/bench/loadgen/profiles/oci-small.json`
- Create: `test/bench/loadgen/profiles/oci.json`

**Interfaces:**
- Consumes: nothing new.
- Produces: `readProfile(path string) (*ociProfile, error)`, `writeSet(tree string, p *ociProfile, seed uint64, set string, copies int, stdout io.Writer) (*ociTree, error)`, `readOCITree(path string, missingOK bool) (*ociTree, error)`, the types `ociTree`, `ociSet`, `ociImage`, `ociPlatform`, `ociBlob`, `coldSet(round int) string`, `warmSet`, `ociTag`, `blobPath(tree, digest string) string`, `removeParts(tree string) error`, the media type constants and the OCI document types (`descriptor`, `imageManifest`, `imageIndex`, `configDoc`).

The profile (spec §3.1: recorded shapes, embedded copies) and the deterministic generator (spec §3.2, §3.3): layers of pseudo-random bytes, configs padded to size, manifests and indexes, written to `blobs/sha256/<hex>` with the tree manifest (version 2).

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/oci_profile_test.go`:

```go
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tinyProfile is a profile of kilobytes: one single-platform image and one
// with two platforms, which are the two shapes a tag can name (a manifest and
// an index). The integration test writes one like it.
func tinyProfile(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "tiny.json")
	body := `{
  "v": 1,
  "images": [
    {"name": "solo", "source": "test", "platforms": [
      {"platform": "linux/amd64", "config": 1500, "layers": [2048, 4096, 100]}
    ]},
    {"name": "duo", "source": "test", "platforms": [
      {"platform": "linux/amd64", "config": 1200, "layers": [3000, 5]},
      {"platform": "linux/arm64", "config": 1300, "layers": [3100, 6, 7000]}
    ]}
  ]
}
`
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustProfile(t *testing.T, path string) *ociProfile {
	t.Helper()
	p, err := readProfile(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The committed profiles load, from the files and, where there is no file of
// that name, from the copy embedded in the binary; the small one is the first
// three images of the full one, byte for byte in its shapes.
func TestTheCommittedProfiles(t *testing.T) {
	full := mustProfile(t, "profiles/oci.json")
	small := mustProfile(t, "profiles/oci-small.json")
	if full.name != "oci" || small.name != "oci-small" {
		t.Errorf("profile names %q and %q, want oci and oci-small", full.name, small.name)
	}
	if len(full.Images) != 5 || len(small.Images) != 3 {
		t.Fatalf("%d and %d images, want 5 and 3", len(full.Images), len(small.Images))
	}
	a, _ := json.Marshal(full.Images[:3])
	b, _ := json.Marshal(small.Images)
	if string(a) != string(b) {
		t.Error("oci-small.json is not the first three images of oci.json")
	}
	for _, im := range full.Images {
		if len(im.Platforms) != 2 || im.Platforms[0].Platform != "linux/amd64" || im.Platforms[1].Platform != "linux/arm64" {
			t.Errorf("%s: platforms %+v, want linux/amd64 and linux/arm64", im.Name, im.Platforms)
		}
	}
	// Away from the repository, the embedded copy answers the committed
	// names, and only those.
	t.Chdir(t.TempDir())
	for _, name := range []string{"oci-small", "oci-small.json", "profiles/oci-small", "profiles/oci-small.json"} {
		if p := mustProfile(t, name); len(p.Images) != 3 || p.name != "oci-small" {
			t.Errorf("%s: the embedded oci-small has %d images, name %q", name, len(p.Images), p.name)
		}
	}
	for _, missing := range []string{"/data/profiles/oci.json", "mine/oci.json", "profiles/other.json"} {
		if _, err := readProfile(missing); err == nil {
			t.Errorf("%s does not exist and was replaced by a built-in profile", missing)
		}
	}
}

func TestAProfileIsCheckedBeforeAnythingIsWritten(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"version":  `{"v": 2, "images": [{"name": "a", "platforms": [{"platform": "linux/amd64", "config": 10, "layers": [1]}]}]}`,
		"empty":    `{"v": 1, "images": []}`,
		"name":     `{"v": 1, "images": [{"name": "Upper", "platforms": [{"platform": "linux/amd64", "config": 10, "layers": [1]}]}]}`,
		"twice":    `{"v": 1, "images": [{"name": "a", "platforms": [{"platform": "linux/amd64", "config": 10, "layers": [1]}]}, {"name": "a", "platforms": [{"platform": "linux/amd64", "config": 10, "layers": [1]}]}]}`,
		"platform": `{"v": 1, "images": [{"name": "a", "platforms": [{"platform": "amd64", "config": 10, "layers": [1]}]}]}`,
		"layers":   `{"v": 1, "images": [{"name": "a", "platforms": [{"platform": "linux/amd64", "config": 10, "layers": []}]}]}`,
		"zero":     `{"v": 1, "images": [{"name": "a", "platforms": [{"platform": "linux/amd64", "config": 10, "layers": [0]}]}]}`,
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := readProfile(p); err == nil {
			t.Errorf("%s: the profile was accepted", name)
		} else if !strings.HasPrefix(err.Error(), "loadgen: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := readProfile(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("a profile that is neither a file nor embedded was accepted")
	}
}

func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func readBlob(t *testing.T, tree, digest string) []byte {
	t.Helper()
	b, err := os.ReadFile(blobPath(tree, digest))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestTheGeneratedImagesAreValid: every document and blob on disk is what
// the tree's manifest says, by size and by digest; a manifest names its
// config and layers, an index its platforms; a config has the profile's size
// and one diff_id per layer; a single-platform image is a plain manifest.
func TestTheGeneratedImagesAreValid(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	p := mustProfile(t, tinyProfile(t, dir))
	tr, err := writeSet(tree, p, 1, warmSet, 2, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	back, err := readOCITree(filepath.Join(tree, "manifest.json"), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Images) != 4 || len(tr.Images) != 4 {
		t.Fatalf("%d images in the tree, want 2 images × 2 copies", len(back.Images))
	}
	if back.Sets[warmSet] != (ociSet{Profile: "tiny", Seed: 1, Copies: 2}) {
		t.Errorf("the warm set is described as %+v", back.Sets[warmSet])
	}
	wantRepos := []string{"warm/solo-1", "warm/duo-1", "warm/solo-2", "warm/duo-2"}
	for i, im := range back.Images {
		if im.Repository != wantRepos[i] || im.Tag != "v1" || im.Set != warmSet {
			t.Errorf("image %d is %s:%s in %s, want %s:v1", i, im.Repository, im.Tag, im.Set, wantRepos[i])
		}
		top := readBlob(t, tree, im.Digest)
		if digestOf(top) != im.Digest || int64(len(top)) != im.Size {
			t.Errorf("%s: the tag's document does not match its digest or size", im.Repository)
		}
		switch len(im.Platforms) {
		case 1:
			if im.MediaType != mediaOCIManifest || im.Digest != im.Platforms[0].Digest {
				t.Errorf("%s: a single-platform image must be its manifest, got %s", im.Repository, im.MediaType)
			}
		default:
			var idx imageIndex
			if err := json.Unmarshal(top, &idx); err != nil {
				t.Fatal(err)
			}
			if im.MediaType != mediaOCIIndex || idx.MediaType != mediaOCIIndex || len(idx.Manifests) != len(im.Platforms) {
				t.Fatalf("%s: the index is %+v", im.Repository, idx)
			}
			for j, d := range idx.Manifests {
				pl := im.Platforms[j]
				if d.Digest != pl.Digest || d.Size != pl.Size || d.Platform == nil ||
					d.Platform.OS+"/"+d.Platform.Architecture != pl.Platform {
					t.Errorf("%s: index entry %d is %+v, want %s %s", im.Repository, j, d, pl.Platform, pl.Digest)
				}
			}
		}
		for _, pl := range im.Platforms {
			var man imageManifest
			mb := readBlob(t, tree, pl.Digest)
			if digestOf(mb) != pl.Digest || int64(len(mb)) != pl.Size {
				t.Errorf("%s %s: the manifest does not match its digest or size", im.Repository, pl.Platform)
			}
			if err := json.Unmarshal(mb, &man); err != nil {
				t.Fatal(err)
			}
			if man.SchemaVersion != 2 || man.MediaType != mediaOCIManifest || man.Config.Digest != pl.Config.Digest ||
				man.Config.Size != pl.Config.Size || man.Config.MediaType != mediaOCIConfig || len(man.Layers) != len(pl.Layers) {
				t.Fatalf("%s %s: manifest %+v", im.Repository, pl.Platform, man)
			}
			for j, l := range man.Layers {
				if l.Digest != pl.Layers[j].Digest || l.Size != pl.Layers[j].Size || l.MediaType != mediaOCILayer {
					t.Errorf("%s %s: layer %d is %+v", im.Repository, pl.Platform, j, l)
				}
			}
			for _, b := range pl.blobs() {
				body := readBlob(t, tree, b.Digest)
				if digestOf(body) != b.Digest || int64(len(body)) != b.Size {
					t.Errorf("%s %s: blob %s does not match its digest or size", im.Repository, pl.Platform, b.Digest)
				}
			}
			var cfg configDoc
			if err := json.Unmarshal(readBlob(t, tree, pl.Config.Digest), &cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.OS+"/"+cfg.Architecture != pl.Platform || cfg.RootFS.Type != "layers" || len(cfg.RootFS.DiffIDs) != len(pl.Layers) {
				t.Errorf("%s %s: config %+v", im.Repository, pl.Platform, cfg)
			}
			name, _, _ := strings.Cut(strings.TrimPrefix(im.Repository, "warm/"), "-")
			want := map[string]int64{"solo linux/amd64": 1500, "duo linux/amd64": 1200, "duo linux/arm64": 1300}[name+" "+pl.Platform]
			if pl.Config.Size != want {
				t.Errorf("%s %s: config of %d bytes, the profile says %d", im.Repository, pl.Platform, pl.Config.Size, want)
			}
		}
	}
	if tr.bytes() <= 0 {
		t.Error("the tree reports no bytes")
	}
}

// allDigests is every digest a set's images name, documents included.
func allDigests(images []ociImage) map[string]bool {
	out := map[string]bool{}
	for _, im := range images {
		out[im.Digest] = true
		for _, p := range im.Platforms {
			out[p.Digest] = true
			for _, b := range p.blobs() {
				out[b.Digest] = true
			}
		}
	}
	return out
}

// TestGenerationIsDeterministicAndRoundsAreDisjoint: the same seed and
// profile give the same digests in another directory; two copies, a cold
// round and the warm set share no digest, and neither do two rounds; a
// round is added to the tree beside the warm set, which is kept.
func TestGenerationIsDeterministicAndRoundsAreDisjoint(t *testing.T) {
	dir := t.TempDir()
	p := mustProfile(t, tinyProfile(t, dir))
	a, err := writeSet(filepath.Join(dir, "a"), p, 5, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b, err := writeSet(filepath.Join(dir, "b"), p, 5, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for i := range a.Images {
		if a.Images[i].Digest != b.Images[i].Digest {
			t.Errorf("%s: the same seed gave %s and %s", a.Images[i].Repository, a.Images[i].Digest, b.Images[i].Digest)
		}
	}
	other, err := writeSet(filepath.Join(dir, "c"), p, 6, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if other.Images[0].Digest == a.Images[0].Digest {
		t.Error("another seed gave the same image")
	}

	tree := filepath.Join(dir, "a")
	if _, err := writeSet(tree, p, 5, warmSet, 2, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := writeSet(tree, p, 5, coldSet(1), 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	tr, err := writeSet(tree, p, 5, coldSet(2), 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	warm := tr.imagesOf(warmSet)
	if len(warm) != 4 || len(tr.imagesOf("cold1")) != 2 || len(tr.imagesOf("cold2")) != 2 {
		t.Fatalf("the tree holds %d warm, %d cold1 and %d cold2 images", len(warm), len(tr.imagesOf("cold1")), len(tr.imagesOf("cold2")))
	}
	if tr.imagesOf("cold1")[0].Repository != "cold1/solo-1" {
		t.Errorf("round 1's first repository is %s", tr.imagesOf("cold1")[0].Repository)
	}
	sets := map[string]map[string]bool{
		"warm copy 1": allDigests(warm[:2]), "warm copy 2": allDigests(warm[2:]),
		"cold1": allDigests(tr.imagesOf("cold1")), "cold2": allDigests(tr.imagesOf("cold2")),
	}
	for an, as := range sets {
		for bn, bs := range sets {
			if an >= bn {
				continue
			}
			for d := range as {
				if bs[d] {
					t.Errorf("%s and %s share %s", an, bn, d)
				}
			}
		}
	}
}

// A layer the tree already names under the same key, with the right size on
// disk, is not written again; one whose file went missing is.
func TestGenerationSkipsWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	p := mustProfile(t, tinyProfile(t, dir))
	tr, err := writeSet(tree, p, 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	layer := tr.Images[0].Platforms[0].Layers[0]
	st, err := os.Stat(blobPath(tree, layer.Digest))
	if err != nil {
		t.Fatal(err)
	}
	gone := tr.Images[1].Platforms[1].Layers[2]
	if err := os.Remove(blobPath(tree, gone.Digest)); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	again, err := writeSet(tree, p, 1, warmSet, 1, &out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "generated 1 layers") || !strings.Contains(out.String(), "7 already there") {
		t.Errorf("the second generation said %q, want 1 written and 7 already there", out.String())
	}
	st2, err := os.Stat(blobPath(tree, layer.Digest))
	if err != nil {
		t.Fatal(err)
	}
	if !st2.ModTime().Equal(st.ModTime()) {
		t.Error("a layer of the right size was rewritten")
	}
	if again.Images[1].Platforms[1].Layers[2] != gone {
		t.Error("the missing layer came back with another digest")
	}
	if _, err := os.Stat(blobPath(tree, gone.Digest)); err != nil {
		t.Errorf("the missing layer was not written again: %v", err)
	}
}

// The .part files an interrupted generation leaves are removed by the next.
func TestGenerationRemovesStaleParts(t *testing.T) {
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	stale := []string{filepath.Join(tree, "blobs", ".layer-123.part"), filepath.Join(tree, "blobs", "sha256", "abc.part")}
	for _, p := range stale {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("half a layer"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := writeSet(tree, mustProfile(t, tinyProfile(t, dir)), 1, warmSet, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, p := range stale {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
}

// A tree of another format or version is refused rather than guessed at, and
// a missing one is an empty tree only where the caller says so.
func TestTheTreeManifestIsVersioned(t *testing.T) {
	dir := t.TempDir()
	if _, err := readOCITree(filepath.Join(dir, "none.json"), false); err == nil {
		t.Error("a missing tree was accepted")
	}
	if tr, err := readOCITree(filepath.Join(dir, "none.json"), true); err != nil || len(tr.Images) != 0 {
		t.Errorf("a missing tree with missingOK: %v, %+v", err, tr)
	}
	raw := filepath.Join(dir, "raw.json")
	if err := os.WriteFile(raw, []byte(`{"v":1,"files":[{"path":"a","size":1,"class":"small"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readOCITree(raw, true); err == nil {
		t.Error("a raw tree was read as an oci one")
	}
}

// The config is padded to the profile's size exactly, and a size below the
// smallest valid config gives the smallest valid config.
func TestImageConfigSize(t *testing.T) {
	layers := []ociBlob{{Digest: digestOf([]byte("a")), Size: 1}}
	b, err := imageConfig("warm/x-1", "linux/arm/v7", 4000, layers)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != 4000 {
		t.Errorf("config of %d bytes, want 4000", len(b))
	}
	var c configDoc
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	if c.Variant != "v7" || c.Architecture != "arm" {
		t.Errorf("config platform %s/%s/%s", c.OS, c.Architecture, c.Variant)
	}
	small, err := imageConfig("warm/x-1", "linux/amd64", 10, layers)
	if err != nil {
		t.Fatal(err)
	}
	if len(small) <= 10 || !json.Valid(small) {
		t.Errorf("a 10-byte config request gave %d bytes", len(small))
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — the package does not build (`undefined: readProfile`, `undefined: writeSet`, …).

- [ ] **Step 3: Write the code**

`test/bench/loadgen/oci_profile.go`:

```go
package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// The oci scenario's images (bench OCI spec §3). Nothing here is a real
// image: the bytes are generated, deterministically, and only their shapes
// come from real ones — the profile records, for a handful of images a CI
// pulls, each platform's config size and layer sizes as a registry serves
// them. A bench that pulled the real images would spend the gateway's
// anonymous Docker Hub quota that the runners need, and a cold phase against
// Docker Hub would measure the internet rather than the mirror.

// The two formats a phase can drive. raw is step 1's tree of files and the
// default everywhere, so that every command line written before the oci
// scenario means what it meant.
const (
	formatRaw = "raw"
	formatOCI = "oci"
)

// profileVersion is the version of the profile format. A phase refuses a
// profile of another version rather than guess at what its fields mean.
const profileVersion = 1

// ociTreeVersion is the version of the tree manifest the oci format writes.
// It is 2, not 1, so that a raw phase handed an oci tree (or the other way
// round) stops at the version check instead of misreading the fields.
const ociTreeVersion = 2

// The media types the generated images are served under: the OCI ones,
// which is what every newer build tool writes. The mirror never opens a
// layer, so the layer's bytes need not be the gzipped tar its type claims.
const (
	mediaOCIIndex    = "application/vnd.oci.image.index.v1+json"
	mediaOCIManifest = "application/vnd.oci.image.manifest.v1+json"
	mediaOCIConfig   = "application/vnd.oci.image.config.v1+json"
	mediaOCILayer    = "application/vnd.oci.image.layer.v1.tar+gzip"
)

// The tag every generated repository carries.
const ociTag = "v1"

// The set of the warm images, which seed fills and run measures. A cold
// round's set is "cold<R>" (coldSet).
const warmSet = "warm"

func coldSet(round int) string { return fmt.Sprintf("cold%d", round) }

// profiles holds the committed profiles, so that the binary the cloud bench
// copies to its client finds them without the repository next to it:
// `--profile profiles/oci.json` reads the file when there is one and the
// embedded copy otherwise. Only the committed names fall back (embeddedName);
// any other path that does not exist is an error, so that a mistyped
// profile of one's own is never silently replaced by a built-in one.
//
//go:embed profiles/*.json
var profiles embed.FS

// ociProfile is the shape of a set of real images (spec §3.1).
type ociProfile struct {
	V      int            `json:"v"`
	Images []profileImage `json:"images"`

	// name is what results call the profile: its file name without .json.
	name string
}

type profileImage struct {
	Name      string            `json:"name"`
	Source    string            `json:"source"`
	Platforms []profilePlatform `json:"platforms"`
}

// profilePlatform is one platform of a recorded image: the compressed sizes
// the registry served, config first.
type profilePlatform struct {
	Platform string  `json:"platform"`
	Config   int64   `json:"config"`
	Layers   []int64 `json:"layers"`
}

// nameSegment is the distribution spec's grammar of one path segment of a
// repository name (OCI spec §4.2). An image name of the profile becomes the
// last segment of a repository, so it must be one.
var nameSegment = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]*)[a-z0-9]+)*$`)

// readProfile reads a profile from a file, or from the embedded copy of the
// same name when there is no such file. It checks everything the generator
// relies on, so that a hand-edited profile fails here and not halfway
// through writing gigabytes.
func readProfile(path string) (*ociProfile, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if name, ok := embeddedName(path); ok {
			b, err = profiles.ReadFile("profiles/" + name + ".json")
		}
	}
	if err != nil {
		return nil, fmt.Errorf("loadgen: profile: %w", err)
	}
	var p ociProfile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("loadgen: profile %s: %w", path, err)
	}
	if p.V != profileVersion {
		return nil, fmt.Errorf("loadgen: profile %s: version %d, this loadgen reads version %d", path, p.V, profileVersion)
	}
	if len(p.Images) == 0 {
		return nil, fmt.Errorf("loadgen: profile %s names no image", path)
	}
	seen := map[string]bool{}
	for _, im := range p.Images {
		if !nameSegment.MatchString(im.Name) {
			return nil, fmt.Errorf("loadgen: profile %s: image name %q is not a repository name segment", path, im.Name)
		}
		if seen[im.Name] {
			return nil, fmt.Errorf("loadgen: profile %s: image %q appears twice", path, im.Name)
		}
		seen[im.Name] = true
		if len(im.Platforms) == 0 {
			return nil, fmt.Errorf("loadgen: profile %s: image %q has no platform", path, im.Name)
		}
		platforms := map[string]bool{}
		for _, pl := range im.Platforms {
			if _, _, _, ok := parsePlatform(pl.Platform); !ok {
				return nil, fmt.Errorf("loadgen: profile %s: image %q: platform %q is not os/arch[/variant]", path, im.Name, pl.Platform)
			}
			if platforms[pl.Platform] {
				return nil, fmt.Errorf("loadgen: profile %s: image %q lists %s twice", path, im.Name, pl.Platform)
			}
			platforms[pl.Platform] = true
			if pl.Config <= 0 || len(pl.Layers) == 0 {
				return nil, fmt.Errorf("loadgen: profile %s: image %q %s needs a config size and at least one layer", path, im.Name, pl.Platform)
			}
			for _, l := range pl.Layers {
				if l <= 0 {
					return nil, fmt.Errorf("loadgen: profile %s: image %q %s has a layer of %d bytes", path, im.Name, pl.Platform, l)
				}
			}
		}
	}
	p.name = strings.TrimSuffix(filepath.Base(path), ".json")
	return &p, nil
}

// embeddedName reports whether path names a committed profile — "oci" or
// "oci-small", bare or as profiles/<name>, with or without .json — and which.
func embeddedName(path string) (string, bool) {
	name := strings.TrimSuffix(strings.TrimPrefix(path, "profiles/"), ".json")
	switch name {
	case "oci", "oci-small":
		return name, true
	}
	return "", false
}

// parsePlatform splits "linux/arm64" and "linux/arm/v7".
func parsePlatform(s string) (goos, arch, variant string, ok bool) {
	parts := strings.Split(s, "/")
	if len(parts) < 2 || len(parts) > 3 {
		return "", "", "", false
	}
	for _, p := range parts {
		if p == "" {
			return "", "", "", false
		}
	}
	if len(parts) == 3 {
		variant = parts[2]
	}
	return parts[0], parts[1], variant, true
}

// ociTree is the tree's manifest for the oci format (spec §3.2): every image
// the tree holds, warm and cold, with every digest and size the phases check
// what they are served against, so that run and cold never read a blob.
type ociTree struct {
	V      int    `json:"v"`
	Format string `json:"format"`
	// Sets says how each set was generated: the warm set by seed, each cold
	// round by cold.
	Sets   map[string]ociSet `json:"sets"`
	Images []ociImage        `json:"images"`
}

type ociSet struct {
	Profile string `json:"profile"`
	Seed    uint64 `json:"seed"`
	Copies  int    `json:"copies"`
}

// ociImage is one repository and its tag. Digest, MediaType and Size are the
// document the tag names: an index when the image has several platforms, the
// platform's manifest when it has one.
type ociImage struct {
	Set        string        `json:"set"`
	Repository string        `json:"repository"`
	Tag        string        `json:"tag"`
	Digest     string        `json:"digest"`
	MediaType  string        `json:"media_type"`
	Size       int64         `json:"size"`
	Platforms  []ociPlatform `json:"platforms"`
}

// ociPlatform is one platform's manifest and the blobs it names.
type ociPlatform struct {
	Platform string    `json:"platform"`
	Digest   string    `json:"digest"`
	Size     int64     `json:"size"`
	Config   ociBlob   `json:"config"`
	Layers   []ociBlob `json:"layers"`
}

// ociBlob is a config or a layer. Key is what the layer was generated from,
// which is how a second seed finds a layer on disk without generating it
// again: the file is named by a digest that is only known after the bytes.
type ociBlob struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
	Key    string `json:"key,omitempty"`
}

// indexed reports whether the tag names an index rather than a manifest.
func (im *ociImage) indexed() bool { return im.MediaType == mediaOCIIndex }

// blobs are the platform's config and layers, config first: the order a
// client fetches them in.
func (p *ociPlatform) blobs() []ociBlob { return append([]ociBlob{p.Config}, p.Layers...) }

func (p *ociPlatform) bytes() int64 {
	var n int64
	for _, b := range p.blobs() {
		n += b.Size
	}
	return n
}

// imagesOf returns the images of one set, in the tree's order.
func (t *ociTree) imagesOf(set string) []ociImage {
	var out []ociImage
	for _, im := range t.Images {
		if im.Set == set {
			out = append(out, im)
		}
	}
	return out
}

// bytes is what the tree holds on disk: every blob and document, once.
func (t *ociTree) bytes() int64 {
	var n int64
	for _, im := range t.Images {
		if im.indexed() {
			n += im.Size
		}
		for _, p := range im.Platforms {
			n += p.Size + p.bytes()
		}
	}
	return n
}

// withSet replaces one set's images and description, and keeps every other
// set: seed rewrites the warm set without forgetting the cold rounds, and a
// cold round is added beside the rest.
func (t *ociTree) withSet(set string, info ociSet, images []ociImage) {
	kept := t.Images[:0:0]
	for _, im := range t.Images {
		if im.Set != set {
			kept = append(kept, im)
		}
	}
	t.Images = append(kept, images...)
	if t.Sets == nil {
		t.Sets = map[string]ociSet{}
	}
	t.Sets[set] = info
}

// readOCITree reads a tree's manifest. A missing file is an empty tree when
// missingOK, which is how seed and cold start on a fresh directory.
func readOCITree(path string, missingOK bool) (*ociTree, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && missingOK {
		return &ociTree{V: ociTreeVersion, Format: formatOCI, Sets: map[string]ociSet{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	var t ociTree
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, fmt.Errorf("loadgen: %s: %w", path, err)
	}
	if t.V != ociTreeVersion || t.Format != formatOCI {
		return nil, fmt.Errorf("loadgen: %s is not an oci tree of version %d (format %q, version %d): seed it with `loadgen seed --format oci`, or name another --tree",
			path, ociTreeVersion, t.Format, t.V)
	}
	return &t, nil
}

// writeSet generates one set into the tree and records it in the tree's
// manifest beside the sets already there, and returns the whole tree.
func writeSet(tree string, p *ociProfile, seed uint64, set string, copies int, stdout io.Writer) (*ociTree, error) {
	path := filepath.Join(tree, "manifest.json")
	t, err := readOCITree(path, true)
	if err != nil {
		return nil, err
	}
	images, err := generateSet(tree, t, p, seed, set, copies, stdout)
	if err != nil {
		return nil, err
	}
	t.withSet(set, ociSet{Profile: p.name, Seed: seed, Copies: copies}, images)
	if err := writeJSON(path, t); err != nil {
		return nil, err
	}
	return t, nil
}

// knownLayers indexes the layers a tree already holds by the key they were
// generated from.
func (t *ociTree) knownLayers() map[string]ociBlob {
	out := map[string]ociBlob{}
	for _, im := range t.Images {
		for _, p := range im.Platforms {
			for _, l := range p.Layers {
				if l.Key != "" {
					out[l.Key] = l
				}
			}
		}
	}
	return out
}

// ociGen writes one set of images into a tree.
type ociGen struct {
	tree  string
	seed  uint64
	known map[string]ociBlob

	written, skipped int
	writtenBytes     int64
	buf              []byte
}

// generateSet writes copies of every image of the profile into the tree as
// the repositories <set>/<name>-<c>, c from 1, tag v1, and returns them. The
// tree's existing manifest is only read, to find what is already on disk;
// the caller merges the result into it.
//
// Every byte is a function of (seed, repository, platform, layer index), so
// two copies, two cold rounds or two seeds never share a blob: a round's
// repository name is part of every key, and the config names its repository.
func generateSet(tree string, existing *ociTree, p *ociProfile, seed uint64, set string, copies int, stdout io.Writer) ([]ociImage, error) {
	if copies < 1 {
		return nil, fmt.Errorf("loadgen: %d copies: at least one is needed", copies)
	}
	if err := os.MkdirAll(filepath.Join(tree, "blobs", "sha256"), 0o755); err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if err := removeParts(tree); err != nil {
		return nil, err
	}
	g := &ociGen{tree: tree, seed: seed, known: existing.knownLayers(), buf: make([]byte, 1<<20)}
	var images []ociImage
	for c := 1; c <= copies; c++ {
		for _, pi := range p.Images {
			im, err := g.image(set, fmt.Sprintf("%s/%s-%d", set, pi.Name, c), pi)
			if err != nil {
				return nil, err
			}
			images = append(images, im)
		}
	}
	fmt.Fprintf(stdout, "generated %d layers (%s) for the %s set, %d already there\n",
		g.written, human(float64(g.writtenBytes)), set, g.skipped)
	return images, nil
}

// image writes one repository: its layers, configs and manifests, and the
// index when there is more than one platform.
func (g *ociGen) image(set, repo string, pi profileImage) (ociImage, error) {
	im := ociImage{Set: set, Repository: repo, Tag: ociTag}
	var entries []descriptor
	for _, pp := range pi.Platforms {
		plat := ociPlatform{Platform: pp.Platform}
		for i, size := range pp.Layers {
			l, err := g.layer(fmt.Sprintf("%d/%s/%s/layer/%d", g.seed, repo, pp.Platform, i), size)
			if err != nil {
				return ociImage{}, err
			}
			plat.Layers = append(plat.Layers, l)
		}
		cfg, err := imageConfig(repo, pp.Platform, pp.Config, plat.Layers)
		if err != nil {
			return ociImage{}, err
		}
		if plat.Config, err = g.document(cfg); err != nil {
			return ociImage{}, err
		}
		layers := make([]descriptor, 0, len(plat.Layers))
		for _, l := range plat.Layers {
			layers = append(layers, descriptor{MediaType: mediaOCILayer, Digest: l.Digest, Size: l.Size})
		}
		man, err := json.Marshal(imageManifest{
			SchemaVersion: 2, MediaType: mediaOCIManifest,
			Config: descriptor{MediaType: mediaOCIConfig, Digest: plat.Config.Digest, Size: plat.Config.Size},
			Layers: layers,
		})
		if err != nil {
			return ociImage{}, fmt.Errorf("loadgen: %w", err)
		}
		doc, err := g.document(man)
		if err != nil {
			return ociImage{}, err
		}
		plat.Digest, plat.Size = doc.Digest, doc.Size
		im.Platforms = append(im.Platforms, plat)
		goos, arch, variant, _ := parsePlatform(pp.Platform)
		entries = append(entries, descriptor{MediaType: mediaOCIManifest, Digest: doc.Digest, Size: doc.Size,
			Platform: &platformDoc{OS: goos, Architecture: arch, Variant: variant}})
	}
	if len(im.Platforms) == 1 {
		// One platform: the tag names the manifest itself, as a registry
		// serves a single-platform image.
		im.Digest, im.MediaType, im.Size = im.Platforms[0].Digest, mediaOCIManifest, im.Platforms[0].Size
		return im, nil
	}
	idx, err := json.Marshal(imageIndex{SchemaVersion: 2, MediaType: mediaOCIIndex, Manifests: entries})
	if err != nil {
		return ociImage{}, fmt.Errorf("loadgen: %w", err)
	}
	doc, err := g.document(idx)
	if err != nil {
		return ociImage{}, err
	}
	im.Digest, im.MediaType, im.Size = doc.Digest, mediaOCIIndex, doc.Size
	return im, nil
}

// removeParts deletes the temporary files an interrupted generation left
// under blobs/: a layer's .part can be well over a gigabyte, and nothing else
// would ever remove it. Only a generation writes there, and phases do not run
// at the same time on one tree.
func removeParts(tree string) error {
	for _, pattern := range []string{"*.part", filepath.Join("sha256", "*.part")} {
		parts, err := filepath.Glob(filepath.Join(tree, "blobs", pattern))
		if err != nil {
			return fmt.Errorf("loadgen: %w", err)
		}
		for _, p := range parts {
			if err := os.Remove(p); err != nil {
				return fmt.Errorf("loadgen: %w", err)
			}
		}
	}
	return nil
}

// blobPath is where a digest lives in the tree.
func blobPath(tree, digest string) string {
	return filepath.Join(tree, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
}

func (g *ociGen) has(digest string, size int64) bool {
	st, err := os.Stat(blobPath(g.tree, digest))
	return err == nil && st.Size() == size
}

// layer writes one layer of size random bytes derived from key, streamed
// through the hash into a temporary file and renamed to its digest: a layer
// never sits whole in memory, and an interrupted seed never leaves a short
// file under a digest. A layer the tree's manifest already names under the
// same key, whose file is there with the right size, is not written again —
// the content is a function of the key, so the right size is the right file,
// as for raw's tree.
func (g *ociGen) layer(key string, size int64) (ociBlob, error) {
	if b, ok := g.known[key]; ok && b.Size == size && g.has(b.Digest, size) {
		g.skipped++
		return b, nil
	}
	f, err := os.CreateTemp(filepath.Join(g.tree, "blobs"), ".layer-*.part")
	if err != nil {
		return ociBlob{}, fmt.Errorf("loadgen: %w", err)
	}
	tmp := f.Name()
	fail := func(err error) (ociBlob, error) {
		f.Close()
		os.Remove(tmp)
		return ociBlob{}, fmt.Errorf("loadgen: %w", err)
	}
	rnd := rand.New(rand.NewPCG(g.seed, pathSeed(key)))
	h := sha256.New()
	for remaining := size; remaining > 0; {
		n := min(int64(len(g.buf)), remaining)
		fillRandom(g.buf[:n], rnd)
		h.Write(g.buf[:n])
		if _, err := f.Write(g.buf[:n]); err != nil {
			return fail(err)
		}
		remaining -= n
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return ociBlob{}, fmt.Errorf("loadgen: %w", err)
	}
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil))
	if err := os.Rename(tmp, blobPath(g.tree, digest)); err != nil {
		os.Remove(tmp)
		return ociBlob{}, fmt.Errorf("loadgen: %w", err)
	}
	g.written++
	g.writtenBytes += size
	return ociBlob{Digest: digest, Size: size, Key: key}, nil
}

// document writes a config, a manifest or an index, which are built in
// memory: they are kilobytes, and their digest is known before they are
// written, so one already on disk is simply left there.
func (g *ociGen) document(b []byte) (ociBlob, error) {
	sum := sha256.Sum256(b)
	blob := ociBlob{Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: int64(len(b))}
	if g.has(blob.Digest, blob.Size) {
		return blob, nil
	}
	p := blobPath(g.tree, blob.Digest)
	tmp := p + ".part"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		os.Remove(tmp)
		return ociBlob{}, fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return ociBlob{}, fmt.Errorf("loadgen: %w", err)
	}
	return blob, nil
}

// The documents of the OCI image spec, with the fields a pull reads.
type descriptor struct {
	MediaType string       `json:"mediaType"`
	Digest    string       `json:"digest"`
	Size      int64        `json:"size"`
	Platform  *platformDoc `json:"platform,omitempty"`
}

type platformDoc struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
}

type imageManifest struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Config        descriptor   `json:"config"`
	Layers        []descriptor `json:"layers"`
}

type imageIndex struct {
	SchemaVersion int          `json:"schemaVersion"`
	MediaType     string       `json:"mediaType"`
	Manifests     []descriptor `json:"manifests"`
}

type configDoc struct {
	Architecture string `json:"architecture"`
	OS           string `json:"os"`
	Variant      string `json:"variant,omitempty"`
	Created      string `json:"created"`
	Config       struct {
		Env    []string          `json:"Env"`
		Cmd    []string          `json:"Cmd"`
		Labels map[string]string `json:"Labels"`
	} `json:"config"`
	RootFS struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
}

// benchCreated is every image's creation date, fixed so that two runs write
// the same bytes.
const benchCreated = "2026-09-25T00:00:00Z"

// padLabel is the label that brings a config to the profile's size.
const padLabel = "org.kissmirror.bench.pad"

// imageConfig is a valid OCI image config for the platform, with one diff_id
// per layer, padded with a label to exactly size bytes. The layers are not
// real archives, so a diff_id (the digest of the uncompressed tar) is taken
// to be the layer's own digest, as it would be for an uncompressed layer;
// nothing on the path of a pull checks it. A size smaller than the smallest
// valid config (a profile of tiny images) gives the smallest valid config.
func imageConfig(repo, platform string, size int64, layers []ociBlob) ([]byte, error) {
	var c configDoc
	c.OS, c.Architecture, c.Variant, _ = parsePlatform(platform)
	c.Created = benchCreated
	c.Config.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	c.Config.Cmd = []string{"/bin/sh"}
	c.Config.Labels = map[string]string{
		"org.kissmirror.bench.repository": repo,
		"org.kissmirror.bench.platform":   platform,
		padLabel:                          "",
	}
	c.RootFS.Type = "layers"
	for _, l := range layers {
		c.RootFS.DiffIDs = append(c.RootFS.DiffIDs, l.Digest)
	}
	b, err := json.Marshal(c)
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	if short := size - int64(len(b)); short > 0 {
		// ASCII letters encode as themselves, so the document grows by
		// exactly the length of the padding.
		c.Config.Labels[padLabel] = strings.Repeat("x", int(short))
		if b, err = json.Marshal(c); err != nil {
			return nil, fmt.Errorf("loadgen: %w", err)
		}
	}
	return b, nil
}
```

`test/bench/loadgen/profiles/oci-small.json`:

```json
{
  "v": 1,
  "images": [
    {
      "name": "alpine",
      "source": "docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 612,
          "layers": [
            3630321
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 628,
          "layers": [
            4092319
          ]
        }
      ]
    },
    {
      "name": "nginx",
      "source": "docker.io/library/nginx:1.27@sha256:6784fb0834aa7dbbe12e3d7471e69c290df3e6ba810dc38b34ae33d3c1c05f7d, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 8584,
          "layers": [
            28230129,
            44151007,
            628,
            956,
            405,
            1211,
            1399
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 8599,
          "layers": [
            28077675,
            40754280,
            628,
            955,
            404,
            1210,
            1398
          ]
        }
      ]
    },
    {
      "name": "python-slim",
      "source": "docker.io/library/python:3.12-slim@sha256:2f17fc044b579bab302c2e8054d3a686e2cb9a83de48e70534b94cd8ebbe06a9, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 5652,
          "layers": [
            29830418,
            1294121,
            12116303,
            249
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 5679,
          "layers": [
            30189691,
            1275313,
            12052713,
            249
          ]
        }
      ]
    }
  ]
}
```

`test/bench/loadgen/profiles/oci.json`:

```json
{
  "v": 1,
  "images": [
    {
      "name": "alpine",
      "source": "docker.io/library/alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 612,
          "layers": [
            3630321
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 628,
          "layers": [
            4092319
          ]
        }
      ]
    },
    {
      "name": "nginx",
      "source": "docker.io/library/nginx:1.27@sha256:6784fb0834aa7dbbe12e3d7471e69c290df3e6ba810dc38b34ae33d3c1c05f7d, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 8584,
          "layers": [
            28230129,
            44151007,
            628,
            956,
            405,
            1211,
            1399
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 8599,
          "layers": [
            28077675,
            40754280,
            628,
            955,
            404,
            1210,
            1398
          ]
        }
      ]
    },
    {
      "name": "python-slim",
      "source": "docker.io/library/python:3.12-slim@sha256:2f17fc044b579bab302c2e8054d3a686e2cb9a83de48e70534b94cd8ebbe06a9, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 5652,
          "layers": [
            29830418,
            1294121,
            12116303,
            249
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 5679,
          "layers": [
            30189691,
            1275313,
            12052713,
            249
          ]
        }
      ]
    },
    {
      "name": "node",
      "source": "docker.io/library/node:22@sha256:363e1587494626837fa7f9a23bdb453d13b0ff3c67c705c2805cfc69c2d2fad7, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 6699,
          "layers": [
            48503440,
            24056077,
            64424271,
            211707818,
            3321,
            58456192,
            1250673,
            449
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 6715,
          "layers": [
            48389910,
            23627721,
            64500108,
            203421216,
            3324,
            58585004,
            1250678,
            449
          ]
        }
      ]
    },
    {
      "name": "cuda-runtime",
      "source": "docker.io/nvidia/cuda:12.4.1-runtime-ubuntu22.04@sha256:517da2300c184c9999ec203c2665244bdebd3578d12fcc7065e83667932643d9, recorded 2026-09-25",
      "platforms": [
        {
          "platform": "linux/amd64",
          "config": 13939,
          "layers": [
            29533419,
            4623694,
            57593640,
            185,
            6886,
            1374295401,
            64047,
            1684,
            1523
          ]
        },
        {
          "platform": "linux/arm64",
          "config": 13746,
          "layers": [
            27359551,
            4574770,
            381409,
            187,
            6886,
            1373445836,
            63756,
            1684,
            1523
          ]
        }
      ]
    }
  ]
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: no gofmt output, vet clean, `ok` (the existing raw tests pass unchanged).

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/oci_profile_test.go test/bench/loadgen/oci_profile.go test/bench/loadgen/profiles/oci-small.json test/bench/loadgen/profiles/oci.json
git commit -F - <<'EOF'
feat(bench): the oci scenario's profile and generator: the recorded shapes of five real images (and the first three as the small profile), embedded in the binary; deterministic layers, configs, manifests and indexes into blobs/sha256, streamed and skipped when on disk; the tree manifest (v 2, oci) with warm copies and cold rounds that share no digest

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 2: The seed registry

**Files:**
- Create: `test/bench/loadgen/oci_registry_test.go`
- Create: `test/bench/loadgen/oci_registry.go`

**Interfaces:**
- Consumes: Task 1's `ociTree`, `ociImage`, `blobPath`, media type constants.
- Produces: `newSeedRegistry(tree string, t *ociTree) *seedRegistry` (an `http.Handler`), `(*seedRegistry).snapshot() map[string]int`, `(*seedRegistry).bytesSent() int64`, `countKey(method, path string) string`, `countsPath` (`/_seed/counts`), `serveRegistry(h http.Handler, listen string) (*http.Server, string, error)`, `registryError`.

The distribution API's pull side over the tree (spec §4): `/v2/`, manifests by tag or digest, blobs from disk with Range, membership checks, registry error bodies, and a count of every answered request.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/oci_registry_test.go`:

```go
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// tinyRegistry generates the tiny profile's warm set and serves it.
func tinyRegistry(t *testing.T) (*ociTree, *seedRegistry, string, string) {
	t.Helper()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	tr, err := writeSet(tree, mustProfile(t, tinyProfile(t, dir)), 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reg := newSeedRegistry(tree, tr)
	srv, addr, err := serveRegistry(reg, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return tr, reg, "http://" + addr, tree
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

func ask(t *testing.T, method, url string, header map[string]string) answer {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return answer{resp.StatusCode, resp.Header, body}
}

// errorCode is the first code of a registry error document.
func errorCode(t *testing.T, body []byte) string {
	t.Helper()
	var doc struct {
		Errors []struct{ Code string } `json:"errors"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Errors) == 0 {
		t.Fatalf("not a registry error document: %q (%v)", body, err)
	}
	return doc.Errors[0].Code
}

// TestTheRegistryServesManifests: the probe, a tag and a digest, by GET and
// HEAD, with the media type, the digest and the length a client reads; an
// unknown tag, an unknown repository and a method other than a pull.
func TestTheRegistryServesManifests(t *testing.T) {
	tr, _, base, tree := tinyRegistry(t)
	duo := tr.Images[1]

	probe := ask(t, http.MethodGet, base+"/v2/", nil)
	if probe.status != 200 || probe.header.Get("Docker-Distribution-API-Version") != "registry/2.0" || strings.TrimSpace(string(probe.body)) != "{}" {
		t.Errorf("/v2/ answered %d %q %v", probe.status, probe.body, probe.header)
	}

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		a := ask(t, method, base+"/v2/"+duo.Repository+"/manifests/v1", nil)
		if a.status != 200 || a.header.Get("Content-Type") != mediaOCIIndex ||
			a.header.Get("Docker-Content-Digest") != duo.Digest || a.header.Get("Content-Length") != itoa(duo.Size) {
			t.Errorf("%s by tag: %d %v", method, a.status, a.header)
		}
		if method == http.MethodGet && string(a.body) != string(readBlob(t, tree, duo.Digest)) {
			t.Error("GET by tag did not send the index")
		}
		if method == http.MethodHead && len(a.body) != 0 {
			t.Error("HEAD sent a body")
		}
	}
	arm := duo.Platforms[1]
	a := ask(t, http.MethodGet, base+"/v2/"+duo.Repository+"/manifests/"+arm.Digest, nil)
	if a.status != 200 || a.header.Get("Content-Type") != mediaOCIManifest || digestOf(a.body) != arm.Digest {
		t.Errorf("GET by digest: %d %v", a.status, a.header)
	}
	solo := tr.Images[0]
	a = ask(t, http.MethodGet, base+"/v2/"+solo.Repository+"/manifests/v1", nil)
	if a.status != 200 || a.header.Get("Content-Type") != mediaOCIManifest || digestOf(a.body) != solo.Digest {
		t.Errorf("a single-platform tag: %d %v", a.status, a.header)
	}

	for _, path := range []string{
		"/v2/" + duo.Repository + "/manifests/v2",
		"/v2/nobody/here/manifests/v1",
		// The index exists, in another repository.
		"/v2/" + solo.Repository + "/manifests/" + duo.Digest,
	} {
		a := ask(t, http.MethodGet, base+path, nil)
		if a.status != 404 || errorCode(t, a.body) != "MANIFEST_UNKNOWN" {
			t.Errorf("%s: %d %q", path, a.status, a.body)
		}
	}
	a = ask(t, http.MethodPut, base+"/v2/"+duo.Repository+"/manifests/v1", nil)
	if a.status != 405 || a.header.Get("Allow") != "GET, HEAD" {
		t.Errorf("PUT: %d %v", a.status, a.header)
	}
}

// TestTheRegistryServesBlobs: a blob whole, by HEAD and by Range, with its
// digest; a blob of another repository is 404 BLOB_UNKNOWN (membership), and
// so is one nobody has.
func TestTheRegistryServesBlobs(t *testing.T) {
	tr, _, base, tree := tinyRegistry(t)
	solo, duo := tr.Images[0], tr.Images[1]
	layer := solo.Platforms[0].Layers[1]
	url := base + "/v2/" + solo.Repository + "/blobs/" + layer.Digest

	a := ask(t, http.MethodGet, url, nil)
	if a.status != 200 || a.header.Get("Docker-Content-Digest") != layer.Digest || string(a.body) != string(readBlob(t, tree, layer.Digest)) {
		t.Errorf("GET blob: %d %v, %d bytes", a.status, a.header, len(a.body))
	}
	a = ask(t, http.MethodHead, url, nil)
	if a.status != 200 || a.header.Get("Content-Length") != itoa(layer.Size) || len(a.body) != 0 {
		t.Errorf("HEAD blob: %d %v", a.status, a.header)
	}
	a = ask(t, http.MethodGet, url, map[string]string{"Range": "bytes=10-19"})
	if a.status != http.StatusPartialContent || string(a.body) != string(readBlob(t, tree, layer.Digest)[10:20]) {
		t.Errorf("Range: %d, %d bytes", a.status, len(a.body))
	}

	for _, path := range []string{
		"/v2/" + solo.Repository + "/blobs/" + duo.Platforms[0].Layers[0].Digest,
		"/v2/" + solo.Repository + "/blobs/sha256:" + strings.Repeat("0", 64),
		"/v2/nobody/blobs/" + layer.Digest,
	} {
		a := ask(t, http.MethodGet, base+path, nil)
		if a.status != 404 || errorCode(t, a.body) != "BLOB_UNKNOWN" {
			t.Errorf("%s: %d %q", path, a.status, a.body)
		}
	}
}

// TestTheRegistryCounts: every answered request is counted by method and
// path, 404s included and the counts endpoint excluded, and the bytes it
// sent are the bodies it answered.
func TestTheRegistryCounts(t *testing.T) {
	tr, reg, base, _ := tinyRegistry(t)
	duo := tr.Images[1]
	tag := "/v2/" + duo.Repository + "/manifests/v1"
	layer := duo.Platforms[0].Layers[0]
	blob := "/v2/" + duo.Repository + "/blobs/" + layer.Digest
	ask(t, http.MethodHead, base+tag, nil)
	ask(t, http.MethodHead, base+tag, nil)
	ask(t, http.MethodGet, base+tag, nil)
	ask(t, http.MethodGet, base+blob, nil)
	ask(t, http.MethodGet, base+"/v2/nobody/manifests/v1", nil)

	a := ask(t, http.MethodGet, base+countsPath, nil)
	var counts map[string]int
	if err := json.Unmarshal(a.body, &counts); err != nil {
		t.Fatalf("%s: %q: %v", countsPath, a.body, err)
	}
	want := map[string]int{
		"HEAD " + tag: 2, "GET " + tag: 1, "GET " + blob: 1, "GET /v2/nobody/manifests/v1": 1,
	}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("%s counted %d times, want %d", k, counts[k], v)
		}
	}
	if len(counts) != len(want) {
		t.Errorf("counts %v, want exactly %v", counts, want)
	}
	if got := reg.bytesSent(); got < duo.Size+layer.Size {
		t.Errorf("the registry says it sent %d bytes, and it sent at least %d", got, duo.Size+layer.Size)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — `undefined: newSeedRegistry`.

- [ ] **Step 3: Write the code**

`test/bench/loadgen/oci_registry.go`:

```go
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// seedRegistry is the oci scenario's upstream (bench OCI spec §4): the pull
// side of the distribution API over a generated tree, and nothing else — no
// authentication, no redirects to a CDN, no rate-limit headers. Those are
// the real registries' business and the OCI live tier covers them; what a
// bench needs from its upstream is to be fast, to be exact about what it was
// asked, and to serve gigabytes from disk.
//
// It is the e2e fixture's registry in spirit but not in code: that one keeps
// every blob in memory and depends on `testing`, and this one's blobs are
// files of up to a gigabyte and a half.
type seedRegistry struct {
	tree  string
	repos map[string]*registryRepo

	mu     sync.Mutex
	counts map[string]int
	sent   atomic.Int64
}

// registryRepo is what one repository holds. Membership is checked on
// every request, as a real registry does: a blob that exists in the tree but
// belongs to another repository is 404, so that a mirror that asked the
// wrong repository for it fails the bench instead of scoring a lucky hit.
type registryRepo struct {
	tags      map[string]string // tag -> the digest it names
	manifests map[string]string // digest -> media type, indexes and platform manifests
	blobs     map[string]bool   // configs and layers
}

// newSeedRegistry indexes every image of the tree, warm and cold alike.
func newSeedRegistry(tree string, t *ociTree) *seedRegistry {
	r := &seedRegistry{tree: tree, repos: map[string]*registryRepo{}, counts: map[string]int{}}
	for _, im := range t.Images {
		repo := r.repos[im.Repository]
		if repo == nil {
			repo = &registryRepo{tags: map[string]string{}, manifests: map[string]string{}, blobs: map[string]bool{}}
			r.repos[im.Repository] = repo
		}
		repo.tags[im.Tag] = im.Digest
		repo.manifests[im.Digest] = im.MediaType
		for _, p := range im.Platforms {
			repo.manifests[p.Digest] = mediaOCIManifest
			for _, b := range p.blobs() {
				repo.blobs[b.Digest] = true
			}
		}
	}
	return r
}

// countsPath is where the request counts are published. It is outside /v2/
// so that nothing a registry client asks can collide with it, and it is not
// itself counted.
const countsPath = "/_seed/counts"

// countKey is how a request is counted: its method and its path, which for a
// blob or a manifest by digest names exactly one object.
func countKey(method, path string) string { return method + " " + path }

// snapshot returns the counts as they stand.
func (r *seedRegistry) snapshot() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return maps.Clone(r.counts)
}

// bytesSent is the number of body bytes the registry has written.
func (r *seedRegistry) bytesSent() int64 { return r.sent.Load() }

func (r *seedRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == countsPath {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(r.snapshot())
		return
	}
	r.mu.Lock()
	r.counts[countKey(req.Method, req.URL.Path)]++
	r.mu.Unlock()
	w = countingWriter{ResponseWriter: w, n: &r.sent}

	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		registryError(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "the seed registry serves pulls only", nil)
		return
	}
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if req.URL.Path == "/v2/" || req.URL.Path == "/v2" {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "3")
		w.WriteHeader(http.StatusOK)
		if req.Method == http.MethodGet {
			_, _ = io.WriteString(w, "{}\n")
		}
		return
	}
	rest, ok := strings.CutPrefix(req.URL.Path, "/v2/")
	if !ok {
		http.NotFound(w, req)
		return
	}
	name, kind, ref := splitRoute(rest)
	repo := r.repos[name]
	switch kind {
	case "manifests":
		digest := ref
		if repo != nil {
			if d, ok := repo.tags[ref]; ok {
				digest = d
			}
		}
		var mediaType string
		if repo != nil {
			mediaType = repo.manifests[digest]
		}
		if mediaType == "" {
			registryError(w, http.StatusNotFound, "MANIFEST_UNKNOWN", "manifest unknown", map[string]string{"name": name, "reference": ref})
			return
		}
		r.send(w, req, digest, mediaType)
	case "blobs":
		if repo == nil || !repo.blobs[ref] {
			registryError(w, http.StatusNotFound, "BLOB_UNKNOWN", "blob unknown to registry", map[string]string{"name": name, "digest": ref})
			return
		}
		r.send(w, req, ref, "application/octet-stream")
	default:
		registryError(w, http.StatusNotFound, "NAME_UNKNOWN", "not a pull path of the distribution API", map[string]string{"path": req.URL.Path})
	}
}

// send answers one object from its file with http.ServeContent, so that HEAD
// and Range behave as a registry's do, and on Linux the bytes leave through
// sendfile: the upstream must not be what the cold phase measures.
func (r *seedRegistry) send(w http.ResponseWriter, req *http.Request, digest, mediaType string) {
	f, err := os.Open(blobPath(r.tree, digest))
	if err != nil {
		// The tree's manifest names it and the file is not there: the tree
		// is damaged, and a 404 would pass for a routing mistake.
		registryError(w, http.StatusInternalServerError, "UNKNOWN", "the tree is missing "+digest, nil)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("ETag", `"`+digest+`"`)
	http.ServeContent(w, req, "", time.Time{}, f)
}

// splitRoute cuts "<name>/manifests/<ref>" and "<name>/blobs/<digest>" at the
// last marker, since a name may itself hold a segment called "blobs".
func splitRoute(rest string) (name, kind, ref string) {
	for _, marker := range []string{"/manifests/", "/blobs/"} {
		if i := strings.LastIndex(rest, marker); i > 0 && i+len(marker) < len(rest) {
			return rest[:i], strings.Trim(marker, "/"), rest[i+len(marker):]
		}
	}
	return "", "", ""
}

// registryError is the error document of the distribution spec.
func registryError(w http.ResponseWriter, status int, code, message string, detail any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]any{{
		"code": code, "message": message, "detail": detail,
	}}})
}

// countingWriter counts the body bytes of an answer. It keeps io.ReaderFrom,
// which is how http.ServeContent's copy reaches the connection's sendfile: a
// wrapper without it would move every byte through user space.
type countingWriter struct {
	http.ResponseWriter
	n *atomic.Int64
}

func (c countingWriter) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func (c countingWriter) ReadFrom(src io.Reader) (int64, error) {
	if rf, ok := c.ResponseWriter.(io.ReaderFrom); ok {
		n, err := rf.ReadFrom(src)
		c.n.Add(n)
		return n, err
	}
	// Only the Writer: a ResponseWriter without ReadFrom must not send the
	// copy back here.
	n, err := io.Copy(struct{ io.Writer }{c.ResponseWriter}, src)
	c.n.Add(n)
	return n, err
}

// serveRegistry runs the registry on listen until the server is closed.
func serveRegistry(h http.Handler, listen string) (*http.Server, string, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, "", fmt.Errorf("loadgen: listen %s: %w", listen, err)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 30 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "loadgen: registry:", err)
		}
	}()
	return srv, ln.Addr().String(), nil
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: clean, `ok`.

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/oci_registry_test.go test/bench/loadgen/oci_registry.go
git commit -F - <<'EOF'
feat(bench): the seed registry: the distribution API's pull side over the generated tree, from disk through http.ServeContent (HEAD, Range, sendfile), with Docker-Content-Digest and the registry's error bodies, membership per repository (another repository's blob is 404), every request counted by method and path and published on /_seed/counts, the bytes it sent

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 3: One pull, as a runtime does it

**Files:**
- Create: `test/bench/loadgen/oci_pull_test.go`
- Create: `test/bench/loadgen/oci_pull.go`

**Interfaces:**
- Consumes: Task 1's tree types; Task 2's registry (in the tests).
- Produces: `pullOptions`, `newPuller(o pullOptions) *puller`, `(*puller).pull(ctx context.Context, im *ociImage, platform string, obs func(fetch)) error`, `(*puller).close()`, `fetch` (one request's class, bytes, time, error), `ociURL(mirror, prefix, repository, kind, ref string) string`, `checkOCIMirror(mirror string) error`, `maxLayerDownloads` (3).

Spec §5.4: the tag with dockerd's Accept list, the platform's manifest, the config, layers three at a time on a client of three connections; lengths always checked, digests for manifests always and for blobs on request; a 404 or 502 on the tag names both causes (not seeded, or wrong `--mirror`/`--prefix`).

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/oci_pull_test.go`:

```go
package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testPuller(t *testing.T, mirror, prefix string, verify bool) *puller {
	t.Helper()
	p := newPuller(pullOptions{Mirror: mirror, Prefix: prefix, Timeout: 30 * time.Second, VerifyBlobs: verify})
	t.Cleanup(p.close)
	return p
}

// TestAPullAsARuntimeDoesIt: against the registry directly, a pull of an
// index asks the tag with the full Accept list, then the platform's manifest,
// then the config, then every layer, and each is reported once with its class
// and its length; a single-platform image skips the second manifest.
func TestAPullAsARuntimeDoesIt(t *testing.T) {
	tr, reg, _, _ := tinyRegistry(t)
	var accepts []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/manifests/") {
			mu.Lock()
			accepts = append(accepts, r.Header.Get("Accept"))
			mu.Unlock()
		}
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	duo := &tr.Images[1]
	var got []fetch
	p := testPuller(t, srv.URL, "", true)
	if err := p.pull(context.Background(), duo, "linux/arm64", func(f fetch) { got = append(got, f) }); err != nil {
		t.Fatal(err)
	}
	arm := duo.Platforms[1]
	if len(got) != 2+1+len(arm.Layers) {
		t.Fatalf("%d requests for an index, a manifest, a config and %d layers: %+v", len(got), len(arm.Layers), got)
	}
	if got[0].Class != classManifest || got[0].Digest != duo.Digest || got[1].Class != classManifest || got[1].Digest != arm.Digest {
		t.Errorf("the pull did not start with the tag and the platform's manifest: %+v", got[:2])
	}
	if got[2].Class != classBlob || got[2].Digest != arm.Config.Digest || got[2].N != arm.Config.Size {
		t.Errorf("the third request is not the config: %+v", got[2])
	}
	layers := map[string]bool{}
	for _, f := range got[3:] {
		if f.Class != classBlob || f.Err != nil || f.Elapsed <= 0 {
			t.Errorf("layer fetch %+v", f)
		}
		layers[f.Digest] = true
	}
	for _, l := range arm.Layers {
		if !layers[l.Digest] {
			t.Errorf("layer %s was never fetched", l.Digest)
		}
	}
	for _, a := range accepts {
		for _, want := range []string{mediaOCIIndex, mediaOCIManifest, "manifest.list.v2+json", "distribution.manifest.v2+json"} {
			if !strings.Contains(a, want) {
				t.Errorf("Accept %q does not hold %s", a, want)
			}
		}
	}

	got = nil
	if err := p.pull(context.Background(), &tr.Images[0], "linux/amd64", func(f fetch) { got = append(got, f) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1+1+3 || got[1].Class != classBlob {
		t.Errorf("a single-platform image is one manifest, a config and three layers: %+v", got)
	}
	if err := p.pull(context.Background(), &tr.Images[0], "linux/arm64", nil); err == nil {
		t.Error("a platform the image does not have was pulled")
	}
}

// TestAPullThroughAPrefix: with a prefix the paths are /v2/<prefix>/<repo>,
// without one /v2/<repo>, which is the mirror's default repo.
func TestAPullThroughAPrefix(t *testing.T) {
	tr, reg, _, _ := tinyRegistry(t)
	var paths []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		r.URL.Path = strings.Replace(r.URL.Path, "/v2/bench-oci/", "/v2/", 1)
		reg.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	if err := testPuller(t, srv.URL+"/", "bench-oci", false).pull(context.Background(), &tr.Images[0], "linux/amd64", nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range paths {
		if !strings.HasPrefix(p, "/v2/bench-oci/warm/solo-1/") {
			t.Errorf("%s is not under the prefix", p)
		}
	}
	if got := ociURL("http://m:8080/", "", "warm/solo-1", "blobs", "sha256:ab"); got != "http://m:8080/v2/warm/solo-1/blobs/sha256:ab" {
		t.Errorf("no prefix: %s", got)
	}
}

// TestLayersThreeAtATime: a counting handler that holds every layer a moment
// sees three layers in flight and never four.
func TestLayersThreeAtATime(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "wide.json")
	body := `{"v": 1, "images": [{"name": "wide", "source": "test", "platforms": [
	  {"platform": "linux/amd64", "config": 800, "layers": [100, 200, 300, 400, 500, 600, 700]}]}]}`
	if err := os.WriteFile(prof, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(dir, "tree")
	tr, err := writeSet(tree, mustProfile(t, prof), 1, warmSet, 1, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reg := newSeedRegistry(tree, tr)
	config := tr.Images[0].Platforms[0].Config.Digest
	var mu sync.Mutex
	inFlight, most := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		layer := strings.Contains(r.URL.Path, "/blobs/") && !strings.HasSuffix(r.URL.Path, config)
		if layer {
			mu.Lock()
			inFlight++
			most = max(most, inFlight)
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
		}
		reg.ServeHTTP(w, r)
		if layer {
			mu.Lock()
			inFlight--
			mu.Unlock()
		}
	}))
	t.Cleanup(srv.Close)
	if err := testPuller(t, srv.URL, "", true).pull(context.Background(), &tr.Images[0], "linux/amd64", nil); err != nil {
		t.Fatal(err)
	}
	if most != maxLayerDownloads {
		t.Errorf("at most %d layers were in flight, want %d", most, maxLayerDownloads)
	}
}

// TestAPullChecksWhatItIsServed: a body of the right length and the wrong
// bytes fails a verified pull and passes an unverified one (the warm run
// checks lengths only); a short body and a manifest of the wrong bytes fail
// either way, and a failed layer is one failure.
func TestAPullChecksWhatItIsServed(t *testing.T) {
	tr, reg, _, _ := tinyRegistry(t)
	solo := &tr.Images[0]
	victim := solo.Platforms[0].Layers[1].Digest
	var mode atomic.Value
	mode.Store("flip")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := mode.Load().(string)
		switch {
		case m == "flip" && strings.HasSuffix(r.URL.Path, victim):
			w.Write(make([]byte, solo.Platforms[0].Layers[1].Size))
		case m == "short" && strings.HasSuffix(r.URL.Path, victim):
			w.Write([]byte("short"))
		case m == "manifest" && strings.Contains(r.URL.Path, "/manifests/"):
			w.Write(make([]byte, solo.Size))
		default:
			reg.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	var errs int
	count := func(f fetch) {
		if f.Err != nil {
			errs++
		}
	}
	if err := testPuller(t, srv.URL, "", true).pull(context.Background(), solo, "linux/amd64", count); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("a verified pull of wrong bytes: %v", err)
	}
	if errs != 1 {
		t.Errorf("%d fetches failed, want the one bad layer", errs)
	}
	if err := testPuller(t, srv.URL, "", false).pull(context.Background(), solo, "linux/amd64", nil); err != nil {
		t.Errorf("an unverified pull checks lengths only: %v", err)
	}
	mode.Store("short")
	if err := testPuller(t, srv.URL, "", false).pull(context.Background(), solo, "linux/amd64", nil); err == nil || !strings.Contains(err.Error(), "bytes, want") {
		t.Errorf("a short layer: %v", err)
	}
	mode.Store("manifest")
	if err := testPuller(t, srv.URL, "", false).pull(context.Background(), solo, "linux/amd64", nil); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("a manifest of the wrong bytes: %v", err)
	}
}

// TestARoutingMistakeIsNamed: a tag answered 404 or 502 is what an unseeded
// cache answers and also what a wrong --prefix or a repo URL in --mirror
// gets; the error names both. A --mirror with a path is refused up front.
func TestARoutingMistakeIsNamed(t *testing.T) {
	tr, _, _, _ := tinyRegistry(t)
	for _, status := range []int{http.StatusNotFound, http.StatusBadGateway} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", status)
		}))
		err := testPuller(t, srv.URL, "nope", false).pull(context.Background(), &tr.Images[0], "linux/amd64", nil)
		if !errors.Is(err, errRouting) || !strings.Contains(err.Error(), "seed the cache first") || !strings.Contains(err.Error(), "--prefix") {
			t.Errorf("status %d: %v", status, err)
		}
		// Seed and cold expect the mirror to fetch the image: their first
		// reading is the upstream, not an unseeded cache.
		p := newPuller(pullOptions{Mirror: srv.URL, Timeout: 30 * time.Second, MissHint: hintUpstream})
		err = p.pull(context.Background(), &tr.Images[0], "linux/amd64", nil)
		p.close()
		srv.Close()
		if !errors.Is(err, errRouting) || strings.Contains(err.Error(), "seed the cache first") || !strings.Contains(err.Error(), "seed registry") {
			t.Errorf("status %d with the upstream hint: %v", status, err)
		}
	}
	for _, ok := range []string{"http://host:8080", "http://host:8080/", "https://10.0.0.1:8443"} {
		if err := checkOCIMirror(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://host:8080/bench/", "http://host:8080/v2/", "host:8080", ""} {
		if err := checkOCIMirror(bad); err == nil {
			t.Errorf("%q was accepted as a mirror's base URL", bad)
		}
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — `undefined: newPuller`.

- [ ] **Step 3: Write the code**

`test/bench/loadgen/oci_pull.go`:

```go
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// One pull, as a container runtime does it (bench OCI spec §5.4): the tag
// with the Accept list dockerd sends, the platform's manifest when the tag
// names an index, then the config and the layers, three at a time. All three
// phases pull this way — seed to fill, cold to storm, run to measure — so
// that what is measured is what a runner's `docker pull` asks of the mirror,
// minus the unpacking, which would dominate the figure and is not the
// mirror's.

// The classes of the oci format's requests, which are the rows of its
// report: every request for a tag, an index or a manifest is a manifest; every
// config and layer is a blob.
const (
	classManifest = "manifest"
	classBlob     = "blob"
)

// ociAccept is what dockerd accepts for a manifest: the OCI index and
// manifest, the Docker manifest list and the Docker manifest v2. dockerd
// sends them as four header lines; they are one comma-separated line here,
// which HTTP defines as the same header and which a server reading only the
// first line of a repeated header cannot misread.
var ociAccept = strings.Join([]string{
	mediaOCIIndex,
	mediaOCIManifest,
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}, ", ")

// maxLayerDownloads is dockerd's default max-concurrent-downloads, and the
// number of connections a puller keeps, so that the three parallel layer
// downloads never queue behind each other.
const maxLayerDownloads = 3

// manifestLimit bounds how much of a manifest is read: a registry's own
// limit is 4 MiB, and a body longer than the tree says is a failure anyway.
const manifestLimit = 4 << 20

// pullOptions says where and how a puller pulls.
type pullOptions struct {
	// Mirror is the mirror's base URL, the scheme and host a runtime is
	// given, without /v2.
	Mirror string
	// Prefix is the repo's segment in the path (OCI spec §4.1), empty for
	// the mirror's default OCI repo: /v2/<prefix>/<repository>/...
	Prefix string
	// Timeout is the deadline of one request.
	Timeout time.Duration
	// VerifyBlobs hashes every config and layer and compares the digest.
	// Manifests and indexes are always hashed; blobs are hashed by seed and
	// cold, and not by the warm run, where hashing every byte on the client
	// would make the client the bottleneck of a throughput figure — the
	// mirror verifies digests on fill (OCI spec §6.2).
	VerifyBlobs bool
	Insecure    bool
	// MissHint is the first reading of a tag answered 404 or 502
	// (errRouting); empty is hintSeedFirst, the warm run's.
	MissHint string
}

// fetch is one request of a pull, as the phases account for it. N is the
// number of body bytes read, which a failed request reports too: a transfer
// the run's deadline cut has carried real bytes.
type fetch struct {
	Class   string
	Digest  string
	Elapsed time.Duration
	N       int64
	Cache   string
	Status  int
	Err     error
}

// errRouting marks a pull whose very first request, the tag, was answered
// 404 or 502. That has two readings, and the advice must name both, or a
// routing mistake sends someone to seed gigabytes again: the image is not
// there to be had (MissHint, which depends on the phase), or the request never
// reached the bench repo — the raw habit of a repo URL in --mirror, or a
// wrong --prefix, which is this error's text.
var errRouting = errors.New("the request did not reach the bench repo: " +
	"--mirror is the mirror's base URL (not …/bench/) and --prefix is the repo's segment, empty for the default oci repo")

// The first reading of errRouting, per phase. In run the cache should hold
// the image, so a miss means it was never seeded; in seed and cold the mirror
// is meant to fetch the image, so a miss means it could not.
const (
	hintSeedFirst = "the mirror has no such image (seed the cache first)"
	hintUpstream  = "the mirror could not fetch it from the seed registry (is the bench repo's upstream this registry?)"
)

// checkOCIMirror refuses a --mirror with a path: the distribution API is at
// /v2/ on the mirror's root, and the repo is chosen by --prefix, not by a
// repo URL as for raw.
func checkOCIMirror(mirror string) error {
	u, err := url.Parse(mirror)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("loadgen: --mirror %q is not a URL such as http://host:8080", mirror)
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("loadgen: --mirror %q has a path: for images it is the mirror's base URL, such as %s://%s, "+
			"and the repo is chosen by --prefix (empty for the default oci repo)", mirror, u.Scheme, u.Host)
	}
	return nil
}

// puller pulls images for one client: one keep-alive HTTP client of three
// connections, and one read buffer per parallel download, reused from pull
// to pull so that a loop of pulls allocates nothing per byte.
type puller struct {
	o      pullOptions
	client *http.Client
	bufs   [maxLayerDownloads][]byte
	hashes [maxLayerDownloads]hash.Hash
}

func newPuller(o pullOptions) *puller {
	p := &puller{o: o, client: newClient(o.Insecure, maxLayerDownloads)}
	for i := range p.bufs {
		p.bufs[i] = make([]byte, 1<<20)
		p.hashes[i] = sha256.New()
	}
	return p
}

func (p *puller) close() { p.client.CloseIdleConnections() }

// ociURL is the URL of a manifest or blob of repository through the mirror.
func ociURL(mirror, prefix, repository, kind, ref string) string {
	u := strings.TrimSuffix(mirror, "/") + "/v2/"
	if prefix = strings.Trim(prefix, "/"); prefix != "" {
		u += prefix + "/"
	}
	return u + repository + "/" + kind + "/" + ref
}

// pull fetches one platform of an image, checking every body against the
// tree: its length always, its digest for the tag's document and the
// platform's manifest always and for blobs when VerifyBlobs. obs, when not
// nil, is told about every request as it ends, from one goroutine at a time.
// pull returns the first failure; after it, no new layer is started, and the
// downloads already running finish and are reported, so that one bad blob is
// one error and not three.
func (p *puller) pull(ctx context.Context, im *ociImage, platform string, obs func(fetch)) error {
	var plat *ociPlatform
	for i := range im.Platforms {
		if im.Platforms[i].Platform == platform {
			plat = &im.Platforms[i]
		}
	}
	if plat == nil {
		return fmt.Errorf("loadgen: %s:%s has no %s", im.Repository, im.Tag, platform)
	}
	var mu sync.Mutex
	report := func(f fetch) error {
		if obs != nil {
			mu.Lock()
			obs(f)
			mu.Unlock()
		}
		return f.Err
	}

	tag := ociURL(p.o.Mirror, p.o.Prefix, im.Repository, "manifests", im.Tag)
	tagFetch := p.get(ctx, 0, classManifest, tag, im.Digest, im.Size, true)
	if tagFetch.Status == http.StatusNotFound || tagFetch.Status == http.StatusBadGateway {
		hint := p.o.MissHint
		if hint == "" {
			hint = hintSeedFirst
		}
		tagFetch.Err = fmt.Errorf("%w: %s, or %w", tagFetch.Err, hint, errRouting)
	}
	if err := report(tagFetch); err != nil {
		return err
	}
	if im.indexed() {
		u := ociURL(p.o.Mirror, p.o.Prefix, im.Repository, "manifests", plat.Digest)
		if err := report(p.get(ctx, 0, classManifest, u, plat.Digest, plat.Size, true)); err != nil {
			return err
		}
	}
	blobURL := func(b ociBlob) string { return ociURL(p.o.Mirror, p.o.Prefix, im.Repository, "blobs", b.Digest) }
	if err := report(p.get(ctx, 0, classBlob, blobURL(plat.Config), plat.Config.Digest, plat.Config.Size, p.o.VerifyBlobs)); err != nil {
		return err
	}

	var (
		wg     sync.WaitGroup
		first  error
		failed bool
		work   = make(chan ociBlob)
	)
	for slot := range min(maxLayerDownloads, len(plat.Layers)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for l := range work {
				if err := report(p.get(ctx, slot, classBlob, blobURL(l), l.Digest, l.Size, p.o.VerifyBlobs)); err != nil {
					mu.Lock()
					if !failed {
						failed, first = true, err
					}
					mu.Unlock()
				}
			}
		}()
	}
	for _, l := range plat.Layers {
		mu.Lock()
		stop := failed
		mu.Unlock()
		if stop || ctx.Err() != nil {
			break
		}
		work <- l
	}
	close(work)
	wg.Wait()
	if first == nil && ctx.Err() != nil {
		first = ctx.Err()
	}
	return first
}

// get fetches one document or blob into the slot's buffer and checks it.
func (p *puller) get(ctx context.Context, slot int, class, target, digest string, size int64, verify bool) (f fetch) {
	f = fetch{Class: class, Digest: digest}
	start := time.Now()
	defer func() { f.Elapsed = time.Since(start) }()
	ctx, cancel := context.WithTimeout(ctx, p.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: %w", err)
		return f
	}
	if class == classManifest {
		req.Header.Set("Accept", ociAccept)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		f.Err = fmt.Errorf("loadgen: get %s: %w", target, err)
		return f
	}
	defer resp.Body.Close()
	f.Cache = resp.Header.Get(cacheHeader)
	f.Status = resp.StatusCode
	var body io.Reader = resp.Body
	if class == classManifest {
		body = io.LimitReader(resp.Body, manifestLimit)
	}
	var dst sink
	var w io.Writer = &dst
	h := p.hashes[slot]
	if verify {
		h.Reset()
		w = io.MultiWriter(&dst, h)
	}
	f.N, err = io.CopyBuffer(w, body, p.bufs[slot])
	switch {
	case err != nil:
		f.Err = fmt.Errorf("loadgen: read %s: %w", target, err)
	case resp.StatusCode != http.StatusOK:
		f.Err = fmt.Errorf("loadgen: get %s: status %d", target, resp.StatusCode)
	case f.N != size:
		f.Err = fmt.Errorf("loadgen: get %s: %d bytes, want %d", target, f.N, size)
	case verify && "sha256:"+hex.EncodeToString(h.Sum(nil)) != digest:
		f.Err = fmt.Errorf("loadgen: get %s: the body's digest is not %s", target, digest)
	}
	return f
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: clean, `ok`.

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/oci_pull_test.go test/bench/loadgen/oci_pull.go
git commit -F - <<'EOF'
feat(bench): one pull as a runtime does it: the tag with dockerd's Accept list, the platform's manifest when the tag names an index, the config, then the layers three at a time on a client of three connections; lengths always checked, digests for manifests always and for blobs when asked; every request reported with its class (manifest or blob), time, bytes and cache state; a tag answered 404 or 502 names both the phase's reading (an unseeded cache for run, an upstream the mirror could not reach for seed and cold) and a routing mistake, and a --mirror with a path is refused

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 4: seed --format oci and run --format oci

**Files:**
- Create: `test/bench/loadgen/oci_run_test.go`
- Create: `test/bench/loadgen/oci_seed_test.go`
- Create: `test/bench/loadgen/oci_run.go`
- Create: `test/bench/loadgen/oci_seed.go`
- Modify (whole file given): `test/bench/loadgen/report.go`
- Modify (whole file given): `test/bench/loadgen/run.go`
- Modify (whole file given): `test/bench/loadgen/seed.go`

**Interfaces:**
- Consumes: Tasks 1–3.
- Produces: `seedOCI(o ociSeedOptions, stdout io.Writer) error`, `fillOCI(...) (*ociFillReport, error)`, `runOCICmd(f ociRunFlags, stdout io.Writer) error`, `runOCI(ctx context.Context, o ociRunOptions, stdout io.Writer) (*results, error)`, `meanPullBytes(images []ociImage, platform string) float64`, `(*results).ociMarkdown() string`, the `oci` sub-object of the results JSON (`per_image`, `pulls`, `pulls_per_second`, `pull_equivalents_per_second`, `warnings`), and the `--format`, `--profile`, `--copies`, `--prefix`, `--platform` flags on `seed` and `run`.

Spec §5.1 and §5.3: the fill (every platform of every warm image through the mirror, then a verified sample that must be all hits), and the warm run (random image, full pull, manifest and blob rows, pull-equivalents/s, per-image pulls, warnings). `seed.go`, `run.go` and `report.go` change only where they dispatch on `--format` and name the rows; the whole files are given.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/oci_run_test.go`:

```go
package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readResults(t *testing.T, path string) *results {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r results
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

// TestRunOCIMeasuresPulls: after a seed, `run --format oci` pulls warm images
// through the mirror's prefix for the duration with no upstream running, and
// reports manifest and blob rows, whole pulls, the format and the profile.
func TestRunOCIMeasuresPulls(t *testing.T) {
	f := newOCIFixture(t, "bench-oci", false)
	if _, err := f.seed(t, "--prefix", "bench-oci"); err != nil {
		t.Fatal(err)
	}
	for _, platform := range []string{"linux/amd64", "any"} {
		out := filepath.Join(f.dir, "results.json")
		var log strings.Builder
		err := runCmd([]string{"--format", "oci", "--tree", f.tree, "--mirror", f.mirror.URL, "--prefix", "bench-oci",
			"--clients", "3", "--duration", "300ms", "--platform", platform, "--no-metrics", "--label", "unit", "--out", out},
			&log, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", platform, err)
		}
		r := readResults(t, out)
		o := r.OCI
		if r.Format != formatOCI || o == nil || o.Profile != "tiny" || o.Platform != platform || o.Prefix != "bench-oci" {
			t.Fatalf("%s: results say format %q, oci %+v", platform, r.Format, o)
		}
		m, b := r.Classes[classManifest], r.Classes[classBlob]
		if m == nil || b == nil || m.Requests == 0 || b.Requests == 0 || r.Total.Errors != 0 {
			t.Fatalf("%s: rows %+v %+v, errors %v", platform, m, b, r.ErrorSamples)
		}
		if o.Pulls == 0 || o.PullsPerSecond <= 0 || b.Bytes == 0 || o.PullEquivalentsPerSecond <= 0 || o.MeanPullBytes <= 0 {
			t.Errorf("%s: %d pulls, %.1f pulls/s, %.1f pull-equivalents/s of %.0f B, %d blob bytes",
				platform, o.Pulls, o.PullsPerSecond, o.PullEquivalentsPerSecond, o.MeanPullBytes, b.Bytes)
		}
		// Every pull asks the tag, so there are at least as many manifest
		// requests as pulls.
		if m.Requests < o.Pulls {
			t.Errorf("%s: %d manifest requests for %d pulls", platform, m.Requests, o.Pulls)
		}
		var perImage int64
		for _, im := range o.PerImage {
			perImage += im.Pulls
			if im.Pulls > 0 && (im.MeanSeconds <= 0 || im.P95Seconds <= 0 || im.Bytes <= 0) {
				t.Errorf("%s: per image %+v", platform, im)
			}
		}
		if len(o.PerImage) != 2 || perImage != o.Pulls || o.Warnings == nil {
			t.Errorf("%s: per image %+v (sum %d, pulls %d), warnings %v", platform, o.PerImage, perImage, o.Pulls, o.Warnings)
		}
		body := mustRead(t, out)
		if !strings.Contains(body, `"warnings": [`) || !strings.Contains(body, `"pulls":`) {
			t.Errorf("%s: warnings and pulls are always in an oci result", platform)
		}
		if strings.Contains(mustRead(t, out), `"mix"`) {
			t.Errorf("%s: an oci result carries raw's mix", platform)
		}
		for _, want := range []string{"| manifest |", "| blob |", "pull-equivalents/s", "pulls/s", "| image | pulls |",
			"| `warm/solo-1` |", "profile `tiny`", "prefix `bench-oci`"} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("%s: the table does not hold %q:\n%s", platform, want, log.String())
			}
		}
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestRunOCIRefuses: --mix has no meaning for pulls, a format is raw or oci,
// a tree must be an oci tree with a warm set, and a cache that was never
// filled is caught by the probe before the measurement.
func TestRunOCIRefuses(t *testing.T) {
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	f := newOCIFixture(t, "", false)
	base := []string{"--tree", f.tree, "--mirror", f.mirror.URL, "--clients", "1", "--duration", "100ms", "--no-metrics"}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"mix":    {append([]string{"--format", "oci", "--mix", "50:50"}, base...), "--mix does not apply"},
		"format": {append([]string{"--format", "apt"}, base...), "raw or oci"},
		"tree":   {append([]string{"--format", "oci"}, base...), "manifest.json"},
		"repo":   {append([]string{"--format", "oci"}, append(append([]string{}, base...), "--mirror", f.mirror.URL+"/bench/")...), "has a path"},
	} {
		if err := runCmd(c.args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}

	// A tree generated and never pulled: the probe finds the cache empty (the
	// proxy's upstream is not running, so the pull fails outright).
	if _, err := writeSet(f.tree, mustProfile(t, f.profile), 1, warmSet, 1, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runCmd(append([]string{"--format", "oci"}, base...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "seed the cache first") {
		t.Errorf("an unfilled cache: %v", err)
	}
	if err := runCmd(append([]string{"--format", "oci", "--platform", "linux/s390x"}, base...), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "no warm image has") {
		t.Errorf("a platform no image has: %v", err)
	}
}

func TestOCIResultsMarkdown(t *testing.T) {
	r := &results{
		V: resultsVersion, Phase: "run", Format: formatOCI, Label: "http", Mirror: "http://host:8080",
		StartedAt: time.Unix(0, 0).UTC(), Seconds: 10, Clients: 50,
		Classes: map[string]*classResult{
			classManifest: {Clients: 50, Requests: 840, RequestsPerSecond: 84, P50Seconds: 0.001},
			classBlob:     {Clients: 50, Requests: 2100, RequestsPerSecond: 210, Bytes: 10 << 30, BytesPerSecond: 1 << 30, P50Seconds: 0.1, Cut: 3},
		},
		Total: &classResult{Clients: 50, Requests: 2940, Bytes: 10 << 30, Cut: 3},
		OCI: &ociRunResults{
			Profile: "oci-small", Platform: "linux/amd64", Images: 3, Pulls: 420, PullsPerSecond: 42,
			PullEquivalentsPerSecond: 25.6, MeanPullBytes: 40 << 20,
			PerImage: []imageResult{{Image: "warm/alpine-1", Pulls: 420, MeanSeconds: 0.01, P95Seconds: 0.02, Bytes: 1 << 30},
				{Image: "warm/cuda-runtime-1", Pulls: 0, Bytes: 9 << 30}},
			Warnings: []string{"warm/cuda-runtime-1 completed no pull in 10 s"},
		},
	}
	md := r.Markdown()
	for _, want := range []string{
		"KissMirror load generator, oci — http", "the mirror's default OCI repo", "profile `oci-small`",
		"| manifest | 840 | 84 |", "| blob | 2100 | 210 |", "MB/s", "**25.6 pull-equivalents/s**", "40.00 MiB",
		"42.0 pulls/s (420 in", "| `warm/cuda-runtime-1` | 0 |", "**Warning**: warm/cuda-runtime-1 completed no pull", "cut there",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("the oci table does not hold %q:\n%s", want, md)
		}
	}
	if strings.Contains(md, "| small |") {
		t.Error("the oci table has raw's rows")
	}
}

// TestTheRunSaysWhenTheFigureIsBiased: an image that completed no pull and
// cut transfers above a tenth of the blob bytes are warnings; the headline
// pull-equivalents/s is the blob throughput over the mean pull of the set.
func TestTheRunSaysWhenTheFigureIsBiased(t *testing.T) {
	small := ociImage{Repository: "warm/small-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 100}, Layers: []ociBlob{{Size: 900}}},
		{Platform: "linux/arm64", Config: ociBlob{Size: 100}, Layers: []ociBlob{{Size: 1900}}}}}
	large := ociImage{Repository: "warm/large-1", Platforms: []ociPlatform{
		{Platform: "linux/amd64", Config: ociBlob{Size: 1000}, Layers: []ociBlob{{Size: 8000}, {Size: 1000}}}}}
	images := []ociImage{small, large}
	if got := meanPullBytes(images, "linux/amd64"); got != (1000+10000)/2.0 {
		t.Errorf("mean pull on amd64 = %v", got)
	}
	if got := meanPullBytes(images, "any"); got != (1500+10000)/2.0 {
		t.Errorf("mean pull on any = %v", got)
	}

	c := newOCIClient()
	c.bytes[classBlob] = 20000
	c.requests[classBlob] = 10
	c.image("warm/small-1").pulls = 5
	c.image("warm/small-1").times.add(time.Millisecond)
	c.image("warm/large-1").bytes = 9000
	c.cutBytes = 9000
	res := assembleOCI(ociRunOptions{Images: images, Platform: "linux/amd64", Clients: 1, Profile: "p"},
		[]*ociClient{c}, time.Now(), 2*time.Second, nil, nil)
	o := res.OCI
	if o.Pulls != 5 || len(o.Warnings) != 2 || !strings.Contains(o.Warnings[0], "warm/large-1 completed no pull") ||
		!strings.Contains(o.Warnings[1], "45 % of the blob bytes") {
		t.Errorf("pulls %d, warnings %q", o.Pulls, o.Warnings)
	}
	if want := 10000.0 / 5500; o.PullEquivalentsPerSecond < want-1e-9 || o.PullEquivalentsPerSecond > want+1e-9 {
		t.Errorf("pull-equivalents/s = %v, want %v", o.PullEquivalentsPerSecond, want)
	}
}
```

`test/bench/loadgen/oci_seed_test.go`:

```go
package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// cachingProxy is a pull-through registry cache in a few dozen lines: it
// fetches what it does not hold from the upstream once, one fill per path at
// a time, keeps the answer in memory and labels every answer the way
// KissMirror does. It is what the oci phases' own checks are tested against;
// the real mirror is the integration test's.
type cachingProxy struct {
	upstream   string // http://host:port of the seed registry
	prefix     string // stripped from /v2/<prefix>/ before the upstream is asked
	alwaysMiss bool

	mu    sync.Mutex
	held  map[string]*heldAnswer
	fills map[string]*sync.Mutex
}

type heldAnswer struct {
	header http.Header
	body   []byte
}

func newCachingProxy(t *testing.T, upstream, prefix string, alwaysMiss bool) *httptest.Server {
	t.Helper()
	p := &cachingProxy{upstream: upstream, prefix: prefix, alwaysMiss: alwaysMiss,
		held: map[string]*heldAnswer{}, fills: map[string]*sync.Mutex{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	return srv
}

func (p *cachingProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if p.prefix != "" {
		rest, ok := strings.CutPrefix(path, "/v2/"+p.prefix+"/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		path = "/v2/" + rest
	}
	p.mu.Lock()
	fill := p.fills[path]
	if fill == nil {
		fill = &sync.Mutex{}
		p.fills[path] = fill
	}
	p.mu.Unlock()
	fill.Lock()
	defer fill.Unlock()

	p.mu.Lock()
	a := p.held[path]
	p.mu.Unlock()
	state := "hit"
	if a == nil {
		state = "miss"
		resp, err := http.Get(p.upstream + path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			http.Error(w, "upstream failed", http.StatusBadGateway)
			return
		}
		a = &heldAnswer{header: resp.Header, body: body}
		if !p.alwaysMiss {
			p.mu.Lock()
			p.held[path] = a
			p.mu.Unlock()
		}
	}
	for _, k := range []string{"Content-Type", "Docker-Content-Digest"} {
		w.Header().Set(k, a.header.Get(k))
	}
	w.Header().Set(cacheHeader, state)
	w.Write(a.body)
}

// freeAddr is a loopback address nothing listens on, for a phase that
// starts its own registry where the proxy already points.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// ociFixture is a tiny profile, a tree directory, and a caching proxy whose
// upstream is the address the phases will serve the registry on.
type ociFixture struct {
	dir, tree, profile, listen string
	mirror                     *httptest.Server
}

func newOCIFixture(t *testing.T, prefix string, alwaysMiss bool) *ociFixture {
	t.Helper()
	dir := t.TempDir()
	f := &ociFixture{dir: dir, tree: filepath.Join(dir, "tree"), profile: tinyProfile(t, dir), listen: freeAddr(t)}
	f.mirror = newCachingProxy(t, "http://"+f.listen, prefix, alwaysMiss)
	return f
}

func (f *ociFixture) seed(t *testing.T, extra ...string) (map[string]any, error) {
	t.Helper()
	out := filepath.Join(f.dir, "seed.json")
	args := append([]string{"--format", "oci", "--profile", f.profile, "--tree", f.tree, "--listen", f.listen,
		"--mirror", f.mirror.URL, "--concurrency", "2", "--verify-sample", "2", "--out", out}, extra...)
	if err := seedCmd(args, testLog{t}, testLog{t}); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var rep map[string]any
	if err := json.Unmarshal(b, &rep); err != nil {
		t.Fatal(err)
	}
	return rep, nil
}

// TestSeedOCIFillsTheCache: `seed --format oci` generates the warm set,
// pulls every platform of every image through the mirror (blobs miss the
// first time and are hits for a second seed, which writes nothing) and
// proves on a sample that the mirror holds them.
func TestSeedOCIFillsTheCache(t *testing.T) {
	f := newOCIFixture(t, "", false)
	rep, err := f.seed(t, "--copies", "2")
	if err != nil {
		t.Fatal(err)
	}
	fill := rep["fill"].(map[string]any)
	// Two copies of solo (one platform) and duo (two): six pulls, whose blobs
	// are 4 + 3 + 4 per copy.
	if fill["pulls"] != 6.0 || fill["blobs"] != 22.0 || fill["misses"] != 22.0 || fill["hits"] != 0.0 {
		t.Errorf("fill = %v, want 6 pulls of 22 blobs, all misses", fill)
	}
	if fill["verified"] != 2.0 {
		t.Errorf("verified %v pulls, want the sample of 2", fill["verified"])
	}
	if rep["format"] != "oci" || rep["profile"] != "tiny" || rep["images"] != 4.0 {
		t.Errorf("seed report %v", rep)
	}

	again, err := f.seed(t, "--copies", "2")
	if err != nil {
		t.Fatal(err)
	}
	fill = again["fill"].(map[string]any)
	if fill["misses"] != 0.0 || fill["hits"] != 22.0 {
		t.Errorf("a second seed: %v, want every blob already cached", fill)
	}
}

// A mirror that never caches fails the sample: without the check the bench
// would measure the seed registry through a proxy.
func TestSeedOCIRefusesAMirrorThatDoesNotCache(t *testing.T) {
	defer func(d time.Duration) { cacheSettle = d }(cacheSettle)
	cacheSettle = 50 * time.Millisecond
	f := newOCIFixture(t, "", true)
	if _, err := f.seed(t); err == nil || !strings.Contains(err.Error(), "not hit") {
		t.Errorf("a mirror that answered every blob with a miss: %v", err)
	}
}

// A seed through the wrong prefix names the routing and the upstream, not
// an unseeded cache: seeding is what it is doing.
func TestSeedOCIThroughTheWrongPrefix(t *testing.T) {
	f := newOCIFixture(t, "bench-oci", false)
	_, err := f.seed(t)
	if !errors.Is(err, errRouting) || !strings.Contains(err.Error(), "seed registry") || strings.Contains(err.Error(), "seed the cache first") {
		t.Errorf("a seed without the mirror's prefix: %v", err)
	}
}

func TestSeedFormatIsChecked(t *testing.T) {
	if err := seedCmd([]string{"--format", "deb"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "raw or oci") {
		t.Errorf("--format deb: %v", err)
	}
	if err := seedCmd([]string{"--format", "oci", "--mirror", "http://host:8080/bench/"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "has a path") {
		t.Errorf("a repo URL as the oci mirror: %v", err)
	}
}

func TestSpreadSample(t *testing.T) {
	items := []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	if got := spreadSample(items, 3); len(got) != 3 || got[0] != 0 || got[1] != 3 {
		t.Errorf("spreadSample(10, 3) = %v", got)
	}
	if got := spreadSample(items[:2], 5); len(got) != 2 {
		t.Errorf("spreadSample(2, 5) = %v", got)
	}
	if spreadSample(items, 0) != nil {
		t.Error("an empty sample must be nil")
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — `undefined: seedOCI`, `undefined: runOCI`, ….

- [ ] **Step 3: Write the code**

`test/bench/loadgen/oci_run.go`:

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ociRunFlags are run's flags for the oci format.
type ociRunFlags struct {
	Mirror, Tree, Manifest, Prefix, Platform string
	Clients                                  int
	Duration, Timeout                        time.Duration
	Seed                                     uint64
	Insecure, Scrape                         bool
	Label, Metrics, Out                      string
}

// runOCICmd is `run --format oci` (bench OCI spec §5.3): no upstream runs,
// and the clients pull warm images for the duration.
func runOCICmd(f ociRunFlags, stdout io.Writer) error {
	if err := checkOCIMirror(f.Mirror); err != nil {
		return err
	}
	path := f.Manifest
	if path == "" {
		path = filepath.Join(f.Tree, "manifest.json")
	}
	t, err := readOCITree(path, false)
	if err != nil {
		return err
	}
	images, err := runnable(t.imagesOf(warmSet), f.Platform)
	if err != nil {
		return err
	}
	url := f.Metrics
	if url == "" {
		url = metricsURL(f.Mirror)
	}
	res, err := runOCI(context.Background(), ociRunOptions{
		Pull:    pullOptions{Mirror: f.Mirror, Prefix: f.Prefix, Timeout: f.Timeout, Insecure: f.Insecure},
		Images:  images,
		Profile: t.Sets[warmSet].Profile, Platform: f.Platform, Clients: f.Clients, Duration: f.Duration,
		Seed: f.Seed, Label: f.Label, MetricsURL: url, Scrape: f.Scrape,
	}, stdout)
	if err != nil {
		return err
	}
	if f.Out != "" {
		if err := writeJSON(f.Out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", f.Out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

// runnable keeps the images that have the platform, or all of them for
// "any", and refuses a set where none does.
func runnable(images []ociImage, platform string) ([]ociImage, error) {
	if len(images) == 0 {
		return nil, errNoWarm
	}
	if platform == "any" {
		return images, nil
	}
	var out []ociImage
	for _, im := range images {
		for _, p := range im.Platforms {
			if p.Platform == platform {
				out = append(out, im)
				break
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("loadgen: no warm image has the platform %s (--platform any takes each image's own)", platform)
	}
	return out, nil
}

type ociRunOptions struct {
	Pull       pullOptions
	Images     []ociImage
	Profile    string
	Platform   string
	Clients    int
	Duration   time.Duration
	Seed       uint64
	Label      string
	MetricsURL string
	Scrape     bool
}

// platformOf is the platform a pull asks for: the fixed one, or one of the
// image's at random.
func platformOf(im *ociImage, platform string, rnd *rand.Rand) string {
	if platform == "any" {
		return im.Platforms[rnd.IntN(len(im.Platforms))].Platform
	}
	return platform
}

// ociRunResults is what only an oci run reports (bench OCI spec §5.3).
//
// PullEquivalentsPerSecond is the headline: the blob bytes per second
// divided by the mean bytes of one pull of the set on the platform(s) the run
// asked for. Unlike Pulls, it does not depend on the duration: on a profile
// whose heaviest pull takes minutes at a client's share of the link, a short
// window completes the small images only, and pulls/s then counts alpine
// while the link carried cuda. PerImage and Warnings say when that happened.
type ociRunResults struct {
	Profile  string `json:"profile"`
	Prefix   string `json:"prefix"`
	Platform string `json:"platform"`
	Images   int    `json:"images"` // the warm images the clients chose from

	PullEquivalentsPerSecond float64 `json:"pull_equivalents_per_second"`
	MeanPullBytes            float64 `json:"mean_pull_bytes"`
	// Pulls are the pulls that completed within the window, every request
	// of them answered. Zero is a result, and is kept.
	Pulls          int64   `json:"pulls"`
	PullsPerSecond float64 `json:"pulls_per_second"`
	// CutBytes are the blob bytes of the transfers the deadline cut.
	CutBytes int64         `json:"cut_bytes"`
	PerImage []imageResult `json:"per_image"`
	Warnings []string      `json:"warnings"`
}

// imageResult is one warm image over the run: its whole pulls, their mean
// and p95 time, and every byte read for it, cut transfers included.
type imageResult struct {
	Image       string  `json:"image"`
	Pulls       int64   `json:"pulls"`
	MeanSeconds float64 `json:"mean_seconds"`
	P95Seconds  float64 `json:"p95_seconds"`
	Bytes       int64   `json:"bytes"`
}

// cutWarnShare is the share of the blob bytes above which the transfers the
// deadline cut make pulls/s and the blob latencies unrepresentative.
const cutWarnShare = 0.10

// ociClient is one client's counters: the classes' (clientStats, the raw
// run's type) and the images'. Each client owns its own and they are folded
// together once the run is over.
type ociClient struct {
	*clientStats
	images   map[string]*imageTally
	cutBytes int64
}

type imageTally struct {
	pulls int64
	bytes int64
	times hist
}

func newOCIClient() *ociClient {
	return &ociClient{
		clientStats: &clientStats{
			requests: map[string]int64{}, bytes: map[string]int64{},
			errors: map[string]int64{}, cut: map[string]int64{},
			hists: map[string]*hist{classManifest: {}, classBlob: {}},
		},
		images: map[string]*imageTally{},
	}
}

func (c *ociClient) image(repo string) *imageTally {
	t := c.images[repo]
	if t == nil {
		t = &imageTally{}
		c.images[repo] = t
	}
	return t
}

// meanPullBytes is the mean bytes of one pull (config and layers) over the
// images, each weighted equally, on the platform or, for "any", averaged
// over the image's platforms, as the clients choose them.
func meanPullBytes(images []ociImage, platform string) float64 {
	var sum float64
	for _, im := range images {
		var n, k float64
		for _, p := range im.Platforms {
			if platform == "any" || p.Platform == platform {
				n += float64(p.bytes())
				k++
			}
		}
		if k > 0 {
			sum += n / k
		}
	}
	if len(images) == 0 {
		return 0
	}
	return sum / float64(len(images))
}

// runOCI is the measurement: Clients goroutines, each a puller of its own
// (three connections, as a runtime has), pulling a warm image chosen at
// random until the duration is up. Every request must be a hit — nothing
// else is serving, so anything else is a cache that was not filled or that
// lost what it held. The window is exact, as raw's: the deadline cuts the
// transfers in flight and the bytes they had read are counted.
func runOCI(ctx context.Context, o ociRunOptions, stdout io.Writer) (*results, error) {
	if len(o.Images) == 0 {
		return nil, errNoWarm
	}
	// One pull first, outside the measurement: a wrong URL or prefix, a
	// mirror that is not up or a cache that was never filled says so now
	// rather than after a minute of errors.
	probe := newPuller(o.Pull)
	im := &o.Images[0]
	err := pullCached(ctx, probe, im, platformOf(im, o.Platform, rand.New(rand.NewPCG(o.Seed, 0))), nil)
	probe.close()
	if err != nil {
		if errors.Is(err, errRouting) {
			return nil, err
		}
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --format oci --mirror …)", err)
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	fmt.Fprintf(stdout, "running %d clients for %s against %s (%d warm images, platform %s)\n",
		o.Clients, o.Duration, o.Pull.Mirror, len(o.Images), o.Platform)
	clients := make([]*ociClient, o.Clients)
	var wg sync.WaitGroup
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	for i := range o.Clients {
		c := newOCIClient()
		clients[i] = c
		wg.Add(1)
		go func(i int, c *ociClient) {
			defer wg.Done()
			p := newPuller(o.Pull)
			defer p.close()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			for runCtx.Err() == nil {
				im := &o.Images[rnd.IntN(len(o.Images))]
				tally := c.image(im.Repository)
				whole := true
				t0 := time.Now()
				err := p.pull(runCtx, im, platformOf(im, o.Platform, rnd), func(f fetch) {
					tally.bytes += f.N
					switch {
					case f.Err != nil && runCtx.Err() != nil:
						// The deadline: the bytes are part of the
						// measurement, the request is not.
						c.bytes[f.Class] += f.N
						c.cut[f.Class]++
						if f.Class == classBlob {
							c.cutBytes += f.N
						}
						whole = false
					case f.Err != nil:
						c.fail(f.Class, f.Err)
						whole = false
					case f.Cache != "hit":
						c.fail(f.Class, fmt.Errorf("loadgen: %s %s answered %q, not hit", im.Repository, f.Digest, f.Cache))
						whole = false
					default:
						c.requests[f.Class]++
						c.bytes[f.Class] += f.N
						c.hists[f.Class].add(f.Elapsed)
					}
				})
				if err == nil && whole {
					tally.pulls++
					tally.times.add(time.Since(t0))
				}
			}
		}(i, c)
	}
	wg.Wait()
	elapsed := time.Since(start)

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}
	res := assembleOCI(o, clients, start, elapsed, before, after)
	for _, w := range res.OCI.Warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	return res, nil
}

// assembleOCI folds the per-client counters into the report. Every client
// asks for both classes, so each row's clients is all of them.
func assembleOCI(o ociRunOptions, clients []*ociClient, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	seconds := elapsed.Seconds()
	res := &results{
		V: resultsVersion, Phase: "run", Format: formatOCI, Label: o.Label,
		Mirror: o.Pull.Mirror, StartedAt: start.UTC(), Seconds: seconds, Clients: o.Clients,
		Classes: map[string]*classResult{},
		OCI: &ociRunResults{
			Profile: o.Profile, Prefix: o.Pull.Prefix, Platform: o.Platform, Images: len(o.Images),
			MeanPullBytes: meanPullBytes(o.Images, o.Platform), PerImage: []imageResult{}, Warnings: []string{},
		},
	}
	totals := &hist{}
	overall := &classResult{Clients: o.Clients}
	for _, class := range []string{classManifest, classBlob} {
		h := &hist{}
		c := &classResult{Clients: o.Clients}
		for _, s := range clients {
			h.merge(s.hists[class])
			c.Requests += s.requests[class]
			c.Bytes += s.bytes[class]
			c.Errors += s.errors[class]
			c.Cut += s.cut[class]
		}
		fillRates(c, h, seconds)
		res.Classes[class] = c
		totals.merge(h)
		overall.Requests += c.Requests
		overall.Bytes += c.Bytes
		overall.Errors += c.Errors
		overall.Cut += c.Cut
	}
	fillRates(overall, totals, seconds)
	res.Total = overall

	oci := res.OCI
	for _, im := range o.Images {
		ir := imageResult{Image: im.Repository}
		h := &hist{}
		for _, c := range clients {
			if t := c.images[im.Repository]; t != nil {
				ir.Pulls += t.pulls
				ir.Bytes += t.bytes
				h.merge(&t.times)
			}
		}
		ir.MeanSeconds, ir.P95Seconds = h.mean(), h.quantile(0.95)
		oci.PerImage = append(oci.PerImage, ir)
		oci.Pulls += ir.Pulls
		if ir.Pulls == 0 {
			oci.Warnings = append(oci.Warnings, fmt.Sprintf("%s completed no pull in %.0f s: pulls/s counts the "+
				"other images only; read pull-equivalents/s, or lengthen the duration or lower the clients", im.Repository, seconds))
		}
	}
	for _, c := range clients {
		oci.CutBytes += c.cutBytes
	}
	blob := res.Classes[classBlob]
	if blob.Bytes > 0 && float64(oci.CutBytes) > cutWarnShare*float64(blob.Bytes) {
		oci.Warnings = append(oci.Warnings, fmt.Sprintf("%.0f %% of the blob bytes belong to transfers the deadline cut: "+
			"the blob latencies and pulls/s leave those transfers out; lengthen the duration or lower the clients",
			100*float64(oci.CutBytes)/float64(blob.Bytes)))
	}
	if seconds > 0 {
		oci.PullsPerSecond = float64(oci.Pulls) / seconds
	}
	if oci.MeanPullBytes > 0 {
		oci.PullEquivalentsPerSecond = blob.BytesPerSecond / oci.MeanPullBytes
	}
	for _, s := range clients {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	return res
}

// ociMarkdown is the oci run's table: the same columns as raw's, with rows
// named for what they are; the pull-equivalents per second a node sustains,
// then the whole pulls and each image's, and what makes them unrepresentative.
func (r *results) ociMarkdown() string {
	var b strings.Builder
	o := r.OCI
	title := "## KissMirror load generator, oci"
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	repo := "the mirror's default OCI repo"
	if o.Prefix != "" {
		repo = "prefix `" + o.Prefix + "`"
	}
	fmt.Fprintf(&b, "- mirror: `%s` (%s), %d clients, %.1f s, platform %s\n", r.Mirror, repo, r.Clients, r.Seconds, o.Platform)
	fmt.Fprintf(&b, "- images: %d warm images of profile `%s`, each pull a whole image as a runtime pulls it (layers three at a time)\n",
		o.Images, o.Profile)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, class := range []string{classManifest, classBlob} {
		ociRow(&b, class, r.Classes[class])
	}
	ociRow(&b, "**total**", r.Total)
	fmt.Fprintf(&b, "\n**%.1f pull-equivalents/s** (blob bytes per second over the mean pull of the set, %s)\n\n",
		o.PullEquivalentsPerSecond, human(o.MeanPullBytes))
	fmt.Fprintf(&b, "- whole pulls: %.1f pulls/s (%d in %.1f s)\n\n", o.PullsPerSecond, o.Pulls, r.Seconds)
	fmt.Fprintln(&b, "| image | pulls | mean | p95 | bytes |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|")
	for _, im := range o.PerImage {
		fmt.Fprintf(&b, "| `%s` | %d | %s | %s | %s |\n", im.Image, im.Pulls, ms(im.MeanSeconds), ms(im.P95Seconds), human(float64(im.Bytes)))
	}
	fmt.Fprintln(&b)
	for _, w := range o.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}
	fmt.Fprint(&b, ociFigureMeaning)
	if r.Total != nil && r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}
	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

const ociFigureMeaning = "" +
	"- **manifest**: every request for a tag, an index or a platform's manifest — the metadata of a pull, " +
	"and what a runner waits on before the first layer.\n" +
	"- **blob**: every config and layer; its throughput is what the link carried to the runners, and its " +
	"latency is the time of one whole blob, from a few hundred bytes to the heavy image's layers.\n" +
	"- **pull-equivalents/s**: the blob throughput in pulls of the set's mean size — the figure that does not depend " +
	"on the duration; **pulls/s** counts whole pulls, every request answered from the cache, and favours the small " +
	"images when the heavy ones cannot finish in the window.\n\n"

func ociRow(b *strings.Builder, name string, c *classResult) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "| %s | %d | %.0f | %s | %.1f MB/s (%s) | %s | %s | %s | %s | %d |\n",
		name, c.Requests, c.RequestsPerSecond, human(float64(c.Bytes)), c.BytesPerSecond/1e6, bits(c.BytesPerSecond),
		ms(c.P50Seconds), ms(c.P95Seconds), ms(c.P99Seconds), ms(c.MaxSeconds), c.Errors)
}

// errNoWarm is what run says about a tree nobody seeded.
var errNoWarm = errors.New("loadgen: the tree holds no warm image — run `loadgen seed --format oci` first")
```

`test/bench/loadgen/oci_seed.go`:

```go
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// seedReportVersion is the version of the oci seed report (--out), which
// bench/scaleway/report.py reads; it is the report's own, not the tree's.
const seedReportVersion = 1

// ociSeedOptions are seed's flags for the oci format.
type ociSeedOptions struct {
	Tree, Listen, Mirror, Prefix string
	Profile, Platform            string
	Seed                         uint64
	Copies, Concurrency, Sample  int
	Timeout                      time.Duration
	Insecure, Keep               bool
	Out                          string
}

// seedOCI is `seed --format oci` (bench OCI spec §5.1): generate the warm
// set, serve the whole tree as the registry the mirror's oci repo points at,
// pull every warm image through the mirror, prove on a sample that the
// mirror now answers every blob from its cache, and stop the registry.
func seedOCI(o ociSeedOptions, stdout io.Writer) error {
	if o.Mirror != "" {
		if err := checkOCIMirror(o.Mirror); err != nil {
			return err
		}
	}
	p, err := readProfile(o.Profile)
	if err != nil {
		return err
	}
	start := time.Now()
	fmt.Fprintf(stdout, "generating %d cop%s of the %d images of profile %s in %s\n",
		o.Copies, plural(o.Copies, "y", "ies"), len(p.Images), p.name, o.Tree)
	t, err := writeSet(o.Tree, p, o.Seed, warmSet, o.Copies, stdout)
	if err != nil {
		return err
	}
	generated := time.Since(start)
	warm := t.imagesOf(warmSet)

	srv, addr, err := serveRegistry(newSeedRegistry(o.Tree, t), o.Listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "registry on http://%s/v2/ (%d warm images, %s in the whole tree)\n", addr, len(warm), human(float64(t.bytes())))

	report := map[string]any{
		"v": seedReportVersion, "phase": "seed", "format": formatOCI, "profile": p.name, "copies": o.Copies,
		"tree": o.Tree, "upstream": "http://" + addr + "/", "images": len(warm),
		"bytes": t.bytes(), "generate_seconds": generated.Seconds(),
	}
	if o.Mirror != "" {
		f, err := fillOCI(context.Background(), pullOptions{
			Mirror: o.Mirror, Prefix: o.Prefix, Timeout: o.Timeout, VerifyBlobs: true, Insecure: o.Insecure,
			MissHint: hintUpstream,
		}, warm, o.Platform, o.Concurrency, o.Sample, stdout)
		if err != nil {
			return err
		}
		report["fill"] = f
	}
	if o.Out != "" {
		if err := writeJSON(o.Out, report); err != nil {
			return err
		}
	}
	if o.Keep {
		fmt.Fprintln(stdout, "serving the registry until SIGINT (--keep)")
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// ociJob is one pull of the fill: an image and one of its platforms.
type ociJob struct {
	image    *ociImage
	platform string
}

// ociJobs lists the pulls that cover images on platform, or on every
// platform of each image for "all" (the fill's default, so that a run with
// `--platform any` finds every platform warm).
func ociJobs(images []ociImage, platform string) ([]ociJob, error) {
	var jobs []ociJob
	for i := range images {
		for _, p := range images[i].Platforms {
			if platform == "all" || platform == p.Platform {
				jobs = append(jobs, ociJob{&images[i], p.Platform})
			}
		}
	}
	if len(jobs) == 0 {
		return nil, fmt.Errorf("loadgen: no image of the tree has the platform %s", platform)
	}
	return jobs, nil
}

// ociFillReport is what seed says about filling the cache with images.
type ociFillReport struct {
	Pulls    int     `json:"pulls"`
	Blobs    int     `json:"blobs"`
	Misses   int     `json:"misses"` // blobs the mirror fetched
	Hits     int     `json:"hits"`   // blobs it already held (a second seed)
	Bytes    int64   `json:"bytes"`
	Seconds  float64 `json:"seconds"`
	Verified int     `json:"verified"` // pulls done again with every blob a hit
}

// fillOCI pulls every job once through the mirror, concurrency pulls at a
// time, with every blob's digest checked, then pulls a sample again and
// insists that every blob is a hit: without that check a mirror that
// proxied every byte would produce a good-looking benchmark of the seed
// registry. A blob answered as anything but miss or hit during the fill is a
// failure for the same reason.
func fillOCI(ctx context.Context, o pullOptions, images []ociImage, platform string, concurrency, sampleN int, stdout io.Writer) (*ociFillReport, error) {
	jobs, err := ociJobs(images, platform)
	if err != nil {
		return nil, err
	}
	concurrency = max(concurrency, 1)
	start := time.Now()
	var (
		misses, hits, blobs atomic.Int64
		bytes, done         atomic.Int64
		failed              atomic.Pointer[error]
		wg                  sync.WaitGroup
		work                = make(chan ociJob)
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	fail := func(err error) {
		if failed.CompareAndSwap(nil, &err) {
			cancel()
		}
	}
	progress := max(len(jobs)/10, 1)
	for range min(concurrency, len(jobs)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := newPuller(o)
			defer p.close()
			for j := range work {
				err := p.pull(ctx, j.image, j.platform, func(f fetch) {
					bytes.Add(f.N)
					if f.Err != nil || f.Class != classBlob {
						return
					}
					blobs.Add(1)
					switch f.Cache {
					case "miss":
						misses.Add(1)
					case "hit":
						hits.Add(1)
					default:
						fail(fmt.Errorf("loadgen: %s:%s blob %s: the mirror answered %q, not a cached copy: a fill must end cached",
							j.image.Repository, j.image.Tag, f.Digest, f.Cache))
					}
				})
				if err != nil {
					fail(err)
					return
				}
				if n := done.Add(1); n%int64(progress) == 0 {
					fmt.Fprintf(stdout, "  pulled %d/%d\n", n, len(jobs))
				}
			}
		}()
	}
	for _, j := range jobs {
		select {
		case work <- j:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if p := failed.Load(); p != nil {
		return nil, *p
	}
	rep := &ociFillReport{
		Pulls: len(jobs), Blobs: int(blobs.Load()), Misses: int(misses.Load()), Hits: int(hits.Load()),
		Bytes: bytes.Load(), Seconds: time.Since(start).Seconds(),
	}

	p := newPuller(o)
	defer p.close()
	for _, j := range spreadSample(jobs, sampleN) {
		if err := pullCached(ctx, p, j.image, j.platform, nil); err != nil {
			return nil, err
		}
		rep.Verified++
	}
	fmt.Fprintf(stdout, "filled %d pulls (%d blobs: %d miss, %d already cached), %s in %.1f s; %d pulled again and served from the cache\n",
		rep.Pulls, rep.Blobs, rep.Misses, rep.Hits, human(float64(rep.Bytes)), rep.Seconds, rep.Verified)
	return rep, nil
}

// pullCached pulls an image that has just been filled and insists that every
// blob is a hit. It retries for cacheSettle, as waitCached does for a file:
// the mirror sends a blob's last byte before it commits the blob (spec §4.5,
// OCI spec §6.1), so a pull right behind the fill may find it not yet held
// and be proxied, which is correct behaviour and would be a false alarm
// here. obs, when not nil, sees the requests of the last attempt only.
func pullCached(ctx context.Context, p *puller, im *ociImage, platform string, obs func(fetch)) error {
	deadline := time.Now().Add(cacheSettle)
	for attempt := 1; ; attempt++ {
		var seen []fetch
		var notHit string
		err := p.pull(ctx, im, platform, func(f fetch) {
			seen = append(seen, f)
			if f.Class == classBlob && f.Err == nil && f.Cache != "hit" && notHit == "" {
				notHit = fmt.Sprintf("blob %s said %q", f.Digest, f.Cache)
			}
		})
		if err != nil {
			return err
		}
		if notHit == "" {
			if obs != nil {
				for _, f := range seen {
					obs(f)
				}
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("loadgen: %s:%s (%s) was filled and pulled again %d times over %s, and its %s, not hit",
				im.Repository, im.Tag, platform, attempt, cacheSettle, notHit)
		}
		select {
		case <-time.After(cacheInterval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// spreadSample takes up to n entries spread across the slice, as sampleOf
// does for files: the first images are the ones a bug is least likely to
// hide in.
func spreadSample[T any](items []T, n int) []T {
	if n <= 0 || len(items) == 0 {
		return nil
	}
	if n >= len(items) {
		return items
	}
	out := make([]T, 0, n)
	step := len(items) / n
	for i := 0; i < len(items) && len(out) < n; i += step {
		out = append(out, items[i])
	}
	return out
}
```

`test/bench/loadgen/report.go`:

```go
package main

import (
	"fmt"
	"strings"
	"time"
)

// resultsVersion is the version of results.json. bench/scaleway/report.py
// reads it, and a change that report.py would misread bumps it.
//
// 2: the mix is a share of the clients, not of the requests (each class's
// `clients` says how many looped on it), and `cut` counts the transfers the
// deadline cut, whose bytes are in `bytes`. A v1 file's per-class figures mean
// something else and must not be compared with a v2 one.
const resultsVersion = 2

// classResult is one class of the mix, or the total.
type classResult struct {
	Clients           int     `json:"clients"`
	Requests          int64   `json:"requests"`
	Bytes             int64   `json:"bytes"`
	Errors            int64   `json:"errors"`
	Cut               int64   `json:"cut"`
	RequestsPerSecond float64 `json:"requests_per_second"`
	BytesPerSecond    float64 `json:"bytes_per_second"`
	MeanSeconds       float64 `json:"mean_seconds"`
	P50Seconds        float64 `json:"p50_seconds"`
	P95Seconds        float64 `json:"p95_seconds"`
	P99Seconds        float64 `json:"p99_seconds"`
	MaxSeconds        float64 `json:"max_seconds"`
}

// results is what one run phase produced: the client's own measurement, and
// the mirror's counters over the same window.
type results struct {
	V         int       `json:"v"`
	Phase     string    `json:"phase"`
	Label     string    `json:"label,omitempty"`
	Mirror    string    `json:"mirror"`
	StartedAt time.Time `json:"started_at"`
	Seconds   float64   `json:"seconds"`
	Clients   int       `json:"clients"`
	Mix       mix       `json:"mix,omitzero"`
	Small     classSpec `json:"small,omitzero"`
	Large     classSpec `json:"large,omitzero"`

	// Format is raw or oci, so that results of two scenarios are never
	// compared by mistake: raw's classes are small and large, oci's manifest
	// and blob. OCI holds what only an oci run has, the profile's name
	// among it; a raw result has none of it.
	Format string         `json:"format"`
	OCI    *ociRunResults `json:"oci,omitempty"`

	Classes map[string]*classResult `json:"classes"`
	Total   *classResult            `json:"total"`

	ErrorSamples []string `json:"error_samples,omitempty"`

	// MetricsDelta is what the mirror counted over the same window, series by
	// series, and MetricsTotals the sums a reader compares with the client
	// figures above. Empty when /_metrics could not be scraped.
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

// assemble folds the per-client counters into the report.
func assemble(o loadOptions, stats []*clientStats, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	res := &results{
		V: resultsVersion, Phase: "run", Format: formatRaw, Label: o.Label, Mirror: o.Mirror,
		StartedAt: start.UTC(), Seconds: elapsed.Seconds(), Clients: o.Clients, Mix: o.Mix,
		Small: o.Manifest.Small, Large: o.Manifest.Large,
		Classes: map[string]*classResult{},
	}
	seconds := elapsed.Seconds()
	totals := &hist{}
	overall := &classResult{}
	for _, class := range []string{classSmall, classLarge} {
		h := &hist{}
		c := &classResult{}
		for _, s := range stats {
			if s.class == class {
				c.Clients++
			}
			h.merge(s.hists[class])
			c.Requests += s.requests[class]
			c.Bytes += s.bytes[class]
			c.Errors += s.errors[class]
			c.Cut += s.cut[class]
		}
		fillRates(c, h, seconds)
		res.Classes[class] = c
		totals.merge(h)
		overall.Clients += c.Clients
		overall.Requests += c.Requests
		overall.Bytes += c.Bytes
		overall.Errors += c.Errors
		overall.Cut += c.Cut
	}
	fillRates(overall, totals, seconds)
	res.Total = overall
	for _, s := range stats {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	return res
}

// addMetrics records the mirror's counters over the window, when both
// scrapes answered.
func (r *results) addMetrics(before, after snapshot) {
	if len(before) > 0 && len(after) > 0 {
		r.MetricsDelta = delta(before, after, followed)
		r.MetricsTotals = map[string]float64{}
		for _, f := range followed {
			r.MetricsTotals[f] = total(r.MetricsDelta, f)
		}
	}
}

func fillRates(c *classResult, h *hist, seconds float64) {
	if seconds > 0 {
		c.RequestsPerSecond = float64(c.Requests) / seconds
		c.BytesPerSecond = float64(c.Bytes) / seconds
	}
	c.MeanSeconds = h.mean()
	c.P50Seconds = h.quantile(0.50)
	c.P95Seconds = h.quantile(0.95)
	c.P99Seconds = h.quantile(0.99)
	c.MaxSeconds = h.max
}

// Markdown is the table the bench prints on stdout and the cloud report
// embeds. It is Markdown rather than a table drawn with box characters
// because it is pasted into bench/results/<version>-<date>.md as it is.
func (r *results) Markdown() string {
	if r.Format == formatOCI {
		return r.ociMarkdown()
	}
	var b strings.Builder
	title := "## KissMirror load generator"
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	fmt.Fprintf(&b, "- mirror: `%s`, %d clients, %.1f s, mix %s (small:large **by client**: %d loop on small files, %d on large)\n",
		r.Mirror, r.Clients, r.Seconds, r.Mix, r.classClients(classSmall), r.classClients(classLarge))
	fmt.Fprintf(&b, "- tree: %d small of %s, %d large of %s\n",
		r.Small.Count, human(float64(r.Small.Size)), r.Large.Count, human(float64(r.Large.Size)))
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | clients | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, class := range []string{classSmall, classLarge} {
		row(&b, class, r.Classes[class])
	}
	row(&b, "**total**", r.Total)
	fmt.Fprintln(&b)
	fmt.Fprint(&b, figureMeaning)
	if r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}

	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

// mirrorCounters is the part of the report that sets the mirror's counters
// beside the clients' figures.
func (r *results) mirrorCounters(b *strings.Builder) {
	if len(r.MetricsTotals) > 0 {
		fmt.Fprintln(b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(b)
		fmt.Fprintln(b, "| series | delta |")
		fmt.Fprintln(b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(b)
		req := r.MetricsTotals["kissmirror_client_requests_total"]
		bytes := r.MetricsTotals["kissmirror_client_response_bytes_total"]
		note := ""
		if r.Total.Cut > 0 {
			note = fmt.Sprintf(" — the mirror counts a request when it answers, so the %d transfers "+
				"the deadline cut are its and not the clients'", r.Total.Cut)
		}
		fmt.Fprintf(b, "- mirror requests %.0f vs client requests %d (%+.0f)%s\n",
			req, r.Total.Requests, req-float64(r.Total.Requests), note)
		fmt.Fprintf(b, "- mirror bytes %s vs client bytes %s (%+.0f B)\n\n", human(bytes), human(float64(r.Total.Bytes)), bytes-float64(r.Total.Bytes))
	}
}

// errorSamples lists the first errors verbatim.
func (r *results) errorSamples(b *strings.Builder) {
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(b, "Errors (first few, verbatim):")
		fmt.Fprintln(b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(b, "- `%s`\n", s)
		}
		fmt.Fprintln(b)
	}
}

// figureMeaning is what a reader of the table must know to read it: each class
// is a fixed set of clients, so each row is a measurement of its own and the
// total row is their sum, not an average of one workload.
const figureMeaning = "" +
	"- **small**: the metadata figure — how many small files the mirror serves per second, and the latency of one, " +
	"while the large clients hold the link busy. This is what a build farm's `simple/` traffic feels.\n" +
	"- **large**: the link figure — the throughput column is what the large clients pulled through the cache; " +
	"that is the number HA design §8 reads against the 10 GbE target. Its latency is the time of a whole file.\n" +
	"- **total**: the two added together. Its throughput is dominated by the large clients and its p50 by the " +
	"small ones; neither class is diluted by the other, because the classes never share a client.\n\n"

func (r *results) classClients(class string) int {
	if c := r.Classes[class]; c != nil {
		return c.Clients
	}
	return 0
}

func row(b *strings.Builder, name string, c *classResult) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "| %s | %d | %d | %.0f | %s | %s | %s | %s | %s | %s | %d |\n",
		name, c.Clients, c.Requests, c.RequestsPerSecond, human(float64(c.Bytes)), bits(c.BytesPerSecond),
		ms(c.P50Seconds), ms(c.P95Seconds), ms(c.P99Seconds), ms(c.MaxSeconds), c.Errors)
}
```

`test/bench/loadgen/run.go`:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"time"
)

func runCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		mirror   = fs.String("mirror", "", "base URL of the mirror's raw repo, e.g. http://host:8080/bench/; with --format oci the mirror itself, e.g. http://host:8080")
		tree     = fs.String("tree", "bench-tree", "directory the seed phase generated (where its manifest is)")
		manifest = fs.String("manifest", "", "manifest to replay; the default is <tree>/manifest.json")
		clients  = fs.Int("clients", 200, "concurrent clients, one keep-alive connection each (HA design §8: at least 200)")
		duration = fs.Duration("duration", 60*time.Second, "how long the clients request")
		mixFlag  = fs.String("mix", "90:10", "small:large share of the clients (90:10 with 200 clients: 180 loop on small files, 20 on large)")
		seed     = fs.Uint64("seed", 1, "seed of the request stream; the same seed asks for the same files")
		timeout  = fs.Duration("request-timeout", 10*time.Minute, "deadline of one request")
		insecure = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it (the self-signed HTTPS leg)")
		label    = fs.String("label", "", "name of this run in the report (the cloud bench uses http and https)")
		metrics  = fs.String("metrics", "", "the mirror's metrics endpoint; the default is <mirror host>/_metrics")
		noScrape = fs.Bool("no-metrics", false, "do not scrape /_metrics around the run")
		out      = fs.String("out", "", "write the results as JSON to this file")
		format   = fs.String("format", formatRaw, "raw (files) or oci (image pulls of the warm set)")
		prefix   = fs.String("prefix", "", "oci: the repo's segment in /v2/<prefix>/<image>; empty for the mirror's default OCI repo")
		platform = fs.String("platform", "linux/amd64", "oci: the platform every pull asks for, or any (one of the image's, at random)")
	)
	if err := fs.Parse(args); err != nil {
		// -h prints the flags and is not a failure; anything else has already
		// been reported by the flag package, usage included.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	if *mirror == "" {
		return fmt.Errorf("loadgen: --mirror is required")
	}
	if *clients < 1 {
		return fmt.Errorf("loadgen: --clients must be at least 1")
	}
	switch *format {
	case formatRaw:
	case formatOCI:
		mixSet := false
		fs.Visit(func(f *flag.Flag) { mixSet = mixSet || f.Name == "mix" })
		if mixSet {
			return fmt.Errorf("loadgen: --mix does not apply to --format oci: a pull is its own mix of manifests and blobs")
		}
		return runOCICmd(ociRunFlags{
			Mirror: *mirror, Tree: *tree, Manifest: *manifest, Prefix: *prefix, Platform: *platform,
			Clients: *clients, Duration: *duration, Seed: *seed, Timeout: *timeout, Insecure: *insecure,
			Label: *label, Metrics: *metrics, Scrape: !*noScrape, Out: *out,
		}, stdout)
	default:
		return fmt.Errorf("loadgen: --format %q is not raw or oci", *format)
	}
	m, err := parseMix(*mixFlag)
	if err != nil {
		return err
	}
	path := *manifest
	if path == "" {
		path = filepath.Join(*tree, "manifest.json")
	}
	man, err := readManifest(path)
	if err != nil {
		return err
	}
	pools := man.byClass()
	small, large := m.counts(*clients)
	if small > 0 && len(pools[classSmall]) == 0 {
		return fmt.Errorf("loadgen: the mix puts %d clients on small files and the manifest holds none", small)
	}
	if large > 0 && len(pools[classLarge]) == 0 {
		return fmt.Errorf("loadgen: the mix puts %d clients on large files and the manifest holds none", large)
	}

	url := *metrics
	if url == "" {
		url = metricsURL(*mirror)
	}

	res, err := load(context.Background(), loadOptions{
		Mirror: *mirror, Manifest: man, Pools: pools, Clients: *clients, Duration: *duration,
		Mix: m, Seed: *seed, Timeout: *timeout, Insecure: *insecure, Label: *label,
		MetricsURL: url, Scrape: !*noScrape,
	}, stdout)
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeJSON(*out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", *out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

type loadOptions struct {
	Mirror     string
	Manifest   *manifest
	Pools      map[string][]seedie
	Clients    int
	Duration   time.Duration
	Mix        mix
	Seed       uint64
	Timeout    time.Duration
	Insecure   bool
	Label      string
	MetricsURL string
	Scrape     bool
}

// clientStats is what one client counted. Each client owns its own, so that
// the measurement never touches a shared cache line; they are folded together
// once the run is over.
type clientStats struct {
	class    string // the class this client loops on for the whole run
	requests map[string]int64
	bytes    map[string]int64
	errors   map[string]int64
	cut      map[string]int64 // requests the deadline cut, whose bytes are still counted
	hists    map[string]*hist
	samples  []string // the first few error messages, verbatim
}

func newClientStats(class string) *clientStats {
	s := &clientStats{
		class:    class,
		requests: map[string]int64{}, bytes: map[string]int64{},
		errors: map[string]int64{}, cut: map[string]int64{}, hists: map[string]*hist{},
	}
	for _, c := range []string{classSmall, classLarge} {
		s.hists[c] = &hist{}
	}
	return s
}

func (s *clientStats) fail(class string, err error) {
	s.errors[class]++
	if len(s.samples) < 3 {
		s.samples = append(s.samples, err.Error())
	}
}

// load is the measurement: Clients goroutines, each with its own connection
// and its own class for the whole run (see mix), asking for a file of that
// class until the duration is up, checking every answer's length and that it
// came from the cache.
//
// The window is exact: the run's context carries the deadline, so a transfer
// still in flight when the duration is up is cut there and the bytes it had
// read are counted. Waiting for it instead would add a drain during which
// fewer and fewer clients are active, and bytes/elapsed would under-report the
// link by whatever that drain cost.
func load(ctx context.Context, o loadOptions, stdout io.Writer) (*results, error) {
	// One request first, outside the measurement: a wrong URL, a mirror that
	// is not up or a cache that was never filled must say so now rather than
	// after a minute of errors.
	probe := newClient(o.Insecure, 1)
	buf := make([]byte, 1<<20)
	pool := o.Pools[classSmall]
	if len(pool) == 0 {
		pool = o.Pools[classLarge]
	}
	if len(pool) == 0 {
		return nil, errors.New("loadgen: the manifest holds no small or large file")
	}
	err := waitCached(ctx, probe, o.Mirror, pool[0], buf, o.Timeout)
	probe.CloseIdleConnections()
	if err != nil {
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --mirror …)", err)
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	classes := o.Mix.split(o.Clients)
	small, large := o.Mix.counts(o.Clients)
	fmt.Fprintf(stdout, "running %d clients for %s against %s (mix %s: %d small, %d large)\n",
		o.Clients, o.Duration, o.Mirror, o.Mix, small, large)
	stats := make([]*clientStats, o.Clients)
	var wg sync.WaitGroup
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	for i := range o.Clients {
		s := newClientStats(classes[i])
		stats[i] = s
		wg.Add(1)
		go func(i int, s *clientStats) {
			defer wg.Done()
			// One connection per client: what "200 concurrent clients" means
			// in the acceptance criterion is 200 sockets, not 200 goroutines
			// sharing a pool.
			c := newClient(o.Insecure, 1)
			defer c.CloseIdleConnections()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			buf := make([]byte, 1<<20)
			class := s.class
			files := o.Pools[class]
			if len(files) == 0 {
				return
			}
			for runCtx.Err() == nil {
				f := files[rnd.IntN(len(files))]
				t0 := time.Now()
				res, err := get(runCtx, c, o.Mirror, f, buf, o.Timeout)
				elapsed := time.Since(t0)
				if err != nil {
					// The deadline: what this request had read is part of the
					// measurement, the request itself is not (it has no
					// latency to report, only a truncated one).
					if runCtx.Err() != nil {
						s.bytes[class] += res.n
						s.cut[class]++
						return
					}
					s.fail(class, err)
					continue
				}
				if res.cache != "hit" {
					s.fail(class, fmt.Errorf("loadgen: %s answered %q, not hit", f.Path, res.cache))
					continue
				}
				s.requests[class]++
				s.bytes[class] += res.n
				s.hists[class].add(elapsed)
			}
		}(i, s)
	}
	wg.Wait()
	elapsed := time.Since(start)

	// The scrape is taken at the deadline: the mirror records a request when
	// its handler finishes, so the last responses of the run (and the ones
	// the deadline cut) may not be in it yet. A few requests out of a run's
	// total; the integration test polls for them rather than tolerating.
	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}

	return assemble(o, stats, start, elapsed, before, after), nil
}
```

`test/bench/loadgen/seed.go`:

```go
package main

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// manifestVersion is the version of the manifest the seed phase writes and
// the run phase reads. A run refuses a manifest it does not know rather than
// guess at its fields.
const manifestVersion = 1

// manifest is the tree the two phases share: what was generated, and every
// file's path, size and class. The run phase needs the sizes to check what it
// was served without touching the tree, which on the cloud bench is on the
// same machine but need not be.
type manifest struct {
	V     int       `json:"v"`
	Seed  uint64    `json:"seed"`
	Small classSpec `json:"small"`
	Large classSpec `json:"large"`
	Files []seedie  `json:"files"`
}

// classSpec is one class of the mix: how many files and how big.
type classSpec struct {
	Count int   `json:"count"`
	Size  int64 `json:"size"`
}

// seedie is one generated file. (Named for what it is rather than "file", so
// that nothing reads as an *os.File.)
type seedie struct {
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	Class string `json:"class"`
}

// byClass splits the manifest into the two request pools of the run phase.
func (m *manifest) byClass() map[string][]seedie {
	out := map[string][]seedie{classSmall: nil, classLarge: nil}
	for _, f := range m.Files {
		out[f.Class] = append(out[f.Class], f)
	}
	return out
}

func seedCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("seed", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		tree        = fs.String("tree", "bench-tree", "directory the generated files live in")
		listen      = fs.String("listen", ":9080", "address the raw upstream is served on (the mirror's bench repo points here)")
		mirror      = fs.String("mirror", "", "base URL of the mirror's raw repo, e.g. http://host:8080/bench/; with --format oci the mirror itself, e.g. http://host:8080 (empty: generate and serve only)")
		smallN      = fs.Int("small", 10000, "number of small files (spec §13.1's metadata mix)")
		smallSize   = fs.String("small-size", "4KiB", "size of a small file")
		largeN      = fs.Int("large", 8, "number of large files")
		largeSize   = fs.String("large-size", "512MiB", "size of a large file")
		seed        = fs.Uint64("seed", 1, "seed of the generator; the same seed gives the same tree")
		concurrency = fs.Int("concurrency", 16, "parallel fills while the cache is being filled")
		sampleN     = fs.Int("verify-sample", 8, "files (oci: pulls) re-requested after the fill to prove they are hits")
		timeout     = fs.Duration("request-timeout", 10*time.Minute, "deadline of one fill request (a large file crosses the link twice)")
		insecure    = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it (the self-signed HTTPS leg)")
		keep        = fs.Bool("keep", false, "keep serving the upstream after the fill, until SIGINT")
		out         = fs.String("out", "", "write the seed report as JSON to this file")
		format      = fs.String("format", formatRaw, "raw (a tree of files and a file server) or oci (generated images and a registry)")
		profile     = fs.String("profile", "profiles/oci.json", "oci: the image shapes to generate (a file, else the copy built into loadgen)")
		copies      = fs.Int("copies", 1, "oci: copies of every image of the profile, each with digests of its own")
		prefix      = fs.String("prefix", "", "oci: the repo's segment in /v2/<prefix>/<image>; empty for the mirror's default OCI repo")
		platform    = fs.String("platform", "all", "oci: the platform the fill pulls, or all")
	)
	if err := fs.Parse(args); err != nil {
		// -h prints the flags and is not a failure; anything else has already
		// been reported by the flag package, usage included.
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	switch *format {
	case formatRaw:
	case formatOCI:
		return seedOCI(ociSeedOptions{
			Tree: *tree, Listen: *listen, Mirror: *mirror, Prefix: *prefix, Profile: *profile, Platform: *platform,
			Seed: *seed, Copies: *copies, Concurrency: *concurrency, Sample: *sampleN, Timeout: *timeout,
			Insecure: *insecure, Keep: *keep, Out: *out,
		}, stdout)
	default:
		return fmt.Errorf("loadgen: --format %q is not raw or oci", *format)
	}
	small, err := parseSize(*smallSize)
	if err != nil {
		return err
	}
	large, err := parseSize(*largeSize)
	if err != nil {
		return err
	}

	m := &manifest{V: manifestVersion, Seed: *seed,
		Small: classSpec{Count: *smallN, Size: small},
		Large: classSpec{Count: *largeN, Size: large}}
	for i := range *smallN {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: small, Class: classSmall})
	}
	for i := range *largeN {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("large/%04d.bin", i), Size: large, Class: classLarge})
	}

	start := time.Now()
	fmt.Fprintf(stdout, "generating %d small (%s) and %d large (%s) files in %s\n",
		*smallN, human(float64(small)), *largeN, human(float64(large)), *tree)
	if err := generate(*tree, m, stdout); err != nil {
		return err
	}
	if err := writeManifest(*tree, m); err != nil {
		return err
	}
	generated := time.Since(start)

	srv, addr, err := serveTree(*tree, *listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "raw upstream on http://%s/ (%d files, %s)\n", addr, len(m.Files), human(float64(m.bytes())))

	report := map[string]any{
		"v": manifestVersion, "phase": "seed", "tree": *tree, "upstream": "http://" + addr + "/",
		"files": len(m.Files), "bytes": m.bytes(), "generate_seconds": generated.Seconds(),
	}

	if *mirror != "" {
		f, err := fill(context.Background(), *mirror, m, *concurrency, *sampleN, *timeout, *insecure, stdout)
		if err != nil {
			return err
		}
		report["fill"] = f
	}
	if *out != "" {
		if err := writeJSON(*out, report); err != nil {
			return err
		}
	}
	if *keep {
		fmt.Fprintln(stdout, "serving the upstream until SIGINT (--keep)")
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		<-ch
	}
	return nil
}

func (m *manifest) bytes() int64 {
	var n int64
	for _, f := range m.Files {
		n += f.Size
	}
	return n
}

// generate writes the tree. A file that is already there with the right size
// is left alone, so that a second seed on a live bench costs nothing: the
// content is a pure function of the seed and the path, so "right size" is
// "right file".
func generate(tree string, m *manifest, stdout io.Writer) error {
	for _, dir := range []string{"small", "large"} {
		if err := os.MkdirAll(filepath.Join(tree, dir), 0o755); err != nil {
			return fmt.Errorf("loadgen: %w", err)
		}
	}
	var written, skipped int
	for _, f := range m.Files {
		p := filepath.Join(tree, filepath.FromSlash(f.Path))
		if st, err := os.Stat(p); err == nil && st.Size() == f.Size {
			skipped++
			continue
		}
		if err := writeDeterministic(p, f.Size, m.Seed, f.Path); err != nil {
			return err
		}
		written++
	}
	fmt.Fprintf(stdout, "generated %d files, %d already there\n", written, skipped)
	return nil
}

// writeDeterministic fills one file with bytes derived from the seed and the
// path, through a temporary file and a rename, so that an interrupted seed
// never leaves a short file that the next run would take for a good one.
func writeDeterministic(p string, size int64, seed uint64, key string) error {
	tmp := p + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	rnd := rand.New(rand.NewPCG(seed, pathSeed(key)))
	buf := make([]byte, 1<<20)
	for remaining := size; remaining > 0; {
		n := int64(len(buf))
		if remaining < n {
			n = remaining
		}
		fillRandom(buf[:n], rnd)
		if _, err := f.Write(buf[:n]); err != nil {
			f.Close()
			os.Remove(tmp)
			return fmt.Errorf("loadgen: %w", err)
		}
		remaining -= n
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("loadgen: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	return nil
}

// pathSeed is the per-file half of the generator's seed: FNV-1a of the path,
// so that two files of the same size never hold the same bytes and a
// deduplicating filesystem cannot flatter the figure.
func pathSeed(key string) uint64 {
	const (
		offset = 14695981039346656037
		prime  = 1099511628211
	)
	h := uint64(offset)
	for i := range len(key) {
		h ^= uint64(key[i])
		h *= prime
	}
	return h
}

func fillRandom(buf []byte, rnd *rand.Rand) {
	i := 0
	for ; i+8 <= len(buf); i += 8 {
		binary.LittleEndian.PutUint64(buf[i:], rnd.Uint64())
	}
	for ; i < len(buf); i++ {
		buf[i] = byte(rnd.Uint32())
	}
}

func writeManifest(tree string, m *manifest) error {
	return writeJSON(filepath.Join(tree, "manifest.json"), m)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("loadgen: %w", err)
	}
	return nil
}

func readManifest(path string) (*manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("loadgen: %w", err)
	}
	var m manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("loadgen: %s: %w", path, err)
	}
	if m.V != manifestVersion {
		return nil, fmt.Errorf("loadgen: %s: manifest version %d, want %d — run the seed phase again", path, m.V, manifestVersion)
	}
	if len(m.Files) == 0 {
		return nil, fmt.Errorf("loadgen: %s: the manifest names no file", path)
	}
	return &m, nil
}

// serveTree is the raw upstream: the generated tree over HTTP/1.1, exactly
// what an upstream of a raw repo looks like (spec §8.5). http.FileServer is
// what answers, so Range, HEAD and conditional requests behave as they do on
// a real file host — and on Linux the bytes leave through sendfile, so the
// upstream is not what the fill measures.
func serveTree(tree, listen string) (*http.Server, string, error) {
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, "", fmt.Errorf("loadgen: listen %s: %w", listen, err)
	}
	fileServer := http.FileServer(http.Dir(tree))
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Everything is opaque bytes: the mirror stores what it is given,
			// and a guessed content type would only be a second thing to
			// compare between the two sides.
			if path.Ext(r.URL.Path) == ".bin" {
				w.Header().Set("Content-Type", "application/octet-stream")
			}
			fileServer.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 30 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "loadgen: upstream:", err)
		}
	}()
	return srv, ln.Addr().String(), nil
}

// fillReport is what the seed phase says about filling the cache.
type fillReport struct {
	Requests int     `json:"requests"`
	Misses   int     `json:"misses"`
	Hits     int     `json:"hits"`
	Bytes    int64   `json:"bytes"`
	Seconds  float64 `json:"seconds"`
	Verified int     `json:"verified"` // files re-requested and answered from the cache
}

// fill pulls every file once through the mirror, so that the run phase
// measures hits and nothing else, and proves as it goes that the mirror is
// really caching: the first request for a file must say miss (or hit, when a
// previous seed already filled it), and a sample is asked a second time and
// must say hit. Without that check a mirror that proxied every byte would
// produce a perfectly good-looking benchmark of its upstream.
func fill(ctx context.Context, mirror string, m *manifest, concurrency, sampleN int, timeout time.Duration, insecure bool, stdout io.Writer) (*fillReport, error) {
	if concurrency < 1 {
		concurrency = 1
	}
	client := newClient(insecure, concurrency)
	defer client.CloseIdleConnections()

	start := time.Now()
	var (
		misses, hits atomic.Int64
		bytes        atomic.Int64
		done         atomic.Int64
		failed       atomic.Pointer[error]
		wg           sync.WaitGroup
		work         = make(chan seedie)
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	for range concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, 1<<20)
			for f := range work {
				res, err := get(ctx, client, mirror, f, buf, timeout)
				if err != nil {
					if failed.CompareAndSwap(nil, &err) {
						cancel()
					}
					return
				}
				switch res.cache {
				case "miss":
					misses.Add(1)
				case "hit":
					hits.Add(1)
				default:
					err := fmt.Errorf("loadgen: %s: the mirror answered %q, not a cached copy: a fill must end cached", f.Path, res.cache)
					if failed.CompareAndSwap(nil, &err) {
						cancel()
					}
					return
				}
				bytes.Add(res.n)
				if n := done.Add(1); n%1000 == 0 {
					fmt.Fprintf(stdout, "  filled %d/%d files\n", n, len(m.Files))
				}
			}
		}()
	}
	for _, f := range m.Files {
		select {
		case work <- f:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	if p := failed.Load(); p != nil {
		return nil, *p
	}

	rep := &fillReport{
		Requests: len(m.Files), Misses: int(misses.Load()), Hits: int(hits.Load()),
		Bytes: bytes.Load(), Seconds: time.Since(start).Seconds(),
	}
	if rep.Misses == 0 && rep.Hits == 0 {
		return nil, errors.New("loadgen: the fill pulled nothing")
	}

	// The sample: ask again, and this time only "hit" will do. Small files are
	// sampled with a GET, large ones with a HEAD, because re-reading half a
	// gigabyte to learn one header is a waste of the link.
	byClass := m.byClass()
	verified := 0
	buf := make([]byte, 1<<20)
	for _, f := range sampleOf(byClass[classSmall], sampleN) {
		if err := waitCached(ctx, client, mirror, f, buf, timeout); err != nil {
			return nil, err
		}
		verified++
	}
	for _, f := range byClass[classLarge] {
		if err := waitCached(ctx, client, mirror, f, nil, timeout); err != nil {
			return nil, err
		}
		verified++
	}
	rep.Verified = verified
	fmt.Fprintf(stdout, "filled %d files (%d miss, %d already cached), %s in %.1f s; %d re-checked and served from the cache\n",
		rep.Requests, rep.Misses, rep.Hits, human(float64(rep.Bytes)), rep.Seconds, rep.Verified)
	return rep, nil
}

// cacheSettle is how long waitCached gives the mirror to finish committing a
// file that was just filled, and the interval between its attempts.
// They are variables so that the tests can shorten the wait; nothing else
// writes them.
var (
	cacheSettle   = 5 * time.Second
	cacheInterval = 100 * time.Millisecond
)

// waitCached asks for a file that has just been filled and insists on "hit".
// It retries for a few seconds because the fill publishes the last bytes to
// the client before it commits the object (spec §4.5, §6.6: rename, sidecar,
// stamp — in that order, after the body): a request that arrives in that
// window finds nothing held and is proxied, which is correct behaviour and
// would be a false alarm here. A file that is still not a hit after that is
// a real one: the mirror is not caching what it serves.
//
// buf is the read buffer of a GET; a nil buf asks with a HEAD instead, which
// is what large files are checked with.
func waitCached(ctx context.Context, c *http.Client, mirror string, f seedie, buf []byte, timeout time.Duration) error {
	deadline := time.Now().Add(cacheSettle)
	for attempt := 1; ; attempt++ {
		var state string
		var err error
		if buf != nil {
			var res result
			res, err = get(ctx, c, mirror, f, buf, timeout)
			state = res.cache
		} else {
			state, err = head(ctx, c, mirror, f, timeout)
		}
		if err != nil {
			return err
		}
		if state == "hit" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("loadgen: %s was filled and asked again %d times over %s, and the mirror still says %q, not hit",
				f.Path, attempt, cacheSettle, state)
		}
		select {
		case <-time.After(cacheInterval):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// sampleOf takes up to n entries spread across the slice, not the first n:
// the first files of a tree are the ones a bug is least likely to hide in.
func sampleOf(files []seedie, n int) []seedie {
	if n <= 0 || len(files) == 0 {
		return nil
	}
	if n >= len(files) {
		return files
	}
	out := make([]seedie, 0, n)
	step := len(files) / n
	for i := 0; i < len(files) && len(out) < n; i += step {
		out = append(out, files[i])
	}
	return out
}

// newClient is one HTTP/1.1 client with keep-alive. HTTP/2 is off on purpose:
// the acceptance figure of HA design §8 is about one connection per client
// carrying bytes through sendfile, and h2 would multiplex the whole run onto
// one connection and measure something else.
func newClient(insecure bool, conns int) *http.Client {
	if conns < 1 {
		conns = 1
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil, // never a proxy: the mirror is the thing being measured
			MaxIdleConns:        conns,
			MaxIdleConnsPerHost: conns,
			MaxConnsPerHost:     conns,
			IdleConnTimeout:     90 * time.Second,
			// One read syscall per mebibyte rather than per 4 KiB. At
			// 1.25 GB/s the default buffer costs the client ~300 000 reads a
			// second, and the client is the one machine that must not be the
			// bottleneck; 200 clients × 1 MiB is nothing on the bench node.
			ReadBufferSize:     1 << 20,
			DisableCompression: true, // the bodies are random bytes; compression would only cost CPU
			ForceAttemptHTTP2:  false,
			TLSClientConfig:    &tls.Config{InsecureSkipVerify: insecure}, //nolint:gosec // the bench certificate is self-signed on purpose
			DialContext:        (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		},
	}
}

// result is one answered request. n is the number of body bytes read, which a
// failed request reports too: a transfer the run's deadline cut has carried
// real bytes over the link, and they belong in the throughput.
type result struct {
	n     int64
	cache string
}

// sink counts the bytes of a body and throws them away.
//
// It deliberately does NOT implement io.ReaderFrom. io.Discard does, and
// io.CopyBuffer hands the whole copy to a ReaderFrom, ignoring the caller's
// buffer: the body is then read in 8 KiB pieces from Discard's own pool. With
// this type the 1 MiB buffer below is the one the reads use.
type sink struct{ n int64 }

func (s *sink) Write(p []byte) (int, error) {
	s.n += int64(len(p))
	return len(p), nil
}

// get fetches one file through the mirror and checks that what arrived is
// what the manifest says is there. The body is read into a reused buffer and
// dropped: the bytes are the measurement, not the content.
func get(ctx context.Context, c *http.Client, mirror string, f seedie, buf []byte, timeout time.Duration) (result, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, join(mirror, f.Path), nil)
	if err != nil {
		return result{}, fmt.Errorf("loadgen: %w", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return result{}, fmt.Errorf("loadgen: get %s: %w", f.Path, err)
	}
	defer resp.Body.Close()
	var dst sink
	n, err := io.CopyBuffer(&dst, resp.Body, buf)
	if err != nil {
		return result{n: n}, fmt.Errorf("loadgen: read %s: %w", f.Path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return result{}, fmt.Errorf("loadgen: get %s: status %d", f.Path, resp.StatusCode)
	}
	if n != f.Size {
		return result{}, fmt.Errorf("loadgen: get %s: %d bytes, want %d", f.Path, n, f.Size)
	}
	return result{n: n, cache: resp.Header.Get(cacheHeader)}, nil
}

func head(ctx context.Context, c *http.Client, mirror string, f seedie, timeout time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, join(mirror, f.Path), nil)
	if err != nil {
		return "", fmt.Errorf("loadgen: %w", err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("loadgen: head %s: %w", f.Path, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("loadgen: head %s: status %d", f.Path, resp.StatusCode)
	}
	if got := resp.ContentLength; got >= 0 && got != f.Size {
		return "", fmt.Errorf("loadgen: head %s: Content-Length %d, want %d", f.Path, got, f.Size)
	}
	return resp.Header.Get(cacheHeader), nil
}

// cacheHeader is what the mirror says about every answer (spec §6.8). The
// constant is repeated here rather than imported: the load generator is built
// and cross-compiled on its own, and a benchmark client that needed the
// product's packages to compile would be a benchmark of the build.
const cacheHeader = "X-KissMirror-Cache"

func join(base, p string) string {
	if base == "" {
		return p
	}
	if base[len(base)-1] == '/' {
		return base + p
	}
	return base + "/" + p
}
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: clean, `ok`.

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/oci_run_test.go test/bench/loadgen/oci_seed_test.go test/bench/loadgen/oci_run.go test/bench/loadgen/oci_seed.go test/bench/loadgen/report.go test/bench/loadgen/run.go test/bench/loadgen/seed.go
git commit -F - <<'EOF'
feat(bench): seed --format oci and run --format oci: --format (raw by default), --profile, --copies, --prefix and --platform on the existing phases; the oci fill pulls every platform of every warm image through the mirror with blob digests checked, then pulls a sample again and requires a hit on every blob; the oci run pulls random warm images for the duration and reports manifest and blob rows, pull-equivalents per second (blob bytes per second over the mean pull of the set), whole pulls per second, each image's pulls, times and bytes, warnings when an image completed no pull or the deadline cut more than a tenth of the blob bytes, the format and the profile; --mix is refused with --format oci

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 5: The cold phase

**Files:**
- Create: `test/bench/loadgen/cold_test.go`
- Create: `test/bench/loadgen/cold.go`
- Modify (whole file given): `test/bench/loadgen/main.go`
- Modify (whole file given): `test/bench/loadgen/oci_run.go`

**Interfaces:**
- Consumes: Tasks 1–4 (`writeSet`, the registry and its counts, the puller, `runOCI`'s metrics scrape).
- Produces: `coldCmd(args []string, stdout, stderr io.Writer) error` and the `cold` phase in `main.go`'s dispatch and usage; `nextRound(t *ociTree) int`; `coldResults` (its JSON is what `report.py` reads in Task 7).

Spec §5.2: generate the round if missing (default: the next one), serve the tree, `storm` or `spread` (at most one client per image), per-pull times, bytes both ways, fetches per path from the registry's counts: more than one GET fails, zero GETs fails as "already cached" unless pulls failed, in which case the failure is the error.

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/cold_test.go`:

```go
package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (f *ociFixture) cold(t *testing.T, extra ...string) (*coldResults, string, error) {
	t.Helper()
	out := filepath.Join(f.dir, "cold.json")
	os.Remove(out)
	var log strings.Builder
	args := append([]string{"--profile", f.profile, "--tree", f.tree, "--listen", f.listen,
		"--mirror", f.mirror.URL, "--no-metrics", "--out", out}, extra...)
	err := coldCmd(args, &log, testLog{t})
	b, rerr := os.ReadFile(out)
	if rerr != nil {
		return nil, log.String(), err
	}
	var r coldResults
	if jerr := json.Unmarshal(b, &r); jerr != nil {
		t.Fatal(jerr)
	}
	return &r, log.String(), err
}

// TestColdStormFetchesEachBlobOnce: ten clients pull each image of a fresh
// round at once through a mirror that deduplicates; every pull succeeds,
// every blob the pulls named was fetched from the registry once, and the
// phase passes. The round is generated beside the warm set, which stays.
func TestColdStormFetchesEachBlobOnce(t *testing.T) {
	f := newOCIFixture(t, "", false)
	if _, err := f.seed(t); err != nil {
		t.Fatal(err)
	}
	r, log, err := f.cold(t, "--clients", "10")
	if err != nil {
		t.Fatalf("cold: %v\n%s", err, log)
	}
	// Two images with linux/amd64: solo (a config and three layers) and duo
	// (a config and two).
	if r.Pulls != 20 || r.Failed != 0 || r.Images != 2 || r.Shape != shapeStorm || r.Round != 1 {
		t.Errorf("cold = %d pulls, %d failed, %d images, shape %s, round %d", r.Pulls, r.Failed, r.Images, r.Shape, r.Round)
	}
	if r.Blobs != 7 || r.FetchesPerBlob["1"] != 7 || len(r.FetchesPerBlob) != 1 || len(r.OverFetched) != 0 {
		t.Errorf("fetches per blob %v over %d blobs, over-fetched %v; want 7 blobs fetched once", r.FetchesPerBlob, r.Blobs, r.OverFetched)
	}
	if r.ClientBytes <= r.RegistryBytes || r.RegistryBytes == 0 || r.PullP50Seconds <= 0 || r.PullMaxSeconds < r.PullP95Seconds {
		t.Errorf("bytes %d to the clients, %d from the registry; pull times %v %v %v",
			r.ClientBytes, r.RegistryBytes, r.PullP50Seconds, r.PullP95Seconds, r.PullMaxSeconds)
	}
	for _, want := range []string{"oci cold — storm", "every blob once", "1 GET × 7 blobs", "| pulls | failed |"} {
		if !strings.Contains(log, want) {
			t.Errorf("the report does not hold %q:\n%s", want, log)
		}
	}
	tr, err := readOCITree(filepath.Join(f.tree, "manifest.json"), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.imagesOf(warmSet)) != 2 || len(tr.imagesOf("cold1")) != 2 || tr.Sets["cold1"].Profile != "tiny" {
		t.Errorf("the tree holds %d warm and %d cold1 images, sets %v", len(tr.imagesOf(warmSet)), len(tr.imagesOf("cold1")), tr.Sets)
	}

	if !strings.Contains(log, "never pulled through this mirror before") || r.TagHeads+r.DigestHeads+r.BlobHeads != 0 {
		t.Errorf("a cold round: heads %d/%d/%d\n%s", r.TagHeads, r.DigestHeads, r.BlobHeads, log)
	}
}

// TestColdFailsOnARoundAlreadyCached: the same round measured twice on one
// mirror is a warm measurement under a cold heading. Every path it names
// was answered no GET, and the phase fails and says to use a new round.
func TestColdFailsOnARoundAlreadyCached(t *testing.T) {
	f := newOCIFixture(t, "", false)
	if _, _, err := f.cold(t, "--clients", "2"); err != nil {
		t.Fatal(err)
	}
	r, log, err := f.cold(t, "--clients", "2", "--round", "1")
	if err == nil || !strings.Contains(err.Error(), "already cached") || !strings.Contains(err.Error(), "--round") {
		t.Fatalf("round 1 again: %v", err)
	}
	// Two images: a tag, a config and three layers; a tag, a platform
	// manifest, a config and two layers. Ten paths.
	if r == nil || r.Unfetched != 10 || r.FetchesPerBlob["0"] != 7 || len(r.Warnings) == 0 {
		t.Fatalf("results %+v", r)
	}
	if strings.Contains(log, "never pulled through this mirror before") || !strings.Contains(log, "not cold figures") {
		t.Errorf("the report of a cached round:\n%s", log)
	}
}

// TestColdChoosesTheNextRound: without --round, the phase takes one more
// than the highest round of the tree, so a second measurement is cold.
func TestColdChoosesTheNextRound(t *testing.T) {
	f := newOCIFixture(t, "", false)
	for want := 1; want <= 2; want++ {
		r, log, err := f.cold(t, "--clients", "2", "--platform", "any")
		if err != nil || r.Round != want || r.Unfetched != 0 || r.FetchesPerBlob["0"] != 0 {
			t.Fatalf("round %d: %v, %+v\n%s", want, err, r, log)
		}
	}
	r, _, err := f.cold(t, "--clients", "2", "--round", "7")
	if err != nil || r.Round != 7 {
		t.Fatalf("an explicit round: %v, %+v", err, r)
	}
	tr, err := readOCITree(filepath.Join(f.tree, "manifest.json"), false)
	if err != nil {
		t.Fatal(err)
	}
	if got := nextRound(tr); got != 8 {
		t.Errorf("after rounds 1, 2 and 7 the next round is %d, want 8", got)
	}
}

// TestColdFailsOnADuplicateFetch: a mirror that fetches every request from
// the upstream is a deduplication failure, reported per object, and the phase
// fails after writing its results.
func TestColdFailsOnADuplicateFetch(t *testing.T) {
	f := newOCIFixture(t, "", true)
	r, log, err := f.cold(t, "--clients", "3")
	if err == nil || !strings.Contains(err.Error(), "more than once") {
		t.Fatalf("cold against a mirror that does not deduplicate: %v", err)
	}
	if r == nil || len(r.OverFetched) == 0 || r.FetchesPerBlob["3"] != 7 {
		t.Fatalf("results %+v", r)
	}
	for _, o := range r.OverFetched {
		if o.GETs != 3 || !strings.HasPrefix(o.Path, "/v2/cold1/") {
			t.Errorf("over-fetched %+v", o)
		}
	}
	if !strings.Contains(log, "deduplication failure") {
		t.Errorf("the report does not name the failure:\n%s", log)
	}
}

// TestColdSpread: the round dealt to the clients, each image pulled once.
func TestColdSpread(t *testing.T) {
	f := newOCIFixture(t, "", false)
	r, log, err := f.cold(t, "--clients", "3", "--shape", "spread", "--cold-copies", "2")
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if r.Pulls != 4 || r.Failed != 0 || r.FetchesPerBlob["1"] != 14 || r.Copies != 2 || r.ActiveClients != 3 || len(r.Warnings) != 0 {
		t.Errorf("spread = %d pulls, %d failed, fetches %v, copies %d, active %d, warnings %v",
			r.Pulls, r.Failed, r.FetchesPerBlob, r.Copies, r.ActiveClients, r.Warnings)
	}
}

// With more clients than images, spread pulls with one client per image
// and says how many it was asked for.
func TestColdSpreadWithMoreClientsThanImages(t *testing.T) {
	f := newOCIFixture(t, "", false)
	r, log, err := f.cold(t, "--clients", "20", "--shape", "spread")
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if r.Clients != 20 || r.ActiveClients != 2 || r.Pulls != 2 || len(r.Warnings) != 1 {
		t.Errorf("clients %d, active %d, pulls %d, warnings %v", r.Clients, r.ActiveClients, r.Pulls, r.Warnings)
	}
	if !strings.Contains(log, "20 clients asked for, 2 pulled") || !strings.Contains(log, "**Warning**") {
		t.Errorf("the report:\n%s", log)
	}
}

// A client that fails fails the phase, and the flags are checked first.
func TestColdRefuses(t *testing.T) {
	f := newOCIFixture(t, "", false)
	r, _, err := f.cold(t, "--clients", "2", "--mirror", "http://127.0.0.1:1", "--request-timeout", "2s")
	if err == nil || r == nil || r.Failed != r.Pulls || r.Pulls == 0 || len(r.ErrorSamples) == 0 {
		t.Errorf("a mirror that is not there: %v, %+v", err, r)
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"mirror": {[]string{"--tree", f.tree}, "--mirror is required"},
		"round":  {[]string{"--mirror", "http://x", "--round", "-1"}, "--round"},
		"repo":   {[]string{"--mirror", "http://x:8080/bench/"}, "has a path"},
		"shape":  {[]string{"--mirror", "http://x", "--shape", "flood"}, "storm or spread"},
		"plat":   {[]string{"--mirror", "http://x", "--tree", f.tree, "--profile", f.profile, "--platform", "linux/s390x"}, "no image of round"},
	} {
		if err := coldCmd(c.args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if err := dispatch([]string{"cold", "-h"}, io.Discard, io.Discard); err != nil {
		t.Errorf("cold -h: %v", err)
	}
}

// TestColdThroughTheWrongPrefixIsAFailureNotACachedRound: every tag answered
// 404 because the mirror serves the repo under a prefix the phase was not
// given. Nothing was answered, so nothing was cached: the phase reports the
// failed pulls and the routing advice, not "already cached", and does not
// claim the round was cold either.
func TestColdThroughTheWrongPrefixIsAFailureNotACachedRound(t *testing.T) {
	f := newOCIFixture(t, "bench-oci", false)
	r, log, err := f.cold(t, "--clients", "2")
	if err == nil || strings.Contains(err.Error(), "already cached") || !strings.Contains(err.Error(), "pulls failed") {
		t.Fatalf("cold without the mirror's prefix: %v", err)
	}
	if r == nil || r.Failed != r.Pulls || r.Pulls == 0 || r.Unfetched != 0 || len(r.Warnings) != 0 {
		t.Fatalf("results %+v", r)
	}
	if !strings.Contains(r.ErrorSamples[0], "seed registry") || !strings.Contains(r.ErrorSamples[0], "--prefix") {
		t.Errorf("the error does not give the routing advice: %s", r.ErrorSamples[0])
	}
	if strings.Contains(log, "already cached") || strings.Contains(log, "never pulled through this mirror before") ||
		!strings.Contains(log, "pulls failed") {
		t.Errorf("the report:\n%s", log)
	}
}

// TestColdClassifiesHeads: a HEAD on a tag is a revalidation, one on a
// manifest by digest or a blob is counted apart; paths of other
// repositories are not the round's.
func TestColdClassifiesHeads(t *testing.T) {
	im := ociImage{Repository: "cold1/solo-1", Tag: "v1"}
	blob := "/v2/cold1/solo-1/blobs/sha256:" + strings.Repeat("a", 64)
	counts := map[string]int{
		"HEAD /v2/cold1/solo-1/manifests/v1":                                2,
		"HEAD /v2/cold1/solo-1/manifests/sha256:" + strings.Repeat("b", 64): 3,
		"HEAD " + blob:                      5,
		"HEAD /v2/warm/solo-1/manifests/v1": 7,
		"GET " + blob:                       1,
		"GET /v2/cold1/solo-1/manifests/v1": 2,
	}
	r := &coldResults{}
	r.fetches([]ociImage{im}, map[string]bool{blob: true, "/v2/cold1/solo-1/manifests/v1": true}, counts)
	if r.TagHeads != 2 || r.DigestHeads != 3 || r.BlobHeads != 5 {
		t.Errorf("heads on tags %d, manifests by digest %d, blobs %d; want 2, 3 and 5", r.TagHeads, r.DigestHeads, r.BlobHeads)
	}
	if len(r.OverFetched) != 1 || r.OverFetched[0].Path != "/v2/cold1/solo-1/manifests/v1" || r.Unfetched != 0 || r.FetchesPerBlob["1"] != 1 {
		t.Errorf("over-fetched %v, unfetched %d, per blob %v", r.OverFetched, r.Unfetched, r.FetchesPerBlob)
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test -count=1 ./test/bench/loadgen/`
Expected: FAIL — `undefined: coldCmd`.

- [ ] **Step 3: Write the code**

`test/bench/loadgen/cold.go`:

```go
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The cold phase (bench OCI spec §5.2): images the mirror has never seen,
// pulled by many clients at once while the registry is serving. The warm run
// answers "how many runners does a warm node serve"; this one answers "what
// does a pull storm on images nobody has cached do" — how fast the mirror
// fills, whether it fetches each blob from the upstream once however many
// clients ask for it, and what a client waits while fills are in flight.
// Cold is where images differ most from raw files.

// Shapes of the cold phase.
const (
	// shapeStorm: every client pulls the same image at once, image after
	// image. The deduplication path: N clients, one fill per blob.
	shapeStorm = "storm"
	// shapeSpread: the cold set is dealt round-robin to the clients and
	// each pulls its own images, all at once. The fill-throughput path.
	shapeSpread = "spread"
)

// coldFollowed are the mirror's counters the cold phase reports: the
// client-facing ones run follows, and the upstream side, which is where a
// fill shows — requests and bytes to the registry, and the readers that
// joined a download already in flight instead of starting their own.
var coldFollowed = append(append([]string{}, followed...),
	"kissmirror_upstream_requests_total",
	"kissmirror_upstream_bytes_total",
	"kissmirror_download_readers_coalesced_total",
)

// coldResults is what the cold phase measured.
type coldResults struct {
	V        int    `json:"v"`
	Phase    string `json:"phase"`
	Format   string `json:"format"`
	Profile  string `json:"profile"`
	Label    string `json:"label,omitempty"`
	Mirror   string `json:"mirror"`
	Prefix   string `json:"prefix,omitempty"`
	Platform string `json:"platform"`
	Shape    string `json:"shape"`
	Round    int    `json:"round"`
	Copies   int    `json:"copies"`
	Images   int    `json:"images"`
	Clients  int    `json:"clients"` // as asked
	// ActiveClients are the clients that pulled: all of them in a storm,
	// at most one per image when the set is spread.
	ActiveClients int       `json:"active_clients"`
	StartedAt     time.Time `json:"started_at"`
	Seconds       float64   `json:"seconds"` // the wall time of the shape

	Pulls          int     `json:"pulls"`
	Failed         int     `json:"failed"`
	PullP50Seconds float64 `json:"pull_p50_seconds"`
	PullP95Seconds float64 `json:"pull_p95_seconds"`
	PullMaxSeconds float64 `json:"pull_max_seconds"`

	ClientBytes            int64   `json:"client_bytes"`
	RegistryBytes          int64   `json:"registry_bytes"`
	ClientBytesPerSecond   float64 `json:"client_bytes_per_second"`
	RegistryBytesPerSecond float64 `json:"registry_bytes_per_second"`

	// Blobs are the distinct configs and layers the pulls named, and
	// FetchesPerBlob how many of them the registry answered a GET for how
	// many times ("1": every blob once is the only good answer, "0" is a
	// blob the mirror already held, "2" a deduplication bug).
	Blobs          int            `json:"blobs"`
	FetchesPerBlob map[string]int `json:"fetches_per_blob"`
	// OverFetched lists every path of the round the registry answered more
	// than one GET for: blobs, manifests by digest, and tags, which are
	// allowed one GET and any number of HEADs (OCI spec §6.3).
	OverFetched []overFetch `json:"over_fetched,omitempty"`
	// Unfetched counts the paths the pulls named (tags, manifests by
	// digest, blobs) that the registry never answered a GET for: the mirror
	// held them already, so the round was not cold and its figures are warm
	// ones. The phase fails on it.
	Unfetched int `json:"unfetched"`
	// The HEADs the registry answered on the round's paths, by kind: on a
	// tag it is the mirror revalidating it (allowed in any number, OCI spec
	// §6.3); on a manifest by digest or a blob it is something else, reported
	// and not failed.
	TagHeads    int `json:"tag_heads"`
	DigestHeads int `json:"digest_manifest_heads"`
	BlobHeads   int `json:"blob_heads"`

	Warnings []string `json:"warnings"`

	ErrorSamples  []string           `json:"error_samples,omitempty"`
	MetricsDelta  []sample           `json:"metrics_delta,omitempty"`
	MetricsTotals map[string]float64 `json:"metrics_totals,omitempty"`
}

type overFetch struct {
	Path string `json:"path"`
	GETs int    `json:"gets"`
}

func coldCmd(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("cold", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		tree     = fs.String("tree", "bench-tree", "directory the images live in; the round is generated into it when missing")
		profile  = fs.String("profile", "profiles/oci.json", "the image shapes of the cold set (a file, else the copy built into loadgen)")
		seed     = fs.Uint64("seed", 1, "seed of the generator and of the clients' platform choice")
		round    = fs.Int("round", 0, "the cold round: repositories cold<R>/<name>-<c>, digests no other round has; 0 (the default) is one more than the highest round the tree holds")
		copies   = fs.Int("cold-copies", 1, "copies of every image of the profile in the round")
		listen   = fs.String("listen", ":9080", "address the registry is served on (the mirror's oci repo points here)")
		mirror   = fs.String("mirror", "", "the mirror's base URL, e.g. http://host:8080")
		prefix   = fs.String("prefix", "", "the repo's segment in /v2/<prefix>/<image>; empty for the mirror's default OCI repo")
		platform = fs.String("platform", "linux/amd64", "the platform every pull asks for, or any (one of the image's, at random)")
		shape    = fs.String("shape", shapeStorm, "storm (every client pulls the same image at once, image after image) or spread (the set dealt round-robin, all at once)")
		clients  = fs.Int("clients", 20, "concurrent clients, three connections each")
		timeout  = fs.Duration("request-timeout", 10*time.Minute, "deadline of one request (a cold layer crosses two links)")
		insecure = fs.Bool("insecure", false, "accept the mirror's certificate without verifying it")
		label    = fs.String("label", "", "name of this measurement in the report")
		metrics  = fs.String("metrics", "", "the mirror's metrics endpoint; the default is <mirror>/_metrics")
		noScrape = fs.Bool("no-metrics", false, "do not scrape /_metrics around the phase")
		out      = fs.String("out", "", "write the results as JSON to this file")
	)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return errFlags
	}
	switch {
	case *mirror == "":
		return fmt.Errorf("loadgen: --mirror is required")
	case *clients < 1:
		return fmt.Errorf("loadgen: --clients must be at least 1")
	case *round < 0:
		return fmt.Errorf("loadgen: --round must be at least 1 (or 0 for the next round of the tree)")
	case *shape != shapeStorm && *shape != shapeSpread:
		return fmt.Errorf("loadgen: --shape %q is not storm or spread", *shape)
	}
	if err := checkOCIMirror(*mirror); err != nil {
		return err
	}
	p, err := readProfile(*profile)
	if err != nil {
		return err
	}
	if *round == 0 {
		existing, err := readOCITree(filepath.Join(*tree, "manifest.json"), true)
		if err != nil {
			return err
		}
		*round = nextRound(existing)
	}
	set := coldSet(*round)
	fmt.Fprintf(stdout, "generating round %d (%d cop%s of profile %s) in %s\n", *round, *copies, plural(*copies, "y", "ies"), p.name, *tree)
	t, err := writeSet(*tree, p, *seed, set, *copies, stdout)
	if err != nil {
		return err
	}
	images := withPlatform(t.imagesOf(set), *platform)
	if len(images) == 0 {
		return fmt.Errorf("loadgen: no image of round %d has the platform %s", *round, *platform)
	}
	reg := newSeedRegistry(*tree, t)
	srv, addr, err := serveRegistry(reg, *listen)
	if err != nil {
		return err
	}
	defer srv.Close()
	fmt.Fprintf(stdout, "registry on http://%s/v2/ (the whole tree)\n", addr)

	url := *metrics
	if url == "" {
		url = metricsURL(*mirror)
	}
	res, err := cold(context.Background(), coldOptions{
		Pull: pullOptions{Mirror: *mirror, Prefix: *prefix, Timeout: *timeout, VerifyBlobs: true, Insecure: *insecure,
			MissHint: hintUpstream},
		Registry: reg, Images: images, Platform: *platform, Shape: *shape, Clients: *clients, Seed: *seed,
		MetricsURL: url, Scrape: !*noScrape,
	}, stdout)
	if err != nil {
		return err
	}
	res.Profile, res.Label, res.Round, res.Copies = p.name, *label, *round, *copies
	if res.cached() {
		res.Warnings = append(res.Warnings, fmt.Sprintf("round %d was already cached on this mirror: %d paths never reached "+
			"the registry, so these are warm figures; use a new --round, or omit it (the next round is chosen from the tree)",
			res.Round, res.Unfetched))
	}
	if *out != "" {
		if err := writeJSON(*out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", *out)
	}
	fmt.Fprint(stdout, res.Markdown())
	if res.Failed > 0 || len(res.OverFetched) > 0 {
		return fmt.Errorf("loadgen: cold: %d of %d pulls failed and %d objects were fetched from the registry more than once",
			res.Failed, res.Pulls, len(res.OverFetched))
	}
	if res.cached() {
		return fmt.Errorf("loadgen: cold: round %d was already cached on this mirror (%d paths never reached the registry): "+
			"use a new --round, or omit it", res.Round, res.Unfetched)
	}
	return nil
}

// cached reports whether the round was already on the mirror: paths that
// were answered and never reached the registry. It is only said of a phase in
// which every pull succeeded: when pulls failed, the failure is what happened
// (a routing mistake, a mirror that cannot reach the registry), and a round
// that nobody could pull is not a cached one.
func (r *coldResults) cached() bool { return r.Unfetched > 0 && r.Failed == 0 }

// nextRound is one more than the highest cold round the tree holds, 1 for a
// tree with none. The tree lives with the client, so a second measurement
// gets an unseen round by default; a mirror that already holds the round
// anyway (an old mirror, a fresh tree) is caught by the unfetched check.
func nextRound(t *ociTree) int {
	highest := 0
	for set := range t.Sets {
		if n, err := strconv.Atoi(strings.TrimPrefix(set, "cold")); err == nil && strings.HasPrefix(set, "cold") {
			highest = max(highest, n)
		}
	}
	return highest + 1
}

// withPlatform keeps the images that have the platform, or all of them for
// "any".
func withPlatform(images []ociImage, platform string) []ociImage {
	if platform == "any" {
		return images
	}
	var out []ociImage
	for _, im := range images {
		for _, p := range im.Platforms {
			if p.Platform == platform {
				out = append(out, im)
				break
			}
		}
	}
	return out
}

type coldOptions struct {
	Pull       pullOptions
	Registry   *seedRegistry
	Images     []ociImage
	Platform   string
	Shape      string
	Clients    int
	Seed       uint64
	MetricsURL string
	Scrape     bool
}

// coldTally is what the clients report, under one lock: a cold phase is
// minutes of large transfers, and a lock per whole pull costs nothing.
type coldTally struct {
	mu      sync.Mutex
	times   hist
	pulls   int
	failed  int
	bytes   int64
	samples []string
	pulled  map[string]bool // blob and manifest paths the pulls named, by registry path
}

func (c *coldTally) add(elapsed time.Duration, n int64, err error, paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pulls++
	c.bytes += n
	for _, p := range paths {
		c.pulled[p] = true
	}
	if err != nil {
		c.failed++
		if len(c.samples) < 10 {
			c.samples = append(c.samples, err.Error())
		}
		return
	}
	c.times.add(elapsed)
}

// cold runs one shape and reads what the registry was asked.
func cold(ctx context.Context, o coldOptions, stdout io.Writer) (*coldResults, error) {
	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the phase goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}
	sentBefore := o.Registry.bytesSent()

	// Spread deals the images to the clients: with more clients than images
	// the others would sit idle and the figure would claim them, so only as
	// many clients as images pull, and the report says so.
	active := o.Clients
	var warnings []string
	if o.Shape == shapeSpread && active > len(o.Images) {
		active = len(o.Images)
		warnings = append(warnings, fmt.Sprintf("spread deals one image per client: %d clients were asked for and %d pulled, "+
			"one per image of the round (raise --cold-copies for more)", o.Clients, active))
	}
	pullers := make([]*puller, active)
	rnds := make([]*rand.Rand, active)
	for i := range pullers {
		pullers[i] = newPuller(o.Pull)
		rnds[i] = rand.New(rand.NewPCG(o.Seed, uint64(i)))
	}
	defer func() {
		for _, p := range pullers {
			p.close()
		}
	}()
	tally := &coldTally{pulled: map[string]bool{}}
	one := func(i int, im *ociImage) {
		platform := platformOf(im, o.Platform, rnds[i])
		var n int64
		var paths []string
		t0 := time.Now()
		err := pullers[i].pull(ctx, im, platform, func(f fetch) {
			n += f.N
			if f.Err != nil {
				// Only an answered path says where the mirror got it
				// from: a failed one reached nothing, cached or not.
				return
			}
			switch {
			case f.Class == classBlob:
				paths = append(paths, "/v2/"+im.Repository+"/blobs/"+f.Digest)
			case f.Digest == im.Digest:
				// The tag's document is asked for by tag.
				paths = append(paths, "/v2/"+im.Repository+"/manifests/"+im.Tag)
			default:
				paths = append(paths, "/v2/"+im.Repository+"/manifests/"+f.Digest)
			}
		})
		tally.add(time.Since(t0), n, err, paths)
	}

	fmt.Fprintf(stdout, "cold %s: %d clients, %d images, platform %s, through %s\n",
		o.Shape, active, len(o.Images), o.Platform, o.Pull.Mirror)
	for _, w := range warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	start := time.Now()
	var wg sync.WaitGroup
	switch o.Shape {
	case shapeStorm:
		for k := range o.Images {
			for i := range active {
				wg.Add(1)
				go func() { defer wg.Done(); one(i, &o.Images[k]) }()
			}
			wg.Wait()
			fmt.Fprintf(stdout, "  %s: %d pulls in %.1f s so far\n", o.Images[k].Repository, active, time.Since(start).Seconds())
		}
	case shapeSpread:
		for i := range active {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for k := i; k < len(o.Images); k += active {
					one(i, &o.Images[k])
				}
			}()
		}
		wg.Wait()
	}
	elapsed := time.Since(start)

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}

	seconds := elapsed.Seconds()
	res := &coldResults{
		V: resultsVersion, Phase: "cold", Format: formatOCI, Mirror: o.Pull.Mirror, Prefix: o.Pull.Prefix,
		Platform: o.Platform, Shape: o.Shape, Images: len(o.Images), Clients: o.Clients, ActiveClients: active,
		Warnings:  append([]string{}, warnings...),
		StartedAt: start.UTC(), Seconds: seconds,
		Pulls: tally.pulls, Failed: tally.failed, ErrorSamples: tally.samples,
		PullP50Seconds: tally.times.quantile(0.50), PullP95Seconds: tally.times.quantile(0.95), PullMaxSeconds: tally.times.max,
		ClientBytes: tally.bytes, RegistryBytes: o.Registry.bytesSent() - sentBefore,
	}
	if seconds > 0 {
		res.ClientBytesPerSecond = float64(res.ClientBytes) / seconds
		res.RegistryBytesPerSecond = float64(res.RegistryBytes) / seconds
	}
	res.fetches(o.Images, tally.pulled, o.Registry.snapshot())
	if len(before) > 0 && len(after) > 0 {
		res.MetricsDelta = delta(before, after, coldFollowed)
		res.MetricsTotals = map[string]float64{}
		for _, f := range coldFollowed {
			res.MetricsTotals[f] = total(res.MetricsDelta, f)
		}
	}
	return res, nil
}

// fetches reads the registry's counts for the round: how many GETs each
// blob the pulls named was answered, and every path of the round's
// repositories that was answered more than one GET. The paths are those the
// registry saw, whatever the mirror asked — a mirror that fetched an index by
// digest after resolving its tag, or a blob that no client asked for, is
// counted too.
func (r *coldResults) fetches(images []ociImage, pulled map[string]bool, counts map[string]int) {
	repos := map[string]bool{}
	for _, im := range images {
		repos[im.Repository] = true
	}
	r.FetchesPerBlob = map[string]int{}
	for path := range pulled {
		gets := counts[countKey("GET", path)]
		if gets == 0 {
			r.Unfetched++
		}
		if !strings.Contains(path, "/blobs/") {
			continue
		}
		r.Blobs++
		r.FetchesPerBlob[strconv.Itoa(gets)]++
	}
	for key, n := range counts {
		method, path, _ := strings.Cut(key, " ")
		name, kind, ref := splitRoute(strings.TrimPrefix(path, "/v2/"))
		if !repos[name] {
			continue
		}
		switch {
		case method == "HEAD" && kind == "blobs":
			r.BlobHeads += n
		case method == "HEAD" && strings.HasPrefix(ref, "sha256:"):
			r.DigestHeads += n
		case method == "HEAD":
			r.TagHeads += n
		case method == "GET":
			if n > 1 {
				r.OverFetched = append(r.OverFetched, overFetch{Path: path, GETs: n})
			}
		}
	}
	sort.Slice(r.OverFetched, func(i, j int) bool { return r.OverFetched[i].Path < r.OverFetched[j].Path })
}

// Markdown is the cold phase's report.
func (r *coldResults) Markdown() string {
	var b strings.Builder
	title := "## KissMirror load generator, oci cold — " + r.Shape
	if r.Label != "" {
		title += ", " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	repo := "the mirror's default OCI repo"
	if r.Prefix != "" {
		repo = "prefix `" + r.Prefix + "`"
	}
	clients := fmt.Sprintf("%d clients", r.Clients)
	if r.ActiveClients != r.Clients {
		clients = fmt.Sprintf("%d clients asked for, %d pulled", r.Clients, r.ActiveClients)
	}
	fmt.Fprintf(&b, "- mirror: `%s` (%s), %s, platform %s\n", r.Mirror, repo, clients, r.Platform)
	cold := ""
	if r.Unfetched == 0 && len(r.OverFetched) == 0 && r.Failed == 0 {
		// Every pull succeeded and every path it named reached the
		// registry exactly once.
		cold = ", never pulled through this mirror before"
	}
	fmt.Fprintf(&b, "- round %d: %d images (%d cop%s of profile `%s`)%s\n",
		r.Round, r.Images, r.Copies, plural(r.Copies, "y", "ies"), r.Profile, cold)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| pulls | failed | pull p50 | pull p95 | pull max | wall | to the clients | from the registry |")
	fmt.Fprintln(&b, "|---:|---:|---:|---:|---:|---:|---:|---:|")
	fmt.Fprintf(&b, "| %d | %d | %s | %s | %s | %.1f s | %s (%.1f MB/s) | %s (%.1f MB/s) |\n\n",
		r.Pulls, r.Failed, ms(r.PullP50Seconds), ms(r.PullP95Seconds), ms(r.PullMaxSeconds), r.Seconds,
		human(float64(r.ClientBytes)), r.ClientBytesPerSecond/1e6, human(float64(r.RegistryBytes)), r.RegistryBytesPerSecond/1e6)

	fmt.Fprintf(&b, "Upstream fetches per blob (%d blobs): %s", r.Blobs, fetchesText(r.FetchesPerBlob))
	switch {
	case len(r.OverFetched) > 0:
		fmt.Fprintf(&b, " — **%d objects were fetched more than once: a deduplication failure**\n\n", len(r.OverFetched))
		fmt.Fprintln(&b, "| path | GETs |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, o := range r.OverFetched {
			fmt.Fprintf(&b, "| `%s` | %d |\n", o.Path, o.GETs)
		}
		fmt.Fprintln(&b)
	case r.Failed > 0:
		fmt.Fprintf(&b, " — **%d of %d pulls failed** (see the errors below)\n\n", r.Failed, r.Pulls)
	case r.cached():
		fmt.Fprintf(&b, " — **%d paths never reached the registry: the round was already cached, and these are not cold figures**\n\n",
			r.Unfetched)
	default:
		fmt.Fprint(&b, " — every blob once, however many clients asked\n\n")
	}
	fmt.Fprintf(&b, "- the registry answered %d HEADs on tags (revalidations, allowed in any number), %d on manifests by digest "+
		"and %d on blobs\n\n", r.TagHeads, r.DigestHeads, r.BlobHeads)
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}

	if len(r.MetricsDelta) > 0 {
		fmt.Fprintln(&b, "The mirror's own counters over the same window (spec §11.4):")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "| series | delta |")
		fmt.Fprintln(&b, "|---|---:|")
		for _, s := range r.MetricsDelta {
			fmt.Fprintf(&b, "| `%s` | %.0f |\n", s.Series, s.Value)
		}
		fmt.Fprintln(&b)
	}
	if len(r.ErrorSamples) > 0 {
		fmt.Fprintln(&b, "Errors (first few, verbatim):")
		fmt.Fprintln(&b)
		for _, s := range r.ErrorSamples {
			fmt.Fprintf(&b, "- `%s`\n", s)
		}
		fmt.Fprintln(&b)
	}
	return b.String()
}

// fetchesText is "1 GET × 34 blobs", or the distribution when it is not
// that.
func fetchesText(m map[string]int) string {
	keys := make([]int, 0, len(m))
	for k := range m {
		n, _ := strconv.Atoi(k)
		keys = append(keys, n)
	}
	sort.Ints(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d GET%s × %d blobs", k, plural(k, "", "s"), m[strconv.Itoa(k)]))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
```

`test/bench/loadgen/main.go`:

```go
// Command loadgen is the KissMirror load generator of spec §13.1: cache hits
// from many concurrent clients, with a mix of small metadata files and large
// files, over plain HTTP and over HTTPS.
//
// It is a separate program rather than a sub-command of the product binary
// (plan D, ruling 8): a benchmark client has no business in the binary users
// install, and keeping it out means it can grow flags without growing
// `kissmirror --help`. `make bench` builds it to bin/loadgen and runs it
// against a loopback instance; bench/scaleway/run.sh cross-compiles the same
// program and runs it from the client VM against the server VM.
//
// Two phases:
//
//	loadgen seed --tree DIR --listen :9080 --mirror http://host:8080/bench/
//	loadgen run  --manifest DIR/manifest.json --mirror http://host:8080/bench/ \
//	    --clients 200 --duration 60s --out results.json
//
// seed writes a deterministic tree, serves it over HTTP as the raw upstream
// the mirror's bench repo points at, and pulls every file once through the
// mirror so that the run phase measures hits and nothing else. run replays
// that manifest from N clients for D seconds and reports requests/s, bytes/s
// and latency percentiles per class, plus the deltas of the mirror's own
// counters over the same window.
//
// The two phases are separate commands because they run at different times on
// the cloud bench (seed once, bench per configuration) and because a seed that
// stayed alive would let a revalidation reach the upstream in the middle of a
// measurement. The bench repo's ttl is a year for the same reason.
//
// With --format oci (bench OCI spec) the same phases drive container images:
// seed generates images shaped by a profile of real ones, serves them as a
// registry and pulls every one through the mirror; run pulls the warm images
// as a runtime does; and a third phase, cold, serves the registry again and
// pull-storms a round of images the mirror has never seen, failing when any
// blob was fetched from the registry more than once:
//
//	loadgen seed --format oci --tree DIR --listen :9080 --mirror http://host:8080
//	loadgen cold --tree DIR --listen :9080 --mirror http://host:8080 --clients 20
//	loadgen run  --format oci --tree DIR --mirror http://host:8080 --clients 50 --duration 60s
//
// Each phase owns its upstream's lifetime: nothing serves while run measures.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// errFlags says that the flag package has already printed what was wrong with
// the command line, and its usage with it: main exits 2 and says nothing more.
var errFlags = errors.New("loadgen: bad flags")

const usage = `loadgen — the KissMirror benchmark client (spec §13.1)

Usage:
  loadgen seed [flags]   generate the tree, serve it as a raw upstream, fill the cache
                         (--format oci: generate images, serve them as a registry, pull them all)
  loadgen cold [flags]   oci: serve the registry, pull-storm a round of images the mirror never saw
  loadgen run  [flags]   N clients for D seconds against the filled cache (--format oci: image pulls)

Run "loadgen seed -h", "loadgen cold -h" or "loadgen run -h" for the flags of a phase.`

func main() {
	err := dispatch(os.Args[1:], os.Stdout, os.Stderr)
	switch {
	case err == nil:
	case errors.Is(err, errFlags):
		os.Exit(2)
	default:
		// Every error the program makes carries its own "loadgen:" prefix.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func dispatch(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return fmt.Errorf("loadgen: no phase named")
	}
	switch args[0] {
	case "seed":
		return seedCmd(args[1:], stdout, stderr)
	case "run":
		return runCmd(args[1:], stdout, stderr)
	case "cold":
		return coldCmd(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, usage)
		return nil
	}
	fmt.Fprintln(stderr, usage)
	return fmt.Errorf("loadgen: %q is not a phase (seed, cold, run)", args[0])
}
```

`test/bench/loadgen/oci_run.go`:

```go
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ociRunFlags are run's flags for the oci format.
type ociRunFlags struct {
	Mirror, Tree, Manifest, Prefix, Platform string
	Clients                                  int
	Duration, Timeout                        time.Duration
	Seed                                     uint64
	Insecure, Scrape                         bool
	Label, Metrics, Out                      string
}

// runOCICmd is `run --format oci` (bench OCI spec §5.3): no upstream runs,
// and the clients pull warm images for the duration.
func runOCICmd(f ociRunFlags, stdout io.Writer) error {
	if err := checkOCIMirror(f.Mirror); err != nil {
		return err
	}
	path := f.Manifest
	if path == "" {
		path = filepath.Join(f.Tree, "manifest.json")
	}
	t, err := readOCITree(path, false)
	if err != nil {
		return err
	}
	images, err := runnable(t.imagesOf(warmSet), f.Platform)
	if err != nil {
		return err
	}
	url := f.Metrics
	if url == "" {
		url = metricsURL(f.Mirror)
	}
	res, err := runOCI(context.Background(), ociRunOptions{
		Pull:    pullOptions{Mirror: f.Mirror, Prefix: f.Prefix, Timeout: f.Timeout, Insecure: f.Insecure},
		Images:  images,
		Profile: t.Sets[warmSet].Profile, Platform: f.Platform, Clients: f.Clients, Duration: f.Duration,
		Seed: f.Seed, Label: f.Label, MetricsURL: url, Scrape: f.Scrape,
	}, stdout)
	if err != nil {
		return err
	}
	if f.Out != "" {
		if err := writeJSON(f.Out, res); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "results written to %s\n", f.Out)
	}
	fmt.Fprint(stdout, res.Markdown())
	return nil
}

// runnable keeps the images that have the platform, or all of them for
// "any", and refuses a set where none does.
func runnable(images []ociImage, platform string) ([]ociImage, error) {
	if len(images) == 0 {
		return nil, errNoWarm
	}
	out := withPlatform(images, platform)
	if len(out) == 0 {
		return nil, fmt.Errorf("loadgen: no warm image has the platform %s (--platform any takes each image's own)", platform)
	}
	return out, nil
}

type ociRunOptions struct {
	Pull       pullOptions
	Images     []ociImage
	Profile    string
	Platform   string
	Clients    int
	Duration   time.Duration
	Seed       uint64
	Label      string
	MetricsURL string
	Scrape     bool
}

// platformOf is the platform a pull asks for: the fixed one, or one of the
// image's at random.
func platformOf(im *ociImage, platform string, rnd *rand.Rand) string {
	if platform == "any" {
		return im.Platforms[rnd.IntN(len(im.Platforms))].Platform
	}
	return platform
}

// ociRunResults is what only an oci run reports (bench OCI spec §5.3).
//
// PullEquivalentsPerSecond is the headline: the blob bytes per second
// divided by the mean bytes of one pull of the set on the platform(s) the run
// asked for. Unlike Pulls, it does not depend on the duration: on a profile
// whose heaviest pull takes minutes at a client's share of the link, a short
// window completes the small images only, and pulls/s then counts alpine
// while the link carried cuda. PerImage and Warnings say when that happened.
type ociRunResults struct {
	Profile  string `json:"profile"`
	Prefix   string `json:"prefix"`
	Platform string `json:"platform"`
	Images   int    `json:"images"` // the warm images the clients chose from

	PullEquivalentsPerSecond float64 `json:"pull_equivalents_per_second"`
	MeanPullBytes            float64 `json:"mean_pull_bytes"`
	// Pulls are the pulls that completed within the window, every request
	// of them answered. Zero is a result, and is kept.
	Pulls          int64   `json:"pulls"`
	PullsPerSecond float64 `json:"pulls_per_second"`
	// CutBytes are the blob bytes of the transfers the deadline cut.
	CutBytes int64         `json:"cut_bytes"`
	PerImage []imageResult `json:"per_image"`
	Warnings []string      `json:"warnings"`
}

// imageResult is one warm image over the run: its whole pulls, their mean
// and p95 time, and every byte read for it, cut transfers included.
type imageResult struct {
	Image       string  `json:"image"`
	Pulls       int64   `json:"pulls"`
	MeanSeconds float64 `json:"mean_seconds"`
	P95Seconds  float64 `json:"p95_seconds"`
	Bytes       int64   `json:"bytes"`
}

// cutWarnShare is the share of the blob bytes above which the transfers the
// deadline cut make pulls/s and the blob latencies unrepresentative.
const cutWarnShare = 0.10

// ociClient is one client's counters: the classes' (clientStats, the raw
// run's type) and the images'. Each client owns its own and they are folded
// together once the run is over.
type ociClient struct {
	*clientStats
	images   map[string]*imageTally
	cutBytes int64
}

type imageTally struct {
	pulls int64
	bytes int64
	times hist
}

func newOCIClient() *ociClient {
	return &ociClient{
		clientStats: &clientStats{
			requests: map[string]int64{}, bytes: map[string]int64{},
			errors: map[string]int64{}, cut: map[string]int64{},
			hists: map[string]*hist{classManifest: {}, classBlob: {}},
		},
		images: map[string]*imageTally{},
	}
}

func (c *ociClient) image(repo string) *imageTally {
	t := c.images[repo]
	if t == nil {
		t = &imageTally{}
		c.images[repo] = t
	}
	return t
}

// meanPullBytes is the mean bytes of one pull (config and layers) over the
// images, each weighted equally, on the platform or, for "any", averaged
// over the image's platforms, as the clients choose them.
func meanPullBytes(images []ociImage, platform string) float64 {
	var sum float64
	for _, im := range images {
		var n, k float64
		for _, p := range im.Platforms {
			if platform == "any" || p.Platform == platform {
				n += float64(p.bytes())
				k++
			}
		}
		if k > 0 {
			sum += n / k
		}
	}
	if len(images) == 0 {
		return 0
	}
	return sum / float64(len(images))
}

// runOCI is the measurement: Clients goroutines, each a puller of its own
// (three connections, as a runtime has), pulling a warm image chosen at
// random until the duration is up. Every request must be a hit — nothing
// else is serving, so anything else is a cache that was not filled or that
// lost what it held. The window is exact, as raw's: the deadline cuts the
// transfers in flight and the bytes they had read are counted.
func runOCI(ctx context.Context, o ociRunOptions, stdout io.Writer) (*results, error) {
	if len(o.Images) == 0 {
		return nil, errNoWarm
	}
	// One pull first, outside the measurement: a wrong URL or prefix, a
	// mirror that is not up or a cache that was never filled says so now
	// rather than after a minute of errors.
	probe := newPuller(o.Pull)
	im := &o.Images[0]
	err := pullCached(ctx, probe, im, platformOf(im, o.Platform, rand.New(rand.NewPCG(o.Seed, 0))), nil)
	probe.close()
	if err != nil {
		if errors.Is(err, errRouting) {
			return nil, err
		}
		return nil, fmt.Errorf("%w — seed the cache first (loadgen seed --format oci --mirror …)", err)
	}

	before := snapshot{}
	if o.Scrape {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v (the run goes on without the mirror's own counters)\n", err)
		} else {
			before = s
		}
	}

	fmt.Fprintf(stdout, "running %d clients for %s against %s (%d warm images, platform %s)\n",
		o.Clients, o.Duration, o.Pull.Mirror, len(o.Images), o.Platform)
	clients := make([]*ociClient, o.Clients)
	var wg sync.WaitGroup
	start := time.Now()
	runCtx, cancel := context.WithDeadline(ctx, start.Add(o.Duration))
	defer cancel()
	for i := range o.Clients {
		c := newOCIClient()
		clients[i] = c
		wg.Add(1)
		go func(i int, c *ociClient) {
			defer wg.Done()
			p := newPuller(o.Pull)
			defer p.close()
			rnd := rand.New(rand.NewPCG(o.Seed, uint64(i)))
			for runCtx.Err() == nil {
				im := &o.Images[rnd.IntN(len(o.Images))]
				tally := c.image(im.Repository)
				whole := true
				t0 := time.Now()
				err := p.pull(runCtx, im, platformOf(im, o.Platform, rnd), func(f fetch) {
					tally.bytes += f.N
					switch {
					case f.Err != nil && runCtx.Err() != nil:
						// The deadline: the bytes are part of the
						// measurement, the request is not.
						c.bytes[f.Class] += f.N
						c.cut[f.Class]++
						if f.Class == classBlob {
							c.cutBytes += f.N
						}
						whole = false
					case f.Err != nil:
						c.fail(f.Class, f.Err)
						whole = false
					case f.Cache != "hit":
						c.fail(f.Class, fmt.Errorf("loadgen: %s %s answered %q, not hit", im.Repository, f.Digest, f.Cache))
						whole = false
					default:
						c.requests[f.Class]++
						c.bytes[f.Class] += f.N
						c.hists[f.Class].add(f.Elapsed)
					}
				})
				if err == nil && whole {
					tally.pulls++
					tally.times.add(time.Since(t0))
				}
			}
		}(i, c)
	}
	wg.Wait()
	elapsed := time.Since(start)

	after := snapshot{}
	if o.Scrape && len(before) > 0 {
		s, err := scrape(o.MetricsURL, o.Pull.Insecure)
		if err != nil {
			fmt.Fprintf(stdout, "warning: %v\n", err)
		} else {
			after = s
		}
	}
	res := assembleOCI(o, clients, start, elapsed, before, after)
	for _, w := range res.OCI.Warnings {
		fmt.Fprintf(stdout, "warning: %s\n", w)
	}
	return res, nil
}

// assembleOCI folds the per-client counters into the report. Every client
// asks for both classes, so each row's clients is all of them.
func assembleOCI(o ociRunOptions, clients []*ociClient, start time.Time, elapsed time.Duration, before, after snapshot) *results {
	seconds := elapsed.Seconds()
	res := &results{
		V: resultsVersion, Phase: "run", Format: formatOCI, Label: o.Label,
		Mirror: o.Pull.Mirror, StartedAt: start.UTC(), Seconds: seconds, Clients: o.Clients,
		Classes: map[string]*classResult{},
		OCI: &ociRunResults{
			Profile: o.Profile, Prefix: o.Pull.Prefix, Platform: o.Platform, Images: len(o.Images),
			MeanPullBytes: meanPullBytes(o.Images, o.Platform), PerImage: []imageResult{}, Warnings: []string{},
		},
	}
	totals := &hist{}
	overall := &classResult{Clients: o.Clients}
	for _, class := range []string{classManifest, classBlob} {
		h := &hist{}
		c := &classResult{Clients: o.Clients}
		for _, s := range clients {
			h.merge(s.hists[class])
			c.Requests += s.requests[class]
			c.Bytes += s.bytes[class]
			c.Errors += s.errors[class]
			c.Cut += s.cut[class]
		}
		fillRates(c, h, seconds)
		res.Classes[class] = c
		totals.merge(h)
		overall.Requests += c.Requests
		overall.Bytes += c.Bytes
		overall.Errors += c.Errors
		overall.Cut += c.Cut
	}
	fillRates(overall, totals, seconds)
	res.Total = overall

	oci := res.OCI
	for _, im := range o.Images {
		ir := imageResult{Image: im.Repository}
		h := &hist{}
		for _, c := range clients {
			if t := c.images[im.Repository]; t != nil {
				ir.Pulls += t.pulls
				ir.Bytes += t.bytes
				h.merge(&t.times)
			}
		}
		ir.MeanSeconds, ir.P95Seconds = h.mean(), h.quantile(0.95)
		oci.PerImage = append(oci.PerImage, ir)
		oci.Pulls += ir.Pulls
		if ir.Pulls == 0 {
			oci.Warnings = append(oci.Warnings, fmt.Sprintf("%s completed no pull in %.0f s: pulls/s counts the "+
				"other images only; read pull-equivalents/s, or lengthen the duration or lower the clients", im.Repository, seconds))
		}
	}
	for _, c := range clients {
		oci.CutBytes += c.cutBytes
	}
	blob := res.Classes[classBlob]
	if blob.Bytes > 0 && float64(oci.CutBytes) > cutWarnShare*float64(blob.Bytes) {
		oci.Warnings = append(oci.Warnings, fmt.Sprintf("%.0f %% of the blob bytes belong to transfers the deadline cut: "+
			"the blob latencies and pulls/s leave those transfers out; lengthen the duration or lower the clients",
			100*float64(oci.CutBytes)/float64(blob.Bytes)))
	}
	if seconds > 0 {
		oci.PullsPerSecond = float64(oci.Pulls) / seconds
	}
	if oci.MeanPullBytes > 0 {
		oci.PullEquivalentsPerSecond = blob.BytesPerSecond / oci.MeanPullBytes
	}
	for _, s := range clients {
		for _, msg := range s.samples {
			if len(res.ErrorSamples) < 10 {
				res.ErrorSamples = append(res.ErrorSamples, msg)
			}
		}
	}
	res.addMetrics(before, after)
	return res
}

// ociMarkdown is the oci run's table: the same columns as raw's, with rows
// named for what they are; the pull-equivalents per second a node sustains,
// then the whole pulls and each image's, and what makes them unrepresentative.
func (r *results) ociMarkdown() string {
	var b strings.Builder
	o := r.OCI
	title := "## KissMirror load generator, oci"
	if r.Label != "" {
		title += " — " + r.Label
	}
	fmt.Fprintf(&b, "\n%s\n\n", title)
	repo := "the mirror's default OCI repo"
	if o.Prefix != "" {
		repo = "prefix `" + o.Prefix + "`"
	}
	fmt.Fprintf(&b, "- mirror: `%s` (%s), %d clients, %.1f s, platform %s\n", r.Mirror, repo, r.Clients, r.Seconds, o.Platform)
	fmt.Fprintf(&b, "- images: %d warm images of profile `%s`, each pull a whole image as a runtime pulls it (layers three at a time)\n",
		o.Images, o.Profile)
	fmt.Fprintf(&b, "- started %s\n\n", r.StartedAt.Format(time.RFC3339))

	fmt.Fprintln(&b, "| class | requests | req/s | bytes | throughput | p50 | p95 | p99 | max | errors |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
	for _, class := range []string{classManifest, classBlob} {
		ociRow(&b, class, r.Classes[class])
	}
	ociRow(&b, "**total**", r.Total)
	fmt.Fprintf(&b, "\n**%.1f pull-equivalents/s** (blob bytes per second over the mean pull of the set, %s)\n\n",
		o.PullEquivalentsPerSecond, human(o.MeanPullBytes))
	fmt.Fprintf(&b, "- whole pulls: %.1f pulls/s (%d in %.1f s)\n\n", o.PullsPerSecond, o.Pulls, r.Seconds)
	fmt.Fprintln(&b, "| image | pulls | mean | p95 | bytes |")
	fmt.Fprintln(&b, "|---|---:|---:|---:|---:|")
	for _, im := range o.PerImage {
		fmt.Fprintf(&b, "| `%s` | %d | %s | %s | %s |\n", im.Image, im.Pulls, ms(im.MeanSeconds), ms(im.P95Seconds), human(float64(im.Bytes)))
	}
	fmt.Fprintln(&b)
	for _, w := range o.Warnings {
		fmt.Fprintf(&b, "> **Warning**: %s.\n\n", w)
	}
	fmt.Fprint(&b, ociFigureMeaning)
	if r.Total != nil && r.Total.Cut > 0 {
		fmt.Fprintf(&b, "- %d transfers were still in flight at the deadline and were cut there; the bytes they "+
			"had read are counted, so the throughput is bytes over the run's duration exactly.\n\n", r.Total.Cut)
	}
	r.mirrorCounters(&b)
	r.errorSamples(&b)
	return b.String()
}

const ociFigureMeaning = "" +
	"- **manifest**: every request for a tag, an index or a platform's manifest — the metadata of a pull, " +
	"and what a runner waits on before the first layer.\n" +
	"- **blob**: every config and layer; its throughput is what the link carried to the runners, and its " +
	"latency is the time of one whole blob, from a few hundred bytes to the heavy image's layers.\n" +
	"- **pull-equivalents/s**: the blob throughput in pulls of the set's mean size — the figure that does not depend " +
	"on the duration; **pulls/s** counts whole pulls, every request answered from the cache, and favours the small " +
	"images when the heavy ones cannot finish in the window.\n\n"

func ociRow(b *strings.Builder, name string, c *classResult) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "| %s | %d | %.0f | %s | %.1f MB/s (%s) | %s | %s | %s | %s | %d |\n",
		name, c.Requests, c.RequestsPerSecond, human(float64(c.Bytes)), c.BytesPerSecond/1e6, bits(c.BytesPerSecond),
		ms(c.P50Seconds), ms(c.P95Seconds), ms(c.P99Seconds), ms(c.MaxSeconds), c.Errors)
}

// errNoWarm is what run says about a tree nobody seeded.
var errNoWarm = errors.New("loadgen: the tree holds no warm image — run `loadgen seed --format oci` first")
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `gofmt -l test/bench/loadgen && go vet ./test/bench/loadgen/ && go test -count=1 ./test/bench/loadgen/`
Expected: clean, `ok`.

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/cold_test.go test/bench/loadgen/cold.go test/bench/loadgen/main.go test/bench/loadgen/oci_run.go
git commit -F - <<'EOF'
feat(bench): the cold phase: a round of images the mirror has never seen (by default the next round of the tree), generated beside the warm set when missing, served with the whole tree and pulled by every client at once (storm) or dealt round-robin (spread, one client per image at most); per-pull p50, p95 and max, the wall time, the bytes to the clients and from the registry; upstream fetches per blob from the registry's counts, and exit 1 when any path of the round was answered more than one GET (HEADs reported by kind), none (the round was already cached), or any client failed; the mirror's counters over the phase, upstream side included

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 6: The integration test and the laptop scenario

**Files:**
- Modify (whole file given): `test/bench/loadgen/integration_test.go`
- Create: `test/bench/loadgen/oci_integration_test.go`
- Modify (whole file given): `Makefile`
- Modify (whole file given): `test/bench/local.sh`

**Interfaces:**
- Consumes: Tasks 1–5.
- Produces: `TestOCIPhasesAgainstTheBinary` (`bench` build tag), `serveConfig` in `integration_test.go`, `SCENARIO=oci` in `test/bench/local.sh`, `SCENARIO ?= raw` passed through by `make bench`.

Spec §6 (laptop) and §7 (integration). **This task's test passes on arrival**: it drives Tasks 1–5 end to end against the real binary, and this task's own deliverables are the scripts. Its red step is therefore the scenario itself: before Step 3, `make bench SCENARIO=oci` runs the raw bench (the variable is ignored).

- [ ] **Step 1: Write the tests**

`test/bench/loadgen/integration_test.go`:

```go
//go:build bench

// The load generator against the real binary, on loopback, for three seconds.
// It is behind the `bench` tag because it needs bin/kissmirror: the unit tests
// above run everywhere, this one runs where `make build` has run.
//
//	go test -tags bench ./test/bench/...
//
// What it proves is the contract the cloud bench rests on: the seed phase
// really fills the cache through the mirror (miss, then hit), the run phase
// only ever sees hits, and what the clients counted is what the mirror's own
// counters say. A figure is not asserted — three seconds on a laptop is not a
// measurement, and `make bench` is where a human reads one.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSeedAndRunAgainstTheBinary(t *testing.T) {
	bin := mirrorBinary(t)
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")

	m := &manifest{V: manifestVersion, Seed: 3,
		Small: classSpec{Count: 40, Size: 4 << 10}, Large: classSpec{Count: 2, Size: 1 << 20}}
	for i := range m.Small.Count {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("small/%06d.bin", i), Size: m.Small.Size, Class: classSmall})
	}
	for i := range m.Large.Count {
		m.Files = append(m.Files, seedie{Path: fmt.Sprintf("large/%04d.bin", i), Size: m.Large.Size, Class: classLarge})
	}
	if err := generate(tree, m, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := writeManifest(tree, m); err != nil {
		t.Fatal(err)
	}

	upstream, addr, err := serveTree(tree, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { upstream.Close() })

	mirrorAddr := serve(t, bin, dir, "http://"+addr+"/")
	mirror := "http://" + mirrorAddr + "/bench/"

	// Seed: every file pulled once, then a sample re-checked. This is the
	// assertion that the bench measures hits and not a proxy.
	rep, err := fill(context.Background(), mirror, m, 4, 4, time.Minute, false, testWriter{t})
	if err != nil {
		t.Fatalf("fill: %v", err)
	}
	if rep.Misses != len(m.Files) {
		t.Errorf("fill: %d misses over %d files; a first fill misses every one", rep.Misses, len(m.Files))
	}
	if rep.Bytes != m.bytes() {
		t.Errorf("fill: %d bytes, want %d", rep.Bytes, m.bytes())
	}

	// Run: three seconds, four clients, the default mix. The mirror's counters
	// are read here as well as by the run itself: see the assertion below.
	before, err := scrape(metricsURL(mirror), false)
	if err != nil {
		t.Fatalf("scrape: %v", err)
	}
	res, err := load(context.Background(), loadOptions{
		Mirror: mirror, Manifest: m, Pools: m.byClass(), Clients: 4, Duration: 3 * time.Second,
		Mix: mix{Small: 90, Large: 10}, Seed: 1, Timeout: time.Minute, Label: "loopback",
		MetricsURL: metricsURL(mirror), Scrape: true,
	}, testWriter{t})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if res.Total.Requests == 0 {
		t.Fatal("the run made no request")
	}
	if res.Total.Errors != 0 {
		t.Fatalf("%d errors in a run against a filled cache: %v", res.Total.Errors, res.ErrorSamples)
	}
	// The mix is a share of the clients (90:10 over four clients is three and
	// one), so both classes are exercised for the whole run rather than one of
	// them for the first second.
	if res.Classes[classSmall].Clients != 3 || res.Classes[classLarge].Clients != 1 {
		t.Errorf("90:10 over 4 clients gave %d small and %d large clients, want 3 and 1",
			res.Classes[classSmall].Clients, res.Classes[classLarge].Clients)
	}
	if res.Classes[classSmall].Requests == 0 || res.Classes[classLarge].Requests == 0 {
		t.Errorf("the mix served %d small and %d large requests; both classes must be exercised",
			res.Classes[classSmall].Requests, res.Classes[classLarge].Requests)
	}
	if res.Total.P50Seconds <= 0 || res.Total.P99Seconds < res.Total.P50Seconds {
		t.Errorf("percentiles are not ordered: p50 %v, p99 %v", res.Total.P50Seconds, res.Total.P99Seconds)
	}

	// The mirror's own counters over the same window: the seed's re-checks
	// are outside it, so the mirror counts at least what the clients did and
	// no more than the run plus the scrapes' own bookkeeping. It records a
	// request when its handler finishes, which can be a moment after the
	// client saw the last byte (and, for a request the deadline cut, after
	// the client gave up), so the run's own scrape at the deadline may be a
	// few requests short of the clients' figure; the assertion polls until
	// the mirror has caught up instead of reading it at one instant.
	if len(res.MetricsTotals) == 0 {
		t.Fatal("the run scraped no metrics")
	}
	families := []string{"kissmirror_client_requests_total", "kissmirror_client_response_bytes_total"}
	wantReq, wantBytes := float64(res.Total.Requests), float64(res.Total.Bytes)
	var got, bytesGot float64
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		after, err := scrape(metricsURL(mirror), false)
		if err != nil {
			t.Fatalf("scrape: %v", err)
		}
		d := delta(before, after, families)
		got, bytesGot = total(d, families[0]), total(d, families[1])
		if got >= wantReq && bytesGot >= wantBytes {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the mirror counted %.0f requests and %s of body, the clients made %d and read %s",
				got, human(bytesGot), res.Total.Requests, human(wantBytes))
			break
		}
	}
	t.Log(res.Markdown())
}

// serve starts the real binary with a generated configuration whose only repo
// is the raw `bench` repo pointing at the tree server, and returns the address
// it listened on. It is the e2e harness's trick: `listen` names port 0 and the
// port is read from the first log line.
func serve(t *testing.T, bin, dir, upstream string) string {
	t.Helper()
	cfgPath := filepath.Join(dir, "kissmirror.yaml")
	cfg := fmt.Sprintf(`# Generated by the loadgen integration test.
listen: "127.0.0.1:0"
# Port 0 for the admin listener too: its default is a fixed 127.0.0.1:8081, and
# a second instance would refuse to start over the first.
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
builtin_repos: false
shutdown_drain: 0s
log: { level: info, format: json }
repos:
  bench:
    format: raw
    upstreams:
      - name: tree
        url: %q
        # A year: the seed server is gone by the time the run starts, and a
        # revalidation in the middle of a measurement would measure the
        # upstream.
        ttl: 8760h
`, filepath.Join(dir, "data"), upstream)
	return serveConfig(t, bin, cfgPath, cfg)
}

// serveConfig writes a configuration, runs the binary on it and returns the
// address it listened on, once /_health answers.
func serveConfig(t *testing.T, bin, cfgPath, cfg string) string {
	t.Helper()
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, bin, "serve", "--config", cfgPath, "--allow-case-insensitive-fs")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatalf("%s serve: %v", bin, err)
	}
	var (
		mu       sync.Mutex
		log      strings.Builder
		done     = make(chan struct{})
		listened = make(chan string, 1)
	)
	go func() {
		defer close(done)
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			mu.Lock()
			log.WriteString(line + "\n")
			mu.Unlock()
			var rec struct{ Msg, Addr string }
			if json.Unmarshal([]byte(line), &rec) == nil && rec.Msg == "listening" {
				select {
				case listened <- rec.Addr:
				default:
				}
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		_ = cmd.Wait()
		mu.Lock()
		defer mu.Unlock()
		t.Logf("kissmirror serve log:\n%s", log.String())
	})

	var addr string
	select {
	case a := <-listened:
		_, port, err := net.SplitHostPort(a)
		if err != nil {
			t.Fatalf("the listening address %q is not host:port: %v", a, err)
		}
		addr = "127.0.0.1:" + port
	case <-done:
		t.Fatal("kissmirror serve exited before it listened")
	case <-time.After(30 * time.Second):
		t.Fatal("kissmirror serve never logged a listening address")
	}

	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/_health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return addr
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("/_health never answered 200: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// mirrorBinary is what `make build` produced, or KISSMIRROR_BIN. Without it the
// suite skips: the unit tests are what run everywhere.
func mirrorBinary(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("KISSMIRROR_BIN"); p != "" {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("KISSMIRROR_BIN=%s: %v", p, err)
		}
		return p
	}
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		p := filepath.Join(dir, "bin", "kissmirror")
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skip("bin/kissmirror is missing: run `make build` first (or set KISSMIRROR_BIN)")
		}
		dir = parent
	}
}

// testWriter sends the phases' progress into the test log.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Logf("%s", strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
```

`test/bench/loadgen/oci_integration_test.go`:

```go
//go:build bench

// The oci scenario against the real binary, on loopback (bench OCI spec §7):
// a tiny profile of two images, one of them with two platforms, seeded,
// stormed and run through a mirror whose default OCI repo is the bench repo.
// Like the raw integration test it needs bin/kissmirror and runs under the
// `bench` tag:
//
//	go test -tags bench ./test/bench/...
//
// What it proves is the contract of the three phases with the real mirror:
// seed fills and then sees a hit on every blob, the cold storm makes the
// mirror fetch each blob from the registry once however many clients ask,
// and the warm run pulls with no error and no upstream. No figure is
// asserted beyond "more than zero".
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOCIPhasesAgainstTheBinary(t *testing.T) {
	bin := mirrorBinary(t)
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	profile := tinyProfile(t, dir)
	listen := freeAddr(t)

	cfg := fmt.Sprintf(`# Generated by the loadgen oci integration test.
listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
dashboard: false
builtin_repos: false
shutdown_drain: 0s
log: { level: info, format: json }
# The bench repo is the default OCI repo: the pulls are /v2/warm/..., as
# dockerd's registry-mirrors sends them.
oci: { default_repo: bench }
repos:
  bench:
    format: oci
    upstreams:
      - name: seed
        url: %q
        # A year: the registry is gone by the time the run starts, and a tag
        # revalidation in the middle of a measurement would measure it.
        ttl: 8760h
`, filepath.Join(dir, "data"), "http://"+listen)
	mirror := "http://" + serveConfig(t, bin, filepath.Join(dir, "kissmirror.yaml"), cfg)

	// Seed: every platform of every warm image pulled once, then a sample
	// pulled again with a hit on every blob.
	seedOut := filepath.Join(dir, "seed.json")
	if err := seedCmd([]string{"--format", "oci", "--profile", profile, "--tree", tree, "--listen", listen,
		"--mirror", mirror, "--concurrency", "4", "--verify-sample", "3", "--out", seedOut}, testWriter{t}, testWriter{t}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var seed struct {
		Fill ociFillReport `json:"fill"`
	}
	readJSONFile(t, seedOut, &seed)
	if seed.Fill.Pulls != 3 || seed.Fill.Blobs != 11 || seed.Fill.Misses != 11 || seed.Fill.Verified != 3 {
		t.Errorf("fill = %+v, want 3 pulls of 11 blobs, every blob a miss, 3 verified", seed.Fill)
	}

	// Cold: ten clients pull each image of round 1 at once.
	coldOut := filepath.Join(dir, "cold.json")
	if err := coldCmd([]string{"--profile", profile, "--tree", tree, "--listen", listen, "--mirror", mirror,
		"--clients", "10", "--shape", "storm", "--out", coldOut}, testWriter{t}, testWriter{t}); err != nil {
		t.Fatalf("cold: %v", err)
	}
	var c coldResults
	readJSONFile(t, coldOut, &c)
	if c.Pulls != 20 || c.Failed != 0 || c.Blobs != 7 || c.FetchesPerBlob["1"] != 7 || len(c.OverFetched) != 0 {
		t.Errorf("cold = %d pulls, %d failed, %d blobs, fetches %v, over-fetched %v; want each of 7 blobs fetched once",
			c.Pulls, c.Failed, c.Blobs, c.FetchesPerBlob, c.OverFetched)
	}
	if len(c.MetricsTotals) == 0 {
		t.Error("cold scraped no metrics")
	}

	// Run: two seconds of warm pulls, nothing upstream.
	runOut := filepath.Join(dir, "run.json")
	if err := runCmd([]string{"--format", "oci", "--tree", tree, "--mirror", mirror, "--clients", "4",
		"--duration", "2s", "--label", "loopback", "--out", runOut}, testWriter{t}, testWriter{t}); err != nil {
		t.Fatalf("run: %v", err)
	}
	r := readResults(t, runOut)
	if r.Format != formatOCI || r.OCI == nil || r.OCI.Profile != "tiny" {
		t.Fatalf("run results say format %q, oci %+v", r.Format, r.OCI)
	}
	if r.OCI.PullEquivalentsPerSecond <= 0 || r.OCI.PullsPerSecond <= 0 || r.Total.Errors != 0 || r.Classes[classBlob].Requests == 0 {
		t.Errorf("run = %.1f pull-equivalents/s, %.1f pulls/s, %d errors %v, %d blob requests", r.OCI.PullEquivalentsPerSecond,
			r.OCI.PullsPerSecond, r.Total.Errors, r.ErrorSamples, r.Classes[classBlob].Requests)
	}
	for _, im := range r.OCI.PerImage {
		if im.Pulls == 0 {
			t.Errorf("%s completed no pull in two seconds of kilobyte images", im.Image)
		}
	}
	if up := r.MetricsDelta; len(up) > 0 {
		for _, s := range up {
			if strings.HasPrefix(s.Series, "kissmirror_client_requests_total") && !strings.Contains(s.Series, `result="hit"`) {
				t.Errorf("the mirror answered the warm run with %s = %.0f", s.Series, s.Value)
			}
		}
	}
}

func readJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `make build && go test -race -count=1 -tags bench -run OCI ./test/bench/loadgen/`
Expected: PASS already (see above). Then: `make bench SCENARIO=oci BENCH_DURATION=5s` — Expected: a raw table (files, small/large rows), not an oci one.

- [ ] **Step 3: Write the code**

`Makefile`:

```make
GO ?= go
export CGO_ENABLED = 0
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS = -X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(VERSION)

.PHONY: build test vet fuzz tidy e2e e2e-quick e2e-live demo e2e-demo crash bench loadgen \
	bench-cloud bench-cloud-up bench-cloud-down

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/kissmirror ./cmd/kissmirror

# The race detector needs cgo on Linux; the binary itself never does.
test:
	CGO_ENABLED=1 $(GO) test -race -count=1 ./...

vet:
	$(GO) vet ./...
	$(GO) vet -tags e2e ./test/...
	$(GO) vet -tags live ./test/...
	$(GO) vet -tags crash ./test/...
	$(GO) vet -tags bench ./test/...
	gofmt -l . | tee /dev/stderr | test -z "$$(cat)"

# Runs every fuzz target for 20 seconds each. Add new targets to FUZZ_TARGETS.
FUZZ_TARGETS = ./internal/glob:FuzzMatch ./internal/config:FuzzMerge ./internal/store:FuzzValidateKey \
	./internal/format/pypi:FuzzNormalize ./internal/format/pypi:FuzzParseJSON \
	./internal/format/pypi:FuzzParseHTML ./internal/format/pypi:FuzzNegotiate
fuzz:
	@for t in $(FUZZ_TARGETS); do \
		pkg=$${t%%:*}; name=$${t##*:}; \
		$(GO) test $$pkg -run '^$$' -fuzz "^$$name$$" -fuzztime 20s || exit 1; \
	done

tidy:
	$(GO) mod tidy

# The offline client matrix (spec §13.1). e2e runs every row of
# test/e2e/matrix.yaml, e2e-quick the subset every pull request runs: the
# oldest and the newest pip rows, one raw row, and since step 2 the dockerd
# mirror row and the Nexus-shaped pypi alias row. Both need docker; without it
# the suite skips, unless KISSMIRROR_E2E_REQUIRE=1. The timeout leaves room for
# the image pulls, which are part of a cold run.
E2E_TIMEOUT ?= 40m
E2E_QUICK_TIMEOUT ?= 20m
LIVE_TIMEOUT ?= 90m
CRASH_TIMEOUT ?= 15m

e2e: build
	$(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_TIMEOUT)

e2e-quick: build
	KISSMIRROR_E2E_TIER=quick $(GO) test -tags e2e -count=1 -v ./test/e2e/ -timeout $(E2E_QUICK_TIMEOUT)

# The live suite (spec §13.1, acceptance §13.2 item 1): the real binary with no
# configuration file against pypi.org, with pip, uv and poetry in the matrix's
# own images. Nightly in CI, never blocking; skipped without the network or
# docker unless KISSMIRROR_E2E_REQUIRE=1. It listens on the default :8080,
# because "no configuration file" is the thing being tested.
e2e-live: build
	$(GO) test -tags live -count=1 -v ./test/live/ -timeout $(LIVE_TIMEOUT)

# The demo (demo/README.md): real builds through KissMirror cold, warm and cut
# off from the internet, and a scoreboard. It builds its own images from this
# checkout, so it does not depend on `build`. e2e-demo is its live acceptance:
# the quick run, then the assertions of demo spec §10 on summary.json.
# Nightly with e2e-live, never blocking; KISSMIRROR_DEMO_FULL=1 makes it the
# full run.
DEMO_TIMEOUT ?= 70m

demo:
	demo/run.sh

e2e-demo:
	$(GO) test -tags live -count=1 -v -run '^TestDemo$$' ./test/live/ -timeout $(DEMO_TIMEOUT)

# The crash suite and the figures test (spec §13.1): kill -9 during fills, a
# deleted index, and the three places that count hits, misses and bytes agreeing
# with each other. No docker and no network: the upstream is the e2e fixture.
crash: build
	CGO_ENABLED=1 $(GO) test -tags crash -race -count=1 -v ./test/crash/ -timeout $(CRASH_TIMEOUT)

loadgen:
	$(GO) build -o bin/loadgen ./test/bench/loadgen

# `make bench` is the local smoke run: the load generator against a loopback
# instance for 30 seconds, printing its table. The figure that is published per
# release comes from bench-cloud — a laptop is not the reference node of HA
# design §8, and this target records nothing.
# SCENARIO=oci benches container images instead of files (bench OCI spec §6):
# seed, a cold pull storm, then warm pulls, on the small profile.
BENCH_DURATION ?= 30s
BENCH_CLIENTS ?= 50
SCENARIO ?= raw
bench: build loadgen
	SCENARIO=$(SCENARIO) DURATION=$(BENCH_DURATION) CLIENTS=$(BENCH_CLIENTS) test/bench/local.sh

# The Scaleway benchmark (bench/scaleway/README.md). bench-cloud is the
# ephemeral run: it creates the two machines, measures, reports and destroys
# them. bench-cloud-up leaves them up for manual work — and then they are
# billed until bench-cloud-down. Credentials come from .env's SCW_ lines.
bench-cloud:
	YES=1 bench/scaleway/run.sh all
	YES=1 bench/scaleway/run.sh down

bench-cloud-up:
	bench/scaleway/run.sh all
	@echo "the machines are still up; 'make bench-cloud-down' destroys them"

bench-cloud-down:
	YES=1 bench/scaleway/run.sh down
```

`test/bench/local.sh`:

```bash
#!/usr/bin/env bash
# `make bench`: the load generator against a loopback instance of the real
# binary. It is a smoke figure — a laptop is not the reference node of HA
# design §8, and nothing here is recorded anywhere. What it is for is seeing
# that the two phases still work and reading the table; the figure that counts
# comes from bench/scaleway (`make bench-cloud`).
#
# Tunables: DURATION (30s), CLIENTS (50), SMALL (2000), SMALL_SIZE (4KiB),
# LARGE (2), LARGE_SIZE (128MiB), MIX (90:10), MIRROR_PORT (18080),
# SEED_PORT (19080), KEEP=1 (leave the work directory behind).
#
# MIX is a share of the clients: 90:10 over 50 clients is 45 looping on the
# small files and 5 on the large ones, for the whole run. The small row of the
# table is then metadata service under load and the large row is the link.
#
# SCENARIO=oci (bench OCI spec §6) benches container images instead: the bench
# repo is an oci repo and the default OCI repo, its upstream the load
# generator's registry, and the phases are seed (generate and fill the warm
# set), cold (a pull storm on a round the mirror has never seen, which fails
# when a blob is fetched from the registry twice) and run (warm pulls). Its
# tunables: PROFILE (profiles/oci-small.json, about 240 MB a set), COPIES (1),
# COLD_CLIENTS (20), and CLIENTS and DURATION as above.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
BIN="${KISSMIRROR_BIN:-$ROOT/bin/kissmirror}"
LOADGEN="${LOADGEN:-$ROOT/bin/loadgen}"

DURATION="${DURATION:-30s}"
CLIENTS="${CLIENTS:-50}"
SMALL="${SMALL:-2000}"
SMALL_SIZE="${SMALL_SIZE:-4KiB}"
LARGE="${LARGE:-2}"
LARGE_SIZE="${LARGE_SIZE:-128MiB}"
MIX="${MIX:-90:10}"
MIRROR_PORT="${MIRROR_PORT:-18080}"
SEED_PORT="${SEED_PORT:-19080}"
SCENARIO="${SCENARIO:-raw}"
PROFILE="${PROFILE:-profiles/oci-small.json}"
COPIES="${COPIES:-1}"
COLD_CLIENTS="${COLD_CLIENTS:-20}"

die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; exit 1; }
log() { printf '\033[1;34m[bench]\033[0m %s\n' "$*" >&2; }

case "$SCENARIO" in
  raw | oci) ;;
  *) die "SCENARIO=$SCENARIO: the scenarios are raw and oci" ;;
esac
[ -x "$BIN" ] || die "$BIN is missing: run 'make build' first"
[ -x "$LOADGEN" ] || die "$LOADGEN is missing: run 'make bench' (it builds it)"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/kissmirror-bench.XXXXXX")"
PID=""
cleanup() {
  [ -n "$PID" ] && kill "$PID" 2>/dev/null || true
  [ -n "$PID" ] && wait "$PID" 2>/dev/null || true
  if [ "${KEEP:-0}" = 1 ]; then
    log "work directory kept at $WORK"
  else
    rm -rf "$WORK"
  fi
}
trap cleanup EXIT

cat > "$WORK/kissmirror.yaml" <<CFG
# Generated by test/bench/local.sh. The bench repo's upstream is the load
# generator's own seed server; its ttl is a year so that no revalidation ever
# lands in the middle of a measurement.
listen: "127.0.0.1:$MIRROR_PORT"
# The admin listener's default is a fixed 127.0.0.1:8081; port 0 keeps this run
# from colliding with an instance already running on the machine.
admin_listen: "127.0.0.1:0"
data: "$WORK/data"
dashboard: false
builtin_repos: false
shutdown_drain: 0s
log: { level: warn, format: json }
CFG
if [ "$SCENARIO" = oci ]; then
  # The bench repo is the default OCI repo, so the pulls are /v2/warm/...,
  # which is what dockerd's registry-mirrors sends. Its ttl is a year for the
  # same reason as raw's: no tag revalidates while run measures.
  cat >> "$WORK/kissmirror.yaml" <<CFG
oci: { default_repo: bench }
repos:
  bench:
    format: oci
    upstreams:
      - name: seed
        url: "http://127.0.0.1:$SEED_PORT"
        ttl: 8760h
CFG
else
  cat >> "$WORK/kissmirror.yaml" <<CFG
repos:
  bench:
    format: raw
    upstreams:
      - name: seed
        url: "http://127.0.0.1:$SEED_PORT/"
        ttl: 8760h
CFG
fi

log "starting the mirror on 127.0.0.1:$MIRROR_PORT (data in $WORK/data)"
# --allow-case-insensitive-fs: the work directory is under /tmp, which on macOS
# is case-insensitive. A development machine is exactly what this target is for.
"$BIN" serve --config "$WORK/kissmirror.yaml" --allow-case-insensitive-fs > "$WORK/kissmirror.log" 2>&1 &
PID=$!

for _ in $(seq 1 100); do
  if curl -fsS "http://127.0.0.1:$MIRROR_PORT/_health" >/dev/null 2>&1; then break; fi
  kill -0 "$PID" 2>/dev/null || { cat "$WORK/kissmirror.log" >&2; die "the mirror exited before it was healthy"; }
  sleep 0.1
done
curl -fsS "http://127.0.0.1:$MIRROR_PORT/_health" >/dev/null || { cat "$WORK/kissmirror.log" >&2; die "/_health never answered"; }

if [ "$SCENARIO" = oci ]; then
  MIRROR="http://127.0.0.1:$MIRROR_PORT"
  log "seeding $COPIES cop(ies) of $PROFILE, then filling the cache"
  "$LOADGEN" seed --format oci \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --copies "$COPIES" --concurrency 8

  log "cold: $COLD_CLIENTS clients pull-storm round 1, image after image"
  "$LOADGEN" cold \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" --mirror "$MIRROR" \
    --profile "$PROFILE" --clients "$COLD_CLIENTS" --shape storm --label loopback \
    --out "$WORK/cold.json"

  log "running $CLIENTS clients for $DURATION (warm pulls, nothing upstream)"
  "$LOADGEN" run --format oci \
    --tree "$WORK/tree" --mirror "$MIRROR" \
    --clients "$CLIENTS" --duration "$DURATION" --label loopback \
    --out "$WORK/results.json"
else
  log "seeding $SMALL x $SMALL_SIZE and $LARGE x $LARGE_SIZE, then filling the cache"
  "$LOADGEN" seed \
    --tree "$WORK/tree" --listen "127.0.0.1:$SEED_PORT" \
    --mirror "http://127.0.0.1:$MIRROR_PORT/bench/" \
    --small "$SMALL" --small-size "$SMALL_SIZE" --large "$LARGE" --large-size "$LARGE_SIZE" \
    --concurrency 8

  log "running $CLIENTS clients for $DURATION"
  "$LOADGEN" run \
    --tree "$WORK/tree" --mirror "http://127.0.0.1:$MIRROR_PORT/bench/" \
    --clients "$CLIENTS" --duration "$DURATION" --mix "$MIX" --label loopback \
    --out "$WORK/results.json"
fi

log "this is a smoke figure on this machine, not the published one (bench/results/ holds those)"
```

- [ ] **Step 4: Run the checks and see them pass**

Run: `make build && go vet -tags bench ./test/bench/loadgen/ && go test -race -count=1 -tags bench ./test/bench/...`
Expected: `ok`.

Run: `make bench SCENARIO=oci BENCH_DURATION=10s`
Expected: exit 0; a cold section (round 1, every blob fetched once from the registry) and a warm table with manifest and blob rows, a pull-equivalents/s headline, 0 errors. On the draft machine: about 187 pull-equivalents/s.

Run: `make bench BENCH_DURATION=5s`
Expected: the raw table, as before.

- [ ] **Step 5: Commit**

```bash
git add test/bench/loadgen/integration_test.go test/bench/loadgen/oci_integration_test.go Makefile test/bench/local.sh
git commit -F - <<'EOF'
feat(bench): the oci scenario against the real binary and on the laptop: an integration test (bench tag) with a tiny profile through a mirror whose default OCI repo is the bench repo (seed fills and verifies hits, a storm of ten clients fetches each blob once, two seconds of warm pulls with no error); local.sh's SCENARIO=oci (the oci bench repo with a year's ttl, seed, cold storm, run; PROFILE, COPIES, COLD_CLIENTS); make bench passes SCENARIO through, raw by default

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

### Task 7: The cloud bench takes SCENARIO=oci

**Files:**
- Modify (whole file given): `bench/results/README.md`
- Modify (whole file given): `bench/scaleway/README.md`
- Modify (whole file given): `bench/scaleway/report.py`
- Modify (whole file given): `bench/scaleway/run.sh`

**Interfaces:**
- Consumes: Tasks 1–6 (the three phases and their JSON).
- Produces: `SCENARIO=oci` in `bench/scaleway/run.sh` (provision, seed, bench, report), oci rendering in `report.py`, results in `bench/results/<version>-<date>-oci.md`.

Spec §6 (cloud): the server's bench repo becomes an oci repo when `SCENARIO=oci`, the client runs seed, cold and the warm legs with `profiles/oci.json`, oci defaults 50 clients and 600 s, stale per-phase results removed before each phase. Raw's path is unchanged. No Go test: this runs only on Scaleway.

- [ ] **Step 1: Write the code**

`bench/results/README.md`:

```markdown
# Recorded benchmark figures

One file per measured release: `<version>-<date>.md`, for example
`v0.2.0-2026-10-14.md`. Spec §13.1: *"throughput is recorded per release, so
that a regression is noticed."* This directory is the record; a regression is
read by comparing two files of it.

An oci record (`SCENARIO=oci`, bench OCI spec) is `<version>-<date>-oci.md`:
container-image pulls, not files. Its rows are `manifest` and `blob` plus pulls
per second, and a cold section with the upstream fetches per blob; it is never
compared with a raw record.

## How a file gets here

    RECORD=1 bench/scaleway/run.sh all      # or: RECORD=1 make bench-cloud

`run.sh report` writes `out/run-<timestamp>/results.md` and, with `RECORD=1`,
copies it to `bench/results/<version>-<date>.md`. The version is
`git describe --tags --always --dirty` at the time of the run, so a recorded
figure names the exact commit it measured — and a file whose name carries
`-dirty` was measured on an uncommitted tree and should not be published as a
release figure.

The file is `report.py`'s output, unedited. Notes belong under a heading of
their own at the end, not inside the tables: the tables are generated, and a
re-render (`run.sh report out/run-<ts>`) must produce the same file.

## What a record must carry

`report.py` prints all of it; this is what a reader of the record needs, and
what a hand-written record (a bare-metal run, another provider) must also
carry:

- **The version** measured, and what the binary reports as its own version.
- **The machines**: the instance types of the server and the client, the
  server's core count and its link bandwidth in Gbit/s. A figure without the
  link is not a figure: "3 GB/s" means one thing on 10 GbE and another on 25.
- **The load**: number of clients, duration, the small/large mix, and the tree
  (how many files of each size). The mix is a share of the **clients**: 90:10
  with 200 clients is 180 clients looping on small files and 20 on large ones,
  for the whole run. A record must say how many clients each class had, because
  that is what makes its row readable.
- **What each row means**: *small* is metadata service under load — small files
  per second and the latency of one while the link is busy; *large* is the link
  — the throughput the large clients pulled through the cache, which is the
  figure HA design §8's 10 GbE acceptance is read against; *total* is their sum
  (its throughput is the large clients', its p50 the small clients').
- **Both legs**: plain HTTP and HTTPS. §13.2 item 10 asks for the TLS figure to
  be measured and published; a record with `HTTPS=0` says so, and is
  incomplete.
- **Per class and total**: requests, requests/s, bytes, throughput, p50, p95,
  p99, max, errors. A run with errors is not a throughput result.
- **The mirror's own counters** over the same window, and whether they agree
  with what the clients counted (§13.2 item 9).
- **`sar` and `iostat`** averages, so that a figure short of the link can be
  read against the link and the disk.
- **How the machine differs from the reference node** (16 cores, 64 GiB, 10 GbE
  of HA design §8). The default Scaleway type has three times the cores and
  96 % of the link, which flatters the HTTPS leg; `report.py` prints that note
  and it must stay in the record.

## Comparing two records

Two records only compare when their loadgen results carry the same `v` (the
version of `results.json`): `v: 1` split the mix by request count and its
per-class rows mean something else than `v: 2`'s, which splits it by client.

Read the plain-HTTP **large** throughput first (the link), then the **small**
row's requests/s and p99 (metadata under load), then the HTTPS totals. A drop in throughput with the same instance types and the same
tree is the regression the record exists to catch — most often a
`http.ResponseWriter` wrapper that lost `io.ReaderFrom` and took the hit path
off `sendfile` (HA design §8; `TestHitFromTheFrontDoorKeepsSendfile` in
`internal/server` is the unit test that catches it before a benchmark has to).
```

`bench/scaleway/README.md`:

```markdown
# Scaleway benchmark

One KissMirror server and one load-generating client on Scaleway, driven by
`run.sh`. The client generates a deterministic tree (10 000 small files of
4 KiB and 8 large ones of 512 MiB by default), serves it as the mirror's raw
upstream long enough to fill the cache, and then asks for it again from 200
concurrent clients — over plain HTTP, and then over HTTPS with a self-signed
certificate. `/_metrics`, `sar` and `iostat` are captured around each leg and
rendered into `out/run-<timestamp>/results.md`.

This is the benchmark of spec §13.1 and the acceptance criterion of §13.2
item 10: *"on the reference node (16 cores, 64 GiB of RAM, local NVMe, 10 GbE),
cache hits saturate the link over plain HTTP with at least 200 concurrent
clients. The figure over HTTPS is measured and published."*

`make bench` is the local smoke run (a loopback instance, 30 seconds, recorded
nowhere). This directory is where the published figure comes from.

## Prerequisites

- `terraform` (>= 1.5), `go`, `ssh`, `python3` on this machine.
- A `.env` at the repository root with `SCW_ACCESS_KEY`, `SCW_SECRET_KEY` and
  `SCW_DEFAULT_PROJECT_ID` (an API key allowed to manage instances, block
  volumes, security groups and flexible IPs in the project). `run.sh` sources
  only the `SCW_` lines of it and never prints them.
- Your SSH public key at `~/.ssh/id_ed25519.pub`, or `TF_VAR_ssh_public_key_path`
  pointing at another one.

## Run

    bench/scaleway/run.sh all      # build, apply, provision, seed, bench, report
    bench/scaleway/run.sh down     # destroy everything (YES=1 skips the prompt)

Or step by step: `build`, `up`, `provision`, `seed`, `bench`, `report`, `down`.
From the repository root, `make bench-cloud` is `all` followed by `down`, and
`make bench-cloud-up` is `all` without it.

Tunables (environment): `YES=1` (no Terraform prompt), `HTTPS=0` (skip the TLS
leg), `RECORD=1` (also write `bench/results/<version>-<date>.md`), `CLIENTS`
(200), `DURATION` (60s), `SMALL` (10000), `SMALL_SIZE` (4KiB), `LARGE` (8),
`LARGE_SIZE` (512MiB), `MIX` (90:10), `CONCURRENCY` (32, the fill's
parallelism).

`SCENARIO=oci` benches container images instead of files (bench OCI spec §6):
the server's `bench` repo is an oci repo and the default OCI repo, the client
seeds `COPIES` (1) copies of the images shaped by `PROFILE`
(`profiles/oci.json`, about 3.9 GB, built into loadgen), and `bench` first
pull-storms a cold round (`COLD_CLIENTS`, 20; `COLD_SHAPE`, storm or spread) on
the HTTP listener, then measures warm pulls on each leg with `CLIENTS` (50 for
oci) and `DURATION` (600s for oci: the heavy image must be able to finish pulls
within a leg). A leg warns when the transfers cut at the deadline hold more
than a tenth of its blob bytes, because the blob latencies and pulls/s leave
them out. With the defaults that takes a leg below about 3.5 Gbit/s, such as
an HTTPS leg bound by TLS. Such a warning then describes that leg's
pulls/s and latencies, not its pull-equivalents/s, which counts every byte. The round is by default the next one the client's tree has not
had, so a second `bench` on the same machines is cold again; `ROUND` forces one.
Each round adds about 3.9 GB on both machines. The cold phase fails when a blob
was fetched from the registry more than once, or when the round was already
cached; `bench` still runs the legs and writes the report, then exits non-zero.
`SCENARIO` must be the same for `provision` (which writes the server's
configuration) and for `seed` and `bench`. `RECORD=1` writes
`bench/results/<version>-<date>-oci.md`.

The three ports — 8080 (HTTP), 8443 (HTTPS) and 9080 (the seed tree) — are
**not** tunables. They are constants in `variables.tf`, which the security
groups and the Terraform side come from, and in `run.sh`, which writes the
listener and points the client at it; the two have to agree, so change them in
both places or not at all.

`run.sh all` destroys nothing, and neither does a failure inside it: when a
step fails, the script says `machines may still be running: … down destroys
them` on stderr, because that is the message worth EUR 2.60 an hour.

## What the figures mean

`MIX` is a share of the **clients**, not of the requests: `90:10` with 200
clients is 180 clients looping on 4 KiB files and 20 looping on 512 MiB files,
each on its own keep-alive connection, from the first second to the last. Each
row of the report is then a measurement of its own:

- **small** — metadata service *under load*: how many 4 KiB files the mirror
  answers per second, and the latency of one, while the large clients are
  saturating the link. This is what a build farm's `simple/` traffic feels.
- **large** — the link: the throughput of the 20 clients pulling whole files
  through the cache. This is the number HA design §8's "hits saturate a 10 GbE
  link" is read against; its latency is the time of a complete 512 MiB file.
- **total** — the two added. Its throughput is the large clients' and its p50
  the small clients', because the classes never share a client.

A mix by request count would measure neither: a 512 MiB transfer takes about a
thousand times as long as a 4 KiB one, so a client choosing per request spends
~99 % of the run inside a large file, the small figure becomes a handful of
requests made in the first second, and the large p50 becomes the whole run.

The window is exact. Whatever is still in flight when `DURATION` is up is cut
there through the request's context and the bytes it had already read are
counted, so the throughput is bytes over the duration and not bytes over a
duration stretched by a drain in which fewer and fewer clients were active.

## The machines, and why these types

The reference node of HA design §8 is 16 cores, 64 GiB and a 10 GbE link.
Scaleway sells bandwidth with vCPUs, and no 16-core type comes near 10 Gbit/s —
`POP2-16C-64G` is 3.2 Gbit/s and `STANDARD3-X16C-64G` is 4.0. The link is what
the criterion is about, so the link is what was chosen:

| type | vCPU | RAM | bandwidth | EUR/hour | note |
|---|---:|---:|---:|---:|---|
| `POP2-HC-48C-96G` | 48 | 96 GiB | **9.6 Gbit/s** | 1.2700 | the default, server and client |
| `COMPUTE3-X48C-96G` | 48 | 96 GiB | 16.0 Gbit/s | 1.3970 | headroom above 10 GbE |
| `POP2-HN-10` | 4 | 8 GiB | 10.0 Gbit/s | 0.7264 | the cheapest exact 10 GbE; too few cores for the TLS leg |
| `GP1-XL` | 48 | 256 GiB | 10.0 Gbit/s | 1.6738 | an older generation, exactly 10 GbE |
| `COMPUTE3-X32C-64G` | 32 | 64 GiB | 8.0 Gbit/s | 0.9363 | the reference's RAM, 80 % of its link |
| `POP2-16C-64G` | 16 | 64 GiB | 3.2 Gbit/s | 0.5900 | the reference's shape, a third of its link |

(Bandwidth from the Instance API's `network.sum_internal_bandwidth` per type in
`fr-par-1`, read on 2026-09-23; prices exclude VAT and change — check the
current ones before quoting a cost.)

`POP2-HC-48C-96G` is 96 % of the reference link and its block-storage bandwidth
(5.9 GB/s) is far above its NIC, so a large object read from the volume rather
than from the page cache never becomes the limit. Its **48 cores are three
times the reference's 16**: that does not matter for plain HTTP, which leaves
through `sendfile`, but it flatters the HTTPS leg, where Go encrypts every byte
in user space. Read the TLS figure as an upper bound for a 16-core node, and
say so wherever it is published; `report.py` prints that note with the results.

The client is the same type on purpose. A client with a narrower link caps the
whole run, and the figure would be the client's rather than the mirror's.

Other defaults: a 100 GB `sbs_15k` block volume mounted at `/var/lib/kissmirror`
(the store), a 60 GB root volume on the client (the generated tree is about
4 GiB, with room to raise `LARGE`), Ubuntu 24.04, zone `fr-par-1`.

## Cost per run

Two `POP2-HC-48C-96G` at EUR 1.27/hour is EUR 2.54/hour, plus a few cents an
hour for the block volume, the two root volumes and the two flexible IPs: about
**EUR 2.60 per hour**. A default run — apply, provision, seed about 4 GiB, two
60-second legs, report — takes 20 to 30 minutes, so roughly **EUR 1 to 1.50**,
and nothing is billed once `down` completes. Raising `LARGE` or `DURATION`
mostly costs time, not money; leaving the machines up costs EUR 2.60 an hour
until they are destroyed.

## Keeping the machines up

`run.sh all` never destroys anything: when it ends, both machines are still
there. That is how to poke at a running instance.

    bench/scaleway/run.sh all
    ssh root@$(terraform -chdir=bench/scaleway output -raw server_ip)

On the server: `systemctl status kissmirror`, `journalctl -u kissmirror -f`,
`curl -s http://127.0.0.1:8081/status | jq` (the admin listener stays on
loopback, spec §11.1), and the dashboard at
`http://<server_ip>:8080/` from an address in the allow-list. The load
generator is on the client as `/usr/local/bin/loadgen`, with its tree in
`/root/bench/tree`; another measurement is one `run.sh bench` away, and
`loadgen run --help` lists what can be changed without touching anything else.

When you are done:

    bench/scaleway/run.sh down       # or: make bench-cloud-down

## What is opened to whom

Both security groups drop everything inbound except what is named here:

- **server**: SSH from `var.allowed_cidrs`; ports 8080 and 8443 from
  `var.allowed_cidrs` and from the client's address. The admin listener
  (127.0.0.1:8081) is not opened at all — it is reached over SSH.
- **client**: SSH from `var.allowed_cidrs`; the seed port (9080) from the
  server's address only, because the tree is the mirror's upstream and nothing
  else has any business reading it.

`var.allowed_cidrs` defaults to the public IP of the machine running Terraform,
as a /32 (the `http` provider asks `api.ipify.org` for it). Run it from behind
the VPN whose egress you want whitelisted, or pass
`-var 'allowed_cidrs=["a.b.c.d/32"]'`.

## The two legs

One listener serves one scheme, so the legs are sequential: `provision` writes
`/etc/kissmirror/http.yaml` and `/etc/kissmirror/https.yaml`, and `bench` copies
one over `/etc/kissmirror/kissmirror.yaml` and restarts the service between
them. The store is the same directory both times, so the TLS leg measures the
same hits as the plain one; only the transport changes. The certificate is a
self-signed ECDSA P-256 certificate for the server's IP, written by `provision`
(the load generator is given `--insecure` for that leg, which is the only thing
it turns off).

`HTTPS=0` skips the second leg. Spec §13.2 item 10 asks for that figure to be
measured and published, so a recorded result should have it; the report says so
when it is missing.

## Output

`out/run-<timestamp>/` holds `run.env` (the parameters and the instance types),
`seed.json`, `results-<leg>.json` (the load generator's own measurement),
`metrics-<leg>-{before,after}.prom`, `sar-<leg>.log`, `iostat-<leg>.log`,
`status-after.json` (read after the last leg and before the restart back to
HTTP, so that it still describes the process that served it) and `results.md`.
`report.py` renders the Markdown; it reads
only those files, so a run directory can be re-rendered later
(`run.sh report out/run-<ts>`).

`RECORD=1` copies `results.md` to `bench/results/<version>-<date>.md`, which is
the per-release record of spec §13.1. The version and the date are the run's
own, read from its `run.env`, so an old run re-rendered later is filed under
the release it was measured on; an existing file is never overwritten — the
second record of the same release on the same day is `-2`, the third `-3` —
and the name is printed. `out/`, the Terraform state and any `*.tfvars` are
git-ignored.
```

`bench/scaleway/report.py`:

````python
#!/usr/bin/env python3
"""Render a KissMirror benchmark run directory as Markdown.

Reads what run.sh's bench phase captured into out/run-<ts>/:

    run.env                     the run's parameters and the instance types
    seed.json                   what the seed phase generated and filled
    results-<leg>.json          the load generator's own measurement (v 2)
    metrics-<leg>-before.prom   the whole /_metrics document around each leg
    metrics-<leg>-after.prom
    sar-<leg>.log               the server's network counters during the leg
    iostat-<leg>.log            the store volume during the leg
    status-after.json           /status from the admin listener, when it answered

and, for SCENARIO=oci (run.env's scenario=oci), the cold phase's
results-cold.json, metrics-cold-{before,after}.prom, sar-cold.log and
iostat-cold.log, with legs whose classes are manifest and blob rather than
small and large.

The client-side figures come from the load generator; the server-side ones
from the difference between the two /_metrics documents. Both are printed,
because a disagreement between them is exactly what spec §13.2 item 9 is
about. Standard library only.
"""
import json
import os
import re
import sys

LINE = re.compile(r'^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{([^}]*)\})?\s+(\S+)')
LABEL = re.compile(r'([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"')

# Network bandwidth of the instance types this bench documents, in Gbit/s
# (Scaleway Instance API, network.sum_internal_bandwidth, fr-par-1, read on
# 2026-09-23). A type that is not here prints as "?" — add it rather than
# guess, the whole point of the figure is the share of the link it reached.
BANDWIDTH = {
    'POP2-HC-48C-96G': 9.6,
    'POP2-HC-32C-64G': 6.4,
    'POP2-HC-64C-128G': 12.8,
    'COMPUTE3-X48C-96G': 16.0,
    'COMPUTE3-X32C-64G': 8.0,
    'COMPUTE3-X64C-128G': 16.0,
    'POP2-HN-10': 10.0,
    'POP2-HN-5': 5.0,
    'GP1-XL': 10.0,
    'POP2-16C-64G': 3.2,
    'STANDARD3-X16C-64G': 4.0,
}

# The reference node of HA design §8, which the figures are read against.
REFERENCE_GBIT = 10.0
REFERENCE_CORES = 16

# The version of results.json this script reads (loadgen's resultsVersion). A
# v1 file split the mix by request count, so its per-class rows are not
# comparable with a v2 one's; the report says so rather than drawing them as if
# they were the same measurement.
RESULTS_VERSION = 2

# What each row of the per-leg table means. The mix is a share of the clients,
# so each class is a measurement of its own rather than a slice of one stream.
FIGURE_MEANING = (
    '- **small**: metadata service under load — small files answered per second, and the latency of '
    'one, while the large clients keep the link busy.\n'
    '- **large**: the link — what the large clients pulled through the cache. This is the figure HA '
    "design §8's 10 GbE acceptance is read against; its latency is the time of one whole file.\n"
    '- **total**: the two added together (its throughput is the large clients\', its p50 the small '
    "clients'). Nothing is diluted: a client belongs to one class for the whole run.\n"
)


def load_env(run):
    env = {}
    p = os.path.join(run, 'run.env')
    if os.path.exists(p):
        for line in open(p):
            if '=' in line:
                k, v = line.rstrip('\n').split('=', 1)
                env[k] = v
    return env


def load_json(run, name):
    p = os.path.join(run, name)
    if not os.path.exists(p):
        return None
    try:
        return json.load(open(p))
    except ValueError:
        return None


def parse_prom(path):
    """Return {(name, ((label, value), ...)): float}."""
    out = {}
    if not os.path.exists(path):
        return out
    for line in open(path):
        line = line.strip()
        if not line or line.startswith('#'):
            continue
        m = LINE.match(line)
        if not m:
            continue
        name, _, labels, value = m.groups()
        labs = tuple(sorted(LABEL.findall(labels or '')))
        try:
            out[(name, labs)] = float(value)
        except ValueError:
            pass
    return out


def delta(before, after):
    """after − before for every counter-like series."""
    return {k: after[k] - before.get(k, 0.0)
            for k in after if k[0].endswith(('_total', '_bucket', '_sum', '_count'))}


def by_label(d, name, label):
    res = {}
    for (n, labs), v in d.items():
        if n != name or v == 0:
            continue
        key = dict(labs).get(label, '')
        res[key] = res.get(key, 0) + v
    return res


def gauge(snapshot, name):
    return sum(v for (n, _), v in snapshot.items() if n == name)


def human(n):
    n = float(n)
    for unit in ('B', 'KiB', 'MiB', 'GiB', 'TiB'):
        if abs(n) < 1024 or unit == 'TiB':
            return f'{n:.2f} {unit}' if unit != 'B' else f'{int(n)} B'
        n /= 1024
    return f'{n:.2f} TiB'


def gbit(bytes_per_second):
    return bytes_per_second * 8 / 1e9


def counts(d):
    return ' '.join(f'{k or "-"}:{int(v)}' for k, v in sorted(d.items())) or '-'


def sar_summary(path):
    """Average received and transmitted MB/s per interface over the leg."""
    if not os.path.exists(path):
        return {}
    cols, acc = None, {}
    for line in open(path):
        parts = line.split()
        if not parts:
            continue
        if 'IFACE' in parts:
            cols = parts[parts.index('IFACE'):]
            continue
        if not cols or len(parts) < len(cols) + 1 or parts[0] == 'Average:':
            continue
        row = dict(zip(cols, parts[len(parts) - len(cols):]))
        iface = row.get('IFACE', '')
        if iface in ('lo', ''):
            continue
        a = acc.setdefault(iface, {'n': 0, 'rxkB/s': 0.0, 'txkB/s': 0.0})
        try:
            a['rxkB/s'] += float(row.get('rxkB/s', 0))
            a['txkB/s'] += float(row.get('txkB/s', 0))
        except ValueError:
            continue
        a['n'] += 1
    return {k: {'rx': v['rxkB/s'] / v['n'], 'tx': v['txkB/s'] / v['n']}
            for k, v in acc.items() if v['n'] > 0}


def iostat_summary(path):
    """Average r/s, w/s, read MB/s, write MB/s and %util per device."""
    if not os.path.exists(path):
        return {}
    cols, acc = None, {}
    for line in open(path):
        parts = line.split()
        if not parts:
            continue
        if parts[0] == 'Device':
            cols = parts
            continue
        if cols and len(parts) == len(cols) and not parts[0].startswith(('Linux', 'avg')):
            row = dict(zip(cols, parts))
            a = acc.setdefault(row['Device'], {'n': 0, 'r/s': 0.0, 'w/s': 0.0, 'rMB/s': 0.0, 'wMB/s': 0.0, '%util': 0.0})
            a['n'] += 1
            for k in ('r/s', 'w/s', 'rMB/s', 'wMB/s', '%util'):
                try:
                    a[k] += float(row.get(k, 0))
                except ValueError:
                    pass
    return {dev: {k: (v / a['n'] if k != 'n' else v) for k, v in a.items()}
            for dev, a in acc.items() if a['n'] > 1}


def legs(run):
    out = []
    for name in ('http', 'https'):
        res = load_json(run, f'results-{name}.json')
        if res:
            out.append((name, res))
    return out


def link_gbit(env):
    server = env.get('server_type', '')
    return BANDWIDTH.get(server)


def print_header(run, env, seed):
    print(f'# KissMirror benchmark, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    print(f'- load: {env.get("clients", "?")} clients, {env.get("duration", "?")}, mix {env.get("mix", "?")} '
          f'(small:large **by client**: each client loops on one class for the whole run)')
    print(f'- tree: {env.get("small", "?")} x {env.get("small_size", "?")} and '
          f'{env.get("large", "?")} x {env.get("large_size", "?")}')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("files", "?")} files, {human(seed.get("bytes", 0))}, filled in '
              f'{fill.get("seconds", 0):.0f} s ({fill.get("misses", 0)} misses, {fill.get("verified", 0)} re-checked as hits)')
    print()
    print('Reference (HA design §8): 16 cores, 64 GiB, 10 GbE, cache hits saturating the link from at '
          'least 200 concurrent clients over plain HTTP; the HTTPS figure measured and published.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES}. No Scaleway '
              f'instance type pairs 16 cores with a 10 Gbit/s link (the best 16-core types are 3.2 and 4.0 '
              f'Gbit/s), so the link was chosen over the core count. Plain HTTP goes out through sendfile '
              f'and barely uses the cores; the HTTPS figure below encrypts in user space and should be read '
              f'as an upper bound for a 16-core node.')
    print()


def print_summary(env, all_legs):
    link = link_gbit(env)
    print('## Result\n')
    print('| leg | requests/s | throughput | share of the link | p50 | p95 | p99 | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|')
    for name, res in all_legs:
        t = res['total']
        g = gbit(t['bytes_per_second'])
        share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
        print(f'| {name} | {t["requests_per_second"]:.0f} | {g:.2f} Gbit/s | {share} | '
              f'{t["p50_seconds"] * 1000:.2f} ms | {t["p95_seconds"] * 1000:.2f} ms | '
              f'{t["p99_seconds"] * 1000:.2f} ms | {t["errors"]} |')
    print()
    if link:
        print(f'The 10 GbE target of HA design §8 is 1.25 GB/s; this link is {link:.1f} Gbit/s '
              f'({link / REFERENCE_GBIT * 100:.0f} % of the reference).\n')


def row(name, c):
    print(f'| {name} | {c.get("clients", "?")} | {c["requests"]} | {c["requests_per_second"]:.0f} | '
          f'{human(c["bytes"])} | {gbit(c["bytes_per_second"]):.2f} Gbit/s | {c["mean_seconds"] * 1000:.2f} ms | '
          f'{c["p50_seconds"] * 1000:.2f} ms | {c["p95_seconds"] * 1000:.2f} ms | '
          f'{c["p99_seconds"] * 1000:.2f} ms | {c["max_seconds"] * 1000:.2f} ms | {c["errors"]} |')


def print_leg(run, name, res):
    print(f'## Leg {name}\n')
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}`\n')
    if res.get('v') != RESULTS_VERSION:
        print(f'> This leg\'s `results.json` is version {res.get("v", "?")} and this report reads '
              f'version {RESULTS_VERSION}. Version 1 split the mix by request count, so its per-class '
              f'rows measure something else and must not be compared with a version 2 record.\n')
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    for cls in ('small', 'large'):
        c = res['classes'].get(cls)
        if not c:
            continue
        row(cls, c)
    row('**total**', res['total'])
    print()
    print(FIGURE_MEANING)
    cut = sum(res['classes'].get(cls, {}).get('cut', 0) for cls in ('small', 'large'))
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()
    print_server_side(run, name, res)


def print_server_side(run, name, res):
    """The mirror's counters, the network and the disk over one leg."""
    before = parse_prom(os.path.join(run, f'metrics-{name}-before.prom'))
    after = parse_prom(os.path.join(run, f'metrics-{name}-after.prom'))
    if after:
        d = delta(before, after)
        results = by_label(d, 'kissmirror_client_requests_total', 'result')
        sources = by_label(d, 'kissmirror_client_response_bytes_total', 'source')
        upstream = by_label(d, 'kissmirror_upstream_requests_total', 'code_class')
        print('The mirror\'s own counters over the same window (spec §11.4):\n')
        print(f'- client requests by result: {counts(results)}')
        by_source = ' '.join(f'{k}:{human(v)}' for k, v in sorted(sources.items()) if v) or '-'
        print(f'- response bytes by source: {by_source}')
        print(f'- upstream requests by class: {counts(upstream)} '
              f'(a run against a filled cache reaches no upstream)')
        print(f'- store: {human(gauge(after, "kissmirror_store_bytes"))} in '
              f'{int(gauge(after, "kissmirror_store_objects"))} objects; '
              f'disk free {human(gauge(after, "kissmirror_disk_free_bytes"))}')
        client_requests = sum(results.values())
        if client_requests and abs(client_requests - res['total']['requests']) > 0.02 * client_requests:
            print(f'- **the mirror counted {int(client_requests)} requests and the clients {res["total"]["requests"]}** '
                  f'(more than 2 % apart; §13.2 item 9 wants them to agree)')
        print()

    net = sar_summary(os.path.join(run, f'sar-{name}.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()
    disk = iostat_summary(os.path.join(run, f'iostat-{name}.log'))
    if disk:
        print('| device | r/s | w/s | read MB/s | write MB/s | %util |')
        print('|---|---:|---:|---:|---:|---:|')
        for dev, a in sorted(disk.items()):
            if a['r/s'] + a['w/s'] < 0.5:
                continue
            print(f'| {dev} | {a["r/s"]:.0f} | {a["w/s"]:.0f} | {a["rMB/s"]:.1f} | {a["wMB/s"]:.1f} | {a["%util"]:.0f} |')
        print()


# SCENARIO=oci (bench OCI spec). The rows are named for what a pull asks:
# manifests (tags, indexes, platform manifests) and blobs (configs, layers).
OCI_MEANING = (
    '- **manifest**: every request for a tag, an index or a platform\'s manifest — the metadata of a pull, '
    'and what a runner waits on before the first layer.\n'
    '- **blob**: every config and layer; its throughput is what the link carried to the runners, and its '
    'latency is the time of one whole blob.\n'
    '- **pull-equivalents/s**: the blob throughput in pulls of the set\'s mean size, the figure that does not '
    'depend on the duration; **pulls/s** counts whole pulls only and favours the small images when the heavy ones '
    'cannot finish within the leg (the per-image table and the warnings say when).\n'
)


def oci_of(res):
    """The oci part of a run result (loadgen's results.oci)."""
    return res.get('oci') or {}


def is_oci(run, env, all_legs):
    return (env.get('scenario') == 'oci' or any(res.get('format') == 'oci' for _, res in all_legs)
            or os.path.exists(os.path.join(run, 'results-cold.json')))


def ms(seconds):
    return f'{seconds * 1000:.2f} ms'


def cold_clients(cold):
    """The clients that pulled, and those asked for when spread used fewer."""
    asked, active = cold.get('clients', '?'), cold.get('active_clients', cold.get('clients', '?'))
    if active != asked:
        return f'{asked} clients asked for, {active} pulled'
    return f'{asked} clients'


def print_oci_header(run, env, seed, cold):
    print(f'# KissMirror benchmark, oci, {os.path.basename(run)}\n')
    link = link_gbit(env)
    link_text = f'{link:.1f} Gbit/s' if link else 'unknown bandwidth'
    print(f'- version: `{env.get("version", "?")}`, binary reports `{env.get("kissmirror_version", "?")}`')
    print(f'- server: {env.get("server_type", "?")} ({link_text}, {env.get("server_cores", "?")} cores, '
          f'kernel {env.get("server_kernel", "?")}); client: {env.get("client_type", "?")}')
    print(f'- images: profile `{env.get("profile", "?")}`, {env.get("copies", "?")} cop(ies) in the warm set')
    print(f'- warm: {env.get("clients", "?")} clients, {env.get("duration", "?")} per leg, each a whole pull at a '
          f'time (layers three at a time, as dockerd)')
    # The round actually measured is the cold phase's own: run.env says only
    # what was asked for ("next" when ROUND was left to the tree).
    round_used = cold.get('round', '?') if cold else env.get('round', '?')
    print(f'- cold: round {round_used}, {env.get("cold_clients", "?")} clients, shape '
          f'{env.get("cold_shape", "?")}, on the HTTP listener')
    if seed:
        fill = seed.get('fill') or {}
        print(f'- seed: {seed.get("images", "?")} warm images, {human(seed.get("bytes", 0))} in the tree, filled with '
              f'{fill.get("pulls", 0)} pulls ({fill.get("blobs", 0)} blobs, {fill.get("misses", 0)} misses) in '
              f'{fill.get("seconds", 0):.0f} s; {fill.get("verified", 0)} pulled again with every blob a hit')
    print()
    print('The oci figure is the reference for images (bench OCI spec §1): warm pull-equivalents per second (the '
          'blob throughput in pulls of the set\'s mean size) and the link they fill, and what a pull storm on images '
          'nobody has cached does.')
    cores = env.get('server_cores')
    if cores and cores.isdigit() and int(cores) > REFERENCE_CORES:
        print(f'\n> This machine has {cores} cores against the reference\'s {REFERENCE_CORES} (HA design §8); the '
              f'link was chosen over the core count, as for the raw record.')
    print()


def print_oci_summary(env, all_legs, cold):
    link = link_gbit(env)
    print('## Result\n')
    if all_legs:
        print('| leg | pull-equivalents/s | pulls/s | blob throughput | share of the link | manifest p50 | manifest p99 | '
              'blob p50 | blob p99 | errors |')
        print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
        for name, res in all_legs:
            o = oci_of(res)
            m = res['classes'].get('manifest', {})
            b = res['classes'].get('blob', {})
            g = gbit(b.get('bytes_per_second', 0))
            share = f'{100 * g / link:.0f} % of {link:.1f} Gbit/s' if link else '?'
            print(f'| {name} | {o.get("pull_equivalents_per_second", 0):.1f} | {o.get("pulls_per_second", 0):.1f} | '
                  f'{g:.2f} Gbit/s | {share} | '
                  f'{ms(m.get("p50_seconds", 0))} | {ms(m.get("p99_seconds", 0))} | '
                  f'{ms(b.get("p50_seconds", 0))} | {ms(b.get("p99_seconds", 0))} | {res["total"]["errors"]} |')
        print()
        for name, res in all_legs:
            for w in oci_of(res).get('warnings') or []:
                print(f'> **Warning** ({name}): {w}.\n')
    if cold:
        over = len(cold.get('over_fetched') or [])
        unfetched = cold.get('unfetched', 0)
        if over:
            verdict = f'**{over} objects fetched from the registry more than once**'
        elif cold.get('failed', 0):
            verdict = f'**{cold["failed"]} pulls failed**'
        elif unfetched:
            verdict = f'**the round was already cached ({unfetched} paths never reached the registry): not a cold figure**'
        else:
            verdict = 'every blob fetched from the registry once'
        print(f'Cold ({cold.get("shape", "?")}, {cold_clients(cold)}): {cold.get("pulls", 0)} pulls, '
              f'{cold.get("failed", 0)} failed, pull p50 {ms(cold.get("pull_p50_seconds", 0))}, '
              f'p95 {ms(cold.get("pull_p95_seconds", 0))}; {verdict}.\n')


def print_cold(run, cold):
    print(f'## Cold round {cold.get("round", "?")}, {cold.get("shape", "?")}\n')
    print(f'- {cold_clients(cold)}, {cold.get("images", "?")} images of profile '
          f'`{cold.get("profile", "?")}` ({cold.get("copies", "?")} cop(ies)), platform {cold.get("platform", "?")}, '
          f'against `{cold.get("mirror", "?")}`\n')
    print('| pulls | failed | pull p50 | pull p95 | pull max | wall | to the clients | from the registry |')
    print('|---:|---:|---:|---:|---:|---:|---:|---:|')
    print(f'| {cold.get("pulls", 0)} | {cold.get("failed", 0)} | {ms(cold.get("pull_p50_seconds", 0))} | '
          f'{ms(cold.get("pull_p95_seconds", 0))} | {ms(cold.get("pull_max_seconds", 0))} | '
          f'{cold.get("seconds", 0):.1f} s | {human(cold.get("client_bytes", 0))} '
          f'({gbit(cold.get("client_bytes_per_second", 0)):.2f} Gbit/s) | {human(cold.get("registry_bytes", 0))} '
          f'({gbit(cold.get("registry_bytes_per_second", 0)):.2f} Gbit/s) |')
    print()
    per_blob = cold.get('fetches_per_blob') or {}
    dist = ', '.join(f'{k} GET(s) × {v} blobs' for k, v in sorted(per_blob.items(), key=lambda kv: int(kv[0])))
    print(f'Upstream fetches per blob ({cold.get("blobs", 0)} blobs): {dist or "none"}; the registry answered '
          f'{cold.get("tag_heads", 0)} HEADs on tags (revalidations, allowed in any number), '
          f'{cold.get("digest_manifest_heads", 0)} on manifests by digest and {cold.get("blob_heads", 0)} on blobs.\n')
    over = cold.get('over_fetched') or []
    if over:
        print('**Deduplication failure**: these paths were answered more than one GET.\n')
        print('| path | GETs |')
        print('|---|---:|')
        for o in over:
            print(f'| `{o["path"]}` | {o["gets"]} |')
        print()
    # A round already cached is said once, by loadgen's own warning below.
    for w in cold.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    for sample in (cold.get('error_samples') or [])[:5]:
        print(f'- error: `{sample}`')
    if cold.get('error_samples'):
        print()
    before = parse_prom(os.path.join(run, 'metrics-cold-before.prom'))
    after = parse_prom(os.path.join(run, 'metrics-cold-after.prom'))
    if after:
        d = delta(before, after)
        print('The mirror\'s own counters over the phase (spec §11.4):\n')
        print(f'- client requests by result: {counts(by_label(d, "kissmirror_client_requests_total", "result"))}')
        print(f'- upstream requests by class: {counts(by_label(d, "kissmirror_upstream_requests_total", "code_class"))}')
        up = sum(by_label(d, 'kissmirror_upstream_bytes_total', 'upstream').values())
        print(f'- upstream bytes: {human(up)}; readers that joined a download in flight: '
              f'{int(sum(by_label(d, "kissmirror_download_readers_coalesced_total", "repo").values()))}')
        print()
    net = sar_summary(os.path.join(run, 'sar-cold.log'))
    if net:
        print('| interface | rx | tx |')
        print('|---|---:|---:|')
        for iface, v in sorted(net.items()):
            print(f'| {iface} | {v["rx"] * 8 / 1e6:.2f} Gbit/s | {v["tx"] * 8 / 1e6:.2f} Gbit/s |')
        print()


def print_oci_leg(run, name, res):
    print(f'## Leg {name}\n')
    o = oci_of(res)
    print(f'- {res["clients"]} clients, {res["seconds"]:.1f} s against `{res["mirror"]}`, platform '
          f'{o.get("platform", "?")}, {o.get("images", "?")} warm images of profile `{o.get("profile", "?")}`\n')
    print('| class | clients | requests | req/s | bytes | throughput | mean | p50 | p95 | p99 | max | errors |')
    print('|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|')
    for cls in ('manifest', 'blob'):
        c = res['classes'].get(cls)
        if c:
            row(cls, c)
    row('**total**', res['total'])
    print()
    print(f'**{o.get("pull_equivalents_per_second", 0):.1f} pull-equivalents/s** (blob bytes per second over the mean '
          f'pull of the set, {human(o.get("mean_pull_bytes", 0))}); whole pulls: {o.get("pulls_per_second", 0):.1f} '
          f'pulls/s ({o.get("pulls", 0)})\n')
    if o.get('per_image'):
        print('| image | pulls | mean | p95 | bytes |')
        print('|---|---:|---:|---:|---:|')
        for im in o['per_image']:
            print(f'| `{im["image"]}` | {im["pulls"]} | {ms(im["mean_seconds"])} | {ms(im["p95_seconds"])} | '
                  f'{human(im["bytes"])} |')
        print()
    for w in o.get('warnings') or []:
        print(f'> **Warning**: {w}.\n')
    print(OCI_MEANING)
    cut = res['total'].get('cut', 0)
    if cut:
        print(f'- {cut} transfers were still in flight at the deadline and were cut there; the bytes they '
              f'had read are counted, so the throughput is bytes over the duration exactly.\n')
    for sample in res.get('error_samples', [])[:5]:
        print(f'- error: `{sample}`')
    if res.get('error_samples'):
        print()
    print_server_side(run, name, res)


def main_oci(run, env, seed, all_legs):
    cold = load_json(run, 'results-cold.json')
    print_oci_header(run, env, seed, cold)
    if not all_legs and not cold:
        print('No phase produced results: the run failed before the measurement.')
        return
    print_oci_summary(env, all_legs, cold)
    if cold:
        print_cold(run, cold)
    for name, res in all_legs:
        print_oci_leg(run, name, res)
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0).\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


def main():
    run = sys.argv[1]
    env = load_env(run)
    seed = load_json(run, 'seed.json')
    all_legs = legs(run)
    if is_oci(run, env, all_legs):
        main_oci(run, env, seed, all_legs)
        return
    print_header(run, env, seed)
    if not all_legs:
        print('No leg produced results: the run failed before the measurement.')
        return
    print_summary(env, all_legs)
    for name, res in all_legs:
        print_leg(run, name, res)
    if env.get('https') == '0':
        print('> The HTTPS leg was skipped (HTTPS=0). Spec §13.2 item 10 asks for that figure to be '
              'measured and published, so a recorded result should have it.\n')
    status = load_json(run, 'status-after.json')
    if status:
        print('## /status after the run\n')
        print('```json')
        print(json.dumps(status, indent=1)[:4000])
        print('```')


if __name__ == '__main__':
    main()
````

`bench/scaleway/run.sh`:

```bash
#!/usr/bin/env bash
# KissMirror Scaleway benchmark: one server, one load-generating client.
#
#   bench/scaleway/run.sh build      cross-compile kissmirror and loadgen for linux/amd64
#   bench/scaleway/run.sh up         terraform apply (asks; YES=1 skips the prompt)
#   bench/scaleway/run.sh provision  mount the volume, push the binaries, write the config and the
#                                    self-signed certificate, start the service, wait for /_health
#   bench/scaleway/run.sh seed       generate the tree on the client and fill the mirror's cache through it
#   bench/scaleway/run.sh bench      the measurement: plain HTTP, then HTTPS (HTTPS=0 skips the second leg);
#                                    SCENARIO=oci first pull-storms a cold round on the HTTP listener
#   bench/scaleway/run.sh report     out/run-<ts>/results.md from the captured data (RECORD=1 also
#                                    writes bench/results/<version>-<date>.md, -oci.md for SCENARIO=oci,
#                                    from the run's own run.env, suffixed -2, -3, … rather than overwriting)
#   bench/scaleway/run.sh all        build up provision seed bench report
#   bench/scaleway/run.sh down       terraform destroy (asks; YES=1 skips the prompt)
#
# Tunables (environment): YES=1 (no terraform prompt), HTTPS=0 (skip the TLS leg),
# RECORD=1 (write bench/results/<version>-<date>.md), CLIENTS (200), DURATION (60s),
# SMALL (10000), SMALL_SIZE (4KiB), LARGE (8), LARGE_SIZE (512MiB), MIX (90:10),
# SEED (1), CONCURRENCY (32, the fill's parallelism).
#
# SCENARIO=oci (bench OCI spec §6) benches container images instead of files:
# the server's bench repo is an oci repo and the default OCI repo, the client
# generates images shaped by PROFILE (profiles/oci.json, about 3.9 GB a set,
# built into loadgen) and seeds COPIES (1) copies of them; `bench` pull-storms a
# fresh cold round (ROUND: by default the next one the client's tree has not
# had, so a second `bench` on the same machines is cold again) with
# COLD_CLIENTS (20) clients in COLD_SHAPE (storm, or spread), then measures warm
# pulls on each leg with CLIENTS (50 for oci) and DURATION (600s for oci).
# SMALL, LARGE and MIX do not apply. Each cold round adds about 3.9 GB on both
# machines. SCENARIO must be the same for `provision` (which writes the
# server's configuration) and for `seed` and `bench`.
#
# The three ports are not tunables: they are constants here and in variables.tf,
# which the security groups come from, and have to agree.
#
# MIX is a share of the CLIENTS, not of the requests: 90:10 with 200 clients is
# 180 clients looping on 4 KiB files and 20 on 512 MiB files, for the whole run.
# The small figure is then metadata service under load (requests/s and latency)
# and the large one is the link.
#
# Nothing is destroyed unless `down` is run: `all` leaves both machines up, which is
# what the README's "keep the VMs" section is about — and every failure path after
# `up` says so, because at EUR 2.60/hour the silence is the expensive part.
#
# Credentials: SCW_ACCESS_KEY / SCW_SECRET_KEY / SCW_DEFAULT_PROJECT_ID are read from
# the repository's .env (only the SCW_ lines are sourced) and never printed.
#
# -E so that the ERR trap `all` installs is inherited by the functions it calls;
# nothing else sets one.
set -Eeuo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
OUT="$HERE/out"
mkdir -p "$OUT"

# Tunables.
SCENARIO="${SCENARIO:-raw}"
# oci's own defaults: its heaviest image is a 1.4 GB pull with a 1.37 GB layer
# on one connection. With 200 clients × 3 connections sharing a 10 GbE link
# no such pull finishes in 60 s, and the whole pulls and the blob latencies
# would describe the small images only; 50 clients for 600 s let the heavy
# image complete pulls on every leg. The headline, pull-equivalents/s, does
# not depend on either. The length also keeps the transfers the deadline cuts
# (about half a heavy layer per client, some 26 GB in all) under a tenth of
# what a leg carries down to about 3.5 Gbit/s, where loadgen's cut-bytes
# warning starts (a TLS-bound HTTPS leg below that still warns, and rightly).
if [ "$SCENARIO" = oci ]; then
  CLIENTS="${CLIENTS:-50}"
  DURATION="${DURATION:-600s}"
else
  CLIENTS="${CLIENTS:-200}"
  DURATION="${DURATION:-60s}"
fi
SMALL="${SMALL:-10000}"
SMALL_SIZE="${SMALL_SIZE:-4KiB}"
LARGE="${LARGE:-8}"
LARGE_SIZE="${LARGE_SIZE:-512MiB}"
MIX="${MIX:-90:10}"
SEED="${SEED:-1}"
CONCURRENCY="${CONCURRENCY:-32}"
HTTPS="${HTTPS:-1}"
RECORD="${RECORD:-0}"
PROFILE="${PROFILE:-profiles/oci.json}"
COPIES="${COPIES:-1}"
ROUND="${ROUND:-}"
COLD_CLIENTS="${COLD_CLIENTS:-20}"
COLD_SHAPE="${COLD_SHAPE:-storm}"

# Ports: the same values as variables.tf, which is where the security groups and
# the Terraform side of the listeners come from. Constants on purpose, not
# tunables — an override here would open one port and listen on another. Change
# them in variables.tf and here together.
HTTP_PORT=8080
HTTPS_PORT=8443
SEED_PORT=9080

SSH_OPTS=(-o StrictHostKeyChecking=accept-new -o "UserKnownHostsFile=$OUT/known_hosts" -o ConnectTimeout=10 -o ServerAliveInterval=30)

log() { printf '\033[1;34m[%s]\033[0m %s\n' "$(date +%H:%M:%S)" "$*" >&2; }

# warn_running names the machines `up` created and how to destroy them. `all`
# creates them in step 2 of 5 and nothing after that destroys anything — a
# failing provision, seed or bench under `make bench-cloud` stops make before
# its `down` line, deliberately, so that the evidence survives. The one thing
# that must not happen is ending there in silence. Printed once. hosts.env is
# written only after a successful apply, so an apply that failed part-way (a
# quota refusal after the first instance) is recognised by the state file
# Terraform wrote for what it did create.
WARNED=0
warn_running() {
  [ "$WARNED" = 0 ] || return 0
  if ! [ -f "$OUT/hosts.env" ] && ! grep -qs '"scaleway_instance_server"' "$HERE/terraform.tfstate"; then return 0; fi
  WARNED=1
  printf 'machines may still be running: %s down destroys them\n' "$0" >&2
}

die() { printf '\033[1;31merror:\033[0m %s\n' "$*" >&2; warn_running; exit 1; }

case "$SCENARIO" in
  raw | oci) ;;
  *) die "SCENARIO=$SCENARIO: the scenarios are raw and oci" ;;
esac

load_env() {
  [ -f "$ROOT/.env" ] || die "no $ROOT/.env with SCW_ACCESS_KEY / SCW_SECRET_KEY / SCW_DEFAULT_PROJECT_ID"
  # Only the SCW_ lines: the file holds other things, and none of them belong
  # in this process's environment.
  #
  # The value is taken verbatim, quotes included: SCW_SECRET_KEY="abc" exports
  # the four characters "abc" with the quotes, and the API then refuses the
  # credential with a message about the key, not about the quoting. Write the
  # .env lines unquoted (as KISS3's does).
  while IFS='=' read -r k v; do export "$k=$v"; done < <(grep -E '^SCW_(ACCESS_KEY|SECRET_KEY|DEFAULT_ORGANIZATION_ID|DEFAULT_PROJECT_ID)=' "$ROOT/.env")
  : "${SCW_ACCESS_KEY:?}" "${SCW_SECRET_KEY:?}" "${SCW_DEFAULT_PROJECT_ID:?}"
}

tf() { terraform -chdir="$HERE" "$@"; }

# tf_init is quiet, but its output is kept rather than dropped: a failure here
# is usually a provider that could not be downloaded or a lock file that does
# not match, and "terraform init failed" with no reason is a bad half-hour.
# Both `up` and `down` run it — `terraform destroy` refuses to run without it
# after a .terraform/ wipe, on the path whose whole purpose is to stop the bill.
tf_init() {
  if ! tf init -input=false > "$OUT/init.log" 2>&1; then
    cat "$OUT/init.log" >&2
    die "terraform init failed (the output above is also in $OUT/init.log)"
  fi
}

hosts() {
  [ -f "$OUT/hosts.env" ] || die "no $OUT/hosts.env: run '$0 up' first"
  # shellcheck disable=SC1091
  . "$OUT/hosts.env"
  : "${SERVER_IP:?}" "${CLIENT_IP:?}"
}

# rssh runs a command on a machine. The command is expanded by the remote
# shell, not this one (shellcheck's SC2029): that is what every caller wants —
# $(cat /root/sar.pid) below must be read on the instance.
# shellcheck disable=SC2029
rssh() { # rssh <ip> <command...>
  local ip="$1"; shift
  ssh "${SSH_OPTS[@]}" "root@$ip" "$@"
}

rscp() { scp "${SSH_OPTS[@]}" "$@"; }

wait_ssh() { # wait_ssh <ip>
  local ip="$1"
  for _ in $(seq 1 60); do
    if rssh "$ip" true 2>/dev/null; then return 0; fi
    sleep 5
  done
  die "ssh to $ip never came up"
}

wait_cloud_init() { # wait_cloud_init <ip>
  rssh "$1" 'cloud-init status --wait >/dev/null 2>&1 || true; cloud-init status || true'
}

# mount_volume <ip> <mountpoint> <label>: format the first blank disk and mount
# it, or find the one an earlier provision labelled and mount that. Idempotent,
# so that a re-provision of a live bench keeps the store it already filled.
mount_volume() {
  local ip="$1" mp="$2" label="$3"
  rssh "$ip" bash -s -- "$mp" "$label" <<'REMOTE'
set -euo pipefail
mp="$1"; label="$2"
if mountpoint -q "$mp"; then echo "$mp already mounted"; df -h "$mp"; exit 0; fi
if dev=$(blkid -L "$label" 2>/dev/null) && [ -n "$dev" ]; then
  mkdir -p "$mp"
  grep -q "LABEL=$label" /etc/fstab || echo "LABEL=$label $mp ext4 defaults,noatime 0 2" >> /etc/fstab
  mount "$mp"; df -h "$mp"; exit 0
fi
dev=""
for d in $(lsblk -dn -o NAME,TYPE | awk '$2=="disk"{print $1}'); do
  if [ "$(lsblk -n "/dev/$d" | wc -l)" = 1 ] && [ -z "$(lsblk -dn -o FSTYPE "/dev/$d")" ]; then dev="/dev/$d"; break; fi
done
[ -n "$dev" ] || { lsblk; echo "no blank disk found for $mp" >&2; exit 1; }
mkfs.ext4 -q -L "$label" "$dev"
mkdir -p "$mp"
grep -q "LABEL=$label" /etc/fstab || echo "LABEL=$label $mp ext4 defaults,noatime 0 2" >> /etc/fstab
mount "$mp"
df -h "$mp"
REMOTE
}

version() { (cd "$ROOT" && git describe --tags --always --dirty 2>/dev/null || echo dev); }

cmd_build() {
  log "cross-compiling kissmirror and loadgen for linux/amd64"
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build \
    -ldflags "-X github.com/jonhicks/kissmirror/internal/buildinfo.Version=$(version)" \
    -o "$OUT/kissmirror-linux-amd64" ./cmd/kissmirror)
  (cd "$ROOT" && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$OUT/loadgen-linux-amd64" ./test/bench/loadgen)
  ls -la "$OUT/kissmirror-linux-amd64" "$OUT/loadgen-linux-amd64"
}

cmd_up() {
  load_env
  local key="${TF_VAR_ssh_public_key_path:-$HOME/.ssh/id_ed25519.pub}"
  [ -f "$key" ] || die "no SSH public key at $key (set TF_VAR_ssh_public_key_path)"
  tf_init
  if [ "${YES:-0}" = 1 ]; then tf apply -input=false -auto-approve; else tf apply -input=false; fi
  {
    echo "SERVER_IP=$(tf output -raw server_ip)"
    echo "CLIENT_IP=$(tf output -raw client_ip)"
    echo "MIRROR_URL=$(tf output -raw mirror_url)"
    echo "SERVER_TYPE=$(tf output -json instance_types | python3 -c 'import sys,json; print(json.load(sys.stdin)["server"])')"
    echo "CLIENT_TYPE=$(tf output -json instance_types | python3 -c 'import sys,json; print(json.load(sys.stdin)["client"])')"
  } > "$OUT/hosts.env"
  cat "$OUT/hosts.env"
}

# server_config <leg>: the configuration the server runs with. The bench repo's
# upstream is the load generator's seed tree on the client, with a ttl of a
# year: the seed server is gone by the time the measurement starts, and a
# revalidation in the middle of a run would measure the upstream. builtin_repos
# stays on, so the default pypi repo is configured too — the bench instance is
# the instance users would run, not a stripped one.
#
# SCENARIO=oci: the bench repo is an oci repo whose upstream is the load
# generator's registry, and the default OCI repo in place of the built-in
# docker repo, so that the clients pull /v2/warm/... as dockerd's
# registry-mirrors does.
server_config() {
  local leg="$1" listen tls=""
  if [ "$leg" = https ]; then
    listen="0.0.0.0:$HTTPS_PORT"
    tls=$'tls:\n  cert: "/etc/kissmirror/tls.crt"\n  key: "/etc/kissmirror/tls.key"'
  else
    listen="0.0.0.0:$HTTP_PORT"
  fi
  cat <<CFG
# Generated by bench/scaleway/run.sh ($leg leg). Do not edit on the instance:
# the next provision overwrites it.
listen: "$listen"
data: "/var/lib/kissmirror"
admin_listen: "127.0.0.1:8081"
dashboard: true
shutdown_drain: 0s
log: { level: info, format: json }
$tls
CFG
  if [ "$SCENARIO" = oci ]; then
    cat <<CFG
oci: { default_repo: bench }
repos:
  bench:
    format: oci
    upstreams:
      - name: seed
        url: "http://$CLIENT_IP:$SEED_PORT"
        ttl: 8760h
CFG
    return
  fi
  cat <<CFG
repos:
  bench:
    format: raw
    upstreams:
      - name: seed
        url: "http://$CLIENT_IP:$SEED_PORT/"
        ttl: 8760h
CFG
}

cmd_provision() {
  hosts
  [ -x "$OUT/kissmirror-linux-amd64" ] || cmd_build

  log "server $SERVER_IP: waiting for ssh and cloud-init"
  wait_ssh "$SERVER_IP"; wait_cloud_init "$SERVER_IP"
  mount_volume "$SERVER_IP" /var/lib/kissmirror kissmirrordata

  log "server: installing the binary, the configurations and a self-signed certificate"
  rscp "$OUT/kissmirror-linux-amd64" "root@$SERVER_IP:/usr/local/bin/kissmirror.new"
  server_config http  | rssh "$SERVER_IP" "cat > /etc/kissmirror/http.yaml"
  server_config https | rssh "$SERVER_IP" "cat > /etc/kissmirror/https.yaml"
  rssh "$SERVER_IP" bash -s -- "$SERVER_IP" <<'REMOTE'
set -euo pipefail
ip="$1"
mv /usr/local/bin/kissmirror.new /usr/local/bin/kissmirror && chmod 755 /usr/local/bin/kissmirror
chown -R kissmirror:kissmirror /var/lib/kissmirror
# A self-signed ECDSA certificate for the TLS leg. P-256 keeps the handshake
# cheap, so that what the HTTPS figure shows is the cost of encrypting the
# bytes (AES-GCM in user space, HA design §8) and not of the key exchange.
if [ ! -s /etc/kissmirror/tls.crt ]; then
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 \
    -subj "/CN=$ip" -addext "subjectAltName=IP:$ip" \
    -keyout /etc/kissmirror/tls.key -out /etc/kissmirror/tls.crt >/dev/null 2>&1
fi
chown kissmirror:kissmirror /etc/kissmirror/tls.key /etc/kissmirror/tls.crt
chmod 600 /etc/kissmirror/tls.key
cp /etc/kissmirror/http.yaml /etc/kissmirror/kissmirror.yaml
systemctl daemon-reload
systemctl enable --now kissmirror
kissmirror version || true
REMOTE
  wait_health http
  log "server: healthy on port $HTTP_PORT"

  log "client $CLIENT_IP: waiting for ssh and cloud-init"
  wait_ssh "$CLIENT_IP"; wait_cloud_init "$CLIENT_IP"
  rscp "$OUT/loadgen-linux-amd64" "root@$CLIENT_IP:/usr/local/bin/loadgen"
  # `| head` would leave the pipeline on a SIGPIPE under `set -o pipefail`, so
  # the check is an exit status, not a few lines of usage.
  rssh "$CLIENT_IP" 'chmod 755 /usr/local/bin/loadgen; mkdir -p /root/bench; loadgen help >/dev/null && echo "loadgen installed"'
  if [ "$SCENARIO" = oci ]; then
    log "provisioned: mirror http://$SERVER_IP:$HTTP_PORT (oci repo bench, the default), registry will be served on $CLIENT_IP:$SEED_PORT"
  else
    log "provisioned: mirror http://$SERVER_IP:$HTTP_PORT/bench/, seed tree will be served on $CLIENT_IP:$SEED_PORT"
  fi
}

# leg_url <leg>: the mirror's base URL for a leg, as the client reaches it.
leg_url() {
  if [ "$1" = https ]; then echo "https://$SERVER_IP:$HTTPS_PORT"; else echo "http://$SERVER_IP:$HTTP_PORT"; fi
}

# local_url <leg>: the same listener as seen from the server itself, which is
# how /_metrics and /_health are read without going through the public port.
local_url() {
  if [ "$1" = https ]; then echo "https://127.0.0.1:$HTTPS_PORT"; else echo "http://127.0.0.1:$HTTP_PORT"; fi
}

wait_health() { # wait_health <leg>
  local leg="$1" url
  url="$(local_url "$leg")/_health"
  for _ in $(seq 1 60); do
    if rssh "$SERVER_IP" "curl -fsSk '$url' >/dev/null 2>&1"; then return 0; fi
    sleep 1
  done
  die "the server's $url never answered 200"
}

# switch_leg <leg>: point the service at that leg's configuration and wait for
# it. The store is the same directory, so the cache the seed filled survives the
# restart and the TLS leg measures the same hits as the plain one.
switch_leg() {
  local leg="$1"
  log "server: switching to the $leg listener"
  rssh "$SERVER_IP" "cp /etc/kissmirror/$leg.yaml /etc/kissmirror/kissmirror.yaml && systemctl restart kissmirror"
  wait_health "$leg"
}

cmd_seed() {
  hosts
  if [ "$SCENARIO" = oci ]; then
    seed_oci
    return
  fi
  log "client: generating $SMALL x $SMALL_SIZE and $LARGE x $LARGE_SIZE, then filling the mirror's cache"
  rssh "$CLIENT_IP" bash -s -- "$SEED_PORT" "$SERVER_IP" "$HTTP_PORT" "$SMALL" "$SMALL_SIZE" "$LARGE" "$LARGE_SIZE" "$SEED" "$CONCURRENCY" <<'REMOTE'
set -euo pipefail
cd /root/bench
loadgen seed \
  --tree /root/bench/tree \
  --listen ":$1" \
  --mirror "http://$2:$3/bench/" \
  --small "$4" --small-size "$5" --large "$6" --large-size "$7" \
  --seed "$8" --concurrency "$9" \
  --out /root/bench/seed.json
df -h /
REMOTE
  log "seeded"
}

# seed_oci: SCENARIO=oci's seed. The profile is read from the client's
# /root/bench when it is there and from the copy built into loadgen otherwise,
# so a PROFILE of the repository (profiles/oci.json) needs no copying.
seed_oci() {
  log "client: generating $COPIES cop(ies) of $PROFILE, then pulling every image through the mirror"
  rssh "$CLIENT_IP" bash -s -- "$SEED_PORT" "$SERVER_IP" "$HTTP_PORT" "$PROFILE" "$COPIES" "$SEED" "$CONCURRENCY" <<'REMOTE'
set -euo pipefail
cd /root/bench
loadgen seed --format oci \
  --tree /root/bench/tree \
  --listen ":$1" \
  --mirror "http://$2:$3" \
  --profile "$4" --copies "$5" \
  --seed "$6" --concurrency "$7" \
  --out /root/bench/seed.json
df -h /
REMOTE
  log "seeded"
}

# capture_start <leg>: sar (network) and iostat (the store's volume) on the
# server for the whole leg, so that a figure that fell short can be read
# against the link and the disk.
capture_start() {
  local leg="$1"
  rssh "$SERVER_IP" "nohup sar -n DEV 5 > /root/sar-$leg.log 2>&1 & echo \$! > /root/sar.pid; nohup iostat -dxm 10 > /root/iostat-$leg.log 2>&1 & echo \$! > /root/iostat.pid" >/dev/null
}

capture_stop() { # capture_stop <dir> <leg>
  local dir="$1" leg="$2"
  # Single quotes on purpose: the pid files are read on the instance.
  # shellcheck disable=SC2016
  rssh "$SERVER_IP" 'kill "$(cat /root/sar.pid)" 2>/dev/null || true; kill "$(cat /root/iostat.pid)" 2>/dev/null || true' || true
  rscp "root@$SERVER_IP:/root/sar-$leg.log" "$dir/sar-$leg.log" 2>/dev/null || true
  rscp "root@$SERVER_IP:/root/iostat-$leg.log" "$dir/iostat-$leg.log" 2>/dev/null || true
}

snapshot_metrics() { # snapshot_metrics <dir> <leg> <before|after>
  local dir="$1" leg="$2" when="$3" url
  url="$(local_url "$leg")/_metrics"
  rssh "$SERVER_IP" "curl -sSk '$url'" > "$dir/metrics-$leg-$when.prom" || true
}

# capture_status <dir>: /status from the admin listener. It is a live snapshot —
# downloads in flight, breaker state, the last upstream error — so it is read
# while the process that served the last leg is still running. Taken after the
# restart back to HTTP it would describe a process that has served nothing,
# losing exactly the upstream evidence it is there for.
capture_status() {
  rssh "$SERVER_IP" 'curl -sS http://127.0.0.1:8081/status 2>/dev/null || true' > "$1/status-after.json" || true
}

# leg <dir> <leg>: one measurement. The load generator scrapes /_metrics itself
# around the run and puts the deltas in its JSON; the .prom files captured here
# are the whole documents, which is what the store and upstream figures of the
# report come from.
leg() {
  local dir="$1" name="$2" insecure="" url
  url="$(leg_url "$name")/bench/"
  if [ "$SCENARIO" = oci ]; then url="$(leg_url "$name")"; fi
  if [ "$name" = https ]; then insecure="--insecure"; fi
  snapshot_metrics "$dir" "$name" before
  capture_start "$name"
  # A failing loadgen (or a broken ssh) ends the script under `set -e` and
  # `pipefail`, and sar and iostat would then keep running on the server for
  # the rest of the day. The trap stops them whatever happens; the normal path
  # clears it and stops them itself.
  # shellcheck disable=SC2064  # expanded now on purpose: the trap names this leg
  trap "capture_stop '$dir' '$name'" EXIT
  if [ "$SCENARIO" = oci ]; then
    log "leg $name: $CLIENTS clients, $DURATION, warm image pulls against $url"
    # shellcheck disable=SC2086
    # The results file is removed first, so that a run that fails before it
    # writes one never leaves the previous run's to be copied.
    rssh "$CLIENT_IP" "cd /root/bench && rm -f /root/bench/results-$name.json && loadgen run --format oci --tree /root/bench/tree --mirror '$url' \
      --clients $CLIENTS --duration $DURATION --label $name $insecure \
      --out /root/bench/results-$name.json" | tee "$dir/$name.log"
  else
    log "leg $name: $CLIENTS clients, $DURATION, mix $MIX (by client) against $url"
    # shellcheck disable=SC2086
    rssh "$CLIENT_IP" "cd /root/bench && loadgen run --tree /root/bench/tree --mirror '$url' \
      --clients $CLIENTS --duration $DURATION --mix '$MIX' --label $name $insecure \
      --out /root/bench/results-$name.json" | tee "$dir/$name.log"
  fi
  trap - EXIT
  capture_stop "$dir" "$name"
  snapshot_metrics "$dir" "$name" after
  rscp "root@$CLIENT_IP:/root/bench/results-$name.json" "$dir/results-$name.json"
}

# cold_leg <dir>: SCENARIO=oci's cold phase, on the plain HTTP listener. The
# client serves the registry for as long as the storm lasts. A deduplication
# failure (a blob fetched from the registry twice) or a failed client makes
# loadgen exit 1; that is a result, not a broken run, so it is recorded, the
# warm legs still run, and `bench` fails after the report instead of before it.
COLD_FAILED=0
cold_leg() {
  local dir="$1" url
  url="$(leg_url http)"
  snapshot_metrics "$dir" cold before
  capture_start cold
  # shellcheck disable=SC2064  # expanded now on purpose, as in leg
  trap "capture_stop '$dir' cold" EXIT
  local round=""
  if [ -n "$ROUND" ]; then round="--round $ROUND"; fi
  log "cold: round ${ROUND:-next of the tree}, $COLD_CLIENTS clients, $COLD_SHAPE, against $url"
  # The results file is removed first: the copy below tolerates its absence,
  # and a cold phase that failed before writing it must not leave the last
  # run's figures to be reported as this one's.
  # shellcheck disable=SC2086
  if ! rssh "$CLIENT_IP" "cd /root/bench && rm -f /root/bench/results-cold.json && loadgen cold --tree /root/bench/tree --listen ':$SEED_PORT' \
    --mirror '$url' --profile '$PROFILE' --seed $SEED $round --clients $COLD_CLIENTS \
    --shape $COLD_SHAPE --label http --out /root/bench/results-cold.json" | tee "$dir/cold.log"; then
    COLD_FAILED=1
    log "cold: loadgen reported a failure (see $dir/cold.log); the warm legs run anyway"
  fi
  trap - EXIT
  capture_stop "$dir" cold
  snapshot_metrics "$dir" cold after
  rscp "root@$CLIENT_IP:/root/bench/results-cold.json" "$dir/results-cold.json" 2>/dev/null || true
}

cmd_bench() {
  hosts
  local ts dir
  ts=$(date +%Y%m%d-%H%M%S); dir="$OUT/run-$ts"; mkdir -p "$dir"
  log "run directory $dir"
  rscp "root@$CLIENT_IP:/root/bench/seed.json" "$dir/seed.json" 2>/dev/null || die "no seed on the client: run '$0 seed' first"
  {
    # version and date are what `report` files a record under, so they are the
    # run's own and not the tree's on the day somebody re-renders it.
    echo "version=$(version)"
    echo "date=$(date +%Y-%m-%d)"
    echo "server_type=${SERVER_TYPE:-unknown}"
    echo "client_type=${CLIENT_TYPE:-unknown}"
    echo "server_cores=$(rssh "$SERVER_IP" nproc)"
    echo "server_kernel=$(rssh "$SERVER_IP" uname -r)"
    echo "kissmirror_version=$(rssh "$SERVER_IP" 'kissmirror version 2>/dev/null | head -1' || true)"
    echo "clients=$CLIENTS"
    echo "duration=$DURATION"
    if [ "$SCENARIO" = oci ]; then
      echo "scenario=oci"
      echo "profile=$PROFILE"
      echo "copies=$COPIES"
      echo "round=${ROUND:-next}"
      echo "cold_clients=$COLD_CLIENTS"
      echo "cold_shape=$COLD_SHAPE"
    else
      echo "mix=$MIX"
      echo "small=$SMALL"
      echo "small_size=$SMALL_SIZE"
      echo "large=$LARGE"
      echo "large_size=$LARGE_SIZE"
    fi
    echo "https=$HTTPS"
  } > "$dir/run.env"

  # The service is on the HTTP listener after provision; a re-run of `bench`
  # may find it on the TLS one, so the leg is always switched explicitly.
  switch_leg http
  if [ "$SCENARIO" = oci ]; then cold_leg "$dir"; fi
  leg "$dir" http
  if [ "$HTTPS" != 0 ]; then
    switch_leg https
    leg "$dir" https
    capture_status "$dir" # before the restart below, while the TLS leg's process is up
    switch_leg http
  else
    log "HTTPS=0: the TLS leg is skipped (spec §13.2 item 10 wants it measured and published)"
    capture_status "$dir"
  fi

  log "captured into $dir"
  cmd_report "$dir"
  if [ "$COLD_FAILED" = 1 ]; then die "the cold phase failed: see the report's cold section and $dir/cold.log"; fi
}

# run_meta <dir> <version|date>: one line of the run's own run.env. A standalone
# re-render (`run.sh report out/run-<ts>`) must file an old run under the release
# it was measured on, not under whatever the tree is on the day it is re-rendered
# (bench/results/README.md: a re-render reproduces the same file). A run.env
# written before this existed is filled in here, so the next re-render agrees.
run_meta() {
  local dir="$1" key="$2" value=""
  if [ -f "$dir/run.env" ]; then
    value=$(awk -F= -v k="$key" '$1 == k { sub(/^[^=]*=/, ""); print; exit }' "$dir/run.env")
  fi
  if [ -z "$value" ]; then
    case "$key" in
      version) value=$(version) ;;
      date) value=$(date +%Y-%m-%d) ;;
    esac
    if [ -f "$dir/run.env" ]; then echo "$key=$value" >> "$dir/run.env"; fi
  fi
  printf '%s' "$value"
}

# run_scenario <dir>: the scenario a run measured, from its run.env; a run.env
# without the line is raw (every run before the oci scenario). Read only, unlike
# run_meta: a raw run's run.env is never touched.
run_scenario() {
  local value=""
  if [ -f "$1/run.env" ]; then
    value=$(awk -F= '$1 == "scenario" { sub(/^[^=]*=/, ""); print; exit }' "$1/run.env")
  fi
  printf '%s' "${value:-raw}"
}

cmd_report() {
  local dir="${1:-}"
  if [ -z "$dir" ]; then dir=$(find "$OUT" -maxdepth 1 -type d -name 'run-*' | sort | tail -1); fi
  [ -d "$dir" ] || die "no run directory"
  python3 "$HERE/report.py" "$dir" > "$dir/results.md"
  log "report: $dir/results.md"
  cat "$dir/results.md"
  if [ "$RECORD" = 1 ]; then
    local base record n=2
    base="$ROOT/bench/results/$(run_meta "$dir" version)-$(run_meta "$dir" date)"
    # An oci record is a figure of another kind: its own name, so that it is
    # never read against the raw record of the same release.
    if [ "$(run_scenario "$dir")" = oci ]; then base="$base-oci"; fi
    mkdir -p "$ROOT/bench/results"
    # Two runs on the same commit on the same day — an HTTPS=0 smoke run and
    # then the real one, which is the first day — must not replace each other
    # silently, so the second is -2, the third -3, and the name is printed.
    record="$base.md"
    while [ -e "$record" ]; do record="$base-$n.md"; n=$((n + 1)); done
    cp "$dir/results.md" "$record"
    log "recorded as $record (spec §13.1: the figure is recorded per release)"
  fi
}

cmd_all() {
  # `all` destroys nothing, so every non-zero exit from `up` onwards has to say
  # the machines are there. die() warns itself; this covers what `set -e`
  # aborts (a failing ssh, scp, terraform or loadgen).
  trap warn_running ERR
  cmd_build; cmd_up; cmd_provision; cmd_seed; cmd_bench
  trap - ERR
}

cmd_down() {
  load_env
  tf_init
  if [ "${YES:-0}" = 1 ]; then tf destroy -input=false -auto-approve; else tf destroy -input=false; fi
  rm -f "$OUT/hosts.env" "$OUT/known_hosts"
}

case "${1:-}" in
  build) cmd_build ;;
  up) cmd_up ;;
  provision) cmd_provision ;;
  seed) cmd_seed ;;
  bench) cmd_bench ;;
  report) cmd_report "${2:-}" ;;
  down) cmd_down ;;
  all) cmd_all ;;
  *) sed -n '2,44p' "$0"; exit 2 ;;
esac
```

- [ ] **Step 2: Run the checks and see them pass**

Run: `bash -n bench/scaleway/run.sh && bash -n test/bench/local.sh && python3 -m py_compile bench/scaleway/report.py`
Expected: no output.

Run: `make bench BENCH_DURATION=5s` and `make bench SCENARIO=oci BENCH_DURATION=5s`
Expected: both exit 0 (nothing local changed; this guards against a stray edit).

- [ ] **Step 3: Commit**

```bash
git add bench/results/README.md bench/scaleway/README.md bench/scaleway/report.py bench/scaleway/run.sh
git commit -F - <<'EOF'
feat(bench): the cloud bench takes SCENARIO=oci: the server's bench repo becomes an oci repo and the default OCI repo, the client seeds the images of profiles/oci.json, bench pull-storms the next cold round on the HTTP listener (a failure is recorded, the legs still run, and bench fails after the report; stale results are removed before each phase) and measures warm pulls on each leg with oci's own defaults (50 clients, 600 s); report.py renders the oci run (a summary by pull-equivalents/s, pulls/s and blob throughput, the cold section with fetches per blob, manifest and blob rows, each image and the warnings per leg) and files it as bench/results/<version>-<date>-oci.md; raw's configuration, run.env and report are byte-identical

Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>
EOF
```


---

## After the last task

- `go test -race -count=1 -tags bench ./test/bench/...` and `make vet` pass on the branch.
- The first `SCENARIO=oci make bench-cloud` is the cloud path's real test (Review Focus, first line); it bills two POP2-HC-48C-96G machines for about an hour and is started by the user, not by the executor.
