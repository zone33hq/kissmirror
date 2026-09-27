//go:build e2e

package e2e

import (
	"bytes"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"hash"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/test/e2e/fixture"
)

// The maven rows of maven spec §8.2. The guides route Maven's and Gradle's
// repository ids to the catalogue's repos by name (central to maven-central,
// google to google, the plugin portal to gradle-plugins: spec §7), so the
// rows share those repos, each pointed at its layout on the maven fixture,
// and a row's family is a segment of the groups its own artifacts are under
// (fixture.MavenGroup): rows running at the same time fetch paths of their
// own and count only them. maven-central has the company repository as its
// first upstream, pinned to com/acme/* (spec §5.3), and the Nexus-shaped
// alias of the nexus guide; the company repository is also a repo of its
// own, company, for the snapshot row.
//
// A row's project is written by the harness (mavenProject): a POM whose
// packaging is pom and which binds the fixture's own Maven plugin to
// package, so that `mvn package` needs no plugin of Maven Central's, and a
// Gradle build that applies the fixture's Gradle plugin through
// pluginManagement and makes `gradle build` run the main class. Both print
// the resources of the artifacts the row resolved (fixture.MavenOutput).

// The maven repos of the instance, by the catalogue's names, and the
// company repository's own repo.
const (
	mavenCentralRepo = "maven-central"
	mavenGoogleRepo  = "google"
	mavenPluginsRepo = "gradle-plugins"
	mavenCompanyRepo = "company"
)

var mavenRepos = []string{mavenCentralRepo, mavenGoogleRepo, mavenPluginsRepo, mavenCompanyRepo}

// mavenAlias is the Nexus-shaped URL of maven-central (maven spec §5.3).
const mavenAlias = "/repository/maven-central"

// The company repository's credentials reach the binary through the
// environment, like the other fixtures'.
const (
	mavenUser        = "kissmirror"
	mavenPassword    = "e2e-maven-not-a-real-secret"
	mavenPasswordEnv = "KM_E2E_MAVEN_PASSWORD"
)

// mavenTamperFamily is the family of assertMavenChecks, which no row owns.
const mavenTamperFamily = "maven-tamper"

// mavenProjectDir is where the prelude of a maven run row writes the
// project, and a build row's context holds it at its root.
const mavenProjectDir = workDir + "/project"

// MavenProject is what a maven row's project resolves and prints. Every
// field is optional: the default is km-hello 1.0 of the row's family, which
// depends on km-data, both printed, through mavenCentral() and with the
// fixture's Gradle plugin applied.
type MavenProject struct {
	// Dependencies are <groupId>:<artifactId>:<version>, templated (the
	// family's groups are {{.MavenGroup}}, {{.MavenGoogleGroup}} and
	// {{.MavenCompanyGroup}}); a version may be a range.
	Dependencies []string `yaml:"dependencies"`
	// Print are the resources the main class prints, km/<name>.txt: the
	// artifact's name without its km- prefix.
	Print []string `yaml:"print"`
	// GradleRepositories are the lines of the build's repositories block,
	// mavenCentral() by default; an empty list leaves the block out, for a
	// settings file that declares the repositories itself.
	GradleRepositories []string `yaml:"gradle_repositories"`
	// NoPlugin leaves the fixture's Gradle plugin out of the build.
	NoPlugin bool `yaml:"no_plugin"`
}

func (r *Row) normaliseMaven() error {
	if r.Registry != "" || len(r.SnippetRepos) > 0 || r.MoveTag != nil {
		return fmt.Errorf("registry, snippet_repos and move_tag are for oci rows")
	}
	if r.Repo == "" {
		r.Repo = mavenCentralRepo
	}
	if !slices.Contains(mavenRepos, r.Repo) {
		return fmt.Errorf("repo %q is not one of the maven repos %v", r.Repo, mavenRepos)
	}
	if r.Family == mavenTamperFamily {
		return fmt.Errorf("%s is the tamper check's own family", mavenTamperFamily)
	}
	if !mavenFamilyRE.MatchString(r.Family) {
		return fmt.Errorf("family %q is not a group segment: lowercase letters and digits with dashes", r.Family)
	}
	switch r.MavenGeneration {
	case "", fixture.MavenGen1, fixture.MavenGen2:
	default:
		return fmt.Errorf("maven_generation %q is not %s or %s", r.MavenGeneration, fixture.MavenGen1, fixture.MavenGen2)
	}
	if r.MavenGeneration != "" && r.Runs < 2 {
		return fmt.Errorf("maven_generation moves the repository after the first run: the row needs runs: 2 or more")
	}
	if r.MavenProject == nil {
		r.MavenProject = &MavenProject{}
	}
	p := r.MavenProject
	if len(p.Dependencies) == 0 {
		p.Dependencies = []string{"{{.MavenGroup}}:km-hello:1.0"}
	}
	for _, d := range p.Dependencies {
		if strings.Count(d, ":") != 2 {
			return fmt.Errorf("maven_project dependency %q is not <groupId>:<artifactId>:<version>", d)
		}
	}
	if len(p.Print) == 0 {
		p.Print = []string{"hello", "data"}
	}
	if p.GradleRepositories == nil {
		p.GradleRepositories = []string{"mavenCentral()"}
	}
	return nil
}

// mavenFamilyRE is what fixture.NewMaven accepts as a family: a group
// segment.
var mavenFamilyRE = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// mavenRows are the maven rows of the matrix, and mavenFamilies their
// families with the tamper check's.
func mavenRows(m *Matrix) []*Row {
	var out []*Row
	for _, r := range m.Rows {
		if r.Format == "maven" {
			out = append(out, r)
		}
	}
	return out
}

func mavenFamilies(rows []*Row) []string {
	out := []string{mavenTamperFamily}
	for _, r := range rows {
		if !slices.Contains(out, r.Family) {
			out = append(out, r.Family)
		}
	}
	return out
}

// mavenConfig is the maven repos of the instance, appended to its
// configuration. Central's upstream has a ttl of 0s, so that the push row's
// second build sees the new version through maven-metadata.xml at once;
// every other row resolves exact versions, which never read the metadata.
func (in *instance) mavenConfig() string {
	company := func(extra string) string {
		return fmt.Sprintf(`      - name: company
        url: %q
%s        auth:
          username: %q
          password_env: %s
`, in.maven.UpstreamURL(fixture.MavenCompany), extra, mavenUser, mavenPasswordEnv)
	}
	return fmt.Sprintf(`  %s:
    format: maven
    # The URL an existing Nexus client configuration points at (spec §5.3).
    aliases: [%q]
    upstreams:
      # The company repository first, pinned to its group path, so that no
      # com/acme path ever reaches Central (spec §5.3).
%s      - preset: repo1.maven.org
        url: %q
        ttl: 0s
  %s:
    format: maven
    upstreams:
      - preset: dl.google.com-maven
        url: %q
        ttl: 10m
  %s:
    format: maven
    upstreams:
      - preset: plugins.gradle.org
        url: %q
        ttl: 10m
  %s:
    format: maven
    upstreams:
%s`, mavenCentralRepo, mavenAlias, company(`        names: ["com/acme/*"]
`), in.maven.UpstreamURL("repo1.maven.org"),
		mavenGoogleRepo, in.maven.UpstreamURL("dl.google.com-maven"),
		mavenPluginsRepo, in.maven.UpstreamURL("plugins.gradle.org"),
		mavenCompanyRepo, company(`        ttl: 0s
`))
}

// mavenPush is the push of the maven-push row: the family moves to the
// row's generation, a new version of km-hello published.
func (in *instance) mavenPush(t *testing.T, r *Row) {
	t.Helper()
	if err := in.maven.SetGeneration(r.Family, r.MavenGeneration); err != nil {
		t.Fatal(err)
	}
	t.Logf("the maven fixture moved %s to %s: a push", r.Family, r.MavenGeneration)
}

// mavenProjectFiles are a maven row's project, by path below the project
// directory: the POM, the Gradle build and settings, and the main class.
func mavenProjectFiles(t *testing.T, r *Row, v vars) map[string]string {
	t.Helper()
	p := r.MavenProject
	deps := make([][3]string, 0, len(p.Dependencies))
	for i, d := range p.Dependencies {
		parts := strings.Split(render(t, fmt.Sprintf("%s.maven_project.dependencies[%d]", r.ID, i), d, v), ":")
		deps = append(deps, [3]string{parts[0], parts[1], parts[2]})
	}
	args := strings.Join(p.Print, " ")

	var pom strings.Builder
	pom.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>org.kissmirror.row</groupId>
  <artifactId>app</artifactId>
  <version>1.0</version>
  <!-- pom: the fixture's plugin below is the whole build, so that no
       plugin of Maven Central's is needed. -->
  <packaging>pom</packaging>
  <dependencies>
`)
	for _, d := range deps {
		fmt.Fprintf(&pom, "    <dependency><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></dependency>\n", d[0], d[1], d[2])
	}
	pom.WriteString("  </dependencies>\n")
	group, artifact, version := splitCoordinates(fixture.MavenRunPlugin)
	fmt.Fprintf(&pom, `  <build>
    <plugins>
      <plugin>
        <groupId>%s</groupId>
        <artifactId>%s</artifactId>
        <version>%s</version>
        <executions>
          <execution>
            <goals><goal>run</goal></goals>
            <configuration><mainClass>Main</mainClass><args>%s</args></configuration>
          </execution>
        </executions>
      </plugin>
    </plugins>
  </build>
</project>
`, group, artifact, version, args)

	var gradle strings.Builder
	gradle.WriteString("plugins {\n    application\n")
	if !p.NoPlugin {
		fmt.Fprintf(&gradle, "    id(%q) version %q\n", fixture.MavenPluginID, fixture.MavenPluginVersion)
	}
	gradle.WriteString("}\n\n")
	if len(p.GradleRepositories) > 0 {
		gradle.WriteString("repositories {\n")
		for _, repo := range p.GradleRepositories {
			fmt.Fprintf(&gradle, "    %s\n", repo)
		}
		gradle.WriteString("}\n\n")
	}
	gradle.WriteString("dependencies {\n")
	for _, d := range deps {
		fmt.Fprintf(&gradle, "    implementation(%q)\n", d[0]+":"+d[1]+":"+d[2])
	}
	gradle.WriteString("}\n\napplication {\n    mainClass.set(\"Main\")\n}\n\n")
	fmt.Fprintf(&gradle, "tasks.named<JavaExec>(\"run\") {\n    args(%s)\n}\n\n", quotedList(p.Print))
	// `gradle build`, which the Dockerfile guide runs, runs the main class
	// and the plugin's task too, so that its output shows what resolved.
	build := `"run"`
	if !p.NoPlugin {
		build += `, "kmHello"`
	}
	fmt.Fprintf(&gradle, "tasks.named(\"build\") {\n    dependsOn(%s)\n}\n", build)

	var main strings.Builder
	main.WriteString(`public class Main {
    public static void main(String[] args) throws Exception {
        for (String name : args) {
            try (java.io.InputStream in = Main.class.getClassLoader().getResourceAsStream("km/" + name + ".txt")) {
                System.out.println(in == null ? "KM-MISSING " + name : new String(in.readAllBytes(), "UTF-8").trim());
            }
        }
    }
}
`)
	return map[string]string{
		"pom.xml":                 pom.String(),
		"build.gradle.kts":        gradle.String(),
		"settings.gradle.kts":     "rootProject.name = \"app\"\n",
		"src/main/java/Main.java": main.String(),
	}
}

func splitCoordinates(c string) (group, artifact, version string) {
	parts := strings.SplitN(c, ":", 3)
	return parts[0], parts[1], parts[2]
}

func quotedList(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = fmt.Sprintf("%q", s)
	}
	return strings.Join(q, ", ")
}

// mavenPrelude writes a run row's project under mavenProjectDir.
func mavenPrelude(t *testing.T, b *strings.Builder, r *Row, v vars) {
	t.Helper()
	files := mavenProjectFiles(t, r, v)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		p := mavenProjectDir + "/" + name
		fmt.Fprintf(b, "mkdir -p %s\n", p[:strings.LastIndexByte(p, '/')])
		heredoc(b, p, files[name])
	}
}

// assertMaven checks what a maven row made the fixture serve (acceptance
// criterion 1: the second build fetched no artifact).
func assertMaven(t *testing.T, r *Row, first, last, total fixture.Counts) {
	t.Helper()
	for _, msg := range r.Assert.Fixture.MavenExpect.Check(r.Family, first, last, total) {
		t.Error(msg)
	}
}

// assertMavenChecks is what the maven rows cannot show from a client, with
// the harness's own requests on the tamper check's family:
//
//   - acceptance criterion 2: km-hello's jar altered on the upstream behind
//     the checksum file it publishes is refused and not stored, however
//     often it is asked for, with a 502 when the verifier failed before the
//     answer started, and otherwise with a transfer broken before its end
//     (spec §4.3); the good jar, once the upstream has it again, is stored
//     and keeps being served while the upstream is altered once more;
//   - an artifact whose upstream publishes no checksum is stored after the
//     length check alone, and served from the store after (spec §4.3);
//   - the checksums of maven-metadata.xml are computed by the mirror over
//     the metadata it serves, for the four algorithms (spec §4.2);
//   - a write answers 405 (spec §2);
//   - maven-central's .meta/prefixes.txt answers 404, and Central's was
//     never asked for (spec §4.2);
//   - criterion 4: the Central layout was never asked for a com/acme path,
//     which only the company upstream may serve (spec §5.3). It runs after
//     every row, so the maven-private row's requests are counted.
//
// Its client keeps no connection alive, so that a transfer the mirror broke
// is never followed by a request on the same connection, which a Get would
// report as an error of its own: an error of the Get itself is a broken
// transfer, as a 502 is.
func assertMavenChecks(t *testing.T, in *instance) {
	t.Run(mavenTamperFamily, func(t *testing.T) {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		mirror := "http://" + in.addr + "/" + mavenCentralRepo + "/"
		dir := "org/kissmirror/e2e/" + mavenTamperFamily + "/"
		jar := dir + "km-hello/1.0/km-hello-1.0.jar"
		upstream := "/maven2/" + jar
		// get answers the status and the body, or 0 for a transfer that
		// broke before its end.
		get := func(p string) (int, []byte) {
			t.Helper()
			resp, err := client.Get(mirror + p)
			if err != nil {
				return 0, nil
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				return 0, nil
			}
			return resp.StatusCode, body
		}
		defer in.maven.TamperJar(mavenTamperFamily, false)

		in.maven.TamperJar(mavenTamperFamily, true)
		before := in.maven.Snapshot()
		for i := 1; i <= 2; i++ {
			if code, _ := get(jar); code != http.StatusBadGateway && code != 0 {
				t.Errorf("fill %d of the altered jar answered %d, want 502 or a broken transfer", i, code)
			}
		}
		if n := in.maven.Snapshot().Since(before)[upstream]; n != 2 {
			t.Errorf("the upstream was asked %d times for the altered jar, want 2: a refused fill stores nothing", n)
		}

		in.maven.TamperJar(mavenTamperFamily, false)
		code, good := get(jar)
		if code != http.StatusOK {
			t.Fatalf("the good jar answered %d", code)
		}
		in.maven.TamperJar(mavenTamperFamily, true)
		before = in.maven.Snapshot()
		if code, again := get(jar); code != http.StatusOK || !bytes.Equal(again, good) {
			t.Errorf("with the upstream altered again, the stored copy answered %d, same bytes %v", code, bytes.Equal(again, good))
		}
		if n := in.maven.Snapshot().Since(before)[upstream]; n != 0 {
			t.Errorf("the stored copy went to the upstream %d times", n)
		}
		// The checksum file the mirror verified against is the one a
		// client gets (spec §4.3).
		if code, sum := get(jar + ".sha1"); code != http.StatusOK || string(bytes.TrimSpace(sum)) != hexDigest(sha1.New, good) {
			t.Errorf("the jar's .sha1 answered %d %q, the stored jar's is %s", code, sum, hexDigest(sha1.New, good))
		}
		in.assertMetrics(t, &Row{Assert: Assert{Metrics: []MetricAssert{{
			Name: "kissmirror_hash_mismatch_total", Labels: []string{`repo="` + mavenCentralRepo + `"`}, Value: 2,
		}}}})

		nosum := dir + "km-nosum/1.0/km-nosum-1.0.jar"
		code, first := get(nosum)
		if code != http.StatusOK {
			t.Errorf("the artifact with no checksum answered %d", code)
		}
		before = in.maven.Snapshot()
		if code, again := get(nosum); code != http.StatusOK || !bytes.Equal(again, first) {
			t.Errorf("the artifact with no checksum answered %d the second time, same bytes %v", code, bytes.Equal(again, first))
		}
		if n := in.maven.Snapshot().Since(before)["/maven2/"+nosum]; n != 0 {
			t.Errorf("the stored artifact with no checksum went to the upstream %d times", n)
		}

		md := dir + "km-hello/maven-metadata.xml"
		code, metadata := get(md)
		if code != http.StatusOK {
			t.Fatalf("the metadata answered %d", code)
		}
		for suffix, h := range map[string]func() hash.Hash{".sha1": sha1.New, ".md5": md5.New, ".sha256": sha256.New, ".sha512": sha512.New} {
			if code, sum := get(md + suffix); code != http.StatusOK || string(bytes.TrimSpace(sum)) != hexDigest(h, metadata) {
				t.Errorf("maven-metadata.xml%s answered %d %q, the metadata's is %s", suffix, code, sum, hexDigest(h, metadata))
			}
		}
		if code, _ := get(dir + "km-nothing/maven-metadata.xml.sha1"); code != http.StatusNotFound {
			t.Errorf("the checksum of metadata the upstream lacks answered %d, want 404", code)
		}

		req, _ := http.NewRequest(http.MethodPut, mirror+jar, strings.NewReader("x"))
		if resp, err := client.Do(req); err != nil {
			t.Error(err)
		} else {
			resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("a PUT answered %d, want 405", resp.StatusCode)
			}
		}

		// maven-central has two upstreams and a pin: its
		// .meta/prefixes.txt answers 404 without asking Central for its own,
		// which lists no com/ (spec §4.2), so the maven-4-private row's
		// Maven 4 asked the repo for its com/acme artifact.
		if n := in.maven.Snapshot()["/maven2/.meta/prefixes.txt"]; n != 0 {
			t.Errorf("the Central layout was asked %d times for .meta/prefixes.txt, which maven-central does not serve", n)
		}
		if code, _ := get(".meta/prefixes.txt"); code != http.StatusNotFound {
			t.Errorf("maven-central's .meta/prefixes.txt answered %d, want 404", code)
		}

		if seen := in.maven.Snapshot(); seen.WithPrefix("/maven2/com/acme") != 0 {
			var offending []string
			for _, p := range seen.Paths() {
				if strings.HasPrefix(p, "/maven2/com/acme") {
					offending = append(offending, p)
				}
			}
			t.Errorf("the Central layout was asked for a com/acme path, which the company upstream pins: %v", offending)
		}
	})
}

func hexDigest(h func() hash.Hash, b []byte) string {
	d := h()
	d.Write(b)
	return hex.EncodeToString(d.Sum(nil))
}

// TestMavenRowsProjects needs no docker: every maven row's project is
// written from the matrix as the harness writes it, and must be a POM Maven
// parses, bind the fixture's plugin, and ask for the row's own artifacts.
func TestMavenRowsProjects(t *testing.T) {
	m, err := loadMatrix(matrixPath(t))
	if err != nil {
		t.Fatal(err)
	}
	rows := mavenRows(m)
	if len(rows) == 0 {
		t.Fatal("the matrix has no maven row")
	}
	for _, r := range rows {
		v := vars{
			Host: "http://mirror.example:8080", Mirror: "http://mirror.example:8080/" + r.Repo,
			MavenGroup: fixture.MavenGroup(r.Family), MavenGoogleGroup: fixture.MavenGoogleGroup(r.Family),
			MavenCompanyGroup: fixture.MavenCompanyGroup(r.Family),
		}
		files := mavenProjectFiles(t, r, v)
		var pom struct {
			Packaging    string `xml:"packaging"`
			Dependencies []struct {
				GroupID string `xml:"groupId"`
			} `xml:"dependencies>dependency"`
			Plugins []struct {
				ArtifactID string `xml:"artifactId"`
			} `xml:"build>plugins>plugin"`
		}
		if err := xml.Unmarshal([]byte(files["pom.xml"]), &pom); err != nil {
			t.Errorf("%s: the POM does not parse: %v", r.ID, err)
			continue
		}
		if pom.Packaging != "pom" || len(pom.Plugins) != 1 || pom.Plugins[0].ArtifactID != "km-maven-plugin" {
			t.Errorf("%s: the POM is %+v, not a pom packaging built by km-maven-plugin", r.ID, pom)
		}
		for _, d := range pom.Dependencies {
			if !strings.HasSuffix(d.GroupID, "."+r.Family) {
				t.Errorf("%s: a dependency of group %s is not of the row's family", r.ID, d.GroupID)
			}
		}
		gradle := files["build.gradle.kts"]
		if strings.Contains(gradle, "repositories {") != (len(r.MavenProject.GradleRepositories) > 0) {
			t.Errorf("%s: gradle_repositories %v, and the build's repositories block is present %v",
				r.ID, r.MavenProject.GradleRepositories, strings.Contains(gradle, "repositories {"))
		}
		if strings.Contains(gradle, fixture.MavenPluginID) == r.MavenProject.NoPlugin {
			t.Errorf("%s: no_plugin %v, and the build applies the plugin %v", r.ID, r.MavenProject.NoPlugin, !r.MavenProject.NoPlugin)
		}
	}
	for _, r := range rows {
		if r.ID == "gradle-settings" && r.MavenProject.GradleRepositories == nil {
			t.Error("gradle_repositories: [] decoded as absent, which puts mavenCentral() back")
		}
	}
}
