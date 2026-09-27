//go:build crash

package crash

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/test/e2e/fixture"
	"github.com/jonhicks/kissmirror/test/oldbin"
)

// An upgrade to the auth step (auth spec §5.5, acceptance criterion 1): the
// data directory a format-2 binary made (the step-2 layout, no auth/ and
// no audit/) is opened by this binary, which moves the marker to the
// current format (4 since hosted repositories, hosted spec §5.1), creates
// the two built-in groups with anonymous reading every repo, and records
// that in a new audit log. What the old binary cached is served to an
// anonymous client as a hit, and what it did not is fetched: nothing changes
// for the clients. The old binary then refuses the upgraded directory,
// rather than serve it with no authentication at all.
func TestUpgradeFromFormat2(t *testing.T) {
	old := oldbin.ForFormat(t, repoRoot(t), 2)
	u := startUpstream(t, 1<<20, 0)
	in := newInstance(t, u.url())
	current := in.bin

	in.bin = old
	in.start()
	if _, _, status := in.get("/raw/" + fixture.RawExamplePath); status != http.StatusOK {
		t.Fatalf("the format-2 binary: GET %s: status %d", fixture.RawExamplePath, status)
	}
	in.waitCached("/raw/" + fixture.RawExamplePath)
	in.stop()
	if got := marker(t, in.data); got != 2 {
		t.Fatalf("the old binary wrote format %d, want 2", got)
	}
	for _, dir := range []string{"auth", "audit"} {
		if _, err := os.Stat(filepath.Join(in.data, dir)); !os.IsNotExist(err) {
			t.Fatalf("the old binary's data directory has %s/ (%v)", dir, err)
		}
	}

	in.bin = current
	in.start()
	if got := marker(t, in.data); got != 4 {
		t.Errorf("after the upgrade the marker is format %d, want 4", got)
	}
	body, cache, status := in.get("/raw/" + fixture.RawExamplePath)
	if status != http.StatusOK || cache != "hit" || !bytes.Equal(body, u.Blob(fixture.RawExamplePath)) {
		t.Errorf("anonymous, what the old binary cached: status %d, %q, %d bytes", status, cache, len(body))
	}
	if _, cache, status := in.get("/raw/notes/README.txt"); status != http.StatusOK || cache != "miss" {
		t.Errorf("anonymous, a new file: status %d, %q", status, cache)
	}
	in.stop()

	var anonymous struct {
		Grants map[string]string `json:"grants"`
	}
	b, err := os.ReadFile(filepath.Join(in.data, "auth", "groups", auth.AnonymousGroup+".json"))
	if err != nil {
		t.Fatalf("the upgrade made no anonymous group: %v", err)
	}
	if err := json.Unmarshal(b, &anonymous); err != nil {
		t.Fatal(err)
	}
	if anonymous.Grants[auth.AllRepos] != "read" || len(anonymous.Grants) != 1 {
		t.Errorf("anonymous's grants after the upgrade: %v, want *: read alone", anonymous.Grants)
	}
	recs, _, err := audit.ReadDir(context.Background(), filepath.Join(in.data, "audit"), audit.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, r := range slices.Backward(recs) {
		actions = append(actions, r.Action)
	}
	if want := []string{audit.ActionGroupCreate, audit.ActionGroupCreate, audit.ActionServeStart}; !slices.Equal(actions, want) {
		t.Errorf("the upgrade's audit log: %v, want %v", actions, want)
	}
	if v, err := audit.Verify(filepath.Join(in.data, "audit"), time.Time{}); err != nil || v.Problem != nil {
		t.Errorf("audit verify after the upgrade: %+v, %v", v, err)
	}

	// The old binary meets marker 4: it stops at once, naming the format,
	// and serves nothing.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, old, "serve", "--config", in.cfg, "--allow-case-insensitive-fs").CombinedOutput()
	if err == nil {
		t.Fatalf("the format-2 binary served the upgraded directory:\n%s", out)
	}
	if want := "data directory format 4 is not supported by this version (want 2)"; !strings.Contains(string(out), want) {
		t.Errorf("the format-2 binary's refusal does not say %q:\n%s", want, out)
	}
	if got := marker(t, in.data); got != 4 {
		t.Errorf("the refusal left the marker at format %d", got)
	}
}

// An upgrade to hosted repositories (hosted spec §5.1): the data directory an
// auth-step binary (format 3) made is opened by this binary, which moves the
// marker to 4 and adds records/, and changes nothing else: what the old
// binary cached is a hit, its audit log goes on with a verified chain. The
// old binary then refuses the upgraded directory, rather than delete the
// hosted sidecars as unreadable, evict hosted objects and ignore the repos
// scope of tokens.
func TestUpgradeFromFormat3(t *testing.T) {
	old := oldbin.ForFormat(t, repoRoot(t), 3)
	u := startUpstream(t, 1<<20, 0)
	in := newInstance(t, u.url())
	current := in.bin

	in.bin = old
	in.start()
	if _, _, status := in.get("/raw/" + fixture.RawExamplePath); status != http.StatusOK {
		t.Fatalf("the format-3 binary: GET %s: status %d", fixture.RawExamplePath, status)
	}
	in.waitCached("/raw/" + fixture.RawExamplePath)
	in.stop()
	if got := marker(t, in.data); got != 3 {
		t.Fatalf("the old binary wrote format %d, want 3", got)
	}
	if _, err := os.Stat(filepath.Join(in.data, "records")); !os.IsNotExist(err) {
		t.Fatalf("the old binary's data directory has records/ (%v)", err)
	}

	in.bin = current
	in.start()
	if got := marker(t, in.data); got != 4 {
		t.Errorf("after the upgrade the marker is format %d, want 4", got)
	}
	if fi, err := os.Stat(filepath.Join(in.data, "records")); err != nil || !fi.IsDir() {
		t.Errorf("the upgrade made no records/: %v", err)
	}
	body, cache, status := in.get("/raw/" + fixture.RawExamplePath)
	if status != http.StatusOK || cache != "hit" || !bytes.Equal(body, u.Blob(fixture.RawExamplePath)) {
		t.Errorf("what the old binary cached: status %d, %q, %d bytes", status, cache, len(body))
	}
	in.stop()
	if v, err := audit.Verify(filepath.Join(in.data, "audit"), time.Time{}); err != nil || v.Problem != nil {
		t.Errorf("audit verify after the upgrade: %+v, %v", v, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, old, "serve", "--config", in.cfg, "--allow-case-insensitive-fs").CombinedOutput()
	if err == nil {
		t.Fatalf("the format-3 binary served the upgraded directory:\n%s", out)
	}
	if want := "data directory format 4 is not supported by this version (want 3)"; !strings.Contains(string(out), want) {
		t.Errorf("the format-3 binary's refusal does not say %q:\n%s", want, out)
	}
	if got := marker(t, in.data); got != 4 {
		t.Errorf("the refusal left the marker at format %d", got)
	}
}

// marker is the data directory's format, from kissmirror.json.
func marker(t *testing.T, data string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(data, "kissmirror.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Format int }
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("kissmirror.json %q: %v", b, err)
	}
	return doc.Format
}
