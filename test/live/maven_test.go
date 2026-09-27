//go:build live

package live

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jonhicks/kissmirror/internal/admin"
	"github.com/jonhicks/kissmirror/internal/config"
)

// The maven case of the live suite (maven spec §9): `mvn dependency:get`
// through maven-central and google, then a fresh container doing it again
// with nothing fetched from the upstreams, and a Gradle build that applies
// a real plugin through gradle-plugins and resolves a dependency from each
// of maven-central and google; and no stored file whose upstream answers
// with a redirect to a host its preset does not list in file_hosts (§5.1:
// Central and Google redirect nothing, the Plugin Portal redirects its
// artifacts to plugins-artifacts.gradle.org and everything else to
// repo.maven.apache.org, and this is where a host that starts redirecting
// elsewhere shows).
//
// The repos are catalogue entries that exist only when a configuration
// lists them, so this case runs the binary with a configuration of its own,
// all listed by their bare names, on ports of its own. The clients are the
// matrix's Maven 3.9 on JDK 21 and Gradle 9 images, configured by the
// guides' own snippets as the instance serves them at /_guides/<repo>/<env>:
// settings.xml in ~/.m2, the init script in ~/.gradle/init.d.

// mavenLiveRepos are the repos of maven spec §5.1, each with its preset.
var mavenLiveRepos = []struct{ repo, preset string }{
	{"maven-central", "repo1.maven.org"},
	{"google", "dl.google.com-maven"},
	{"gradle-plugins", "plugins.gradle.org"},
}

// What the case resolves: a small artifact of Central's (the one the maven
// guide's check fetches), a small jar of Google's, and a Gradle plugin of
// the Portal's whose own dependencies the Portal redirects to Central.
const (
	mavenLiveArtifact = "org.apache.commons:commons-lang3:3.17.0"
	mavenLiveGoogle   = "androidx.annotation:annotation:1.3.0"
	mavenLivePlugin   = "com.github.ben-manes.versions"
	mavenLivePluginV  = "0.52.0"
)

func TestLiveMaven(t *testing.T) {
	requireDocker(t)
	requireMavenHosts(t)
	cfgPath, cfg := mavenConfig(t)
	in := launch(t, binary(t), "--config", cfgPath)
	if in == nil {
		return
	}

	t.Run("maven", func(t *testing.T) {
		settings := in.servedSnippet(t, "maven-central", "maven", "settings.xml")
		ref := matrixImage(t, "maven-39-jdk21")
		pull(t, "maven", ref)
		// Google's repository is asked for by its usual id, google, which
		// the settings file mirrors to the google repo.
		script := "set -e\nmkdir -p /root/.m2\n" +
			"cat > /root/.m2/settings.xml <<'KM_SETTINGS'\n" + settings + "\nKM_SETTINGS\n" +
			"cd /tmp\n" +
			"mvn -B dependency:get -Dartifact=" + mavenLiveArtifact + "\n" +
			"mvn -B dependency:get -Dartifact=" + mavenLiveGoogle +
			" -DremoteRepositories=google::default::https://maven.google.com/\n" +
			"echo KM-OK\n"
		cold := in.metrics(t)
		out := in.mavenRun(t, ref, script)
		t.Logf("%s", tail(out, 15))
		if fetched := upstreamBytes(in.metrics(t)) - upstreamBytes(cold); fetched == 0 {
			t.Errorf("the cold run fetched nothing from the upstreams: it did not go through the mirror")
		}
		// Warm: a fresh container asks for the same, and every file is in
		// the store; nothing but metadata may come from the upstreams.
		before := in.metrics(t)
		in.mavenRun(t, ref, script)
		after := in.metrics(t)
		if got := upstreamBytes(after) - upstreamBytes(before); got > maxWarmUpstreamBytes {
			t.Errorf("the warm run pulled %s from the upstreams, and every file was in the store.\nbefore: %v\nafter: %v",
				humanBytes(got), byClass(before), byClass(after))
		}
		if got := hits(after) - hits(before); got < 10 {
			t.Errorf("the warm run produced %.0f hits: it did not go through the mirror", got)
		}
	})

	t.Run("gradle", func(t *testing.T) {
		initScript := in.servedSnippet(t, "maven-central", "gradle", "init.gradle.kts")
		ref := matrixImage(t, "gradle-9-jdk21")
		pull(t, "gradle", ref)
		build := fmt.Sprintf(`plugins {
    java
    id(%q) version %q
}

repositories {
    mavenCentral()
    google()
}

dependencies {
    implementation(%q)
    implementation(%q)
}

tasks.register("kmResolve") {
    val files = configurations.runtimeClasspath
    doLast { files.get().forEach { println("KM-RESOLVED " + it.name) } }
}
`, mavenLivePlugin, mavenLivePluginV, mavenLiveArtifact, mavenLiveGoogle)
		script := "set -e\nmkdir -p /root/.gradle/init.d /tmp/proj\n" +
			"cat > /root/.gradle/init.d/kissmirror.init.gradle.kts <<'KM_INIT'\n" + initScript + "\nKM_INIT\n" +
			"cd /tmp/proj\n" +
			"echo 'rootProject.name = \"live\"' > settings.gradle.kts\n" +
			"cat > build.gradle.kts <<'KM_BUILD'\n" + build + "KM_BUILD\n" +
			"gradle -q --no-daemon kmResolve\n" +
			// The plugin applied adds its task: the plugin resolved.
			"gradle -q --no-daemon tasks --all | grep -q '^dependencyUpdates' && echo KM-PLUGIN-APPLIED\n" +
			"echo KM-OK\n"
		out := in.mavenRun(t, ref, script)
		t.Logf("%s", tail(out, 15))
		for _, want := range []string{"KM-RESOLVED commons-lang3-3.17.0.jar", "KM-RESOLVED annotation-1.3.0.jar", "KM-PLUGIN-APPLIED"} {
			if !strings.Contains(out, want) {
				t.Errorf("the build did not print %q", want)
			}
		}
		for _, bad := range []string{"plugins.gradle.org", "repo.maven.apache.org", "dl.google.com"} {
			if strings.Contains(out, bad) {
				t.Errorf("Gradle named %s: a request went around the mirror", bad)
			}
		}
	})

	for _, r := range mavenLiveRepos {
		t.Run("redirects/"+r.repo, func(t *testing.T) { in.assertMavenRepo(t, cfg.Repo(r.repo)) })
	}
}

// mavenConfig writes the configuration of the maven case: the three
// catalogue repos listed by their bare names (defaults first-run spec
// §2.1), so that the catalogue's definitions are what runs.
func mavenConfig(t *testing.T) (string, *config.Config) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "listen: \"0.0.0.0:0\"\nadmin_listen: \"127.0.0.1:0\"\ndata: %q\nshutdown_drain: 0s\nrepos:\n", t.TempDir())
	for _, r := range mavenLiveRepos {
		fmt.Fprintf(&b, "  %s:\n", r.repo)
	}
	p := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(config.Options{Path: p})
	if err != nil {
		t.Fatalf("the maven case's configuration: %v", err)
	}
	for _, r := range mavenLiveRepos {
		if repo := cfg.Repo(r.repo); repo == nil || repo.Format != config.FormatMaven || repo.Upstreams[0].Preset != r.preset {
			t.Fatalf("%s is not the built-in maven repo on %s: %+v", r.repo, r.preset, repo)
		}
	}
	return p, cfg
}

// mavenRun runs one script in a fresh container of the image.
func (in *instance) mavenRun(t *testing.T, ref, script string) string {
	t.Helper()
	args := append([]string{"run", "--rm", "-i"}, in.netArgs...)
	args = append(args, "--entrypoint", "/bin/sh", ref, "-s")
	ctx, cancel := context.WithTimeout(context.Background(), perStep)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Stdin = strings.NewReader(script)
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("timed out after %s:\n%s", perStep, tail(out.String(), 40))
	}
	if err != nil || !strings.Contains(out.String(), "KM-OK") {
		t.Fatalf("%v:\n%s", err, tail(out.String(), 60))
	}
	for _, bad := range []string{"[ERROR]", "Checksum validation failed", "BUILD FAILURE"} {
		if strings.Contains(out.String(), bad) {
			t.Errorf("the client said %q:\n%s", bad, tail(out.String(), 60))
		}
	}
	return out.String()
}

// assertMavenRepo checks what the mirror holds for a repo after the cases:
// a file at least, and for every file it stored but maven-metadata.xml, the
// upstream's own answer to that path, asked with redirects not followed. A
// redirect must go to one of the preset's file_hosts (spec §5.1), which
// `kissmirror presets` prints for the egress firewall.
func (in *instance) assertMavenRepo(t *testing.T, repo *config.Repo) {
	t.Helper()
	if repo == nil {
		t.Fatal("no such repo in the configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := admin.New(in.admin).Objects(ctx, admin.ObjectsQuery{Repo: repo.Name, Walk: true})
	if err != nil {
		t.Fatalf("admin objects of %s: %v", repo.Name, err)
	}
	noRedirect := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	up := repo.Upstreams[0]
	var files, redirected int
	for _, o := range res.Objects {
		if path.Base(o.Key) == "maven-metadata.xml" {
			continue
		}
		files++
		u := up.URL + o.Key
		resp, err := noRedirect.Head(u)
		if err != nil {
			t.Errorf("HEAD %s: %v", u, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			continue
		}
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil || !slices.Contains(up.FileHosts, loc.Hostname()) {
			t.Errorf("%s redirects (%d to %s) to a host not in the preset's file_hosts %v",
				u, resp.StatusCode, redactQuery(resp.Header.Get("Location")), up.FileHosts)
			continue
		}
		redirected++
	}
	if files == 0 {
		t.Errorf("%s holds no file: nothing went through it (%d objects)", repo.Name, len(res.Objects))
	}
	if len(up.FileHosts) > 0 && redirected == 0 {
		t.Errorf("%s's upstream redirected none of %d files, and its preset lists file_hosts %v", repo.Name, files, up.FileHosts)
	}
	t.Logf("%s: %d objects, %d files, %d redirected to its file_hosts", repo.Name, len(res.Objects), files, redirected)
}

// requireMavenHosts skips the case when the upstreams cannot be reached.
func requireMavenHosts(t *testing.T) {
	t.Helper()
	c := &http.Client{Timeout: 15 * time.Second}
	for _, u := range []string{
		"https://repo1.maven.org/maven2/org/apache/commons/commons-lang3/3.17.0/commons-lang3-3.17.0.pom",
		"https://dl.google.com/dl/android/maven2/androidx/annotation/annotation/1.3.0/annotation-1.3.0.pom",
		"https://plugins.gradle.org/m2/com/github/ben-manes/versions/com.github.ben-manes.versions.gradle.plugin/0.52.0/com.github.ben-manes.versions.gradle.plugin-0.52.0.pom",
	} {
		req, err := http.NewRequest(http.MethodHead, u, nil)
		if err != nil {
			t.Fatal(err)
		}
		// Maven Central answers 429 to Go's default User-Agent (checked on
		// 2026-09-26); the mirror sends its own, and so does the probe.
		req.Header.Set("User-Agent", "kissmirror-live-test")
		resp, err := c.Do(req)
		if err != nil {
			skipOrFail(t, fmt.Sprintf("%s is not reachable: %v", u, err))
			return
		}
		resp.Body.Close()
		if resp.StatusCode >= 400 {
			skipOrFail(t, fmt.Sprintf("%s answered %d", u, resp.StatusCode))
			return
		}
	}
}
