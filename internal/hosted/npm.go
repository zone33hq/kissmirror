package hosted

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The hosted side of npm (hosted spec §8.3, Plan R). A tarball of a hosted
// npm repo is stored under the key <name>/-/<unscoped>-<version>.tgz (Plan R
// ruling R1), the proxy's tarball key shape: the package is the part before
// "/-/", which keeps a scope whole (@corp/lib), and "-" is no name npm
// allows, so no other package's keys start there. Its record carries the
// package as its package and the canonical SemVer version as its version.
// This package parses neither the tarball nor the manifest: the npm format
// does, and hosted reads the key's package and the index's version column.
// A version is one unit, "<package>@<version>" (ruling R13), and its
// dist-tags are pointers of the kind store.RecordDistTags, whose scope is
// the package (ruling R9).

// npmSep separates an npm key's package from its file.
const npmSep = "/-/"

// maxNPMName is the longest npm package name (validate-npm-package-name).
const maxNPMName = 214

// npmPackageName reports whether pkg has the shape of an npm package name
// as a key holds it: "name" or "@scope/name", each segment non-empty, not
// "." or "..", no "@" but the scope's, at most 214 bytes in all. The npm format checks the rest of
// npm's rules before it writes a key; this is what the hosted package needs
// to tell a package from a path.
func npmPackageName(pkg string) bool {
	if pkg == "" || len(pkg) > maxNPMName || strings.Contains(pkg[1:], "@") {
		return false
	}
	segs := strings.Split(pkg, "/")
	switch {
	case len(segs) == 1:
		if strings.HasPrefix(pkg, "@") {
			return false
		}
	case len(segs) == 2:
		if !strings.HasPrefix(segs[0], "@") || len(segs[0]) < 2 || strings.HasPrefix(segs[1], "@") {
			return false
		}
	default:
		return false
	}
	for _, s := range segs {
		if s == "" || s == "." || s == ".." || s == "-" {
			return false
		}
	}
	return true
}

// npmPackage is the package of a key <name>/-/<file>, and false for any
// other key: a file with no "/" of its own, a name of npm's shape.
func npmPackage(key string) (string, bool) {
	i := strings.Index(key, npmSep)
	if i < 0 {
		return "", false
	}
	pkg, file := key[:i], key[i+len(npmSep):]
	if file == "" || strings.Contains(file, "/") || !npmPackageName(pkg) {
		return "", false
	}
	return pkg, true
}

// NPMKey is the key of a version's tarball in a hosted npm repo (Plan R
// ruling R1): <name>/-/<unscoped>-<version>.tgz, @corp/lib 1.0.0 is
// @corp/lib/-/lib-1.0.0.tgz. The served tarball URL is the same path under
// the repo.
func NPMKey(pkg, version string) string {
	unscoped := pkg
	if i := strings.LastIndexByte(pkg, '/'); i >= 0 {
		unscoped = pkg[i+1:]
	}
	return pkg + npmSep + unscoped + "-" + version + ".tgz"
}

// NPMUnit is the name of an npm retention unit (Plan R ruling R13): one
// version, "<package>@<version>", @corp/lib@1.2.3. Holds, releases,
// deprecations, unit deletes, tombstone removals and the retention plan name
// units by it.
func NPMUnit(pkg, version string) string { return pkg + "@" + version }

// SplitNPMUnit splits a unit name at its last "@" (Plan R ruling R13), so
// that a scope's "@" stays with the package: @corp/lib@1.2.3 is @corp/lib
// and 1.2.3. It is false for a name with no version, or no package of npm's
// shape.
func SplitNPMUnit(unit string) (pkg, version string, ok bool) {
	i := strings.LastIndexByte(unit, '@')
	if i <= 0 {
		return "", "", false
	}
	pkg, version = unit[:i], unit[i+1:]
	if version == "" || strings.ContainsAny(version, "/@") || !npmPackageName(pkg) {
		return "", "", false
	}
	return pkg, version, true
}

// npmUnits is npm's unit source (hosted spec §9.1, Plan R ruling R13): a
// unit is a version, named "<package>@<version>", matched by its version,
// kept_last per package. It is protected while a hold is on it, then while a
// dist-tag points to it (hosted spec §9.2: "dist-tag: latest" first), and its
// state is its record's, deprecated or none.
type npmUnits struct{ ix Index }

func (n npmUnits) Units(ctx context.Context, repo *config.Repo) ([]Unit, error) {
	ps, err := n.ix.Pointers(repo.Name, store.RecordDistTags, "")
	if err != nil {
		return nil, fmt.Errorf("hosted: %w", err)
	}
	// The dist-tags of each version, by unit name.
	tags := map[string][]string{}
	for _, p := range ps {
		name := NPMUnit(p.Scope, p.Target)
		tags[name] = append(tags[name], p.Name)
	}
	units := map[string]*Unit{}
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := n.ix.HostedRows(repo.Name, after, unitPage)
		if err != nil {
			return nil, fmt.Errorf("hosted: %w", err)
		}
		for _, row := range rows {
			addNPMRow(units, repo.Name, row)
		}
		if len(rows) < unitPage {
			break
		}
		after = rows[len(rows)-1].Key
	}
	out := make([]Unit, 0, len(units))
	for name, u := range units {
		protectTagged(u, tags[name])
		out = append(out, *u)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// Unit finds one version by its unit name, reading only its package's rows
// and the dist-tags that point to its version.
func (n npmUnits) Unit(ctx context.Context, repo *config.Repo, name string) (Unit, error) {
	pkg, version, ok := SplitNPMUnit(name)
	if !ok {
		return Unit{}, fmt.Errorf("%w: %s (an npm unit is <package>@<version>)", ErrNotFound, name)
	}
	units := map[string]*Unit{}
	err := eachPackageRow(ctx, n.ix, repo.Name, pkg+npmSep, func(row index.Row) error {
		if row.Version == version {
			addNPMRow(units, repo.Name, row)
		}
		return nil
	})
	if err != nil {
		return Unit{}, err
	}
	u, ok := units[name]
	if !ok {
		return Unit{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	ps, err := n.ix.PointersTo(repo.Name, store.RecordDistTags, version)
	if err != nil {
		return Unit{}, fmt.Errorf("hosted: %w", err)
	}
	var tags []string
	for _, p := range ps {
		if p.Scope == pkg {
			tags = append(tags, p.Name)
		}
	}
	protectTagged(u, tags)
	return *u, nil
}

// addNPMRow adds one tarball to its version's unit. A row whose key is no
// tarball of a package, or that has no version, is nothing the npm format
// writes, and retention leaves it alone.
func addNPMRow(units map[string]*Unit, repo string, row index.Row) {
	pkg, ok := npmPackage(row.Key)
	if !ok || row.Version == "" {
		return
	}
	name := NPMUnit(pkg, row.Version)
	at := row.PublishedAt
	if at.IsZero() {
		at = row.FetchedAt
	}
	u := units[name]
	if u == nil {
		u = &Unit{Name: name, Match: row.Version, Group: pkg, Time: at, State: row.State}
		units[name] = u
	}
	if at.Before(u.Time) {
		u.Time = at
	}
	u.LastUse = later(u.LastUse, row.LastAccess)
	u.Size += row.Size
	u.Keys = append(u.Keys, UnitKey{ID: store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: row.Key},
		SHA256: row.SHA256, PublishedAt: row.PublishedAt})
	if row.Hold != "" && u.Protected == "" {
		u.Protected = "hold: " + row.Hold
	}
}

// protectTagged protects a version that dist-tags point to (hosted spec
// §9.2), unless a hold already does: "dist-tag: latest", or "dist-tags:
// latest, next", latest first, then the others in order.
func protectTagged(u *Unit, tags []string) {
	if len(tags) == 0 || u.Protected != "" {
		return
	}
	u.Protected = tagReason(tags)
}

// tagReason says which dist-tags point to a version, latest first.
func tagReason(tags []string) string {
	tags = append([]string(nil), tags...)
	sort.Slice(tags, func(a, b int) bool {
		if (tags[a] == npmLatest) != (tags[b] == npmLatest) {
			return tags[a] == npmLatest
		}
		return tags[a] < tags[b]
	})
	if len(tags) == 1 {
		return "dist-tag: " + tags[0]
	}
	return "dist-tags: " + strings.Join(tags, ", ")
}

// npmLatest is the dist-tag npm installs a bare name from (Plan R ruling R9).
const npmLatest = "latest"

// npmTarget is npm's PointerTarget (hosted spec §11): a dist-tag's version
// is there when its tarball's key holds a readable object whose record
// names that version.
func (s *Service) npmTarget(ctx context.Context, repo *config.Repo, p index.Pointer) (bool, error) {
	if !npmPackageName(p.Scope) || p.Target == "" {
		return false, nil
	}
	id, err := hostedID(repo.Name, NPMKey(p.Scope, p.Target))
	if err != nil {
		return false, nil
	}
	m, err := s.d.Store.Stat(ctx, id)
	switch {
	case err == nil:
		return m.Record != nil && m.Record.Version == p.Target, nil
	case errors.Is(err, store.ErrUnreadable):
		return false, &UnreadableError{Key: id.Key}
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrNotDescribed):
		return false, nil
	}
	return false, fmt.Errorf("hosted: %w", err)
}

// NPMVersionLess reports whether a precedes b in SemVer 2.0 precedence (Plan
// R ruling R9): the release numerically, then a pre-release before its
// release, pre-release identifiers numerically when both are numbers, a
// number before a word, words in ASCII order, fewer identifiers first. Build
// metadata is ignored. A version that is not SemVer precedes every one that
// is, and two such compare as strings: a hosted npm repo stores canonical
// versions only (ruling R3), so neither is ever latest.
func NPMVersionLess(a, b string) bool {
	va, oka := parseNPMVersion(a)
	vb, okb := parseNPMVersion(b)
	switch {
	case !oka && !okb:
		return a < b
	case !oka || !okb:
		return !oka
	}
	for i := range va.release {
		if c := compareNumeric(va.release[i], vb.release[i]); c != 0 {
			return c < 0
		}
	}
	switch {
	case len(va.pre) == 0 || len(vb.pre) == 0:
		return len(va.pre) > 0 && len(vb.pre) == 0
	}
	for i := 0; i < len(va.pre) && i < len(vb.pre); i++ {
		x, y := va.pre[i], vb.pre[i]
		nx, ny := allDigits(x), allDigits(y)
		switch {
		case nx && ny:
			if c := compareNumeric(x, y); c != 0 {
				return c < 0
			}
		case nx != ny:
			return nx
		case x != y:
			return x < y
		}
	}
	return len(va.pre) < len(vb.pre)
}

// NPMPrerelease reports whether a SemVer version is a pre-release: latest
// goes to a release first (Plan R ruling R9).
func NPMPrerelease(v string) bool {
	p, ok := parseNPMVersion(v)
	return ok && len(p.pre) > 0
}

// npmVersion is a SemVer 2.0 version, split.
type npmVersion struct {
	release [3]string
	pre     []string
}

// parseNPMVersion splits a SemVer 2.0 version: three numbers without
// leading zeros, then an optional pre-release of dot-separated identifiers
// of [0-9A-Za-z-] (a number without leading zeros), then optional build
// metadata, which is dropped.
func parseNPMVersion(v string) (npmVersion, bool) {
	var p npmVersion
	if i := strings.IndexByte(v, '+'); i >= 0 {
		v = v[:i]
	}
	core, pre, hasPre := strings.Cut(v, "-")
	nums := strings.Split(core, ".")
	if len(nums) != 3 {
		return p, false
	}
	for i, n := range nums {
		if !allDigits(n) || len(n) > 1 && n[0] == '0' {
			return p, false
		}
		p.release[i] = n
	}
	if hasPre {
		for _, id := range strings.Split(pre, ".") {
			if id == "" || strings.Trim(id, "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-") != "" ||
				allDigits(id) && len(id) > 1 && id[0] == '0' {
				return p, false
			}
			p.pre = append(p.pre, id)
		}
	}
	return p, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

// compareNumeric compares two numbers without leading zeros, of any length.
func compareNumeric(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}
