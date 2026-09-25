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
