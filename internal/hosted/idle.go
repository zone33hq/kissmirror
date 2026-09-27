package hosted

import (
	"errors"
	"io"
	"net/http"
	"time"
)

// IdleBody returns body behind a rolling read deadline of idle (Plan P
// ruling R8): the server's ReadTimeout covers a request's whole read, and a
// large upload on a slow link must not be cut while it keeps arriving, only
// once it stalls. Each read moves the connection's deadline to idle from now
// (at most every idle/8, so that a fast body does not pay for it on every
// buffer), and the end of the body lifts it: the server sets its own again
// for the next request. A ResponseWriter that cannot set a deadline (a test
// recorder) leaves the body as it is.
//
// The first deadline is set here, not at the first read (review I5): what
// happens before the body is read (the disk check, a cleanup it waits for)
// must not run into the ReadTimeout either, and the upload handler wraps the
// body before it asks for anything.
func IdleBody(w http.ResponseWriter, body io.Reader, idle time.Duration) io.Reader {
	b := &idleBody{rc: http.NewResponseController(w), body: body, idle: idle}
	b.move(time.Now())
	return b
}

type idleBody struct {
	rc    *http.ResponseController
	body  io.Reader
	idle  time.Duration
	set   time.Time // when the deadline was last moved
	off   bool      // the writer cannot set deadlines
	ended bool
}

// move sets the connection's read deadline to idle from now.
func (b *idleBody) move(now time.Time) {
	if err := b.rc.SetReadDeadline(now.Add(b.idle)); errors.Is(err, http.ErrNotSupported) {
		b.off = true
	}
	b.set = now
}

func (b *idleBody) Read(p []byte) (int, error) {
	if !b.off && !b.ended {
		if now := time.Now(); now.Sub(b.set) >= b.idle/8 {
			b.move(now)
		}
	}
	n, err := b.body.Read(p)
	if err == io.EOF && !b.off && !b.ended {
		b.ended = true
		b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}
