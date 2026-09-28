package index

// The queries the admin API runs against the index a running instance holds.
// They live beside Names on Late for the same reason: a caller that only
// wants to read the index must not have to know whether one is open yet.
//
// An absent index answers empty rather than failing. The caller knows the
// difference — Ready() — and the admin API turns "not ready" into 503 or
// into a walk of the store, which is a decision about the request, not
// about the query (spec §11.2).

// List is Index.List of the index that is open, or nothing.
func (l *Late) List(repo, upstream, pattern string, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.List(repo, upstream, pattern, limit)
	}
	return nil, nil
}

// Search is Index.Search of the index that is open, or nothing.
func (l *Late) Search(text string, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.Search(text, limit)
	}
	return nil, nil
}

// Blobs is Index.Blobs of the index that is open, or nothing.
func (l *Late) Blobs(afterHex string, limit int) ([]BlobRow, error) {
	if ix := l.get(); ix != nil {
		return ix.Blobs(afterHex, limit)
	}
	return nil, nil
}

// The queries and writes of hosted repos (records.go). The writes follow the
// rule of Upsert and Delete: with no index open they return nil, because the
// record files are the truth and a rebuild reads them back.

// HostedRows is Index.HostedRows of the index that is open, or nothing.
func (l *Late) HostedRows(repo, afterKey string, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.HostedRows(repo, afterKey, limit)
	}
	return nil, nil
}

// HostedRowsBare is Index.HostedRowsBare of the index that is open, or
// nothing.
func (l *Late) HostedRowsBare(repo, afterKey string, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.HostedRowsBare(repo, afterKey, limit)
	}
	return nil, nil
}

// HostedPackageSize is Index.HostedPackageSize of the index that is open,
// or nothing.
func (l *Late) HostedPackageSize(repo, prefix string) (int, int64, error) {
	if ix := l.get(); ix != nil {
		return ix.HostedPackageSize(repo, prefix)
	}
	return 0, 0, nil
}

// PutPointer is Index.PutPointer of the index that is open, or nothing.
func (l *Late) PutPointer(p Pointer) error {
	if ix := l.get(); ix != nil {
		return ix.PutPointer(p)
	}
	return nil
}

// DeletePointer is Index.DeletePointer of the index that is open, or nothing.
func (l *Late) DeletePointer(repo, kind, scope, name string) error {
	if ix := l.get(); ix != nil {
		return ix.DeletePointer(repo, kind, scope, name)
	}
	return nil
}

// Pointers is Index.Pointers of the index that is open, or nothing.
func (l *Late) Pointers(repo, kind, scope string) ([]Pointer, error) {
	if ix := l.get(); ix != nil {
		return ix.Pointers(repo, kind, scope)
	}
	return nil, nil
}

// PackagePointers is Index.PackagePointers of the index that is open, or
// nothing.
func (l *Late) PackagePointers(repo, kind, scope string, limit int) ([]Pointer, error) {
	if ix := l.get(); ix != nil {
		return ix.PackagePointers(repo, kind, scope, limit)
	}
	return nil, nil
}

// PointersTo is Index.PointersTo of the index that is open, or nothing.
func (l *Late) PointersTo(repo, kind, target string) ([]Pointer, error) {
	if ix := l.get(); ix != nil {
		return ix.PointersTo(repo, kind, target)
	}
	return nil, nil
}

// PutTombstone is Index.PutTombstone of the index that is open, or nothing.
func (l *Late) PutTombstone(t Tombstone) error {
	if ix := l.get(); ix != nil {
		return ix.PutTombstone(t)
	}
	return nil
}

// DeleteTombstone is Index.DeleteTombstone of the index that is open, or
// nothing.
func (l *Late) DeleteTombstone(repo, key string) error {
	if ix := l.get(); ix != nil {
		return ix.DeleteTombstone(repo, key)
	}
	return nil
}

// GetTombstone is Index.GetTombstone of the index that is open, or nothing.
// A caller that must not publish over a tombstone asks the store's record,
// not this, whenever the index is not Ready.
func (l *Late) GetTombstone(repo, key string) (Tombstone, bool, error) {
	if ix := l.get(); ix != nil {
		return ix.GetTombstone(repo, key)
	}
	return Tombstone{}, false, nil
}

// Builds is Index.Builds: the rebuilds of the process that finished,
// whichever index they were of.
func (l *Late) Builds() uint64 { return builds.Load() }

// Tombstones is Index.Tombstones of the index that is open, or nothing.
func (l *Late) Tombstones(repo, afterKey string, limit int) ([]Tombstone, error) {
	if ix := l.get(); ix != nil {
		return ix.Tombstones(repo, afterKey, limit)
	}
	return nil, nil
}

// HostedRowsContaining is Index.HostedRowsContaining of the index that is
// open, or nothing.
func (l *Late) HostedRowsContaining(repo, prefix, needle, afterKey string, limit int) ([]Row, error) {
	if ix := l.get(); ix != nil {
		return ix.HostedRowsContaining(repo, prefix, needle, afterKey, limit)
	}
	return nil, nil
}

// HostedNames is Index.HostedNames of the index that is open, or nothing.
func (l *Late) HostedNames(repo, prefix, afterName string, limit int) ([]string, error) {
	if ix := l.get(); ix != nil {
		return ix.HostedNames(repo, prefix, afterName, limit)
	}
	return nil, nil
}
