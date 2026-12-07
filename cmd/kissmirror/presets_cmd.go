package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/zone33hq/kissmirror/internal/config"
)

func init() {
	register("presets", "list the built-in repos and the hosts they reach", runPresets)
}

// runPresets prints the built-in repo catalogue (defaults first-run spec §3):
// what the binary ships, and the hosts each entry reaches, which is the list
// an operator hands to whoever runs the firewall. It reads the embedded
// catalogue alone: no configuration file, no data directory.
func runPresets(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror presets [--format name] [--config file]"
	fs := flag.NewFlagSet("presets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	only := fs.String("format", "", "list the entries of this format only")
	path := fs.String("config", "", "configuration file; adds a column saying which entries it lists")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	entries := config.Catalogue()
	if *only != "" {
		if formats := config.CatalogueFormats(); !slices.Contains(formats, *only) {
			fmt.Fprintf(stderr, "kissmirror: presets: no built-in repo has the format %q; formats: %s\n", *only, strings.Join(formats, ", "))
			return 2
		}
		entries = slices.DeleteFunc(entries, func(e config.CatalogueEntry) bool { return e.Format != *only })
	}
	var on func(string) string
	var tunnels []*config.Repo
	if *path != "" {
		// Loaded as `config check` loads it, so that an invalid file is the
		// same error; the data directory is optional, since nothing here
		// opens it.
		cfg, err := config.Load(config.Options{Path: *path, DataOptional: true})
		if err != nil {
			fmt.Fprintln(stderr, "kissmirror:", err)
			return 1
		}
		// The hosts of tunnel repos are egress too (tunnel spec §4.3), but
		// of a configuration: the catalogue has none, so a --format
		// selection leaves them out.
		if *only == "" {
			tunnels = cfg.TunnelRepos()
		}
		on = func(name string) string {
			switch {
			case cfg.Repo(name) != nil:
				return "yes"
			case slices.Contains(cfg.Disabled, name):
				return "off"
			}
			return ""
		}
	}
	writePresets(stdout, entries, on)
	writeTunnelHosts(stdout, tunnels)
	return 0
}

// writeTunnelHosts writes, below the catalogue's table, what each tunnel repo
// may reach, one host:port per line and the repo's name on the first: the
// list an operator adds to the outbound rule of the machine that runs the
// tunnel listener. Nothing is written for no repos.
func writeTunnelHosts(w io.Writer, repos []*config.Repo) {
	if len(repos) == 0 {
		return
	}
	var b bytes.Buffer
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TUNNEL REPO\tHOSTS")
	for _, r := range repos {
		name := r.Name
		for _, h := range r.TunnelHosts() {
			fmt.Fprintf(tw, "%s\t%s\n", name, h)
			name = ""
		}
	}
	tw.Flush()
	io.WriteString(w, "\n")
	for _, line := range strings.SplitAfter(b.String(), "\n") {
		if line != "" {
			io.WriteString(w, strings.TrimRight(line, " \n")+"\n")
		}
	}
}

// presetsExtraLine explains the mark after the name of an extra entry
// (defaults spec §11.2). It is written below the table whenever a row
// carries the mark.
const presetsExtraLine = "* extra: `kissmirror init --formats <format>` leaves it out; name it to add it (--formats cuda, or cuda: under repos:)"

// writePresets writes the table, grouped by format in catalogue order. An
// entry with several upstreams takes one line per upstream, the entry's own
// cells on the first. on, when not nil, fills a first column ON. An extra
// entry's name is followed by " *", which a last line explains; the mark is
// a cell of its own word, so the name can still be copied alone.
func writePresets(w io.Writer, entries []config.CatalogueEntry, on func(string) string) {
	var b bytes.Buffer
	tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	row := func(cells ...string) {
		if on == nil {
			cells = cells[1:]
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	row("ON", "FORMAT", "REPO", "UPSTREAM", "EGRESS HOSTS", "NOTE")
	// Grouped by the formats of the entries given, not by CatalogueFormats:
	// they may be a selection, or entries a test built.
	var formats []string
	for _, e := range entries {
		if !slices.Contains(formats, e.Format) {
			formats = append(formats, e.Format)
		}
	}
	extra := false
	for _, f := range formats {
		for _, e := range entries {
			if e.Format != f {
				continue
			}
			state := ""
			if on != nil {
				state = on(e.Name)
			}
			name := e.Name
			if e.Extra {
				name += " *"
				extra = true
			}
			for i, u := range e.Upstreams {
				hosts := strings.Join(u.EgressHosts(), " ")
				if i == 0 {
					row(state, e.Format, name, u.URL, hosts, e.Note)
				} else {
					row("", "", "", u.URL, hosts, "")
				}
			}
		}
	}
	tw.Flush()
	if extra {
		b.WriteString(presetsExtraLine + "\n")
	}
	// tabwriter pads every cell but the last of a line, and a line whose
	// last cells are empty would end in spaces.
	for _, line := range strings.SplitAfter(b.String(), "\n") {
		if line != "" {
			io.WriteString(w, strings.TrimRight(line, " \n")+"\n")
		}
	}
}
