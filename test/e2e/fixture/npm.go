package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// The npm registry fixture of npm spec §10: a few generated packages per
// family, one of them scoped, with a dependency tree between them, served
// as both document variants and as tarballs in the public registry's shape.
// Like the other fixtures it never reaches the network and it counts every
// request; it also counts, apart, every request that did not come from the
// mirror, which is how a row shows that a client never went around it.

// NPMOptions configures a registry.
type NPMOptions struct {
	// Families each become five packages: <p>-app (1.0.0 and 1.1.0, the
	// newer depending on <p>-lib), <p>-lib (depending on <p>-core and on the
	// scoped util), <p>-core, and the scoped util. p is the family, or
	// <Scope>/<family> when Scope is set.
	Families []string
	// Scope, when set, puts every package under it: what a company's own
	// registry holds, and what the mirror pins to it ("@km-internal").
	Scope string
	// Token, when set, is required as a bearer token on every request.
	Token string
}

// NPMNames are the packages of one family.
type NPMNames struct {
	App, Lib, Core, Util string
}

// publicUtilScope is the scope of the public registry's scoped package.
const publicUtilScope = "@kmpub"

// NPMFamily names the packages of a family on a registry with that scope ("" for
// the public registry).
func NPMFamily(scope, family string) NPMNames {
	p, util := family, publicUtilScope+"/"+family+"-util"
	if scope != "" {
		p, util = scope+"/"+family, scope+"/"+family+"-util"
	}
	return NPMNames{App: p + "-app", Lib: p + "-lib", Core: p + "-core", Util: util}
}

// NPMVersion is one published version.
type NPMVersion struct {
	Name, Version string
	File          string // <unscoped name>-<version>.tgz
	Tarball       []byte
	Integrity     string // sha512 SRI, as dist.integrity carries it
	Shasum        string // hex sha1, as dist.shasum carries it
	Dependencies  map[string]string
}

// NPMPackage is one package, oldest version first.
type NPMPackage struct {
	Name     string
	Versions []*NPMVersion
}

// Latest is the newest version, the one dist-tags.latest names.
func (p *NPMPackage) Latest() *NPMVersion { return p.Versions[len(p.Versions)-1] }

// NPMRegistry is a running, or ready to run, npm registry.
type NPMRegistry struct {
	Headers // what it was sent: the matrix greps it for client tokens

	opts     NPMOptions
	packages map[string]*NPMPackage // by name
	tarballs map[string]*NPMVersion // by tarball path

	mu      sync.Mutex
	counts  map[string]int
	clients map[string]int

	srv *httptest.Server
}

// NPMTarballPath is where a registry keeps a version's tarball: the public
// registry's shape, /<name>/-/<unscoped name>-<version>.tgz.
func NPMTarballPath(name, version string) string {
	return "/" + name + "/-/" + unscopedName(name) + "-" + version + ".tgz"
}

// IsNPMTarball reports whether a counted path is a tarball's.
func IsNPMTarball(path string) bool {
	return strings.Contains(path, "/-/") && strings.HasSuffix(path, ".tgz") && !strings.HasPrefix(path, "HEAD ")
}

func unscopedName(name string) string {
	if i := strings.IndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// NewNPM builds a registry and its packages without starting a listener.
func NewNPM(o NPMOptions) *NPMRegistry {
	u := &NPMRegistry{
		opts: o, packages: map[string]*NPMPackage{}, tarballs: map[string]*NPMVersion{},
		counts: map[string]int{}, clients: map[string]int{},
	}
	for _, f := range o.Families {
		n := NPMFamily(o.Scope, f)
		u.add(n.Core, "1.0.0", nil)
		u.add(n.Util, "1.0.0", nil)
		u.add(n.Lib, "1.0.0", map[string]string{n.Core: "^1.0.0", n.Util: "^1.0.0"})
		u.add(n.App, "1.0.0", nil)
		u.add(n.App, "1.1.0", map[string]string{n.Lib: "^1.0.0"})
	}
	return u
}

// StartNPM runs a registry on a loopback listener for the duration of the
// test. Only KissMirror talks to it, so loopback is enough.
func StartNPM(t testing.TB, o NPMOptions) *NPMRegistry {
	t.Helper()
	u := NewNPM(o)
	u.srv = httptest.NewServer(u.wrap(u.Handler()))
	t.Cleanup(u.Stop)
	return u
}

// URL is the base URL of a started registry, without a trailing slash.
func (u *NPMRegistry) URL() string {
	if u.srv == nil {
		return ""
	}
	return u.srv.URL
}

// Stop closes the listener; the counters stay readable.
func (u *NPMRegistry) Stop() {
	if u.srv != nil {
		u.srv.Close()
		u.srv = nil
	}
}

// Package returns one package by name, nil when there is none.
func (u *NPMRegistry) Package(name string) *NPMPackage { return u.packages[name] }

// Snapshot is the request counter as it stands, keyed by path; a HEAD is
// keyed by HeadKey and a POST by "POST <path>".
func (u *NPMRegistry) Snapshot() Counts {
	u.mu.Lock()
	defer u.mu.Unlock()
	return Counts(maps.Clone(u.counts))
}

// ClientRequests counts, by path, the requests whose User-Agent is not the
// mirror's: a client that fetched from the registry directly, around the
// mirror.
func (u *NPMRegistry) ClientRequests() Counts {
	u.mu.Lock()
	defer u.mu.Unlock()
	return Counts(maps.Clone(u.clients))
}

// add publishes one version: its tarball, a gzip'd tar holding
// package/package.json and package/index.js, built byte for byte the same
// every time, and its two hashes.
func (u *NPMRegistry) add(name, version string, deps map[string]string) {
	pj := map[string]any{"name": name, "version": version, "main": "index.js", "license": "MIT"}
	var js strings.Builder
	js.WriteString("module.exports = {name: " + jsString(name) + ", version: " + jsString(version))
	if len(deps) > 0 {
		pj["dependencies"] = deps
		js.WriteString(", deps: [")
		for i, d := range sortedKeys(deps) {
			if i > 0 {
				js.WriteString(", ")
			}
			js.WriteString("require(" + jsString(d) + ").name")
		}
		js.WriteString("]")
	}
	js.WriteString("};\n")
	pjb, err := json.MarshalIndent(pj, "", "  ")
	if err != nil {
		panic("fixture: " + err.Error())
	}
	tgz := npmTarball(map[string][]byte{"package/package.json": pjb, "package/index.js": []byte(js.String())})
	s512, s1 := sha512.Sum512(tgz), sha1.Sum(tgz)
	v := &NPMVersion{
		Name: name, Version: version, File: unscopedName(name) + "-" + version + ".tgz", Tarball: tgz,
		Integrity:    "sha512-" + base64.StdEncoding.EncodeToString(s512[:]),
		Shasum:       hex.EncodeToString(s1[:]),
		Dependencies: deps,
	}
	p := u.packages[name]
	if p == nil {
		p = &NPMPackage{Name: name}
		u.packages[name] = p
	}
	p.Versions = append(p.Versions, v)
	u.tarballs[NPMTarballPath(name, version)] = v
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// npmTarball is a .tgz of the given members, in name order, with every
// timestamp fixed, so that two builds of the fixture agree on its hashes.
func npmTarball(members map[string][]byte) []byte {
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	gz.ModTime = wheelEpoch
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(members))
	for n := range members {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		hdr := &tar.Header{Name: n, Mode: 0o644, Size: int64(len(members[n])), ModTime: wheelEpoch, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			panic("fixture: " + err.Error())
		}
		if _, err := tw.Write(members[n]); err != nil {
			panic("fixture: " + err.Error())
		}
	}
	if err := tw.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	if err := gz.Close(); err != nil {
		panic("fixture: " + err.Error())
	}
	return b.Bytes()
}

// Handler is the registry as an http.Handler.
func (u *NPMRegistry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		switch r.Method {
		case http.MethodHead:
			key = HeadKey(key)
		case http.MethodPost:
			key = "POST " + key
		}
		u.mu.Lock()
		u.counts[key]++
		if !strings.HasPrefix(r.Header.Get("User-Agent"), "kissmirror/") {
			u.clients[key]++
		}
		u.mu.Unlock()
		if !u.authorised(w, r) {
			return
		}
		u.serve(w, r)
	})
}

// authorised is the bearer token of a private registry, on every path, so
// that a mirror whose credentials only work for documents is caught.
func (u *NPMRegistry) authorised(w http.ResponseWriter, r *http.Request) bool {
	if u.opts.Token == "" {
		return true
	}
	want := "Bearer " + u.opts.Token
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) == 1 {
		return true
	}
	w.Header().Set("WWW-Authenticate", `Bearer realm="fixture"`)
	http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
	return false
}

func (u *NPMRegistry) serve(w http.ResponseWriter, r *http.Request) {
	switch p := r.URL.Path; {
	case p == "/-/npm/v1/security/advisories/bulk" && r.Method == http.MethodPost:
		writeNPMJSON(w, "application/json", []byte("{}"))
	case (p == "/-/npm/v1/security/audits/quick" || p == "/-/npm/v1/security/audits") && r.Method == http.MethodPost:
		// The report of npm 6 and yarn 1, with nothing to report.
		writeNPMJSON(w, "application/json", []byte(`{"actions":[],"advisories":{},"muted":[],"metadata":{"vulnerabilities":{"info":0,"low":0,"moderate":0,"high":0,"critical":0},"dependencies":0,"devDependencies":0,"optionalDependencies":0,"totalDependencies":0}}`))
	case p == "/-/v1/search":
		writeNPMJSON(w, "application/json", []byte(`{"objects":[],"total":0,"time":"Thu, 01 Jan 2026 00:00:00 GMT"}`))
	case p == "/-/ping":
		writeNPMJSON(w, "application/json", []byte("{}"))
	case strings.Contains(p, "/-/"):
		v := u.tarballs[p]
		if v == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", wheelEpoch, bytes.NewReader(v.Tarball))
	default:
		pkg := u.packages[strings.TrimPrefix(p, "/")]
		if pkg == nil {
			http.NotFound(w, r)
			return
		}
		u.serveDocument(w, r, pkg)
	}
}

func writeNPMJSON(w http.ResponseWriter, ctype string, body []byte) {
	w.Header().Set("Content-Type", ctype)
	_, _ = w.Write(body)
}

// serveDocument answers a package's document in the variant Accept asks
// for, with an ETag that a conditional request is answered 304 against.
// Tarball URLs are absolute and on the registry's own host, which is what
// the mirror's egress fence accepts.
func (u *NPMRegistry) serveDocument(w http.ResponseWriter, r *http.Request, pkg *NPMPackage) {
	abbrev := strings.Contains(r.Header.Get("Accept"), "application/vnd.npm.install-v1+json")
	body, ctype := u.document(r, pkg, abbrev), "application/json"
	if abbrev {
		ctype = "application/vnd.npm.install-v1+json"
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

// document is a package's full or abbreviated document, as the public
// registry writes them: the abbreviated one keeps what an install needs
// and adds "modified".
func (u *NPMRegistry) document(r *http.Request, pkg *NPMPackage, abbrev bool) []byte {
	base := "http://" + r.Host
	versions := map[string]any{}
	times := map[string]any{"created": wheelEpoch.Format(time.RFC3339)}
	for _, v := range pkg.Versions {
		dist := map[string]any{
			"tarball":   base + NPMTarballPath(v.Name, v.Version),
			"integrity": v.Integrity, "shasum": v.Shasum, "fileCount": 2,
		}
		entry := map[string]any{"name": v.Name, "version": v.Version, "dist": dist}
		if len(v.Dependencies) > 0 {
			entry["dependencies"] = v.Dependencies
		}
		if !abbrev {
			entry["description"] = "KissMirror npm fixture " + v.Name
			entry["license"] = "MIT"
			entry["_id"] = v.Name + "@" + v.Version
		}
		versions[v.Version] = entry
		times[v.Version] = wheelEpoch.Format(time.RFC3339)
	}
	doc := map[string]any{
		"name":      pkg.Name,
		"dist-tags": map[string]string{"latest": pkg.Latest().Version},
		"versions":  versions,
	}
	if abbrev {
		doc["modified"] = wheelEpoch.Format(time.RFC3339)
	} else {
		doc["_id"], doc["time"], doc["description"] = pkg.Name, times, "KissMirror npm fixture"
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic("fixture: " + err.Error())
	}
	return b
}

// PackageJSON is the root package.json of a row's project: one dependency,
// the family's app, whose tree is the whole family.
func (u *NPMRegistry) PackageJSON(family string) string {
	n := NPMFamily(u.opts.Scope, family)
	b, _ := json.MarshalIndent(map[string]any{
		"name": "km-e2e-" + family, "version": "1.0.0", "private": true,
		"dependencies": map[string]string{n.App: "^1.1.0"},
	}, "", "  ")
	return string(b) + "\n"
}

// Lockfile is the package-lock.json (lockfileVersion 3) of PackageJSON as a
// developer outside the network commits it: every resolved URL names
// https://registry.npmjs.org/ with the registry's own path, which npm
// rewrites to its configured registry at install time (npm spec §4.3).
func (u *NPMRegistry) Lockfile(family string) string {
	n := NPMFamily(u.opts.Scope, family)
	type entry struct {
		Version      string            `json:"version,omitempty"`
		Resolved     string            `json:"resolved,omitempty"`
		Integrity    string            `json:"integrity,omitempty"`
		License      string            `json:"license,omitempty"`
		Name         string            `json:"name,omitempty"`
		Dependencies map[string]string `json:"dependencies,omitempty"`
	}
	pkgs := map[string]entry{
		"": {Name: "km-e2e-" + family, Version: "1.0.0", Dependencies: map[string]string{n.App: "^1.1.0"}},
	}
	for _, name := range []string{n.App, n.Lib, n.Core, n.Util} {
		v := u.packages[name].Latest()
		pkgs["node_modules/"+name] = entry{
			Version: v.Version, Resolved: "https://registry.npmjs.org" + NPMTarballPath(name, v.Version),
			Integrity: v.Integrity, License: "MIT", Dependencies: v.Dependencies,
		}
	}
	b, err := json.MarshalIndent(map[string]any{
		"name": "km-e2e-" + family, "version": "1.0.0", "lockfileVersion": 3, "requires": true, "packages": pkgs,
	}, "", "  ")
	if err != nil {
		panic(fmt.Sprintf("fixture: %v", err))
	}
	return string(b) + "\n"
}
