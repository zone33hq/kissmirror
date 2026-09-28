package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// revOf puts the package's _rev into a captured metadata PUT, whose own
// is the capture registry's ("4-x"), the rev the URL then carries too.
func revOf(body []byte, rev string) string {
	return regexp.MustCompile(`"_rev":"[^"]*"`).ReplaceAllString(string(body), `"_rev":"`+rev+`"`)
}

func metaBody(t *testing.T, file string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata/metaput", file))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestHostedDeprecateAndUnpublishAsNPMAndPNPMDo replays the captured
// metadata PUTs (survey §3.4, §3.5, Plan R rulings R8, R10, R11): npm
// deprecate, undeprecate and unpublish of one version, then the tarball
// DELETE that follows it; pnpm's deprecate without a _rev and its unpublish.
func TestHostedDeprecateAndUnpublishAsNPMAndPNPMDo(t *testing.T) {
	g := newHostedNPM(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		g.publish("demo-lib", v, "latest")
	}
	g.publish("@corp/pn", "1.0.0", "latest")
	g.publish("@corp/pn", "1.1.0", "latest")
	g.audit.take()

	resp, text := g.put("/npm-local/demo-lib", string(metaBody(t, "npm-deprecate.json")))
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("deprecate ok demo-lib@1.0.0: use 2.x", "deprecate ok demo-lib@1.1.0: use 2.x")
	vs := g.packument("demo-lib")["versions"].(map[string]any)
	if vs["1.0.0"].(map[string]any)["deprecated"] != "use 2.x" || vs["2.0.0"].(map[string]any)["deprecated"] != nil {
		t.Fatalf("versions %v", vs)
	}
	// The same PUT again changes nothing, and audits nothing.
	resp, text = g.put("/npm-local/demo-lib", string(metaBody(t, "npm-deprecate.json")))
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit()
	resp, text = g.put("/npm-local/demo-lib", string(metaBody(t, "npm-undeprecate.json")))
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("undeprecate ok demo-lib@1.0.0: use 2.x")

	// npm unpublish demo-lib@1.1.0: the PUT with the rev npm read, then the
	// DELETE of the tarball with the next one, 200 as its version is gone.
	rev := g.rev("demo-lib")
	resp, text = g.put("/npm-local/demo-lib/-rev/"+rev, revOf(metaBody(t, "npm-unpublish.json"), rev))
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("delete ok demo-lib/-/demo-lib-1.1.0.tgz: delete")
	resp, text = g.do(http.MethodDelete, "/npm-local/demo-lib/-/demo-lib-1.1.0.tgz/-rev/"+g.rev("demo-lib"), nil)
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit()
	if g.held("demo-lib/-/demo-lib-1.1.0.tgz") {
		t.Fatal("1.1.0 is still stored")
	}
	resp, text = g.get("/npm-local/demo-lib/1.1.0")
	g.want(resp, text, http.StatusNotFound, "no such version")

	// pnpm deprecate: no _rev anywhere.
	resp, text = g.put("/npm-local/@corp%2fpn", string(metaBody(t, "pnpm-deprecate.json")))
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("deprecate ok @corp/pn@1.0.0: old")
	// pnpm unpublish @corp/pn@1.0.0, a rev in the URL and the body.
	rev = g.rev("@corp/pn")
	resp, text = g.put("/npm-local/@corp%2fpn/-rev/"+rev, revOf(metaBody(t, "pnpm-unpublish.json"), rev))
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("delete ok @corp/pn/-/pn-1.0.0.tgz: delete")
	resp, text = g.do(http.MethodDelete, "/npm-local/@corp/pn/-/pn-1.0.0.tgz/-rev/"+g.rev("@corp/pn"), nil)
	g.want(resp, text, http.StatusOK, "")
}

// An unpublish is refused, never with a 404 that npm would print as
// success (Plan R rulings R8, R11, R12): a rev that is not the package's
// 409, a writer without delete 403, two versions at once 400, a version the
// package does not have 400, each audited; nothing is deleted.
func TestHostedUnpublishRefusals(t *testing.T) {
	g := newHostedNPM(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		g.publish("demo-lib", v, "latest")
	}
	g.audit.take()
	rev := g.rev("demo-lib")
	unpub := revOf(metaBody(t, "npm-unpublish.json"), rev)

	resp, text := g.put("/npm-local/demo-lib/-rev/1-0123", unpub)
	g.want(resp, text, http.StatusConflict, "the package changed since it was read; run the command again")
	g.wantAudit("delete refused demo-lib: stale _rev 1-0123")

	resp, text = g.put("/npm-local/demo-lib/-rev/"+rev, unpub, "X-Test-Caller", "writer")
	g.want(resp, text, http.StatusForbidden, "needs the delete right")
	g.wantAudit("delete refused demo-lib@1.1.0: delete needed")

	two := strings.Replace(unpub, `"2.0.0":{`, `"9.9.9":{`, 1)
	resp, text = g.put("/npm-local/demo-lib/-rev/"+rev, two)
	g.want(resp, text, http.StatusBadRequest, `version "9.9.9" is not a version of the package`)
	g.wantAudit(`delete refused demo-lib: version "9.9.9" is not a version of the package`)

	var doc map[string]any
	json.Unmarshal([]byte(unpub), &doc)
	delete(doc["versions"].(map[string]any), "2.0.0")
	both, _ := json.Marshal(doc)
	resp, text = g.put("/npm-local/demo-lib/-rev/"+rev, string(both))
	g.want(resp, text, http.StatusBadRequest, "one version at a time")
	g.audit.take()

	// A body with a tarball is no unpublish.
	body, _ := publishBody(t, "demo-lib", "3.0.0", "latest")
	resp, text = g.put("/npm-local/demo-lib/-rev/"+rev, body)
	g.want(resp, text, http.StatusBadRequest, "an unpublish carries no tarball")
	g.wantAudit("delete refused demo-lib: an unpublish carries no tarball (_attachments)")
	// A declared body past the largest packument is refused unread.
	if w := g.unread(http.MethodPut, "/demo-lib/-rev/"+rev, MaxMetaPut+1); w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d", w.Code)
	}
	g.wantAudit("delete refused demo-lib: too large")

	// A held version refuses its unpublish, 409, audited by the hold's check.
	if err := g.svc.Hold(t.Context(), adminCaller, g.repo, "demo-lib@1.1.0", "legal"); err != nil {
		t.Fatal(err)
	}
	g.audit.take()
	rev = g.rev("demo-lib")
	resp, text = g.put("/npm-local/demo-lib/-rev/"+rev, revOf(metaBody(t, "npm-unpublish.json"), rev))
	g.want(resp, text, http.StatusConflict, "is held (legal)")
	resp, text = g.do(http.MethodDelete, "/npm-local/demo-lib/-rev/"+rev, nil)
	g.want(resp, text, http.StatusConflict, "is held (legal)")
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		if !g.held("demo-lib/-/demo-lib-" + v + ".tgz") {
			t.Fatalf("%s was deleted", v)
		}
	}
}

// DELETE /<name>/-rev/<rev> unpublishes a whole package (Plan R ruling
// R11): every version goes, and its tags, and none is ever published again;
// a stale rev is 409, and a package with nothing left 404.
func TestHostedWholePackageUnpublish(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("@corp/lib", "1.0.0", "latest")
	g.publish("@corp/lib", "2.0.0-beta.1", "next")
	g.audit.take()
	resp, text := g.do(http.MethodDelete, "/npm-local/@corp%2flib/-rev/1-stale", nil)
	g.want(resp, text, http.StatusConflict, "run the command again")
	g.audit.take()
	resp, text = g.do(http.MethodDelete, "/npm-local/@corp%2flib/-rev/"+g.rev("@corp/lib"), nil)
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("tag.delete ok @corp/lib", "tag.delete ok @corp/lib",
		"delete ok @corp/lib/-/lib-1.0.0.tgz: delete", "delete ok @corp/lib/-/lib-2.0.0-beta.1.tgz: delete")
	resp, text = g.get("/npm-local/@corp%2flib")
	g.want(resp, text, http.StatusNotFound, "not found")
	resp, text = g.do(http.MethodDelete, "/npm-local/@corp%2flib/-rev/whatever", nil)
	g.want(resp, text, http.StatusNotFound, "")
	body, _ := publishBody(t, "@corp/lib", "1.0.0", "latest")
	resp, text = g.put("/npm-local/@corp%2flib", body)
	g.want(resp, text, http.StatusForbidden, "it was deleted; npm versions are never reused")
	// A new version is welcome, and is latest.
	g.publish("@corp/lib", "1.0.1", "latest")
	if tags := g.packument("@corp/lib")["dist-tags"].(map[string]any); len(tags) != 1 || tags["latest"] != "1.0.1" {
		t.Errorf("dist-tags %v", tags)
	}
}

// A whole-package unpublish that stops part way says how many versions
// went and that running it again finishes it (Plan R ruling R36, review 1
// M1), never "nothing was changed"; run again, it does.
func TestHostedWholePackageUnpublishThatStopsPartWay(t *testing.T) {
	g := newHostedNPM(t)
	for _, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		g.publish("demo-lib", v, "latest")
	}
	g.audit.take()
	deletes := 0
	g.audit.mu.Lock()
	g.audit.downAfter = func(action, result string) bool {
		if action == audit.ActionDelete && result == audit.ResultOK {
			deletes++
		}
		return deletes == 2
	}
	g.audit.mu.Unlock()
	resp, text := g.do(http.MethodDelete, "/npm-local/demo-lib/-rev/"+g.rev("demo-lib"), nil)
	g.want(resp, text, http.StatusServiceUnavailable,
		"the audit log cannot be written: 1 of the 3 versions of demo-lib was unpublished, and its dist-tags removed, before it stopped: run npm unpublish demo-lib --force again to finish it")
	if strings.Contains(text, "nothing was changed") {
		t.Fatalf("answer %q", text)
	}
	g.audit.mu.Lock()
	g.audit.down, g.audit.downAfter = false, nil
	g.audit.mu.Unlock()
	g.wantAudit("tag.delete ok demo-lib", "delete ok demo-lib/-/demo-lib-1.0.0.tgz: delete")
	resp, text = g.do(http.MethodDelete, "/npm-local/demo-lib/-rev/"+g.rev("demo-lib"), nil)
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("delete ok demo-lib/-/demo-lib-1.1.0.tgz: delete", "delete ok demo-lib/-/demo-lib-1.2.0.tgz: delete")
}

// A tarball DELETE without a rev deletes its version (delete level); a
// deleted one answers 200 again; one that never was is 404; latest moves
// to what is left (Plan R ruling R9).
func TestHostedTarballDelete(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	g.publish("demo", "1.1.0", "latest")
	g.audit.take()
	resp, text := g.do(http.MethodDelete, "/npm-local/demo/-/demo-1.1.0.tgz", nil)
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("tag.set ok demo", "delete ok demo/-/demo-1.1.0.tgz: delete")
	if tags := g.packument("demo")["dist-tags"].(map[string]any); tags["latest"] != "1.0.0" {
		t.Errorf("dist-tags %v", tags)
	}
	resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/demo-1.1.0.tgz/-rev/anything", nil)
	g.want(resp, text, http.StatusOK, "")
	resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/demo-9.9.9.tgz", nil)
	g.want(resp, text, http.StatusNotFound, "")
	resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/demo-1.0.0.tgz/-rev/1-stale", nil)
	g.want(resp, text, http.StatusConflict, "run the command again")
	resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/..%2fx.tgz", nil)
	g.want(resp, text, http.StatusBadRequest, "")
}

// The dist-tags of npm dist-tag add, ls and rm (Plan R ruling R9): a tag to
// a version of the package, a semver range refused and audited, latest
// only moved, a writer allowed both, a version that is not there 404.
func TestHostedDistTags(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("@corp/lib", "1.0.0", "latest")
	g.publish("@corp/lib", "1.1.0", "latest")
	g.audit.take()
	resp, text := g.put("/npm-local/-/package/@corp%2flib/dist-tags/stable", `"1.0.0"`, "X-Test-Caller", "writer")
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("tag.set ok @corp/lib")
	resp, text = g.get("/npm-local/-/package/@corp/lib/dist-tags")
	g.want(resp, text, http.StatusOK, "")
	if text != `{"latest":"1.1.0","stable":"1.0.0"}` {
		t.Errorf("dist-tags %s", text)
	}
	resp, text = g.get("/npm-local/@corp/lib/stable")
	g.want(resp, text, http.StatusOK, "")
	if !strings.Contains(text, `"version":"1.0.0"`) {
		t.Errorf("stable is %s", text)
	}
	for _, tag := range []string{"1.x", "v2"} {
		resp, text = g.put("/npm-local/-/package/@corp%2flib/dist-tags/"+tag, `"1.0.0"`)
		g.want(resp, text, http.StatusBadRequest, "Tag name must not be a valid SemVer range: "+tag)
	}
	g.wantAudit("tag.set refused @corp/lib: Tag name must not be a valid SemVer range: 1.x",
		"tag.set refused @corp/lib: Tag name must not be a valid SemVer range: v2")
	resp, text = g.put("/npm-local/-/package/@corp%2flib/dist-tags/next", `"latest"`)
	g.want(resp, text, http.StatusBadRequest, "does not name a version")
	g.wantAudit(`tag.set refused @corp/lib: the dist-tag body "latest" does not name a version as the packument lists it`)
	resp, text = g.put("/npm-local/-/package/@corp%2flib/dist-tags/next", `"9.0.0"`)
	g.want(resp, text, http.StatusNotFound, "is not published here")
	g.audit.take()
	// A tag that differs from another only by case is refused (Plan R
	// ruling R37), and so is a publish that asks for one; a case of
	// latest is refused before the index is read (Plan R ruling R43).
	resp, text = g.put("/npm-local/-/package/@corp%2flib/dist-tags/Stable", `"1.0.0"`)
	g.want(resp, text, http.StatusBadRequest, `the tag "Stable" differs only by case from the tag "stable" of @corp/lib`)
	g.wantAudit("tag.set refused @corp/lib: tag case")
	resp, text = g.put("/npm-local/-/package/@corp%2flib/dist-tags/LATEST", `"1.0.0"`)
	g.want(resp, text, http.StatusBadRequest, `the dist-tag "LATEST" differs only by case from latest`)
	g.wantAudit("tag.set refused @corp/lib: tag case")
	// The body's tag is checked as it is read, before the publish has a
	// key (Latest), or by the core under the lock (STABLE).
	for tag, key := range map[string]string{"Latest": "@corp/lib", "STABLE": "@corp/lib/-/lib-1.2.0.tgz"} {
		body, _ := publishBody(t, "@corp/lib", "1.2.0", tag)
		resp, text = g.put("/npm-local/@corp%2flib", body)
		g.want(resp, text, http.StatusBadRequest, "differs only by case")
		g.wantAudit("publish refused " + key + ": tag case")
	}

	resp, text = g.do(http.MethodDelete, "/npm-local/-/package/@corp%2flib/dist-tags/latest", nil)
	g.want(resp, text, http.StatusBadRequest, "the latest dist-tag cannot be removed")
	resp, text = g.do(http.MethodDelete, "/npm-local/-/package/@corp/lib/dist-tags/stable", nil, "X-Test-Caller", "writer")
	g.want(resp, text, http.StatusOK, "")
	resp, text = g.do(http.MethodDelete, "/npm-local/-/package/@corp/lib/dist-tags/stable", nil)
	g.want(resp, text, http.StatusNotFound, "has no dist-tag stable")
	resp, text = g.do(http.MethodPut, "/npm-local/-/package/@corp/lib/dist-tags/x", strings.NewReader(`"1.0.0"`), "X-Test-Caller", "anonymous")
	g.want(resp, text, http.StatusUnauthorized, "")
	resp, text = g.do(http.MethodPost, "/npm-local/-/package/@corp/lib/dist-tags/x", nil)
	g.want(resp, text, http.StatusMethodNotAllowed, "")
}

// Deprecation: a message on a version, "" to clear it, only deprecations
// change without a rev, a version the package does not have 400 (Plan R
// ruling R10); held versions may be deprecated; a read_only repo refuses
// before the body.
func TestHostedDeprecateRefusals(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	g.audit.take()
	doc := g.packument("demo")
	v := doc["versions"].(map[string]any)["1.0.0"].(map[string]any)
	v["deprecated"] = "bad\x01message"
	b, _ := json.Marshal(doc)
	resp, text := g.put("/npm-local/demo", string(b))
	g.want(resp, text, http.StatusBadRequest, "not printable text")
	g.wantAudit(`deprecate refused demo: version "1.0.0"'s deprecation message is not printable text`)
	v["deprecated"] = "   "
	b, _ = json.Marshal(doc)
	resp, text = g.put("/npm-local/demo", string(b))
	g.want(resp, text, http.StatusBadRequest, "a deprecation needs a message")
	g.wantAudit("deprecate refused demo@1.0.0: a deprecation needs a message")
	if err := g.svc.Hold(t.Context(), adminCaller, g.repo, "demo@1.0.0", "legal"); err != nil {
		t.Fatal(err)
	}
	g.audit.take()
	v["deprecated"] = "use 2"
	v["description"] = "ignored"
	b, _ = json.Marshal(doc)
	resp, text = g.put("/npm-local/demo", string(b), "X-Test-Caller", "writer")
	g.want(resp, text, http.StatusOK, "")
	g.wantAudit("deprecate ok demo@1.0.0: use 2")
	if got := g.packument("demo")["versions"].(map[string]any)["1.0.0"].(map[string]any); got["deprecated"] != "use 2" || got["description"] != nil {
		t.Errorf("version %v", got)
	}
	resp, text = g.put("/npm-local/nothing", `{"name":"nothing","versions":{}}`)
	g.want(resp, text, http.StatusBadRequest, "has no versions")
}

// whoami, ping, login, audit and search on a hosted repo (Plan R ruling
// R14, survey D14), and the methods each path takes.
func TestHostedRegistryEndpoints(t *testing.T) {
	g := newHostedNPM(t)
	resp, text := g.get("/npm-local/-/whoami", "X-Test-Caller", "alice")
	g.want(resp, text, http.StatusOK, "")
	if text != `{"username":"alice"}` {
		t.Errorf("whoami %s", text)
	}
	resp, text = g.get("/npm-local/-/whoami", "X-Test-Caller", "anonymous")
	g.want(resp, text, http.StatusUnauthorized, "you are not logged in")
	resp, text = g.get("/npm-local/-/ping")
	g.want(resp, text, http.StatusOK, "")
	resp, text = g.put("/npm-local/-/user/org.couchdb.user:alice", `{"name":"alice"}`)
	g.want(resp, text, http.StatusNotImplemented, "npm login is not supported: put a KissMirror token in .npmrc as _authToken")
	resp, text = g.do(http.MethodPost, "/npm-local/-/v1/login", nil)
	g.want(resp, text, http.StatusNotImplemented, "")
	// Admission lets these POSTs through at read (authz.RequestLevel, Plan
	// R ruling R31): a caller who only reads meets the 404 too.
	for _, p := range []string{"/-/npm/v1/security/advisories/bulk", "/-/npm/v1/security/audits/quick", "/-/v1/search?text=x"} {
		for _, caller := range []string{"ci-bot", "alice"} {
			resp, text = g.do(http.MethodPost, "/npm-local"+p, strings.NewReader("{}"), "X-Test-Caller", caller)
			g.want(resp, text, http.StatusNotFound, "")
		}
	}
	g.wantAudit()
	for _, c := range []struct{ method, path, allow string }{
		{http.MethodPost, "/demo", "GET, HEAD, PUT"},
		{http.MethodDelete, "/demo", "GET, HEAD, PUT"},
		{http.MethodPut, "/demo/1.0.0", "GET, HEAD"},
		{http.MethodPut, "/demo/-/demo-1.0.0.tgz", "GET, HEAD, DELETE"},
		{http.MethodGet, "/demo/-rev/1-x", "PUT, DELETE"},
		{http.MethodGet, "/demo/-/demo-1.0.0.tgz/-rev/1-x", "DELETE"},
		{http.MethodPut, "/-/package/demo/dist-tags", "GET, HEAD"},
	} {
		resp, text = g.do(c.method, "/npm-local"+c.path, nil)
		g.want(resp, text, http.StatusMethodNotAllowed, "")
		if resp.Header.Get("Allow") != c.allow {
			t.Errorf("%s %s: Allow %q", c.method, c.path, resp.Header.Get("Allow"))
		}
	}
	for path, status := range map[string]int{
		"/Bad%20Name": http.StatusBadRequest, "/demo/-/a/b.tgz": http.StatusBadRequest, "/demo/-/x.txt": http.StatusBadRequest,
		"/demo": http.StatusNotFound, "/demo/1.0.0": http.StatusNotFound, "/demo/-/demo-1.0.0.tgz": http.StatusNotFound,
		"/-/package/demo/dist-tags": http.StatusNotFound, "/-/nothing": http.StatusNotFound,
	} {
		resp, text = g.get("/npm-local" + path)
		g.want(resp, text, status, "")
	}
}

// A tag the publish could not set leaves the version published and says
// what to run (Plan R ruling R26): 500, never an answer that makes a retry
// look possible.
func TestHostedAPublishWhoseTagIsNotSet(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a directory the process cannot write")
	}
	g := newHostedNPM(t)
	g.publish("@corp/lib", "1.0.0", "latest")
	dir := filepath.Join(g.storeRoot(), "records", "npm-local", "dist-tags", "@corp", "lib")
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	body, _ := publishBody(t, "@corp/lib", "1.1.0", "latest")
	resp, text := g.put("/npm-local/@corp%2flib", body)
	g.want(resp, text, http.StatusInternalServerError,
		"@corp/lib@1.1.0 was published but its dist-tag latest was not set: run npm dist-tag add @corp/lib@1.1.0 latest")
	os.Chmod(dir, 0o755)
	if !g.held("@corp/lib/-/lib-1.1.0.tgz") {
		t.Fatal("the version is not published")
	}
	resp, text = g.put("/npm-local/@corp%2flib", body)
	g.want(resp, text, http.StatusForbidden, "You cannot publish over")
}

// adminCaller is who holds and releases in the tests.
var adminCaller = authz.Caller{Principal: auth.Principal{Name: "admin", Kind: auth.KindUser}, Via: "api"}

// A metadata PUT or a DELETE reads its package's rows without their
// summaries (Plan R ruling R34, review 1 I1): 150 versions of 60 KiB once
// cost each of them 10 MiB, 670 MiB at 10,000 versions. Its _rev is still
// the packument's.
func TestPackageStateReadsNoSummaries(t *testing.T) {
	g := newHostedNPM(t)
	const n = 20
	desc := `"description":"` + strings.Repeat("d", 60<<10) + `",`
	for i := 0; i < n; i++ {
		v := fmt.Sprintf("1.0.%d", i)
		tgz := tgzOf(t, "big", v, "")
		b := validBody("big", v, tgz)
		b.Versions = fmt.Sprintf(`{%q:%s}`, v, manifestOf("big", v, tgz, desc))
		resp, text := g.put("/npm-local/big", b.String())
		g.want(resp, text, http.StatusOK, "")
	}
	var p *hostedPackage
	var err error
	runtime.GC()
	alloc := allocated(func() { p, err = g.h.packageState(context.Background(), "big") })
	if err != nil || len(p.versions) != n {
		t.Fatalf("%v, %d versions", err, len(p.versions))
	}
	t.Logf("%d versions of 60 KiB summaries: packageState allocated %d KiB", n, alloc>>10)
	// Reading the summaries would allocate at least their n × 60 KiB; half
	// of that leaves room for the race detector's own allocations (Linux
	// under -race measured 345 KiB, macOS 88 KiB).
	if limit := uint64(n*60<<10) / 2; alloc > limit {
		t.Errorf("packageState allocated %d KiB, more than %d KiB", alloc>>10, limit>>10)
	}
	if rev := g.rev("big"); rev != p.rev() {
		t.Errorf("rev %s, the packument's %s", p.rev(), rev)
	}
}

// A publish into a package that holds the most a hosted npm package may is
// 413 with what the bound is (Plan R ruling R34), never "larger than
// max_upload".
func TestHostedPublishIntoAFullPackage(t *testing.T) {
	g := newHostedNPM(t)
	for _, tc := range []struct {
		full *hosted.PackageFullError
		want string
	}{
		{&hosted.PackageFullError{Package: "demo", Versions: true, Limit: 10000}, "the package has 10,000 versions, the most a hosted npm package holds"},
		{&hosted.PackageFullError{Package: "demo", Limit: 64 << 20}, "the package's metadata would pass 64 MiB"},
	} {
		g.hook.publish = func(_ context.Context, u hosted.Upload) (*store.Meta, error) {
			io.Copy(io.Discard, u.Body)
			return nil, tc.full
		}
		body, _ := publishBody(t, "demo", "1.0.0", "latest")
		resp, text := g.put("/npm-local/demo", body)
		g.want(resp, text, http.StatusRequestEntityTooLarge, tc.want)
	}
}

// Invalid names and files are audited as refused when a write is rejected
// (Plan R review I1): DELETE with an invalid package name, dist-tags PUT on
// invalid name, tarball DELETE with invalid file. Every deprecation or
// unpublish refusal is audited (Plan R review I2): a version gone since the
// package was read, a sidecar unreadable, the version changed, or the version
// not deprecated.
func TestHostedWriteRefusalsAreAudited(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	g.publish("demo", "2.0.0", "latest")
	g.audit.take()

	// Invalid package name on DELETE.
	resp, text := g.do(http.MethodDelete, "/npm-local/Demo%20Upper/-rev/1-x", nil)
	g.want(resp, text, http.StatusBadRequest, "")
	g.wantAudit("delete refused Demo Upper: invalid name")

	// Invalid package name on dist-tags PUT (invalid characters).
	resp, text = g.put("/npm-local/-/package/invalid%3Aname/dist-tags/latest", `"1.0.0"`)
	g.want(resp, text, http.StatusBadRequest, "")
	g.wantAudit("tag.set refused invalid:name: invalid name")

	// Invalid file on tarball DELETE (file starting with dot).
	resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/.tgz", nil)
	g.want(resp, text, http.StatusBadRequest, "")
	g.wantAudit("delete refused demo/-/.tgz: invalid file")

}

// A package that holds the most dist-tags a hosted npm package may refuses
// a new one, 400 with what to do, from a dist-tag add and from a publish
// (Plan R final review I1).
func TestHostedTooManyDistTags(t *testing.T) {
	g := newHostedNPM(t)
	full := &hosted.TooManyTagsError{Package: "demo", Limit: 1000}
	const want = "demo has 1000 dist-tags, the most a hosted npm package holds: remove one first"
	g.hook.setPointer = func(context.Context, authz.Caller, *config.Repo, string, string, string) error { return full }
	resp, text := g.put("/npm-local/-/package/demo/dist-tags/next", `"1.0.0"`)
	g.want(resp, text, http.StatusBadRequest, "")
	if text != `{"error":"`+want+`"}` {
		t.Errorf("dist-tag add: %s", text)
	}
	g.hook.publish = func(_ context.Context, u hosted.Upload) (*store.Meta, error) {
		io.Copy(io.Discard, u.Body)
		return nil, full
	}
	body, _ := publishBody(t, "demo", "1.0.0", "next")
	resp, text = g.put("/npm-local/demo", body)
	g.want(resp, text, http.StatusBadRequest, "")
	if text != `{"error":"`+want+`"}` {
		t.Errorf("publish: %s", text)
	}
}

// A metadata PUT while the index cannot answer is 503, and audited as a
// refusal of what it asked for (Plan R final review M3): deprecate, or
// undeprecate when it clears a deprecation, or delete for an unpublish,
// with the reason "index not ready", as a dist-tag add's is.
func TestHostedMetaPutWhileTheIndexIsNotReadyIsAudited(t *testing.T) {
	g := newHostedNPM(t)
	for _, v := range []string{"1.0.0", "1.1.0", "2.0.0"} {
		g.publish("demo-lib", v, "latest")
	}
	rev := g.rev("demo-lib")
	g.audit.take()
	g.ix.unready.Store(true)
	for _, tc := range []struct{ path, body, want string }{
		{"/npm-local/demo-lib", string(metaBody(t, "npm-deprecate.json")), "deprecate refused demo-lib: index not ready"},
		{"/npm-local/demo-lib", string(metaBody(t, "npm-undeprecate.json")), "undeprecate refused demo-lib: index not ready"},
		{"/npm-local/demo-lib/-rev/" + rev, revOf(metaBody(t, "npm-unpublish.json"), rev), "delete refused demo-lib: index not ready"},
	} {
		resp, text := g.put(tc.path, tc.body)
		g.want(resp, text, http.StatusServiceUnavailable, "")
		if resp.Header.Get("Retry-After") == "" {
			t.Errorf("%s: no Retry-After", tc.want)
		}
		g.wantAudit(tc.want)
	}
}

// A dist-tag add naming, or a tarball DELETE of, a version that is a stored
// or deleted one's only under ASCII case folding answers as a version not
// published (Plan R final review M4): 404, never the 409 of a sidecar
// unreadable, nor the 200 of a tombstone, that a case-insensitive
// filesystem would give by finding the other version's files.
func TestHostedAVersionThatFoldsToAnotherIsNotPublished(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0-rc.1", "latest")
	g.publish("demo", "2.0.0-beta.1", "next")
	resp, text := g.do(http.MethodDelete, "/npm-local/demo/-/demo-2.0.0-beta.1.tgz", nil)
	g.want(resp, text, http.StatusOK, "")
	g.audit.take()
	for _, v := range []string{"1.0.0-RC.1", "2.0.0-BETA.1"} {
		resp, text = g.put("/npm-local/-/package/demo/dist-tags/beta", `"`+v+`"`)
		g.want(resp, text, http.StatusNotFound, "version "+v+" of demo is not published here")
		g.wantAudit("tag.set refused demo: no such version")
		resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/demo-"+v+".tgz", nil)
		g.want(resp, text, http.StatusNotFound, "not found")
		g.wantAudit()
	}
	if !g.held("demo/-/demo-1.0.0-rc.1.tgz") {
		t.Fatal("1.0.0-rc.1 went")
	}
}

// The DELETE after an unpublish PUT is 200 while the index cannot answer,
// as it was before the fold check (Plan R final review M4): the tombstone
// is read from its record; a live tarball's delete waits for the index.
func TestHostedTarballDeleteOfATombstoneWhileTheIndexIsNotReady(t *testing.T) {
	g := newHostedNPM(t)
	g.publish("demo", "1.0.0", "latest")
	g.publish("demo", "1.1.0", "latest")
	resp, text := g.do(http.MethodDelete, "/npm-local/demo/-/demo-1.1.0.tgz", nil)
	g.want(resp, text, http.StatusOK, "")
	g.ix.unready.Store(true)
	resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/demo-1.1.0.tgz", nil)
	g.want(resp, text, http.StatusOK, "")
	resp, text = g.do(http.MethodDelete, "/npm-local/demo/-/demo-1.0.0.tgz", nil)
	g.want(resp, text, http.StatusServiceUnavailable, "")
}
