package hosted

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/index"
	"github.com/zone33hq/kissmirror/internal/store"
)

// The hosted side of PyPI (hosted spec §8.2, §9.1). A file of a hosted pypi
// repo is stored under the key files/<project>/<file>, the project
// normalised (PEP 503) by the format before it writes the key, and its
// record carries the project as its package and the normalised PEP 440
// version as its version (Plan Q rulings Q5, Q6). This package parses
// neither: the pypi format does, and hosted only reads the key's project
// segment and the index's version column.

// pypiFiles is the prefix of every key of a hosted pypi repo.
const pypiFiles = "files/"

// pypiProject is the project segment of a key files/<project>/<file>, and
// false for any other key.
func pypiProject(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, pypiFiles)
	if !ok {
		return "", false
	}
	project, file, ok := strings.Cut(rest, "/")
	if !ok || project == "" || file == "" {
		return "", false
	}
	return project, true
}

// PyPIUnit is the name of a PyPI retention unit (Plan Q rulings Q5, Q29):
// a release with all its files, "<project>==<release key>", the project PEP
// 503 normalised and the version's release key (PyPIReleaseKey). version is
// a PEP 440 canonical version, as the record holds it. Holds, releases,
// yanks, unit deletes and the retention plan name units by it.
func PyPIUnit(project, version string) string { return project + "==" + PyPIReleaseKey(version) }

// PyPIReleaseKey is the release key of a PEP 440 canonical version (Plan Q
// rulings Q29, Q37): the version with the trailing ".0" segments of its
// release removed down to two segments, so that the versions PEP 440 calls
// equal, which pip and uv treat as one release (1, 1.0 and 1.0.0; 2.0rc1
// and 2.0.0rc1), have one key, and a key reads like a release (1.0, 2.0rc1,
// 1.2). The epoch, the pre-, post- and dev-release and the local label are
// kept as they are: 1!2.0.0.post1+local.0 is 1!2.0.post1+local.0. The record keeps
// the version as uploaded; units, holds, yanks and the file identity of a
// hosted pypi repo compare release keys. A version that does not start
// with a release is returned unchanged.
func PyPIReleaseKey(version string) string {
	start := 0
	if i := strings.IndexByte(version, '!'); i >= 0 {
		start = i + 1
	}
	end := start
	for end < len(version) {
		c := version[end]
		if isDigit(c) || c == '.' && end+1 < len(version) && isDigit(version[end+1]) && end > start {
			end++
			continue
		}
		break
	}
	release := version[start:end]
	if release == "" {
		return version
	}
	for strings.Count(release, ".") > 1 && strings.HasSuffix(release, ".0") {
		release = strings.TrimSuffix(release, ".0")
	}
	if !strings.Contains(release, ".") {
		release += ".0"
	}
	return version[:start] + release + version[end:]
}

func isDigit(c byte) bool { return '0' <= c && c <= '9' }

// maxProjectFiles bounds the files of one package that a page is rendered
// from (Plan Q ruling Q12), and the files of one release that a unit
// operation reads (Plan Q ruling Q30): the page of a PyPI project or an npm
// package past it cannot be rendered whole (an npm package of more than
// 10,000 versions, Plan R ruling R6), and retention is the remedy, which
// reads no more than one release at a time.
const maxProjectFiles = 10000

// ErrTooManyFiles is a package of a hosted repo with more than 10,000 files,
// whose page Rows refuses to render with some of them missing, or a release
// with more than 10,000, which no unit operation reads whole.
var ErrTooManyFiles = fmt.Errorf("hosted: more than %d files", maxProjectFiles)

// projectRows returns the index rows of one project of a hosted pypi repo,
// ordered by key, at most max of them (ErrTooManyFiles past it).
func projectRows(ctx context.Context, ix Index, repo, project string, max int) ([]index.Row, error) {
	return packageRows(ctx, ix, repo, pypiFiles+project+"/", "the project "+project, max)
}

// packageRows returns the index rows of the keys that start with prefix, one
// package's (packagePrefix), ordered by key, at most max of them
// (ErrTooManyFiles past it, which names what).
func packageRows(ctx context.Context, ix Index, repo, prefix, what string, max int) ([]index.Row, error) {
	var out []index.Row
	err := eachPackageRow(ctx, ix, repo, prefix, func(row index.Row) error {
		if len(out) == max {
			return fmt.Errorf("%w: %s", ErrTooManyFiles, what)
		}
		out = append(out, row)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// eachProjectRow calls fn with each index row of one project of a hosted
// pypi repo, ordered by key: eachPackageRow of its prefix files/<project>/.
func eachProjectRow(ctx context.Context, ix Index, repo, project string, fn func(index.Row) error) error {
	return eachPackageRow(ctx, ix, repo, pypiFiles+project+"/", fn)
}

// eachPackageRow calls fn with each index row whose key starts with prefix,
// ordered by key, a page at a time, so that what the caller keeps is all it
// holds: a unit operation on a project of any size keeps only its release's
// rows (Plan Q ruling Q30). The keys of one package share a prefix
// (packagePrefix: files/<project>/ for pypi, <name>/-/ for npm), and keys
// that share a prefix are contiguous in key order: the first key without it
// ends them. An error of fn stops the walk and is returned.
func eachPackageRow(ctx context.Context, ix Index, repo, prefix string, fn func(index.Row) error) error {
	return eachRowOf(ctx, ix.HostedRows, repo, prefix, fn)
}

// eachPackageRowBare is eachPackageRow without the summaries (Plan R ruling
// R34): a row's Summary is "{}" for a JSON object, "" otherwise. What reads
// only keys, versions and states reads it, so that an npm package's 64 KiB
// summaries are never held a page at a time.
func eachPackageRowBare(ctx context.Context, ix Index, repo, prefix string, fn func(index.Row) error) error {
	return eachRowOf(ctx, ix.HostedRowsBare, repo, prefix, fn)
}

// eachRowOf is eachPackageRow over the rows that page reads.
func eachRowOf(ctx context.Context, page func(repo, afterKey string, limit int) ([]index.Row, error), repo, prefix string, fn func(index.Row) error) error {
	after := prefix
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := page(repo, after, unitPage)
		if err != nil {
			return fmt.Errorf("hosted: %w", err)
		}
		for _, row := range rows {
			if !strings.HasPrefix(row.Key, prefix) {
				return nil
			}
			if err := fn(row); err != nil {
				return err
			}
		}
		if len(rows) < unitPage {
			return nil
		}
		after = rows[len(rows)-1].Key
	}
}

// pypiUnits is PyPI's unit source (hosted spec §9.1, Plan Q rulings Q5,
// Q29): a unit is a release with all its files, the files of the versions
// PEP 440 calls equal, named "<project>==<release key>", matched by its
// release key, kept_last per project. Its time is the earliest
// publish of its files, its last use the latest download of any, and it is
// held when any of its files is (a hold is set on every file of the unit,
// and a file published into a held version since is kept with it). Its
// state is yanked when every file is.
type pypiUnits struct{ ix Index }

func (p pypiUnits) Units(ctx context.Context, repo *config.Repo) ([]Unit, error) {
	units := map[string]*Unit{}
	yanked := map[string]int{}
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := p.ix.HostedRows(repo.Name, after, unitPage)
		if err != nil {
			return nil, fmt.Errorf("hosted: %w", err)
		}
		for _, row := range rows {
			addPyPIRow(units, yanked, repo.Name, row)
		}
		if len(rows) < unitPage {
			break
		}
		after = rows[len(rows)-1].Key
	}
	out := make([]Unit, 0, len(units))
	for name, u := range units {
		if yanked[name] == len(u.Keys) {
			u.State = store.StateYanked
		}
		out = append(out, *u)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out, nil
}

// Unit finds one unit by its name, reading only its project's rows: an
// operation that holds the unit's package lock reads it again, fresh, with
// it. The name's version may be any of the release's spellings (demo==1.0
// finds demo==1).
func (p pypiUnits) Unit(ctx context.Context, repo *config.Repo, name string) (Unit, error) {
	project, version, ok := strings.Cut(name, "==")
	if !ok || project == "" || version == "" || strings.Contains(project, "/") {
		return Unit{}, fmt.Errorf("%w: %s (a pypi unit is <project>==<version>)", ErrNotFound, name)
	}
	name = PyPIUnit(project, version)
	// The project's rows go by a page at a time, and only the release's are
	// kept: an operation on one release of a project of any size needs no
	// more memory than the release's own files (Plan Q ruling Q30).
	units := map[string]*Unit{}
	yanked := map[string]int{}
	key, files := PyPIReleaseKey(version), 0
	err := eachProjectRow(ctx, p.ix, repo.Name, project, func(row index.Row) error {
		if PyPIReleaseKey(row.Version) != key {
			return nil
		}
		if files == maxProjectFiles {
			return fmt.Errorf("%w: the release %s", ErrTooManyFiles, name)
		}
		files++
		addPyPIRow(units, yanked, repo.Name, row)
		return nil
	})
	if err != nil {
		return Unit{}, err
	}
	u, ok := units[name]
	if !ok {
		return Unit{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if yanked[name] == len(u.Keys) {
		u.State = store.StateYanked
	}
	return *u, nil
}

// addPyPIRow adds one file to its unit. A row whose key is not a file of a
// project, or that has no version, is no PyPI file: nothing the pypi format
// writes, and retention leaves it alone.
func addPyPIRow(units map[string]*Unit, yanked map[string]int, repo string, row index.Row) {
	project, ok := pypiProject(row.Key)
	if !ok || row.Version == "" {
		return
	}
	name := PyPIUnit(project, row.Version)
	at := row.PublishedAt
	if at.IsZero() {
		at = row.FetchedAt
	}
	u := units[name]
	if u == nil {
		u = &Unit{Name: name, Match: PyPIReleaseKey(row.Version), Group: project, Time: at}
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
	if row.State == store.StateYanked {
		yanked[name]++
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// errFound stops a walk of the index that found what it looked for.
var errFound = errors.New("found")

// sameFile looks for a key of a package, other than key, that same calls the
// same file (Plan Q ruling Q28): among the rows of the package's objects
// first, then among its tombstones. It returns the key found, "" for none,
// and whether it was deleted. The caller holds the package lock, under
// which every object and tombstone of the package is written, the index
// row and the tombstone row with them. The keys of a package are those of
// its prefix (packagePrefix): files/<project>/ for pypi, where it is a
// file's identity, and <name>/-/ for npm, where it is a version's, the same
// under ASCII case folding (Plan R ruling R3); a format of no packages has
// none.
func (s *Service) sameFile(ctx context.Context, repo *config.Repo, key, pkg string, same func(string) bool) (string, bool, error) {
	prefix, ok := packagePrefix(repo, pkg)
	if !ok {
		return "", false, fmt.Errorf("%w: the upload of %s asks for the same file among a %s repo's packages", ErrInternal, key, repo.Format)
	}
	if !s.IndexReady() {
		return "", false, ErrIndexNotReady
	}
	found := ""
	// The keys only (Plan R ruling R34).
	err := eachPackageRowBare(ctx, s.d.Index, repo.Name, prefix, func(row index.Row) error {
		if row.Key != key && same(row.Key) {
			found = row.Key
			return errFound
		}
		return nil
	})
	switch {
	case errors.Is(err, errFound):
		return found, false, nil
	case err != nil:
		return "", false, err
	}
	after := prefix
	for {
		if err := ctx.Err(); err != nil {
			return "", false, err
		}
		ts, err := s.d.Index.Tombstones(repo.Name, after, unitPage)
		if err != nil {
			return "", false, fmt.Errorf("hosted: %w", err)
		}
		for _, t := range ts {
			if !strings.HasPrefix(t.Key, prefix) {
				return "", false, nil
			}
			if t.Key != key && same(t.Key) {
				return t.Key, true, nil
			}
		}
		if len(ts) < unitPage {
			return "", false, nil
		}
		after = ts[len(ts)-1].Key
	}
}

// inheritance is what a file published into a release takes from it (Plan
// Q ruling Q31): the yank of a release whose files are all yanked (the
// record of one of them, whose State, StateReason, StateAt and StateBy are
// copied), and the hold of a release any of whose files is held.
type inheritance struct {
	yank *store.Record
	hold *store.Hold
}

// releaseState reads the state of the release of version in a package of a
// hosted pypi repo, key left out (Plan Q ruling Q31): the rows of its files,
// then the sidecar of one yanked and of one held, which say who did it,
// when and why. The caller holds the package lock, under which yanks and
// holds are written. A sidecar that cannot be read gives what its row says,
// the reason, without who and when.
func (s *Service) releaseState(ctx context.Context, repo *config.Repo, pkg, key, version string) (inheritance, error) {
	if !s.IndexReady() {
		return inheritance{}, ErrIndexNotReady
	}
	release := PyPIReleaseKey(version)
	files, yanked := 0, 0
	var yankRow, holdRow *index.Row
	err := eachProjectRow(ctx, s.d.Index, repo.Name, pkg, func(row index.Row) error {
		if row.Key == key || PyPIReleaseKey(row.Version) != release {
			return nil
		}
		files++
		if row.State == store.StateYanked {
			yanked++
			if yankRow == nil {
				yankRow = &row
			}
		}
		if row.Hold != "" && holdRow == nil {
			holdRow = &row
		}
		return nil
	})
	if err != nil {
		return inheritance{}, err
	}
	var in inheritance
	record := func(row *index.Row) *store.Record {
		m, err := s.d.Store.Sidecar(ctx, store.ID{Repo: repo.Name, Upstream: store.HostedUpstream, Key: row.Key})
		if err != nil || m.Record == nil {
			s.log.Warn("the record of a release's file could not be read: its row gives the state", "repo", repo.Name, "key", row.Key, "err", err)
			return nil
		}
		return m.Record
	}
	if files > 0 && yanked == files {
		in.yank = &store.Record{State: store.StateYanked, StateReason: yankRow.StateReason}
		if r := record(yankRow); r != nil && r.State == store.StateYanked {
			in.yank = r
		}
	}
	if holdRow != nil {
		in.hold = &store.Hold{Reason: holdRow.Hold}
		if r := record(holdRow); r != nil && r.Hold != nil {
			in.hold = r.Hold
		}
	}
	return in, nil
}
