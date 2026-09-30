package raw

import (
	"embed"
	"fmt"
	"path"
	"strings"
	"text/template"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/guides"
)

// ExamplePath is the path every raw guide downloads. The offline client
// matrix runs the snippets exactly as a user reads them (spec §2: what is
// documented is what is tested), so its fixture serves this path; changing it
// means changing the fixture.
const ExamplePath = "example/1.0/example-1.0.tar.gz"

//go:embed guides/*.tmpl
var files embed.FS

// Templates are the raw guides of spec §11.7: curl, wget and a download step
// in a Dockerfile, each with its snippet "with a token" for a closed repo
// (auth spec §11), and the upload guide of a hosted repo (hosted spec §8.1,
// Plan P ruling R18), whose snippets all carry a token since the anonymous
// group never writes.
func Templates() []guides.Template {
	return []guides.Template{
		newGuide("curl", "curl", snippet{"curl", "Download a file", "bash"},
			snippet{"curl.token", "With a token: download a file", "bash"}),
		newGuide("wget", "wget", snippet{"wget", "Download a file", "bash"},
			snippet{"wget.token", "With a token: download a file", "bash"}),
		newGuide("dockerfile", "Dockerfile download step", snippet{"dockerfile.download", "Download in a build stage", "dockerfile"},
			snippet{"dockerfile.download.token", "With a token: download in a build stage, with a BuildKit secret", "dockerfile"}),
		hostedOnly{newGuide("upload", "Upload with curl", snippet{"upload.token", "With a token: publish a file", "bash"},
			snippet{"delete.token", "With a token: delete a file", "bash"})},
	}
}

// hostedOnly is a guide of hosted raw repos only (guides.RepoScoped): a
// proxy repo takes no upload, and its guides must not say otherwise.
// Downloading from a hosted repo is the same command as from a proxy one, so
// the other guides stay every raw repo's.
type hostedOnly struct{ *guide }

func (hostedOnly) ForRepo(r *config.Repo) bool { return r.Hosted() }

// snippet declares one unit of a guide. Its identifier is also the name of
// the template block that renders it.
type snippet struct{ id, title, lang string }

// guide is one environment's guide. Everything a user reads lives in
// guides/<env>.tmpl, as one block per part: "purpose", one per snippet
// identifier, "check" and "pitfalls" (one per line). guides/common.tmpl holds
// what every raw environment shares, so that the documented limits of §8.5
// are written once. A translation adds files and never touches this code.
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

// data is what the templates see: the instance, whose fields and methods
// are promoted ({{.Host}}, {{.Repo.Name}}, {{.Insecure}}, {{.Secret}}: the
// token or its placeholder), the example path and its directory. Tok says
// that a template shared by a guide's two variants is rendering the one with
// a token.
type data struct {
	guides.Data
	Path string
	Dir  string
	Tok  bool
}

// WithToken is the data of the "with a token" variant of a template that
// renders both, so that the two cannot drift apart.
func (d data) WithToken() data {
	d.Tok = true
	return d
}

// Render fills the guide for one instance.
func (g *guide) Render(d guides.Data) (guides.Guide, error) {
	td := data{Data: d, Path: ExamplePath, Dir: path.Dir(ExamplePath)}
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
	out.Pitfalls = lines(pitfalls)
	return out, nil
}

// block renders one named block of the guide's template set.
func (g *guide) block(name string, d data) (string, error) {
	var b strings.Builder
	if err := g.t.ExecuteTemplate(&b, name, d); err != nil {
		return "", fmt.Errorf("raw: guide %s: block %q: %w", g.env, name, err)
	}
	return strings.TrimSpace(b.String()), nil
}

// lines is how a template writes a list: one entry per non-empty line, which
// keeps conditional entries ({{if .Insecure}}) readable in the template.
func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
