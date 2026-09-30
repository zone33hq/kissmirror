package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/jonhicks/kissmirror/internal/buildinfo"
	"github.com/jonhicks/kissmirror/internal/config"
)

func init() {
	register("init", "print a starter configuration file", runInit)
}

// runInit prints a starter configuration on stdout (defaults first-run spec
// §4): every built-in repo on its own line, the selected ones enabled. When a
// format item leaves extra repos out, stderr names them (spec §11.2). It
// never writes a file, so it can never overwrite one, and it fits scripts,
// Dockerfiles and configuration management alike.
func runInit(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror init [--formats list]"
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	// The help names the extra repos, since a format item never selects
	// them: this is where a user finds that cuda or pytorch-cpu exist
	// (defaults spec §11.2).
	var extras []string
	for _, e := range config.Catalogue() {
		if e.Extra {
			extras = append(extras, e.Name)
		}
	}
	list := fs.String("formats", "", "comma-separated formats, built-in repo names or all; without it, the demo set.\n"+
		"a format leaves out its extra repos, which are selected by name: "+strings.Join(extras, ", "))
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	// nil, the flag absent, is the demo set; the flag given empty is an
	// empty list, which is a mistake rather than a way to ask for nothing.
	// The header names the items as they were used, trimmed and joined by
	// commas: "pypi, oci" pasted back unquoted would be two arguments.
	var items []string
	command := "kissmirror init"
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "formats" {
			items = []string{}
			if strings.TrimSpace(*list) != "" {
				items = strings.Split(*list, ",")
			}
			for i := range items {
				items[i] = strings.TrimSpace(items[i])
			}
			command += " --formats " + strings.Join(items, ",")
		}
	})
	sel, err := config.SelectStarter(items)
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror: init:", err)
		return 2
	}
	if sel.All {
		fmt.Fprintln(stderr, "kissmirror:", config.StarterAllWarning())
	}
	if note := sel.ExtrasNote(); note != "" {
		fmt.Fprintln(stderr, "kissmirror:", note)
	}
	if _, err := stdout.Write(config.RenderStarter(sel, command, buildinfo.Version)); err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	return 0
}
