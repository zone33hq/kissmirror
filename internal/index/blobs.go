package index

import (
	"fmt"
	"strings"
	"time"
)

// The queries of the blobs/ tree (OCI spec §6.1, §9). A blob is not a row of
// its own: each reference is, keyed by (repo, upstream, "blobs/sha256/<hex>"),
// so listing, cleanup and the per-repo figures treat references like any
// object, and the blob is the rows that share a key. The partial index
// objects_blobs keeps these queries on the blob rows alone.

// blobKeyPrefix is the key of a blob reference without its digest. It is the
// store's layout, repeated here as a literal because a query compares keys.
const blobKeyPrefix = "blobs/sha256/"

// BlobRow is one blob: its size, how many references it has across repos and
// upstreams, and the last time any of them was read.
type BlobRow struct {
	Hex        string
	Size       int64
	References int64
	LastAccess time.Time
}

// Blobs returns up to limit blobs ordered by digest, starting after afterHex
// (empty starts at the first). It is what `admin blobs` pages through.
func (ix *Index) Blobs(afterHex string, limit int) ([]BlobRow, error) {
	rows, err := ix.r.Query(`SELECT key, MAX(size), COUNT(*), MAX(last_access) FROM objects
		WHERE kind = 'blob' AND key > ? GROUP BY key ORDER BY key LIMIT ?`,
		blobKeyPrefix+afterHex, sqlLimit(limit))
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	var out []BlobRow
	for rows.Next() {
		var b BlobRow
		var key string
		var accessed int64
		if err := rows.Scan(&key, &b.Size, &b.References, &accessed); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		b.Hex, b.LastAccess = strings.TrimPrefix(key, blobKeyPrefix), time.Unix(accessed, 0).UTC()
		out = append(out, b)
	}
	return out, rows.Err()
}

// BlobFigures is what dedup holds and what it bought: the blobs, their bytes
// counted once, their references, and the bytes that every reference beyond
// the first of a blob would have taken on its own.
type BlobFigures struct {
	Blobs, Bytes, References, SavedBytes int64
}

// BlobFigures sums the blob rows. SavedBytes is the sum over blobs of
// (references - 1) * size, the figure of kissmirror_blob_dedup_saved_bytes
// (OCI spec §9).
func (ix *Index) BlobFigures() (BlobFigures, error) {
	var f BlobFigures
	err := ix.r.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size), 0), COALESCE(SUM(refs), 0),
		COALESCE(SUM((refs - 1) * size), 0)
		FROM (SELECT MAX(size) AS size, COUNT(*) AS refs FROM objects WHERE kind = 'blob' GROUP BY key)`).
		Scan(&f.Blobs, &f.Bytes, &f.References, &f.SavedBytes)
	if err != nil {
		return BlobFigures{}, fmt.Errorf("index: %w", err)
	}
	return f, nil
}

// Platforms returns the platforms of the manifests a repo holds, with how
// many manifests carry each (OCI spec §8): what tells an operator that arm64
// runners pull through this instance. A manifest without a platform (an
// index, or one asked for by a client that never fetched its index here) is
// not counted.
func (ix *Index) Platforms(repo string) (map[string]int64, error) {
	rows, err := ix.r.Query(`SELECT platform, COUNT(*) FROM objects
		WHERE repo = ? AND kind = 'manifest' AND platform != '' GROUP BY platform`, repo)
	if err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var platform string
		var n int64
		if err := rows.Scan(&platform, &n); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		out[platform] = n
	}
	return out, rows.Err()
}
