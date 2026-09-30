package hosted

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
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
		// A unit is made of keys, versions, states and times: the rows
		// without their summaries (Plan R ruling R34).
		rows, err := n.ix.HostedRowsBare(repo.Name, after, unitPage)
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
	err := eachPackageRowBare(ctx, n.ix, repo.Name, pkg+npmSep, func(row index.Row) error {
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
		if row.State != "" {
			u.StateReason = row.StateReason
		}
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

// protectTagged gives a version the dist-tags that point to it, latest
// first, and protects it by them (hosted spec §9.2), unless a hold already
// does: "dist-tag: latest", or "dist-tags: latest, next", latest first, then
// the others in order.
func protectTagged(u *Unit, tags []string) {
	if len(tags) == 0 {
		return
	}
	u.Tags = sortTags(tags)
	if u.Protected == "" {
		u.Protected = tagReason(u.Tags)
	}
}

// sortTags is a copy of dist-tags in the order the operators read them:
// latest first, then the others in order.
func sortTags(tags []string) []string {
	tags = append([]string(nil), tags...)
	sort.Slice(tags, func(a, b int) bool {
		if (tags[a] == npmLatest) != (tags[b] == npmLatest) {
			return tags[a] == npmLatest
		}
		return tags[a] < tags[b]
	})
	return tags
}

// tagReason says which dist-tags point to a version, latest first.
func tagReason(tags []string) string {
	tags = sortTags(tags)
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

// npmSameVersion is npm's version identity (Plan R ruling R3): another key
// of the package names the same version when the two keys are equal under
// ASCII case folding (strings.ToLower), which, the package's prefix being
// the same, is the versions being equal so: 1.0.0-RC.1 is 1.0.0-rc.1, whose
// tarballs are one file on a case-insensitive filesystem. Publish asks it of
// every other key of an npm package, rows and tombstones, under the lock.
func npmSameVersion(key string) func(string) bool {
	folded := strings.ToLower(key)
	return func(other string) bool { return strings.ToLower(other) == folded }
}

// FoldedVersion reports whether key, a tarball key of an npm repo, equals
// another key of its package, a stored or a deleted version, only under
// ASCII case folding (Plan R final review M4): 1.0.0-RC.1 when 1.0.0-rc.1
// is or was published. Such a key is no version of the package: a
// case-insensitive filesystem finds the other version's files there, whose
// sidecar names the other key, and which a dist-tag add or a delete would
// otherwise answer as unreadable (409) rather than as not published. It
// reads the package's rows and tombstones from the index, before the
// store: ErrIndexNotReady while the index cannot answer. A key of another
// format, or of no package, is no fold.
func (s *Service) FoldedVersion(ctx context.Context, repo *config.Repo, key string) (bool, error) {
	if repo == nil || repo.Format != config.FormatNPM {
		return false, nil
	}
	pkg := PackageOf(repo, key)
	if pkg == "" {
		return false, nil
	}
	other, _, err := s.sameFile(ctx, repo, key, pkg, npmSameVersion(key))
	if err != nil {
		return false, err
	}
	return other != "", nil
}

// LatestOf picks, among the versions a package has left, the one npm's
// latest moves to when the version it pointed to goes: "" for none (Plan R
// ruling R9). The version order is the format's (SemVer 2.0, the highest
// release before any pre-release), which the hosted package does not know:
// the npm format registers its own with SetLatestOf when it is built.
type LatestOf func(versions []string) string

// SetLatestOf registers a format's LatestOf. A format with dist-tags and no
// LatestOf cannot move latest: a delete of the version latest points to is
// ErrInternal, and nothing is deleted.
func (s *Service) SetLatestOf(format string, fn LatestOf) {
	s.latestMu.Lock()
	defer s.latestMu.Unlock()
	s.latestOf[format] = fn
}

// latestOfFormat is the LatestOf a format registered, nil for none.
func (s *Service) latestOfFormat(format string) LatestOf {
	s.latestMu.RLock()
	defer s.latestMu.RUnlock()
	return s.latestOf[format]
}
