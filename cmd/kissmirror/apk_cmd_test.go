package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jonhicks/kissmirror/internal/config"
)

// `init --formats apk` selects the three apk catalogue entries, with no code of
// their own (apk spec §5.1), and the file loads as serve would load it.
func TestInitFormatsAPK(t *testing.T) {
	code, out, errs := runCLI("init", "--formats", "apk")
	if code != 0 || errs != "" {
		t.Fatalf("code %d, stderr %q", code, errs)
	}
	for _, w := range []string{"\n  alpine:", "\n  wolfi:", "\n  chainguard:"} {
		if !strings.Contains(out, w) {
			t.Errorf("init --formats apk does not select %q:\n%s", w, out)
		}
	}
	cfg, err := config.Load(config.Options{Path: writeConfig(t, out)})
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.ReposLine(); got != "alpine (builtin), chainguard (builtin), wolfi (builtin)" {
		t.Errorf("repos: %s", got)
	}
}

// `presets --format apk` lists the three entries, with their egress hosts:
// apk.cgr.dev's package downloads redirect to Cloudflare R2 (apk spec §5.1).
func TestPresetsFormatAPK(t *testing.T) {
	code, out, _ := runCLI("presets", "--format", "apk")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[1], "apk     alpine") || !strings.HasPrefix(lines[2], "apk     wolfi") ||
		!strings.HasPrefix(lines[3], "apk     chainguard") ||
		!strings.Contains(lines[1], "dl-cdn.alpinelinux.org") || !strings.Contains(lines[2], "packages.wolfi.dev") ||
		!strings.Contains(lines[3], "apk.cgr.dev 9236a389bd48b984df91adc1bc924620.r2.cloudflarestorage.com") {
		t.Errorf("--format apk:\n%s", out)
	}
}

// `client-config` prints each apk guide for a repo, the format being
// registered with the binary.
func TestClientConfigAPK(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kissmirror.yaml")
	if err := os.WriteFile(path, []byte("data: "+dir+"\nrepos:\n  alpine:\n  wolfi:\n  chainguard:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for env, ids := range map[string][]string{
		"alpine":     {"repositories.alpine", "apk.check"},
		"dockerfile": {"dockerfile.alpine"},
		"wolfi":      {"repositories.wolfi"},
		"chainguard": {"repositories.chainguard", "dockerfile.chainguard"},
		"private":    {"repositories.private"},
	} {
		code, out, errs := runCLI("client-config", "alpine", "--env", env, "--config", path, "--host", "http://mirror.example:8080")
		if code != 0 {
			t.Fatalf("%s: code %d, stderr %q", env, code, errs)
		}
		for _, id := range ids {
			if !strings.Contains(out, "["+id+"]") {
				t.Errorf("%s: no snippet %s:\n%s", env, id, out)
			}
		}
	}
}
