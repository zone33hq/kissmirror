package hostedapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

func idOf(repo, key string) store.ID {
	return store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: key}
}

const (
	ociManifestType = "application/vnd.oci.image.manifest.v1+json"
	ociIndexType    = "application/vnd.oci.image.index.v1+json"
)

// ociBlob stores a layer or a config in the hosted oci repo "images" and
// returns its digest.
func (g *rig) ociBlob(body string) string {
	g.t.Helper()
	h := sha256.Sum256([]byte(body))
	d := "sha256:" + hex.EncodeToString(h[:])
	if _, err := g.svc.PublishBlob(ctx, hosted.OCIBlobUpload{Repo: g.ops.Config.Repo("images"), Digest: d, Body: strings.NewReader(body),
		Length: int64(len(body)), Caller: ci}); err != nil && !errors.Is(err, hosted.ErrIdentical) {
		g.t.Fatal(err)
	}
	return d
}

// ociPush stores a manifest of the image app of "images", tagged when tag
// is set, as the oci format hands it over, and returns its digest: an image
// of a config and a layer of its own, or, children given, an index of them.
func (g *rig) ociPush(tag, seed string, children ...string) string {
	g.t.Helper()
	m := hosted.OCIManifest{MediaType: ociIndexType}
	if len(children) == 0 {
		m = hosted.OCIManifest{MediaType: ociManifestType,
			Config: hosted.OCIDescriptor{Digest: g.ociBlob("config " + seed), MediaType: "application/vnd.oci.image.config.v1+json"},
			Layers: []hosted.OCIDescriptor{{Digest: g.ociBlob("layer " + seed), MediaType: "application/vnd.oci.image.layer.v1.tar+gzip"}}}
	}
	for _, c := range children {
		m.Manifests = append(m.Manifests, hosted.OCIDescriptor{Digest: c, MediaType: ociManifestType, Platform: "linux/amd64"})
	}
	body, err := json.Marshal(m)
	if err != nil {
		g.t.Fatal(err)
	}
	p, err := g.svc.PublishManifest(ctx, hosted.OCIManifestUpload{Repo: g.ops.Config.Repo("images"), Image: "app", Tag: tag, Body: body,
		Manifest: m, Caller: ci})
	if err != nil {
		g.t.Fatal(err)
	}
	return p.Digest
}

// The units of an oci repo through the socket, as root (Plan S rulings
// S12, S14, S27): hold and release take <image>:<tag> or
// <image>@sha256:<hex>, surrounding space dropped and nothing else
// rewritten; the plan says the pass collects layers; `oci delete` removes
// an immutable tag, then the manifest once no tag keeps it, and refuses a
// held manifest or one an index lists; every malformed unit is refused
// naming the part that is wrong and the form; the pypi-only operations and
// tombstone rm on an oci repo, and `oci delete` on another format's, say
// what to use instead.
func TestOCIUnitEndpoints(t *testing.T) {
	g := newRig(t)
	release := g.ociPush("v1.0", "one")
	if release != g.ociPush("latest", "one") {
		t.Fatal("the same manifest pushed twice has two digests")
	}
	main := g.ociPush("main", "two")
	loose := g.ociPush("", "three")
	child := g.ociPush("", "four")
	multi := g.ociPush("multi", "", child)
	hexOf := func(d string) string { return strings.TrimPrefix(d, "sha256:") }

	// A hold by a tag answers the manifest it held (Plan S ruling S96).
	var held HoldRequest
	if err := g.post(PathHold, HoldRequest{Repo: "images", Unit: " app:main ", Reason: "legal"}, &held); err != nil {
		t.Fatal(err)
	}
	if held.Held != "app@sha256:"+strings.TrimPrefix(main, "sha256:") {
		t.Fatalf("held %+v", held)
	}
	var p hosted.RetentionPlan
	if err := g.post(PathRetentionPlan, RepoRequest{Repo: "images"}, &p); err != nil {
		t.Fatal(err)
	}
	if !p.GC {
		t.Error("the plan of an oci repo does not say that the pass collects layers")
	}
	got := map[string]string{}
	for _, d := range p.Units {
		got[d.Name] = d.Protected
	}
	want := map[string]string{
		"app:latest": "", "app:v1.0": "", "app:main": "hold: legal", "app:multi": "",
		"app@sha256:" + hexOf(loose): "", "app@sha256:" + hexOf(child): "parent index app@sha256:" + hexOf(multi),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("plan\n got %q\nwant %q", got, want)
	}
	// A hold on a tag holds its manifest: it is released by the digest too.
	if err := g.post(PathRelease, HoldRequest{Repo: "images", Unit: "app@sha256:" + hexOf(main)}, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.post(PathHold, HoldRequest{Repo: "images", Unit: "app@sha256:" + hexOf(main), Reason: "legal"}, nil); err != nil {
		t.Fatal(err)
	}

	// An immutable tag goes by an admin's delete; its manifest stays while
	// latest points to it, and goes with the last tag.
	var res OCIDeleteResult
	if err := g.post(PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: "app:v1.0"}, &res); err != nil || res != (OCIDeleteResult{Repo: "images", Unit: "app:v1.0"}) {
		t.Fatalf("delete app:v1.0: %+v %v", res, err)
	}
	if err := g.post(PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: " app:latest"}, &res); err != nil || res.Manifests != 1 || res.Unit != "app:latest" {
		t.Fatalf("delete app:latest: %+v %v", res, err)
	}
	if err := g.post(PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: "app@sha256:" + hexOf(loose)}, &res); err != nil || res.Manifests != 1 {
		t.Fatalf("delete the untagged manifest: %+v %v", res, err)
	}

	long := "app:" + strings.Repeat("a", maxOCIUnit)
	hex64 := strings.Repeat("ab", 32)
	for _, c := range []struct {
		path string
		body any
		want int
		says string
	}{
		{PathHold, HoldRequest{Repo: "images", Unit: "app", Reason: "x"}, http.StatusBadRequest, "<image>:<tag> or <image>@sha256:<hex> (app:1.2, team/app@sha256:"},
		{PathHold, HoldRequest{Repo: "images", Unit: "App:main", Reason: "x"}, http.StatusBadRequest, `"App" is not an image name`},
		{PathHold, HoldRequest{Repo: "images", Unit: "app//x:main", Reason: "x"}, http.StatusBadRequest, "is not an image name"},
		{PathHold, HoldRequest{Repo: "images", Unit: "app/x.json:main", Reason: "x"}, http.StatusBadRequest, "is not an image name"},
		{PathHold, HoldRequest{Repo: "images", Unit: "app/" + strings.Repeat("a", 251) + ":main", Reason: "x"}, http.StatusBadRequest, "at most 250 bytes"},
		{PathHold, HoldRequest{Repo: "images", Unit: "app:.x", Reason: "x"}, http.StatusBadRequest, `".x" is not a tag`},
		{PathHold, HoldRequest{Repo: "images", Unit: "app:", Reason: "x"}, http.StatusBadRequest, `"" is not a tag`},
		{PathHold, HoldRequest{Repo: "images", Unit: "app@sha512:" + hex64 + hex64, Reason: "x"}, http.StatusBadRequest, "only sha256 digests are supported"},
		{PathHold, HoldRequest{Repo: "images", Unit: "app@sha256:" + strings.ToUpper(hex64), Reason: "x"}, http.StatusBadRequest, "64 lower-case hexadecimal"},
		{PathHold, HoldRequest{Repo: "images", Unit: "app@SHA256:" + hex64, Reason: "x"}, http.StatusBadRequest, "only sha256 digests are supported"},
		{PathHold, HoldRequest{Repo: "images", Unit: long, Reason: "x"}, http.StatusBadRequest, "longer than 384 bytes"},
		{PathHold, HoldRequest{Repo: "images", Unit: "app:nope", Reason: "x"}, http.StatusNotFound, "app:nope"},
		{PathHold, HoldRequest{Repo: "images", Unit: "app@sha256:" + hex64, Reason: "x"}, http.StatusNotFound, ""},
		{PathRelease, HoldRequest{Repo: "images", Unit: "app:multi"}, http.StatusConflict, ""},
		{PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: "app:main"}, http.StatusOK, ""},
		{PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: "app@sha256:" + hexOf(main)}, http.StatusConflict, "legal"},
		{PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: "app@sha256:" + hexOf(child)}, http.StatusConflict, "index"},
		{PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: "app:gone"}, http.StatusNotFound, ""},
		{PathOCIDelete, OCIDeleteRequest{Repo: "images", Unit: "app"}, http.StatusBadRequest, "<image>:<tag>"},
		{PathOCIDelete, OCIDeleteRequest{Repo: "js", Unit: "demo@1.0.0"}, http.StatusBadRequest, "npm unpublish"},
		{PathOCIDelete, OCIDeleteRequest{Repo: "libs", Unit: "demo==1.0"}, http.StatusBadRequest, "kissmirror pypi delete"},
		{PathOCIDelete, OCIDeleteRequest{Repo: "files", Unit: "a.txt"}, http.StatusBadRequest, "HTTP DELETE"},
		{PathOCIDelete, OCIDeleteRequest{Repo: "pypi", Unit: "app:1"}, http.StatusBadRequest, "not a hosted repo"},
		{PathTombstoneRemove, TombstoneRequest{Repo: "images", Key: "app:v1.0"}, http.StatusBadRequest, "keeps no tombstones"},
		{PathYank, YankRequest{Repo: "images", Project: "app", Version: "1.0"}, http.StatusBadRequest, "kissmirror oci delete images"},
		{PathUnyank, YankRequest{Repo: "images", Project: "app", Version: "1.0"}, http.StatusBadRequest, "has no yank"},
		{PathPyPIDelete, DeleteRequest{Repo: "images", Project: "app", Version: "1.0"}, http.StatusBadRequest, "kissmirror oci delete images"},
	} {
		err := g.post(c.path, c.body, nil)
		if c.want == http.StatusOK && err != nil || c.want != http.StatusOK && (status(err) != c.want || c.says != "" && !strings.Contains(err.Error(), c.says)) {
			t.Errorf("%s %+v: %v, want %d saying %q", c.path, c.body, err, c.want, c.says)
		}
	}
	for _, d := range []string{main, child} {
		if _, err := g.st.Stat(ctx, idOf("images", hosted.OCIManifestKey("app", hexOf(d)))); err != nil {
			t.Errorf("a refused delete removed %s: %v", d, err)
		}
	}
	if _, err := g.st.Stat(ctx, idOf("images", hosted.OCIManifestKey("app", hexOf(release)))); err == nil {
		t.Error("the manifest of app:latest stayed")
	}

	// The operations are audited under the unit: the holds and the
	// release, each tag's delete, each manifest's, and the refused deletes.
	records, _, err := audit.ReadDir(ctx, filepath.Join(g.data, "audit"), audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(records)
	var ops []string
	for _, r := range records {
		switch r.Action {
		case audit.ActionHold, audit.ActionRelease, audit.ActionTagDelete, audit.ActionDelete:
			ops = append(ops, r.Action+" "+r.Result)
		}
	}
	wantOps := []string{"hold ok", "release ok", "hold ok", "tag.delete ok", "tag.delete ok", "delete ok", "delete ok",
		"tag.delete ok", "delete refused", "delete refused"}
	if !reflect.DeepEqual(ops, wantOps) {
		t.Errorf("audit %q, want %q", ops, wantOps)
	}
}
