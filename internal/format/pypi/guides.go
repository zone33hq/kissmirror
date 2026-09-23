package pypi

import (
	"embed"
	"errors"
	"fmt"
	"net"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation (spec §11.7).
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// The templates are text, not html/template, although §11.7 says html: what
// they render is the body of a snippet — an ini file, a shell line, a
// Dockerfile — which a user copies and runs. HTML escaping belongs to the
// page that shows them, and the guides package does it there; doing it here
// would put &amp; in a URL a user pastes into a terminal.

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (spec §11.7, §13.1).
type snippetSpec struct {
	id, title, lang string
}

// guideSpec declares one environment: its template file, and the snippets it
// renders, in the order they are shown.
type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the seven pypi environments of spec §11.7, in the order the
// index lists them: the two installers first, then the build environments.
var specs = []guideSpec{
	{env: "pip", title: "pip", snippets: []snippetSpec{
		{id: "pip.conf", title: "pip.conf", lang: "ini"},
		{id: "pip.env", title: "Environment variables", lang: "bash"},
	}},
	{env: "uv", title: "uv", snippets: []snippetSpec{
		{id: "uv.toml", title: "uv.toml", lang: "toml"},
		{id: "uv.env", title: "Environment variables", lang: "bash"},
	}},
	{env: "poetry", title: "Poetry", snippets: []snippetSpec{
		{id: "poetry.config", title: "Source configuration", lang: "bash"},
	}},
	{env: "docker", title: "Docker (official python image)", snippets: []snippetSpec{
		{id: "dockerfile.python", title: "Dockerfile", lang: "dockerfile"},
	}},
	{env: "gitlab-ci", title: "GitLab CI", snippets: []snippetSpec{
		{id: "gitlab-ci", title: ".gitlab-ci.yml", lang: "yaml"},
	}},
	{env: "github-actions", title: "GitHub Actions", snippets: []snippetSpec{
		{id: "github-actions", title: "Workflow", lang: "yaml"},
	}},
	{env: "jenkins", title: "Jenkins", snippets: []snippetSpec{
		{id: "jenkins", title: "Pipeline", lang: "groovy"},
	}},
}

// Guides returns the pypi guide templates, one per environment.
func Guides() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

// guideTemplate renders one environment's guide.
type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// newGuideTemplate parses an environment's template file. A template that
// does not parse, or that is missing a block a snippet needs, is a
// programming error caught by the package's tests, never at run time.
func newGuideTemplate(s guideSpec) *guideTemplate {
	body, err := guideFiles.ReadFile("guides/" + s.env + ".tmpl")
	if err != nil {
		panic(fmt.Sprintf("pypi: guide %s: %v", s.env, err))
	}
	t, err := template.New(s.env).Parse(string(body))
	if err != nil {
		panic(fmt.Sprintf("pypi: guide %s: %v", s.env, err))
	}
	return &guideTemplate{spec: s, tmpl: t}
}

func (g *guideTemplate) Env() string   { return g.spec.env }
func (g *guideTemplate) Title() string { return g.spec.title }

// Render produces the guide for one instance and one repo.
func (g *guideTemplate) Render(d guides.Data) (guides.Guide, error) {
	v, err := newView(d)
	if err != nil {
		return guides.Guide{}, err
	}
	out := guides.Guide{Format: "pypi", Env: g.spec.env, Title: g.spec.title}
	if out.Purpose, err = g.block("purpose", v); err != nil {
		return guides.Guide{}, err
	}
	if out.Check, err = g.block("check", v); err != nil {
		return guides.Guide{}, err
	}
	pitfalls, err := g.block("pitfalls", v)
	if err != nil {
		return guides.Guide{}, err
	}
	for _, line := range strings.Split(pitfalls, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out.Pitfalls = append(out.Pitfalls, line)
		}
	}
	for _, s := range g.spec.snippets {
		body, err := g.block("snippet:"+s.id, v)
		if err != nil {
			return guides.Guide{}, err
		}
		if body == "" {
			return guides.Guide{}, fmt.Errorf("pypi: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("pypi: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("pypi: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// view is what a guide template sees. It holds the strings a user copies, so
// that no template has to assemble a URL itself and get the slashes wrong.
type view struct {
	Host     string // scheme://host[:port]
	HostPort string // host[:port]: what a reader recognises the instance by
	Hostname string // host alone, without the port: pip's trusted-host
	Repo     string
	Index    string // the index-url: <host>/<repo>/simple/
	Insecure bool   // plain http
	Pinned   bool   // some names are pinned to an upstream: this is the only index
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("pypi: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	hostPort := host
	if _, rest, ok := strings.Cut(host, "://"); ok {
		hostPort = rest
	}
	return view{
		Host: host, HostPort: hostPort, Hostname: hostname(hostPort), Repo: d.Repo.Name,
		Index:    host + "/" + d.Repo.Name + "/simple/",
		Insecure: d.Insecure, Pinned: d.Pinned,
	}, nil
}

// hostname is host[:port] without the port. pip 9.0.3 — the RHEL 8 client of
// the support policy — compares a trusted-host with the URL's hostname as a
// string and never splits a port off, so `trusted-host = mirror.corp:8080`
// silently disables the index and every install fails. A host without a port
// trusts every port there and in every later pip, so the hostname alone is the
// one spelling that works for all of them. uv accepts either form; the guides
// render the hostname there too, so there is one rule to explain.
func hostname(hostPort string) string {
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		return h
	}
	return hostPort
}
