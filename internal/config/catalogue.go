package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sync"

	"go.yaml.in/yaml/v3"
)

// CatalogueEntry is one built-in repo of the embedded catalogue (defaults
// first-run spec §2.2): a definition that exists on an instance only once
// its name is listed under repos:.
type CatalogueEntry struct {
	Name   string
	Format string
	// Note is the one line that says when to use the repo.
	Note string
	// Extra marks a specialist entry (the GPU and AI stacks): a format
	// selection of `init` leaves it out, and a user adds it by name
	// (defaults spec §11.2). Like Note, it describes the entry and is no
	// setting of a listed repo.
	Extra bool
	// Upstreams are resolved as a listed repo would get them: presets
	// expanded, URLs ending in "/".
	Upstreams []*Upstream
}

// rawDefaults is the shape of the embedded defaults: a configuration file
// plus the catalogue, which only the defaults may hold. The user's text is
// checked against rawConfig alone, so a catalogue: there is an unknown key
// even without the sentence load gives it first.
type rawDefaults struct {
	rawConfig `yaml:",inline"`
	Catalogue map[string]*rawCatalogueEntry `yaml:"catalogue"`
}

// rawCatalogueEntry is a repo definition with its note and its extra mark.
// They live here and not on rawRepo, so that a note: or an extra: under the
// user's repos: stays an unknown key: they describe a built-in repo, they
// are not settings of one.
type rawCatalogueEntry struct {
	rawRepo `yaml:",inline"`
	Note    string `yaml:"note"`
	Extra   bool   `yaml:"extra"`
}

// embedded is what the embedded defaults say once parsed: the catalogue,
// its formats and the demo set.
type embedded struct {
	entries []CatalogueEntry
	formats []string // distinct, in the order of their first entry
	demo    []string // the defaults' repos:, in their order
}

// parsed parses the embedded defaults once. The defaults are part of the
// binary, so an entry that does not resolve is a bug of the build, not an
// input to report: TestCatalogue proves they do.
var parsed = sync.OnceValue(func() embedded {
	e, err := parseCatalogue(defaultsYAML)
	if err != nil {
		panic("config: the embedded catalogue: " + err.Error())
	}
	return e
})

// Catalogue returns the embedded catalogue in the order the defaults list
// it. The slice is the caller's own; the upstreams it points to are shared
// and must not be changed.
func Catalogue() []CatalogueEntry { return slices.Clone(parsed().entries) }

// CatalogueFormats returns the catalogue's formats, each once, in the order
// of their first entry: how `presets` and `init` group the entries, and
// what their errors list as valid.
func CatalogueFormats() []string { return slices.Clone(parsed().formats) }

// parseCatalogue resolves every entry of the defaults' catalogue: through the
// presets, exactly as a listed repo is resolved. The order is the file's,
// read from the node, since a Go map has none.
func parseCatalogue(defaults []byte) (embedded, error) {
	var out embedded
	root, err := parseRoot(defaults)
	if err != nil {
		return out, err
	}
	var raw rawDefaults
	if err := root.Decode(&raw); err != nil {
		return out, err
	}
	for _, name := range mapKeys(mapGet(root, "catalogue")) {
		e := raw.Catalogue[name]
		if e == nil || e.Note == "" {
			return out, fmt.Errorf("catalogue.%s: a definition and a note are required", name)
		}
		// Every catalogue entry is a proxy repo: a hosted repo is the
		// operator's own, and a type here would be merged under it.
		if e.Type != "" {
			return out, fmt.Errorf("catalogue.%s.type: a catalogue entry is a proxy repo and has no type", name)
		}
		repo, err := resolveRepo(name, &e.rawRepo, 0, raw.Presets, os.LookupEnv)
		if err != nil {
			return out, err
		}
		out.entries = append(out.entries, CatalogueEntry{Name: name, Format: repo.Format, Note: e.Note, Extra: e.Extra, Upstreams: repo.Upstreams})
		if !slices.Contains(out.formats, repo.Format) {
			out.formats = append(out.formats, repo.Format)
		}
	}
	if len(out.entries) == 0 {
		return out, errors.New("no catalogue: key")
	}
	// A format whose entries were all extra would select none of them, and
	// `init` would write a repos: with every line commented out, which
	// loads as the demo set (spec §2.1, §11.2).
	for _, f := range out.formats {
		if !slices.ContainsFunc(out.entries, func(e CatalogueEntry) bool { return e.Format == f && !e.Extra }) {
			return out, fmt.Errorf("catalogue: every entry of the format %s is extra; a format selection would select none", f)
		}
	}
	out.demo = mapKeys(mapGet(root, "repos"))
	return out, nil
}

// checkRemovedKeys refuses the top-level keys a configuration file can no
// longer hold. It runs before the unknown-key check, so that a file written
// for an earlier version is told what changed and what to write instead,
// not that a key is unknown (spec §2.2, §2.3).
func checkRemovedKeys(uroot *yaml.Node) error {
	if mapIndex(uroot, "catalogue") >= 0 {
		return errors.New("catalogue: the built-in repo catalogue cannot be defined in a configuration file")
	}
	if mapIndex(uroot, "builtin_repos") >= 0 {
		return errors.New("builtin_repos: removed; list the repos you want under repos: (kissmirror presets shows them)")
	}
	return nil
}

// expandCatalogue replaces every repo of the merged repos: whose name is a
// catalogue entry with the entry's definition, the repo's own fields merged
// over it key by key (spec §2.1). A bare name (a null) is the entry as it
// is. A format of the user's that differs from the entry's is refused: the
// merge would keep the entry's upstreams, and the error would then be about
// a preset the user never wrote. It returns the catalogue's names in order,
// which resolve uses to mark the built-in repos and to hint at a mistyped
// one.
func expandCatalogue(repos, cat *yaml.Node) ([]string, error) {
	names := mapKeys(cat)
	for i := 0; repos != nil && repos.Kind == yaml.MappingNode && i+1 < len(repos.Content); i += 2 {
		name := repos.Content[i].Value
		entry := mapGet(cat, name)
		if entry == nil {
			continue
		}
		value := repos.Content[i+1]
		// A hosted repo (or any type but proxy) of a catalogue name is the
		// operator's own repo: the entry is ignored, neither merged nor
		// compared, and resolve does not mark the repo built-in (hosted spec
		// §4, defaults spec §2.3).
		if t := mapGet(value, "type"); t != nil && !isNull(t) && t.Value != "" && t.Value != TypeProxy {
			continue
		}
		// A tunnel repo of a catalogue name is the same: it holds no
		// upstream, so the entry's must not be merged into it (tunnel spec
		// §4.3).
		if f := mapGet(value, "format"); f != nil && f.Value == FormatTunnel {
			continue
		}
		mapDelete(entry, "note")
		mapDelete(entry, "extra")
		if f, g := mapGet(value, "format"), mapGet(entry, "format"); f != nil && !isNull(f) && f.Value != "" && g != nil && f.Value != g.Value {
			return nil, fmt.Errorf("repos.%s: format %s differs from the built-in repo %s (%s); give your own repo another name", name, f.Value, name, g.Value)
		}
		if !isNull(value) {
			entry = mergeNodes(entry, value)
		}
		repos.Content[i+1] = entry
	}
	return names, nil
}

// checkReposShape refuses a repos: that is not a mapping. Now that a bare
// name is how a built-in repo is listed, a YAML list of names is the likely
// slip, and it is told what to write rather than what the decoder could not
// do. Like checkRemovedKeys, it runs before the unknown-key check.
func checkReposShape(uroot *yaml.Node) error {
	if v := mapGet(uroot, "repos"); v != nil && !isNull(v) && v.Kind != yaml.MappingNode {
		return errors.New("repos: list each repo as a key (pypi:, docker:), not as a list")
	}
	return nil
}

// catalogueHint is what the error for a name outside the catalogue ends
// with when the name is within two edits of a catalogue name: most likely
// that name, mistyped (spec §2.1). One candidate, the closest; a tie goes to
// the first in catalogue order. The distance may be zero: a name the store
// refuses is compared in lower case, and Docker is docker with a capital.
func catalogueHint(name string, catalogue []string) string {
	best, bestDist := "", 3
	for _, c := range catalogue {
		if d := editDistance(name, c); d < bestDist {
			best, bestDist = c, d
		}
	}
	if best == "" {
		return ""
	}
	return "; did you mean the built-in repo " + best + "?"
}

// editDistance is the Levenshtein distance between a and b: the insertions,
// deletions and substitutions of one byte that turn one into the other. Repo
// names are ASCII (store.ValidateRepo), so bytes are characters.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// mapKeys returns the keys of a mapping node in the file's order.
func mapKeys(m *yaml.Node) []string {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	keys := make([]string, 0, len(m.Content)/2)
	for i := 0; i+1 < len(m.Content); i += 2 {
		keys = append(keys, m.Content[i].Value)
	}
	return keys
}

// EgressHosts is what the entry's upstreams reach: each upstream's hosts in
// turn, without repeats.
func (e CatalogueEntry) EgressHosts() []string {
	var out []string
	for _, u := range e.Upstreams {
		for _, h := range u.EgressHosts() {
			if !slices.Contains(out, h) {
				out = append(out, h)
			}
		}
	}
	return out
}

// EgressHosts is what the upstream reaches: its URL's host, then its
// file_hosts, blob_hosts and token_realms, without repeats, in that order.
// It is the list an operator hands to whoever runs the firewall, so a realm
// on another host (auth.docker.io) is in it: without it, no token, no pull.
func (u *Upstream) EgressHosts() []string {
	var out []string
	add := func(h string) {
		if h != "" && !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	if p, err := url.Parse(u.URL); err == nil {
		add(p.Hostname())
	}
	for _, h := range u.FileHosts {
		add(h)
	}
	for _, h := range u.BlobHosts {
		add(h)
	}
	for _, h := range u.TokenRealms {
		add(h)
	}
	return out
}
