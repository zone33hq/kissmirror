package cache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zone33hq/kissmirror/internal/store"
	"github.com/zone33hq/kissmirror/internal/upstream"
)

// copyBuffer is the size of the buffers that move a download to the
// temporary file and from there to the readers (spec §6.6).
const copyBuffer = 1 << 20

var buffers = sync.Pool{New: func() any { b := make([]byte, copyBuffer); return &b }}

// errLocal marks a failure of this side of the download — no temporary file,
// no room on disk, a commit that failed — as opposed to a failure of the
// upstream. A reader that has not been sent anything yet goes to the upstream
// itself instead: a full disk must never make the cache serve a stale copy,
// or move a lookup to the next upstream.
var errLocal = errors.New("cache: the download could not be stored")

// startFill returns the fill in progress for id, or starts one, and takes a
// reference on it that the caller gives back with release. It returns no fill
// and no error when the caller must look at the store again: a fill that just
// finished is no longer in the table, and what it left has to be looked at
// before anything is downloaded twice.
func (e *Engine) startFill(id store.ID, src source) (*fill, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, ErrClosed
	}
	if f := e.fills[id]; f != nil {
		e.m.coalesced.Inc(id.Repo)
		f.mu.Lock()
		f.refs++
		f.mu.Unlock()
		return f, nil
	}
	// Nothing is downloading it: what the caller saw in the store can be one
	// version old, because the fill that replaced it has just left the table.
	m, err := e.store.Stat(e.ctx, id)
	switch {
	case src.held == nil && err == nil:
		return nil, nil // it is there now
	case src.held != nil && (err != nil || !sameCopy(m, src.held)):
		return nil, nil // it changed, or it went
	}
	f := &fill{id: id, src: src, size: -1, refs: 1}
	f.cond = sync.NewCond(&f.mu)
	e.fills[id] = f
	e.wg.Add(1)
	go e.runFill(f)
	return f, nil
}

// sameCopy reports whether two sidecars describe the same version of an
// object: a download that replaced it, or a 304 that confirmed it, moves one
// of the two stamps.
func sameCopy(a, b *store.Meta) bool {
	return a.FetchedAt.Equal(b.FetchedAt) && a.CheckedAt.Equal(b.CheckedAt)
}

// release gives back the reference of startFill.
func (f *fill) release() {
	f.mu.Lock()
	f.refs--
	f.closeIfOver()
	f.mu.Unlock()
}

// closeIfOver closes the shared descriptor once nobody can need it. The
// caller holds f.mu.
func (f *fill) closeIfOver() {
	if f.done && f.refs == 0 && f.rd != nil {
		f.rd.Close()
		f.rd = nil
	}
}

// runFill downloads, verifies and commits. It never retries: clients do.
func (e *Engine) runFill(f *fill) {
	defer e.wg.Done()
	e.m.inFlight.Add(1, f.id.Repo)
	defer e.m.inFlight.Add(-1, f.id.Repo)

	err := e.download(f)

	// The fill leaves the table first: from here on nobody can join it, so
	// the count of its holders can only go down.
	e.mu.Lock()
	delete(e.fills, f.id)
	e.mu.Unlock()

	f.mu.Lock()
	f.started, f.done, f.err = true, true, err
	f.closeIfOver()
	f.cond.Broadcast()
	f.mu.Unlock()
}

func (e *Engine) download(f *fill) error {
	// An upstream whose breaker is open is not worth a download slot: the
	// answer is known before the queue.
	if f.src.client.Blocked() {
		return upstream.ErrBreakerOpen
	}
	// At most max_downloads fills run per upstream; the others wait.
	slots := e.slots[clientKey{f.id.Repo, f.id.Upstream}]
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-e.ctx.Done():
		return e.ctx.Err()
	}
	if f.src.client.Blocked() { // it may have opened while this fill waited
		return upstream.ErrBreakerOpen
	}

	header := f.src.header.Clone()
	if header == nil {
		header = http.Header{}
	}
	if f.src.held != nil {
		if f.src.held.ETag != "" {
			header.Set("If-None-Match", f.src.held.ETag)
		}
		if f.src.held.LastModified != "" {
			header.Set("If-Modified-Since", f.src.held.LastModified)
		}
	}
	resp, err := f.src.fetch(e.ctx, http.MethodGet, header)
	if err != nil {
		return err
	}
	if resp.StatusCode == http.StatusOK {
		defer resp.Body.Close()
		if f.src.name != "" {
			e.negative.Forget(f.id.Repo, f.id.Upstream, f.src.name)
		}
		return e.receive(f, resp)
	}
	// What is left of an answer nobody reads keeps the connection from being
	// reused; a bounded drain gets it back.
	defer func() {
		upstream.Drain(resp.Body)
		resp.Body.Close()
	}()
	switch {
	case resp.StatusCode == http.StatusNotModified && f.src.held != nil:
		e.confirm(e.ctx, f.id, f.src.held)
		f.answered(resp)
		return nil
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		// The consequences of a "not found" are drawn once, here, before the
		// fill leaves the table: every reader would otherwise delete the same
		// object and write the same negative entry.
		name := f.src.name
		if f.src.narrow {
			name = ""
		}
		e.notFound(f.id, name, f.src.held != nil)
		f.answered(resp)
		return nil
	}
	return &UpstreamStatusError{Upstream: f.id.Upstream, Key: f.id.Key, Status: resp.StatusCode, Header: resp.Header}
}

// fetch sends the request of a fill or of a pass-through: through FetchBlob
// for a blob, whose download a registry redirects to a CDN (OCI spec §7.2),
// through Fetch otherwise. The HEAD of a blob that is not held goes the same
// way as its GET (review 1, F10): the registry redirects it just the same,
// and step 1's rule would follow a redirect from https to plain http.
func (s source) fetch(ctx context.Context, method string, header http.Header) (*http.Response, error) {
	if s.blob {
		return s.client.FetchBlob(ctx, method, s.url, header)
	}
	return s.client.Fetch(ctx, method, s.url, header)
}

// notFound records that the upstream does not have the object: a copy that
// is held goes, because an upstream 404 is an answer, not an outage. It runs
// on the engine's context, so a client that leaves cannot abort it.
func (e *Engine) notFound(id store.ID, name string, held bool) {
	if held {
		if err := e.Delete(e.ctx, id); err != nil {
			e.log.Warn("delete after a 404", "id", id.String(), "err", err)
		}
	}
	if name != "" { // immutable files have no negative cache
		e.negative.Put(id.Repo, id.Upstream, name, e.now())
	}
}

// answered publishes an answer that carries no body to download.
func (f *fill) answered(resp *http.Response) {
	f.mu.Lock()
	f.started, f.status, f.header = true, resp.StatusCode, resp.Header
	f.cond.Broadcast()
	f.mu.Unlock()
}

// local marks a failure of this side of the download. A disk with no room
// left switches the engine to pass-through straight away, before the watcher
// notices.
func (e *Engine) local(f *fill, err error) error {
	if errors.Is(err, syscall.ENOSPC) {
		e.SetLowDisk(true)
	}
	return fmt.Errorf("%w: %s: %w", errLocal, f.id.Key, err)
}

// receive copies the body of a 200 to a temporary file, publishing its
// progress, then verifies and commits it.
func (e *Engine) receive(f *fill, resp *http.Response) error {
	// Fetch asked for identity, so nothing decoded this body: an upstream that
	// answered with an encoding all the same (a storage object that carries
	// Content-Encoding metadata, some CDNs) is sending bytes that are not the
	// object. Storing them would put the encoded bytes under a sidecar that
	// describes the object, on disk and on the wire, and there is no field to
	// say otherwise yet. They are refused before anything is published, so that
	// the readers get a clean 502 and nothing is written; a pass-through, which
	// relays the bytes as they came, relays the header with them. It is not an
	// upstream failure — the upstream answered — and not a local one: the body
	// is drained and closed like any other nobody reads.
	if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		upstream.Drain(resp.Body)
		e.event("warn", f.id.Repo, f.id.Upstream, "%s answered with Content-Encoding %q for %s, which cannot be stored", f.id.Upstream, enc, f.id.Key)
		return fmt.Errorf("cache: %s: the upstream answered with Content-Encoding %q, which cannot be stored", f.id.Key, enc)
	}
	// The upstream's answer is published before anything local is tried, so
	// that a failure of this side is never taken for a failure of the
	// upstream. Nothing is sent to a client before the first bytes exist.
	f.mu.Lock()
	f.started, f.status, f.header, f.size = true, http.StatusOK, resp.Header, resp.ContentLength
	f.cond.Broadcast()
	f.mu.Unlock()

	tmp, err := e.store.TempFile()
	if err != nil {
		return e.local(f, err)
	}
	rd, err := os.Open(tmp.Name())
	if err != nil {
		store.Discard(tmp)
		return e.local(f, err)
	}
	f.mu.Lock()
	f.rd = rd
	f.cond.Broadcast()
	f.mu.Unlock()

	// The store's content digest is always a sha256; an index that gives
	// another algorithm has it computed alongside (npm spec §4.4).
	sum, check, verifier := sha256.New(), f.src.want.extra(), f.src.verifier
	bufp := buffers.Get().(*[]byte)
	defer buffers.Put(bufp)
	var written int64
	for {
		n, rerr := resp.Body.Read(*bufp)
		if n > 0 {
			if _, werr := tmp.Write((*bufp)[:n]); werr != nil {
				store.Discard(tmp)
				return e.local(f, werr)
			}
			sum.Write((*bufp)[:n])
			if check != nil {
				check.Write((*bufp)[:n])
			}
			if verifier != nil {
				// A Write that fails has refused the file already: nothing
				// more is read (apk spec §4.5: a file longer than the index
				// says, a control member that does not match).
				if _, verr := verifier.Write((*bufp)[:n]); verr != nil {
					return e.refused(f, tmp, verr)
				}
			}
			written += int64(n)
			f.mu.Lock()
			f.written = written
			f.cond.Broadcast()
			f.mu.Unlock()
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			store.Discard(tmp)
			return rerr
		}
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		store.Discard(tmp)
		return fmt.Errorf("cache: %s sent %d bytes of %d for %s", f.id.Upstream, written, resp.ContentLength, f.id.Key)
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	if f.src.want.algo != "" {
		got := digest
		if check != nil {
			got = hex.EncodeToString(check.Sum(nil))
		}
		if got != f.src.want.hex {
			store.Discard(tmp)
			e.m.hashMismatch.Inc(f.id.Repo, f.id.Upstream)
			e.event("warn", f.id.Repo, f.id.Upstream, "hash mismatch on %s, discarded", f.id.Key)
			return fmt.Errorf("cache: hash mismatch on %s: got %s, the index says %s", f.id.Key, got, f.src.want)
		}
	}
	if verifier != nil {
		if verr := verifier.Verify(); verr != nil {
			return e.refused(f, tmp, verr)
		}
	}
	f.mu.Lock()
	f.verified = true // the readers may have the last byte now, before the commit
	f.cond.Broadcast()
	f.mu.Unlock()

	m := f.src.meta
	m.URL, m.Size, m.SHA256, m.Verified = f.src.url, written, digest, f.src.want.algo
	if verifier != nil {
		m.Verified = verifier.Name()
	}
	m.ContentType = contentType(firstNonEmpty(resp.Header.Get("Content-Type"), m.ContentType))
	m.ETag, m.LastModified = resp.Header.Get("ETag"), resp.Header.Get("Last-Modified")
	m.FetchedAt = e.now()
	m.CheckedAt = m.FetchedAt

	// The commit moves the temporary file, or removes it when it fails. The
	// readers do not mind: they read through rd, which follows the file.
	err = e.commit(e.ctx, f.id, tmp, &m)
	if errors.Is(err, store.ErrConflict) {
		// The path cannot be stored (spec §4.3). The readers got their
		// bytes; nothing is cached, and the next requests for it are proxied
		// instead of being downloaded again.
		if e.unstorable.Put(f.id.Repo, f.id.Upstream, f.id.Key, e.now()) {
			e.event("warn", f.id.Repo, f.id.Upstream, "%s cannot be stored (a path that is both a file and a directory), served without caching", f.id.Key)
		}
		return nil
	}
	if err != nil {
		// Every byte reached the temporary file and was verified: the readers
		// are served from it whether or not this side managed to keep it, and
		// they read through rd, which follows the file the commit removed. A
		// disk with no room left still switches the engine to pass-through:
		// local decides that, and must run whether or not the line is logged.
		lerr := e.local(f, err)
		e.log.Warn("download not stored", "id", f.id.String(), "err", lerr)
	}
	return nil
}

// unstorableFor is how long a path that could not be stored is remembered.
// After that it is downloaded once more: the object it conflicted with may
// well have been cleaned up since.
const unstorableFor = time.Hour

// cannotStore reports whether that path was recently found impossible to
// store: it is proxied instead of being downloaded for nothing (spec §4.3).
func (e *Engine) cannotStore(id store.ID) bool {
	at, ok := e.unstorable.Get(id.Repo, id.Upstream, id.Key)
	return ok && e.now().Sub(at) < unstorableFor
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// waitStarted blocks until the upstream answered or the fill failed.
func (f *fill) waitStarted(ctx context.Context) (status int, err error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.started && ctx.Err() == nil {
		f.cond.Wait()
	}
	if !f.started {
		return 0, ctx.Err()
	}
	if f.status == 0 {
		return 0, f.err
	}
	return f.status, nil
}

// waitBytes blocks until the fill has bytes for its readers or is over. A
// reader writes nothing before that: until the first bytes exist the fill can
// still turn out to be a local failure, which the reader answers its own way.
func (f *fill) waitBytes(ctx context.Context) (written int64, done bool, err error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.written == 0 && !f.done && ctx.Err() == nil {
		f.cond.Wait()
	}
	return f.written, f.done, f.err
}

// waitDone blocks until the fill is over and returns its error.
func (f *fill) waitDone(ctx context.Context) error {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	f.mu.Lock()
	defer f.mu.Unlock()
	for !f.done && ctx.Err() == nil {
		f.cond.Wait()
	}
	if !f.done {
		return ctx.Err()
	}
	return f.err
}

// withheld reports whether the last byte of the body is kept from the
// readers: a hash is expected, or a format's verifier has the bytes (apk
// spec §6), and the check has not passed yet. f.mu is held.
func (f *fill) withheld() bool {
	return (f.src.want.algo != "" || f.src.verifier != nil) && !f.verified
}

// servable is how many bytes the readers may be handed. f.mu is held.
func (f *fill) servable() int64 {
	if f.withheld() && f.size > 0 && f.written == f.size {
		return f.written - 1
	}
	return f.written
}

// complete reports whether a reader at off has handed over the whole
// declared body. f.mu is held.
func (f *fill) complete(off int64) bool {
	return f.size >= 0 && off == f.size && !f.withheld()
}

func (f *fill) wake() {
	f.mu.Lock()
	f.cond.Broadcast()
	f.mu.Unlock()
}

// stream copies the growing file to a client until the fill is over. It is
// woken by the fill's broadcasts, never by polling.
//
// A reader whose upstream declared a size is finished the moment it has
// written that many bytes: the response is complete, Content-Length says so,
// and what the fill still has to do — the hash check, the commit — is no
// business of this client's. Waiting for `done` there would hold a client that
// has everything, and a one-shot client (curl, a tool that closes as soon as
// Content-Length bytes arrive) would cancel its context while this waited, so
// that a transfer delivered whole was recorded as aborted and the connection
// dropped for nothing. Without a declared size — a chunked upstream — there is
// no way to know the body is complete before the fill says so, and the reader
// still waits.
//
// A body whose hash is checked (a pypi file the index gives a hash for, an
// OCI blob or manifest, whose digest is its name), or that a format's
// verifier checks (an apk package, apk spec §6), keeps its last byte from
// the readers until the check passed: a client that has every byte but one
// has not got the body, and one that fails the check is received as a
// broken transfer, never as a complete answer (OCI spec §6.1, "nothing is
// served"). The check comes before the commit, so a one-shot client still
// finishes without waiting for the store.
func (f *fill) stream(ctx context.Context, w io.Writer, flush func()) (int64, error) {
	stop := context.AfterFunc(ctx, f.wake)
	defer stop()
	bufp := buffers.Get().(*[]byte)
	defer buffers.Put(bufp)
	var off int64
	for {
		f.mu.Lock()
		// "every declared byte is out" is part of the wait condition as well as
		// of the check below, so that a reader which already holds the whole
		// body never waits — not even for one the upstream declared empty.
		for off >= f.servable() && !f.done && ctx.Err() == nil && !f.complete(off) {
			f.cond.Wait()
		}
		written, done, ferr, file, complete := f.servable(), f.done, f.err, f.rd, f.complete(off)
		f.mu.Unlock()
		if complete {
			// Every declared byte has been handed to the client: this reader
			// is finished, whatever is left for the fill to do — and whether
			// or not the client has since closed its side.
			return off, nil
		}
		if err := ctx.Err(); err != nil {
			return off, err
		}
		if ferr != nil {
			return off, ferr
		}
		for off < written {
			n, err := file.ReadAt((*bufp)[:min(int64(copyBuffer), written-off)], off)
			if n > 0 {
				if _, werr := w.Write((*bufp)[:n]); werr != nil {
					return off, werr
				}
				off += int64(n)
			}
			if err == io.EOF && n == 0 {
				// The file is shorter than the fill says: it was replaced or
				// truncated under us. Reading again would spin for ever.
				return off, io.ErrUnexpectedEOF
			}
			if err != nil && err != io.EOF {
				return off, err
			}
		}
		if done {
			return off, nil
		}
		flush() // the client gets what there is while the rest is on its way
	}
}
