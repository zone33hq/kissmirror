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
// §4): every built-in repo on its own line, the selected ones enabled. It
// never writes a file, so it can never overwrite one, and it fits scripts,
// Dockerfiles and configuration management alike.
func runInit(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror init [--formats list]"
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	list := fs.String("formats", "", "comma-separated formats, built-in repo names or all; without it, the demo set")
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
	if _, err := stdout.Write(config.RenderStarter(sel, command, buildinfo.Version)); err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	return 0
}
