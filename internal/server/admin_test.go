package server

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/metrics"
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

// Binding the admin API away from loopback stops the start (auth spec §6.6,
// amended by the fix wave, I4): it acts as root over users, tokens and the
// cache with no authentication of its own, so the address is the whole of
// its protection. The refusal says why and what to do instead.
func TestAdminListenerRefusesANonLoopbackAddress(t *testing.T) {
	var reached bool
	for _, addr := range []string{"0.0.0.0:0", ":8081", "10.0.0.1:8081", "[::]:8081"} {
		_, err := New(Options{
			Config: &config.Config{Listen: "127.0.0.1:0", AdminListen: addr}, Registry: metrics.NewRegistry(),
			Admin: adminStub(&reached),
		})
		if err == nil || !strings.Contains(err.Error(), addr) || !strings.Contains(err.Error(), "root over users and tokens") ||
			!strings.Contains(err.Error(), "SSH") {
			t.Errorf("admin_listen %s: %v", addr, err)
		}
	}
	if _, err := New(Options{
		Config:   &config.Config{Listen: "127.0.0.1:0", AdminListen: "127.0.0.1:0"},
		Registry: metrics.NewRegistry(), Admin: adminStub(&reached),
	}); err != nil {
		t.Fatalf("a loopback admin listener: %v", err)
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
