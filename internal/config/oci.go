package config

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
)

// The checks of the OCI spec §4.4 and §5.2: path aliases, the listeners of
// oci repos, and the repo that owns bare /v2/<name>. They run once every
// enabled repo is resolved, because each of them compares one repo with the
// others.

// aliasSegmentRE is what one segment of an alias may hold: the characters a
// URL path carries without escaping. An alias is compared with the decoded
// request path, so a character that needs escaping would match one spelling
// of a URL and not another.
var aliasSegmentRE = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

// checkAlias applies the rules of §4.4 that concern one alias alone: one or
// more segments after a leading "/", none of them empty, "." or "..", and
// nothing under the reserved "/_" paths or under "/v2", which belong to the
// fixed endpoints and to the oci routes whatever the configuration says.
func checkAlias(where, alias string) error {
	rest, ok := strings.CutPrefix(alias, "/")
	switch {
	case !ok:
		return fmt.Errorf("%s: %q must start with /", where, alias)
	case rest == "":
		return fmt.Errorf("%s: %q must have at least one segment, such as /repository/pypi-all", where, alias)
	case strings.HasPrefix(alias, "/_"):
		return fmt.Errorf("%s: %q must not start with /_, which is reserved for the instance's own pages", where, alias)
	case strings.HasPrefix(alias, "/v2"):
		return fmt.Errorf("%s: %q must not start with /v2, which is the OCI distribution API", where, alias)
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "." || seg == ".." || !aliasSegmentRE.MatchString(seg) {
			return fmt.Errorf("%s: %q has an empty or invalid segment (letters, digits, '.', '_', '~' and '-')", where, alias)
		}
	}
	return nil
}

// checkRepoAliases applies the rules of §4.4 to one repo's aliases. An oci
// repo takes none: an alias stands for /<repo>, and an oci repo has no such
// path, since its images live under /v2/, so the router would send its
// aliases nowhere. A setting that does nothing is a trap; the Nexus Docker
// clients an alias would be for are served by the repo's own listener.
func checkRepoAliases(where, format string, aliases []string) error {
	if format == FormatOCI && len(aliases) > 0 {
		return fmt.Errorf("%s: an oci repo takes no alias, since its images are served under /v2/; for the clients of a Nexus connector port, give the repo a listener of its own with listen", where)
	}
	for _, alias := range aliases {
		if err := checkAlias(where, alias); err != nil {
			return err
		}
	}
	return nil
}

// checkAliases applies the rules of §4.4 that compare aliases with each
// other and with repo names. An alias equal to a repo's own path would hide
// that repo; one alias that is a prefix of another would make the route of a
// request depend on the order the router tries them in. Prefixes are counted
// by whole segments: /repository/pypi does not cover /repository/pypi-all.
//
// allNames is every repo the file names, enabled or not, so that enabling a
// repo later never turns a valid file into one whose alias hides it.
func checkAliases(repos []*Repo, allNames []string) error {
	type owned struct{ alias, repo string }
	var seen []owned
	for _, r := range repos {
		where := "repos." + r.Name + ".aliases"
		for _, alias := range r.Aliases {
			for _, name := range allNames {
				if alias == "/"+name {
					return fmt.Errorf("%s: %q equals the repo name %q", where, alias, name)
				}
			}
			for _, o := range seen {
				if segmentPrefix(o.alias, alias) || segmentPrefix(alias, o.alias) {
					short, long := o.alias, alias
					if len(alias) < len(o.alias) {
						short, long = alias, o.alias
					}
					return fmt.Errorf("%s: %q is a prefix of %q (repos.%s)", where, short, long, o.repo)
				}
			}
			seen = append(seen, owned{alias, r.Name})
		}
	}
	return nil
}

// segmentPrefix reports whether prefix is path itself or a run of its
// leading segments.
func segmentPrefix(prefix, path string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// checkRepoListeners refuses a repo listener that names the address of
// another listener of the process (§5.2): the public one, the admin one, or
// another repo's. The second bind would fail at start anyway; saying which
// key collides is what makes the failure readable.
func checkRepoListeners(cfg *Config) error {
	taken := []struct{ field, addr string }{{"listen", cfg.Listen}, {"admin_listen", cfg.AdminListen}}
	// The tunnel listener is checked against every other one first, so that
	// the error names tunnel.listen whichever of them it collides with
	// (tunnel spec §4.3); it is then one of the addresses a repo listener may
	// not take.
	if tl := cfg.Tunnel.Listen; tl != "" {
		others := slices.Clone(taken)
		for _, r := range cfg.Repos {
			if r.Listen != "" {
				others = append(others, struct{ field, addr string }{"repos." + r.Name + ".listen", r.Listen})
			}
		}
		for _, t := range others {
			if sameListen(t.addr, tl) {
				return fmt.Errorf("tunnel.listen: %q is already the address of %s", tl, t.field)
			}
		}
		taken = append(taken, struct{ field, addr string }{"tunnel.listen", tl})
	}
	for _, r := range cfg.Repos {
		if r.Listen == "" {
			continue
		}
		field := "repos." + r.Name + ".listen"
		for _, t := range taken {
			if sameListen(t.addr, r.Listen) {
				return fmt.Errorf("%s: %q is already the address of %s", field, r.Listen, t.field)
			}
		}
		taken = append(taken, struct{ field, addr string }{field, r.Listen})
	}
	return nil
}

// sameListen reports whether two listen addresses would take the same port:
// the same port on the same host, or on any host when either of them binds
// every interface. Port 0 never collides, since the kernel picks a free port
// for each.
func sameListen(a, b string) bool {
	ha, pa, errA := net.SplitHostPort(a)
	hb, pb, errB := net.SplitHostPort(b)
	if errA != nil || errB != nil || pa != pb || pa == "0" {
		return false
	}
	return ha == hb || anyHost(ha) || anyHost(hb)
}

// anyHost reports whether a listen host binds every interface.
func anyHost(h string) bool {
	if h == "" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsUnspecified()
}

// resolveDefaultRepo checks oci.default_repo (§4.1, §5.2): it names an
// enabled oci repo. With no oci repo enabled there is nothing for it to name
// and it is left empty, unless the user wrote a name, which is then a
// mistake worth stopping for. With proxy oci repos enabled, empty is
// refused: dockerd's registry-mirrors reaches only bare /v2/<name>, and an
// owner nobody chose would be worse than a start that says so. Hosted oci
// repos alone may leave it empty (Plan S ruling S32), and may be it.
//
// The built-in value, docker, is not the user's choice: when it names no
// enabled oci repo (docker not listed under repos:, or listed disabled), it
// counts as empty, so that the start asks for the key the user has to write
// instead of refusing a value the user never wrote (defaults first-run spec
// §2.4).
func resolveDefaultRepo(repos []*Repo, name string, userSet bool) (string, error) {
	first := "" // the first enabled proxy oci repo, for the message
	found := false
	for _, r := range repos {
		if r.Format != FormatOCI {
			continue
		}
		if first == "" && !r.Hosted() {
			first = r.Name
		}
		if r.Name == name {
			found = true
		}
	}
	if found {
		return name, nil
	}
	if !userSet {
		name = ""
	}
	switch {
	// Hosted oci repos alone need no default (Plan S ruling S32): nothing
	// but dockerd's registry-mirrors needs bare /v2/<name>, and it only
	// pulls through a mirror. Clients that push name the repo, or its
	// listener.
	case name == "" && first == "":
		return "", nil
	case name == "":
		return "", fmt.Errorf("oci.default_repo: required while a proxy oci repo is enabled; name the repo that serves bare /v2/<name>, such as %s", first)
	}
	return "", fmt.Errorf("oci.default_repo: %q is not an enabled oci repo", name)
}
