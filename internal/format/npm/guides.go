package npm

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

// The guide templates are embedded, so that an instance in an air gap
// serves its own documentation (spec §11.7). They are text/template, like
// pypi's: what they render is a file or a shell line a user copies, and
// HTML escaping belongs to the page that shows it.
//
// Every template holds the blocks "purpose", "check", "pitfalls" and one
// "snippet:<id>" per snippet, and the shared blocks of common.tmpl; the
// templates of a hosted repo also those of hosted.tmpl.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (npm spec §9.1, §9.2).
type snippetSpec struct {
	id, title, lang string
}

// guideSpec declares one environment: its template file, and the snippets
// it renders, in the order they are shown. A hosted environment is a guide
// of hosted repos only, and every other one of proxy repos only (Plan R
// ruling R17, as Plan Q ruling Q14 for pypi): a proxy repo takes no
// publish, and a hosted repo holds only what is published to it.
type guideSpec struct {
	env, title string
	snippets   []snippetSpec
	hosted     bool
}

// specs are the six environments of npm spec §9.1, in the order the index
// lists them: the four installers, then the image build. Each ends with
// its snippet "with a token" for a closed repo (auth spec §11), whose
// identifier ends in .token. The three of a hosted repo follow (Plan R
// ruling R17): npm first, which the dashboard shows a hosted repo with.
var specs = []guideSpec{
	{env: "npm", title: "npm", snippets: []snippetSpec{
		{id: "npmrc", title: ".npmrc", lang: "ini"},
		{id: "npm.env", title: "Environment variables", lang: "bash"},
		{id: "npm.check", title: "Check", lang: "bash"},
		{id: "npmrc.token", title: "With a token: ~/.npmrc", lang: "ini"},
	}},
	{env: "yarn", title: "Yarn 1 (classic)", snippets: []snippetSpec{
		{id: "yarn.config", title: "Registry setting", lang: "bash"},
		{id: "yarn.token", title: "With a token: ~/.npmrc", lang: "ini"},
	}},
	{env: "yarn-berry", title: "Yarn 2 and later (berry)", snippets: []snippetSpec{
		{id: "yarnrc.yml", title: ".yarnrc.yml", lang: "yaml"},
		{id: "yarnrc.yml.token", title: "With a token: ~/.yarnrc.yml, beside the project's", lang: "yaml"},
	}},
	{env: "pnpm", title: "pnpm", snippets: []snippetSpec{
		{id: "pnpm.npmrc", title: ".npmrc", lang: "ini"},
		{id: "pnpm.npmrc.token", title: "With a token: ~/.npmrc", lang: "ini"},
	}},
	{env: "bun", title: "Bun", snippets: []snippetSpec{
		{id: "bunfig.toml", title: "bunfig.toml", lang: "toml"},
		{id: "bunfig.toml.token", title: "With a token: ~/.bunfig.toml", lang: "toml"},
	}},
	{env: "docker", title: "Docker (official node image)", snippets: []snippetSpec{
		{id: "dockerfile.node", title: "Dockerfile", lang: "dockerfile"},
		{id: "dockerfile.node.token", title: "With a token: Dockerfile with a BuildKit secret", lang: "dockerfile"},
	}},
	{env: "npm-publish", title: "npm publish", hosted: true, snippets: []snippetSpec{
		{id: "npmrc.scope", title: "The project's .npmrc: your scope from this repo", lang: "ini"},
		{id: "npm.token", title: "With a token: ~/.npmrc", lang: "bash"},
		{id: "npm.publish-config", title: "package.json: publish to this repo", lang: "bash"},
		{id: "npm.publish", title: "Publish", lang: "bash"},
		{id: "npm.install", title: "Install a package of the scope", lang: "bash"},
		{id: "npm.dist-tag", title: "Dist-tags (write)", lang: "bash"},
		{id: "npm.deprecate", title: "Deprecate a version (write)", lang: "bash"},
		{id: "npm.undeprecate", title: "Take a deprecation back (write)", lang: "bash"},
		{id: "npm.unpublish", title: "Unpublish a version (delete)", lang: "bash"},
		{id: "npm.unpublish-package", title: "Unpublish a whole package (delete)", lang: "bash"},
	}},
	{env: "pnpm-publish", title: "pnpm publish", hosted: true, snippets: []snippetSpec{
		{id: "pnpm.npmrc.scope", title: "The project's .npmrc: your scope from this repo", lang: "ini"},
		{id: "pnpm.token", title: "With a token: ~/.npmrc", lang: "bash"},
		{id: "pnpm.workspace", title: "pnpm-workspace.yaml: your scope needs no release age", lang: "yaml"},
		{id: "pnpm.publish", title: "Publish", lang: "bash"},
		{id: "pnpm.add", title: "Install a package of the scope", lang: "bash"},
	}},
	{env: "yarn-publish", title: "Yarn 2 and later: yarn npm publish", hosted: true, snippets: []snippetSpec{
		{id: "yarnrc.yml.scope", title: "The project's .yarnrc.yml: your scope from this repo", lang: "yaml"},
		{id: "yarn.publish", title: "Publish", lang: "bash"},
		{id: "yarn.add", title: "Install a package of the scope", lang: "bash"},
		{id: "yarn.tag", title: "Dist-tags (write)", lang: "bash"},
	}},
}

// Guides returns the npm guide templates, one per environment.
func Guides() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

// Guides are the six npm environments of npm spec §9.1 and the three of a
// hosted npm repo.
func (f *Format) Guides() []guides.Template { return Guides() }

// guideTemplate renders one environment's guide.
type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// newGuideTemplate parses an environment's template with the shared
// blocks. A template that does not parse is a programming error caught by
// the package's tests, never at run time.
func newGuideTemplate(s guideSpec) *guideTemplate {
	files := []string{"guides/common.tmpl", "guides/" + s.env + ".tmpl"}
	if s.hosted {
		files = append(files, "guides/hosted.tmpl")
	}
	t, err := template.New(s.env).ParseFS(guideFiles, files...)
	if err != nil {
		panic(fmt.Sprintf("npm: guide %s: %v", s.env, err))
	}
	return &guideTemplate{spec: s, tmpl: t}
}

func (g *guideTemplate) Env() string   { return g.spec.env }
func (g *guideTemplate) Title() string { return g.spec.title }

// ForRepo scopes the guide (guides.RepoScoped): a hosted environment is a
// hosted repo's, every other one a proxy repo's (Plan R ruling R17).
func (g *guideTemplate) ForRepo(r *config.Repo) bool { return r.Hosted() == g.spec.hosted }

// Render produces the guide for one instance and one repo.
func (g *guideTemplate) Render(d guides.Data) (guides.Guide, error) {
	v, err := newView(d)
	if err != nil {
		return guides.Guide{}, err
	}
	out := guides.Guide{Format: "npm", Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("npm: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("npm: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("npm: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// view is what a guide template sees: the strings a user copies, built
// here so that no template assembles a URL itself.
type view struct {
	Host     string // scheme://host[:port]
	HostPort string // host[:port]: what a reader recognises the instance by
	Hostname string // host alone: what yarn berry's unsafeHttpWhitelist takes
	Repo     string
	Registry string // <host>/<repo>/: the registry setting, with its slash
	Insecure bool   // plain http
	Pinned   bool   // some names are pinned to an upstream

	// Token is the secret, or the <TOKEN> placeholder (auth spec §11).
	// AuthKey is the registry as npm, pnpm and Yarn 1 bind a credential
	// to it, //<host>/<repo>/, without a scheme; BerryKey is the same
	// without the last slash, as Yarn berry's npmRegistries names it.
	Token, AuthKey, BerryKey string
	// Tok says that a template shared by an environment's two variants is
	// rendering the one with a token (WithToken).
	Tok bool

	// ReadOnly and MaxUpload are a hosted repo's settings, which its
	// guides' pitfalls name.
	ReadOnly  bool
	MaxUpload string
}

// WithToken is the view for the "with a token" variant of a template that
// renders both, so that the two cannot drift apart.
func (v view) WithToken() view {
	v.Tok = true
	return v
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("npm: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	hostPort := host
	if _, rest, ok := strings.Cut(host, "://"); ok {
		hostPort = rest
	}
	hostname := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		hostname = h
	}
	return view{
		Host: host, HostPort: hostPort, Hostname: hostname, Repo: d.Repo.Name,
		Registry: host + "/" + d.Repo.Name + "/",
		Insecure: d.Insecure, Pinned: d.Pinned,
		Token: d.Secret(), AuthKey: "//" + hostPort + "/" + d.Repo.Name + "/", BerryKey: "//" + hostPort + "/" + d.Repo.Name,
		ReadOnly: d.Repo.ReadOnly, MaxUpload: maxUpload(d.Repo),
	}, nil
}

// maxUpload is a hosted repo's max_upload as its configuration spells it,
// "" for a proxy repo.
func maxUpload(r *config.Repo) string {
	if !r.Hosted() || r.MaxUpload == 0 {
		return ""
	}
	return r.MaxUpload.String()
}
