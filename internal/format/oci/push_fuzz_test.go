package oci

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The fuzz targets of the push parsers (Plan S ruling S23). Each checks,
// besides its invariants, that the work an input costs is bounded by the
// input: what it allocates is at most a constant and a small multiple of
// its size (Plan Q's lesson: a METADATA of 1 KB once cost 3.6 GiB).

// allocatedBy is what fn allocates, in bytes. The fuzz engine runs one
// input at a time in each worker, so the count is fn's, but for the
// runtime's own few kilobytes, which the constants of the bounds cover.
func allocatedBy(fn func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// goManifest is a manifest as a client written in Go decodes it (docker,
// containerd, BuildKit, oras, crane, helm, cosign all do): encoding/json,
// member names matched in any case, the last of two taken.
type goManifest struct {
	SchemaVersion int
	MediaType     string
	ArtifactType  string
	Config        *goDescriptor
	Layers        []goDescriptor
	Manifests     []goDescriptor
	Subject       *goDescriptor
	Annotations   map[string]string
}

type goDescriptor struct {
	MediaType string
	Digest    string
	Size      int64
	URLs      []string
}

func descriptorDigests(ds []Descriptor) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, d.Digest)
	}
	return out
}

func goDigests(ds []goDescriptor) []string {
	out := []string{}
	for _, d := range ds {
		out = append(out, d.Digest)
	}
	return out
}

// FuzzOCIManifest holds ParseManifest to ruling S8 over any body and
// Content-Type: it refuses with an *Error of MANIFEST_INVALID or
// DIGEST_INVALID, or accepts a manifest within every bound, whose
// references are the ones a Go client reads from the same bytes, so that
// what the server checks is what a client pulls.
func FuzzOCIManifest(f *testing.F) {
	for _, c := range capturedManifests(f) {
		f.Add(c.body, c.contentType)
	}
	for _, c := range conformanceManifests(f) {
		f.Add([]byte(c[0]), c[1])
	}
	f.Add([]byte(image(desc(layerType, mHexB, 1, `,"Layers":[]`), "")), "")
	f.Add([]byte(image(desc(layerType, mHexB, 1, `,"data":"e30="`), `,"subject":`+desc(MediaTypeImageManifest, mHexC, 1, ""))), "")
	f.Add([]byte(`{"schemaVersion":2,"mediaType":"`+MediaTypeImageIndex+`","manifests":[`+desc(layerType, mHexA, 1, `,"platform":{"os":"linux"}`)+`]}`), "")
	f.Add([]byte(`{"schemaVersion":1}`), "application/vnd.docker.distribution.manifest.v1+prettyjws")
	f.Add([]byte(`{"layers":[],"LAYERS":[],"layerſ":[]}`), MediaTypeImageManifest)
	f.Fuzz(func(t *testing.T, body []byte, contentType string) {
		var m *Manifest
		var err error
		a := allocatedBy(func() { m, err = ParseManifest(body, contentType) })
		if a > 1<<20+16*uint64(len(body)) {
			t.Fatalf("%d bytes allocated for a body of %d", a, len(body))
		}
		if err != nil {
			var e *Error
			if !errors.As(err, &e) || (e.Code != CodeManifestInvalid && e.Code != CodeDigestInvalid) ||
				(e.StatusCode() != 400 && e.StatusCode() != 413) {
				t.Fatalf("%v is not a refusal of ruling S8", err)
			}
			return
		}
		sum := sha256.Sum256(body)
		if !IsManifestMediaType(m.MediaType) || m.Digest != "sha256:"+hex.EncodeToString(sum[:]) || m.Size != int64(len(body)) {
			t.Fatalf("accepted %q %s %d", m.MediaType, m.Digest, m.Size)
		}
		all := slices.Concat(m.Layers, m.Manifests)
		if m.Config != nil {
			all = append(all, *m.Config)
		}
		if m.Subject != nil {
			all = append(all, *m.Subject)
		}
		if len(all) > MaxDescriptors {
			t.Fatalf("%d descriptors", len(all))
		}
		for _, d := range all {
			if hx, err := ParseDigest(d.Digest); err != nil || hx != d.Hex() || d.Size < 0 ||
				!mediaTypeRE.MatchString(d.MediaType) || nonDistributable(d.MediaType) {
				t.Fatalf("accepted the descriptor %+v", d)
			}
		}
		n := 0
		for k, v := range m.Annotations {
			n += len(k) + len(v)
		}
		if n > MaxAnnotations {
			t.Fatalf("%d bytes of annotations", n)
		}
		if m.IsIndex() != (m.Config == nil) || (m.IsIndex() && len(m.Layers) > 0) || (!m.IsIndex() && len(m.Manifests) > 0) {
			t.Fatalf("an index with a config, or an image with entries: %+v", m)
		}
		// A Go client reads the same references.
		var g goManifest
		if err := json.Unmarshal(body, &g); err != nil {
			t.Fatalf("accepted what encoding/json refuses: %v", err)
		}
		if g.SchemaVersion != 2 || (g.MediaType != "" && g.MediaType != m.MediaType) ||
			g.ArtifactType != m.ArtifactType || !maps.Equal(g.Annotations, m.Annotations) ||
			!slices.Equal(goDigests(g.Layers), descriptorDigests(m.Layers)) ||
			!slices.Equal(goDigests(g.Manifests), descriptorDigests(m.Manifests)) ||
			(g.Config == nil) != (m.Config == nil) || (g.Config != nil && g.Config.Digest != m.Config.Digest) ||
			(g.Subject == nil) != (m.Subject == nil) || (g.Subject != nil && g.Subject.Digest != m.Subject.Digest) {
			t.Fatalf("a Go client reads another manifest:\n%+v\n%+v", g, m)
		}
		for _, d := range slices.Concat(g.Layers, g.Manifests) {
			if len(d.URLs) > 0 {
				t.Fatalf("accepted urls %q", d.URLs)
			}
		}
		// The same body is read the same way twice.
		again, err := ParseManifest(body, contentType)
		if err != nil || again.Digest != m.Digest || !slices.Equal(descriptorDigests(again.Blobs()), descriptorDigests(m.Blobs())) {
			t.Fatalf("read again: %v", err)
		}
	})
}

// FuzzContentRange holds ParseContentRange to its grammar: it accepts
// "<start>-<end>" of decimal digits with start at most end and a length
// that fits an int64, and refuses anything else with a 416.
func FuzzContentRange(f *testing.F) {
	for _, s := range []string{"0-0", "0-99", "100-199", "bytes 0-99", "5-4", "0-9223372036854775806",
		"0-9223372036854775807", "-1-5", "+1-5", "", "-", "0-", "00-01", "1-2-3", " 0-1", "0-1\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var r ContentRange
		var err error
		if a := allocatedBy(func() { r, err = ParseContentRange(s) }); a > 64<<10 {
			t.Fatalf("%d bytes allocated for %q", a, s)
		}
		if err != nil {
			var e *Error
			if !errors.As(err, &e) || e.StatusCode() != 416 || e.Code != CodeBlobUploadInvalid {
				t.Fatalf("%q: %v", s, err)
			}
			return
		}
		a, b, ok := strings.Cut(s, "-")
		if !ok || len(s) > maxContentRange || strings.Trim(a+b, "0123456789") != "" {
			t.Fatalf("accepted %q", s)
		}
		if r.Start < 0 || r.Start > r.End || r.Len() < 1 {
			t.Fatalf("%q: %+v, length %d", s, r, r.Len())
		}
		again, err := ParseContentRange(strconv.FormatInt(r.Start, 10) + "-" + strconv.FormatInt(r.End, 10))
		if err != nil || again != r {
			t.Fatalf("%q does not read back: %+v %v", s, again, err)
		}
		// The Range a session answers after this chunk, when it began at 0,
		// is the chunk's.
		if r.Start == 0 && UploadRange(r.End+1) != "0-"+strconv.FormatInt(r.End, 10) {
			t.Fatalf("UploadRange(%d) = %q", r.End+1, UploadRange(r.End+1))
		}
	})
}
