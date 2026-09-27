package pypi

import (
	"encoding/json"
	"html"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jonhicks/kissmirror/internal/cache"
)

// rootTTL is how long the listing of a repo is kept (plan decision 6). The
// listing is read from the index, which the cleanup and rebuild workers
// write: a few seconds of lag costs nothing, and a rebuild that walks a large
// store must not be asked for the same listing once per client.
const rootTTL = 30 * time.Second

// rootCache holds the rendered listing of each repo.
type rootCache struct {
	mu      sync.Mutex
	entries map[string]*rootEntry
}

type rootEntry struct {
	at             time.Time
	html, jsonBody []byte
	htmlETag       string
	jsonETag       string
	// A hosted repo's listing is current while the repo's generation is
	// gen (Plan Q ruling Q12), whatever its age: byGen says it is one.
	gen   uint64
	byGen bool
}

func newRootCache() *rootCache { return &rootCache{entries: map[string]*rootEntry{}} }

func (c *rootCache) get(repo string, now time.Time) *rootEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.entries[repo]
	if e == nil || now.Sub(e.at) >= rootTTL {
		return nil
	}
	return e
}

// getGen is the listing of a hosted repo rendered at generation gen, or nil.
func (c *rootCache) getGen(repo string, gen uint64) *rootEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.entries[repo]; e != nil && e.byGen && e.gen == gen {
		return e
	}
	return nil
}

func (c *rootCache) put(repo string, e *rootEntry) {
	c.mu.Lock()
	c.entries[repo] = e
	c.mu.Unlock()
}

// serveRoot answers GET /<repo>/simple/: the projects the cache holds, from
// the index (spec §8.2). The upstream's own listing is never fetched.
func (h *repoHandler) serveRoot(w http.ResponseWriter, r *http.Request, start time.Time) {
	out, ok := Negotiate(r.Header.Get("Accept"))
	if !ok {
		w.Header().Set("Vary", "Accept")
		http.Error(w, "no acceptable representation: ask for HTML or PEP 691 JSON", http.StatusNotAcceptable)
		h.record(r, cache.Outcome{Status: http.StatusNotAcceptable}, start)
		return
	}
	index := h.f.deps.Index
	if index == nil || !index.Ready() {
		// Serving never needs the index (spec §2), so an index that is not
		// there yet is not an error: the listing is empty and says, by not
		// being cacheable, that it will be worth asking again.
		e := h.renderRoot(nil)
		body, etag := e.pick(out)
		h.record(r, h.send(w, r, body, etag, out.ContentType(), "no-store", cache.Result(""), ""), start)
		return
	}
	now := h.f.now()
	e := h.f.roots.get(h.repo.Name, now)
	if e == nil {
		names, err := index.Names(h.repo.Name)
		if err != nil {
			h.f.deps.Logger.Error("pypi: listing not read", "repo", h.repo.Name, "err", err)
			h.fail(w, r, http.StatusInternalServerError, cache.Failed, "the listing could not be read", start)
			return
		}
		e = h.renderRoot(names)
		e.at = now
		h.f.roots.put(h.repo.Name, e)
	}
	body, etag := e.pick(out)
	// A listing is neither served from the cache nor missed in it: no result,
	// so that it never moves the hit ratio (spec §6.8 results are for objects).
	h.record(r, h.send(w, r, body, etag, out.ContentType(), "max-age=30", cache.Result(""), ""), start)
}

func (e *rootEntry) pick(out Output) ([]byte, string) {
	if out.IsJSON() {
		return e.jsonBody, e.jsonETag
	}
	return e.html, e.htmlETag
}

// renderRoot renders both representations of a listing at once: they are
// small, and a repo whose clients ask for both then parses the names once.
//
// The deny list is applied here too. A denied project may still be in the
// index — it was cached before the rule was added, or the rule names one of
// its files — and listing it would advertise a name whose page answers 403.
func (h *repoHandler) renderRoot(names []string) *rootEntry {
	projects := h.allowedNames(normalizedNames(names))
	e := &rootEntry{html: rootHTML(projects), jsonBody: rootJSON(projects)}
	e.htmlETag, e.jsonETag = ETag(e.html), ETag(e.jsonBody)
	return e
}

// normalizedNames puts the names in their normal form, without duplicates and
// in a stable order: what the index holds comes from keys written over years
// by several versions.
func normalizedNames(names []string) []string {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, n := range names {
		p := Normalize(n)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// allowedNames drops the projects the repo's deny list matches, which is the
// same rule the page path applies (cache.Denied).
func (h *repoHandler) allowedNames(projects []string) []string {
	out := projects[:0]
	for _, p := range projects {
		if cache.Denied(h.repo, p) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func rootHTML(projects []string) []byte {
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html>\n  <head>\n    <meta name=\"pypi:repository-version\" content=\"" + pageAPIVersion + "\">\n    <title>Simple index</title>\n  </head>\n  <body>\n")
	for _, p := range projects {
		b.WriteString("    <a href=\"" + html.EscapeString(url.PathEscape(p)) + "/\">" + html.EscapeString(p) + "</a><br/>\n")
	}
	b.WriteString("  </body>\n</html>\n")
	return []byte(b.String())
}

type rootDoc struct {
	Meta     jsonMeta      `json:"meta"`
	Projects []rootProject `json:"projects"`
}

type rootProject struct {
	Name string `json:"name"`
}

func rootJSON(projects []string) []byte {
	doc := rootDoc{Meta: jsonMeta{APIVersion: pageAPIVersion}, Projects: []rootProject{}}
	for _, p := range projects {
		doc.Projects = append(doc.Projects, rootProject{Name: p})
	}
	// The document holds nothing but strings this package made: it cannot
	// fail to encode.
	body, _ := json.Marshal(doc)
	return body
}
