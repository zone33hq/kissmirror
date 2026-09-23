package server

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// A handler that panics must not take the process with it, and must not tell
// the client what broke.
func TestPanicBecomesA500(t *testing.T) {
	g := newRig(t)
	g.setStub(func(http.ResponseWriter, *http.Request) { panic("the secret is 42") })
	resp, body := g.get("/stubs/boom")
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if strings.Contains(body, "42") {
		t.Errorf("the panic reached the client: %q", body)
	}
	if attrs, ok := g.logs.find("panic while answering a request"); !ok {
		t.Error("the panic was not logged")
	} else if attrs["stack"] == nil || attrs["path"] != "/stubs/boom" {
		t.Errorf("attrs %v", attrs)
	}
	// The server is still there.
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after a panic: /_health is %d", resp.StatusCode)
	}
}

// A panic after the header was sent cannot be turned into a 500: the client
// must see a broken transfer, never a short body that looks complete.
func TestPanicAfterTheHeaderBreaksTheTransfer(t *testing.T) {
	g := newRig(t)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "half")
		panic("too late")
	})
	if _, _, err := g.try(http.MethodGet, "/stubs/boom"); err == nil {
		t.Error("the client was given a body that looks complete")
	}
	if _, ok := g.logs.find("panic while answering a request"); !ok {
		t.Error("the panic was not logged")
	}
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after a panic: /_health is %d", resp.StatusCode)
	}
}

// A flush commits the header even when no byte of the body was written: a
// panic after one is as late as a panic after a Write, and must break the
// transfer rather than write a 500 the client reads as the body of the 200 it
// already has.
func TestPanicAfterAFlushBreaksTheTransfer(t *testing.T) {
	g := newRig(t)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		panic("too late")
	})
	resp, body, err := g.try(http.MethodGet, "/stubs/boom")
	if err == nil {
		t.Errorf("status %d, body %q: the client was given an answer that looks complete", resp.StatusCode, body)
	}
	if strings.Contains(body, "internal error") {
		t.Errorf("a 500 was written after the header: %q", body)
	}
	if _, ok := g.logs.find("panic while answering a request"); !ok {
		t.Error("the panic was not logged")
	}
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after a panic: /_health is %d", resp.StatusCode)
	}
}

// http.ErrAbortHandler is how the engine drops a connection on purpose, when
// a body could not be delivered whole: it must reach net/http untouched, and
// leave no panic in the log.
func TestAbortHandlerIsRePanicked(t *testing.T) {
	g := newRig(t)
	g.setStub(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "short")
		panic(http.ErrAbortHandler)
	})
	_, _, err := g.try(http.MethodGet, "/stubs/abort")
	if err == nil {
		t.Fatal("an aborted body must break the transfer")
	}
	if _, ok := g.logs.find("panic while answering a request"); ok {
		t.Error("a deliberate abort must not be logged as a panic")
	}
	if resp, _ := g.get("/_health"); resp.StatusCode != http.StatusOK {
		t.Errorf("after an abort: /_health is %d", resp.StatusCode)
	}
}

func TestAllowGetHead(t *testing.T) {
	g := newRig(t)
	// HEAD reaches the fixed endpoints and carries no body.
	for _, path := range []string{"/", "/_health", "/_metrics"} {
		resp, body, err := g.try(http.MethodHead, path)
		if err != nil {
			t.Fatalf("HEAD %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK || body != "" {
			t.Errorf("HEAD %s: status %d, body %q", path, resp.StatusCode, body)
		}
	}
}
