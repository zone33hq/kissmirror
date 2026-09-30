package fixture_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/test/e2e/fixture"
)

// The registry fixture is what every oci row of the client matrix pulls. A
// config whose diff_ids do not match its layers, or an index whose digests
// do not match its bytes, would read as a client failure, so the content is
// checked here the way dockerd and containerd check it.

func TestOCIContentIsConsistent(t *testing.T) {
	r := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}})
	app := r.Image(fixture.AppName("demo"), "latest")
	if app == nil {
		t.Fatal("no demo/app:latest")
	}
	checkDigest(t, "index", app.Index)
	var idx struct {
		MediaType string `json:"mediaType"`
		Manifests []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
			Platform  struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(app.Index.Bytes, &idx); err != nil {
		t.Fatalf("the index is not JSON: %v", err)
	}
	if idx.MediaType != fixture.MediaOCIIndex {
		t.Errorf("index mediaType = %q", idx.MediaType)
	}
	if len(idx.Manifests) != 2 {
		t.Fatalf("the index lists %d manifests, want 2", len(idx.Manifests))
	}
	for i, want := range fixture.Platforms {
		d := idx.Manifests[i]
		if got := d.Platform.OS + "/" + d.Platform.Architecture; got != want {
			t.Errorf("manifest %d is for %s, want %s", i, got, want)
		}
		p := app.Platform(want)
		if p == nil {
			t.Fatalf("no %s image", want)
		}
		if d.Digest != p.Manifest.Digest || d.Size != int64(len(p.Manifest.Bytes)) {
			t.Errorf("%s: the index says %s (%d bytes), the manifest is %s (%d bytes)",
				want, d.Digest, d.Size, p.Manifest.Digest, len(p.Manifest.Bytes))
		}
		checkPlatform(t, p, want)
	}

	amd, arm := app.Platform("linux/amd64"), app.Platform("linux/arm64")
	if amd.Layers[0].Digest != arm.Layers[0].Digest {
		t.Errorf("layer 1 must be shared between the platforms")
	}
	for i := 1; i < 3; i++ {
		if amd.Layers[i].Digest == arm.Layers[i].Digest {
			t.Errorf("layer %d must differ between the platforms", i+1)
		}
	}
	base := r.Image(fixture.BaseName("demo"), "latest")
	if base == nil {
		t.Fatal("no demo/base:latest")
	}
	if got := base.Platform("linux/arm64").Layers[0].Digest; got != arm.Layers[0].Digest {
		t.Errorf("base's layer 1 must be app's layer 1 (dedup across images)")
	}
	if base.Index.Digest == app.Index.Digest {
		t.Errorf("base and app must be different images")
	}
	// docker/<family> is an image of Docker Hub's own docker/ namespace,
	// whose first segment is the default repo's name: its content must not
	// be the one-segment image's, or a mirror that took "docker" for the repo
	// and served <family> instead would go unnoticed.
	ns := r.Image(fixture.DockerNamespaceName("demo"), "latest")
	if ns == nil || fixture.DockerNamespaceName("demo") != "docker/demo" {
		t.Fatal("no docker/demo:latest")
	}
	if single := r.Image(r.SingleName("demo"), "latest"); ns.Index.Digest == single.Index.Digest {
		t.Errorf("docker/demo must not be the same image as %s", r.SingleName("demo"))
	}
	// The one-segment image shares app's layers but not its config: its
	// platform manifests are then its own, and a daemon that already pulled
	// app must still fetch them under the one-segment name.
	single := r.Image(r.SingleName("demo"), "latest")
	for _, p := range fixture.Platforms {
		sp, ap := single.Platform(p), app.Platform(p)
		if sp.Manifest.Digest == ap.Manifest.Digest || sp.Config.Digest == ap.Config.Digest {
			t.Errorf("%s: %s must not share app's manifest or config", p, r.SingleName("demo"))
		}
		for i := range ap.Layers {
			if sp.Layers[i].Digest != ap.Layers[i].Digest {
				t.Errorf("%s: %s must share app's layer %d", p, r.SingleName("demo"), i+1)
			}
		}
	}

	again := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}})
	if again.Image(fixture.AppName("demo"), "latest").Index.Digest != app.Index.Digest {
		t.Errorf("the content must be the same on every run: a pinned digest in a row depends on it")
	}
	other := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"other"}})
	seen := map[string]bool{}
	for _, b := range app.Blobs() {
		seen[b.Digest] = true
	}
	for _, b := range other.Image(fixture.AppName("other"), "latest").Blobs() {
		if seen[b.Digest] {
			t.Errorf("two families share blob %s: parallel rows would see each other's downloads", b.Digest)
		}
	}
}

// checkPlatform is what a client checks of one platform: the manifest's
// descriptors match the blobs, and the config's diff_ids are the digests of
// the uncompressed layers, which dockerd refuses to load without.
func checkPlatform(t *testing.T, p *fixture.PlatformImage, platform string) {
	t.Helper()
	checkDigest(t, platform+" manifest", p.Manifest)
	checkDigest(t, platform+" config", p.Config)
	var m struct {
		SchemaVersion int    `json:"schemaVersion"`
		MediaType     string `json:"mediaType"`
		Config        struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
		} `json:"config"`
		Layers []struct {
			MediaType string `json:"mediaType"`
			Digest    string `json:"digest"`
			Size      int64  `json:"size"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(p.Manifest.Bytes, &m); err != nil {
		t.Fatalf("%s: the manifest is not JSON: %v", platform, err)
	}
	if m.SchemaVersion != 2 || m.Config.Digest != p.Config.Digest || m.Config.Size != int64(len(p.Config.Bytes)) {
		t.Errorf("%s: config descriptor %+v", platform, m.Config)
	}
	if len(m.Layers) != len(p.Layers) {
		t.Fatalf("%s: %d layer descriptors for %d layers", platform, len(m.Layers), len(p.Layers))
	}
	var cfg struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
		RootFS       struct {
			Type    string   `json:"type"`
			DiffIDs []string `json:"diff_ids"`
		} `json:"rootfs"`
	}
	if err := json.Unmarshal(p.Config.Bytes, &cfg); err != nil {
		t.Fatalf("%s: the config is not JSON: %v", platform, err)
	}
	if got := cfg.OS + "/" + cfg.Architecture; got != platform {
		t.Errorf("the config says %s, want %s", got, platform)
	}
	if cfg.RootFS.Type != "layers" || len(cfg.RootFS.DiffIDs) != len(p.Layers) {
		t.Fatalf("%s: rootfs %+v", platform, cfg.RootFS)
	}
	for i, l := range p.Layers {
		checkDigest(t, platform+" layer", l)
		if m.Layers[i].Digest != l.Digest || m.Layers[i].Size != int64(len(l.Bytes)) {
			t.Errorf("%s: layer %d descriptor %+v", platform, i+1, m.Layers[i])
		}
		zr, err := gzip.NewReader(bytes.NewReader(l.Bytes))
		if err != nil {
			t.Fatalf("%s: layer %d is not gzip: %v", platform, i+1, err)
		}
		raw, err := io.ReadAll(zr)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		if want := "sha256:" + hex.EncodeToString(sum[:]); cfg.RootFS.DiffIDs[i] != want {
			t.Errorf("%s: diff_id %d = %s, the uncompressed layer is %s", platform, i+1, cfg.RootFS.DiffIDs[i], want)
		}
		tr := tar.NewReader(bytes.NewReader(raw))
		files := 0
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s: layer %d is not a tar: %v", platform, i+1, err)
			}
			if h.Typeflag == tar.TypeReg {
				files++
			}
		}
		if files == 0 {
			t.Errorf("%s: layer %d holds no file", platform, i+1)
		}
	}
}

func checkDigest(t *testing.T, what string, c fixture.Content) {
	t.Helper()
	sum := sha256.Sum256(c.Bytes)
	if want := "sha256:" + hex.EncodeToString(sum[:]); c.Digest != want {
		t.Errorf("%s: digest %s, the bytes hash to %s", what, c.Digest, want)
	}
	if c.Hex() != strings.TrimPrefix(c.Digest, "sha256:") {
		t.Errorf("%s: Hex() = %q", what, c.Hex())
	}
}

func TestOCIDockerMediaTypesKeepTheBlobs(t *testing.T) {
	oci := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}})
	dkr := fixture.NewRegistry(fixture.RegistryOptions{Families: []string{"demo"}, DockerMediaTypes: true})
	a, b := oci.Image(fixture.AppName("demo"), "latest"), dkr.Image(fixture.AppName("demo"), "latest")
	if a.Index.MediaType != fixture.MediaOCIIndex || b.Index.MediaType != fixture.MediaDockerList {
		t.Errorf("index media types %q and %q", a.Index.MediaType, b.Index.MediaType)
	}
	pa, pb := a.Platform("linux/amd64"), b.Platform("linux/amd64")
	if pa.Manifest.MediaType != fixture.MediaOCIManifest || pb.Manifest.MediaType != fixture.MediaDockerManifest {
		t.Errorf("manifest media types %q and %q", pa.Manifest.MediaType, pb.Manifest.MediaType)
	}
	if !bytes.Contains(pb.Manifest.Bytes, []byte(fixture.MediaDockerLayer)) ||
		!bytes.Contains(pb.Manifest.Bytes, []byte(fixture.MediaDockerConfig)) {
		t.Errorf("the Docker manifest must name Docker layer and config types:\n%s", pb.Manifest.Bytes)
	}
	if a.Index.Digest == b.Index.Digest {
		t.Errorf("the two families of media types must give two indexes")
	}
	// The blobs are the same bytes: the dedup row pulls one family through
	// a registry of each kind.
	for i := range pa.Layers {
		if pa.Layers[i].Digest != pb.Layers[i].Digest {
			t.Errorf("layer %d differs between the media-type families", i+1)
		}
	}
	if pa.Config.Digest != pb.Config.Digest {
		t.Errorf("the config differs between the media-type families")
	}
}

func TestOCIEndpoints(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	app := r.Image(fixture.AppName("demo"), "latest")
	arm := app.Platform("linux/arm64")

	resp, body := do(t, http.MethodGet, r.URL()+"/v2/", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" ||
		strings.TrimSpace(string(body)) != "{}" {
		t.Errorf("/v2/: %d %q %q", resp.StatusCode, resp.Header.Get("Docker-Distribution-API-Version"), body)
	}

	tagPath := fixture.ManifestPath(fixture.AppName("demo"), "latest")
	resp, body = do(t, http.MethodGet, r.URL()+tagPath, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, app.Index.Bytes) {
		t.Fatalf("GET %s: %d, %d bytes", tagPath, resp.StatusCode, len(body))
	}
	if resp.Header.Get("Content-Type") != fixture.MediaOCIIndex || resp.Header.Get("Docker-Content-Digest") != app.Index.Digest {
		t.Errorf("GET %s: %q %q", tagPath, resp.Header.Get("Content-Type"), resp.Header.Get("Docker-Content-Digest"))
	}
	resp, body = do(t, http.MethodHead, r.URL()+tagPath, nil)
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Docker-Content-Digest") != app.Index.Digest ||
		resp.ContentLength != int64(len(app.Index.Bytes)) {
		t.Errorf("HEAD %s: %d %q %d", tagPath, resp.StatusCode, resp.Header.Get("Docker-Content-Digest"), resp.ContentLength)
	}

	byDigest := fixture.ManifestPath(fixture.AppName("demo"), arm.Manifest.Digest)
	resp, body = do(t, http.MethodGet, r.URL()+byDigest, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, arm.Manifest.Bytes) ||
		resp.Header.Get("Content-Type") != fixture.MediaOCIManifest {
		t.Errorf("GET %s: %d %q", byDigest, resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	layer := arm.Layers[2]
	blobPath := fixture.BlobPath(fixture.AppName("demo"), layer.Digest)
	resp, body = do(t, http.MethodGet, r.URL()+blobPath, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, layer.Bytes) || resp.Header.Get("Docker-Content-Digest") != layer.Digest {
		t.Errorf("GET %s: %d, %d bytes", blobPath, resp.StatusCode, len(body))
	}
	resp, body = do(t, http.MethodGet, r.URL()+blobPath, http.Header{"Range": {"bytes=0-9"}})
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, layer.Bytes[:10]) {
		t.Errorf("a range of %s: %d, %d bytes", blobPath, resp.StatusCode, len(body))
	}
	// A blob of another image of the same family is not this repository's.
	other := r.Image(fixture.BaseName("demo"), "latest").Platform("linux/arm64").Layers[1]
	resp, body = do(t, http.MethodGet, r.URL()+fixture.BlobPath(fixture.AppName("demo"), other.Digest), nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte("BLOB_UNKNOWN")) {
		t.Errorf("a blob of another repository: %d %s", resp.StatusCode, body)
	}

	resp, body = do(t, http.MethodGet, r.URL()+"/v2/"+fixture.AppName("demo")+"/tags/list", nil)
	var tags struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &tags) != nil || tags.Name != fixture.AppName("demo") ||
		strings.Join(tags.Tags, ",") != "1.0,2.0,latest" {
		t.Errorf("tags/list: %d %s", resp.StatusCode, body)
	}

	resp, body = do(t, http.MethodGet, r.URL()+fixture.ManifestPath("nobody/here", "latest"), nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte(`"NAME_UNKNOWN"`)) ||
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("an unknown name: %d %q %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	resp, body = do(t, http.MethodGet, r.URL()+fixture.ManifestPath(fixture.AppName("demo"), "nope"), nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte(`"MANIFEST_UNKNOWN"`)) {
		t.Errorf("an unknown tag: %d %s", resp.StatusCode, body)
	}
	resp, _ = do(t, http.MethodPut, r.URL()+tagPath, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", resp.StatusCode)
	}

	c := r.Snapshot()
	if c[tagPath] != 1 || c[fixture.HeadKey(tagPath)] != 1 || c[blobPath] != 2 {
		t.Errorf("counts: GET tag %d, HEAD tag %d, GET blob %d (%v)",
			c[tagPath], c[fixture.HeadKey(tagPath)], c[blobPath], c.Paths())
	}
}

func TestOCILibraryPrefix(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}, LibraryPrefix: true})
	if got := r.SingleName("demo"); got != "library/demo" {
		t.Fatalf("SingleName = %q", got)
	}
	resp, _ := do(t, http.MethodGet, r.URL()+fixture.ManifestPath("library/demo", "latest"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("library/demo: %d", resp.StatusCode)
	}
	// The bare name is what the mirror must turn into library/demo itself.
	resp, _ = do(t, http.MethodGet, r.URL()+fixture.ManifestPath("demo", "latest"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("the bare name must be unknown under LibraryPrefix, got %d", resp.StatusCode)
	}
	plain := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	if got := plain.SingleName("demo"); got != "demo" {
		t.Errorf("SingleName without the prefix = %q", got)
	}
	resp, _ = do(t, http.MethodGet, plain.URL()+fixture.ManifestPath("demo", "latest"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("demo without the prefix: %d", resp.StatusCode)
	}
}

func TestOCIBearerTokens(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{
		Families: []string{"demo"}, Bearer: true, Username: "ci", Password: "s3cret",
	})
	name := fixture.AppName("demo")
	path := fixture.ManifestPath(name, "latest")
	resp, body := do(t, http.MethodGet, r.URL()+path, nil)
	if resp.StatusCode != http.StatusUnauthorized || !bytes.Contains(body, []byte("UNAUTHORIZED")) {
		t.Fatalf("without a token: %d %s", resp.StatusCode, body)
	}
	want := `Bearer realm="` + r.URL() + `/token",service="fixture",scope="` + fixture.Scope(name) + `"`
	if got := resp.Header.Get("WWW-Authenticate"); got != want {
		t.Errorf("challenge = %q, want %q", got, want)
	}

	tokenURL := r.URL() + "/token?service=fixture&scope=" + url.QueryEscape(fixture.Scope(name))
	resp, _ = do(t, http.MethodGet, tokenURL, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a token without the account: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest(http.MethodGet, tokenURL, nil)
	req.SetBasicAuth("ci", "s3cret")
	tok := tokenOf(t, req)

	resp, _ = do(t, http.MethodGet, r.URL()+path, http.Header{"Authorization": {"Bearer " + tok}})
	if resp.StatusCode != http.StatusOK {
		t.Errorf("with the token: %d", resp.StatusCode)
	}
	// A token is good for its own scope only: that is what makes the mirror's
	// cache per scope observable.
	base := fixture.ManifestPath(fixture.BaseName("demo"), "latest")
	resp, _ = do(t, http.MethodGet, r.URL()+base, http.Header{"Authorization": {"Bearer " + tok}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a token of another scope: %d", resp.StatusCode)
	}
	resp, _ = do(t, http.MethodGet, r.URL()+path, http.Header{"Authorization": {"Bearer forged"}})
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a forged token: %d", resp.StatusCode)
	}

	c := r.Snapshot()
	if c[fixture.TokenKey(fixture.Scope(name))] != 1 {
		t.Errorf("token requests for %s = %d (%v)", name, c[fixture.TokenKey(fixture.Scope(name))], c.Paths())
	}
	if c[path] != 1 || c[fixture.UnauthorisedKey(http.MethodGet, path)] != 2 {
		t.Errorf("GET %s answered %d times, refused %d times (%v)", path, c[path],
			c[fixture.UnauthorisedKey(http.MethodGet, path)], c.Paths())
	}
}

func tokenOf(t *testing.T, req *http.Request) string {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc struct {
		Token     string `json:"token"`
		ExpiresIn int    `json:"expires_in"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&doc) != nil || doc.Token == "" {
		t.Fatalf("token: %d %+v", resp.StatusCode, doc)
	}
	if doc.ExpiresIn <= 30 {
		t.Errorf("expires_in = %d: the mirror keeps a token until 30s before its end", doc.ExpiresIn)
	}
	return doc.Token
}

func TestOCIBasicAuth(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}, Username: "ci", Password: "s3cret"})
	path := fixture.ManifestPath(fixture.AppName("demo"), "latest")
	resp, _ := do(t, http.MethodGet, r.URL()+path, nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") {
		t.Errorf("without credentials: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	req, _ := http.NewRequest(http.MethodGet, r.URL()+path, nil)
	req.SetBasicAuth("ci", "s3cret")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Errorf("with credentials: %d", resp2.StatusCode)
	}
}

func TestOCIBlobRedirectToTheCDN(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}, BlobRedirect: true})
	layer := r.Image(fixture.AppName("demo"), "latest").Platform("linux/amd64").Layers[0]
	path := fixture.BlobPath(fixture.AppName("demo"), layer.Digest)
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(r.URL() + path)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusTemporaryRedirect || !strings.HasPrefix(loc, r.CDNURL()+fixture.CDNPath(layer.Digest)+"?") {
		t.Fatalf("GET %s: %d, Location %q", path, resp.StatusCode, loc)
	}
	resp, body := do(t, http.MethodGet, loc, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, layer.Bytes) {
		t.Errorf("the CDN: %d, %d bytes", resp.StatusCode, len(body))
	}
	if r.CDNSawAuth() {
		t.Errorf("the CDN saw an Authorization header nobody sent")
	}
	do(t, http.MethodGet, loc, http.Header{"Authorization": {"Bearer leaked"}})
	if !r.CDNSawAuth() {
		t.Errorf("the CDN did not record the Authorization header it was sent")
	}
	c := r.Snapshot()
	if c[path] != 1 || c[fixture.CDNPath(layer.Digest)] != 2 {
		t.Errorf("counts: registry %d, CDN %d (%v)", c[path], c[fixture.CDNPath(layer.Digest)], c.Paths())
	}
}

func TestOCIRateLimitHeadersOnManifestsOnly(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{
		Families: []string{"demo"}, RateLimit: &fixture.RateLimit{Limit: 100, Remaining: 7},
	})
	app := r.Image(fixture.AppName("demo"), "latest")
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		resp, _ := do(t, method, r.URL()+fixture.ManifestPath(fixture.AppName("demo"), "latest"), nil)
		if resp.Header.Get("RateLimit-Limit") != "100;w=21600" || resp.Header.Get("RateLimit-Remaining") != "7;w=21600" {
			t.Errorf("%s manifest: %q %q", method, resp.Header.Get("RateLimit-Limit"), resp.Header.Get("RateLimit-Remaining"))
		}
	}
	resp, _ := do(t, http.MethodGet, r.URL()+fixture.BlobPath(fixture.AppName("demo"), app.Platform("linux/amd64").Config.Digest), nil)
	if resp.Header.Get("RateLimit-Limit") != "" {
		t.Errorf("a blob answer carries rate-limit headers")
	}
}

func TestOCIMoveTag(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	name := fixture.AppName("demo")
	v1, v2 := r.Image(name, "latest"), r.Image(name, "2.0")
	if v1.Index.Digest == v2.Index.Digest {
		t.Fatal("app:2.0 must be another image than app:latest")
	}
	if err := r.MoveTag(name, "latest", v2.Index.Digest); err != nil {
		t.Fatal(err)
	}
	resp, body := do(t, http.MethodGet, r.URL()+fixture.ManifestPath(name, "latest"), nil)
	if resp.Header.Get("Docker-Content-Digest") != v2.Index.Digest || !bytes.Equal(body, v2.Index.Bytes) {
		t.Errorf("after the move, latest is %s", resp.Header.Get("Docker-Content-Digest"))
	}
	if r.Image(name, "latest").Index.Digest != v2.Index.Digest {
		t.Errorf("Image(latest) does not follow the move")
	}
	// The old index is still served by digest, as a registry does.
	resp, _ = do(t, http.MethodGet, r.URL()+fixture.ManifestPath(name, v1.Index.Digest), nil)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the old index by digest: %d", resp.StatusCode)
	}
	if err := r.MoveTag(name, "latest", "sha256:"+strings.Repeat("0", 64)); err == nil {
		t.Errorf("a move to a digest the name does not hold must fail")
	}
}

func TestOCISlowAndCutBodies(t *testing.T) {
	r := fixture.StartRegistry(t, fixture.RegistryOptions{Families: []string{"demo"}})
	layer := r.Image(fixture.AppName("demo"), "latest").Platform("linux/amd64").Layers[2]
	path := fixture.BlobPath(fixture.AppName("demo"), layer.Digest)

	r.SetBodyMode(fixture.BodySlow)
	got := make(chan []byte, 1)
	go func() {
		resp, err := http.Get(r.URL() + path)
		if err != nil {
			got <- nil
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		got <- b
	}()
	if p := <-r.Begun(); p != path {
		t.Errorf("Begun = %q, want %q", p, path)
	}
	r.Release()
	if b := <-got; !bytes.Equal(b, layer.Bytes) {
		t.Errorf("a released slow body: %d bytes, want %d", len(b), len(layer.Bytes))
	}

	r.SetBodyMode(fixture.BodyCut)
	resp, err := http.Get(r.URL() + path)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err == nil || len(b) >= len(layer.Bytes) {
		t.Errorf("a cut body read %d of %d bytes with error %v", len(b), len(layer.Bytes), err)
	}

	r.SetBodyMode(fixture.BodyWhole)
	resp, b = do(t, http.MethodGet, r.URL()+path, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(b, layer.Bytes) {
		t.Errorf("whole again: %d, %d bytes", resp.StatusCode, len(b))
	}
}

// do sends one request and returns the answer with its body read.
func do(t *testing.T, method, u string, h http.Header) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range h {
		req.Header[k] = v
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
	return resp, body
}
