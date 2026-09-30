package raw

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zone33hq/kissmirror/internal/auth"
	"github.com/zone33hq/kissmirror/internal/authz"
	"github.com/zone33hq/kissmirror/internal/cache"
	"github.com/zone33hq/kissmirror/internal/config"
	"github.com/zone33hq/kissmirror/internal/format"
	"github.com/zone33hq/kissmirror/internal/hosted"
	"github.com/zone33hq/kissmirror/internal/store"
)

// A hosted raw repo (hosted spec §8.1): PUT /<repo>/<path> stores a file,
// GET and HEAD serve it, DELETE removes it and leaves a tombstone, and a path
// ending in "/" is a listing rendered from the index. Who may do what is the
// server's admission (read, write, delete); what a write may do is here and
// in the hosted package.

// The bounds of a listing: at most listMax entries are shown, read listPage
// rows at a time.
const (
	listMax  = 1000
	listPage = 256
)

// maxContentType is the longest Content-Type an upload may give its file;
// a longer one, or one that does not parse, is not kept.
const maxContentType = 200

// hostedSecurity are the headers of every answer of a hosted raw repo that
// serves a file: what a writer uploaded is served from the mirror's own
// origin, where the admin UI lives, so a page among the files must never run
// as that origin (sandbox makes it an origin of its own) nor be sniffed into
// something it was not declared as.
const hostedCSP = "default-src 'none'; sandbox"

func setHostedSecurity(h http.Header) {
	h.Set("Content-Security-Policy", hostedCSP)
	h.Set("X-Content-Type-Options", "nosniff")
}

// hostedHandler serves one hosted raw repo.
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

// allow is the Allow header of the repo's files: a read-only repo takes no
// writes.
func (h *hostedHandler) allow() string {
	if h.repo.ReadOnly {
		return "GET, HEAD"
	}
	return "GET, HEAD, PUT, DELETE"
}

func (h *hostedHandler) refuseMethod(w http.ResponseWriter, allow string) cache.Outcome {
	w.Header().Set("Allow", allow)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	// A refused method has no result (spec §6.8).
	return cache.Outcome{Status: http.StatusMethodNotAllowed}
}

func (h *hostedHandler) serve(w http.ResponseWriter, r *http.Request) cache.Outcome {
	if h.f.deps.Hosted == nil {
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "hosted repos are not served here")
	}
	// The key is the decoded path, validated like a proxy raw key (a
	// segment empty, "." or "..", a control character, more than MaxKey
	// bytes): client input names a file of the store here, and is as
	// hostile as upstream data.
	p := strings.TrimPrefix(r.URL.Path, "/")
	dir := p == "" || strings.HasSuffix(p, "/")
	if key := strings.TrimSuffix(p, "/"); key != "" || p != "" {
		if err := store.ValidateKey(key); err != nil {
			return cache.Fail(w, http.StatusBadRequest, "", "", "that path cannot name a file here")
		}
	}
	if dir {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return h.refuseMethod(w, "GET, HEAD")
		}
		return h.list(w, r, p)
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		setHostedSecurity(w.Header())
		if out, ok := h.f.deps.Engine.ServeStored(w, r, h.id(p)); ok {
			return out
		}
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	case http.MethodPut:
		// A read-only repo's 405 comes from the hosted package, which
		// audits it (Plan P final review, ruling R-T8 reversed): a caller
		// without credentials is still refused first, with 401, which
		// auth's own records cover.
		return h.put(w, r, p)
	case http.MethodDelete:
		return h.delete(w, r, p)
	}
	return h.refuseMethod(w, h.allow())
}

func (h *hostedHandler) id(key string) store.ID {
	return store.ID{Repo: h.repo.Name, Upstream: store.HostedUpstream, Key: key}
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

func (h *hostedHandler) put(w http.ResponseWriter, r *http.Request, key string) cache.Outcome {
	c, refused := writer(w, r)
	if refused != nil {
		return *refused
	}
	// A declared length over max_upload is refused by Publish before a byte
	// is read, audited and counted like every refused publish (Plan P final
	// review I3); it cuts a body without one as it streams.
	//
	// A raw file is its own package (hosted.PackageOf): the uploads of one
	// directory never wait for each other, only two of one path do.
	m, err := h.f.deps.Hosted.Publish(r.Context(), hosted.Upload{
		Repo: h.repo, Key: key, Package: hosted.PackageOf(h.repo, key), Kind: store.KindRaw,
		Body: hosted.IdleBody(w, r.Body, h.idle), Length: r.ContentLength,
		Caller: c, ContentType: uploadType(r.Header.Get("Content-Type"), key),
		Overwrite: h.repo.Overwrite,
	})
	switch {
	case err == nil:
		w.Header().Set("Location", format.Prefix(r, "/"+h.repo.Name)+"/"+(&url.URL{Path: key}).EscapedPath())
		w.Header().Set("ETag", `"`+m.SHA256+`"`)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte("published " + key + "\n"))
		return cache.Outcome{Result: cache.Published, Status: http.StatusCreated}
	case errors.Is(err, hosted.ErrIdentical):
		// A retried job: what is stored is what was sent (hosted spec §8.1).
		if m != nil {
			w.Header().Set("ETag", `"`+m.SHA256+`"`)
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("identical to what is stored: nothing changed\n"))
		return cache.Outcome{Result: cache.Published, Status: http.StatusOK}
	case errors.Is(err, hosted.ErrHeld):
		// A hold stands against an overwrite as against a delete (Plan P
		// ruling R28, review C1), in the same words.
		return heldConflict(w, key, err)
	case errors.Is(err, hosted.ErrTombstone):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			key+" was deleted and its tombstone stands: the name cannot be used again in this repo (kissmirror tombstone rm, admin)")
	case errors.Is(err, hosted.ErrUndescribed):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			key+": the stored object does not match its sidecar (an interrupted write): run kissmirror index restamp, or delete it")
	case errors.Is(err, hosted.ErrUnreadable):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			key+": its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)")
	case errors.Is(err, hosted.ErrLost):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			key+": its bytes are lost from the store and its sidecar names other bytes: upload the original to restore it, "+
				"or ask an admin to accept the loss (kissmirror admin reconcile --accept-missing)")
	case errors.Is(err, hosted.ErrExists):
		return cache.Fail(w, http.StatusConflict, cache.Refused, "", key+" exists with other bytes, and this repo does not allow overwriting")
	case errors.Is(err, hosted.ErrReadOnly):
		return h.refuseMethod(w, "GET, HEAD")
	case errors.Is(err, hosted.ErrTooLarge):
		// The connection closes after the answer: net/http would otherwise
		// read up to 256 KiB of the body it refused before answering, to
		// keep the connection for the next request.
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
		// waited for the disk (re-review N5): nothing to audit.
		return bodyFailed(w, r)
	case errors.Is(err, store.ErrInvalidKey):
		return cache.Fail(w, http.StatusBadRequest, "", "", "that path cannot name a file here")
	case errors.Is(err, syscall.EILSEQ):
		// A name the filesystem refuses (APFS refuses unassigned code
		// points): no file can have it here.
		return cache.Fail(w, http.StatusBadRequest, "", "", "that path cannot name a file on this filesystem")
	case errors.Is(err, hosted.ErrTombstoneConflict):
		return tombstoneConflict(w, key)
	case errors.Is(err, store.ErrConflict):
		// A file where a directory of the path is, or the reverse (spec
		// §4.3): the client's path, not the server, is at fault.
		return cache.Fail(w, http.StatusConflict, cache.Refused, "", "a file and a directory cannot have one name: "+key)
	}
	h.f.deps.Logger.Warn("upload failed", "repo", h.repo.Name, "key", key, "err", err)
	return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the upload could not be stored")
}

func (h *hostedHandler) delete(w http.ResponseWriter, r *http.Request, key string) cache.Outcome {
	c, refused := writer(w, r)
	if refused != nil {
		return *refused
	}
	err := h.f.deps.Hosted.Delete(r.Context(), c, h.repo, key, store.TombstoneDelete)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
		return cache.Outcome{Result: cache.Deleted, Status: http.StatusNoContent}
	case errors.Is(err, hosted.ErrNotFound):
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	case errors.Is(err, hosted.ErrReadOnly):
		return h.refuseMethod(w, "GET, HEAD")
	case errors.Is(err, hosted.ErrUnreadable):
		// The 409 of a PUT, a hold and a release of the key (Plan P final
		// review M3), not a 404: something was published there.
		return cache.Fail(w, http.StatusConflict, cache.Refused, "",
			key+": its sidecar is unreadable: restore it from a backup, or ask an admin (kissmirror admin reconcile)")
	case errors.Is(err, hosted.ErrHeld):
		// A legal hold stands against the delete level too (Plan P ruling
		// R28): an admin releases it first.
		return heldConflict(w, key, err)
	case errors.Is(err, hosted.ErrTombstoneConflict):
		return tombstoneConflict(w, key)
	case errors.Is(err, hosted.ErrUnaudited):
		return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the audit log cannot be written, so nothing was deleted")
	}
	h.f.deps.Logger.Warn("delete failed", "repo", h.repo.Name, "key", key, "err", err)
	return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the delete could not be completed")
}

// bodyFailed answers an upload whose body could not be read whole: the
// client went away, or stalled past the idle deadline, which cancels the
// request's context too. It is not a refusal, and is not audited. The answer
// is written even when the context is done (Plan Q ruling Q23): a handler
// that writes nothing answers 200, which a client still there, one that only
// stalled, takes for a publish. The connection closes after it, since the
// rest of the body was never read, and the request is recorded as 499, the
// client's own end, when its context is done.
func bodyFailed(w http.ResponseWriter, r *http.Request) cache.Outcome {
	w.Header().Set("Connection", "close")
	out := cache.Fail(w, http.StatusBadRequest, "", "", "the body could not be read whole")
	if r.Context().Err() != nil {
		return cache.Outcome{Status: 499}
	}
	return out
}

// heldConflict answers a write refused because a hold stands (Plan P ruling
// R28): 409, with the hold's reason, so that the client knows why and whom
// to ask.
func heldConflict(w http.ResponseWriter, key string, err error) cache.Outcome {
	why := ""
	if he := (*hosted.HeldError)(nil); errors.As(err, &he) {
		why = " (" + he.Reason + ")"
	}
	return cache.Fail(w, http.StatusConflict, cache.Refused, "", key+" is held"+why+": release it first (kissmirror release, admin)")
}

// tombstoneConflict answers a write whose tombstone could never be written
// (review I3): the tombstones of "a" and "a.json/b" would be a file and a
// directory of one name.
func tombstoneConflict(w http.ResponseWriter, key string) cache.Outcome {
	return cache.Fail(w, http.StatusConflict, cache.Refused, "",
		key+": its tombstone would have the name of another path's (a file and a directory cannot have one name): use another path")
}

// uploadType is the Content-Type a file is served with: the one the upload
// gave when it is a well-formed media type of reasonable length, else the
// one its extension implies, else none (application/octet-stream).
func uploadType(ct, key string) string {
	if ct != "" && len(ct) <= maxContentType {
		if mt, params, err := mime.ParseMediaType(ct); err == nil {
			return mime.FormatMediaType(mt, params)
		}
	}
	return mime.TypeByExtension(path.Ext(key))
}

// entry is one line of a listing.
type entry struct {
	Name        string    `json:"name"` // a directory's ends in "/"
	Type        string    `json:"type"` // "file" or "dir"
	Size        int64     `json:"size,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
	PublishedAt time.Time `json:"published_at,omitzero"`
	Href        string    `json:"-"`
}

type listing struct {
	Repo      string  `json:"repo"`
	Path      string  `json:"path"`
	Entries   []entry `json:"entries"`
	Truncated bool    `json:"truncated,omitempty"`
}

// list renders the directory prefix (hosted spec §8.1) from the index: its
// files and its subdirectories, at most listMax entries. A subdirectory's
// whole subtree is skipped with one query of one row (review M6): what
// follows a subtree is as likely another subdirectory as a file, and a page
// read there would be the next subtree's rows, read to be dropped. Pages of
// listPage rows resume once a file comes. A listing thus costs one small
// query per subdirectory and one per listPage files, whatever lies below.
func (h *hostedHandler) list(w http.ResponseWriter, r *http.Request, prefix string) cache.Outcome {
	doc := listing{Repo: h.repo.Name, Path: prefix, Entries: []entry{}}
	after := prefix
	page := listPage
scan:
	for {
		rows, err := h.f.deps.Hosted.List(h.repo.Name, after, page)
		if errors.Is(err, hosted.ErrIndexNotReady) {
			w.Header().Set("Retry-After", "30")
			return cache.Fail(w, http.StatusServiceUnavailable, cache.Failed, "", "the index is being built: listings are back in a moment")
		}
		if err != nil {
			h.f.deps.Logger.Warn("listing failed", "repo", h.repo.Name, "path", prefix, "err", err)
			return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the listing could not be read")
		}
		for _, row := range rows {
			rest, ok := strings.CutPrefix(row.Key, prefix)
			if !ok {
				break scan // past the directory: keys are in byte order
			}
			if len(doc.Entries) == listMax {
				doc.Truncated = true
				break scan
			}
			if sub, _, isDir := strings.Cut(rest, "/"); isDir {
				doc.Entries = append(doc.Entries, entry{Name: sub + "/", Type: "dir", Href: "./" + (&url.URL{Path: sub}).EscapedPath() + "/"})
				// Every key of the subtree begins with prefix+sub+"/" and
				// then a byte of valid UTF-8, all under 0xff.
				after, page = prefix+sub+"/\xff", 1
				continue scan
			}
			doc.Entries = append(doc.Entries, entry{Name: rest, Type: "file", Size: row.Size, SHA256: row.SHA256,
				PublishedAt: row.PublishedAt, Href: "./" + (&url.URL{Path: rest}).EscapedPath()})
			after = row.Key
		}
		if len(rows) < page {
			break
		}
		page = listPage
	}
	if len(doc.Entries) == 0 && prefix != "" {
		return cache.Fail(w, http.StatusNotFound, cache.NotFound, "", "not found")
	}
	hd := w.Header()
	hd.Set(cache.CacheHeader, string(cache.Hit))
	hd.Set("Cache-Control", "no-cache")
	var body []byte
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		hd.Set("Content-Type", "application/json")
		b, err := json.Marshal(doc)
		if err != nil {
			return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the listing could not be rendered")
		}
		body = append(b, '\n')
	} else {
		hd.Set("Content-Type", "text/html; charset=utf-8")
		hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
		var sb strings.Builder
		if err := listingPage.Execute(&sb, doc); err != nil {
			return cache.Fail(w, http.StatusInternalServerError, cache.Failed, "", "the listing could not be rendered")
		}
		body = []byte(sb.String())
	}
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Length", strconv.Itoa(len(body)))
	var n int
	if r.Method != http.MethodHead {
		n, _ = w.Write(body)
	}
	return cache.Outcome{Result: cache.Hit, Status: http.StatusOK, Bytes: int64(n)}
}

// listingPage is the HTML listing: names escaped by html/template, links
// relative to the directory and beginning with "./", so that a name with a
// colon is never read as a URL scheme.
var listingPage = template.Must(template.New("listing").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><title>{{.Repo}}/{{.Path}}</title></head>
<body><h1>{{.Repo}}/{{.Path}}</h1>
<pre>{{if .Path}}<a href="../">../</a>
{{end}}{{range .Entries}}<a href="{{.Href}}">{{.Name}}</a>{{if eq .Type "file"}}  {{.Size}}  {{.PublishedAt.Format "2006-01-02 15:04:05Z"}}{{end}}
{{end}}</pre>{{if .Truncated}}<p>The listing stops at 1000 entries.</p>{{end}}
</body></html>
`))
