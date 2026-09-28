//go:build crash

package crash

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The crash tests of hosted spec §12.1 for a hosted npm repo (§8.3, Plan R):
// a kill while a publish streams in commits nothing, and the client's retry
// publishes; the states a kill leaves inside a publish's commit (an object
// without its sidecar, a version without its dist-tag) and inside a
// whole-package delete (the tags gone, some versions tombstoned) are built
// on disk while nothing runs, as the raw tests build theirs, since there is
// no I/O to hold there; a deprecation made through the API outlives a kill.
// Every state leaves no dist-tag record or index row that points to nothing
// (assertNoDanglingTag), and the client's next command finishes what the
// kill cut short.

// hostedNPMRepo is the crash suite's hosted npm repo.
const hostedNPMRepo = `repos:
  js:
    type: hosted
    format: npm
`

// newHostedNPMInstance starts an instance with js and a token of a service
// account that may delete there, as a release pipeline's.
func newHostedNPMInstance(t *testing.T) (*instance, string) {
	t.Helper()
	in := newInstanceWith(t, hostedNPMRepo)
	in.start()
	in.cli("sa", "create", "ci-js", "--description", "the js pipeline")
	in.cli("group", "create", "js-publishers", "--description", "publish to js")
	in.cli("group", "grant", "js-publishers", "js", "delete")
	in.cli("sa", "groups", "ci-js", "js-publishers")
	token := strings.TrimSpace(in.cli("token", "create", "ci-js", "--name", "js pipeline", "--repos", "js"))
	if !strings.HasPrefix(token, "km_ci-js_") {
		t.Fatalf("token create printed %q, not a token", token)
	}
	return in, token
}

// npmTarball is the tarball of one version: its package.json, an index.js
// that names it, and pad random bytes, so that a large one stays large
// once compressed.
func npmTarball(t *testing.T, name, version string, pad int) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	files := []struct {
		name string
		body []byte
	}{
		{"package/package.json", []byte(fmt.Sprintf(`{"name":%q,"version":%q,"main":"index.js"}`, name, version))},
		{"package/index.js", []byte(fmt.Sprintf("module.exports = %q;\n", name+"@"+version))},
	}
	if pad > 0 {
		b := make([]byte, pad)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		files = append(files, struct {
			name string
			body []byte
		}{"package/pad.bin", b})
	}
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.body)), Typeflag: tar.TypeReg, ModTime: time.Unix(499162500, 0)}); err != nil {
			t.Fatal(err)
		}
		tw.Write(f.body)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// npmPublishBody is the body of `npm publish` of one version under tag: the
// packument with the version's manifest and the tarball as its one
// attachment, last, as npm sends it (survey §3.1).
func npmPublishBody(t *testing.T, name, version, tag string, tgz []byte) []byte {
	t.Helper()
	s512, s1 := sha512.Sum512(tgz), sha1.Sum(tgz)
	file := name[strings.LastIndexByte(name, '/')+1:] + "-" + version + ".tgz"
	doc := map[string]any{
		"_id": name, "name": name, "access": nil,
		"dist-tags": map[string]string{tag: version},
		"versions": map[string]any{version: map[string]any{
			"name": name, "version": version, "_id": name + "@" + version, "main": "index.js",
			"dist": map[string]any{
				"integrity": "sha512-" + base64.StdEncoding.EncodeToString(s512[:]), "shasum": fmt.Sprintf("%x", s1),
				"tarball": "http://registry/" + name + "/-/" + file,
			},
		}},
	}
	head, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	attach, err := json.Marshal(map[string]any{name + "-" + version + ".tgz": map[string]any{
		"content_type": "application/octet-stream", "data": base64.StdEncoding.EncodeToString(tgz), "length": len(tgz),
	}})
	if err != nil {
		t.Fatal(err)
	}
	return append(append(head[:len(head)-1], `,"_attachments":`...), append(attach, '}')...)
}

// npmPath is the path of a package's document in js, its scope's "/"
// encoded as npm sends it.
func npmPath(name string) string { return "/js/" + strings.Replace(name, "/", "%2f", 1) }

// npmPublish publishes a version and checks the 200.
func (in *instance) npmPublish(token, name, version, tag string) []byte {
	in.t.Helper()
	tgz := npmTarball(in.t, name, version, 0)
	in.expect(http.StatusOK, http.MethodPut, npmPath(name), token, npmPublishBody(in.t, name, version, tag, tgz))
	return tgz
}

// packument is a package's full packument, nil when the package answers
// 404. A 503 is the index being built after a start without one: the
// packument is asked again, for up to a minute.
func (in *instance) packument(token, name string) map[string]any {
	in.t.Helper()
	code, body := in.do(http.MethodGet, npmPath(name), token, nil)
	for deadline := time.Now().Add(time.Minute); code == http.StatusServiceUnavailable && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
		code, body = in.do(http.MethodGet, npmPath(name), token, nil)
	}
	if code == http.StatusNotFound {
		return nil
	}
	if code != http.StatusOK {
		in.t.Fatalf("GET %s answered %d: %s", name, code, body)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		in.t.Fatalf("the packument of %s: %v", name, err)
	}
	return doc
}

// versionsOf are a packument's versions, its dist-tags and its _rev.
func versionsOf(doc map[string]any) (versions map[string]map[string]any, tags map[string]string, rev string) {
	versions, tags = map[string]map[string]any{}, map[string]string{}
	for v, m := range doc["versions"].(map[string]any) {
		versions[v] = m.(map[string]any)
	}
	for tag, v := range doc["dist-tags"].(map[string]any) {
		tags[tag] = v.(string)
	}
	rev, _ = doc["_rev"].(string)
	return versions, tags, rev
}

// assertNoDanglingTag checks the dist-tags of a package where they are kept
// (Plan R ruling R45, re-review 1 M2), not in its packument, whose render
// drops a tag that points to no version it lists: with the instance
// stopped, every record under records/js/dist-tags/<package> and every
// pointer row of the index names a version whose sidecar is there and that
// has no tombstone, and the rows are the records. npm install of a tag that
// points nowhere fails. The instance is started again after. The states
// the kill tests build by hand stand for the write order (a version's
// sidecar and row before its tags' records, a delete's tags before its
// versions), which the hosted unit tests prove with failing writes.
func assertNoDanglingTag(t *testing.T, in *instance, name string) {
	t.Helper()
	in.stop()
	defer in.start()
	live := func(what, tag, v string) {
		t.Helper()
		_, sidecar, tombstone := npmPaths(in.data, name, v)
		if !exists(t, sidecar) || exists(t, tombstone) {
			t.Errorf("%s: the dist-tag %s's %s points to %s, which has no sidecar or has a tombstone", name, tag, what, v)
		}
	}
	records := map[string]string{}
	dir := filepath.Dir(distTagRecord(in.data, name, "latest"))
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range entries {
		doc, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		p, err := store.DecodePointer(doc)
		if err != nil {
			t.Fatalf("%s: the dist-tag record %s: %v", name, e.Name(), err)
		}
		records[p.Name] = p.Target
		live("record", p.Name, p.Target)
	}
	ix, err := index.Open(filepath.Join(in.data, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	rows, err := ix.Pointers("js", store.RecordDistTags, name)
	if err != nil {
		t.Fatal(err)
	}
	indexed := map[string]string{}
	for _, r := range rows {
		indexed[r.Name] = r.Target
		live("row", r.Name, r.Target)
	}
	if fmt.Sprint(indexed) != fmt.Sprint(records) {
		t.Errorf("%s: the index's dist-tags %v, the records' %v", name, indexed, records)
	}
}

func keys(m map[string]map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// npmPaths are the object, the sidecar and the tombstone of a version of a
// package of js.
func npmPaths(data, name, version string) (object, sidecar, tombstone string) {
	return hostedPaths(data, "js", hosted.NPMKey(name, version))
}

// distTagRecord is where a dist-tag of a package of js is kept (Plan R
// ruling R9).
func distTagRecord(data, name, tag string) string {
	return filepath.Join(data, "records", filepath.FromSlash(store.PointerKey("js", store.RecordDistTags, name, tag)))
}

// TestKillDuringAnNPMPublishCommitsNothing is §6.1 step 3 cut short for npm
// publish's body: the manifest is read, the tarball is being decoded into
// tmp/ when the process dies. Nothing was audited as published, nothing is
// committed, no dist-tag is set, the package answers 404; the next start
// empties tmp/, and the client's retry publishes the version whole, under
// latest.
func TestKillDuringAnNPMPublishCommitsNothing(t *testing.T) {
	in, token := newHostedNPMInstance(t)
	const name, version = "@corp/big", "1.0.0"
	key := hosted.NPMKey(name, version)
	tgz := npmTarball(t, name, version, 4<<20)
	body := npmPublishBody(t, name, version, "latest", tgz)

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPut, in.url(npmPath(name)), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth("token", token)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	// The manifest and a fifth of the tarball, then nothing: the tarball
	// is in tmp/, waiting.
	go pw.Write(body[:len(body)/5])
	eventually(t, "the publish's temporary file", func() bool { return countFiles(t, filepath.Join(in.data, "tmp")) > 0 })
	in.kill()
	pw.CloseWithError(io.ErrClosedPipe)
	<-done

	object, sidecar, tombstone := hostedPaths(in.data, "js", key)
	for what, p := range map[string]string{"object": object, "sidecar": sidecar, "tombstone": tombstone, "latest": distTagRecord(in.data, name, "latest")} {
		if exists(t, p) {
			t.Errorf("a killed publish left its %s at %s", what, p)
		}
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "js", key); n != 0 {
		t.Errorf("a killed publish was audited as published %d times", n)
	}

	in.start()
	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ holds %d files after the restart: the start does not clean up after a killed publish", n)
	}
	if doc := in.packument(token, name); doc != nil {
		t.Errorf("the package of the killed publish answers %v, want 404", doc)
	}
	in.expect(http.StatusOK, http.MethodPut, npmPath(name), token, body)
	doc := in.packument(token, name)
	versions, tags, _ := versionsOf(doc)
	if len(versions) != 1 || versions[version] == nil || tags["latest"] != version {
		t.Errorf("after the retry: versions %v, dist-tags %v", keys(versions), tags)
	}
	if got := in.expect(http.StatusOK, http.MethodGet, "/js/"+key, token, nil); got != string(tgz) {
		t.Errorf("the retried publish serves %d bytes, want the %d sent", len(got), len(tgz))
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "js", key); n != 1 {
		t.Errorf("%d publish records for the retried publish, want 1", n)
	}
}

// TestAKillInsideAnNPMPublishsCommitLeavesNoDanglingTag is the window of a
// publish's commit (§6.1 steps 5 and 6, Plan P ruling R24): the version's
// object renamed into place, neither its sidecar nor its row, and its
// dist-tag not yet written, since the tags of a publish are set once its
// version is committed (Plan R ruling R9). The client got no answer. The
// restarted instance serves the package as it was, every tag on a version
// it has; the retry publishes the version and moves the tag; an abandoned
// one is removed by reconcile after the grace, never reported as data loss.
func TestAKillInsideAnNPMPublishsCommitLeavesNoDanglingTag(t *testing.T) {
	in, token := newHostedNPMInstance(t)
	const name, abandonedName = "@corp/lib", "@corp/gone"
	in.npmPublish(token, name, "1.0.0", "latest")
	tgz := in.npmPublish(token, name, "1.1.0", "next")
	in.npmPublish(token, abandonedName, "1.0.0", "latest")
	in.stop()

	// The state of the kill: 1.1.0's object alone, and next not written.
	// The abandoned package's first version, older than the grace of
	// reconcile, with neither its sidecar nor its latest.
	object, sidecar, _ := npmPaths(in.data, name, "1.1.0")
	abandoned, abandonedSidecar, _ := npmPaths(in.data, abandonedName, "1.0.0")
	for _, p := range []string{sidecar, distTagRecord(in.data, name, "next"), abandonedSidecar, distTagRecord(in.data, abandonedName, "latest")} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(abandoned, past, past); err != nil {
		t.Fatal(err)
	}
	dropPointerRows(t, in.data, [2]string{name, "next"}, [2]string{abandonedName, "latest"})
	rebuildIndexAt(t, in.data, time.Now().Add(-3*store.OrphanGrace), "js", hosted.NPMKey(name, "1.1.0"), hosted.NPMKey(abandonedName, "1.0.0"))

	in.start()
	doc := in.packument(token, name)
	versions, tags, _ := versionsOf(doc)
	if len(versions) != 1 || versions["1.0.0"] == nil || tags["latest"] != "1.0.0" || tags["next"] != "" {
		t.Errorf("after the kill: versions %v, dist-tags %v", keys(versions), tags)
	}
	assertNoDanglingTag(t, in, name)
	if code, got := in.do(http.MethodGet, "/js/"+hosted.NPMKey(name, "1.1.0"), token, nil); code == http.StatusOK {
		t.Fatalf("a tarball without its sidecar is served: %d bytes", len(got))
	}
	if doc := in.packument(token, abandonedName); doc != nil {
		t.Errorf("the abandoned package answers %v, want 404", doc)
	}

	// npm publish again: the version lands, and so does its tag.
	in.expect(http.StatusOK, http.MethodPut, npmPath(name), token, npmPublishBody(t, name, "1.1.0", "next", tgz))
	doc = in.packument(token, name)
	versions, tags, _ = versionsOf(doc)
	if len(versions) != 2 || tags["next"] != "1.1.0" || tags["latest"] != "1.0.0" {
		t.Errorf("after the retry: versions %v, dist-tags %v", keys(versions), tags)
	}
	if got := in.expect(http.StatusOK, http.MethodGet, "/js/"+hosted.NPMKey(name, "1.1.0"), token, nil); got != string(tgz) {
		t.Errorf("the retried version serves %d bytes, want %d", len(got), len(tgz))
	}

	out := in.cli("admin", "reconcile")
	if strings.Contains(out, "hosted data loss") {
		t.Errorf("reconcile reports an unanswered publish as data loss:\n%s", out)
	}
	if exists(t, abandoned) {
		t.Errorf("reconcile kept the abandoned publish's tarball past the grace:\n%s", out)
	}
	if exists(t, object) && in.packument(token, name) == nil {
		t.Error("reconcile removed the retried version")
	}
}

// dropPointerRows removes dist-tag rows of js from the index while the
// instance is stopped, as a kill before their records leaves the index
// without them: the rows are written after the records.
func dropPointerRows(t *testing.T, data string, tags ...[2]string) {
	t.Helper()
	ix, err := index.Open(filepath.Join(data, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	for _, tag := range tags {
		if err := ix.DeletePointer("js", store.RecordDistTags, tag[0], tag[1]); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAKillBetweenAVersionAndItsDistTag is the window after a publish's
// commit and before its dist-tag's record (Plan R rulings R9, R26): the
// version is published, its tag.set audited, the tag still where it was,
// or, for a package's first version, no tag at all. The packument never
// points a tag at nothing: the tag stays on the version before, a package
// without latest gets its highest version as latest, and npm installs it.
// The client's retry is refused as a version already published, and `npm
// dist-tag add` sets the tag, as the 500 of ruling R26 says to.
func TestAKillBetweenAVersionAndItsDistTag(t *testing.T) {
	in, token := newHostedNPMInstance(t)
	const name, first = "@corp/lib", "@corp/first"
	in.npmPublish(token, name, "1.0.0", "latest")
	latest := filepath.Join(t.TempDir(), "latest.json")
	copyFile(t, distTagRecord(in.data, name, "latest"), latest)
	tgz := in.npmPublish(token, name, "1.1.0", "latest")
	in.npmPublish(token, first, "1.0.0", "latest")
	in.stop()

	// latest back on 1.0.0, as its record was before the kill; the first
	// version of the other package without any tag.
	if err := os.Rename(latest, distTagRecord(in.data, name, "latest")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(distTagRecord(in.data, first, "latest")); err != nil {
		t.Fatal(err)
	}
	removeIndex(t, in.data)

	in.start()
	doc := in.packument(token, name)
	versions, tags, rev := versionsOf(doc)
	if len(versions) != 2 || tags["latest"] != "1.0.0" {
		t.Errorf("after the kill: versions %v, dist-tags %v", keys(versions), tags)
	}
	assertNoDanglingTag(t, in, name)
	doc = in.packument(token, first)
	if _, tags, _ := versionsOf(doc); tags["latest"] != "1.0.0" {
		t.Errorf("a package whose latest was never written: dist-tags %v, want latest on its one version", tags)
	}
	assertNoDanglingTag(t, in, first)

	// The retry meets the published version; npm dist-tag add moves latest.
	body := npmPublishBody(t, name, "1.1.0", "latest", tgz)
	if code, msg := in.do(http.MethodPut, npmPath(name), token, body); code != http.StatusForbidden || !strings.Contains(msg, "You cannot publish over the previously published versions: 1.1.0.") {
		t.Errorf("the retried publish answered %d: %s", code, msg)
	}
	in.expect(http.StatusOK, http.MethodPut, "/js/-/package/"+strings.Replace(name, "/", "%2f", 1)+"/dist-tags/latest", token, []byte(`"1.1.0"`))
	_, tags, rev2 := versionsOf(in.packument(token, name))
	if tags["latest"] != "1.1.0" || rev2 == rev {
		t.Errorf("after npm dist-tag add: dist-tags %v, _rev %s (was %s)", tags, rev2, rev)
	}
	if n := audited(t, in.data, audit.ActionTagSet, audit.ResultOK, "js", name); n < 3 {
		t.Errorf("%d tag.set records of %s, want the two publishes' and the dist-tag add's", n, name)
	}
}

// TestAKillInsideAWholePackageDeleteFinishesOnTheRetry is the window of
// `npm unpublish <package> --force` (Plan R ruling R11): the package's tags
// go first, then each version, its tombstone before its object (§9.3). The
// kill leaves no tag, 1.0.0 deleted, 1.1.0's tombstone over its live
// object, 1.2.0 untouched. The restarted instance serves the versions left
// with a latest of its own and no dangling tag; the client's retry, with the
// packument's _rev, deletes the rest; and no version is published again.
func TestAKillInsideAWholePackageDeleteFinishesOnTheRetry(t *testing.T) {
	in, token := newHostedNPMInstance(t)
	const name = "@corp/lib"
	sums := map[string]string{}
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		sums[v] = sha256Of(in.npmPublish(token, name, v, "latest"))
	}
	in.expect(http.StatusOK, http.MethodPut, "/js/-/package/%40corp%2flib/dist-tags/stable", token, []byte(`"1.1.0"`))
	in.stop()

	for _, tag := range []string{"latest", "stable"} {
		if err := os.Remove(distTagRecord(in.data, name, tag)); err != nil {
			t.Fatal(err)
		}
	}
	tombstone := func(v string) {
		t.Helper()
		_, _, path := npmPaths(in.data, name, v)
		ts := store.Tombstone{Repo: "js", Key: hosted.NPMKey(name, v), DeletedAt: time.Now(), DeletedBy: store.Publisher{Actor: "ci-js"},
			SHA256: sums[v], Reason: store.TombstoneDelete}
		doc, err := ts.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, doc, 0o640); err != nil {
			t.Fatal(err)
		}
	}
	tombstone("1.0.0")
	object, sidecar, _ := npmPaths(in.data, name, "1.0.0")
	for _, p := range []string{object, sidecar} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	tombstone("1.1.0")
	removeIndex(t, in.data)

	in.start()
	doc := in.packument(token, name)
	versions, tags, rev := versionsOf(doc)
	if versions["1.0.0"] != nil || versions["1.2.0"] == nil || tags["latest"] == "" || tags["stable"] != "" {
		t.Errorf("after the kill: versions %v, dist-tags %v", keys(versions), tags)
	}
	assertNoDanglingTag(t, in, name)

	// npm unpublish --force again: a DELETE of the package at its _rev.
	in.expect(http.StatusOK, http.MethodDelete, npmPath(name)+"/-rev/"+rev, token, nil)
	if doc := in.packument(token, name); doc != nil {
		t.Errorf("after the retried unpublish the package answers %v, want 404", doc)
	}
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		object, sidecar, tombstone := npmPaths(in.data, name, v)
		if exists(t, object) || exists(t, sidecar) || !exists(t, tombstone) {
			t.Errorf("%s after the retry: object %v, sidecar %v, tombstone %v", v, exists(t, object), exists(t, sidecar), exists(t, tombstone))
		}
		body := npmPublishBody(t, name, v, "latest", npmTarball(t, name, v, 0))
		if code, msg := in.do(http.MethodPut, npmPath(name), token, body); code != http.StatusForbidden || !strings.Contains(msg, "npm versions are never reused") {
			t.Errorf("%s published again answered %d: %s", v, code, msg)
		}
	}
	if n := audited(t, in.data, audit.ActionDelete, audit.ResultOK, "js", hosted.NPMKey(name, "1.2.0")); n != 1 {
		t.Errorf("%d delete records of 1.2.0, want 1", n)
	}
}

// TestADeprecationOutlivesAKill: npm deprecate's metadata PUT (Plan R
// ruling R10) is answered once the version's sidecar holds the message, so
// a kill right after it keeps the deprecation, which the restarted
// instance's packument shows, and a rebuilt index too; npm undeprecate then
// clears it the same way.
func TestADeprecationOutlivesAKill(t *testing.T) {
	in, token := newHostedNPMInstance(t)
	const name = "@corp/lib"
	in.npmPublish(token, name, "1.0.0", "latest")
	in.npmPublish(token, name, "1.1.0", "latest")
	setDeprecated := func(message string) {
		t.Helper()
		doc := in.packument(token, name)
		doc["versions"].(map[string]any)["1.0.0"].(map[string]any)["deprecated"] = message
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		in.expect(http.StatusOK, http.MethodPut, npmPath(name), token, body)
	}
	deprecated := func() (any, any) {
		t.Helper()
		versions, _, _ := versionsOf(in.packument(token, name))
		return versions["1.0.0"]["deprecated"], versions["1.1.0"]["deprecated"]
	}

	setDeprecated("CVE-2026-1234: use 1.1.0")
	in.kill()
	in.start()
	if old, cur := deprecated(); old != "CVE-2026-1234: use 1.1.0" || cur != nil {
		t.Errorf("after a kill: 1.0.0 deprecated %v, 1.1.0 %v", old, cur)
	}
	in.stop()
	removeIndex(t, in.data)
	in.start()
	if old, _ := deprecated(); old != "CVE-2026-1234: use 1.1.0" {
		t.Errorf("after a rebuild of the index: 1.0.0 deprecated %v", old)
	}
	if n := audited(t, in.data, audit.ActionDeprecate, audit.ResultOK, "js", hosted.NPMUnit(name, "1.0.0")); n != 1 {
		t.Errorf("%d deprecate records, want 1", n)
	}

	setDeprecated("")
	in.kill()
	in.start()
	if old, _ := deprecated(); old != nil {
		t.Errorf("after npm undeprecate and a kill: 1.0.0 deprecated %v", old)
	}
}

// TestTheHostedGuidesNPMSnippet runs the Hosted guide's hosted.npm snippet
// as it stands (Plan R ruling R17) against a repo that holds @corp/lib
// 1.2.0 and whose 1.3.0 was unpublished: 1.2.0 is held, so that neither a
// token that may delete nor retention removes it, and 1.3.0's tombstone is
// lifted, so that it is published again.
func TestTheHostedGuidesNPMSnippet(t *testing.T) {
	in, token := newHostedNPMInstance(t)
	const name = "@corp/lib"
	in.npmPublish(token, name, "1.2.0", "latest")
	in.npmPublish(token, name, "1.3.0", "latest")
	doc := in.packument(token, name)
	_, _, rev := versionsOf(doc)
	delete(doc["versions"].(map[string]any), "1.3.0")
	delete(doc["time"].(map[string]any), "1.3.0")
	doc["dist-tags"] = map[string]string{"latest": "1.2.0"}
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	in.expect(http.StatusOK, http.MethodPut, npmPath(name)+"/-rev/"+rev, token, body)

	out := in.snippet("hosted.npm", "--admin http://"+in.admin)
	if !strings.Contains(out, "@corp/lib@1.2.0") {
		t.Errorf("the retention plan in the snippet's output:\n%s", out)
	}
	for _, c := range []struct{ action, key string }{
		{audit.ActionHold, hosted.NPMUnit(name, "1.2.0")},
		{audit.ActionTombstoneRemove, hosted.NPMKey(name, "1.3.0")},
	} {
		if n := audited(t, in.data, c.action, audit.ResultOK, "js", c.key); n != 1 {
			t.Errorf("%d %s records of %s, want 1", n, c.action, c.key)
		}
	}
	if plan := in.cli("retention", "plan", "js"); !strings.Contains(plan, "@corp/lib@1.2.0") || !strings.Contains(plan, "shipped to customer X") {
		t.Errorf("the retention plan:\n%s", plan)
	}

	// The held version: npm unpublish of it, with a token that may delete,
	// answers 409 with the hold's reason.
	doc = in.packument(token, name)
	_, _, rev = versionsOf(doc)
	if code, msg := in.do(http.MethodDelete, npmPath(name)+"/-rev/"+rev, token, nil); code != http.StatusConflict || !strings.Contains(msg, "shipped to customer X") {
		t.Errorf("an unpublish of the held package answered %d: %s", code, msg)
	}

	// 1.3.0, its tombstone lifted, is published again.
	in.npmPublish(token, name, "1.3.0", "latest")
	if versions, tags, _ := versionsOf(in.packument(token, name)); len(versions) != 2 || tags["latest"] != "1.3.0" {
		t.Errorf("after 1.3.0 again: versions %v, dist-tags %v", keys(versions), tags)
	}
}
