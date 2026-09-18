package config

// Formats of a repo.
const (
	FormatPyPI = "pypi"
	FormatRaw  = "raw"
)

// Config is the resolved configuration: defaults applied, presets expanded,
// secrets read, everything validated. The YAML tags serve Show.
type Config struct {
	Listen        string
	AdminListen   string
	Data          string // absolute
	TLS           TLS
	Dashboard     bool
	ShutdownDrain Duration
	BuiltinRepos  bool
	Log           Log
	Egress        Egress
	Cleanup       Cleanup
	Repos         []*Repo // enabled repos only, sorted by name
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
}

type Egress struct {
	Proxy   string   `yaml:"proxy"`
	NoProxy []string `yaml:"no_proxy"`
	CAFile  string   `yaml:"ca_file"`
}

type Cleanup struct {
	MaxSize    Size      `yaml:"max_size"`
	UnusedDays int       `yaml:"unused_days"`
	MinFree    MinFree   `yaml:"min_free"`
	At         ClockTime `yaml:"at"`
}

type Repo struct {
	Name      string      `yaml:"-"`
	Format    string      `yaml:"format"`
	Deny      []string    `yaml:"deny,omitempty"`
	Upstreams []*Upstream `yaml:"upstreams"`
}

// Upstream is one source of a repo. URL always ends in "/".
type Upstream struct {
	Preset       string   `yaml:"preset,omitempty"`
	Name         string   `yaml:"name"`
	URL          string   `yaml:"url"`
	Auth         *Auth    `yaml:"auth,omitempty"`
	Names        []string `yaml:"names,omitempty"`
	TTL          TTL      `yaml:"ttl"`
	NotFoundTTL  Duration `yaml:"not_found_ttl"`
	FileHosts    []string `yaml:"file_hosts,omitempty"`
	MaxDownloads int      `yaml:"max_downloads"`
}

// Auth holds where a credential comes from and, unexported, its value, so
// that a secret can never be printed or marshalled by accident.
type Auth struct {
	Username     string `yaml:"username,omitempty"`
	PasswordEnv  string `yaml:"password_env,omitempty"`
	PasswordFile string `yaml:"password_file,omitempty"`
	TokenEnv     string `yaml:"token_env,omitempty"`
	TokenFile    string `yaml:"token_file,omitempty"`

	password, token string
}

// Password returns the basic-auth password, or "" for token auth.
func (a *Auth) Password() string { return a.password }

// Token returns the bearer token, or "" for basic auth.
func (a *Auth) Token() string { return a.token }
