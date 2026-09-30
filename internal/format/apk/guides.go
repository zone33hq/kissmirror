package apk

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
// are: what they render is a command or a file a user copies, and escaping
// belongs to the page that shows it.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (apk spec §7, §8.2).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the environments of apk spec §7, in the order the index lists
// them.
var specs = []guideSpec{
	{env: "alpine", title: "Alpine Linux", snippets: []snippetSpec{
		{id: "repositories.alpine", title: "Point /etc/apk/repositories at the mirror", lang: "bash"},
		{id: "apk.check", title: "Check that every repository goes through the mirror", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.alpine", title: "An Alpine image", lang: "dockerfile"},
	}},
	{env: "wolfi", title: "Wolfi", snippets: []snippetSpec{
		{id: "repositories.wolfi", title: "Point a Wolfi system at the mirror", lang: "bash"},
	}},
	{env: "chainguard", title: "Chainguard (wolfi-base)", snippets: []snippetSpec{
		{id: "repositories.chainguard", title: "Point wolfi-base at the mirror", lang: "bash"},
		{id: "dockerfile.chainguard", title: "A wolfi-base image", lang: "dockerfile"},
	}},
	{env: "private", title: "A company apk repository", snippets: []snippetSpec{
		{id: "repositories.private", title: "Add the repository and its key", lang: "bash"},
	}},
}

// Templates are the apk guides of §7, one per environment.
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
// pitfalls §7 gives every guide.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("apk: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("apk: guide %s: %v", s.env, err))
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
	out := guides.Guide{Format: config.FormatAPK, Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("apk: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("apk: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("apk: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// The presets of the distributions (§5.1), whose URLs the guides rewrite
// in /etc/apk/repositories.
const (
	alpinePreset     = "dl-cdn.alpinelinux.org"
	wolfiPreset      = "packages.wolfi.dev"
	chainguardPreset = "apk.cgr.dev"
)

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL or a sed expression itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Mirror   string // Host/Repo
	Insecure bool   // plain http

	// Alpine, Wolfi and Chainguard are the repos a distribution's
	// repositories file is rewritten to: the catalogue's names, or the
	// guide's own repo's when it is on the distribution's preset. The Has
	// fields say whether the configuration lists them: a repo exists only
	// when listed (defaults spec §8), and a guide rewrites nothing to a repo
	// that would answer 404; the Note fields are then the comment a snippet
	// carries instead, saying which repo to list.
	Alpine, Wolfi, Chainguard             string
	AlpineHas, WolfiHas, ChainguardHas    bool
	AlpineNote, WolfiNote, ChainguardNote string
	AlpineURL, WolfiURL, ChainguardURL    string // Host/Alpine, Host/Wolfi, Host/Chainguard

	// The Sed fields are the sed expressions that rewrite the
	// distribution's URL to the mirror in /etc/apk/repositories, for a
	// command run as it is; the SedBuild fields are the same with the
	// mirror's host taken from $APK_MIRROR, for a Dockerfile.
	AlpineSed, WolfiSed, ChainguardSed                string
	AlpineSedBuild, WolfiSedBuild, ChainguardSedBuild string

	// Private is the repo a company repository is served by: the guide's
	// own repo when it is not a distribution's, "" otherwise, and the
	// snippet then asks for its name (§5.3).
	Private string
}

// The notes a snippet carries for a distribution's repo that is not listed.
const (
	alpineNote     = "Alpine's repositories stay on dl-cdn.alpinelinux.org: add %s: under repos: to mirror them."
	wolfiNote      = "Wolfi's repository stays on packages.wolfi.dev: add %s: under repos: to mirror it."
	chainguardNote = "Chainguard's repository stays on apk.cgr.dev: add %s: under repos: to mirror it."
)

// distroRepo is the repo of a distribution: the guide's own repo when it is
// on the distribution's preset, the catalogue's name otherwise.
func distroRepo(repo *config.Repo, def, preset string) string {
	if slices.ContainsFunc(repo.Upstreams, func(u *config.Upstream) bool { return u.Preset == preset }) {
		return repo.Name
	}
	return def
}

// listed reports whether the configuration has the apk repo name. Without a
// configuration to look in (d.Lookup nil) every repo counts as listed, and
// the guide is the one of a catalogue that has them all.
func listed(d guides.Data, name string) bool {
	if d.Lookup == nil {
		return true
	}
	r := d.Lookup(name)
	return r != nil && r.Format == config.FormatAPK
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("apk: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{
		Host: host, Repo: d.Repo.Name, Mirror: host + "/" + d.Repo.Name, Insecure: d.Insecure,
		Alpine:     distroRepo(d.Repo, "alpine", alpinePreset),
		Wolfi:      distroRepo(d.Repo, "wolfi", wolfiPreset),
		Chainguard: distroRepo(d.Repo, "chainguard", chainguardPreset),
	}
	v.AlpineURL, v.WolfiURL, v.ChainguardURL = host+"/"+v.Alpine, host+"/"+v.Wolfi, host+"/"+v.Chainguard
	v.AlpineHas, v.WolfiHas, v.ChainguardHas = listed(d, v.Alpine), listed(d, v.Wolfi), listed(d, v.Chainguard)
	if v.AlpineHas {
		v.AlpineSed = alpineRewrite.sed("'", host+"/"+v.Alpine)
		v.AlpineSedBuild = alpineRewrite.sed(`"`, "${APK_MIRROR}/"+v.Alpine)
	} else {
		v.AlpineNote = fmt.Sprintf(alpineNote, v.Alpine)
	}
	if v.WolfiHas {
		v.WolfiSed = wolfiRewrite.sed("'", host+"/"+v.Wolfi)
		v.WolfiSedBuild = wolfiRewrite.sed(`"`, "${APK_MIRROR}/"+v.Wolfi)
	} else {
		v.WolfiNote = fmt.Sprintf(wolfiNote, v.Wolfi)
	}
	if v.ChainguardHas {
		v.ChainguardSed = chainguardRewrite.sed("'", host+"/"+v.Chainguard)
		v.ChainguardSedBuild = chainguardRewrite.sed(`"`, "${APK_MIRROR}/"+v.Chainguard)
	} else {
		v.ChainguardNote = fmt.Sprintf(chainguardNote, v.Chainguard)
	}
	if d.Repo.Name != v.Alpine && d.Repo.Name != v.Wolfi && d.Repo.Name != v.Chainguard {
		v.Private = d.Repo.Name
	}
	return v, nil
}

// rewrite is a distribution's URL in /etc/apk/repositories: from is an
// extended regular expression (sed -E, busybox's included) matching the
// URL up to what follows it, which it captures as group n so the
// replacement can put it back: only the whole URL may match, not
// …/alpine-something. Alpine's URL is followed by the branch; Wolfi's and
// Chainguard's are a whole repository, whose trailing slash is dropped,
// since apk would add its own and the mirror refuses an empty path segment.
type rewrite struct {
	from string
	n    int
}

var (
	// Alpine's CDN, and cdn.alpinelinux.org, which alpine:edge names
	// (edge/main, with no /alpine; checked on 2026-09-26) and which serves
	// the same tree with and without /alpine.
	alpineRewrite = rewrite{`https?://(dl-cdn\.alpinelinux\.org/alpine|cdn\.alpinelinux\.org(/alpine)?)(/|$)`, 3}
	// Wolfi's repository only: wolfi-base names apk.cgr.dev/chainguard,
	// Chainguard's repository with keys of its own, which the chainguard
	// guide rewrites to the chainguard repo (apk spec §5.1).
	wolfiRewrite      = rewrite{`https?://packages\.wolfi\.dev/os/?([[:space:]]|$)`, 1}
	chainguardRewrite = rewrite{`https?://apk\.cgr\.dev/chainguard/?([[:space:]]|$)`, 1}
)

// sed writes the expression in single quotes for a command (the mirror
// spelled out) or in double quotes for a Dockerfile (the mirror a variable,
// and the "$" of the expression escaped from the shell).
func (r rewrite) sed(quote, to string) string {
	from := r.from
	if quote == `"` {
		from = strings.ReplaceAll(from, "$", `\$`)
	}
	return fmt.Sprintf(`%ss#%s#%s\%d#%s`, quote, from, to, r.n, quote)
}
