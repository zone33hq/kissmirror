package hosted

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// idleServer serves a handler that reads the whole body through IdleBody and
// answers how many bytes it got, or the read's error, behind a server whose
// ReadTimeout (readTimeout) is what the real one's 30 s stands for.
func idleServer(t *testing.T, readTimeout, idle time.Duration) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, IdleBody(w, r.Body, idle))
		if err != nil {
			http.Error(w, "read: "+err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "got %d", n)
	}))
	srv.Config.ReadTimeout = readTimeout
	srv.Start()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// trickle sends a chunked PUT whose body arrives a chunk every gap, for
// chunks times, and returns the answer's first line, or the error of a
// connection the server closed.
func trickle(t *testing.T, addr string, chunks int, gap time.Duration) (string, error) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "PUT /tools/f HTTP/1.1\r\nHost: %s\r\nTransfer-Encoding: chunked\r\n\r\n", addr)
	for i := 0; i < chunks; i++ {
		time.Sleep(gap)
		if _, err := fmt.Fprintf(conn, "1\r\nx\r\n"); err != nil {
			return "", err
		}
	}
	if _, err := fmt.Fprintf(conn, "0\r\n\r\n"); err != nil {
		return "", err
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return fmt.Sprintf("%d %s", resp.StatusCode, strings.TrimSpace(string(b))), nil
}

// Ruling R8: an upload that keeps sending outlives the server's ReadTimeout
// (the 3-minute upload over a 30 s timeout, scaled down), and one that
// stalls past the idle deadline is cut.
func TestIdleBodyOutlivesTheReadTimeoutWhileTheBodyFlows(t *testing.T) {
	addr := idleServer(t, 300*time.Millisecond, 250*time.Millisecond)
	// 1.2 s of body, a byte every 60 ms: four times the ReadTimeout.
	got, err := trickle(t, addr, 20, 60*time.Millisecond)
	if err != nil || got != "200 got 20" {
		t.Fatalf("a flowing upload: %q, %v", got, err)
	}
}

func TestIdleBodyCutsAStalledUpload(t *testing.T) {
	addr := idleServer(t, 10*time.Second, 200*time.Millisecond)
	// The first chunk comes at once, then nothing for longer than idle.
	start := time.Now()
	got, err := trickle(t, addr, 2, 700*time.Millisecond)
	if err == nil && strings.HasPrefix(got, "200") {
		t.Fatalf("a stalled upload was accepted: %q", got)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the stall was cut after %v, not after the idle deadline", took)
	}
}

// Without IdleBody the server's ReadTimeout cuts the same flowing upload:
// the test above proves something.
func TestReadTimeoutAloneCutsAFlowingUpload(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			http.Error(w, "read: "+err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, "done")
	}))
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	t.Cleanup(srv.Close)
	got, err := trickle(t, srv.Listener.Addr().String(), 20, 60*time.Millisecond)
	if err == nil && strings.HasPrefix(got, "200") {
		t.Fatalf("the ReadTimeout did not cut the upload: %q", got)
	}
}

// A writer that cannot set deadlines leaves the body as it is.
func TestIdleBodyOnARecorder(t *testing.T) {
	w := httptest.NewRecorder()
	b, err := io.ReadAll(IdleBody(w, strings.NewReader("abc"), time.Second))
	if err != nil || string(b) != "abc" {
		t.Errorf("%q %v", b, err)
	}
}
