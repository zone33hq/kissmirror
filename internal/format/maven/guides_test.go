package maven

import (
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/guides"
)

// wantGuideSnippets is the fixed vocabulary of maven spec §7: the client
// matrix runs each identifier, so a guide that loses one breaks the matrix.
var wantGuideSnippets = map[string][]string{
	"maven":      {"settings.xml", "maven.check"},
	"gradle":     {"init.gradle.kts", "settings.gradle.kts", "gradle.check"},
	"sbt":        {"repositories"},
	"dockerfile": {"dockerfile.maven", "dockerfile.gradle"},
	"private":    {"settings.private.xml", "repos.private.yaml"},
	"nexus":      {"aliases.yaml"},
}

func mavenRepo(name, preset string) *config.Repo {
	return &config.Repo{Name: name, Format: config.FormatMaven, Upstreams: []*config.Upstream{
		{Preset: preset, Name: name, URL: "https://x/"},
	}}
}

// guideRepos are the repos the guides are rendered for in these tests: the
// three public ones and a company's.
func guideRepos() []*config.Repo {
	return []*config.Repo{
		mavenRepo("maven-central", centralPreset),
		mavenRepo("google", googlePreset),
		mavenRepo("gradle-plugins", pluginsPreset),
		mavenRepo("acme-maven", ""),
	}
}

// render renders every guide into env -> snippet id -> body.
func render(t *testing.T, d guides.Data) map[string]map[string]string {
	t.Helper()
	out := map[string]map[string]string{}
	for _, tpl := range Templates() {
		g, err := tpl.Render(d)
		if err != nil {
			t.Fatalf("%s: %v", tpl.Env(), err)
		}
		out[tpl.Env()] = map[string]string{}
		for _, s := range g.Snippets {
			out[tpl.Env()][s.ID] = s.Body
		}
	}
	return out
}

// lookup is a configuration that lists the given repos.
func lookup(names ...string) func(string) *config.Repo {
	return func(n string) *config.Repo {
		for _, name := range names {
			if name == n {
				return mavenRepo(n, "")
			}
		}
		return nil
	}
}

func TestGuidesCoverTheEnvironments(t *testing.T) {
	reg := guides.New()
	for _, tpl := range Templates() {
		reg.Add(config.FormatMaven, tpl)
	}
	if envs := reg.Envs(config.FormatMaven); strings.Join(envs, ",") != "maven,gradle,sbt,dockerfile,private,nexus" {
		t.Fatalf("environments: %v", envs)
	}
}

func TestGuidesRenderEverySnippet(t *testing.T) {
	langs := map[string]bool{"xml": true, "bash": true, "kotlin": true, "dockerfile": true, "yaml": true}
	for _, repo := range guideRepos() {
		for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
			for _, tpl := range Templates() {
				g, err := tpl.Render(guides.DataForHost(host, repo, ""))
				if err != nil {
					t.Fatalf("%s/%s: %v", repo.Name, tpl.Env(), err)
				}
				if g.Format != config.FormatMaven || g.Purpose == "" || g.Check == "" || len(g.Pitfalls) == 0 {
					t.Errorf("%s/%s: format %q, purpose %q, check %q, %d pitfalls", repo.Name, tpl.Env(), g.Format, g.Purpose, g.Check, len(g.Pitfalls))
				}
				var ids []string
				for _, s := range g.Snippets {
					if s.Body == "" || s.Title == "" || !langs[s.Lang] {
						t.Errorf("%s/%s/%s: incomplete snippet %+v", repo.Name, tpl.Env(), s.ID, s)
					}
					if !strings.Contains(s.Body, host) && s.ID != "repos.private.yaml" {
						t.Errorf("%s/%s/%s does not name the instance:\n%s", repo.Name, tpl.Env(), s.ID, s.Body)
					}
					for _, bad := range []string{"&amp;", "&#", "&lt;", "<no value>"} {
						if strings.Contains(s.Body+g.Check+g.Purpose+strings.Join(g.Pitfalls, ""), bad) {
							t.Errorf("%s/%s/%s: the text is escaped or incomplete (%q)", repo.Name, tpl.Env(), s.ID, bad)
						}
					}
					ids = append(ids, s.ID)
				}
				if want := wantGuideSnippets[tpl.Env()]; strings.Join(ids, ",") != strings.Join(want, ",") {
					t.Errorf("%s/%s: snippets %v, want %v", repo.Name, tpl.Env(), ids, want)
				}
			}
		}
	}
}

func TestGuideNeedsARepo(t *testing.T) {
	for _, tpl := range Templates() {
		if _, err := tpl.Render(guides.Data{Host: "http://m"}); err == nil {
			t.Errorf("%s rendered with no repo", tpl.Env())
		}
	}
}

// settingsXML is the part of a settings file this test reads.
type settingsXML struct {
	XMLName xml.Name `xml:"settings"`
	Mirrors []struct {
		ID       string `xml:"id"`
		MirrorOf string `xml:"mirrorOf"`
		URL      string `xml:"url"`
		Blocked  string `xml:"blocked"`
	} `xml:"mirrors>mirror"`
	Servers []struct {
		ID       string `xml:"id"`
		Username string `xml:"username"`
	} `xml:"servers>server"`
	Repositories []struct {
		ID  string `xml:"id"`
		URL string `xml:"url"`
	} `xml:"profiles>profile>repositories>repository"`
	Active []string `xml:"activeProfiles>activeProfile"`
}

func parseSettings(t *testing.T, name, body string) settingsXML {
	t.Helper()
	var s settingsXML
	if err := xml.Unmarshal([]byte(body), &s); err != nil {
		t.Fatalf("%s is not XML: %v\n%s", name, err, body)
	}
	return s
}

// The settings files are XML that route central and google, by id, to
// their repos, and lift Maven's http block only for a plain http instance
// (maven spec §7; checked with Maven 3.9 and 4 on 2026-09-26).
func TestSettingsXML(t *testing.T) {
	for _, host := range []string{"https://mirror.example", "http://mirror.example:8080"} {
		insecure := strings.HasPrefix(host, "http:")
		for _, repo := range guideRepos() {
			snips := render(t, guides.DataForHost(host, repo, ""))
			for _, id := range []string{"settings.xml", "settings.private.xml"} {
				env := map[string]string{"settings.xml": "maven", "settings.private.xml": "private"}[id]
				s := parseSettings(t, id, snips[env][id])
				got := map[string]string{}
				for _, m := range s.Mirrors {
					got[m.MirrorOf] = m.ID + " " + m.URL
				}
				if got["central"] != "kissmirror-maven-central "+host+"/maven-central/" || got["google"] != "kissmirror-google "+host+"/google/" {
					t.Errorf("%s/%s/%s: mirrors %v", host, repo.Name, id, got)
				}
				if _, blocker := got["external:dummy:*"]; blocker != insecure || len(s.Mirrors) != 2+map[bool]int{true: 1}[insecure] {
					t.Errorf("%s/%s/%s: http blocker lifted %v, %d mirrors", host, repo.Name, id, blocker, len(s.Mirrors))
				}
				if strings.Contains(snips[env][id], "<mirrorOf>*</mirrorOf>") {
					t.Errorf("%s: mirrorOf *", id)
				}
			}
			// The private settings add the company repo, with its token entry.
			s := parseSettings(t, "settings.private.xml", snips["private"]["settings.private.xml"])
			want := "acme-maven"
			if repo.Name == "acme-maven" {
				want = repo.Name
			}
			if len(s.Repositories) != 1 || s.Repositories[0].ID != "kissmirror-"+want || s.Repositories[0].URL != host+"/"+want+"/" ||
				len(s.Active) != 1 || s.Active[0] != "kissmirror-"+want || len(s.Servers) != 1 || s.Servers[0].ID != "kissmirror-"+want {
				t.Errorf("%s/%s: private settings %+v", host, repo.Name, s)
			}
			if !strings.Contains(snips["private"]["settings.private.xml"], "<password>${env.KISSMIRROR_TOKEN}</password>") {
				t.Errorf("the private settings do not read the token from the environment")
			}
		}
	}
}

// A repo that is not listed is named in a comment and routed nothing
// (maven spec §7), in every snippet.
func TestGuidesOnlyNameListedRepos(t *testing.T) {
	d := guides.DataForHost("http://m", mavenRepo("maven-central", centralPreset), "")
	d.Lookup = lookup("maven-central")
	snips := render(t, d)
	all := ""
	for _, env := range snips {
		for id, body := range env {
			all += body
			if strings.Contains(body, "http://m/google/") || strings.Contains(body, "http://m/gradle-plugins/") {
				t.Errorf("%s routes to a repo that is not listed:\n%s", id, body)
			}
		}
	}
	for _, w := range []string{"add google: under repos:", "add gradle-plugins: under repos:"} {
		if !strings.Contains(all, w) {
			t.Errorf("no note %q", w)
		}
	}
	s := parseSettings(t, "settings.xml", snips["maven"]["settings.xml"])
	if len(s.Mirrors) != 2 || s.Mirrors[0].MirrorOf != "central" {
		t.Errorf("mirrors %+v", s.Mirrors)
	}
	if !strings.Contains(snips["gradle"]["settings.gradle.kts"], "gradlePluginPortal()") ||
		!strings.Contains(snips["gradle"]["settings.gradle.kts"], "google()") {
		t.Errorf("settings.gradle.kts drops the repos it cannot mirror:\n%s", snips["gradle"]["settings.gradle.kts"])
	}
	// Nothing listed: Central too stays on its upstream.
	d.Lookup = lookup()
	snips = render(t, d)
	if strings.Contains(snips["maven"]["settings.xml"], "<mirror>") && !strings.Contains(snips["maven"]["settings.xml"], "maven-default-http-blocker") {
		t.Errorf("a mirror with nothing listed:\n%s", snips["maven"]["settings.xml"])
	}
	if !strings.Contains(snips["maven"]["maven.check"], "add maven-central: under repos:") {
		t.Errorf("the check does not say what to list:\n%s", snips["maven"]["maven.check"])
	}
}

// A guide rendered for a repo on a preset names that repo where the
// catalogue's name would be.
func TestPublicRepoNames(t *testing.T) {
	d := guides.DataForHost("https://m", mavenRepo("central", centralPreset), "")
	snips := render(t, d)
	if !strings.Contains(snips["maven"]["settings.xml"], "<url>https://m/central/</url>") ||
		!strings.Contains(snips["gradle"]["init.gradle.kts"], `"https://repo.maven.apache.org/maven2" to "https://m/central/"`) {
		t.Errorf("the guide does not name its own repo:\n%s", snips["maven"]["settings.xml"])
	}
}

// The Dockerfile guides write the settings file and the init script in a
// RUN heredoc the shell expands: the only expansion in them is the build
// argument, and nothing of the mirror stays in the image (maven spec §7).
func TestDockerfileSnippets(t *testing.T) {
	snips := render(t, guides.DataForHost("http://m:8080", mavenRepo("maven-central", centralPreset), ""))
	for id, delim := range map[string]string{"dockerfile.maven": "XML", "dockerfile.gradle": "KTS"} {
		body := snips["dockerfile"][id]
		for _, w := range []string{"ARG MAVEN_MIRROR=http://m:8080\n", "RUN <<EOF\n", "if [ -n \"$MAVEN_MIRROR\" ]; then\n"} {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", id, w, body)
			}
		}
		if strings.Contains(body, "# syntax=") || strings.Contains(body, "ADD ") || strings.Contains(body, "KISSMIRROR_TOKEN") {
			t.Errorf("%s pulls a frontend, adds a file or carries a token:\n%s", id, body)
		}
		_, rest, _ := strings.Cut(body, "<<"+delim+"\n")
		inner, _, ok := strings.Cut(rest, "\n"+delim+"\n")
		if !ok {
			t.Fatalf("%s: no %s heredoc", id, delim)
		}
		if n := strings.Count(inner, "$"); n != strings.Count(inner, "${MAVEN_MIRROR}/") || n == 0 {
			t.Errorf("%s: the heredoc has a $ the shell would expand besides the mirror's", id)
		}
		if strings.ContainsAny(inner, "`\\") {
			t.Errorf("%s: the heredoc has a backquote or a backslash", id)
		}
	}
	// The settings file in the Dockerfile is the settings guide's, on the
	// build argument.
	s := snips["maven"]["settings.xml"]
	if want := strings.ReplaceAll(s, "http://m:8080/", "${MAVEN_MIRROR}/"); !strings.Contains(snips["dockerfile"]["dockerfile.maven"], want) {
		t.Errorf("the Dockerfile's settings file differs from the guide's")
	}
	if want := strings.ReplaceAll(snips["gradle"]["init.gradle.kts"], "http://m:8080/", "${MAVEN_MIRROR}/"); !strings.Contains(snips["dockerfile"]["dockerfile.gradle"], want) {
		t.Errorf("the Dockerfile's init script differs from the guide's")
	}
}

// The init script rewrites the three public URLs, with and without the
// trailing slash Gradle writes, and turns on insecure http only for http.
// Plugin repositories are routed in beforeSettings: a settings plugins {}
// block resolves while the settings script runs, before settingsEvaluated,
// and with no repository named Gradle would go to the Portal itself (the
// gradle-settings-plugin row).
func TestInitScript(t *testing.T) {
	body := render(t, guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))["gradle"]["init.gradle.kts"]
	for _, w := range []string{
		`"https://repo.maven.apache.org/maven2" to "https://m/maven-central/"`,
		`"https://dl.google.com/dl/android/maven2" to "https://m/google/"`,
		`"https://maven.google.com" to "https://m/google/"`,
		`"https://plugins.gradle.org/m2" to "https://m/gradle-plugins/"`,
		"url.toString().trimEnd('/')", `isAllowInsecureProtocol = url.scheme == "http"`,
		"settingsEvaluated {", "pluginManagement.repositories {", "allprojects {",
		"beforeSettings {", `name = "kissmirrorGradlePlugins"`, "whenObjectAdded { if (this != implicit) remove(implicit) }",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the init script lacks %q", w)
		}
	}
	before := body[strings.Index(body, "beforeSettings {"):strings.Index(body, "settingsEvaluated {")]
	if !strings.Contains(before, "kissmirrorGradlePlugins") || !strings.Contains(before, "kissmirror()") {
		t.Errorf("the Portal's stand-in and the rewrite of plugin repositories are not in beforeSettings:\n%s", before)
	}
}

// The bash snippets are valid shell, run by sh -n: the matrix runs them in
// images whose sh is dash or bash.
func TestShellSnippetsParse(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	for _, host := range []string{"https://m", "http://m:8080"} {
		for _, repo := range guideRepos() {
			for _, tpl := range Templates() {
				g, err := tpl.Render(guides.DataForHost(host, repo, ""))
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range g.Snippets {
					if s.Lang != "bash" {
						continue
					}
					if out, err := exec.Command(sh, "-n", "-c", s.Body).CombinedOutput(); err != nil {
						t.Errorf("%s/%s: %v: %s\n%s", tpl.Env(), s.ID, err, out, s.Body)
					}
				}
			}
		}
	}
}

// The configuration snippets load as serve would load them, with the
// password file the private one names.
func TestConfigSnippetsLoad(t *testing.T) {
	dir := t.TempDir()
	pw := filepath.Join(dir, "maven-password")
	if err := os.WriteFile(pw, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, repo := range guideRepos() {
		snips := render(t, guides.DataForHost("https://m", repo, ""))
		for _, s := range []struct{ id, body string }{
			{"repos.private.yaml", snips["private"]["repos.private.yaml"]},
			{"aliases.yaml", snips["nexus"]["aliases.yaml"]},
		} {
			text := "data: " + dir + "\n" + strings.ReplaceAll(s.body, "/etc/kissmirror/maven-password", pw)
			if s.id == "aliases.yaml" && strings.Contains(text, "\n  acme-maven:\n") {
				// The company repo's own definition is the private guide's.
				text = strings.Replace(text, "\n  acme-maven:\n", "\n  acme-maven:\n    format: maven\n    upstreams: [ { name: company, url: \"https://nexus.corp/\" } ]\n", 1)
			}
			path := filepath.Join(dir, "kissmirror.yaml")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(config.Options{Path: path})
			if err != nil {
				t.Fatalf("%s/%s: %v\n%s", repo.Name, s.id, err, text)
			}
			central := cfg.Repo("maven-central")
			if central == nil || central.Format != config.FormatMaven {
				t.Fatalf("%s/%s: no maven-central", repo.Name, s.id)
			}
			switch s.id {
			case "repos.private.yaml":
				if len(central.Upstreams) != 2 || central.Upstreams[0].Name != "company" || central.Upstreams[0].Names[0] != "com/acme/*" ||
					central.Upstreams[1].Preset != "repo1.maven.org" {
					t.Errorf("%s: the company upstream is not pinned first: %+v", repo.Name, central.Upstreams)
				}
			case "aliases.yaml":
				if strings.Join(central.Aliases, ",") != "/repository/maven-central,/repository/maven-public" {
					t.Errorf("%s: aliases %v", repo.Name, central.Aliases)
				}
			}
		}
	}
}

// Every pitfall §7 lists is in every guide.
func TestPitfallsCoverSpec7(t *testing.T) {
	want := []*regexp.Regexp{
		regexp.MustCompile(`lag the upstream by up to its ttl`),
		regexp.MustCompile("<mirrorOf>\\*</mirrorOf>` would send a company repository"),
		regexp.MustCompile(`Gradle 8 or later`),
		regexp.MustCompile("--offline"),
		regexp.MustCompile(`Credentials stay out of Dockerfiles`),
	}
	for _, tpl := range Templates() {
		g, err := tpl.Render(guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Join(g.Pitfalls, "\n")
		for _, re := range want {
			if !re.MatchString(all) {
				t.Errorf("%s: no pitfall matching %s", tpl.Env(), re)
			}
		}
	}
}

// The private guide names Maven 4's prefix filter, which the company
// upstream pinned before Central would meet (§4.2).
func TestPrivateGuideNamesMaven4Prefixes(t *testing.T) {
	for _, tpl := range Templates() {
		if tpl.Env() != "private" {
			continue
		}
		g, err := tpl.Render(guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
		if err != nil {
			t.Fatal(err)
		}
		if all := strings.Join(g.Pitfalls, "\n"); !strings.Contains(all, "Maven 4 asks a repository for its .meta/prefixes.txt") {
			t.Errorf("no pitfall names Maven 4's prefix filter:\n%s", all)
		}
		return
	}
	t.Fatal("no private guide")
}

// A check whose client fails prints the client's log before it stops, so
// that its reader sees why: the checks run under sh -e, where the failing
// command would otherwise end the script with the log unread.
func TestChecksPrintTheClientLogOnFailure(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	bin := t.TempDir()
	for _, client := range []string{"mvn", "gradle"} {
		fake := "#!/bin/sh\necho KM-CLIENT-SAID-WHY\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, client), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	snips := render(t, guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
	for _, s := range []struct{ env, id string }{{"maven", "maven.check"}, {"gradle", "gradle.check"}} {
		cmd := exec.Command(sh, "-e", "-c", snips[s.env][s.id])
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("%s: the check passed with a failing client", s.id)
		}
		if !strings.Contains(string(out), "KM-CLIENT-SAID-WHY") {
			t.Errorf("%s: the client's output was not printed:\n%s", s.id, out)
		}
	}
}

// The sbt check runs sbt with the SBT_OPTS the snippet exported, whose
// -Dsbt.repository.config the pitfall says to keep: never with the
// override flag alone.
func TestSbtCheckKeepsTheRepositoryConfig(t *testing.T) {
	for _, tpl := range Templates() {
		if tpl.Env() != "sbt" {
			continue
		}
		g, err := tpl.Render(guides.DataForHost("https://m", mavenRepo("maven-central", centralPreset), ""))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(g.Check, "SBT_OPTS") || !strings.Contains(g.Check, "`sbt update`") ||
			(strings.Contains(g.Check, "-Dsbt.override.build.repos") && !strings.Contains(g.Check, "-Dsbt.repository.config")) {
			t.Errorf("the sbt check does not run sbt with the snippet's SBT_OPTS: %s", g.Check)
		}
		return
	}
	t.Fatal("no sbt guide")
}
