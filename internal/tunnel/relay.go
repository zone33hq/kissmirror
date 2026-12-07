package tunnel

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// ErrIdle is what Relay returns when it closed both sides because nothing
// moved in either direction for the idle timeout (tunnel spec §5.4).
var ErrIdle = errors.New("tunnel idle")

// Counters are the bytes a tunnel moved. In is client to destination. They are
// atomic because the relay writes them while `tunnel ls` and the end-of-tunnel
// log line read them (§9).
type Counters struct {
	In, Out atomic.Int64
}

// activity is the instant of the last byte in either direction, in UnixNano.
type activity struct{ last atomic.Int64 }

// countingWriter counts what passes and notes the activity: the idle timer
// must restart on a byte in either direction, and a long one-way download is
// not idle.
type countingWriter struct {
	w io.Writer
	n *atomic.Int64
	a *activity
}

func (c countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if n > 0 {
		c.n.Add(int64(n))
		c.a.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// closeWriter is what TCP and TLS connections have: half-close, so that the
// end of one direction reaches the peer as an EOF while the other keeps flowing.
type closeWriter interface{ CloseWrite() error }

// Relay copies bytes both ways between client and dest until both directions
// have ended, or until idle has passed with no byte in either direction (then
// ErrIdle). A direction that ends cleanly half-closes the other side's write
// half when the conn can (§5.4); a conn that cannot is closed, which ends the
// opposite direction too. An error on a copy closes both conns: the tunnel is
// broken, and waiting for the other direction would only hold its slot (§8.2).
// Both conns are closed and both copy goroutines have ended when it returns.
func Relay(client, dest net.Conn, idle time.Duration, c *Counters) error {
	var act activity
	act.last.Store(time.Now().UnixNano())
	var idled atomic.Bool
	stop := make(chan struct{})
	var once sync.Once
	closeBoth := func() {
		once.Do(func() { client.Close(); dest.Close() })
	}

	// Check every quarter of the timeout, so that a tunnel is closed at most
	// idle*1.25 after its last byte, but at most a second apart so that a
	// large timeout does not wake a thousand tunnels more than that.
	tick := min(idle/4, time.Second)
	if tick <= 0 {
		tick = time.Millisecond
	}
	var watcher, pipes sync.WaitGroup
	watcher.Add(1)
	go func() {
		defer watcher.Done()
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if time.Since(time.Unix(0, act.last.Load())) >= idle {
					idled.Store(true)
					closeBoth()
					return
				}
			}
		}
	}()

	pipe := func(dst, src net.Conn, n *atomic.Int64) {
		defer pipes.Done()
		_, err := io.Copy(countingWriter{dst, n, &act}, src)
		if err != nil {
			closeBoth()
			return
		}
		if cw, ok := dst.(closeWriter); ok && cw.CloseWrite() == nil {
			return
		}
		closeBoth()
	}
	pipes.Add(2)
	go pipe(dest, client, &c.In)
	go pipe(client, dest, &c.Out)
	pipes.Wait()
	close(stop)
	watcher.Wait()
	closeBoth()

	if idled.Load() {
		return ErrIdle
	}
	// The errors of a copy are the ordinary end of a tunnel (a reset, or a
	// conn closed by the other direction's failure): the server logs the
	// bytes and the duration, not why a peer hung up.
	return nil
}
