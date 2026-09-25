package server

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// uiStub stands for the admin UI: it answers with the method and the path it
// received, and remembers every path, so that a test can say where a request
// went and where it did not.
type uiStub struct {
	mu    sync.Mutex
	paths []string
}

func (u *uiStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	u.mu.Lock()
	u.paths = append(u.paths, r.URL.Path)
	u.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, "ui %s %s", r.Method, r.URL.Path)
}

func (u *uiStub) reached() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.paths...)
}

// /_admin and everything under /_admin/ go to the admin UI, whole: the UI
// sees the path the browser asked for and answers every method itself
// (step-3 spec §8). /_administrator is not under /_admin/.
func TestAdminUIIsMountedOnTheMainListener(t *testing.T) {
	ui := &uiStub{}
	g := newRig(t, func(o *rigOptions) { o.AdminUI = ui })
	for _, path := range []string{"/_admin", "/_admin/", "/_admin/login", "/_admin/objects?repo=tools"} {
		resp, body := g.get(path)
		want := "ui GET " + strings.SplitN(path, "?", 2)[0]
		if resp.StatusCode != http.StatusOK || body != want {
			t.Errorf("GET %s: %d %q, want %q", path, resp.StatusCode, body, want)
		}
	}
	resp, body, err := g.try(http.MethodPost, "/_admin/logout")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || body != "ui POST /_admin/logout" {
		t.Errorf("POST /_admin/logout: %d %q", resp.StatusCode, body)
	}
	before := len(ui.reached())
	if resp, _ := g.get("/_administrator"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("/_administrator: %d, want 404", resp.StatusCode)
	}
	if len(ui.reached()) != before {
		t.Error("/_administrator reached the admin UI")
	}
	// The other reserved paths and the repos are where they were.
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("/_health: %d", resp.StatusCode)
	}
	if _, body := g.get("/stubs/x"); body != "stub\n" {
		t.Errorf("/stubs/x: %q", body)
	}
}

// Without an admin UI (no password configured) /_admin/ is a reserved path
// like any other: 404, exactly as in step 2 (step-3 spec §10, criterion 1).
func TestWithoutAnAdminUIItIs404(t *testing.T) {
	g := newRig(t)
	for _, path := range []string{"/_admin", "/_admin/", "/_admin/login"} {
		if resp, _ := g.get(path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
}

// A repo's own listener serves /v2/ and nothing else (OCI spec §4.4); the
// admin UI is the main listener's alone (step-3 spec §8).
func TestAdminUIIsNotOnARepoListener(t *testing.T) {
	ui := &uiStub{}
	g := newRig(t, withRepoListener, func(o *rigOptions) { o.AdminUI = ui })
	for _, path := range []string{"/_admin", "/_admin/", "/_admin/login"} {
		if resp, _ := g.repoGet("docker", path); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s on the repo listener: %d, want 404", path, resp.StatusCode)
		}
	}
	if paths := ui.reached(); len(paths) != 0 {
		t.Errorf("the repo listener reached the admin UI: %v", paths)
	}
}

// The admin socket carries the JSON API and nothing else: the UI has a
// password and the API has loopback, and neither front is reachable through
// the other's door (step-3 spec §2, §8).
func TestAdminUIIsNotOnTheAdminSocket(t *testing.T) {
	ui := &uiStub{}
	var api bool
	g := newRig(t, func(o *rigOptions) {
		o.AdminUI = ui
		o.Admin = adminStub(&api)
	})
	resp, err := g.client.Get("http://" + g.srv.AdminAddr() + "/_admin/login")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !api || strings.HasPrefix(string(body), "ui ") {
		t.Errorf("the admin socket answered %q", body)
	}
	if paths := ui.reached(); len(paths) != 0 {
		t.Errorf("the admin socket reached the admin UI: %v", paths)
	}
}

// The UI's requests are logged like every request that names no repo: one
// line, with neither repo nor result, without the query string, and nothing
// from the body, where the password travels (step-3 spec §6, §8). They are
// counted against no repo.
func TestAdminUIRequestsAreLoggedLikeTheOtherPages(t *testing.T) {
	ui := &uiStub{}
	g := newRig(t, func(o *rigOptions) { o.AdminUI = ui })
	g.get("/_admin/objects?repo=tools&glob=secret-looking")
	req, err := http.NewRequest(http.MethodPost, g.url("/_admin/login"), strings.NewReader("password=s3cret-admin"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := g.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var objects, login map[string]any
	eventually(t, "the two admin UI lines", func() bool {
		var ok1, ok2 bool
		objects, ok1 = g.logs.lineFor("/_admin/objects")
		login, ok2 = g.logs.lineFor("/_admin/login")
		return ok1 && ok2
	})
	for _, attrs := range []map[string]any{objects, login} {
		if attrs["status"] != int64(200) || attrs["client"] == nil {
			t.Errorf("%v", attrs)
		}
		for _, key := range []string{"repo", "result"} {
			if _, ok := attrs[key]; ok {
				t.Errorf("the line carries a %s: %v", key, attrs)
			}
		}
	}
	if login["method"] != http.MethodPost {
		t.Errorf("%v", login)
	}
	g.logs.mu.Lock()
	for _, r := range g.logs.records {
		if line := fmt.Sprint(r.Message, r); strings.Contains(line, "s3cret-admin") || strings.Contains(line, "secret-looking") {
			t.Errorf("a log record carries the body or the query: %s", line)
		}
	}
	g.logs.mu.Unlock()
	if _, body := g.get("/_metrics"); strings.Contains(body, "_admin") {
		t.Errorf("/_admin/ was counted in the metrics:\n%s", body)
	}
}
