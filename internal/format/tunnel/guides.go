package tunnel

import (
	"embed"
	"fmt"
	"strconv"
	"strings"
	"text/template"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

//go:embed guides/*.tmpl
var files embed.FS

// Templates are the guides of tunnel spec §10: curl, wget, Python, Go, git
// and an ACME client, each pointing the client's HTTPS proxy at the tunnel
// listener. The client matrix runs their snippets exactly as printed, so the
// identifiers and the commands are fixed; trust in a private CA is set up
// outside the snippets, and each guide's pitfalls name where.
func Templates() []guides.Template {
	return []guides.Template{
		newGuide("curl", "curl", snippet{"curl", "Reach an allowed host through the tunnel", "bash"},
			snippet{"curl.token", "With a token: the same, taking the token from the page", "bash"}),
		newGuide("wget", "wget", snippet{"wget.env", "Set the proxy for wget", "bash"}),
		newGuide("python", "Python requests", snippet{"python.env", "Set the proxy for Python", "bash"}),
		newGuide("go", "Go net/http", snippet{"go.env", "Set the proxy for Go programs", "bash"}),
		newGuide("git", "git", snippet{"git.config", "Set the proxy for one host", "bash"}),
		newGuide("acme", "An ACME client", snippet{"acme.env", "Set the proxy for the ACME client", "bash"}),
	}
}

// snippet declares one unit of a guide; its identifier is also the name of
// the template block that renders it.
type snippet struct{ id, title, lang string }

// guide is one environment's guide, laid out like raw's: guides/<env>.tmpl
// has one block per part, and guides/common.tmpl the limits of §12, written
// once.
type guide struct {
	env, title string
	snippets   []snippet
	t          *template.Template
}

func newGuide(env, title string, snippets ...snippet) *guide {
	return &guide{
		env: env, title: title, snippets: snippets,
		t: template.Must(template.ParseFS(files, "guides/common.tmpl", "guides/"+env+".tmpl")),
	}
}

func (g *guide) Env() string   { return g.env }
func (g *guide) Title() string { return g.title }

// data is what the templates see.
type data struct {
	guides.Data
	// Host is the first host of the repo, as a client would type it: a
	// wildcard entry is written with a label in front of its suffix, so that
	// the snippet runs as printed. HostPort adds the port unless it is 443.
	Host     string
	HostPort string
	Wild     bool
	// ProxyAddr is the proxy's host:port, from TunnelURL.
	ProxyAddr string
	// Probe is a host no tunnel repo lists (the .invalid TLD never resolves),
	// to prove the allowlist answers the §6.2 403 line.
	Probe string
}

// TLS reports whether the tunnel listener is reached over TLS.
func (d data) TLS() bool { return strings.HasPrefix(d.TunnelURL, "https://") }

// Creds is the proxy URL with the token as its password. The token is
// $KISSMIRROR_TOKEN, expanded by the shell that runs the snippet.
func (d data) Creds() string { return d.scheme() + "://token:$KISSMIRROR_TOKEN@" + d.ProxyAddr + "/" }

// PlainCreds is Creds over plain HTTP: wget cannot speak TLS to its proxy
// (spec §5.2), so its guide never prints https://, whatever tls says.
func (d data) PlainCreds() string { return "http://token:$KISSMIRROR_TOKEN@" + d.ProxyAddr + "/" }

func (d data) scheme() string {
	if d.TLS() {
		return "https"
	}
	return "http"
}

// Render fills the guide for one instance.
func (g *guide) Render(d guides.Data) (guides.Guide, error) {
	if d.TunnelURL == "" {
		return guides.Guide{}, fmt.Errorf("tunnel.listen is not set: this repo cannot be reached")
	}
	var hosts []config.TunnelHost
	if d.Repo != nil {
		hosts = d.Repo.TunnelHosts()
	}
	if len(hosts) == 0 {
		return guides.Guide{}, fmt.Errorf("tunnel guides: the repo lists no host")
	}
	first := hosts[0]
	td := data{Data: d, Host: first.Name, Wild: first.Wildcard, Probe: "example.invalid",
		ProxyAddr: strings.TrimPrefix(strings.TrimPrefix(d.TunnelURL, "https://"), "http://")}
	if first.Wildcard {
		td.Host = "example." + first.Name
	}
	td.HostPort = td.Host
	if first.Port != 443 {
		td.HostPort += ":" + strconv.Itoa(first.Port)
	}
	out := guides.Guide{}
	var err error
	if out.Purpose, err = g.block("purpose", td); err != nil {
		return guides.Guide{}, err
	}
	for _, s := range g.snippets {
		body, err := g.block(s.id, td)
		if err != nil {
			return guides.Guide{}, err
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	if out.Check, err = g.block("check", td); err != nil {
		return guides.Guide{}, err
	}
	pitfalls, err := g.block("pitfalls", td)
	if err != nil {
		return guides.Guide{}, err
	}
	for _, l := range strings.Split(pitfalls, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out.Pitfalls = append(out.Pitfalls, l)
		}
	}
	return out, nil
}

func (g *guide) block(name string, d data) (string, error) {
	var b strings.Builder
	if err := g.t.ExecuteTemplate(&b, name, d); err != nil {
		return "", fmt.Errorf("tunnel: guide %s: block %q: %w", g.env, name, err)
	}
	return strings.TrimSpace(b.String()), nil
}
