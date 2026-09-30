package maven

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/template"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation. They are text templates, as the other formats'
// are: what they render is a file or a command a user copies, and escaping
// belongs to the page that shows it.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (maven spec §7, §8.2).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the environments of maven spec §7, in the order the index lists
// them.
var specs = []guideSpec{
	{env: "maven", title: "Maven", snippets: []snippetSpec{
		{id: "settings.xml", title: "~/.m2/settings.xml: one mirror per repository id", lang: "xml"},
		{id: "maven.check", title: "Check that Maven fetches through the mirror", lang: "bash"},
	}},
	{env: "gradle", title: "Gradle", snippets: []snippetSpec{
		{id: "init.gradle.kts", title: "~/.gradle/init.d/kissmirror.init.gradle.kts: every build, unchanged", lang: "kotlin"},
		{id: "settings.gradle.kts", title: "settings.gradle.kts: the repositories kept in the project", lang: "kotlin"},
		{id: "gradle.check", title: "Check that a dependency and a plugin come through the mirror", lang: "bash"},
	}},
	{env: "sbt", title: "sbt", snippets: []snippetSpec{
		{id: "repositories", title: "~/.sbt/repositories, and the switch that makes builds use it", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.maven", title: "A Maven build", lang: "dockerfile"},
		{id: "dockerfile.gradle", title: "A Gradle build", lang: "dockerfile"},
	}},
	{env: "private", title: "A company Maven repository", snippets: []snippetSpec{
		{id: "settings.private.xml", title: "~/.m2/settings.xml for a company repository served by a repo of its own", lang: "xml"},
		{id: "repos.private.yaml", title: "The company repository in kissmirror.yaml", lang: "yaml"},
	}},
	{env: "nexus", title: "Leaving Nexus", snippets: []snippetSpec{
		{id: "aliases.yaml", title: "Keep the /repository/<name>/ URLs working", lang: "yaml"},
	}},
}

// Templates are the Maven guides of §7, one per environment.
func Templates() []guides.Template {
	out := make([]guides.Template, 0, len(specs))
	for _, s := range specs {
		out = append(out, newGuideTemplate(s))
	}
	return out
}

type guideTemplate struct {
	spec guideSpec
	tmpl *template.Template
}

// commonFile holds the blocks every environment's template may use: the
// settings file and the init script, which the Dockerfile guide writes too,
// and the pitfalls §7 gives every guide.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("maven: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("maven: guide %s: %v", s.env, err))
		}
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
	out := guides.Guide{Format: config.FormatMaven, Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("maven: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("maven: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("maven: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// The presets of the catalogue entries (§5.1), which say which repo a
// guide's own repo stands for.
const (
	centralPreset = "repo1.maven.org"
	googlePreset  = "dl.google.com-maven"
	pluginsPreset = "plugins.gradle.org"
)

// placeholderRepo is the name the private guide gives a company repository's
// repo when the guide is rendered for one of the public repos.
const placeholderRepo = "acme-maven"

// buildBase is the mirror as a Dockerfile's RUN step spells it: the build
// argument, expanded by the shell.
const buildBase = "${MAVEN_MIRROR}"

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Insecure bool   // plain http

	// Base is what the URLs below start with: Host, or buildBase in a
	// Dockerfile (ForBuild).
	Base string

	// Central, Google and Plugins are the repos Maven Central, Google's
	// repository and the Plugin Portal are served by: the catalogue's
	// names, or the guide's own repo's when it is on the entry's preset.
	// The Has fields say whether the configuration lists them: a repo
	// exists only when listed (defaults spec §8), and a snippet routes
	// nothing to a repo that would answer 404; the Note fields are the
	// comment it carries instead, naming the line to add.
	Central, Google, Plugins             string
	CentralHas, GoogleHas, PluginsHas    bool
	CentralNote, GoogleNote, PluginsNote string
	CentralURL, GoogleURL, PluginsURL    string // Base/<repo>/

	// Private is the repo a company repository is served by: the guide's
	// own repo when it is none of the three, placeholderRepo otherwise
	// (PrivateOwn false), in which case the snippets say to rename it.
	Private    string
	PrivateOwn bool
	PrivateURL string // Base/<Private>/
}

// ForBuild is the view with every URL built on the Dockerfile's build
// argument, for the settings file and the init script a RUN step writes.
func (v view) ForBuild() view {
	return v.withBase(buildBase)
}

func (v view) withBase(base string) view {
	v.Base = base
	v.CentralURL = base + "/" + v.Central + "/"
	v.GoogleURL = base + "/" + v.Google + "/"
	v.PluginsURL = base + "/" + v.Plugins + "/"
	v.PrivateURL = base + "/" + v.Private + "/"
	return v
}

// The notes a snippet carries for a public repo that is not listed.
const (
	centralNote = "Maven Central stays on repo.maven.apache.org: add %s: under repos: to mirror it."
	googleNote  = "Google's Maven repository stays on dl.google.com: add %s: under repos: to mirror it."
	pluginsNote = "The Gradle Plugin Portal stays on plugins.gradle.org: add %s: under repos: to mirror it."
)

// publicRepo is the repo of a catalogue entry: the guide's own repo when it
// is on the entry's preset, the catalogue's name otherwise.
func publicRepo(repo *config.Repo, def, preset string) string {
	if slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool { return u.Preset == preset }) {
		return repo.Name
	}
	return def
}

// listed reports whether the configuration has the maven repo name. Without
// a configuration to look in (d.Lookup nil) every repo counts as listed, and
// the guide is the one of a catalogue that has them all.
func listed(d guides.Data, name string) bool {
	if d.Lookup == nil {
		return true
	}
	r := d.Lookup(name)
	return r != nil && r.Format == config.FormatMaven
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("maven: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{
		Host: host, Repo: d.Repo.Name, Insecure: d.Insecure,
		Central: publicRepo(d.Repo, "maven-central", centralPreset),
		Google:  publicRepo(d.Repo, "google", googlePreset),
		Plugins: publicRepo(d.Repo, "gradle-plugins", pluginsPreset),
	}
	v.CentralHas, v.GoogleHas, v.PluginsHas = listed(d, v.Central), listed(d, v.Google), listed(d, v.Plugins)
	if !v.CentralHas {
		v.CentralNote = fmt.Sprintf(centralNote, v.Central)
	}
	if !v.GoogleHas {
		v.GoogleNote = fmt.Sprintf(googleNote, v.Google)
	}
	if !v.PluginsHas {
		v.PluginsNote = fmt.Sprintf(pluginsNote, v.Plugins)
	}
	v.Private = placeholderRepo
	if d.Repo.Name != v.Central && d.Repo.Name != v.Google && d.Repo.Name != v.Plugins {
		v.Private, v.PrivateOwn = d.Repo.Name, true
	}
	return v.withBase(host), nil
}
