package index

import (
	"fmt"
	"time"

	"github.com/jonhicks/kissmirror/internal/glob"
)

// sqlLimit turns "no limit" into what SQLite understands.
func sqlLimit(limit int) int {
	if limit <= 0 {
		return -1
	}
	return limit
}

// hostedUpstream is store.HostedUpstream as a SQL literal. The queries that
// must never return a hosted row spell it out rather than bind it, so that
// SQLite can use the partial index objects_proxy_lru, whose WHERE clause a
// bound parameter never matches.
const hostedUpstream = "'_hosted'"

// Unused returns the proxy rows of one repo last read before the given time,
// oldest first. It takes a repo because unused_days is a per-repo setting
// (cleanup rule 1, spec §10). Hosted rows are never returned (hosted spec
// §6.2): a repo that was hosted and is now configured as a proxy still holds
// originals, which age does not remove.
func (ix *Index) Unused(repo string, before time.Time, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects WHERE repo = ? AND last_access < ? AND upstream <> `+hostedUpstream+`
		ORDER BY last_access, upstream, key LIMIT ?`, repo, before.Unix(), sqlLimit(limit))
}

// ProxyLRU returns the least recently read proxy rows (cleanup rules 2 and
// 3). Hosted rows are never returned: they are originals, and no cleanup
// rule evicts them (hosted spec §6.2, Plan P ruling R4).
func (ix *Index) ProxyLRU(limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects WHERE upstream <> `+hostedUpstream+`
		ORDER BY last_access, repo, upstream, key LIMIT ?`, sqlLimit(limit))
}

// Page returns up to limit rows ordered by repo, upstream and key, starting
// after the one given (a zero Row starts at the beginning). It is how a long
// scan that writes walks the table: Each holds a read transaction open for
// its whole life, so every write made under it stays in the WAL, which
// cannot be checkpointed until the cursor closes. Reconcile reads a page,
// closes the cursor, writes, and asks for the next page from its last row.
//
// The comparison is spelled out rather than written as a row value, so that
// it does not depend on the SQLite version underneath.
func (ix *Index) Page(after Row, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		WHERE repo > ? OR (repo = ? AND (upstream > ? OR (upstream = ? AND key > ?)))
		ORDER BY repo, upstream, key LIMIT ?`,
		after.Repo, after.Repo, after.Upstream, after.Upstream, after.Key, sqlLimit(limit))
}

// TotalSize returns the bytes the store holds: every object, and every blob
// once however many references it has (OCI spec §6.1). It is what max_size
// is held against, and a layer shared by ten repos takes its room once.
func (ix *Index) TotalSize() (int64, error) {
	var n int64
	err := ix.r.QueryRow(`SELECT
		(SELECT COALESCE(SUM(size), 0) FROM objects WHERE kind != 'blob') +
		(SELECT COALESCE(SUM(size), 0) FROM (SELECT MAX(size) AS size FROM objects WHERE kind = 'blob' GROUP BY key))`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("index: %w", err)
	}
	return n, nil
}

// ProxyTotalSize returns the bytes that max_size is held against (Plan P
// ruling R4): the proxy objects, and every blob once, but only the blobs no
// hosted reference holds. A layer a hosted repo references is not freed by
// evicting a proxy's reference to it, so counting it would make rule 2 evict
// the whole proxy cache and still be over its limit.
func (ix *Index) ProxyTotalSize() (int64, error) {
	var n int64
	err := ix.r.QueryRow(`SELECT
		(SELECT COALESCE(SUM(size), 0) FROM objects WHERE kind != 'blob' AND upstream <> ` + hostedUpstream + `) +
		(SELECT COALESCE(SUM(size), 0) FROM (SELECT MAX(size) AS size FROM objects WHERE kind = 'blob'
			GROUP BY key HAVING SUM(upstream = ` + hostedUpstream + `) = 0))`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("index: %w", err)
	}
	return n, nil
}

// HostedTotals returns the bytes each hosted repo holds, by repo, for the
// kissmirror_hosted_bytes gauge and the dashboard (Plan P ruling R4). A
// repo with no hosted object is absent. A blob counts once per reference, as
// in Aggregates: it is what the repo would hold on its own.
func (ix *Index) HostedTotals() (map[string]int64, error) {
	rows, err := ix.r.Query(`SELECT repo, COALESCE(SUM(size), 0) FROM objects WHERE upstream = ` + hostedUpstream + ` GROUP BY repo`)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var repo string
		var n int64
		if err := rows.Scan(&repo, &n); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out[repo] = n
	}
	return out, rows.Err()
}

// Aggregate is the store figures of one repo. LastAccess is the latest
// read of any of its objects: the dashboard folds a repo nobody has used for
// a week (defaults first-run spec §5.2).
type Aggregate struct {
	Repo                     string
	Bytes, Objects, Packages int64
	LastAccess               time.Time
}

// Aggregates returns the figures of every repo that has objects, sorted by
// repo. Packages counts the distinct non-empty names. A blob counts once per
// reference here, in the repo of each (OCI spec §6.1): it is what that repo
// would hold on its own, and the sum over repos is therefore more than the
// store total by BlobFigures.SavedBytes.
func (ix *Index) Aggregates() ([]Aggregate, error) {
	rows, err := ix.r.Query(`SELECT repo, COALESCE(SUM(size), 0), COUNT(*), COUNT(DISTINCT NULLIF(name, '')), MAX(last_access)
		FROM objects GROUP BY repo ORDER BY repo`)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Aggregate
	for rows.Next() {
		var a Aggregate
		var accessed int64
		if err := rows.Scan(&a.Repo, &a.Bytes, &a.Objects, &a.Packages, &accessed); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		a.LastAccess = time.Unix(accessed, 0).UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// Names returns the package names present in a repo, sorted. It backs the
// root of the simple index (spec §8.2).
func (ix *Index) Names(repo string) ([]string, error) {
	rows, err := ix.r.Query(`SELECT DISTINCT name FROM objects WHERE repo = ? AND name != '' ORDER BY name`, repo)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// List returns the rows of a repo whose key matches the glob, ordered by
// upstream and key. An empty upstream means all of them, an empty pattern
// matches everything, and limit <= 0 means no limit. The glob is applied
// here rather than in SQL, because SQLite's GLOB has more wildcards.
func (ix *Index) List(repo, upstream, pattern string, limit int) ([]Row, error) {
	rows, err := ix.r.Query(`SELECT `+rowColumns+` FROM objects
		WHERE repo = ? AND (? = '' OR upstream = ?) ORDER BY upstream, key`, repo, upstream, upstream)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		if pattern != "" && !glob.Match(pattern, r.Key) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out, rows.Err()
}

// Search returns the rows whose key or name contains text, whatever the
// case. instr has no wildcards, so text needs no escaping.
func (ix *Index) Search(text string, limit int) ([]Row, error) {
	return ix.queryRows(`SELECT `+rowColumns+` FROM objects
		WHERE instr(lower(key), lower(?)) > 0 OR instr(lower(name), lower(?)) > 0
		ORDER BY repo, upstream, key LIMIT ?`, text, text, sqlLimit(limit))
}

// NameHits is the number of file downloads of one package.
type NameHits struct {
	Name string
	Hits int64
}

// TopPackages returns the n most downloaded packages of a repo. Only files
// count: a page view is not a download.
func (ix *Index) TopPackages(repo string, n int) ([]NameHits, error) {
	rows, err := ix.r.Query(`SELECT name, SUM(hits) AS h FROM objects
		WHERE repo = ? AND kind = 'file' AND name != ''
		GROUP BY name HAVING h > 0 ORDER BY h DESC, name LIMIT ?`, repo, sqlLimit(n))
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []NameHits
	for rows.Next() {
		var nh NameHits
		if err := rows.Scan(&nh.Name, &nh.Hits); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out = append(out, nh)
	}
	return out, rows.Err()
}
