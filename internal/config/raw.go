package config

// The raw types are what the YAML decodes into. Pointers mean "not set", so
// that presets and defaults can fill the gaps in resolve.go.

type rawConfig struct {
	Listen        string        `yaml:"listen"`
	AdminListen   string        `yaml:"admin_listen"`
	Data          string        `yaml:"data"`
	TLS           TLS           `yaml:"tls"`
	Dashboard     DashboardMode `yaml:"dashboard"`
	ShutdownDrain Duration      `yaml:"shutdown_drain"`
	// TrustedProxies replaces whole, like every list: an operator who names
	// one proxy is not adding to a default set, because there is none.
	TrustedProxies []string             `yaml:"trusted_proxies"`
	Log            Log                  `yaml:"log"`
	Egress         rawEgress            `yaml:"egress"`
	Cleanup        Cleanup              `yaml:"cleanup"`
	Presets        map[string]rawPreset `yaml:"presets"`
	Repos          map[string]*rawRepo  `yaml:"repos"`
	OCI            rawOCI               `yaml:"oci"`
	AdminUI        rawAdminUI           `yaml:"admin_ui"`
	APT            rawAPT               `yaml:"apt"`
	Auth           AuthSettings         `yaml:"auth"`
	APK            rawAPK               `yaml:"apk"`
	RPM            rawRPM               `yaml:"rpm"`
	Tunnel         rawTunnel            `yaml:"tunnel"`

	// userDefaultRepo says whether the user's own file sets
	// oci.default_repo. The built-in value names the built-in docker repo,
	// and an instance whose oci repos are all off must not fail on a default
	// it never wrote (OCI spec §5.2); a value the user wrote is always
	// checked. load sets it, from the user's text before the merge.
	userDefaultRepo bool

	// catalogue is the names of the built-in repo catalogue, in its order: a
	// repo of that name is built-in, and a new name close to one gets a hint.
	// load sets it, from the embedded defaults.
	catalogue []string
}

// rawAdminUI is the `admin_ui` block of the step-3 spec §4. Only the names
// of the secret's sources are decoded here; the secret itself is read in
// resolveAdminUI.
type rawAdminUI struct {
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	SessionHours int    `yaml:"session_hours"`
}

type rawOCI struct {
	DefaultRepo string `yaml:"default_repo"`
}

type rawEgress struct {
	Proxy     string   `yaml:"proxy"`
	ProxyAuth *rawAuth `yaml:"proxy_auth"`
	NoProxy   []string `yaml:"no_proxy"`
	CAFile    string   `yaml:"ca_file"`
}

type rawPreset struct {
	Format        string    `yaml:"format"`
	URL           string    `yaml:"url"`
	FileHosts     []string  `yaml:"file_hosts"`
	TTL           *TTL      `yaml:"ttl"`
	NotFoundTTL   *Duration `yaml:"not_found_ttl"`
	MaxDownloads  *int      `yaml:"max_downloads"`
	LibraryPrefix *bool     `yaml:"library_prefix"`
	BlobHosts     []string  `yaml:"blob_hosts"`
	TokenRealms   []string  `yaml:"token_realms"`
	Services      *bool     `yaml:"services"`
}

type rawRepo struct {
	Format     string        `yaml:"format"`
	Enabled    *bool         `yaml:"enabled"`
	UnusedDays *int          `yaml:"unused_days"`
	Deny       []string      `yaml:"deny"`
	Aliases    []string      `yaml:"aliases"`
	Listen     string        `yaml:"listen"`
	Upstreams  []rawUpstream `yaml:"upstreams"`

	// The keys of a tunnel repo (tunnel spec §4.2, tunnel.go). AllowPrivate
	// is a pointer so that a key on a repo of another format is refused even
	// when it says false.
	Hosts        []string `yaml:"hosts"`
	Clients      []string `yaml:"clients"`
	AllowPrivate *bool    `yaml:"allow_private"`

	// The keys of an hf repo (AI spec §8.1, hf.go). Refuse is a pointer, so
	// that an absent key (the default classes) differs from refuse: [] (the
	// policy off).
	Gated  []string  `yaml:"gated"`
	Refuse *[]string `yaml:"refuse"`
	Allow  []HFAllow `yaml:"allow"`

	// The keys of a hosted repo (hosted spec §4, hosted.go). ImmutableTags
	// is kept as its node because it is a pattern or a boolean.
	Type                 string             `yaml:"type"`
	ReadOnly             *bool              `yaml:"read_only"`
	MaxUpload            *Size              `yaml:"max_upload"`
	Overwrite            *bool              `yaml:"overwrite"`
	ImmutableTags        *rawNode           `yaml:"immutable_tags"`
	Retention            []rawRetentionRule `yaml:"retention"`
	RetentionMaxFraction *float64           `yaml:"retention_max_fraction"`
}

type rawUpstream struct {
	Preset       string    `yaml:"preset"`
	Name         string    `yaml:"name"`
	URL          string    `yaml:"url"`
	Auth         *rawAuth  `yaml:"auth"`
	Names        []string  `yaml:"names"`
	TTL          *TTL      `yaml:"ttl"`
	NotFoundTTL  *Duration `yaml:"not_found_ttl"`
	FileHosts    []string  `yaml:"file_hosts"`
	MaxDownloads *int      `yaml:"max_downloads"`
	// LibraryPrefix is a pointer so that an explicit false overrides a
	// preset's true, and BlobHosts a list whose explicit [] narrows a
	// preset's, as file_hosts does.
	LibraryPrefix *bool    `yaml:"library_prefix"`
	BlobHosts     []string `yaml:"blob_hosts"`
	// TokenRealms is a list whose explicit [] narrows a preset's too: the
	// Docker Hub preset trusts auth.docker.io with the credentials.
	TokenRealms []string `yaml:"token_realms"`
	// Services (npm) is a pointer for the same reason as LibraryPrefix: an
	// upstream on the registry.npmjs.org preset can keep its lockfiles'
	// package lists to itself with an explicit false (npm spec §5.2).
	Services *bool `yaml:"services"`
}

type rawAuth struct {
	Username     string `yaml:"username"`
	PasswordEnv  string `yaml:"password_env"`
	PasswordFile string `yaml:"password_file"`
	TokenEnv     string `yaml:"token_env"`
	TokenFile    string `yaml:"token_file"`
}

// rawTunnel is the `tunnel` block of the tunnel spec §4.1.
type rawTunnel struct {
	Listen      string   `yaml:"listen"`
	IdleTimeout Duration `yaml:"idle_timeout"`
	MaxTunnels  int      `yaml:"max_tunnels"`
	// MaxTunnelsPerClient is nil when unset, which defaults it from
	// max_tunnels; a 0 written in the file is refused, not defaulted.
	MaxTunnelsPerClient *int   `yaml:"max_tunnels_per_client"`
	Resolver            string `yaml:"resolver"`
}
