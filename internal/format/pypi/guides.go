package pypi

import (
	"embed"
	"errors"
	"fmt"
	"net"
	"strings"
	"text/template"

	"github.com/jonhicks/kissmirror/internal/config"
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
// renders, in the order they are shown. A hosted environment is a guide of
// hosted repos only, and every other one of proxy repos only (Plan Q ruling
// Q14): a proxy repo takes no upload, and a hosted repo is never an index to
// use alone in place of PyPI.
type guideSpec struct {
	env, title string
	snippets   []snippetSpec
	hosted     bool
}

// specs are the seven pypi environments of spec §11.7, in the order the
// index lists them: the two installers first, then the build environments.
// The three of a hosted repo follow (hosted spec §10): twine first, which the
// dashboard shows a hosted repo with, as it shows a proxy repo with pip.
//
// Each environment's snippets for an open repo come first, then those "with
// a token" for a closed one (auth spec §11), whose identifiers end in
// .token or name the file that holds the token.
var specs = []guideSpec{
	{env: "pip", title: "pip", snippets: []snippetSpec{
		{id: "pip.conf", title: "pip.conf", lang: "ini"},
		{id: "pip.env", title: "Environment variables", lang: "bash"},
		{id: "pip.conf.token", title: "With a token: pip.conf", lang: "ini"},
		{id: "pip.netrc", title: "With a token: .netrc, beside pip.conf or the variables above", lang: "bash"},
	}},
	{env: "uv", title: "uv", snippets: []snippetSpec{
		{id: "uv.toml", title: "uv.toml", lang: "toml"},
		{id: "uv.env", title: "Environment variables", lang: "bash"},
		{id: "uv.token", title: "With a token: the credentials of the uv.toml index", lang: "bash"},
	}},
	{env: "poetry", title: "Poetry", snippets: []snippetSpec{
		{id: "poetry.config", title: "Source configuration", lang: "bash"},
		{id: "poetry.token", title: "With a token: source and credentials", lang: "bash"},
	}},
	{env: "docker", title: "Docker (official python image)", snippets: []snippetSpec{
		{id: "dockerfile.python", title: "Dockerfile", lang: "dockerfile"},
		{id: "dockerfile.python.token", title: "With a token: Dockerfile with a BuildKit secret", lang: "dockerfile"},
	}},
	{env: "gitlab-ci", title: "GitLab CI", snippets: []snippetSpec{
		{id: "gitlab-ci", title: ".gitlab-ci.yml", lang: "yaml"},
		{id: "gitlab-ci.token", title: "With a token: .gitlab-ci.yml", lang: "yaml"},
	}},
	{env: "github-actions", title: "GitHub Actions", snippets: []snippetSpec{
		{id: "github-actions", title: "Workflow", lang: "yaml"},
		{id: "github-actions.token", title: "With a token: workflow", lang: "yaml"},
	}},
	{env: "jenkins", title: "Jenkins", snippets: []snippetSpec{
		{id: "jenkins", title: "Pipeline", lang: "groovy"},
		{id: "jenkins.token", title: "With a token: pipeline", lang: "groovy"},
	}},
	{env: "twine", title: "twine and pip", hosted: true, snippets: []snippetSpec{
		{id: "pypirc.token", title: "With a token: ~/.pypirc", lang: "bash"},
		{id: "twine.upload", title: "Publish with twine", lang: "bash"},
		{id: "twine.env.token", title: "With a token: publish from CI, without .pypirc", lang: "bash"},
		{id: "pip.install.token", title: "With a token: install with pip, from this repo alone", lang: "bash"},
		{id: "pypi.delete.token", title: "With a token: delete a file", lang: "bash"},
	}},
	{env: "uv-publish", title: "uv publish", hosted: true, snippets: []snippetSpec{
		{id: "uv.index", title: "pyproject.toml: the repo as an explicit index", lang: "toml"},
		{id: "uv.credentials.token", title: "With a token: the index's credentials", lang: "bash"},
		{id: "uv.publish", title: "Publish with uv", lang: "bash"},
		{id: "uv.add", title: "Install: a package pinned to this repo", lang: "bash"},
	}},
	{env: "poetry-publish", title: "Poetry publish", hosted: true, snippets: []snippetSpec{
		{id: "poetry.publish.token", title: "With a token: the repository and its credentials, then publish", lang: "bash"},
		{id: "poetry.source", title: "Install: a package pinned to this repo", lang: "bash"},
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

// newGuideTemplate parses an environment's template file, and for a hosted
// environment guides/hosted.tmpl, which holds what the three share. A
// template that does not parse, or that is missing a block a snippet needs,
// is a programming error caught by the package's tests, never at run time.
func newGuideTemplate(s guideSpec) *guideTemplate {
	files := []string{s.env}
	if s.hosted {
		files = append(files, "hosted")
	}
	t := template.New(s.env)
	for _, name := range files {
		body, err := guideFiles.ReadFile("guides/" + name + ".tmpl")
		if err != nil {
			panic(fmt.Sprintf("pypi: guide %s: %v", s.env, err))
		}
		if _, err := t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("pypi: guide %s: %s: %v", s.env, name, err))
		}
	}
	return &guideTemplate{spec: s, tmpl: t}
}

func (g *guideTemplate) Env() string   { return g.spec.env }
func (g *guideTemplate) Title() string { return g.spec.title }

// ForRepo scopes the guide (guides.RepoScoped): a hosted environment is a
// hosted repo's, every other one a proxy repo's (Plan Q ruling Q14).
func (g *guideTemplate) ForRepo(r *config.Repo) bool { return r.Hosted() == g.spec.hosted }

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
	// IndexHosted is the index-url of a hosted repo's pip snippet, with
	// __token__ and the shell's $KISSMIRROR_TOKEN as its credentials.
	IndexHosted string
	// Upload is a hosted repo's upload URL, <host>/<repo>/, the legacy
	// upload API's (hosted spec §8.2); RepoEnv the repo's name as uv and
	// Poetry spell it in an environment variable: upper case, every other
	// character than a letter or a digit an underscore.
	Upload, RepoEnv string
	// ReadOnly and MaxUpload are a hosted repo's settings, which its
	// guides' pitfalls name.
	ReadOnly  bool
	MaxUpload string
	Insecure  bool // plain http
	Pinned    bool // some names are pinned to an upstream: this is the only index

	// Token is the secret the "with a token" snippets a person pastes carry,
	// or the <TOKEN> placeholder (auth spec §11). IndexToken is the
	// index-url with it as the password, the one URL a guide puts a token
	// in: pip has no other setting for one but .netrc. IndexCI and
	// IndexActions are the same URL with the token taken from the CI's
	// secret store, as a shell variable and as a GitHub secret: a file
	// that is committed never holds the token itself.
	Token, IndexToken, IndexCI, IndexActions string
	// Tok says that a template shared by an environment's two variants is
	// rendering the one with a token (WithToken).
	Tok bool
}

// WithToken is the view for the "with a token" variant of a template that
// renders both, so that the two cannot drift apart.
func (v view) WithToken() view {
	v.Tok = true
	return v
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
	scheme, _, ok := strings.Cut(host, "://")
	if !ok {
		scheme = "https"
		if d.Insecure {
			scheme = "http"
		}
	}
	withPassword := func(password string) string {
		return scheme + "://token:" + password + "@" + hostPort + "/" + d.Repo.Name + "/simple/"
	}
	return view{
		Host: host, HostPort: hostPort, Hostname: hostname(hostPort), Repo: d.Repo.Name,
		Index:       host + "/" + d.Repo.Name + "/simple/",
		IndexHosted: scheme + "://__token__:${KISSMIRROR_TOKEN}@" + hostPort + "/" + d.Repo.Name + "/simple/",
		Upload:      host + "/" + d.Repo.Name + "/", RepoEnv: envName(d.Repo.Name),
		ReadOnly: d.Repo.ReadOnly, MaxUpload: maxUpload(d.Repo),
		Insecure: d.Insecure, Pinned: d.Pinned,
		Token: d.Secret(), IndexToken: withPassword(d.Secret()),
		IndexCI: withPassword("${KISSMIRROR_TOKEN}"), IndexActions: withPassword("${{ secrets.KISSMIRROR_TOKEN }}"),
	}, nil
}

// envName is a repo's name as uv and Poetry read it from an environment
// variable's (UV_INDEX_<NAME>_PASSWORD, POETRY_HTTP_BASIC_<NAME>_PASSWORD):
// upper case, with every character but a letter or a digit an underscore.
func envName(repo string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		}
		return '_'
	}, repo)
}

// maxUpload is a hosted repo's max_upload as its configuration spells it,
// "" for a proxy repo.
func maxUpload(r *config.Repo) string {
	if !r.Hosted() || r.MaxUpload == 0 {
		return ""
	}
	return r.MaxUpload.String()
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
