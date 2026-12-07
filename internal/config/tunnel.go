package config

import (
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// The tunnel block and the tunnel repo (tunnel spec §4). A tunnel repo serves
// no objects: it is the allowlist of destinations a CONNECT on the tunnel
// listener may reach, so everything it needs is validated here, at load.

// Tunnel is the `tunnel` block (tunnel spec §4.2). Listen is empty when there
// is no tunnel listener.
type Tunnel struct {
	Listen              string   `yaml:"listen,omitempty"`
	IdleTimeout         Duration `yaml:"idle_timeout"`
	MaxTunnels          int      `yaml:"max_tunnels"`
	MaxTunnelsPerClient int      `yaml:"max_tunnels_per_client"`
	// Resolver is host:port of the DNS server tunnel hosts are resolved
	// with (spec ruling 12); empty is the system's. Upstreams keep the
	// system resolver.
	Resolver string `yaml:"resolver,omitempty"`
}

const (
	minTunnelIdle   = 10 * time.Second
	maxTunnelIdle   = 24 * time.Hour
	maxTunnelsLimit = 100000
	// defaultTunnelsPerClient is max_tunnels_per_client's default, unless
	// max_tunnels is lower.
	defaultTunnelsPerClient = 100
)

// resolveTunnel validates the block's ranges (tunnel spec §4.1).
func resolveTunnel(raw rawTunnel) (Tunnel, error) {
	t := Tunnel{Listen: raw.Listen, IdleTimeout: raw.IdleTimeout, MaxTunnels: raw.MaxTunnels, Resolver: raw.Resolver}
	// Unset, the per-client bound is the smaller of 100 and max_tunnels
	// (tunnel spec §18.8): `max_tunnels: 50` alone must load, and a fixed
	// default of 100 would be refused as above it.
	t.MaxTunnelsPerClient = min(defaultTunnelsPerClient, t.MaxTunnels)
	if raw.MaxTunnelsPerClient != nil {
		t.MaxTunnelsPerClient = *raw.MaxTunnelsPerClient
	}
	if t.Listen != "" {
		if err := checkListen("tunnel.listen", t.Listen); err != nil {
			return Tunnel{}, err
		}
	}
	if d := time.Duration(t.IdleTimeout); d < minTunnelIdle || d > maxTunnelIdle {
		return Tunnel{}, fmt.Errorf("tunnel.idle_timeout: %s is not between %s and %s", shortDuration(d), shortDuration(minTunnelIdle), shortDuration(maxTunnelIdle))
	}
	if t.MaxTunnels < 1 || t.MaxTunnels > maxTunnelsLimit {
		return Tunnel{}, fmt.Errorf("tunnel.max_tunnels: %d is not between 1 and %d", t.MaxTunnels, maxTunnelsLimit)
	}
	if t.MaxTunnelsPerClient < 1 || t.MaxTunnelsPerClient > t.MaxTunnels {
		return Tunnel{}, fmt.Errorf("tunnel.max_tunnels_per_client: %d is not between 1 and %d", t.MaxTunnelsPerClient, t.MaxTunnels)
	}
	if t.Resolver != "" {
		if ap, err := netip.ParseAddrPort(t.Resolver); err != nil || ap.Port() == 0 {
			return Tunnel{}, fmt.Errorf("tunnel.resolver: %q is not an IP address and a port (such as \"10.0.0.53:53\")", t.Resolver)
		}
	}
	return t, nil
}

// shortDuration writes 10s, 24h and 5m the way the file does, not 24h0m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// checkTunnelKeys refuses, on a repo of another format, the keys only a
// tunnel repo has: a key that nothing reads is a trap.
func checkTunnelKeys(where string, rr *rawRepo) error {
	for _, k := range []struct {
		key string
		set bool
	}{
		{"hosts", rr.Hosts != nil},
		{"clients", rr.Clients != nil},
		{"allow_private", rr.AllowPrivate != nil},
	} {
		if k.set {
			return fmt.Errorf("%s.%s: only a tunnel repo has %s", where, k.key, k.key)
		}
	}
	return nil
}

// resolveTunnelRepo builds a tunnel repo (tunnel spec §4.3). It refuses every
// key of the other kinds of repo, and never gives the repo upstreams or
// unused_days: cleanup has nothing of it to evict.
func resolveTunnelRepo(where, name string, rr *rawRepo) (*Repo, error) {
	for _, k := range []struct {
		key string
		set bool
	}{
		{"type", rr.Type != ""},
		{"upstreams", rr.Upstreams != nil},
		{"aliases", rr.Aliases != nil},
		{"listen", rr.Listen != ""},
		{"deny", rr.Deny != nil},
		{"unused_days", rr.UnusedDays != nil},
		{"gated", rr.Gated != nil},
		{"refuse", rr.Refuse != nil},
		{"allow", rr.Allow != nil},
		{"read_only", rr.ReadOnly != nil},
		{"max_upload", rr.MaxUpload != nil},
		{"overwrite", rr.Overwrite != nil},
		{"immutable_tags", rr.ImmutableTags != nil},
		{"retention", rr.Retention != nil},
		{"retention_max_fraction", rr.RetentionMaxFraction != nil},
	} {
		if k.set {
			return nil, fmt.Errorf("%s.%s: a tunnel repo has no %s", where, k.key, k.key)
		}
	}
	repo := &Repo{Name: name, Format: FormatTunnel, AllowPrivate: rr.AllowPrivate != nil && *rr.AllowPrivate}
	if err := repo.SetTunnel(rr.Hosts, rr.Clients); err != nil {
		return nil, fmt.Errorf("%s.%w", where, err)
	}
	return repo, nil
}

// SetTunnel parses and keeps both forms of a tunnel repo's hosts and clients.
// The loader uses it, and so do tests of other packages that build a repo by
// hand. Its errors start with the key (hosts[0]: ...) for the caller to
// prefix with the repo's path.
func (r *Repo) SetTunnel(hosts, clients []string) error {
	if len(hosts) == 0 {
		return fmt.Errorf("hosts: a tunnel repo needs at least one host")
	}
	parsed := make([]TunnelHost, 0, len(hosts))
	for i, h := range hosts {
		p, err := ParseTunnelHost(h)
		if err != nil {
			return fmt.Errorf("hosts[%d]: %w", i, err)
		}
		for _, q := range parsed {
			if q == p {
				return fmt.Errorf("hosts: %s is listed twice", p)
			}
		}
		parsed = append(parsed, p)
	}
	prefixes := make([]netip.Prefix, 0, len(clients))
	for i, c := range clients {
		p, err := parsePrefix(c)
		if err != nil {
			return fmt.Errorf("clients[%d]: %w", i, err)
		}
		prefixes = append(prefixes, p)
	}
	r.Hosts, r.Clients, r.tunnelHosts, r.clients = hosts, clients, parsed, prefixes
	return nil
}

// Tunnel reports whether the repo is a tunnel repo.
func (r *Repo) Tunnel() bool { return r.Format == FormatTunnel }

// TunnelHosts is the parsed allowlist of a tunnel repo.
func (r *Repo) TunnelHosts() []TunnelHost { return r.tunnelHosts }

// MatchesHost reports whether one of the repo's hosts covers host:port.
func (r *Repo) MatchesHost(host string, port int) bool {
	for _, h := range r.tunnelHosts {
		if h.Matches(host, port) {
			return true
		}
	}
	return false
}

// HasClients reports whether the repo restricts the addresses that may use it.
func (r *Repo) HasClients() bool { return len(r.clients) > 0 }

// ClientAllowed reports whether a connection from a may use the repo: any
// address when `clients` is unset (tunnel spec §4.2). Like TrustsProxy, it
// compares the address unmapped and without its zone, which Prefix.Contains
// would otherwise never match.
func (r *Repo) ClientAllowed(a netip.Addr) bool {
	if len(r.clients) == 0 {
		return true
	}
	a = a.Unmap().WithZone("")
	for _, p := range r.clients {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// TunnelRepos is the enabled tunnel repos, in name order as Repos is.
func (c *Config) TunnelRepos() []*Repo {
	var out []*Repo
	for _, r := range c.Repos {
		if r.Tunnel() {
			out = append(out, r)
		}
	}
	return out
}

// checkTunnel runs once every repo is resolved (tunnel spec §4.3): a tunnel
// repo needs the listener, and, with an egress proxy, each of its hosts must
// bypass it. A tunnel dials its destination itself; chaining through the
// proxy is out of scope (§3), and a host that would go through it is refused
// here rather than found at the first CONNECT.
func checkTunnel(cfg *Config) error {
	repos := cfg.TunnelRepos()
	if len(repos) > 0 && cfg.Tunnel.Listen == "" {
		return fmt.Errorf("repos.%s: a tunnel repo needs tunnel.listen", repos[0].Name)
	}
	if cfg.Egress.Proxy == "" {
		return nil
	}
	for _, r := range repos {
		for _, h := range r.tunnelHosts {
			if !noProxyCovers(cfg.Egress.NoProxy, h) {
				return fmt.Errorf("repos.%s.hosts: %s would go through egress.proxy; chaining a tunnel through it is not supported, list the host in egress.no_proxy", r.Name, h)
			}
		}
	}
	return nil
}

// BypassProxy reports whether host matches an entry of no_proxy: "*", the
// host itself, or a domain it belongs to ("corp.example" and ".corp.example"
// both match "nexus.corp.example"). It lives here, and the upstream client
// calls it, so that the client and the check of a tunnel repo's hosts
// (tunnel spec §4.3) cannot disagree.
func BypassProxy(noProxy []string, host string) bool {
	host = strings.ToLower(host)
	for _, entry := range noProxy {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "*" || entry == host {
			return true
		}
		if entry != "" && strings.HasSuffix(host, "."+strings.TrimPrefix(entry, ".")) {
			return true
		}
	}
	return false
}

// noProxyCovers reports whether egress.no_proxy excludes every name an entry
// of a tunnel repo can match. An exact host is excluded when BypassProxy says
// so. A wildcard `*.d` is excluded only when an entry is `*`, `d` or `.d`, or
// a domain `d` belongs to: an entry that covers some of the names under `d`
// does not count, since a CONNECT to another of them would be proxied.
func noProxyCovers(noProxy []string, h TunnelHost) bool {
	if !h.Wildcard {
		return BypassProxy(noProxy, h.Name)
	}
	for _, e := range noProxy {
		e = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(e)), ".")
		if e == "*" || h.Name == e || (e != "" && strings.HasSuffix(h.Name, "."+e)) {
			return true
		}
	}
	return false
}

// Warning is something the start says without refusing (tunnel spec §4.3).
// Repo is empty when it is about no repo in particular.
type Warning struct {
	Repo, Message string
}

// TunnelWarnings lists what the start warns about, with an event each:
// a listener nothing uses, a tunnel host that an enabled upstream also
// reaches (the tunnel is a way around that repo's cache and firewall), and a
// listener without TLS, where the tokens of its clients cross the network in
// clear.
func (c *Config) TunnelWarnings() []Warning {
	if c.Tunnel.Listen == "" {
		return nil
	}
	repos := c.TunnelRepos()
	if len(repos) == 0 {
		return []Warning{{Message: "a tunnel listener with no tunnel repo refuses everything"}}
	}
	var out []Warning
	for _, t := range repos {
		for _, r := range c.Repos {
			seen := map[string]bool{}
			for _, u := range r.Upstreams {
				for _, h := range u.EgressHosts() {
					if seen[h] || !t.MatchesHost(h, 443) {
						continue
					}
					seen[h] = true
					out = append(out, Warning{t.Name, fmt.Sprintf("clients allowed to tunnel to %s bypass the cache and the firewall of repo %s", h, r.Name)})
				}
			}
		}
	}
	// Only once a tunnel repo exists: with none, no client has a token to
	// send, and the warning above already says the listener is useless.
	if !c.TLS.Enabled() {
		out = append(out, Warning{repos[0].Name, "the tunnel listener is plain HTTP: every token sent to it crosses the network in clear; set tls, or restrict tunnel repos with clients and grant them to anonymous"})
	}
	return out
}
