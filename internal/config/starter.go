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
}

// SelectStarter reads the items of `init --formats`: a format selects every
// catalogue entry of that format, a catalogue name selects that entry, and
// all selects every entry. nil, no --formats at all, is the demo set that an
// instance without a configuration file serves. An empty list, an empty item
// or an unknown one is refused with the names that are valid.
func SelectStarter(items []string) (StarterSelection, error) {
	cat := Catalogue()
	if items == nil {
		return StarterSelection{Names: slices.Clone(parsed().demo)}, nil
	}
	var sel StarterSelection
	chosen := map[string]bool{}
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
		found := false
		for _, e := range cat {
			if item == "all" || item == e.Format || item == e.Name {
				chosen[e.Name] = true
				found = true
			}
		}
		if !found {
			return StarterSelection{}, starterError(fmt.Sprintf("%q is neither a format nor a built-in repo", item), cat)
		}
	}
	for _, e := range cat {
		if chosen[e.Name] {
			sel.Names = append(sel.Names, e.Name)
		}
	}
	return sel, nil
}

// starterError names what is valid: the formats and the repos in catalogue
// order, then all.
func starterError(what string, cat []CatalogueEntry) error {
	var names []string
	for _, e := range cat {
		names = append(names, e.Name)
	}
	return fmt.Errorf("--formats: %s; formats: %s; repos: %s; or all",
		what, strings.Join(CatalogueFormats(), ", "), strings.Join(names, ", "))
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
// file shows what else exists, and enabling one is removing a "#".
func RenderStarter(sel StarterSelection, command, version string) []byte {
	cat := Catalogue()
	var b bytes.Buffer
	fmt.Fprintf(&b, "# KissMirror configuration, written by `%s` (kissmirror %s).\n", command, version)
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
		for _, e := range cat {
			if e.Format == f {
				fmt.Fprintf(&b, "%-*s  # %s\n", width, line(e), e.Note)
			}
		}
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
	return b.Bytes()
}
