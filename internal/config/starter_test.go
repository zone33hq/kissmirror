package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// loadStarter loads what RenderStarter wrote, with serve's validation.
func loadStarter(t *testing.T, text []byte) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kissmirror.yaml")
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(Options{Path: path})
	if err != nil {
		t.Fatalf("the starter does not load: %v\n%s", err, text)
	}
	return cfg
}

// The starter always loads, and resolves to exactly what was selected: for
// every format, every catalogue name and all (defaults first-run spec §4).
// The cases come from the catalogue, so a new entry is covered on the day it
// is added.
func TestEveryStarterLoads(t *testing.T) {
	cat := Catalogue()
	want := map[string][]string{"all": nil}
	for _, e := range cat {
		want[e.Format] = append(want[e.Format], e.Name)
		want["all"] = append(want["all"], e.Name)
	}
	// A name that is also a format (pypi) selects the format.
	for _, e := range cat {
		if _, ok := want[e.Name]; !ok {
			want[e.Name] = []string{e.Name}
		}
	}
	// Mixed items, in any order, repeats counted once.
	want["ghcr,pypi,ghcr"] = []string{"pypi", "ghcr"}
	for item, names := range want {
		t.Run(item, func(t *testing.T) {
			sel, err := SelectStarter(strings.Split(item, ","))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sel.Names, names) {
				t.Fatalf("selected %v, want %v", sel.Names, names)
			}
			cfg := loadStarter(t, RenderStarter(sel, "kissmirror init --formats "+item, "dev"))
			var got []string
			for _, r := range cfg.Repos {
				if !r.Builtin {
					t.Errorf("%s is not built-in", r.Name)
				}
				got = append(got, r.Name)
			}
			wantSorted := slices.Sorted(slices.Values(names))
			if !reflect.DeepEqual(got, wantSorted) {
				t.Errorf("repos %v, want %v", got, wantSorted)
			}
		})
	}
}

// No --formats is the demo set.
func TestStarterDefaultSelection(t *testing.T) {
	sel, err := SelectStarter(nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sel.Names, []string{"pypi", "docker"}) || sel.All {
		t.Fatalf("got %+v", sel)
	}
}

// The file's shape (spec §4): the header, every catalogue entry under its
// format, selected or commented out, the notes aligned, and oci.default_repo
// when an oci selection leaves docker out.
func TestStarterShape(t *testing.T) {
	sel, err := SelectStarter([]string{"pypi", "ghcr", "quay"})
	if err != nil {
		t.Fatal(err)
	}
	out := string(RenderStarter(sel, "kissmirror init --formats pypi,ghcr,quay", "1.2.3"))
	lines := strings.Split(out, "\n")
	if lines[0] != "# KissMirror configuration, written by `kissmirror init --formats pypi,ghcr,quay` (kissmirror 1.2.3)." {
		t.Errorf("header: %q", lines[0])
	}
	for _, want := range []string{
		"\nrepos:\n  # pypi\n  pypi:", "\n  # oci\n  # docker:", "\n  ghcr:", "\n  quay:", "\n  # k8s:",
		"\noci: { default_repo: ghcr }\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the starter lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "all ") {
		t.Errorf("a warning without all:\n%s", out)
	}
	// Every note starts in the same column.
	col := -1
	for _, l := range lines {
		i := strings.Index(l, ":  ")
		if !strings.HasPrefix(l, "  ") || i < 0 {
			continue
		}
		c := i + strings.Index(l[i:], "#")
		if col < 0 {
			col = c
		} else if c != col {
			t.Errorf("the note of %q starts at %d, not %d", l, c, col)
		}
	}
	if col < 0 {
		t.Fatalf("no note found:\n%s", out)
	}
}

// With docker selected, it owns bare /v2/ as the defaults say, and the file
// does not repeat it.
func TestStarterWithDockerWritesNoDefaultRepo(t *testing.T) {
	sel, _ := SelectStarter([]string{"oci"})
	if out := string(RenderStarter(sel, "kissmirror init --formats oci", "dev")); strings.Contains(out, "default_repo") {
		t.Errorf("default_repo written with docker selected:\n%s", out)
	}
}

// all carries the warning, as a comment above repos: (cmd prints it on
// stderr too).
func TestStarterAll(t *testing.T) {
	sel, err := SelectStarter([]string{"oci", "all"})
	if err != nil {
		t.Fatal(err)
	}
	if !sel.All || len(sel.Names) != len(Catalogue()) {
		t.Fatalf("got %+v", sel)
	}
	warning := StarterAllWarning()
	if want := fmt.Sprintf("all %d built-in repos are enabled: each is an anonymous path from this mirror to an upstream; keep the ones you use.", len(Catalogue())); warning != want {
		t.Errorf("warning %q, want %q", warning, want)
	}
	out := string(RenderStarter(sel, "kissmirror init --formats oci,all", "dev"))
	if !strings.Contains(out, "\n# "+warning+"\nrepos:\n") {
		t.Errorf("the warning is not above repos::\n%s", out)
	}
}

// An unknown item, an empty item or an empty list is refused with the valid
// names.
func TestSelectStarterErrors(t *testing.T) {
	for _, items := range [][]string{{}, {""}, {"pypi", ""}, {"npn"}, {"pypi", "Docker"}} {
		_, err := SelectStarter(items)
		if err == nil {
			t.Errorf("%q: want an error", items)
			continue
		}
		for _, want := range []string{
			"formats: pypi, oci, npm, apt, apk, rpm, maven, hf;",
			"repos: pypi, docker, ghcr, quay, gcr, mcr, k8s, ecr-public, npm, debian, debian-security, ubuntu, " +
				"ubuntu-security, ubuntu-ports, docker-ce, microsoft, postgresql, nodesource, ppa, alpine, wolfi, chainguard, " +
				"rocky, almalinux, centos-stream, fedora, epel, oracle, ubi, amazonlinux, " +
				"docker-ce-rpm, microsoft-rpm, postgresql-rpm, nodesource-rpm, hashicorp, maven-central, google, gradle-plugins, " +
				"huggingface;",
			"or all",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %q lacks %q", items, err, want)
			}
		}
	}
}
