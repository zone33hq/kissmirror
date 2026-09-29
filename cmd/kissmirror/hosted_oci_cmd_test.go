package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	cfgpkg "github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
)

// The plan's table of an oci repo (Plan S rulings S6, S12, S13) has a KIND
// column, tag or untagged, and says after its totals that the pass also
// removes layers, which it does not preview; a raw repo's table has
// neither, and a frozen oci repo's does not promise a collection.
func TestPrintPlanOfAnOCIRepo(t *testing.T) {
	at := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	digest := "team/app@sha256:" + strings.Repeat("a", 64)
	p := hosted.RetentionPlan{Repo: "images", At: at, Total: 2, GC: true, Units: []hosted.Decision{
		{Unit: hosted.Unit{Name: "team/app:1.2", Time: at.AddDate(0, 0, -3), Protected: "hold: prod"}, Reason: "kept: hold: prod"},
		{Unit: hosted.Unit{Name: digest, Time: at.AddDate(0, 0, -9), Untagged: true}, Delete: true, Rule: 1, Reason: "delete: rule 1, untagged for 9 days"},
	}}
	var out bytes.Buffer
	printPlan(&out, p)
	lines := strings.Split(out.String(), "\n")
	for i, want := range [][]string{
		{"UNIT", "DECISION", "KIND", "REASON"},
		{"team/app:1.2 ", "3d", "keep", " tag ", "kept: hold: prod"},
		{digest + " ", "9d", "delete", " untagged ", "delete: rule 1, untagged for 9 days"},
		{"2 units"},
		{"the plan does not preview them", "24 h after their upload at the earliest"},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i], w) {
				t.Errorf("line %d has no %q:\n%s", i, w, out.String())
			}
		}
	}
	for _, c := range []hosted.RetentionPlan{
		{Repo: "files", At: at, Total: 1, Units: []hosted.Decision{{Unit: hosted.Unit{Name: "a:b", Time: at}, Reason: "kept: no rule matches"}}},
		{Repo: "images", At: at, GC: true, Frozen: true},
	} {
		out.Reset()
		printPlan(&out, c)
		if strings.Contains(out.String(), "KIND") != c.GC || strings.Contains(out.String(), "layers") {
			t.Errorf("%s (frozen %v):\n%s", c.Repo, c.Frozen, out.String())
		}
	}
}

// The unit commands of an oci repo against a running instance, as root
// through the socket (Plan S rulings S12, S14, S27): the plan lists each
// tag and each untagged manifest with its kind; hold and release take a
// tag unit; `oci delete` removes an immutable tag, then the manifest with
// its last tag, and refuses a held one; a pass run says what the blob
// collection removed; a malformed unit, tombstone rm and a pypi command on
// the oci repo are refused with what to do. Every change is in the audit
// log. The manifests are published through the hosted service itself: the
// push is the oci format's, tested with it.
func TestOCIUnitCommandsAgainstARunningInstance(t *testing.T) {
	data := t.TempDir()
	config := fmt.Sprintf(`listen: "127.0.0.1:0"
admin_listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  images:
    type: hosted
    format: oci
    immutable_tags: "v.*"
`, data)
	var svc *hosted.Service
	var images *cfgpkg.Repo
	in := startServeHooks(t, data, config, serveHooks{hosted: func(s *hosted.Service, cfg *cfgpkg.Config) { svc, images = s, cfg.Repo("images") }})
	ci := authz.Caller{Principal: auth.Principal{Name: "ci-build", Kind: auth.KindServiceAccount}, Via: audit.ViaAPI, IP: "127.0.0.1"}
	blob := func(body string) string {
		sum := sha256.Sum256([]byte(body))
		d := "sha256:" + hex.EncodeToString(sum[:])
		if _, err := svc.PublishBlob(context.Background(), hosted.OCIBlobUpload{Repo: images, Digest: d, Body: strings.NewReader(body),
			Length: int64(len(body)), Caller: ci}); err != nil && !errors.Is(err, hosted.ErrIdentical) {
			t.Fatalf("blob: %v", err)
		}
		return d
	}
	push := func(tag, seed string) string {
		m := hosted.OCIManifest{MediaType: "application/vnd.oci.image.manifest.v1+json",
			Config: hosted.OCIDescriptor{Digest: blob("config " + seed), MediaType: "application/vnd.oci.image.config.v1+json"},
			Layers: []hosted.OCIDescriptor{{Digest: blob("layer " + seed), MediaType: "application/vnd.oci.image.layer.v1.tar+gzip"}}}
		body, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		p, err := svc.PublishManifest(context.Background(), hosted.OCIManifestUpload{Repo: images, Image: "team/app", Tag: tag, Body: body,
			Manifest: m, Caller: ci})
		if err != nil {
			t.Fatalf("push %s: %v", tag, err)
		}
		return p.Digest
	}
	release := push("v1.2", "one")
	push("latest", "one")
	loose := push("", "two")
	blob("an orphan layer")

	// The plan reads the index, which the instance builds as it starts.
	var plan string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		code, out, errs := authRun(in, "retention", "plan", "images")
		if code == 0 {
			plan = out
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retention plan: %d %s", code, errs)
		}
	}
	for _, want := range []string{"KIND", "team/app:latest ", "team/app:v1.2 ", " tag ", "team/app@" + loose + " ", " untagged ",
		"3 units, ", "the plan does not preview them"} {
		if !strings.Contains(plan, want) {
			t.Errorf("the plan does not say %q:\n%s", want, plan)
		}
	}
	if code, _, errs := authRun(in, "hold", "images", "team/app:latest", "--reason", "running in production"); code != 0 {
		t.Fatalf("hold: %d %s", code, errs)
	}
	if _, out, _ := authRun(in, "retention", "plan", "images"); !strings.Contains(out, "kept: hold: running in production") {
		t.Errorf("the plan does not show the hold:\n%s", out)
	}
	// The immutable tag goes; the manifest stays with latest, which is
	// held, and cannot be deleted by its digest.
	if code, _, errs := authRun(in, "oci", "delete", "images", "team/app:v1.2"); code != 0 ||
		!strings.Contains(errs, "team/app:v1.2 in images is deleted (its manifest stays: another tag, an index, its subject or a hold keeps it)") {
		t.Fatalf("oci delete of the immutable tag: %d %s", code, errs)
	}
	if code, _, errs := authRun(in, "oci", "delete", "images", "team/app@"+release); code != 1 || !strings.Contains(errs, "running in production") {
		t.Errorf("oci delete of a held manifest: %d %s", code, errs)
	}
	if code, _, errs := authRun(in, "release", "images", "team/app:latest"); code != 0 {
		t.Fatalf("release: %d %s", code, errs)
	}
	if code, _, errs := authRun(in, "oci", "delete", "images", "team/app:latest"); code != 0 || !strings.Contains(errs, "is deleted (1 manifest)") {
		t.Fatalf("oci delete of the last tag: %d %s", code, errs)
	}
	// A pass collects nothing within the day: the layers' grace.
	if code, out, errs := authRun(in, "retention", "run", "images"); code != 0 || !strings.Contains(out, "collected 0 layers (0 B) no manifest references") {
		t.Errorf("retention run: %d %q %s", code, out, errs)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"hold", "images", "team/app", "--reason", "x"}, "an oci unit is <image>:<tag> or <image>@sha256:<hex> (app:1.2, team/app@sha256:"},
		{[]string{"hold", "images", "Team/app:1", "--reason", "x"}, `"Team/app" is not an image name`},
		{[]string{"oci", "delete", "images", "team/app@sha512:" + strings.Repeat("ab", 64)}, "only sha256 digests are supported"},
		{[]string{"oci", "delete", "images", "team/app:gone"}, "not found"},
		{[]string{"tombstone", "rm", "images", "team/app:v1.2"}, "keeps no tombstones"},
		{[]string{"pypi", "yank", "images", "team/app", "1.2"}, "kissmirror oci delete images <image>:<tag>"},
	} {
		if code, _, errs := authRun(in, c.args...); code != 1 || !strings.Contains(errs, c.want) {
			t.Errorf("%v: %d %q, want %q", c.args, code, errs, c.want)
		}
	}
	in.stop()

	var got []string
	for _, r := range auditOf(t, data) {
		switch r.Action {
		case audit.ActionHold, audit.ActionRelease, audit.ActionTagDelete, audit.ActionDelete:
			if r.Actor != "root" || r.Target != "repo:images" {
				t.Errorf("record %+v", r)
			}
			got = append(got, r.Action+" "+r.Result)
		}
	}
	if want := "hold ok|tag.delete ok|delete refused|release ok|tag.delete ok|delete ok"; strings.Join(got, "|") != want {
		t.Errorf("audit %q, want %q", strings.Join(got, "|"), want)
	}
}
