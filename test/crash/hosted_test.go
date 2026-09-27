//go:build crash

package crash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/guides"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The crash tests of hosted spec §12.1 for the upload path of §6.1 and the
// delete of §9.3, on a hosted raw repo. A hosted object is an original: no
// kill may leave the mirror serving bytes it was not given whole, and none
// may lose a file whose publish was answered. Where a window has I/O to
// hold (the body), the process is killed in it; where it is a few
// microseconds of work between two renames, the state it leaves is built on
// disk while nothing runs, as TestKillDuringAReplace... does for the proxy.

// hostedRepos are the crash suite's hosted repos: tools as configured
// (immutable) and tools-ow with overwrite.
const hostedRepos = `repos:
  tools:
    type: hosted
    format: raw
  tools-ow:
    type: hosted
    format: raw
    overwrite: true
`

// newHostedInstance starts an instance with the hosted repos and a token
// that may publish to tools, made by running the Hosted guide's
// hosted.token snippet as it stands (Plan P ruling R23), and grants the
// same service account delete on both repos.
func newHostedInstance(t *testing.T) (*instance, string) {
	t.Helper()
	in := newInstanceWith(t, hostedRepos)
	in.start()
	token := strings.TrimSpace(in.snippet("hosted.token", "--admin http://"+in.admin))
	if !strings.HasPrefix(token, "km_ci-tools_") {
		t.Fatalf("the hosted.token snippet printed %q, not a token", token)
	}
	in.cli("group", "grant", "tools-publishers", "tools", "delete")
	in.cli("group", "grant", "tools-publishers", "tools-ow", "delete")
	return in, token
}

// snippet runs one snippet of the Hosted guide with sh -e, as it stands,
// and returns its standard output. `kissmirror` in it is this build, with
// flags appended (the admin listener, the case-insensitive test directory);
// env adds variables the snippet reads, as a user's shell would hold them.
func (in *instance) snippet(id, flags string, env ...string) string {
	in.t.Helper()
	g, err := guides.HostedGuide(guides.Data{Host: in.url("")})
	if err != nil {
		in.t.Fatal(err)
	}
	var body string
	for _, s := range g.Snippets {
		if s.ID == id {
			body = s.Body
		}
	}
	if body == "" {
		in.t.Fatalf("the Hosted guide has no snippet %s", id)
	}
	prelude := fmt.Sprintf("kissmirror() { %q \"$@\" %s; }\n", in.bin, flags)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-e", "-c", prelude+body)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		in.t.Fatalf("snippet %s: %v\n%s", id, err, stderr.String())
	}
	return stdout.String()
}

// cli runs one command of this build against the running instance's admin
// listener.
func (in *instance) cli(args ...string) string {
	in.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, in.bin, append(args, "--admin", "http://"+in.admin)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		in.t.Fatalf("kissmirror %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}

// do sends one request with the token and returns the status and the body.
func (in *instance) do(method, path, token string, body []byte) (int, string) {
	in.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, in.url(path), rd)
	if err != nil {
		in.t.Fatal(err)
	}
	req.SetBasicAuth("token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		in.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		in.t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, string(b)
}

// expect is do with the status it must answer.
func (in *instance) expect(want int, method, path, token string, body []byte) string {
	in.t.Helper()
	code, got := in.do(method, path, token, body)
	if code != want {
		in.t.Fatalf("%s %s answered %d, want %d: %s", method, path, code, want, got)
	}
	return got
}

// hostedPaths are the object, the sidecar and the tombstone record of a key
// of a hosted repo, where hosted spec §5.1 puts them.
func hostedPaths(data, repo, key string) (object, sidecar, tombstone string) {
	id := store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: key}
	return filepath.Join(data, "objects", repo, id.Upstream, filepath.FromSlash(key)),
		filepath.Join(data, "meta", repo, id.Upstream, filepath.FromSlash(key)+".json"),
		filepath.Join(data, "records", filepath.FromSlash(store.TombstoneKey(repo, key)))
}

// audited counts the records of one action, result and key in the
// instance's audit log.
func audited(t *testing.T, data, action, result, repo, key string) int {
	t.Helper()
	n := 0
	for cursor := ""; ; {
		recs, next, err := audit.ReadDir(context.Background(), filepath.Join(data, "audit"),
			audit.Query{Action: action, Result: result, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			if r.Target == "repo:"+repo && r.Detail["key"] == key {
				n++
			}
		}
		if next == "" {
			return n
		}
		cursor = next
	}
}

// TestKillDuringAnUploadCommitsNothing is §6.1 step 3 cut short: the body
// is streaming into tmp/ when the process dies. Nothing was audited as
// published, nothing is committed, no tombstone is written; the next start
// empties tmp/, and the client's retry publishes the file whole.
func TestKillDuringAnUploadCommitsNothing(t *testing.T) {
	in, token := newHostedInstance(t)
	const key = "builds/app-1.0.bin"
	full := fillBytes('h', 4<<20)

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPut, in.url("/tools/"+key), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(full))
	req.SetBasicAuth("token", token)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	// A quarter of the body, then nothing: the upload is in tmp/, waiting.
	go pw.Write(full[:1<<20])
	eventually(t, "the upload's temporary file", func() bool { return countFiles(t, filepath.Join(in.data, "tmp")) > 0 })
	in.kill()
	pw.CloseWithError(io.ErrClosedPipe)
	<-done

	object, sidecar, tombstone := hostedPaths(in.data, "tools", key)
	for what, p := range map[string]string{"object": object, "sidecar": sidecar, "tombstone": tombstone} {
		if exists(t, p) {
			t.Errorf("a killed upload left its %s at %s", what, p)
		}
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "tools", key); n != 0 {
		t.Errorf("a killed upload was audited as published %d times", n)
	}

	in.start()
	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ holds %d files after the restart: the start does not clean up after a killed upload", n)
	}
	if code, _ := in.do(http.MethodGet, "/tools/"+key, token, nil); code != http.StatusNotFound {
		t.Errorf("GET of the killed upload answered %d, want 404", code)
	}
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+key, token, full)
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools/"+key, token, nil); got != string(full) {
		t.Errorf("the retried upload serves %d bytes, want the %d sent", len(got), len(full))
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "tools", key); n != 1 {
		t.Errorf("%d publish records for the retried upload, want 1", n)
	}
}

// TestAKillInsideTheCommitIsAnUnansweredUpload is the window between the
// audit record and the end of the commit (§6.1 steps 5 and 6). There is no
// I/O to hold there, so no test hook: the commit's own renames are a few
// microseconds apart, and the commit runs without the request's context, so
// a client that leaves does not stop it. The worst state a kill leaves is
// built on disk instead: the publish record, the object renamed into place,
// and neither its sidecar nor an index row (a hosted commit renames the
// object first, the sidecar next, the row last: Plan P ruling R24). The
// client got no answer. The restarted instance must serve nothing it was not
// given whole, the client's retry must publish, and an upload nobody
// retries is removed by reconcile after the grace, never reported as data
// loss (hosted spec §11).
func TestAKillInsideTheCommitIsAnUnansweredUpload(t *testing.T) {
	in, token := newHostedInstance(t)
	const retried, abandoned = "builds/app-2.0.bin", "builds/app-2.1.bin"
	body := fillBytes('c', 256<<10)
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+retried, token, body)
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+abandoned, token, body)
	in.stop()

	for _, key := range []string{retried, abandoned} {
		object, sidecar, _ := hostedPaths(in.data, "tools", key)
		if !exists(t, object) {
			t.Fatalf("no object at %s", object)
		}
		if err := os.Remove(sidecar); err != nil {
			t.Fatal(err)
		}
	}
	// The abandoned upload is older than the grace of reconcile (core §9.3),
	// and newer than the index, which knew the store before it arrived: an
	// index built three hours ago, without the rows the kill never wrote.
	// Bytes older than the index would be kept (Plan P final review I1).
	abandonedObject, _, _ := hostedPaths(in.data, "tools", abandoned)
	past := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(abandonedObject, past, past); err != nil {
		t.Fatal(err)
	}
	rebuildIndexAt(t, in.data, time.Now().Add(-3*store.OrphanGrace), "tools", retried, abandoned)

	in.start()
	for _, key := range []string{retried, abandoned} {
		if code, got := in.do(http.MethodGet, "/tools/"+key, token, nil); code == http.StatusOK {
			t.Fatalf("an object without its sidecar is served: %d bytes", len(got))
		}
	}
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+retried, token, body)
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools/"+retried, token, nil); got != string(body) {
		t.Errorf("the retried upload serves %d bytes, want %d", len(got), len(body))
	}

	out := in.cli("admin", "reconcile")
	if strings.Contains(out, "hosted data loss") {
		t.Errorf("reconcile reports an unanswered upload as data loss:\n%s", out)
	}
	if exists(t, abandonedObject) {
		t.Errorf("reconcile kept the abandoned upload's object past the grace:\n%s", out)
	}
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools/"+retried, token, nil); got != string(body) {
		t.Errorf("after reconcile the retried upload serves %d bytes", len(got))
	}
}

// TestAKillInsideAnOverwriteNeverServesTheOldBytes is the same window for
// an overwrite (overwrite: true): the new bytes are renamed into place, the
// old sidecar still describes the old ones (Plan P ruling R24). What the
// sidecar describes is not what the file holds, so the file must not be
// served, never under the old sha256; the client's retry replaces the pair,
// audited as an overwrite of what the sidecar described (Plan P ruling R25).
func TestAKillInsideAnOverwriteNeverServesTheOldBytes(t *testing.T) {
	in, token := newHostedInstance(t)
	token = strings.TrimSpace(in.cli("token", "create", "ci-tools", "--repos", "tools-ow"))
	const key = "app/latest.bin"
	v1, v2 := fillBytes('1', 64<<10), fillBytes('2', 64<<10) // the same size: the stamp's time decides
	in.expect(http.StatusCreated, http.MethodPut, "/tools-ow/"+key, token, v1)
	_, sidecar, _ := hostedPaths(in.data, "tools-ow", key)
	oldSidecar := filepath.Join(t.TempDir(), "v1.json")
	copyFile(t, sidecar, oldSidecar)
	in.expect(http.StatusCreated, http.MethodPut, "/tools-ow/"+key, token, v2)
	in.stop()

	// The new bytes under the old sidecar.
	if err := os.Rename(oldSidecar, sidecar); err != nil {
		t.Fatal(err)
	}
	removeIndex(t, in.data)
	in.start()
	req, err := http.NewRequest(http.MethodGet, in.url("/tools-ow/"+key), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatalf("the new bytes are served under the old sidecar (ETag %s, %d bytes)", resp.Header.Get("ETag"), len(got))
	}

	// The retry of the overwrite lands, and says what it replaced.
	in.expect(http.StatusCreated, http.MethodPut, "/tools-ow/"+key, token, v2)
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools-ow/"+key, token, nil); got != string(v2) {
		t.Fatalf("after the retry GET answers %d bytes that are not v2", len(got))
	}
	recs, _, err := audit.ReadDir(context.Background(), filepath.Join(in.data, "audit"), audit.Query{Action: audit.ActionOverwrite})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range recs {
		if r.Detail["key"] == key && r.Detail["undescribed"] == true && r.Detail["old_sha256"] == sha256Of(v1) {
			found = true
		}
	}
	if !found {
		t.Errorf("no overwrite record of the undescribed pair with the old sha256: %+v", recs)
	}
}

// TestAKillInsideADeleteLeavesATombstoneOverALiveObject is the window of
// §9.3 between the tombstone and the removal of the object: the delete
// writes the tombstone first, so a kill there leaves a tombstone over a
// file that is still whole. That blocks the name's reuse and loses nothing;
// the delete, sent again, finishes.
func TestAKillInsideADeleteLeavesATombstoneOverALiveObject(t *testing.T) {
	in, token := newHostedInstance(t)
	const key = "builds/app-3.0.bin"
	body := fillBytes('d', 32<<10)
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+key, token, body)
	in.stop()

	_, _, tombstone := hostedPaths(in.data, "tools", key)
	ts := store.Tombstone{Repo: "tools", Key: key, DeletedAt: time.Now(), DeletedBy: store.Publisher{Actor: "ci-tools"},
		SHA256: sha256Of(body), Reason: store.TombstoneDelete}
	doc, err := ts.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(tombstone), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tombstone, doc, 0o640); err != nil {
		t.Fatal(err)
	}
	removeIndex(t, in.data)

	in.start()
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools/"+key, token, nil); got != string(body) {
		t.Errorf("the live object serves %d bytes, want %d", len(got), len(body))
	}
	if code, msg := in.do(http.MethodPut, "/tools/"+key, token, fillBytes('e', 32<<10)); code != http.StatusConflict || !strings.Contains(msg, "tombstone") {
		t.Errorf("a new upload over the tombstone answered %d: %s", code, msg)
	}
	in.expect(http.StatusNoContent, http.MethodDelete, "/tools/"+key, token, nil)
	if code, _ := in.do(http.MethodGet, "/tools/"+key, token, nil); code != http.StatusNotFound {
		t.Errorf("after the delete, GET answered %d", code)
	}
	if !exists(t, tombstone) {
		t.Error("the finished delete removed the tombstone")
	}
}

// TestHostedBackupAndRestore runs the Hosted guide's backup and restore
// snippets as they stand (Plan P ruling R23), with the data directory and
// the backup's in the variables they read: a published file comes back
// whole, its tombstone still stands, and the token still works, since
// auth/ is part of the copy.
func TestHostedBackupAndRestore(t *testing.T) {
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("rsync is not on PATH")
	}
	in, token := newHostedInstance(t)
	kept, gone := "releases/tool-1.0.tar.gz", "releases/tool-0.9.tar.gz"
	body := fillBytes('k', 128<<10)
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+kept, token, body)
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+gone, token, fillBytes('g', 1<<10))
	in.expect(http.StatusNoContent, http.MethodDelete, "/tools/"+gone, token, nil)

	backup := filepath.Join(t.TempDir(), "backup")
	vars := []string{"DATA=" + in.data, "BACKUP=" + backup}
	// Taken while the instance runs, as the guide allows.
	in.snippet("hosted.backup", "", vars...)
	in.stop()
	for _, p := range []string{"tmp", "index.sqlite"} {
		if exists(t, filepath.Join(backup, p)) {
			t.Errorf("the backup holds %s", p)
		}
	}
	if err := os.RemoveAll(in.data); err != nil {
		t.Fatal(err)
	}
	// The data directory is on a case-insensitive filesystem on macOS: the
	// flag the whole suite runs with.
	in.snippet("hosted.restore", "--allow-case-insensitive-fs", vars...)

	in.start()
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools/"+kept, token, nil); got != string(body) {
		t.Errorf("the restored file serves %d bytes, want %d", len(got), len(body))
	}
	if code, msg := in.do(http.MethodPut, "/tools/"+gone, token, fillBytes('g', 1<<10)); code != http.StatusConflict || !strings.Contains(msg, "tombstone") {
		t.Errorf("the restored tombstone does not stand: %d %s", code, msg)
	}
	var list struct {
		Entries []struct{ Name string } `json:"entries"`
	}
	req, _ := http.NewRequest(http.MethodGet, in.url("/tools/releases/"), nil)
	req.SetBasicAuth("token", token)
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil || len(list.Entries) != 1 || list.Entries[0].Name != "tool-1.0.tar.gz" {
		t.Errorf("the rebuilt listing: %+v, %v", list, err)
	}
}

// rebuildIndexAt stands for an index built at the given time, while the
// instance is stopped: the rows of the keys go, as if never written, and a
// rebuild of the store records that time as its build (index.BuiltAt).
func rebuildIndexAt(t *testing.T, data string, at time.Time, repo string, keys ...string) {
	t.Helper()
	st, err := store.OpenFS(data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ix, err := index.Open(filepath.Join(data, index.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	for _, key := range keys {
		if err := ix.Delete(repo, store.HostedUpstream, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ix.Rebuild(context.Background(), st, at); err != nil {
		t.Fatal(err)
	}
}

// TestAPublishedObjectThatLostItsSidecarSurvivesARebuild is a published
// original whose sidecar is lost, then the index too: the rebuild at the
// next start cannot index it, and it has neither sidecar nor row, the shape
// of an unanswered upload. It is older than the index, so reconcile keeps
// its bytes and reports it, and a copy of the sidecar from a backup brings
// it back (Plan P final review I1).
func TestAPublishedObjectThatLostItsSidecarSurvivesARebuild(t *testing.T) {
	in, token := newHostedInstance(t)
	const key = "releases/app-4.0.bin"
	body := fillBytes('p', 64<<10)
	in.expect(http.StatusCreated, http.MethodPut, "/tools/"+key, token, body)
	in.stop()

	object, sidecar, _ := hostedPaths(in.data, "tools", key)
	backup := filepath.Join(t.TempDir(), "sidecar.json")
	copyFile(t, sidecar, backup)
	stamp, err := os.Stat(object)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-2 * store.OrphanGrace)
	if err := os.Chtimes(object, past, past); err != nil {
		t.Fatal(err)
	}
	removeIndex(t, in.data)

	in.start()
	out := in.cli("admin", "reconcile")
	if !strings.Contains(out, "kept 1 hosted objects that lost their sidecar") {
		t.Errorf("reconcile does not report the object that lost its sidecar:\n%s", out)
	}
	if strings.Contains(out, "hosted data loss") {
		t.Errorf("reconcile reports present bytes as data loss:\n%s", out)
	}
	if !exists(t, object) {
		t.Fatalf("reconcile removed a published original after a rebuild:\n%s", out)
	}
	in.cli("admin", "reconcile") // a second pass keeps it too
	if !exists(t, object) {
		t.Fatal("the second pass removed it")
	}

	// The pair restored from a backup that kept its times (rsync -a): the
	// sidecar, and the object's time back at its stamp.
	in.stop()
	if err := os.Rename(backup, sidecar); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(object, stamp.ModTime(), stamp.ModTime()); err != nil {
		t.Fatal(err)
	}
	in.start()
	if got := in.expect(http.StatusOK, http.MethodGet, "/tools/"+key, token, nil); got != string(body) {
		t.Errorf("the restored object serves %d bytes, want %d", len(got), len(body))
	}
}

// removeIndex deletes the SQLite index and its journal: what a crash before
// the index write leaves is at most a missing row, and a start without an
// index rebuilds it from the store, records/ included.
func removeIndex(t *testing.T, data string) {
	t.Helper()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(filepath.Join(data, "index.sqlite"+suffix)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

// copyFile copies a file with its modification time.
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(to, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
}
