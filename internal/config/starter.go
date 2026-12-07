package config

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

// The starter file of `kissmirror init` (defaults first-run spec §4). It is
// rendered here rather than in the command, so that this package's tests can
// load every variant with the loader serve uses.

// StarterSelection is the catalogue entries a starter file enables.
type StarterSelection struct {
	Names []string // catalogue names, in catalogue order
	All   bool     // the list held `all`, which carries a warning
	// Tunnel is set by the item `tunnel`, which is no catalogue format: it
	// adds a tunnel block and a placeholder tunnel repo, and with no other
	// item it is a gateway instance (tunnel spec §13.1).
	Tunnel bool
	// LeftOut is the extra entries of the formats named that no item
	// selected, in catalogue order: what init tells the user exists.
	LeftOut []string
	items   []string // the items, trimmed, for the example of ExtrasNote
}

// SelectStarter reads the items of `init --formats`: a format selects every
// catalogue entry of that format but the extra ones, a catalogue name
// selects that entry, extra or not, and all selects every entry (spec §4,
// §11.2). nil, no --formats at all, is the demo set that an instance without
// a configuration file serves. An empty list, an empty item or an unknown
// one is refused with the names that are valid.
func SelectStarter(items []string) (StarterSelection, error) {
	cat := Catalogue()
	if items == nil {
		return StarterSelection{Names: slices.Clone(parsed().demo)}, nil
	}
	var sel StarterSelection
	chosen, formats := map[string]bool{}, map[string]bool{}
	if len(items) == 0 {
		return sel, starterError("the list is empty", cat)
	}
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			return StarterSelection{}, starterError("an item is empty", cat)
		}
		if item == "all" {
			sel.All = true
		}
		sel.items = append(sel.items, item)
		if item == "tunnel" {
			sel.Tunnel = true
			continue
		}
		found := false
		for _, e := range cat {
			switch {
			case item == e.Format:
				// A format known by its extra entries alone is still found.
				found, formats[e.Format] = true, true
				if !e.Extra {
					chosen[e.Name] = true
				}
			case item == "all" || item == e.Name:
				chosen[e.Name] = true
				found = true
			}
		}
		if !found {
			return StarterSelection{}, starterError(fmt.Sprintf("%q is neither a format nor a built-in repo", item), cat)
		}
	}
	for _, e := range cat {
		switch {
		case chosen[e.Name]:
			sel.Names = append(sel.Names, e.Name)
		case e.Extra && formats[e.Format]:
			sel.LeftOut = append(sel.LeftOut, e.Name)
		}
	}
	return sel, nil
}

// ExtrasNote is what init says on stderr when a format selection left extra
// entries out, with the command line that would add the first: a user who
// asked for apt learns that cuda exists. It is empty when nothing was left
// out.
func (s StarterSelection) ExtrasNote() string {
	if len(s.LeftOut) == 0 {
		return ""
	}
	return fmt.Sprintf("extra repos are selected by name only, left out: %s (for example --formats %s)",
		strings.Join(s.LeftOut, ", "), strings.Join(append(slices.Clone(s.items), s.LeftOut[0]), ","))
}

// starterError names what is valid: the formats and the repos in catalogue
// order, then all.
func starterError(what string, cat []CatalogueEntry) error {
	var names []string
	for _, e := range cat {
		names = append(names, e.Name)
	}
	return fmt.Errorf("--formats: %s; formats: %s; repos: %s; or all",
		what, strings.Join(append(CatalogueFormats(), FormatTunnel), ", "), strings.Join(names, ", "))
}

// StarterAllWarning is what `init --formats all` says on stderr and above
// repos: in the file: every enabled built-in repo is a path to the internet.
func StarterAllWarning() string {
	return fmt.Sprintf("all %d built-in repos are enabled: each is an anonymous path from this mirror to an upstream; keep the ones you use.", len(Catalogue()))
}

// RenderStarter writes the starter file. command is the command line the
// header names and version the binary's. Every catalogue entry is written,
// grouped by format in catalogue order, the selected ones as "  <name>:" and
// the others commented out, each with its note in one aligned column; so the
// file shows what else exists, and enabling one is removing a "#". A
// format's extra entries follow its other ones under a heading of their own,
// which says that the format does not select them (spec §11.2).
func RenderStarter(sel StarterSelection, command, version string) []byte {
	cat := Catalogue()
	var b bytes.Buffer
	fmt.Fprintf(&b, "# KissMirror configuration, written by `%s` (kissmirror %s).\n", command, version)
	if sel.Tunnel && len(sel.Names) == 0 {
		b.WriteString(gatewayStarter)
		return b.Bytes()
	}
	b.WriteString("# `kissmirror presets` lists every built-in repo, its upstream and the hosts it reaches.\n")
	b.WriteString("# A repo exists once it is listed under repos:; remove the # in front of a name to add it.\n")
	b.WriteString("listen: \":8080\"\n")
	b.WriteString("data: /var/lib/kissmirror\n")
	if sel.All {
		b.WriteString("# " + StarterAllWarning() + "\n")
	}
	b.WriteString("repos:\n")

	line := func(e CatalogueEntry) string {
		if slices.Contains(sel.Names, e.Name) {
			return "  " + e.Name + ":"
		}
		return "  # " + e.Name + ":"
	}
	// The notes start two spaces after the longest entry, commented out:
	// the column stays put whichever entries are selected.
	width := 0
	for _, e := range cat {
		width = max(width, len("  # "+e.Name+":"))
	}
	for _, f := range CatalogueFormats() {
		b.WriteString("  # " + f + "\n")
		for _, extra := range []bool{false, true} {
			heading := extra
			for _, e := range cat {
				if e.Format != f || e.Extra != extra {
					continue
				}
				if heading {
					fmt.Fprintf(&b, "  # %s, extra: selected by name, not by --formats %s\n", f, f)
					heading = false
				}
				fmt.Fprintf(&b, "%-*s  # %s\n", width, line(e), e.Note)
			}
		}
	}

	// The placeholder repo sits under repos:, so it comes before whatever
	// follows the repos mapping; its host is the one a matrix row and a
	// reader both recognise as one to replace.
	if sel.Tunnel {
		b.WriteString(tunnelPlaceholder)
	}

	// docker owns bare /v2/ by the defaults' own oci.default_repo; without it
	// an oci selection must name the repo that does (spec §2.4), or the file
	// would not load.
	if !slices.Contains(sel.Names, "docker") {
		for _, e := range cat {
			if e.Format == FormatOCI && slices.Contains(sel.Names, e.Name) {
				fmt.Fprintf(&b, "oci: { default_repo: %s }\n", e.Name)
				break
			}
		}
	}
	if sel.Tunnel {
		b.WriteString(tunnelBlock)
	}
	return b.Bytes()
}

// The tunnel pieces of a starter (tunnel spec §4, §13.1). api.example.com is
// a placeholder to replace with the hosts a tunnel may reach.
const (
	tunnelBlock = "# Tunnels: CONNECT through :3128 to the hosts of the tunnel repos, for the accounts granted them by name.\n" +
		"tunnel:\n  listen: \":3128\"\n"
	tunnelPlaceholder = "  # A tunnel repo: replace the placeholder host; grant it by name (kissmirror group grant).\n" +
		"  example:\n    format: tunnel\n    hosts:\n      - api.example.com\n"
	gatewayStarter = "# A gateway instance (tunnel spec §13.1): tunnel repos only, no mirror.\n" +
		"# The main listener keeps /_health and /_status for the supervisor, the dashboard, and the admin UI when a password is set.\n" +
		"# It has identities of its own: create service accounts, tokens and groups on it (kissmirror sa, token, group), not on a mirror.\n" +
		"listen: \":8080\"\n" +
		"admin_listen: \"127.0.0.1:8081\"\n" +
		"data: /var/lib/kissmirror-gateway\n" +
		"tunnel:\n  listen: \":3128\"\n" +
		"repos:\n" +
		"  # Replace the placeholder host; grant the repo by name to the accounts that may open a tunnel.\n" +
		"  example:\n    format: tunnel\n    hosts:\n      - api.example.com\n"
)
