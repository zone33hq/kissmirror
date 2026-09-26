// Package fixture is the upstream the offline client matrix runs against
// (spec §13.1): a Go server that generates small pure-Python wheels with
// dependencies between them, serves them as a PEP 503/691 Simple index in one
// of two shapes, and serves a small raw tree. It never reaches the network,
// and it counts every request so that a test can assert what a client made
// KissMirror ask for.
package fixture

import (
	"crypto/subtle"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Mode is the shape of the Simple index.
const (
	// ModeJSON is a modern index: PEP 691 JSON with core-metadata hashes,
	// sizes and upload times, and absolute file URLs. It is what pypi.org
	// looks like.
	ModeJSON = "json"
	// ModeNexus is what a great many private mirrors look like: PEP 503 HTML
	// only, behind basic auth, with relative links. Every one of those three
	// has broken a mirror at some point, so the pinned upstream of the matrix
	// is this one.
	ModeNexus = "nexus"
)

// Options configures an upstream.
type Options struct {
	Mode     string   // ModeJSON (the default) or ModeNexus
	Families []string // each one becomes three projects: -app (two versions), -lib, -core
	Username string   // when set, every request needs basic auth
	Password string
	Raw      bool  // serve the raw tree under /raw/
	LargeMiB int64 // size of the raw tree's large file; 0 means 4
}

// Upstream is a running fixture.
type Upstream struct {
	Headers // what it was sent: the matrix greps it for client tokens

	opts     Options
	projects map[string]*Project
	names    []string // normalised project names, sorted
	dists    map[string]*Dist
	raw      *tree

	mu     sync.Mutex
	counts map[string]int

	srv *httptest.Server
}

// Counts is a snapshot of the request counter, keyed by request path.
type Counts map[string]int

// Since is what happened between an earlier snapshot and this one.
func (c Counts) Since(prev Counts) Counts {
	out := Counts{}
	for k, v := range c {
		if d := v - prev[k]; d != 0 {
			out[k] = d
		}
	}
	return out
}

// Matching totals the paths for which keep returns true.
func (c Counts) Matching(keep func(path string) bool) int {
	n := 0
	for k, v := range c {
		if keep(k) {
			n += v
		}
	}
	return n
}

// WithPrefix totals the paths under a prefix.
func (c Counts) WithPrefix(p string) int {
	return c.Matching(func(path string) bool { return strings.HasPrefix(path, p) })
}

// Containing totals the paths that contain a substring.
func (c Counts) Containing(s string) int {
	return c.Matching(func(path string) bool { return strings.Contains(path, s) })
}

// Paths lists the paths the snapshot holds, sorted, which is what an error
// message needs.
func (c Counts) Paths() []string {
	out := make([]string, 0, len(c))
	for k := range c {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// New builds an upstream and its content without starting a listener.
func New(o Options) *Upstream {
	if o.Mode == "" {
		o.Mode = ModeJSON
	}
	if o.LargeMiB == 0 {
		o.LargeMiB = 4
	}
	u := &Upstream{
		opts:     o,
		projects: map[string]*Project{},
		dists:    map[string]*Dist{},
		counts:   map[string]int{},
	}
	for _, f := range o.Families {
		for _, p := range family(f) {
			u.projects[p.Name] = p
			u.names = append(u.names, p.Name)
			for _, d := range p.Dists {
				u.dists[d.Project+"/"+d.Filename] = d
			}
		}
	}
	sort.Strings(u.names)
	if o.Raw {
		u.raw = newTree(o.LargeMiB)
	}
	return u
}

// Start runs the upstream on a loopback listener for the duration of the
// test. Only KissMirror talks to it — clients reach the mirror — so loopback
// is enough even when the containers are on another network.
func Start(t testing.TB, o Options) *Upstream {
	t.Helper()
	u := New(o)
	u.srv = httptest.NewServer(u.wrap(u.Handler()))
	t.Cleanup(u.Stop)
	return u
}

// URL is the base URL of a started upstream.
func (u *Upstream) URL() string {
	if u.srv == nil {
		return ""
	}
	return u.srv.URL
}

// SimpleURL is what an upstream entry of the configuration points at.
func (u *Upstream) SimpleURL() string { return u.URL() + "/simple/" }

// RawURL is what a raw upstream entry points at.
func (u *Upstream) RawURL() string { return u.URL() + "/raw/" }

// Stop closes the listener. The counters stay readable afterwards, which is
// what the outage test asserts against.
func (u *Upstream) Stop() {
	if u.srv != nil {
		u.srv.Close()
		u.srv = nil
	}
}

// Project returns one project by its normalised name.
func (u *Upstream) Project(name string) *Project { return u.projects[name] }

// Dist returns one distribution file.
func (u *Upstream) Dist(project, filename string) *Dist { return u.dists[project+"/"+filename] }

// Snapshot is the request counter as it stands.
func (u *Upstream) Snapshot() Counts {
	u.mu.Lock()
	defer u.mu.Unlock()
	return Counts(maps.Clone(u.counts))
}

// PackagePrefix is where the files of a project live, which is the prefix a
// test counts downloads under.
func PackagePrefix(project string) string { return "/packages/" + project + "/" }

// PagePath is the Simple page of a project.
func PagePath(project string) string { return "/simple/" + project + "/" }

func (u *Upstream) count(path string) {
	u.mu.Lock()
	u.counts[path]++
	u.mu.Unlock()
}

// Handler is the upstream as an http.Handler, so that a unit test can drive
// it without a listener.
func (u *Upstream) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/simple/", u.serveSimple)
	mux.HandleFunc("/packages/", u.servePackage)
	if u.raw != nil {
		mux.HandleFunc("/raw/", u.serveRaw)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.count(r.URL.Path)
		if !u.authorised(w, r) {
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// authorised is the basic auth of the Nexus-like mode. A mirror that only
// fails at the first download, and not at the index, is a mirror whose
// credentials were never really tested, so every path is behind it.
func (u *Upstream) authorised(w http.ResponseWriter, r *http.Request) bool {
	if u.opts.Username == "" {
		return true
	}
	user, pass, ok := r.BasicAuth()
	if ok && subtle.ConstantTimeCompare([]byte(user), []byte(u.opts.Username)) == 1 &&
		subtle.ConstantTimeCompare([]byte(pass), []byte(u.opts.Password)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
	return false
}

func (u *Upstream) serveSimple(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/simple/")
	switch {
	case rest == "":
		u.serveRoot(w, r)
	case !strings.HasSuffix(rest, "/"):
		http.Redirect(w, r, "/simple/"+rest+"/", http.StatusMovedPermanently)
	default:
		name := strings.TrimSuffix(rest, "/")
		p := u.projects[name]
		if p == nil {
			http.NotFound(w, r)
			return
		}
		u.servePage(w, r, p)
	}
}

func (u *Upstream) servePage(w http.ResponseWriter, r *http.Request, p *Project) {
	var body []byte
	var ctype string
	if u.opts.Mode == ModeNexus {
		body, ctype = u.pageHTML(p), "text/html; charset=utf-8"
	} else {
		body, ctype = u.pageJSON(r, p), "application/vnd.pypi.simple.v1+json"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("ETag", `"`+hexSum(body)[:32]+`"`)
	if match := r.Header.Get("If-None-Match"); match != "" && match == w.Header().Get("ETag") {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

func (u *Upstream) serveRoot(w http.ResponseWriter, r *http.Request) {
	if u.opts.Mode == ModeNexus {
		var b strings.Builder
		b.WriteString("<!DOCTYPE html>\n<html><head><title>Simple index</title></head><body>\n")
		for _, n := range u.names {
			fmt.Fprintf(&b, "<a href=\"%s/\">%s</a><br/>\n", n, n)
		}
		b.WriteString("</body></html>\n")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(b.String()))
		return
	}
	var b strings.Builder
	b.WriteString(`{"meta":{"api-version":"1.1"},"projects":[`)
	for i, n := range u.names {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"name":%q}`, n)
	}
	b.WriteString("]}")
	w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
	w.Write([]byte(b.String()))
}

// servePackage answers a distribution file and its PEP 658 companion.
// ServeContent is what answers, so that Range and HEAD behave as they do on a
// real file host.
func (u *Upstream) servePackage(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/packages/")
	project, filename, ok := strings.Cut(rest, "/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	if name, isMeta := strings.CutSuffix(filename, ".metadata"); isMeta {
		d := u.dists[project+"/"+name]
		// Only what the page advertises exists: a mirror that invents a
		// .metadata document would hide the case where a client asks for one
		// that is not there.
		if d == nil || !d.CoreMetadata {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeContent(w, r, "", d.UploadTime, strings.NewReader(string(d.Metadata)))
		return
	}
	d := u.dists[project+"/"+filename]
	if d == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, "", d.UploadTime, strings.NewReader(string(d.Bytes)))
}
