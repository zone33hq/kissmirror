package hf

import (
	"embed"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"text/template"
	"unicode"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// The guide templates are embedded, so that an instance in an air gap serves
// its own documentation. They are text templates, as the other formats'
// are.
//
//go:embed guides/*.tmpl
var guideFiles embed.FS

// snippetSpec declares one unit of a guide. The identifiers are the fixed
// vocabulary the client matrix runs (AI spec §9.1, survey §9.3).
type snippetSpec struct{ id, title, lang string }

type guideSpec struct {
	env, title string
	snippets   []snippetSpec
}

// specs are the environments of AI spec §9.1, in the order the index lists
// them.
var specs = []guideSpec{
	{env: "shell", title: "Shell and CI", snippets: []snippetSpec{
		{id: "hf.env", title: "The environment every huggingface_hub client reads", lang: "bash"},
	}},
	{env: "python", title: "Python: huggingface_hub, transformers, datasets", snippets: []snippetSpec{
		{id: "hf.python", title: "huggingface_hub: one file, then a whole model", lang: "python"},
		{id: "transformers.python", title: "transformers: a tokenizer and a model", lang: "python"},
		{id: "datasets.python", title: "datasets: a dataset, its Parquet conversion, and streaming", lang: "python"},
	}},
	{env: "cli", title: "The hf CLI", snippets: []snippetSpec{
		{id: "hf.cli", title: "Download a model with hf download", lang: "bash"},
	}},
	{env: "vllm", title: "vLLM", snippets: []snippetSpec{
		{id: "vllm.docker", title: "Serve a model with vLLM's container, its weights through the mirror", lang: "bash"},
	}},
	{env: "ollama", title: "Use a model with Ollama", snippets: []snippetSpec{
		{id: "ollama.gguf", title: "Download a GGUF file and import it with ollama create", lang: "bash"},
	}},
	{env: "dockerfile", title: "Dockerfile", snippets: []snippetSpec{
		{id: "dockerfile.hf", title: "Bake a model into an image at build time", lang: "dockerfile"},
	}},
	{env: "limits", title: "Gated models, refused files and limits", snippets: []snippetSpec{
		{id: "repos.hf.yaml", title: "Gated models, refused classes and exceptions in kissmirror.yaml", lang: "yaml"},
	}},
}

// Templates are the hf guides of §9.1, one per environment.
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

// commonFile holds the blocks every environment's template may use.
const commonFile = "guides/common.tmpl"

// newGuideTemplate parses an environment's template file, with the common
// blocks. A template that does not parse is a programming error caught by
// the package's tests.
func newGuideTemplate(s guideSpec) *guideTemplate {
	t := template.New(s.env)
	for _, name := range []string{commonFile, "guides/" + s.env + ".tmpl"} {
		body, err := guideFiles.ReadFile(name)
		if err != nil {
			panic(fmt.Sprintf("hf: guide %s: %v", s.env, err))
		}
		if t, err = t.Parse(string(body)); err != nil {
			panic(fmt.Sprintf("hf: guide %s: %v", s.env, err))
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
	out := guides.Guide{Format: config.FormatHF, Env: g.spec.env, Title: g.spec.title}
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
			return guides.Guide{}, fmt.Errorf("hf: guide %s: snippet %s is empty", g.spec.env, s.id)
		}
		out.Snippets = append(out.Snippets, guides.Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return out, nil
}

// block executes one named block of the environment's template.
func (g *guideTemplate) block(name string, v view) (string, error) {
	t := g.tmpl.Lookup(name)
	if t == nil {
		return "", fmt.Errorf("hf: guide %s: no block %q", g.spec.env, name)
	}
	var b strings.Builder
	if err := t.Execute(&b, v); err != nil {
		return "", fmt.Errorf("hf: guide %s: %s: %w", g.spec.env, name, err)
	}
	return strings.Trim(b.String(), "\n"), nil
}

// The examples the snippets fetch when the MODEL and DATASET variables are
// not set: a tiny public model with safetensors weights, and a small
// public Parquet dataset with a Parquet conversion, both read on
// 2026-09-28. The variables let a row of the client matrix run a snippet as
// it is against the fixture's repos.
const (
	exampleModel   = "hf-internal-testing/tiny-random-bert"
	exampleDataset = "cornell-movie-review-data/rotten_tomatoes"
)

// The Ollama guide's example (AI spec §14.5): a tiny public GGUF, about
// 105 MB, read on 2026-09-30, and the name Ollama gives it. ollama pull
// cannot go through the mirror yet, so the guide downloads the GGUF file
// and imports it.
const (
	exampleOllamaModel = "bartowski/SmolLM2-135M-Instruct-GGUF"
	exampleOllamaFile  = "SmolLM2-135M-Instruct-Q4_K_M.gguf"
	exampleOllamaName  = "smollm2-135m"
)

// The hosts an egress firewall at the mirror must allow (survey U14, §8.1):
// the Hub, and the CDN its large files are redirected to.
var egressHosts = []string{"huggingface.co", "us.aws.cdn.hf.co"}

// view is what a guide template sees: every string a user copies, built
// here so that no template assembles a URL itself.
type view struct {
	Host     string // scheme://host[:port], no trailing slash
	Repo     string // the repo the guide is for
	Endpoint string // HF_ENDPOINT: Host/Repo
	Insecure bool   // plain http
	Token    string // the secret, or the <TOKEN> placeholder (auth spec §11)

	Model, Dataset string // the examples

	// OllamaModel, OllamaFile and OllamaName are the Ollama guide's
	// example: a GGUF repository, one of its files, and the model's name.
	OllamaModel, OllamaFile, OllamaName string

	// Exclude's patterns match every case (caseless); Patterns are the same
	// as a reader reads them, in lower case. EgressSeen are the other hosts
	// the Hub was seen redirecting files to (the review of Plan U, U-M9).
	Patterns   []string
	EgressSeen []string

	// The repo's policy (AI spec §8.1, §8.2), as it is configured: what the
	// limits guide describes and what a download is told to leave out.
	Gated   []string
	Refuse  []string // the refused classes, [] for none
	Exclude []string // the file patterns of the refused classes
	Allow   []allowLine
	Egress  []string

	// ViewerHost is the host datasets asks for the dataset viewer:
	// "datasets-server." before the host name of HF_ENDPOINT
	// (datasets/utils/_dataset_viewer.py).
	ViewerHost string
}

// allowLine is one allow entry as the limits guide prints it.
type allowLine struct {
	Repo, Classes, Reason string
}

// classPatterns are the file names of each class, as a download excludes
// them (§8.2).
func classPatterns(class string) []string {
	var out []string
	for ext, c := range classes {
		if c == class {
			out = append(out, "*"+ext)
		}
	}
	sort.Strings(out)
	return out
}

func newView(d guides.Data) (view, error) {
	if d.Repo == nil {
		return view{}, errors.New("hf: the guide has no repo")
	}
	host := strings.TrimSuffix(d.Host, "/")
	v := view{
		Host: host, Repo: d.Repo.Name, Endpoint: host + "/" + d.Repo.Name, Insecure: d.Insecure, Token: d.Secret(),
		Model: exampleModel, Dataset: exampleDataset,
		OllamaModel: exampleOllamaModel, OllamaFile: exampleOllamaFile, OllamaName: exampleOllamaName,
		Gated: d.Repo.Gated, Refuse: d.Repo.Refuse, Egress: egressHosts,
	}
	if u, err := url.Parse(host); err == nil && u.Hostname() != "" {
		v.ViewerHost = "datasets-server." + u.Hostname()
	}
	if v.Refuse == nil {
		// A repo of another source than the configuration (a test's) has the
		// default policy, as a resolved one would.
		v.Refuse = []string{config.HFClassPickle, config.HFClassRemoteCode}
	}
	for _, c := range v.Refuse {
		v.Patterns = append(v.Patterns, classPatterns(c)...)
	}
	slices.Sort(v.Patterns)
	for _, p := range v.Patterns {
		v.Exclude = append(v.Exclude, caseless(p))
	}
	for _, a := range d.Repo.Allow {
		v.Allow = append(v.Allow, allowLine{Repo: a.Repo, Classes: strings.Join(a.Classes, ", "), Reason: a.Reason})
	}
	v.EgressSeen = egressSeen
	return v, nil
}

// egressSeen are the hosts besides egressHosts that the AI spec's probe saw
// the Hub redirect files to on 2026-09-28. The client matrix and the live
// row met only egressHosts; an egress firewall built from the guide lists
// these too, or the fills of the files served there fail (the review of
// Plan U, U-M9).
var egressSeen = []string{"cas-bridge.xethub.hf.co", "cdn-lfs.hf.co", "cdn-lfs-us-1.hf.co"}

// caseless is a file pattern that matches every case of its letters, as
// fnmatch reads it: "*.bin" is "*.[bB][iI][nN]". The mirror refuses a class
// whatever the case of the file name (classOf), and huggingface_hub matches
// ignore_patterns and --exclude with fnmatch, which is case-sensitive on
// Linux: a plain "*.bin" would let MODEL.BIN through to a refusal that
// stops the download (the review of Plan U, U-M9).
func caseless(pattern string) string {
	var b strings.Builder
	for _, r := range pattern {
		lo, up := unicode.ToLower(r), unicode.ToUpper(r)
		if lo == up {
			b.WriteRune(r)
			continue
		}
		b.WriteString("[" + string(lo) + string(up) + "]")
	}
	return b.String()
}
