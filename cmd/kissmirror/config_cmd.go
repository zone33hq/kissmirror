package main

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format/maven"
)

func init() {
	register("config", "check or show the configuration", runConfig)
}

func runConfig(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror config check|show [--data dir] [file]"
	if len(args) == 0 || (args[0] != "check" && args[0] != "show") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet("config "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, usage)
		fs.PrintDefaults()
	}
	data := fs.String("data", "", "data directory; overrides `data` in the file")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	cfg, err := config.Load(config.Options{Path: fs.Arg(0), Data: *data})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	if args[0] == "show" {
		if err := cfg.Show(stdout); err != nil {
			fmt.Fprintln(stderr, "kissmirror:", err)
			return 1
		}
		return 0
	}
	// Warnings go to stderr and leave the check passing, as serve's start
	// logs them and starts.
	for _, w := range maven.NameWarnings(cfg) {
		fmt.Fprintln(stderr, "kissmirror: warning:", w.Message)
	}
	// The tunnel warnings that need no identity (tunnel spec §4.3, §5.2);
	// the anonymous grant serve also warns about is runtime state, which
	// this command never reads.
	for _, w := range cfg.TunnelWarnings() {
		fmt.Fprintln(stderr, "kissmirror: warning:", w.Message)
	}
	names := make([]string, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	switch len(names) {
	case 0:
		fmt.Fprintln(stdout, "ok: no repo enabled")
	case 1:
		fmt.Fprintln(stdout, "ok: 1 repo enabled:", names[0])
	default:
		fmt.Fprintf(stdout, "ok: %d repos enabled: %s\n", len(names), strings.Join(names, ", "))
	}
	return 0
}
