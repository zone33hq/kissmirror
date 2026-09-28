package hosted

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// ociRig is the rig with its repo "tools" a hosted oci repo.
func ociRig(t *testing.T, mods ...func(*config.Repo)) *rig {
	t.Helper()
	return newRig(t, append([]func(*config.Repo){func(r *config.Repo) { r.Format = config.FormatOCI }}, mods...)...)
}

const (
	imageManifest = "application/vnd.oci.image.manifest.v1+json"
	imageIndex    = "application/vnd.oci.image.index.v1+json"
	imageConfig   = "application/vnd.oci.image.config.v1+json"
	imageLayer    = "application/vnd.oci.image.layer.v1.tar+gzip"
)

// blob publishes a layer or config and returns its digest.
func (g *rig) blob(body string) string {
	g.t.Helper()
	d := "sha256:" + sum(body)
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: g.repo, Digest: d, Body: strings.NewReader(body), Length: int64(len(body)), Caller: ci}); err != nil && !errors.Is(err, ErrIdentical) {
		g.t.Fatalf("blob %q: %v", body, err)
	}
	return d
}

// image is a manifest of a config and layers, its bytes a document that
// says so, as the oci format would have parsed it.
func image(config string, layers ...string) OCIManifest {
	m := OCIManifest{MediaType: imageManifest, Config: OCIDescriptor{Digest: config, MediaType: imageConfig}}
	for _, l := range layers {
		m.Layers = append(m.Layers, OCIDescriptor{Digest: l, MediaType: imageLayer})
	}
	return m
}

// index is an image index of child manifests.
func imageIndexOf(children ...string) OCIManifest {
	m := OCIManifest{MediaType: imageIndex}
	for i, c := range children {
		m.Manifests = append(m.Manifests, OCIDescriptor{Digest: c, MediaType: imageManifest, Platform: fmt.Sprintf("linux/arch%d", i)})
	}
	return m
}

// body is a manifest's bytes: a document of what it names, so that two
// manifests that name the same things have the same digest.
func body(m OCIManifest) []byte {
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

func (g *rig) pushManifest(img, tag string, m OCIManifest) (OCIPublished, error) {
	g.t.Helper()
	return g.svc.PublishManifest(ctx, OCIManifestUpload{Repo: g.repo, Image: img, Tag: tag, Body: body(m), Manifest: m, Caller: ci})
}

func (g *rig) mustPush(img, tag string, m OCIManifest) string {
	g.t.Helper()
	p, err := g.pushManifest(img, tag, m)
	if err != nil {
		g.t.Fatalf("push %s:%s: %v", img, tag, err)
	}
	return p.Digest
}

// simpleImage pushes a config and a layer of its own, then the manifest.
func (g *rig) simpleImage(img, tag, seed string) string {
	g.t.Helper()
	return g.mustPush(img, tag, image(g.blob("config "+seed), g.blob("layer "+seed)))
}

func hexOf(digest string) string { return strings.TrimPrefix(digest, "sha256:") }

// ociTags are the tags of an image as the index has them, and checks that
// each record says the same.
func (g *rig) ociTags(img string) map[string]string {
	g.t.Helper()
	ps, err := g.svc.Pointers(ctx, "tools", img)
	if err != nil {
		g.t.Fatal(err)
	}
	out := map[string]string{}
	for _, p := range ps {
		out[p.Name] = p.Target
		got, err := g.svc.ResolveTag(ctx, g.repo, img, p.Name)
		if err != nil || got != p.Target {
			g.t.Fatalf("the record of %s:%s: %q %v", img, p.Name, got, err)
		}
	}
	return out
}

func (g *rig) calls(action string) []auditCall {
	var out []auditCall
	for _, c := range g.audit.recorded() {
		if c.action == action {
			out = append(out, c)
		}
	}
	return out
}

func (g *rig) manifestThere(img, digest string) bool {
	_, err := g.st.Stat(ctx, g.id(OCIManifestKey(img, hexOf(digest))))
	return err == nil
}

func (g *rig) blobThere(digest string) bool {
	_, err := g.st.Stat(ctx, g.id(OCIBlobKey(hexOf(digest))))
	return err == nil
}

// The names of hosted OCI (Plan S rulings S1, S9): the distribution
// grammar, not canonicalised, no image segment ending in .json, and none
// longer than a store key's segment (store.MaxSegment, 250 bytes), which
// each image segment is in its manifests' keys and its tags' records: a
// GET of a tag of an image with a 255-byte segment answered 500 (Plan S
// lane E, FuzzHostedOCIRequest).
func TestOCINames(t *testing.T) {
	for name, want := range map[string]bool{
		"a": true, "library/nginx": true, "a.b": true, "a_b": true, "a__b": true, "a---b": true, "a/b/c": true, "0x": true,
		"blobs/sha256/" + strings.Repeat("a", 64): true,
		"": false, "A": false, "a//b": false, "a/": false, "/a": false, "a..b": false, "a._b": false, "a___b": false, "-a": false,
		"a-": false, "_gc": false, "a.json": false, "x/b.json": false, "x/b.json/c": false, "a:b": false, "a@b": false,
		strings.Repeat("a", 256): false, strings.Repeat("a", 250): true, strings.Repeat("a", 251): false, strings.Repeat("a", 255): false,
		"b/" + strings.Repeat("a", 250): true, "b/" + strings.Repeat("a", 251): false, strings.Repeat("a/", 127) + "a": true,
		"a b": false, "a/-/b": false,
	} {
		if validOCIImage(name) != want {
			t.Errorf("image %q: valid %v, want %v", name, !want, want)
		}
	}
	for tag, want := range map[string]bool{
		"latest": true, "v1.2.3": true, "V1": true, "_x": true, "sha256-" + strings.Repeat("a", 64): true, strings.Repeat("a", 128): true,
		"": false, ".x": false, "-x": false, strings.Repeat("a", 129): false, "a/b": false, "a:b": false, "a+b": false, "a!": false,
	} {
		if validOCITag(tag) != want {
			t.Errorf("tag %q: valid %v, want %v", tag, !want, want)
		}
	}
	hex := strings.Repeat("ab", 32)
	if h, err := ParseOCIDigest("sha256:" + hex); err != nil || h != hex {
		t.Fatalf("digest: %q %v", h, err)
	}
	for _, d := range []string{"sha512:" + strings.Repeat("ab", 64), "SHA256:" + hex, "sha256:" + strings.ToUpper(hex), "sha256:" + hex[:62],
		hex, "", "sha256:", "sha256:" + hex + "0"} {
		if _, err := ParseOCIDigest(d); !errors.Is(err, ErrOCIDigest) || !errors.Is(err, ErrInvalid) {
			t.Errorf("digest %q: %v", d, err)
		}
	}
	if _, err := ParseOCIDigest("sha512:" + strings.Repeat("ab", 64)); err == nil || !strings.Contains(err.Error(), "only sha256 digests are supported") {
		t.Errorf("sha512: %v", err)
	}
	for unit, want := range map[string][3]string{
		"a/b:v1":                  {"a/b", "v1", ""},
		"a/b@sha256:" + hex:       {"a/b", "", hex},
		"a:b:c":                   {},
		"a@sha512:" + hex:         {},
		"A:v1":                    {},
		"a":                       {},
		"a:":                      {},
		"a/b.json:v1":             {},
		"cache/app:main-20260928": {"cache/app", "main-20260928", ""},
	} {
		image, tag, h, ok := SplitOCIUnit(unit)
		if got := [3]string{image, tag, h}; got != want || ok != (want[0] != "") {
			t.Errorf("unit %q: %q %v, want %q", unit, got, ok, want)
		}
	}
	oci := &config.Repo{Name: "apps", Type: config.TypeHosted, Format: config.FormatOCI}
	for key, want := range map[string]string{
		OCIManifestKey("a/b", hex): "a/b",
		OCIBlobKey(hex):            "_blobs/sha256/" + hex,
		"manifests/a/-/sha256/x":   "manifests/a/-/sha256/x",
		"other":                    "other",
	} {
		if got := PackageOf(oci, key); got != want {
			t.Errorf("PackageOf(%q) = %q, want %q", key, got, want)
		}
	}
	// A layer's lock is never an image's, which "blobs/sha256/<hex>" is.
	if PackageOf(oci, OCIBlobKey(hex)) == PackageOf(oci, OCIManifestKey("blobs/sha256/"+hex, hex)) {
		t.Fatal("a layer and an image share a lock")
	}
	if p, ok := packagePrefix(oci, "a/b"); !ok || p != "manifests/a/b/-/" {
		t.Fatalf("prefix %q %v", p, ok)
	}
}

// A layer is published under blobs/sha256/<hex>, its bytes checked against
// the digest the client named (Plan S ruling S1): other bytes are
// DIGEST_INVALID, audited, whether or not the digest is held; the same
// bytes again are identical. A session's staged file is committed as it is,
// or discarded.
func TestPublishBlob(t *testing.T) {
	g := ociRig(t)
	d := g.blob("layer one")
	m, err := g.st.Stat(ctx, g.id(OCIBlobKey(hexOf(d))))
	if err != nil || m.Kind != store.KindBlob || m.Record == nil || m.Record.Package != "_blobs/sha256/"+hexOf(d) || m.Record.Version != "" {
		t.Fatalf("stored %+v %v", m, err)
	}
	if _, err := os.Lstat(filepath.Join(g.st.Root(), "blobs", "sha256", hexOf(d))); err != nil {
		t.Fatalf("the bytes are not in the shared tree: %v", err)
	}
	up := func(digest, body string) error {
		_, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: g.repo, Digest: digest, Body: strings.NewReader(body), Length: int64(len(body)), Caller: ci})
		return err
	}
	if err := up(d, "layer one"); !errors.Is(err, ErrIdentical) {
		t.Fatalf("a re-push: %v", err)
	}
	g.audit.reset()
	for _, digest := range []string{d, "sha256:" + sum("something else")} {
		if err := up(digest, "other bytes"); !errors.Is(err, ErrOCIDigest) {
			t.Fatalf("other bytes under %s: %v", digest, err)
		}
	}
	if err := up("sha512:"+strings.Repeat("ab", 64), "x"); !errors.Is(err, ErrOCIDigest) {
		t.Fatalf("sha512: %v", err)
	}
	calls := g.calls(audit.ActionPublish)
	if len(calls) != 3 || calls[0].result != audit.ResultRefused || calls[2].result != audit.ResultRefused {
		t.Fatalf("refusals audited: %+v", calls)
	}

	// A session's file: committed as it is, owned by the call.
	stage := func(body string) *StagedFile {
		f, err := g.st.TempFile()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(body); err != nil {
			t.Fatal(err)
		}
		return &StagedFile{File: f, SHA256: sum(body), Size: int64(len(body))}
	}
	sd := "sha256:" + sum("chunked layer")
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: g.repo, Digest: sd, Staged: stage("chunked layer"), Caller: ci}); err != nil {
		t.Fatal(err)
	}
	if !g.blobThere(sd) || !g.tmpIsEmpty() {
		t.Fatalf("staged: there %v, tmp empty %v", g.blobThere(sd), g.tmpIsEmpty())
	}
	for _, digest := range []string{"sha256:" + sum("x"), "not a digest"} {
		if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: g.repo, Digest: digest, Staged: stage("y"), Caller: ci}); !errors.Is(err, ErrOCIDigest) {
			t.Fatalf("a staged file under %s: %v", digest, err)
		}
		if !g.tmpIsEmpty() {
			t.Fatal("a refused staged file was left in tmp/")
		}
	}
	g.repo.MaxUpload = 3
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: g.repo, Digest: "sha256:" + sum("four"), Staged: stage("four"), Caller: ci}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a staged file past max_upload: %v", err)
	}
	if !g.tmpIsEmpty() {
		t.Fatal("a staged file past max_upload was left in tmp/")
	}
}

// A manifest is stored under manifests/<image>/-/sha256/<hex> once every
// layer is the repo's and every child the image's (Plan S ruling S8), with
// a record whose summary names them (ruling S11); a tag pushed with it is
// set after it; the same bytes again are identical and still set their
// tag; a digest the bytes do not have is refused.
func TestPublishManifest(t *testing.T) {
	g := ociRig(t)
	cfg, layer := "sha256:"+sum("cfg"), "sha256:"+sum("lay")
	g.audit.reset()
	_, err := g.pushManifest("app", "v1", image(cfg, layer))
	var missing *OCIMissingError
	if !errors.As(err, &missing) || !errors.Is(err, ErrOCIBlobUnknown) || missing.Digest != layer {
		t.Fatalf("a manifest without its blobs: %v", err)
	}
	if c := g.calls(audit.ActionPublish); len(c) != 1 || c[0].result != audit.ResultRefused || c[0].key != OCIManifestKey("app", hexOf(sum2(image(cfg, layer)))) {
		t.Fatalf("audit %+v", c)
	}
	g.blob("cfg")
	// A layer another repo holds is no layer of this one (Plan S ruling
	// S8): the manifest would reach bytes its pushers may not read.
	other := &config.Repo{Name: "other", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 1 << 20}
	g.cfg.Repos = append(g.cfg.Repos, other)
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: other, Digest: layer, Body: strings.NewReader("lay"), Length: 3, Caller: ci}); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pushManifest("app", "v1", image(cfg, layer)); !errors.Is(err, ErrOCIBlobUnknown) {
		t.Fatalf("a layer of another repo: %v", err)
	}
	g.blob("lay")
	p, err := g.pushManifest("app", "v1", image(cfg, layer))
	if err != nil || p.Identical || p.Digest != "sha256:"+sum(string(body(image(cfg, layer)))) {
		t.Fatalf("push: %+v %v", p, err)
	}
	m, err := g.st.Stat(ctx, g.id(OCIManifestKey("app", hexOf(p.Digest))))
	if err != nil || m.Kind != store.KindManifest || m.ContentType != imageManifest || m.Record.Package != "app" || m.Record.Version != p.Digest {
		t.Fatalf("stored %+v %v", m, err)
	}
	var s ociSummary
	if err := json.Unmarshal(m.Record.Summary, &s); err != nil || s.MediaType != imageManifest || s.ArtifactType != imageConfig ||
		!reflect.DeepEqual(s.Blobs, []string{hexOf(cfg), hexOf(layer)}) || len(s.Children) != 0 {
		t.Fatalf("summary %s %v", m.Record.Summary, err)
	}
	wantTagsOCI(t, g.ociTags("app"), map[string]string{"v1": p.Digest})
	if c := g.calls(audit.ActionTagSet); len(c) != 1 || c[0].key != "app" || c[0].detail["new"] != p.Digest || c[0].result != audit.ResultOK {
		t.Fatalf("tag.set %+v", c)
	}

	// The same bytes again: identical, and a new tag is set all the same.
	p2, err := g.pushManifest("app", "v1.0", image(cfg, layer))
	if err != nil || !p2.Identical || p2.Digest != p.Digest {
		t.Fatalf("a re-push: %+v %v", p2, err)
	}
	wantTagsOCI(t, g.ociTags("app"), map[string]string{"v1": p.Digest, "v1.0": p.Digest})
	// Again with a tag that already points there: nothing written.
	g.audit.reset()
	if p3, err := g.pushManifest("app", "v1", image(cfg, layer)); err != nil || !p3.Identical || len(g.audit.recorded()) != 0 {
		t.Fatalf("a retried push: %+v %v %+v", p3, err, g.audit.recorded())
	}

	// By digest: the bytes must have it.
	other2 := image(cfg)
	if _, err := g.svc.PublishManifest(ctx, OCIManifestUpload{Repo: g.repo, Image: "app", Digest: p.Digest, Body: body(other2), Manifest: other2, Caller: ci}); !errors.Is(err, ErrOCIDigest) {
		t.Fatalf("a manifest under another digest: %v", err)
	}
	byDigest, err := g.svc.PublishManifest(ctx, OCIManifestUpload{Repo: g.repo, Image: "app", Digest: sum2(other2), Body: body(other2), Manifest: other2, Caller: ci})
	if err != nil || byDigest.Digest != sum2(other2) {
		t.Fatalf("by digest: %+v %v", byDigest, err)
	}

	// An index: its children must be the image's.
	idx := imageIndexOf(p.Digest, byDigest.Digest)
	if _, err := g.pushManifest("other-image", "multi", idx); !errors.Is(err, ErrOCIManifestUnknown) {
		t.Fatalf("an index of another image's manifests: %v", err)
	}
	pi, err := g.pushManifest("app", "multi", idx)
	if err != nil {
		t.Fatal(err)
	}
	mi, _ := g.st.Stat(ctx, g.id(OCIManifestKey("app", hexOf(pi.Digest))))
	var fi ociFormat
	if err := json.Unmarshal(mi.Record.Format, &fi); err != nil || fi.Platforms[p.Digest] != "linux/arch0" {
		t.Fatalf("format %s %v", mi.Record.Format, err)
	}

	// What is refused before a byte is stored.
	for _, u := range []OCIManifestUpload{
		{Image: "App", Tag: "v1"},
		{Image: "app", Tag: "-v"},
		{Image: "app", Tag: "v1", Manifest: OCIManifest{}},
		{Image: "app", Tag: "v1", Manifest: OCIManifest{MediaType: imageManifest, Layers: []OCIDescriptor{{Digest: "sha256:" + strings.ToUpper(hexOf(layer))}}}},
		{Image: "app", Tag: "v1", Manifest: OCIManifest{MediaType: imageManifest, Subject: "sha512:x"}},
	} {
		u.Repo, u.Caller = g.repo, ci
		u.Body = body(u.Manifest)
		if _, err := g.svc.PublishManifest(ctx, u); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", u, err)
		}
	}
	big := OCIManifestUpload{Repo: g.repo, Image: "app", Tag: "big", Body: make([]byte, MaxOCIManifest+1), Manifest: image(cfg), Caller: ci}
	if _, err := g.svc.PublishManifest(ctx, big); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a manifest past 4 MiB: %v", err)
	}
}

func sum2(m OCIManifest) string { return "sha256:" + sum(string(body(m))) }

func wantTagsOCI(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tags %v, want %v", got, want)
	}
}

// A manifest that references more than its summary holds is refused
// (Plan S ruling S11), rather than stored without what the blob collection
// must see; so are annotations past 16 KiB.
func TestAManifestPastItsSummaryIsRefused(t *testing.T) {
	g := ociRig(t)
	var layers []string
	for i := range 1000 {
		layers = append(layers, "sha256:"+sum(fmt.Sprint(i)))
	}
	m := image("sha256:"+sum("c"), layers...)
	if _, err := g.pushManifest("app", "v1", m); !errors.Is(err, ErrOCIManifest) || !strings.Contains(err.Error(), "more than a hosted manifest may") {
		t.Fatalf("1,001 references: %v", err)
	}
	m = image("sha256:" + sum("c"))
	m.Subject = "sha256:" + sum("s")
	m.Annotations = map[string]string{"a": strings.Repeat("x", 17<<10)}
	if _, err := g.pushManifest("app", "v1", m); !errors.Is(err, ErrOCIManifest) {
		t.Fatalf("annotations past 16 KiB: %v", err)
	}
	// 900 layers fit, with room for untagged_at.
	g.blob("c")
	m = image("sha256:" + sum("c"))
	for i := range 900 {
		m.Layers = append(m.Layers, OCIDescriptor{Digest: g.blob(fmt.Sprint(i))})
	}
	d := g.mustPush("app", "v1", m)
	g.simpleImage("app", "v1-moved", "x")
	g.audit.reset()
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "v1", sum2(image(g.blob("config x"), g.blob("layer x")))); err != nil {
		t.Fatal(err)
	}
	s := g.summaryOf("app", d)
	if s.UntaggedAt.IsZero() || len(s.Blobs) != 901 {
		t.Fatalf("untagged_at of a large manifest: %+v", s.UntaggedAt)
	}
}

func (g *rig) summaryOf(img, digest string) ociSummary {
	g.t.Helper()
	m, err := g.st.Sidecar(ctx, g.id(OCIManifestKey(img, hexOf(digest))))
	if err != nil {
		g.t.Fatal(err)
	}
	var s ociSummary
	if err := json.Unmarshal(m.Record.Summary, &s); err != nil {
		g.t.Fatal(err)
	}
	return s
}

// Tags (Plan S rulings S10, S13, S14): a moved tag writes untagged_at into
// the manifest it leaves; an immutable tag takes the same digest again and
// refuses another, audited, the manifest by digest still stored; a tag is
// removed by Untag and by DeletePointer, and an immutable one not; SetPointer
// and DeletePointer are the oci paths.
func TestOCITags(t *testing.T) {
	g := ociRig(t, func(r *config.Repo) {
		r.ImmutableTags = &config.Pattern{Source: `v\d+`, RE: regexp.MustCompile(`^(?:v\d+)$`)}
	})
	a := g.simpleImage("app", "main", "a")
	g.clock.advance(time.Hour)
	b := g.simpleImage("app", "main", "b")
	if s := g.summaryOf("app", a); !s.UntaggedAt.Equal(g.clock.now()) {
		t.Fatalf("untagged_at %v, want %v", s.UntaggedAt, g.clock.now())
	}
	if s := g.summaryOf("app", b); !s.UntaggedAt.IsZero() {
		t.Fatalf("the new target has untagged_at %v", s.UntaggedAt)
	}
	wantTagsOCI(t, g.ociTags("app"), map[string]string{"main": b})

	// Immutable: the first set, then the same digest, then another.
	if err := g.svc.SetPointer(ctx, ci, g.repo, "app", "v1", a); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	if err := g.svc.SetPointer(ctx, ci, g.repo, "app", "v1", a); err != nil || len(g.audit.recorded()) != 0 {
		t.Fatalf("the same digest: %v %+v", err, g.audit.recorded())
	}
	c := image(g.blob("config c"), g.blob("layer c"))
	_, err := g.pushManifest("app", "v1", c)
	var imm *ImmutableTagError
	if !errors.As(err, &imm) || imm.Error() != "tag v1 is immutable (immutable_tags)" {
		t.Fatalf("an immutable tag moved: %v", err)
	}
	if !g.manifestThere("app", sum2(c)) {
		t.Fatal("the manifest refused its tag is not stored by digest")
	}
	calls := g.calls(audit.ActionTagSet)
	if len(calls) != 1 || calls[0].result != audit.ResultRefused || calls[0].detail["reason"] != "immutable" {
		t.Fatalf("audit %+v", calls)
	}
	wantTagsOCI(t, g.ociTags("app"), map[string]string{"main": b, "v1": a})
	if err := g.svc.DeletePointer(ctx, ci, g.repo, "app", "v1"); !errors.Is(err, ErrImmutableTag) {
		t.Fatalf("an immutable tag removed: %v", err)
	}
	if err := g.svc.DeleteManifest(ctx, ci, g.repo, "app", a); !errors.Is(err, ErrImmutableTag) {
		t.Fatalf("the manifest of an immutable tag deleted: %v", err)
	}

	// Removal.
	g.clock.advance(time.Hour)
	if err := g.svc.DeletePointer(ctx, ci, g.repo, "app", "main"); err != nil {
		t.Fatal(err)
	}
	if s := g.summaryOf("app", b); !s.UntaggedAt.Equal(g.clock.now()) {
		t.Fatalf("untagged_at after a removal: %v", s.UntaggedAt)
	}
	if err := g.svc.Untag(ctx, ci, g.repo, "app", "main"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a tag not set: %v", err)
	}
	if _, err := g.svc.ResolveTag(ctx, g.repo, "app", "main"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve a removed tag: %v", err)
	}
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "x", "sha256:"+sum("nothing")); !errors.Is(err, ErrOCIManifestUnknown) {
		t.Fatalf("a tag to nothing: %v", err)
	}
	if err := g.svc.SetTag(ctx, ci, g.repo, "other", "x", a); !errors.Is(err, ErrOCIManifestUnknown) {
		t.Fatalf("a tag to another image's manifest: %v", err)
	}
	g.repo.ReadOnly = true
	for _, err := range []error{g.svc.SetTag(ctx, ci, g.repo, "app", "y", a), g.svc.Untag(ctx, ci, g.repo, "app", "v1")} {
		if !errors.Is(err, ErrReadOnly) {
			t.Fatalf("read-only: %v", err)
		}
	}
}

// Tags and manifests are written, and pulled by tag, while the hosted part
// of the index is stale (Plan S ruling S7): they read the records, and
// what reads the index answers ErrIndexNotReady.
func TestOCIPushesAndPullsWhileTheIndexIsStale(t *testing.T) {
	g := ociRig(t)
	a := g.simpleImage("app", "v1", "a")
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	b := g.simpleImage("app", "v2", "b")
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "v1", b); err != nil {
		t.Fatal(err)
	}
	if got, err := g.svc.ResolveTag(ctx, g.repo, "app", "v1"); err != nil || got != b {
		t.Fatalf("resolve: %q %v", got, err)
	}
	if err := g.svc.Untag(ctx, ci, g.repo, "app", "v2"); err != nil {
		t.Fatal(err)
	}
	_, _, err1 := g.svc.Referrers(ctx, g.repo, "app", a, "", "")
	_, err2 := g.svc.OCIImages(ctx, g.repo, "", 10)
	_, err3 := g.svc.OCIImageExists(ctx, g.repo, "app")
	_, err4 := g.svc.Pointers(ctx, "tools", "app")
	err5 := g.svc.DeleteManifest(ctx, ci, g.repo, "app", a)
	for i, err := range []error{err1, err2, err3, err4, err5} {
		if !errors.Is(err, ErrIndexNotReady) {
			t.Errorf("%d: %v", i+1, err)
		}
	}
}

// referrer is an artifact manifest whose subject is subject.
func (g *rig) referrer(subject, seed string) OCIManifest {
	m := OCIManifest{MediaType: imageManifest, ArtifactType: "application/vnd.dev.sigstore.bundle.v0.3+json",
		Config:      OCIDescriptor{Digest: g.blob("{}"), MediaType: "application/vnd.oci.empty.v1+json"},
		Layers:      []OCIDescriptor{{Digest: g.blob("sig " + seed)}},
		Subject:     subject,
		Annotations: map[string]string{"org.opencontainers.image.created": "2026-09-28T00:00:00Z", "seed": seed}}
	return m
}

func keepRule(src string, keepDays int) config.RetentionRule {
	return config.RetentionRule{Match: &config.Pattern{Source: src, RE: regexp.MustCompile(`^(?:` + src + `)$`)}, KeepDays: keepDays}
}

// DeleteUnit of oci (Plan S ruling S12): a tag unit loses its tag, then its
// manifest when nothing keeps it; a digest unit its tags and itself, refused
// when an index lists it.
func TestDeleteOCIUnit(t *testing.T) {
	g := ociRig(t)
	a := g.simpleImage("app", "v1", "a")
	if err := g.svc.SetTag(ctx, ci, g.repo, "app", "stable", a); err != nil {
		t.Fatal(err)
	}
	if n, err := g.svc.DeleteUnit(ctx, admin, g.repo, "app:v1"); err != nil || n != 0 || !g.manifestThere("app", a) {
		t.Fatalf("a tag of two: %d %v", n, err)
	}
	if n, err := g.svc.DeleteUnit(ctx, admin, g.repo, "app:stable"); err != nil || n != 1 || g.manifestThere("app", a) {
		t.Fatalf("the last tag: %d %v", n, err)
	}
	b := g.simpleImage("app", "", "b")
	idx := g.mustPush("app", "multi", imageIndexOf(b))
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, OCIDigestUnit("app", hexOf(b))); !errors.Is(err, ErrReferenced) {
		t.Fatalf("a child: %v", err)
	}
	if n, err := g.svc.DeleteUnit(ctx, admin, g.repo, OCIDigestUnit("app", hexOf(idx))); err != nil || n != 2 || g.manifestThere("app", b) {
		t.Fatalf("an index with its child: %d %v", n, err)
	}
	if _, err := g.svc.DeleteUnit(ctx, admin, g.repo, "app:nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no such tag: %v", err)
	}
}

// A manifest PUT waits for the blob collection (Plan S ruling S5): it takes
// the collection's lock after its image's, from its check to its commit.
func TestAManifestPutWaitsForTheCollection(t *testing.T) {
	g := ociRig(t)
	m := image(g.blob("c"), g.blob("l"))
	unlock := g.eng.PackageLock("tools", ociGCPackage)
	done := make(chan error, 1)
	go func() {
		_, err := g.pushManifest("app", "v1", m)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the PUT did not wait: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A mount (hosted spec §8.4) links the layer another oci repo of the store
// holds, audited with mount_from, without copying; from a proxy repo too.
// What the source does not hold is ErrNotFound, for an upload session
// instead; what the repo holds already is identical.
func TestMountBlob(t *testing.T) {
	g := ociRig(t)
	src := &config.Repo{Name: "src", Type: config.TypeHosted, Format: config.FormatOCI, MaxUpload: 1 << 20}
	proxy := &config.Repo{Name: "hub", Format: config.FormatOCI, Upstreams: []*config.Upstream{{Name: "docker.io"}}}
	g.cfg.Repos = append(g.cfg.Repos, src, proxy)
	d := "sha256:" + sum("mounted layer")
	if _, err := g.svc.MountBlob(ctx, ci, g.repo, src, d); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nothing to mount: %v", err)
	}
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: src, Digest: d, Body: strings.NewReader("mounted layer"), Length: 13, Caller: ci}); err != nil {
		t.Fatal(err)
	}
	g.audit.reset()
	m, err := g.svc.MountBlob(ctx, ci, g.repo, src, d)
	if err != nil || m.Size != 13 || m.Record == nil || !g.blobThere(d) {
		t.Fatalf("mount %+v %v", m, err)
	}
	if c := g.calls(audit.ActionPublish); len(c) != 1 || c[0].detail["mount_from"] != "src" {
		t.Fatalf("audit %+v", c)
	}
	if row, ok, err := g.ix.Get("tools", store.HostedUpstream, OCIBlobKey(hexOf(d))); err != nil || !ok || row.Size != 13 {
		t.Fatalf("row %+v %v %v", row, ok, err)
	}
	if _, err := g.svc.MountBlob(ctx, ci, g.repo, src, d); !errors.Is(err, ErrIdentical) {
		t.Fatalf("mounted again: %v", err)
	}
	// From a proxy repo's upstream reference.
	pd := "sha256:" + sum("proxy layer")
	tmp, _ := g.st.TempFile()
	tmp.WriteString("proxy layer")
	pm := &store.Meta{Kind: store.KindBlob, Size: 11, SHA256: sum("proxy layer"), FetchedAt: g.clock.now(), ContentType: "application/octet-stream"}
	if err := g.st.Commit(ctx, store.ID{Repo: "hub", Upstream: "docker.io", Key: OCIBlobKey(sum("proxy layer"))}, tmp, pm); err != nil {
		t.Fatal(err)
	}
	if _, err := g.svc.MountBlob(ctx, ci, g.repo, proxy, pd); err != nil || !g.blobThere(pd) {
		t.Fatalf("from a proxy: %v", err)
	}
	g.audit.failing(audit.ResultOK, true)
	nd := "sha256:" + sum("another")
	if _, err := g.svc.PublishBlob(ctx, OCIBlobUpload{Repo: src, Digest: nd, Body: strings.NewReader("another"), Length: 7, Caller: ci}); !errors.Is(err, ErrUnaudited) {
		t.Fatal(err)
	}
	g.audit.failing(audit.ResultOK, false)
	g.blob("another") // into tools: now mount it the other way, unaudited
	g.audit.failing(audit.ResultOK, true)
	if _, err := g.svc.MountBlob(ctx, ci, src, g.repo, nd); !errors.Is(err, ErrUnaudited) {
		t.Fatalf("unaudited mount: %v", err)
	}
	g.audit.failing(audit.ResultOK, false)
	if _, err := g.st.Stat(ctx, store.ID{Repo: "src", Upstream: store.HostedUpstream, Key: OCIBlobKey(hexOf(nd))}); err == nil {
		t.Fatal("an unaudited mount linked")
	}
	g.repo.ReadOnly = true
	if _, err := g.svc.MountBlob(ctx, ci, g.repo, src, "sha256:"+sum("x")); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("read-only: %v", err)
	}
}

// Referrers, images and the image check read the index (Plan S rulings
// S15, S16).
func TestReferrersAndImages(t *testing.T) {
	g := ociRig(t)
	subject := g.simpleImage("app", "v1", "a")
	s1 := g.mustPush("app", "", g.referrer(subject, "one"))
	sbom := g.referrer(subject, "two")
	sbom.ArtifactType = "application/spdx+json"
	s2 := g.mustPush("app", "", sbom)
	g.mustPush("app", "", g.referrer("sha256:"+sum("other"), "three"))
	g.simpleImage("app.b", "v1", "b")
	g.simpleImage("app/sub", "v1", "c")
	g.simpleImage("zeta", "", "z")

	refs, _, err := g.svc.Referrers(ctx, g.repo, "app", subject, "", "")
	if err != nil || len(refs) != 2 {
		t.Fatalf("referrers %+v %v", refs, err)
	}
	byDigest := map[string]OCIReferrer{}
	for _, r := range refs {
		byDigest[r.Digest] = r
	}
	if r := byDigest[s1]; r.ArtifactType != "application/vnd.dev.sigstore.bundle.v0.3+json" || r.Annotations["seed"] != "one" || r.Size == 0 || r.MediaType != imageManifest {
		t.Fatalf("referrer %+v", r)
	}
	if refs, _, err := g.svc.Referrers(ctx, g.repo, "app", subject, "application/spdx+json", ""); err != nil || len(refs) != 1 || refs[0].Digest != s2 {
		t.Fatalf("filtered %+v %v", refs, err)
	}
	if refs, _, err := g.svc.Referrers(ctx, g.repo, "app", "sha256:"+sum("unknown"), "", ""); err != nil || len(refs) != 0 {
		t.Fatalf("an unknown subject %+v %v", refs, err)
	}
	for _, tag := range []string{"b", "V2", "a", "a.1"} {
		if err := g.svc.SetTag(ctx, ci, g.repo, "app", tag, subject); err != nil {
			t.Fatal(err)
		}
	}
	if tags, err := g.svc.OCITags(ctx, g.repo, "app"); err != nil || !slices.Equal(tags, []string{"V2", "a", "a.1", "b", "v1"}) {
		t.Fatalf("tags %q %v", tags, err)
	}
	images, err := g.svc.OCIImages(ctx, g.repo, "", 100)
	if err != nil || !slices.Equal(images, []string{"app", "app.b", "app/sub", "zeta"}) {
		t.Fatalf("images %q %v", images, err)
	}
	for img, want := range map[string]bool{"app": true, "app/sub": true, "ap": false, "app/su": false, "nope": false} {
		if ok, err := g.svc.OCIImageExists(ctx, g.repo, img); err != nil || ok != want {
			t.Errorf("%s exists %v %v", img, ok, err)
		}
	}
}

// A hosted layer survives what removes rows and files without an audited
// delete (Plan S ruling S3): accept-missing, the finish of a delete a crash
// cut short, the hosted resync and a rebuild of the index.
func TestAHostedLayerSurvivesReconcileAndRebuild(t *testing.T) {
	g := ociRig(t)
	d := g.simpleImage("app", "v1", "a")
	layer := "sha256:" + sum("layer a")
	id := g.id(OCIBlobKey(hexOf(layer)))
	rep, err := g.svc.AcceptMissing(ctx, admin, g.repo)
	if err != nil || rep.Objects != 0 || rep.Pointers != 0 {
		t.Fatalf("accept-missing %+v %v", rep, err)
	}
	m, _ := g.st.Sidecar(ctx, id)
	if done, err := g.svc.FinishDeleted(ctx, id, m.SHA256, m.Record.PublishedAt); err != nil || done {
		t.Fatalf("finish deleted: %v %v", done, err)
	}
	if err := g.ix.MarkHostedStale(); err != nil {
		t.Fatal(err)
	}
	if ok, err := g.svc.Resync(ctx); err != nil || !ok {
		t.Fatalf("resync %v %v", ok, err)
	}
	if _, err := g.ix.Rebuild(ctx, g.st.FS, g.clock.now()); err != nil {
		t.Fatal(err)
	}
	if !g.blobThere(layer) || !g.manifestThere("app", d) || g.ociTags("app")["v1"] != d {
		t.Fatal("a hosted layer or its manifest went")
	}
	if _, ok, err := g.ix.Get("tools", store.HostedUpstream, id.Key); err != nil || !ok {
		t.Fatalf("the layer's row: %v %v", ok, err)
	}

	// Its bytes lost for real: accept-missing removes its reference, and
	// the tag of a manifest lost is dangling.
	if err := os.Remove(filepath.Join(g.st.Root(), "blobs", "sha256", hexOf(layer))); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(g.objectPath(OCIManifestKey("app", hexOf(d)))); err != nil {
		t.Fatal(err)
	}
	dang, err := g.svc.DanglingPointers(ctx, g.repo)
	if err != nil || len(dang) != 1 || dang[0].Name != "v1" {
		t.Fatalf("dangling %+v %v", dang, err)
	}
	rep, err = g.svc.AcceptMissing(ctx, admin, g.repo)
	if err != nil || rep.Objects != 2 || rep.Pointers != 1 {
		t.Fatalf("accept-missing of a lost layer %+v %v", rep, err)
	}
}

// pointerDeleteFailingIndex fails every removal of a pointer row.
type pointerDeleteFailingIndex struct{ *index.Index }

func (pointerDeleteFailingIndex) DeletePointer(string, string, string, string) error {
	return errors.New("index: disk I/O error")
}
