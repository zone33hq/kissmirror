package pypi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/index"
	"github.com/jonhicks/kissmirror/internal/store"
)

// A hosted pypi repo (hosted spec §8.2, Plan Q rulings Q7 to Q12, Q20,
// Q21): POST /<repo>/ (or /<repo>/legacy/) is the legacy upload form that
// twine, uv and poetry speak; /simple/ and /simple/<project>/ are the PEP 503
// and PEP 691 pages, rendered from the index; /files/_hosted/<project>/<file>
// serves a file, and <file>.metadata a wheel's core metadata (PEP 658) from
// its record, and a DELETE of it deletes the file (Plan Q ruling Q33). Who
// may do what is the server's admission (read, write, delete); what a write
// may do is here and in the hosted package.

// maxFormOverhead is the most bytes an upload's body holds besides its file:
// the form's head (its fields, their part headers, the boundaries) and its
// tail. A declared Content-Length past max_upload by more than it is a file
// past max_upload, which Publish refuses before a byte of it is read (Plan Q
// ruling Q7; Q17 raised the head bound to 3 MiB).
const maxFormOverhead = maxFormHead + maxFormTail

// hostedPageAPIVersion is what a hosted JSON page declares: it carries the
// sizes, upload times and versions of PEP 700.
const hostedPageAPIVersion = "1.1"

// hostedFileCSP is what every hosted answer carries that holds what a writer
// uploaded (Plan P's hosted raw rule, hosted spec §14): it is served from
// the mirror's own origin, where the admin UI lives, so it must never run as
// that origin, nor be sniffed into something it was not declared as.
const hostedFileCSP = "default-src 'none'; sandbox"

func setHostedSecurity(h http.Header) {
	h.Set("Content-Security-Policy", hostedFileCSP)
	h.Set("X-Content-Type-Options", "nosniff")
}

// hostedHandler serves one hosted pypi repo.
type hostedHandler struct {
	f    *Format
	repo *config.Repo
	// idle is the upload's rolling read deadline (hosted.UploadIdle); the
	// tests shorten it.
	idle time.Duration
}

func (h *hostedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	out := h.serve(w, r)
	h.f.deps.Engine.Record(r, h.repo.Name, out, time.Since(start))
	if out.Aborted() {
		panic(http.ErrAbortHandler)
	}
}

// pages is the repoHandler whose answers the hosted pages share: send, the
// root listing's rendering.
func (h *hostedHandler) pages() *repoHandler { return &repoHandler{f: h.f, repo: h.repo} }

func (h *hostedHandler) serve(w http.ResponseWriter, r *http.Request) cache.Outcome {
	if h.f.deps.Hosted == nil {
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "hosted repos are not served here")
	}
	p := r.URL.Path
	switch p {
	case "/", "/legacy", "/legacy/":
		// The upload URL: the repo's own, or the legacy path some clients
		// default to (Plan Q ruling Q7).
		switch r.Method {
		case http.MethodPost:
			return h.upload(w, r)
		case http.MethodGet, http.MethodHead:
			return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found: the index is at simple/")
		}
		return refuseMethod(w, "GET, HEAD, POST")
	}
	if strings.HasPrefix(p, fileURLPrefix) && r.Method == http.MethodDelete {
		return h.deleteFile(w, r, strings.TrimPrefix(p, fileURLPrefix))
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if strings.HasPrefix(p, fileURLPrefix) {
			return refuseMethod(w, "GET, HEAD, DELETE")
		}
		return refuseMethod(w, "GET, HEAD")
	}
	switch {
	case p == "/simple/":
		return h.root(w, r)
	case p == "/simple":
		return redirect(w, r, "simple/")
	case strings.HasPrefix(p, pageURLPrefix):
		return h.servePage(w, r, strings.TrimPrefix(p, pageURLPrefix))
	case strings.HasPrefix(p, fileURLPrefix):
		return h.serveFile(w, r, strings.TrimPrefix(p, fileURLPrefix))
	}
	return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
}

func refuseMethod(w http.ResponseWriter, allow string) cache.Outcome {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	// A refused method has no result (spec §6.8).
	return cache.Outcome{Status: http.StatusMethodNotAllowed}
}

// redirect answers a 301 to a relative target, with no result, as the proxy
// pages do.
func redirect(w http.ResponseWriter, r *http.Request, to string) cache.Outcome {
	w.Header().Set("Location", to)
	w.Header().Set("Cache-Control", "max-age=600")
	w.WriteHeader(http.StatusMovedPermanently)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte("moved permanently\n"))
	}
	return cache.Outcome{Status: http.StatusMovedPermanently}
}

// writer is the request's caller, who must be someone: the anonymous group
// never writes to a hosted repo (hosted spec §6.1 step 1), whatever the
// admission let through.
func writer(w http.ResponseWriter, r *http.Request) (authz.Caller, *cache.Outcome) {
	c, ok := authz.CallerFrom(r.Context())
	if !ok || c.Principal.Kind == auth.KindAnonymous || c.Principal.Name == "" {
		out := cache.Fail(w, http.StatusUnauthorized, cache.Refused, "", "a write needs credentials")
		return authz.Caller{}, &out
	}
	return c, nil
}

// refusal is an upload refused for what the client sent (Plan Q rulings Q7,
// Q8): the form, the file name, what the file says against the form. It is
// answered 400 with its text, the "pypi: " of this package's errors left out.
type refusal struct{ err error }

func (e *refusal) Error() string { return e.err.Error() }
func (e *refusal) Unwrap() error { return e.err }

func refused(format string, args ...any) error {
	return &refusal{fmt.Errorf("pypi: "+format, args...)}
}

// clientText is what a client is told of an error of this package.
func clientText(err error) string { return strings.TrimPrefix(err.Error(), "pypi: ") }

// contentReader is the file of an upload: the form's content part. At its
// end it reads the rest of the form (UploadForm.Finish), so that a part
// after the file is known before the file is published, and the check
// refuses it (Plan Q ruling Q7).
type contentReader struct {
	form      *UploadForm
	finished  bool
	finishErr error
}

func (c *contentReader) Read(p []byte) (int, error) {
	n, err := c.form.Content.Read(p)
	if err == io.EOF && !c.finished {
		c.finished = true
		c.finishErr = c.form.Finish()
	}
	return n, err
}

// upload answers POST /<repo>/ (hosted spec §8.2, Plan Q rulings Q7 to
// Q11): the form is read up to its content part, the file name gives the key,
// and Publish stages the file and runs check on it under the package lock.
// Every refusal of the caller is audited: before a key exists through
// RefuseUpload, after through Publish (Plan Q ruling Q8).
func (h *hostedHandler) upload(w http.ResponseWriter, r *http.Request) cache.Outcome {
	c, denied := writer(w, r)
	if denied != nil {
		return *denied
	}
	ctx := r.Context()
	// A refusal before the body is read whole leaves the rest of it
	// unread: the connection closes after the answer, rather than
	// net/http reading up to 256 KiB of what was refused.
	early := func() { w.Header().Set("Connection", "close") }
	if h.repo.ReadOnly {
		// Frozen (hosted spec §4): audited like every refusal, before a
		// byte of the form is read (hosted spec §14).
		h.f.deps.Hosted.RefuseUpload(ctx, c, h.repo.Name, "", "read_only")
		early()
		return refuseMethod(w, "GET, HEAD")
	}
	body := hosted.IdleBody(w, r.Body, h.idle)
	form, err := ReadUploadForm(r.Header.Get("Content-Type"), body)
	if err != nil {
		early()
		if !errors.Is(err, ErrBadForm) {
			h.f.deps.Hosted.FailedUpload(h.repo.Name)
			return h.bodyFailed(w, r)
		}
		h.f.deps.Hosted.RefuseUpload(ctx, c, h.repo.Name, "", clientText(err))
		return cache.Fail(w, http.StatusBadRequest, cache.Refused, "", clientText(err))
	}
	d, err := ParseDistFilename(form.Filename)
	if err != nil {
		early()
		h.f.deps.Hosted.RefuseUpload(ctx, c, h.repo.Name, form.Filename, clientText(err))
		return cache.Fail(w, http.StatusBadRequest, cache.Refused, "", clientText(err))
	}
	key := fileKeyFor(d.Project, d.Filename)
	if !validKey(key) {
		early()
		msg := "the file name " + strconv.Quote(d.Filename) + " cannot name a file here"
		h.f.deps.Hosted.RefuseUpload(ctx, c, h.repo.Name, d.Filename, msg)
		return cache.Fail(w, http.StatusBadRequest, cache.Refused, "", msg)
	}
	// The file's length is not known: the body is the form. A declared
	// Content-Length past max_upload by more than the form around the file
	// can hold is a file past it, which Publish refuses, audited, before a
	// byte of the file is read; any other body is cut at max_upload while it
	// streams (Plan Q ruling Q7).
	length := int64(-1)
	if limit := int64(h.repo.MaxUpload); limit > 0 && r.ContentLength > limit+maxFormOverhead {
		length = r.ContentLength - maxFormOverhead
	}
	content := &contentReader{form: form}
	m, err := h.f.deps.Hosted.Publish(ctx, hosted.Upload{
		Repo: h.repo, Key: key, Package: hosted.PackageOf(h.repo, key),
		Name: d.Project, Version: d.Version, Kind: store.KindFile, ContentType: fileContentType,
		Body: content, Length: length, Caller: c,
		Check:    func(st hosted.Staged) (hosted.Derived, error) { return checkUpload(ctx, form, content, d, st) },
		SameFile: func(other string) bool { return sameFile(d, other) },
	})
	return h.published(w, r, d.Filename, m, err)
}

// sameFile reports whether the key of another file of d's project names
// the same file as d (Plan Q ruling Q28): a file name of the same identity,
// however it is spelt.
func sameFile(d Dist, key string) bool {
	_, file, ok := strings.Cut(strings.TrimPrefix(key, filePrefix), "/")
	if !ok {
		return false
	}
	other, err := ParseDistFilename(file)
	return err == nil && other.Identity() == d.Identity()
}

// bodyFailed answers an upload whose body could not be read: the client
// went away, or stalled past the idle deadline, which cancels the request's
// context too. It is not a refusal, and is not audited, as a raw upload's
// (Plan P). The answer is written even when the context is done: a handler
// that writes nothing answers 200, which twine takes for a publish, and a
// stalled client may still be there to read it. The request is recorded as
// 499 then, the client's own end.
func (h *hostedHandler) bodyFailed(w http.ResponseWriter, r *http.Request) cache.Outcome {
	w.Header().Set("Connection", "close")
	out := cache.Fail(w, http.StatusBadRequest, "", "", "the upload's body could not be read whole")
	if r.Context().Err() != nil {
		return cache.Outcome{Status: 499}
	}
	return out
}

// published answers what Publish returned, with the statuses PyPI.org
// answers (Plan Q ruling Q9): twine expects a 200, and its --skip-existing
// recognises "File already exists" in a 400.
func (h *hostedHandler) published(w http.ResponseWriter, r *http.Request, file string, m *store.Meta, err error) cache.Outcome {
	var ref *refusal
	var same *hosted.SameFileError
	switch {
	case err == nil, errors.Is(err, hosted.ErrIdentical):
		if m != nil {
			w.Header().Set("ETag", `"`+m.SHA256+`"`)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		msg := "OK\n"
		if err != nil {
			// A retried job: what is stored is what was sent.
			msg = "OK: identical to what is stored, nothing changed\n"
		}
		w.Write([]byte(msg))
		return cache.Outcome{Result: cache.Published, Status: http.StatusOK}
	case errors.As(err, &ref):
		w.Header().Set("Connection", "close")
		return cache.Fail(w, http.StatusBadRequest, cache.Refused, "", clientText(ref))
	case errors.As(err, &same):
		// The same file under another spelling of its name (Plan Q ruling
		// Q28), in PyPI's words, which name the file that is.
		other := path.Base(same.Other)
		if same.Deleted {
			return cache.Fail(w, http.StatusBadRequest, cache.Refused, "",
				"This filename has already been used, use a different version: "+file+" is the file "+other+", which was deleted and whose tombstone stands")
		}
		// "Stored" only for a file that is there (Plan Q ruling Q43): a
		// lost file keeps its row and its sidecar until an admin accepts the
		// loss, and its respelling is refused all the same.
		which := "which is stored"
		switch _, err := h.f.deps.Hosted.Record(r.Context(), h.repo.Name, same.Other); {
		case errors.Is(err, hosted.ErrNotFound):
			which = "which was stored and is lost: upload it under its own name to restore it"
		case err != nil:
			which = "which is recorded"
		}
		return cache.Fail(w, http.StatusBadRequest, cache.Refused, "", "File already exists: "+file+" is the file "+other+", "+which)
	case errors.Is(err, hosted.ErrIndexNotReady):
		// The files of the project are read from the index, which is
		// being built.
		w.Header().Set("Retry-After", "30")
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the index is being built: uploads are back in a moment")
	case errors.Is(err, hosted.ErrHeld):
		why := ""
		if he := (*hosted.HeldError)(nil); errors.As(err, &he) {
			why = " (" + he.Reason + ")"
		}
		return cache.Fail(w, http.StatusConflict, cache.Refused, "", file+" is held"+why+": release it first (kissmirror release, admin)")
	case errors.Is(err, hosted.ErrTombstone):
		return cache.Fail(w, http.StatusBadRequest, cache.Refused, "",
			"This filename has already been used, use a different version: "+file+" was deleted and its tombstone stands")
	case errors.Is(err, hosted.ErrUndescribed):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			file+": the stored file does not match its sidecar (an interrupted write): ask an admin (kissmirror index restamp)")
	case errors.Is(err, hosted.ErrUnreadable):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			file+": its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)")
	case errors.Is(err, hosted.ErrLost):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			file+": its bytes are lost from the store and its sidecar names other bytes: upload the original to restore it, "+
				"or ask an admin to accept the loss (kissmirror admin reconcile --accept-missing)")
	case errors.Is(err, hosted.ErrExists):
		// A release is never replaced (hosted spec §8.2): the text is
		// PyPI's, which twine upload --skip-existing recognises.
		return cache.Fail(w, http.StatusBadRequest, cache.Refused, "", "File already exists: "+file+" is stored with other bytes")
	case errors.Is(err, hosted.ErrReadOnly):
		return refuseMethod(w, "GET, HEAD")
	case errors.Is(err, hosted.ErrTooLarge):
		// The connection closes after the answer: net/http would otherwise
		// read up to 256 KiB of the body it refused before answering.
		w.Header().Set("Connection", "close")
		return cache.Fail(w, http.StatusRequestEntityTooLarge, cache.Refused, "",
			"larger than max_upload ("+h.repo.MaxUpload.String()+")")
	case errors.Is(err, hosted.ErrNoSpace):
		return cache.Fail(w, http.StatusInsufficientStorage, cache.Failed, "", "not enough disk space for the upload")
	case errors.Is(err, hosted.ErrUnaudited):
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the audit log cannot be written, so nothing was stored")
	case errors.Is(err, hosted.ErrBody),
		r.Context().Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		// The body could not be read, or the client left while the upload
		// waited for the disk: nothing to audit.
		return h.bodyFailed(w, r)
	case errors.Is(err, syscall.EILSEQ):
		// A name the filesystem refuses: no file can have it here.
		return cache.Fail(w, http.StatusBadRequest, "", "", "that file name cannot name a file on this filesystem")
	case errors.Is(err, hosted.ErrTombstoneConflict):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			file+": its tombstone would have the name of another file's: use another file name")
	}
	h.f.deps.Logger.Warn("upload failed", "repo", h.repo.Name, "file", file, "err", err)
	return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the upload could not be stored")
}

// formatDoc is a hosted pypi file's record format document (Plan Q ruling
// Q11): the Requires-Python it declares, and a wheel's METADATA with its
// sha256, which .metadata serves.
type formatDoc struct {
	RequiresPython string `json:"requires_python,omitempty"`
	Metadata       []byte `json:"metadata,omitempty"` // base64 in JSON
	MetadataSHA256 string `json:"metadata_sha256,omitempty"`
}

// summaryDoc is a hosted pypi file's record summary (Plan Q ruling Q20):
// what its project's page shows of it besides its name and hash, which the
// index row carries.
type summaryDoc struct {
	RequiresPython string `json:"requires_python,omitempty"`
	MetadataSHA256 string `json:"metadata_sha256,omitempty"`
	MetadataSize   int64  `json:"metadata_size,omitempty"`
}

// checkUpload is the check of an upload, run by Publish on the staged file
// under the package lock (hosted spec §8.2, Plan Q rulings Q7, Q8, Q10,
// Q11): the rest of the form after the file, the form's name, version,
// filetype and sha256_digest against the file name and the file, a wheel's
// METADATA against its file name, an sdist's requires_python. It derives
// the record's name, version, format document and summary. A refusal is a
// *refusal; any other error is the server's, or hosted.ErrBody when the
// upload waited for a wheel read (maxWheelReads) until its client left.
func checkUpload(ctx context.Context, form *UploadForm, content *contentReader, d Dist, st hosted.Staged) (hosted.Derived, error) {
	if !content.finished {
		return hosted.Derived{}, errors.New("pypi: the upload was staged before its content part ended")
	}
	if err := content.finishErr; err != nil {
		if errors.Is(err, ErrBadForm) {
			return hosted.Derived{}, &refusal{err}
		}
		// The body failed after the file's bytes, while the rest of the
		// form was read: the client went, or stalled, as it may during the
		// file (Plan Q ruling Q34).
		return hosted.Derived{}, fmt.Errorf("%w: %w", hosted.ErrBody, err)
	}
	if err := checkForm(form, d, st); err != nil {
		return hosted.Derived{}, err
	}
	var doc formatDoc
	var sum summaryDoc
	if d.Kind == KindWheel {
		wm, err := readWheelBounded(ctx, st.Path, d)
		switch {
		case errors.Is(err, ErrBadWheel):
			return hosted.Derived{}, &refusal{err}
		case err != nil:
			return hosted.Derived{}, err
		}
		doc = formatDoc{RequiresPython: wm.RequiresPython, Metadata: wm.Metadata, MetadataSHA256: wm.SHA256}
		sum = summaryDoc{RequiresPython: wm.RequiresPython, MetadataSHA256: wm.SHA256, MetadataSize: int64(len(wm.Metadata))}
	} else {
		// An sdist is not opened (Plan Q ruling Q10): what it requires is
		// what the form says, bounded as a wheel's METADATA is.
		rp := strings.TrimSpace(form.Value("requires_python"))
		if len(rp) > MaxRequiresPython || !isPrintableASCII(rp) {
			return hosted.Derived{}, refused("the form's requires_python is not printable ASCII within %d bytes", MaxRequiresPython)
		}
		doc.RequiresPython, sum.RequiresPython = rp, rp
	}
	derived := hosted.Derived{Name: d.Project, Version: d.Version}
	var err error
	if doc.RequiresPython != "" || len(doc.Metadata) > 0 {
		if derived.Format, err = json.Marshal(doc); err != nil {
			return hosted.Derived{}, err
		}
	}
	if sum != (summaryDoc{}) {
		// json.Marshal escapes <, > and & as the sidecar holds them, so
		// that this is the size the record's bound measures.
		if derived.Summary, err = json.Marshal(sum); err != nil {
			return hosted.Derived{}, err
		}
		if len(derived.Summary) > store.MaxRecordSummary {
			return hosted.Derived{}, refused("the Requires-Python %.80q is too long to be recorded", sum.RequiresPython)
		}
	}
	return derived, nil
}

// readWheel reads a wheel's METADATA; tests replace it.
var readWheel = ReadWheelMetadata

// readWheelBounded reads a wheel's METADATA as one of the maxWheelReads at
// once, each holding its wheel's directory (Plan Q ruling Q32). A client
// that leaves while its upload waits for a read is a body that failed, not
// a refusal: hosted.ErrBody, unaudited (Plan Q ruling Q40). The read is
// given back however the reading ends, a panic included.
func readWheelBounded(ctx context.Context, path string, d Dist) (*WheelMetadata, error) {
	release, err := acquireWheelRead(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: the client left while the upload waited for a wheel read: %w", hosted.ErrBody, err)
	}
	defer release()
	return readWheel(path, d)
}

// checkForm compares what the form says with the file name and the file
// (hosted spec §8.2): the name and the version, required, compared
// normalised; the filetype and the sha256_digest when they are sent.
func checkForm(form *UploadForm, d Dist, st hosted.Staged) error {
	name := form.Value("name")
	switch {
	case name == "":
		return refused("the form has no name field")
	case Normalize(name) != d.Project:
		return refused("the form's name %.80q is not the project of the file %s (%s)", name, d.Filename, d.Project)
	}
	version := form.Value("version")
	if version == "" {
		return refused("the form has no version field")
	}
	v, err := NormalizeVersion(version)
	switch {
	case err != nil:
		return refused("the form's version %.80q is not a PEP 440 version", version)
	case v != d.Version:
		return refused("the form's version %s is not the version of the file %s (%s)", v, d.Filename, d.Version)
	}
	if ft := form.Value("filetype"); ft != "" && ft != d.Kind.String() {
		return refused("the form's filetype %.40q is not the file's (%s)", ft, d.Kind)
	}
	if digest := strings.ToLower(strings.TrimSpace(form.Value("sha256_digest"))); digest != "" && digest != st.SHA256 {
		return refused("the file's sha256 is %s, not the form's sha256_digest %.80q", st.SHA256, digest)
	}
	return nil
}

// servePage routes a project page: rest is what follows /simple/. A name
// that is not normalised, or a missing trailing slash, is a 301 to the
// canonical URL, as the proxy pages (spec §8.2).
func (h *hostedHandler) servePage(w http.ResponseWriter, r *http.Request, rest string) cache.Outcome {
	name, slash := strings.CutSuffix(rest, "/")
	if name == "" || strings.Contains(name, "/") {
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	}
	if !slash || !IsNormalized(name) {
		to := url.PathEscape(Normalize(name)) + "/"
		if slash {
			to = "../" + to
		}
		return redirect(w, r, to)
	}
	if !validKey(fileKeyFor(name, "x")) {
		return cache.Fail(w, http.StatusBadRequest, "", "", "that path cannot name an object here")
	}
	return h.page(w, r, name)
}

// page answers GET /<repo>/simple/<project>/ from the index (hosted spec
// §8.2, Plan Q rulings Q12, Q20, Q21): the rows of the project's files,
// rendered through the proxy pages' renderers and cached under the
// project's generation, read before the rows. The ETag is the generation:
// a client revalidates every time (no-cache), and gets a 304 until the
// project changes.
func (h *hostedHandler) page(w http.ResponseWriter, r *http.Request, project string) cache.Outcome {
	out, ok := Negotiate(r.Header.Get("Accept"))
	if !ok {
		w.Header().Set("Vary", "Accept")
		http.Error(w, "no acceptable representation: ask for HTML or PEP 691 JSON", http.StatusNotAcceptable)
		return cache.Outcome{Status: http.StatusNotAcceptable}
	}
	// A page cached from rows that a failed write has since made wrong is
	// not served, like one that would be rendered from them (Plan Q final
	// review I2).
	if !h.f.deps.Hosted.IndexReady() {
		w.Header().Set("Retry-After", "30")
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the index is being built: pages are back in a moment")
	}
	gen := h.f.deps.Hosted.Generation(h.repo.Name, project)
	k := pageKey{repo: h.repo.Name, upstream: store.HostedUpstream, project: project, json: out.IsJSON(), gen: gen}
	doc, ok := h.f.pages.Get(k)
	if !ok {
		// One render per page and generation, whatever the requests waiting
		// for it (Plan Q ruling Q35); it goes on if the request that runs it
		// leaves, for the others.
		var err error
		doc, err = h.f.renders.do(r.Context(), k, func() (*rendered, error) {
			return h.render(context.WithoutCancel(r.Context()), k)
		})
		switch {
		case errors.Is(err, hosted.ErrIndexNotReady):
			w.Header().Set("Retry-After", "30")
			return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the index is being built: pages are back in a moment")
		case r.Context().Err() != nil:
			return cache.Outcome{Status: 499}
		case err != nil:
			var rp *renderPanic
			if errors.As(err, &rp) {
				rp.log(h.f.deps.Logger, "repo", h.repo.Name, "project", project)
			}
			return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the page could not be read")
		case doc == nil:
			return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
		}
	}
	if doc.status != 0 {
		return cache.Fail(w, doc.status, cache.Failed, "", string(doc.body))
	}
	pageSecurity(w.Header())
	return h.pages().send(w, r, doc.body, doc.etag, out.ContentType(), "no-cache", cache.Hit, "")
}

// render renders the page of k from the index and caches it under k (Plan Q
// rulings Q20, Q21, Q35): nil for a project with no file. A project of more
// than 10,000 files is a failure cached as a page is, under its
// generation, and logged once for it: a page that misses files is never
// served, and retention is the remedy. Any other error is logged and not
// cached; the index being built is not an error to log.
func (h *hostedHandler) render(ctx context.Context, k pageKey) (*rendered, error) {
	rows, err := h.f.deps.Hosted.Rows(ctx, h.repo.Name, k.project)
	switch {
	case errors.Is(err, hosted.ErrTooManyFiles):
		h.f.deps.Logger.Error("pypi: hosted page not served: the project has too many files; retention is the remedy",
			"repo", h.repo.Name, "project", k.project, "err", err)
		doc := &rendered{status: http.StatusInternalServerError,
			body: []byte("the project has more than 10,000 files: its page cannot be served whole, and an admin's retention is the remedy")}
		h.f.pages.Put(k, doc)
		return doc, nil
	case errors.Is(err, hosted.ErrIndexNotReady):
		return nil, err
	case err != nil:
		h.f.deps.Logger.Error("pypi: hosted page not read", "repo", h.repo.Name, "project", k.project, "err", err)
		return nil, err
	}
	p := hostedPage(k.project, rows)
	if len(p.Files) == 0 {
		return nil, nil
	}
	kind := "html"
	var body []byte
	if k.json {
		if body, err = RenderJSON(p, store.HostedUpstream); err != nil {
			h.f.deps.Logger.Error("pypi: hosted page not rendered", "repo", h.repo.Name, "project", k.project, "err", err)
			return nil, err
		}
		kind = "json"
	} else {
		body = RenderHTML(p, store.HostedUpstream)
	}
	doc := &rendered{body: body, etag: `W/"g` + strconv.FormatUint(k.gen, 10) + "-" + kind + `"`}
	h.f.pages.Put(k, doc)
	return doc, nil
}

// pageSecurity are the headers of a hosted page or listing: it shows what
// writers uploaded (file names, a Requires-Python), escaped, and runs
// nothing; a browser that opens it sandboxes it, as it does a hosted file
// (Plan Q final review M4).
func pageSecurity(h http.Header) {
	h.Set("Content-Security-Policy", hostedFileCSP)
	h.Set("X-Content-Type-Options", "nosniff")
}

// hostedPage is the page of a project built from its index rows (Plan Q
// ruling Q20): each file with its sha256, its size and upload time (PEP
// 700), its Requires-Python, its yank and the reason, and a wheel's core
// metadata hash (PEP 714) from the row's summary. A row whose summary does
// not decode is shown without it.
func hostedPage(project string, rows []index.Row) *Page {
	p := &Page{Name: project, Versions: []string{}}
	prefix := filePrefix + project + "/"
	seen := map[string]bool{}
	for _, row := range rows {
		file, ok := strings.CutPrefix(row.Key, prefix)
		if !ok || file == "" || strings.Contains(file, "/") {
			continue
		}
		var sum summaryDoc
		if row.Summary != "" && json.Unmarshal([]byte(row.Summary), &sum) != nil {
			sum = summaryDoc{}
		}
		f := File{
			Filename: file, Hashes: map[string]string{"sha256": row.SHA256},
			RequiresPython: sum.RequiresPython, Size: row.Size,
			Yanked: row.State == store.StateYanked, YankedReason: row.StateReason,
		}
		if !row.PublishedAt.IsZero() {
			f.UploadTime = row.PublishedAt.UTC().Format("2006-01-02T15:04:05.000000Z")
		}
		if isHexSHA256(sum.MetadataSHA256) {
			f.CoreMetadata = &MetadataRef{Hashes: map[string]string{"sha256": sum.MetadataSHA256}}
		}
		p.Files = append(p.Files, f)
		if row.Version != "" && !seen[row.Version] {
			seen[row.Version] = true
			p.Versions = append(p.Versions, row.Version)
		}
	}
	sort.Strings(p.Versions)
	return p
}

// isHexSHA256 reports whether s is a sha256 in lower-case hexadecimal.
func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}

// root answers GET /<repo>/simple/: the projects of the repo, from the index
// (spec §8.2), rendered again when the repo's generation moves (Plan Q
// ruling Q12) and revalidated by clients every time.
func (h *hostedHandler) root(w http.ResponseWriter, r *http.Request) cache.Outcome {
	out, ok := Negotiate(r.Header.Get("Accept"))
	if !ok {
		w.Header().Set("Vary", "Accept")
		http.Error(w, "no acceptable representation: ask for HTML or PEP 691 JSON", http.StatusNotAcceptable)
		return cache.Outcome{Status: http.StatusNotAcceptable}
	}
	ix := h.f.deps.Index
	if ix == nil || !h.f.deps.Hosted.IndexReady() {
		// A hosted repo's listing is its content, not a cache's: an empty
		// one would say that nothing was ever published, and one read while
		// the hosted part of the index is stale may be wrong (Plan Q final
		// review I2).
		w.Header().Set("Retry-After", "30")
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the index is being built: the listing is back in a moment")
	}
	gen := h.f.deps.Hosted.Generation(h.repo.Name, "")
	e := h.f.roots.getGen(h.repo.Name, gen)
	if e == nil {
		names, err := ix.Names(h.repo.Name)
		if err != nil {
			h.f.deps.Logger.Error("pypi: listing not read", "repo", h.repo.Name, "err", err)
			return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the listing could not be read")
		}
		e = h.pages().renderRoot(names)
		e.gen, e.byGen = gen, true
		h.f.roots.put(h.repo.Name, e)
	}
	body, etag := e.pick(out)
	pageSecurity(w.Header())
	return h.pages().send(w, r, body, etag, out.ContentType(), "no-cache", cache.Result(""), "")
}

// serveFile routes a file: rest is _hosted/<project>/<file>, the links the
// pages render (fileLink with the hosted upstream slot).
func (h *hostedHandler) serveFile(w http.ResponseWriter, r *http.Request, rest string) cache.Outcome {
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] != store.HostedUpstream || parts[1] == "" || parts[2] == "" || !IsNormalized(parts[1]) {
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	}
	project, file := parts[1], parts[2]
	if !validKey(fileKeyFor(project, file)) {
		return cache.Fail(w, http.StatusBadRequest, "", "", "that path cannot name an object here")
	}
	// A distribution file never ends in .metadata (ParseDistFilename):
	// the suffix always names the core metadata of a wheel (PEP 658).
	if dist, ok := strings.CutSuffix(file, metadataSuffix); ok {
		return h.metadata(w, r, fileKeyFor(project, dist))
	}
	setHostedSecurity(w.Header())
	if out, ok := h.f.deps.Engine.ServeStored(w, r, store.ID{Repo: h.repo.Name, Upstream: store.HostedUpstream, Key: fileKeyFor(project, file)}); ok {
		return out
	}
	return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
}

// deleteFile answers DELETE /<repo>/files/_hosted/<project>/<file> (hosted
// spec §7.1, §9.3, Plan Q ruling Q33): the delete level's, which admission
// checked, through hosted.Delete, which audits it and leaves the file's
// tombstone, so that its name, and every name of the same file, is never
// published again. The answers are a raw file's (Plan P): 204, 404, 405
// for a read_only repo, 409 for a held file, an unreadable sidecar or a
// tombstone that could not be written, 503 when the audit log cannot be
// written.
func (h *hostedHandler) deleteFile(w http.ResponseWriter, r *http.Request, rest string) cache.Outcome {
	c, denied := writer(w, r)
	if denied != nil {
		return *denied
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] != store.HostedUpstream || parts[1] == "" || parts[2] == "" || !IsNormalized(parts[1]) {
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	}
	file := parts[2]
	key := fileKeyFor(parts[1], file)
	if !validKey(key) {
		return cache.Fail(w, http.StatusBadRequest, "", "", "that path cannot name an object here")
	}
	err := h.f.deps.Hosted.Delete(r.Context(), c, h.repo, key, store.TombstoneDelete)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
		return cache.Outcome{Result: cache.Deleted, Status: http.StatusNoContent}
	case errors.Is(err, hosted.ErrNotFound):
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	case errors.Is(err, hosted.ErrReadOnly):
		return refuseMethod(w, "GET, HEAD")
	case errors.Is(err, hosted.ErrUnreadable):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			file+": its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)")
	case errors.Is(err, hosted.ErrHeld):
		why := ""
		if he := (*hosted.HeldError)(nil); errors.As(err, &he) {
			why = " (" + he.Reason + ")"
		}
		return cache.Fail(w, http.StatusConflict, cache.Refused, "", file+" is held"+why+": release it first (kissmirror release, admin)")
	case errors.Is(err, hosted.ErrTombstoneConflict):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			file+": its tombstone would have the name of another file's: ask an admin")
	case errors.Is(err, hosted.ErrChanged):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "", file+" changed while it was deleted: try again")
	case errors.Is(err, hosted.ErrUnaudited):
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the audit log cannot be written, so nothing was deleted")
	case r.Context().Err() != nil:
		return cache.Outcome{Status: 499}
	}
	h.f.deps.Logger.Warn("delete failed", "repo", h.repo.Name, "key", key, "err", err)
	return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the delete could not be completed")
}

// metadata answers GET <file>.metadata (PEP 658, Plan Q ruling Q11): the
// wheel's METADATA from its record, with its sha256, which the page
// advertises, as ETag. A file without it (an sdist) is 404, as a page that
// does not advertise it says.
func (h *hostedHandler) metadata(w http.ResponseWriter, r *http.Request, key string) cache.Outcome {
	m, err := h.f.deps.Hosted.Record(r.Context(), h.repo.Name, key)
	switch {
	case errors.Is(err, hosted.ErrNotFound), errors.Is(err, hosted.ErrUnreadable), errors.Is(err, hosted.ErrInvalid):
		// An unreadable sidecar serves nothing, as its file's GET.
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	case r.Context().Err() != nil:
		return cache.Outcome{Status: 499}
	case err != nil:
		h.f.deps.Logger.Error("pypi: record not read", "repo", h.repo.Name, "key", key, "err", err)
		return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the metadata could not be read")
	}
	var doc formatDoc
	if m.Record == nil || len(m.Record.Format) == 0 {
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found: the file has no core metadata")
	}
	if err := json.Unmarshal(m.Record.Format, &doc); err != nil {
		h.f.deps.Logger.Error("pypi: record format not read", "repo", h.repo.Name, "key", key, "err", err)
		return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the metadata could not be read")
	}
	if len(doc.Metadata) == 0 {
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found: the file has no core metadata")
	}
	sum := sha256.Sum256(doc.Metadata)
	if hex.EncodeToString(sum[:]) != doc.MetadataSHA256 {
		// What the page advertises is the hash of what was read at upload:
		// bytes that no longer match it are never served as it.
		h.f.deps.Logger.Error("pypi: core metadata does not match its sha256", "repo", h.repo.Name, "key", key)
		return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the metadata does not match its hash")
	}
	hd := w.Header()
	setHostedSecurity(hd)
	etag := `"` + doc.MetadataSHA256 + `"`
	hd.Set("ETag", etag)
	hd.Set("Content-Type", fileContentType)
	hd.Set(cache.CacheHeader, string(cache.Hit))
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return cache.Outcome{Result: cache.Hit, Status: http.StatusNotModified}
	}
	hd.Set("Content-Length", strconv.Itoa(len(doc.Metadata)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return cache.Outcome{Result: cache.Hit, Status: http.StatusOK}
	}
	n, _ := w.Write(doc.Metadata)
	return cache.Outcome{Result: cache.Hit, Status: http.StatusOK, Bytes: int64(n)}
}
