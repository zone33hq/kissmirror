package config

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// TunnelHost is one entry of a tunnel repo's `hosts` allowlist: a DNS name,
// or a `*.` wildcard over a suffix, and the TCP port a CONNECT may ask for.
// For a wildcard, Name is the suffix after `*.`.
type TunnelHost struct {
	Name     string
	Wildcard bool
	Port     int
}

// ParseTunnelHost parses `name`, `name:port` or `*.suffix[:port]` (tunnel spec
// §4.2). The port defaults to 443. Names are lower-cased and lose one trailing
// dot, so that the entry and the CONNECT target compare the way DNS does.
// IP literals are refused: an allowlist of names is what keeps a tunnel from
// being a way to reach an address, and the firewall decision is on the name.
// Non-ASCII names are refused rather than converted, so that what the YAML
// says is what is matched.
func ParseTunnelHost(s string) (TunnelHost, error) {
	bad := func(why string) (TunnelHost, error) {
		return TunnelHost{}, fmt.Errorf("tunnel host %q: %s", s, why)
	}
	name, port := s, 443
	if strings.Contains(s, ":") {
		if strings.Contains(s, "[") || strings.Count(s, ":") > 1 {
			return bad("an IP literal or a URL is not a host name")
		}
		h, p, err := net.SplitHostPort(s)
		if err != nil {
			return bad("expected name or name:port")
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return bad("the port must be a number from 1 to 65535")
		}
		name, port = h, n
	}
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	wild := false
	if rest, ok := strings.CutPrefix(name, "*."); ok {
		wild, name = true, rest
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return bad("an IP address is not a host name")
	}
	if why := tunnelNameProblem(name); why != "" {
		return bad(why)
	}
	return TunnelHost{Name: name, Wildcard: wild, Port: port}, nil
}

// ValidTunnelName reports whether s is a DNS name of the grammar an entry of
// `hosts` uses, after the lower-casing and the one trailing dot Matches
// ignores: at most 253 bytes, LDH labels of 1 to 63, no IP literal. The
// tunnel listener checks a CONNECT target with it before anything else, so
// that client text never reaches a message or a log line (tunnel spec §6.2).
func ValidTunnelName(s string) bool {
	s = strings.ToLower(strings.TrimSuffix(s, "."))
	if _, err := netip.ParseAddr(s); err == nil {
		return false
	}
	return tunnelNameProblem(s) == ""
}

func tunnelNameProblem(name string) string {
	if name == "" {
		return "empty name"
	}
	for i := 0; i < len(name); i++ {
		if name[i] >= 0x80 {
			return "write an internationalised name in its xn-- form"
		}
	}
	if len(name) > 253 {
		return "the name is longer than 253 bytes"
	}
	for _, l := range strings.Split(name, ".") {
		switch {
		case l == "":
			return "empty label"
		case len(l) > 63:
			return "a label is longer than 63 bytes"
		case l[0] == '-' || l[len(l)-1] == '-':
			return "a label starts or ends with '-'"
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return fmt.Sprintf("invalid character %q (a wildcard is only a leading \"*.\")", c)
			}
		}
	}
	return ""
}

// Matches reports whether a CONNECT to host:port is covered by the entry. A
// wildcard covers any depth below its suffix but not the suffix itself, and a
// suffix match is on a label boundary ("evils3.x" is not under "*.s3.x").
func (h TunnelHost) Matches(host string, port int) bool {
	if port != h.Port {
		return false
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !h.Wildcard {
		return host == h.Name
	}
	return strings.HasSuffix(host, "."+h.Name)
}

func (h TunnelHost) String() string {
	n := h.Name
	if h.Wildcard {
		n = "*." + n
	}
	return n + ":" + strconv.Itoa(h.Port)
}
