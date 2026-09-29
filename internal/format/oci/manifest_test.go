package oci

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// capturedManifest is one manifest a real client pushed to registry:2 (see
// testdata/manifests/SOURCES.tsv: the file, the Content-Type it was pushed
// and served with, the image and reference).
type capturedManifest struct {
	file, contentType, source string
	body                      []byte
}

func capturedManifests(tb testing.TB) []capturedManifest {
	tb.Helper()
	f, err := os.Open(filepath.Join("testdata", "manifests", "SOURCES.tsv"))
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	var out []capturedManifest
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), "\t")
		if len(parts) != 3 {
			tb.Fatalf("SOURCES.tsv: %q", sc.Text())
		}
		body, err := os.ReadFile(filepath.Join("testdata", "manifests", parts[0]))
		if err != nil {
			tb.Fatal(err)
		}
		out = append(out, capturedManifest{parts[0], parts[1], parts[2], body})
	}
	if len(out) < 20 {
		tb.Fatalf("%d captured manifests", len(out))
	}
	return out
}

func mustParse(t *testing.T, body []byte, contentType string) *Manifest {
	t.Helper()
	m, err := ParseManifest(body, contentType)
	if err != nil {
		t.Fatalf("ParseManifest: %v\n%s", err, body)
	}
	return m
}

func digests(ds []Descriptor) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Digest)
	}
	return out
}

// Every manifest the clients of the survey push parses, with the Content-Type
// they sent (ruling S8): docker (Docker v2), buildx (OCI index with
// attestations, Docker manifest list, the registry cache in both forms),
// oras (artifactType, subject, the image-spec 1.0 form, the referrers
// fallback index), cosign (the Sigstore bundle referrer and the legacy
// .sig), helm (no mediaType in the body) and crane.
func TestParseManifestCaptured(t *testing.T) {
	for _, c := range capturedManifests(t) {
		m, err := ParseManifest(c.body, c.contentType)
		if err != nil {
			t.Errorf("%s (%s): %v", c.file, c.source, err)
			continue
		}
		sum := sha256.Sum256(c.body)
		if m.MediaType != c.contentType || m.Digest != "sha256:"+hex.EncodeToString(sum[:]) || m.Size != int64(len(c.body)) {
			t.Errorf("%s: %s %s %d", c.file, m.MediaType, m.Digest, m.Size)
		}
		if m.IsIndex() != (m.Config == nil) {
			t.Errorf("%s: an index with a config, or a manifest without", c.file)
		}
		// Without the Content-Type, the body's mediaType says; only helm
		// writes none.
		m2, err := ParseManifest(c.body, "")
		if strings.HasPrefix(c.file, "charts-") {
			wantCode(t, c.file+" without a Content-Type", err, CodeManifestInvalid, 400)
		} else if err != nil || m2.MediaType != m.MediaType {
			t.Errorf("%s without a Content-Type: %v", c.file, err)
		}
	}
}

func readCaptured(t *testing.T, file string) (*Manifest, capturedManifest) {
	t.Helper()
	for _, c := range capturedManifests(t) {
		if c.file == file {
			return mustParse(t, c.body, c.contentType), c
		}
	}
	t.Fatalf("no %s", file)
	return nil, capturedManifest{}
}

func TestParseManifestCapturedContents(t *testing.T) {
	t.Run("buildx multi-platform index with attestations", func(t *testing.T) {
		m, _ := readCaptured(t, "multi-app-1.json")
		var platforms []string
		for _, d := range m.Children() {
			platforms = append(platforms, d.Platform)
		}
		if !slices.Equal(platforms, []string{"linux/amd64", "linux/arm64", "", ""}) || len(m.Blobs()) != 0 {
			t.Errorf("platforms %q, blobs %v", platforms, m.Blobs())
		}
	})
	t.Run("docker manifest list", func(t *testing.T) {
		m, _ := readCaptured(t, "bx-dockerlist-1.json")
		if !m.IsIndex() || len(m.Children()) != 2 || m.Children()[1].Platform != "linux/arm/v7" {
			t.Errorf("%+v", m.Children())
		}
	})
	t.Run("docker v2 manifest", func(t *testing.T) {
		m, _ := readCaptured(t, "bx-docker-1.json")
		if m.IsIndex() || m.Config == nil || len(m.Layers) == 0 || len(m.Blobs()) != len(m.Layers)+1 {
			t.Errorf("%+v", m)
		}
	})
	t.Run("buildkit registry cache, image-manifest=false: an index of blobs", func(t *testing.T) {
		m, _ := readCaptured(t, "cache-app-idx.json")
		blobs := m.Blobs()
		if !m.IsIndex() || len(m.Children()) != 0 || len(blobs) != 4 ||
			blobs[3].MediaType != "application/vnd.buildkit.cacheconfig.v0" {
			t.Errorf("children %v, blobs %+v", m.Children(), blobs)
		}
	})
	t.Run("buildkit registry cache, image-manifest=true", func(t *testing.T) {
		m, _ := readCaptured(t, "cache-app-max.json")
		if m.Config.MediaType != "application/vnd.buildkit.cacheconfig.v0" || m.ReferrerArtifactType() != m.Config.MediaType {
			t.Errorf("%+v", m.Config)
		}
	})
	t.Run("oras attach: artifactType, subject, config data", func(t *testing.T) {
		m, _ := readCaptured(t, "multi-app-sha256-aed4a-child0.json")
		if m.ArtifactType != "application/spdx+json" || m.ReferrerArtifactType() != "application/spdx+json" ||
			m.Subject == nil || m.Subject.Digest != "sha256:aed4a4bd4a96afb25651402b6947a2305763d62b52767b7b862d3631d8417186" ||
			m.Annotations["created-by"] != "ksb" {
			t.Errorf("%+v", m)
		}
	})
	t.Run("oras referrers fallback index", func(t *testing.T) {
		m, _ := readCaptured(t, "multi-app-sha256-aed4a.json")
		if !m.IsIndex() || len(m.Children()) != 1 || m.Subject != nil {
			t.Errorf("%+v", m)
		}
	})
	t.Run("oras image-spec 1.0: the config's media type is the artifact type", func(t *testing.T) {
		m, _ := readCaptured(t, "art-legacy-v1.json")
		if m.ArtifactType != "" || m.ReferrerArtifactType() != "application/vnd.example.legacy" {
			t.Errorf("%+v", m)
		}
	})
	t.Run("cosign sigstore bundle", func(t *testing.T) {
		m, _ := readCaptured(t, "bx-app-sha256-4ee05-child0.json")
		if m.ReferrerArtifactType() != "application/vnd.dev.sigstore.bundle.v0.3+json" || m.Subject == nil ||
			m.Config.ArtifactType != "application/vnd.dev.sigstore.bundle.v0.3+json" {
			t.Errorf("%+v", m)
		}
	})
	t.Run("helm: no mediaType in the body", func(t *testing.T) {
		m, c := readCaptured(t, "charts-mychart-0-1-0.json")
		if strings.Contains(string(c.body), `"mediaType":"application/vnd.oci`) || m.MediaType != MediaTypeImageManifest ||
			m.ReferrerArtifactType() != "application/vnd.cncf.helm.config.v1+json" || len(m.Annotations) != 4 {
			t.Errorf("%+v", m)
		}
	})
}

// Digests of the tests' descriptors.
var (
	mHexA = strings.Repeat("a", 64)
	mHexB = strings.Repeat("b", 64)
	mHexC = strings.Repeat("c", 64)
)

// desc is a descriptor's JSON; extra is appended inside it.
func desc(mediaType, hex string, size int, extra string) string {
	return fmt.Sprintf(`{"mediaType":%q,"digest":"sha256:%s","size":%d%s}`, mediaType, hex, size, extra)
}

// image is an OCI image manifest's JSON; extra is appended inside it.
func image(layers string, extra string) string {
	return `{"schemaVersion":2,"mediaType":"` + MediaTypeImageManifest + `","config":` +
		desc("application/vnd.oci.image.config.v1+json", mHexA, 2, "") + `,"layers":[` + layers + `]` + extra + `}`
}

const layerType = "application/vnd.oci.image.layer.v1.tar+gzip"

func TestParseManifestMediaType(t *testing.T) {
	noType := `{"schemaVersion":2,"config":` + desc("x/y", mHexA, 1, "") + `,"layers":[]}`
	for _, c := range []struct {
		name, body, contentType, want string
	}{
		{"body and header", image("", ""), MediaTypeImageManifest, MediaTypeImageManifest},
		{"the header's parameters are left out", image("", ""), MediaTypeImageManifest + "; charset=utf-8", MediaTypeImageManifest},
		{"the header's case", image("", ""), strings.ToUpper(MediaTypeImageManifest), MediaTypeImageManifest},
		{"the body alone", image("", ""), "", MediaTypeImageManifest},
		{"the header alone (helm)", noType, MediaTypeImageManifest, MediaTypeImageManifest},
		{"the header alone, docker", noType, MediaTypeDockerManifest, MediaTypeDockerManifest},
		{"an empty mediaType is none", strings.Replace(noType, `{`, `{"mediaType":"",`, 1), MediaTypeImageManifest, MediaTypeImageManifest},
		{"a null mediaType is none", strings.Replace(noType, `{`, `{"mediaType":null,`, 1), MediaTypeImageManifest, MediaTypeImageManifest},
	} {
		if m := mustParse(t, []byte(c.body), c.contentType); m.MediaType != c.want {
			t.Errorf("%s: %q, want %q", c.name, m.MediaType, c.want)
		}
	}
	index := `{"schemaVersion":2,"mediaType":"` + MediaTypeImageIndex + `","manifests":[]}`
	for _, c := range []struct{ name, body, contentType string }{
		{"neither", noType, ""},
		{"body and header differ", image("", ""), MediaTypeImageIndex},
		{"body in another case", strings.Replace(image("", ""), "vnd.oci", "VND.oci", 1), ""},
		{"an index sent as a manifest", index, MediaTypeImageManifest},
		{"an unknown type", strings.Replace(noType, "{", `{"mediaType":"application/json",`, 1), "application/json"},
		{"the withdrawn artifact manifest", noType, "application/vnd.oci.artifact.manifest.v1+json"},
		{"schema 1 by header", noType, "application/vnd.docker.distribution.manifest.v1+prettyjws"},
		{"schema 1 by header, json", `{}`, "application/vnd.docker.distribution.manifest.v1+json"},
		{"schema 1 by body", `{"schemaVersion":1,"mediaType":"application/vnd.docker.distribution.manifest.v1+json"}`, ""},
		{"schema 1 by version", strings.Replace(noType, `"schemaVersion":2`, `"schemaVersion":1`, 1), MediaTypeDockerManifest},
		{"no schemaVersion", strings.Replace(noType, `"schemaVersion":2,`, ``, 1), MediaTypeImageManifest},
		{"schemaVersion 3", strings.Replace(noType, `"schemaVersion":2`, `"schemaVersion":3`, 1), MediaTypeImageManifest},
		{"schemaVersion 2.0", strings.Replace(noType, `"schemaVersion":2`, `"schemaVersion":2.0`, 1), MediaTypeImageManifest},
		{"schemaVersion \"2\"", strings.Replace(noType, `"schemaVersion":2`, `"schemaVersion":"2"`, 1), MediaTypeImageManifest},
		{"a bad Content-Type", image("", ""), "application/"},
		{"a mediaType that is a number", strings.Replace(noType, "{", `{"mediaType":1,`, 1), MediaTypeImageManifest},
	} {
		_, err := ParseManifest([]byte(c.body), c.contentType)
		wantCode(t, c.name, err, CodeManifestInvalid, 400)
	}
	_, err := ParseManifest([]byte(noType), "application/vnd.docker.distribution.manifest.v1+prettyjws")
	if err == nil || !strings.Contains(err.Error(), "schema 1") {
		t.Errorf("schema 1: %v", err)
	}
}

// An image manifest is not an index and an index is not an image manifest,
// whatever a client that guesses from the members would read.
func TestParseManifestKinds(t *testing.T) {
	entry := desc(MediaTypeImageManifest, mHexB, 10, `,"platform":{"os":"linux","architecture":"amd64"}`)
	index := func(extra string) string {
		return `{"schemaVersion":2,"mediaType":"` + MediaTypeImageIndex + `","manifests":[` + entry + `]` + extra + `}`
	}
	m := mustParse(t, []byte(index("")), MediaTypeImageIndex)
	if !m.IsIndex() || len(m.Children()) != 1 || m.Children()[0].Platform != "linux/amd64" {
		t.Errorf("%+v", m)
	}
	mustParse(t, []byte(index(`,"config":null,"layers":null`)), "")
	mustParse(t, []byte(`{"schemaVersion":2,"mediaType":"`+MediaTypeImageIndex+`"}`), "") // an empty index
	for name, body := range map[string]string{
		"an index with a config":         index(`,"config":` + desc("x/y", mHexA, 1, "")),
		"an index with layers":           index(`,"layers":[]`),
		"an image manifest with entries": image("", `,"manifests":[]`),
		"an image manifest, no config":   `{"schemaVersion":2,"mediaType":"` + MediaTypeImageManifest + `","layers":[]}`,
		"a config that is null":          strings.Replace(image("", ""), `"config":`+desc("application/vnd.oci.image.config.v1+json", mHexA, 2, ""), `"config":null`, 1),
		"a config that is an array":      `{"schemaVersion":2,"mediaType":"` + MediaTypeImageManifest + `","config":[]}`,
		"layers that is an object":       `{"schemaVersion":2,"mediaType":"` + MediaTypeImageManifest + `","config":` + desc("x/y", mHexA, 1, "") + `,"layers":{}}`,
		"not an object":                  `[]`,
		"a string":                       `"x"`,
		"not JSON":                       `{"schemaVersion":2,`,
		"two documents":                  image("", "") + image("", ""),
		"invalid UTF-8":                  image("", `,"annotations":{"a":"`+"\xff"+`"}`),
	} {
		_, err := ParseManifest([]byte(body), "")
		wantCode(t, name, err, CodeManifestInvalid, 400)
	}
}

func TestParseManifestDescriptors(t *testing.T) {
	ok := func(name, layers string) *Manifest {
		t.Helper()
		m, err := ParseManifest([]byte(image(layers, "")), "")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return &Manifest{}
		}
		return m
	}
	m := ok("two layers and a repeat", desc(layerType, mHexB, 5, "")+","+desc(layerType, mHexC, 0, "")+","+desc(layerType, mHexB, 5, ""))
	if got := digests(m.Blobs()); !slices.Equal(got, []string{"sha256:" + mHexA, "sha256:" + mHexB, "sha256:" + mHexC}) {
		t.Errorf("blobs %v", got)
	}
	if len(m.Layers) != 3 || m.Layers[1].Size != 0 || m.Layers[0].Hex() != mHexB {
		t.Errorf("layers %+v", m.Layers)
	}
	m = ok("no size is 0 (docker's empty blob)", `{"mediaType":"`+layerType+`","digest":"sha256:`+mHexB+`"}`)
	if len(m.Layers) != 1 || m.Layers[0].Size != 0 {
		t.Errorf("%+v", m.Layers)
	}
	ok("empty urls", desc(layerType, mHexB, 1, `,"urls":[]`))
	ok("null urls", desc(layerType, mHexB, 1, `,"urls":null`))
	ok("descriptor annotations", desc(layerType, mHexB, 1, `,"annotations":{"a":"b","a":"c","":""}`))
	ok("unknown members", desc(layerType, mHexB, 1, `,"x":{"y":[1,2,{"z":null}]},"sizes":1,"digestx":"no"`))
	ok("an escaped member name is the member", `{"mediaType":"`+layerType+`","digest":"sha256:`+mHexB+`"}`)
	ok("a media type with + and .", desc("application/vnd.cncf.helm.chart.content.v1.tar+gzip", mHexB, 1, ""))
	ok("the largest size", `{"mediaType":"`+layerType+`","digest":"sha256:`+mHexB+`","size":9223372036854775807}`)
	ok("a platform with every member", desc(layerType, mHexB, 1,
		`,"platform":{"os":"windows","architecture":"amd64","os.version":"10.0.1","os.features":["win32k"],"variant":"","features":[]}`))
	ok("an artifactType", desc(layerType, mHexB, 1, `,"artifactType":"application/vnd.example+json"`))

	for _, c := range []struct {
		name, layer string
		code        ErrorCode
	}{
		{"no digest", `{"mediaType":"` + layerType + `","size":1}`, CodeManifestInvalid},
		{"no mediaType", `{"digest":"sha256:` + mHexB + `","size":1}`, CodeManifestInvalid},
		{"an empty mediaType", desc("", mHexB, 1, ""), CodeManifestInvalid},
		{"a mediaType with parameters", desc(layerType+";p=1", mHexB, 1, ""), CodeManifestInvalid},
		{"a mediaType with a space", desc("a /b", mHexB, 1, ""), CodeManifestInvalid},
		{"a sha512 digest", `{"mediaType":"` + layerType + `","digest":"sha512:` + mHexB + mHexB + `"}`, CodeDigestInvalid},
		{"an upper-case digest", `{"mediaType":"` + layerType + `","digest":"sha256:` + strings.ToUpper(mHexB) + `"}`, CodeDigestInvalid},
		{"an upper-case algorithm", `{"mediaType":"` + layerType + `","digest":"SHA256:` + mHexB + `"}`, CodeDigestInvalid},
		{"a short digest", `{"mediaType":"` + layerType + `","digest":"sha256:` + mHexB[1:] + `"}`, CodeDigestInvalid},
		{"a digest that is a number", `{"mediaType":"` + layerType + `","digest":1}`, CodeManifestInvalid},
		{"a negative size", desc(layerType, mHexB, -1, ""), CodeManifestInvalid},
		{"a size with a fraction", strings.Replace(desc(layerType, mHexB, 1, ""), `"size":1`, `"size":1.5`, 1), CodeManifestInvalid},
		{"a size with an exponent", strings.Replace(desc(layerType, mHexB, 1, ""), `"size":1`, `"size":1e3`, 1), CodeManifestInvalid},
		{"a size past int64", strings.Replace(desc(layerType, mHexB, 1, ""), `"size":1`, `"size":9223372036854775808`, 1), CodeManifestInvalid},
		{"a size that is a string", strings.Replace(desc(layerType, mHexB, 1, ""), `"size":1`, `"size":"1"`, 1), CodeManifestInvalid},
		{"urls", desc(layerType, mHexB, 1, `,"urls":["https://example.com/x"]`), CodeManifestInvalid},
		{"urls that are not an array", desc(layerType, mHexB, 1, `,"urls":"https://example.com/x"`), CodeManifestInvalid},
		{"an OCI nondistributable layer", desc("application/vnd.oci.image.layer.nondistributable.v1.tar+gzip", mHexB, 1, ""), CodeManifestInvalid},
		{"a Docker foreign layer", desc("application/vnd.docker.image.rootfs.foreign.diff.tar.gzip", mHexB, 1, ""), CodeManifestInvalid},
		{"an annotation that is not a string", desc(layerType, mHexB, 1, `,"annotations":{"a":1}`), CodeManifestInvalid},
		{"annotations that are an array", desc(layerType, mHexB, 1, `,"annotations":[]`), CodeManifestInvalid},
		{"an artifactType that is no media type", desc(layerType, mHexB, 1, `,"artifactType":"x"`), CodeManifestInvalid},
		{"a platform that is a string", desc(layerType, mHexB, 1, `,"platform":"linux/amd64"`), CodeManifestInvalid},
		{"a platform os that is a number", desc(layerType, mHexB, 1, `,"platform":{"os":1}`), CodeManifestInvalid},
		{"features that are numbers", desc(layerType, mHexB, 1, `,"platform":{"features":[1]}`), CodeManifestInvalid},
		{"a descriptor that is a string", `"sha256:` + mHexB + `"`, CodeManifestInvalid},
		{"digest twice", desc(layerType, mHexB, 1, `,"digest":"sha256:`+mHexC+`"`), CodeManifestInvalid},
		{"digest twice, once escaped", desc(layerType, mHexB, 1, `,"digest":"sha256:`+mHexC+`"`), CodeManifestInvalid},
		{"a digest spelled Digest", desc(layerType, mHexB, 1, `,"Digest":"sha256:`+mHexC+`"`), CodeManifestInvalid},
		{"size spelled with a long s", desc(layerType, mHexB, 1, `,"\u017fize":1`), CodeManifestInvalid},
		{"size spelled SIZE", desc(layerType, mHexB, 1, `,"SIZE":1`), CodeManifestInvalid},
		{"urls spelled URLS", desc(layerType, mHexB, 1, `,"URLS":["https://example.com/x"]`), CodeManifestInvalid},
	} {
		_, err := ParseManifest([]byte(image(c.layer, "")), "")
		wantCode(t, c.name, err, c.code, 400)
	}
}

// Go's decoders match a member name in any case, Unicode's simple folds
// included ("ſ" is "s", "K" is "k"): each such spelling of a known member
// is refused, so that no client reads a list the server did not check.
func TestParseManifestRespelledMembers(t *testing.T) {
	base := image(desc(layerType, mHexB, 1, ""), "")
	for _, spelling := range []string{`"Layers"`, `"LAYERS"`, `"layerſ"`, `"CONFIG"`, `"Subject"`, `"MANIFESTS"`, `"schemaversion"`, `"Annotations"`, `"MediaType"`, `"artifacttype"`} {
		body := base[:len(base)-1] + `,` + spelling + `:null}`
		_, err := ParseManifest([]byte(body), "")
		wantCode(t, spelling, err, CodeManifestInvalid, 400)
	}
	for _, twice := range []string{`"layers":[]`, `"config":null`, `"schemaVersion":2`, `"subject":null`, `"annotations":{}`} {
		body := base[:len(base)-1] + `,` + twice + `,` + twice + `}`
		_, err := ParseManifest([]byte(body), "")
		wantCode(t, twice+" twice", err, CodeManifestInvalid, 400)
	}
}

func TestParseManifestSubject(t *testing.T) {
	subject := `,"subject":` + desc(MediaTypeImageManifest, mHexC, 100, "")
	m := mustParse(t, []byte(image("", subject+`,"artifactType":"application/vnd.example.sig"`)), "")
	if m.Subject == nil || m.Subject.Digest != "sha256:"+mHexC || m.ReferrerArtifactType() != "application/vnd.example.sig" {
		t.Errorf("%+v", m)
	}
	// The subject is not a blob of the manifest.
	if slices.Contains(digests(m.Blobs()), "sha256:"+mHexC) {
		t.Error("the subject is listed as a blob")
	}
	idx := mustParse(t, []byte(`{"schemaVersion":2,"mediaType":"`+MediaTypeImageIndex+`","manifests":[]`+subject+`}`), "")
	if idx.Subject == nil || idx.ReferrerArtifactType() != "" {
		t.Errorf("%+v", idx)
	}
	for name, s := range map[string]string{
		"a sha512 subject":    `,"subject":{"mediaType":"` + MediaTypeImageManifest + `","digest":"sha512:` + mHexC + mHexC + `","size":1}`,
		"a subject string":    `,"subject":"sha256:` + mHexC + `"`,
		"a subject with urls": `,"subject":` + desc(MediaTypeImageManifest, mHexC, 1, `,"urls":["x"]`),
	} {
		_, err := ParseManifest([]byte(image("", s)), "")
		var e *Error
		if !errors.As(err, &e) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestParseManifestIndexEntries(t *testing.T) {
	entries := strings.Join([]string{
		desc(MediaTypeImageManifest, mHexA, 1, `,"platform":{"os":"Linux","architecture":"ARM","variant":"v7"}`),
		desc(MediaTypeDockerManifest, mHexB, 1, `,"platform":{"os":"unknown","architecture":"unknown"}`),
		desc(MediaTypeImageIndex, mHexC, 1, ""),
		desc(layerType, mHexB, 1, ""),
		desc(MediaTypeImageManifest, mHexA, 1, ""),
		desc("application/vnd.oci.artifact.manifest.v1+json", mHexC, 1, ""),
	}, ",")
	m := mustParse(t, []byte(`{"schemaVersion":2,"manifests":[`+entries+`]}`), MediaTypeImageIndex)
	if got := digests(m.Children()); !slices.Equal(got, []string{"sha256:" + mHexA, "sha256:" + mHexB, "sha256:" + mHexC}) {
		t.Errorf("children %v", got)
	}
	if got := digests(m.Blobs()); !slices.Equal(got, []string{"sha256:" + mHexB, "sha256:" + mHexC}) {
		t.Errorf("blobs %v", got)
	}
	if m.Manifests[0].Platform != "linux/arm/v7" || m.Manifests[1].Platform != "" || len(m.Manifests) != 6 {
		t.Errorf("%+v", m.Manifests)
	}
	_, err := ParseManifest([]byte(`{"schemaVersion":2,"manifests":[`+desc("application/vnd.oci.image.layer.nondistributable.v1.tar", mHexA, 1, "")+`]}`), MediaTypeImageIndex)
	wantCode(t, "a nondistributable entry", err, CodeManifestInvalid, 400)
}

func TestParseManifestData(t *testing.T) {
	content := []byte("{}")
	sum := sha256.Sum256(content)
	h := hex.EncodeToString(sum[:])
	data := base64.StdEncoding.EncodeToString(content)
	mustParse(t, []byte(image(desc(layerType, h, 2, `,"data":"`+data+`"`), "")), "")
	mustParse(t, []byte(image(desc(layerType, h, 2, `,"data":null`), "")), "")
	for name, layer := range map[string]string{
		"data of another digest":  desc(layerType, mHexB, 2, `,"data":"`+data+`"`),
		"data of another size":    desc(layerType, h, 3, `,"data":"`+data+`"`),
		"data that is not base64": desc(layerType, h, 2, `,"data":"e30"`),
		"url-safe base64":         desc(layerType, h, 2, `,"data":"e30_"`),
		"data that is a number":   desc(layerType, h, 2, `,"data":1`),
	} {
		_, err := ParseManifest([]byte(image(layer, "")), "")
		wantCode(t, name, err, CodeManifestInvalid, 400)
	}
}

func TestParseManifestAnnotations(t *testing.T) {
	m := mustParse(t, []byte(image("", `,"annotations":{"a":"1","bé":"é","":""}`)), "")
	if len(m.Annotations) != 3 || m.Annotations["bé"] != "é" || m.Annotations[""] != "" {
		t.Errorf("%q", m.Annotations)
	}
	if m := mustParse(t, []byte(image("", `,"annotations":{}`)), ""); m.Annotations != nil {
		t.Errorf("%q", m.Annotations)
	}
	// MaxAnnotations bytes of keys and values, decoded, are kept; one more is
	// refused.
	fill := func(n int) string { return `,"annotations":{"k":"` + strings.Repeat("v", n-1) + `"}` }
	if m := mustParse(t, []byte(image("", fill(MaxAnnotations))), ""); len(m.Annotations["k"]) != MaxAnnotations-1 {
		t.Error("the bound is not kept")
	}
	escaped := `,"annotations":{"k":"` + strings.Repeat(`é`, (MaxAnnotations-1)/2) + `"}` // 2 bytes each, decoded
	mustParse(t, []byte(image("", escaped)), "")
	for name, a := range map[string]string{
		"one byte too many":         fill(MaxAnnotations + 1),
		"a key twice":               `,"annotations":{"a":"1","a":"2"}`,
		"a key twice, once escaped": `,"annotations":{"a":"1","a":"1"}`,
		"a value that is null":      `,"annotations":{"a":null}`,
		"a value that is an object": `,"annotations":{"a":{}}`,
		"many small keys": func() string {
			var s []string
			for i := range 5000 {
				s = append(s, fmt.Sprintf(`"%d":"x"`, i))
			}
			return `,"annotations":{` + strings.Join(s, ",") + `}`
		}(),
	} {
		_, err := ParseManifest([]byte(image("", a)), "")
		wantCode(t, name, err, CodeManifestInvalid, 400)
	}
}

// The bounds of ruling S8: the body's size, the descriptors, the depth.
func TestParseManifestBounds(t *testing.T) {
	// A body of exactly MaxManifest bytes is read; one byte more is a 413.
	pad := func(n int) []byte {
		b := []byte(image("", ""))
		return append(b, []byte(strings.Repeat(" ", n-len(b)))...)
	}
	mustParse(t, pad(MaxManifest), "")
	_, err := ParseManifest(pad(MaxManifest+1), "")
	wantCode(t, "MaxManifest+1", err, CodeManifestInvalid, 413)

	layers := func(n int) string {
		var s []string
		for range n {
			s = append(s, desc(layerType, mHexB, 1, ""))
		}
		return strings.Join(s, ",")
	}
	// The config and 9,999 layers are MaxDescriptors; one more is refused.
	if m := mustParse(t, []byte(image(layers(MaxDescriptors-1), "")), ""); len(m.Layers) != MaxDescriptors-1 {
		t.Error(len(m.Layers))
	}
	_, err = ParseManifest([]byte(image(layers(MaxDescriptors), "")), "")
	wantCode(t, "MaxDescriptors+1", err, CodeManifestInvalid, 400)
	_, err = ParseManifest([]byte(image(layers(MaxDescriptors-1), `,"subject":`+desc(MediaTypeImageManifest, mHexC, 1, ""))), "")
	wantCode(t, "MaxDescriptors+1 with the subject", err, CodeManifestInvalid, 400)
	// An array of MaxDescriptors+1 elements anywhere, even skipped, is
	// refused before anything is decoded.
	_, err = ParseManifest([]byte(image("", `,"x":[`+strings.Repeat("0,", MaxDescriptors)+`0]`)), "")
	wantCode(t, "a long unknown array", err, CodeManifestInvalid, 400)
	mustParse(t, []byte(image("", `,"x":[`+strings.Repeat("0,", MaxDescriptors-1)+`0]`)), "")

	nest := func(n int) string { return strings.Repeat(`[`, n) + strings.Repeat(`]`, n) }
	// The manifest object is depth 1: MaxManifestDepth-1 arrays in it reach
	// the bound.
	mustParse(t, []byte(image("", `,"x":`+nest(MaxManifestDepth-1))), "")
	_, err = ParseManifest([]byte(image("", `,"x":`+nest(MaxManifestDepth))), "")
	wantCode(t, "too deep", err, CodeManifestInvalid, 400)
	// The conformance suite's large manifest: 3.9 MB, within MaxManifest,
	// of annotations the record could not keep (proposed ruling S24).
	var large []string
	for i := range 390 {
		large = append(large, fmt.Sprintf(`"large-annotation-%d":"%s"`, i, strings.Repeat("A", 10000)))
	}
	body := []byte(image("", `,"annotations":{`+strings.Join(large, ",")+`}`))
	_, err = ParseManifest(body, "")
	wantCode(t, "the conformance suite's large manifest", err, CodeManifestInvalid, 400)
	if len(body) > MaxManifest || len(body) < 3900000 {
		t.Errorf("the large manifest is %d bytes", len(body))
	}
	// Brackets inside strings are not nesting.
	mustParse(t, []byte(image("", `,"x":"`+strings.Repeat(`[{`, 100)+`"`)), "")
}

// What a refused body costs is bounded, whatever its shape: a body of
// MaxManifest bytes of the smallest descriptors is refused by its shape,
// and one that is all accepted descriptors allocates a small multiple of
// its size (Plan Q's lesson: bound work, not only bytes).
func TestParseManifestMemory(t *testing.T) {
	alloc := func(body []byte) uint64 {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		ParseManifest(body, MediaTypeImageManifest)
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	tiny := []byte(`{"schemaVersion":2,"config":{},"layers":[` + strings.Repeat(`{},`, MaxManifest/3-100) + `{}]}`)
	if a := alloc(tiny); a > 1<<20 {
		t.Errorf("a body of tiny descriptors allocated %d KiB", a>>10)
	}
	// Descriptors with a large unknown member each: skipped, not held.
	big := `,"x":"` + strings.Repeat("y", 300) + `","y":{"z":[` + strings.Repeat(`"w",`, 30) + `""]}`
	var s []string
	for range 3000 {
		s = append(s, desc(layerType, mHexB, 1, big))
	}
	body := []byte(image(strings.Join(s, ","), ""))
	if len(body) > MaxManifest {
		t.Fatal(len(body))
	}
	if a := alloc(body); a > 4*uint64(len(body)) {
		t.Errorf("%d KiB allocated for a body of %d KiB", a>>10, len(body)>>10)
	}
	// A descriptor of many unknown members: each name is compared with the
	// known ones, nothing is held.
	keys := strings.Repeat(`"abcdefghijklmnopqrstuvwxyz0123456789":0,`, MaxManifest/45)
	body = []byte(image(`{`+keys+`"mediaType":"`+layerType+`","digest":"sha256:`+mHexB+`"}`, ""))
	if a := alloc(body); a > 1<<20 {
		t.Errorf("%d KiB allocated for a body of many keys", a>>10)
	}
}

// conformanceManifests are the manifests the OCI distribution-spec
// conformance suites push (v1.1.1 and main at 9727462, captured on their
// way to registry:2): file -> body, Content-Type. The large-manifest data
// set (390 annotations of 10,000 bytes, 3.9 MB) is left out of testdata;
// TestParseManifestBounds holds its refusal.
func conformanceManifests(tb testing.TB) map[string][2]string {
	tb.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "conformance", "*.json"))
	if err != nil || len(files) < 40 {
		tb.Fatalf("%d conformance manifests: %v", len(files), err)
	}
	out := map[string][2]string{}
	for _, f := range files {
		body, err1 := os.ReadFile(f)
		ct, err2 := os.ReadFile(strings.TrimSuffix(f, ".json") + ".ct")
		if err1 != nil || err2 != nil {
			tb.Fatal(err1, err2)
		}
		out[filepath.Base(f)] = [2]string{string(body), string(ct)}
	}
	return out
}

// Every manifest of the conformance suites parses but those rulings S1 and
// S8 refuse: main's sha512 data sets and its non-distributable layers.
func TestParseManifestConformance(t *testing.T) {
	refused := map[string]ErrorCode{
		"9360e1d7852982b5.json": CodeDigestInvalid,   // a sha512 config
		"ce3d7cac2efe6a6b.json": CodeDigestInvalid,   // a sha512 config
		"f39d7e9095562fd5.json": CodeDigestInvalid,   // an index of sha512 manifests
		"c8417bca37fe96ba.json": CodeManifestInvalid, // non-distributable layers
	}
	kinds := map[bool]int{}
	for file, c := range conformanceManifests(t) {
		m, err := ParseManifest([]byte(c[0]), c[1])
		if code, ok := refused[file]; ok {
			wantCode(t, file, err, code, 400)
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		kinds[m.IsIndex()]++
	}
	if kinds[true] < 3 || kinds[false] < 20 {
		t.Errorf("%d indexes, %d image manifests", kinds[true], kinds[false])
	}
}
