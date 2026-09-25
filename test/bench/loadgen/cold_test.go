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
