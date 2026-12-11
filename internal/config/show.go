package config

import (
	"errors"
	"io"

	"go.yaml.in/yaml/v3"
)

// showDoc is the shape of the configuration file.
type showDoc struct {
	Listen        string        `yaml:"listen"`
	AdminListen   string        `yaml:"admin_listen"`
	Data          string        `yaml:"data"`
	TLS           TLS           `yaml:"tls"`
	Dashboard     DashboardMode `yaml:"dashboard"`
	ShutdownDrain Duration      `yaml:"shutdown_drain"`
	// TrustedProxies has no omitempty: an explicit empty list is the
	// default and must be written, so that a reload of Show's own output
	// keeps trusting nobody whatever a later version defaults to.
	TrustedProxies []string `yaml:"trusted_proxies"`
	Log            Log      `yaml:"log"`
	Egress         Egress   `yaml:"egress"`
	Cleanup        Cleanup  `yaml:"cleanup"`
	// APT is written always, like OCI and AdminUI below and for the same
	// reason: a reload of Show's own output keeps this index cache, not a
	// later default (apt spec §5.2).
	APT APT `yaml:"apt"`
	// APK is written always, for the same reason (apk spec §5.2).
	APK APK `yaml:"apk"`
	// RPM is written always, for the same reason (rpm spec §5.2).
	RPM RPM `yaml:"rpm"`
	// OCI is written even when its default is empty, so that a reload of
	// Show's own output never falls back to the built-in docker repo.
	OCI OCI `yaml:"oci"`
	// AdminUI is written even when the UI is off, for the same reason: the
	// idle limit a reload gets must be this one, not a later default. Its
	// password is an unexported field, which YAML never sees; only the name
	// of the file or of the variable is written (step-3 spec §4).
	AdminUI AdminUI `yaml:"admin_ui"`
	// Auth is written whole, for the reason APT is.
	Auth AuthSettings `yaml:"auth"`
	// Tunnel is written whole, for the reason APT is (tunnel spec §4.3).
	Tunnel Tunnel     `yaml:"tunnel"`
	Repos  *yaml.Node `yaml:"repos"`
}

// Show writes the effective configuration as YAML. The output is a valid
// configuration file that stands on its own: every enabled repo is listed
// in full under repos:, which is the whole list of repos a file has, so
// loading it gives this same configuration whatever the catalogue of a later
// version (defaults first-run spec §2.5). Secrets
// are never written: Auth and AdminUI keep them in unexported fields, and the
// proxy URL cannot hold credentials.
func (c *Config) Show(w io.Writer) error {
	repos := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, r := range c.Repos {
		var value yaml.Node
		if err := value.Encode(r); err != nil {
			return err
		}
		// refuse is an hf repo's key, written for it always, [] included: a
		// reload would otherwise give the default classes back (AI spec
		// §8.2). No other repo may carry it.
		if r.Format != FormatHF {
			mapDelete(&value, "refuse")
		}
		// A hosted repo shows its type and its own fields, and never the
		// upstreams and unused_days it cannot have: a reload of Show's
		// output would refuse them (hosted spec §4).
		if r.Hosted() {
			mapDelete(&value, "unused_days")
			mapDelete(&value, "upstreams")
			key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
			repos.Content = append(repos.Content, key, &value)
			continue
		}
		// A tunnel repo is its hosts, its clients and allow_private: the
		// upstreams and unused_days it cannot have would be refused by a
		// reload (tunnel spec §4.3).
		if r.Tunnel() {
			mapDelete(&value, "unused_days")
			mapDelete(&value, "upstreams")
			key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
			repos.Content = append(repos.Content, key, &value)
			continue
		}
		switch r.Format {
		case FormatOCI:
			if err := showOCIUpstreams(&value, r.Upstreams); err != nil {
				return err
			}
		case FormatNPM:
			if err := showNPMUpstreams(&value, r.Upstreams); err != nil {
				return err
			}
		}
		key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: r.Name}
		repos.Content = append(repos.Content, key, &value)
	}
	doc := showDoc{
		Listen: c.Listen, AdminListen: c.AdminListen, Data: c.Data, TLS: c.TLS,
		Dashboard: c.Dashboard, ShutdownDrain: c.ShutdownDrain,
		TrustedProxies: c.TrustedProxies,
		Log:            c.Log, Egress: c.Egress, Cleanup: c.Cleanup, OCI: c.OCI, AdminUI: c.AdminUI, Repos: repos,
		APT: c.APT, Auth: c.Auth,
		APK: c.APK,
		RPM: c.RPM, Tunnel: c.Tunnel,
	}
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return enc.Close()
}

// showOCIUpstreams writes library_prefix, blob_hosts and token_realms on
// every upstream of an oci repo, false and empty included. The Upstream fields omit them when
// empty, so that pypi and raw upstreams do not carry keys of another format;
// an oci upstream must carry them, because an explicit false or [] overrides
// its preset, and a reload of Show's output would otherwise give the preset's
// values back (OCI spec §5.2).
func showOCIUpstreams(repo *yaml.Node, ups []*Upstream) error {
	list := mapGet(repo, "upstreams")
	if list == nil || len(list.Content) != len(ups) {
		return errors.New("config: show: the upstreams of an oci repo did not encode as a list")
	}
	for i, up := range ups {
		node := list.Content[i]
		// Removed and written again, so that every oci upstream shows the
		// three keys in the same order whether or not they were empty.
		mapDelete(node, "library_prefix")
		mapDelete(node, "blob_hosts")
		mapDelete(node, "token_realms")
		var prefix yaml.Node
		if err := prefix.Encode(up.LibraryPrefix); err != nil {
			return err
		}
		node.Content = append(node.Content, scalarKey("library_prefix"), &prefix,
			scalarKey("blob_hosts"), hostList(up.BlobHosts), scalarKey("token_realms"), hostList(up.TokenRealms))
	}
	return nil
}

// hostList is a list of host names as Show writes it, "[]" when empty.
func hostList(hosts []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	if len(hosts) == 0 {
		n.Style = yaml.FlowStyle // "[]", as file_hosts shows it
	}
	for _, h := range hosts {
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: h})
	}
	return n
}

// showNPMUpstreams writes services on every upstream of an npm repo, false
// included, for the reason showOCIUpstreams gives: the Upstream field omits a
// false, so that no other format carries the key, and an explicit false on
// the registry.npmjs.org preset would come back true from a reload of Show's
// output (npm spec §5.2).
func showNPMUpstreams(repo *yaml.Node, ups []*Upstream) error {
	list := mapGet(repo, "upstreams")
	if list == nil || len(list.Content) != len(ups) {
		return errors.New("config: show: the upstreams of an npm repo did not encode as a list")
	}
	for i, up := range ups {
		node := list.Content[i]
		// Removed and written again, so that the key is in the same place
		// on every npm upstream whether it was true or false.
		mapDelete(node, "services")
		var services yaml.Node
		if err := services.Encode(up.Services); err != nil {
			return err
		}
		node.Content = append(node.Content, scalarKey("services"), &services)
	}
	return nil
}

func scalarKey(k string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k} }
