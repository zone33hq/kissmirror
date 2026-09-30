//go:build crash

package crash

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/audit"
)

// The crash tests of hosted spec §12.1 for a hosted pypi repo (§8.2): a kill
// while the legacy upload form streams in commits nothing, and the client's
// retry publishes; a yank made through the CLI outlives a kill.

// hostedPyPIRepo is the crash suite's hosted pypi repo.
const hostedPyPIRepo = `repos:
  libs:
    type: hosted
    format: pypi
`

// newHostedPyPIInstance starts an instance with libs and a token of a
// service account that may publish there.
func newHostedPyPIInstance(t *testing.T) (*instance, string) {
	t.Helper()
	in := newInstanceWith(t, hostedPyPIRepo)
	in.start()
	in.cli("sa", "create", "ci-libs", "--description", "the libs pipeline")
	in.cli("group", "create", "libs-publishers", "--description", "publish to libs")
	in.cli("group", "grant", "libs-publishers", "libs", "write")
	in.cli("sa", "groups", "ci-libs", "libs-publishers")
	token := strings.TrimSpace(in.cli("token", "create", "ci-libs", "--name", "libs pipeline", "--repos", "libs"))
	if !strings.HasPrefix(token, "km_ci-libs_") {
		t.Fatalf("token create printed %q, not a token", token)
	}
	return in, token
}

// crashWheel is a wheel of demo 1.0 with pad bytes stored uncompressed
// beside its METADATA, so that its upload takes a while to stream.
func crashWheel(t *testing.T, pad int) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	for _, f := range []struct {
		name string
		body []byte
	}{
		{"demo/__init__.py", []byte("__version__ = \"1.0\"\n")},
		{"demo/pad.bin", fillBytes('w', pad)},
		{"demo-1.0.dist-info/METADATA", []byte("Metadata-Version: 2.1\nName: demo\nVersion: 1.0\nRequires-Python: >=3.8\n")},
		{"demo-1.0.dist-info/WHEEL", []byte("Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n")},
		{"demo-1.0.dist-info/RECORD", nil},
	} {
		w, err := z.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		w.Write(f.body)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// uploadForm is the legacy upload form twine sends for one file: the fields,
// then the file, last (hosted spec §8.2, Plan Q ruling Q7).
func uploadForm(t *testing.T, filename string, file []byte) (contentType string, body []byte) {
	t.Helper()
	return distForm(t, "demo", "1.0", "bdist_wheel", filename, file)
}

// distForm is the upload form of one file of any project, version and
// filetype (bdist_wheel or sdist).
func distForm(t *testing.T, project, version, filetype, filename string, file []byte) (contentType string, body []byte) {
	t.Helper()
	var buf bytes.Buffer
	m := multipart.NewWriter(&buf)
	sum := sha256.Sum256(file)
	pyversion := "py3"
	if filetype == "sdist" {
		pyversion = "source"
	}
	for _, f := range [][2]string{
		{":action", "file_upload"}, {"protocol_version", "1"}, {"metadata_version", "2.1"},
		{"name", project}, {"version", version}, {"filetype", filetype}, {"pyversion", pyversion},
		{"sha256_digest", hex.EncodeToString(sum[:])},
	} {
		if err := m.WriteField(f[0], f[1]); err != nil {
			t.Fatal(err)
		}
	}
	w, err := m.CreateFormFile("content", filename)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(file)
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	return m.FormDataContentType(), buf.Bytes()
}

// post sends a whole upload form and returns the status and the body.
func (in *instance) post(path, token, contentType string, body []byte) (int, string) {
	in.t.Helper()
	req, err := http.NewRequest(http.MethodPost, in.url(path), bytes.NewReader(body))
	if err != nil {
		in.t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.SetBasicAuth("__token__", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		in.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// projectFiles reads a project's PEP 691 page: each file's name and whether
// it is yanked. A page that is not there is nil.
func (in *instance) projectFiles(token, project string) map[string]bool {
	in.t.Helper()
	req, err := http.NewRequest(http.MethodGet, in.url("/libs/simple/"+project+"/"), nil)
	if err != nil {
		in.t.Fatal(err)
	}
	req.Header.Set("Accept", "application/vnd.pypi.simple.v1+json")
	req.SetBasicAuth("__token__", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		in.t.Fatal(err)
	}
	// A 503 is the hosted part of the index being resynced after a start
	// that followed a kill (index.MarkRunning): the page is asked again,
	// for up to a minute.
	for deadline := time.Now().Add(time.Minute); resp.StatusCode == http.StatusServiceUnavailable && time.Now().Before(deadline); {
		resp.Body.Close()
		time.Sleep(50 * time.Millisecond)
		if resp, err = http.DefaultClient.Do(req); err != nil {
			in.t.Fatal(err)
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	var doc struct {
		Files []struct {
			Filename string `json:"filename"`
			Yanked   any    `json:"yanked"`
		} `json:"files"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		in.t.Fatalf("the page of %s (%d): %v", project, resp.StatusCode, err)
	}
	out := map[string]bool{}
	for _, f := range doc.Files {
		out[f.Filename] = f.Yanked != nil && f.Yanked != false
	}
	return out
}

// TestKillDuringAPyPIUploadCommitsNothing is §6.1 step 3 cut short for the
// legacy upload form: the fields are read, the wheel is streaming into tmp/
// when the process dies. Nothing was audited as published, nothing is
// committed, no page lists the file; the next start empties tmp/, and the
// client's retry publishes the file whole, with its METADATA served beside
// it (PEP 658).
func TestKillDuringAPyPIUploadCommitsNothing(t *testing.T) {
	in, token := newHostedPyPIInstance(t)
	const file = "demo-1.0-py3-none-any.whl"
	const key = "files/demo/" + file
	wheel := crashWheel(t, 4<<20)
	contentType, form := uploadForm(t, file, wheel)

	pr, pw := io.Pipe()
	req, err := http.NewRequest(http.MethodPost, in.url("/libs/"), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(form))
	req.Header.Set("Content-Type", contentType)
	req.SetBasicAuth("__token__", token)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	// The fields and a quarter of the wheel, then nothing: the file is in
	// tmp/, waiting.
	go pw.Write(form[:1<<20])
	eventually(t, "the upload's temporary file", func() bool { return countFiles(t, filepath.Join(in.data, "tmp")) > 0 })
	in.kill()
	pw.CloseWithError(io.ErrClosedPipe)
	<-done

	object, sidecar, tombstone := hostedPaths(in.data, "libs", key)
	for what, p := range map[string]string{"object": object, "sidecar": sidecar, "tombstone": tombstone} {
		if exists(t, p) {
			t.Errorf("a killed upload left its %s at %s", what, p)
		}
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "libs", key); n != 0 {
		t.Errorf("a killed upload was audited as published %d times", n)
	}

	in.start()
	if n := countFiles(t, filepath.Join(in.data, "tmp")); n != 0 {
		t.Errorf("tmp/ holds %d files after the restart: the start does not clean up after a killed upload", n)
	}
	if files := in.projectFiles(token, "demo"); files != nil {
		t.Errorf("the page of the killed upload lists %v, want 404", files)
	}
	if code, body := in.post("/libs/", token, contentType, form); code != http.StatusOK {
		t.Fatalf("the retried upload answered %d: %s", code, body)
	}
	if files := in.projectFiles(token, "demo"); len(files) != 1 || files[file] {
		t.Errorf("the page after the retry lists %v", files)
	}
	if got := in.expect(http.StatusOK, http.MethodGet, "/libs/files/_hosted/demo/"+file, token, nil); got != string(wheel) {
		t.Errorf("the retried upload serves %d bytes, want the %d sent", len(got), len(wheel))
	}
	if got := in.expect(http.StatusOK, http.MethodGet, "/libs/files/_hosted/demo/"+file+".metadata", token, nil); !strings.Contains(got, "Name: demo\n") {
		t.Errorf("the retried upload's METADATA: %q", got)
	}
	if n := audited(t, in.data, audit.ActionPublish, audit.ResultOK, "libs", key); n != 1 {
		t.Errorf("%d publish records for the retried upload, want 1", n)
	}
}

// TestAYankOutlivesAKill: kissmirror pypi yank, as an admin runs it against
// the running instance (Plan Q ruling Q13), is answered once every file's
// record holds it, so a kill right after it keeps the yank, which the
// restarted instance's page shows; unyank then clears it, and a second
// unyank is refused.
func TestAYankOutlivesAKill(t *testing.T) {
	in, token := newHostedPyPIInstance(t)
	const file = "demo-1.0-py3-none-any.whl"
	contentType, form := uploadForm(t, file, crashWheel(t, 1024))
	if code, body := in.post("/libs/", token, contentType, form); code != http.StatusOK {
		t.Fatalf("the upload answered %d: %s", code, body)
	}
	in.cli("pypi", "yank", "libs", "Demo", "v1.0", "--reason", "CVE-2026-1234: use 1.1")
	in.kill()
	in.start()
	if files := in.projectFiles(token, "demo"); !files[file] {
		t.Errorf("after a kill, the yanked file is listed as %v", files)
	}
	if n := audited(t, in.data, audit.ActionYank, audit.ResultOK, "libs", "demo==1.0"); n != 1 {
		t.Errorf("%d yank records, want 1", n)
	}
	in.cli("pypi", "unyank", "libs", "demo", "1.0")
	if files := in.projectFiles(token, "demo"); len(files) != 1 || files[file] {
		t.Errorf("after the unyank, the page lists %v", files)
	}
	if out, err := in.cliErr("pypi", "unyank", "libs", "demo", "1.0"); err == nil || !strings.Contains(out, "the unit is not yanked: demo==1.0") {
		t.Errorf("a second unyank: %v %q", err, out)
	}
}

// pkgSdist is an sdist of one release, <dir>.tar.gz holding <dir>/PKG-INFO.
func pkgSdist(t *testing.T, dir, name, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	info := []byte(fmt.Sprintf("Metadata-Version: 2.1\nName: %s\nVersion: %s\n", name, version))
	if err := tw.WriteHeader(&tar.Header{Name: dir + "/PKG-INFO", Mode: 0o644, Size: int64(len(info))}); err != nil {
		t.Fatal(err)
	}
	tw.Write(info)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pkgWheel is a pure-Python wheel of one release, <mod>-<version>, whose
// METADATA names the project name.
func pkgWheel(t *testing.T, mod, name, version string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	info := mod + "-" + version + ".dist-info/"
	for _, f := range [][2]string{
		{mod + "/__init__.py", "__version__ = \"" + version + "\"\n"},
		{info + "METADATA", "Metadata-Version: 2.1\nName: " + name + "\nVersion: " + version + "\n"},
		{info + "WHEEL", "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n"},
		{info + "RECORD", ""},
	} {
		w, err := z.Create(f[0])
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, f[1])
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestTheHostedGuidesPyPISnippet runs the Hosted guide's hosted.pypi
// snippet as it stands against a repo that holds its releases (Plan Q
// rulings Q13, Q31, Q33, Q37): demo-pkg 1.2.0 is yanked and held as the
// unit demo-pkg==1.2, and 1.3.0 is deleted whole. A wheel uploaded later
// into 1.2, spelt 1.2, is yanked and held with the release; 1.3, spelt
// without its .0, meets the tombstones of 1.3.0.
func TestTheHostedGuidesPyPISnippet(t *testing.T) {
	in, token := newHostedPyPIInstance(t)
	for _, v := range []string{"1.2.0", "1.3.0"} {
		file := "demo_pkg-" + v + ".tar.gz"
		ct, form := distForm(t, "demo-pkg", v, "sdist", file, pkgSdist(t, "demo_pkg-"+v, "demo-pkg", v))
		if code, body := in.post("/libs/", token, ct, form); code != http.StatusOK {
			t.Fatalf("the upload of %s answered %d: %s", file, code, body)
		}
	}
	in.snippet("hosted.pypi", "--admin http://"+in.admin)

	if files := in.projectFiles(token, "demo-pkg"); len(files) != 1 || !files["demo_pkg-1.2.0.tar.gz"] {
		t.Errorf("after the snippet, the page lists %v", files)
	}
	for _, c := range []struct{ action, key string }{
		{audit.ActionYank, "demo-pkg==1.2"},
		{audit.ActionHold, "demo-pkg==1.2"},
		{audit.ActionDelete, "files/demo-pkg/demo_pkg-1.3.0.tar.gz"},
	} {
		if n := audited(t, in.data, c.action, audit.ResultOK, "libs", c.key); n != 1 {
			t.Errorf("%d %s records of %s, want 1", n, c.action, c.key)
		}
	}
	if plan := in.cli("retention", "plan", "libs"); !strings.Contains(plan, "demo-pkg==1.2") || strings.Contains(plan, "demo-pkg==1.3") {
		t.Errorf("the retention plan:\n%s", plan)
	}

	// A file uploaded into the yanked and held release is yanked and held.
	wheel := pkgWheel(t, "demo_pkg", "demo-pkg", "1.2")
	ct, form := distForm(t, "demo-pkg", "1.2", "bdist_wheel", "demo_pkg-1.2-py3-none-any.whl", wheel)
	if code, body := in.post("/libs/", token, ct, form); code != http.StatusOK {
		t.Fatalf("the wheel of 1.2 answered %d: %s", code, body)
	}
	if files := in.projectFiles(token, "demo-pkg"); len(files) != 2 || !files["demo_pkg-1.2-py3-none-any.whl"] {
		t.Errorf("the wheel uploaded after the yank is listed as %v", files)
	}
	if out, err := in.cliErr("pypi", "delete", "libs", "demo-pkg", "1.2"); err == nil || !strings.Contains(out, "held") {
		t.Errorf("a delete of the held release: %v %q", err, out)
	}

	// The deleted release, spelt 1.3: its tombstones stand.
	ct, form = distForm(t, "demo-pkg", "1.3", "sdist", "demo_pkg-1.3.tar.gz", pkgSdist(t, "demo_pkg-1.3", "demo-pkg", "1.3"))
	if code, body := in.post("/libs/", token, ct, form); code != http.StatusBadRequest || !strings.HasPrefix(body, "This filename has already been used") {
		t.Errorf("the deleted release again, spelt 1.3: %d %s", code, body)
	}
}

// cliErr runs one command of this build against the running instance's
// admin listener and returns its standard error and how it ended: for a
// command that must be refused.
func (in *instance) cliErr(args ...string) (string, error) {
	in.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, in.bin, append(args, "--admin", "http://"+in.admin)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stderr.String(), err
}
