package oci

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonhicks/kissmirror/internal/auth"
	"github.com/jonhicks/kissmirror/internal/authz"
	"github.com/jonhicks/kissmirror/internal/cache"
	"github.com/jonhicks/kissmirror/internal/config"
	"github.com/jonhicks/kissmirror/internal/format"
	"github.com/jonhicks/kissmirror/internal/hosted"
	"github.com/jonhicks/kissmirror/internal/store"
)

// A hosted oci repo (hosted spec §8.4, Plan S): the push side of the
// distribution API, served from the store. Blobs are pushed monolithic
// (POST ?digest=), through an upload session (POST, PATCH, PUT ?digest=)
// or mounted from another oci repo (POST ?mount=&from=); manifests are PUT
// by tag or by digest and pulled by either; tags are listed, deleted and
// moved; referrers are listed from the manifests' subjects. Every answer
// that is not content is the registry's JSON error document (WriteError).
//
// Who may do what is the server's admission (hosted spec §7.1): GET and
// HEAD read, POST, PATCH and PUT write, DELETE deletes, but for the DELETE
// of an upload session, which cancels the caller's own push and needs write
// (authz.RequestLevel). A mount's source repo is checked here: the caller
// must read it.

// hostedOCI is what a hosted oci repo asks of the hosted service:
// *hosted.Service. It is not in format.Hosted, which every format is built
// with; the format finds it there (New).
type hostedOCI interface {
	IndexReady() bool
	Allowed(c authz.Caller, repo string, lvl auth.Level) bool
	RefuseUpload(ctx context.Context, c authz.Caller, repo, name, reason string)
	FailedUpload(repo string)
	Delete(ctx context.Context, c authz.Caller, repo *config.Repo, key, reason string) error
	PublishBlob(ctx context.Context, u hosted.OCIBlobUpload) (*store.Meta, error)
	MountBlob(ctx context.Context, c authz.Caller, repo, from *config.Repo, digest string) (*store.Meta, error)
	OpenOCIUpload(ctx context.Context, c authz.Caller, repo *config.Repo, image string) (hosted.OCIUpload, error)
	OCIUploadStatus(c authz.Caller, repo *config.Repo, image, id string) (hosted.OCIUpload, error)
	AppendOCIUpload(ctx context.Context, ch hosted.OCIChunk) (hosted.OCIUpload, error)
	FinishOCIUpload(ctx context.Context, ch hosted.OCIChunk, digest string) (*store.Meta, error)
	CancelOCIUpload(c authz.Caller, repo *config.Repo, image, id string) error
	PublishManifest(ctx context.Context, u hosted.OCIManifestUpload) (hosted.OCIPublished, error)
	ResolveTag(ctx context.Context, repo *config.Repo, image, tag string) (string, error)
	Untag(ctx context.Context, c authz.Caller, repo *config.Repo, image, tag string) error
	DeleteManifest(ctx context.Context, c authz.Caller, repo *config.Repo, image, digest string) error
	Referrers(ctx context.Context, repo *config.Repo, image, digest, artifactType, after string) ([]hosted.OCIReferrer, string, error)
	OCIImages(ctx context.Context, repo *config.Repo, after string, limit int) ([]string, error)
	OCIImageExists(ctx context.Context, repo *config.Repo, image string) (bool, error)
	OCITags(ctx context.Context, repo *config.Repo, image string) ([]string, error)
}

var _ hostedOCI = (*hosted.Service)(nil)

// hostedFileCSP is what every hosted answer carries that holds what a writer
// pushed (Plan P's hosted raw rule, hosted spec §14): it is served from the
// mirror's own origin, where the admin UI lives, so it must never run as
// that origin, nor be sniffed into something it was not declared as.
const hostedFileCSP = "default-src 'none'; sandbox"

func setHostedSecurity(h http.Header) {
	h.Set("Content-Security-Policy", hostedFileCSP)
	h.Set("X-Content-Type-Options", "nosniff")
}

// kindUpload is the route of an upload session: blobs/uploads/ (a POST that
// starts one, ref "") and blobs/uploads/<id>.
const kindUpload routeKind = 100

// maxUploadID is the longest session id a path may carry: the ids are
// UUIDs, 36 bytes.
const maxUploadID = 64

// maxMountFrom bounds the from of a mount, a name with its repo.
const maxMountFrom = 2 * maxName

// parseHostedRoute is parseRoute with the upload routes of a hosted repo:
// <name>/blobs/uploads/ (and without its last slash) and
// <name>/blobs/uploads/<id>. They are read from the end too; "uploads" is
// no endpoint of parseRoute, so no path reads as both.
func parseHostedRoute(path string) (route, bool) {
	rest, ok := strings.CutPrefix(path, "/v2/")
	if !ok || rest == "" || rest == "_catalog" {
		return parseRoute(path)
	}
	segs := strings.Split(rest, "/")
	n := len(segs)
	switch {
	case n >= 4 && segs[n-3] == "blobs" && segs[n-2] == "uploads":
		return route{kind: kindUpload, name: strings.Join(segs[:n-3], "/"), ref: segs[n-1]}, true
	case n >= 3 && segs[n-2] == "blobs" && segs[n-1] == "uploads":
		return route{kind: kindUpload, name: strings.Join(segs[:n-2], "/")}, true
	}
	return parseRoute(path)
}

// validUploadID reports whether id may name a session: what newUploadID
// makes, hex digits and dashes.
func validUploadID(id string) bool {
	if id == "" || len(id) > maxUploadID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && c != '-' {
			return false
		}
	}
	return true
}

// hostedHandler serves one hosted oci repo.
type hostedHandler struct {
	f    *Format
	repo *config.Repo
	// idle is a request body's rolling read deadline (hosted.UploadIdle);
	// the tests shorten it.
	idle time.Duration
}

func (h *hostedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	w.Header().Set(apiVersionHeader, apiVersion)
	out := h.serve(w, r)
	if h.f.cache != nil {
		h.f.cache.Record(r, h.repo.Name, out, time.Since(start))
	}
	if out.Aborted() {
		panic(http.ErrAbortHandler)
	}
}

// fail answers e and counts it with its result ("" for none).
func fail(w http.ResponseWriter, e *Error, res cache.Result) cache.Outcome {
	if res != "" {
		w.Header().Set(cache.CacheHeader, string(res))
	}
	WriteError(w, e)
	return cache.Outcome{Result: res, Status: e.StatusCode()}
}

// errorOf is err as the error document says it: an *Error of the parsers
// as it is, else the given code and status with the error's words
// (clientText).
func errorOf(err error, status int, code ErrorCode) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Status: status, Code: code, Message: clientText(err)}
}

// clientText is an error of the hosted service in the words a client reads
// (Plan S ruling S92): without the packages' prefixes ("hosted: ", "invalid
// request: "), and without what the store or the index said, which names
// paths and keys of the server: the text stops before it, and a text that
// is nothing but that is the generic failure.
func clientText(err error) string {
	msg := err.Error()
	for _, internal := range []string{"store: ", "index: "} {
		if i := strings.Index(msg, internal); i >= 0 {
			msg = strings.TrimRight(msg[:i], ": ")
		}
	}
	msg = strings.ReplaceAll(msg, "hosted: ", "")
	msg = strings.ReplaceAll(msg, "invalid request: ", "")
	msg = strings.TrimSuffix(strings.TrimSpace(msg), ":")
	if msg == "" || msg == "hosted" || msg == "invalid request" {
		return "the request could not be served"
	}
	return msg
}

// refuseMethod answers a method a path does not take: 405, no result.
func refuseMethod(w http.ResponseWriter, allow string) cache.Outcome {
	w.Header().Set("Allow", allow)
	return fail(w, &Error{Code: CodeUnsupported, Message: "method not allowed: " + allow}, "")
}

func isWrite(method string) bool {
	return method != http.MethodGet && method != http.MethodHead
}

func (h *hostedHandler) serve(w http.ResponseWriter, r *http.Request) cache.Outcome {
	if h.f.hosted == nil || h.f.cache == nil {
		return fail(w, &Error{Code: CodeUnavailable, Message: "hosted repos are not served here"}, cache.Failed)
	}
	rt, ok := parseHostedRoute(r.URL.Path)
	if !ok {
		return fail(w, &Error{Status: http.StatusNotFound, Code: CodeNameUnknown, Message: "not an endpoint of the registry API"}, cache.NotFound)
	}
	switch rt.kind {
	case kindProbe:
		if isWrite(r.Method) {
			return refuseMethod(w, "GET, HEAD")
		}
		return h.probe(w, r)
	case kindCatalog:
		// Reached on the repo's own listener, or as the default repo when
		// the server lists no catalog of its own: the repo's images.
		if isWrite(r.Method) {
			return refuseMethod(w, "GET, HEAD")
		}
		return h.f.catalog(w, r, []CatalogRepo{{Repo: h.repo}})
	}
	var c authz.Caller
	if isWrite(r.Method) {
		var denied *cache.Outcome
		if c, denied = writer(w, r); denied != nil {
			return *denied
		}
	}
	if err := CheckPushName(rt.name); err != nil {
		if isWrite(r.Method) {
			h.f.hosted.RefuseUpload(r.Context(), c, h.repo.Name, rt.name, err.Error())
			w.Header().Set("Connection", "close")
			return fail(w, errorOf(err, 0, CodeNameInvalid), cache.Refused)
		}
		return fail(w, errorOf(err, 0, CodeNameInvalid), "")
	}
	switch rt.kind {
	case kindManifest:
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			return h.getManifest(w, r, rt)
		case http.MethodPut:
			return h.putManifest(w, r, c, rt)
		case http.MethodDelete:
			return h.deleteManifest(w, r, c, rt)
		}
		return refuseMethod(w, "GET, HEAD, PUT, DELETE")
	case kindBlob:
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			return h.getBlob(w, r, rt)
		case http.MethodDelete:
			return h.deleteBlob(w, r, c, rt)
		}
		return refuseMethod(w, "GET, HEAD, DELETE")
	case kindUpload:
		if rt.ref == "" {
			if r.Method != http.MethodPost {
				return refuseMethod(w, "POST")
			}
			return h.startUpload(w, r, c, rt.name)
		}
		if !validUploadID(rt.ref) {
			return fail(w, &Error{Code: CodeBlobUploadUnknown, Message: "no such blob upload"}, cache.NotFound)
		}
		switch r.Method {
		case http.MethodGet:
			return h.uploadStatus(w, r, rt)
		case http.MethodPatch:
			return h.patchUpload(w, r, c, rt)
		case http.MethodPut:
			return h.finishUpload(w, r, c, rt)
		case http.MethodDelete:
			return h.cancelUpload(w, r, c, rt)
		}
		return refuseMethod(w, "GET, PATCH, PUT, DELETE")
	case kindTags:
		if isWrite(r.Method) {
			return refuseMethod(w, "GET, HEAD")
		}
		return h.tagsList(w, r, rt)
	case kindReferrers:
		if isWrite(r.Method) {
			return refuseMethod(w, "GET, HEAD")
		}
		return h.referrers(w, r, rt)
	}
	return fail(w, &Error{Status: http.StatusNotFound, Code: CodeNameUnknown, Message: "not an endpoint of the registry API"}, cache.NotFound)
}

// probe answers /v2/ (§4.1), as the proxy's does.
func (h *hostedHandler) probe(w http.ResponseWriter, r *http.Request) cache.Outcome {
	return jsonAnswer(w, r, http.StatusOK, "application/json", []byte("{}"))
}

// jsonAnswer writes a JSON answer the registry gives itself: a listing, the
// probe. No result: nothing was served from the store.
func jsonAnswer(w http.ResponseWriter, r *http.Request, status int, contentType string, body []byte) cache.Outcome {
	head := w.Header()
	head.Set("Content-Type", contentType)
	head.Set("Cache-Control", "no-cache")
	head.Set("X-Content-Type-Options", "nosniff")
	head.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	n := 0
	if r.Method != http.MethodHead {
		n, _ = w.Write(body)
	}
	return cache.Outcome{Status: status, Bytes: int64(n)}
}

// writer is the request's caller, who must be someone: the anonymous group
// never writes to a hosted repo (hosted spec §6.1 step 1), whatever the
// admission let through.
func writer(w http.ResponseWriter, r *http.Request) (authz.Caller, *cache.Outcome) {
	c, ok := authz.CallerFrom(r.Context())
	if !ok || c.Principal.Kind == auth.KindAnonymous || c.Principal.Name == "" {
		w.Header().Set("Connection", "close")
		w.Header().Set("WWW-Authenticate", `Basic realm="KissMirror"`)
		out := fail(w, &Error{Code: CodeUnauthorized, Message: "a push needs credentials: docker login with a KissMirror token"}, cache.Refused)
		return authz.Caller{}, &out
	}
	return c, nil
}

// clientName is the name the client used for an image: with the repo's
// prefix when it reached the repo by it (OCI spec §4.1, rule 1).
func clientName(r *http.Request, image string) string {
	prefix := strings.TrimPrefix(format.Prefix(r, "/v2"), "/v2")
	return strings.TrimPrefix(prefix+"/"+image, "/")
}

// base is the path under which the client reaches the image's endpoints.
func base(r *http.Request, image string) string {
	return format.Prefix(r, "/v2") + "/" + image
}

// notReady answers what reads the index while it is built or its hosted
// part is stale (Plan S ruling S7).
func notReady(w http.ResponseWriter) cache.Outcome {
	w.Header().Set("Retry-After", "30")
	return fail(w, &Error{Code: CodeUnavailable, Message: "the index is being built: listings are back in a moment"}, cache.Failed)
}

// hostedFail answers an error of the hosted service (hosted spec §8.4, Plan
// S rulings S10, S14, S17): what the client did wrong with the code a
// registry gives it, the rest as the service's failure. A refusal has been
// audited by the service.
func (h *hostedHandler) hostedFail(w http.ResponseWriter, r *http.Request, err error) cache.Outcome {
	var (
		imm  *hosted.ImmutableTagError
		ref  *hosted.ReferencedError
		miss *hosted.OCIMissingError
		rng  *hosted.OCIRangeError
		held *hosted.HeldError
	)
	switch {
	case errors.As(err, &imm):
		return fail(w, &Error{Status: http.StatusConflict, Code: CodeDenied, Message: imm.Error()}, cache.Refused)
	case errors.As(err, &ref):
		return fail(w, &Error{Status: http.StatusConflict, Code: CodeDenied, Message: ref.Error()}, cache.Refused)
	case errors.As(err, &held):
		return fail(w, &Error{Status: http.StatusConflict, Code: CodeDenied,
			Message: held.Key + " is held (" + held.Reason + "): an admin releases it first"}, cache.Refused)
	case errors.As(err, &miss):
		// Both answer the PUT that named them, 400 (Plan S ruling S43): a
		// child manifest the image does not hold is MANIFEST_UNKNOWN, as the
		// spec lists it, but not a 404, which a client would read as a repo
		// that does not exist.
		code := CodeManifestBlobUnknown
		if miss.Manifest {
			code = CodeManifestUnknown
		}
		return fail(w, &Error{Status: http.StatusBadRequest, Code: code, Message: clientText(miss),
			Detail: map[string]string{"digest": miss.Digest}}, cache.Refused)
	case errors.As(err, &rng):
		w.Header().Set("Range", UploadRange(rng.Size))
		return fail(w, &Error{Status: http.StatusRequestedRangeNotSatisfiable, Code: CodeBlobUploadInvalid,
			Message: "the chunk must start at byte " + strconv.FormatInt(rng.Size, 10) + ", where the upload ends"}, cache.Refused)
	case errors.Is(err, hosted.ErrUploadUnknown):
		return fail(w, &Error{Code: CodeBlobUploadUnknown, Message: "no such blob upload: it finished, was cancelled or expired"}, cache.NotFound)
	case errors.Is(err, hosted.ErrTooManyUploads):
		w.Header().Set("Retry-After", "60")
		return fail(w, &Error{Code: CodeTooManyRequests, Message: clientText(err)}, cache.Refused)
	case errors.Is(err, hosted.ErrOCITooManyTags):
		// Plan S ruling S84: the client can do nothing but delete tags.
		return fail(w, &Error{Status: http.StatusBadRequest, Code: CodeDenied, Message: clientText(err)}, cache.Refused)
	case errors.Is(err, hosted.ErrOCIDigest):
		return fail(w, errorOf(err, http.StatusBadRequest, CodeDigestInvalid), cache.Refused)
	case errors.Is(err, hosted.ErrOCIName):
		return fail(w, errorOf(err, http.StatusBadRequest, CodeNameInvalid), cache.Refused)
	case errors.Is(err, hosted.ErrOCITag), errors.Is(err, hosted.ErrOCIManifest):
		return fail(w, errorOf(err, http.StatusBadRequest, CodeManifestInvalid), cache.Refused)
	case errors.Is(err, hosted.ErrOCIUnsupported):
		return fail(w, &Error{Code: CodeUnsupported, Message: clientText(err)}, cache.Refused)
	case errors.Is(err, hosted.ErrNotFound):
		return fail(w, &Error{Code: CodeManifestUnknown, Message: "manifest unknown"}, cache.NotFound)
	case errors.Is(err, hosted.ErrReadOnly):
		w.Header().Set("Allow", "GET, HEAD")
		w.Header().Set("Connection", "close")
		return fail(w, &Error{Code: CodeUnsupported, Message: "the repo is read-only: nothing is pushed to it or deleted from it"}, cache.Refused)
	case errors.Is(err, hosted.ErrTooLarge):
		// The connection closes after the answer: net/http would otherwise
		// read up to 256 KiB of the body it refused before answering.
		w.Header().Set("Connection", "close")
		return fail(w, &Error{Status: http.StatusRequestEntityTooLarge, Code: CodeSizeInvalid,
			Message: "larger than max_upload (" + h.repo.MaxUpload.String() + ")"}, cache.Refused)
	case errors.Is(err, hosted.ErrNoSpace):
		return fail(w, &Error{Status: http.StatusInsufficientStorage, Code: CodeUnknown, Message: "not enough disk space for the upload"}, cache.Failed)
	case errors.Is(err, hosted.ErrIndexNotReady):
		return notReady(w)
	case errors.Is(err, hosted.ErrUnaudited):
		return fail(w, &Error{Code: CodeUnavailable, Message: "the audit log cannot be written, so nothing was changed"}, cache.Failed)
	case errors.Is(err, hosted.ErrUnreadable), errors.Is(err, hosted.ErrExists):
		// An undescribed or lost blob, an unreadable sidecar: an admin's
		// repair, which the message names.
		return fail(w, &Error{Status: http.StatusConflict, Code: CodeDenied, Message: clientText(err)}, cache.Refused)
	case errors.Is(err, hosted.ErrTooManyFiles):
		return fail(w, &Error{Code: CodeUnknown, Message: clientText(err)}, cache.Failed)
	case errors.Is(err, hosted.ErrBody),
		r.Context().Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return bodyFailed(w, r)
	case errors.Is(err, hosted.ErrInvalid):
		return fail(w, &Error{Code: CodeUnsupported, Status: http.StatusBadRequest, Message: clientText(err)}, cache.Refused)
	}
	h.f.deps.Logger.Warn("hosted oci request failed", "repo", h.repo.Name, "path", r.URL.Path, "err", err)
	return fail(w, &Error{Code: CodeUnknown, Message: "the request could not be served"}, cache.Failed)
}

// bodyFailed answers a request whose body could not be read: the client
// went away, or stalled past the idle deadline, which cancels the request's
// context too. It is not a refusal, and is not audited (Plan P, Plan Q).
// The answer is written even when the context is done: a stalled client
// may still be there to read it. The request is recorded as 499 then.
func bodyFailed(w http.ResponseWriter, r *http.Request) cache.Outcome {
	w.Header().Set("Connection", "close")
	out := fail(w, &Error{Code: CodeBlobUploadInvalid, Message: "the request's body could not be read whole"}, "")
	if r.Context().Err() != nil {
		return cache.Outcome{Status: statusClientClosed}
	}
	return out
}

// ref is the reference of a manifest route: a tag, or the hex of a digest.
// Anything else is refused: a digest spelt otherwise (DIGEST_INVALID), a
// tag outside the grammar (MANIFEST_INVALID, the distribution spec has no
// code of its own for it).
func parseReference(ref string) (tag, hex string, err *Error) {
	if validTag(ref) {
		return ref, "", nil
	}
	if strings.Contains(ref, ":") {
		h, perr := ParseDigest(ref)
		if perr != nil {
			return "", "", perr.(*Error)
		}
		return "", h, nil
	}
	return "", "", &Error{Code: CodeManifestInvalid, Message: "invalid tag: 1 to 128 letters, digits and _.-, not starting with . or -"}
}

// hostedID is the store ID of a key of the repo.
func (h *hostedHandler) hostedID(key string) store.ID {
	return store.ID{Repo: h.repo.Name, Upstream: store.HostedUpstream, Key: key}
}

// getManifest answers GET and HEAD of a manifest (Plan S rulings S7, S18):
// by tag, the tag read from its record, the truth, so that pulls work while
// the index is stale, and answered no-cache; by digest, immutable. The
// stored bytes are served whatever the client's Accept: the digest fixes
// them, and a registry that cannot convert has nothing else to offer.
func (h *hostedHandler) getManifest(w http.ResponseWriter, r *http.Request, rt route) cache.Outcome {
	tag, hex, perr := parseReference(rt.ref)
	if perr != nil {
		if perr.Code == CodeManifestInvalid {
			return fail(w, &Error{Code: CodeManifestUnknown, Message: "manifest unknown: " + perr.Message}, cache.NotFound)
		}
		return fail(w, perr, "")
	}
	byTag := tag != ""
	if byTag {
		digest, err := h.f.hosted.ResolveTag(r.Context(), h.repo, rt.name, tag)
		switch {
		case errors.Is(err, hosted.ErrNotFound):
			return fail(w, &Error{Code: CodeManifestUnknown, Message: "manifest unknown: no tag " + tag + " in " + clientName(r, rt.name)}, cache.NotFound)
		case err != nil:
			return h.hostedFail(w, r, err)
		}
		hex = strings.TrimPrefix(digest, "sha256:")
	}
	id := h.hostedID(hosted.OCIManifestKey(rt.name, hex))
	setHostedSecurity(w.Header())
	serve := h.f.cache.ServeStored
	if byTag {
		serve = h.f.cache.ServeStoredTag
	}
	if out, ok := serve(w, r, id); ok {
		return out
	}
	return fail(w, &Error{Code: CodeManifestUnknown, Message: "manifest unknown"}, cache.NotFound)
}

// getBlob answers GET and HEAD of a layer or config: the repo's own
// reference, never another repo's bytes (survey §3), with its Content-Length
// on a HEAD, which docker takes a descriptor's size from (Plan S ruling
// S18). A client told a layer is there goes on to push a manifest that
// needs it: the engine's access stamp is what keeps it from the blob
// collection (Plan S ruling S33).
func (h *hostedHandler) getBlob(w http.ResponseWriter, r *http.Request, rt route) cache.Outcome {
	hex, err := ParseDigest(rt.ref)
	if err != nil {
		return fail(w, err.(*Error), "")
	}
	setHostedSecurity(w.Header())
	if out, ok := h.f.cache.ServeStored(w, r, h.hostedID(hosted.OCIBlobKey(hex))); ok {
		return out
	}
	return fail(w, &Error{Code: CodeBlobUnknown, Message: "blob unknown to the repo", Detail: map[string]string{"digest": rt.ref}}, cache.NotFound)
}

// deleteBlob refuses the DELETE of a layer (Plan S ruling S14): layers go
// once no manifest references them, by the blob collection. The refusal is
// the hosted service's, audited.
func (h *hostedHandler) deleteBlob(w http.ResponseWriter, r *http.Request, c authz.Caller, rt route) cache.Outcome {
	hex, err := ParseDigest(rt.ref)
	if err != nil {
		h.f.hosted.RefuseUpload(r.Context(), c, h.repo.Name, rt.name+"@"+rt.ref, err.Error())
		return fail(w, err.(*Error), cache.Refused)
	}
	err = h.f.hosted.Delete(r.Context(), c, h.repo, hosted.OCIBlobKey(hex), store.TombstoneDelete)
	if err == nil {
		// Delete never removes a layer; a service that did is still no
		// reason to say otherwise.
		err = hosted.ErrOCIUnsupported
	}
	return h.hostedFail(w, r, err)
}

// created answers a push that stored something (or found it stored): 201,
// its Location and its digest.
func created(w http.ResponseWriter, location, digest string) cache.Outcome {
	head := w.Header()
	head.Set("Location", location)
	head.Set("Docker-Content-Digest", digest)
	head.Set("Content-Length", "0")
	w.WriteHeader(http.StatusCreated)
	return cache.Outcome{Result: cache.Published, Status: http.StatusCreated}
}

// putManifest answers PUT of a manifest by tag or by digest (hosted spec
// §8.4, Plan S rulings S8, S10, S43, S44): the body read whole, at most
// MaxManifest bytes, checked by ParseManifest and handed to the hosted
// service, which checks that what it references is there, stores it and
// sets the tag. A manifest with a subject is answered with OCI-Subject, so
// that oras and cosign know the referrers API holds it and push no
// fallback tag.
func (h *hostedHandler) putManifest(w http.ResponseWriter, r *http.Request, c authz.Caller, rt route) cache.Outcome {
	ctx := r.Context()
	name := rt.name + ":" + rt.ref
	if strings.Contains(rt.ref, ":") {
		name = rt.name + "@" + rt.ref
	}
	refuse := func(e *Error) cache.Outcome {
		h.f.hosted.RefuseUpload(ctx, c, h.repo.Name, name, e.Message)
		w.Header().Set("Connection", "close")
		return fail(w, e, cache.Refused)
	}
	if h.repo.ReadOnly {
		h.f.hosted.RefuseUpload(ctx, c, h.repo.Name, name, "read_only")
		return h.hostedFail(w, r, hosted.ErrReadOnly)
	}
	tag, hex, perr := parseReference(rt.ref)
	if perr != nil {
		return refuse(perr)
	}
	if r.ContentLength > MaxManifest {
		return refuse(&Error{Status: http.StatusRequestEntityTooLarge, Code: CodeManifestInvalid, Message: "manifest invalid: larger than 4 MiB"})
	}
	body, err := io.ReadAll(io.LimitReader(hosted.IdleBody(w, r.Body, h.idle), MaxManifest+1))
	if err != nil {
		h.f.hosted.FailedUpload(h.repo.Name)
		return bodyFailed(w, r)
	}
	m, err := ParseManifest(body, r.Header.Get("Content-Type"))
	if err != nil {
		return refuse(errorOf(err, http.StatusBadRequest, CodeManifestInvalid))
	}
	u := hosted.OCIManifestUpload{Repo: h.repo, Image: rt.name, Tag: tag, Body: body, Manifest: hostedManifest(m), Caller: c}
	if hex != "" {
		u.Digest = "sha256:" + hex
	}
	pub, err := h.f.hosted.PublishManifest(ctx, u)
	if err != nil {
		return h.hostedFail(w, r, err)
	}
	if m.Subject != nil {
		w.Header().Set("OCI-Subject", m.Subject.Digest)
	}
	return created(w, base(r, rt.name)+"/manifests/"+pub.Digest, pub.Digest)
}

// hostedManifest is what the hosted service keeps of a parsed manifest
// (Plan S ruling S44: the hosted package cannot import this one). An
// index's entries that are manifests are its children; the others (the
// layers and the cache config of BuildKit's image-manifest=false cache) are
// blobs, as its layers, so that they must be the repo's and the blob
// collection keeps them (Plan S ruling S43).
func hostedManifest(m *Manifest) hosted.OCIManifest {
	desc := func(d Descriptor) hosted.OCIDescriptor {
		return hosted.OCIDescriptor{Digest: d.Digest, MediaType: d.MediaType, Size: d.Size, Platform: d.Platform}
	}
	hm := hosted.OCIManifest{MediaType: m.MediaType, ArtifactType: m.ArtifactType, Annotations: m.Annotations}
	if m.Config != nil {
		hm.Config = desc(*m.Config)
	}
	for _, d := range m.Layers {
		hm.Layers = append(hm.Layers, desc(d))
	}
	for _, d := range m.Manifests {
		if IsManifestMediaType(d.MediaType) {
			hm.Manifests = append(hm.Manifests, desc(d))
		} else {
			hm.Layers = append(hm.Layers, desc(d))
		}
	}
	if m.Subject != nil {
		hm.Subject = m.Subject.Digest
	}
	return hm
}

// deleteManifest answers DELETE of a manifest (Plan S rulings S14, S27,
// S28): by tag, the tag goes and the manifest stays; by digest, the
// manifest and its tags go. 202, as the distribution spec says.
func (h *hostedHandler) deleteManifest(w http.ResponseWriter, r *http.Request, c authz.Caller, rt route) cache.Outcome {
	tag, hex, perr := parseReference(rt.ref)
	switch {
	case perr != nil && perr.Code == CodeManifestInvalid:
		// No tag of that spelling can exist: unknown, as a GET answers,
		// and nothing refused (Plan S ruling S90).
		return fail(w, &Error{Code: CodeManifestUnknown, Message: "manifest unknown: " + perr.Message}, cache.NotFound)
	case perr != nil:
		h.f.hosted.RefuseUpload(r.Context(), c, h.repo.Name, rt.name+":"+rt.ref, perr.Message)
		return fail(w, perr, cache.Refused)
	}
	var err error
	if tag != "" {
		err = h.f.hosted.Untag(r.Context(), c, h.repo, rt.name, tag)
	} else {
		err = h.f.hosted.DeleteManifest(r.Context(), c, h.repo, rt.name, "sha256:"+hex)
	}
	if err != nil {
		return h.hostedFail(w, r, err)
	}
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusAccepted)
	return cache.Outcome{Result: cache.Deleted, Status: http.StatusAccepted}
}

// tagsList answers tags/list (Plan S ruling S16): every tag in byte order
// without n, n of them after last with it, and a Link to the next page when
// there are more. An image with neither a manifest nor a tag is
// NAME_UNKNOWN. It reads the index.
func (h *hostedHandler) tagsList(w http.ResponseWriter, r *http.Request, rt route) cache.Outcome {
	q := r.URL.Query()
	n, last, bad := pageQuery(q, validTag)
	if bad {
		return fail(w, &Error{Status: http.StatusBadRequest, Code: CodeUnsupported, Message: "invalid tags/list query: n is a number, last a tag"}, "")
	}
	if !h.f.hosted.IndexReady() {
		return notReady(w)
	}
	tags, err := h.f.hosted.OCITags(r.Context(), h.repo, rt.name)
	if err != nil {
		return h.hostedFail(w, r, err)
	}
	if len(tags) == 0 {
		exists, err := h.f.hosted.OCIImageExists(r.Context(), h.repo, rt.name)
		switch {
		case err != nil:
			return h.hostedFail(w, r, err)
		case !exists:
			return fail(w, &Error{Code: CodeNameUnknown, Message: "repository name not known to registry"}, cache.NotFound)
		}
	}
	page, more := pageOf(tags, n, last)
	if more {
		w.Header().Set("Link", nextPage(base(r, rt.name)+"/tags/list", n, page[len(page)-1]))
	}
	body, err := json.Marshal(struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}{clientName(r, rt.name), page})
	if err != nil {
		return fail(w, &Error{Code: CodeUnknown, Message: "the list could not be written"}, cache.Failed)
	}
	return jsonAnswer(w, r, http.StatusOK, "application/json", body)
}

// pageQuery reads n and last of a paginated listing. n absent is -1, every
// entry; last absent is "". bad reports an n that is no number of at most
// five digits, or a last that valid refuses.
func pageQuery(q url.Values, valid func(string) bool) (n int, last string, bad bool) {
	n = -1
	if q.Has("n") {
		s := q.Get("n")
		if !tagsListN.MatchString(s) {
			return 0, "", true
		}
		n, _ = strconv.Atoi(s)
	}
	if q.Has("last") {
		last = q.Get("last")
		if !valid(last) {
			return 0, "", true
		}
	}
	return n, last, false
}

// pageOf is the page of a sorted list after last, at most n long (every
// entry for n < 0), never nil, and whether entries follow it.
func pageOf(all []string, n int, last string) ([]string, bool) {
	if last != "" {
		all = all[sort.Search(len(all), func(i int) bool { return all[i] > last }):]
	}
	if n >= 0 && len(all) > n {
		if n == 0 {
			return []string{}, false
		}
		return all[:n], true
	}
	if all == nil {
		all = []string{}
	}
	return all, false
}

// nextPage is the Link of the next page (the distribution spec's form):
// the same path, n, and last the page's last entry.
func nextPage(path string, n int, last string) string {
	v := url.Values{}
	v.Set("n", strconv.Itoa(n))
	v.Set("last", last)
	return "<" + path + "?" + v.Encode() + `>; rel="next"`
}

// referrers answers the referrers API (Plan S rulings S15, S82): an image
// index of the image's manifests whose subject is the digest, with their
// artifactType and annotations, filtered by ?artifactType= when given
// (OCI-Filters-Applied says so). A digest nothing refers to is an empty
// index, not a 404. A page holds about 4 MiB of descriptors; a Link names
// the next, ?last= the digest it follows (the distribution spec lets the
// registry choose the Link's URL). It reads the index.
func (h *hostedHandler) referrers(w http.ResponseWriter, r *http.Request, rt route) cache.Outcome {
	if _, err := ParseDigest(rt.ref); err != nil {
		return fail(w, err.(*Error), "")
	}
	q := r.URL.Query()
	at := q.Get("artifactType")
	if at != "" && !mediaTypeRE.MatchString(at) {
		return fail(w, &Error{Status: http.StatusBadRequest, Code: CodeUnsupported, Message: "invalid referrers query: artifactType is a media type"}, "")
	}
	last := q.Get("last")
	if last != "" {
		if _, err := ParseDigest(last); err != nil {
			return fail(w, &Error{Status: http.StatusBadRequest, Code: CodeUnsupported, Message: "invalid referrers query: last is a digest"}, "")
		}
	}
	refs, next, err := h.f.hosted.Referrers(r.Context(), h.repo, rt.name, rt.ref, at, last)
	if err != nil {
		return h.hostedFail(w, r, err)
	}
	type descriptor struct {
		MediaType    string            `json:"mediaType"`
		Digest       string            `json:"digest"`
		Size         int64             `json:"size"`
		ArtifactType string            `json:"artifactType,omitempty"`
		Annotations  map[string]string `json:"annotations,omitempty"`
	}
	list := make([]descriptor, 0, len(refs))
	for _, ref := range refs {
		list = append(list, descriptor{ref.MediaType, ref.Digest, ref.Size, ref.ArtifactType, ref.Annotations})
	}
	body, err := json.Marshal(struct {
		SchemaVersion int          `json:"schemaVersion"`
		MediaType     string       `json:"mediaType"`
		Manifests     []descriptor `json:"manifests"`
	}{2, MediaTypeImageIndex, list})
	if err != nil {
		return fail(w, &Error{Code: CodeUnknown, Message: "the list could not be written"}, cache.Failed)
	}
	if at != "" {
		w.Header().Set("OCI-Filters-Applied", "artifactType")
	}
	if next != "" {
		v := url.Values{}
		if at != "" {
			v.Set("artifactType", at)
		}
		v.Set("last", next)
		w.Header().Set("Link", "<"+base(r, rt.name)+"/referrers/"+rt.ref+"?"+v.Encode()+`>; rel="next"`)
	}
	return jsonAnswer(w, r, http.StatusOK, MediaTypeImageIndex, body)
}

// CatalogRepo is one hosted oci repo as _catalog lists it (Plan S ruling
// S16): its images, each with Prefix before it, the path the client
// reaches them by ("<repo>/" by rule 1 of OCI spec §4.1, "" for the default
// repo and on a repo's own listener).
type CatalogRepo struct {
	Repo   *config.Repo
	Prefix string
}

// ServeCatalog answers GET /v2/_catalog over the hosted oci repos the
// caller may read, which the server chose (Plan S ruling S16): their
// images, with their prefixes, in byte order, paginated by n and last as
// tags/list is. Proxy repos have no catalog (OCI spec §3). It reads the
// index.
func (f *Format) ServeCatalog(w http.ResponseWriter, r *http.Request, repos []CatalogRepo) {
	w.Header().Set(apiVersionHeader, apiVersion)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		refuseMethod(w, "GET, HEAD")
		return
	}
	f.catalog(w, r, repos)
}

// catalogPage is the most names one _catalog answer lists (Plan S ruling
// S95): without n, or with a larger one, the rest is on the next page,
// which the Link names, as the distribution spec allows. A variable, so
// that a test can lower it.
var catalogPage = 1000

func (f *Format) catalog(w http.ResponseWriter, r *http.Request, repos []CatalogRepo) cache.Outcome {
	if f.hosted == nil {
		return fail(w, &Error{Code: CodeUnavailable, Message: "hosted repos are not served here"}, cache.Failed)
	}
	n, last, bad := pageQuery(r.URL.Query(), func(s string) bool { return len(s) <= 2*maxName })
	if bad {
		return fail(w, &Error{Status: http.StatusBadRequest, Code: CodeUnsupported, Message: "invalid _catalog query: n is a number, last a name"}, "")
	}
	if !f.hosted.IndexReady() {
		return notReady(w)
	}
	size := catalogPage
	if n >= 0 && n < size {
		size = n
	}
	// Each repo's page after last, its names with its prefix: a name P+img
	// follows last when img follows last without P, when last is before
	// every name of P, and never when last is after them all.
	var all []string
	for _, cr := range repos {
		after := ""
		switch {
		case strings.HasPrefix(last, cr.Prefix):
			after = last[len(cr.Prefix):]
		case last > cr.Prefix:
			continue
		}
		if size == 0 {
			break
		}
		images, err := f.hosted.OCIImages(r.Context(), cr.Repo, after, size+1)
		switch {
		case errors.Is(err, hosted.ErrIndexNotReady):
			return notReady(w)
		case err != nil:
			return fail(w, &Error{Code: CodeUnknown, Message: "the catalog could not be read"}, cache.Failed)
		}
		for _, img := range images {
			all = append(all, cr.Prefix+img)
		}
	}
	sort.Strings(all)
	page, more := all, false
	if len(page) > size {
		page, more = page[:size], true
	}
	if page == nil {
		page = []string{}
	}
	if more {
		w.Header().Set("Link", nextPage("/v2/_catalog", size, page[len(page)-1]))
	}
	body, err := json.Marshal(struct {
		Repositories []string `json:"repositories"`
	}{page})
	if err != nil {
		return fail(w, &Error{Code: CodeUnknown, Message: "the catalog could not be written"}, cache.Failed)
	}
	return jsonAnswer(w, r, http.StatusOK, "application/json", body)
}
