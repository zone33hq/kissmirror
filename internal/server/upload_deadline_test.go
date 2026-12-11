package server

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

	"github.com/zone33hq/kissmirror/internal/hosted"
)

// The idle deadline through the whole stack: the server's own
// ResponseWriter wrappers let an upload's ResponseController move the
// connection's read deadline, so a body that keeps arriving outlives
// ReadTimeout, and one that stalls is cut. The stack is served here with a
// ReadTimeout of 300 ms, standing for the listener's 30 s.
func TestAnUploadOutlivesTheReadTimeoutThroughTheStack(t *testing.T) {
	g := newRig(t)
	g.setStub(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, hosted.IdleBody(w, r.Body, 250*time.Millisecond))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, "got %d", n)
	})
	front := httptest.NewUnstartedServer(g.srv.Handler())
	front.Config.ReadTimeout = 300 * time.Millisecond
	front.Start()
	defer front.Close()
	send := func(chunks int, gap time.Duration) string {
		conn, err := net.Dial("tcp", front.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		fmt.Fprintf(conn, "PUT /stubs/f HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n")
		for i := 0; i < chunks; i++ {
			time.Sleep(gap)
			if _, err := io.WriteString(conn, "1\r\nx\r\n"); err != nil {
				return "write: " + err.Error()
			}
		}
		io.WriteString(conn, "0\r\n\r\n")
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			return "read: " + err.Error()
		}
		return strings.TrimSpace(line)
	}
	if got := send(20, 60*time.Millisecond); !strings.Contains(got, " 200 ") {
		t.Errorf("a body flowing for four ReadTimeouts: %q", got)
	}
	if got := send(2, 700*time.Millisecond); strings.Contains(got, " 200 ") {
		t.Errorf("a stalled body was read whole: %q", got)
	}
}
