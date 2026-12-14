package upstream

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
)

// LocalAddressError is the refusal of a connection to a loopback,
// unspecified or link-local address on behalf of a host name the operator did
// not configure (core spec §7.1).
type LocalAddressError struct {
	Host string
	Addr netip.Addr
}

func (e *LocalAddressError) Error() string {
	return fmt.Sprintf("%s resolves to %s, a local address: only a host the configuration names may be reached there", e.Host, e.Addr)
}

// isLocal reports whether a is an address of this machine or of its link:
// loopback, unspecified (which reaches this machine) or link-local (cloud
// metadata services live at 169.254.169.254).
func isLocal(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsUnspecified() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast()
}

// configuredHosts lists the host names the operator wrote down for an
// upstream: its URL, its file_hosts and token_realms, and the proxy it goes
// through. Those may be local: a mirror of a registry on the same machine, a
// proxy on localhost. Any other name reaches the client in an upstream's
// answer, a redirect's Location, and an upstream must not be able to point
// KissMirror at the admin API on loopback or at a metadata service.
func configuredHosts(base *url.URL, up *config.Upstream, egress config.Egress) map[string]bool {
	hosts := map[string]bool{strings.ToLower(base.Hostname()): true}
	for _, h := range up.FileHosts {
		hosts[strings.ToLower(h)] = true
	}
	for _, h := range up.TokenRealms {
		hosts[strings.ToLower(h)] = true
	}
	proxies := []string{egress.Proxy}
	if egress.Proxy == "" {
		for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
			proxies = append(proxies, os.Getenv(k))
		}
	}
	for _, p := range proxies {
		if p == "" {
			continue
		}
		if !strings.Contains(p, "://") {
			p = "http://" + p
		}
		if u, err := url.Parse(p); err == nil && u.Hostname() != "" {
			hosts[strings.ToLower(u.Hostname())] = true
		}
	}
	return hosts
}

// localHost reports whether a configured host name is this machine by
// itself: "localhost" or a local literal. An upstream configured there was
// pointed at this machine on purpose, and its redirects may stay on it.
func localHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && isLocal(a)
}

// dialFunc returns the transport's dialer: a host the configuration names is
// dialled as it resolves; any other is refused a local address, checked on
// the address actually connected to, so that a name resolving to 127.0.0.1
// is refused as surely as the literal. allowLocal lifts the refusal, for an
// upstream that is itself on this machine.
func dialFunc(trusted map[string]bool, allowLocal bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	open := &net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil || allowLocal || trusted[strings.ToLower(host)] {
			return open.DialContext(ctx, network, addr)
		}
		checked := *open
		checked.Control = func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if isLocal(ap.Addr()) {
				return &LocalAddressError{Host: host, Addr: ap.Addr().Unmap()}
			}
			return nil
		}
		return checked.DialContext(ctx, network, addr)
	}
}
