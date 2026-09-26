package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Failed credentials are counted by address whatever they were offered to
// (auth spec §6.2): three unknown tokens on a repo and two wrong passwords
// on the sign-in form are the five failures of one address, and the sixth
// attempt waits, whichever kind it is.
func TestServeFailuresShareOneLimiter(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/a.txt": "hello"})
	pw := filepath.Join(t.TempDir(), "admin-password")
	if err := os.WriteFile(pw, []byte(uiPassword+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Long enough that an attempt answered at once cannot be mistaken for
	// one that waited, on a busy machine too; restored after the server has
	// stopped (the cleanups run in reverse order).
	saved := adminLimiterWait
	t.Cleanup(func() { adminLimiterWait = saved })
	adminLimiterWait = 400 * time.Millisecond
	in := startServeWith(t, t.TempDir(), up.URL, fmt.Sprintf("admin_ui: { password_file: %q }", pw))

	// A token of the right shape that no store holds: an invalid credential,
	// refused with a 401 on any repo, open or closed.
	unknown := "km_nobody_" + strings.Repeat("A", 43)
	badToken := func() (int, time.Duration) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, "http://"+in.addr+"/tools/a.txt", nil)
		req.SetBasicAuth("token", unknown)
		started := time.Now()
		resp, err := harnessClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode, time.Since(started)
	}
	b := newBrowser(t, in)
	badSignIn := func() (int, time.Duration) {
		t.Helper()
		started := time.Now()
		resp := b.signIn("not the password")
		return resp.StatusCode, time.Since(started)
	}

	for i := range 3 {
		if code, took := badToken(); code != http.StatusUnauthorized || took >= adminLimiterWait {
			t.Fatalf("unknown token %d: %d after %v, want 401 at once", i+1, code, took)
		}
	}
	for i := range 2 {
		if code, took := badSignIn(); code != http.StatusForbidden || took >= adminLimiterWait {
			t.Fatalf("wrong password %d: %d after %v, want 403 at once", i+1, code, took)
		}
	}
	if code, took := badSignIn(); code != http.StatusForbidden || took < adminLimiterWait {
		t.Errorf("the sixth failure, a sign-in: %d after %v, want 403 after the limiter's wait of %v", code, took, adminLimiterWait)
	}
	if code, took := badToken(); code != http.StatusUnauthorized || took < adminLimiterWait {
		t.Errorf("the seventh failure, a token: %d after %v, want 401 after the limiter's wait of %v", code, took, adminLimiterWait)
	}
}

// /_guides/ follows the viewer's rights (auth spec §6.5): with anonymous
// closed, a stranger's index lists no repo and a repo's guide asks for
// credentials, while the admin UI's session sees them, through the session
// alone, with no header.
func TestServeGuidesFollowTheViewer(t *testing.T) {
	up := upstreamServing(t, nil)
	in := startServeWithUI(t, up.URL)
	if code, out, errs := authRun(in, "group", "revoke", "anonymous", "*"); code != 0 {
		t.Fatalf("group revoke: %d\n%s%s", code, out, errs)
	}
	if _, body := in.get("/_guides/"); strings.Contains(body, "/_guides/tools/") {
		t.Error("a stranger's index lists the closed repo")
	}
	if resp, _ := in.get("/_guides/tools/curl"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a stranger's guide of the closed repo: %d", resp.StatusCode)
	}
	if resp, _ := in.get("/_guides/tokens"); resp.StatusCode != http.StatusOK {
		t.Errorf("the Tokens guide: %d", resp.StatusCode)
	}
	b := newBrowser(t, in)
	wantRedirect(t, "sign-in", b.signIn(uiPassword), "/")
	if _, body := b.get("/_guides/"); !strings.Contains(body, "/_guides/tools/curl") {
		t.Error("root's index does not list the closed repo")
	}
	if resp, _ := b.get("/_guides/tools/curl"); resp.StatusCode != http.StatusOK {
		t.Errorf("root's guide of the closed repo: %d", resp.StatusCode)
	}
}
