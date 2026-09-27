package guides

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/auth"
)

// The placeholder stands where the secret goes until there is one: the
// token creation page renders the snippets with the secret itself.
func TestSecretIsTheTokenOrThePlaceholder(t *testing.T) {
	if got := (Data{}).Secret(); got != Placeholder || Placeholder != "<TOKEN>" {
		t.Errorf("no token: %q", got)
	}
	if got := (Data{Token: "km_ci_x"}).Secret(); got != "km_ci_x" {
		t.Errorf("a token: %q", got)
	}
}

// The pattern the guides give secret scanners matches every token this
// build makes, with the owner and the secret as auth writes them, and
// nothing that merely starts like one.
func TestTokenPatternMatchesTheTokens(t *testing.T) {
	re := regexp.MustCompile(`^` + TokenPattern + `$`)
	for _, owner := range []string{"ci", "agent-ops", "a.b_c-d", strings.Repeat("x", 63)} {
		for range 50 {
			secret, _, _, err := auth.NewToken(owner)
			if err != nil {
				t.Fatal(err)
			}
			if !re.MatchString(secret) {
				t.Fatalf("the pattern misses %s", secret)
			}
		}
	}
	for _, s := range []string{"km_ci_short", "km__" + strings.Repeat("A", 43), "KM_ci_" + strings.Repeat("A", 43)} {
		if re.MatchString(s) {
			t.Errorf("the pattern matches %q", s)
		}
	}
}

// The Tokens guide (auth spec §11): the scanner pattern, the Prometheus
// scrape with credentials_file and the MCP client line, rendered for this
// instance, with the placeholder or the secret exactly where it goes.
func TestTokensGuide(t *testing.T) {
	anon, err := TokensGuide(Data{Host: "https://mirror.example:8443"})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, s := range anon.Snippets {
		if s.Title == "" || s.Lang == "" || s.Body == "" {
			t.Errorf("incomplete snippet %+v", s)
		}
		ids[s.ID] = s.Body
	}
	for _, id := range []string{"tokens.pattern", "gitleaks.toml", "prometheus.token", "prometheus.yml", "mcp.claude"} {
		if _, ok := ids[id]; !ok {
			t.Errorf("no snippet %s", id)
		}
	}
	if !strings.Contains(ids["tokens.pattern"], TokenPattern) || !strings.Contains(ids["gitleaks.toml"], TokenPattern) {
		t.Error("the pattern is not given")
	}
	if !strings.Contains(ids["mcp.claude"], "claude mcp add --transport http kissmirror https://mirror.example:8443/_mcp") ||
		!strings.Contains(ids["mcp.claude"], `--header "Authorization: Bearer ${KISSMIRROR_TOKEN:-<TOKEN>}"`) {
		t.Errorf("mcp.claude:\n%s", ids["mcp.claude"])
	}
	for _, want := range []string{"metrics_path: /_metrics", "credentials_file: /etc/prometheus/kissmirror-token", `"mirror.example:8443"`, "scheme: https"} {
		if !strings.Contains(ids["prometheus.yml"], want) {
			t.Errorf("prometheus.yml lacks %q:\n%s", want, ids["prometheus.yml"])
		}
	}
	text := anon.Purpose + strings.Join(anon.Pitfalls, "\n")
	for _, want := range []string{"service account", "one token per pipeline", "never a person's token", "index-url"} {
		if !strings.Contains(text, want) {
			t.Errorf("the guide does not say %q", want)
		}
	}

	const secret = "km_agent-ops_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	with, err := TokensGuide(Data{Host: "http://mirror.example:8080", Token: secret})
	if err != nil {
		t.Fatal(err)
	}
	// The secret goes where the placeholder was, and only into the two
	// commands a person runs: never into prometheus.yml, which is a file
	// that may be committed.
	for _, s := range with.Snippets {
		want := map[string]int{"prometheus.token": 1, "mcp.claude": 1}[s.ID]
		if got := strings.Count(s.Body, secret); got != want {
			t.Errorf("%s holds the secret %d times, want %d:\n%s", s.ID, got, want, s.Body)
		}
		if strings.Contains(s.Body, Placeholder) {
			t.Errorf("%s still has the placeholder", s.ID)
		}
	}
}

func TestTokensPage(t *testing.T) {
	h, _ := testRig(t)
	w := get(t, h, Path+"tokens")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	body := w.Body.String()
	// The last one is the pitfall of a client that still sends its Nexus
	// password (auth spec §6.1 as amended, final review).
	for _, want := range []string{"http://example.com/_mcp", "credentials_file", "&lt;TOKEN&gt;", "is served as anonymous while anonymous reads the repo",
		// The token scope and what /_metrics needs once a repo is hosted
		// (hosted spec §7.2, Plan P ruling R23).
		"--repos tools", "a token made with --repos never opens /_metrics"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if !strings.Contains(get(t, h, Path).Body.String(), `href="/_guides/tokens"`) {
		t.Error("the index does not link the Tokens guide")
	}
	g, err := TokensGuide(Data{Host: "http://example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(Text(g), "[mcp.claude]") {
		t.Errorf("the text form:\n%s", Text(g))
	}
}
