package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// An oci repo with an upstream at registry.ollama.ai starts, with one
// warning line for all such repos (AI spec §14.5): the registry side would
// answer, but `ollama pull` fails through the mirror, which the operator
// learns at start rather than from a user's failed pull. The host is
// matched whatever its case and port; another host, or another format,
// says nothing.
func TestWarnOllamaUpstream(t *testing.T) {
	oci := func(name string, urls ...string) *config.Repo {
		r := &config.Repo{Name: name, Format: config.FormatOCI}
		for _, u := range urls {
			r.Upstreams = append(r.Upstreams, &config.Upstream{Name: u, URL: u})
		}
		return r
	}
	raw := &config.Repo{Name: "files", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "o", URL: "https://registry.ollama.ai/"}}}
	for _, tc := range []struct {
		name  string
		repos []*config.Repo
		want  string // the repos the one line names, "" for no line
	}{
		{"the registry", []*config.Repo{oci("ollama", "https://registry.ollama.ai/")}, "ollama"},
		{"its case and a port", []*config.Repo{oci("models", "https://Registry.Ollama.AI:443/v2/")}, "models"},
		{"behind another upstream", []*config.Repo{oci("mixed", "https://registry-1.docker.io/", "https://registry.ollama.ai/")}, "mixed"},
		{"two repos, one line", []*config.Repo{oci("a", "https://registry.ollama.ai/"), oci("docker", "https://registry-1.docker.io/"), oci("b", "https://registry.ollama.ai/")}, "a,b"},
		{"another host", []*config.Repo{oci("docker", "https://registry-1.docker.io/", "https://registry.ollama.ai.example/")}, ""},
		{"another format", []*config.Repo{raw}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logged syncBuffer
			warnOllamaUpstream(&config.Config{Repos: tc.repos}, slog.New(slog.NewJSONHandler(&logged, nil)))
			text := strings.TrimSpace(logged.String())
			if tc.want == "" {
				if text != "" {
					t.Fatalf("warned: %s", text)
				}
				return
			}
			if lines := strings.Split(text, "\n"); len(lines) != 1 {
				t.Fatalf("%d lines: %s", len(lines), text)
			}
			repos := `"repos":["` + strings.ReplaceAll(tc.want, ",", `","`) + `"]`
			for _, want := range []string{`"level":"WARN"`, strings.ReplaceAll(ollamaPullWarning, `"`, `\"`), repos} {
				if !strings.Contains(text, want) {
					t.Errorf("the line lacks %s: %s", want, text)
				}
			}
		})
	}
	for _, want := range []string{"`ollama pull`", "not supported yet", "registry.ollama.ai", "Use a model with Ollama"} {
		if !strings.Contains(ollamaPullWarning, want) {
			t.Errorf("the warning lacks %q: %s", want, ollamaPullWarning)
		}
	}
}
