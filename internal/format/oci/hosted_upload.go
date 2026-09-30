package oci

import (
	"errors"
	"net/http"
	"strings"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/hosted"
)

// The blob pushes of a hosted oci repo (hosted spec §8.4, Plan S ruling
// S4): POST .../blobs/uploads/ with ?digest= and the bytes (monolithic),
// with ?mount=&from= (a cross-repo mount), or with neither (a session);
// then a session's PATCHes, its status (GET), its end (PUT ?digest=) or its
// cancel (DELETE). The session lives in the hosted service; this reads the
// headers.

// startUpload answers the POST that starts a push of a blob.
func (h *hostedHandler) startUpload(w http.ResponseWriter, r *http.Request, c authz.Caller, image string) cache.Outcome {
	ctx := r.Context()
	if h.repo.ReadOnly {
		h.f.hosted.RefuseUpload(ctx, c, h.repo.Name, image, "read_only")
		return h.hostedFail(w, r, hosted.ErrReadOnly)
	}
	q := r.URL.Query()
	if mount := q.Get("mount"); mount != "" {
		if out, ok := h.mount(w, r, c, image, mount, q.Get("from")); ok {
			return out
		}
	} else if q.Has("digest") {
		return h.monolithic(w, r, c, image, q.Get("digest"))
	}
	u, err := h.f.hosted.OpenOCIUpload(ctx, c, h.repo, image)
	if err != nil {
		return h.hostedFail(w, r, err)
	}
	return uploadAnswer(w, r, image, u, http.StatusAccepted)
}

// uploadAnswer is the answer of a session's POST, PATCH or GET: its
// Location, which the client follows for the next request, its id, and the
// Range of the bytes it holds.
func uploadAnswer(w http.ResponseWriter, r *http.Request, image string, u hosted.OCIUpload, status int) cache.Outcome {
	head := w.Header()
	head.Set("Location", base(r, image)+"/blobs/uploads/"+u.ID)
	head.Set("Docker-Upload-UUID", u.ID)
	head.Set("Range", UploadRange(u.Size))
	head.Set("Content-Length", "0")
	w.WriteHeader(status)
	return cache.Outcome{Status: status}
}

// blobCreated is the answer of a blob stored, or found stored: 201 with the
// blob's Location. A blob found stored was used, which the hosted service
// noted under the layer's lock (Plan S rulings S33, S87).
func (h *hostedHandler) blobCreated(w http.ResponseWriter, r *http.Request, image, digest string, identical bool) cache.Outcome {
	return created(w, base(r, image)+"/blobs/"+digest, digest)
}

// monolithic stores a blob sent whole with its POST (?digest=).
func (h *hostedHandler) monolithic(w http.ResponseWriter, r *http.Request, c authz.Caller, image, digest string) cache.Outcome {
	_, err := h.f.hosted.PublishBlob(r.Context(), hosted.OCIBlobUpload{
		Repo: h.repo, Digest: digest, Body: hosted.IdleBody(w, r.Body, h.idle), Length: r.ContentLength, Caller: c,
	})
	switch {
	case err == nil, errors.Is(err, hosted.ErrIdentical):
		return h.blobCreated(w, r, image, digest, err != nil)
	}
	return h.hostedFail(w, r, err)
}

// mount links a layer another oci repo of the store holds (hosted spec
// §8.4): from names it as the client would pull it, and each repo that
// name can mean is tried in turn, if the caller may read it (Plan S ruling
// S45). ok is false when none holds the layer, or the caller may read none
// that does: the POST then opens a session (202), which every client
// follows with an upload, so that a mount never shows a layer to someone
// who could not pull it. A mount without from opens a session too: nothing
// is mounted automatically (the conformance suite's
// OCI_AUTOMATIC_CROSSMOUNT=0).
func (h *hostedHandler) mount(w http.ResponseWriter, r *http.Request, c authz.Caller, image, digest, from string) (cache.Outcome, bool) {
	if _, err := ParseDigest(digest); err != nil {
		h.f.hosted.RefuseUpload(r.Context(), c, h.repo.Name, image+"@"+digest, err.Error())
		w.Header().Set("Connection", "close")
		return fail(w, err.(*Error), cache.Refused), true
	}
	for _, src := range h.mountSources(from) {
		if !h.f.hosted.Allowed(c, src.Name, auth.Read) {
			continue
		}
		_, err := h.f.hosted.MountBlob(r.Context(), c, h.repo, src, digest)
		switch {
		case err == nil, errors.Is(err, hosted.ErrIdentical):
			return h.blobCreated(w, r, image, digest, err != nil), true
		case errors.Is(err, hosted.ErrNotFound):
			continue
		}
		return h.hostedFail(w, r, err), true
	}
	return cache.Outcome{}, false
}

// mountSources are the oci repos a mount's from can name, in the order the
// main listener's routing would read it (OCI spec §4.1): the repo its first
// segment names by rule 1, the default repo by rule 2, and this repo (its
// own listener's reading). Which one the client meant does not matter: a
// layer is its digest, and the caller must read the repo it comes from.
func (h *hostedHandler) mountSources(from string) []*config.Repo {
	if from == "" || len(from) > maxMountFrom {
		return nil
	}
	var out []*config.Repo
	add := func(r *config.Repo) {
		if r == nil || r.Format != config.FormatOCI {
			return
		}
		for _, o := range out {
			if o.Name == r.Name {
				return
			}
		}
		out = append(out, r)
	}
	if cfg := h.f.deps.Config; cfg != nil {
		if first, rest, ok := strings.Cut(from, "/"); ok && rest != "" && first != cfg.OCI.DefaultRepo {
			add(cfg.Repo(first))
		}
		if cfg.OCI.DefaultRepo != "" {
			add(cfg.Repo(cfg.OCI.DefaultRepo))
		}
	}
	add(h.repo)
	return out
}

// chunkOf reads the Content-Range and the length of a PATCH or of the
// final PUT. A Content-Range must say the length the body has (400
// BLOB_UPLOAD_INVALID); a chunked body without Content-Length is read to
// its Content-Range's length.
func chunkOf(r *http.Request) (start, length int64, e *Error) {
	start, length = -1, r.ContentLength
	cr := r.Header.Get("Content-Range")
	if cr == "" {
		return start, length, nil
	}
	rng, err := ParseContentRange(cr)
	if err != nil {
		return 0, 0, err.(*Error)
	}
	switch {
	case length < 0:
		length = rng.Len()
	case length != rng.Len():
		return 0, 0, &Error{Code: CodeBlobUploadInvalid, Message: "the Content-Length is not the length of the Content-Range"}
	}
	return rng.Start, length, nil
}

// uploadStatus answers GET of a session: 204 with its Range.
func (h *hostedHandler) uploadStatus(w http.ResponseWriter, r *http.Request, rt route) cache.Outcome {
	c, _ := authz.CallerFrom(r.Context())
	u, err := h.f.hosted.OCIUploadStatus(c, h.repo, rt.name, rt.ref)
	if err != nil {
		return h.hostedFail(w, r, err)
	}
	return uploadAnswer(w, r, rt.name, u, http.StatusNoContent)
}

// patchUpload appends a chunk to a session: streamed without a
// Content-Range (docker, podman and skopeo send the whole layer so), or at
// the offset its Content-Range says, which must be where the session ends
// (416 otherwise, with the Range it holds).
func (h *hostedHandler) patchUpload(w http.ResponseWriter, r *http.Request, c authz.Caller, rt route) cache.Outcome {
	start, length, e := chunkOf(r)
	if e != nil {
		h.f.hosted.RefuseUpload(r.Context(), c, h.repo.Name, rt.name, e.Message)
		w.Header().Set("Connection", "close")
		return fail(w, e, cache.Refused)
	}
	u, err := h.f.hosted.AppendOCIUpload(r.Context(), hosted.OCIChunk{
		Repo: h.repo, Image: rt.name, ID: rt.ref, Start: start, Length: length,
		Body: hosted.IdleBody(w, r.Body, h.idle), Caller: c,
	})
	if err != nil {
		if errors.Is(err, hosted.ErrUploadRange) || errors.Is(err, hosted.ErrTooLarge) {
			w.Header().Set("Connection", "close")
		}
		return h.hostedFail(w, r, err)
	}
	return uploadAnswer(w, r, rt.name, u, http.StatusAccepted)
}

// finishUpload answers the PUT ?digest= that ends a session, with its last
// chunk when it carries one: the bytes are published as that digest (201),
// or refused as not its bytes (DIGEST_INVALID); the session ends either
// way.
func (h *hostedHandler) finishUpload(w http.ResponseWriter, r *http.Request, c authz.Caller, rt route) cache.Outcome {
	digest := r.URL.Query().Get("digest")
	if digest == "" {
		h.f.hosted.RefuseUpload(r.Context(), c, h.repo.Name, rt.name, "no digest")
		w.Header().Set("Connection", "close")
		return fail(w, &Error{Code: CodeDigestInvalid, Message: "the digest of the blob is missing: PUT <location>?digest=<digest>"}, cache.Refused)
	}
	start, length, e := chunkOf(r)
	if e != nil {
		h.f.hosted.RefuseUpload(r.Context(), c, h.repo.Name, rt.name, e.Message)
		w.Header().Set("Connection", "close")
		return fail(w, e, cache.Refused)
	}
	_, err := h.f.hosted.FinishOCIUpload(r.Context(), hosted.OCIChunk{
		Repo: h.repo, Image: rt.name, ID: rt.ref, Start: start, Length: length,
		Body: hosted.IdleBody(w, r.Body, h.idle), Caller: c,
	}, digest)
	switch {
	case err == nil, errors.Is(err, hosted.ErrIdentical):
		return h.blobCreated(w, r, rt.name, digest, err != nil)
	}
	return h.hostedFail(w, r, err)
}

// cancelUpload answers DELETE of a session: it ends, and what it held goes
// (204). Nothing was published, nothing is audited.
func (h *hostedHandler) cancelUpload(w http.ResponseWriter, r *http.Request, c authz.Caller, rt route) cache.Outcome {
	if err := h.f.hosted.CancelOCIUpload(c, h.repo, rt.name, rt.ref); err != nil {
		return h.hostedFail(w, r, err)
	}
	w.WriteHeader(http.StatusNoContent)
	return cache.Outcome{Status: http.StatusNoContent}
}
