package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"
)

// The tunnel listener (tunnel spec §5) runs beside the others: bound by
// Listen, served by Serve, stopped by Shutdown. What it serves is
// internal/tunnel's; this file only gives it a socket, the instance's TLS
// and its place in the shutdown of §8.3.

// tunnelCloseWait bounds how long Shutdown waits, once every tunnel has been
// closed, for their handlers to write their last line and record: closing a
// conn ends its relay at once, so this is only ever reached by a handler
// that is stuck, which must not hold the process.
const tunnelCloseWait = 5 * time.Second

// listenTunnel binds the tunnel listener; s.mu is held. Over TLS it offers
// http/1.1 only (§5.2): the listener reads one HTTP/1.1 CONNECT itself, and
// a client that negotiated h2 would send it a preface it does not speak.
// The clone keeps the other listeners' config untouched, whose empty
// NextProtos is their own decision (see the package comment).
func (s *Server) listenTunnel() error {
	if s.tunnel == nil || s.tunnelLn != nil {
		return nil
	}
	ln, err := net.Listen("tcp", s.cfg.Tunnel.Listen)
	if err != nil {
		return fmt.Errorf("server: tunnel listen on %q: %w", s.cfg.Tunnel.Listen, err)
	}
	if s.tlsCfg != nil {
		c := s.tlsCfg.Clone()
		c.NextProtos = []string{"http/1.1"}
		ln = tls.NewListener(ln, c)
	}
	s.tunnelLn = ln
	return nil
}

// TunnelAddr is the tunnel listener's bound address: empty when there is no
// tunnel listener, or before Listen.
func (s *Server) TunnelAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tunnelLn == nil {
		return ""
	}
	return s.tunnelLn.Addr().String()
}

// serveTunnel runs the tunnel listener until StopAccepting, and returns a
// function that waits for it; with no tunnel listener both do nothing.
func (s *Server) serveTunnel() (wait func()) {
	s.mu.Lock()
	ln := s.tunnelLn
	s.mu.Unlock()
	if s.tunnel == nil || ln == nil {
		return func() {}
	}
	done := make(chan error, 1)
	go func() { done <- s.tunnel.Serve(ln) }()
	return func() {
		// Stopping is idempotent: Shutdown has normally done it already,
		// and on a failed public listener this is what ends the loop.
		s.tunnel.StopAccepting()
		if err := <-done; err != nil && !errors.Is(err, net.ErrClosed) {
			s.log.Error("the tunnel listener stopped", "err", err)
		}
	}
}

// closeTunnel stops the tunnel listener and closes every tunnel at once:
// what a cancelled Serve and a failed public listener ask for.
func (s *Server) closeTunnel() {
	if s.tunnel != nil {
		s.tunnel.StopAccepting()
		s.tunnel.CloseAll()
	}
}

// stopTunnelAccepting is the start of §8.3: the listener closes at once,
// with the admin one, rather than after the drain like the public one,
// since no load balancer takes a tunnel listener out of rotation. It
// returns a function to call when Shutdown returns, which ends the watch of
// ctx: a cancelled ctx (the second signal) closes every tunnel at once.
func (s *Server) stopTunnelAccepting(ctx context.Context) (stop func()) {
	if s.tunnel == nil {
		return func() {}
	}
	s.tunnel.StopAccepting()
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			s.tunnel.CloseAll()
		case <-done:
		}
	}()
	return func() { close(done) }
}

// endTunnels is the end of §8.3: the open tunnels have had the drain, and
// keep what is left of the grace (graceCtx), then are closed. A tunnel cut
// there is the designed end of a shutdown, so it is a line in the log and
// not an error: unlike an HTTP handler, a tunnel writes nothing to the
// store or the index that a cut could leave half done.
func (s *Server) endTunnels(graceCtx context.Context) {
	if s.tunnel == nil {
		return
	}
	if err := s.tunnel.Wait(graceCtx); err != nil {
		s.log.Info("open tunnels were closed at the end of the grace", "open", len(s.tunnel.Open()))
	}
	s.tunnel.CloseAll()
	wait, cancel := context.WithTimeout(context.Background(), tunnelCloseWait)
	defer cancel()
	if err := s.tunnel.Wait(wait); err != nil {
		s.log.Warn("tunnel connections still running after they were closed", "after", tunnelCloseWait.String())
	}
}
