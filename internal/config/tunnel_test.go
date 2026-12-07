package config

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The configuration of tunnel spec §4.1.
const tunnelFile = `data: /d
tunnel:
  listen: ":3128"
repos:
  payments:
    format: tunnel
    hosts:
      - api.stripe.com
  object-storage:
    format: tunnel
    hosts:
      - s3.fr-par.scw.cloud
      - "*.s3.fr-par.scw.cloud"
    clients:
      - 10.20.0.0/16
      - 51.15.0.10
  mail:
    format: tunnel
    hosts:
      - smtp.tem.scaleway.com:465
  intranet:
    format: tunnel
    allow_private: true
    hosts:
      - ledger.corp.example
`

func TestTunnelDefaults(t *testing.T) {
	cfg, err := loadString(t, "data: /d\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Tunnel{IdleTimeout: Duration(10 * time.Minute), MaxTunnels: 1000, MaxTunnelsPerClient: 100}
	if cfg.Tunnel != want || cfg.Tunnel.Listen != "" || len(cfg.TunnelRepos()) != 0 {
		t.Fatalf("tunnel %+v, repos %d", cfg.Tunnel, len(cfg.TunnelRepos()))
	}
}

// max_tunnels_per_client defaults to the smaller of 100 and max_tunnels
// (tunnel spec §18.8), so that lowering max_tunnels alone loads; a value
// given is still checked against max_tunnels.
func TestTunnelPerClientDefault(t *testing.T) {
	for text, want := range map[string]Tunnel{
		"data: /d\ntunnel: { max_tunnels: 50 }\n":                            {MaxTunnels: 50, MaxTunnelsPerClient: 50},
		"data: /d\ntunnel: { max_tunnels: 500 }\n":                           {MaxTunnels: 500, MaxTunnelsPerClient: 100},
		"data: /d\ntunnel: { max_tunnels: 50, max_tunnels_per_client: 7 }\n": {MaxTunnels: 50, MaxTunnelsPerClient: 7},
	} {
		cfg, err := loadString(t, text, nil)
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if got := cfg.Tunnel; got.MaxTunnels != want.MaxTunnels || got.MaxTunnelsPerClient != want.MaxTunnelsPerClient {
			t.Errorf("%q: %d %d, want %d %d", text, got.MaxTunnels, got.MaxTunnelsPerClient, want.MaxTunnels, want.MaxTunnelsPerClient)
		}
	}
	for text, msg := range map[string]string{
		"data: /d\ntunnel: { max_tunnels: 50, max_tunnels_per_client: 51 }\n": "tunnel.max_tunnels_per_client: 51 is not between 1 and 50",
		"data: /d\ntunnel: { max_tunnels_per_client: 0 }\n":                   "tunnel.max_tunnels_per_client: 0 is not between 1 and 1000",
	} {
		if _, err := loadString(t, text, nil); err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("%q: %v, want %q", text, err, msg)
		}
	}
}

func TestTunnelRepoLoads(t *testing.T) {
	cfg, err := loadString(t, tunnelFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(cfg.TunnelRepos()); got != 4 {
		t.Fatalf("%d tunnel repos", got)
	}
	p := cfg.Repo("payments")
	if !p.Tunnel() || !reflect.DeepEqual(p.TunnelHosts(), []TunnelHost{{"api.stripe.com", false, 443}}) ||
		p.UnusedDays != 0 || p.Upstreams != nil || p.Builtin {
		t.Fatalf("payments: %+v", p)
	}
	o := cfg.Repo("object-storage")
	for addr, want := range map[string]bool{"10.20.3.4": true, "10.21.0.1": false, "::ffff:51.15.0.10": true} {
		if got := o.ClientAllowed(netip.MustParseAddr(addr)); got != want {
			t.Errorf("ClientAllowed(%s) = %v, want %v", addr, got, want)
		}
	}
	if !o.HasClients() || p.HasClients() || !p.ClientAllowed(netip.MustParseAddr("8.8.8.8")) {
		t.Error("a repo without clients allows every address")
	}
	if !cfg.Repo("intranet").AllowPrivate {
		t.Error("intranet: allow_private lost")
	}
	m := cfg.Repo("mail")
	if !m.MatchesHost("smtp.tem.scaleway.com", 465) || m.MatchesHost("smtp.tem.scaleway.com", 443) {
		t.Error("mail: the port is part of the entry")
	}
}

func TestTunnelValidation(t *testing.T) {
	const listen = "tunnel: { listen: ':3128' }\n"
	repo := func(body string) string {
		return "data: /d\n" + listen + "repos:\n  payments:\n    format: tunnel\n    hosts: [api.stripe.com]\n" + body
	}
	for name, c := range map[string]struct{ text, want string }{
		"no listener":     {"data: /d\nrepos: { payments: { format: tunnel, hosts: [a.example] } }\n", "repos.payments: a tunnel repo needs tunnel.listen"},
		"same as listen":  {"data: /d\ntunnel: { listen: ':8080' }\n", `tunnel.listen: ":8080" is already the address of listen`},
		"same as admin":   {"data: /d\ntunnel: { listen: '127.0.0.1:8081' }\n", `tunnel.listen: "127.0.0.1:8081" is already the address of admin_listen`},
		"same as repo":    {"data: /d\ntunnel: { listen: ':5000' }\nrepos: { reg: { format: oci, listen: ':5000', upstreams: [ { name: a, url: 'https://x/' } ] } }\n", `tunnel.listen: ":5000" is already the address of repos.reg.listen`},
		"bad listen":      {"data: /d\ntunnel: { listen: 'nope' }\n", "tunnel.listen:"},
		"type":            {repo("    type: hosted\n"), "repos.payments.type: a tunnel repo has no type"},
		"upstreams":       {repo("    upstreams: [ { name: a, url: 'https://x/' } ]\n"), "repos.payments.upstreams: a tunnel repo has no upstreams"},
		"aliases":         {repo("    aliases: [/x]\n"), "repos.payments.aliases: a tunnel repo has no aliases"},
		"listen":          {repo("    listen: ':9999'\n"), "repos.payments.listen: a tunnel repo has no listen"},
		"deny":            {repo("    deny: ['x']\n"), "repos.payments.deny: a tunnel repo has no deny"},
		"unused_days":     {repo("    unused_days: 3\n"), "repos.payments.unused_days: a tunnel repo has no unused_days"},
		"gated":           {repo("    gated: ['x']\n"), "repos.payments.gated: a tunnel repo has no gated"},
		"read_only":       {repo("    read_only: true\n"), "repos.payments.read_only: a tunnel repo has no read_only"},
		"retention":       {repo("    retention: [ { keep_days: 1 } ]\n"), "repos.payments.retention: a tunnel repo has no retention"},
		"no hosts":        {"data: /d\n" + listen + "repos: { payments: { format: tunnel, hosts: [] } }\n", "repos.payments.hosts: a tunnel repo needs at least one host"},
		"hosts absent":    {"data: /d\n" + listen + "repos: { payments: { format: tunnel } }\n", "repos.payments.hosts: a tunnel repo needs at least one host"},
		"twice":           {"data: /d\n" + listen + "repos: { payments: { format: tunnel, hosts: ['a.b', 'A.B.'] } }\n", "repos.payments.hosts: a.b:443 is listed twice"},
		"bad host":        {"data: /d\n" + listen + "repos: { payments: { format: tunnel, hosts: ['10.0.0.1'] } }\n", `repos.payments.hosts[0]: tunnel host "10.0.0.1": an IP address is not a host name`},
		"hosts on pypi":   {"data: /d\nrepos: { pypi: { hosts: [a.b] } }\n", "repos.pypi.hosts: only a tunnel repo has hosts"},
		"clients on pypi": {"data: /d\nrepos: { pypi: { clients: [10.0.0.1] } }\n", "repos.pypi.clients: only a tunnel repo has clients"},
		"private on pypi": {"data: /d\nrepos: { pypi: { allow_private: true } }\n", "repos.pypi.allow_private: only a tunnel repo has allow_private"},
		"bad clients":     {repo("    clients: ['10.0.0.0/33']\n"), `repos.payments.clients[0]: "10.0.0.0/33" is neither a CIDR network (10.0.0.0/8) nor an address`},
		"proxy":           {repo("egress: { proxy: 'http://p:3128', no_proxy: [] }\n"), "repos.payments.hosts: api.stripe.com:443 would go through egress.proxy; chaining a tunnel through it is not supported, list the host in egress.no_proxy"},
		"idle low":        {"data: /d\ntunnel: { idle_timeout: 5s }\n", "tunnel.idle_timeout: 5s is not between 10s and 24h"},
		"idle high":       {"data: /d\ntunnel: { idle_timeout: 25h }\n", "tunnel.idle_timeout: 25h is not between 10s and 24h"},
		"max 0":           {"data: /d\ntunnel: { max_tunnels: 0 }\n", "tunnel.max_tunnels: 0 is not between 1 and 100000"},
		"max high":        {"data: /d\ntunnel: { max_tunnels: 100001 }\n", "tunnel.max_tunnels: 100001 is not between 1 and 100000"},
		"per client":      {"data: /d\ntunnel: { max_tunnels_per_client: 1001 }\n", "tunnel.max_tunnels_per_client: 1001 is not between 1 and 1000"},
		"resolver name":   {"data: /d\ntunnel: { resolver: 'dns.example:53' }\n", `tunnel.resolver: "dns.example:53" is not an IP address and a port (such as "10.0.0.53:53")`},
		"resolver bare":   {"data: /d\ntunnel: { resolver: '10.0.0.53' }\n", `tunnel.resolver: "10.0.0.53" is not an IP address and a port (such as "10.0.0.53:53")`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadString(t, c.text, nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %v, want %q", err, c.want)
			}
		})
	}
	wild := func(noProxy string) string {
		return "data: /d\n" + listen + "egress: { proxy: 'http://p:3128', no_proxy: " + noProxy + " }\n" +
			"repos: { s3: { format: tunnel, hosts: ['*.s3.fr-par.scw.cloud'] } }\n"
	}
	for name, c := range map[string]struct {
		noProxy string
		ok      bool
	}{
		"domain": {`['.scw.cloud']`, true}, "star": {`['*']`, true}, "itself": {`['s3.fr-par.scw.cloud']`, true},
		"partial": {`['a.s3.fr-par.scw.cloud']`, false}, "none": {`[]`, false},
	} {
		t.Run("wildcard "+name, func(t *testing.T) {
			_, err := loadString(t, wild(c.noProxy), nil)
			if (err == nil) != c.ok {
				t.Fatalf("no_proxy %s: %v", c.noProxy, err)
			}
		})
	}
	for _, r := range []string{"10.0.0.53:53", "[2001:db8::53]:53"} {
		if _, err := loadString(t, "data: /d\ntunnel: { resolver: '"+r+"' }\n", nil); err != nil {
			t.Errorf("resolver %s: %v", r, err)
		}
	}
}

// A tunnel repo named like a catalogue entry is the operator's own, as a
// hosted one is: the entry's upstreams are not merged into it.
func TestTunnelRepoOnCatalogueName(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntunnel: { listen: ':3128' }\nrepos: { pypi: { format: tunnel, hosts: [pypi.org] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := cfg.Repo("pypi")
	if r == nil || !r.Tunnel() || r.Builtin || len(r.Upstreams) != 0 {
		t.Fatalf("pypi: %+v", r)
	}
}

func TestTunnelShow(t *testing.T) {
	cfg, err := loadString(t, tunnelFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	out := show(t, cfg)
	i := strings.Index(out, "tunnel:")
	if i < 0 {
		t.Fatalf("no tunnel block:\n%s", out)
	}
	block := out[i:]
	block = block[:strings.Index(block, "\nrepos:")]
	for _, k := range []string{"listen: :3128", "idle_timeout: 10m0s", "max_tunnels: 1000", "max_tunnels_per_client: 100"} {
		if !strings.Contains(block, k) {
			t.Errorf("tunnel block lacks %q:\n%s", k, block)
		}
	}
	pay := out[strings.Index(out, "  payments:"):]
	if pay != "  payments:\n    format: tunnel\n    hosts:\n      - api.stripe.com\n" {
		t.Errorf("payments:\n%s", pay)
	}
	for _, k := range []string{"upstreams", "unused_days", "refuse"} {
		if strings.Contains(strings.SplitN(out, "\nrepos:", 2)[1], k) {
			t.Errorf("a tunnel repo shows %s", k)
		}
	}
	again, err := loadString(t, out, nil)
	if err != nil {
		t.Fatalf("the output of Show does not load: %v\n%s", err, out)
	}
	if again.Tunnel != cfg.Tunnel || !reflect.DeepEqual(again.Repos, cfg.Repos) {
		t.Fatalf("the round trip changed the configuration:\n%s", out)
	}
}

func TestTunnelWarnings(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ntunnel: { listen: ':3128' }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.TunnelWarnings(), []Warning{{"", "a tunnel listener with no tunnel repo refuses everything"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	cfg, err = loadString(t, "data: /d\ntunnel: { listen: ':3128' }\nrepos: { pypi: , pypi-direct: { format: tunnel, hosts: [pypi.org] } }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []Warning{
		{"pypi-direct", "clients allowed to tunnel to pypi.org bypass the cache and the firewall of repo pypi"},
		{"pypi-direct", "the tunnel listener is plain HTTP: every token sent to it crosses the network in clear; set tls, or restrict tunnel repos with clients and grant them to anonymous"},
	}
	if got := cfg.TunnelWarnings(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := (&Config{}).TunnelWarnings(); len(got) != 0 {
		t.Errorf("no listener, no warning: %v", got)
	}
}

func TestBypassProxy(t *testing.T) {
	list := []string{"nexus.corp.example", ".internal.example", " Example.ORG "}
	for host, want := range map[string]bool{
		"nexus.corp.example": true, "a.nexus.corp.example": true, "corp.example": false,
		"x.internal.example": true, "internal.example": false,
		"example.org": true, "pypi.org": false,
	} {
		if got := BypassProxy(list, host); got != want {
			t.Errorf("BypassProxy(%q) = %v, want %v", host, got, want)
		}
	}
	if !BypassProxy([]string{"*"}, "anything") || BypassProxy(nil, "anything") {
		t.Error("star and empty list")
	}
}
