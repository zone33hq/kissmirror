package hosted

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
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

// PyPIUnit is the name of a PyPI retention unit (Plan Q ruling Q5): a
// version with all its files, "<project>==<version>", the project PEP 503
// normalised and the version PEP 440 normalised, as the record holds them.
// Holds, releases, yanks and the retention plan name units by it.
func PyPIUnit(project, version string) string { return project + "==" + version }

// maxProjectFiles bounds the files of one project that a page is rendered
// from, and that a unit lookup reads (Plan Q ruling Q12): the page of a
// project past it cannot be rendered whole, and retention is the remedy.
const maxProjectFiles = 10000

// ErrTooManyFiles is a project of a hosted repo with more than 10,000 files:
// Records refuses to render a page that would miss some of them.
var ErrTooManyFiles = fmt.Errorf("hosted: the project has more than %d files", maxProjectFiles)

// projectRows returns the index rows of one project of a hosted pypi repo,
// ordered by key, at most max of them (ErrTooManyFiles past it). The keys of
// one project share the prefix files/<project>/, and keys that share a
// prefix are contiguous in key order: the first key without it ends them.
func projectRows(ix Index, repo, project string, max int) ([]index.Row, error) {
	prefix := pypiFiles + project + "/"
	var out []index.Row
	after := prefix
	for {
		rows, err := ix.HostedRows(repo, after, unitPage)
		if err != nil {
			return nil, fmt.Errorf("hosted: %w", err)
		}
		for _, row := range rows {
			if !strings.HasPrefix(row.Key, prefix) {
				return out, nil
			}
			if len(out) == max {
				return nil, fmt.Errorf("%w: %s", ErrTooManyFiles, project)
			}
			out = append(out, row)
		}
		if len(rows) < unitPage {
			return out, nil
		}
		after = rows[len(rows)-1].Key
	}
}

// pypiUnits is PyPI's unit source (hosted spec §9.1, Plan Q ruling Q5): a
// unit is a version with all its files, named "<project>==<version>",
// matched by its version, kept_last per project. Its time is the earliest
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
// it.
func (p pypiUnits) Unit(ctx context.Context, repo *config.Repo, name string) (Unit, error) {
	project, version, ok := strings.Cut(name, "==")
	if !ok || project == "" || version == "" || strings.Contains(project, "/") {
		return Unit{}, fmt.Errorf("%w: %s (a pypi unit is <project>==<version>)", ErrNotFound, name)
	}
	rows, err := projectRows(p.ix, repo.Name, project, maxProjectFiles)
	if err != nil {
		return Unit{}, err
	}
	units := map[string]*Unit{}
	yanked := map[string]int{}
	for _, row := range rows {
		if row.Version == version {
			addPyPIRow(units, yanked, repo.Name, row)
		}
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
		u = &Unit{Name: name, Match: row.Version, Group: project, Time: at}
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
