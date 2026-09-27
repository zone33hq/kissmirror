package raw

import (
	"errors"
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
	"upload":     {"upload.token", "delete.token"},
}

// tokenSecrets is how many times each "with a token" snippet holds the
// secret (auth spec §11): once in a command a person runs, never in a
// Dockerfile, which takes it as a BuildKit secret.
var tokenSecrets = map[string]int{"curl.token": 1, "wget.token": 1, "upload.token": 1, "delete.token": 1}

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
		if _, hosted := tmpl.(guides.RepoScoped); hosted {
			continue // the limits are a proxy repo's; hostedGuideRules has the upload guide's
		}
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
	for env, ids := range wantSnippets {
		d := testData(false, false)
		if env == "upload" {
			d = hostedData(config.Size(0), false, false)
		}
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
	if _, err := reg.Snippet("curl", "nope", testData(false, false)); err == nil {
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

// hostedData is a hosted raw repo's guide data: tools with max_upload,
// overwrite and read_only as given.
func hostedData(max config.Size, overwrite, readOnly bool) guides.Data {
	repo := &config.Repo{Name: "tools", Format: config.FormatRaw, Type: config.TypeHosted,
		MaxUpload: max, Overwrite: overwrite, ReadOnly: readOnly}
	return guides.DataForHost("https://mirror.example", repo, "")
}

// The upload guide is a hosted repo's (Plan P ruling R18): a proxy repo
// has the three download guides, a hosted one those and the upload guide,
// and the registry refuses to render it for a proxy repo.
func TestTheUploadGuideIsForHostedReposOnly(t *testing.T) {
	reg := guides.New()
	for _, tmpl := range Templates() {
		reg.Add(config.FormatRaw, tmpl)
	}
	if got := strings.Join(reg.RepoEnvs(testData(false, false).Repo), ","); got != "curl,wget,dockerfile" {
		t.Errorf("a proxy repo's guides: %s", got)
	}
	if got := strings.Join(reg.RepoEnvs(hostedData(0, false, false).Repo), ","); got != "curl,wget,dockerfile,upload" {
		t.Errorf("a hosted repo's guides: %s", got)
	}
	if _, err := reg.Snippet("upload", "upload.token", testData(false, false)); !errors.Is(err, guides.ErrNotForRepo) {
		t.Errorf("the upload guide of a proxy repo: %v", err)
	}
}

// The upload guide says what the repo's configuration makes of a second
// upload and of a delete (hosted spec §8.1, §9.3): 409 and a tombstone that
// blocks the path, or a replacement and a tombstone that does not; read_only
// and max_upload when they are set.
func TestHostedGuideRules(t *testing.T) {
	render := func(d guides.Data) (text string, snips map[string]string) {
		t.Helper()
		reg := guides.New()
		for _, tmpl := range Templates() {
			reg.Add(config.FormatRaw, tmpl)
		}
		g, err := reg.Render(config.FormatRaw, "upload", d)
		if err != nil {
			t.Fatal(err)
		}
		snips = map[string]string{}
		for _, s := range g.Snippets {
			snips[s.ID] = s.Body
		}
		return g.Purpose + "\n" + g.Check + "\n" + strings.Join(g.Pitfalls, "\n"), snips
	}
	text, snips := render(hostedData(config.Size(1<<10), false, false))
	for _, want := range []string{"answer 409", "answer 200", "1KiB (max_upload)", "413", "/_guides/hosted", "ETag", "write needed", "--repos"} {
		if !strings.Contains(text, want) {
			t.Errorf("immutable: no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "405") {
		t.Errorf("a writable repo is said to answer 405:\n%s", text)
	}
	for _, want := range []string{`-T "$FILE" "https://mirror.example/tools/$DEST"`, "--retry 3", `DEST="${DEST:-` + ExamplePath + `}"`} {
		if !strings.Contains(snips["upload.token"], want) {
			t.Errorf("upload.token lacks %q:\n%s", want, snips["upload.token"])
		}
	}
	for _, want := range []string{"-X DELETE", "never be published again", "kissmirror tombstone rm tools"} {
		if !strings.Contains(snips["delete.token"], want) {
			t.Errorf("delete.token lacks %q:\n%s", want, snips["delete.token"])
		}
	}
	if !strings.Contains(text, `-H "Accept: application/json" https://mirror.example/tools/example/1.0/`) {
		t.Errorf("the check is not the JSON listing of the example's directory:\n%s", text)
	}

	text, snips = render(hostedData(0, true, true))
	for _, want := range []string{"overwrite: true", "405", "read_only"} {
		if !strings.Contains(text, want) {
			t.Errorf("overwrite, read-only: no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "answer 409") || strings.Contains(text, "max_upload") {
		t.Errorf("overwrite, no max_upload: %s", text)
	}
	if !strings.Contains(snips["delete.token"], "can be published again") || strings.Contains(snips["delete.token"], "tombstone rm") {
		t.Errorf("delete.token under overwrite:\n%s", snips["delete.token"])
	}
}
