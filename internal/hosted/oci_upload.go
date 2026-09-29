package hosted

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/audit"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/store"
)

// The blob upload sessions of hosted oci repos (hosted spec §8.4, Plan S
// ruling S4). A POST without a digest opens a session; PATCHes append
// chunks to its file in the store's tmp/, hashed as they arrive; the final
// PUT names the digest and hands the file to PublishBlob, which checks the
// sha256 and commits it. docker, podman and skopeo push every layer this
// way, in one PATCH; the conformance suite sends several chunks, each with
// its Content-Range.
//
// Sessions live in memory: a restart loses them, the store removes their
// files from tmp/ at open, and the client pushes the layer again. A session
// belongs to the principal that opened it (another one is told it does not
// exist, BLOB_UPLOAD_UNKNOWN), to its repo and to its image. It serves one
// request at a time, and expires after OCIUploadIdle without one, or
// OCIUploadEmptyIdle when it received no byte (ExpireOCIUploads, which the workers run every minute, and every POST
// that opens a session). At most maxOCIUploadsRepo sessions are open in a
// repo and maxOCIUploadsPrincipal for one principal (ErrTooManyUploads); a
// session holds at most the repo's max_upload (ErrTooLarge, which ends it),
// and every chunk asks CanStore first (ErrNoSpace).

const (
	// OCIUploadIdle is how long an upload session lives without a request
	// (hosted spec §8.4).
	OCIUploadIdle = time.Hour
	// OCIUploadEmptyIdle is how long a session that received no byte lives
	// without a request (Plan S ruling S97): a client that opened one goes
	// on at once, and sessions opened and left empty must not hold the
	// repo's maxOCIUploadsRepo for an hour.
	OCIUploadEmptyIdle = 5 * time.Minute
	// maxOCIUploadsRepo and maxOCIUploadsPrincipal bound the sessions open
	// at once (Plan S ruling S4): docker pushes three layers at a time,
	// BuildKit a few more, so that 64 is far above a client's need, and 256
	// bounds the files and hashes a repo holds in tmp/ and in memory.
	maxOCIUploadsRepo      = 256
	maxOCIUploadsPrincipal = 64
)

var (
	// ErrUploadUnknown is a session that is not open: never opened,
	// finished, cancelled, expired, or another principal's, repo's or
	// image's (BLOB_UPLOAD_UNKNOWN).
	ErrUploadUnknown = errors.New("hosted: no such blob upload")
	// ErrTooManyUploads is a session refused because its repo or its
	// principal has as many open as it may (TOOMANYREQUESTS, 429).
	ErrTooManyUploads = errors.New("hosted: too many blob uploads are open")
	// ErrUploadRange is a chunk that does not start where the session's
	// bytes end, as an *OCIRangeError (416).
	ErrUploadRange = errors.New("hosted: the chunk does not start where the upload ends")
)

// OCIRangeError is ErrUploadRange: Size is how many bytes the session
// holds, which the 416's Range header tells the client.
type OCIRangeError struct{ Start, Size int64 }

func (e *OCIRangeError) Error() string {
	return fmt.Sprintf("hosted: the chunk starts at byte %d and the upload holds %d bytes", e.Start, e.Size)
}

func (e *OCIRangeError) Unwrap() error { return ErrUploadRange }

// OCIUpload is an open upload session as the format answers it: its id
// (the last segment of its Location) and how many bytes it holds.
type OCIUpload struct {
	ID   string
	Size int64
}

// OCIChunk is one chunk of an upload session: a PATCH's body, or the final
// PUT's (empty when it carries none).
type OCIChunk struct {
	Repo  *config.Repo
	Image string
	ID    string
	// Start is the chunk's first byte, from its Content-Range; -1 for a
	// chunk without one, which is appended where the session ends (a
	// streamed PATCH).
	Start int64
	Body  io.Reader
	// Length is the chunk's Content-Length, -1 when unknown.
	Length int64
	Caller authz.Caller
}

// ociSession is one open upload session.
type ociSession struct {
	id, repo, image, owner string

	// mu is held by the request that uses the session, and by the sweep
	// that expires it (TryLock: a session in use is not idle).
	mu   sync.Mutex
	file *os.File
	hash hash.Hash
	size int64
	done bool // finished, cancelled or expired: the file is not the session's any more

	// last is when a request last used the session, under ociUploads.mu.
	last time.Time
}

// ociUploads is the registry of open sessions. Its zero value is empty and
// ready. The registry's mutex is taken before a session's never while
// waiting (the sweep only tries), so that a request streaming a chunk never
// holds up the others.
type ociUploads struct {
	mu       sync.Mutex
	sessions map[string]*ociSession
}

// uploadOwner is who a session belongs to: the principal, whatever token
// it used.
func uploadOwner(c authz.Caller) string {
	return string(c.Principal.Kind) + "\x00" + c.Principal.Name
}

// newUploadID is a random id of 128 bits in the UUID form a registry's
// Docker-Upload-UUID has.
func newUploadID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("hosted: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
}

// OpenOCIUpload opens an upload session for an image of a hosted oci repo
// (Plan S ruling S4), after the expired sessions are swept. A read-only
// repo, a disk without room, and a repo or principal with as many sessions
// as it may are refused, audited and counted as refused uploads.
func (s *Service) OpenOCIUpload(ctx context.Context, c authz.Caller, repo *config.Repo, image string) (OCIUpload, error) {
	if err := s.ociRepo(repo); err != nil {
		return OCIUpload{}, err
	}
	refuse := func(result, reason string, err error) (OCIUpload, error) {
		s.uploads.Inc(repo.Name, result)
		s.auditRefused(ctx, c, audit.ActionPublish, repo.Name, clip(image, maxRefusedName), map[string]any{"reason": reason})
		return OCIUpload{}, err
	}
	switch {
	case !validOCIImage(image):
		return refuse(resultRefused, "invalid", fmt.Errorf("%w: %.300q", ErrOCIName, image))
	case repo.ReadOnly:
		return refuse(resultRefused, "read_only", ErrReadOnly)
	}
	s.ExpireOCIUploads()
	if err := s.CanStore(ctx, 0); err != nil {
		if errors.Is(err, ErrNoSpace) {
			s.setFull(repo.Name, true)
			return refuse(resultNoSpace, "no space", err)
		}
		return OCIUpload{}, err
	}
	id, err := newUploadID()
	if err != nil {
		return OCIUpload{}, err
	}
	owner := uploadOwner(c)
	u := &s.ociUp
	u.mu.Lock()
	inRepo, mine := 0, 0
	for _, se := range u.sessions {
		if se.repo == repo.Name {
			inRepo++
		}
		if se.owner == owner {
			mine++
		}
	}
	if inRepo >= maxOCIUploadsRepo || mine >= maxOCIUploadsPrincipal {
		u.mu.Unlock()
		return refuse(resultRefused, "too many uploads", fmt.Errorf("%w: at most %d in a repo and %d for one principal; finish or cancel some",
			ErrTooManyUploads, maxOCIUploadsRepo, maxOCIUploadsPrincipal))
	}
	// The slot is taken before the file is made, so that two POSTs never
	// both pass the bound; a file that cannot be made gives it back.
	se := &ociSession{id: id, repo: repo.Name, image: image, owner: owner, hash: sha256.New(), last: s.now()}
	se.mu.Lock()
	if u.sessions == nil {
		u.sessions = map[string]*ociSession{}
	}
	u.sessions[id] = se
	u.mu.Unlock()
	defer se.mu.Unlock()
	tmp, err := s.d.Store.TempFile()
	if err != nil {
		se.done = true
		u.drop(se)
		if errors.Is(err, syscall.ENOSPC) {
			s.d.Engine.SetLowDisk(true)
			s.setFull(repo.Name, true)
			return refuse(resultNoSpace, "no space", fmt.Errorf("%w: %w", ErrNoSpace, err))
		}
		return OCIUpload{}, fmt.Errorf("hosted: %w", err)
	}
	se.file = tmp
	return OCIUpload{ID: id}, nil
}

// drop removes a session from the registry.
func (u *ociUploads) drop(se *ociSession) {
	u.mu.Lock()
	if u.sessions[se.id] == se {
		delete(u.sessions, se.id)
	}
	u.mu.Unlock()
}

// session finds an open session of the caller, of repo and image, and
// returns it locked. Anything else is ErrUploadUnknown: a session of
// another principal is not told apart from one that does not exist.
func (s *Service) session(c authz.Caller, repo *config.Repo, image, id string) (*ociSession, error) {
	if err := s.ociRepo(repo); err != nil {
		return nil, err
	}
	u := &s.ociUp
	u.mu.Lock()
	se := u.sessions[id]
	u.mu.Unlock()
	if se == nil || se.repo != repo.Name || se.image != image || se.owner != uploadOwner(c) {
		return nil, ErrUploadUnknown
	}
	se.mu.Lock()
	if se.done {
		se.mu.Unlock()
		return nil, ErrUploadUnknown
	}
	return se, nil
}

// release ends a request's use of a session: it counts as the session's
// last activity.
func (s *Service) release(se *ociSession) {
	u := &s.ociUp
	u.mu.Lock()
	se.last = s.now()
	u.mu.Unlock()
	se.mu.Unlock()
}

// end closes a locked session for good and removes its file; the caller
// still unlocks it.
func (s *Service) end(se *ociSession) {
	se.done = true
	s.ociUp.drop(se)
	if se.file != nil {
		store.Discard(se.file)
		se.file = nil
	}
}

// OCIUploadStatus is how many bytes an open session holds (a GET of its
// Location, which answers 204 with its Range).
func (s *Service) OCIUploadStatus(c authz.Caller, repo *config.Repo, image, id string) (OCIUpload, error) {
	se, err := s.session(c, repo, image, id)
	if err != nil {
		return OCIUpload{}, err
	}
	defer s.release(se)
	return OCIUpload{ID: id, Size: se.size}, nil
}

// CancelOCIUpload ends a session and removes what it held (a DELETE of its
// Location). Nothing was published: it is not audited.
func (s *Service) CancelOCIUpload(c authz.Caller, repo *config.Repo, image, id string) error {
	se, err := s.session(c, repo, image, id)
	if err != nil {
		return err
	}
	defer se.mu.Unlock()
	s.end(se)
	return nil
}

// AppendOCIUpload appends a chunk to a session (a PATCH). A chunk with a
// Start that is not where the session ends is refused, audited, and the
// session stays as it was (*OCIRangeError); one that would take the session
// past max_upload is refused and ends it (ErrTooLarge); one the disk has no
// room for is refused (ErrNoSpace) and the session stays. A body that fails
// is ErrBody, counted failed and not audited: the bytes that arrived stay,
// as a GET of the session tells the client.
func (s *Service) AppendOCIUpload(ctx context.Context, ch OCIChunk) (OCIUpload, error) {
	se, err := s.session(ch.Caller, ch.Repo, ch.Image, ch.ID)
	if err != nil {
		return OCIUpload{}, err
	}
	defer s.release(se)
	if err := s.appendLocked(ctx, se, ch); err != nil {
		return OCIUpload{ID: ch.ID, Size: se.size}, err
	}
	return OCIUpload{ID: ch.ID, Size: se.size}, nil
}

// appendLocked is AppendOCIUpload with the session locked.
func (s *Service) appendLocked(ctx context.Context, se *ociSession, ch OCIChunk) error {
	repo := ch.Repo
	refuse := func(result, reason string, err error, detail map[string]any) error {
		s.uploads.Inc(repo.Name, result)
		d := map[string]any{"reason": reason, "upload": se.id}
		for k, v := range detail {
			d[k] = v
		}
		s.auditRefused(ctx, ch.Caller, audit.ActionPublish, repo.Name, clip(se.image, maxRefusedName), d)
		return err
	}
	if repo.ReadOnly {
		// Frozen since the session was opened (a reload): it ends.
		s.end(se)
		return refuse(resultRefused, "read_only", ErrReadOnly, nil)
	}
	if ch.Start >= 0 && ch.Start != se.size {
		return refuse(resultRefused, "chunk out of order", &OCIRangeError{Start: ch.Start, Size: se.size},
			map[string]any{"start": ch.Start, "size": se.size})
	}
	limit := int64(repo.MaxUpload)
	if limit <= 0 {
		limit = math.MaxInt64 - 1
	}
	room := limit - se.size
	if ch.Length > room {
		s.end(se)
		return refuse(resultTooLarge, "too large", ErrTooLarge, map[string]any{"size": se.size + ch.Length, "max_upload": limit})
	}
	if ch.Length == 0 {
		return nil
	}
	if err := s.CanStore(ctx, max(ch.Length, 0)); err != nil {
		if errors.Is(err, ErrNoSpace) {
			s.setFull(repo.Name, true)
			return refuse(resultNoSpace, "no space", err, nil)
		}
		return err
	}
	// A chunk that says its length is read to that length and no further:
	// what is past it (a chunked body longer than its Content-Range) never
	// reaches the session, whose size the client computes from the ranges.
	body := io.LimitReader(ch.Body, room+1)
	if ch.Length >= 0 {
		body = io.LimitReader(ch.Body, ch.Length)
	}
	n, err := copyStaged(io.MultiWriter(stageWriter(se.file), se.hash), body)
	// A write that failed may have left bytes in the file that the hash did
	// not see: the session can no longer be trusted, and ends. A read that
	// failed wrote what it read to both.
	switch {
	case err != nil && errors.Is(err, errWrite):
		s.end(se)
		if errors.Is(err, syscall.ENOSPC) {
			s.d.Engine.SetLowDisk(true)
			s.setFull(repo.Name, true)
			return refuse(resultNoSpace, "no space", fmt.Errorf("%w: %w", ErrNoSpace, err), nil)
		}
		s.uploads.Inc(repo.Name, resultFailed)
		return fmt.Errorf("hosted: an upload session: %w", err)
	case n > room:
		s.end(se)
		return refuse(resultTooLarge, "too large", ErrTooLarge, map[string]any{"max_upload": limit})
	}
	se.size += n
	switch {
	case err != nil:
		s.uploads.Inc(repo.Name, resultFailed)
		return fmt.Errorf("%w: %w", ErrBody, err)
	case ch.Length >= 0 && n != ch.Length:
		s.uploads.Inc(repo.Name, resultFailed)
		return fmt.Errorf("%w: %d bytes of the %d announced", ErrBody, n, ch.Length)
	}
	return nil
}

// FinishOCIUpload ends a session with its last chunk, when the PUT carries
// one, and publishes its bytes as the blob digest (PublishBlob, which
// checks the sha256: DIGEST_INVALID when they differ). A digest that is not
// one is refused before anything, audited, and the session stays open; a
// last chunk that fails as AppendOCIUpload's does leaves the session as
// AppendOCIUpload would. Otherwise the session ends, whatever PublishBlob
// answers: its file is PublishBlob's.
func (s *Service) FinishOCIUpload(ctx context.Context, ch OCIChunk, digest string) (*store.Meta, error) {
	se, err := s.session(ch.Caller, ch.Repo, ch.Image, ch.ID)
	if err != nil {
		return nil, err
	}
	if _, err := ParseOCIDigest(digest); err != nil {
		s.release(se)
		s.RefuseUpload(ctx, ch.Caller, ch.Repo.Name, clip(ch.Image, maxRefusedName)+"@"+clip(digest, maxRefusedName), err.Error())
		return nil, err
	}
	if err := s.appendLocked(ctx, se, ch); err != nil {
		s.release(se)
		return nil, err
	}
	staged := &StagedFile{File: se.file, SHA256: hex.EncodeToString(se.hash.Sum(nil)), Size: se.size}
	se.file = nil
	s.end(se)
	se.mu.Unlock()
	return s.PublishBlob(ctx, OCIBlobUpload{Repo: ch.Repo, Digest: digest, Staged: staged, Caller: ch.Caller})
}

// ExpireOCIUploads ends every session idle for OCIUploadIdle or more, or
// for OCIUploadEmptyIdle when it received no byte (Plan S ruling S97), and
// removes its file; a session in use is not idle, and is passed over. It
// returns how many ended. The workers run it every minute.
func (s *Service) ExpireOCIUploads() int {
	now := s.now()
	cutoff, emptyCutoff := now.Add(-OCIUploadIdle), now.Add(-OCIUploadEmptyIdle)
	u := &s.ociUp
	u.mu.Lock()
	var idle []*ociSession
	for _, se := range u.sessions {
		if se.last.After(emptyCutoff) || !se.mu.TryLock() {
			continue
		}
		// Its size is read under its lock, which a request holds while it
		// writes.
		if se.size > 0 && se.last.After(cutoff) {
			se.mu.Unlock()
			continue
		}
		idle = append(idle, se)
		delete(u.sessions, se.id)
	}
	u.mu.Unlock()
	for _, se := range idle {
		se.done = true
		if se.file != nil {
			store.Discard(se.file)
			se.file = nil
		}
		se.mu.Unlock()
	}
	if len(idle) > 0 {
		s.log.Info("blob upload sessions expired", "count", len(idle))
	}
	return len(idle)
}

// OCIUploads is how many upload sessions are open.
func (s *Service) OCIUploads() int {
	s.ociUp.mu.Lock()
	defer s.ociUp.mu.Unlock()
	return len(s.ociUp.sessions)
}

// TouchOCIBlob notes that a client was told a layer of a hosted oci repo is
// there (Plan S ruling S33): a HEAD or GET (which the engine's access stamp
// notes already), an upload of the same bytes again, a mount of a layer the
// repo holds. The blob collection keeps a layer used within OCIBlobGrace,
// so that a push that found its layer there does not lose it before its
// manifest arrives.
func (s *Service) TouchOCIBlob(repo, hex string) {
	s.d.Engine.Stamps().Record(store.ID{Repo: repo, Upstream: store.HostedUpstream, Key: OCIBlobKey(hex)}, s.now())
}
