package server

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/metrics"
)

// adminStub answers on the admin listener and remembers that it was reached.
func adminStub(reached *bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*reached = true
		io.WriteString(w, `{"ok":true}`)
	})
}

// The admin API is a second listener, not a route: what separates it from the
// internet is which address it binds (spec §11.1).
func TestAdminListenerIsSeparate(t *testing.T) {
	var reached bool
	g := newRig(t, func(o *rigOptions) { o.Admin = adminStub(&reached) })

	addr := g.srv.AdminAddr()
	if addr == "" || addr == g.srv.Addr() {
		t.Fatalf("admin addr %q, public addr %q", addr, g.srv.Addr())
	}
	// The rig's client, like every other request here: http.DefaultClient has
	// no timeout, so a listener that stopped answering would hang the test
	// instead of failing it.
	resp, err := g.client.Get("http://" + addr + "/status")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "ok") {
		t.Fatalf("status %d, body %q", resp.StatusCode, body)
	}
	if !reached {
		t.Error("the admin handler was not reached")
	}
	// And it is nowhere on the public listener.
	if resp, _ := g.get("/status"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("the admin API answers on the public listener: %d", resp.StatusCode)
	}
}

// The operator's own socket gets the same two wrappers as the public one: a
// line per request (spec §11.5 — only purge and invalidate log themselves),
// and a recovered panic instead of a dead process.
func TestAdminRequestsAreLoggedAndRecovered(t *testing.T) {
	g := newRig(t, func(o *rigOptions) {
		o.Admin = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/boom" {
				panic("an admin handler broke")
			}
			io.WriteString(w, `{"ok":true}`)
		})
	})
	base := "http://" + g.srv.AdminAddr()

	resp, err := g.client.Get(base + "/objects?repo=tools")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	var attrs map[string]any
	eventually(t, "the admin request to be logged", func() bool {
		for _, candidate := range g.logs.all("request") {
			if candidate["listener"] == "admin" {
				attrs = candidate
				return true
			}
		}
		return false
	})
	if attrs["path"] != "/objects" || attrs["status"] != int64(200) || attrs["bytes"] != int64(11) {
		t.Errorf("%v: the line must name the path, the status and the bytes", attrs)
	}
	if attrs["method"] != http.MethodGet || attrs["client"] == "" {
		t.Errorf("%v", attrs)
	}

	// A panic is answered, not fatal, and the process is still serving.
	resp, err = g.client.Get(base + "/boom")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("a panicking admin handler answered %d", resp.StatusCode)
	}
	if resp, err := g.client.Get(base + "/objects"); err != nil {
		t.Errorf("the admin listener died with the panic: %v", err)
	} else {
		resp.Body.Close()
	}
}

// The admin listener closes with the public one, at once: nothing
// load-balances it, so there is nothing to drain.
func TestAdminListenerClosesOnShutdown(t *testing.T) {
	var reached bool
	g := newRig(t, func(o *rigOptions) { o.Admin = adminStub(&reached) })
	addr := g.srv.AdminAddr()

	// The rig's cleanup shuts the server down too and waits for Serve; this
	// one only proves that the admin socket is gone as soon as Shutdown
	// returns, so it does not consume the served channel.
	if err := g.srv.Shutdown(ctx, 0, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the admin listener to close", func() bool {
		c, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return true
		}
		c.Close()
		return false
	})
}

// Binding the admin API away from loopback is warned about at start: it has
// no authentication, so the address is the whole of its protection.
func TestAdminListenerWarnsWhenItIsNotLoopback(t *testing.T) {
	var reached bool
	logs := &logRecorder{}
	cfg := &config.Config{Listen: "127.0.0.1:0", AdminListen: "0.0.0.0:0"}
	srv, err := New(Options{
		Config: cfg, Registry: metrics.NewRegistry(), Logger: slog.New(logs),
		Admin: adminStub(&reached),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = srv
	attrs, ok := logs.find(AdminNotLoopback)
	if !ok {
		t.Fatal("no warning about a non-loopback admin listener")
	}
	if attrs["admin_listen"] != "0.0.0.0:0" {
		t.Errorf("admin_listen %v", attrs["admin_listen"])
	}

	// And nothing is said about the default.
	quiet := &logRecorder{}
	if _, err := New(Options{
		Config:   &config.Config{Listen: "127.0.0.1:0", AdminListen: "127.0.0.1:0"},
		Registry: metrics.NewRegistry(), Logger: slog.New(quiet), Admin: adminStub(&reached),
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := quiet.find(AdminNotLoopback); ok {
		t.Error("a loopback admin listener was warned about")
	}
}

// A handler with nowhere to listen is a wiring mistake, and a silent one: the
// operator would find out by running `kissmirror admin`.
func TestAdminHandlerWithoutAnAddressIsAStartupError(t *testing.T) {
	var reached bool
	_, err := New(Options{
		Config: &config.Config{Listen: "127.0.0.1:0"}, Registry: metrics.NewRegistry(),
		Admin: adminStub(&reached),
	})
	if err == nil || !strings.Contains(err.Error(), "admin_listen") {
		t.Fatalf("err %v", err)
	}
}

// Without a handler there is no second listener at all: an open port that
// answers nothing is worse than no port.
func TestNoAdminHandlerNoListener(t *testing.T) {
	g := newRig(t)
	if addr := g.srv.AdminAddr(); addr != "" {
		t.Fatalf("admin addr %q", addr)
	}
}

func TestIsLoopback(t *testing.T) {
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:8081", true},
		{"127.5.5.5:8081", true},
		{"[::1]:8081", true},
		{"localhost:8081", true},
		{":8081", false},
		{"0.0.0.0:8081", false},
		{"[::]:8081", false},
		{"10.0.0.1:8081", false},
		{"nonsense", false},
	} {
		if got := IsLoopback(tc.addr); got != tc.want {
			t.Errorf("IsLoopback(%q) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}
