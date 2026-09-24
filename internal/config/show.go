package config

import (
	"io"

	"gopkg.in/yaml.v3"
)

// showDoc is the shape of the configuration file.
type showDoc struct {
	Listen        string   `yaml:"listen"`
	AdminListen   string   `yaml:"admin_listen"`
	Data          string   `yaml:"data"`
	TLS           TLS      `yaml:"tls"`
	Dashboard     bool     `yaml:"dashboard"`
	ShutdownDrain Duration `yaml:"shutdown_drain"`
	BuiltinRepos  bool     `yaml:"builtin_repos"`
	// TrustedProxies has no omitempty: an explicit empty list is the
	// default and must be written, so that a reload of Show's own output
	// keeps trusting nobody whatever a later version defaults to.
	TrustedProxies []string   `yaml:"trusted_proxies"`
	Log            Log        `yaml:"log"`
	Egress         Egress     `yaml:"egress"`
	Cleanup        Cleanup    `yaml:"cleanup"`
	Repos          *yaml.Node `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full and builtin_repos is false, so loading it gives this same
// configuration whatever the built-in defaults of a later version. Secrets
// are never written: Auth keeps them in unexported fields, and the proxy URL
// cannot hold credentials.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain, BuiltinRepos: false,
		TrustedProxies: c.TrustedProxies,
		Log:            c.Log, Egress: c.Egress, Cleanup: c.Cleanup, Repos: repos,
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Close()
}
