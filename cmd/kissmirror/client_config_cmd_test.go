package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zone33hq/kissmirror/internal/config"
)

// rawConfigFile writes a configuration with one raw repo and returns its path.
func rawConfigFile(t *testing.T, listen string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf(`listen: %q
data: %q
repos:
  tools:
    format: raw
    upstreams: [{name: up, url: "https://up.example/dist/"}]
`, listen, t.TempDir())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestClientConfigListsEnvironments(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	code, out, errs := runCLI("client-config", "tools", "--config", cfg)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"Guides for tools (raw)", "curl", "wget", "dockerfile", "--env"} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not contain %q:\n%s", want, out)
		}
	}
}

func TestClientConfigPrintsAGuide(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	code, out, errs := runCLI("client-config", "tools", "--env", "curl", "--config", cfg)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{
		"curl\n====",
		"http://127.0.0.1:8080/tools/",
		"[curl]",
		"Pitfalls",
		"Check that traffic goes through KissMirror",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the guide does not contain %q:\n%s", want, out)
		}
	}
}

// --host is what a user behind a reverse proxy passes.
func TestClientConfigHost(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	code, out, _ := runCLI("client-config", "tools", "--env", "curl", "--host", "https://mirror.corp/", "--config", cfg)
	if code != 0 || !strings.Contains(out, "https://mirror.corp/tools/") {
		t.Fatalf("code %d, out %q", code, out)
	}
	// A host with no scheme is plain HTTP, like the listener.
	code, out, _ = runCLI("client-config", "tools", "--env", "curl", "--host", "mirror.corp:9000", "--config", cfg)
	if code != 0 || !strings.Contains(out, "http://mirror.corp:9000/tools/") {
		t.Fatalf("code %d, out %q", code, out)
	}
}

func TestClientConfigErrors(t *testing.T) {
	cfg := rawConfigFile(t, "127.0.0.1:8080")
	if code, _, errs := runCLI("client-config", "nope", "--config", cfg); code != 1 || !strings.Contains(errs, "no repo") {
		t.Errorf("unknown repo: code %d, stderr %q", code, errs)
	}
	if code, _, errs := runCLI("client-config", "tools", "--env", "nope", "--config", cfg); code != 1 || !strings.Contains(errs, "curl") {
		t.Errorf("unknown env: code %d, stderr %q", code, errs)
	}
	for _, args := range [][]string{{"client-config"}, {"client-config", "a", "b"}, {"client-config", "--nope", "x"}} {
		if code, _, _ := runCLI(args...); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// A listen address that binds every interface is not a URL a user can paste.
func TestHostURL(t *testing.T) {
	for _, tc := range []struct{ listen, want string }{
		{":8080", "http://localhost:8080"},
		{"0.0.0.0:8080", "http://localhost:8080"},
		{"[::]:8080", "http://localhost:8080"},
		{"127.0.0.1:8080", "http://127.0.0.1:8080"},
		{"mirror.corp:8080", "http://mirror.corp:8080"},
	} {
		if got := hostURL("", &config.Config{Listen: tc.listen}); got != tc.want {
			t.Errorf("listen %q: %q, want %q", tc.listen, got, tc.want)
		}
	}
	tls := &config.Config{Listen: ":443", TLS: config.TLS{Cert: "c", Key: "k"}}
	if got := hostURL("", tls); got != "https://localhost:443" {
		t.Errorf("with tls: %q", got)
	}
	if got := hostURL("mirror.corp", tls); got != "https://mirror.corp" {
		t.Errorf("--host with tls: %q", got)
	}
}

// The deployment the spec promises: no configuration file at all. The command
// never opens the store, so it must not demand a `data` directory it has no
// flag for (spec §11.2); the built-in pypi repo is what it prints, with the
// default listener turned into a URL a user can paste.
func TestClientConfigWithoutAConfigurationFile(t *testing.T) {
	code, out, errs := runCLI("client-config", "pypi", "--env", "pip")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"pip\n===", "http://localhost:8080/pypi/simple/", "index-url"} {
		if !strings.Contains(out, want) {
			t.Errorf("the pip guide does not contain %q:\n%s", want, out)
		}
	}
	code, out, errs = runCLI("client-config", "pypi")
	if code != 0 {
		t.Fatalf("listing: code %d, stderr %q", code, errs)
	}
	for _, want := range []string{
		"Guides for pypi (pypi)", "pip", "uv", "poetry", "docker", "gitlab-ci", "github-actions", "jenkins",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not contain %q:\n%s", want, out)
		}
	}
}

// The built-in npm repo, listed by its bare name (npm spec §5.1, defaults
// first-run spec §2.1): its listing names the six environments of npm spec
// §9.1, and the npm guide points the registry at the repo's prefix on the
// default listener.
func TestClientConfigNPM(t *testing.T) {
	cfg := writeConfig(t, "repos:\n  npm:\n")
	code, out, errs := runCLI("client-config", "npm", "--env", "npm", "--config", cfg)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, want := range []string{"npm\n===", "registry=http://localhost:8080/npm/", "[npmrc]", "Pitfalls"} {
		if !strings.Contains(out, want) {
			t.Errorf("the npm guide does not contain %q:\n%s", want, out)
		}
	}
	code, out, errs = runCLI("client-config", "npm", "--config", cfg)
	if code != 0 {
		t.Fatalf("listing: code %d, stderr %q", code, errs)
	}
	for _, want := range []string{
		"Guides for npm (npm)", "\n  npm ", "\n  yarn ", "\n  yarn-berry ", "\n  pnpm ", "\n  bun ", "\n  docker ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the listing does not contain %q:\n%s", want, out)
		}
	}
}

// The oci guides are written for the configuration's default repo, which
// takes the bare form of a reference (OCI spec §4.1): with docker and ghcr
// listed, docker is the default and ghcr is named.
func TestClientConfigKnowsTheDefaultRepo(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	body := fmt.Sprintf("listen: \"127.0.0.1:8080\"\ndata: %q\nrepos: { docker: , ghcr: }\n", t.TempDir())
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for repo, want := range map[string]string{
		"docker": "docker pull 127.0.0.1:8080/$IMAGE",
		"ghcr":   "docker pull 127.0.0.1:8080/ghcr/$IMAGE",
	} {
		code, out, errs := runCLI("client-config", repo, "--env", "dockerd", "--config", path)
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("%s: code %d, stderr %q, the guide lacks %q:\n%s", repo, code, errs, want, out)
		}
	}
}

// A tunnel repo has the six guides of tunnel spec §10, and with
// tunnel.listen on every interface the proxy URL is the host the user gave
// (--host) with the tunnel's port, never ":3128" alone.
func TestClientConfigTunnel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	body := fmt.Sprintf(`listen: ":8443"
data: %q
tls: { cert: %q, key: %q }
tunnel:
  listen: ":3128"
repos:
  payments:
    format: tunnel
    hosts: [api.stripe.com]
`, dir, filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem"))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := runCLI("client-config", "payments", "--config", path)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, env := range []string{"curl", "wget", "python", "go", "git", "acme"} {
		if !strings.Contains(out, env) {
			t.Errorf("the listing lacks %q:\n%s", env, out)
		}
	}
	code, out, errs = runCLI("client-config", "payments", "--env", "curl", "--config", path, "--host", "km.internal")
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	if !strings.Contains(out, "curl --proxy https://km.internal:3128 ") || strings.Contains(out, "://:3128") {
		t.Errorf("the curl guide:\n%s", out)
	}
}
