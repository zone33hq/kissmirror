package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/guides"
)

func init() {
	register("client-config", "print how to point a tool at a repository", runClientConfig)
}

// runClientConfig prints the guide of §11.7 for one environment as text, with
// the same content the instance serves at /_guides/ (spec §11.2). It reads
// the configuration and nothing else: it works before the server is started,
// and on a machine that is not the server.
func runClientConfig(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: kissmirror client-config <repo> [--env name] [--config file] [--host URL]"
	// The repo comes first, as the spec spells the command; the flag package
	// stops at the first argument that is not a flag, so it is taken here.
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	name := args[0]
	fs := flag.NewFlagSet("client-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := fs.String("env", "", "the environment to print; without it, the environments are listed")
	path := fs.String("config", "", "configuration file")
	host := fs.String("host", "", "the URL clients use to reach this instance; defaults to `listen`")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	// The guides are templates over the configuration; nothing here opens the
	// store, so a missing `data` must not stop the command — this is the one
	// deployment the spec promises works with no configuration file at all.
	cfg, err := config.Load(config.Options{Path: *path, DataOptional: true})
	if err != nil {
		fmt.Fprintln(stderr, "kissmirror:", err)
		return 1
	}
	repo := cfg.Repo(name)
	if repo == nil {
		fmt.Fprintf(stderr, "kissmirror: no repo %q is enabled; enabled repos: %s\n", name, repoNames(cfg))
		return 1
	}
	// The guides need no engine and no store: they are templates over the
	// configuration.
	formats := newFormats(format.Deps{})
	if formats[repo.Format] == nil {
		fmt.Fprintf(stderr, "kissmirror: this build does not serve the %q format\n", repo.Format)
		return 1
	}
	reg := newGuides(formats)
	entries := entriesOf(reg, cfg, repo.Name)
	if *env == "" {
		listEnvironments(stdout, repo, entries)
		return 0
	}
	g, err := reg.Render(repo.Format, *env, guides.DataForHost(hostURL(*host, cfg), repo, cfg.OCI.DefaultRepo))
	if err != nil {
		fmt.Fprintf(stderr, "kissmirror: %s has no guide for %q; it has: %s\n", repo.Name, *env, envNames(entries))
		return 1
	}
	io.WriteString(stdout, guides.Text(g))
	return 0
}

// entriesOf is the guides of one repo, in the order the registry lists them.
func entriesOf(reg *guides.Registry, cfg *config.Config, repo string) []guides.Entry {
	var out []guides.Entry
	for _, e := range reg.List(cfg) {
		if e.Repo == repo {
			out = append(out, e)
		}
	}
	return out
}

func listEnvironments(w io.Writer, repo *config.Repo, entries []guides.Entry) {
	if len(entries) == 0 {
		fmt.Fprintf(w, "%s (%s) has no guide.\n", repo.Name, repo.Format)
		return
	}
	fmt.Fprintf(w, "Guides for %s (%s):\n\n", repo.Name, repo.Format)
	width := 0
	for _, e := range entries {
		width = max(width, len(e.Env))
	}
	for _, e := range entries {
		fmt.Fprintf(w, "  %-*s  %s\n", width, e.Env, e.Title)
	}
	fmt.Fprintf(w, "\nPrint one with: kissmirror client-config %s --env %s\n", repo.Name, entries[0].Env)
}

func envNames(entries []guides.Entry) string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Env)
	}
	return strings.Join(names, ", ")
}

func repoNames(cfg *config.Config) string {
	if len(cfg.Repos) == 0 {
		return "(none)"
	}
	names := make([]string, 0, len(cfg.Repos))
	for _, r := range cfg.Repos {
		names = append(names, r.Name)
	}
	return strings.Join(names, ", ")
}

// hostURL is the instance as its clients see it: --host when it is given,
// otherwise `listen` turned into a URL that works from this host. A listen
// address with no host, or one that binds everything, becomes localhost:
// "http://:8080" is not a URL a user can paste.
func hostURL(flagHost string, cfg *config.Config) string {
	scheme := "http"
	if cfg.TLS.Enabled() {
		scheme = "https"
	}
	if flagHost != "" {
		h := strings.TrimSuffix(flagHost, "/")
		if !strings.Contains(h, "://") {
			h = scheme + "://" + h
		}
		return h
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return scheme + "://" + cfg.Listen
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "localhost"
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}
