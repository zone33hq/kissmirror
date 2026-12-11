package npm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"

	"github.com/zone33hq/kissmirror/internal/audit"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// A hosted npm repo's publish (hosted spec §8.3, Plan R rulings R1 to R5,
// R15, R16, R21, R26): PUT /<name>, whose body is read once, as it streams,
// with its tarball decoded into hosted.Publish's staging.

// maxUpload is the repo's max_upload, the largest tarball.
func (h *hostedHandler) maxUpload() int64 { return int64(h.repo.MaxUpload) }

// put answers PUT /<name> and PUT /<name>/-rev/<rev> (Plan R rulings R8, R10,
// R11, R15). The body is read as a stream whatever the order of its members
// (ReadPut): a publish's tarball is decoded into hosted.Publish's staging as
// it arrives, and the rest tells what the PUT is, a publish (it has
// _attachments), or a metadata PUT, a deprecation without a _rev in the URL,
// an unpublish with one. A declared body too large for either is refused
// before a byte is read (413).
func (h *hostedHandler) put(w http.ResponseWriter, r *http.Request, name, rev string, unpublish bool) cache.Outcome {
	c, denied := writer(w, r)
	if denied != nil {
		return *denied
	}
	ctx := r.Context()
	// A refusal before the body is read whole leaves the rest of it unread:
	// the connection closes after the answer.
	early := func() { w.Header().Set("Connection", "close") }
	hs := h.f.deps.Hosted
	if unpublish {
		if r.ContentLength > MaxMetaPut {
			hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionDelete, name, "too large")
			early()
			return jsonFail(w, http.StatusRequestEntityTooLarge, cache.Refused, fmt.Sprintf("the body is larger than %d MiB", MaxMetaPut>>20))
		}
		put, err := ReadPut(hosted.IdleBody(w, r.Body, h.idle), name, noTarball{}, h.maxUpload())
		switch {
		case errors.Is(err, ErrTarballWrite):
			const msg = "an unpublish carries no tarball (_attachments)"
			hs.RefuseRequest(ctx, c, h.repo.Name, audit.ActionDelete, name, msg)
			early()
			return jsonFail(w, http.StatusBadRequest, cache.Refused, msg)
		case errors.Is(err, ErrRefused):
			return h.refused(ctx, w, c, audit.ActionDelete, name, err, early)
		case err != nil:
			return bodyFailed(w, r)
		}
		return h.metaPut(w, r, c, name, rev, true, put.Doc)
	}
	if h.repo.ReadOnly {
		// Frozen (hosted spec §4): audited like every refusal, before a byte
		// of the body is read (hosted spec §14), as a publish, which a PUT
		// /<name> most often is.
		hs.RefuseUpload(ctx, c, h.repo.Name, name, "read_only")
		early()
		return readOnlyRepo(w)
	}
	if limit := MaxPutBody(h.maxUpload()); r.ContentLength > limit {
		hs.RefuseUpload(ctx, c, h.repo.Name, name, "too large")
		early()
		return jsonFail(w, http.StatusRequestEntityTooLarge, cache.Refused, "larger than max_upload ("+h.repo.MaxUpload.String()+")")
	}
	ps := &publishStream{h: h, ctx: ctx, c: c, name: name, parsed: make(chan struct{}), done: make(chan struct{})}
	put, err := ReadPut(hosted.IdleBody(w, r.Body, h.idle), name, ps, h.maxUpload())
	// ReadPut refuses a publish with an empty tarball: a publish it returns
	// wrote to ps, which started it.
	if ps.started {
		m, perr := ps.finish(put, err)
		var p *Publish
		if put != nil {
			p = put.Publish
		}
		return h.published(w, r, name, p, m, perr)
	}
	switch {
	case errors.Is(err, ErrRefused):
		// Refused before its tarball, and so before it had a key (Plan Q
		// ruling Q8): audited and counted as a refused publish.
		var ref *Refusal
		errors.As(err, &ref)
		hs.RefuseUpload(ctx, c, h.repo.Name, name, ref.reason())
		early()
		return jsonFail(w, ref.Status, cache.Refused, ref.Msg)
	case err != nil:
		hs.FailedUpload(h.repo.Name)
		return bodyFailed(w, r)
	}
	return h.metaPut(w, r, c, name, "", false, put.Doc)
}

// refused answers a Refusal of a request that is no upload, audited as
// action on key.
func (h *hostedHandler) refused(ctx context.Context, w http.ResponseWriter, c authz.Caller, action, key string, err error, early func()) cache.Outcome {
	var ref *Refusal
	if !errors.As(err, &ref) {
		ref = &Refusal{Status: http.StatusBadRequest, Msg: strings.TrimPrefix(err.Error(), "npm: ")}
	}
	h.f.deps.Hosted.RefuseRequest(ctx, c, h.repo.Name, action, key, ref.reason())
	if early != nil {
		early()
	}
	return jsonFail(w, ref.Status, cache.Refused, ref.Msg)
}

// noTarball is the tarball writer of a PUT that must carry none (an
// unpublish): a body with an attachment is refused.
type noTarball struct{}

func (noTarball) Write([]byte) (int, error) { return 0, errors.New("npm: no tarball here") }

// errPublishReturned stops a body's decoding once Publish has returned
// without reading all of it (a refusal before the body, a full disk).
var errPublishReturned = errors.New("npm: the publish ended before its tarball did")

// publishStream is the tarball writer of a PUT /<name> (Plan R ruling R21):
// the first byte of the attachment's data starts hosted.Publish on the
// other end of a pipe, which stages the tarball as ReadPut decodes it, so
// that there is one copy of it, the staged one. Publish's Resolve waits for
// the rest of the body: the key needs the version, which yarn sends after
// the tarball (survey §3.2).
type publishStream struct {
	h    *hostedHandler
	ctx  context.Context
	c    authz.Caller
	name string

	started bool
	pw      *io.PipeWriter
	// parsed is closed once ReadPut returned put and readErr.
	parsed  chan struct{}
	put     *Put
	readErr error
	// done is closed once Publish returned m and err.
	done chan struct{}
	m    *store.Meta
	err  error
}

func (s *publishStream) Write(p []byte) (int, error) {
	if !s.started {
		s.start()
	}
	return s.pw.Write(p)
}

// start runs Publish, whose body is the pipe's other end. The Key is the
// URL's package until Resolve names it: refusals before the body is read
// are audited under it.
func (s *publishStream) start() {
	s.started = true
	pr, pw := io.Pipe()
	s.pw = pw
	go func() {
		defer close(s.done)
		// A writer still decoding into the pipe is stopped whatever
		// Publish did.
		defer pr.CloseWithError(errPublishReturned)
		s.m, s.err = s.h.f.deps.Hosted.Publish(s.ctx, hosted.Upload{
			Repo: s.h.repo, Key: s.name, Package: s.name, Name: s.name,
			Kind: store.KindFile, ContentType: tarballType,
			Body: pr, Length: -1, Caller: s.c,
			// npm answers "cannot publish over" to the same bytes again
			// (Plan R ruling R4).
			RefuseIdentical: true,
			Resolve:         s.resolve,
			Check:           s.check,
		})
	}()
}

// finish hands ReadPut's result to Resolve and ends the tarball: a body that
// failed ends it with the body's error, which Publish counts as failed and
// does not audit; anything else ends it, and Resolve says what the body
// was. It returns what Publish returned.
func (s *publishStream) finish(put *Put, err error) (*store.Meta, error) {
	s.put, s.readErr = put, err
	close(s.parsed)
	switch {
	case err == nil, errors.Is(err, ErrRefused), errors.Is(err, ErrTarballWrite):
		s.pw.Close()
	default:
		s.pw.CloseWithError(err)
	}
	<-s.done
	return s.m, s.err
}

// resolve names the publish once its body is read whole (hosted.Upload's
// Resolve): the key of its version (ruling R1), the package, and the tag
// the body sets. A body refused after its tarball is refused here, audited
// by Publish with the Refusal's text. The staged file is what ReadPut
// decoded, byte for byte through the pipe, so its digests are the body's
// and are not compared again (Plan R ruling R32).
func (s *publishStream) resolve(hosted.Staged) (hosted.Resolved, error) {
	<-s.parsed
	switch err := s.readErr; {
	case errors.Is(err, ErrRefused):
		return hosted.Resolved{}, asAudited(err)
	case err != nil:
		return hosted.Resolved{}, fmt.Errorf("%w: %w", hosted.ErrBody, err)
	case s.put == nil || s.put.Publish == nil:
		return hosted.Resolved{}, errors.New("npm: a body whose tarball was staged is no publish")
	}
	p := s.put.Publish
	return hosted.Resolved{
		Key: hosted.NPMKey(p.Name, p.Version), Package: p.Name, Name: p.Name, Version: p.Version, Tags: []string{p.Tag},
	}, nil
}

// auditedRefusal is a Refusal that Publish audits: its text is the
// Refusal's reason alone (its words, or the core's for the same refusal),
// which the audit record keeps, as RefuseUpload's before the tarball.
type auditedRefusal struct{ r *Refusal }

func (e auditedRefusal) Error() string { return e.r.reason() }

func (e auditedRefusal) Unwrap() error { return e.r }

// asAudited is err as Publish audits it: a Refusal's words alone; any other
// error as it is.
func asAudited(err error) error {
	var r *Refusal
	if errors.As(err, &r) {
		return auditedRefusal{r}
	}
	return err
}

// check is the publish's check, run by Publish on the staged tarball under
// the package lock (Plan R rulings R5, R7, R16): its package.json against
// the body's name and version, then the version's record. A client that
// leaves while its publish waits for a tarball read is a body that failed,
// not a refusal (Plan Q ruling Q40).
func (s *publishStream) check(st hosted.Staged) (hosted.Derived, error) {
	p := s.put.Publish
	facts, err := ReadPackageTar(s.ctx, st.Path)
	switch {
	case errors.Is(err, ErrRefused):
		return hosted.Derived{}, asAudited(err)
	case err != nil && s.ctx.Err() != nil:
		return hosted.Derived{}, fmt.Errorf("%w: the client left while the publish waited for a tarball read: %w", hosted.ErrBody, err)
	case err != nil:
		return hosted.Derived{}, err
	}
	if err := facts.Check(p.Name, p.Version); err != nil {
		return hosted.Derived{}, asAudited(err)
	}
	rec, err := BuildVersion(p, facts, s.c.Principal.Name)
	if err != nil {
		return hosted.Derived{}, asAudited(err)
	}
	return hosted.Derived{Name: p.Name, Version: p.Version, Format: rec.Format, Summary: rec.Summary}, nil
}

// published answers what Publish returned for the publish p, nil when its
// body was not read whole (Plan R rulings R4, R26), with the statuses and
// words of the public registry where npm expects them: 403 "You cannot
// publish over the previously published versions" for a version that exists
// or existed, whose bytes are the same or not.
func (h *hostedHandler) published(w http.ResponseWriter, r *http.Request, name string, p *Publish, m *store.Meta, err error) cache.Outcome {
	var ref *Refusal
	var same *hosted.SameFileError
	version, tag := "", ""
	if p != nil {
		version, tag = p.Version, p.Tag
	}
	cannot := func(v, why string) cache.Outcome {
		return jsonFail(w, http.StatusForbidden, cache.Refused, "You cannot publish over the previously published versions: "+v+"."+why)
	}
	switch {
	case err == nil:
		w.Header().Set("ETag", `"`+m.SHA256+`"`)
		return answerOK(w, cache.Published)
	case errors.Is(err, hosted.ErrPointerNotSet):
		// The version is published; its tag is not (ruling R26): a retry
		// would be refused as existing, so the answer says what to run.
		h.f.deps.Logger.Warn("npm: a version was published without its dist-tag", "repo", h.repo.Name, "key", m.Key, "err", err)
		return jsonFail(w, http.StatusInternalServerError, cache.Failed, fmt.Sprintf(
			"%s@%s was published but its dist-tag %s was not set: run npm dist-tag add %s@%s %s", name, version, tag, name, version, tag))
	case errors.As(err, &ref):
		w.Header().Set("Connection", "close")
		return jsonFail(w, ref.Status, cache.Refused, ref.Msg)
	case errors.As(err, &same):
		// The same version under another case of its prerelease (ruling
		// R3): one tarball on a case-insensitive filesystem.
		other := versionOfKey(name, same.Other)
		why := " (it is the version " + other + " under another case)"
		if same.Deleted {
			why = " (it is the version " + other + " under another case, which was deleted; npm versions are never reused)"
		}
		return cannot(versionOfKey(name, same.Key), why)
	case errors.Is(err, hosted.ErrIndexNotReady):
		return notReady(w)
	case errors.Is(err, hosted.ErrHeld):
		return jsonFail(w, http.StatusConflict, cache.Refused, heldText(err, "the version"))
	case errors.Is(err, hosted.ErrUndescribed):
		return jsonFail(w, http.StatusConflict, cache.Refused,
			"the stored tarball does not match its sidecar (an interrupted write): ask an admin (kissmirror index restamp)")
	case errors.Is(err, hosted.ErrUnreadable):
		return jsonFail(w, http.StatusConflict, cache.Refused,
			"the version's sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)")
	case errors.Is(err, hosted.ErrLost):
		return jsonFail(w, http.StatusConflict, cache.Refused,
			"the version's tarball is lost from the store and its sidecar names other bytes: publish the original to restore it, "+
				"or ask an admin to accept the loss (kissmirror admin reconcile --accept-missing)")
	case errors.Is(err, hosted.ErrTombstone):
		return cannot(version, " (it was deleted; npm versions are never reused)")
	case errors.Is(err, hosted.ErrExists):
		return cannot(version, "")
	case errors.Is(err, hosted.ErrReadOnly):
		return readOnlyRepo(w)
	case errors.Is(err, hosted.ErrPackageFull):
		// The package holds the most a hosted npm package may (ruling R34):
		// its packument could not be served whole past it.
		msg := "the package's metadata would pass 64 MiB, the most a hosted npm package holds: an admin's retention is the remedy"
		if full := (*hosted.PackageFullError)(nil); errors.As(err, &full) && full.Versions {
			msg = "the package has 10,000 versions, the most a hosted npm package holds: an admin's retention is the remedy"
		}
		return jsonFail(w, http.StatusRequestEntityTooLarge, cache.Refused, msg)
	case errors.Is(err, hosted.ErrTooLarge):
		w.Header().Set("Connection", "close")
		return jsonFail(w, http.StatusRequestEntityTooLarge, cache.Refused, "larger than max_upload ("+h.repo.MaxUpload.String()+")")
	case errors.Is(err, hosted.ErrNoSpace):
		return jsonFail(w, http.StatusInsufficientStorage, cache.Failed, "not enough disk space for the publish")
	case errors.Is(err, hosted.ErrUnaudited):
		return jsonFail(w, http.StatusServiceUnavailable, cache.Failed, "the audit log cannot be written, so nothing was published")
	case errors.Is(err, hosted.ErrBody),
		r.Context().Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return bodyFailed(w, r)
	case errors.Is(err, syscall.EILSEQ):
		return jsonFail(w, http.StatusBadRequest, "", "that name cannot name a file on this filesystem")
	case errors.Is(err, hosted.ErrTombstoneConflict):
		return jsonFail(w, http.StatusConflict, cache.Refused, "the version's tombstone would have the name of another file's: ask an admin")
	case errors.Is(err, hosted.ErrInvalid):
		return jsonFail(w, http.StatusBadRequest, cache.Refused, invalidText(err))
	}
	h.f.deps.Logger.Warn("npm: publish failed", "repo", h.repo.Name, "package", name, "err", err)
	return jsonFail(w, http.StatusInternalServerError, cache.Failed, "the publish could not be stored")
}

// versionOfKey is the version of a tarball key of name, <name>/-/<unscoped>-
// <version>.tgz, or the key itself when it is not one.
func versionOfKey(name, key string) string {
	v, ok := strings.CutPrefix(key, name+sep+unscoped(name)+"-")
	if !ok {
		return key
	}
	if v, ok = strings.CutSuffix(v, ".tgz"); !ok {
		return key
	}
	return v
}

// invalidText is the words of a hosted.ErrInvalid, without its prefixes.
func invalidText(err error) string {
	return strings.TrimPrefix(strings.TrimPrefix(err.Error(), "hosted: "), "invalid request: ")
}

// heldText is the words of a hold's refusal.
func heldText(err error, what string) string {
	why := ""
	if he := (*hosted.HeldError)(nil); errors.As(err, &he) {
		why = " (" + he.Reason + ")"
	}
	return what + " is held" + why + ": release it first (kissmirror release, admin)"
}
