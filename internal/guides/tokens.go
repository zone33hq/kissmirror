package guides

import (
	_ "embed"
	"fmt"
	"strings"
	"text/template"
)

// Placeholder is what a "with a token" snippet shows where the secret goes
// (auth spec §11): /_guides/, `kissmirror client-config` and the MCP guide
// tool render it, and the token creation page renders the secret instead.
const Placeholder = "<TOKEN>"

// TokenPattern matches a KissMirror token, for secret scanners (auth spec
// §4.3): the km_ prefix, the owner's name, and the 43 characters of the
// secret in base64url. The prefix is what lets gitleaks, trufflehog, GitHub
// and GitLab recognise a leaked token and name its owner.
const TokenPattern = `km_[a-z0-9._-]{1,63}_[A-Za-z0-9_-]{43}`

// Secret is the token a "with a token" snippet carries: Data.Token, or the
// placeholder while there is none.
func (d Data) Secret() string {
	if d.Token == "" {
		return Placeholder
	}
	return d.Token
}

// TokensPath is the Tokens guide's page, beside the repos' guides.
const TokensPath = Path + "tokens"

//go:embed tokens.tmpl
var tokensTmpl string

// tokensTemplate is the Tokens guide: text, like the formats' guides, since
// what it renders is a file or a command that is copied as it stands.
var tokensTemplate = template.Must(template.New("tokens").Parse(tokensTmpl))

// pageSnippet declares one snippet of an instance guide page (the Tokens
// and Hosted guides): its template block is "snippet:<id>".
type pageSnippet struct{ id, title, lang string }

// tokensSnippets are the Tokens guide's snippets, in the order shown.
var tokensSnippets = []pageSnippet{
	{"tokens.pattern", "The token pattern, for a secret scanner", "text"},
	{"gitleaks.toml", "A gitleaks rule", "toml"},
	{"prometheus.token", "Prometheus: the token file", "bash"},
	{"prometheus.yml", "Prometheus: the scrape", "yaml"},
	{"mcp.claude", "An MCP client: Claude Code", "bash"},
}

// pageView is what an instance guide page's template sees.
type pageView struct {
	Host     string // scheme://host[:port]
	HostPort string // host[:port]
	Scheme   string // http or https
	Token    string // the secret, or the placeholder
	Pattern  string
}

func pageViewFor(d Data) pageView {
	host := strings.TrimSuffix(d.Host, "/")
	scheme, hostPort, ok := strings.Cut(host, "://")
	if !ok {
		scheme, hostPort = "https", host
	}
	return pageView{Host: host, HostPort: hostPort, Scheme: scheme, Token: d.Secret(), Pattern: TokenPattern}
}

// TokensGuide is the guide every token needs, whatever the repo (auth spec
// §11): the pattern for secret scanners, which token CI should use, and the
// two clients of the instance itself that take one, Prometheus and an MCP
// client. d.Repo is not read.
func TokensGuide(d Data) (Guide, error) {
	return pageGuide(tokensTemplate, "tokens", "Tokens", tokensSnippets, pageViewFor(d))
}

// pageGuide renders an instance guide page from its template's blocks:
// "purpose", "check", "pitfalls" (one per line) and "snippet:<id>" for each
// snippet.
func pageGuide(t *template.Template, env, title string, snippets []pageSnippet, v pageView) (Guide, error) {
	g := Guide{Env: env, Title: title}
	block := func(name string) (string, error) {
		var b strings.Builder
		if err := t.ExecuteTemplate(&b, name, v); err != nil {
			return "", fmt.Errorf("guides: %s: %s: %w", env, name, err)
		}
		return strings.Trim(b.String(), "\n"), nil
	}
	var err error
	if g.Purpose, err = block("purpose"); err != nil {
		return Guide{}, err
	}
	if g.Check, err = block("check"); err != nil {
		return Guide{}, err
	}
	pitfalls, err := block("pitfalls")
	if err != nil {
		return Guide{}, err
	}
	for _, line := range strings.Split(pitfalls, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			g.Pitfalls = append(g.Pitfalls, line)
		}
	}
	for _, s := range snippets {
		body, err := block("snippet:" + s.id)
		if err != nil {
			return Guide{}, err
		}
		g.Snippets = append(g.Snippets, Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return g, nil
}
