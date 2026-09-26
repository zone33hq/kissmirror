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

// tokensSnippets are the Tokens guide's snippets, in the order shown.
var tokensSnippets = []struct{ id, title, lang string }{
	{"tokens.pattern", "The token pattern, for a secret scanner", "text"},
	{"gitleaks.toml", "A gitleaks rule", "toml"},
	{"prometheus.token", "Prometheus: the token file", "bash"},
	{"prometheus.yml", "Prometheus: the scrape", "yaml"},
	{"mcp.claude", "An MCP client: Claude Code", "bash"},
}

// tokensView is what the Tokens guide's template sees.
type tokensView struct {
	Host     string // scheme://host[:port]
	HostPort string // host[:port]
	Scheme   string // http or https
	Token    string // the secret, or the placeholder
	Pattern  string
}

// TokensGuide is the guide every token needs, whatever the repo (auth spec
// §11): the pattern for secret scanners, which token CI should use, and the
// two clients of the instance itself that take one, Prometheus and an MCP
// client. d.Repo is not read.
func TokensGuide(d Data) (Guide, error) {
	host := strings.TrimSuffix(d.Host, "/")
	scheme, hostPort, ok := strings.Cut(host, "://")
	if !ok {
		scheme, hostPort = "https", host
	}
	v := tokensView{Host: host, HostPort: hostPort, Scheme: scheme, Token: d.Secret(), Pattern: TokenPattern}
	g := Guide{Env: "tokens", Title: "Tokens"}
	block := func(name string) (string, error) {
		var b strings.Builder
		if err := tokensTemplate.ExecuteTemplate(&b, name, v); err != nil {
			return "", fmt.Errorf("guides: tokens: %s: %w", name, err)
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
	for _, s := range tokensSnippets {
		body, err := block("snippet:" + s.id)
		if err != nil {
			return Guide{}, err
		}
		g.Snippets = append(g.Snippets, Snippet{ID: s.id, Title: s.title, Lang: s.lang, Body: body})
	}
	return g, nil
}
