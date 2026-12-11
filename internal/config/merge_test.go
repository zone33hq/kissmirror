package config

import (
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func mustRoot(t *testing.T, s string) *yaml.Node {
	t.Helper()
	n, err := parseRoot([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func decodeMap(t *testing.T, n *yaml.Node) map[string]any {
	t.Helper()
	var m map[string]any
	if n != nil {
		if err := n.Decode(&m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestParseRoot(t *testing.T) {
	for _, in := range []string{"", "# only a comment\n", "~\n"} {
		n, err := parseRoot([]byte(in))
		if err != nil || n != nil {
			t.Errorf("parseRoot(%q) = %v, %v; want nil, nil", in, n, err)
		}
	}
	if _, err := parseRoot([]byte("- a\n- b\n")); err == nil {
		t.Error("a list at the top level: want an error")
	}
	if _, err := parseRoot([]byte("a: [unclosed")); err == nil {
		t.Error("broken YAML: want an error")
	}
}

func TestMergeNodes(t *testing.T) {
	dst := mustRoot(t, `
listen: ":8080"
cleanup: { max_size: 0, min_free: 5% }
repos:
  pypi:
    format: pypi
    upstreams: [ { preset: pypi.org } ]
`)
	src := mustRoot(t, `
data: /srv
cleanup: { max_size: 500GiB }
repos:
  pypi:
    upstreams: [ { name: internal }, { preset: pypi.org } ]
  tools:
    format: raw
`)
	got := decodeMap(t, mergeNodes(dst, src))
	want := map[string]any{
		"listen":  ":8080",
		"data":    "/srv",
		"cleanup": map[string]any{"max_size": "500GiB", "min_free": "5%"},
		"repos": map[string]any{
			"pypi": map[string]any{
				"format":    "pypi",
				"upstreams": []any{map[string]any{"name": "internal"}, map[string]any{"preset": "pypi.org"}},
			},
			"tools": map[string]any{"format": "raw"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged:\n%#v\nwant:\n%#v", got, want)
	}
}

// A null in the user's file must not erase the defaults under the key: a
// `cleanup:` whose children are all commented out is a mapping with a null
// value, and it used to switch the disk protection off in silence.
func TestNullNeverOverridesTheDefaults(t *testing.T) {
	cfg, err := loadString(t, "data: /d\ncleanup:\nrepos:\nlisten:\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cleanup.MinFree.Percent != 5 || cfg.Cleanup.At.Hour != 3 {
		t.Errorf("cleanup: %+v", cfg.Cleanup)
	}
	if cfg.Listen != ":8080" {
		t.Errorf("listen: %q", cfg.Listen)
	}
	// A null repos: keeps the demo set, pypi and docker.
	if len(cfg.Repos) != 2 || cfg.Repo("pypi") == nil {
		t.Errorf("repos: %+v", cfg.Repos)
	}
	// A null for a catalogue name is the catalogue's definition as it is.
	cfg, err = loadString(t, "data: /d\nrepos: { pypi: ~ }\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Repos) != 1 || cfg.Repo("pypi") == nil || cfg.Repo("pypi").Upstreams[0].URL != "https://pypi.org/simple/" {
		t.Fatalf("repos: %+v", cfg.Repos)
	}
	// A null for a name the catalogue does not have is a new repo without
	// its definition.
	if _, err := loadString(t, "data: /d\nrepos: { tools: ~ }\n", nil); err == nil ||
		!strings.Contains(err.Error(), "repos.tools: a new repo needs format and upstreams") {
		t.Fatalf("repos: { tools: ~ }: %v", err)
	}
}

func TestMergeNodesNil(t *testing.T) {
	a := mustRoot(t, "a: 1\n")
	if mergeNodes(a, nil) != a || mergeNodes(nil, a) != a || mergeNodes(nil, nil) != nil {
		t.Error("nil handling is wrong")
	}
}

func TestMergeScalarReplacesMap(t *testing.T) {
	got := decodeMap(t, mergeNodes(mustRoot(t, "a: {b: 1}\n"), mustRoot(t, "a: 2\n")))
	if !reflect.DeepEqual(got, map[string]any{"a": 2}) {
		t.Fatalf("got %#v", got)
	}
}

func TestMapHelpers(t *testing.T) {
	m := mustRoot(t, "a: 1\nb: 2\nc: 3\n")
	if mapIndex(m, "b") != 2 || mapIndex(m, "z") != -1 {
		t.Error("mapIndex is wrong")
	}
	if v := mapGet(m, "c"); v == nil || v.Value != "3" {
		t.Error("mapGet is wrong")
	}
	if mapGet(m, "z") != nil || mapGet(nil, "a") != nil {
		t.Error("mapGet of a missing key must be nil")
	}
	mapDelete(m, "b")
	mapDelete(m, "z")
	if got := decodeMap(t, m); !reflect.DeepEqual(got, map[string]any{"a": 1, "c": 3}) {
		t.Fatalf("after delete: %#v", got)
	}
}

// FuzzMerge checks that merging two arbitrary documents never panics and
// that merging nothing changes nothing.
func FuzzMerge(f *testing.F) {
	f.Add([]byte("a: {b: 1}\n"), []byte("a: {c: [1, 2]}\n"))
	f.Add([]byte("repos: {pypi: {enabled: false}}\n"), []byte(""))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		ra, err := parseRoot(a)
		if err != nil {
			t.Skip()
		}
		rb, err := parseRoot(b)
		if err != nil {
			t.Skip()
		}
		if ra != nil && mergeNodes(ra, nil) != ra {
			t.Fatal("merging nil changed the destination")
		}
		mergeNodes(ra, rb)
	})
}
