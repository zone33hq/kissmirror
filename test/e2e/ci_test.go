//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// A CI snippet is not run by its own CI system here. Spec §11.7 says what to
// do instead: check the surrounding syntax with a parser, then run the
// snippet's own variables and commands in the image the snippet names. A
// typo in the YAML, a variable spelled wrong or a command that does not
// install are all caught; only the CI system's own scheduling is not.
//
// A snippet with a token reads it from the CI system's secret store (auth
// spec §11): a masked variable of GitLab, `secrets.` of GitHub Actions,
// credentials() of Jenkins. The harness is that store, for the names the
// row declares (CI.Secrets), and expands them where the CI system would;
// a name the snippet reads and the store does not hold fails the row.

// ciSnippet is what a CI snippet says to do.
type ciSnippet struct {
	Env      map[string]string
	Commands []string
	Image    string
}

func parseCI(t *testing.T, ci CI, token, body string) ciSnippet {
	t.Helper()
	store := map[string]string{}
	for _, name := range ci.Secrets {
		store[name] = token
	}
	switch ci.Flavour {
	case "gitlab":
		return parseGitLab(t, body, store)
	case "github":
		return parseGitHub(t, body, store)
	case "jenkins":
		return parseJenkins(t, body, store)
	}
	t.Fatalf("unknown CI flavour %q", ci.Flavour)
	return ciSnippet{}
}

// indexURL is the index the snippet points pip at: its PIP_INDEX_URL, or
// the one an sh step sets for its own command, with the variables expanded
// as that step's shell expands them.
func (c ciSnippet) indexURL() string {
	if u, ok := c.Env["PIP_INDEX_URL"]; ok {
		return u
	}
	for _, cmd := range c.Commands {
		if m := inlineIndex.FindStringSubmatch(cmd); m != nil {
			return os.Expand(m[1], func(name string) string { return c.Env[name] })
		}
	}
	return ""
}

var inlineIndex = regexp.MustCompile(`PIP_INDEX_URL="([^"]*)"`)

// redact hides a token in what a failure prints.
func redact(s, token string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "<TOKEN>")
}

// expandGitLab is GitLab's expansion of a variable's value: $NAME and
// ${NAME} of a variable it holds, the masked ones included.
func expandGitLab(t *testing.T, value string, store map[string]string) string {
	t.Helper()
	return os.Expand(value, func(name string) string {
		v, ok := store[name]
		if !ok {
			t.Errorf("the snippet reads $%s, which the CI system does not hold", name)
		}
		return v
	})
}

func parseGitLab(t *testing.T, body string, store map[string]string) ciSnippet {
	t.Helper()
	var doc map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("the .gitlab-ci.yml snippet is not YAML: %v", err)
	}
	out := ciSnippet{Env: map[string]string{}}
	if n, ok := doc["variables"]; ok {
		if err := n.Decode(&out.Env); err != nil {
			t.Fatalf("variables: %v", err)
		}
	}
	for k, v := range out.Env {
		out.Env[k] = expandGitLab(t, v, store)
	}
	// A masked CI/CD variable is in the job's environment too.
	for name, v := range store {
		out.Env[name] = v
	}
	for name, n := range doc {
		if name == "variables" {
			continue
		}
		var job struct {
			Image  string   `yaml:"image"`
			Script []string `yaml:"script"`
		}
		if err := n.Decode(&job); err != nil || len(job.Script) == 0 {
			continue
		}
		out.Image, out.Commands = job.Image, job.Script
		break
	}
	if len(out.Commands) == 0 {
		t.Fatalf("the snippet declares no job with a script:\n%s", body)
	}
	return out
}

// githubSecret is a reference to a secret of GitHub Actions.
var githubSecret = regexp.MustCompile(`\$\{\{\s*secrets\.([A-Za-z0-9_]+)\s*\}\}`)

// expandGitHub replaces ${{ secrets.NAME }} as the runner does before the
// step starts.
func expandGitHub(t *testing.T, s string, store map[string]string) string {
	t.Helper()
	return githubSecret.ReplaceAllStringFunc(s, func(ref string) string {
		name := githubSecret.FindStringSubmatch(ref)[1]
		v, ok := store[name]
		if !ok {
			t.Errorf("the workflow reads secrets.%s, which the repository does not hold", name)
		}
		return v
	})
}

func parseGitHub(t *testing.T, body string, store map[string]string) ciSnippet {
	t.Helper()
	var doc struct {
		Name string `yaml:"name"`
		Jobs map[string]struct {
			// runs-on is a label or a list of labels; both are valid.
			RunsOn yaml.Node         `yaml:"runs-on"`
			Env    map[string]string `yaml:"env"`
			Steps  []struct {
				Uses string            `yaml:"uses"`
				Run  string            `yaml:"run"`
				With map[string]string `yaml:"with"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("the workflow snippet is not YAML: %v", err)
	}
	if len(doc.Jobs) == 0 {
		t.Fatalf("the workflow declares no job:\n%s", body)
	}
	out := ciSnippet{Env: map[string]string{}}
	uses := 0
	for _, job := range doc.Jobs {
		for k, v := range job.Env {
			out.Env[k] = expandGitHub(t, v, store)
		}
		if job.RunsOn.IsZero() {
			t.Errorf("a job has no runs-on")
		}
		for _, s := range job.Steps {
			switch {
			case s.Run != "":
				out.Commands = append(out.Commands, expandGitHub(t, strings.TrimSpace(s.Run), store))
			case s.Uses != "":
				uses++
				if strings.HasPrefix(s.Uses, "actions/setup-python") && s.With["python-version"] == "" {
					t.Errorf("setup-python without a python-version")
				}
			}
		}
	}
	if uses == 0 {
		t.Errorf("the workflow uses no action, which no real workflow does")
	}
	if len(out.Commands) == 0 {
		t.Fatalf("the workflow runs no command:\n%s", body)
	}
	return out
}

var (
	jenkinsImage = regexp.MustCompile(`image\s+'([^']+)'`)
	jenkinsSh    = regexp.MustCompile(`sh\s+'([^']+)'`)
	jenkinsEnv   = regexp.MustCompile(`(?m)^\s*([A-Z][A-Z0-9_]*)\s*=\s*'([^']*)'\s*$`)
	// jenkinsCredential is NAME = credentials('id') in the environment
	// block: a Secret text credential, bound to the variable.
	jenkinsCredential = regexp.MustCompile(`(?m)^\s*([A-Z][A-Z0-9_]*)\s*=\s*credentials\('([^']*)'\)\s*$`)
)

func parseJenkins(t *testing.T, body string, store map[string]string) ciSnippet {
	t.Helper()
	if err := balanced(body); err != nil {
		t.Fatalf("the pipeline snippet does not parse: %v", err)
	}
	for _, want := range []string{"pipeline {", "agent", "environment", "stages", "steps"} {
		if !strings.Contains(body, want) {
			t.Errorf("the pipeline has no %q block", want)
		}
	}
	out := ciSnippet{Env: map[string]string{}}
	if m := jenkinsImage.FindStringSubmatch(body); m != nil {
		out.Image = m[1]
	}
	// The environment block is the one place a bare NAME = 'value' appears at
	// the start of a line, so the pairs can be read without a Groovy parser.
	start := strings.Index(body, "environment")
	if start < 0 {
		t.Fatalf("no environment block:\n%s", body)
	}
	end := strings.Index(body[start:], "}")
	if end < 0 {
		t.Fatalf("the environment block is not closed:\n%s", body)
	}
	for _, m := range jenkinsEnv.FindAllStringSubmatch(body[start:start+end], -1) {
		out.Env[m[1]] = m[2]
	}
	for _, m := range jenkinsCredential.FindAllStringSubmatch(body[start:start+end], -1) {
		v, ok := store[m[2]]
		if !ok {
			t.Errorf("the pipeline binds credential %q, which Jenkins does not hold", m[2])
		}
		out.Env[m[1]] = v
	}
	for _, m := range jenkinsSh.FindAllStringSubmatch(body, -1) {
		out.Commands = append(out.Commands, m[1])
	}
	if len(out.Commands) == 0 {
		t.Fatalf("the pipeline runs no sh step:\n%s", body)
	}
	return out
}

// balanced is the syntax check a Groovy pipeline gets: braces that match,
// ignoring what is inside single quotes.
func balanced(body string) error {
	depth, quoted := 0, false
	for i := 0; i < len(body); i++ {
		switch body[i] {
		case '\'':
			quoted = !quoted
		case '{':
			if !quoted {
				depth++
			}
		case '}':
			if !quoted {
				depth--
				if depth < 0 {
					return fmt.Errorf("a } closes nothing at byte %d", i)
				}
			}
		}
	}
	if quoted {
		return fmt.Errorf("an unterminated string")
	}
	if depth != 0 {
		return fmt.Errorf("%d unclosed {", depth)
	}
	return nil
}

// ciScript turns a parsed CI snippet into the shell the row runs: the
// snippet's own variables, then its own commands, in order.
func ciScript(c ciSnippet) string {
	var b strings.Builder
	keys := make([]string, 0, len(c.Env))
	for k := range c.Env {
		keys = append(keys, k)
	}
	// Sorted, so that the script a failure prints is the same every time.
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	for _, k := range keys {
		fmt.Fprintf(&b, "export %s='%s'\n", k, strings.ReplaceAll(c.Env[k], "'", `'"'"'`))
	}
	for _, cmd := range c.Commands {
		b.WriteString(cmd + "\n")
	}
	return b.String()
}
