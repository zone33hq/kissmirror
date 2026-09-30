package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/zone33hq/kissmirror/internal/store"
)

// Verifier checks a fill's bytes where no single hash of the body can (apk
// spec §4.5, §6). The fill writes every byte of the body to it, in order, as
// they arrive, and calls Verify once after the last one: nil lets the file be
// stored, an error discards it as a hash mismatch does. Until Verify returns
// nil the readers of the fill are not handed the body's last byte.
type Verifier interface {
	io.Writer
	Verify() error
	// Name is what the sidecar's Verified records: "apk".
	Name() string
}

// errTwoResolves is what a FileRequest that sets both Resolve and
// ResolveVerifier gets: a bug of its format, refused on a hit too so that
// the format's own tests meet it.
var errTwoResolves = errors.New("cache: the request sets both Resolve and ResolveVerifier")

// resolve calls whichever of Resolve and ResolveVerifier the request sets.
// hash is "" when a verifier is returned. A ResolveVerifier that gives no
// verifier and no error is an error: the bytes would be stored as checked
// with nothing to check them, so nothing is fetched, as for a hash that does
// not read.
func (q FileRequest) resolve(ctx context.Context) (url, hash string, v Verifier, err error) {
	if q.ResolveVerifier == nil {
		url, hash, err = q.Resolve(ctx)
		return url, hash, nil, err
	}
	if url, v, err = q.ResolveVerifier(ctx); err == nil && v == nil {
		err = fmt.Errorf("cache: ResolveVerifier gave no verifier for %s", q.Key)
	}
	return url, "", v, err
}

// refused ends a fill whose bytes the format's verifier refused, from its
// Write or its Verify, exactly as a hash mismatch ends one (apk spec §4.4
// step 4, §6): the temporary file goes, the mismatch is counted, and the
// event names the verifier's reason, which no hash comparison can print.
func (e *Engine) refused(f *fill, tmp *os.File, err error) error {
	store.Discard(tmp)
	e.m.hashMismatch.Inc(f.id.Repo, f.id.Upstream)
	e.event("warn", f.id.Repo, f.id.Upstream, "hash mismatch on %s, discarded: %v", f.id.Key, err)
	return fmt.Errorf("cache: hash mismatch on %s: the %s verifier refused it: %w", f.id.Key, f.src.verifier.Name(), err)
}
