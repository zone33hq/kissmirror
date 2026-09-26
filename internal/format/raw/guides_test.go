package raw

import (
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantSnippets is the fixed vocabulary of the raw guides: the client matrix
// runs every identifier, so one that disappears breaks the matrix.
var wantSnippets = map[string][]string{
	"curl":       {"curl", "curl.token"},
	"wget":       {"wget", "wget.token"},
	"dockerfile": {"dockerfile.download", "dockerfile.download.token"},
}

// tokenSecrets is how many times each "with a token" snippet holds the
// secret (auth spec §11): once in a command a person runs, never in a
// Dockerfile, which takes it as a BuildKit secret.
var tokenSecrets = map[string]int{"curl.token": 1, "wget.token": 1}

func testData(insecure, pinned bool) guides.Data {
	host := "https://mirror.example"
	if insecure {
		host = "http://mirror.example:8080"
	}
	repo := &config.Repo{Name: "tools", Format: config.FormatRaw, Upstreams: []*config.Upstream{{Name: "up", URL: "https://up.example/"}}}
	if pinned {
		repo.Upstreams[0].Names = []string{"internal/*"}
	}
	return guides.Data{Host: host, Repo: repo, Insecure: insecure, Pinned: pinned}
}

func TestEveryGuideRenders(t *testing.T) {
	d := testData(false, false)
	seen := map[string]bool{}
	for _, tmpl := range Templates() {
		seen[tmpl.Env()] = true
		if tmpl.Title() == "" {
			t.Errorf("%s: no title", tmpl.Env())
		}
		g, err := tmpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tmpl.Env(), err)
		}
		if g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
			t.Errorf("%s: purpose %q, check %q, %d pitfalls", tmpl.Env(), g.Purpose, g.Check, len(g.Pitfalls))
		}
		var ids []string
		for _, s := range g.Snippets {
			ids = append(ids, s.ID)
			if s.Body == "" || s.Title == "" || s.Lang == "" {
				t.Errorf("%s/%s: %+v", tmpl.Env(), s.ID, s)
			}
			if !strings.Contains(s.Body, d.Host) {
				t.Errorf("%s/%s does not name the instance:\n%s", tmpl.Env(), s.ID, s.Body)
			}
			if !strings.Contains(s.Body, d.Repo.Name) {
				t.Errorf("%s/%s does not name the repo:\n%s", tmpl.Env(), s.ID, s.Body)
			}
		}
		want := wantSnippets[tmpl.Env()]
		if want == nil {
			t.Errorf("unexpected environment %q", tmpl.Env())
		} else if strings.Join(ids, ",") != strings.Join(want, ",") {
			t.Errorf("%s: snippets %v, want %v", tmpl.Env(), ids, want)
		}
	}
	for env := range wantSnippets {
		if !seen[env] {
			t.Errorf("no guide for %q", env)
		}
	}
}

// A template that names a field that does not exist renders "<no value>"
// instead of failing, so every rendering is checked for it.
func TestNoTemplateLeavesAHole(t *testing.T) {
	for _, insecure := range []bool{false, true} {
		for _, pinned := range []bool{false, true} {
			d := testData(insecure, pinned)
			for _, tmpl := range Templates() {
				g, err := tmpl.Render(d)
				if err != nil {
					t.Fatalf("%s: %v", tmpl.Env(), err)
				}
				text := g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n")
				for _, s := range g.Snippets {
					text += "\n" + s.Body
				}
				if strings.Contains(text, "<no value>") {
					t.Errorf("%s (insecure=%v pinned=%v) has a hole:\n%s", tmpl.Env(), insecure, pinned, text)
				}
			}
		}
	}
}

// The variants of §11.7: plain HTTP and pinned upstreams add their own
// pitfalls, and nothing else changes.
func TestVariantsAddPitfalls(t *testing.T) {
	plain, err := Templates()[0].Render(testData(false, false))
	if err != nil {
		t.Fatal(err)
	}
	insecure, err := Templates()[0].Render(testData(true, false))
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := Templates()[0].Render(testData(false, true))
	if err != nil {
		t.Fatal(err)
	}
	if len(insecure.Pitfalls) != len(plain.Pitfalls)+1 {
		t.Errorf("plain HTTP adds one pitfall: %d -> %d", len(plain.Pitfalls), len(insecure.Pitfalls))
	}
	if len(pinned.Pitfalls) != len(plain.Pitfalls)+1 {
		t.Errorf("pinned upstreams add one pitfall: %d -> %d", len(plain.Pitfalls), len(pinned.Pitfalls))
	}
	if !strings.Contains(strings.Join(insecure.Pitfalls, "\n"), "plain HTTP") {
		t.Errorf("the plain-HTTP pitfall is missing: %v", insecure.Pitfalls)
	}
}

// Every guide states the documented limits of §8.5 and the two answers a
// user is most likely to be surprised by.
func TestGuidesDocumentTheLimits(t *testing.T) {
	for _, tmpl := range Templates() {
		g, err := tmpl.Render(testData(false, false))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.Join(g.Pitfalls, "\n")
		for _, want := range []string{"query string", `ends in "/"`, "401", "Content-Encoding"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s: the pitfalls do not mention %q:\n%s", tmpl.Env(), want, text)
			}
		}
	}
}

// The registry is what the server and the client matrix go through.
func TestRegistryServesEverySnippet(t *testing.T) {
	reg := guides.New()
	for _, tmpl := range Templates() {
		reg.Add(config.FormatRaw, tmpl)
	}
	d := testData(false, false)
	for env, ids := range wantSnippets {
		for _, id := range ids {
			s, err := reg.Snippet(env, id, d)
			if err != nil {
				t.Fatalf("%s/%s: %v", env, id, err)
			}
			if !strings.Contains(s.Body, d.Host) {
				t.Errorf("%s/%s: %q", env, id, s.Body)
			}
		}
	}
	if _, err := reg.Snippet("curl", "nope", d); err == nil {
		t.Error("an unknown identifier must be an error")
	}
	if got := len(reg.Envs(config.FormatRaw)); got != len(wantSnippets) {
		t.Errorf("%d environments, want %d", got, len(wantSnippets))
	}
}

// A "# syntax=" line makes docker build fetch a frontend image from Docker
// Hub before it reads the file, which is exactly what an offline host cannot
// do — and nothing in this snippet needs one.
func TestDockerfileSnippetNeedsNoExternalFrontend(t *testing.T) {
	for _, tmpl := range Templates() {
		g, err := tmpl.Render(testData(false, false))
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range g.Snippets {
			if strings.Contains(s.Body, "# syntax=") {
				t.Errorf("%s/%s asks for an external frontend:\n%s", tmpl.Env(), s.ID, s.Body)
			}
		}
	}
}

const secret = "km_ci-build_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// Every snippet renders with and without a token, the secret or the
// placeholder exactly where tokenSecrets says; the token travels in a
// header, never in the URL, which logs print; the Dockerfile mounts it as a
// secret and never makes it a build argument.
func TestTokenVariants(t *testing.T) {
	for _, insecure := range []bool{false, true} {
		anon := testData(insecure, false)
		with := anon
		with.Token = secret
		for _, tmpl := range Templates() {
			a, err := tmpl.Render(anon)
			if err != nil {
				t.Fatal(err)
			}
			w, err := tmpl.Render(with)
			if err != nil {
				t.Fatal(err)
			}
			for i, s := range w.Snippets {
				want := tokenSecrets[s.ID]
				if got := strings.Count(s.Body, secret); got != want {
					t.Errorf("%s holds the secret %d times, want %d:\n%s", s.ID, got, want, s.Body)
				}
				if strings.ReplaceAll(s.Body, secret, guides.Placeholder) != a.Snippets[i].Body {
					t.Errorf("%s differs by more than the secret", s.ID)
				}
				token := strings.HasSuffix(s.ID, ".token")
				if named := strings.Contains(s.Body, "KISSMIRROR_TOKEN") || strings.Contains(s.Body, "type=secret"); named != token {
					t.Errorf("%s carries a token: %v, is a token variant: %v", s.ID, named, token)
				}
				if strings.Contains(s.Body, "token:"+secret+"@") || strings.Contains(s.Body, "?token=") {
					t.Errorf("%s puts the token in a URL", s.ID)
				}
			}
		}
	}
	all := map[string]string{}
	for _, tmpl := range Templates() {
		g, _ := tmpl.Render(testData(false, false))
		for _, s := range g.Snippets {
			all[s.ID] = s.Body
		}
	}
	for id, want := range map[string]string{
		"curl.token":                `-u "token:$KISSMIRROR_TOKEN"`,
		"wget.token":                `--header "Authorization: Bearer $KISSMIRROR_TOKEN"`,
		"dockerfile.download.token": "RUN --mount=type=secret,id=kissmirror_token",
	} {
		if !strings.Contains(all[id], want) {
			t.Errorf("%s lacks %q:\n%s", id, want, all[id])
		}
	}
	if strings.Contains(all["dockerfile.download.token"], "ARG KISSMIRROR_TOKEN") {
		t.Error("the Dockerfile takes the token as a build argument")
	}
}
