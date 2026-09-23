package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// syncBuffer collects the log while the server writes it from its own
// goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// instance is a `serve` running in this process, with the signals and the
// bound address in the test's hands.
type instance struct {
	t      *testing.T
	addr   string
	data   string
	signal chan os.Signal
	code   chan int
	out    *syncBuffer
	log    *syncBuffer

	stopped bool
	exit    int
}

// startServe writes a configuration with a raw repo pointing at up, and runs
// `serve` until the test signals it.
func startServe(t *testing.T, data, upURL string, extra ...string) *instance {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
data: %q
shutdown_drain: 0s
repos:
  tools:
    format: raw
    upstreams:
      - name: up
        url: %q
`, data, upURL+"/")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	in := &instance{
		t: t, data: data, signal: make(chan os.Signal, 2), code: make(chan int, 1),
		out: &syncBuffer{}, log: &syncBuffer{},
	}
	args := append([]string{"--config", cfg, "--allow-case-insensitive-fs"}, extra...)
	ready := make(chan string, 1)
	go func() {
		in.code <- serveWith(args, in.out, in.log, serveHooks{
			signals: in.signal,
			ready:   func(addr string) { ready <- addr },
		})
	}()
	select {
	case in.addr = <-ready:
	case code := <-in.code:
		t.Fatalf("serve exited with %d before listening: %s", code, in.log.String())
	case <-time.After(20 * time.Second):
		t.Fatal("serve never reported an address")
	}
	t.Cleanup(func() { in.stop() })
	return in
}

func (in *instance) get(path string) (*http.Response, string) {
	in.t.Helper()
	resp, err := http.Get("http://" + in.addr + path)
	if err != nil {
		in.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// stop sends one signal and waits for the exit code; a second call returns
// the code it already has, so that a test and the cleanup can both call it.
func (in *instance) stop() int {
	in.t.Helper()
	if in.stopped {
		return in.exit
	}
	in.stopped = true
	in.signal <- syscall.SIGTERM
	select {
	case in.exit = <-in.code:
	case <-time.After(20 * time.Second):
		in.t.Errorf("serve did not stop: %s", in.log.String())
		in.exit = -1
	}
	return in.exit
}

func upstreamServing(t *testing.T, files map[string]string) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(up.Close)
	return up
}

func TestServe(t *testing.T) {
	up := upstreamServing(t, map[string]string{"/dist/tool.tar.gz": "the bytes"})
	in := startServe(t, t.TempDir(), up.URL)

	if resp, body := in.get("/_health"); resp.StatusCode != http.StatusOK || body != "ok\n" {
		t.Fatalf("health: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/tools/dist/tool.tar.gz"); resp.StatusCode != http.StatusOK || body != "the bytes" {
		t.Fatalf("raw: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/"); resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, "KissMirror ") {
		t.Fatalf("root: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/_guides/tools/curl"); resp.StatusCode != http.StatusOK || !strings.Contains(body, in.addr) {
		t.Fatalf("guides: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/_metrics"); resp.StatusCode != http.StatusOK || !strings.Contains(body, "kissmirror_build_info") {
		t.Fatalf("metrics: status %d, body %q", resp.StatusCode, body)
	}
	// The index is written while the server runs, and describes what was
	// downloaded.
	eventually(t, "the object to be indexed", func() bool {
		ix, err := index.Open(filepath.Join(in.data, index.FileName))
		if err != nil {
			return false
		}
		defer ix.Close()
		_, ok, _ := ix.Get("tools", "up", "dist/tool.tar.gz")
		return ok
	})

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d, log: %s", code, in.log.String())
	}
	log := in.log.String()
	for _, want := range []string{`"msg":"listening"`, in.addr, `"msg":"shutting down"`, `"msg":"stopped"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log does not contain %q:\n%s", want, log)
		}
	}
	// One line per client request (§11.5).
	if !strings.Contains(log, `"path":"/tools/dist/tool.tar.gz"`) || !strings.Contains(log, `"result":"miss"`) {
		t.Errorf("the request log is missing:\n%s", log)
	}
	// Nothing was in flight, so the grace was never reached and the log says
	// nothing about cut requests.
	if strings.Contains(log, "cut after the grace") {
		t.Errorf("a clean shutdown warned about the grace:\n%s", log)
	}
}

// Ruling 1: serving never needs the index, so an index that cannot be opened
// must not keep the server from starting.
func TestServeStartsWithoutAnIndex(t *testing.T) {
	data := t.TempDir()
	// Format the data directory, then put a directory where the index file
	// goes: SQLite cannot open it, and no chmod is involved, so the test
	// behaves the same as root and as a plain user.
	st, err := store.OpenFS(data, store.FSOptions{AllowCaseInsensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	if err := os.Mkdir(filepath.Join(data, index.FileName), 0o755); err != nil {
		t.Fatal(err)
	}

	up := upstreamServing(t, map[string]string{"/a.txt": "served anyway"})
	in := startServe(t, data, up.URL)
	if resp, body := in.get("/_health"); resp.StatusCode != http.StatusOK || body != "ok\n" {
		t.Fatalf("health: status %d, body %q", resp.StatusCode, body)
	}
	if resp, body := in.get("/tools/a.txt"); resp.StatusCode != http.StatusOK || body != "served anyway" {
		t.Fatalf("raw: status %d, body %q", resp.StatusCode, body)
	}
	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if log := in.log.String(); !strings.Contains(log, "the index could not be opened") {
		t.Errorf("the failure was not reported:\n%s", log)
	}
}

// A second signal skips the drain.
func TestServeSecondSignalSkipsTheDrain(t *testing.T) {
	up := upstreamServing(t, nil)
	data := t.TempDir()
	cfg := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`builtin_repos: false
listen: "127.0.0.1:0"
data: %q
shutdown_drain: 10m
repos:
  tools:
    format: raw
    upstreams: [{name: up, url: %q}]
`, data, up.URL+"/")
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	signals := make(chan os.Signal, 2)
	code := make(chan int, 1)
	logs := &syncBuffer{}
	ready := make(chan string, 1)
	go func() {
		code <- serveWith([]string{"--config", cfg, "--allow-case-insensitive-fs"}, io.Discard, logs,
			serveHooks{signals: signals, ready: func(a string) { ready <- a }})
	}()
	addr := <-ready

	signals <- syscall.SIGTERM
	// The drain is ten minutes: the server answers 503 and keeps serving.
	eventually(t, "the drain to begin", func() bool {
		resp, err := http.Get("http://" + addr + "/_health")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusServiceUnavailable
	})
	signals <- syscall.SIGINT
	select {
	case c := <-code:
		if c != 0 {
			t.Fatalf("exit code %d: %s", c, logs.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the second signal did not skip the drain: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "the drain is skipped") {
		t.Errorf("the skip was not reported:\n%s", logs.String())
	}
}

func TestServeUsage(t *testing.T) {
	for _, args := range [][]string{{"serve", "extra"}, {"serve", "--nope"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
	code, _, errs := runCLI("serve", "--config", filepath.Join(t.TempDir(), "absent.yaml"))
	if code != 1 || !strings.Contains(errs, "absent.yaml") {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
}

func TestNewLogger(t *testing.T) {
	for _, tc := range []struct {
		level, format string
		ok            bool
	}{
		{"info", "json", true}, {"debug", "text", true}, {"warn", "", true},
		{"nope", "json", false}, {"info", "xml", false},
	} {
		_, err := newLogger(config.Log{Level: tc.level, Format: tc.format}, io.Discard)
		if (err == nil) != tc.ok {
			t.Errorf("level %q format %q: %v", tc.level, tc.format, err)
		}
	}
}

// eventually waits for something another goroutine brings about.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Cutting what is still in flight when the grace runs out is the designed end
// of a shutdown (spec §11.1), so `serve` warns and exits 0: reported as a
// failure it would make systemd mark every busy restart `failed`.
func TestServeGraceTimeoutIsAWarningNotAFailure(t *testing.T) {
	// The grace is shortened before the server is started, and restored after
	// it has exited, so that only this goroutine ever touches the variable.
	saved := shutdownGrace
	t.Cleanup(func() { shutdownGrace = saved })
	shutdownGrace = 200 * time.Millisecond

	// An upstream that holds the answer back, so that one request is still in
	// flight when the listener closes. It is released by the cleanup — which
	// runs after `serve` has exited — and, as a safety valve should a shutdown
	// ever wait on the fetch, by a bound far above the grace: nothing here
	// waits on a sleep for its verdict.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
		io.WriteString(w, "too late")
	}))
	// Registered in this order so that the cleanups run the other way round:
	// `serve` is stopped, then the handler is released, and only then does
	// httptest wait for it in Close.
	t.Cleanup(up.Close)
	t.Cleanup(func() { close(release) })

	in := startServe(t, t.TempDir(), up.URL)
	go func() {
		resp, err := http.Get("http://" + in.addr + "/tools/slow.bin")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}()
	select {
	case <-entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the upstream was never asked for the file")
	}

	if code := in.stop(); code != 0 {
		t.Fatalf("exit code %d, want 0; log: %s", code, in.log.String())
	}
	log := in.log.String()
	if !strings.Contains(log, "requests still in flight were cut after the grace") {
		t.Errorf("the grace timeout was not reported as a warning:\n%s", log)
	}
	if strings.Contains(log, `"level":"ERROR"`) {
		t.Errorf("a designed shutdown logged an error:\n%s", log)
	}
}
