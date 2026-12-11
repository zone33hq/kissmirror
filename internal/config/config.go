package config

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
)

// Formats of a repo.
const (
	FormatPyPI  = "pypi"
	FormatRaw   = "raw"
	FormatOCI   = "oci"
	FormatNPM   = "npm"
	FormatAPT   = "apt"
	FormatAPK   = "apk"
	FormatRPM   = "rpm"
	FormatMaven = "maven"
	FormatHF    = "hf"
	// FormatTunnel is a repo that serves no objects: it is an allowlist of
	// destinations a CONNECT may reach (tunnel spec §4).
	FormatTunnel = "tunnel"
)

// Config is the resolved configuration: defaults applied, presets expanded,
// secrets read, everything validated. The YAML tags serve Show.
type Config struct {
	Listen        string
	AdminListen   string
	Data          string // absolute
	TLS           TLS
	Dashboard     DashboardMode
	ShutdownDrain Duration
	Log           Log
	Egress        Egress
	Cleanup       Cleanup
	// TrustedProxies is the list of networks whose X-Forwarded-* headers are
	// believed, as it was written. Empty — the default — trusts nobody.
	// SetTrustedProxies is what fills it, because the parsed form beside it
	// has to stay in step.
	TrustedProxies []string
	Repos          []*Repo // enabled repos only, sorted by name
	// Disabled names the repos the file lists with `enabled: false`, sorted:
	// the dashboard tells an operator how to switch a built-in one back on
	// (defaults first-run spec §5.3).
	Disabled []string
	// OCI holds the format-wide settings of the OCI spec §5.2.
	OCI OCI
	// AdminUI is the admin web UI of the step-3 spec (§4): off unless a
	// password is configured.
	AdminUI AdminUI
	// APT holds the format-wide settings of the apt spec §5.2.
	APT APT
	// Auth holds the settings of the auth spec §10: token lives, the
	// password length, how long the audit log is kept.
	Auth AuthSettings
	// APK holds the format-wide settings of the apk spec §5.2.
	APK APK
	// RPM holds the format-wide settings of the rpm spec §5.2.
	RPM RPM
	// Tunnel holds the settings of the tunnel listener (tunnel spec §4.2).
	Tunnel Tunnel

	// trusted is TrustedProxies parsed once, at load. It is unexported so
	// that it can never disagree with the strings above: TrustsProxy reads
	// it on every request and a Config built by hand (a test) is simply
	// trusting nobody until SetTrustedProxies is called.
	trusted []netip.Prefix
}

// SetTrustedProxies validates the list and keeps both forms. An entry is a
// CIDR ("10.0.0.0/8", "2001:db8::/32") or a plain address, which stands for
// the single host (/32 or /128): an operator naming the one reverse proxy in
// front should not have to think about masks.
//
// It is a method rather than a field so that no caller can set the strings
// without the parsed prefixes; the server and the guides ask TrustsProxy.
func (c *Config) SetTrustedProxies(list []string) error {
	prefixes := make([]netip.Prefix, 0, len(list))
	for _, entry := range list {
		p, err := parsePrefix(entry)
		if err != nil {
			return fmt.Errorf("trusted_proxies: %w", err)
		}
		prefixes = append(prefixes, p)
	}
	c.TrustedProxies = list
	c.trusted = prefixes
	return nil
}

// parsePrefix accepts a CIDR or a bare address.
func parsePrefix(entry string) (netip.Prefix, error) {
	if p, err := netip.ParsePrefix(entry); err == nil {
		// Masked, so that "10.0.0.7/8" means the network the operator meant
		// rather than never matching anything.
		return p.Masked(), nil
	}
	addr, err := netip.ParseAddr(entry)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is neither a CIDR network (10.0.0.0/8) nor an address", entry)
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

// TrustsProxy reports whether a connection from this address may set the
// X-Forwarded-* headers: the client address of the request log (spec §11.5)
// and the host the guides and the dashboard print (spec §11.7).
//
// The default is to trust nobody, because both headers are public input: a
// listener reachable by clients would otherwise let anyone decide what the
// log says about them. remote is the connection's own address, with or
// without its port; anything that is not an IP address — a Unix socket —
// matches nothing.
func (c *Config) TrustsProxy(remote string) bool {
	if len(c.trusted) == 0 {
		return false
	}
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	addr, err := netip.ParseAddr(remote)
	if err != nil {
		return false
	}
	// The zone goes with the mapping: netip.Prefix.Contains is false for any
	// address that carries one, so a link-local proxy — "fe80::1%eth0" as the
	// peer of a Unix-less local hop — would never match a prefix that names
	// it. The zone says which interface, not which address.
	addr = addr.Unmap().WithZone("")
	for _, p := range c.trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ReposLine is the start-up log's list of the active repos, in Repos order,
// each marked builtin or own (defaults first-run spec §5.4):
// "pypi (builtin), internal-raw (own)". "none" when there is no repo.
func (c *Config) ReposLine() string {
	if len(c.Repos) == 0 {
		return "none"
	}
	parts := make([]string, len(c.Repos))
	for i, r := range c.Repos {
		kind := "own"
		if r.Builtin {
			kind = "builtin"
		}
		parts[i] = r.Name + " (" + kind + ")"
	}
	return strings.Join(parts, ", ")
}

// Repo returns the enabled repo of that name, or nil.
func (c *Config) Repo(name string) *Repo {
	for _, r := range c.Repos {
		if r.Name == name {
			return r
		}
	}
	return nil
}

type TLS struct {
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// Enabled reports whether the public listener serves HTTPS.
func (t TLS) Enabled() bool { return t.Cert != "" }

type Log struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	// Requests selects which client requests get their log line (spec
	// §11.5): every one (the default), only the ones an operator would look
	// for, or none. Metrics, /_status and the events never depend on it.
	Requests string `yaml:"requests"`
}

// The values of `log.requests`.
const (
	LogRequestsAll    = "all"    // one line per client request
	LogRequestsErrors = "errors" // a status of 400 or more, a stale answer, a cut transfer
	LogRequestsNone   = "none"   // no request line at all
)

// Egress is how KissMirror reaches its upstreams. The proxy URL never holds
// credentials: they come from ProxyAuth, through the environment or a file,
// like every other secret.
type Egress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *Auth    `yaml:"proxy_auth,omitempty"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type Cleanup struct {
	MaxSize    Size      `yaml:"max_size"`
	UnusedDays int       `yaml:"unused_days"`
	MinFree    MinFree   `yaml:"min_free"`
	At         ClockTime `yaml:"at"`
}

type Repo struct {
	Name string `yaml:"-"`
	// Builtin says that the name is a catalogue entry and the definition
	// came from it, overridden or not (defaults first-run spec §2.1).
	Builtin bool `yaml:"-"`
	// Type is TypeHosted for a hosted repo and empty for a proxy repo, the
	// default, whether the file wrote `type: proxy` or nothing (hosted spec
	// §4): a proxy repo resolves exactly as it did before hosted repos
	// existed, and Show writes no type for it. Ask Hosted, not Type.
	Type   string `yaml:"type,omitempty"`
	Format string `yaml:"format"`
	// UnusedDays is the repo's own value when it sets one, else
	// cleanup.unused_days; 0 keeps objects forever (cleanup rule 1, §10).
	UnusedDays int      `yaml:"unused_days"`
	Deny       []string `yaml:"deny,omitempty"`
	// Aliases are URL prefixes routed to this repo as if they were /<name>
	// (OCI spec §4.4: Nexus-shaped paths). Each starts with "/". A repo of
	// any format but oci may have them: an oci repo has no /<name> path to
	// stand for.
	Aliases []string `yaml:"aliases,omitempty"`
	// Listen is an oci repo's own listener (OCI spec §4.4: Nexus's connector
	// port), on which bare /v2/<name> is always this repo. Empty: none.
	Listen    string      `yaml:"listen,omitempty"`
	Upstreams []*Upstream `yaml:"upstreams"`

	// The policy of an hf repo (AI spec §8.1, §8.2); nil for every other
	// format. Gated is the gated repo ids the organisation accepted, globs
	// of the deny syntax. Refuse is the file classes refused: never nil once
	// resolved, and [] is the policy off, which is why Show writes it always.
	// Allow lifts classes for the repo ids its entries match.
	Gated  []string  `yaml:"gated,omitempty"`
	Refuse []string  `yaml:"refuse"`
	Allow  []HFAllow `yaml:"allow,omitempty"`

	// The fields of a hosted repo (hosted spec §4); a proxy repo has none of
	// them. A hosted repo has no upstreams, and its UnusedDays is zero:
	// cleanup never evicts what was published (hosted spec §6.2).
	//
	// ReadOnly freezes the repo: writes are refused, reads unaffected.
	ReadOnly bool `yaml:"read_only,omitempty"`
	// MaxUpload is the largest file or blob one upload may carry, the
	// format's default when the file does not set it.
	MaxUpload Size `yaml:"max_upload,omitempty"`
	// Overwrite (raw) lets a PUT replace an existing file.
	Overwrite bool `yaml:"overwrite,omitempty"`
	// ImmutableTags (oci) is the tags that can never move; nil for none.
	ImmutableTags *Pattern `yaml:"immutable_tags,omitempty"`
	// Retention is the rules of hosted spec §9.1; empty keeps everything.
	Retention []RetentionRule `yaml:"retention,omitempty"`
	// RetentionMaxFraction is the safety valve of hosted spec §9.4: a pass
	// that would delete more of the repo's units stops. In (0, 1].
	RetentionMaxFraction float64 `yaml:"retention_max_fraction,omitempty"`

	// The fields of a tunnel repo (tunnel spec §4.2, tunnel.go). Hosts and
	// Clients are kept as the file wrote them, which is what Show writes;
	// the parsed forms beside them are set by SetTunnel only, so that the two
	// cannot disagree.
	Hosts        []string `yaml:"hosts,omitempty"`
	Clients      []string `yaml:"clients,omitempty"`
	AllowPrivate bool     `yaml:"allow_private,omitempty"`

	tunnelHosts []TunnelHost
	clients     []netip.Prefix
}

// OCI is the format-wide configuration of the OCI spec §5.2.
type OCI struct {
	// DefaultRepo owns bare /v2/<name> requests on the main listener (§4.1
	// rule 2). It must name an enabled oci repo; the built-in is "docker".
	DefaultRepo string `yaml:"default_repo"`
}

// Upstream is one source of a repo. URL always ends in "/".
type Upstream struct {
	Preset string `yaml:"preset,omitempty"`
	// URLOverridden: the configuration gives the preset another URL (an
	// internal pull-through registry). Its guides then name that URL, so
	// they are not public under `dashboard: public` (public dashboard spec §5).
	URLOverridden bool     `yaml:"-"`
	Name          string   `yaml:"name"`
	URL           string   `yaml:"url"`
	Auth          *Auth    `yaml:"auth,omitempty"`
	Names         []string `yaml:"names,omitempty"`
	TTL           TTL      `yaml:"ttl"`
	NotFoundTTL   Duration `yaml:"not_found_ttl"`
	// FileHosts has no omitempty: an explicit `file_hosts: []` narrows a
	// preset, and Show must write it, or a reload of its own output would
	// widen the upstream back to the preset's hosts.
	FileHosts    []string `yaml:"file_hosts"`
	MaxDownloads int      `yaml:"max_downloads"`
	// LibraryPrefix (oci) makes a single-segment image name library/<name>
	// before the upstream is asked and in the store key (OCI spec §4.2):
	// Docker Hub's official images.
	LibraryPrefix bool `yaml:"library_prefix,omitempty"`
	// BlobHosts (oci) lists the hosts blob downloads are known to redirect
	// to. Informational (OCI spec §7.2): blob redirects follow any HTTPS host.
	BlobHosts []string `yaml:"blob_hosts,omitempty"`
	// TokenRealms (oci) lists the hosts, other than the upstream's own,
	// whose token realm is sent the upstream's credentials (OCI spec §17):
	// auth.docker.io for Docker Hub. A realm on another host is asked for
	// an anonymous token.
	TokenRealms []string `yaml:"token_realms,omitempty"`
	// Services (npm) marks the upstream that audit and search requests are
	// forwarded to (npm spec §4.5, §5.2): the first upstream with it set. The
	// public registry's preset sets it; a private registry does not, so that a
	// lockfile's package list is not sent where it does not belong.
	Services bool `yaml:"services,omitempty"`
}

// Auth holds where a credential comes from and, unexported, its value. YAML
// never sees the secret, because the fields that hold it are unexported; fmt
// and slog never see it either, because of the three methods below. Password
// and Token are the only ways to read it.
type Auth struct {
	Username     string `yaml:"username,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	TokenEnv     string `yaml:"token_env,omitempty"`
	TokenFile    string `yaml:"token_file,omitempty"`

	password, token string
}

// String says where the credential comes from, never what it is. The
// receiver is a value, so that both Auth and *Auth carry the method and fmt
// uses it wherever an Auth is nested, in an Upstream or in a Config.
func (a Auth) String() string {
	switch {
	case a.PasswordEnv != "":
		return fmt.Sprintf("basic(username=%s, password_env=%s)", a.Username, a.PasswordEnv)
	case a.PasswordFile != "":
		return fmt.Sprintf("basic(username=%s, password_file=%s)", a.Username, a.PasswordFile)
	case a.TokenEnv != "":
		return fmt.Sprintf("bearer(token_env=%s)", a.TokenEnv)
	case a.TokenFile != "":
		return fmt.Sprintf("bearer(token_file=%s)", a.TokenFile)
	}
	return "auth(no credential)"
}

// GoString covers %#v, which would otherwise print the unexported fields.
func (a Auth) GoString() string { return "config.Auth(" + a.String() + ")" }

// LogValue covers slog, whose handlers format an unknown value the way fmt
// does.
func (a Auth) LogValue() slog.Value { return slog.StringValue(a.String()) }

// Password returns the basic-auth password, or "" for token auth.
func (a *Auth) Password() string { return a.password }

// Token returns the bearer token, or "" for basic auth.
func (a *Auth) Token() string { return a.token }

// AdminUI is the `admin_ui` block of the step-3 spec §4. The password is read
// from a file or an environment variable at load, like an upstream's Auth,
// and kept in an unexported field so that neither YAML nor fmt ever sees it.
type AdminUI struct {
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	SessionHours int    `yaml:"session_hours"`

	password string
}

// Enabled reports whether a password is configured, which is what turns the
// admin UI on (spec §4).
func (a AdminUI) Enabled() bool { return a.password != "" }

// Password is the only way to read the secret.
func (a AdminUI) Password() string { return a.password }

// SetPassword is how the loader stores the secret it read; tests use it too.
func (a *AdminUI) SetPassword(p string) { a.password = p }

// String and GoString keep the secret out of fmt and slog.
func (a AdminUI) String() string   { return "admin_ui{" + a.source() + "}" }
func (a AdminUI) GoString() string { return a.String() }

// LogValue covers slog the way Auth's does: a handler that formats an unknown
// value itself is given the same sentence as fmt.
func (a AdminUI) LogValue() slog.Value { return slog.StringValue(a.String()) }

func (a AdminUI) source() string {
	switch {
	case a.PasswordFile != "":
		return "password_file"
	case a.PasswordEnv != "":
		return "password_env"
	}
	return "off"
}
