package cache

import (
	"context"

	"github.com/jonhicks/kissmirror/internal/store"
)

// Settle waits for the download of an object in progress, if there is one,
// and reports whether there was: once it returns true, the store holds what
// that download left, the committed copy or none. It starts nothing and
// joins nothing, so the fill's readers and its descriptor are not its
// concern. A caller that leaves stops waiting (false and its context's
// error), and the download goes on.
//
// The fill of a revalidated object commits after its last byte went to the
// client (streamFill), so a client that asks for a file the object lists
// can come back before the object is in the store. The apk format reads an
// index it served only from the store (apk spec §4.4) and settles its fill
// first, so that a package asked for right after its index is verified
// through that index rather than proxied.
func (e *Engine) Settle(ctx context.Context, id store.ID) (bool, error) {
	e.mu.Lock()
	f := e.fills[id]
	e.mu.Unlock()
	if f == nil {
		return false, nil
	}
	if err := f.waitDone(ctx); err != nil && ctx.Err() != nil {
		return false, err
	}
	return true, nil
}
