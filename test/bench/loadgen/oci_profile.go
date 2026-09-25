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
