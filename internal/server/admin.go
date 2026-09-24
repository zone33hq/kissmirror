package server

import (
	"errors"
	"net"
	"net/http"
)

// The admin listener of spec §11.1. It is a second http.Server on a second
// listener rather than a route of the public one, because what separates the
// two is the socket: the admin API has no authentication in step 1, so the
// only thing standing between it and the internet is which address it binds.
// A route could be reached by anyone who reaches the public port.
//
// It carries no TLS (loopback, and a certificate for 127.0.0.1 is a fiction)
// and it is not drained (nothing load-balances it).

// adminNotLoopback is the warning of spec §11.1. It is a constant because
// `serve` records the same finding as an event, word for word.
const adminNotLoopback = "the admin listener is not on loopback and the admin API has no authentication: " +
	"anyone who reaches this address can purge the cache"

// setUpAdmin builds the second server when there is a handler and an address
// for it, and warns when that address is not loopback.
func (s *Server) setUpAdmin(o Options) error {
	if o.Admin == nil {
		return nil
	}
	addr := o.AdminListen
	if addr == "" {
		addr = o.Config.AdminListen
	}
	if addr == "" {
		// A handler with nowhere to listen is a wiring mistake, and a silent
		// one: the operator would find out by running `kissmirror admin`.
		return errNoAdminAddr
	}
	if !IsLoopback(addr) {
		s.log.Warn(adminNotLoopback, "admin_listen", addr)
	}
	s.adminAddr = addr
	s.adminSrv = &http.Server{
		Handler:           o.Admin,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          errorLog(s.log),
	}
	return nil
}

// AdminAddr is the bound address of the admin listener, empty when there is
// none or before Listen.
func (s *Server) AdminAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adminLn == nil {
		return ""
	}
	return s.adminLn.Addr().String()
}

// closeAdmin stops the admin listener at once. It is called from Shutdown,
// from Serve's own cleanup and from the context watcher, so it is idempotent.
func (s *Server) closeAdmin() {
	s.mu.Lock()
	srv := s.adminSrv
	s.mu.Unlock()
	if srv == nil {
		return
	}
	s.adminOnce.Do(func() { srv.Close() })
}

// IsLoopback reports whether a listen address is reachable only from this
// host: an explicit loopback address, or a host name that resolves to
// loopback alone. An address with no host — ":8081" — is every interface,
// which is not loopback.
//
// It is exported because `serve` records the same finding as an event, and
// two answers to "is this loopback?" would eventually disagree.
func IsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	// A name: it is loopback only when everything it resolves to is. A name
	// that does not resolve is not assumed to be safe.
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return false
		}
	}
	return true
}

// errNoAdminAddr is the wiring mistake above.
var errNoAdminAddr = errors.New("server: an admin handler was given without an address to listen on (set admin_listen, or Options.AdminListen)")
