package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// The images the registry fixture serves (OCI spec §10): generated, small and
// deterministic per family, so that rows running at the same time never share
// a blob and a digest a row learns is the same on every run.
//
// A family is an image set: <family>/app, an index for linux/amd64 and
// linux/arm64 whose platform manifests each have a config and three layers,
// layer 1 identical on both platforms; <family>/base, whose layer 1 is app's
// layer 1, which is the dedup across images of §8; the one-segment <family>,
// app's own content under a name that Docker Hub would spell
// library/<family>; and docker/<family>, an image of Docker Hub's own docker/
// namespace (docker/dockerfile is one), whose first segment is the default
// repo's name. Its content is app's second version, so that a mirror that
// took "docker" for its repo and served <family> instead is caught.

// The media types of the two families a registry may speak. Docker Hub still
// serves most images with the Docker ones; the OCI ones are what every newer
// build tool writes. The matrix runs one registry of each.
const (
	MediaOCIIndex    = "application/vnd.oci.image.index.v1+json"
	MediaOCIManifest = "application/vnd.oci.image.manifest.v1+json"
	MediaOCIConfig   = "application/vnd.oci.image.config.v1+json"
	MediaOCILayer    = "application/vnd.oci.image.layer.v1.tar+gzip"

	MediaDockerList     = "application/vnd.docker.distribution.manifest.list.v2+json"
	MediaDockerManifest = "application/vnd.docker.distribution.manifest.v2+json"
	MediaDockerConfig   = "application/vnd.docker.container.image.v1+json"
	MediaDockerLayer    = "application/vnd.docker.image.rootfs.diff.tar.gzip"
)

// Platforms are the platforms every generated image carries, in index order.
// Both are there so that a pull works on whichever host runs the matrix, and
// so that the multi-platform rows have a platform the host does not run.
var Platforms = []string{"linux/amd64", "linux/arm64"}

// Content is one thing a registry serves by digest: a manifest, an index, a
// config or a layer.
type Content struct {
	Digest    string // sha256:<hex>
	MediaType string
	Bytes     []byte
}

// Hex is the digest without its algorithm, as the store names a blob.
func (c Content) Hex() string { return strings.TrimPrefix(c.Digest, "sha256:") }

// PlatformImage is one platform's manifest and the blobs it names.
type PlatformImage struct {
	Platform string // os/arch
	Manifest Content
	Config   Content
	Layers   []Content
}

// Blobs are the platform's config and layers, config first.
func (p *PlatformImage) Blobs() []Content { return append([]Content{p.Config}, p.Layers...) }

// Image is an index and its platforms.
type Image struct {
	Index     Content
	Platforms []*PlatformImage
}

// Platform returns the image of one platform, or nil.
func (im *Image) Platform(platform string) *PlatformImage {
	for _, p := range im.Platforms {
		if p.Platform == platform {
			return p
		}
	}
	return nil
}

// Blobs are every distinct blob of every platform, in index order.
func (im *Image) Blobs() []Content {
	var out []Content
	seen := map[string]bool{}
	for _, p := range im.Platforms {
		for _, b := range p.Blobs() {
			if !seen[b.Digest] {
				seen[b.Digest] = true
				out = append(out, b)
			}
		}
	}
	return out
}

// AppName and BaseName are the two two-segment images of a family, and
// DockerNamespaceName its image of Docker Hub's docker/ namespace.
func AppName(family string) string             { return family + "/app" }
func BaseName(family string) string            { return family + "/base" }
func DockerNamespaceName(family string) string { return "docker/" + family }

// mediaTypes is one family of media types.
type mediaTypes struct{ index, manifest, config, layer string }

func typesFor(docker bool) mediaTypes {
	if docker {
		return mediaTypes{MediaDockerList, MediaDockerManifest, MediaDockerConfig, MediaDockerLayer}
	}
	return mediaTypes{MediaOCIIndex, MediaOCIManifest, MediaOCIConfig, MediaOCILayer}
}

// layerSpec is what one layer holds: a text file saying what it is, and some
// incompressible bytes so that a body is long enough to be cut or held in
// the middle by the crash rows.
type layerSpec struct {
	family, label string
}

// variant is one version of an image: which layers each platform has.
type variant struct {
	image   string // "app", "base" or "single"
	version string // "1", "2": a moved tag points at another version
	layers  func(arch string) []layerSpec
}

func appVariant(family, version string) variant {
	return variant{image: "app", version: version, layers: func(arch string) []layerSpec {
		return []layerSpec{
			{family, "shared"},
			{family, "app-" + arch},
			{family, "app-" + arch + "-v" + version},
		}
	}}
}

// singleVariant is the one-segment image: app 1.0's layers under a config
// of its own, so that its config, platform manifests and index are its own
// digests. A daemon that pulled app first then holds none of them and must
// fetch each under the one-segment name, whatever it kept of app.
func singleVariant(family string) variant {
	v := appVariant(family, "1")
	v.image = "single"
	return v
}

func baseVariant(family string) variant {
	return variant{image: "base", version: "1", layers: func(arch string) []layerSpec {
		return []layerSpec{{family, "shared"}, {family, "base-" + arch}}
	}}
}

// buildImage makes an index and its platforms for one variant.
func buildImage(family string, v variant, mt mediaTypes) *Image {
	im := &Image{}
	type descriptor struct {
		MediaType string            `json:"mediaType"`
		Digest    string            `json:"digest"`
		Size      int               `json:"size"`
		Platform  map[string]string `json:"platform,omitempty"`
	}
	var entries []descriptor
	for _, platform := range Platforms {
		os, arch, _ := strings.Cut(platform, "/")
		p := &PlatformImage{Platform: platform}
		var diffIDs []string
		for _, spec := range v.layers(arch) {
			layer, diffID := buildLayer(spec)
			p.Layers = append(p.Layers, content(mt.layer, layer))
			diffIDs = append(diffIDs, diffID)
		}
		p.Config = content(mt.config, buildConfig(family, v, os, arch, diffIDs))
		layers := make([]descriptor, 0, len(p.Layers))
		for _, l := range p.Layers {
			layers = append(layers, descriptor{MediaType: l.MediaType, Digest: l.Digest, Size: len(l.Bytes)})
		}
		p.Manifest = content(mt.manifest, mustJSON(struct {
			SchemaVersion int          `json:"schemaVersion"`
			MediaType     string       `json:"mediaType"`
			Config        descriptor   `json:"config"`
			Layers        []descriptor `json:"layers"`
		}{2, mt.manifest, descriptor{MediaType: mt.config, Digest: p.Config.Digest, Size: len(p.Config.Bytes)}, layers}))
		im.Platforms = append(im.Platforms, p)
		entries = append(entries, descriptor{
			MediaType: mt.manifest, Digest: p.Manifest.Digest, Size: len(p.Manifest.Bytes),
			Platform: map[string]string{"os": os, "architecture": arch},
		})
	}
	im.Index = content(mt.index, mustJSON(struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Manifests     []descriptor `json:"manifests"`
	}{2, mt.index, entries}))
	return im
}

// buildConfig is a minimal image configuration: what dockerd, containerd and
// the builders read before they accept an image, and nothing more.
func buildConfig(family string, v variant, os, arch string, diffIDs []string) []byte {
	type history struct {
		Created   string `json:"created"`
		CreatedBy string `json:"created_by"`
	}
	hist := make([]history, 0, len(diffIDs))
	for i := range diffIDs {
		hist = append(hist, history{fixtureCreated, fmt.Sprintf("kissmirror fixture: layer %d", i+1)})
	}
	return mustJSON(struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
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
		History []history `json:"history"`
	}{
		Architecture: arch, OS: os, Created: fixtureCreated,
		Config: struct {
			Env    []string          `json:"Env"`
			Cmd    []string          `json:"Cmd"`
			Labels map[string]string `json:"Labels"`
		}{
			Env: []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
			Cmd: []string{"/km/" + family + "/shared.txt"},
			Labels: map[string]string{
				"org.kissmirror.fixture.family":  family,
				"org.kissmirror.fixture.image":   v.image,
				"org.kissmirror.fixture.version": v.version,
			},
		},
		RootFS: struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		}{"layers", diffIDs},
		History: hist,
	})
}

// fixtureCreated is the creation date of every image, the wheels' epoch: two
// runs produce the same bytes.
var fixtureCreated = wheelEpoch.Format("2006-01-02T15:04:05Z")

// layerNoise is how many incompressible bytes a layer carries. Enough that a
// held body is held in the middle of something, small enough that the matrix
// moves kilobytes.
const layerNoise = 16 << 10

// buildLayer makes a gzipped tar of a text file and some noise under
// km/<family>/, and returns it with its diff_id, the digest of the tar
// itself. Every header field that could vary between runs is fixed.
func buildLayer(s layerSpec) ([]byte, string) {
	var tarball bytes.Buffer
	tw := tar.NewWriter(&tarball)
	dir := func(name string) {
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o755, ModTime: wheelEpoch, Format: tar.FormatPAX})
	}
	file := func(name string, body []byte) {
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(body)),
			ModTime: wheelEpoch, Format: tar.FormatPAX})
		tw.Write(body)
	}
	dir("km/")
	dir("km/" + s.family + "/")
	file("km/"+s.family+"/"+s.label+".txt", []byte(fmt.Sprintf("KissMirror fixture layer %q of family %q\n", s.label, s.family)))
	file("km/"+s.family+"/"+s.label+".bin", noise(s.family+"/"+s.label, layerNoise))
	tw.Close()
	diff := sha256.Sum256(tarball.Bytes())

	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestSpeed)
	zw.ModTime = wheelEpoch
	zw.Write(tarball.Bytes())
	zw.Close()
	return gz.Bytes(), "sha256:" + hex.EncodeToString(diff[:])
}

// noise is n bytes that no compressor shrinks, the same for the same seed.
func noise(seed string, n int) []byte {
	out := make([]byte, 0, n+sha256.Size)
	block := sha256.Sum256([]byte(seed))
	for len(out) < n {
		out = append(out, block[:]...)
		block = sha256.Sum256(block[:])
	}
	return out[:n]
}

func content(mediaType string, b []byte) Content {
	sum := sha256.Sum256(b)
	return Content{Digest: "sha256:" + hex.EncodeToString(sum[:]), MediaType: mediaType, Bytes: b}
}

// mustJSON encodes a document whose shape is fixed here, so that an error
// can only be a programming mistake.
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("fixture: %v", err))
	}
	return b
}
