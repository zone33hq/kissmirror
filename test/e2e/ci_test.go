//go:build e2e

package e2e

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A CI snippet is not run by its own CI system here. Spec §11.7 says what to
// do instead: check the surrounding syntax with a parser, then run the
// snippet's own variables and commands in the image the snippet names. A
// typo in the YAML, a variable spelled wrong or a command that does not
// install are all caught; only the CI system's own scheduling is not.

// ciSnippet is what a CI snippet says to do.
type ciSnippet struct {
	Env      map[string]string
	Commands []string
	Image    string
}

func parseCI(t *testing.T, flavour, body string) ciSnippet {
	t.Helper()
	switch flavour {
	case "gitlab":
		return parseGitLab(t, body)
	case "github":
		return parseGitHub(t, body)
	case "jenkins":
		return parseJenkins(t, body)
	}
	t.Fatalf("unknown CI flavour %q", flavour)
	return ciSnippet{}
}

func parseGitLab(t *testing.T, body string) ciSnippet {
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

func parseGitHub(t *testing.T, body string) ciSnippet {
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
			out.Env[k] = v
		}
		if job.RunsOn.IsZero() {
			t.Errorf("a job has no runs-on")
		}
		for _, s := range job.Steps {
			switch {
			case s.Run != "":
				out.Commands = append(out.Commands, strings.TrimSpace(s.Run))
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
)

func parseJenkins(t *testing.T, body string) ciSnippet {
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
