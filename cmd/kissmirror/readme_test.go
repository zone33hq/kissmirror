package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The README is the front page: every `kissmirror <command>` it names must
// exist, and the client snippet it shows must be what `client-config` prints
// today, so that the page cannot drift from the binary it describes.
func readme(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatalf("the README is missing: %v", err)
	}
	return string(b)
}

func TestReadmeNamesOnlyRealCommands(t *testing.T) {
	// A command name after `kissmirror `, inside or outside a code span;
	// `serve --data` names serve, `kissmirror:` in prose names nothing.
	re := regexp.MustCompile(`kissmirror ([a-z][a-z-]*)\b`)
	seen := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(readme(t), -1) {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		if _, ok := commands[name]; !ok {
			t.Errorf("the README names `kissmirror %s`, which is not a command", name)
		}
	}
	if len(seen) < 4 {
		t.Errorf("the README names %d commands; the quickstart alone needs init, serve, client-config and presets", len(seen))
	}
}

func TestReadmeSnippetIsClientConfigOutput(t *testing.T) {
	// The first ```ini block of the README is pip's configuration, as
	// `kissmirror client-config pypi --env pip` prints it for that host.
	text := readme(t)
	start := strings.Index(text, "```ini\n")
	if start < 0 {
		t.Fatal("the README has no ```ini block")
	}
	body := text[start+len("```ini\n"):]
	end := strings.Index(body, "```")
	if end < 0 {
		t.Fatal("the README's ```ini block is not closed")
	}
	snippet := body[:end]

	code, out, errs := runCLI("client-config", "pypi", "--env", "pip", "--host", "http://mirror.example:8080")
	if code != 0 {
		t.Fatalf("client-config: code %d, stderr %q", code, errs)
	}
	if !strings.Contains(out, snippet) {
		t.Errorf("the README's pip snippet is not what client-config prints:\n--- README:\n%s\n--- client-config:\n%s", snippet, out)
	}
}
