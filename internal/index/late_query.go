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
