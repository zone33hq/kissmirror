package oci

import (
	"bytes"
	"container/list"
	"encoding/json"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// The platform map of OCI spec §8. An image index names one manifest per
// platform; the client then asks for the one it wants by digest, and that
// request carries nothing that says which platform it is. So every index a
// client is served is read on its way out, and the digest of each platform
// manifest is remembered with its platform, for the engine to store in the
// manifest's sidecar when that manifest is asked for. The dashboard's
// per-repo platform line is built from those sidecars.
//
// It is a hint, not a record: a manifest asked for after its entry was
// evicted, or after a restart, is stored without a platform, and nothing
// else depends on it.

// platformEntries bounds the map. An index names a handful of manifests, so
// this covers the working set of a busy build farm many times over, in a
// few hundred kilobytes.
const platformEntries = 4096

// maxIndexBody is the largest index read for platforms. Registries refuse
// manifests above 4 MiB; a body larger than that is passed on untouched and
// not read.
const maxIndexBody = 4 << 20

// indexTypes are the media types of an image index.
var indexTypes = map[string]bool{
	"application/vnd.oci.image.index.v1+json":                   true,
	"application/vnd.docker.distribution.manifest.list.v2+json": true,
}

// platformPartRE is what one part of a platform string may hold, after it is
// lower-cased: the store validates Meta.Platform with this grammar, and a
// sidecar that fails it is never written, so the manifest would be served
// and never stored. A platform the grammar refuses is dropped here instead.
var platformPartRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// platformsOf reads an index and returns hex -> "<os>/<arch>[/<variant>]",
// lower-cased, for each of its sha256 manifests with a platform the store
// accepts. BuildKit's attestation manifests say unknown/unknown and are left
// out: they are not a platform anyone runs, and the dashboard's platform
// line would count them as one. A body that is not an index gives nothing.
func platformsOf(body []byte) map[string]string {
	var doc struct {
		Manifests []struct {
			Digest   string `json:"digest"`
			Platform *struct {
				OS           string `json:"os"`
				Architecture string `json:"architecture"`
				Variant      string `json:"variant"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return nil
	}
	out := map[string]string{}
	for _, m := range doc.Manifests {
		if m.Platform == nil {
			continue
		}
		platform := platformString(m.Platform.OS, m.Platform.Architecture, m.Platform.Variant)
		if platform == "" {
			continue
		}
		hex, err := parseDigest(m.Digest)
		if err != nil {
			continue
		}
		out[hex] = platform
	}
	return out
}

// platformString is "<os>/<arch>[/<variant>]", lower-cased, or "" for a
// platform the store would not accept or that is no platform anyone runs
// (BuildKit's unknown/unknown attestation manifests). platformsOf and the
// manifests a hosted repo is pushed read platforms with it.
func platformString(system, arch, variant string) string {
	system, arch, variant = strings.ToLower(system), strings.ToLower(arch), strings.ToLower(variant)
	if system == "unknown" || arch == "unknown" ||
		!platformPartRE.MatchString(system) || !platformPartRE.MatchString(arch) ||
		(variant != "" && !platformPartRE.MatchString(variant)) {
		return ""
	}
	platform := system + "/" + arch
	if variant != "" {
		platform += "/" + variant
	}
	return platform
}

// lru is a bounded map of strings, least recently used out first. It holds
// the platform map and the upstream each image was last resolved on.
type lru struct {
	mu    sync.Mutex
	max   int
	order *list.List // front: most recently used
	items map[string]*list.Element
}

type lruEntry struct{ key, value string }

func newLRU(max int) *lru {
	return &lru{max: max, order: list.New(), items: map[string]*list.Element{}}
}

func (l *lru) get(key string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	el, ok := l.items[key]
	if !ok {
		return "", false
	}
	l.order.MoveToFront(el)
	return el.Value.(*lruEntry).value, true
}

func (l *lru) put(key, value string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if el, ok := l.items[key]; ok {
		el.Value.(*lruEntry).value = value
		l.order.MoveToFront(el)
		return
	}
	l.items[key] = l.order.PushFront(&lruEntry{key, value})
	for l.order.Len() > l.max {
		oldest := l.order.Back()
		l.order.Remove(oldest)
		delete(l.items, oldest.Value.(*lruEntry).key)
	}
}

func (l *lru) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.order.Len()
}

// indexReader passes a manifest answer on to the client and keeps a copy of
// its body when it is an index, for platformsOf. What it keeps is bounded by
// maxIndexBody; past that it keeps nothing.
//
// It has no ReadFrom, so a body the engine serves from the store reaches it
// through Write; manifests are a few kilobytes, and sendfile buys nothing
// there. Unwrap lets http.ResponseController reach the front door's writer
// and its write deadline.
type indexReader struct {
	http.ResponseWriter
	decided, keep bool
	buf           bytes.Buffer
}

// decide looks at the answer once, when its status is known.
func (w *indexReader) decide(status int) {
	if w.decided {
		return
	}
	w.decided = true
	if status != http.StatusOK {
		return
	}
	mediaType, _, err := mime.ParseMediaType(w.Header().Get("Content-Type"))
	w.keep = err == nil && indexTypes[mediaType]
}

func (w *indexReader) WriteHeader(status int) {
	w.decide(status)
	w.ResponseWriter.WriteHeader(status)
}

func (w *indexReader) Write(p []byte) (int, error) {
	w.decide(http.StatusOK)
	n, err := w.ResponseWriter.Write(p)
	if w.keep {
		if w.buf.Len()+n > maxIndexBody {
			w.keep = false
			w.buf = bytes.Buffer{}
		} else {
			w.buf.Write(p[:n])
		}
	}
	return n, err
}

func (w *indexReader) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *indexReader) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// index returns the body kept, or nil when the answer was not a whole index.
func (w *indexReader) index() []byte {
	if !w.keep {
		return nil
	}
	return w.buf.Bytes()
}
